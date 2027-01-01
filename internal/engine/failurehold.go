package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A turn failure that will happen again until a person changes something
// pauses its seat on its second time, rather than being redelivered into the
// same refusal until its deliveries run out (ADR-0117).

// failureKind is a turn failure a retry cannot cure.
type failureKind string

// The failures that will repeat, each the seat's own: its sandbox or its models.
const (
	failureSandboxSettings failureKind = "sandbox_configuration"
	failureSignInAddress   failureKind = "sign_in_address"
	failureModelsRefused   failureKind = "models_refused"
	failurePodGetsOut      failureKind = "pod_reaches_port_25"
)

// failureRules is the closed table of failures that pause their seat, each with
// what the pause says; a pod's says it of the machine it was on.
var failureRules = map[failureKind]string{
	failureSandboxSettings: "its sandbox could not start as configured, twice in a row",
	failureSignInAddress: "a settings file in its sandbox may name another address for its model's sign-in, " +
		"twice in a row",
	failureModelsRefused: "every model it can use refused its credential, twice in a row; " +
		"resume it once the credential is fixed",
	failurePodGetsOut: "its pod on %q reaches other mail servers at port 25, twice in a row; " +
		"it resumes by itself once your cluster keeps pods from that port",
}

// whyFailures classifies every [sandbox.Why]: an empty kind is a failure that
// waits on something outside the company, which a retry may outlast.
var whyFailures = map[sandbox.Why]failureKind{
	sandbox.WhyConfiguration:       failureSandboxSettings,
	sandbox.WhySignInAddress:       failureSignInAddress,
	sandbox.WhySetupUnavailable:    "",
	sandbox.WhyProviderUnavailable: "",
}

// repeatingFailure is the failure err is when a retry cannot cure it.
func repeatingFailure(err error) (failureKind, bool) {
	if _, out := errors.AsType[*podGetsOut](err); out {
		return failurePodGetsOut, true
	}
	if why, ok := sandbox.WhyOf(err); ok {
		kind := whyFailures[why]
		return kind, kind != ""
	}
	if modelsRefused(err) {
		return failureModelsRefused, true
	}
	return "", false
}

// modelsRefused is whether every member of the turn's chain refused its credential.
func modelsRefused(err error) bool {
	var refused *chain.Error
	if !errors.As(err, &refused) || len(refused.Failures) == 0 {
		return false
	}
	for _, f := range refused.Failures {
		if llm.KindOf(f) != llm.KindAuth {
			return false
		}
	}
	return true
}

// failureBasis fingerprints the settings kind's failure depends on for handle
// in c: the seat's models and the company's, its sandbox and the company's, both
// for a sign-in's address, or for a refused request the models and the company's
// tool servers. False for a kind this build does not know, as one a newer node
// recorded: what it waits on is that node's to say, so this one never lifts it.
func failureBasis(c *Company, handle string, kind failureKind) (string, bool) {
	if c == nil || c.Config == nil {
		return "", false
	}
	for role := range c.Config.EachRole() {
		if role.Seat().Handle() != handle {
			continue
		}
		var settings []any
		switch kind {
		case failureSandboxSettings, failureOutOfMemory:
			settings = []any{role.Sandbox, c.Config.Providers.Sandbox}
		case failureSignInAddress:
			// EITHER CLEARS IT: the address set at the entry, or a setup step that
			// puts another file there.
			settings = []any{role.Sandbox, c.Config.Providers.Sandbox, role.LLM, c.Config.Providers.LLM}
		case failureModelsRefused, failureContextExhausted:
			settings = []any{role.LLM, c.Config.Providers.LLM}
		case failureRequestRefused:
			// WHAT A REQUEST IS BUILT FROM: the models it is sent to and the
			// tool servers whose definitions it carries.
			settings = []any{role.LLM, c.Config.Providers.LLM, c.Config.MCPServers}
		case failurePodGetsOut:
			// WHAT MENDS IT IS IN NO SETTINGS ([Engine.liftPodPauses]), but without email, or
			// with boxes elsewhere, no pod is asked.
			settings = []any{role.Sandbox, c.Config.Providers.Sandbox, c.Config.EmailOn()}
		default:
			return "", false
		}
		raw, err := json.Marshal(settings)
		if err != nil {
			return "", false
		}
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:]), true
	}
	return "", false
}

// lastFailures is each seat's latest failure that will repeat, on this node,
// in the order its turns END: a seat running turns side by side (ADR-0169)
// repeats a failure when two endings in a row are it, and any of its turns
// that works ends the run of failures, as a seat whose models work is not one
// a retry cannot cure.
type lastFailures struct {
	mu   sync.Mutex
	last map[uuid.UUID]coord.SeatFailure
}

