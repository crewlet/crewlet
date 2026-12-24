//go:build unix

package executor_test

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A PIECE THAT IS NOT A REGULAR FILE DEGRADES ONLY ITSELF, as one past the size
// cap does. A harness can make a pipe where its report goes, and a collection
// that answered that with an error would be retried until the run settled as
// lost, its spend uncharged and its record unpublished. So the piece is
// described for what it is, the run reads as not succeeded for that reason, and
// the rest, spend included, is still collected: a refused result file is read
// from the stream's last line, which the wrapper copies into it. A real local
// box, whose host open refuses a named pipe, covers every piece read.
//
// Mutation: answer the refusal as an error in any one reader, and its case
// fails the collection; skip the stream's line for a refused result file, and
// the result case loses the spend.
func TestAPieceThatIsNotARegularFileDegradesOnlyItself(t *testing.T) {
	t.Parallel()
	runner := executor.NewClaudeCode()
	resultLine := claudeRunStream[len(claudeRunStream)-1]
	for _, tc := range []struct {
		name string
		at   func(executor.Paths) string
		what string
	}{
		{"report", executor.Paths.Findings, "the report the harness wrote"},
		{"error stream", executor.Paths.Err, "the error stream"},
		{"exit status", executor.Paths.ExitCode, "its exit status"},
		// The spend is in both of the next two, so each case finds it in
		// the other: the stream's last line is what the result file holds.
		{"event stream", executor.Paths.Stream, "the event stream"},
		{"result", executor.Paths.Result, "the result its harness printed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatalf("NewLocal: %v", err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			t.Cleanup(func() { _ = box.Close(t.Context()) })
			p := executor.PathsFor(box)
			for path, content := range map[string]string{
				p.Stream():   strings.Join(claudeRunStream, "\n") + "\n",
				p.Result():   resultLine + "\n",
				p.Findings(): "Fixed the race.",
				p.Err():      "a warning",
				p.ExitCode(): "0",
				p.MeetTold(): toldOf("Which flag?"),
			} {
				if err := box.WriteFile(t.Context(), path, []byte(content)); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
			}
			// The direct box's paths are the host's own.
			target := tc.at(p)
			_ = os.Remove(target)
			if err := syscall.Mkfifo(target, 0o600); err != nil {
				t.Fatalf("mkfifo %s: %v", target, err)
			}

			type collected struct {
				res sandbox.Result
				err error
			}
			answered := make(chan collected, 1)
			go func() {
				res, err := runner.Collect(t.Context(), box, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
				answered <- collected{res, err}
			}()
			var got collected
			select {
			case got = <-answered:
			case <-time.After(10 * time.Second):
				t.Fatal("the collection has not answered in 10 s")
			}
			if got.err != nil {
				t.Fatalf("Collect: %v; want the refusal kept inside its piece", got.err)
			}
			res := got.res
			if res.Success {
				t.Error("a run one of whose pieces could not be read reads as a success")
			}
			if want := tc.what + " (" + target + ") is a named pipe, not a regular file"; !strings.Contains(res.Error, want) {
				t.Errorf("the failure = %q; want it to say %q", res.Error, want)
			}
			if !strings.HasPrefix(res.Transcript, "[heard 1 lead] Which flag?\n") {
				t.Errorf("the transcript opens %.200q; want what its brief told of a meet, whatever could not be read",
					res.Transcript)
			}
			// THE SPEND IS STILL CHARGED: what a collection answering an
			// error would lose with the record.
			if res.InputTokens != 30+2400+51200 || res.CostUSD != 0.1834 {
				t.Errorf("input %d, cost %v; want the run's spend still collected", res.InputTokens, res.CostUSD)
			}
			// AND A STREAM NOT READ IS NAMED, what it stated alone being lost.
			wantGap, wantWhy := types.SpendGap(""), types.SpendGapWhy("")
			if tc.name == "event stream" {
				wantGap, wantWhy = types.SpendCut, types.SpendWhyStreamRefused
			}
			if res.SpendGap != wantGap || res.SpendGapWhy != wantWhy {
				t.Errorf("the spend is marked %q (%q), want %q (%q)", res.SpendGap, res.SpendGapWhy, wantGap, wantWhy)
			}
		})
	}
}
