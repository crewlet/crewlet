package executor

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A PUT-BACK RUN BY ITS SCRIPT'S EXIT TRAP LETS ITS LOCK GO, by itself or
// stopped at a step that failed, and the file's next hold waits for none:
// busybox runs no EXIT trap of a subshell started inside a script's own, so the
// put-back releases the lock as a step of its own.
//
// Mutations, each red: release it by the subshell's trap alone, or run the
// put-back's steps in the subshell that holds the lock (busybox leaves it); keep
// that subshell's EXIT trap past the release (mksh says nothing of a failure).
func TestAPutBackInAnExitTrapLetsItsLockGo(t *testing.T) {
	t.Parallel()
	const person, runs = `{"theme":"dark"}`, `{"theme":"run"}`
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, c := range []struct{ name, said string }{
			{"by itself", ""},
			{"its shared copy unread", "was not put back from"},
			{"its shared copy lost", "what held it is no file"},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := newSharedBoxes(t, 2, person)
				s.hold(0)
				putAt(t, s.target, runs)
				shared, bin := s.target+heldShared, ""
				switch c.said {
				case "was not put back from":
					bin = newLockRig(t, "").stand(map[string]string{"cat": `case $1 in *` + heldShared + `) exit 1;; esac; exec ` +
						shellword.Quote(cat) + ` "$@"`})
				case "what held it is no file":
					if err := errors.Join(os.Remove(shared), os.Mkdir(shared, 0o700)); err != nil {
						t.Fatal(err)
					}
				}
				_, _, stderr := saidUnder(t, argv, bin, "put() { "+putBackHome(s.paths[0].CopilotSettings(),
					s.paths[0].CopilotHeldSettings(), s.paths[0].Box, sandbox.HomeLeftSettings)+"; }; trap put EXIT; exit 0")
				if (c.said == "") != (stderr == "") || !strings.Contains(stderr, c.said) {
					t.Fatalf("the put-back said %q, want %q", stderr, c.said)
				}
				if lock := shared + ".lock"; readAt(lock) != "" {
					t.Errorf("the put-back left its lock %s", lock)
				}
				if c.said != "" {
					// WHAT IT COULD NOT PUT BACK STAYS HELD, for the next run's clear.
					if _, err := os.Stat(s.paths[0].CopilotHeldSettings()); err != nil {
						t.Errorf("the run's own copy went though its file was not put back: %v", err)
					}
					return
				}
				if left := sharedLeft(t, s.target); readAt(s.target) != person || len(left) != 0 {
					t.Errorf("after the put-back the file holds %q beside %q, want the person's own alone", readAt(s.target), left)
				}
				bin = newLockRig(t, "").stand(map[string]string{"sleep": "exit 1"}, "sleep")
				if code, _, stderr := saidUnder(t, argv, bin, holdHomeShell(s.paths[1].CopilotSettings(),
					s.paths[1].CopilotHeldSettings(), s.paths[1].Box)); code != 0 {
					t.Errorf("the next hold exited %d: %s", code, stderr)
				}
			})
		}
	})
}

// THE END OF A RUN'S COPIED SKILLS LETS ITS LOCK GO TOO, run by its script's EXIT
// trap or inside a signal's, and where the run's own hold could not be given up.
//
// Mutations, each red: release the lock by the subshell's trap alone, at the
// last step (busybox leaves it, and bash inside a signal's trap) or where the
// hold stays.
func TestTheEndOfCopiedSkillsInATrapLetsItsLockGo(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for how, end := range map[string]string{
			"its script's end": "exit 0",
			"a signal":         "quit() { trap - EXIT TERM; put; exit 143; }; trap quit TERM; kill -s TERM $$",
		} {
			for _, stays := range []bool{false, true} {
				t.Run(how+map[bool]string{true: ", its hold staying"}[stays], func(t *testing.T) {
					shared, runs := copyRuns(t, "ONE")
					runs[0].start(t)
					want := ""
					if stays {
						closed(t, shared+heldShared+".d", 0o500, 0o700)
						want = "was not given up"
					}
					_, _, said := saidUnder(t, argv, "", "cd "+shellword.Quote(runs[0].work)+" || exit 1\nput() { "+
						Codex{}.checkoutHome(runs[0].p).restore()+"; }; trap put EXIT; "+end)
					if (want == "") != (said == "") || !strings.Contains(said, want) {
						t.Errorf("the end said %q, want %q", said, want)
					}
					if lock := shared + heldShared + ".lock"; readAt(lock) != "" {
						t.Errorf("the end left its lock %s", lock)
					}
					if left := sharedCopiesLeft(t, shared); !stays && len(left) != 0 {
						t.Errorf("after the end %q are left", left)
					}
				})
			}
		}
	})
}

