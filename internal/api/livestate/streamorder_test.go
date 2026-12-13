package livestate_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// The package doc's ORDERING, case by case: events apply as they arrive, whose
// stamps are their publishers' clocks; a seed fills what no live event set; a
// feed gap hands the re-seed what the gap hid; a repeat is a no-op by its
// entity's key; a superseded holder's step moves nothing.

// A RESUMED TURN FROM A HOLDER AN HOUR BEHIND IS DRAWN RUNNING. A parked turn
// resumes on the seat's next holder, whose clock may sit an hour behind the
// node that parked or ended it: its start is the turn's own opener and moves it
// on, whatever its stamp.
//
// Mutations: refuse a start stamped at or before the turn's end, and the turn
// stays ended while it runs; refuse a stage from an event stamped before the
// one that set the turn's stage, and it stays parked.
func TestAResumedTurnFromAHolderBehindIsDrawnRunning(t *testing.T) {
	t.Parallel()
	parkedOnCore1 := func(t *testing.T) *livestate.LiveState {
		t.Helper()
		s := livestate.New()
		s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"node": "core-1"}),
			at("2026-06-14T12:00:00Z"), id("s1")))
		s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true, "node": "core-1"}),
			at("2026-06-14T12:00:05Z"), id("c1")))
		return s
	}
	resume := env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true, "node": "core-2"}),
		at("2026-06-14T11:30:00Z"), id("s2"))

	t.Run("after its park", func(t *testing.T) {
		t.Parallel()
		s := parkedOnCore1(t)
		s.Apply(resume)
		o := overlayOf(t, s, "Lead")
		if turn := soleTurn(t, o.Turns); turn == nil || turn.Stage != livestate.StageContext || turn.Node != "core-2" {
			t.Fatalf("turn = %+v, want the resumed segment gathering context on core-2", turn)
		}
		if o.Activity != livestate.ActivityWorking {
			t.Errorf("activity = %q, want working", o.Activity)
		}
	})

	t.Run("after its end", func(t *testing.T) {
		t.Parallel()
		s := parkedOnCore1(t)
		s.Apply(env("executor_failed", turnPayload("tn-1", map[string]any{
			"launch_id": "l-1", "reason": types.ExecutorFailureAbandoned,
		}), at("2026-06-14T12:30:00Z"), id("f1")))
		if turn := soleTurn(t, overlayOf(t, s, "Lead").Turns); turn != nil {
			t.Fatalf("set-up: turn = %+v, want the lost run's turn ended", turn)
		}
		s.Apply(resume)
		o := overlayOf(t, s, "Lead")
		if turn := soleTurn(t, o.Turns); turn == nil || turn.Stage != livestate.StageContext {
			t.Fatalf("turn = %+v, want the turn its own start reopened", turn)
		}
		if o.Activity != livestate.ActivityWorking {
			t.Errorf("activity = %q, want working", o.Activity)
		}
	})
}

