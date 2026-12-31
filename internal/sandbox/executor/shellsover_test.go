package executor_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// shellRun runs script under sh, and answers what it printed.
func shellRun(t *testing.T, sh boxShell, script string) string {
	t.Helper()
	argv := sh.argv
	if len(argv) == 0 {
		argv = []string{"sh"}
	}
	cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], scriptFile(t, sh.prelude+script))...) //nolint:gosec // the script under test
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the script: %v\n%s", err, out)
	}
	return string(out)
}

// A RUN IS OVER ONLY ONCE ITS MAIN AGENT HAS ANSWERED ITS LAST SUB-AGENT AND
// ONLY SHELLS ARE LEFT, judged by the harness's stream as it grew, a line at a
// time: never while a sub-agent works, nor as one ended and the main agent is
// yet to be told, nor with the main agent at work. A failed turn is over too.
//
// Mutations, each red: judge Claude Code by its result, or by its task list,
// alone; judge Copilot idle whatever its sub-agents do, or take an end no turn
// has followed as heard, or wait for one whose prompt was refused, or miss that one
// given more work began again, or ended, or take a request of a main agent yet to be
// handed an answer for one with it.
func TestARunIsOverOnceOnlyShellsAreLeft(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		harness, stream string
		// over is every line at which the run is over.
		over string
	}{
		{executor.ClaudeCodeName, "claude-code-2.1.310/shell", "25 26 27 28 "},
		{"copilot", "copilot-1.0.129/shell", "56 57 58 59 "},
		{"copilot", "copilot-1.0.129/again", "87 88 89 90 "},
		{"copilot", "copilot-1.0.129/againcut", ""},
		{"copilot", "copilot-1.0.129/busy", "75 76 77 78 "},
		{"copilot", "copilot-1.0.129/mid", "39 "},
		{"copilot", "copilot-1.0.129/grand", "74 75 76 77 "},
		{"copilot", "copilot-1.0.129/failed", "44 45 46 47 "},
		{"copilot", "copilot-1.0.129/wf", "51 "},
		{"copilot", "copilot-1.0.129/foreground", "77 78 79 80 "},
		{"copilot", "copilot-1.0.129/noresult", "29 30 31 32 33 38 39 40 41 "},
		{"copilot", "copilot-1.0.129/unheardboth", "37 38 39 40 41 42 "},
		{executor.ClaudeCodeName, "claude-code-2.1.310/default", ""},
		{executor.ClaudeCodeName, "claude-code-2.1.310/ceiling", ""},
	} {
		t.Run(run.stream, func(t *testing.T) {
			t.Parallel()
			from, err := filepath.Abs(filepath.Join("testdata", "subagents", run.stream+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p := boxPaths(t)
				stream := p.Stream()
				if run.harness == "copilot" {
					stream = p.Result()
				}
				got := shellRun(t, sh, fmt.Sprintf("l=$(wc -l < %s); n=1; while [ $n -le $l ]; do head -n $n %[1]s > %s; "+
					"if %s; then printf '%%s ' $n; fi; n=$((n + 1)); done", from, stream, executor.OverConditions(p)[run.harness]))
				if got != run.over {
					t.Errorf("over at lines %q, want %q", got, run.over)
				}
			})
		})
	}
}

