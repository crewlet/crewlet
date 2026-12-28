package gitproc_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// NO GIT RUNS WITHOUT A DEADLINE, and the refusal starts nothing.
func TestNoGitRunsWithoutADeadline(t *testing.T) {
	t.Parallel()
	recorder, calls := gittest.Recording(t)
	p := newPool(t, gitproc.Options{Path: recorder})
	before := len(calls())
	for _, d := range []time.Duration{0, -1} {
		_, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"version"}, Class: gitproc.ClassRead, Deadline: d})
		if !errors.Is(err, gitproc.ErrNoDeadline) {
			t.Errorf("Deadline %v: %v, want ErrNoDeadline", d, err)
		}
	}
	if got := len(calls()); got != before {
		t.Fatalf("%d git processes ran without a deadline", got-before)
	}
}

// holdBody is a stand-in body that marks "$2" as started and holds until the
// file "$3" exists, so a case starts and ends each holding run itself.
const holdBody = `: > "$2"; while [ ! -e "$3" ]; do sleep 0.05; done`

// holder is one holding run.
type holder struct {
	started, release string
	done             <-chan outcome
}

// hold starts a holding run in class c and waits until its process runs.
func hold(t *testing.T, p *gitproc.Pool, c gitproc.Class) holder {
	t.Helper()
	dir := t.TempDir()
	h := holder{started: filepath.Join(dir, "started"), release: filepath.Join(dir, "release")}
	h.done = start(t.Context(), p, gitproc.Cmd{Args: []string{"hold", h.started, h.release}, Class: c, Share: shareOf(c), Deadline: time.Minute})
	deadline := time.Now().Add(hang)
	for {
		if _, err := os.Stat(h.started); err == nil {
			return h
		}
		select {
		case o := <-h.done:
			t.Fatalf("a holding %s run ended before it held: %v", c, o.err)
		default:
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline
			t.Fatalf("a holding %s run had not started after %v", c, hang)
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
}

// end releases a holding run and waits for its answer.
func (h holder) end(t *testing.T) outcome {
	t.Helper()
	if err := os.WriteFile(h.release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return await(t, h.done, "a released holder")
}

// quick is a run that ends at once.
func quick(c gitproc.Class) gitproc.Cmd {
	return gitproc.Cmd{Args: []string{"quick"}, Class: c, Share: shareOf(c), Deadline: time.Minute}
}

// shareOf is the share a run of class c carries: the suite's for a transfer,
// which requires one, and none for any other class, which refuses one.
func shareOf(c gitproc.Class) gitproc.Share {
	if c == gitproc.ClassTransfer {
		return suiteShare
	}
	return gitproc.Share{}
}

// SLOTS BOUND CONCURRENT GIT, in each waiting lane: a run past the lane waits,
// is refused ErrBusy after SlotWait naming the lane, takes a slot handed to it
// in arrival order, and answers its CALLER's cancellation as that, not as a
// busy node. Each waiter is waited into the queue (awaitWaiting) before a slot
// goes or its caller ends: one still on its way would take the slot free, or
// meet its caller's end before it queued.
//
// Mutation: free a released slot to the lane while a run waits — the queued
// run is refused busy; answer a waiter whose caller went away as busy — red.
func TestSlotsBoundConcurrentGit(t *testing.T) {
	t.Parallel()
	body := `case "$1" in hold) ` + holdBody + `;; esac`
	for _, tc := range []struct {
		class gitproc.Class
		size  int
	}{{gitproc.ClassTransfer, 2}, {gitproc.ClassRead, 1}} {
		t.Run(string(tc.class), func(t *testing.T) {
			t.Parallel()
			o := gitproc.Options{MaxProcesses: 1, MaxTransfers: 2}
			p := fakePool(t, body, o)
			gitproc.SetTimings(p, 300*time.Millisecond, time.Second)
			holders := make([]holder, tc.size)
			for i := range holders {
				holders[i] = hold(t, p, tc.class)
			}
			res, err := p.Run(t.Context(), quick(tc.class))
			if !errors.Is(err, gitproc.ErrBusy) || res.Waited < 300*time.Millisecond ||
				!strings.Contains(err.Error(), fmt.Sprintf("%d %s slots", tc.size, tc.class)) {
				t.Fatalf("a run past a full lane: waited %v, %v; want ErrBusy after 300ms naming %d %s slots",
					res.Waited, err, tc.size, tc.class)
			}
			for _, h := range holders {
				if o := h.end(t); o.err != nil {
					t.Fatal(o.err)
				}
			}

			// A long SlotWait: a queued run takes the slot a holder hands on.
			p = fakePool(t, body, o)
			gitproc.SetTimings(p, hang, time.Second)
			for i := range holders {
				holders[i] = hold(t, p, tc.class)
			}
			queued := start(t.Context(), p, quick(tc.class))
			awaitWaiting(t, p, tc.class, 1)
			if o := holders[0].end(t); o.err != nil {
				t.Fatal(o.err)
			}
			if o := await(t, queued, "the queued run"); o.err != nil {
				t.Fatalf("the queued run, handed a slot: %v", o.err)
			}

			holders[0] = hold(t, p, tc.class) // the lane full again
			ctx, cancel := context.WithCancel(t.Context())
			waiting := start(ctx, p, quick(tc.class))
			awaitWaiting(t, p, tc.class, 1)
			cancel()
			if o := await(t, waiting, "the cancelled waiter"); !errors.Is(o.err, context.Canceled) || errors.Is(o.err, gitproc.ErrBusy) {
				t.Fatalf("a waiter whose caller went away: %v, want context.Canceled and not ErrBusy", o.err)
			}
			for _, h := range holders {
				if o := h.end(t); o.err != nil {
					t.Fatal(o.err)
				}
			}
		})
	}
}

// A READ IS NEVER QUEUED BEHIND TRANSFERS: slow clients holding every transfer
// slot cost the node no read.
func TestAReadIsNeverQueuedBehindTransfers(t *testing.T) {
	t.Parallel()
	p := fakePool(t, `case "$1" in hold) `+holdBody+`;; esac`, gitproc.Options{MaxProcesses: 1, MaxTransfers: 2})
	gitproc.SetTimings(p, 300*time.Millisecond, time.Second)
	a, b := hold(t, p, gitproc.ClassTransfer), hold(t, p, gitproc.ClassTransfer)
	if _, err := p.Run(t.Context(), quick(gitproc.ClassRead)); err != nil {
		t.Fatalf("a read with every transfer slot held: %v", err)
	}
	a.end(t)
	b.end(t)
}

// MAINTENANCE IS NEVER REFUSED BEHIND TRANSFERS: the maintainer does not lose
// its turn because slow clients hold every transfer slot.
func TestMaintenanceIsNeverRefusedBehindTransfers(t *testing.T) {
	t.Parallel()
	p := fakePool(t, `case "$1" in hold) `+holdBody+`;; esac`, gitproc.Options{MaxProcesses: 1, MaxTransfers: 2})
	gitproc.SetTimings(p, 300*time.Millisecond, time.Second)
	a, b := hold(t, p, gitproc.ClassTransfer), hold(t, p, gitproc.ClassTransfer)
	if _, err := p.Run(t.Context(), quick(gitproc.ClassMaintenance)); err != nil {
		t.Fatalf("maintenance with every transfer slot held: %v", err)
	}
	a.end(t)
	b.end(t)
}

// nested is a Stdin whose first Read waits until every transfer of the case
// has started, then runs a read through the same pool — what a receive-pack's
// hook does — and ends.
type nested struct {
	p       *gitproc.Pool
	ctx     context.Context
	barrier *sync.WaitGroup
	once    sync.Once
	err     error
}

func (n *nested) Read([]byte) (int, error) {
	n.once.Do(func() {
		n.barrier.Done()
		n.barrier.Wait()
		_, n.err = n.p.Run(n.ctx, gitproc.Cmd{Args: []string{"version"}, Class: gitproc.ClassRead, Deadline: gitproc.ReadDeadline})
	})
	if n.err != nil {
		return 0, n.err
	}
	return 0, io.EOF
}

// A TRANSFER WAITING ON A READ NEVER DEADLOCKS: every transfer slot held by a
// run whose input waits on a read, and every read still runs.
func TestATransferWaitingOnAReadNeverDeadlocks(t *testing.T) {
	t.Parallel()
	p := fakePool(t, "cat >/dev/null", gitproc.Options{MaxProcesses: 1, MaxTransfers: 2})
	gitproc.SetTimings(p, time.Second, time.Second)
	var barrier sync.WaitGroup
	barrier.Add(2)
	var runs []<-chan outcome
	var readers []*nested
	for range 2 {
		n := &nested{p: p, ctx: t.Context(), barrier: &barrier}
		readers = append(readers, n)
		runs = append(runs, start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdin: n, Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute}))
	}
	for i, run := range runs {
		if o := await(t, run, "a transfer whose input runs a read"); o.err != nil || readers[i].err != nil {
			t.Fatalf("transfer %d: %v; its nested read: %v", i, o.err, readers[i].err)
		}
	}
}

// MAINTENANCE NEVER WAITS FOR A SLOT: half the cores, rounded up, a free slot
// or an immediate refusal — and a lane of its own.
func TestMaintenanceNeverWaitsForASlot(t *testing.T) {
	t.Parallel()
	body := `case "$1" in hold) ` + holdBody + `;; esac`
	p := fakePool(t, body, gitproc.Options{MaxProcesses: 4})
	gitproc.SetTimings(p, 10*time.Second, time.Second)
	a, b := hold(t, p, gitproc.ClassMaintenance), hold(t, p, gitproc.ClassMaintenance)
	res, err := p.Run(t.Context(), quick(gitproc.ClassMaintenance))
	if !errors.Is(err, gitproc.ErrBusy) || !strings.Contains(err.Error(), "at most 2 maintenance processes") {
		t.Fatalf("a third maintenance run on four cores: %v, want ErrBusy naming at most 2", err)
	}
	if res.Waited >= 5*time.Second {
		t.Fatalf("the refused maintenance run waited %v: it queued for a slot", res.Waited)
	}
	a.end(t)
	if _, err := p.Run(t.Context(), quick(gitproc.ClassMaintenance)); err != nil {
		t.Fatalf("maintenance after a holder ended: %v", err)
	}
	b.end(t)

	one := fakePool(t, body, gitproc.Options{MaxProcesses: 1})
	gitproc.SetTimings(one, 10*time.Second, time.Second)
	if _, err := one.Run(t.Context(), quick(gitproc.ClassMaintenance)); err != nil {
		t.Fatalf("maintenance on an empty one-core lane: %v", err)
	}
	c := hold(t, one, gitproc.ClassMaintenance)
	if _, err := one.Run(t.Context(), quick(gitproc.ClassMaintenance)); !errors.Is(err, gitproc.ErrBusy) {
		t.Fatalf("a second maintenance run on one core: %v, want ErrBusy", err)
	}
	c.end(t)

	four := fakePool(t, body, gitproc.Options{MaxProcesses: 4})
	gitproc.SetTimings(four, 10*time.Second, time.Second)
	var reads []holder
	for range 4 {
		reads = append(reads, hold(t, four, gitproc.ClassRead))
	}
	if _, err := four.Run(t.Context(), quick(gitproc.ClassMaintenance)); err != nil {
		t.Fatalf("maintenance with every read slot held: %v", err)
	}
	for _, r := range reads {
		r.end(t)
	}
}

// A RESERVED SLOT IS HELD UNTIL IT IS RELEASED: taken or refused busy at once,
// it keeps the lane's slot before and between its processes (another
// maintenance run and another reservation are refused meanwhile) and frees it
// on Release, once. A released reservation runs nothing, and one runs no
// class but the lane's.
//
// Mutation: release the slot as each Reserved.Run ends, and the run refused
// between two processes is admitted.
func TestAReservedSlotIsHeldUntilItIsReleased(t *testing.T) {
	t.Parallel()
	p := fakePool(t, `case "$1" in hold) `+holdBody+`;; esac`, gitproc.Options{MaxProcesses: 1})
	gitproc.SetTimings(p, 10*time.Second, time.Second)
	r, err := p.Reserve()
	if err != nil {
		t.Fatalf("Reserve on a free one-slot lane: %v", err)
	}
	if _, err := p.Reserve(); !errors.Is(err, gitproc.ErrBusy) || !strings.Contains(err.Error(), "at most 1 maintenance") {
		t.Fatalf("a second Reserve on one slot: %v, want ErrBusy naming the lane", err)
	}
	for range 2 {
		if _, err := r.Run(t.Context(), quick(gitproc.ClassMaintenance)); err != nil {
			t.Fatalf("a process in the reserved slot: %v", err)
		}
		if _, err := p.Run(t.Context(), quick(gitproc.ClassMaintenance)); !errors.Is(err, gitproc.ErrBusy) {
			t.Fatalf("a maintenance run beside the reservation, between its processes: %v, want ErrBusy", err)
		}
	}
	if _, err := r.Run(t.Context(), quick(gitproc.ClassRead)); !errors.Is(err, gitproc.ErrInvalid) {
		t.Fatalf("a read in a reserved maintenance slot: %v, want ErrInvalid", err)
	}
	r.Release()
	r.Release()
	if _, err := r.Run(t.Context(), quick(gitproc.ClassMaintenance)); !errors.Is(err, gitproc.ErrInvalid) {
		t.Fatalf("a process in a released reservation: %v, want ErrInvalid", err)
	}
	a := hold(t, p, gitproc.ClassMaintenance)
	if _, err := p.Reserve(); !errors.Is(err, gitproc.ErrBusy) {
		t.Fatalf("Reserve with the lane's one slot running: %v, want ErrBusy — and the double Release freed none", err)
	}
	a.end(t)
	again, err := p.Reserve()
	if err != nil {
		t.Fatalf("Reserve once the slot is free again: %v", err)
	}
	again.Release()
}

// treeBody backgrounds a grandchild, records its pid and waits on it.
//
// THE LEADER OUTLIVES IT: a group's processes are signalled one after another, and a
// leader that ended with its grandchild could exit 0 before its own signal reached it,
// which macOS allows, in a run the pool did kill.
func treeBody(pids pidFile) string {
	return "sleep 600 & echo $! > " + pids.shell() + "; wait; exec sleep 600"
}

// A DEADLINE ENDS THE WHOLE TREE, the grandchild with the leader.
func TestADeadlineEndsTheWholeTree(t *testing.T) {
	t.Parallel()
	pids := newPIDFile(t)
	p := fakePool(t, treeBody(pids), gitproc.Options{})
	o, pid := pastItsDeadline(t, p, pids, 300*time.Millisecond)
	if !errors.Is(o.err, gitproc.ErrDeadline) || o.res.Exit != -1 {
		t.Fatalf("a run past its deadline: exit %d, %v; want ErrDeadline and a signal", o.res.Exit, o.err)
	}
	if !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
		t.Fatalf("the grandchild %d outlived its run", pid)
	}
}

