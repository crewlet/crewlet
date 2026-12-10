package sandbox_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE RUN'S ENVIRONMENT REACHES EVERY COMMAND AS WRITTEN, the box's from its
// Secret and a command's own from its script: a value with newlines, quotes
// and words a shell would expand arrives byte for byte, and a name no shell
// can export is left out rather than ending the shell that sets it.
//
// Mutation: write a value unquoted or on one line per newline, or export a
// name a shell refuses, and this fails.
func TestTheRunsEnvironmentReachesEveryCommandAsWritten(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	odd := "line one\nit's $HOME `id` \\n\n"
	box := f.kubeBox(t, sandbox.Spec{Env: map[string]string{"ODD": odd, "BAD-NAME": "x"}})
	res, err := box.Exec(ctx, `printf '%s|%s' "$ODD" "$OWN"`, sandbox.ExecOptions{
		Env: map[string]string{"OWN": odd, "ALSO BAD": "y"}})
	if err != nil || res.ExitCode != 0 || res.Stdout != odd+"|"+odd {
		t.Fatalf("Exec = %+v, %v; want both values as written", res, err)
	}
}

// jobState is the state letter of the job process pid in its /proc record:
// T where it is stopped. The stand-in cluster runs a box's processes on this
// machine, so the suite reads them directly rather than through the box.
func jobState(t *testing.T, pid string) string {
	t.Helper()
	raw, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		t.Fatalf("read job %s's state: %v", pid, err)
	}
	s := string(raw)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return fields[0]
}

// groupStates is every process of job's process group, each "pid state",
// for a stop that was never seen: which of its processes ran on, and whether
// the group the job file named is the job's (#2496).
func groupStates(t *testing.T, job string) string {
	t.Helper()
	group := procField(job, 2)
	entries, _ := os.ReadDir("/proc")
	var members []string
	for _, e := range entries {
		if procField(e.Name(), 2) == group && group != "" {
			members = append(members, e.Name()+" "+procField(e.Name(), 0))
		}
	}
	return fmt.Sprintf("job %s in group %q, its members %v", job, group, members)
}

// procField is field i of pid's /proc stat after its command, or "".
func procField(pid string, i int) string {
	raw, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return ""
	}
	s := string(raw)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	if i >= len(fields) {
		return ""
	}
	return fields[i]
}

// A PAUSED BOX'S JOB STAYS STOPPED UNTIL THE BOX IS CONNECTED: Pause stops the
// job's group, Attach (which reads a box without resuming it) leaves it
// stopped, and Connect, from an engine that did not pause it, continues it.
//
// Mutation: stop nothing in Pause, continue the job in Attach, or leave it
// stopped in Connect, and this fails.
func TestAPausedBoxsJobStaysStoppedUntilTheBoxIsConnected(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	job, err := box.StartBackground(ctx, "while :; do sleep 1; done", sandbox.ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if err := box.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	kubePollSaying(t, func() bool { return jobState(t, job) == "T" }, func() string {
		return "the paused box's job never stopped: " + groupStates(t, job)
	})
	if _, err := f.engine(t).Attach(ctx, box.ID()); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// SIGCONT takes a stopped process out of its stop within the kill call,
	// so a continue sent by Attach shows here at once.
	if got := jobState(t, job); got != "T" {
		t.Fatalf("after Attach the job's state is %s, want it still stopped", got)
	}
	if _, err := f.engine(t).Connect(ctx, box.ID()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if got := jobState(t, job); got == "T" {
		t.Fatal("after Connect the job is still stopped")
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
			job, err := box.StartBackground(ctx,
				"trap 'echo termed > termed; exit 0' TERM; echo started > started; sleep 3600 & wait", home)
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
				kubePollSaying(t, func() bool { return jobState(t, job) == "T" }, func() string {
					return "the paused job never stopped: " + groupStates(t, job)
				})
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

// A WRITE REFUSES A TARGET THAT IS NO REGULAR FILE and leaves it as it was: a
// directory, and a symbolic link, whose target a rename would never reach.
//
// Mutation: drop the check before the rename, or follow the link, and this
// fails.
func TestAKubernetesWriteRefusesATargetThatIsNoRegularFile(t *testing.T) {
	t.Parallel()
	f := newKube(t)
	ctx := t.Context()
	box := f.kubeBox(t, sandbox.Spec{})
	home := sandbox.ExecOptions{Cwd: box.Home()}
	if res, err := box.Exec(ctx, "mkdir dir && printf kept > real && ln -s real link", home); err != nil ||
		res.ExitCode != 0 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	for _, name := range []string{"dir", "link"} {
		p := box.Home() + "/" + name
		var notRegular *sandbox.NotRegularFileError
		if err := box.WriteFile(ctx, p, []byte("new")); !errors.As(err, &notRegular) {
			t.Errorf("WriteFile of %s = %v, want it refused as no regular file", name, err)
		}
		if err := box.WriteStream(ctx, p, strings.NewReader("new")); !errors.As(err, &notRegular) {
			t.Errorf("WriteStream of %s = %v, want it refused as no regular file", name, err)
		}
	}
	res, err := box.Exec(ctx, `test -d dir && test -L link && cat real && echo && { ls -A | grep crewlet-write || `+
		`echo none; }`, home)
	if err != nil || res.Stdout != "kept\nnone\n" {
		t.Errorf("after the refused writes = %+v, %v; want the directory, the link and its target as they were, "+
			"and no staged file left", res, err)
	}
}
