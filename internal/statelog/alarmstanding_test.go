package statelog_test

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EACH MODEL'S AND EACH TOOL SERVER'S ALARM RUNS ON ITS OWN: one goes on standing, or has
// only just cleared, whatever another of its kind does, and an alarm about the server it
// stands on is none of theirs. A run is kept across a restart with its first raise, told to
// the second, and says nothing until the restarted node has looked. The longest-standing
// comes first.
//
// Mutations, each red: settle every entry with the first; go on with a run past the window,
// or with one that never settled; drop one the evaluation could not judge; name an alarm
// with no entry; answer for the last evaluation before the first of this process; date a
// run that has cleared from its clear; tell an instant to the nanosecond; order by name.
func TestEachEntrysAlarmRunsOnItsOwn(t *testing.T) {
	t.Parallel()
	const down, short, low = statelog.KindMCPServerFailing, statelog.KindLLMLimitWaiting, statelog.KindVolumeLow
	const settle, window = statelog.SettledAfter, statelog.RelapseWindow
	second := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	t0 := second.Add(900 * time.Millisecond)
	up := func(kind statelog.Kind, names ...string) statelog.Alarm {
		a := statelog.Alarm{Kind: kind, Detail: "up"}
		for _, n := range names {
			a.Entries = append(a.Entries, statelog.AlarmEntry{Key: n, Detail: n + " is"})
		}
		return a
	}
	// Each is since its own run's first raise, whatever another of its kind began at.
	first := map[string]time.Duration{"linear": 0, "github": 5 * time.Minute, "claude": 5 * time.Minute}
	run := func(kind statelog.Kind, name string, stands, settled bool) coord.AlarmRun {
		return coord.AlarmRun{Kind: string(kind), Entry: name, Since: second.Add(first[name]), Stands: stands, Settled: settled}
	}
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	clock := t0
	start := func() *statelog.Tracker {
		tracker := statelog.NewTracker(nil, func() time.Time { return clock })
		tracker.Remember(db)
		return tracker
	}
	tracker := start()
	for _, s := range []struct {
		at       time.Duration
		restart  bool
		alarms   []statelog.Alarm
		unjudged []statelog.AlarmRef
		want     []coord.AlarmRun
	}{
		{at: 0, alarms: []statelog.Alarm{up(down, "linear"), up(low)}, want: []coord.AlarmRun{run(down, "linear", true, false)}},
		{at: 5 * time.Minute, alarms: []statelog.Alarm{up(down, "linear", "github"), up(short, "claude")},
			want: []coord.AlarmRun{run(down, "linear", true, false), run(short, "claude", true, false),
				run(down, "github", true, false)}},
		{at: settle, alarms: []statelog.Alarm{up(down, "linear", "github"), up(short, "claude")},
			want: []coord.AlarmRun{run(down, "linear", true, true), run(short, "claude", true, false),
				run(down, "github", true, false)}},
		// claude's is over before it settled, and linear's only just.
		{at: settle + time.Minute, alarms: []statelog.Alarm{up(down, "github")},
			want: []coord.AlarmRun{run(down, "github", true, false), run(down, "linear", false, true)}},
		{at: settle + 6*time.Minute, restart: true, alarms: []statelog.Alarm{up(down, "github")},
			want: []coord.AlarmRun{run(down, "github", true, true), run(down, "linear", false, true)}},
		{at: settle + 7*time.Minute, unjudged: []statelog.AlarmRef{{Kind: down, Entry: "github"}},
			want: []coord.AlarmRun{run(down, "github", true, true), run(down, "linear", false, true)}},
		{at: settle + time.Minute + window, alarms: []statelog.Alarm{up(down, "github")},
			want: []coord.AlarmRun{run(down, "github", true, true)}},
	} {
		clock = t0.Add(s.at)
		if s.restart {
			tracker = start()
		}
		if s.at == 0 || s.restart {
			if got := tracker.Runs(); got != nil {
				t.Errorf("%s in, before it has looked, the node says %+v", s.at, got)
			}
		}
		tracker.Observe(t.Context(), s.alarms, s.unjudged...)
		if got := tracker.Runs(); got == nil || !slices.Equal(got.Runs, s.want) || got.More != 0 {
			t.Errorf("%s in: %+v, want %+v", s.at, got, s.want)
		}
	}
}

