package wiretest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
)

// spoken is one API as a harness speaks it: where it asks, how it asks for a
// stream, one conversation in its shape, and the keys its replies state a
// call's arguments and the two counts under.
type spoken struct {
	path, stream       string
	conversation       string
	arguments, in, out string
}

// The conversation of every case: standing rules, a brief, a shell call and
// its output, an answer, and a second message.
var spokenAPIs = map[wiretest.API]spoken{
	wiretest.Messages: {
		path: "/v1/messages", stream: "/v1/messages",
		conversation: `{"model":"m","stream":STREAM,"system":[{"type":"text","text":"the rules"}],"messages":[
			{"role":"user","content":"the brief"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","input":{"command":"true"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"the output"}]}]},
			{"role":"assistant","content":[{"type":"text","text":"the answer"}]},
			{"role":"user","content":[{"type":"text","text":"go on"}]}],
			"tools":[{"name":"bash","input_schema":SCHEMA},{"name":"mcp__crewlet__read","input_schema":{}}]}`,
		arguments: "input", in: "input_tokens", out: "output_tokens",
	},
	wiretest.Completions: {
		path: "/v1/chat/completions", stream: "/v1/chat/completions",
		conversation: `{"model":"m","stream":STREAM,"messages":[{"role":"system","content":"the rules"},
			{"role":"user","content":[{"type":"text","text":"the brief"}]},
			{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"bash","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"t1","content":"the output"},
			{"role":"assistant","content":"the answer"},{"role":"user","content":"go on"}],
			"tools":[{"type":"function","function":{"name":"bash","parameters":SCHEMA}},
			{"type":"function","function":{"name":"mcp__crewlet__read","parameters":{}}}]}`,
		arguments: "arguments", in: "prompt_tokens", out: "completion_tokens",
	},
	wiretest.Responses: {
		path: "/v1/responses", stream: "/v1/responses",
		conversation: `{"model":"m","stream":STREAM,"instructions":"the rules","input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"the brief"}]},
			{"type":"function_call","call_id":"t1","name":"bash","arguments":"{}"},
			{"type":"function_call_output","call_id":"t1","output":"the output"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"the answer"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}],
			"tools":[{"type":"function","name":"bash","parameters":SCHEMA},
			{"type":"namespace","name":"mcp__crewlet","tools":[{"type":"function","name":"read","parameters":{}}]}]}`,
		arguments: "arguments", in: "input_tokens", out: "output_tokens",
	},
	wiretest.Gemini: {
		path: "/v1beta/models/m:generateContent", stream: "/v1beta/models/m:streamGenerateContent",
		conversation: `{"systemInstruction":{"parts":[{"text":"the rules"}]},"contents":[
			{"role":"user","parts":[{"text":"the brief"}]},
			{"role":"model","parts":[{"functionCall":{"name":"bash","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"bash","response":{"output":"the output"}}}]},
			{"role":"model","parts":[{"text":"the answer"}]},{"role":"user","parts":[{"text":"go on"}]}],
			"tools":[{"functionDeclarations":[{"name":"bash","parametersJsonSchema":SCHEMA},{"name":"mcp__crewlet__read"}]}]}`,
		arguments: "args", in: "promptTokenCount", out: "candidatesTokenCount",
	},
}

// shellSchema is a shell's arguments with one it requires beside the command.
const shellSchema = `{"properties":{"command":{"type":"string"},"wait":{"type":"integer"},"note":{"type":"string"}},` +
	`"required":["command","wait"]}`

func (s spoken) ask(stream string) string {
	return strings.NewReplacer("STREAM", stream, "SCHEMA", shellSchema).Replace(s.conversation)
}

