package executor

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// agyFixture is a stream or record Antigravity CLI 1.5.30 wrote against the
// stand-in model (the linux-x64 tarball, SHA-256 716f4af3c71492cb6b42a71bce39
// cce7f861c301f6919ba5348c295adb036060): plain ran run_command, two bridge
// calls and a subagent the deny refused; resumed continued it with a second
// brief; notes took a hook's system message; capped ended on the cap hook's
// terminate (its words this runner's); quota and badkey ended on the API's
// refusals; checkpoint compacted its conversation twice.
func agyFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "agy", "1.5.30", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// AN ANTIGRAVITY RUN IS CHARGED EACH RESPONSE'S OWN USAGE, never the result's,
// which sums the whole conversation on a resume (measured: the resumed
// fixture's result states 4,800 input tokens for a run of one 800-token
// request), and collects as its stream ended.
//
// Mutations, each red: charge result.usage; count every step as a request;
// read a refused tool's ERROR as its run; read any 429 as a spent quota.
func TestAnAntigravityStreamCollectsAsItEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture           string
		success, capped   bool
		turns, in, cached int
		text, err, limit  string
	}{
		{fixture: "plain.stream.jsonl", success: true, turns: 5, in: 5000, cached: 1000, text: "MARK-ANSWER done"},
		{fixture: "resumed.stream.jsonl", success: true, turns: 1, in: 1000, cached: 200, text: "OK"},
		{fixture: "capped.stream.jsonl", capped: true, turns: 2, in: 2000, cached: 400,
			err: "turn cap"},
		{fixture: "quota.stream.jsonl", err: "Quota exceeded", limit: "RESOURCE_EXHAUSTED"},
		// A per-minute limit agy retried in vain fails the run alone.
		{fixture: "perminute.stream.jsonl", err: "Error 429"},
		{fixture: "badkey.stream.jsonl", err: "API key not valid"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			res := AntigravityCLI{}.Parse(agyFixture(t, tc.fixture))
			if res.Success != tc.success || res.StoppedAtCap != tc.capped || res.Turns != tc.turns {
				t.Errorf("success %v, capped %v, turns %d; want %v, %v, %d (%s)", res.Success, res.StoppedAtCap,
					res.Turns, tc.success, tc.capped, tc.turns, res.Error)
			}
			if res.InputTokens != tc.in || res.CacheReadTokens != tc.cached {
				t.Errorf("charged %d input (%d cached), want %d (%d)", res.InputTokens, res.CacheReadTokens, tc.in,
					tc.cached)
			}
			if tc.text != "" && res.Text != tc.text {
				t.Errorf("answer %q, want %q", res.Text, tc.text)
			}
			if !strings.Contains(res.Error, tc.err) || (tc.err == "") != (res.Error == "") {
				t.Errorf("error %q, want one naming %q", res.Error, tc.err)
			}
			if !strings.Contains(res.Limits, tc.limit) || (tc.limit == "") != (res.Limits == "") {
				t.Errorf("limit report %q, want one naming %q", res.Limits, tc.limit)
			}
		})
	}
}

// AN ANTIGRAVITY CHECKPOINT IS CHARGED ONCE, ITS CALL COUNTED, AND IS NO STEP:
// its step sums the summary requests no response shows, which are spend, the
// run's Turns counting its call beside the responses' (the calls the tokens
// are spread over), and the responses alone are the run's steps.
// Measured on 1.5.30 against a stand-in giving each of 12 requests its own
// usage: six responses (2,034,207 input) and two checkpoints (3,028,470 for
// five summary requests, 609,690 for one) are its 5,672,367 exactly.
//
// Mutations, each red: skip a checkpoint's usage; charge it twice; count it
// as a step; leave its call out of Turns.
func TestAnAntigravityCheckpointIsChargedOnceAndIsNoStep(t *testing.T) {
	t.Parallel()
	dec := &agyEvents{}
	res := decodeAll(dec, agyFixture(t, "checkpoint.stream.jsonl"))
	if dec.Requests() != 6 {
		t.Errorf("the run's steps are %d; want the 6 responses", dec.Requests())
	}
	const input, cached, output = 5_672_367, 3_666, 5_886
	if res.InputTokens != input+cached || res.CacheReadTokens != cached || res.OutputTokens != output {
		t.Errorf("charged %d input (%d cached), %d output; want %d (%d), %d", res.InputTokens,
			res.CacheReadTokens, res.OutputTokens, input+cached, cached, output)
	}
	if res.Turns != 8 || !res.Success || res.Text != "OK" {
		t.Errorf("turns %d, success %v, answer %q; want 8 (six responses, two checkpoints), true, OK (%s)",
			res.Turns, res.Success, res.Text, res.Error)
	}
}

