// Package check is the closed set of read-only checks a plan step or a watch
// asks the engine to make: each kind bound to targets the company holds, and
// none able to write.
//
// # Five kinds
//
//   - engine_read: one GET route the API reference documents, read with the
//     caller's own authority (the person in a plan, the agent's in a watch),
//     with a condition on one field of the answer.
//   - requirement: an integration setup requirement's own check, read as the
//     person through its route.
//   - vendor_probe: one read an integration declares in its own package
//     ([Probe]), made through the credential the engine already reads that
//     integration with, and offered only where that credential holds the read.
//   - public_url: an anonymous https GET of one of the company's own hosts
//     through the public-address guard ([PublicHosts], ADR-0072).
//   - agent: a seat asked to verify something only it can see, answered with
//     a typed result on a work item ([Spec.Item]) and read through
//     [Env.Answers], so this package stays free of Worklet.
//
// A timed re-check is not a sixth kind: it is a wait or a watch over one of
// these.
//
// # A check reads and never writes
//
// The package imports no store, log, coordination, API or integration
// package, and the only request it builds is a GET
// ([TestACheckImportsNoWritePath]). Route reads and probes go through the
// [Env] the caller hands in, under the caller's own authority, so no check
// widens a seat. A model names targets; every target is validated against
// the company's values before a check runs ([Spec.Validate]).
//
// # No one's words reach the model through a check
//
// [Result.Observed] is a typed value only (a number, a boolean, a status, an
// id, a version, an instant), never text somebody wrote. A field holding words
// can still be tested with equals, contains, exists or changed; the result
// says whether it held, not what it says. A probe that searches a log answers
// whether the literal was found, and a public page's body never leaves the
// evaluator.
package check

import (
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"
)

// Kind is one of the closed set of check kinds.
type Kind string

// The kinds.
const (
	KindEngineRead  Kind = "engine_read"
	KindRequirement Kind = "requirement"
	KindVendorProbe Kind = "vendor_probe"
	KindPublicURL   Kind = "public_url"
	KindAgent       Kind = "agent"
)

// Kinds are every kind, in the order the docs list them.
var Kinds = []Kind{KindEngineRead, KindRequirement, KindVendorProbe, KindPublicURL, KindAgent}

// Valid reports whether k is a kind this build knows.
func (k Kind) Valid() bool { return slices.Contains(Kinds, k) }

// Op is how a condition compares what was read.
type Op string

// The operators.
const (
	OpEquals    Op = "equals"
	OpNotEquals Op = "not_equals"
	OpExists    Op = "exists"
	OpAbsent    Op = "absent"
	OpContains  Op = "contains"
	OpAtLeast   Op = "at_least"
	OpAtMost    Op = "at_most"
	// OpChanged passes when the reading differs from a baseline reading.
	OpChanged Op = "changed"
)

// Ops are every operator.
var Ops = []Op{OpEquals, OpNotEquals, OpExists, OpAbsent, OpContains, OpAtLeast, OpAtMost, OpChanged}

// Valid reports whether o is an operator this build knows.
func (o Op) Valid() bool { return slices.Contains(Ops, o) }

// valued reports whether o compares against a value.
func (o Op) valued() bool {
	return o == OpEquals || o == OpNotEquals || o == OpContains || o == OpAtLeast || o == OpAtMost
}

// Condition is what a reading must satisfy to pass.
type Condition struct {
	Op Op `json:"op"`
	// Value is the literal compared, at most [MaxValueBytes]; a number for
	// at_least and at_most.
	Value string `json:"value,omitempty"`
}