// A RESULT WITH A SUB-AGENT STILL AT WORK IS NO END OF A CLAUDE CODE RUN, whatever
// shell works beside it: the recorded run's result, put where its sub-agent and
// its shell both ran, does not end it, nor once the sub-agent has ended and the
// main agent is yet to be told.
//
// Mutations, each red: read a task list that names a sub-agent as naming shells
// alone; take a result of a request made before the sub-agent ended as its answer.
func TestARunIsNotOverWithASubAgentAtWork(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "claude-code-2.1.310", "shell.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	result := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"type":"result"`) })
	ended := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"subtype":"task_updated"`) })
	if result < 0 || ended < 0 || ended > result || !strings.Contains(strings.Join(lines[:ended], ""), `"task_type":"local_bash"`) {
		t.Fatalf("the record's sub-agent ends at line %d and its result is at %d, after a shell started", ended+1, result+1)
	}
	left := slices.IndexFunc(lines, func(l string) bool {
		return strings.Contains(l, `"subtype":"background_tasks_changed"`) && strings.Contains(l, `"task_type":"local_bash"`) &&
			!strings.Contains(l, `"task_type":"local_agent"`)
	})
	if left < ended {
		t.Fatalf("the record lists its shell alone at line %d, its sub-agent ended at %d", left+1, ended+1)
	}
	atWork := strings.Join(lines[:ended], "") + lines[result]
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, stream := range map[string]string{"at work": atWork, "ended, its main agent not told": atWork + lines[left]} {
			p := boxPaths(t)
			if err := os.WriteFile(p.Stream(), []byte(stream), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := shellRun(t, sh, "if "+executor.OverConditions(p)[executor.ClaudeCodeName]+"; then echo over; else echo on; fi"); got != "on\n" {
				t.Errorf("the run is %q with its sub-agent %s, want on", strings.TrimSpace(got), name)
			}
		}
	})
}

// A COPILOT RUN IS NOT OVER WITH WORK JUST GIVEN to a sub-agent that had ended,
// though it has yet to begin the turn it takes it up in: the recorded run, its
// main agent idle first.
//
// Mutation: take the sub-agent as at work from its own turn alone.
func TestACopilotRunIsNotOverWithWorkJustGiven(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "copilot-1.0.129", "again.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	given := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"content":"Message delivered to agent`) })
	idle := slices.IndexFunc(lines[max(given, 0):], func(l string) bool { return strings.Contains(l, `"type":"assistant.idle"`) })
	if given < 0 || idle < 0 {
		t.Fatalf("the record gives more work at line %d, and its main agent is idle %d lines later", given+1, idle)
	}
	main := slices.DeleteFunc(slices.Clone(lines[given:given+idle+1]), func(l string) bool { return strings.Contains(l, `"agentId"`) })
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := boxPaths(t)
		if err := os.WriteFile(p.Result(), []byte(strings.Join(lines[:given], "")+strings.Join(main, "")), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := shellRun(t, sh, "if "+executor.OverConditions(p)["copilot"]+"; then echo over; else echo on; fi"); got != "on\n" {
			t.Errorf("the run is %q with its sub-agent yet to take up its work, want on", strings.TrimSpace(got))
		}
	})
}

// A COPILOT RUN THE ENGINE ENDED IS OVER WHATEVER ITS STREAM SAYS IS OWED: Copilot may
// stay with nothing running, after a prompt a hook refused (measured on 1.0.129), so its
// extension marks the end. Never as its main agent works, nor by a mark still being
// written. Recorded: the engine's end with a sub-agent at work, whose answer nobody took.
//
// Mutations, each red: leave the mark out; take an empty one; take a marked run for over
// whatever its main agent does.
func TestACopilotRunTheEngineEndedIsOver(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "subagents", "copilot-1.0.129", "ended.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	asks := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, `{"type":"model.call_start"`) })
	cancelled := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `"cancelled":true`) })
	if asks < 0 || cancelled < asks || !strings.Contains(strings.Join(lines[asks:cancelled], ""), `{"type":"assistant.idle"`) {
		t.Fatalf("the record's main agent asks at line %d and rests before its sub-agent is cancelled at %d", asks+1, cancelled+1)
	}
	ended := strings.Join(lines[:cancelled+1], "")
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, c := range map[string]struct {
			stream string
			mark   []byte // nil for none
			want   string
		}{
			"no mark":                   {ended, nil, "on"},
			"a mark still empty":        {ended, []byte{}, "on"},
			"the engine's end":          {ended, []byte("ended\n"), "over"},
			"the agent asking after it": {ended + lines[asks], []byte("ended\n"), "on"},
		} {
			p := boxPaths(t)
			if err := os.WriteFile(p.Result(), []byte(c.stream), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.mark != nil {
				if err := os.WriteFile(p.HoldEnded(), c.mark, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := shellRun(t, sh, "if "+executor.OverConditions(p)["copilot"]+"; then echo over; else echo on; fi"); got != c.want+"\n" {
				t.Errorf("%s: the run is %q, want %s", name, strings.TrimSpace(got), c.want)
			}
		}
	})
}

