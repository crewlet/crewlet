package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/llmapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A draining node keeps its listener for its probes and its reads, and refuses
// every request that would start work. These cases pin both halves of that
// against one app whose runtime can be told it is draining, because a gate
// that refused everything would pass the refusal half and a gate that refused
// nothing would pass the other.

// drainingApp is an authenticated, configured node with the webhook edge
// mounted on a real queue, draining or not.
func drainingApp(t *testing.T, draining bool) *api.App {
	t.Helper()
	return drainingAppOn(t, &fakeRuntime{state: api.RuntimeState{
		ShuttingDown: draining, Posture: "serve",
	}})
}

// drainingAppOn is [drainingApp] beside a runtime of the case's own, for a case
// that decides when the drain begins.
func drainingAppOn(t *testing.T, rt api.NodeRuntime) *api.App {
	t.Helper()
	b := closedPosture()
	b.API.Auth.AllowedOrigins = []string{"https://ops.example.com"}
	// One with an address of the company's and one for each agent.
	desk, err := module.Parse([]byte(moduletest.Apps()))
	if err != nil {
		t.Fatal(err)
	}
	a := newApp(t, api.Options{
		Bootstrap: &b,
		Runtime:   rt,
		Inbound: api.Inbound{
			Publisher: memory.New(),
			Modules: webhooks.Modules{
				Definition: func(connection string) (*module.Definition, bool) { return desk, connection == "desk" },
				Place:      func(context.Context, string, string, string) (string, bool, error) { return "", false, nil },
				Keep:       func(context.Context, string, string, string, string) (bool, error) { return false, nil },
				Address:    func(connection, _ string) string { return "https://crewlet.example.com/webhooks/" + connection },
			},
		},
		// A FAKE OF GITLET WHOSE EVERY HANDLER ANSWERS `served`, on a node of
		// every role: so a git request the gate lets through reaches a
		// handler, and one it refuses is told from a route that is absent.
		Code:    fixedCode{git: fakeGitRoutes{}, reads: &fakeCodeReads{}},
		Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Company: active(t)},
	})
	return a
}

// send runs one authenticated request.
func send(t *testing.T, a *api.App, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)
	return rec
}

// refusedForDraining reports whether a response is the drain gate's refusal:
// the API's JSON, or — on a git route — the text/plain form git prints.
func refusedForDraining(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable {
		return false
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		return strings.HasPrefix(rec.Body.String(), "this node is draining")
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		return false
	}
	return body["error"] == string(httpjson.CodeDraining)
}

// startsWork is every kind of request the gate refuses, one of each route
// family: the webhook edge, config and credential writes, the setup pass,
// deployment controls, file bytes, operator writes and MCP, a new fetch's
// advertisement, a push, and a verify of the git cache, which may rebuild it.
//
// WHETHER THE FIXTURE MOUNTS THE ROUTE IS DECLARED: the gate runs BEFORE the
// mux and refuses on path and method alone, so an entry naming a path nothing
// serves would look like one that works.
// [TestNothingIsRefusedForDrainingBeforeADrain] holds it in BOTH directions.
// [drainingApp] has no store, coordination store or company, so the surfaces
// needing one (/config, /secrets, /setup, tracker, knowledge base and object
// writes, /operator/*) are unmounted; its git routes and the verify are mounted.
var startsWork = []struct {
	method, path string
	mounted      bool
}{
	{http.MethodPost, "/webhooks/desk", true},
	{http.MethodPost, "/webhooks/desk/ceo", true},
	{http.MethodGet, "/webhooks/desk?challenge=c", true},
	{http.MethodGet, "/webhooks/mcp-oauth?code=c", true},
	{http.MethodGet, "/trips/desk?code=c&state=s", false},
	{http.MethodGet, "/trips/desk/go?state=s", false},
	{http.MethodPut, "/config", false},
	{http.MethodPatch, "/config", false},
	{http.MethodPost, "/config/reload", false},
	{http.MethodPost, "/config/revisions/r1/revert", false},
	{http.MethodPut, "/secrets/GITHUB_TOKEN", false},
	{http.MethodDelete, "/secrets/GITHUB_TOKEN", false},
	{http.MethodPost, "/setup/integrations/github/provision", false},
	{http.MethodPost, "/backup", true},
	{http.MethodPost, "/worklet/retention/ack", true},
	{http.MethodPost, "/fleet/broker/remove-peer/abcdefgh", true},
	{http.MethodPatch, "/fleet/settings", true},
	// UNCONFIRMED, so a serving node's handler answers it 400 rather than the
	// 404 its feeds holding nothing would give a confirmed one — which this
	// declaration's other half reads as a route that is not mounted.
	{http.MethodPost, "/feeds/dead-letters/41/discard", true},
	{http.MethodPut, "/worklet/files/ENG/report.md", false},
	{http.MethodDelete, "/worklet/files/ENG/report.md", false},
	{http.MethodPost, "/worklet/items/ENG-1/purge", false},
	{http.MethodPatch, "/worklet/items/ENG-1", false},
	{http.MethodPost, "/doclet/pages/p-1/restore", false},
	{http.MethodPost, "/operator/mcp", false},
	{http.MethodPost, "/operator/act/create_work_item", false},
	{http.MethodGet, "/git/r.git/info/refs?service=git-upload-pack", true},
	{http.MethodGet, "/git/r.git/info/refs?service=git-receive-pack", true},
	{http.MethodPost, "/git/r.git/git-receive-pack", true},
	{http.MethodPost, "/gitlet/repos/web/verify", true},
}

