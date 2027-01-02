//go:build linux

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A STORE COUNT ENDS IN THE BOX AT ITS BOUND, every process it started: a
// count whose record was swapped for a pipe once judged leaves nothing to pile
// up a tick at a time. The count is Grok's shape, a pipeline whose reader
// waits on a pipe nothing writes, each member naming its pid. The box's exec
// is given far longer, so its return before then is the bound's doing.
// Mutation: run cmd without the watcher, and the exec answers its own timeout.
func TestAStoreCountEndsInTheBoxAtItsBound(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Close(t.Context()) })
	dir := t.TempDir()
	record, pids := dir+"/record", dir+"/pids"
	if err := syscall.Mkfifo(record, 0o600); err != nil {
		t.Fatal(err)
	}
	q := shellword.Quote
	member := func(prog string) string { return `sh -c ` + q(`echo $$ >> `+q(pids)+`; exec `+prog) }
	count := member(`cat `+q(record)) + ` | ` + member(`awk '{ n++ } END { print "requests " n + 0 }'`)
	res, err := box.Exec(t.Context(), sandbox.BoundedInBox(count, time.Second), sandbox.ExecOptions{TimeoutSec: 60})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode == 124 {
		t.Fatalf("the count ran to the exec's own timeout, not its bound: %+v", res)
	}
	raw, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 {
		t.Fatalf("the count's members named pids %q, want two", fields)
	}
	for _, f := range fields {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		if running(t, pid) {
			t.Errorf("the count's member %d outlived its bound", pid)
		}
	}
}

// A STORE COUNT ENDING IN TIME ENDS ITS WATCHER: a count answered before its
// bound leaves no sleeper behind to pile up instead.
// The bound is one no other process sleeps, found by its command line.
// Mutation: drop the watcher's TERM trap, and its sleep outlives the count.
func TestAStoreCountEndingInTimeEndsItsWatcher(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Close(t.Context()) })
	bound := time.Duration(1_000_000+os.Getpid()) * time.Second
	res, err := box.Exec(t.Context(), sandbox.BoundedInBox(`echo requests 3`, bound), sandbox.ExecOptions{TimeoutSec: 60})
	if err != nil || strings.TrimSpace(res.Stdout) != "requests 3" || res.ExitCode != 0 {
		t.Fatalf("Exec answered %+v, %v; want requests 3", res, err)
	}
	procs, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil || len(procs) == 0 {
		t.Fatalf("listing the host's processes in /proc: %v (%d found)", err, len(procs))
	}
	sleeper := "sleep\x00" + strconv.Itoa(int(bound.Seconds())) + "\x00"
	for _, p := range procs {
		if line, err := os.ReadFile(p); err != nil || string(line) != sleeper {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		if err != nil {
			t.Fatal(err)
		}
		if running(t, pid) {
			t.Errorf("the count's watcher left its sleep running (process %d)", pid)
		}
	}
}

// running reports whether pid is a process that does not end within
// endsWithin of being asked: the kernel's own word, its pidfd turning readable
// as it exits, since a KILLed process lives on until it is next scheduled.
func running(t *testing.T, pid int) bool {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return false
	}
	if err != nil {
		t.Fatalf("opening process %d's pidfd: %v", pid, err)
	}
	defer unix.Close(fd)
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(endsWithin.Milliseconds()))
	if err != nil {
		t.Fatalf("waiting on process %d's pidfd: %v", pid, err)
	}
	return n == 0
}

// endsWithin is how long a KILLed process is given to be scheduled and exit:
// a bound on a failure only, which a passing run never waits out.
const endsWithin = 10 * time.Second

// A HARNESS THAT NEVER ANSWERS WHERE IT COMPACTS ENDS IN ITS BOX AT THE BOUND,
// and leaves no point: an exec's timeout would leave it running there. The box's
// exec is given far longer, so its return before then is the bound's doing.
// Mutation: ask any without the bound, and the exec answers its own timeout.
func TestAHarnessThatNeverSaysWhereItCompactsEndsInTheBox(t *testing.T) {
	t.Parallel()
	for program, c := range map[string]struct {
		runner *Runner
		ask    func(context.Context, sandbox.Sandbox, sandbox.PointAsk, time.Duration) (sandbox.BoxPoint, error)
	}{
		"claude": {NewClaudeCode(), func(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
			wait time.Duration) (sandbox.BoxPoint, error) {
			return claudePointWithin(ctx, box, ask, nil, wait)
		}},
		"codex": {NewCodex(), func(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
			wait time.Duration) (sandbox.BoxPoint, error) {
			return codexPointWithin(ctx, box, ask, nil, wait)
		}},
		"copilot": {NewCopilot(), func(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
			wait time.Duration) (sandbox.BoxPoint, error) {
			// AN HOUR FOR ITS ANSWER, so its own wait never ends it first and
			// only the bound in the box is left to.
			return copilotPointWithin(ctx, box, ask, wait, time.Hour)
		}},
		"qwen": {NewQwenCode(), func(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
			wait time.Duration) (sandbox.BoxPoint, error) {
			return qwenPointWithin(ctx, box, ask, nil, wait)
		}},
		"opencode": {NewOpenCode(), func(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
			wait time.Duration) (sandbox.BoxPoint, error) {
			ask.Model = "stub/m" // a model of no provider is no question to the box
			return openCodePointWithin(ctx, box, ask, nil, wait)
		}},
	} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			box, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = box.Close(t.Context()) })
			if err = c.runner.Install(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			pids := t.TempDir() + "/pids"
			WriteHostProgram(t, PathsFor(box).BinDir()+"/"+program, "#!/bin/sh\necho $$ > "+shellword.Quote(pids)+
				"\nexec sleep 1000000\n")
			node := prereqtest.OnPath(t, "node", "Qwen Code's question runs under it", "install any current node")
			WriteHostProgram(t, PathsFor(box).BinDir()+"/node", "#!/bin/sh\nexec "+shellword.Quote(node)+` "$@"`+"\n")
			var raw []byte
			// A machine that had not started the harness by the bound is asked
			// again under a longer one.
			for wait := time.Second; len(raw) == 0; wait *= 4 {
				point, err := c.ask(t.Context(), box, sandbox.PointAsk{Model: "m"}, wait)
				if err != nil || point.Mark != sandbox.PointUnread || strings.Contains(point.Why, "124") {
					t.Fatalf("the point reads %+v, %v; want it unread, by the bound", point, err)
				}
				raw, err = os.ReadFile(pids)
				if err != nil && wait > harnessVersionWait {
					t.Fatalf("the %s asked never started: %v", program, err)
				}
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			if running(t, pid) {
				t.Errorf("the %s asked, process %d, outlived the question's bound", program, pid)
			}
		})
	}
}
