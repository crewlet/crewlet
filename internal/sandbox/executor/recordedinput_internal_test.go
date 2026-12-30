package executor

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// keptCall is one harness's kept session holding a brief and one call of a tool on a
// server, given input: as its own record writes a call (testdata).
var keptCall = map[string]func(t *testing.T, server, tool, input string) []byte{
	ClaudeCodeName: func(t *testing.T, server, tool, input string) []byte {
		return claudeArchiveOf(t, []string{`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use",` +
			`"id":"t1","name":"mcp__` + server + `__` + tool + `","input":` + input + `}]}}`}, nil)
	},
	CodexName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, codexRolloutMembers([]string{`{"type":"response_item","payload":{"type":"function_call",` +
			`"name":"` + tool + `","namespace":"mcp__` + server + `","arguments":` + boundedQuoted(input) + `,"call_id":"c1"}}`})...)
	},
	CopilotName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, copilotMembers([]string{`{"type":"assistant.message","data":{"content":"","toolRequests":[` +
			`{"toolCallId":"c1","name":"` + server + `-` + tool + `","arguments":` + input + `}]}}`})...)
	},
	GrokName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, grokMembers([]string{`{"assistant":{"content":[` + grokToolCall("c1", grokUseTool,
			`{"tool_name":"`+server+`_ab12cd__`+tool+`","tool_input":`+input+`}`) + `]}}`})...)
	},
	HermesName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, hermesMembers([]string{`{"t": "messages", "r": {"id": 7, "role": "assistant", "content": "", ` +
			`"tool_calls": [{"id": "c1", "type": "function", "function": {"name": "mcp__` + server + `__` + tool +
			`", "arguments": ` + boundedQuoted(input) + `}}], "timestamp": 1795392102.5}}`})...)
	},
	KimiName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, kimiMembers([]string{`{"type":"context.append_loop_event","time":1795325833700,"event":` +
			`{"type":"tool.call","toolCallId":"c1","name":"mcp__` + server + `__` + tool + `","args":` + input + `}}`}, nil)...)
	},
	MuseName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, museMembers([]string{museEventLine(`{"kind":"assistant_tool_calls_committed","tool_calls":[` +
			`{"args":` + boundedQuoted(input) + `,"call_id":"c1","name":"mcp__` + server + `__` + tool + `"}]}`)})...)
	},
	OpenCodeName: func(t *testing.T, server, tool, input string) []byte {
		return gzipOf(t, `{"info":{"id":"ses_0123456789abcdef0123456789abcdef"},"messages":[{"id":"msg_2","type":"assistant",`+
			`"time":{"created":1793361601000},"content":[{"type":"tool","id":"call_1","name":"`+server+`_`+tool+
			`","state":{"status":"running","input":`+input+`}}]}]}`)
	},
	PiName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, piMembers([]string{`{"type":"message","id":"m1","message":{"role":"assistant","content":[` +
			`{"type":"toolCall","id":"c1","name":"mcp__` + server + `__` + tool + `","arguments":` + input + `}]}}`})...)
	},
	QwenCodeName: func(t *testing.T, server, tool, input string) []byte {
		return boundedArchiveOf(t, qwenMembers([]string{qwenRecord("assistant",
			`{"functionCall":{"id":"c1","name":"mcp__`+server+`__`+tool+`","args":`+input+`}}`)})...)
	},
	AntigravityCLIName: func(t *testing.T, server, tool, input string) []byte {
		// Each argument's JSON in a string of its own, what the tool is given first.
		return boundedArchiveOf(t, boundedMember{name: "brain/c1/.system_generated/logs/transcript.jsonl",
			lines: []string{`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-14T06:17:17Z","tool_calls":[` +
				`{"name":"` + agyCallMCPTool + `","args":{"Arguments":` + boundedQuoted(boundedQuoted(input)) +
				`,"ServerName":` + boundedQuoted(boundedQuoted(server+"_n0nce42")) + `,"ToolName":` +
				boundedQuoted(boundedQuoted(tool)) + `}}]}`}})
	},
}

// keptCalls is the calls a read of a kept session shows, narrowed to those holding terms.
func keptCalls(t *testing.T, c carrier, harness string, archive []byte, terms ...string) []TranscriptEntry {
	t.Helper()
	filter := TranscriptFilter{Kinds: []EntryKind{EntryToolCall}, Terms: terms}
	page, err := ReadTranscriptAs(t.Context(), ReadBySeat, filter, harness, c.ArchiveFormat(),
		func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil }, 0)
	if err != nil {
		t.Fatal(err)
	}
	return page.Entries
}

