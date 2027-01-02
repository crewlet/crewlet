package statelog_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// unreadOf is a reading that had no answer from sources.
func unreadOf(r statelog.Reading, kept bool, sources ...statelog.Source) statelog.Reading {
	r.Unread = nil
	for _, s := range sources {
		r.Misses(s, kept)
	}
	return r
}

// A SOURCE THAT DIDN'T ANSWER SAYS NOTHING OF ITS ALARMS: each is unjudged, whatever the reading holds of it, unless it is
// judged on that source's last word. One that the source answers for in part is raised by the rest, and isn't over by it.
// Every source has an alarm that is judged by it.
//
// Mutations: judge a rule whatever its source answered; take a last word for none; silence one that lacks a part, or end it.
func TestASourceThatDidNotAnswerJudgesNoAlarm(t *testing.T) {
	t.Parallel()
	firing := statelog.Reading{SpendUnread: 3, WALBytes: statelog.WALAlarmBytes + 1, ExecutorResumesBlocked: 2, CodeChecksBacklog: 9,
		ExecutorEndingsStuck: 1, ApplyLag: time.Hour, ClockSkew: 3 * time.Hour, ClockSkewBound: time.Hour, HarnessMemoryUnread: 1,
		InboundDeadLetters: []statelog.FeedDeadLetter{{Age: time.Hour}}, FeedDeadLetters: []statelog.FeedDeadLetter{{Age: time.Hour}}}
	for kind, by := range map[statelog.Kind]struct {
		source statelog.Source
		partly bool
	}{
		statelog.KindSpendUnread:           {statelog.SourceSpend, false},
		statelog.KindCodeChecksBacklog:     {statelog.SourceCodeChecks, false},
		statelog.KindClockSkew:             {statelog.SourceFleetClock, false},
		statelog.KindHarnessMemoryHeldUp:   {statelog.SourceHarness, false},
		statelog.KindInboundDeadLettered:   {statelog.SourceDeadLetters, true},
		statelog.KindFeedDeadLettered:      {statelog.SourceDeadLetters, true},
		statelog.KindWALLarge:              {statelog.SourceStoreFile, true},
		statelog.KindApplyLag:              {statelog.SourceLogStreams, true},
		statelog.KindExecutorResumeBlocked: {statelog.SourceStatuses, true},
		statelog.KindExecutorEndingWaits:   {statelog.SourceStatuses, true},
	} {
		source := by.source
		for what, c := range map[string]struct {
			reading        statelog.Reading
			fires, unknown bool
		}{
			"answered":         {unreadOf(firing, false), true, false},
			"unread":           {unreadOf(firing, false, source), by.partly, true},
			"on its last word": {unreadOf(firing, true, source), true, false},
		} {
			fires := slices.ContainsFunc(statelog.Evaluate(c.reading), func(a statelog.Alarm) bool { return a.Kind == kind })
			unknown := slices.Contains(statelog.Unjudged(c.reading), statelog.AlarmRef{Kind: kind})
			if fires != c.fires || unknown != c.unknown {
				t.Errorf("%s, its source %s: fires %v, unjudged %v, want %v, %v", kind, what, fires, unknown, c.fires, c.unknown)
			}
		}
	}
	for _, s := range statelog.Sources() {
		if rep := statelog.UnreadOf(unreadOf(statelog.Reading{}, false, s)); len(rep) != 1 || rep[0].Source != s || !s.Valid() ||
			len(rep[0].Alarms) == 0 {
			t.Errorf("the report names %s as %+v, want it with the alarms judged by it", s, rep)
		}
	}
}

