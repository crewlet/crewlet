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
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// fakeNodeRemovals is the seam nodes are removed and had back through: what it was asked, and what it refuses that with.
type fakeNodeRemovals struct {
	removals []engine.NodeRemovalView
	asked    []engine.NodeRemovalAsk
	back     []string
	refuse   error
}

func (f *fakeNodeRemovals) All(context.Context) ([]engine.NodeRemovalView, error) {
	return f.removals, nil
}

func (f *fakeNodeRemovals) Remove(_ context.Context, ask engine.NodeRemovalAsk) (engine.NodeRemovalSaid, error) {
	f.asked = append(f.asked, ask)
	if f.refuse != nil {
		return engine.NodeRemovalSaid{}, f.refuse
	}
	return engine.NodeRemovalSaid{Removal: engine.NodeRemovalView{Node: ask.Node, Step: coord.RemovalMoves, By: ask.By.Name,
		ByKind: ask.By.Kind, OperatorID: ask.By.OperatorID, At: clock, Now: ask.Now, WithoutRoles: ask.WithoutRoles,
		WithoutCopies: ask.WithoutCopies, Copies: 3, Since: clock}, Bytes: 1 << 20, Warnings: []string{"Only two are left then."}}, nil
}

func (f *fakeNodeRemovals) Readmit(_ context.Context, node string, by iam.Actor) (engine.NodeRemovalView, error) {
	f.back = append(f.back, node+" by "+by.Name)
	if f.refuse != nil {
		return engine.NodeRemovalView{}, f.refuse
	}
	return engine.NodeRemovalView{Node: node, Step: coord.RemovalReturns, By: by.Name, ByKind: by.Kind, OperatorID: by.OperatorID,
		At: clock, Since: clock}, nil
}

// A REMOVAL REACHES THE ENGINE AS IT WAS ASKED, for the node that the path names and by whoever asked, once the node was named twice,
// and is on record as what it is. WHAT IT COMES TO IS SAID TO WHOEVER ASKS, without naming the node twice, and is on no record:
// nothing was done.
//
// Mutation: take a removal nobody confirmed; hurry one that didn't ask for it, or have it give up what nobody said, or the other thing;
// take a check for a removal, record it, or have it name the node twice; record a removal as one had back.
func TestARemovalReachesTheEngineAsItWasAsked(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeNodeRemovals{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeRemovals: seam, Audit: audit})
	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}

	anonymous := httptest.NewRecorder()
	a.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, "/fleet/remove/node-b?confirm=node-b", nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Errorf("a removal nobody signed in for answered %d", anonymous.Code)
	}
	for path, code := range map[string]string{
		"/fleet/remove/node-b":                              "confirm_required",
		"/fleet/remove/node-b?confirm=node-c":               "confirm_required",
		"/fleet/readmit/node-b":                             "confirm_required",
		"/fleet/remove/-node?confirm=-node":                 "node_order_invalid",
		"/fleet/remove/node-b?confirm=node-b&dry_run=maybe": "invalid_query",
	} {
		if status, body := removeBroker(t, a, path); status != http.StatusBadRequest || body["error"] != code {
			t.Errorf("POST %s answered %d %v, want 400 %s", path, status, body, code)
		}
	}
	if len(seam.asked)+len(seam.back)+len(audit.records) != 0 {
		t.Fatalf("requests that name no node asked %+v and %v, and are on record as %+v", seam.asked, seam.back, audit.records)
	}

	for path, want := range map[string]engine.NodeRemovalAsk{
		"/fleet/remove/node-b?confirm=node-b":                              {Node: "node-b", By: by},
		"/fleet/remove/node-b?confirm=node-b&now=true":                     {Node: "node-b", Now: true, By: by},
		"/fleet/remove/node-b?confirm=node-b&without_roles=true":           {Node: "node-b", WithoutRoles: true, By: by},
		"/fleet/remove/node-b?confirm=node-b&without_copies=true":          {Node: "node-b", WithoutCopies: true, By: by},
		"/fleet/remove/node-b?dry_run=true":                                {Node: "node-b", Check: true, By: by},
		"/fleet/remove/node-b?dry_run=true&without_copies=true&confirm=no": {Node: "node-b", WithoutCopies: true, Check: true, By: by},
	} {
		seam.asked, audit.records = nil, nil
		status, body := removeBroker(t, a, path)
		answers, recorded := http.StatusAccepted, 1
		if want.Check {
			answers, recorded = http.StatusOK, 0
		}
		removal, _ := body["removal"].(map[string]any)
		if status != answers || removal["node"] != "node-b" || removal["step"] != "moving" || removal["copies"] != 3.0 ||
			body["bytes"] != float64(1<<20) || fmt.Sprint(body["warnings"]) != "[Only two are left then.]" {
			t.Errorf("POST %s answered %d %v, want %d and what it comes to", path, status, body, answers)
		}
		if !slices.Equal(seam.asked, []engine.NodeRemovalAsk{want}) {
			t.Errorf("POST %s asked the engine %+v, want %+v", path, seam.asked, want)
		}
		if len(audit.records) != recorded {
			t.Errorf("POST %s left %d records, want %d", path, len(audit.records), recorded)
			continue
		}
		if recorded == 0 {
			continue
		}
		record := types.NewNodeOrdered(types.NodeOrdered{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
			Ordered: "node-b", Action: "remove", Now: want.Now, WithoutRoles: want.WithoutRoles, WithoutCopies: want.WithoutCopies,
			Remote: "192.0.2.1", Outcome: types.AuditApplied})
		if got, ok := audit.records[0].(*types.NodeOrdered); !ok || !reflect.DeepEqual(*got, record) {
			t.Errorf("POST %s is recorded as %+v, want %+v", path, audit.records[0], record)
		}
	}

	audit.records = nil
	status, body := removeBroker(t, a, "/fleet/readmit/node-b?confirm=node-b")
	if status != http.StatusAccepted || body["node"] != "node-b" || body["step"] != "returning" ||
		!slices.Equal(seam.back, []string{"node-b by token:founder"}) {
		t.Errorf("having it back answered %d %v and asked %v", status, body, seam.back)
	}
	record := types.NewNodeOrdered(types.NodeOrdered{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
		Ordered: "node-b", Action: "readmit", Remote: "192.0.2.1", Outcome: types.AuditApplied})
	if len(audit.records) != 1 || !reflect.DeepEqual(audit.records[0], any(&record)) {
		t.Errorf("having it back is recorded as %+v, want %+v", audit.records, record)
	}
}

