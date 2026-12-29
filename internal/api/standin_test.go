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
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/version"
)

// engineError is what the engine of a [standInFor] failed at.
const engineError = "config: /etc/crewlet/crewlet.yaml: store.path is not writable"

// fakeDownNode is the seam a node whose engine is down is told through: the orders and the changes
// of its settings it was given, the refusal it answers them with, what the first order it takes
// closes, who has it stay down, until it takes one, how often its settings were read, and what it was
// asked of its log.
type fakeDownNode struct {
	mu      sync.Mutex
	orders  []engine.NodeOrder
	changes []engine.SettingsChange
	refuse  error
	asked   chan struct{}
	stopped *engineparent.Stopped
	read    int
	log     []nodelog.Query
}

func (n *fakeDownNode) Asked() <-chan struct{} { return n.asked }

func (n *fakeDownNode) Stays() *engineparent.Stopped {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.stopped
}

func (n *fakeDownNode) Order(_ context.Context, order engine.NodeOrder) (engine.AwayNode, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.orders = append(n.orders, order)
	if n.refuse != nil {
		return engine.AwayNode{}, n.refuse
	}
	n.stopped = nil
	if n.asked != nil {
		close(n.asked)
	}
	return engine.AwayNode{Node: "core-1", Reason: coord.AwayRestart, State: coord.AwayGone, Mode: string(order.Mode),
		By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID, Since: clock}, nil
}

// Settings is of a file that ansible writes and that gives nothing.
func (n *fakeDownNode) Settings(context.Context) (engine.NodeSettings, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.read++
	return engine.NodeSettings{Node: "core-1", File: "/etc/crewlet/crewlet.yaml",
		Effective: []config.SettingInForce{{Path: "api.port", Value: 8080, From: config.FromDefault}},
		Refusal:   &engine.SettingsRefusal{Code: engine.SettingsManaged, Tool: "ansible"}}, nil
}

// Change is of a node that somebody stopped, and stays so.
func (n *fakeDownNode) Change(_ context.Context, change engine.SettingsChange) (engine.SettingsChanged, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.changes = append(n.changes, change)
	if n.refuse != nil {
		return engine.SettingsChanged{}, n.refuse
	}
	out := engine.SettingsChanged{Node: "core-1", Warnings: []config.CheckedWarning{}, TriedBy: engine.TriedByNextStart,
		Moves: []config.SettingMove{{Path: "node.max_concurrent", SettingRule: config.SettingRule{Class: config.SettingOpen}, After: 4}}}
	if !change.Check {
		out.Away = &engine.AwayNode{Node: "core-1", Reason: coord.AwayStop, State: coord.AwayStopped, By: stopper, Since: clock}
	}
	return out, nil
}

// Log is of an engine that logged why it can't run.
func (n *fakeDownNode) Log(_ context.Context, q nodelog.Query) (nodelog.Answer, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.log = append(n.log, q)
	if n.refuse != nil {
		return nodelog.Answer{}, n.refuse
	}
	return nodelog.Answer{Since: clock, Until: clock, Total: 1, Names: []nodelog.Name{}, Lines: []nodelog.Line{{At: clock,
		Level: logging.LevelError, Component: "cli", Name: "run_failed", Error: engineError}}}, nil
}

// Programs is of a machine that another program fills.
func (n *fakeDownNode) Programs(context.Context) (machine.Programs, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.refuse != nil {
		return machine.Programs{}, n.refuse
	}
	return machine.Programs{At: clock, Seconds: 2, Unseen: []machine.Unseen{machine.UnseenBoxes}, Programs: []machine.Program{
		{Name: "postgres", Of: machine.OfOther, User: "postgres", Count: 9, Since: clock}}}, nil
}

// takes has it take what it is told from here on.
func (n *fakeDownNode) takes() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refuse = nil
}

// told is what it was told so far.
func (n *fakeDownNode) told() []engine.NodeOrder {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.orders)
}

// standInFor answers for the node b describes, whose v9.9.9 engines have failed three times
// in ten minutes and which starts the next in five.
func standInFor(t *testing.T, b config.Bootstrap) *api.Boot {
	t.Helper()
	return standInTold(t, b, &fakeDownNode{})
}

