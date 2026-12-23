//go:build unix

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// realContainer is the container cell on this machine's own runtime, running image. Its
// boxes end with the test, on a failure too.
func realContainer(t *testing.T, image string) *Local {
	t.Helper()
	local, err := NewLocal(LocalOptions{Placement: Container, StateDir: t.TempDir(), Image: image,
		Runtime: imagetest.Require(t)})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	t.Cleanup(func() {
		boxes, err := os.ReadDir(filepath.Join(local.root, "boxes"))
		if err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		for _, box := range boxes {
			if err := local.Kill(context.WithoutCancel(t.Context()), box.Name()); err != nil {
				t.Errorf("ending %s: %v", box.Name(), err)
			}
		}
	})
	return local
}

// inBox is what script prints in box, run in its home.
func inBox(t *testing.T, local *Local, box, script string) string {
	t.Helper()
	b, err := local.Connect(t.Context(), box)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	res, err := b.Exec(t.Context(), `cd "$HOME" && { `+script+"; }", ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%s: %v, %+v", script, err, res)
	}
	return res.Stdout
}

// AN ABSOLUTE LINK MADE IN A REAL CONTAINER NAMES THE HOME AS THE CONTAINER DOES, a path
// this host has no such file at: the login is put where it leads, read there by the box,
// and what the box writes there reaches the shared login as the box ends.
//
// Mutation: resolve the link by the host's name for the home, and the job is not signed
// in by its entry.
func TestARealContainersLinkedLoginIsRefreshedWhereItLeads(t *testing.T) {
	t.Parallel()
	imagetest.Require(t)
	imagetest.Pull(t, imagetest.SandboxImage())
	for name, step := range map[string]string{
		"the directory": `mv .claude dot && ln -s ` + DefaultHome + `/dot .claude`,
		"the file":      `mkdir dot && mv ` + loginRel + ` dot && ln -s ` + DefaultHome + `/dot/.credentials.json ` + loginRel,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Container, linkedLogin{at: "dot/.credentials.json", step: step})
			rig, local := newCoordRig(t), realContainer(t, imagetest.SandboxImage())
			l.over(t, rig, local)
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1"))); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			l.holds(t, rig, local, "t1")
			box := rig.get("t1").SandboxID
			if got := inBox(t, local, box, "cat "+loginRel); got != firstLogin {
				t.Errorf("the box reads %q at the login's path, want the entry's login", got)
			}
			inBox(t, local, box, "printf %s "+shellword.Quote(rotatedLogin)+" > "+loginRel)
			if err := local.Kill(t.Context(), box); err != nil {
				t.Fatalf("Kill: %v", err)
			}
			if got := readOr(t, l.shared); got != rotatedLogin {
				t.Errorf("the shared login = %q, want what the box wrote", got)
			}
		})
	}
}
