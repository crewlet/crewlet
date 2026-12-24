package authz

import (
	"context"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// Policy is what one route requires, declared where the route is mounted.
//
// IT TRAVELS WITH THE REGISTRATION, which is the whole design. The
// alternative is a middleware that decides from the request — and a
// middleware runs BEFORE the mux matches, so `r.Pattern` is empty there and
// anything it decided from would be a second router that has to agree with
// ServeMux about which handler runs. That divergence is not hypothetical: it
// is the prefix rule this replaces, where `/worklet/items/` and
// `/worklet/items/{key}/purge` were one gate because one is a prefix of the
// other.
type Policy struct {
	// Action is the verb this route asks for. Its zero is invalid and
	// [Handle] refuses it, so a route mounted without one is a build
	// failure rather than an open door.
	Action Action

	// Object builds the object from the matched request. Nil means the
	// action needs no object beyond its own kind — every [ClassEverybody],
	// [ClassApp] and [ClassAdmin] route — and a class that
	// reads a field of an absent object refuses with [ReasonUnnamed] rather
	// than guessing.
	Object func(*http.Request) Object

	// Absent is what a PUT to this route's address does where the address
	// holds nothing: it creates it, or it is refused and the member is added
	// elsewhere. Nil for every other route. See [Absent].
	Absent *Absent

	// Effect is what a POST to this route does to what its path names: it
	// creates, rewrites, destroys or only reads it. Every POST declares one
	// (a walk in internal/api holds them), and no other method may. See
	// [Effect].
	Effect Effect

	// DryRun says the write answers `?dry_run=true` as a check: the same
	// request, judged in the same order, that stores, activates and publishes
	// nothing. See [Policy.Checked].
	DryRun bool

	// Summary says the write records a revision summary for the history, which
	// it reads from the `X-Summary` header or a top-level `_summary` key in its
	// JSON body, and refuses a write without one. See [Policy.Summarised].
	Summary bool

	// Replaces says the write is a PUT that stores its body as the whole
	// object at its address, in the shape the GET on the same address
	// answers, so a field the body leaves out is removed. See
	// [Policy.Replacing].
	Replaces bool
}

// Absent is a PUT route's answer to an address that holds nothing, DECLARED
// WHERE THE ROUTE IS MOUNTED so its handler and every reader of the route
// table agree.
//
// Its reader is the Dashboard Assistant's preview (internal/assistant/catalog):
// a PUT whose read found nothing is proposed as a create only where the route
// creates, else refused with the route's sentence about where one is added;
// learned only from the write, the person would approve what the API refuses.
// Asking with `dry_run=true` instead would put a PUT on a read grant (GET and
// HEAD only, ADR-0050); a route ignoring the flag would write.
type Absent struct {
	// Creates says a write there creates what it names, sent create-only
	// (`If-None-Match: *`) by a caller that must not replace one a racer
	// added.
	Creates bool
	// Elsewhere is where a member is added instead, for a route that does
	// not create by address: the sentence its handler refuses with.
	Elsewhere string
}

// CreatesWhenAbsent declares a PUT route that creates what its address names.
func CreatesWhenAbsent() *Absent { return &Absent{Creates: true} }

// AddedElsewhere declares a PUT route that does not create by address, and
// where a member is added instead.
func AddedElsewhere(where string) *Absent { return &Absent{Elsewhere: where} }

// WhenAbsent is p declaring what a PUT to an empty address does.
func (p Policy) WhenAbsent(a *Absent) Policy {
	p.Absent = a
	return p
}

// Effect is what a POST does to what its path names, DECLARED WHERE THE ROUTE
// IS MOUNTED beside [Absent], for the same reader: the Dashboard Assistant's
// preview of a generic change (internal/assistant/catalog) titles a change and
// rates its risk by it.
//
// THE METHOD SAYS IT FOR EVERY OTHER WRITE: a PUT replaces what its address
// holds, a PATCH merges into it and a DELETE takes it away. A POST's says
// nothing, and read off its method the assistant called every POST a create,
// so a person approving a purge read "Create purge" under "Approve and
// create", in the ordinary tone, with no word that anything goes for good.
// Only the route knows which it is, so the route says.
type Effect string

const (
	// EffectCreates is a POST that adds a record: a member of the collection
	// its path names (a task, a page, a view), or one beneath the record it
	// names (a comment, a version, an upload).
	EffectCreates Effect = "creates"
	// EffectRewrites is a POST that acts on what its path names and keeps
	// it: a rename, a restore, a move, a revert, a fleet gesture that can be
	// taken back.
	EffectRewrites Effect = "rewrites"
	// EffectDestroys is a POST that destroys what its path names, or a part
	// of it, for good: a purge, an erase, a prune, a member taken out of the
	// fleet's broker, sessions ended.
	EffectDestroys Effect = "destroys"
	// EffectReads is a POST that changes nothing: its body is a question too
	// large or too sensitive for a URL (the files a publish would take, the
	// names of the secrets to reveal, a credential to try at its vendor).
	EffectReads Effect = "reads"
	// EffectCalls is the act route's: a POST that calls the tool its path
	// names, which alone decides what changes. The act route decides inside
	// its handler and is mounted outside every [Router], so the table that
	// binds it says so (internal/api's AssistantRoutes), and no route
	// mounted here may.
	EffectCalls Effect = "calls"
)

// Effects are the five, in declaration order.
var Effects = []Effect{EffectCreates, EffectRewrites, EffectDestroys, EffectReads, EffectCalls}

// Valid reports whether e is an effect this build knows.
func (e Effect) Valid() bool { return slices.Contains(Effects, e) }

// Creating is p declaring that its POST adds a record ([EffectCreates]).
func (p Policy) Creating() Policy {
	p.Effect = EffectCreates
	return p
}

// Rewriting is p declaring that its POST acts on what its path names and keeps
// it ([EffectRewrites]).
func (p Policy) Rewriting() Policy {
	p.Effect = EffectRewrites
	return p
}

// Destroying is p declaring that its POST destroys what its path names, or a
// part of it, for good ([EffectDestroys]).
func (p Policy) Destroying() Policy {
	p.Effect = EffectDestroys
	return p
}

// Reading is p declaring that its POST changes nothing ([EffectReads]).
func (p Policy) Reading() Policy {
	p.Effect = EffectReads
	return p
}

// Checked is p declaring that its write answers `?dry_run=true` as a check
// (ADR-0055).
//
// DECLARED WHERE THE ROUTE IS MOUNTED, beside [Absent], for the same reader:
// the assistant's preview runs the route's own check before drawing a card,
// so a body the route would refuse is told to the model at once, not found
// after the person approved. A route that says nothing is never asked: only
// one that reads the flag stores nothing for it.
//
// A CHECK IS DECIDED AS THE WRITE, at the read's proof ([IsCheck]): same
// verb, class, app and assistant column, without the step-up, since it
// changes nothing.
func (p Policy) Checked() Policy {
	p.DryRun = true
	return p
}

// Summarised is p declaring that its write requires a revision summary, read
// from `X-Summary` or a top-level `_summary` key in its JSON body. The
// assistant's generic change carries one in the body, which the proposal's
// digest binds, so the history line is the one the person approved.
func (p Policy) Summarised() Policy {
	p.Summary = true
	return p
}

// Replacing is p declaring that its PUT replaces the whole object at its
// address with the body, the object being the one the GET on the same address
// answers: whatever that representation holds and the body leaves out is
// removed.
//
// DECLARED WHERE THE ROUTE IS MOUNTED, beside [Policy.Checked], for the same
// reader: the Dashboard Assistant's preview of a generic change compares the
// body with the representation it read, and a field the body would drop by
// omission is never approved by accident (ADR-0055). A route whose GET answers
// fields its PUT does not take (a version, a timestamp) does not declare it,
// because there a missing field is not a removal.
func (p Policy) Replacing() Policy {
	p.Replaces = true
	return p
}

// DryRunQuery is the query parameter a [Policy.Checked] route reads.
const DryRunQuery = "dry_run"

// IsCheck reports a request that asks a check of a route declaring one:
// `dry_run` given exactly once, as exactly `true`, on a [Policy.Checked]
// route. Any other spelling is the route's own refusal, never a check.
func IsCheck(r *http.Request, p Policy) bool {
	return p.DryRun && AsksCheck(r)
}

// AsksCheck reports a request whose query asks a check, whatever route it
// reaches: `dry_run` given exactly once, as exactly `true`.
func AsksCheck(r *http.Request) bool {
	values, given := r.URL.Query()[DryRunQuery]
	return given && len(values) == 1 && values[0] == "true"
}

// writeFormProblem says why a route's [Policy.DryRun] or [Policy.Summary]
// cannot be mounted, or "".
func writeFormProblem(pattern string, p Policy) string {
	method, _, _ := strings.Cut(pattern, " ")
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return ""
	}
	if p.DryRun || p.Summary {
		return "declares a check or a revision summary, which only a write has"
	}
	return ""
}

