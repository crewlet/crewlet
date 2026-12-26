//go:build unix

package sandbox_test

import (
	"io/fs"
	"path/filepath"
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
			Plant:    func(_ *testing.T, path string, content []byte) { box.PlantInPlace(path, content) },
			Chmod: func(_ *testing.T, path string, mode fs.FileMode) bool {
				box.ChmodInPlace(path, mode)
				return true
			},
			Mode: func(_ *testing.T, path string) fs.FileMode { return box.ModeInPlace(path) },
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
// its file contract is; its execs run on this host through a stand-in runtime
// with the home spelled as the mount's host side
// ([sandbox.NewContainerBoxOnHost]).
func TestAContainerBoxKeepsTheHomeFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.HomeFiles(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		box, home := sandbox.NewContainerBoxOnHost(t, t.TempDir())
		return sandbox.CapReads(box, sandboxtest.ReadCap), hostLinks(box.Home(), home)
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

// A KILLED HOME WRITE IS CLEARED BY THE NEXT LAUNCH OVER ITS KEPT HOME: the
// records live in the home, so a write killed before its rename in a box
// whose home is kept on a claim leaves its stage and record through the keep,
// and the next turn's new pod on that claim clears both through a new wrapper,
// the target whole.
//
// Mutation: key the records by box, and the new pod's clear leaves the stage.
func TestAKilledHomeWriteIsClearedByTheNextLaunchOverItsKeptHome(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	homes := f.homes(t, "f1eet/node-1")
	box, _, err := homes.CreateProvisioned(t.Context(), conversing("t1"), nil)
	if err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	target := box.Home() + "/.config/tool/settings.json"
	if err := box.WriteFile(t.Context(), target, []byte("old")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	stage := sandboxtest.KilledHomeWrite(t, box, target, "new")
	facts, err := homes.KeepBox(t.Context(), box.ID(), nil, nil)
	if err != nil {
		t.Fatalf("KeepBox: %v", err)
	}
	if err := homes.KeptRecords().Keep(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1",
		Placement: sandbox.Kubernetes, SetupKey: facts.SetupKey}); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: box.ID(), Turn: "t1"}, "t2", ""); err != nil || lost != "" {
		t.Fatalf("Take = %q, %v; want it won", lost, err)
	}
	records, err := homes.KeptRecords().List(t.Context())
	if err != nil || len(records) != 1 {
		t.Fatalf("List = %+v, %v; want the kept home's record", records, err)
	}
	taken, _, err := homes.TakeBox(t.Context(), records[0], conversing("t2"))
	if err != nil || taken.ID() == box.ID() {
		t.Fatalf("TakeBox = %v, %v; want a new pod on the kept claim", taken, err)
	}
	read := func(p string) string {
		t.Helper()
		got, err := taken.ReadFile(t.Context(), p)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", p, err)
		}
		return string(got)
	}
	if got := read(stage); got != "new" {
		t.Fatalf("the new pod finds the killed write's stage holding %q, want its content", got)
	}
	next, err := sandbox.NewHomeFiles(taken, taken.Home()+"/.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	if err := next.ClearStaged(t.Context()); err != nil {
		t.Fatalf("the next launch's ClearStaged: %v", err)
	}
	if got := read(stage); got != "" {
		t.Errorf("the next launch's clear left the stage holding %q", got)
	}
	if got := run(t, taken, `[ -e "`+taken.Home()+`/.crewlet/home-staged" ] && echo left || echo gone`); got != "gone\n" {
		t.Errorf("the next launch's clear left the records: %q", got)
	}
	if got := read(target); got != "old" {
		t.Errorf("the target holds %q, want %q", got, "old")
	}
}

// hostLinks is [hostEdits] with named pipes put on the engine host too.
func hostLinks(boxHome, hostHome string) sandboxtest.InPlace {
	edit := hostEdits(boxHome, hostHome)
	edit.Pipe = func(t *testing.T, path string) {
		if err := unix.Mkfifo(replaced(t, filepath.Clean(hostHome+strings.TrimPrefix(path, boxHome))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return edit
}

// unstaged is a box that wraps another and forwards no staged write.
type unstaged struct{ sandbox.Sandbox }

// stagedOnly is a box that wraps another and forwards its staged writes but
// no reach beyond the home.
type stagedOnly struct {
	sandbox.Sandbox
	sandboxtest.StagedWrites
}

// HOME FILES TAKE ONLY A BOX THAT STAGES ITS WRITES AND REACHES BEYOND ITS
// HOME: one that would stage under names of its own (a wrapper forwarding no
// staged write, whose writes would skip its own WriteFile), or could follow
// no link out of the home, is refused naming its type, never written through
// unrecorded or left refusing such a link.
//
// Mutation: fall back to the plain write, or to the contract's refusal out of
// the home, and the wrapper is taken.
func TestHomeFilesTakeOnlyABoxThatStagesItsWritesAndReachesBeyondItsHome(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("box-1")
	if _, err := sandbox.NewHomeFiles(box, box.Home()+"/.crewlet"); err != nil {
		t.Fatalf("NewHomeFiles of the twin: %v", err)
	}
	_, err := sandbox.NewHomeFiles(unstaged{box}, box.Home()+"/.crewlet")
	if err == nil || !strings.Contains(err.Error(), "sandbox_test.unstaged") {
		t.Errorf("NewHomeFiles of a box forwarding no staged write = %v, want it refused naming its type", err)
	}
	_, err = sandbox.NewHomeFiles(stagedOnly{box, box}, box.Home()+"/.crewlet")
	if err == nil || !strings.Contains(err.Error(), "sandbox_test.stagedOnly") {
		t.Errorf("NewHomeFiles of a box reaching nothing beyond its home = %v, want it refused naming its type", err)
	}
}
