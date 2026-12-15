package livestate_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/api/livestate"
)

// --- the failure hold ---------------------------------------------------- //

func TestATurnEndingDoesNotClearTheFailureThatCausedIt(t *testing.T) {
	t.Parallel()
	// An engine-detected failure publishes its event and the turn's
	// own completion microseconds apart, in that order. Forcing idle on
	// the second would erase the cause the instant it was set — which is
	// why an agent whose provider died still showed as a healthy idle
	// seat, and why a reload showed the same.
	s := livestate.New()
	s.Apply(env("llm_unavailable", map[string]any{
		"agent_id": "Lead", "kind": "provider_down", "detail": "429 forever",
	}, at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_turn_completed", map[string]any{"agent_id": "Lead"},
		at("2026-06-14T12:00:01Z")))

	got := overlayOf(t, s, "Lead")
	if got.LastError == nil || got.LastError.Kind != "provider_down" {
		t.Errorf("last error = %+v, want the cause kept", got.LastError)
	}
}

func TestRealWorkClearsTheFailureHold(t *testing.T) {
	t.Parallel()
	// A seat leaves the hold only when it does real work again.
	s := livestate.New()
	s.Apply(env("budget_exhausted", map[string]any{"agent_id": "Lead", "kind": "budget"},
		at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_phase_started",
		map[string]any{"agent_id": "Lead", "turn_id": "tn-2", "phase": "plan", "iteration": 0},
		at("2026-06-14T12:05:00Z")))

	got := overlayOf(t, s, "Lead")
	if got.Activity != livestate.ActivityWorking {
		t.Errorf("activity = %q, want working", got.Activity)
	}
	if got.LastError != nil {
		t.Errorf("last error = %+v, want cleared by forward progress", got.LastError)
	}
}

func TestARespawnClearsTheFailureHold(t *testing.T) {
	t.Parallel()
	// A spawn is a NEW instance of the seat, so whatever stopped the last
	// one is not this one's state. Without this the hold outlives an
	// engine restart and a healthy seat renders as broken until it happens
	// to do some work.
	s := livestate.New()
	s.Apply(env("llm_unavailable", map[string]any{"agent_id": "Lead", "kind": "provider_down"},
		at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_spawned", map[string]any{"agent_id": "Lead"},
		at("2026-06-14T12:05:00Z")))

	got := overlayOf(t, s, "Lead")
	if got.Activity != livestate.ActivityIdle {
		t.Errorf("activity = %q, want idle", got.Activity)
	}
	if got.StoppedReason != nil || got.LastError != nil {
		t.Errorf("overlay still carries the old run's failure: %+v", got)
	}
}

// A SPAWN DOES NOT DISTURB A TURN RUNNING UNDER ITS TENURE. The
// counterfactual to the respawn clear: the seat's new holder announces its
// instance as its recovery resumes the turns it inherited, so a turn whose
// steps already name the spawn's seat lease epoch is the new instance's own.
// Resetting on it would blank a live turn. Keyed by the epoch, never by time:
// the spawn here is stamped after the turn's phase.
//
// Mutation: take every turn not parked off the seat at a spawn, and the
// working seat is blanked.
func TestASpawnDoesNotDisturbAWorkingSeat(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started",
		map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "phase": "plan", "iteration": 0,
			"seat_epoch": 2},
		at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_spawned", map[string]any{"agent_id": "Lead", "seat_epoch": 2},
		at("2026-06-14T12:00:01Z")))

	got := overlayOf(t, s, "Lead")
	if got.Activity != livestate.ActivityWorking {
		t.Errorf("activity = %q, want the working seat left alone", got.Activity)
	}
	if soleCall(t, got.LiveCalls) == nil {
		t.Error("a spawn wiped a working seat's live call")
	}
}

// A SPAWN AFTER A TURN IS A NEW INSTANCE, and the turn died with the old one:
// the seat is idle, and the call that turn left must go with it rather than
// sit on an idle seat as a round nothing will ever finish.
func TestASpawnAfterATurnTakesItsCallWithIt(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started",
		map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "phase": "plan", "iteration": 0},
		at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_spawned", map[string]any{"agent_id": "Lead"},
		at("2026-06-14T12:05:00Z")))

	got := overlayOf(t, s, "Lead")
	if got.Activity != livestate.ActivityIdle || soleTurn(t, got.Turns) != nil {
		t.Errorf("activity = %q, turn = %+v, want idle on no turn", got.Activity, soleTurn(t, got.Turns))
	}
	if soleCall(t, got.LiveCalls) != nil {
		t.Errorf("live call = %+v: a dead turn's call stayed on an idle seat", soleCall(t, got.LiveCalls))
	}
}

// --- phase failure ------------------------------------------------------- //

func failedPhase(ts string) *livestate.Envelope {
	return env("agent_phase_completed", map[string]any{
		"agent_id": "Lead", "turn_id": "tn-1", "phase": "plan", "iteration": 0,
		"failed": true, "error_kind": "provider_error", "error": "429 from anthropic",
	}, at(ts))
}