// A CANCELLED REQUEST KILLS THE WHOLE TREE: a client that hangs up takes
// everything its git started with it.
func TestACancelledRequestKillsTheWholeTree(t *testing.T) {
	t.Parallel()
	pids := newPIDFile(t)
	p := fakePool(t, treeBody(pids), gitproc.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, p, gitproc.Cmd{Args: []string{"x"}, Class: gitproc.ClassRead, Deadline: time.Minute})
	pid := pids.read(t)
	cancel()
	if o := await(t, done, "a cancelled run"); !errors.Is(o.err, context.Canceled) {
		t.Fatalf("a cancelled run: %v, want context.Canceled", o.err)
	}
	if !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
		t.Fatalf("the grandchild %d outlived its cancelled run", pid)
	}
}

// A PROCESS THAT IGNORES SIGTERM IS KILLED KillGrace later — and Run returns.
//
// The pool arms the wait between the two signals through the case
// (gitproc.SeeGrace), which records the grace and ends the wait at once, so
// the grace is checked exactly, not off the wall clock: a bound on how long Run
// took fails a loaded runner, and is too loose to tell KillGrace's 5s apart.
//
// Mutation: arm the grace with the KillGrace constant rather than the pool's
// own — the pool waits 5s, not the 300ms the case set; send no SIGKILL once
// the grace ends — the run ignoring SIGTERM never returns.
func TestAProcessThatIgnoresTerminateIsKilled(t *testing.T) {
	t.Parallel()
	pids := newPIDFile(t)
	// The trap precedes the tree, so once the pid is written leader and
	// grandchild both ignore SIGTERM (an ignored signal survives exec).
	p := fakePool(t, "trap '' TERM; "+treeBody(pids), gitproc.Options{})
	gitproc.SetTimings(p, 10*time.Second, 300*time.Millisecond)
	var (
		mu     sync.Mutex
		graces []time.Duration
	)
	gitproc.SeeGrace(p, func(grace time.Duration) <-chan time.Time {
		mu.Lock()
		defer mu.Unlock()
		graces = append(graces, grace)
		ended := make(chan time.Time, 1)
		ended <- time.Time{}
		return ended
	})
	o, pid := pastItsDeadline(t, p, pids, 200*time.Millisecond)
	if !errors.Is(o.err, gitproc.ErrDeadline) {
		t.Fatalf("a run ignoring SIGTERM: %v, want ErrDeadline", o.err)
	}
	mu.Lock()
	armed := slices.Clone(graces)
	mu.Unlock()
	if len(armed) == 0 {
		t.Fatal("the pool sent SIGTERM and armed no wait before SIGKILL")
	}
	for _, grace := range armed {
		if grace != 300*time.Millisecond {
			t.Errorf("the pool waited %v between SIGTERM and SIGKILL, want the 300ms grace the case set", grace)
		}
	}
	if !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
		t.Fatalf("the grandchild %d ignoring SIGTERM outlived its run", pid)
	}
}

