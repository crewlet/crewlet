package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// underEveryShell runs row under each shell a box may run its scripts by, the
// argv that takes `-c` handed to it.
func underEveryShell(t *testing.T, row func(t *testing.T, argv []string)) {
	t.Helper()
	for _, shell := range []string{"dash", "bash", "busybox", "mksh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			argv := []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it",
				"install "+shell+", as ci.yml does")}
			if shell == "busybox" {
				argv = append(argv, "sh")
			}
			row(t, argv)
		})
	}
}

// saidUnder runs cmd under the shell argv names, bin's programs standing in
// ([standIns]), answering its exit status, its output and its error stream.
func saidUnder(t *testing.T, argv []string, bin, cmd string) (code int, out, stderr string) {
	t.Helper()
	c := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], "-c", standIns(t, bin)+cmd)...) //nolint:gosec // the case's own shell
	c.Dir = t.TempDir()
	var o, e strings.Builder
	c.Stdout, c.Stderr = &o, &e
	var exit *exec.ExitError
	if err := c.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return c.ProcessState.ExitCode(), o.String(), e.String()
}

// A PUT-BACK BESIDE ANOTHER RUN'S HOLD SAYS NOTHING OF A HOLD ITS OWN BOX NEVER
// TOOK: every clear puts back every harness's files, so it meets the shared
// holds of other boxes' live runs, and only a run whose own records stand can
// have lost an entry. One whose entry went still says so.
//
// Mutations, each red: say it whatever records stand; never say it.
func TestAPutBackBesideAnotherRunsHoldSaysNothing(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		const person, runs = `{"theme":"dark"}`, `{"theme":"run"}`
		s := newSharedBoxes(t, 2, person)
		back := func(i int) (int, string) {
			code, _, stderr := saidUnder(t, argv, "", "chl=1; "+putBackHome(s.paths[i].CopilotSettings(),
				s.paths[i].CopilotHeldSettings(), s.paths[i].Box, sandbox.HomeLeftSettings))
			return code, stderr
		}
		s.hold(0)
		putAt(t, s.target, runs)
		if code, said := back(1); code != 0 || said != "" {
			t.Errorf("the clear of a box that held nothing exited %d saying %q, want nothing said", code, said)
		}
		if got := s.entries(); len(got) != 1 || readAt(s.target) != runs {
			t.Errorf("it left the entries %q and the file %q, want the other run's hold as it stood", got, readAt(s.target))
		}
		own := s.entries()[0]
		s.hold(1)
		if err := os.Remove(own); err != nil {
			t.Fatal(err)
		}
		if code, said := back(0); code != 0 || !strings.Contains(said, "was no longer held by the run") || strings.Contains(said, "lapsed") {
			t.Errorf("the put-back of a run whose entry went exited %d saying %q, want it said, and no reason it cannot know", code, said)
		}
	})
}

// A TAKE WHOSE TOKEN IS NOT WRITTEN FAILS AT ONCE, naming the write: a full
// disk makes no lock however long the take polls, and no lock stands to blame.
// While a lock does stand the take waits on it. The stand-in `od` names the
// token, whose file leads to /dev/full; the stand-in `sleep` lets the other
// take's lock go.
//
// Mutations, each red: poll on after a write that failed; fail though another
// take's lock stands.
func TestATakeWhoseTokenIsNotWrittenFailsAtOnce(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, stands := range []bool{false, true} {
			r := newLockRig(t, map[bool]string{true: "another-take"}[stands])
			q := shellword.Quote
			bin := r.stand(map[string]string{"od": "echo ' c0 ff ee 00 c0 ff ee 00'", "sleep": "rm -f " + q(r.k+".lock")},
				map[bool][]string{false: {"sleep"}}[stands]...)
			token := r.k + ".lockn.c0ffee00c0ffee00"
			if err := os.Symlink("/dev/full", token); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := saidUnder(t, argv, bin, "k="+q(r.k)+"; ( "+heldLock("the test's hold")+"; echo held )")
			polls := strings.Count(readAt(bin+"/calls-sleep"), "\n")
			if stands && (code != 0 || out != "held\n" || polls != 1) {
				t.Errorf("beside another take's lock it exited %d after %d polls (%q), want it waited on and taken",
					code, polls, stderr)
			}
			if !stands && (code == 0 || !strings.Contains(stderr, token+" could not be written")) {
				t.Errorf("with no lock standing it exited %d after %d polls saying %q, want it failed at once naming %s",
					code, polls, stderr, token)
			}
			r.left()
		}
	})
}

