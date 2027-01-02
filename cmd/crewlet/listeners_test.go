package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// answer is one request's status and its JSON error code, retried while the
// listener is still coming up.
func answer(t *testing.T, method, url string) (int, string) {
	t.Helper()
	// A POOL OF THIS TEST'S OWN, for [httpxtest]'s reason.
	probe := httpxtest.Pool(t)
	deadline := time.Now().Add(10 * time.Second)
	for {
		req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		res, err := probe.Do(req)
		if err == nil {
			var body map[string]any
			_ = json.NewDecoder(res.Body).Decode(&body)
			_ = res.Body.Close()
			code, _ := body["error"].(string)
			return res.StatusCode, code
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// listening reports whether socket, the very socket a listener holds, is still
// open and so able to complete a connection.
//
// NOT A DIAL OF ITS PORT: a port its socket has let go is anybody's, since the
// kernel hands it to the next bind and the suite binds such ports by the
// thousand in one network namespace. A dial after a stop reaches whatever holds
// the port by then and says nothing of the stopped listener (seen in
// [TestAStoppedListenerAcceptsNothing]). The socket answers for itself: Go marks
// it closed as Close begins, and Close returns only once the descriptor is
// closed, which takes it out of the kernel's lookups.
func listening(t *testing.T, socket net.Listener) bool {
	t.Helper()
	conn, ok := socket.(syscall.Conn)
	if !ok {
		t.Fatalf("%T is not a socket that can say whether it is open", socket)
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatalf("ask %s whether it is open: %v", socket.Addr(), err)
	}
	switch err := raw.Control(func(uintptr) {}); {
	case err == nil:
		return true
	case errors.Is(err, net.ErrClosed):
		return false
	default:
		t.Fatalf("ask %s whether it is open: %v", socket.Addr(), err)
		return false
	}
}

// A NODE WITH api.public BINDS TWO SOCKETS, each serving its own routes and
// answering 404 for the other's, and its stop closes both. The routes' split is
// the API's own (see internal/api's listener cases); what this holds is that a
// running node binds the public handler at all, on the address the file names.
func TestANodeWithAPublicListenerBindsTwoSockets(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelInfo}))

	e := testEngine(t)
	boot := bootstrapFor(t, reservePort(t))
	boot.API.Public = config.APIPublic{Host: "127.0.0.1", Port: reservePort(t)}
	surface, err := serveNodeLogged(t, boot, e, log)
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	if surface.public == nil {
		surface.stop(context.Background(), logging.Get("test"))
		t.Fatal("api.public is set and the node bound no public listener")
	}
	admin := "http://127.0.0.1:" + strconv.Itoa(boot.API.Port)
	public := "http://127.0.0.1:" + strconv.Itoa(boot.API.Public.Port)

	if status, _ := answer(t, http.MethodGet, admin+"/health"); status != http.StatusOK {
		t.Errorf("GET /health on api.port = %d, want 200", status)
	}
	if status, code := answer(t, http.MethodGet, public+"/health"); status != http.StatusNotFound || code != "no_route" {
		t.Errorf("GET /health on the public listener = %d %q, want the 404 no_route", status, code)
	}
	// A delivery to a connection the company does not have reaches the webhook
	// edge's own refusal there, and the router's 404 on api.port.
	if status, code := answer(t, http.MethodPost, public+"/webhooks/desk"); code == "no_route" {
		t.Errorf("POST /webhooks/desk on the public listener = %d %q: the edge is not served there",
			status, code)
	}
	if status, code := answer(t, http.MethodPost, admin+"/webhooks/desk"); status != http.StatusNotFound || code != "no_route" {
		t.Errorf("POST /webhooks/desk on api.port = %d %q, want the 404 no_route", status, code)
	}
	if !strings.Contains(logged.String(), "public_addr=127.0.0.1:"+strconv.Itoa(boot.API.Public.Port)) {
		t.Errorf("the node did not say where its public routes are served:\n%s", logged.String())
	}

	surface.stop(context.Background(), logging.Get("test"))
	for name, socket := range map[string]net.Listener{"api.port": surface.server.socket,
		"api.public.port": surface.public.socket} {
		if listening(t, socket) {
			t.Errorf("%s is still listening after the node stopped", name)
		}
	}
}

