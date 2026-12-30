package executor

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// claudeHeldRequest is a run that asks, and takes its turn's notes.
func claudeHeldRequest() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "Do it.", Hold: "https://engine.example.com/mcp/tok/hold",
		Steer:  sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: "https://engine.example.com/mcp/tok/steer"},
		Limits: sandbox.Limits{MaxTurns: 30},
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {URL: "https://engine.example.com/mcp/tok",
			Transport: "http"}}}
}

// A CLAUDE CODE RUN THAT ASKS IS GIVEN A STOP HOOK THAT OUTLASTS ITS HOLD, in a
// plugin of its own: the note helper, told the route by its file, the stream it
// reads, where to mark the engine's end and the run's cap. A run that asks
// nothing is given none.
//
// Mutations, each red: the hook at Claude Code's own limit; its end unmarked; the
// cap left out; the plugin written for a run with no route.
func TestAClaudeRunThatAsksIsGivenAStopHookThatOutlastsItsHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	file := p.ClaudeHoldPlugin() + "/hooks/hooks.json"
	if err := writeClaudeHold(ctx, box, sandbox.RunRequest{Brief: "x"}, Session{ID: "s"}, p); err != nil {
		t.Fatal(err)
	}
	if raw, _ := box.ReadFile(ctx, file); len(raw) > 0 {
		t.Errorf("a run that asks nothing was given %s", raw)
	}
	if err := writeClaudeHold(ctx, box, claudeHeldRequest(), Session{ID: "s"}, p); err != nil {
		t.Fatal(err)
	}
	raw, err := box.ReadFile(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	var plugin struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type, Command string
				Timeout       int
			}
		}
	}
	if err = json.Unmarshal(raw, &plugin); err != nil {
		t.Fatal(err)
	}
	stop := plugin.Hooks["Stop"]
	if len(plugin.Hooks) != 1 || len(stop) != 1 || len(stop[0].Hooks) != 1 {
		t.Fatalf("the plugin's hooks are %s, want one Stop hook", raw)
	}
	hook := stop[0].Hooks[0]
	if hook.Type != "command" || hook.Timeout != hookHoldSeconds {
		t.Errorf("the hook is a %s under %d s, want a command under %d s", hook.Type, hook.Timeout, hookHoldSeconds)
	}
	words := strings.ReplaceAll(hook.Command, "'", "")
	for _, part := range []string{p.ClaudeNoteHelper() + " -adapter claude-hook", "-config " + p.ClaudeTakeConfig(),
		"-stream " + p.Stream(), "-report " + p.Stream(), "-out " + p.ClaudeSaid(), "-hold-file " + p.HoldURL(),
		"-ended " + p.HoldEnded(), "-asking " + p.HoldAsking(), "-limit 30"} {
		if !strings.Contains(words, part) {
			t.Errorf("the hook %q lacks %q", hook.Command, part)
		}
	}
	if strings.Contains(hook.Command, "engine.example.com") {
		t.Errorf("the hook's command %q names the route, which every account of its box's host may read", hook.Command)
	}
}

