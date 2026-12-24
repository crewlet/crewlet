package schedule

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/org"
)

func hourlyFrom(name, cron string) org.Schedule {
	return org.Schedule{Name: name, Cron: cron, Task: "x"}
}

// EVERY FIRE SINCE THE MARK IS SENT OR RECORDED, whoever takes the duty over and
// however long nobody held it. Mutation: judge the newest fire alone, as a node
// with no mark would, and the morning's others leave no trace.
func TestADutyThatMovesLeavesNoFireUnaccountedFor(t *testing.T) {
	t.Parallel()
	off := hourlyFrom("s", "0 * * * *")
	off.Catchup = org.Off()
	for name, c := range map[string]struct {
		schedule    org.Schedule
		since, till time.Time
		want        string
	}{
		"a morning nobody held it": {hourlyFrom("s", "0 * * * *"), tickAt(8, 30, 0), tickAt(12, 10, 0),
			"0900 missed, 1000 missed, 1100 missed, 1200 fired"},
		"the newest too late as well": {hourlyFrom("s", "0 * * * *"), tickAt(8, 30, 0), tickAt(11, 40, 0),
			"0900 missed, 1000 missed, 1100 missed"},
		"away for a tick, catchup off":    {off, tickAt(8, 59, 55), tickAt(9, 0, 30), "0900 fired"},
		"away for longer, catchup off":    {off, tickAt(8, 59, 55), tickAt(9, 5, 0), "0900 missed"},
		"nothing was due in the meantime": {hourlyFrom("s", "0 * * * *"), tickAt(9, 0, 5), tickAt(9, 50, 0), ""},
	} {
		h := build(t, roleOrg(c.schedule))
		h.downSince(c.since)
		h.tick(c.till)
		h.tick(c.till.Add(10 * time.Second))
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
	}
}

// WITH NO MARK THERE IS NO PAST: the company starts now, or at its activation
// where that is later, and what came due since the loop began is still sent.
// Mutation: judge the most recent fire of a node that finds no mark, and a new
// company opens with yesterday's standup recorded as missed.
func TestWithNoMarkNothingBeforeTheStartIsJudged(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		from, activated, at time.Time
		want                string
	}{
		"a first start":                          {at: tickAt(17, 0, 0)},
		"a fire since the loop began":            {from: tickAt(8, 59, 55), at: tickAt(9, 0, 5), want: "0900 fired"},
		"one since then, before the activation":  {from: tickAt(8, 59, 55), activated: tickAt(9, 0, 2), at: tickAt(9, 0, 5)},
		"an activation of long ago":              {activated: tickAt(6, 0, 0), at: tickAt(17, 0, 0)},
		"a loop that judged nothing for an hour": {from: tickAt(8, 30, 0), at: tickAt(9, 30, 0)},
	} {
		h := build(t, roleOrg(), func(o *Options) { o.Activated = func() time.Time { return c.activated } })
		h.s.from = c.from
		h.tick(c.at)
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
		if got := h.marks.through(); !got.Equal(c.at) {
			t.Errorf("%s: the mark stands at %v, want the tick's %v", name, got, c.at)
		}
	}
}

