package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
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
			entrys := tc.want["ANTHROPIC_AUTH_TOKEN"] == "entry-now"
			if given.NoLogin == entrys || (given.SignInID == sandbox.NoSignIn) == entrys {
				t.Errorf("the relaunch is kept from the entry's login: %v, and recorded under %q, though the "+
					"entry signs it in: %v", given.NoLogin, given.SignInID, entrys)
			}
		})
	}
}

// addressOf is the variable that says where each harness sends the key it is
// tested with; one that reads none is left out.
var addressOf = map[string]string{"claude-code": "ANTHROPIC_BASE_URL", "qwen-code": "OPENAI_BASE_URL",
	"copilot": "COPILOT_GH_HOST", "grok": "GROK_XAI_API_BASE_URL", "kimi-code": "KIMI_MODEL_BASE_URL",
	"hermes": "OPENAI_BASE_URL", "antigravity-cli": "GOOGLE_GEMINI_BASE_URL"}

// WHETHER AN AGENT SIGNS IN ITSELF IS WHAT IT DECLARES, NOT WHAT RESOLVED, on
// every harness, its entry on a key or on a login. Where it does, the run has
// neither, its own sign-in there or absent; one it may go without leaves the
// entry's, at the entry's address alone; an address alone gets the entry's.
//
// Mutations, each red: judge by the values that resolved; by name alone; count
// an optional one as declared; lay the agent's key at the entry's address; keep
// the login beside the agent's key, or out wherever there is one.
func TestAnAgentThatSignsInItselfIsNeverGivenItsEntrysSignIn(t *testing.T) {
	t.Parallel()
	for _, name := range harnessprofile.ExecutorRunners() {
		for _, onLogin := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s on a login %v", name, onLogin), func(t *testing.T) {
				t.Parallel()
				profile, ok := harnessprofile.Builtin(name)
				if !ok {
					t.Fatalf("no profile %q", name)
				}
				cfg := harness.Config{Key: "plan", Harness: name, Model: "some-model", StateDir: t.TempDir(), Timeout: time.Minute}
				key, entrys := profile.APIKeyEnv, "company-key"
				if profile.EnvSignIn {
					key, cfg.Model = "OPENAI_API_KEY", "openai/some-model"
				}
				switch {
				case onLogin:
					entrys = ""
				case profile.EnvSignIn:
					cfg.Env = map[string]string{key: entrys}
				default:
					cfg.Auth = harness.Auth{Mode: harness.AuthAPIKey, APIKey: entrys}
				}
				entry, err := harness.New(cfg)
				if err != nil {
					t.Fatalf("harness.New: %v", err)
				}
				address := addressOf[name]
				// A KEY NOTHING TIES TO THE RUN'S MODEL is a tool's: Hermes's
				// model names no provider, and its entry has no key of that name.
				tools := onLogin && profile.EnvSignIn && profile.ProviderNamedBy != harnessprofile.ProviderNamedByModel
				for _, tc := range []struct {
					what      string
					values    map[string]string
					absent    map[string]bool
					addressed bool
					// key is what the run has, and own whether the agent signs in.
					key string
					own bool
				}{
					{what: "a key that is absent", absent: map[string]bool{key: false}, own: !tools},
					{what: "its address, and a key that is absent", addressed: true, own: true,
						values: map[string]string{address: agentURL}, absent: map[string]bool{key: false}},
					{what: "its address, and an optional key that is absent", addressed: true, own: true,
						values: map[string]string{address: agentURL}, absent: map[string]bool{key: true}},
					{what: "an optional key that is absent", absent: map[string]bool{key: true}, key: entrys},
					{what: "its address alone", addressed: true, values: map[string]string{address: agentURL}, key: entrys},
					{what: "a key of its own", values: map[string]string{key: "agents-key"}, key: "agents-key", own: !tools},
					{what: "its address, and a key of its own", addressed: true, own: true,
						values: map[string]string{address: agentURL, key: "agents-key"}, key: "agents-key"},
					{what: "a key, and an address that is absent", addressed: true, own: true,
						values: map[string]string{key: "agents-key"}, absent: map[string]bool{address: false}},
				} {
					if tc.addressed && address == "" {
						continue
					}
					run := newExecutorEnv(entry, runEnv{env: tc.values, absent: tc.absent})
					unsigned := tc.own && tc.key == ""
					if got := run.env[key]; got != tc.key || run.signIn.unsigned != unsigned || run.signIn.entrys == tc.own {
						t.Errorf("an agent that sets %s: the run has the key %q, unsigned %v, on the entry's %v; "+
							"want %q, %v, %v", tc.what, got, run.signIn.unsigned, run.signIn.entrys, tc.key, unsigned, !tc.own)
					}
					// For a harness of many providers its login may be another
					// one's, and stays unless the agent sets that address.
					login := !tc.own || profile.EnvSignIn && !unsigned && !tc.addressed
					if run.signIn.replacesLogin() == login {
						t.Errorf("an agent that sets %s: the entry's login is in its box: %v, want %v",
							tc.what, !login, login)
					}
					if tc.own && strings.Contains(fmt.Sprint(run.env), "company-key") {
						t.Errorf("an agent that sets %s was given the entry's key: %v", tc.what, run.env)
					}
					if _, held := run.env["AGY_ADC_AUTH"]; held && tc.own {
						t.Errorf("an agent that sets %s: the run is told to use a login it is not given", tc.what)
					}
					if want := tc.values[address]; address != "" && run.env[address] != want {
						t.Errorf("an agent that sets %s: the run's address is %q, want %q", tc.what, run.env[address], want)
					}
				}
			})
		}
	}
}

