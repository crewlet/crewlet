package executor

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A CARRIED SESSION CONTINUES ONLY UNDER THE ENTRY IT RAN UNDER, on every
// runner this build registers, unless its harness was measured to send a
// resumed session's calls on its launch's route (launchRouted; ADR-0073's
// amendment of that name). Under another entry, or none recorded, every runner
// outside measured refuses it and every one in it continues it; under its own
// entry every runner continues it. measured is the record of what was
// measured, and a registered runner with no release here fails until one is.
//
// Mutation: drop the entry from RestoresUnder, declare the trait on an
// unmeasured harness, drop it from a measured one, or treat an unrecorded
// entry as a match, and a row goes red.
func TestACarriedSessionContinuesOnlyUnderTheEntryItRanUnder(t *testing.T) {
	t.Parallel()
	// release is one each runner continues a session of, measured where the
	// runner is launch-routed.
	release := map[string]string{
		ClaudeCodeName: "2.1.310", CodexName: "0.171.0", QwenCodeName: "0.28.4",
		OpenCodeName: "2.3.2", CopilotName: "1.0.129", MuseName: "1.4.25", KimiName: "2.7.2", PiName: "1.6.0",
		GrokName: "2.0.15", HermesName: "0.23.3", AntigravityCLIName: "1.5.30",
	}
	measured := map[string]bool{
		ClaudeCodeName: true, CodexName: true, QwenCodeName: true, OpenCodeName: true,
		PiName: true,
	}
	const ran, other = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	for _, h := range Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			carries, ok := h.(carrier)
			if !ok {
				return // it continues no carried session under any entry
			}
			version, ok := release[h.Name()]
			if !ok {
				t.Fatalf("no release of %s here: add the one it continues, and measure its resume's route",
					h.Name())
			}
			if got := ResumesOnLaunchRoute(h.Name()); got != measured[h.Name()] {
				t.Fatalf("ResumesOnLaunchRoute(%s) = %v, and the measurements say %v", h.Name(), got,
					measured[h.Name()])
			}
			runner := New(h)
			archive := sandbox.SessionArchive{Harness: h.Name(), SessionID: "s-1", Entry: ran,
				Format: carries.ArchiveFormat(), Version: version}
			if same := runner.RestoresUnder(archive, ran); !same.Continues {
				t.Fatalf("a session continued under the entry it ran under is refused: %s", same.Why)
			}
			movedTo := runner.RestoresUnder(archive, other)
			moved, why := movedTo.Continues, movedTo.Why
			unrecorded := archive
			unrecorded.Entry = ""
			blankTo := runner.RestoresUnder(unrecorded, "")
			blank, blankWhy := blankTo.Continues, blankTo.Why
			if !moved && movedTo.Loss != executorkeep.LossEntryChanged {
				t.Errorf("a session refused under another entry is %s, want %s", movedTo.Loss,
					executorkeep.LossEntryChanged)
			}
			switch {
			case measured[h.Name()] && (!moved || !blank):
				t.Errorf("a launch-routed harness refused a session under another entry: %q %q", why, blankWhy)
			case !measured[h.Name()] && (moved || !strings.Contains(why, "continues only under the entry it ran under")):
				t.Errorf("an unmeasured harness continued a session under another entry (%v, %q)", moved, why)
			case !measured[h.Name()] && blank:
				t.Error("an unmeasured harness took an unrecorded entry for the launch's own")
			}
		})
	}
}