// replacesProblem says why a route's [Policy.Replaces] cannot be mounted, or
// "": only a PUT replaces what its address holds.
func replacesProblem(pattern string, p Policy) string {
	if method, _, _ := strings.Cut(pattern, " "); p.Replaces && method != http.MethodPut {
		return "declares that it replaces what its address holds, which only a PUT does"
	}
	return ""
}

// absentProblem says why a route's [Absent] cannot be mounted, or "".
func absentProblem(pattern string, a *Absent) string {
	method, _, _ := strings.Cut(pattern, " ")
	switch {
	case a == nil:
		return ""
	case method != http.MethodPut:
		return "declares what an empty address does, which only a PUT's address has"
	case a.Creates == (strings.TrimSpace(a.Elsewhere) != ""):
		return "declares an empty address both created and added elsewhere, or neither"
	}
	return ""
}

// effectProblem says why a route's [Effect] cannot be mounted, or "": only a
// POST's method says nothing of what it does, and a route mounted here never
// calls a tool ([EffectCalls] is the act route's alone).
func effectProblem(pattern string, e Effect) string {
	method, _, _ := strings.Cut(pattern, " ")
	switch {
	case e == "":
		return ""
	case method != http.MethodPost:
		return "declares what a POST does, which its method already says"
	case !e.Valid() || e == EffectCalls:
		return "declares the effect " + strconv.Quote(string(e)) + ", which a route " +
			"mounted here does not have"
	}
	return ""
}

