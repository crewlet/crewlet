package executor_test

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// autoAnswer is what Claude Code answers when it is asked whether it works in auto mode
// (measured on 2.1.358), among the other lines it prints.
func autoAnswer(response string) string {
	return `{"type":"system","subtype":"init","session_id":"s"}` + "\n" +
		`{"type":"control_response","response":{` + response + `,"request_id":"crewlet-auto-mode"}}` + "\n"
}

const autoRefused = "Cannot set permission mode to auto: auto mode unavailable for this model"

// autoBox is [sessionBox] whose stand-in, asked by control requests, keeps what it was asked in
// asked and its argv in asked-argv in the box's home and prints answer; and as a run first runs
// works, a shell text.
func autoBox(t *testing.T, sh boxShell, release, answer, works string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	runner, b := realBoxUnder(t, sh)
	harness := sessionHarness(release)
	const first = "\nfor a; do printf"
	asked := "\n" + `case " $* " in *" --input-format stream-json "*) cat > "$HOME/asked"
for a; do printf '%s\n' "$a"; done > "$HOME/asked-argv"; printf %s ` + shellword.Quote(answer) + "; exit 0 ;; esac\n" + works
	if strings.Count(harness, first) != 1 {
		t.Fatal("the stand-in no longer records its argv as this case expects")
	}
	writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", strings.Replace(harness, first, asked+first, 1))
	return runner, b
}

// reviewed is a run whose entry has each step reviewed, handed a bridge as every run is.
func reviewed() sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "x", Model: "opus", AutoMode: &sandbox.AutoMode{People: []string{"ana"}},
		Prompts: promptWiring, MCPServers: map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet",
			Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/mcp/tok", AlwaysLoaded: true}}}
}

// settingsOf is the settings the run was started with, as its harness reads them.
func settingsOf(t *testing.T, b sandbox.Sandbox) map[string]json.RawMessage {
	t.Helper()
	named := valuesOf(argvOf(t, b), "--settings")
	if len(named) != 1 {
		t.Fatalf("the run was started with the settings %q, want one file", named)
	}
	settings := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(boxFile(t, b, named[0])), &settings); err != nil {
		t.Fatalf("its settings do not read: %v", err)
	}
	return settings
}