// A REFUSED TOOL THAT RAN FAILS THE RUN AT ITS FIRST STEP PAST ITS START: the
// hook's refusal is the ERROR written right after the start (measured), so a
// DONE, another step, or the result in its place means the hook failed open,
// and the watch's own line says the same. The script's watch reads the same
// lines and stops the harness on each (TestTheWatchStopsARefusedToolThatRan).
// A web search, and a command the agent manages itself, fail no run: only the
// watch says that a run denied the web made one.
//
// Mutations, each red: count only a DONE; take any ERROR as the refusal; refuse
// search_web or manage_task in every run.
func TestARefusedToolThatRanFailsTheRun(t *testing.T) {
	t.Parallel()
	const init = `{"event":"init","conversation_id":"c1","init":{"tools":[]}}`
	step := func(i int, state, kind, tool string) string {
		return `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":` +
			strconv.Itoa(i) + `,"state":"` + state + `","step_type":"` + kind +
			`","tool_name":"` + tool + `"}}`
	}
	const response = `{"event":"step_update","step_update":{"step_index":9,"state":"DONE","step_type":"agent_response","text_delta":"done"}}`
	const result = `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"done"}}`
	const every, web = "a tool every run is refused", "its model's entry denies the web"
	ran := func(kind, tool string) []string {
		return []string{step(2, "ACTIVE", kind, tool), step(2, "DONE", kind, tool), response, result}
	}
	for name, tc := range map[string]struct {
		lines []string
		says  string
	}{
		"refused": {[]string{step(2, "ACTIVE", "tool", "schedule"), step(2, "ERROR", "tool", "schedule"),
			response, result}, ""},
		"another tool's error": {[]string{step(2, "ACTIVE", "tool", "schedule"), step(3, "ERROR", "tool", "read_file"),
			response, result}, every},
		"done":                 {ran("subagent", "invoke_subagent"), every},
		"never ending":         {[]string{step(2, "ACTIVE", "tool", "schedule"), response, result}, every},
		"to the result":        {[]string{step(2, "ACTIVE", "tool", "swarm"), result}, every},
		"the watch":            {[]string{response, `{"event":"crewlet_denied","tool":"schedule"}`}, every},
		"a web search":         {ran("tool", "search_web"), ""},
		"one its entry denies": {[]string{response, `{"event":"crewlet_denied","tool":"search_web"}`}, web},
		"its own command":      {ran("tool", "manage_task"), ""},
		"an allowed one":       {ran("tool", "read_file"), ""},
	} {
		res := AntigravityCLI{}.Parse([]byte(init + "\n" + strings.Join(tc.lines, "\n") + "\n"))
		if res.Success != (tc.says == "") || !strings.Contains(res.Error, tc.says) || tc.says == "" && res.Error != "" {
			t.Errorf("%s: error %q, success %v; want one saying %q", name, res.Error, res.Success, tc.says)
		}
	}
}