// A GROK BUILD RUN IS OVER ONCE ONLY SHELLS ARE LEFT, by the stores two 2.0.15
// runs left and the lines of its stream, its sub-agent's transcript and its log:
// never with no shell, which Grok leaves on by itself, nor with a sub-agent at
// work, nor with one ended that the main agent is yet to answer; and once its
// latest turn failed or met the run's turn cap, as no answer is to come of it;
// never while a capture job is out (the interrupt would end it unsaved), unless
// for its whole bound since a look last found none or others (one whose store
// does not read changes nothing). Mutations, each red: judge by the transcripts
// or the store alone; take any failed turn for the latest; pass over a failed
// one, or one at its cap; end one no shell holds; end it over a capture still
// out; wait past the bound; keep an earlier capture's wait through a look
// finding none or another job; restart it on a store that does not read.
func TestAGrokRunIsOverOnceOnlyShellsAreLeft(t *testing.T) {
	t.Parallel()
	const (
		session = "df05e520-c1be-4296-bb6c-037ba416e5ed"
		agent   = "e704e23b-2164-475c-922f-5563ef674d5e"
		spawned = `{"type":"tool_call_update","toolCallId":"call_1","status":"completed","content":[{"type":"content","content":{"type":"text",` +
			`"text":"Subagent started in background.\nsubagent_id: ` + agent + `\ndescription: sub 1\n"}}],"locations":[]}` + "\n"
		shell = `{"type":"tool_call_update","toolCallId":"call_2","status":"completed","content":[],` +
			`"rawOutput":{"type":"BackgroundTaskStarted","task_id":"call_2","task_type":"bash"},"locations":[]}` + "\n"
		said  = `{"role":"assistant","message":{"content":[{"type":"text","text":"SUB-RESULT-1-OK"}]}}` + "\n"
		ended = said + `{"type":"turn_ended","status":"success"}` + "\n"
	)
	turn := func(session, what, outcome string) string {
		return `{"ts":"2026-12-17T09:31:16.252Z","lvl":"info","sid":"` + session + `","msg":"agent-host live turn ` + what +
			`","ctx":{"turn_id":"t"` + outcome + `}}` + "\n"
	}
	began, failed := turn(session, "started", ""), turn(session, "failed", `,"outcome":"Failed"`)
	capped := turn(session, "settled", `,"outcome":"MaxStepsReached"`)
	answered := turn(session, "settled", `,"outcome":"Completed"`)
	for name, tc := range map[string]struct {
		store, stream, transcript, log string
		over                           bool
		capture                        string
		// wait is a capture's wait before the look: none, past its bound for
		// this job (long) or for another (other), long and then cleared by a
		// look that found none (then), or long, a scope not reading (unread).
		wait string
	}{
		"a shell left":                 {"heard", spawned + shell, ended, began + answered, true, "", ""},
		"a capture to settle":          {"heard", spawned + shell, ended, began + answered, false, "pending", ""},
		"a capture running":            {"heard", spawned + shell, ended, began + answered, false, "running", ""},
		"a capture settled":            {"heard", spawned + shell, ended, began + answered, true, "completed", ""},
		"a capture failed for good":    {"heard", spawned + shell, ended, began + answered, true, "failed", ""},
		"a capture waited for long":    {"heard", spawned + shell, ended, began + answered, true, "pending", "long"},
		"a later capture":              {"heard", spawned + shell, ended, began + answered, false, "pending", "then"},
		"another capture":              {"heard", spawned + shell, ended, began + answered, false, "pending", "other"},
		"a capture, a store unread":    {"heard", spawned + shell, ended, began + answered, true, "pending", "unread"},
		"a failed turn, its capture":   {"owed", spawned + shell, ended, began + failed, false, "running", ""},
		"no shell":                     {"heard", spawned, ended, began + answered, false, "", ""},
		"a sub-agent at work":          {"heard", spawned + shell, said, began + answered, false, "", ""},
		"one with no transcript yet":   {"heard", spawned + shell, "", began + answered, false, "", ""},
		"an end yet to be answered":    {"owed", spawned + shell, ended, began + answered, false, "", ""},
		"a failed turn":                {"owed", spawned + shell, ended, began + failed, true, "", ""},
		"a turn at its cap":            {"owed", shell, "", began + capped, true, "", ""},
		"one at its cap, one at work":  {"owed", spawned + shell, said, began + capped, false, "", ""},
		"a failed one, then another":   {"owed", spawned + shell, ended, began + failed + began, false, "", ""},
		"a failed one, one at work":    {"owed", spawned + shell, said, began + failed, false, "", ""},
		"another session's failed one": {"owed", spawned + shell, ended, began + turn(agent, "failed", `,"outcome":"Failed"`), false, "", ""},
		"an earlier run's failed one":  {"owed", spawned + shell, ended, "", false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, dir := boxPaths(t), t.TempDir()
				runtime := executor.GrokOverStores(t, p, dir)
				if tc.capture != "" {
					executor.GrokCaptureJob(t, p, runtime, tc.capture)
				}
				scope, held := p.GrokHome()+"/memory-v2/workspaces/box-0a1b2c3d", p.Home+"/later"
				if tc.wait == "then" {
					if err := os.Rename(scope, held); err != nil {
						t.Fatal(err)
					}
				}
				if tc.wait == "unread" { // A DATABASE THAT IS NO FILE: the helper refuses it, exit 3
					if err := os.MkdirAll(filepath.Dir(scope)+"/zz-unread/memory_state.sqlite", 0o700); err != nil {
						t.Fatal(err)
					}
				}
				waited := ""
				if tc.wait != "" {
					waited = "gw=$(( $(date +%s) - 241 )); gwj=" + map[bool]string{true: "cap_0", false: "cap_1"}[tc.wait == "other"] + "; "
				}
				store, err := os.ReadFile(filepath.Join(dir, tc.store+".sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				for path, body := range map[string]string{
					executor.Grok{}.Output(p).Stdout: tc.stream,
					p.GrokLog():                      began + failed,
					p.GrokLog() + ".run":             tc.log,
					p.GrokSessions() + "/" + session + "/session.sqlite":                                      string(store),
					p.GrokProjects() + "/box/agent-transcripts/" + session + "/subagents/" + agent + ".jsonl": tc.transcript,
				} {
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if body == "" && path != p.GrokLog()+".run" {
						continue
					}
					if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				defs, cond := executor.GrokWatch(p)
				look := defs + "cat '" + p.GrokLog() + ".run' >> '" + p.GrokLog() + "'\nif " + cond +
					"; then echo over; else echo on; fi\n"
				script, want := look, map[bool]string{true: "over\n", false: "on\n"}[tc.over]
				if tc.wait == "then" {
					script, want = look+"mv '"+held+"' '"+scope+"'\n"+look, "over\n"+want
				}
				if got := shellRun(t, sh, waited+"GROK_AGENT_HOST_RUNTIME_DIR="+runtime+"; s="+session+"\n"+
					script); got != want {
					t.Errorf("the run is %q, want %q", got, want)
				}
			})
		})
	}
}

