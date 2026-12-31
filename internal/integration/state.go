package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/textcut"
)

// State is one integration's standing, as the fleet holds it.
//
// # Why the fleet holds it at all
//
// The loop is a singleton, so one node writes this. But the node that READS
// it is usually a different one: the dashboard and the REST API answer from
// whichever node serves ingress, and an operator running `-roles ingress`
// has split those onto separate hosts on purpose. On the node's own database
// this would be invisible from the surface that exists to show it, which is
// the same failure the control plane's activation pointer was built to
// remove.
type State struct {
	Kind Kind `json:"kind"`

	// Module names the installed module this connection is to, and is empty
	// for a surface the engine has built in. It is how a node tells a
	// connection that has left the document, whose row goes, from a surface
	// only a newer build knows, whose row is that build's.
	Module string `json:"module,omitempty"`

	// Report is the last pass's conclusion, and the only field an operator
	// reads directly.
	Report Report `json:"report"`

	// Findings is EVERYTHING the last pass observed (as far as its record
	// keeps, [FitFindings]), not only the one [Classify] promoted into
	// Report, and the promoted one is FIRST: see [Promote]. The report says
	// what to do next and these what is wrong, different questions the
	// moment more than one thing is.
	//
	// NEVER ON THE STATUS: a fold carries them to [CoordStore.RecordPass],
	// which stores them as their own record, and a reader that needs them
	// attaches the record FindingsRecord names ([CoordStore.LoadFindings]).
	Findings []Finding `json:"-"`

	// FindingsRecord names the findings record on the status, with what a
	// reader of the status alone needs to know of it.
	FindingsRecord FindingsRecord `json:"findings_record,omitzero"`

	// FindingsUnread is a reader's: it asked for the findings and the record
	// FindingsRecord names was not there, or held other bytes (a pass wrote
	// between its two reads). Findings is then nil and says nothing.
	FindingsUnread bool `json:"-"`

	// FindingsReading is a reader's too, beside FindingsUnread: the record is
	// being read and not in hand yet, which is no failure of the read.
	FindingsReading bool `json:"-"`

	// Version is what this state was read as, a surface nothing is recorded
	// of included, and what a write of it replaces ([ErrMoved]).
	Version uint64 `json:"-"`

	// Outcome is how the loop read Report. Stored rather than recomputed so
	// a reader sees the value the schedule was actually derived from, even
	// when a later build would classify the same report differently.
	Outcome Outcome `json:"outcome"`

	// Attempts counts consecutive passes that did not settle, and is what
	// the backoff is computed from. Reset the moment one does. A pass that
	// somebody asked for before one was due is not counted ([State.paced]).
	Attempts int `json:"attempts"`

	// LastError is the fault from the last pass that returned one, cleared
	// by any pass that does not. A FAULT IS NOT A FINDING: a finding is a
	// statement about the operator's world, and this is the engine or the
	// third-party app failing to look at it.
	LastError string `json:"last_error,omitempty"`

	// LastProblem is what LastError comes to in a person's words, empty
	// where nothing here knows ([Plain]). Its text is the engine's own.
	LastProblem string `json:"last_problem,omitempty"`

	// Unreached says that LastError is the third-party app giving no answer
	// ([Plain.Unreached]): nothing was refused, and nobody has anything to do.
	Unreached bool `json:"unreached,omitempty"`

	// TeardownHeldBy is what the last failed teardown pass was held by,
	// empty where none failed: the third-party app's half, or the company's
	// own settings refusing the revision that removes the integration
	// ([ErrBlockNotRemoved]). Stored beside LastError so a reader says which
	// without parsing the fault's text.
	TeardownHeldBy TeardownHold `json:"teardown_held_by,omitempty"`

	// LastAttemptAt and SettledAt are different questions and both are
	// asked. A row that keeps running and never settling reads nothing
	// like one nobody has looked at, and a single timestamp cannot tell
	// them apart.
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
	SettledAt     time.Time `json:"settled_at,omitzero"`

	// NextAttemptAt is when this integration becomes due again.
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`

	// Endpoint is the public base URL this surface was last set up
	// against, which its registration at the third-party app points at.
	//
	// WRITTEN SO IT CAN BE COMPARED WITH THE ADDRESS IN FORCE. A public
	// base moves (a tunnel restarts, a proxy goes in front). Where a pass
	// registers the hook it re-registers and this field follows. Where
	// NOTHING does, the registration points at a dead address, the surface
	// still reports ready, and the first symptom is an agent that stopped
	// replying. A stale one is an ingress fault a person fixes at the
	// third-party app, and the only evidence where the app lets nobody read
	// the address back.
	Endpoint string `json:"endpoint,omitempty"`

	// Disconnecting is set the moment somebody asks for removal, BEFORE
	// any teardown pass has set a phase; otherwise the screen shows a
	// connected integration until the first pass starts and a reader
	// presses Disconnect again. It also makes the teardown survive its own
	// failures: the intent lives on the fleet row, not the request, so a
	// third-party app refusing the delete leaves the surface disconnecting
	// and retrying rather than quietly connected again.
	Disconnecting bool `json:"disconnecting,omitempty"`

	// RemoveSeats carries the operator's answer to "also remove the
	// accounts Crewlet created". The engine's own webhooks come out
	// either way — it registered them and nothing else uses them — but
	// an account may be a person's colleague in that third-party app, so deleting
	// one is never inferred.
	RemoveSeats bool `json:"remove_seats,omitempty"`

	// RequestedBy is who asked for the integration to be taken away; every
	// teardown write (the revision dropping the block, cleared seat
	// credentials, deleted sealed values) is recorded under them.
	//
	// ON THE ROW, for Disconnecting's reason: the loop finishes the
	// teardown on whichever node holds its duty, long after the request
	// answered. Without it the dropped block's revision would name the
	// loop while a FORCED disconnect (inside the request) names the person.
	//
	// Written with the intent by its one writer ([AskTeardown]), from an
	// attribution that always names somebody.
	RequestedBy Requester `json:"requested_by,omitzero"`
}

// Requester is a party as a row records it: [iam.Actor], which carries no wire
// names of its own, in the three fields every trail records a write under.
type Requester struct {
	// Name is the author, Kind which of the four actor kinds it is, and
	// OperatorID the credential it acted through.
	Name       string        `json:"name,omitempty"`
	Kind       iam.ActorKind `json:"kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`
}

