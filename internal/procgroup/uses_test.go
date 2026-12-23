//go:build linux || darwin

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// user is one process of a [procTable] that [usersTable] builds: its parent, the
// environment it was started with, the ticks it has spent and the kB it holds.
type user struct {
	parent    int
	env       string
	ticks, kb int64
	state     string
}

func usersTable(self int, users map[int]user) procTable {
	entries := map[string]fakeProc{}
	for pid, u := range users {
		entries[strconv.Itoa(pid)] = fakeProc{line: strings.Replace(
			cpuLine(pid, "sh", u.state, pid, u.ticks, 0, 0, 0), u.state+" 1 ", fmt.Sprintf("%s %d ", u.state, u.parent), 1)}
	}
	t := fakeTable(entries, nil)
	t.self, t.page = self, 4096
	t.environ = func(pid int) ([]byte, error) { return []byte(users[pid].env), nil }
	t.rollup = func(pid int) ([]byte, error) {
		if users[pid].state == "Z" {
			return nil, errNoProcess // It holds nothing to add up.
		}
		return fmt.Appendf(nil, "1-2 ---p 0 00:00 0   [rollup]\nRss:  999999 kB\nPss:   99999 kB\nPss_Dirty:  9999 kB\n"+
			"Pss_Anon:   %d kB\nPss_File:   9999 kB\nPss_Shmem:   1 kB\nShared_Clean:   9999 kB\n", users[pid].kb), nil
	}
	t.statm = func(int) ([]byte, error) { return []byte("0 0 0 0 0 0 0\n"), nil }
	return t
}

// EACH PROCESS COUNTS ONCE, for what it was started for or the nearest above it
// was, whatever it did to its environment and whether or not its parent is left;
// one started for what is not asked about is its parent's, or nobody's.
//
// Mutation: count by the environment alone, and a build that cleared it is
// nobody's; or let what this process started count as its own too.
func TestEachProcessCountsOnceForTheNearestItWasStartedFor(t *testing.T) {
	t.Parallel()
	const box = "BOX"
	table := usersTable(10, map[int]user{
		1:  {ticks: 1 << 20, kb: 1 << 20, state: "S"},                                  // init
		10: {parent: 1, env: "BOX=around\x00", ticks: 1, kb: 1, state: "S"},            // this process, in a box of another's
		11: {parent: 10, env: "PATH=/bin\x00", ticks: 2, kb: 2, state: "S"},            // what it started for itself
		12: {parent: 10, env: "HOME=/\x00BOX=a\x00", ticks: 4, kb: 4, state: "S"},      // a's
		13: {parent: 12, ticks: 8, kb: 8, state: "R"},                                  // and its build, with no environment
		14: {parent: 1, env: "BOX\x00a\x00", ticks: 16, kb: 16, state: "S"},            // a's too, an orphan bash is starting
		15: {parent: 13, env: "BOX=b\x00", ticks: 32, kb: 32, state: "S"},              // b's, though a's started it
		16: {parent: 15, env: "BOX=inner\x00", ticks: 64, kb: 64, state: "S"},          // a box of an engine in b
		17: {parent: 1, env: "BOX=inner\x00", ticks: 1 << 21, kb: 1 << 21, state: "S"}, // another's
		18: {parent: 12, env: "BOX=a\x00", ticks: 128, state: "Z"},                     // ended, and not yet waited for
		19: {parent: 99, ticks: 1 << 22, kb: 1 << 22, state: "S"},                      // one whose parent is not told
	})
	tally := &Tally{name: box, self: 10}
	own, by, err := tally.usesOf(t.Context(), table, map[string]bool{"a": true, "b": true, "gone": true})
	if err != nil {
		t.Fatal(err)
	}
	of := func(ticks, kb, holders int64) Use {
		return Use{CPU: time.Duration(ticks) * time.Second / 100, Memory: (kb + holders) << 10} // 1 kB of a tmpfs each
	}
	want := map[string]Use{"a": of(4+8+16+128, 4+8+16, 3), "b": of(32+64, 32+64, 2)}
	if own != of(1+2, 1+2, 2) || !maps.Equal(by, want) {
		t.Errorf("this process uses %+v and the rest %+v, want %+v and %+v", own, by, of(1+2, 1+2, 2), want)
	}
}

