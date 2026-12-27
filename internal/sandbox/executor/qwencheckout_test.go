package executor_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// WHAT A CHECKOUT BELOW THE START DIRECTORY BRINGS A QWEN CODE RUN: on a real
// box, a checkout at ./repo has its QWEN.md, AGENTS.md and always-on rules
// written under its root in the directory the run's settings have Qwen Code
// read beside the home's own ~/.qwen/QWEN.md, which stays as the home keeps it
// (a scoped rule not, `**` included), its skills in ~/.qwen/skills as
// `repo-<skill>`, the run's settings hold the checkouts' PostToolUse hook and
// its config the firing's 192 KiB bound; after the run the copies are gone.
//
// Mutation: write no sections, hand a scoped rule, join the copy with a
// colon, leave the hook out, skip the restore, or drop the firing's bound on
// the way to the hook's config, the directory from the settings or its .git,
// and a check goes red.
func TestWhatACheckoutBelowTheStartDirectoryBringsAQwenRun(t *testing.T) {
	t.Parallel()
	runner, box := qwenBox(t, `o=$HOME/observed; mkdir -p "$o"; cat "$HOME/.qwen/QWEN.md" > "$o/qwen-md"; d=$HOME/.crewlet/qwen-instructions
cat "$d/QWEN.md" > "$o/own-md"; ls -A "$d" > "$o/own"; ls -A "$d/.git" >> "$o/own"
ls "$HOME/.qwen/skills" > "$o/skills"; cat "$HOME/.crewlet/qwen-settings.json" > "$o/settings"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`)
	p := executor.PathsFor(box)
	plant(t, box, map[string]string{
		".qwen/QWEN.md":                              "HOME-OWN\n",
		"workspace/repo/.git/HEAD":                   "ref: refs/heads/main\n",
		"workspace/repo/.git/index":                  "DIRC",
		"workspace/repo/.git/refs/heads/main":        strings.Repeat("0", 40) + "\n",
		"workspace/repo/QWEN.md":                     "REPO-QWEN\n",
		"workspace/repo/AGENTS.md":                   "REPO-AGENTS\n",
		"workspace/repo/.qwen/rules/style.md":        "REPO-RULE\n",
		"workspace/repo/.qwen/rules/ts.md":           "---\npaths: [\"src/**\"]\n---\nTS-RULE\n",
		"workspace/repo/.qwen/rules/all.md":          "---\npaths: \"**\"\n---\nALL-RULE\n",
		"workspace/repo/.qwen/skills/check/SKILL.md": "---\nname: check\ndescription: Checks.\n---\nCheck.\n",
	})
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "qwen3-coder-plus",
		Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"}})
	if !res.Success {
		t.Fatalf("the run failed: %s\n%s", res.Error, boxFile(t, box, p.Err()))
	}
	work, err := filepath.EvalSymlinks(filepath.Join(box.Home(), sandbox.WorkspaceSubdir))
	if err != nil {
		t.Fatal(err)
	}
	seen := func(name string) string { return boxFile(t, box, box.Home()+"/observed/"+name) }
	want := "for `repo` with root " + work + "/repo\n\nREPO-QWEN\n\n\nREPO-AGENTS\n\n\nREPO-RULE"
	if got := seen("own-md"); got != want {
		t.Errorf("Qwen Code started on a QWEN.md of the run's of\n%q\nwant\n%q", got, want)
	}
	if got := seen("own"); got != ".git\nQWEN.md\n" {
		t.Errorf("the run's instruction directory held %q, want QWEN.md and an empty .git", got)
	}
	if got := seen("qwen-md"); got != "HOME-OWN\n" {
		t.Errorf("Qwen Code started on a home QWEN.md of %q, want the home's own", got)
	}
	if skills := seen("skills"); skills != "repo-check\n" {
		t.Errorf("the home's skills as Qwen Code started are %q, want repo-check alone", skills)
	}
	if settings := seen("settings"); !strings.Contains(settings, "-adapter qwen-nested -config") {
		t.Errorf("the run's settings hold no checkouts' hook:\n%s", settings)
	}
	var context struct {
		Context struct {
			IncludeDirectories         []string
			LoadFromIncludeDirectories bool
		}
	}
	if err := json.Unmarshal([]byte(seen("settings")), &context); err != nil || !context.Context.LoadFromIncludeDirectories ||
		!slices.Equal(context.Context.IncludeDirectories, []string{p.QwenInstructions()}) {
		t.Errorf("the run's settings have Qwen Code read %+v (%v), want the run's own directory", context, err)
	}
	if left := boxFile(t, box, p.QwenDir()+"/skills/repo-check/SKILL.md"); left != "" {
		t.Errorf("the checkout's skill stayed in the home after the run:\n%s", left)
	}
	if nested := boxFile(t, box, p.QwenCheckouts()+"/nested.json"); !strings.Contains(nested, `"firingLimit":196608`) {
		t.Errorf("the hook's config holds no firingLimit of 192 KiB:\n%s", nested)
	}
}

