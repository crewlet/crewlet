package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// appGitHub stands in for an Enterprise Server's token endpoint: every mint
// is a fresh, numbered token good for an hour, unless status names what it
// answers instead, with its rate limit's header where limited is set.
type appGitHub struct {
	mu      sync.Mutex
	mints   int
	asks    int
	status  int
	limited bool
	url     string

	// asked is the permissions each mint requested, in order.
	asked []map[string]string
}

func newAppGitHub(t *testing.T) *appGitHub {
	t.Helper()
	g := &appGitHub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/access_tokens") {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.asks++
		if g.status != 0 {
			if g.limited {
				w.Header().Set("X-RateLimit-Remaining", "0")
			}
			w.WriteHeader(g.status)
			_, _ = w.Write([]byte(`{"message":"` + http.StatusText(g.status) + `"}`))
			return
		}
		var body struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("a mint request was not the token endpoint's JSON: %v", err)
		}
		g.asked = append(g.asked, body.Permissions)
		g.mints++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "ghs_test_" + strings.Repeat("x", g.mints),
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func (g *appGitHub) minted() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.mints
}

// requests is every request the token endpoint answered, a refusal included.
func (g *appGitHub) requests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asks
}

// appCompany is a company on GitHub at server, where `builder` holds an app
// that is created and installed and `planner` one that is created and not
// installed yet. Both name their own token for the GitHub MCP server, and
// `builder` also names `planner`'s, which must answer nothing for it.
func appCompany(t *testing.T, server string, enabled bool) *Company {
	t.Helper()
	return appCompanyWith(t, server, enabled, "")
}

// appCompanyWith is [appCompany] with builderGitHub appended to `builder`'s
// own `integrations.github` block.
func appCompanyWith(t *testing.T, server string, enabled bool, builderGitHub string) *Company {
	t.Helper()
	state := "true"
	if !enabled {
		state = "false"
	}
	return specCompany(t, `
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
  sandbox: {fake: true}
integrations:
  github:
    enabled: `+state+`
    url: "`+server+`"
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
mcp_servers:
  - name: github
    transport: http
    shared: false
    url: "https://mcp.example.com/"
roles:
  - name: Owner
    handle: owner
    kind: human
  - name: Builder
    handle: builder
    llm: zulu
    mcp_env:
      github:
        Authorization: "Bearer ${GITHUB_APP_TOKEN_BUILDER}"
    integrations:
      github:
        enabled: `+state+`
        repos: [acme/backend]
        app_id: 101
        app_slug: acme-builder
        installation_id: 9001
        private_key: "${GITHUB_APP_KEY_BUILDER}"
        permissions:
          contents: write
          issues: write
          pull_requests: write
`+builderGitHub+`  - name: Planner
    handle: planner
    llm: zulu
    mcp_env:
      github:
        Authorization: "Bearer ${GITHUB_APP_TOKEN_PLANNER}"
    integrations:
      github:
        enabled: `+state+`
        app_id: 102
        app_slug: acme-planner
        private_key: "${GITHUB_APP_KEY_PLANNER}"
`)
}

// appEngine is an engine whose secret store holds both apps' keys.
func appEngine(t *testing.T, c *Company) *Engine {
	t.Helper()
	e := &Engine{environ: config.MapSource{
		"GITHUB_APP_KEY_BUILDER": testAppKey(t),
		"GITHUB_APP_KEY_PLANNER": testAppKey(t),
		"GITHUB_WEBHOOK_SECRET":  "s3cret",
	}}
	e.epoch.current.Store(c)
	return e
}

// A SEAT'S APP TOKEN IS ANSWERED BY ITS OWN RESOLUTION AND NO OTHER.
//
// An app is one agent's identity: its token is laid in front of the company's
// sources for that seat's reads alone. Another seat's variable (which config
// refuses anyway) resolves to nothing here, and the company's chain, read by
// every shared server and seat, never holds it.
func TestASeatsAppTokenIsAnsweredOnlyByItsOwnResolution(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	builder := c.Org.AgentSeatByHandle("builder")

	env, token := e.seatResolver(t.Context(), c, builder, github.ToolTokenLife)
	own := env.Value("${GITHUB_APP_TOKEN_BUILDER}")
	if !strings.HasPrefix(own, "ghs_test_") {
		t.Fatalf("the seat's own token resolved to %q", own)
	}
	if issued, ok := token.issued(); !ok || issued.Token != own {
		t.Error("the resolution does not report the token it handed out")
	}
	if other := env.Value("${GITHUB_APP_TOKEN_PLANNER}"); other != "" {
		t.Error("a seat's resolution answered another seat's app token")
	}
	if shared := e.resolver().Value("${GITHUB_APP_TOKEN_BUILDER}"); shared != "" {
		t.Error("the company's own chain answered a seat's app token")
	}

	// ONE MINT for a seat's whole pass, and for the next pass inside the
	// hour: the issuer is the engine's.
	_, again := e.seatResolver(t.Context(), c, builder, github.ToolTokenLife)
	again.Lookup(again.name)
	if gh.minted() != 1 {
		t.Errorf("two reads of one seat's token minted %d, want one", gh.minted())
	}
}

// NOTHING IS ISSUED WHILE GITHUB IS SWITCHED OFF: the gesture after a leak
// stops every token the engine hands out, at the next read.
func TestADisabledGitHubIssuesNoToken(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, false)
	e := appEngine(t, c)

	env, token := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), github.ToolTokenLife)
	if token != nil || env.Value("${GITHUB_APP_TOKEN_BUILDER}") != "" {
		t.Fatal("a company with GitHub off was issued a seat's app token")
	}
	if _, declared := e.mintedFor(c, "builder")["GITHUB_APP_TOKEN_BUILDER"]; declared {
		t.Error("the token is declared as on its way while nothing will issue it")
	}
	if gh.minted() != 0 {
		t.Errorf("%d tokens were minted for a company with GitHub off", gh.minted())
	}
}

