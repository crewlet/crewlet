package executor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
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

// directBoxHere is a new direct box and its paths.
func directBoxHere(t *testing.T) (sandbox.Sandbox, Paths) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	return box, PathsFor(box)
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
// Mutations, each red: hold a copy of the file as it stands; restore on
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
				if err := execOK(t.Context(), boxes[i], holdHomeShell(live, held, PathsFor(boxes[i]).Box, ""), "holding"); err != nil {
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
				err := execOK(t.Context(), boxes[i], putBackHome(paths[i].CopilotSettings(), paths[i].CopilotHeldSettings(), paths[i].Box, ""), "putting back")
				if err != nil {
					t.Fatalf("run %d's put-back: %v", i+1, err)
				}
			}
			hold(0)
			hold(1)
			if _, err := os.Stat(target + heldShared + ".d"); err != nil {
				t.Errorf("no holders' directory stands beside the file while runs hold it (%v)", err)
			}
			order := []int{0, 1}
			if tc.bEndsFirst {
				order = []int{1, 0}
			}
			for n, i := range order {
				if i+1 == tc.killed {
					continue
				}
				before, beforeErr := os.ReadFile(target)
				end(i)
				// THE OTHER RUN STILL HOLDS IT, running or killed: this end
				// leaves the file as the runs left it.
				if after, afterErr := os.ReadFile(target); n == 0 &&
					(string(after) != string(before) || (beforeErr == nil) != (afterErr == nil)) {
					t.Errorf("run %d's end changed the file another run holds from %q to %q", i+1, before, after)
				}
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
			if _, err := os.Lstat(target + heldShared + ".d"); !os.IsNotExist(err) {
				t.Errorf("the holders' directory stands after the last holder left (%v)", err)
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
			if errs[i] = execOK(t.Context(), boxes[i], holdHomeShell(live, h, PathsFor(boxes[i]).Box, ""), "holding"); errs[i] != nil {
				return
			}
			raw, _ := os.ReadFile(h)
			held[i] = string(raw)
			if errs[i] = homeFiles(boxes[i]).WriteFile(t.Context(), live, fmt.Appendf(nil, `{"run":%d}`, i)); errs[i] != nil {
				return
			}
			errs[i] = execOK(t.Context(), boxes[i], putBackHome(live, h, PathsFor(boxes[i]).Box, ""), "putting back")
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
	if err := execOK(t.Context(), boxes[0], holdHomeShell(live, held, PathsFor(boxes[0]).Box, ""), "holding"); err != nil {
		t.Fatal(err)
	}
	if got := readAt(held); got != edited {
		t.Errorf("the run holds %q, want the person's file as it stands, %q", got, edited)
	}
	if err := homeFiles(boxes[0]).WriteFile(t.Context(), live, []byte(`{"run":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := execOK(t.Context(), boxes[0], putBackHome(live, held, PathsFor(boxes[0]).Box, ""), "putting back"); err != nil {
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
// left its held copy, none marker, target record or token record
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
	for _, lost := range []string{"", heldNone, heldTarget, heldToken} {
		for _, other := range []bool{false, true} {
			name := map[string]string{"": "held copy", heldNone: "none marker",
				heldTarget: "target record", heldToken: "token record"}[lost]
			t.Run(fmt.Sprintf("%s, beside another holder %v", name, other), func(t *testing.T) {
				t.Parallel()
				none := lost == heldNone
				target := filepath.Join(t.TempDir(), "settings.json")
				if !none {
					putAt(t, target, person)
				}
				// NONE THE PERSON HAS behind a linked directory: a link to no file is
				// held beside the link, not beside the file it names ([heldNone]).
				boxes, paths := linkedBoxes(t, 3, target, none)
				hold := func(i int) {
					t.Helper()
					if err := execOK(t.Context(), boxes[i], holdHomeShell(paths[i].CopilotSettings(),
						paths[i].CopilotHeldSettings(), paths[i].Box, ""), "holding"); err != nil {
						t.Fatal(err)
					}
				}
				back := func(i int) error {
					return execOK(t.Context(), boxes[i], putBackHome(paths[i].CopilotSettings(),
						paths[i].CopilotHeldSettings(), paths[i].Box, ""), "putting back")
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
				for _, suffix := range []string{"", heldNone, heldTarget, heldToken} {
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
					paths[i].CopilotHeldSettings(), paths[i].Box, ""), "holding"); err != nil {
					t.Fatal(err)
				}
			}
			back := func(i int) string {
				return putBackHome(paths[i].CopilotSettings(), paths[i].CopilotHeldSettings(), paths[i].Box, "")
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
			err := putBackOK(t.Context(), boxes[0], back(0), "putting back")
			if err == nil || !strings.Contains(err.Error(), paths[0].CopilotSettings()+" was not put back whole, ") {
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

// sharedBoxes is n direct boxes whose Copilot settings.json links to a new
// file holding person, with hold and back: box i's hold of it and its put-back
// (under the clear, chl set, where cleared), each run with PATH led by bin
// where bin is set (a stand-in uname or sleep).
type sharedBoxes struct {
	t      *testing.T
	target string
	boxes  []sandbox.Sandbox
	paths  []Paths
	bin    []string
}

func newSharedBoxes(t *testing.T, n int, person string) *sharedBoxes {
	t.Helper()
	target := filepath.Join(t.TempDir(), "settings.json")
	putAt(t, target, person)
	boxes, paths := linkedBoxes(t, n, target, false)
	return &sharedBoxes{t: t, target: target, boxes: boxes, paths: paths, bin: make([]string, n)}
}

func (s *sharedBoxes) run(i int, cmd, what string) error {
	if s.bin[i] != "" {
		cmd = "PATH=" + shellword.Quote(s.bin[i]) + `:"$PATH"; ` + cmd
	}
	return execOK(s.t.Context(), s.boxes[i], cmd, what)
}

func (s *sharedBoxes) hold(i int) {
	s.t.Helper()
	if err := s.run(i, holdHomeShell(s.paths[i].CopilotSettings(), s.paths[i].CopilotHeldSettings(), s.paths[i].Box, ""), "holding"); err != nil {
		s.t.Fatalf("run %d's hold: %v", i+1, err)
	}
}

func (s *sharedBoxes) back(i int, cleared bool) {
	s.t.Helper()
	cmd := putBackHome(s.paths[i].CopilotSettings(), s.paths[i].CopilotHeldSettings(), s.paths[i].Box, "")
	if cleared {
		cmd = "chl=1; " + cmd
	}
	if err := s.run(i, cmd, "putting back"); err != nil {
		s.t.Fatalf("run %d's put-back: %v", i+1, err)
	}
}

func (s *sharedBoxes) entries() []string {
	left, _ := filepath.Glob(s.target + heldShared + ".d/*")
	return left
}

// A HOLDER'S LEASE OUTLASTS ONE MISSED TOUCH AND ITS LOOP'S DRIFT: two
// refresh periods pass between touches where one is missed, and the loop's
// 60 sleeps of a second and its work run past each minute, so a lease of
// two periods drops a live holder; three leave a period's room.
//
// Mutation: a lease of two periods, and this goes red.
func TestAHoldersLeaseOutlastsOneMissedTouch(t *testing.T) {
	if heldLapseSeconds < 3*heldRefreshSeconds {
		t.Errorf("a holder's lease is %d s, refreshed every %d s: one missed touch and the loop's drift outlast it",
			heldLapseSeconds, heldRefreshSeconds)
	}
}

// A DEAD HOLDER NEVER KEEPS THE PERSON'S OWN FROM GOING BACK: a holder whose
// entry went untouched past the lease, on this host (its records gone) or
// another, is dropped by the next hold, which writes the person's own back
// and holds it; its end leaves the person's own, nothing beside it. One
// within the lease, whatever host its entry names (this host's name on
// another machine included), or whose time no stat reads (said on the error
// stream), still holds the file; a BSD's stat (no -c) reads it too.
//
// Mutations, each red: keep every other holder; take a holder whose records
// are gone, or naming this host, as dead at once; never let a lease lapse;
// let every lease lapse; take an unread entry as dead; read no BSD's time.
func TestADeadHolderNeverKeepsThePersonsOwnFromGoingBack(t *testing.T) {
	t.Parallel()
	const person, run = `{"theme":"dark"}`, `{"run":1}`
	past, within := (heldLapseSeconds+60)*time.Second, (heldLapseSeconds-60)*time.Second
	for _, tc := range []struct {
		name string
		// here: a holder on this host whose records went, else an entry of host
		// (or this host's own name, where named) out of sight; its age.
		here, named, unread, bsd bool
		age                      time.Duration
		live                     bool
	}{
		{name: "on this host, its records gone, past the lease", here: true, age: past},
		{name: "on this host, its records gone, within the lease", here: true, age: within, live: true},
		{name: "on another host, past the lease", age: past},
		{name: "on another host, within the lease", age: within, live: true},
		{name: "on another machine of this host's name, within the lease", named: true, age: within, live: true},
		{name: "on another machine of this host's name, past the lease", named: true, age: past},
		{name: "its time unread, past the lease", here: true, unread: true, age: past, live: true},
		{name: "its time read by a BSD's stat, past the lease", here: true, bsd: true, age: past},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSharedBoxes(t, 2, person)
			k := s.target + heldShared
			// THIS HOST'S NAME, the same for both boxes, which a holder of another
			// machine may share.
			s.bin[1] = t.TempDir()
			s.bin[0] = s.bin[1]
			writeHostProgram(t, s.bin[1]+"/uname", []byte("#!/bin/sh\necho shared.example\n"), 0o700)
			if tc.unread {
				writeHostProgram(t, s.bin[1]+"/stat", []byte("#!/bin/sh\nexit 1\n"), 0o700)
			}
			// A BSD'S STAT, which takes no -c and answers -f %m.
			if tc.bsd {
				gnu, err := exec.LookPath("stat")
				if err != nil {
					t.Fatal(err)
				}
				writeHostProgram(t, s.bin[1]+"/stat", []byte("#!/bin/sh\n[ \"$1\" = -f ] && [ \"$2\" = %m ] || exit 1\nexec "+
					shellword.Quote(gnu)+" -c %Y \"$4\"\n"), 0o700)
			}
			entry := k + ".d/0123456789abcdef01234567"
			if tc.here {
				s.hold(0)
				for _, record := range []string{"", heldTarget, heldToken} {
					if err := os.Remove(s.paths[0].CopilotHeldSettings() + record); err != nil {
						t.Fatal(err)
					}
				}
				entry = s.entries()[0]
			} else {
				host := "elsewhere.invalid"
				if tc.named {
					host = "shared.example"
				}
				putAt(t, k, person)
				putAt(t, entry, host+"\n/nowhere/.crewlet/held\n")
			}
			then := time.Now().Add(-tc.age)
			if err := os.Chtimes(entry, then, then); err != nil {
				t.Fatal(err)
			}
			putAt(t, s.target, run)
			cmd := "PATH=" + shellword.Quote(s.bin[1]) + `:"$PATH"; ` +
				holdHomeShell(s.paths[1].CopilotSettings(), s.paths[1].CopilotHeldSettings(), s.paths[1].Box, "")
			res, err := s.boxes[1].Exec(t.Context(), cmd, sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("the run's hold: %v, exit %d: %s", err, res.ExitCode, res.Stderr)
			}
			if said := strings.Contains(res.Stderr, "is kept as live"); said != tc.unread {
				t.Errorf("the hold said an unread entry is kept: %v, want %v (%q)", said, tc.unread, res.Stderr)
			}
			if got := readAt(s.paths[1].CopilotHeldSettings()); got != person {
				t.Errorf("the run holds %q, want the person's own %q", got, person)
			}
			want := person
			if tc.live {
				want = run
			}
			if got := readAt(s.target); got != want {
				t.Errorf("after the hold the file holds %q, want %q", got, want)
			}
			putAt(t, s.target, `{"run":2}`)
			s.back(1, false)
			if tc.live {
				if got := readAt(s.target); got != `{"run":2}` {
					t.Errorf("beside a live holder the run's end left %q, want the file as the runs left it", got)
				}
				if left := s.entries(); len(left) != 1 {
					t.Errorf("beside a live holder the entries left are %q, want that holder's alone", left)
				}
				return
			}
			if got := readAt(s.target); got != person {
				t.Errorf("the run's end left %q, want the person's own %q", got, person)
			}
			if left := sharedLeft(t, s.target); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
		})
	}
}

// A PUT-BACK WHOSE RECORDS WERE DELETED NEVER WRITES OVER ANOTHER HOLDER: a
// run whose box lost its target and token records, its held copy kept or
// not, finds the shared hold from the live file, at its script's end or its
// box's next clear; while another run holds the file it writes nothing over
// it and only its own entry goes, and that run's end gives the person's own
// back, nothing left beside it.
//
// Mutation: look for a shared hold only through the run's records, and this
// goes red.
func TestAPutBackWhoseRecordsWereDeletedNeverWritesOverAnotherHolder(t *testing.T) {
	t.Parallel()
	const person, run = `{"theme":"dark"}`, `{"run":2}`
	for _, held := range []bool{true, false} {
		for _, cleared := range []bool{false, true} {
			t.Run(fmt.Sprintf("held copy kept %v, cleared %v", held, cleared), func(t *testing.T) {
				t.Parallel()
				s := newSharedBoxes(t, 2, person)
				s.hold(0)
				s.hold(1)
				deleted := []string{heldTarget, heldToken}
				if !held {
					deleted = append(deleted, "")
				}
				for _, record := range deleted {
					if err := os.Remove(s.paths[0].CopilotHeldSettings() + record); err != nil {
						t.Fatal(err)
					}
				}
				putAt(t, s.target, run)
				s.back(0, cleared)
				if got := readAt(s.target); got != run {
					t.Errorf("the put-back wrote %q over the file another run holds, want it as that run left it", got)
				}
				if left, _ := filepath.Glob(s.paths[0].CopilotHeldSettings() + "*"); len(left) != 0 {
					t.Errorf("the run's records stand after its put-back: %q", left)
				}
				if left := s.entries(); len(left) != 1 {
					t.Errorf("after the put-back the entries are %q, want the other holder's alone", left)
				}
				s.back(1, false)
				if got := readAt(s.target); got != person {
					t.Errorf("the other holder's end left %q, want the person's own %q", got, person)
				}
				if left := sharedLeft(t, s.target); len(left) != 0 {
					t.Errorf("left beside the file: %q", left)
				}
			})
		}
	}
}

// posixCksum is POSIX cksum's CRC of b, as `cksum` prints it.
func posixCksum(b []byte) uint32 {
	var crc uint32
	add := func(c byte) {
		crc ^= uint32(c) << 24
		for range 8 {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	for _, c := range b {
		add(c)
	}
	for n := len(b); n > 0; n >>= 8 {
		add(byte(n))
	}
	return ^crc
}

// collidingHosts is a host name for each of two boxes holding at held0 and
// held1 under which `printf '%s %s' host held | cksum` prints the same: a
// name a hash of the host and held path would give both holders' entries.
func collidingHosts(t *testing.T, held0, held1 string) (string, string) {
	t.Helper()
	// Letters and digits in every place: CRC is linear, so names varying in a
	// few digits alone span too few of its 32 bits to meet.
	pad0, pad1 := max(0, len(held1)-len(held0)), max(0, len(held0)-len(held1))
	name := func(side, i, pad int) string {
		const chars = "0123456789abcdefghijklmnopqrstuvwxyz"
		b := []byte(fmt.Sprintf("h%d-", side))
		for n, x := 0, uint64(i)*0x9e3779b97f4a7c15; n < 10+pad; n, x = n+1, x/uint64(len(chars)) {
			b = append(b, chars[x%uint64(len(chars))])
		}
		return string(b)
	}
	seen := make(map[uint32]int, 1<<16)
	for i := range 1 << 16 {
		seen[posixCksum([]byte(name(0, i, pad0)+" "+held0))] = i
	}
	for i := range 1 << 22 {
		if j, ok := seen[posixCksum([]byte(name(1, i, pad1)+" "+held1))]; ok {
			return name(0, j, pad0), name(1, i, pad1)
		}
	}
	t.Fatal("no two host names found whose hashed entries collide")
	return "", ""
}

// TWO HOLDERS WHOSE HASHED NAMES WOULD COLLIDE KEEP AN ENTRY EACH: under host
// names whose `cksum` of host and held path agree, each holder's entry is its
// own token's, so the first to end leaves the file to the other, a holder on
// another host within its lease, and the other's end gives the person's own
// back.
//
// Mutation: name the entry by the cksum of host and held path, and this goes
// red.
func TestTwoHoldersWhoseHashedNamesWouldCollideKeepAnEntryEach(t *testing.T) {
	t.Parallel()
	const person, run = `{"theme":"dark"}`, `{"run":1}`
	s := newSharedBoxes(t, 2, person)
	hosts := [2]string{}
	hosts[0], hosts[1] = collidingHosts(t, s.paths[0].CopilotHeldSettings(), s.paths[1].CopilotHeldSettings())
	for i := range 2 {
		s.bin[i] = t.TempDir()
		writeHostProgram(t, s.bin[i]+"/uname", []byte("#!/bin/sh\necho "+hosts[i]+"\n"), 0o700)
	}
	s.hold(0)
	s.hold(1)
	if left := s.entries(); len(left) != 2 {
		t.Fatalf("two holders made the entries %q, want one each", left)
	}
	putAt(t, s.target, run)
	s.back(0, false)
	if got := readAt(s.target); got != run {
		t.Errorf("the first holder's end left %q while the other holds it, want it as the runs left it", got)
	}
	s.back(1, false)
	if got := readAt(s.target); got != person {
		t.Errorf("the last holder's end left %q, want the person's own %q", got, person)
	}
}

// AN ENTRY'S AGE IS READ OFF THE CLOCK'S LAST DIGITS, EXACTLY: the seconds
// between an entry's time and now, across a carry into the digits above the
// last six either way (10⁶ + 30 s is that, past the lease, never 30), and
// past any lease for upper digits further apart, so a holder long dead never
// reads as just refreshed. Where either is not read it is none, so nobody is
// counted dead for want of a clock.
//
// Mutations, each red: take readings whose upper digits differ by more than a
// carry as a carry apart; read the age off the last six digits alone; count what
// is not read as long past.
func TestAnEntrysAgeIsReadOffTheClocksLastDigits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ now, at, want string }{
		{"1800000100", "1800000000", "100"}, {"1800000005", "1799999990", "15"},
		{"1799999990", "1800000005", "-15"}, {"1800000000", "1797999999", "9999999"},
		{"1800000030", "1799000000", "1000030"}, {"1800000010", "1799999990", "20"},
		{"1800000000", "1798000001", "9999999"}, {"1800000000", "", "0"}, {"1800000000", "12a", "0"}, {"", "1800000000", "0"},
	} {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", `hrw=$1 hra=$2; `+heldAge+`; echo "$hrg"`, "sh",
			tc.now, tc.at).Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != tc.want {
			t.Errorf("an entry of %q read at %q is %q old (%v), want %q", tc.at, tc.now, got, err, tc.want)
		}
	}
}

// A HOLDER WHOSE ENTRY LAPSED WRITES NOTHING BACK: a box paused past the
// lease, its entry dropped by a holder on another host, which may have put
// the person's own back since, at its end (or its box's clear) changes
// nothing beside the file nor the file, says so, and leaves no record:
// whether another holder still holds it, the one that dropped it has since
// died, or the shared hold has gone with its last holder.
//
// Mutations, each red: release as if the entry stood; say nothing where the
// shared hold has gone.
func TestAHolderWhoseEntryLapsedWritesNothingBack(t *testing.T) {
	t.Parallel()
	const person, run = `{"theme":"dark"}`, `{"run":2}`
	for _, tc := range []struct {
		name        string
		droppedDied bool // the other holder, on another host, has since gone quiet
		sharedGone  bool // the shared hold went with its last holder
		clear       bool
	}{
		{name: "another holder still holds it"},
		{name: "the one that dropped it has died", droppedDied: true},
		{name: "the one that dropped it has died, at the clear", droppedDied: true, clear: true},
		{name: "the shared hold is gone, the file older than the run", sharedGone: true},
		{name: "the shared hold is gone, the file newer than the run", sharedGone: true, clear: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			putAt(t, target, person)
			boxes, paths := linkedBoxes(t, 2, target, false)
			for i := range boxes {
				if err := execOK(t.Context(), boxes[i], holdHomeShell(paths[i].CopilotSettings(),
					paths[i].CopilotHeldSettings(), paths[i].Box, ""), "holding"); err != nil {
					t.Fatal(err)
				}
			}
			entry := func(i int) string {
				return target + heldShared + ".d/" + readAt(paths[i].CopilotHeldSettings()+heldToken)
			}
			other := entry(1)
			if err := os.Remove(entry(0)); err != nil {
				t.Fatal(err)
			}
			if tc.droppedDied {
				putAt(t, other, "elsewhere.example.com\n/home/crewlet/.copilot/settings.json\n")
				then := time.Now().Add(-time.Hour)
				if err := os.Chtimes(other, then, then); err != nil {
					t.Fatal(err)
				}
			}
			if tc.sharedGone {
				for _, f := range []string{target + heldShared, target + heldShared + ".d"} {
					if err := os.RemoveAll(f); err != nil {
						t.Fatal(err)
					}
				}
			}
			putAt(t, target, run)
			cmd := putBackHome(paths[0].CopilotSettings(), paths[0].CopilotHeldSettings(), paths[0].Box, "")
			if tc.clear {
				cmd = "che=1 chl=1; " + cmd
				then := time.Now().Add(5 * time.Second)
				if err := os.Chtimes(target, then, then); err != nil {
					t.Fatal(err)
				}
			}
			res, err := boxes[0].Exec(t.Context(), cmd, sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("the put-back: %v, exit %d: %s", err, res.ExitCode, res.Stderr)
			}
			// WITH NO HOLD LEFT the file goes by the run's last sign of life: what it wrote is
			// set aside for the person's own, and what came later stays, theirs set aside.
			stands, aside := run, ""
			switch {
			case tc.sharedGone && tc.clear:
				aside = person
			case tc.sharedGone:
				stands, aside = person, run
			}
			if got, kept := readAt(target), readAt(target+heldAside); got != stands || kept != aside {
				t.Errorf("after the lapsed holder's put-back the file holds %q and %q is set aside, want %q and %q", got, kept, stands, aside)
			}
			if !strings.Contains(res.Stderr, "no longer held by the run") {
				t.Errorf("the put-back said nothing of its lapsed hold: %q", res.Stderr)
			}
			if !tc.sharedGone {
				if got := readAt(target + heldShared); got != person {
					t.Errorf("the shared copy holds %q, want it left the person's own %q", got, person)
				}
				if _, err := os.Lstat(other); err != nil {
					t.Errorf("the other holder's entry went with the lapsed one's put-back (%v)", err)
				}
			}
			if left, _ := filepath.Glob(paths[0].CopilotHeldSettings() + "*"); len(left) != 0 {
				t.Errorf("the lapsed holder's records stand after its put-back: %q", left)
			}
		})
	}
}

// A HOLD REFRESHER LIVES NO LONGER THAN ITS RUN: it holds none of the
// script's streams, and once the script has ended it goes, its mark with it;
// one whose script's id still answers (a script stuck past its job's stop, or
// an id reused) is ended by the next job's clear, before the put-backs.
//
// Mutations, each red: look for no script; hand it the script's streams;
// leave it out of the clear.
func TestAHoldRefresherLivesNoLongerThanItsRun(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "settings.json")
	putAt(t, target, `{"theme":"dark"}`)
	boxes, paths := linkedBoxes(t, 1, target, false)
	box, p := boxes[0], paths[0]
	if err := execOK(t.Context(), box, holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, ""), "holding"); err != nil {
		t.Fatal(err)
	}
	mark := shellword.Quote(p.HeldRefresh())
	// THE MARK SAYS ITS PROCESS, whose streams are read while it runs; then,
	// its script ended, the process is waited out by its nonce.
	marked := `until [ -s ` + mark + ` ]; do sleep 0.1; done; read -r rp rx < ` + mark + `; `
	running := `holds() { [ -r "/proc/$rp/cmdline" ] && tr '\000' '\n' < "/proc/$rp/cmdline" | grep -qx "$rx"; }; `
	streams := `for fd in 0 1 2; do [ "$(readlink "/proc/$rp/fd/$fd")" = /dev/null ] || ` +
		`{ echo "the refresher holds stream $fd: $(readlink "/proc/$rp/fd/$fd")" >&2; exit 1; }; done; `
	pidAt := filepath.Join(t.TempDir(), "refresher")
	// The mark may come before the refresher is more than the script's fork.
	runs := marked + running + `i=0; until holds || [ "$i" -ge 600 ]; do sleep 0.1; i=$((i+1)); done; ` +
		`holds || { echo "no refresher runs" >&2; exit 1; }; `
	script := heldRefresh(p) + runs + streams +
		`printf '%s %s' "$rp" "$rx" > ` + shellword.Quote(pidAt)
	if err := execOK(t.Context(), box, script, "running a run's script"); err != nil {
		t.Fatal(err)
	}
	after := `read -r rp rx < ` + shellword.Quote(pidAt) + `; ` + running + `i=0; while holds && [ "$i" -lt 600 ]; do ` +
		`sleep 0.1; i=$((i+1)); done; ! holds || { echo "the refresher outlived its script" >&2; exit 1; }; ` +
		`[ ! -e ` + mark + ` ] || { echo "the refresher's mark outlived it" >&2; exit 1; }`
	if err := execOK(t.Context(), box, after, "waiting out the script's refresher"); err != nil {
		t.Error(err)
	}
	// A SCRIPT WHOSE ID STILL ANSWERS: its shell becomes a long sleep.
	stuck := filepath.Join(t.TempDir(), "stuck")
	if err := execOK(t.Context(), box, `sh -c '`+strings.ReplaceAll(heldRefresh(p), `'`, `'\''`)+
		`exec sleep 3600' > /dev/null 2>&1 < /dev/null & echo $! > `+shellword.Quote(stuck)+`; `+runs+
		`printf '%s %s' "$rp" "$rx" > `+shellword.Quote(pidAt), "starting a stuck script"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid, err := strconv.Atoi(strings.TrimSpace(readAt(stuck))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if _, err := NewCopilot().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	gone := `read -r rp rx < ` + shellword.Quote(pidAt) + `; ` + running +
		`! holds || { echo "the refresher of a script still answering outlived the clear" >&2; exit 1; }`
	if err := execOK(t.Context(), box, gone, "looking for the refresher after the clear"); err != nil {
		t.Error(err)
	}
}

// A HOLD REFRESHER IS MARKED ONLY ONCE IT RUNS: the next job's clear knows it
// by its own command line, which /proc and ps list from its exec on, so one
// marked as it was forked could be passed over and left running. Its `sh` here
// is slow to start, looking out for a mark for up to 2 s, then saying whether
// one came: the script waits for it, so none does, and the mark then names it.
// One whose `sh` never runs is no refresher: the script goes on, marking none.
//
// Mutations, each red: mark it as it is forked; mark one that never ran.
func TestAHoldRefresherIsMarkedOnlyOnceItRuns(t *testing.T) {
	t.Parallel()
	boxes, paths := linkedBoxes(t, 2, filepath.Join(t.TempDir(), "settings.json"), false)
	for _, p := range paths {
		if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	q := shellword.Quote
	bin := t.TempDir()
	came, mark := q(bin+"/came"), q(paths[0].HeldRefresh())
	writeHostProgram(t, bin+"/sh", []byte("#!/bin/sh\ni=0; until [ -s "+mark+" ] || [ \"$i\" -ge 20 ]; do sleep 0.1; "+
		"i=$((i+1)); done\n{ [ ! -s "+mark+" ] || cat "+mark+"; echo .; } > "+came+"\nexec "+q(sh)+` "$@"`+"\n"), 0o700)
	script := "PATH=" + q(bin) + `:"$PATH"; ` + heldRefresh(paths[0]) +
		`until grep -q '\.' ` + came + ` 2> /dev/null; do sleep 0.1; done; [ "$(cat ` + came + `)" = . ] || ` +
		`{ echo "marked before it ran: $(cat ` + came + `)" >&2; exit 1; }; ` +
		`read -r rp rx < ` + mark + `; tr '\000' '\n' < "/proc/$rp/cmdline" | grep -qx "$rx" || ` +
		`{ echo "the mark names no refresher: $rp $rx" >&2; exit 1; }`
	if err := execOK(t.Context(), boxes[0], script, "running a run's script"); err != nil {
		t.Error(err)
	}
	none := t.TempDir()
	writeHostProgram(t, none+"/sh", []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if err := execOK(t.Context(), boxes[1], "PATH="+q(none)+`:"$PATH"; `+heldRefresh(paths[1])+
		`[ ! -e `+q(paths[1].HeldRefresh())+` ] || { echo "a refresher that never ran is marked" >&2; exit 1; }`,
		"running a script whose refresher never runs"); err != nil {
		t.Error(err)
	}
}

// A RUN WHOSE HOLD LAPSED BEFORE ITS SCRIPT IS REFUSED: where the entry its
// records name is gone by the time its script starts (another hold dropped it
// past the lease), the script stops before its harness, saying so and naming
// the file; where it stands the script touches it, then goes on. It looks
// under the hold's lock, waiting while another take holds it. Every runner's
// script checks in its prologue, before anything of its harness's.
//
// Mutations, each red: check nothing; refuse whatever stands; look without
// touching; look without the lock; leave the check out of the prologue.
func TestARunWhoseHoldLapsedBeforeItsScriptIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		dropped, taken bool
	}{
		{"its entry standing", false, false},
		{"its entry dropped", true, false},
		{"its lock taken by another", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			putAt(t, target, `{"theme":"dark"}`)
			boxes, paths := linkedBoxes(t, 1, target, false)
			box, p := boxes[0], paths[0]
			if err := execOK(t.Context(), box, holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, ""),
				"holding"); err != nil {
				t.Fatal(err)
			}
			entries, _ := filepath.Glob(target + heldShared + ".d/*")
			if len(entries) != 1 {
				t.Fatalf("the hold's entries are %q, want the run's alone", entries)
			}
			then := time.Now().Add(-time.Minute)
			if err := os.Chtimes(entries[0], then, then); err != nil {
				t.Fatal(err)
			}
			if c.dropped {
				if err := os.Remove(entries[0]); err != nil {
					t.Fatal(err)
				}
			}
			// ANOTHER TAKE HOLDS THE LOCK, let go at the third poll.
			lock := target + heldShared + ".lock"
			bin, calls := countingSleep(t, lock, false)
			if c.taken {
				putAt(t, lock, "another-take")
				writeHostProgram(t, bin+"/sleep", []byte("#!/bin/sh\necho >> "+shellword.Quote(calls)+"\n[ \"$(wc -l < "+
					shellword.Quote(calls)+")\" -lt 3 ] || rm -f "+shellword.Quote(lock)+"\n"), 0o700)
			}
			res, err := box.Exec(t.Context(), "PATH="+shellword.Quote(bin)+`:"$PATH"; `+heldStands(p)+"echo harness\n",
				sandbox.ExecOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ran := strings.Contains(res.Stdout, "harness")
			if ran == c.dropped || (res.ExitCode == 0) == c.dropped {
				t.Errorf("the script went on to its harness %v, exit %d, want %v (%q)", ran, res.ExitCode, !c.dropped,
					res.Stderr)
			}
			if said := strings.Contains(res.Stderr, target+" was no longer held for the run as it started"); said != c.dropped {
				t.Errorf("the script said its hold lapsed naming the file: %v, want %v (%q)", said, c.dropped, res.Stderr)
			}
			if polls := strings.Count(readAt(calls), "\n"); (polls >= 3) != c.taken {
				t.Errorf("the look polled the lock %d times, want it to wait on a taken lock alone", polls)
			}
			if info, err := os.Stat(entries[0]); !c.dropped && (err != nil || info.ModTime().Equal(then)) {
				t.Errorf("the entry the script went on with was not touched: %v", err)
			}
		})
	}
	if p := PathsFor(sandbox.NewFakeSandbox("box-1")); !strings.Contains(endPrologue(p, sandbox.JobStopGrace), heldStands(p)) {
		t.Error("a run's script checks nothing of its holds before its harness")
	}
}

// A RUN REFUSED FOR ONE LAPSED HOLD GIVES BACK ITS OTHERS as its script ends: its
// prologue ends the script, whose put-back is armed by then, so nothing waits for
// the box's next clear, which may never come.
//
// Mutation: arm either runner's put-back after its prologue, and its row goes red.
func TestARunRefusedForOneLapsedHoldGivesBackTheOthers(t *testing.T) {
	t.Parallel()
	const skill, person = "crewlet:deploy", "the person's own\n"
	for name, c := range map[string]struct {
		harness Harness
		// files are what the run holds besides the lapsed one, live to held.
		files  func(p Paths) map[string]string
		skills func(p Paths) string
		held   func(p Paths) func(string) string
	}{
		"codex": {Codex{}, func(p Paths) map[string]string { return map[string]string{p.CodexLiveConfig(): p.CodexHomeConfig()} },
			Paths.CodexSkills, func(p Paths) func(string) string { return p.CodexSkillHeld }},
		"hermes": {Hermes{}, func(Paths) map[string]string { return nil },
			Paths.HermesSkills, func(p Paths) func(string) string { return p.HermesSkillHeld }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			putAt(t, target, `{"theme":"dark"}`)
			boxes, paths := linkedBoxes(t, 1, target, false)
			box, p := homeFiles(boxes[0]), paths[0]
			// THE LAPSED ONE: shared, its entry dropped by another run.
			if err := execOK(t.Context(), box, holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, ""),
				"holding"); err != nil {
				t.Fatal(err)
			}
			if entries, _ := filepath.Glob(target + heldShared + ".d/*"); len(entries) != 1 || os.Remove(entries[0]) != nil {
				t.Fatalf("the hold's entries are %q, want the run's alone, to drop", entries)
			}
			own := map[string]string{c.skills(p) + "/" + skill + "/SKILL.md": person}
			for live, held := range c.files(p) {
				own[live] = person
				putAt(t, live, person)
				if err := execOK(t.Context(), box, holdHomeShell(live, held, p.Box, ""), "holding"); err != nil {
					t.Fatal(err)
				}
				putAt(t, live, "the run's\n")
			}
			putAt(t, c.skills(p)+"/"+skill+"/SKILL.md", person)
			if err := writeRunSkills(t.Context(), box, p, []runSkill{{name: skill, file: []byte("the run's\n")}}, c.skills(p),
				c.held(p)); err != nil {
				t.Fatal(err)
			}
			for at := range own {
				if got := readAt(at); got != "the run's\n" {
					t.Fatalf("the premise: %s reads %q before the script, want the run's", at, got)
				}
			}
			// FROM A FILE, as a box runs it: one argument holds 128 KiB at most.
			script := p.WorkDir() + "/refused.sh"
			putAt(t, script, c.harness.Script(sandbox.RunRequest{}, Session{ID: "s"}, p, ""))
			res, err := box.Exec(t.Context(), "sh "+shellword.Quote(script), sandbox.ExecOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, target+" was no longer held for the run as it started") ||
				strings.Contains(res.Stderr, "not found") {
				t.Fatalf("the script exited %d saying %q, want it ended over the lapsed hold, and nothing of its own missing",
					res.ExitCode, res.Stderr)
			}
			for at, want := range own {
				if got := readAt(at); got != want {
					t.Errorf("%s reads %q once the script ended, want the home's own %q", at, got, want)
				}
			}
			if left, _ := filepath.Glob(c.held(p)("*") + heldToken); len(left) != 0 {
				t.Errorf("the run still holds %q", left)
			}
		})
	}
}

// countingSleep is a stand-in `sleep` in a new directory, each call a line in
// its calls file and, where change is set, a new holder written into the lock
// at lock, as another take of it would.
func countingSleep(t *testing.T, lock string, change bool) (bin, calls string) {
	t.Helper()
	bin = t.TempDir()
	calls = bin + "/calls"
	body := "#!/bin/sh\necho >> " + shellword.Quote(calls) + "\n"
	if change {
		body += "wc -l < " + shellword.Quote(calls) + " > " + shellword.Quote(lock) + "\n"
	}
	writeHostProgram(t, bin+"/sleep", []byte(body), 0o700)
	return bin, calls
}

// A LOCK IS BROKEN ONLY ONCE ITS HOLDER STOOD STILL: a lock whose holder never
// changes is broken after [heldLockBreak] polls, 30 s, and the hold goes on;
// one whose holder keeps changing (takes of it coming and going) is never
// broken, and the hold fails after [heldLockGiveUp] polls, 60 s, naming the
// lock. A lock left empty is broken as one that stood still. The polls are
// counted by a stand-in `sleep`, with no real wait.
//
// Mutations, each red: break the lock whatever holds it; break it a poll
// early; give up a poll late; never break an empty lock.
func TestALockIsBrokenOnlyOnceItsHolderStoodStill(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, holder string
		change       bool
	}{
		{"a holder that stood still", "a-killed-hold", false},
		{"a lock left empty", "", false},
		{"holders coming and going", "a-killed-hold", true},
	} {
		change := c.change
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const person = `{"theme":"dark"}`
			s := newSharedBoxes(t, 1, person)
			lock := s.target + heldShared + ".lock"
			putAt(t, lock, c.holder)
			bin, calls := countingSleep(t, lock, change)
			res, err := s.boxes[0].Exec(t.Context(), "PATH="+shellword.Quote(bin)+`:"$PATH"; `+
				holdHomeShell(s.paths[0].CopilotSettings(), s.paths[0].CopilotHeldSettings(), s.paths[0].Box, ""), sandbox.ExecOptions{})
			if err == nil && res.ExitCode != 0 {
				err = fmt.Errorf("exit %d: %s", res.ExitCode, res.Stderr)
			}
			polls := strings.Count(readAt(calls), "\n")
			if !change {
				if err != nil || polls != heldLockBreak {
					t.Errorf("the hold answered %v after %d polls, want it held after %d", err, polls, heldLockBreak)
				}
				if got := readAt(s.paths[0].CopilotHeldSettings()); got != person {
					t.Errorf("the hold holds %q, want the person's own %q", got, person)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), lock+" stayed taken") || polls != heldLockGiveUp {
				t.Errorf("the hold answered %v after %d polls, want a failure naming %s after %d", err, polls, lock,
					heldLockGiveUp)
			}
		})
	}
}