func TestADrainRefusesEveryRequestThatWouldStartWork(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)
	for _, req := range startsWork {
		rec := send(t, a, req.method, req.path)
		if !refusedForDraining(t, rec) {
			t.Errorf("%s %s answered %d %s during a drain, want the draining 503",
				req.method, req.path, rec.Code, rec.Body.String())
			continue
		}
		// A RETRY HINT, because the refusal is the one failure here that
		// is certain to pass: the caller belongs on another node.
		want := strconv.Itoa(int(api.DrainRetryAfter.Seconds()))
		if got := rec.Header().Get("Retry-After"); got != want {
			t.Errorf("%s %s: Retry-After = %q, want %q", req.method, req.path, got, want)
		}
	}
}

// A NODE TOLD TO DRAIN CAN BE TOLD TO COME BACK, OR TO GO: it stays drained until somebody
// restarts it, so the orders are served, another node's among them, and the sign-in and the
// recent proof one asks for. The one such node of a company could only be brought back from
// its machine otherwise, and many a node is drained to be taken out.
//
// Mutation: drop any of them from the gate.
func TestADrainedNodeTakesWhatBringsItBack(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)
	for path, status := range map[string]int{"/fleet/restart/node-a?confirm=node-a": http.StatusAccepted,
		"/fleet/drain/node-a?confirm=node-a&now=true": http.StatusAccepted, "/fleet/start/node-b?confirm=node-b": http.StatusAccepted,
		"/fleet/settings/node-b/keep": http.StatusOK, "/fleet/remove/node-a?dry_run=true": http.StatusOK,
		"/fleet/remove/node-a?confirm=node-a": http.StatusAccepted, "/fleet/readmit/node-b?confirm=node-b": http.StatusAccepted,
		"/fleet/growth?with=node-b,node-c&now=true&confirm=" + config.DefaultNodeID: http.StatusAccepted} {
		if rec := send(t, a, http.MethodPost, path); rec.Code != status {
			t.Errorf("POST %s answered %d %s on a drained node, want the order taken", path, rec.Code, rec.Body)
		}
	}
	if rec := send(t, a, http.MethodDelete, "/fleet/growth"); rec.Code != http.StatusAccepted {
		t.Errorf("DELETE /fleet/growth answered %d %s on a drained node, and the company's one server drains on its way", rec.Code, rec.Body)
	}
	for _, path := range []string{"/auth/login", "/auth/step-up", "/auth/oidc/start"} {
		if rec := send(t, a, http.MethodPost, path); refusedForDraining(t, rec) {
			t.Errorf("POST %s was refused for draining, and an order asks for a recent proof", path)
		}
	}
}

// A DRAINING NODE STILL STOPS EMAIL: the stop starts nothing, a company of one node has no
// other to ask for as long as the drain lasts, and what waits to go out would leave as soon
// as the engine is back. It lifts no stop, which another node or a later moment can.
//
// Mutation: refuse the stop as every other write, or serve the lift with it.
func TestADrainingNodeStillStopsEmail(t *testing.T) {
	t.Parallel()
	fleet := coordmemory.NewFleet()
	a := drainingAppOn(t, &fakeRuntime{state: api.RuntimeState{ShuttingDown: true, Posture: "serve"}, emailStops: fleet})
	ask := func(method, body, ifMatch string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/email/stop", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer secret")
		r.Header.Set("If-Match", ifMatch)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, r)
		return rec
	}
	stopped := ask(http.MethodPut, `{"reason": "a customer complained"}`, "")
	stop, stands, err := fleet.EmailStop(t.Context())
	if stopped.Code != http.StatusOK || err != nil || !stands || stop.Reason != "a customer complained" {
		t.Fatalf("a draining node answered the stop %d %s and holds %+v (%t, %v), want it taken", stopped.Code, stopped.Body, stop, stands, err)
	}
	if lifted := ask(http.MethodDelete, "", stopped.Header().Get("ETag")); !refusedForDraining(t, lifted) {
		t.Errorf("a draining node answered the lift %d %s, want it refused", lifted.Code, lifted.Body)
	}
}

// A QUESTION THAT IS ASKED IN A BODY IS A READ, and a draining node answers it: whoever stops the
// email of a company of one node looks there for what waits to go out. An erase isn't one.
//
// Mutation: take every POST for a write.
func TestADrainingNodeStillAnswersAQuestionInABody(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)
	if list := send(t, a, http.MethodPost, "/email/messages/search"); list.Code != http.StatusOK {
		t.Errorf("a draining node answered the list of emails %d %s, want it served", list.Code, list.Body)
	}
	if erase := send(t, a, http.MethodPost, "/email/erase"); !refusedForDraining(t, erase) {
		t.Errorf("a draining node answered an erase %d %s, want it refused", erase.Code, erase.Body)
	}
}

func TestNothingIsRefusedForDrainingBeforeADrain(t *testing.T) {
	t.Parallel()
	// The counterfactual. Nothing above is refused for draining on a node
	// that is not draining: the gate is the drain's, and a gate shut all
	// the time would pass the case above.
	//
	// And the declaration is held in both directions, so neither half of
	// that can go quiet. A route this fixture mounts must reach its handler
	// — whatever the handler then says — because an entry that silently
	// started answering 404 would pass this case and the refusal case
	// alike, the gate being middleware that never consults the mux. An
	// entry declared unmounted must still be unmounted, so a fixture that
	// grows a surface cannot leave a stale `false` behind saying the route
	// is untested when it is not.
	a := drainingApp(t, false)
	for _, req := range startsWork {
		rec := send(t, a, req.method, req.path)
		if refusedForDraining(t, rec) {
			t.Errorf("%s %s was refused for draining on a node that is not draining",
				req.method, req.path)
			continue
		}
		switch routed := rec.Code != http.StatusNotFound; {
		case req.mounted && !routed:
			t.Errorf("%s %s answered 404 on a serving node: this entry is "+
				"declared mounted, so either the route moved or the fixture "+
				"stopped mounting it, and the refusal case would not notice "+
				"either", req.method, req.path)
		case !req.mounted && routed:
			t.Errorf("%s %s now reaches a handler (%d): flip its `mounted` to "+
				"true, so this case starts holding the route rather than "+
				"reporting it untested", req.method, req.path, rec.Code)
		}
	}
}