// blockingWriter accepts its first Write and blocks every later one until
// release closes; blocked closes as the second begins to block.
type blockingWriter struct {
	mu      sync.Mutex
	writes  int
	blocked chan struct{}
	release chan struct{}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	n := w.writes
	w.mu.Unlock()
	if n == 1 {
		return len(p), nil
	}
	if n == 2 {
		close(w.blocked)
	}
	<-w.release
	return len(p), nil
}

// keepalive is a Stdin answering a byte every interval until until closes,
// then EOF: it keeps a run MOVING, since the stall watch counts what a run
// reads.
type keepalive struct {
	until    <-chan struct{}
	interval time.Duration
}

func (r *keepalive) Read(p []byte) (int, error) {
	select {
	case <-r.until:
		return 0, io.EOF
	case <-time.After(r.interval): //fixedwait:simulated a client answering a byte every interval
		p[0] = 'x'
		return 1, nil
	}
}

// A STALLED TRANSFER IS KILLED: a process that has stopped, and a CLIENT that
// has stopped reading — killed with the client's Write still blocked, and
// answered only once that Write returns.
//
// The second case waits until its client HAS stopped reading rather than
// assume it: the stall runs from the process's start, so a process starved of
// CPU before its first output is the first case's silent one, killed before
// the client's second Write began. So the run reads a byte every 10ms until
// that Write blocks, and only then stands still.
func TestAStalledTransferIsKilled(t *testing.T) {
	t.Parallel()
	t.Run("a silent process", func(t *testing.T) {
		t.Parallel()
		p := fakePool(t, "sleep 600", gitproc.Options{})
		o := await(t, start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Class: gitproc.ClassTransfer, Share: suiteShare,
			Deadline: time.Minute, Stall: 300 * time.Millisecond}), "a silent run")
		if !errors.Is(o.err, gitproc.ErrStalled) {
			t.Fatalf("a silent run: %v, want ErrStalled", o.err)
		}
	})
	t.Run("a client that stops reading", func(t *testing.T) {
		t.Parallel()
		pids := newPIDFile(t)
		p := fakePool(t, "echo $$ > "+pids.shell()+"; yes", gitproc.Options{})
		w := &blockingWriter{blocked: make(chan struct{}), release: make(chan struct{})}
		in := &keepalive{until: w.blocked, interval: 10 * time.Millisecond}
		done := start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdin: in, Stdout: w,
			Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute, Stall: 300 * time.Millisecond})
		pid := pids.read(t)
		select {
		case <-w.blocked:
		case o := <-done:
			t.Fatalf("Run returned (%v) before its client stopped reading, a byte read every 10ms", o.err)
		}
		if !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
			t.Fatalf("the stalled process %d was not killed while its client's Write blocked", pid)
		}
		select {
		case o := <-done:
			t.Fatalf("Run returned (%v) while the client's Write was still blocked", o.err)
		default:
		}
		close(w.release)
		if o := await(t, done, "a run whose client stopped reading"); !errors.Is(o.err, gitproc.ErrStalled) {
			t.Fatalf("a run whose client stopped reading: %v, want ErrStalled", o.err)
		}
	})
}

