package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// engineError is what the engine of a [standInFor] failed at.
const engineError = "config: /etc/crewlet/crewlet.yaml: store.path is not writable"

// fakeFailedNode is the seam a node whose engine can't run is told through: the orders it was
// given, the refusal it answers them with, and whether it was told to restart.
type fakeFailedNode struct {
	orders []engine.NodeOrder
	refuse error
	asked  chan struct{}
}

func (n *fakeFailedNode) RestartAsked() <-chan struct{} { return n.asked }

func (n *fakeFailedNode) Order(_ context.Context, order engine.NodeOrder) (engine.AwayNode, error) {
	n.orders = append(n.orders, order)
	if n.refuse != nil {
		return engine.AwayNode{}, n.refuse
	}
	return engine.AwayNode{Node: "core-1", Reason: coord.AwayRestart, State: coord.AwayGone, Mode: string(order.Mode),
		By: order.By.Name, ByKind: order.By.Kind, OperatorID: order.By.OperatorID, Since: clock}, nil
}

// standInFor answers for the node b describes, whose v9.9.9 engines have failed three times
// in ten minutes and which starts the next in five.
func standInFor(t *testing.T, b config.Bootstrap) *api.Boot {
	t.Helper()
	return standInTold(t, b, &fakeFailedNode{})
}

// standInTold is [standInFor] that has node do what somebody tells it.
func standInTold(t *testing.T, b config.Bootstrap, node *fakeFailedNode) *api.Boot {
	t.Helper()
	now := time.Now()
	boot, err := api.NewStandIn(&b, "core-1", engineparent.Waiting{
		Failure: engineparent.Failure{Error: engineError, Version: "v9.9.9"},
		Tries:   3, Since: now.Add(-10 * time.Minute), Next: now.Add(5 * time.Minute)}, node)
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

// A NODE WHOSE ENGINE CAN'T RUN SAYS SO WHEREVER IT WOULD SERVE, and when to come back: its
// probes, a route of each listener, and the artifact origin. /health names the release that
// failed, which need not be the one that answers.
//
// Mutation: answer any of them as a starting node, or name this process's own version.
func TestANodeWhoseEngineCannotRunSaysSoWhereverItWouldServe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		boot := standInFor(t, threeListeners())
		failed := map[string]any{"tries": 3.0, "since": "1999-12-31T23:50:00Z", "next_try": "2000-01-01T00:05:00Z"}

		rec, body := askBoot(t, boot.Handler(), http.MethodGet, "/health")
		if want := map[string]any{"status": api.StatusEngineFailed, "node": "core-1", "version": "v9.9.9",
			"failed": failed}; rec.Code != http.StatusServiceUnavailable || !reflect.DeepEqual(body, want) {
			t.Errorf("/health = %d %v, want 503 %v", rec.Code, body, want)
		}
		rec, body = askBoot(t, boot.Handler(), http.MethodGet, "/ready")
		if rec.Code != http.StatusServiceUnavailable || body["ready"] != false || body["reason"] != api.ReasonEngineFailed {
			t.Errorf("/ready = %d %v, want 503 for %q", rec.Code, body, api.ReasonEngineFailed)
		}
		routes := map[string]http.Handler{"/agents": boot.Handler(), "/webhooks/github": boot.Public()}
		for path, listener := range routes {
			rec, body := askBoot(t, listener, http.MethodPost, path)
			if rec.Code != http.StatusServiceUnavailable || body["error"] != string(httpjson.CodeEngineFailed) ||
				!reflect.DeepEqual(body["failed"], failed) || rec.Header().Get("Retry-After") != "300" {
				t.Errorf("POST %s = %d %v (Retry-After %q), want 503 %q until the next try", path, rec.Code, body,
					rec.Header().Get("Retry-After"), httpjson.CodeEngineFailed)
			}
		}
		if rec := sendTo(t, boot.Artifacts(), http.MethodGet, "/t/ticket/index.html"); rec.Code !=
			http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "300" || rec.Body.Len() != 0 {
			t.Errorf("the artifact origin = %d %q (Retry-After %q), want its own empty 503 until the next try",
				rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
		// A NEXT TRY THAT IS LATE IS STILL WORTH WAITING FOR: with no Retry-After it would
		// read as a node no wait brings back.
		time.Sleep(6 * time.Minute)
		if rec, _ := askBoot(t, boot.Handler(), http.MethodGet, "/agents"); rec.Header().Get("Retry-After") != "1" {
			t.Errorf("once the next try was due, Retry-After = %q, want a second", rec.Header().Get("Retry-After"))
		}
	})
}

