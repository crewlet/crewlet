package advisor_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// episode is one alarm episode on node, the log taking its raise at raised
// and its clear stood later, the span its tracker measured (zero: it stands).
func episode(node, kind string, raised time.Time, stood time.Duration) advisor.AlarmEpisode {
	e := advisor.AlarmEpisode{Node: node, Kind: kind, Instance: kind, RaisedLogged: raised}
	if stood > 0 {
		e.ClearedLogged, e.StoodFor = raised.Add(stood), stood
	}
	return e
}

// THE ALARM CLASSES READ THE ALARM TABLE'S OWN KINDS. Mutation: misspell one,
// and its class never raises.
func TestTheAlarmClassesReadTheTablesKinds(t *testing.T) {
	t.Parallel()
	if advisor.AlarmBackupAge != string(statelog.KindBackupAge) ||
		advisor.AlarmNodeGone != string(statelog.KindNodeGone) ||
		advisor.AlarmPoolStarved != string(statelog.KindPoolStarved) ||
		advisor.AlarmBoxRoomHeld != string(statelog.KindBoxRoomHeld) ||
		advisor.AlarmBoxQuotaHeld != string(statelog.KindBoxQuotaHeld) ||
		advisor.AlarmObjectiveBurn != string(statelog.KindObjectiveBurn) {
		t.Error("an alarm class reads a kind the alarm table does not name")
	}
}

// A NODE WHOSE CALLERS QUEUED FOR A CONNECTION AGAIN AND AGAIN, OR LONG, IS
// THE OWNER'S: three waits in a day, or an hour of them in the week, named
// per node, with the bootstrap setting to raise. Two waits a day, minutes
// long, are not. Mutation: count the week's waits as the day's, and the
// node with old waits is raised.
func TestANodeWhoseCallersQueueForAConnectionIsNamed(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: []advisor.AlarmEpisode{
		episode("data-1", advisor.AlarmPoolStarved, monday.Add(-3*time.Hour), time.Minute),
		episode("data-1", advisor.AlarmPoolStarved, monday.Add(-2*time.Hour), time.Minute),
		episode("data-1", advisor.AlarmPoolStarved, monday.Add(-time.Hour), 0),
		episode("data-2", advisor.AlarmPoolStarved, monday.Add(-72*time.Hour), 70*time.Minute),
		episode("data-3", advisor.AlarmPoolStarved, monday.Add(-3*time.Hour), time.Minute),
		episode("data-3", advisor.AlarmPoolStarved, monday.Add(-50*time.Hour), time.Minute),
		episode("data-3", advisor.AlarmPoolStarved, monday.Add(-60*time.Hour), time.Minute),
	}}
	found := stalls(t, stallShape, ev, advisor.ClassPoolWaits)
	if len(found) != 2 || found[0].Subject.Name != "data-1" || found[1].Subject.Name != "data-2" {
		t.Fatalf("raised %+v, want data-1 (three in a day) and data-2 (over an hour)", found)
	}
	if f := found[0]; f.Item != "3 waits in the last day, 62 minutes this week" || f.Severity != advisor.SeverityCosts ||
		f.Fix.Kind != advisor.FixOpenPage || f.Fix.Page != advisor.PageNodeSettings || f.Fix.Target != "data-1" ||
		f.Fix.Setting != "store.max_open_conns" {
		t.Errorf("data-1 = %+v, want that setting of the node's to be opened", f)
	}
	if got := stalls(t, stallShape, advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: ev.Episodes, EpisodesUnread: true},
		advisor.ClassPoolWaits); len(got) != 0 {
		t.Errorf("an unread history raised %+v", got)
	}
}

