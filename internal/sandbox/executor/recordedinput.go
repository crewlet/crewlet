package executor

import (
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// A CALL IS SHOWN WITH WHAT A RECORD KEEPS OF IT ([kept.Arguments]), in the transcript
// the engine writes of a run and in a kept session as anybody reads it back. The
// harness's own file holds the whole of it, for the run that goes on from it alone.

// engineTool reports whether tool, as a harness names it, is the engine's tool called
// name: each harness joins the name of its server ([config.ToolServerName], some with a
// word of the run's own after it) and the tool's in its own way.
func engineTool(tool, name string) bool {
	return strings.Contains(tool, config.ToolServerName) && strings.HasSuffix(tool, name)
}

// leavingOut is the engine's tool that tool is, as a harness names it, where a record of
// its calls leaves words out ([kept.LeavingOut]); "" for any other.
func leavingOut(tool string) string {
	for _, name := range kept.LeavingOut() {
		if engineTool(tool, name) {
			return name
		}
	}
	return ""
}

// calledThrough is the tools two harnesses call a server's tool through, by the members
// of their input: the server's name, where it is apart from the tool's; the tool's; and
// what it is given. A stream's reader takes the call out of them as it reads
// ([agyEvents.started], [grokEvents.started]); a kept session holds them as they are.
var calledThrough = map[string]struct{ server, tool, given string }{
	agyCallMCPTool: {server: "ServerName", tool: "ToolName", given: "Arguments"},
	grokUseTool:    {tool: "tool_name", given: "tool_input"},
}

// recordedInput is input, the whole of what a call of tool was given as JSON, as a record
// keeps it, and whether a record of it leaves words out.
func recordedInput(tool, input string) (string, bool) {
	if name := leavingOut(tool); name != "" {
		return kept.ArgumentsText(name, writtenInput(input)), true
	}
	through, some := calledThrough[tool]
	var fields map[string]json.RawMessage
	if !some || json.Unmarshal([]byte(input), &fields) != nil {
		return input, false
	}
	name := leavingOut(writtenInput(string(fields[through.server])) + "/" + writtenInput(string(fields[through.tool])))
	if name == "" {
		return input, false
	}
	given := kept.ArgumentsText(name, writtenInput(string(fields[through.given])))
	if !json.Valid([]byte(given)) {
		given = `"` + given + `"` // [kept.Unrecorded], which nothing in needs escaping
	}
	fields[through.given] = json.RawMessage(given)
	out, err := plainjson.Marshal(fields, "")
	if err != nil {
		return kept.Unrecorded, true
	}
	return string(out), true
}

// handsCommand reports whether an entry of kind is a brief that hands the run a command for a
// server to decide: the run's own, the one text of its record the engine writes. What a
// tool answered, what the model wrote and what a subagent was told read as they stand,
// whatever they spell.
func (b *transcriptBuilder) handsCommand(kind EntryKind) bool {
	return b.filter.decides && kind == EntryBrief && b.thread == ""
}

// recordedBrief is such a brief as a record keeps it: without the command. A brief tells its
// task before any words nobody fenced (internal/agent/runner), so the first fence of a
// command in it is the engine's, and what stands under that token alone is left out. It is
// far inside [TranscriptValueMaxBytes], since a held call's arguments are at most
// [sandbox.MaxHeldArgsBytes], so a text streamed past the bound is no such brief.
func recordedBrief(text string) string {
	of := provenance.BoundaryOf(text, provenance.SourceServerCommand)
	return provenance.Without(text, of, provenance.SourceServerCommand, kept.Unrecorded)
}

// writtenInput is input itself, or the text it is where it is a JSON string: a harness may
// write its model's arguments as one, and Antigravity CLI's record each as one in another.
func writtenInput(input string) string {
	for {
		var written string
		if json.Unmarshal([]byte(input), &written) != nil {
			return input
		}
		input = written
	}
}

// recordedSubject is subject, what a call of tool worked on as its harness's reader
// says it, or its input as a record keeps it where one leaves words of it out.
func recordedSubject(tool, subject string, input []byte) string {
	if recorded, left := recordedInput(tool, string(input)); left {
		return recorded
	}
	return subject
}

// recorded is p, an entry of a kept session, with a call's input as a record keeps it:
// as far as the text p is cut to reads. A SEARCH FINDS NOTHING BY WHAT IS LEFT OUT,
// where a match would tell that a word is in it, so p is passed over unless what it
// shows still holds the filter's terms.
func (b *transcriptBuilder) recorded(p pendingEntry) pendingEntry {
	name := leavingOut(p.entry.Tool)
	if p.passed || p.entry.Kind != EntryToolCall || name == "" {
		return p
	}
	input := kept.Unrecorded
	if p.textFrom == 0 {
		input = kept.ArgumentsText(name, writtenInput(p.entry.Text))
	}
	if b.matching(p.entry.Kind) {
		own := redact.OwnWords(strings.ReplaceAll(input, kept.Unrecorded, ""))
		if _, all := readingOf(p.entry.Kind).FindIn(own, b.filter.Terms); !all {
			return pendingEntry{passed: true}
		}
	}
	p.entry.Text, p.entry.Bytes, p.entry.Cut, p.textFrom = input, len(input), false, 0
	return p
}
