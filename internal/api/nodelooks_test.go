package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/selfprofile"
)

// logApp is an app whose nodes answer what they logged by log.
func logApp(t *testing.T, log func(node string, q nodelog.Query) (nodelog.Answer, error)) *api.App {
	t.Helper()
	b := closedPosture()
	return newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{log: log}})
}

// WHAT A NODE LOGGED IS ASKED OF IT AS IT WAS ASKED FOR, and answered as it says it, under the node's name.
//
// Mutations: drop a parameter; ask another node; leave a figure out.
func TestANodesLogIsAnsweredAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	asked := map[string]nodelog.Query{}
	a := logApp(t, func(node string, q nodelog.Query) (nodelog.Answer, error) {
		asked[node] = q
		return nodelog.Answer{Since: at, Until: at.Add(time.Hour), KeptSince: at.Add(-time.Hour), Total: 7, NamesTotal: 1,
			Names: []nodelog.Name{{Name: "turn_failed", Component: "seat", Level: logging.LevelError, Lines: 7,
				First: at, Last: at.Add(time.Minute)}},
			Lines: []nodelog.Line{{At: at.Add(time.Minute), Level: logging.LevelError, Component: "seat", Name: "turn_failed",
				Error: "no route", Detail: "it is tried again", Said: "seat=eng.alice"}},
			Next: at.Add(time.Second)}, nil
	})
	status, body := getAs(t, a, "/fleet/log/node-b?level=warn&since=2026-04-01T11:00:00%2B02:00&until=2026-04-01T10:00:00Z&q=eng.alice+failed&limit=1")
	want := map[string]any{"node": "node-b", "since": "2026-04-01T09:00:00Z", "until": "2026-04-01T10:00:00Z",
		"kept_since": "2026-04-01T08:00:00Z", "total": 7.0, "names_total": 1.0, "next": "2026-04-01T09:00:01Z",
		"names": []any{map[string]any{"name": "turn_failed", "component": "seat", "level": "error", "lines": 7.0,
			"first": "2026-04-01T09:00:00Z", "last": "2026-04-01T09:01:00Z"}},
		"lines": []any{map[string]any{"at": "2026-04-01T09:01:00Z", "level": "error", "component": "seat",
			"name": "turn_failed", "error": "no route", "detail": "it is tried again", "said": "seat=eng.alice"}}}
	if status != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Errorf("answered %d\n%v, want 200\n%v", status, body, want)
	}
	if status, _ := getAs(t, a, "/fleet/log/node-c"); status != http.StatusOK {
		t.Errorf("asked nothing in particular, answered %d", status)
	}
	if want := map[string]nodelog.Query{"node-b": {Since: at, Until: at.Add(time.Hour), Level: logging.LevelWarn,
		Words: "eng.alice failed", Limit: 1}, "node-c": {}}; !reflect.DeepEqual(asked, want) {
		t.Errorf("the nodes were asked %+v, want %+v", asked, want)
	}
}

// WHAT CAN'T BE ASKED OF A LOG IS SAID TO WHOEVER ASKS, by the parameter that is wrong, and no node is asked it.
//
// Mutations: read a parameter that is wrong as one that wasn't given; have the node judge it.
func TestAQuestionOfALogThatIsWrongIsRefused(t *testing.T) {
	t.Parallel()
	a := logApp(t, func(node string, q nodelog.Query) (nodelog.Answer, error) {
		t.Errorf("%s was asked %+v", node, q)
		return nodelog.Answer{}, nil
	})
	for query, names := range map[string]string{
		"level=debug": "level",
		"since=noon":  "since",
		"until=9":     "until",
		"limit=0":     "limit",
		"limit=501":   "limit",
		"limit=many":  "limit",
		"limit=":      "limit",
		"since=2026-04-01T10:00:00Z&until=2026-04-01T09:00:00Z": "since",
	} {
		status, body := getAs(t, a, "/fleet/log/node-b?"+query)
		if detail, _ := body["detail"].(string); status != http.StatusBadRequest || body["error"] != "bad_params" ||
			!strings.Contains(strings.ToLower(detail), names) {
			t.Errorf("?%s is answered %d %v, want 400 that names %s", query, status, body, names)
		}
	}
}

