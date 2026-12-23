package queries_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// errorSources is a node that reads the fleet's status records off backend.
func errorSources(backend coord.Backend) queries.Sources {
	return queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend)}
}

// presentWith is a live node whose heartbeat says status, and which has said nothing else.
func presentWith(t *testing.T, backend coord.Backend, node string, status coord.NodeStatus) coord.Lease {
	t.Helper()
	presence, _, err := backend.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
		Owner: node + ":1", TTL: time.Minute, Meta: map[string]any{coord.StatusKey: status.Meta()}})
	if err != nil || presence == nil {
		t.Fatalf("claim %s's presence: %v, %v", node, presence, err)
	}
	return *presence
}

// logOn is a live node whose heartbeat says status and whose record says it logged errs.
func logOn(t *testing.T, backend coord.Backend, node string, status coord.NodeStatus, errs ...coord.NodeError) {
	t.Helper()
	record := coord.NodeStatusRecord{Node: node, Epoch: presentWith(t, backend, node, status).Epoch, Errors: errs}
	if err := coordtest.PutNodeStatus(t.Context(), recordsOf(backend), record); err != nil {
		t.Fatal(err)
	}
}

// THE FLEET'S ERRORS ARE EACH LIVE NODE'S OWN COUNT, ADDED UP BY NAME, with each node's
// words kept apart: one failing disk and one failing vendor can write the same name. A
// name keeps coming back once one node says so of its own, whatever is left of it this
// hour, or once the nodes logged it often enough between them, and those are first. A live
// node that has not said yet is named, never counted as one that logged nothing, and one
// that is gone or started again takes its old count with it.
//
// Mutations: count a node's record from before it started again; take a silent node for a
// quiet one; judge a name by one node's lines alone, or by this hour's lines alone; put the
// loudest first whatever it is.
func TestTheEnginesErrorsAreEachLiveNodesOwnCount(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	last := began.Add(40 * time.Minute)
	logged := func(name, component string, lines int, recurring bool, said string) coord.NodeError {
		return coord.NodeError{Name: name, Component: component, Lines: lines, Since: began, Last: last,
			Recurring: recurring, Said: said}
	}
	backend := coordmemory.New()
	says := func(node string, errs ...coord.NodeError) {
		t.Helper()
		presentNodeAsWritten(t, backend, node, &coord.NodeStatusRecord{Errors: errs})
	}
	says("node-a", logged("code_repos_not_applied", "gitlet", 1, true, "no space left"),
		logged("schedule_claim_failed", "schedule", errorcount.Often-2, false, "timeout"),
		logged("http_error", "api", errorcount.Often-1, false, ""))
	says("node-b", logged("schedule_claim_failed", "schedule", 2, false, "no responders"))
	says("node-c", logged("feed_unread", "atlas", 90, true, "it was said before node-c started again"))
	reclaimPresence(t, backend, "node-c")

	at := func(node string, lines int, said string) queries.EngineErrorNode {
		return queries.EngineErrorNode{Node: node, Lines: lines, Since: began, Last: last, Said: said}
	}
	want := queries.EngineErrorsAnswer{Silent: []string{"node-c"}, Errors: []queries.EngineErrorRow{
		{Name: "schedule_claim_failed", Component: "schedule", Lines: errorcount.Often, Recurring: true,
			Nodes:       []queries.EngineErrorNode{at("node-a", errorcount.Often-2, "timeout"), at("node-b", 2, "no responders")},
			ExplainedBy: []queries.EngineErrorAlarm{}},
		{Name: "code_repos_not_applied", Component: "gitlet", Lines: 1, Recurring: true,
			Nodes: []queries.EngineErrorNode{at("node-a", 1, "no space left")}, ExplainedBy: []queries.EngineErrorAlarm{}},
		{Name: "http_error", Component: "api", Lines: errorcount.Often - 1,
			Nodes: []queries.EngineErrorNode{at("node-a", errorcount.Often-1, "")}, ExplainedBy: []queries.EngineErrorAlarm{}},
	}}
	if got := answer(t, errorSources(backend), "engine_errors", nil); !reflect.DeepEqual(got, want) {
		t.Errorf("the fleet's errors read\n%+v, want\n%+v", got, want)
	}
	quiet := queries.EngineErrorsAnswer{Errors: []queries.EngineErrorRow{}, Silent: []string{}}
	if got := answer(t, errorSources(coordmemory.New()), "engine_errors", nil); !reflect.DeepEqual(got, quiet) {
		t.Errorf("a fleet that logged none reads %+v, want lists with nothing in them", got)
	}
}

