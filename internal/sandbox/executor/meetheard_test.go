package executor_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/toolname"
)

// heardStream is one runner's stream as it was recorded (testdata), told of a run in
// a meet.
type heardStream struct {
	// called is the stream's lines for the call id of the tool on a server, which
	// answered answer.
	called func(id, server, tool, answer string) []string
	// handed is its line for a message handed to the run between its steps, nil where
	// the stream says nothing of one.
	handed func(note executor.HookNote) string
	// noInput is a stream that says nothing of what a server's tool was given.
	noInput bool
}

// asJSON is text as a JSON string.
func asJSON(text string) string {
	raw, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// asTextBlock is text as a tool's answer of one text block.
func asTextBlock(text string) string { return `[{"type":"text","text":` + asJSON(text) + `}]` }

// hermesAnswered is Hermes's line for what a tool answered, which shows its first
// 5,000 characters.
func hermesAnswered(id, tool, answer string) string {
	if shown := []rune(answer); len(shown) > 5000 {
		answer = string(shown[:5000]) + "..."
	}
	return `{"type":"tool_result","name":"` + tool + `","tool_call_id":"` + id + `","output":` + asJSON(answer) +
		`,"duration_ms":7,"is_error":false}`
}

// heardArgs is the arguments every call was made with, as text and as an object.
const heardArgs = `{"meet_id":"` + heardMeet + `","text":"Good, thanks.\nThe <flag> stays.","to":["r&d"]}`

// heardMeet is the meet the run is in.
const heardMeet = "0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c7a"

// heardStreams is every runner's stream, by its harness's name.
var heardStreams = map[string]heardStream{
	executor.ClaudeCodeName: {
		called: func(id, server, tool, answer string) []string {
			return []string{
				`{"type":"assistant","message":{"id":"m` + id + `","model":"claude-opus-5-6","content":[{"type":"tool_use","id":"` +
					id + `","name":"mcp__` + server + `__` + tool + `","input":` + heardArgs + `}]},"parent_tool_use_id":null}`,
				`{"type":"user","message":{"role":"user","content":[{"tool_use_id":"` + id + `","type":"tool_result","content":` +
					asTextBlock(answer) + `}]},"parent_tool_use_id":null}`,
			}
		},
		handed: func(note executor.HookNote) string {
			var out struct {
				SystemMessage string `json:"systemMessage"`
			}
			if err := json.Unmarshal([]byte(executor.HookAnswer(executor.ClaudeCodeName, "PostToolBatch", hookTake,
				[]executor.HookNote{note})), &out); err != nil {
				panic(err)
			}
			const event = "PostToolBatch says: "
			return `{"type":"system","subtype":"informational","content":` +
				asJSON(event+strings.ReplaceAll(out.SystemMessage, "\n", "\n"+event)) + `,"level":"notice"}`
		},
	},
	executor.CodexName: {
		called: func(id, server, tool, answer string) []string {
			item := `"item":{"id":"` + id + `","type":"mcp_tool_call","server":"` + server + `","tool":"` + tool +
				`","arguments":` + heardArgs
			return []string{
				`{"type":"item.started",` + item + `,"result":null,"error":null,"status":"in_progress"}}`,
				`{"type":"item.completed",` + item + `,"result":{"content":` + asTextBlock(answer) +
					`,"structured_content":null},"error":null,"status":"completed"}}`,
			}
		},
	},
	executor.OpenCodeName: {
		called: func(id, server, tool, answer string) []string {
			return []string{`{"type":"tool_use","timestamp":1795394070759,"sessionID":"ses_1","part":{"type":"tool","id":"` + id +
				`","tool":"` + server + `_` + tool + `","state":{"status":"completed","input":` + heardArgs + `,"output":` +
				asJSON(answer) + `,"metadata":{"metadata":{"truncated":false}}}}}`}
		},
	},
	executor.CopilotName: {
		called: func(id, server, tool, answer string) []string {
			return []string{
				`{"type":"tool.execution_start","data":{"toolCallId":"` + id + `","toolName":"` + server + `-` + tool +
					`","arguments":` + heardArgs + `,"mcpServerName":"` + server + `","mcpToolName":"` + tool + `","turnId":"0"}}`,
				`{"type":"tool.execution_complete","data":{"toolCallId":"` + id + `","success":true,"result":{"content":` +
					asJSON(answer) + `,"detailedContent":` + asJSON(answer) + `},"turnId":"0"}}`,
			}
		},
		handed: func(note executor.HookNote) string {
			return `{"type":"user.message","data":{"content":` + asJSON(note.Message) +
				`,"messageId":"m-1","clientTurnId":"crewlet-note:msg_1","delivery":"steering","turnId":"1"}}`
		},
	},
	executor.GrokName: {
		called: func(id, server, tool, answer string) []string {
			return []string{
				`{"type":"tool_call","toolCallId":"` + id + `","title":"use_tool","kind":"use_tool","status":"pending",` +
					`"toolName":"use_tool","rawInput":{"tool_name":"` + server + `_ab12cd__` + tool + `","tool_input":` + heardArgs +
					`},"content":[],"locations":[]}`,
				`{"type":"tool_call_update","toolCallId":"` + id + `","status":"completed","content":[],"rawOutput":{"type":"MCP",` +
					`"tool_name":"` + tool + `","server_name":"` + server + `_ab12cd","output":{"OkayOutput":` + asJSON(answer) +
					`}},"locations":[]}`,
			}
		},
	},
	executor.HermesName: {
		called: func(id, server, tool, answer string) []string {
			return []string{
				`{"type":"tool_use","name":"mcp__` + server + `__` + tool + `","tool_call_id":"` + id + `","input":` + heardArgs + `}`,
				hermesAnswered(id, "mcp__"+server+"__"+tool, `{"result": `+asJSON(answer)+`}`),
			}
		},
	},
	executor.KimiName: {
		called: func(id, server, tool, answer string) []string {
			item := `"item":{"type":"tool_call","item_id":"` + id + `","step_index":1,"name":"mcp__` + server + `__` + tool + `"`
			return []string{
				`{"type":"item.started","turn_id":"t_1",` + item + `,"status":"running","stage":"input","input_text":` +
					asJSON(heardArgs) + `},"agent_id":"main"}`,
				`{"type":"item.ended","turn_id":"t_1",` + item + `,"status":"ended","input":` + heardArgs +
					`,"outcome":"completed","output":` + asJSON(answer) + `},"agent_id":"main"}`,
			}
		},
		handed: func(note executor.HookNote) string {
			return `{"type":"item.ended","turn_id":"t_2","item":{"type":"user_message","item_id":"crewlet-note-1","status":"ended",` +
				`"outcome":"completed","text":` + asJSON(note.Message) + `},"agent_id":"main"}`
		},
	},
	executor.MuseName: {
		called: func(id, server, tool, answer string) []string {
			name := "mcp__" + server + "__" + tool
			return []string{
				museLine("task.lifecycle.proposed", `{"event":{"kind":"proposed","task_id":"task_`+id+`","task_kind":"tool.`+name+`"}}`),
				museLine("task.lifecycle.side_effect_intent", `{"event":{"kind":"side_effect_intent","idempotency_key":"tool:call_`+
					id+`","operation":"tool:`+name+`","task_id":"task_`+id+`"}}`),
				museLine("tool.result", `{"call_id":"call_`+id+`","correlation_facts":{"outcome":"success","tool_name":"`+name+
					`"},"kind":"tool_result","run_stream":{"id":"r-1","kind":"run"},"text":`+asJSON(answer)+`}`),
			}
		},
		noInput: true,
	},
	executor.QwenCodeName: {
		called: func(id, server, tool, answer string) []string {
			update := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1","update":{"toolCallId":"` + id + `",`
			meta := `"_meta":{"toolName":"mcp__` + server + `__` + tool + `","provenance":"mcp","serverId":"` + server + `"}}}}`
			return []string{
				update + `"sessionUpdate":"tool_call","status":"pending","title":"` + tool + `","content":[],"rawInput":{},` + meta,
				update + `"sessionUpdate":"tool_call_update","status":"in_progress","content":[],"rawInput":` + heardArgs + `,` + meta,
				update + `"sessionUpdate":"tool_call_update","status":"completed","content":[{"type":"content","content":` +
					`{"type":"text","text":` + asJSON(answer) + `}}],"rawOutput":` + asJSON(answer) + `,` + meta,
			}
		},
		handed: func(note executor.HookNote) string {
			return `{"type":"crewlet_qwen_note","id":"note-1","message":` + asJSON(note.Message) + `}`
		},
	},
	executor.PiName: {
		called: func(id, server, tool, answer string) []string {
			return []string{
				`{"type":"tool_execution_start","toolCallId":"` + id + `","toolName":"mcp__` + server + `__` + tool + `","args":` + heardArgs + `}`,
				`{"type":"tool_execution_end","toolCallId":"` + id + `","toolName":"mcp__` + server + `__` + tool + `","result":{"content":` +
					asTextBlock(answer) + `,"details":{"server":"` + server + `","tool":"` + tool + `"}},"isError":false,"durationMs":7}`,
			}
		},
		handed: func(note executor.HookNote) string {
			return `{"type":"entry_appended","entry":{"type":"custom_message","customType":"crewlet-note","content":` +
				asJSON(note.Message) + `,"display":false,"details":{"inbox":"inbox-1"},"id":"d99abf6e"}}`
		},
	},
	executor.AntigravityCLIName: {
		called: func(id, server, tool, answer string) []string {
			step := func(state, output string) string {
				return `{"event":"step_update","step_update":{"conversation_id":"c-1","step_index":` + id + `,"state":"` + state +
					`","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"Arguments":` +
					asJSON(heardArgs) + `,"ServerName":"` + server + `_n0nce42","ToolName":"` + tool + `"}` + output + `}}}`
			}
			return []string{step("ACTIVE", ""), step("DONE", `,"output":`+asJSON(answer))}
		},
	},
}

// heardAnswer is what one of a meet's tools answers a run (internal/agent/builtin,
// whose own test reads its real answers): what the seat lead said, then Crewlet's
// word, then the answer seat to the outcome.
func heardAnswer(lead, crewlet, reason string) string {
	b := provenance.NewBoundary()
	fence := func(kind iam.ActorKind, by, words string) string {
		return asJSON(provenance.Fence(b, provenance.SourceMeetMessage, provenance.TrustColleague,
			[]provenance.Author{{Kind: kind, Seat: by}}, words))
	}
	return `{"meet_id":"` + heardMeet + `","wait":"messages","messages":[{"seq":2,"from":"lead","text":` +
		fence(iam.ActorAgent, "lead", lead) + `},{"seq":3,"text":` + fence(iam.ActorSystem, "", crewlet) +
		`}],"answers":[{"seat":"qa","verdict":"object","reason":` + fence(iam.ActorAgent, "qa", reason) +
		`},{"seat":"ops","verdict":"confirm"}],"next":"Weigh what they said."}`
}

// heardLines is the transcript's lines of what the run heard, of lines fed in order.
func heardLines(h executor.Harness, lines ...string) (heard, rest []string) {
	dec := h.Events()
	for _, line := range lines {
		dec.Line([]byte(line))
	}
	for l := range strings.Lines(dec.Result().Transcript) {
		if l = strings.TrimSuffix(l, "\n"); strings.HasPrefix(l, "[heard ") {
			heard = append(heard, l)
		} else {
			rest = append(rest, l)
		}
	}
	return heard, rest
}

// heardStreamOf is h's stream, failing the case where it has none.
func heardStreamOf(t *testing.T, h executor.Harness) heardStream {
	t.Helper()
	stream, ok := heardStreams[h.Name()]
	if !ok {
		t.Fatalf("%s is a registered runner with no stream here: add one to heardStreams", h.Name())
	}
	return stream
}

// WHAT A COLLEAGUE SAID IN A MEET IS IN THE TRANSCRIPT OF THE RUN THAT HEARD IT, on
// every registered runner: each message its call waited for, under its writer's key and
// whole, Crewlet's own word under none, and each answer to an outcome; numbered through
// the run, never fenced, no credential in it. A meet read again, a call that failed and
// another server's tool of the same name add nothing, as no other answer does.
//
// Mutation: drop the call of answeredInMeet from any runner's result branch, or count
// the messages of each answer afresh.
func TestWhatAColleagueSaidInAMeetIsInTheTranscriptOfTheRunThatHeardIt(t *testing.T) {
	t.Parallel()
	secret := redacttest.Shapes()[slices.IndexFunc(redacttest.Shapes(), func(s redacttest.Shape) bool {
		return s.Name == "github-token"
	})].Sample
	first := heardAnswer("Keep the flag.\n\nIt goes with "+secret+" in the next release.", "ops left the meet.",
		"not before Friday")
	want := []string{
		"[heard 1 lead] Keep the flag.", "[heard 1 lead]", "[heard 2] ops left the meet.",
		"[heard 3 qa] objected to the outcome: not before Friday", "[heard 4 ops] confirmed the outcome",
	}
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			stream := heardStreamOf(t, h)
			heard, _ := heardLines(h, append(stream.called("1", "crewlet", toolname.WaitInMeet, first),
				stream.called("2", "crewlet", toolname.CloseMeet, heardAnswer("Agreed.", "Closed.", "too soon"))...)...)
			if len(heard) != 10 {
				t.Fatalf("the run heard %d lines, want 10:\n%s", len(heard), strings.Join(heard, "\n"))
			}
			if strings.Contains(strings.Join(heard, "\n"), secret) || !strings.HasPrefix(heard[2], "[heard 1 lead] It goes with ") {
				t.Errorf("the message's last line reads %q", heard[2])
			}
			if got := append(heard[:2:2], heard[3:6]...); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("the run heard\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if heard[6] != "[heard 5 lead] Agreed." {
				t.Errorf("the next call's first message reads %q, want the run's fifth", heard[6])
			}
			for what, lines := range map[string][]string{
				"a meet read again":     stream.called("1", "crewlet", toolname.ReadMeet, first),
				"another server's tool": stream.called("1", "acme", toolname.WaitInMeet, first),
				"an answer of no meet":  stream.called("1", "crewlet", toolname.WaitInMeet, `{"messages":[{"from":"lead","text":"x"}]}`),
				"a refusal":             stream.called("1", "crewlet", toolname.WaitInMeet, "That meet is closed."),
			} {
				if heard, _ = heardLines(h, lines...); len(heard) > 0 {
					t.Errorf("%s was heard:\n%s", what, strings.Join(heard, "\n"))
				}
			}
		})
	}
}