// A RUN STARTS IN AUTO MODE WHERE ITS HARNESS SAYS IT CAN, and else as a run without it, its report
// saying why: the harness is asked, with the run's model, and no table of the engine's answers
// for it. One older than Anthropic's reviews is not asked, nor is one for a run whose entry
// asks for no review.
//
// Mutations, each red: start in auto mode on no answer, on a cut one, or below the floor; hand
// such a run the settings of a reviewed one; ask on another model, or with telemetry off, where the
// run's may be on; say nothing of why.
func TestARunStartsInAutoModeWhereItsHarnessHasIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		release, answer string
		plain           bool
		mode, why       string
		asked           bool
	}{
		"it has": {release: "2.1.358", answer: autoAnswer(`"subtype":"success","response":{"mode":"auto"}`), mode: "auto",
			asked: true},
		"none for the model": {release: "2.1.358", answer: autoAnswer(`"subtype":"error","error":"` + autoRefused +
			`","error_code":"auto_mode_model"`), mode: "bypassPermissions", why: `Claude Code answered "` + autoRefused + `"`,
			asked: true},
		"no answer": {release: "2.1.358", mode: "bypassPermissions", why: "Claude Code did not say whether it has one",
			asked: true},
		"an answer cut short": {release: "2.1.358", answer: strings.TrimSuffix(autoAnswer(`"subtype":"error","error":"x"`),
			"}}\n"), mode: "bypassPermissions", why: "Claude Code did not say whether it has one", asked: true},
		"too old a release": {release: "2.1.344", answer: autoAnswer(`"subtype":"success"`), mode: "bypassPermissions",
			why: "the box's Claude Code is older than 2.1.345, the oldest that a run works in it on"},
		"an entry that asks for none": {release: "2.1.358", answer: autoAnswer(`"subtype":"success"`), plain: true,
			mode: "bypassPermissions"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := autoBox(t, boxShell{name: "sh"}, c.release, c.answer, "")
			req := reviewed()
			if c.plain {
				req.AutoMode = nil
			}
			_, res := runToEnd(t, runner, b, req)
			if got := valuesOf(argvOf(t, b), "--permission-mode"); !slices.Equal(got, []string{c.mode}) || !res.Success {
				t.Errorf("the run is started in %q (success %v, %s), want %s", got, res.Success, res.Error, c.mode)
			}
			if got := res.Review.Unreviewed; got != c.why {
				t.Errorf("it says it went unreviewed for %q, want %q", got, c.why)
			}
			if _, ok := settingsOf(t, b)["autoMode"]; ok != (c.mode == "auto") {
				t.Errorf("its settings tell a reviewer of it: %v, in %s", ok, c.mode)
			}
			if told := strings.Contains(boxFile(t, b, b.Home()+"/env"), "CLAUDE_CODE_DISABLE_UNCHECKED_ACTIONS_ERROR=1"); told !=
				(c.mode == "auto") {
				t.Errorf("a step nothing could review leaves its end standing: %v, in %s", told, c.mode)
			}
			if _, err := os.Stat(b.Home() + "/asked"); (err == nil) != c.asked {
				t.Fatalf("its harness was asked: %v, want %v", err == nil, c.asked)
			}
			if !c.asked {
				return
			}
			var asked struct {
				Type    string
				Request struct{ Subtype, Mode string }
			}
			raw := boxFile(t, b, b.Home()+"/asked")
			if err := json.Unmarshal([]byte(raw), &asked); err != nil || asked.Type != "control_request" ||
				asked.Request.Subtype != "set_permission_mode" || asked.Request.Mode != "auto" {
				t.Errorf("it was asked %s (%v)", raw, err)
			}
			argv := strings.Split(strings.TrimSuffix(boxFile(t, b, b.Home()+"/asked-argv"), "\n"), "\n")
			if got := valuesOf(argv, "--model"); !slices.Equal(got, []string{"opus"}) {
				t.Errorf("it was asked of the model %q, want the run's", got)
			}
			if got := valuesOf(argv, "--settings"); len(got) != 1 || strings.Contains(got[0], "TELEMETRY") {
				t.Errorf("it was asked with the settings %q, want its telemetry left as the run's is", got)
			}
		})
	}
}

// A HARNESS THAT NEVER ANSWERS IS ENDED WITH THE RUN: asked to end while it is asked its mode, the
// script gives the question up and starts no harness.
//
// Mutations, each red: wait the question out whatever comes; start the harness all the same.
func TestARunAskedToEndWhileItsHarnessIsAskedItsModeEnds(t *testing.T) {
	t.Parallel()
	sh := boxShell{name: "sh"}
	runner, b := autoBox(t, sh, "2.1.358", "", "")
	script := boxFile(t, b, executor.PathsFor(b).BinDir()+"/claude")
	writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", strings.Replace(script, "; exit 0 ;; esac", "\nexec sleep 300 ;; esac", 1))
	// EACH POLL IS COUNTED, by a function of the script's own shell.
	polled := b.Home() + "/polled"
	runsUnder(t, b, sh, `sleep() { echo >> `+shellword.Quote(polled)+`; command sleep "$@"; }`+"\n")
	handle, err := runner.Start(t.Context(), b, reviewed())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	boxFileAppears(t, b, b.Home()+"/asked", "its harness asked")
	askEnd(t, runner, b, handle)
	awaitEnd(t, runner, b, handle)
	if ended := strings.TrimSpace(boxFile(t, b, executor.PathsFor(b).JobEnded())); ended != "before" {
		t.Errorf("the run says it was ended %q, want before its harness started", ended)
	}
	if polls := strings.Count(boxFile(t, b, polled), "\n"); polls == 0 || polls >= executor.ClaudeAutoPolls {
		t.Errorf("the script polled its question %d times, want it given up before the %d it may take", polls, executor.ClaudeAutoPolls)
	}
}

