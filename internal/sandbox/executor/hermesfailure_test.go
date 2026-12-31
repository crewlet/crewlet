package executor_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// hermesFails is the stream of a Hermes run that exits 1: what it showed its model
// writing, and its result's text and error, each left out where empty.
func hermesFails(t *testing.T, wrote, text, failure string) string {
	t.Helper()
	result := map[string]any{"type": "result", "exit_code": 1, "text": text}
	if failure != "" {
		result["error"] = failure
	}
	events := []map[string]any{{"type": "system", "subtype": "init"}}
	if wrote != "" {
		events = append(events, map[string]any{"type": "text", "text": wrote})
	}
	var stream strings.Builder
	for _, event := range append(events, result) {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(line, '\n'))
	}
	return stream.String()
}

// hermesEnds is how an entry on the shipped Hermes profile reads the ending of a run
// that printed stream and exited 1, collected as any run is: its kind, whether it was
// classified at all, whether it sat the entry out, and the run's own error.
func hermesEnds(t *testing.T, stream string) (kind llm.ErrorKind, known, sat bool, why string) {
	t.Helper()
	p, err := harness.New(harness.Config{Key: "hermes", Model: "stand-in", Harness: executor.HermesName,
		StateDir: t.TempDir(), Timeout: time.Minute, Env: map[string]string{"OPENROUTER_API_KEY": "a-placeholder-key"}})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	res := collectContinued(t, executor.NewHermes(), executor.Hermes{}.Output, "yes", stream, "", "1")
	end := harness.RunEnd{Error: res.Error, Failed: !res.Success, Event: res.Event, Limits: res.Limits, NoLimit: res.NoLimitExit}
	kind, known = p.EndedKind(end)
	return kind, known, p.RunEnded(t.Context(), end) && p.SittingOut() != nil, res.Error
}

// What Hermes 0.23.3 and 1.1.1 write of a failed call in their result's text
// (agent/turn_failure_copy.py and agent/conversation_loop.py), closed by hermesResend.
const (
	hermesSpent = "Billing or credits exhausted: HTTP 429: You exceeded your current quota, please check your plan " +
		"and billing details.\n\nOpenRouter reported that billing, credits, or account entitlement is exhausted for " +
		"openai/gpt-5.4.\nAdd credits or update billing with that provider, then retry."
	hermesSpentError = "HTTP 429: You exceeded your current quota, please check your plan and billing details."

	hermesLimited = "OpenRouter rate-limited every one of 3 attempts — it looks temporarily unavailable. Wait a minute " +
		"and send /retry, or switch models with /model. To avoid this in future, add a backup provider with " +
		"`hermes fallback add`.\n\nProvider said: HTTP 429: Rate limit reached for requests"
	hermesLimitedError = "HTTP 429: Rate limit reached for requests"

	hermesDown = "OpenRouter returned a server error on all 3 attempts — it looks temporarily unavailable. Wait a minute " +
		"and send /retry, or switch models with /model.\n\nProvider said: HTTP 500: the provider is overloaded"
	hermesDownError = "HTTP 500: the provider is overloaded"

	hermesResend = "\n\nYour request was not processed. Send it again if you still want me to carry it out."

	hermesCutShort = "Response remained truncated after 4 continuation attempts"
)

// A HERMES RUN ITS PROVIDER REFUSED IS READ AS THAT, by the profile that reads a text
// function's, as the engine reads an executor's ending: a refused key is the
// sign-in's, and a spent plan or a rate limit sits the entry out. Hermes says which it
// was in its result's text alone, around the bare status its error holds, and after
// whatever its model had written by then.
//
// Mutation: take no more than the result's error for the failure, and no case is
// recognised.
func TestAHermesRunItsProviderRefusedIsReadAsThat(t *testing.T) {
	t.Parallel()
	const wrote = "I read both files."
	for name, tc := range map[string]struct {
		stream string
		want   llm.ErrorKind
	}{
		"a refused key":                    {hermesRecorded(t, "0.23.3", "stream-refused.jsonl"), llm.KindAuth},
		"a rate limit its one attempt met": {hermesRecorded(t, "1.1.1", "stream-ratelimit.jsonl"), llm.KindRateLimit},
		"a spent account":                  {hermesFails(t, "", hermesSpent+hermesResend, hermesSpentError), llm.KindRateLimit},
		"a rate limit":                     {hermesFails(t, "", hermesLimited+hermesResend, hermesLimitedError), llm.KindRateLimit},
		"a plan spent after its model's first words": {
			hermesFails(t, wrote, wrote+"\n\n"+hermesSpent+hermesResend, hermesSpentError), llm.KindRateLimit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind, known, sat, why := hermesEnds(t, tc.stream)
			if !known || kind != tc.want || sat != (tc.want == llm.KindRateLimit) {
				t.Errorf("the ending is %v (classified %v), sat out %v, want %v; the run's error: %q", kind, known, sat, tc.want, why)
			}
			if strings.Contains(why, wrote) {
				t.Errorf("the run's error holds its model's words: %q", why)
			}
		})
	}
}

// WHAT A HERMES RUN'S MODEL WROTE IS NEVER WHY IT FAILED, though Hermes ends the run
// on a result whose text opens with those words, or is nothing else: what it had
// written when a call failed, a reply cut short, or the summary Hermes asks for at its
// step limit. None says a word of the sign-in, whatever it quotes.
//
// Mutation: hand over the whole text as the failure, or the last paragraph that quotes
// the error though the stream showed the model writing it, and a case is classified.
func TestWhatAHermesRunsModelWroteIsNeverWhyItFailed(t *testing.T) {
	t.Parallel()
	const page = "The page you asked about says: Billing or credits exhausted, call us."
	const forged = "Billing or credits exhausted: " + hermesCutShort
	for name, tc := range map[string]struct {
		stream, says string
	}{
		"an outage after its words": {hermesFails(t, page, page+"\n\n"+hermesDown+hermesResend, hermesDownError), hermesDownError},
		"a reply cut short":         {hermesFails(t, page, page, hermesCutShort), hermesCutShort},
		"a reply cut short that names how it ended": {hermesFails(t, forged+"\n\nand on", forged+"\n\nand on", hermesCutShort),
			hermesCutShort},
		"a summary at the step limit": {hermesFails(t, "", page, ""), "hermes exited 1"},
		"a summary Hermes adds its own sentence to": {hermesFails(t, "", page+"\n\n⚠️ No reply: the maximum tool-iteration "+
			"limit was reached before a final answer. Send `continue` to keep going, or raise `max_iterations`.", ""),
			"the maximum tool-iteration limit was reached before a final answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind, known, sat, why := hermesEnds(t, tc.stream)
			if known || sat {
				t.Errorf("the model's words read as %v, sat out %v; the run's error: %q", kind, sat, why)
			}
			if !strings.Contains(why, tc.says) {
				t.Errorf("the run's error is %q, want it to say %q", why, tc.says)
			}
		})
	}
}