// AN ALARM THAT CAN'T BE JUDGED STAYS IN THE REPORT AS IT WAS LAST FOUND, its log's term with it, for the command's exit code
// is judged by that list; after a restart in the table's words. One that is judged and over goes, and one that never stood
// doesn't come.
//
// Mutations: hold every alarm that stands; list an unjudged one that doesn't; drop a log beside one that is listed.
func TestAnUnjudgedAlarmStaysInTheReport(t *testing.T) {
	t.Parallel()
	db := nodeFile(t)
	clock := func() time.Time { return reportAt }
	tracker := statelog.NewTracker(nil, clock)
	tracker.Remember(db)
	late := func(name string) statelog.DomainInputs {
		d := healthyDomain(name, false)
		d.BackupAge = statelog.Age(48 * time.Hour)
		d.Decision.BlockedBy, d.BlockedSince = statelog.TermBackupFloor, reportAt.Add(-2*replayWindow)
		d.OldestAge = 2 * replayWindow
		return d
	}
	report := func(r statelog.Reading, logs ...statelog.DomainInputs) statelog.Report {
		return statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, Reading: r, Domains: logs,
			ReplayWindow: replayWindow, BackupMaxAge: 24 * time.Hour})
	}
	held := func(tr *statelog.Tracker, rep statelog.Report) string {
		body, err := json.Marshal(tr.Hold(t.Context(), rep.Alarms, rep.Unjudged))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	first := report(statelog.Reading{SpendUnread: 3}, late("tracker"), late("pages"))
	tracker.Observe(t.Context(), first.Alarms, first.Unjudged...)
	stood, err := json.Marshal(first.Alarms)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stood), `"term":"backup_floor"`) || !strings.Contains(string(stood), "spend_unread") {
		t.Fatalf("premise: both logs wait for a backup and some spend is unread: %s", stood)
	}

	unread := report(unreadOf(statelog.Reading{}, false, statelog.SourceBackups, statelog.SourceSpend), late("tracker"), late("pages"))
	if slices.ContainsFunc(unread.Alarms, func(a statelog.Alarm) bool { return a.Kind == statelog.KindTrimBlocked }) {
		t.Errorf("with the backups unread a trim that waits for one is an alarm of its own: %+v", unread.Alarms)
	}
	if got := held(tracker, unread); got != string(stood) {
		t.Errorf("with the backups and the spend unread the report lists\n%s\nwant it as it stood\n%s", got, stood)
	}
	// A REPORT CAN COME BEFORE THE FIRST HEARTBEAT, and takes nothing from it: what stood is read back once.
	early := statelog.NewTracker(nil, clock)
	early.Remember(db)
	if got := held(early, unread); !strings.Contains(got, "spend_unread") || !strings.Contains(got, "backup_age") {
		t.Errorf("before the first heartbeat after a restart the report lists %s, want what stood before it", got)
	}
	again := statelog.NewTracker(nil, clock)
	again.Remember(db)
	again.Observe(t.Context(), unread.Alarms, unread.Unjudged...)
	if got := held(again, unread); !strings.Contains(got, "spend_unread") || !strings.Contains(got, `"domains":["tracker"]`) &&
		!strings.Contains(got, `"domains":["pages","tracker"]`) {
		t.Errorf("after a restart the report lists %s, want what stood before it", got)
	}
	over := report(unreadOf(statelog.Reading{}, false, statelog.SourceBackups), late("tracker"), late("pages"))
	if got := held(tracker, over); strings.Contains(got, "spend_unread") {
		t.Errorf("an alarm that was judged and is over is still listed: %s", got)
	}
	if got := held(statelog.NewTracker(nil, clock), unread); got != "[]" && got != "null" {
		t.Errorf("a node where none stood lists %s, want none", got)
	}
}