// THE TOKEN IS DECLARED AS THE GITHUB INTEGRATION'S FOR EVERY AGENT SEAT, and
// for no person: a person holds no app, and an agent naming its token before
// its app exists is waiting on the step the card asks for.
func TestEveryAgentSeatsTokenIsDeclaredAsGitHubs(t *testing.T) {
	t.Parallel()
	c := appCompany(t, "https://github.example.com", true)
	e := &Engine{}
	for handle, want := range map[string]string{
		"builder": "GITHUB_APP_TOKEN_BUILDER",
		"planner": "GITHUB_APP_TOKEN_PLANNER",
	} {
		if kind := e.mintedFor(c, handle)[want]; kind != integration.KindGitHub {
			t.Errorf("%s's %s is declared as %q, want github", handle, want, kind)
		}
	}
	if minted := e.mintedFor(c, "owner"); len(minted) != 0 {
		t.Errorf("a person's seat is declared %v", minted)
	}
}

// A SEAT WHOSE APP IS NOT INSTALLED YET WAITS FOR IT, and says what for: the
// server naming the token is held back as waiting (not a forgotten secret),
// and the sentence names the install, not a seal that will never come.
func TestAServerNamingAnUninstalledAppsTokenWaitsForTheInstall(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	planner := c.Org.AgentSeatByHandle("planner")

	env, token := e.seatResolver(t.Context(), c, planner, github.ToolTokenLife)
	specs, outcomes := seatSpecs(c, planner, env,
		&seatMint{kinds: e.mintedFor(c, "planner"), token: token})
	if len(specs) != 0 || len(outcomes) != 1 {
		t.Fatalf("specs = %+v, outcomes = %+v: want the server held back", specs, outcomes)
	}
	var missing *credentialMissing
	if !errors.As(outcomes[0].err, &missing) || !missing.waiting() {
		t.Fatalf("outcome = %v, want a server waiting", outcomes[0].err)
	}
	says := missing.Error()
	for _, want := range []string{
		"the github integration to issue ${GITHUB_APP_TOKEN_PLANNER}",
		"once the agent's GitHub App is installed",
	} {
		if !strings.Contains(says, want) {
			t.Errorf("the sentence does not say %q: %s", want, says)
		}
	}
	if strings.Contains(says, "seal") {
		t.Errorf("the sentence promises a seal that never comes: %s", says)
	}
	if gh.minted() != 0 {
		t.Error("an app installed nowhere was asked for a token")
	}
}

// A TOKEN GITHUB WOULD NOT ISSUE IS A FAILURE WITH GITHUB'S REASON, never a
// wait: the app is installed, so there is no step outstanding, and the reason
// is what an operator acts on. It carries no token.
func TestATokenGitHubRefusesIsAFailureWithItsReason(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	gh.status = http.StatusForbidden
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	builder := c.Org.AgentSeatByHandle("builder")

	env, token := e.seatResolver(t.Context(), c, builder, github.ToolTokenLife)
	_, outcomes := seatSpecs(c, builder, env,
		&seatMint{kinds: e.mintedFor(c, "builder"), token: token})
	var refused *credentialMissing
	for _, o := range outcomes {
		var m *credentialMissing
		if errors.As(o.err, &m) && m.server == "github" {
			refused = m
		}
	}
	if refused == nil {
		t.Fatalf("outcomes = %+v, want the github server refused", outcomes)
	}
	if refused.waiting() {
		t.Error("a refused mint reads as waiting for a step nobody owes")
	}
	says := refused.Error()
	if !strings.Contains(says, "${GITHUB_APP_TOKEN_BUILDER} could not be issued") ||
		!strings.Contains(says, "403") {
		t.Errorf("the sentence does not carry GitHub's refusal: %s", says)
	}
	if token.unissued(token.name) == "" {
		t.Error("the resolution does not report the refusal it met")
	}
}

// A REFUSAL IS ASKED OF GITHUB ONCE A WAIT, HOWEVER OFTEN A RUNNING BOX IS
// POLLED.
//
// The waiter and every post-submit nudge run the refresh, so without a held
// answer a lasting refusal is re-asked every poll of every box. The node's
// issuer holds GitHub's answer for the seat's tool-server retry wait.
//
// Mutation: drop the issuer's held-refusal return, or the RetryWait New
// sets, and every poll asks GitHub.
func TestARefusedMintIsAskedOfGitHubOnceAWaitByEveryPoll(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	gh.status = http.StatusForbidden
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	e.mcpRetryBase = time.Hour
	e.githubIssuer.RetryWait = e.seatRetryDelay
	const path = ".config/crewlet/github-token"
	defaults := []sandbox.SetupStep{{
		Name: "git-auth", Files: map[string]string{path: "${GITHUB_APP_TOKEN_BUILDER}"},
	}}
	for i := range 3 {
		box := sandbox.NewFakeSandbox("box-" + string(rune('a'+i)))
		run := sandbox.PendingRun{TurnID: "turn-" + string(rune('a'+i)), LaunchID: "job", AgentHandle: "builder"}
		for range 5 {
			e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
		}
	}
	if gh.requests() != 1 {
		t.Errorf("fifteen polls of three running boxes asked GitHub %d times inside one wait, want once", gh.requests())
	}
}

