//go:build unix

package sandbox

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// A WALK BEYOND THE HOME REACHES A FILE AS THE KERNEL DOES, IN EVERY SHELL A
// BOX RUNS: every link on the way followed, absolute from the root and
// relative from where it stands, a ".." after a link from where the link led,
// 40 links and no more; a file on the way, a directory closed to the box's
// user and a loop refused as what each is, and a directory not there read as
// no file, each named as it is spelt, a backslash kept. A write makes what is
// missing, and refuses by name a directory the box's user cannot write; the
// file it replaces is judged by the write ([homeReadOnly]).
//
// Mutation: refuse an absolute link, take a ".." by the spelling, bound the
// links lower or not at all, drop a write's check of its directory, or say a
// path through echo, and a row goes red.
func TestAWalkBeyondTheHomeReachesAFileAsTheKernelDoesInEveryShell(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a box's walk beyond its home runs it", "install GNU coreutils")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"out/sub", "elsewhere/deep", "closed", "ro"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"out/f", "out/rofile", "file", `back\tslash`} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "out/rofile"), 0o400); err != nil {
		t.Fatal(err)
	}
	// A write makes what "dangles" names, so the read's "dangling" is another.
	links := map[string]string{"a": dir + "/out", "b": "out", "c": "b/../out", "e": dir + "/elsewhere/deep",
		"loop": "loop", "dangling": "nowhere/deep", "dangles": "nothere/deep", "l40": "m2", "l41": "m1"}
	for i := 1; i < 40; i++ {
		links["m"+strconv.Itoa(i)] = "m" + strconv.Itoa(i+1)
	}
	links["m40"] = "out" // l40 leads through 40 links, l41 through 41
	for at, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, at)); err != nil {
			t.Fatal(err)
		}
	}
	// Through handles taken first: a directory's mode keeps its search bit,
	// which no fork executes.
	closed, err := os.Open(filepath.Join(dir, "closed"))
	if err != nil {
		t.Fatal(err)
	}
	ro, err := os.Open(filepath.Join(dir, "ro"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = closed.Chmod(0o700), ro.Chmod(0o700) //nolint:gosec // the case's own directories
		_, _ = closed.Close(), ro.Close()
	})
	if err := errors.Join(closed.Chmod(0), ro.Chmod(0o500)); err != nil {
		t.Fatal(err)
	}
	root := os.Geteuid() == 0
	reads := map[string]string{
		"a/f": dir + "/out/f", "b/sub/f": dir + "/out/sub/f", "c/f": dir + "/out/f", "e/../f": dir + "/elsewhere/f",
		"out/f": dir + "/out/f", "l40/f": dir + "/out/f", "l41/f": kubeLoops, "loop/f": kubeLoops,
		"file/x": kubeNotDirOnWay + " file " + dir + "/file", "missing/f": kubeAbsent, "dangling/f": kubeAbsent,
		"closed/f": kubeClosedOnWay + " " + dir + "/closed", `back\tslash/x`: kubeNotDirOnWay + " file " + dir + `/back\tslash`,
	}
	writes := map[string]string{
		"out/new/deep/f": dir + "/out/new/deep/f", "dangles/f": dir + "/nothere/deep/f",
		"ro/f": kubeUnwritable + " " + dir + "/ro", "out/rofile": dir + "/out/rofile",
		"a/f": dir + "/out/f",
	}
	if root {
		delete(reads, "closed/f") // permissions close nothing to root
		delete(writes, "ro/f")
	}
	for shell, argv := range sweepShells(t) {
		for _, write := range []bool{false, true} {
			cases := reads
			if write {
				cases = writes
			}
			for rel, want := range cases {
				script := beyondWalk(dir+"/"+rel, write) + `printf '%s\n' "$(pwd -P)/$p"`
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...) //nolint:gosec // the case's own script
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%s: the walk of %s failed: %v", shell, rel, err)
				}
				if got := strings.TrimSuffix(string(out), "\n"); got != want {
					t.Errorf("%s: the walk of %s (write %t) said %q, want %q", shell, rel, write, got, want)
				}
			}
		}
	}
}

// A WRITE ON A READ-ONLY FILESYSTEM IS REFUSED NAMING IT, never as a stage
// taken: a directory its owner may write by its mode yet may not write is
// said apart ([beyondEnterWrite]), and a stage no file could be made at is
// refused with the shell's own words ([stagingBy]).
//
// Mutation: say either as the directory unwritable or the stage taken, and
// a row goes red.
func TestAWriteOnAReadOnlyFilesystemIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	var refused *PathRefusedError
	err := beyondSaid("box-1")("/srv/f", kubeReadOnlyFS+" /srv", true)
	if !errors.As(err, &refused) || refused.Refusal != PathDenied || !strings.Contains(err.Error(), "read-only filesystem") {
		t.Errorf("a directory on a read-only filesystem = %v; want it refused naming the filesystem", err)
	}
	box := scripted{id: "box-1", name: "box box-1", said: func(string, string, bool) error { return nil },
		run: func(_ context.Context, _ string, _ io.Reader, stdout, _ io.Writer) (int, error) {
			_, err := io.WriteString(stdout, kubeUncreated+" sh: can't create .crewlet-write-0: Read-only file system\n")
			return 0, err
		}}
	_, err = box.write(t.Context(), "/srv/f", "", nil)
	if !errors.As(err, &refused) || refused.Refusal != PathDenied || !strings.Contains(err.Error(), "Read-only file system") ||
		strings.Contains(err.Error(), "taken") {
		t.Errorf("a stage no file could be made at = %v; want it refused in the shell's words", err)
	}
}