// A NODE'S HEARTBEAT SAYS WHAT STANDS ON THE NODE, and nothing of the company's models and
// tool servers: every data node judges each of those alike, so one a node said of itself
// would be read as that node's fault, once for each of them. Its own health card still
// counts them, and a heartbeat's instant is told to the second as a run's is.
//
// Mutations, each red: say a model's alarm on the heartbeat, or one that has just cleared;
// leave the kinds out of the health card; tell an instant to the nanosecond.
func TestAHeartbeatSaysWhatStandsOnTheNodeAlone(t *testing.T) {
	t.Parallel()
	const down, short, low = statelog.KindMCPServerFailing, statelog.KindLLMLimitWaiting, statelog.KindVolumeLow
	second := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	clock := second.Add(900 * time.Millisecond)
	tracker := statelog.NewTracker(nil, func() time.Time { return clock })
	about := func(kind statelog.Kind, name string) statelog.Alarm {
		return statelog.Alarm{Kind: kind, Detail: "up", Entries: []statelog.AlarmEntry{{Key: name, Detail: "up"}}}
	}
	tracker.Observe(t.Context(), []statelog.Alarm{about(down, "linear"), {Kind: low, Detail: "low"}, about(short, "claude")})
	if marks, lapsed, _ := tracker.Marks(); !slices.Equal(marks, []coord.AlarmMark{{Kind: string(low), Since: second}}) ||
		len(lapsed) != 0 {
		t.Errorf("with a disk, a model and a tool server amiss the heartbeat says %v and %v, want the disk since %v alone",
			marks, lapsed, second)
	}
	if standing, _ := tracker.Standing(); len(standing) != 3 {
		t.Errorf("the node's own health card counts %v, want all three", standing)
	}
	clock = clock.Add(statelog.SettledAfter)
	tracker.Observe(t.Context(), nil)
	if marks, lapsed, _ := tracker.Marks(); len(marks) != 0 ||
		!slices.Equal(lapsed, []coord.AlarmLapse{{Kind: string(low), Settled: true}}) {
		t.Errorf("once all three have cleared the heartbeat says %v and %v, want the disk alone just cleared", marks, lapsed)
	}
}