// EVERY REFUSAL OF A REMOVAL SENDS A PERSON SOMEWHERE OF ITS OWN and leaves a record that says so. ONE THAT A LOSS GETS PAST names
// that loss, and no other does; one whose write nobody answered is on record as unknown, since the fleet may see to it all the same.
//
// Mutation: answer two of them alike; offer a loss where none helps, or the other one; record the unanswered one as refused; send a 503
// without its wait.
func TestEveryRefusalOfARemovalIsAnsweredAndRecordedAsItIs(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeNodeRemovals{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeRemovals: seam, Audit: audit})
	for _, tc := range []struct {
		err          error
		status       int
		code, detail string
		outcome      types.AuditOutcome
		unless       coord.RemovalLoss
	}{
		{&engine.RemovalRefused{Node: "node-b", Whys: []string{"One node would be left.", "No other one has a role."}},
			http.StatusConflict, "node_needed", "One node would be left. No other one has a role.", types.AuditRefused, ""},
		{&engine.RemovalRefused{Node: "node-b", Whys: []string{"No other one has a role."}, Unless: coord.LosesRoles},
			http.StatusConflict, "node_needed", "No other one has a role.", types.AuditRefused, "without_roles"},
		{&engine.RemovalRefused{Node: "node-b", Whys: []string{"Nothing else has a copy of A."}, Unless: coord.LosesCopies},
			http.StatusConflict, "node_needed", "Nothing else has a copy of A.", types.AuditRefused, "without_copies"},
		{engine.ErrNodeUnknown, http.StatusNotFound, "node_unknown", "called node-b", types.AuditRefused, ""},
		{engine.ErrNodeNotRemoved, http.StatusNotFound, "node_not_removed", "Nobody removed node-b.", types.AuditRefused, ""},
		{fmt.Errorf("%w: %w", engine.ErrRemovalUnjudged, errors.New("no answer")), http.StatusServiceUnavailable, "unavailable",
			"the others can do without node-b, so nothing was done", types.AuditRefused, ""},
		{fmt.Errorf("%w: %w", engine.ErrRemovalUnread, coord.ErrUnavailable), http.StatusServiceUnavailable, "unavailable",
			"Couldn't read whether node-b was removed, so nothing was done: ", types.AuditRefused, ""},
		{engine.ErrRemovalMoved, http.StatusServiceUnavailable, "unavailable", "so nothing was done", types.AuditRefused, ""},
		{fmt.Errorf("%w: %w", engine.ErrRemovalUnanswered, errors.New("no answer")), http.StatusServiceUnavailable, "unavailable",
			"may have been kept all the same", types.AuditUnknown, ""},
		{errors.New("something else"), http.StatusInternalServerError, "node_order_failed", "Something else.", types.AuditFailed, ""},
	} {
		for _, path := range []string{"/fleet/remove/node-b?confirm=node-b", "/fleet/readmit/node-b?confirm=node-b"} {
			seam.refuse, audit.records = tc.err, nil
			rec := send(t, a, http.MethodPost, path)
			var body struct {
				Error, Detail, Hint string
				Unless              coord.RemovalLoss
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || body.Error != tc.code || !strings.Contains(body.Detail, tc.detail) || body.Hint == "" ||
				body.Unless != tc.unless {
				t.Errorf("%s with %v answered %d %s, want %d %s that says %q unless %q", path, tc.err, rec.Code, rec.Body, tc.status,
					tc.code, tc.detail, tc.unless)
			}
			if offers := strings.Contains(rec.Body.String(), `"unless"`); offers != (tc.unless != "") ||
				offers != strings.Contains(body.Hint, "remove the node without it for good") {
				t.Errorf("%s with %v answered %s, want it to offer the node's removal without that: %v", path, tc.err, rec.Body, tc.unless != "")
			}
			if waits := rec.Header().Get("Retry-After") != ""; waits != (tc.status == http.StatusServiceUnavailable) {
				t.Errorf("%s with %v answered %d with Retry-After %q", path, tc.err, rec.Code, rec.Header().Get("Retry-After"))
			}
			var record *types.NodeOrdered
			if len(audit.records) == 1 {
				record, _ = audit.records[0].(*types.NodeOrdered)
			}
			refusal := ""
			if tc.outcome == types.AuditRefused {
				refusal = tc.code
			}
			if record == nil || record.Outcome != tc.outcome || record.Refusal != refusal || record.Ordered != "node-b" {
				t.Errorf("%s with %v is recorded as %+v, want it %s with %q", path, tc.err, audit.records, tc.outcome, refusal)
			}
		}
	}
}