// THE MARK NEVER PASSES A FIRE THAT IS NOT SETTLED, whatever held it up, so the
// next holder finds it. Mutation: move the mark to the tick whatever waits, and
// the node that takes the duty over finds nothing to send.
func TestTheMarkWaitsForTheOldestUnsettledFire(t *testing.T) {
	t.Parallel()
	refused := refuseMailboxes("qa")
	for name, c := range map[string]struct {
		fleet *silentFleet
		apply func(*Options)
		tick  time.Time
		want  string
	}{
		"its claim was not answered": {fleet: &silentFleet{silent: true}, tick: tickAt(9, 0, 10), want: "0900 fired"},
		"its mailbox is not confirmed": {fleet: &silentFleet{}, tick: tickAt(9, 0, 10), want: "0900 fired",
			apply: func(o *Options) { o.Mailboxes = refused }},
		"whether it ran could not be read": {fleet: &silentFleet{unread: true}, tick: tickAt(17, 0, 0), want: "0900 missed"},
		"its record was refused":           {fleet: &silentFleet{silent: true}, tick: tickAt(17, 0, 0), want: "0900 missed"},
	} {
		c.fleet.Fleet = memory.NewFleet()
		apply := []func(*Options){}
		if c.apply != nil {
			apply = append(apply, c.apply)
		}
		h, _ := onFleet(t, c.fleet, roleOrg(), apply...)
		h.downSince(tickAt(8, 59, 30))
		h.tick(c.tick)
		if got := c.fleet.marks.through(); !got.Before(tickAt(9, 0, 0)) { //fixedwait:stated instants the case names
			t.Errorf("%s: the mark stands at %v, past the 09:00 fire that waits", name, got)
		}
		c.fleet.silent, c.fleet.unread = false, false

		next, history := onFleet(t, c.fleet, roleOrg())
		next.tick(c.tick.Add(10 * time.Second))
		next.ledger.inner = history
		if got := next.history(); got != c.want {
			t.Errorf("%s: the next holder's history holds %q, want %q", name, got, c.want)
		}
		if got := c.fleet.marks.through(); !got.Equal(c.tick.Add(10 * time.Second)) {
			t.Errorf("%s: once it is settled the mark stands at %v, want the tick", name, got)
		}
	}
}

// A TICK CUT SHORT LEAVES THE MARK AT THE OLDEST IT LEFT. Mutation: count what
// the budget cut off as settled, and nineteen of twenty misses are lost to a
// restart.
func TestATickCutShortLeavesTheMarkBehind(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(hourlyFrom("s", "0 * * * *")))
	h.downSince(tickAt(0, 30, 0))
	ctx, cancel := context.WithCancel(t.Context())
	reads := 0
	h.opts.Ledger = cutShort{h.ledger, func() {
		if reads++; reads == 3 {
			cancel()
		}
	}}
	h.restart()
	h.s.Tick(ctx, tickAt(6, 45, 0))
	h.opts.Ledger = h.ledger
	h.restart()
	h.tick(tickAt(6, 45, 10))
	if got := h.history(); got != "0100 missed, 0200 missed, 0300 missed, 0400 missed, 0500 missed, 0600 missed" {
		t.Errorf("the history holds %q, want every hour", got)
	}
}

// cutShort is a ledger that ends the tick once it is asked for a third minute.
type cutShort struct {
	*countingLedger
	asked func()
}

func (c cutShort) MinuteRunners(ctx context.Context, minute FireMinute) ([]string, error) {
	c.asked()
	return c.countingLedger.MinuteRunners(ctx, minute)
}

// A HOLDER WHOSE CLOCK IS BEHIND THE MARK neither judges nor moves it, so nothing
// is sent twice and nothing settled comes open again. Mutation: judge from the
// mark whatever this clock says, or write the mark back to it.
func TestAClockBehindTheMarkJudgesNothing(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.downSince(tickAt(9, 5, 0))
	if got := h.tick(tickAt(9, 0, 10)); got != 0 || h.history() != "" {
		t.Fatalf("a tick behind the mark sent %d and recorded %q", got, h.history())
	}
	if got := h.marks.through(); !got.Equal(tickAt(9, 5, 0)) {
		t.Fatalf("the mark moved to %v, want it where it stood", got)
	}
	h.tick(tickAt(9, 5, 10))
	if got := h.history(); got != "" {
		t.Fatalf("past the mark, the history holds %q, want nothing the last holder settled", got)
	}
}

// A CLOCK THAT STEPS BACK MID-TENURE starts again from the mark. Mutation: keep
// the window, and it is judged a second time.
func TestAClockThatStepsBackReadsTheMarkAgain(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 55))
	h.tick(tickAt(9, 0, 5))
	reads := h.ledger.count()
	h.tick(tickAt(8, 59, 50))
	h.tick(tickAt(9, 0, 0))
	if got := h.ledger.count(); got != reads {
		t.Fatalf("%d fires were asked for again after the clock stepped back", got-reads)
	}
	if got := h.marks.through(); !got.Equal(tickAt(9, 0, 5)) {
		t.Fatalf("the mark moved to %v, want it where it stood", got)
	}
}

