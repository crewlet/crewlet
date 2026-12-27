package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodelog"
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
		{errors.New("read crewlet.db.log: input/output error"), http.StatusServiceUnavailable, "node_log_unread", "", "input/output error", false},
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