// A PROCESS'S MEMORY IS WHAT ENDING IT GIVES BACK, by the kernel's sum of its
// shares; where there is none to be had, what it holds alone; and nothing for one
// that ended meanwhile, which is no failure.
//
// Mutation: read its resident size, and the same library counts for every process
// that has it.
func TestAProcessesMemoryIsNoCopyOfAFile(t *testing.T) {
	t.Parallel()
	gone, forbidden := &fs.PathError{Err: errNoProcess}, &fs.PathError{Err: fs.ErrPermission}
	const older = "1-2 ---p 0 00:00 0   [rollup]\nRss:  999 kB\nPss:   99 kB\nShared_Clean:   9 kB\n"
	for name, tc := range map[string]struct {
		rollup    string
		rollupErr error
		statm     string
		statmErr  error
		want      int64
		fails     bool
	}{
		"added up by the kernel": {rollup: "Pss: 99 kB\nPss_Anon:  5 kB\nPss_File:  90 kB\nPss_Shmem:   4 kB\n",
			statm: "9 9 0 0 0 0 0", want: 9 << 10},
		"a kernel that does not": {rollup: older, statm: "900 100 60 1 0 9 0\n", want: 40 * 4096},
		"one that forbids it":    {rollupErr: forbidden, statm: "900 100 60 1 0 9 0\n", want: 40 * 4096},
		"one that has ended":     {rollupErr: gone, statmErr: gone},
		"one just ending":        {rollupErr: gone, statm: "0 0 0 0 0 0 0\n"},
		"no count at all":        {rollupErr: gone, statm: "lots\n", fails: true},
		"one that cannot be read": {rollupErr: forbidden, statmErr: errors.New("input/output error"),
			fails: true},
	} {
		table := procTable{page: 4096,
			rollup: func(int) ([]byte, error) { return []byte(tc.rollup), tc.rollupErr },
			statm:  func(int) ([]byte, error) { return []byte(tc.statm), tc.statmErr }}
		if got, err := table.memory(7); got != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: %d bytes, %v; want %d, an error %v", name, got, err, tc.want, tc.fails)
		}
	}
}

// CPU TIME IS COUNTED FOR AS LONG AS A MACHINE RUNS, a year of 64 processors here,
// in the ticks of Linux's records and of Apple silicon's clock, at 125 nanoseconds
// to three.
//
// Mutation: multiply first, and a year reads as less than a day.
func TestAYearOfCPUTimeIsCounted(t *testing.T) {
	t.Parallel()
	const year = 64 * 365 * 24 * time.Hour
	if got := counted(uint64(year/time.Second)*1024+512, uint64(time.Second), 1024); got != year+time.Second/2 {
		t.Errorf("at 1024 ticks a second it took %v, want %v", got, year+time.Second/2)
	}
	if got := counted(uint64(year)/125*3, 125, 3); got != year {
		t.Errorf("at 125 nanoseconds to three ticks it took %v, want %v", got, year)
	}
}

// aChildEnding is a system of one child, started for "a", that ends as a reading of
// it goes on: this process waits for it at the reading's step reaped, which puts
// its CPU time in this process's own, and its wait says so at the step said, or as many
// milliseconds after it is found ended as there are steps to that one.
type aChildEnding struct {
	tally        *Tally
	child        *os.Process
	step         int
	reaped, said int
}

const ofItsOwn, ofTheChild = 5 * time.Second, 7 * time.Second

// never is the step of a wait that does not say what its child had.
const never = math.MaxInt

func (e *aChildEnding) next() {
	if e.step == e.said {
		e.tally.waited(e.child, ofTheChild)
	}
	e.step++
}

func (e *aChildEnding) marked(string, map[string]bool) (scanned, map[int]string, error) {
	defer e.next()
	procs, marked := scanned{1: {}, 10: {Parent: 1}}, map[int]string{}
	if e.step < e.reaped {
		procs[11], marked[11] = Process{Parent: 10}, "a"
	}
	return procs, marked, nil
}

func (e *aChildEnding) cpu(pid int) (time.Duration, bool, error) {
	defer e.next()
	switch ended := e.step >= e.reaped; {
	case pid == 10 && ended:
		return ofItsOwn + ofTheChild, true, nil
	case pid == 10:
		return ofItsOwn, true, nil
	case ended:
		return 0, false, nil
	}
	return ofTheChild, true, nil
}

func (e *aChildEnding) memory(int) (int64, error) { return 0, nil }

