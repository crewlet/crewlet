package executor_test

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// promptWiring is where a run's launch has its harness hand its prompts, and ask before its own
// review of a step: the bridge's server and its tools, as the engine names them.
var promptWiring = sandbox.PromptWiring{Server: "crewlet", Tool: "permission_prompt", Before: "step_allowed"}

// claudePrompts reads and answers what Claude Code asks, as a launched job's do.
func claudePrompts(t *testing.T) sandbox.Prompts {
	t.Helper()
	var runner any = executor.NewClaudeCode()
	prompter, ok := runner.(sandbox.Prompter)
	if !ok || prompter.Prompts() == nil {
		t.Fatal("Claude Code's runner reads no prompt")
	}
	return prompter.Prompts()
}

// readPrompt reads args as Claude Code hands them over.
func readPrompt(t *testing.T, args string) sandbox.PromptAsked {
	t.Helper()
	asked, err := claudePrompts(t).Read(json.RawMessage(args))
	if err != nil {
		t.Fatalf("reading %s: %v", args, err)
	}
	return asked
}

// WHAT CLAUDE CODE HANDS OVER IS READ AS IT WAS MEASURED (testdata): the step in a
// person's words, the plan's own text, and the call that asks. THE STEP A RUN TAKES AGAIN
// IS THE SAME ONE, though its call is another, or an answer would let nothing through.
//
// Mutation: read the plan as a step, name a step by its call, or misspell a key, and this
// is red.
func TestWhatClaudeCodeAsksIsReadAsMeasured(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/claude/2.1.358/prompts/handed.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	type said struct {
		kind                        sandbox.PromptKind
		tool, act, on, plan, called string
	}
	var got []said
	var steps []string
	for line := range strings.Lines(string(raw)) {
		asked := readPrompt(t, line)
		got = append(got, said{asked.Kind, asked.Tool, asked.Act, asked.On, asked.Plan, asked.Call})
		steps = append(steps, asked.Step)
		if !json.Valid(asked.Input) || !strings.Contains(line, string(asked.Input)) {
			t.Errorf("the step's input is %s, want it as it was handed over", asked.Input)
		}
	}
	want := []said{
		{sandbox.PromptStep, "Bash", "run", "echo asked-rule one", "", "toolu_1_1_0"},
		{sandbox.PromptStep, "Bash", "run", "echo asked-rule one", "", "toolu_1_3_0"},
		{sandbox.PromptPlan, "ExitPlanMode", "", "", "Do it", "toolu_1_3_0"},
		{sandbox.PromptStep, "Bash", "run", "rm -rf ~", "", "toolu_1_1_0"},
		{sandbox.PromptStep, "mcp__crewlet__own_tool", "", "", "", "toolu_1_1_0"},
		{sandbox.PromptStep, "Skill", "use the skill", "mine", "", "toolu_1_1_0"},
		{sandbox.PromptQuestions, "AskUserQuestion", "", "", "", "toolu_1_1_0"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the prompts are read as\n%+v\nwant\n%+v", got, want)
	}
	if steps[0] != steps[1] {
		t.Error("the step the resumed run takes again is another than the one a person allowed")
	}
	if distinct := slices.Compact(slices.Sorted(slices.Values(steps))); len(distinct) != len(steps)-1 {
		t.Errorf("%d steps of %d are told apart", len(distinct), len(steps)-1)
	}
}

// WHAT CLAUDE CODE'S AGENT ASKS A PERSON IS READ AS IT WAS MEASURED (testdata): every
// question with its options, by their places since the harness gives none an id, which may
// have several of them, and the option its agent recommends, said at the end of its label
// and taken off it.
//
// Mutation: leave the mark on the label, read every question as taking one option, or drop
// one, and this is red.
func TestWhatClaudeCodesAgentAsksIsReadAsMeasured(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/claude/2.1.358/prompts/handed.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var got []decision.Question
	for line := range strings.Lines(string(raw)) {
		got = append(got, readPrompt(t, line).Questions...)
	}
	want := []decision.Question{
		{ID: "1", Header: "Database", Question: "Which database should the service use?", Recommended: []string{"1"},
			Options: []decision.Option{{ID: "1", Label: "Postgres", Detail: "What the other services use"},
				{ID: "2", Label: "SQLite", Detail: "No server to run"}}},
		{ID: "2", Header: "Checks", Question: "Which checks should run on each push?", Multiple: true,
			Options: []decision.Option{{ID: "1", Label: "Lint", Detail: "Style only"},
				{ID: "2", Label: "Tests", Detail: "The whole suite"}, {ID: "3", Label: "Scan", Detail: "Known holes"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the questions are read as\n%+v\nwant\n%+v", got, want)
	}
}

// WHAT AN AGENT RECOMMENDS AND SHOWS IS READ OFF ITS OPTIONS: a mark however it is
// written, none where one of a kind is recommended twice, and each preview by the option
// it is of. A mark alone is a label, or the option would have none.
//
// Mutation: match the mark's case, keep two recommendations for one answer, or read a
// preview as the option after it, and this is red.
func TestWhatAnAgentRecommendsAndShowsIsReadOffItsOptions(t *testing.T) {
	t.Parallel()
	ask := func(questions string) sandbox.PromptAsked {
		return readPrompt(t, `{"tool_name":"AskUserQuestion","input":{"questions":[`+questions+`]},"tool_use_id":"t"}`)
	}
	asked := ask(`{"question":" Which? ","header":"A","multiSelect":true,"options":[{"label":"One (recommended)"},` +
		`{"label":"Two","preview":"two.txt"},{"label":"Three  (Recommended) ","description":" last "}]},` +
		`{"question":"And?","header":"B","multiSelect":false,"options":[{"label":"One (Recommended)"},` +
		`{"label":"(Recommended)","preview":"  "}]}`)
	labels := func(q decision.Question) (all []string) {
		for _, o := range q.Options {
			all = append(all, o.Label)
		}
		return all
	}
	first, second := asked.Questions[0], asked.Questions[1]
	if first.Question != "Which?" || !slices.Equal(labels(first), []string{"One", "Two", "Three"}) ||
		!slices.Equal(first.Recommended, []string{"1", "3"}) || first.Options[2].Detail != "last" {
		t.Errorf("the first question is read as %+v", first)
	}
	if !slices.Equal(labels(second), []string{"One", "(Recommended)"}) || !slices.Equal(second.Recommended, []string{"1"}) {
		t.Errorf("the second question is read as %+v", second)
	}
	if want := []sandbox.OptionPreview{{Question: 0, Option: 1, Shows: "two.txt"}}; !slices.Equal(asked.Previews, want) {
		t.Errorf("beside its options it shows %+v, want %+v", asked.Previews, want)
	}
	twice := ask(`{"question":"Which?","header":"A","multiSelect":false,"options":[{"label":"One (Recommended)"},` +
		`{"label":"Two (Recommended)"}]}`)
	if r := twice.Questions[0].Recommended; r != nil {
		t.Errorf("two options recommended for one answer are read as %q, want none", r)
	}
}

// A STEP IS WHAT IT DOES: an agent asking again words what a command is for, how long it
// may take and where it runs afresh, and its keys come in any order, none of which makes
// it another. WHAT IT DOES IS HELD EXACTLY: a word more, a bound lifted, a number past a
// float's precision, or the same words to another tool are a step nobody allowed.
//
// Mutation: hash the input as it was written, or drop a field that says what a step does,
// and this is red.
func TestAClaudeStepIsWhatItDoes(t *testing.T) {
	t.Parallel()
	step := func(tool, input string) string {
		return readPrompt(t, `{"tool_name":"`+tool+`","input":`+input+`,"tool_use_id":"toolu_1"}`).Step
	}
	for name, same := range map[string][3]string{
		"how a command is run": {"Bash", `{"command":"npm publish","description":"Publish it","timeout":60000}`,
			`{"command":"npm publish","description":"Publish the package again","run_in_background":true}`},
		"the order of its keys": {"Edit", `{"file_path":"/a","old_string":"x","new_string":"y"}`,
			`{"new_string":"y","old_string":"x","file_path":"/a"}`},
		"the file of a plan": {"ExitPlanMode", `{"plan":"Do it","planFilePath":"/a/one.md"}`,
			`{"plan":"Do it","planFilePath":"/a/two.md"}`},
	} {
		if step(same[0], same[1]) != step(same[0], same[2]) {
			t.Errorf("%s names another step", name)
		}
	}
	for name, other := range map[string][4]string{
		"another command": {"Bash", `{"command":"npm publish"}`, "Bash", `{"command":"npm publish --tag next"}`},
		"no sandbox": {"Bash", `{"command":"npm publish"}`, "Bash",
			`{"command":"npm publish","dangerouslyDisableSandbox":true}`},
		"a description that is what it says": {"mcp__linear__create", `{"title":"a","description":"x"}`,
			"mcp__linear__create", `{"title":"a","description":"y"}`},
		"a number past a float": {"mcp__x__y", `{"id":9007199254740993}`, "mcp__x__y", `{"id":9007199254740992}`},
		"another tool":          {"Read", `{"file_path":"/a"}`, "Write", `{"file_path":"/a"}`},
		"another plan":          {"ExitPlanMode", `{"plan":"Do it"}`, "ExitPlanMode", `{"plan":"Do it twice"}`},
	} {
		if step(other[0], other[1]) == step(other[2], other[3]) {
			t.Errorf("%s names the same step", name)
		}
	}
}

// AN ANSWER IS ONE CLAUDE CODE TAKES: a yes hands the step's input back as it was asked
// about, without which 2.1.163 refuses it, and a no carries its words alone, since with
// `interrupt` the run fails and its agent reads none.
//
// Mutation: leave the input out, or add the interrupt, and this is red.
func TestAnAnswerIsOneClaudeCodeTakes(t *testing.T) {
	t.Parallel()
	prompts := claudePrompts(t)
	asked := readPrompt(t, `{"tool_name":"Bash","input":{"command":"echo <a> & b","timeout":9007199254740993},"tool_use_id":"t"}`)
	for got, want := range map[string]string{
		prompts.Allow(asked):                              `{"behavior":"allow","updatedInput":{"command":"echo <a> & b","timeout":9007199254740993}}`,
		prompts.Deny("Not done: \"why\"\nEnd your turn."): `{"behavior":"deny","message":"Not done: \"why\"\nEnd your turn."}`,
	} {
		var g, w any
		if err := json.Unmarshal([]byte(got), &g); err != nil {
			t.Fatalf("the answer %s is no JSON: %v", got, err)
		}
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(g)
		b, _ := json.Marshal(w)
		if string(a) != string(b) {
			t.Errorf("the harness is answered %s, want %s", got, want)
		}
	}
	if !strings.Contains(prompts.Allow(asked), "9007199254740993") {
		t.Error("a number of the step's was rewritten in the answer")
	}
}

// WHAT CANNOT BE READ IS AN ERROR, never a step or a plan of nothing.
func TestAPromptClaudeCodeDidNotWriteIsNoStep(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]string{
		"no JSON": `{`, "no tool": `{"input":{"command":"ls"}}`, "no input": `{"tool_name":"Bash"}`,
		"an input of no fields": `{"tool_name":"Bash","input":"ls"}`, "nothing": ``,
		"no question":           `{"tool_name":"AskUserQuestion","input":{"questions":[]}}`,
		"questions of no shape": `{"tool_name":"AskUserQuestion","input":{"questions":"Which?"}}`,
	} {
		if asked, err := claudePrompts(t).Read(json.RawMessage(args)); err == nil {
			t.Errorf("%s was read as %+v", name, asked)
		}
	}
}

// A RUN HANDS ITS PROMPTS TO THE BRIDGE ONLY WHERE IT IS WIRED FOR THEM, for the harness
// ends at its first step where the server it is given lists no such tool. ITS QUESTION
// TOOL, which the flag alone has offered, is never refused it: what it asks reaches a
// person too. EVERY PERMISSION STAYS BYPASSED, wired or not.
//
// Mutation: pass the flag to every run, or refuse the question tool, and this is red.
func TestAClaudeRunHandsItsPromptsWhereItIsWired(t *testing.T) {
	t.Parallel()
	bridge := map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP,
		URL: "http://127.0.0.1:7/mcp/tok"}}
	for name, c := range map[string]struct {
		req     sandbox.RunRequest
		flag    []string
		refused []string
	}{
		"wired": {sandbox.RunRequest{Brief: "x", MCPServers: bridge, Prompts: promptWiring},
			[]string{"mcp__crewlet__permission_prompt"}, []string{"Workflow"}},
		"wired, its workflows on": {sandbox.RunRequest{Brief: "x", MCPServers: bridge, Prompts: promptWiring,
			Workflows: true, Limits: sandbox.Limits{MaxTurns: 5}},
			[]string{"mcp__crewlet__permission_prompt"}, nil},
		"no wiring": {sandbox.RunRequest{Brief: "x", MCPServers: bridge}, nil, []string{"Workflow"}},
		"no server": {sandbox.RunRequest{Brief: "x", Prompts: promptWiring}, nil, []string{"Workflow"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := sessionBox(t, "2.1.358")
			runToEnd(t, runner, b, c.req)
			argv := argvOf(t, b)
			if got := valuesOf(argv, "--permission-prompt-tool"); !slices.Equal(got, c.flag) {
				t.Errorf("the run hands its prompts to %q, want %q: %q", got, c.flag, argv)
			}
			if got := valuesOf(argv, "--disallowedTools"); !slices.Equal(got, c.refused) {
				t.Errorf("the run is refused %q, want %q: %q", got, c.refused, argv)
			}
			if got := valuesOf(argv, "--permission-mode"); !slices.Equal(got, []string{"bypassPermissions"}) {
				t.Errorf("the run's permissions are %q, want them bypassed: %q", got, argv)
			}
		})
	}
}

// valuesOf is every value flag is given in argv, up to the next flag.
func valuesOf(argv []string, flag string) []string {
	var values []string
	for i, arg := range argv {
		if arg != flag {
			continue
		}
		for _, value := range argv[i+1:] {
			if strings.HasPrefix(value, "-") {
				break
			}
			values = append(values, value)
		}
	}
	return values
}

// ONLY A HARNESS THAT HANDS ITS PROMPTS OVER HAS THEM READ: every other runner's word is
// that it has none, so its run's bridge lists no tool for them and its model is offered
// one nobody would call.
//
// Mutation: answer a reader for every harness, and this is red.
func TestOnlyAHarnessThatHandsItsPromptsOverHasThemRead(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		runner := executor.New(h)
		if got, want := runner.Prompts() != nil, runner.Name() == executor.ClaudeCodeName; got != want {
			t.Errorf("%s reads its harness's prompts: %v, want %v", runner.Name(), got, want)
		}
	}
}
