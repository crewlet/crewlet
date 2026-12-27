// Package config is the two-tier configuration a Crewlet company runs on.
//
// # The two tiers
//
// [Bootstrap] (Tier A) is ops-owned: it lives on disk beside the binary and
// changing it means restarting the process. It carries only what the engine
// needs to bring its own infrastructure up — the store file, the stream and
// coordination slots, the API socket and its auth posture, the secret
// keyring, and this node's identity — and the retention estate (backups, the
// replay window its disk holds), the operator's facts rather than the
// company's. Nothing in it describes the company.
//
// [Company] (Tier B) is founder-owned: it lives in the store as a versioned
// revision and is edited live. It carries what the company IS — identity,
// seats, units, model providers, tool servers, integrations, budgets, and
// the turn-engine knobs. A revision is applied to a running engine; no
// restart is involved.
//
// The split is not cosmetic. Tier A is the root of trust: it holds the
// address of the secret store and the keys that decrypt it, so it can never
// read a value out of that store (see [Resolver] and the use of
// [EnvOnly] on the Tier A load path). That is ADR-0011. Tier B is the opposite — its secrets
// are ${VAR} POINTERS, stored verbatim, resolved only at the moment a
// provider or transport is constructed, so a revision exported from the
// store or shown in the dashboard carries no credential.
//
// # Three rules this package exists to hold
//
// **An unknown key is an error.** Every field here has a default, so a
// typo'd key does not fail — it silently does nothing, and the company runs
// without the setting its operator believes they set. `backstroy:` spawns a
// seat with an empty backstory and no diagnostic anywhere. Decoding runs
// with yaml.Decoder.KnownFields(true) and the few custom decoders re-enter
// it through [decodeKnown], so there is no shape a typo can hide in.
//
// **Parsing never resolves.** `crewlet validate` has to check a config as
// REFERENCES, on a laptop, before any secret exists — so a ${VAR} survives
// parsing untouched and resolution is a separate pass ([Resolver]). It is
// also what keeps a stored revision free of resolved secrets.
//
// **A validation error names the field path.** `providers.llm.default.model`
// is an operator's first debugging tool; "invalid model" is not. Validators
// report EVERY failure they find rather than the first, because a config
// author fixing one field at a time through a validate-edit loop pays a
// round trip per mistake, and the mistakes here are usually made together.
//
// # One clock
//
// The company's top-level `timezone` is the one clock every calendar edge the
// engine cuts is on — the tracker's days and weeks, a person's own day, a
// relative or all-day date, and the wall clock a schedule naming no zone of
// its own fires on — read through [Company.Location]. That is ADR-0018: one
// clock rather than one per subsystem, because a clock per subsystem gives
// "today" one answer per subsystem.
//
// # One grant per tool server
//
// An MCP server reaches an agent seat through `access` on its own entry, or,
// for a server reading each agent's own vendor credential, through the seat's
// integration lane, and through nothing else: [MCPServer.Reach]. A seat's
// `mcp_env` block holds values for a server it already gets. That is ADR-0076.
//
// # The company's sign-in policy, within each node's limits
//
// How people sign in is the company's ([SignIn]), held by each node within its
// operator's [SignInLimits]; [APIAuth.SignInPolicy] is the one reading. ADR-0152.
//
// # Runnable rules, admission rules and warnings
//
// A Tier B rule is RUNNABLE when no revision breaking it could run, and is
// held on every write and every apply ([Company.ValidateRunnable]). Any other
// rule is an ADMISSION rule: it refuses a submitted document and only warns on
// a stored one ([Company.ValidateAdmission]), because during a rolling upgrade
// this build applies revisions a newer peer admitted under rules it does not
// share, and refusing them would split the fleet's epoch. What is valid but
// worth knowing is a WARNING ([Bootstrap.Warnings], [Company.Warnings],
// [TierWarnings]): printed by `crewlet validate`, and logged by `crewlet run`
// at start and by every node once per applied epoch, since most deployments
// never run validate; never an exit code, since a warning that can fail a
// build gets suppressed.
//
// # A seat's browser
//
// `role.sandbox.browser` gives a seat a headless Chromium in its executor's
// box, and every rule about it is an ADMISSION rule: the seat refused where
// any run of it can land outside a container box off its host's network or a
// kubernetes box, or on an entry that denies the web
// ([Company.validateBrowserSeats]); a server
// named browser ([Company.validateMCPNames]); a chromium_sandbox nothing reads
// or off its list. No run depends on them, and a rule this build adds must
// not refuse a revision another build admitted. internal/browser's package
// doc argues where a seat's browser may run.
//
// The host-network rule reads local.network and run_args alone
// ([hostNetwork]); its sources are Docker's network overview, run reference
// and CLI's opts/network.go, podman-run(1) (Podman 5's for slirp4netns),
// slirp4netns(1) and pasta(1). The launch checks the box itself as well, at
// every launch (internal/browser/hostreach).
//
// # Rules a domain shares
//
// This package is the leaf every other imports, so a rule a domain enforces
// too (a check's name, a merge gate's bounds, a repository's visibility, the
// code access tiers) is defined here and the domain reads it; where the domain
// keeps its own copy, an engine test holds the two together both ways. Each
// default is applied, and each such question answered, in one method
// ([CodeLimits.Resolved], [CodeProtection.Gate], [Company.ChecksRefusal]) that
// validation and the runtime both read, so the document judged is the document
// run.
//
// # No validation framework
//
// A schema library would carry the constraints on the field types, raise from
// model validators, and do the unknown-key work itself. None of that is used
// here. These are plain structs with yaml/json tags; validation is ordinary Go
// code returning ordinary errors joined with errors.Join; and the fields that
// accept a
// scalar OR a list get a named type with its own decoder rather than an
// `any` every reader has to type-switch on.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/redact"
)

