package config

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/words"
)

// Problem is one validation failure, located in the document and classified:
// the shape `crewlet validate -json` reports, and the one a configuration
// write reports to a caller that never sees a terminal.
//
// # One shape for every consumer
//
// A CLI fix loop, an API client and the dashboard all ask the same question
// of a refusal (where is it, what kind of mistake, what does it say), so they
// get the same answer. Two shapes had already drifted: the CLI named the kind
// `type` and dropped the path from the message, while the API had no
// structure at all.
type Problem struct {
	// Path is the authored path in the whole validated document
	// (units[0].roles[1].name). Empty only for a failure that belongs to no
	// place in it: a document that did not parse, or a check that failed
	// outside the document, such as building the company's runtime.
	Path string `json:"path"`
	// Segments is Path taken apart: strings for keys, ints for list indexes.
	// A map key can hold a dot, so Path cannot be split reliably, and a
	// consumer finding the field reads these. Null when Path is empty.
	Segments Path `json:"segments"`
	// Kind is what sort of mistake it is: missing, unknown_value,
	// out_of_range, conflict, unknown_field, shape, or invalid for anything
	// this build does not classify. A closed set with a fallback, so a
	// consumer branching on it never reads an empty string as a field
	// somebody forgot to fill in.
	Kind string `json:"kind"`
	// Message is the failure's whole rendered line, exactly as it appears in
	// the refusal's joined text. Duplicates are one line naming every entity
	// and one problem per entity, so problems can outnumber lines.
	Message string `json:"message"`
	// Seat is the engine-derived handle of the seat the problem is about,
	// when it is about one.
	Seat string `json:"seat,omitempty"`
	// Unit is the name of the unit the problem is about, when it is about
	// one.
	Unit string `json:"unit,omitempty"`
	// Line is the 1-based line in the submitted text, for a failure the
	// parser found.
	Line int `json:"line,omitempty"`
	// Range is the bound the value broke, for a value outside its setting's
	// declared range ([Range]): what a screen says to a person in its own
	// words and the setting's unit ("At least 1."), where Message is this
	// package's line for an operator. Absent for every other problem.
	Range *Range `json:"range,omitempty"`
	// Said is the problem in a person's words, where its rule wrote them
	// ([Fault.Said]): what a screen shows a person in place of Message, which
	// names the document's keys. Absent where the rule wrote none.
	Said string `json:"said,omitempty"`
}

// Problems flattens a validation error into its located, classified problems,
// in the order reported.
//
// A JOIN is split into its parts and nothing else is: an error built with
// several %w verbs renders as one line and is one problem (see [joinedParts]).
// A wrap that only adds context around failures this package built, such as a
// file name, is seen through. An error this package did not build (an
// unreadable file, an unconstructable epoch) is one problem with no path,
// classified by the sentinel it wraps and `invalid` otherwise, so a
// machine-readable consumer needs no second branch.
func Problems(err error) []Problem {
	var out []Problem
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if l, ok := e.(*located); ok { //nolint:errorlint // A wrap around one adds text; see leafFault.
			out = append(out, l.problems...)
			return
		}
		if f, ok := leafFault(e); ok {
			out = append(out, f.problem())
			return
		}
		if parts, ok := joinedParts(e); ok {
			for _, part := range parts {
				walk(part)
			}
			return
		}
		if wrapped := errors.Unwrap(e); wrapped != nil && holdsProblems(wrapped) {
			walk(wrapped)
			return
		}
		out = append(out, Problem{Kind: kindName(e), Message: e.Error()})
	}
	walk(err)
	return out
}

// WithoutFaultsAt is err with every fault located at one of paths left out, and
// nil when nothing else is left.
//
// FOR A CALLER THAT KNOWS WHY those places are wrong better than the rule that
// found them, and says so in its own words beside every OTHER fault: a write
// replacing a revision nothing was read from knows a masked credential had
// nothing to be restored from, while [Company.Validate] can only list causes a
// restore leaves behind. It walks what [Problems] walks: a join is split, a
// fault is matched by its own path, and a located error is dropped only when
// every problem it holds is at one of paths (a rule about several entities is
// kept whole). Anything else is kept.
func WithoutFaultsAt(err error, paths []Path) error {
	return withoutFaults(err, func(p Path, _ string) bool { return holdsPath(paths, p) })
}

func holdsPath(paths []Path, p Path) bool {
	return slices.ContainsFunc(paths, func(q Path) bool { return slices.Equal(p, q) })
}

// withoutFaults is [WithoutFaultsAt] over any rule of a fault's place and the
// name of its kind.
func withoutFaults(err error, drop func(at Path, kind string) bool) error {
	if err == nil {
		return nil
	}
	if l, ok := err.(*located); ok { //nolint:errorlint // As [Problems] reads one: see leafFault.
		if len(l.problems) > 0 && !slices.ContainsFunc(l.problems,
			func(p Problem) bool { return !drop(p.Segments, p.Kind) }) {
			return nil
		}
		return err
	}
	if f, ok := leafFault(err); ok {
		if drop(f.Path, kindName(f.Kind)) {
			return nil
		}
		return err
	}
	parts, ok := joinedParts(err)
	if !ok {
		return err
	}
	kept := make([]error, 0, len(parts))
	for _, part := range parts {
		if left := withoutFaults(part, drop); left != nil {
			kept = append(kept, left)
		}
	}
	return errors.Join(kept...)
}

// holdsProblems reports whether err carries anything this package located.
func holdsProblems(err error) bool {
	var f *Fault
	var l *located
	return errors.As(err, &f) || errors.As(err, &l)
}

// problem is the fault as a [Problem], with no seat or unit: the fault knows
// its path, and only the whole company can say whose it is.
func (f *Fault) problem() Problem {
	return Problem{
		Path: f.Path.String(), Segments: segmentsOf(f.Path),
		Kind: kindName(f.Kind), Message: f.Error(), Line: f.Line, Range: f.Range, Said: f.Said,
	}
}

// segmentsOf is a path's segments for the wire: null rather than an empty
// array when there are none, as the contract states.
func segmentsOf(p Path) Path {
	if len(p) == 0 {
		return nil
	}
	return extend(nil, p...)
}

// kindName is the machine-readable name of the sentinel err wraps, and
// `invalid` for anything this build does not classify.
func kindName(err error) string {
	for _, k := range problemKinds {
		if errors.Is(err, k.sentinel) {
			return k.name
		}
	}
	return "invalid"
}

// problemKinds is every sentinel a problem is classified by, with its name:
// the config layer's own, and the org model's, whose rules are validated
// through [Company.Validate] too. One table, read by [kindName] and by the
// parser's carried faults (see position.go), so the two cannot disagree.
var problemKinds = []struct {
	name     string
	sentinel error
}{
	{"missing", ErrMissing},
	{"out_of_range", ErrOutOfRange},
	{"conflict", ErrConflict},
	{"shape", ErrShape},
	{"unknown_field", ErrUnknownField},
	{"unknown_value", ErrUnknownValue},

	// A seat or unit with no name is a required value that is absent.
	{"missing", org.ErrMissingName},
	// A kind outside agent and human, a handle outside its grammar, and a
	// contact value that is neither a literal id nor one whole reference are
	// values outside the set a field accepts.
	{"unknown_value", org.ErrUnknownKind},
	{"unknown_value", org.ErrInvalidHandle},
	{"unknown_value", org.ErrEmbeddedEnvRef},
	// Every other org rule is two things that cannot both hold: two entities
	// on one identity, a field on the wrong kind of seat, a schedule and a
	// unit that has nobody to run it.
	{"conflict", org.ErrDuplicateHandle},
	{"conflict", org.ErrDuplicateUnit},
	{"conflict", org.ErrHumanSeatField},
	// A seat's token ceiling below one token is a number outside what the
	// key accepts, and a budget keyed by something no calendar window is
	// a value outside the set — the company's own block reports the first
	// as [ErrOutOfRange] through the same org rule.
	{"out_of_range", org.ErrCeiling},
	{"unknown_value", org.ErrUnknownWindow},
	{"conflict", org.ErrAgentSeatField},
	{"conflict", org.ErrUnrunnableSchedule},
	{"conflict", org.ErrMisplacedUnitRef},
	// A schedule that cannot be evaluated is malformed rather than
	// conflicting, and an llm value that is neither a key nor a list is the
	// wrong shape of YAML.
	{"shape", org.ErrInvalidSchedule},
	{"shape", org.ErrProviderKeysShape},
	// A title that is not one short line is text of the wrong shape.
	{"shape", org.ErrInvalidTitle},
}

