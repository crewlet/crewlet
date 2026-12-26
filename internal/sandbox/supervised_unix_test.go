//go:build linux || darwin

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// detachedIn is a command that starts body in a session of its own, writing its
// pid to pidFile, and goes on once it has.
func detachedIn(pidFile, body string) string {
	return procgrouptest.Setsid() + " /bin/sh -c " + shellword.Quote("echo $$ > "+pidFile+"; "+body) +
		" > /dev/null 2>&1 &\nwhile ! [ -s " + pidFile + " ]; do sleep 0.02; done\n"
}

// staying is a shell that runs until it is signalled.
const staying = "while :; do sleep 0.05; done"

// requireRunning fails the case unless pid is still running.
func requireRunning(t *testing.T, pid int, what string) {
	t.Helper()
	if running, err := procgrouptest.Running(pid); err != nil || !running {
		t.Fatalf("%s: pid %d is not running (%v)", what, pid, err)
	}
}

// requireEnded fails the case, and ends pid, if it is still running.
func requireEnded(t *testing.T, pid int, what string) {
	t.Helper()
	if running, err := procgrouptest.Running(pid); err != nil || running {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("%s: pid %d is still running (%v)", what, pid, err)
	}
}

// newSetUp is a direct box with its setup key recorded, as a keep needs one.
func newSetUp(t *testing.T, local *Local) Sandbox {
	t.Helper()
	box, _, err := local.CreateProvisioned(t.Context(), Spec{TurnID: "t1", Placement: Direct}, nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(context.Background()) })
	return box
}

// A PROCESS A JOB DETACHED IS GONE WHEN THE JOB IS, whatever ends the job: its
// own end, the kill before a read, the box's keep, its release, and its reclaim
// while paused. Each is asked the moment the ending returns, since a keep reads
// the box next and a release deletes it.
//
// The process carries no mark ([BoxMarkVar]), so nothing but the supervisor
// finds it.
//
// Mutation: start the job with no supervisor, and it outlives every one of
// them; let the paused box's supervisor go before what is below it, and it
// outlives the reclaim.
func TestWhatAJobDetachedEndsWithIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// after is what the job does once its process is out.
		after string
		end   func(t *testing.T, local *Local, box Sandbox, handle string)
	}{
		{"the job ends", "exit 0", func(t *testing.T, _ *Local, box Sandbox, handle string) {
			waitFor(t, 20*time.Second, func() bool {
				state, err := box.Job(t.Context(), handle)
				return err == nil && state != JobRunning
			}, "the job never ended")
		}},
		{"the job is killed", staying, func(t *testing.T, _ *Local, box Sandbox, handle string) {
			if err := box.KillJob(t.Context(), handle); err != nil {
				t.Fatalf("KillJob: %v", err)
			}
		}},
		{"the box is kept", staying, func(t *testing.T, local *Local, box Sandbox, _ string) {
			if _, err := local.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
				t.Fatalf("KeepBox: %v", err)
			}
		}},
		{"the box is released", staying, func(t *testing.T, _ *Local, box Sandbox, _ string) {
			if err := box.Close(t.Context()); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}},
		{"the paused box is reclaimed", staying, func(t *testing.T, local *Local, box Sandbox, _ string) {
			if err := box.Pause(t.Context()); err != nil {
				t.Fatalf("Pause: %v", err)
			}
			if err := local.Kill(t.Context(), box.ID()); err != nil {
				t.Fatalf("Kill: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			box := newSetUp(t, local)
			pidFile := filepath.Join(t.TempDir(), "pid")
			handle, err := box.StartBackground(t.Context(), "unset "+BoxMarkVar+"\n"+detachedIn(pidFile, staying)+tc.after, ExecOptions{})
			if err != nil {
				t.Fatalf("StartBackground: %v", err)
			}
			pid := readPID(t, pidFile)
			tc.end(t, local, box, handle)
			requireEnded(t, pid, "a process the job detached")
		})
	}
}