// heardCut is the note under an answer whose harness showed only its start.
const heardCut = "[note] the harness showed only the start of this answer: what else the run heard is not here"

// AN ANSWER A HARNESS CUTS SHORT IS HEARD AS FAR AS IT GOES, wherever it is cut: each
// message and each answer that is there whole, none in part, and a note that there may
// be more until all the run heard is there. One that shows no meet yet says nothing.
//
// Mutation: read the answer only where it is whole, drop the note, or say it where only
// the engine's own words after what was heard are cut.
func TestAnAnswerCutShortIsHeardAsFarAsItGoes(t *testing.T) {
	t.Parallel()
	claude := executor.Registered()[slices.Index(executor.Names(), executor.ClaudeCodeName)]
	stream := heardStreamOf(t, claude)
	next := heardAnswer("Keep the flag.\nIt stays.", "ops left the meet.", "not before Friday")
	// By the key the engine's own words open on, after what was heard.
	for after, answer := range map[string]string{
		`"next"`:         next,
		`"not_answered"`: strings.Replace(next, `"next"`, `"not_answered":["pm"],"next"`, 1),
	} {
		t.Run(after, func(t *testing.T) {
			t.Parallel()
			before := func(what string) int {
				at := strings.Index(answer, what)
				if at < 0 {
					t.Fatalf("the answer holds no %s:\n%s", what, answer)
				}
				return at
			}
			// Where each thing the run heard is whole, and the lines heard by then.
			heardBy := []struct{ at, lines int }{
				{0, 0}, {before(`,{"seq":3`), 2}, {before(`],"answers"`), 3}, {before(`,{"seat":"ops"`), 4}, {before(`],` + after), 5},
			}
			meet, over := before(`,"wait"`), before(after)+len(after)
			var whole []string
			for cut := len(answer); cut >= 0; cut-- {
				heard, rest := heardLines(claude, stream.called("1", "crewlet", toolname.WaitInMeet, answer[:cut])...)
				if cut == len(answer) {
					if whole = heard; len(whole) != 5 {
						t.Fatalf("the whole answer is heard as %d lines, want 5:\n%s", len(whole), strings.Join(whole, "\n"))
					}
				}
				for heardBy[len(heardBy)-1].at > cut {
					heardBy = heardBy[:len(heardBy)-1]
				}
				if want := whole[:heardBy[len(heardBy)-1].lines]; !slices.Equal(heard, want) {
					t.Fatalf("cut to %q the answer is heard as\n%s\nwant\n%s", answer[:cut], strings.Join(heard, "\n"),
						strings.Join(want, "\n"))
				}
				if said, want := slices.Contains(rest, heardCut), cut >= meet && cut < over; said != want {
					t.Fatalf("cut to %q the transcript says it is cut: %t, want %t", answer[:cut], said, want)
				}
			}
		})
	}
}