// AN ARTIFACT LISTENER IS A THIRD SOCKET, serving the artifact origin and
// nothing the API serves: a probe there is an empty 404, not the API's JSON
// one, and its stop closes it with the others. The routes themselves are
// internal/artifactserve's to hold; what this holds is that a running node
// binds the origin's handler at all, on the address the file names, and says
// where and in which mode.
func TestANodeWithAnArtifactListenerBindsAThirdSocket(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelInfo}))

	e := testEngine(t)
	boot := bootstrapFor(t, reservePort(t))
	port := reservePort(t)
	boot.API.Artifacts = config.APIArtifacts{Host: "127.0.0.1", Port: port,
		ExternalURL: "http://127.0.0.1:" + strconv.Itoa(port)}
	surface, err := serveNodeLogged(t, boot, e, log)
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	if surface.artifacts == nil {
		surface.stop(context.Background(), logging.Get("test"))
		t.Fatal("api.artifacts is set and the node bound no artifact listener")
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	if status, code := answer(t, http.MethodGet, origin+"/health"); status != http.StatusNotFound || code != "" {
		t.Errorf("GET /health on the artifact listener = %d %q, want an empty 404", status, code)
	}
	if status, _ := answer(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(boot.API.Port)+"/health"); status != http.StatusOK {
		t.Errorf("GET /health on api.port = %d, want 200", status)
	}
	if !strings.Contains(logged.String(), "msg=api_artifacts_listening addr=127.0.0.1:"+strconv.Itoa(port)) ||
		!strings.Contains(logged.String(), "mode=shared") {
		t.Errorf("the node did not say where and how it serves artifacts:\n%s", logged.String())
	}
	surface.stop(context.Background(), logging.Get("test"))
	if listening(t, surface.artifacts.socket) {
		t.Error("api.artifacts.port is still listening after the node stopped")
	}
}

// AN ARTIFACT BIND THAT FAILS TAKES THE NODE DOWN, for the public listener's
// reason: a dashboard whose every artifact frame finds nothing listening would
// look healthy to every probe.
func TestAnUnbindableArtifactPortFailsTheNode(t *testing.T) {
	t.Parallel()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	e := testEngine(t)
	api := reserveSocket(t)
	boot := bootstrapFor(t, api.Addr().(*net.TCPAddr).Port)
	port := taken.Addr().(*net.TCPAddr).Port
	boot.API.Artifacts = config.APIArtifacts{Host: "127.0.0.1", Port: port,
		ExternalURL: "http://127.0.0.1:" + strconv.Itoa(port)}
	surface, err := serveNode(t, boot, e)
	if err == nil {
		surface.stop(context.Background(), logging.Get("test"))
		t.Fatal("binding an artifact port already in use reported success")
	}
	if listening(t, api) {
		t.Error("api.port is still listening although the node failed to start")
	}
}

// THE ARTIFACT ORIGIN IS BOUND BEFORE THE BOOT, with api.port, by the rule the
// origin is later served by ([api.ArtifactsListener]): an ingress node binds it
// and answers it as a starting origin answers (an empty 503 for a route it will
// serve, never the boot surface's JSON) and says where in `api_bound`; a node
// without ingress binds nothing there, whatever its file sets.
func TestTheArtifactListenerIsBoundBeforeTheBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles []string
		want  bool
	}{
		{"an ingress node", nil, true},
		{"a node without ingress", []string{"data", "seats", "workers"}, false},
	} {
		var logged bytes.Buffer
		log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelInfo}))
		boot := bootstrapFor(t, reservePort(t))
		boot.Node.Roles = tc.roles
		port := reservePort(t)
		addr := "127.0.0.1:" + strconv.Itoa(port)
		boot.API.Artifacts = config.APIArtifacts{Host: "127.0.0.1", Port: port, ExternalURL: "http://" + addr}
		var asked []string
		bind := func(ctx context.Context, a string) (net.Listener, error) {
			asked = append(asked, a)
			return bindReserved(ctx, a)
		}
		listeners, err := bindListeners(t.Context(), boot, "node-0", bind, log)
		if err != nil {
			t.Fatalf("%s: bindListeners: %v", tc.name, err)
		}
		if got := listeners.artifacts != nil; got != tc.want || slices.Contains(asked, addr) != tc.want {
			listeners.close(context.Background(), log)
			t.Fatalf("%s: bound the artifact listener: %t (binds asked %v), want %t",
				tc.name, got, asked, tc.want)
		}
		if tc.want {
			if status, code := answer(t, http.MethodGet, "http://"+addr+"/t/ticket/index.html"); status != http.StatusServiceUnavailable || code != "" {
				t.Errorf("%s: a frame while the node starts = %d %q, want the origin's empty 503",
					tc.name, status, code)
			}
			if !strings.Contains(logged.String(), "artifacts_addr="+addr) {
				t.Errorf("%s: api_bound did not say where the artifact origin is bound:\n%s",
					tc.name, logged.String())
			}
		}
		listeners.close(context.Background(), log)
		if tc.want && listening(t, listeners.artifacts.socket) {
			t.Errorf("%s: api.artifacts.port is still listening after a failed boot closed it", tc.name)
		}
	}
}

