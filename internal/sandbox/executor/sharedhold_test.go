package executor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// waitGo is a stand-in's line that keeps its run working until `$HOME/.go`
// stands, so a case ends each run in the order it means.
const waitGo = `while [ ! -e "$HOME/.go" ]; do sleep 0.05; done
`

// sharedHolder is a runner holding a home file through the shared hold: its
// stand-ins (cut by [cutOnce], kept working by [waitGo]), the home entry it
// holds, the person's own of it, and where a run holds its copy.
type sharedHolder struct {
	name     string
	runner   func() *executor.Runner
	standIns map[string]string
	entry    string
	own      string
	held     func(executor.Paths) string
}

var sharedHolders = []sharedHolder{
	{"kimi", executor.NewKimi, map[string]string{"kimi": kimiStandIns["kimi"],
		"node": "#!/bin/sh\n" + cutOnce + waitGo}, ".kimi-code/mcp.json",
		`{"mcpServers":{"home":{"command":"h"}}}`, executor.Paths.KimiHomeMCPConfig},
	{"grok", executor.NewGrok, map[string]string{"grok": "#!/bin/sh\ncase \"$1\" in --version) echo " +
		"'grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]'; exit 0;; inspect) exit 1;; esac\n" + cutOnce + waitGo},
		".grok/config.toml", "model = \"grok-4.6\"\n", executor.Paths.GrokConfigBox},
	{"muse", executor.NewMuse, map[string]string{"muse": "#!/bin/sh\ncase \"$1\" in --version) echo " +
		"'Muse Code 1.4.25 (1.4.25-R9361.1)'; exit 0;; exec) ;; *) exit 0;; esac\n" + cutOnce + waitGo},
		".config/muse/settings.json", `{"schema_version":1}`, executor.Paths.MuseHeldSettings},
}

// linked is two boxes of r whose homes link r's entry to one dotfiles file
// holding the person's own, and that file.
func (r sharedHolder) linked(t *testing.T) (string, [2]*executor.Runner, [2]sandbox.Sandbox) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "dotfiles", filepath.Base(r.entry))
	plantFile(t, target, r.own)
	var runners [2]*executor.Runner
	var boxes [2]sandbox.Sandbox
	for i := range boxes {
		runners[i], boxes[i] = standInBox(t, r.runner(), r.standIns)
		at := filepath.Join(boxes[i].Home(), r.entry)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
	}
	return target, runners, boxes
}

// TWO RUNS OF ONE HARNESS HOLDING ONE LINKED FILE KEEP THE PERSON'S OWN: for
// each runner holding a home file through the shared hold, two boxes whose
// homes link that file to one dotfiles copy run at once; whichever ends
// first, a run killed before its script put anything back (its box's next
// launch does), or a run whose held copy was lost (released without a
// restore), the file is the person's own once the last holder is gone, each
// link kept, nothing held or left beside it.
//
// Mutations, each red: drop a runner's put-back from its clear; restore on a
// lost record; restore on every end, not the last.
func TestTwoRunsOfOneHarnessHoldingOneLinkedFileKeepThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		for _, c := range []struct {
			name             string
			bEndsFirst, lost bool
			killed           int // 1 or 2: that run is cut as its harness starts; 0 none
		}{
			{name: "A ends first"},
			{name: "B ends first", bEndsFirst: true},
			{name: "A killed", killed: 1},
			{name: "B killed", killed: 2},
			{name: "A's held copy lost", lost: true},
		} {
			t.Run(r.name+", "+c.name, func(t *testing.T) {
				t.Parallel()
				target, runners, boxes := r.linked(t)
				var handles [2]sandbox.RunHandle
				home := func(i int, name string) string { return filepath.Join(boxes[i].Home(), name) }
				for i := range boxes {
					if c.killed == i+1 {
						plantFile(t, home(i, ".cut"), "")
					}
					var err error
					if handles[i], err = runners[i].Start(t.Context(), boxes[i], sandbox.RunRequest{Brief: "work"}); err != nil {
						t.Fatalf("run %d's launch: %v", i+1, err)
					}
					if c.killed == i+1 {
						awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "the cut run is stuck")
					}
				}
				if c.lost {
					held := r.held(executor.PathsFor(boxes[0]))
					if err := os.Remove(held); err != nil {
						t.Fatalf("run 1 holds no copy to lose (%v), so this case shows nothing", err)
					}
				}
				// THE RUNS' OWN SAVE, as a harness writes its settings as it works.
				const runs = "the runs' own\n"
				plantFile(t, target, runs)
				order := []int{0, 1}
				if c.bEndsFirst {
					order = []int{1, 0}
				}
				for n, i := range order {
					if c.killed == i+1 {
						continue
					}
					plantFile(t, home(i, ".go"), "")
					awaitOver(t, runners[i], boxes[i], handles[i], time.Minute, "the released run is stuck")
					if got := hostFile(t, target); n == 0 && c.killed == 0 && got != runs {
						t.Errorf("run %d's end left the file as %q while run %d still holds it, want it as the runs left it",
							i+1, got, order[1]+1)
					}
				}
				if c.killed != 0 {
					i := c.killed - 1
					if got := hostFile(t, target); got != runs {
						t.Errorf("the other run's end left the file as %q while the cut run %d still holds it, "+
							"want it as the runs left it", got, i+1)
					}
					plantFile(t, home(i, ".go"), "")
					if err := launched(t, runners[i], boxes[i]); err != nil {
						t.Fatalf("the cut run's box's next launch: %v", err)
					}
				}
				if got := hostFile(t, target); got != r.own {
					t.Errorf("once every holder ended the file holds %q, want the person's own %q", got, r.own)
				}
				for i := range boxes {
					if got, err := os.Readlink(home(i, r.entry)); err != nil || got != target {
						t.Errorf("box %d's %s leads to %q (%v), want its link kept", i+1, r.entry, got, err)
					}
					if _, err := os.Lstat(r.held(executor.PathsFor(boxes[i]))); !os.IsNotExist(err) {
						t.Errorf("box %d's held copy stands after its runs (%v)", i+1, err)
					}
				}
				entries, err := os.ReadDir(filepath.Dir(target))
				if err != nil {
					t.Fatal(err)
				}
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				if !slices.Equal(names, []string{filepath.Base(target)}) {
					t.Errorf("beside the file once every holder ended: %q", names)
				}
			})
		}
	}
}

