package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// fakeFleetGrowth is the engine that a growth is asked of: what it says, what it was asked, and what it refuses that with.
type fakeFleetGrowth struct {
	says    engine.FleetGrowthSaid
	last    *engine.FleetGrowthView
	asked   []engine.FleetGrowthAsk
	ordered []engine.FleetGrowthOrder
	stopped []iam.Actor
	refuse  error
}

func (f *fakeFleetGrowth) Look(_ context.Context, ask engine.FleetGrowthAsk) (engine.FleetGrowthSaid, error) {
	f.asked = append(f.asked, ask)
	return f.says, f.refuse
}

func (f *fakeFleetGrowth) Last(context.Context) (*engine.FleetGrowthView, error) {
	return f.last, f.refuse
}

func (f *fakeFleetGrowth) Start(_ context.Context, order engine.FleetGrowthOrder) (engine.FleetGrowthStarted, error) {
	f.ordered = append(f.ordered, order)
	if f.refuse != nil {
		return engine.FleetGrowthStarted{}, f.refuse
	}
	return engine.FleetGrowthStarted{Growth: aGrowthView(coord.FleetGrowthPrepares, order.By), Warnings: []string{"Agents stand still on node-a."},
		StillSeconds: 90}, nil
}

func (f *fakeFleetGrowth) Stop(_ context.Context, by iam.Actor) (engine.FleetGrowthView, error) {
	f.stopped = append(f.stopped, by)
	if f.refuse != nil {
		return engine.FleetGrowthView{}, f.refuse
	}
	return aGrowthView(coord.FleetGrowthFailed, by), nil
}

// aGrowthView is the growth of node-a onto node-b and node-c that by asked for, at step.
func aGrowthView(step coord.FleetGrowthStep, by iam.Actor) engine.FleetGrowthView {
	return engine.FleetGrowthView{ID: "3f9a2c1e-0000-4000-8000-000000000000", Keeper: "node-a", Servers: []coord.FleetGrowthServer{
		{Node: "node-a", Address: "10.0.0.1"}, {Node: "node-b", Address: "10.0.0.2"}, {Node: "node-c", Address: "10.0.0.3"}}, Port: 6222,
		By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID, At: clock, Step: step, Since: clock}
}

// WHAT A GROWTH TAKES IS ASKED AS IT WAS ASKED FOR, and answered as the engine says it. A question that the address spells wrong reaches no
// engine, and one that the engine finds wrong is the asker's to put right as well; a store that gives no answer is asked again.
//
// Mutations: drop a parameter; take a port that isn't one for the usual one; take the last of two addresses; answer a growth that can't be as
// a failure of this node's, or a store that is away as a growth with nothing in its way.
func TestWhatAGrowthTakesIsAnsweredAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	seam := &fakeFleetGrowth{says: engine.FleetGrowthSaid{Whys: []string{"node-c isn't running."}, Warnings: []string{}, Port: 7000, Bytes: 12,
		StillSeconds: 90, Servers: []coord.FleetGrowthServer{{Node: "node-a", Address: "10.0.0.1"}, {Node: "node-b"}}}}
	a := newApp(t, api.Options{Bootstrap: &b, FleetGrowth: seam})
	status, body := getAs(t, a, "/fleet/growth?with=node-b,+node-c&port=7000&addresses=node-b=10.0.0.2,node-c=fd00::3")
	want := map[string]any{"ready": false, "whys": []any{"node-c isn't running."}, "warnings": []any{}, "port": 7000.0, "bytes": 12.0,
		"still_seconds": 90.0, "servers": []any{map[string]any{"node": "node-a", "address": "10.0.0.1"}, map[string]any{"node": "node-b", "address": ""}}}
	if status != http.StatusOK || !reflect.DeepEqual(body, want) {
		t.Errorf("answered %d\n%v, want 200\n%v", status, body, want)
	}
	if status, _ := getAs(t, a, "/fleet/growth?with=node-b"); status != http.StatusOK {
		t.Errorf("one server alone is answered %d, and is the engine's to judge", status)
	}
	if want := []engine.FleetGrowthAsk{{With: []string{"node-b", "node-c"}, Port: 7000, Addresses: map[string]string{"node-b": "10.0.0.2", "node-c": "fd00::3"}},
		{With: []string{"node-b"}}}; !reflect.DeepEqual(seam.asked, want) {
		t.Errorf("the engine was asked %+v, want %+v", seam.asked, want)
	}

	seam.asked = nil
	for query, names := range map[string]string{
		"port=0":                                "port",
		"port=65536":                            "port",
		"port=many":                             "port",
		"port=":                                 "port",
		"addresses=10.0.0.2":                    "addresses",
		"addresses=node-b=":                     "addresses",
		"addresses==10.0.0.2":                   "addresses",
		"addresses=node-b=a.test,node-b=b.test": "addresses",
	} {
		status, body := getAs(t, a, "/fleet/growth?with=node-b,node-c&"+query)
		if detail, _ := body["detail"].(string); status != http.StatusBadRequest || body["error"] != "bad_params" || !strings.Contains(detail, names) {
			t.Errorf("?%s is answered %d %v, want 400 that names %s", query, status, body, names)
		}
	}
	if seam.asked != nil {
		t.Errorf("questions that were spelled wrong asked the engine %+v", seam.asked)
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("%w: name the two", engine.ErrInvalidFleetGrowing), http.StatusBadRequest, "bad_params"},
		{fmt.Errorf("read which servers run: %w", coord.ErrUnavailable), http.StatusServiceUnavailable, "unavailable"},
		{errors.New("read /var/lib/crewlet: permission denied"), http.StatusInternalServerError, "query_failed"},
	} {
		seam.refuse = tc.err
		if status, body := getAs(t, a, "/fleet/growth?with=node-b,node-c"); status != tc.status || body["error"] != tc.code || body["ready"] != nil {
			t.Errorf("%v is answered %d %v, want %d %s", tc.err, status, body, tc.status, tc.code)
		}
	}
}

