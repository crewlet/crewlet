package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// tried runs script, one of the run's own, in its work directory, and is what
// it said and how it ended.
func (r copyRun) tried(t *testing.T, script string) (string, error) {
	t.Helper()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	cmd := exec.CommandContext(t.Context(), sh, "-c", "cd "+shellword.Quote(r.work)+" || exit 1\n"+script)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// launched is the run's gate, which may fail.
func (r copyRun) launched(t *testing.T) (string, error) {
	t.Helper()
	return r.tried(t, codexRepoGateScript(t, r.p, r.work))
}

// cleared is the run's end, or the next clear in its box, which may fail.
func (r copyRun) cleared(t *testing.T) (string, error) {
	t.Helper()
	return r.tried(t, Codex{}.checkoutHome(r.p).restore())
}

// closed gives path mode for the length of the case, or fails it as root's.
func closed(t *testing.T, path string, mode, was os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, was) })
}

// WHAT ANOTHER BOX LEFT STOPS NO LAUNCH, NOR THE CLEAR BEFORE IT: a directory
// whose records this box cannot write beside, whatever stands there, and a
// copy with a file it cannot read, its own dead run's too, are said and passed,
// and what stands there stays; the run's own skill is left out where nothing
// can be held for it. All of it is said in Crewlet's own words, a file once.
//
// Mutations, each red: fail for a lock not had though the run has no entry;
// fail for a copy that stays; take what cannot be read for a removal that failed;
// leave the shell to say it.
func TestACopyThisBoxCannotTakeOutStopsNoLaunch(t *testing.T) {
	t.Parallel()
	const unlocked, leftOut = "was not looked over for the run's copied skills", "/repo/.codex/skills/s is left out"
	for name, c := range map[string]struct {
		before func(t *testing.T, shared string, runs []copyRun)
		clear  []string            // what the clear says, nothing where none
		launch []string            // what the launch says
		stays  map[string][]string // each copy's files after both
	}{
		"a closed directory, nothing there": {
			before: func(t *testing.T, shared string, _ []copyRun) { closed(t, filepath.Dir(shared), 0o500, 0o700) },
			launch: []string{leftOut},
		},
		"a closed directory, a live run's copy": {
			before: func(t *testing.T, shared string, runs []copyRun) {
				runs[0].start(t)
				closed(t, filepath.Dir(shared), 0o500, 0o700)
			},
			clear: []string{unlocked}, launch: []string{unlocked, leftOut},
			stays: map[string][]string{"repo:s": {".crewlet-copy", "SKILL.md", "notes", "sub/data"}},
		},
		"a closed directory, what a skill's script made": {
			before: func(t *testing.T, shared string, runs []copyRun) {
				runs[0].start(t)
				putAt(t, shared+"/repo:s/__pycache__/s.pyc", "CACHE")
				runs[0].end(t)
				closed(t, filepath.Dir(shared), 0o500, 0o700)
			},
			clear: []string{unlocked}, launch: []string{unlocked, leftOut},
			stays: map[string][]string{"repo:s": {"__pycache__/s.pyc"}},
		},
		"a dead run's copy with a file closed to this box": {
			before: func(t *testing.T, shared string, runs []copyRun) {
				putAt(t, runs[0].work+"/repo/.codex/skills/other/SKILL.md", "---\nname: other\ndescription: O.\n---\n")
				putAt(t, runs[0].work+"/repo/.codex/skills/other/closed", "C")
				runs[0].start(t)
				closed(t, shared+"/repo:other/closed", 0, 0o600)
				runs[0].lapse(t)
			},
			clear: []string{"/repo:other/closed cannot be read, so it stays"},
			stays: map[string][]string{"repo:other": {"closed"}, "repo:s": {".crewlet-copy", "SKILL.md", "notes", "sub/data"}},
		},
		"the box's own dead run's copy with one": {
			before: func(t *testing.T, shared string, runs []copyRun) {
				runs[1].start(t)
				closed(t, shared+"/repo:s/notes", 0, 0o600)
			},
			clear: []string{"/repo:s/notes cannot be read, so it stays"}, launch: []string{leftOut},
			stays: map[string][]string{"repo:s": {"notes"}},
		},
		"the box's own dead run's copy, its list closed": {
			before: func(t *testing.T, shared string, runs []copyRun) {
				runs[1].start(t)
				closed(t, shared+copyLists+"/repo:s", 0, 0o600)
			},
			clear: []string{"cannot be read, so all of it stays"}, launch: []string{"cannot be read, so all of it stays", leftOut},
			stays: map[string][]string{"repo:s": {".crewlet-copy", "SKILL.md", "notes", "sub/data"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE", "ONE")
			c.before(t, shared, runs)
			for _, step := range []struct {
				name string
				run  func(*testing.T) (string, error)
				want []string
			}{{"clear", runs[1].cleared, c.clear}, {"launch", runs[1].launched, c.launch}} {
				said, err := step.run(t)
				if err != nil {
					t.Errorf("the %s failed: %v\n%s", step.name, err, said)
				}
				for _, want := range step.want {
					if strings.Count(said, want) != 1 {
						t.Errorf("the %s said %q, want %q once", step.name, said, want)
					}
				}
				if step.name == "clear" && len(step.want) == 0 && said != "" {
					t.Errorf("the clear said %q, want nothing", said)
				}
				if step.name == "launch" && strings.Contains(said, "cannot be read, so it stays") {
					t.Errorf("the launch said %q, want what the clear said of the file not said again", said)
				}
				for line := range strings.Lines(said) {
					if !strings.HasPrefix(line, "crewlet: ") && !strings.HasPrefix(line, "notehelper: ") && !strings.HasPrefix(line, "hk=") {
						t.Errorf("the %s said %q, want no words but Crewlet's own", step.name, line)
					}
				}
			}
			got := map[string][]string{}
			entries, err := os.ReadDir(shared)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				got[e.Name()] = copyNames(t, shared+"/"+e.Name())
			}
			if len(got) != len(c.stays) {
				t.Errorf("the skills hold %q, want %q", got, c.stays)
			}
			for name, want := range c.stays {
				if !slices.Equal(got[name], want) {
					t.Errorf("%s holds %q, want %q", name, got[name], want)
				}
			}
		})
	}
}