// lockRig runs takes of one lock ([heldLock]) as shells whose programs a test
// stands in for, each step ordered by a FIFO, with no sleep.
type lockRig struct {
	t      *testing.T
	dir, k string
	fifos  []string
}

// newLockRig is a rig whose lock, where dead is set, holds dead, a killed
// take's token. Every FIFO is said to once more as the test ends, without
// blocking, so no step left waiting (a mutation's) outlives it.
func newLockRig(t *testing.T, dead string) *lockRig {
	r := &lockRig{t: t, dir: t.TempDir()}
	r.k = filepath.Join(r.dir, "settings.json"+heldShared)
	if dead != "" {
		putAt(t, r.k+".lock", dead)
	}
	t.Cleanup(func() {
		for _, f := range r.fifos {
			if w, err := os.OpenFile(f, os.O_RDWR, 0); err == nil {
				_, _ = w.WriteString("\n")
				_ = w.Close()
			}
		}
	})
	return r
}

func (r *lockRig) fifo(name string) string {
	path := filepath.Join(r.dir, name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.fifos = append(r.fifos, path)
	return path
}

// stand is a bin of programs, each counting its own calls into $n before its
// body runs, for a script [standIns] begins. The test fails as it ends for one
// never called, since a row whose stand-in the shell passed over says nothing,
// and for a call of one idle names, which the row says never runs.
func (r *lockRig) stand(programs map[string]string, idle ...string) string {
	bin := r.t.TempDir()
	r.t.Cleanup(func() {
		for name := range programs {
			if calls := strings.Count(readAt(bin+"/calls-"+name), "\n"); (calls == 0) != slices.Contains(idle, name) {
				r.t.Errorf("the stand-in %s was called %d times; want none: %v", name, calls, slices.Contains(idle, name))
			}
		}
	})
	for name, body := range programs {
		calls := shellword.Quote(bin + "/calls-" + name)
		writeHostProgram(r.t, bin+"/"+name, []byte("#!/bin/sh\necho >> "+calls+"\nn=$(wc -l < "+calls+")\n"+body+"\n"), 0o700)
	}
	return bin
}

// standIns begins a script that runs each of bin's programs by its name: a
// FUNCTION running the file, which every shell takes ahead of its applets and
// PATH alike (a busybox that prefers its own applets, as Ubuntu's, passes over
// a PATH stand-in), and bin on PATH for what the script starts. Empty where
// bin is.
func standIns(t *testing.T, bin string) string {
	t.Helper()
	if bin == "" {
		return ""
	}
	files, err := os.ReadDir(bin)
	if err != nil {
		t.Fatal(err)
	}
	script := "PATH=" + shellword.Quote(bin) + `:"$PATH"; `
	for _, f := range files {
		if name := f.Name(); !strings.HasPrefix(name, "calls-") {
			script += name + "() { " + shellword.Quote(bin+"/"+name) + ` "$@"; }; `
		}
	}
	return script
}

// take starts a take of the lock, bin's programs standing in ([standIns]),
// running body while it holds the lock.
func (r *lockRig) take(bin, body string) (*exec.Cmd, *strings.Builder, <-chan error) {
	cmd := exec.CommandContext(r.t.Context(), "sh", "-c", standIns(r.t, bin)+"k="+shellword.Quote(r.k)+"; ( "+
		heldLock("the test's hold")+"; "+body+" )")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return cmd, &stderr, done
}

// said is a channel closed once something says to fifo.
func said(fifo string) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		if _, err := os.ReadFile(fifo); err == nil {
			close(c)
		}
	}()
	return c
}