// A PUBLIC BIND THAT FAILS TAKES THE NODE'S LISTENER DOWN WITH IT. A node that
// served its dashboard while every webhook found nothing listening would look
// healthy to every probe and be deaf to every integration. Both are bound
// before the boot, so the failure is found before anything slow has run.
func TestAnUnbindablePublicPortFailsTheNode(t *testing.T) {
	t.Parallel()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })

	e := testEngine(t)
	api := reserveSocket(t)
	boot := bootstrapFor(t, api.Addr().(*net.TCPAddr).Port)
	boot.API.Public = config.APIPublic{Host: "127.0.0.1", Port: taken.Addr().(*net.TCPAddr).Port}
	surface, err := serveNode(t, boot, e)
	if err == nil {
		surface.stop(context.Background(), logging.Get("test"))
		t.Fatal("binding a public port already in use reported success")
	}
	if !strings.Contains(err.Error(), "bind") {
		t.Errorf("the error does not say what failed: %v", err)
	}
	if listening(t, api) {
		t.Error("api.port is still listening although the node failed to start")
	}
}

// A STOP THAT RUNS BEFORE THE LISTENER IS SERVED STILL LEAVES NOTHING BOUND,
// AND STILL WAITS FOR THE SERVE IT WAS STARTED WITH. listenAPI serves from a
// goroutine, and Shutdown closes only the listeners Serve has registered, so a
// stop the scheduler ran first — a failed public bind's, a moment after
// api.port was bound — returned with the socket still accepting connections.
// This holds that window open: a socket nothing has served yet, stopped, and
// the Serve that starts after the stop. The socket is closed while that Serve
// has still not run, and the stop returns only once it has, since the
// goroutine serving a listener is its stop's to end.
func TestAListenerStoppedBeforeItIsServedIsClosed(t *testing.T) {
	t.Parallel()
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	l := &apiListener{server: &http.Server{ReadHeaderTimeout: apiReadHeaderTimeout},
		socket: socket, served: served}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		shutdownListener(context.Background(), l, "api", logging.Get("test"))
	}()
	for deadline := time.Now().Add(10 * time.Second); listening(t, socket); {
		if time.Now().After(deadline) {
			t.Fatal("the socket is still listening while its stop waits for Serve")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-stopped:
		t.Fatal("the stop returned before the goroutine serving its socket had run")
	default:
	}
	serveErr := l.server.Serve(socket)
	close(served)
	if !errors.Is(serveErr, http.ErrServerClosed) {
		t.Errorf("a Serve that started after the stop = %v, want %v", serveErr, http.ErrServerClosed)
	}
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop never returned once the Serve it waited for had")
	}
	if listening(t, socket) {
		t.Error("the socket is still listening after its stop returned")
	}
}

