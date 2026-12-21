//go:build unix

package sandbox

import (
	"errors"
	"io/fs"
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

// A KUBERNETES STREAMED WRITE'S STAGED FILE IS REMOVED WHEREVER ITS LANDING
// ENDS, a walk the landing refuses included, in every shell: the staging
// names the file it staged by the directory its walk reached, and the landing
// holds that path before it walks. Where the way still leads there, the file
// lands and nothing staged is left.
//
// Mutation: find the staged file by the landing's own walk, and a refused
// walk leaves it beside the file.
func TestAKubernetesStagedWriteIsRemovedWhereItsLandingIsRefused(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a kubernetes box's walk of a file's way runs it", "install GNU coreutils")
	abs, stage := DefaultHome+"/.a/f", DefaultHome+"/.a/.crewlet-write-0"
	for shell, argv := range sweepShells(t) {
		for name, repoint := range map[string]bool{"landed": false, "refused": true} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				home := filepath.Join(t.TempDir(), "home")
				if err := os.MkdirAll(filepath.Join(home, "real"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("real", filepath.Join(home, ".a")); err != nil {
					t.Fatal(err)
				}
				run := func(script, stdin string) string {
					cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", kubeOnHost(script, home))...) //nolint:gosec // the case's own script
					cmd.Stdin = strings.NewReader(stdin)
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("the script failed: %v", err)
					}
					return strings.ReplaceAll(lastLine(string(out)), home, DefaultHome)
				}
				at, made := kubeStagedAt(run(staging(abs, stage)+"trap - EXIT\necho \""+kubeStaged+" $s $w/$t\"\n", "abc"), stage)
				if !made || at != DefaultHome+"/real/.crewlet-write-0" {
					t.Fatalf("the staging named %q, want the staged file where its walk reached", at)
				}
				if repoint {
					if err := os.Remove(filepath.Join(home, ".a")); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink("/", filepath.Join(home, ".a")); err != nil {
						t.Fatal(err)
					}
				}
				said := run(kubeLanding(abs, at, 3), "")
				got, err := os.ReadFile(filepath.Join(home, "real/f"))
				switch {
				case repoint && (said != kubeOutside || err == nil):
					t.Errorf("the landing through a re-pointed way said %q and left f %q (%v), want it refused "+
						"and nothing landed", said, got, err)
				case !repoint && (said != kubeWritten || string(got) != "abc"):
					t.Errorf("the landing said %q and left f %q (%v), want it written", said, got, err)
				}
				if _, err := os.Lstat(filepath.Join(home, "real/.crewlet-write-0")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the staged file is still there (%v), want it removed however the landing ended", err)
				}
			})
		}
	}
}

