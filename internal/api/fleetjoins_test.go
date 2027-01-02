package api_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
	"github.com/crewlet/crewlet/internal/notice"
	"github.com/crewlet/crewlet/internal/provenance"
)

// joinCode is a code that the company made.
var joinCode = nodejoin.CodeOf("000g40r4", []byte("a key of the company's"))

// fakeNodeJoins is the seam servers join through: what it was asked, and what it refuses that with.
type fakeNodeJoins struct {
	joins  []engine.NodeJoinView
	asked  []string
	heard  []engine.NodeJoinAsk
	refuse error
	// program is what a machine with [joinCode] gets for the sum "abc", and sending, where there is one, is told of each that is about to be.
	program string
	sending chan<- struct{}
}

// waiting is a server that waits to be let in.
func waiting(step nodejoin.Step, node string) engine.NodeJoinView {
	return engine.NodeJoinView{ID: joinCode.ID(), Step: step, By: "ada", ByKind: iam.ActorHuman, At: clock, Until: clock,
		Machine: &nodejoin.Machine{Name: "build-box", System: "linux", Arch: "amd64", Cores: 8, Memory: 32 << 30, Version: "v0.2.0"},
		From:    "203.0.113.7", AskedAt: &clock, Characters: "K7QF-2M9D", Node: node}
}

func (f *fakeNodeJoins) All(context.Context) ([]engine.NodeJoinView, error) { return f.joins, nil }

func (*fakeNodeJoins) Waiting(context.Context) ([]engine.NodeJoinView, error) { return nil, nil }

func (f *fakeNodeJoins) Start(_ context.Context, by iam.Actor) (engine.NodeJoinStarted, error) {
	if f.asked = append(f.asked, "a code by "+by.Name); f.refuse != nil {
		return engine.NodeJoinStarted{}, f.refuse
	}
	return engine.NodeJoinStarted{Join: engine.NodeJoinView{ID: joinCode.ID(), Step: nodejoin.Open, By: by.Name, ByKind: by.Kind, At: clock,
		Until: clock}, Command: "crewlet join https://crewlet.example.com " + joinCode.Text(), Code: joinCode.Text(),
		Address: "https://crewlet.example.com", Warnings: []string{"Nobody reaches it."}}, nil
}

func (f *fakeNodeJoins) Approve(_ context.Context, id, node string, by iam.Actor) (engine.NodeJoinView, error) {
	if f.asked = append(f.asked, id+" as "+node+" by "+by.Name); f.refuse != nil {
		return engine.NodeJoinView{}, f.refuse
	}
	return waiting(nodejoin.Approved, node), nil
}

func (f *fakeNodeJoins) End(_ context.Context, id string, by iam.Actor) (engine.NodeJoinView, error) {
	if f.asked = append(f.asked, "the end of "+id+" by "+by.Name); f.refuse != nil {
		return engine.NodeJoinView{}, f.refuse
	}
	return waiting(nodejoin.Given, "box-1"), nil
}

func (f *fakeNodeJoins) Hear(_ context.Context, ask engine.NodeJoinAsk) (engine.NodeJoinReply, error) {
	f.heard = append(f.heard, ask)
	if !nodejoin.Signed(ask.Signature, joinCode.Asks(ask.Method, ask.Path, ask.Body)) {
		return engine.NodeJoinReply{}, engine.ErrNoJoin
	}
	out := engine.NodeJoinReply{Code: joinCode, Asked: ask.Signature}
	if f.refuse != nil {
		return out, f.refuse
	}
	out.Answer = nodejoin.Answer{Step: nodejoin.Given, Node: "box-1", Sealed: []byte("sealed")}
	return out, nil
}

func (f *fakeNodeJoins) Script() (string, error) { return "#!/bin/sh\n", f.refuse }