// A LONG ANSWER IS HEARD TOO, eight messages at their longest: whole on every runner
// but the one whose stream shows an answer's first characters alone, which hears those
// it shows and says there may be more.
//
// Mutation: read nothing of an answer Hermes cut.
func TestALongAnswerIsHeardAsFarAsItsHarnessShowsIt(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	var messages, want []string
	for i := range 8 {
		words := "Point " + strconv.Itoa(i+1) + ":" + strings.Repeat(" the flag \"dry\" stays é", 40)
		messages = append(messages, `{"seq":`+strconv.Itoa(i+2)+`,"from":"lead","text":`+asJSON(provenance.Fence(b,
			provenance.SourceMeetMessage, provenance.TrustColleague, []provenance.Author{{Kind: iam.ActorAgent, Seat: "lead"}},
			words))+`}`)
		want = append(want, "[heard "+strconv.Itoa(i+1)+" lead] "+words)
	}
	answer := `{"meet_id":"` + heardMeet + `","wait":"messages","messages":[` + strings.Join(messages, ",") + `],"next":"Weigh it."}`
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			want, cut := want, false
			if h.Name() == executor.HermesName {
				want, cut = want[:3], true
			}
			heard, rest := heardLines(h, heardStreamOf(t, h).called("1", "crewlet", toolname.WaitInMeet, answer)...)
			if !slices.Equal(heard, want) {
				t.Errorf("the run heard %d messages, want %d:\n%s", len(heard), len(want), strings.Join(heard, "\n"))
			}
			if got := slices.Contains(rest, heardCut); got != cut {
				t.Errorf("the transcript says the answer is cut: %t, want %t", got, cut)
			}
		})
	}
}

