//go:build unix

package sandbox_test

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// jobGroup is the process group of the job process pid, field 5 of its /proc
// stat line: the stand-in cluster runs a box's processes on this machine, so
// the suite reads them directly rather than through the box. A job's first
// process is a member of its exec shell's group, which it does not lead.
func jobGroup(t *testing.T, pid string) int {
	t.Helper()
	raw, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		t.Fatalf("read job %s's record: %v", pid, err)
	}
	s := string(raw)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("job %s's record names no group: %q", pid, s)
	}
	return group
}

// heldJob is a job of two processes, the shell and a subshell it forks, each
// blocked reading a FIFO nobody writes; it writes ready once both are set up.
// PAUSED IT FORKS NOTHING: a stop landing while a shell waits in vfork for its
// child to exec leaves the shell in D, not T, for as long as the child stays
// stopped (measured: dash's loop of `sleep 1`), so a job that forks after it
// is paused never reads stopped ([sandbox.AwaitGroupStopped]).
const heldJob = "mkfifo hold && exec 3<> hold && { read x <&3 & } && echo ready > ready && read y <&3"

// A PAUSED BOX'S JOB STAYS STOPPED UNTIL THE BOX IS CONNECTED: Pause stops the
// job's group, every thread of it, Attach (which reads a box without resuming
// it) leaves it stopped, and Connect, from an engine that did not pause it,
// continues it.
//
// Mutation: stop nothing in Pause, stop only the job's first process or only
// its child, continue the job in Attach, or leave it stopped in Connect, and
// this fails.
func TestAPausedBoxsJobStaysStoppedUntilTheBoxIsConnected(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	home := sandbox.ExecOptions{Cwd: box.Home()}
	job, err := box.StartBackground(ctx, heldJob, home)
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	kubePoll(t, func() bool {
		got, err := box.ReadFile(ctx, box.Home()+"/ready")
		return err == nil && string(got) == "ready\n"
	}, "the job never set itself up")
	leader, _ := strconv.Atoi(job)
	group := jobGroup(t, job)
	if err := box.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	sandbox.AwaitGroupStopped(t, group, leader, "the paused box's job never stopped")
	if _, err := f.engine(t).Attach(ctx, box.ID()); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// SIGCONT takes a stopped process out of its stop within the kill call,
	// so a continue sent by Attach shows here at once.
	if stopped, threads := sandbox.GroupStopped(t, group, leader); !stopped {
		t.Fatalf("after Attach the job's threads read %v, want them still stopped", threads)
	}
	if _, err := f.engine(t).Connect(ctx, box.ID()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if stopped, threads := sandbox.GroupStopped(t, group, leader); stopped {
		t.Fatalf("after Connect the job's threads read %v, still stopped", threads)
	}
}

// KILLJOB ENDS THE JOB, PAUSED OR NOT, AND KEEPS THE BOX: the job's group is
// continued and told to end, so even a paused job runs its TERM handler before
// the kill, its files stay, and the box runs the next command.
//
// Mutation: kill a paused job without continuing it, kill the exec shell's
// group but not the job's, or end the box with its job, and this fails.
func TestKillJobEndsTheJobPausedOrNotAndKeepsTheBox(t *testing.T) {
	t.Parallel()
	for name, paused := range map[string]bool{"running": false, "paused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKube(t)
			ctx := t.Context()
			box := f.kubeBox(t, sandbox.Spec{})
			home := sandbox.ExecOptions{Cwd: box.Home()}
			// The background sleep is forked, never vforked, and the shell then
			// waits in a builtin: paused, it forks nothing ([heldJob]).
			job, err := box.StartBackground(ctx,
				"trap 'echo termed > termed; exit 0' TERM; sleep 3600 & echo started > started; wait", home)
			if err != nil {
				t.Fatalf("StartBackground: %v", err)
			}
			kubePoll(t, func() bool {
				got, err := box.ReadFile(ctx, box.Home()+"/started")
				return err == nil && string(got) == "started\n"
			}, "the job never started")
			if paused {
				if err := box.Pause(ctx); err != nil {
					t.Fatalf("Pause: %v", err)
				}
				leader, _ := strconv.Atoi(job)
				sandbox.AwaitGroupStopped(t, jobGroup(t, job), leader, "the paused job never stopped")
			}
			if err := box.KillJob(ctx, job); err != nil {
				t.Fatalf("KillJob: %v", err)
			}
			kubePoll(t, func() bool {
				state, err := box.Job(ctx, job)
				return err == nil && state == sandbox.JobEnded
			}, "the killed job never ended")
			res, err := box.Exec(ctx, "cat started termed", home)
			if err != nil || res.Stdout != "started\ntermed\n" {
				t.Errorf("after KillJob the box runs %+v, %v; want it kept with its files, the job's TERM "+
					"handler run", res, err)
			}
		})
	}
}

// A KUBERNETES BOX ENDS ITS JOB NAMED BY NO HANDLE: a start that failed once
// its job began answered none, so its end request names only the script, a
// pid in the pod, which hears it.
//
// Mutation: refuse a request naming no handle, and the script never hears.
func TestAKubernetesBoxEndsItsJobNamedByNoHandle(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	home := sandbox.ExecOptions{Cwd: box.Home()}
	job, err := box.StartBackground(ctx, "trap 'echo heard > heard; exit 0' USR1; echo $$ > script.pid; "+
		"sleep 3600 & wait", home)
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	var script int
	kubePoll(t, func() bool {
		got, err := box.ReadFile(ctx, box.Home()+"/script.pid")
		script, _ = strconv.Atoi(strings.TrimSpace(string(got)))
		return err == nil && script > 1
	}, "the job never recorded its script")
	if err := box.EndJob(ctx, "", script); err != nil {
		t.Fatalf("EndJob naming no handle: %v", err)
	}
	kubePoll(t, func() bool {
		got, err := box.ReadFile(ctx, box.Home()+"/heard")
		return err == nil && string(got) == "heard\n"
	}, "the job's script never heard its end request")
	if err := box.KillJob(ctx, job); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
}