// A SEATS NODE SERVES ITS OWN BOXES THEIR TOOLS ON LOOPBACK, WITH NO FLEET
// ADDRESS. A node without the ingress role binds api.port for its probes, and a
// `direct` box is a process of its host: the node hands it its own loopback
// listener, builds the bridge from that address alone and serves the bridge's
// route there beside the probes. Without that, a seat pool with no
// CREWLET_MCP_BRIDGE_URL refused every executor launch. It still binds no public
// listener, whatever the shared file says (internal/api's Probes holds the
// off-host half).
//
// Mutation: derive no address on a node without ingress and the engine builds
// no bridge; mount no route on the probe surface and the box's connect meets a
// 404; leave the bridge off the surface and the stop waits out a held poll.
func TestASeatsNodeServesItsOwnBoxesTheirToolsOnLoopback(t *testing.T) {
	t.Parallel()
	var logged lockedLog
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelInfo}))

	port := reservePort(t)
	boot := bootstrapFor(t, port)
	boot.API.Public = config.APIPublic{Host: "127.0.0.1", Port: reservePort(t)}
	boot.Node.Roles = []string{"seats"}
	nodeID, err := config.ResolveNodeID(boot, nil)
	if err != nil {
		t.Fatal(err)
	}
	// BOUND FIRST, as runEngine binds: the engine is built from the address
	// the bind derived.
	listeners, err := bindListeners(t.Context(), boot, nodeID, bindReserved, log)
	if err != nil {
		t.Fatalf("bindListeners: %v", err)
	}
	host := "http://127.0.0.1:" + strconv.Itoa(port)
	if got := listeners.boxHostURL(boot, nodeID); got != host {
		listeners.close(context.Background(), log)
		t.Fatalf("a seats node's direct boxes dial %q, want its own listener %q", got, host)
	}
	// AND NO FLEET ADDRESS: an environment that names none.
	e := testEngineWith(t, engine.Options{
		BoxHostURL: listeners.boxHostURL(boot, nodeID), Environment: config.MapSource{},
	})
	bridge := e.Bridge()
	if bridge == nil {
		listeners.close(context.Background(), log)
		t.Fatal("a seats node with its own listener built no bridge, so every launch is refused")
	}
	if got := bridge.Reaches(true); got != host {
		t.Errorf("a direct box is handed %q, want the node's own listener", got)
	}
	if got := bridge.Reaches(false); got != "" {
		t.Errorf("a box off the host is handed %q, with no fleet address set", got)
	}
	// THE PROCESS'S CHAT HUB, as `crewlet run` attaches it beside the engine
	// on every node, a seats node serving no API included.
	chatLive := api.NewEngineChatLive(t.Context(), e)
	t.Cleanup(func() { chatLive.Stop(context.WithoutCancel(t.Context())) })
	surface, err := serveBound(t, boot, e, reconcilerFor(t, boot, e), chatLive, listeners, log)
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	if surface == nil {
		t.Fatalf("a seats node bound nothing:\n%s", logged.String())
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	if surface.public != nil {
		t.Error("a seats node bound a public listener; only an ingress node serves the network the bridge")
	}
	if surface.bridge != bridge {
		t.Error("the surface holds no bridge, so its stop waits out every held poll for notes")
	}
	if !strings.Contains(logged.String(), "box_host_url="+host) {
		t.Errorf("the node did not say where its own boxes dial it:\n%s", logged.String())
	}

	// THE BOX'S OWN SESSION, opened as a launch opens it for a direct box,
	// reached on loopback at the address the box is handed.
	seat := &org.Role{Name: "Dev", DeclaredHandle: "dev"}
	url := bridge.Open(t.Context(), &mcpbridge.Session{
		RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Dev", OnHost: true,
		Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).
			ForTurn(&turnctx.Turn{RunID: "run-1", Seat: seat,
				Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seat}}}),
	})
	if !strings.HasPrefix(url, host+mcpbridge.PathPrefix) {
		t.Fatalf("the session was minted at %q, want the node's own listener", url)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "test"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpxtest.Pool(t)}, nil)
	if err != nil {
		t.Fatalf("a direct box could not reach its tools on its node's own listener: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if _, err := session.ListTools(ctx, nil); err != nil {
		t.Errorf("the box's tools/list over its node's own listener: %v", err)
	}
	// A TOKEN THE FLEET DID NOT SIGN is refused there, before anything runs.
	if status, code := answer(t, http.MethodPost, host+mcpbridge.PathPrefix+"not-a-token"); status != http.StatusUnauthorized ||
		code != string(httpjson.CodeInvalidToken) {
		t.Errorf("POST %snot-a-token on api.port = %d %q, want the bridge's 401",
			mcpbridge.PathPrefix, status, code)
	}
	if status, _ := answer(t, http.MethodGet, host+"/health"); status != http.StatusOK {
		t.Errorf("GET /health on api.port = %d, want the liveness probe's 200", status)
	}
}

// lockedLog is a log destination the node's own goroutines may write while a
// case reads it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// api.port 0 IS STILL THE HARD OFF SWITCH on a node without ingress, whatever
// the shared file says about api.public: the satellite the deployment guide
// starts with `-api-port 0` binds nothing, so a second process on the host
// keeps every port for the ingress node.
func TestASeatsNodeWithNoAPIPortBindsNothing(t *testing.T) {
	t.Parallel()
	publicPort := reservePort(t)
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"),
		BaseURL:  "http://127.0.0.1:" + strconv.Itoa(publicPort),
	})
	e := testEngineWithBridge(t, bridge)
	boot := bootstrapFor(t, 0)
	boot.API.Public = config.APIPublic{Host: "127.0.0.1", Port: publicPort}
	boot.Node.Roles = []string{"data", "seats", "workers"}

	// NOTHING BOUND AT ALL, asked of the one path every listener is opened
	// through rather than of the public port after the fact — which this
	// case holds itself, so nothing else can be listening there either.
	listeners, err := bindListeners(t.Context(), boot, e.Node().ID(), bindNothing(t),
		logging.Get("test"))
	if err != nil || listeners != nil {
		listeners.close(context.Background(), logging.Get("test"))
		t.Fatalf("bindListeners on api.port 0 = %v, %v; want nothing bound", listeners, err)
	}
	surface, err := serveAPI(t.Context(), boot, e, nil, nil, nil, nil, nil, listeners,
		logging.Get("test"))
	if err != nil {
		t.Fatalf("serveAPI: %v", err)
	}
	if surface != nil {
		surface.stop(context.Background(), logging.Get("test"))
		t.Fatal("a node with api.port 0 built an HTTP surface")
	}
}