// ONE CONVERSATION READS THE SAME OVER EVERY API, or a script written once
// would be another model on each harness.
//
// Mutation: file a Responses `function_call_output` as the person's words.
func TestAConversationReadsTheSameOverEveryAPI(t *testing.T) {
	t.Parallel()
	for api, s := range spokenAPIs {
		t.Run(string(api), func(t *testing.T) {
			t.Parallel()
			server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{Text: "ok"} })
			post(t, server.URL+s.path, s.ask("false"))
			asked := server.Asked()
			if len(asked) != 1 {
				t.Fatalf("the server answered %d requests, want 1", len(asked))
			}
			r := asked[0].Request
			if r.API != api || r.Model != "m" || r.System != "the rules" {
				t.Errorf("read as %q for %q under %q", r.API, r.Model, r.System)
			}
			if want := []string{"the brief", "go on"}; !slices.Equal(r.Prompts, want) {
				t.Errorf("the person said %q, want %q", r.Prompts, want)
			}
			if !r.Answered("the answer") || r.Answered("the output") || !r.Brought("the output") || len(r.Results) != 1 {
				t.Errorf("the model answered %q and its calls brought %q", r.Answers, r.Results)
			}
			if r.Failed != 0 {
				t.Errorf("%d results read as errors, and none is marked one", r.Failed)
			}
			shell, ok := r.Shell()
			if want := map[string]any{"command": "ls", "wait": 1}; !ok || !reflect.DeepEqual(shell.Run("ls").Args, want) {
				t.Errorf("the shell's call takes %v (%t), want %v", shell.Run("ls").Args, ok, want)
			}
			if _, ok = r.ServerTool("crewlet", "read", nil); !ok {
				t.Errorf("the server's tool is not among %+v", r.Tools)
			}
		})
	}
}

// A RESULT MARKED AN ERROR IS A RESULT STILL, counted apart: a step its harness refused is
// one its model asks for again.
//
// Mutation: count every result, or leave a marked one out of them.
func TestAResultMarkedAnErrorIsCounted(t *testing.T) {
	t.Parallel()
	server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{Text: "ok"} })
	post(t, server.URL+"/v1/messages", `{"model":"m","messages":[{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"t1","content":"refused","is_error":true},
		{"type":"tool_result","tool_use_id":"t2","content":"the output","is_error":false}]}]}`)
	r := server.Asked()[0].Request
	if want := []string{"refused", "the output"}; !slices.Equal(r.Results, want) || r.Failed != 1 {
		t.Errorf("its calls brought %q, %d of them marked an error, want %q and 1", r.Results, r.Failed, want)
	}
}

// A CALL THAT BROUGHT NOTHING WAS ANSWERED, over every API: a script tells its place by the
// calls answered, and one passed over is made for ever.
//
// Mutation: keep only a result that says something.
func TestAResultThatSaysNothingIsCounted(t *testing.T) {
	t.Parallel()
	for api, s := range spokenAPIs {
		server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{Text: "ok"} })
		post(t, server.URL+s.path, strings.Replace(s.ask("false"), "the output", "", 1))
		if r := server.Asked()[0].Request; len(r.Results) != 1 || r.Brought("the output") {
			t.Errorf("%s: its one call brought %q, want one result that says nothing", api, r.Results)
		}
	}
}

// ANOTHER AGENT'S MESSAGE IS WHAT IT WAS TOLD, sealed or not, and an agent whose conversation
// goes on from its caller's has made only the calls answered since its own brief.
//
// Mutation: pass over `agent_message`, or a sealed part, or count every result it holds.
func TestAnAgentsStepsAreThoseSinceItsBrief(t *testing.T) {
	t.Parallel()
	server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{Text: "ok"} })
	post(t, server.URL+"/v1/responses", `{"model":"m","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"the brief"}]},
		{"type":"function_call_output","call_id":"t1","output":"one"},
		{"type":"custom_tool_call_output","call_id":"t2","output":"two"},
		{"type":"agent_message","author":"/root","recipient":"/root/kid","content":[{"type":"input_text","text":"Payload:\n"},
			{"type":"encrypted_content","encrypted_content":"its own brief"}]},
		{"type":"function_call_output","call_id":"t3","output":"three"}]}`)
	r := server.Asked()[0].Request
	if want := []string{"the brief", "Payload:\nits own brief"}; !slices.Equal(r.Prompts, want) {
		t.Errorf("it was told %q, want %q", r.Prompts, want)
	}
	for words, want := range map[string]int{"the brief": 3, "its own brief": 1, "unsaid": 3} {
		if got := r.Since(words); got != want {
			t.Errorf("%d of its calls were answered since it was told %q, want %d", got, words, want)
		}
	}
}