// A CAPPED RUN'S NOTE AT ITS FINISH IS LEFT TO THE HOOK THAT COUNTS: every settings
// file hands the bridge's own hook the finish of a run with no cap alone, since Claude
// Code ends a run that is handed anything at its --max-turns with its answer lost. A
// step's notes are the bridge's hook's in both.
//
// Mutations, each red: the finish hooked whatever the cap; hooked for neither; a step's
// notes left out with it.
func TestACappedClaudeRunsLastNoteIsLeftToTheHookThatCounts(t *testing.T) {
	t.Parallel()
	for _, turns := range []int{0, 30} {
		box := sandbox.NewFakeSandbox("b")
		p := PathsFor(box)
		req := claudeHeldRequest()
		req.Limits.MaxTurns, req.AutoMode = turns, &sandbox.AutoMode{}
		req.MCPServers["crewlet"] = sandbox.MCPServer{URL: "https://engine.example.com/mcp/tok", Transport: "http", AlwaysLoaded: true}
		if _, err := (ClaudeCode{}).WriteConfig(t.Context(), box, req, Session{ID: "s"}, p); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{p.ClaudeNotesSettings(), p.ClaudeNotesSettingsPinned(), p.ClaudeNotesSettingsGuarded(),
			p.ClaudeAutoSettings()} {
			raw, err := box.ReadFile(t.Context(), file)
			if err != nil {
				t.Fatal(err)
			}
			var settings struct {
				Hooks map[string]json.RawMessage `json:"hooks"`
			}
			if err = json.Unmarshal(raw, &settings); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			for event, want := range map[string]bool{claudeEventToolBatch: true, claudeEventFinish: turns == 0} {
				if got := strings.Contains(string(settings.Hooks[event]), `"steer_take"`); got != want {
					t.Errorf("a cap of %d: %s has the bridge take notes at %s: %v, want %v", turns, file, event, got, want)
				}
			}
		}
	}
}

// claudeGate is what the gate made of a box running release, its environment env
// set first: the arguments it added, the two variables, and what it said.
func claudeGate(t *testing.T, p Paths, release, env string) (args, shell, blocks, said string) {
	t.Helper()
	parts := strings.SplitN(release+"...", ".", 4)
	out := string(runSh(t, "unset BASH_MAX_TIMEOUT_MS CLAUDE_CODE_STOP_HOOK_BLOCK_CAP\n"+env+
		fmt.Sprintf("\nn=%s a=%s b=%s c=%s\n", release, parts[0], parts[1], parts[2])+
		`at() { [ "$a" -gt "$1" ] || { [ "$a" -eq "$1" ] && { [ "$b" -gt "$2" ] || { [ "$b" -eq "$2" ] && [ "$c" -ge "$3" ]; }; }; }; }`+
		"\nset --\n{ "+claudeHoldGate(claudeHeldRequest(), p)+
		`printf '%s|%s|%s|' "$*" "${BASH_MAX_TIMEOUT_MS-}" "${CLAUDE_CODE_STOP_HOOK_BLOCK_CAP-}"; } 2>&1`))
	// What it said comes first, on a line of its own.
	if i := strings.LastIndexByte(out, '\n'); i >= 0 {
		said, out = out[:i], out[i+1:]
	}
	got := strings.Split(out, "|")
	return got[0], got[1], got[2], said
}

