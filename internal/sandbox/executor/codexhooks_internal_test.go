package executor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tomltext"
)

// codexDeclared is the one hook of event that override, a `-c` of the app-server's, declares.
func codexDeclared(t *testing.T, override, event string) (matcher, command string, timeout, limit int) {
	t.Helper()
	type group struct {
		Matcher string
		Hooks   []struct {
			Type, Command string
			Timeout       int
			Limit         int `toml:"additionalContextLimit"`
		}
	}
	var declared struct{ Hooks map[string][]group }
	if err := tomltext.Decode(override, &declared); err != nil || strings.Contains(override, "\n") {
		t.Fatalf("the override is no line of Codex's settings (%v): %q", err, override)
	}
	of := declared.Hooks[event]
	if len(declared.Hooks) != 1 || len(of) != 1 || len(of[0].Hooks) != 1 || of[0].Hooks[0].Type != "command" {
		t.Fatalf("the override declares other than one command for %s: %s", event, override)
	}
	h := of[0].Hooks[0]
	return of[0].Matcher, h.Command, h.Timeout, h.Limit
}

// THE HOOK THAT HANDS A LATER CHECKOUT'S INSTRUCTIONS RUNS AFTER EVERY TOOL, and what it hands stays
// in front of the model whole: the note helper's codex-nested within its own time, its context past
// Codex's default bound of 2,500 tokens.
//
// Mutation: match one tool, or leave the context limit out.
func TestTheNestedHookRunsAfterEveryToolAndIsHandedOnWhole(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/w/a box's"}
	matcher, command, timeout, limit := codexDeclared(t, codexNestedHook(p), "PostToolUse")
	if matcher != ".*" || command != codexNestedCommand(p) || timeout != codexNestedTimeout || limit != codexProjectDocMaxBytes {
		t.Errorf("the hook matches %q, runs %q for %d s and hands on %d", matcher, command, timeout, limit)
	}
}

// A NEW THREAD WAITS FOR ITS HELPER, AND NO LONGER THAN THE HELPER TRIES: until it has joined, or
// is over, in whichever shell Codex runs a hook, and within the time Codex gives the hook. A session
// taken up again, whose helper joined before its turn, waits for nothing.
//
// Mutations, each red: wait for the mark alone; wait with no bound; match every start; hand the loop
// to Codex's shell as it stands.
func TestANewThreadWaitsForItsHelperNoLongerThanItTries(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir(), Box: "b"}
	matcher, command, timeout, _ := codexDeclared(t, codexJoinHook(p), "SessionStart")
	if matcher != "startup" || timeout <= secs(codexJoinWait) {
		t.Errorf("the hook matches %q and has %d s, want new sessions alone and more than its wait of %s", matcher, timeout, codexJoinWait)
	}
	if !strings.HasPrefix(command, "sh -c '") {
		t.Errorf("$SHELL, which may be fish, is handed more than one quoted word to give sh: %s", command)
	}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// ONE AFTER THE OTHER, over the same marks.
	for _, sh := range boxShellsHere(t) {
		// A SLEEP THAT TAKES NO TIME, counted: the bound is a number of looks. The third makes $MARK.
		bin := t.TempDir()
		slept := filepath.Join(bin, "slept")
		writeHostProgram(t, filepath.Join(bin, "sleep"), []byte("#!/bin/sh\necho x >> "+shellword.Quote(slept)+
			"\n[ -z \"$MARK\" ] || [ \"$(wc -l < "+shellword.Quote(slept)+")\" -lt 3 ] || : > \"$MARK\"\n"), 0o700)
		link(t, sh.argv[0], filepath.Join(bin, "sh"))
		waits := func(name, mark string, want int) {
			t.Helper()
			// Codex's own way: a command handed to the shell $SHELL names.
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", command)...) //nolint:gosec // the hook under test
			cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + p.Home, "MARK=" + mark}
			out, err := cmd.CombinedOutput()
			raw, _ := os.ReadFile(slept) //nolint:gosec // the case's own file
			if looks := strings.Count(string(raw), "x"); err != nil || len(out) > 0 || looks != want {
				t.Errorf("under %s, %s: it ended with %v after %d looks, saying %q; want %d and nothing", sh.name, name, err, looks, out, want)
			}
			for _, f := range []string{slept, mark} {
				if err := os.RemoveAll(f); err != nil {
					t.Fatal(err)
				}
			}
		}
		for name, mark := range map[string]string{"the helper has joined": p.CodexHelperJoined(),
			"the helper is lost": p.CodexHelperLost(), "the helper is over": p.CodexHelperEnded()} {
			if err := os.WriteFile(mark, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waits(name, mark, 0)
			if sh.name != "busybox" { // whose sleep is its own, as Ubuntu's prefers
				waits(name+" meanwhile", mark, 3)
			}
		}
		if sh.name != "busybox" {
			waits("no word of the helper", "", codexJoinLooks)
		}
	}
}