// WHAT A RUN SAYS IN A MEET LEADS THE CALL IT SAYS IT WITH, as a command leads a
// shell's, on every registered runner whose stream says what a call was given: its words
// whole, then the rest of its input. A tool that says nothing in a meet shows its input
// as any other does, and so does another server's.
//
// Mutation: show the call's input as it was given, or drop what it held beside the words.
func TestWhatARunSaysInAMeetLeadsItsCall(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			stream := heardStreamOf(t, h)
			_, said := heardLines(h, stream.called("1", "crewlet", toolname.SpeakInMeet, "Sent.")...)
			_, waited := heardLines(h, stream.called("1", "crewlet", toolname.WaitInMeet, "Nobody spoke.")...)
			_, other := heardLines(h, stream.called("1", "acme", toolname.SpeakInMeet, "Sent.")...)
			if stream.noInput {
				if len(said) != 2 || !strings.HasSuffix(said[0], toolname.SpeakInMeet) {
					t.Errorf("a call whose input the stream does not say reads %q", said)
				}
				return
			}
			want := []string{"[input 1] Good, thanks.", "[input 1] The <flag> stays.",
				`[input 1] {"meet_id":"` + heardMeet + `","to":["r&d"]}`}
			if len(said) != 5 || !strings.HasSuffix(said[0], toolname.SpeakInMeet+": Good, thanks. (+2 more line(s))") ||
				strings.Join(said[1:4], "\n") != strings.Join(want, "\n") {
				t.Errorf("a run's words in a meet read\n%s\nwant them to lead the call", strings.Join(said, "\n"))
			}
			for what, lines := range map[string][]string{"a wait": waited, "another server's call": other} {
				if len(lines) == 0 || !strings.Contains(lines[0], `: {"meet_id":"`) {
					t.Errorf("%s reads\n%s\nwant its input as it was given", what, strings.Join(lines, "\n"))
				}
			}
		})
	}
}

