package harness

import (
	"testing"
	"time"
)

// copilotRateLimited is the session.error Copilot 1.0.129 ended a run on after a
// 429, as the in-box runner collects it off the run's stream
// (internal/sandbox/executor's testdata/copilot/1.0.129/ratelimit.stream.jsonl):
// measured against a stand-in model (BYOK), not GitHub's service.
const copilotRateLimited = `{"type":"session.error","data":{"originatingMessageId":` +
	`"c09a300e-7a83-470a-aa2c-e3a3338f109d","errorType":"rate_limit","providerErrorCode":"rate_limit_exceeded",` +
	`"providerErrorType":"rate_limit_exceeded","message":"Failed to get response from the AI model; retried 5 ` +
	`times (total retry wait time: 55.89 seconds) Last error: 429 Rate limit reached for requests",` +
	`"statusCode":429,"turnId":"0"},"id":"9b8dcb0d-8672-4194-a457-c5eeeb57e934",` +
	`"timestamp":"2026-12-19T22:23:02.829Z","parentId":"dcb7b6c8-ec2e-41c6-b6ff-b84e427a61f8"}`

// copilotPastContext is the session.error of a provider's 400 "prompt is too
// long" (refused-note.stream.jsonl there): a failure, and no limit.
const copilotPastContext = `{"type":"session.error","data":{"originatingMessageId":` +
	`"f6b7c38f-2a33-49dc-9e55-917c7bae29df","errorType":"context_limit","providerErrorCode":` +
	`"context_length_exceeded","providerErrorType":"invalid_request_error","message":"Failed to get response ` +
	`from the AI model; retried 5 times (total retry wait time: 5.00 seconds) Last error: 400 prompt is too ` +
	`long","statusCode":400,"turnId":"1"},"id":"c9678f67-9b58-4c96-9462-cb197d1d748e",` +
	`"timestamp":"2026-12-19T22:21:29.639Z","parentId":"a0559760-2691-4aba-b4f9-9f1f51a17f92"}`

// A COPILOT EXECUTOR RUN THAT MET A RATE LIMIT SITS ITS ENTRY OUT, read off the
// harness's own session.error by its errorType, which no sentinel matched
// ("Rate limit", "rate_limit"). Only in a run that failed, since the line is a
// file in the box; a context failure is no limit.
//
// Mutation: drop the copilot profile's limit_events, or read an executor's
// terminal lines as no record — the first case benches nothing; have
// classifyEvents read the record for a run that answered — the last benches.
func TestACopilotRunThatMetARateLimitSitsItsEntryOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		line        string
		failed      bool
		wantBenched bool
	}{
		{name: "a rate limit", line: copilotRateLimited, failed: true, wantBenched: true},
		{name: "a conversation past its context", line: copilotPastContext, failed: true},
		{name: "a rate limit's line on a run that answered", line: copilotRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := shipped(t, "copilot", "gpt-5.2")
			p.now = func() time.Time { return reportedAt }
			end := RunEnd{Error: "the run failed", Event: tc.line, Limits: tc.line, Failed: tc.failed}
			if got := p.RunEnded(t.Context(), end); got != tc.wantBenched {
				t.Fatalf("RunEnded = %v, want %v", got, tc.wantBenched)
			}
		})
	}
}
