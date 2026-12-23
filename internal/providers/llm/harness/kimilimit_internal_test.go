package harness

import (
	"testing"
	"time"
)

// kimiRateLimited is the turn end Kimi Code 2.7.2 recorded in its session's
// wire.jsonl after a 429, as the in-box runner's script adds it to the run's
// stream (internal/sandbox/executor's testdata/kimi/2.7.2/ratelimit.stream.jsonl):
// measured against a stand-in model, not Moonshot's service.
const kimiRateLimited = `{"type":"turn.ended","agentId":"main","turnId":0,"reason":"failed","error":{"code":` +
	`"provider.rate_limit","message":"You have reached your 5-hour usage limit. Resets in 2h.","name":` +
	`"APIProviderRateLimitError","details":{"requestId":null,"statusCode":429},"retryable":true},` +
	`"durationMs":302,"time":1795324601241}`

// kimiQuotaSpent is the turn end 2.10.2 recorded after a 429 whose body names a
// used-up quota, asked once: any provider failure's code, and a name of its own.
const kimiQuotaSpent = `{"type":"turn.ended","agentId":"main","turnId":0,"reason":"failed","error":{"code":` +
	`"provider.api_error","message":"You exceeded your current token quota, please check your account balance",` +
	`"name":"APIProviderQuotaExhaustedError","details":{"requestId":null,"statusCode":429},"retryable":false},` +
	`"durationMs":493,"modelSteps":[{"model":"stand-in","provider":"openai","isKfc":false,"step":1,` +
	`"role":"step"}],"continuation":"none","time":1797997743477}`

// kimiRefused is 2.10.2's of a 402: the same code, and no limit's name.
const kimiRefused = `{"type":"turn.ended","agentId":"main","turnId":0,"reason":"failed","error":{"code":` +
	`"provider.api_error","message":"Payment required","name":"APIStatusError","details":{"requestId":null,` +
	`"statusCode":402},"retryable":false},"durationMs":312,"modelSteps":[{"model":"stand-in","provider":"openai",` +
	`"isKfc":false,"step":1,"role":"step"}],"continuation":"none","time":1797997743074}`

// kimiPastContext is the turn end of a provider's 400 "exceeded model token
// limit" (overflow.stream.jsonl there): a failure, and no limit.
const kimiPastContext = `{"type":"turn.ended","agentId":"main","turnId":0,"reason":"failed","error":{"code":` +
	`"compaction.failed","message":"APIContextOverflowError: Invalid request: Your request exceeded model token ` +
	`limit: 262144 (requested: 300000)","name":"Error2","retryable":false},"durationMs":694,"time":1795324630271}`

// A KIMI CODE EXECUTOR RUN THAT MET A RATE LIMIT OR SPENT ITS QUOTA SITS ITS
// ENTRY OUT, read off the record's own turn end by the kimi-code profile's limit
// events (`in: record`), the line the text phases read off the same file. Only in
// a run that failed; a context failure, and a provider's that shares the used-up
// quota's code, are no limit.
//
// Mutation: drop either of the kimi-code profile's limit_events, or read an
// executor's terminal lines as no record — its case benches nothing; read the
// quota by its code — the 402 benches; have classifyEvents read the record for a
// run that answered — the last benches.
func TestAKimiRunThatMetARateLimitSitsItsEntryOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		line        string
		failed      bool
		wantBenched bool
	}{
		{name: "a rate limit", line: kimiRateLimited, failed: true, wantBenched: true},
		{name: "a used-up quota", line: kimiQuotaSpent, failed: true, wantBenched: true},
		{name: "another failure of the provider's", line: kimiRefused, failed: true},
		{name: "a conversation past its context", line: kimiPastContext, failed: true},
		{name: "a rate limit's line on a run that answered", line: kimiRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := shipped(t, "kimi-code", "kimi-for-coding")
			p.now = func() time.Time { return reportedAt }
			end := RunEnd{Error: "the run failed", Event: tc.line, Limits: tc.line, Failed: tc.failed}
			if got := p.RunEnded(t.Context(), end); got != tc.wantBenched {
				t.Fatalf("RunEnded = %v, want %v", got, tc.wantBenched)
			}
		})
	}
}