// A DRAINING NODE FINISHES A FETCH AND BEGINS NO GIT WORK. A fetch's
// advertisement is refused, where every new fetch starts; the upload-pack RPC
// is served, continuing a fetch begun here or on a peer. A push is refused at
// every request, the GET included, because that is where git prints the reason
// (on the POST only `RPC failed; HTTP 503`). Refusals are text/plain, since git
// prints the API's JSON as nothing. A coding box's git is drained by the same
// rules; a download is new work, refused in its own words.
//
// Mutation: serve a download as a read through a drain.
func TestADrainingNodeFinishesAFetchAndBeginsNoGitWork(t *testing.T) {
	t.Parallel()
	continues := []struct{ method, path string }{
		{http.MethodPost, "/git/r.git/git-upload-pack"},
		{http.MethodPost, "/box/git/r.git/git-upload-pack"},
	}
	begins := []struct{ method, path string }{
		// A fetch's advertisement, however it asks.
		{http.MethodGet, "/git/r.git/info/refs?service=git-upload-pack"},
		{http.MethodGet, "/git/r.git/info/refs"},
		{http.MethodHead, "/git/r.git/info/refs?service=git-upload-pack"},
		// Every request of a push.
		{http.MethodGet, "/git/r.git/info/refs?service=git-receive-pack"},
		{http.MethodPost, "/git/r.git/git-receive-pack"},
		// A coding box's advertisement and push.
		{http.MethodGet, "/box/git/r.git/info/refs?service=git-upload-pack"},
		{http.MethodPost, "/box/git/r.git/git-receive-pack"},
		// A download of a file and of a commit's ZIP.
		{http.MethodGet, "/git/r/-/raw?rev=" + strings.Repeat("a", 40) + "&path=a"},
		{http.MethodGet, "/git/r/-/archive.zip?rev=" + strings.Repeat("a", 40)},
	}
	for _, draining := range []bool{true, false} {
		a := drainingApp(t, draining)
		for _, req := range continues {
			// Past the gate, to Gitlet behind it, which answers
			// every request it is handed.
			rec := send(t, a, req.method, req.path)
			if refusedForDraining(t, rec) || rec.Code != http.StatusOK {
				t.Errorf("draining=%v: %s %s answered %d %q, want it past the gate",
					draining, req.method, req.path, rec.Code, rec.Body.String())
			}
		}
		for _, req := range begins {
			rec := send(t, a, req.method, req.path)
			if !draining {
				if refusedForDraining(t, rec) || rec.Code != http.StatusOK {
					t.Errorf("%s %s answered %d %q on a node that is not draining, want it past the gate",
						req.method, req.path, rec.Code, rec.Body.String())
				}
				continue
			}
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s answered %d during a drain, want 503", req.method, req.path, rec.Code)
				continue
			}
			if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Errorf("%s %s refused as %q: git prints a refusal only when it is text/plain",
					req.method, req.path, got)
			}
			want := strconv.Itoa(int(api.DrainRetryAfter.Seconds()))
			if got := rec.Header().Get("Retry-After"); got != want {
				t.Errorf("%s %s: Retry-After = %q, want %q", req.method, req.path, got, want)
			}
			what := "fetch or push"
			if strings.Contains(req.path, "/-/") {
				what = "download"
			}
			sentence := "this node is draining and begins no new " + what + ": " +
				"retry in 30 s, against another node or once it has restarted\n"
			if got := rec.Body.String(); got != sentence {
				t.Errorf("%s %s said %q, want %q", req.method, req.path, got, sentence)
			}
		}
	}
}

// holdThroughGate sends one request through a's drain gate into a handler that
// holds it until the returned release is called, and returns once the handler
// holds it — or, for a request the gate refuses, once the refusal is written.
// ended is closed when the request has been answered.
func holdThroughGate(t *testing.T, a *api.App, method, path string) (release func(), ended <-chan struct{}) {
	t.Helper()
	held, let := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	h := a.ThroughDrainGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(held)
		<-let
	}))
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}()
	select {
	case <-held:
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s %s never reached the handler", method, path)
	}
	var once sync.Once
	release = func() { once.Do(func() { close(let) }) }
	t.Cleanup(release)
	return release, done
}

// drainGit runs a.DrainGit on its own goroutine and hands back its answer.
func drainGit(ctx context.Context, a *api.App) <-chan error {
	out := make(chan error, 1)
	go func() { out <- a.DrainGit(ctx) }()
	return out
}