// trickle is a Stdin giving one byte every interval for n bytes.
type trickle struct {
	n        int
	interval time.Duration
}

func (r *trickle) Read(p []byte) (int, error) {
	if r.n == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.interval) //fixedwait:simulated a client trickling its input a byte every interval
	r.n--
	p[0] = 'x'
	return 1, nil
}

// A MOVING TRANSFER IS NOT STALLED — whichever of its three streams moves:
// stdout, stderr only (a receive-pack relaying its hook's keepalives to a
// client without side-band), or stdin.
func TestAMovingTransferIsNotStalled(t *testing.T) {
	t.Parallel()
	loop := func(redirect string) string {
		return "i=0; while [ $i -lt 30 ]; do echo x" + redirect + "; sleep 0.1; i=$((i+1)); done"
	}
	for name, tc := range map[string]struct {
		body  string
		stdin io.Reader
	}{
		"stdout": {body: loop("")},
		"stderr": {body: loop(" >&2")},
		"stdin":  {body: "cat >/dev/null", stdin: &trickle{n: 30, interval: 100 * time.Millisecond}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fakePool(t, tc.body, gitproc.Options{})
			var out bytes.Buffer
			o := await(t, start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdin: tc.stdin, Stdout: &out,
				Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute, Stall: 2 * time.Second}), "a moving run")
			if o.err != nil {
				t.Fatalf("a run moving on %s every 100ms with a 2s stall: %v", name, o.err)
			}
			if name == "stdout" && strings.Count(out.String(), "x\n") != 30 {
				t.Fatalf("stdout carried %q", out.String())
			}
		})
	}
}

// NOTHING A RUN STARTED OUTLIVES IT: a backgrounded child is swept after the
// leader is reaped.
func TestNothingARunStartedOutlivesIt(t *testing.T) {
	t.Parallel()
	pids := newPIDFile(t)
	p := fakePool(t, "sleep 600 >/dev/null 2>&1 & echo $! > "+pids.shell()+"; exit 0", gitproc.Options{})
	if _, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x"}, Class: gitproc.ClassRead, Deadline: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if pid := pids.read(t); !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
		t.Fatalf("the backgrounded %d outlived the run that started it", pid)
	}
}

// A STRAGGLER HOLDING STDOUT DOES NOT HOLD RUN: the sweep ends it, which closes
// the pipes — the drain watch never has to.
//
// Who closed the pipes is read off the pool's own reports (the sweep's line
// for the straggler, none from the drain watch), never the wall clock: a time
// bound fails a loaded runner and passes a pool that never swept, whose drain
// watch frees Run within the case's 300ms grace. A Run the straggler held would not answer
// inside the hang detector.
//
// Mutation: skip the sweep — the straggler outlives the run, and the drain
// watch releases the pipes it holds.
func TestAStragglerHoldingStdoutDoesNotHoldRun(t *testing.T) {
	t.Parallel()
	pids := newPIDFile(t)
	var logs logBuffer
	p := fakePool(t, "sleep 600 & echo $! > "+pids.shell()+"; exit 0", gitproc.Options{Logger: logs.logger()})
	gitproc.SetTimings(p, 10*time.Second, 300*time.Millisecond)
	o := await(t, start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Class: gitproc.ClassRead, Deadline: time.Minute}), "a run with a straggler")
	if o.err != nil {
		t.Fatal(o.err)
	}
	if pid := pids.read(t); !procgrouptest.AwaitGone(t, pid, 10*time.Second) {
		t.Fatalf("the straggler %d outlived the run", pid)
	}
	if logs.lines("code_git_straggler_killed") != 1 {
		t.Errorf("the sweep did not log the straggler it killed:\n%s", logs.String())
	}
	if n := logs.lines("code_git_pipe_held"); n != 0 {
		t.Errorf("the drain watch released %d pipes the sweep should have closed:\n%s", n, logs.String())
	}
}

// slowWriter keeps up while the process runs and falls behind once exited
// closes: each later Write takes delay and is counted slow. The Write that
// reaches hold bytes writes the file holding (the stand-in's cue to write the
// rest) and holds until exited closes, so the process exits with that rest in
// the pipe behind a Write the drain watch must leave alone.
type slowWriter struct {
	delay   time.Duration
	hold    int64
	holding string
	exited  chan struct{}
	n       int64 // the bytes it was given
	slow    int   // the Writes that took delay
}

func (w *slowWriter) Write(p []byte) (int, error) {
	if w.n < w.hold && w.n+int64(len(p)) >= w.hold {
		if err := os.WriteFile(w.holding, nil, 0o600); err != nil {
			return 0, err
		}
		<-w.exited
	}
	select {
	case <-w.exited:
		time.Sleep(w.delay) //fixedwait:simulated a client whose Write outlasts KillGrace
		w.slow++
	default:
	}
	w.n += int64(len(p))
	return len(p), nil
}