// meetWake is a message lead said in the meet, as the engine hands it to a run at work.
func meetWake(words string) executor.HookNote {
	return executor.HookNote{Writers: []string{"Lead Engineer"}, Message: prompts.WakeMessage(steer.Wake{ID: "w-1",
		By: "lead", ByKind: iam.ActorAgent, Name: "Lead Engineer", Relation: steer.RelationColleague, Meet: heardMeet, Seq: 4,
		Label: provenance.Label{Source: provenance.SourceMeetMessage, Trust: provenance.TrustColleague,
			Authors: []provenance.Author{{Kind: iam.ActorAgent, Seat: "lead"}}},
		At: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), Text: words}, provenance.NewBoundary(), "")}
}

// A MESSAGE HANDED TO A RUN AT WORK IS HEARD THERE TOO, where its harness's stream says
// it was handed one: whose it is, then its words, whole. A person's note is no meet's,
// whatever its writer pasted into it, and a runner whose stream says nothing shows none.
//
// Mutation: leave the words off the hook's line (hookMeetWords), or read them out of a
// person's note.
func TestAMeetsMessageHandedToARunAtWorkIsHeardInItsTranscript(t *testing.T) {
	t.Parallel()
	wake := meetWake("Keep the flag.\n\nIt goes in the next release.")
	want := []string{"[heard 1 lead] Keep the flag.", "[heard 1 lead]", "[heard 1 lead] It goes in the next release."}
	pasted := executor.HookNote{By: "ada", Message: prompts.SteerMessage("ada", "See this:\n"+wake.Message)}
	for _, h := range executor.Registered() {
		stream := heardStreamOf(t, h)
		if stream.handed == nil {
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			heard, rest := heardLines(h, stream.handed(wake))
			if strings.Join(heard, "\n") != strings.Join(want, "\n") {
				t.Errorf("the run heard\n%s\nwant\n%s", strings.Join(heard, "\n"), strings.Join(want, "\n"))
			}
			if len(rest) != 1 || !strings.HasPrefix(rest[0], "[steer] ") || !strings.Contains(rest[0], "Lead Engineer") ||
				strings.Contains(rest[0], "more line") {
				t.Errorf("beside the words the transcript says %q, want one line naming whose they are", rest)
			}
			heard, rest = heardLines(h, stream.handed(pasted))
			if len(heard) > 0 || len(rest) != 1 || !strings.Contains(rest[0], "ada") {
				t.Errorf("a person's note was heard as\n%s\nbeside %q", strings.Join(heard, "\n"), rest)
			}
		})
	}
}

