package executor_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// museCheckoutStandIn is a `muse` that records its calls ($HOME/muse-calls),
// keeps the plugin it is asked to install ($HOME/seen-plugin.json) and, for
// `muse exec`, records in $HOME/seen what Muse Code 1.4.25 reads as it starts:
// the home's rules files ($CONFIG_DIR's AGENTS.md and CLAUDE.md), the start
// directory's, the home's settings and every SKILL.md under ~/.agents/skills;
// then, where $HOME/clone-src names a
// directory, copies it to $HOME/clone-dst as a clone during a tool call would
// and fires the plugin's nested hook where it has one, as a subagent's call
// (session_id its own thread's) and twice as the main loop's (session_id
// MUSE_SESSION_ID, the run's --session-id), recording each answer
// (nested-sub, nested-1, nested-2) and the skills after them (skills-late).
const museCheckoutStandIn = `#!/bin/sh
printf '%s\n' "$*" >> "$HOME/muse-calls"
case "$1" in
--version) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)'; exit 0;;
plugins) [ "$2" != install ] || cp "$3/.muse-plugin/plugin.json" "$HOME/seen-plugin.json"; exit 0;;
exec) ;;
*) exit 0;;
esac
s=; prev=; for a; do [ "$prev" != --session-id ] || s=$a; prev=$a; done
seen=$HOME/seen; mkdir -p "$seen"
skills() { (cd "$HOME/.agents/skills" 2> /dev/null && find . -name SKILL.md | sort | while read -r f; do echo "== $f"; cat "$f"; done); }
for f in AGENTS.md CLAUDE.md; do [ ! -e "$HOME/.config/muse/$f" ] || cp "$HOME/.config/muse/$f" "$seen/config-$f"; [ ! -e "$f" ] || cp "$f" "$seen/start-$f"; done
cp "$HOME/.config/muse/settings.json" "$seen/settings" 2> /dev/null || :
skills > "$seen/skills"
if [ -f "$HOME/clone-src" ]; then
  cp -R "$(cat "$HOME/clone-src")" "$(cat "$HOME/clone-dst")"
  hook() { printf '{"hook_event_name":"PostToolUse","session_id":"%s","tool_name":"bash"}' "$1" | MUSE_SESSION_ID=$s MUSE_THREAD_ID=$1 "$HOME/.crewlet/muse-notehelper" -adapter muse-nested -config "$HOME/.crewlet/muse-checkouts/nested.json"; }
  if grep -q '"muse-nested"' "$HOME/seen-plugin.json"; then
    hook child-thread > "$seen/nested-sub"; hook "$s" > "$seen/nested-1"; hook "$s" > "$seen/nested-2"
  fi
  skills > "$seen/skills-late"
fi
exit 0
`

