package livestate_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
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
	// Each case gets its own: Apply stamps the envelope it is handed, so one
	// shared between parallel cases is a write from two goroutines.
	resume := func() *livestate.Envelope {
		return env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true, "node": "core-2"}),
			at("2026-06-14T11:30:00Z"), id("s2"))
	}

	t.Run("after its park", func(t *testing.T) {
		t.Parallel()
		s := parkedOnCore1(t)
		s.Apply(resume())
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
		s.Apply(resume())
		o := overlayOf(t, s, "Lead")
		if turn := soleTurn(t, o.Turns); turn == nil || turn.Stage != livestate.StageContext {
			t.Fatalf("turn = %+v, want the turn its own start reopened", turn)
		}
		if o.Activity != livestate.ActivityWorking {
			t.Errorf("activity = %q, want working", o.Activity)
		}
	})
}

// A FEED GAP HANDS EACH LIVE ENTITY BACK TO ITS SOURCE (the package doc's FEED
// GAP), set up live and then read again: a pause from the record, held turns
// and the last turn from a turn list that lags the stream for one seat. Dev's
// resume lands after the gap and before the re-seed, so it wins as at boot.
//
// Mutations: ignore the gap, and the lifted pause, the turn ended in the gap
// and the newer last turn stay as the stream drew them; drop the turns' end
// marks at a gap, and the lagging list draws ops-2 parked again; read past a
// turn whose end the stream showed, and Ops's last turn goes back to ops-1.
func TestAFeedGapHandsEachLiveEntityBackToItsSource(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	step := 0
	apply := func(etype string, payload map[string]any) {
		step++
		s.Apply(env(etype, payload, at(fmt.Sprintf("2026-06-14T12:00:%02dZ", step)), id(fmt.Sprint("e", step))))
	}
	turn := func(seat, turnID string, over map[string]any) map[string]any {
		return with(map[string]any{"agent_id": seat, "turn_id": turnID}, over)
	}
	apply("seat_paused", map[string]any{"agent_id": "Lead", "paused_by": "jane"})
	apply("seat_paused", map[string]any{"agent_id": "Dev", "paused_by": "jane"})
	apply("agent_turn_started", turn("Lead", "tn-end", nil))
	apply("agent_turn_completed", turn("Lead", "tn-end", nil))
	apply("agent_turn_started", turn("Lead", "tn-park", nil))
	apply("agent_turn_completed", turn("Lead", "tn-park", map[string]any{"suspended": true}))
	apply("agent_turn_started", turn("Lead", "tn-res", nil))
	apply("agent_turn_completed", turn("Lead", "tn-res", map[string]any{"suspended": true}))
	apply("agent_turn_started", turn("Lead", "tn-res", map[string]any{"resumed": true}))
	apply("agent_turn_started", turn("Ops", "ops-2", nil))
	apply("agent_turn_completed", turn("Ops", "ops-2", map[string]any{"suspended": true}))
	apply("agent_turn_started", turn("Ops", "ops-2", map[string]any{"resumed": true}))
	apply("agent_turn_completed", turn("Ops", "ops-2", nil))

	s.FeedGap()
	apply("seat_resumed", map[string]any{"agent_id": "Dev"})

	// Read before Dev's resume reached the record. Lead's list caught up
	// with the gap: tn-park ended in it, tn-new ran and ended whole in it.
	// Ops's list lags the stream: ops-2's end is not in it yet, and ops-1
	// ended before this process started.
	s.SeedPauses([]livestate.SeedPause{{AgentID: "Dev", Paused: livestate.Paused{By: "jane"}}})
	base := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	started := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	s.Seed(livestate.History{Turns: []store.Turn{
		{TurnID: "tn-end", AgentID: "Lead", StartedAt: started(3), EndedAt: started(4), Complete: true},
		{TurnID: "tn-park", AgentID: "Lead", StartedAt: started(5), EndedAt: started(40), Complete: true},
		{TurnID: "tn-res", AgentID: "Lead", StartedAt: started(7), EndedAt: started(9), Parked: true},
		{TurnID: "tn-new", AgentID: "Lead", StartedAt: started(30), EndedAt: started(35), Complete: true},
		{TurnID: "ops-1", AgentID: "Ops", StartedAt: base.Add(-time.Hour), EndedAt: base.Add(-time.Hour), Complete: true},
		{TurnID: "ops-2", AgentID: "Ops", StartedAt: started(14), EndedAt: started(15), Parked: true},
	}})

	lead := overlayOf(t, s, "Lead")
	if lead.Paused != nil {
		t.Errorf("Lead paused = %+v, want the pause the record no longer holds lifted", lead.Paused)
	}
	if got := turnIDs(lead); len(got) != 1 || got[0] != "tn-res" || lead.Turns[0].Stage != livestate.StageParked {
		t.Errorf("Lead turns = %+v, want tn-res alone, drawn parked as the list reads it", lead.Turns)
	}
	if lead.LastTurn == nil || lead.LastTurn.TurnID != "tn-new" {
		t.Errorf("Lead last turn = %+v, want tn-new, which ended in the gap", lead.LastTurn)
	}
	ops := overlayOf(t, s, "Ops")
	if len(ops.Turns) != 0 {
		t.Errorf("Ops turns = %+v, want none: ops-2 ended, whatever the lagging list says", ops.Turns)
	}
	if ops.LastTurn == nil || ops.LastTurn.TurnID != "ops-2" {
		t.Errorf("Ops last turn = %+v, want ops-2: the lagging list holds no newer end", ops.LastTurn)
	}
	if p := overlayOf(t, s, "Dev").Paused; p != nil {
		t.Errorf("Dev paused = %+v: the re-seed overwrote a resume that arrived after the gap", p)
	}

	// The resumed turn's next event marks it again: working, in its phase.
	apply("agent_turn_progress", turn("Lead", "tn-res", map[string]any{"phase": "review", "round_num": 0}))
	lead = overlayOf(t, s, "Lead")
	if got := soleTurn(t, lead.Turns); got == nil || got.Stage != livestate.StagePhase ||
		lead.Activity != livestate.ActivityWorking {
		t.Errorf("after its next event: turn %+v, activity %q; want it working in its phase",
			got, lead.Activity)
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

// A NOTIFICATION THE FEED ALREADY LISTS IS LISTED ONCE. A wake is published to
// its seat's inbox, which the projection's stream does not carry, so it reaches
// the feed from the store, keyed (instant, id), under an id and instant derived
// from what it announces: a producer retry is one stored row. A copy reaching
// the feed by a second path, behind the turn it woke, is the same row by id.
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
			Stage: types.AuxStageReflection, Purpose: types.AuxPersistDecider,
			TurnID: "tn-1", Model: "claude-haiku-4-5", ProviderKey: "cheap",
			SpendDays: []types.SpendDay{{Day: "2026-06-14", TotalTokens: tokens, Calls: 1}},
			Calls:     1, TotalTokens: tokens, StartedAt: at, EndedAt: at,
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

// A SUPERSEDED HOLDER'S LATE STEP MOVES NOTHING, the node it came from
// included. The seat went A, B, then A again; each tenure's steps name its seat
// lease epoch (5, 6, 7). A round of A's first execute phase and that segment's
// completion, and a round of B's, never reached the broker before the seat
// moved on; they arrive after A's second tenure resumed the turn and opened its
// review. Applied, a round replaced the review's call, its prompt lost for
// good, and the completion ended the turn while it ran.
//
// Mutation: key the guard by node, and A's first-tenure straggler, from the
// node the turn runs on now, replaces the review and ends the turn; drop the
// guard, and B's does too.
func TestASupersededHoldersLateStepMovesNothing(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	on := func(node string, epoch int, over map[string]any) map[string]any {
		return turnPayload("tn-1", with(map[string]any{"node": node, "seat_epoch": epoch}, over))
	}
	execute := map[string]any{"phase": "execute", "iteration": 0}
	review := map[string]any{"phase": "review", "iteration": 0}
	suspended := map[string]any{"suspended": true}
	s.Apply(env("agent_turn_started", on("core-a", 5, nil), at("2026-06-14T12:00:00Z"), id("s1")))
	s.Apply(env("agent_phase_started", on("core-a", 5, execute), at("2026-06-14T12:00:01Z"), id("e1")))
	s.Apply(env("agent_turn_completed", on("core-a", 5, suspended), at("2026-06-14T12:00:03Z"), id("c1")))
	s.Apply(env("agent_turn_started", on("core-b", 6, map[string]any{"resumed": true}),
		at("2026-06-14T12:05:00Z"), id("s2")))
	s.Apply(env("agent_turn_completed", on("core-b", 6, suspended), at("2026-06-14T12:05:03Z"), id("c2")))
	s.Apply(env("agent_turn_started", on("core-a", 7, map[string]any{"resumed": true}),
		at("2026-06-14T12:10:00Z"), id("s3")))
	s.Apply(env("agent_phase_started", on("core-a", 7, review), at("2026-06-14T12:10:01Z"), id("r1")))
	s.Apply(env("agent_turn_progress", on("core-a", 7, with(review, map[string]any{
		"round_num": 0, "prompt": "judge the job",
	})), streamOnly, at("2026-06-14T12:10:02Z")))

	for _, late := range []struct {
		node  string
		epoch int
	}{{"core-a", 5}, {"core-b", 6}} {
		s.Apply(env("agent_turn_progress", on(late.node, late.epoch, with(execute, map[string]any{
			"round_num": 3, "response": "a superseded tenure's round",
		})), streamOnly, at("2026-06-14T12:00:04Z")))
		s.Apply(env("agent_turn_completed", on(late.node, late.epoch, nil), at("2026-06-14T12:00:05Z"),
			id(fmt.Sprint("late-", late.epoch))))
	}

	o := overlayOf(t, s, "Lead")
	turn := soleTurn(t, o.Turns)
	if turn == nil || turn.Node != "core-a" || turn.Stage != livestate.StagePhase {
		t.Fatalf("turn = %+v, want the review running on core-a", turn)
	}
	call := soleCall(t, o.LiveCalls)
	if call == nil || call.Phase != "review" || call.Prompt != "judge the job" {
		t.Errorf("live call = %+v, want the current tenure's review with its prompt", call)
	}
	if o.CurrentPhase == nil || *o.CurrentPhase != "review" {
		t.Errorf("current phase = %v, want review", o.CurrentPhase)
	}
	if o.LastTurn != nil {
		t.Errorf("last turn = %+v, want none: the turn runs on", o.LastTurn)
	}
}

// A RUN'S ENDING IS HELD FOR A LEASE AND THE REPEAT WINDOW, AND NO LONGER. A
// repeat follows the first announcement by at most a holder's lease (the
// takeover of a node that announced and stopped) plus the publish retry
// budget, which the broker's repeat window bounds. At that bound the repeat
// moves nothing and lists no second row, though the feed's ring has long since
// dropped the first; a nanosecond past it the key is gone and the feed lists
// the ending again.
//
// Mutation: hold the ending by count, or for the repeat window alone, or check
// it after its feed row is listed, and this fails.
func TestARunsEndingIsHeldForALeaseAndTheRepeatWindow(t *testing.T) {
	t.Parallel()
	const lease = 40 * time.Second
	endedAt := time.Date(2026, 6, 14, 12, 10, 0, 0, time.UTC)
	bound := endedAt.Add(lease + queue.EventRepeatWindow)
	repeatedAt := func(t *testing.T, when time.Time) *livestate.LiveState {
		t.Helper()
		now := endedAt.Add(-10 * time.Minute)
		s := livestate.New(livestate.WithClock(func() time.Time { return now }),
			livestate.WithLeaseTTL(lease), livestate.WithFeedLimit(3))
		run := func(launch string, over map[string]any) map[string]any {
			return turnPayload("tn-1", with(map[string]any{"launch_id": launch, "harness": "claude"}, over))
		}
		suspended := turnPayload("tn-1", map[string]any{"suspended": true})
		failed := env("executor_failed", run("l-1", map[string]any{"reason": types.ExecutorFailureAbandoned}),
			at("2026-06-14T12:10:00Z"), id("end-l-1"))
		s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:00Z"), id("s1")))
		s.Apply(env("executor_launched", run("l-1", nil), at("2026-06-14T12:00:01Z"), id("x1")))
		s.Apply(env("agent_turn_completed", suspended, at("2026-06-14T12:00:02Z"), id("c1")))
		now = endedAt
		s.Apply(failed)
		s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true}),
			at("2026-06-14T12:20:00Z"), id("s2")))
		s.Apply(env("executor_launched", run("l-2", nil), at("2026-06-14T12:20:01Z"), id("x2")))
		s.Apply(env("agent_turn_completed", suspended, at("2026-06-14T12:20:02Z"), id("c2")))
		now = when
		repeat := *failed
		s.Apply(&repeat)
		return s
	}
	listed := func(s *livestate.LiveState) int {
		n := 0
		for _, row := range s.RecentEvents(0) {
			if row.ID == "end-l-1" {
				n++
			}
		}
		return n
	}

	t.Run("at the bound", func(t *testing.T) {
		t.Parallel()
		s := repeatedAt(t, bound)
		if got := soleTurn(t, overlayOf(t, s, "Lead").Turns); got == nil || got.Stage != livestate.StageParked {
			t.Errorf("turn = %+v, want tn-1 still parked on its second launch", got)
		}
		if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].LaunchID != "l-2" {
			t.Errorf("runs = %+v, want the second launch still on the panel", runs)
		}
		if n := listed(s); n != 0 {
			t.Errorf("the repeat is listed %d times, want none: the first was listed, then aged off the ring", n)
		}
	})
	t.Run("past it", func(t *testing.T) {
		t.Parallel()
		if n := listed(repeatedAt(t, bound.Add(time.Nanosecond))); n != 1 {
			t.Errorf("the ending is listed %d times past the horizon, want once: its key is gone", n)
		}
	})
}