// A DRAIN FINISHES THE GIT REQUESTS IT IS SERVING. A clone or a push cut by the
// listener's close is not resumed: git begins it again, from nothing, on a
// peer, and the fleet pays its pack, its transfer slot and its sync from the
// object store twice, at every rolling restart. So the node's shutdown waits,
// once the turns are done, for every git request it is serving — a fetch
// continued during the drain, and a push or a fetch begun before it — and
// then for the quiet an exchange's next request would break.
func TestADrainFinishesTheGitRequestsItIsServing(t *testing.T) {
	t.Parallel()
	const gap = 100 * time.Millisecond
	for _, tc := range []struct {
		name         string
		draining     bool
		method, path string
	}{
		// The RPC a draining node goes on serving.
		{"a fetch continued during the drain", true, http.MethodPost, "/git/r.git/git-upload-pack"},
		// What was running when the drain began, a push included: it
		// passed the gate before the gate refused pushes.
		{"a push begun before the drain", false, http.MethodPost, "/git/r.git/git-receive-pack"},
		{"a clone's advertisement begun before the drain", false, http.MethodGet,
			"/git/r.git/info/refs?service=git-upload-pack"},
		{"a download begun before the drain", false, http.MethodGet,
			"/git/r/-/archive.zip?rev=" + strings.Repeat("a", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := drainingApp(t, tc.draining)
			api.SetGitExchangeGap(a, gap)
			release, ended := holdThroughGate(t, a, tc.method, tc.path)
			drained := drainGit(t.Context(), a)

			// Held: the drain waits however long the request takes.
			select {
			case err := <-drained:
				t.Fatalf("the drain ended (%v) while %s %s was still being served",
					err, tc.method, tc.path)
			case <-time.After(5 * gap):
			}

			released := time.Now()
			release()
			<-ended
			select {
			case err := <-drained:
				if err != nil {
					t.Fatalf("the drain gave up: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the drain never ended after the last git request did")
			}
			// AND THEN THE QUIET: an exchange's next request follows
			// the last answer by a round trip, so the drain listens a
			// gap longer before it lets the listener close under one.
			if waited := time.Since(released); waited < gap {
				t.Errorf("the drain ended %v after the last git request, inside the %v an "+
					"exchange's next request is waited for", waited, gap)
			}
		})
	}
}

// THE NEXT REQUEST OF AN EXCHANGE KEEPS THE DRAIN WAITING. Between two requests
// of one fetch the node serves nothing of it — v2's ls-refs and then fetch,
// v0's negotiation one round a POST — so a drain that ended the instant
// nothing was running would close the listener under a fetch half done.
func TestADrainWaitsForAnExchangesNextRequest(t *testing.T) {
	t.Parallel()
	// Room for the scheduler: the case starts the second request at once,
	// and a gap it could miss would fail the case rather than the code.
	const gap = 2 * time.Second
	a := drainingApp(t, true)
	api.SetGitExchangeGap(a, gap)

	releaseFirst, firstEnded := holdThroughGate(t, a, http.MethodPost, "/git/r.git/git-upload-pack")
	drained := drainGit(t.Context(), a)
	releaseFirst()
	<-firstEnded
	// The exchange's next round, inside the gap.
	releaseNext, nextEnded := holdThroughGate(t, a, http.MethodPost, "/git/r.git/git-upload-pack")

	select {
	case err := <-drained:
		t.Fatalf("the drain ended (%v) under an exchange's next request", err)
	case <-time.After(gap + gap/2):
	}
	released := time.Now()
	releaseNext()
	<-nextEnded
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("the drain gave up: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the drain never ended after the exchange's last request did")
	}
	if waited := time.Since(released); waited < gap {
		t.Errorf("the drain ended %v after the exchange's last request, inside its %v gap", waited, gap)
	}
}

// A NODE SERVING NO GIT HAS NONE TO FINISH. The wait is for git requests the gate
// let through: one it refused started nothing, and every other request — a
// dashboard's socket, an executor's bridge session — is the listener's to
// end, so none of them holds the shutdown here.
func TestADrainHasNoGitToFinishOnANodeServingNone(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)
	// Long enough that a wait for it is a failure rather than a delay.
	api.SetGitExchangeGap(a, time.Hour)

	// Refused by the drain: started nothing, so it is nothing to wait for.
	_, refused := holdThroughGate(t, a, http.MethodPost, "/git/r.git/git-receive-pack")
	<-refused
	// Served and held, but no git request.
	holdThroughGate(t, a, http.MethodPost, "/mcp/run-token")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := <-drainGit(ctx, a); err != nil {
		t.Errorf("the drain waited for something on a node serving no git: %v", err)
	}
}

// THE WAIT IS THE CALLER'S TO BOUND. Like the turns', it has no deadline of its
// own — the supervisor's kill grace or a second interrupt is the bound — so it
// ends when its context does, and says so.
func TestADrainOfGitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)
	holdThroughGate(t, a, http.MethodPost, "/git/r.git/git-upload-pack")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	select {
	case err := <-drainGit(ctx, a):
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the drain answered %v when its context ended, want the context's error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the drain did not end with its context")
	}
}

// drainsWhileAsked is a node whose drain begins WHILE A REQUEST IS ASKING
// whether it has: the first answer is "not draining", and before that answer
// is returned the drain begins — every later read says so — and during runs,
// standing for everything the shutdown does next: the turns' drain, then the
// git wait ([api.App.DrainGit]).
type drainsWhileAsked struct {
	fakeRuntime
	begun  atomic.Bool
	once   sync.Once
	during func()
}

func (d *drainsWhileAsked) ShuttingDown() bool {
	answer := d.begun.Load()
	d.once.Do(func() {
		d.begun.Store(true)
		d.during()
	})
	return answer
}

// Snapshot answers the same fact ShuttingDown does, as [fakeRuntime]'s does.
func (d *drainsWhileAsked) Snapshot(ctx context.Context) api.RuntimeState {
	s := d.fakeRuntime.Snapshot(ctx)
	s.ShuttingDown = d.begun.Load()
	return s
}