// THE WATCH STOPS A REFUSED TOOL THAT RAN, as the decoder reads one, and
// leaves a refusal and an allowed tool alone, a web search among them but in a
// run denied the web: the box's own sed and awk read the stream the harness is
// writing, its last line held back as maybe partial.
//
// Mutations, each red: read the last line; take any next line as the refusal;
// watch for a search in every run, or in none.
func TestTheWatchStopsARefusedToolThatRan(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"sed", "awk", "sleep"} {
		prereqtest.OnPath(t, tool, "the case runs the run's watch", "install "+tool)
	}
	const active = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"schedule"}}`
	searched := []string{strings.NewReplacer("schedule", "search_web", "ACTIVE", "DONE").Replace(active), "{}"}
	for name, tc := range map[string]struct {
		lines     []string
		webDenied bool
		denied    string
	}{
		"refused": {lines: []string{active, strings.Replace(active, "ACTIVE", "ERROR", 1), "{}"}},
		"ran on": {lines: []string{active, `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response"}}`, "{}"},
			denied: "schedule"},
		"done": {lines: []string{strings.NewReplacer("schedule", "invoke_subagent", "ACTIVE", "DONE", `"tool"`, `"subagent"`).Replace(active),
			"{}"}, denied: "invoke_subagent"},
		"a web search":         {lines: searched},
		"one its entry denies": {lines: searched, webDenied: true, denied: "search_web"},
		"allowed":              {lines: []string{strings.Replace(active, "schedule", "read_file", 1), "{}", "{}"}},
		"partial last":         {lines: []string{active, `{"event":"step_upd`}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := Paths{Home: t.TempDir()}
			if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			stream := strings.Join(tc.lines, "\n")
			if !strings.HasPrefix(name, "partial") {
				stream += "\n"
			}
			if err := os.WriteFile(paths.Result(), []byte(stream), 0o600); err != nil {
				t.Fatal(err)
			}
			// THE HARNESS IS A SLEEP the watch ends or outlives: a stop is
			// read off the file it writes, never off the time taken.
			script := agyWatch(paths, agyRefused(tc.webDenied)) + `sleep 5 & harness=$!; ( sleep 1; kill "$harness" 2> /dev/null ) & agywatch; wait "$harness"`
			_ = exec.Command("sh", "-c", script).Run()
			got, _ := os.ReadFile(paths.AgyDenied())
			if strings.TrimSpace(string(got)) != tc.denied {
				t.Errorf("the watch named %q, want %q", got, tc.denied)
			}
		})
	}
}

// AN ANTIGRAVITY HOOK'S ANSWER HOLDS ONLY KEYS 1.5.30 READS once the note
// helper takes the token out, since it fails a hook open on any other
// (measured): injectSteps' system message between steps, the continue and its
// reason at the finish, each message ending with the take's token.
//
// Mutation: answer the finish with injectSteps, or leave a key of ours in.
func TestAnAntigravityHookAnswerHoldsOnlyItsHarnesssKeys(t *testing.T) {
	t.Parallel()
	const take = "0f0e0d0c-0000-4000-8000-000000000001"
	token := claudeTakeToken(take)
	for event, want := range map[string]string{
		claudeEventToolBatch: `{"injectSteps":[{"systemMessage":{"systemMessage":"one\n\ntwo\n\n` + token + `"}}]}`,
		claudeEventFinish:    `{"decision":"continue","reason":"one\n\ntwo\n\n` + token + `"}`,
	} {
		answer := AntigravityCLI{}.hookAnswer(event, take, []HookNote{{Message: "one"}, {Message: "two"}})
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(answer), &fields); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
		if string(fields[museTakeField]) != museJSONString(token) {
			t.Errorf("%s: the answer carries %s for its token, want %s", event, fields[museTakeField], token)
		}
		delete(fields, museTakeField)
		rest, _ := json.Marshal(fields)
		if string(rest) != want {
			t.Errorf("%s: the harness is handed %s, want %s", event, rest, want)
		}
	}
}

// A TAKE IS HELD ONCE A RESPONSE FOLLOWS THE SYSTEM MESSAGE THAT ENDS WITH ITS
// TOKEN, framed as 1.5.30 records a PreInvocation's and a Stop's (the notes
// fixture's row, and a Stop's head); a token no response follows is not.
//
// Mutation: hold a token at its message; read the message whole.
func TestAnAntigravityTakeIsHeldOnceAResponseFollowsIt(t *testing.T) {
	t.Parallel()
	held, waiting := claudeTakeToken("0f0e0d0c-0000-4000-8000-00000000000a"),
		claudeTakeToken("0f0e0d0c-0000-4000-8000-00000000000b")
	frame := func(head, token string) string {
		content := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n" + agyHookFrame + head +
			"a note\n\n" + token + "\n</SYSTEM_MESSAGE>"
		line, _ := json.Marshal(map[string]string{"type": agyStepSystem, "content": content})
		return string(line)
	}
	record := strings.Join([]string{
		`{"type":"USER_INPUT","content":"go"}`, frame(agyInjectHead, held),
		`{"type":"PLANNER_RESPONSE","content":"ok"}`, frame(agyStopFrame, waiting), ""}, "\n")
	got, err := agyHeld(t.Context(), strings.NewReader(record))
	if err != nil || !got[held] || got[waiting] || len(got) != 1 {
		t.Errorf("held %v (%v), want %s alone", got, err, held)
	}
}

