package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// trimLooks drives a [trimWatch] over a register a case scripts, on a clock of its own.
type trimLooks struct {
	t        *testing.T
	watch    trimWatch
	source   scriptedFloors
	subjects []floorSubject
	at       time.Time
}

func newTrimLooks(t *testing.T, domain statelog.Domain, rows ...coord.TrimFloor) *trimLooks {
	l := &trimLooks{t: t, source: scriptedFloors{rows: rows}, at: time.Date(2041, 1, 1, 0, 0, 0, 0, time.UTC),
		subjects: []floorSubject{{domain: domain, generation: 3, created: logMade}}}
	l.watch.now = func() time.Time { return l.at }
	return l
}

// after looks once more, d later, and answers how long the trim reads idle.
func (l *trimLooks) after(d time.Duration) time.Duration {
	l.t.Helper()
	l.at = l.at.Add(d)
	l.watch.observe(l.source.read(l.t.Context(), []string{l.subjects[0].domain.Name()}), l.subjects)
	return l.watch.stuck(l.subjects[0].domain.Name()).Idle
}

// trimRow is a row the trim published for the tracker's log, at the generation the
// looks are on.
func trimRow(at time.Time) coord.TrimFloor {
	return coord.TrimFloor{Domain: worklet.Domain{}.Name(), Generation: 3, TrimTo: 9, Floor: 9,
		RemovedFrom: logMade, At: at, By: "node-a"}
}

// A LOG'S TRIM IS AS IDLE AS THIS NODE HAS WATCHED ITS ROW STAY THE SAME, never as old
// as the row says it is: that instant is another node's clock, and hours back after a
// night with the whole fleet off. Any row a tick writes ends it, one that differs in the
// refused purge alone or repeats the last but for its instant.
//
// Mutations: age the row's own instant; compare what the row concluded alone.
func TestATrimIsIdleForAsLongAsItsRowWasSeenToStay(t *testing.T) {
	t.Parallel()
	written := time.Date(2030, 12, 31, 12, 0, 0, 0, time.UTC)
	l := newTrimLooks(t, worklet.Domain{}, trimRow(written))
	if got := l.after(0); got != 0 {
		t.Fatalf("a row twelve hours old at the first look reads idle for %s, want 0", got)
	}
	if got := l.after(80 * time.Minute); got != 80*time.Minute {
		t.Fatalf("the same row 80 minutes on reads idle for %s", got)
	}
	if s := l.watch.stuck("tracker"); !s.Last.Equal(written) || s.By != "node-a" {
		t.Errorf("the last run reads %s on %q, want the row's", s.Last, s.By)
	}
	again := trimRow(written.Add(statelog.TrimInterval))
	l.source.rows = []coord.TrimFloor{again}
	if got := l.after(time.Second); got != 0 {
		t.Errorf("a row a tick wrote again reads idle for %s, want 0", got)
	}
	l.after(time.Hour)
	again.UnpurgedSince = written
	l.source.rows = []coord.TrimFloor{again}
	if got := l.after(time.Second); got != 0 {
		t.Errorf("a row that differs in the refused purge alone reads idle for %s, want 0", got)
	}
}

// WITH NO ROW AT THIS NODE'S GENERATION THE COUNT IS FROM THE FIRST LOOK THAT FOUND
// NONE, whatever stands there of an earlier generation or a log deleted since. A row past
// this node's generation is judged by the nodes that followed it, and here by nobody.
//
// Mutations: read an earlier generation's row as a run; age a row past this node's.
func TestALogWithNoRowOfItsOwnIsIdleFromTheFirstLook(t *testing.T) {
	t.Parallel()
	before, deleted, past := trimRow(logMade), trimRow(logMade), trimRow(logMade)
	before.Generation, past.Generation = 2, 4
	deleted.RemovedFrom = logMade.Add(-time.Hour)
	for name, tc := range map[string]struct {
		rows []coord.TrimFloor
		want time.Duration
	}{
		"none":                     {want: 90 * time.Minute},
		"an earlier generation's":  {rows: []coord.TrimFloor{before}, want: 90 * time.Minute},
		"a deleted log's":          {rows: []coord.TrimFloor{deleted}, want: 90 * time.Minute},
		"past this node's own one": {rows: []coord.TrimFloor{past}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newTrimLooks(t, worklet.Domain{}, tc.rows...)
			l.after(0)
			if got := l.after(90 * time.Minute); got != tc.want {
				t.Errorf("reads idle for %s, want %s", got, tc.want)
			}
			if s := l.watch.stuck("tracker"); !s.Last.IsZero() || s.By != "" {
				t.Errorf("names a last run at %s on %q, of a log this one is not", s.Last, s.By)
			}
		})
	}
	// A LOG EACH NODE RE-ANCHORS FOR ITSELF is trimmed by a node at any generation.
	past.Domain = usage.Domain{}.Name()
	l := newTrimLooks(t, usage.Domain{}, past)
	l.after(0)
	if got := l.after(90 * time.Minute); got != 90*time.Minute {
		t.Errorf("the usage days' row at a later generation reads idle for %s, want 90m", got)
	}
}