// GIT WORKS IN A RUN THAT ITS AGENT SIGNS IN: the settings that the model's entry
// hands git stay whole beside the agent's own sign-in, where git refuses every
// command over a count with an entry missing. Asked of the real git.
//
// Mutation: take the name of a setting for a credential of the entry's.
func TestAnEntrysGitSettingsStayWholeBesideAnAgentsOwnSignIn(t *testing.T) {
	t.Parallel()
	entry, err := harness.New(harness.Config{Key: "plan", Harness: "claude-code", Model: "some-model",
		StateDir: t.TempDir(), Timeout: time.Minute, Auth: harness.Auth{Mode: harness.AuthEnv},
		Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "company-key", "GIT_CONFIG_COUNT": "1",
			"GIT_CONFIG_KEY_0": "core.abbrev", "GIT_CONFIG_VALUE_0": "12"}})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	run := newExecutorEnv(entry, runEnv{env: map[string]string{"ANTHROPIC_API_KEY": "agents-key"}})
	var handed []string
	for name, value := range run.env {
		if strings.HasPrefix(name, "GIT_CONFIG_") {
			handed = append(handed, name+"="+value)
		}
	}
	out, said, err := gittest.NewClient(t).Env(handed...).Try(t, "", nil, "config", "--get", "core.abbrev")
	if err != nil || strings.TrimSpace(out) != "12" {
		t.Errorf("git, handed %q, answers %q (%v: %s), want 12", handed, out, err, said)
	}
}

// NOTHING AN ENTRY SIGNS IN BY IS LEFT BESIDE AN AGENT'S OWN SIGN-IN at an
// address of its own: every variable of the harness's table, headers and second
// keys among them, the agent's there or absent.
//
// A cloud with no address of its own takes the agent's certain sign-in alone. The
// names themselves are held apart (harnessprofile's namedRoutes).
//
// Mutations, each red: go by the credential-named variables alone; pair a key
// with an address by how their names begin.
func TestNothingAnEntrySignsInByIsLeftBesideAnAgentsOwn(t *testing.T) {
	t.Parallel()
	for _, name := range harnessprofile.ExecutorRunners() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			profile, _ := harnessprofile.Builtin(name)
			for _, route := range profile.SignInRoutes {
				at := slices.Concat(route.Address, route.Endpoint, route.Place)
				names := slices.Concat(route.Signs, route.MaySign)
				if len(at) == 0 {
					continue
				}
				for _, entrys := range names {
					cfg := harness.Config{Key: "plan", Harness: name, Model: route.ID + "/some-model",
						StateDir: t.TempDir(), Timeout: time.Minute, Env: map[string]string{}}
					switch entrys {
					case profile.APIKeyEnv:
						cfg.Auth = harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"}
					case profile.TokenEnv:
						cfg.Auth = harness.Auth{Token: "company-key"}
					default:
						cfg.Env[entrys] = "company-key"
					}
					if _, subscription := profile.SubscriptionEnv[route.Switch]; route.Switch != "" && !subscription {
						cfg.Env[route.Switch] = "true"
					}
					entry, err := harness.New(cfg)
					if err != nil {
						t.Fatalf("harness.New: %v", err)
					}
					if !strings.Contains(fmt.Sprint(entry.SandboxEnv()), "company-key") {
						t.Fatalf("%s: the entry's %s is not in its env", route.ID, entrys)
					}
					owns := names
					if len(route.Address) == 0 {
						owns = route.Signs
					}
					for _, own := range owns {
						for _, there := range []bool{true, false} {
							seat := runEnv{env: map[string]string{at[0]: agentURL}, absent: map[string]bool{}}
							if there {
								seat.env[own] = "agents-key"
							} else {
								seat.absent[own] = false
							}
							run := newExecutorEnv(entry, seat)
							if strings.Contains(fmt.Sprint(run.env), "company-key") || run.signIn.entrys ||
								!run.signIn.replacesLogin() || run.signIn.unsigned == there {
								t.Errorf("%s: the agent sets %s, and %s there %v: beside the entry's %s the run has %v, "+
									"unsigned %v, on the entry's %v, its login left out %v", route.ID, at[0], own, there,
									entrys, run.env, run.signIn.unsigned, run.signIn.entrys, run.signIn.replacesLogin())
							}
						}
					}
				}
			}
		})
	}
}