// A SCHEDULE IS MISSED ONLY AT TIMES IT HAD. Each of these changed while nobody
// held the duty, from the 08:30 the mark stands at, and was activated at 11:30.
// Mutation: judge every schedule from the mark, and each is recorded as missed all
// morning.
func TestAScheduleChangedMeanwhileIsNotMissedBefore(t *testing.T) {
	t.Parallel()
	was := hourlyFrom("s", "0 * * * *")
	moved := was
	moved.Timezone = "Asia/Kolkata"
	two := func(lead string) *org.Organization {
		o := unitOrg(org.TargetLead)
		o.Units[0].Lead, o.Units[0].Schedules[0].Cron = lead, "0 * * * *"
		return o
	}
	for name, c := range map[string]struct {
		old, now *org.Organization
		want     string
	}{
		"unchanged":         {roleOrg(was), roleOrg(was), "0900 missed, 1000 missed, 1100 missed, 1200 fired"},
		"its task alone":    {roleOrg(was), roleOrg(org.Schedule{Name: "s", Cron: was.Cron, Task: "y"}), "0900 missed, 1000 missed, 1100 missed, 1200 fired"},
		"added":             {roleOrg(hourlyFrom("other", "0 0 1 1 *")), roleOrg(was), "1200 fired"},
		"its times":         {roleOrg(hourlyFrom("s", "30 7 * * *")), roleOrg(was), "1200 fired"},
		"its zone":          {roleOrg(was), roleOrg(moved), ""},
		"whom it wakes":     {two("qa-dev"), two("qa-lead"), "1200 fired"},
		"removed":           {roleOrg(was), roleOrg(hourlyFrom("other", "0 0 1 1 *")), ""},
		"no company at all": {roleOrg(was), nil, ""},
	} {
		at := tickAt(12, 0, 10)
		h := build(t, c.old, func(o *Options) { o.Activated = func() time.Time { return tickAt(11, 30, 1) } })
		h.downSince(tickAt(8, 30, 0))
		h.reload(c.now)
		h.tick(at)
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
		if got := h.marks.through(); !got.Equal(at) {
			t.Errorf("%s: the mark stands at %v, want the tick: nothing of a schedule that is gone stays open", name, got)
		}
	}
}

// AND A SCHEDULE SWITCHED OFF AND ON AGAIN WAS NOT DUE IN BETWEEN, neither to the
// node that saw it nor to one that starts later, nor was any while a loop an apply
// armed was not running. Mutation: keep a schedule's place while it is off, or
// leave it in the mark.
func TestAScheduleSwitchedOffIsNotMissedMeanwhile(t *testing.T) {
	t.Parallel()
	on := hourlyFrom("s", "0 * * * *")
	off := on
	off.Enabled = org.Off()
	for name, meanwhile := range map[string]func(h *harness){
		"by the node that saw it": func(*harness) {},
		"by the next holder":      func(h *harness) { h.restart() },
	} {
		var activated time.Time
		h := build(t, roleOrg(on), func(o *Options) { o.Activated = func() time.Time { return activated } })
		h.seed(tickAt(8, 59, 55))
		h.tick(tickAt(9, 0, 5))
		activated = tickAt(9, 0, 8)
		h.reload(roleOrg(off))
		for at := tickAt(9, 0, 15); at.Before(tickAt(11, 30, 0)); at = at.Add(30 * time.Second) { //fixedwait:stated instants the case names
			h.tick(at)
		}
		meanwhile(h)
		activated = tickAt(11, 30, 1)
		h.reload(roleOrg(on))
		h.tick(tickAt(11, 30, 10))
		h.tick(tickAt(12, 0, 5))
		if got := h.history(); got != "0900 fired, 1200 fired" {
			t.Errorf("%s: the history holds %q, want nothing of the hours it was off", name, got)
		}
	}

	armed := build(t, roleOrg(on), func(o *Options) {
		o.Armed, o.Activated = tickAt(11, 30, 0), func() time.Time { return tickAt(11, 30, 0) }
	})
	armed.downSince(tickAt(8, 30, 0))
	armed.tick(tickAt(12, 0, 5))
	if got := armed.history(); got != "1200 fired" {
		t.Errorf("a loop an apply armed: the history holds %q, want nothing from before the apply", got)
	}
}

