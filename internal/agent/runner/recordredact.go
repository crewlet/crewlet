package runner

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A durable record's words are REDACTED BEFORE THEY ARE CUT (the package doc,
// "What a record holds of somebody's words"), here, as the record is built:
// a credential a cut runs across, cut first, leaves a head no rule knows.

// recordedText is s as a record holds it within share: redacted whole, then
// its opening kept ([keptOpening]). Only share and one marker past it of the
// redaction are read ([redact.Prefix]), where every marker a cut falls in is
// whole; the size a cut states is the redaction's, as an executor's record
// states it (internal/executorkeep's Excerpt).
func recordedText(s string, share int) string {
	shown, whole := redact.Prefix(s, share+redact.LongestMarker())
	return keptOpening(shown, whole, share)
}

// keptOpening is the text whose first bytes are shown, whole bytes long, held
// to share as the event encodes it ([kept.Record.TextOf]), and NEVER CUT INSIDE
// A MARKER the redaction wrote: one cut in part reads as the text's own words
// ("ACTED:github-token]"), so the cut moves back to where the markers begin
// ([redact.MarkersAround]). shown holds at least share bytes, or all of it.
func keptOpening(shown string, whole, share int) string {
	text, cut := recordTally.TextOf(shown, whole, share)
	if cut == 0 {
		return text
	}
	if opening, ok := recordTally.Opening(text, cut); ok {
		if begin, _, inside := redact.MarkersAround(shown, len(opening)); inside {
			text, _ = recordTally.TextOf(shown[:begin], whole, share)
		}
	}
	return text
}

// recordedPrompt is a prompt of e's turn as a record holds it: redacted
// ([emitter.redactedPrompt]), then held to its share ([keptPrompt]).
func (e emitter) recordedPrompt(p prompts.Prompt) prompts.Prompt {
	return keptPrompt(e.redactedPrompt(p))
}

// shownPrompt is text of a prompt as a record shows it: redacted, and without the
// words of a command for a server that the turn's task hands its delegate to decide,
// which no record keeps but the servers' audit (ADR-0107). UNDER THE TASK'S OWN TOKEN
// ALONE ([emitter.command]): a prompt holds a tool's error and a model's words as they
// stand, and whatever they spell is shown.
func (e emitter) shownPrompt(text string) string {
	return redact.Secrets(provenance.Without(text, e.command, provenance.SourceServerCommand, kept.Unrecorded))
}

// redactedPrompt is p's text redacted whole, its outline rewritten to the
// redaction part by part where the parts' redactions put together are the
// whole's. Where they are not (a credential the rules read across two parts),
// the record keeps the whole's redaction and no outline, which a reader falls
// back from to the prompt's headings, as it does from one that does not tile.
func (e emitter) redactedPrompt(p prompts.Prompt) prompts.Prompt {
	whole := e.shownPrompt(p.Text)
	if whole == p.Text {
		return p
	}
	if len(p.Sections) == 0 || !p.Valid() {
		return prompts.Prompt{Text: whole}
	}
	out := prompts.Prompt{Text: whole, Sections: slices.Clone(p.Sections)}
	var joined strings.Builder
	at := 0
	for i, s := range p.Sections {
		end := at + s.Bytes
		if i == len(p.Sections)-1 {
			// A tail no part names is the last part's, as Valid reads it.
			end = len(p.Text)
		}
		part := e.shownPrompt(p.Text[at:end])
		out.Sections[i].Bytes = len(part)
		joined.WriteString(part)
		at = end
	}
	if joined.String() != whole {
		return prompts.Prompt{Text: whole}
	}
	return out
}

// recordedNarration is a record's model prose, each round's redacted. WHOLE,
// never an opening ([redact.Prefix]): the rounds share one budget by what each
// weighs ([keptNarration]), and one round is what a model wrote in one
// answer, far inside the length Prefix reads whole at.
func recordedNarration(narr []toolloop.Narration) []types.RoundNarration {
	redacted := slices.Clone(narr)
	for i := range redacted {
		redacted[i].Content = redact.Secrets(redacted[i].Content)
	}
	return roundNarration(redacted)
}

// recordedExecutions is a record's tool calls with each call's answer and
// arguments redacted ([recordedOutput], [redact.Args]): a builtin's, an MCP
// server's and a meet's answers alike, which all arrive as the loop's
// [toolloop.Execution.Output]. The model was handed them as they came.
func recordedExecutions(execs []toolloop.Execution) []types.ToolExecution {
	redacted := slices.Clone(execs)
	for i := range redacted {
		redacted[i].Output = recordedOutput(redacted[i].Output, redacted[i].OutputBytes)
		redacted[i].Args = redact.Args(redacted[i].Args)
	}
	return toolExecutions(redacted)
}

// recordedOutput is a call's answer redacted whole, as a list within its share
// keeps it ([keptExecutions]). An answer past the whole list's share can be
// kept only as a row's opening ([keptRow]), so it is that opening, read off
// the redaction's ([keptOpening]) rather than redacted whole. One its run's
// log cut, outBytes long, is [recordedCut].
func recordedOutput(out string, outBytes int) string {
	if outBytes > 0 {
		return recordedCut(out, outBytes)
	}
	shown, whole := redact.Prefix(out, toolListBytes+redact.LongestMarker())
	if whole > len(shown) {
		return keptOpening(shown, whole, sandbox.MaxBridgeOutputBytes)
	}
	return shown
}

// recordedCut is the answer of an executor run's call whose log kept only its
// opening, raw, of whole bytes: what of it a reader may show
// ([sandbox.RedactedOpening]), held to a row's share, its cut stating the
// size that opening is of.
func recordedCut(out string, whole int) string {
	shown, of := sandbox.RedactedOpening(out, whole)
	return keptOpening(shown, of, sandbox.MaxBridgeOutputBytes)
}