// EVERY ENDPOINT A RUNNER DECLARES IS ITS ENTRY'S ROUTE. An entry's identity
// is built from its profile's route (harnessprofile.Profile.RouteEnv), so an
// endpoint missing there lets an entry whose endpoint moved keep it: every one a
// runner declares ([router]) is in it, every role is valid, and every pin that
// hands the run a value of the entry's env hands its own declared variable's.
//
// AND EVERY SIGNING NAME ONE DECLARES IS A SIGN-IN OF ITS PROFILE'S, or a launch
// could not tell whose it is.
//
// Mutation: drop a signing name from sign_in_routes, a runner's declaration, an
// endpoint from identity_env or a pinned one from its runner's: red.
func TestEveryEndpointARunnerDeclaresIsItsEntrysRoute(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			profile, ok := harnessprofile.Builtin(h.Name())
			if !ok {
				t.Fatalf("no built-in %s profile", h.Name())
			}
			r, ok := h.(router)
			if !ok {
				t.Fatalf("%s declares no routing: declare each variable that moves, signs or shapes "+
					"its requests, or none with the measurement that found none", h.Name())
			}
			declared := r.routing()
			// A PIN READS THE ENTRY'S ENV where it hands the run a value the
			// entry set. Asked with every name it pins unset set, and then
			// with every declared variable set, each to a value of its own,
			// every pin holding one must hold its own variable's, declared.
			paths, entry := Paths{Home: "/home/agent"}, map[string]string{}
			sentinel := func(name string) string {
				return "https://entry-" + strings.ToLower(name) + ".example.com"
			}
			for _, pin := range h.Pins(t.Context(), sandbox.RunRequest{Env: map[string]string{}}, paths) {
				entry[pin.Name] = sentinel(pin.Name)
			}
			for _, v := range declared {
				entry[v.Name] = sentinel(v.Name)
			}
			for _, pin := range h.Pins(t.Context(), sandbox.RunRequest{Env: entry}, paths) {
				for name, value := range entry {
					switch {
					case pin.Value != value:
					case name != pin.Name:
						t.Errorf("%s pins %s from the entry's %s: a pin hands the run its own "+
							"variable's value", h.Name(), pin.Name, name)
					case !slices.Contains(routeNames(declared), pin.Name):
						t.Errorf("%s pins %s from the entry's env, and its runner declares no role "+
							"for it: add it to its routing", h.Name(), pin.Name)
					}
				}
			}
			route := profile.RouteEnv(entry)
			for _, v := range declared {
				switch {
				case !v.Role.Valid():
					t.Errorf("%s declares %s with the role %q, which is none", h.Name(), v.Name, v.Role)
				case v.Role == roleEndpoint && !slices.Contains(route, v.Name) &&
					(!harnessprofile.IsCredentialName(v.Name) || !profile.IsAddress(v.Name)):
					// ONE NAMED LIKE A CREDENTIAL (pi's KIMI_OAUTH_HOST) is in its
					// sign_in_routes alone: identity_env takes none.
					t.Errorf("%s declares %s an endpoint, and its profile's route (identity_env, the "+
						"sign_in_env switches) leaves it out: add it to identity_env", h.Name(), v.Name)
				case v.Role == roleSigns && !profile.IsSignIn(v.Name) && !profile.IsAddress(v.Name):
					t.Errorf("%s declares %s to sign its requests, and its profile's sign_in_routes leave "+
						"it out, so a launch can't tell whose sign-in it is: add it to its route", h.Name(), v.Name)
				}
			}
			// AND EACH ADDRESS IS OF A ROUTE that says what signs in there.
			for _, name := range profile.IdentityEnv {
				routed := name == profile.ProviderNamedBy ||
					slices.ContainsFunc(profile.SignInRoutes, func(r harnessprofile.SignInRoute) bool {
						return slices.Contains(slices.Concat(r.Address, r.Endpoint, r.Place), name)
					})
				if !routed {
					t.Errorf("%s's identity_env holds %s, and no route of its sign_in_routes does", h.Name(), name)
				}
			}
			for _, r := range profile.SignInRoutes {
				for _, name := range slices.Concat(r.Address, r.Endpoint, r.Place) {
					if !slices.Contains(profile.IdentityEnv, name) && !harnessprofile.IsCredentialName(name) {
						t.Errorf("%s's route %s has the address %s, and identity_env leaves it out", h.Name(), r.ID, name)
					}
				}
			}
		})
	}
}

