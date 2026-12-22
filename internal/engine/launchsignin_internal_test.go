package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// Where an entry and an agent each send their calls in these cases.
const (
	entryURL = "https://entry.example.com/v1"
	agentURL = "https://agent.example.com/v1"
)

// signInCompany is a company whose agent has settings, on a Claude Code entry
// that signs in with key at [entryURL].
func signInCompany(t *testing.T, key string, settings map[string]string) (*Company, *org.Role, *harness.Provider) {
	t.Helper()
	c, seat := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "claude-golden",
		env: map[string]string{"ANTHROPIC_BASE_URL": entryURL, "ANTHROPIC_AUTH_TOKEN": key}})
	if settings != nil {
		seat.Sandbox = &org.RoleSandbox{Env: settings}
	}
	return c, seat, launchable(t, c, seat)
}

// A RUN SIGNS IN ONLY AT THE ADDRESS THAT SIGN-IN WAS CONFIGURED WITH, though
// the agent's own settings for either changed while the launch waited. A first
// launch ends, naming no address and no key; a relaunch goes on with the
// agent's address and sign-in both as they are now, or with the entry's own
// where the agent has no sign-in left. A setting that is neither ends nothing.
//
// Mutations, each red: judge the entry alone; let a first launch go on; keep the
// address where the sign-in was taken out; keep the launch's own pair; forget
// an address of a family.
func TestAnAgentsAddressAndSignInAreOneRevisionsAtALaunch(t *testing.T) {
	t.Parallel()
	own := map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_AUTH_TOKEN": "${TEAM_TOKEN}", "MODE": "strict"}
	vertex := map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "VERTEX_REGION_CLAUDE_NEXT": "europe-west1"}
	for name, tc := range map[string]struct {
		before, after map[string]string
		// want is what a relaunch is given, and gone what it is not.
		want map[string]string
		gone []string
		same bool
	}{
		"both taken out": {before: own, after: map[string]string{"MODE": "strict"},
			want: map[string]string{"ANTHROPIC_BASE_URL": entryURL, "ANTHROPIC_AUTH_TOKEN": "entry-now"}},
		"the sign-in taken out": {before: own, after: map[string]string{"ANTHROPIC_BASE_URL": agentURL},
			want: map[string]string{"ANTHROPIC_BASE_URL": entryURL, "ANTHROPIC_AUTH_TOKEN": "entry-now"}},
		"the only address taken out": {before: map[string]string{"ANTHROPIC_BASE_URL": agentURL}, after: nil,
			want: map[string]string{"ANTHROPIC_BASE_URL": entryURL, "ANTHROPIC_AUTH_TOKEN": "entry-now"}},
		"both replaced": {before: own,
			after: map[string]string{"ANTHROPIC_BASE_URL": agentURL + "/next", "ANTHROPIC_API_KEY": "${NEXT_KEY}"},
			want:  map[string]string{"ANTHROPIC_BASE_URL": agentURL + "/next", "ANTHROPIC_API_KEY": "next-key"},
			gone:  []string{"ANTHROPIC_AUTH_TOKEN"}},
		"an address of a family taken out with its sign-in": {before: vertex, after: nil,
			want: map[string]string{"ANTHROPIC_BASE_URL": entryURL, "ANTHROPIC_AUTH_TOKEN": "entry-now"},
			gone: []string{"CLAUDE_CODE_USE_VERTEX", "VERTEX_REGION_CLAUDE_NEXT"}},
		"an address of a family changed": {before: vertex,
			after: map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "VERTEX_REGION_CLAUDE_NEXT": "us-east5"},
			want:  map[string]string{"VERTEX_REGION_CLAUDE_NEXT": "us-east5"}, gone: []string{"ANTHROPIC_AUTH_TOKEN"}},
		"another setting changed": {before: own, same: true,
			after: map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_AUTH_TOKEN": "${TEAM_TOKEN}"},
			want:  map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_AUTH_TOKEN": "team-token", "MODE": "strict"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat, agent := signInCompany(t, "entry-before", tc.before)
			now, _, _ := signInCompany(t, "entry-now", tc.after)
			e := &Engine{issuers: []seatIssuer{}, environ: config.MapSource{"TEAM_TOKEN": "team-token", "NEXT_KEY": "next-key"}}
			e.epoch.current.Store(now)

			_, err := e.launchGiven(t.Context(), c, seat, agent, nil, false)
			switch {
			case tc.same && err != nil:
				t.Errorf("a first launch ended: %v", err)
			case !tc.same && err == nil:
				t.Error("a first launch went on with settings of two revisions")
			case err != nil && (strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "token")):
				t.Errorf("the ending says %q, want no address and no key", err)
			}
			given, err := e.launchGiven(t.Context(), c, seat, agent, nil, true)
			if err != nil {
				t.Fatalf("a resumed turn's relaunch ended: %v", err)
			}
			if !holdsPairs(given.Env, tc.want) {
				t.Errorf("the relaunch is given %v, want %v", given.Env, tc.want)
			}
			for _, name := range tc.gone {
				if value, held := given.Env[name]; held {
					t.Errorf("the relaunch is given %s=%q, of the settings it no longer has", name, value)
				}
			}
			if given.SignInID == sandbox.NoSignIn {
				t.Error("the relaunch starts with no sign-in")
			}
		})
	}
}