// WHY A NODE'S LOG ISN'T ANSWERED IS SAID, never as a node that logged nothing: which node to name, whether to ask again,
// and what the node itself can't read.
//
// Mutations: answer with no lines; keep an order's advice; have somebody ask again for what stays so.
func TestALogThatCantBeReadSaysWhy(t *testing.T) {
	t.Parallel()
	var err error
	a := logApp(t, func(string, nodelog.Query) (nodelog.Answer, error) { return nodelog.Answer{}, err })
	const again = "Ask again in a moment, or ask the node itself at its own address."
	for _, tc := range []struct {
		err          error
		status       int
		code, reason string
		says         string
		waits        bool
	}{
		{engine.ErrNodeNotRunning, http.StatusNotFound, "not_found", "node_not_running", "Name a node that runs", false},
		{nodelog.ErrNotKept, http.StatusNotFound, "not_found", "no_log", "its store is in memory", false},
		{engine.ErrNodeStopping, http.StatusServiceUnavailable, "node_stopping", "", again, true},
		{engine.ErrNodeRestarted, http.StatusServiceUnavailable, "node_restarted", "", "Look at how it is now", true},
		{fmt.Errorf("%w: %w", engine.ErrNodeNotAsked, coord.ErrUnavailable), http.StatusServiceUnavailable, "node_not_asked", "",
			"Ask again, or ask the node itself", true},
		{engine.ErrNodeUnanswered, http.StatusServiceUnavailable, "node_unanswered", "", again, true},
		{context.DeadlineExceeded, http.StatusServiceUnavailable, "unavailable", "", "", true},
		{errors.New("read crewlet.db.log: input/output error"), http.StatusServiceUnavailable, "node_unread", "", "input/output error", false},
	} {
		err = tc.err
		rec := send(t, a, http.MethodGet, "/fleet/log/node-b")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		reason, _ := body["reason"].(string)
		detail, _ := body["detail"].(string)
		if _, answered := body["lines"]; rec.Code != tc.status || body["error"] != tc.code || reason != tc.reason ||
			!strings.Contains(detail, tc.says) || answered {
			t.Errorf("%v is answered %d %v, want %d %s %s: %s", tc.err, rec.Code, body, tc.status, tc.code, tc.reason, tc.says)
		}
		if waits := rec.Header().Get("Retry-After") != ""; waits != tc.waits {
			t.Errorf("%v is answered with Retry-After %q", tc.err, rec.Header().Get("Retry-After"))
		}
	}
}

// WHAT RUNS ON A NODE IS ANSWERED AS IT SAYS IT, under the node's name: a figure that wasn't measured is absent, never
// nothing. A node that can't say is refused as its log is.
//
// Mutations: ask another node; leave a figure out, or make one up; answer a refusal with no programs.
func TestWhatRunsOnANodeIsAnsweredAsItSaysIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	var asked []string
	var refuse error
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{programs: func(node string) (machine.Programs, error) {
		asked = append(asked, node)
		return machine.Programs{At: at, Seconds: 2.1, CPU: &machine.CPU{Cores: 4, Used: new(3.5)}, Memory: &machine.Memory{Used: 7, Total: 8},
			Programs: []machine.Program{
				{Name: "cc1plus", Of: machine.OfBox, Box: "b1", Agent: "dana", TurnID: "t1", Count: 4, Since: at.Add(-time.Minute),
					Share: machine.Share{Cores: new(3.2), Memory: new(int64(6))}, Swapped: new(int64(5)), Stuck: new(0),
					Read: new(int64(0)), Written: new(int64(9))},
				{Name: "postgres", Of: machine.OfOther, User: "postgres", Count: 1, Since: at.Add(-time.Hour)}},
			Rest:   &machine.Rest{Programs: 80, Count: 130, Share: machine.Share{Cores: new(0.1), Memory: new(int64(1))}},
			Unseen: []machine.Unseen{machine.UnseenOtherUsers}}, refuse
	}}})
	status, body := getAs(t, a, "/fleet/programs/node-b")
	want := map[string]any{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 2.1, "cpu": map[string]any{"cores": 4.0, "limited": false, "used": 3.5},
		"memory": body["memory"], "programs": []any{
			map[string]any{"name": "cc1plus", "of": "box", "box": "b1", "agent": "dana", "turn_id": "t1", "count": 4.0,
				"since": "2026-04-01T08:59:00Z", "cores": 3.2, "memory_bytes": 6.0, "swapped_bytes": 5.0, "waiting_for_disk": 0.0,
				"read_bytes_per_second": 0.0, "written_bytes_per_second": 9.0},
			map[string]any{"name": "postgres", "of": "other", "user": "postgres", "count": 1.0, "since": "2026-04-01T08:00:00Z"}},
		"rest": map[string]any{"programs": 80.0, "count": 130.0, "cores": 0.1, "memory_bytes": 1.0}, "unseen": []any{"other_users"}}
	if memory, _ := body["memory"].(map[string]any); status != http.StatusOK || memory["used_bytes"] != 7.0 || !reflect.DeepEqual(body, want) {
		t.Errorf("answered %d\n%v, want 200\n%v", status, body, want)
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{engine.ErrNodeNotRunning, http.StatusNotFound, "not_found"},
		{engine.ErrNodeUnanswered, http.StatusServiceUnavailable, "node_unanswered"},
		{errors.New("read /proc: permission denied"), http.StatusServiceUnavailable, "node_unread"},
	} {
		refuse = tc.err
		if status, body := getAs(t, a, "/fleet/programs/node-b"); status != tc.status || body["error"] != tc.code || body["programs"] != nil {
			t.Errorf("%v is answered %d %v, want %d %s", tc.err, status, body, tc.status, tc.code)
		}
	}
	if !slices.Equal(asked, []string{"node-b", "node-b", "node-b", "node-b"}) {
		t.Errorf("the nodes asked are %v", asked)
	}
}