// A HERMES RUN'S ROUTE IS WHAT ITS RELEASE READS: the variables 0.23.3 names a
// model call's route by (PROVIDER_REGISTRY's base_url_env_var, as its own
// interpreter read them, and those its code and the SDKs it calls read apart),
// kept here as read and the runner's declaration held to them, so a name
// dropped from both the declaration and identity_env is caught.
//
// Mutation: drop a name from hermesRouting, and the test goes red.
func TestAHermesRunsRouteIsWhatItsReleaseReads(t *testing.T) {
	t.Parallel()
	read := []string{
		"ACTUAL_BASE_URL", "AI_GATEWAY_BASE_URL", "ALIBABA_CODING_PLAN_BASE_URL",
		"ALIBABA_CODING_PLAN_CN_BASE_URL", "ALIBABA_TOKEN_PLAN_BASE_URL", "ALIBABA_TOKEN_PLAN_CN_BASE_URL",
		"ANTHROPIC_BASE_URL", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL",
		"ANTHROPIC_FOUNDRY_BASE_URL", "ANTHROPIC_GOOGLE_CLOUD_BASE_URL", "ANTHROPIC_VERTEX_BASE_URL",
		"ARCEE_BASE_URL", "AWS_BEDROCK_BASE_URL", "AWS_CONFIG_FILE", "AWS_DEFAULT_PROFILE",
		"AWS_DEFAULT_REGION", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_BEDROCK",
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "AWS_PROFILE", "AWS_REGION", "AZURE_FOUNDRY_BASE_URL",
		"AZURE_OPENAI_ENDPOINT", "CUSTOM_BASE_URL", "GCLOUD_PROJECT", "GOOGLE_CLOUD_PROJECT",
		"HERMES_CODEX_BASE_URL", "HERMES_INFERENCE_PROVIDER", "VERTEX_PROJECT_ID", "VERTEX_REGION",
		"BEDROCK_BASE_URL", "COMMANDCODE_ANTHROPIC_BASE_URL", "COMMANDCODE_BASE_URL", "DASHSCOPE_BASE_URL",
		"DASHSCOPE_CN_BASE_URL", "DEEPINFRA_BASE_URL", "DEEPSEEK_BASE_URL", "GEMINI_BASE_URL", "GLM_BASE_URL",
		"GMI_BASE_URL", "HERMES_PORTAL_BASE_URL", "HERMES_QWEN_BASE_URL", "HERMES_XAI_BASE_URL", "HF_BASE_URL",
		"KILOCODE_BASE_URL", "KIMI_BASE_URL", "LM_BASE_URL", "META_BASE_URL", "MINIMAX_BASE_URL",
		"MINIMAX_CN_BASE_URL", "NEBIUS_BASE_URL", "NOUS_INFERENCE_BASE_URL", "NOUS_PORTAL_BASE_URL",
		"NOVITA_BASE_URL", "NVIDIA_BASE_URL", "OLLAMA_BASE_URL", "OLLAMA_HOST", "OPENAI_BASE_URL",
		"OPENCODE_GO_BASE_URL", "OPENCODE_ZEN_BASE_URL", "OPENROUTER_BASE_URL", "RAMP_ROUTER_BASE_URL",
		"STEPFUN_BASE_URL", "TOKENHUB_BASE_URL", "TOKENPLAN_BASE_URL", "UPSTAGE_BASE_URL", "XAI_BASE_URL",
		"XIAOMI_BASE_URL",
		"CONNECTOR_GATEWAY_URL", "TOOL_GATEWAY_URL", "BROWSER_USE_GATEWAY_URL", "FAL_QUEUE_GATEWAY_URL",
		"FIRECRAWL_GATEWAY_URL", "KREA_GATEWAY_URL", "MODAL_GATEWAY_URL",
		"OPENAI_AUDIO_GATEWAY_URL", "PERPLEXITY_GATEWAY_URL", "TOOL_GATEWAY_DOMAIN",
	}
	if got := slices.Sorted(slices.Values(routeNames(Hermes{}.routing()))); !slices.Equal(got,
		slices.Sorted(slices.Values(read))) {
		t.Errorf("the Hermes runner declares %v, and 0.23.3 reads %v", got, read)
	}
}

// A HERMES KEY GOES TO THE ADDRESS ITS RELEASE SENDS IT TO: 0.23.3's
// PROVIDER_REGISTRY rows, each address with the keys tried there, kept as read,
// for those the two names' beginnings don't pair.
//
// Mutation: drop ZAI_API_KEY from the zai route, and the test goes red.
func TestAHermesKeyGoesWhereItsReleaseSendsIt(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	for address, keys := range map[string][]string{
		"GLM_BASE_URL":                     {"GLM_API_KEY", "ZAI_API_KEY", "Z_AI_API_KEY"},
		"ARCEE_BASE_URL":                   {"ARCEEAI_API_KEY"},
		"ANTHROPIC_BASE_URL":               {"ANTHROPIC_API_KEY", "ANTHROPIC_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"},
		"GEMINI_BASE_URL":                  {"GOOGLE_API_KEY", "GEMINI_API_KEY"},
		"ALIBABA_CODING_PLAN_BASE_URL":     {"ALIBABA_CODING_PLAN_API_KEY", "DASHSCOPE_API_KEY"},
		"ALIBABA_TOKEN_PLAN_CN_BASE_URL":   {"ALIBABA_TOKEN_PLAN_CN_API_KEY", "ALIBABA_TOKEN_PLAN_API_KEY"},
		"META_BASE_URL":                    {"MODEL_API_KEY", "META_API_KEY", "META_MODEL_API_KEY"},
		"HF_BASE_URL":                      {"HF_TOKEN"},
		"RAMP_ROUTER_BASE_URL":             {"RAMP_ROUTER_API_KEY", "ROUTER_API_KEY"},
		"AWS_ENDPOINT_URL":                 {"AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID"},
		"AWS_ENDPOINT_URL_BEDROCK":         {"AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID"},
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME": {"AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID"},
	} {
		uses := profile.SignIns(map[string]string{address: "https://agent.example.com/v1"}, nil, "")
		for _, key := range keys {
			if at := uses.AddressesOf(key); !slices.Equal(at, []string{address}) {
				t.Errorf("%s is sent to %v, want %s", key, at, address)
			}
		}
		if at := uses.AddressesOf("XAI_API_KEY"); len(at) != 0 {
			t.Errorf("XAI_API_KEY is sent to %v", at)
		}
	}
}

