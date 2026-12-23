package schedule

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
)

var errSilent = errors.New("the store did not answer")

// silentFleet is the fleet's claim store with answers that can be lost.
type silentFleet struct {
	*memory.Fleet

	// silent loses the answer of every claim, and lands says whether the
	// write behind a lost one took place.
	silent, lands bool

	// unread loses the answer of every read of a minute.
	unread bool

	// stall is the wait for an answer that is lost, where it takes any.
	stall func(context.Context)

	// unreadable is one schedule whose claims alone fail, at once.
	unreadable string

	asked int
}

func (f *silentFleet) ClaimFire(ctx context.Context, minute, runner string, claim uuid.UUID, at time.Time) (bool, error) {
	f.asked++
	if f.unreadable != "" && strings.Contains(minute, f.unreadable) {
		return false, errSilent
	}
	if !f.silent {
		return f.Fleet.ClaimFire(ctx, minute, runner, claim, at)
	}
	if f.lands {
		if _, err := f.Fleet.ClaimFire(ctx, minute, runner, claim, at); err != nil {
			return false, err
		}
	}
	if f.stall != nil {
		f.stall(ctx)
	}
	return false, errSilent
}

func (f *silentFleet) FireMinuteClaimed(ctx context.Context, minute string) (bool, error) {
	if f.unread {
		return false, errSilent
	}
	return f.Fleet.FireMinuteClaimed(ctx, minute)
}

func (f *silentFleet) FireHeldBy(ctx context.Context, minute, runner string, claim uuid.UUID) (bool, error) {
	if f.unread {
		return false, errSilent
	}
	return f.Fleet.FireHeldBy(ctx, minute, runner, claim)
}

// flakyHistory is this node's history with writes that can fail.
type flakyHistory struct {
	*MemoryLedger

	// full fails every history row, and stuck every close of an open claim.
	full, stuck bool
}

func (h *flakyHistory) Claim(ctx context.Context, run Run) (bool, error) {
	if h.full {
		return false, errSilent
	}
	return h.MemoryLedger.Claim(ctx, run)
}

func (h *flakyHistory) CloseClaim(ctx context.Context, claim uuid.UUID) error {
	if h.stuck {
		return errSilent
	}
	return h.MemoryLedger.CloseClaim(ctx, claim)
}

// onFleet is a harness whose claims the fleet decides, and what this node's own
// history recorded of them.
func onFleet(t *testing.T, fleet *silentFleet, o *org.Organization, apply ...func(*Options)) (*harness, *flakyHistory) {
	t.Helper()
	history := &flakyHistory{MemoryLedger: NewMemoryLedger()}
	h := build(t, o, append([]func(*Options){claimingOn(t, fleet, history)}, apply...)...)
	return h, history
}

// claimingOn wires a scheduler to a claimer over fleet and history, as the engine
// does at each start.
func claimingOn(t *testing.T, fleet *silentFleet, history Ledger) func(*Options) {
	t.Helper()
	claimer, err := NewSharedClaimer(fleet, history)
	if err != nil {
		t.Fatalf("NewSharedClaimer: %v", err)
	}
	return func(o *Options) { o.Ledger = claimer }
}

// restartOn is a restart of the node whose history this is: what it kept in
// memory is gone, its claimer's included.
func (h *harness) restartOn(fleet *silentFleet, history Ledger) {
	h.t.Helper()
	claimingOn(h.t, fleet, history)(&h.opts)
	h.restart()
}

// outcomes is the history by the hour each fire was due and its runner.
func (h *flakyHistory) outcomes() map[string]Outcome {
	got := map[string]Outcome{}
	for _, row := range h.Rows() {
		got[row.FireLabel[9:]+" "+row.TargetHandle] = row.Outcome
	}
	return got
}