// WHETHER AN AGENT SIGNS IN ITSELF IS WHAT IT DECLARES, NOT WHAT RESOLVED, on
// every harness: with its own sign-in absent the run is given none of the
// entry's, and starts signed in to nothing. One it may go without
// (optional_keys) leaves the entry's in its place, at the entry's address alone;
// an agent that sets only an address gets the entry's key there, as configured;
// and its own key is not sent to the entry's address where its own is absent.
//
// Mutations, each red: judge by the values that resolved; judge by name alone;
// count an optional one as declared; let one stand at the agent's address; lay
// the agent's key at the entry's address.
func TestAnAgentThatSignsInItselfIsNeverGivenItsEntrysSignIn(t *testing.T) {
	t.Parallel()
	for _, name := range harnessprofile.ExecutorRunners() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			profile, ok := harnessprofile.Builtin(name)
			if !ok {
				t.Fatalf("no profile %q", name)
			}
			cfg := harness.Config{Key: "plan", Harness: name, Model: "some-model", StateDir: t.TempDir(), Timeout: time.Minute}
			key := profile.APIKeyEnv
			if profile.EnvSignIn {
				key, cfg.Model = "OPENAI_API_KEY", "openai/some-model"
				cfg.Env = map[string]string{key: "company-key"}
			} else {
				cfg.Auth = harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"}
			}
			entry, err := harness.New(cfg)
			if err != nil {
				t.Fatalf("harness.New: %v", err)
			}
			// The address that key is sent to, where the harness reads one.
			var address string
			for _, route := range profile.IdentityEnv {
				if strings.HasSuffix(route, "_BASE_URL") && (!profile.EnvSignIn || route == "OPENAI_BASE_URL") {
					address = route
					break
				}
			}
			for _, tc := range []struct {
				what      string
				values    map[string]string
				absent    map[string]bool
				addressed bool
				key       string
			}{
				{what: "a key that is absent", absent: map[string]bool{key: false}},
				{what: "its address, and a key that is absent", addressed: true,
					values: map[string]string{address: agentURL}, absent: map[string]bool{key: false}},
				{what: "its address, and an optional key that is absent", addressed: true,
					values: map[string]string{address: agentURL}, absent: map[string]bool{key: true}},
				{what: "an optional key that is absent", absent: map[string]bool{key: true}, key: "company-key"},
				{what: "its address alone", addressed: true, values: map[string]string{address: agentURL}, key: "company-key"},
				{what: "a key of its own", values: map[string]string{key: "agents-key"}, key: "agents-key"},
				{what: "a key, and an address that is absent", addressed: true,
					values: map[string]string{key: "agents-key"}, absent: map[string]bool{address: false}},
			} {
				if tc.addressed && address == "" {
					continue
				}
				run := newExecutorEnv(entry, runEnv{env: tc.values, absent: tc.absent})
				if got := run.env[key]; got != tc.key || run.signIn.unsigned != (tc.key == "") {
					t.Errorf("an agent that sets %s: the run has the key %q and unsigned %v, want %q",
						tc.what, got, run.signIn.unsigned, tc.key)
				}
				if tc.key == "" && strings.Contains(fmt.Sprint(run.env), "company-key") {
					t.Errorf("an agent that sets %s was given the entry's key: %v", tc.what, run.env)
				}
				if want := tc.values[address]; address != "" && run.env[address] != want {
					t.Errorf("an agent that sets %s: the run's address is %q, want %q", tc.what, run.env[address], want)
				}
			}
		})
	}
}

