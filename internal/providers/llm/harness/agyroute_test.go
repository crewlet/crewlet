package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// Antigravity CLI, as the fake plays it: the server from the call
// directory's .agents/mcp_config.json, no id of its own with a call, and the
// record its stream-json stdout — a step per model response with its prose
// and its own counts (the prompt without its cached part), then a step per
// call as it starts and as it ends, and a `result` per input line (measured
// on 1.5.30; see the profile). A tool listed with _meta
// "antigravity/alwaysLoad" is declared to the model by name,
// `mcp_crewlet_<tool>`, its arguments the call's parameters; any other is
// reached through agy's own call_mcp_tool, as is a call whose Asked is
// "call_mcp_tool".
func init() {
	fakeHarnesses["antigravity-cli"] = fakeHarness{
		server: func() (string, []string, error) {
			raw, err := os.ReadFile(filepath.Join(".agents", "mcp_config.json"))
			if err != nil {
				return "", nil, err
			}
			return serverIn(raw)
		},
		recorder: func(fakeScript, []byte) (fakeRecorder, error) {
			return &agyRecorder{out: json.NewEncoder(os.Stdout), eager: map[string]bool{}}, nil
		},
	}
}

const agyFakeConversation = "00000000-0000-4000-8000-00000000a6c1"

type agyRecorder struct {
	out   *json.Encoder
	eager map[string]bool
	step  int
	calls []int
}

func (a *agyRecorder) listed(tools []*sdk.Tool) {
	for _, tool := range tools {
		a.eager[tool.Name] = tool.Meta["antigravity/alwaysLoad"] == true
	}
}

// stepLine writes one step_update, numbering it.
func (a *agyRecorder) stepLine(index int, fields map[string]any) {
	fields["conversation_id"], fields["step_index"] = agyFakeConversation, index
	_ = a.out.Encode(map[string]any{"event": "step_update", "step_update": fields})
}

func (a *agyRecorder) begin(_ string, _ []string) {
	cwd, _ := os.Getwd()
	_ = a.out.Encode(map[string]any{"event": "init", "conversation_id": agyFakeConversation,
		"init": map[string]any{"cwd": cwd, "tools": []string{"call_mcp_tool", "run_command", "search_web", "view_file"}}})
	a.stepLine(0, map[string]any{"state": "DONE", "step_type": "user_input"})
	a.step = 1
}

// agyCallStep is a call's step as the stream writes it.
func (a *agyRecorder) agyCallStep(c fakeCall) map[string]any {
	switch {
	case c.Own:
		return map[string]any{"step_type": "tool", "tool_name": c.Name,
			"tool_info": map[string]any{"name": c.Name, "parameters": orEmpty(c.Args)}}
	case a.eager[c.Name] && c.Asked != "call_mcp_tool":
		name := "mcp_crewlet_" + c.Name
		return map[string]any{"step_type": "tool", "tool_name": name,
			"tool_info": map[string]any{"name": name, "parameters": orEmpty(c.Args)}}
	default:
		return map[string]any{"step_type": "tool", "tool_name": "call_mcp_tool",
			"tool_info": map[string]any{"name": "call_mcp_tool", "parameters": map[string]any{
				"ServerName": "crewlet", "ToolName": c.Name, "Arguments": orEmpty(c.Args)}}}
	}
}

func (a *agyRecorder) asked(_ int, r fakeResponse, _ []string) {
	response := map[string]any{"state": "DONE", "step_type": "agent_response", "usage": map[string]any{
		"input_tokens": r.Usage.Input, "output_tokens": r.Usage.Output, "cache_read_tokens": r.Usage.CacheRead,
		"thinking_tokens": 0, "total_tokens": r.Usage.Input + r.Usage.Output}}
	if r.Text != "" {
		response["text_delta"] = r.Text
	}
	a.stepLine(a.step, response)
	a.step++
	a.calls = a.calls[:0]
	for _, c := range r.Calls {
		started := a.agyCallStep(c)
		started["state"] = "ACTIVE"
		a.stepLine(a.step, started)
		a.calls = append(a.calls, a.step)
		a.step++
	}
}

func (a *agyRecorder) answered(_ int, r fakeResponse, _ []string, results []string) {
	for j, c := range r.Calls {
		done := a.agyCallStep(c)
		done["state"] = "DONE"
		done["tool_info"].(map[string]any)["output"] = results[j]
		a.stepLine(a.calls[j], done)
	}
}