// A CLAIM NOBODY ANSWERED IS ASKED AGAIN, and the fire goes out exactly once
// whether or not the first claim landed: its record names the claim, so this node
// finds its own and nobody else's. Mutation: claim under a fresh id each time,
// and the landed one's fire is lost.
func TestAClaimNobodyAnsweredSendsItsFireOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lands bool
		peer  bool
		want  int
	}{
		"it did not land":                      {want: 1},
		"it landed":                            {lands: true, want: 1},
		"a peer claimed the fire in between":   {peer: true, want: 0},
		"it landed, and a peer was refused it": {lands: true, peer: true, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: c.lands}
			h, history := onFleet(t, fleet, roleOrg())
			h.seed(tickAt(8, 59, 30))
			for s := range 3 {
				if got := h.tick(tickAt(9, 0, 10+10*s)); got != 0 {
					t.Fatalf("a tick whose claim went unanswered sent %d fires", got)
				}
			}
			fleet.silent = false
			if c.peer {
				peer, _ := onFleet(t, fleet, roleOrg())
				peer.seed(tickAt(8, 59, 30))
				if got := peer.tick(tickAt(9, 0, 35)); got != 1-c.want {
					t.Fatalf("the peer sent %d fires, want %d", got, 1-c.want)
				}
			}
			if got := h.tick(tickAt(9, 0, 40)); got != c.want {
				t.Fatalf("the first tick the store answered sent %d fires, want %d", got, c.want)
			}
			h.tick(tickAt(9, 0, 50))
			if got := len(h.q.inboxTasks()); got != c.want {
				t.Fatalf("%d fires reached the seat, want %d", got, c.want)
			}
			if got := len(history.Rows()); got != c.want {
				t.Fatalf("this node's history holds %d rows, want %d: %v", got, c.want, history.Rows())
			}
		})
	}
}

// EVERY FIRE OF A LONG OUTAGE IS SENT ONCE OR RECORDED AS MISSED ONCE, never both
// and never neither: past the ceiling a fire is too late to run, and it is
// recorded when the store can record it. Mutation: close the window at the
// ceiling, and the morning's fires leave no trace.
func TestAnOutagePastTheCatchupCeilingAccountsForEveryFire(t *testing.T) {
	t.Parallel()
	hourly := org.Schedule{Name: "hourly", Cron: "0 * * * *", Task: "x"}
	for _, lands := range []bool{false, true} {
		t.Run(fmt.Sprintf("claims landed: %v", lands), func(t *testing.T) {
			t.Parallel()
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: lands}
			h, history := onFleet(t, fleet, roleOrg(hourly))
			h.seed(tickAt(8, 59, 30))
			for hour := 9; hour < 14; hour++ {
				for _, minute := range []int{0, 20, 40} {
					h.tick(tickAt(hour, minute, 10))
				}
			}
			fleet.silent = false
			sent := h.tick(tickAt(13, 50, 0)) + h.tick(tickAt(13, 50, 10))
			got := map[string]Outcome{}
			for _, row := range history.Rows() {
				got[row.FireLabel[9:]] = row.Outcome
			}
			want := map[string]Outcome{"0900": OutcomeSkippedCatchup, "1000": OutcomeSkippedCatchup,
				"1100": OutcomeSkippedCatchup, "1200": OutcomeFired, "1300": OutcomeFired}
			if !maps.Equal(got, want) {
				t.Fatalf("the history holds %v, want %v", got, want)
			}
			if n := len(h.q.inboxTasks()); sent != 2 || n != 2 {
				t.Fatalf("sent %d fires, %d reached the seat; want 2", sent, n)
			}
		})
	}
}

// A FIRST TICK'S FIRE WAITS LIKE ANY OTHER, beside the ones that came due after
// it. Mutation: leave the tick a first one while a fire waits, and it finds only
// the latest.
func TestAFirstTicksFireSurvivesTheNextOne(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
	h, _ := onFleet(t, fleet, roleOrg(org.Schedule{Name: "hourly", Cron: "0 * * * *", Task: "x"}))
	h.tick(tickAt(9, 0, 10))
	h.tick(tickAt(10, 0, 10))
	fleet.silent = false
	if got := h.tick(tickAt(10, 0, 20)); got != 2 {
		t.Fatalf("sent %d fires, want the 09:00 and the 10:00", got)
	}
}

