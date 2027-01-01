package executor_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenHookBlocked is how a Qwen run that a person's UserPromptSubmit hook
// blocked ends: what the hook said, and the hook by its name and settings,
// whose file follows (qwenHookFile).
func qwenHookBlocked(says string) string {
	return "a UserPromptSubmit hook blocked it (" + says + `); the hook "command #1" of its user settings, `
}

// qwenHookFile is the home's settings file, as a hook's block names it.
const qwenHookFile = "/.qwen/settings.json"

// qwenHookHows is each way 0.28.4 told a hook's block, by the stand-in's
// blockHow, and what the hook said: one that blocks the prompt, its end's
// outcome `blocked`, and one that stops it (`continue: false`), its end's
// outcome `success` (hook-blocked and hook-stopped.updates.jsonl).
var qwenHookHows = map[string]string{"block": "probe hook blocked BLOCKME", "stop": "probe hook stopped STOPME"}

// A QWEN RUN WHOSE BRIEF A HOOK BLOCKED ENDS FAILED, NAMING THE HOOK: Qwen Code
// keeps the brief from the model and ends its turn end_turn, which alone
// would read as a run that did its work; a hook that stops the brief tells
// it in the same words, its own end a success.
//
// Mutations: read no hook's block, or read it off the hook's outcome alone:
// red.
func TestAQwenRunWhoseBriefAHookBlockedEndsFailedNamingIt(t *testing.T) {
	t.Parallel()
	for how, says := range qwenHookHows {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			_, stream, code := qwenLeft(t, map[string]any{"blockBrief": true, "blockHow": how, "asks": []map[string]any{{"tasks": []any{}}}})
			res := executor.QwenCode{}.Parse(stream)
			if code != 1 || res.Success || !strings.Contains(res.Error, "Qwen Code kept the run's brief from the model: "+qwenHookBlocked(says)) ||
				!strings.Contains(res.Error, qwenHookFile+"; such a hook") {
				t.Errorf("exit %d, success %v (%s); want the run failed naming the hook that kept its brief", code, res.Success, res.Error)
			}
		})
	}
}

// A HOOK THAT BLOCKED A QWEN RUN'S BRIEF IS NAMED BY WHERE IT STANDS: a hook one run leaves fails each later run of its
// seat until a person deletes it. Of an extension's Qwen Code says no more than that, so each with such a hook is named.
//
// Mutations, each red: name the start directory's or an extension's as Qwen Code does; name an extension with a hook of
// another event or a file of another kind, or none installed for a directory or linked; read its manifest, the files at
// its root or those in hooks/ no more, or the events of none but a file with them under hooks; name the first of two.
func TestAHookThatBlockedAQwenRunsBriefIsNamedByWhereItStands(t *testing.T) {
	t.Parallel()
	const on = `"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "exit 2"}]}]`
	for name, tc := range map[string]struct {
		source string            // "extensions" where unset
		files  map[string]string // below the run's directory, <dir>, whose qwen-home is Qwen Code's
		of     string
	}{
		"of the directory it starts in": {source: "project", of: "its project settings, in <dir>/work/.qwen"},
		"of a managed policy":           {source: "system", of: "its system settings"},
		"its hooks' file": {files: map[string]string{"qwen-home/extensions/guard/hooks/hooks.json": `{"hooks": {` + on + `}}`,
			"qwen-home/extensions/other/hooks/hooks.json": `{"hooks": {"Stop": []}}`, "qwen-home/extensions/other/notes.md": `{` + on + `}`},
			of: "its extension <dir>/qwen-home/extensions/guard"},
		"its manifest": {files: map[string]string{"qwen-home/extensions/guard/qwen-extension.json": `{"name": "guard", "hooks": {` + on + `}}`},
			of: "its extension <dir>/qwen-home/extensions/guard"},
		"a file at its root": {files: map[string]string{"qwen-home/extensions/guard/hooks.json": `{` + on + `}`},
			of: "its extension <dir>/qwen-home/extensions/guard"},
		"one for a directory": {files: map[string]string{"qwen-home/extension-versions/guard/1.0.0/hooks/hooks.json": `{` + on + `}`},
			of: "its extension <dir>/qwen-home/extension-versions/guard/1.0.0"},
		"a linked one": {files: map[string]string{"made/hooks/hooks.json": `{` + on + `}`,
			"qwen-home/extensions/guard/.qwen-extension-install.json": `{"type": "link", "source": "<dir>/made"}`},
			of: "its extension <dir>/qwen-home/extensions/guard"},
		"two": {files: map[string]string{"qwen-home/extensions/a/hooks/hooks.json": `{` + on + `}`,
			"qwen-home/extensions/b/hooks/hooks.json": `{` + on + `}`},
			of: "one of its extensions, <dir>/qwen-home/extensions/a or <dir>/qwen-home/extensions/b"},
		"none that says so": {of: "one of its extensions"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{}
			for rel, content := range tc.files {
				files[rel] = strings.ReplaceAll(content, "<dir>", dir)
			}
			raw, _ := json.Marshal(map[string]any{"blockBrief": true, "blockSource": cmp.Or(tc.source, "extensions"),
				"asks": []map[string]any{{"tasks": []any{}}}})
			run := startQwenHelperIn(t, dir, "new", nil, files, "", "acp-note.jsonl", nil, "QWEN_FAKE_BACKGROUND="+string(raw))
			stream, _ := io.ReadAll(run.stdout)
			_ = run.cmd.Wait()
			want := `; the hook "command #1" of ` + strings.ReplaceAll(tc.of, "<dir>", dir) + "; such a hook"
			if res := (executor.QwenCode{}).Parse(stream); res.Success || !strings.Contains(res.Error, want) {
				t.Errorf("success %v, %q; want the run failed with %q", res.Success, res.Error, want)
			}
		})
	}
}