// The sentinels a caller branches on. Deliberately few: nothing decides
// differently between a bad cron field count and an out-of-range timeout,
// and a sentinel per message would make the set unreadable without making
// anything decidable. Every error a validator reports wraps one of these
// and names the field path that produced it.
var (
	// ErrMissing reports a required value that is absent or empty.
	ErrMissing = errors.New("required value missing")

	// ErrUnknownValue reports a value outside a closed set — a provider
	// type, a containment mode, a node role. Closed sets are rejected
	// rather than defaulted: the engine dispatches on them, and an
	// unrecognised value used to fall through every branch and silently
	// produce nothing at all.
	ErrUnknownValue = errors.New("value not in the allowed set")

	// ErrOutOfRange reports a number outside the bounds its consumer can
	// honour.
	ErrOutOfRange = errors.New("value out of range")

	// ErrConflict reports two settings that cannot both be true — a block
	// that only applies to another type, two mutually exclusive
	// integrations, a knowledge scope for a disabled backend.
	ErrConflict = errors.New("conflicting settings")

	// ErrUnknownField reports a key the schema does not define. It is
	// surfaced as its own sentinel because it is the one class of failure
	// that is ALWAYS a typo, and the one an editor can be pointed at.
	ErrUnknownField = errors.New("unknown field")

	// ErrShape reports a value whose YAML shape is wrong — a mapping where
	// a list belongs, a scalar where a block belongs.
	ErrShape = errors.New("wrong shape")
)

// fault builds one validation error: the field path an operator can search
// their file for, the sentinel a caller branches on, and the detail that
// says what to do about it.
//
// The path comes first because that is what a reader scans for. It is the
// authored path (providers.llm.default.model), never a Go field name the
// operator has never seen.
func fault(path Path, kind error, detail string, args ...any) error {
	if len(args) > 0 {
		detail = fmt.Sprintf(detail, args...)
	}
	return &Fault{Path: path, Kind: kind, Detail: detail}
}