// A SKIP NOBODY ANSWERED IS ASKED AGAIN TOO, or the resume finds the fire
// neither sent nor recorded. A seat resumed meanwhile gets it.
func TestAnUnansweredSkipIsRecordedLater(t *testing.T) {
	t.Parallel()
	for name, resumed := range map[string]bool{"still paused": false, "resumed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paused := true
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: true}
			h, history := onFleet(t, fleet, roleOrg(), func(o *Options) {
				o.Paused = func(uuid.UUID) (bool, error) { return paused, nil }
			})
			h.seed(tickAt(8, 59, 30))
			h.tick(tickAt(9, 0, 10))
			fleet.silent, paused = false, !resumed
			h.tick(tickAt(9, 0, 20))
			want := OutcomeSkippedPaused
			if resumed {
				want = OutcomeFired
			}
			if rows := history.Rows(); len(rows) != 1 || rows[0].Outcome != want {
				t.Fatalf("the history holds %v, want one %s", rows, want)
			}
		})
	}
}

// A MISS IS RECORDED ONCE HOWEVER ITS ANSWERS ARE LOST. The first tick finds the
// morning's fire too old to run; its minute cannot be read, then the skip lands
// unanswered. Mutation: ask for the minute again after that, and the skip's own
// claim reads as somebody's, so the history never gets its row.
func TestAMissWhoseSkipLandedUnansweredIsRecorded(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: true, unread: true}
	h, history := onFleet(t, fleet, roleOrg())
	h.tick(tickAt(17, 0, 0))
	if fleet.asked != 0 {
		t.Fatalf("%d claims on a minute that could not be read, want none", fleet.asked)
	}
	fleet.unread = false
	h.tick(tickAt(17, 0, 10))
	if fleet.asked != 1 || h.waiting() != 1 {
		t.Fatalf("%d claims, %d waiting; want the skip asked for once and waiting", fleet.asked, h.waiting())
	}
	fleet.silent = false
	h.tick(tickAt(17, 0, 20))
	h.tick(tickAt(17, 0, 30))
	rows := history.Rows()
	if len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup || rows[0].TargetHandle != "" {
		t.Fatalf("the history holds %v, want one missed fire of no runner", rows)
	}
}

// A NODE THAT LOST THE DUTY STILL SENDS WHAT IT CLAIMED. An outage outlasts the
// duty's lease, so the next holder may be a peer, and the peer is refused the
// claim that landed. Mutation: settle on the duty alone, and nobody sends it.
func TestAClaimThatLandedIsSentAfterTheDutyMoved(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: true}
	holds := true
	h, _ := onFleet(t, fleet, roleOrg(), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return holds, nil }
	})
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	fleet.silent, holds = false, false

	peer, _ := onFleet(t, fleet, roleOrg())
	if got := peer.tick(tickAt(9, 1, 0)); got != 0 {
		t.Fatalf("the next holder sent %d fires another node had claimed", got)
	}
	if got := h.tick(tickAt(9, 1, 10)); got != 1 {
		t.Fatalf("the node whose claim landed sent %d fires, want 1", got)
	}
	if got := h.lastTick(); !got.Equal(tickAt(9, 0, 10)) {
		t.Fatalf("a node without the duty moved its window to %v", got)
	}
}

// A RESTART FORGETS THE CLAIMS IT MADE, so a fire whose claim landed is not sent:
// nothing says whether the process before it had sent it. It is RECORDED AS
// SKIPPED instead, whichever node holds the duty then, and once. One whose claim
// did not land is anybody's, and leaves no trace of the claim.
//
// Mutation: drop the claims kept open, and a landed one is in no history; settle
// them on the duty alone, and "the duty moved" is; record one the fleet holds
// under no such claim, and "it did not land" is sent and skipped.
func TestAClaimARestartLeftIsRecordedAsSkipped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lands, moved bool
		sent         int
		want         map[string]Outcome
	}{
		"it landed":                           {lands: true, want: map[string]Outcome{"0900 qa": OutcomeSkippedCatchup}},
		"it landed, and the duty moved":       {lands: true, moved: true, want: map[string]Outcome{"0900 qa": OutcomeSkippedCatchup}},
		"it did not land":                     {sent: 1, want: map[string]Outcome{"0900 qa": OutcomeFired}},
		"it did not land, and the duty moved": {moved: true, want: map[string]Outcome{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holds := true
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: c.lands}
			h, history := onFleet(t, fleet, roleOrg(), func(o *Options) {
				o.Duty = func(context.Context) (bool, error) { return holds, nil }
			})
			h.seed(tickAt(8, 59, 30))
			h.tick(tickAt(9, 0, 10))
			if rows := history.Rows(); len(rows) != 0 {
				t.Fatalf("a fire whose claim is still asked for is recorded: %v", rows)
			}

			// The store is still silent when the node is back, so what is left
			// stays open rather than being judged.
			holds, fleet.unread = !c.moved, true
			h.restartOn(fleet, history)
			h.tick(tickAt(9, 0, 20))
			if rows := history.Rows(); len(rows) != 0 {
				t.Fatalf("a claim nobody could be asked about is recorded: %v", rows)
			}
			fleet.silent, fleet.unread = false, false
			sent := h.tick(tickAt(9, 0, 30)) + h.tick(tickAt(9, 0, 40))
			if sent != c.sent {
				t.Errorf("the restarted node sent %d fires, want %d", sent, c.sent)
			}
			if got := history.outcomes(); !maps.Equal(got, c.want) {
				t.Errorf("the history holds %v, want %v", got, c.want)
			}
			if open, err := history.OpenClaims(t.Context()); err != nil || len(open) != 0 {
				t.Errorf("%d claims are still open (%v), want none", len(open), err)
			}
		})
	}
}