// A SERVER'S TOOL IS CALLED THE WAY THE REQUEST OFFERS IT: a tool of its own, or
// one that calls any server's by name, whatever its harness spells the
// arguments.
//
// Mutation: look for the server's tool by its own name alone, and a harness
// that offers one tool for every server's is never asked to call any.
func TestAServersToolIsCalledTheWayItIsOffered(t *testing.T) {
	t.Parallel()
	args := map[string]any{"why": "asked"}
	general := func(name, server, tool, arguments, kind string) wiretest.Tool {
		return wiretest.Tool{Name: name, Schema: wiretest.Schema{Required: []string{server, tool}, Properties: map[string]wiretest.Property{
			server: {Type: "string"}, tool: {Type: "string"}, arguments: {Type: kind}}}}
	}
	for name, c := range map[string]struct {
		offered wiretest.Tool
		called  bool
		args    map[string]any
	}{
		"of its own":           {wiretest.Tool{Name: "mcp__crewlet__read"}, true, args},
		"through one for all":  {general("CallMcpTool", "server", "toolName", "arguments", "object"), true, map[string]any{"server": "crewlet", "toolName": "read", "arguments": args}},
		"its arguments a text": {general("call_mcp_tool", "ServerName", "ToolName", "Arguments", "STRING"), true, map[string]any{"ServerName": "crewlet", "ToolName": "read", "Arguments": `{"why":"asked"}`}},
		"not at all":           {wiretest.Tool{Name: "bash"}, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call, ok := wiretest.Request{Tools: []wiretest.Tool{c.offered}}.ServerTool("crewlet", "read", args)
			if ok != c.called || !reflect.DeepEqual(call.Args, c.args) {
				t.Errorf("called %t with %v, want %t with %v", ok, call.Args, c.called, c.args)
			}
		})
	}
	whole := wiretest.Tool{Name: "read", Namespace: "mcp__crewlet"}.Whole()
	if whole.Name != "mcp__crewlet__read" || whole.Namespace != "" {
		t.Errorf("under its whole name the tool is %+v", whole)
	}
}

// A REPLY REACHES A HARNESS AS ITS API SENDS ONE, streamed or whole: a call by
// its tool's name with its arguments, words as text, and both token counts.
//
// Mutation: leave the usage out of a stream's last event, which a harness
// charges nothing for.
func TestAReplyIsStatedAsItsAPIStatesOne(t *testing.T) {
	t.Parallel()
	for api, s := range spokenAPIs {
		for _, stream := range []string{"true", "false"} {
			t.Run(string(api)+" streamed "+stream, func(t *testing.T) {
				t.Parallel()
				path := s.path
				if stream == "true" {
					path = s.stream
				}
				var calls bool
				server := wiretest.Serve(t, "m", func(r wiretest.Request) wiretest.Reply {
					shell, _ := r.Shell()
					if calls {
						return wiretest.Reply{Calls: []wiretest.Call{shell.Run("ls")}, In: 11, Out: 5}
					}
					return wiretest.Reply{Text: "the last words", In: 13, Out: 7}
				})
				said := post(t, server.URL+path, s.ask(stream))
				if !states(said, "text", "the last words") && !states(said, "content", "the last words") {
					t.Errorf("no words among %v", said)
				}
				if !states(said, s.in, 13.0) || !states(said, s.out, 7.0) {
					t.Errorf("no counts of 13 and 7 among %v", said)
				}
				calls = true
				called := post(t, server.URL+path, s.ask(stream))
				arguments := map[string]any{"command": "ls", "wait": 1.0}
				if !states(called, "name", "bash") || !states(called, s.arguments, arguments) && !states(called, "partial_json", arguments) {
					t.Errorf("no call of bash with %v among %v", arguments, called)
				}
				if !states(called, s.in, 11.0) || !states(called, s.out, 5.0) {
					t.Errorf("no counts of 11 and 5 among %v", called)
				}
			})
		}
	}
}