// A HELD QWEN RUN WHOSE NOTE A HOOK BLOCKED ENDS FAILED, NAMING THE HOOK: the
// hook's word before the note's turn is not the note in front of the agent,
// nor is a sub-agent's request starting as the hook runs or ending as Qwen
// Code takes its time to say why, and the note blocked is never heard; the
// run ends once the note's prompt is answered, after Qwen Code says why,
// rather than wait on a note that cannot go in, whether the hook blocked the
// note or stopped it.
//
// Mutations: count the hook's word or the sub-agent's request as the note
// delivered, read no hook's block or only off the hook's outcome, or end
// before the prompt's answer: red.
func TestAHeldQwenRunWhoseNoteAHookBlockedEndsFailedNamingIt(t *testing.T) {
	t.Parallel()
	for how, says := range qwenHookHows {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			stream, code, _, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "blockPrompt": "HOLD-NOTE-1",
				"blockHow": how, "blockSaysMs": 500, "asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}},
				60_000, `{"do":"say","say":"HOLD-NOTE-1","said":1}`)
			for _, h := range heard {
				if h["delivered"] != nil {
					t.Errorf("the hold client heard %v: a note a hook blocked counted as delivered", h)
				}
			}
			res := executor.QwenCode{}.Parse(stream)
			want := "Qwen Code kept the engine's note 1 on the work the run left running from the model: " + qwenHookBlocked(says)
			if code != 1 || res.Success || !strings.Contains(res.Error, want) {
				t.Errorf("exit %d, success %v (%s); want the run failed naming the hook that kept the note", code, res.Success, res.Error)
			}
		})
	}
}

// A HELD QWEN RUN TAKES NO NOTE ONCE A HOOK KEPT ONE OF THE ENGINE'S: the run
// ends, so a note the engine says as it does is not given, nor sent.
//
// Mutation: give a note said once the hook kept the first: red.
func TestAHeldQwenRunTakesNoNoteOnceAHookKeptOne(t *testing.T) {
	t.Parallel()
	_, code, saw, _, heard := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "blockPrompt": "HOLD-NOTE-1",
		"usageSlowMs": 1500, "asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `{"do":"say","say":"HOLD-NOTE-2","said":2}`)
	for _, s := range saw {
		if s["prompt"] == "HOLD-NOTE-2" {
			t.Errorf("the note said after the block was sent: %v", s)
		}
	}
	refused := 0
	for _, h := range heard {
		if h["given"] == false {
			refused++
		}
	}
	if code != 1 || refused != 1 {
		t.Errorf("exit %d: the hold client heard %v, want the second note not given and the run failed", code, heard)
	}
}