// toldOf is what [executor.Runner.Start] writes of a meet beside a brief that hands its
// run a message of lead's there.
func toldOf(words string) string {
	return provenance.Passages(meetWake(words).Message, provenance.SourceMeetMessage)[0].Fence
}

// WHAT A BRIEF TELLS OF A MEET IS KEPT BESIDE IT, for the run's transcript to open with:
// each message whole, in the brief's order, and nothing else of the brief. A brief that
// tells of none keeps nothing.
//
// Mutation: keep the brief itself, or nothing of it.
func TestWhatABriefTellsOfAMeetIsKeptBesideIt(t *testing.T) {
	t.Parallel()
	asked, added := meetWake("Which flag?\nThe old one?"), meetWake("Or none.")
	for name, tc := range map[string]struct {
		brief string
		want  []string
	}{
		"two messages": {"Answer the lead.\n\n" + asked.Message + "\n\nThen:\n\n" + added.Message + "\n\nReport back.",
			[]string{"Which flag?\nThe old one?", "Or none."}},
		"none": {"Fix the build.", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewHermes()
			b := box(t, runner)
			if _, err := runner.Start(t.Context(), b, sandbox.RunRequest{Brief: tc.brief}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			kept, err := b.ReadFile(t.Context(), paths(b).MeetTold())
			if err != nil {
				t.Fatal(err)
			}
			var words, fences []string
			for _, p := range provenance.Passages(string(kept), provenance.SourceMeetMessage) {
				words, fences = append(words, p.Words), append(fences, p.Fence)
			}
			if !slices.Equal(words, tc.want) || strings.Join(fences, "\n") != string(kept) {
				t.Errorf("the box keeps\n%s\nwant the messages %q alone", kept, tc.want)
			}
		})
	}
}

