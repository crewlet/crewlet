package mcpbridge_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/logging"
	crewletmcp "github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// The bridge is the one place a sandbox can reach a live seat's tools, so
// every case here is about a boundary: which credential admits a call, whose
// dispatch runs it, what survives a restart, and what a box keeps when its run
// is over.

// --- doubles ---------------------------------------------------------------

// stubTool records the arguments it was called with, so a case can assert what
// crossed the wire rather than only that something did.
type stubTool struct {
	name string
	out  string
	fail bool
	// err is a call that could not run at all: the turn torn down.
	err error

	mu   sync.Mutex
	args []map[string]any
}

func (s *stubTool) Name() string        { return s.name }
func (s *stubTool) Description() string { return s.name + " does a thing" }
func (s *stubTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":   map[string]any{"type": "integer"},
			"text": map[string]any{"type": "string"},
		},
	}
}

func (s *stubTool) Call(_ context.Context, args map[string]any) (tools.Result, error) {
	s.mu.Lock()
	s.args = append(s.args, args)
	s.mu.Unlock()
	if s.err != nil {
		return tools.Result{}, s.err
	}
	out := s.out
	if out == "" {
		out = s.name + " ok"
	}
	return tools.Result{Output: out, Failed: s.fail}, nil
}

func (s *stubTool) seen() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.args...)
}

// ledger records what a resume would read back.
type ledger struct {
	mu    sync.Mutex
	calls []mcpbridge.Call
	err   error
	// begun is every entry written ahead of a call, and withdrawn every one
	// taken back; beginErr, where set, is what every begin answers, writing
	// nothing.
	begun, withdrawn []mcpbridge.Begun
	beginErr         error
	// trail is every begin, record and withdrawal, in the order they reached
	// the ledger: "begin <tool>", "record <tool>" and "withdraw <tool>".
	trail []string

	// hold, where a case sets it before the session opens, holds every
	// record until it is closed, each saying so on holding first; beginHold
	// and beginHolding do the same for every begin.
	hold, holding           chan struct{}
	beginHold, beginHolding chan struct{}
}

func (l *ledger) Begin(_ context.Context, _ string, b mcpbridge.Begun) error {
	if l.beginHold != nil {
		l.beginHolding <- struct{}{}
		<-l.beginHold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.beginErr != nil {
		return l.beginErr
	}
	l.begun = append(l.begun, b)
	l.trail = append(l.trail, "begin "+b.Name)
	return nil
}

func (l *ledger) Record(_ context.Context, _ string, c mcpbridge.Call) error {
	if l.hold != nil {
		l.holding <- struct{}{}
		<-l.hold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.calls = append(l.calls, c)
	l.trail = append(l.trail, "record "+c.Name)
	return nil
}

func (l *ledger) Withdraw(_ context.Context, _ string, b mcpbridge.Begun) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.withdrawn = append(l.withdrawn, b)
	l.trail = append(l.trail, "withdraw "+b.Name)
	return nil
}

// order is every begin, record and withdrawal the ledger took, in order
// ([ledger.trail]).
func (l *ledger) order() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.trail...)
}

// entries is every entry written ahead of a call, and withdrawals every one
// taken back.
func (l *ledger) entries() []mcpbridge.Begun {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]mcpbridge.Begun(nil), l.begun...)
}

func (l *ledger) withdrawals() []mcpbridge.Begun {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]mcpbridge.Begun(nil), l.withdrawn...)
}

func (l *ledger) rows() []mcpbridge.Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]mcpbridge.Call(nil), l.calls...)
}

// denyGuard refuses one tool, standing in for the required-skill gate.
type denyGuard struct{ tool, reason string }

func (g denyGuard) Check(name, _ string) string {
	if name == g.tool {
		return g.reason
	}
	return ""
}

func (g denyGuard) Observe(string, toolargs.Args) {}

// --- fixture ---------------------------------------------------------------

type fixture struct {
	bridge  *mcpbridge.Bridge
	server  *httptest.Server
	session *mcpbridge.Session
	surface *tools.Surface
	ledger  *ledger
	byName  map[string]*stubTool
}

// bridgeFor is [mcpbridge.New] for a keyring a case expects to be usable.
func bridgeFor(t *testing.T, opts mcpbridge.Options) *mcpbridge.Bridge {
	t.Helper()
	bridge, err := mcpbridge.New(opts)
	if err != nil {
		t.Fatalf("mcpbridge.New: %v", err)
	}
	return bridge
}

// newFixture wires a bridge over a two-tool surface and serves it.
func newFixture(t *testing.T, offer ...string) *fixture {
	t.Helper()
	reg := tools.NewRegistry()
	byName := map[string]*stubTool{}
	// REGISTERED WITH THEIR HINTS, which the bridge advertises, and two
	// different ones, so a case can tell a read from a write on the wire.
	hints := map[string]tools.Annotations{
		"read_page": {ReadOnly: crewletmcp.Yes, Idempotent: crewletmcp.Yes},
		"post_message": {
			ReadOnly: crewletmcp.No, Destructive: crewletmcp.No,
			OpenWorld: crewletmcp.Yes,
		},
	}
	for _, name := range []string{"read_page", "post_message"} {
		tool := &stubTool{name: name}
		if err := reg.RegisterWith(tool, tools.OriginBuiltin,
			hints[name]); err != nil {

			t.Fatalf("Register(%s): %v", name, err)
		}
		byName[name] = tool
	}
	if err := reg.Register(whoami{}, tools.OriginBuiltin); err != nil {
		t.Fatalf("Register(whoami): %v", err)
	}
	f := &fixture{ledger: &ledger{}, byName: byName}
	if len(offer) == 0 {
		offer = []string{"read_page", "post_message"}
	}
	f.surface = tools.NewSurface("execute", reg.Snapshot(), offer).ForTurn(seatTurn())
	f.bridge = bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key")})
	f.session = &mcpbridge.Session{
		RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Engineer",
		Surface: f.surface, Ledger: f.ledger,
	}

	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", f.bridge.Handler())
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// open registers the session and returns the URL a box would dial.
func (f *fixture) open(t *testing.T) string {
	t.Helper()
	f.bridge = bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: f.server.URL,
	})
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", f.bridge.Handler())
	f.server.Config.Handler = mux
	return f.bridge.Open(t.Context(), f.session)
}

