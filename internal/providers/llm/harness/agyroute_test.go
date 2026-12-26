package harness

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// Antigravity CLI, as the fake plays it: the server from the call
// directory's .agents/mcp_config.json, no id of its own with a call, and the
// record its stream-json stdout — a step per model response with its prose
// and its own counts (the prompt without its cached part), then a step per
// call as it starts and as it ends, and a `result` per input line (measured
// on 1.5.30; see the profile). The model is handed each of the server's
// tools by name alone: it reads the schema with read_resource, a step naming
// no tool, then calls it through agy's own call_mcp_tool.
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
			agyResolveAgent(os.Args)
			return &agyRecorder{out: json.NewEncoder(os.Stdout)}, nil
		},
	}
}

// agyResolveAgent plays agy finding the agent --agent names: in the call
// directory's .agents/agents/<name>.md, its frontmatter naming it; one it
// cannot find ends the run before any request, its result `unknown agent`,
// exit 1 (measured on 1.5.30).
func agyResolveAgent(args []string) {
	i := slices.Index(args, "--agent")
	if i < 0 || i+1 >= len(args) {
		return
	}
	name := args[i+1]
	raw, err := os.ReadFile(filepath.Join(".agents", "agents", name+".md"))
	if def, ferr := agyFrontmatter(raw); err == nil && ferr == nil && def.Name == name {
		return
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"event": "result", "result": map[string]any{
		"status": "ERROR", "response": "", "error": fmt.Sprintf("unknown agent %q (no custom agents are available)", name)}})
	os.Exit(1)
}

// agyDefinition is the frontmatter of an Antigravity CLI agent definition.
type agyDefinition struct {
	Name     string   `yaml:"name"`
	Tools    []string `yaml:"tools"`
	Subagent *bool    `yaml:"subagent"`
}

// agyFrontmatter reads the frontmatter of an agent definition: YAML between
// its opening `---` line and the next.
func agyFrontmatter(raw []byte) (agyDefinition, error) {
	var def agyDefinition
	body, ok := strings.CutPrefix(string(raw), "---\n")
	if !ok {
		return def, fmt.Errorf("the definition opens with no --- line")
	}
	front, _, ok := strings.Cut(body, "\n---\n")
	if !ok {
		return def, fmt.Errorf("the definition's frontmatter has no closing --- line")
	}
	return def, yaml.Unmarshal([]byte(front), &def)
}

const agyFakeConversation = "00000000-0000-4000-8000-00000000a6c1"

type agyRecorder struct {
	out   *json.Encoder
	step  int
	calls []int
}

// read records a read_resource step, which names no tool (measured).
func (a *agyRecorder) read(_ string, failed bool) {
	state := "DONE"
	if failed {
		state = "ERROR"
	}
	a.stepLine(a.step, map[string]any{"state": state, "step_type": "tool"})
	a.step++
}

// stepLine writes one step_update, numbering it.
func (a *agyRecorder) stepLine(index int, fields map[string]any) {
	fields["conversation_id"], fields["step_index"] = agyFakeConversation, index
	_ = a.out.Encode(map[string]any{"event": "step_update", "step_update": fields})
}

func (a *agyRecorder) begin(_ string, _ []string) {
	cwd, _ := os.Getwd()
	_ = a.out.Encode(map[string]any{"event": "init", "conversation_id": agyFakeConversation,
		"init": map[string]any{"cwd": cwd, "tools": []string{"call_mcp_tool", "read_resource", "run_command", "search_web", "view_file"}}})
	a.stepLine(0, map[string]any{"state": "DONE", "step_type": "user_input"})
	a.step = 1
}