// Guard decides a request, and is what [Handle] wraps a route with.
//
// A SEAM RATHER THAN A CALL TO [Decide]: the principal comes from the request
// context and the chart from the running engine, neither of which this
// package holds, and both of which a test wants to write down.
type Guard func(r *http.Request, p Policy) Decision

// ContextGuard is the [Guard] every surface builds that takes its caller from
// the request context — the principal internal/api's guard resolved — and its
// lead relations from chart.
//
// ONE FUNCTION RATHER THAN A COPY PER SURFACE: the clause easy to drop is
// that a caller this node could not RESOLVE is decided UNKNOWN, never as the
// zero principal, which is a 403 naming a grant the caller may hold, on every
// request while the identity estate is unreadable.
//
// A surface whose rules ask no relation passes [NoChart], which says so where
// a nil would look like an omission. clock is the surface's fleet clock, which
// decides a request no route pinned a reading on ([DecidedAt]).
func ContextGuard(chart Chart, clock fleettime.Clock) Guard {
	return func(r *http.Request, p Policy) Decision {
		principal, how := iam.From(r.Context())
		if how == iam.Unknown {
			return Decision{Err: iam.Reason(r.Context())}
		}
		check := Checking(r.Context()) || IsCheck(r, p)
		// A READ GRANT SENDS A WRITE'S METHOD ONLY AS A CHECK of a route
		// that declares one (ADR-0055). The edge admits such a grant's
		// write method only with `dry_run=true`, which says nothing about
		// whether the route reads it; this is where the route's own
		// declaration is asked, so a route that would ignore the flag and
		// write is never reached.
		if assistedRead(principal) && !readMethod(r.Method) && !check {
			return Decision{Reason: ReasonAssistScope}
		}
		// THE ENGINE'S OWN REQUEST sends a write's method only on a verb it may
		// take alone: a POST decided by a verb that reads still does something.
		if alone, _ := AloneOf(p.Action); principal.Kind == iam.KindEngine &&
			!readMethod(r.Method) && !alone {
			return Decision{Reason: ReasonNotAlone}
		}
		var object Object
		if p.Object != nil {
			object = p.Object(r)
		}
		// AT THE REQUEST'S INSTANT: how recently the caller proved who
		// they are is judged when they asked, against the ceiling the
		// guard composed for this very request — and every later check
		// of the same request is judged on that same reading
		// ([DecidedAt]).
		return decide(r.Context(), principal, p.Action, object, chart,
			DecidedAt(r.Context(), clock), check)
	}
}

// CallersOwnRecord is the caller's own record ([iam.RecordOwner]), the object
// a person's verb about a seat is admitted on before the handler has read the
// seat: a principal that has a record is admitted to it by its verb's self
// arm, and the handler decides the verb again on the seat once it knows it.
//
// ONE FUNCTION, because every route of that shape (a held call's answer, a
// person's tracker verbs) needs this rule, and a copy that built the object
// another way would admit a caller on a record that is not theirs.
func CallersOwnRecord(r *http.Request) Object {
	principal, _ := iam.From(r.Context())
	return Object{Kind: KindPerson, Owner: iam.RecordOwner(principal)}
}

