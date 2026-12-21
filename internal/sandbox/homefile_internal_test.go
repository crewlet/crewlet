//go:build unix

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// homeTree is a home under dir reached through a link, home, and what it
// holds: a file of the person's in dotfiles, links to it, the work directory
// and a directory out of the home.
func homeTree(t *testing.T, dir string) {
	t.Helper()
	for _, d := range []string{"home/.crewlet", "home/dotfiles/kimi", "home/dotfiles/codex", "home/plain",
		"home/.kimi/deep", "home/.qwen", "home/.loop", "home/.chain", "outside"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"home/plain/f", "home/dotfiles/kimi/mcp.json", "home/dotfiles/kimi/notes",
		"home/.crewlet/tok", "outside/f"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{
		"home.link":              "home",
		"home/.kimi/mcp.json":    filepath.Join(dir, "home.link/dotfiles/kimi/mcp.json"),
		"home/.qwen/a.json":      "../.kimi/mcp.json",
		"home/.qwen/b.json":      "../.kimi/deep/b.json",
		"home/.kimi/deep/b.json": "../../dotfiles/kimi/mcp.json",
		"home/.codex":            "dotfiles/codex",
		"home/.new":              "dotfiles/new/",
		"home/.dir":              "dotfiles/codex/",
		"home/.tok":              ".crewlet/tok",
		"home/.out":              "../outside/f",
		"home/.loop/a":           "b",
		"home/.loop/b":           "a",
		"home/.gone":             "dotfiles/gone",
		"home/.away":             "../away/",
		"home/.dloop":            ".dloop",
	}
	for i := range homeLinkHops + 1 {
		links["home/.chain/"+strings.Repeat("l", i+1)] = strings.Repeat("l", i+2)
	}
	if err := os.WriteFile(filepath.Join(dir, "home/.chain", strings.Repeat("l", homeLinkHops+2)), []byte("x"),
		0o600); err != nil {
		t.Fatal(err)
	}
	for at, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, at)); err != nil {
			t.Fatal(err)
		}
	}
}

// A HOME FILE'S RESOLUTION FOLLOWS ITS LINKS IN EVERY SHELL A BOX RUNS, with
// GNU coreutils' readlink and with BusyBox's: a link at the file, absolute or
// relative and chained, one on the way, dangling too, one to a directory, a
// path that does not exist yet beneath them, 40 links and no more, a loop, and
// a home reached through a link of its own.
//
// Mutation: resolve with `cd -L`, keep a dangling link on the way as a
// missing directory, drop the appended missing components, join a relative
// target to the asked directory rather than the link's, or bound the hops
// lower or not at all.
func TestAHomeFilesResolutionFollowsItsLinksInEveryShell(t *testing.T) {
	t.Parallel()
	gnu := prereqtest.OnPath(t, "readlink", "a box's resolution of its home files runs it",
		"install GNU coreutils")
	busybox := prereqtest.OnPath(t, "busybox", "a box's image may run its scripts under it",
		"install busybox, as ci.yml does")
	readlinks := map[string]string{"coreutils": gnu, "busybox": busybox}
	cases := []struct{ asked, want string }{
		{"plain/f", "home/plain/f"},
		{"a/b/c", "home/a/b/c"},
		{".kimi/mcp.json", "home/dotfiles/kimi/mcp.json"},
		{".qwen/a.json", "home/dotfiles/kimi/mcp.json"},
		{".qwen/b.json", "home/dotfiles/kimi/mcp.json"},
		{".codex/sessions/x.jsonl", "home/dotfiles/codex/sessions/x.jsonl"},
		{".new", "home/dotfiles/new"},
		{".dir", "home/dotfiles/codex"},
		{".tok", "home/.crewlet/tok"},
		{".out", "outside/f"},
		{".chain/ll", "home/.chain/" + strings.Repeat("l", homeLinkHops+2)},
		{".chain/l", ""},
		{".loop/a", ""},
		{".gone/sub/f", "home/dotfiles/gone/sub/f"},
		{".away/f", "away/f"},
		{".dloop/f", ""},
	}
	for shell, argv := range sweepShells(t) {
		for which, readlink := range readlinks {
			t.Run(shell+"/"+which, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				homeTree(t, dir)
				bin := t.TempDir()
				if err := os.Symlink(readlink, filepath.Join(bin, "readlink")); err != nil {
					t.Fatal(err)
				}
				resolved, err := filepath.EvalSymlinks(dir)
				if err != nil {
					t.Fatal(err)
				}
				run := func(asked string) string {
					t.Helper()
					env := append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
						homeAskedVar+"="+filepath.Join(dir, "home.link", asked),
						homeDirVar+"="+filepath.Join(dir, "home.link"),
						homeWorkVar+"="+filepath.Join(dir, "home.link/.crewlet"))
					cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", homeResolveScript)...) //nolint:gosec // the case's own script
					cmd.Env = env
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("the resolution of %s failed: %v (%s)", asked, err, out)
					}
					return string(out)
				}
				for _, c := range cases {
					want := homeLoops + "\n"
					if c.want != "" {
						want = strings.Join([]string{homeResolved, filepath.Join(resolved, "home"),
							filepath.Join(resolved, "home/.crewlet"), filepath.Join(resolved, c.want)}, "\n") + "\n"
					}
					if got := run(c.asked); got != want {
						t.Errorf("the resolution of %s said %q, want %q", c.asked, got, want)
					}
				}
			})
		}
	}
}