// A RUN'S TRANSCRIPT OPENS WITH WHAT ITS BRIEF TOLD IT OF A MEET, on every registered
// runner, since no harness's stream shows its prompt: a run a call started would answer
// a question nobody reading it can see. The live view and the record say the same, and
// what the run hears after is numbered on from it.
//
// Mutations, each red: open the collection's transcript alone, or the live view's; number
// what the run hears from one again.
func TestARunsTranscriptOpensWithWhatItsBriefToldItOfAMeet(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			stream := strings.Join(heardStreamOf(t, h).called("1", "crewlet", toolname.WaitInMeet,
				heardAnswer("Keep the flag.", "ops left the meet.", "not before Friday")), "\n") + "\n"
			runner, b := reportedRun(t, h, stream)
			b.Put(paths(b).MeetTold(), toldOf("Which flag?\nThe old one?"))
			reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
			live := read(t, reading, b)
			if live.Source != sandbox.SourceTranscript || !strings.HasPrefix(live.Text,
				"[heard 1 lead] Which flag?\n[heard 1 lead] The old one?\n[tool 1] ") {
				t.Errorf("the live view, of the %s, opens\n%s", live.Source, live.Text)
			}
			if !strings.Contains(live.Text, "\n[heard 2 lead] Keep the flag.\n[heard 3] ops left the meet.\n") {
				t.Errorf("what the run heard after its brief reads\n%s", live.Text)
			}
			for name, from := range map[string]sandbox.LiveReading{"from the first byte": nil, "from the live view": reading} {
				res, _ := collectedFrom(t, runner, b, from)
				if !strings.HasPrefix(res.Transcript+"\n", live.Text) {
					t.Errorf("collected %s, the record opens\n%s\nwant what the live view showed\n%s", name,
						res.Transcript, live.Text)
				}
			}
		})
	}
}