// repeat records f as seat's latest failure and reports whether it is the same
// failure on the same settings as the one before it.
func (l *lastFailures) repeat(seat uuid.UUID, f coord.SeatFailure) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[uuid.UUID]coord.SeatFailure{}
	}
	before, seen := l.last[seat]
	l.last[seat] = f
	return seen && before == f
}

// forget ends seat's run of failures: its turn worked, or failed otherwise.
func (l *lastFailures) forget(seat uuid.UUID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.last, seat)
}

// failureCleared is the dispatcher's [Dispatcher.FailureCleared]: a handle
// that names no seat has no run of failures to end.
func (e *Engine) failureCleared(handle string) {
	if seat, err := e.seatID(handle); err == nil {
		e.failures.forget(seat)
	}
}

// failureHold is the dispatcher's [Dispatcher.Failure]: a failure that will
// repeat pauses handle's seat on its second time in a row.
func (e *Engine) failureHold(ctx context.Context, handle string, failed error) (string, bool, error) {
	seat, err := e.seatID(handle)
	if err != nil {
		return "", false, err
	}
	kind, repeats := repeatingFailure(failed)
	if !repeats {
		e.failures.forget(seat)
		return "", false, nil
	}
	basis, known := failureBasis(e.Company(), handle, kind)
	if !known {
		e.failures.forget(seat)
		return "", false, nil
	}
	failure := coord.SeatFailure{Kind: string(kind), Basis: basis}
	if !e.failures.repeat(seat, failure) {
		return "", false, nil
	}
	says := failureRules[kind]
	if pod, out := errors.AsType[*podGetsOut](failed); out {
		says = fmt.Sprintf(says, pod.on)
	}
	return e.pauseForFailure(ctx, seat, handle, failure, says)
}

// pauseForFailure pauses seat for failure, which says is, as a person's pause holds
// it: the record is the fleet's, so a restart or another node holding the seat keeps it.
func (e *Engine) pauseForFailure(ctx context.Context, seat uuid.UUID, handle string,
	failure coord.SeatFailure, says string) (string, bool, error) {

	if e.backends == nil || e.backends.Fleet == nil {
		return "", false, nil
	}
	// THE CAUSE ALONE, as a sentence: who paused the seat is the record's own
	// `by` and `by_kind`, which every screen names beside the reason ("Paused
	// by the engine"), so the reason must not say it again.
	reason := strings.ToUpper(says[:1]) + says[1:] + "."
	answers := e.pauseAnswers()
	p, created, err := e.backends.Fleet.CreateSeatPause(ctx, coord.SeatPause{
		Seat: seat, By: engineActor, ByKind: iam.ActorSystem, Reason: reason, At: time.Now().UTC(),
		Failure: &failure,
	})
	if err != nil {
		return "", false, fmt.Errorf("engine: pause %s for %s: %w", handle, failure.Kind, err)
	}
	e.failures.forget(seat)
	if created {
		// IN THIS NODE'S COPY BEFORE THE WORK IS HANDED BACK, which the next
		// attempt at it is refused on ([Engine.failurePauseRefusal]).
		e.keepOwnPause(p, answers)
		log.InfoContext(ctx, "seat_failure_paused", "seat", handle, "failure", failure.Kind,
			"detail", "the seat takes no work until its settings change or a person resumes it")
		e.announceSeatPause(ctx, events.New(types.SeatPaused{Agent: seat.String(), AgentHandle: handle,
			RoleName: e.roleName(seat, handle), PausedBy: p.By, PausedByKind: string(p.ByKind),
			Reason: p.Reason, PausedAt: p.At}, events.TraceContext{}))
	}
	if err := e.holdPausedInbox(ctx, handle); err != nil {
		return "", false, fmt.Errorf("engine: hold %s's inbox for its pause: %w", handle, err)
	}
	return reason, true, nil
}

// engineActor is who a pause the engine takes or lifts names.
const engineActor = "engine"

// liftChangedFailurePauses lifts every failure's pause whose settings next
// changes: the change is what the failure waited on, and a failure that
// still holds pauses the seat again on its second time.
func (e *Engine) liftChangedFailurePauses(ctx context.Context, pass *clearing) {
	next := pass.next
	if next == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if !pass.current(ctx) {
		return
	}
	e.pauses.mu.Lock()
	var changed []coord.SeatPause
	for seat, p := range e.pauses.pauses {
		if p.Failure == nil || next.Org == nil || next.Org.AgentSeatByID(seat) == nil {
			continue
		}
		handle := next.Org.AgentSeatByID(seat).Handle()
		if basis, ok := failureBasis(next, handle, failureKind(p.Failure.Kind)); ok && basis != p.Failure.Basis {
			changed = append(changed, p)
		}
	}
	e.pauses.mu.Unlock()
	pass.unanswered(e.liftFailurePauses(ctx, next, changed, "the settings the failure depended on changed"))
}