// A NODE WHOSE LAUNCHES WAITED FOR ROOM AGAIN AND AGAIN, OR LONG, IS
// THE OWNER'S, on the same bounds as a pool's waits: named per node, with
// what to give it. A pool's waits on the same node are not its waits.
// Mutation: read another kind's episodes, and the class raises on a node
// whose launches never waited, or misses the one whose did.
func TestANodeWhoseLaunchesWaitForRoomIsNamed(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: []advisor.AlarmEpisode{
		episode("seats-1", advisor.AlarmBoxRoomHeld, monday.Add(-3*time.Hour), 20*time.Minute),
		episode("seats-1", advisor.AlarmBoxRoomHeld, monday.Add(-2*time.Hour), 20*time.Minute),
		episode("seats-1", advisor.AlarmBoxRoomHeld, monday.Add(-time.Hour), 0),
		episode("seats-2", advisor.AlarmPoolStarved, monday.Add(-72*time.Hour), 70*time.Minute),
		episode("seats-3", advisor.AlarmBoxRoomHeld, monday.Add(-50*time.Hour), 15*time.Minute),
	}}
	found := stalls(t, stallShape, ev, advisor.ClassBoxRoomHeld)
	if len(found) != 1 || found[0].Subject.Name != "seats-1" {
		t.Fatalf("raised %+v, want seats-1 alone (three in a day)", found)
	}
	if f := found[0]; f.Item != "3 waits in the last day, 100 minutes this week" || f.Severity != advisor.SeverityCosts ||
		f.Fix.Kind != advisor.FixOpenPage || f.Fix.Page != advisor.PageNodeSettings || f.Fix.Target != "seats-1" ||
		f.Fix.Setting != "node.boxes" || !strings.Contains(f.Fix.Sentence, "give it more memory or processors") {
		t.Errorf("seats-1 = %+v, want those settings of the node's to be opened, and what else would help", f)
	}
}

// AGENTS WAITING FOR THE COMPANY'S QUOTA ARE ONE FINDING OF THE COMPANY, whichever nodes
// they waited on, since there is one quota to raise; and a wait on several nodes at once
// is one wait, for as long as any stood.
//
// Mutations, each red: raise it for each node; add up what stood at once; take a wait
// another outlasts for the longer; read another kind's episodes.
func TestWaitsForTheQuotaAreOneFindingOfTheCompany(t *testing.T) {
	t.Parallel()
	held := func(node string, ago, stood time.Duration) advisor.AlarmEpisode {
		return episode(node, advisor.AlarmBoxQuotaHeld, monday.Add(-ago), stood)
	}
	found := func(episodes ...advisor.AlarmEpisode) []advisor.Finding {
		return stalls(t, stallShape, advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: episodes},
			advisor.ClassBoxQuotaHeld)
	}
	got := found(
		held("seats-2", 280*time.Minute, 30*time.Minute), held("seats-1", 300*time.Minute, 30*time.Minute),
		held("seats-1", 180*time.Minute, 20*time.Minute), held("seats-2", 175*time.Minute, time.Minute),
		held("seats-1", 30*time.Minute, 0), held("seats-2", 20*time.Minute, 10*time.Minute),
		episode("seats-1", advisor.AlarmBoxRoomHeld, monday.Add(-2*time.Hour), 10*time.Minute))
	if len(got) != 1 || got[0].Subject.Kind != advisor.SubjectCompany {
		t.Fatalf("raised %+v, want one finding of the company", got)
	}
	if f := got[0]; f.Item != "3 waits in the last day, 100 minutes this week" || f.Severity != advisor.SeverityCosts ||
		f.Fix.Kind != advisor.FixExternalStep || f.Fix.Setting != "boxPods.quota" {
		t.Errorf("the company's = %+v", f)
	}
	if got := found(held("seats-1", time.Hour, 25*time.Minute), held("seats-2", 59*time.Minute, 25*time.Minute),
		held("seats-3", 58*time.Minute, 25*time.Minute)); len(got) != 0 {
		t.Errorf("one wait of 27 minutes on three nodes raised %+v", got)
	}
}

// AN OBJECTIVE ALARM THAT CLEARS WITHIN MINUTES, TIME AFTER TIME, IS SAID AS
// THE ENGINE'S: five in a week each gone within ten minutes, so nobody reads
// them as outages. Four, or ones that stood longer, are not. Mutation: count
// one still standing as quick, and data-2 is raised.
func TestAnObjectiveAlarmThatClearsWithinMinutesIsSaidAsTheEngines(t *testing.T) {
	t.Parallel()
	var eps []advisor.AlarmEpisode
	for i := range 5 {
		eps = append(eps, episode("data-1", advisor.AlarmObjectiveBurn, monday.Add(-time.Duration(i+1)*time.Hour), 4*time.Minute))
	}
	for i := range 4 {
		eps = append(eps, episode("data-2", advisor.AlarmObjectiveBurn, monday.Add(-time.Duration(i+1)*time.Hour), 4*time.Minute))
	}
	eps = append(eps, episode("data-2", advisor.AlarmObjectiveBurn, monday.Add(-10*time.Hour), 0),
		episode("data-2", advisor.AlarmObjectiveBurn, monday.Add(-11*time.Hour), time.Hour))
	found := stalls(t, stallShape, advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: eps}, advisor.ClassFalseAlarm)
	if len(found) != 1 || found[0].Subject.Name != "data-1" || found[0].Actor != advisor.ActorEngine ||
		found[0].Severity != advisor.SeverityNote || found[0].Fix.Kind != advisor.FixNone {
		t.Fatalf("raised %+v, want data-1 alone, the engine's note", found)
	}
}

