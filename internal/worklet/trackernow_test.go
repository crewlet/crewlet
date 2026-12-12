package worklet_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/worklet"
)

// measured is how closely a skewed node in these cases knows the fleet's time:
// inside iam.WindowClockErr, so its measure is used.
const measured = 5 * time.Second

// skewedAt is a node whose own clock reads fleet+skew and which has measured
// that skew to within [measured].
func skewedAt(fleet time.Time, skew time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return fleet.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew, measured, true })
}

// A TRACKER READ IS NEVER EARLY ON A SKEWED ASKER (ADR-0203): a node an hour
// ahead of the fleet or an hour behind asks at [worklet.TrackerNow], the
// earliest the fleet's time can be, so an item whose start is a second away
// still waits, one a second short of its stuck window still moves, and one due
// today is not overdue a second before the company's midnight; and its "as
// of" is the fleet's earliest edge exactly, never the node's own hour.
//
// Mutation: ask at the node's own clock and the ahead node reads all three
// early and the behind node dates its answer an hour late; drop the cap and
// a node measured looser than WindowClockErr judges on a bound it may not
// trust.
func TestATrackerReadIsNeverEarlyOnASkewedAsker(t *testing.T) {
	t.Parallel()
	fleet := time.Date(2031, 4, 16, 23, 59, 50, 0, time.UTC)
	start, noon := fleet.Add(time.Second), time.Date(2031, 4, 16, 12, 0, 0, 0, time.UTC)
	window := worklet.DefaultStuckAfterHours * time.Hour

	for name, skew := range map[string]time.Duration{"an hour ahead": time.Hour, "an hour behind": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := worklet.TrackerNow(skewedAt(fleet, skew))
			if !asked.Equal(fleet.Add(-measured)) {
				t.Fatalf("a node %s asks at %v, want the fleet's earliest edge %v", name, asked,
					fleet.Add(-measured))
			}
			h := newFlowHarness(t, worklet.Posture{})
			h.task("start", fleet.Add(-2*time.Hour), func(task *worklet.Task) {
				task.StartAt, task.WaitReason = &start, "the release's health check"
			})
			h.task("stuck", fleet.Add(-window+time.Second), nil)
			h.task("due", fleet.Add(-2*time.Hour), func(task *worklet.Task) { task.DueAt = &noon })

			if got, _ := h.flows("start", "ada", asked); got == nil || got.State != worklet.FlowWaiting {
				t.Errorf("an item whose start is a second away reads %s, want waiting", flowText(got))
			}
			if got, _ := h.flows("stuck", "ada", asked); got == nil || got.State != worklet.FlowMoving {
				t.Errorf("an item a second short of its window reads %s, want moving", flowText(got))
			}
			if _, row := h.flows("due", "ada", asked); row.Overdue {
				t.Errorf("an item due today reads overdue a second before the company's midnight")
			}
		})
	}

	// A MEASURE LOOSER THAN THE CAP IS NO MEASURE: the node judges on its own
	// reading, as every fleet-time judgment does (ADR-0203).
	loose := fleettime.New(func() time.Time { return fleet },
		func() (time.Duration, time.Duration, bool) { return 0, iam.WindowClockErr + time.Second, true })
	if got := worklet.TrackerNow(loose); !got.Equal(fleet) {
		t.Errorf("a node measured to %v asks at %v, want its own reading %v",
			iam.WindowClockErr+time.Second, got, fleet)
	}
}

// THE FLOW DUTY IS NEVER EARLY ON A NODE AHEAD (ADR-0203): its loop ticks at
// [worklet.TrackerNow], so on a node an hour ahead an item due a second short
// of its grace tells nobody, and a held item a second short of its quiet window
// tells no lead. A node behind ticks late, never early, by its own reading.
//
// Mutation: tick at the node's own clock and both are told an hour early.
func TestTheFlowDutyIsNeverEarlyOnANodeAhead(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	base := time.Now().UTC().Truncate(time.Second)
	start := base.Add(-time.Minute)
	fileInProgress(t, r, "t-1", "ada", func(task *worklet.Task) {
		task.StartAt, task.WaitReason = &start, "the release's health check"
	})
	fileInProgress(t, r, "t-2", "bot", nil)
	changed := detailOf(t, r, "t-2", time.Now()).Task.UpdatedAt
	duty := flowDutyOn(t, r, worklet.Posture{Live: true, Seats: map[string]worklet.SeatPosture{
		"bot": {Stop: worklet.FlowCauseLimit, StopSince: changed, StopUntil: changed.Add(24 * time.Hour)},
	}}, engChart)
	tickAt := func(fleet time.Time) { flowTick(t, r, duty, worklet.TrackerNow(skewedAt(fleet, time.Hour))) }

	tickAt(base)
	tickAt(start.Add(worklet.FlowDueGrace - time.Second))
	if got := toldOf(t, r, "t-1"); len(got) != 0 {
		t.Errorf("an item due a second short of its grace told %v on a node an hour ahead", got)
	}
	window := worklet.DefaultStuckAfterHours * time.Hour
	tickAt(changed.Add(window - time.Second))
	if got := toldOf(t, r, "t-2"); len(got) != 0 {
		t.Errorf("a held item a second short of its quiet window told %v on a node an hour ahead", got)
	}
	tickAt(changed.Add(window + time.Minute))
	if got := toldOf(t, r, "t-2"); !slices.Equal(got, []string{"lee:flow"}) {
		t.Errorf("past its quiet window the held item told %v, want its lead: the case's own premise", got)
	}

	// A WRITER WITH NO FLEET CLOCK IS REFUSED: it would judge a departed
	// seat's work on the node's own clock.
	if _, err := worklet.NewWriter(worklet.WriterDeps{Publisher: r.publisher, DB: r.db.Reader(),
		NodeID: r.nodeID, Claims: r.claims, Actor: r.nodeID, ActorKind: worklet.AuthorSystem,
		Now: func() time.Time { return r.at }}); err == nil {
		t.Errorf("a writer with no fleet clock was built")
	}
}
