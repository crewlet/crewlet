package procgroup

import (
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A PROCESS'S OWN LIVING CHILDREN, ALONE: not what its child started, which has
// a living parent, and not one that has exited and is not yet reaped.
//
// Mutation: name the zombie, or what descends from a child.
func TestChildrenAreAProcesssOwnLivingOnes(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "sleep 600 & echo $!; wait")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child := cmd.Process.Pid
	line := make([]byte, 32)
	n, err := out.Read(line)
	if err != nil {
		t.Fatalf("reading the grandchild's pid: %v", err)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(string(line[:n])))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	named := func() []int {
		t.Helper()
		children, err := Children()
		if err != nil {
			t.Fatalf("Children: %v", err)
		}
		var named []int
		for _, c := range children {
			named = append(named, c.PID)
		}
		return named
	}
	if got := named(); !slices.Contains(got, child) || slices.Contains(got, grandchild) {
		t.Fatalf("Children = %v, want pid %d in it and what that started, %d, not", got, child, grandchild)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitZombie(t, child)
	if got := named(); slices.Contains(got, child) {
		t.Fatalf("Children = %v, with pid %d, which has exited", got, child)
	}
}
