//go:build unix

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
		"home/.nl":               "dot\nfiles",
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
// path that does not exist yet beneath them, a loop, and a home reached
// through a link of its own; 40 links and no more counted over the whole
// path, the home's link among them, 32 where the box's system is macOS's; a
// link target holding a newline refused by name.
//
// Mutation: resolve with `cd -L` or `cd -P`, keep a dangling link on the way
// as a missing directory, drop the appended missing components, join a
// relative target to the asked directory rather than the link's, bound the
// hops lower, per lookup or not at all, or let a newline through.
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
		{".chain/lll", "home/.chain/" + strings.Repeat("l", homeLinkHops+2)},
		{".chain/ll", ""},
		{".nl/f", homeNewline},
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
				runAs := func(system, asked string) string {
					t.Helper()
					env := append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
						homeAskedVar+"="+filepath.Join(dir, "home.link", asked),
						homeDirVar+"="+filepath.Join(dir, "home.link"),
						homeWorkVar+"="+filepath.Join(dir, "home.link/.crewlet"))
					script := homeResolveScript
					if system != "" { // a function, which no shell's own applet outranks
						script = "uname() { echo " + system + "; }\n" + script
					}
					cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", script)...) //nolint:gosec // the case's own script
					cmd.Env = env
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("the resolution of %s failed: %v (%s)", asked, err, out)
					}
					return string(out)
				}
				run := func(asked string) string { return runAs("", asked) }
				for _, c := range cases {
					want := homeLoops + "\n"
					switch c.want {
					case "":
					case homeNewline:
						want = homeNewline + "\n"
					default:
						want = strings.Join([]string{homeResolved, filepath.Join(resolved, "home"),
							filepath.Join(resolved, "home/.crewlet"), filepath.Join(resolved, c.want)}, "\n") + "\n"
					}
					if got := run(c.asked); got != want {
						t.Errorf("the resolution of %s said %q, want %q", c.asked, got, want)
					}
				}
				// A box whose system is macOS's follows 32, the home's link and the
				// chain's from l_k to the file's l42 counted: 43-k.
				for k, loops := range map[int]bool{homeLinkHops - homeLinkHopsDarwin + 3: false,
					homeLinkHops - homeLinkHopsDarwin + 2: true} {
					asked := ".chain/" + strings.Repeat("l", k)
					got := runAs("Darwin", asked)
					if (got == homeLoops+"\n") != loops {
						t.Errorf("under macOS the resolution of %s said %q, want it looping %t", asked, got, loops)
					}
				}
			})
		}
	}
}

