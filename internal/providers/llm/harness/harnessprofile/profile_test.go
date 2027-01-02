package harnessprofile

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// Every shipped profile must be usable as-is. A profile that needs an
// override to work at all is one an operator discovers is broken by running
// it, which defeats the point of shipping it.
func TestEveryShippedProfileLoadsWithNoOverrides(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		if name == "custom" {
			// `custom` ships nothing on purpose, and its emptiness is
			// asserted by TestCustomShipsNothingAndSaysWhatIsMissing.
			continue
		}
		if _, err := Load(name, nil); err != nil {
			t.Errorf("Load(%q): %v", name, err)
		}
	}
}

// The `custom` profile must fail with a message naming what to set, not with
// a nil-pointer or a silent success that produces an empty command line.
func TestCustomShipsNothingAndSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	_, err := Load("custom", nil)
	if err == nil {
		t.Fatal("Load(custom) succeeded with no overrides")
	}
	for _, want := range []string{"binary", "overrides"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// A fully declared custom profile must work with no built-in help at all —
// this is the escape hatch for an operator's own wrapper or a self-hosted
// gateway harness.
func TestCustomWorksWhenFullyDeclared(t *testing.T) {
	t.Parallel()
	p, err := Load("custom", map[string]any{
		"binary":        "my-gateway-llm",
		"complete_args": []any{"--json"},
		"output":        "json",
		"text_paths":    []any{[]any{"answer"}},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.Binary != "my-gateway-llm" {
		t.Errorf("Binary = %q", p.Binary)
	}
}

// The rule the docs promise: maps merge key-wise, lists replace wholesale.
// An element-wise list merge would produce an argv neither side wrote, and
// the failure would look like a vendor bug rather than a config one.
func TestOverridesReplaceListsWholesale(t *testing.T) {
	t.Parallel()
	base, _ := Builtin("claude-code")
	if len(base.CompleteArgs) < 3 {
		t.Fatalf("the built-in profile has too few args to make this test meaningful: %v", base.CompleteArgs)
	}
	p, err := Load("claude-code", map[string]any{
		"complete_args": []any{"-p", "--json"},
		"env":           map[string]any{"EXTRA": "1"},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := strings.Join(p.CompleteArgs, " "); got != "-p --json" {
		t.Errorf("complete_args = %q, want the override verbatim", got)
	}
	if p.Env["EXTRA"] != "1" {
		t.Errorf("env override lost: %v", p.Env)
	}
	// Untouched fields survive.
	if p.Binary != base.Binary {
		t.Errorf("binary = %q, want the built-in %q", p.Binary, base.Binary)
	}
}

// A typo in an override must fail validation, not be ignored until the first
// turn. This is the whole reason the merge round-trips through YAML with
// KnownFields rather than reflecting field by field.
func TestAnOverrideTypoIsRefused(t *testing.T) {
	t.Parallel()
	_, err := Load("claude-code", map[string]any{"complete_arg": []any{"-p"}})
	if err == nil {
		t.Fatal("a misspelled override field was accepted")
	}
	if !strings.Contains(err.Error(), "complete_arg") {
		t.Errorf("error %q does not name the offending field", err)
	}
}

// passthrough_env is forwarded BEFORE auth.mode is consulted, so a credential
// named there reaches every seat whatever the mode says — the exact
// metered-bill-on-a-flat-rate-plan failure auth.mode exists to prevent. An
// ADMISSION rule: the profile still loads, because it still runs.
func TestAProfileMayNotPassThroughACredential(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ANTHROPIC_API_KEY", "GITHUB_TOKEN", "MY_SECRET", "DB_PASSWORD"} {
		p, err := Load("claude-code", map[string]any{"passthrough_env": []any{name}})
		if err != nil {
			t.Errorf("passthrough_env %q failed the runnable rules, which it does not break: %v", name, err)
			continue
		}
		err = p.ValidateCredentials("claude-code")
		if err == nil {
			t.Errorf("passthrough_env accepted %q", name)
			continue
		}
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error for %q does not name it: %v", name, err)
		}
	}
	// And a genuine non-secret is still allowed, or the check is useless.
	p, err := Load("claude-code", map[string]any{"passthrough_env": []any{"GOOGLE_CLOUD_PROJECT"}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := p.ValidateCredentials("claude-code"); err != nil {
		t.Errorf("a non-credential passthrough was refused: %v", err)
	}
}

// THE NAME OF A GIT SETTING IS NO CREDENTIAL, AND A LOGIN IN IT IS, wherever a
// profile sets variables, which are stored and shown unredacted: in an address,
// as a user name alone, and where the address does not parse. passthrough_env
// holds no value to judge.
//
// Mutations, each red: judge one of the places by the name; read the value as an
// address or as text alone.
func TestALoginInTheNameOfAGitSettingIsRefused(t *testing.T) {
	t.Parallel()
	const name = "GIT_CONFIG_KEY_0"
	places := map[string]func(p *Profile, value string){
		"env":              func(p *Profile, v string) { p.Env = map[string]string{name: v} },
		"isolation_env":    func(p *Profile, v string) { p.IsolationEnv = map[string]string{name: v} },
		"subscription_env": func(p *Profile, v string) { p.SubscriptionEnv = map[string]string{name: v} },
		"mcp.env":          func(p *Profile, v string) { p.MCP = &MCP{Env: map[string]string{name: v}} },
	}
	for value, login := range map[string]bool{
		"core.abbrev": false,
		"http.https://git.example.com/.sslVerify":                      false,
		"url.https://user:made-up-password@git.example.com/.insteadOf": true,
		"url.https://made-up-user-name@git.example.com/.insteadOf":     true,
		"url.https://user:made-up%password@git.example.com/.insteadOf": true,
	} {
		for place, set := range places {
			p, ok := Builtin("claude-code")
			if !ok {
				t.Fatal("no built-in claude-code profile")
			}
			set(&p, value)
			err := p.ValidateCredentials("claude-code")
			said := err != nil && strings.Contains(err.Error(), place+" ") && strings.Contains(err.Error(), "a login in it")
			if (err != nil) != login || said != login {
				t.Errorf("%s with %q: err = %v, want it refused for its login: %v", place, value, err, login)
			}
		}
		var bad []string
		(&Profile{}).validateFence("model_read.fence", map[string]string{name: value},
			func(format string, args ...any) { bad = append(bad, format) })
		if (len(bad) > 0) != login {
			t.Errorf("a fence with %q: refused %v, want %v", value, len(bad) > 0, login)
		}
		_, err := Load("claude-code", map[string]any{"effort": map[string]any{
			"env": map[string]any{"VENDOR_EFFORT": "{effort}", name: value}, "levels": []any{"high"}}})
		if said := err != nil && strings.Contains(err.Error(), "effort.env sets "+name); said != login {
			t.Errorf("effort.env with %q: err = %v, want it refused for its login: %v", value, err, login)
		}
	}
	p, err := Load("claude-code", map[string]any{"passthrough_env": []any{name}})
	if err == nil {
		err = p.ValidateCredentials("claude-code")
	}
	if err != nil {
		t.Errorf("passthrough_env naming %s is refused: %v", name, err)
	}
}

// THE PREDICATE READS WHOLE NAME COMPONENTS. It decides whether an entry is
// signed in, which keys travel into a coding box and which profile entries are
// refused, so a loose match is wrong three ways: as substrings it read
// HERMES_MAX_TOKENS as a key — the doctor then called an entry with no key
// healthy — and refused Claude Code's own CLAUDE_CODE_MAX_OUTPUT_TOKENS. The
// variable git reads a setting's name from is none, and only that one.
func TestACredentialNameIsJudgedByItsWholeComponents(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"OPENROUTER_API_KEY":             true,
		"GH_TOKEN":                       true,
		"AWS_SECRET_ACCESS_KEY":          true,
		"GOOGLE_APPLICATION_CREDENTIALS": true,
		"ANTHROPIC_AUTH_TOKEN":           true,
		"CLAUDE_CODE_OAUTH_TOKEN":        true,
		"DB_PASSWORD":                    true,
		"MINIO_ACCESSKEY":                true,
		"openai_api_key":                 true,
		"GITHUB_PAT":                     true,
		"GEMINI_API_KEYS":                true,
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS":  false,
		"HERMES_MAX_TOKENS":              false,
		"OPENAI_BASE_URL":                false,
		"HTTPS_PROXY":                    false,
		"MONKEY_PATH":                    false,
		"AUTHOR_NAME":                    false,
		"GIT_CONFIG_KEY_0":               false,
		"GIT_CONFIG_KEY_12":              false,
		"GIT_CONFIG_KEY_":                true,
		"GIT_CONFIG_KEY_FILE":            true,
		"MY_GIT_CONFIG_KEY_0":            true,
	} {
		if got := IsCredentialName(name); got != want {
			t.Errorf("IsCredentialName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Overriding one entry's profile must not rewrite the table every later
// entry reads — a shared map value would make the second provider inherit
// the first one's overrides.
func TestOverridesDoNotLeakIntoTheBuiltinTable(t *testing.T) {
	t.Parallel()
	if _, err := Load("codex", map[string]any{"binary": "/opt/custom/codex"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	fresh, err := Load("codex", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if fresh.Binary == "/opt/custom/codex" {
		t.Error("one entry's override leaked into the built-in table")
	}
}

// A sentinel is matched as a plain substring against whatever the harness printed,
// which on a healthy call is the MODEL'S OWN ANSWER — so one that can occur in
// ordinary text does not recognise a spent plan, it misclassifies replies as
// one. Both kinds a marker produces bench the credential, so the cost is a
// working subscription taken out of service.
func TestASentinelWithNoLettersIsRefused(t *testing.T) {
	t.Parallel()
	base := Profile{
		Binary:       "x",
		CompleteArgs: []string{"-p"},
		Output:       OutputText,
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*Profile)
		wantErr string
	}{
		{"a bare HTTP status as a limit marker",
			func(p *Profile) { p.LimitMarkers = []LimitMarker{{Sentinel: "429"}} },
			"limit_markers[0].sentinel"},
		{"punctuation only",
			func(p *Profile) { p.LimitMarkers = []LimitMarker{{Sentinel: "!!!"}} },
			"limit_markers[0].sentinel"},
		// Auth markers were not checked AT ALL — not even for emptiness —
		// and KindAuth exhausts the credential exactly as a spent plan does.
		{"an auth marker with no letters",
			func(p *Profile) { p.AuthMarkers = []AuthMarker{{Sentinel: "401"}} },
			"auth_markers[0].sentinel"},
		{"an empty auth marker",
			func(p *Profile) { p.AuthMarkers = []AuthMarker{{Sentinel: ""}} },
			"auth_markers[0].sentinel is empty"},
		{"an auth marker meaning nothing the API words",
			func(p *Profile) { p.AuthMarkers = []AuthMarker{{Sentinel: "Not logged in", Meaning: "expired"}} },
			"auth_markers[0].meaning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := base
			tc.mutate(&p)
			err := p.Validate("test")
			if err == nil {
				t.Fatal("a sentinel that matches ordinary text was accepted")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("message does not name the field: %v", err)
			}
		})
	}

	// The rule is "it has to contain a letter" and nothing more: a short
	// vendor string is legitimate, and a length floor would be a constant
	// nobody can defend.
	for _, ok := range []string{"quota", "429 Too Many Requests", "Quota exceeded"} {
		p := base
		p.LimitMarkers = []LimitMarker{{Sentinel: ok}}
		if err := p.Validate("test"); err != nil {
			t.Errorf("sentinel %q was refused: %v", ok, err)
		}
	}
}

// No shipped profile may carry one, which is the half a rule alone does not
// give you: `429` sat in the opencode profile until this test existed.
func TestNoShippedSentinelCanMatchOrdinaryText(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		if name == "custom" {
			// Ships nothing on purpose, so it does not load — see
			// TestCustomShipsNothingAndSaysWhatIsMissing.
			continue
		}
		p, err := Load(name, nil)
		if err != nil {
			t.Errorf("Load(%q): %v", name, err)
			continue
		}
		for _, m := range p.LimitMarkers {
			if problem := sentinelProblem(m.Sentinel); problem != "" {
				t.Errorf("%s limit marker %s", name, problem)
			}
		}
		for _, m := range p.AuthMarkers {
			if problem := sentinelProblem(m.Sentinel); problem != "" {
				t.Errorf("%s auth marker %s", name, problem)
			}
		}
	}
}

// A profile's env is forwarded whatever auth.mode says, and overrides is
// stored and shown unredacted — so a key written there is both a silent bill
// and a credential in plain text. The field's own comment always said "never
// a credential"; nothing held it to that. An ADMISSION rule, like the
// passthrough one: the profile loads and runs.
func TestAProfileMayNotCarryACredentialInItsEnv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		agent, name string
		extra       map[string]any
		want        string
	}{
		{"hermes", "OPENROUTER_API_KEY", nil, "env"},
		{"claude-code", "ANTHROPIC_AUTH_TOKEN", nil, "env"},
		// Named by the profile as its key variable: refused as auth's
		// to set, even though the name does not look like a credential.
		{"grok", "XAI_LOGIN", map[string]any{"api_key_env": "XAI_LOGIN"}, "api_key_env"},
	} {
		overrides := map[string]any{"env": map[string]any{tc.name: "sk-literal"}}
		for k, v := range tc.extra {
			overrides[k] = v
		}
		p, err := Load(tc.agent, overrides)
		if err != nil {
			t.Errorf("%s: env %s failed the runnable rules, which it does not break: %v", tc.agent, tc.name, err)
			continue
		}
		err = p.ValidateCredentials(tc.agent)
		if err == nil {
			t.Errorf("%s: env %s was accepted", tc.agent, tc.name)
			continue
		}
		for _, want := range []string{tc.name, tc.want} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error does not mention %q: %v", tc.agent, want, err)
			}
		}
	}
	// And genuine settings pass, or the rule refuses what env is for — the
	// second one a real Claude Code variable a substring match refused.
	for agent, env := range map[string]string{
		"muse-code":   "MUSE_NO_AUTO_UPDATE",
		"claude-code": "CLAUDE_CODE_MAX_OUTPUT_TOKENS",
	} {
		p, err := Load(agent, map[string]any{"env": map[string]any{env: "1"}})
		if err != nil {
			t.Fatalf("Load %s: %v", agent, err)
		}
		if err := p.ValidateCredentials(agent); err != nil {
			t.Errorf("%s: a non-credential env %s was refused: %v", agent, env, err)
		}
	}
}

// The rule judges the DEFAULTED output mode, and so must its sentence: a
// profile naming no output is a json profile, and the message used to print
// the empty field — "a  profile must say where the answer is".
func TestTheTextPathsRuleNamesTheDefaultedOutput(t *testing.T) {
	t.Parallel()
	_, err := Load("custom", map[string]any{"binary": "x", "complete_args": []any{"-p"}})
	if err == nil {
		t.Fatal("a json profile with no text_paths loaded")
	}
	if !strings.Contains(err.Error(), "a json profile must say where the answer is") {
		t.Errorf("message does not name the defaulted mode: %v", err)
	}
}

// ONLY A USAGE PATH MAY STEP INTO EVERY MEMBER: a count under every member adds
// up, while the answer, a failure flag, an event's kind and its failure class
// are each one value, and the members of an object have no order — the same
// stdout would answer differently from one call to the next.
func TestOnlyAUsagePathMayStepIntoEveryMember(t *testing.T) {
	t.Parallel()
	base := map[string]any{"binary": "x", "complete_args": []any{"-p"}, "text_paths": []any{[]any{"answer"}}}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if _, err := Load("custom", with(map[string]any{
		"usage": map[string]any{"input": []any{[]any{"stats", "models", PathEvery, "tokens", "input"}}},
	})); err != nil {
		t.Errorf("a usage path stepping into every member was refused: %v", err)
	}
	for field, extra := range map[string]map[string]any{
		"text_paths":      {"text_paths": []any{[]any{"candidates", PathEvery, "text"}}},
		"error_paths":     {"error_paths": []any{[]any{"errors", PathEvery}}},
		"event_type_path": {"output": "jsonl", "event_type_path": []any{PathEvery, "type"}, "text_events": []any{"x"}},
		"marker_path": {
			"output": "jsonl", "event_type_path": []any{"type"}, "text_events": []any{"x"},
			"marker_scope": "events", "marker_events": []any{"error"}, "marker_path": []any{"error", PathEvery},
		},
	} {
		_, err := Load("custom", with(extra))
		if err == nil || !strings.Contains(err.Error(), field+" ") || !strings.Contains(err.Error(), "only a usage path may") {
			t.Errorf("%s stepping into every member: err = %v, want a refusal naming %s", field, err, field)
		}
	}
}

// A typo in overrides is refused with a pointer to the field list in the
// docs, so the list has to exist and be THE list: every field the decoder
// accepts, and nothing it refuses. It did not exist when the pointer was
// first written.
func TestTheDocsListEveryProfileField(t *testing.T) {
	t.Parallel()
	page := filepath.Join(sourcetree.Root(t), "docs", "concepts", "llm-backends.md")
	raw, err := os.ReadFile(page) //nolint:gosec // a fixed path under the module root
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(raw), "\n### Profile fields\n")
	if !found {
		t.Fatal(`the page has no "### Profile fields" section, which Load's error points at`)
	}
	section, _, _ = strings.Cut(section, "\n#")
	documented := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|").FindAllStringSubmatch(section, -1) {
		documented[m[1]] = true
	}

	accepted := map[string]bool{}
	profile := reflect.TypeFor[Profile]()
	for i := range profile.NumField() {
		name, _, _ := strings.Cut(profile.Field(i).Tag.Get("yaml"), ",")
		accepted[name] = true
	}
	for name := range accepted {
		if !documented[name] {
			t.Errorf("profile field %q is accepted by overrides but missing from the docs' field list", name)
		}
	}
	for name := range documented {
		if !accepted[name] {
			t.Errorf("the docs list %q, which overrides refuses", name)
		}
	}
}

// Which variable each harness reads a key and a headless token from, as each
// profile's note records it from the vendor. A variable missing here is a key
// `auth.mode: api-key` has nowhere to put, and one named here that the harness ignores is a key that reaches nothing.
func TestEachProfileNamesTheVariablesItsHarnessReads(t *testing.T) {
	t.Parallel()
	want := map[string][2]string{ // agent: {api_key_env, token_env}
		"claude-code":     {"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"},
		"codex":           {"CODEX_API_KEY", ""},
		"qwen-code":       {"OPENAI_API_KEY", ""},
		"opencode":        {"", ""},
		"copilot":         {"COPILOT_GITHUB_TOKEN", ""},
		"grok":            {"XAI_API_KEY", ""},
		"muse-code":       {"META_API_KEY", ""},
		"kimi-code":       {"KIMI_MODEL_API_KEY", ""},
		"hermes":          {"", ""},
		"pi":              {"", ""},
		"custom":          {"", ""},
		"antigravity-cli": {"GEMINI_API_KEY", ""},
	}
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		w, ok := want[name]
		if !ok {
			t.Errorf("profile %q ships with no expectation here", name)
			continue
		}
		if p.APIKeyEnv != w[0] || p.TokenEnv != w[1] {
			t.Errorf("%s: api_key_env %q token_env %q, want %q %q",
				name, p.APIKeyEnv, p.TokenEnv, w[0], w[1])
		}
	}
}

// Which harnesses read their model provider's key from their own environment, as
// each profile's note records it from the vendor. Declared where it is not
// true, `doctor` reports a key the harness ignores as a sign-in (kimi-code is
// handed KIMI_API_KEY and reads only config.toml); missing where it is, the
// supported route is reported as no sign-in at all, which is what hermes
// suffered.
func TestEnvSignInIsDeclaredExactlyWhereTheHarnessReadsItsKeyFromItsEnvironment(t *testing.T) {
	t.Parallel()
	reads := []string{"hermes", "opencode", "pi"}
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		if got, want := p.EnvSignIn, slices.Contains(reads, name); got != want {
			t.Errorf("%s: env_sign_in = %v, want %v", name, got, want)
		}
	}
	// And like every field it is an operator's to declare for a harness this
	// build does not ship.
	p, err := Load("custom", map[string]any{
		"binary": "my-gateway-cli", "complete_args": []any{"-p"}, "output": "text",
		"env_sign_in": true,
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !p.EnvSignIn {
		t.Error("overrides.env_sign_in did not reach the profile")
	}
}

// Which harnesses read their model as `<provider>/<model>` split at the first
// slash, as measured from each harness's own source. Declared where it is not
// true, config refuses a model the harness accepts; hermes and pi document a
// `provider/id` model too, but whether they REFUSE a bare one is unmeasured,
// so they do not declare it and a bare model is theirs to judge.
func TestModelNamesProviderIsDeclaredOnlyWhereItIsMeasured(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		if got, want := p.ModelNamesProvider, name == "opencode"; got != want {
			t.Errorf("%s: model_names_provider = %v, want %v", name, got, want)
		}
	}
	p, err := Load("opencode", map[string]any{"model_names_provider": false})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.ModelNamesProvider {
		t.Error("overrides.model_names_provider did not reach the profile")
	}
}

// A SHARED KEY VARIABLE NEEDS A VARIABLE. api_key_env_shared says the harness's key
// variable holds other vendors' keys too; on a profile that names none it
// declares nothing, and an override that dropped the variable and kept the
// flag is a mistake to say rather than a no-op to ignore.
func TestASharedKeyVariableNeedsAVariable(t *testing.T) {
	t.Parallel()
	_, err := Load("qwen-code", map[string]any{"api_key_env": ""})
	if err == nil || !strings.Contains(err.Error(), "api_key_env_shared is set but api_key_env is empty") {
		t.Errorf("a shared key variable with no variable: err = %v", err)
	}
	if _, err := Load("qwen-code", nil); err != nil {
		t.Errorf("the shipped qwen-code profile does not load: %v", err)
	}
}

// A SUBSCRIPTION VARIABLE CHOOSES A LOGIN AND NOTHING ELSE. It is set under one
// mode, over the entry's env, so a value that clashes with what the rest of the
// child's environment holds — the isolation, a variable env sets under every
// other mode, a credential — or an empty one that selects nothing is refused
// where the profile loads, not discovered on a call.
func TestASubscriptionVariableIsRefusedWhereItWouldClash(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		overrides map[string]any
		says      string
	}{
		"an empty value": {map[string]any{"subscription_env": map[string]any{"AGY_LOGIN": ""}},
			"subscription_env.AGY_LOGIN is empty"},
		"an isolation variable": {map[string]any{"subscription_env": map[string]any{"HOME": "/elsewhere"}},
			"subscription_env names HOME, which the engine sets"},
		"a variable env sets too": {map[string]any{"subscription_env": map[string]any{"AGY_CLI_DISABLE_AUTO_UPDATE": "1"}},
			"subscription_env and env both name AGY_CLI_DISABLE_AUTO_UPDATE"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load("antigravity-cli", tc.overrides)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %v, want one saying %q", err, tc.says)
			}
		})
	}
	for variable, value := range map[string]string{"GEMINI_API_KEY": "true", "VENDOR_SECRET_TOKEN": "x",
		"VENDOR_AUTH": "sk-ant-..."} {
		p, ok := Builtin("antigravity-cli")
		if !ok {
			t.Fatal("no built-in antigravity-cli profile")
		}
		p.SubscriptionEnv = map[string]string{variable: value}
		if err := p.ValidateCredentials("antigravity-cli"); err == nil ||
			!strings.Contains(err.Error(), "subscription_env names \""+variable+"\", which is a credential variable") {
			t.Errorf("subscription_env naming %s: err = %v", variable, err)
		}
	}
	// A credential-shaped name holding a boolean is a switch selecting the
	// login, as Antigravity CLI's AGY_ADC_AUTH is: it carries no secret.
	p, _ := Builtin("antigravity-cli")
	p.SubscriptionEnv = map[string]string{"VENDOR_AUTH": "true"}
	if err := p.ValidateCredentials("antigravity-cli"); err != nil {
		t.Errorf("a credential-shaped switch is refused: %v", err)
	}
}