// WHAT COUNTS AS AN AGENT'S ADDRESS OR SIGN-IN: a cloud's region or endpoint, set for
// its tools, only where that cloud is on; a provider's own key; and, on a harness of many
// providers, an absent key for the model's provider alone, and one two of them share only
// where the agent sets an address it serves. Mutations, each red: count a region wherever
// it is set, or beside keys that only displace the entry's; hold an AWS endpoint as a
// region, or as an address off its cloud; leave out the file an AWS profile is in, or the
// region's own address, set it on the agent's sign-in, or take one the entry sets for
// another service; judge an absent key whatever the model's provider; leave the login's
// switch beside a key; take a shared key wherever a route of it is the agent's; count an
// off switch, one whose keys are absent, or a header beside an absent key; let keys displace
// a header where the entry skips signing; record a run as the entry's whose key was taken;
// take the name of a setting the entry hands git for a credential of its own.
func TestWhatCountsAsAnAgentsOwnSignIn(t *testing.T) {
	t.Parallel()
	bedrock := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "company-key"}
	bearer := map[string]string{"AWS_REGION": "eu-west-1", "AWS_BEARER_TOKEN_BEDROCK": "company-key"}
	tool := map[string]string{"AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "tools-id", "AWS_SECRET_ACCESS_KEY": "tools-secret"}
	awsKeys := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1", "AWS_ACCESS_KEY_ID": "company-id",
		"AWS_SECRET_ACCESS_KEY": "company-secret"}
	skips := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "CLAUDE_CODE_SKIP_BEDROCK_AUTH": "1", "ANTHROPIC_BEDROCK_BASE_URL": entryURL,
		"ANTHROPIC_CUSTOM_HEADERS": "x-gateway: company", "AWS_ACCESS_KEY_ID": "company-id", "AWS_SECRET_ACCESS_KEY": "company-secret"}
	regional := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1", "AWS_BEARER_TOKEN_BEDROCK": "company-key"}
	endpoint := map[string]string{"AWS_ENDPOINT_URL": agentURL, "AWS_ACCESS_KEY_ID": "agents-id", "AWS_SECRET_ACCESS_KEY": "agents-secret"}
	awsFile := map[string]string{"AWS_CONFIG_FILE": "/home/agent/aws"}
	openai := map[string]string{"HERMES_INFERENCE_PROVIDER": "openai-api", "OPENAI_API_KEY": "company-key",
		"OPENROUTER_API_KEY": "company-router"}
	for name, tc := range map[string]struct {
		harness, model string
		entry          map[string]string
		auth           harness.Auth
		values         map[string]string
		absent         []string
		mayBeAbsent    []string
		want           map[string]string
		gone           []string
		unsigned       bool
		entrys, login  bool
	}{
		"a region for a cloud's own tools": {harness: "claude-code", values: map[string]string{"ANTHROPIC_API_KEY": "agents-key"},
			absent: []string{"AWS_REGION"}, want: map[string]string{"ANTHROPIC_API_KEY": "agents-key"}},
		"an entry's settings for git": {harness: "claude-code", auth: harness.Auth{Mode: harness.AuthEnv},
			entry: map[string]string{"ANTHROPIC_AUTH_TOKEN": "company-key", "GIT_CONFIG_COUNT": "1",
				"GIT_CONFIG_KEY_0": "core.abbrev", "GIT_CONFIG_VALUE_0": "12"},
			values: map[string]string{"ANTHROPIC_API_KEY": "agents-key"}, gone: []string{"ANTHROPIC_AUTH_TOKEN"},
			want: map[string]string{"ANTHROPIC_API_KEY": "agents-key", "GIT_CONFIG_COUNT": "1",
				"GIT_CONFIG_KEY_0": "core.abbrev", "GIT_CONFIG_VALUE_0": "12"}},
		"settings for git of both, which sign no agent in": {harness: "hermes", entrys: true, login: true,
			entry:  map[string]string{"OPENAI_API_KEY": "company-key", "GIT_CONFIG_KEY_0": "core.abbrev"},
			values: map[string]string{"GIT_CONFIG_KEY_0": "core.editor"},
			want:   map[string]string{"OPENAI_API_KEY": "company-key", "GIT_CONFIG_KEY_0": "core.editor"}},
		"the same beside an entry on that cloud": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"ANTHROPIC_API_KEY": "agents-key", "AWS_ACCESS_KEY_ID": "tool"},
			absent: []string{"AWS_REGION"}, want: map[string]string{"ANTHROPIC_API_KEY": "agents-key"},
			gone: []string{"CLAUDE_CODE_USE_BEDROCK", "AWS_BEARER_TOKEN_BEDROCK"}},
		"a region where the agent turns the cloud on": {harness: "claude-code", unsigned: true,
			values: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "agents-key"},
			absent: []string{"AWS_REGION"}, gone: []string{"CLAUDE_CODE_USE_BEDROCK", "AWS_BEARER_TOKEN_BEDROCK"}},
		"a cloud the agent turns on, its keys there absent": {harness: "claude-code", unsigned: true,
			values:      map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "us-east-1"},
			mayBeAbsent: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, gone: []string{"CLAUDE_CODE_USE_BEDROCK"}},
		"the same beside a profile of its own": {harness: "claude-code",
			values:      map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_PROFILE": "agent"},
			mayBeAbsent: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
			want:        map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_PROFILE": "agent"}},
		"a header beside a key that is absent": {harness: "claude-code", unsigned: true,
			values: map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_CUSTOM_HEADERS": "x-agent: one"},
			absent: []string{"ANTHROPIC_AUTH_TOKEN"}, want: map[string]string{"ANTHROPIC_BASE_URL": agentURL},
			gone: []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS"}},
		"a cloud's keys for its tools": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ACCESS_KEY_ID": "tool"}, entrys: true, login: true, want: bedrock},
		"a cloud's keys and region for its tools": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: tool, entrys: true, login: true, want: bedrock},
		"the same, the keys absent": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_REGION": "us-east-1"}, absent: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
			entrys: true, login: true, want: bedrock},
		"the same on OpenCode": {harness: "opencode", model: "amazon-bedrock/some-model", entry: bearer, values: tool,
			entrys: true, login: true, want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key"}},
		"keys in place of the entry's own": {harness: "claude-code", auth: harness.Auth{Mode: harness.AuthEnv},
			entry: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "company-id",
				"AWS_SECRET_ACCESS_KEY": "company-secret", "AWS_SESSION_TOKEN": "company-session"},
			values: tool, want: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "tools-id"},
			gone: []string{"AWS_SESSION_TOKEN"}},
		"a tool's keys beside an entry that skips signing": {harness: "claude-code", entry: skips,
			auth: harness.Auth{Mode: harness.AuthEnv}, values: tool, entrys: true, login: true,
			want: map[string]string{"ANTHROPIC_CUSTOM_HEADERS": "x-gateway: company", "AWS_ACCESS_KEY_ID": "tools-id"}},
		"the same, signing turned on again": {harness: "claude-code", entry: skips, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"CLAUDE_CODE_SKIP_BEDROCK_AUTH": "0", "AWS_ACCESS_KEY_ID": "agents-id"},
			want:   map[string]string{"AWS_ACCESS_KEY_ID": "agents-id"}, gone: []string{"ANTHROPIC_CUSTOM_HEADERS"}},
		"a workload's identity on Codex beside the entry's": {harness: "codex",
			entry:  map[string]string{"OPENAI_FEDERATION_RULE_ID": "company", "OPENAI_WORKLOAD_IDENTITY_CONTEXT": "company"},
			values: map[string]string{"OPENAI_FEDERATION_RULE_ID": "agents"},
			want:   map[string]string{"OPENAI_FEDERATION_RULE_ID": "agents"}, gone: []string{"OPENAI_WORKLOAD_IDENTITY_CONTEXT"}},
		"that identity's context alone": {harness: "codex", auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"},
			values: map[string]string{"OPENAI_WORKLOAD_IDENTITY_CONTEXT": "tools"}, entrys: true, login: true,
			want: map[string]string{"CODEX_API_KEY": "company-key"}},
		"a tool's keys on pi, whose entry skips signing": {harness: "pi", model: "amazon-bedrock/some-model",
			entry:  map[string]string{"AWS_ACCESS_KEY_ID": "company-id", "AWS_BEDROCK_SKIP_AUTH": "1"},
			values: tool, entrys: true, login: true, want: map[string]string{"AWS_ACCESS_KEY_ID": "tools-id"}},
		"the same by a word pi does not take": {harness: "pi", model: "amazon-bedrock/some-model",
			entry:  map[string]string{"AWS_ACCESS_KEY_ID": "company-id", "AWS_SESSION_TOKEN": "company-session", "AWS_BEDROCK_SKIP_AUTH": "true"},
			values: tool, login: true, want: map[string]string{"AWS_ACCESS_KEY_ID": "tools-id"}, gone: []string{"AWS_SESSION_TOKEN"}},
		"keys of its tools that may be absent, and their region": {harness: "claude-code", entry: awsKeys,
			auth: harness.Auth{Mode: harness.AuthEnv}, values: map[string]string{"AWS_REGION": "us-east-1"},
			mayBeAbsent: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, entrys: true, login: true,
			want: map[string]string{"AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "company-id", "AWS_SECRET_ACCESS_KEY": "company-secret"}},
		"the same on Hermes": {harness: "hermes",
			entry:       map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_ACCESS_KEY_ID": "company-id"},
			values:      map[string]string{"AWS_REGION": "us-east-1"},
			mayBeAbsent: []string{"AWS_ACCESS_KEY_ID"}, entrys: true, login: true, want: map[string]string{"AWS_ACCESS_KEY_ID": "company-id"}},
		"a project of its tools, and their login file that may be absent": {harness: "opencode", model: "google-vertex/some-model",
			entry:       map[string]string{"GOOGLE_VERTEX_PROJECT": "company", "GOOGLE_APPLICATION_CREDENTIALS": "/company.json"},
			values:      map[string]string{"GOOGLE_CLOUD_PROJECT": "tools"},
			mayBeAbsent: []string{"GOOGLE_APPLICATION_CREDENTIALS"}, entrys: true, login: true,
			want: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/company.json"}},
		"keys in place of the entry's own, their region absent": {harness: "claude-code", entry: awsKeys,
			auth:   harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ACCESS_KEY_ID": "tools-id", "AWS_SECRET_ACCESS_KEY": "tools-secret"},
			absent: []string{"AWS_REGION"},
			want:   map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1", "AWS_ACCESS_KEY_ID": "tools-id"}},
		"an AWS endpoint and keys, the region known": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: endpoint, entrys: true, login: true, want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key",
				"AWS_ENDPOINT_URL": agentURL, "AWS_ACCESS_KEY_ID": "agents-id",
				"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com"}},
		"the same, its own token absent": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL}, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			entrys: true, login: true, want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key",
				"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com"}},
		"an AWS configuration file for its tools": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_CONFIG_FILE": "/home/agent/aws", "AWS_REGION": "cn-north-1"}, entrys: true, login: true,
			want: map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.cn-north-1.amazonaws.com.cn"}},
		"an AWS credentials file for its tools": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_SHARED_CREDENTIALS_FILE": "/home/agent/aws"}, entrys: true, login: true,
			want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key",
				"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com"}},
		"an AWS endpoint beside the entry's": {harness: "claude-code", auth: harness.Auth{Mode: harness.AuthEnv},
			entry: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "company-key",
				"AWS_ENDPOINT_URL": entryURL}, values: endpoint, entrys: true, login: true,
			want: map[string]string{"AWS_ENDPOINT_URL": agentURL, "AWS_ENDPOINT_URL_BEDROCK": entryURL}},
		"the same, the entry's own for another service": {harness: "claude-code", auth: harness.Auth{Mode: harness.AuthEnv},
			entry: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_BEARER_TOKEN_BEDROCK": "company-key",
				"AWS_REGION": "eu-west-1", "AWS_ENDPOINT_URL_STS": entryURL}, values: endpoint, entrys: true, login: true,
			want: map[string]string{"AWS_ENDPOINT_URL_BEDROCK": "https://bedrock.eu-west-1.amazonaws.com"}},
		"an AWS endpoint and keys, no region known": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: endpoint, want: endpoint, gone: []string{"AWS_BEARER_TOKEN_BEDROCK", "AWS_ENDPOINT_URL_BEDROCK"}},
		"the same, a region whose hosts are unknown": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL, "AWS_ACCESS_KEY_ID": "agents-id", "AWS_REGION": "us-iso-east-1"},
			gone:   []string{"AWS_BEARER_TOKEN_BEDROCK", "AWS_ENDPOINT_URL_BEDROCK"}},
		"where a web identity is exchanged, and its own token absent": {harness: "claude-code", unsigned: true,
			auth: harness.Auth{Mode: harness.AuthEnv}, entry: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-west-1",
				"AWS_ROLE_ARN": "company-role", "AWS_WEB_IDENTITY_TOKEN_FILE": "/company"},
			values: map[string]string{"AWS_ENDPOINT_URL_STS": agentURL}, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			gone: []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ENDPOINT_URL_BEDROCK"}},
		"the same beside a token of the entry's": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL_STS": agentURL, "AWS_ACCESS_KEY_ID": "tools-id"}, entrys: true, login: true,
			want: regional},
		"Bedrock's own endpoint and keys": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL_BEDROCK": agentURL, "AWS_ACCESS_KEY_ID": "agents-id"},
			want:   map[string]string{"AWS_ENDPOINT_URL_BEDROCK": agentURL}, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"an AWS endpoint and a token of its own": {harness: "claude-code", entry: regional, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL, "AWS_BEARER_TOKEN_BEDROCK": "agents-key"},
			want:   map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "agents-key"}, gone: []string{"AWS_ENDPOINT_URL_BEDROCK"}},
		"where Codex asks whose a token is, and its own that may be absent": {harness: "codex", unsigned: true,
			entry:  map[string]string{"CODEX_ACCESS_TOKEN": "company-key"},
			values: map[string]string{"CODEX_AUTHAPI_BASE_URL": agentURL}, mayBeAbsent: []string{"CODEX_ACCESS_TOKEN"},
			gone: []string{"CODEX_ACCESS_TOKEN"}},
		"a Vertex endpoint, and its own key that may be absent": {harness: "pi", model: "google-vertex/some-model", unsigned: true,
			entry:  map[string]string{"GOOGLE_CLOUD_API_KEY": "company-key"},
			values: map[string]string{"GOOGLE_VERTEX_BASE_URL": agentURL}, mayBeAbsent: []string{"GOOGLE_CLOUD_API_KEY"},
			gone: []string{"GOOGLE_CLOUD_API_KEY"}},
		"its tools' gateway, and its own key there": {harness: "hermes", entry: map[string]string{"HERMES_INFERENCE_PROVIDER": "nous"},
			values: map[string]string{"FIRECRAWL_GATEWAY_URL": agentURL, "NOUS_API_KEY": "agents-key"},
			want:   map[string]string{"NOUS_API_KEY": "agents-key"}},
		"the same on pi": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer, values: endpoint,
			want: endpoint, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"the same on Hermes, by its provider": {harness: "hermes", values: endpoint, want: endpoint,
			entry: map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "company-key"},
			gone:  []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"Bedrock's own endpoint and keys on Hermes": {harness: "hermes",
			entry:  map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "company-key"},
			values: map[string]string{"AWS_ENDPOINT_URL_BEDROCK": agentURL, "AWS_ACCESS_KEY_ID": "agents-id"},
			want:   map[string]string{"AWS_ENDPOINT_URL_BEDROCK": agentURL}, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"an AWS endpoint, and its own token that may be absent": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer,
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL}, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			unsigned: true, want: map[string]string{"AWS_ENDPOINT_URL": agentURL}, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"an AWS configuration file, and its own token that may be absent": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer,
			values: awsFile, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"}, unsigned: true, want: awsFile,
			gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"that file and token on OpenCode": {harness: "opencode", model: "amazon-bedrock/some-model", entry: bearer,
			values: awsFile, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"}, unsigned: true, want: awsFile,
			gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"that file and token on Hermes": {harness: "hermes", values: awsFile, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			entry:    map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "company-key"},
			unsigned: true, want: awsFile, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"a profile by its other name on Hermes, and that token": {harness: "hermes", unsigned: true,
			entry:  map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "company-key"},
			values: map[string]string{"AWS_DEFAULT_PROFILE": "agent"}, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"},
			gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"that file alone": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer, values: awsFile,
			entrys: true, login: true, want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key"}},
		"that file and keys for its tools": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer,
			values: map[string]string{"AWS_CONFIG_FILE": "/home/agent/aws", "AWS_ACCESS_KEY_ID": "tools-id",
				"AWS_SECRET_ACCESS_KEY": "tools-secret"}, entrys: true, login: true,
			want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key", "AWS_ACCESS_KEY_ID": "tools-id"}},
		"a profile and keys for its tools on Hermes": {harness: "hermes", entrys: true, login: true,
			entry: map[string]string{"HERMES_INFERENCE_PROVIDER": "bedrock", "AWS_BEARER_TOKEN_BEDROCK": "company-key"},
			values: map[string]string{"AWS_PROFILE": "tools", "AWS_ACCESS_KEY_ID": "tools-id",
				"AWS_SECRET_ACCESS_KEY": "tools-secret"},
			want: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key", "AWS_PROFILE": "tools"}},
		"that file off that cloud": {harness: "pi", model: "openai/some-model", entry: map[string]string{"OPENAI_API_KEY": "company-key"},
			values: awsFile, mayBeAbsent: []string{"AWS_BEARER_TOKEN_BEDROCK"}, entrys: true, login: true,
			want: map[string]string{"OPENAI_API_KEY": "company-key"}},
		"an AWS endpoint alone": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL}, entrys: true, login: true, want: bedrock},
		"an AWS endpoint and keys for its tools, off that cloud": {harness: "claude-code", values: endpoint, entrys: true, login: true},
		"the same beside a login, on pi":                         {harness: "pi", model: "openai/some-model", values: endpoint, entrys: true, login: true},
		"the same on Hermes, on another provider": {harness: "hermes", entry: openai, values: endpoint, entrys: true, login: true,
			want: map[string]string{"OPENAI_API_KEY": "company-key"}},
		"an AWS endpoint and keys where nothing names the provider": {harness: "hermes", values: endpoint,
			entry: map[string]string{"AWS_BEARER_TOKEN_BEDROCK": "company-key"}, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"another AWS service's endpoint, and keys for it": {harness: "claude-code", entry: regional,
			auth:   harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"AWS_ENDPOINT_URL_S3": agentURL, "AWS_ACCESS_KEY_ID": "tools-id"},
			entrys: true, login: true, want: regional, gone: []string{"AWS_ENDPOINT_URL_BEDROCK"}},
		"a cloud turned off that is not on": {harness: "claude-code", values: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"},
			entrys: true, login: true},
		"the entry's cloud turned off": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "0"}, unsigned: true, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"an address and a header off the entry's cloud": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_CUSTOM_HEADERS": "x-agent: one"},
			want:   map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_CUSTOM_HEADERS": "x-agent: one"},
			gone:   []string{"CLAUDE_CODE_USE_BEDROCK", "AWS_BEARER_TOKEN_BEDROCK"}},
		"a key another route shares": {harness: "hermes", entry: openai, values: map[string]string{"OPENROUTER_API_KEY": "agents-key"},
			entrys: true, login: true, want: map[string]string{"OPENAI_API_KEY": "company-key", "OPENROUTER_API_KEY": "agents-key"}},
		"the same, no provider named": {harness: "hermes", login: true,
			entry:  map[string]string{"OPENAI_API_KEY": "company-key", "OPENROUTER_API_KEY": "company-router"},
			values: map[string]string{"OPENROUTER_API_KEY": "agents-key"}, want: map[string]string{"OPENAI_API_KEY": "company-key"}},
		"another plan's key of one vendor": {harness: "hermes", entrys: true, login: true,
			entry: map[string]string{"HERMES_INFERENCE_PROVIDER": "alibaba", "DASHSCOPE_API_KEY": "company-key",
				"ALIBABA_CODING_PLAN_API_KEY": "company-plan"},
			values: map[string]string{"ALIBABA_CODING_PLAN_API_KEY": "agents-key"}, want: map[string]string{"DASHSCOPE_API_KEY": "company-key"}},
		"an address the model's key serves too": {harness: "hermes", entry: openai, unsigned: true,
			values: map[string]string{"OPENROUTER_BASE_URL": agentURL, "OPENROUTER_API_KEY": "agents-key"},
			want:   map[string]string{"OPENROUTER_API_KEY": "agents-key"}, gone: []string{"OPENAI_API_KEY"}},
		"a key that serves the model's route last": {harness: "hermes", entrys: true, login: true,
			entry: map[string]string{"HERMES_INFERENCE_PROVIDER": "openrouter", "OPENAI_API_KEY": "company-key",
				"OPENROUTER_API_KEY": "company-router"},
			values: map[string]string{"OPENAI_API_KEY": "agents-key"}, want: map[string]string{"OPENROUTER_API_KEY": "company-router"}},
		"Codex by a token of its own": {harness: "codex", auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"},
			values: map[string]string{"CODEX_ACCESS_TOKEN": "agents-key"}, want: map[string]string{"CODEX_ACCESS_TOKEN": "agents-key"},
			gone: []string{"CODEX_API_KEY"}},
		"Codex by a workload's identity of its own": {harness: "codex", auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"},
			values: map[string]string{"OPENAI_FEDERATION_RULE_ID": "agents-rule", "OPENAI_IDENTITY_TOKEN_FILE": "/home/agent/token"},
			want:   map[string]string{"OPENAI_FEDERATION_RULE_ID": "agents-rule"}, gone: []string{"CODEX_API_KEY"}},
		"pi by a workload's identity of its own": {harness: "pi", model: "anthropic/some-model", login: true,
			entry: map[string]string{"ANTHROPIC_API_KEY": "company-key", "ANTHROPIC_WORKSPACE_ID": "company"},
			values: map[string]string{"ANTHROPIC_FEDERATION_RULE_ID": "agents-rule", "ANTHROPIC_ORGANIZATION_ID": "agents",
				"ANTHROPIC_IDENTITY_TOKEN_FILE": "/home/agent/token"},
			want: map[string]string{"ANTHROPIC_ORGANIZATION_ID": "agents"}, gone: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_WORKSPACE_ID"}},
		"an organization's id for a tool": {harness: "pi", model: "anthropic/some-model", entrys: true, login: true,
			entry:  map[string]string{"ANTHROPIC_API_KEY": "company-key"},
			values: map[string]string{"ANTHROPIC_ORGANIZATION_ID": "tools"}, want: map[string]string{"ANTHROPIC_API_KEY": "company-key"}},
		"an AWS endpoint that takes no signing": {harness: "pi", model: "amazon-bedrock/some-model", entry: bearer,
			values: map[string]string{"AWS_ENDPOINT_URL": agentURL, "AWS_BEDROCK_SKIP_AUTH": "1"},
			want:   map[string]string{"AWS_BEDROCK_SKIP_AUTH": "1"}, gone: []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"its own keys on the entry's cloud": {harness: "claude-code", entry: bedrock, auth: harness.Auth{Mode: harness.AuthEnv},
			values: map[string]string{"ANTHROPIC_BEDROCK_BASE_URL": agentURL, "AWS_ACCESS_KEY_ID": "agents-key"},
			want:   map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_ACCESS_KEY_ID": "agents-key"},
			gone:   []string{"AWS_BEARER_TOKEN_BEDROCK"}},
		"a provider's key whose address is absent": {harness: "copilot", unsigned: true,
			entry:  map[string]string{"COPILOT_PROVIDER_BASE_URL": entryURL, "COPILOT_PROVIDER_API_KEY": "company-key"},
			values: map[string]string{"COPILOT_PROVIDER_API_KEY": "agents-key"}, absent: []string{"COPILOT_PROVIDER_BASE_URL"},
			gone: []string{"COPILOT_PROVIDER_API_KEY"}},
		"a key where the entry has a login": {harness: "antigravity-cli", values: map[string]string{"GEMINI_API_KEY": "agents-key"},
			want: map[string]string{"GEMINI_API_KEY": "agents-key"}, gone: []string{"AGY_ADC_AUTH"}},
		"its own login file": {harness: "antigravity-cli", values: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/home/agent/own.json"},
			want: map[string]string{"AGY_ADC_AUTH": "true", "GOOGLE_APPLICATION_CREDENTIALS": "/home/agent/own.json"}},
		"another provider's key that is absent": {harness: "opencode", model: "openai/some-model", entrys: true, login: true,
			entry:  map[string]string{"OPENAI_API_KEY": "company-key", "ANTHROPIC_API_KEY": "company-other"},
			absent: []string{"ANTHROPIC_API_KEY"}, want: map[string]string{"OPENAI_API_KEY": "company-key"},
			gone: []string{"ANTHROPIC_API_KEY"}},
		"the model's provider's key that is absent": {harness: "opencode", model: "openai/some-model", unsigned: true,
			entry:  map[string]string{"OPENAI_API_KEY": "company-key", "ANTHROPIC_API_KEY": "company-other"},
			absent: []string{"OPENAI_API_KEY"}, gone: []string{"OPENAI_API_KEY"}},
		"an absent key where nothing names the provider": {harness: "hermes", login: true,
			entry:  map[string]string{"OPENAI_API_KEY": "company-key", "ANTHROPIC_API_KEY": "company-other"},
			absent: []string{"ANTHROPIC_API_KEY"}, want: map[string]string{"OPENAI_API_KEY": "company-key"}},
		"the provider a variable names": {harness: "hermes", entrys: true, login: true,
			entry:  map[string]string{"HERMES_INFERENCE_PROVIDER": "openai-api", "OPENAI_API_KEY": "company-key", "ANTHROPIC_API_KEY": "company-other"},
			absent: []string{"ANTHROPIC_API_KEY"}, want: map[string]string{"OPENAI_API_KEY": "company-key"}},
		"another name of one provider": {harness: "hermes",
			entry:  map[string]string{"ANTHROPIC_API_KEY": "company-key", "OPENAI_API_KEY": "company-other"},
			values: map[string]string{"ANTHROPIC_BASE_URL": agentURL, "CLAUDE_CODE_OAUTH_TOKEN": "agents-plan"},
			want:   map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "agents-plan", "OPENAI_API_KEY": "company-other"},
			gone:   []string{"ANTHROPIC_API_KEY"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := tc.model
			if model == "" {
				model = "some-model"
			}
			entry, err := harness.New(harness.Config{Key: "plan", Harness: tc.harness, Model: model, Env: tc.entry,
				Auth: tc.auth, StateDir: t.TempDir(), Timeout: time.Minute})
			if err != nil {
				t.Fatalf("harness.New: %v", err)
			}
			absent := map[string]bool{}
			for _, name := range tc.absent {
				absent[name] = false
			}
			for _, name := range tc.mayBeAbsent {
				absent[name] = true
			}
			run := newExecutorEnv(entry, runEnv{env: tc.values, absent: absent})
			if !holdsPairs(run.env, tc.want) {
				t.Errorf("the run has %v, want %v", run.env, tc.want)
			}
			for _, name := range tc.gone {
				if value, held := run.env[name]; held {
					t.Errorf("the run has %s=%q", name, value)
				}
			}
			if s := run.signIn; s.unsigned != tc.unsigned || s.entrys != tc.entrys || s.replacesLogin() == tc.login {
				t.Errorf("the run is unsigned %v, on the entry's sign-in %v, its login left out %v; want %v, %v, %v",
					s.unsigned, s.entrys, s.replacesLogin(), tc.unsigned, tc.entrys, !tc.login)
			}
			if s := run.signIn; s.unsigned && len(s.lacking) == 0 {
				t.Error("the run starts signed in to nothing, and no variable is named for it")
			}
		})
	}
}