// boxPaths is the paths of an empty box, its work directory made.
func boxPaths(t *testing.T) executor.Paths {
	t.Helper()
	p := executor.Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// A HARNESS ONLY SHELLS HOLD IS INTERRUPTED AND ITS RUN SUCCEEDS; ONE THAT IS
// LEAVING KEEPS ITS OWN STATUS: the run is ended once it is over at two looks
// running, and its status is then none of the harness's.
//
// Mutations, each red: end it at the first look; keep the interrupted status.
func TestAHarnessOnlyShellsHoldIsEnded(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := boxPaths(t)
		// IN NODE, as the harnesses are: a shell started in the background can
		// trap no SIGINT, which its parent has it ignore.
		ready := p.WorkDir() + "/ready"
		held := nodeForNotes(t) + ` -e 'process.on("SIGINT", () => { console.log("interrupted"); process.exit(130) }); ` +
			`setInterval(() => {}, 1000); require("fs").writeFileSync("` + ready + `", "")'`
		if got := shellRun(t, sh, executor.OverScript(p, held, "[ -e "+ready+" ]")); got != "interrupted\ncode 0 over 1\n" {
			t.Errorf("a held harness: %q", got)
		}
		p = boxPaths(t)
		looks := p.WorkDir() + "/looks"
		leaving := `sh -c 'until [ "$(grep -c . ` + looks + `)" = 3 ]; do sleep 0.1; done; exit 3'`
		// OVER AT EVERY OTHER LOOK, so never at two running.
		over := `{ echo look >> ` + looks + `; case $(grep -c . ` + looks + `) in 1 | 3) true ;; *) false ;; esac; }`
		if got := shellRun(t, sh, executor.OverScript(p, leaving, over)); got != "code 3 over no\n" {
			t.Errorf("a harness leaving by itself: %q", got)
		}
	})
}