// A NODE HOLDS A REFUSED MINT ON ITS SEATS' RESTART SCHEDULE, from its boot:
// the issuer New builds is the one every reader of a seat's token shares, and
// one built without a wait would ask GitHub on every read.
//
// Mutation: drop the RetryWait New sets and the node holds nothing.
func TestANodeHoldsARefusedMintOnItsSeatsRestartSchedule(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	const base = time.Minute
	e, err := New(t.Context(), Options{Bootstrap: &b, mcpRetryBase: base})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	if e.githubIssuer.RetryWait == nil {
		t.Fatal("the node's issuer holds no refusal, so every read asks GitHub")
	}
	for n, want := range map[int]time.Duration{1: base, 3: 4 * base, 30: 20 * base} {
		got := e.githubIssuer.RetryWait(n)
		if got < want*4/5 || got > want*6/5 {
			t.Errorf("refusal %d is held %v, want the restart schedule's %v within a fifth", n, got, want)
		}
	}
}

// A RUN'S ENVIRONMENT AND ITS FILES CARRY THE SEAT'S TOKEN, so a setup step's
// credential helper and `gh` act as the agent's own app from the first
// command.
func TestARunEnvironmentCarriesTheSeatsAppToken(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	builder := c.Org.AgentSeatByHandle("builder")

	defaults := []sandbox.SetupStep{{
		Name:  "git-auth",
		Files: map[string]string{".config/crewlet/github-token": "${GITHUB_APP_TOKEN_BUILDER}"},
	}}
	run := launchEnvironment(t.Context(), e, c, builder,
		&org.RoleSandbox{Env: map[string]string{"GITHUB_TOKEN": "${GITHUB_APP_TOKEN_BUILDER}"}},
		defaults, nil)
	if run.gap != nil {
		t.Fatalf("the run lacks %s", run.gap.reason())
	}
	token := run.env["GITHUB_TOKEN"]
	if !strings.HasPrefix(token, "ghs_test_") {
		t.Fatalf("GITHUB_TOKEN = %q, want the seat's app token", token)
	}
	if got := run.setup[0].Files[".config/crewlet/github-token"]; got != token {
		t.Errorf("the token file holds %q, want the token the environment holds", got)
	}
}

// AN AGENT ON AT GITHUB GETS ITS APP TOKEN IN ITS BOX WITH NO LINE IN THE
// DOCUMENT: as GITHUB_TOKEN for the launch, and in the token file the poll
// rewrites for a launch past the variable's 50 minutes. The seat's own line
// under either is ignored, and an agent off at GitHub gets neither. Mutation:
// drop GitHub's box defaults, or let the seat's line win, and this goes red.
func TestAGitHubAgentsBoxHoldsItsAppTokenAndItsFileWithNoLine(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	builder := c.Org.AgentSeatByHandle("builder")
	const path = ".config/crewlet/github-token"
	if seatSandbox(c, "builder") != nil {
		t.Fatal("the agent writes box settings, so this would not prove Crewlet sets the token")
	}

	run := launchEnvironment(t.Context(), e, c, builder, nil, nil, e.boxDefaults(c.Config, "builder"))
	token := run.credentials["GITHUB_TOKEN"]
	if run.gap != nil || !strings.HasPrefix(token, "ghs_test_") {
		t.Fatalf("GITHUB_TOKEN = %q (gap %v), want the seat's app token", token, run.gap)
	}
	if len(run.setup) == 0 || run.setup[0].Name != integrationFilesStep || run.setup[0].Files[path] != token {
		t.Fatalf("setup = %+v, want the integration's token file holding the token", run.setup)
	}
	if !slices.Contains(run.secrets, token) {
		t.Error("the token is not among the run's secrets, so its session would not be scrubbed of it")
	}

	// THE LONG LAUNCH: the poll rewrites the integration's own file.
	box := sandbox.NewFakeSandbox("box-1")
	box.Put(path, "ghs_expired")
	e.refreshTokenFiles(t.Context(), nil, sandbox.PendingRun{TurnID: "turn-1", AgentHandle: "builder"}, box, takesEveryToken)
	if held, err := box.ReadFile(t.Context(), path); err != nil || !strings.HasPrefix(string(held), "ghs_test_") {
		t.Fatalf("the token file holds %q (%v), want the issued token", held, err)
	}

	// A SEAT'S OWN LINE AND FILE ARE IGNORED for the integration's.
	own := &org.RoleSandbox{
		Env:   map[string]string{"GITHUB_TOKEN": "${SHARED_PAT}"},
		Setup: []org.SandboxSetupStep{{Name: "pat", Files: map[string]string{"~/" + path: "${SHARED_PAT}"}}},
	}
	run = launchEnvironment(t.Context(), e, c, builder, own, nil, e.boxDefaults(c.Config, "builder"))
	if _, kept := run.env["GITHUB_TOKEN"]; kept || !strings.HasPrefix(run.credentials["GITHUB_TOKEN"], "ghs_test_") {
		t.Errorf("env = %v, credentials = %v: want the seat's line ignored for its app token", run.env, run.credentials)
	}
	for _, step := range run.setup[1:] {
		if _, kept := step.Files["~/"+path]; kept {
			t.Errorf("step %q still writes the token file over the integration's", step.Name)
		}
	}

	off := appCompany(t, gh.url, false)
	if d := e.boxDefaults(off.Config, "builder"); len(d) != 0 {
		t.Errorf("an agent off at GitHub is given %+v", d)
	}
}