// A BOX WHOSE HOOK CANNOT ASK STILL STARTS ITS RUN, saying why it asks nothing: an
// older release, no helper, settings that run no plugin's hook. Where it can, the
// plugin starts with its hooks' answers on the stream and room for the hold's
// notes; the shells' bound is raised in both, and a value the box sets stands.
//
// Mutations, each red: a floor nothing is under; the settings unread; a refusal in
// place of the line; the cap over a larger one of the box's, or over one past the
// shell's integers; the shells' bound over the box's own, or only with the plugin.
func TestABoxWhoseHookCannotAskStillStartsItsClaudeRun(t *testing.T) {
	t.Parallel()
	day := strconv.FormatInt(claudeShellMost.Milliseconds(), 10)
	for name, tc := range map[string]struct {
		release, env, off string
		noHelper          bool
		asks              bool
		shell, blocks     string
		said              string
	}{
		"it can ask":                    {release: claudeHoldFloor, asks: true, shell: day, blocks: "1000"},
		"an older release":              {release: "2.1.309", shell: day, said: "older than " + claudeHoldFloor},
		"no helper":                     {release: "2.1.358", noHelper: true, shell: day, said: "no build of the program"},
		"its settings run no hook":      {release: "2.1.358", off: "disableAllHooks in /etc/x", shell: day, said: "disableAllHooks in /etc/x"},
		"the box's own shell bound":     {release: "2.1.358", env: "export BASH_MAX_TIMEOUT_MS=60000", asks: true, shell: "60000", blocks: "1000"},
		"the box's own larger cap":      {release: "2.1.358", env: "export CLAUDE_CODE_STOP_HOOK_BLOCK_CAP=5000", asks: true, shell: day, blocks: "5000"},
		"the box's own cap of any size": {release: "2.1.358", env: "export CLAUDE_CODE_STOP_HOOK_BLOCK_CAP=100000000000000000000", asks: true, shell: day, blocks: "100000000000000000000"},
		"the box's own smaller cap":     {release: "2.1.358", env: "export CLAUDE_CODE_STOP_HOOK_BLOCK_CAP=3", asks: true, shell: day, blocks: "1000"},
		"a cap of the box's, no number": {release: "2.1.358", env: "export CLAUDE_CODE_STOP_HOOK_BLOCK_CAP=x", asks: true, shell: day, blocks: "1000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			if !tc.noHelper {
				if err := os.MkdirAll(filepath.Dir(p.ClaudeNoteHelper()), 0o700); err != nil {
					t.Fatal(err)
				}
				writeHostProgram(t, p.ClaudeNoteHelper(), []byte("#!/bin/sh\n"), 0o700)
			}
			if tc.off != "" {
				if err := os.WriteFile(p.ClaudeHooksOffBy(), []byte(tc.off), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args, shell, blocks, said := claudeGate(t, p, tc.release, tc.env)
			want := ""
			if tc.asks {
				want = "--plugin-dir " + p.ClaudeHoldPlugin() + " --include-hook-events"
			}
			if args != want || shell != tc.shell || blocks != tc.blocks {
				t.Errorf("the run starts with %q, shells up to %q and %q blocks; want %q, %q, %q", args, shell, blocks,
					want, tc.shell, tc.blocks)
			}
			if (said == "") != tc.asks || !strings.Contains(said, tc.said) {
				t.Errorf("the run's log says %q, want %q", said, tc.said)
			}
		})
	}
	if gate := claudeHoldGate(sandbox.RunRequest{Brief: "x"}, PathsFor(sandbox.NewFakeSandbox("b"))); gate != "" {
		t.Errorf("a run that asks nothing gates %q", gate)
	}
}

// Lines of a Claude Code stream: a request of the main agent's, its result, and a
// list of background work.
const (
	claudeAsked  = `{"type":"user","message":{"role":"user","content":"go on"}}`
	claudeDone   = `{"type":"result","subtype":"success","is_error":false,"result":"MAIN-DONE","terminal_reason":"completed"}`
	claudeShells = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b1","task_type":"local_bash"}]}`
	claudeAgents = `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"a1","task_type":"local_agent"}]}`
)

// claudeEndsAs runs harness as a run that asks does, its stream lines and marks
// those named, and answers its status and what the end made of it.
func claudeEndsAs(t *testing.T, harness string, lines []string, marks func(Paths) map[string]string) string {
	t.Helper()
	p := museScriptHome(t, nil)
	if err := os.WriteFile(p.Stream(), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for file, text := range marks(p) {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	watch, after := claudeEnds(p, true)
	return strings.TrimSpace(string(runSh(t, endPrologue(p, sandbox.JobStopGrace)+endHarness("")+"k=no\n"+
		launchWatched("sh -c "+shellword.Quote(harness), watch, p)+after+`echo "code $code over ${over:-no}"`)))
}

// A RUN THE ENGINE ENDED WITH A SUB-AGENT AT WORK ENDED WELL ONLY BY ITS OWN MARK
// AND WITH ITS RESULT: its harness is told with SIGTERM and leaves with 143, which
// is 0 for that run alone. The same status with no mark is somebody else's signal,
// and with no result after its last request the run has no answer.
//
// Mutations, each red: 143 taken without the mark; or without the result; the
// marked run interrupted rather than told to end.
func TestAClaudeRunEndedWithASubAgentAtWorkEndedWellOnlyByItsMark(t *testing.T) {
	t.Parallel()
	const told = `trap 'exit 143' TERM; trap 'exit 7' INT; i=0; while [ $i -lt 200 ]; do sleep 0.1; i=$((i + 1)); done`
	marked := func(p Paths) map[string]string { return map[string]string{p.HoldEnded(): "1 0a\n"} }
	none := func(Paths) map[string]string { return nil }
	for name, tc := range map[string]struct {
		harness string
		lines   []string
		marks   func(Paths) map[string]string
		want    string
	}{
		"marked, with its result":        {told, []string{claudeAsked, claudeAgents, claudeDone}, marked, "code 0 over 1"},
		"marked, no result":              {told, []string{claudeAsked, claudeAgents}, marked, "code 143 over no"},
		"marked, a request since":        {told, []string{claudeDone, claudeAsked, claudeAgents}, marked, "code 143 over no"},
		"somebody else's signal":         {"exit 143", []string{claudeAsked, claudeAgents, claudeDone}, none, "code 143 over no"},
		"its shells alone, nobody asked": {`trap 'exit 0' INT; ` + told[strings.Index(told, "i=0"):], []string{claudeAsked, claudeShells, claudeDone}, none, "code 0 over 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := claudeEndsAs(t, tc.harness, tc.lines, tc.marks); got != tc.want {
				t.Errorf("the run ended %q, want %q", got, tc.want)
			}
		})
	}
}