// THE HOOKS DENY EXACTLY THE REFUSED TOOLS, search_web among them only where
// the run's entry denies the web, under the run's own hook name, and run the
// note helper: the cap's and the notes' hook where the run has either, the clone
// hook always; a capped run's records each request it sends where its live
// count reads them ([Paths.AgyFired]).
//
// Mutations, each red: an unanchored matcher; a search refused in every run, or
// in none; the cap hook without a cap; no record of requests sent, or one on an
// uncapped run.
func TestAntigravityHooksDenyTheRefusedToolsAlone(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/agent"}
	for name, tc := range map[string]struct {
		req   sandbox.RunRequest
		notes bool
	}{
		"bare":       {},
		"capped":     {req: sandbox.RunRequest{Limits: sandbox.Limits{MaxTurns: 7}}},
		"notes":      {notes: true},
		"web denied": {req: sandbox.RunRequest{WebDenied: true}},
	} {
		raw, err := agyHooks(paths, "crewlet_ab12", tc.req.WebDenied, tc.req.Limits.MaxTurns, tc.notes, false)
		if err != nil {
			t.Fatal(err)
		}
		var hooks map[string]struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
			}
			PreInvocation []struct {
				Command string `json:"command"`
			}
			Stop []struct {
				Command string `json:"command"`
			}
		}
		if err = json.Unmarshal(raw, &hooks); err != nil || len(hooks) != 1 {
			t.Fatalf("%s: %s (%v)", name, raw, err)
		}
		h := hooks["crewlet_ab12"]
		for _, tool := range append(slices.Clone(agyDenied), "search_web", "manage_task", "read_file", "call_mcp_tool", "xschedule") {
			denies := 0
			for _, g := range h.PreToolUse {
				if regexp.MustCompile(g.Matcher).MatchString(tool) {
					denies++
				}
			}
			want := 0
			if slices.Contains(agyDenied, tool) || tool == "search_web" && tc.req.WebDenied {
				want = 1
			}
			if denies != want {
				t.Errorf("%s: %d hooks deny %s, want %d", name, denies, tool, want)
			}
		}
		capHook := 0
		for _, c := range h.PreInvocation {
			if strings.Contains(c.Command, "agy-hook") {
				capHook++
				if fired := strings.Contains(c.Command, " -fired '"+paths.AgyFired()+"'"); fired != (tc.req.Limits.MaxTurns > 0) {
					t.Errorf("%s: the cap hook records the requests sent: %v", name, fired)
				}
			}
		}
		if len(h.PreInvocation) == 0 || len(h.Stop) != 1 || strings.Contains(h.Stop[0].Command, "agy-hook") != tc.notes ||
			(capHook > 0) != (tc.notes || tc.req.Limits.MaxTurns > 0) {
			t.Errorf("%s: PreInvocation %v, Stop %v", name, h.PreInvocation, h.Stop)
		}
	}
}

// AN ANTIGRAVITY RUN IS TOLD WHERE ITS REPOSITORIES ARE AND WHERE ITS COMMANDS
// START, two directories that are not one: a clone goes into the workspace, and
// run_command starts in the first `--add-dir`, the home.
//
// Mutation: say the repositories are where the commands start, and this goes red.
func TestAnAgyRunIsToldWhereItsRepositoriesAre(t *testing.T) {
	t.Parallel()
	const want = "Your repositories are in `/home/u/workspace`, and a command of yours starts in `/home/u`: "
	if got := (AntigravityCLI{}).system(sandbox.RunRequest{System: "SEAT"}, nil, Paths{Home: "/home/u"}); !strings.HasPrefix(got, want) {
		t.Errorf("the run's standing text opens %.200q, want %q", got, want)
	}
}