// insideCode is a conversation as Codex 0.180.0 asks its own models one: its
// rules and its tools beside what was said, and each tool declared in the
// description of the one that runs JavaScript.
const insideCode = `{"model":"m","stream":STREAM,"input":[
	{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","tools":[
		{"type":"custom","name":"exec","description":DESCRIPTION,"format":{"type":"grammar"}},
		{"type":"function","name":"wait","parameters":{}}]},{"type":"web_search"}]},
	{"type":"message","role":"developer","content":[{"type":"input_text","text":"the rules"}]},
	{"type":"message","role":"user","content":[{"type":"input_text","text":"the brief"}]},
	{"type":"custom_tool_call","call_id":"t1","name":"exec","input":"text(await tools.shell_command({}))"},
	{"type":"custom_tool_call_output","call_id":"t1","output":[{"type":"input_text","text":"Script completed"},
		{"type":"input_text","text":"the output"}]}]}`

const insideCodeTools = "Run JavaScript code to orchestrate/compose tool calls\n- All nested tools are available on " +
	"the global `tools` object, for example `await tools.exec_command(...)`.\n\n" +
	"### `apply_patch`\nPatches files.\n\nexec tool declaration:\n```ts\n" +
	"declare const tools: { apply_patch(input: string): Promise<unknown>; };\n```\n\n" +
	"### `shell_command`\nRuns a command.\n\nexec tool declaration:\n```ts\ndeclare const tools: { shell_command(args: {\n" +
	"  // The command, as `sh -c` takes one; never {\"nested\": this};\n  command: string;\n" +
	"  env?: Array<{ name: string; value: string; }>;\n  mode: \"plain\" | \"raw\";\n  // In seconds.\n  wait: number;\n" +
	"}): Promise<{ output: string; }>; };\n```\n\n## mcp__crewlet\nThe seat's.\n\n### `mcp__crewlet__read`\nReads.\n\n" +
	"exec tool declaration:\n```ts\ndeclare const tools: { mcp__crewlet__read(args: { why?: string; }): Promise<CallToolResult>; };\n```"

// A TOOL INSIDE ANOTHER'S CODE IS OFFERED, AND CALLED BY CODE, or a harness that
// hands its own models every tool that way is held on a stranger's path alone.
//
// Mutation: read only the request's own list of tools, and the model has none;
// or read an argument inside another's type as one of the tool's.
func TestAToolInsideAnothersCodeIsCalledByCode(t *testing.T) {
	t.Parallel()
	description, err := json.Marshal(insideCodeTools)
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []string{"true", "false"} {
		t.Run("streamed "+stream, func(t *testing.T) {
			t.Parallel()
			server := wiretest.Serve(t, "m", func(r wiretest.Request) wiretest.Reply {
				shell, _ := r.Shell()
				read, _ := r.ServerTool("crewlet", "read", map[string]any{"why": "asked"})
				return wiretest.Reply{Calls: []wiretest.Call{shell.Run("ls"), read}, In: 11, Out: 5}
			})
			said := post(t, server.URL+"/v1/responses",
				strings.NewReplacer("STREAM", stream, "DESCRIPTION", string(description)).Replace(insideCode))
			for _, code := range []string{`text(await tools.shell_command({"command":"ls","mode":"plain","wait":1}));`,
				`text(await tools.mcp__crewlet__read({"why":"asked"}));`} {
				if !states(said, "input", code) {
					t.Errorf("no call by %s among %v", code, said)
				}
			}
			if !states(said, "type", "custom_tool_call") || !states(said, "name", "exec") || states(said, "namespace", "functions") {
				t.Errorf("the code is handed to no tool that runs it: %v", said)
			}
			r := server.Asked()[0].Request
			if r.System != "the rules" || !r.Prompted("the brief") || !r.Brought("the output") {
				t.Errorf("read as rules %q, a person's %q and results %q", r.System, r.Prompts, r.Results)
			}
		})
	}
}