// standInTold is [standInFor] that has node do what somebody tells it.
func standInTold(t *testing.T, b config.Bootstrap, node *fakeDownNode) *api.Boot {
	t.Helper()
	return standInAfter(t, b, node, 3, engineError)
}

// standInAfter is [standInTold] once tries engines have failed, the last of them at why.
func standInAfter(t *testing.T, b config.Bootstrap, node *fakeDownNode, tries int, why string) *api.Boot {
	t.Helper()
	now := time.Now()
	boot, err := api.NewStandIn(&b, "core-1", engineparent.Waiting{
		Failure: engineparent.Failure{Error: why, Version: "v9.9.9"},
		Tries:   tries, Since: now.Add(-10 * time.Minute), Next: now.Add(5 * time.Minute)}, node)
	if err != nil {
		t.Fatal(err)
	}
	return boot
}

// stopper is who stopped the node of a [stoppedNode].
const stopper = "ada@example.test"

// stoppedNode answers for the node b describes, which somebody stopped three hours ago, and has node
// do what somebody tells it.
func stoppedNode(t *testing.T, b config.Bootstrap, node *fakeDownNode) *api.Boot {
	t.Helper()
	node.stopped = &engineparent.Stopped{By: stopper, ByKind: iam.ActorHuman, OperatorID: "op-1",
		Since: time.Now().Add(-3 * time.Hour)}
	boot, err := api.NewStandIn(&b, "core-1", engineparent.Waiting{Stopped: node.stopped}, node)
	if err != nil {
		t.Fatal(err)
	}
	return boot
}

// threeListeners is an ingress node with a listener of each kind.
func threeListeners() config.Bootstrap {
	b := closedPosture()
	b.API.Port, b.API.ExternalURL = 8080, "https://crewlet.example.test"
	b.API.Public = config.APIPublic{Port: 8443}
	b.API.Artifacts = config.APIArtifacts{Port: 8090, ExternalURL: "https://artifacts.example.test"}
	return b
}

// saysSoEverywhere holds each of boot's listeners, its probes among them, to a node that is down as
// word says, for whoever asks to come back in retry seconds. /health names version, and says of what
// is down exactly what every refusal says under why.
func saysSoEverywhere(t *testing.T, boot *api.Boot, word, version, why string, says map[string]any, retry string) {
	t.Helper()
	rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/health")
	if want := map[string]any{"status": word, "node": "core-1", "version": version, why: says}; rec.Code !=
		http.StatusServiceUnavailable || !reflect.DeepEqual(body, want) {
		t.Errorf("/health = %d %v, want 503 %v", rec.Code, body, want)
	}
	rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/ready")
	if rec.Code != http.StatusServiceUnavailable || body["ready"] != false || body["reason"] != word {
		t.Errorf("/ready = %d %v, want 503 for %q", rec.Code, body, word)
	}
	routes := map[string]http.Handler{"/agents": boot.Handler(), "/webhooks/desk": boot.Public()}
	for path, listener := range routes {
		rec, body := askBoot(t, listener, http.MethodPost, path)
		if rec.Code != http.StatusServiceUnavailable || body["error"] != word || body["node"] != "core-1" ||
			!reflect.DeepEqual(body[why], says) || rec.Header().Get("Retry-After") != retry {
			t.Errorf("POST %s = %d %v (Retry-After %q), want 503 %q of core-1 for %s s", path, rec.Code, body,
				rec.Header().Get("Retry-After"), word, retry)
		}
	}
	if rec := sendTo(t, boot.Artifacts(), http.MethodGet, "/t/ticket/index.html"); rec.Code !=
		http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != retry || rec.Body.Len() != 0 {
		t.Errorf("the artifact origin = %d %q (Retry-After %q), want its own empty 503 for %s s",
			rec.Code, rec.Body, rec.Header().Get("Retry-After"), retry)
	}
}

