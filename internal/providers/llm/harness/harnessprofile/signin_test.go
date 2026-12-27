package harnessprofile

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm"
)

// A SIGN-IN OR LIMIT FIELD THE ENGINE CANNOT USE IS REFUSED, NAMING ITSELF. Each
// of these is read on a path where a wrong value is silent: a sign_in_env name
// that is the token's own variable would be deleted by the very mode that reads
// it, a device pattern with no capture group finds no code, a window the map
// writes that is no window names a limit nobody can act on, and an event matched
// on its type alone could be one carrying the model's words.
//
// Mutation: drop validateSignIn or validateEventReports from problems(), and
// every case loads.
func TestASignInOrLimitFieldTheEngineCannotUseIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		overrides map[string]any
		want      string
	}{
		"sign_in_env naming the token variable": {
			overrides: map[string]any{"sign_in_env": []any{"CLAUDE_CODE_OAUTH_TOKEN"}},
			want:      "sign_in_env[0]",
		},
		"sign_in_env outside the grammar": {
			overrides: map[string]any{"sign_in_env": []any{"MY-TOKEN"}},
			want:      "not an environment variable name",
		},
		"two sign-in routes of one id": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a"}, map[string]any{"id": "a"}}},
			want:      "sign_in_routes[1] needs an id of its own",
		},
		"a sign-in route's name outside the grammar": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "address": []any{"MY-URL"}}}},
			want:      `sign_in_routes[0] "MY-URL"`,
		},
		"a regional service whose variable is no endpoint of its route": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "endpoint": []any{"AWS_ENDPOINT_URL"},
				"regional": map[string]any{"variable": "AWS_ENDPOINT_URL_S3", "service": "s3", "over": []any{"AWS_ENDPOINT_URL"}}}}},
			want: "sign_in_routes[0] regional needs a service",
		},
		"a switch that skips signing and may not sign its route in": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "skip": "SKIP_AUTH"}}},
			want:      `sign_in_routes[0] skip "SKIP_AUTH"`,
		},
		"a value of a switch no route names": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "skip_value": "1"}}},
			want:      "sign_in_routes[0] skip_value is set without skip",
		},
		"a route picked by its key that no variable names": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "address": []any{"A_URL"},
				"signs": []any{"A_KEY"}, "named_by_launch": true}}},
			want: "sign_in_routes[0] named_by_launch needs",
		},
		"a route named after one there isn't": {
			overrides: map[string]any{"provider_named_by": "A_PROVIDER", "sign_in_routes": []any{map[string]any{"id": "a", "address": []any{"A_URL"},
				"signs": []any{"A_KEY"}, "named_by_launch": true, "named_after": []any{"b"}}}},
			want: `sign_in_routes[0] named_after "b" needs`,
		},
		"a route stated in settings that several calls share": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "address": []any{"A_URL"},
				"signs": []any{"A_KEY"}, "stated_by": "A_KEY"}}},
			want: "sign_in_routes[0] stated_by needs a home_daemon",
		},
		"a route stated by a key that isn't its own": {
			overrides: map[string]any{"sign_in_routes": []any{map[string]any{"id": "a", "address": []any{"A_URL"},
				"signs": []any{"A_KEY"}, "stated_by": "B_KEY"}}},
			want: "sign_in_routes[0] stated_by needs an address, and is one of the route's signs",
		},
		"a provider named on a harness of one": {
			overrides: map[string]any{"provider_named_by": "model"},
			want:      "provider_named_by is set without env_sign_in",
		},
		"overlapping prefixes": {
			overrides: map[string]any{"token_prefix": "sk-ant-", "api_key_prefix": "sk-ant-api03-"},
			want:      "overlap",
		},
		"a negative lifetime": {
			overrides: map[string]any{"token_lifetime_days": -1},
			want:      "token_lifetime_days",
		},
		"a device login with no patterns": {
			overrides: map[string]any{"device_login_args": []any{"login", "--device"}},
			want:      "device_code_patterns",
		},
		"a device pattern with no capture group": {
			overrides: map[string]any{"device_login_args": []any{"login"},
				"device_code_patterns": map[string]any{"url": `https://\S+`, "code": `([A-Z]{4})`}},
			want: "no capture group",
		},
		"a limit report that names no event type": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"match": []any{map[string]any{"path": []any{"kind"}, "equals": "rate_limit_event"}}})}},
			want: "limit_reports[0].match",
		},
		"a limit report with no state map": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"state": map[string]any{"path": []any{"status"}}})}},
			want: "limit_reports[0].state needs a path and a map",
		},
		"a limit report state that is no state": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"state": map[string]any{"path": []any{"status"}, "map": map[string]any{"allowed": "fine"}}})}},
			want: `limit_reports[0].state.map["allowed"]`,
		},
		"a limit report window that is no window": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"window": map[string]any{"path": []any{"kind"}, "map": map[string]any{
					"monthly": map[string]any{"window": "monthly"}}}})}},
			want: `limit_reports[0].window.map["monthly"].window`,
		},
		"a model family on a plan-wide window": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"window": map[string]any{"path": []any{"kind"}, "map": map[string]any{
					"seven_day": map[string]any{"window": "weekly", "model": "opus"}}}})}},
			want: `limit_reports[0].window.map["seven_day"].model`,
		},
		"a reset in no unit": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"resets_at": map[string]any{"path": []any{"resetsAt"}, "unit": "fortnights"}})}},
			want: "resets_at.unit",
		},
		"an object of windows that reads nothing": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"windows": map[string]any{"path": []any{"windows"}}})}},
			want: "limit_reports[0].windows reads neither",
		},
		"a separator with no window to go on after": {
			overrides: map[string]any{"limit_reports": []any{limitReport(map[string]any{
				"window": map[string]any{"path": []any{"kind"}, "model_separator": "_"}})}},
			want: "limit_reports[0].window.model_separator is set with no map",
		},
		"a wording that names models on a plan-wide window": {
			overrides: map[string]any{"limit_windows": []any{map[string]any{"contains": "your {model} limit", "window": "weekly"}}},
			want:      "limit_windows[0].contains",
		},
		"a wording that names models and nothing else": {
			overrides: map[string]any{"limit_windows": []any{map[string]any{"contains": "{model} limit", "window": "model"}}},
			want:      "limit_windows[0].contains",
		},
		"a window that is no window": {
			overrides: map[string]any{"limit_windows": []any{map[string]any{"contains": "weekly limit", "window": "monthly"}}},
			want:      "limit_windows[0].window",
		},
		"an auth event matched on its type alone": {
			overrides: map[string]any{"auth_events": []any{map[string]any{
				"match": []any{map[string]any{"path": []any{"type"}, "equals": "result"}}}}},
			want: "auth_events[0].match",
		},
		"models_docs that is not https": {
			overrides: map[string]any{"models_docs": "http://example.com/models"},
			want:      "models_docs",
		},
		"a status detail with no signed_in": {
			overrides: map[string]any{"status_fields": map[string]any{"detail": []any{[]any{"message"}}}},
			want:      "status_fields.detail is set with no status_fields.signed_in",
		},
		"logout_failure_markers with no logout": {
			overrides: map[string]any{"logout_args": []any{}, "logout_failure_markers": []any{"could not be confirmed"}},
			want:      "logout_failure_markers is set with no logout_args",
		},
		"a logout failure marker with no words": {
			overrides: map[string]any{"logout_failure_markers": []any{"..."}},
			want:      "logout_failure_markers[0]",
		},
		"a model read with no command": {
			overrides: map[string]any{"model_read": map[string]any{"args": []any{}}},
			want:      "model_read.args is empty",
		},
		"a model read of two lines": {
			overrides: map[string]any{"model_read": map[string]any{"stdin": "{}\n{}"}},
			want:      "model_read.stdin is one line",
		},
		"a model read that does not say where a name's model is": {
			overrides: map[string]any{"model_read": map[string]any{"model": []any{}}},
			want:      "model_read needs models, id and model",
		},
		"a model read's fence that signs in": {
			overrides: map[string]any{"model_read": map[string]any{"fence": map[string]any{"ANTHROPIC_API_KEY": "x"}}},
			want:      "model_read.fence sets ANTHROPIC_API_KEY, a credential",
		},
		"a plan read's fence that signs in": {
			overrides: map[string]any{"plan_read": map[string]any{"fence": map[string]any{"CLAUDE_CODE_OAUTH_TOKEN": "x"}}},
			want:      "plan_read.fence sets CLAUDE_CODE_OAUTH_TOKEN, a credential",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load("claude-code", tc.overrides)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// A MINTING COMMAND NEEDS THE PREFIX ITS TOKEN IS FOUND BY. The capture takes the
// one value the command prints that begins with token_prefix, since the vendor
// prints instructions around it; a profile minting with no prefix is refused at
// load rather than leave the capture to guess.
//
// Mutation: drop the rule, and the first load succeeds.
func TestAMintingCommandNeedsItsTokenPrefix(t *testing.T) {
	t.Parallel()
	_, err := Load("codex", map[string]any{"capture_token_args": []any{"mint"}})
	if err == nil || !strings.Contains(err.Error(), "capture_token_args is set with no token_prefix") {
		t.Errorf("a minting command with no token_prefix: Load = %v, want it refused naming both", err)
	}
	if _, err := Load("codex", map[string]any{"capture_token_args": []any{"mint"},
		"token_env": "CODEX_HEADLESS_TOKEN", "token_prefix": "tok-"}); err != nil {
		t.Errorf("a minting command with its prefix and variable: Load = %v", err)
	}
}

// THE SHIPPED PROFILE NAMES ITS WINDOWS IN THE ENGINE'S WORDS, and reads a
// sentence's window the way the docs say: the plan's own by their wording, a cap
// a person set as unknown, which holds every model, and any other limit as one
// of the models it names, whether or not this build has heard of them.
//
// Mutation: list the models instead of naming them {model}, and the made-up one
// goes red; move the {model} wording first, or drop the caps, and a cap reads as
// a model's.
func TestASentencesWindowIsReadByItsWording(t *testing.T) {
	t.Parallel()
	p, err := Load("claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	for said, want := range map[string]llm.LimitWindow{
		"You've hit your weekly limit · resets Mon 9am":                                  llm.LimitWeekly,
		"You've hit your 5-hour limit · resets 4:30pm":                                   llm.LimitSession,
		"You've hit your session limit · resets 3:45pm":                                  llm.LimitSession,
		"You've hit your Opus limit · resets Nov 3, 9am":                                 llm.LimitModel,
		"You've hit your Zephyr 7.2 limit · resets Nov 3, 9am":                           llm.LimitModel,
		"You've hit your limit, whatever it is, try later":                               llm.LimitUnknown,
		"You've hit your limit · resets Dec 25, 4:59pm (UTC)":                            llm.LimitUnknown,
		"You've hit your limit · raise the limit in settings":                            llm.LimitUnknown,
		"You've hit your monthly spend limit · raise it at https://example.com":          llm.LimitUnknown,
		"You've hit your org's monthly spend limit · visit https://example.com":          llm.LimitUnknown,
		"You've hit your individual usage limit · ask your admin for a higher limit":     llm.LimitUnknown,
		"You've hit your team's shared budget · ask your admin to raise the limit":       llm.LimitUnknown,
		"You've hit your monthly spend limit · your session limit resets 3:45pm":         llm.LimitSession,
		"You've hit your allowance for the many things this plan has room for and limit": llm.LimitUnknown,
	} {
		if got := p.ReadsLimitWindow(said); got != want {
			t.Errorf("ReadsLimitWindow(%q) = %q, want %q", said, got, want)
		}
	}
}

// A LIMIT NAMED AFTER A PLAN'S WINDOW IS THAT WINDOW, FOR THE MODELS IT NAMES:
// Claude Code calls a week of some models alone `seven_day_<models>`, so the limit
// of a model released after this build is read as well as Opus's. A name that goes
// on after nothing the map holds is still unknown, and so is one that is no few
// words, since a person and a model are shown it.
//
// Mutation: read the map alone, and every model's row goes red; take the first
// window a name goes on after rather than the longest, and the last row does.
func TestALimitNamedAfterAWindowIsOfTheModelsItNames(t *testing.T) {
	t.Parallel()
	p, err := Load("claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	window := p.LimitReports[0].Window
	model := func(hours int, of string) WindowName {
		return WindowName{Window: llm.LimitModel, Hours: hours, Model: of}
	}
	for name, want := range map[string]WindowName{
		"five_hour":                            {Window: llm.LimitSession, Hours: 5},
		"seven_day":                            {Window: llm.LimitWeekly, Hours: 168},
		"seven_day_opus":                       model(168, "opus"),
		"seven_day_zephyr":                     model(168, "zephyr"),
		"seven_day_overage_included":           model(168, "overage included"),
		"seven_day_zephyr_7_2":                 model(168, "zephyr 7 2"),
		"five_hour_zephyr":                     model(5, "zephyr"),
		"overage":                              {},
		"ninety_day":                           {},
		"ninety_day_opus":                      {},
		"seven_days":                           {},
		"seven_day_":                           {},
		"seven_day__opus":                      {},
		"seven_day_Read this":                  {},
		"seven_day_" + strings.Repeat("a", 33): {},
	} {
		got, ok := window.Named(name)
		if got != want || ok != (want != WindowName{}) {
			t.Errorf("Named(%q) = %+v, %v, want %+v", name, got, ok, want)
		}
	}
	nested := EventWindow{ModelSeparator: "_", Map: map[string]WindowName{
		"seven": {Window: llm.LimitSession, Hours: 7}, "seven_day": {Window: llm.LimitWeekly, Hours: 168}}}
	for range 20 {
		if got, _ := nested.Named("seven_day_opus"); got != model(168, "opus") {
			t.Fatalf("a name two windows open reads %+v, want the longest one's", got)
		}
	}
}

// THE INSTALL RECORD'S NAME IS THE ENGINE'S. A login file under it would be
// read as the record, and the record carried as a login.
func TestNoLoginFileMayTakeTheInstallRecordsName(t *testing.T) {
	t.Parallel()
	_, err := Load("claude-code", map[string]any{"credential_paths": []any{".claude/" + LoginInstallFile}})
	if err == nil || !strings.Contains(err.Error(), LoginInstallFile) {
		t.Errorf("Load = %v, want a refusal naming %s", err, LoginInstallFile)
	}
}

// limitReport is a well-formed limit report with the given fields replaced.
func limitReport(with map[string]any) map[string]any {
	out := map[string]any{
		"match": []any{map[string]any{"path": []any{"type"}, "equals": "rate_limit_event"}},
		"state": map[string]any{"path": []any{"status"}, "map": map[string]any{
			"allowed": "ok", "rejected": "reached"}},
		"window": map[string]any{"path": []any{"kind"}, "map": map[string]any{
			"five_hour": map[string]any{"window": "session", "hours": 5}}},
	}
	maps.Copy(out, with)
	return out
}

// A RECORD EVENT NEEDS A RECORD TO BE LOOKED FOR IN: a limit or sign-in event
// read from the harness's record ([EventsInRecord]) names a file the harness
// keeps it in (requests: source: file), says where with a source this package
// reads, and matches the record's event type and a field beside it, since the
// record names no discriminator of its own. Kimi Code's, as shipped, are such.
//
// Mutation: drop validateRecordEvent's requests test, and a profile whose
// record events can never be read loads.
func TestARecordEventNeedsARecordToBeLookedForIn(t *testing.T) {
	t.Parallel()
	shipped, _ := Builtin("kimi-code")
	if err := shipped.Validate("kimi-code"); err != nil {
		t.Fatalf("the shipped kimi-code profile: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Profile)
		want   string
	}{
		{"no file", func(p *Profile) { r := *p.Requests; r.Source, r.File, r.In = SourceStdout, "", ""; p.Requests = &r },
			"limit_events[0].in is record, but requests names no file"},
		{"no source", func(p *Profile) { p.AuthEvents[0].In = "stderr" }, `auth_events[0].in "stderr"`},
		{"no class", func(p *Profile) { p.AuthEvents[0].Match = p.AuthEvents[0].Match[:1] },
			"auth_events[0].match must name the record's event type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, _ := Builtin("kimi-code")
			tc.change(&p)
			if err := p.Validate("kimi-code"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a refusal saying %q", err, tc.want)
			}
		})
	}
}

// A LAUNCH NAMES THE RUN'S PROVIDER WHERE NOBODY DOES and it brings that one's key and
// address, and nowhere else.
//
// Mutations, each red: name it over a person's; name it without an address, or a key; pass
// over a login's; take auto for a name; name another route, or one the harness picks after
// another the launch has a key of; pass over a file's variable, its
// provider or its address of the model; take the entry's own address, or one of a
// fallback's or an alias's, for a person's word.
func TestALaunchNamesTheProviderWhereNobodyDoes(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const at = "https://entry.example.com/v1"
	env := func(pairs ...string) map[string]string {
		out := map[string]string{}
		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i]] = pairs[i+1]
		}
		return out
	}
	for name, tc := range map[string]struct {
		by    Launched
		names bool
	}{
		"a key and an address": {Launched{Env: env("OPENROUTER_API_KEY", "k", "OPENROUTER_BASE_URL", at)}, true},
		"the login's":          {Launched{Keys: []string{"OPENROUTER_API_KEY"}, Login: env("OPENROUTER_BASE_URL", digestOf(at))}, true},
		"auto":                 {Launched{Env: env("OPENROUTER_API_KEY", "k", "OPENROUTER_BASE_URL", at, "HERMES_INFERENCE_PROVIDER", " Auto")}, true},
		"a person's":           {Launched{Env: env("OPENROUTER_API_KEY", "k", "OPENROUTER_BASE_URL", at, "HERMES_INFERENCE_PROVIDER", "xai")}, false},
		"no address":           {Launched{Env: env("OPENROUTER_API_KEY", "k")}, false},
		"no key":               {Launched{Env: env("OPENROUTER_BASE_URL", at)}, false},
		"another provider":     {Launched{Env: env("DEEPSEEK_API_KEY", "k", "DEEPSEEK_BASE_URL", at)}, false},
	} {
		variable, provider := p.Naming().Of(tc.by)
		if named := variable == "HERMES_INFERENCE_PROVIDER" && provider == "openrouter"; named != tc.names || !named && variable+provider != "" {
			t.Errorf("%s: %q set to %q, want it named %v", name, variable, provider, tc.names)
		}
	}
	// ANOTHER PROVIDER, where the harness would pick it among the launch's keys.
	for other, names := range map[string]bool{"DEEPSEEK_API_KEY": true, "OPENROUTER_API_KEY": false, "OPENAI_API_KEY": false, "ZAI_API_KEY": false} {
		_, provider := p.Naming().Of(Launched{Env: env("ANTHROPIC_BASE_URL", at), Keys: []string{"ANTHROPIC_API_KEY", other}})
		if named := provider == "anthropic"; named != names {
			t.Errorf("beside %s the run's provider is %q, want anthropic named: %v", other, provider, names)
		}
	}
	by := Launched{Env: env("OPENROUTER_API_KEY", "k", "OPENROUTER_BASE_URL", at)}
	for content, says := range map[string]bool{
		"model: {default: m, base_url: 'https://own.example.com', api_key: own}\n":                 true,
		"api_base: https://own.example.com\nmodel: {default: m}\n":                                 true,
		"model: {default: m, provider: xai}\n":                                                     true,
		"provider: xai\nmodel: {default: m}\n":                                                     true,
		"model: {default: m, provider: auto}\n":                                                    false,
		"fallback_model: {provider: xai}\n":                                                        false,
		"HERMES_INFERENCE_PROVIDER: xai\n":                                                         true,
		"HERMES_INFERENCE_PROVIDER: auto\n":                                                        false,
		"model: {default: m, base_url: '" + at + "/'}\n":                                           false,
		"model: {default: m, base_url: ''}\n":                                                      false,
		"model: m\n":                                                                               false,
		"fallback_model: {provider: custom, base_url: 'https://own.example.com'}\n":                false,
		"model: {default: m, aliases: {x: {model: m2, base_url: 'https://own.example.com'}}}\n":    false,
		"model_aliases: {m: {provider: custom, model: m2, base_url: 'https://own.example.com'}}\n": false,
	} {
		if got := p.Naming().SaidIn(p.AddressRules()[0], []byte(content), by); got != says {
			t.Errorf("the file says where the model is called: %v, want %v, of\n%s", got, says, content)
		}
	}
	for content, says := range map[string]bool{"HERMES_INFERENCE_PROVIDER=xai\n": true, "HERMES_INFERENCE_PROVIDER=\nX=1\n": false} {
		if got := p.Naming().SaidIn(p.AddressRules()[2], []byte(content), by); got != says {
			t.Errorf("the variables say where the model is called: %v, want %v, of\n%s", got, says, content)
		}
	}
	for _, id := range BuiltinNames() {
		if other, _ := Builtin(id); id != "hermes" && len(other.Naming().Routes) > 0 {
			t.Errorf("%s names a provider too: say in its profile's test what was seen of it", id)
		}
	}
}