// A RUN ONLY ITS SHELLS HOLD IS LEFT TO THE HOOK THAT ASKS AND TO ITS AGENT'S TURN,
// for as long as either's mark can be a live one's: a mark that stands past that
// beside a finished turn is a dead hook's, and holds the run no longer.
//
// Mutations, each red: a watch blind to the ask, or to the beat; a mark that holds
// the run for good; the count kept from an earlier turn's looks.
func TestAClaudeRunItsShellsHoldIsLeftToTheHookThatAsks(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]func(Paths) string{"asking": Paths.HoldAsking, "at work": Paths.HoldBeat} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			stream := func(lines ...string) string {
				return "printf '%s\\n' " + shellword.Quote(strings.Join(lines, "\n")) + " > " + shellword.Quote(p.Stream()) + "\n"
			}
			watch, _ := claudeEnds(p, true)
			defs, loop, ok := strings.Cut(watch, "\n( oc=")
			if !ok {
				t.Fatalf("the watch is %q, want its function before its loop", watch)
			}
			_, cond, _ := strings.Cut(loop, `wait "$oc"`+"\n")
			cond, _, _ = strings.Cut(cond, " || { os=; continue; }")
			looks := func(n int) string {
				return fmt.Sprintf("i=0; while [ $i -lt %d ]; do i=$((i + 1)); if %s; then echo over $i; fi; done\n", n, cond)
			}
			got := string(runSh(t, defs+"\n"+stream(claudeAsked, claudeShells, claudeDone)+
				"echo 1 > "+shellword.Quote(mark(p))+"\n"+looks(claudeHeldLooks-1)+
				// The agent has a turn, and its result: counted afresh.
				stream(claudeAsked, claudeShells, claudeDone, claudeAsked)+looks(1)+
				stream(claudeAsked, claudeShells, claudeDone, claudeAsked, claudeDone)+looks(claudeHeldLooks)+
				"echo then\n"+looks(1)+": > "+shellword.Quote(mark(p))+"\nheldlooks=0\necho unmarked\n"+looks(1)))
			if want := "then\nover 1\nunmarked\nover 1\n"; got != want {
				t.Errorf("the run is over as\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// THE HOLD'S NAMES ARE ITS OWN: its parts run in the shell of the rest of the
// script, so a name one of them sets that the rest sets or reads too is changed
// under the other. The home's hold keeps the machine's name in `hn`, and a count
// of looks named so read it for a number.
//
// Mutation: name the count of looks `hn`.
func TestTheHoldsNamesAreNoneOfTheRestOfTheScripts(t *testing.T) {
	t.Parallel()
	p := museScriptHome(t, nil)
	req, h := claudeHeldRequest(), ClaudeCode{}
	const id, fresh = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	continued := Session{ID: id, Continues: true, Fresh: fresh, Replaces: true}
	set := regexp.MustCompile(`(?:^|[\s;&|({!])([A-Za-z_][A-Za-z0-9_]*)(?:=|\(\) \{)|\bfor ([A-Za-z_][A-Za-z0-9_]*) in `)
	names := func(parts ...string) map[string]bool {
		found := map[string]bool{}
		for _, m := range set.FindAllStringSubmatch(strings.Join(parts, "\n"), -1) {
			found[m[1]+m[2]] = true
		}
		return found
	}
	watch, after := claudeEnds(p, true)
	own := names(claudeHoldGate(req, p), claudeHoldRoute(req, continued, p), holdStops(p), watch, after)
	// The watch and its stop take the place of those of a run that asks nothing.
	for name := range names(claudeEnds(p, false)) {
		delete(own, name)
	}
	for _, name := range []string{"claudeheld", "heldwhy", "holdstop", "hkp"} {
		if !own[name] {
			t.Fatalf("the hold's names are read as %v, without %s", slices.Sorted(maps.Keys(own)), name)
		}
	}
	req.Hold = ""
	rest := h.Script(req, h.Session(req), p, "/box/mcp.json")
	req.Resume = id
	rest += "\n" + h.Script(req, continued, p, "/box/mcp.json")
	if !regexp.MustCompile(`\bhn\b`).MatchString(rest) {
		t.Fatal("the rest of the script no longer names the machine `hn`: this case compares too little of it")
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		if regexp.MustCompile(`\b` + name + `\b`).MatchString(rest) {
			t.Errorf("the hold sets %s, which the rest of the script names too", name)
		}
	}
}

// A TURN A HOOK ENDED FOR GOOD KEEPS ITS LAST WORDS: Claude Code reports it a
// success with no text, so the script's last line carries what the hook kept of
// them, and the run is reported by it. Any other result stands as it is, whatever
// an earlier turn's hook kept.
//
// Mutations, each red: the words left out of the line; or read for no such result;
// the reason read as a failure.
func TestAClaudeTurnAHookEndedForGoodKeepsItsLastWords(t *testing.T) {
	t.Parallel()
	prevented := `{"type":"result","subtype":"success","is_error":false,"result":"","terminal_reason":"` + claudePreventedReason +
		`","usage":{"input_tokens":5,"output_tokens":2}}`
	for name, tc := range map[string]struct{ result, said, line, text string }{
		"ended for good":         {prevented, `"It's \"done\"\nall of it"`, "crewlet.over", "It's \"done\"\nall of it"},
		"ended for good, unsaid": {prevented, "", "", ""},
		"an ordinary result":     {claudeDone, `"an earlier turn's"`, "", "MAIN-DONE"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, map[string]string{})
			if err := os.WriteFile(p.Stream(), []byte(claudeAsked+"\n"+tc.result+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.ClaudeSaid(), []byte(tc.said), 0o600); err != nil {
				t.Fatal(err)
			}
			line := strings.TrimSpace(string(runSh(t, "over=\n"+claudeOverLine(p))))
			if (line != "") != (tc.line != "") || !strings.Contains(line, tc.line) || strings.Contains(line, "\n") {
				t.Fatalf("the script ends the stream with %q, want one line holding %q", line, tc.line)
			}
			if line == "" {
				line = tc.result
			}
			res := ClaudeCode{}.Parse([]byte(line))
			if res.Text != tc.text || (tc.said != "" && !res.Success) {
				t.Errorf("the run reads as text %q, success %v (%s); want %q and a success", res.Text, res.Success, res.Error, tc.text)
			}
		})
	}
}

// A TURN THAT ASKED ITS MODEL NOTHING TAKES NO ANSWER WITH IT: Claude Code goes on to one
// on the end of a sub-agent whose report it has handed over already, a success of no words,
// or on a background command's end that a UserPromptSubmit hook refuses, a success of the
// hook's (both recorded on 2.1.358), and the run's result is the one before it: on the line
// the script ends the stream with, whatever awk its box runs, and where the stream stands
// in for a result file nobody wrote. A turn that failed or that asked is how the run ended,
// and so is the run's only one, such as a refused brief's, which failed for what it says.
//
// Mutations, each red: the stream's last result taken by either; a turn passed over that
// failed or asked, or that is the run's only one; the words a hook kept left out for one;
// one with words of Claude Code's own taken; the script's own line not taken past one.
func TestAClaudeTurnThatAskedNothingTakesNoAnswerWithIt(t *testing.T) {
	t.Parallel()
	told := subagentLines(t, ClaudeCode{}, "2.1.358", "handback")
	begun, idle := told[len(told)-2], told[len(told)-1]
	but := func(old, now string) []string {
		if !strings.Contains(idle, old) {
			t.Fatalf("the recorded turn holds no %s", old)
		}
		return append(slices.Clone(told[:len(told)-1]), strings.Replace(idle, old, now, 1))
	}
	recorded := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "claude", "2.1.358", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	// A turn a hook refused, on a background command's end, after the run's own.
	then := func(name string) []string { return append(slices.Clone(told[:len(told)-1]), recorded(name)) }
	prevented := `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"","terminal_reason":"` +
		claudePreventedReason + `"}`
	const unasked = "without asking its model anything"
	for name, tc := range map[string]struct {
		lines          []string
		said           string
		text, standsIn string
		fails          string // what its failure says; "" for a run that succeeded
	}{
		"on a report handed over":        {told, "", "check-answer-woken", "check-answer-woken", ""},
		"on two":                         {append(slices.Clone(told), begun, idle), "", "check-answer-woken", "check-answer-woken", ""},
		"past one a hook ended for good": {[]string{claudeAsked, prevented, begun, idle}, `"kept"`, "kept", "", ""},
		"the run's only one":             {[]string{begun, idle}, "", "", "", unasked},
		"a refused brief":                {[]string{recorded("result-prompt-refused.json")}, "", "", "", "operation blocked by hook"},
		"one that failed":                {but(`"is_error":false`, `"is_error":true`), "", "", "", "it reported an error"},
		"one that asked":                 {but(`"num_turns":0`, `"num_turns":10`), "", "", "", ""},
		"one with words of its own":      {but(`"result":""`, `"result":"Unknown command"`), "", "check-answer-woken", "check-answer-woken", ""},
		"one a hook refused":             {then("result-turn-refused.json"), "", "check-answer-woken", "check-answer-woken", ""},
		"one a hook stopped":             {then("result-turn-stopped.json"), "", "check-answer-woken", "check-answer-woken", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream := strings.Join(tc.lines, "\n") + "\n"
			ends := func(t *testing.T, how, line, want string) {
				t.Helper()
				if res := (ClaudeCode{}).Parse([]byte(line)); res.Text != want || res.Success != (tc.fails == "") ||
					!strings.Contains(res.Error, tc.fails) {
					t.Errorf("%s, the run reads as text %q, success %v (%s); want %q, failing by %q", how, res.Text, res.Success,
						res.Error, want, tc.fails)
				}
			}
			reading := (&Runner{harness: ClaudeCode{}, lineBound: maxLineBytes}).newEventReading(true)
			if err := reading.feed(bufio.NewReader(strings.NewReader(stream)), true); err != nil {
				t.Fatal(err)
			}
			ends(t, "the stream standing in", stream[reading.last.off:reading.last.off+reading.last.n], tc.standsIn)
			forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
				p := museScriptHome(t, nil)
				for file, text := range map[string]string{p.Stream(): stream, p.ClaudeSaid(): tc.said} {
					if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				// The run's wrapper copies the stream's last line into the result file.
				lines := strings.Split(strings.TrimSpace(stream+string(runSh(t, awk.with("over=\n"+claudeOverLine(p))))), "\n")
				ends(t, "under "+awk.name, lines[len(lines)-1], tc.text)
			})
		})
	}
}