// A PERSON'S QWEN NOTE A HOOK KEEPS IS NAMED, AND THE RUN GOES ON: the hook is
// the person's own, so a note taken at rest that it stops (its end a success)
// fails nothing. The run names the note not delivered, by the hook, its
// settings and what it said, lists its inbox id as kept in the box's record
// of the run's start, and never confirms it read, though Qwen Code records it
// and answers the engine's note after it.
//
// Mutations: end the run on a person's note's block, confirm the kept note, or
// write no kept line: red.
func TestAPersonsQwenNoteAHookKeepsIsNamedAndTheRunGoesOn(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	bridge := newQwenBridge(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true})
	helper, log := executor.HoldHelper(t, `working {"do":"hold"}`, `{"do":"say","say":"HOLD-NOTE-1","said":1}`,
		`@1 {"do":"end","why":"the engine ended it"}`)
	bridge.asked = log
	raw, _ := json.Marshal(map[string]any{"launched": []string{"c1"}, "noDrain": true, "blockPrompt": text, "blockHow": "stop",
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}})
	hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
		"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
	start := filepath.Join(t.TempDir(), "qwen-run-start")
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50, "kept": start},
		"QWEN_FAKE_BACKGROUND="+string(raw))
	stream, _ := io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	said := 0
	for _, s := range run.standinSaw(t) {
		if s["prompt"] == "HOLD-NOTE-1" {
			said++
		}
	}
	res := executor.QwenCode{}.Parse(stream)
	if code := run.cmd.ProcessState.ExitCode(); code != 0 || !res.Success || said != 1 {
		t.Fatalf("exit %d, success %v (%s), the engine's note said %d times; want the run gone on to it and ended well",
			code, res.Success, res.Error, said)
	}
	want := `the hook "command #1" of its user settings, `
	if len(res.NotesKept) != 1 || !strings.HasPrefix(res.NotesKept[0], want) ||
		!strings.HasSuffix(res.NotesKept[0], qwenHookFile+`; it said "probe hook stopped STOPME"`) {
		t.Errorf("the run names %q kept, want the hook, its settings and what it said, quoted", res.NotesKept)
	}
	if got := bridge.read(); len(got) != 0 {
		t.Errorf("the notes confirmed read are %v, want none", got)
	}
	if kept, err := os.ReadFile(start); err != nil || string(kept) != "kept qwen_1\n" {
		t.Errorf("the run's start record holds %q (%v), want the note's inbox id kept", kept, err)
	}
}

// qwenKeptRun runs a held Qwen run whose person's note, note, a hook of the
// person's own keeps, as background has the stand-in tell it, the hold
// client answering words: its stream's result, its exit status, and what the
// box's record of the run's start lists past it.
func qwenKeptRun(t *testing.T, note qwenNote, background map[string]any, env []string, words ...string) (
	res sandbox.Result, code int, kept string) {
	t.Helper()
	stream, code, kept := qwenKeptStream(t, note, background, env, words...)
	return executor.QwenCode{}.Parse(stream), code, kept
}

// qwenKeptStream is qwenKeptRun's run, its stream unparsed.
func qwenKeptStream(t *testing.T, note qwenNote, background map[string]any, env []string, words ...string) (
	stream []byte, code int, kept string) {
	t.Helper()
	return qwenKeptNotesStream(t, []qwenNote{note}, background, env, words...)
}

// qwenKeptNotesStream is qwenKeptStream's run with the person's notes notes.
func qwenKeptNotesStream(t *testing.T, notes []qwenNote, background map[string]any, env []string, words ...string) (
	stream []byte, code int, kept string) {
	t.Helper()
	bridge := newQwenBridge(t, notes...)
	helper, log := executor.HoldHelper(t, words...)
	bridge.asked = log
	raw, _ := json.Marshal(background)
	hold := map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
		"tries": filepath.Join(t.TempDir(), "tries"), "unheardMs": 60_000}
	start := filepath.Join(t.TempDir(), "qwen-run-start")
	run := startQwenHelper(t, bridge.steer(), "acp-note.jsonl", map[string]any{"hold": hold, "turnCap": 50, "kept": start},
		append([]string{"QWEN_FAKE_BACKGROUND=" + string(raw)}, env...)...)
	stream, _ = io.ReadAll(run.stdout)
	_ = run.cmd.Wait()
	record, _ := os.ReadFile(start)
	return stream, run.cmd.ProcessState.ExitCode(), string(record)
}