// WHY THE ENGINE FAILED IS TOLD TO THE NODE'S OWN ADMINS ALONE, on every listener, and
// everybody else where to find it: an error names files, addresses and what a document holds.
//
// Mutation: tell whoever asks, or any token the node knows; or put it in /health.
func TestWhyAnEngineFailedIsToldToTheNodesOwnAdminsAlone(t *testing.T) {
	t.Parallel()
	b := threeListeners()
	b.API.Auth.Tokens = append(b.API.Auth.Tokens,
		config.APIToken{ID: "reader", Token: "reads-alone", Grants: []iam.Grant{iam.GrantWorklet}})
	boot := standInFor(t, b)
	for listener, at := range map[string]struct {
		http.Handler
		path string
	}{"api.port": {boot.Handler(), "/agents"}, "api.public": {boot.Public(), "/webhooks/github"},
		"/health": {boot.Handler(), "/health"}} {
		for bearer, admin := range map[string]bool{"secret": true, "reads-alone": false, "nobody's": false, "": false} {
			r := httptest.NewRequest(http.MethodGet, at.path, nil)
			if bearer != "" {
				r.Header.Set("Authorization", "Bearer "+bearer)
			}
			rec := httptest.NewRecorder()
			at.ServeHTTP(rec, r)
			told := strings.Contains(rec.Body.String(), "store.path is not writable")
			if want := admin && listener != "/health"; told != want {
				t.Errorf("%s told bearer %q why: %t, want %t (%s)", listener, bearer, told, want, rec.Body)
			}
			if listener != "/health" && !admin && !strings.Contains(rec.Body.String(), "this node's log") {
				t.Errorf("%s doesn't tell bearer %q where to find out why: %s", listener, bearer, rec.Body)
			}
		}
	}
}

