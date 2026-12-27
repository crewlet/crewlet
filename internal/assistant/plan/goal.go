package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/setup"
)

// A goal plan's bounds: what one card a person reads at a glance holds.
const (
	// MaxSteps is a goal's steps; a longer list is several goals.
	MaxSteps = 12
	// MaxTitleBytes bounds a step's or the plan's title: one line in the
	// stepper.
	MaxTitleBytes = 80
	// MaxTextBytes bounds a step's words: a few sentences under its title.
	MaxTextBytes = 400
	// MaxCopyBytes bounds a value to copy, as an outside identifier is.
	MaxCopyBytes = 200
	// MaxRevisionsPerTurn keeps a model from revising in a loop.
	MaxRevisionsPerTurn = 3
	// MaxReasonRunes bounds a run's adjustment's reason: one line under the
	// plan's title, as adjust_plan's schema counts it.
	MaxReasonRunes = MaxTitleBytes * 2
)

// ErrStep is a goal plan the engine refuses, every fault named at once
// (ADR-0059) for the model to correct.
var ErrStep = errors.New("plan: the steps are not ones the engine can bind")

// stepID is a goal step's id grammar, compiled at first use.
var stepID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9-]{1,40}$`) })

// addressPattern matches a value with a scheme, `www.` or a path or port after
// a host, or a host of three or more labels.
var addressPattern = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|\s)([a-z][a-z0-9+.-]*://|www\.)|` +
		`^[a-z0-9-]+(\.[a-z0-9-]+)+(:[0-9]+|/)|^[a-z0-9-]+(\.[a-z0-9-]+){2,}$`)
})