// EACH LOG'S FLOOR IS ITS OWN: with one unread, that log's `trim_blocked` stands and another's ends as its trim goes on; and
// a trim that this node saw stop is said whatever its floor says.
//
// Mutations: leave every log unjudged over one floor; judge a blocked trim by a floor nobody read.
func TestAnUnreadFloorLeavesItsOwnLogUnjudged(t *testing.T) {
	t.Parallel()
	tracker := statelog.NewTracker(nil, func() time.Time { return reportAt })
	log := func(name string, state statelog.TrimFloorState, blocked bool) statelog.DomainInputs {
		d := healthyDomain(name, false)
		d.FloorState, d.OldestAge, d.Decision.BlockedBy = state, 2*replayWindow, ""
		if blocked {
			d.Decision.BlockedBy, d.BlockedSince = statelog.TermApplied, reportAt.Add(-2*replayWindow)
		}
		return d
	}
	observed := func(logs ...statelog.DomainInputs) (names []string) {
		in := statelog.ReportInputs{NodeID: "node-1", At: reportAt, Domains: logs, ReplayWindow: replayWindow}
		if slices.ContainsFunc(logs, func(d statelog.DomainInputs) bool { return d.FloorState == statelog.TrimFloorUnreadable }) {
			in.Reading.Misses(statelog.SourceFloors, false) // as the engine says of one unread floor
		}
		rep := statelog.NewReport(in)
		rep.Alarms = tracker.Hold(t.Context(), rep.Alarms, rep.Unjudged)
		tracker.Observe(t.Context(), rep.Alarms, rep.Unjudged...)
		for _, a := range rep.Alarms {
			for _, d := range a.Domains {
				if a.Kind == statelog.KindTrimBlocked {
					names = append(names, d.Domains...)
				}
			}
		}
		slices.Sort(names)
		return names
	}
	if got := observed(log("tracker", statelog.TrimFloorPublished, true), log("pages", statelog.TrimFloorPublished, true)); !slices.Equal(got, []string{"pages", "tracker"}) {
		t.Fatalf("premise: both trims are blocked: %v", got)
	}
	if got := observed(log("tracker", statelog.TrimFloorUnreadable, false), log("pages", statelog.TrimFloorPublished, false)); !slices.Equal(got, []string{"tracker"}) {
		t.Errorf("with the tracker's floor unread and the pages' trim going on, %v stand blocked, want the tracker's alone", got)
	}
	if got := observed(log("tracker", statelog.TrimFloorPublished, false), log("pages", statelog.TrimFloorPublished, false)); len(got) > 0 {
		t.Errorf("once it is read and not blocked, %v still stand", got)
	}
	stuck := log("tracker", statelog.TrimFloorUnreadable, false)
	stuck.TrimStuck = statelog.TrimStuck{Idle: 2 * statelog.TrimStuckAfter}
	if got := observed(stuck); !slices.Equal(got, []string{"tracker"}) {
		t.Errorf("a trim that this node saw stop stands blocked on %v, want the tracker", got)
	}
}

// WHAT STAYS UNREAD IS AN ALARM ITSELF, or a store that is always slow would hide every other for good: after a minute
// in a row, counted from the first and by the heartbeat alone. One answer in between begins it anew, and a log's floor has an
// alarm of its own.
//
// Mutations: count from a report; keep the first instant over an answer; never raise it.
func TestWhatStaysUnreadIsAnAlarm(t *testing.T) {
	t.Parallel()
	var watch statelog.UnreadWatch
	at := func(now time.Time, sources ...statelog.Source) (string, statelog.Reading) {
		r := unreadOf(statelog.Reading{At: now}, false, sources...)
		watch.Date(&r)
		for _, a := range statelog.Evaluate(r) {
			if a.Kind == statelog.KindAlarmsUnjudged {
				return a.Detail, r
			}
		}
		return "", r
	}
	beat := func(now time.Time, sources ...statelog.Source) string {
		said, r := at(now, sources...)
		watch.Observe(now, statelog.UnreadOf(r))
		return said
	}
	past := reportAt.Add(statelog.FloorCacheStale + time.Second)
	if said, _ := at(reportAt, statelog.SourceBackups); said != "" {
		t.Errorf("a report alone says %q", said)
	}
	if said := beat(reportAt, statelog.SourceBackups, statelog.SourceFloors); said != "" {
		t.Errorf("at the first heartbeat without an answer it says %q", said)
	}
	if said, _ := at(past, statelog.SourceFloors); said != "" {
		t.Errorf("over the floors alone it says %q", said)
	}
	if said := beat(past, statelog.SourceBackups, statelog.SourceSpend); !strings.Contains(said, "backup points") || strings.Contains(said, "agent spend") {
		t.Errorf("after a minute it says %q, want the backup points and not what was only just missed", said)
	}
	if said, _ := at(reportAt.Add(statelog.TrimInterval), statelog.SourceHarness); said != "" {
		t.Errorf("over harness memory that no heartbeat missed it says %q", said)
	}
	// THE REFS ARE COUNTED EVERY QUARTER HOUR: one count that failed is no alarm, a second one is.
	beat(reportAt, statelog.SourceCodeRefs)
	if said, _ := at(reportAt.Add(statelog.TrimInterval), statelog.SourceCodeRefs); said != "" {
		t.Errorf("after one failed count of the refs it says %q", said)
	}
	if said, _ := at(reportAt.Add(2*statelog.TrimInterval), statelog.SourceCodeRefs); !strings.Contains(said, "code refs") {
		t.Errorf("after two failed counts of the refs it says %q", said)
	}
	beat(past, statelog.SourceBackups)
	beat(past.Add(time.Second))
	if said := beat(past.Add(2*time.Second), statelog.SourceBackups); said != "" {
		t.Errorf("after an answer it says %q, want it to begin anew", said)
	}
}

