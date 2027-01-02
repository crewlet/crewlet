package executor

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// judge plays what Copilot tells its extensions around the hooks of one prompt of agent's ("" for
// the main one): its text as they start, and, as the answer called, what they say as they end, no
// reason for "".
func (p *copilotProbe) judge(agent, prompt string) (answer func(decision, reason string)) {
	p.t.Helper()
	of := func(more string, v any) map[string]any {
		return map[string]any{"hookInvocationId": "hook-of-" + prompt, "hookType": "userPromptSubmitted", "success": true, more: v}
	}
	p.event("hook.start", agent, of("input", map[string]any{"prompt": prompt}))
	return func(decision, reason string) {
		p.t.Helper()
		output := map[string]any{"decision": decision}
		if reason != "" {
			output["reason"] = reason
		}
		p.event("hook.end", agent, of("output", output))
	}
}

// A PROMPT A HOOK OF THE BOX'S REFUSES IS SAID BY WHAT IT WAS, which Copilot's own line does not
// say: a person's note by its text. The brief is the run's failure, which the decoder says; a
// sub-agent's prompt is none of the run's; a refusal without a reason refuses nothing, and one of
// the extension's own is no hook's.
//
// Mutations, each red: say nothing; take any prompt for a note, or a note for any prompt; say the
// brief's, a sub-agent's, the extension's own or one without a reason; read the reason alone.
func TestTheCopilotExtensionSaysWhichPromptAHookRefused(t *testing.T) {
	t.Parallel()
	const reason = `no "prompts" after hours`
	for name, c := range map[string]struct {
		prompt, agent    string // the prompt the hook judges, the note's own for ""
		decision, reason string // what it answers
		want             string
	}{
		"a person's note":              {decision: "block", reason: reason, want: copilotNoteKept},
		"a prompt it did not send":     {prompt: "<system_notification>", decision: "block", reason: reason, want: "a prompt from the model: "},
		"a sub-agent's prompt":         {agent: "agent-1", decision: "block", reason: reason},
		"a refusal without a reason":   {decision: "block"},
		"a refusal of the extension's": {decision: "block", reason: copilotShortMessage},
		"a hook that lets it pass":     {decision: "approve", reason: reason},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			route := newCopilotRoute(t)
			p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, Bridges: []string{"crewlet"}})
			p.expect("joined")
			p.expectArmed()
			p.judge("", "the brief")("block", reason)
			p.event("assistant.turn_start", "", nil)
			route.next("GET notes", "poll as the main agent works").reply(http.StatusOK, copilotNote(1, "msg_a", "one more thing"))
			note, _ := p.expect("send").Input["prompt"].(string) // the brief's refusal said before it is no send
			route.next("GET notes", "poll past the note sent")

			p.judge(c.agent, cmp.Or(c.prompt, note))(c.decision, c.reason)
			if c.want == "" {
				p.holdSends() // the next word of the extension's, so it said nothing of it
				return
			}
			logged := p.expect("log")
			if want := copilotKeptMessage + c.want + "it said " + strconv.Quote(reason); logged.Message != want || logged.Level != "warning" {
				t.Errorf("logged %+v, want the warning %q", logged, want)
			}
		})
	}
}

// A NOTE REFUSED AS THE AGENT STOPS IS SAID BEFORE THE RUN ENDS: Copilot ends one with nothing left
// as its extensions' session-end hooks are answered, and calls them before it tells what became of
// the prompt. So that hook waits for both, the prompt's hooks and the line.
//
// Mutations, each red: answer the hook at once, or once the prompt's hooks ended.
func TestACopilotRunEndsOnceItSaidWhatAHookKept(t *testing.T) {
	t.Parallel()
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, Bridges: []string{"crewlet"}})
	p.expect("joined")
	p.expectArmed()
	p.event("assistant.turn_start", "", nil)
	route.next("GET notes", "poll as the main agent works")
	p.send(map[string]any{"op": "hold-logs"})
	// waits holds that the extension answers what it is asked now before that hook.
	waits := p.holdSends
	answer := p.judge("", "a prompt of another extension's")
	p.hook("onSessionEnd", map[string]any{"reason": "complete"})
	waits()
	answer("block", "not now")
	p.expect("log")
	waits()
	p.send(map[string]any{"op": "release-logs"})
	if ended := p.expect("hooked"); ended.Name != "onSessionEnd" {
		t.Errorf("the hook %s was answered, want the session's end once Copilot had the line", ended.Name)
	}
}