// A SHADOWED NAME IN A GITHUB-APP SEAT'S BOX IS WARNED ONCE, NOT EVERY TURN.
//
// Each launch of a GitHub-App seat reads its box through a resolution of its
// own over the company's chain; a value the secret store and the environment
// disagree on is still told once for that chain, however many launches read
// it. Not parallel: it adds a destination to the process-wide logger and
// sets a variable of the process's environment.
func TestAShadowedBoxValueIsWarnedOnceAcrossLaunches(t *testing.T) {
	logs := captureEngineLogs(t)
	t.Setenv("NPM_TOKEN", "npm_exported_stale")

	gh := newAppGitHub(t)
	c := specCompany(t, `
name: Acme
providers:
  llm:
    zulu:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "sk-ant-fake-shadow-key"}
  sandbox:
    fake: true
    setup:
      - name: npm
        env:
          NPM_TOKEN: "${NPM_TOKEN}"
integrations:
  github:
    enabled: true
    url: "`+gh.url+`"
    webhook_secret: "${GITHUB_WEBHOOK_SECRET}"
    provisioning:
      org: acme
roles:
  - name: Owner
    handle: owner
    kind: human
  - name: Builder
    handle: builder
    llm: zulu
    sandbox:
      env:
        GITHUB_TOKEN: "${GITHUB_APP_TOKEN_BUILDER}"
    integrations:
      github:
        enabled: true
        repos: [acme/backend]
        app_id: 101
        app_slug: acme-builder
        installation_id: 9001
        private_key: "${GITHUB_APP_KEY_BUILDER}"
`)
	e, jobs := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{
		"NPM_TOKEN":              "npm_stored",
		"GITHUB_APP_KEY_BUILDER": testAppKey(t),
		"GITHUB_WEBHOOK_SECRET":  "s3cret",
	})
	e.secretsMu.Unlock()
	builder := c.Org.AgentSeatByHandle("builder")
	roomForRuns(builder, 3)

	for _, turn := range []string{"t1", "t2", "t3"} {
		if err := launchExecutor(t, e, c, builder, turn); err != nil {
			t.Fatalf("launch %s: %v", turn, err)
		}
	}
	started := jobs.Started()
	if len(started) != 3 {
		t.Fatalf("%d jobs started, want the three launches", len(started))
	}
	for i, job := range started {
		if job.Env["NPM_TOKEN"] != "npm_stored" || !strings.HasPrefix(job.Env["GITHUB_TOKEN"], "ghs_test_") {
			t.Fatalf("launch %d did not read its box's values through the seat's own resolution, "+
				"the stored NPM_TOKEN and the issued app token", i+1)
		}
	}
	logs.mu.Lock()
	written := logs.buf.String()
	logs.mu.Unlock()
	var told int
	for line := range strings.SplitSeq(strings.TrimSpace(written), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil &&
			record["msg"] == "secret_shadowed_env" && record["name"] == "NPM_TOKEN" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("three launches of one seat warned of the shadowed NPM_TOKEN %d times, want once", told)
	}
}

// A LONG RUN'S TOKEN FILE IS KEPT CURRENT, AND A QUIET POLL WRITES NOTHING.
//
// An executor is never stopped on a clock, so its launch token expires under
// it. The poll rewrites the helper's file when the token is renewed and leaves
// it alone otherwise, asking the box rather than remembering, so the fleet
// waiter's duty can move nodes, or a node restart, with nothing to carry over.
func TestALongRunsTokenFileIsKeptCurrent(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	const path = ".config/crewlet/github-token"
	defaults := []sandbox.SetupStep{{
		Name: "git-auth", Files: map[string]string{path: "${GITHUB_APP_TOKEN_BUILDER}"},
	}}
	box := sandbox.NewFakeSandbox("box-1")
	box.Put(path, "ghs_expired")
	run := sandbox.PendingRun{TurnID: "turn-1", AgentHandle: "builder"}

	e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
	held, err := box.ReadFile(t.Context(), path)
	if err != nil || !strings.HasPrefix(string(held), "ghs_test_") {
		t.Fatalf("the token file holds %q (%v), want the issued token", held, err)
	}
	e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
	if again, _ := box.ReadFile(t.Context(), path); string(again) != string(held) {
		t.Error("a poll with nothing renewed changed the token")
	}
	if gh.minted() != 1 {
		t.Errorf("a quiet poll minted %d tokens, want the held one", gh.minted())
	}

	// AN AGENT OFF AT GITHUB IS NEVER ASKED ABOUT, its box given no file.
	off := appCompany(t, gh.url, false)
	e.epoch.current.Store(off)
	other := sandbox.NewFakeSandbox("box-2")
	e.refreshTokenFiles(t.Context(), defaults, run, other, takesEveryToken)
	if b, _ := other.ReadFile(t.Context(), path); len(b) != 0 {
		t.Error("an agent off at GitHub was given a token file")
	}
}