// A NODE ASKS FOR THE FLEET'S OWN ADDRESS ONCE ITS API SERVES, and not before,
// since the address may lead to itself: until one of the fleet's has answered
// there no box is sent there.
//
// Mutation: leave the engine untold that the API serves (serveAPI), and it never
// asks.
func TestServingTheAPIHasTheNodeAskForTheFleetsAddress(t *testing.T) {
	t.Parallel()
	boot := bootstrapFor(t, reservePort(t))
	boot.API.ExternalURL = "https://crewlet.invalid" // A name that nobody ever has (RFC 6761).
	// A COMPANY WHOSE RUNS GO BY THAT ADDRESS, or nothing is asked: beside an engine that was told of no listener
	// of its own ([engine.Options.BoxHostURL]), those on its host do.
	company, err := config.ParseCompany(fmt.Appendf(nil, `name: Acme
providers:
  sandbox: {local: {state_dir: %q}, default_run_in: direct}
roles:
  - {name: Founder, handle: founder, kind: human}
`, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	e := testEngineWith(t, engine.Options{Bootstrap: boot, Company: company})
	asked := func() bool { return !errors.Is(e.Bridge().Unanswered(), mcpbridge.ErrNotAsked) }
	if asked() {
		t.Fatal("the node asked for an address that may be its own before its API served")
	}
	surface, err := serveNode(t, boot, e)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.WithoutCancel(t.Context()), logging.Get("test")) })
	eventually(t, "the node to ask for the fleet's own address", func() bool { return true }, asked)
}

// EVERY LISTENER ANSWERS THE REQUEST ID ITS LINES CARRY, whatever handler it
// serves: the one path every listener opens through binds it. Mutation: drop
// httpjson.RequestIDs from listenAPI, and neither half holds.
func TestEveryListenerAnswersTheRequestIDItsLinesCarry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bound := make(chan string, 1)
	l, err := listenAPI(ctx, bindTCP, "127.0.0.1:0", http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			bound <- logging.RequestIDFrom(r.Context())
			w.WriteHeader(http.StatusOK)
		}), logging.Get("test"))
	if err != nil {
		t.Fatal(err)
	}
	addr := l.addr()
	t.Cleanup(func() { (&httpSurface{server: l}).stop(context.Background(), logging.Get("test")) })
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(httpjson.RequestIDHeader, "probe-41")
	res, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get(httpjson.RequestIDHeader); got != "probe-41" || <-bound != "probe-41" {
		t.Errorf("answered %q; want the caller's id answered and bound", got)
	}
}

// THE PUBLIC LISTENER CLOSES FIRST, AND api.port ANSWERS UNTIL IT HAS. The
// probes are on api.port and an orchestrator reads them for as long as the
// process lives, while the public listener may spend its whole grace on a
// bridge session that a build keeps quiet: closed in the other order, a
// liveness probe fails on a node doing exactly what it should.
func TestTheProbesOutliveThePublicListener(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := logging.Get("test")

	held := make(chan struct{})
	release := make(chan struct{})
	publicListener, err := listenAPI(ctx, bindTCP, "127.0.0.1:0", http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			close(held)
			<-release
			w.WriteHeader(http.StatusOK)
		}), log)
	if err != nil {
		t.Fatal(err)
	}
	publicAddr := publicListener.addr()
	adminListener, err := listenAPI(ctx, bindTCP, "127.0.0.1:0", http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), log)
	if err != nil {
		t.Fatal(err)
	}
	adminAddr := adminListener.addr()
	surface := &httpSurface{server: adminListener, public: publicListener}

	// A request the public listener is still serving, like a bridge
	// session, so its shutdown waits.
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+publicAddr+"/mcp/x", nil)
		if res, doErr := httpxtest.Pool(t).Do(req); doErr == nil {
			_ = res.Body.Close()
		}
	}()
	<-held
	stopped := make(chan struct{})
	go func() {
		surface.stop(context.Background(), log)
		close(stopped)
	}()

	// The public listener has begun to close...
	deadline := time.Now().Add(apiShutdownGrace)
	for listening(t, publicListener.socket) {
		if time.Now().After(deadline) {
			t.Fatal("the public listener never began to close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// ...and while it waits on its request, api.port still answers.
	if status, _ := answer(t, http.MethodGet, "http://"+adminAddr+"/health"); status != http.StatusOK {
		t.Errorf("api.port answered %d while the public listener was closing, want 200", status)
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(3 * apiShutdownGrace):
		t.Fatal("the surface never stopped")
	}
	if listening(t, adminListener.socket) {
		t.Error("api.port is still listening after the surface stopped")
	}
}

// THE SHUTDOWN FINISHES ITS GIT REQUESTS WITH THE LISTENER UP, after the
// engine's drain and before the listener closes. A clone or a push the close
// cut would be begun again from nothing on a peer — the listener's own grace
// is sized for a REST read — and a git request still running reads the estate
// and the object store the teardown closes, so the teardown waits too.
func TestTheShutdownFinishesGitBeforeTheListenerCloses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := logging.Get("test")
	admin, err := listenAPI(ctx, bindTCP, "127.0.0.1:0", http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), log)
	if err != nil {
		t.Fatal(err)
	}
	addr := admin.addr()

	var mu sync.Mutex
	var steps []string
	step := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, s)
	}
	taken := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(steps)
	}
	finishing, finished := make(chan struct{}), make(chan struct{})
	surface := &httpSurface{server: admin, drainGit: func(context.Context) error {
		step("git")
		close(finishing)
		<-finished
		return nil
	}}
	stopped := make(chan struct{})
	go func() {
		shutdown(context.Background(), &recordingEngine{step: step}, surface, teardownHub{&teardown{}}, log)
		close(stopped)
	}()

	select {
	case <-finishing:
	case <-time.After(10 * time.Second):
		t.Fatal("the shutdown never waited for the git requests it was serving")
	}
	// While the git requests finish: the engine has drained and is not torn
	// down, and the listener still answers.
	if got := taken(); !slices.Equal(got, []string{"drain", "git"}) {
		t.Errorf("the git requests were waited for after %v, want after the drain alone", got)
	}
	if status, _ := answer(t, http.MethodGet, "http://"+addr+"/health"); status != http.StatusOK {
		t.Errorf("the listener answered %d while its git requests finished, want 200", status)
	}

	close(finished)
	select {
	case <-stopped:
	case <-time.After(3 * apiShutdownGrace):
		t.Fatal("the shutdown never ended once its git requests had")
	}
	if got := taken(); !slices.Equal(got, []string{"drain", "git", "spared", "closing", "stop"}) {
		t.Errorf("the shutdown ran %v, want the drain, the git requests, the fleet's leave and then the teardown", got)
	}
	if listening(t, admin.socket) {
		t.Error("api.port is still listening after the shutdown")
	}
}