func (f *fakeNodeJoins) Program(ctx context.Context, id, sum string) (io.Reader, int64, error) {
	switch {
	case f.refuse != nil:
		return nil, 0, f.refuse
	case id != joinCode.ID():
		return nil, 0, engine.ErrNoJoin
	case sum != "abc":
		return nil, 0, nodeprogram.ErrNone
	}
	if f.sending != nil {
		select {
		case f.sending <- struct{}{}:
			<-ctx.Done()
		case <-ctx.Done():
		}
	}
	return strings.NewReader(f.program), int64(len(f.program)), nil
}

// WHAT A MACHINE THAT ASKS TO JOIN CALLS ITSELF IS AN OUTSIDER'S WORD TO ASK CREWLET: whoever got hold of the line can ask with it, under any
// name. The fleet and the notices that none asks in are the company's own.
//
// Mutations, each red: read either answer with such a machine as a colleague's; read the fleet, or the notices, as an outsider's whatever they
// hold.
func TestWhatAMachineThatJoinsCallsItselfIsAnOutsidersWord(t *testing.T) {
	t.Parallel()
	table, err := catalog.NewRouteTable(everySurfaceApp(t).AssistantRoutes())
	if err != nil {
		t.Fatal(err)
	}
	admin := iam.Principal{ID: uuid.New(), Login: iam.TokenLogin("ops"), Kind: iam.KindMachine, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}}
	read := catalog.GenericTools(table, admin, nil)[1]
	fleet := func(joins ...engine.NodeJoinView) any {
		t.Helper()
		registry := queries.NewRegistry()
		queries.Register(registry, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: coordmemory.New(), NodeJoins: &fakeNodeJoins{joins: joins}})
		said, err := registry.Answer(iam.WithPrincipal(t.Context(), admin), "fleet", nil)
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	unused := engine.NodeJoinView{ID: joinCode.ID(), Step: nodejoin.Open, By: "ada", ByKind: iam.ActorHuman, At: clock, Until: clock}
	for name, c := range map[string]struct {
		route  string
		answer any
		want   provenance.Trust
	}{
		"the fleet, where nothing joins":        {"GET /fleet", fleet(), provenance.TrustColleague},
		"the fleet, with a code nobody used":    {"GET /fleet", fleet(unused), provenance.TrustColleague},
		"the fleet, with a machine that asked":  {"GET /fleet", fleet(unused, waiting(nodejoin.Asked, "")), provenance.TrustExternal},
		"the notices, without one of a machine": {"GET /advisor/notices", queries.AdvisorNotices{Notices: []notice.Notice{{Class: "volume_low"}}}, provenance.TrustColleague},
		"the notices, with one": {"GET /advisor/notices", queries.AdvisorNotices{Notices: append([]notice.Notice{{Class: "volume_low"}},
			notice.FromNodeJoins([]notice.WaitingServer{{Join: joinCode.ID(), Name: "build-box"}})...)}, provenance.TrustExternal},
	} {
		body, err := json.Marshal(c.answer)
		if err != nil {
			t.Fatal(err)
		}
		got, err := catalog.Shape(read, catalog.Args{"route": c.route}, exec.Response{Status: http.StatusOK, Body: body}, provenance.NewBoundary(),
			clock, cards.Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Trust != c.want || !strings.Contains(got.Model, "trust="+string(c.want)) {
			t.Errorf("%s: read at %q, want %q, and fenced so:\n%.300s", name, got.Trust, c.want, got.Model)
		}
	}
}

// askJoins sends a request about a join with body as the founder's token, and is what that is answered.
func askJoins(t *testing.T, a *api.App, method, path, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)
	var said map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &said); err != nil {
		t.Fatalf("%s %s answers %d %q: %v", method, path, rec.Code, rec.Body, err)
	}
	return rec.Code, said
}

