package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// resumeRefuser is a harness that says so where it refuses a session it is
// asked to resume, on its stream or its error stream. Asked only of a run that
// continued one and is known not to have started ([sandbox.Result.NotStarted]), for
// [sandbox.Result.ResumeRefused]. A harness that starts an empty session
// instead and says nothing of it (Kimi Code) is none.
type resumeRefuser interface {
	// resumeRefusals are the lines it refuses in, as its releases were measured
	// to print them.
	resumeRefusals() []resumeRefusal
}

// resumeRefusal is one line a harness refuses a resume in, or says in that its
// model was not reached: how it opens and, where what follows names the session
// or its file, what else it holds. A LINE'S OPENING, never words anywhere in it,
// so a line that quotes a refusal is none.
// Only a refusal every later launch meets again while nobody changes anything: one
// that passes by itself (Grok Build's background service failing to answer) is not
// listed.
type resumeRefusal struct {
	opens, holds string
	// undone is a refusal a person can undo, after which the session goes on: it is
	// set aside, not retired ([sandbox.Result.ResumeWithheld]).
	undone bool
}

// resumeRefusedWords is how the failure of a run whose resume was refused opens.
const resumeRefusedWords = "the harness refused to resume the session this run continues, so the run never started"

// refusedResume is what the failure of a run says whose own error, said, or
// whose error stream's end, stderr, holds one of refusals, "" where neither
// does, and whether a person can undo that refusal. A refusal on the error stream
// is shown with it, so said, which may only guess at why nothing started, gives
// way; one that said alone holds is quoted.
func refusedResume(refusals []resumeRefusal, said, stderr string) (why string, undone bool) {
	if r, ok := refusalIn(refusals, stderr); ok {
		return resumeRefusedWords, r.undone
	}
	if r, ok := refusalIn(refusals, said); ok {
		return resumeRefusedWords + ": " + said, r.undone
	}
	return "", false
}

// refusedIn reports whether a line of text is one of refusals.
func refusedIn(refusals []resumeRefusal, text string) bool {
	_, ok := refusalIn(refusals, text)
	return ok
}

// refusalIn is the first of refusals a line of text is.
func refusalIn(refusals []resumeRefusal, text string) (resumeRefusal, bool) {
	for line := range strings.Lines(text) {
		for _, r := range refusals {
			if rest, ok := strings.CutPrefix(line, r.opens); ok && strings.Contains(rest, r.holds) {
				return r, true
			}
		}
	}
	return resumeRefusal{}, false
}

// withoutAnswer is result, of a run no turn began in, with no answer: only its
// harness can have written what stands as one, so it is why the run failed. Hermes
// ends every failure on a result whose text is its own words (0.23.3 and 1.1.1).
func withoutAnswer(result sandbox.Result) sandbox.Result {
	switch text, said := strings.TrimSpace(result.Text), strings.TrimSpace(result.Error); {
	case strings.Contains(said, text):
	case strings.Contains(text, said):
		result.Error = text
	default:
		result.Error = said + "\n" + text
	}
	result.Text, result.DeliveredRefs = "", nil
	return result
}

// killedOutside reports whether an exit code is of a run something outside it
// killed (SIGKILL, SIGTERM), which says nothing of the session it was to run in.
func killedOutside(code string) bool { return code == "137" || code == "143" }

// unsaidBeforeTurn are the spend gaps a run that ended before its turn began
// leaves by itself: its harness never came to state a result, or a
// usage total its counted requests do not rest on (Qwen Code's). Any other gap
// says a record of the run was not read, so its count of none is not known.
var unsaidBeforeTurn = []types.SpendGapWhy{types.SpendWhyStreamMissing, types.SpendWhyNoResult,
	types.SpendWhyEndedUnsaid, types.SpendWhyUsageLineMissing, types.SpendWhyUsageTotalUnread}

// modelUnreacher is a harness that ends a run by itself where nothing answers at
// its model's address, for [sandbox.Result.ModelUnreached]. One that retries
// until it is ended (Claude Code, Codex, OpenCode, Antigravity CLI)
// needs none: a run ended on request already says nothing of its session. HERMES
// IS NOT AMONG THEM and not here either: 0.23.3 ends such a run within minutes, and a
// newer one waits first, for as long as its settings say ([hermesWaits]).
type modelUnreacher interface {
	// unreached are the lines it says so in, as its releases were measured to
	// print them.
	unreached() []resumeRefusal
}

var (
	_ modelUnreacher = QwenCode{}
	_ modelUnreacher = Copilot{}
	_ modelUnreacher = Kimi{}
	_ modelUnreacher = Muse{}
)

// unreached implements [modelUnreacher] (0.31.0).
func (QwenCode) unreached() []resumeRefusal {
	return []resumeRefusal{{opens: "Connection error. (cause: fetch failed)"}}
}