// dial connects an MCP client as a box's harness does, re-reading the tool list
// when the server says it changed, so an activation's held answer is let go by
// the re-list.
func dial(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(ctx context.Context, req *mcp.ToolListChangedRequest) {
			_, _ = req.Session.ListTools(ctx, nil)
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// HTTPClient IS NOT OPTIONAL: unset, the SDK uses http.DefaultClient, which
	// every httptest.Server.Close in this binary sweeps
	// ([github.com/crewlet/crewlet/internal/httpx/httpxtest]). This helper
	// holds a URL, not a server, so it owns a pool.
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: url, HTTPClient: httpxtest.Pool(t),
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func callTool(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// --- the credential --------------------------------------------------------

// A BOX HOLDS NO API TOKEN, and giving it one would hand a sandbox the
// credential that reads the whole company. What admits a call is the per-run
// token in the path, and nothing else.
func TestOnlyAMintedTokenReachesASession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	url := f.open(t)
	if url == "" {
		t.Fatal("no endpoint was minted")
	}
	if !strings.HasPrefix(url, f.server.URL+mcpbridge.PathPrefix) {
		t.Fatalf("endpoint = %q", url)
	}

	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"forged", "v1.run-1.99999999999.notasignature", http.StatusUnauthorized},
		{"malformed", "garbage", http.StatusUnauthorized},
		{"another run's shape", "v1.run-2.99999999999.x", http.StatusUnauthorized},
		// No token matches no route (the pattern requires a segment): 404,
		// not 401, since nothing is at that address to be unauthorized for.
		{"absent", "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := f.server.Client().Post(f.server.URL+mcpbridge.PathPrefix+tc.token,
				"application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			if err != nil {
				t.Fatalf("post: %v", err)
			}
			defer res.Body.Close()
			if res.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", res.StatusCode, tc.want)
			}
		})
	}
}

// A CLOSED RUN'S TOKEN IS WORTH NOTHING. Two gates stand behind the endpoint —
// the signature says the token was minted by this fleet, the session map says
// the run is still going — and without the second a box that outlived its run
// keeps a working key to a live seat's tools.
func TestATokenForAFinishedRunIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	url := f.open(t)
	// It works while the run is live.
	sess := dial(t, url)
	if res := callTool(t, sess, "read_page", map[string]any{}); res.IsError {
		t.Fatalf("a live run's call failed: %s", text(res))
	}
	_ = sess.Close()

	f.bridge.Close("run-1")
	if f.bridge.Live() != 0 {
		t.Fatalf("%d sessions after a close", f.bridge.Live())
	}
	res, err := f.server.Client().Post(url, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a finished run's token still worked: %d", res.StatusCode)
	}
}

// CLOSING IS IDEMPOTENT, because the paths that call it are: the completion
// path, the failure path and the boot sweep each have to be safe to run over a
// run the others already finished.
func TestClosingTwiceIsSafe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.open(t)
	f.bridge.Close("run-1")
	f.bridge.Close("run-1")
	f.bridge.Close("never-existed")
	if f.bridge.Live() != 0 {
		t.Errorf("%d sessions live", f.bridge.Live())
	}
}

// A KEYRING THAT CANNOT SIGN FOR THE FLEET BUILDS NO BRIDGE: with a per-process
// key, a peer a misrouted call reaches could not tell a token its fleet signed
// from a forged one. Every node holds a keyring, so arriving without one is a
// wiring mistake, refused by name at both entrances. [mcpbridge.Build] with
// neither a base nor a host URL still builds and refuses nothing: a node no box
// can dial binds no listener, which is not a keyring question.
//
// Mutation: add a per-process fallback to runtoken.New and every row builds a
// bridge.
func TestAKeyringThatCannotSignBuildsNoBridge(t *testing.T) {
	t.Parallel()
	const base = "https://engine.example.com"
	for name, material := range map[string]runtoken.Material{
		"no keys":             {},
		"an active id unheld": {ActiveID: "k9", Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "m"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if b, err := mcpbridge.New(mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: material}); !errors.Is(err, runtoken.ErrNoKeyring) || b != nil {
				t.Errorf("New = %v, %v, want ErrNoKeyring and no bridge", b, err)
			}
			if b, err := mcpbridge.Build(base, material, "", fleettime.New(nil, nil)); !errors.Is(err, runtoken.ErrNoKeyring) || b != nil {
				t.Errorf("Build = %v, %v, want ErrNoKeyring and no bridge", b, err)
			}
			// THE CONTROL: with no address at all nothing is built,
			// whatever the keyring, and that is a configuration rather
			// than a refusal.
			if b, err := mcpbridge.Build("", material, "", fleettime.New(nil, nil)); err != nil || b != nil {
				t.Errorf("Build with no base URL = %v, %v, want nothing and no error", b, err)
			}
		})
	}
	// A usable keyring builds one, so the rows above are refused for the
	// keyring and not for something else Build dislikes.
	if b, err := mcpbridge.Build(base, runtoken.OneKey("k1", "m"), "", fleettime.New(nil, nil)); err != nil || b == nil {
		t.Fatalf("Build with a usable keyring = %v, %v, want a bridge", b, err)
	}
}

// A BOX ON THE NODE'S OWN HOST DIALS THE NODE'S OWN LISTENER: a `direct` run is
// a process of this host, so the quickstart's company (one `direct` cell, no
// CREWLET_MCP_BRIDGE_URL) bridges on that alone. A box in any other cell cannot
// dial the host's loopback, so it gets the variable's address or nothing. A
// host box prefers loopback even where both are set: the variable may route
// through a load balancer to any peer.
//
// Mutation: drop hostURL from Build and the host-only row builds nothing; give
// Reaches the host URL for every box and the container row dials loopback;
// prefer the base URL for a host box and the both-set row does.
func TestABoxOnTheHostDialsTheNodesOwnListener(t *testing.T) {
	t.Parallel()
	const host, base = "http://127.0.0.1:8080", "https://engine.example.com"
	for _, tc := range []struct {
		name string
		// base is the variable as the engine parsed it, "" where it is unset.
		base          string
		host          string
		onHost, other string
	}{
		{"the host URL alone", "", host, host, ""},
		{"the variable alone", base, "", base, base},
		{"both", base, host, host, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := mcpbridge.Build(tc.base, runtoken.OneKey("k", "k"), tc.host, fleettime.New(nil, nil))
			if err != nil || b == nil {
				t.Fatalf("Build = %v, %v, want a bridge", b, err)
			}
			if got := b.Reaches(true); got != tc.onHost {
				t.Errorf("a box on the host dials %q, want %q", got, tc.onHost)
			}
			if got := b.Reaches(false); got != tc.other {
				t.Errorf("a box off the host dials %q, want %q", got, tc.other)
			}
			_ = b.Handler()
			for _, onHost := range []bool{true, false} {
				want := tc.other
				if onHost {
					want = tc.onHost
				}
				endpoint := b.Open(t.Context(), &mcpbridge.Session{
					RunID: fmt.Sprintf("run-%t", onHost), Launch: "job-1", Handle: "dev",
					Surface: emptySurface(), OnHost: onHost,
				})
				switch {
				case want == "" && endpoint != "":
					t.Errorf("on host %t: minted %q with no address that box can dial", onHost, endpoint)
				case want != "" && !strings.HasPrefix(endpoint, want+mcpbridge.PathPrefix):
					t.Errorf("on host %t: endpoint %q, want it under %q", onHost, endpoint, want)
				}
			}
		})
	}
}