// A ROW NOBODY COULD READ IS NOT AN OLD ONE. No age is told while it can't be read; a
// missed look changes nothing after it, and an outage `floor_unknown` was due for starts
// the count again, since the trim could not read the row either.
//
// Mutations: go on ageing while unread; forget the count at one missed look; keep it
// through an outage.
func TestAnUnreadRowIsNotAnOldOne(t *testing.T) {
	t.Parallel()
	l := newTrimLooks(t, worklet.Domain{}, trimRow(logMade))
	l.after(0)
	if got := l.after(2 * time.Hour); got != 2*time.Hour {
		t.Fatalf("the premise: the row reads idle for %s before it can't be read, want 2h", got)
	}
	l.source.err = errors.New("coordination unreachable")
	if got := l.after(time.Second); got != 0 {
		t.Fatalf("an unread row reads idle for %s, want nothing said", got)
	}
	l.source.err = nil
	if got := l.after(statelog.FloorCacheStale); got != 2*time.Hour+time.Second+statelog.FloorCacheStale {
		t.Errorf("after one missed look the row reads idle for %s, want the whole time", got)
	}
	l.source.err = errors.New("coordination unreachable")
	l.after(time.Second)
	l.after(statelog.FloorCacheStale)
	l.source.err = nil
	if got := l.after(time.Second); got != 0 {
		t.Errorf("after an outage the row reads idle for %s, want the count begun again", got)
	}
}

// ONE LOG'S COPY OUT OF SERVICE STOPS THE TRIM ON EVERY LOG, AND A RUNNING NODE SAYS SO:
// on every log, naming the copy that keeps it from running, or the node that holds the
// duty where that is the reason, and never by a step of its wall clock. The first run
// ends it.
//
// Mutations: leave the watch out of the beat, or its answer out of the report; keep a
// reason past the run that ended it; read the duty's clock.
func TestATrimThatStoppedRunningIsSaidOnARunningNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	at := time.Now()
	r.trims.now = func() time.Time { return at }
	r.tick(ctx)
	r.beat(ctx)
	if holder, err := r.holder(ctx); err != nil || holder != r.nodeID {
		t.Fatalf("the trim's duty reads held by %q (%v) after this node's run, want %s", holder, err, r.nodeID)
	}

	for _, step := range []time.Duration{-48 * time.Hour, 48 * time.Hour} {
		r.now = func() time.Time { return time.Now().UTC().Add(step) }
		r.beat(ctx)
		if a, up := alarmOf(r.Report(ctx), statelog.KindTrimBlocked); up {
			t.Errorf("the wall clock stepped by %s raised %q", step, a.Detail)
		}
	}
	r.now = nil

	pages := doclet.Domain{}.Name()
	serves := r.copies
	r.copies = func(context.Context, ...string) (string, bool) { return pages, true }
	at = at.Add(statelog.TrimStuckAfter)
	r.tick(ctx)
	if a, up := alarmOf(r.Report(ctx), statelog.KindTrimBlocked); up {
		t.Fatalf("five ticks without a run raised %q", a.Detail)
	}
	at = at.Add(time.Minute)
	r.beat(ctx)
	said := func(want string) {
		t.Helper()
		rep := r.Report(ctx)
		for _, d := range rep.Domains {
			if !alarmedOver(rep, statelog.KindTrimBlocked, d.Domain) {
				t.Errorf("trim_blocked does not stand on the %s log", d.Domain)
			}
		}
		if a, _ := alarmOf(rep, statelog.KindTrimBlocked); !strings.Contains(a.Detail, want) ||
			!strings.Contains(a.Detail, "on "+r.nodeID) {
			t.Errorf("the alarm reads %q, want %q and the node it last ran on", a.Detail, want)
		}
	}
	said("this node's copy of the " + pages + " log is out of service")

	claim := r.claim
	r.copies = serves
	r.claim = func(context.Context) (bool, error) { return false, nil }
	r.holder = func(context.Context) (string, error) { return "node-z", nil }
	r.tick(ctx)
	said("node node-z holds the trim's duty")
	r.holder, r.neverClaims = func(context.Context) (string, error) { return "", nil }, true
	r.tick(ctx)
	said("this node's roles leave out `workers`")
	r.claim = func(context.Context) (bool, error) { return false, errors.New("the store is away") }
	r.tick(ctx)
	said("could not claim the trim's duty: the store is away")

	r.claim = claim
	r.tick(ctx)
	r.beat(ctx)
	if a, up := alarmOf(r.Report(ctx), statelog.KindTrimBlocked); up {
		t.Errorf("after a run the alarm still reads %q", a.Detail)
	}
	if s := r.trims.stuck(pages); s.Why != "" {
		t.Errorf("after a run the trim is still said not to run: %q", s.Why)
	}
}