// A GIT REQUEST THE GATE LETS THROUGH IS ONE THE DRAIN WAITS FOR, however the
// two interleave. The most hostile interleaving is the whole of a drain falling
// in the instant after a push has been told the node is not draining: the turns
// finish and the git wait looks before the push takes its next step. Counted
// only after that answer, the push was invisible to the look, so the wait found
// nothing running and ended, and the listener closed under a push the gate had
// let through. The gate counts a git request BEFORE it asks, so whichever comes
// first, the wait sees it or the gate sees the drain.
func TestAGitRequestTheGateLetsThroughIsOneTheDrainWaitsFor(t *testing.T) {
	t.Parallel()
	rt := &drainsWhileAsked{fakeRuntime: fakeRuntime{state: api.RuntimeState{Posture: "serve"}}}
	a := drainingAppOn(t, rt)
	var waited error
	rt.during = func() {
		// Short, because a wait that saw the push waits until the push
		// has been answered, which is after this returns.
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		waited = a.DrainGit(ctx)
	}
	served := false
	h := a.ThroughDrainGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/git/r.git/git-receive-pack", nil))

	if !served {
		t.Fatal("the push was refused, though the node was not draining when it asked")
	}
	if !errors.Is(waited, context.DeadlineExceeded) {
		t.Errorf("the drain's git wait answered %v with a push it had let through still to be "+
			"served, want it still waiting when its context ended", waited)
	}
}

func TestADrainingNodeStillServesItsProbesAndItsReads(t *testing.T) {
	t.Parallel()
	a := drainingApp(t, true)

	// Liveness stays 200, which is the whole reason the listener outlives
	// the drain: an orchestrator that could not reach it would kill the
	// node in the middle of the turns the drain exists to finish.
	if rec := send(t, a, http.MethodGet, "/health"); rec.Code != http.StatusOK {
		t.Errorf("/health answered %d during a drain, want 200", rec.Code)
	} else if !strings.Contains(rec.Body.String(), api.StatusShuttingDown) {
		t.Errorf("/health does not say the node is shutting down: %s", rec.Body.String())
	}

	// Readiness answers from its own handler, with the reason, rather than
	// from the gate: it is a read, and its 503 is the one that steers
	// traffic.
	rec := send(t, a, http.MethodGet, "/ready")
	var ready map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &ready)
	if rec.Code != http.StatusServiceUnavailable || ready["reason"] != api.ReasonDraining {
		t.Errorf("/ready answered %d %v during a drain, want 503 naming the drain",
			rec.Code, ready)
	}

	// Every other read keeps answering, which is how an operator watches
	// the drain: the dashboard, the REST reads (the code reads and the
	// wake feeds' dead letters among them) and the query surface.
	for _, path := range []string{"/agents", "/org", "/dashboard", "/query/viewer", "/gitlet/repos",
		"/feeds/dead-letters", "/fleet/time"} {
		if rec := send(t, a, http.MethodGet, path); rec.Code != http.StatusOK {
			t.Errorf("GET %s answered %d during a drain, want 200", path, rec.Code)
		}
	}
	// And the reads of a guarded surface, and a preflight, are reads too —
	// a verification's outcome among them, which an operator who began one
	// before the drain reads while the node drains.
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/config"},
		{http.MethodOptions, "/config"},
		{http.MethodGet, "/gitlet/repos/web/verify/0190d2f2-0000-7000-8000-000000000000"},
	} {
		if rec := send(t, a, req.method, req.path); refusedForDraining(t, rec) {
			t.Errorf("%s %s was refused for draining, and it starts nothing",
				req.method, req.path)
		}
	}
}

// drainsOnCue is a node that begins to drain when a case begins it, and
// whose seats' holders play every batch ([playsEveryBatch]).
type drainsOnCue struct {
	fakeRuntime
	begun atomic.Bool
}

func (d *drainsOnCue) ShuttingDown() bool { return d.begun.Load() }

// Snapshot answers the same fact ShuttingDown does, as [fakeRuntime]'s does.
func (d *drainsOnCue) Snapshot(ctx context.Context) api.RuntimeState {
	s := d.fakeRuntime.Snapshot(ctx)
	s.ShuttingDown = d.begun.Load()
	return s
}

func (d *drainsOnCue) BrowserInputs() browserapi.Inputs { return playsEveryBatch{} }

// playsEveryBatch is a seat's holder that plays every batch whole and is
// heard carrying out no hand-back, which the node serving the person then
// ends itself.
type playsEveryBatch struct{}

func (playsEveryBatch) Ask(_ context.Context, in control.Input) (control.InputHeard, error) {
	if in.Batch == nil {
		return control.InputHeard{}, nil
	}
	return control.InputHeard{Holder: "node-b:incarnation", Node: "node-b", Answered: true,
		Result: control.InputApplied, Played: control.Played{Applied: len(in.Batch.Events)}}, nil
}

// hold is a person's hold on the browser of a run's job, through one app:
// the node, its store and its audit, and the take and its epoch once taken.
type hold struct {
	fx    *assistApp
	node  *drainsOnCue
	store *coordmemory.Backend
	audit *recordedAudit
	run   sandbox.PendingRun
	take  uuid.UUID
	epoch int64
}