func (e *aChildEnding) inspect(int) (Process, bool, error) {
	defer e.next()
	if e.step < e.reaped {
		return Process{}, true, nil
	}
	if late := e.said - e.step; late > 0 && e.said != never {
		e.said = never // By its step: the clock says it.
		time.AfterFunc(time.Duration(late)*time.Millisecond, func() { e.tally.waited(e.child, ofTheChild) })
	}
	return Process{}, false, nil
}

// A CHILD COUNTS ONCE WHENEVER IT ENDS, for what it was started for: with every
// step of a reading as the one it is waited for at, and every later one as the one
// its wait says so at. And where its wait never does, nothing is said for it, once it
// has had its time or the caller gives up.
//
// Mutation: take what is kept without asking whether a child has ended since, or
// whether each not waited for is still there; or read this process's own last.
func TestAChildThatEndsDuringAReadingCountsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := func(ctx context.Context, reaped, said int) (Use, map[string]Use, error) {
			e := &aChildEnding{tally: NewTally("BOX"), child: &os.Process{Pid: 11}, reaped: reaped, said: said}
			e.tally.self = 10
			e.tally.waitsFor(e.child, "a")
			return e.tally.usesOf(ctx, e, map[string]bool{"a": true})
		}
		for reaped := range 8 {
			for said := reaped; said < 12; said++ {
				own, by, err := read(t.Context(), reaped, said)
				if err != nil || own.CPU != ofItsOwn || by["a"].CPU != ofTheChild {
					t.Errorf("waited for at step %d and said at %d: %v of its own, %v for the child, %v; want %v and %v",
						reaped, said, own.CPU, by["a"].CPU, err, ofItsOwn, ofTheChild)
				}
			}
		}
		if own, by, err := read(t.Context(), 1, never); !errors.Is(err, errHeldOpen) {
			t.Errorf("a wait that never says read %v and %v, %v; want errHeldOpen", own, by, err)
		}
		stopped, stop := context.WithTimeout(t.Context(), saidWithin/2)
		defer stop()
		if own, by, err := read(stopped, 1, never); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a caller that gives up read %v and %v, %v; want its own end", own, by, err)
		}
	})
}

// childrenEnding is a system in which a child, started for "a", ends in every reading:
// as its table is read, or, where late, once this process's own count is, and the next
// starts. Each reading takes twice saidWithin, and a child is told of half of it after it
// ended.
type childrenEnding struct {
	tally *Tally
	late  bool
	ended int // Each with its CPU time in this process's own count.
	child *os.Process
}

func (e *childrenEnding) starts() {
	e.child = &os.Process{Pid: 11 + e.ended}
	e.tally.waitsFor(e.child, "a")
}

func (e *childrenEnding) ends() {
	ended := e.child
	time.AfterFunc(saidWithin/2, func() { e.tally.waited(ended, ofTheChild) })
	e.ended++
	e.starts()
}

func (e *childrenEnding) marked(string, map[string]bool) (scanned, map[int]string, error) {
	time.Sleep(2 * saidWithin)
	pid := e.child.Pid
	if !e.late {
		e.ends()
	}
	return scanned{1: {}, 10: {Parent: 1}, pid: {Parent: 10}}, map[int]string{pid: "a"}, nil
}

func (e *childrenEnding) cpu(pid int) (time.Duration, bool, error) {
	if pid != 10 {
		return 0, false, nil
	}
	had := ofItsOwn + time.Duration(e.ended)*ofTheChild
	if e.late {
		e.ends()
	}
	return had, true, nil
}

func (e *childrenEnding) memory(int) (int64, error) { return 0, nil }

func (e *childrenEnding) inspect(pid int) (Process, bool, error) {
	return Process{}, pid >= e.child.Pid, nil
}

// CHILDREN THAT END ONE AFTER ANOTHER ARE NO FAILURE, nor is a slow reading: where one
// ends in every reading, the last stands, short by that child and never long. A machine
// with no processor to spare would say nothing of what it uses otherwise.
//
// Mutation: limit the readings by the clock, or the wait for a child from the reading's
// start; or take what the children had from before the last reading.
func TestChildrenEndingThroughEveryReadingAreNoFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		late bool
		own  time.Duration
	}{
		{late: false, own: ofItsOwn},
		// This process's count was read before the last child was in it.
		{late: true, own: max(0, ofItsOwn-ofTheChild)},
	} {
		synctest.Test(t, func(t *testing.T) {
			e := &childrenEnding{tally: NewTally("BOX"), late: tc.late}
			e.tally.self = 10
			e.starts()
			own, by, err := e.tally.usesOf(t.Context(), e, map[string]bool{"a": true})
			if want := (takes - 1) * ofTheChild; err != nil || e.ended != takes || own.CPU != tc.own || by["a"].CPU != want {
				t.Errorf("late %v: with %d ended it read %v of its own and %v for the children, %v; want %d ended, %v and %v",
					tc.late, e.ended, own.CPU, by["a"].CPU, err, takes, tc.own, want)
			}
		})
	}
}