// RequesterOf is a party as a row records it.
func RequesterOf(by iam.Actor) Requester {
	return Requester{Name: by.Name, Kind: by.Kind, OperatorID: by.OperatorID}
}

// Actor is the party this row names, and false for a row that names nobody.
func (r Requester) Actor() (iam.Actor, bool) {
	if r.Name == "" {
		return iam.Actor{}, false
	}
	return iam.Actor{Name: r.Name, Kind: r.Kind, OperatorID: r.OperatorID}, true
}

// Reported is the report a reader should be shown.
//
// The stored one, except between Disconnect being pressed and the first
// teardown pass: the intent is set, no pass has written a phase, and the
// stored report is still the last RECONCILE's (usually ready), so a screen
// reading it shows a connected integration already asked to go.
//
// Derived rather than written at request time because the intent is the
// operator's and the phase is the loop's; writing a phase for the operator
// would claim a pass had run when none had.
func (s State) Reported() Report {
	if s.Disconnecting && s.Report.Phase != PhaseDisconnecting {
		return Report{
			Phase: PhaseDisconnecting, Actor: ActorEngine,
			Detail: "this integration is being removed",
		}
	}
	return s.Report
}

// Label is where the surface stands in the words a person reads: its reported
// phase's own ([Phase.Label]), but for one whose last pass got no answer from the
// third-party app. Its phase is a wait like any other, and "Trying again" doesn't
// say what for.
func (s State) Label() string {
	phase := s.Reported().Phase
	if s.Unreached && phase == PhaseActivating {
		return labelUnreached
	}
	return phase.Label()
}

// Observed reports whether a pass has ever said anything about this surface.
//
// A ROW IS NOT A REPORT. Two writers put rows here: a pass, which records
// a phase, and the setup write that stamps [State.Endpoint] for a surface
// whose address a person pasted at the app (internal/api/setupapi), leaving a
// row with one address and nothing else until its first pass. A reader treating
// that row as "the loop has reported" renders an EMPTY phase: a dashboard card
// with no state, on exactly the surfaces a person has to act on.
//
// The phase is the test, not a flag, because a phase is what a report IS, and
// a value a newer node wrote is still a phase to a reader that cannot name it.
func (s State) Observed() bool { return s.Reported().Phase != "" }