// standInMv is the real mv, for a stand-in to run.
func standInMv(t *testing.T) string {
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	return shellword.Quote(mv)
}

// left fails t for any lock, claim or take file beside the rig's file.
func (r *lockRig) left() {
	if locks, _ := filepath.Glob(r.k + ".lock*"); len(locks) != 0 {
		r.t.Errorf("left beside the file once the lock went: %q", locks)
	}
}

// TWO BREAKERS OF ONE DEAD LOCK NEVER BOTH HOLD IT: of two waiters whose view
// of the dead token X is the same, the one that claims the break first takes
// the lock, and the other finds its claim, made in the same breath, live and
// waits on, taking the lock once let go. Past a killed claimer's claim, both
// chain to the same next name, and it is made once. B's 300th poll waits for
// A's claim; A's rename waits for B to give its break up; B's next poll says
// so and waits for the test.
//
// Mutation: pass every claim, and B takes the lock beside A.
func TestTwoBreakersOfOneDeadLockNeverBothHoldIt(t *testing.T) {
	t.Parallel()
	for _, killedClaimer := range []bool{false, true} {
		t.Run(map[bool]string{false: "a dead lock", true: "past a killed claimer's claim"}[killedClaimer], func(t *testing.T) {
			t.Parallel()
			r := newLockRig(t, "a-killed-hold")
			if killedClaimer {
				putAt(t, r.k+".lock.a-killed-hold", "a-killed-breaker")
				aged(t, r.k+".lock.a-killed-hold", time.Hour)
			}
			claimed, gaveUp, aIn, bWaits := r.fifo("claimed"), r.fifo("gave-up"), r.fifo("a-in"), r.fifo("b-waits")
			releaseA, releaseB := r.fifo("release-a"), r.fifo("release-b")
			q := shellword.Quote
			binA := r.stand(map[string]string{"sleep": ":",
				"mv": "echo > " + q(claimed) + "; read -r x < " + q(gaveUp) + "; exec " + standInMv(t) + ` "$@"`})
			binB := r.stand(map[string]string{"sleep": `case $n in ` + strconv.Itoa(heldLockBreak) + `) read -r x < ` +
				q(claimed) + `;; ` + strconv.Itoa(heldLockBreak+1) + `) echo > ` + q(gaveUp) + `;; ` +
				strconv.Itoa(heldLockBreak+2) + `) echo > ` + q(bWaits) + `; read -r x < ` + q(releaseB) + `;; esac`})
			_, aOut, aDone := r.take(binA, `echo > `+q(aIn)+`; read -r x < `+q(releaseA))
			_, bOut, bDone := r.take(binB, `: > `+q(r.dir+"/B-in"))
			for _, step := range []<-chan struct{}{said(aIn), said(bWaits)} {
				select {
				case err := <-bDone:
					t.Fatalf("the second breaker ended (%v, %q) before the first let the lock go: it took it beside", err,
						bOut.String())
				case err := <-aDone:
					t.Fatalf("the first breaker ended (%v, %q) before it was let go", err, aOut.String())
				case <-step:
				}
			}
			if _, err := os.Stat(r.dir + "/B-in"); err == nil {
				t.Error("the second breaker entered beside the one that holds the lock")
			}
			if lock := readAt(r.k + ".lock"); lock == "" || lock == "a-killed-hold" {
				t.Errorf("the lock holds %q, want the first breaker's own token", lock)
			}
			for _, release := range []string{releaseA, releaseB} {
				if err := os.WriteFile(release, []byte("\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if release == releaseA {
					if err := <-aDone; err != nil {
						t.Fatalf("the breaker that took the lock: %v (%q)", err, aOut.String())
					}
				}
			}
			if err := <-bDone; err != nil {
				t.Fatalf("the second breaker, once the lock was let go: %v (%q)", err, bOut.String())
			}
			if _, err := os.Stat(r.dir + "/B-in"); err != nil {
				t.Errorf("the second breaker never took the lock once it was let go: %v", err)
			}
			r.left()
		})
	}
}

// A BREAKER WHOSE VIEW WENT STALE TAKES NOTHING: where breaker B judged the
// dead token X with breaker A, and A broke the lock and took it before B
// acted, B's claim stands but its check finds X gone, so it never replaces
// A's lock nor enters beside it: it waits on, and takes the lock once A has
// let it go. A's 300th poll waits for B's judging read, which waits for A to
// hold the lock; B's first poll after acting says so and waits for the test.
//
// Mutations, each red: break a lock by removing it; take it without asking it
// still holds X.
func TestABreakerWhoseViewWentStaleTakesNothing(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "a-killed-hold")
	judged, taken, acted, releaseA, releaseB := r.fifo("judged"), r.fifo("taken"), r.fifo("acted"),
		r.fifo("release-a"), r.fifo("release-b")
	realCat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	q := shellword.Quote
	binA := r.stand(map[string]string{"sleep": `[ "$n" != ` + strconv.Itoa(heldLockBreak) + ` ] || read -r x < ` + q(judged)})
	binB := r.stand(map[string]string{
		"cat": q(realCat) + ` "$@"; rc=$?; if [ "$n" = ` + strconv.Itoa(heldLockBreak+1) + ` ]; then echo > ` +
			q(judged) + `; read -r x < ` + q(taken) + `; fi; exit $rc`,
		"sleep": `[ "$n" != ` + strconv.Itoa(heldLockBreak+1) + ` ] || { echo > ` + q(acted) + `; read -r x < ` +
			q(releaseB) + `; }`})
	_, aOut, aDone := r.take(binA, `: > `+q(r.dir+"/A-in")+`; echo > `+q(taken)+`; read -r x < `+q(releaseA))
	_, bOut, bDone := r.take(binB, `: > `+q(r.dir+"/B-in"))
	select {
	case err := <-bDone:
		t.Fatalf("the stale breaker ended (%v, %q) while the first held the lock: it entered beside it", err,
			bOut.String())
	case <-said(acted):
	}
	if _, err := os.Stat(r.dir + "/B-in"); err == nil {
		t.Error("the stale breaker entered beside the one that holds the lock")
	}
	lock := readAt(r.k + ".lock")
	if _, err := os.Stat(r.dir + "/A-in"); err != nil || lock == "" || lock == "a-killed-hold" {
		t.Errorf("the first breaker held the lock %v, its token %q, want it held by a token of its own", err, lock)
	}
	for _, release := range []string{releaseA, releaseB} {
		if err := os.WriteFile(release, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if release == releaseA {
			if err := <-aDone; err != nil {
				t.Fatalf("the breaker that took the lock: %v (%q)", err, aOut.String())
			}
		}
	}
	if err := <-bDone; err != nil {
		t.Fatalf("the stale breaker, once the lock was let go: %v (%q)", err, bOut.String())
	}
	if _, err := os.Stat(r.dir + "/B-in"); err != nil {
		t.Errorf("the stale breaker never took the lock once it was let go: %v", err)
	}
	r.left()
}

// A BREAKER WHOSE TOKEN FILE WAS SWEPT TAKES NOTHING: where breaker B wrote
// its token beside the dead lock X and, before its rename, X's holder let the
// lock go and A took it, sweeping B's file with the claims, B's rename finds
// no file: it takes nothing and waits on, taking the lock once A lets it go.
// B's rename waits for the test, which lets X go and starts A; B's next poll
// says so and waits for the test.
//
// Mutation: count a breaker as holding whether its rename took or not, and B
// enters beside A.
func TestABreakerWhoseTokenFileWasSweptTakesNothing(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "a-killed-hold")
	wrote, renames, aIn, bWaits := r.fifo("wrote"), r.fifo("renames"), r.fifo("a-in"), r.fifo("b-waits")
	releaseA, releaseB := r.fifo("release-a"), r.fifo("release-b")
	q := shellword.Quote
	binB := r.stand(map[string]string{
		"mv":    "echo > " + q(wrote) + "; read -r x < " + q(renames) + "; exec " + standInMv(t) + ` "$@"`,
		"sleep": `[ "$n" != ` + strconv.Itoa(heldLockBreak+1) + ` ] || { echo > ` + q(bWaits) + `; read -r x < ` + q(releaseB) + `; }`})
	_, bOut, bDone := r.take(binB, `: > `+q(r.dir+"/B-in"))
	select {
	case err := <-bDone:
		t.Fatalf("the breaker ended (%v, %q) before its rename", err, bOut.String())
	case <-said(wrote):
	}
	// X'S HOLDER LETS THE LOCK GO, and A takes it, sweeping as every take does.
	if err := os.Remove(r.k + ".lock"); err != nil {
		t.Fatal(err)
	}
	_, aOut, aDone := r.take("", `echo > `+q(aIn)+`; read -r x < `+q(releaseA))
	select {
	case err := <-aDone:
		t.Fatalf("the take ended (%v, %q) before it was let go", err, aOut.String())
	case <-said(aIn):
	}
	a := readAt(r.k + ".lock")
	if err := os.WriteFile(renames, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-bDone:
		t.Fatalf("the breaker ended (%v, %q) while A held the lock: it entered beside it", err, bOut.String())
	case <-said(bWaits):
	}
	if _, err := os.Stat(r.dir + "/B-in"); err == nil {
		t.Error("the breaker whose file was swept entered beside the take that holds the lock")
	}
	if got := readAt(r.k + ".lock"); got != a || a == "" {
		t.Errorf("the lock holds %q, want A's %q still", got, a)
	}
	for _, release := range []string{releaseA, releaseB} {
		if err := os.WriteFile(release, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if release == releaseA {
			if err := <-aDone; err != nil {
				t.Fatalf("the take: %v (%q)", err, aOut.String())
			}
		}
	}
	if err := <-bDone; err != nil {
		t.Fatalf("the breaker, once the lock was let go: %v (%q)", err, bOut.String())
	}
	if _, err := os.Stat(r.dir + "/B-in"); err != nil {
		t.Errorf("the breaker never took the lock once it was let go: %v", err)
	}
	r.left()
}

// A KILLED WAITER'S TOKEN FILES GO WITH THE NEXT TAKE: a breaker killed between
// writing its token beside the lock and renaming it, or a waiter killed as it
// asked for a hard link, leaves "$k.lockn.<token>" and its ".l" beside the
// person's file. No run knows that token, so the next take removes both, before
// its own steps run.
//
// Mutation: sweep the claims alone, and both stay for good.
func TestAKilledWaitersTokenFilesGoWithTheNextTake(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "")
	for _, end := range []string{"", ".l"} {
		putAt(t, r.k+".lockn.a-killed-waiter"+end, "a-killed-waiter")
	}
	_, out, done := r.take("", `for f in "$k.lockn".?*; do [ ! -e "$f" ] || echo "kept $f" >&2; done`)
	if err := <-done; err != nil || out.String() != "" {
		t.Errorf("the take ended (%v, %q), want it held with no token file left beside it", err, out.String())
	}
	r.left()
}