// decidedAtKey carries the fleet-time reading a request's route was decided
// on.
type decidedAtKey struct{}

// DecidedAt is the clock a request is decided on: the ONE reading of the
// fleet's time its route pinned ([fleettime.Clock.Pinned]), which every
// [Router] route stamps on the request before its guard runs, or own, the
// surface's fleet clock, pinned here, for a context no route decided.
//
// ONE READING FOR EVERY CHECK OF ONE REQUEST: a handler decides more than its
// route did ([Admit], each part of a configuration write), and each on a live
// clock could find stale a proof the route accepted.
//
// FOR A DECISION ABOUT THE REQUEST ITSELF, never one made later on its
// behalf: an open socket's watch is decided again whenever a credential
// moves, on the surface's live clock at that moment.
func DecidedAt(ctx context.Context, own fleettime.Clock) fleettime.Clock {
	if at, ok := RouteInstant(ctx); ok {
		return at
	}
	return own.Pinned()
}

// RouteInstant is the pinned reading a [Router] route stamped on the request,
// and whether one did: [DecidedAt] for a surface that keeps its own clock
// where no route decided — a gate a tool reaches too, whose clock a test
// sets.
func RouteInstant(ctx context.Context) (fleettime.Clock, bool) {
	at, ok := ctx.Value(decidedAtKey{}).(fleettime.Clock)
	return at, ok
}

// decidedNow stamps a request's context with one reading of clock, pinned,
// which its route is decided on, keeping one an outer route already stamped:
// a surface mounted behind another router is the same request, decided on
// the first.
func decidedNow(ctx context.Context, clock fleettime.Clock) context.Context {
	if _, stamped := RouteInstant(ctx); stamped {
		return ctx
	}
	return context.WithValue(ctx, decidedAtKey{}, clock.Pinned())
}

// Admit decides one more verb from INSIDE a handler the router already
// admitted, and answers the refusal itself when there is one. It reports
// whether the handler may go on.
//
// FOR A QUESTION THE PATTERN CANNOT ASK. A route is mounted at the verb its
// pattern names; whether the request ALSO needs another is sometimes only
// visible once it is read — `?reveal=true` on a credential, a setup
// submission that turns out to carry one. Both questions go to the same guard
// over the same table, so this is the route's policy asked twice rather than
// a second gate with rules of its own, and its refusal is the router's.
func Admit(w http.ResponseWriter, r *http.Request, guard Guard, p Policy) bool {
	d := guard(r, p)
	if d.Unknown() || !d.Allowed {
		EnvelopeRefusal(w, r, p, d)
		return false
	}
	return true
}

// Refusal renders a request the guard did not admit: refused, or undecidable.
//
// A SEAM because the WORDING of a refusal belongs to the surface that owns the
// verb, not to the router that happened to stop it. A surface whose verbs are
// also tools answers in the tools' own sentence, so a person reading a 403 and
// a model reading a refused call read the same words — and a router that wrote
// its own sentence would be the one place the two diverged. The decision is
// still the router's alone: this is handed a refusal and can only render it.
type Refusal func(w http.ResponseWriter, r *http.Request, p Policy, d Decision)

// Mux is the part of *http.ServeMux registration uses, declared here so a
// test can pass a recorder and walk what was mounted.
type Mux interface {
	Handle(pattern string, h http.Handler)
}

// PolicyMux is a [Mux] that is also told the policy each route is mounted
// with, once the route is registered on it.
//
// FOR A TABLE THAT KEEPS EVERY PATTERN. internal/api's route table lists every
// route it is handed, and a walk over the guarded routes (the Dashboard
// Assistant's catalogue walk, which must classify each one by its verb) needs
// the verb beside the pattern, which only the router held. Reporting it to
// the mux keeps one table of both rather than a second list of verbs.
type PolicyMux interface {
	Mux
	MountedWith(pattern string, p Policy)
}

// Within is a mux that mounts every route on inner and reports each policy to
// outer: for a surface that serves its routes behind a sub-mux of its own (one
// wrapper round all of them) while the table it is mounted on keeps their
// verbs. Where outer keeps no policies it is inner itself.
func Within(inner, outer Mux) Mux {
	keeper, ok := outer.(PolicyMux)
	if !ok {
		return inner
	}
	return within{Mux: inner, outer: keeper}
}