// EVERY START RUNS IN THE SAME DIRECTORY, staged afresh: two starts in one box
// run at one path, and nothing the first left there reaches the second.
//
// Mutation: make the directory per start (mktemp -d), and the paths differ.
func TestEveryAntigravityStartRunsInTheSameDirectoryStagedAfresh(t *testing.T) {
	t.Parallel()
	tmp, st := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(st, "AGENTS.md"), []byte("staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-c",
			"st="+shellword.Quote(st)+"\n"+agyRunDir()+`trap - EXIT; printf '%s' "$rd"`)
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the run directory's script: %v", err)
		}
		return string(out)
	}
	first := start()
	if err := os.WriteFile(filepath.Join(first, "left.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := start()
	if second != first {
		t.Errorf("two starts ran in %s and %s, want one path", first, second)
	}
	if _, err := os.Stat(filepath.Join(second, "left.txt")); err == nil {
		t.Error("a file the first start left reached the second")
	}
	if _, err := os.Stat(filepath.Join(second, "AGENTS.md")); err != nil {
		t.Errorf("the second start was not staged: %v", err)
	}
}

// THE BOX'S REFUSAL IS PRINTED WHOLE: each deny hook, run as Antigravity CLI
// runs one (`sh -c`, measured on 1.5.30), prints the refusal and its reason, a
// search's of a run denied the web the web's own.
//
// Mutations, each red: write a hook's printf by hand with a quote in its reason;
// answer a search with the reason of a tool no run has.
func TestAntigravitysBoxRefusalIsPrintedWhole(t *testing.T) {
	t.Parallel()
	raw, err := agyHooks(Paths{Home: "/home/agent"}, "crewlet_ab12", true, 0, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]struct {
		PreToolUse []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
	}
	if err = json.Unmarshal(raw, &hooks); err != nil {
		t.Fatalf("%s (%v)", raw, err)
	}
	for tool, why := range map[string]string{"schedule": agyDeniedWhy, "search_web": agyWebDeniedWhy} {
		said := 0
		for _, g := range hooks["crewlet_ab12"].PreToolUse {
			if !regexp.MustCompile(g.Matcher).MatchString(tool) {
				continue
			}
			for _, h := range g.Hooks {
				said++
				out, err := exec.CommandContext(t.Context(), "sh", "-c", h.Command).Output() //nolint:gosec // the run's own hook
				var got harnessprofile.Refusal
				if err != nil || json.Unmarshal(out, &got) != nil ||
					got != (harnessprofile.Refusal{Decision: "deny", Reason: why}) {
					t.Errorf("a call of %s: the hook %q printed %q (%v), want %q", tool, h.Command, out, err, why)
				}
			}
		}
		if said != 1 {
			t.Errorf("a call of %s is answered by %d hooks, want one", tool, said)
		}
	}
}

// agyBox is a fake box of a machine the note helper is built for, which every
// Antigravity CLI run needs ([agyHelper]).
func agyBox() *sandbox.FakeSandbox {
	box := sandbox.NewFakeSandbox("b")
	box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if cmd == noteHelperUname {
			return sandbox.ExecResult{Stdout: "Linux x86_64\n"}, nil
		}
		return sandbox.ExecResult{}, nil
	}
	return box
}

// EVERY START IS AN AGENT OF ITS OWN, a resumed one's included: each start's
// stage, and a continued run's fresh stage beside it, holds the agent its
// agent file names, its file named for it, and two starts never share one.
//
// Mutation: draw the agent's name once for the process.
func TestEveryAntigravityStartIsAnAgentOfItsOwn(t *testing.T) {
	t.Parallel()
	box := agyBox()
	paths := PathsFor(box)
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp"}}
	seen := map[string]bool{}
	for i, start := range []struct {
		req     sandbox.RunRequest
		session Session
	}{
		{sandbox.RunRequest{Brief: "one", MCPServers: bridge}, Session{}},
		{sandbox.RunRequest{Brief: "two", MCPServers: bridge, Resume: "c1"}, Session{Continues: true}},
	} {
		if _, err := (AntigravityCLI{}).WriteConfig(t.Context(), box, start.req, start.session, paths); err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
		agent := strings.TrimSuffix(readBox(t, box, paths.AgyAgent()), "\n")
		if agent == "" || seen[agent] {
			t.Fatalf("start %d runs as the agent %q, after %v", i+1, agent, seen)
		}
		seen[agent] = true
		stages := []string{paths.AgyStage()}
		if start.session.Continues {
			stages = append(stages, paths.AgyStageFresh())
		}
		for _, stage := range stages {
			if def := readBox(t, box, stage+"/.agents/agents/"+agent+".md"); def != string(agyAgent(agent, agyDenied)) {
				t.Errorf("start %d's %s holds the agent:\n%s", i+1, stage, def)
			}
		}
	}
}