// A PERSON'S QWEN NOTE A HOOK KEEPS LEAVES THE ANSWER AS IT WAS: a note going
// in starts the answer over, as its reply would, so one a hook keeps gives
// back the answer before it, and Qwen Code's notice of the block is neither
// answer nor transcript, whether the note was taken at rest as a prompt of
// its own or drained into the brief's turn, which the block ends there
// (hook-blocked.updates.jsonl is such a drained block, recorded on 0.28.4).
// The drained one's run had said nothing, so its answer is what the turn on
// the sub-agent the engine's end stopped says (CANCEL-HEARD).
//
// Mutations: give no answer back, or keep the notice: red.
func TestAPersonsQwenNoteAHookKeepsLeavesTheAnswerAsItWas(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	agent := []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}
	end := `{"do":"end","why":"the engine ended it"}`
	for _, c := range []struct {
		name       string
		note       qwenNote
		background map[string]any
		env        []string
		words      []string
		answer     string
	}{
		{"taken at rest", qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true},
			map[string]any{"launched": []string{"c1"}, "noDrain": true, "blockPrompt": text, "asks": agent}, nil,
			[]string{`{"do":"hold"}`, `working {"do":"hold"}`, end}, "Final answer."},
		{"drained into the brief's turn", qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text},
			map[string]any{"launched": []string{"c1"}, "blockDrain": true, "asks": agent}, []string{"QWEN_FAKE_AWAIT_NOTES=1"},
			[]string{end}, "CANCEL-HEARD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res, code, kept := qwenKeptRun(t, c.note, c.background, c.env, c.words...)
			if code != 0 || res.Text != c.answer || len(res.NotesKept) != 1 || kept != "kept qwen_1\n" {
				t.Errorf("exit %d: the run answers %q, names %q kept, and its start record lists %q; want %q, the note named kept and listed",
					code, res.Text, res.NotesKept, kept, c.answer)
			}
			if strings.Contains(res.Text+res.Transcript, "UserPromptSubmit blocked") {
				t.Errorf("Qwen Code's notice of the block is in the answer or the transcript:\n%s\n%s", res.Text, res.Transcript)
			}
		})
	}
}

// A QWEN RUN WHOSE TURN A KEPT NOTE CUT IS NO SUCCESS UNLESS A TURN CARRIED ON:
// a person's note drained into the brief's turn, which the hook keeping it
// ends there, stops the brief's work part-way, as in a person's own session.
// The run fails saying so where no reply of the main agent's followed before
// the engine's end: none at all, or only the turn telling of a sub-agent that
// end stopped, which is teardown. It succeeds where the engine's note's turn
// replied, past that end too, or a sub-agent's own end was told in a turn: its report names the
// cut either way, first, so a hook's long name cut short in the report leaves
// it, and a note taken at rest, a turn of its own, cuts nothing.
//
// Mutations: read no cut, name it last, let no later reply carry the work on,
// count every reply past the engine's end, or none, or none to a sub-agent's notice: red.
func TestAQwenRunWhoseTurnAKeptNoteCutIsNoSuccessUnlessATurnCarriedOn(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	const cut = "Qwen Code ended the brief's turn the note came into, before its agent finished; the hook "
	agent := []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}
	end := `{"do":"end","why":"the engine ended it"}`
	for _, c := range []struct {
		name       string
		background map[string]any
		words      []string
		success    bool
	}{
		{"nothing after", map[string]any{"blockDrain": true, "blockName": strings.Repeat("a long unnamed command hook ", 10),
			"asks": []map[string]any{{"tasks": []any{}}}}, nil, false},
		{"the engine's end stopping a sub-agent", map[string]any{"launched": []string{"c1"}, "blockDrain": true, "asks": agent},
			[]string{end}, false},
		{"the engine's note after", map[string]any{"launched": []string{"c1"}, "blockDrain": true, "asks": agent},
			[]string{`{"do":"say","say":"HOLD-NOTE-1","said":1}`, "@1 " + end}, true},
		{"the engine's note under way as it ended the run", map[string]any{"launched": []string{"c1"}, "blockDrain": true, "asks": agent,
			"slowMs": 2000, "cancelQuiet": true}, []string{`{"do":"say","say":"HOLD-NOTE-1","said":1}`, "working " + end}, true},
		{"a sub-agent's own end told after", map[string]any{"launched": []string{"c1"}, "blockDrain": true,
			"asks": []map[string]any{agent[0], {"tasks": []any{qwenTask("agent", "c1", "completed")},
				"turns": []map[string]any{{"toolUseId": "c1", "text": "c1 found it.", "reason": "end_turn"}}}, {"tasks": []any{}}}},
			nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res, code, _ := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text}, c.background,
				[]string{"QWEN_FAKE_AWAIT_NOTES=1"}, c.words...)
			if code != 0 || res.Success != c.success || len(res.NotesKept) != 1 || !strings.HasPrefix(res.NotesKept[0], cut) {
				t.Errorf("exit %d, success %v (%s), the run names %q kept; want success %v and the cut named",
					code, res.Success, res.Error, res.NotesKept, c.success)
			}
			if !c.success && !strings.Contains(res.Error, "no turn of the agent's carried on the work it stopped: "+cut) {
				t.Errorf("the run's error is %q, want the cut named", res.Error)
			}
		})
	}
	res, _, _ := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true},
		map[string]any{"launched": []string{"c1"}, "noDrain": true, "blockPrompt": text, "asks": agent}, nil,
		`{"do":"hold"}`, `working {"do":"hold"}`, end)
	if !res.Success || len(res.NotesKept) != 1 || strings.HasPrefix(res.NotesKept[0], cut) {
		t.Errorf("success %v (%s), the run names %q kept; want a note taken at rest to cut nothing", res.Success, res.Error, res.NotesKept)
	}
}