// TearingDown reports whether this surface is being taken away.
//
// Reads the INTENT rather than the phase, because the two are not the same
// for the first pass: the flag is set when somebody presses Disconnect and
// the phase only follows once a pass has run. A caller that watched the phase
// would treat the gap as a still-connected integration.
func (s State) TearingDown() bool {
	return s.Disconnecting || s.Report.Phase == PhaseDisconnecting
}

// Due reports whether this integration wants a pass at now.
func (s State) Due(now time.Time) bool { return !now.Before(s.NextAttemptAt) }

// MaxLastErrorLength bounds the fault text one state carries.
//
// A wrapped error chain from a third-party app client is a sentence or two; a
// client that pastes a response body into its error is a megabyte, and the
// status is held to its class's bound. Truncated rather than refused: the
// first sentence of a long error is the useful part, and dropping the whole
// write would lose the phase alongside it. Escaped text is halved again to
// fit ([encodeStatus]).
const MaxLastErrorLength = 2000

// MaxDetailLength bounds one finding's own sentence, and the report's.
//
// SMALLER THAN [MaxLastErrorLength] because there can be many: a finding
// PER SEAT, each in one surface's findings record. The same cap holds a
// finding's subject, title and remedy, and each name in its subject list, so
// every finding has a widest form ([FitFindings]).
//
// A sentence naming what is outstanding fits easily; this is a ceiling on a
// third-party app's prose, not a budget for the engine's own.
const MaxDetailLength = 500

// bound caps every piece of third-party text a status and its findings
// carry, and drops a link past [MaxActionURLBytes].
//
// AT THE BOUNDARY rather than in each vendor, because the limit belongs to
// what the records are written into and every vendor would have to remember
// it, which the two most recent once did not.
func bound(report Report, findings []Finding) (Report, []Finding) {
	report.Detail = textcut.Ellipsis(report.Detail, MaxDetailLength)
	report.ActionURL = keptLink(report.ActionURL)
	out := make([]Finding, len(findings))
	for i, f := range findings {
		for _, text := range []*string{&f.Subject, &f.Title, &f.Detail, &f.Remedy} {
			*text = textcut.Ellipsis(*text, MaxDetailLength)
		}
		f.ActionURL = keptLink(f.ActionURL)
		if f.Subjects != nil {
			f.Subjects = slices.Clone(f.Subjects)
			for j := range f.Subjects {
				f.Subjects[j] = textcut.Ellipsis(f.Subjects[j], MaxDetailLength)
			}
		}
		out[i] = f
	}
	return report, out
}

// keptLink is link, or nothing where it encodes past [MaxActionURLBytes].
func keptLink(link string) string {
	if raw, err := encodeRecord(link); err != nil || len(raw)-2 > MaxActionURLBytes {
		return ""
	}
	return link
}

// truncateError applies [MaxLastErrorLength].
//
// Through [textcut.Ellipsis] rather than a slice, and through textcut rather
// than a local helper: a plain detail[:n] splits whatever multi-byte
// character straddles the cut, which the KV's JSON encoding then replaces
// with U+FFFD, so a third-party app error carrying an accented message reaches the
// operator garbled rather than merely shortened. That rule already has one
// home in this tree and does not need a second, which is the whole reason
// textcut exists.
func truncateError(detail string) string {
	return textcut.Ellipsis(detail, MaxLastErrorLength)
}

// LogWhole puts on this node's log, WHOLE, everything the records a pass is
// about to write will carry shortened or leave out: a finding any of whose
// texts or subjects [bound] cuts or whose link it drops, one its record drops
// or cuts ([FitFindings]), each as the pass made it, and a fault past
// [MaxLastErrorLength].
//
// The records were the only place that text was written, so what a bound
// left out was lost. It is said once, where the pass ran, by both writers (the
// loop and the dashboard's pass) before the fold.
func LogWhole(ctx context.Context, kind Kind, findings []Finding, err error) {
	logWhole(ctx, kind, findings, err)
}