// A NODE WHOSE ENGINE CAN'T RUN SAYS SO WHEREVER IT WOULD SERVE, and when to come back: its
// probes, a route of each listener, and the artifact origin. /health names the release that
// failed, which need not be the one that answers.
//
// Mutation: answer any of them as a starting node, or name this process's own version.
func TestANodeWhoseEngineCannotRunSaysSoWhereverItWouldServe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boot := standInFor(t, threeListeners())
		saysSoEverywhere(t, boot, api.StatusEngineFailed, "v9.9.9", "failed", map[string]any{"tries": 3.0,
			"since": "1999-12-31T23:50:00Z", "next_try": "2000-01-01T00:05:00Z"}, "300")
		// A NEXT TRY THAT IS LATE IS STILL WORTH WAITING FOR: with no Retry-After it would
		// read as a node no wait brings back.
		time.Sleep(6 * time.Minute)
		if rec, _ := askBoot(t, boot.Handler(), http.MethodGet, "/agents"); rec.Header().Get("Retry-After") != "1" {
			t.Errorf("once the next try was due, Retry-After = %q, want a second", rec.Header().Get("Retry-After"))
		}
	})
}

// SO DOES ONE THAT SOMEBODY STOPPED, however long ago that was: whoever watches it reads that it is
// down on purpose, and when it comes back is somebody's word, which a caller may ask for once a minute.
//
// Mutation: answer any of them as a starting node or as one that failed, or with no Retry-After.
func TestAStoppedNodeSaysSoWhereverItWouldServe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boot := stoppedNode(t, threeListeners(), &fakeDownNode{})
		for range 2 {
			saysSoEverywhere(t, boot, api.StatusEngineStopped, version.String(), "stopped",
				map[string]any{"since": "1999-12-31T21:00:00Z"}, "60")
			time.Sleep(20 * 24 * time.Hour)
		}
	})
}

// toldToAdminsAlone holds boot to telling secret to a token of the node's own with admin, and to
// everybody else instead in its place. /health tells neither.
func toldToAdminsAlone(t *testing.T, down func(t *testing.T, b config.Bootstrap) *api.Boot, secret, instead string) {
	t.Helper()
	b := threeListeners()
	b.API.Auth.Tokens = append(b.API.Auth.Tokens,
		config.APIToken{ID: "reader", Token: "reads-alone", Grants: []iam.Grant{iam.GrantWorklet}})
	boot := down(t, b)
	for listener, at := range map[string]struct {
		http.Handler
		path string
	}{"api.port": {boot.Handler(), "/agents"}, "api.public": {boot.Public(), "/webhooks/desk"},
		"/health": {boot.Handler(), "/health"}} {
		for bearer, admin := range map[string]bool{"secret": true, "reads-alone": false, "nobody's": false, "": false} {
			r := httptest.NewRequest(http.MethodGet, at.path, nil)
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			rec := httptest.NewRecorder()
			at.ServeHTTP(rec, r)
			told := strings.Contains(rec.Body.String(), secret)
			if want := admin && listener != "/health"; told != want {
				t.Errorf("%s told bearer %q %q: %t, want %t (%s)", listener, bearer, secret, told, want, rec.Body)
			}
			if listener != "/health" && !admin && !strings.Contains(rec.Body.String(), instead) {
				t.Errorf("%s doesn't tell bearer %q %q: %s", listener, bearer, instead, rec.Body)
			}
		}
	}
}

// WHY THE ENGINE FAILED IS TOLD TO THE NODE'S OWN ADMINS ALONE, on every listener, and
// everybody else where to find it: an error names files, addresses and what a document holds.
//
// Mutation: tell whoever asks, or any token the node knows; or put it in /health.
func TestWhyAnEngineFailedIsToldToTheNodesOwnAdminsAlone(t *testing.T) {
	t.Parallel()
	toldToAdminsAlone(t, standInFor, "store.path is not writable", "this node's log")
}

// SO IS WHO STOPPED A NODE, who may be a person: everybody else reads that somebody did.
//
// Mutation: tell whoever asks, or any token the node knows; or put it in /health.
func TestWhoStoppedANodeIsToldToItsOwnAdminsAlone(t *testing.T) {
	t.Parallel()
	toldToAdminsAlone(t, func(t *testing.T, b config.Bootstrap) *api.Boot {
		return stoppedNode(t, b, &fakeDownNode{})
	}, stopper, "Somebody stopped this node")
}