// AN ENDING OF A LAUNCH THE TURN HAS LEFT MOVES NOTHING, AT ANY AGE. The
// sandbox retries an owed ending until it lands, so a repeat can arrive long
// after its end mark expired, while the same turn runs again: parked on a new
// launch, or in a resumed segment that has launched nothing yet.
//
// Mutation: match an ending to the panel's run by turn only, and the repeat
// takes the new launch off the panel and ends its parked turn. Read a resumed
// segment's failure as its own, and the segment's end is drawn as failed.
func TestALateEndingOfALaunchTheTurnLeftMovesNothing(t *testing.T) {
	t.Parallel()
	const lease = 40 * time.Second
	endedAt := time.Date(2026, 6, 14, 12, 10, 0, 0, time.UTC)
	late := endedAt.Add(lease + queue.EventRepeatWindow + time.Hour)
	run := func(launch string, over map[string]any) map[string]any {
		return turnPayload("tn-1", with(map[string]any{"launch_id": launch, "harness": "claude"}, over))
	}
	// resumed is tn-1 after its first launch failed and its own start
	// reopened it, then the ending of that launch arriving again, late.
	resumed := func(t *testing.T, relaunch bool) *livestate.LiveState {
		t.Helper()
		now := endedAt.Add(-10 * time.Minute)
		s := livestate.New(livestate.WithClock(func() time.Time { return now }), livestate.WithLeaseTTL(lease))
		suspended := turnPayload("tn-1", map[string]any{"suspended": true})
		failed := env("executor_failed", run("l-1", map[string]any{"reason": types.ExecutorFailureAbandoned}),
			at("2026-06-14T12:10:00Z"), id("end-l-1"))
		s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:00Z"), id("s1")))
		s.Apply(env("executor_launched", run("l-1", nil), at("2026-06-14T12:00:01Z"), id("x1")))
		s.Apply(env("agent_turn_completed", suspended, at("2026-06-14T12:00:02Z"), id("c1")))
		now = endedAt
		s.Apply(failed)
		s.Apply(env("agent_turn_started", turnPayload("tn-1", map[string]any{"resumed": true}),
			at("2026-06-14T12:20:00Z"), id("s2")))
		if relaunch {
			s.Apply(env("executor_launched", run("l-2", nil), at("2026-06-14T12:20:01Z"), id("x2")))
			s.Apply(env("agent_turn_completed", suspended, at("2026-06-14T12:20:02Z"), id("c2")))
		}
		now = late
		repeat := *failed
		s.Apply(&repeat)
		return s
	}

	t.Run("while its next launch runs", func(t *testing.T) {
		t.Parallel()
		s := resumed(t, true)
		if got := soleTurn(t, overlayOf(t, s, "Lead").Turns); got == nil || got.Stage != livestate.StageParked {
			t.Errorf("turn = %+v, want tn-1 still parked on its second launch", got)
		}
		if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].LaunchID != "l-2" {
			t.Errorf("runs = %+v, want the second launch still on the panel", runs)
		}
	})
	t.Run("while its next segment runs", func(t *testing.T) {
		t.Parallel()
		s := resumed(t, false)
		if got := soleTurn(t, overlayOf(t, s, "Lead").Turns); got == nil || got.Stage != livestate.StageContext {
			t.Fatalf("turn = %+v, want the resumed segment still gathering context", got)
		}
		s.Apply(env("agent_turn_completed", turnPayload("tn-1", nil), at("2026-06-14T12:21:00Z"), id("c3")))
		if last := overlayOf(t, s, "Lead").LastTurn; last == nil || last.TurnID != "tn-1" ||
			last.Outcome != livestate.OutcomeCompleted {
			t.Errorf("last turn = %+v, want tn-1 completed: the failure was the launch it left", last)
		}
	})
}