// Spec is one check, as a plan step or a watch names it. Only the fields of
// its kind are set; [Spec.Validate] refuses the rest.
type Spec struct {
	Kind Kind `json:"kind"`

	// Route is engine_read's "GET /pattern", Path its wildcards' values, and
	// Field a JSON pointer (RFC 6901) into the answer. Field also picks one of
	// a vendor_probe's declared result fields, its first by default.
	Route string            `json:"route,omitempty"`
	Path  map[string]string `json:"path,omitempty"`
	Field string            `json:"field,omitempty"`

	// Integration names requirement's and vendor_probe's integration kind.
	Integration string `json:"integration,omitempty"`
	// Requirement is the requirement's field.
	Requirement string `json:"requirement,omitempty"`

	// Probe is one of the integration's declared probes, Target its
	// parameters' values.
	Probe  string            `json:"probe,omitempty"`
	Target map[string]string `json:"target,omitempty"`

	// URL is public_url's address on a company host.
	URL *URL `json:"url,omitempty"`

	// Seat is the seat an agent check asks, Ask what it is to verify, and
	// Item the work item that asks it, set by the engine once it exists.
	Seat string `json:"seat,omitempty"`
	Ask  string `json:"ask,omitempty"`
	Item string `json:"item,omitempty"`

	Cond Condition `json:"cond,omitzero"`
}

// URL is a public_url address: a company host with a path, or a Google Play
// app's store listing. Never a host or a query a model wrote.
type URL struct {
	// Host is one of the company's public hosts ([PublicHosts]).
	Host string `json:"host,omitempty"`
	// Path is held to the tail grammar an outside link's path is
	// ([outside.CheckPath]).
	Path string `json:"path,omitempty"`
	// Listing is a Google Play package the company holds, read at
	// play.google.com/store/apps/details?id=<package>.
	Listing string `json:"listing,omitempty"`
}

// Outcome is what a check came to.
type Outcome string

// The outcomes.
const (
	OutcomePassed Outcome = "passed"
	OutcomeFailed Outcome = "failed"
	// OutcomeUnknown is a reading that cannot say: a first reading kept as a
	// changed check's baseline, or a requirement the engine cannot see.
	OutcomeUnknown Outcome = "unknown"
	// OutcomePending is a reading of something still in progress (a run
	// queued or running, a rollout under way) that does not meet the
	// condition yet: neither passed nor failed.
	OutcomePending Outcome = "pending"
	// OutcomeError is a check that could not be made: the read was refused
	// or failed.
	OutcomeError Outcome = "error"
)

// Valid reports whether o is an outcome this build knows.
func (o Outcome) Valid() bool {
	return slices.Contains([]Outcome{OutcomePassed, OutcomeFailed, OutcomeUnknown, OutcomePending, OutcomeError}, o)
}

// Result is one evaluation of a check.
type Result struct {
	Outcome Outcome `json:"outcome"`
	// Said is the engine's sentence: "The latest run of deploy.yml on main
	// succeeded."
	Said string `json:"said"`
	// Observed is the typed value read, "" where the value is words or none
	// was read.
	Observed string `json:"observed,omitempty"`
	// Digest identifies the value read, so a changed check compares readings
	// without keeping words. Never shown.
	Digest string    `json:"digest,omitempty"`
	At     time.Time `json:"at"`
}

// The bounds a spec is held to.
const (
	// MaxValueBytes bounds a condition's value: a status, a version or a
	// short literal to find.
	MaxValueBytes = 200
	// MaxAskBytes bounds what an agent check asks: one line.
	MaxAskBytes = 200
	// MaxFieldBytes bounds a JSON pointer.
	MaxFieldBytes = 200
	// MaxTargetValueBytes bounds one probe parameter's value.
	MaxTargetValueBytes = 200
)

// The refusals a spec's validation and evaluation wrap. ErrUnread is a check
// whose read did not happen this time (the requirement route could not reach
// the vendor): it says nothing either way, where the others are a check that
// cannot be made as written.
var (
	ErrInvalid  = errors.New("check: the check is not valid")
	ErrNotBound = errors.New("check: the target is not one the company holds")
	ErrUnread   = errors.New("check: the read did not happen this time")
)

// typedValue is the shape of a string Observed may carry: a status, an id, a
// version, a sha or an instant, never a sentence.
var typedValue = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,63}$`)
})

// Typed reports whether s may be shown as an observed value.
func Typed(s string) bool { return typedValue().MatchString(s) }
