//go:build unix

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// realContainer is the container cell on this machine's own runtime, running image, each
// box with a new volume mounted at each of volumes, paths below its home, or a tmpfs at
// one after "tmpfs:". Its boxes end with the test and their volumes are removed, on a
// failure too.
func realContainer(t *testing.T, image string, volumes ...string) *Local {
	t.Helper()
	runtime := imagetest.Require(t)
	var args, made []string
	for _, at := range volumes {
		if in, is := strings.CutPrefix(at, "tmpfs:"); is {
			// OPEN TO THE BOX'S USER, as one a harness is to use: it is root's.
			args = append(args, "--tmpfs", DefaultHome+"/"+in+":mode=1777")
			continue
		}
		name := "crewlet-test-" + uuid.NewString()
		args, made = append(args, "-v", name+":"+DefaultHome+"/"+at), append(made, name)
	}
	local, err := NewLocal(LocalOptions{Placement: Container, StateDir: t.TempDir(), Image: image,
		Runtime: runtime, RunArgs: args})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	t.Cleanup(func() {
		for _, name := range made { // once no container has it, below
			if out, err := exec.Command(runtime, "volume", "rm", "-f", name).CombinedOutput(); err != nil {
				t.Errorf("removing volume %s: %v: %s", name, err, out)
			}
		}
	})
	t.Cleanup(func() {
		boxes, err := os.ReadDir(filepath.Join(local.root, "boxes"))
		if err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		for _, box := range boxes {
			// THE IMAGE'S OWN VOLUMES have no name of the test's, and outlive their container.
			out, err := exec.Command(runtime, "container", "inspect", "--format",
				`{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}} {{end}}{{end}}`, local.containerName(box.Name())).Output()
			if err == nil {
				made = append(made, slices.DeleteFunc(strings.Fields(string(out)), func(name string) bool {
					return slices.Contains(made, name)
				})...)
			}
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

// A LOGIN PATH A REAL CONTAINER HAS A VOLUME ON HOLDS NONE OF THE ENTRY'S, however the
// volume came there: run_args names one at the harness's directory, or elsewhere in the
// home where a setup step's link leads, or a tmpfs, or the image's own VOLUME line makes
// one no command line names. The runtime names each and the box itself agrees, the job is
// not signed in by its entry, and neither the volume nor the directory beneath it holds
// the login.
//
// Mutation: ask the runtime for no mounts.
func TestARealContainersVolumeHoldsNoLogin(t *testing.T) {
	t.Parallel()
	imagetest.Require(t)
	imagetest.Pull(t, imagetest.SandboxImage())
	for name, tc := range map[string]struct {
		image  func(testing.TB) string
		mounts []string // run_args'
		at     string   // the volume the runtime is to name
		step   string
	}{
		"at the directory": {mounts: []string{".claude"}, at: ".claude", step: "true"},
		"a tmpfs":          {mounts: []string{"tmpfs:.claude"}, at: ".claude", step: "true"},
		"where a link leads": {mounts: []string{"shared"}, at: "shared",
			step: `rm -r .claude && ln -s shared/claude .claude`},
		"the image's own": {image: volumeImage, at: ".claude", step: "true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			image := imagetest.SandboxImage()
			if tc.image != nil {
				image = tc.image(t)
			}
			l := newLinkedLaunch(t, Container, linkedLogin{volume: tc.at, step: tc.step})
			rig, local := newCoordRig(t), realContainer(t, image, tc.mounts...)
			l.over(t, rig, local)
			if _, err := rig.coordinator.Launch(t.Context(), rig.manager, l.spec(launchReq("t1"))); err != nil {
				t.Fatalf("Launch: %v", err)
			}
			l.holds(t, rig, local, "t1")
			box := rig.get("t1").SandboxID
			got, err := local.volumesBelowHome(t.Context(), local.containerName(box))
			if err != nil || !slices.Equal(got, []string{tc.at}) {
				t.Errorf("the runtime names the volumes %q (%v), want %q alone", got, err, tc.at)
			}
			// THE BOX'S OWN TABLE of where something is mounted, its fifth field. Not df, which
			// names any mount of the same device, and a volume shares the host's disk.
			mounted := strings.Split(inBox(t, local, box, "cut -d ' ' -f 5 /proc/self/mountinfo"), "\n")
			if !slices.Contains(mounted, DefaultHome+"/"+tc.at) {
				t.Errorf("the box has mounts at %q, want one at %s in its home", mounted, tc.at)
			}
			if held := inBox(t, local, box, "find "+tc.at+" -mindepth 1"); held != "" {
				t.Errorf("the volume holds %q, want nothing", held)
			}
		})
	}
}

// volumeImage is the sandbox image with a volume at Claude Code's directory.
func volumeImage(t testing.TB) string {
	base := imagetest.SandboxImage()
	return imagetest.Provide(t, imagetest.Image{Repo: "crewlet-sandbox-volume", Name: base,
		Text: "FROM " + base + "\nVOLUME " + DefaultHome + "/.claude\n"})
}