// THE RUN'S AGENT LISTS THE BUILTINS A RUN USES, its web search among them but
// where its entry denies the web, and agy adds four to every agent (measured on
// 1.5.30 and 1.6.4): its model is declared none the run is refused.
//
// Mutations, each red: list send_message, or any refused tool; leave the search
// out of every run, or in one denied the web.
func TestTheAntigravityRunsAgentListsNoToolItsRunIsRefused(t *testing.T) {
	t.Parallel()
	box := agyBox()
	paths := PathsFor(box)
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp"}}
	for _, webDenied := range []bool{false, true} {
		req := sandbox.RunRequest{Brief: "x", MCPServers: bridge, WebDenied: webDenied}
		if _, err := (AntigravityCLI{}).WriteConfig(t.Context(), box, req, Session{}, paths); err != nil {
			t.Fatal(err)
		}
		agent := strings.TrimSpace(readBox(t, box, paths.AgyAgent()))
		var tools []string
		inTools := false
		for l := range strings.Lines(readBox(t, box, paths.AgyStage()+"/.agents/agents/"+agent+".md")) {
			switch tool, item := strings.CutPrefix(strings.TrimRight(l, "\n"), "  - "); {
			case strings.TrimSpace(l) == "tools:":
				inTools = true
			case inTools && item:
				tools = append(tools, tool)
			default:
				inTools = false
			}
		}
		want := []string{"edit_file", "read_file", "run_command", "search_web", "update_steps", "write_file"}
		if webDenied {
			want = []string{"edit_file", "read_file", "run_command", "update_steps", "write_file"}
		}
		if !slices.Equal(tools, want) {
			t.Errorf("web denied %v: the run's agent lists %q, want %q", webDenied, tools, want)
		}
		adds := []string{"call_mcp_tool", "list_resources", "manage_task", "read_resource"}
		for _, tool := range slices.Concat(tools, adds) {
			if slices.Contains(agyRefused(webDenied), tool) {
				t.Errorf("web denied %v: the run's model is declared %s, which the run is refused", webDenied, tool)
			}
		}
	}
}

// AN UNKNOWN AGENT NAMES THE FILE THE RUN WRITES: agy's own words (measured
// on 1.5.30) name only the agent, which nobody can look for.
//
// Mutation: report agy's words alone.
func TestAnAntigravityRunWhoseAgentIsUnknownNamesItsFile(t *testing.T) {
	t.Parallel()
	res := AntigravityCLI{}.Parse([]byte(`{"event":"result","result":{"status":"ERROR",` +
		`"error":"unknown agent \"crewlet-ab12cd\" (no custom agents are available)"}}` + "\n"))
	for _, want := range []string{".agents/agents/<its agent>.md", agyRunName, `unknown agent "crewlet-ab12cd"`} {
		if res.Success || !strings.Contains(res.Error, want) {
			t.Errorf("error %q, success %v; want one naming %q", res.Error, res.Success, want)
		}
	}
}

