package statelog

import (
	"errors"
	"fmt"
	"strings"
)

// StopCause is why an applier stopped, told apart by what ends the stop: the
// `log_stopped` alarm's advice follows it ([Halt.said]).
type StopCause string

const (
	// StopNewerBuild is a gate a newer build wrote, at a record version this
	// build does not read.
	StopNewerBuild StopCause = "newer_build"

	// StopUnknownKey is a gate signed under a key this node does not hold.
	StopUnknownKey StopCause = "unknown_key"

	// StopForged is a record whose signature fails under a key this node holds.
	StopForged StopCause = "forged"

	// StopUnreadable is a record whose envelope says too little to retain it by.
	StopUnreadable StopCause = "unreadable"

	// StopHole is a sequence the log never delivered, under more records than the
	// reorder buffer holds.
	StopHole StopCause = "hole"

	// StopRecreated is a log deleted and built again under the rows
	// ([ErrStreamRecreated]).
	StopRecreated StopCause = "recreated"

	// StopDiverged is a log holding another history than the rows
	// ([ErrLogDiverged]).
	StopDiverged StopCause = "diverged"

	// StopPassed is a log re-anchored past the rows ([ErrGenerationPassed]).
	StopPassed StopCause = "passed"
)

// StopCauses is every cause, in the order declared.
var StopCauses = []StopCause{StopNewerBuild, StopUnknownKey, StopForged, StopUnreadable,
	StopHole, StopRecreated, StopDiverged, StopPassed}

// Valid reports whether this build defines the cause.
func (c StopCause) Valid() bool { _, ok := stopWords[c]; return ok }

// stopWords is what each cause says happened, then what somebody does about it.
// `%s` in the second is the log's stream.
var stopWords = map[StopCause][2]string{
	StopNewerBuild: {"a newer build wrote the next record, which decides what later records may do and " +
		"which this build cannot read", "Upgrade this node"},
	StopUnknownKey: {"the next record decides what later records may do and is signed under a key this node " +
		"does not hold", "Give this node every key of the fleet's `secrets.keys` and restart it"},
	StopForged: {"a record on it is not signed by this fleet, so something else that can reach the broker " +
		"wrote it", "Find what wrote it, and cut its access to the broker, before anything else"},
	StopUnreadable: {"a record on it is not one any build of this engine writes",
		"Find what wrote it: only the engine writes this stream"},
	StopHole: {"a record the log should hold never arrived, while later ones did",
		"Check the broker's stream %s for lost records"},
	StopRecreated: {"the log was deleted and built again under this node's rows",
		"Re-anchor it: `crewlet retention reanchor -stream %s`"},
	StopDiverged: {"the broker was restored from a copy older than this node's rows and written to since",
		"Re-anchor it with `crewlet retention reanchor -stream %s`, or replace this node's rows with a peer's"},
	StopPassed: {"the log was re-anchored past this node's rows and no live node holds what it continues from",
		"Re-anchor it: `crewlet retention reanchor -stream %s`"},
}

// stopError is a stop that says its cause. Its text is the error's own.
type stopError struct {
	cause StopCause
	err   error
}

func (e *stopError) Error() string { return e.err.Error() }
func (e *stopError) Unwrap() error { return e.err }

// stopFor marks err, which wraps [ErrStopped], with why the applier stopped.
func stopFor(cause StopCause, err error) error { return &stopError{cause: cause, err: err} }

// stopCauseOf is why err stopped an applier, and empty for a stop nothing marked.
func stopCauseOf(err error) StopCause {
	var marked *stopError
	switch {
	case errors.As(err, &marked):
		return marked.cause
	case errors.Is(err, ErrStreamRecreated):
		return StopRecreated
	case errors.Is(err, ErrGenerationPassed):
		return StopPassed
	case errors.Is(err, ErrLogDiverged):
		return StopDiverged
	}
	return ""
}

// Halt is an applier at a stop that waits for somebody: why, and the position
// its rows stay at until then.
type Halt struct {
	Cause StopCause
	At    Position
}

// said is the halt as the alarm says it on its log's line: where the rows stay,
// what stopped them and what ends it.
func (h Halt) said() string {
	words, known := stopWords[h.Cause]
	if !known {
		words = [2]string{"its applier stopped", "Read why in this node's `statelog_applier_stopped` line"}
	}
	return fmt.Sprintf("this node applies nothing past %s: %s. %s", h.At, words[0],
		strings.ReplaceAll(words[1], "%s", h.At.Stream))
}

// Halted is the stop this applier stays at until somebody acts, and false for
// one that is running or that needs nobody:
//
//   - a loop its context ended (a shutdown, a snapshot install, a reanchor)
//     stopped at nothing ([Runner.Run]);
//   - a log a peer re-anchored is followed by the snapshot this node adopts on
//     its own ([passedByPeer]);
//   - a recreation no live reading has confirmed may be this runner's own stale
//     instant, which a rejoin re-keys ([Runner.RecreationStale]).
//
// The verdicts first, in [Runner.StreamIdentity]'s order: each is the cause of
// the stop it leads to, and refuses the rows before the loop meets it.
func (r *Runner) Halted() (Halt, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.cursor
	at.Stream = r.spec.Name // a verdict can come before the checkpoint is read
	halt := func(cause StopCause) Halt { return Halt{Cause: cause, At: at} }
	switch {
	case r.foreign != nil:
		return halt(StopRecreated), r.foreign.confirmed
	case r.passed != nil:
		return halt(StopPassed), r.passed.holder != passedByPeer
	case r.diverged != nil:
		return halt(StopDiverged), true
	case r.stopped != nil:
		return halt(stopCauseOf(r.stopped)), true
	}
	return Halt{}, false
}