// twoLabels matches a bare two-label name.
var twoLabels = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+\.?$`)
})

// addressShaped reports whether value is one a person would paste as an
// address: [addressPattern], or a two-label name on a [ListedTLD]
// ("evil.com"). A file name whose extension is none ("deploy.yml") is drawn
// as the assistant's words.
func addressShaped(value string) bool {
	if addressPattern().MatchString(value) {
		return true
	}
	return twoLabels().MatchString(strings.ToLower(value)) && ListedTLD(value)
}

// ListedTLD reports whether name ends in a top-level domain the public suffix
// list's ICANN section lists ("evil.com", "shop.example.co.uk"), never one
// only its default rule makes a suffix ("e.g", "deploy.yml").
func ListedTLD(name string) bool {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	_, tld := publicsuffix.PublicSuffix(name[strings.LastIndex(name, ".")+1:])
	// THE NAME'S OWN RULE TOO: a wildcard TLD (*.ck) lists no rule for itself.
	_, wildcard := publicsuffix.PublicSuffix(name)
	return tld || wildcard
}

// GoalStep is one step of a goal plan as start_plan or revise_plan names it.
type GoalStep struct {
	ID    string            `json:"id"`
	Title string            `json:"title"`
	Kind  wire.PlanStepKind `json:"kind"`
	// Tool and Args are a change step's write, as its own call takes them.
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
	// Open is an outside step's page (open_outside's arguments) or a crewlet
	// step's screen (open_in_app's).
	Open map[string]any `json:"open,omitempty"`
	// Site is an outside step's address on a site the person named, where it
	// is no integration's page, worked in the desktop browser (ADR-0187).
	Site string `json:"site,omitempty"`
	Copy []Copy `json:"copy,omitempty"`
	Text string `json:"text,omitempty"`
	// Verify is how an outside step will be verified where no check sees it.
	Verify string `json:"verify,omitempty"`
	// Check is a check step's check, or an outside step's verification.
	Check map[string]any `json:"check,omitempty"`
	// Wait is a wait step's check step, and when it comes back.
	Wait     string `json:"wait,omitempty"`
	Until    string `json:"until,omitempty"`
	Deadline string `json:"deadline,omitempty"`
	// Integration is a setup step's integration.
	Integration string `json:"integration,omitempty"`
}

// Copy is a value an outside step asks the person to copy.
type Copy struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// StepsOf decodes a call's steps.
func StepsOf(raw any) ([]GoalStep, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: the steps: %w", ErrStep, err)
	}
	var steps []GoalStep
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&steps); err != nil {
		return nil, fmt.Errorf("%w: the steps: %w", ErrStep, err)
	}
	return steps, nil
}

// Binder binds a goal plan's steps to what the engine holds, read as the
// person: the curated catalogue and the company's values. It is the
// assistant's, which holds both.
type Binder interface {
	// Change is a write the person may propose with its arguments checked
	// by the tool's schema and its request built, never sent.
	Change(ctx context.Context, tool string, args map[string]any) (*wire.PlanChange, error)
	// Outside is the vendor page open names, built from the company's values.
	Outside(ctx context.Context, open map[string]any) (*wire.OpenOutsideCard, error)
	// Site is the page at raw, a site a step works in the desktop browser,
	// held to the rules a site Ask Crewlet asks to use is held to; taint and
	// said are the plan's author's outside source and the person's own words,
	// which alone may name a site once outside text may have chosen it.
	Site(ctx context.Context, raw string, taint provenance.Source, said []string) (*wire.OpenOutsideCard, error)
	// InApp is the screen in Crewlet open names, which the person may open.
	InApp(ctx context.Context, open map[string]any) (*wire.Link, error)
	// Setup is the setup page of an integration the person may set up.
	Setup(ctx context.Context, named string) (integration string, page *wire.Link, err error)
	// Bound reports whether value is one integration's company holds: an
	// address of one of its pages.
	Bound(ctx context.Context, integration, value string) bool
	// Check is a check as internal/check spells it, held to the company's
	// targets and what the person may read, in its canonical form.
	Check(ctx context.Context, spec map[string]any) (map[string]any, error)
	// Upload reports whether step's page takes a file integration's vendor
	// gives, and where it does, as the engine reads that page's setup.
	Upload(ctx context.Context, integration string, step wire.PlanStep) (FileTarget, bool)
	// Available refuses a kind this build cannot bind yet.
	Available(kind wire.PlanStepKind) error
}

// FileTarget is where a page takes a file: Field of the setup form, or of the form
// Seat, an agent's handle, has at an installed module; or an agent's Identity on its
// own sheet, which takes one file.
type FileTarget struct {
	Field, Seat string
	Identity    *wire.PlanBrowserIdentity
}

// Goal is what a goal plan's card is composed from.
type Goal struct {
	ID    uuid.UUID
	Title string
	Steps []GoalStep
	// Said is every message the person wrote in the conversation: a value
	// to copy found in them is theirs.
	Said []string
	// Taint is the surface whose words the turn had read, "" for none.
	Taint  provenance.Source
	Binder Binder
	// Vendors are the vendors whose pages a step may open.
	Vendors outside.Set
	// Retired are the step ids an earlier revision dropped ([Retired]),
	// which a revision never names again.
	Retired []string
	// sites are the pages the previous card's site steps were bound to, by
	// step id, which a revision keeps where it leaves one as it was.
	sites map[string]string
}

// Compose is a goal plan's first card, each step bound or the whole refused,
// its states those of a plan nobody has moved yet.
func Compose(ctx context.Context, g Goal) (wire.PlanCard, error) {
	steps, err := bindAll(ctx, g, 1)
	if err != nil {
		return wire.PlanCard{}, err
	}
	card := wire.PlanCard{PlanID: g.ID, Source: wire.PlanFromGoal, Title: strings.TrimSpace(g.Title),
		From: "Composed by Ask Crewlet", Revision: 1, Steps: steps, Taint: g.Taint}
	return Evaluate(card, assistantdomain.PlanState{}, Facts{}), nil
}

// Revise is plan's next card: steps bound as Compose binds them, every step
// that happened kept unchanged and in its order ([Happened]), and a site step
// left at its page keeping it after outside text ([outsidePage]).
func Revise(ctx context.Context, prev wire.PlanCard, g Goal, reason string) (wire.PlanCard, error) {
	reason = strings.TrimSpace(reason)
	var faults []string
	switch {
	case prev.Source != wire.PlanFromGoal:
		return wire.PlanCard{}, fmt.Errorf("%w: a setup plan is the integration's own and is never "+
			"revised; start a goal plan with a setup step for it", ErrStep)
	case prev.Stopped:
		return wire.PlanCard{}, fmt.Errorf("%w: the person stopped this plan; start a new one if "+
			"they ask", ErrStep)
	case reason == "" || utf8.RuneCountInString(reason) > MaxReasonRunes || redact.Contains(reason):
		faults = append(faults, fmt.Sprintf("reason: what changed, at most %d characters and no "+
			"credential", MaxReasonRunes))
	}
	next := prev.Revision + 1
	g.sites = boundSites(prev)
	steps, err := bindAll(ctx, g, next)
	if err != nil {
		var bad *Faults
		if !errors.As(err, &bad) {
			return wire.PlanCard{}, err
		}
		faults = append(faults, bad.List...)
	}
	byID := map[string]wire.PlanStep{}
	for _, s := range steps {
		byID[s.ID] = s
	}
	// THE STEPS AS NAMED where any failed to bind, so a kept step is never
	// reported missing for a fault elsewhere.
	named := slices.Collect(func(yield func(string) bool) {
		for _, s := range g.Steps {
			if !yield(s.ID) {
				return
			}
		}
	})
	// A DROPPED STEP'S ID IS NEVER NAMED AGAIN: the marks the plan kept for
	// it (its reopen round, its check time) are gone, and a new step under
	// its id would read them as never set.
	for _, id := range named {
		if slices.Contains(g.Retired, id) {
			faults = append(faults, fmt.Sprintf("%s: an earlier revision dropped a step by this id; "+
				"name a new step by a new id", id))
		}
	}
	var kept []string
	for _, was := range prev.Steps {
		if !Happened(was) {
			continue
		}
		now, bound := byID[was.ID]
		switch {
		case !slices.Contains(named, was.ID):
			faults = append(faults, fmt.Sprintf("%s: it happened (%s), so it stays", was.ID, was.State))
		case bound && fingerprint(now) != fingerprint(was):
			faults = append(faults, fmt.Sprintf("%s: it happened (%s), so it stays exactly as it was",
				was.ID, was.State))
		default:
			kept = append(kept, was.ID)
		}
	}
	var order []string
	for _, id := range named {
		if slices.Contains(kept, id) {
			order = append(order, id)
		}
	}
	if !slices.Equal(order, kept) {
		faults = append(faults, "the steps that happened ("+strings.Join(kept, ", ")+") keep their order")
	}
	if len(faults) > 0 {
		return wire.PlanCard{}, &Faults{List: faults}
	}
	rev := &wire.PlanRevision{Reason: reason}
	prevByID := map[string]wire.PlanStep{}
	for _, s := range prev.Steps {
		prevByID[s.ID] = s
	}
	for i, s := range steps {
		was, ok := prevByID[s.ID]
		switch {
		case !ok:
			rev.Added = append(rev.Added, s.ID)
		case fingerprint(s) != fingerprint(was):
			rev.Edited = append(rev.Edited, s.ID)
			steps[i].Added = was.Added
		default:
			steps[i] = carried(s, was)
		}
	}
	for _, was := range prev.Steps {
		if _, ok := byID[was.ID]; !ok {
			rev.Dropped = append(rev.Dropped, wire.PlanDropped{ID: was.ID, Title: was.Title,
				Reason: reason, Revision: next})
		}
	}
	taint := g.Taint
	if taint == "" {
		taint = prev.Taint
	}
	card := wire.PlanCard{PlanID: prev.PlanID, Source: wire.PlanFromGoal, Title: prev.Title,
		From: prev.From, Revision: next, Revised: rev, Steps: steps, Taint: taint}
	return Evaluate(card, assistantdomain.PlanState{}, Facts{}), nil
}

// carried is a step kept unchanged by a revision: as it was first added.
func carried(now, was wire.PlanStep) wire.PlanStep {
	now.Added = was.Added
	return now
}

// Happened reports whether a step is past changing: done, its change
// prepared, or its check run.
func Happened(s wire.PlanStep) bool {
	return s.State == wire.PlanDone || (s.Change != nil && s.Change.ProposalID != nil) ||
		(s.Kind == wire.PlanCheckStep && s.Check != nil)
}

// ChangedSince are the steps of now that then, an earlier revision of the
// same plan, did not have or had doing something else: what a revision after
// the person's choice added or changed, which waits for their press.
func ChangedSince(then, now wire.PlanCard) []string {
	was := map[string]string{}
	for _, s := range then.Steps {
		was[s.ID] = fingerprint(s)
	}
	var out []string
	for _, s := range now.Steps {
		if f, ok := was[s.ID]; !ok || f != fingerprint(s) {
			out = append(out, s.ID)
		}
	}
	return out
}

// fingerprint is a bound step's identity for a revision: what it does,
// never where it stands. A browser step does where its file goes too (the
// step, form field, agent and identity [uploads] binds by the steps' order), so a
// reorder that re-points a key is a change that waits for the person's
// press, and one to a step that happened is refused.
func fingerprint(s wire.PlanStep) string {
	type print struct {
		Kind                       wire.PlanStepKind
		Title, Text, Verify, Where string
		Tool                       string
		Args                       map[string]any
		Outside                    string
		Copy                       []wire.PlanCopy
		Open                       string
		Integration                string
		Check                      map[string]any
		Upload, Field, Seat, Lane  string
	}
	p := print{Kind: s.Kind, Title: s.Title, Text: s.Text, Verify: s.Verify, Where: s.Where, Copy: s.Copy,
		Integration: s.Integration, Check: s.CheckSpec}
	if s.Change != nil {
		p.Tool, p.Args = s.Change.Tool, s.Change.Args
	}
	if b := s.Browser; b != nil {
		p.Upload, p.Field, p.Seat = b.Upload, b.Field, b.Seat
		if b.Identity != nil {
			p.Seat, p.Lane = b.Identity.Seat, b.Identity.Lane
		}
	}
	if s.Outside != nil {
		p.Outside = s.Outside.URL
	}
	if s.Open != nil {
		p.Open = s.Open.Href
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// Faults are every fault of a goal plan's steps, each "<step>: <what>".
type Faults struct{ List []string }

func (f *Faults) Error() string {
	return ErrStep.Error() + ": " + strings.Join(f.List, "; ")
}

func (f *Faults) Unwrap() error { return ErrStep }

// bindAll binds every step of g, added at revision, or names every fault.
func bindAll(ctx context.Context, g Goal, revision int) ([]wire.PlanStep, error) {
	var faults []string
	title := strings.TrimSpace(g.Title)
	switch {
	case title == "" || len(title) > MaxTitleBytes || redact.Contains(title):
		faults = append(faults, fmt.Sprintf("title: the goal in at most %d bytes, no credential", MaxTitleBytes))
	case len(g.Steps) == 0 || len(g.Steps) > MaxSteps:
		faults = append(faults, fmt.Sprintf("steps: 1 to %d", MaxSteps))
	}
	out, bad := bindEach(ctx, g, g.Steps, revision)
	if faults = append(faults, bad...); len(faults) > 0 {
		return nil, &Faults{List: faults}
	}
	uploads(ctx, g.Binder, out, nil)
	return out, nil
}

// bindEach binds steps of g, added at revision, each under an id of the
// grammar used once among them, and names every fault.
func bindEach(ctx context.Context, g Goal, steps []GoalStep, revision int) ([]wire.PlanStep, []string) {
	var faults []string
	seen := map[string]bool{}
	out := make([]wire.PlanStep, 0, len(steps))
	for i, s := range steps {
		name := s.ID
		if name == "" {
			name = fmt.Sprintf("step %d", i+1)
		}
		switch {
		case !stepID().MatchString(s.ID):
			faults = append(faults, name+": an id of a-z, 0-9 and -, at most 40")
		case seen[s.ID]:
			faults = append(faults, name+": the id is used twice")
		}
		seen[s.ID] = true
		bound, bad := bind(ctx, g, s)
		for _, f := range bad {
			faults = append(faults, name+": "+f)
		}
		bound.Added = revision
		out = append(out, bound)
	}
	return out, faults
}

// uploads names, on each outside step worked in a browser, the first later
// step not yet claimed whose page takes the file that step's vendor gives
// (ADR-0186), as the engine reads that page: a step's own words never name
// where a file goes, and one page takes one step's file. A step in kept
// keeps where its file goes, and claims that page.
func uploads(ctx context.Context, b Binder, steps []wire.PlanStep, kept map[string]bool) {
	claimed := map[string]bool{}
	for _, s := range steps {
		if kept[s.ID] && s.Browser != nil && s.Browser.Upload != "" {
			claimed[s.Browser.Upload] = true
		}
	}
	for i := range steps {
		s := &steps[i]
		if s.Browser == nil || s.Outside == nil || s.Outside.Site || kept[s.ID] {
			continue
		}
		// ITS OWN BINDING, never one a carried step shares with its card.
		fresh := *s.Browser
		fresh.Upload, fresh.Field, fresh.Seat, fresh.Identity = "", "", "", nil
		s.Browser = &fresh
		for _, later := range steps[i+1:] {
			if claimed[later.ID] {
				continue
			}
			if to, ok := b.Upload(ctx, s.Outside.Integration, later); ok {
				s.Browser.Upload, s.Browser.Field = later.ID, to.Field
				s.Browser.Seat, s.Browser.Identity = to.Seat, to.Identity
				claimed[later.ID] = true
				break
			}
		}
	}
}

// bind is s bound to what the engine holds, and its faults.
func bind(ctx context.Context, g Goal, s GoalStep) (wire.PlanStep, []string) {
	var faults []string
	words := func(field, v string, limit int) {
		if len(v) > limit || redact.Contains(v) {
			faults = append(faults, fmt.Sprintf("%s: at most %d bytes and no credential", field, limit))
		}
	}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		faults = append(faults, "title: say the step in a few words")
	}
	words("title", title, MaxTitleBytes)
	words("text", s.Text, MaxTextBytes)
	words("verify", s.Verify, MaxTextBytes)
	out := wire.PlanStep{ID: s.ID, Title: title, Kind: s.Kind, Text: strings.TrimSpace(s.Text),
		Verify: strings.TrimSpace(s.Verify), Where: setup.Here}
	if s.Kind != wire.PlanWait && (s.Wait != "" || s.Until != "" || s.Deadline != "") {
		faults = append(faults, "wait, until and deadline are a wait step's")
	}
	switch s.Kind {
	case wire.PlanChangeStep:
		change, err := g.Binder.Change(ctx, s.Tool, s.Args)
		if err != nil {
			faults = append(faults, err.Error())
			break
		}
		out.Change = change
		if len(s.Open) > 0 || len(s.Copy) > 0 {
			faults = append(faults, "a change opens nothing and copies nothing: its proposal shows it")
		}
	case wire.PlanOutside:
		page, err := outsidePage(ctx, g, s)
		if err != nil {
			faults = append(faults, err.Error())
		} else {
			out.Outside, out.Where = page, page.Label[0]
			out.Browser = BrowserOf(g.Vendors, page, "")
		}
		kind, _ := s.Open["integration"].(string)
		for _, c := range s.Copy {
			copied, bad := g.copyOf(ctx, kind, c)
			faults = append(faults, bad...)
			out.Copy = append(out.Copy, copied)
		}
		if len(s.Check) > 0 {
			spec, err := g.Binder.Check(ctx, s.Check)
			if err != nil {
				faults = append(faults, "check: "+err.Error())
			}
			out.CheckSpec = spec
		} else if out.Verify == "" {
			faults = append(faults, "verify: say how it will be verified, or give a check")
		}
	case wire.PlanCrewlet:
		link, err := g.Binder.InApp(ctx, s.Open)
		if err != nil {
			faults = append(faults, "open: "+err.Error())
		}
		out.Open = link
	case wire.PlanSetup:
		kind, link, err := g.Binder.Setup(ctx, s.Integration)
		if err != nil {
			faults = append(faults, "integration: "+err.Error())
		}
		out.Open, out.Integration = link, kind
	case wire.PlanCheckStep:
		if len(s.Check) == 0 {
			faults = append(faults, "check: name the check")
			break
		}
		spec, err := g.Binder.Check(ctx, s.Check)
		if err != nil {
			faults = append(faults, "check: "+err.Error())
		}
		out.CheckSpec = spec
	case wire.PlanWait:
		if err := g.Binder.Available(s.Kind); err != nil {
			faults = append(faults, string(s.Kind)+": "+err.Error())
		}
	default:
		faults = append(faults, fmt.Sprintf("kind %q: one of change, outside, check, wait, crewlet "+
			"or setup", s.Kind))
	}
	if s.Kind != wire.PlanChangeStep && (s.Tool != "" || len(s.Args) > 0) {
		faults = append(faults, "tool and args are a change step's")
	}
	if s.Kind != wire.PlanOutside && s.Kind != wire.PlanCheckStep && len(s.Check) > 0 {
		faults = append(faults, "check is a check step's, or an outside step's verification")
	}
	if s.Kind != wire.PlanOutside && len(s.Copy) > 0 {
		faults = append(faults, "values to copy are an outside step's")
	}
	return out, faults
}

// outsidePage is an outside step's page: the vendor page its open names, or
// the site it names (ADR-0187), never both.
func outsidePage(ctx context.Context, g Goal, s GoalStep) (*wire.OpenOutsideCard, error) {
	switch {
	case s.Site != "" && len(s.Open) > 0:
		return nil, errors.New("open or site: a vendor's page or a site the person named, never both")
	case s.Site != "":
		// A SITE STEP A REVISION LEAVES AS IT WAS keeps its page, path and
		// all: the outside text this turn read came after it was bound, so
		// never chose it. Its site is still held to the person's words.
		if kept := g.sites[s.ID]; kept != "" && g.Taint != "" {
			if page, err := g.Binder.Site(ctx, s.Site, "", g.Said); err == nil && page.URL == kept {
				return page, nil
			}
		}
		page, err := g.Binder.Site(ctx, s.Site, g.Taint, g.Said)
		if err != nil {
			return nil, fmt.Errorf("site: %w", err)
		}
		return page, nil
	}
	page, err := g.Binder.Outside(ctx, s.Open)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	return page, nil
}

// boundSites is the page each of card's site steps is bound to, by step id.
func boundSites(card wire.PlanCard) map[string]string {
	out := map[string]string{}
	for _, s := range card.Steps {
		if s.Outside != nil && s.Outside.Site {
			out[s.ID] = s.Outside.URL
		}
	}
	return out
}

// copyOf is c with whose words it is, and its faults: a credential is never
// copied, and an address is the person's own or one the company holds, so
// words the turn read cannot point the person at somebody else's.
func (g Goal) copyOf(ctx context.Context, integration string, c Copy) (wire.PlanCopy, []string) {
	label, value := strings.TrimSpace(c.Label), strings.TrimSpace(c.Value)
	out := wire.PlanCopy{Label: label, Value: value, Origin: wire.CopyFromAssistant}
	var faults []string
	switch {
	case label == "" || len(label) > MaxTitleBytes:
		faults = append(faults, fmt.Sprintf("copy: a label of at most %d bytes", MaxTitleBytes))
	case value == "" || len(value) > MaxCopyBytes:
		faults = append(faults, fmt.Sprintf("copy %s: a value of at most %d bytes", label, MaxCopyBytes))
	case redact.Contains(value):
		faults = append(faults, "copy "+label+": a credential is never copied from a plan; it is "+
			"the setup's own hand-off")
	}
	switch {
	case slices.ContainsFunc(g.Said, func(said string) bool { return strings.Contains(said, value) }):
		out.Origin = wire.CopyFromPerson
	case g.Binder.Bound(ctx, integration, value):
		out.Origin = wire.CopyFromEngine
	case addressShaped(value):
		faults = append(faults, "copy "+label+": an address is copied only where the person gave it "+
			"or it is one of the company's own")
	}
	return out, faults
}

// Facts are what a goal plan's state is read from, as the person.
type Facts struct {
	// Proposals are the prepared changes' states, by proposal id.
	Proposals map[uuid.UUID]wire.ProposalState
	// Setups are the integrations whose setup has every required step done.
	Setups map[string]bool
	// Ready are the crewlet steps whose page's outcome the engine reads in
	// place now (an agent's identity that works), by step id.
	Ready map[string]bool
}

// Evaluate is a goal plan's card with each step's state computed from where
// the person took it and from facts read now. A change is done once its
// proposal applied and failed when it failed; one declined, expired or
// stale is next again. A check still in progress at the vendor is checking.
// A step with no check is done by the person's word, a browser run that
// ended it done or found it already so, or, for a crewlet step, its outcome
// read in place. The first step not done, skipped or already so is next.
func Evaluate(card wire.PlanCard, state assistantdomain.PlanState, f Facts) wire.PlanCard {
	out := card
	out.Stopped = state.Stopped
	out.Steps = slices.Clone(card.Steps)
	next := false
	for i := range out.Steps {
		s := &out.Steps[i]
		s.Check, s.Run = nil, nil
		if c, ok := state.Checks[s.ID]; ok {
			s.Check = &c
		}
		if r, ok := state.Runs[s.ID]; ok && s.Browser != nil {
			s.Run = &r
		}
		// SEEN DONE WITHOUT THE PERSON'S WORD: by a step's own check, or a
		// crewlet step's outcome read in place (an agent's identity).
		s.Watch = ""
		if _, read := f.Ready[s.ID]; s.CheckSpec != nil {
			s.Watch = wire.PlanWatchCheck
		} else if read && s.Kind == wire.PlanCrewlet {
			s.Watch = wire.PlanWatchRead
		}
		done, failed, pending := false, false, false
		switch s.Kind {
		case wire.PlanChangeStep:
			change := *s.Change
			change.ProposalID, change.ProposalState = nil, ""
			if id, ok := PreparedFor(state, s.ID, change); ok {
				change.ProposalID, change.ProposalState = &id, f.Proposals[id]
				done = change.ProposalState == wire.ProposalApplied
				failed = change.ProposalState == wire.ProposalFailed || change.ProposalState == wire.ProposalUnknown
			}
			s.Change = &change
		case wire.PlanCheckStep:
			done, failed, pending = checked(s.Check)
		case wire.PlanOutside, wire.PlanCrewlet:
			// A STEP WITH A CHECK IS DONE BY IT; one with none by the person's
			// word, its browser run's validated end, or what it sets up read
			// now, never while it waits for the person's press: a revision may
			// have pointed it at an identity that already works.
			if s.CheckSpec != nil {
				done, failed, pending = checked(s.Check)
			} else {
				held := slices.Contains(state.AwaitPress, s.ID)
				done = (s.Check != nil && s.Check.Outcome == wire.PlanCheckAttested) ||
					(s.Run != nil && s.Run.Outcome.Finished()) || (f.Ready[s.ID] && !held)
			}
		case wire.PlanSetup:
			done = f.Setups[s.Integration]
		}
		switch {
		case done:
			s.State = wire.PlanDone
		case s.Kind == wire.PlanChangeStep && slices.Contains(state.NotNeeded, s.ID):
			s.State = wire.PlanNotNeeded
		case failed:
			s.State, next = wire.PlanFailed, true
		case pending:
			s.State, next = wire.PlanChecking, true
		case !next:
			s.State, next = wire.PlanNext, true
		default:
			s.State = wire.PlanWaiting
		}
	}
	return out
}

// checked is what a step's last check says of it: met, a settled miss, or
// still in progress at the vendor, which is neither.
func checked(c *wire.PlanCheck) (done, failed, pending bool) {
	if c == nil {
		return false, false, false
	}
	return c.Outcome == wire.PlanCheckDone, c.Outcome == wire.PlanCheckMissing, c.Outcome == wire.PlanCheckPending
}