// WHAT HOOKS KEPT IN A TURN REACHES THE STREAM ONCE THAT TURN IS SAID TO BE OVER, once, whole lines of
// that turn alone, and the script knows from it whether the turn did its work: under every shell a box
// may run it in. It waits for the helper's word, which can come after the exec is over, no longer than
// the helper tries a server for, and not at all for one that is gone.
//
// Mutations, each red: read the file before the turn is over; print a line twice, or the word that
// ends a turn; take a person's note for the turn's own prompt; wait for a helper that is gone, or for
// one that never says.
func TestWhatHooksKeptReachesTheStreamOnceItsTurnIsOver(t *testing.T) {
	t.Parallel()
	line := func(kept string) string {
		return `{"type":"` + codexHookKeptEvent + `","kept":"` + kept + `","by":[]}` + "\n"
	}
	note, prompt, run := line(codexKeptNote), line(codexKeptPrompt), line(codexKeptRun)
	const lives, gone, none, over = "hpid=$$", `: & hpid=$!; wait "$hpid"`, "hpid=", "turn\n"
	forEachBoxShell(t, func(t *testing.T, sh shellHere) {
		for name, c := range map[string]struct {
			// helper sets the script's word of the helper; before is what that wrote as an exec
			// ended, and late what it writes at the script's first look for more, a turn each.
			helper       string
			before, late []string
			want         string
		}{
			"two turns": {lives, []string{"", ""}, []string{note + note + over, prompt + over},
				note + note + "done, 1 look(s)\n" + prompt + "stopped, 1 look(s)\n"},
			"nothing kept, then a stop": {lives, []string{over, ""}, []string{"", run + over},
				"done, 0 look(s)\n" + run + "stopped, 1 look(s)\n"},
			"one that never says so": {lives, []string{prompt}, []string{""},
				prompt + "stopped, " + strconv.Itoa(codexJoinLooks) + " look(s)\n"},
			"a helper that is gone": {gone, []string{note, ""}, []string{"", ""}, note + "done, 0 look(s)\ndone, 0 look(s)\n"},
			"no helper":             {none, []string{prompt + over}, []string{""}, "done, 0 look(s)\n"},
		} {
			dir := t.TempDir()
			// A SLEEP THAT TAKES NO TIME: each is one look, and the first brings what is late.
			script := goneFunction + "rr=" + shellword.Quote(dir) + " hr=1; " + c.helper + "\n" +
				`sleep() { looks=$((looks + 1)); printf '%s' "$late" >> "$rr/codex-hooks-kept"; late=; }` + "\n" + codexHooksKept
			for i, before := range c.before {
				script += "turned; kb=$tn; looks=0; late=" + shellword.Quote(c.late[i]) + "; printf '%s' " + shellword.Quote(before) +
					` >> "$rr/codex-hooks-kept"; if kept; then echo "stopped, $looks look(s)"; else echo "done, $looks look(s)"; fi` + "\n"
			}
			cmd := exec.CommandContext(t.Context(), sh.argv[0], append(slices.Clone(sh.argv[1:]), "-c", script)...) //nolint:gosec // the script under test
			out, err := cmd.Output()
			if err != nil || string(out) != c.want {
				t.Errorf("%s: the stream takes %q (%v), want %q", name, out, err, c.want)
			}
		}
	})
}