// ONLY WHERE THE FLEET'S STORE ITSELF GIVES NO ANSWER, and the broker counts the node, does a refused removal name the way that needs none, by the peer id that the command takes:
// where anything else couldn't be told, taking the node's vote mends nothing.
//
// Mutation: name it always, or never.
func TestARemovalThatNobodyCanJudgeNamesTheWayPastTheStore(t *testing.T) {
	t.Parallel()
	seam, b := &fakeNodeRemovals{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeRemovals: seam})
	peer := raftpeer.IDOf("node-b")
	unled := fmt.Errorf("%w: %w", coord.ErrUnavailable, jetstream.ErrNoMetaLeader)
	for err, names := range map[error]bool{fmt.Errorf("%w: %w", engine.ErrStillVotes, coord.ErrUnavailable): true,
		coord.ErrUnavailable: false, errors.New("no answer"): false, unled: false} {
		none := errors.Is(err, jetstream.ErrNoMetaLeader)
		seam.refuse = fmt.Errorf("%w: %w", engine.ErrRemovalUnjudged, err)
		_, body := removeBroker(t, a, "/fleet/remove/node-b?confirm=node-b")
		hint, _ := body["hint"].(string)
		if strings.Contains(hint, "crewlet fleet broker remove -peer "+peer+" -confirm "+peer+" -force") != names {
			t.Errorf("with %v the hint is %q", err, hint)
		}
		// Without a leader no server can be taken out, so what helps is to start one.
		detail, _ := body["detail"].(string)
		if none != (body["error"] == "no_leader") || none != strings.Contains(hint, "gone for good, the guide on running a fleet says how to go on") ||
			!strings.Contains(detail, "nothing was done") || none != strings.Contains(detail, "none of the broker's servers that answered leads the others right now") {
			t.Errorf("with %v it is answered with %v", err, body)
		}
	}
}

// A NODE THAT SOMEBODY REMOVED IS STARTED BY NOBODY'S ORDER, and whoever orders it is told who removed it and how it comes back.
//
// Mutation: answer it as a failure of the node's.
func TestAnOrderForARemovedNodeSaysHowItComesBack(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetNodes: &fakeFleetNodes{refuse: &engine.NodeRemoved{Removal: coord.NodeRemoval{
		Node: "node-b", By: "ada", At: clock, Step: coord.RemovalOut}}}})
	status, body := removeBroker(t, a, "/fleet/start/node-b?confirm=node-b")
	detail, _ := body["detail"].(string)
	if status != http.StatusConflict || body["error"] != "node_removed" || !strings.Contains(detail, "removed from the fleet by ada") ||
		!strings.Contains(detail, "crewlet fleet readmit node-b") {
		t.Errorf("starting it answered %d %v", status, body)
	}
}
