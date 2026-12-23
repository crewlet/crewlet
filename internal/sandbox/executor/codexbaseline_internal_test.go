package executor

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

const baselineMemory = "memories_v2"

// baselineShell runs script as a run's does, under env, and returns what it
// said.
func baselineShell(t *testing.T, env []string, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", script) //nolint:gosec // the script under test
	cmd.Dir, cmd.Env = t.TempDir(), env
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Run(); err != nil {
		t.Fatalf("the script failed: %v\n%s", err, said.String())
	}
	return said.String()
}

// CODEX IS TOLD WHAT CHANGED SINCE IT LAST CONSOLIDATED ITS MEMORY, and only
// where that is known: a run names the tree of its baseline, and the next
// launch gives Codex one of that very tree, made of the restored files or
// standing in a kept box, whatever the box's own git settings say. Where the
// restored files are another tree, or no baseline is named, it gives none, and
// Codex starts from an empty one; a launch that restored no memory touches
// nothing.
//
// Mutations, each red: make a baseline of whatever files were restored; keep
// one of another tree; make a kept box's anew, its pending change with it; read
// the box's git settings, or its home's attributes; leave out what its home
// ignores; act where no memory was restored.
func TestCodexIsToldWhatChangedSinceItsBaseline(t *testing.T) {
	t.Parallel()
	client := gittest.NewClient(t)
	bin := filepath.Dir(gittest.Require(t))
	// A BOX WHOSE GIT WOULD STORE OTHER FILES, and is pointed at another
	// repository: none of it is Codex's.
	settings := filepath.Join(t.TempDir(), "gitconfig")
	put(t, filepath.Dir(settings), "gitconfig", "[core]\n\tautocrlf = input\n")
	home := t.TempDir()
	put(t, home, ".config/git/ignore", "*.md\n")
	put(t, home, ".config/git/attributes", "*.md text\n")
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_GLOBAL=" + settings,
		"GIT_DIR=" + t.TempDir(), "GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}

	files := map[string]string{"MEMORY.md": "a note\r\n", "rollout_summaries/a.md": "words\n", ".hidden": "x\n"}
	// ended is a box whose Codex consolidated files, and the run's end.
	ended := func(t *testing.T) (paths Paths, tree string) {
		t.Helper()
		paths = Paths{Home: t.TempDir()}
		memory := filepath.Join(paths.CodexHome(), baselineMemory)
		put(t, filepath.Dir(paths.CodexRemembered()), filepath.Base(paths.CodexRemembered()), "")
		put(t, memory, "MEMORY.md", "")
		client.Run(t, memory, "init", "-q")
		client.Commit(t, memory, files, "a baseline")
		put(t, memory, ".git/codex-baseline-version", "1\n")
		// Codex's own lock, in a directory named as a repository.
		put(t, memory, ".codex-baseline/.git/codex-baseline.lock", "")
		if said := baselineShell(t, env, codexBaselineKept(paths)); said != "" {
			t.Errorf("the run's end said %q", said)
		}
		tree = strings.TrimSpace(client.Run(t, memory, "rev-parse", "HEAD^{tree}"))
		named, err := os.ReadFile(filepath.Join(paths.CodexHome(), codexBaselineFile))
		if err != nil || strings.TrimSpace(string(named)) != tree {
			t.Fatalf("the run named the baseline %q (%v), want %s", named, err, tree)
		}
		return paths, tree
	}
	const none = "none"
	for name, c := range map[string]struct {
		kept    bool
		change  map[string]string
		without string
		unnamed bool
		named   string // the tree the memory names, "" for the baseline's own
		// want is what git says changed since the baseline, or none.
		want string
	}{
		"the files it consolidated":          {},
		"a note added since":                 {change: map[string]string{"new.md": "more\n"}, want: none},
		"a note changed since":               {change: map[string]string{"MEMORY.md": "a note\n"}, want: none},
		"a file left out":                    {without: "rollout_summaries/a.md", want: none},
		"no baseline named":                  {unnamed: true, want: none},
		"a kept box":                         {kept: true},
		"a kept box with a pending change":   {kept: true, change: map[string]string{"new.md": "more\n"}, want: "?? new.md"},
		"a kept box with a pending deletion": {kept: true, without: "MEMORY.md", want: "D MEMORY.md"},
		"a kept box, no baseline named":      {kept: true, unnamed: true, want: none},
		"a kept box of another baseline":     {kept: true, named: strings.Repeat("0", 40), want: none},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths, tree := ended(t)
			if !c.kept {
				next := Paths{Home: t.TempDir()}
				put(t, filepath.Dir(next.CodexRemembered()), filepath.Base(next.CodexRemembered()), "")
				put(t, next.CodexHome(), codexBaselineFile, tree+"\n")
				for f, body := range files {
					put(t, filepath.Join(next.CodexHome(), baselineMemory), f, body)
				}
				paths = next
			}
			memory := filepath.Join(paths.CodexHome(), baselineMemory)
			for f, body := range c.change {
				put(t, memory, f, body)
			}
			if c.named != "" {
				put(t, paths.CodexHome(), codexBaselineFile, c.named+"\n")
			}
			for _, p := range []struct {
				gone bool
				path string
			}{{c.without != "", filepath.Join(memory, c.without)},
				{c.unnamed, filepath.Join(paths.CodexHome(), codexBaselineFile)}} {
				if p.gone {
					if err := os.Remove(p.path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if said := baselineShell(t, env, codexBaseline(paths)); said != "" {
				t.Errorf("the launch said %q", said)
			}
			if c.want == none {
				if _, err := os.Lstat(filepath.Join(memory, ".git")); !os.IsNotExist(err) {
					t.Errorf("Codex was given a baseline that is not the seat's (%v)", err)
				}
				return
			}
			version, err := os.ReadFile(filepath.Join(memory, ".git", "codex-baseline-version"))
			if err != nil || string(version) != "1\n" {
				t.Fatalf("Codex would not take the baseline: its version is %q (%v)", version, err)
			}
			if got := strings.TrimSpace(client.Run(t, memory, "rev-parse", "HEAD^{tree}")); got != tree {
				t.Errorf("the baseline is the tree %s, want %s", got, tree)
			}
			if got := strings.TrimSpace(client.Run(t, memory, "status", "--porcelain")); got != c.want {
				t.Errorf("since its baseline Codex is told %q changed, want %q", got, c.want)
			}
		})
	}

	t.Run("no memory restored", func(t *testing.T) {
		t.Parallel()
		paths, _ := ended(t)
		named := filepath.Join(paths.CodexHome(), codexBaselineFile)
		for _, p := range []string{paths.CodexRemembered(), named} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		baselineShell(t, env, codexBaseline(paths)+codexBaselineKept(paths))
		if _, err := os.Lstat(filepath.Join(paths.CodexHome(), baselineMemory, ".git", "HEAD")); err != nil {
			t.Errorf("a person's own baseline went: %v", err)
		}
		if _, err := os.Lstat(named); !os.IsNotExist(err) {
			t.Errorf("a file was left in a person's Codex home (%v)", err)
		}
	})

	t.Run("no git in the box", func(t *testing.T) {
		t.Parallel()
		paths, _ := ended(t)
		tools := t.TempDir()
		for _, tool := range []string{"cat", "head", "rm", "tr"} {
			at := prereqtest.OnPath(t, tool, "the run's script", "install coreutils")
			if err := os.Symlink(at, filepath.Join(tools, tool)); err != nil {
				t.Fatal(err)
			}
		}
		if said := baselineShell(t, []string{"PATH=" + tools}, codexBaseline(paths)); !strings.Contains(said, "the box has no git") {
			t.Errorf("a box without git said %q", said)
		}
	})
}

// THE FIRST FORMAT'S BASELINE IS KEPT AND GIVEN BACK AS THE SECOND'S IS, where the
// box's Codex uses that format, and a box that does not keeps the directory it has
// as it is, its repository included.
//
// Mutations, each red: act on the second format alone; or act on the first in
// every box.
func TestTheFirstFormatsBaselineIsKeptOnlyWhereItIsUsed(t *testing.T) {
	t.Parallel()
	client := gittest.NewClient(t)
	env := []string{"PATH=" + filepath.Dir(gittest.Require(t)) + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	files := map[string]string{"MEMORY.md": "a note\n", "rollout_summaries/a.md": "words\n"}
	for _, used := range []string{"true", "false"} {
		paths := Paths{Home: t.TempDir()}
		memory, named := filepath.Join(paths.CodexHome(), "memories"), filepath.Join(paths.CodexHome(), codexFirstBaselineFile)
		put(t, paths.WorkDir(), filepath.Base(paths.CodexRemembered()), "")
		put(t, paths.WorkDir(), filepath.Base(paths.CodexFirstMemory()), `{"used":`+used+`}`)
		put(t, memory, "MEMORY.md", "")
		client.Run(t, memory, "init", "-q")
		client.Commit(t, memory, files, "a baseline")
		put(t, memory, ".git/codex-baseline-version", "1\n")
		tree := strings.TrimSpace(client.Run(t, memory, "rev-parse", "HEAD^{tree}"))
		baselineShell(t, env, codexBaselineKept(paths))
		raw, err := os.ReadFile(named)
		if used == "false" {
			if err == nil {
				t.Errorf("a box that does not use the format names its baseline %q", raw)
			}
			baselineShell(t, env, codexBaseline(paths))
			if _, err := os.Stat(filepath.Join(memory, ".git", "HEAD")); err != nil {
				t.Errorf("a box that does not use the format lost its repository: %v", err)
			}
			continue
		}
		if strings.TrimSpace(string(raw)) != tree {
			t.Fatalf("the run's end names the baseline %q (%v), want %s", raw, err, tree)
		}
		if err := os.RemoveAll(filepath.Join(memory, ".git")); err != nil {
			t.Fatal(err)
		}
		baselineShell(t, env, codexBaseline(paths))
		if got := strings.TrimSpace(client.Run(t, memory, "rev-parse", "HEAD^{tree}")); got != tree {
			t.Errorf("the next launch gives Codex the baseline %s, want %s", got, tree)
		}
	}
}