// located is an error placed in the document by the company it came from: the
// error, the line it renders as, and the problems it is.
//
// A rule the org model reports about ONE seat or unit renders led by its path
// ("units[0].name: unit: name must not be empty"), as every config-layer rule
// does: the org model has no document and describes the entity in words, while
// the path is what a reader searches their file for. A duplicate is about
// several entities and names them all, so it renders unchanged. A type of its
// own rather than a [Fault], because one line can be several problems: one goes
// beside each entity sharing the identity.
type located struct {
	err      error
	text     string
	problems []Problem
}

func (l *located) Error() string { return l.text }

// Unwrap exposes the error, so errors.Is and errors.As still answer for the
// sentinel and the typed org error inside.
func (l *located) Unwrap() error { return l.err }

// identityIndex is where each entity of a built organization was AUTHORED,
// keyed by the pointer the organization holds.
//
// Recorded before [org.Organization.Normalize] runs and read after it,
// because normalization moves a root seat into the unit its `unit:` names:
// the pointer survives the move and the authored path is still the one in
// the document. A name cannot stand in for the pointer, since the problems
// worth locating are the ones that make names ambiguous.
type identityIndex struct {
	seats map[*org.Role]Path
	units map[*org.Unit]Path
	// authored is the document's own seat behind each organization seat,
	// for what normalization rewrites (a manages list, once expanded, no
	// longer says at which index an entry was written).
	authored map[*org.Role]*Role
	// byPath is every entity's path, keyed by [pathKey], for placing a
	// problem the config layer found at a path inside one.
	byPath map[string]entityAt
}

// entityAt is one entity an index holds a path for.
type entityAt struct {
	seat *org.Role
	unit *org.Unit
}

func newIdentityIndex() *identityIndex {
	return &identityIndex{
		seats:    map[*org.Role]Path{},
		units:    map[*org.Unit]Path{},
		authored: map[*org.Role]*Role{},
		byPath:   map[string]entityAt{},
	}
}

func (x *identityIndex) addSeat(r *org.Role, authored *Role, path Path) {
	x.seats[r] = path
	x.authored[r] = authored
	x.byPath[pathKey(path)] = entityAt{seat: r}
}

// addUnit records a unit and everything inside it. The organization's unit
// mirrors the document's element for element here, because it has not been
// normalized yet.
func (x *identityIndex) addUnit(u *org.Unit, authored *Unit, path Path) {
	x.units[u] = path
	x.byPath[pathKey(path)] = entityAt{unit: u}
	for j, r := range u.Roles {
		x.addSeat(r, &authored.Roles[j], idx(at(path, "roles"), j))
	}
	for k, child := range u.Children {
		x.addUnit(child, &authored.Children[k], idx(at(path, "children"), k))
	}
}

// pathKey renders a path unambiguously, for a map key: a string segment
// quoted and an index bare, so a map key that happens to read "0" is never
// taken for a list index.
func pathKey(p Path) string {
	var b strings.Builder
	for _, segment := range p {
		b.WriteByte('/')
		switch s := segment.(type) {
		case int:
			b.WriteString(strconv.Itoa(s))
		case string:
			b.WriteString(strconv.Quote(s))
		}
	}
	return b.String()
}

// locate turns every failure in err into a [located] error carrying its
// problems: an org error by the entity it holds, and a config fault by its
// own path, given the seat or unit that path sits inside.
func (x *identityIndex) locate(err error) error {
	var out problems
	for _, leaf := range leafErrors(err) {
		if l := x.place(leaf); l != nil {
			out = append(out, l)
			continue
		}
		out = append(out, leaf)
	}
	return out.err()
}

// place is one leaf as a [located] error, or nil for a leaf this index has
// nothing to say about.
func (x *identityIndex) place(leaf error) *located {
	text, kind := leaf.Error(), kindName(leaf)
	if f, ok := leafFault(leaf); ok {
		p := f.problem()
		p.Seat, p.Unit = x.entityOf(f.Path)
		return &located{err: leaf, text: text, problems: []Problem{p}}
	}
	var seatErr *org.SeatError
	var unitErr *org.UnitError
	var dup *org.DuplicateError
	switch {
	case errors.As(leaf, &dup):
		l := &located{err: leaf, text: text}
		for _, r := range dup.Seats {
			// A HANDLE IS PLACED AT THE HANDLE, which is its identity in
			// every document this reads — one is written in from the name
			// where none was declared ([MintIdentities]) — and the field the
			// message tells an operator to change, as a unit is placed at
			// its id below.
			field := "name"
			if dup.Kind == org.DuplicateHandle {
				field = "handle"
			}
			l.problems = append(l.problems,
				x.problem(extend(x.seats[r], field), kind, text, r.Handle(), ""))
		}
		// A UNIT IS PLACED AT ITS ID, which is its key in every document
		// this reads — one is minted from the name where none was written —
		// and the field the message tells an operator to change.
		for _, u := range dup.Units {
			l.problems = append(l.problems,
				x.problem(at(x.units[u], "id"), kind, text, "", u.Name))
		}
		return l
	case errors.As(leaf, &seatErr):
		path := extend(x.seats[seatErr.Seat], seatErr.Field...)
		return x.single(leaf, x.problem(path, kind, led(path, text), seatErr.Seat.Handle(), ""))
	case errors.As(leaf, &unitErr):
		path := extend(x.units[unitErr.Unit], unitErr.Field...)
		return x.single(leaf, x.problem(path, kind, led(path, text), "", unitErr.Unit.Name))
	}
	return nil
}

// single is a leaf that is exactly one problem, rendering as its message.
func (x *identityIndex) single(leaf error, p Problem) *located {
	return &located{err: leaf, text: p.Message, problems: []Problem{p}}
}

func (x *identityIndex) problem(path Path, kind, message, seat, unit string) Problem {
	return Problem{
		Path: path.String(), Segments: segmentsOf(path), Kind: kind, Message: message,
		Seat: seat, Unit: unit,
	}
}

// led is text led by the path it was placed at, as every config fault's line
// already is.
func led(path Path, text string) string {
	if len(path) == 0 {
		return text
	}
	return path.String() + ": " + text
}

// entityOf is the seat or unit a path sits inside, the nearest one: a path
// inside a seat inside a unit is about the seat.
func (x *identityIndex) entityOf(path Path) (seat, unit string) {
	for n := len(path); n > 0; n-- {
		e, ok := x.byPath[pathKey(path[:n])]
		switch {
		case !ok:
			continue
		case e.seat != nil:
			return e.seat.Handle(), ""
		default:
			return "", e.unit.Name
		}
	}
	return "", ""
}

