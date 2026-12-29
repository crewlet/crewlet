package executor_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// waitGo is a stand-in's line that says at `$HOME/.up` that its harness is at
// work, and keeps it there until `$HOME/.go` stands, so a case ends each run in
// the order it means.
const waitGo = `: > "$HOME/.up"; while [ ! -e "$HOME/.go" ]; do sleep 0.05; done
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
// link kept, nothing held or left beside it but what the runs had left there,
// which reads as no settings.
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
				target, runners, boxes := r.watched().linked(t)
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
				// THE RUNS' OWN SAVE, as a harness writes its settings as it works,
				// so once each has started: its script writes them until then.
				for i := range boxes {
					if c.killed != i+1 {
						waitForFile(t, home(i, ".up"), fmt.Sprintf("run %d's harness to start", i+1))
					}
				}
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
				if len(names) != 2 || names[0] != filepath.Base(target) || !strings.HasPrefix(names[1], names[0]+".crewlet-kept-") ||
					hostFile(t, filepath.Join(filepath.Dir(target), names[1])) != runs {
					t.Errorf("beside the file once every holder ended: %q, want what the runs left kept, once", names)
				}
			})
		}
	}
}

// heldUp is a stand-in's line that keeps a run's script from going on until
// `$HOME/.start` stands, where `$HOME/.slow` names a file the script has made
// by then, saying at `$HOME/.asked` that it waits.
const heldUp = `if [ -e "$HOME/.slow" ] && [ -e "$(cat "$HOME/.slow")" ]; then : > "$HOME/.asked"; ` +
	`while [ ! -e "$HOME/.start" ]; do sleep 0.05; done; fi; `

// watched is r whose harness, as it starts, copies the held file as it reads
// it to `$HOME/.saw` before it says that it is up ([waitGo]), and whose
// stand-ins wait as [heldUp] at each of stops, a stand-in's text it goes before.
func (r sharedHolder) watched(stops ...string) sharedHolder {
	standIns := map[string]string{}
	for name, script := range r.standIns {
		for _, stop := range stops {
			script = strings.Replace(script, stop, stop+heldUp, 1)
		}
		standIns[name] = strings.Replace(script, waitGo,
			`cp "$HOME/`+r.entry+`" "$HOME/.saw"`+"\n"+waitGo, 1)
	}
	r.standIns = standIns
	return r
}

// secondBridge is loadsBridge for a second launch, told from it by its URL.
var secondBridge = map[string]sandbox.MCPServer{
	"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:9/mcp/second-placeholder", AlwaysLoaded: true}}

// A SECOND RUN OVER ONE LINKED FILE STARTS FROM THE PERSON'S OWN: where a run
// in another box holds the file and has written its own servers into it, a
// run starting beside it writes its servers over the person's bytes as its
// hold answered them, never over the first run's, so it hands its harness
// none of the first run's servers.
//
// Mutation: merge a run's servers into the live file rather than the held
// bytes, or leave the script's look at the file out for a run whose launch
// wrote nothing into it (Muse Code's), and a case goes red.
func TestASecondRunOverOneLinkedFileStartsFromThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			target, runners, boxes := r.watched().linked(t)
			home := func(i int, name string) string { return filepath.Join(boxes[i].Home(), name) }
			first, err := runners[0].Start(t.Context(), boxes[0], sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("the first run's launch: %v", err)
			}
			waitForFile(t, home(0, ".up"), "the first run's harness to start")
			if !strings.Contains(hostFile(t, target), codexBridgeURL) {
				t.Fatalf("the first run wrote no server of its own into the file, so this case shows nothing:\n%s",
					hostFile(t, target))
			}
			second, err := runners[1].Start(t.Context(), boxes[1], sandbox.RunRequest{Brief: "work"})
			if err != nil {
				t.Fatalf("the second run's launch: %v", err)
			}
			waitForFile(t, home(1, ".up"), "the second run's harness to start")
			if got := hostFile(t, home(1, ".saw")); strings.Contains(got, codexBridgeURL) {
				t.Errorf("the second run's harness started on a file with the first run's server:\n%s", got)
			}
			for i, h := range []sandbox.RunHandle{first, second} {
				plantFile(t, home(i, ".go"), "")
				awaitOver(t, runners[i], boxes[i], h, time.Minute, "the released run is stuck")
			}
			if got := hostFile(t, target); got != r.own {
				t.Errorf("once both runs ended the file holds %q, want the person's own %q", got, r.own)
			}
		})
	}
}

// A HARNESS STARTS ON ITS OWN LAUNCH'S SETTINGS where a second launch over the
// same linked file came before it started: for each runner whose launch writes
// a home file held through the shared hold, wherever its script was by then.
// Where its own cannot be written again the harness never starts, the run's
// end naming the file. The file is the person's own once both have ended.
//
// Mutation: leave out either look a script takes at the file, or the end of
// one that could not write it, and a case goes red.
func TestAHarnessStartsOnItsOwnLaunchsSettings(t *testing.T) {
	t.Parallel()
	const version = "--version) "
	// THE LAST THING A MUSE RUN'S SCRIPT DOES in the settings' directory before
	// its harness starts, its servers added.
	made := map[string]string{"mkdir": "#!/bin/sh\ncase \"$*\" in *.config/muse*) " + heldUp +
		";; esac\nPATH=/usr/bin:/bin exec mkdir \"$@\"\n"}
	for _, c := range []struct {
		name, runner, stop string
		beside             map[string]string
		blocked            bool
	}{
		{name: "kimi, at its release check", runner: "kimi", stop: version},
		{name: "grok, at its release check", runner: "grok", stop: version},
		{name: "grok, past its first look", runner: "grok", stop: "inspect) "},
		{name: "muse, at its release check", runner: "muse", stop: version},
		{name: "muse, its servers added", runner: "muse", beside: made},
		{name: "kimi, its own not written again", runner: "kimi", stop: version, blocked: true},
		{name: "grok, its own not written again", runner: "grok", stop: version, blocked: true},
		{name: "muse, its own not written again", runner: "muse", stop: version, blocked: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := sharedHolders[slices.IndexFunc(sharedHolders, func(r sharedHolder) bool { return r.name == c.runner })]
			var stops []string
			if c.stop != "" {
				stops = append(stops, c.stop)
			}
			working := r.watched(stops...)
			maps.Copy(working.standIns, c.beside)
			target, runners, boxes := working.linked(t)
			home := func(i int, name string) string { return filepath.Join(boxes[i].Home(), name) }
			plantFile(t, home(0, ".slow"), executor.PathsFor(boxes[0]).JobScript())
			first, err := runners[0].Start(t.Context(), boxes[0], sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("the first run's launch: %v", err)
			}
			waitForFile(t, home(0, ".asked"), "the first run's script to wait before its harness")
			second, err := runners[1].Start(t.Context(), boxes[1], sandbox.RunRequest{Brief: "work", MCPServers: secondBridge})
			if err != nil {
				t.Fatalf("the second run's launch: %v", err)
			}
			waitForFile(t, home(1, ".up"), "the second run's harness to start")
			own, others := codexBridgeURL, secondBridge["crewlet"].URL
			if got := hostFile(t, home(1, ".saw")); !strings.Contains(got, others) || strings.Contains(got, own) {
				t.Errorf("the second run's harness started on\n%s\nwant the settings its own launch wrote", got)
			}
			if c.blocked {
				if err = os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			plantFile(t, home(0, ".start"), "")
			if c.blocked {
				awaitOver(t, runners[0], boxes[0], first, time.Minute, "the run whose file cannot be written is stuck")
				if said := boxFile(t, boxes[0], executor.PathsFor(boxes[0]).Err()); !strings.Contains(said,
					home(0, r.entry)+" is no longer as this run's launch wrote it") {
					t.Errorf("the run ended without naming the file:\n%s", said)
				}
				if _, err := os.Stat(home(0, ".up")); !os.IsNotExist(err) {
					t.Errorf("its harness started on a file that is not its launch's (%v)", err)
				}
			} else {
				waitForFile(t, home(0, ".up"), "the first run's harness to start")
				if got := hostFile(t, home(0, ".saw")); !strings.Contains(got, own) || strings.Contains(got, others) {
					t.Errorf("the first run's harness started on\n%s\nwant the settings its own launch wrote", got)
				}
			}
			for i, h := range []sandbox.RunHandle{first, second} {
				plantFile(t, home(i, ".go"), "")
				awaitOver(t, runners[i], boxes[i], h, time.Minute, "the released run is stuck")
			}
			if c.blocked {
				// THE DIRECTORY STANDS WHERE THE HOME'S LINK LEADS, and the person's own
				// is held until it is out of the way.
				if err = os.Remove(target); err != nil {
					t.Fatalf("the directory did not stand once both runs ended: %v", err)
				}
				for i := range boxes {
					if _, err = runners[i].ClearArtifacts(t.Context(), boxes[i]); err != nil {
						t.Fatalf("box %d's next clear: %v", i+1, err)
					}
				}
			}
			if got := hostFile(t, target); got != r.own {
				t.Errorf("once both runs ended the file holds %q, want the person's own %q", got, r.own)
			}
		})
	}
}

// WHAT A RUN'S SCRIPT COPIES OF ITS SETTINGS IS THE BOX USER'S ALONE, AND GONE
// FROM A KEPT BOX: the settings hold the bridge's token, so the record of what
// the launch wrote, and the home's file written again from it after another
// run's end removed it, are closed to every other user, and neither the record
// nor the file outlasts the box's readying to be kept.
//
// Mutations, each red: make either copy under the box's umask; leave the
// record out of the runner's artifacts.
func TestWhatARunCopiesOfItsSettingsIsItsOwnersAloneAndGoneFromAKeptBox(t *testing.T) {
	t.Parallel()
	for _, r := range sharedHolders {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, r.runner(), r.watched("--version) ").standIns)
			p := executor.PathsFor(box)
			live, home := filepath.Join(box.Home(), r.entry), func(name string) string { return filepath.Join(box.Home(), name) }
			if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
				t.Fatal(err)
			}
			plantFile(t, home(".slow"), p.JobScript())
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", MCPServers: loadsBridge})
			if err != nil {
				t.Fatalf("the launch: %v", err)
			}
			waitForFile(t, home(".asked"), "the run's script to wait before its harness")
			copies := []string{p.LaunchedSettings()}
			if err = os.Remove(live); err == nil { // Muse's launch writes none here: its harness makes the file
				copies = append(copies, live)
			} else if !os.IsNotExist(err) || r.name != "muse" {
				t.Fatalf("the launch wrote no settings to remove: %v", err)
			}
			plantFile(t, home(".start"), "")
			waitForFile(t, home(".up"), "the run's harness to start")
			for _, at := range copies {
				if fi, err := os.Stat(at); err != nil || fi.Mode().Perm() != 0o600 {
					t.Errorf("as the harness starts %s is %v (%v), want a file of mode 0600", at, fi, err)
				} else if got := hostFile(t, at); !strings.Contains(got, codexBridgeURL) {
					t.Errorf("%s holds no server of the run's, so its mode shows nothing:\n%s", at, got)
				}
			}
			plantFile(t, home(".go"), "")
			awaitOver(t, runner, box, handle, time.Minute, "the released run is stuck")
			if err = runner.ForgetSessions(t.Context(), box); err != nil {
				t.Fatalf("readying the box to be kept: %v", err)
			}
			left, _ := filepath.Glob(p.LaunchedSettings() + "*")
			if _, err := os.Lstat(live); len(left) != 0 || !os.IsNotExist(err) {
				t.Errorf("the box is kept with %q and its settings file (%v), want neither", left, err)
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