// A STALLED HOLDER'S RELEASE NEVER REMOVES ITS BREAKER'S LOCK: holder X stalls
// past [heldLockBreak] polls, B breaks the lock and takes it, and X, resumed,
// releases: its check finds B's token, so B's lock stands. X's body waits for
// the test; B's says it holds the lock and waits too.
//
// Mutation: release the lock whatever it holds, and B's lock goes.
func TestAStalledHoldersReleaseNeverRemovesItsBreakersLock(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "")
	xIn, bIn, releaseX, releaseB := r.fifo("x-in"), r.fifo("b-in"), r.fifo("release-x"), r.fifo("release-b")
	q := shellword.Quote
	_, xOut, xDone := r.take("", `echo > `+q(xIn)+`; read -r x < `+q(releaseX))
	select {
	case err := <-xDone:
		t.Fatalf("the holder ended (%v, %q) before it was let go", err, xOut.String())
	case <-said(xIn):
	}
	x := readAt(r.k + ".lock")
	_, bOut, bDone := r.take(r.stand(map[string]string{"sleep": ":"}), `echo > `+q(bIn)+`; read -r x < `+q(releaseB))
	select {
	case err := <-bDone:
		t.Fatalf("the breaker ended (%v, %q) without holding the lock", err, bOut.String())
	case <-said(bIn):
	}
	b := readAt(r.k + ".lock")
	if b == "" || b == x {
		t.Fatalf("the breaker holds the lock with %q, the stalled holder's %q, want a token of its own", b, x)
	}
	if err := os.WriteFile(releaseX, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-xDone; err != nil {
		t.Fatalf("the stalled holder's release: %v (%q)", err, xOut.String())
	}
	if got := readAt(r.k + ".lock"); got != b {
		t.Errorf("after the stalled holder's release the lock holds %q, want the breaker's %q still", got, b)
	}
	if err := os.WriteFile(releaseB, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-bDone; err != nil {
		t.Fatalf("the breaker's release: %v (%q)", err, bOut.String())
	}
	r.left()
}

// A KILLED BREAKER'S CLAIM IS PASSED ONCE IT STOOD: a dead lock whose break a
// claim names, that claim made [heldLockBreak] tenths of a second ago (its
// claimer killed claiming), is broken past it, and the claims go with the
// take; one a claimer just made is a live breaker's, so the hold waits on and
// gives up. Its age is the file system's, whatever the box's own clock says. A
// claim left empty, or one no stat here reads the time of, is passed when found
// so a second time, a break apart.
//
// Mutations, each red: pass every claim; pass none; read now off `date`; pass
// an empty claim at once; never pass one.
func TestAKilledBreakersClaimIsPassedOnceItStood(t *testing.T) {
	t.Parallel()
	// JUST MADE IS A MINUTE AND A HALF AHEAD, so a row that runs slowly never makes
	// it an old one.
	const justMade = -90 * time.Second
	outs := clocks(t)
	for _, c := range []struct {
		name  string
		age   time.Duration
		claim string // what the claim holds
		out   string // which way the box's clock is out ([clocks]), "unread" for no stat, "" for neither
		polls int    // where held; 0: it gives up
	}{
		{"a claim just made", justMade, "a-breaker", "", 0},
		{"a claim just made, the clock ahead", justMade, "a-breaker", "ahead", 0},
		{"a claim that stood", time.Minute, "a-killed-breaker", "", heldLockBreak},
		{"a claim that stood, the clock behind", time.Minute, "a-killed-breaker", "behind", heldLockBreak},
		{"a claim left empty", 0, "", "", 2 * heldLockBreak},
		{"a claim whose time is not read", time.Minute, "a-killed-breaker", "unread", 2 * heldLockBreak},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const person = `{"theme":"dark"}`
			s := newSharedBoxes(t, 1, person)
			lock := s.target + heldShared + ".lock"
			putAt(t, lock, "a-killed-hold")
			putAt(t, lock+".a-killed-hold", c.claim)
			aged(t, lock+".a-killed-hold", c.age)
			bin, calls := countingSleep(t, lock, false)
			if c.out == "unread" {
				writeHostProgram(t, bin+"/stat", []byte("#!/bin/sh\nexit 1\n"), 0o700)
			} else if c.out != "" {
				bin += ":" + outs[c.out]
			}
			res, err := s.boxes[0].Exec(t.Context(), "PATH="+shellword.Quote(bin)+`:"$PATH"; `+
				holdHomeShell(s.paths[0].CopilotSettings(), s.paths[0].CopilotHeldSettings(), s.paths[0].Box, ""), sandbox.ExecOptions{})
			if err == nil && res.ExitCode != 0 {
				err = fmt.Errorf("exit %d: %s", res.ExitCode, res.Stderr)
			}
			polls := strings.Count(readAt(calls), "\n")
			if c.polls != 0 {
				if err != nil || polls != c.polls {
					t.Errorf("the hold answered %v after %d polls, want it held after %d", err, polls, c.polls)
				}
				if left, _ := filepath.Glob(lock + ".*"); len(left) != 0 {
					t.Errorf("claims left beside the lock after its take: %q", left)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), lock+" stayed taken") {
				t.Errorf("the hold answered %v after %d polls, want it to wait on a live breaker and give up", err, polls)
			}
		})
	}
}

