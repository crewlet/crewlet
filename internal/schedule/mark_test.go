package schedule

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/logging"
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

// WITH NO MARK THERE IS NO PAST but the time a duty takes to move, held to the
// activation: a new company, and a fleet whose last holder wrote no mark. What that
// one sent is refused. Mutation: judge the most recent fire of a node that finds no
// mark, and a new company opens with yesterday's standup recorded as missed; start
// at now, and the fire due while the duty moved is lost.
func TestWithNoMarkNothingBeforeTheStartIsJudged(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		activated, at time.Time
		sent          bool
		want          string
	}{
		"a first start":                              {at: tickAt(17, 0, 0)},
		"due while the duty moved":                   {at: tickAt(9, 0, 5), want: "0900 fired"},
		"due as long ago as a duty takes to move":    {at: tickAt(9, 0, 38), want: "0900 fired"},
		"due before that":                            {at: tickAt(9, 0, 45)},
		"sent by the last holder":                    {at: tickAt(9, 0, 25), sent: true, want: "0900 fired"},
		"a first apply seconds before":               {activated: tickAt(8, 59, 58), at: tickAt(9, 0, 13), want: "0900 fired"},
		"a first apply seconds after":                {activated: tickAt(9, 0, 2), at: tickAt(9, 0, 5)},
		"an activation of long ago":                  {activated: tickAt(6, 0, 0), at: tickAt(17, 0, 0)},
		"an activation of long ago, the duty moving": {activated: tickAt(6, 0, 0), at: tickAt(9, 0, 25), want: "0900 fired"},
	} {
		h := build(t, roleOrg(), func(o *Options) { o.Activated = func() time.Time { return c.activated } })
		if c.sent {
			run := Run{FireKey: Entries(h.org)[0].fireKey(FireLabel(tickAt(9, 0, 0), time.UTC), "qa"), ClaimID: uuid.New(),
				ScheduledAt: tickAt(9, 0, 0), FiredAt: h.opts.Fleet.Started(), Outcome: OutcomeFired}
			if won, err := h.ledger.inner.Claim(t.Context(), run); err != nil || !won {
				t.Fatalf("the last holder's claim: %v, %v", won, err)
			}
		}
		if got := h.tick(c.at); c.sent && got != 0 {
			t.Errorf("%s: sent %d fires again", name, got)
		}
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
		if got := h.marks.through(); !got.Equal(c.at) {
			t.Errorf("%s: the mark stands at %v, want the tick's %v", name, got, c.at)
		}
	}
}

// NOBODY MISSES A FIRE THAT WOULD WAKE NOBODY, found in time or late. Mutation:
// take a unit without members for one whose fire nobody claimed.
func TestAUnitWithNobodyToWakeMissesNothing(t *testing.T) {
	t.Parallel()
	o := unitOrg(org.TargetEach)
	o.Units[0].Roles = nil
	for _, at := range []time.Time{tickAt(9, 0, 10), tickAt(17, 0, 0)} {
		h := build(t, o)
		h.downSince(tickAt(8, 59, 30))
		h.tick(at)
		if got := h.history(); got != "" || h.waiting() != 0 || h.ledger.readCount() != 0 {
			t.Errorf("judged at %v: the history holds %q with %d waiting after %d minutes asked about, want none", at,
				got, h.waiting(), h.ledger.readCount())
		}
	}

	// THE LAST ONE LEFT while who missed it could not be read.
	h := build(t, unitOrg(org.TargetEach))
	h.downSince(tickAt(8, 59, 30))
	h.ledger.readErr = errors.New("the store did not answer")
	h.tick(tickAt(17, 0, 0))
	h.ledger.readErr = nil
	h.reload(o)
	h.tick(tickAt(17, 0, 10))
	if got := h.history(); got != "" || h.waiting() != 0 {
		t.Errorf("the last member left: the history holds %q with %d waiting, want neither", got, h.waiting())
	}
}