func TestAPhaseFailureLandsOnTheSeat(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", planCall()))
	s.Apply(failedPhase("2026-06-14T12:00:05Z"))

	got := overlayOf(t, s, "Lead").LastError
	if got == nil {
		t.Fatal("a failed phase recorded no error")
	}
	if got.Kind != "provider_error" || got.Detail != "429 from anthropic" {
		t.Errorf("error = %+v", got)
	}
	if got.Phase != "plan" || got.TurnID != "tn-1" {
		t.Errorf("error = %+v, want the phase's coordinates", got)
	}
}

func TestTheFailedCallStaysOnScreen(t *testing.T) {
	t.Parallel()
	// A phase that dies mid-call is exactly when an operator most wants to
	// see the call. Clearing it would blank the row the moment the failure
	// lands.
	s := livestate.New()
	s.Apply(env("agent_phase_started", planCall()))
	s.Apply(env("agent_turn_progress",
		with(planCall(), map[string]any{"round_num": 1, "response": "half an answer"}),
		streamOnly, at("2026-06-14T12:00:03Z")))
	s.Apply(failedPhase("2026-06-14T12:00:05Z"))

	call := liveCallOf(t, s, "Lead")
	if call == nil {
		t.Fatal("the failed call was cleared")
	}
	if !call.Failed || call.InProgress {
		t.Errorf("call = %+v, want frozen and failed", call)
	}
	if call.Response != "half an answer" {
		t.Errorf("response = %q, want what the phase managed", call.Response)
	}
	if call.Error == nil || call.Error.Kind != "provider_error" {
		t.Errorf("call error = %+v", call.Error)
	}
}

func TestAFollowingFailureEventDoesNotWipeTheFailedCall(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", planCall()))
	s.Apply(failedPhase("2026-06-14T12:00:05Z"))
	s.Apply(env("llm_unavailable", map[string]any{"agent_id": "Lead", "kind": "provider_down"},
		at("2026-06-14T12:00:06Z")))

	if call := liveCallOf(t, s, "Lead"); call == nil || !call.Failed {
		t.Errorf("call = %+v: the failure event wiped the frozen call", call)
	}
}

func TestAFailureEventClearsAHealthyCall(t *testing.T) {
	t.Parallel()
	// The counterfactual: only a FAILED call is protected. A healthy
	// in-flight row on a seat that has gone AFK is a call that will never
	// answer.
	s := livestate.New()
	s.Apply(env("agent_phase_started", planCall()))
	s.Apply(env("llm_unavailable", map[string]any{"agent_id": "Lead", "kind": "provider_down"},
		at("2026-06-14T12:00:06Z")))

	if call := liveCallOf(t, s, "Lead"); call != nil {
		t.Errorf("call = %+v, want cleared", call)
	}
}

func TestACleanPhaseClearsTheCallAsBefore(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", planCall()))
	s.Apply(env("agent_phase_completed", planCall(), at("2026-06-14T12:00:05Z")))

	got := overlayOf(t, s, "Lead")
	if soleCall(t, got.LiveCalls) != nil {
		t.Errorf("call = %+v, want cleared", soleCall(t, got.LiveCalls))
	}
	if got.LastError != nil {
		t.Errorf("a clean phase recorded an error: %+v", got.LastError)
	}
}

func TestTheNextTurnClearsTheFailure(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_completed", map[string]any{
		"agent_id": "Lead", "phase": "execute", "turn_id": "tn-8", "failed": true,
		"error": "boom",
	}, at("2026-06-14T12:00:05Z")))
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "Lead", "phase": "plan", "turn_id": "tn-9",
	}, at("2026-06-14T12:01:00Z")))

	got := overlayOf(t, s, "Lead")
	if got.LastError != nil {
		t.Errorf("last error = %+v, want cleared by the next task", got.LastError)
	}
}

// --- a redelivered trigger runs again ----------------------------------- //