// A CLAUDE CODE RUN'S ROUTE IS WHAT ITS RELEASE NAMES: the variables 2.1.356's
// binary names for where a call goes or how it is signed (the gateway and
// cloud addresses, regions, projects and workspaces, the per-model Vertex
// regions, the platform switches, the tokens and keys, a workload's identity and
// the switches that skip a cloud's own signing), with 2.1.330's one region name,
// kept here as read and the runner's declaration held to them, so a name
// dropped from both the declaration and the profile is caught.
//
// Mutation: drop a name from the declaration, and the test goes red.
func TestAClaudeCodeRunsRouteIsWhatItsReleaseNames(t *testing.T) {
	t.Parallel()
	read := []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_AWS_BASE_URL", "ANTHROPIC_BASE_URL",
		"ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", "ANTHROPIC_BEDROCK_REGION",
		"ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_FOUNDRY_BASE_URL", "ANTHROPIC_FOUNDRY_RESOURCE",
		"ANTHROPIC_GOOGLE_CLOUD_BASE_URL", "ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION", "ANTHROPIC_VERTEX_BASE_URL",
		"ANTHROPIC_VERTEX_PROJECT_ID", "AWS_PROFILE", "AWS_REGION", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_SKIP_ANTHROPIC_AWS_AUTH", "CLAUDE_CODE_SKIP_ANTHROPIC_GOOGLE_CLOUD_AUTH",
		"CLAUDE_CODE_SKIP_BEDROCK_AUTH", "CLAUDE_CODE_SKIP_FOUNDRY_AUTH", "CLAUDE_CODE_SKIP_MANTLE_AUTH",
		"CLAUDE_CODE_SKIP_VERTEX_AUTH", "CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_GATEWAY", "CLAUDE_CODE_USE_MANTLE",
		"CLAUDE_CODE_USE_VERTEX", "CLOUD_ML_REGION", "VERTEX_REGION_CLAUDE_*",
		"ANTHROPIC_FOUNDRY_API_KEY", "ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_AWS_API_KEY",
		"ANTHROPIC_AWS_WORKSPACE_ID", "ANTHROPIC_GOOGLE_CLOUD_PROJECT", "ANTHROPIC_GOOGLE_CLOUD_LOCATION",
		"ANTHROPIC_GOOGLE_CLOUD_WORKSPACE_ID", "ANTHROPIC_PROFILE", "ANTHROPIC_FEDERATION_RULE_ID",
		"ANTHROPIC_IDENTITY_TOKEN", "ANTHROPIC_IDENTITY_TOKEN_FILE", "AWS_BEARER_TOKEN_BEDROCK",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_DEFAULT_REGION",
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_BEDROCK",
		"AWS_ENDPOINT_URL_STS",
	}
	if got := slices.Sorted(slices.Values(routeNames(ClaudeCode{}.routing()))); !slices.Equal(got,
		slices.Sorted(slices.Values(read))) {
		t.Errorf("the Claude Code runner declares %v, and 2.1.356 names %v", got, read)
	}
}

// NO HARNESS WHOSE SETTINGS ARE HELD TO THE ENTRY'S ADDRESS IS ASKED WHERE IT COMPACTS: that
// starts it with the launch's environment before its settings are judged, which is right
// before its job. One that is to be asked has them judged before that too.
//
// Mutation: have Hermes answer it.
func TestAHarnessWhoseSettingsAreHeldIsNotAskedWhereItCompacts(t *testing.T) {
	t.Parallel()
	held := 0
	for _, h := range Registered() {
		profile, ok := harnessprofile.Builtin(h.Name())
		if !ok || len(profile.AddressRules()) == 0 {
			continue
		}
		held++
		if _, asked := h.(boxPointHarness); asked {
			t.Errorf("%s is asked where it compacts, and a launch judges its settings only after that", h.Name())
		}
	}
	if held == 0 {
		t.Error("no harness's settings are held, so this says nothing")
	}
}