// THE NODE'S WAITER KEEPS A LONG RUN'S TOKEN FILE CURRENT in every box the
// node launched, in either cell, and in no other node's (ADR-0065): the
// refresh rides the poll, and a waiter without it leaves its boxes on a launch
// token GitHub refuses within the hour. Driven through
// [Engine.startSandboxWaiter], its one pass ticked. It RECORDS THE TOKEN BEFORE
// IT WRITES IT in the job's sealed set ([sandbox.Coordinator.RecordHanded]),
// or the token is a live secret no capture is scrubbed of.
//
// Mutation: build the waiter without the refresh, have it refresh another
// node's box, or hand the refresh a recorder that records nothing, and a check
// below goes red.
func TestTheWaiterKeepsARunsTokenFileCurrent(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	e.id = "node-a"
	e.backends = &Backends{Queue: memory.New()}
	e.answers = testAnswers()
	// THE KEYRING THE JOBS' SETS ARE SEALED UNDER, as a node's is.
	e.cipher = valueRing(t, "k1")
	keep := executorKeep{engine: e}
	// AN HOUR TO THE LOOP'S FIRST PASS, so only this case's pass polls.
	e.sandboxPollInterval = time.Hour
	const path = ".config/crewlet/github-token"
	provider := sandbox.NewFakeProvider()
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider, sandbox.Container: provider},
		DefaultPlacement: sandbox.Direct,
		Runners:          map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
		DefaultSetup: []sandbox.SetupStep{{
			Name: "git-auth", Files: map[string]string{path: "${GITHUB_APP_TOKEN_BUILDER}"},
		}},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	pending := sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
	rt, err := e.sandboxRuntimeOn(pending, manager)
	if err != nil {
		t.Fatalf("sandboxRuntimeOn: %v", err)
	}
	e.useSandbox(rt.pending, rt.coordinator)
	withRunReadings(t, e)
	t.Cleanup(e.stopSandbox)

	// ONE RUNNING JOB IN EACH CELL ON THIS NODE AND ONE ANOTHER NODE LAUNCHED,
	// each box holding its launch's since-expired token, and its handed set
	// beside its row.
	ctx := t.Context()
	type launch struct {
		cell sandbox.Placement
		node string
	}
	launches := map[string]launch{
		"direct": {sandbox.Direct, e.id}, "container": {sandbox.Container, e.id},
		"elsewhere": {sandbox.Direct, "node-b"},
	}
	boxes := map[string]*sandbox.FakeSandbox{}
	for name, l := range launches {
		created, err := provider.Create(ctx, sandbox.Spec{Placement: l.cell})
		if err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		box := provider.Box(created.ID())
		box.Put(path, "ghs_expired")
		boxes[name] = box
		turn := "turn-" + name
		if _, err := pending.BeginLaunch(ctx, sandbox.PendingRun{
			TurnID: turn, AgentHandle: "builder", Role: "Builder",
			Placement: string(l.cell), Harness: "claude-code", LaunchNode: l.node,
		}, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch %s: %v", name, err)
		}
		raw, err := json.Marshal(sandbox.HandedSecrets{Values: []string{"ghs_expired"}})
		if err != nil {
			t.Fatalf("encoding %s's set: %v", name, err)
		}
		handed, err := keep.SealHanded(turn, raw)
		if err != nil {
			t.Fatalf("sealing %s's set: %v", name, err)
		}
		if err := pending.AttachSandbox(ctx, turn, sandbox.BoxRef{
			SandboxID: box.ID(), CommandID: "cmd-1", Placement: string(l.cell), Node: l.node,
			Harness: "claude-code", Handed: handed,
		}, sandbox.Fence{}); err != nil {
			t.Fatalf("AttachSandbox %s: %v", name, err)
		}
		if ok, err := pending.MarkSuspended(ctx, turn, sandbox.Suspension{
			Launch: sandboxtest.JobOf(t, pending, turn), State: json.RawMessage(`{"version":4,"iteration":1}`), Iteration: 1,
		}); err != nil || !ok {
			t.Fatalf("MarkSuspended %s = %v, %v", name, ok, err)
		}
	}

	if err := e.startSandboxWaiter(ctx); err != nil {
		t.Fatalf("startSandboxWaiter: %v", err)
	}
	waiter := e.sandboxWaiter.Load()
	if waiter == nil {
		t.Fatal("the node started no waiter")
	}
	issued := func(name string) bool {
		held, _ := boxes[name].ReadFile(ctx, path)
		return strings.HasPrefix(string(held), "ghs_test_")
	}
	// recorded reports whether the job's set beside its row holds the token
	// its box's file does, opened as a capture opens it.
	recorded := func(name string) bool {
		t.Helper()
		held, _ := boxes[name].ReadFile(ctx, path)
		run, found, err := pending.Get(ctx, "turn-"+name)
		if err != nil || !found {
			t.Fatalf("reading %s's run: %v, %v", name, found, err)
		}
		sealed, err := pending.Handed(ctx, run)
		if err != nil {
			t.Fatalf("reading %s's set: %v", name, err)
		}
		raw, err := keep.OpenHanded(run.TurnID, sealed)
		if err != nil {
			t.Fatalf("opening %s's set: %v", name, err)
		}
		var set sandbox.HandedSecrets
		if err := json.Unmarshal(raw, &set); err != nil {
			t.Fatalf("decoding %s's set: %v", name, err)
		}
		return slices.Contains(set.Values, string(held))
	}

	if _, err := waiter.Tick(ctx); err != nil {
		t.Fatalf("the waiter's pass: %v", err)
	}
	for _, name := range []string{"direct", "container"} {
		if !issued(name) {
			t.Errorf("the waiter left its %s box's token file holding the launch's token", name)
		}
		if !recorded(name) {
			t.Errorf("the waiter wrote a token its %s job's set does not hold", name)
		}
	}
	if issued("elsewhere") {
		t.Error("the waiter refreshed a box another node launched, which only that node reaches")
	}
}