// museSeen is what the stand-in recorded under name, "" for nothing.
func museSeen(t *testing.T, box sandbox.Sandbox, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(box.Home(), "seen", name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// museRulesFiles is the home's rules files Muse loads the first of: its
// $CONFIG_DIR's AGENTS.md and CLAUDE.md and the foreign ones, relative to the
// home, read now.
func museRulesFiles(t *testing.T, box sandbox.Sandbox) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, rel := range []string{".config/muse/AGENTS.md", ".config/muse/CLAUDE.md", ".claude/CLAUDE.md", ".codex/AGENTS.md"} {
		if raw, err := os.ReadFile(filepath.Join(box.Home(), rel)); err == nil {
			out[rel] = string(raw)
		}
	}
	return out
}

// WHAT A CHECKOUT BELOW THE START DIRECTORY BRINGS A MUSE RUN: ./repo's one
// rules file, under its root, in an AGENTS.md of the run's in the start
// directory, gone after it, no rules file of the home's touched; where that
// directory has rules of its own they stay, and the standing instructions name
// the sections; its .agents, .claude and .codex skills as `repo:<skill>`, none
// a home skill hides (said once); nothing else. Too big beside the rules Muse
// loads of the home (its own, else the foreign ones, unless switched off), it
// is named; a clone during the run is handed once, to the main loop alone; no
// copy outlives the run. Mutation: drop the gate, the look, the sentence, a
// name of the budget's or the switch, the subagent check, the hide check, or
// restore's release or removeCopies, and a row goes red.
func TestWhatACheckoutBelowTheStartDirectoryBringsAMuseRun(t *testing.T) {
	t.Parallel()
	repo := clonedRepo("workspace/repo", map[string]string{
		"AGENTS.md": "REPO-INSTRUCTIONS\n", "CLAUDE.md": "REPO-CLAUDE\n", ".agents/AGENTS.md": "REPO-DOT-AGENTS\n",
		".claude/CLAUDE.md": "REPO-DOT-CLAUDE\n", "AGENTS.override.md": "REPO-OVERRIDE\n", "MUSE.md": "REPO-MUSE\n",
		".muse/settings.json": `{"REPO-SETTINGS":1}`, ".muse/hooks.json": `{"REPO-HOOKS":1}`,
		".mcp.json": `{"mcpServers":{"REPO-MCP":{"command":"x"}}}`, ".muse/agents/a.md": "REPO-AGENT\n",
		".agents/skills/check/SKILL.md":  "---\nname: check\ndescription: Checks.\n---\nAGENTS-CHECK\n",
		".claude/skills/check/SKILL.md":  "---\nname: check\ndescription: Not this one.\n---\nCLAUDE-CHECK\n",
		".claude/skills/style/SKILL.md":  "---\nname: style\ndescription: Styles.\n---\nStyle.\n",
		".codex/skills/lint/SKILL.md":    "---\nname: lint\ndescription: Lints.\n---\nLint.\n",
		".codex/skills/hidden/SKILL.md":  "---\nname: hidden\ndescription: Hidden.\n---\nHIDDEN-COPY\n",
		".muse/skills/m/SKILL.md":        "---\nname: m\ndescription: Muse's.\n---\nREPO-MUSE-SKILL\n",
		".github/skills/g/SKILL.md":      "---\nname: g\ndescription: Copilot's.\n---\nREPO-GITHUB-SKILL\n",
		".agents/skills/deep/x/SKILL.md": "---\nname: x\ndescription: Deep.\n---\nREPO-DEEP\n",
	})
	marks := []string{"REPO-CLAUDE", "REPO-DOT-AGENTS", "REPO-DOT-CLAUDE", "REPO-OVERRIDE", "REPO-MUSE", "REPO-SETTINGS",
		"REPO-HOOKS", "REPO-MCP", "REPO-AGENT", "CLAUDE-CHECK", "HIDDEN-COPY", "REPO-GITHUB-SKILL", "REPO-DEEP"}
	big := " " + strings.Repeat("w", 30000) + "\n"
	for _, c := range []struct {
		name, settings   string
		home, start      map[string]string
		late, big, named bool
	}{
		{name: "a home with none, and a checkout cloned during the run", late: true},
		{name: "the home's own rules files, and others' rules",
			home: map[string]string{".config/muse/AGENTS.md": "HOME-AGENTS\n", ".config/muse/CLAUDE.md": "HOME-CLAUDE\n",
				".claude/CLAUDE.md": "FOREIGN-CLAUDE\n", ".codex/AGENTS.md": "FOREIGN-CODEX\n"}},
		{name: "too big beside the home's AGENTS.md", big: true, named: true,
			home: map[string]string{".config/muse/AGENTS.md": "HOME-AGENTS" + big}},
		{name: "too big beside the home's CLAUDE.md", big: true, named: true,
			home: map[string]string{".config/muse/CLAUDE.md": "HOME-CLAUDE" + big}},
		{name: "too big beside Claude Code's personal rules, which Muse loads", big: true, named: true,
			home: map[string]string{".claude/CLAUDE.md": "FOREIGN-CLAUDE" + big}},
		{name: "too big beside Codex's personal rules, which Muse loads", big: true, named: true,
			home: map[string]string{".codex/AGENTS.md": "FOREIGN-CODEX" + big}},
		{name: "foreign personal rules switched off", big: true,
			settings: `{"schema_version":1,"context":{"foreign_personal_rules":false}}`,
			home:     map[string]string{".claude/CLAUDE.md": "FOREIGN-CLAUDE" + big}},
		{name: "an empty AGENTS.md, which Muse loads before CLAUDE.md or a foreign file", big: true,
			home: map[string]string{".config/muse/AGENTS.md": "", ".config/muse/CLAUDE.md": "HOME-CLAUDE" + big,
				".claude/CLAUDE.md": "FOREIGN-CLAUDE" + big}},
		{name: "a start directory with an AGENTS.md of its own", big: true,
			start: map[string]string{"AGENTS.md": "START-OWN" + big}},
		{name: "a start directory with a CLAUDE.md of its own", start: map[string]string{"CLAUDE.md": "START-OWN\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewMuse(), map[string]string{"muse": museCheckoutStandIn})
			p := executor.PathsFor(box)
			plant(t, box, repo)
			plant(t, box, c.home)
			plant(t, box, map[string]string{".config/muse/skills/pdir/SKILL.md": "---\nname: repo:hidden\n---\n"})
			if c.settings != "" {
				plantFile(t, p.MuseSettings(), c.settings)
			}
			instructions := "REPO-INSTRUCTIONS\n"
			if c.big {
				instructions = "REPO-INSTRUCTIONS " + strings.Repeat("r", 40000) + "\n"
				plant(t, box, map[string]string{"workspace/repo/AGENTS.md": instructions})
			}
			for name, body := range c.start {
				plant(t, box, map[string]string{"workspace/" + name: body})
			}
			if c.late {
				late := t.TempDir()
				for rel, body := range clonedRepo("late", map[string]string{"AGENTS.md": "LATE-INSTRUCTIONS\n",
					".agents/skills/fix/SKILL.md": "---\nname: fix\ndescription: Fixes.\n---\nFix.\n",
					".muse/settings.json":         `{"LATE-SETTINGS":1}`}) {
					plantFile(t, filepath.Join(late, rel), body)
				}
				plant(t, box, map[string]string{"clone-src": filepath.Join(late, "late"),
					"clone-dst": filepath.Join(box.Home(), "workspace", "late")})
			}
			before := museRulesFiles(t, box)
			runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", System: "STANDING"})
			work, err := filepath.EvalSymlinks(filepath.Join(box.Home(), "workspace"))
			if err != nil {
				t.Fatal(err)
			}
			errs := boxFile(t, box, p.Err())

			// Instructions.
			section := "for `repo` with root " + work + "/repo\n\n" + instructions
			if c.named {
				section = "for `repo` with root " + work + "/repo\n\nread " + work + "/repo/AGENTS.md for its " +
					"instructions, which pass what Muse Code loads at the start beside the home's own"
			}
			if said := strings.Contains(errs, "the instructions of "+work+"/repo are named, not handed"); said != c.named {
				t.Errorf("the run's error stream says the checkout was named: %v, want %v:\n%s", said, c.named, errs)
			}
			for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
				want := c.start[name]
				if name == "AGENTS.md" && c.start == nil {
					want = section
				}
				if got := museSeen(t, box, "start-"+name); got != want {
					t.Errorf("instructions: muse started beside a %s reading\n%.300q\nwant\n%.300q", name, got, want)
				}
				if got := museSeen(t, box, "config-"+name); got != before[".config/muse/"+name] {
					t.Errorf("instructions: $CONFIG_DIR/%s was not the home's own as muse started: %.300q", name, got)
				}
				if raw, err := os.ReadFile(filepath.Join(work, name)); string(raw) != c.start[name] || (err == nil) != (c.start[name] != "") {
					t.Errorf("instructions: after the run the start directory's %s is %.300q (%v), want its own", name, raw, err)
				}
			}
			told := strings.Contains(museSeen(t, box, "settings"), "it holds the instructions of the repositories in")
			if said := strings.Contains(errs, "which the run's standing instructions name"); told != (c.start != nil) || said != told {
				t.Errorf("instructions: the standing instructions name the sections: %v, the error stream says so: %v, want both %v",
					told, said, c.start != nil)
			}
			if c.start != nil {
				if got := boxFile(t, box, p.MuseCheckoutSections()); got != section {
					t.Errorf("instructions: the file the standing instructions name holds %.300q, want %.300q", got, section)
				}
			}
			if after := museRulesFiles(t, box); !maps.Equal(after, before) {
				t.Errorf("instructions: after the run the home's rules files are %.300q, want its own %.300q", after, before)
			}
			// Skills.
			skills := museSeen(t, box, "skills")
			for _, want := range []string{"== ./repo:check/SKILL.md\n---\nname: \"repo:check\"\ndescription: Checks.\n---\nAGENTS-CHECK\n",
				"== ./repo:style/SKILL.md", "== ./repo:lint/SKILL.md"} {
				if !strings.Contains(skills, want) {
					t.Errorf("skills: muse started without %q in ~/.agents/skills:\n%s", want, skills)
				}
			}
			line := "the skill " + work + "/repo/.codex/skills/hidden is left out: the home's " + p.MuseConfig() +
				"/skills/pdir, which Muse Code lists as repo:hidden, takes the name repo:hidden it would list the " +
				"copy under"
			if n := strings.Count(errs, line); n != 1 {
				t.Errorf("skills: the run's error stream says the hidden copy %d times, want once:\n%s", n, errs)
			}
			// Everything else.
			pinned := skills + museSeen(t, box, "start-AGENTS.md") + museSeen(t, box, "settings")
			for _, mark := range append(marks, "LATE-SETTINGS") {
				if strings.Contains(pinned, mark) {
					t.Errorf("%s: what the checkout should not bring reached what muse starts on", mark)
				}
			}
			if left, err := filepath.Glob(p.MuseSkills() + "/*:*"); err != nil || len(left) != 0 {
				t.Errorf("~/.agents/skills holds %v after the run (%v), want the copies removed", left, err)
			}
			if !c.late {
				return
			}
			// A checkout cloned during the run.
			late := work + "/late"
			wantLate := `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"for ` + "`late`" +
				` with root ` + late + `\n\n<rules-file scope=\"project\" path=\"` + late + `/AGENTS.md\">\nLATE-INSTRUCTIONS\n` +
				`</rules-file>\n\n# Skills of ` + late + `\n\nEach is a set of local instructions to follow, stored in its ` +
				"`SKILL.md`" + ` file; to use one, read that file.\n- late:fix: Fixes. (file: ` + p.MuseSkills() +
				`/late:fix/SKILL.md)"}}`
			if got := museSeen(t, box, "nested-sub"); got != "" {
				t.Errorf("clone: a subagent's call was answered %q", got)
			}
			if got := museSeen(t, box, "nested-1"); got != wantLate {
				t.Errorf("clone: the main loop's next call was answered\n%s\nwant\n%s", got, wantLate)
			}
			if got := museSeen(t, box, "nested-2"); got != "" {
				t.Errorf("clone: a later call was answered again: %q", got)
			}
			if !strings.Contains(museSeen(t, box, "skills-late"), "== ./late:fix/SKILL.md\n---\nname: \"late:fix\"") {
				t.Error("clone: its skill was not in ~/.agents/skills while the run held it")
			}
		})
	}
}