// A DEPLOYMENT WHOSE API IS NOT REACHABLE FROM A BOX cannot bridge, and the
// honest answer is an empty endpoint the caller can refuse the launch on —
// not a run that starts and fails on its first tool call.
//
// AND NOTHING IS REGISTERED FOR IT. The minted token is the only way to reach
// a session, so one registered with no endpoint is a live surface nothing can
// dispatch to — and the caller, reading the empty answer as a refusal, never
// launches the run whose end would have closed it.
func TestNoBaseURLMintsNoEndpointAndHoldsNoSession(t *testing.T) {
	t.Parallel()
	b := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "k")})
	// Mounted, so the missing base URL is the only reason to refuse.
	_ = b.Handler()
	if url := b.Open(t.Context(), &mcpbridge.Session{
		RunID: "run-1", Launch: "job-1", Surface: emptySurface(),
	}); url != "" {
		t.Errorf("endpoint = %q, want empty", url)
	}
	if b.Live() != 0 {
		t.Errorf("%d sessions live for a run that was refused and will never be closed", b.Live())
	}
}

// A JOB'S TOKEN IS GOOD FOR AS LONG AS ITS OPENING, WHATEVER A CLOCK READS: a
// month after its launch, which stands as well for a node whose clock reads
// that far ahead and for a run working past its turn's cap before its
// collection, a request on the token its launch minted is served; once its
// opening closes, as the run's end or the collection after its cap closes it,
// the token is refused. IN A BUBBLE, whose clock the bridge reads. Why: the
// package doc's "A job's token ends with its opening".
//
// Mutation: mint the job's tokens with any expiry of their own, and the
// request a month on is refused.
func TestAJobsTokenIsGoodForAsLongAsItsOpeningWhateverAClockReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := openBubbled(t, &ledger{})
		mux := http.NewServeMux()
		mux.Handle(mcpbridge.PathPrefix+"{token}", b.bridge.Handler())
		initialize := func() *httptest.ResponseRecorder {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, b.url,
				strings.NewReader(initializeRequest))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			answer := httptest.NewRecorder()
			mux.ServeHTTP(answer, req)
			return answer
		}

		time.Sleep(30 * 24 * time.Hour)
		if got := initialize(); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"protocolVersion"`) {
			t.Fatalf("a month on, a request on the job's token was answered %d %q, want its session opened",
				got.Code, strings.TrimSpace(got.Body.String()))
		}
		b.bridge.Close("run-1")
		mcpbridge.AwaitClosing(b.bridge)
		if got := initialize(); got.Code != http.StatusUnauthorized {
			t.Errorf("once its opening closed, a request on the job's token was answered %d, want 401", got.Code)
		}
	})
}

// --- the dispatch is the seat's own ----------------------------------------

func TestABridgedCallRunsTheSeatsTool(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sess := dial(t, f.open(t))

	res := callTool(t, sess, "read_page", map[string]any{"text": "hello"})
	if res.IsError {
		t.Fatalf("call failed: %s", text(res))
	}
	if got := text(res); got != "read_page ok" {
		t.Errorf("output = %q", got)
	}
	seen := f.byName["read_page"].seen()
	if len(seen) != 1 || seen[0]["text"] != "hello" {
		t.Errorf("the tool saw %+v", seen)
	}
}

// A LARGE ID SURVIVES. Go's default JSON decode turns every number into a
// float64, which silently rounds an issue id past 2^53 — and the tool then
// updates a different issue. The bridge decodes through json.Number.
func TestALargeIdIsNotRounded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sess := dial(t, f.open(t))

	const exact = "9007199254740993" // 2^53 + 1
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "read_page", Arguments: map[string]any{"id": mustNumber(t, exact)},
	}); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	seen := f.byName["read_page"].seen()
	if len(seen) != 1 {
		t.Fatalf("the tool ran %d times", len(seen))
	}
	if got := literal(seen[0]["id"]); got != exact {
		t.Errorf("id = %s, want %s — the value was rounded in transit", got, exact)
	}
}

// A TOOL NOT ON THE SURFACE IS A FAILED RESULT, not a protocol error: the
// caller asked for something it cannot have, which is a thing to tell it about.
func TestAToolTheSeatDoesNotOfferIsRefusedAsAResult(t *testing.T) {
	t.Parallel()
	// The surface offers one of the two registered tools, so the other is
	// reachable-but-not-offered — the case the model can act on.
	f := newFixture(t, "read_page")
	sess := dial(t, f.open(t))

	// It is not even advertised.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "post_message" {
			t.Fatal("a tool the surface does not offer was advertised")
		}
	}
	// And calling it anyway does not run it.
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "post_message"})
	if err == nil && !res.IsError {
		t.Fatal("an unoffered tool ran")
	}
	if len(f.byName["post_message"].seen()) != 0 {
		t.Error("the tool ran despite not being offered")
	}
}

// THE SKILL GUARD IS THE SEAT'S, and it holds over the bridge. A second
// implementation here would drift, and it would drift on the security half —
// so the guard is the one the turn installed on its own surface.
func TestTheSeatsSkillGuardHoldsOverTheBridge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.session.Surface = f.surface.WithGuard(denyGuard{
		tool: "post_message", reason: "load the posting skill first",
	})
	sess := dial(t, f.open(t))

	res := callTool(t, sess, "post_message", map[string]any{})
	if !res.IsError || !strings.Contains(text(res), "posting skill") {
		t.Fatalf("the guard did not refuse the call: %+v", res)
	}
	if len(f.byName["post_message"].seen()) != 0 {
		t.Error("a guarded tool ran anyway")
	}
	// The refusal is RECORDED, so an operator sees the run spent a call
	// here rather than that the tool silently did nothing.
	rows := f.ledger.rows()
	if len(rows) != 1 || !rows[0].Failed {
		t.Errorf("the refusal is not in the ledger: %+v", rows)
	}
}

// A FAILING TOOL IS A FAILED RESULT WITH ITS OUTPUT, not a dropped call: the
// caller reads the reason and can act on it.
func TestAFailingToolComesBackWithItsReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.byName["post_message"].fail = true
	f.byName["post_message"].out = "the channel is archived"
	sess := dial(t, f.open(t))

	res := callTool(t, sess, "post_message", map[string]any{})
	if !res.IsError || text(res) != "the channel is archived" {
		t.Fatalf("result = %+v / %q", res.IsError, text(res))
	}
}

// A CALL THAT COULD NOT RUN AT ALL IS TOLD IN WORDS OF ITS OWN (the run's turn
// was torn down), never the Go error's text, which tells the box's model
// nothing.
//
// Mutation: put the error's text back into the refused answer and this fails.
func TestACallThatCouldNotRunIsToldInWordsNotItsError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.byName["post_message"].err = fmt.Errorf("toolloop: %w", context.Canceled)
	sess := dial(t, f.open(t))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "post_message",
		Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("a call that could not run failed the protocol: %v", err)
	}
	if said := text(res); !strings.Contains(said, "the turn you are working for has ended") ||
		strings.Contains(said, "context canceled") || strings.Contains(said, "toolloop") {
		t.Errorf("a call that could not run was told %q", said)
	}
}

// statusTool takes a closed set, so a case can tell the spelling a model sent
// from the one its tool reads.
type statusTool struct{ stubTool }

func (*statusTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"status": map[string]any{"type": "string", "enum": []any{"draft", "published"}},
		"note":   map[string]any{"type": "string"},
	}}
}

// AN EXECUTOR RUN'S CALL IS HELD TO ITS TOOL'S SCHEMA OVER THE BRIDGE
// (ADR-0059), by the surface's one path ([tools.Invoke]), no check of the
// bridge's own: the tool reads a closed set's member as its schema spells it;
// an answer outside its schema carries the note to the harness and onto the
// run's durable record; a value the tool would misread is refused before it
// runs, and recorded. The record keeps the model's spelling, which a resume
// reads back canonically (internal/agent/runner's seedCalls).
//
// Mutation: answer with the tool's own output rather than the surface's
// rendered one and the note reaches neither harness nor record; call the tool
// directly from the surface and the misread runs.
func TestABridgedCallIsHeldToItsToolsSchema(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reg := tools.NewRegistry()
	status := &statusTool{stubTool{name: "set_status"}}
	if err := reg.RegisterWith(status, tools.OriginBuiltin,
		tools.Annotations{ReadOnly: crewletmcp.No}); err != nil {
		t.Fatal(err)
	}
	f.session.Surface = tools.NewSurface("execute", reg.Snapshot(), []string{"set_status"}).
		ForTurn(seatTurn())
	sess := dial(t, f.open(t))

	res := callTool(t, sess, "set_status", map[string]any{"status": " Draft", "tittle": "x"})
	if res.IsError {
		t.Fatalf("the call failed: %s", text(res))
	}
	if seen := status.seen(); len(seen) != 1 || seen[0]["status"] != "draft" {
		t.Errorf("the tool read %+v, want the status as its schema spells it", seen)
	}
	const note = "\n\nNote: set_status ran, but these arguments are outside its schema"
	if got := text(res); !strings.HasPrefix(got, "set_status ok"+note) ||
		!strings.Contains(got, "`tittle` is not an argument") {
		t.Errorf("the harness was answered %q, want the output and the note on the unknown argument", got)
	}

	refused := callTool(t, sess, "set_status", map[string]any{"note": map[string]any{"x": 1}})
	if !refused.IsError || !strings.Contains(text(refused), "set_status did not run") {
		t.Errorf("a misread was answered %+v / %q", refused.IsError, text(refused))
	}
	if len(status.seen()) != 1 {
		t.Error("the tool ran on a value it would misread")
	}

	rows := f.ledger.rows()
	if len(rows) != 2 {
		t.Fatalf("%d rows, want both calls: %+v", len(rows), rows)
	}
	if !strings.HasPrefix(rows[0].Output, "set_status ok"+note) || rows[0].Args["status"] != " Draft" {
		t.Errorf("the record is %+v, want the noted answer and the model's own spelling", rows[0])
	}
	if !rows[1].Failed || !strings.Contains(rows[1].Output, "set_status did not run") {
		t.Errorf("the refusal's record is %+v", rows[1])
	}
}

// --- the durable ledger ----------------------------------------------------

// EVERY BRIDGED CALL IS RECORDED AS IT IS MADE, not at the turn's end as a
// native tool loop's: a bridged run outlives its launching turn and can outlive
// the process, and a restart mid-run would leave the reviewer no tool log.
func TestEveryBridgedCallIsRecordedWhereAResumeCanReadIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sess := dial(t, f.open(t))

	callTool(t, sess, "read_page", map[string]any{"text": "one"})
	callTool(t, sess, "post_message", map[string]any{"text": "two"})

	rows := f.ledger.rows()
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2: %+v", len(rows), rows)
	}
	if rows[0].Name != "read_page" || rows[1].Name != "post_message" {
		t.Errorf("rows are not in call order: %+v", rows)
	}
	if rows[0].Args["text"] != "one" || rows[0].Output != "read_page ok" {
		t.Errorf("the row does not carry the call: %+v", rows[0])
	}
}

// A RECORDED CALL CARRIES THE IDENTITY IT WAS ADMITTED UNDER. The call log
// counts a call by its canonical arguments' digest, and the record a later
// segment seeds that log from may keep the arguments only in part, so the
// record carries the admission's digest, taken before anything is cut. The call
// here sends a null its schema does not declare, which the canonical form
// drops, so the canonical digest and the as-sent one differ.
//
// Mutation: record no digest, or the as-sent one, and a differently spelt
// repeat ("Draft" after "draft") is seeded as another call and writes twice.
func TestARecordedCallCarriesTheIdentityItWasAdmittedUnder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sess := dial(t, f.open(t))

	sent := map[string]any{"text": "two", "id": nil}
	callTool(t, sess, "post_message", sent)
	rows := f.ledger.rows()
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1: %+v", len(rows), rows)
	}
	want := turnctx.ArgsDigest(f.surface.ArgsOf("post_message", sent).Map())
	asSent := turnctx.ArgsDigest(sent)
	if want == asSent {
		t.Fatal("the spelling sent is canonical already, so the case tells the two digests apart nowhere")
	}
	if rows[0].Digest == "" || rows[0].Digest != want {
		t.Errorf("the recorded call carries identity %q, want the admission's %q (the arguments as sent "+
			"digest to %q)", rows[0].Digest, want, asSent)
	}
}

// workingTool is a call whose own work makes calls of the run's, as a
// `delegate`'s workers do: on a fork of the call's own log, absorbed back.
type workingTool struct{}

func (workingTool) Name() string               { return "delegate" }
func (workingTool) Description() string        { return "runs workers" }
func (workingTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (workingTool) Call(context.Context, map[string]any) (tools.Result, error) {
	return tools.Result{Output: "no turn"}, nil
}

func (workingTool) CallForTurn(_ context.Context, turn *turnctx.Turn, _ map[string]any) (tools.Result, error) {
	worker := turn.CallLog().Fork()
	worker.Record("leave_channel", toolargs.Of(nil, map[string]any{"channel": "R"}))
	turn.CallLog().Absorb(worker)
	return tools.Result{Output: "the workers are done"}, nil
}

// WHAT A CALL'S OWN WORK RECORDED RIDES ITS RECORD. A bridged `delegate` runs
// its workers on forks of the run's call log, absorbed as it returns; no record
// is a worker's, so the `delegate`'s carries their identities, and a later
// segment seeded from it counts a worker's call as the run did.
//
// Mutation: record the call without what its work added, and a resumed run's
// log is short of the worker's calls.
func TestWhatACallsOwnWorkRecordedRidesItsRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reg := tools.NewRegistry()
	if err := reg.Register(workingTool{}, tools.OriginBuiltin); err != nil {
		t.Fatal(err)
	}
	turn := seatTurn()
	turn.Calls = turnctx.NewCallLog()
	f.surface = tools.NewSurface("execute", reg.Snapshot(), []string{"delegate"}).ForTurn(turn)
	f.session.Surface = f.surface
	sess := dial(t, f.open(t))

	callTool(t, sess, "delegate", map[string]any{})
	rows := f.ledger.rows()
	want := toolloop.Called{Tool: "leave_channel", Digest: turnctx.ArgsDigest(map[string]any{"channel": "R"})}
	if len(rows) != 1 || len(rows[0].Absorbed) != 1 || rows[0].Absorbed[0] != want {
		t.Fatalf("the delegate's record is %+v, want it carrying the worker's call %+v", rows, want)
	}
}

// breakingTool is a call whose own work makes a call of the run's, on the
// call's own log, and then breaks, as a `delegate` whose fan-out panicked
// after a worker's call would.
type breakingTool struct{ workingTool }

func (breakingTool) CallForTurn(_ context.Context, turn *turnctx.Turn, _ map[string]any) (tools.Result, error) {
	worker := turn.CallLog().Fork()
	worker.Record("leave_channel", toolargs.Of(nil, map[string]any{"channel": "R"}))
	turn.CallLog().Absorb(worker)
	panic("the fan-out broke")
}

// AND IT RIDES THE RECORD OF A CALL THE BRIDGE ANSWERED IN ITS PLACE: one that
// panicked, or whose tool asked to park a loop the box's harness lacks. The
// run's log absorbed their work all the same, so their record carries it, or a
// later segment's log is short of a worker's call the run counted.
//
// Mutation: answer a panicked or parking call with a result that drops what its
// work absorbed, or let the surface lose it to the panic, and the record
// carries none of it.
func TestWhatACallsOwnWorkRecordedRidesTheRecordTheBridgeAnswersInItsPlace(t *testing.T) {
	t.Parallel()
	want := toolloop.Called{Tool: "leave_channel", Digest: turnctx.ArgsDigest(map[string]any{"channel": "R"})}
	for name, tc := range map[string]struct {
		tool  tools.Callable
		parks bool
	}{
		"a call that panicked":     {tool: breakingTool{}},
		"a call that asks to park": {tool: workingTool{}, parks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			reg := tools.NewRegistry()
			if err := reg.Register(tc.tool, tools.OriginBuiltin); err != nil {
				t.Fatal(err)
			}
			turn := seatTurn()
			turn.Calls = turnctx.NewCallLog()
			f.surface = tools.NewSurface("execute", reg.Snapshot(), []string{"delegate"}).ForTurn(turn)
			f.session.Surface = f.surface
			if tc.parks {
				f.session.Surface = parking{Surface: f.surface, parks: map[string]bool{"delegate": true}}
			}
			sess := dial(t, f.open(t))

			if res := callTool(t, sess, "delegate", map[string]any{}); !res.IsError {
				t.Fatalf("the bridge answered %s, want the call refused in its place", text(res))
			}
			rows := f.ledger.rows()
			if len(rows) != 1 || len(rows[0].Absorbed) != 1 || rows[0].Absorbed[0] != want {
				t.Fatalf("the delegate's record is %+v, want it carrying the worker's call %+v", rows, want)
			}
		})
	}
}

// A LOST LEDGER ROW COSTS ONE LINE OF EVIDENCE. Failing the call instead would
// tell a harness to retry work that has already happened — the
// duplicate-side-effect failure the whole delivery machinery exists to stop.
func TestALedgerFailureDoesNotFailTheCall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.ledger.err = errors.New("the store is unreachable")
	sess := dial(t, f.open(t))

	res := callTool(t, sess, "read_page", map[string]any{})
	if res.IsError {
		t.Fatalf("a ledger failure failed the call: %s", text(res))
	}
	if len(f.byName["read_page"].seen()) != 1 {
		t.Error("the tool did not run")
	}
}

// A RUN WITH NO LEDGER still works: that is a run whose whole life is one
// process, which needs nothing durable to resume from.
func TestARunWithNoLedgerStillDispatches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.session.Ledger = nil
	sess := dial(t, f.open(t))
	if res := callTool(t, sess, "read_page", map[string]any{}); res.IsError {
		t.Fatalf("call failed: %s", text(res))
	}
}

// --- what the caller is offered --------------------------------------------

// CLOSING A RUN ENDS THE MCP SESSIONS ITS BOX HOLDS, not only the bridge's map
// entry: the SDK keeps a session (and through its handlers the seat's live
// surface) until a DELETE or an idle clock, and a box torn down mid-run sends
// nothing, so every run served would pin its surface for the process's life.
func TestClosingARunEndsTheBoxesOpenSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	url := f.open(t)
	sess := dial(t, url)
	// AT LEAST one: the SDK client's capability probe (SEP-2575
	// server/discover, before initialize) opens a server session the SDK never
	// retires, another reason the close must reap everything the server holds.
	if n := f.session.Connections(); n == 0 {
		t.Fatal("no MCP session on a run with a connected box")
	}

	f.bridge.Close("run-1")
	if n := f.session.Connections(); n != 0 {
		t.Errorf("%d MCP sessions survive the run's close", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err == nil {
		t.Error("a box's session outlived its run")
	}
}

// A RUN OPENED AGAIN UNDER ITS OWN ID is a relaunch (a resumed executor back in
// a box under its turn id), which the coordinator does not end. So the earlier
// session is closed HERE: a box still holding it must not keep a working key to
// the new run's surface, and nothing else would release it.
func TestReopeningARunReplacesItsEarlierSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.session
	dial(t, f.open(t))
	if n := first.Connections(); n == 0 {
		t.Fatal("no MCP session on the first run")
	}

	second := &mcpbridge.Session{
		RunID: "run-1", Launch: "job-2", Handle: "dev", Role: "Engineer",
		Surface: f.surface, Ledger: f.ledger,
	}
	url := f.bridge.Open(t.Context(), second)
	if n := first.Connections(); n != 0 {
		t.Errorf("the relaunched run's earlier session keeps %d box connections", n)
	}
	if f.bridge.Live() != 1 {
		t.Errorf("%d sessions live after a relaunch, want 1", f.bridge.Live())
	}
	if res := callTool(t, dial(t, url), "read_page", map[string]any{}); res.IsError {
		t.Errorf("the relaunched run cannot dispatch: %s", text(res))
	}
}

// AND ITS TOKEN STOPS WORKING. Closing the transport only ends a connection the
// box would reopen with its signed, unexpired URL; a token naming only the RUN
// would resolve to the run's new session, so the superseded box could drive
// the new round's surface and append to the call log the relaunch reset clears,
// re-delivering a message from a box nobody is collecting.
func TestASupersededBoxsTokenNoLongerResolves(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	stale := f.open(t)
	if res := callTool(t, dial(t, stale), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the first run could not dispatch: %s", text(res))
	}

	fresh := f.bridge.Open(t.Context(), &mcpbridge.Session{
		RunID: "run-1", Launch: "job-2", Handle: "dev", Role: "Engineer",
		Surface: f.surface, Ledger: f.ledger,
	})
	if fresh == stale {
		t.Fatal("the relaunched run was handed the superseded box's own URL")
	}
	res, err := f.server.Client().Post(stale, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a superseded box's token still reached a session: %d", res.StatusCode)
	}
	// The log tells the two misses apart: only the signed one is an operator's
	// problem, and only it may be warned about on a credential-free route.
	if _, reason := f.bridge.Miss(strings.TrimPrefix(stale, f.server.URL+mcpbridge.PathPrefix)); reason == "" {
		t.Error("a superseded token resolved")
	} else if !strings.Contains(reason, "relaunched") {
		t.Errorf("the miss does not say the run was relaunched: %s", reason)
	}
}

// A BOX'S TOKEN OUTLIVES THE PROCESS THAT MINTED IT. A detached run calls for as
// long as its harness runs, and the node may restart meanwhile: the new process
// holds no session until it takes the run's seat back and opens the run's JOB
// again, and the box's token, signed under the fleet keyring and naming no
// process, resolves to it. The reopened session numbers calls after the last
// one the run's row records.
//
// Mutation: name an opening by an id the process draws for itself and the
// restarted node refuses the box's every call; number a reopened session's
// calls from one and they sort among those made before the restart.
func TestABoxsTokenOutlivesTheProcessThatMintedIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	url := f.open(t)
	if res := callTool(t, dial(t, url), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the run could not dispatch before the restart: %s", text(res))
	}

	// THE RESTART: a fresh process at the same address, over the same fleet
	// keyring, holding nothing yet.
	restarted := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: f.server.URL,
	})
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", restarted.Handler())
	f.server.Config.Handler = mux
	token := strings.TrimPrefix(url, f.server.URL+mcpbridge.PathPrefix)
	if _, reason := restarted.Miss(token); !strings.Contains(reason, "taken the run's seat back") {
		t.Errorf("before the seat is recovered the miss does not say why: %q", reason)
	}

	// THE RECOVERY: the run's job opened again, on a surface rebuilt here.
	recovered := &ledger{}
	before := f.ledger.rows()
	if len(before) != 1 {
		t.Fatalf("%d calls recorded before the restart, want 1", len(before))
	}
	if again := restarted.Open(t.Context(), &mcpbridge.Session{
		RunID: "run-1", Launch: "job-1", LastSeq: before[0].Seq, Handle: "dev",
		Role: "Engineer", Surface: f.surface, Ledger: recovered,
	}); again == "" {
		t.Fatal("the recovered job's session was not opened")
	}
	if res := callTool(t, dial(t, url), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the box's own token does not reach the recovered session: %s", text(res))
	}
	rows := recovered.rows()
	if len(rows) != 1 || rows[0].Name != "read_page" {
		t.Fatalf("the recovered session recorded %+v, want the box's call", rows)
	}
	if rows[0].Seq != before[0].Seq+1 {
		t.Errorf("the first call after the recovery is #%d, want #%d: after the run's "+
			"last call before it", rows[0].Seq, before[0].Seq+1)
	}
}

// A REFUSED CALL IS LOGGED AT WHAT IT ASKS OF AN OPERATOR: debug for a token this
// fleet never signed, which anyone can send; info for a job whose session ended
// with its run, since every ending the engine makes closes the session before
// it ends the job and the box calls into that gap (a watched browser's frame
// every half second meets nearly every stop); a warning for a signed call no
// step of the engine's makes. Through a fleet the seat's holder says why, the
// relaying node only at debug; a line names the run only where its node
// verified the token.
//
// NOT PARALLEL: it installs the process's log sink. Mutation: warn on an ended
// job, inform on a replaced one, raise a forged token past debug, leave the
// holder's refusal to the relaying node, or name an unverified run: red.
func TestARefusedCallIsLoggedAtWhatItAsksOfAnOperator(t *testing.T) {
	const forgedToken = "v1.run-1.9999999999.notasignature"
	session := func(fx *fixture, job string) *mcpbridge.Session {
		return &mcpbridge.Session{RunID: "run-1", Launch: job, Handle: "dev", Role: "Engineer",
			Surface: fx.surface, Ledger: fx.ledger}
	}
	for _, tc := range []struct {
		name string
		// refused sets the case up and answers the URL a box's call is refused at.
		refused func(t *testing.T) string
		want    slog.Level
		// run is the run the line at that level names, "" where its node cannot
		// verify the token, and says what else it says.
		run  string
		says []string
	}{
		{"a forged token, through a fleet", func(t *testing.T) string {
			return newFleet(t, 2, 10*time.Second).members[0].server.URL + mcpbridge.PathPrefix + forgedToken
		}, slog.LevelDebug, "", []string{"forged"}},
		{"a forged token, on a node with no fleet", func(t *testing.T) string {
			return newFixture(t).server.URL + mcpbridge.PathPrefix + forgedToken
		}, slog.LevelDebug, "", []string{"forged"}},
		{"a job whose run ended, through a fleet", func(t *testing.T) string {
			fx, f := newFixture(t), newFleet(t, 2, 10*time.Second)
			url := f.takeOver(t, f.members[1], session(fx, "job-1"))
			f.members[1].bridge.Close("run-1")
			return url
		}, slog.LevelInfo, "run-1", []string{"the run has ended"}},
		{"a job a relaunch replaced, through a fleet", func(t *testing.T) string {
			fx, f := newFixture(t), newFleet(t, 2, 10*time.Second)
			url := f.takeOver(t, f.members[1], session(fx, "job-1"))
			if f.members[1].bridge.Open(t.Context(), session(fx, "job-2")) == "" {
				t.Fatal("the relaunch minted no endpoint")
			}
			return url
		}, slog.LevelWarn, "run-1", []string{"relaunched"}},
		{"a token its seat's holder cannot verify, through a fleet", func(t *testing.T) string {
			fx := newFixture(t)
			f := newFleetKeyed(t, coordmemory.New(), []runtoken.Material{
				runtoken.OneKey("k", "test-key"), runtoken.OneKey("k2", "other-key"),
			}, 10*time.Second)
			url := f.members[0].bridge.Open(t.Context(), session(fx, "job-1"))
			if url == "" {
				t.Fatal("the job's session was not opened")
			}
			// THE SEAT MOVES to a node whose keyring lacks the key the box's token names.
			f.hold(t, f.members[1])
			f.members[0].bridge.ReleaseSeat(seat())
			return url
		}, slog.LevelWarn, "", []string{"secrets.keys"}},
		{"a job whose run ended, on a node with no fleet", func(t *testing.T) string {
			fx := newFixture(t)
			url := fx.open(t)
			fx.bridge.Close("run-1")
			return url
		}, slog.LevelInfo, "run-1", []string{"no fleet"}},
		{"a job a relaunch replaced, on a node with no fleet", func(t *testing.T) string {
			fx := newFixture(t)
			url := fx.open(t)
			if fx.bridge.Open(t.Context(), session(fx, "job-2")) == "" {
				t.Fatal("the relaunch minted no endpoint")
			}
			return url
		}, slog.LevelWarn, "run-1", []string{"relaunched"}},
		{"the job's other token once its box started one session, through a fleet", func(t *testing.T) string {
			fx, f := newFixture(t), newFleet(t, 2, 10*time.Second)
			s := session(fx, "job-1")
			chosen := f.takeOver(t, f.members[1], s)
			other := f.members[1].bridge.FreshEndpoint(s)
			dialWith(t, chosen, nil)
			return other
		}, slog.LevelWarn, "run-1", []string{"other session"}},
		{"the job's other token once its box started one session, on a node with no fleet",
			func(t *testing.T) string {
				fx := newFixture(t)
				chosen := fx.open(t)
				other := fx.bridge.FreshEndpoint(fx.session)
				dial(t, chosen)
				return other
			}, slog.LevelWarn, "run-1", []string{"other session"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := tc.refused(t)
			logs := &syncBuffer{}
			logging.Configure(slog.LevelDebug, logging.FormatText, logs)
			t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
			res, err := httpxtest.Pool(t).Post(url, "application/json",
				strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
			if err != nil {
				t.Fatalf("POST: %v", err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("the call answered %d, want 401", res.StatusCode)
			}
			level, at := loudestUnresolved(t, logs.String())
			if len(at) != 1 || level != tc.want {
				t.Fatalf("mcp_bridge_unresolved was loudest at %v in %d line(s), want once at %v:\n%s",
					level, len(at), tc.want, logs.String())
			}
			switch {
			case tc.run == "" && strings.Contains(at[0], "run_id="):
				t.Errorf("the line names a run its node could not verify: %s", at[0])
			case tc.run != "" && !strings.Contains(at[0], "run_id="+tc.run):
				t.Errorf("the line does not name run %s: %s", tc.run, at[0])
			}
			for _, word := range tc.says {
				if !strings.Contains(at[0], word) {
					t.Errorf("the line does not say %q: %s", word, at[0])
				}
			}
		})
	}
}

// loudestUnresolved is the highest level logs say mcp_bridge_unresolved at, and
// its lines at that level: none where it was never said.
func loudestUnresolved(t *testing.T, logs string) (slog.Level, []string) {
	t.Helper()
	var loudest slog.Level
	var at []string
	for line := range strings.Lines(logs) {
		if !strings.Contains(line, "msg=mcp_bridge_unresolved") {
			continue
		}
		_, rest, _ := strings.Cut(line, "level=")
		word, _, _ := strings.Cut(rest, " ")
		var level slog.Level
		if err := level.UnmarshalText([]byte(word)); err != nil {
			t.Fatalf("a line whose level does not read (%v): %s", err, line)
		}
		switch {
		case len(at) == 0 || level > loudest:
			loudest, at = level, []string{line}
		case level == loudest:
			at = append(at, line)
		}
	}
	return loudest, at
}

// The handshake says WHICH SEAT this is, because it reaches the harness's
// own logs and a box that cannot tell one bridge from another is a box
// whose logs cannot be read.
func TestTheHandshakeNamesTheSeat(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sess := dial(t, f.open(t))
	impl := sess.InitializeResult().ServerInfo
	if !strings.Contains(impl.Title, "dev") || !strings.Contains(impl.Title, "Engineer") {
		t.Errorf("the handshake does not name the seat: %+v", impl)
	}
}

// mustNumber turns a decimal string into the JSON number a client sends.
func mustNumber(t *testing.T, s string) any {
	t.Helper()
	return jsonNumber(s)
}

type jsonNumber string

func (n jsonNumber) MarshalJSON() ([]byte, error) { return []byte(n), nil }

// literal renders a decoded argument exactly, so a rounded float shows as one
// rather than being re-formatted into the value it should have been.
func literal(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case interface{ String() string }:
		return t.String()
	default:
		return ""
	}
}

// A SESSION THAT CANNOT DISPATCH IS WORSE THAN NONE. Registered, it would
// answer a box's handshake and then take the process down on its first
// tools/list — one seat's wiring mistake becoming a fleet node's crash.
func TestAnIncompleteSessionIsRefusedRatherThanRegistered(t *testing.T) {
	t.Parallel()
	b := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "k"), BaseURL: "http://x"})
	// Mounted, so the incomplete session is the only reason to refuse.
	_ = b.Handler()
	for _, tc := range []struct {
		name    string
		session *mcpbridge.Session
	}{
		{"no run id", &mcpbridge.Session{Launch: "job-1", Handle: "dev", Surface: emptySurface()}},
		// NO JOB, and a token is minted for one: without it a relaunch's
		// box could not be told from its predecessor's, and a recovery
		// would have nothing to open the same session under.
		{"no job", &mcpbridge.Session{RunID: "run-1", Handle: "dev", Surface: emptySurface()}},
		// A JOB A TOKEN CANNOT CARRY: "~" ends the job in a token's subject
		// and "." ends the subject, so either would mint a token that names
		// some other job.
		{"a job with the subject's separator", &mcpbridge.Session{RunID: "run-1",
			Launch: "job~1", Handle: "dev", Surface: emptySurface()}},
		{"a job with the token's separator", &mcpbridge.Session{RunID: "run-1",
			Launch: "job.1", Handle: "dev", Surface: emptySurface()}},
		{"no surface", &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev"}},
		// A SURFACE NO TURN WAS BOUND TO names no seat, and every bridged
		// call acts as the run's seat — so it would answer the handshake
		// and then decide nothing it was asked.
		{"no seat", &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev",
			Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil)}},
		{"nothing at all", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if url := b.Open(t.Context(), tc.session); url != "" {
				t.Errorf("endpoint = %q, want empty", url)
			}
		})
	}
	if b.Live() != 0 {
		t.Errorf("%d incomplete sessions were registered", b.Live())
	}
}

// A RUN WHOSE TOKENS NO SURFACE WOULD REDACT OPENS NO SESSION: a subject
// holding what internal/redact ends a subject at (a dot in the run id), or
// running past redact.MaxReach, is unrecognisable by shape, and runtoken
// refuses to mint it. Both of a job's tokens are minted before anything is
// filed, so a job whose other token (a mark longer) does not fit is refused
// whole, leaving nothing live.
//
// Mutation: answer a token's refusal with an endpoint, or mint the other token
// only when it is asked for, and a refused job is handed one, or leaves its
// session live.
func TestARunWhoseTokensNoSurfaceWouldRedactOpensNoSession(t *testing.T) {
	t.Parallel()
	b := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"), BaseURL: "http://x"})
	// Mounted, so the run's tokens are the only reason to refuse.
	_ = b.Handler()
	session := func(run, launch string) *mcpbridge.Session {
		return &mcpbridge.Session{RunID: run, Launch: launch, Handle: "dev", Role: "Engineer",
			Surface: emptySurface()}
	}
	if url := b.Open(t.Context(), session("run.1", "job-1")); url != "" || b.Live() != 0 {
		t.Fatalf("a run id holding a dot opened a session at %q, %d live", url, b.Live())
	}
	// The subject a job's own token over run "run-1" carries, and from it
	// the run id whose own token's subject is exactly as long as redaction
	// reads, its other token's a mark longer.
	url := b.Open(t.Context(), session("run-1", "job-1"))
	parts := strings.Split(url[strings.LastIndexByte(url, '/')+1:], ".")
	if len(parts) != 5 {
		t.Fatalf("the job's token %q is no token", url)
	}
	live := b.Live()
	long := session("run-"+strings.Repeat("1", redact.MaxReach-len(parts[2])+1), "job-2")
	if url := b.Open(t.Context(), long); url != "" || b.Live() != live || b.FreshEndpoint(long) != "" {
		t.Errorf("a job whose other token runs past what redaction reads opened a session at %q, %d live "+
			"against %d", url, b.Live(), live)
	}
}

// A BRIDGE NOTHING REACHES OPENS NO SESSION. A node that serves no route
// (api.port 0) and has joined no fleet answers nothing a box could dial, so the
// box would launch with a tool server that refuses every connection. The same
// bridge opens the same session once a listener has taken its handler, or a
// bridge that always refused would pass.
func TestABridgeNothingReachesOpensNoSession(t *testing.T) {
	t.Parallel()
	b := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "k"), BaseURL: "http://x"})
	session := &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev", Surface: emptySurface()}
	if b.Reachable() {
		t.Fatal("a bridge nothing mounted or joined reports itself reachable")
	}
	if url := b.Open(t.Context(), session); url != "" {
		t.Errorf("endpoint = %q for a bridge nothing reaches, want empty", url)
	}
	if b.Live() != 0 {
		t.Errorf("%d sessions live on a bridge nothing reaches", b.Live())
	}

	_ = b.Handler()
	if !b.Reachable() {
		t.Fatal("building the handler did not make the bridge reachable")
	}
	if url := b.Open(t.Context(), session); url == "" {
		t.Error("a mounted bridge refused a complete session")
	}
	var unset *mcpbridge.Bridge
	if unset.Reachable() {
		t.Error("a nil bridge reports itself reachable")
	}
}

func emptySurface() *tools.Surface {
	return tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).
		ForTurn(seatTurn())
}

// seatTurn is the turn every fixture surface is bound to: a bridged run is one
// seat's executor, and the bridge acts as that seat on every call.
func seatTurn() *turnctx.Turn {
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "dev"}
	return &turnctx.Turn{
		RunID: "run-1", Seat: seat,
		Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seat}},
	}
}

// A TOKEN THIS FLEET SIGNED THAT NAMES NO SESSION HERE IS DIAGNOSABLE in the
// log, never the response: forged, expired and "that run is over" are three
// facts, and naming one tells an attacker the same. A node that joined no fleet
// holds the only sessions it can answer for, so a signed token it holds nothing
// for is a run that ended or one not yet taken back, never a forgery.
func TestAnUnresolvedTokenSaysWhyInTheLogNotTheResponse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// A session THIS node opened, then a PEER over the same fleet key that
	// has joined no fleet to find the session's holder in.
	endpoint := f.open(t)
	token := endpoint[strings.LastIndex(endpoint, "/")+1:]

	peer := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	})
	runID, reason := peer.Miss(token)
	if runID != "run-1" {
		t.Fatalf("the peer could not even name the run: %q", runID)
	}
	if !strings.Contains(reason, "no fleet") {
		t.Errorf("the reason does not say the node has no fleet to find the holder in: %q", reason)
	}

	// A FORGED token is the other reason, and names no run.
	forgedID, forgedReason := peer.Miss("v1.run-1.9999999999.notasignature")
	if forgedID != "" {
		t.Errorf("a forged token resolved to run %q", forgedID)
	}
	if !strings.Contains(forgedReason, "forged") || strings.Contains(forgedReason, "fleet") {
		t.Errorf("a forged token was blamed on anything but itself: %q", forgedReason)
	}
}

// TestTheBridgeAdvertisesTheHintsTheRegistryHolds: a harness's MCP client can
// ask a person before an irreversible call only from them, so the bridge
// advertises the read-only and open-world decisions the registry holds, not a
// bare name, description and schema.
func TestTheBridgeAdvertisesTheHintsTheRegistryHolds(t *testing.T) {
	t.Parallel()
	sess := dial(t, newFixture(t).open(t))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	listed, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	seen := map[string]*mcp.ToolAnnotations{}
	for _, tool := range listed.Tools {
		seen[tool.Name] = tool.Annotations
	}
	read, held := seen["read_page"]
	if !held {
		t.Fatal("read_page was not advertised")
	}
	if read == nil || !read.ReadOnlyHint {
		t.Fatalf("read_page advertises %+v — a client cannot tell it from a "+
			"write, which is the only thing it has to ask a person on", read)
	}
	write, held := seen["post_message"]
	if !held {
		t.Fatal("post_message was not advertised")
	}
	switch {
	case write == nil:
		t.Fatal("post_message advertises no hints at all")
	case write.ReadOnlyHint:
		t.Fatal("a write advertises read-only")
	case write.OpenWorldHint == nil || !*write.OpenWorldHint:
		t.Fatalf("post_message's open-world hint is %v — an absent one is "+
			"what makes a private write read as a shared one",
			write.OpenWorldHint)
	}
}