// A CONNECTION THAT NEVER SENT A REQUEST DOES NOT HOLD A LISTENER'S STOP
// (#315). net/http counts one as active until it is five seconds old — the
// whole shutdown grace — so a stop with a client's unused connection open
// (one its pool dialled and never used, one a browser opened ahead of a
// request) spent its grace on it and logged api_shutdown_failed, the warning
// for a stuck request. The stop closes it, as it closes an idle one.
//
// Mutation: register no close of the unused connections, and the stop runs
// to its deadline.
func TestAConnectionThatSentNothingDoesNotHoldTheStop(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	listener, err := listenAPI(t.Context(), bindTCP, "127.0.0.1:0", ok, logging.Get("test"))
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.addr()
	t.Cleanup(func() { shutdownListener(context.Background(), listener, "api", logging.Get("test")) })
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// TAKEN BY THE SERVER, as the stop will find it.
	for deadline := time.Now().Add(10 * time.Second); listener.unused.count() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the server never took the connection")
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(t.Context(), apiShutdownGrace/2)
	defer cancel()
	if err := listener.server.Shutdown(ctx); err != nil {
		t.Errorf("the listener's stop with a connection open that sent nothing: %v — the connection held it", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the unused connection reads %v after the stop, want it closed (EOF)", err)
	}
}

// recordingEngine is a [drainingEngine] that records each step of its stop, and that
// nobody told not to wait.
type recordingEngine struct{ step func(string) }

func (e *recordingEngine) Drain(context.Context)       { e.step("drain") }
func (e *recordingEngine) AwaitSpared(context.Context) { e.step("spared") }
func (e *recordingEngine) Closing(context.Context)     { e.step("closing") }
func (e *recordingEngine) Stop(context.Context)        { e.step("stop") }

func (e *recordingEngine) UntilHurried(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

// A STOPPED LISTENER HAS STOPPED SERVING AND ACCEPTS NOTHING, HOWEVER SOON AFTER
// ITS START IT STOPS. [http.Server.Shutdown] waits only for Serve calls that
// registered a listener, and listenAPI starts Serve on a goroutine, so a stop
// that won that race (a failed public bind tearing api.port down) returned with
// the socket still listening. [shutdownListener] closes the socket itself, then
// waits for that goroutine. Each round stops a fresh listener at once and checks three ways. Its Serve has
// RETURNED, which a stop that does not wait fails in round 0 at any GOMAXPROCS.
// Its socket is CLOSED, asked of the socket ([listening]), never by dialling
// (another socket may have taken the port); the stop's own close is held by
// [TestAListenerStoppedBeforeItIsServedIsClosed]. And nothing is logged at warn
// or above, read once every round's Serve has returned.
func TestAStoppedListenerAcceptsNothing(t *testing.T) {
	t.Parallel()
	var logged lockedBuffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for round := range 500 {
		listener, err := listenAPI(t.Context(), bindTCP, "127.0.0.1:0", ok, log)
		if err != nil {
			t.Fatal(err)
		}
		addr := listener.addr()
		shutdownListener(context.Background(), listener, "api", log)
		select {
		case <-listener.served:
		default:
			t.Fatalf("round %d: the stop of %s returned while the goroutine serving it was still running",
				round, addr)
		}
		if listening(t, listener.socket) {
			t.Fatalf("round %d: %s is still listening after its listener stopped", round, addr)
		}
	}
	if logged.String() != "" {
		t.Errorf("stopping a listener logged a failure:\n%s", logged.String())
	}
}

// A HELD POLL FOR A RUN'S NOTES DOES NOT SPEND THE LISTENER'S GRACE. A coding
// harness's poll is held for longer than the grace while no note waits
// (internal/api/mcpbridge), so a stop that left it to the listener would spend
// the whole grace on a request with nothing to answer and log the cut; the
// surface releases every held poll before it closes a listener — as a 503 the
// harness pauses on, never an empty answer it would ask again at once — and the
// harness polls again wherever the seat goes next.
//
// Mutation: drop the bridge's shutdown from the surface's stop, and this stop
// takes the whole grace.
func TestAHeldNotePollDoesNotSpendTheListenersGrace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	log := logging.Get("test")
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"), BaseURL: "http://x"})
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
	mux.Handle(mcpbridge.SteerPattern, bridge.SteerHandler())
	publicServer, err := listenAPI(ctx, bindTCP, "127.0.0.1:0", mux, log)
	if err != nil {
		t.Fatal(err)
	}
	publicAddr := publicServer.addr()
	inbox := &quietInbox{reached: make(chan struct{})}
	seat := &org.Role{Name: "Dev", DeclaredHandle: "dev"}
	url := bridge.Open(ctx, &mcpbridge.Session{
		RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Dev", Steer: inbox,
		Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).
			ForTurn(&turnctx.Turn{RunID: "run-1", Seat: seat,
				Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seat}}}),
	})
	if url == "" {
		t.Fatal("no endpoint was minted")
	}
	token := url[strings.LastIndex(url, "/")+1:]
	polled := make(chan int, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
			"http://"+publicAddr+mcpbridge.PathPrefix+token+"/steer/notes", nil)
		res, doErr := httpxtest.Pool(t).Do(req)
		if doErr != nil {
			polled <- 0
			return
		}
		_ = res.Body.Close()
		polled <- res.StatusCode
	}()
	select {
	case <-inbox.reached:
	case <-time.After(apiShutdownGrace):
		t.Fatal("the poll never reached the run's inbox")
	}
	surface := &httpSurface{public: publicServer, bridge: bridge}
	began := time.Now()
	surface.stop(context.Background(), log)
	if took := time.Since(began); took >= apiShutdownGrace/2 {
		t.Errorf("the surface took %s to stop with a poll held, against a grace of %s", took, apiShutdownGrace)
	}
	if status := <-polled; status != http.StatusServiceUnavailable {
		t.Errorf("the held poll was answered %d, want 503: a refusal its poller pauses on", status)
	}
}

