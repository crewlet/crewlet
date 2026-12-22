package harnessprofile

import (
	"maps"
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
// sentence's window the way the docs say.
func TestASentencesWindowIsReadByItsWording(t *testing.T) {
	t.Parallel()
	p, err := Load("claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	for said, want := range map[string]llm.LimitWindow{
		"You've hit your weekly limit · resets Mon 9am":    llm.LimitWeekly,
		"You've hit your 5-hour limit · resets 4:30pm":     llm.LimitSession,
		"You've hit your Opus limit · resets Nov 3, 9am":   llm.LimitModel,
		"You've hit your limit, whatever it is, try later": llm.LimitUnknown,
	} {
		if got := p.ReadsLimitWindow(said); got != want {
			t.Errorf("ReadsLimitWindow(%q) = %q, want %q", said, got, want)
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
