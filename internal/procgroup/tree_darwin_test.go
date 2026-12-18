package procgroup

import (
	"errors"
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

// A PROCESS IS FOUND BY A VARIABLE IT WAS STARTED WITH, read from the kernel
// (readings_test.go holds what a reading's shape decides).
//
// An entry no reading tells from two variables is refused.
//
// Mutation: read the environment of another process, and this one is missed;
// take a value holding '=', and the refusal goes unsaid.
func TestAProcessIsFoundByTheVariableItWasStartedWith(t *testing.T) {
	t.Parallel()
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
	if procs, err := WithEnv(entry + "=1"); !errors.Is(err, ErrAmbiguousEntry) {
		t.Errorf("WithEnv(%q) = %v, %v; want ErrAmbiguousEntry", entry+"=1", procs, err)
	}
}