// quietInbox is a run's inbox with no note for ever, saying when it is first
// polled.
type quietInbox struct {
	once    sync.Once
	reached chan struct{}
}

func (*quietInbox) Take(context.Context, string, *sandbox.NoteCall) string { return "" }

func (*quietInbox) Cancelled(context.Context, sandbox.NoteCall) {}

func (i *quietInbox) Wait(context.Context, int) ([]mcpbridge.SteerNote, <-chan struct{}) {
	i.once.Do(func() { close(i.reached) })
	return nil, nil
}

func (*quietInbox) Due(context.Context) (bool, <-chan struct{}) { return false, nil }

func (*quietInbox) Read(context.Context, []string, map[string]time.Time) error { return nil }

func (*quietInbox) Again(context.Context, []string) (map[string]string, []string, error) {
	return nil, nil, nil
}

func (*quietInbox) Folded(context.Context, []string) {}

func (*quietInbox) Close() {}

// A DIRECT BOX DIALS THE LISTENER ITS NODE BOUND, ON LOOPBACK, ON EVERY NODE
// THAT RUNS SEATS. A `direct` run is a process of this host, so the node's own
// socket is always reachable, which lets a one-node company with no
// CREWLET_MCP_BRIDGE_URL run its first turn. The listener is the one the box's
// routes are served on: api.public where an ingress node binds one, else api.port.
// A node with no seat launches no box, so derives none.
//
// Mutation: derive from api.port whatever the public listener, and the public row
// dials a port the bridge is not served on; derive none on a node without
// ingress, and the seat pool's row refuses every launch.
func TestADirectBoxDialsTheListenerItsNodeBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		roles  []string
		public bool
		want   string // "api", "public" or ""
	}{
		{"an ingress seats node on api.port", []string{"data", "ingress", "seats", "workers"}, false, "api"},
		{"an ingress seats node with a public listener", []string{"data", "ingress", "seats", "workers"}, true, "public"},
		{"a seats node without ingress", []string{"data", "seats", "workers"}, false, "api"},
		{"a seat pool with a public listener in its file", []string{"seats"}, true, "api"},
		{"an ingress node that runs no seat", []string{"data", "ingress", "workers"}, false, ""},
		{"a node without ingress that runs no seat", []string{"data", "workers"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boot := bootstrapFor(t, reservePort(t))
			boot.Node.Roles = tc.roles
			if tc.public {
				boot.API.Public = config.APIPublic{Host: "127.0.0.1", Port: reservePort(t)}
			}
			listeners, err := bindListeners(t.Context(), boot, "node-0", bindReserved,
				logging.Get("test"))
			if err != nil {
				t.Fatalf("bindListeners: %v", err)
			}
			t.Cleanup(func() { listeners.close(context.Background(), logging.Get("test")) })
			want := ""
			switch tc.want {
			case "api":
				want = "http://127.0.0.1:" + strconv.Itoa(boot.API.Port)
			case "public":
				want = "http://127.0.0.1:" + strconv.Itoa(boot.API.Public.Port)
			}
			if got := listeners.boxHostURL(boot, "node-0"); got != want {
				t.Errorf("a direct box dials %q, want %q", got, want)
			}
		})
	}
}