// A REFUSAL IS SENT AS ITS CASE WROTE IT, over every API, and kept as the answer
// to its request: a harness prints the provider's own words, and an engine that
// reads them by one is held to them.
func TestARefusalIsSentAsItIsWritten(t *testing.T) {
	t.Parallel()
	for api, s := range spokenAPIs {
		t.Run(string(api), func(t *testing.T) {
			t.Parallel()
			no := wiretest.Refusal{Status: http.StatusTooManyRequests, Body: `{"error":{"code":"spent"}}`}
			server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{Refused: no} })
			res, err := httpxtest.Pool(t).Post(server.URL+s.stream, "application/json", strings.NewReader(s.ask("true")))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != no.Status || string(body) != no.Body {
				t.Errorf("answered %d and %s (%v), want %d and %s", res.StatusCode, body, err, no.Status, no.Body)
			}
			if asked := server.Asked(); len(asked) != 1 || asked[0].Reply.Refused != no {
				t.Errorf("kept %+v, want the one request beside its refusal", asked)
			}
		})
	}
}

// A BROKEN REPLY BEGINS AND NEVER ENDS, over every API, streamed or not, and says no
// count of tokens: the client reads an answer that was cut off, not a refusal, and
// the request after it is answered.
func TestABrokenReplyBeginsAndIsCutOff(t *testing.T) {
	t.Parallel()
	for api, s := range spokenAPIs {
		t.Run(string(api), func(t *testing.T) {
			t.Parallel()
			n := 0
			server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply {
				n++
				return wiretest.Reply{Text: "whole", In: 4321, Out: 8765, Broken: n == 1}
			})
			ask := func() (string, error) {
				res, err := httpxtest.Pool(t).Post(server.URL+s.stream, "application/json", strings.NewReader(s.ask("true")))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode != http.StatusOK {
					t.Errorf("answered %d, want a reply that begins", res.StatusCode)
				}
				body, err := io.ReadAll(res.Body)
				return string(body), err
			}
			if body, err := ask(); err == nil || body == "" || strings.Contains(body, "8765") {
				t.Errorf("the broken reply reads %q (%v), want a beginning, an error, and no count", body, err)
			}
			if body, err := ask(); err != nil || !strings.Contains(body, "whole") || !strings.Contains(body, "8765") {
				t.Errorf("the reply after it reads %q (%v), want it whole", body, err)
			}
			if asked := server.Asked(); len(asked) != 2 || !asked[0].Reply.Broken || asked[1].Reply.Broken {
				t.Errorf("kept %+v, want both requests, the first broken", asked)
			}
		})
	}
}

// A REPLY CUT AT ITS LENGTH LIMIT IS WHOLE BUT FOR ITS END, WHICH SAYS SO, over every
// API, streamed or not: a harness asks for the rest, or for all of it again, on that word
// alone.
func TestACutReplySaysItEndedAtItsLimit(t *testing.T) {
	t.Parallel()
	says := map[wiretest.API][2]string{wiretest.Messages: {"stop_reason", "max_tokens"},
		wiretest.Completions: {"finish_reason", "length"}, wiretest.Responses: {"reason", "max_output_tokens"},
		wiretest.Gemini: {"finishReason", "MAX_TOKENS"}}
	for api, s := range spokenAPIs {
		for _, stream := range []string{"true", "false"} {
			t.Run(string(api)+", streamed "+stream, func(t *testing.T) {
				t.Parallel()
				path := s.path
				if stream == "true" {
					path = s.stream
				}
				for _, cut := range []bool{true, false} {
					server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply {
						return wiretest.Reply{Text: "the half", In: 11, Out: 5, Cut: cut}
					})
					said := post(t, server.URL+path, s.ask(stream))
					if got := states(said, says[api][0], says[api][1]); got != cut {
						t.Errorf("a reply cut %t says it ended at its limit: %t, in %v", cut, got, said)
					}
					if !states(said, s.out, 5.0) {
						t.Errorf("a reply cut %t does not say what it took: %v", cut, said)
					}
				}
			})
		}
	}
}