// THE ALARM WINDOW IS THE FLEET'S WEEK, CUT ON THE LOG'S STAMPS, and a stretch
// is the span its tracker measured: one wholly inside counts that span, one
// across the week's start the overlap of its stamps, and one the log took no
// stamp of (an older data node's answer) nothing. The day is the fleet's too,
// where the reading node's clock runs an hour ahead. Mutation: count the
// stamps' distance inside the window, the span across its edge, a raise with
// no stamp, or the day back from the node's own clock, and a case goes red.
func TestTheAlarmWindowCountsOnTheLogsStampsAndTheTrackersSpan(t *testing.T) {
	t.Parallel()
	weekAgo := monday.Add(-advisor.Window)
	late := episode("data-1", advisor.AlarmPoolStarved, monday.Add(-5*time.Hour), 3*time.Hour)
	late.StoodFor = 61 * time.Minute
	across := episode("data-2", advisor.AlarmPoolStarved, weekAgo.Add(-30*time.Minute), 100*time.Minute)
	across.StoodFor = 2 * time.Hour
	unstamped := advisor.AlarmEpisode{Node: "data-3", Kind: advisor.AlarmPoolStarved, Instance: "pool_starved"}
	var day []advisor.AlarmEpisode
	for i := range 3 {
		day = append(day, episode("data-4", advisor.AlarmPoolStarved,
			monday.Add(-24*time.Hour+time.Duration(i+1)*10*time.Minute), time.Minute))
	}
	ev := advisor.Evidence{Until: monday.Add(time.Hour), EpisodesUntil: monday,
		Episodes: append([]advisor.AlarmEpisode{late, across, unstamped}, day...)}
	found := stalls(t, stallShape, ev, advisor.ClassPoolWaits)
	want := map[string]string{
		"data-1": "1 wait in the last day, 61 minutes this week",
		"data-2": "0 waits in the last day, 70 minutes this week",
		"data-4": "3 waits in the last day, 3 minutes this week",
	}
	got := map[string]string{}
	for _, f := range found {
		got[f.Subject.Name] = f.Item
	}
	if len(got) != len(want) {
		t.Fatalf("raised %v, want %v", got, want)
	}
	for node, item := range want {
		if got[node] != item {
			t.Errorf("%s = %q, want %q", node, got[node], item)
		}
	}
}

// A CLEAR IS QUICK BY THE SPAN ITS TRACKER MEASURED, never by the distance
// between the log's stamps of its raise and its clear, which a write retried
// or queued stretches; a clear that carried no span is never quick. Mutation:
// judge on the stamps' distance, or count a clear with no span, and data-1 is
// missed or data-2 raised.
func TestAClearIsQuickByTheSpanItsTrackerMeasured(t *testing.T) {
	t.Parallel()
	var eps []advisor.AlarmEpisode
	for i := range 5 {
		raised := monday.Add(-time.Duration(i+1) * 3 * time.Hour)
		late := episode("data-1", advisor.AlarmObjectiveBurn, raised, 2*time.Hour)
		late.StoodFor = 4 * time.Minute
		unmeasured := episode("data-2", advisor.AlarmObjectiveBurn, raised, 4*time.Minute)
		unmeasured.StoodFor = 0
		eps = append(eps, late, unmeasured)
	}
	found := stalls(t, stallShape, advisor.Evidence{Until: monday, EpisodesUntil: monday, Episodes: eps},
		advisor.ClassFalseAlarm)
	if len(found) != 1 || found[0].Subject.Name != "data-1" {
		t.Fatalf("raised %+v, want data-1 alone, its clears quick by their spans", found)
	}
}