// A CHARGE STAMPED AHEAD IS COUNTED ONCE AFTER IT AGES OUT. A record stamped
// ahead of the projection's clock is aged from its arrival, so it leaves the
// window a day after it arrived while its own stamp is still inside it; the
// ledger's retry publishes the same sealed record, which would then be counted
// again. Its id is held until its stamp ages out.
//
// Mutation: forget a leaving record's id with it, and the repeat is summed again.
func TestAChargeStampedAheadIsCountedOnceAfterItAgesOut(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	s := livestate.New(livestate.WithClock(func() time.Time { return now }))
	ahead := now.Add(2 * time.Hour)
	first := auxiliaryEnv(t, types.AuxiliarySpend{
		Agent: "Lead", AgentHandle: "lead", RoleName: "Lead",
		Stage: types.AuxStageReflection, Purpose: types.AuxPersistDecider,
		TurnID: "tn-1", Model: "claude-haiku-4-5", ProviderKey: "cheap",
		SpendDays: []types.SpendDay{{Day: "2026-06-14", TotalTokens: 100, Calls: 1}},
		Calls:     1, TotalTokens: 100, StartedAt: ahead, EndedAt: ahead,
	}, at(ahead.Format(time.RFC3339Nano)), id("aux-ahead"))
	s.Apply(first)
	now = now.Add(livestate.LiveSpendWindow + time.Minute)
	if s.ExpireSpend(); len(s.SpendRecords()) != 0 {
		t.Fatalf("set-up: %d records held, want the charge aged out a day after it arrived",
			len(s.SpendRecords()))
	}
	repeat := *first
	s.Apply(&repeat)
	if got := s.SpendRecords(); len(got) != 0 {
		t.Errorf("records = %+v, want none: the repeat is the charge the window already counted", got)
	}
}