// WHOM THE LOGS HAVE EVICTED SENDS NOBODY TO THE BROKER: this node's own copies of the logs say it, and while one is out of
// service the alarm about that copy comes first.
//
// Mutation: gather the evictions under the nodes, or call them the coordination store's.
func TestUnreadEvictionsDoNotBlameTheBroker(t *testing.T) {
	t.Parallel()
	r := unreadOf(statelog.Reading{At: reportAt}, false, statelog.SourceEvictions)
	r.Unread[statelog.SourceEvictions] = statelog.Unread{Since: reportAt.Add(-2 * statelog.FloorCacheStale)}
	judged, stand := statelog.UnreadOf(r)[0].Alarms, statelog.Unjudged(r)
	for _, kind := range []statelog.Kind{statelog.KindNodeGone, statelog.KindNodeFailing} {
		if !slices.Contains(judged, kind) || !slices.Contains(stand, statelog.AlarmRef{Kind: kind}) {
			t.Errorf("%s is judged by them: %v, and stands as it stood: %v, want both", kind, judged, stand)
		}
	}
	alarms := statelog.Evaluate(r)
	at := slices.IndexFunc(alarms, func(a statelog.Alarm) bool { return a.Kind == statelog.KindAlarmsUnjudged })
	if at < 0 {
		t.Fatalf("evictions unread for two minutes raise %+v", alarms)
	}
	said := alarms[at]
	if !strings.Contains(said.Detail, "log evictions") || strings.Contains(said.Detail+said.Person, "broker") {
		t.Errorf("the alarm says %q and %q, want the log evictions named and nobody sent to the broker", said.Detail, said.Person)
	}
	var steps string
	for sentence := range strings.SplitSeq(said.Remedy, ". ") {
		if strings.HasPrefix(sentence, "Log evictions") {
			steps = sentence
		}
	}
	if !strings.Contains(steps, "own copies of the logs") || !strings.Contains(steps, "log_stopped") || strings.Contains(steps, "broker") {
		t.Errorf("its steps say of them %q, want the alarm about the copy first", steps)
	}
}