// holdable is an app on a node not yet draining, serving one administrator
// signed in through their own session and one running job whose browser they
// may take.
func holdable(t *testing.T) *hold {
	t.Helper()
	h := &hold{node: &drainsOnCue{fakeRuntime: fakeRuntime{state: api.RuntimeState{Posture: "serve"},
		browsers: takableBrowsers{}}}, store: coordmemory.New(), audit: &recordedAudit{}, take: uuid.New(),
		run: sandbox.PendingRun{TurnID: uuid.NewString(), LaunchID: uuid.NewString(), AgentHandle: "swe",
			AgentID: uuid.NewString(), Status: sandbox.StatusRunning}}
	h.node.controls = anchoredControls{BrowserControls: h.store}
	h.fx = newAssistAppWith(t, []iam.Grant{iam.GrantAdmin}, func(opts *api.Options) {
		opts.Runtime, opts.Sources.Sandbox, opts.Audit = h.node, oneExecutor{run: h.run}, h.audit
	})
	return h
}

// held is [holdable] with the person's take of the job's browser, made there.
func held(t *testing.T) *hold {
	t.Helper()
	h := holdable(t)
	rec := h.send(t, http.MethodPut, "control", map[string]any{"launch_id": h.run.LaunchID, "take": h.take})
	var taken map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &taken); err != nil || rec.Code != http.StatusAccepted {
		t.Fatalf("the take answered %d %s, want it taken", rec.Code, rec.Body)
	}
	h.epoch = int64(taken["epoch"].(float64))
	return h
}

// send is one of the person's requests to the browser of the hold's run, at
// the browser's route tail names, body sent as JSON where one is given.
func (h *hold) send(t *testing.T, method, tail string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	return h.sendTo(method, "/executors/"+h.run.TurnID+"/browser/"+tail, raw)
}

// sendTo is a request of the person's to path, from the dashboard's origin.
func (h *hold) sendTo(method, path string, raw []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.AddCookie(h.fx.cookie)
	r.Header.Set("Origin", h.fx.b.API.ExternalURL)
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.fx.app.ServeHTTP(rec, r)
	return rec
}

// tenure is the hold as the store keeps it.
func (h *hold) tenure(t *testing.T) (coord.BrowserControlTenure, bool) {
	t.Helper()
	c, _, err := h.store.BrowserControl(t.Context(), uuid.MustParse(h.run.LaunchID))
	if err != nil {
		t.Fatal(err)
	}
	return c.Of(h.epoch)
}

// A DRAINING NODE GOES ON SERVING A HOLD TAKEN BEFORE THE DRAIN. A person's
// hold on a seat's browser continues work begun before the drain and starts
// no turn, as an executor's bridge does, and refused it would lapse within
// its 30 s unrenewed, the Retry-After a refusal names. So its renewal, a
// batch of its input, its hand-back and its release each reach their handler
// through the drain, answered as on a node that is not draining, and so does
// its take asked again, its answer lost, which is how its caller learns the
// epoch it renews by.
//
// Mutations, each red: drop the drain gate's case for the control's requests,
// and each is refused 503 draining; refuse every take on a draining node, and
// the take asked again is.
func TestADrainingNodeGoesOnServingAHoldTakenBeforeTheDrain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, method string
		tail         func(*hold) string
		body         func(*hold) any
		status       int
		answer       map[string]any
		ended        coord.BrowserControlEnd
	}{
		{"renewed", http.MethodPut, func(*hold) string { return "control" }, func(h *hold) any {
			return map[string]any{"launch_id": h.run.LaunchID, "take": h.take, "epoch": h.epoch}
		}, http.StatusOK, map[string]any{"epoch": float64(1)}, ""},
		{"taken again", http.MethodPut, func(*hold) string { return "control" }, func(h *hold) any {
			return map[string]any{"launch_id": h.run.LaunchID, "take": h.take}
		}, http.StatusAccepted, map[string]any{"epoch": float64(1), "phase": "taking", "ttl_ms": float64(30000),
			"renew_every_ms": float64(10000), "arm_limit_ms": float64(90000), "idle_limit_ms": float64(300000),
			"idle_warn_ms": float64(240000)}, ""},
		{"acted in", http.MethodPost, func(*hold) string { return "input" }, func(h *hold) any {
			return map[string]any{"launch_id": h.run.LaunchID, "take": h.take, "epoch": h.epoch, "seq": 1,
				"boot": "00000000000000c1", "events": []map[string]any{{"kind": "copy"}}}
		}, http.StatusOK, map[string]any{"result": "applied", "applied": float64(1), "copied_cut": false}, ""},
		{"handed back", http.MethodPost, func(*hold) string { return "control/hand-back" }, func(h *hold) any {
			return map[string]any{"launch_id": h.run.LaunchID, "take": h.take, "epoch": h.epoch,
				"result": "done", "note": "Approved."}
		}, http.StatusOK, map[string]any{"note": "undelivered"}, coord.ControlHandedBack},
		{"let go", http.MethodDelete, func(h *hold) string {
			return "control?launch_id=" + h.run.LaunchID + "&epoch=" + strconv.FormatInt(h.epoch, 10) +
				"&take=" + h.take.String()
		}, func(*hold) any { return nil }, http.StatusNoContent, nil, coord.ControlReleased},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := held(t)
			h.node.begun.Store(true)
			rec := h.send(t, c.method, c.tail(h), c.body(h))
			var answer map[string]any
			if rec.Body.Len() > 0 {
				_ = json.Unmarshal(rec.Body.Bytes(), &answer)
			}
			if refusedForDraining(t, rec) || rec.Code != c.status || !maps.Equal(answer, c.answer) {
				t.Fatalf("answered %d %s during the drain, want %d %v", rec.Code, rec.Body, c.status, c.answer)
			}
			if tenure, ok := h.tenure(t); !ok || tenure.EndedBy != c.ended {
				t.Errorf("the store holds the hold %+v, want it ended %q", tenure, c.ended)
			}
		})
	}
}