// A START OPENS ITS TURN, WHATEVER ITS STAMP. A seat's next turn may start on
// a node whose clock sits behind the one that ended its last: the start is read
// as it arrives, opening the turn as running, and the last turn stays.
//
// Mutation: refuse a start stamped before the seat's newest event, and the
// running turn is never drawn.
func TestAStartOpensItsTurnWhateverItsStamp(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_turn_started", turnPayload("tn-2", nil), at("2026-06-14T12:10:00Z"), id("s2")))
	s.Apply(env("agent_turn_completed", turnPayload("tn-2", nil), at("2026-06-14T12:11:00Z"), id("c2")))
	s.Apply(env("agent_turn_started", turnPayload("tn-3", nil), at("2026-06-14T11:11:00Z"), id("s3")))

	o := overlayOf(t, s, "Lead")
	if got := soleTurn(t, o.Turns); got == nil || got.TurnID != "tn-3" || got.Stage != livestate.StageContext {
		t.Errorf("turn = %+v, want tn-3 opened by its start, gathering context", got)
	}
	if o.Activity != livestate.ActivityWorking {
		t.Errorf("activity = %q, want working", o.Activity)
	}
	if o.LastTurn == nil || o.LastTurn.TurnID != "tn-2" {
		t.Errorf("last turn = %+v, want tn-2", o.LastTurn)
	}
}

