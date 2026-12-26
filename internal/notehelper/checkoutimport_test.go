package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// launchImporting runs checkout-launch under a Claude Code spec that imports
// its instruction files, more slots after its own, and is what it wrote and said.
func (r repoRun) launchImporting(t *testing.T, more ...instructionSlot) (string, string) {
	t.Helper()
	return r.launchImportingAt(t, map[string]string{"HOME": t.TempDir()}, more...)
}

// launchImportingAt is launchImporting in an environment of env alone.
func (r repoRun) launchImportingAt(t *testing.T, env map[string]string, more ...instructionSlot) (string, string) {
	t.Helper()
	spec := checkoutSpec{Instructions: []instructionSlot{{Names: []string{"CLAUDE.md"}},
		{Names: []string{".claude/CLAUDE.md"}}, {Names: []string{"CLAUDE.local.md"}}}, ImportInstructions: true}
	spec.Instructions = append(spec.Instructions, more...)
	raw, _ := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, Linked: r.linked(), checkoutSpec: spec})
	config := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errs bytes.Buffer
	if err := checkoutLaunch(t.Context(), config, strings.NewReader(""), &errs, func(name string) string { return env[name] }); err != nil {
		t.Fatalf("the launch: %v\n%s", err, errs.String())
	}
	got, err := os.ReadFile(r.agents)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(got), errs.String()
}

// linked is where the launch hands linked checkouts their text.
func (r repoRun) linked() string { return filepath.Join(filepath.Dir(r.agents), "linked") }

// handedDirs is each directory the launch has the harness handed, in order, with its
// CLAUDE.md, the sections' as "sections".
func (r repoRun) handedDirs(t *testing.T) []string {
	t.Helper()
	listed, err := os.ReadFile(filepath.Join(r.state, addDirsFile))
	if err != nil {
		t.Fatal(err)
	}
	var handed []string
	for dir := range strings.Lines(string(listed)) {
		dir = strings.TrimSuffix(dir, "\n")
		text, err := os.ReadFile(filepath.Join(dir, filepath.Base(r.agents)))
		if err != nil {
			t.Fatal(err)
		}
		name, ok := strings.CutPrefix(dir, r.linked()+"/")
		if !ok && dir == filepath.Dir(r.agents) {
			name = "sections"
		}
		handed = append(handed, name+": "+string(text))
	}
	return handed
}

// A SPEC THAT IMPORTS ITS INSTRUCTIONS HANDS EACH FILE AS AN IMPORT, NEVER ITS
// TEXT: under each checkout's header, one `@<absolute path>` line per slot's
// regular file, in slot order, so Claude Code reads the file itself and
// resolves its own `@AGENTS.md` against the checkout (measured on 2.1.310 and
// 2.1.330, B2A-C2-MEASURE rows ref-agents and agents). A space is written `\ `
// (measured: `my repo_x`); a link within the checkout is named by its target.
//
// Mutation: copy the text, skip the escape, or name the link itself, and a
// case goes red.
func TestASpecThatImportsItsInstructionsHandsEachFileAsAnImport(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"repo/.git/": "", "repo/CLAUDE.md": "REPO-TEXT\n@AGENTS.md\n",
		"repo/docs/local.md": "LOCAL-TEXT\n", "my repo/.git/": "", "my repo/CLAUDE.md": "SPACED\n"})
	if err := os.Symlink("docs/local.md", filepath.Join(r.work, "repo", "CLAUDE.local.md")); err != nil {
		t.Fatal(err)
	}
	got, said := r.launchImporting(t)
	work := r.workdir(t)
	want := "for `my repo` with root " + filepath.Join(work, "my repo") + "\n\n@" + strings.ReplaceAll(work, " ", `\ `) +
		`/my\ repo/CLAUDE.md` + "\n\nfor `repo` with root " + filepath.Join(work, "repo") + "\n\n@" + work +
		"/repo/CLAUDE.md\n@" + work + "/repo/docs/local.md"
	if got != want || said != "" {
		t.Errorf("the launch wrote\n%q\nand said %q, want\n%q", got, said, want)
	}
	for _, text := range []string{"REPO-TEXT", "LOCAL-TEXT", "SPACED"} {
		if strings.Contains(got, text) {
			t.Errorf("the launch copied %s into the home's file", text)
		}
	}
}

