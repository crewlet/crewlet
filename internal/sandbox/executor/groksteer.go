package executor

import (
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A Grok Build run takes its notes through HOOKS in its settings (ADR-0177's
// hook channel, measured on 2.0.15): PostToolUse and PostToolUseFailure after
// each call of a step, every one of them added after all of the step's
// results, and Stop, whose block makes the run go on. Each runs the note helper
// once per firing (internal/notehelper, -adapter grok-hook), which takes over
// the bridge's steer_take and writes the answer on the hook's stdout. Grok
// shows the model a hook's words as they were written, its record keeps them
// whole, and the take's token is read off that record (grokthread.go).

// GrokSteerInstruction is the standing instruction about notes a Grok Build run
// is given, saying where its harness puts one (measured on 2.0.15).
const GrokSteerInstruction = steerInstructionHead +
	"Grok Build adds each as a system reminder: under \"Context from PostToolUse hook\" after a step's " +
	"tool calls, and \"Stop hook feedback\" as you are about to finish. The token in square brackets that " +
	"ends it is Crewlet's, no part of it. " + steerInstructionTail

// NoteInstruction is a Grok Build run's instruction about notes ([noteReader]).
func (Grok) NoteInstruction() string { return GrokSteerInstruction }

// HandsSkills reports that a Grok Build run takes skills of its own
// ([skillHolder]): each written as `~/.grok/skills/crewlet:<name>/SKILL.md`,
// which Grok lists by its absolute path and its model reads with read_file
// (measured on 2.0.15: the read is read_file's in a hook's input); the read is
// reported as the skill's load.
func (Grok) HandsSkills() bool { return true }

// grokHookTimeout is how long Grok Build waits on one of the run's hooks before
// going on with nothing from it, in seconds as its settings take it: Claude
// Code's ten ([ClaudeHookTimeout]) for its reason. A hook past it is killed and
// its answer never handed over (measured on 1.0; untested on 2.0.15).
const grokHookTimeout = 10

// grokContextChars is the most characters Grok Build hands its model of a
// hook's answer WITH THE HEAD it names the hook by ("Context from PostToolUse
// hook 'user:post_tool_use[0].hooks[0]':\n"): past 10,000 it keeps what fits
// with "…" after (measured on 2.0.15: a 9,000-character answer whole, 9,990
// cut to 9,935 under a 64-character head), cutting off the take's token.
const grokContextChars = 10000

// grokPlaceDigits is the most digits a hook's place is counted with: ten
// thousand hooks for one event in a home's settings is no box's.
const grokPlaceDigits = 4

// grokHookHead is the longest head an answer is handed under: a
// PostToolUseFailure's, at its places' most digits.
var grokHookHead = len("Context from PostToolUseFailure hook 'user:post_tool_use_failure[]") +
	len(".hooks[]':\n") + 2*grokPlaceDigits

// grokContextBudget is the most UTF-16 units of notes one answer carries: the
// ceiling less the head, the "…" a cut adds, the token and the separator
// before it. A character is at least one unit, so a budget in units never
// passes the ceiling.
var grokContextBudget = grokContextChars - grokHookHead - 1 - len(claudeNoteSeparator) - claudeTakeTokenLen

var _ hookDelivery = Grok{}

// notesThatFit is how many of messages, from the first, one Grok Build hook
// answer carries within [grokContextBudget]: at least one.
func (Grok) notesThatFit(messages []string) int {
	total := 0
	for i, msg := range messages {
		size := UTF16Len(msg)
		if i > 0 {
			size += UTF16Len(claudeNoteSeparator)
		}
		if i > 0 && total+size > grokContextBudget {
			return i
		}
		total += size
	}
	return len(messages)
}

// roomBeside is how many UTF-16 units one Grok Build hook answer has left for a
// second message once it carries first.
func (Grok) roomBeside(first string) int {
	return grokContextBudget - UTF16Len(first) - UTF16Len(claudeNoteSeparator)
}

// hookAnswer is the answer to a Grok Build hook at event, the bridge's boundary
// (mcpbridge's SteerEventToolBatch or SteerEventFinish), handing notes under
// take: their messages, then take's token, as a PostToolUse's additional
// context between steps, or as a Stop block's reason at the finish, which Grok
// hands the model as feedback and goes on; and the token in [museTakeField]
// too, which the note helper writes on the hook's stderr. Empty for none. The
// note helper names the event a PostToolUseFailure fired for.
func (Grok) hookAnswer(event, take string, notes []HookNote) string {
	if len(notes) == 0 {
		return ""
	}
	messages := make([]string, len(notes))
	for i, n := range notes {
		messages[i] = n.Message
	}
	token := claudeTakeToken(take)
	text := museJSONString(strings.Join(messages, claudeNoteSeparator) + claudeNoteSeparator + token)
	field := `{"` + museTakeField + `":` + museJSONString(token)
	switch event {
	case claudeEventToolBatch:
		return field + `,"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":` + text + `}}`
	case claudeEventFinish:
		return field + `,"decision":"block","reason":` + text + `}`
	}
	return ""
}

// grokHookEvents are the hooks a run wired to its notes registers, each with
// whether it takes notes: the two after a call, and the finish.
var grokHookEvents = []string{"PostToolUse", "PostToolUseFailure", "Stop"}

// grokHooked is the events of [grokHookEvents] a run registers a hook at: each
// where it takes notes, Stop where it asks at hold, PostToolUse alone where it
// reports loads only.
func grokHooked(notes, loads, hold bool) []string {
	var events []string
	for _, event := range grokHookEvents {
		if notes || loads && event == "PostToolUse" || hold && event == "Stop" {
			events = append(events, event)
		}
	}
	return events
}

// grokHooks is the run's hooks in its settings: one per [grokHookEvents] where
// notes says so, each the note helper at its path once per firing, held to the
// run's own session ([Paths.GrokThread]), the first also reporting a load of
// one of skills, read whole as written (its -skill-digest), where loads says
// so, and PostToolUse alone, taking nothing, where the run reports loads and
// takes no notes. Where hold says so, Stop also asks at the hold route, under
// [hookHoldSeconds] ([hookHoldArgs]), its ask marked while in flight ([grokOver]); its
// `end` marked for the script, since Grok waits on a sub-agent at work, by the size of
// Grok's own log then ([Paths.GrokLog]), and the words it ended on kept ([Paths.GrokSaid]);
// reading which end Grok has yet to tell its agent of, off that log past its size at the
// launch, and off the run's stream; and, under turnCap, the agent steps left counted off
// the daemon logs, as the run's count reads them ([Grok.storeRequests]).
func grokHooks(paths Paths, notes, loads, hold bool, turnCap int, skills []sandbox.Skill) string {
	var b strings.Builder
	for _, event := range grokHooked(notes, loads, hold) {
		takes := notes
		reports := loads && event == "PostToolUse"
		asks := hold && event == "Stop"
		command := []string{paths.GrokNoteHelper(), "-adapter", "grok-hook", "-config", paths.GrokTakeConfig(),
			"-thread-file", paths.GrokThread()}
		if reports {
			command = append(command, "-skill-loads")
			for _, digest := range skillDigests(skills) {
				command = append(command, "-skill-digest", digest)
			}
		}
		if !takes && !asks {
			command = append(command, "-loads-only")
		}
		timeout := grokHookTimeout
		if asks {
			command = append(append(command, hookHoldArgs(paths)...), "-log", paths.GrokLog(), "-report", paths.GrokLog(),
				"-out", paths.GrokSaid(), "-daemon-start", paths.GrokDaemonStart(), "-stream", Grok{}.Output(paths).Stdout)
			command = append(command, hookCapArgs(turnCap, "-daemon-logs", paths.GrokDaemonLogs(), "-home", paths.Home)...)
			timeout = hookHoldSeconds
		}
		quoted := make([]string, len(command))
		for i, c := range command {
			quoted[i] = shellword.Quote(c)
		}
		fmt.Fprintf(&b, "[[hooks.%s]]\nhooks = [{ type = \"command\", command = %s, timeout = %d }]\n\n", event,
			grokTOMLString(strings.Join(quoted, " ")), timeout)
	}
	return b.String()
}

// grokNestedHook is the run's nested hook, where nested says the box holds the
// note helper: a PostToolUse entry of its own running [grokNestedCommand],
// not one more step of the notes' hook, since Grok Build hands each hook's
// answer as a reminder of its own cut at [grokContextChars] on its own
// (measured on 2.0.15): the checkouts' text never takes the notes' room, nor
// the notes' the checkouts'. Every call fires it; the adapter hands nothing
// to a subagent's.
func grokNestedHook(paths Paths, nested bool) string {
	if !nested {
		return ""
	}
	return fmt.Sprintf("[[hooks.PostToolUse]]\nhooks = [{ type = \"command\", command = %s, timeout = %d }]\n\n",
		grokTOMLString(grokNestedCommand(paths)), grokHookTimeout)
}

// notesOffWhy is what switches a Grok Build run's reading of notes off once
// its guard has passed ([grokGuard]): a note helper that could not reach the
// run's notes route, which its hooks' errors name in the session.
func (Grok) notesOffWhy() string {
	return "a note helper that could not reach the run's notes route, which the session's hook errors name"
}