// Fault is one validation failure, with its parts still separate.
//
// # Why a type rather than a formatted string
//
// `crewlet validate -json` and the API's write surface both report a [Problem]
// per failure (path, kind, message) so an authoring loop can jump to the field.
// Splitting the rendered message on colons breaks on a detail containing one,
// and details routinely do.
//
// It renders EXACTLY as the formatted string did: operators read that text at a
// prompt, and reflowing it would churn every test asserting on a message.
type Fault struct {
	// Path is the AUTHORED path (providers.llm.default.model), never a Go
	// field name the operator has never seen. Empty at the document root.
	Path Path
	// Kind is one of the ErrMissing / ErrShape / … sentinels, kept as the
	// error itself so errors.Is still answers.
	Kind error
	// Detail says what to do about it.
	Detail string
	// Line is the 1-based line, in the text that was parsed, of a failure
	// the PARSER found: a syntax error, an unknown key, a value of the wrong
	// type. Zero for every rule checked after decoding, which is located by
	// Path alone, and for a parse failure yaml gives no line for.
	Line int
	// Range is the bound a value outside its setting's declared range broke
	// ([problems.within]), for a screen to say in its own words and units;
	// nil for every other failure.
	Range *Range
	// Said is the failure in a person's words, for a rule a screen offers a
	// person the change that breaks: no path, no key, no note meant for an
	// operator ([problems.addSaying]). Empty where the rule wrote none, and
	// Detail is then the only wording there is.
	Said string

	// pos is where a parser failure sits while it is still being moved out
	// of a decoder's buffer; see position.go. Resolved into Path and Line
	// before the fault leaves the package.
	pos position
}

func (f *Fault) Error() string {
	text := f.Kind.Error() + ": " + f.Detail
	if len(f.Path) > 0 {
		text = f.Path.String() + ": " + text
		// THE LINE TRAILS, when the parser found one: the path is what
		// opens every line of a refusal, and what a reader and a renderer
		// both look for there. A failure with no path is a document yaml
		// could not parse, and yaml's own detail already names its line.
		if f.Line > 0 {
			text += " (line " + strconv.Itoa(f.Line) + ")"
		}
	}
	return text
}

// Unwrap exposes the sentinel, so errors.Is(err, ErrMissing) keeps working.
func (f *Fault) Unwrap() error { return f.Kind }

// leafFault reports whether err IS a fault, not merely wraps one.
//
// errors.As would answer for a wrap too, and a wrap adds text of its own
// ("company config x.yaml: ..."): taken for the fault inside it, one line of
// a refusal would render as another. A walk that needs the fault behind a
// wrap sees through the wrap first, deliberately, as [Problems] does.
func leafFault(err error) (*Fault, bool) {
	f, ok := err.(*Fault) //nolint:errorlint // Deliberate: see the paragraph above.
	return f, ok
}

// Path is a place in an authored document, held as its SEGMENTS: a string for a
// field or a map key, an int for a list index.
//
// # Why segments rather than the rendered string
//
// The string cannot be taken apart again: a path renders as dotted keys with
// `[i]` indexes (roles[0].mcp_env.jira.API_TOKEN), and a map key is the
// operator's own text, which may hold a dot (`claude-3.5` renders as
// providers.llm.claude-3.5.model). Consumers that must find the field need the
// segments.
//
// It is a value: extending a path never writes into the parent's backing array.
type Path []any

// String renders the path as an operator reads it in their file: fields and
// map keys joined with dots, list indexes as `[i]`. The empty path renders as
// the empty string, which is the document root.
func (p Path) String() string {
	var b strings.Builder
	for _, segment := range p {
		switch s := segment.(type) {
		case int:
			b.WriteString("[" + strconv.Itoa(s) + "]")
		case string:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s)
		}
	}
	return b.String()
}

// UnmarshalJSON reads a path back from its wire form, an array of strings and
// integers, into the segment types every helper here writes: a string, or an
// int. Decoded into a plain []any, an index would arrive as a float64, which
// [Path.String] does not render and a comparison with a built path never
// matches. Anything else in the array is refused, since no path holds one.
func (p *Path) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("a path is an array of keys and indexes: %w", err)
	}
	if raw == nil {
		*p = nil
		return nil
	}
	out := make(Path, len(raw))
	for i, element := range raw {
		var name string
		if err := json.Unmarshal(element, &name); err == nil {
			out[i] = name
			continue
		}
		var index int
		if err := json.Unmarshal(element, &index); err != nil {
			return fmt.Errorf("path segment %d is %s: want a key or a list index", i, element)
		}
		out[i] = index
	}
	*p = out
	return nil
}