// A LATE REPLY HOLDS UP NO OTHER, AND SAYS WHERE ITS CLIENT WENT FIRST: a harness that
// ends with a request out is told by that alone.
//
// Mutations, each red: hold the server's lock over the wait; keep one gone as answered;
// call what holds a reply back under that lock, or not at all.
func TestALateReplyHoldsUpNoOtherAndSaysItsClientWent(t *testing.T) {
	for name, late := range map[string]wiretest.Reply{
		"by its time": {Text: "late", Late: time.Hour},
		"held back":   {Text: "late", Until: func(ctx context.Context) { <-ctx.Done() }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			aLateReplyHoldsUpNoOther(t, late)
		})
	}
}

func aLateReplyHoldsUpNoOther(t *testing.T, late wiretest.Reply) {
	t.Helper()
	s := spokenAPIs[wiretest.Completions]
	asked := make(chan struct{}, 1)
	server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply {
		if len(asked) == 0 {
			asked <- struct{}{}
			return late
		}
		return wiretest.Reply{Text: "whole"}
	})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	left := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+s.path, strings.NewReader(s.ask("false")))
		if err == nil {
			var res *http.Response
			if res, err = httpxtest.Pool(t).Do(req); err == nil {
				err = res.Body.Close()
			}
		}
		left <- err
	}()
	for len(server.Asked()) == 0 {
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	if said := post(t, server.URL+s.path, s.ask("false")); !strings.Contains(fmt.Sprint(said), "whole") {
		t.Errorf("the request beside a late one reads %q, want it answered", said)
	}
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Errorf("the late request ended %v, want it still out as its client went", err)
	}
	for !server.Asked()[0].Gone {
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	if server.Asked()[1].Gone {
		t.Error("an answered request is said to have been left")
	}
}

// A REQUEST NO CASE EXPECTED IS REFUSED AND NAMED: answered as something else,
// a release asking for something new would go unseen.
func TestARequestItHasNoAnswerForIsNamed(t *testing.T) {
	t.Parallel()
	server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply {
		t.Error("the model was asked for a request that is none")
		return wiretest.Reply{}
	})
	res, err := httpxtest.Pool(t).Post(server.URL+"/v1/something/new", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if want := []string{"POST /v1/something/new"}; res.StatusCode != http.StatusNotFound || !slices.Equal(server.Refused(), want) {
		t.Errorf("answered %d and named %q, want 404 and %q", res.StatusCode, server.Refused(), want)
	}
}

// A REQUEST FOR A WEBSOCKET IS TOLD TO SPEAK HTTP, which is no request left
// unanswered.
//
// Mutation: answer it 404 as any other, and it goes red.
func TestAWebSocketIsAnsweredThatTheServerSpeaksHTTP(t *testing.T) {
	t.Parallel()
	server := wiretest.Serve(t, "m", func(wiretest.Request) wiretest.Reply { return wiretest.Reply{} })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v1/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	res, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusUpgradeRequired || len(server.Refused()) > 0 {
		t.Errorf("answered %d and named %q, want 426 and none", res.StatusCode, server.Refused())
	}
}

// post asks and answers every JSON document of the reply, a stream's in order.
func post(t *testing.T, url, body string) []any {
	t.Helper()
	res, err := httpxtest.Pool(t).Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("answered %d: %s", res.StatusCode, raw)
	}
	var out []any
	lines := bufio.NewScanner(res.Body)
	for lines.Scan() {
		line, isEvent := strings.CutPrefix(lines.Text(), "data: ")
		if line == "" || line == "[DONE]" || !isEvent && strings.HasPrefix(line, "event: ") {
			continue
		}
		var document any
		if err = json.Unmarshal([]byte(line), &document); err != nil {
			t.Fatalf("a reply's line is no JSON: %q: %v", line, err)
		}
		out = append(out, document)
	}
	if err = lines.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// states reports whether key holds want anywhere in said, a value that is
// itself JSON text read as what it says.
func states(said any, key string, want any) bool {
	switch at := said.(type) {
	case []any:
		return slices.ContainsFunc(at, func(one any) bool { return states(one, key, want) })
	case map[string]any:
		for name, value := range at {
			var inner any
			if text, ok := value.(string); ok && json.Unmarshal([]byte(text), &inner) == nil {
				value = inner
			}
			if name == key && reflect.DeepEqual(value, want) || states(value, key, want) {
				return true
			}
		}
	}
	return false
}