// A PAUSE SEED LIFTS A PAUSE THE RECORD NO LONGER LISTS, unless a live event
// set it. The record is written before a pause or a resume is announced, so a
// seat it does not list is not paused, whatever an earlier read said; a live
// event since the last gap is newer than any read.
//
// Mutations: keep a pause the record no longer lists, and Lead stays paused;
// clear a live one too, and Ops's pause is lost.
func TestAPauseSeedLiftsAPauseTheRecordNoLongerLists(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.SeedPauses([]livestate.SeedPause{
		{AgentID: "Lead", Paused: livestate.Paused{By: "jane"}},
		{AgentID: "Dev", Paused: livestate.Paused{By: "jane"}},
	})
	s.Apply(env("seat_paused", map[string]any{"agent_id": "Ops", "paused_by": "jane"},
		at("2026-06-14T12:00:00Z"), id("p1")))
	s.SeedPauses([]livestate.SeedPause{{AgentID: "Dev", Paused: livestate.Paused{By: "jane"}}})

	if p := overlayOf(t, s, "Lead").Paused; p != nil {
		t.Errorf("Lead paused = %+v, want lifted: the record no longer lists it", p)
	}
	if p := overlayOf(t, s, "Dev").Paused; p == nil {
		t.Error("Dev's pause, which the record lists, was lifted")
	}
	if p := overlayOf(t, s, "Ops").Paused; p == nil {
		t.Error("Ops's live pause was lifted by a read it is newer than")
	}
}

