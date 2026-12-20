package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// shellRun runs cmd under the shell argv names, from dir, answering what it
// printed.
func shellRun(ctx context.Context, argv []string, dir, cmd string) (string, error) {
	c := exec.CommandContext(ctx, argv[0], append(argv[1:], "-c", cmd)...) //nolint:gosec // the case's own shell
	c.Dir = dir
	out, err := c.Output()
	return string(out), err
}

// linkTo makes at a link to target, its directory made first.
func linkTo(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// WRITEHOME JUDGES A LINK AS THE HOME KEEPS IT: the home's file a link, a
// directory above it one, or the nearest that stands above a directory not
// yet made one (a linked ~/.config before ~/.config/muse exists) is written
// through it; a plain file, a directory not yet made under the home's own, and
// a home whose own path passes a link (a home under a linked /home) are the
// box's write, which keeps a file's mode.
//
// Mutation: judge a directory against itself rather than the home resolved,
// or judge only a directory that stands, and a case goes red.
func TestWriteHomeJudgesALinkAsTheHomeKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		plant   func(t *testing.T, root, home string) string
		through bool
	}{
		{"the file a link", func(t *testing.T, root, home string) string {
			putAt(t, root+"/dots/mcp.json", "{}")
			linkTo(t, root+"/dots/mcp.json", home+"/.kimi-code/mcp.json")
			return home + "/.kimi-code/mcp.json"
		}, true},
		{"its directory a link", func(t *testing.T, root, home string) string {
			leftDir(t, root+"/dots/kimi")
			linkTo(t, root+"/dots/kimi", home+"/.kimi-code")
			return home + "/.kimi-code/mcp.json"
		}, true},
		{"a directory not yet made under a link", func(t *testing.T, root, home string) string {
			leftDir(t, root+"/dots/config")
			linkTo(t, root+"/dots/config", home+"/.config")
			return home + "/.config/muse/settings.json"
		}, true},
		{"a plain file", func(t *testing.T, root, home string) string {
			putAt(t, home+"/.kimi-code/mcp.json", "{}")
			return home + "/.kimi-code/mcp.json"
		}, false},
		{"a directory not yet made", func(t *testing.T, root, home string) string {
			leftDir(t, home)
			return home + "/.config/muse/settings.json"
		}, false},
		{"a home through a link", func(t *testing.T, root, home string) string {
			putAt(t, home+"/.kimi-code/mcp.json", "{}")
			return home + "/.kimi-code/mcp.json"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					home := root + "/home"
					if tc.name == "a home through a link" {
						leftDir(t, root+"/real")
						linkTo(t, root+"/real", home)
					}
					live := tc.plant(t, root, home)
					box := sandbox.NewFakeSandbox("box-1")
					var verdict string
					box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
						if !strings.HasPrefix(cmd, "if [ -L ") {
							return sandbox.ExecResult{}, nil
						}
						out, err := shellRun(ctx, sh.argv, root, cmd)
						verdict = strings.TrimSpace(out)
						return sandbox.ExecResult{Stdout: out}, err
					}
					if err := writeHome(t.Context(), box, Paths{Home: home}, live, []byte("body")); err != nil {
						t.Fatalf("writeHome: %v", err)
					}
					if through := verdict == "link"; through != tc.through {
						t.Errorf("the look answered %q, want written through a link: %v", verdict, tc.through)
					}
				})
			}
		})
	}
}