// A TAKER KILLED AS ITS LOCK APPEARS LEAVES ITS TOKEN THERE: the lock comes
// into being holding the taker's token, never empty first, so a lock its
// taker was killed making names that take, and is broken as any dead one.
// The stand-in `ln` kills the take the moment its link is made.
//
// Mutation: make the lock by an exclusive create, then write the token.
func TestATakerKilledAsItsLockAppearsLeavesItsToken(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "")
	ln, err := exec.LookPath("ln")
	if err != nil {
		t.Fatal(err)
	}
	_, out, done := r.take(r.stand(map[string]string{"ln": shellword.Quote(ln) + ` "$@"; kill -9 "$PPID"`}), "echo entered >&2")
	if err := <-done; err == nil || strings.Contains(out.String(), "entered") {
		t.Fatalf("the take went on (%v, %q), want it killed as its lock appeared", err, out.String())
	}
	if got := readAt(r.k + ".lock"); len(got) != 16 || strings.Trim(got, "0123456789abcdef") != "" {
		t.Errorf("the lock its taker was killed making holds %q, want the taker's token", got)
	}
}

// noLinks is a bin whose `ln` makes no hard link, as a FAT, an SMB share or a
// VM's shared folder makes none.
func noLinks(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	writeHostProgram(t, bin+"/ln", []byte("#!/bin/sh\necho 'ln: hard link not allowed' >&2\nexit 1\n"), 0o700)
	return bin
}

