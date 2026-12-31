package harness

import (
	"testing"
	"time"
)

// piRateLimited is the error a Pi 1.6.0 executor run's last request ended on
// after a 429 outlasted its retries, as the in-box runner collects it off the
// run's stream (internal/sandbox/executor's testdata/pi/1.6.0/ratelimit.stream.jsonl):
// the assistant message's `errorMessage`, measured against a stand-in model.
const piRateLimited = `429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of request ` +
	`tokens has exceeded your per-minute rate limit"}}`

// A PI EXECUTOR RUN THAT FAILED ON A RATE LIMIT SITS ITS ENTRY OUT, read off the
// provider's own error the run failed with.
//
// Mutation: drop the pi profile's rate_limit_error sentinel: this goes red.
func TestAPiRunThatFailedOnARateLimitSitsItsEntryOut(t *testing.T) {
	t.Parallel()
	p := shipped(t, "pi", "anthropic/claude-sonnet-4-5")
	p.now = func() time.Time { return reportedAt }
	if !p.RunEnded(t.Context(), RunEnd{Error: piRateLimited, Failed: true}) {
		t.Fatal("a run that failed on its provider's rate limit sat nothing out")
	}
}