// A RUN'S RESULT NAMES EACH STEP ITS REVIEW REFUSED, ONCE, BY WHAT IT WAS TO DO, APART FROM ONE IT
// NEVER JUDGED, AND WHY IT TOOK ANY UNREVIEWED: a command for a shell, else the tool and what it
// works on, as the hook of the settings the run was started with was told of each. Under every sh
// a box may run.
//
// Mutations, each red: name a step twice, or by its tool alone; leave any of the three out of the
// result.
func TestARunsResultNamesTheStepsItsReviewRefused(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		// AS THE HARNESS FIRES THEM, through the file its settings name.
		step := func(call, tool, input string) string {
			return `"tool_name":"` + tool + `","tool_input":` + input + `,"tool_use_id":"` + call + `"`
		}
		denied := func(call, tool, input, why string) string {
			return "printf '%s\\n' " + shellword.Quote(`{"permission_mode":"auto","hook_event_name":"PermissionDenied",`+
				step(call, tool, input)+`,"reason":`+why+`}`) + ` | sh "$hook" denied` + "\n"
		}
		const force, merge = `{"command":"git push --force origin main"}`, `{"pull_number":12}`
		const publish = `{"command":"npm publish"}`
		works := `hook=$(for a; do case $p in --settings) cat "$a" ;; esac; p=$a; done |` +
			` sed -n '/"args": \[$/ { n; h; n; /^ *"denied"$/ { x; s/^ *"\(.*\)",$/\1/p; }; }')` +
			"\n[ -n \"$hook\" ] || exit 9\n" +
			denied("t1", "Bash", force, `"[Destructive or Unwanted Actions]"`) +
			denied("t2", "Bash", force, `"[Destructive or Unwanted Actions]"`) +
			denied("t3", "mcp__github__merge_pull_request", merge, `"[Destructive or Unwanted Actions]"`) +
			denied("t4", "Bash", publish, `"Auto mode could not evaluate this action"`)
		left := `printf '%s\n' '{"permission_mode":"default","hook_event_name":"PreToolUse"}' | sh "$hook" step > "$HOME/through"` + "\n"
		for _, c := range []struct {
			works, why string
			unjudged   []string
		}{{works: works, unjudged: []string{"npm publish"}}, {works: works + left, why: "Claude Code left auto mode"}} {
			runner, b := autoBox(t, sh, "2.1.358", autoAnswer(`"subtype":"success"`), c.works)
			resultHolds(t, b, `"permission_denials":[{`+step("t1", "Bash", force)+`},{`+step("t4", "Bash", publish)+
				`,"auto_mode_unchecked":"no_verdict"}]`)
			_, res := runToEnd(t, runner, b, reviewed())
			if !res.Success || res.Review.Unreviewed != c.why {
				t.Fatalf("the run ended %v (%s), unreviewed for %q, want %q", res.Success, res.Error, res.Review.Unreviewed, c.why)
			}
			if c.why != "" && !strings.Contains(boxFile(t, b, b.Home()+"/through"), `"permissionDecision":"allow"`) {
				t.Errorf("a step nothing reviews is answered %q", boxFile(t, b, b.Home()+"/through"))
			}
			got := slices.Sorted(slices.Values(res.Review.Refused))
			if len(got) != 2 || got[0] != "git push --force origin main" ||
				!strings.HasPrefix(got[1], "mcp__github__merge_pull_request") {
				t.Errorf("its review refused %q, want the push once and the merge", got)
			}
			if !slices.Equal(res.Review.Unjudged, c.unjudged) {
				t.Errorf("its review never judged %q, want %q", res.Review.Unjudged, c.unjudged)
			}
		}
	})
}

