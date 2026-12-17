package sandbox_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/kubetest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// sweptBoxes are the boxes whose job a sweep ends, each with processes of its
// own.
func sweptBoxes(t *testing.T) map[string]func(t *testing.T) sandbox.Sandbox {
	t.Helper()
	return map[string]func(t *testing.T) sandbox.Sandbox{
		"container": func(t *testing.T) sandbox.Sandbox {
			return sandbox.ContainerBoxOn(t, kubetest.NewContainer(t).Exec())
		},
		"kubernetes": func(t *testing.T) sandbox.Sandbox { return newKube(t).kubeBox(t, sandbox.Spec{}) },
	}
}

// idles is a script that says its pid in file once it is set up and runs on.
// It starts nothing that a stop could catch half made ([heldJob]).
func idles(file string) string {
	hold := shellword.Quote(file + ".hold")
	return "mkfifo " + hold + " && exec 3<> " + hold + " && echo $$ > " + shellword.Quote(file) + " && read x <&3"
}

// pidOnceIn is the pid a script says in file, waited for.
func pidOnceIn(t *testing.T, file string) int {
	t.Helper()
	var pid int
	kubePoll(t, func() bool {
		raw, err := os.ReadFile(file) //nolint:gosec // the case's own file
		if err != nil || !strings.HasSuffix(string(raw), "\n") {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil
	}, "nothing said its pid in "+file)
	return pid
}

// runs reports whether pid is a living process, with its state.
func runs(t *testing.T, pid int) (bool, string) {
	t.Helper()
	proc, found, err := procgroup.Inspect(pid)
	if err != nil {
		t.Fatalf("reading pid %d: %v", pid, err)
	}
	return found && !proc.Zombie, fmt.Sprintf("%+v", proc)
}

// startIn starts script as box's job.
func startIn(t *testing.T, box sandbox.Sandbox, script string) string {
	t.Helper()
	job, err := box.StartBackground(t.Context(), "/bin/sh -c "+shellword.Quote(script)+" > /dev/null 2>&1",
		sandbox.ExecOptions{Cwd: box.Home()})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	return job
}

// EVERY PROCESS A JOB STARTED ENDS WITH IT, AND NO OTHER, in a container and in
// a pod: whatever it did to leave the job, while the job runs and once it is
// over. A setup command's server, what that starts during the job, and an exec
// of the engine's during it run on.
//
// Mutation: end the job's process group alone, and each detached process
// outlives it; spare no process older than the job or no exec, and what the
// server started or the exec goes too.
func TestEveryProcessAJobStartedEndsWithItAndNoOther(t *testing.T) {
	t.Parallel()
	for kind, newBox := range sweptBoxes(t) {
		for name, detach := range map[string]string{
			"a session of its own":          "setsid /bin/sh -c %s &",
			"a double fork, nothing in env": "(env -i \"$(command -v setsid)\" /bin/sh -c %s &)",
			"one that ignores SIGTERM":      "setsid /bin/sh -c \"trap '' TERM HUP; \"%s &",
		} {
			for state, stays := range map[string]bool{"while it runs": true, "once it is over": false} {
				t.Run(kind+"/"+name+"/"+state, func(t *testing.T) {
					t.Parallel()
					box, dir := newBox(t), t.TempDir()
					at := func(name string) string { return filepath.Join(dir, name) }
					// The setup command's server starts one more when told to.
					server := "mkfifo " + at("go") + " && echo $$ > " + at("server") + " && read x < " + at("go") +
						"; /bin/sh -c " + shellword.Quote(idles(at("later")))
					if _, err := box.Exec(t.Context(), "setsid /bin/sh -c "+shellword.Quote(server)+" > /dev/null 2>&1 &",
						sandbox.ExecOptions{Cwd: box.Home()}); err != nil {
						t.Fatalf("the setup command: %v", err)
					}
					spared := map[string]int{"a setup command's server": pidOnceIn(t, at("server"))}

					script := fmt.Sprintf(detach, shellword.Quote(idles(at("left")))) + "\nwhile ! [ -s " + at("left") + " ]; do sleep 0.02; done"
					if stays {
						script += "; mkfifo " + at("hold") + "; exec 3<> " + at("hold") + "; echo $$ > " + at("job") + "; read x <&3"
					}
					job := startIn(t, box, script)
					left := pidOnceIn(t, at("left"))
					if stays {
						pidOnceIn(t, at("job"))
					} else {
						kubePoll(t, func() bool {
							state, err := box.Job(t.Context(), job)
							return err == nil && state == sandbox.JobEnded
						}, "the job never ended by itself")
					}
					if err := os.WriteFile(at("go"), []byte("go\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					spared["what that server started during the job"] = pidOnceIn(t, at("later"))
					go func() {
						_, _ = box.Exec(t.Context(), "/bin/sh -c "+shellword.Quote(idles(at("exec"))), sandbox.ExecOptions{Cwd: box.Home()})
					}()
					spared["an exec of the engine's"] = pidOnceIn(t, at("exec"))

					if err := box.KillJob(t.Context(), job); err != nil {
						t.Fatalf("KillJob: %v", err)
					}
					if alive, what := runs(t, left); alive {
						t.Errorf("what the job detached outlived it: %s", what)
					}
					if state, err := box.Job(t.Context(), job); err != nil || state != sandbox.JobEnded {
						t.Errorf("the job reads %q (%v) after its kill, want it ended", state, err)
					}
					for what, pid := range spared {
						if alive, _ := runs(t, pid); !alive {
							t.Errorf("%s went with the job", what)
						}
					}
				})
			}
		}
	}
}

// A JOB THAT KEEPS FORKING AWAY IS ENDED. Each of its processes starts the next
// in a session of its own and exits, so no listing holds the one that is
// running when its signals are sent; killed as fast as it is listed, the chain
// ends.
//
// Mutation: kill what one listing found and stop, and the chain runs on.
func TestAJobThatKeepsForkingAwayInItsBoxIsEnded(t *testing.T) {
	t.Parallel()
	for kind, newBox := range sweptBoxes(t) {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			box, dir := newBox(t), t.TempDir()
			link := filepath.Join(dir, "link")
			if err := os.WriteFile(link, []byte("trap '' TERM\necho $$ > "+link+".pid\nsleep 0.05\nsetsid /bin/sh "+link+" &\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			job := startIn(t, box, "CHAIN="+link+" setsid /bin/sh "+link+" &")
			pidOnceIn(t, link+".pid")
			if err := box.KillJob(t.Context(), job); err != nil {
				t.Fatalf("KillJob: %v", err)
			}
			if chain, err := procgroup.WithEnv("CHAIN=" + link); err != nil || len(chain) > 0 {
				t.Fatalf("links of the chain outlived the kill: %v (%v)", chain, err)
			}
		})
	}
}

// A PAUSED POD'S DETACHED PROCESSES STOP TOO, and run again once the box is
// connected.
//
// Mutation: stop the job's group alone, and the detached one runs on; continue
// the group alone, and it stays stopped.
func TestWhatAPodsJobDetachedIsPausedWithIt(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	box := f.kubeBox(t, sandbox.Spec{})
	file := filepath.Join(t.TempDir(), "left")
	startIn(t, box, "setsid /bin/sh -c "+shellword.Quote(idles(file))+" &")
	left := pidOnceIn(t, file)
	stopped := func() bool {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(left) + "/stat")
		if err != nil {
			t.Fatalf("reading what the job detached: %v", err)
		}
		return strings.HasPrefix(string(raw[strings.LastIndexByte(string(raw), ')')+1:]), " T")
	}
	if err := box.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	kubePoll(t, stopped, "what the job detached ran on through the pause")
	if _, err := f.engine(t).Connect(t.Context(), box.ID()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if stopped() {
		t.Fatal("what the job detached is still stopped once the box is connected")
	}
}

// A JOB ASKED TO END FINISHES WHAT ITS SCRIPT STARTS TO END WITH, in a
// container and in a pod: a harness's script packs its session and puts its
// checkout back on SIGTERM, in programs that start after it and would each end
// on one of their own.
//
// Mutation: send SIGTERM to whatever a later listing finds.
func TestASweptJobsOwnTeardownRunsToItsEnd(t *testing.T) {
	t.Parallel()
	for kind, newBox := range sweptBoxes(t) {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			box, dir := newBox(t), t.TempDir()
			ready, packed := filepath.Join(dir, "ready"), filepath.Join(dir, "packed")
			job := startIn(t, box, "trap 'trap - TERM; sleep 0.5 && echo whole > "+packed+"; exit 143' TERM; echo $$ > "+ready+
				"; while :; do sleep 0.05; done")
			pidOnceIn(t, ready)
			if err := box.KillJob(t.Context(), job); err != nil {
				t.Fatalf("KillJob: %v", err)
			}
			if raw, err := os.ReadFile(packed); err != nil || string(raw) != "whole\n" { //nolint:gosec // the case's own file
				t.Fatalf("the teardown left %q (%v), want it to have run to its end", raw, err)
			}
		})
	}
}

// A PROCESS STARTED JUST BEFORE THE JOB IS NOT THE JOB'S, in a container and in
// a pod: a setup command's server started a moment before the job may share its
// clock tick, the unit a sweep knows a start in.
//
// Mutation: start the job at once, and a server that shares its tick is ended
// with it.
func TestAProcessStartedJustBeforeTheJobIsNotTheJobs(t *testing.T) {
	t.Parallel()
	for kind, newBox := range sweptBoxes(t) {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			box, dir := newBox(t), t.TempDir()
			for i := range 15 {
				at := filepath.Join(dir, strconv.Itoa(i))
				if _, err := box.Exec(t.Context(), "setsid /bin/sh -c "+shellword.Quote(idles(at))+" > /dev/null 2>&1 &",
					sandbox.ExecOptions{Cwd: box.Home()}); err != nil {
					t.Fatalf("the setup command: %v", err)
				}
				job, err := box.StartBackground(t.Context(), "/bin/sh -c 'while :; do sleep 0.05; done' > /dev/null 2>&1",
					sandbox.ExecOptions{Cwd: box.Home()})
				if err != nil {
					t.Fatalf("StartBackground: %v", err)
				}
				server := pidOnceIn(t, at)
				if err := box.KillJob(t.Context(), job); err != nil {
					t.Fatalf("KillJob: %v", err)
				}
				if alive, what := runs(t, server); !alive {
					t.Fatalf("round %d: the server started just before the job went with it: %s", i, what)
				}
			}
		})
	}
}