// Warning is something the engine will run but a person should know about,
// located like a [Problem].
//
// Not an error: each can run, and some are the right configuration for somebody
// (a development topology, no backup, an organization assembled in pieces, a
// deliberate rename), so refusing would override a decision that was not the
// engine's. Not only a log line, which is read after the fact: `crewlet
// validate` and a configuration write answer them while the consequence can
// still change the decision. Also logged as `config_advisory`, because many
// deployments have neither moment (a rendered document, Tier A, a seeded
// company): `crewlet run` logs each Tier A advisory once per start, every node
// a company's once per applied epoch.
type Warning struct {
	// Kind is "dangling_reference", a name resolving to nothing (Ref names
	// what carries it: lead, unit or manages); "admission", a rule an applied
	// revision breaks that a new write would be refused for; or "advisory", a
	// valid setting with a consequence, the one kind either tier raises. Ref is
	// empty on the last two. From and To are display text: what holds the
	// reference and what it names. Seat and Unit are empty when the warning is
	// about neither.
	Kind     string `json:"kind"`
	Ref      string `json:"ref"`
	Path     string `json:"path"`
	Segments Path   `json:"segments"`
	Seat     string `json:"seat"`
	Unit     string `json:"unit"`
	From     string `json:"from"`
	To       string `json:"to"`
	Message  string `json:"message"`
	// Class is what an advisory is about, for a reader that acts on it
	// ([AdvisoryClass]): the closed set the setup advisor builds a fix for,
	// so empty on every other kind and on most advisories.
	Class AdvisoryClass `json:"class,omitempty"`
	// Title is what the warning is about in a few words, the heading of a
	// list of every warning its rule raises ([advice]). Set on every advisory
	// and dangling reference; empty on an admission warning.
	Title string `json:"title,omitempty"`
	// Person is the warning in the words of the person who owns the company,
	// beside Message, which is the operator's: what is wrong and what it costs,
	// then the fix, naming no document key, field or cell. Every advisory and
	// dangling reference carries its rule's ([advice]); an admission warning
	// carries what its rule wrote for a person (Problem.Said), where it wrote
	// some. A screen draws Person where set, else Message.
	//
	// THE SAME WORDS FOR EVERY WARNING ONE RULE RAISES: the subject is named
	// apart (Seat, Unit, Item), so a screen grouping by Title and Person says
	// it once and lists what it is about. TWO PHRASINGS ON ONE VALUE are
	// written together where the warning is raised (ADR-0060): a client wording
	// a code itself would draw an unknown class as nothing.
	Person string `json:"person,omitempty"`
	// Item is the one thing within the seat or unit the warning is about, as
	// a person reads it in a list: a schedule's name and how often it runs,
	// a repository, a server, a variable. Empty where Seat or Unit says it all.
	Item string `json:"item,omitempty"`
}

// WarningDanglingReference is the kind of a [Warning] about a reference that
// resolves to nothing. WarningAdmission is the kind of one about an admission
// rule an applied revision breaks. WarningAdvisory is the kind of one about a
// setting that is valid and carries a consequence its author should hear
// before production tells them.
const (
	WarningDanglingReference = "dangling_reference"
	WarningAdmission         = "admission"
	WarningAdvisory          = "advisory"
)

// advisory is one valid-but-worth-knowing setting, located at the field an
// authoring loop can jump to.
//
// The message says what will happen and what to do instead, in that order. A
// warning that only says something is unusual is one people learn to ignore.
func advisory(path Path, message string) Warning {
	return Warning{
		Kind: WarningAdvisory, Path: path.String(), Segments: segmentsOf(path),
		Message: message,
	}
}

// advice is one rule's words for the person who owns the company: its
// [Warning.Title] and [Warning.Person], the same on every warning it raises,
// whose subject and item are named apart.
type advice struct{ title, person string }

// advices is every rule's advice, each declared through [says], so a test
// holds every one to a person's words whether or not a fixture raises it.
var advices []advice

// says declares one rule's advice.
func says(title, person string) advice {
	a := advice{title: title, person: person}
	advices = append(advices, a)
	return a
}

// Elsewhere is one rule's words for an advisory another package raises,
// declared here so they are held to every other rule's.
type Elsewhere struct{ a advice }

// On is w carrying the rule's words.
func (e Elsewhere) On(w Warning) Warning { return e.a.on(w) }

// raisedElsewhere is the rules another package raises.
var raisedElsewhere = map[advice]bool{}

// saysElsewhere declares the words of a rule another package raises.
func saysElsewhere(title, person string) Elsewhere {
	a := says(title, person)
	raisedElsewhere[a] = true
	return Elsewhere{a}
}

// The engine's advisories about the credentials an integration puts in a
// seat's box (engine.BoxCredentialWarnings).
var (
	BoxSignInAdvice = saysElsewhere("Credentials a model sign-in keeps out",
		"This agent's model signs in with a variable an integration also fills, so its box gets "+
			"no credential from that integration. Give the agent the integration's MCP server instead.")
	BoxLineIgnoredAdvice = saysElsewhere("Box settings an integration replaces",
		"An integration sets this in the agent's box to the agent's own credential, so this line "+
			"is ignored there. Remove it.")
	BoxOneAccountAdvice = saysElsewhere("Two accounts, one box setting",
		"Two of this agent's apps set one variable in its box, or sign its git in to one host. "+
			"Commands there use the first account. The agent's tools use both.")
	BoxSharedLineIgnoredAdvice = saysElsewhere("Shared box settings some integrations replace",
		"Agents on that integration get their own credential here, so this line is ignored for "+
			"them. Keep it for the other agents or remove it.")
)

// raise is a's advisory at path, message the operator's sentence.
func (a advice) raise(path Path, message string) Warning {
	return a.on(advisory(path, message))
}

// on is w carrying a's words.
func (a advice) on(w Warning) Warning {
	w.Title, w.Person = a.title, a.person
	return w
}

// AdvisoryAt is [advisory] at a dotted field path, for an advisory whose
// judgement needs a package this one cannot import: the engine's, about how
// much broker a document's state logs reserve.
func AdvisoryAt(fields, message string) Warning {
	return advisory(field(fields), message)
}

// SeatAdvisory is [AdvisoryAt] at path, about the seat with handle, for an
// advisory located in a seat or a list.
func SeatAdvisory(path Path, seat, message string) Warning {
	w := advisory(path, message)
	w.Seat = seat
	return w
}

// Warnings is everything a person should know about a company the engine
// will run: every reference it resolves to nothing
// ([Company.ReferenceWarnings]), every admission rule it breaks
// ([Company.AdmissionWarnings]), then every setting that is valid and carries
// a consequence ([Company.AdvisoryWarnings]).
//
// A document that passed [Company.Validate] carries no admission warning, so
// on a write that was admitted this is its references and its advisories. The
// admission half is what a revision applied under the runnable rules still
// says: one a newer peer admitted under rules this build does not share.
func (c *Company) Warnings() []Warning {
	out := append(c.ReferenceWarnings(), c.AdmissionWarnings()...)
	return append(out, c.AdvisoryWarnings()...)
}

// AdmissionWarnings is every admission rule c breaks, as warnings located
// exactly like the problems a write keeping them is refused with, and every
// rule of [Company.ValidateChange] it breaks, which a write is refused for only
// where it changes the part at fault.
//
// Built from those problems rather than beside them, so the two cannot place
// one violation differently: one warning per entity it is about (a duplicated
// name is a warning beside each seat or unit holding it), each carrying that
// problem's path, segments, seat, unit and message, and its words for a
// person (Said) as Person. Ref, From and To are empty, because an admission
// rule names no reference.
func (c *Company) AdmissionWarnings() []Warning {
	return append(warningsOf(c.ValidateAdmission()), c.ChangeWarnings()...)
}