// THE ENGINE ENDS THE JOB ITSELF WHERE ITS SUPERVISOR DOES NOT, and not before
// the job's grace is over. The box's job is recorded under a supervisor that
// gives an hour, so it never gets to its own kill, and the kill runs in a
// synctest bubble, checked at the grace's last instant ([killSent]) and again
// as it returns.
//
// Mutation: return once the wait for the supervisor is over, and the job is
// left running; kill at once, and it reads killed inside its grace.
func TestAKillDoesNotRestOnTheSupervisorItAsked(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	pidFile := filepath.Join(t.TempDir(), "pid")
	argv := jobsupervisor.Argv(SelfExe(), time.Hour, "", []string{"/bin/sh", "-c",
		"trap '' TERM; echo $$ > " + pidFile + "; " + staying})
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	// Its own words, a crash's included, are the case's.
	cmd.Stderr = os.Stderr
	procgroup.Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	leader, err := procgroup.Identify(cmd.Process.Pid)
	if err == nil {
		err = recordLeader(layoutOf(t, box), leader)
	}
	if err != nil {
		t.Fatal(err)
	}
	job := readPID(t, pidFile)

	inBubble(t, func(t *testing.T) {
		killed := make(chan error, 1)
		began := time.Now()
		go func() { killed <- box.KillJob(t.Context(), strconv.Itoa(leader.PID)) }()
		// The grace's last instant, the kill blocked on its next poll.
		time.Sleep(JobStopGrace - time.Nanosecond)
		synctest.Wait()
		if killSent(t, job) {
			t.Fatalf("the job was killed inside its %v grace", JobStopGrace)
		}
		if err := <-killed; err != nil {
			t.Fatalf("KillJob: %v", err)
		}
		if took := time.Since(began); took > JobKillWait {
			t.Errorf("the kill took %v, past the %v it is held to", took, JobKillWait)
		}
	})
	if !killSent(t, job) {
		t.Error("the job was left running by the kill")
	}
	if !killSent(t, leader.PID) {
		t.Error("its supervisor was left running by the kill")
	} else {
		t.Logf("its supervisor ended: %v", <-waited)
	}
}

// WHAT ITS KILLED SUPERVISOR FREED IS ENDED AT ONCE, found by the box's mark: a
// chain whose every process starts the next and exits can slip past the kill of
// what is below the supervisor, which is handed in here and ends nobody. A
// setup step's server, below no supervisor, runs on for the box's next job.
//
// Mutation: drop the sweep, and the job's process is left running; sweep every
// marked process, and the server goes with it.
func TestAKillEndsWhatItsKilledSupervisorFreed(t *testing.T) {
	t.Parallel()
	box, dir := newSetUp(t, newDirect(t)), t.TempDir()
	served, freed := filepath.Join(dir, "server"), filepath.Join(dir, "freed")
	res, err := box.Exec(t.Context(), detachedIn(served, staying), ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("the setup step: %v (exit %d, %s)", err, res.ExitCode, res.Stderr)
	}
	server := readPID(t, served)
	// A supervisor that gives an hour, as [TestAKillDoesNotRestOnTheSupervisorItAsked]'s.
	argv := jobsupervisor.Argv(SelfExe(), time.Hour, "", []string{"/bin/sh", "-c",
		detachedIn(freed, "trap '' TERM; "+staying)})
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Env, cmd.Stderr = append(os.Environ(), BoxMarkVar+"="+box.ID()), os.Stderr
	procgroup.Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	leader, err := procgroup.Identify(cmd.Process.Pid)
	if err == nil {
		err = recordLeader(layoutOf(t, box), leader)
	}
	if err != nil {
		t.Fatal(err)
	}
	job := readPID(t, freed)

	inBubble(t, func(t *testing.T) {
		if !endSupervisedBy(t.Context(), layoutOf(t, box), func(context.Context, boxLayout, time.Duration) {}) {
			t.Error("the kill found no supervisor running")
		}
	})
	if !killSent(t, leader.PID) {
		t.Fatal("the supervisor was left running by the kill")
	}
	t.Logf("its supervisor ended: %v", <-waited)
	if !killSent(t, job) {
		_ = syscall.Kill(job, syscall.SIGKILL)
		t.Error("a process its supervisor freed was left running by the kill")
	}
	requireRunning(t, server, "a setup step's server after a kill of its box's job")
}

