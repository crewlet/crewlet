package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// fakeFleetBroker is the broker-membership seam: a view it lists, the
// removals it was asked for, and the refusal it answers them with.
type fakeFleetBroker struct {
	view    engine.BrokerView
	listErr error
	removed []engine.BrokerRemoval
	refuse  error
}

func (f *fakeFleetBroker) List(context.Context) (engine.BrokerView, error) {
	return f.view, f.listErr
}

func (f *fakeFleetBroker) Remove(_ context.Context, req engine.BrokerRemoval) (engine.BrokerRemoved, error) {
	if f.refuse != nil {
		return engine.BrokerRemoved{}, f.refuse
	}
	f.removed = append(f.removed, req)
	return engine.BrokerRemoved{Node: req.Node, Peer: req.Peer, By: "node-a"}, nil
}

// getAs runs one authenticated read and returns the status and decoded body.
func getAs(t *testing.T, a *api.App, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %s: undecodable body %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, body
}

// removeBroker posts one removal and returns the status and the decoded body.
func removeBroker(t *testing.T, a *api.App, path string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("POST %s: undecodable body %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, body
}

// THE LISTING IS THE ENGINE'S VIEW, AND AN UNREADABLE ONE IS NEVER AN EMPTY
// ONE: a presence listing that failed answers 503 rather than a fleet with no
// nodes, which would read as a broker nobody is a member of.
func TestTheBrokerListingIsTheEnginesViewOrAFailure(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetBroker{view: engine.BrokerView{Node: "node-a", Kind: "member",
		Nodes:    []engine.BrokerNode{{Node: "node-a", Kind: "member"}},
		Findings: []engine.BrokerFinding{{Kind: engine.BrokerDeadMember, Node: "node-c"}}}}
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetBroker: seam})
	if status, _ := get(t, a, "/fleet/broker"); status != http.StatusUnauthorized {
		t.Fatalf("an anonymous read of the broker's membership answered %d: it is the "+
			"deployment's shape, admin's like the fleet view", status)
	}
	status, body := getAs(t, a, "/fleet/broker")
	if status != http.StatusOK || body["node"] != "node-a" {
		t.Fatalf("GET /fleet/broker = %d %v", status, body)
	}
	if findings, _ := body["findings"].([]any); len(findings) != 1 {
		t.Fatalf("the findings did not reach the answer: %v", body["findings"])
	}

	seam.listErr = fmt.Errorf("engine: list the live nodes: %w", coord.ErrUnavailable)
	status, body = getAs(t, a, "/fleet/broker")
	if status != http.StatusServiceUnavailable || body["error"] != "unavailable" {
		t.Fatalf("a lease table that could not be reached answered %d %v, want a "+
			"503 to ask again about", status, body)
	}

	// AND IT IS THE SOCKET'S QUESTION TOO: one implementation behind both,
	// asked as the deployment's own credential, which holds admin.
	operator := iam.WithPrincipal(t.Context(), iam.Principal{
		ID: uuid.New(), Login: iam.TokenLogin("ops"), Kind: iam.KindMachine,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin},
	})
	if _, err := a.Queries().AnswerWith(operator, "fleet_broker", queries.Params{}); err == nil ||
		!errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("the query channel answered %v", err)
	}
}

// A REMOVAL CONFIRMS THE NODE, AND EVERY REFUSAL SENDS THE OPERATOR SOMEWHERE
// OF ITS OWN: a member still running, a name the group does not list, a change
// in flight, a group with no leader, no member to carry it, an external
// cluster. Force reaches the engine only when asked for.
func TestABrokerRemovalConfirmsAndNamesEachRefusal(t *testing.T) {
	t.Parallel()
	seam := &fakeFleetBroker{}
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, FleetBroker: seam})

	if status, body := removeBroker(t, a, "/fleet/broker/remove/node-c"); status != http.StatusBadRequest ||
		body["error"] != "confirm_required" {
		t.Fatalf("an unconfirmed removal answered %d %v", status, body)
	}
	if status, body := removeBroker(t, a, "/fleet/broker/remove/node-c?confirm=node-c&force=true"); status != http.StatusOK ||
		body["node"] != "node-c" || body["by"] != "node-a" {
		t.Fatalf("a confirmed removal answered %d %v", status, body)
	}
	if len(seam.removed) != 1 || !seam.removed[0].Force {
		t.Fatalf("the engine was asked %+v, want one forced removal", seam.removed)
	}
	if _, _ = removeBroker(t, a, "/fleet/broker/remove/node-d?confirm=node-d"); seam.removed[1].Force {
		t.Fatal("a removal nobody forced reached the engine forced")
	}

	// A VOTER NOBODY CAN NAME is removed by the peer id the listing shows,
	// confirmed the same way, and reaches the engine by that id alone.
	peer := raftpeer.IDOf("node-e")
	if status, body := removeBroker(t, a, "/fleet/broker/remove-peer/"+peer); status != http.StatusBadRequest ||
		body["error"] != "confirm_required" {
		t.Fatalf("an unconfirmed removal by peer id answered %d %v", status, body)
	}
	if status, body := removeBroker(t, a, "/fleet/broker/remove-peer/"+peer+"?confirm="+peer); status != http.StatusOK ||
		body["peer"] != peer {
		t.Fatalf("a confirmed removal by peer id answered %d %v", status, body)
	}
	if got := seam.removed[2]; got.Peer != peer || got.Node != "" {
		t.Fatalf("the engine was asked %+v, want the voter by its peer id alone", got)
	}
	for _, path := range []string{
		"/fleet/broker/remove-peer/node-e?confirm=node-e",
		"/fleet/broker/remove/-node?confirm=-node",
	} {
		if status, body := removeBroker(t, a, path); status != http.StatusBadRequest ||
			body["error"] != "voter_invalid" {
			t.Errorf("%s answered %d %v, want the spelling refused", path, status, body)
		}
	}
	if len(seam.removed) != 3 {
		t.Fatalf("a refused spelling reached the engine: %+v", seam.removed)
	}

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{&engine.BrokerMemberLive{Node: "node-c"}, http.StatusConflict, "member_live"},
		{engine.ErrExternalBroker, http.StatusConflict, "external_broker"},
		{jetstream.ErrNotAMetaPeer, http.StatusNotFound, "not_a_member"},
		{jetstream.ErrMembershipChanging, http.StatusConflict, "membership_changing"},
		{jetstream.ErrNoMetaLeader, http.StatusServiceUnavailable, "no_leader"},
		{engine.ErrNoBrokerMember, http.StatusServiceUnavailable, "no_member"},
		{engine.ErrRemovalOutcomeUnknown, http.StatusGatewayTimeout, "outcome_unknown"},
		{errors.New("something else"), http.StatusInternalServerError, "broker_remove_failed"},
	} {
		seam.refuse = tc.err
		status, body := removeBroker(t, a, "/fleet/broker/remove/node-c?confirm=node-c")
		if status != tc.status || body["error"] != tc.code || body["hint"] == "" {
			t.Errorf("%v answered %d %v, want %d %s with a hint", tc.err, status, body,
				tc.status, tc.code)
		}
	}
}