// A STOP AT ANY STEP OF A PUT-BACK LEAVES NO LOCK, sent to the whole job as a
// teardown's is: the script's put-back after it takes the lock at once, within
// the few seconds the job is given, and the person's own is back. The signal
// goes out at each program the put-back runs, in turn.
//
// Mutations, each red: set the lock's traps once it is taken; release it on a
// signal by the EXIT trap alone.
func TestAStopAtAnyStepOfAPutBackLeavesNoLock(t *testing.T) {
	t.Parallel()
	const person, runs = `{"theme":"dark"}`, `{"theme":"run"}`
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, end := range []string{"put; trap - EXIT TERM; exit 0", "exit 0"} {
			for step := 1; ; step++ {
				s := newSharedBoxes(t, 1, person)
				s.hold(0)
				putAt(t, s.target, runs)
				var script strings.Builder
				script.WriteString("step() { echo >> steps; [ $(($(command wc -l < steps))) != " + strconv.Itoa(step) +
					` ] || kill -s TERM -- "-$$"; }; sleep() { echo >> slept; }` + "\n")
				for _, program := range []string{"cat", "cp", "date", "ln", "mkdir", "mv", "od", "readlink", "rm", "rmdir", "stat", "uname"} {
					script.WriteString(program + "() { step; command " + program + ` "$@"; }` + "\n")
				}
				script.WriteString("put() { " + putBackHome(s.paths[0].CopilotSettings(), s.paths[0].CopilotHeldSettings(),
					s.paths[0].Box, sandbox.HomeLeftSettings) + "; }\nquit() { trap - EXIT TERM; put; exit 143; }\n" +
					"trap put EXIT; trap quit TERM\n" + end + "\n")
				dir := t.TempDir()
				cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], "-c", script.String())...) //nolint:gosec // the case's own shell
				cmd.Dir, cmd.SysProcAttr = dir, &syscall.SysProcAttr{Setpgid: true}
				said, _ := cmd.CombinedOutput()
				code, stopped := cmd.ProcessState.ExitCode(), strings.Count(readAt(dir+"/steps"), "\n") >= step
				if want := map[bool]int{true: 143, false: 0}[stopped]; code != want {
					t.Errorf("%q stopped at step %d (%v) exited %d, want %d: %s", end, step, stopped, code, want, said)
				}
				if polls := strings.Count(readAt(dir+"/slept"), "\n"); polls != 0 {
					t.Errorf("%q stopped at step %d waited %d polls for its own lock", end, step, polls)
				}
				if lock := s.target + heldShared + ".lock"; readAt(lock) != "" || readAt(s.target) != person {
					t.Errorf("%q stopped at step %d left the lock %q and the file %q, want no lock and the person's own",
						end, step, readAt(lock), readAt(s.target))
				}
				if !stopped {
					if step < 10 {
						t.Fatalf("the put-back ran %d programs, too few for one", step-1)
					}
					break
				}
			}
		}
	})
}

// A LOOP BESIDE A SCRIPT ENDS WITH IT THOUGH NOTHING REAPED IT: a script killed
// under a parent that never waits for it is a zombie, which `kill -0` takes for
// running, and its loops would poll for as long as the box stands; a hold's
// refresher would keep a dead run's hold live. The test is that parent.
//
// Mutation: ask `kill -0` whether the script runs, in either.
func TestALoopEndsWithItsScriptThoughNothingReapedIt(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		p := Paths{Home: t.TempDir()}
		putAt(t, p.JobScript(), "")
		idle, _ := watcher("loop", watcherIdle)
		mark := shellword.Quote(p.HeldRefresh())
		for name, loop := range map[string]string{
			"a watcher":          goneFunction + idle,
			"a hold's refresher": heldRefresh(p) + "read -r loop _ < " + mark + " || :\n",
		} {
			cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], "-c", loop+`echo "$loop"; kill -s KILL $$`)...) //nolint:gosec // the case's own shell
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			said, err := bufio.NewReader(out).ReadString('\n')
			pid, notPID := strconv.Atoi(strings.TrimSpace(said))
			if err != nil || notPID != nil || pid <= 1 {
				t.Fatalf("%s: the script named its loop %q (%v)", name, said, err)
			}
			if !procgrouptest.AwaitGone(t, pid, time.Minute) {
				t.Errorf("%s, pid %d, runs on after its script was killed and not reaped", name, pid)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			_ = cmd.Wait()
		}
	})
}

// NO RUN'S SCRIPT ASKS `kill -0` WHETHER IT RUNS ITSELF, which only a loop
// beside it asks ([goneFunction]).
//
// Mutation: have any loop of any harness ask so.
func TestNoLoopTakesAnUnreapedScriptForRunning(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		// Bounded, so Codex's script starts its helper, and the loop beside it.
		req := sandbox.RunRequest{Brief: "x", Limits: sandbox.Limits{MaxTurns: 1}}
		for _, session := range []Session{h.Session(req), {ID: "0b5e0000-0000-4000-8000-0000000000a1", Continues: true}} {
			if script := h.Script(req, session, Paths{Home: "/box"}, ""); strings.Contains(script, "kill -0 $$") {
				t.Errorf("%s's script asks `kill -0 $$`", h.Name())
			}
		}
	}
}