// A SLOW READER RECEIVES EVERY BYTE, though the process exited before a last
// Write slower than KillGrace, which a watch ignoring the copier's state cuts.
//
// The stand-in writes its last page (what any pipe holds unread) only once its
// reader holds a Write, released once the pool counts the process gone, just
// before it drains: the drain watch finds the copier in a slow Write with that
// page behind it, whatever the pipe's size. Slow in every Write overruns the
// hang detector on a small pipe; slow only after exit finds the pipe empty.
//
// Mutation: judge a copier by the time since its last read whatever it is
// doing (heldFor without its state): the last page never arrives.
func TestASlowReaderReceivesEveryByte(t *testing.T) {
	t.Parallel()
	const size, last = 1 << 20, 4 << 10
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	holding := filepath.Join(t.TempDir(), "holding")
	var logs logBuffer
	p := fakePool(t, fmt.Sprintf("head -c %d /dev/zero; while [ ! -e %s ]; do sleep 0.01; done; head -c %d /dev/zero; exit 0",
		size-last, shellword.Quote(holding), last), gitproc.Options{Metrics: rec, Logger: logs.logger()})
	gitproc.SetTimings(p, 10*time.Second, 300*time.Millisecond)
	exited := make(chan struct{})
	release := sync.OnceFunc(func() { close(exited) })
	t.Cleanup(release) // a case that fails before the release leaves no Write holding
	w := &slowWriter{delay: 500 * time.Millisecond, hold: size - last, holding: holding, exited: exited}
	done := start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdout: w, Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute})
	awaitGauge(t, rec, metrics.CodeGitProcesses, "transfer", 0) // reaped, its group swept: Run drains next
	release()
	o := await(t, done, "a run with a slow reader")
	if o.err != nil || w.n != size {
		t.Errorf("a slow reader got %d of %d bytes: %v", w.n, size, o.err)
	}
	if w.slow == 0 {
		t.Error("no Write took longer than KillGrace once the process had exited: the drain watch judged none")
	}
	if n := logs.lines("code_git_pipe_held"); n != 0 {
		t.Errorf("the drain watch released %d pipes under a reader's Write:\n%s", n, logs.String())
	}
}

// AN ESCAPED DESCENDANT DOES NOT HOLD RUN: a process that left the group (out
// of the sweep's reach) and holds stdout and stderr open has both pipes closed
// by the drain watch once they sit empty for KillGrace — and says so.
func TestAnEscapedDescendantDoesNotHoldRun(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "escaped")
	pids := newPIDFile(t)
	var logs logBuffer
	p := fakePool(t, escapeEnv+"="+shellword.Quote(ready)+" "+shellword.Quote(self)+" & echo $! > "+pids.shell()+
		"; while [ ! -e "+shellword.Quote(ready)+" ]; do sleep 0.01; done; exit 0", gitproc.Options{Logger: logs.logger()})
	gitproc.SetTimings(p, 10*time.Second, 300*time.Millisecond)
	done := start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Class: gitproc.ClassRead, Deadline: time.Minute})
	pid := pids.read(t)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if o := await(t, done, "a run whose descendant escaped its group"); o.err != nil {
		t.Fatal(o.err)
	}
	for _, stream := range []string{"stdout", "stderr"} {
		if logs.lines("code_git_pipe_held", "stream="+stream) != 1 {
			t.Errorf("the drain watch did not report releasing %s:\n%s", stream, logs.String())
		}
	}
}

// blockedReader blocks its first Read until release closes, then ends.
type blockedReader struct{ release chan struct{} }

func (r *blockedReader) Read([]byte) (int, error) {
	<-r.release
	return 0, io.EOF
}

// RUN RETURNS ONLY AFTER ITS INPUT ENDS — and still kills on time: the process
// is reaped while the caller's Read blocks, and Run waits for that Read rather
// than leave a goroutine inside it.
//
// Both halves are read off the pool, never the clock: the processes gauge
// says reaped and swept with the Read blocked, and the Read ends only once the
// drain waits for stdin (gitproc.OnDrain), when a Run not waiting has answered.
//
// Mutation: drain git's own streams alone, leaving stdin's copier inside the
// caller's Read — Run answers with the Read still blocked; reap the process
// only once its input has ended — the gauge never counts it gone.
func TestRunReturnsOnlyAfterItsInputEnds(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	p := fakePool(t, "sleep 600", gitproc.Options{Metrics: rec})
	input := make(chan struct{})
	waits := sync.OnceFunc(func() { close(input) })
	gitproc.OnDrain(p, func(stream string) {
		if stream == "stdin" {
			waits()
		}
	})
	in := &blockedReader{release: make(chan struct{})}
	done := start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdin: in, Class: gitproc.ClassTransfer, Share: suiteShare,
		Deadline: time.Minute, Stall: 200 * time.Millisecond})
	awaitGauge(t, rec, metrics.CodeGitProcesses, "transfer", 0) // reaped and swept: the Read is still blocked
	select {
	case <-input:
	case o := <-done:
		t.Fatalf("Run returned (%v) with its input's Read still blocked", o.err)
	case <-time.After(hang): //fixedwait:liveness
		t.Fatalf("Run's drain had not waited for its input after %v", hang)
	}
	close(in.release)
	if o := await(t, done, "a run whose input blocks"); !errors.Is(o.err, gitproc.ErrStalled) {
		t.Fatalf("a stalled run with a blocked input: %v, want ErrStalled", o.err)
	}
}

var errBoom = errors.New("boom")

// failingReader gives some bytes, then fails with err (errBoom when nil).
type failingReader struct {
	given bool
	err   error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.given {
		r.given = true
		return copy(p, "0123456789"), nil
	}
	if r.err != nil {
		return 0, r.err
	}
	return 0, errBoom
}

// silentReader answers every Read with nothing and no error.
type silentReader struct{}

func (silentReader) Read([]byte) (int, error) { return 0, nil }

// THE CALLER SEES ITS OWN INPUT ERROR — and only io.EOF ITSELF ends what git
// was given (objstore.Fill's rule): io.ErrUnexpectedEOF and a wrapped io.EOF
// are the caller's failure, and a reader answering nothing a hundred times
// running is stuck (io.ErrNoProgress, bufio's judgement), never spun on: none
// hands git a whole input.
func TestTheCallerSeesItsOwnInputError(t *testing.T) {
	t.Parallel()
	p := fakePool(t, "cat >/dev/null", gitproc.Options{})
	for name, tc := range map[string]struct {
		stdin io.Reader
		want  error
	}{
		"a failure":               {stdin: &failingReader{}, want: errBoom},
		"a body cut short":        {stdin: &failingReader{err: io.ErrUnexpectedEOF}, want: io.ErrUnexpectedEOF},
		"a wrapped end of file":   {stdin: &failingReader{err: fmt.Errorf("the client hung up: %w", io.EOF)}, want: io.EOF},
		"a reader giving nothing": {stdin: silentReader{}, want: io.ErrNoProgress},
	} {
		_, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x"}, Stdin: tc.stdin, Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute})
		if !errors.Is(err, gitproc.ErrInput) || !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want ErrInput wrapping %v", name, err, tc.want)
		}
	}
	if _, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x"}, Stdin: strings.NewReader("0123456789"), Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute}); err != nil {
		t.Fatalf("a reader ending in io.EOF itself: %v, want the whole input given", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errBoom }

