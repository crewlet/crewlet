package schedule

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

var errSilent = errors.New("the store did not answer")

// silentFleet is the fleet's claim store with answers that can be lost.
type silentFleet struct {
	*memory.Fleet

	// marks is the mark every node over this fleet reads and moves.
	marks fakeMarks

	// silent loses the answer of every claim, and lands says whether the
	// write behind a lost one took place.
	silent, lands bool

	// unread loses the answer of every read of a minute, and unfinished every
	// write that ends a claim.
	unread, unfinished bool

	// stall is the wait for an answer that never comes, where it takes any.
	stall func(context.Context)

	// unreadable is one schedule or follow-up whose claims alone fail.
	unreadable string

	asked int
}

func (f *silentFleet) ClaimFire(ctx context.Context, minute string, claim coord.FireClaim) (bool, error) {
	f.asked++
	if f.unreadable != "" && strings.Contains(minute, f.unreadable) {
		if f.stall != nil {
			f.stall(ctx)
		}
		return false, errSilent
	}
	if !f.silent {
		return f.Fleet.ClaimFire(ctx, minute, claim)
	}
	if f.lands {
		if _, err := f.Fleet.ClaimFire(ctx, minute, claim); err != nil {
			return false, err
		}
	}
	if f.stall != nil {
		f.stall(ctx)
	}
	return false, errSilent
}

func (f *silentFleet) FinishFire(ctx context.Context, minute, runner string, claim uuid.UUID) error {
	if f.unfinished {
		return errSilent
	}
	return f.Fleet.FinishFire(ctx, minute, runner, claim)
}

func (f *silentFleet) FireMinuteClaims(ctx context.Context, minute string) ([]coord.FireClaim, error) {
	if f.unread {
		if f.stall != nil {
			f.stall(ctx)
		}
		return nil, errSilent
	}
	return f.Fleet.FireMinuteClaims(ctx, minute)
}

// deaf is a store that answers nothing for as long as it is waited for.
func deaf(ctx context.Context) { <-ctx.Done() }

// unansweredClaims is a ledger that answers no claim of some seats' fires, none of
// which lands: it fails at once or, where it hangs, once nobody waits any longer.
type unansweredClaims struct {
	Claimer
	hangs bool

	mu    sync.Mutex
	seats []string

	// asked is whose claims went unanswered, in the order they were made, and last
	// what the newest of them was for.
	asked []string
	last  Outcome
}

// leave puts u in front of the ledger of the harness that is built with it.
func (u *unansweredClaims) leave(o *Options) { u.Claimer, o.Ledger = o.Ledger, u }

func (u *unansweredClaims) Claim(ctx context.Context, run Run) (bool, error) {
	u.mu.Lock()
	unanswered := slices.Contains(u.seats, run.TargetHandle)
	if unanswered {
		u.asked = append(u.asked, run.TargetHandle)
		u.last = run.Outcome
	}
	u.mu.Unlock()
	if !unanswered {
		return u.Claimer.Claim(ctx, run)
	}
	if u.hangs {
		deaf(ctx)
	}
	return false, errSilent
}

// answer has every claim answered from here on.
func (u *unansweredClaims) answer() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seats = nil
}

// onFleet is a harness whose claims the fleet decides, and what this node's own
// history recorded of them.
func onFleet(t *testing.T, fleet *silentFleet, o *org.Organization, apply ...func(*Options)) (*harness, *MemoryLedger) {
	t.Helper()
	history := NewMemoryLedger()
	claimer, err := NewSharedClaimer(fleet, history)
	if err != nil {
		t.Fatalf("NewSharedClaimer: %v", err)
	}
	return build(t, o, append([]func(*Options){func(o *Options) { o.Ledger, o.Marks = claimer, &fleet.marks }}, apply...)...), history
}