// WHAT A SUPERVISOR COULD NOT END REACHES THE ENGINE'S LOG, once, at whatever the
// engine does next with the box: the supervisor's own words go to /dev/null. The
// job can write that file too, so it is named and no more: each word cut, and
// the process it names left alone.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutation: drop the read from one of the four, and that case says nothing; keep
// the file, and the box's release says it again; print the name uncut, and the
// whole of it is in the log.
func TestWhatASupervisorLeftIsLoggedOnce(t *testing.T) {
	for name, act := range map[string]func(*testing.T, *Local, Sandbox, string) error{
		"at its job's kill": func(t *testing.T, _ *Local, box Sandbox, handle string) error {
			return box.KillJob(t.Context(), handle)
		},
		"at the next job's start": func(t *testing.T, _ *Local, box Sandbox, _ string) error {
			_, err := box.StartBackground(t.Context(), "exit 0", ExecOptions{})
			return err
		},
		"at the box's release": func(t *testing.T, _ *Local, box Sandbox, _ string) error {
			return box.Close(t.Context())
		},
		"at the box's reclaim": func(t *testing.T, local *Local, box Sandbox, _ string) error {
			return local.Kill(t.Context(), box.ID())
		},
	} {
		t.Run(name, func(t *testing.T) {
			local := newDirect(t)
			box := mustCreate(t, local, Spec{})
			l := layoutOf(t, box)
			if argv := supervised(l, []string{"/bin/sh"}); !slices.Contains(argv, l.leftFile()) {
				t.Fatalf("a supervisor is started as %q, want it given %s", argv, l.leftFile())
			}
			handle, err := box.StartBackground(t.Context(), "exit 0", ExecOptions{})
			if err != nil {
				t.Fatalf("StartBackground: %v", err)
			}
			waitFor(t, 10*time.Second, func() bool { _, running := jobSupervisor(l); return !running }, "the job never ended")
			stranger := exec.CommandContext(t.Context(), "/bin/sh", "-c", staying)
			if err := stranger.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
			id, err := procgroup.Identify(stranger.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(jobsupervisor.Record{Why: "why " + strings.Repeat("y", 300), Left: []procgroup.Left{
				{Running: procgroup.Running(id), Program: strings.Repeat("n", 100), Refused: true}}})
			if err == nil {
				err = writeRecord(l, leftRecord, raw)
			}
			if err != nil {
				t.Fatal(err)
			}
			logs := captureLogs(t)
			if err := act(t, local, box, handle); err != nil {
				t.Fatal(err)
			}
			said := logs.String()
			if strings.Count(said, "local_sandbox_processes_left") != 1 || !strings.Contains(said, box.ID()) ||
				!strings.Contains(said, "pid "+strconv.Itoa(id.PID)+" ") || !strings.Contains(said, "refused SIGKILL") {
				t.Errorf("the engine logged %q, want pid %d of box %s, once, as one that refused", said, id.PID, box.ID())
			}
			if strings.Contains(said, strings.Repeat("n", 65)) || !strings.Contains(said, "why y") ||
				strings.Contains(said, strings.Repeat("y", 201)) {
				t.Errorf("the engine logged %q, want the name and the reason, each cut", said)
			}
			requireRunning(t, id.PID, "a process the file named")
			if _, err := readRecord(l, leftRecord); !absent(err) {
				t.Errorf("the file is still there once it was said (%v)", err)
			}
		})
	}
}

// WHAT STANDS WHERE THE SUPERVISOR WRITES HOLDS NO ENGINE: a job can put a named
// pipe there, whose reading would wait for a writer, or a file without end. It is
// said to be unreadable, and removed. A list that names nobody is a supervisor
// that could not name what it left.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutation: open the file as any other, and the case never ends; read it whole,
// and it is taken for a list; say nothing of an empty one.
func TestWhatIsNoListOfWhatASupervisorLeftIsSaidAndRemoved(t *testing.T) {
	for name, tc := range map[string]struct {
		put  func(path string) error
		says string
	}{
		"a named pipe": {put: func(path string) error { return syscall.Mkfifo(path, 0o600) }, says: "could not be read"},
		"a file past the bound": {says: "could not be read", put: func(path string) error {
			return os.WriteFile(path, []byte("{"+strings.Repeat(" ", maxRecordBytes)+"}"), 0o600)
		}},
		"a list of nobody": {says: "left a process that no listing named", put: func(path string) error {
			return os.WriteFile(path, []byte("{}"), 0o600)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := layoutOf(t, mustCreate(t, newDirect(t), Spec{}))
			if err := os.MkdirAll(l.records(), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.put(l.leftFile()); err != nil {
				t.Fatal(err)
			}
			logs := captureLogs(t)
			logLeft(l)
			if said := logs.String(); strings.Count(said, "local_sandbox_processes_left") != 1 || !strings.Contains(said, tc.says) {
				t.Errorf("the engine logged %q, want once that what was left %s", said, tc.says)
			}
			if _, err := os.Lstat(l.leftFile()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the file is still there once it was said (%v)", err)
			}
		})
	}
}

// A KILL ENDS WHAT A SUPERVISOR THAT WENT AT ONCE LEFT: the box's recorded
// leader is no supervisor, so SIGTERM ends it alone and its member runs on, as
// a job runs on below a supervisor that died or misjudged what was left. The
// member honours SIGTERM, so the case is over as soon as the engine sends one;
// the grace is [TestTheEngineEndsAGroupItsSupervisorLeftRunning]'s.
//
// Mutation: drop endSupervised's read of what its supervisor left, and the
// member is left running.
func TestAKillEndsWhatItsGoneSupervisorLeft(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
		"/bin/sh -c 'echo $$ > "+pidFile+"; exec sleep 600' & wait")
	cmd.Stderr = os.Stderr
	procgroup.Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	leader, err := procgroup.Identify(cmd.Process.Pid)
	if err == nil {
		err = recordLeader(layoutOf(t, box), leader)
	}
	if err != nil {
		t.Fatal(err)
	}
	member, err := procgroup.Identify(readPID(t, pidFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = procgroup.Running(member).Signal(syscall.SIGKILL) })

	if err := box.KillJob(t.Context(), strconv.Itoa(leader.PID)); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	if !killSent(t, member.PID) {
		t.Error("the member its recorded leader left was left running")
	}
	if !killSent(t, leader.PID) {
		t.Error("the recorded leader was left running")
	} else {
		t.Logf("the recorded leader ended: %v", <-waited)
	}
}

// A SUPERVISOR'S EXIT IS NOT ITS JOB'S END: one that died, or misjudged what
// was left, leaves its group running, and the engine ends that group itself,
// not before the job's grace is over. The group's leader here has exited and
// been reaped, as a supervisor that died has, and its job ignores SIGTERM.
//
// Mutation: take the supervisor's exit for the job's end, and the job is left
// running; kill at once, and it reads killed inside its grace.
func TestTheEngineEndsAGroupItsSupervisorLeftRunning(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
		"/bin/sh -c 'trap \"\" TERM; echo $$ > "+pidFile+"; exec sleep 600' &")
	procgroup.Detach(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Read before it is reaped, while its pid is still its own.
	leader, err := procgroup.Identify(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	job := readPID(t, pidFile)
	// Killed by its identity: once the case is over it may be long reaped.
	if running, err := procgroup.Identify(job); err == nil {
		t.Cleanup(func() { _ = procgroup.Running(running).Signal(syscall.SIGKILL) })
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	layout := layoutOf(t, box)
	if err := recordLeader(layout, leader); err != nil {
		t.Fatal(err)
	}

	inBubble(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() { endWhatItLeft(t.Context(), layout, time.Now()); close(done) }()
		time.Sleep(JobStopGrace - time.Nanosecond)
		synctest.Wait()
		if killSent(t, job) {
			t.Fatalf("the job was killed inside its %v grace", JobStopGrace)
		}
		<-done
	})
	if !killSent(t, job) {
		t.Fatal("the group its supervisor left was left running")
	}
}

// A JOB THAT KILLS ITS SUPERVISOR IS STILL FOUND, by the mark its box starts
// every process with: what it detached is running after its group is killed,
// and ended by the keep and by the release.
//
// Mutation: drop the mark's sweep from either.
func TestWhatAJobDetachedFromAKilledSupervisorEndsWithTheBox(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*Local, Sandbox) error{
		"kept": func(local *Local, box Sandbox) error {
			_, err := local.KeepBox(context.Background(), box.ID(), nil, nil)
			return err
		},
		"released":  func(_ *Local, box Sandbox) error { return box.Close(context.Background()) },
		"reclaimed": func(local *Local, box Sandbox) error { return local.Kill(context.Background(), box.ID()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := newDirect(t)
			box := newSetUp(t, local)
			pidFile := filepath.Join(t.TempDir(), "pid")
			handle, err := box.StartBackground(t.Context(), detachedIn(pidFile, staying)+staying, ExecOptions{})
			if err != nil {
				t.Fatalf("StartBackground: %v", err)
			}
			pid := readPID(t, pidFile)
			supervisor := recordedLeader(t, box).PID
			if err := syscall.Kill(supervisor, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if !procgrouptest.AwaitGone(t, supervisor, 5*time.Second) {
				t.Fatal("the supervisor outlived a SIGKILL")
			}
			if err := box.KillJob(t.Context(), handle); err != nil {
				t.Fatalf("KillJob: %v", err)
			}
			requireRunning(t, pid, "the premise, a process no group and no supervisor reaches")
			if err := end(local, box); err != nil {
				t.Fatal(err)
			}
			requireEnded(t, pid, "a process of the box")
		})
	}
}

// WHAT A SETUP STEP LEFT RUNS FOR THE BOX'S WORK, AND NO LONGER: a step may
// start a server the run needs, so it outlives its command and the job beside
// it, and ends at the box's release. Another box's is left alone.
//
// Mutation: drop the mark's sweep, and the server outlives its box; sweep in
// KillJob, and it is gone before the box's next job; match any box's mark, and
// the neighbour's goes.
func TestWhatASetupStepLeftEndsWithItsBox(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	leave := func(box Sandbox) int {
		t.Helper()
		pidFile := filepath.Join(t.TempDir(), "pid")
		res, err := box.Exec(t.Context(), "sh -c "+shellword.Quote("echo $$ > "+pidFile+"; "+staying)+" > /dev/null 2>&1 &", ExecOptions{})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("the setup step: %v (exit %d, %s)", err, res.ExitCode, res.Stderr)
		}
		return readPID(t, pidFile)
	}
	box, neighbour := newSetUp(t, local), newSetUp(t, local)
	server, other := leave(box), leave(neighbour)

	handle, err := box.StartBackground(t.Context(), staying, ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if err := box.KillJob(t.Context(), handle); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	requireRunning(t, server, "a setup step's server after a job of its box")
	if err := box.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	requireEnded(t, server, "a setup step's server after its box's release")
	requireRunning(t, other, "another box's server")
}

// A PAUSED BOX WORKS NOWHERE, the process that left the job's group included,
// and Connect wakes it again.
//
// Mutation: stop the group alone, and the detached process goes on working.
func TestPauseStopsWhatAJobDetached(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	box := newSetUp(t, local)
	dir := t.TempDir()
	pidFile, ticks := filepath.Join(dir, "pid"), filepath.Join(dir, "ticks")
	// Builtins alone, as [awaitStopped] needs.
	if _, err := box.StartBackground(t.Context(),
		detachedIn(pidFile, "while :; do echo x >> "+ticks+"; done")+"while :; do :; done", ExecOptions{}); err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	pid := readPID(t, pidFile)
	waitFor(t, 5*time.Second, func() bool { return fileSize(ticks) > 0 }, "the detached process never worked")
	if err := box.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	awaitStopped(t, pid, "a paused box's detached process kept working")
	stopped := fileSize(ticks)
	if _, err := local.Connect(t.Context(), box.ID()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return fileSize(ticks) > stopped },
		"Connect did not resume what the job detached")
}

// THE MARK IS THE ENGINE'S WORD: a run's environment naming another box does
// not take its processes out of their own, nor put them in another's.
func TestARunCannotNameAnotherBoxsMark(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{Env: map[string]string{BoxMarkVar: "another"}})
	res, err := box.Exec(t.Context(), "printf %s \"$"+BoxMarkVar+"\"", ExecOptions{Env: map[string]string{BoxMarkVar: "another"}})
	if err != nil || res.Stdout != box.ID() {
		t.Fatalf("%s reads %q (%v) in box %s", BoxMarkVar, res.Stdout, err, box.ID())
	}
}