// liftPodPauses lifts the pause of every seat whose pod reached port 25, now that this
// node has seen one kept in ([Engine.testEmailPods]). ONLY OF THE SEATS IT HOLDS, since it
// makes their pods: nodes in two clusters would lift and pause one in turn.
func (e *Engine) liftPodPauses(ctx context.Context) {
	var over []coord.SeatPause
	e.pauses.mu.Lock()
	for _, p := range e.pauses.pauses {
		if p.Failure != nil && failureKind(p.Failure.Kind) == failurePodGetsOut {
			over = append(over, p)
		}
	}
	e.pauses.mu.Unlock()
	c := e.Company()
	over = slices.DeleteFunc(over, func(p coord.SeatPause) bool {
		return c.Org.AgentSeatByID(p.Seat) == nil || !e.holdsSeat(p.Seat)
	})
	_ = e.liftFailurePauses(ctx, c, over, "the cluster keeps pods from port 25 again")
}

// liftFailurePauses lifts pauses of seats that c has, since detail. It ends at the
// first the store doesn't answer, which it logs and answers: the next would wait as long.
func (e *Engine) liftFailurePauses(ctx context.Context, c *Company, pauses []coord.SeatPause, detail string) error {
	for _, p := range pauses {
		lifted, err := e.backends.Fleet.DeleteSeatPause(ctx, p.Seat, p.Version)
		if err != nil {
			log.WarnContext(ctx, "seat_failure_pause_not_lifted", "agent_id", p.Seat.String(),
				"error", err.Error(), "detail", "the seat stays paused until this works another time, or a person resumes it")
			if errors.Is(err, coord.ErrUnavailable) {
				return err
			}
			continue
		}
		if !lifted {
			continue
		}
		handle := c.Org.AgentSeatByID(p.Seat).Handle()
		log.InfoContext(ctx, "seat_failure_pause_lifted", "seat", handle, "failure", p.Failure.Kind, "detail", detail)
		e.announceSeatPause(ctx, events.New(types.SeatResumed{Agent: p.Seat.String(), AgentHandle: handle,
			RoleName: e.roleName(p.Seat, handle), ResumedBy: engineActor,
			ResumedByKind: string(iam.ActorSystem), PausedBy: p.By, PausedByKind: string(p.ByKind),
			PausedAt: p.At}, events.TraceContext{}))
	}
	return nil
}

// roleName is what screens call seat: its role's name, or its handle.
func (e *Engine) roleName(seat uuid.UUID, handle string) string {
	if c := e.Company(); c != nil && c.Org != nil {
		if role := c.Org.AgentSeatByID(seat); role != nil {
			return role.Name
		}
	}
	return handle
}

// announceSeatPause publishes a pause or its lift the engine made, best effort:
// the pause is the coordination record, and a missing feed row is not a lost pause.
func (e *Engine) announceSeatPause(ctx context.Context, ev *events.Event) {
	ev.Source = engineActor
	if err := e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "seat_pause_not_announced", "type", ev.Type, "error", err.Error(),
			"detail", "the pause itself is recorded; the feed has no row for it")
	}
}

// failurePauseRefusal is what a launch's completion on handle's seat is refused
// for while the engine holds the seat paused for a failure that will repeat
// ([Engine.pauseForFailure]): a wait on the pause ([waitPause]), signalled by
// its lift ([Engine.readmitResumes]) when a person resumes the seat or an apply
// changes what the failure depended on. False for a seat not paused, or paused
// by a person, whose pause lets a running job's review run.
//
// A review is a turn of the seat and would meet the same failure: admitted,
// every re-announcement of the job by its box's waiter would start and fail a
// review for as long as the pause stood. Held, the job waits for the lift with
// its result kept ([sandbox.WaiterOptions.Keep]). A PERSON'S PAUSE ON TOP makes
// the pause theirs (ADR-0117) and lets the review run.
func (e *Engine) failurePauseRefusal(handle string) (sandbox.Refusal, bool) {
	seat, err := e.seatID(handle)
	if err != nil {
		return sandbox.Refusal{}, false
	}
	p, paused, _ := e.pauseOf(seat)
	if !paused || p.Failure == nil {
		return sandbox.Refusal{}, false
	}
	return sandbox.Refusal{Condition: waitPause, Reason: p.Reason}, true
}