// within is [Within]'s mux.
type within struct {
	Mux
	outer PolicyMux
}

func (w within) MountedWith(pattern string, p Policy) { w.outer.MountedWith(pattern, p) }

// Router mounts guarded routes and remembers every pattern it mounted.
//
// THE MOUNT IS THE ONLY READER OF r.Pattern, which is what makes the gate and
// the handler the same decision: the wrapper closes over the policy of the
// pattern it was registered for, so there is no lookup at request time and no
// way for the two to disagree. A pattern reached without a policy cannot
// exist, because the only way to mount one is through here.
type Router struct {
	mux    Mux
	guard  Guard
	refuse Refusal
	clock  fleettime.Clock

	mu       sync.Mutex
	policies map[string]Policy
}

// NewRouter wraps a mux so every route mounted through it is guarded, each
// request decided on one reading of clock, the engine's FleetTime()
// ([DecidedAt]).
//
// A ZERO CLOCK IS NEVER THE WALL CLOCK: each surface's constructor refuses
// one by name, and a router built around one anyway panics on its first
// request (a zero Clock's read). Not here, at mounting: a surface's zero
// value lists its routes for the route walks without serving any.
func NewRouter(mux Mux, guard Guard, clock fleettime.Clock) *Router {
	return &Router{mux: mux, guard: guard, refuse: EnvelopeRefusal, clock: clock,
		policies: map[string]Policy{}}
}

// Refusing replaces how a refusal is RENDERED, and nothing about whether one
// is made. Set before the first mount; see [Refusal].
//
// A NIL REFUSAL KEEPS [EnvelopeRefusal] rather than writing nothing, because a
// wrapper that stopped a request and wrote no status would answer 200 with an
// empty body — a refusal that reads, to every client, as the write landing.
func (t *Router) Refusing(render Refusal) *Router {
	if render != nil {
		t.refuse = render
	}
	return t
}

// RetryUndecidedSeconds is the `Retry-After` on a request this node could not
// decide, in seconds.
//
// TWO, the value the identity surface gives its own 503s — and the one the work
// surface takes from here rather than keeping a copy — and for its reason: what
// the caller waits for is this node applying the company it is one activation
// behind, or its identity read coming back — the scale of one batch, not of an
// outage. Longer leaves a person staring at a screen
// that could already answer; shorter turns a lagging node's every open tab
// into a retry storm against the node least able to take it.
const RetryUndecidedSeconds = 2

// EnvelopeRefusal is the rendering every surface that states no wording of its
// own gets: the engine's refusal envelope, NOT [net/http.Error]'s `text/plain`
// (unreadable to clients, and its 503 lacks `Retry-After`).
//
//   - UNKNOWN IS NOT A REFUSAL: `503 unavailable` with a `Retry-After`, never
//     a 403 sending somebody after an authority they hold (package doc).
//   - A REFUSAL is a 403 in the code [RefusalFields] gives it.
//   - THE DASHBOARD ASSISTANT on a human-only verb: `unauthorized` with the
//     `assist_refused` reason and, as `detail`, the verb family's sentence
//     ([AssistNeverSentence]) for the model; the card says the reason's own.
//   - NO RELATION to an artifact ([Decision.NotFound]): `404 not_found`, as
//     for an id nothing holds, so it cannot say whether the artifact exists.
func EnvelopeRefusal(w http.ResponseWriter, _ *http.Request, p Policy, d Decision) {
	if d.Unknown() {
		httpjson.Unavailable(w, httpjson.CodeUnavailable, RetryUndecidedSeconds)
		return
	}
	status, code, detail := RefusalFields(d)
	if d.Reason == ReasonAssistRefused {
		// THE PERSON IS TOLD WHY IT STAYS WITH THEM, and where they do it,
		// in the sentence the human-only list gives the verb's family: the
		// assistant hands `detail` to its model, which tells them in its reply.
		if tell := AssistNeverSentence(p.Action); tell != "" {
			detail["detail"] = tell
		}
	}
	httpjson.FailWithFields(w, status, code, detail)
}