// warningsOf is the problems err reports, as admission warnings.
func warningsOf(err error) []Warning {
	problems := Problems(err)
	out := make([]Warning, 0, len(problems))
	for _, p := range problems {
		out = append(out, Warning{
			Kind: WarningAdmission, Path: p.Path, Segments: p.Segments,
			Seat: p.Seat, Unit: p.Unit, Message: p.Message, Person: p.Said,
		})
	}
	return out
}

// ReferenceWarnings is every reference this revision resolves to nothing
// ([Company.DanglingRefs]), located in the document: a unit's lead at its
// `lead`, a root seat's unit at its `unit`, a manages entry at the index it
// was written at. Each names what it holds apart (Seat, Unit) and the name
// that resolves to nothing as its Item.
func (c *Company) ReferenceWarnings() []Warning {
	o, x := c.organization()
	refs := o.DanglingRefs()
	out := make([]Warning, 0, len(refs))
	for _, ref := range refs {
		w := Warning{
			Kind: WarningDanglingReference, Ref: string(ref.Kind),
			From: ref.From, To: ref.To, Message: ref.Message(), Item: ref.To,
		}
		var path Path
		switch {
		case ref.Unit != nil:
			path = at(x.units[ref.Unit], "lead")
			w = danglingLeadAdvice.on(w)
			w.Unit = ref.Unit.Name
		case ref.Seat != nil && ref.Kind == org.RefUnit:
			path = at(x.seats[ref.Seat], "unit")
			w = danglingUnitAdvice.on(w)
			w.Seat = ref.Seat.Handle()
		case ref.Seat != nil && ref.Kind == org.RefManages:
			path = at(x.seats[ref.Seat], "manages")
			if i := slices.Index(x.authored[ref.Seat].Manages, ref.To); i >= 0 {
				path = idx(path, i)
			}
			w = danglingManagesAdvice.on(w)
			w.Seat = ref.Seat.Handle()
		}
		w.Path, w.Segments = path.String(), segmentsOf(path)
		out = append(out, w)
	}
	return out
}

// The words of a reference that resolves to nothing, one per kind of
// reference ([org.RefKind]).
var (
	danglingLeadAdvice = says("Team leads not in the org chart",
		"This team's lead names no seat, so the team and the teams under it run with no "+
			"lead. Pick a lead from the chart.")
	danglingUnitAdvice = says("Seats in a missing team",
		"This seat names a team the chart does not have, so it sits at the top of the "+
			"chart. Choose its team again.")
	danglingManagesAdvice = says("Seats managing someone not in the chart",
		"This seat manages a name that matches no seat or team, so that entry manages "+
			"nobody. Correct it or remove it.")
)

// AdvisoryWarnings is everything valid about this company that its author
// should still know: answered by `crewlet validate` and a `/config` write,
// logged by every node applying it.
//
// It gathers [Company.peoplelessWarnings], [Company.executorWarnings],
// [Company.budgetWarnings], [Company.teamLimitAdvisories], [Company.emailCheckWarnings], [Company.emailBudgetWarnings],
// [Company.codeWarnings], [Company.connectionWarnings], [Company.delegatedAdvisories],
// [Company.playwrightWarnings],
// [Company.channelAdvisories] and the setup advisor's two
// ([AdvisoryClass]): [Company.healthWarnings] and [Company.scheduleWarnings]. A unit with no id is an ADMISSION rule, a
// warning only on a STORED revision ([Company.AdmissionWarnings]). EMPTY,
// NEVER NIL, as [Company.ReferenceWarnings].
func (c *Company) AdvisoryWarnings() []Warning {
	out := []Warning{}
	if local := c.Providers.Sandbox.localBlock(); local != nil {
		args := field("providers.sandbox.local.run_args")
		for _, unsupplied := range local.unsuppliedEnvArgs() {
			w := unsuppliedEnvAdvice.raise(idx(args, unsupplied.at), fmt.Sprintf(
				"`-e %[1]s` copies %[1]s from the container runtime's own environment, "+
					"which is its fixed allowlist plus providers.sandbox.local.runtime_env "+
					"and never the engine's, and neither carries %[1]s, so the box gets "+
					"nothing for it. Put what a box needs in role.sandbox.env or a setup "+
					"step's env, which reach the box directly; or declare "+
					"`%[1]s: \"${%[1]s}\"` under runtime_env to have the runtime pass the "+
					"host's value on", unsupplied.name))
			w.Item = unsupplied.name
			out = append(out, w)
		}
	}
	out = append(out, c.peoplelessWarnings()...)
	out = append(out, c.unreachableWarnings()...)
	out = append(out, c.unattendedWarnings()...)
	out = append(out, c.executorWarnings()...)
	out = append(out, c.emptyFleetWarnings()...)
	out = append(out, c.budgetWarnings()...)
	out = append(out, c.teamLimitAdvisories()...)
	out = append(out, c.emailCheckWarnings()...)
	out = append(out, c.emailBudgetWarnings()...)
	out = append(out, c.codeWarnings()...)
	out = append(out, c.sshAdvisories()...)
	out = append(out, c.connectionWarnings()...)
	out = append(out, c.delegatedAdvisories()...)
	out = append(out, c.accessAdvisories()...)
	out = append(out, c.playwrightWarnings()...)
	out = append(out, c.healthWarnings()...)
	out = append(out, c.scheduleWarnings()...)
	return append(out, c.channelAdvisories()...)
}

// unsuppliedEnvAdvice is a bare `-e NAME` in the local sandbox's run_args
// that nothing supplies ([Company.AdvisoryWarnings]).
var unsuppliedEnvAdvice = says("Sandbox variables nothing sets",
	"The local sandbox asks for a variable that nothing gives a value, so agents start "+
		"without it. Set it in the sandbox settings.")

// channelAdvisories is what this company's unit channels say about each
// other: a room two units both claim on a vendor surface, and a Chatlet
// company that has asked for no rooms at all.
//
// Read from DECLARED channels rather than effective ones, because a child
// unit inheriting its parent's channel is the feature rather than a
// collision: [org.Organization.Normalize] cascades one down a whole branch,
// so reading the effective value would warn about every team in a division
// that named a channel once.
func (c *Company) channelAdvisories() []Warning {
	o, x := c.organization()
	var declared []*org.Unit
	holders := map[string][]*org.Unit{}
	var first *org.Unit
	for u := range o.AllUnits() {
		if first == nil {
			first = u
		}
		if u.DeclaredChannel == "" {
			continue
		}
		declared = append(declared, u)
		holders[u.DeclaredChannel] = append(holders[u.DeclaredChannel], u)
	}

	var out []Warning

	// TWO UNITS IN ONE ROOM are warned about BESIDE EACH, as a duplicated name
	// is: an author seeing it on only one cannot tell which to rename. Not a
	// refusal on a vendor surface, where two teams may stand up together on
	// purpose or a unit be split before its room exists; the cost is said once:
	// every unit-scoped wake reaches both teams and each prompt calls the room
	// its own. ON CHATLET it is an ADMISSION rule
	// ([Company.validateUnitRooms]), because the engine builds the room and a
	// room belongs to one unit; an admission problem already shows as a warning
	// on an applied revision, so saying it here would print it twice.
	shared := declared
	if c.ChatBackendFor() == ChatChatlet {
		shared = nil
	}
	for _, u := range shared {
		// KEYED ON THE UNIT rather than on its name, because two units
		// sharing a name is itself a legal document to warn about (the
		// admission rule that refuses one is not run here), and comparing
		// names would have each of that pair hide the other.
		others := make([]string, 0, len(holders[u.DeclaredChannel])-1)
		for _, other := range holders[u.DeclaredChannel] {
			if other != u {
				others = append(others, other.Name)
			}
		}
		if len(others) == 0 {
			continue
		}
		w := sharedRoomAdvice.raise(at(x.units[u], "channel"), fmt.Sprintf(
			"unit %q shares its channel %q with %s. Everything scoped to one "+
				"of them lands in the other's room, and every seat in both is "+
				"told that channel is its team's own. Give one of them a "+
				"channel of its own, or leave the child's empty and let it "+
				"inherit", u.Name, u.DeclaredChannel, words.And(others)))
		w.Unit, w.Item = u.Name, u.DeclaredChannel
		out = append(out, w)
	}

	// A CHATLET COMPANY WITH NO UNIT ROOMS. The engine opens a channel for each
	// unit that declares one, the only rooms whose members the chart keeps; the
	// rest a person opens from the dashboard and fills by hand. With none
	// declared no team has a room until somebody makes one and keeps adding
	// seats as the chart changes. It does not say nothing else opens a room: a
	// person can, and an overstating advisory is one authors skip. Only where
	// there is a unit to write it on, since a warning pointing at no line
	// cannot be acted on: located at the FIRST unit's `channel`, while the
	// sentence says it is about all of them.
	if c.ChatBackendFor() == ChatChatlet && first != nil && len(declared) == 0 {
		w := noUnitRoomsAdvice.raise(at(x.units[first], "channel"), fmt.Sprintf(
			"no unit in this company declares a `channel`. In Chatlet, "+
				"each channel a unit names gets a room whose members follow the "+
				"org chart. Without one, a team only has a room if someone opens "+
				"one by hand and adds its seats. Give the units that work in the "+
				"open a channel, starting with %q", first.Name))
		w.Unit = first.Name
		out = append(out, w)
	}
	return out
}