// logWhole is [LogWhole], and what it read of the cut, which a test holds
// linear in the findings.
func logWhole(ctx context.Context, kind Kind, findings []Finding, err error) *listSize {
	promoted := Promote(findings)
	_, bounded := bound(Report{}, promoted)
	l := newListSize(bounded)
	fitList(bounded, l)
	for i, f := range promoted {
		// EACH ONCE: a finding the record cut or dropped, as the pass made
		// it, whether or not a bound shortened it too.
		switch {
		case l.isCut(i):
			logFinding(ctx, "integration_finding_unkept", kind, f)
		case !f.Same(bounded[i]):
			logFinding(ctx, "integration_finding_shortened", kind, f)
		}
	}
	if err != nil && len(err.Error()) > MaxLastErrorLength {
		log.InfoContext(ctx, "integration_fault_shortened", "integration", kind,
			"bytes", len(err.Error()), "error", err.Error())
	}
	return l
}

// logFinding logs f whole under event: every field a record may cut or drop.
func logFinding(ctx context.Context, event string, kind Kind, f Finding) {
	log.InfoContext(ctx, event, "integration", kind, "finding", string(f.Kind),
		"subject", f.Subject, "seat", f.Seat, "subjects", f.Subjects, "title", f.Title,
		"detail", f.Detail, "remedy", f.Remedy, "action_url", f.ActionURL)
}

// Store is where the loop keeps what it found.
//
// Defined here, by the consumer, and kept to the three calls the loop makes.
// The coordination store is the implementation; nothing in this package knows
// that, which is what lets the worker be tested against a map.
type Store interface {
	// LoadIntegrations reads every integration's state, its status alone.
	//
	// RAISES rather than answering empty on an unreachable store. "No
	// integration has ever been reconciled" and "the store cannot be read"
	// send the loop down opposite paths: the first is a fleet that should
	// start converging, and the second is one that must not conclude
	// anything about a company it cannot see.
	LoadIntegrations(ctx context.Context) ([]State, error)

	// LoadIntegration reads ONE surface's status by its key, reporting
	// whether there is one to read; a fold replaces the findings unread.
	//
	// Separate from the plural read because only one use may be stale.
	// [Worker.Tick] reads every row once to decide what is DUE, which
	// tolerates being seconds old. Folding a pass's outcome into a row read
	// before the pass began does not: an operator's disconnect landing in
	// that window would be lost. So the fold's row is re-read here, under the
	// surface's own guard.
	//
	// found is false for a surface nobody has recorded anything about, an
	// ordinary answer. The state is of kind and carries its version either way.
	LoadIntegration(ctx context.Context, kind Kind) (state State, found bool, err error)

	// RecordPass records what a fold concluded, its findings and then the
	// status naming them ([CoordStore.RecordPass]), over the status the state
	// was loaded as; [ErrMoved] where that one is no longer there.
	RecordPass(ctx context.Context, state State) error

	// ForgetIntegration drops an integration's state once its block has
	// left the company document.
	//
	// Removing the block is the operator saying what the engine should
	// stop talking to. It is NOT a request to destroy the accounts,
	// memberships and webhooks a previous pass created: those stay until
	// somebody types the integration subcommand's decommission flag and reads
	// what it is about to delete. See this package's doc.
	ForgetIntegration(ctx context.Context, kind Kind) error
}