// A FIRE THAT WAS SENT IS NEVER CALLED SKIPPED because its own claim could not be
// closed, or its row not written, when it was. Mutation: settle before writing the
// rows that are owed, and "its row was not written" reads as skipped.
func TestASentFireIsNotSettledAsSkipped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		full, stuck, restart bool
	}{
		"its claim was not closed":                    {stuck: true},
		"its claim was not closed before the restart": {stuck: true, restart: true},
		"its row was not written":                     {full: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := &silentFleet{Fleet: memory.NewFleet()}
			h, history := onFleet(t, fleet, roleOrg())
			history.full, history.stuck = c.full, c.stuck
			h.seed(tickAt(8, 59, 30))
			if got := h.tick(tickAt(9, 0, 10)); got != 1 {
				t.Fatalf("sent %d fires, want 1", got)
			}
			history.full, history.stuck = false, false
			if c.restart {
				h.restartOn(fleet, history)
			}
			h.tick(tickAt(9, 0, 20))
			if got, want := history.outcomes(), (map[string]Outcome{"0900 qa": OutcomeFired}); !maps.Equal(got, want) {
				t.Errorf("the history holds %v, want %v", got, want)
			}
			if open, err := history.OpenClaims(t.Context()); err != nil || len(open) != 0 {
				t.Errorf("%d claims are still open (%v), want none", len(open), err)
			}
		})
	}
}

// A SKIP A RESTART LEFT IS RECORDED AS THE SKIP IT WAS. Mutation: leave every
// claim as a missed tick, and a paused seat's reads as one.
func TestASkipARestartLeftKeepsItsReason(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: true}
	h, history := onFleet(t, fleet, roleOrg(), func(o *Options) {
		o.Paused = func(uuid.UUID) (bool, error) { return true, nil }
	})
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	fleet.silent = false
	h.restartOn(fleet, history)
	h.tick(tickAt(9, 0, 20))
	if got, want := history.outcomes(), (map[string]Outcome{"0900 qa": OutcomeSkippedPaused}); !maps.Equal(got, want) {
		t.Fatalf("the history holds %v, want %v", got, want)
	}
}

// A FOLLOW-UP'S CLAIM IS NEVER LEFT: its row stays due and it is sent again after a
// restart, so a skip beside it would be a lie. Mutation: keep every claim open.
func TestAFollowUpsUnansweredClaimIsNotKept(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: true}
	book := &followUpBook{}
	book.put(followUpOf("qa", tickAt(9, 0, 0), ""))
	h, history := onFleet(t, fleet, seatOnlyOrg(), withBook(book))
	h.tick(tickAt(9, 0, 10))
	open, err := history.OpenClaims(t.Context())
	if rows := history.Rows(); fleet.asked != 1 || err != nil || len(open) != 0 || len(rows) != 0 {
		t.Fatalf("%d claims asked for, %d kept open (%v), the history holds %v; want one that leaves nothing",
			fleet.asked, len(open), err, rows)
	}
}