// RUNS SHARE A FILE WHOSE DIRECTORY TAKES NO HARD LINK: the lock is made there
// by an exclusive create ([heldPut]) and the shared copy renamed into place,
// so the second run holds the person's own, never the first run's, and the
// last to end writes it back; and the lock holds its take's token, one take
// at a time.
//
// Mutations, each red: hold the file per run there; fail the take there.
func TestRunsShareAFileWhoseDirectoryTakesNoHardLink(t *testing.T) {
	t.Parallel()
	const person, runs = `{"theme":"dark"}`, `{"theme":"run"}`
	bin := noLinks(t)
	for _, own := range []string{person, ""} {
		t.Run(map[bool]string{true: "a file of the person's", false: "no file"}[own != ""], func(t *testing.T) {
			t.Parallel()
			s := newSharedBoxes(t, 2, person)
			s.bin = []string{bin, bin}
			if own == "" {
				// A LINKED DIRECTORY, not a link leading nowhere: the home has no file.
				s.target = filepath.Join(t.TempDir(), "settings.json")
				s.boxes, s.paths = linkedBoxes(t, 2, s.target, true)
			}
			s.hold(0)
			putAt(t, s.target, runs)
			s.hold(1)
			if got := readAt(s.paths[1].CopilotHeldSettings()); got != own {
				t.Errorf("the second run holds %q, want the person's own %q", got, own)
			}
			if got := s.entries(); len(got) != 2 {
				t.Errorf("the hold's entries are %q, want both runs'", got)
			}
			s.back(0, false)
			if got := readAt(s.target); got != runs {
				t.Errorf("the first to end left %q, want the other run's %q", got, runs)
			}
			s.back(1, false)
			if got := readAt(s.target); got != own {
				t.Errorf("the last to end left %q, want the person's own %q", got, own)
			}
			if left := sharedLeft(t, s.target); len(left) != 0 {
				t.Errorf("left beside the file: %q", left)
			}
		})
	}
	r := newLockRig(t, "")
	at := r.dir + "/token"
	_, out, done := r.take(bin, `cp "$k.lock" `+shellword.Quote(at)+`; hlput "$k.lock" another && echo "taken twice" >&2; :`)
	if err := <-done; err != nil || out.String() != "" {
		t.Errorf("a take where no hard link is made answered %v (%q), want it held alone", err, out.String())
	}
	if got := readAt(at); len(got) != 16 {
		t.Errorf("the lock held %q, want its take's token", got)
	}
	r.left()
}

// A SWEPT TOKEN FILE IS NO SIGN THAT A DIRECTORY TAKES NO HARD LINK: another
// take's sweep between a take's writing its token and linking it fails the
// link, and the take tries again at its next poll, its lock still a link. The
// stand-in `ln` sweeps the file its first call names.
//
// Mutation: take a failed link for one the directory does not take, whatever
// became of its file, and the lock is made by the exclusive create.
func TestASweptTokenFileIsNoSignThatNoHardLinkIsTaken(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "")
	ln, err := exec.LookPath("ln")
	if err != nil {
		t.Fatal(err)
	}
	bin := r.stand(map[string]string{"sleep": "", "ln": `[ "$n" != 1 ] || rm -f "$1"
exec ` + shellword.Quote(ln) + ` "$@"`})
	_, out, done := r.take(bin, ":")
	if err := <-done; err != nil {
		t.Fatalf("the take: %v (%q)", err, out.String())
	}
	if polls := strings.Count(readAt(bin+"/calls-sleep"), "\n"); polls != 1 {
		t.Errorf("the take whose token file was swept polled %d times, want it tried again at its next poll", polls)
	}
	r.left()
}

// A LOCK A TAKE'S LINK MADE IS THE TAKE'S THOUGH THE LINK SAYS IT EXISTS: an
// NFS client that sends a link twice is told the second time that the name
// exists. The stand-in `ln` makes the link, then says so.
//
// Mutation: take a failed link for another take's, and the take waits out its
// own lock.
func TestALinkToldTwiceIsTheTakes(t *testing.T) {
	t.Parallel()
	r := newLockRig(t, "")
	ln, err := exec.LookPath("ln")
	if err != nil {
		t.Fatal(err)
	}
	bin := r.stand(map[string]string{"sleep": "", "ln": shellword.Quote(ln) + ` "$@"; echo "ln: $2: File exists" >&2; exit 1`}, "sleep")
	_, out, done := r.take(bin, ":")
	if err := <-done; err != nil {
		t.Fatalf("the take: %v (%q)", err, out.String())
	}
	r.left()
}

// A HOLD WHOSE LOCK WAS BROKEN FROM UNDER IT STOPS BEFORE IT WRITES: a take
// that stalled past [heldLockBreak] polls may find its lock broken and taken,
// and then neither writes the person's own back nor removes the shared copy,
// failing, saying so; the take holding the lock does those. The stand-in
// `uname`, run as the hold reaps, writes another take's token into the lock.
//
// Mutation: write back or remove under the lock without reading it again.
func TestAHoldWhoseLockWasBrokenFromUnderItStopsBeforeItWrites(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{false, true} {
		t.Run(map[bool]string{false: "a hold", true: "a release"}[release], func(t *testing.T) {
			t.Parallel()
			const person, runs = `{"theme":"dark"}`, `{"theme":"run"}`
			s := newSharedBoxes(t, 1, person)
			k := s.target + heldShared
			if release {
				s.hold(0)
			} else {
				// A KILLED HOLDER'S, lapsed: the hold writes the person's own back.
				putAt(t, k, person)
				putAt(t, k+".d/a-killed-run", "another-host\n/nowhere/held\n")
				then := time.Now().Add(-time.Hour)
				if err := os.Chtimes(k+".d/a-killed-run", then, then); err != nil {
					t.Fatal(err)
				}
			}
			putAt(t, s.target, runs)
			s.bin[0] = t.TempDir()
			writeHostProgram(t, s.bin[0]+"/uname", []byte("#!/bin/sh\nprintf another-take > "+shellword.Quote(k+".lock")+"\necho a-host\n"), 0o700)
			cmd := holdHomeShell(s.paths[0].CopilotSettings(), s.paths[0].CopilotHeldSettings(), s.paths[0].Box, "")
			if release {
				cmd = putBackHome(s.paths[0].CopilotSettings(), s.paths[0].CopilotHeldSettings(), s.paths[0].Box, "")
			}
			err := s.run(0, cmd, "taking the file")
			if err == nil || !strings.Contains(err.Error(), "the lock was broken from under the hold") {
				t.Errorf("the take whose lock was broken answered %v, want it stopped saying so", err)
			}
			if got := readAt(s.target); got != runs {
				t.Errorf("the file holds %q, want it as it stood, %q: a take whose lock was broken wrote it", got, runs)
			}
			if got := readAt(k); got != person {
				t.Errorf("the shared copy holds %q, want the person's own %q kept", got, person)
			}
		})
	}
}