// A HARNESS THAT SAID NOTHING STILL SHOWS WHY: what its brief told of a meet is not its
// harness speaking, so the live view stays on the error stream, and the record holds the
// error stream under what the brief told, whether the collection reads the stream from
// its first byte or goes on from the live view.
//
// Mutations, each red: add the opening as the stream begins rather than with its first
// entry ([transcriptLines.opens]); leave it out where the error stream stands in.
func TestAHarnessThatSaidNothingShowsWhyUnderWhatItsBriefToldOfAMeet(t *testing.T) {
	t.Parallel()
	const why = "error: unknown option '--output-formt'"
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			runner, b := reportedRun(t, h, "")
			p := paths(b)
			b.Put(p.MeetTold(), toldOf("Which flag?"))
			b.Put(p.Err(), why+"\n")
			b.Put(p.ExitCode(), "1")
			reading := runner.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))
			if got := read(t, reading, b); got.Source != sandbox.SourceStderr || got.Text != why+"\n" {
				t.Errorf("as it works, the live view shows the %s %q; want its error stream", got.Source, got.Text)
			}
			b.Put(p.Done(), "1")
			if got := read(t, reading, b); got.Source != sandbox.SourceStderr || !got.Finished {
				t.Errorf("once it is done, the live view shows the %s %q, finished %v; want its error stream still",
					got.Source, got.Text, got.Finished)
			}
			for name, from := range map[string]sandbox.LiveReading{"from the first byte": nil, "from the live view": reading} {
				if res, _ := collectedFrom(t, runner, b, from); res.Transcript != "[heard 1 lead] Which flag?\n"+why {
					t.Errorf("collected %s, the record is %q", name, res.Transcript)
				}
			}
		})
	}
}

// A HOOK'S LINE HOLDS A MEET'S WORDS ONLY WITHIN ITS ROOM, whole messages from the first,
// and still ends in its take's token, which the job's session confirms the messages by:
// a line past what the harness carries would lose it. The kept session reads the line's
// first line alone, since the messages are entries of their own beside it.
//
// Mutation: write every fence whatever its size, or after the token.
func TestAHooksLineHoldsAMeetsWordsWithinItsRoomAndEndsInItsTake(t *testing.T) {
	t.Parallel()
	var notes []executor.HookNote
	for i := range 12 {
		notes = append(notes, meetWake(strconv.Itoa(i)+": "+strings.Repeat("é", 900)))
	}
	var out struct {
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal([]byte(executor.HookAnswer(executor.ClaudeCodeName, "Stop", hookTake, notes)), &out); err != nil {
		t.Fatal(err)
	}
	if n := executor.UTF16Len(out.SystemMessage); n > executor.ClaudeContextBudget || !strings.HasSuffix(out.SystemMessage, " "+hookToken) {
		t.Errorf("the line is %d units of %d and ends %q", n, executor.ClaudeContextBudget,
			out.SystemMessage[max(0, len(out.SystemMessage)-60):])
	}
	held := provenance.Passages(out.SystemMessage, provenance.SourceMeetMessage)
	if len(held) == 0 || len(held) == len(notes) {
		t.Fatalf("the line holds %d of %d messages, want as many as its room holds", len(held), len(notes))
	}
	for i, p := range held {
		if !strings.HasPrefix(p.Words, strconv.Itoa(i)+": ") || strings.Count(p.Words, "é") != 900 {
			t.Errorf("message %d of the line reads %.40q", i, p.Words)
		}
	}
	const line = "12 messages about this work from Lead Engineer reached the run as it was finishing"
	sameEntries(t, readClaudeRecords(t, []string{hookSaid(t, "Stop", out.SystemMessage, "2026-10-30T12:00:03.100Z")}),
		[]shown{{kind: executor.EntryWake, text: line}})
}