// A WAITING FIRE GOES WITH ITS SCHEDULE, as a due one does: removed, switched off
// or given to another runner, it is not sent. One still declared runs as declared
// now.
func TestAWaitingFireFollowsTheLiveSchedule(t *testing.T) {
	t.Parallel()
	edited := org.Schedule{Name: "daily", Cron: "0 9 * * *", Task: "the new task"}
	off := edited
	off.Enabled = org.Off()
	for name, c := range map[string]struct {
		now  *org.Organization
		want int
	}{
		"removed":      {roleOrg(org.Schedule{Name: "other", Cron: "0 1 * * *", Task: "x"}), 0},
		"switched off": {roleOrg(off), 0},
		"edited":       {roleOrg(edited), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
			h, _ := onFleet(t, fleet, roleOrg(org.Schedule{Name: "daily", Cron: "0 9 * * *", Task: "the old task"}))
			h.seed(tickAt(8, 59, 30))
			h.tick(tickAt(9, 0, 10))
			fleet.silent = false
			h.reload(c.now)
			if got := h.tick(tickAt(9, 0, 20)); got != c.want {
				t.Fatalf("sent %d fires, want %d", got, c.want)
			}
			for _, sent := range h.q.inboxTasks() {
				if task, _ := events.DataAs[*types.TaskAssigned](sent.ev); task.Description != edited.Task {
					t.Fatalf("the seat was asked %q, want the schedule's task as it is now", task.Description)
				}
			}
		})
	}
}

// A STORE THAT ANSWERS NOTHING COSTS A TICK ITS BUDGET, however many fires are
// due, and none of them is lost. Mutation: ask for every fire, and the tick takes
// a hundred seconds.
func TestASilentStoreEndsTheTick(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, stall: func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-time.After(4 * time.Second):
			}
		}}
		h, _ := onFleet(t, fleet, roleOrg(manySchedules(20)...))
		h.seed(tickAt(8, 59, 30))
		start := time.Now()
		h.tick(tickAt(9, 0, 10))
		if took := time.Since(start); took != claimBudget || fleet.asked != 3 {
			t.Fatalf("the tick took %v over %d claims, want %v and the third cut short", took, fleet.asked, claimBudget)
		}
		fleet.silent = false
		if got := h.tick(tickAt(9, 0, 20)); got != 20 {
			t.Fatalf("sent %d fires once the store answered, want all 20", got)
		}
	})
}

// ONE RECORD THE STORE CANNOT READ HOLDS UP NOBODY ELSE'S FIRE. Mutation: end the
// tick at the first claim that fails, and the schedules after it never run again.
func TestAClaimThatKeepsFailingHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), unreadable: "s00"}
	h, _ := onFleet(t, fleet, roleOrg(manySchedules(5)...))
	h.seed(tickAt(8, 59, 30))
	if got := h.tick(tickAt(9, 0, 10)); got != 4 {
		t.Fatalf("sent %d fires, want the four whose claims were answered", got)
	}
	if got := h.waiting(); got != 1 {
		t.Fatalf("%d fires wait, want the one", got)
	}
}

// A FIRE OLDER THAN THE CLAIMS ARE KEPT IS NOT JUDGED. A node that wins the duty
// again after ten days has a window three days longer than the ledger's memory,
// and those days read unclaimed whoever ran them. Inside the ceiling it still
// fires, and in between it asks and records.
func TestAWindowOlderThanTheClaimsIsNotJudged(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	h, history := onFleet(t, fleet, roleOrg())
	h.seed(tickAt(9, 30, 0).Add(-10 * 24 * time.Hour))
	if got := h.tick(tickAt(9, 30, 0)); got != 1 {
		t.Fatalf("sent %d fires, want this morning's", got)
	}
	var days []string
	for _, row := range history.Rows() {
		if row.Outcome == OutcomeSkippedCatchup {
			days = append(days, row.FireLabel[:8])
		}
	}
	slices.Sort(days)
	oldest := tickAt(9, 0, 0).Add(-6 * 24 * time.Hour).Format("20060102")
	if len(days) != 6 || days[0] != oldest {
		t.Fatalf("recorded as missed: %v, want the six days from %s on", days, oldest)
	}
}

// manySchedules is n schedules due at 09:00 each, named s00 on.
func manySchedules(n int) []org.Schedule {
	out := make([]org.Schedule, n)
	for i := range out {
		out[i] = org.Schedule{Name: fmt.Sprintf("s%02d", i), Cron: "0 9 * * *", Task: "x"}
	}
	return out
}