// THE HOPS A RESOLUTION FOLLOWS ARE THE SYSTEM'S, Linux's and macOS's, each
// pattern one past them.
//
// Mutation: change either pattern's length.
func TestAHomeFilesResolutionBoundIsTheSystems(t *testing.T) {
	t.Parallel()
	for past, hops := range map[string]int{homeLinkPast: homeLinkHops, homeLinkPastDarwin: homeLinkHopsDarwin} {
		if len(past) != hops+1 || strings.Trim(past, "?") != "" {
			t.Errorf("the pattern %q past %d hops wants %d question marks", past, hops, hops+1)
		}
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
// same tree: a component at a time, physical, so a ".." after a link climbs
// from where the link led, and every link on the way counted against the
// bound, a directory chain's too; a link target holding a newline refused.
//
// Mutation: resolve the twin's lookups by their spelling, or count only the
// links at the file, and the twin parts from the shell.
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
		".gone/sub/f", ".away/f", ".dloop/f", ".q/x", ".r", ".dchain/d1/f", ".dchain/d2/f", ".dchain/d3/f",
		".chain/lll", ".nl/f"} {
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

// A HOME FILE ASKED BY A PATH HOLDING A NEWLINE IS REFUSED BY NAME where its
// links would be resolved, never handed to the box's resolution, whose answer
// is lines.
//
// Mutation: drop the asked path's check, and the twin resolves it.
func TestAHomeFileAskedThroughANewlineIsRefusedByName(t *testing.T) {
	t.Parallel()
	box := NewFakeSandbox("box-1")
	box.PlantInPlace(DefaultHome+"/real/f", []byte("x"))
	box.LinkInPlace(DefaultHome+"/.a\nb", DefaultHome+"/real")
	h, err := NewHomeFiles(box, DefaultHome+"/.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	var refused *PathRefusedError
	if got, err := h.ReadFile(t.Context(), DefaultHome+"/.a\nb/f"); !errors.As(err, &refused) ||
		refused.Refusal != PathDenied || !strings.Contains(err.Error(), "newline") {
		t.Errorf("ReadFile through ~/.a\\nb = %q, %v; want it refused naming the newline", got, err)
	}
}

// shelllessBox is a box whose execs find no shell.
type shelllessBox struct{ *FakeSandbox }

func (shelllessBox) Exec(context.Context, string, ExecOptions) (ExecResult, error) {
	return ExecResult{ExitCode: 127, Stderr: "sh: not found"}, nil
}

// A STREAM TO A NEW FILE THE BOX COULD NOT RESOLVE SAYS WHAT FAILED, naming the
// file: no refusal of the box's own came before it, as nothing was there.
//
// Mutation: hand the resolution no refusal to name, and this goes red.
func TestAStreamToANewFileTheBoxCouldNotResolveNamesIt(t *testing.T) {
	t.Parallel()
	h, err := NewHomeFiles(shelllessBox{NewFakeSandbox("box-1")}, DefaultHome+"/.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	err = h.WriteStream(t.Context(), DefaultHome+"/new.json", strings.NewReader("x"))
	if err == nil || strings.Contains(err.Error(), "%!w") || !strings.Contains(err.Error(), "new.json was not written") ||
		!strings.Contains(err.Error(), "sh: not found") {
		t.Errorf("WriteStream = %v; want it to name the file and what the box said", err)
	}
}

// hangingBox is a box whose execs run out of time, as each cell answers one.
type hangingBox struct{ *FakeSandbox }

func (hangingBox) Exec(context.Context, string, ExecOptions) (ExecResult, error) {
	return ExecResult{ExitCode: exitTimedOut, Stderr: "timed out after 2m0s"}, nil
}

// A CELL THAT HANGS HAS SAID NOTHING OF A HOME FILE its links lead to, so a launch
// that fails there leaves the turn's box to the next ([unasked]).
//
// Mutation: read the time-out as what the box answered, and it is a refusal.
func TestAHomeFileACellThatHangsWasAskedForIsUnanswered(t *testing.T) {
	t.Parallel()
	const linked = DefaultHome + "/.tool/token"
	box := NewFakeSandbox("box-1")
	box.PlantInPlace(DefaultHome+"/dotfiles/token", []byte("x"))
	box.LinkInPlace(linked, DefaultHome+"/dotfiles/token")
	h, err := NewHomeFiles(hangingBox{box}, DefaultHome+"/.crewlet")
	if err != nil {
		t.Fatal(err)
	}
	for name, ask := range map[string]func(context.Context) error{
		"a read":         func(ctx context.Context) error { _, err := h.ReadFile(ctx, linked); return err },
		"a write":        func(ctx context.Context) error { return h.WriteFile(ctx, linked, nil) },
		"a replacement":  func(ctx context.Context) error { return h.replace(ctx, linked, nil, true) },
		"what may write": func(ctx context.Context) error { return h.Writable(ctx, DefaultHome+"/plain") },
		"a clear":        func(ctx context.Context) error { return h.ClearStaged(ctx) },
	} {
		if err := ask(t.Context()); !unasked(t.Context(), err) || !strings.Contains(err.Error(), "timed out after") {
			t.Errorf("%s = %v, want it unanswered, saying the box timed out", name, err)
		}
	}
}

// A HOME FILE IS JUDGED WRITABLE AS A WRITE THROUGH ITS LINKS WOULD LAND, in
// every shell a box may run and by the twin alike: a regular file whose mode
// grants a write, or nothing yet, under a directory the box's user may write
// in (the nearest that stands, where its directories are still to be made);
// a pipe, a directory or a file on the way is no regular file, a file of no
// write bit is read-only, and a closed directory is named.
//
// Mutation: judge the file's mode by the user's access, skip the walk up to
// the directory that stands, or answer any of them writable, and a case goes
// red.
func TestAHomeFileIsJudgedWritableAsItsWriteWouldLand(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "find", "a box's judge of its home files runs it", "install findutils")
	dir := t.TempDir()
	for _, d := range []string{"open", "closed", "pipe", "is-dir"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"open/f", "open/ro", "closed/f", "open/other"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The modes past the umask, and the directory closed through its handle.
	if err := errors.Join(os.Chmod(filepath.Join(dir, "open/ro"), 0o444),
		os.Chmod(filepath.Join(dir, "open/other"), 0o060)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe/p"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed, err := os.Open(filepath.Join(dir, "closed"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closed.Chmod(0o700); _ = closed.Close() }) //nolint:gosec // the case's own directory
	if err = closed.Chmod(0o500); err != nil {
		t.Fatal(err)
	}
	twin := NewFakeSandbox("twin")
	twin.files[dir+"/open/f"], twin.files[dir+"/open/ro"], twin.files[dir+"/closed/f"] = nil, nil, nil
	twin.files[dir+"/open/other"], twin.files[dir+"/is-dir/.keep"] = nil, nil
	twin.specials[dir+"/pipe/p"] = "a named pipe"
	twin.modes[dir+"/open/ro"], twin.modes[dir+"/closed"], twin.modes[dir+"/open/other"] = 0o444, 0o500, 0o060
	cases := map[string]string{
		"open/f": homeWritable, "open/new": homeWritable, "open/a/b/new": homeWritable,
		"open/other": homeWritable, "open/ro": homeNoWrite, "pipe/p": homeNotRegular, "is-dir": homeNotRegular,
		"open/f/under": homeNotRegular, "closed/f": homeDirClosed + " " + dir + "/closed",
		"closed/new/f": homeDirClosed + " " + dir + "/closed",
	}
	for shell, argv := range sweepShells(t) {
		for asked, want := range cases {
			env := map[string]string{homeAskedVar: filepath.Join(dir, asked)}
			cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], "-c", homeWritableScript)...) //nolint:gosec // the case's own script
			cmd.Env = append(os.Environ(), homeAskedVar+"="+env[homeAskedVar])
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: the judge of %s failed: %v (%s)", shell, asked, err, out)
			}
			if got := lastLine(string(out)); got != want {
				t.Errorf("%s judged %s as %q, want %q", shell, asked, got, want)
			}
			if got := lastLine(twin.homeWritable(env).Stdout); got != want {
				t.Errorf("the twin judged %s as %q, want %q", asked, got, want)
			}
		}
	}
}

// A HOME FILE WHOSE WRITE WOULD BE REFUSED IS REFUSED BY NAME BEFORE IT IS
// WRITTEN ([HomeFiles.Writable]), through its links: one into the engine's own
// directory, round a loop, to a read-only file or a pipe; a link to a writable
// file, a plain file and a file out of the home pass.
//
// Mutation: skip the resolve, or the judge, and a case goes red.
func TestAHomeFileAWriteWouldRefuseIsRefusedBeforeItIsWritten(t *testing.T) {
	t.Parallel()
	twin := NewFakeSandbox("twin")
	home := twin.Home()
	twin.files[home+"/dotfiles/mcp.json"], twin.files[home+"/dotfiles/ro.json"] = nil, nil
	twin.files[home+"/.crewlet/tok"] = nil
	twin.modes[home+"/dotfiles/ro.json"] = 0o444
	twin.specials[home+"/dotfiles/pipe"] = "a named pipe"
	twin.LinkInPlace(home+"/.kimi/mcp.json", "../dotfiles/mcp.json")
	twin.LinkInPlace(home+"/.kimi/tok.json", "../.crewlet/tok")
	twin.LinkInPlace(home+"/.kimi/ro.json", "../dotfiles/ro.json")
	twin.LinkInPlace(home+"/.kimi/pipe.json", "../dotfiles/pipe")
	twin.LinkInPlace(home+"/.kimi/loop.json", "loop.json")
	h, err := NewHomeFiles(twin, ".crewlet")
	if err != nil {
		t.Fatal(err)
	}
	// want is the refusal a path answers, "" none; notRegular is
	// [NotRegularFileError]'s.
	const notRegular PathRefusal = "not-regular"
	for asked, want := range map[string]PathRefusal{
		".kimi/mcp.json": "", "plain.json": "", "/srv/elsewhere": "",
		".kimi/tok.json": PathEngineDir, ".kimi/loop.json": PathLoops, ".kimi/ro.json": PathDenied,
		".kimi/pipe.json": notRegular,
	} {
		p := asked
		if !filepath.IsAbs(p) {
			p = home + "/" + asked
		}
		err := h.Writable(t.Context(), p)
		var refused *PathRefusedError
		var notFile *NotRegularFileError
		switch want {
		case "":
			if err != nil {
				t.Errorf("%s was refused (%v), want it writable", asked, err)
			}
		case notRegular:
			if !errors.As(err, &notFile) {
				t.Errorf("%s answered %v, want refused as no regular file", asked, err)
			}
		default:
			if !errors.As(err, &refused) || refused.Refusal != want {
				t.Errorf("%s answered %v, want refused as %s", asked, err, want)
			}
		}
	}
}
