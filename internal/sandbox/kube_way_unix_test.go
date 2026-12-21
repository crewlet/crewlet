//go:build unix

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// A KUBERNETES BOX WALKS A FILE'S WAY AS A LOCAL BOX'S ROOT DOES, in every
// shell a box's image may run: each path's directory is reached, or refused
// as leading out or as a loop, exactly where [os.Root] reaches or refuses it.
// A physical-path check alone would follow an absolute link into the home's
// own ~/.crewlet, which a local box refuses.
//
// Mutation: follow an absolute link that stays in the home, let a relative
// one climb above the home and back, or follow a ninth link (~/k2 leads
// through nine, ~/k3 through eight), and the script and the root part.
func TestAKubernetesBoxWalksAFilesWayAsARootDoesInEveryShell(t *testing.T) {
	t.Parallel()
	if len(boxLinkPast) != boxLinkHops+1 || strings.Trim(boxLinkPast, "?") != "" {
		t.Errorf("boxLinkPast is %q, want %d question marks", boxLinkPast, boxLinkHops+1)
	}
	prereqtest.OnPath(t, "readlink", "a kubernetes box's walk of a file's way runs it", "install GNU coreutils")
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	for _, d := range []string{"home/.crewlet", "home/sub/deep", "out"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	links := [][2]string{
		{"home/.a", ".crewlet"},
		{"home/.b", home + "/.crewlet"},
		{"home/.c", "../out"},
		{"home/.d", dir + "/out"},
		{"home/.e", "../home/.crewlet"},
		{"home/sub/.f", "../.crewlet"},
		{"home/.g", "sub/.f"},
		{"home/.h", "sub/"},
		{"home/.k", "."},
		{"home/.l", ".."},
		{"home/sub/.m", "deep/../../.crewlet"},
		{"home/.loop", ".loop"},
	}
	for i := 1; i <= 9; i++ {
		links = append(links, [2]string{"home/k" + strconv.Itoa(i), "k" + strconv.Itoa(i+1)})
	}
	links = append(links, [2]string{"home/k10", ".crewlet"})
	for _, l := range links {
		if err := os.Symlink(l[1], filepath.Join(dir, l[0])); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	asked := []string{".a/f", ".b/f", ".c/f", ".d/f", ".e/f", "sub/.f/f", ".g/f", ".h/deep/f", ".k/f", ".l/f",
		"sub/.m/f", ".loop/f", "k3/f", "k2/f", "sub/deep/f", ".a", ".b"}
	pinned := map[string]string{".a/f": home + "/.crewlet/f", ".b/f": kubeOutside, ".c/f": kubeOutside,
		".d/f": kubeOutside, "k3/f": home + "/.crewlet/f", "k2/f": kubeLoops}
	for _, rel := range asked {
		want := rootWalk(root, home, rel)
		if pin, ok := pinned[rel]; ok && want != pin {
			t.Errorf("the root made %q of ~/%s, not %q: the case no longer holds what it was written for", want, rel, pin)
		}
		for shell, argv := range sweepShells(t) {
			t.Run(shell+"/"+rel, func(t *testing.T) {
				t.Parallel()
				script := kubeOnHost("p="+path.Join(DefaultHome, rel)+"\n"+kubeWay+`printf '%s\n' "$p"`, home)
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...) //nolint:gosec // the case's own script
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the walk failed: %v", err)
				}
				if got := strings.TrimSuffix(string(out), "\n"); got != want {
					t.Errorf("the walk of ~/%s said %q; the root %q", rel, got, want)
				}
			})
		}
	}
}

// rootWalk is what [os.Root] makes of rel's way beneath home, as the walk
// says it: the refusal's word, or the directory reached with rel's last
// element beside it.
func rootWalk(root *os.Root, home, rel string) string {
	d, err := root.OpenRoot(path.Dir(rel))
	switch {
	case errors.Is(err, syscall.ELOOP):
		return kubeLoops
	case err != nil && leftRoot(err):
		return kubeOutside
	case err != nil:
		return "unreachable: " + err.Error()
	}
	defer func() { _ = d.Close() }()
	reached, err := d.Stat(".")
	if err != nil {
		return "unreachable: " + err.Error()
	}
	return walkedAt(home, reached) + "/" + path.Base(rel)
}

// walkedAt is the directory under home that is reached, by its name.
func walkedAt(home string, reached os.FileInfo) string {
	found := ""
	_ = filepath.WalkDir(home, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() {
			return nil
		}
		if info, err := os.Stat(p); err == nil && os.SameFile(info, reached) && found == "" {
			found = p
		}
		return nil
	})
	return found
}

// A KUBERNETES BOX ENTERS ONLY THE DIRECTORY ITS WALK REACHED, in every shell
// a box's image may run: a link swapped in on the way after the walk is
// refused as leading out, never walked again, and a write makes the
// directories it walked before it enters them.
//
// Mutation: drop the check of the directory entered, and the swapped way is
// entered.
func TestAKubernetesBoxEntersOnlyTheDirectoryItWalkedInEveryShell(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a kubernetes box's walk of a file's way runs it", "install GNU coreutils")
	const swap = `mv -- "$h/sub" "$h/sub.old" && ln -s elsewhere "$h/sub" || exit 1` + "\n"
	for _, c := range []struct {
		name, rel, enter, between string
		want                      func(home string) string
	}{
		{"read", "sub/f", kubeEnterRead, "", func(home string) string { return "f " + home + "/sub" }},
		{"read swapped", "sub/f", kubeEnterRead, swap, func(string) string { return kubeOutside }},
		{"write", "new/deep/f", kubeEnterWrite, "", func(home string) string { return "f " + home + "/new/deep" }},
		{"write swapped", "sub/f", kubeEnterWrite, swap, func(string) string { return kubeOutside }},
	} {
		for shell, argv := range sweepShells(t) {
			t.Run(shell+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				home := filepath.Join(t.TempDir(), "home")
				for _, d := range []string{"sub", "elsewhere"} {
					if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				script := kubeOnHost("p="+path.Join(DefaultHome, c.rel)+" x=\n"+kubeWay+c.between+c.enter+
					`printf '%s %s\n' "$p" "$(pwd -P)"`, home)
				out, err := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...).Output() //nolint:gosec // the case's own script
				if err != nil {
					t.Fatalf("the walk failed: %v", err)
				}
				if got, want := strings.TrimSuffix(string(out), "\n"), c.want(home); got != want {
					t.Errorf("the walk of ~/%s said %q, want %q", c.rel, got, want)
				}
			})
		}
	}
}