// extend returns parent with segments appended, in a new backing array.
func extend(parent Path, segments ...any) Path {
	out := make(Path, 0, len(parent)+len(segments))
	out = append(out, parent...)
	return append(out, segments...)
}

// at extends a path with FIELD NAMES, written dotted when there are several
// (at(path, "integrations.github")). Only ever a schema's own field names,
// which never contain a dot; a map key goes through [entry], because it is the
// operator's text and a dot in it is part of the key.
func at(parent Path, fields string) Path {
	names := strings.Split(fields, ".")
	segments := make([]any, len(names))
	for i, name := range names {
		segments[i] = name
	}
	return extend(parent, segments...)
}

// field is a path from the document root, for the rules that name a fixed
// place (field("integrations.gitlab.url")).
func field(fields string) Path { return at(nil, fields) }

// entry extends a path with one MAP KEY, verbatim: a provider name, an MCP
// server, a variable. See [at] for why it is not split.
func entry(parent Path, k string) Path { return extend(parent, k) }

// idx extends a path with a list index, the position the operator can count
// to in their file rather than an opaque identity.
func idx(parent Path, i int) Path { return extend(parent, i) }

// problems accumulates validation failures so a Validate reports all of
// them at once. The zero value is ready to use.
type problems []error

// add records one failure.
func (p *problems) add(path Path, kind error, detail string, args ...any) {
	*p = append(*p, fault(path, kind, detail, args...))
}

// addSaying records a fault, as [problems.add] does, with the words a person
// is shown for it beside the operator's ([Fault.Said]).
func (p *problems) addSaying(path Path, kind error, said, detail string, args ...any) {
	if len(args) > 0 {
		detail = fmt.Sprintf(detail, args...)
	}
	*p = append(*p, &Fault{Path: path, Kind: kind, Detail: detail, Said: said})
}

// addCredentials refuses what looks like a credential in text, a person's own words that
// reach a model: at each line that holds one, by its number and never its words, or in the
// text where only several lines together do, as a private key's. why ends the sentence.
func (p *problems) addCredentials(path Path, text, why string) {
	if !redact.Contains(text) {
		return
	}
	var where []string
	lines := 0
	for line := range strings.Lines(text) {
		if lines++; redact.Contains(line) {
			where = append(where, fmt.Sprintf("line %d of the text", lines))
		}
	}
	if lines == 1 || len(where) == 0 {
		where = []string{"the text"}
	}
	for _, place := range where {
		p.add(path, ErrConflict, "%s holds what looks like a credential; remove it, or use other "+
			"words where it only speaks of one, since %s", place, why)
	}
}

// wrap records an error produced further down, already carrying its own
// path. A nil error records nothing, so callers need no conditional.
func (p *problems) wrap(err error) {
	if err != nil {
		*p = append(*p, err)
	}
}

// err returns the joined failures, or nil when there were none.
func (p problems) err() error { return errors.Join(p...) }

// strs converts a closed set to plain strings.
//
// EVERY CLOSED SET IN THIS PACKAGE IS A PACKAGE-LEVEL SLICE, and this is why:
// the validator (through [slices.Contains]) and the refusal that offers the
// set (through words.Or) read the SAME list, and the JSON Schema's enum,
// written in a js tag, is held to it through here
// (TestSchemaEnumsMatchTheValidators). A schema that accepts what the
// validator rejects is worse than no schema, because an editor then blesses a
// config that will not boot.
func strs[T ~string](allowed []T) []string {
	out := make([]string, len(allowed))
	for i, a := range allowed {
		out[i] = string(a)
	}
	return out
}

// sortedKeys gives a map a stable iteration order.
//
// Every error a validator reports over a map goes through here. An error
// that names a different one of two offending keys on each run is one
// nobody can write a test against, and one an operator reasonably reads as
// two different problems.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