// A DRAINING NODE TAKES NO NEW HOLD. A take is new work, served on the route a
// hold's renewal shares and told from it only by its body, so its handler
// refuses it as the drain gate refuses every other write: the gate's own
// refusal, its status, code, Retry-After, detail and hint, before anything is
// taken or recorded.
//
// Mutation: drop the take's question to the node's drain, and it is taken.
func TestADrainingNodeTakesNoNewHold(t *testing.T) {
	t.Parallel()
	h := holdable(t)
	h.node.begun.Store(true)
	take := h.send(t, http.MethodPut, "control", map[string]any{"launch_id": h.run.LaunchID, "take": h.take})
	gate := h.sendTo(http.MethodPost, "/backup", []byte("{}"))
	if !refusedForDraining(t, gate) {
		t.Fatalf("POST /backup answered %d %s during the drain, want the gate's refusal", gate.Code, gate.Body)
	}
	if want := strconv.Itoa(int(api.DrainRetryAfter.Seconds())); !refusedForDraining(t, take) ||
		take.Header().Get("Retry-After") != want || take.Body.String() != gate.Body.String() {
		t.Fatalf("a take during the drain answered %d %s, Retry-After %q; want the gate's own refusal, %s, "+
			"Retry-After %q", take.Code, take.Body, take.Header().Get("Retry-After"), gate.Body, want)
	}
	if c, found, err := h.store.BrowserControl(t.Context(), uuid.MustParse(h.run.LaunchID)); err != nil || found {
		t.Errorf("the store holds %+v (%v) for the job a take during the drain named, want nothing", c, err)
	}
	if _, recorded := h.audit.take(); len(recorded) != 0 {
		t.Errorf("a take during the drain recorded %d events, want none", len(recorded))
	}
}

// A DRAINING NODE SERVES A HOLD'S FOUR REQUESTS AND NOTHING BESIDE THEM. On a
// node that serves holds, a request on their paths with another method, or
// beside them under /executors/, is a write like any other: refused for
// draining once the drain begins, and before it answered by its route, or by
// none.
//
// Mutations, each red: match the four by their paths alone, and a POST to
// the take's path is served through the drain; serve every write under
// /executors/, and a POST to a job's tail is.
func TestADrainingNodeServesAHoldsRequestsAndNothingBesideThem(t *testing.T) {
	t.Parallel()
	h := holdable(t)
	turn := "/executors/" + h.run.TurnID
	beside := []struct{ method, path string }{
		{http.MethodPost, turn + "/browser/control"},
		{http.MethodPatch, turn + "/browser/control"},
		{http.MethodPut, turn + "/browser/control/hand-back"},
		{http.MethodDelete, turn + "/browser/input"},
		{http.MethodPut, turn + "/browser/control/"},
		{http.MethodPut, turn + "/browser/frames"},
		{http.MethodPost, turn + "/browser"},
		{http.MethodPost, turn + "/tail"},
	}
	for _, draining := range []bool{false, true} {
		h.node.begun.Store(draining)
		for _, req := range beside {
			if rec := h.sendTo(req.method, req.path, []byte("{}")); refusedForDraining(t, rec) != draining {
				t.Errorf("%s %s answered %d %s on a node draining %v, want it refused for draining %v",
					req.method, req.path, rec.Code, rec.Body, draining, draining)
			}
		}
	}
}

// A NODE SERVING NO HOLD REFUSES A HOLD'S REQUESTS THROUGH A DRAIN, AS EVERY
// WRITE. The gate serves the four only where the node mounts them, so on one
// whose store offers no control class, or whose engine built no followers,
// each is answered the drain's 503 and its Retry-After once the drain begins,
// and before it the 404 of a route the node does not serve.
//
// Mutations, each red: serve the four whatever the node mounts, and each is
// 404 during the drain; ask a node with no browser surface, and it panics.
func TestANodeServingNoHoldRefusesAHoldsRequestsThroughADrain(t *testing.T) {
	t.Parallel()
	turn := "/executors/" + uuid.NewString()
	want := strconv.Itoa(int(api.DrainRetryAfter.Seconds()))
	for _, shape := range []struct {
		name        string
		followsNone bool
	}{
		{"a store offering no control class", false},
		{"an engine that built no followers", true},
	} {
		for _, draining := range []bool{true, false} {
			a := drainingAppOn(t, &fakeRuntime{state: api.RuntimeState{ShuttingDown: draining, Posture: "serve"},
				followsNone: shape.followsNone})
			for _, req := range []struct{ method, path string }{
				{http.MethodPut, turn + "/browser/control"},
				{http.MethodDelete, turn + "/browser/control"},
				{http.MethodPost, turn + "/browser/control/hand-back"},
				{http.MethodPost, turn + "/browser/input"},
			} {
				rec := send(t, a, req.method, req.path)
				switch {
				case draining && (!refusedForDraining(t, rec) || rec.Header().Get("Retry-After") != want):
					t.Errorf("%s: %s %s answered %d %s during the drain, want the drain's 503, Retry-After %s",
						shape.name, req.method, req.path, rec.Code, rec.Body, want)
				case !draining && rec.Code != http.StatusNotFound:
					t.Errorf("%s: %s %s answered %d %s before the drain, want 404: the node serves no hold",
						shape.name, req.method, req.path, rec.Code, rec.Body)
				}
			}
		}
	}
}