// A PURGE THE BROKER REFUSES AT EVERY TICK LEAVES A FRESH ROW THAT NAMES NO TERM, so the
// row says since when, carried from holder to holder. One refused purge and then one that
// lands leaves nothing, nor does a tick that permits nothing. A node of an older build
// writes the row without it: the count begins again, and nothing false is said.
//
// Mutations: count from the tick that notices; carry the instant past a purge that
// landed, or over a block; leave it out of the report.
func TestAPurgeRefusedAtEveryTickIsDatedOnTheRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := floorFleet(t)
	name := worklet.Domain{}.Name()
	start := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	permits := statelog.TrimDecision{To: 900, Terms: []statelog.Term{{Name: statelog.TermApplied, Seq: 900, Known: true}}}
	blocks := statelog.TrimDecision{BlockedBy: statelog.TermApplied, Terms: []statelog.Term{{Name: statelog.TermApplied}}}
	ticks := 0
	tick := func(decision statelog.TrimDecision, first uint64) time.Time {
		t.Helper()
		in := fleetInputs{at: start.Add(time.Duration(ticks) * statelog.TrimInterval), previous: map[string]coord.TrimFloor{}}
		if row, found, err := r.fleet.Floor(ctx, name); err != nil {
			t.Fatal(err)
		} else if found {
			in.previous[name] = row
		}
		ticks++
		if err := r.publish(ctx, worklet.Domain{}, 1, decision, statelog.LogEnds{First: first, Last: 2_000}, logMade, trimEdge{}, in); err != nil {
			t.Fatalf("publish: %v", err)
		}
		row, _, err := r.fleet.Floor(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return row.UnpurgedSince
	}
	if got := tick(permits, 1); !got.IsZero() {
		t.Fatalf("the first tick dates a refused purge at %s", got)
	}
	for range 3 {
		if got := tick(permits, 1); !got.Equal(start) {
			t.Fatalf("a purge refused again is dated %s, want the first tick that permitted it, %s", got, start)
		}
	}
	// AN OLDER BUILD'S TICK, which leaves the instant out.
	row, _, err := r.fleet.Floor(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	row.UnpurgedSince = time.Time{}
	if err := coordtest.SetFloor(ctx, r.fleet, row); err != nil {
		t.Fatal(err)
	}
	if got := tick(permits, 1); !got.Equal(row.At) {
		t.Errorf("after an older build's row the purge is dated %s, want from that row, %s", got, row.At)
	}
	if got := tick(permits, 900); !got.IsZero() {
		t.Errorf("a purge that landed is still dated %s", got)
	}
	tick(permits, 1)
	tick(permits, 1)
	if got := tick(blocks, 1); !got.IsZero() {
		t.Errorf("a tick that permits nothing dates a refused purge at %s", got)
	}
}

// AND THE REPORT READS IT OFF THE ROW, to the last tick rather than to now: nothing was
// tried since.
func TestTheReportSaysAPurgeRefusedAtEveryTick(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	name := worklet.Domain{}.Name()
	running := r.state.Domain(name)
	for _, tc := range []struct {
		refused time.Duration
		want    bool
	}{{statelog.TrimStuckAfter, false}, {statelog.TrimStuckAfter + time.Minute, true}} {
		last := time.Now().UTC().Add(-3 * time.Hour)
		if err := coordtest.SetFloor(ctx, r.fleet, coord.TrimFloor{Domain: name, Generation: running.runner.Committed().Generation,
			TrimTo: 9, Floor: 9, RemovedFrom: running.runner.StreamCreatedAt(), UnpurgedSince: last.Add(-tc.refused),
			At: last, By: "node-a"}); err != nil {
			t.Fatal(err)
		}
		rep := r.Report(ctx)
		if got := alarmedOver(rep, statelog.KindTrimBlocked, name); got != tc.want {
			t.Errorf("a purge refused for %s up to the last tick raises %v, want %v", tc.refused, got, tc.want)
		}
		if a, _ := alarmOf(rep, statelog.KindTrimBlocked); tc.want && !strings.Contains(a.Detail, "node node-a was refused") {
			t.Errorf("the alarm reads %q, want the node whose purge is refused named as the one to look at", a.Detail)
		}
	}
}
