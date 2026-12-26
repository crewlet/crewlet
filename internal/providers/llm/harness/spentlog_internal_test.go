package harness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// Antigravity CLI 1.6.4's own log lines, as measured against a stub answering each
// request with a spent day, a spent minute, and a 400 whose message quotes the
// day's quota id. 1.5.30 writes the first two alike.
const (
	agyLogStarts = "I1224 16:02:49.021816     740 server.go:4119] Starting language server process with pid 740"
	agyLogSpent  = "I1224 16:02:49.021816     740 machine_generate.go:599] Run: attempt 1 failed (Error 429, " +
		"Message: You exceeded your current quota., Status: RESOURCE_EXHAUSTED, Details: [map[@type:" +
		"type.googleapis.com/google.rpc.QuotaFailure violations:[map[quotaId:GenerateRequestsPerDayPerProjectPerModel " +
		"quotaMetric:generativelanguage.googleapis.com/generate_content_requests]]]]), retrying in 4s"
	agyLogQuotes = "E1224 16:02:34.137777     758 errorreport.go:271] agent executor error: generating and " +
		"executing: Error 400, Message: refused PerDayPerProjectPerModel, Status: INVALID_ARGUMENT, Details: []"
)

// fakeLogAndHold writes lines to the file --log-file names and stays up until it is
// stopped. An invocation not told of a file, such as a version probe, is left to
// whichever fake answers it.
func fakeLogAndHold(lines string) {
	i := slices.Index(os.Args, "--log-file")
	if i < 0 || i+1 >= len(os.Args) {
		return
	}
	if err := os.WriteFile(os.Args[i+1], []byte(lines+"\n"), 0o600); err != nil {
		os.Exit(4)
	}
	procgrouptest.Hold()
}

// loggingAgy is an antigravity-cli entry whose harness logs lines and answers nothing.
func loggingAgy(t *testing.T, timeout time.Duration, lines ...string) *Provider {
	t.Helper()
	return fakeAs(t, "antigravity-cli", fakeScript{}, func(c *Config) {
		c.Timeout = timeout
		c.Env["FAKE_LOG"] = strings.Join(lines, "\n")
	})
}

// A SPENT DAY ENDS THE CALL AT THE HARNESS'S FIRST WORD OF IT, and sits the entry
// out. agy goes on asking for minutes and says why in its log alone, so the call
// ran into its own timeout, which benches nothing, and so did every call after it.
//
// Mutation: drop the profile's limit_log, or the watch in run, and the call waits
// for its timeout; ask for the exit status first in either completion, and the
// engine's own signal is a server failure.
func TestASpentDayInTheHarnesssLogEndsTheCall(t *testing.T) {
	t.Parallel()
	for name, tools := range map[string]bool{"a text function": false, "a run with tools": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := loggingAgy(t, time.Minute, agyLogStarts, agyLogSpent)
			req := llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hello"}}}
			if tools {
				req = phase(newTestHost(t, "search"))
			}
			_, err := p.Complete(t.Context(), req)
			if llm.KindOf(err) != llm.KindRateLimit || !strings.Contains(err.Error(), "PerDayPerProjectPerModel") {
				t.Fatalf("err = %v (kind %v), want a spent plan in the harness's own words", err, llm.KindOf(err))
			}
			if p.SittingOut() == nil {
				t.Error("the entry does not sit out, so the next call asks again")
			}
		})
	}
}

// A LOG THAT SAYS IT IN OTHER WORDS ENDS NOTHING: the call goes to its own timeout,
// as one of a harness with no log does, and the entry stays in.
//
// Mutation: take any line that carries the marker for a refusal.
func TestALogInOtherWordsLeavesTheCallToItsTimeout(t *testing.T) {
	t.Parallel()
	p := loggingAgy(t, 3*time.Second, agyLogStarts, agyLogQuotes)
	_, err := ask(t, p, llm.Request{})
	if llm.KindOf(err) != llm.KindTimeout || p.SittingOut() != nil {
		t.Fatalf("err = %v (kind %v), sitting out %v, want the call's timeout alone",
			err, llm.KindOf(err), p.SittingOut())
	}
}

// ONLY THE HARNESS'S OWN REFUSED REQUEST SAYS THE PLAN IS SPENT: not a line that
// quotes the marker, or a whole refusal, in somebody else's words, and not the
// per-minute limit it retries to an answer.
//
// Mutation: drop the ^ of the profile's refusal, its error's status, or the marker.
func TestOnlyTheHarnesssOwnRefusalSaysThePlanIsSpent(t *testing.T) {
	t.Parallel()
	p, _ := harnessprofile.Builtin("antigravity-cli")
	l, _ := spentLogIn(p, t.TempDir())
	if l == nil {
		t.Fatal("the antigravity-cli profile reads no log")
	}
	_, refusal, _ := strings.Cut(agyLogSpent, "] ")
	for name, tc := range map[string]struct {
		line string
		want bool
	}{
		"a spent day":           {agyLogSpent, true},
		"a spent day on 1.5.30": {strings.Replace(agyLogSpent, "go:599", "go:598", 1), true},
		"a later attempt":       {strings.Replace(agyLogSpent, "attempt 1 ", "attempt 12 ", 1), true},
		"a spent minute":        {strings.Replace(agyLogSpent, "PerDay", "PerMinute", 1), false},
		"a 400 quoting the id":  {agyLogQuotes, false},
		"a 503 quoting the id":  {strings.Replace(agyLogSpent, "Error 429", "Error 503", 1), false},
		"a refusal quoted":      {"I1224 16:02:49.021816     740 session.go:310] the prompt: " + refusal, false},
		"a refusal, no prefix":  {refusal, false},
		"a whole line quoted":   {"the prompt: " + agyLogSpent, false},
		"nothing of it":         {agyLogStarts, false},
	} {
		if got := l.says(tc.line); got != tc.want {
			t.Errorf("%s: says %v, want %v", name, got, tc.want)
		}
	}
}

// A RUN IS ENDED BY ITS OWN LOG, ONCE: another call's, in a directory of its own, is
// never read, and a second refusal stops nothing twice.
//
// Mutation: name the file outside the call's directory, or stop at every refusal.
func TestARunIsEndedByItsOwnLogOnce(t *testing.T) {
	t.Parallel()
	p, _ := harnessprofile.Builtin("antigravity-cli")
	mine, args := spentLogIn(p, t.TempDir())
	other, _ := spentLogIn(p, t.TempDir())
	if want := []string{"--log-file", mine.path}; !slices.Equal(args, want) {
		t.Fatalf("the harness is told %q, want %q", args, want)
	}
	follow := func(lines string) (stops int, said *string) {
		// Counted on the reading's goroutine, which end waits for.
		line, end := mine.follow(func() { stops++ })
		writeFile(t, other.path, agyLogSpent+"\n")
		if lines != "" {
			writeFile(t, mine.path, lines)
		}
		end()
		return stops, line.Load()
	}
	if stops, said := follow(""); stops != 0 || said != nil {
		t.Errorf("another call's log stopped this one %d times", stops)
	}
	if stops, said := follow(agyLogStarts + "\n" + agyLogSpent + "\n" + agyLogSpent + "\n"); stops != 1 ||
		said == nil || *said != agyLogSpent {
		t.Errorf("stopped %d times, want once, on the refusal", stops)
	}
	if filepath.Dir(mine.path) == filepath.Dir(other.path) {
		t.Error("two calls share a log")
	}
}
