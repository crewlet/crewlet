//go:build unix

package sandbox_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// THE HOME-FILE CONTRACT, ON EVERY BACKEND ([sandboxtest.HomeFiles]), the twin
// first, as the file contract is.
func TestTheFakeKeepsTheHomeFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.HomeFiles(t, func(*testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		box := sandbox.NewFakeSandbox("box-1")
		return box.CapReads(sandboxtest.ReadCap), sandboxtest.InPlace{
			Append:   func(_ *testing.T, path string, more []byte) { box.AppendInPlace(path, more) },
			Truncate: func(_ *testing.T, path string, n int64) { box.TruncateInPlace(path, int(n)) },
			Link:     func(_ *testing.T, path, target string) { box.LinkInPlace(path, target) },
			Pipe:     func(_ *testing.T, path string) { box.PipeInPlace(path) },
			Peek:     func(_ *testing.T, path string) ([]byte, bool) { return box.PeekInPlace(path) },
		}
	})
}

func TestADirectBoxKeepsTheHomeFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.HomeFiles(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		box := directBox(t)
		return sandbox.CapReads(box, sandboxtest.ReadCap), hostLinks(box.Home(), box.Home())
	})
}

// A container box's files are certified on the host side of its mount, as
// its file contract is; its execs, `docker exec` for real, run on this host
// with the home spelled as the mount's host side ([hostExecs]).
func TestAContainerBoxKeepsTheHomeFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.HomeFiles(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		box, home := sandbox.NewContainerBoxAt(t.TempDir())
		return hostExecs{Sandbox: sandbox.CapReads(box, sandboxtest.ReadCap), home: home},
			hostLinks(box.Home(), home)
	})
}

// A kubernetes box's execs run on this host with its home moved
// ([kubetest.Cluster]), the resolution among them.
func TestAKubernetesBoxKeepsTheHomeFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.HomeFiles(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		f := newKube(t)
		box := f.kubeBox(t, sandbox.Spec{})
		return sandbox.CapReads(box, sandboxtest.ReadCap), hostLinks(box.Home(), f.cluster.Home(box.ID()))
	})
}

// hostLinks is [hostEdits] with named pipes put on the engine host too.
func hostLinks(boxHome, hostHome string) sandboxtest.InPlace {
	edit := hostEdits(boxHome, hostHome)
	edit.Pipe = func(t *testing.T, path string) {
		if err := unix.Mkfifo(replaced(t, hostHome+strings.TrimPrefix(path, boxHome)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return edit
}

// hostExecs is a box whose execs run in /bin/sh on this host, its home's
// spelling in the command and its environment moved to home, as kubetest's
// pods run theirs.
type hostExecs struct {
	sandbox.Sandbox
	home string
}

func (b hostExecs) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	move := strings.NewReplacer(b.Home(), b.home)
	run := exec.CommandContext(ctx, "/bin/sh", "-c", move.Replace(cmd))
	run.Dir = b.home
	run.Env = os.Environ()
	for name, value := range opts.Env {
		run.Env = append(run.Env, name+"="+move.Replace(value))
	}
	var stdout, stderr strings.Builder
	run.Stdout, run.Stderr = &stdout, &stderr
	err := run.Run()
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return sandbox.ExecResult{ExitCode: exited.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}, nil
	}
	return sandbox.ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}, err
}

func (b hostExecs) WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	return b.Sandbox.(sandboxtest.StagedWrites).WriteFileStaged(ctx, path, content, stage)
}

func (b hostExecs) WriteStreamStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	return b.Sandbox.(sandboxtest.StagedWrites).WriteStreamStaged(ctx, path, content, stage)
}

// unstaged is a box that wraps another and forwards no staged write.
type unstaged struct{ sandbox.Sandbox }

// HOME FILES TAKE ONLY A PLAIN OWNER AND A BOX THAT STAGES ITS WRITES: the
// owner names a directory of records, so one that is not a single plain path
// element is refused, by the constructor and by a clear; a box that would
// stage under names of its own (a wrapper forwarding no staged write, whose
// writes would skip its own WriteFile) is refused naming its type, never
// written through unrecorded.
//
// Mutation: accept a '/' or a leading '.', or fall back to the plain write.
func TestHomeFilesTakeOnlyAPlainOwnerAndABoxThatStagesItsWrites(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	work := box.Home() + "/.crewlet"
	h, err := sandbox.NewHomeFiles(box, work, "0b9e8a52-5d1c-4f7e-9a51-7c1b5e0d2f3a")
	if err != nil {
		t.Fatalf("NewHomeFiles of a run's id: %v", err)
	}
	for _, owner := range []string{"", ".", "..", ".hidden", "a/b", "../x", "a b", "run\n", "run\x00"} {
		if _, err := sandbox.NewHomeFiles(box, work, owner); err == nil {
			t.Errorf("NewHomeFiles took the owner %q", owner)
		}
		if err := h.ClearStaged(t.Context(), owner); err == nil {
			t.Errorf("ClearStaged took the owner %q", owner)
		}
	}
	_, err = sandbox.NewHomeFiles(unstaged{box}, work, "run-1")
	if err == nil || !strings.Contains(err.Error(), "sandbox_test.unstaged") {
		t.Errorf("NewHomeFiles of a box forwarding no staged write = %v, want it refused naming its type", err)
	}
}
