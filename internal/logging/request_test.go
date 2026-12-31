package logging

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// A LINE LOGGED BENEATH A BOUND REQUEST CARRIES ITS ID UNDER `request_id`, and
// the client's address under `remote`, beside a trace bound on the same
// context. Mutation: drop the request from attrsFor, and the first check fails.
func TestABoundRequestIDReachesTheLineUnderItsFixedName(t *testing.T) {
	buf, log := jsonSink(t, slog.LevelInfo)
	ctx := WithRequestID(WithTrace(context.Background(), goodTrace, goodSpan), "req-7f3a")

	log.InfoContext(ctx, "api_auth_failed", Remote("192.0.2.10"))

	line := lastLine(t, buf)
	if line["request_id"] != "req-7f3a" || line["remote"] != "192.0.2.10" || line["trace_id"] != goodTrace {
		t.Errorf("the line carries %v, want request_id, remote and trace_id", line)
	}
	if got := RequestIDFrom(ctx); got != "req-7f3a" {
		t.Errorf("RequestIDFrom = %q", got)
	}
}

// A READ THAT FAILED IS A WARNING unless whoever asked has gone. A deadline is no leaving: the
// store took too long, and that an operator hears of.
//
// Mutation: read ctx.Err() alone, and a store that never answers in time is heard of by nobody.
func TestAReadThatFailedIsAWarningUnlessWhoeverAskedHasGone(t *testing.T) {
	left, leave := context.WithCancel(context.Background())
	leave()
	late, end := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer end()
	for name, c := range map[string]struct {
		ctx         context.Context
		want, fault slog.Level
	}{
		"somebody waits": {context.Background(), slog.LevelWarn, slog.LevelError},
		"nobody does":    {left, slog.LevelDebug, slog.LevelDebug},
		"it took long":   {late, slog.LevelWarn, slog.LevelError},
	} {
		if got := UnreadLevel(c.ctx); got != c.want {
			t.Errorf("%s: logged at %s, want %s", name, got, c.want)
		}
		if got := UnreadFaultLevel(c.ctx); got != c.fault {
			t.Errorf("%s: a fault is logged at %s, want %s", name, got, c.fault)
		}
	}
}

// A REQUEST ID THAT IS NOT ONE TOKEN IS NEVER BOUND: it is the caller's
// header, and a newline in it would forge a line.
func TestARequestIDThatIsNotOneTokenNeverReachesALine(t *testing.T) {
	for _, id := range []string{"", "two words", "a\nlevel=ERROR msg=forged", "\x1b[31m",
		`quoted"id`, strings.Repeat("a", 129)} {
		buf, log := jsonSink(t, slog.LevelInfo)
		log.InfoContext(WithRequestID(context.Background(), id), "an_event")
		if got, present := lastLine(t, buf)["request_id"]; present {
			t.Errorf("%q reached the line as %v", id, got)
		}
	}
	if !ValidRequestID(strings.Repeat("a", 128)) || !ValidRequestID("0192f1a4-9b2d.k3f9+/=~_:") {
		t.Error("a token within the rule was refused")
	}
}