// The words of [Company.channelAdvisories]: a room two units claim on a vendor
// surface, and a Chatlet company that gives no team a room.
var (
	sharedRoomAdvice = says("Teams sharing one chat room",
		"Messages meant for one team land in a room another team shares, and both treat it "+
			"as their own. Give each team its own room.")
	noUnitRoomsAdvice = says("No team has a chat room",
		"No team has a room that follows the org chart, so each room is made and filled by "+
			"hand. Give your teams rooms.")
)

// peoplelessWarnings is the one warning a company declaring no human seat
// carries: nobody can be invited into it or created in it.
//
// EVERY PERSON HOLDS A HUMAN SEAT (internal/iamdomain, ADR-0032): an invitation
// and an administrator's create each name the seat, and both are refused
// without one. Said HERE, before an operator meets the refusal at their first
// invitation: `crewlet validate` and the builder's check are when the document
// can still change.
//
// A WARNING AND NOT A RULE: a company its agents run alone, administered
// through Tier A tokens that need no seat, has nobody to invite. Located AT
// `roles`, where the remedy is written.
func (c *Company) peoplelessWarnings() []Warning {
	for role := range c.EachRole() {
		if role.Kind == org.KindHuman {
			return nil
		}
	}
	return []Warning{peoplelessAdvice.raise(field("roles"), "this company has no "+
		"`kind: human` seats, so nobody can be invited. That's fine if agents "+
		"run it alone. Otherwise add a human seat for each person")}
}

// peoplelessAdvice is [Company.peoplelessWarnings]' one warning.
var peoplelessAdvice = says("Nobody can join this company",
	"The company has no seat for a person, so nobody can be invited. Add a seat for each "+
		"teammate, unless agents run it alone.")

// unreachableWarnings is every human seat with no account on the vendor's chat
// this company talks on: nothing addressed there reaches them.
//
// ONLY WHERE THE COMPANY'S CHAT IS A CONNECTION: on the engine's own a person
// reads rooms on the dashboard as their seat, and `none` has no surface.
// Said everywhere, it falsely told every Chatlet founder their people were
// unreachable. JUDGED AGAINST THAT ONE CHAT ([Company.VendorChat]), not the whole
// contact block: an account at a code host says nothing about a mention in chat.
//
// A WARNING AND NOT A RULE: a dashboard-only person has no chat account.
// Located AT the seat's `contact`. The HANDLE IS QUOTED: a reader that
// sentence-cases an opening word wrote `founder` as "Founder".
func (c *Company) unreachableWarnings() []Warning {
	chat, on := c.VendorChat()
	app := c.peopleApps()[chat.Name]
	if !on || app.Mention == nil {
		return nil
	}
	contactKey := org.AccountKey(cmp.Or(app.AccountAt, chat.Name))
	var out []Warning
	for role, path := range c.EachRole() {
		// A ${VAR} counts: it is an account the operator has committed to.
		if role.Kind != org.KindHuman || role.Contact.Has(contactKey) {
			continue
		}
		handle := role.IdentityKey()
		w := unreachableAdvice.raise(at(path, "contact"), fmt.Sprintf("the human seat %q has no "+
			"account on %s, so chat messages to it there reach nobody. Add a `%s` to "+
			"its `contact`, or leave it if they only use the dashboard",
			handle, chat.Title, contactKey))
		w.Seat, w.Item = handle, chat.Title
		out = append(out, w)
	}
	return out
}

// unreachableAdvice is a human seat with no account on the vendor's chat the
// company talks on, which the warning's Item names.
var unreachableAdvice = says("People with no chat account",
	"Chat messages to this person reach nobody, because their seat has no chat account. "+
		"Add one, unless they only use the dashboard.")

// unattendedWarnings is each job of the company's that it gave to a connected app at which
// none of its agents is on: whoever writes there, or gives it a task, waits for nobody. A
// company of people alone has none to turn on.
func (c *Company) unattendedWarnings() []Warning {
	var out []Warning
	for _, job := range []struct {
		app   func() (VendorApp, bool)
		at    string
		says  advice
		means string
	}{
		{c.VendorChat, "chat", unattendedChat, "the company talks on %s, and none of its agents is on there, so nobody answers"},
		{c.VendorTracker, "tracker", unattendedTracker, "the company keeps its tasks in %s, and none of its agents is on there, so no agent takes one up or files one"},
		{c.VendorKnowledge, "knowledge", unattendedKnowledge, "the company keeps its pages in %s, and none of its agents is on there, so no agent reads or writes one"},
	} {
		app, named := job.app()
		if !named {
			continue
		}
		agents, on := false, false
		for role := range c.EachRole() {
			agents = agents || role.Kind != org.KindHuman
			on = on || role.Kind != org.KindHuman && role.SeatAccessEnabled(app.Name)
		}
		if !agents || on {
			continue
		}
		w := job.says.raise(at(field(job.at), "backend"), fmt.Sprintf(job.means+". Turn agents on there: "+
			"`enabled: true` under `integrations.%s` of each one's seat", app.Title, app.Name))
		w.Item = app.Title
		out = append(out, w)
	}
	return out
}

// The jobs of the company's that an app does with no agent on there, which the warning's
// Item names.
var (
	unattendedChat = says("No agent is on in the company's chat",
		"Nobody answers there until agents are turned on for that app.")
	unattendedTracker = says("No agent is on where tasks are kept",
		"No agent takes up a task there, or files one, until agents are turned on for that app.")
	unattendedKnowledge = says("No agent is on where pages are kept",
		"No agent reads or writes a page there until agents are turned on for that app.")
)