// WRITEHOME MAKES NO FILE WHERE NONE OF THE HOME'S STOOD: Kimi Code's
// mcp.json kept as a link leading nowhere or to a directory, or a directory
// at it under a linked ~/.kimi-code, is refused with words, the link and what
// it leads to left as they were. Written, the file would outlive the run: a
// put-back finding nothing held removes the link and leaves the run's servers
// and dead bridge token where it pointed.
//
// Mutation: answer every link at the file "link", or skip the look at what
// stands under a linked directory, and a row goes red.
func TestWriteHomeMakesNoFileWhereNoneOfTheHomesStood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		plant  func(t *testing.T, root, live string)
		target string
	}{
		{"a link leading nowhere", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots")
			linkTo(t, root+"/dots/mcp.json", live)
		}, "/dots/mcp.json"},
		{"a link to a directory", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots/mcp.json")
			linkTo(t, root+"/dots/mcp.json", live)
		}, "/dots/mcp.json"},
		{"a directory under a linked directory", func(t *testing.T, root, live string) {
			leftDir(t, root+"/dots/kimi/mcp.json")
			linkTo(t, root+"/dots/kimi", filepath.Dir(live))
		}, "/dots/kimi/mcp.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					p := Paths{Home: root + "/home"}
					live := p.KimiMCPConfig()
					tc.plant(t, root, live)
					box := sandbox.NewFakeSandbox("box-1")
					box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
						out, err := shellRun(ctx, sh.argv, root, cmd)
						return sandbox.ExecResult{Stdout: out}, err
					}
					err := writeHome(t.Context(), box, p, live, []byte(`{"mcpServers":{"crewlet":{}}}`))
					if err == nil || !strings.Contains(err.Error(), "leads to no file") {
						t.Errorf("writeHome answered %v, want the link refused as leading to no file", err)
					}
					link := live
					if tc.name == "a directory under a linked directory" {
						link = filepath.Dir(live)
					}
					if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
						t.Errorf("the home's link at %s is gone (%v)", link, err)
					}
					if fi, err := os.Lstat(root + tc.target); err == nil && fi.Mode().IsRegular() {
						t.Errorf("writeHome made a file at %s, where the link leads", tc.target)
					}
				})
			}
		})
	}
}

// A PUT-BACK WRITES THROUGH A HOME FILE KEPT AS A LINK: Kimi Code's and Grok
// Build's put-backs at a run's end write the home's own copy into the file a
// dotfiles checkout links, never a plain file in the link's place.
//
// Mutation: move the held copy over the home's file again, and this goes red.
func TestAPutBackWritesThroughAHomeFileKeptAsALink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		live, held  func(Paths) string
		restore     func(Paths) string
		home, owned string
	}{
		{"kimi-code", Paths.KimiMCPConfig, Paths.KimiHomeMCPConfig, kimiRestoreMCP, `{"home":1}`, `{"run":1}`},
		{"grok", Paths.GrokConfig, Paths.GrokConfigBox, grokRestoreConfig, "home = 1\n", "run = 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, sh := range boxShellsHere(t) {
				t.Run(sh.name, func(t *testing.T) {
					t.Parallel()
					root := t.TempDir()
					p := Paths{Home: root + "/home"}
					dots := root + "/dots/" + filepath.Base(tc.live(p))
					putAt(t, dots, tc.owned)
					linkTo(t, dots, tc.live(p))
					putAt(t, tc.held(p), tc.home)
					if out, err := shellRun(t.Context(), sh.argv, root, tc.restore(p)); err != nil {
						t.Fatalf("the put-back failed: %v (%s)", err, out)
					}
					if fi, err := os.Lstat(tc.live(p)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
						t.Errorf("the home's file is no longer its link (%v)", err)
					}
					if got := readAt(dots); got != tc.home {
						t.Errorf("the linked file holds %q, want the home's own %q", got, tc.home)
					}
				})
			}
		})
	}
}

// A HELD COPY SET ASIDE NEVER REPLACES ONE AN EARLIER CLEAR SET ASIDE: each
// goes to the first free of `<file>.crewlet-held`, `.1`, `.2`, past a
// directory standing at one, so the home's own as it was before the first
// loss stays.
//
// Mutation: move it over the first name again, and this goes red.
func TestAHeldCopySetAsideNeverReplacesAnEarlierOne(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsHere(t) {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			box := sandbox.NewFakeSandbox("box-1")
			box.ExecFunc = func(ctx context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
				out, err := shellRun(ctx, sh.argv, root, cmd)
				return sandbox.ExecResult{Stdout: out}, err
			}
			live, held := root+"/home/settings.json", root+"/work/held.json"
			leftDir(t, heldAside(live)+".1")
			for _, copy := range []string{"first", "second"} {
				putAt(t, held, copy)
				if err := setAside(t.Context(), box, held, live); err != nil {
					t.Fatalf("setAside: %v", err)
				}
			}
			if a, b := readAt(heldAside(live)), readAt(heldAside(live)+".2"); a != "first" || b != "second" {
				t.Errorf("the asides hold %q and %q, want the first kept and the second beside it", a, b)
			}
		})
	}
}