// WHO JOINS IS DECIDED AS WHOEVER IS SIGNED IN SAYS IT, and on record under their name: the code made, the server let in under the id that they
// gave it, and the join ended as it stood. THE RECORD NEVER HOLDS THE CODE, nor does anything after the answer that it was made with.
//
// Mutations, each red: put the code on record; let in under another id, or take a body that says more; record an end as the record is after it.
func TestWhoJoinsIsDecidedAsItWasAsked(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeNodeJoins{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeJoins: seam, Audit: audit})
	at := "/fleet/joins/" + joinCode.ID()
	for _, route := range [][2]string{{http.MethodPost, "/fleet/joins"}, {http.MethodPost, at + "/approve"}, {http.MethodDelete, at}} {
		anonymous := httptest.NewRecorder()
		a.ServeHTTP(anonymous, httptest.NewRequest(route[0], route[1], strings.NewReader(`{"node":"box-1"}`)))
		if anonymous.Code != http.StatusUnauthorized {
			t.Errorf("%s %s that nobody signed in for answered %d", route[0], route[1], anonymous.Code)
		}
	}
	for _, body := range []string{"", "{", `{"node":"box-1","roles":["data"]}`, `{"node":"box-1"}{}`, `["box-1"]`} {
		if status, said := askJoins(t, a, http.MethodPost, at+"/approve", body); status != http.StatusBadRequest || said["error"] != "invalid_body" {
			t.Errorf("letting one in with %q answered %d %v", body, status, said)
		}
	}
	if len(seam.asked)+len(audit.records) != 0 {
		t.Fatalf("requests that decide nothing asked %v, and are on record as %+v", seam.asked, audit.records)
	}

	status, made := askJoins(t, a, http.MethodPost, "/fleet/joins", "")
	join, _ := made["join"].(map[string]any)
	if status != http.StatusCreated || made["command"] != "crewlet join https://crewlet.example.com "+joinCode.Text() ||
		made["code"] != joinCode.Text() || made["address"] != "https://crewlet.example.com" ||
		join["id"] != joinCode.ID() || join["step"] != "open" || fmt.Sprint(made["warnings"]) != "[Nobody reaches it.]" {
		t.Errorf("making a code answered %d %v", status, made)
	}
	status, let := askJoins(t, a, http.MethodPost, at+"/approve", `{"node":"box-1"}`)
	if machine, _ := let["machine"].(map[string]any); status != http.StatusOK || let["step"] != "approved" || let["node"] != "box-1" ||
		machine["name"] != "build-box" || let["characters"] != "K7QF-2M9D" {
		t.Errorf("letting one in answered %d %v", status, let)
	}
	status, was := askJoins(t, a, http.MethodDelete, at, "")
	if status != http.StatusOK || was["step"] != "given" {
		t.Errorf("ending one answered %d %v", status, was)
	}
	if want := []string{"a code by token:founder", "000g40r4 as box-1 by token:founder", "the end of 000g40r4 by token:founder"}; !slices.Equal(
		seam.asked, want) {
		t.Errorf("the engine was asked %q, want %q", seam.asked, want)
	}
	by := types.NodeJoinActed{ActorName: "token:founder", ActorKind: string(iam.ActorOperator), OperatorID: "token:founder", Join: joinCode.ID(),
		Remote: "192.0.2.1", Outcome: types.AuditApplied}
	first, second, third := by, by, by
	first.Action = types.NodeJoinMake
	second.Action, second.Node, second.Machine = types.NodeJoinApprove, "box-1", "build-box"
	third.Action, third.Was, third.Node, third.Machine = types.NodeJoinEnd, "given", "box-1", "build-box"
	if len(audit.records) != 3 {
		t.Fatalf("on record are %+v, want three", audit.records)
	}
	for i, want := range []types.NodeJoinActed{first, second, third} {
		if got, ok := audit.records[i].(*types.NodeJoinActed); !ok || !reflect.DeepEqual(*got, want) {
			t.Errorf("on record is %+v, want %+v", audit.records[i], want)
		}
	}
}