// unreached implements [modelUnreacher] (1.0.129).
func (Copilot) unreached() []resumeRefusal {
	return []resumeRefusal{{opens: "Could not connect to local model provider at "}}
}

// unreached implements [modelUnreacher] (2.10.2).
func (Kimi) unreached() []resumeRefusal { return []resumeRefusal{{opens: "fetch failed"}} }

// unreached implements [modelUnreacher] (1.5.1).
func (Muse) unreached() []resumeRefusal {
	return []resumeRefusal{{opens: "failed to fetch model catalog: transport error: "}}
}

// None of the refusals is printed for a refused key, a rate limit or an
// unreachable model. Each was measured with no model request made and exit status 1.
var (
	_ resumeRefuser = Codex{}
	_ resumeRefuser = QwenCode{}
	_ resumeRefuser = Copilot{}
	_ resumeRefuser = Grok{}
	_ resumeRefuser = ClaudeCode{}
	_ resumeRefuser = Muse{}
	_ resumeRefuser = AntigravityCLI{}
	_ resumeRefuser = Hermes{}
	_ resumeRefuser = Pi{}
	_ resumeRefuser = OpenCode{}
)

// resumeRefusals implements [resumeRefuser]: what the note helper prints of
// app-server's answer (0.171.0 and 0.179.0), for an id it does not hold, for
// a rollout whose first line is no header and for one it reads nothing of.
func (Codex) resumeRefusals() []resumeRefusal {
	const step = "notehelper: resuming the Codex session on this launch's model: codex "
	return []resumeRefusal{{opens: step + "refused thread ", holds: "no rollout found for thread id"},
		{opens: step + "refused thread ", holds: "does not start with session metadata"}, {opens: step + "reads nothing of thread "}}
}

// resumeRefusals implements [resumeRefuser]: the helper's end line for an id
// Qwen Code does not hold, and for a session it reads nothing of (0.28.4 and 0.31.0).
func (QwenCode) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: "session/load: Resource not found: session:"},
		{opens: "session/load: Qwen Code reads nothing of session:"}}
}

// resumeRefusals implements [resumeRefuser]: what the run's script says of a
// session OpenCode holds no message of (2.3.2 and 2.6.6). One it does not hold
// is imported or begun anew before ([openCodeSessionGate]).
func (OpenCode) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: openCodeNothingHeld}}
}

// resumeRefusals implements [resumeRefuser]: a file Copilot does not read as a
// session, and what the run's script says of one it holds nothing of (1.0.129).
func (Copilot) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: "Error: Session '", holds: "was found but could not be loaded."}, {opens: copilotNothingHeld}}
}

// resumeRefusals implements [resumeRefuser]: an id Grok Build does not hold and
// a store it cannot read (2.0.15 and 2.0.25).
func (Grok) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{
		{opens: "No session found with ID: "},
		{opens: "Couldn't create session: file is not a database"},
		{opens: "Couldn't create session: Host session ID root blob does not decode"},
	}
}

// resumeRefusals implements [resumeRefuser]: an id Claude Code does not hold,
// or a transcript with lines of a kind it does not know (2.1.310 and 2.1.355).
func (ClaudeCode) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: "No conversation found with session ID: "}}
}

// resumeRefusals implements [resumeRefuser]: a log Muse Code cannot replay, by a
// line or a schema version it does not read (1.4.25 and 1.5.1), and one without
// what it admitted of a rules file (1.4.25, 1.5.1 and 1.5.4, [Muse.ownFields]).
func (Muse) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{
		{opens: "retained session cannot be replayed: typed resume target is invalid: "},
		{opens: "retained permission history is incomplete"},
	}
}

// resumeRefusals implements [resumeRefuser]: a conversation Antigravity CLI does
// not hold or cannot read (1.5.30 and 1.6.2).
func (AntigravityCLI) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: `error: conversation "`, holds: `" not found`}}
}

// resumeRefusals implements [resumeRefuser]: an id Hermes does not hold (0.23.3
// and 1.0.8), a resume its own client dropped ([hermesDisconnected]), and a
// session begun with a key its configuration no longer holds, by the code Hermes
// gives that refusal: put back, the key opens the session again (0.23.3 and 1.1.1).
func (Hermes) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: "No session found matching '"}, {opens: hermesDisconnected},
		{opens: "Details: ", holds: "launch_credentials_unavailable", undone: true}}
}

// resumeRefusals implements [resumeRefuser]: the backstop of [piWholeProgram],
// for a session file it could not check, and what the run's extension says of
// one pi holds no message of (1.6.0 and 1.11.0). A missing key exits
// 1 in other words, and a refused key, a rate limit and an unreachable provider
// exit 0 with the error in the stream (1.11.0).
func (Pi) resumeRefusals() []resumeRefusal {
	return []resumeRefusal{{opens: "Error: Session file is not a valid pi session: "},
		{opens: "crewlet: Pi holds no message of the session this run continues: "}}
}