// A HOME FILE'S WRITE JUDGES ITS TARGET BY ITS MODE, IN EVERY SHELL A BOX
// RUNS: a file whose mode grants no write is refused by name and untouched,
// one whose owner may not write it but its group may is replaced, its mode
// kept, also where the owner may not read it, under GNU's sync (which opens
// its file to read, else to write) and BusyBox's (to read), a directory the
// write makes is 0700 whatever the umask, a link at the path is refused as a
// link, its target never judged, and a stage no file can be made at is said
// with the shell's words, never as taken.
//
// Mutation: judge by `[ -w ]`, drop the mode's copy or the directories'
// umask, keep the mode before the sync, judge a link's target, or say an
// uncreated stage as taken, and a row goes red.
func TestAHomeFilesWriteJudgesItsTargetByModeInEveryShell(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a kubernetes box's walk of a file's way runs it", "install GNU coreutils")
	for shell, argv := range sweepShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(filepath.Join(home, "shut"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"ro", "grp", "m060", "m220"} {
				if err := os.WriteFile(filepath.Join(home, name), []byte("seed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(os.Chmod(filepath.Join(home, "ro"), 0o444),
				os.Chmod(filepath.Join(home, "grp"), 0o464), os.Chmod(filepath.Join(home, "m060"), 0o060),
				os.Chmod(filepath.Join(home, "m220"), 0o220)); err != nil {
				t.Fatal(err)
			}
			// Through a handle taken first: a directory's mode keeps its search
			// bit, which no fork executes.
			shut, err := os.Open(filepath.Join(home, "shut"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = shut.Chmod(0o700); _ = shut.Close() }) //nolint:gosec // the case's own directory
			if err := shut.Chmod(0o500); err != nil {
				t.Fatal(err)
			}
			// writeBy runs a write's script, or with land a streamed write's
			// landing of a stage the test leaves, sync prepended.
			writeBy := func(sync, rel string, land bool) string {
				abs := DefaultHome + "/" + rel
				stage := path.Dir(abs) + "/.crewlet-write-0"
				script := sync + writingBy(kubeWalk, abs, stage, 3, true)
				if land {
					script = sync + landingBy(kubeWalk, abs, stage, 3, true)
					if err := os.WriteFile(kubeOnHost(stage, home), []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", kubeOnHost(script, home))...) //nolint:gosec // the case's own script
				cmd.Stdin = strings.NewReader("new")
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the write of ~/%s failed: %v", rel, err)
				}
				return strings.ReplaceAll(lastLine(string(out)), home, DefaultHome)
			}
			write := func(rel string) string { return writeBy("", rel, false) }
			modeOf := func(rel string) fs.FileMode {
				info, err := os.Stat(filepath.Join(home, rel))
				if err != nil {
					t.Fatal(err)
				}
				return info.Mode().Perm()
			}
			if said := write("ro"); said != kubeReadOnly+" "+DefaultHome+"/ro" {
				t.Errorf("the write of a read-only file said %q, want it refused by name", said)
			}
			// A link at the path is the engine's to resolve, as on every other
			// backend: the script refuses the link, never judging its target.
			if err := os.Symlink("ro", filepath.Join(home, "rolink")); err != nil {
				t.Fatal(err)
			}
			if said := write("rolink"); said != kubeNotRegular+" link" {
				t.Errorf("the write of a link to a read-only file said %q, want the link refused", said)
			}
			if got, err := os.ReadFile(filepath.Join(home, "ro")); err != nil || string(got) != "seed" {
				t.Errorf("the read-only file holds %q (%v), want it untouched", got, err)
			}
			if said := write("grp"); said != kubeWritten || modeOf("grp") != 0o464 {
				t.Errorf("the write of a group-writable file said %q, its mode %v; want it written, 0464 kept",
					said, modeOf("grp"))
			}
			// sync as GNU's opens its file (to read, else to write) and as
			// BusyBox's does (to read), each failing where the open does; cat,
			// whose failed redirection, unlike a special builtin's, ends no shell.
			for sync, how := range map[string]string{
				"": "the userland's sync",
				`sync() { shift; cat < "$1" > /dev/null 2>&1 || cat < /dev/null >> "$1"; }` + "\n": "a sync opening as GNU's",
				`sync() { shift; cat < "$1" > /dev/null; }` + "\n":                                 "a sync opening as BusyBox's",
			} {
				for rel, mode := range map[string]fs.FileMode{"m060": 0o060, "m220": 0o220} {
					for _, land := range []bool{false, true} {
						if said := writeBy(sync, rel, land); said != kubeWritten || modeOf(rel) != mode {
							t.Errorf("under %s, the write (landing: %v) of a file of mode %v said %q, its "+
								"mode %v; want it written, its mode kept", how, land, mode, said, modeOf(rel))
						}
					}
				}
			}
			if said := write("made/deep/f"); said != kubeWritten || modeOf("made") != 0o700 ||
				modeOf("made/deep") != 0o700 || modeOf("made/deep/f") != 0o600 {
				t.Errorf("the write of a new file said %q, made %v and %v, the file %v; want 0700 and 0600",
					said, modeOf("made"), modeOf("made/deep"), modeOf("made/deep/f"))
			}
			if os.Geteuid() == 0 {
				return // root stages in any directory
			}
			if said := write("shut/f"); !strings.HasPrefix(said, kubeUncreated+" ") || strings.Contains(said, "taken") {
				t.Errorf("the write in a directory no stage can be made in said %q, want the shell's own words", said)
			}
		})
	}
}

// A BOX SCRIPT'S WRITE SYNCS ITS STAGE BEFORE ITS RENAME, IN EVERY SHELL A BOX
// RUNS, a write and a streamed write's landing alike: a crash between the two
// would otherwise leave the name holding a file whose bytes never reached the
// disk, where a local box's write ([hostbox.ReplaceFileStaged]) syncs first.
// A sync of the stage that fails (an I/O error) fails the write, its stage
// removed and the file untouched, though a sync of everything would pass.
//
// Mutation: drop the sync, sync after the rename, or fall back to a sync of
// everything, and a row goes red.
func TestABoxScriptsWriteSyncsItsStageBeforeItsRenameInEveryShell(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a kubernetes box's walk of a file's way runs it", "install GNU coreutils")
	abs, stage := DefaultHome+"/f", DefaultHome+"/.crewlet-write-0"
	for shell, argv := range sweepShells(t) {
		for name, script := range map[string]string{"write": kubeWriting(abs, stage, 3),
			"landing": kubeLanding(abs, stage, 3)} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				home := filepath.Join(t.TempDir(), "home")
				if err := os.MkdirAll(home, 0o700); err != nil {
					t.Fatal(err)
				}
				if name == "landing" {
					if err := os.WriteFile(filepath.Join(home, ".crewlet-write-0"), []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				synced := filepath.Join(t.TempDir(), "synced")
				// sync a function, which no shell's own applet outranks: what it
				// was asked to flush is the stage, still there, holding the write.
				fake := `sync() { cat -- "./$t" >> "$SYNCED"; }` + "\n"
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", kubeOnHost(fake+script, home))...) //nolint:gosec // the case's own script
				cmd.Env = append(os.Environ(), "SYNCED="+synced)
				cmd.Stdin = strings.NewReader("new")
				out, err := cmd.Output()
				if err != nil || lastLine(string(out)) != kubeWritten {
					t.Fatalf("the %s said %q (%v), want it written", name, out, err)
				}
				if got, err := os.ReadFile(synced); err != nil || string(got) != "new" {
					t.Errorf("the %s synced %q (%v), want its stage, holding the write, before the rename",
						name, got, err)
				}
				// A sync of the file failing as a disk's I/O error does; one of
				// everything, which no fsync's error reaches, passing.
				failing := `sync() { [ $# -eq 0 ] || { echo "sync: $2: Input/output error" >&2; return 1; }; }` + "\n"
				if err := os.WriteFile(filepath.Join(home, "f"), []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				if name == "landing" {
					if err := os.WriteFile(filepath.Join(home, ".crewlet-write-0"), []byte("new"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				cmd = exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", kubeOnHost(failing+script, home))...) //nolint:gosec // the case's own script
				cmd.Stdin = strings.NewReader("new")
				var stderr strings.Builder
				cmd.Stderr = &stderr
				if out, err := cmd.Output(); err == nil || lastLine(string(out)) == kubeWritten {
					t.Errorf("the %s whose sync failed said %q (%v), want it failed", name, out, err)
				}
				if !strings.Contains(stderr.String(), "Input/output error") {
					t.Errorf("the %s whose sync failed said %q on stderr, want the sync's error", name, stderr.String())
				}
				if _, err := os.Lstat(filepath.Join(home, ".crewlet-write-0")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the %s whose sync failed left its stage (%v), want it removed", name, err)
				}
				if got, err := os.ReadFile(filepath.Join(home, "f")); err != nil || string(got) != "old" {
					t.Errorf("the %s whose sync failed left the file holding %q (%v), want it untouched", name, got, err)
				}
			})
		}
	}
}

// A WRITE BEYOND THE HOME ON A READ-ONLY FILESYSTEM IS SAID APART, IN EVERY
// SHELL A BOX RUNS: a directory the box's user owns, whose mode lets it write
// and yet `[ -w ]` refuses, is a read-only filesystem, said by name; one whose
// mode grants its owner no write is an unwritable directory. stat stands in as
// a function for the mode a read-only mount keeps (no test mounts one).
//
// Mutation: drop the mode's owner-write match, and the read-only filesystem
// is said as an unwritable directory.
func TestABeyondWriteOnAReadOnlyFilesystemIsSaidApartInEveryShell(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root writes in any directory, `[ -w ]` passing
	}
	for shell, argv := range sweepShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			// Through a handle taken first: a directory's mode keeps its search
			// bit, which no fork executes.
			d, err := os.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Chmod(0o700); _ = d.Close() }) //nolint:gosec // the case's own directory
			if err := d.Chmod(0o500); err != nil {
				t.Fatal(err)
			}
			script := writingBy(beyondWalk, dir+"/f", dir+"/.crewlet-write-0", 3, true)
			for fake, want := range map[string]string{
				`stat() { echo drwx------; }` + "\n": kubeReadOnlyFS + " " + dir,
				"":                                   kubeUnwritable + " " + dir,
			} {
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", fake+script)...) //nolint:gosec // the case's own script
				cmd.Stdin = strings.NewReader("new")
				out, err := cmd.Output()
				if said := lastLine(string(out)); err != nil || said != want {
					t.Errorf("the write in a directory of mode %q said %q (%v), want %q", fake, said, err, want)
				}
			}
			if _, err := os.Lstat(dir + "/f"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused writes left %s/f (%v), want nothing written", dir, err)
			}
		})
	}
}