// A LONG OUTAGE IS HELD AS ONE STRETCH A SCHEDULE, however many fires it is, and
// what is due now goes out of the first tick. Mutation: work out every fire at
// once, and the first tick after a week holds each of them; or keep a stretch
// beside the one the mark opens again, and every reading of it adds another.
func TestALongOutageIsHeldAsOneStretchASchedule(t *testing.T) {
	t.Parallel()
	holds := true
	h := build(t, roleOrg(hourlyFrom("a", "*/5 * * * *"), hourlyFrom("b", "*/5 * * * *")), func(o *Options) {
		o.Duty = func(context.Context) (bool, error) { return holds, nil }
	})
	at := tickAt(9, 0, 5)
	h.downSince(at.Add(-6 * 24 * time.Hour))
	ctx, cancel := context.WithCancel(t.Context())
	reads := 0
	h.opts.Ledger = cutShort{h.ledger, func() {
		if reads++; reads == 5 {
			cancel()
		}
	}}
	h.restart()
	if got := h.s.Tick(ctx, at); got != 2 || len(h.s.waiting) != 0 || len(h.s.missed) != 2 {
		t.Fatalf("the first tick sent %d and holds %d fires and %d stretches, want both newest sent and a stretch each",
			got, len(h.s.waiting), len(h.s.missed))
	}
	oldest := earlier(h.s.missed[0].head.at, h.s.missed[1].head.at)
	if got := h.marks.through(); !got.Equal(oldest.Add(-time.Second)) {
		t.Fatalf("the mark stands at %v, want it just before the oldest miss, %v", got, oldest)
	}
	newest := later(h.s.missed[0].head.at, h.s.missed[1].head.at)
	if apart := newest.Sub(oldest); apart > 5*time.Minute { //fixedwait:stated due times of the schedules
		t.Fatalf("one schedule is recorded %v further than the other, so the mark waits for that one", apart)
	}
	at = at.Add(3 * time.Minute) // longer than a handover: the mark is read again
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	reads = 0
	h.s.Tick(ctx, at)
	if len(h.s.missed) != 2 {
		t.Fatalf("%d stretches are held once the mark was read again, want one a schedule", len(h.s.missed))
	}
	holds = false
	before := h.ledger.readCount()
	h.tick(at.Add(10 * time.Second))
	if got := h.ledger.readCount() - before; got != 0 || h.waiting() != 0 {
		t.Fatalf("a node without the duty asked about %d minutes and keeps %d stretches, all the holder's by the mark",
			got, h.waiting())
	}
	holds, h.opts.Ledger = true, h.ledger
	h.restart() // the next holder goes on from the mark
	// AS MANY TICKS AS THEY TAKE: how many misses one records is the machine's to say.
	for i := time.Duration(0); i == 0 || h.waiting() > 0; i++ {
		if i == 90 {
			t.Fatalf("%d stretches are left after %d ticks", h.waiting(), i)
		}
		h.tick(at.Add(20*time.Second + i*time.Second))
	}
	rows := map[string]int{}
	for _, row := range h.ledger.rows(t) {
		rows[row.ScheduleName+" "+string(row.Outcome)]++
	}
	for _, name := range []string{"a", "b"} {
		if missed, fired := rows[name+" skipped_catchup"], rows[name+" fired"]; missed != 6*24*12-1 || fired != 1 {
			t.Errorf("%s: %d fires recorded as missed and %d as sent, want %d of the six days' and the newest", name, missed,
				fired, 6*24*12-1)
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

func (c cutShort) MinuteClaims(ctx context.Context, minute FireMinute) ([]Run, error) {
	c.asked()
	return c.countingLedger.MinuteClaims(ctx, minute)
}

// A HOLDER WHOSE CLOCK IS BEHIND THE MARK judges nothing and says why, whether it
// takes the duty over like that or its clock steps back later: its schedules stand
// still, and only the log tells an administrator that the node's clock is the
// reason. Nothing settled is asked for again, and the mark stays. NOT PARALLEL: it
// reads the process's log. Mutation: judge on, and nobody hears of the clock.
func TestAClockBehindTheMarkJudgesNothingAndSaysSo(t *testing.T) {
	var logged bytes.Buffer
	logging.Configure(slog.LevelWarn, logging.FormatJSON, &logged)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	said := func() int {
		defer logged.Reset()
		return strings.Count(logged.String(), `"scheduler_clock_behind"`)
	}
	stands := func(name string, h *harness, reads int) {
		t.Helper()
		if got := h.marks.through(); !got.Equal(tickAt(9, 5, 0)) || h.ledger.count() != reads {
			t.Errorf("%s: the mark stands at %v and %d fires were asked for, want it where it stood and none",
				name, got, h.ledger.count()-reads)
		}
	}

	h := build(t, roleOrg())
	h.downSince(tickAt(9, 5, 0))
	h.tick(tickAt(9, 0, 10))
	if got := said(); got != 1 {
		t.Errorf("a holder that starts behind the mark said so %d times, want once", got)
	}
	stands("behind from the start", h, 0)
	h.tick(tickAt(9, 5, 10))
	if got := said(); got != 0 || h.history() != "" {
		t.Errorf("past the mark it said so %d times with %q in the history, want neither", got, h.history())
	}

	h = build(t, roleOrg(hourlyFrom("s", "5 9 * * *")))
	h.seed(tickAt(9, 4, 50))
	h.tick(tickAt(9, 5, 0))
	reads := h.ledger.count()
	h.tick(tickAt(9, 4, 45))
	if got := said(); got != 1 || reads != 1 {
		t.Errorf("a holder whose clock stepped back said so %d times after %d fires, want once after one", got, reads)
	}
	stands("stepped back", h, reads)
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

// AN APPLY LOSES NO FIRE THAT CAME DUE BEFORE IT: what the last tick judged is
// judged up to the apply, for whoever the schedule wakes now, and what the apply
// declares from there on. Nothing was down and the duty did not move. Mutation:
// judge what is declared now alone, and any hire drops its unit's standup.
func TestAnApplyLosesNoFireThatCameDueBeforeIt(t *testing.T) {
	t.Parallel()
	unit := func(cron string, members ...string) *org.Organization {
		o := unitOrg(org.TargetEach)
		o.Units[0].Schedules[0].Cron = cron
		for _, m := range members {
			o.Units[0].Roles = append(o.Units[0].Roles, &org.Role{Name: m, DeclaredHandle: m})
		}
		return o
	}
	text, off, zone := unit("0 9 * * *"), unit("0 9 * * *"), unit("0 9 * * *")
	text.Units[0].Schedules[0].Task = "another"
	off.Units[0].Schedules[0].Enabled = org.Off()
	zone.Units[0].Schedules[0].Timezone = "Asia/Kolkata"
	gone := unit("0 9 * * *")
	gone.Units[0].Schedules = nil
	left := unit("0 9 * * *")
	left.Units[0].Roles = left.Units[0].Roles[:1]
	type apply struct {
		at  time.Time
		now *org.Organization
	}
	after := tickAt(9, 0, 2)
	for name, c := range map[string]struct {
		applies []apply
		want    string
	}{
		"nothing changed":           {nil, "0900 fired, 0900 fired"},
		"its task alone":            {[]apply{{after, text}}, "0900 fired, 0900 fired"},
		"a member joined":           {[]apply{{after, unit("0 9 * * *", "qa-new")}}, "0900 fired, 0900 fired, 0900 fired"},
		"a member left":             {[]apply{{after, left}}, "0900 fired"},
		"its times, the old kept":   {[]apply{{after, unit("0 9,17 * * *")}}, "0900 fired, 0900 fired"},
		"its times, the old gone":   {[]apply{{after, unit("0 17 * * *")}}, "0900 fired, 0900 fired"},
		"its zone":                  {[]apply{{after, zone}}, "0900 fired, 0900 fired"},
		"removed":                   {[]apply{{after, gone}}, ""},
		"switched off":              {[]apply{{after, off}}, ""},
		"applied before it was due": {[]apply{{tickAt(8, 59, 58), unit("0 17 * * *")}}, ""},
		// SEVERAL APPLIES BETWEEN TWO TICKS COUNT AS ONE, made when the last was: a
		// time every company had is met once, one the last tick's had is, whatever
		// the companies between said of it, and one only they had is not.
		"two applies after it, a member each": {[]apply{{after, unit("0 9 * * *", "qa-new")},
			{tickAt(9, 0, 4), unit("0 9 * * *", "qa-new", "qa-next")}}, "0900 fired, 0900 fired, 0900 fired, 0900 fired"},
		"due between two applies that kept it": {[]apply{{tickAt(8, 59, 58), unit("0 9 * * *", "qa-new")},
			{after, unit("0 9,17 * * *", "qa-new")}}, "0900 fired, 0900 fired, 0900 fired"},
		"due between two applies, in the last tick's company alone": {[]apply{{tickAt(8, 59, 58), unit("0 10 * * *")},
			{after, unit("0 11 * * *")}}, "0900 fired, 0900 fired"},
	} {
		activated := tickAt(6, 0, 0)
		h := build(t, unit("0 9 * * *"), func(o *Options) { o.Activated = func() time.Time { return activated } })
		h.seed(tickAt(8, 59, 45))
		h.tick(tickAt(8, 59, 55))
		for _, a := range c.applies {
			activated = a.at
			h.reload(a.now)
		}
		h.tick(tickAt(9, 0, 5))
		h.tick(tickAt(9, 0, 15))
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
		if got := h.marks.through(); c.want != "" && !got.Equal(tickAt(9, 0, 5)) {
			t.Errorf("%s: the mark stands at %v, want the tick that settled the fires", name, got)
		}
	}

	activated := tickAt(6, 0, 0)
	between := build(t, unit("0 10 * * *"), func(o *Options) { o.Activated = func() time.Time { return activated } })
	between.seed(tickAt(8, 59, 45))
	between.tick(tickAt(8, 59, 55))
	activated = after
	between.reload(unit("0 9 * * *")) // read by no tick
	between.reload(unit("0 11 * * *"))
	between.tick(tickAt(9, 0, 5))
	if got := between.history(); got != "" {
		t.Errorf("the history holds %q, a fire of a company no tick read", got)
	}
}

// A NODE THAT READS THE MARK AGAIN STILL KNOWS WHAT IT JUDGED, so an apply that kept
// it from ticking loses nothing either; where a peer has judged the changed schedule
// since, its mark names the old one no longer, and it stays settled. Mutation: judge
// the old one from the mark whoever moved it.
func TestAnApplyThatHeldUpTheTicksLosesNoFire(t *testing.T) {
	t.Parallel()
	was, now := hourlyFrom("s", "0 * * * *"), hourlyFrom("s", "30 * * * *")
	for name, c := range map[string]struct {
		activated, till time.Time
		peer            *org.Organization
		through         time.Time
		want            string
	}{
		"nobody judged meanwhile": {activated: tickAt(10, 5, 0), till: tickAt(10, 6, 0), want: "0900 missed, 1000 fired"},
		"a peer did":              {activated: tickAt(8, 50, 0), till: tickAt(9, 25, 0), peer: roleOrg(now), through: tickAt(9, 0, 0)},
		"a peer judged one between": {activated: tickAt(10, 5, 0), till: tickAt(10, 6, 0),
			peer: roleOrg(hourlyFrom("s", "15 * * * *")), through: tickAt(8, 45, 0)},
	} {
		activated, admits := tickAt(6, 0, 0), true
		h := build(t, roleOrg(was), func(o *Options) {
			o.Jitter = 30 * time.Second
			o.Activated = func() time.Time { return activated }
			o.Admits = func() bool { return admits }
		})
		h.seed(tickAt(8, 40, 0))
		h.tick(tickAt(8, 40, 10))
		admits = false
		h.tick(tickAt(8, 59, 0))
		activated, admits = c.activated, true
		h.reload(roleOrg(now))
		if c.peer != nil {
			h.settled(c.through, h.s.judge(t.Context(), c.peer, time.UTC, Entries(c.peer)))
		}
		h.tick(c.till)
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
	}
}

// A MARK NOBODY CAN READ IS REPLACED, AND SAID TO BE: what it settled is known no
// more, so the schedules start now. NOT PARALLEL: it reads the process's log.
// Mutation: replace it in silence, and a morning's fires are gone with no word.
func TestAMarkNobodyCanReadIsReplacedAndSaidToBe(t *testing.T) {
	var logged bytes.Buffer
	logging.Configure(slog.LevelWarn, logging.FormatJSON, &logged)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	for name, c := range map[string]struct {
		stored bool
		want   int
	}{"none stored": {}, "one not readable": {stored: true, want: 1}} {
		logged.Reset()
		h := build(t, roleOrg(hourlyFrom("s", "0 * * * *")))
		if c.stored {
			h.marks.put(coord.FireMark{})
		}
		h.tick(tickAt(12, 10, 0))
		h.tick(tickAt(12, 10, 10))
		if got := strings.Count(logged.String(), `"scheduler_mark_unreadable"`); got != c.want || h.history() != "" {
			t.Errorf("%s: said %d times with %q in the history, want %d and nothing", name, got, h.history(), c.want)
		}
		if got := h.marks.through(); !got.Equal(tickAt(12, 10, 0)) {
			t.Errorf("%s: the mark stands at %v, want the tick's", name, got)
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

// AN EDIT READ LATE SENDS NO FIRE TWICE AND LOSES NONE: the new schedule is judged
// from its activation, and a minute the old one has fired since keeps its name, on
// another clock too. Mutation: name a fire as its clock reads, and 09:00 goes out as
// 14:30 too; or start an edit where the old one stopped, and the new cron's 09:00 is
// lost.
func TestAnEditReadLateSendsNoFireTwiceAndLosesNone(t *testing.T) {
	t.Parallel()
	often := hourlyFrom("s", "*/5 * * * *")
	moved := often
	moved.Timezone = "Asia/Kolkata"
	for name, c := range map[string]struct {
		was, now org.Schedule
		want     string
	}{
		"its clock":                     {often, moved, "0900 fired, 0905 fired"},
		"its cron, the clock as it was": {hourlyFrom("s", "30 * * * *"), often, "0900 fired, 0905 fired"},
	} {
		activated := tickAt(6, 0, 0)
		h := build(t, roleOrg(c.was), func(o *Options) { o.Activated = func() time.Time { return activated } })
		h.seed(tickAt(8, 59, 45))
		h.tick(tickAt(8, 59, 55))
		h.tick(tickAt(9, 0, 5))
		activated = tickAt(8, 59, 58)
		h.reload(roleOrg(c.now))
		h.tick(tickAt(9, 0, 15))
		h.tick(tickAt(9, 5, 5))
		if got := h.history(); got != c.want {
			t.Errorf("%s: the history holds %q, want %q", name, got, c.want)
		}
	}
}

// NOR DOES IT WHERE THE NODE THAT READ THE EDIT IS GONE, and only the mark says how
// far it came. A clock changed after 09:00 went out: the next node judges the new one
// from the edit and meets 09:00's claim. A cron changed while the old one's holder
// moved the mark on, not having read the edit: 09:01 is due on the new cron alone, and
// the mark is past it. So it is where a node read the edit and is gone with 09:01
// unclaimed. Mutation: name a fire as its clock reads, and 09:00 goes out twice;
// judge an edit from the mark, or name in the mark a schedule that owes a fire from
// before it, and 09:01 is in no history.
func TestAnEditWhoseReaderIsGoneSendsNoFireTwiceAndLosesNone(t *testing.T) {
	t.Parallel()
	often := hourlyFrom("s", "*/5 * * * *")
	moved := often
	moved.Timezone = "Asia/Kolkata"
	moves := hourlyFrom("other", "* * * * *") // whose fires move the mark
	for name, c := range map[string]struct {
		now         org.Schedule
		edited      time.Time
		first, last time.Time
		read        bool // whether the first node read the edit, and got no answer to its claim
		sent, want  string
	}{
		"its clock": {moved, tickAt(8, 59, 58), tickAt(8, 59, 50), tickAt(9, 0, 5), false, "0900 fired, 0900 fired", ""},
		"its cron": {hourlyFrom("s", "1 * * * *"), tickAt(9, 0, 55), tickAt(9, 0, 5), tickAt(9, 1, 5), false,
			"0900 fired, 0900 fired, 0901 fired", "0901 fired"},
		"its cron, its fire waiting": {hourlyFrom("s", "1 * * * *"), tickAt(9, 0, 55), tickAt(9, 0, 5), tickAt(9, 1, 5), true,
			"0900 fired, 0900 fired, 0901 fired", "0901 fired"},
	} {
		fleet := &silentFleet{Fleet: memory.NewFleet()}
		activated := tickAt(6, 0, 0)
		gone, sent := onFleet(t, fleet, roleOrg(often, moves), func(o *Options) { o.Activated = func() time.Time { return activated } })
		fleet.marks.put(coord.FireMark{Through: tickAt(8, 59, 45), Schedules: named(gone.s.judge(t.Context(), gone.org, time.UTC, Entries(gone.org)))})
		gone.tick(c.first)
		gone.tick(c.last)
		if gone.ledger.inner = sent; gone.history() != c.sent || !fleet.marks.through().Equal(c.last) {
			t.Fatalf("%s: the first node's history holds %q and the mark %v, want %q and its last tick",
				name, gone.history(), fleet.marks.through(), c.sent)
		}
		if c.read {
			activated, fleet.silent = c.edited, true
			gone.reload(roleOrg(c.now, moves))
			if gone.tick(c.last.Add(5 * time.Second)); gone.waiting() != 1 {
				t.Fatalf("%s: %d fires wait on the first node, want the edit's own", name, gone.waiting())
			}
			fleet.silent = false
		}
		next, history := onFleet(t, fleet, roleOrg(c.now, moves), func(o *Options) { o.Activated = func() time.Time { return c.edited } })
		next.tick(c.last.Add(15 * time.Second))
		if next.ledger.inner = history; next.history() != c.want {
			t.Errorf("%s: the next node's history holds %q, want %q", name, next.history(), c.want)
		}
	}
}

// A FIRE THAT WAITED ON A NODE THE DUTY LEFT AND CAME BACK TO, between two of its
// ticks, is neither sent nor recorded once more where the peer recorded it missed.
// A skip the peer left unfinished is finished. Mutation: claim it for its runner
// without asking the minute, or though the minute could not be read, and it is both.
func TestAFireAPeerRecordedMissedIsNotSentAsWell(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]time.Time{"in time to be sent": tickAt(9, 1, 0), "too late for it": tickAt(12, 0, 0)} {
		for held, open := range map[string]*coord.OpenFire{"finished": nil, "left open": {Outcome: string(OutcomeSkippedCatchup)}} {
			fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
			o := roleOrg()
			h, history := onFleet(t, fleet, o)
			h.downSince(tickAt(8, 59, 30))
			if h.tick(tickAt(9, 0, 10)); h.waiting() != 1 {
				t.Fatalf("%s, %s: %d fires wait, want the unanswered one", name, held, h.waiting())
			}
			fleet.silent, fleet.unread = false, true
			leftBy(t, fleet, o, "", open)
			if got := h.tick(tickAt(9, 0, 20)); got != 0 || h.waiting() != 1 {
				t.Errorf("%s, %s: sent %d fires and keeps %d, want it kept: nobody said who holds it", name, held, got, h.waiting())
			}
			fleet.unread = false
			if got := h.tick(back); got != 0 || h.waiting() != 0 {
				t.Errorf("%s, %s: sent %d fires and keeps %d, want none: it is missed", name, held, got, h.waiting())
			}
			h.ledger.inner = history
			want := "" // the peer's row is in its own history
			if open != nil {
				want = "0900 missed"
			}
			if got := h.history(); got != want {
				t.Errorf("%s, %s: the history holds %q, want %q", name, held, got, want)
			}
			if got := openOn(t, fleet, at0900(o)); got != "" {
				t.Errorf("%s, %s: %q is still open", name, held, got)
			}
		}
	}
}

// AND A MISS WHOSE CLAIM WAS NOT ANSWERED ASKS AGAIN WHO HOLDS THE MINUTE: a runner's
// own claim made since is its fire. Mutation: keep what the first look found, and a
// fire that ran is recorded as missed.
func TestAMissNotAnsweredIsAskedAgain(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet(), silent: true}
	o := roleOrg()
	h, history := onFleet(t, fleet, o)
	h.downSince(tickAt(8, 59, 30))
	h.tick(tickAt(12, 0, 0))
	fleet.silent = false
	leftBy(t, fleet, o, "qa", nil)
	h.tick(tickAt(12, 0, 10))
	h.ledger.inner = history
	if got := h.history(); got != "" {
		t.Fatalf("the history holds %q, want nothing of a fire its runner had", got)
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

// A HOLDER THAT KNOWS NO MARK LEAVES NOTHING TO REPEAT. In a rolling upgrade an
// older build holds the duty between two that move the mark: it claims what it
// sends and leaves the mark where it was. What it claimed is neither sent again nor
// missed, and what it passed over is missed. Mutation: take what lies past the mark
// for unhandled without asking who claimed it.
func TestAHolderThatKnowsNoMarkLeavesNothingToRepeat(t *testing.T) {
	t.Parallel()
	fleet := &silentFleet{Fleet: memory.NewFleet()}
	h, history := onFleet(t, fleet, roleOrg(hourlyFrom("s", "0 * * * *")))
	h.downSince(tickAt(8, 59, 30))
	e := Entries(h.org)[0]
	for _, hour := range []int{10, 11, 12} {
		at := tickAt(hour, 0, 0)
		key := e.fireKey(FireLabel(at, time.UTC), "qa")
		if won, err := fleet.Fleet.ClaimFire(t.Context(), FireMinuteKey(key.FireMinute),
			coord.FireClaim{Runner: key.TargetHandle, ID: uuid.New(), At: at}); err != nil || !won {
			t.Fatalf("the older build's claim of %s: %v, %v", key.FireLabel, won, err)
		}
	}
	if got := h.tick(tickAt(12, 0, 30)); got != 0 {
		t.Fatalf("sent %d fires the older build had sent, want none", got)
	}
	h.ledger.inner = history
	if got := h.history(); got != "0900 missed" {
		t.Fatalf("the history holds %q, want the one the older build passed over", got)
	}
	if got := fleet.marks.through(); !got.Equal(tickAt(12, 0, 30)) {
		t.Fatalf("the mark stands at %v, want this tick's", got)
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
	if got := h.marks.through(); !got.Equal(tickAt(9, 0, 18)) {
		t.Fatalf("the mark stands at %v, want this node to have moved it on from the other's", got)
	}
}

// A MARK THAT CANNOT BE READ JUDGES NOTHING, and the follow-ups go all the same.
// Nor can a store that is gone be written, which would tell the tick of the mark
// it did not read. Mutation: read it as no mark, and every fire since is lost.
func TestAnUnreadableMarkJudgesNothing(t *testing.T) {
	t.Parallel()
	book := &followUpBook{}
	book.put(followUpOf("qa", tickAt(9, 0, 0), ""))
	h := build(t, roleOrg(), withBook(book))
	h.downSince(tickAt(8, 59, 30))
	h.marks.unread = errors.New("the store did not answer")
	h.marks.stuck = h.marks.unread
	if got := h.tick(tickAt(9, 0, 10)); got != 1 || h.marks.moves != 0 {
		t.Fatalf("sent %d with the mark moved %d times, want the follow-up alone", got, h.marks.moves)
	}
	h.marks.unread, h.marks.stuck = nil, nil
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