// A JOB CARRIED ON IN ITS KEPT BOX STARTS ON A CURRENT TOKEN FILE.
//
// No poll reaches a box paused on a person's answer (up to half an hour), so
// its token file can expire; the carried-on job runs no setup and may push at
// once, the helper reading the file ahead of $GITHUB_TOKEN. So the coordinator
// refreshes the kept box before the job starts. Through
// [Engine.sandboxRuntimeOn], so a runtime built without the refresh goes red.
func TestAJobCarriedOnInItsKeptBoxStartsOnACurrentTokenFile(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	e.backends = &Backends{Queue: memory.New()}
	e.answers = testAnswers()
	const path = ".config/crewlet/github-token"
	provider := sandbox.NewFakeProvider()
	runner := &startReader{FakeRunner: sandbox.NewFakeRunner("claude-code"), path: path}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		DefaultPlacement: sandbox.Direct,
		Runners:          map[string]sandbox.Runner{"claude-code": runner},
		DefaultSetup: []sandbox.SetupStep{{
			Name: "git-auth", Files: map[string]string{path: "${GITHUB_APP_TOKEN_BUILDER}"},
		}},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	pending := sandbox.NewCoordStore(coordmemory.NewFleet(), unmeasuredFleet)
	rt, err := e.sandboxRuntimeOn(pending, manager)
	if err != nil {
		t.Fatalf("sandboxRuntimeOn: %v", err)
	}
	t.Cleanup(rt.coordinator.Stop)

	// THE ASKING JOB, parked in its box with an expired token file; its turn
	// has taken the answer and is carrying the run on.
	ctx := t.Context()
	created, err := provider.Create(ctx, sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	box := provider.Box(created.ID())
	box.Put(path, "ghs_expired")
	cell := string(sandbox.Direct)
	opened, err := pending.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: "turn-1", AgentHandle: "builder", Role: "Builder",
		Placement: cell, Harness: "claude-code", LaunchNode: e.id,
	}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	if err := pending.AttachSandbox(ctx, "turn-1", sandbox.BoxRef{
		SandboxID: box.ID(), CommandID: "cmd-0", Placement: cell, Node: e.id,
		Harness: "claude-code", SessionID: "sess-ask",
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if ok, err := pending.MarkSuspended(ctx, "turn-1", sandbox.Suspension{
		Launch: sandboxtest.JobOf(t, pending, "turn-1"), State: json.RawMessage(`{"version":4,"iteration":1}`), Iteration: 1,
	}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
	if _, ok, err := pending.ClaimForResume(ctx, "turn-1",
		sandbox.CompletionTail(opened.LaunchID), sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("ClaimForResume = %v, %v", ok, err)
	}
	if err := box.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}

	res, err := rt.coordinator.Launch(ctx, manager, sandbox.LaunchRequest{
		Turn:     sandbox.TurnRef{TurnID: "turn-1", AgentHandle: "builder", Role: "Builder"},
		Brief:    "the round's brief, with the question and the answer",
		Spec:     sandbox.Spec{Placement: sandbox.Direct, Harness: "claude-code"},
		Continue: &sandbox.Continuation{SessionID: "sess-ask", Brief: "the answer: push it"},
		// THE FILE IS THIS LAUNCH'S TOO, as [Engine.launchGiven] names it: one the
		// launch had no credential for would be emptied in the kept box.
		Given: func(context.Context) (sandbox.Given, error) {
			return sandbox.Given{IssuedFiles: map[string]bool{path: true}}, nil
		},
	})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !res.Reused || res.SandboxID != box.ID() {
		t.Fatalf("launch = %+v, want the job carried on in the kept box %q", res, box.ID())
	}
	read := runner.reads()
	if len(read) != 1 || !strings.HasPrefix(read[0], "ghs_test_") {
		t.Fatalf("the carried-on job started with its token file holding %q, want the issued "+
			"token: its first push would be refused", read)
	}
}

// startReader is a harness's runner that reads a box's token file at the
// moment its job starts, which is what the job's first git call would read.
type startReader struct {
	*sandbox.FakeRunner
	path string

	mu   sync.Mutex
	read []string
}

func (r *startReader) Start(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest) (sandbox.RunHandle, error) {
	held, _ := box.ReadFile(ctx, r.path)
	r.mu.Lock()
	r.read = append(r.read, string(held))
	r.mu.Unlock()
	return r.FakeRunner.Start(ctx, box, req)
}

// reads is the token file as each job's start found it, in order.
func (r *startReader) reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.read)
}

// A RUN LAUNCHED WITHOUT ITS TOKEN IS HANDED THE FILE ONCE THE APP ISSUES ONE,
// AND THE WAIT BEFORE THAT IS TOLD AS ONE, NOT AS A FAILURE ON EVERY POLL.
//
// An executor starts without a value its seat cannot resolve yet, so a box
// can name a file its launch never wrote; a missing file reads as nothing, so
// the first poll after the app issues writes it. A job that never held a
// token is waiting; one holding a token the app no longer renews has lost it.
// Each story is told once per job, not once a poll.
func TestARunLaunchedWithoutItsTokenGetsTheFileOnceTheAppIssuesOne(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	const path = ".config/crewlet/github-token"
	steps := func(handle string) []sandbox.SetupStep {
		return []sandbox.SetupStep{{Name: "git-auth", Files: map[string]string{
			path: "${" + github.SeatVar(handle, github.FieldAppToken) + "}"}}}
	}

	// INSTALLED: the box was launched before it was, and holds no file; an
	// earlier poll found the job waiting on the install.
	installed := sandbox.NewFakeSandbox("box-installed")
	run := sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-1", AgentHandle: "builder"}
	e.tokenWaits.first(run.TurnID+"/"+run.LaunchID, tokenWait{}, time.Hour)
	e.refreshTokenFiles(t.Context(), steps("builder"), run, installed, takesEveryToken)
	if held, err := installed.ReadFile(t.Context(), path); err != nil || !strings.HasPrefix(string(held), "ghs_test_") {
		t.Fatalf("the file a run was launched without holds %q (%v) once the app issues a token", held, err)
	}
	if _, waiting := e.tokenWaits.said[run.TurnID+"/"+run.LaunchID]; waiting {
		t.Error("a job whose token was issued is still remembered as waiting, so " +
			"losing it again would go unsaid")
	}

	// NOT INSTALLED: nothing is written, and the job is waiting on the app.
	awaited := sandbox.NewFakeSandbox("box-awaited")
	planner := sandbox.PendingRun{TurnID: "turn-2", LaunchID: "job-2", AgentHandle: "planner"}
	e.refreshTokenFiles(t.Context(), steps("planner"), planner, awaited, takesEveryToken)
	if held, _ := awaited.ReadFile(t.Context(), path); len(held) != 0 {
		t.Fatalf("a seat whose app is not installed had %q written", held)
	}
	if got := e.tokenWaits.said[planner.TurnID+"/"+planner.LaunchID].story; got != (tokenWait{}) {
		t.Errorf("a job launched without the token is told as %+v, want a wait on the app", got)
	}

	// A FILE HOLDING A TOKEN THE APP NO LONGER RENEWS is the other story.
	lapsed := sandbox.NewFakeSandbox("box-lapsed")
	lapsed.Put(path, "ghs_before_the_uninstall")
	gone := sandbox.PendingRun{TurnID: "turn-3", LaunchID: "job-3", AgentHandle: "planner"}
	e.refreshTokenFiles(t.Context(), steps("planner"), gone, lapsed, takesEveryToken)
	if got := e.tokenWaits.said[gone.TurnID+"/"+gone.LaunchID].story; got != (tokenWait{held: true}) {
		t.Errorf("a job holding a token its app no longer renews is told as %+v, want a lapsed token", got)
	}
	if held, _ := lapsed.ReadFile(t.Context(), path); string(held) != "ghs_before_the_uninstall" {
		t.Errorf("a refresh that issued nothing rewrote the file to %q", held)
	}
	if gh.minted() != 1 {
		t.Errorf("%d mints, want the installed app's one", gh.minted())
	}

	// REFUSED BY GITHUB: only a job holding a token "keeps the token it
	// holds"; one launched without must not say so. A fresh node, whose
	// issuer holds no token yet, so the refresh asks GitHub.
	gh.mu.Lock()
	gh.status = http.StatusForbidden
	gh.mu.Unlock()
	e = appEngine(t, c)
	for name, box := range map[string]struct {
		box  *sandbox.FakeSandbox
		held bool
	}{
		"empty":   {sandbox.NewFakeSandbox("box-refused-empty"), false},
		"holding": {sandbox.NewFakeSandbox("box-refused-holding"), true},
	} {
		if box.held {
			box.box.Put(path, "ghs_before_the_refusal")
		}
		job := sandbox.PendingRun{TurnID: "turn-" + name, LaunchID: "job", AgentHandle: "builder"}
		e.refreshTokenFiles(t.Context(), steps("builder"), job, box.box, takesEveryToken)
		got := e.tokenWaits.said[job.TurnID+"/"+job.LaunchID].story
		if got.held != box.held || !strings.Contains(got.refused, "403") {
			t.Errorf("%s: a refused mint is told as %+v, want held=%v and GitHub's reason", name, got, box.held)
		}
		says := got.detail()
		if keeps := strings.Contains(says, "keeps the token it holds"); keeps != box.held {
			t.Errorf("%s: the refusal says %q", name, says)
		}
		if launched := strings.Contains(says, "launched without"); launched == box.held {
			t.Errorf("%s: the refusal says %q", name, says)
		}
		if !got.failure() {
			t.Errorf("%s: a refusal is told as information, not as the failure it is", name)
		}
	}
}