// WHAT A STAND-IN SAYS IS WHAT ITS NODE WAS TOLD LAST, and with nothing told, how it came to be down.
// The node may be told at any moment, over the fleet too, so between two answers no other is given:
// not that an engine can't run which somebody has stopped, nor the other way round.
//
// Mutation: go by what it stands in for alone, or by what it was told only where that was a start; take
// a stopped node that was just told to start for one whose engine failed.
func TestAStandInSaysWhatItsNodeWasToldLast(t *testing.T) {
	t.Parallel()
	told := make(chan struct{})
	close(told)
	by := &engineparent.Stopped{By: stopper, ByKind: iam.ActorHuman, Since: time.Now()}
	for name, tc := range map[string]struct {
		// before is who had stopped it, nil for one whose engine failed, and stays who has it stay
		// down by now. asked is closed once it was told anything.
		before, stays *engineparent.Stopped
		asked         chan struct{}
		says          string
	}{
		"its engine failed":                {says: api.StatusEngineFailed},
		"it failed, and is started":        {asked: told, says: api.StatusStarting},
		"it failed, and is stopped":        {asked: told, stays: by, says: api.StatusEngineStopped},
		"it failed, and is being stopped":  {stays: by, says: api.StatusEngineStopped},
		"it was stopped":                   {before: by, stays: by, says: api.StatusEngineStopped},
		"it was stopped, and is started":   {before: by, asked: told, says: api.StatusStarting},
		"it was stopped, and just started": {before: by, says: api.StatusStarting},
	} {
		b := threeListeners()
		boot, err := api.NewStandIn(&b, "core-1", engineparent.Waiting{Stopped: tc.before, Tries: 1},
			&fakeDownNode{asked: tc.asked, stopped: tc.stays})
		if err != nil {
			t.Fatal(err)
		}
		if _, body := askBoot(t, boot.Handler(), http.MethodGet, "/health"); body["status"] != tc.says {
			t.Errorf("%s: /health says %v, want %q", name, body, tc.says)
		}
		if _, body := askBoot(t, boot.Handler(), http.MethodGet, "/ready"); body["reason"] != tc.says {
			t.Errorf("%s: /ready says %v, want %q", name, body, tc.says)
		}
		if rec := opened(boot.Handler(), "/", "secret"); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: a person gets %d %s, want a page that says so", name, rec.Code, rec.Body)
		}
	}
}

// A NODE THAT WAS STOPPED IS STARTED AT ITS OWN ADDRESS AS WELL, which on a company's only node is the
// one place left to ask. Nothing else is done to it there, and why not is said as anywhere else.
//
// Mutation: take no order of a stopped node, or leave a refusal of its own unworded.
func TestAnAdminHasAStoppedNodeStartedAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{asked: make(chan struct{}), refuse: engine.ErrNodeStopped}
	boot := stoppedNode(t, threeListeners(), node)
	if _, body := askBoot(t, boot.Handler(), http.MethodGet, "/agents"); !strings.Contains(fmt.Sprint(body["hint"]),
		"`crewlet fleet start core-1`") {
		t.Errorf("a refusal doesn't say how to have the node started: %v", body)
	}
	rec, body := askBoot(t, boot.Handler(), http.MethodPost, "/fleet/drain/core-1?confirm=core-1")
	if rec.Code != http.StatusConflict || body["error"] != string(httpjson.CodeNodeStopped) || body["hint"] == nil {
		t.Errorf("a drain it refuses is answered %d %v, want the 409 of a node that is stopped", rec.Code, body)
	}
	node.takes()
	if rec, body = askBoot(t, boot.Handler(), http.MethodPost, "/fleet/start/core-1?confirm=core-1"); rec.Code !=
		http.StatusAccepted || body["state"] != "gone" {
		t.Errorf("a start is answered %d %v, want 202 and what the node says of itself", rec.Code, body)
	}
	if rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/health"); body["status"] != api.StatusStarting {
		t.Errorf("/health = %d %v once it was told, want a node that is starting", rec.Code, body)
	}
}

