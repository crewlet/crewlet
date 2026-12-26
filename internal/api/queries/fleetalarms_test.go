package queries_test

import (
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN ALARM'S KEY IS NEVER SHOWN AS A NAME: its finding's title says in words which alarm it
// is, on the finding's page and in a week's report. The key is still sent, as the subject's
// id, since the page finds the servers it stands on by it.
//
// Mutations: name the subject by its key; leave the key out.
func TestAnAlarmsKeyIsNotItsName(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	const low = string(statelog.KindVolumeLow)
	f := advisor.Finding{Class: advisor.ClassEngineAlarm, Severity: advisor.SeverityCosts, Title: "Disk space is low.",
		Subject: advisor.Subject{Kind: advisor.SubjectAlarm, Name: low}}
	shown, err := queries.Sources{}.AsRead(everyGrant(t), f, now)
	if err != nil {
		t.Fatal(err)
	}
	if shown.Subject.Name != "" || shown.Subject.ID != low || shown.Subject.Kind != advisor.SubjectAlarm {
		t.Errorf("an alarm's finding is about %+v, want the alarm by its id %s and no name", shown.Subject, low)
	}
	top := advisor.TopOf([]advisor.Stored{{ID: "f-1", State: advisor.StateOpen, OpenedAt: now.Add(-time.Hour),
		Observation: advisor.Observe(f, advisor.Span{From: now, To: now}, "r1")}}, now)
	if len(top) != 1 || top[0].Subject != string(advisor.SubjectAlarm) {
		t.Errorf("a week's report has %+v, want the finding, about an alarm", top)
	}
}

// A NODE SPEAKS OF ITS OWN ALARMS FROM ITS OWN TABLE, and of a peer's from the peer's
// heartbeat: a heartbeat that no longer lands leaves the last one saying that all is well.
//
// Mutations: read this node's off its lease; read every node's off this one's table.
func TestANodesOwnAlarmsAreNotReadOffItsHeartbeat(t *testing.T) {
	t.Parallel()
	backend := queries.StillLeases()
	for _, node := range []string{"node-a", "node-b"} {
		if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
			Owner: node, TTL: time.Minute,
			Meta: map[string]any{coord.StatusKey: coord.NodeStatus{AlarmsEvaluated: true}.Meta()},
		}); err != nil {
			t.Fatal(err)
		}
	}
	body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeID: "node-a",
		AlarmMarks: func() ([]coord.AlarmMark, []coord.AlarmLapse, bool) {
			return []coord.AlarmMark{{Kind: string(statelog.KindStreamWritesStopped), Since: time.Now()}}, nil, true
		}}, "fleet", nil))
	got := map[string]int{}
	for _, row := range body["nodes"].([]any) {
		node := row.(map[string]any)
		alarms, said := node["alarms"].([]any)
		if !said {
			t.Errorf("%v says no alarms, want a list", node["id"])
		}
		got[node["id"].(string)] = len(alarms)
	}
	if want := map[string]int{"node-a": 1, "node-b": 0}; !maps.Equal(got, want) {
		t.Errorf("alarms by node: %v, want %v", got, want)
	}
}

