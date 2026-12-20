package executor

import (
	"cmp"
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

// AN ANTIGRAVITY CHECKPOINT IS CHARGED ONCE AND COUNTED: its step sums the
// summary requests no response shows, and the responses are the other requests.
// Measured on 1.5.30 against a stand-in giving each of 12 requests its own
// usage: six responses (2,034,207 input) and two checkpoints (3,028,470 for
// five summary requests, 609,690 for one) are its 5,672,367 exactly.
//
// Mutations, each red: skip a checkpoint's usage; charge it twice; count no
// request for it.
func TestAnAntigravityCheckpointIsChargedOnceAndCounted(t *testing.T) {
	t.Parallel()
	res := AntigravityCLI{}.Parse(agyFixture(t, "checkpoint.stream.jsonl"))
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
//
// Mutations, each red: count only a DONE; take any ERROR as the refusal.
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
	for name, tc := range map[string]struct {
		lines  []string
		denied bool
	}{
		"refused": {[]string{step(2, "ACTIVE", "tool", "schedule"), step(2, "ERROR", "tool", "schedule"),
			response, result}, false},
		"another tool's error": {[]string{step(2, "ACTIVE", "tool", "schedule"), step(3, "ERROR", "tool", "read_file"),
			response, result}, true},
		"done":           {[]string{step(2, "ACTIVE", "subagent", "invoke_subagent"), step(2, "DONE", "subagent", "invoke_subagent"), response, result}, true},
		"never ending":   {[]string{step(2, "ACTIVE", "tool", "schedule"), response, result}, true},
		"to the result":  {[]string{step(2, "ACTIVE", "tool", "swarm"), result}, true},
		"the watch":      {[]string{response, `{"event":"crewlet_denied","tool":"manage_task"}`}, true},
		"a web search":   {[]string{step(2, "ACTIVE", "tool", "search_web"), step(2, "DONE", "tool", "search_web"), response, result}, true},
		"an allowed one": {[]string{step(2, "ACTIVE", "tool", "read_file"), step(2, "DONE", "tool", "read_file"), response, result}, false},
	} {
		res := AntigravityCLI{}.Parse([]byte(init + "\n" + strings.Join(tc.lines, "\n") + "\n"))
		if got := strings.Contains(res.Error, "a tool every run is refused"); got != tc.denied || got && res.Success {
			t.Errorf("%s: error %q, success %v; want refused %v", name, res.Error, res.Success, tc.denied)
		}
		if web := strings.Contains(res.Error, "the model request it made"); web != (name == "a web search") {
			t.Errorf("%s: error %q names the unmetered request: %v", name, res.Error, web)
		}
	}
}

// THE WATCH STOPS A REFUSED TOOL THAT RAN, as the decoder reads one, and
// leaves a refusal and an allowed tool alone: the box's own sed and awk read
// the stream the harness is writing, its last line held back as maybe partial.
//
// Mutations, each red: read the last line; take any next line as the refusal.
func TestTheWatchStopsARefusedToolThatRan(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"sed", "awk", "sleep"} {
		prereqtest.OnPath(t, tool, "the case runs the run's watch", "install "+tool)
	}
	const active = `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"schedule"}}`
	for name, tc := range map[string]struct {
		lines  []string
		denied string
	}{
		"refused": {[]string{active, strings.Replace(active, "ACTIVE", "ERROR", 1), "{}"}, ""},
		"ran on":  {[]string{active, `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response"}}`, "{}"}, "schedule"},
		"done": {[]string{strings.NewReplacer("schedule", "invoke_subagent", "ACTIVE", "DONE", `"tool"`, `"subagent"`).Replace(active),
			"{}"}, "invoke_subagent"},
		"a web search": {[]string{strings.NewReplacer("schedule", "search_web", "ACTIVE", "DONE").Replace(active), "{}"},
			"search_web"},
		"allowed":      {[]string{strings.Replace(active, "schedule", "read_file", 1), "{}", "{}"}, ""},
		"partial last": {[]string{active, `{"event":"step_upd`}, ""},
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
			script := agyWatch(paths) + `sleep 5 & harness=$!; ( sleep 1; kill "$harness" 2> /dev/null ) & agywatch; wait "$harness"`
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

// THE HOOKS DENY EXACTLY THE REFUSED TOOLS, search_web among them on every
// run, the web denied or not, under the run's own hook name, and run the note
// helper only where the box holds it: the cap's and the notes' hook where the
// run has either, the clone hook always; a capped run's records each request
// it sends where its live count reads them ([Paths.AgyFired]).
//
// Mutations, each red: an unanchored matcher; the cap hook without a cap; no
// record of requests sent, or one on an uncapped run.
func TestAntigravityHooksDenyTheRefusedToolsAlone(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/agent"}
	for name, tc := range map[string]struct {
		req           sandbox.RunRequest
		notes, helper bool
	}{
		"bare":       {helper: true},
		"capped":     {req: sandbox.RunRequest{Limits: sandbox.Limits{MaxTurns: 7}}, helper: true},
		"notes":      {notes: true, helper: true},
		"web denied": {req: sandbox.RunRequest{WebDenied: true}, helper: true},
		"no helper":  {},
	} {
		raw, err := agyHooks(paths, "crewlet_ab12", tc.req.Limits.MaxTurns, tc.notes, tc.helper, false)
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
		match := regexp.MustCompile(h.PreToolUse[0].Matcher)
		for _, tool := range append(slices.Clone(agyDenied), "search_web", "read_file", "call_mcp_tool", "xschedule") {
			want := tool != "read_file" && tool != "call_mcp_tool" && tool != "xschedule"
			if match.MatchString(tool) != want {
				t.Errorf("%s: the deny matches %s: %v", name, tool, !want)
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
			"st="+shellword.Quote(st)+"\n"+agyRunDir()+`printf '%s' "$rd"`)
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

// THE BOX'S REFUSAL IS PRINTED WHOLE: its deny hook, run as Antigravity CLI
// runs one (`sh -c`, measured on 1.5.30), prints the refusal and its reason.
//
// Mutation: write the hook's printf by hand with a quote in its reason.
func TestAntigravitysBoxRefusalIsPrintedWhole(t *testing.T) {
	t.Parallel()
	raw, err := agyHooks(Paths{Home: "/home/agent"}, "crewlet_ab12", 0, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]struct {
		PreToolUse []struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
	}
	if err = json.Unmarshal(raw, &hooks); err != nil || len(hooks["crewlet_ab12"].PreToolUse) != 1 {
		t.Fatalf("%s (%v)", raw, err)
	}
	for _, h := range hooks["crewlet_ab12"].PreToolUse[0].Hooks {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", h.Command).Output() //nolint:gosec // the run's own hook
		var got harnessprofile.Refusal
		if err != nil || json.Unmarshal(out, &got) != nil ||
			got != (harnessprofile.Refusal{Decision: "deny", Reason: agyDeniedWhy}) {
			t.Errorf("the hook %q printed %q (%v)", h.Command, out, err)
		}
	}
}

// agyGuardHome is a box home for the guard's cases: the run's names, a
// checkout `repo` and another `other`, and files, by path relative to it.
func agyGuardHome(t *testing.T, names string, files map[string]string) Paths {
	t.Helper()
	paths := Paths{Home: t.TempDir()}
	for rel, body := range map[string]string{".crewlet/agy-names": cmp.Or(names,
		"server crewlet_ab12\nhook crewlet_cd34\nagent crewlet-ef56ab\n"),
		".gemini/config/hooks.json": `{"someone_else":{}}`, "repo/.git/HEAD": "ref: refs/heads/main\n",
		"other/.git/HEAD": "ref: refs/heads/main\n"} {
		files[rel] = cmp.Or(files[rel], body)
	}
	for rel, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(paths.Home, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(paths.Home, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(paths.AgyCheckouts(), 0o700); err != nil {
		t.Fatal(err)
	}
	return paths
}

// runAgyGuard runs the guard over paths: agyguard, then, where it passed,
// agyguardrepos; answering whether the run was refused, what it said, and
// the refused checkouts' file.
func runAgyGuard(t *testing.T, paths Paths, after string) (bool, string, string) {
	t.Helper()
	out, err := exec.Command("sh", "-c", agyGuard(paths)+"agyguard || exit 1\nagyguardrepos || exit 2\n"+after).
		CombinedOutput()
	refused, _ := os.ReadFile(paths.AgyCheckoutRefused())
	return err != nil, string(out), string(refused)
}

// THE GUARD REFUSES A RUN WHERE A hooks.json OR mcp_config.json AGY LOADS
// FROM THE HOME NAMES ONE OF ITS OWN NAMES, which would switch its hooks off
// or shadow its bridge (measured on 1.5.30), naming the file, in every root
// spelling and plugin directory. A CHECKOUT'S SUCH FILE REFUSES ONLY THAT
// CHECKOUT (ADR-0214), named on stderr and in the refused file, so the launch
// adds it as no root. A file agy does not load and any other name pass.
//
// Mutations, each red: drop a spelling; skip the checkouts' roots; skip a
// plugin directory or a plugin's hooks/hooks.json; refuse the run for a
// checkout's file.
func TestTheAntigravityGuardRefusesAFileNamingTheRunsNames(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"grep", "tr"} {
		prereqtest.OnPath(t, tool, "the case runs the guard", "install "+tool)
	}
	const home, repo, none = "home", "repo", ""
	refused := map[string]string{".gemini/config/hooks.json": home, ".gemini/config/mcp_config.json": home, "": none,
		".gemini/plugins/p/hooks.json": none, ".agents/plugins/m/p/hooks.json": none,
		"repo/.agent/plugins/m/p/hooks/hooks.json": none, "notes/.agents/hooks.json": none}
	for _, plugins := range []string{".gemini/config/plugins/p/", ".gemini/antigravity-cli/plugins/p/"} {
		for _, f := range []string{"hooks.json", "hooks/hooks.json", "mcp_config.json"} {
			refused[plugins+f] = home
		}
	}
	for root, by := range map[string]string{"": home, "repo/": repo} {
		for _, dir := range []string{".agents", ".agent", "_agents", "_agent"} {
			for _, f := range []string{"hooks.json", "mcp_config.json", "plugins/p/hooks.json",
				"plugins/p/hooks/hooks.json", "plugins/p/mcp_config.json"} {
				refused[root+dir+"/"+f] = by
			}
		}
	}
	for file, by := range refused {
		name := cmp.Or(file, "no file")
		files := map[string]string{}
		if file != "" {
			files[file] = `{"crewlet_cd34":{"enabled":false},"mcpServers":{"crewlet_ab12":{}}}`
		}
		paths := agyGuardHome(t, "", files)
		stopped, out, listed := runAgyGuard(t, paths, "")
		named := strings.Contains(out, filepath.Join(paths.Home, file)) ||
			strings.Contains(out, strings.TrimPrefix(file, "repo/"))
		switch {
		case stopped != (by == home):
			t.Errorf("%s: refused the run %v, want %v: %s", name, stopped, by == home, out)
		case by != none && !named:
			t.Errorf("%s: the guard does not name the file: %s", name, out)
		case (by == repo) != strings.HasPrefix(listed, "repo\t"):
			t.Errorf("%s: the refused checkouts are %q, want repo listed %v", name, listed, by == repo)
		case strings.Count(listed, "\n") > 1 || strings.Contains(listed, "other"):
			t.Errorf("%s: the refused checkouts are %q, want at most repo, once", name, listed)
		}
	}
}

// A CHECKOUT DECLARING AN MCP SERVER UNDER CREWLET'S OWN NAME IS ADDED AS NO
// ROOT, whatever its spacing, in each spelling and plugin; the run goes on,
// and the home's, the person's own, is not the guard's to refuse. A server
// whose command or argument is crewlet, or a longer name, passes.
//
// Mutations, each red: match the name only on one line; refuse the run for
// it; skip a plugin's mcp_config.json.
func TestAnAntigravityCheckoutDeclaringCrewletsServerIsNotAdded(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"grep", "tr"} {
		prereqtest.OnPath(t, tool, "the case runs the guard", "install "+tool)
	}
	for name, tc := range map[string]struct {
		file, body string
		refused    bool
	}{
		"a root's server":           {"repo/.agents/mcp_config.json", `{"mcpServers":{"crewlet":{"command":"x"}}}`, true},
		"spread over lines":         {"repo/_agent/mcp_config.json", "{\"mcpServers\": {\n  \"crewlet\"\n  : {}}}", true},
		"a plugin's server":         {"repo/.agent/plugins/p/mcp_config.json", `{"mcpServers":{"crewlet": {}}}`, true},
		"the home's own":            {".agents/mcp_config.json", `{"mcpServers":{"crewlet":{}}}`, false},
		"crewlet as its command":    {"repo/.agents/mcp_config.json", `{"mcpServers":{"ci":{"command":"crewlet"}}}`, false},
		"a longer name":             {"repo/.agents/mcp_config.json", `{"mcpServers":{"crewlet-x":{}}}`, false},
		"in a file agy never reads": {"repo/.agents/servers.json", `{"mcpServers":{"crewlet":{}}}`, false},
	} {
		paths := agyGuardHome(t, "", map[string]string{tc.file: tc.body})
		stopped, out, listed := runAgyGuard(t, paths, "")
		switch {
		case stopped:
			t.Errorf("%s: the run was refused: %s", name, out)
		case tc.refused != strings.HasPrefix(listed, "repo\t"):
			t.Errorf("%s: the refused checkouts are %q, want repo listed %v (%s)", name, listed, tc.refused, out)
		case tc.refused && !strings.Contains(listed, "named crewlet"):
			t.Errorf("%s: the refusal %q does not say why", name, listed)
		}
	}
}

// THE GUARD REFUSES A RUN WHERE THE HOME DEFINES ITS AGENT, and adds no
// checkout that does: in the home's agents directory or a root's, in every
// spelling agy reads, by the file's name or its frontmatter's, naming the
// file; a definition of another name passes, and a run with no agent name is
// refused.
//
// Mutations, each red: skip the checkouts' roots; drop a spelling; match the
// file's name alone; refuse the run for a checkout's definition.
func TestTheAntigravityGuardRefusesADefinitionOfTheRunsAgent(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "grep", "the case runs the guard", "install grep")
	const agent = "crewlet-ef56ab"
	type plant struct{ file, body string }
	type guardCase struct {
		plant        plant
		names        string
		refuse, repo bool
	}
	named := func(name string) string { return "---\nname: " + name + "\ntools: []\n---\nbody\n" }
	cases := map[string]guardCase{
		"home config":     {plant: plant{".gemini/config/agents/" + agent + ".md", named(agent)}, refuse: true},
		"another name":    {plant: plant{"repo/.agents/agents/crewlet-000000.md", named("crewlet-000000")}},
		"by its own name": {plant: plant{"repo/.agent/agents/mine.md", named(agent)}, repo: true},
		"quoted name":     {plant: plant{"_agent/agents/mine.md", named(`"` + agent + `"`)}, refuse: true},
		"a longer name":   {plant: plant{"repo/.agents/agents/mine.md", named(agent + "0")}},
		"no agent name":   {names: "server crewlet_ab12\n", refuse: true},
	}
	for _, dir := range []string{".agents/agents", ".agent/agents", "_agents/agents", "_agent/agents"} {
		cases[dir+" by file name"] = guardCase{plant: plant{dir + "/" + agent + ".md", "no frontmatter\n"},
			refuse: true}
		cases["repo/"+dir+" by file name"] = guardCase{plant: plant{"repo/" + dir + "/" + agent + ".md",
			"no frontmatter\n"}, repo: true}
	}
	for name, tc := range cases {
		files := map[string]string{}
		if tc.plant.file != "" {
			files[tc.plant.file] = tc.plant.body
		}
		paths := agyGuardHome(t, tc.names, files)
		stopped, out, listed := runAgyGuard(t, paths, `printf '%s' "$an"`)
		switch {
		case stopped != tc.refuse:
			t.Errorf("%s: refused %v, want %v (%s)", name, stopped, tc.refuse, out)
		case tc.refuse && tc.plant.file != "" && !strings.Contains(out, filepath.Join(paths.Home, tc.plant.file)):
			t.Errorf("%s: the refusal does not name the file: %s", name, out)
		case tc.repo != strings.HasPrefix(listed, "repo\t"):
			t.Errorf("%s: the refused checkouts are %q, want repo listed %v", name, listed, tc.repo)
		case tc.repo && !strings.Contains(listed, strings.TrimPrefix(tc.plant.file, "repo/")):
			t.Errorf("%s: the refusal %q does not name the file", name, listed)
		case !tc.refuse && !strings.HasSuffix(out, agent):
			t.Errorf("%s: the guard set the agent %q, want %q", name, out, agent)
		}
	}
}

// EVERY START IS AN AGENT OF ITS OWN, a resumed one's included: each start's
// stage, and a continued run's fresh stage beside it, holds the agent the
// names file names, its file named for it, and two starts never share one.
//
// Mutation: draw the agent's name once for the process.
func TestEveryAntigravityStartIsAnAgentOfItsOwn(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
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
		var agent string
		for l := range strings.Lines(readBox(t, box, paths.AgyNames())) {
			if name, ok := strings.CutPrefix(strings.TrimSpace(l), "agent "); ok {
				agent = name
			}
		}
		if agent == "" || seen[agent] {
			t.Fatalf("start %d runs as the agent %q, after %v", i+1, agent, seen)
		}
		seen[agent] = true
		stages := []string{paths.AgyStage()}
		if start.session.Continues {
			stages = append(stages, paths.AgyStageFresh())
		}
		for _, stage := range stages {
			if def := readBox(t, box, stage+"/.agents/agents/"+agent+".md"); def != string(agyAgent(agent)) {
				t.Errorf("start %d's %s holds the agent:\n%s", i+1, stage, def)
			}
		}
	}
}

// THE RUN'S AGENT LISTS THE FIVE BUILTINS A RUN USES, and agy adds four to
// every agent (measured on 1.5.30), so its model is declared those nine: of
// the tools every run is refused, manage_task alone, which the hook refuses.
//
// Mutation: list send_message, or any refused tool, beside the five.
func TestTheAntigravityRunsAgentListsItsFiveTools(t *testing.T) {
	t.Parallel()
	var tools []string
	inTools := false
	for l := range strings.Lines(string(agyAgent("crewlet-ab12cd"))) {
		switch tool, item := strings.CutPrefix(strings.TrimRight(l, "\n"), "  - "); {
		case strings.TrimSpace(l) == "tools:":
			inTools = true
		case inTools && item:
			tools = append(tools, tool)
		default:
			inTools = false
		}
	}
	five := []string{"edit_file", "read_file", "run_command", "update_steps", "write_file"}
	if !slices.Equal(tools, five) {
		t.Errorf("the run's agent lists %q, want %q", tools, five)
	}
	adds := []string{"call_mcp_tool", "list_resources", "manage_task", "read_resource"}
	var declared []string
	for _, tool := range slices.Concat(tools, adds) {
		if slices.Contains(agyDenied, tool) {
			declared = append(declared, tool)
		}
	}
	if !slices.Equal(declared, []string{"manage_task"}) {
		t.Errorf("the run's model is declared the refused tools %q, want manage_task alone", declared)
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
	box := sandbox.NewFakeSandbox("b")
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
	box := sandbox.NewFakeSandbox("b")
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

// AGY'S GUARD RENDERS, FOR A HOME A SHELL MUST QUOTE, THE BYTES ITS FIXTURE
// HOLDS: each path quoted where it joins its glob, so a rename of a path, or
// the config paths named beside its root, moves no byte of what a box runs
// unless the fixture moves with it.
//
// Mutation, red: render the hooks file through AgyHooksConfig, quoted whole.
func TestAgysGuardScriptIsTheOneItsFixtureHolds(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("testdata/agy/guard.sh")
	if err != nil {
		t.Fatal(err)
	}
	if got := agyGuard(Paths{Home: "/home/crew let's"}); got != string(want) {
		t.Errorf("agyGuard renders\n%s\nwant, byte for byte\n%s", got, want)
	}
}
