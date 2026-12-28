//go:build unix

package sandbox

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// closedShell is one shell's closed box in a directory of its own: the box's own process,
// which waits so many seconds for a command, and what runs a command in it.
type closedShell struct {
	held string
	main func(wait int) *exec.Cmd
	run  func(argv ...string) *exec.Cmd
}

// inEachShell runs one case in a closed box of each shell that an image may have.
func inEachShell(t *testing.T, one func(t *testing.T, s closedShell)) {
	for name, shell := range boxShells(t, everyShell...) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			start := func(script string) *exec.Cmd {
				cmd := shell(t.Context(), "-c", strings.ReplaceAll(script, KubeBoxStateDir, dir))
				// What it leaves behind goes with it.
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
				t.Cleanup(func() {
					if cmd.Process != nil {
						_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					}
				})
				return cmd
			}
			one(t, closedShell{held: filepath.Join(dir, "held"),
				main: func(wait int) *exec.Cmd { return start(kubeClosedMain(wait)) },
				run:  func(argv ...string) *exec.Cmd { return start(kubeClosedScript(argv)) },
			})
		})
	}
}

// startClosed starts a command, whose end is waited for once.
func startClosed(t *testing.T, cmd *exec.Cmd) <-chan error {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	over := make(chan error, 1)
	go func() { over <- cmd.Wait() }()
	return over
}

// closedEnd waits for a command's end, a hang detector: what is waited for is certain.
func closedEnd(t *testing.T, over <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-over:
		return err
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal(what + " did not end")
		return nil
	}
}

// A CLOSED BOX'S OWN PROCESS ENDS WITH ITS COMMAND, whatever that left running, so its pod
// does; and not before, though the shell that holds it has no more to do. A command that is
// there first waits for it, and its exit is its own.
//
// Mutations, each red: let the shell become the command, hand the command the pipe, or drop
// its exit.
func TestAClosedPodEndsWithItsCommand(t *testing.T) {
	t.Parallel()
	inEachShell(t, func(t *testing.T, s closedShell) {
		cmd := s.run("/bin/sh", "-c", `sleep 3600 < /dev/null > /dev/null 2>&1 & echo up "$1"; read -r code; exit "$code"`, "sh", `it's "$HOME"`)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		command := startClosed(t, cmd)
		box := startClosed(t, s.main(3600))
		said := make([]byte, len("up it's \"$HOME\"\n"))
		if _, err := io.ReadFull(out, said); err != nil || string(said) != "up it's \"$HOME\"\n" {
			t.Fatalf("the command said %q, %v", said, err)
		}
		// Somebody still reads the pipe, or this is refused.
		if held, err := os.OpenFile(s.held, os.O_WRONLY|syscall.O_NONBLOCK, 0); err != nil {
			t.Errorf("the box's own process is gone before its command: %v", err)
		} else {
			_ = held.Close()
		}
		if _, err := io.WriteString(in, "7\n"); err != nil {
			t.Fatal(err)
		}
		var exit *exec.ExitError
		if err := closedEnd(t, command, "the command"); !errors.As(err, &exit) || exit.ExitCode() != 7 {
			t.Errorf("a command that exits 7 ended %v", err)
		}
		if err := closedEnd(t, box, "the box's own process"); err != nil {
			t.Errorf("the box's own process ended %v", err)
		}
	})
}

// A CLOSED BOX THAT NOBODY COMES TO ENDS BY ITSELF. Mutation: wait for a command for ever.
func TestAClosedPodWithoutACommandEnds(t *testing.T) {
	t.Parallel()
	inEachShell(t, func(t *testing.T, s closedShell) {
		if err := closedEnd(t, startClosed(t, s.main(0)), "a box without a command"); err != nil {
			t.Errorf("it ended %v", err)
		}
	})
}