// A JOB'S WAIT IS TOLD ONCE: again only when its story changes, a refusal's
// reason included, once it has resolved a token and waits anew, or once no
// poll on this node has found it for longer than a live job goes unpolled.
//
// Mutation: compare only whether the job is known, and a changed reason goes
// unsaid; drop the reason from tokenWait, and so does a refusal whose cause
// changed at GitHub.
func TestATokenWaitIsToldOncePerJob(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	w := &tokenWaits{now: func() time.Time { return now }}
	const forget = time.Minute
	awaited, lapsed := tokenWait{}, tokenWait{held: true}
	suspended := tokenWait{refused: "github: POST /app/installations/9/access_tokens: 403: suspended"}
	unapproved := tokenWait{refused: "github: POST /app/installations/9/access_tokens: 422: permissions not approved"}
	steps := []struct {
		job   string
		story tokenWait
		after time.Duration
		tell  bool
		why   string
	}{
		{"t/1", awaited, 0, true, "a job's first wait"},
		{"t/1", awaited, 15 * time.Second, false, "the same wait on the next poll"},
		{"t/1", awaited, 15 * time.Second, false, "the same wait on a third"},
		{"t/2", awaited, 0, true, "another job's wait"},
		{"t/1", lapsed, 15 * time.Second, true, "a changed story"},
		{"t/1", lapsed, 50 * time.Second, false, "a job polled within the horizon"},
		{"t/2", awaited, 0, true, "a job no poll found for longer than the horizon"},
		{"t/3", suspended, 0, true, "a job's first refusal"},
		{"t/3", suspended, 15 * time.Second, false, "the same refusal on the next poll"},
		{"t/3", unapproved, 15 * time.Second, true, "GitHub's reason changed"},
		{"t/3", unapproved, 15 * time.Second, false, "the new reason on the next poll"},
	}
	for _, step := range steps {
		now = now.Add(step.after)
		if got := w.first(step.job, step.story, forget); got != step.tell {
			t.Errorf("%s: told = %v, want %v", step.why, got, step.tell)
		}
	}
	w.settle("t/1")
	if !w.first("t/1", lapsed, forget) {
		t.Error("a job that resolved its token and lost it again was not told")
	}
}