// THE LOCK MADE WHERE NO HARD LINK IS TAKEN IS MADE EXCLUSIVELY: a lock another
// take made between this one's look and its create stays that take's, and is
// waited on. The stand-in `ln` links nothing, and makes the other's lock as
// the take asks whether the directory takes a link at all; the stand-in
// `sleep` keeps what the lock then holds and lets it go.
//
// Mutation: create the lock without `set -C`, and it holds both takes at once.
func TestTheLockMadeWithoutALinkIsMadeExclusively(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		r := newLockRig(t, "")
		q := shellword.Quote
		lock, once, saw := r.k+".lock", r.dir+"/once", r.dir+"/saw"
		bin := r.stand(map[string]string{
			"ln": `case $2 in *.l) [ -e ` + q(once) + ` ] || { : > ` + q(once) + `; printf another-take > ` + q(lock) +
				`; };; esac; exit 1`,
			"sleep": "cp " + q(lock) + " " + q(saw) + "; rm -f " + q(lock)})
		code, out, stderr := saidUnder(t, argv, bin, "k="+q(r.k)+"; ( "+heldLock("the test's hold")+`; cat "$k.lock" )`)
		if got := readAt(saw); got != "another-take" {
			t.Errorf("as the take polled the lock held %q, want the other take's", got)
		}
		if code != 0 || len(out) != 16 {
			t.Errorf("once the other let go the take exited %d holding %q (%q), want its own token", code, out, stderr)
		}
		r.left()
	})
}

// A HOLD THAT CANNOT MARK THAT THE HOME HAS NO FILE SAYS WHAT FAILED, as every
// other step of it does. The stand-in `cat`, run as the hold reads its lock
// back, puts a link leading nowhere at the mark, where no shell makes a file.
//
// Mutation: fail with no words.
func TestAHoldThatCannotMarkNoneSaysSo(t *testing.T) {
	t.Parallel()
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		target := t.TempDir() + "/settings.json"
		_, paths := linkedBoxes(t, 1, target, true)
		q := shellword.Quote
		none := target + heldShared + heldNone
		bin := newLockRig(t, "").stand(map[string]string{"cat": "[ -L " + q(none) + " ] || ln -s /nowhere/at/all " + q(none) +
			"\nexec " + q(cat) + ` "$@"`})
		code, _, stderr := saidUnder(t, argv, bin, holdHomeShell(paths[0].CopilotSettings(), paths[0].CopilotHeldSettings(),
			paths[0].Box))
		if code == 0 || !strings.Contains(stderr, none+" could not be made") {
			t.Errorf("the hold exited %d saying %q, want it failed naming %s", code, stderr, none)
		}
	})
}

// A FAILED START TAKES THE WRAPPER'S MARK ALONE FOR ITS JOB'S END: a script
// that launches its harness again marks the first one over ([harnessOver])
// while it goes on, so its record is read, to be asked to end. A mark with no
// script to ask reads as neither ended nor never begun.
//
// Mutations, each red: take any mark for the end; read none.
func TestARefusedJobHasEndedOnlyByItsWrappersMark(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, c := range []struct{ name, marker, script, want string }{
			{"nothing published", "", "", ""},
			{"a script published", "", "1 4242\n", "1 4242"},
			{"a script between two harnesses", harnessOver + "\n", "1 4242\n", "1 4242"},
			{"the wrapper's mark", "0\n", "1 4242\n", "done"},
			{"a harness over and no script", harnessOver + "\n", "", harnessOver},
		} {
			p := PathsFor(sandbox.NewFakeSandbox("box"))
			p.Home = t.TempDir()
			putAt(t, p.WorkDir()+"/any", "")
			for file, body := range map[string]string{p.Done(): c.marker, p.JobScript(): c.script} {
				if body != "" {
					putAt(t, file, body)
				}
			}
			code, out, stderr := saidUnder(t, argv, "", refuseJob(p))
			if code != 0 || strings.TrimSpace(out) != c.want {
				t.Errorf("%s: read as %q (exit %d, %q), want %q", c.name, out, code, stderr, c.want)
			}
			if _, err := os.Stat(p.JobRefused()); err != nil {
				t.Errorf("%s: the job was not refused: %v", c.name, err)
			}
		}
	})
}