// A RUN'S STAGE IS WRITTEN WHOLE FOR EACH START: a later run's hooks.json holds
// its own hooks alone, never an earlier run's take or cap, and its names are
// new, so nothing an earlier run left loads.
//
// Mutation: write the hooks file only where the run takes notes.
func TestAnAntigravityRunsStageHoldsNoEarlierRunsHooks(t *testing.T) {
	t.Parallel()
	box := agyBox()
	paths := PathsFor(box)
	bridge := map[string]sandbox.MCPServer{"crewlet": {Transport: sandbox.TransportHTTP, URL: "http://bridge.example.com/mcp",
		Headers: map[string]string{"Authorization": "Bearer t"}}}
	var first string
	for i, req := range []sandbox.RunRequest{
		{Brief: "one", MCPServers: bridge, Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take"}},
		{Brief: "two", MCPServers: bridge},
	} {
		if _, err := (AntigravityCLI{}).WriteConfig(t.Context(), box, req, Session{}, paths); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		hooks := readBox(t, box, paths.AgyStage()+"/.agents/hooks.json")
		if i == 0 {
			first = hooks
			continue
		}
		if strings.Contains(hooks, "agy-hook") || hooks == first {
			t.Errorf("the second run's hooks hold the first's:\n%s\n%s", first, hooks)
		}
		mcp := readBox(t, box, paths.AgyStage()+"/.agents/mcp_config.json")
		if !strings.Contains(mcp, `"url":"http://bridge.example.com/mcp"`) || !strings.Contains(mcp, "Bearer t") {
			t.Errorf("the bridge is not handed over HTTP with its headers: %s", mcp)
		}
	}
}

// AN MCP CALL IS LOGGED AS ITS SERVER'S TOOL: made through call_mcp_tool,
// whose arguments 1.5.30 forwards as the model wrote them, an object or a
// string (measured).
//
// Mutation: read call_mcp_tool's arguments as a string alone, and the object
// call is logged as call_mcp_tool.
func TestAnAntigravityMCPCallIsLoggedAsItsServersTool(t *testing.T) {
	t.Parallel()
	step := func(index int, state, name, params string) string {
		return `{"event":"step_update","step_update":{"conversation_id":"c","step_index":` + strconv.Itoa(index) +
			`,"state":"` + state + `","step_type":"tool","tool_name":"` + name + `","tool_info":{"name":"` + name +
			`","parameters":` + params + `}}}`
	}
	lines := []string{
		`{"event":"init","conversation_id":"c","init":{"cwd":"/run","tools":[]}}`,
		step(2, "ACTIVE", "call_mcp_tool", `{"ServerName":"github_ab12cd","ToolName":"create_issue","Arguments":{"title":"OBJECT-ARGS"}}`),
		step(2, "DONE", "call_mcp_tool", `{"ServerName":"github_ab12cd","ToolName":"create_issue","Arguments":{"title":"OBJECT-ARGS"}}`),
		step(3, "ACTIVE", "call_mcp_tool", `{"ServerName":"github_ab12cd","ToolName":"get_issue","Arguments":"{\"n\":7}"}`),
		step(3, "DONE", "call_mcp_tool", `{"ServerName":"github_ab12cd","ToolName":"get_issue","Arguments":"{\"n\":7}"}`),
		`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"ok","usage":{}}}`,
	}
	got := AntigravityCLI{}.Parse([]byte(strings.Join(lines, "\n") + "\n")).Transcript
	for _, want := range []string{"github_ab12cd/create_issue", "OBJECT-ARGS",
		"github_ab12cd/get_issue", `{"n":7}`} {
		if !strings.Contains(got, want) {
			t.Errorf("the transcript does not hold %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, agyCallMCPTool) {
		t.Errorf("the transcript logs a call under the harness's route rather than its tool:\n%s", got)
	}
}

// A RUN AND A CALL ARE HELD TO ONE BOUND ON THEIR AGENTS.md: the runner's
// refusal and the profile's are the one figure 1.5.30 cuts a rules file at.
//
// Mutation: move either figure.
func TestARunAndACallShareTheirInstructionsBound(t *testing.T) {
	t.Parallel()
	p, ok := harnessprofile.Builtin(AntigravityCLIName)
	if !ok || p.AppendSystemPrompt.File == nil {
		t.Fatal("no antigravity-cli profile with an AGENTS.md channel")
	}
	if got := p.AppendSystemPrompt.File.MaxBytes; got != agyRuleMax {
		t.Errorf("the profile bounds a call's AGENTS.md at %d, the runner a run's at %d", got, agyRuleMax)
	}
}

// A RUN PAST WHAT ANTIGRAVITY CLI KEEPS OF AGENTS.md IS REFUSED NAMING WHAT A
// PERSON CAN SHORTEN, the seat's prompt and policies, never a memory a seat
// does not have.
//
// Mutation, red: name the seat's memory in the refusal, or start the run.
func TestAnOversizeAntigravityRunNamesOnlyThePromptAndPolicies(t *testing.T) {
	t.Parallel()
	box := agyBox()
	_, err := (AntigravityCLI{}).WriteConfig(t.Context(), box,
		sandbox.RunRequest{System: strings.Repeat("x", agyRuleMax+1)}, Session{}, PathsFor(box))
	switch {
	case err == nil:
		t.Fatal("an oversize run started")
	case strings.Contains(err.Error(), "memory"):
		t.Errorf("the refusal names a memory to shorten: %v", err)
	case !strings.Contains(err.Error(), "prompt") || !strings.Contains(err.Error(), "policies"):
		t.Errorf("the refusal does not name the prompt and policies: %v", err)
	}
}