// A TURN SEED TAKES OFF A HELD TURN THE LIST READS COMPLETE. A turn an earlier
// read drew parked, which no live event has moved since, and the list now
// shows ended is over; the seat's other turns stay.
//
// Mutation: leave a held turn the list reads complete, and tn-1 stays parked.
func TestATurnSeedTakesOffAHeldTurnTheListReadsComplete(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	base := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	s.Seed(livestate.History{Turns: []store.Turn{
		{TurnID: "tn-1", AgentID: "Lead", StartedAt: base, EndedAt: base.Add(time.Minute), Parked: true},
	}})
	if got := soleTurn(t, overlayOf(t, s, "Lead").Turns); got == nil || got.Stage != livestate.StageParked {
		t.Fatalf("set-up: turn = %+v, want tn-1 parked", got)
	}
	s.Apply(env("agent_turn_started", turnPayload("tn-2", nil), at("2026-06-14T12:05:00Z"), id("s2")))
	s.Seed(livestate.History{Turns: []store.Turn{
		{TurnID: "tn-2", AgentID: "Lead", StartedAt: base.Add(5 * time.Minute), EndedAt: base.Add(5 * time.Minute)},
		{TurnID: "tn-1", AgentID: "Lead", StartedAt: base, EndedAt: base.Add(2 * time.Minute), Complete: true},
	}})

	if got := turnIDs(overlayOf(t, s, "Lead")); len(got) != 1 || got[0] != "tn-2" {
		t.Errorf("turns = %v, want tn-2 alone: tn-1 ended", got)
	}
}

// AN ENTITY LIVE ACROSS A FEED GAP IS DRAWN AS IT WAS. A turn running at the
// gap with no event in it, a pause standing through it and the call in flight
// are each still true: the pause comes back from the record, a turn the list
// shows neither ended nor parked (or does not list yet) is left as the stream
// drew it, and the call is kept for its next round.
//
// Mutations: take a turn the list does not show ended off the seat at a
// re-seed, or drop the seat's calls at a gap, and the running turn or its call
// is lost.
func TestAnEntityLiveAcrossAFeedGapIsDrawnAsItWas(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	qa := func(over map[string]any) map[string]any {
		return with(map[string]any{"agent_id": "Qa", "turn_id": "qa-1"}, over)
	}
	execute := map[string]any{"phase": "execute", "iteration": 0}
	s.Apply(env("seat_paused", map[string]any{"agent_id": "Qa", "paused_by": "jane"},
		at("2026-06-14T12:00:00Z"), id("p1")))
	s.Apply(env("agent_turn_started", qa(nil), at("2026-06-14T12:00:01Z"), id("s1")))
	s.Apply(env("agent_phase_started", qa(execute), at("2026-06-14T12:00:02Z"), id("e1")))
	s.Apply(env("agent_turn_progress", qa(with(execute, map[string]any{
		"round_num": 0, "prompt": "build it",
	})), streamOnly, at("2026-06-14T12:00:03Z")))
	s.Apply(env("agent_turn_started", turnPayload("ld-1", nil), at("2026-06-14T12:00:04Z"), id("s2")))

	s.FeedGap()
	s.SeedPauses([]livestate.SeedPause{{AgentID: "Qa", Paused: livestate.Paused{By: "jane"}}})
	base := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	s.Seed(livestate.History{Turns: []store.Turn{
		{TurnID: "qa-1", AgentID: "Qa", StartedAt: base.Add(time.Second), EndedAt: base.Add(3 * time.Second)},
	}})

	q := overlayOf(t, s, "Qa")
	if q.Paused == nil {
		t.Error("Qa's pause, standing in the record, was lifted")
	}
	if got := soleTurn(t, q.Turns); got == nil || got.TurnID != "qa-1" || got.Stage != livestate.StagePhase {
		t.Errorf("Qa turn = %+v, want qa-1 still running its phase", got)
	}
	if call := soleCall(t, q.LiveCalls); call == nil || call.Prompt != "build it" {
		t.Errorf("Qa live call = %+v, want the call in flight kept", call)
	}
	lead := overlayOf(t, s, "Lead")
	if got := soleTurn(t, lead.Turns); got == nil || got.TurnID != "ld-1" || got.Stage != livestate.StageContext {
		t.Errorf("Lead turn = %+v, want ld-1, which no list holds yet, still running", got)
	}
	if lead.Activity != livestate.ActivityWorking {
		t.Errorf("Lead activity = %q, want working", lead.Activity)
	}
}