func (a *agyRecorder) end(script fakeScript, total fakeUsage, last string) int {
	result := map[string]any{"conversation_id": agyFakeConversation, "status": "SUCCESS", "response": last,
		"usage": map[string]any{"input_tokens": total.Input, "output_tokens": total.Output,
			"cache_read_tokens": total.CacheRead, "thinking_tokens": 0, "total_tokens": total.Input + total.Output}}
	if script.IsError {
		result["status"], result["response"], result["error"] = "ERROR", "", script.Result
	}
	_ = a.out.Encode(map[string]any{"event": "result", "result": result})
	return script.Exit
}

// AN ANTIGRAVITY RUN IS READ FROM ITS STREAM, ITS CALLS TO THE ENGINE'S TOOLS
// UNDER THE NAMES IT DECLARES THEM BY. The relay lists every tool always
// loaded, so agy declares `mcp_crewlet_search` and its stream names the call
// so, its arguments the step's parameters; each request is charged its own
// step's counts as it is read, the calls of a response made in turn.
//
// Mutation: drop the profile's eager call rule, or its host_prefix, and the
// search is not the host's call on the first request; drop its tool_meta, or
// the host is told none, and its tools are deferred.
func TestAnAntigravityRunIsReadFromItsStream(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "antigravity-cli", routeCase, nil)
	holdsTheRoute(t, p, llm.ServeOptions{
		Relists: true, ToolTimeout: 10 * time.Minute, ObservesRequests: true, Concurrency: llm.CallsInTurn,
		RecordsCallsLate: true, ToolMeta: map[string]any{"antigravity/alwaysLoad": true},
	}, llm.Usage{Input: 340, Output: 29, CacheRead: 100})
}

// A CALL THE MODEL MAKES THROUGH call_mcp_tool IS THE HOST'S TOO: agy keeps
// its own route to every server's tools beside the names it declares, and
// files a call made by it under the server and tool its parameters name,
// the arguments an object (measured on 1.5.30).
//
// Mutation: drop the profile's call_mcp_tool rule, and the call is no request's.
func TestAnAntigravityCallThroughItsOwnRouteIsTheHosts(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "antigravity-cli", fakeScript{Responses: []fakeResponse{
		{Text: "Looking it up.", Calls: []fakeCall{{Name: "search", Asked: "call_mcp_tool",
			Args: map[string]any{"q": "release notes"}}}, Usage: fakeUsage{Input: 100, Output: 20}},
		{Text: "Done.", Usage: fakeUsage{Input: 140, Output: 9}},
	}}, nil)
	host := newTestHost(t, "search")
	host.handle("search", func(context.Context, map[string]any) (string, bool) { return "3 results", false })
	if _, err := p.Complete(t.Context(), phase(host)); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	turns := host.latestTurns()
	if len(turns) != 2 || len(turns[0].Calls) != 1 {
		t.Fatalf("the host was told %+v, want both requests, the first with its call", turns)
	}
	if c := turns[0].Calls[0]; c.Name != "search" || !c.Host || c.Arguments["q"] != "release notes" {
		t.Errorf("the call was read as %+v, want the host's search with its arguments", c)
	}
}

// A SPENT DAILY QUOTA SITS THE ENTRY OUT; A PER-MINUTE LIMIT DOES NOT. agy
// ends a run whose project spent its day at once, exit 3, its QuotaFailure
// naming a quota id per day; a per-minute 429 it retries itself, and one
// still refused after nine requests fails the run alone, exit 3 as well, or
// exit 0 where an operator's --print-timeout ended the retries (all measured
// on 1.5.30).
//
// Mutation: drop the profile's limit marker, or widen it to RESOURCE_EXHAUSTED,
// and one of the two is read the other's way; drop its result error_match, and
// the run its timeout ended, exit 0, is an empty answer.
func TestAnAntigravityDailyQuotaSitsTheEntryOut(t *testing.T) {
	t.Parallel()
	const daily = "agent executor error: generating and executing: Error 429, Message: Quota exceeded for quota " +
		"metric 'Generate Content API requests per day', Status: RESOURCE_EXHAUSTED, Details: [map[@type:" +
		"type.googleapis.com/google.rpc.QuotaFailure violations:[map[quotaId:GenerateRequestsPerDayPerProjectPerModel" +
		"-FreeTier]]]]"
	const perMinute = "agent executor error: generating and executing: Error 429, Message: Resource has been " +
		"exhausted (e.g. check quota)., Status: RESOURCE_EXHAUSTED, Details: []"
	const timedOut = "API error (attempt 8): Error 429, Message: Resource has been exhausted (e.g. check quota)., " +
		"Status: RESOURCE_EXHAUSTED, Details: []"
	for _, tc := range []struct {
		name, said string
		exit       int
		sitsOut    bool
	}{
		{"daily", daily, 3, true},
		{"per-minute", perMinute, 3, false},
		{"per-minute past a print timeout", timedOut, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := fakeAs(t, "antigravity-cli", fakeScript{Exit: tc.exit, IsError: true, Result: tc.said}, nil)
			_, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
			if err == nil {
				t.Fatal("a failed run came back as an answer")
			}
			if limited := llm.KindOf(err) == llm.KindRateLimit; limited != tc.sitsOut {
				t.Errorf("err = %v (kind %v), want a spent plan %v", err, llm.KindOf(err), tc.sitsOut)
			}
			if out := p.SittingOut() != nil; out != tc.sitsOut {
				t.Errorf("sitting out = %v, want %v", out, tc.sitsOut)
			}
			if !strings.Contains(err.Error(), "429") {
				t.Errorf("err = %v, want the harness's own words", err)
			}
		})
	}
}