// EVERY REFUSAL SENDS A PERSON SOMEWHERE OF ITS OWN, in the code's words or in its own where it has more to say, and is on record as one. What
// the store gave no answer to is on record as unknown, since a server may have been let in all the same. AN ID THAT IS NONE IS ON NO RECORD: it
// may be anything that somebody pasted, a whole code among them.
//
// Mutations, each red: answer two of them alike; leave out why no settings can be made; say what to do nowhere; record the unanswered one as
// refused; keep what was pasted.
func TestEveryRefusalOfAJoinIsAnsweredAndRecordedAsItIs(t *testing.T) {
	t.Parallel()
	seam, audit, b := &fakeNodeJoins{}, &operateAudit{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeJoins: seam, Audit: audit})
	said := map[string]string{}
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		outcome types.AuditOutcome
		detail  string // what it says of this one, in place of its code's own sentence
	}{
		{engine.ErrNoJoin, http.StatusNotFound, "join_unknown", types.AuditRefused, ""},
		{engine.ErrJoinUsed, http.StatusConflict, "join_code_used", types.AuditRefused, ""},
		{engine.ErrJoinNotWaiting, http.StatusConflict, "join_not_waiting", types.AuditRefused, ""},
		{engine.ErrJoinNodeID, http.StatusBadRequest, "invalid_node_id", types.AuditRefused, ""},
		{engine.ErrJoinNodeTaken, http.StatusConflict, "join_node_taken", types.AuditRefused, ""},
		{engine.ErrJoinKeysInVault, http.StatusConflict, "join_keys_in_vault", types.AuditRefused, ""},
		{&engine.NoJoinSettings{Why: errors.New("stream.url names this machine alone")}, http.StatusConflict, "join_no_settings", types.AuditRefused,
			"No settings can be made for another server here: stream.url names this machine alone."},
		{&engine.JoinMemoryShort{Has: 4<<30 - 1, Needs: 7<<30 + 1}, http.StatusConflict, "join_memory_short", types.AuditRefused,
			"This company's agents need 7.1 GiB of memory on a server, and this one has 3.9 GiB."},
		{engine.ErrJoinTooMany, http.StatusConflict, "join_too_many", types.AuditRefused, ""},
		{fmt.Errorf("%w: %w", engine.ErrJoinUnanswered, errors.New("no leader")), http.StatusServiceUnavailable, "unavailable", types.AuditUnknown,
			"The store gave no answer to it, so it may have been kept all the same."},
		{errors.New("something else"), http.StatusInternalServerError, "join_failed", types.AuditFailed, "Something else."},
	} {
		for _, route := range [][3]string{{http.MethodPost, "/fleet/joins", ""}, {http.MethodDelete, "/fleet/joins/" + joinCode.ID(), ""},
			{http.MethodPost, "/fleet/joins/" + joinCode.ID() + "/approve", `{"node":"box-1"}`}} {
			seam.refuse, audit.records = tc.err, nil
			status, body := askJoins(t, a, route[0], route[1], route[2])
			message, _ := body["message"].(string)
			detail, _ := body["detail"].(string)
			if hint, _ := body["hint"].(string); status != tc.status || body["error"] != tc.code || detail != tc.detail || message == "" ||
				hint == "" {
				t.Errorf("%s %s with %v answered %d %v, want %d %s and %q", route[0], route[1], tc.err, status, body, tc.status, tc.code, tc.detail)
			}
			says := cmp.Or(detail, message)
			if other, twice := said[says]; twice && other != tc.code {
				t.Errorf("%s and %s say the same: %s", other, tc.code, says)
			}
			said[says] = tc.code
			refusal := ""
			if tc.outcome == types.AuditRefused {
				refusal = tc.code
			}
			var record *types.NodeJoinActed
			if len(audit.records) == 1 {
				record, _ = audit.records[0].(*types.NodeJoinActed)
			}
			if record == nil || record.Outcome != tc.outcome || record.Refusal != refusal {
				t.Errorf("%s %s with %v is on record as %+v, want it %s with %q", route[0], route[1], tc.err, audit.records, tc.outcome, refusal)
			}
		}
	}
	seam.refuse, audit.records = engine.ErrJoinNodeID, nil
	askJoins(t, a, http.MethodPost, "/fleet/joins/"+joinCode.Text()+"/approve", `{"node":"`+joinCode.Text()+`"}`)
	askJoins(t, a, http.MethodDelete, "/fleet/joins/"+joinCode.Text(), "")
	if raw, err := json.Marshal(audit.records); err != nil || len(audit.records) != 2 || bytes.Contains(raw, []byte(joinCode.Text())) {
		t.Errorf("a code that was pasted for an id is on record: %s, %v", raw, err)
	}
}

