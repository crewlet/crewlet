//go:build unix

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// countingRuntime is a stand-in container runtime that says what a case's files
// hold: `container inspect`, `ps` and `exec` each print the file of their name and
// fail where it begins with "!", having said the rest on stderr. Every call is
// logged by its verb.
type countingRuntime struct{ dir, path string }

func newCountingRuntime(t *testing.T) countingRuntime {
	t.Helper()
	r := countingRuntime{dir: t.TempDir()}
	r.path = filepath.Join(r.dir, "docker")
	writeExecutable(t, r.path, `#!/bin/sh
d=`+shellword.Quote(r.dir)+`
echo "$1" >> "$d/calls"
[ -f "$d/$1" ] || exit 0
case "$(cat "$d/$1")" in
!*) sed 's/^!//' "$d/$1" >&2; exit 1;;
esac
cat "$d/$1"
`)
	return r
}

func (r countingRuntime) says(t *testing.T, verb, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, verb), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// calls is the verbs it was called with since last asked.
func (r countingRuntime) calls(t *testing.T) []string {
	t.Helper()
	at := filepath.Join(r.dir, "calls")
	raw, err := os.ReadFile(at)
	if err != nil {
		return nil
	}
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(raw))
}

// containerCell is a container backend on root driven through r, on a machine whose
// kernel files are files.
func containerCell(root string, r countingRuntime, files map[string]string) *Local {
	tree := fstest.MapFS{}
	for name, text := range files {
		tree[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return &Local{opts: LocalOptions{Placement: Container}, root: root, cli: containerCLI{path: r.path},
		groups: boxGroups{root: tree}}
}

// recorded makes a box under l's root that records run.
func recorded(t *testing.T, l *Local, id string, run boxRun) {
	t.Helper()
	layout, err := l.layout(id)
	if err != nil {
		t.Fatal(err)
	}
	madeBy(t, l, layout)
	if err := recordRun(layout, run); err != nil {
		t.Fatal(err)
	}
}

// usesOf is what [MachineUse] says each box uses, those it could not tell left out.
func usesOf(t *testing.T, m *Manager) (map[string]procgroup.Use, error) {
	t.Helper()
	own, boxes, err := MachineUse(t.Context(), m)
	if own == nil || own.Memory <= 0 {
		t.Errorf("this process uses %+v, want what it holds", own)
	}
	out := map[string]procgroup.Use{}
	for _, b := range boxes {
		if b.Use != nil {
			out[b.SandboxID] = *b.Use
		}
	}
	return out, err
}

const (
	containerID = "4f1d0c9b7a6e4f1d0c9b7a6e4f1d0c9b7a6e4f1d0c9b7a6e4f1d0c9b7a6e4f1d"
	v2Mount     = "30 23 0:26 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n"
	v1Mounts    = "41 37 0:33 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n" +
		"38 37 0:30 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"
	v2Memory = "anon 50\ninactive_file 30\nactive_file 15\nslab_reclaimable 5\n"
	v1Memory = "cache 9\ntotal_inactive_file 30\ntotal_active_file 20\n"
	// inBoxV2 is what an exec in a container on v2 says of its group.
	inBoxV2 = "=cpu.stat\nusage_usec 7000000\n=memory.current\n100\n=memory.stat\n" + v2Memory
)

// ofTheContainer is what every stand-in container here has used.
var ofTheContainer = procgroup.Use{CPU: 7 * time.Second, Memory: 50}

// WHAT A CONTAINER USES IS WHAT THE KERNEL COUNTS FOR ITS GROUP, read here with
// one question to the runtime for as long as the container lives, whichever way
// the runtime names and nests the group and whichever hierarchy counts it. Where
// this machine shows no such group the container is asked instead: another
// process of this machine may have the pid the runtime says.
//
// Mutation: take the group of the pid without asking whose it is, and a container
// on another machine uses what a stranger's service here does.
func TestWhatAContainerUsesIsWhatItsGroupCounts(t *testing.T) {
	t.Parallel()
	v2 := func(group string) map[string]string {
		dir := "sys/fs/cgroup" + group
		return map[string]string{"proc/self/mountinfo": v2Mount, "proc/4242/cgroup": "0::" + group + "\n",
			dir + "/cpu.stat": "usage_usec 7000000\nuser_usec 1\n", dir + "/memory.current": "100\n",
			dir + "/memory.stat": v2Memory}
	}
	nested := v2("/user.slice/libpod-" + containerID + ".scope")
	nested["proc/4242/cgroup"] = "0::/user.slice/libpod-" + containerID + ".scope/container\n"
	for name, tc := range map[string]struct {
		files  map[string]string
		inside string
		first  []string
		then   []string
		group  string
	}{
		"systemd's name for it": {files: v2("/system.slice/docker-" + containerID + ".scope"),
			first: []string{"container"}, group: "/system.slice/docker-" + containerID + ".scope"},
		"the runtime's own": {files: v2("/docker/" + containerID), first: []string{"container"}, group: "/docker/" + containerID},
		"with a group beneath it": {files: nested, first: []string{"container"},
			group: "/user.slice/libpod-" + containerID + ".scope"},
		"on v1": {files: map[string]string{"proc/self/mountinfo": v1Mounts,
			"proc/4242/cgroup": "4:memory:/docker/" + containerID + "\n2:cpu,cpuacct:/docker/" + containerID + "\n",
			"sys/fs/cgroup/cpu,cpuacct/docker/" + containerID + "/cpuacct.usage":    "7000000000\n",
			"sys/fs/cgroup/memory/docker/" + containerID + "/memory.usage_in_bytes": "100\n",
			"sys/fs/cgroup/memory/docker/" + containerID + "/memory.stat":           v1Memory}, first: []string{"container"},
			group: "/docker/" + containerID},
		"on another machine, a stranger's pid here": {files: v2("/system.slice/postgres.service"), inside: inBoxV2,
			first: []string{"container", "exec"}, then: []string{"container", "exec"}},
		"on another machine, on v1": {inside: "=cpuacct/cpuacct.usage\n7000000000\n=memory/memory.usage_in_bytes\n100\n" +
			"=memory/memory.stat\n" + v1Memory, first: []string{"container", "exec"}, then: []string{"container", "exec"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCountingRuntime(t)
			r.says(t, "container", "/"+ContainerPrefix+"box1 "+containerID+" 4242 running\n")
			r.says(t, "exec", tc.inside)
			l := containerCell(t.TempDir(), r, tc.files)
			recorded(t, l, "box1", boxRun{TurnID: "t1", Seat: "seat-1", Placement: Container})
			m := &Manager{providers: map[Placement]Provider{Container: l}}
			for i, asked := range [][]string{tc.first, tc.then} {
				got, err := usesOf(t, m)
				if want := map[string]procgroup.Use{"box1": ofTheContainer}; err != nil || !maps.Equal(got, want) {
					t.Errorf("reading %d: %+v, %v; want %+v", i, got, err, want)
				}
				if calls := r.calls(t); !slices.Equal(calls, asked) {
					t.Errorf("reading %d asked the runtime %v, want %v", i, calls, asked)
				}
			}
			// The group by which its processes are told, and none where that is another machine's.
			if _, boxes, err := MachineUse(t.Context(), m); err != nil || len(boxes) != 1 || boxes[0].Group != tc.group {
				t.Errorf("the box is said to be %+v (%v), want its group %q", boxes, err, tc.group)
			}
		})
	}
}

// A CONTAINER THAT RUNS NOTHING USES NOTHING, as does a box with none, whose image
// may take minutes to pull; one that cannot say is not told; and only a runtime that
// ought to have answered is an error.
//
// Mutation: take a runtime that has none of the containers for one that is down,
// and a node pulling an image says its machine cannot be read.
func TestAContainerThatCannotSayIsNotAnError(t *testing.T) {
	t.Parallel()
	const running = "/" + ContainerPrefix + "box1 " + containerID + " 4242 running\n"
	for name, tc := range map[string]struct {
		inspect, ps, exec string
		want              map[string]procgroup.Use
		failure           string
	}{
		"stopped": {inspect: "/" + ContainerPrefix + "box1 " + containerID + " 0 exited\n",
			want: map[string]procgroup.Use{"box1": {}}},
		"paused on another": {inspect: "/" + ContainerPrefix + "box1 " + containerID + " 4242 paused\n"},
		"not made yet": {inspect: "!no such container", ps: "other\trunning\n",
			want: map[string]procgroup.Use{"box1": {}}},
		"a runtime that is down":  {inspect: "!cannot connect", ps: "!cannot connect", failure: "cannot connect"},
		"an exec that fails":      {inspect: running, exec: "!no space left", failure: "no space left"},
		"a group it does not see": {inspect: running, exec: "=cpu.stat\nusage_usec 9\n", failure: ContainerPrefix + "box1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCountingRuntime(t)
			r.says(t, "container", tc.inspect)
			r.says(t, "ps", tc.ps)
			r.says(t, "exec", tc.exec)
			l := containerCell(t.TempDir(), r, nil)
			recorded(t, l, "box1", boxRun{TurnID: "t1", Placement: Container})
			got, err := usesOf(t, &Manager{providers: map[Placement]Provider{Container: l}})
			if !maps.Equal(got, tc.want) {
				t.Errorf("read %+v, want %+v", got, tc.want)
			}
			if (err == nil) != (tc.failure == "") || err != nil && !strings.Contains(err.Error(), tc.failure) {
				t.Errorf("read with %v, want %q", err, tc.failure)
			}
		})
	}
}

// A CONTAINER MADE AGAIN IS READ AGAIN: what was known of its group goes with it.
func TestAContainerMadeAgainIsFoundAgain(t *testing.T) {
	t.Parallel()
	r := newCountingRuntime(t)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	files := func(id string) fstest.MapFS {
		dir := "sys/fs/cgroup/docker/" + id
		return fstest.MapFS{"proc/self/mountinfo": {Data: []byte(v2Mount)},
			"proc/7/cgroup":   {Data: []byte("0::/docker/" + id)},
			dir + "/cpu.stat": {Data: []byte("usage_usec 7000000\n")}, dir + "/memory.current": {Data: []byte("50\n")}}
	}
	l := containerCell(t.TempDir(), r, nil)
	recorded(t, l, "box1", boxRun{TurnID: "t1", Placement: Container})
	for _, id := range []string{first, second} {
		r.says(t, "container", ContainerPrefix+"box1 "+id+" 7 running\n")
		l.groups.root = files(id)
		got, err := usesOf(t, &Manager{providers: map[Placement]Provider{Container: l}})
		if want := map[string]procgroup.Use{"box1": ofTheContainer}; err != nil || !maps.Equal(got, want) {
			t.Errorf("container %.4s…: read %+v, %v; want %+v", id, got, err, want)
		}
	}
}

// EVERY BOX ON THE MACHINE IS THERE ONCE, with whose it is: both cells keep theirs
// under one root and each lists them all; a cell an earlier revision configured
// still tells its own; and a Kubernetes box, on another machine, is none of them.
//
// Mutation: ask the configured cells alone, and the boxes of the runtime a company
// moved off are not told.
func TestEveryBoxOnTheMachineIsToldOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	direct := &Local{opts: LocalOptions{Placement: Direct}, root: root}
	old, now := newCountingRuntime(t), newCountingRuntime(t)
	old.says(t, "container", ContainerPrefix+"box2 "+containerID+" 4242 running\n")
	old.says(t, "exec", inBoxV2)
	now.says(t, "container", ContainerPrefix+"box3 "+containerID+" 0 exited\n")
	recorded(t, direct, "box1", boxRun{TurnID: "t1", Seat: "seat-1", Placement: Direct})
	recorded(t, direct, "box2", boxRun{TurnID: "t2", Seat: "seat-2", Placement: Container})
	recorded(t, direct, "box3", boxRun{Check: "change-1", Placement: Container})
	kube := NewFakeProvider()
	if _, err := kube.Create(t.Context(), Spec{TurnID: "t4"}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{providers: map[Placement]Provider{Direct: direct, Container: containerCell(root, now, nil),
		Kubernetes: kube},
		retired: map[Placement]Provider{Container: containerCell(root, old, nil)}}
	_, boxes, err := MachineUse(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range boxes {
		if b.Use == nil {
			t.Fatalf("what %s uses is not told", b.SandboxID)
		}
		got = append(got, fmt.Sprintf("%s %s%s of %s in %s: %v", b.SandboxID, b.TurnID, b.Check, b.Seat, b.Placement, *b.Use))
	}
	want := []string{"box1 t1 of seat-1 in direct: {0s 0}", "box2 t2 of seat-2 in container: {7s 50}",
		"box3 change-1 of  in container: {0s 0}"}
	if !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	if own, none, err := MachineUse(t.Context(), nil); err != nil || own == nil || own.CPU <= 0 || len(none) != 0 {
		t.Errorf("a node that makes no boxes read %+v and %+v, %v; want its own process alone", own, none, err)
	}
}

// WHAT A DIRECT BOX RAN IS THE BOX'S, NOT THE ENGINE'S, though it is the engine
// that waited for it: a command's work, and the server it left running.
//
// Mutation: wait for a box's command as for any other, and its work reads as this
// process's own.
//
// NOT PARALLEL: another case's work would be in this process's own.
func TestWhatADirectBoxRanIsNotTheEngines(t *testing.T) {
	l, err := NewLocal(LocalOptions{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := l.Create(t.Context(), Spec{TurnID: "t1", Seat: "seat-1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Kill(context.WithoutCancel(t.Context()), box.ID()) })
	m := &Manager{providers: map[Placement]Provider{Direct: l}}
	read := func() (procgroup.Use, procgroup.Use) {
		own, boxes, err := MachineUse(t.Context(), m)
		if err != nil || own == nil || len(boxes) != 1 || boxes[0].Use == nil {
			t.Fatalf("read %+v and %+v, %v; want this process and its one box", own, boxes, err)
		}
		return *own, *boxes[0].Use
	}
	self := selfTime(t)
	before, none := read()
	// more is what this process's own has gained past its work in the meantime, which
	// may be more than the box's: its readings are work too, on a machine that is busy.
	more := func(now procgroup.Use) time.Duration { return now.CPU - before.CPU - (selfTime(t) - self) }
	if none != (procgroup.Use{}) {
		t.Errorf("a box nothing ran in uses %+v", none)
	}
	const work = `i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done; times; sleep 300 >/dev/null 2>&1 &`
	if res, err := box.Exec(t.Context(), work, ExecOptions{TimeoutSec: 120}); err != nil || res.ExitCode != 0 {
		t.Fatalf("running in the box: %+v, %v", res, err)
	}
	after, used := read()
	t.Logf("the box used %+v, and this process went from %v to %v", used, before.CPU, after.CPU)
	if used.CPU < 50*time.Millisecond || used.Memory <= 0 {
		t.Errorf("the box reads as using %+v, want its loop's time and what its server holds", used)
	}
	if extra := more(after); extra > used.CPU/2 {
		t.Errorf("this process reads as using %v it did not, beside the box's %v", extra, used.CPU)
	}
	if err := l.Kill(t.Context(), box.ID()); err != nil {
		t.Fatal(err)
	}
	last, boxes, err := MachineUse(t.Context(), m)
	if err != nil || len(boxes) != 0 {
		t.Fatalf("with the box gone read %+v and %+v, %v", last, boxes, err)
	}
	if extra := more(*last); extra > used.CPU/2 {
		t.Errorf("with the box gone this process reads as using %v it did not, of the box's %v", extra, used.CPU)
	}
}

// A COMMAND'S OUTPUT HELD OPEN BLINDS NO READING: a process it leaves behind may hold it
// for as long as that lives, the command itself long reaped. Every box still says what
// it uses, that one its command's work too, and so does this process.
//
// Mutation: say what a command had once its output has ended, and no reading tells
// anything until then.
func TestAHeldOutputBlindsNoReading(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	m := &Manager{providers: map[Placement]Provider{Direct: local}}
	other, box := mustCreate(t, local, Spec{TurnID: "t1"}), mustCreate(t, local, Spec{TurnID: "t2"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	over := make(chan error, 1)
	go func() {
		_, err := box.Exec(ctx, `i=0; while [ $i -lt 30000 ]; do i=$((i+1)); done; sleep 300 & echo $$ > "$HOME/pid"`,
			ExecOptions{TimeoutSec: 300})
		over <- err
	}()
	if pid := readPID(t, filepath.Join(box.Home(), "pid")); !procgrouptest.AwaitGone(t, pid, 30*time.Second) {
		t.Fatalf("the command, pid %d, was never reaped", pid)
	}
	own, boxes, err := MachineUse(t.Context(), m)
	if err != nil || own == nil || own.CPU <= 0 || len(boxes) != 2 {
		t.Fatalf("read %+v and %+v, %v; want this process and both boxes", own, boxes, err)
	}
	for _, b := range boxes {
		if b.Use == nil || b.SandboxID == other.ID() && *b.Use != (procgroup.Use{}) ||
			b.SandboxID == box.ID() && (b.Use.CPU <= 0 || b.Use.Memory <= 0) {
			t.Errorf("turn %s's box uses %+v, want the loop's time and the memory of what it left for t2's, and "+
				"nothing for t1's", b.TurnID, b.Use)
		}
	}
	select {
	case err := <-over:
		t.Fatalf("the command returned, %v, with its output held: nothing was read beside it", err)
	default:
	}
	cancel()
	if err := <-over; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled, the command answered %v", err)
	}
}

// endless tells nothing until its context ends.
type endless struct{}

func (endless) Uses(ctx context.Context, _ map[string]bool) (procgroup.Use, map[string]procgroup.Use, error) {
	<-ctx.Done()
	return procgroup.Use{}, nil, ctx.Err()
}

// A COUNT OF THE PROCESSES THAT DOES NOT END HOLDS NOTHING ELSE UP: within [useWait]
// the node is told every box it has and what its containers use, and that this process
// and the direct boxes could not be told.
//
// Mutation: count with the reading's own context, and this never ends.
func TestACountThatDoesNotEndHoldsUpNothingElse(t *testing.T) {
	t.Parallel()
	root, r := t.TempDir(), newCountingRuntime(t)
	r.says(t, "container", "/"+ContainerPrefix+"box1 "+containerID+" 0 exited\n")
	l := containerCell(root, r, nil)
	recorded(t, l, "box1", boxRun{TurnID: "t1", Placement: Container})
	recorded(t, l, "box2", boxRun{TurnID: "t2", Placement: Direct})
	m := &Manager{providers: map[Placement]Provider{Container: l}}
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		own, boxes, err := machineUse(t.Context(), m, endless{})
		if took := time.Since(began); took != useWait {
			t.Errorf("the reading took %s, want %s", took, useWait)
		}
		if own != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("this process uses %+v, %v; want that it could not be told", own, err)
		}
		told := map[string]*procgroup.Use{}
		for _, b := range boxes {
			told[b.SandboxID] = b.Use
		}
		if len(told) != 2 || told["box1"] == nil || *told["box1"] != (procgroup.Use{}) || told["box2"] != nil {
			t.Errorf("the boxes say %+v, want the container's figure and none for the direct one", told)
		}
	})
}

// selfTime is the processor time this process has had, none of a child's in it.
func selfTime(t *testing.T) time.Duration {
	t.Helper()
	var had syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &had); err != nil {
		t.Fatal(err)
	}
	return time.Duration(had.Utime.Nano() + had.Stime.Nano())
}

// A KEPT BOX SAYS ITS RUN IS OVER, until its conversation's next turn takes it: what
// the run used is told at once, not once the box goes or is taken, which may be days.
//
// Mutation: leave the mark on a box taken, and a run in it is never seen at work.
func TestAKeptBoxSaysItsRunIsOver(t *testing.T) {
	t.Parallel()
	local := newDirect(t)
	m := &Manager{providers: map[Placement]Provider{Direct: local}}
	seat := uuid.NewString()
	box, _, err := local.CreateProvisioned(t.Context(), Spec{TurnID: "t1", Seat: seat, Placement: Direct}, nil)
	if err != nil {
		t.Fatal(err)
	}
	says := func(when, turn string, kept bool) {
		t.Helper()
		_, boxes, err := MachineUse(t.Context(), m)
		if err != nil || len(boxes) != 1 || boxes[0].TurnID != turn || boxes[0].Seat != seat || boxes[0].Kept != kept {
			t.Errorf("%s the box says %+v, %v; want turn %s's, kept %v", when, boxes, err, turn, kept)
		}
	}
	says("at work,", "t1", false)
	if _, err := local.KeepBox(t.Context(), box.ID(), nil, nil); err != nil {
		t.Fatal(err)
	}
	says("kept,", "t1", true)
	if _, _, err := local.TakeBox(t.Context(), KeptBox{Box: box.ID()}, Spec{TurnID: "t2", Seat: seat,
		Placement: Direct}); err != nil {
		t.Fatal(err)
	}
	says("taken,", "t2", false)
}