// A SETTING THAT LEAVES THE PROVIDER TO THE HARNESS GOES where the launch names one, in the
// settings and in a file of variables. A provider that is named stays, and so does a helper's
// setting.
//
// Mutations, each red: leave the model's; the file's top; the variable of either file; take
// one that names a provider; or a helper's.
func TestASettingThatLeavesTheProviderToTheHarnessGoes(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	rules := p.AddressRules()
	for _, tc := range []struct {
		rule          AddressRule
		content, want string
		names         string
	}{
		{rules[0], "model:\n  provider: auto # any\n  default: m\n", "model:\n  " + markOf("model.provider: "+whyOpen) + "provider: auto # any\n  default: m\n", "model.provider"},
		{rules[0], "provider: AUTO\nmodel: m\n", markOf(whyOpen) + "provider: AUTO\nmodel: m\n", "provider"},
		{rules[0], "HERMES_INFERENCE_PROVIDER: auto\n", markOf(whyOpen) + "HERMES_INFERENCE_PROVIDER: auto\n", "HERMES_INFERENCE_PROVIDER"},
		{rules[2], "X=1\nHERMES_INFERENCE_PROVIDER=auto\n", "X=1\n" + markOf(whyOpen) + "HERMES_INFERENCE_PROVIDER=auto\n", "HERMES_INFERENCE_PROVIDER"},
		{rules[2], "HERMES_INFERENCE_PROVIDER=xai\n", "HERMES_INFERENCE_PROVIDER=xai\n", ""},
		{rules[0], "model: {provider: xai}\nauxiliary: {vision: {provider: auto}}\n", "model: {provider: xai}\nauxiliary: {vision: {provider: auto}}\n", ""},
	} {
		rest, names, err := p.Naming().LessAuto(tc.rule, []byte(tc.content))
		if err != nil || string(rest) != tc.want || strings.Join(names, ",") != tc.names {
			t.Errorf("%q taken out, %v, leaving\n%s\nwant %q, leaving\n%s", names, err, rest, tc.names, tc.want)
		}
	}
}