// A CHECKOUT THAT IS A LINK OUT OF THE WORKING DIRECTORY IS HANDED ITS TEXT, whole and as it
// stands, in a directory of its own, since Claude Code loads no import from there: its files
// and the rules a session loads at its start, less their frontmatter, each under its name,
// and after each the files it imports in its checkout, once. So nothing one text leaves
// open reaches the next checkout, linked or not. A file that leads out of the checkout stays
// out. That what a text imports from there is not loaded is told the run and said, once a
// checkout, and only where a text imports a file that is there.
//
// Mutations, each red: import it all the same; keep it among the sections; follow the link
// or an import out of the checkout; hand a rule only some paths load; keep the frontmatter;
// say nothing of the imports, or of one of no file; follow one in code, or a file twice; list the sections' directory last, or an empty one.
func TestACheckoutLinkedFromOutsideIsHandedItsText(t *testing.T) {
	t.Parallel()
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, outside, map[string]string{"out.md": "OUT\n",
		"open/CLAUDE.md":              "OPEN-TEXT\n\n@../up.md and `@x`\n\n```sh\nmake\n",
		"up.md":                       "UP\n",
		"open/.claude/CLAUDE.md":      "@../AGENTS.md @gone.md\n",
		"open/AGENTS.md":              "AGENTS-TEXT @docs/a\\ b.md#top\n@CLAUDE.md\n",
		"open/docs/a b.md":            "DEEP-TEXT\n~~~\n@code.md\n~~~\n@./more.md\n",
		"open/docs/code.md":           "CODE\n",
		"open/docs/more.md":           "MORE-TEXT\n",
		"open/x":                      "X\n",
		"open/.claude/rules/all.md":   "---\npaths: \"**\"\n---\nRULE-ALL\n",
		"open/.claude/rules/some.md":  "---\npaths: \"src/**\"\n---\nRULE-SOME\n",
		"open/.claude/rules/blank.md": "---\n---\n\n",
		"plain one/CLAUDE.md":         "PLAIN-TEXT\n"})
	if err = os.Symlink(filepath.Join(outside, "out.md"), filepath.Join(outside, "open", "CLAUDE.local.md")); err != nil {
		t.Fatal(err)
	}
	for _, beside := range []bool{true, false} {
		r := newRepoRun(t, nil)
		if beside {
			r = newRepoRun(t, map[string]string{"repo/.git/": "", "repo/CLAUDE.md": "REPO-TEXT\n"})
		}
		for _, name := range []string{"open", "plain one"} {
			finishedGit(t, filepath.Join(outside, name, ".git"))
			if err = os.Symlink(filepath.Join(outside, name), filepath.Join(r.work, name)); err != nil {
				t.Fatal(err)
			}
		}
		got, said := r.launchImporting(t, claudeRules())
		work := r.workdir(t)
		want := []string{
			"open: for `open` with root " + work + "/open\n\n" + linkedImports + "\n\nFrom `CLAUDE.md`:\n\nOPEN-TEXT\n\n@../up.md and `@x`\n\n```sh\nmake\n\n" +
				"From `.claude/CLAUDE.md`:\n\n@../AGENTS.md @gone.md\n\nFrom `AGENTS.md`:\n\nAGENTS-TEXT @docs/a\\ b.md#top\n@CLAUDE.md\n\n" +
				"From `docs/a b.md`:\n\nDEEP-TEXT\n~~~\n@code.md\n~~~\n@./more.md\n\nFrom `docs/more.md`:\n\nMORE-TEXT\n\n" +
				"From `.claude/rules/all.md`:\n\nRULE-ALL",
			"plain one: for `plain one` with root " + work + "/plain one\n\nFrom `CLAUDE.md`:\n\nPLAIN-TEXT",
		}
		sections := ""
		if beside {
			sections = "for `repo` with root " + work + "/repo\n\n@" + work + "/repo/CLAUDE.md"
			want = append([]string{"sections: " + sections}, want...)
		}
		if handed := r.handedDirs(t); got != sections || !slices.Equal(handed, want) {
			t.Errorf("the launch wrote\n%q\nand handed\n%q\nwant\n%q", got, handed, want)
		}
		for line, times := range map[string]int{
			"the instructions " + work + "/open/CLAUDE.local.md are left out: it leads out of its checkout": 1,
			"the checkout " + work + "/open lies outside the directory the run starts in":                   1,
			"the checkout " + work + "/plain one":                                                           0,
		} {
			if strings.Count(said, line) != times {
				t.Errorf("the launch said\n%s\nwant %d times\n%s", said, times, line)
			}
		}
	}
	if strings.Contains(linkedImports, "@") {
		t.Errorf("%q holds an at sign, which could be an import", linkedImports)
	}
}