// A host whose kernel can do it all says nothing more of its direct cell.
func TestADirectCellThatCanEndEverythingSaysNoMore(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	if got, want := ProbeDirect(state, nil).Detail, "box root "+BoxRoot(state)+" writable"; got != want {
		t.Fatalf("the probe says %q, want %q", got, want)
	}
}

// A JOB ASKED TO END FINISHES WHAT ITS SCRIPT STARTS TO END WITH: a harness's
// script packs its session and puts its checkout back on SIGTERM, in programs
// that start after it and would each end on one of their own.
//
// Mutation: send SIGTERM to whatever a later listing finds.
func TestAJobsOwnTeardownRunsToItsEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ready, packed := filepath.Join(dir, "ready"), filepath.Join(dir, "packed")
	box := mustCreate(t, newDirect(t), Spec{})
	handle, err := box.StartBackground(t.Context(),
		"trap 'trap - TERM; sleep 0.5 && echo whole > "+packed+"; exit 143' TERM; echo > "+ready+"; "+staying, ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { _, err := os.Stat(ready); return err == nil }, "the job never started")
	if err := box.KillJob(t.Context(), handle); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	if raw, err := os.ReadFile(packed); err != nil || string(raw) != "whole\n" { //nolint:gosec // the case's own file
		t.Fatalf("the teardown left %q (%v), want it to have run to its end", raw, err)
	}
}

// A START FROM A BINARY THAT DISPATCHES NO SUPERVISOR FAILS, naming what to call
// and where: its job would be a run that is lost with no reason given.
//
// Mutation: take the start without the supervisor's report.
func TestAStartFromABinaryThatDispatchesNoSupervisorFails(t *testing.T) {
	t.Parallel()
	box := mustCreate(t, newDirect(t), Spec{})
	handle, err := box.StartBackground(t.Context(), "exit 0",
		ExecOptions{Env: map[string]string{"CREWLET_TEST_UNDISPATCHED": "1"}})
	if err == nil || !strings.Contains(err.Error(), "jobsupervisor.DispatchIfSupervisor") {
		t.Fatalf("StartBackground: handle %q, error %v; want one naming jobsupervisor.DispatchIfSupervisor", handle, err)
	}
}