// Observe folds one pass's outcome into a state.
//
// THE SAME RULE WHATEVER RAN THE PASS: the loop's tick and an operator's
// button are one event, and two callers writing a row two ways is how it
// comes to disagree with its surface. So the outcomes live here.
//
// forget reports [ErrNotConfigured]: the block left the company document, so
// the row is removed; a status for a surface nobody configured would describe
// a gone integration in the fleet view.
//
// The caller says how long [Schedule.Next] waits from here, through [State.Again]: the
// cadence is the loop's business, and a pass run by hand does not lengthen it ([State.paced]).
func Observe(state State, kind Kind, findings []Finding, err error, now time.Time) (next State, forget bool) {
	was := state
	state.Kind = kind
	state.LastAttemptAt = now

	switch {
	case errors.Is(err, ErrNotConfigured):
		return state, true
	case err != nil:
		// A FAULT IS A WAIT. Almost every one is a third-party app briefly
		// unreachable, and none of the rest is fixed by giving up. The
		// findings are DROPPED rather than kept: a pass that failed did
		// not observe the world, and rendering a previous pass's
		// observations under this pass's timestamp would age a stale
		// answer into a current one.
		state.Report = Report{
			Phase: PhaseActivating, Actor: ActorEngine,
			Detail: "the last pass could not read this integration",
		}
		state.Findings, state.FindingsRecord = nil, FindingsRecord{}
		state.Attempts++
		state.failed(err)
	default:
		var all []Finding
		state.Report, all = bound(Classify(findings), Promote(findings))
		var counts FindingsRecord
		state.Findings, counts = FitFindings(all)
		owed := counted(all)
		counts.PersonOwes, counts.Naming, counts.Expiring = owed.PersonOwes, owed.Naming, owed.Expiring
		state.FindingsRecord = counts
		state.failed(nil)
		if state.Report.Phase == PhaseReady {
			state.Attempts = 0
			state.SettledAt = now
		} else {
			state.Attempts++
		}
	}
	state.Outcome = state.Report.Outcome()
	return state.paced(was, now), false
}

// paced is s, a pass's outcome folded into was, with its count and the next try as that pass
// leaves them. It began at now.
//
// A CHANGE OF WAIT RESTARTS THE COUNT, whoever asked for the pass: ten tries of an app that
// is away say nothing of how long to wait for a PERSON, whose brisk first waits they would skip.
//
// ONE THAT SOMEBODY ASKED FOR WHILE NONE WAS DUE COUNTS FOR NOTHING on the same wait, and the
// try that was to come still does. Whoever repairs something presses Check now, or saves, until
// it works: counted as the engine's own tries, those would have it look ever less often while
// somebody is at it, and an app that is back would wait out minutes that nobody had to.
func (s State) paced(was State, now time.Time) State {
	switch {
	case CadenceOf(s.Report) != CadenceOf(was.Report):
		s.Attempts, s.NextAttemptAt = min(s.Attempts, 1), time.Time{}
	case was.Due(now):
		s.NextAttemptAt = time.Time{}
	default:
		s.Attempts, s.NextAttemptAt = was.Attempts, was.NextAttemptAt
	}
	return s
}

// Again has the next look be at, or the one that still stands where that is sooner ([State.paced]).
func (s *State) Again(at time.Time) {
	if s.NextAttemptAt.IsZero() || at.Before(s.NextAttemptAt) {
		s.NextAttemptAt = at
	}
}

// ErrMoved is a status that is no longer the one a state was read as: another
// writer's, or taken away with the connection it was about. Nothing was
// written, and what the state holds is about nothing that still stands.
var ErrMoved = errors.New("integration: the recorded status is no longer the one that was read")

// AskTeardown records that an operator asked for this surface to be taken
// away, before any pass has run.
//
// A NAMED FOLD beside [Observe] and [ObserveTeardown]: a row means the same
// whether a tick or a button wrote it.
//
// IT CLEARS THE LAST RECONCILE'S FINDINGS: they describe a world being taken
// apart (a stale "turn it on again at the app" under Disconnecting says the
// operator has work to do). [ObserveTeardown] erases them on later passes, and
// Disconnecting ends only with the whole status, so they never matter again. NextAttemptAt is
// zeroed (DUE NOW) so the disconnect skips a reconciled row's backoff. BY is
// replaced by a later ask: the last to press Disconnect is who it is for.
func AskTeardown(state State, kind Kind, removeSeats bool, by iam.Actor) State {
	state.Kind = kind
	state.Disconnecting = true
	state.RemoveSeats = removeSeats
	state.RequestedBy = RequesterOf(by)
	state.NextAttemptAt = time.Time{}
	state.Attempts = 0

	state.Findings, state.FindingsRecord = nil, FindingsRecord{}
	state.failed(nil)
	state.TeardownHeldBy = ""
	state.Report = Report{
		Phase: PhaseDisconnecting, Actor: ActorEngine,
		Detail: "the engine is removing what this integration holds",
	}
	state.Outcome = state.Report.Outcome()
	return state
}