// AN ALARM IS KNOWN ONLY WHERE ITS OWN WORDS LEAVE NOTHING TO FIND OUT: a person's one step
// ends it, or nothing need be done. Every other alarm is one whose cause somebody has to
// look for, a new one included until its row says otherwise.
//
// Mutation: mark a tool server that is down, whose cause its row can not say.
func TestAnAlarmIsKnownOnlyWhereNothingIsToBeFoundOut(t *testing.T) {
	t.Parallel()
	want := []statelog.Kind{statelog.KindFleetSettingNotSet, statelog.KindLLMCredentialExpiresSoon,
		statelog.KindLLMCredentialExpiring, statelog.KindLLMLimit, statelog.KindMCPApprovalWaiting, statelog.KindMCPOAuthExpiring,
		statelog.KindMCPOAuthNeedsSignIn, statelog.KindMCPToolsChanged, statelog.KindMCPToolsRefused}
	var got []statelog.Kind
	for _, kind := range statelog.Kinds() {
		if statelog.Known(kind) {
			got = append(got, kind)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the table says all there is to know of %v, want %v", got, want)
	}
}

// nodeFile is a node's own database, as [statelog.Tracker.Remember] keeps its alarms in.
func nodeFile(t *testing.T) *store.DB {
	return storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
}

// A RESTART DOES NOT RE-RAISE A STANDING ALARM. A tracker that remembers keeps,
// in the node's own file, every instance whose raise was taken: the first
// evaluation after a restart hands on nothing for an instance still up, one
// clear with the original instant for one that cleared while the node was down,
// and a fire for one that is new, or whose raise the broker never took.
//
// Mutation: drop the recall, or keep untold raises, and a case is red.
func TestARestartDoesNotReRaiseAStandingAlarm(t *testing.T) {
	t.Parallel()
	backup := statelog.Alarm{Kind: statelog.KindBackupAge, Detail: "no backup for 3d"}
	trim := func(logs ...string) statelog.Alarm {
		a := statelog.Alarm{Kind: statelog.KindTrimBlocked, Detail: "a trim is held"}
		for _, l := range logs {
			a.Domains = append(a.Domains, statelog.AlarmDomain{Domains: []string{l}, Detail: "held on " + l})
		}
		return a
	}
	t0 := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)

	// boot is one process of the node: a tracker over the node's file, whose
	// transitions the broker takes once each evaluation returns, unless lost.
	type boot struct {
		tracker *statelog.Tracker
		said    []statelog.AlarmTransition
		lost    bool
	}
	start := func(t *testing.T, db *store.DB, at time.Time, lost bool) *boot {
		b := &boot{tracker: statelog.NewTracker(nil, func() time.Time { return at }), lost: lost}
		b.tracker.Remember(db)
		b.tracker.OnTransition("node-a", func(tr statelog.AlarmTransition) { b.said = append(b.said, tr) })
		return b
	}
	observe := func(t *testing.T, b *boot, alarms []statelog.Alarm, unjudged ...statelog.AlarmRef) {
		before := len(b.said)
		b.tracker.Observe(t.Context(), alarms, unjudged...)
		if !b.lost {
			for _, tr := range b.said[before:] {
				b.tracker.Told(t.Context(), tr.ID)
			}
		}
	}
	names := func(trs []statelog.AlarmTransition) []string {
		var out []string
		for _, tr := range trs {
			name := string(tr.Change) + " " + string(tr.Kind)
			if tr.Domain != "" {
				name += "/" + tr.Domain
			}
			out = append(out, name)
		}
		return out
	}

	t.Run("a standing alarm through twenty restarts", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		first := start(t, db, t0, false)
		observe(t, first, []statelog.Alarm{backup})
		if got := names(first.said); !slices.Equal(got, []string{"fired backup_age"}) {
			t.Fatalf("first boot handed on %v, want one fire", got)
		}
		for i := 1; i <= 20; i++ {
			again := start(t, db, t0.Add(time.Duration(i)*time.Hour), false)
			observe(t, again, []statelog.Alarm{backup})
			if len(again.said) != 0 {
				t.Fatalf("restart %d handed on %v, want nothing: the alarm stood through it", i, names(again.said))
			}
		}
		last := start(t, db, t0.Add(21*time.Hour), false)
		observe(t, last, nil)
		if len(last.said) != 1 || last.said[0].Change != statelog.TransitionCleared ||
			!last.said[0].Since.Equal(t0) {
			t.Fatalf("the clear after the restarts = %+v, want one clear raised at %v", last.said, t0)
		}
	})

	t.Run("cleared while the node was down", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, false), []statelog.Alarm{backup})
		again := start(t, db, t0.Add(time.Hour), false)
		observe(t, again, nil)
		if len(again.said) != 1 || again.said[0].Change != statelog.TransitionCleared ||
			!again.said[0].Since.Equal(t0) {
			t.Fatalf("handed on %v, want one clear with its original instant", names(again.said))
		}
	})

	t.Run("new while the node was down", func(t *testing.T) {
		t.Parallel()
		again := start(t, nodeFile(t), t0, false)
		observe(t, again, []statelog.Alarm{backup})
		if got := names(again.said); !slices.Equal(got, []string{"fired backup_age"}) {
			t.Fatalf("handed on %v, want one fire", got)
		}
	})

	t.Run("a second log joins while the node was down", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, false), []statelog.Alarm{trim("tracker")})
		again := start(t, db, t0.Add(time.Hour), false)
		observe(t, again, []statelog.Alarm{trim("tracker", "pages")})
		if got := names(again.said); !slices.Equal(got, []string{"fired trim_blocked/pages"}) {
			t.Fatalf("handed on %v, want a fire for the new log alone", got)
		}
	})

	// A SOURCE UNREAD AT A STOP OR A BOOT IS NOT A CLEAR: a tool change on a
	// server stands through the stop that withdraws its listing and the boot
	// that has not read the listings yet, with its first instant (the one the
	// administrator notice is timed from). A server the evaluation did judge
	// still clears.
	t.Run("an unjudged instance through a restart", func(t *testing.T) {
		t.Parallel()
		changed := func(servers ...string) statelog.Alarm {
			a := statelog.Alarm{Kind: statelog.KindMCPToolsChanged, Detail: "a tool changed"}
			for _, s := range servers {
				a.Entries = append(a.Entries, statelog.AlarmEntry{Key: s, Detail: "a tool changed on " + s})
			}
			return a
		}
		db := nodeFile(t)
		first := start(t, db, t0, false)
		observe(t, first, []statelog.Alarm{changed("desk", "docs")})
		first.said = nil
		observe(t, first, nil, statelog.AlarmRef{Kind: statelog.KindMCPToolsChanged, Entry: "desk"})
		if got := names(first.said); !slices.Equal(got, []string{"cleared mcp_tools_changed"}) {
			t.Fatalf("the stop handed on %v, want the judged server's clear alone", got)
		}
		again := start(t, db, t0.Add(time.Hour), false)
		observe(t, again, nil, statelog.AlarmRef{Kind: statelog.KindMCPToolsChanged})
		if len(again.said) != 0 {
			t.Fatalf("the boot handed on %v before reading the listings, want nothing", names(again.said))
		}
		if got := again.tracker.Runs(); got == nil || len(got.Runs) != 1 || got.Runs[0].Entry != "desk" ||
			!got.Runs[0].Stands || !got.Runs[0].Since.Equal(t0) {
			t.Fatalf("it says %+v, want desk's change standing since %v", got, t0)
		}
		observe(t, again, []statelog.Alarm{changed("desk")})
		if len(again.said) != 0 {
			t.Fatalf("reading the listings handed on %v, want nothing: the change stood", names(again.said))
		}
		observe(t, again, nil)
		if len(again.said) != 1 || again.said[0].Change != statelog.TransitionCleared ||
			!again.said[0].Since.Equal(t0) {
			t.Fatalf("the review handed on %v, want one clear raised at %v", names(again.said), t0)
		}
	})

	// A FLAPPING RUN OUTLIVES A RESTART: an alarm that cleared before a
	// restart and comes back inside the relapse window after it keeps its
	// first raise, and keeps it through the next restart while it stands.
	t.Run("a flapping run through restarts", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, false), []statelog.Alarm{backup})
		observe(t, start(t, db, t0.Add(5*time.Minute), false), nil)
		back := start(t, db, t0.Add(10*time.Minute), false)
		observe(t, back, []statelog.Alarm{backup})
		if got := names(back.said); !slices.Equal(got, []string{"fired backup_age"}) {
			t.Fatalf("the raise inside the window handed on %v, want one fire", got)
		}
		for _, b := range []*boot{back, start(t, db, t0.Add(20*time.Minute), false)} {
			if b != back {
				observe(t, b, []statelog.Alarm{backup})
			}
			marks, _, _ := b.tracker.Marks()
			if len(marks) != 1 || !marks[0].Since.Equal(t0) {
				t.Fatalf("the marks are %+v, want the run's first raise %v", marks, t0)
			}
		}
	})

	// AN ALARM THAT HAD SETTLED IS STILL SAID to have just cleared by the process
	// that never saw it stand, so a restart is not the end of its run.
	t.Run("a settled alarm that cleared before a restart", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, false), []statelog.Alarm{backup, trim("pages")})
		cleared := t0.Add(statelog.SettledAfter)
		observe(t, start(t, db, cleared, false), nil)
		for at, want := range map[time.Duration][]coord.AlarmLapse{
			time.Minute:                          {{Kind: "backup_age", Settled: true}, {Kind: "trim_blocked", Settled: true}},
			statelog.RelapseWindow - time.Second: {{Kind: "backup_age", Settled: true}, {Kind: "trim_blocked", Settled: true}},
			statelog.RelapseWindow:               {{Kind: "backup_age"}, {Kind: "trim_blocked"}},
			statelog.ExplainsFor - time.Second:   {{Kind: "backup_age"}, {Kind: "trim_blocked"}},
			statelog.ExplainsFor:                 nil,
		} {
			b := start(t, db, cleared.Add(at), false)
			observe(t, b, nil)
			if marks, lapsed, known := b.tracker.Marks(); !known || len(marks) > 0 || !slices.Equal(lapsed, want) {
				t.Errorf("%s after the clear a new process says (%v, %v, %v), want none standing and %v just cleared",
					at, marks, lapsed, known, want)
			}
		}
	})

	t.Run("a raise past the relapse window after a restart", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, false), []statelog.Alarm{backup})
		cleared := t0.Add(5 * time.Minute)
		observe(t, start(t, db, cleared, false), nil)
		late := cleared.Add(statelog.RelapseWindow)
		again := start(t, db, late, false)
		observe(t, again, []statelog.Alarm{backup})
		marks, _, _ := again.tracker.Marks()
		if len(marks) != 1 || !marks[0].Since.Equal(late) {
			t.Fatalf("the marks are %+v, want a new run from %v", marks, late)
		}
	})

	t.Run("a raise the broker never took", func(t *testing.T) {
		t.Parallel()
		db := nodeFile(t)
		observe(t, start(t, db, t0, true), []statelog.Alarm{backup})
		again := start(t, db, t0.Add(time.Hour), false)
		observe(t, again, []statelog.Alarm{backup})
		if got := names(again.said); !slices.Equal(got, []string{"fired backup_age"}) {
			t.Fatalf("handed on %v, want the lost raise raised again", got)
		}
	})
}