// WHAT AN ENGINE IS BUSY WITH IS ANSWERED AS IT SAYS IT, under its node's name: a place in Crewlet's own code, and one in
// another's by whose it is. One that isn't running is said to be that, and one that somebody else is watching, that.
//
// Mutations: ask another node; leave out whose a place is; answer a refusal with nothing that it is busy with; answer that
// an engine isn't running as a node that couldn't be read.
func TestWhatAnEngineIsBusyWithIsAnsweredAsItSaysIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	own, other := selfprofile.Path{Functions: []string{"a.f", "b.g"}, In: "os.Open"}, selfprofile.Path{Of: "net/http", Functions: []string{"serve"}}
	var asked []string
	var refuse error
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{profile: func(node string) (selfprofile.Profile, error) {
		asked = append(asked, node)
		return selfprofile.Profile{At: at, Seconds: 5, Cores: 1.5, Allowed: 4, Busy: []selfprofile.Busy{{Cores: 1.2, Path: own}}, Elsewhere: 0.2,
			Collecting: 0.1, ToRun: &selfprofile.Waits{Half: 0.1, P99: 9}, Locks: selfprofile.Locks{Waited: 3, Held: []selfprofile.Held{{Waited: 3, Path: own}}},
			Goroutines: selfprofile.Goroutines{Count: 9, States: map[string]int{"select": 9},
				Waiting: []selfprofile.Waiting{{Count: 9, State: "select", Minutes: 7, Path: other}}},
			Memory: selfprofile.Memory{Total: 8, Live: 4, CollectsAt: 6, Collections: 2, PerSecond: 5, Holding: []selfprofile.Holding{{Bytes: 3, Path: other}}}}, refuse
	}}})
	status, body := getAs(t, a, "/fleet/profile/node-b")
	ours := func(name string, value any) []any {
		return []any{map[string]any{name: value, "path": []any{"a.f", "b.g"}, "in": "os.Open"}}
	}
	want := map[string]any{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 5.0, "cores": 1.5, "cores_allowed": 4.0,
		"busy": ours("cores", 1.2), "elsewhere_cores": 0.2, "collecting_cores": 0.1, "waited_to_run": map[string]any{"half_ms": 0.1, "p99_ms": 9.0},
		"locks": map[string]any{"waited_seconds": 3.0, "held": ours("waited_seconds", 3.0)},
		"goroutines": map[string]any{"count": 9.0, "states": map[string]any{"select": 9.0}, "waiting": []any{map[string]any{
			"count": 9.0, "state": "select", "longest_minutes": 7.0, "of": "net/http", "path": []any{"serve"}}}},
		"memory": map[string]any{"total_bytes": 8.0, "live_bytes": 4.0, "collects_at_bytes": 6.0, "collections": 2.0, "allocated_bytes_per_second": 5.0,
			"holding": []any{map[string]any{"bytes": 3.0, "of": "net/http", "path": []any{"serve"}}}}}
	if status != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Errorf("answered %d\n%v, want 200\n%v", status, body, want)
	}
	for _, tc := range []struct {
		err          error
		status       int
		code, reason string
	}{
		{engine.ErrNoEngine, http.StatusNotFound, "not_found", "no_engine"},
		{engine.ErrNodeNotRunning, http.StatusNotFound, "not_found", "node_not_running"},
		{selfprofile.ErrTaken, http.StatusServiceUnavailable, "node_unread", ""},
	} {
		refuse = tc.err
		status, body := getAs(t, a, "/fleet/profile/node-b")
		if reason, _ := body["reason"].(string); status != tc.status || body["error"] != tc.code || reason != tc.reason || body["busy"] != nil {
			t.Errorf("%v is answered %d %v, want %d %s %s", tc.err, status, body, tc.status, tc.code, tc.reason)
		}
	}
	if !slices.Equal(asked, []string{"node-b", "node-b", "node-b", "node-b"}) {
		t.Errorf("the nodes asked are %v", asked)
	}
}
