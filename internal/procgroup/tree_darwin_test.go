package procgroup

import (
	"encoding/binary"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
)

// WHO IS RESPONSIBLE FOR A PROCESS IS ANSWERED ON THIS MACOS, by a call no SDK
// header declares: the case that goes red where a later one drops it.
func TestMacOSStillSaysWhoIsResponsible(t *testing.T) {
	t.Parallel()
	if who, err := Responsible(os.Getpid()); err != nil || who <= 0 {
		t.Fatalf("Responsible = %d, %v", who, err)
	}
	if _, err := lookUpResponsible("responsibility_no_such_call"); err == nil {
		t.Fatal("a call this macOS lacks was found")
	}
}

// WITHOUT THAT CALL A PROCESS'S GROUP AND ITS DESCENDANTS ARE STILL FOUND, and
// with it whatever names the process is too.
//
// Mutation: list only what the call names, and a macOS without it finds nothing;
// list under a pid whatever process holds it, and an ended root has a stranger's.
func TestAMacOSWithoutTheCallStillListsTheGroupAndTheDescendants(t *testing.T) {
	t.Parallel()
	start := func(setup func(*exec.Cmd)) int {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/sleep", "60")
		setup(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	child, stranger := start(func(*exec.Cmd) {}), start(Set)
	self := os.Getpid()
	holds := func(procs []Running, err error, pid int) bool {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(procs, func(r Running) bool { return r.PID == pid })
	}
	identity := func(pid int) Running {
		t.Helper()
		leader, err := Identify(pid)
		if err != nil {
			t.Fatal(err)
		}
		return Running(leader)
	}
	procs, err := under(identity(self), func(int32) int32 { return 0 })
	if !holds(procs, err, child) || !holds(procs, err, stranger) || holds(procs, err, self) {
		t.Fatalf("below %d without the call: %v, want %d and %d and not itself", self, procs, child, stranger)
	}
	// A root whose pid is now another process's has nothing under it.
	if procs, err := under(Running{PID: self, Start: "0"}, func(int32) int32 { return 0 }); err != nil || len(procs) != 0 {
		t.Fatalf("below an ended root at pid %d: %v, %v; want nobody", self, procs, err)
	}
	// The stranger stands in for a process init took: named by the call alone.
	procs, err = under(identity(child), func(pid int32) int32 {
		if int(pid) == stranger {
			return int32(child) //nolint:gosec // a pid
		}
		return 0
	})
	if !holds(procs, err, stranger) {
		t.Fatalf("below %d: %v, want %d, which names it responsible", child, procs, stranger)
	}
}

// A PROCESS IS FOUND BY A VARIABLE IT WAS STARTED WITH, and not by an argument
// spelled like one.
//
// A reading with no program, or short of its arguments, is not whole: an
// exec under way gives one, and its process is read again.
//
// Mutation: search the whole reading, and the argument is taken for a variable;
// take any reading as whole, and a torn one is.
func TestAProcessIsFoundByTheVariableItWasStartedWith(t *testing.T) {
	t.Parallel()
	raw := binary.NativeEndian.AppendUint32(nil, 2)
	raw = append(raw, "/bin/sleep\x00\x00\x00sleep\x00A=argument\x00B=variable\x00"...)
	if got, whole := startedWith(raw); !whole || slices.Contains(got, "A=argument") || !slices.Contains(got, "B=variable") {
		t.Fatalf("the environment reads %q (whole %v)", got, whole)
	}
	for _, torn := range [][]byte{nil, binary.NativeEndian.AppendUint32(nil, 2),
		append(binary.NativeEndian.AppendUint32(nil, 2), "\x00\x00sleep\x00B=variable\x00"...),
		append(binary.NativeEndian.AppendUint32(nil, 3), "/bin/sleep\x00\x00sleep\x00"...)} {
		if got, whole := startedWith(torn); whole {
			t.Errorf("a reading %q of no program, or short of its arguments, is whole: %q", torn, got)
		}
	}
	entry := "CREWLET_PROCGROUP_CASE=" + strconv.Itoa(os.Getpid())
	cmd := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	cmd.Env = []string{entry}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	procs, err := WithEnv(entry)
	if err != nil || len(procs) != 1 || procs[0].PID != cmd.Process.Pid {
		t.Fatalf("WithEnv = %v, %v, want pid %d alone", procs, err, cmd.Process.Pid)
	}
}

// A PROCESS BORN BEHIND ONE READING OF THE TABLE IS IN THE NEXT: XNU fills each
// record after taking the pids, so one reading can miss a child forked while it
// ran. The table is read until a reading adds nobody, and never past the bound.
//
// Mutation: read once, and the child forked behind it is missed; read until
// nothing changes, unbounded, and a table that keeps growing never answers.
func TestAProcessBornBehindAMacOSReadingIsInTheNext(t *testing.T) {
	t.Parallel()
	readings := []scanned{
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}},
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "12", Parent: 10}},
		{1: {Start: "1"}, 10: {Start: "10", Parent: 1}, 12: {Start: "12", Parent: 10}},
	}
	read := 0
	procs, err := settle(func() (scanned, error) {
		read++
		return readings[min(read, len(readings))-1], nil
	})
	if _, found := procs[12]; err != nil || !found || read != 3 {
		t.Fatalf("after %d readings the table is %v (%v); want 12, born behind the first, after 3", read, procs, err)
	}
	read = 0
	if _, err := settle(func() (scanned, error) {
		read++
		return scanned{read: {Start: StartTime(strconv.Itoa(read))}}, nil
	}); err != nil || read != scanTries {
		t.Fatalf("a table that keeps growing was read %d times (%v), want %d", read, err, scanTries)
	}
}