// A RUN'S RESULT SAYS WHAT A HOOK KEPT FROM ITS MODEL, AND NO MORE THAN IT COST: a brief that never
// reached it or a run that was stopped is no success, whatever Codex says of the turn, and no spend is
// missing where no request was made; a note that cut the agent's work is one until a later turn's
// agent answers; words of a hook are quoted; and a failure of the run's own keeps its words.
//
// Mutations, each red: read a stopped turn as done; mark the spend of one that asked nothing unknown, or
// of one that worked known; forget a cut where a later turn fails, or keep it past an answer; quote no words.
func TestARunsResultSaysWhatAHookKeptFromItsModel(t *testing.T) {
	t.Parallel()
	const started = `{"type":"thread.started","thread_id":"x"}`
	const done = `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`
	const ran = `{"type":"item.completed","item":{"id":"c","type":"command_execution","command":"ls","exit_code":0,"status":"completed"}}`
	kept := func(kind string, cut bool, said string) string {
		raw, _ := json.Marshal(map[string]any{"type": codexHookKeptEvent, "kept": kind, "cut": cut,
			"by": []codexHookSaid{{Hook: "UserPromptSubmit", File: "~/.codex/hooks.json", Said: said},
				{Hook: "UserPromptSubmit", File: "~/b.toml"}}})
		return string(raw)
	}
	answers := func(text string) string {
		return `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":` + strconv.Quote(text) + `}}`
	}
	const by = `the UserPromptSubmit hook of ~/.codex/hooks.json (it said "say \"no\"\nto it") ` +
		"and the UserPromptSubmit hook of ~/b.toml"
	const cut = "Codex ended the turn the note came into, before its agent finished; "
	said := "say \"no\"\nto it"
	further, furtherFailed := `{"type":"`+codexFurtherEvent+`"}`, `{"type":"`+codexFurtherFailedEvent+`"}`
	cutNote := kept(codexKeptNote, true, said)
	for name, c := range map[string]struct {
		lines       []string
		text, fails string
		note        string
		noLimit     bool
		gap         types.SpendGap
	}{
		"a brief kept": {lines: []string{started, done, kept(codexKeptPrompt, false, said)},
			fails: codexBriefKeptWords + by, noLimit: true},
		"a run stopped": {lines: []string{started, answers("A"), kept(codexKeptRun, false, said)},
			text: "A", fails: codexRunStoppedWords + by, noLimit: true},
		"a run stopped, its turn completed": {lines: []string{started, answers("A"), done, kept(codexKeptRun, false, said)},
			text: "A", fails: codexRunStoppedWords + by, noLimit: true, gap: types.SpendUnknown},
		"a run stopped at work, its turn completed": {lines: []string{started, ran, done, kept(codexKeptRun, false, said)},
			fails: codexRunStoppedWords + by, noLimit: true, gap: types.SpendUnknown},
		"a note kept": {lines: []string{started, answers("A"), done, kept(codexKeptNote, false, said)},
			text: "A", note: by, gap: types.SpendUnknown},
		"a note that cut": {lines: []string{started, answers("A"), done, cutNote},
			text: "A", note: cut + by, fails: codexNoteCutWords + by, noLimit: true, gap: types.SpendUnknown},
		"carried on": {lines: []string{started, answers("A"), done, cutNote, further, answers("B"), done},
			text: "B", note: cut + by, gap: types.SpendUnknown},
		"not carried on": {lines: []string{started, answers("A"), done, cutNote, further, furtherFailed},
			text: "A\n" + codexDeliveryFailedWords, note: cut + by, fails: codexNoteCutWords + by, noLimit: true,
			gap: types.SpendUnknown},
		"carried on, then failed": {lines: []string{started, answers("A"), done, cutNote, further, answers("B"), done, furtherFailed},
			text: "A\n" + codexDeliveryFailedWords, note: cut + by, fails: codexNoteCutWords + by, noLimit: true,
			gap: types.SpendUnknown},
		"a failure of its own": {lines: []string{started, `{"type":"turn.failed","error":{"message":"BROKE"}}`, cutNote},
			note: cut + by, fails: "BROKE"},
	} {
		d := &codexEvents{}
		res := decodeAll(d, []byte(strings.Join(c.lines, "\n")))
		if res.Success != (c.fails == "") || res.Error != c.fails || res.NoLimitExit != c.noLimit || res.Text != c.text {
			t.Errorf("%s: success %v, no limit %v, answering %q and saying %q; want %q and %q", name, res.Success, res.NoLimitExit,
				res.Text, res.Error, c.text, c.fails)
		}
		if note, _ := sandbox.BoundShells([]string{c.note}); strings.Join(res.NotesKept, "\n") != strings.Join(note, "\n") {
			t.Errorf("%s: the notes named are %q, want %q", name, res.NotesKept, note)
		}
		if gap, why := d.spendGap(); gap != c.gap {
			t.Errorf("%s: the spend's gap is %q (%q), want %q", name, gap, why, c.gap)
		}
	}
}