// AN ERROR IS PUT DOWN TO THE ALARM THAT EXPLAINS IT: one about the node it was logged on,
// or one made of that very line, wherever that stands; while it stands, and for as long
// after it as the node still says it. What comes back on nodes no alarm explains it on is
// judged alone: enough of it, and the error is nobody's alarm's.
//
// Mutations: go by another node's alarm; only by one that stands; by any alarm there is;
// explain an error for one node of two, or refuse to for a single line of another's.
func TestAnErrorIsPutDownToTheAlarmThatExplainsIt(t *testing.T) {
	t.Parallel()
	const low, large, blocked = string(statelog.KindVolumeLow), string(statelog.KindWALLarge),
		string(statelog.KindExecutorResumeBlocked)
	type node struct {
		alarms    coord.NodeStatus
		lines     int
		recurring bool
	}
	quiet := coord.NodeStatus{AlarmsEvaluated: true}
	stands := func(kinds ...string) coord.NodeStatus {
		out := quiet
		for _, k := range kinds {
			out.Alarms = append(out.Alarms, coord.AlarmMark{Kind: k})
		}
		return out
	}
	cleared := coord.NodeStatus{AlarmsEvaluated: true, AlarmsLapsed: []coord.AlarmLapse{{Kind: low}}}
	const often = errorcount.Often
	for name, tc := range map[string]struct {
		event string
		nodes []node
		want  []string
	}{
		"its node's":                    {"backup_failed", []node{{stands(low), often, true}}, []string{low}},
		"its node's, cleared a while":   {"backup_failed", []node{{cleared, often, true}}, []string{low}},
		"two of its node's":             {"backup_failed", []node{{stands(low, large), often, true}, {stands(low), often, true}}, []string{low, large}},
		"another node's":                {"backup_failed", []node{{quiet, often, true}, {alarms: stands(low)}}, nil},
		"one about something else":      {"backup_failed", []node{{stands(string(statelog.KindTrimBlocked)), often, true}}, nil},
		"one made of it, elsewhere":     {"sandbox_resume_failed", []node{{quiet, often, true}, {alarms: stands(blocked)}}, []string{blocked}},
		"one made of another line":      {"backup_failed", []node{{stands(blocked), often, true}}, nil},
		"one node of two's":             {"backup_failed", []node{{stands(low), often, true}, {quiet, 1, true}}, nil},
		"all but a moment of it":        {"backup_failed", []node{{stands(low), often, true}, {quiet, often - 1, false}}, []string{low}},
		"the rest adding up to it":      {"backup_failed", []node{{stands(low), often, true}, {quiet, often - 2, false}, {quiet, 2, false}}, nil},
		"a node's that has not run yet": {"backup_failed", []node{{coord.NodeStatus{Alarms: stands(low).Alarms}, often, true}}, nil},
	} {
		backend := coordmemory.New()
		for i, n := range tc.nodes {
			var logged []coord.NodeError
			if n.lines > 0 {
				logged = []coord.NodeError{{Name: tc.event, Lines: n.lines, Recurring: n.recurring}}
			}
			logOn(t, backend, fmt.Sprintf("node-%d", i), n.alarms, logged...)
		}
		want := []queries.EngineErrorAlarm{}
		for _, kind := range tc.want {
			title, _, _ := statelog.PersonWords(statelog.Kind(kind))
			want = append(want, queries.EngineErrorAlarm{Kind: kind, Title: title})
		}
		got := answer(t, errorSources(backend), "engine_errors", nil).(queries.EngineErrorsAnswer)
		if len(got.Errors) != 1 || !got.Errors[0].Recurring || !slices.Equal(got.Errors[0].ExplainedBy, want) {
			t.Errorf("%s: the errors read %+v, want it recurring and put down to %+v", name, got.Errors, want)
		}
	}
}