// WHAT IS HANDED OF A LINKED CHECKOUT IS ITS OWN FILE, HOWEVER LONG AND IN WHATEVER
// ENCODING, which no import line would bring either; one that is no text is named, and what
// it imports is bounded together, each past the bound left to be read.
func TestALinkedCheckoutsOwnFileIsNeverLost(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	half := strings.Repeat("y", maxFollowed/2+1)
	writeTree(t, outside, map[string]string{
		"long/CLAUDE.md": "LONG-TEXT @one.md @two.md\n" + half + half, "long/one.md": "ONE-TEXT " + half, "long/two.md": "TWO-TEXT " + half,
		"latin/CLAUDE.md":            "LATIN-TEXT caf\xe9, d\xe9j\xe0 vu, and a long enough line beside them @.claude/rules/all.md\n",
		"latin/.claude/rules/all.md": "RULE-ONCE\n",
		"image/CLAUDE.md":            "IMAGE-TEXT\x00\x01"})
	r := newRepoRun(t, nil)
	for _, name := range []string{"long", "latin", "image"} {
		finishedGit(t, filepath.Join(outside, name, ".git"))
		if err := os.Symlink(filepath.Join(outside, name), filepath.Join(r.work, name)); err != nil {
			t.Fatal(err)
		}
	}
	r.launchImporting(t, claudeRules())
	handed := strings.Join(r.handedDirs(t), "\n")
	for text, want := range map[string]bool{"LONG-TEXT": true, "ONE-TEXT": true, "TWO-TEXT": false, linkedImports: true,
		"LATIN-TEXT caf\uFFFD": true, "IMAGE-TEXT": false, "`CLAUDE.md` is no plain text": true} {
		if strings.Contains(handed, text) != want {
			t.Errorf("the launch hands %q %t, want %t", text, !want, want)
		}
	}
	if n := strings.Count(handed, "RULE-ONCE"); n != 1 {
		t.Errorf("a rule its instructions import comes %d times, want once", n)
	}
}