// A FEED GAP LETS THE RE-SEED DECIDE WHAT THE GAP HID. Before the gap the
// stream paused the seat, parked one turn, ended another and set the last
// turn; during it the pause was lifted, the parked turn ended, the ended turn
// was resumed and parked again. The re-seed reads all of that, and every live
// mark left from before the gap would pin the stale state over it. A live
// event arriving after the gap and before the re-seed lands wins over the
// re-seed, as at boot: Dev's resume.
//
// Mutation: have FeedGap drop no mark, and the seat keeps its pause, its
// parked turn, its last turn and the ended turn off the seat.
func TestAFeedGapLetsTheReseedDecideWhatTheGapHid(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("seat_paused", map[string]any{"agent_id": "Lead", "paused_by": "jane"},
		at("2026-06-14T12:00:00Z"), id("p1")))
	s.Apply(env("agent_turn_started", turnPayload("tn-park", nil), at("2026-06-14T12:00:01Z"), id("a1")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-park", map[string]any{"suspended": true}),
		at("2026-06-14T12:00:02Z"), id("a2")))
	s.Apply(env("agent_turn_started", turnPayload("tn-end", nil), at("2026-06-14T12:00:03Z"), id("b1")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-end", nil), at("2026-06-14T12:00:04Z"), id("b2")))
	s.Apply(env("seat_paused", map[string]any{"agent_id": "Dev", "paused_by": "jane"},
		at("2026-06-14T12:00:05Z"), id("p2")))

	s.FeedGap()
	s.Apply(env("seat_resumed", map[string]any{"agent_id": "Dev"}, at("2026-06-14T12:10:00Z"), id("r2")))

	// The record was read before Dev's resume reached it.
	s.SeedPauses([]livestate.SeedPause{{AgentID: "Dev", Paused: livestate.Paused{By: "jane"}}})
	base := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	s.Seed(livestate.History{Turns: []store.Turn{
		{TurnID: "tn-park", AgentID: "Lead", StartedAt: base.Add(time.Second),
			EndedAt: base.Add(5 * time.Minute), Complete: true},
		{TurnID: "tn-end", AgentID: "Lead", StartedAt: base.Add(3 * time.Second),
			EndedAt: base.Add(6 * time.Minute), Parked: true},
	}})

	o := overlayOf(t, s, "Lead")
	if o.Paused != nil {
		t.Errorf("paused = %+v, want the pause the gap hid the lifting of gone", o.Paused)
	}
	if turn := soleTurn(t, o.Turns); turn == nil || turn.TurnID != "tn-end" || turn.Stage != livestate.StageParked {
		t.Errorf("turns = %+v, want tn-end parked again and tn-park ended", o.Turns)
	}
	if o.LastTurn == nil || o.LastTurn.TurnID != "tn-park" {
		t.Errorf("last turn = %+v, want tn-park, which ended during the gap", o.LastTurn)
	}
	if p := overlayOf(t, s, "Dev").Paused; p != nil {
		t.Errorf("Dev paused = %+v: the re-seed overwrote a resume that arrived after the gap", p)
	}
}

// A RUN'S ENDING ANNOUNCED AGAIN CHANGES NOTHING. The seat's next holder
// finishes an ending another node decided and announces it again, under the
// same id, after the broker's window: by then the turn was reopened by its own
// start, launched again and parked again. The repeat names the launch that
// ended, which the projection already saw end.
//
// Mutation: apply an ending whose launch already ended, and the repeat ends
// the parked turn and takes the turn's next launch off the panel.
func TestARunsEndingAnnouncedAgainChangesNothing(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	run := func(launch string, over map[string]any) map[string]any {
		return turnPayload("tn-1", with(map[string]any{"launch_id": launch, "harness": "claude"}, over))
	}
	failed := env("executor_failed", run("l-1", map[string]any{"reason": types.ExecutorFailureAbandoned}),
		at("2026-06-14T12:10:00Z"), id("end-l-1"))
	s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:00Z"), id("s1")))
	s.Apply(env("executor_launched", run("l-1", nil), at("2026-06-14T12:00:01Z"), id("x1")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true}),
		at("2026-06-14T12:00:02Z"), id("c1")))
	s.Apply(failed)
	s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true}),
		at("2026-06-14T12:20:00Z"), id("s2")))
	s.Apply(env("executor_launched", run("l-2", nil), at("2026-06-14T12:20:01Z"), id("x2")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-1", map[string]any{"suspended": true}),
		at("2026-06-14T12:20:02Z"), id("c2")))

	repeat := *failed
	s.Apply(&repeat)

	o := overlayOf(t, s, "Lead")
	if turn := soleTurn(t, o.Turns); turn == nil || turn.Stage != livestate.StageParked {
		t.Errorf("turn = %+v, want tn-1 still parked on its second launch", turn)
	}
	if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].LaunchID != "l-2" {
		t.Errorf("runs = %+v, want the second launch still on the panel", runs)
	}
}

// A NOTIFICATION REPEATED PAST THE BROKER'S WINDOW IS LISTED ONCE. A webhook's
// wake is published under an id derived from the delivery, so a producer retry
// after the broker's window, behind the turn it woke, is the same event; the
// feed lists it by that id.
//
// Mutation: list a feed row whatever its id, and the wake is listed twice.
func TestANotificationRepeatedPastTheBrokersWindowIsListedOnce(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	wake := env("external_notification", map[string]any{"source": "github", "agent_id": "Lead"},
		at("2026-06-14T12:00:00Z"), id("wake-1"))
	s.Apply(wake)
	s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:01Z"), id("s1")))
	repeat := *wake
	s.Apply(&repeat)

	listed := 0
	for _, row := range s.RecentEvents(0) {
		if row.ID == "wake-1" {
			listed++
		}
	}
	if listed != 1 {
		t.Errorf("the wake is listed %d times, want once", listed)
	}
}

