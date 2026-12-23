package executor_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A USED-UP PLAN THAT ENDS AN OPENCODE RUN SITS ITS ENTRY OUT. A whole run in a
// real box, its client printing a captured run's stream and exiting 1 as OpenCode
// does, read by the shipped profile as the engine reads an executor's ending
// (harness.Provider.EndedKind). The run's error is a sentence for a person, opened
// by the exit status, so only the event beside it says what the provider refused.
//
// Mutation: leave the event out of the result, and no case is recognised; hand the
// last one the refused request's class as a limit, and it is.
func TestAUsedUpPlanThatEndsAnOpenCodeRunSitsItsEntryOut(t *testing.T) {
	t.Parallel()
	p, err := harness.New(harness.Config{Key: "opencode", Model: "standin/stand-in", Harness: executor.OpenCodeName,
		StateDir: t.TempDir(), Timeout: time.Minute, MaxConcurrent: 1,
		Auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "key-placeholder"}})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	for name, tc := range map[string]struct {
		stream string
		want   llm.ErrorKind
		known  bool
	}{
		"a used-up quota":   {"testdata/opencode/2.6.7/quota.stream.jsonl", llm.KindRateLimit, true},
		"a refused request": {"testdata/opencode/2.3.2/ends/refused.stream.jsonl", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			printed, err := os.ReadFile(tc.stream)
			if err != nil {
				t.Fatal(err)
			}
			runner, b := openCodeBox(t, t.TempDir())
			answers := `else echo '{"type":"text","part":{"text":"done"}}'; fi`
			if !strings.Contains(fakeOpenCode, answers) {
				t.Fatal("the stand-in no longer answers as this case replaces")
			}
			standIn := strings.Replace(fakeOpenCode, `d="$FAKE_DIR"`,
				"d="+shellword.Quote(t.TempDir())+"\nFAKE_RUN_EXIT=1", 1)
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/opencode", strings.Replace(standIn, answers,
				"else printf %s "+shellword.Quote(string(printed))+"; fi", 1))
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "x"})
			if res.Success || !strings.HasPrefix(res.Error, "the harness exited with status 1") {
				t.Fatalf("the run ended %q (success %v), want the failure its exit status opens", res.Error, res.Success)
			}
			kind, known := p.EndedKind(harness.RunEnd{Answer: res.Text, Error: res.Error, Failed: !res.Success,
				Event: res.Event, Limits: res.Limits, NoLimit: res.NoLimitExit})
			if known != tc.known || kind != tc.want {
				t.Errorf("the ending is %v (classified %v), want %v (%v); its event %q", kind, known, tc.want, tc.known, res.Event)
			}
		})
	}
}