// AN ALARM GOES ON EXPLAINING AN ERROR FOR LONGER THAN THE ERROR COUNTS, so what it caused
// is never a finding of its own once it is gone.
//
// Mutation: forget an alarm within the hour.
func TestAnAlarmExplainsAnErrorForLongerThanItCounts(t *testing.T) {
	t.Parallel()
	if statelog.ExplainsFor <= errorcount.Within {
		t.Errorf("an alarm explains an error for %s after it clears, and the error counts for %s", statelog.ExplainsFor,
			errorcount.Within)
	}
}

// A FINDING'S PAGE READS WHAT THIS ANSWER SENDS, every shape held both ways, and each list
// as a list where there is nothing in it, since the page goes through them unasked.
//
// Mutation: leave a list of a quiet fleet's answer unset.
func TestAFindingsPageReadsWhatTheErrorsAnswerSends(t *testing.T) {
	t.Parallel()
	backend := coordmemory.New()
	logOn(t, backend, "node-a", coord.NodeStatus{AlarmsEvaluated: true,
		Alarms: []coord.AlarmMark{{Kind: string(statelog.KindVolumeLow)}}},
		coord.NodeError{Name: "code_repos_not_applied", Component: "gitlet", Lines: 1})
	body := asMap(t, answer(t, errorSources(backend), "engine_errors", nil))
	holdShape(t, "EngineErrorsAnswer", []map[string]any{body}, false)
	rows := rowsOf(t, body["errors"])
	holdShape(t, "EngineErrorRow", rows, false)
	holdShape(t, "EngineErrorNode", rowsOf(t, rows[0]["nodes"]), false)
	holdShape(t, "EngineErrorAlarm", rowsOf(t, rows[0]["explained_by"]), false)

	quiet := asMap(t, answer(t, errorSources(coordmemory.New()), "engine_errors", nil))
	members, err := clientsource.Interface(clientsource.Tree(t), "EngineErrorsAnswer")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if quiet[m.Name] == nil && !m.Nullable {
			t.Errorf("a fleet that logged nothing sends no %s, which the page reads as a list", m.Name)
		}
	}
}

// ERRORS THAT CANNOT BE READ ARE NOT NONE, and they are the engine's own running, so an
// administrator's: their words name hosts, paths and whoever answered.
//
// Mutations: answer a failed listing with what there was; let every member ask.
func TestTheEnginesErrorsAreAnAdministratorsToRead(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, errorSources(coordmemory.New()))
	requiresExactly(t, r, "engine_errors", iam.GrantAdmin)
	for name, spoil := range map[string]func(*queries.Sources){
		"who is live":        func(s *queries.Sources) { s.Coord = unreadableLeases{coordmemory.New()} },
		"the status records": func(s *queries.Sources) { s.NodeStatuses = unreadableRecords{} },
	} {
		s := errorSources(coordmemory.New())
		spoil(&s)
		r := queries.NewRegistry()
		queries.Register(r, s)
		if got, err := r.Answer(everyGrant(t), "engine_errors", nil); err == nil {
			t.Errorf("%s could not be read, and the errors read %+v", name, got)
		}
	}
	bare := queries.NewRegistry()
	queries.Register(bare, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: coordmemory.New()})
	if slices.Contains(bare.Names(), "engine_errors") {
		t.Error("a node with no status records answers for the fleet's errors")
	}
}
