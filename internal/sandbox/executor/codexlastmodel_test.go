package executor_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// The two models of a session that changes model: the one its last turn ran on
// and the one the run is on, of different compaction hashes in Codex's catalogue.
const codexLeft, codexTaken = "gpt-5.5", "gpt-6-sol"

// codexModelLimited is a turn's error where codexLeft is at a limit of its own.
const codexModelLimited = `{"message":"You’ve hit your usage limit for gpt-5.5. Switch to another model now, or try again at 1:46 AM.","codex_error_info":"usage_limit_exceeded"}`

// codexTurnLine is a turn's context on model, as Codex records it.
func codexTurnLine(model string) string {
	return `{"timestamp":"2026-12-21T22:46:02.210Z","ordinal":28,"type":"turn_context","payload":{"turn_id":"t2","root_turn_id":"t2","cwd":"/home/user/ws","model":"` +
		model + `","comp_hash":"3000","summary":"none"}}`
}

// codexSettingsLine is the settings a thread was given, model's.
func codexSettingsLine(model string) string {
	return `{"timestamp":"2026-12-22T00:16:36.851Z","ordinal":19,"type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"t","thread_settings":{"model":"` +
		model + `","model_provider_id":"openai","approval_policy":"never"}}}`
}

// codexFailedLine is a turn's end on failure, the `error` of its task_complete.
func codexFailedLine(failure string) string {
	return `{"timestamp":"2026-12-22T00:16:36.914Z","ordinal":24,"type":"event_msg","payload":{"type":"task_complete","root_turn_id":"t3","turn_id":"t3","last_agent_message":null,"error":` +
		failure + `,"started_at":1797898596,"completed_at":1797898596,"duration_ms":24}}`
}

// codexSaid is the message of a turn's error.
func codexSaid(t *testing.T, failure string) string {
	t.Helper()
	var said struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(failure), &said); err != nil || said.Message == "" {
		t.Fatalf("the error %s says nothing (%v)", failure, err)
	}
	return said.Message
}