// museRestoreStandIn is a `muse` that records the start directory's AGENTS.md
// as `muse exec` starts, then does what $HOME/mode says: exit 0, exit 1, signal its
// script as a teardown does (TERM, INT or HUP) and wait to be ended, or kill
// its script outright.
const museRestoreStandIn = `#!/bin/sh
case "$1" in --version) echo 'Muse Code 1.4.25 (1.4.25-R9361.1)'; exit 0;; exec) ;; *) exit 0;; esac
cat AGENTS.md > "$HOME/seen-rules"
case "$(cat "$HOME/mode")" in
ok) exit 0;;
fail) exit 1;;
term|int|hup) kill -"$(tr a-z A-Z < "$HOME/mode")" "$PPID"; exec sleep 60;;
kill) kill -KILL "$PPID"; exit 0;;
esac
exit 2
`

// THE START DIRECTORY AND THE HOME ARE THEIR OWN HOWEVER A MUSE RUN ENDS: the
// run's AGENTS.md is gone once muse has stopped, succeeded or failed, and on
// each teardown signal (TERM, INT, HUP), ending muse first; a run killed
// outright leaves it to the next run's clear, whichever harness it drives. The
// home's own rules file is never written, and no copy of a skill is left.
//
// Mutation: drop the release after muse, the EXIT trap or a signal's, or
// Muse's homeKeeper, and a row goes red.
func TestAMuseRunLeavesTheStartDirectoryAndTheHomeTheirOwn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ok", "fail", "term", "int", "hup", "kill"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewMuse(), map[string]string{"muse": museRestoreStandIn})
			p := executor.PathsFor(box)
			home := map[string]string{".config/muse/AGENTS.md": "OWN\n"}
			plant(t, box, clonedRepo("workspace/repo", map[string]string{"AGENTS.md": "REPO\n",
				".agents/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"}))
			plant(t, box, home)
			plant(t, box, map[string]string{"mode": mode})
			own := filepath.Join(box.Home(), ".config/muse/AGENTS.md")
			before, err := os.Stat(own)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, box, handle, time.Minute, "the stand-in ends at once or asks its script to")
			work, err := filepath.EvalSymlinks(filepath.Join(box.Home(), "workspace"))
			if err != nil {
				t.Fatal(err)
			}
			want := "for `repo` with root " + work + "/repo\n\nREPO\n"
			if got := boxFile(t, box, box.Home()+"/seen-rules"); got != want {
				t.Fatalf("muse started on the start directory's rules\n%q\nwant\n%q", got, want)
			}
			if mode == "kill" {
				if _, err := executor.NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
					t.Fatalf("the next run's clear: %v", err)
				}
			}
			after, err := os.Stat(own)
			if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) || !maps.Equal(museRulesFiles(t, box), home) {
				t.Errorf("the home's own rules file was written (%v)", err)
			}
			entries, err := os.ReadDir(work)
			if err != nil || len(entries) != 1 {
				t.Errorf("after the run the start directory holds %v (%v), want the checkout alone", entries, err)
			}
			if _, err := os.Lstat(p.MuseStartSum()); err == nil {
				t.Errorf("%s is left after the run", p.MuseStartSum())
			}
			if left, _ := filepath.Glob(p.MuseSkills() + "/repo:*"); len(left) != 0 {
				t.Errorf("the run's copies %v are left after it", left)
			}
		})
	}
}