// A JOB OVER ITS HARNESS THAT NAMES NO SCRIPT KEEPS THE HOLD: nothing says
// whether another harness runs, so a start that failed puts nothing back.
//
// Mutation: read it as a job that never reached its script.
func TestAJobWithNoScriptToAskKeepsItsHold(t *testing.T) {
	t.Parallel()
	boxes, paths := linkedBoxes(t, 1, t.TempDir()+"/settings.json", false)
	putAt(t, paths[0].Done(), harnessOver+"\n")
	err := (&Runner{harness: Copilot{}}).endBegun(context.WithoutCancel(t.Context()), boxes[0], paths[0])
	if err == nil || !strings.Contains(err.Error(), "names no script to end") {
		t.Errorf("the job read as ended (%v), want it said that no script could be asked", err)
	}
}

// A PUT-BACK DECIDES ON ONE READING OF THE FILE, through its link, whether the
// hold is shared or a copy of the run's own (a directory that takes no new
// file): what the person writes once it was read as unchanged stays, and
// nothing is held of it.
//
// Mutations, each red: write the file back whatever it holds; read it again
// before writing.
func TestAPutBackDecidesOnOneReadingOfTheFile(t *testing.T) {
	t.Parallel()
	od := prereqtest.OnPath(t, "od", "the case's od runs it", "install coreutils")
	underEveryShell(t, func(t *testing.T, argv []string) {
		for how, dir := range map[string]os.FileMode{"held shared": 0o700, "held as a copy of its own": 0o500} {
			t.Run(how, func(t *testing.T) {
				t.Parallel()
				const person, later = `{"theme":"dark"}`, `{"theme":"later"}`
				s := newSharedBoxes(t, 1, person)
				if err := os.Chmod(filepath.Dir(s.target), dir); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(s.target), 0o700) })
				s.hold(0)
				p, bin := s.paths[0], t.TempDir()
				live := p.CopilotSettings()
				putAt(t, bin+"/od", "#!/bin/sh\n"+shellword.Quote(od)+` "$@" || exit; for a; do :; done; if [ "$a" -ef `+
					shellword.Quote(live)+` ]; then echo read >> `+shellword.Quote(bin+"/calls-od")+`; printf %s `+
					shellword.Quote(later)+` > `+shellword.Quote(s.target)+"; fi\n")
				if err := os.Chmod(bin+"/od", 0o700); err != nil { //nolint:gosec // a program
					t.Fatal(err)
				}
				code, _, said := saidUnder(t, argv, bin, putBackHome(live, p.CopilotHeldSettings(), p.Box, sandbox.HomeLeftSettings))
				if code != 0 || said != "" {
					t.Errorf("the put-back exited %d saying %q, want it quiet", code, said)
				}
				if got := readAt(bin + "/calls-od"); got != "read\n" {
					t.Errorf("the put-back read the file %q, want once", got)
				}
				if got := readAt(s.target); got != later {
					t.Errorf("the file holds %q, want what was written once it was read: %q", got, later)
				}
				if left, _ := filepath.Glob(p.CopilotHeldSettings() + "*"); len(left) != 0 || len(sharedLeft(t, s.target)) != 0 {
					t.Errorf("still held after the put-back: %q", left)
				}
			})
		}
	})
}