// A BUILTIN THE CALL IS REFUSED THAT RAN ANYWAY FAILS IT, IN THE PROFILE'S
// WORDS: the call's hook refuses every builtin (its step then ends ERROR,
// measured on 1.5.30), and a step of one that ran to DONE means the hook did
// not hold, its work unseen and, for a web search or a subagent, its model
// requests in no stream. No word the run printed is quoted.
//
// Mutation: drop the profile's builtin error_match, and the run is an answer.
func TestAnAntigravityRefusedBuiltinThatRanFailsTheCall(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "antigravity-cli", fakeScript{Responses: []fakeResponse{
		{Text: "Searching.", Calls: []fakeCall{{Name: "search_web", Own: true, Args: map[string]any{"query": "the secret plan"}}},
			Usage: fakeUsage{Input: 100, Output: 20}},
		{Text: "Found it.", Usage: fakeUsage{Input: 140, Output: 9}},
	}}, nil)
	_, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
	if err == nil {
		t.Fatal("a run whose refused builtin ran came back as an answer")
	}
	if msg := err.Error(); !strings.Contains(msg, "a builtin the call is refused ran") ||
		!strings.Contains(msg, "spend recorded may miss") || strings.Contains(msg, "the secret plan") {
		t.Errorf("err = %v, want the profile's words and none of the run's", err)
	}
}

// A REFUSAL IS NOT A RUN: the hook's refusal ends the builtin's step ERROR,
// which fails nothing; the same step DONE fails the call.
//
// Mutation: match a refused builtin's step in any state.
func TestAnAntigravityRefusalFailsNothing(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	step := func(state string) string {
		return `{"event":"step_update","step_update":{"step_index":2,"state":"` + state +
			`","step_type":"tool","tool_name":"run_command"}}`
	}
	const result = `{"event":"result","result":{"status":"SUCCESS","response":"done"}}`
	for state, want := range map[string]bool{"ERROR": false, "DONE": true} {
		out := extract(profile, strings.Join([]string{step("ACTIVE"), step(state), result}, "\n"))
		if out.failed != want || (out.says != "") != want {
			t.Errorf("a step ending %s: failed %v (says %q), want %v", state, out.failed, out.says, want)
		}
	}
}

// agyHook is one entry of the call's seeded .agents/hooks.json: the tools its
// matcher names and the command that answers for them.
type agyHook struct {
	tools   []string
	command string
}

// agyHooks reads the antigravity-cli profile's seeded PreToolUse hooks.
func agyHooks(t *testing.T) (harnessprofile.Profile, []agyHook) {
	t.Helper()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	var file map[string]map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if len(profile.SeedFiles) != 1 || json.Unmarshal([]byte(profile.SeedFiles[0].Content), &file) != nil {
		t.Fatalf("seed files %+v, want the call's hooks.json alone", profile.SeedFiles)
	}
	var hooks []agyHook
	for _, e := range file["crewlet"]["PreToolUse"] {
		if len(e.Hooks) != 1 {
			t.Fatalf("the hook for %s runs %d commands, want one", e.Matcher, len(e.Hooks))
		}
		tools := strings.Split(strings.TrimSuffix(strings.TrimPrefix(e.Matcher, "^"), "$"), "|")
		for i, tool := range tools {
			tools[i] = strings.Trim(tool, "()")
		}
		hooks = append(hooks, agyHook{tools: tools, command: e.Hooks[0].Command})
	}
	return profile, hooks
}

