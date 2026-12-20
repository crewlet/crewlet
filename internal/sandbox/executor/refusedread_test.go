//go:build unix

package executor_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RECORD OF WHAT A RUN SPENT THAT NO RETRY CAN READ LEAVES THE RUN CHARGED
// AND MARKED, NEVER LOST: whatever stands where the engine looks for a Qwen
// Code run's usage file, its chat file or the pointer to it, the collection
// answers, charges the best record it could read and names the one it could
// not; and a capped run whose requests were not counted is no success. A real
// local box, whose refusals these are.
//
// Mutation: answer any one refusal as an error, and its row fails to collect;
// read it as a file that is not there, and its row loses its reason.
func TestARunWhoseSpendRecordCannotBeReadIsChargedAndMarked(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	chat, stream := qwenChargeFixture(t, "compacted")
	_, whole, _, wholeOut := qwenLineSums(t, chat)
	_, streamed, _, streamedOut := qwenStreamSums(t, stream)

	pipe := func(t *testing.T, at string) {
		t.Helper()
		_ = os.Remove(at)
		if err := syscall.Mkfifo(at, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	directory := func(t *testing.T, at string) {
		t.Helper()
		_ = os.Remove(at)
		if err := os.Mkdir(at, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	usage := func(put func(*testing.T, string)) func(*testing.T, executor.Paths, string) {
		return func(t *testing.T, p executor.Paths, _ string) { put(t, p.QwenUsageRecord()) }
	}
	for _, c := range []struct {
		name string
		// put changes what the run left; chat is the host path of its chat file.
		put       func(t *testing.T, p executor.Paths, chat string)
		in, out   int
		why       types.SpendGapWhy
		uncounted bool
	}{
		{"no usage file", func(*testing.T, executor.Paths, string) {}, whole, wholeOut, types.SpendWhyUsageLineMissing, false},
		{"a pipe for the usage file", usage(pipe), whole, wholeOut, types.SpendWhyUsageTotalUnread, false},
		{"a directory for the usage file", usage(directory), whole, wholeOut, types.SpendWhyUsageTotalUnread, false},
		{"a link for the usage file", usage(func(t *testing.T, at string) { link(t, "/dev/null", at) }), whole, wholeOut,
			types.SpendWhyUsageTotalUnread, false},
		{"a directory for the launch's size", func(t *testing.T, p executor.Paths, _ string) {
			directory(t, p.QwenUsageBefore())
		}, whole, wholeOut, types.SpendWhyUsageTotalUnread, false},
		{"a pipe for the chat file", func(t *testing.T, _ executor.Paths, chat string) { pipe(t, chat) }, streamed,
			streamedOut, types.SpendWhyRecordRefused, true},
		{"a directory for the pointer", func(t *testing.T, p executor.Paths, _ string) {
			directory(t, p.CountRecord())
		}, streamed, streamedOut, types.SpendWhyRecordRefused, true},
		{"its directory moved out of the box", func(t *testing.T, p executor.Paths, _ string) {
			out := filepath.Join(t.TempDir(), "qwen")
			if err := os.Rename(p.QwenDir(), out); err != nil {
				t.Fatal(err)
			}
			link(t, out, p.QwenDir())
		}, streamed, streamedOut, types.SpendWhyRecordRefused, true},
		{"its directory a link to itself", func(t *testing.T, p executor.Paths, _ string) {
			if err := os.RemoveAll(p.QwenDir()); err != nil {
				t.Fatal(err)
			}
			link(t, p.QwenDir(), p.QwenDir())
		}, streamed, streamedOut, types.SpendWhyRecordRefused, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = box.Close(t.Context()) })
			p := executor.PathsFor(box)
			record := p.QwenDir() + "/projects/-home-user-workspace/chats/" + fixtureSession + ".jsonl"
			for path, content := range map[string]string{
				record:                               string(chat),
				p.CountRecord():                      record + "\n0\n",
				p.QwenUsageBefore():                  "0\n",
				p.Findings():                         "Outcome: succeeded",
				p.ExitCode():                         "0",
				executor.QwenCode{}.Output(p).Stdout: stream,
			} {
				if err := box.WriteFile(t.Context(), path, []byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			// The direct box's paths are the host's own.
			c.put(t, p, record)

			res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{TurnCap: 1000}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v; want the run collected without the record", err)
			}
			if res.InputTokens != c.in || res.OutputTokens != c.out {
				t.Errorf("charged %d in, %d out; want %d and %d", res.InputTokens, res.OutputTokens, c.in, c.out)
			}
			if res.SpendGap != types.SpendCut || res.SpendGapWhy != c.why {
				t.Errorf("marked %q (%q), want cut (%q)", res.SpendGap, res.SpendGapWhy, c.why)
			}
			if res.Success == c.uncounted {
				t.Errorf("success %v (%q), want %v: a cap whose requests were not counted was not held", res.Success,
					res.Error, !c.uncounted)
			}
		})
	}
}