// AN ALARM ABOUT A MODEL OR A TOOL SERVER IS THE FLEET'S, NEVER A NODE'S: every data node
// finds it for itself, a moment apart, and the answer lists it once, under the name of what
// it is about and since the first that found it, whichever node is asked. The node that is
// asked goes by its own table, and by the records of the nodes that are live. A kind only a
// newer build raises keeps its name and has no words. Where nobody has judged them the list
// is absent, which is not the empty one of a fleet that found nothing.
//
// Mutations, each red: list one once a node, or on a node's row; date it by the node asked;
// read this node's own record, or that of a node that has gone; list one that has cleared;
// say what a newer kind is about; answer an empty list for nobody, or none for nothing
// wrong; drop the count of those left out.
func TestTheFleetListsAnAlarmAboutAModelOrAToolServerOnce(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	run := func(kind, name string, after time.Duration, stands bool) coord.AlarmRun {
		return coord.AlarmRun{Kind: kind, Entry: name, Since: since.Add(after), Stands: stands, Settled: true}
	}
	const down, signIn, newer = string(statelog.KindMCPServerFailing), string(statelog.KindLLMSignInRefused), "a_newer_kind"
	judged := map[string]*coord.AlarmRuns{
		"node-a": {Runs: []coord.AlarmRun{run(signIn, "claude", 0, true), run(down, "linear", 9*time.Second, true),
			run(down, "slack", 0, false)}},
		"node-b": {Runs: []coord.AlarmRun{run(signIn, "claude", 4*time.Second, true),
			run(down, "linear", 2*time.Second, true), run(newer, "x", 30*time.Second, true)}},
	}
	gone := &coord.AlarmRuns{Runs: []coord.AlarmRun{run(down, "github", 0, true)}}
	// ask is what node says of the fleet, by its own table and the records of the others.
	ask := func(node string, own *coord.AlarmRuns, records map[string]*coord.AlarmRuns) map[string]any {
		t.Helper()
		backend, fleet := queries.StillLeases(), coordmemory.NewFleet()
		for _, id := range []string{"node-a", "node-b", "node-c"} {
			if _, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(id), coord.AcquireOptions{
				Owner: id, TTL: time.Minute,
				Meta: map[string]any{coord.StatusKey: coord.NodeStatus{AlarmsEvaluated: true}.Meta()},
			}); err != nil {
				t.Fatal(err)
			}
		}
		for id, runs := range records {
			if err := coordtest.PutNodeStatus(t.Context(), fleet, coord.NodeStatusRecord{Node: id, Epoch: 1,
				Alarms: runs}); err != nil {
				t.Fatal(err)
			}
		}
		body := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend,
			NodeStatuses: fleet, NodeID: node,
			AlarmMarks: func() ([]coord.AlarmMark, []coord.AlarmLapse, bool) { return nil, nil, true },
			AlarmRuns:  func() *coord.AlarmRuns { return own }}, "fleet", nil))
		for _, row := range rows(t, body["nodes"]) {
			if on := row["alarms"]; !reflect.DeepEqual(on, []any{}) {
				t.Errorf("asked of %s, %v is said to have %v on it, want nothing", node, row["id"], on)
			}
		}
		said := map[string]any{}
		for _, key := range []string{"alarms", "alarms_more"} {
			if v, ok := body[key]; ok {
				said[key] = v
			}
		}
		return said
	}
	worded := func(kind statelog.Kind, about, name, at string) map[string]any {
		title, person, _ := statelog.PersonWords(kind)
		return map[string]any{"kind": string(kind), "name": name, "since": at, "about": about, "title": title,
			"person": person}
	}
	want := map[string]any{"alarms": []any{
		worded(statelog.KindLLMSignInRefused, "model", "claude", "2026-03-04T05:06:07Z"),
		worded(statelog.KindMCPServerFailing, "tool_server", "linear", "2026-03-04T05:06:09Z"),
		map[string]any{"kind": newer, "name": "x", "since": "2026-03-04T05:06:37Z"}}}
	stale := &coord.AlarmRuns{Runs: []coord.AlarmRun{run(down, "an_old_one", 0, true)}}
	for node, records := range map[string]map[string]*coord.AlarmRuns{
		"node-a": {"node-a": stale, "node-b": judged["node-b"], "node-gone": gone},
		"node-b": {"node-a": judged["node-a"], "node-b": stale, "node-gone": gone},
		"node-c": {"node-a": judged["node-a"], "node-b": judged["node-b"], "node-gone": gone},
	} {
		if got := ask(node, judged[node], records); !reflect.DeepEqual(got, want) {
			t.Errorf("%s says %v,\nwant %v", node, got, want)
		}
	}

	if got := ask("node-a", nil, map[string]*coord.AlarmRuns{"node-gone": gone}); len(got) != 0 {
		t.Errorf("a fleet nobody has judged says %v, want nothing", got)
	}
	if got, want := ask("node-a", &coord.AlarmRuns{}, nil), map[string]any{"alarms": []any{}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a fleet with nothing wrong says %v, want %v", got, want)
	}
	cut := &coord.AlarmRuns{Runs: []coord.AlarmRun{run(newer, "x", 30*time.Second, true)}, More: 4}
	if got := ask("node-c", nil, map[string]*coord.AlarmRuns{"node-b": cut})["alarms_more"]; got != float64(4) {
		t.Errorf("a list that was cut is said to leave out %v, want 4", got)
	}
}