// THE HOPS A RESOLUTION FOLLOWS ARE LINUX'S, its pattern one past them.
//
// Mutation: change homeLinkPast's length.
func TestAHomeFilesResolutionBoundIsLinuxs(t *testing.T) {
	t.Parallel()
	if len(homeLinkPast) != homeLinkHops+1 || strings.Trim(homeLinkPast, "?") != "" {
		t.Errorf("homeLinkPast is %q, want %d question marks", homeLinkPast, homeLinkHops+1)
	}
}

// A CLEAR OF STAGED HOME WRITES REMOVES WHAT ITS RECORDS NAME AND NOTHING
// ELSE, IN EVERY SHELL A BOX RUNS: a recorded stage goes, in the home or out
// of it (named relative to the home, through a link, or absolute), with its
// records and what a killed record write staged among them; another writer's
// stage beside it, a backend's own, one another directory's records name, a
// link, a directory, a recorded name without the stage's prefix, one in the
// work directory however named, one a linked record names, all stay. Records
// reached through a link are refused whole; none is nothing to clear.
//
// Mutation: drop the prefix check, the physical check of the records or of a
// stage's directory, or the regular-file check of a stage or a record, and a
// kept file goes; clear only a stage in the home, and one beyond it stays.
func TestAHomeFilesClearRemovesWhatItsRecordsNameAndNothingElseInEveryShell(t *testing.T) {
	t.Parallel()
	for shell, argv := range sweepShells(t) {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, d := range []string{"home/d/.crewlet-home-D", "home/.crewlet/home-staged",
				"home/.crewlet/other", "outside/recs"} {
				if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			spelled := filepath.Join(dir, "home.link")
			files := map[string]string{
				"home/d/.crewlet-home-A": "x", "home/d/.crewlet-home-B": "x", "home/d/.crewlet-tmp-x": "x",
				"home/d/forged":           "d/.crewlet-home-B",
				"home/d/.crewlet-write-y": "x", "home/d/notes": "x", "home/d/.crewlet-home-C": "x",
				"outside/.crewlet-home-O": "x", "outside/.crewlet-home-V": "x", "outside/.crewlet-home-E": "x",
				"outside/.crewlet-home-S": "x", "home/.crewlet/other/.crewlet-home-W": "x",
				"home/.crewlet/.crewlet-home-X": "x", "home/.crewlet/.crewlet-home-Y": "x",
				"home/.crewlet/home-staged/A":              "d/.crewlet-home-A",
				"home/.crewlet/home-staged/L":              "d/.crewlet-home-L",
				"home/.crewlet/home-staged/D":              "d/.crewlet-home-D",
				"home/.crewlet/home-staged/O":              "../outside/.crewlet-home-O",
				"home/.crewlet/home-staged/N":              "d/notes",
				"home/.crewlet/home-staged/V":              "via/.crewlet-home-V",
				"home/.crewlet/home-staged/S":              filepath.Join(dir, "outside/.crewlet-home-S"),
				"home/.crewlet/home-staged/W":              ".crewlet/other/.crewlet-home-W",
				"home/.crewlet/home-staged/X":              filepath.Join(dir, "home/.crewlet/.crewlet-home-X"),
				"home/.crewlet/home-staged/Y":              "work/.crewlet-home-Y",
				"home/.crewlet/home-staged/.crewlet-tmp-r": "partial",
				"home/.crewlet/other/C":                    "d/.crewlet-home-C",
				"outside/recs/E":                           "../outside/.crewlet-home-E",
			}
			for f, content := range files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for at, target := range map[string]string{"home.link": "home", "home/via": "../outside",
				"home/work":              dir + "/home.link/.crewlet",
				"home/d/.crewlet-home-L": "notes", "home/.crewlet/linked": "../../outside/recs",
				"home/.crewlet/home-staged/K": "../../d/forged"} {
				if err := os.Symlink(target, filepath.Join(dir, at)); err != nil {
					t.Fatal(err)
				}
			}
			clear := func(at string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", homeClearScript)...) //nolint:gosec // the case's own script
				cmd.Env = append(os.Environ(), homeDirVar+"="+spelled, homeRecordsVar+"="+spelled+"/"+at,
					homeRecordsAt+"="+at)
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("the clear of %s failed: %v (%s)", at, err, out)
				}
				return string(out)
			}
			for at, want := range map[string]string{".crewlet/home-staged": homeCleared,
				".crewlet/linked": kubeOutside, ".crewlet/none": homeCleared} {
				if got := clear(at); got != want+"\n" {
					t.Errorf("the clear of %s said %q, want %q", at, got, want+"\n")
				}
			}
			for f := range files {
				_, err := os.Lstat(filepath.Join(dir, f))
				cleared := f == "home/d/.crewlet-home-A" || f == "outside/.crewlet-home-O" ||
					f == "outside/.crewlet-home-V" || f == "outside/.crewlet-home-S" ||
					strings.HasPrefix(f, "home/.crewlet/home-staged/")
				switch {
				case cleared && err == nil:
					t.Errorf("the clear left %s", f)
				case !cleared && err != nil:
					t.Errorf("the clear took %s: %v", f, err)
				}
			}
			for _, kept := range []string{"home/d/.crewlet-home-L", "home/d/.crewlet-home-D",
				"home/.crewlet/home-staged/K"} {
				if _, err := os.Lstat(filepath.Join(dir, kept)); err != nil {
					t.Errorf("the clear took %s: %v", kept, err)
				}
			}
		})
	}
}