// NO SHIPPED AGENT FILE TELLS ITS HARNESS IT IS A TEXT MODEL BEHIND THE ENGINE'S
// LOOP. That was true when the engine parsed tool calls out of a harness's prose;
// every harness now drives its own loop and calls the seat's tools as the crewlet
// MCP server, and a vendor that shows its model an agent's description shows
// it a claim that no longer holds.
func TestNoAgentFileCallsItsHarnessATextModel(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		for _, ch := range p.channels() {
			if ch.File != nil && strings.Contains(ch.File.Template, "text model") {
				t.Errorf("%s's %s file says its harness is a text model: %q", name, ch.field, ch.File.Template)
			}
		}
	}
}

// A KEY HOME'S OWN SETTINGS ARE HELD TO A SEED'S RULES, in the one scope they
// are written to. One at a seed_files path is that file's content in a key
// home, written in its place; any other is a file of its own, and a second
// write of one file, a file where a login lives, an empty one or one meant for
// the call's working directory — which is written per call and knows nothing
// of how the call signs in — is refused where the profile loads.
func TestAKeyHomesOwnSettingsAreHeldToASeedsRules(t *testing.T) {
	t.Parallel()
	key := func(files ...map[string]any) map[string]any {
		var out []any
		for _, f := range files {
			out = append(out, f)
		}
		return map[string]any{"key_seed_files": out}
	}
	file := func(path, content string) map[string]any { return map[string]any{"path": path, "content": content} }
	for name, tc := range map[string]struct {
		overrides map[string]any
		says      string // "": loads
	}{
		"the settings a seed writes, in a key home": {
			overrides: key(file(".qwen/settings.json", "{}")),
		},
		"a file of a key home's own": {
			overrides: key(file(".qwen/key.json", "{}")),
		},
		"one meant for the call's directory": {
			overrides: key(map[string]any{"path": ".qwen/settings.json", "in": "work", "content": "{}"}),
			says:      `key_seed_files[0].in is "work"`,
		},
		"an empty one": {
			overrides: key(file(".qwen/settings.json", "")),
			says:      "key_seed_files[0].content is empty",
		},
		"one outside the home": {
			overrides: key(file("../settings.json", "{}")),
			says:      `key_seed_files[0].path "../settings.json" must be relative`,
		},
		"two of one file": {
			overrides: key(file(".qwen/settings.json", "{}"), file(".qwen/settings.json", "{}")),
			says:      `key_seed_files[1].path ".qwen/settings.json" is the file seed_files[0].path names too`,
		},
		"one where the login lives": {
			overrides: key(file(".qwen/subscription_credentials.json", "{}")),
			says: `key_seed_files[0].path ".qwen/subscription_credentials.json" is the file credential_paths[0] ` +
				"names too",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load("qwen-code", tc.overrides)
			switch {
			case tc.says == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)):
				t.Errorf("err = %v, want one saying %q", err, tc.says)
			}
		})
	}
}