// aGrandchildEnding is a system of one child, started for "a", whose own child ends as
// a reading of it goes on: the child waits for it at the reading's step reaped, which
// puts its CPU time in the child's own; or, where one ends always, for one like it as
// each reading comes to it.
type aGrandchildEnding struct {
	step, reaped int
	always       bool
}

func (e *aGrandchildEnding) marked(string, map[string]bool) (scanned, map[int]string, error) {
	defer func() { e.step++ }()
	procs := scanned{1: {}, 10: {Parent: 1}, 11: {Parent: 10}}
	if e.always || e.step < e.reaped {
		procs[12] = Process{Parent: 11}
	}
	return procs, map[int]string{11: "a"}, nil
}

func (e *aGrandchildEnding) cpu(pid int) (time.Duration, bool, error) {
	defer func() { e.step++ }()
	switch ended := e.step >= e.reaped; {
	case pid == 12 && (ended || e.always):
		return 0, false, nil
	case pid == 12:
		return ofTheChild, true, nil
	case pid == 11 && ended && !e.always:
		return ofItsOwn + ofTheChild, true, nil
	}
	return ofItsOwn, true, nil
}

func (e *aGrandchildEnding) memory(int) (int64, error) { return 0, nil }

func (e *aGrandchildEnding) inspect(int) (Process, bool, error) { return Process{}, true, nil }

// WHAT ENDS BELOW A CHILD COUNTS ONCE TOO, with every step of a reading as the one it
// is waited for at. Where one ends through every reading, what is read is short of it
// and has it never twice.
//
// Mutation: read a child before its parent, and one waited for between the two counts
// twice; or keep a reading one was gone from, and it is in neither.
func TestAGrandchildThatEndsDuringAReadingCountsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		read := func(e *aGrandchildEnding) (time.Duration, time.Duration, error) {
			own, by, err := (&Tally{name: "BOX", self: 10}).usesOf(t.Context(), e, map[string]bool{"a": true})
			return own.CPU, by["a"].CPU, err
		}
		for reaped := range 8 {
			if own, a, err := read(&aGrandchildEnding{reaped: reaped}); err != nil || own != ofItsOwn ||
				a != ofItsOwn+ofTheChild {
				t.Errorf("waited for at step %d: %v of its own, %v for the child, %v; want %v and %v", reaped, own, a, err,
					ofItsOwn, ofItsOwn+ofTheChild)
			}
		}
		if own, a, err := read(&aGrandchildEnding{always: true}); err != nil || own != ofItsOwn || a != ofItsOwn {
			t.Errorf("with one always ending: %v of its own, %v for the child, %v; want %v for both", own, a, err, ofItsOwn)
		}
	})
}

// readings counts how often a system is read.
type readings struct {
	processes
	n int
}

func (r *readings) marked(name string, values map[string]bool) (scanned, map[int]string, error) {
	r.n++
	return r.processes.marked(name, values)
}

// ONE THAT HAS EXITED AND IS WAITED FOR BY NOBODY IS NO REASON TO READ AGAIN: beside a
// box's program that waits for none of its children, each reading would be taken as often
// as one may be.
//
// Mutation: ask macOS what it counts of one that has exited, or skip its record on
// Linux as one that is gone.
//
// NOT PARALLEL: another case's child ending is a reason to.
func TestAProcessNobodyWaitsForIsReadOnce(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/usr/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	awaitZombie(t, cmd.Process.Pid)
	sys, err := system()
	if err != nil {
		t.Fatal(err)
	}
	read := &readings{processes: sys}
	own, _, err := NewTally("CREWLET_PROCGROUP_NOBODY").usesOf(t.Context(), read, nil)
	if err != nil || own.CPU <= 0 || read.n != 1 {
		t.Errorf("read %d times as %+v, %v; want this process once", read.n, own, err)
	}
}