// AN ADMIN OF THE NODE'S OWN HAS ITS ENGINE STARTED AT ONCE, at the address and by the request
// that do it through another node, and is answered the same way: with what the node says of
// itself, or why it doesn't do it. Every other refusal here says how.
//
// Mutation: drop the mode, take an order that names the node once, or answer a refusal as taken.
func TestAnAdminHasAFailedNodeStartedAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{}
	boot := standInTold(t, threeListeners(), node)
	if _, body := askBoot(t, boot.Handler(), http.MethodGet, "/agents"); !strings.Contains(fmt.Sprint(body["hint"]),
		"`crewlet fleet start core-1`") {
		t.Errorf("a refusal doesn't say how to have the engine started: %v", body)
	}
	rec, body := askBoot(t, boot.Handler(), http.MethodPost, "/fleet/start/core-1")
	if rec.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeConfirmRequired) || len(node.orders) != 0 {
		t.Errorf("a start that names the node once = %d %v, and it was told %+v", rec.Code, body, node.orders)
	}

	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	rec, body = askBoot(t, boot.Handler(), http.MethodPost, "/fleet/start/core-1?confirm=core-1&mode=maintenance")
	if want := []engine.NodeOrder{{Op: engine.NodeStart, Mode: statelog.ModeMaintenance, By: by}}; !slices.Equal(node.orders, want) {
		t.Errorf("the node was told %+v, want %+v", node.orders, want)
	}
	if rec.Code != http.StatusAccepted || body["node"] != "core-1" || body["reason"] != "restart" ||
		body["state"] != "gone" || body["mode"] != "maintenance" {
		t.Errorf("the start is answered %d %v, want 202 and what the node says of itself", rec.Code, body)
	}

	node.refuse = engine.ErrNodeRestarting
	rec, body = askBoot(t, boot.Handler(), http.MethodPost, "/fleet/drain/core-1?confirm=core-1")
	if rec.Code != http.StatusConflict || body["error"] != string(httpjson.CodeNodeRestarting) || body["hint"] == "" {
		t.Errorf("a drain it refuses is answered %d %v, want the 409 of a node that restarts", rec.Code, body)
	}
}