// A FIRST HOLD WHOSE LOCK WAS BROKEN MAKES NO SHARED COPY: it never replaces
// the copy, or the mark that there is none, a breaker made meanwhile, since the
// file may by then hold the breaker's run's; it stops, saying so. The stand-in
// `rm` breaks the lock before the hold looks at it for the last time, or the
// stand-in `cat` does just after that look, making the breaker's.
//
// Mutations, each red: copy without looking at the lock again; rename the copy
// over whatever stands; mark none over whatever stands.
func TestAFirstHoldWhoseLockWasBrokenMakesNoSharedCopy(t *testing.T) {
	t.Parallel()
	real := map[string]string{}
	for _, name := range []string{"cat", "rm"} {
		at, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		real[name] = shellword.Quote(at) + " \"$@\"; s=$?\n"
	}
	const runs, breakers = `{"theme":"run"}`, `{"theme":"dark"}`
	for _, c := range []struct {
		name        string
		file, early bool
	}{
		{"broken before it copies", true, true},
		{"broken as it copies", true, false},
		{"broken before it marks none", false, true},
		{"broken as it marks none", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "settings.json")
			boxes, paths := linkedBoxes(t, 1, target, true)
			k, made := target+heldShared, target+heldShared+heldNone
			if c.file {
				putAt(t, target, runs)
				made = k
			}
			q := shellword.Quote
			bin := t.TempDir()
			broke := "printf another-take > " + q(k+".lock") + "; "
			reaped := q(bin + "/reaped")
			// THE HOLD LOOKS TWICE once it reaped: before it drops what no entry
			// stood beside, the none mark last, and before it makes its own.
			dropped, look := "", ""
			if c.early {
				putAt(t, k+heldNone, "") // which no entry stands beside
				dropped = "case \"$*\" in *" + q(k+heldNone) + ") " + broke + ";; esac\n"
			} else {
				look = "if [ -e " + reaped + " ] && [ \"$1\" = " + q(k+".lock") + " ]; then echo >> " + reaped +
					"; if [ \"$(wc -l < " + reaped + ")\" = 2 ]; then " + broke + "printf %s " + q(breakers) + " > " + q(made) + "; fi; fi\n"
			}
			for name, body := range map[string]string{"uname": ": > " + reaped + "; echo a-host\n",
				"rm": real["rm"] + dropped + "exit $s\n", "cat": real["cat"] + look + "exit $s\n"} {
				writeHostProgram(t, bin+"/"+name, []byte("#!/bin/sh\n"+body), 0o700)
			}
			err := execOK(t.Context(), pathBox{homeBox: asHomeBox(boxes[0]), bin: bin},
				holdHomeShell(paths[0].CopilotSettings(), paths[0].CopilotHeldSettings(), paths[0].Box, ""), "holding")
			if err == nil || !strings.Contains(err.Error(), "the lock was broken from under the hold") {
				t.Errorf("the hold whose lock was broken answered %v, want it stopped saying so", err)
			}
			want := breakers
			if c.early {
				want = ""
			}
			if got := readAt(made); got != want {
				t.Errorf("%s holds %q, want %q: the hold made it over the breaker's", filepath.Base(made), got, want)
			}
			if left, _ := filepath.Glob(k + ".d/*"); len(left) != 0 {
				t.Errorf("the stopped hold left its entry: %q", left)
			}
		})
	}
}