// A NODE THAT IS NOT DRAINING LETS A REQUEST THROUGH ITS DRAIN GATE ON THAT
// ANSWER ALONE. The gate asks whether the node drains before it classifies a
// request, so a node serving holds on its seats' browsers matches no request
// against their routes, a lookup that allocates, until it drains: its gate
// allocates nothing for a hold's renewal, a write beside it or a read.
//
// NOT PARALLEL: an allocation count is the whole process's.
//
// Mutation: classify the request before asking the drain, and the gate
// allocates on every one.
func TestANodeThatIsNotDrainingLetsARequestThroughOnThatAnswerAlone(t *testing.T) {
	h := holdable(t)
	gate := h.fx.app.ThroughDrainGate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, req := range []struct{ method, path string }{
		{http.MethodPut, "/executors/" + h.run.TurnID + "/browser/control"},
		{http.MethodPost, "/backup"},
		{http.MethodGet, "/health"},
	} {
		r, w := httptest.NewRequest(req.method, req.path, nil), httptest.NewRecorder()
		if allocs := testing.AllocsPerRun(1000, func() { gate.ServeHTTP(w, r) }); allocs != 0 {
			t.Errorf("%s %s allocated %v times a request at the drain gate of a node that is not draining, "+
				"want none", req.method, req.path, allocs)
		}
	}
}

func TestADrainKeepsTheEdgesOfTheRunsItCannotWaitFor(t *testing.T) {
	t.Parallel()
	// The sandbox bridge and the telemetry edge carry the tool calls and
	// the spans of executors launched before the drain. A detached
	// executor outlives the turn that launched it, so the drain never
	// waits on one: refusing these shortens no drain and only breaks a
	// run against the node still holding its bridge session and its
	// receiver.
	a := drainingApp(t, true)
	for _, req := range []struct{ method, path string }{
		{http.MethodPost, "/mcp/run-token"},
		{http.MethodDelete, "/mcp/run-token"},
		{http.MethodGet, "/mcp/run-token/steer/notes"},
		{http.MethodPost, "/mcp/run-token/steer/read"},
		{http.MethodPost, "/otlp/run-token/v1/traces"},
	} {
		if rec := send(t, a, req.method, req.path); refusedForDraining(t, rec) {
			t.Errorf("%s %s was refused for draining: an in-flight run lost its "+
				"edge", req.method, req.path)
		}
	}
}

func TestADrainRefusalCarriesASentenceForThePersonWhoSentIt(t *testing.T) {
	t.Parallel()
	// The CLI and the dashboard both render `detail` and `hint` beside the
	// code, and a bare "draining" tells an operator what happened without
	// telling them what to do about it.
	rec := send(t, drainingApp(t, true), http.MethodPut, "/config")
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not JSON: %v (%q)", err, rec.Body.String())
	}
	if body["detail"] == "" || body["hint"] == "" {
		t.Errorf("the refusal carries no detail or hint: %v", body)
	}
}

func TestACrossOriginDashboardCanReadADrainRefusal(t *testing.T) {
	t.Parallel()
	// The gate sits INSIDE the browser posture. Outside it, a permitted
	// origin's write would be refused with no allow-origin header, and the
	// browser would report an opaque network failure instead of the drain.
	a := drainingApp(t, true)
	r := httptest.NewRequest(http.MethodPatch, "/config", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer secret")
	r.Header.Set("Origin", "https://ops.example.com")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, r)
	if !refusedForDraining(t, rec) {
		t.Fatalf("PATCH /config answered %d during a drain", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://ops.example.com" {
		t.Errorf("the refusal permitted origin %q, so the browser cannot read it", got)
	}
}

func TestACredentialIsStillTheFirstQuestionDuringADrain(t *testing.T) {
	t.Parallel()
	// Inside the guard: a write with no token is unauthorized whatever the
	// node is doing, so a drain tells an anonymous caller nothing a guarded
	// route would not.
	a := drainingApp(t, true)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodPut, "/config", strings.NewReader("{}"))))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("an unauthenticated write answered %d during a drain, want 401", rec.Code)
	}
}

func TestAProcessWithNoEngineHasNothingToDrain(t *testing.T) {
	t.Parallel()
	b := closedPosture()
	a := newApp(t, api.Options{Bootstrap: &b})
	if rec := send(t, a, http.MethodPost, "/backup"); refusedForDraining(t, rec) {
		t.Error("a process with no engine refused a write for draining")
	}
}

// WHEN GITLET STOPS IT TELLS GIT WHAT A DRAINING NODE TELLS EVERY OTHER
// CALLER: the one wait that takes a stopping node out of a balancer's
// rotation. Gitlet imports nothing of the API, so its figure is its
// own constant, held to this one here.
func TestTheGitStopRetryIsTheDrainRetry(t *testing.T) {
	if host.StoppingRetryAfter != api.DrainRetryAfter {
		t.Errorf("Gitlet answers Retry-After %v while it stops, a draining node %v: a git client and a balancer "+
			"would be told two waits for one stop", host.StoppingRetryAfter, api.DrainRetryAfter)
	}
}

// A CHECK ASKED OF A STOPPING NODE WAITS AS A DRAIN'S REFUSAL DOES: llmapi
// imports no api, so it states the wait itself, and this holds the two equal.
func TestAStoppedModelCheckRetryIsTheDrainRetry(t *testing.T) {
	if llmapi.StoppingRetryAfter != api.DrainRetryAfter {
		t.Errorf("a model check asked of a stopping node answers Retry-After %v, a draining node %v: a page "+
			"and a balancer would be told two waits for one stop", llmapi.StoppingRetryAfter, api.DrainRetryAfter)
	}
}