// NOBODY ELSE TELLS IT ANYTHING, and reads no more there than on any other route; and it passes
// on no order to another node, which takes an engine. It serves nobody's order where it serves
// no traffic, nor once it is told to stop.
//
// Mutation: take any token the node knows, judge the order before who gives it, or take one for
// another node as its own; read its settings or its log to any of them, or have them change the settings.
func TestNobodyElseHasAFailedNodeStarted(t *testing.T) {
	t.Parallel()
	b := threeListeners()
	b.API.Auth.Tokens = append(b.API.Auth.Tokens,
		config.APIToken{ID: "reader", Token: "reads-alone", Grants: []iam.Grant{iam.GrantWorklet}})
	seats := threeListeners()
	seats.Node.Roles = []string{"seats"}
	node := &fakeDownNode{}
	stopping := standInTold(t, b, node)
	stopping.Stopping()
	for name, tc := range map[string]struct {
		http.Handler
		bearer, node, confirms string
		status                 int
		code                   httpjson.Code
	}{
		"a token without admin": {standInTold(t, b, node).Handler(), "reads-alone", "core-1", "?confirm=core-1",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"nobody's, unconfirmed": {standInTold(t, b, node).Handler(), "", "core-1", "",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"an admin, for another node": {standInTold(t, b, node).Handler(), "secret", "core-2", "?confirm=core-2",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"an admin, on api.public": {standInTold(t, b, node).Public(), "secret", "core-1", "?confirm=core-1",
			http.StatusNotFound, httpjson.CodeNoRoute},
		"an admin, of a node that serves no traffic": {standInTold(t, seats, node).Handler(), "secret", "core-1",
			"?confirm=core-1", http.StatusNotFound, httpjson.CodeNoRoute},
		"an admin, of a node that stops": {stopping.Handler(), "secret", "core-1", "?confirm=core-1",
			http.StatusServiceUnavailable, httpjson.CodeDraining},
	} {
		for _, r := range []*http.Request{
			httptest.NewRequest(http.MethodPost, "/fleet/start/"+tc.node+tc.confirms, nil),
			httptest.NewRequest(http.MethodGet, "/fleet/settings/"+tc.node, nil),
			httptest.NewRequest(http.MethodGet, "/fleet/log/"+tc.node, nil),
			httptest.NewRequest(http.MethodPatch, "/fleet/settings/"+tc.node+tc.confirms, strings.NewReader(`{"settings": {}}`)),
		} {
			r.Header.Set("Content-Type", "application/json")
			if tc.bearer != "" {
				r.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			rec := httptest.NewRecorder()
			tc.ServeHTTP(rec, r)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"error":"`+string(tc.code)+`"`) {
				t.Errorf("%s: %s %s answered %d %s, want %d %s", name, r.Method, r.URL, rec.Code, rec.Body, tc.status, tc.code)
			}
			if len(node.orders) != 0 || node.read != 0 || len(node.changes) != 0 || len(node.log) != 0 {
				t.Fatalf("%s: the node was told %+v, its settings were read %d times and changed by %+v, and its log was asked %+v",
					name, node.orders, node.read, node.changes, node.log)
			}
		}
	}
}

// AN ADMIN READS THE SETTINGS OF A NODE THAT IS DOWN AT ITS OWN ADDRESS, as any other node would answer them: on
// a company's only node it is the one place to ask, and what the engine failed at may be in them.
//
// Mutation: read them on a node that runs alone; answer in another shape.
func TestAnAdminReadsADownNodesSettingsAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	for name, boot := range map[string]*api.Boot{"can't run": standInFor(t, threeListeners()),
		"is stopped": stoppedNode(t, threeListeners(), &fakeDownNode{})} {
		rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/fleet/settings/core-1?defaults=false")
		refusal, _ := body["refusal"].(map[string]any)
		if rec.Code != http.StatusOK || body["node"] != "core-1" || refusal["error"] != "node_settings_managed" ||
			!reflect.DeepEqual(body["effective"], []any{}) {
			t.Errorf("a node whose engine %s answers %d %v, want what its file says", name, rec.Code, body)
		}
	}
}

// AND WHAT RUNS ON ITS MACHINE, which may be why no engine starts there: to its administrator alone, and a refusal as any
// other node's.
//
// Mutations: serve no such request; ask nobody who they are; answer a refusal with no programs.
func TestAnAdminReadsADownNodesProgramsAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{}
	boot := standInTold(t, threeListeners(), node)
	rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/fleet/programs/core-1")
	programs, _ := body["programs"].([]any)
	if rec.Code != http.StatusOK || body["node"] != "core-1" || len(programs) != 1 || !strings.Contains(fmt.Sprint(programs[0]), "postgres") ||
		!reflect.DeepEqual(body["unseen"], []any{"boxes"}) {
		t.Errorf("asked for its programs, a node that is down answers %d %v", rec.Code, body)
	}
	anonymous := httptest.NewRecorder()
	boot.Handler().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/fleet/programs/core-1", nil))
	if strings.Contains(anonymous.Body.String(), "postgres") || anonymous.Code < 400 {
		t.Errorf("whoever it doesn't know is answered %d %s", anonymous.Code, anonymous.Body)
	}
	node.refuse = errors.New("read /proc: permission denied")
	if rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/fleet/programs/core-1"); rec.Code != http.StatusServiceUnavailable ||
		body["error"] != string(httpjson.CodeNodeUnread) || !strings.Contains(fmt.Sprint(body["detail"]), "permission denied") {
		t.Errorf("a node that can't read them answers %d %v", rec.Code, body)
	}
}

// AND WHAT IT LOGGED, which is what the engine failed at: asked as any other node would be, and answered or refused the
// same way.
//
// Mutations: serve no such request; leave out what was asked; answer a refusal with no lines.
func TestAnAdminReadsADownNodesLogAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{}
	boot := standInTold(t, threeListeners(), node)
	rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/fleet/log/core-1?level=error&q=store+path&limit=5")
	lines, _ := body["lines"].([]any)
	if rec.Code != http.StatusOK || body["node"] != "core-1" || body["total"] != 1.0 || len(lines) != 1 ||
		!strings.Contains(fmt.Sprint(lines[0]), "store.path is not writable") {
		t.Errorf("asked for its log, a node that is down answers %d %v", rec.Code, body)
	}
	if want := []nodelog.Query{{Level: logging.LevelError, Words: "store path", Limit: 5}}; !slices.Equal(node.log, want) {
		t.Errorf("the node was asked %+v, want %+v", node.log, want)
	}
	if rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/fleet/log/core-1?level=debug"); rec.Code != http.StatusBadRequest ||
		body["error"] != string(httpjson.CodeBadParams) || len(node.log) != 1 {
		t.Errorf("a level that no node keeps is answered %d %v", rec.Code, body)
	}
	node.refuse = nodelog.ErrNotKept
	if rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/fleet/log/core-1"); rec.Code != http.StatusNotFound || body["reason"] != "no_log" {
		t.Errorf("a node that keeps no log answers %d %v", rec.Code, body)
	}
}

// AN ADMIN CHANGES THEM THERE AS WELL, by the request that does it through another node, and is answered the same way: what
// the engine failed at may be in them, and on a company's only node there is nobody else to ask. Whoever is an admin of the
// node's own may change what only a person does.
//
// Mutations: serve no such request; have the node make a change of a check, or judge one that it isn't confirmed for; hold
// back that who asks may change all of it, or who that is; answer a refusal as taken, or in another way.
func TestAnAdminChangesADownNodesSettingsAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{}
	boot := stoppedNode(t, threeListeners(), node)
	patch := func(query string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(http.MethodPatch, "/fleet/settings/core-1"+query, strings.NewReader(`{"settings": {"node": {"max_concurrent": 4}}}`))
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set("Content-Type", "application/merge-patch+json")
		rec := httptest.NewRecorder()
		boot.Handler().ServeHTTP(rec, r)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("a change with %q is answered %d %s (%v), want %d", query, rec.Code, rec.Body, err, status)
		}
		return answer
	}
	if body := patch("", http.StatusBadRequest); body["error"] != string(httpjson.CodeConfirmRequired) || len(node.changes) != 0 {
		t.Errorf("one that names the node once is answered %v, and the node was asked %+v", body, node.changes)
	}
	want := engine.SettingsChange{Patch: json.RawMessage(`{"node": {"max_concurrent": 4}}`), Trusted: true,
		By: iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}}
	made := want
	want.Check = true
	if body := patch("?confirm=core-1&dry_run=true", http.StatusOK); body["away"] != nil || body["changed"] != true ||
		body["tried_by"] != "next_start" {
		t.Errorf("a check is answered %v", body)
	}
	body := patch("?confirm=core-1", http.StatusAccepted)
	if away, _ := body["away"].(map[string]any); away["state"] != "stopped" || body["node"] != "core-1" || body["tried_by"] != "next_start" {
		t.Errorf("a change is answered %v, want what the node says of itself", body)
	}
	if asked := []engine.SettingsChange{want, made}; !reflect.DeepEqual(node.changes, asked) {
		t.Errorf("the node was asked %+v, want %+v", node.changes, asked)
	}
	node.refuse = &engine.SettingsRefusal{Code: engine.SettingsManaged, Tool: "ansible"}
	body = patch("?confirm=core-1", http.StatusConflict)
	if byHand, _ := body["change"].(map[string]any); body["error"] != "node_settings_managed" ||
		!strings.Contains(fmt.Sprint(byHand["give"]), "max_concurrent: 4") {
		t.Errorf("one that it refuses is answered %v, want what to change by hand", body)
	}
}

// ONCE IT WAS TOLD TO START ITS ENGINE A NODE IS STARTING, whichever way it was told, and what the
// last one failed at is no longer said: whoever waits for the node here would end at it.
//
// Mutation: go on saying that the engine failed until the listeners close.
func TestAFailedNodeToldToStartIsStarting(t *testing.T) {
	t.Parallel()
	node := &fakeDownNode{asked: make(chan struct{})}
	boot := standInTold(t, threeListeners(), node)
	close(node.asked)
	rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/health")
	if rec.Code != http.StatusServiceUnavailable || body["status"] != api.StatusStarting || body["failed"] != nil {
		t.Errorf("/health = %d %v, want a node that is starting", rec.Code, body)
	}
	if rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/ready"); body["reason"] != api.ReasonStarting {
		t.Errorf("/ready = %d %v, want %q", rec.Code, body, api.ReasonStarting)
	}
	for method, path := range map[string]string{http.MethodGet: "/fleet",
		http.MethodPost:  "/fleet/start/core-1?confirm=core-1",
		http.MethodPatch: "/fleet/settings/core-1?confirm=core-1"} {
		if rec, body = askBoot(t, boot.Handler(), method, path); rec.Code != http.StatusServiceUnavailable ||
			body["error"] != string(httpjson.CodeStarting) || rec.Header().Get("Retry-After") != "10" {
			t.Errorf("%s %s = %d %v (Retry-After %q), want a starting node's", method, path, rec.Code, body,
				rec.Header().Get("Retry-After"))
		}
	}
	if len(node.orders) != 0 || len(node.changes) != 0 {
		t.Errorf("a node that starts was told %+v, and to change %+v", node.orders, node.changes)
	}
}