// A RETRY IS A NEW CALL, not a continuation of the attempt it repeats.
//
// A turn that fails without reaching outside the engine is NAK'd and
// redelivered, so the same trigger runs again — and a turn id used to be the
// work key, which a redelivery reproduces. `agent_phase_started` for the retry
// therefore named the identity the failed attempt already held, `sameCall`
// matched, and the projection kept the FROZEN FAILED row: the seat read
// `working` while the retry ran and the live row showed the dead attempt's
// error for the whole of it. See ADR-0017.
func TestARetryOpensItsOwnCallRatherThanReusingTheFailedOnes(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	// Attempt one: the executor died on an auth failure and its call froze.
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "CEO", "turn_id": "run-1", "work_key": "wk-1",
		"phase": "execute", "iteration": 1,
	}, at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_phase_completed", map[string]any{
		"agent_id": "CEO", "turn_id": "run-1", "work_key": "wk-1",
		"phase": "execute", "iteration": 1,
		"failed": true, "error_kind": "auth", "error": "not authenticated",
	}, at("2026-06-14T12:00:01Z"), id("e2")))

	frozen := overlayOf(t, s, "CEO")
	if soleCall(t, frozen.LiveCalls) == nil || !soleCall(t, frozen.LiveCalls).Failed {
		t.Fatalf("the failed attempt did not freeze its call: %+v", soleCall(t, frozen.LiveCalls))
	}

	s.Apply(env("agent_turn_completed", map[string]any{
		"agent_id": "CEO", "turn_id": "run-1", "work_key": "wk-1", "failed": true,
	}, at("2026-06-14T12:00:02Z"), id("e2-end")))

	// Attempt two: the broker redelivered the trigger, so the SAME work key
	// runs again — under a run id of its own.
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "CEO", "turn_id": "run-2", "work_key": "wk-1",
		"phase": "execute", "iteration": 1,
	}, at("2026-06-14T12:02:00Z"), id("e3")))

	got := overlayOf(t, s, "CEO")
	if soleCall(t, got.LiveCalls) == nil {
		t.Fatal("the retry opened no live call at all")
	}
	if soleCall(t, got.LiveCalls).TurnID != "run-2" {
		t.Errorf("the live call is %q, want the retry's own run — the reader watches "+
			"the dead attempt while the real one runs", soleCall(t, got.LiveCalls).TurnID)
	}
	if soleCall(t, got.LiveCalls).Failed {
		t.Error("the retry's call inherited the previous attempt's failure")
	}
	if soleCall(t, got.LiveCalls).WorkKey != "wk-1" {
		t.Errorf("work key = %q, want the trigger both attempts share", soleCall(t, got.LiveCalls).WorkKey)
	}
}

// AND THE KEY SURVIVES THE ROUNDS. A progress round rebuilds the live call
// WHOLESALE, so a field the rebuild forgets is blank for the rest of the call
// — and blank on every row a reader sees, because a phase publishes many
// rounds and the opening frame is one of them.
func TestTheWorkKeyOutlivesTheRoundsThatRebuildTheCall(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "CEO", "turn_id": "run-1", "work_key": "wk-1",
		"phase": "execute", "iteration": 1,
	}, at("2026-06-14T12:00:00Z")))
	s.Apply(env("agent_turn_progress", map[string]any{
		"agent_id": "CEO", "turn_id": "run-1", "work_key": "wk-1",
		"phase": "execute", "iteration": 1, "round_num": 0,
	}, at("2026-06-14T12:00:02Z"), id("e2"), streamOnly))

	got := overlayOf(t, s, "CEO")
	if soleCall(t, got.LiveCalls) == nil || soleCall(t, got.LiveCalls).WorkKey != "wk-1" {
		t.Errorf("work key = %+v, want the round's own", soleCall(t, got.LiveCalls))
	}
}

// A JUDGE'S FAILURE IS NOT THE SEAT'S, NOR ITS TURN'S: a round-cap judge's record nests under
// its phase, which reads its failure as an answer. Mutation: record every failed phase completion
// as the seat's last error, or as its turn's failure, and the judge's failure lands on them.
func TestANestedRecordsFailureIsNotTheSeatsLastError(t *testing.T) {
	t.Parallel()
	judged := func() *livestate.LiveState {
		s := livestate.New()
		s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:00Z")))
		s.Apply(env("agent_phase_started", turnPayload("tn-1", map[string]any{
			"phase": "onboarding", "iteration": 1,
		}), at("2026-06-14T12:00:01Z")))
		s.Apply(env("agent_phase_completed", turnPayload("tn-1", map[string]any{
			"phase": "judge", "iteration": 1, "host_phase": "onboarding", "host_iteration": 1,
			"failed": true, "error_kind": "no_result",
		}), at("2026-06-14T12:03:00Z")))
		return s
	}

	s := judged()
	if got := overlayOf(t, s, "Lead"); got.LastError != nil {
		t.Errorf("last error = %+v, want none for a nested record's failure", got.LastError)
	}
	s.Apply(env("agent_turn_completed", turnPayload("tn-1", nil), at("2026-06-14T12:04:00Z")))
	if last := overlayOf(t, s, "Lead").LastTurn; last == nil || last.Outcome != livestate.OutcomeCompleted {
		t.Errorf("last turn = %+v, want tn-1 completed despite its failed judge", last)
	}

	// The turn's own phase failing is the seat's last error.
	s = judged()
	s.Apply(env("agent_phase_completed", turnPayload("tn-1", map[string]any{
		"phase": "onboarding", "iteration": 1, "failed": true, "error_kind": "timeout",
	}), at("2026-06-14T12:04:00Z")))
	if got := overlayOf(t, s, "Lead").LastError; got == nil || got.Kind != "timeout" || got.Phase != "onboarding" {
		t.Errorf("last error = %+v, want the turn's own onboarding failure", got)
	}
}
