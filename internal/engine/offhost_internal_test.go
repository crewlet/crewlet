package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/remotetest"
)

// A REMOTE BOX IS HANDED THE ENGINE'S ADDRESSES AS WRITTEN, so a launch into the
// remote cell is refused where the bridge's is this host's loopback, naming the
// variable, and goes ahead where it is the fleet's routable address. Mutation:
// drop the off-host refusal, and the loopback row launches a box that can never
// call a tool.
func TestARemoteLaunchIsRefusedALoopbackAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		base   string
		refuse bool
	}{
		"the fleet's address":    {base: "https://crewlet.example.com"},
		"this host's loopback":   {base: "http://127.0.0.1:8080", refuse: true},
		"a name under localhost": {base: "http://engine.localhost:8080", refuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code",
				model: "claude-golden", runIn: config.PlacementRemote})
			e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{
				Material: runtoken.OneKey("k", "test-key"), BaseURL: tc.base,
			}))
			l := launcherOn(e, c, seat, "t1")
			_, err := l.LaunchExecutor(t.Context(), launchRequest(l, nil))
			if !tc.refuse {
				if err != nil {
					t.Fatalf("a remote box with the fleet's address to dial was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), mcpbridge.BaseURLVar) {
				t.Fatalf("a remote launch with a loopback bridge = %v, want a refusal naming %s", err, mcpbridge.BaseURLVar)
			}
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
				t.Errorf("the refusal is classed %q, want configuration", why)
			}
			refusedCleanly(t, e, "t1", jobs)
		})
	}
}

// THE REMOTE CELL IS READY WHERE ITS SERVICE ANSWERS this node's token, and not
// ready, with a fix, where it does not.
func TestTheRemoteCellIsReadyWhereItsServiceAnswers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	service := &remotetest.Service{Accounts: map[string]string{"right": "acme"}}
	srv := httptest.NewServer(service.Handler())
	t.Cleanup(srv.Close)
	spec := &config.SandboxProvider{Remote: &config.RemoteSandbox{URL: srv.URL, Token: "right"}}
	for token, want := range map[string]coord.RunnerState{"right": coord.RunnerReady, "wrong": coord.RunnerNotReady} {
		backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{URL: srv.URL, Token: token, Owner: "n",
			Client: srv.Client()})
		if err != nil {
			t.Fatalf("NewBoxService: %v", err)
		}
		got := probeCells(t.Context(), spec, backend, nil, now).Remote
		if got.State != want || (want == coord.RunnerNotReady && got.Fix == "") {
			t.Errorf("token %q = %+v, want %s with a fix where not ready", token, got, want)
		}
	}
	if got := probeCells(t.Context(), spec, nil, nil, now); got.Direct.State != coord.RunnerUnconfigured {
		t.Errorf("direct on a remote catalogue = %+v, want unconfigured", got.Direct)
	}
}

// A NODE'S REMOTE BOXES ARE MADE UNDER ITS FLEET'S NAME AND ITS OWN: node ids
// repeat across fleets, so two fleets' node-0 never list each other's boxes.
func TestARemoteBoxOwnerIsUniquePerFleet(t *testing.T) {
	t.Parallel()
	a := remoteBoxOwner([]byte("fleet-a-derived-key-material-32b"), "node-0")
	b := remoteBoxOwner([]byte("fleet-b-derived-key-material-32b"), "node-0")
	if a == b || !strings.HasSuffix(a, "/node-0") {
		t.Errorf("owners %q and %q, want two names, each ending in the node's id", a, b)
	}
	if again := remoteBoxOwner([]byte("fleet-a-derived-key-material-32b"), "node-0"); again != a {
		t.Errorf("the owner moved between derivations: %q then %q", a, again)
	}
}

// A NODE WITH NO FLEET TAG MAKES NO REMOTE BOX: where the keyring derives none,
// the owner is empty and the remote cell's build is refused naming why, never
// the node's id alone, which another fleet's node may share. Mutation: fall
// back to the node's id, and node-1 builds a backend two fleets would share.
func TestARemoteOwnerWithoutAFleetTagRefusesTheBuild(t *testing.T) {
	t.Parallel()
	for _, fleet := range [][]byte{nil, []byte("short")} {
		if owner := remoteBoxOwner(fleet, "node-1"); owner != "" {
			t.Errorf("remoteBoxOwner(%q, node-1) = %q, want none", fleet, owner)
		}
	}
	spec := &config.SandboxProvider{Remote: &config.RemoteSandbox{URL: "https://boxes.example.com", Token: "a-token"}}
	_, err := buildSandboxProvider(spec, nil, config.PlacementRemote, nil, remoteBoxOwner(nil, "node-1"), nil)
	if err == nil || !strings.Contains(err.Error(), "secrets.keys") {
		t.Fatalf("building the remote cell with no fleet tag = %v, want a refusal naming the keyring", err)
	}
}

// THE STATUS RECORD CARRIES NO WORD OF A HOSTILE SERVICE'S CHOOSING: whether it
// echoes the token in a malformed status line, a redirect's target or a
// refusal's code and message, the remote cell's detail and fix on this node's
// record hold no piece of it, in any spelling. The redirect's target parses, so
// the client hands the engine the redirect itself. Mutation: name the
// redirect's target, or the refusal's message, and its row goes red.
func TestTheRemoteCellsStatusCarriesNoTokenAHostileServiceEchoes(t *testing.T) {
	t.Parallel()
	const tok = `sk-box+/=q"t0k3n`
	lowerEscaped := strings.ToLower(url.QueryEscape(tok))
	target := "https://elsewhere.example.com/" + tok + "?t=" + lowerEscaped
	if _, err := url.Parse(target); err != nil {
		t.Fatalf("the redirect's target does not parse, so no redirect reaches the engine: %v", err)
	}
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	for name, answer := range map[string]http.HandlerFunc{
		"a malformed status line": func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 " + tok + " no\r\n\r\n")
			_ = buf.Flush()
			_ = conn.Close()
		},
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		},
		"a refusal's code and message": func(w http.ResponseWriter, _ *http.Request) {
			body, _ := json.Marshal(map[string]any{"error": map[string]string{"code": tok,
				"message": tok + " " + lowerEscaped}})
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(body)
		},
	} {
		srv := httptest.NewServer(answer)
		t.Cleanup(srv.Close)
		backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{URL: srv.URL, Token: tok, Owner: "acme/n",
			Client: srv.Client()})
		if err != nil {
			t.Fatalf("NewBoxService: %v", err)
		}
		spec := &config.SandboxProvider{Remote: &config.RemoteSandbox{URL: srv.URL, Token: tok}}
		cell := probeCells(t.Context(), spec, backend, nil, now).Remote
		for _, piece := range []string{tok[:6], tok[len(tok)-5:], "elsewhere"} {
			if strings.Contains(strings.ToLower(cell.Detail+cell.Fix), piece) {
				t.Errorf("%s: the remote cell's status carries the service's %q: %+v", name, piece, cell)
			}
		}
		if cell.State != coord.RunnerNotReady {
			t.Errorf("%s: the remote cell is %s, want not ready", name, cell.State)
		}
		if name == "a redirect" && !strings.Contains(cell.Detail, "(302, and no code)") {
			t.Errorf("a redirect: the remote cell's detail %q, want the redirect itself refused", cell.Detail)
		}
	}
}
