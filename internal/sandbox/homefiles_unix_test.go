//go:build unix

package sandbox_test

import (
	"context"
	"errors"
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