// AN ADMIN OF THE NODE'S OWN HAS ITS ENGINE STARTED AT ONCE, at the address and by the request
// that restart a node that runs, and is answered the same way: with what the node says of itself,
// or why it doesn't do it. Every other refusal here says how.
//
// Mutation: drop the mode, take an order that names the node once, or answer a refusal as taken.
func TestAnAdminHasAFailedNodeStartedAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	node := &fakeFailedNode{}
	boot := standInTold(t, threeListeners(), node)
	if _, body := askBoot(t, boot.Handler(), http.MethodGet, "/agents"); !strings.Contains(fmt.Sprint(body["hint"]),
		"`crewlet fleet restart core-1`") {
		t.Errorf("a refusal doesn't say how to have the engine started: %v", body)
	}
	rec, body := askBoot(t, boot.Handler(), http.MethodPost, "/fleet/restart/core-1")
	if rec.Code != http.StatusBadRequest || body["error"] != string(httpjson.CodeConfirmRequired) || len(node.orders) != 0 {
		t.Errorf("a restart that names the node once = %d %v, and it was told %+v", rec.Code, body, node.orders)
	}

	by := iam.Actor{Name: "token:founder", Kind: iam.ActorOperator, OperatorID: "token:founder"}
	rec, body = askBoot(t, boot.Handler(), http.MethodPost, "/fleet/restart/core-1?confirm=core-1&mode=seal")
	if want := []engine.NodeOrder{{Op: engine.NodeRestart, Mode: statelog.ModeSeal, By: by}}; !slices.Equal(node.orders, want) {
		t.Errorf("the node was told %+v, want %+v", node.orders, want)
	}
	if rec.Code != http.StatusAccepted || body["node"] != "core-1" || body["reason"] != "restart" ||
		body["state"] != "gone" || body["mode"] != "seal" {
		t.Errorf("the restart is answered %d %v, want 202 and what the node says of itself", rec.Code, body)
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
// another node as its own.
func TestNobodyElseHasAFailedNodeStarted(t *testing.T) {
	t.Parallel()
	b := threeListeners()
	b.API.Auth.Tokens = append(b.API.Auth.Tokens,
		config.APIToken{ID: "reader", Token: "reads-alone", Grants: []iam.Grant{iam.GrantWorklet}})
	seats := threeListeners()
	seats.Node.Roles = []string{"seats"}
	node := &fakeFailedNode{}
	stopping := standInTold(t, b, node)
	stopping.Stopping()
	for name, tc := range map[string]struct {
		http.Handler
		bearer, path string
		status       int
		code         httpjson.Code
	}{
		"a token without admin": {standInTold(t, b, node).Handler(), "reads-alone", "/fleet/restart/core-1?confirm=core-1",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"nobody's, unconfirmed": {standInTold(t, b, node).Handler(), "", "/fleet/restart/core-1",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"an admin, for another node": {standInTold(t, b, node).Handler(), "secret", "/fleet/restart/core-2?confirm=core-2",
			http.StatusServiceUnavailable, httpjson.CodeEngineFailed},
		"an admin, on api.public": {standInTold(t, b, node).Public(), "secret", "/fleet/restart/core-1?confirm=core-1",
			http.StatusNotFound, httpjson.CodeNoRoute},
		"an admin, of a node that serves no traffic": {standInTold(t, seats, node).Handler(), "secret",
			"/fleet/restart/core-1?confirm=core-1", http.StatusNotFound, httpjson.CodeNoRoute},
		"an admin, of a node that stops": {stopping.Handler(), "secret", "/fleet/restart/core-1?confirm=core-1",
			http.StatusServiceUnavailable, httpjson.CodeDraining},
	} {
		r := httptest.NewRequest(http.MethodPost, tc.path, nil)
		if tc.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		rec := httptest.NewRecorder()
		tc.ServeHTTP(rec, r)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"error":"`+string(tc.code)+`"`) {
			t.Errorf("%s: answered %d %s, want %d %s", name, rec.Code, rec.Body, tc.status, tc.code)
		}
		if len(node.orders) != 0 {
			t.Fatalf("%s: the node was told %+v", name, node.orders)
		}
	}
}

// ONCE IT WAS TOLD TO RESTART A NODE IS STARTING, whichever way it was told, and what its last
// engine failed at is no longer said: whoever follows the restart here would end at it.
//
// Mutation: go on saying that the engine failed until the listeners close.
func TestAFailedNodeToldToRestartIsStarting(t *testing.T) {
	t.Parallel()
	node := &fakeFailedNode{asked: make(chan struct{})}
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
		http.MethodPost: "/fleet/restart/core-1?confirm=core-1"} {
		if rec, body = askBoot(t, boot.Handler(), method, path); rec.Code != http.StatusServiceUnavailable ||
			body["error"] != string(httpjson.CodeStarting) || rec.Header().Get("Retry-After") != "10" {
			t.Errorf("%s %s = %d %v (Retry-After %q), want a starting node's", method, path, rec.Code, body,
				rec.Header().Get("Retry-After"))
		}
	}
	if len(node.orders) != 0 {
		t.Errorf("a node that starts was told %+v", node.orders)
	}
}

// A PERSON WHO OPENS A NODE THAT SERVES NOTHING GETS A PAGE that says what it is at and asks
// again by itself, and a program the refusal it can read. The page runs nothing, under a
// policy that allows its own style alone, and says no more than /health does, whoever asks.
//
// Mutation: answer a person with the JSON, or a program with the page; ask again into the
// moment the next engine takes the listener over; print the error.
func TestAPersonWhoOpensANodeThatServesNothingGetsAPage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		starting, stopping, failed := bootFor(t, threeListeners()), bootFor(t, threeListeners()),
			standInFor(t, threeListeners())
		stopping.Stopping()
		opens := func(h http.Handler, method, path, accept string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("Accept", accept)
			r.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			return rec
		}
		const browser = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
		page := func(boot *api.Boot, says, asks, retry string) {
			t.Helper()
			for path, h := range map[string]http.Handler{"/": boot.Handler(), "/webhooks/slack/oauth?code=c": boot.Public()} {
				rec := opens(h, http.MethodGet, path, browser)
				got, header := rec.Body.String(), rec.Header()
				if rec.Code != http.StatusServiceUnavailable || !strings.Contains(got, says) ||
					!strings.Contains(got, `http-equiv="refresh" content="`+asks+`"`) || !strings.Contains(got, "core-1") ||
					!strings.HasPrefix(header.Get("Content-Type"), "text/html") ||
					header.Get("Retry-After") != retry || header.Get("Cache-Control") != "no-store" {
					t.Errorf("GET %s = %d (%v)\n%s\nwant a 503 page saying %q that asks again in %s s and a Retry-After of %s",
						path, rec.Code, header, got, says, asks, retry)
				}
				styles, scripts := pagepolicy.InlineBlocks(rec.Body.Bytes())
				if len(styles) != 1 || len(scripts) != 0 || strings.Contains(got, "store.path") {
					t.Fatalf("the page holds %d styles and %d scripts, want its one style and nothing of the error:\n%s",
						len(styles), len(scripts), got)
				}
				policy := strings.Split(header.Get("Content-Security-Policy"), "; ")
				for _, want := range []string{"default-src 'none'", "script-src 'none'", "style-src " + pagepolicy.Hash(styles[0])} {
					if !slices.Contains(policy, want) {
						t.Errorf("the page is served under %q, want %q in it", policy, want)
					}
				}
			}
		}
		page(starting, "Crewlet is starting", "10", "10")
		page(stopping, "Crewlet is stopping on this server", "30", "30")
		page(failed, "failed 3 times. The next try is in 5 minutes", "10", "300")
		time.Sleep(4*time.Minute + 55*time.Second)
		page(failed, "The next try is in 5 seconds", "15", "5")

		for _, program := range []*httptest.ResponseRecorder{
			opens(failed.Handler(), http.MethodGet, "/agents", "application/json"),
			opens(failed.Handler(), http.MethodGet, "/agents", "*/*"),
			opens(failed.Handler(), http.MethodPost, "/agents", browser),
			opens(failed.Handler(), http.MethodGet, "/health", browser),
		} {
			if got := program.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
				t.Errorf("a program got %q: %s", got, program.Body)
			}
		}
	})
}