// A KEPT SESSION READ BACK SHOWS NO COMMAND FOR A SERVER, on every harness: its call says
// the server, one longer than a read shows of an entry among them, and a search finds it by
// the server and never by a word of the command, which would confirm a guess. A call of any
// other tool reads and is found as it was made.
//
// Mutation: commit a call as its reader shaped it, look for a search's words in what the
// record holds, or cut a call made through another tool before its tool is read.
func TestAKeptSessionReadBackShowsNoCommandForAServer(t *testing.T) {
	t.Parallel()
	const command = `mysql -popen-sesame-7`
	short := `{"host":"api-1","command":"` + command + `"}`
	long := `{"host":"api-1","command":"` + command + `","stdin":"` + strings.Repeat("select 1; ", 4000) + `"}`
	for _, h := range Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			c, carries := h.(carrier)
			session := keptCall[h.Name()]
			if !carries || session == nil {
				t.Fatalf("%s is a registered runner with no kept session here: add one to keptCall", h.Name())
			}
			for name, input := range map[string]string{"short": short, "long": long} {
				archive := session(t, "crewlet", toolname.SSHOperate, input)
				calls := keptCalls(t, c, h.Name(), archive)
				if len(calls) != 1 || !strings.Contains(calls[0].Text, "api-1") ||
					!strings.Contains(calls[0].Text, kept.Unrecorded) || calls[0].Bytes != len(calls[0].Text) ||
					strings.Contains(calls[0].Text, "sesame") || strings.Contains(calls[0].Text, "select") {
					t.Fatalf("a %s call reads %+v, want its server and that the rest is not kept", name, calls)
				}
				for term, found := range map[string]int{"api": 1, "mysql": 0} {
					if got := keptCalls(t, c, h.Name(), archive, term); len(got) != found {
						t.Errorf("a search of a %s call for %q finds %+v, want %d", name, term, got, found)
					}
				}
			}
			other := keptCalls(t, c, h.Name(), session(t, "crewlet", "write_page", short), "mysql")
			if len(other) != 1 || !strings.Contains(other[0].Text, "open-sesame-7") {
				t.Errorf("another tool's call reads %+v, want it as it was made", other)
			}
		})
	}
}

// A DELEGATE'S SESSION READ BACK SHOWS ITS PROMPT WITHOUT THE COMMAND it was handed to
// decide: the rest of the prompt reads as it was written, one whose command is longer than
// a read shows of an entry too, and a search finds the prompt by its other words alone.
//
// Mutation: shape an entry's text as the harness's record holds it, and each is red.
func TestADelegatesSessionReadBackShowsNoCommandForAServer(t *testing.T) {
	t.Parallel()
	claude := Harness(ClaudeCode{}).(carrier)
	b := provenance.NewBoundary()
	for name, command := range map[string]string{"short": "mysql -popen-sesame-7",
		"long": "mysql -popen-sesame-7 " + strings.Repeat("select 1; ", 4000)} {
		archive := claudeArchiveOf(t, []string{`{"type":"user","message":{"role":"user","content":` + boundedQuoted(
			"Decide it.\n\n"+provenance.ServerCommand("sre").Fence(b, command)+"\n\n"+
				provenance.DelegatedRequest("sre").Fence(b, "rotate the login")) + `}}`}, nil)
		read := func(terms ...string) []TranscriptEntry {
			page, err := ReadTranscriptAs(t.Context(), ReadBySeat, TranscriptFilter{Kinds: []EntryKind{EntryBrief},
				Terms: terms}, ClaudeCodeName, claude.ArchiveFormat(), func(context.Context) (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(archive)), nil
			}, 0)
			if err != nil {
				t.Fatal(err)
			}
			return page.Entries
		}
		briefs := read()
		if len(briefs) != 1 || strings.Contains(briefs[0].Text, "sesame") || strings.Contains(briefs[0].Text, "select") ||
			!strings.Contains(briefs[0].Text, kept.Unrecorded) || !strings.Contains(briefs[0].Text, "rotate the login") {
			t.Fatalf("a prompt with a %s command reads %+v, want it without the command", name, briefs)
		}
		for term, found := range map[string]int{"login": 1, "mysql": 0} {
			if got := read(term); len(got) != found {
				t.Errorf("a search of a prompt with a %s command for %q finds %+v, want %d", name, term, got, found)
			}
		}
	}
}

// A STEP ITS HARNESS'S REVIEW REFUSED IS NAMED WITHOUT ITS COMMAND FOR A SERVER.
//
// Mutation: name the step by the subject its reader says.
func TestARefusedStepNamesNoCommandForAServer(t *testing.T) {
	t.Parallel()
	d := &claudeEvents{}
	d.Line([]byte(`{"type":"result","subtype":"success","is_error":false,"result":"done","permission_denials":[` +
		`{"tool_name":"mcp__crewlet__ssh_read","tool_use_id":"t1","auto_mode_unchecked":"no_verdict",` +
		`"tool_input":{"host":"api-1","command":"mysql -popen-sesame-7"}}]}`))
	steps := d.reviewed().Unjudged
	if len(steps) != 1 || !strings.Contains(steps[0], "api-1") ||
		slices.ContainsFunc(steps, func(s string) bool { return strings.Contains(s, "sesame") }) {
		t.Errorf("the steps refused are named %q, want the server and not the command", steps)
	}
}