// A RUN WHOSE AGENT'S OWN SIGN-IN IS ABSENT STARTS WITHOUT ONE AND SAYS SO: the
// variable is told as any absent one is, and that the run is signed in to no
// model; its record names no sign-in, so how it ends is no failure of the
// entry's.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: name the
// entry's sign-in; record the ending on the entry; carry the run on as if the
// entry's sign-in had been replaced.
func TestARunWithoutItsAgentsOwnSignInIsNotItsEntrys(t *testing.T) {
	logs := captureEngineLogs(t)
	c, seat, agent := signInCompany(t, "company-key",
		map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_AUTH_TOKEN": "${TEAM_TOKEN}"})
	e := &Engine{issuers: []seatIssuer{}, environ: config.MapSource{}}
	e.epoch.current.Store(c)
	given := givenNow(t, e, c, seat, agent)
	if _, held := given.Env["ANTHROPIC_AUTH_TOKEN"]; held || given.Env["ANTHROPIC_BASE_URL"] != agentURL ||
		slices.Contains(given.Secrets, "company-key") || given.SignInID != sandbox.NoSignIn {
		t.Errorf("the run is given %+v, want the agent's address and no sign-in", given)
	}
	for _, event := range []string{"sandbox_env_unresolved", "sandbox_run_not_signed_in"} {
		if told := logs.records(event, seat.Handle()); len(told) != 1 ||
			!strings.Contains(fmt.Sprint(told[0]), "ANTHROPIC_AUTH_TOKEN") {
			t.Errorf("%s is told as %v, want one line naming the variable", event, told)
		}
	}
	run := sandbox.PendingRun{TurnID: "t1", AgentHandle: seat.Handle(),
		Launch: sandbox.LaunchRecord{ProviderKey: "plan", SignInID: given.SignInID}}
	refused := sandbox.RunEnding{Text: "Failed to authenticate. API Error: 401 {\"type\":\"error\"}",
		Error: "Failed to authenticate. API Error: 401", At: time.Now()}
	e.noteRunEnded(t.Context(), c, run, refused)
	if err := planOf(t, c).Unready(t.Context()); err != nil || planOf(t, c).Plan().State(time.Now()).LastFailure != nil {
		t.Errorf("the entry is blamed for a run it did not sign in: %v", err)
	}
	if told := logs.records("executor_run_ended_on_a_replaced_sign_in", seat.Handle()); len(told) != 0 {
		t.Errorf("the run is said to have run on a sign-in its entry replaced: %v", told)
	}
	if carried := e.signInReplaced(t.Context(), c, resumeInput{Run: run, Ended: refused}); carried != nil {
		t.Errorf("the run is carried on as %+v, though no sign-in was replaced", carried)
	}
}

// A TOOL SERVER REACHED OTHERWISE NOW IS WITHHELD, WITH THE LINE A WITHDRAWN ONE
// GETS: its values are the running company's, and the address or command they
// would go to is the launch's own.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: hand one
// over at its old url; judge the url alone; judge every server by one of them.
func TestAToolServerThatMovedWhileALaunchWaitedIsWithheld(t *testing.T) {
	company := func(t *testing.T, servers string) (*Company, *org.Role, *harness.Provider) {
		c := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    claude: {model: claude-sonnet-5}
mcp_servers:
`+servers+`
  - {name: other, transport: http, url: "https://other.example.com/", tools: {default: allow}}
roles:
  - name: Builder
    handle: builder
    llm: claude
    sandbox: {env: {KEPT: "${TRACKER_TOKEN}"}, mcp: {servers: [tracker, other]}}
`)
		seat := c.Org.AgentSeatByHandle("builder")
		return c, seat, launchable(t, c, seat)
	}
	const (
		remote = `  - {name: tracker, transport: http, url: "https://a.example.com/", headers: {Authorization: "Bearer ${TRACKER_TOKEN}"}, tools: {default: allow}}`
		local  = `  - {name: tracker, command: tracker-mcp, args: [serve], env: {TRACKER_URL: "https://a.example.com/", TOKEN: "${TRACKER_TOKEN}"}, tools: {default: allow}}`
	)
	for name, tc := range map[string]struct {
		before, after string
		given         bool
	}{
		"nothing changed":         {before: remote, after: remote, given: true},
		"its description changed": {before: remote, after: strings.Replace(remote, "tracker,", "tracker, description: Work,", 1), given: true},
		"its url changed":         {before: remote, after: strings.Replace(remote, "//a.", "//b.", 1)},
		"its command changed":     {before: local, after: strings.Replace(local, "tracker-mcp", "tracker-next", 1)},
		"its arguments changed":   {before: local, after: strings.Replace(local, "serve", "serve, --next", 1)},
		"its settings changed":    {before: local, after: strings.Replace(local, "//a.", "//b.", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureEngineLogs(t)
			c, seat, agent := company(t, tc.before)
			now, _, _ := company(t, tc.after)
			e := &Engine{issuers: []seatIssuer{}, environ: config.MapSource{"TRACKER_TOKEN": "token-now"}}
			e.epoch.current.Store(now)
			given := givenNow(t, e, c, seat, agent)
			if _, held := given.MCPServers["tracker"]; held != tc.given {
				t.Errorf("the box's servers are %+v, want tracker among them: %v", given.MCPServers, tc.given)
			}
			if _, held := given.MCPServers["other"]; !held {
				t.Errorf("a server that did not move was withheld: %+v", given.MCPServers)
			}
			told := logs.records("sandbox_mcp_server_withheld", "builder")
			if tc.given != (len(told) == 0) {
				t.Fatalf("the withheld servers are told as %v", told)
			}
			if !tc.given && !strings.Contains(fmt.Sprint(told[0]), "were changed, or it was taken out") {
				t.Errorf("the withheld server is told as %v, want why", told[0])
			}
		})
	}
}