// codexFailedRun is the stream of a run whose turn ended on failure, its script
// adding the rollout lines own and, where it began no turn, the last turn's.
func codexFailedRun(t *testing.T, failure string, own []string, last string) []byte {
	t.Helper()
	failed, err := json.Marshal(map[string]any{"type": "turn.failed",
		"error": map[string]string{"message": codexSaid(t, failure)}})
	if err != nil {
		t.Fatal(err)
	}
	out := []string{`{"type":"thread.started","thread_id":"t"}`, `{"type":"turn.started"}`, string(failed)}
	for _, l := range append(own, codexFailedLine(failure)) {
		out = append(out, `{"type":"crewlet.rollout","line":`+l+`}`)
	}
	if last != "" {
		out = append(out, `{"type":"crewlet.last_turn","line":`+last+`}`)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// A SESSION ITS LAST MODEL REFUSES CANNOT BE TAKEN UP, AND SPENDS NO ENTRY.
// Codex has that model summarise a session another goes on with, so a refusal
// of its own meets every launch of the session and says nothing of the entry the
// run is on. The sign-in's and the provider's (a spent plan or budget, a sign-in
// refused or not refreshed, an outage, a lost connection) keep the session and
// read as any run's do. Each error is Codex's own, measured on 0.171.0 and
// 0.179.0 (the project's budget by its own name, which only the second has), but
// the status of no answer, which its protocol has and neither was seen to write.
//
// Mutations, each red: leave ResumeRefused or NoLimitExit unset; read any of the
// sign-in's or the provider's as the model's own.
func TestASessionItsLastModelRefusesSpendsNoEntry(t *testing.T) {
	t.Parallel()
	entry, err := harness.New(harness.Config{Key: "codex", Model: codexTaken, Harness: executor.CodexName,
		StateDir: t.TempDir(), Timeout: time.Minute, MaxConcurrent: 1,
		Auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "key-placeholder"}})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	for name, tc := range map[string]struct {
		failure string
		// refused is whether the model's own refusal ended the run; limit, that
		// the codex profile reads a spent entry by the words, so only the run's
		// own flag keeps it.
		refused, limit bool
	}{
		"its own limit": {codexModelLimited, true, true},
		"its own limit, asked by OpenAI's own summary": {`{"message":"Error running remote compact task: You’ve hit your usage limit for gpt-5.5. Switch to another model now, or try again at 1:46 AM.","codex_error_info":"usage_limit_exceeded"}`, true, true},
		"too many requests":                            {`{"message":"exceeded retry limit, last status: 429 Too Many Requests","codex_error_info":{"response_too_many_failed_attempts":{"http_status_code":429}}}`, true, true},
		"not the sign-in's model":                      {`{"message":"{\"detail\": \"The 'gpt-5.5' model is not supported when using Codex with a ChatGPT account.\"}","codex_error_info":"other"}`, true, false},
		"no access to it":                              {`{"message":"Project does not have access to model gpt-5.5","codex_error_info":"model_not_found"}`, true, false},
		"a session too large for it":                   {`{"message":"unexpected status 413 Payload Too Large: Request too large, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":413}}}`, true, false},
		"content it declines":                          {`{"message":"This request was flagged.","codex_error_info":"cyber_policy"}`, true, false},
		"at capacity":                                  {`{"message":"Selected model is at capacity. Please try a different model.","codex_error_info":"server_overloaded"}`, true, false},
		"the plan's limit":                             {`{"message":"You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at 1:46 AM.","codex_error_info":"usage_limit_exceeded"}`, false, true},
		"a spent budget":                               {`{"message":"Quota exceeded. Check your plan and billing details.","codex_error_info":"usage_limit_exceeded"}`, false, true},
		"a refused key":                                {`{"message":"unexpected status 401 Unauthorized: Incorrect API key provided, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":401}}}`, false, false},
		"a project's spent budget":                     {`{"message":"Your API project has reached its spend limit.","codex_error_info":"project_spend_limit_exceeded"}`, false, false},
		"no payment":                                   {`{"message":"unexpected status 402 Payment Required: Payment required, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":402}}}`, false, false},
		"a region refused":                             {`{"message":"unexpected status 403 Forbidden: Country, region, or territory not supported, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":403}}}`, false, false},
		"a proxy's sign-in refused":                    {`{"message":"unexpected status 407 Proxy Authentication Required: Proxy authentication required, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":407}}}`, false, false},
		"a request timed out":                          {`{"message":"unexpected status 408 Request Timeout: Request timed out, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":408}}}`, false, false},
		"a bad gateway":                                {`{"message":"unexpected status 502 Bad Gateway: Bad gateway, url: https://api.openai.com/v1/responses","codex_error_info":{"http_connection_failed":{"http_status_code":502}}}`, false, false},
		"no answer at all":                             {`{"message":"error sending request","codex_error_info":{"response_stream_connection_failed":{"http_status_code":null}}}`, false, false},
		"a sign-in out of date":                        {`{"message":"Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again.","codex_error_info":"unauthorized"}`, false, false},
		"a sign-in not refreshed":                      {`{"message":"Failed to refresh token: 404 Not Found","codex_error_info":"other"}`, false, false},
		"an outage":                                    {`{"message":"We’re currently experiencing high demand, which may cause temporary errors.","codex_error_info":"internal_server_error"}`, false, false},
		"a lost connection":                            {`{"message":"stream disconnected before completion: error sending request","codex_error_info":"other"}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := executor.Codex{}.Parse(codexFailedRun(t, tc.failure, []string{codexSettingsLine(codexTaken)},
				codexTurnLine(codexLeft)))
			if res.Success || res.ResumeRefused != tc.refused || res.NoLimitExit != tc.refused {
				t.Errorf("success %v, resume refused %v, no limit %v; want a failure, the last two %v", res.Success,
					res.ResumeRefused, res.NoLimitExit, tc.refused)
			}
			said := codexSaid(t, tc.failure)
			if !strings.HasSuffix(res.Error, said) || tc.refused != strings.Contains(res.Error,
				codexLeft+" refused, so "+codexTaken+" was asked nothing: ") {
				t.Errorf("the run's error is %q; want %q, and both models where the last one refused", res.Error, said)
			}
			spends := func(noLimit bool) bool {
				kind, ok := entry.EndedKind(harness.RunEnd{Error: res.Error, Failed: true, NoLimit: noLimit,
					At: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)})
				return ok && kind == llm.KindRateLimit
			}
			if tc.limit && !spends(false) {
				t.Errorf("the codex profile reads no spent entry in %q, so the case says nothing of one kept", res.Error)
			}
			if got, want := spends(res.NoLimitExit), spends(false) && !tc.refused; got != want {
				t.Errorf("the ending spends its entry: %v, want %v", got, want)
			}
		})
	}
}

// ONLY A MODEL THE SESSION LEAVES REFUSES IT SO: the same words end a run whose
// turn began, or that is on the session's last model, as that run's own model's.
//
// Mutations, each red: drop the check that the two models differ, or that the
// thread's settings were read.
func TestOnlyTheModelASessionLeavesRefusesItsResume(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		own  []string
		last string
		want bool
	}{
		"another model's session":       {[]string{codexSettingsLine(codexTaken)}, codexTurnLine(codexLeft), true},
		"a turn of the run's own began": {[]string{codexSettingsLine(codexTaken), codexTurnLine(codexTaken)}, "", false},
		"the same model's session":      {[]string{codexSettingsLine(codexLeft)}, codexTurnLine(codexLeft), false},
		"settings that did not change":  {nil, codexTurnLine(codexLeft), false},
	} {
		res := executor.Codex{}.Parse(codexFailedRun(t, codexModelLimited, tc.own, tc.last))
		if res.ResumeRefused != tc.want || res.NoLimitExit != tc.want {
			t.Errorf("%s: resume refused %v, no limit %v, want both %v", name, res.ResumeRefused, res.NoLimitExit, tc.want)
		}
	}
}

// A CODEX RUN ITS SESSION'S LAST MODEL REFUSED SAYS SO IN ITS BOX: the script
// adds the session's NEWEST earlier turn, and only where the run began none, so
// a run whose own turn failed is that run's failure.
//
// Mutations, each red: drop the script's line, add it whatever the run began, or
// take the session's first turn; leave the settings or the failed end out of the
// lines the script keeps.
func TestACodexRunItsSessionsLastModelRefusedSaysSo(t *testing.T) {
	t.Parallel()
	const thread = "019a1f00-0000-7000-8000-000000000004"
	for name, tc := range map[string]struct {
		began bool
	}{"before its turn began": {}, "in a turn of its own": {began: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, record := codexBox(t, "0.171.0")
			earlier := []string{codexInstructionsLine("an earlier launch's"), codexTurnLine("gpt-5.1"), codexTurnLine(codexLeft)}
			if err := box.WriteFile(t.Context(), executor.PathsFor(box).CodexSessions()+
				"/2026/12/21/rollout-2026-12-21T09-00-00-"+thread+".jsonl",
				[]byte(strings.Join(earlier, "\n")+"\n")); err != nil {
				t.Fatalf("seed the session: %v", err)
			}
			own := []string{codexSettingsLine(codexTaken), codexFailedLine(codexModelLimited)}
			if tc.began {
				own = []string{own[0], codexTurnLine(codexTaken), own[1]}
			}
			plantFile(t, filepath.Join(record, "turn-lines"), strings.Join(own, "\n")+"\n")
			plantFile(t, filepath.Join(record, "first-fails"), "")
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go on", FreshBrief: "start over",
				Resume: thread, Model: codexTaken})
			if res.Success || !res.Continued {
				t.Fatalf("success %v, continued %v; want a failed run of the session", res.Success, res.Continued)
			}
			if want := !tc.began; res.ResumeRefused != want || res.NoLimitExit != want ||
				strings.Contains(res.Error, codexLeft+" refused") != want {
				t.Errorf("resume refused %v, no limit %v, error %q; want the session's last model named: %v",
					res.ResumeRefused, res.NoLimitExit, res.Error, want)
			}
		})
	}
}