// A TOKEN FILE THE POLL CANNOT WRITE IS TOLD ONCE FOR THE FILE, NOT EVERY POLL.
//
// A job can make its token file unwritable (a link or directory in its place,
// a read-only parent, a full disk), failing every poll alike. It is told once,
// saying the token is no longer renewed; a successful write settles it, so a
// later failure is told again. Not parallel: it adds a destination to the
// process-wide logger.
func TestATokenFileThePollCannotWriteIsToldOnce(t *testing.T) {
	logs := captureEngineLogs(t)
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	const path = ".config/crewlet/github-token"
	defaults := []sandbox.SetupStep{{
		Name: "git-auth", Files: map[string]string{path: "${GITHUB_APP_TOKEN_BUILDER}"},
	}}
	refused := errors.New("local sandbox box-1: open " + path + ": permission denied")
	box := &unwritableBox{FakeSandbox: sandbox.NewFakeSandbox("box-1"), refuse: refused}
	box.Put(path, "ghs_issued_before")
	run := sandbox.PendingRun{TurnID: "turn-1", LaunchID: "job-1", AgentHandle: "builder"}

	for range 5 {
		e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
	}
	told := logs.records("sandbox_token_refresh_failed", "builder")
	if len(told) != 1 {
		t.Fatalf("five polls of a file no write reaches logged %d lines, want one", len(told))
	}
	detail, _ := told[0]["detail"].(string)
	for _, want := range []string{"permission denied", "no longer renewed"} {
		if !strings.Contains(detail, want) {
			t.Errorf("the line does not say %q: %s", want, detail)
		}
	}
	if told[0]["file"] != path {
		t.Errorf("the line names file %v, want %s", told[0]["file"], path)
	}

	box.refuse = nil
	e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
	if held, _ := box.ReadFile(t.Context(), path); !strings.HasPrefix(string(held), "ghs_test_") {
		t.Fatalf("a poll whose write succeeds left %q in the file", held)
	}
	box.refuse = refused
	box.Put(path, "ghs_put_back_by_the_job")
	e.refreshTokenFiles(t.Context(), defaults, run, box, takesEveryToken)
	if got := len(logs.records("sandbox_token_refresh_failed", "builder")); got != 2 {
		t.Errorf("a file that failed again after a write succeeded was told %d times in all, "+
			"want twice: the success settles it", got)
	}
}

// unwritableBox is a box whose writes fail with refuse while it is set, as
// under a directory the job made read-only.
type unwritableBox struct {
	*sandbox.FakeSandbox
	refuse error
}

func (b *unwritableBox) WriteFile(ctx context.Context, path string, content []byte) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.WriteFile(ctx, path, content)
}

// WriteStream fails as WriteFile does: a directory made read-only refuses a
// streamed write as it refuses any other.
func (b *unwritableBox) WriteStream(ctx context.Context, path string, content io.Reader) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.WriteStream(ctx, path, content)
}

// ReplaceFileStaged, WriteFileStaged, WriteStreamStaged and WriteOutsideStaged
// fail as WriteFile does: a token file's write and a home file's take them.
func (b *unwritableBox) ReplaceFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.ReplaceFileStaged(ctx, path, content, stage)
}

func (b *unwritableBox) WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.WriteFileStaged(ctx, path, content, stage)
}

func (b *unwritableBox) WriteStreamStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.WriteStreamStaged(ctx, path, content, stage)
}

func (b *unwritableBox) WriteOutsideStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	if b.refuse != nil {
		return b.refuse
	}
	return b.FakeSandbox.WriteOutsideStaged(ctx, path, content, stage)
}

// tokenFiles finds only whole references to the seat's own variable: a file
// that mentions it inside other text is the box's own content, expanded
// there, and a file naming another seat's is not this seat's to keep.
func TestTokenFilesAreTheWholeReferencesToTheSeatsOwnVariable(t *testing.T) {
	t.Parallel()
	steps := []sandbox.SetupStep{
		{Name: "a", Files: map[string]string{
			"one":   "${GITHUB_APP_TOKEN_BUILDER}",
			"inner": "token=${GITHUB_APP_TOKEN_BUILDER}",
			"other": "${GITHUB_APP_TOKEN_PLANNER}",
		}},
		{Name: "b", Files: map[string]string{"two": " ${GITHUB_APP_TOKEN_BUILDER} "}},
	}
	got := tokenFiles(steps, "GITHUB_APP_TOKEN_BUILDER")
	if strings.Join(got, ",") != "one,two" {
		t.Errorf("tokenFiles = %v, want [one two]", got)
	}
}

// A SEAT'S CHILDREN ARE RENEWED BEFORE THEIR TOKEN RUNS SHORT, and a seat
// whose children hold none arms nothing.
func TestARenewalIsArmedOnlyForAnIssuedToken(t *testing.T) {
	t.Parallel()
	gh := newAppGitHub(t)
	c := appCompany(t, gh.url, true)
	e := appEngine(t, c)
	s := &seatChildren{handle: "builder", lease: t.Context()}
	s.idle.L = &s.mu

	_, token := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), github.ToolTokenLife)
	e.armRenewal(s, token)
	if s.renew != nil {
		t.Fatal("a pass that was never asked for the token armed a renewal")
	}
	token.Lookup(token.name)
	e.armRenewal(s, token)
	if s.renew == nil {
		t.Fatal("children started with an issued token have no renewal armed")
	}
	s.renew.Stop()

	e.armRenewal(s, nil)
	if s.renew != nil {
		t.Error("a pass that issued nothing left a renewal armed")
	}
}

// A SEAT'S WORKFLOWS PERMISSION REACHES THE MINT, and its absence does too:
// minted without it, every push touching `.github/workflows` is refused, and
// a seat not holding it must never be handed it.
func TestASeatsWorkflowsPermissionIsWhatItsTokenAsksFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		builder string
		want    string
	}{
		"held":   {"          workflows: write\n", "write"},
		"absent": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gh := newAppGitHub(t)
			company := appCompanyWith(t, gh.url, true, c.builder)
			e := appEngine(t, company)
			env, _ := e.seatResolver(t.Context(), company, company.Org.AgentSeatByHandle("builder"), github.ToolTokenLife)
			if token := env.Value("${GITHUB_APP_TOKEN_BUILDER}"); token == "" {
				t.Fatal("the seat's own token did not resolve")
			}
			gh.mu.Lock()
			defer gh.mu.Unlock()
			if len(gh.asked) != 1 {
				t.Fatalf("%d mints, want one", len(gh.asked))
			}
			if got := gh.asked[0][github.PermissionWorkflows]; got != c.want {
				t.Errorf("the mint asked for workflows=%q, want %q", got, c.want)
			}
			if got := gh.asked[0]["contents"]; got != "write" {
				t.Errorf("a Contents (Read and write) mint asked for contents=%q", got)
			}
		})
	}
}