// A RUN HELD OPEN DOES NOT WAIT FOR A NOTE A HOOK REFUSED: its agent is at rest again at once,
// which the engine is told, where a note that never came would keep it a minute ([holdUnheard]),
// though a note before it, taken or refused, said the same. The engine's own note is named as that,
// and is waited for still, so the engine says it again.
//
// Mutations, each red: leave the note on its way; take one its agent had, or one refused before, for
// it; take the engine's for a person's.
func TestAHeldCopilotRunDoesNotWaitForANoteAHookRefused(t *testing.T) {
	t.Parallel()
	// refused has a hook refuse the next prompt sent.
	refused := func(h *copilotHeld, what string) {
		h.t.Helper()
		prompt, _ := h.expect("send").Input["prompt"].(string)
		h.judge("", prompt)("block", "not now")
		if logged, want := h.expect("log"), copilotKeptMessage+what+`it said "not now"`; logged.Message != want {
			h.t.Errorf("logged %q, want %q", logged.Message, want)
		}
	}
	// left is the steps left of the run's first report after this, -1 for an agent not at rest: the
	// one that lists a second piece of work.
	left := func(h *copilotHeld) int {
		h.t.Helper()
		h.event("assistant.idle", "", nil)
		h.copilotProbe.send(map[string]any{"op": "tasks", "tasks": []any{copilotHeldShell, map[string]any{"id": "1", "type": "shell",
			"status": "running", "command": "make serve", "startedAt": "2026-12-24T12:00:01.000Z"}}})
		for {
			if work, left := h.report(); work == 2 {
				return left
			}
		}
	}
	h := holdCopilot(t, 9)
	h.poll.reply(http.StatusOK, copilotNote(1, "msg_a", "go on"))
	h.expect("send")
	h.event("user.message", "", map[string]any{"clientTurnId": copilotTurnPrefix + "msg_a"})
	for seq, inbox := range []string{"msg_b", "msg_c"} {
		h.route.next("GET notes", "poll past the note sent").reply(http.StatusOK, copilotNote(seq+2, inbox, "go on"))
		refused(h, copilotNoteKept)
	}
	if steps := left(h); steps != 8 {
		t.Errorf("its notes refused, the run reports %d steps left, want the 8 of an agent at rest", steps)
	}
	own := holdCopilot(t, 9)
	own.say(`{"do":"say","said":1,"say":"Is the soak still getting somewhere?"}`)
	refused(own, "the engine's note from the model: ")
	if steps := left(own); steps != -1 {
		t.Errorf("the engine's note refused, the run reports %d steps left, want its agent not at rest, or the engine takes the note "+
			"for read", steps)
	}
}

// A COPILOT RUN WHOSE BRIEF A HOOK REFUSED SAYS SO, and one that refused a person's note is no
// failure: the note is named as not delivered, and the answer stands. Recorded runs, of a hooks
// file of the home's.
//
// Mutations, each red: read the status alone; take a note's refusal for the brief's; name no note;
// leave the refusal out of the transcript; keep a brief taken or refused, or a refused note, over the
// attempt after it, which is given them all again.
func TestACopilotRunSaysWhatAHookKeptFromItsModel(t *testing.T) {
	t.Parallel()
	brief := copilotFixture(t, "refused-brief-by-hook.stream.jsonl")
	note := copilotFixture(t, "refused-note-by-hook.stream.jsonl")
	const by = `it said "shrike-refuses-it"`

	after := func(before, run []byte) []byte {
		return append(append(append([]byte{}, before...), `{"type":"`+copilotRelaunchMark+`"}`+"\n"...), run...)
	}
	for name, run := range map[string][]byte{"as recorded": brief, "after an attempt whose brief was taken": after(note, brief)} {
		res := (Copilot{}).Parse(run)
		if res.Success || res.Text != "" || !res.NoLimitExit || !strings.Contains(res.Error, copilotBriefKeptWords+by) {
			t.Errorf("%s: a run whose brief a hook refused reads as success %t, %q, no limit %t: want a failure that names the hook "+
				"by its words", name, res.Success, res.Error, res.NoLimitExit)
		}
	}
	for name, run := range map[string][]byte{"as recorded": note, "after an attempt whose brief was refused": after(brief, note)} {
		res := (Copilot{}).Parse(run)
		if !res.Success || res.Text == "" || len(res.NotesKept) == 0 || res.NotesKept[0] != by {
			t.Errorf("%s: a run whose note a hook refused reads as success %t (%s), answering %q, its notes %q: want its answer, and "+
				"the note named by %q", name, res.Success, res.Error, res.Text, res.NotesKept, by)
		}
		if want := "[note] a hook kept " + copilotNoteKept + by; !strings.Contains(res.Transcript, want) {
			t.Errorf("%s: the transcript does not say %q: %.1500s", name, want, res.Transcript)
		}
	}
	if once, twice := (Copilot{}).Parse(note).NotesKept, (Copilot{}).Parse(after(note, note)).NotesKept; len(once) != len(twice) {
		t.Errorf("started over, a run names %d notes, want the %d its last attempt refused", len(twice), len(once))
	}
}