// Warnings is everything valid about this bootstrap that its author should
// still know: printed by `crewlet validate`, and logged by `crewlet run` on
// every start, judged on the document that run applies — the file with every
// run flag folded into it.
//
// SEPARATE FROM Validate, and it takes no error path: a document that does not
// validate has problems worth fixing first, and a warning printed beside a
// refusal is noise at exactly the moment somebody is reading carefully. Both
// callers ask it only of a document that validated — `crewlet run` of the one
// its flags left, which it holds to every Tier A rule again first, naming the
// flags in a refusal.
func (b *Bootstrap) Warnings() []Warning {
	var out []Warning

	// A DECLINED FSYNC IS A DECISION WITH A NUMBER ON IT. It is legitimate
	// (a replicated fleet across power domains genuinely trades a window
	// for throughput), and the window is what an operator should have said
	// out loud rather than inherited.
	if !b.Stream.SyncAlways() {
		out = append(out, advisory(field("stream.sync"), fmt.Sprintf(
			"an acknowledged write may be up to %s behind the disk. That is a "+
				"trade against a correlated power loss taking every replica at "+
				"once. Write `always` if this deployment cannot afford it",
			b.Stream.SyncInterval())))
	}

	// A FLEET THAT TRIMS ONLY WHAT IT IS TOLD IS OFF-SITE does not trim until
	// told, and each log grows until its ceiling refuses writes; it is told PER
	// LOG (`crewlet retention ack -stream`).
	//
	// Every ceiling the trim alone holds back is named: the ordered logs have
	// no age bound, and one field sent an operator to the wrong ceiling. The
	// compacted one counts too (`backup_age` covers every running log). A test
	// holds the message to every [Stream] field.
	//
	// Only where the floor is read: [placement.NodeProfile.HoldsData], not
	// RunsWorkers, since the `backup_age` alarm reads it on a [data, seats]
	// node too.
	if b.Profile("").HoldsData() &&
		b.Stream.TrackerRetention.Floor() == BackupFloorOperator {
		out = append(out, advisory(field("stream.tracker_retention.backup_floor"),
			"`operator` means every state log is trimmed only as far as a "+
				"backup of that log has been acknowledged, once per log "+
				"(`crewlet retention ack -stream <log> -position <n> -taken-at <t>`; "+
				"`crewlet retention status` names every one). Until its own "+
				"acknowledgement a log is never trimmed. The ordered logs grow "+
				"until their own ceiling starts refusing writes: "+
				"`stream.tracker_log_max_bytes`, `stream.pages_log_max_bytes`, "+
				"`stream.artifacts_log_max_bytes`, "+
				"`stream.artifact_data_log_max_bytes`, "+
				"`stream.iam_log_max_bytes`, where a full log refuses every "+
				"sign-in, `stream.assistant_log_max_bytes`, where it refuses "+
				"every question somebody puts to Ask Crewlet, "+
				"`stream.chat_log_max_bytes`, where it refuses a message "+
				"somebody typed, `stream.executor_log_max_bytes`, where it "+
				"refuses to record an executor's session, so the seat's next "+
				"turn starts fresh, `stream.code_log_max_bytes`, where it "+
				"refuses every push to the company's repositories, "+
				"`stream.access_log_max_bytes`, where it refuses every SSH "+
				"command and tells no seat a change of its access, "+
				"`stream.atlas_log_max_bytes`, where it refuses every edit "+
				"somebody makes to the atlas, "+
				"`stream.advisor_log_max_bytes`, where the Advisor records "+
				"nothing new and refuses every decision on a finding, and "+
				"`stream.email_log_max_bytes`, where it takes no email for an "+
				"agent and sends none. The "+
				"compacted usage log (`stream.usage_log_max_bytes`) ages its "+
				"records out on the broker regardless, but waits on an "+
				"acknowledgement just the same: each log's `backup_age` alarm "+
				"fires until it has one, and again once it is older than "+
				"`backup_max_age`"))
	}

	// A BACKUP A PERSON OWES HAS NO OWNER. The engine's schedule owes nobody
	// one, so this is asked only where that does not run, or where the trim
	// waits for a copy somebody says has left its host. And only of a node
	// holding data: another cannot see whether the schedules run.
	if b.Profile("").HoldsData() && strings.TrimSpace(b.Retention.BackupOwner) == "" {
		switch {
		case !b.BacksUp():
			out = append(out, advisory(field("retention.backup_owner"),
				"this node runs no backup schedule of its own, and nobody is named as "+
					"the backup owner who takes one instead. The trim stops when the "+
					"newest backup ages past `stream.tracker_retention.backup_max_age`, "+
					"and the alarm that says so has nobody to name. Name the owner, or "+
					"let the engine back itself up (`backup.enabled`)"))
		case b.Stream.TrackerRetention.Floor() == BackupFloorOperator:
			out = append(out, advisory(field("retention.backup_owner"),
				"the trim waits for somebody to acknowledge each backup that left its "+
					"host (`backup_floor: operator`), and nobody is named as the backup "+
					"owner who does. The alarm that says an acknowledgement is late has "+
					"nobody to name"))
		}
	}

	// NOT HERE: an embedded stream with no `store_dir`. It was two
	// advisories — everything lost on a restart, and a `store_max_bytes`
	// that bounds nothing on a broker holding its streams in memory — and
	// it is a REFUSAL now ([Stream.Durable]) on every broker MEMBER, solo
	// included, because every member keeps its state logs on the stream from
	// boot, so no deployment is left standing for either to describe. A
	// LEAF runs no JetStream and is refused a store directory outright
	// ([StreamLeaf.validate]), and a CLIENT's streams are its external
	// cluster's, so neither has a store for either advisory to be about.

	// A PEER ENTRY THAT IS NOT ANOTHER MEMBER is not counted as one by any
	// rule that counts members ([StreamCluster.members]) — and that is a
	// decision the operator should see, because it is the difference between
	// the count they wrote and the count the quorum and replica rules used.
	// An alias of this host this file cannot recognise is the case the
	// warning cannot catch, so it says so.
	if b.Stream.Type != StreamNATS {
		for _, d := range b.Stream.Cluster.members().Discounted {
			where := idx(field("stream.cluster.peers"), d.Index)
			if d.Self {
				out = append(out, advisory(where, fmt.Sprintf(
					"%q is this node's own route (it matches %s), so it is not "+
						"counted as a member: stream.cluster.peers names the OTHER "+
						"members, and the quorum and replica rules count this node "+
						"once. Remove it. Another name for this host that this file "+
						"cannot recognise (a DNS alias, `localhost`) would be "+
						"counted as a member it is not", d.Shown, d.Matches)))
				continue
			}
			out = append(out, advisory(where, fmt.Sprintf(
				"%q repeats peers[%d], and one member listed twice is counted "+
					"once. Remove it", d.Shown, d.RepeatOf)))
		}
	}

	// TOO MANY VOTERS. No stream keeps more than [MaxStreamReplicas] copies,
	// so a member past the fifth holds no copy anybody can ask for and adds
	// only a voter to the metadata group — one more member every election
	// and every stream or consumer created waits on. The fleet's broker is a
	// fixed few members; a fleet that grows past them adds leaves.
	//
	// A WARNING RATHER THAN A REFUSAL: the fleet works, it only pays for
	// consensus nothing is bought with. And a node that holds data is always
	// a member, so a fleet of more than five data nodes has no other shape —
	// the warning says so rather than recommending one this build refuses.
	if kind := b.BrokerKind(); kind == placement.BrokerMember {
		if others := len(b.Stream.Cluster.members().Others); others > MaxStreamReplicas-1 {
			out = append(out, advisory(field("stream.cluster.peers"), fmt.Sprintf(
				"names %d other members, so this fleet's broker has %d, and no stream "+
					"keeps more than %d copies: every member past the %dth is a voter "+
					"in the metadata group (one more member every election and every "+
					"stream or consumer created waits on) holding no copy anybody "+
					"asked for. Beyond %d a fleet adds LEAVES, not members (a node that "+
					"holds data is always a member)",
				others, others+1, MaxStreamReplicas, MaxStreamReplicas,
				MaxStreamReplicas)))
		}
	}

	// UNDECLARED ROLES IN A FLEET. Omitting node.roles is every role, which
	// is the right default for the one process a company starts as and
	// rarely what each node of a fleet should do: it keeps a copy of the
	// company's state on this disk (`data`) and claims agents here (`seats`)
	// whether or not the operator meant this node to. A fleet is a leaf, or
	// a member with peers — a solo member is the single-process deployment
	// the default exists for.
	if b.Node.Roles == nil {
		if b.declaresFleet() {
			out = append(out, advisory(field("node.roles"), fmt.Sprintf(
				"is not declared, so this fleet node runs every role (%s), "+
					"including %q, which keeps a copy of the company's state on "+
					"this disk, and %q, which runs agents here. Name the roles "+
					"this node is for", strings.Join(nodeRoleNames, ", "),
				placement.RoleData, placement.RoleSeats)))
		}
	}

	// THE INGRESS ROLE WITH NO LISTENER: `api.port` is the one listener a node
	// binds, and with `ingress` it carries the API, dashboard, webhooks and
	// probes (the probes alone without), so a port of 0 binds nothing for what
	// integrations, a browser and an orchestrator look for. DECLARED ROLES
	// ONLY: an omitted node.roles is every role, the single-process shape
	// before a port is chosen, already warned about on a fleet node. A warning,
	// not a refusal: `crewlet run -api-port` sets the port at run time, so a
	// file leaving it to the flag is valid and only its half of the pair is
	// visible here.
	if b.Node.Roles != nil && b.API.Port == 0 && b.Profile("").RunsIngress() {
		out = append(out, advisory(field("api.port"), fmt.Sprintf(
			"is 0, so this node binds no listener although node.roles names %q: "+
				"no webhook reaches it, it serves no dashboard and no REST API, "+
				"and no orchestrator can probe it. Set a port, or drop %q",
			placement.RoleIngress, placement.RoleIngress)))
	}

	out = append(out, b.API.Auth.writerWarnings(field("api.auth"))...)

	// A BROKER TOLD TO BE VERBOSE INTO A SINK THAT TAKES NO DEBUG says
	// nothing at all. `stream.debug` unlocks nats-server's own Debugf
	// population, but those are still DEBUG records and every destination
	// filters by level, so the pair that reads as "I asked for broker
	// diagnostics" is the pair that produces none. `crewlet run`'s own
	// -debug / -log-level flags override the file and are invisible from
	// it, which is why this names them rather than being a refusal. The run
	// folds them into the document before it asks, and the message offers
	// only what would change the answer for the document it was asked
	// about ([Bootstrap.unrecordedDebug]), so a node already at `debug` is
	// told why that is not enough rather than to pass `-debug`.
	if b.Stream.Debug && !b.logsAtDebug() {
		out = append(out, advisory(field("stream.debug"),
			"the embedded broker will produce its debug output and no "+
				"destination records it: "+b.unrecordedDebug()))
	}

	// A GITLET BLOCK ON A NODE WITHOUT THE GITLET ROLE is read by nothing: the cache,
	// its budget and its processes exist only where the role does, and an
	// operator who sized them believes this node serves code.
	if !b.Gitlet.IsZero() && !b.Profile("").Roles.Has(placement.RoleGitlet) {
		out = append(out, advisory(field("gitlet"), fmt.Sprintf(
			"is set and this node does not serve Gitlet (node.roles names no %q), "+
				"so nothing reads it", placement.RoleGitlet)))
	}

	out = append(out, b.mailWarnings()...)
	out = append(out, b.API.warnings(b.ServesAPI())...)
	out = append(out, b.API.Artifacts.warnings(b.API, b.ServesAPI())...)
	return out
}