// THE CALLER SEES ITS OWN OUTPUT ERROR — and the run ends at once: the pipe is
// closed under git, which would otherwise block on a full pipe until its
// deadline.
func TestTheCallerSeesItsOwnOutputError(t *testing.T) {
	t.Parallel()
	p := fakePool(t, "yes", gitproc.Options{})
	o := await(t, start(t.Context(), p, gitproc.Cmd{Args: []string{"x"}, Stdout: failingWriter{}, Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute}),
		"a run whose output failed")
	if !errors.Is(o.err, gitproc.ErrOutput) || !errors.Is(o.err, errBoom) {
		t.Fatalf("a run whose output failed: %v, want ErrOutput wrapping the writer's error", o.err)
	}
	if o.res.Took >= 30*time.Second {
		t.Fatalf("yes ran %v after its reader failed", o.res.Took)
	}
}

// A CAPTURE PAST ITS BOUND IS AN ERROR, never a short capture returned whole.
func TestACapturePastItsBoundIsAnError(t *testing.T) {
	t.Parallel()
	p := fakePool(t, `head -c "$2" /dev/zero`, gitproc.Options{})
	gitproc.SetCaptureMax(p, 64)
	_, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x", "100"}, Class: gitproc.ClassRead, Deadline: time.Minute})
	if !errors.Is(err, gitproc.ErrOutput) || !errors.Is(err, gitproc.ErrCaptureFull) {
		t.Fatalf("100 bytes into a 64-byte capture: %v, want ErrOutput and ErrCaptureFull", err)
	}
	var out bytes.Buffer
	if _, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x", "100"}, Stdout: &out, Class: gitproc.ClassRead, Deadline: time.Minute}); err != nil || out.Len() != 100 {
		t.Fatalf("100 bytes into a caller's Stdout: %d, %v", out.Len(), err)
	}
	res, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x", "64"}, Class: gitproc.ClassRead, Deadline: time.Minute})
	if err != nil || len(res.Stdout) != 64 {
		t.Fatalf("64 bytes into a 64-byte capture: %d, %v", len(res.Stdout), err)
	}
}

// AN ANSWER IS NOT A FAILURE: merge-base --is-ancestor's "no" is exit 1.
func TestAnAnswerIsNotAFailure(t *testing.T) {
	t.Parallel()
	c := gittest.NewClient(t)
	wt := c.Init(t)
	base := c.Commit(t, wt, map[string]string{"a": "1\n"}, "base")
	tip := c.Commit(t, wt, map[string]string{"a": "2\n"}, "tip")
	bare := gittest.Empty(t)
	gittest.Pack(t, c, bare, wt, tip)
	gittest.SetRefs(t, bare, map[string]string{"refs/heads/main": tip})
	p := realPool(t, gitproc.Options{})
	cmd := gitproc.Cmd{Dir: bare, Args: []string{"merge-base", "--is-ancestor", tip, base}, Class: gitproc.ClassRead, Deadline: gitproc.ReadDeadline, Answers: []int{1}}
	res, err := p.Run(t.Context(), cmd)
	if err != nil || res.Exit != 1 {
		t.Fatalf("is the tip an ancestor of its base, as an answer: exit %d, %v", res.Exit, err)
	}
	cmd.Answers = nil
	_, err = p.Run(t.Context(), cmd)
	var exit *gitproc.ExitError
	if !errors.As(err, &exit) || !errors.Is(err, gitproc.ErrFailed) || exit.Command != "merge-base" {
		t.Fatalf("the same without the answer: %v, want an ExitError of kind ErrFailed", err)
	}
}

// THE GAUGES COUNT RUNNING PROCESSES, and every admission — refused or not —
// is one wait observation.
func TestTheGaugesCountRunningProcesses(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	p := fakePool(t, `case "$1" in hold) `+holdBody+`;; esac`, gitproc.Options{MaxTransfers: 2, Metrics: rec})
	gitproc.SetTimings(p, 300*time.Millisecond, time.Second)
	a, b := hold(t, p, gitproc.ClassTransfer), hold(t, p, gitproc.ClassTransfer)
	awaitGauge(t, rec, metrics.CodeGitProcesses, "transfer", 2)
	if _, err := p.Run(t.Context(), quick(gitproc.ClassTransfer)); !errors.Is(err, gitproc.ErrBusy) {
		t.Fatalf("a third transfer: %v, want ErrBusy", err)
	}
	a.end(t)
	b.end(t)
	if got := reading(rec, metrics.CodeGitProcesses, "transfer").Value; got != 0 {
		t.Fatalf("with every transfer ended the gauge reads %v", got)
	}
	if got := reading(rec, metrics.CodeGitWait, "transfer").Count; got != 3 {
		t.Fatalf("%d transfer wait observations, want 3 (two admitted, one refused)", got)
	}
}