// A PROVIDER IS STATED IN A RUN'S SETTINGS BY THE KEY AND THE ADDRESS THE LAUNCH BRINGS IT,
// each by its variable: none where it brings one of the two, another key of that provider's
// beside it, or a provider's no profile states.
//
// Mutations, each red: ask no address; pass over a login's; state it beside another key of
// the provider's; state a route with no key to state it by.
func TestALaunchStatesTheProviderItBringsAKeyAndAnAddressOf(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	const at = "https://entry.example.com"
	other := anotherKeyOf(&p, "anthropic")
	stated := []StatedSignIn{{Provider: "anthropic", Key: "ANTHROPIC_API_KEY", Address: "ANTHROPIC_BASE_URL"}}
	for name, tc := range map[string]struct {
		by   Launched
		want []StatedSignIn
	}{
		"both":       {Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "k", "ANTHROPIC_BASE_URL": at}}, stated},
		"a login's":  {Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Login: map[string]string{"ANTHROPIC_BASE_URL": digestOf(at)}}, stated},
		"no address": {Launched{Keys: []string{"ANTHROPIC_API_KEY"}, Env: map[string]string{"ANTHROPIC_API_KEY": "k"}}, nil},
		"no key":     {Launched{Env: map[string]string{"ANTHROPIC_BASE_URL": at}}, nil},
		"another key of the provider's": {Launched{Keys: []string{"ANTHROPIC_API_KEY", other},
			Env: map[string]string{"ANTHROPIC_API_KEY": "k", other: "o", "ANTHROPIC_BASE_URL": at}}, nil},
		"another provider": {Launched{Keys: []string{"DEEPSEEK_API_KEY"}, Env: map[string]string{"DEEPSEEK_API_KEY": "k", "DEEPSEEK_BASE_URL": at}}, nil},
	} {
		if got := p.AddressRules()[0].Stated(tc.by); !slices.Equal(got, tc.want) {
			t.Errorf("%s: states %v, want %v", name, got, tc.want)
		}
	}
}

// anotherKeyOf is a key of the provider id that isn't the one a launch states it by.
func anotherKeyOf(p *Profile, id string) string {
	route := p.AddressRules()[0].Routes[id]
	return route.Signs[slices.IndexFunc(route.Signs, func(key string) bool { return key != route.StatedBy })]
}