// copyNames is every file under dir by its path there, unread.
func copyNames(t *testing.T, dir string) (names []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		names = append(names, rel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return names
}

// A RUN'S OWN HOLD THAT CANNOT BE GIVEN UP FAILS ITS CLEAR AND THE NEXT LAUNCH
// IN ITS BOX, saying so, and keeps its records, by which the first clear that
// can gives it up, leaving nothing.
//
// Mutations, each red: pass a lock not had whoever's the entry is; pass an
// entry that was not removed.
func TestARunsOwnHoldNotGivenUpFailsItsClear(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at   func(shared string) string
		want string
	}{
		"no lock can be written": {filepath.Dir, "was not looked over for the run's copied skills"},
		"its entry cannot go":    {func(shared string) string { return shared + heldShared + ".d" }, "was not given up"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE")
			runs[0].start(t)
			at, entry := c.at(shared), runs[0].entry()
			closed(t, at, 0o500, 0o700)
			for i, step := range []func(*testing.T) (string, error){runs[0].cleared, runs[0].launched} {
				if said, err := step(t); err == nil || !strings.Contains(said, c.want) {
					t.Errorf("step %d answered %v and said %q, want it failed for the run's own hold", i, err, said)
				}
			}
			if readAt(entry) == "" || readAt(runs[0].p.CodexRepoSkills()+heldToken) == "" {
				t.Error("the run's entry or its record went though the hold stands")
			}
			if err := os.Chmod(at, 0o700); err != nil { //nolint:gosec // a directory, opened again
				t.Fatal(err)
			}
			if said, err := runs[0].cleared(t); err != nil || said != "" {
				t.Errorf("the clear of a hold that can go answered %v and said %q", err, said)
			}
			if left := sharedCopiesLeft(t, shared); len(left) != 0 {
				t.Errorf("after it %q are left", left)
			}
		})
	}
}