// A NODE THAT APPLIES A CHANGE LATE owes it the fires since it was activated.
// Mutation: judge a schedule this node first sees from its last tick, and the one
// due while it still judged the old company is lost.
func TestAChangeAppliedLateIsJudgedFromItsActivation(t *testing.T) {
	t.Parallel()
	activated := tickAt(6, 0, 0)
	h := build(t, roleOrg(hourlyFrom("other", "0 0 1 1 *")), func(o *Options) {
		o.Activated = func() time.Time { return activated }
	})
	h.seed(tickAt(8, 59, 40))
	h.tick(tickAt(8, 59, 50))
	h.tick(tickAt(9, 0, 5))
	activated = tickAt(8, 59, 55)
	h.reload(roleOrg())
	h.tick(tickAt(9, 0, 15))
	if got := h.history(); got != "0900 fired" {
		t.Fatalf("the history holds %q, want the fire due since the activation", got)
	}
}

// A FIRE SOME OF ITS RUNNERS HANDLED IS MISSED BY THE OTHERS, each by name.
// Mutation: ask only whether anybody holds the minute, and the member whose fire
// was never sent is in no history.
func TestAFireSomeRunnersHandledIsMissedByTheOthers(t *testing.T) {
	t.Parallel()
	h := build(t, unitOrg(org.TargetEach))
	h.q.refuse[seatInbox("qa-dev")] = errors.New("refused")
	boxes := refuseMailboxes("qa-dev")
	h.opts.Mailboxes = boxes
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	boxes.admit()
	h.restart()
	h.tick(tickAt(17, 0, 0))
	h.restart()
	h.tick(tickAt(17, 0, 10))
	if got := h.history(); got != "0900 fired, 0900 missed by qa-dev" {
		t.Fatalf("the history holds %q", got)
	}
}

// WHO MISSED A FIRE WAITS FOR THE ONES THAT STILL MAY RUN IT. Mutation: record the
// minute while a runner's own fire of it waits, and it reads as missed by all
// beside the run.
func TestAMinuteAnotherFireOfWaitsIsNotRecordedYet(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
	h, history := onFleet(t, fleet, roleOrg(hourlyFrom("s", "0 * * * *")))
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	h.tick(tickAt(9, 45, 0)) // the schedule itself no longer catches it up
	fleet.silent = false
	h.tick(tickAt(9, 45, 10))
	h.ledger.inner = history
	if got := h.history(); got != "0900 fired" {
		t.Fatalf("the history holds %q, want the fire alone", got)
	}
}

// A NODE THE DUTY LEFT KEEPS ONLY WHAT IT ASKED FOR: the peer finds the rest from
// the mark. Mutation: keep every waiting fire, and once both mailboxes are
// confirmed two nodes ask for one.
func TestAFireNobodyClaimedGoesWithTheDuty(t *testing.T) {
	t.Parallel()
	holds, boxes := true, refuseMailboxes("qa")
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	h, _ := onFleet(t, fleet, roleOrg(), func(o *Options) {
		o.Mailboxes, o.Duty = boxes, func(context.Context) (bool, error) { return holds, nil }
	})
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(9, 0, 10))
	holds = false
	h.tick(tickAt(9, 0, 20))
	if got := h.waiting(); got != 0 {
		t.Fatalf("%d fires still wait on the node the duty left", got)
	}
	peer, _ := onFleet(t, fleet, roleOrg())
	if got := peer.tick(tickAt(9, 0, 30)); got != 1 {
		t.Fatalf("the next holder sent %d fires, want the one left to it", got)
	}
}

// THE MARK IS ONE NODE'S TO MOVE: refused, it reads where the other left it and
// judges from there. Mutation: keep judging from its own memory, and it goes on
// beside the node that took over.
func TestAMarkAnotherNodeMovedIsReadAgain(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(hourlyFrom("s", "0 * * * *")))
	h.seed(tickAt(8, 59, 55))
	h.tick(tickAt(8, 59, 58))
	h.settled(tickAt(9, 0, 3), h.s.judge(t.Context(), h.org, time.UTC, Entries(h.org)))
	h.tick(tickAt(9, 0, 8)) // finds 09:00 by its own memory, and its move is refused
	if got := h.marks.through(); !got.Equal(tickAt(9, 0, 3)) {
		t.Fatalf("the mark stands at %v, written over the other node's", got)
	}
	h.tick(tickAt(9, 0, 18))
	h.tick(tickAt(10, 0, 5))
	if got := h.marks.through(); !got.Equal(tickAt(10, 0, 5)) {
		t.Fatalf("the mark stands at %v, want this node to have moved it on", got)
	}
}