// A RUN WHOSE TOKEN RECORD WAS LOST RELEASES ITS BOX'S ENTRY ALONE: the
// entry is found by the box's id and its held path, never by a host name
// beside a path, which two machines (a default name, containers given their
// host's) and two containers (one home path) share. The other machine's
// entry, sorted first, stands live, and the person's own stays held for it.
//
// Mutation: find the entry by the host's name and the held path.
func TestARunWhoseTokenWasLostReleasesItsBoxsEntryAlone(t *testing.T) {
	t.Parallel()
	const person = `{"theme":"dark"}`
	s := newSharedBoxes(t, 1, person)
	s.hold(0)
	own := s.entries()
	if len(own) != 1 {
		t.Fatalf("the hold's entries are %q, want the run's alone", own)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	other := s.target + heldShared + ".d/0-another-machine"
	putAt(t, other, host+"\n"+s.paths[0].CopilotHeldSettings()+"\nanother-box\n")
	if err := os.Remove(s.paths[0].CopilotHeldSettings() + heldToken); err != nil {
		t.Fatal(err)
	}
	putAt(t, s.target, `{"theme":"run"}`)
	s.back(0, false)
	if left := s.entries(); len(left) != 1 || left[0] != other {
		t.Errorf("after the release the entries are %q, want the other machine's %s alone", left, other)
	}
	if got := readAt(s.target + heldShared); got != person {
		t.Errorf("the shared copy holds %q, want the person's own kept for the other machine", got)
	}
}

// pathBox is a box whose commands run with bin first on their PATH.
type pathBox struct {
	homeBox

	bin string
}

func (b pathBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return b.homeBox.Exec(ctx, "PATH="+shellword.Quote(b.bin)+`:"$PATH"; `+cmd, opts)
}

// A HOLD THAT HELD LOGS WHAT IT KEPT AS LIVE: an entry whose time no stat
// here reads is kept as live, and the hold says so on its error stream, which
// nobody reads where it held, so the engine logs it, naming the entry.
//
// Mutation: read the hold's error stream only where it failed.
func TestAHoldThatHeldLogsWhatItKeptAsLive(t *testing.T) {
	var logs logBuffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	const person = `{"theme":"dark"}`
	s := newSharedBoxes(t, 1, person)
	other := s.target + heldShared + ".d/another-run"
	putAt(t, other, "another-host\n/elsewhere/held\n")
	bin := t.TempDir()
	writeHostProgram(t, bin+"/stat", []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if err := holdHome(t.Context(), pathBox{homeBox: asHomeBox(s.boxes[0]), bin: bin}, s.paths[0].copilotSettings()); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(logs.lines("executor_home_hold_said"), "")
	if !strings.Contains(got, other) || !strings.Contains(got, "kept as live") {
		t.Errorf("the hold that kept %s as live logged %q, want it said naming the entry", other, got)
	}
}

// A PUT-BACK THE ENGINE RUNS LOGS WHAT IT SAID: one whose run's entry was
// dropped as lapsed while another run holds the file writes nothing back and says so on its error stream, which
// nobody reads where it did not fail, so the engine logs it, for the clear and
// for a start that failed.
//
// Mutation, for each: read the put-back's error stream only where it failed.
func TestAPutBackTheEngineRunsLogsWhatItSaid(t *testing.T) {
	var logs logBuffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	for name, back := range map[string]func(box sandbox.Sandbox, p Paths) error{
		"the clear": func(box sandbox.Sandbox, p Paths) error {
			_, err := homeRestored(t.Context(), box, CopilotName, Copilot{}.homeRestore(p))
			return err
		},
		"a start that failed": func(box sandbox.Sandbox, p Paths) error {
			return (&Runner{harness: Copilot{}}).putBackUnstarted(t.Context(), box, p, nil)
		},
	} {
		s := newSharedBoxes(t, 2, `{"theme":"dark"}`)
		s.hold(0)
		s.hold(1)
		if err := os.Remove(s.target + heldShared + ".d/" + readAt(s.paths[0].CopilotHeldSettings()+heldToken)); err != nil {
			t.Fatal(err)
		}
		before := len(logs.lines("executor_home_hold_said"))
		if err := back(s.boxes[0], s.paths[0]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := strings.Join(logs.lines("executor_home_hold_said")[before:], "")
		if !strings.Contains(got, "nothing was written back") || !strings.Contains(got, "harness="+CopilotName) {
			t.Errorf("%s logged %q, want what its put-back said, naming the harness", name, got)
		}
	}
}

// A CLEAR TELLS A CHANGE IT COULD NOT TAKE UP: a settings file changed while a
// killed run held it, in a box without the note helper, goes back to what the person
// had before that run, and the log names the file, never a word of it. One that
// nobody changed goes unsaid.
//
// Not parallel: it captures the process-wide logger.
//
// Mutation: put it back unsaid, or say it whatever it holds, and this goes red.
func TestAClearTellsAChangeItCouldNotTakeUp(t *testing.T) {
	var logs logBuffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	const person = `{"theme":"dark"}`
	for name, stands := range map[string]string{"changed": `{"theme":"since"}`, "as the person had it": person} {
		s := newSharedBoxes(t, 1, person)
		s.hold(0)
		putAt(t, s.target, stands)
		before := len(logs.lines("executor_home_hold_said"))
		if _, err := (&Runner{harness: Copilot{}}).ClearArtifacts(t.Context(), s.boxes[0]); err != nil {
			t.Fatalf("%s: the clear: %v", name, err)
		}
		if got := readAt(s.target); got != person {
			t.Errorf("%s: the clear left %q, want the person's own %q", name, got, person)
		}
		said := strings.Join(logs.lines("executor_home_hold_said")[before:], "")
		if told := strings.Contains(said, s.paths[0].CopilotSettings()+" no longer reads as the run left it"); told != (stands != person) {
			t.Errorf("%s: the clear logged %q; want the change told: %v", name, said, stands != person)
		}
		if strings.Contains(said, "theme") {
			t.Errorf("%s: the log holds words of the file: %q", name, said)
		}
	}
}

// A LINK LEADING NOWHERE IS HELD WHEREVER IT LED: one into a directory the box
// cannot write (a /nix/store path since collected) is set aside whole, the run
// writes its own in its place, and it comes back as it was. One leading to a
// file that stands there is refused still, nothing held, where the launch
// writes to it, and held where the launch leaves it as it is ([holdHome]).
//
// Mutations, each red: refuse the link leading nowhere; set aside, or hold, one
// that leads to a closed file a launch writes; refuse one it leaves as it is.
func TestALinkLeadingNowhereIsHeldWhereverItLed(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	for name, c := range map[string]struct {
		live, held func(Paths) string
		written    bool
		hold       func(ctx context.Context, box sandbox.Sandbox, p Paths) error
	}{
		"a file the launch leaves as it is": {Paths.CopilotSettings, Paths.CopilotHeldSettings, false,
			func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
				return holdHome(ctx, box, p.copilotSettings())
			}},
		"a file the launch writes": {Paths.GrokConfig, Paths.GrokConfigBox, true,
			func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
				_, err := holdHomeBytes(ctx, box, p.grokSettings())
				return err
			}},
		"Codex's configuration": {Paths.CodexLiveConfig, Paths.CodexHomeConfig, true,
			func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
				_, err := codexHomeConfig(ctx, box, p)
				return err
			}},
	} {
		for stands, content := range map[string]string{"gone": "", "standing": "the person's"} {
			t.Run(name+", its target "+stands, func(t *testing.T) {
				t.Parallel()
				box, p := directBoxHere(t)
				live, closed := c.live(p), filepath.Join(t.TempDir(), "store")
				target := closed + "/settings"
				if err := os.Mkdir(closed, 0o700); err != nil {
					t.Fatal(err)
				}
				if content != "" {
					putAt(t, target, content)
				}
				linkTo(t, target, live)
				if err := os.Chmod(closed, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
				err := c.hold(t.Context(), box, p)
				if content != "" && c.written {
					if at, lerr := os.Readlink(live); err == nil || !strings.Contains(err.Error(), "cannot be held") || lerr != nil || at != target {
						t.Fatalf("the hold = %v, the link leading to %q (%v); want it refused, nothing held", err, at, lerr)
					}
					return
				}
				if err != nil {
					t.Fatalf("the hold: %v", err)
				}
				if content == "" {
					if err := box.WriteFile(t.Context(), live, []byte("the run's")); err != nil {
						t.Fatalf("the run's own in its place: %v", err)
					}
				}
				if err := execOK(t.Context(), box, putBackHome(live, c.held(p), p.Box, ""), "putting back"); err != nil {
					t.Fatal(err)
				}
				if at, err := os.Readlink(live); err != nil || at != target {
					t.Errorf("after the put-back the link leads to %q (%v), want %q as it was", at, err, target)
				}
				if content != "" && readAt(target) != content {
					t.Errorf("after the put-back the person's file holds %q, want %q", readAt(target), content)
				}
			})
		}
	}
}

// EVERY HARNESS THAT HANDS CHECKOUTS NAMES ITS BOX IN ITS HOLD: a shared
// hold's entry is found again by its box's id ([sharedRelease]), and one with
// none would be any box's.
//
// Mutation: leave the box out of one harness's checkoutHome.
func TestEveryCheckoutHomeNamesItsBox(t *testing.T) {
	t.Parallel()
	const id = "box-of-the-run"
	p, seen := PathsFor(sandbox.NewFakeSandbox(id)), 0
	for _, h := range Registered() {
		c, ok := h.(interface {
			checkoutHome(paths Paths) checkoutHome
		})
		if !ok {
			continue
		}
		seen++
		if got := c.checkoutHome(p).box; got != id {
			t.Errorf("%s's hold names the box %q, want %q", h.Name(), got, id)
		}
	}
	if seen < 2 {
		t.Errorf("%d registered harnesses hand checkouts, want every one that does", seen)
	}
}

// publishingBox is a box whose script publishes itself ([Paths.JobScript]) the
// moment its start refuses it ([Paths.JobRefused]), and whose job is then gone.
type publishingBox struct {
	pathBox

	ended *[]int
}

func (b publishingBox) EndJob(_ context.Context, _ string, script int) error {
	*b.ended = append(*b.ended, script)
	return sandbox.ErrNotJobProcess
}

// A SCRIPT THAT BEGINS LATE IS ENDED OR REFUSED, NEVER MISSED: a start that
// failed refuses its job before it reads the script the job published, and the
// script publishes itself before it reads whether it was refused, so one of
// the two always sees the other. The stand-in `cat` publishes the script once
// the refusal stands; the stand-in `mv`, which publishes it, refuses the job.
//
// Mutations, each red: read the script before refusing the job; refuse
// nothing; read the refusal before publishing, or never.
func TestAScriptThatBeginsLateIsEndedOrRefused(t *testing.T) {
	t.Parallel()
	q := shellword.Quote
	stand := func(t *testing.T, name, body string) string {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		writeHostProgram(t, bin+"/"+name, []byte("#!/bin/sh\n"+strings.ReplaceAll(body, "REAL", q(real))+"\n"), 0o700)
		return bin
	}
	t.Run("published as it is refused", func(t *testing.T) {
		t.Parallel()
		boxes, paths := linkedBoxes(t, 1, filepath.Join(t.TempDir(), "settings.json"), false)
		p := paths[0]
		putAt(t, p.JobClaim(), "")
		bin := stand(t, "cat", "[ ! -e "+q(p.JobRefused())+" ] || echo '1 4242' > "+q(p.JobScript())+"\nexec REAL \"$@\"")
		var ended []int
		if err := (&Runner{harness: Copilot{}}).endBegun(t.Context(),
			publishingBox{pathBox{asHomeBox(boxes[0]), bin}, &ended}, p); err != nil {
			t.Fatal(err)
		}
		if len(ended) != 1 || ended[0] != 4242 {
			t.Errorf("the start asked %v to end, want the script that published itself as it was refused", ended)
		}
	})
	t.Run("refused as it publishes", func(t *testing.T) {
		t.Parallel()
		boxes, paths := linkedBoxes(t, 1, filepath.Join(t.TempDir(), "settings.json"), false)
		p := paths[0]
		putAt(t, p.WorkDir()+"/any", "")
		bin := stand(t, "mv", "REAL \"$@\" && : > "+q(p.JobRefused()))
		res, err := pathBox{asHomeBox(boxes[0]), bin}.Exec(t.Context(), "trap 'echo put-back' EXIT\n"+
			endPrologue(p, sandbox.JobStopGrace)+"echo harness\n", sandbox.ExecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode == 0 || res.Stdout != "" || !strings.Contains(res.Stderr, "this run's start failed before its script began") {
			t.Errorf("the refused script exited %d saying %q and %q, want it ended before its harness and its own put-back",
				res.ExitCode, res.Stdout, res.Stderr)
		}
		if got := readAt(p.JobScript()); !strings.HasPrefix(got, "1 ") {
			t.Errorf("the refused script published %q, want its pid", got)
		}
	})
}

// A RUN'S SCRIPT KEEPS ITS SHARED HOLDS LIVE: as it starts ([endPrologue]),
// the entry each of the run's records names is touched, so every other
// holder takes it as live, and an entry gone (released, or dropped as
// dead) is never made again; and so the staging its helper recorded building
// in beside a skills directory ([stagingRecord]). The refresher ends with the
// script.
//
// Mutations, each red: start no refresher; touch an entry that is gone into
// being; leave the recorded staging untouched.
func TestARunsScriptKeepsItsSharedHoldsLive(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "settings.json")
	putAt(t, target, `{"theme":"dark"}`)
	boxes, paths := linkedBoxes(t, 1, target, false)
	putAt(t, paths[0].CodexLiveConfig(), "model = \"gpt-5.2\"\n")
	for live, held := range map[string]string{paths[0].CopilotSettings(): paths[0].CopilotHeldSettings(),
		paths[0].CodexLiveConfig(): paths[0].CodexHomeConfig()} {
		if err := execOK(t.Context(), boxes[0], holdHomeShell(live, held, PathsFor(boxes[0]).Box, ""), "holding"); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(held string) string {
		return readAt(held+heldTarget) + heldShared + ".d/" + readAt(held+heldToken)
	}
	kept, gone := entry(paths[0].CopilotHeldSettings()), entry(paths[0].CodexHomeConfig())
	staging := filepath.Join(filepath.Dir(target), siblingStagings+paths[0].Box)
	putAt(t, staging+"/repo:s/SKILL.md", "BUILT")
	putAt(t, Copilot{}.checkoutHome(paths[0]).state+stagingRecord, staging+"\n")
	then := time.Now().Add(-time.Hour)
	for _, at := range []string{kept, staging} {
		if err := os.Chtimes(at, then, then); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	// THE GONE ONE'S RECORDS SORT FIRST (codex-… before copilot-…), so it is
	// passed over before the kept one is touched.
	k, b := shellword.Quote(kept), shellword.Quote(staging)
	// THE REFRESHER ALONE: a script whose entry is gone as it starts is refused
	// (TestARunWhoseHoldLapsedBeforeItsScriptIsRefused); one dropped later is
	// never made again.
	if !strings.Contains(endPrologue(paths[0], time.Second), heldRefresh(paths[0])) {
		t.Error("a run's script starts no refresher of its holds")
	}
	script := heldRefresh(paths[0]) + `i=0; until { [ "$(stat -c %Y ` + k + `)" -gt ` + fmt.Sprint(then.Unix()) +
		` ] && [ "$(stat -c %Y ` + b + `)" -gt ` + fmt.Sprint(then.Unix()) + ` ]; } || [ "$i" -ge 300 ]; do sleep 0.1; i=$((i+1)); done; [ "$i" -lt 300 ]`
	if err := execOK(t.Context(), boxes[0], script, "starting a run's script"); err != nil {
		t.Errorf("the run's script never touched its entry and its staging: %v", err)
	}
	if _, err := os.Lstat(gone); !os.IsNotExist(err) {
		t.Errorf("the run's script made an entry that was gone (%v)", err)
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
	writeHostProgram(t, bin+"/sleep", []byte("#!/bin/sh\n[ -e "+q(bin+"/said")+" ] || { : > "+q(bin+"/said")+"; echo > "+q(waits)+
		"; }\nexec "+q(real)+` "$@"`+"\n"), 0o700)
	// The line is read before the pipe closes: a reader gone first kills the
	// stand-in's echo by SIGPIPE, and the hold, under set -e, with it.
	waited := make(chan struct{})
	go func() {
		if f, err := os.Open(waits); err == nil {
			_, _ = f.Read(make([]byte, 1))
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
		done <- execOK(t.Context(), boxes[0], "PATH="+q(bin)+":$PATH; "+holdHomeShell(live, held, PathsFor(boxes[0]).Box, ""), "holding")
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
// not read as TOML, or that a run nested without end) gives its hold up at
// once, leaving the file as it was.
// Mutations, each red: read the file as it stands; keep a refused run's hold;
// say the value the file does not read for; read the nested one, which ends the test's process.
func TestACodexRunReadsThePersonsOwnConfigurationWhileAnotherRunHoldsIt(t *testing.T) {
	const person = "model = \"gpt-5.2\"\n"
	const written = "[mcp_servers.crewlet]\nurl = \"http://127.0.0.1:1/mcp\"\n"
	for _, tc := range []struct {
		name, person, refused string
	}{
		{"read", person, ""}, {"refused", "model = placeholdervalue\n", `(line 1, at the key "model")`},
		{"nested", person + "notify = " + strings.Repeat("[", 2_000_000), "(line 2: nested more than"},
	} {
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
				paths[1].CodexHomeConfig(), paths[1].Box, ""), "holding"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(written), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.refused != "" {
				_, err := NewCodex().Start(t.Context(), boxes[0], sandbox.RunRequest{Brief: "x"})
				if err == nil || !strings.Contains(err.Error(), "does not read as TOML "+tc.refused) ||
					strings.Contains(err.Error(), "placeholdervalue") {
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
				if err = execOK(t.Context(), boxes[0], paths[0].codexSettings().putBack(), "putting back"); err != nil {
					t.Fatal(err)
				}
			}
			if err := execOK(t.Context(), boxes[1], paths[1].codexSettings().putBack(), "putting back"); err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(target); err != nil || string(raw) != tc.person {
				t.Errorf("once both runs ended the file holds %.200q (%v), want the person's own %.200q", raw, err, tc.person)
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
		{"kimi-code", Paths.KimiMCPConfig, Paths.KimiHomeMCPConfig, kimiPutBackMCP, `{"home":1}`, `{"run":1}`},
		{"grok", Paths.GrokConfig, Paths.GrokConfigBox, grokPutBackConfig, "home = 1\n", "run = 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					p := Paths{Home: root + "/home"}
					dots := root + "/dots/" + filepath.Base(tc.live(p))
					putAt(t, dots, tc.home)
					linkTo(t, dots, tc.live(p))
					KilledHold(t, p, tc.live(p), tc.held(p), tc.owned)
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

// NO REMOVAL STARTS A PROGRAM FOR NOTHING: whatever a hold, a launch and the two ends have `rm` remove
// stands as it starts. Most of what they clear away is there only where a killed one left it, and a
// program for each was a third of all that they started.
//
// Mutations, each red: have [homeDel] start rm whatever stands; have [removeAny].
func TestNoRemovalStartsAProgramForNothing(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, layout := range []string{"a file", "a link", "no file"} {
			t.Run(layout, func(t *testing.T) {
				t.Parallel()
				h, launch, back := launchedHome(t, argv, layout)
				removals, idle := t.TempDir(), t.TempDir()
				told := numberedPrograms(t, []string{"rm"}, removals, ":", `for a; do case $a in -*) continue;; esac; `+
					`if [ -e "$a" ] || [ -L "$a" ]; then stands=1; fi; done; [ -n "${stands-}" ] || printf '%s' "$*" > `+idle+`/$n`)
				for _, c := range []struct{ name, script string }{
					{"the launch", launch},
					{"the put-back", back},
					{"the next hold", holdHomeShell(h.live, h.held, "box", "")},
					{"its launch", launch},
					{"its clear", "che=1 chl=1; " + back},
				} {
					if code, said := h.runs(told + c.script); code != 0 {
						t.Fatalf("%s exited %d saying %q", c.name, code, said)
					}
					names, err := filepath.Glob(idle + "/*")
					h.do(err)
					for _, at := range names {
						t.Errorf("%s had rm remove what was not there: %q", c.name, readAt(at))
						h.do(os.Remove(at))
					}
				}
				if all, err := os.ReadDir(removals); err != nil || len(all) == 0 {
					t.Errorf("the premise: the scripts removed something, and rm was stood in for (%v)", err)
				}
			})
		}
	})
}