// RefusalCode is the status and the code any decision the router did not
// admit is answered with, an unknown included: 503 `unavailable` for a
// decision this node could not reach, and [RefusalFields]' own status and
// code for every refusal. It is for a surface that renders a refusal in a form
// of its own — a git route's one line of text — so that surface and a JSON
// route say the same status under the same code: it READS the one mapping
// rather than spelling a second, and the unknown arm is [EnvelopeRefusal]'s.
func RefusalCode(d Decision) (int, httpjson.Code) {
	if d.Unknown() {
		return http.StatusServiceUnavailable, httpjson.CodeUnavailable
	}
	status, code, _ := RefusalFields(d)
	return status, code
}

// Handle mounts one guarded route.
//
// It REFUSES at mount time rather than at request time: an empty action, an
// action this build has no rule for, or a pattern mounted twice are all
// mistakes a person makes while writing the route table, and every one of
// them is invisible afterwards. Reported rather than panicking, because the
// caller is a route table that can collect them and name all of them at once.
func (t *Router) Handle(pattern string, p Policy, h http.Handler) error {
	switch {
	case strings.TrimSpace(pattern) == "":
		return ErrNoPattern
	case p.Action == "":
		return newPolicyError(pattern, "names no action")
	}
	if _, known := ruleOf(p.Action); !known {
		return newPolicyError(pattern,
			"names the action "+string(p.Action)+", which this build has no rule for")
	}
	if problem := absentProblem(pattern, p.Absent); problem != "" {
		return newPolicyError(pattern, problem)
	}
	if problem := effectProblem(pattern, p.Effect); problem != "" {
		return newPolicyError(pattern, problem)
	}
	if problem := writeFormProblem(pattern, p); problem != "" {
		return newPolicyError(pattern, problem)
	}
	if problem := replacesProblem(pattern, p); problem != "" {
		return newPolicyError(pattern, problem)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.policies[pattern]; dup {
		return newPolicyError(pattern, "is mounted twice")
	}
	t.policies[pattern] = p
	t.mux.Handle(pattern, t.wrap(p, h))
	if keeper, ok := t.mux.(PolicyMux); ok {
		keeper.MountedWith(pattern, p)
	}
	return nil
}

// Patterns is every pattern mounted through this router, sorted.
//
// WHAT THE WALK READS. It sees only what this router mounted, which is the
// limit worth stating: a route registered straight on the mux is invisible
// here, and the gate against that is that internal/api holds no other
// reference to its mux.
func (t *Router) Patterns() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Sorted(maps.Keys(t.policies))
}

// PolicyFor reports the policy a pattern was mounted with.
func (t *Router) PolicyFor(pattern string) (Policy, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.policies[pattern]
	return p, ok
}

// wrap is the guard around one route's handler, stamping the request with the
// reading it is decided on first ([DecidedAt]).
func (t *Router) wrap(p Policy, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ONE CONTEXT, derived from the request's own and set once: the
		// reading the route is decided on, and whether the request is a check.
		ctx := decidedNow(r.Context(), t.clock)
		if IsCheck(r, p) {
			// A CHECK FOR THE WHOLE REQUEST, so the handler's own decisions
			// are asked as the route's was ([WithCheck]).
			ctx = WithCheck(ctx)
		}
		r = r.WithContext(ctx)
		d := t.guard(r, p)
		if d.Unknown() || !d.Allowed {
			t.refuse(w, r, p, d)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// CanonicalPath refuses a request whose path is not already in canonical form.
//
// # It is OUTSIDE the mux, and it has to be
//
// ServeMux answers a 307 ITSELF for a literal `..`, `.` or `//` before it
// matches, so no handler's check sees that path. REFUSED, NOT REDIRECTED: a
// redirect arrives with the decision unmade. BOTH SPELLINGS ARE CHECKED: the
// decoded one catches `/worklet/items/%2e%2e/config`, whose escaped form is
// clean and which ServeMux matches by segment (key `..`); what decides
// OUTSIDE the mux on the decoded `r.URL.Path` (`auth.Unguarded`, the drain
// gate) reads `/webhooks/../config`, an exempt prefix: two readers
// disagreeing about one request.
func CanonicalPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, decoded := r.URL.EscapedPath(), r.URL.Path
		if raw != cleanPath(raw) || decoded != cleanPath(decoded) {
			httpjson.Fail(w, http.StatusBadRequest, httpjson.CodeNonCanonicalPath)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cleanPath is path.Clean with the trailing slash kept.
//
// KEPT, because ServeMux treats `/worklet/items/` and `/worklet/items` as different
// patterns and path.Clean drops the slash — so comparing against a cleaned
// path without it would refuse every legitimately slash-terminated route.
func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	out := path.Clean(p)
	if strings.HasSuffix(p, "/") && !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}