// AN AUXILIARY CHARGE REPEATED AFTER A LATER ONE IS COUNTED ONCE. The ledger
// seals a record, id and instant, before its first publish, so every attempt is
// the same event; a retry after the broker's window lands behind the bucket's
// next flush, and the window counts it by its id.
//
// Mutation: count a spend record whatever its id, and the repeat is summed
// again.
func TestAnAuxiliaryChargeRepeatedAfterALaterOneIsCountedOnce(t *testing.T) {
	t.Parallel()
	s := stoppedAt(t, "2026-06-14T12:30:00Z")
	charge := func(at time.Time, tokens int) types.AuxiliarySpend {
		return types.AuxiliarySpend{
			Agent: "Lead", AgentHandle: "lead", RoleName: "Lead",
			Stage: types.AuxStageReflection, Purpose: types.AuxMemoryFilter,
			TurnID: "tn-1", Model: "claude-haiku-4-5", ProviderKey: "cheap", Day: "2026-06-14",
			Calls: 1, TotalTokens: tokens, StartedAt: at, EndedAt: at,
		}
	}
	first := auxiliaryEnv(t, charge(time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC), 100),
		at("2026-06-14T12:00:00Z"), id("aux-1"))
	s.Apply(first)
	s.Apply(auxiliaryEnv(t, charge(time.Date(2026, 6, 14, 12, 5, 0, 0, time.UTC), 40),
		at("2026-06-14T12:05:00Z"), id("aux-2")))
	repeat := *first
	s.Apply(&repeat)

	total := 0
	for _, rec := range s.SpendRecords() {
		total += rec.TotalTokens
	}
	if got := len(s.SpendRecords()); got != 2 || total != 140 {
		t.Errorf("%d records totalling %d tokens, want the two charges' 140", got, total)
	}
}

// A SUPERSEDED HOLDER'S LATE STEP MOVES NOTHING. The seat's old holder
// published a round of its execute phase and its turn's completion that never
// reached the broker before the seat changed hands; they arrive after the new
// holder resumed the turn and opened its review. Applied, the round replaced
// the review's call, its prompt lost for good, and drew the turn on the old
// node; the completion ended the turn while it ran. Each names the node that
// published it, and the turn's newest start names the one running it.
//
// Mutation: let a step from a node other than the turn's holder through, and
// the panel shows the old holder's execute round, then no turn.
func TestASupersededHoldersLateStepMovesNothing(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	on := func(node string, over map[string]any) map[string]any {
		return turnPayload("tn-1", with(map[string]any{"node": node}, over))
	}
	execute := map[string]any{"phase": "execute", "iteration": 0}
	review := map[string]any{"phase": "review", "iteration": 0}
	s.Apply(env("agent_turn_started", on("core-1", nil), at("2026-06-14T12:00:00Z"), id("s1")))
	s.Apply(env("agent_phase_started", on("core-1", execute), at("2026-06-14T12:00:01Z"), id("e1")))
	s.Apply(env("agent_turn_progress", on("core-1", with(execute, map[string]any{"round_num": 2})),
		streamOnly, at("2026-06-14T12:00:02Z")))
	s.Apply(env("agent_turn_completed", on("core-1", map[string]any{"suspended": true}),
		at("2026-06-14T12:00:03Z"), id("c1")))

	s.Apply(env("agent_turn_started", on("core-2", map[string]any{"resumed": true}),
		at("2026-06-14T12:10:00Z"), id("s2")))
	s.Apply(env("agent_phase_started", on("core-2", review), at("2026-06-14T12:10:01Z"), id("r1")))
	s.Apply(env("agent_turn_progress", on("core-2", with(review, map[string]any{
		"round_num": 0, "prompt": "judge the job",
	})), streamOnly, at("2026-06-14T12:10:02Z")))

	s.Apply(env("agent_turn_progress", on("core-1", with(execute, map[string]any{
		"round_num": 3, "response": "the old holder's round",
	})), streamOnly, at("2026-06-14T12:00:04Z")))
	s.Apply(env("agent_turn_completed", on("core-1", nil), at("2026-06-14T12:00:05Z"), id("c0")))

	o := overlayOf(t, s, "Lead")
	turn := soleTurn(t, o.Turns)
	if turn == nil || turn.Node != "core-2" || turn.Stage != livestate.StagePhase {
		t.Fatalf("turn = %+v, want the review running on core-2", turn)
	}
	call := soleCall(t, o.LiveCalls)
	if call == nil || call.Phase != "review" || call.Prompt != "judge the job" {
		t.Errorf("live call = %+v, want the new holder's review with its prompt", call)
	}
	if o.CurrentPhase == nil || *o.CurrentPhase != "review" {
		t.Errorf("current phase = %v, want review", o.CurrentPhase)
	}
	if o.LastTurn != nil {
		t.Errorf("last turn = %+v, want none: the turn runs on", o.LastTurn)
	}
}