// WHAT IS KEPT FOR A VALUE GOES WHEN IT IS FORGOTTEN, whichever of its children
// are waited for after, and is never this process's.
//
// Mutation: keep what a child had whatever was forgotten, and a node keeps a line
// for every box it ever made.
func TestNothingIsKeptForAValueForgotten(t *testing.T) {
	t.Parallel()
	tally := NewTally("BOX")
	first, last := &os.Process{Pid: 11}, &os.Process{Pid: 12}
	tally.waitsFor(first, "a")
	tally.waitsFor(last, "a")
	tally.waited(first, time.Second)
	tally.Forget("a")
	tally.waited(last, time.Second)
	if so := tally.standing(); len(so.spent) != 0 || len(so.waiting) != 0 || so.all != 2*time.Second {
		t.Errorf("a forgotten value left %+v, want nothing but the 2s this process's count holds", so)
	}
}

// WHAT IS USED FOR A VALUE IS WHAT THE KERNEL SAYS AT ITS END: a shell runs a loop
// in a child whose environment is cleared, waits for it and stays. What is read
// then is what the shell's own reap reports, so the fields and their unit are the
// platform's; and it is read still once the shell has been waited for, and is never
// this process's.
//
// NOT PARALLEL: another case's work would be in this process's own.
func TestWhatIsUsedForAValueIsWhatItsReapReports(t *testing.T) {
	const name = "CREWLET_PROCGROUP_USES"
	value := strconv.Itoa(unix.Getpid())
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
		`/usr/bin/env -i /bin/sh -c 'i=0; while [ $i -lt 300000 ]; do i=$((i+1)); done'; echo spent; read -r _`)
	cmd.Env = []string{name + "=" + value}
	// OPEN UNTIL ITS END, so the shell stays, and stays a shell: as another program it
	// would have none of the loop's time on macOS.
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	line := make([]byte, 16)
	if n, err := stdout.Read(line); err != nil || strings.TrimSpace(string(line[:n])) != "spent" {
		t.Fatalf("waiting for the loop to end: %q, %v", line[:n], err)
	}
	tally := NewTally(name)
	uses := func() (Use, Use) {
		own, by, err := tally.Uses(t.Context(), map[string]bool{value: true, "none": true})
		if err != nil {
			t.Fatal(err)
		}
		if keys := slices.Collect(maps.Keys(by)); !slices.Equal(keys, []string{value}) {
			t.Fatalf("read %v, want %s alone", by, value)
		}
		return own, by[value]
	}
	own, read := uses()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = tally.Wait(cmd, value)
	after, kept := uses()
	reaped := cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	t.Logf("read %+v beside this process's %+v; the reap reported %v", read, own, reaped)
	if reaped < 50*time.Millisecond {
		t.Fatalf("the loop spent %v, too little for a unit taken wrong to show", reaped)
	}
	if apart := (read.CPU - reaped).Abs(); apart > 40*time.Millisecond {
		t.Errorf("read %v of CPU and the reap reported %v: more than four ticks apart", read.CPU, reaped)
	}
	if read.Memory <= 0 || own.CPU <= 0 {
		t.Errorf("a living process read %d bytes, and this one %v of CPU", read.Memory, own.CPU)
	}
	if kept != (Use{CPU: reaped}) || after.CPU-own.CPU > reaped/2 {
		t.Errorf("once waited for it read %+v, want the reap's %v; and this process's own went from %v to %v",
			kept, reaped, own.CPU, after.CPU)
	}
}

// WHAT THIS PROCESS TAKES IS IN ITS OWN MEMORY, byte for byte and once.
//
// NOT PARALLEL: another case's memory would be in the difference.
func TestWhatThisProcessTakesIsInItsOwnMemory(t *testing.T) {
	read := func() int64 {
		own, _, err := NewTally("CREWLET_PROCGROUP_NOBODY").Uses(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return own.Memory
	}
	const size, slack = 256 << 20, 32 << 20
	// Outside Go's heap, where the race detector keeps nothing beside it.
	held, err := unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Munmap(held) })
	before := read()
	for i := 0; i < size; i += 4096 {
		held[i] = 1
	}
	if took := read() - before; took < size-slack || took > size+slack {
		t.Errorf("256 MiB taken read as %d MiB more", took>>20)
	}
}