// AN END THE TURN RECORD HOLDS IS FINAL. A reconcile reading a turn's end
// takes it off its seat even where live events drew it running, since nothing
// of a turn follows its end, and remembers the end: a straggler of the turn and
// a later read from a store that lags (reading it parked) leave it ended. A
// last turn the stream set stays.
//
// Mutations: let a live event's mark keep the turn, and tn-1 stays running;
// forget the end, and the straggler or the lagging read puts tn-1 back.
func TestAnEndTheTurnRecordHoldsIsFinal(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	base := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	plan := map[string]any{"phase": "plan", "iteration": 0}
	s.Apply(env("agent_turn_started", turnPayload("tn-1", nil), at("2026-06-14T12:00:00Z"), id("s1")))
	s.Apply(env("agent_phase_started", turnPayload("tn-1", plan), at("2026-06-14T12:00:01Z"), id("p1")))
	dev := func(turnID string) map[string]any {
		return map[string]any{"agent_id": "Dev", "turn_id": turnID}
	}
	s.Apply(env("agent_turn_started", dev("dv-2"), at("2026-06-14T12:00:02Z"), id("d2")))
	s.Apply(env("agent_turn_completed", dev("dv-2"), at("2026-06-14T12:00:03Z"), id("d2c")))
	s.Apply(env("agent_turn_started", dev("dv-3"), at("2026-06-14T12:00:04Z"), id("d3")))

	s.ReconcileTurns([]store.Turn{
		{TurnID: "tn-1", AgentID: "Lead", StartedAt: base, EndedAt: base.Add(time.Minute), Complete: true},
		{TurnID: "dv-3", AgentID: "Dev", StartedAt: base.Add(4 * time.Second),
			EndedAt: base.Add(time.Minute), Complete: true},
		{TurnID: "dv-2", AgentID: "Dev", StartedAt: base.Add(2 * time.Second),
			EndedAt: base.Add(3 * time.Second), Complete: true},
	})
	lead := overlayOf(t, s, "Lead")
	if len(lead.Turns) != 0 || lead.Activity == livestate.ActivityWorking {
		t.Fatalf("Lead turns %+v, activity %q; want tn-1 off the seat", lead.Turns, lead.Activity)
	}
	// WITH WHAT THE TURN SET, as the stream's end takes it: its plan call
	// and the phase a reader draws it at.
	if len(lead.LiveCalls) != 0 || lead.CurrentPhase != nil {
		t.Errorf("Lead live calls %+v, phase %v; want tn-1's call and phase gone with it",
			lead.LiveCalls, lead.CurrentPhase)
	}
	if lead.LastTurn == nil || lead.LastTurn.TurnID != "tn-1" {
		t.Errorf("Lead last turn = %+v, want tn-1", lead.LastTurn)
	}
	if d := overlayOf(t, s, "Dev"); len(d.Turns) != 0 || d.LastTurn == nil || d.LastTurn.TurnID != "dv-2" {
		t.Errorf("Dev turns %+v, last turn %+v; want dv-3 off the seat and the stream's dv-2 kept",
			d.Turns, d.LastTurn)
	}

	s.Apply(env("agent_turn_progress", turnPayload("tn-1", with(plan, map[string]any{"round_num": 2})),
		streamOnly, at("2026-06-14T12:00:05Z")))
	s.ReconcileTurns([]store.Turn{
		{TurnID: "tn-1", AgentID: "Lead", StartedAt: base, EndedAt: base.Add(time.Second), Parked: true},
	})
	if got := overlayOf(t, s, "Lead").Turns; len(got) != 0 {
		t.Errorf("Lead turns = %+v, want none: tn-1's end is final", got)
	}
}