// A LINKED CHECKOUT IS IMPORTED AS ANY OTHER WHERE A PERSON APPROVED OUTSIDE IMPORTS for the
// run's directory, in the place Claude Code keeps and reads that (each row measured on
// 2.1.310 and 2.1.358), and handed its text wherever that is not to be found out: an import
// line that loads nothing would lose it unseen. The state is only read.
//
// Mutations, each red: take the approval under the directory's link, under the directory in
// a repository, or under a worktree; read .claude.json beside a .config.json, or the home's
// where the run names a directory; take any approval of the file's.
func TestALinkedCheckoutIsImportedWhereOutsideImportsAreApproved(t *testing.T) {
	t.Parallel()
	const yes, no = `{"projects":{"%s":{"hasClaudeMdExternalIncludesApproved":true}}}`, `{"projects":{"%s":{"hasClaudeMdExternalIncludesApproved":false}}}`
	for name, c := range map[string]struct {
		git   string            // what stands around the working directory: a repository's directory, or a worktree's file
		state map[string]string // the state files below the home, %s the directory they name
		at    string            // that directory, from the working directory's parent
		named bool              // the run names its configuration directory
		want  bool
	}{
		"approved":                       {state: map[string]string{".claude.json": yes}, at: "work", want: true},
		"by the link to it":              {state: map[string]string{".claude.json": yes}, at: "../link"},
		"for the directory above":        {state: map[string]string{".claude.json": yes}, at: "."},
		"refused":                        {state: map[string]string{".claude.json": no}, at: "work"},
		"no state":                       {at: "work"},
		"a state that is not JSON":       {state: map[string]string{".claude.json": yes + "}"}, at: "work"},
		"a value that is no yes":         {state: map[string]string{".claude.json": strings.Replace(yes, "true", `"no"`, 1)}, at: "work"},
		"a repository around it":         {git: "directory", state: map[string]string{".claude.json": yes}, at: ".", want: true},
		"it, in a repository":            {git: "directory", state: map[string]string{".claude.json": yes}, at: "work"},
		"a worktree around it":           {git: "file", state: map[string]string{".claude.json": yes}, at: "."},
		"it, in a worktree":              {git: "file", state: map[string]string{".claude.json": yes}, at: "work"},
		"a config.json":                  {state: map[string]string{".claude/.config.json": yes, ".claude.json": no}, at: "work", want: true},
		"beside a config.json":           {state: map[string]string{".claude/.config.json": no, ".claude.json": yes}, at: "work"},
		"the named directory's":          {state: map[string]string{".claude/.claude.json": yes, ".claude.json": no}, at: "work", named: true, want: true},
		"the home's, with one named":     {state: map[string]string{".claude.json": yes}, at: "work", named: true},
		"the directory's, with no named": {state: map[string]string{".claude/.claude.json": yes}, at: "work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			around := filepath.Join(root, "around")
			writeTree(t, root, map[string]string{"linked/CLAUDE.md": "LINKED-TEXT\n"})
			for _, dir := range []string{"around/work", "home"} {
				if err = os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			finishedGit(t, filepath.Join(root, "linked", ".git"))
			switch c.git {
			case "directory":
				finishedGit(t, filepath.Join(around, ".git"))
			case "file":
				writeTree(t, around, map[string]string{".git": "gitdir: /elsewhere/.git/worktrees/around\n"})
			}
			for from, to := range map[string]string{"around/work/linked": "linked", "link": "around/work"} {
				if err = os.Symlink(filepath.Join(root, to), filepath.Join(root, from)); err != nil {
					t.Fatal(err)
				}
			}
			home, before := filepath.Join(root, "home"), map[string]string{}
			for file, text := range c.state {
				before[file] = strings.Replace(text, "%s", filepath.Join(around, c.at), 1)
			}
			writeTree(t, home, before)
			env := map[string]string{"HOME": home}
			if c.named {
				env["CLAUDE_CONFIG_DIR"] = filepath.Join(home, ".claude")
			}
			r := newRepoRun(t, nil)
			r.work = filepath.Join(root, "link")
			got, said := r.launchImportingAt(t, env)
			header, linked := "for `linked` with root "+around+"/work/linked\n\n", filepath.Join(root, "linked", "CLAUDE.md")
			want, dirs := "", []string{"linked: " + header + "From `CLAUDE.md`:\n\nLINKED-TEXT"}
			if c.want {
				want = header + "@" + linked
				dirs = []string{"sections: " + want}
			}
			if handed := r.handedDirs(t); got != want || !slices.Equal(handed, dirs) || said != "" {
				t.Errorf("the launch wrote %q, handed %q and said %q, want %q", got, handed, said, dirs)
			}
			for file, text := range before {
				if now, err := os.ReadFile(filepath.Join(home, file)); err != nil || string(now) != text {
					t.Errorf("%s holds %q after the launch (%v), want it as it was", file, now, err)
				}
			}
		})
	}
}