// A KEPT QWEN NOTE CROSSES NO FIRE, AND A FIRE NEVER HIDES ITS BLOCK: a
// prompt a hook keeps starts no request, and Qwen Code starts a fire queued
// behind it before answering it, a turn of its own, so the note crosses no
// fire (TestAQwenPromptAnsweredWithNoRequestCrossesNoFire); and a fire's
// prompt between the hook's end and Qwen Code's notice of the block leaves
// the block read.
//
// Mutation: forget the hook's end at any update of a turn's: red.
func TestAKeptQwenNoteCrossesNoFireAndAFireNeverHidesItsBlock(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	agent := []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}
	for name, fold := range map[string]map[string]any{
		"a fire after the notice":  {"prompt": "CRONMARK-A tick", "atMs": 0, "after": true},
		"a fire before the notice": {"prompt": "CRONMARK-A tick", "atMs": 0, "during": "hook"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, code, kept := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true},
				map[string]any{"launched": []string{"c1"}, "noDrain": true, "blockPrompt": text, "fold": fold,
					"updates": qwenNever(t, "CRONMARK-A tick"), "asks": agent}, nil,
				`{"do":"hold"}`, `working {"do":"hold"}`, `{"do":"end","why":"the engine ended it"}`)
			if code != 0 || len(res.NotesKept) != 1 || kept != "kept qwen_1\n" {
				t.Errorf("exit %d: the run names %q kept and lists %q; want the note kept", code, res.NotesKept, kept)
			}
			if len(res.Folded) != 0 || len(res.Dropped) != 0 || res.DroppedUnnamed {
				t.Errorf("the run names %q folded and %q dropped, others unnamed %v; want no crossing",
					res.Folded, res.Dropped, res.DroppedUnnamed)
			}
		})
	}
}

// A KEPT QWEN NOTE LEAVES HOW THE RUN ENDS TO THE TURN BEFORE IT: Qwen Code
// ends a prompt a hook keeps end_turn with no request, no turn of the
// agent's, so a person's note kept after the engine's note's turn reached the
// run's cap (max_turn_requests, as 0.28.4 ends that turn: qwen.go,
// maxSessionTurns) leaves the run ended at its cap, not a success.
//
// Mutation: take the kept note's end as the run's: red.
func TestAKeptQwenNoteLeavesHowTheRunEndsToTheTurnBeforeIt(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	res, code, kept := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true, Heard: 1},
		map[string]any{"launched": []string{"c1"}, "noDrain": true, "blockPrompt": text, "heldStop": "max_turn_requests",
			"cancelQuiet": "together", "asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, nil,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"hold"}`, `working {"do":"hold"}`,
		`@1 {"do":"end","why":"the engine ended it"}`)
	if len(res.NotesKept) != 1 || kept != "kept qwen_1\n" || res.Success || !res.StoppedAtCap {
		t.Errorf("exit %d, success %v (%s), at the cap %v, the run names %q kept and lists %q; want the note kept and the run ended at its cap",
			code, res.Success, res.Error, res.StoppedAtCap, res.NotesKept, kept)
	}
}