// declaresFleet reports whether this document says its node is one of several:
// a leaf, or a member with peers. A solo member is the single-process
// deployment, and a client of an external cluster says nothing either way —
// the cluster's other clients are in no file this one can see.
func (b *Bootstrap) declaresFleet() bool {
	kind := b.BrokerKind()
	return kind == placement.BrokerLeaf ||
		(kind == placement.BrokerMember && len(b.Stream.Cluster.members().Others) > 0)
}

// logsAtDebug reports whether ANY destination this document INSTALLS would
// record a debug line.
//
// The most verbose destination decides, as in internal/logging's fan-out: a
// `debug` file behind a `warn` console is supported, and reading only
// `logging.level` would call it silent. INSTALLS, not "configures": with
// `logging.stderr: false` the console is no destination, so `logging.level:
// debug` beside a `warn` file records nothing, except with no file, because
// [logging.install] keeps stderr rather than log nowhere. This mirrors that
// function; disagreeing would fire the warning on a working deployment or stay
// quiet on a broken one.
func (b *Bootstrap) logsAtDebug() bool {
	file := strings.TrimSpace(b.Logging.File.Path) != ""
	if console := b.Logging.Stderr == nil || *b.Logging.Stderr || !file; console {
		if b.Logging.Level == logging.LevelDebug {
			return true
		}
	}
	if !file {
		return false
	}
	// An empty file level follows `logging.level`, which is what makes
	// `-debug` reach both destinations.
	level := b.Logging.File.Level
	if level == "" {
		level = b.Logging.Level
	}
	return level == logging.LevelDebug
}

// unrecordedDebug says why no destination this document installs records a
// debug line, and what would: one sentence per shape of
// [Bootstrap.logsAtDebug]'s false answer, read off the destinations the same
// way, because disagreeing would name a cause the node lacks.
//
// Only the remedies that work: raising the level is wrong in the easiest shape
// to reach. `logging.stderr: false` makes the file the only destination, and a
// file with a level of its own does not follow `logging.level`, so telling the
// node to pass `-debug` or set `logging.level` leaves it as silent.
// `logging.level` is named with the flags that override it, because the level
// read is the one after `crewlet run` folds `-log-level` and `-debug` in, not
// necessarily the file's.
func (b *Bootstrap) unrecordedDebug() string {
	level := "`logging.level` (which `-log-level` and `-debug` override on " +
		"`crewlet run`) is " + b.loggingLevelName()
	raise := "Pass `-debug` to `crewlet run`, or set `logging.level`"
	switch {
	case strings.TrimSpace(b.Logging.File.Path) == "":
		// The console is the only destination: `logging.stderr: false`
		// with no file is refused by name, so it is on.
		return level + ", and no log file is configured. " + raise + " to `debug`"
	case b.Logging.File.Level == "":
		// The file follows the level, so raising it reaches the file
		// whether or not the console is a destination.
		where := "the log file follows it"
		if !b.Logging.StderrEnabled() {
			where = "`logging.stderr` is false, so the log file, which follows it, " +
				"is the only destination"
		}
		return level + ", and " + where + ". " + raise + " or `logging.file.level` to `debug`"
	case b.Logging.StderrEnabled():
		return level + ", and `logging.file.level` is `" + string(b.Logging.File.Level) +
			"`. " + raise + " or `logging.file.level` to `debug`"
	default:
		// The file keeps a level of its own and the console is not a
		// destination, so the process level reaches nothing: neither
		// `-debug` nor `logging.level` is a remedy here.
		out := "`logging.stderr` is false, so the log file is the only destination, " +
			"and `logging.file.level` is `" + string(b.Logging.File.Level) +
			"`. Set that to `debug`"
		if b.Logging.Level == logging.LevelDebug {
			out += ", or set `logging.stderr` back to true: `logging.level` is `debug` already"
		}
		return out
	}
}

// loggingLevelName is the level this document names, spelled as an operator
// wrote it, and as the DEFAULT when they wrote nothing, because "logging.level
// is " followed by an empty string reads as a bug in the warning.
func (b *Bootstrap) loggingLevelName() string {
	if b.Logging.Level == "" {
		return "`info` (unset)"
	}
	return "`" + string(b.Logging.Level) + "`"
}

