package executor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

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
				err := execOK(t.Context(), boxes[i], putBackHome(paths[i].CopilotSettings(), paths[i].CopilotHeldSettings(),
					sandbox.HomeLeftSettings), "putting back")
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
			errs[i] = execOK(t.Context(), boxes[i], putBackHome(live, h, sandbox.HomeLeftSettings), "putting back")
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

// A SHARED COPY NO HOLDER STANDS BESIDE IS NEVER THE PERSON'S: a hold killed
// after its copy and before its entry leaves one, and the person may edit the
// file since; the next hold copies the file afresh, and its put-back leaves
// the person's edit and nothing beside the file.
//
// Mutation: keep a copy no entry stands beside, and this goes red.
func TestASharedCopyNoHolderStandsBesideIsNeverThePersons(t *testing.T) {
	t.Parallel()
	const edited = `{"theme":"light"}`
	target := filepath.Join(t.TempDir(), "settings.json")
	putAt(t, target, edited)
	putAt(t, target+heldShared, `{"theme":"dark"}`)
	boxes, paths := linkedBoxes(t, 1, target, false)
	live, held := paths[0].CopilotSettings(), paths[0].CopilotHeldSettings()
	if err := execOK(t.Context(), boxes[0], holdHomeShell(live, held), "holding"); err != nil {
		t.Fatal(err)
	}
	if got := readAt(held); got != edited {
		t.Errorf("the run holds %q, want the person's file as it stands, %q", got, edited)
	}
	if err := writeHome(t.Context(), boxes[0], paths[0], live, []byte(`{"run":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := execOK(t.Context(), boxes[0], putBackHome(live, held, sandbox.HomeLeftSettings), "putting back"); err != nil {
		t.Fatal(err)
	}
	if got := readAt(target); got != edited {
		t.Errorf("after the put-back the file holds %q, want the person's %q", got, edited)
	}
	if left := sharedLeft(t, target); len(left) != 0 {
		t.Errorf("left beside the file: %q", left)
	}
}

// A LOST RECORD OF THE RUN'S KEEPS NO CLAIM ON A SHARED HOLD: where the run
// left its held copy, none marker, link record, target record or token record
// as no file, the put-back never reads it, finds the hold again from the live
// file and the box, and releases it as any end does: alone, the person's own
// back (or the file gone, the person having had none); beside another
// holder, only the run's entry gone, that holder's end writing the person's
// own back. Nothing of the hold is left, and a later run holds the person's
// file as it then stands.
//
// Mutations, each red: count a lost record of the run's as lost before the
// shared hold; find no target where its record is lost; find no entry where
// the token record is lost.
func TestALostRecordOfTheRunsKeepsNoClaimOnASharedHold(t *testing.T) {
	t.Parallel()
	const person, run, edited = `{"theme":"dark"}`, `{"run":1}`, `{"theme":"light"}`
	for _, lost := range []string{"", heldNone, heldLink, heldTarget, heldToken} {
		for _, other := range []bool{false, true} {
			name := map[string]string{"": "held copy", heldNone: "none marker", heldLink: "link record",
				heldTarget: "target record", heldToken: "token record"}[lost]
			t.Run(fmt.Sprintf("%s, beside another holder %v", name, other), func(t *testing.T) {
				t.Parallel()
				none := lost == heldNone
				target := filepath.Join(t.TempDir(), "settings.json")
				if !none {
					putAt(t, target, person)
				}
				// NONE THE PERSON HAS behind a linked directory: a link to no file
				// is held per run, aside ([heldLink]).
				boxes, paths := linkedBoxes(t, 3, target, none)
				hold := func(i int) {
					t.Helper()
					if err := execOK(t.Context(), boxes[i], holdHomeShell(paths[i].CopilotSettings(),
						paths[i].CopilotHeldSettings()), "holding"); err != nil {
						t.Fatal(err)
					}
				}
				back := func(i int) error {
					return execOK(t.Context(), boxes[i], putBackHome(paths[i].CopilotSettings(),
						paths[i].CopilotHeldSettings(), sandbox.HomeLeftSettings), "putting back")
				}
				hold(0)
				if other {
					hold(1)
				}
				putAt(t, target, run)
				record := paths[0].CopilotHeldSettings() + lost
				if err := os.Remove(record); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				leftDir(t, record)
				if err := back(0); err != nil {
					t.Fatalf("the run's put-back with its %s lost: %v", name, err)
				}
				for _, suffix := range []string{"", heldNone, heldLink, heldTarget, heldToken} {
					if _, err := os.Lstat(paths[0].CopilotHeldSettings() + suffix); err == nil {
						t.Errorf("the run's record %q is left after its put-back", suffix)
					}
				}
				if other {
					if got := readAt(target); got != run {
						t.Errorf("with another holder the file holds %q, want it as the runs left it", got)
					}
					if err := back(1); err != nil {
						t.Fatal(err)
					}
				}
				if got := readAt(target); none && got != "" || !none && got != person {
					t.Errorf("once every holder ended the file holds %q, want the person's own", got)
				}
				if left := sharedLeft(t, target); len(left) != 0 {
					t.Fatalf("left beside the file once every holder ended: %q", left)
				}
				putAt(t, target, edited)
				hold(2)
				if got := readAt(paths[2].CopilotHeldSettings()); got != edited {
					t.Errorf("a later run holds %q, want the person's file as it stands, %q", got, edited)
				}
			})
		}
	}
}

// A LOST SHARED COPY GIVES UP THE RUN'S HOLD: where the copy beside the file
// is no file, the run's own put-back fails naming the file and keeps its
// records; the clear releases the hold without restore, says what is left
// (homeLeftMark) and leaves the file as the run left it, its lock free.
// Beside another holder only the run's entry goes, and that holder's end
// says the same. Nothing of the hold is left, and a later run holds the
// person's file as it then stands.
//
// Mutations, each red: read a lost shared copy; release no hold at a lost
// record; release a hold another holder still has.
func TestALostSharedCopyGivesUpTheRunsHold(t *testing.T) {
	t.Parallel()
	const person, run, edited = `{"theme":"dark"}`, `{"run":1}`, `{"theme":"light"}`
	for _, other := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside another holder %v", other), func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			putAt(t, target, person)
			boxes, paths := linkedBoxes(t, 3, target, false)
			hold := func(i int) {
				t.Helper()
				if err := execOK(t.Context(), boxes[i], holdHomeShell(paths[i].CopilotSettings(),
					paths[i].CopilotHeldSettings()), "holding"); err != nil {
					t.Fatal(err)
				}
			}
			back := func(i int) string {
				return putBackHome(paths[i].CopilotSettings(), paths[i].CopilotHeldSettings(), sandbox.HomeLeftSettings)
			}
			cleared := func(i int) {
				t.Helper()
				res, err := boxes[i].Exec(t.Context(), "chl=1; "+back(i), sandbox.ExecOptions{})
				if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, homeLeftMark+string(sandbox.HomeLeftSettings)) {
					t.Errorf("run %d's clear answered %v, exit %d, %q %q; want what is left said", i+1, err,
						res.ExitCode, res.Stdout, res.Stderr)
				}
			}
			hold(0)
			if other {
				hold(1)
			}
			putAt(t, target, run)
			if err := os.Remove(target + heldShared); err != nil {
				t.Fatal(err)
			}
			leftDir(t, target+heldShared)
			err := execOK(t.Context(), boxes[0], back(0), "putting back")
			if err == nil || !strings.Contains(err.Error(), "crewlet: "+paths[0].CopilotSettings()+" was not") {
				t.Errorf("the run's put-back answered %v, want a failure naming the file", err)
			}
			if _, err := os.Lstat(paths[0].CopilotHeldSettings() + heldToken); err != nil {
				t.Errorf("the run's record of its hold is gone before the clear (%v)", err)
			}
			cleared(0)
			if _, err := os.Lstat(target + heldShared + ".lock"); err == nil {
				t.Error("the shared hold's lock is left taken")
			}
			entries, _ := filepath.Glob(target + heldShared + ".d/*")
			if other != (len(entries) == 1) || len(entries) > 1 {
				t.Errorf("after the clear the hold's entries are %q, want the other holder's alone: %v", entries, other)
			}
			if other {
				cleared(1)
			}
			if got := readAt(target); got != run {
				t.Errorf("after the clears the file holds %q, want it as the run left it, %q", got, run)
			}
			if left := sharedLeft(t, target); len(left) != 0 {
				t.Fatalf("left beside the file once every holder ended: %q", left)
			}
			putAt(t, target, edited)
			hold(2)
			if got := readAt(paths[2].CopilotHeldSettings()); got != edited {
				t.Errorf("a later run holds %q, want the person's file as it stands, %q", got, edited)
			}
		})
	}
}

// A HOLD RELEASED WITHOUT RESTORE LEAVES THE FILE AND THE HELD COPY: a
// set-aside keeps the copy, so the release only drops the run's entry, and
// the shared copy once it was the last; another holder's end still writes the
// person's own back. It runs any number of times.
//
// Mutation: restore at the release, or drop the shared copy another holder
// still has, and a row goes red.
func TestAHoldReleasedWithoutRestoreLeavesTheFileAndTheHeldCopy(t *testing.T) {
	t.Parallel()
	const person, run = `{"theme":"dark"}`, `{"run":1}`
	for _, other := range []bool{false, true} {
		t.Run(map[bool]string{false: "alone", true: "beside another holder"}[other], func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			putAt(t, target, person)
			boxes, paths := linkedBoxes(t, 2, target, false)
			for i := range map[bool]int{false: 1, true: 2}[other] {
				if err := execOK(t.Context(), boxes[i], holdHomeShell(paths[i].CopilotSettings(),
					paths[i].CopilotHeldSettings()), "holding"); err != nil {
					t.Fatal(err)
				}
			}
			putAt(t, target, run)
			held := paths[0].CopilotHeldSettings()
			release := releaseHomeHold(paths[0].CopilotSettings(), held)
			if err := execOK(t.Context(), boxes[0], release+" && "+release, "releasing"); err != nil {
				t.Fatal(err)
			}
			if got := readAt(target); got != run {
				t.Errorf("the release left the file holding %q, want it as the run left it, %q", got, run)
			}
			if got := readAt(held); got != person {
				t.Errorf("the release left the held copy %q, want the person's own %q kept", got, person)
			}
			for _, record := range []string{held + heldTarget, held + heldToken} {
				if _, err := os.Lstat(record); err == nil {
					t.Errorf("%s is left after the release", record)
				}
			}
			if other {
				if err := execOK(t.Context(), boxes[1], putBackHome(paths[1].CopilotSettings(),
					paths[1].CopilotHeldSettings(), sandbox.HomeLeftSettings), "putting back"); err != nil {
					t.Fatal(err)
				}
				if got := readAt(target); got != person {
					t.Errorf("the other holder's end left %q, want the person's own %q", got, person)
				}
			}
			if left := sharedLeft(t, target); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
		})
	}
}

// A HOLD WAITS OUT ANOTHER HOLD'S LOCK: another hold has the lock, has copied
// the person's own beside the file and not yet added its entry; a hold
// arriving then waits, and once that entry stands and the lock is free, it
// holds the person's own, never the file as a run left it, nor the copy taken
// for one a killed hold left. The box's `sleep` says when it first waits.
//
// Mutation: skip the lock, and this goes red.
func TestAHoldWaitsOutAnotherHoldsLock(t *testing.T) {
	t.Parallel()
	q := shellword.Quote
	const person, run = `{"theme":"dark"}`, `{"run":1}`
	target := filepath.Join(t.TempDir(), "settings.json")
	putAt(t, target, run)
	putAt(t, target+heldShared, person)
	putAt(t, target+heldShared+".lock", "")
	boxes, paths := linkedBoxes(t, 1, target, false)
	real, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	waits := filepath.Join(bin, "waits")
	if err = syscall.Mkfifo(waits, 0o600); err != nil {
		t.Fatal(err)
	}
	putAt(t, bin+"/sleep", "#!/bin/sh\n[ -e "+q(bin+"/said")+" ] || { : > "+q(bin+"/said")+"; echo > "+q(waits)+
		"; }\nexec "+q(real)+` "$@"`+"\n")
	if err = os.Chmod(bin+"/sleep", 0o700); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() {
		if f, err := os.Open(waits); err == nil {
			_ = f.Close()
		}
		close(waited)
	}()
	t.Cleanup(func() {
		if f, err := os.OpenFile(waits, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
	live, held := paths[0].CopilotSettings(), paths[0].CopilotHeldSettings()
	done := make(chan error, 1)
	go func() {
		done <- execOK(t.Context(), boxes[0], "PATH="+q(bin)+":$PATH; "+holdHomeShell(live, held), "holding")
	}()
	select {
	case <-waited:
		if err = os.MkdirAll(target+heldShared+".d", 0o700); err != nil {
			t.Fatal(err)
		}
		putAt(t, target+heldShared+".d/other", "")
		if err = os.Remove(target + heldShared + ".lock"); err != nil {
			t.Fatal(err)
		}
		err = <-done
	case err = <-done:
		t.Error("the hold ended without waiting for the lock another hold has")
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := readAt(held); got != person {
		t.Errorf("the hold holds %q, want the person's own %q", got, person)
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
					paths[0].CodexHomeConfig(), sandbox.HomeLeftSettings), "putting back"); err != nil {
					t.Fatal(err)
				}
			}
			if err := execOK(t.Context(), boxes[1], putBackHome(paths[1].CodexLiveConfig(),
				paths[1].CodexHomeConfig(), sandbox.HomeLeftSettings), "putting back"); err != nil {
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

// shellRun runs cmd under the shell argv names, from dir, answering what it
// printed.
func shellRun(ctx context.Context, argv []string, dir, cmd string) (string, error) {
	c := exec.CommandContext(ctx, argv[0], append(argv[1:], "-c", cmd)...) //nolint:gosec // the case's own shell
	c.Dir = dir
	out, err := c.Output()
	return string(out), err
}

// linkTo makes at a link to target, its directory made first.
func linkTo(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// WRITEHOME JUDGES A LINK AS THE HOME KEEPS IT: the home's file a link, a
// directory above it one, or the nearest that stands above a directory not
// yet made one (a linked ~/.config before ~/.config/muse exists) is written
// through it; a plain file, a directory not yet made under the home's own, and
// a home whose own path passes a link (a home under a linked /home) are the
// box's write, which keeps a file's mode.
//
// Mutation: judge a directory against itself rather than the home resolved,
// or judge only a directory that stands, and a case goes red.
func TestWriteHomeJudgesALinkAsTheHomeKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, root, home string) string
		through bool
	}{
		{"the file a link", func(t *testing.T, root, home string) string {
			putAt(t, root+"/dots/mcp.json", "{}")
			linkTo(t, root+"/dots/mcp.json", home+"/.kimi-code/mcp.json")
			return home + "/.kimi-code/mcp.json"
		}, true},
		{"its directory a link", func(t *testing.T, root, home string) string {
			leftDir(t, root+"/dots/kimi")
			linkTo(t, root+"/dots/kimi", home+"/.kimi-code")
			return home + "/.kimi-code/mcp.json"
		}, true},
		{"a directory not yet made under a link", func(t *testing.T, root, home string) string {
			leftDir(t, root+"/dots/config")
			linkTo(t, root+"/dots/config", home+"/.config")
			return home + "/.config/muse/settings.json"
		}, true},
		{"a plain file", func(t *testing.T, root, home string) string {
			putAt(t, home+"/.kimi-code/mcp.json", "{}")
			return home + "/.kimi-code/mcp.json"
		}, false},
		{"a directory not yet made", func(t *testing.T, root, home string) string {
			leftDir(t, home)
			return home + "/.config/muse/settings.json"
		}, false},
		{"a home through a link", func(t *testing.T, root, home string) string {
			putAt(t, home+"/.kimi-code/mcp.json", "{}")
			return home + "/.kimi-code/mcp.json"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					home := root + "/home"
					if tc.name == "a home through a link" {
						leftDir(t, root+"/real")
						linkTo(t, root+"/real", home)
					}
					live := tc.plant(t, root, home)
					box := sandbox.NewFakeSandbox("box-1")
					var verdict string
					box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
						if !strings.HasPrefix(cmd, "if [ -L ") {
							return sandbox.ExecResult{}, nil
						}
						out, err := shellRun(ctx, sh.argv, root, cmd)
						verdict = strings.TrimSpace(out)
						return sandbox.ExecResult{Stdout: out}, err
					}
					if err := writeHome(t.Context(), box, Paths{Home: home}, live, []byte("body")); err != nil {
						t.Fatalf("writeHome: %v", err)
					}
					if through := verdict == "link"; through != tc.through {
						t.Errorf("the look answered %q, want written through a link: %v", verdict, tc.through)
					}
				})
			}
		})
	}
}

// WRITEHOME MAKES NO FILE WHERE NONE OF THE HOME'S STOOD: Kimi Code's
// mcp.json kept as a link leading nowhere or to a directory, or a directory
// at it under a linked ~/.kimi-code, is refused with words, the link and what
// it leads to left as they were. Written, the file would outlive the run: a
// put-back finding nothing held removes the link and leaves the run's servers
// and dead bridge token where it pointed.
//
// Mutation: answer every link at the file "link", or skip the look at what
// stands under a linked directory, and a row goes red.
func TestWriteHomeMakesNoFileWhereNoneOfTheHomesStood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		plant  func(t *testing.T, root, live string)
		target string
	}{
		{"a link leading nowhere", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots")
			linkTo(t, root+"/dots/mcp.json", live)
		}, "/dots/mcp.json"},
		{"a link to a directory", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots/mcp.json")
			linkTo(t, root+"/dots/mcp.json", live)
		}, "/dots/mcp.json"},
		{"a directory under a linked directory", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots/kimi/mcp.json")
			linkTo(t, root+"/dots/kimi", filepath.Dir(live))
		}, "/dots/kimi/mcp.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					p := Paths{Home: root + "/home"}
					live := p.KimiMCPConfig()
					tc.plant(t, root, live)
					box := sandbox.NewFakeSandbox("box-1")
					box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
						out, err := shellRun(ctx, sh.argv, root, cmd)
						return sandbox.ExecResult{Stdout: out}, err
					}
					err := writeHome(t.Context(), box, p, live, []byte(`{"mcpServers":{"crewlet":{}}}`))
					if err == nil || !strings.Contains(err.Error(), "leads to no file") {
						t.Errorf("writeHome answered %v, want the link refused as leading to no file", err)
					}
					link := live
					if tc.name == "a directory under a linked directory" {
						link = filepath.Dir(live)
					}
					if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
						t.Errorf("the home's link at %s is gone (%v)", link, err)
					}
					if fi, err := os.Lstat(root + tc.target); err == nil && fi.Mode().IsRegular() {
						t.Errorf("writeHome made a file at %s, where the link leads", tc.target)
					}
				})
			}
		})
	}
}

// A PUT-BACK WRITES THROUGH A HOME FILE KEPT AS A LINK: Kimi Code's and Grok
// Build's put-backs at a run's end write the home's own copy into the file a
// dotfiles checkout links, never a plain file in the link's place.
//
// Mutation: move the held copy over the home's file again, and this goes red.
func TestAPutBackWritesThroughAHomeFileKeptAsALink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		live, held  func(Paths) string
		restore     func(Paths) string
		home, owned string
	}{
		{"kimi-code", Paths.KimiMCPConfig, Paths.KimiHomeMCPConfig, kimiRestoreMCP, `{"home":1}`, `{"run":1}`},
		{"grok", Paths.GrokConfig, Paths.GrokConfigBox, grokRestoreConfig, "home = 1\n", "run = 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					p := Paths{Home: root + "/home"}
					dots := root + "/dots/" + filepath.Base(tc.live(p))
					putAt(t, dots, tc.owned)
					linkTo(t, dots, tc.live(p))
					putAt(t, tc.held(p), tc.home)
					if out, err := shellRun(t.Context(), sh.argv, root, tc.restore(p)); err != nil {
						t.Fatalf("the put-back failed: %v (%s)", err, out)
					}
					if fi, err := os.Lstat(tc.live(p)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
						t.Errorf("the home's file is no longer its link (%v)", err)
					}
					if got := readAt(dots); got != tc.home {
						t.Errorf("the linked file holds %q, want the home's own %q", got, tc.home)
					}
				})
			}
		})
	}
}

// A HELD COPY SET ASIDE NEVER REPLACES ONE AN EARLIER CLEAR SET ASIDE: each
// goes to the first free of `<file>.crewlet-held`, `.1`, `.2`, past a
// directory standing at one, so the home's own as it was before the first
// loss stays.
//
// Mutation: move it over the first name again, and this goes red.
func TestAHeldCopySetAsideNeverReplacesAnEarlierOne(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			box := sandbox.NewFakeSandbox("box-1")
			box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
				out, err := shellRun(ctx, sh.argv, root, cmd)
				return sandbox.ExecResult{Stdout: out}, err
			}
			live, held := root+"/home/settings.json", root+"/work/held.json"
			leftDir(t, heldAside(live)+".1")
			for _, copy := range []string{"first", "second"} {
				putAt(t, held, copy)
				if err := setAside(t.Context(), box, held, live); err != nil {
					t.Fatalf("setAside: %v", err)
				}
			}
			if a, b := readAt(heldAside(live)), readAt(heldAside(live)+".2"); a != "first" || b != "second" {
				t.Errorf("the asides hold %q and %q, want the first kept and the second beside it", a, b)
			}
		})
	}
}