// WHAT DID ANSWER CAN'T END WHAT THE REST MAY HAVE KEPT UP: an alarm of any kind stands, one of the sources it is judged by goes
// silent and every other answers that there is nothing, and it goes on standing. Once that one answers the same, it ends.
//
// Mutations: judge a rule by the sources that answered alone, for one that is silent without them, one that is judged in part,
// and one about a log.
func TestNoAlarmEndsByTheSourcesThatAnswered(t *testing.T) {
	t.Parallel()
	// reported is what a node says that had no answer from silent, "" for none, and heard from every other that all is well.
	reported := func(silent statelog.Source) statelog.Report {
		r := servers(statelog.MCPServerCondition{Server: "one", Started: 1, SignIn: &statelog.MCPSignInCondition{Held: true}})
		r.At, r.ModelsAt, r.MCPServersAt, r.NodesAt, r.NodeRemovalsAt = reportAt, reportAt, reportAt, reportAt, reportAt
		log := healthyDomain("tracker", false)
		log.BackupAge = statelog.Age(time.Hour)
		if silent != "" {
			r.Misses(silent, false)
		}
		switch silent { // As the engine says of the one that it is about.
		case statelog.SourceGrants:
			// Down, or no sign-in could keep an alarm about it up ([TestUnreadSignInsSilenceOnlyTheServersThatUseOne]).
			r.MCPServers[0].Failed, r.MCPServers[0].DownSince = 1, reportAt.Add(-time.Hour)
			r.MCPServers[0].SignIn = &statelog.MCPSignInCondition{Unread: true}
		case statelog.SourceFloors:
			log.FloorState = statelog.TrimFloorUnreadable
		case statelog.SourceLogStreams:
			log.StreamReadable = false
		}
		return statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, Reading: r, ReplayWindow: replayWindow,
			BackupMaxAge: 24 * time.Hour, Domains: []statelog.DomainInputs{log}})
	}
	by := map[statelog.Kind]int{}
	for _, silent := range statelog.Sources() {
		unread := reported(silent)
		if len(unread.Unread) != 1 {
			t.Fatalf("with %s silent the report names %+v", silent, unread.Unread)
		}
		for _, kind := range unread.Unread[0].Alarms {
			by[kind]++
			stood := statelog.Alarm{Kind: kind, Detail: "as it was"}
			switch {
			case statelog.AboutOf(kind) != "":
				stood.Entries = []statelog.AlarmEntry{{Key: "one", Detail: "as it was"}}
			case slices.Contains(statelog.PerLogKinds(), kind):
				stood.Domains = []statelog.AlarmDomain{{Domains: []string{"tracker"}, Detail: "as it was"}}
			}
			tracker := statelog.NewTracker(nil, func() time.Time { return reportAt })
			tracker.Observe(t.Context(), []statelog.Alarm{stood})
			tracker.Observe(t.Context(), unread.Alarms, unread.Unjudged...)
			if _, stands := tracker.Firing()[kind]; !stands {
				t.Errorf("%s ended while %s was silent and the rest had nothing to say", kind, silent)
			}
			well := reported("")
			tracker.Observe(t.Context(), well.Alarms, well.Unjudged...)
			if _, stands := tracker.Firing()[kind]; stands {
				t.Errorf("%s stands though everything it is judged by answered that all is well", kind)
			}
		}
	}
	several := 0
	for _, sources := range by {
		if sources > 1 {
			several++
		}
	}
	if several < 10 {
		t.Errorf("only %d kinds are judged by more than one source: %v", several, by)
	}
}

// ONE LOG THAT NOBODY COULD READ SILENCES NO OTHER: a log near its ceiling is told beside it.
//
// Mutation: silence every alarm about a log's size over one that wasn't read.
func TestOneUnreadLogSilencesNoOther(t *testing.T) {
	t.Parallel()
	silent, full := healthyDomain("pages", false), healthyDomain("tracker", false)
	silent.StreamReadable = false
	full.Bytes = full.MaxBytes - 1
	in := statelog.ReportInputs{NodeID: "node-1", At: reportAt, ReplayWindow: replayWindow, Domains: []statelog.DomainInputs{silent, full}}
	in.Reading.Misses(statelog.SourceLogStreams, false)
	rep := statelog.NewReport(in)
	at := slices.IndexFunc(rep.Alarms, func(a statelog.Alarm) bool { return a.Kind == statelog.KindLogHeadroom })
	if at < 0 || len(rep.Alarms[at].Domains) != 1 || !slices.Equal(rep.Alarms[at].Domains[0].Domains, []string{"tracker"}) {
		t.Errorf("a full log beside one that wasn't read raises %+v, want its headroom told", rep.Alarms)
	}
}