// A SECOND RUN OVER ONE LINKED FILE STARTS FROM THE PERSON'S OWN: where a run
// in another box holds the file and has written its own servers into it, a
// run starting beside it writes its servers over the person's bytes as its
// hold answered them, never over the first run's, so it hands its harness
// none of the first run's servers.
//
// Mutation: merge a run's servers into the live file rather than the held
// bytes, and a case goes red.
func TestASecondRunOverOneLinkedFileStartsFromThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders[:2] {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			target, runners, boxes := r.linked(t)
			first, err := runners[0].Start(t.Context(), boxes[0], sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("the first run's launch: %v", err)
			}
			if !strings.Contains(hostFile(t, target), codexBridgeURL) {
				t.Fatalf("the first run wrote no server of its own into the file, so this case shows nothing:\n%s",
					hostFile(t, target))
			}
			second, err := runners[1].Start(t.Context(), boxes[1], sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("the second run's launch: %v", err)
			}
			if got := hostFile(t, target); strings.Contains(got, codexBridgeURL) {
				t.Errorf("the second run's file carries the first run's server:\n%s", got)
			}
			for i, h := range []sandbox.RunHandle{first, second} {
				plantFile(t, filepath.Join(boxes[i].Home(), ".go"), "")
				awaitOver(t, runners[i], boxes[i], h, time.Minute, "the released run is stuck")
			}
			if got := hostFile(t, target); got != r.own {
				t.Errorf("once both runs ended the file holds %q, want the person's own %q", got, r.own)
			}
		})
	}
}

// A CLEAR OF A RUN WHOSE RECORD IS LOST LEAVES THE OTHER RUN'S HELD BYTES: two
// boxes hold one linked file, the first run with servers of its own, cut
// before its script put anything back; its held copy is lost, and its box's
// next launch clears it while the second run still holds the file. Once the
// second run ends the file holds that run's held bytes (the person's own as
// the first holder took them), never the cut-off run's servers or config.
//
// Mutation: drop a runner's put-back from its clear, and its case goes red.
func TestAClearOfARunWhoseRecordIsLostLeavesTheOtherRunsHeldBytes(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			target, runners, boxes := r.linked(t)
			home := func(i int, name string) string { return filepath.Join(boxes[i].Home(), name) }
			plantFile(t, home(0, ".cut"), "")
			cut, err := runners[0].Start(t.Context(), boxes[0], sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("the first run's launch: %v", err)
			}
			awaitOver(t, runners[0], boxes[0], cut, time.Minute, "the cut run is stuck")
			second, err := runners[1].Start(t.Context(), boxes[1], sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("the second run's launch: %v", err)
			}
			held := hostFile(t, r.held(executor.PathsFor(boxes[1])))
			if held != r.own {
				t.Fatalf("the second run holds %q, want the person's own %q", held, r.own)
			}
			if err = os.Remove(r.held(executor.PathsFor(boxes[0]))); err != nil {
				t.Fatalf("the cut run holds no copy to lose (%v), so this case shows nothing", err)
			}
			plantFile(t, home(0, ".go"), "")
			if err = launched(t, runners[0], boxes[0]); err != nil {
				t.Fatalf("the cut run's box's next launch, whose clear finds its record lost: %v", err)
			}
			if got := hostFile(t, target); strings.Contains(got, codexBridgeURL) {
				t.Errorf("past the clear the file still carries the cut-off run's server:\n%s", got)
			}
			plantFile(t, home(1, ".go"), "")
			awaitOver(t, runners[1], boxes[1], second, time.Minute, "the released run is stuck")
			if got := hostFile(t, target); got != held {
				t.Errorf("once the second run ended the file holds %q, want its held bytes %q", got, held)
			}
		})
	}
}
