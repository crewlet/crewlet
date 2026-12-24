package queries_test

import (
	"maps"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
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
	backend := coordmemory.New()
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