// ObserveTeardown records what a TEARDOWN pass concluded, and reports whether
// the surface is finished with.
//
// Separate from [Observe] because the same inputs reach opposite conclusions:
// a failed normal pass is a wait, a failed teardown must hold the surface in
// [PhaseDisconnecting] (the block is still in the document, so a normal pass
// would report it healthy), and a successful one ends the row.
//
// forget is true only on success. The caller removes the block in the same
// step, and the order matters: the block is the credential the teardown
// authenticates with, so removing it first would strand whatever the
// third-party app still holds.
func ObserveTeardown(state State, kind Kind, err error, now time.Time) (next State, forget bool) {
	was := state
	state.Kind = kind
	state.LastAttemptAt = now
	state.Disconnecting = true
	state.Findings, state.FindingsRecord = nil, FindingsRecord{}

	if err == nil {
		state.failed(nil)
		state.TeardownHeldBy = ""
		state.SettledAt = now
		state.Attempts = 0
		return state, true
	}

	// WHAT HELD IT IS SAID, in the report's sentence and as a value: a
	// revision the company's settings refused is nothing the third-party app
	// did, and a screen that blamed the vendor for it sent people to look
	// where nothing was wrong.
	state.TeardownHeldBy = TeardownHeldByVendor
	detail := "the last teardown pass could not finish"
	if errors.Is(err, ErrBlockNotRemoved) {
		state.TeardownHeldBy = TeardownHeldBySettings
		detail = "the company's settings refuse the change that removes this integration"
	}
	state.Report = Report{Phase: PhaseDisconnecting, Actor: ActorEngine, Detail: detail}
	state.Outcome = state.Report.Outcome()
	state.Attempts++
	state.failed(err)
	return state.paced(was, now), false
}

// failed keeps the fault a pass ended on, with what it comes to where somebody
// said that, or takes the last one away.
func (s *State) failed(err error) {
	s.LastError, s.LastProblem, s.Unreached = "", Problem(err), false
	if plain, ok := errors.AsType[*Plain](err); ok {
		s.Unreached = plain.Unreached
	}
	if err != nil {
		s.LastError = truncateError(err.Error())
	}
}

// Plain is a fault with what it comes to in a person's words, for one whose own
// text tells a person nothing: a transport's, or a program's. It reads as the
// fault itself wherever an error is read.
type Plain struct {
	// Says is a sentence: "Acme could not be reached: the address does not resolve."
	Says string
	Err  error

	// Unreached says that the third-party app gave no answer, so it refused nothing.
	Unreached bool

	// Failing says that it answered with an error of its own, so it refused nothing either.
	Failing bool
}

// Away reports that nobody has anything to do about the fault: the third-party app gave no
// answer, or an error of its own.
func (p *Plain) Away() bool { return p.Unreached || p.Failing }

func (p *Plain) Error() string { return p.Err.Error() }

// Unwrap is the fault.
func (p *Plain) Unwrap() error { return p.Err }

// Problem is what err comes to in a person's words, empty where nobody said that
// ([Plain]). A status and a pass's own record both take it from here, so one fault
// reads the same in both.
func Problem(err error) string {
	if plain, ok := errors.AsType[*Plain](err); ok {
		return truncateError(plain.Says)
	}
	return ""
}

// Because is err as the cause of what, a clause: "Acme's webhook is still there". Where err
// says what it comes to ([Plain]), so does this.
func Because(what string, err error) error {
	chain := fmt.Errorf("%s: %w", what, err)
	if plain, ok := errors.AsType[*Plain](err); ok {
		return &Plain{Says: what + ": " + plain.Says, Err: chain, Unreached: plain.Unreached, Failing: plain.Failing}
	}
	return chain
}

// TeardownHold is what a failed teardown pass was held by.
type TeardownHold string

// What holds a teardown.
const (
	// TeardownHeldByVendor is the third-party app's half: a call it refused
	// or did not answer.
	TeardownHeldByVendor TeardownHold = "vendor"
	// TeardownHeldBySettings is the company's settings refusing the revision
	// that removes the integration ([ErrBlockNotRemoved]).
	TeardownHeldBySettings TeardownHold = "settings"
)

// Valid reports whether h is a member of the closed set.
func (h TeardownHold) Valid() bool {
	return h == TeardownHeldByVendor || h == TeardownHeldBySettings
}