// TierWarnings is what is VALID across the two tiers and worth knowing before a
// company is applied to this node: never a refusal, for [Bootstrap.Warnings]'
// reason (a warning that can fail a build gets suppressed). Nil-safe: no document, no warning.
//
// Each is located at the field whose change answers it, and printed by `crewlet
// validate` given both files, a configuration write's answer, and the engine's
// log once per node per applied epoch (config_tier_warning), through
// [NodeTierWarnings], which knows the node's derived cache budget.
//
// THE DOCUMENTS ALONE compare only an EXPLICIT gitlet.cache_max_bytes with the
// company's repository limit: a derived budget is a share of a volume neither
// file describes.
func TierWarnings(boot *Bootstrap, company *Company) []Warning {
	if boot == nil {
		return nil
	}
	return tierWarnings(boot, company, CacheBudget{Bytes: boot.Gitlet.CacheMaxBytes})
}

// CacheBudget is the code cache's budget as a node resolved it: its bytes, and
// whether it was DERIVED from the cache's volume because gitlet.cache_max_bytes is
// unset. The zero value is a node that has resolved none — it serves no git, or
// has not built Gitlet — which compares nothing.
type CacheBudget struct {
	Bytes   int64
	Derived bool
}

// NodeTierWarnings is [TierWarnings] on a running node that knows its code
// cache's RESOLVED budget, derived or explicit — the engine's own log of them,
// once per applied epoch. A derived budget is the default on every Gitlet node,
// and one smaller than the company's repository size limit is the same fact as
// an explicit one: such a repository is served and evicted as soon as it is
// idle, every later busy period a cold sync of the whole repository, one GET a
// push it ever took. The node knows that the moment it sizes its cache, which
// is long before code_cache_over_budget can say so.
func NodeTierWarnings(boot *Bootstrap, company *Company, cache CacheBudget) []Warning {
	if boot == nil {
		return nil
	}
	if cache.Bytes <= 0 {
		cache = CacheBudget{Bytes: boot.Gitlet.CacheMaxBytes}
	}
	return tierWarnings(boot, company, cache)
}

// tierWarnings is the rule [TierWarnings] and [NodeTierWarnings] share, with
// the cache budget each can know.
func tierWarnings(boot *Bootstrap, company *Company, cache CacheBudget) []Warning {
	if boot == nil || company == nil {
		return nil
	}
	var out []Warning
	servesGit := boot.Profile("").Roles.Has(placement.RoleGitlet)

	// EVERY MEMBER HOLDING THE FILES BUCKET HOLDS EVERY PACK. The default
	// object store is a bucket on the fleet's own broker, replicated to
	// `stream.replicas` members, and every push stores its pack bundle
	// there — so in a fleet each of those members holds every repository's
	// every pack, on the same disk as the logs. Correct, and fine for a small
	// company; S3 is the production store for code. A solo member is the
	// single-process deployment, where the one disk holds everything
	// whichever store is chosen.
	if company.CodeBackendFor() == CodeGitlet && boot.Store.Objects.BackendOrDefault() == ObjectBackendNATS &&
		(boot.declaresFleet() || boot.BrokerKind() == placement.BrokerClient) {
		out = append(out, objectsOnBrokerAdvice.raise(field("store.objects.backend"),
			"every broker member holding a copy of the files bucket holds every pack "+
				"of every repository; a company whose code outgrows a member's disk "+
				"takes store.objects.backend: s3"))
	}

	// A KEPT BOX NEVER MOVES ON THE FILES BUCKET (ADR-0204). Archives need
	// s3: the broker's bucket is about 2.6 GiB at the smallest volume and
	// shared with the company's files and sessions, so on it no box is
	// archived and one that would be is deleted. Keeping in place still
	// works, so a warning, and only where there is another node to land on.
	if company.Providers.Sandbox != nil && company.Providers.Sandbox.Local.KeptBoxesBudget() > 0 &&
		company.TurnEngine.ConversationSession.KeepsSessions() &&
		boot.Store.Objects.BackendOrDefault() == ObjectBackendNATS &&
		(boot.declaresFleet() || boot.BrokerKind() == placement.BrokerClient) {
		out = append(out, boxesStayAdvice.raise(field("store.objects.backend"),
			"a conversation's box is kept on the node it ran on and never archived on the files "+
				"bucket, so a next turn landing on another node, or one whose box the node's "+
				"budget evicted, starts in a new box; store.objects.backend: s3 lets a box move"))
	}

	// A REPOSITORY LARGER THAN THE CACHE. A Gitlet node caches a repository
	// whole, and one past its budget is served and evicted as soon as its
	// last reader lets go — so every fetch of it is a cold sync, one GET a
	// push. Compared at whatever budget the caller knows: an explicit one from
	// the file, and on a running node the one it derived from its volume.
	if servesGit && company.CodeBackendFor() == CodeGitlet && cache.Bytes > 0 {
		if limit := company.Code.Limits.Resolved().RepoMaxBytes; cache.Bytes < limit {
			budget := fmt.Sprintf("this node's budget (%d)", cache.Bytes)
			if cache.Derived {
				budget = fmt.Sprintf("this node's budget (%d, derived from gitlet.cache_dir's "+
					"volume because gitlet.cache_max_bytes is unset)", cache.Bytes)
			}
			out = append(out, cacheBelowRepoAdvice.raise(field("gitlet.cache_max_bytes"), fmt.Sprintf(
				"a repository at its size limit (code.limits.repo_max_bytes, %d) cannot "+
					"be cached within %s: it is served, and evicted as soon as it is idle, "+
					"so every busy period after is a cold sync of the whole repository",
				limit, budget)))
		}
	}

	return out
}

// The words of [tierWarnings]: code packs on the broker's own disks, kept boxes
// that cannot move, and a cache smaller than the largest repository the
// company admits.
var (
	objectsOnBrokerAdvice = says("Every server keeps all the code",
		"Each server keeping the company's files holds a copy of all its code, which can "+
			"fill its disk. Store code in S3 as it grows.")
	boxesStayAdvice = says("Boxes can't move between servers",
		"A conversation's box stays on the server it ran on, so a next turn on another server "+
			"starts in a new one. Store files in S3 to let boxes move.")
	cacheBelowRepoAdvice = says("Code cache smaller than a repository",
		"A repository at its size limit does not fit this server's code cache, so each busy "+
			"period downloads it again. Raise the cache or lower the limit.")
)

// writerWarnings are the company_writers settings that are valid and almost
// certainly not what their author meant.
//
// WARNINGS RATHER THAN REFUSALS, because each is a posture somebody can
// choose: a list naming no configured token is a document nobody may change
// through the API — frozen, until Tier A changes — and a token may be listed
// here before it is issued, on a node whose file is rolled out ahead of the
// credential. What makes them worth saying is that the commonest way to reach
// either is a typo, and the symptom is a 403 on the one system that was
// supposed to be able to write.
func (a *APIAuth) writerWarnings(path Path) []Warning {
	if !a.CompanyManaged() {
		return nil
	}
	var out []Warning
	writers := at(path, "company_writers")
	configured := make(map[string]struct{}, len(a.Tokens))
	for _, t := range a.Tokens {
		configured[t.ID] = struct{}{}
	}
	named := 0
	for i, id := range a.CompanyWriters {
		if _, ok := configured[id]; ok {
			named++
			continue
		}
		out = append(out, advisory(idx(writers, i), fmt.Sprintf(
			"%q isn't in `api.auth.tokens`, so it can't write anything. Add "+
				"the token, or fix the id", id)))
	}
	if named == 0 {
		out = append(out, advisory(writers,
			"none of these writers is in `api.auth.tokens`, so nobody can "+
				"change the company config through the API"))
	}
	return out
}
