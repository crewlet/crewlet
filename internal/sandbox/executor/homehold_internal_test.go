package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// TWO RUNS WRITING THROUGH LINKS TO ONE FILE DO NOT CLASH: each stages its
// copy beside the file under a name of its own, so neither moves the other's
// half-written copy over it, and none is left behind.
//
// Mutation, red: stage under one fixed name beside the file.
func TestTwoRunsWritingThroughLinksToOneFileDoNotClash(t *testing.T) {
	const beside = "/x/settings.json"
	if a, b := homeStagingName(beside), homeStagingName(beside); a == b ||
		!strings.HasPrefix(a, beside+".crewlet-part.") || !strings.HasPrefix(b, beside+".crewlet-part.") {
		t.Errorf("two writes to %s stage as %q and %q, want two names of their own beside it", beside, a, b)
	}
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	const runs = 8
	boxes, paths := linkedBoxes(t, runs, target, false)
	errs, bodies := make([]error, runs), map[string]bool{}
	var wg sync.WaitGroup
	for i := range runs {
		body := fmt.Sprintf(`{"run":%d}`, i)
		bodies[body] = true
		wg.Go(func() { errs[i] = writeHome(t.Context(), boxes[i], paths[i], paths[i].CopilotSettings(), []byte(body)) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("run %d's write through its link: %v", i, err)
		}
	}
	if raw, err := os.ReadFile(target); err != nil || !bodies[string(raw)] {
		t.Errorf("the shared file holds %q (%v), want one run's whole copy", raw, err)
	}
	if left, _ := filepath.Glob(target + ".crewlet-part*"); len(left) != 0 {
		t.Errorf("staged copies left beside the file: %q", left)
	}
}

// linkedBoxes is n direct boxes whose Copilot settings.json is a link to
// target, or, with dirs, whose Copilot home is a link to target's directory.
func linkedBoxes(t *testing.T, n int, target string, dirs bool) ([]sandbox.Sandbox, []Paths) {
	t.Helper()
	boxes, paths := make([]sandbox.Sandbox, n), make([]Paths, n)
	for i := range n {
		local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if boxes[i], err = local.Create(t.Context(), sandbox.Spec{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { boxes[i].Close(t.Context()) })
		paths[i] = PathsFor(boxes[i])
		if dirs {
			err = os.Symlink(filepath.Dir(target), paths[i].CopilotHome())
		} else if err = os.MkdirAll(paths[i].CopilotHome(), 0o700); err == nil {
			err = os.Symlink(target, paths[i].CopilotSettings())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return boxes, paths
}

// sharedLeft is what of a shared hold of target stands beside it.
func sharedLeft(t *testing.T, target string) []string {
	t.Helper()
	left, err := filepath.Glob(target + heldShared + "*")
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// TWO RUNS HOLDING ONE FILE KEEP THE PERSON'S OWN: whichever starts or ends
// first, each holds the person's bytes, never what the other run left there
// (emptied aside, or Copilot's save), and the file is the person's again once
// the last holder ends, through a link (a link still) or a linked directory,
// a file the home had none of gone again; a run killed holding it keeps it
// held until its box's next clear puts it back; nothing is left beside it.
//
// Mutations, each red: hold a copy of the file as it stands; put back on
// every end, not the last; never put back a shared hold; skip the lock.
func TestTwoRunsHoldingOneFileKeepThePersonsOwn(t *testing.T) {
	const person = "{\n  // mine\n  \"model\": \"gpt-5.2\"\n}\n"
	for _, tc := range []struct {
		name          string
		none, dirs    bool // the person has no file; the homes link the directory
		aside         bool // runs empty the file, else save their own into it
		bEndsFirst    bool
		killed        int // 1 or 2: that run never ends, its box's clear puts it back; 0 none
		wantHeldAfter bool
	}{
		{name: "saved, A ends first"},
		{name: "saved, B ends first", bEndsFirst: true},
		{name: "aside, A ends first", aside: true},
		{name: "aside, B ends first", aside: true, bEndsFirst: true},
		{name: "linked directory, no file, saved", none: true, dirs: true},
		{name: "linked directory, file, aside, B ends first", dirs: true, aside: true, bEndsFirst: true},
		{name: "A killed", killed: 1},
		{name: "B killed, aside", killed: 2, aside: true},
		{name: "A killed, B ends first", killed: 1, bEndsFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "settings.json")
			if !tc.none {
				if err := os.WriteFile(target, []byte(person), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			boxes, paths := linkedBoxes(t, 2, target, tc.dirs)
			// THE RUN'S WRITE, through whatever link leads there, as Copilot's own
			// save or the run's emptying lands.
			write := func(i int) {
				t.Helper()
				body := fmt.Appendf(nil, `{"experimental":true,"run":%d}`, i+1)
				if tc.aside {
					body = nil
				}
				if err := os.WriteFile(target, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			hold := func(i int) {
				t.Helper()
				live, held := paths[i].CopilotSettings(), paths[i].CopilotHeldSettings()
				if err := execOK(t.Context(), boxes[i], holdHomeShell(live, held), "holding"); err != nil {
					t.Fatalf("run %d's hold: %v", i+1, err)
				}
				raw, err := os.ReadFile(held)
				switch {
				case tc.none && err == nil:
					t.Errorf("run %d held %q of a file the person has none of", i+1, raw)
				case !tc.none && string(raw) != person:
					t.Errorf("run %d holds %q (%v), want the person's own %q", i+1, raw, err, person)
				}
				write(i)
			}
			end := func(i int) {
				t.Helper()
				err := execOK(t.Context(), boxes[i], putBackHome(paths[i].CopilotSettings(), paths[i].CopilotHeldSettings()),
					"putting back")
				if err != nil {
					t.Fatalf("run %d's put-back: %v", i+1, err)
				}
			}
			hold(0)
			hold(1)
			order := []int{0, 1}
			if tc.bEndsFirst {
				order = []int{1, 0}
			}
			for n, i := range order {
				if i+1 == tc.killed {
					continue
				}
				end(i)
				// THE OTHER RUN STILL RUNS, and writes again (Copilot saves as
				// it goes): its put-back is the one that gives the person's back.
				if other := order[1-n]; n == 0 && other+1 != tc.killed {
					write(other)
				}
			}
			if tc.killed != 0 {
				if len(sharedLeft(t, target)) == 0 {
					t.Error("the other run's end let go of a file a killed run still holds")
				}
				end(tc.killed - 1) // its box's next clear
			}
			raw, err := os.ReadFile(target)
			switch {
			case tc.none && err == nil:
				t.Errorf("the file the person had none of stands after both runs: %q", raw)
			case !tc.none && string(raw) != person:
				t.Errorf("after both runs the file holds %q (%v), want the person's own %q", raw, err, person)
			}
			if !tc.dirs {
				for i, p := range paths {
					if fi, err := os.Lstat(p.CopilotSettings()); err != nil || fi.Mode()&os.ModeSymlink == 0 {
						t.Errorf("run %d's home settings.json is no link after the runs (%v)", i+1, err)
					}
				}
			}
			if left := sharedLeft(t, target); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
			for i, p := range paths {
				if left, _ := filepath.Glob(p.CopilotHeldSettings() + "*"); len(left) != 0 {
					t.Errorf("run %d's held records stand after its put-back: %q", i+1, left)
				}
			}
		})
	}
}

// MANY RUNS HOLDING ONE FILE AT ONCE leave the person's own: holds and
// put-backs interleaved as the scheduler likes, each under the lock, a hold
// or put-back finding it taken waiting its turn, never failing.
//
// Mutations, each red: skip the lock; fail where the lock is taken.
func TestManyRunsHoldingOneFileAtOnceLeaveThePersonsOwn(t *testing.T) {
	const person = `{"theme":"dark"}`
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, []byte(person), 0o600); err != nil {
		t.Fatal(err)
	}
	const runs = 8
	boxes, paths := linkedBoxes(t, runs, target, false)
	errs, held := make([]error, runs), make([]string, runs)
	var wg sync.WaitGroup
	for i := range runs {
		wg.Go(func() {
			live, h := paths[i].CopilotSettings(), paths[i].CopilotHeldSettings()
			if errs[i] = execOK(t.Context(), boxes[i], holdHomeShell(live, h), "holding"); errs[i] != nil {
				return
			}
			raw, _ := os.ReadFile(h)
			held[i] = string(raw)
			if errs[i] = writeHome(t.Context(), boxes[i], paths[i], live, fmt.Appendf(nil, `{"run":%d}`, i)); errs[i] != nil {
				return
			}
			errs[i] = execOK(t.Context(), boxes[i], putBackHome(live, h), "putting back")
		})
	}
	wg.Wait()
	for i := range runs {
		if errs[i] != nil {
			t.Errorf("run %d: %v", i, errs[i])
		} else if held[i] != person {
			t.Errorf("run %d held %q, want the person's own %q", i, held[i], person)
		}
	}
	if raw, err := os.ReadFile(target); err != nil || string(raw) != person {
		t.Errorf("after every run the file holds %q (%v), want the person's own %q", raw, err, person)
	}
	if left := sharedLeft(t, target); len(left) != 0 {
		t.Errorf("left beside the file: %q", left)
	}
}

// A CODEX RUN READS THE PERSON'S OWN CONFIGURATION WHILE ANOTHER RUN HOLDS IT:
// two boxes' config.toml lead to one file another box's run holds and wrote
// its own into (its servers, its bridge token among them); the launch reads
// the person's, and one it refuses after holding (a configuration that does
// not read as TOML) gives its hold up at once, leaving the file as it was.
// Mutations, each red: read the file as it stands; keep a refused run's hold.
func TestACodexRunReadsThePersonsOwnConfigurationWhileAnotherRunHoldsIt(t *testing.T) {
	const person = "model = \"gpt-5.2\"\n"
	const written = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:1/mcp\"\n"
	for _, tc := range []struct {
		name, person string
		refused      bool
	}{{"read", person, false}, {"refused", "model = \n", true}} {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(target, []byte(tc.person), 0o600); err != nil {
				t.Fatal(err)
			}
			boxes, paths := make([]sandbox.Sandbox, 2), make([]Paths, 2)
			for i := range boxes {
				state, err := os.MkdirTemp("", "cx") //nolint:usetesting // a socket path's bound, as codexstandin_test.go
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(state) })
				local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
				if err != nil {
					t.Fatal(err)
				}
				if boxes[i], err = local.Create(t.Context(), sandbox.Spec{}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { boxes[i].Close(t.Context()) })
				paths[i] = PathsFor(boxes[i])
				if err = os.MkdirAll(paths[i].CodexHome(), 0o700); err == nil {
					err = os.Symlink(target, paths[i].CodexLiveConfig())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := execOK(t.Context(), boxes[1], holdHomeShell(paths[1].CodexLiveConfig(),
				paths[1].CodexHomeConfig()), "holding"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(written), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				_, err := (Codex{}).WriteConfig(t.Context(), boxes[0], sandbox.RunRequest{Brief: "x"}, Session{ID: "s"},
					paths[0])
				if err == nil || !strings.Contains(err.Error(), "does not read as TOML") {
					t.Fatalf("a launch on a configuration that does not read was not refused for it: %v", err)
				}
				if left, _ := filepath.Glob(paths[0].CodexHomeConfig() + "*"); len(left) != 0 {
					t.Errorf("the refused launch's hold stands after it: %q", left)
				}
			} else {
				home, err := codexHomeConfig(t.Context(), boxes[0], paths[0])
				if err != nil || home != tc.person {
					t.Errorf("the launch read %q (%v), want the person's own %q", home, err, tc.person)
				}
				if err = execOK(t.Context(), boxes[0], putBackHome(paths[0].CodexLiveConfig(),
					paths[0].CodexHomeConfig()), "putting back"); err != nil {
					t.Fatal(err)
				}
			}
			if err := execOK(t.Context(), boxes[1], putBackHome(paths[1].CodexLiveConfig(),
				paths[1].CodexHomeConfig()), "putting back"); err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(target); err != nil || string(raw) != tc.person {
				t.Errorf("once both runs ended the file holds %q (%v), want the person's own %q", raw, err, tc.person)
			}
			if left := sharedLeft(t, target); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
		})
	}
}