// A LOGIN KEY DECIDES WHETHER A FILE HOLDS A LOGIN, AND NOTHING ELSE DOES. Only
// a file login_keys names is read, its `//` header lines set aside as Copilot
// harness writes them and a `.toml` file as TOML; a file holding any of its
// keys is a login, Copilot's second copy (authTokens) alone included; an empty
// value is no login; and a file the rule cannot read is taken for one, the
// direction that never drops somebody's login. A key may only name a
// credential file, and must say which keys.
func TestALoginKeyDecidesWhetherAFileHoldsALogin(t *testing.T) {
	t.Parallel()
	p, err := Load("copilot", nil)
	if err != nil {
		t.Fatal(err)
	}
	const header = "// User settings belong in settings.json.\n// This file is managed automatically.\n"
	for name, tc := range map[string]struct {
		file, content string
		want          bool
	}{
		"first launch only":      {"config.json", header + `{"firstLaunchAt": "2026-10-24T21:08:22.632Z"}`, false},
		"a token":                {"config.json", header + `{"copilotTokens": {"https://github.com:someone": "placeholder"}}`, true},
		"an emptied token table": {"config.json", header + `{"copilotTokens": {}}`, false},
		"a null token table":     {"config.json", `{"copilotTokens": null}`, false},
		"its second copy alone": {"config.json", header + `{"copilotTokens": {}, ` +
			`"authTokens": {"https://github.com:someone:github": {"token": "placeholder"}}}`, true},
		"both copies emptied": {"config.json", `{"copilotTokens": {}, "authTokens": {}}`, false},
		"unreadable":          {"config.json", "not json at all", true},
		"a file no key names": {"other.json", `{}`, true},
	} {
		if got := p.HoldsLogin(tc.file, []byte(tc.content)); got != tc.want {
			t.Errorf("%s: HoldsLogin = %v, want %v", name, got, tc.want)
		}
	}
	kimi, err := Load("kimi-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]bool{
		"[[hooks]]\nname = \"x\"\n":                         false,
		"[providers.p]\nbase_url = \"https://a.example\"\n": true,
		"not = toml = at all":                               true,
	} {
		if got := kimi.HoldsLogin("config.toml", []byte(content)); got != want {
			t.Errorf("kimi's config.toml holding %q: HoldsLogin = %v, want %v", content, got, want)
		}
	}

	for name, tc := range map[string]struct {
		keys map[string]any
		says string
	}{
		"a file no credential path has": {map[string]any{"hosts.json": []any{"token"}}, `login_keys names "hosts.json"`},
		"no key":                        {map[string]any{"config.json": []any{}}, "login_keys.config.json is empty"},
		"an empty key":                  {map[string]any{"config.json": []any{"copilotTokens", ""}}, "is no key path"},
	} {
		if _, err := Load("copilot", map[string]any{"login_keys": tc.keys}); err == nil ||
			!strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, tc.says)
		}
	}
}