// THE TWIN RESOLVES A HOME FILE AS THE SCRIPT DOES, step for step, over the
// same tree: the kernel's own lookups physical, so a ".." after a link climbs
// from where the link led, and only the links the script follows itself
// counted against its bound, so a directory chain the kernel follows whole
// costs none of it.
//
// Mutation: resolve the twin's lookups by their spelling, or count every hop
// against the bound, and the twin parts from the shell.
func TestTheTwinResolvesAHomeFileAsTheScriptDoes(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "readlink", "a box's resolution of its home files runs it", "install GNU coreutils")
	dir := t.TempDir()
	homeTree(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "home/.dchain/end"), 0o700); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"home/.lp": "dotfiles/kimi", "home/.q": ".lp/../codex",
		"home/.r": ".lp/../../plain/f"}
	for i := 1; i <= homeLinkHops+1; i++ {
		links["home/.dchain/d"+strconv.Itoa(i)] = "d" + strconv.Itoa(i+1)
	}
	links["home/.dchain/d"+strconv.Itoa(homeLinkHops+2)] = "end"
	for at, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, at)); err != nil {
			t.Fatal(err)
		}
	}
	twin := NewFakeSandbox("twin")
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case e.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			twin.links[p] = target
			return err
		case e.IsDir():
			if entries, err := os.ReadDir(p); err != nil || len(entries) > 0 {
				return err
			}
			twin.files[p+"/.keep"] = nil // the twin keeps no empty directory
		default:
			twin.files[p] = []byte("x")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, asked := range []string{"plain/f", "a/b/c", ".kimi/mcp.json", ".qwen/a.json", ".qwen/b.json",
		".codex/sessions/x.jsonl", ".new", ".dir", ".tok", ".out", ".chain/ll", ".chain/l", ".loop/a",
		".gone/sub/f", ".away/f", ".dloop/f", ".q/x", ".r", ".dchain/d1/f", ".dchain/d2/f"} {
		env := map[string]string{homeAskedVar: filepath.Join(dir, "home.link", asked),
			homeDirVar: filepath.Join(dir, "home.link"), homeWorkVar: filepath.Join(dir, "home.link/.crewlet")}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", homeResolveScript)
		cmd.Env = os.Environ()
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		out, err := cmd.Output()
		code := 0
		if err != nil {
			code = 1
		}
		if got := twin.resolveHome(env); got.Stdout != string(out) || got.ExitCode != code {
			t.Errorf("the twin resolved ~/%s as %q (exit %d), the script as %q (exit %d)", asked, got.Stdout,
				got.ExitCode, out, code)
		}
	}
}