// WHAT NOBODY COULD MEASURE IS NOT OVER: the alarm about how far a node is behind, and the one about
// the checks that wait, stand as they did while the log they are read from has no leader, and no such
// reading raises them either.
//
// Mutation: judge either by the nothing that was read.
func TestAnAlarmStandsWhileItsFiguresCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind         statelog.Kind
		unread, over statelog.Reading
	}{
		{statelog.KindApplyLag, statelog.Reading{Unread: map[statelog.Source]statelog.Unread{statelog.SourceLogStreams: {}}}, statelog.Reading{ApplyLag: time.Hour}},
		{statelog.KindCodeChecksBacklog, statelog.Reading{Unread: map[statelog.Source]statelog.Unread{statelog.SourceCodeChecks: {}}}, statelog.Reading{CodeChecksBacklog: 1}},
	} {
		tracker := statelog.NewTracker(nil, func() time.Time { return reportAt })
		stands := false
		tracker.OnTransition("node-1", func(tr statelog.AlarmTransition) {
			if tr.Kind == tc.kind {
				stands = tr.Change == statelog.TransitionFired
			}
		})
		for _, s := range []struct {
			when    string
			reading statelog.Reading
			want    bool
		}{
			{"could not be read", tc.unread, false},
			{"are past the bound", tc.over, true},
			{"could not be read any more", tc.unread, true},
			{"are none", statelog.Reading{}, false},
		} {
			rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, Reading: s.reading})
			tracker.Observe(t.Context(), rep.Alarms, rep.Unjudged...)
			if stands != s.want {
				t.Errorf("once its figures %s, %s stands: %v, want %v", s.when, tc.kind, stands, s.want)
			}
		}
	}
}