// EVERY BUILTIN THE CALL'S HOOK REFUSES FAILS THE CALL WHERE IT RAN: the
// seeded hooks' matchers and the error_match that is their backstop name the
// same tools, search_web among them.
//
// Mutation: add a tool to a hook's matcher alone.
func TestAntigravityRefusesAndBacksUpTheSameBuiltins(t *testing.T) {
	t.Parallel()
	profile, hooks := agyHooks(t)
	var refused []string
	for _, h := range hooks {
		refused = append(refused, h.tools...)
	}
	var backstop []string
	for _, m := range profile.ErrorMatch {
		for _, c := range m.Match {
			backstop = append(backstop, c.OneOf...)
		}
	}
	slices.Sort(refused)
	slices.Sort(backstop)
	if !slices.Equal(refused, backstop) || !slices.Contains(refused, "search_web") {
		t.Errorf("the hook refuses %v, the backstop fails %v; want the same, search_web among them", refused, backstop)
	}
}

// EVERY HOOK ANSWERS A REFUSAL THE MODEL READS, and the one for read_file
// tells it where a crewlet tool's schema is read instead: read_resource on
// the `crewlet` server, at the address the engine serves it
// (toolsession.ToolSchemaURI). agy hands the model a hook's reason verbatim
// (measured on 1.5.30), and runs the command through the shell, so the
// command must parse and print the decision whole.
//
// Mutation: put a quote in a reason, or drop read_resource from the steer.
func TestEveryAntigravityHookAnswersARefusalTheModelReads(t *testing.T) {
	t.Parallel()
	_, hooks := agyHooks(t)
	steered := false
	for _, h := range hooks {
		out, err := exec.Command("sh", "-c", h.command).Output() //nolint:gosec // the profile's own hook
		var answer struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		}
		if err != nil || json.Unmarshal(out, &answer) != nil || answer.Decision != "deny" || answer.Reason == "" {
			t.Errorf("the hook for %v printed %q (%v), want a deny decision with its reason", h.tools, out, err)
			continue
		}
		if slices.Contains(h.tools, "read_file") {
			steered = true
			for _, want := range []string{"read_resource", "ServerName crewlet", "Uri " + toolsession.ToolSchemaURI} {
				if !strings.Contains(answer.Reason, want) {
					t.Errorf("read_file is refused with %q, which does not name %q", answer.Reason, want)
				}
			}
		}
	}
	if !steered {
		t.Error("no hook refuses read_file")
	}
}

// A CALL WHOSE STANDING INSTRUCTIONS ARE PAST WHAT ANTIGRAVITY CLI KEEPS IS
// REFUSED BEFORE IT STARTS, AS OVERSIZE, NAMING THE BOUND: 1.5.30 cuts an
// AGENTS.md past 24,000 bytes (measured), so the call is never run with its
// instructions cut unseen, and the chain walks on to a member that may take
// them. At the bound it runs.
//
// Mutation: drop the profile's max_bytes, or compare with >=, and a case
// goes red.
func TestAnAntigravityCallPastItsInstructionsBoundIsRefused(t *testing.T) {
	t.Parallel()
	// written is the AGENTS.md a request's call writes, the harness note on a
	// phase that keeps the harness's own prompt included.
	written := func(p *Provider, req llm.Request) int {
		route := p.routeFor(req)
		if route.KeepsDefault {
			req = withHarnessNote(req)
		}
		system, _ := SplitSystem(req)
		return len(route.Channel.File.Render(system))
	}
	for _, tc := range []struct {
		name    string
		past    int
		refused bool
	}{{"at the bound", 0, false}, {"past it", 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := fakeAs(t, "antigravity-cli", fakeScript{Responses: []fakeResponse{
				{Text: "Done.", Usage: fakeUsage{Input: 100, Output: 9}}}}, nil)
			host := newTestHost(t, "search")
			req := phase(host)
			req.Messages[0].Content = "s"
			req.Messages[0].Content = strings.Repeat("s", 24000-written(p, req)+1+tc.past)
			if got := written(p, req); got != 24000+tc.past {
				t.Fatalf("the call writes %d bytes, want %d", got, 24000+tc.past)
			}
			_, err := p.Complete(t.Context(), req)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Complete: %v", err)
				}
				return
			}
			if llm.KindOf(err) != llm.KindOversize || !strings.Contains(fmt.Sprint(err), "24000") {
				t.Fatalf("err = %v (kind %v), want oversize naming the bound", err, llm.KindOf(err))
			}
			if turns := host.latestTurns(); len(turns) != 0 {
				t.Errorf("the harness ran: %+v", turns)
			}
			if p.SittingOut() != nil {
				t.Error("an oversize call sat the entry out")
			}
		})
	}
}