// WHAT A REFUSED SIGN-IN MEANT is read off the harness's own words, first marker
// first: Claude Code says "Not logged in" of a token it never used (one with a
// space inside), and ends a revoked token's report in the same "Please run
// /login" clause, which must not read as unused.
func TestAnAuthFailureSaysWhatItMeant(t *testing.T) {
	t.Parallel()
	p, err := Load("claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	for said, want := range map[string]AuthMeaning{
		"Not logged in · Please run /login":                                     AuthUnread,
		"OAuth token has been revoked · Please run /login":                      AuthRefused,
		"Failed to authenticate. API Error: 401 OAuth access token is invalid.": AuthRefused,
		"Login expired · Please run /login":                                     AuthRefused,
		"Invalid API key · Fix external API key":                                AuthRefused,
		"a sentence no marker names":                                            AuthRefused,
	} {
		if got := p.AuthMeaning(said); got != want {
			t.Errorf("AuthMeaning(%q) = %q, want %q", said, got, want)
		}
	}
}

// A SIGN-IN'S ARGS NEED THAT SIGN-IN. key_args follow complete_args on a call
// signing in with a key and subscription_args on one signing in with a login,
// so either on a profile with no such sign-in would be passed on no call, and
// an empty element is one the harness would read as a value: each refused.
// Qwen Code's profile, which signs in both ways, loads.
//
// Mutation: drop validateSignInArgs, and every refusal goes.
func TestASignInsArgsNeedThatSignIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		overrides map[string]any
		want      string
	}{
		"key args with no key": {map[string]any{"api_key_env": "", "api_key_env_shared": false},
			"key_args is set, but no key signs this harness in"},
		"login args with no login": {map[string]any{"credential_paths": []any{}},
			"subscription_args is set, but the harness keeps no login"},
		"an empty element": {map[string]any{"key_args": []any{"--auth-type", " "}}, "key_args[1] is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Load("qwen-code", tc.overrides); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want a refusal saying %q", err, tc.want)
			}
		})
	}
	if _, err := Load("qwen-code", nil); err != nil {
		t.Errorf("the shipped qwen-code profile does not load: %v", err)
	}
}