// AN IMPORTING LAUNCH NAMES WHERE A LINKED CHECKOUT'S TEXT GOES, or it is refused: the text
// would else be written below the directory the helper happens to run in.
//
// Mutation: take a config that names none.
func TestAnImportingLaunchNamesWhereALinkedCheckoutsTextGoes(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, nil)
	raw, _ := json.Marshal(launchConfig{Workdir: r.work, State: r.state, Agents: r.agents, checkoutSpec: checkoutSpec{ImportInstructions: true}})
	config := filepath.Join(t.TempDir(), "launch.json")
	writeTree(t, filepath.Dir(config), map[string]string{"launch.json": string(raw)})
	err := checkoutLaunch(t.Context(), config, strings.NewReader(""), io.Discard, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "linked checkout") {
		t.Errorf("a launch naming no directory for a linked checkout's text ended %v, want it refused", err)
	}
}

// A FILE AN IMPORT MUST NOT NAME GETS NO IMPORT LINE: a directory or a FIFO
// is no slot's file, as on the text path; a link leading out of its checkout
// is left out said, and so is a path an import cannot name (`#` cuts it); the
// checkout's other files are still imported.
//
// Mutation: follow a link out of the checkout, or name a path holding `#`,
// and a case goes red.
func TestAFileAnImportMustNotNameGetsNoImportLine(t *testing.T) {
	t.Parallel()
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(outside, "out.md"), []byte("OUT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRepoRun(t, map[string]string{"repo/.git/": "", "repo/CLAUDE.md/": "", "repo/CLAUDE.local.md": "L\n",
		"a#b/.git/": "", "a#b/CLAUDE.md": "HASH\n", "fifo/.git/": "", "fifo/CLAUDE.local.md": "F\n"})
	if err = syscall.Mkfifo(filepath.Join(r.work, "fifo", "CLAUDE.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(r.work, "repo", ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(outside, "out.md"), filepath.Join(r.work, "repo", ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	got, said := r.launchImporting(t)
	work := r.workdir(t)
	want := "for `fifo` with root " + filepath.Join(work, "fifo") + "\n\n@" + work + "/fifo/CLAUDE.local.md\n\n" +
		"for `repo` with root " + filepath.Join(work, "repo") + "\n\n@" + work + "/repo/CLAUDE.local.md"
	if got != want {
		t.Errorf("the launch wrote\n%q\nwant\n%q", got, want)
	}
	for _, line := range []string{
		"notehelper: the instructions " + filepath.Join(work, "repo", ".claude", "CLAUDE.md") +
			" are left out: it leads out of its checkout, to " + filepath.Join(outside, "out.md") + "\n",
		"notehelper: the instructions " + filepath.Join(work, "a#b", "CLAUDE.md") + " are left out: an import cannot name its path\n",
	} {
		if !strings.Contains(said, line) {
			t.Errorf("the launch said\n%s\nwithout\n%s", said, line)
		}
	}
}

// AN IMPORT NAMES A PATH ONLY WHERE CLAUDE CODE READS IT WHOLE: an escaped
// space and an underscore between letters or digits are kept in one text
// token; a backslash, `#`, another space, a control character, or what opens
// an inline markdown token mid-path is not.
//
// Mutation: allow any of them, and a row goes red.
func TestAnImportNamesAPathOnlyWhereClaudeCodeReadsItWhole(t *testing.T) {
	t.Parallel()
	for path, ok := range map[string]bool{
		"/w/my repo_x/CLAUDE.md": true, "/w/a-b.c+d@e,f=g%h:i(j)/CLAUDE.md": true, "/w/ré/CLAUDE.md": true,
		"/w/a\\b/CLAUDE.md": false, "/w/a#b/CLAUDE.md": false, "/w/a\tb/CLAUDE.md": false, "/w/a b/CLAUDE.md": false,
		"/w/a\x01b/CLAUDE.md": false, "/w/a`b/CLAUDE.md": false, "/w/a*b/CLAUDE.md": false, "/w/a~b/CLAUDE.md": false,
		"/w/a[b]/CLAUDE.md": false, "/w/a<b>/CLAUDE.md": false, "/w/a&b/CLAUDE.md": false, "/w/a!b/CLAUDE.md": false,
		"/w/_a_/CLAUDE.md": false, "/w/a_/CLAUDE.md": false, "/w/a_b/CLAUDE.md": true,
	} {
		if got := importable(path); got != ok {
			t.Errorf("importable(%q) = %v, want %v", path, got, ok)
		}
	}
}