// A GROWTH BEGINS AS IT WAS ASKED FOR, by whoever asked, once the node whose data moves was named, and is on record as what it is. So is calling
// it off, which names nothing: nothing is lost by it.
//
// Mutations: begin one that nobody confirmed, or that names another node; drop a parameter, or hurry one that didn't ask for it; leave either off
// the record, or record one as the other; have anybody begin it who didn't sign in.
func TestAGrowthBeginsAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeFleetGrowth{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetGrowth: seam, Audit: audit,
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), NodeID: "node-a"}})
	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}

	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		anonymous := httptest.NewRecorder()
		a.ServeHTTP(anonymous, httptest.NewRequest(method, "/fleet/growth?with=node-b,node-c&confirm=node-a", nil))
		if anonymous.Code != http.StatusUnauthorized {
			t.Errorf("%s by somebody who didn't sign in answered %d", method, anonymous.Code)
		}
	}
	for path, code := range map[string]string{
		"/fleet/growth?with=node-b,node-c":                       "confirm_required",
		"/fleet/growth?with=node-b,node-c&confirm=node-b":        "confirm_required",
		"/fleet/growth?with=node-b,node-c&confirm=node-a&port=0": "bad_params",
	} {
		if status, body := removeBroker(t, a, path); status != http.StatusBadRequest || body["error"] != code {
			t.Errorf("POST %s answered %d %v, want 400 %s", path, status, body, code)
		}
	}
	if len(seam.ordered)+len(seam.stopped)+len(audit.records) != 0 {
		t.Fatalf("requests that are no order asked %+v and %+v, and are on record as %+v", seam.ordered, seam.stopped, audit.records)
	}

	recorded := func(what string, want types.NodeOrdered) {
		t.Helper()
		want.ActorName, want.ActorKind, want.OperatorID = by.Name, string(by.Kind), by.OperatorID
		want.Ordered, want.Remote, want.Outcome = "node-a", "192.0.2.1", types.AuditApplied
		record := types.NewNodeOrdered(want)
		if len(audit.records) != 1 || !reflect.DeepEqual(audit.records[0], any(&record)) {
			t.Errorf("%s is recorded as %+v, want %+v", what, audit.records, record)
		}
	}
	two := []string{"node-b", "node-c"}
	for path, want := range map[string]engine.FleetGrowthOrder{
		"/fleet/growth?with=node-b,node-c&confirm=node-a":          {FleetGrowthAsk: engine.FleetGrowthAsk{With: two}, By: by},
		"/fleet/growth?with=node-b,node-c&confirm=node-a&now=true": {FleetGrowthAsk: engine.FleetGrowthAsk{With: two}, Now: true, By: by},
		"/fleet/growth?with=node-b,node-c&confirm=node-a&port=7000&addresses=node-b=10.0.0.2": {FleetGrowthAsk: engine.FleetGrowthAsk{With: two, Port: 7000,
			Addresses: map[string]string{"node-b": "10.0.0.2"}}, By: by},
	} {
		seam.ordered, audit.records = nil, nil
		status, body := removeBroker(t, a, path)
		growth, _ := body["growth"].(map[string]any)
		if status != http.StatusAccepted || growth["step"] != "preparing" || growth["keeper"] != "node-a" || growth["by"] != by.Name || body["again"] != false ||
			body["still_seconds"] != 90.0 || fmt.Sprint(body["warnings"]) != "[Agents stand still on node-a.]" {
			t.Errorf("POST %s answered %d %v, want 202 and what began", path, status, body)
		}
		if !reflect.DeepEqual(seam.ordered, []engine.FleetGrowthOrder{want}) {
			t.Errorf("POST %s asked the engine %+v, want %+v", path, seam.ordered, want)
		}
		recorded("POST "+path, types.NodeOrdered{Action: "grow", With: two, Now: want.Now})
	}

	audit.records = nil
	if rec := send(t, a, http.MethodDelete, "/fleet/growth"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"step":"failed"`) ||
		!slices.Equal(seam.stopped, []iam.Actor{by}) {
		t.Errorf("calling it off answered %d %s and asked %+v", rec.Code, rec.Body, seam.stopped)
	}
	recorded("calling it off", types.NodeOrdered{Action: "stay_alone"})
}

// EVERY REFUSAL OF A GROWTH SENDS A PERSON SOMEWHERE OF ITS OWN and leaves a record that says so, whether it was to begin or to be called off. One
// that something speaks against has each of that by itself, and one whose write nobody answered is on record as unknown.
//
// Mutations: answer two of them alike; leave the whys out; record the unanswered one as refused; send a 503 without its wait.
func TestEveryRefusalOfAGrowthIsAnsweredAndRecordedAsItIs(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeFleetGrowth{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetGrowth: seam, Audit: audit,
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), NodeID: "node-a"}})
	for _, tc := range []struct {
		err          error
		status       int
		code, detail string
		outcome      types.AuditOutcome
	}{
		{&engine.FleetGrowthRefused{Whys: []string{"node-b isn't running.", "node-c's disk is full."}}, http.StatusConflict, "fleet_growth_refused",
			"node-b isn't running. node-c's disk is full.", types.AuditRefused},
		{fmt.Errorf("%w: name the two", engine.ErrInvalidFleetGrowing), http.StatusBadRequest, "bad_params", "ame the two", types.AuditRefused},
		{fmt.Errorf("%w, onto node-d and node-e", engine.ErrFleetGrows), http.StatusConflict, "fleet_growth_under_way", "onto node-d and node-e",
			types.AuditRefused},
		{engine.ErrFleetNotGrowing, http.StatusNotFound, "fleet_growth_unknown", "o growth of the company is under way", types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetGrowthUnanswered, coord.ErrUnavailable), http.StatusServiceUnavailable, "unavailable",
			"may have been kept all the same", types.AuditUnknown},
		{engine.ErrFleetGrowthMoved, http.StatusServiceUnavailable, "unavailable", "so nothing was done", types.AuditRefused},
		{fmt.Errorf("%w: %w", engine.ErrFleetGrowthUnread, coord.ErrUnavailable), http.StatusServiceUnavailable, "unavailable",
			"ouldn't read whether the company is growing, so nothing was done: ", types.AuditRefused},
		{errors.New("something else"), http.StatusInternalServerError, "node_order_failed", "omething else", types.AuditFailed},
	} {
		for method, path := range map[string]string{http.MethodPost: "/fleet/growth?with=node-b,node-c&confirm=node-a", http.MethodDelete: "/fleet/growth"} {
			seam.refuse, audit.records = tc.err, nil
			rec := send(t, a, method, path)
			var body struct {
				Error, Detail, Hint string
				Whys                []string
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || body.Error != tc.code || !strings.Contains(body.Detail, tc.detail) || body.Hint == "" {
				t.Errorf("%s with %v answered %d %s, want %d %s that says %q", method, tc.err, rec.Code, rec.Body, tc.status, tc.code, tc.detail)
			}
			if refused := (*engine.FleetGrowthRefused)(nil); errors.As(tc.err, &refused) && !slices.Equal(body.Whys, refused.Whys) {
				t.Errorf("%s with %v answered the whys %q", method, tc.err, body.Whys)
			}
			if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
				t.Errorf("%s with %v answered %d with Retry-After %q", method, tc.err, rec.Code, rec.Header().Get("Retry-After"))
			}
			var record *types.NodeOrdered
			if len(audit.records) == 1 {
				record, _ = audit.records[0].(*types.NodeOrdered)
			}
			refusal := ""
			if tc.outcome == types.AuditRefused {
				refusal = tc.code
			}
			if record == nil || record.Outcome != tc.outcome || record.Refusal != refusal || record.Ordered != "node-a" {
				t.Errorf("%s with %v is recorded as %+v, want it %s with %q", method, tc.err, audit.records, tc.outcome, refusal)
			}
		}
	}
}