// A MARK THAT CANNOT BE READ JUDGES NOTHING, and the follow-ups go all the same.
// Mutation: read it as no mark, and every fire since is lost.
func TestAnUnreadableMarkJudgesNothing(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	book.put(followUpOf("qa", tickAt(9, 0, 0), ""))
	h := build(t, roleOrg(), withBook(book))
	h.downSince(tickAt(8, 59, 30))
	h.marks.unread = errors.New("the store did not answer")
	if got := h.tick(tickAt(9, 0, 10)); got != 1 || h.marks.moves != 0 {
		t.Fatalf("sent %d with the mark moved %d times, want the follow-up alone", got, h.marks.moves)
	}
	h.marks.unread = nil
	if got := h.tick(tickAt(9, 0, 20)); got != 1 {
		t.Fatalf("sent %d once the mark could be read, want the 09:00 fire", got)
	}
}

// A MARK THAT CANNOT BE WRITTEN IS WRITTEN BY THE NEXT TICK that can, though that
// one has nothing of its own to settle. Mutation: forget that a fire was settled
// where the write failed, and the mark stays a day behind.
func TestAMarkNotWrittenIsWrittenLater(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	h.seed(tickAt(8, 59, 55))
	h.marks.stuck = errors.New("the store did not answer")
	h.tick(tickAt(9, 0, 5))
	h.marks.stuck = nil
	h.tick(tickAt(9, 0, 15))
	if got := h.marks.through(); !got.Equal(tickAt(9, 0, 15)) {
		t.Fatalf("the mark stands at %v, want the first tick that could write it", got)
	}
}

// A QUIET TICK WRITES NOTHING, and a quiet day does once: the store forgets a mark
// that nothing moves. Mutation: move it on every tick, or only for a fire.
func TestAQuietDayMovesTheMarkOnce(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(hourlyFrom("yearly", "0 0 1 1 *")))
	h.seed(tickAt(9, 0, 0))
	for at := tickAt(9, 0, 10); !at.After(tickAt(9, 0, 0).Add(25 * time.Hour)); at = at.Add(30 * time.Second) { //fixedwait:stated instants the case names
		h.tick(at)
	}
	if h.marks.moves != 1 {
		t.Fatalf("a quiet day moved the mark %d times, want once", h.marks.moves)
	}
}

// WHAT CAN STILL RUN GOES BEFORE WHAT IS ONLY RECORDED. Mutation: take the fires
// as found, and the standup due now waits behind a week of misses.
func TestAFireDueNowGoesBeforeTheMisses(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg(hourlyFrom("a", "0 1-7 * * *"), hourlyFrom("b", "0 9 * * *")))
	h.downSince(tickAt(0, 30, 0))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.opts.Ledger = cutShort{h.ledger, cancel}
	h.restart()
	if got := h.s.Tick(ctx, tickAt(9, 0, 10)); got != 1 {
		t.Fatalf("a tick cut short at the first miss sent %d fires, want the one due now", got)
	}
}

// MORE SCHEDULES THAN A MARK NAMES are all judged by the holder that knows them,
// and the mark is still written. Mutation: list every one, and the store refuses
// the mark for good.
func TestAMarkNamesNoMoreThanItMay(t *testing.T) {
	t.Parallel()
	h := build(t, roleOrg())
	schedules := make([]judged, coord.FireMarkSchedules+3)
	h.s.standings = map[string]standing{}
	for i := range schedules {
		id := uuid.NewSHA1(uuid.Nil, []byte(fmt.Sprint(i)))
		schedules[i].id = string(id[:coord.FireMarkIDBytes])
	}
	got := h.s.listed(schedules, tickAt(9, 0, 0))
	if _, err := coord.EncodeFireMark(coord.FireMark{Through: tickAt(9, 0, 0), Schedules: got}); err != nil {
		t.Fatalf("the store refuses the mark: %v", err)
	}
	if len(got) != coord.FireMarkSchedules*coord.FireMarkIDBytes {
		t.Fatalf("the mark names %d bytes of schedules, want the most it may", len(got))
	}
}