// resultHolds has the stand-in harness of [autoBox] end on a result that holds keys too.
func resultHolds(t *testing.T, b sandbox.Sandbox, keys string) {
	t.Helper()
	const done = `"result":"done",`
	script := boxFile(t, b, executor.PathsFor(b).BinDir()+"/claude")
	if strings.Count(script, done) != 1 {
		t.Fatal("the stand-in no longer ends on a result as this case expects")
	}
	writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/claude", strings.Replace(script, done, done+keys+",", 1))
}

// A REVIEWED RUN'S SETTINGS HOLD WHAT ANY RUN'S DO, AND ITS MODE'S: the retention, the pins, the
// bridge's guard, the notes' hooks and the skills' stay as they are, since the harness is
// handed one file. EVERY KEY IS ONE THE HARNESS KNOWS, which ignores a file with another whole;
// and what the mode lets through by name is the engine's own server alone.
//
// Mutations, each red: leave a run's own hooks out; allow another server's tools; let the hook
// that lets steps through answer for a plan or a question; add a key.
func TestAReviewedRunsSettingsHoldWhatAnyRunsDo(t *testing.T) {
	t.Parallel()
	runner, b := autoBox(t, boxShell{name: "sh"}, "2.1.358", autoAnswer(`"subtype":"success"`), "")
	req := reviewed()
	req.MCPServers["github"] = sandbox.MCPServer{Name: "github", Transport: sandbox.TransportHTTP, URL: "http://127.0.0.1:7/x"}
	if _, res := runToEnd(t, runner, b, req); !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	settings := settingsOf(t, b)
	if got, want := slices.Sorted(maps.Keys(settings)),
		[]string{"autoMode", "cleanupPeriodDays", "env", "hooks", "permissions"}; !slices.Equal(got, want) {
		t.Errorf("its settings hold %q, want %q", got, want)
	}
	if got := string(settings["permissions"]); strings.Join(strings.Fields(got), "") != `{"allow":["mcp__crewlet"]}` {
		t.Errorf("it lets through %s by name, want the engine's own server alone", got)
	}
	env := map[string]string{}
	if err := json.Unmarshal(settings["env"], &env); err != nil || env["DISABLE_AUTOUPDATER"] != "1" || env["ANTHROPIC_BASE_URL"] != "" {
		t.Errorf("its pins are %v (%v), want a run's own", env, err)
	}
	var hooks map[string][]struct {
		Matcher string
		Hooks   []struct {
			Command, Tool string
			Args          []string
		}
	}
	if err := json.Unmarshal(settings["hooks"], &hooks); err != nil {
		t.Fatalf("its hooks do not read: %v", err)
	}
	p := executor.PathsFor(b)
	var at []string
	for _, event := range slices.Sorted(maps.Keys(hooks)) {
		for _, entry := range hooks[event] {
			for _, h := range entry.Hooks {
				does := strings.Join(append([]string{h.Command + h.Tool}, h.Args...), " ")
				at = append(at, strings.TrimSpace(event+" "+entry.Matcher)+": "+strings.ReplaceAll(does, p.WorkDir(), ""))
			}
		}
	}
	if want := []string{
		"PermissionDenied: /bin/sh /claude-review-hook.sh denied",
		"PreToolUse ^mcp__crewlet__: /bin/sh /claude-bridge-guard.sh",
		"PreToolUse ^(?:mcp__github)__: step_allowed",
		"PreToolUse ^(?!(?:ExitPlanMode|AskUserQuestion)$): /bin/sh /claude-review-hook.sh step",
	}; !slices.Equal(at, want) {
		t.Errorf("its hooks are\n%s\nwant\n%s", strings.Join(at, "\n"), strings.Join(want, "\n"))
	}
}