// AN EDIT TAKEN BACK IS SAID ONLY WHERE THE RUN HOLDING THE FILE IS DEAD, UNDER
// EVERY SHELL A BOX MAY RUN: by a clear, and by another box's hold that drops
// the dead holder; a run that ends is alive, and its harness may have written
// the file last, beside a dead holder too.
//
// Mutations, each red: say it at every put-back; at none; at the clear alone; at
// an end that drops a dead holder.
func TestAnEditTakenBackIsSaidOnlyForADeadHolder(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for name, c := range map[string]struct {
			by     int
			first  string
			beside bool // another box's holder, dead
			told   bool
		}{"the clear": {0, "chl=1; che=1; ", false, true}, "the run's own end": {0, "", false, false},
			"another box's hold": {1, "", false, true}, "the clear, beside a dead holder": {0, "chl=1; che=1; ", true, true},
			"the run's own end, beside a dead holder": {0, "", true, false}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				const person = `{"theme":"dark"}`
				s := newSharedBoxes(t, 2, person)
				s.hold(0)
				p := s.paths[c.by]
				cmd := putBackHome(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, sandbox.HomeLeftSettings)
				if c.by == 1 {
					cmd = holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box)
					if err := os.Remove(s.paths[0].CopilotHeldSettings() + heldToken); err != nil { // or it is known live by it
						t.Fatal(err)
					}
				}
				if c.beside {
					s.hold(1)
					if err := os.Remove(s.paths[1].CopilotHeldSettings() + heldToken); err != nil {
						t.Fatal(err)
					}
				}
				for _, entry := range s.entries() {
					aged(t, entry, 2*heldLapseSeconds*time.Second)
				}
				putAt(t, s.target, `{"theme":"since"}`)
				code, _, said := saidUnder(t, argv, "", c.first+cmd)
				if code != 0 || strings.Contains(said, "changed after the run") != c.told {
					t.Errorf("exit %d saying %q; want the edit told: %v", code, said, c.told)
				}
				if got := readAt(s.target); got != person {
					t.Errorf("the file holds %q, want the person's own %q", got, person)
				}
			})
		}
	})
}

// noRoom begins a script no file of which may grow past a block (512 bytes, bash's 1024): a longer
// one is cut short there, its write failing (EFBIG, signal 25 ignored), as on a disk that is full.
const noRoom = "trap '' 25; ulimit -f 1; "

// beginningOf is whether got is a beginning of whole, and not all of it.
func beginningOf(got, whole string) bool {
	return got != "" && len(got) < len(whole) && strings.HasPrefix(whole, got)
}

// THE PERSON'S OWN HOME FILE STAYS HELD WHERE IT COULD NOT GO BACK, UNDER EVERY SHELL
// A BOX MAY RUN: a launch that fails as it gives it back for a dead run, its
// beginning in the file by then, leaves the shared copy whole, and the next launch gives
// that back and holds it, never what stands in the file.
//
// Mutation: remove the dead run's entry before the person's own is back.
func TestAPersonsFileThatCouldNotGoBackStaysHeld(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		const run = `{"run":1}`
		person := `{"theme":"dark"` + strings.Repeat(" ", 4<<10) + "}"
		s := newSharedBoxes(t, 2, person)
		s.hold(0)
		if err := os.Remove(s.paths[0].CopilotHeldSettings() + heldToken); err != nil { // or it is known live by it
			t.Fatal(err)
		}
		putAt(t, s.target, run)
		aged(t, s.entries()[0], 2*heldLapseSeconds*time.Second)
		p := s.paths[1]
		code, _, said := saidUnder(t, argv, "", noRoom+holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box))
		if code == 0 || !strings.Contains(said, "was not put back") || !beginningOf(readAt(s.target), person) {
			t.Fatalf("the premise: the hold ended %d saying %q, the file reading %.40q", code, said, readAt(s.target))
		}
		if kept := readAt(s.target + heldShared); kept != person || len(s.entries()) != 1 {
			t.Errorf("past it the shared copy reads %q beside %d entries, want the person's own and the dead run's entry",
				kept, len(s.entries()))
		}
		s.back(1, true)
		s.hold(1)
		if got := readAt(p.CopilotHeldSettings()); got != person || readAt(s.target) != person {
			t.Errorf("the next launch holds %q, the file reading %q, want the person's own %q", got, readAt(s.target), person)
		}
	})
}