// A RUN ON ITS AGENT'S OWN KEY IS NOT ITS ENTRY'S: its record names no sign-in of
// the entry's, so a refusal of that key marks the entry for nobody.
//
// Mutation: record a run that is signed in under its entry's sign-in, and this
// fails.
func TestARunOnItsAgentsOwnKeyIsNotItsEntrys(t *testing.T) {
	t.Parallel()
	c, seat, agent := signInCompany(t, "company-key",
		map[string]string{"ANTHROPIC_BASE_URL": agentURL, "ANTHROPIC_AUTH_TOKEN": "agents-key"})
	e := &Engine{issuers: []seatIssuer{}, environ: config.MapSource{}}
	e.epoch.current.Store(c)
	given := givenNow(t, e, c, seat, agent)
	if given.Env["ANTHROPIC_AUTH_TOKEN"] != "agents-key" || given.SignInID != sandbox.NoSignIn || !given.NoLogin {
		t.Errorf("the run is given %+v, want the agent's key and no sign-in of the entry's", given)
	}
	e.noteRunEnded(t.Context(), c, sandbox.PendingRun{TurnID: "t1", AgentHandle: seat.Handle(),
		Launch: sandbox.LaunchRecord{ProviderKey: "plan", SignInID: given.SignInID}},
		sandbox.RunEnding{Text: "Failed to authenticate. API Error: 401 {\"type\":\"error\"}",
			Error: "Failed to authenticate. API Error: 401", At: time.Now()})
	if err := planOf(t, c).Unready(t.Context()); err != nil || planOf(t, c).Plan().State(time.Now()).LastFailure != nil {
		t.Errorf("the entry is blamed for a key of its agent's: %v", err)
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
		slices.Contains(given.Secrets, "company-key") || given.SignInID != sandbox.NoSignIn || !given.NoLogin {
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

// A LOGIN LEFT OUT FOR ONE PROVIDER'S KEY IS SAID, since the run's model may be
// another's: the line names the agent's settings behind it. One nobody has signed
// in to is no line, and nor is one the box is handed.
//
// THE RUN IS THEN NOT ITS ENTRY'S where the login was all the entry had for the
// model's provider, so its refusal blames nobody's login.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: say
// nothing; say it of a login that is not there; name every
// address the agent sets; record the run as the entry's.
func TestALoginLeftOutForAnAgentsOwnKeyIsSaid(t *testing.T) {
	both := map[string]string{"OPENAI_BASE_URL": agentURL, "OPENAI_API_KEY": "agents-key", "MODE": "strict",
		"GEMINI_BASE_URL": agentURL}
	for name, tc := range map[string]struct {
		settings map[string]string
		login    bool
		said     bool
	}{
		"a provider's address and key":      {settings: both, login: true, said: true},
		"with no login kept":                {settings: both},
		"the address alone":                 {settings: map[string]string{"OPENAI_BASE_URL": agentURL}, login: true},
		"another provider's address, a key": {settings: map[string]string{"GEMINI_BASE_URL": agentURL, "OPENAI_API_KEY": "agents-key"}, login: true},
	} {
		t.Run(name, func(t *testing.T) {
			logs, dir := captureEngineLogs(t), t.TempDir()
			entry, err := harness.New(harness.Config{Key: "plan", Harness: "hermes", Model: "some-model",
				StateDir: dir, Timeout: time.Minute})
			if err != nil {
				t.Fatalf("harness.New: %v", err)
			}
			if tc.login {
				for _, source := range entry.SandboxCredentials() {
					if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(source, []byte("{}"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			// THE MODEL ON A PROVIDER THE AGENT SETS NOTHING OF.
			named, err := harness.New(harness.Config{Key: "plan", Harness: "hermes", Model: "some-model", StateDir: dir,
				Timeout: time.Minute, Env: map[string]string{"HERMES_INFERENCE_PROVIDER": "nous"}})
			if err != nil {
				t.Fatalf("harness.New: %v", err)
			}
			if entrys := newExecutorEnv(named, runEnv{env: tc.settings}).signIn.entrys; entrys == tc.said {
				t.Errorf("the run is recorded as its entry's: %v, its login left out: %v", entrys, tc.said)
			}
			newExecutorEnv(entry, runEnv{env: tc.settings}).signIn.logLeftOut(t.Context(), "builder")
			told := logs.records("sandbox_entry_login_left_out", "builder")
			if !tc.said {
				if len(told) != 0 {
					t.Errorf("the log says %v, want nothing", told)
				}
				return
			}
			if len(told) != 1 {
				t.Fatalf("the log says %v, want one line", told)
			}
			line := fmt.Sprint(told[0])
			if !strings.Contains(line, "OPENAI_API_KEY") || !strings.Contains(line, "OPENAI_BASE_URL") ||
				strings.Contains(line, "MODE") || strings.Contains(line, "GEMINI") || strings.Contains(line, "agents-key") || strings.Contains(line, agentURL) {
				t.Errorf("the line is %s, want the two settings named and no value", line)
			}
		})
	}
}

// AN ENTRY'S SIGN-IN LEFT OUT FOR WHAT MAY BE NONE IS SAID: a routing header
// beside the agent's address counts as its sign-in, so the line names the two. A
// key beside them, a header alone and an address alone are no line.
//
// Not parallel: it reads the process-wide logger. Mutations, each red: say
// nothing; say it beside a key; name a setting that is no part of it.
func TestAnEntrysSignInLeftOutForAHeaderIsSaid(t *testing.T) {
	const address, header, key = "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_API_KEY"
	for name, tc := range map[string]struct {
		settings map[string]string
		said     bool
	}{
		"an address and a header":        {settings: map[string]string{address: agentURL, header: "x-team: one", "MODE": "strict"}, said: true},
		"an address, a header and a key": {settings: map[string]string{address: agentURL, header: "x-team: one", key: "agents-key"}},
		"a header":                       {settings: map[string]string{header: "x-team: one"}},
		"an address":                     {settings: map[string]string{address: agentURL}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureEngineLogs(t)
			entry, err := harness.New(harness.Config{Key: "plan", Harness: "claude-code", Model: "some-model", StateDir: t.TempDir(),
				Timeout: time.Minute, Auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "company-key"}})
			if err != nil {
				t.Fatalf("harness.New: %v", err)
			}
			run := newExecutorEnv(entry, runEnv{env: tc.settings})
			run.signIn.logLeftOut(t.Context(), "builder")
			told := logs.records("sandbox_entry_sign_in_left_out", "builder")
			if (len(told) == 1) != tc.said || len(told) > 1 {
				t.Fatalf("the log says %v, want a line: %v", told, tc.said)
			}
			if line := fmt.Sprint(told); tc.said && (!strings.Contains(line, address) || !strings.Contains(line, header) ||
				strings.Contains(line, "MODE") || strings.Contains(line, "x-team") || strings.Contains(line, agentURL)) {
				t.Errorf("the line is %s, want the two settings named and no value", line)
			}
		})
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

// A LAUNCH SAYS WHICH VARIABLES ITS ENTRY BRINGS, and hands the rule of every file
// its harness keeps a login in: by the two the box holds the entry's key to the
// address it is for. A variable the agent sets is the agent's, one the entry sets
// too among it. The harness's settings files go along, and how its provider is named.
//
// Mutations, each red: hand no names; hand the paths without their rules; leave the
// settings files or the naming out.
func TestALaunchSaysWhichVariablesItsEntryBrings(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t, chainMember{key: "plan", agent: "hermes", model: "gpt-golden",
		env: map[string]string{"OPENAI_API_KEY": "company-key", "TOOL_MODE": "entrys"}})
	seat.Sandbox = &org.RoleSandbox{Env: map[string]string{"TOOL_MODE": "agents", "AGENTS_OWN": "1"}}
	agent := launchable(t, c, seat)
	e := &Engine{issuers: []seatIssuer{}, environ: config.MapSource{}}
	e.epoch.current.Store(c)
	given := givenNow(t, e, c, seat, agent)
	if !slices.Contains(given.EntryVars, "OPENAI_API_KEY") || slices.Contains(given.EntryVars, "TOOL_MODE") ||
		slices.Contains(given.EntryVars, "AGENTS_OWN") {
		t.Errorf("the entry is said to bring %v, want its key and nothing the agent sets", given.EntryVars)
	}
	run := newExecutorRun(agent)
	if len(run.addressFiles) == 0 || run.addressFiles[0].Path != ".hermes/config.yaml" || run.naming.Variable != "HERMES_INFERENCE_PROVIDER" {
		t.Errorf("the run goes with the settings files %+v and the naming %+v, want Hermes's", run.addressFiles, run.naming)
	}
	rule, held := run.loginPaths[".hermes/.env"]
	if !held || !slices.Contains(rule.Addresses["OPENAI_API_KEY"], "OPENAI_BASE_URL") {
		t.Errorf("the rule of the harness's .env is %+v (%v), want the address of the entry's key", rule, held)
	}
}