// A CLAIM NOBODY ANSWERED IS ASKED AGAIN, and the fire goes out exactly once
// whether or not the first claim landed: its record names the claim, so this node
// finds its own. A peer that judged the fire meanwhile has dealt with it, having
// taken over the claim that landed. Mutation: claim under a fresh id each time,
// and the landed one's fire is lost.
func TestAClaimNobodyAnsweredSendsItsFireOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lands bool
		peer  bool
		want  int
	}{
		"it did not land":                    {want: 1},
		"it landed":                          {lands: true, want: 1},
		"a peer claimed the fire in between": {peer: true, want: 0},
		"it landed, and a peer took it over": {lands: true, peer: true, want: 0},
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
				got[minuteOf(row)] = row.Outcome
				if (row.TraceID != "") != (row.Outcome == OutcomeFired) {
					t.Fatalf("%v names a trace, or lacks one, though only what was published has a turn", row)
				}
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

// A FIRE THAT WAITED PAST THE CATCHUP CEILING IS RECORDED AS MISSED, under its own
// runner, never dropped without a row. Mutation: judge one at the ceiling as late, and
// the last tick that may send it doesn't try.
func TestAFireThatWaitedPastTheCatchupCeilingIsRecordedMissed(t *testing.T) {
	t.Parallel()
	claims := &unansweredClaims{seats: []string{"qa"}}
	h := build(t, roleOrg(), claims.leave, func(o *Options) {
		o.CatchupMin = time.Minute
		o.CatchupMax = 2 * time.Minute
	})
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 30))
	h.tick(tickAt(9, 2, 0))
	if got := h.waiting(); got != 1 || len(claims.asked) != 2 || claims.last != OutcomeFired {
		t.Fatalf("%d fires wait at the ceiling after %d claims, the last for %q, want 1 and 2, for %q: "+
			"past it, not at it, a fire is too late", got, len(claims.asked), claims.last, OutcomeFired)
	}
	claims.answer()
	h.tick(tickAt(9, 2, 10))
	if got := h.waiting(); got != 0 {
		t.Fatalf("%d fires still wait past the catchup ceiling", got)
	}
	rows := h.ledger.rows(t)
	if len(rows) != 1 || rows[0].TargetHandle != "qa" || rows[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("ledger rows = %v, want one missed-tick row for qa", rows)
	}
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("%d fires reached the seat past the ceiling", got)
	}
}

// FIRES THAT WAITED REACH THE SEAT TOGETHER, in the one partition every fire of a
// schedule shares, so the seat's dispatcher runs the latest and records the rest
// superseded (#559) instead of running each.
func TestFiresThatWaitedShareOnePartition(t *testing.T) {
	t.Parallel()
	claims := &unansweredClaims{seats: []string{"qa"}}
	h := build(t, roleOrg(org.Schedule{Name: "pulse", Cron: "* * * * *", Task: "check"}), claims.leave)
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 30))
	h.tick(tickAt(9, 1, 30))
	if got := len(h.q.inboxTasks()); got != 0 {
		t.Fatalf("%d fires reached a seat whose claims were not answered", got)
	}
	claims.answer()
	if got := h.tick(tickAt(9, 1, 40)); got != 2 {
		t.Fatalf("the first tick the store answered fired %d, want both waiting fires", got)
	}
	tasks := h.q.inboxTasks()
	if len(tasks) != 2 || notify.KeyOf(tasks[0].ev) != notify.KeyOf(tasks[1].ev) ||
		notify.KeyOf(tasks[0].ev) == "" {
		t.Fatalf("the waiting fires carry partitions %q and %q, want one shared partition",
			notify.KeyOf(tasks[0].ev), notify.KeyOf(tasks[1].ev))
	}
}

// A FIRST TICK'S FIRE WAITS LIKE ANY OTHER, beside the ones that came due after
// it. Mutation: leave the tick a first one while a fire waits, and it finds only
// the latest.
func TestAFirstTicksFireSurvivesTheNextOne(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
	h, _ := onFleet(t, fleet, roleOrg(org.Schedule{Name: "hourly", Cron: "0 * * * *", Task: "x"}))
	h.downSince(tickAt(8, 59, 30))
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

// A SKIP NOBODY ANSWERED OUTLIVES THE DUTY. The node it left drops it, and the next
// holder records it once, whether its claim landed or not. Mutation: take only a
// claimed send over, and a skip that landed is in no node's history.
func TestAnUnansweredSkipOutlivesTheDuty(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at    time.Time
		apply func(*Options)
		want  Outcome
	}{
		"a paused seat": {tickAt(9, 0, 10), func(o *Options) { o.Paused = func(uuid.UUID) (bool, error) { return true, nil } },
			OutcomeSkippedPaused},
		"a held company": {tickAt(9, 0, 10), func(o *Options) { o.Held = func() (bool, error) { return true, nil } },
			OutcomeSkippedHeld},
		"a missed fire": {tickAt(17, 0, 0), func(*Options) {}, OutcomeSkippedCatchup},
	} {
		for _, lands := range []bool{true, false} {
			holds := true
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true, lands: lands}
			h, history := onFleet(t, fleet, roleOrg(), c.apply, func(o *Options) {
				o.Duty = func(context.Context) (bool, error) { return holds, nil }
			})
			h.seed(tickAt(8, 59, 30))
			h.tick(c.at)
			fleet.silent, holds = false, false
			h.tick(c.at.Add(10 * time.Second))
			if rows := history.Rows(); len(rows) != 0 || h.waiting() != 0 {
				t.Errorf("%s, its claim landed %v: the node without the duty holds %v with %d waiting, want none",
					name, lands, rows, h.waiting())
			}
			next, recorded := onFleet(t, fleet, roleOrg(), c.apply)
			next.tick(c.at.Add(20 * time.Second))
			next.tick(c.at.Add(30 * time.Second))
			if rows := recorded.Rows(); len(rows) != 1 || rows[0].Outcome != c.want || next.waiting() != 0 {
				t.Errorf("%s, its claim landed %v: the next holder's history holds %v with %d waiting, want one %s",
					name, lands, rows, next.waiting(), c.want)
			}
		}
	}
}