// A RUN COUNTS THE CPU OF ITS PROCESS TREE: upload-pack's child pack-objects
// does a clone's work, so the leader alone would read a clone as free. The
// reap counts the waited-for child: at least half what the same pack-objects
// spends run directly (the rest is noise). Every reap is one observation of
// crewlet.code.git.cpu under the run's class.
//
// The objects are LOOSE, so pack-objects deflates and deltas every one and
// spends well over the tenth of a second needed to rise above a start.
//
// Mutation: leave Result.CPU at zero and this fails.
func TestARunCountsTheCPUOfItsProcessTree(t *testing.T) {
	t.Parallel()
	dir, tip := looseHistory(t)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	p := realPool(t, gitproc.Options{Metrics: rec})
	// The pool's start (its version check, a read) is in the histogram already.
	before := map[string]metrics.Snapshot{
		"read": reading(rec, metrics.CodeGitCPU, "read"), "transfer": reading(rec, metrics.CodeGitCPU, "transfer"),
	}

	direct, err := p.Run(t.Context(), gitproc.Cmd{
		Dir: dir, Args: []string{"pack-objects", "--revs", "--stdout", "--delta-base-offset", "-q"},
		Stdin: strings.NewReader(tip + "\n"), Stdout: io.Discard, Class: gitproc.ClassRead, Deadline: time.Minute,
	})
	if err != nil {
		t.Fatalf("pack-objects of the history: %v", err)
	}
	switch {
	case direct.CPU <= 0:
		t.Fatalf("pack-objects of the history took %v and reports %v of CPU: a run counts none", direct.Took,
			direct.CPU)
	case direct.CPU < 100*time.Millisecond:
		t.Fatalf("pack-objects of the history spent %v of CPU, under the tenth of a second this case needs "+
			"to tell a process tree from its leader: the fixture is too small", direct.CPU)
	}
	request := pkt("command=fetch\n") + "0001" + pkt("ofs-delta\n") + pkt("no-progress\n") +
		pkt("want "+tip+"\n") + pkt("done\n") + "0000"
	served, err := p.Run(t.Context(), gitproc.Cmd{
		Dir: dir, Args: []string{"upload-pack", "--stateless-rpc", dir}, Protocol: "version=2",
		Stdin: strings.NewReader(request), Stdout: io.Discard, Class: gitproc.ClassTransfer, Share: suiteShare, Deadline: time.Minute,
	})
	if err != nil {
		t.Fatalf("upload-pack serving a clone: %v", err)
	}
	t.Logf("pack-objects run directly spent %v of CPU, upload-pack serving the same request %v", direct.CPU,
		served.CPU)
	if served.CPU < direct.CPU/2 {
		t.Errorf("upload-pack serving a clone spent %v of CPU and the same pack-objects run directly %v: "+
			"its child's CPU is not counted", served.CPU, direct.CPU)
	}
	for class, want := range map[string]time.Duration{"read": direct.CPU, "transfer": served.CPU} {
		s := reading(rec, metrics.CodeGitCPU, class)
		n := s.Count - before[class].Count
		got := time.Duration((s.Sum - before[class].Sum) * float64(time.Millisecond))
		if n != 1 || got < want-time.Millisecond || got > want+time.Millisecond {
			t.Errorf("%s{class=%s}: %d observations summing %v, want one of %v",
				metrics.CodeGitCPU, class, n, got, want)
		}
	}
}