// A PERSON'S QWEN NOTE WHOSE TURN A KEPT NOTE CUT ENDS THE RUN AS ITS TURN
// DID: a person's note taken at rest as a prompt, its request started, is in
// front of the agent, so a note drained into its turn and kept, which ends
// that turn, leaves the turn the agent's: the run ends as it did, end_turn,
// not as the engine's note's turn before it did, at the run's cap.
//
// Mutation: take the person's prompt for kept once its request started: red.
func TestAPersonsQwenNoteWhoseTurnAKeptNoteCutEndsTheRunAsItsTurnDid(t *testing.T) {
	t.Parallel()
	const text = "## A note from eve, sent while this turn was running\nuse staging"
	mark := filepath.Join(t.TempDir(), "turn-open")
	stream, code, _ := qwenKeptNotesStream(t, []qwenNote{
		{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: text, AtRest: true, Heard: 1},
		{Seq: 2, ID: "n-2", Inbox: "qwen_2", Message: "use prod", Mark: mark}},
		map[string]any{"launched": []string{"c1"}, "noDrain": true, "drainPrompt": text, "heldStop": "max_turn_requests",
			"cancelQuiet": "together", "asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}},
		[]string{"QWEN_FAKE_TURN_MARK=" + mark}, `{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"hold"}`,
		`working {"do":"hold"}`, `@1 {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	if len(res.NotesKept) != 1 || !res.Success || res.StoppedAtCap {
		t.Errorf("exit %d, success %v (%s), at the cap %v, the run names %q kept; want one note kept and the run a success",
			code, res.Success, res.Error, res.StoppedAtCap, res.NotesKept)
	}
}

// A KEPT QWEN NOTE CUTS ONLY THE BRIEF'S TURN: a person's note drained into
// the turn telling of a sub-agent's end, after the brief's turn ended with its
// answer, ends that turn as the hook keeps it, which carried no work the run
// was asked for, so the run succeeds, the note named kept and nothing cut.
//
// Mutation: cut whatever turn the note was drained into: red.
func TestAKeptQwenNoteCutsOnlyTheBriefsTurn(t *testing.T) {
	t.Parallel()
	mark := filepath.Join(t.TempDir(), "turn-open")
	res, code, kept := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", Mark: mark},
		map[string]any{"launched": []string{"c1"}, "noDrain": true, "asks": []map[string]any{
			{"tasks": []any{qwenTask("agent", "c1", "running")}},
			{"tasks": []any{qwenTask("agent", "c1", "completed")}, "turns": []map[string]any{{"toolUseId": "c1", "drain": true,
				"reason": "end_turn"}}},
			{"tasks": []any{}}}}, []string{"QWEN_FAKE_TURN_MARK=" + mark})
	if code != 0 || !res.Success || len(res.NotesKept) != 1 || strings.Contains(res.NotesKept[0], "ended the brief's turn") ||
		kept != "kept qwen_1\n" {
		t.Errorf("exit %d, success %v (%s), the run names %q kept and lists %q; want success and the note kept, nothing cut",
			code, res.Success, res.Error, res.NotesKept, kept)
	}
}

// A QWEN NOTE OF THE ENGINE'S A KEPT NOTE CUT IS SAID AGAIN: a person's note
// drained into the engine's note's turn and kept ends that turn part-way, so
// the note is not heard and the engine says it again, its next turn heard;
// the person's note is named kept and not given again, as a cut brief with
// no later work fails the run
// (TestAQwenRunWhoseTurnAKeptNoteCutIsNoSuccessUnlessATurnCarriedOn). The
// engine ends the run as the second say is given, which a run that heard the
// note gives at once with nothing said; one that did not has written it, and
// runs its turn whole before it ends.
//
// Mutation: hear the engine's note whose turn was cut: red.
func TestAQwenNoteOfTheEnginesAKeptNoteCutIsSaidAgain(t *testing.T) {
	t.Parallel()
	mark := filepath.Join(t.TempDir(), "turn-open")
	say := `{"do":"say","say":"HOLD-NOTE-1","said":1}`
	stream, code, kept := qwenKeptStream(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", Mark: mark},
		map[string]any{"launched": []string{"c1"}, "noDrain": true, "heldDrain": true,
			"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}},
		[]string{"QWEN_FAKE_TURN_MARK=" + mark}, say, say, `given {"do":"end","why":"the engine ended it"}`)
	res := executor.QwenCode{}.Parse(stream)
	said := bytes.Count(stream, []byte(`"type":"crewlet_qwen_said"`))
	if code != 0 || !res.Success || said != 2 || len(res.NotesKept) != 1 || kept != "kept qwen_1\n" {
		t.Errorf("exit %d, success %v (%s), the engine's note said %d times, the run names %q kept and lists %q; "+
			"want the note said twice and the person's kept", code, res.Success, res.Error, said, res.NotesKept, kept)
	}
}

// A KEPT QWEN NOTE IN A FIRE'S TURN CUTS NO PROMPT'S: a scheduled fire's
// prompt shown after a prompt's request started opens a turn of its own, so a
// person's note drained into it and kept, before that prompt's answer, cuts
// neither the brief's turn, the run succeeding, nor the engine's note's, the
// note heard and not said again, nor takes a person's prompt's turn for a
// kept one, the run ending as that turn did, at its cap. The one order seen
// on 0.28.4 has the fire drain after the prompt's answer; the code holds in
// either.
//
// Mutations: cut the brief's turn whatever fire came after its request, or a
// note's whatever fire came after it was delivered, or take a person's
// prompt for kept once its turn is over: red.
func TestAKeptQwenNoteInAFiresTurnCutsNoPrompts(t *testing.T) {
	t.Parallel()
	const tick = "CRONMARK-A tick"
	const cut = "Qwen Code ended the brief's turn the note came into"
	end := `{"do":"end","why":"the engine ended it"}`
	agent := []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}
	t.Run("the brief", func(t *testing.T) {
		t.Parallel()
		mark := filepath.Join(t.TempDir(), "turn-open")
		res, code, kept := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", Mark: mark},
			map[string]any{"noDrain": true, "updates": qwenNever(t, tick), "asks": []map[string]any{{"tasks": []any{}}},
				"fold": map[string]any{"prompt": tick, "atMs": 0, "brief": true, "drain": true}},
			[]string{"QWEN_FAKE_TURN_MARK=" + mark})
		if code != 0 || !res.Success || len(res.NotesKept) != 1 || strings.Contains(res.NotesKept[0], cut) ||
			kept != "kept qwen_1\n" {
			t.Errorf("exit %d, success %v (%s), the run names %q kept and lists %q; want success and the note kept, nothing cut",
				code, res.Success, res.Error, res.NotesKept, kept)
		}
	})
	t.Run("the engine's note", func(t *testing.T) {
		t.Parallel()
		mark := filepath.Join(t.TempDir(), "turn-open")
		say := `{"do":"say","say":"HOLD-NOTE-1","said":1}`
		stream, code, kept := qwenKeptStream(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", Mark: mark},
			map[string]any{"launched": []string{"c1"}, "noDrain": true, "updates": qwenNever(t, tick), "asks": agent,
				"fold": map[string]any{"prompt": tick, "atMs": 0, "after": true, "drain": true}},
			[]string{"QWEN_FAKE_TURN_MARK=" + mark}, say, say, "given "+end)
		res := executor.QwenCode{}.Parse(stream)
		said := bytes.Count(stream, []byte(`"type":"crewlet_qwen_said"`))
		if code != 0 || !res.Success || said != 1 || len(res.NotesKept) != 1 || kept != "kept qwen_1\n" {
			t.Errorf("exit %d, success %v (%s), the engine's note said %d times, the run names %q kept and lists %q; "+
				"want the note said once and the person's kept", code, res.Success, res.Error, said, res.NotesKept, kept)
		}
	})
	t.Run("a person's note", func(t *testing.T) {
		t.Parallel()
		mark := filepath.Join(t.TempDir(), "turn-open")
		stream, code, _ := qwenKeptNotesStream(t, []qwenNote{
			{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging", AtRest: true},
			{Seq: 2, ID: "n-2", Inbox: "qwen_2", Message: "use prod", Mark: mark}},
			map[string]any{"launched": []string{"c1"}, "noDrain": true, "updates": qwenNever(t, tick), "asks": agent,
				"heldStop": "max_turn_requests", "cancelQuiet": "together",
				"fold": map[string]any{"prompt": tick, "atMs": 0, "after": true, "drain": true}},
			[]string{"QWEN_FAKE_TURN_MARK=" + mark}, `{"do":"hold"}`, `working {"do":"hold"}`, end)
		res := executor.QwenCode{}.Parse(stream)
		if len(res.NotesKept) != 1 || res.Success || !res.StoppedAtCap {
			t.Errorf("exit %d, success %v (%s), at the cap %v, the run names %q kept; want one note kept and the run ended at its cap",
				code, res.Success, res.Error, res.StoppedAtCap, res.NotesKept)
		}
	})
}

// A QWEN HOOK'S END IS OVER AT THE MAIN AGENT'S NEXT REQUEST, AND A
// SUB-AGENT'S IS NONE OF A PROMPT'S: a hook that let a prompt by in a
// notice's turn is over once that turn's request starts, so a reply reading
// like Qwen Code's notice of a block keeps no note; and a sub-agent's hook
// ending as the engine's note goes in closes no crossing of that note.
//
// Mutations: forget a hook at a client's request alone, or take a
// sub-agent's hook for the main agent's: red.
func TestAQwenHooksEndIsOverAtTheMainAgentsNextRequest(t *testing.T) {
	t.Parallel()
	res, code, kept := qwenKeptRun(t, qwenNote{Seq: 1, ID: "n-1", Inbox: "qwen_1", Message: "use staging",
		Mark: filepath.Join(t.TempDir(), "never")}, map[string]any{"launched": []string{"c1"}, "noDrain": true,
		"asks": []map[string]any{
			{"tasks": []any{qwenTask("agent", "c1", "running")}},
			{"tasks": []any{qwenTask("agent", "c1", "completed")}, "turns": []map[string]any{{"toolUseId": "c1",
				"hookSays": "\u2717 **UserPromptSubmit blocked**: a reply of the agent's", "reason": "end_turn"}}},
			{"tasks": []any{}}}}, nil)
	if code != 0 || !res.Success || len(res.NotesKept) != 0 || kept != "" {
		t.Errorf("exit %d, success %v (%s), the run names %q kept and lists %q; want nothing kept",
			code, res.Success, res.Error, res.NotesKept, kept)
	}
	stream, code, _, _, _ := qwenHeldRun(t, map[string]any{"launched": []string{"c1"}, "updates": qwenNever(t, "CRONMARK never"),
		"subHook": true, "fold": map[string]any{"prompt": "CRONMARK never", "atMs": 0},
		"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}, 60_000,
		`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
	if folded := (executor.QwenCode{}).Parse(stream).Folded; code != 0 || len(folded) != 1 {
		t.Errorf("exit %d: the run names %q folded, want the fire a sub-agent's hook came before", code, folded)
	}
}

// A QWEN PROMPT ANSWERED WITH NO REQUEST CROSSES NO FIRE, NOR ONE PAST ITS
// HOOK: nothing carried a fire's prompt to the model in a turn no request
// answered, as with a prompt a hook keeps, so a fire seen as it went in was a
// turn of its own; and a fire after the prompt's hook let it by is one too.
// None is named folded.
//
// Mutations: keep the crossing of a prompt no request answered, or keep the
// window open past the prompt's hook: red.
func TestAQwenPromptAnsweredWithNoRequestCrossesNoFire(t *testing.T) {
	t.Parallel()
	for name, knob := range map[string]map[string]any{
		"no request":         {"noRequest": "HOLD-NOTE-1"},
		"a fire past a hook": {"promptHook": true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			background := map[string]any{"launched": []string{"c1"}, "updates": qwenNever(t, "CRONMARK never"),
				"fold": map[string]any{"prompt": "CRONMARK never", "atMs": 0},
				"asks": []map[string]any{{"tasks": []any{qwenTask("agent", "c1", "running")}}}}
			maps.Copy(background, knob)
			stream, code, _, _, _ := qwenHeldRun(t, background, 60_000,
				`{"do":"say","say":"HOLD-NOTE-1","said":1}`, `@1 {"do":"end","why":"the engine ended it"}`)
			if res := (executor.QwenCode{}).Parse(stream); code != 0 || len(res.Folded) != 0 || len(res.Dropped) != 0 ||
				res.DroppedUnnamed {
				t.Errorf("exit %d: the run names %q folded and %q dropped (others %v); want none", code, res.Folded,
					res.Dropped, res.DroppedUnnamed)
			}
		})
	}
}