// ONE FIRE IS NOT BOTH MISSED AND SENT: the node the duty left drops the fire it had
// waiting, which the next holder records as missed under a claim this one's own would
// not meet. Mutation: keep it, and the history says the fire was missed and ran.
func TestAFireTheNextHolderRecordedAsMissedIsNotSent(t *testing.T) {
	t.Parallel()
	off := org.Schedule{Name: "smoke", Cron: "0 9 * * *", Task: "x", Catchup: org.Off()}
	holds := true
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
	h, history := onFleet(t, fleet, roleOrg(off), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return holds, nil }
	})
	h.seed(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	fleet.silent, holds = false, false
	next, missed := onFleet(t, fleet, roleOrg(off))
	next.tick(tickAt(9, 5, 10))
	if rows := missed.Rows(); len(rows) != 1 || rows[0].Outcome != OutcomeSkippedCatchup {
		t.Fatalf("the next holder's history holds %v, want the fire as missed", rows)
	}
	if got := h.tick(tickAt(9, 5, 20)); got != 0 || len(history.Rows()) != 0 || h.waiting() != 0 {
		t.Errorf("sent %d with %v in the history and %d waiting, want none", got, history.Rows(), h.waiting())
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
	h.downSince(tickAt(8, 59, 30))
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

// A WAITING FIRE GOES WITH ITS SCHEDULE, as a due one does: removed, switched off
// or given to another runner, it is not sent. One still declared runs as declared
// now.
func TestAWaitingFireFollowsTheLiveSchedule(t *testing.T) {
	t.Parallel()
	edited := org.Schedule{Name: "daily", Cron: "0 9 * * *", Task: "the new task"}
	off := edited
	off.Enabled = org.Off()
	old := roleOrg(org.Schedule{Name: "daily", Cron: "0 9 * * *", Task: "the old task"})
	moved := unitOrg(org.TargetLead)
	moved.Units[0].Lead = "qa-dev"
	for name, c := range map[string]struct {
		was, now *org.Organization
		want     int
	}{
		"removed":       {old, roleOrg(org.Schedule{Name: "other", Cron: "0 1 * * *", Task: "x"}), 0},
		"switched off":  {old, roleOrg(off), 0},
		"another's now": {unitOrg(org.TargetLead), moved, 0},
		"edited":        {old, roleOrg(edited), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
			h, _ := onFleet(t, fleet, c.was)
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

// A MINUTE NOBODY ANSWERS FOR COSTS A TICK ITS BUDGET TOO. Mutation: read it
// without one, and the tick waits for as long as the store is silent.
func TestAnUnansweredMinuteEndsTheTick(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, _ := onFleet(t, &silentFleet{Fleet: memory.NewFleet(), unread: true, stall: deaf}, roleOrg())
		h.downSince(tickAt(8, 59, 30))
		start := time.Now()
		h.tick(tickAt(17, 0, 0))
		if took := time.Since(start); took != claimBudget || h.waiting() != 1 {
			t.Fatalf("the tick took %v with %d waiting, want %v and the miss still to ask", took, h.waiting(), claimBudget)
		}
	})
}

// A FIRE OLDER THAN THE CLAIMS ARE KEPT IS NOT JUDGED. A node that evaluated
// nothing for ten days has a window three days longer than the ledger's memory,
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