// A QWEN CODE RUN HANDS A CHECKOUT THE CONTEXT FILES ITS SETTINGS NAME, as
// Qwen Code 0.28.4 settles context.fileName (measured, each row): the highest
// settings file holding the key decides, even null, empty or an empty list
// (QWEN.md then AGENTS.md); names trimmed, a blank one dropped, one with a
// slash a path from the root; blanks alone, or names that lead out of the
// run's directory alone, hand none, said once. The sections go under the first
// name that stays in the run's directory and no other, and nothing is made in
// the home. A value Qwen Code stops on refuses the run.
//
// Mutation: ignore the settings, let the home's win, skip a null one, keep a
// blank name, drop a slashed one, write the sections elsewhere, follow a name
// out of the directory, or start a run Qwen Code stops on: a row goes red.
func TestAQwenRunHandsACheckoutTheContextFilesItsSettingsName(t *testing.T) {
	t.Parallel()
	const blank = "context.fileName to blank names only, so Qwen Code loads no context file"
	const outside = "context.fileName to no file below the directory it is read in, so the run is handed"
	candidates := []string{"QWEN.md", "CTX.md", "sub/X.md", "a/b/X.md"}
	for name, tc := range map[string]struct {
		home, work, into, want, refused, said string
	}{
		"the working directory's list, commented": {home: `{"context":{"fileName":["AGENTS.md"]}}`,
			work: "// the working directory's\n{\"context\":{\"fileName\":[\"CTX.md\",\"QWEN.md\"]}}\n",
			into: "CTX.md", want: "REPO-CTX\n\n\nREPO-QWEN\n"},
		"null over the home's": {home: `{"context":{"fileName":["CTX.md"]}}`, work: `{"context":{"fileName":null}}`,
			into: "QWEN.md", want: "REPO-QWEN\n\n\nREPO-AGENTS\n"},
		"an empty name": {home: `{"context":{"fileName":["CTX.md"]}}`, work: `{"context":{"fileName":""}}`,
			into: "QWEN.md", want: "REPO-QWEN\n\n\nREPO-AGENTS\n"},
		"an empty list": {home: `{"context":{"fileName":["CTX.md"]}}`, work: `{"context":{"fileName":[]}}`,
			into: "QWEN.md", want: "REPO-QWEN\n\n\nREPO-AGENTS\n"},
		"a blank entry and a padded": {home: `{}`, work: `{"context":{"fileName":["", " CTX.md "]}}`,
			into: "CTX.md", want: "REPO-CTX\n"},
		"a path below the root": {home: `{}`, work: `{"context":{"fileName":["a/b/X.md"]}}`,
			into: "a/b/X.md", want: "REPO-ABX\n"},
		"a name out of the directory, one in it behind": {home: `{}`,
			work: `{"context":{"fileName":["../qwen-instructions.md","sub/X.md"]}}`, into: "sub/X.md", want: "REPO-SUBX\n"},
		"a name out of the directory": {home: `{}`, work: `{"context":{"fileName":"../X.md"}}`, said: outside},
		"no string": {home: `{}`, work: `{"context":{"fileName":[5, "CTX.md"]}}`,
			refused: "which Qwen Code 0.28.4 stops on"},
		"blanks alone": {home: `{}`, work: `{"context":{"fileName":["", " "]}}`, said: blank},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := qwenBox(t, `o=$HOME/observed; q=$HOME/.crewlet/qwen-instructions; ls -A "$HOME/.qwen" > "$HOME/home-qwen"
mkdir -p "$o"; [ ! -d "$q" ] || (cd "$q" && find . -type f) > "$HOME/own"; for f in QWEN.md CTX.md sub/X.md a/b/X.md; do mkdir -p "$o/$(dirname "$f")"; [ ! -f "$q/$f" ] || cp "$q/$f" "$o/$f"; done
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`)
			files := map[string]string{
				".qwen/QWEN.md":                       "HOME-OWN\n",
				".qwen/settings.json":                 tc.home,
				"workspace/.qwen/settings.json":       tc.work,
				"workspace/repo/.git/HEAD":            "ref: refs/heads/main\n",
				"workspace/repo/.git/index":           "DIRC",
				"workspace/repo/.git/refs/heads/main": strings.Repeat("0", 40) + "\n",
				"workspace/repo/CTX.md":               "REPO-CTX\n",
				"workspace/repo/QWEN.md":              "REPO-QWEN\n",
				"workspace/repo/AGENTS.md":            "REPO-AGENTS\n",
				"workspace/repo/sub/X.md":             "REPO-SUBX\n",
				"workspace/repo/a/b/X.md":             "REPO-ABX\n",
			}
			plant(t, box, files)
			p := executor.PathsFor(box)
			_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", Model: "qwen3-coder-plus",
				Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"}})
			stderr := boxFile(t, box, p.Err())
			if tc.refused != "" {
				if res.Success || !strings.Contains(stderr, tc.refused) || !strings.Contains(stderr, "/workspace/.qwen/settings.json") {
					t.Fatalf("the run succeeded: %v, want it refused saying %q, naming the file:\n%s", res.Success, tc.refused, stderr)
				}
				return
			}
			if !res.Success {
				t.Fatalf("the run failed: %s\n%s", res.Error, stderr)
			}
			for _, line := range []string{blank, outside} {
				if n := strings.Count(stderr, "/workspace/.qwen/settings.json sets "+line); n != map[bool]int{true: 1}[tc.said == line] {
					t.Errorf("the run's error stream says %q of the settings file %d times:\n%s", line, n, stderr)
				}
			}
			work, err := filepath.EvalSymlinks(filepath.Join(box.Home(), sandbox.WorkspaceSubdir))
			if err != nil {
				t.Fatal(err)
			}
			sections := "for `repo` with root " + work + "/repo\n\n"
			for _, f := range candidates {
				want := ""
				if f == tc.into {
					want = sections + strings.TrimSuffix(tc.want, "\n")
				}
				if got := strings.TrimSuffix(boxFile(t, box, box.Home()+"/observed/"+f), "\n"); got != want {
					t.Errorf("Qwen Code started on a %s of the run's of\n%q\nwant\n%q", f, got, want)
				}
			}
			own := ""
			if tc.into != "" {
				own = "./" + tc.into + "\n"
			}
			if got := boxFile(t, box, box.Home()+"/own"); got != own {
				t.Errorf("the run's instruction directory held %q, want %q", got, own)
			}
			if got := boxFile(t, box, box.Home()+"/home-qwen"); strings.Contains(got, "\na\n") || strings.Contains(got, "sub") ||
				boxFile(t, box, p.QwenDir()+"/QWEN.md") != "HOME-OWN\n" {
				t.Errorf("the home's ~/.qwen held %q, want nothing of the run's instructions", got)
			}
		})
	}
}