// A MACHINE IS HEARD WITHOUT A CREDENTIAL, AND KNOWS WHO ANSWERS IT: what it signed reaches the engine byte for byte, and each answer to that, a
// refusal too, is signed as it crosses. Whoever no code signed for gets one that nobody signed.
//
// Mutations, each red: ask for a token; sign before the status or the body is known, or an answer alone; give the engine another path; sign for
// whoever asks.
func TestAMachineThatJoinsKnowsWhoAnswersIt(t *testing.T) {
	t.Parallel()
	seam, b := &fakeNodeJoins{}, closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b, NodeJoins: seam})
	at, body := nodejoin.AskPath+joinCode.ID(), `{"key":"AA==", "nonce":"n"}`
	asks := func(signature, body string) *http.Response {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, at, strings.NewReader(body))
		r.Header.Set(nodejoin.Header, signature)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, r)
		return rec.Result()
	}
	signature := joinCode.Asks(http.MethodPost, at, []byte(body))
	for _, tc := range []struct {
		refuse error
		status int
		says   string
	}{
		{nil, http.StatusOK, `"step":"given"`}, {engine.ErrJoinUsed, http.StatusConflict, "join_code_used"},
		{engine.ErrNoJoin, http.StatusNotFound, "join_unknown"}, {nodejoin.ErrNoAsk, http.StatusBadRequest, "invalid_body"},
		{engine.ErrJoinUnanswered, http.StatusServiceUnavailable, "unavailable"}, {errors.New("broke"), http.StatusInternalServerError, "join_failed"},
	} {
		seam.refuse, seam.heard = tc.refuse, nil
		got := asks(signature, body)
		said, err := io.ReadAll(got.Body)
		if err != nil || got.StatusCode != tc.status || !bytes.Contains(said, []byte(tc.says)) ||
			!nodejoin.Signed(got.Header.Get(nodejoin.Header), joinCode.Answers(signature, tc.status, said)) {
			t.Errorf("with %v it hears %d %s signed %q, %v", tc.refuse, got.StatusCode, said, got.Header.Get(nodejoin.Header), err)
		}
		if want := (engine.NodeJoinAsk{ID: joinCode.ID(), Signature: signature, Method: http.MethodPost, Path: at, Body: []byte(body),
			From: "192.0.2.1"}); len(seam.heard) != 1 || !reflect.DeepEqual(seam.heard[0], want) {
			t.Errorf("the engine hears %+v, want %+v", seam.heard, want)
		}
	}
	seam.refuse = nil
	if got := asks("somebody's guess", body); got.StatusCode != http.StatusNotFound || len(got.Header.Values(nodejoin.Header)) != 0 {
		t.Errorf("whoever no code signed for hears %d, signed %q", got.StatusCode, got.Header.Values(nodejoin.Header))
	}
	seam.heard = nil
	if got := asks(signature, strings.Repeat("a", nodejoin.MaxAskBytes+1)); got.StatusCode != http.StatusRequestEntityTooLarge ||
		len(seam.heard) != 0 {
		t.Errorf("with more than a machine has to say it hears %d, and the engine was asked %d times", got.StatusCode, len(seam.heard))
	}
}