// THE BROKER ANSWER'S JSON SHAPE, committed, is what the command line's and
// the dashboard's own suites read as their fixture: the engine's [BrokerView]
// marshalled as the route answers it — a dead member the group still counts,
// with the peer id a removal of it names, one that is away and no dead member,
// and a node that does not say what its broker is (`unknown`, never an empty
// cell). The peer ids are the ones [raftpeer.IDOf] gives the names, as a
// real group's are, so a client that forgets a voter's name — as a member that
// restarted after it died does — still holds the id its removal takes. What
// each fleet ROW says about its broker is held by the fleet question's own suite.
func TestTheBrokerAnswerFixtureIsTheEnginesOwn(t *testing.T) {
	t.Parallel()
	peer := raftpeer.IDOf
	view := engine.BrokerView{
		Node: "node-a", Kind: "member", Client: "127.0.0.1:41234",
		Nodes: []engine.BrokerNode{
			{Node: "node-a", Peer: peer("node-a"), Kind: "member",
				Roles: []string{"data", "ingress", "seats", "workers"}},
			{Node: "node-b", Peer: peer("node-b"), Kind: "member", Roles: []string{"data", "seats"}},
			{Node: "old-1", Peer: peer("old-1"), Kind: "unknown",
				Roles: []string{"data", "ingress", "seats", "workers"}},
			{Node: "sat-eu-1", Peer: peer("sat-eu-1"), Kind: "leaf", Roles: []string{"seats"}},
		},
		Group: &jetstream.MetaGroup{Cluster: "acme", Leader: "node-a", Peers: []jetstream.MetaPeer{
			{Name: "node-a", Peer: peer("node-a"), Self: true, Leader: true, Current: true},
			{Name: "node-b", Peer: peer("node-b"), Current: true, Active: 412000000},
			{Name: "node-c", Peer: peer("node-c"), Offline: true, Active: 5400000000000},
			{Name: "node-d", Peer: peer("node-d"), Offline: true, Active: 42000000000},
		}},
		GroupFrom: "node-a",
		Findings: []engine.BrokerFinding{
			{Kind: engine.BrokerDeadMember, Node: "node-c", Peer: peer("node-c"),
				Detail: "the metadata group counts it as a voter and no live node is it"},
			{Kind: engine.BrokerUnknownKind, Node: "old-1", Detail: "its presence does " +
				"not say what its broker is"},
		},
		Away: []engine.AwayNode{{Node: "node-d", Peer: peer("node-d"), Reason: coord.AwayRestart,
			State: coord.AwayGone, By: "ada", ByKind: iam.ActorHuman, OperatorID: "session:0f3c", Since: clock}},
	}
	got, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("CREWLET_REGENERATE_BROKER_ANSWER") == "1" {
		if err := os.WriteFile(brokerGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(brokerGolden)
	if err != nil {
		t.Fatalf("read %s: %v — `make broker-answer` writes it", brokerGolden, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the broker answer no longer matches %s. Run `make broker-answer`, "+
			"read the diff, and follow it in the dashboard's Nodes screen — its suite "+
			"loads this file.\n--- rendered now ---\n%s", brokerGolden, got)
	}
}

// brokerGolden is GET /fleet/broker's answer for a fleet with a dead member, one
// that restarts and a node advertising no broker kind this build knows, committed, and read by
// the command line's and the dashboard's own suites as their fixture.
const brokerGolden = "testdata/fleet_broker_answer.json"