// agyCallStep is a call's step as the stream writes it.
func (a *agyRecorder) agyCallStep(c fakeCall) map[string]any {
	switch {
	case c.Own:
		return map[string]any{"step_type": "tool", "tool_name": c.Name,
			"tool_info": map[string]any{"name": c.Name, "parameters": orEmpty(c.Args)}}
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
	// In pieces under the step's one index, broken inside a word (measured).
	if n := len(r.Text) / 3; n > 0 {
		for _, piece := range []string{r.Text[:n], r.Text[n : 2*n]} {
			a.stepLine(a.step, map[string]any{"state": "ACTIVE", "step_type": "agent_response", "text_delta": piece})
		}
		response["text_delta"] = r.Text[2*n:]
	} else if r.Text != "" {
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

// AN ANTIGRAVITY RUN IS READ FROM ITS STREAM, EVERY CALL TO THE ENGINE'S
// TOOLS MADE THROUGH call_mcp_tool. agy names each tool to its model alone,
// the model reads its schema from the run's session with read_resource (the
// fake reads it, and one it cannot read ends the run) and calls the tool
// through call_mcp_tool, whose step names the server and the tool apart; each
// request is charged its own step's counts as it is read, the calls of a
// response made in turn (measured on 1.5.30); and its text is every piece of
// its step, joined as written.
//
// Mutation: read the step's last piece alone, or open a request a piece; drop the profile's call_mcp_tool rule, or its host_namespace, and
// the search is not the host's call; serve no tool's schema, and the run fails.
func TestAnAntigravityRunIsReadFromItsStream(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "antigravity-cli", routeCase, nil)
	holdsTheRoute(t, p, llm.ServeOptions{
		ToolTimeout: 10 * time.Minute, ObservesRequests: true, Concurrency: llm.CallsInTurn,
		RecordsCallsLate: true,
	}, llm.Usage{Input: 340, Output: 29, CacheRead: 100})
}

// AN ANTIGRAVITY MODEL IS TOLD WHERE A TOOL'S SCHEMA IS READ: the line its
// profile adds to a call with tools names read_resource, the `crewlet`
// server, the address the session serves a schema at
// (toolsession.ToolSchemaURI) and call_mcp_tool, and no tool name of its
// model's holds the server's, so the engine's longest name is not cut for it.
//
// Mutation: drop the profile's prompt_line, or its bare_names.
func TestAnAntigravityModelIsToldWhereAToolsSchemaIsRead(t *testing.T) {
	t.Parallel()
	p := fakeAs(t, "antigravity-cli", fakeScript{}, nil)
	system, _ := SplitSystem(withHarnessNote(phase(newTestHost(t, "search")), p.toolsLine()))
	for _, want := range []string{"read_resource", "ServerName `crewlet`", "Uri `" + toolsession.ToolSchemaURI + "`", "call_mcp_tool"} {
		if !strings.Contains(system, want) {
			t.Errorf("a call with tools is told %q, which does not name %q", system, want)
		}
	}
	if prefix := p.profile.ModelToolPrefix(); prefix != "" {
		t.Errorf("antigravity-cli's model spells the engine's tools with %q, want them bare", prefix)
	}
}

// A SPENT DAILY QUOTA SITS THE ENTRY OUT; A PER-MINUTE LIMIT DOES NOT. agy
// ends a run whose project spent its day with exit 3, its QuotaFailure naming a
// quota id per day (one it still asks for is ended by its log: spentlog_internal_test.go); a per-minute 429 it retries itself, and one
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
	seed := agySeed(t, profile, ".agents/hooks.json")
	if err := json.Unmarshal([]byte(seed.Content), &file); err != nil {
		t.Fatalf("the call's hooks.json %q: %v", seed.Content, err)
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

// agySeed is the profile's file seeded into the call's directory at path.
func agySeed(t *testing.T, profile harnessprofile.Profile, path string) harnessprofile.SeedFile {
	t.Helper()
	for _, f := range profile.SeedFiles {
		if f.Path == path && f.Scope() == harnessprofile.SeedWork {
			return f
		}
	}
	t.Fatalf("seed files %+v hold no %s in the call's directory", profile.SeedFiles, path)
	return harnessprofile.SeedFile{}
}

// agyDeclares is every builtin Antigravity CLI 1.5.30 declares to its model
// (measured), and agyServerTools those of them that reach an MCP server, which
// a call with tools needs.
var (
	agyDeclares = []string{"ask_question", "call_mcp_tool", "define_subagent", "edit_file", "invoke_subagent",
		"list_resources", "manage_subagents", "manage_task", "read_file", "read_resource", "run_command",
		"run_workflow", "schedule", "search_web", "send_message", "swarm", "update_steps", "write_file"}
	agyServerTools = []string{"call_mcp_tool", "list_resources", "read_resource"}
)

// agySettingsDenies is each tool the profile's --settings deny names, by the
// tool a rule names (measured on 1.5.30: edit_file is held to write_file's
// rules, and run_command to command's).
func agySettingsDenies(t *testing.T, profile harnessprofile.Profile) []string {
	t.Helper()
	covers := map[string][]string{"read_file": {"read_file"}, "write_file": {"write_file", "edit_file"},
		"command": {"run_command"}}
	i := slices.Index(profile.CompleteArgs, "--settings")
	if i < 0 || i+1 >= len(profile.CompleteArgs) {
		t.Fatalf("complete_args %q pass no --settings", profile.CompleteArgs)
	}
	var settings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(profile.CompleteArgs[i+1]), &settings); err != nil {
		t.Fatalf("--settings %q: %v", profile.CompleteArgs[i+1], err)
	}
	var denied []string
	for _, rule := range settings.Permissions.Deny {
		tools, ok := covers[strings.TrimSuffix(rule, "(*)")]
		if !ok {
			t.Fatalf("--settings denies %q, which names no tool this test knows", rule)
		}
		denied = append(denied, tools...)
	}
	slices.Sort(denied)
	return denied
}

// AN ANTIGRAVITY CALL REFUSES EVERY BUILTIN 1.5.30 DECLARES BUT ITS SERVER
// TOOLS: the --settings deny and the hooks' matchers together name exactly
// those, as the backstop's error_match does.
//
// Mutation: drop one tool from a hook's matcher, or from the backstop.
func TestAnAntigravityCallRefusesEveryBuiltinButItsServerTools(t *testing.T) {
	t.Parallel()
	profile, hooks := agyHooks(t)
	refused := agySettingsDenies(t, profile)
	for _, h := range hooks {
		refused = append(refused, h.tools...)
	}
	slices.Sort(refused)
	refused = slices.Compact(refused)
	want := slices.DeleteFunc(slices.Clone(agyDeclares), func(n string) bool { return slices.Contains(agyServerTools, n) })
	var backstop []string
	for _, m := range profile.ErrorMatch {
		for _, c := range m.Match {
			backstop = append(backstop, c.OneOf...)
		}
	}
	slices.Sort(backstop)
	if !slices.Equal(refused, want) || !slices.Equal(backstop, want) {
		t.Errorf("refused %v, backstop %v; want both %v", refused, backstop, want)
	}
}

// AN ANTIGRAVITY CALL'S SETTINGS DENY NAMES ITS FILE AND SHELL TOOLS, exactly:
// read_file, write_file, edit_file and run_command, from three rules:
// write_file(*) refuses edit_file and command(*) run_command (measured on
// 1.5.30, the settings alone).
//
// Mutation: drop one rule from the profile's --settings.
func TestAnAntigravityCallsSettingsDenyNamesItsFileAndShellTools(t *testing.T) {
	t.Parallel()
	profile, _ := agyHooks(t)
	if got, want := agySettingsDenies(t, profile), []string{"edit_file", "read_file", "run_command", "write_file"}; !slices.Equal(got, want) {
		t.Errorf("the settings deny %v, want %v", got, want)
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
			req = withHarnessNote(req, p.toolsLine())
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

// agyAdds is every builtin Antigravity CLI 1.5.30 declares beside an agent's
// own list: its MCP tools, added for a configured server, and manage_task,
// added to every agent (measured).
var agyAdds = []string{"call_mcp_tool", "list_resources", "manage_task", "read_resource"}

// agyClass is how a call keeps a builtin from its model: by construction, the
// agent's list leaving it out, or by the hook, for one agy adds to every
// agent. The server tools are the call's own.
var agyClass = map[string]string{
	"ask_question": "construction", "define_subagent": "construction", "edit_file": "construction",
	"invoke_subagent": "construction", "manage_subagents": "construction", "read_file": "construction",
	"run_command": "construction", "run_workflow": "construction", "schedule": "construction",
	"search_web": "construction", "send_message": "construction", "swarm": "construction",
	"update_steps": "construction", "write_file": "construction",
	// No list leaves it out; with no task of the call's running, the most it
	// answers is that none is (measured on 1.5.30).
	"manage_task":   "hook",
	"call_mcp_tool": "server", "list_resources": "server", "read_resource": "server",
}

// agyAgent is the agent the profile's --agent names, read from its seed.
func agyAgent(t *testing.T, profile harnessprofile.Profile) (string, agyDefinition) {
	t.Helper()
	i := slices.Index(profile.CompleteArgs, "--agent")
	if i < 0 || i+1 >= len(profile.CompleteArgs) {
		t.Fatalf("complete_args %q name no --agent", profile.CompleteArgs)
	}
	name := profile.CompleteArgs[i+1]
	seed := agySeed(t, profile, ".agents/agents/"+name+".md")
	def, err := agyFrontmatter([]byte(seed.Content))
	if err != nil || def.Name != name {
		t.Fatalf("the seeded agent %q reads %+v (%v), want it named %q", seed.Content, def, err, name)
	}
	return name, def
}

// AN ANTIGRAVITY CALL NAMES THE AGENT IT SEEDS, which declares no builtin of
// its own and is no subagent: the --agent the args name is the frontmatter
// name of the definition seeded in the call's directory.
//
// Mutation: drop --agent from the args, or rename the seed.
func TestAnAntigravityCallNamesTheAgentItSeeds(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	_, def := agyAgent(t, profile)
	if def.Tools == nil || def.Subagent == nil || *def.Subagent {
		t.Errorf("the agent declares tools %v, subagent %v; want an empty list set and no subagent", def.Tools, def.Subagent)
	}
}

// EVERY ANTIGRAVITY CALL HAS A PROCESS OF ITS OWN, never agy's shared server,
// which a home's settings may turn on: its key, environment, directory and
// tools are that call's. A text call and a phase with tools pass complete_args
// alike.
//
// Mutation: drop --no-server from the args.
func TestAnAntigravityCallHasAProcessOfItsOwn(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	if !slices.Contains(profile.CompleteArgs, "--no-server") {
		t.Errorf("complete_args %q leave a call to agy's shared server where its home turned that on", profile.CompleteArgs)
	}
}

// AN ANTIGRAVITY CALL HAS NO WEB TOOL, AS ITS PROFILE SAYS: no_web_tools is
// what lets an entry deny the web, and it holds only while the agent never
// declares search_web, whose search is a model request no stream reports.
// So the claim, search_web's class and the agent's list are held together.
//
// Mutation: list search_web in the agent, or class it anything but
// construction, and this goes red.
func TestAnAntigravityCallHasTheNoWebToolItsProfileClaims(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	if !profile.NoWebTools {
		t.Fatal("the profile does not say its harness has no web tool")
	}
	_, def := agyAgent(t, profile)
	if slices.Contains(slices.Concat(def.Tools, agyAdds), "search_web") || agyClass["search_web"] != "construction" {
		t.Errorf("the agent declares %v plus %v, search_web classed %q; want search_web never declared",
			def.Tools, agyAdds, agyClass["search_web"])
	}
}

// EVERY BUILTIN IS KEPT FROM AN ANTIGRAVITY MODEL BY CONSTRUCTION OR BY THE
// HOOK: the agent's list names no construction-class builtin and none of agy's
// MCP tools (naming one ends the run, measured), the builtins it declares are
// its list and the four agy adds, and each of those the hook refuses is one
// of the hook class.
//
// Mutation: list a construction-class builtin, or one of the MCP tools.
func TestEveryAntigravityBuiltinIsKeptByConstructionOrTheHook(t *testing.T) {
	t.Parallel()
	profile, hooks := agyHooks(t)
	_, def := agyAgent(t, profile)
	if classed := slices.Sorted(maps.Keys(agyClass)); !slices.Equal(classed, agyDeclares) {
		t.Fatalf("classed %v, want every builtin 1.5.30 declares %v", classed, agyDeclares)
	}
	for _, tool := range def.Tools {
		if c := agyClass[tool]; c != "" && c != "hook" {
			t.Errorf("the agent lists %s, of the %s class", tool, c)
		}
	}
	declared := slices.Concat(def.Tools, agyAdds)
	slices.Sort(declared)
	declared = slices.Compact(declared)
	var hooked []string
	for _, h := range hooks {
		hooked = append(hooked, h.tools...)
	}
	for _, tool := range declared {
		switch agyClass[tool] {
		case "server":
		case "hook":
			if !slices.Contains(hooked, tool) {
				t.Errorf("the model is declared %s, which no hook refuses", tool)
			}
		default:
			t.Errorf("the model is declared %s, of the %q class", tool, agyClass[tool])
		}
	}
}

// AN ANTIGRAVITY CALL THAT FINDS NO AGENT FAILS NAMING THE FILE: agy refuses
// a run whose agent is missing, does not parse or an agents.json excludes,
// before any request (measured on 1.5.30), and the run's error names where the
// call writes it.
//
// Mutation: drop the profile's `unknown agent` error_match.
func TestAnAntigravityCallThatFindsNoAgentFailsNamingTheFile(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("antigravity-cli")
	if !ok {
		t.Fatal("no antigravity-cli profile")
	}
	hooks := agySeed(t, profile, ".agents/hooks.json")
	p := fakeAs(t, "antigravity-cli", fakeScript{Responses: []fakeResponse{
		{Text: "Done.", Usage: fakeUsage{Input: 100, Output: 9}}}}, func(c *Config) {
		c.Overrides["seed_files"] = []any{map[string]any{"path": hooks.Path, "in": "work", "content": hooks.Content}}
	})
	host := newTestHost(t, "search")
	_, err := p.Complete(t.Context(), phase(host))
	if err == nil || !strings.Contains(err.Error(), ".agents/agents/crewlet.md") {
		t.Fatalf("err = %v, want it to name the agent's file", err)
	}
	if turns := host.latestTurns(); len(turns) != 0 {
		t.Errorf("the harness ran: %+v", turns)
	}
}