// looseHistory is a repository configured with gitproc.RepoConfig whose
// history (four commits over a hundred ~30 KB text files, half edited in each)
// is LOOSE objects, and main's tip.
func looseHistory(t *testing.T) (dir, tip string) {
	t.Helper()
	c := gittest.NewClient(t)
	work := c.Init(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	words := make([]string, 4000)
	for i := range words {
		w := make([]byte, 2+rnd.IntN(8))
		for j := range w {
			w[j] = byte('a' + rnd.IntN(26))
		}
		words[i] = string(w)
	}
	text := func() string {
		var b strings.Builder
		for range 5000 {
			b.WriteString(words[rnd.IntN(len(words))])
			b.WriteByte(' ')
		}
		return b.String()
	}
	files, names := map[string]string{}, make([]string, 100)
	for i := range names {
		names[i] = fmt.Sprintf("d%d/f%02d.txt", i/10, i)
		files[names[i]] = text()
	}
	tip = c.Commit(t, work, files, "c0")
	for n := 1; n < 4; n++ {
		edits := map[string]string{}
		for _, name := range names {
			if rnd.IntN(2) == 0 {
				continue
			}
			parts := strings.Split(files[name], " ")
			for range 50 {
				parts[rnd.IntN(len(parts))] = fmt.Sprintf("changed%d", rnd.IntN(1000))
			}
			files[name] = strings.Join(parts, " ")
			edits[name] = files[name]
		}
		tip = c.Commit(t, work, edits, fmt.Sprintf("c%d", n))
	}
	dir = filepath.Join(work, ".git")
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(gitproc.RepoConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, tip
}

// reading is one series of the recorder.
func reading(rec *metrics.Recorder, name, class string) metrics.Snapshot {
	for _, s := range rec.Read() {
		if s.Name == name && s.Attrs["class"] == class {
			return s
		}
	}
	return metrics.Snapshot{}
}

// A RUN READS ITS TRACE TO THE END: a mebibyte of trace lines (far past a
// pipe's buffer) then a damage event returns at exit with the damage, never
// at its deadline for a writer it stopped reading.
//
// Mutation: stop reading the trace at a cap, and the stand-in blocks on its
// write until the deadline ends it — red.
func TestARunReadsItsTraceToTheEnd(t *testing.T) {
	t.Parallel()
	data := `{"event":"data","sid":"` + testSID + `","thread":"main","t_abs":0.1,"t_rel":0.1,"nesting":1,` +
		`"category":"index","key":"read","value":"` + strings.Repeat("v", 100) + `"}`
	damage := strings.TrimSuffix(errorLine(1, "index file %s is too small",
		"index file ./objects/pack/pack-1.idx is too small"), "\n")
	p := fakePool(t, "yes "+shellword.Quote(data)+" | head -n 8192 >&3\nprintf '%s\\n' "+shellword.Quote(damage)+" >&3\nexit 128",
		gitproc.Options{})
	start := time.Now()
	res, err := p.Run(t.Context(), gitproc.Cmd{Args: []string{"rev-list"}, Class: gitproc.ClassRead,
		Deadline: 20 * time.Second})
	var exit *gitproc.ExitError
	if !errors.As(err, &exit) || !errors.Is(exit.Kind, gitproc.ErrCorrupt) || res.Exit != 128 || res.Damage == nil {
		t.Fatalf("after %v: exit %d, damage %v, %v; want the stand-in's own exit with the damage it reported",
			time.Since(start), res.Exit, res.Damage, err) //fixedwait:measure the failure message's own reading, which decides nothing
	}
	if res.Trace.Events < 8192 {
		t.Errorf("the run read %d of the stream's lines, want every one", res.Trace.Events)
	}
}

// EVERY PROCESS IN THE TREE REPORTS TO ONE STREAM, since git hands the
// descriptor and environment to every child: a short push through
// receive-pack (exit 0, failure in its answer) carries index-pack's "early
// EOF" (depth 2) as its damage; a clone over a damaged reverse index carries
// pack-objects' position row; a commit-graph's damaged chunk table under
// upload-pack is named whichever process read it.
//
// Mutation: classify only the leader's own events (a sid with no "/") — the
// short push's arm is red.
func TestEveryProcessInTheTreeReportsToOneStream(t *testing.T) {
	t.Parallel()
	onNodeGits(t, everyProcessReportsOn)
}

// everyProcessReportsOn is TestEveryProcessInTheTreeReportsToOneStream on the
// git at git.
func everyProcessReportsOn(t *testing.T, git string) {
	f := newFixture(t)
	p := poolOn(t, git, gitproc.Options{})

	t.Run("a short push", func(t *testing.T) {
		d := &damaged{f: f, p: p}
		stdout, stderr, err := f.Client.Try(t, f.Work, strings.NewReader(f.tip()+"\n"),
			"pack-objects", "--revs", "--stdout", "-q")
		if err != nil {
			t.Fatalf("pack-objects of the history: %v\n%s", err, stderr)
		}
		d.dir = gittest.Empty(t)
		d.stdin = []byte(pkt(strings.Repeat("0", 40)+" "+f.tip()+" refs/heads/main\x00report-status\n") +
			"0000" + stdout[:300])
		res, err := p.Run(t.Context(), receiveCut(t, d))
		if err != nil || !errors.Is(res.Damage, gitproc.ErrCorrupt) {
			t.Fatalf("receive-pack over a short pack: %v, damage %v (formats %q); want an answer carrying "+
				"index-pack's damage", err, res.Damage, res.Trace.Formats)
		}
	})
	t.Run("a clone over a damaged reverse index", func(t *testing.T) {
		d := &damaged{f: f, p: p}
		d.dir, d.older, d.newer = f.packed(t)
		writeMidx(t, d)
		gittest.Damage(t, d.dir, gittest.MidxRidx)
		_, err := p.Run(t.Context(), fetchV2(d.dir, f.tip()))
		var dmg *gitproc.Damage
		if !errors.Is(err, gitproc.ErrCorrupt) || !errors.As(err, &dmg) || dmg.Parts != gitproc.PartMultiPackIndex {
			t.Fatalf("a clone over a damaged reverse index: %v, want pack-objects' damage to the index", err)
		}
	})
	t.Run("a commit-graph's chunk table under upload-pack", func(t *testing.T) {
		d := &damaged{f: f, p: p}
		d.dir, d.older, d.newer = f.packed(t)
		writeGraph(t, d)
		gittest.Damage(t, d.dir, gittest.GraphFirstChunkZeroed)
		res, err := p.Run(t.Context(), fetchV2(d.dir, f.tip()))
		var dmg *gitproc.Damage
		if err != nil || !errors.As(res.Damage, &dmg) || dmg.Parts != gitproc.PartChunk {
			t.Fatalf("a clone over a damaged graph: %v, damage %v; want the answer and the chunk named", err,
				res.Damage)
		}
	})
}

// A CRASH IS A SIGNAL THE POOL DID NOT SEND. A blob indexed at its pack's
// trailer (LT) kills a clone's pack-objects with SIGABRT on every git and every
// system, at a bounds check of git's own; upload-pack reports it (`%s died of
// signal %d`; 2.56 also `pack-objects died of signal %d`) and exits with an
// error, so the CHILD's crash is known only from the tree's reports, and the
// check's own report names no damage. A leader raising SIGSEGV is one too.
// Never one: a run the pool ended (as at its deadline), a run whose caller's
// output failed, whatever it died of after, and a leader dead of SIGPIPE (its
// consumer hung up), which git never reports.
func TestACrashIsASignalThePoolDidNotSend(t *testing.T) {
	t.Parallel()
	t.Run("a clone whose pack-objects dies of an entry indexed at its pack's trailer", func(t *testing.T) {
		t.Parallel()
		onNodeGits(t, func(t *testing.T, git string) {
			f := gittest.NewFixture(t)
			s := gittest.Bare(t, f)
			blob := strings.TrimSpace(f.Client.Run(t, f.Work, "rev-parse", f.Tip()+":big.txt"))
			gittest.Damage(t, s.Dir, gittest.EntryAtTrailer, blob)
			res, err := poolOn(t, git, gitproc.Options{}).Run(t.Context(), fetchV2(s.Dir, f.Tip()))
			if err == nil || res.Exit < 0 {
				t.Fatalf("the clone: exit %d, %v; want upload-pack to fail by itself", res.Exit, err)
			}
			if aborted := fmt.Sprintf("died of signal %d", syscall.SIGABRT); !strings.Contains(res.Stderr, aborted) ||
				!res.Trace.Reported("pack_pos_to_offset: out-of-bounds object at %u") {
				t.Fatalf("this git no longer aborts at its bounds check over an entry indexed at its pack's trailer "+
					"(formats %q, stderr %q): the case needs another damage that ends in a signal on every system",
					res.Trace.Formats, res.Stderr)
			}
			if !res.Crashed || res.Trace.Crashes == 0 {
				t.Errorf("Crashed %v with %d crash reports (formats %q), want its pack-objects' crash",
					res.Crashed, res.Trace.Crashes, res.Trace.Formats)
			}
			if res.Damage != nil || res.Trace.Kinds != 0 {
				t.Errorf("the crash reads as damage %v (kinds %v): git's bug report says nothing of what it read",
					res.Damage, res.Trace.Kinds)
			}
		})
	})
	for _, c := range []struct {
		name, body string
		stdout     io.Writer
		crashed    bool
	}{
		{name: "a leader that raises SIGSEGV", body: "kill -SEGV $$", crashed: true},
		{name: "a leader that dies of SIGPIPE", body: "kill -PIPE $$"},
		// The writer fails, yes ignores SIGPIPE and fails its write, then the
		// leader dies of SIGSEGV: the caller's own failure came first.
		{name: "a run whose caller's output failed", body: "trap '' PIPE; yes; kill -SEGV $$", stdout: failingWriter{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := fakePool(t, c.body, gitproc.Options{})
			res, _ := p.Run(t.Context(), gitproc.Cmd{Args: []string{"x"}, Stdout: c.stdout, Class: gitproc.ClassTransfer, Share: suiteShare,
				Deadline: time.Minute})
			if res.Exit >= 0 {
				t.Fatalf("exit %d, want the leader dead of a signal", res.Exit)
			}
			if res.Crashed != c.crashed {
				t.Errorf("Crashed %v, want %v", res.Crashed, c.crashed)
			}
		})
	}
	t.Run("a run the pool ended at its deadline", func(t *testing.T) {
		t.Parallel()
		pids := newPIDFile(t)
		p := fakePool(t, treeBody(pids), gitproc.Options{})
		o, _ := pastItsDeadline(t, p, pids, 300*time.Millisecond)
		if !errors.Is(o.err, gitproc.ErrDeadline) || o.res.Exit >= 0 {
			t.Fatalf("exit %d, %v; want ErrDeadline and a signal", o.res.Exit, o.err)
		}
		if o.res.Crashed {
			t.Error("a run the pool killed at its deadline reads as crashed")
		}
	})
}