// WHAT STOOD ON A LOG STANDS WHILE NOBODY CAN READ ITS STREAM, as with no leader: it is as full as it
// was, and its trim no further. A log that is read beside it is judged as ever, and so is this one
// once it is read again.
//
// Mutations, each red: judge a log nobody read by what is left of its row; keep it for every log.
func TestWhatStoodOnALogStandsWhileItCannotBeRead(t *testing.T) {
	t.Parallel()
	full := func(name string) statelog.DomainInputs {
		d := healthyDomain(name, false)
		d.Bytes, d.BytesPerDay = d.MaxBytes, statelog.PerDay(d.MaxBytes)
		d.LinearizableReads, d.LinearizableReadsExpected = 1000, 1
		d.Decision.BlockedBy, d.BlockedSince = statelog.TermApplied, reportAt.Add(-2*replayWindow)
		return d
	}
	unread := full("tracker")
	unread.StreamReadable, unread.FirstSeq, unread.LastSeq, unread.Bytes, unread.MaxBytes = false, 0, 0, 0, 0
	unread.LinearizableReads, unread.LinearizableReadsExpected = 0, 0
	kinds := []statelog.Kind{statelog.KindCensusDrift, statelog.KindLogCeilingShort, statelog.KindLogHeadroom, statelog.KindTrimBlocked}
	tracker := statelog.NewTracker(nil, func() time.Time { return reportAt })
	stands := map[string][]statelog.Kind{}
	tracker.OnTransition("node-1", func(tr statelog.AlarmTransition) {
		if !slices.Contains(kinds, tr.Kind) {
			return
		}
		if tr.Change == statelog.TransitionFired {
			stands[tr.Domain] = append(stands[tr.Domain], tr.Kind)
			slices.Sort(stands[tr.Domain])
		} else if stands[tr.Domain] = slices.DeleteFunc(stands[tr.Domain], func(k statelog.Kind) bool { return k == tr.Kind }); len(stands[tr.Domain]) == 0 {
			delete(stands, tr.Domain)
		}
	})
	for _, s := range []struct {
		when string
		logs []statelog.DomainInputs
		want map[string][]statelog.Kind
	}{
		{"both are full", []statelog.DomainInputs{full("tracker"), full("pages")},
			map[string][]statelog.Kind{"tracker": kinds, "pages": kinds}},
		{"one can't be read, and the other has room", []statelog.DomainInputs{unread, healthyDomain("pages", false)},
			map[string][]statelog.Kind{"tracker": kinds}},
		{"both have room", []statelog.DomainInputs{healthyDomain("tracker", false), healthyDomain("pages", false)},
			map[string][]statelog.Kind{}},
	} {
		rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, RegisterReadable: true,
			ReplayWindow: replayWindow, Domains: s.logs})
		tracker.Observe(t.Context(), rep.Alarms, rep.Unjudged...)
		if !maps.EqualFunc(stands, s.want, slices.Equal) {
			t.Errorf("where %s, what stands is %v, want %v", s.when, stands, s.want)
		}
	}
}