// A NODE WITHOUT INGRESS HANDS ITS BOXES ITS LISTENER ONLY WHERE LOOPBACK
// REACHES IT. Such a node serves its boxes' routes to this host's loopback
// alone, so the address it derives has to be one a call from the host arrives
// on from loopback: a listener on every interface or on a loopback address.
// One bound to a single address that is not loopback is dialled at that
// address, and the call arrives from it — refused as from off the host — so
// such a node derives none, and its direct boxes dial the fleet's address. An
// ingress node serves the routes to anyone, so its single address is dialled
// as it is.
//
// Mutation: derive on every bind for a node without ingress and the private
// address row hands a box an address every call to which is refused.
func TestANodeWithoutIngressHandsItsBoxesOnlyAListenerLoopbackReaches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ingress bool
		addr    net.Addr
		want    string
	}{
		{"every IPv4 interface", false, &net.TCPAddr{IP: net.IPv4zero, Port: 8001}, "http://127.0.0.1:8001"},
		{"every IPv6 interface", false, &net.TCPAddr{IP: net.IPv6unspecified, Port: 8001}, "http://127.0.0.1:8001"},
		{"IPv4 loopback", false, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8001}, "http://127.0.0.1:8001"},
		{"IPv6 loopback", false, &net.TCPAddr{IP: net.IPv6loopback, Port: 8001}, "http://[::1]:8001"},
		{"one private address", false, &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 8001}, ""},
		{"one private address, ingress", true, &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 8001}, "http://10.0.0.5:8001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			boot := bootstrapFor(t, 8001)
			boot.Node.Roles = []string{"data", "seats"}
			if tc.ingress {
				boot.Node.Roles = append(boot.Node.Roles, "ingress")
			}
			listeners := &nodeListeners{api: &apiListener{socket: boundAt{addr: tc.addr}}}
			if got := listeners.boxHostURL(boot, "node-0"); got != tc.want {
				t.Errorf("a direct box dials %q, want %q", got, tc.want)
			}
		})
	}
}

// boundAt is a socket that says it is bound at addr, for a case about what a
// node derives from where it bound rather than about the bind.
type boundAt struct {
	net.Listener
	addr net.Addr
}

func (b boundAt) Addr() net.Addr { return b.addr }

// LOOPBACK FOR A LISTENER ON EVERY INTERFACE, ITS OWN ADDRESS OTHERWISE. A
// socket bound to every interface answers on loopback, which no network
// policy between the host and itself can refuse; one bound to a single
// address answers only there, so loopback would be refused.
func TestALoopbackURLIsWhereThisHostDialsTheSocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		addr net.Addr
		want string
	}{
		{"every IPv4 interface", &net.TCPAddr{IP: net.IPv4zero, Port: 8080}, "http://127.0.0.1:8080"},
		{"every IPv6 interface", &net.TCPAddr{IP: net.IPv6unspecified, Port: 8080}, "http://127.0.0.1:8080"},
		{"no address at all", &net.TCPAddr{Port: 8080}, "http://127.0.0.1:8080"},
		{"one private address", &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 8080}, "http://10.0.0.5:8080"},
		{"IPv6 loopback", &net.TCPAddr{IP: net.IPv6loopback, Port: 8080}, "http://[::1]:8080"},
		{"not TCP", &net.UnixAddr{Name: "/run/crewlet.sock", Net: "unix"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := loopbackURL(tc.addr); got != tc.want {
				t.Errorf("loopbackURL(%v) = %q, want %q", tc.addr, got, tc.want)
			}
		})
	}
}
