package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// savesOver is what a stand-in harness saves over its home file as it ends.
const savesOver = "the run's own"

// failsLate is a box whose start answers a failure: with the job never begun,
// or once its harness is at work, which it leaves running. pid is that job's.
type failsLate struct {
	homeBox

	t     *testing.T
	entry string
	began bool
	pid   *string
}

func (b failsLate) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	if !b.began {
		plantFile(b.t, filepath.Join(b.Home(), b.entry), savesOver)
		return "", errors.New("the box would not start the job")
	}
	pid, err := b.homeBox.StartBackground(ctx, cmd, opts)
	if err != nil {
		b.t.Fatalf("starting the job: %v", err)
	}
	*b.pid = pid
	waitForFile(b.t, filepath.Join(b.Home(), ".up"), "the harness to work")
	return "", errors.New("the box lost the job's exec once it began")
}

// A START THAT FAILS GIVES THE PERSON'S OWN BACK, for every harness holding a
// home file through the shared hold: at once where its job never began, and
// where one had, never under a harness still to write over it. Either way the
// person's own is there after the box's next clear, through the link they keep.
//
// Mutation: put nothing back where the start fails, or put back whatever the
// job took, and a harness's case goes red.
func TestAStartThatFailsGivesEveryHarnesssPersonTheirOwnBack(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		for _, began := range []bool{false, true} {
			t.Run(r.name+map[bool]string{false: ", its job never begun", true: ", its job begun"}[began], func(t *testing.T) {
				t.Parallel()
				working := r
				working.standIns = map[string]string{}
				for name, script := range r.standIns {
					working.standIns[name] = strings.Replace(script, waitGo, `: > "$HOME/.up"`+"\n"+waitGo+
						"printf '%s' \""+savesOver+"\" > \"$HOME/"+r.entry+"\"\n", 1)
				}
				target, runners, boxes := working.linked(t)
				runner, box, pid := runners[0], boxes[0], ""
				_, err := runner.Start(t.Context(), failsLate{homeBox: asHomeBox(box), t: t, entry: r.entry, began: began,
					pid: &pid}, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
				if err == nil || !strings.Contains(err.Error(), "the box ") {
					t.Fatalf("the start answered %v, want its failure", err)
				}
				if began {
					plantFile(t, filepath.Join(box.Home(), ".go"), "")
					awaitOver(t, runner, box, sandbox.RunHandle{CommandID: pid}, time.Minute, "the begun job is stuck")
				} else if got := hostFile(t, target); got != r.own {
					t.Errorf("after the failed start the file holds %q, want the person's own %q", got, r.own)
				}
				if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
					t.Fatalf("the box's next clear: %v", err)
				}
				if got := hostFile(t, target); got != r.own {
					t.Errorf("after the next clear the file holds %q, want the person's own %q", got, r.own)
				}
				if got, err := os.Readlink(filepath.Join(box.Home(), r.entry)); err != nil || got != target {
					t.Errorf("the home's %s leads to %q (%v), want its link kept", r.entry, got, err)
				}
			})
		}
	}
}

// lapses is a box in which, as the job starts, the hold its launch took has
// lapsed and another run has dropped it.
type lapses struct {
	homeBox

	t      *testing.T
	target string
}

func (b lapses) StartBackground(ctx context.Context, cmd string, opts sandbox.ExecOptions) (string, error) {
	entries, err := filepath.Glob(b.target + ".crewlet-*/*")
	if err != nil || len(entries) == 0 {
		b.t.Fatalf("beside the held file stands no entry (%v), so this case shows nothing", err)
	}
	for _, e := range entries {
		if err := os.Remove(e); err != nil {
			b.t.Fatal(err)
		}
	}
	return b.homeBox.StartBackground(ctx, cmd, opts)
}

// A RUN WHOSE HOLD LAPSED AS IT STARTED NEVER STARTS ITS HARNESS, whichever
// harness holds its home file through the shared hold: it would write over
// the person's own with nothing to put it back.
//
// Mutation: leave the check out of a run's prologue, and its harness starts.
func TestARunWhoseHoldLapsedNeverStartsItsHarness(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			working := r
			working.standIns = map[string]string{}
			for name, script := range r.standIns {
				working.standIns[name] = strings.Replace(script, waitGo, `: > "$HOME/.up"`+"\n", 1)
			}
			target, runners, boxes := working.linked(t)
			handle, err := runners[0].Start(t.Context(), lapses{homeBox: asHomeBox(boxes[0]), t: t, target: target},
				sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runners[0], boxes[0], handle, time.Minute, "the refused run is stuck")
			if _, err := os.Stat(filepath.Join(boxes[0].Home(), ".up")); !os.IsNotExist(err) {
				t.Errorf("the harness started over a file its run no longer held (%v)", err)
			}
			said := boxFile(t, boxes[0], executor.PathsFor(boxes[0]).Err())
			if !strings.Contains(said, "was no longer held for the run as it started") {
				t.Errorf("the refused run said %q, want that its hold lapsed", said)
			}
		})
	}
}
