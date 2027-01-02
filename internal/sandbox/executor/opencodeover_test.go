package executor_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// probeOver runs the over plugin under node in a run whose session is ses_main,
// with the server's events (JSON, a list of lists one instance each), answering
// the word it leaves.
func probeOver(t *testing.T, events string) string {
	t.Helper()
	return probeOverAt(t, filepath.Join(t.TempDir(), "over"), events)
}

// probeOverAt is [probeOver] with the word left at file.
func probeOverAt(t *testing.T, file, events string) string {
	t.Helper()
	return probeOverWith(t, map[string]any{"file": file}, events)
}

// probeOverWith is [probeOver] with its options, and the probe's own among them.
func probeOverWith(t *testing.T, with map[string]any, events string) string {
	t.Helper()
	options, _ := json.Marshal(with)
	cmd := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_count_probe.mjs", "opencode_over.js", string(options), events) //nolint:gosec // the probe under test
	cmd.Env = append(os.Environ(), "CREWLET_RUN_SESSION=ses_main")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got struct {
		File string `json:"file"`
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	return got.File
}

// AN OPENCODE RUN IS OVER ONCE ITS MAIN AGENT AND ITS SUBAGENTS ARE DONE,
// WHATEVER SHELL STILL RUNS: the plugin's word names the main session's last
// step, and stands only while no session works, each subagent's end has reached
// the session that began it, and a shell runs; a turn that failed is in it as
// the line the client would print. Events are 2.3.2's, in the order it sends
// them.
//
// Mutations, each red: count an ended subagent as told at its end; wait for
// the shell; leave the word where work began again; keep no failure; judge a
// copy of an event another instance heard.
func TestAnOpenCodeRunIsOverThoughAShellStillRuns(t *testing.T) {
	t.Parallel()
	id := 0
	event := func(kind, data string) string {
		id++
		return fmt.Sprintf(`{"id":"evt_%d","type":%q,"data":{%s}}`, id, kind, data)
	}
	of := func(kind, session string) string { return event(kind, `"sessionID":"`+session+`"`) }
	step := func(session, message string) string {
		return of("session.step.started", session) + "," + event("session.step.ended", `"sessionID":"`+session+`","assistantMessageID":"`+message+`"`)
	}
	started := of("session.execution.started", "ses_main") + "," + step("ses_main", "msg_1")
	shell := event("shell.created", `"info":{"id":"sh_1","status":"running"}`)
	child := event("session.created", `"sessionID":"ses_sub","parentID":"ses_main"`) + "," + of("session.execution.started", "ses_sub")
	answered := step("ses_main", "msg_2") + "," + of("session.execution.succeeded", "ses_main")
	childDone := step("ses_sub", "msg_s") + "," + of("session.execution.succeeded", "ses_sub")
	woken := of("session.execution.started", "ses_main") + "," + step("ses_main", "msg_3") + "," + of("session.execution.succeeded", "ses_main")
	for name, tc := range map[string]struct{ events, want string }{
		"a shell alone":                       {started + "," + shell + "," + answered, "^msg_2\n$"},
		"no shell":                            {started + "," + answered, "^$"},
		"a shell that ended":                  {started + "," + shell + "," + answered + "," + event("shell.exited", `"id":"sh_1"`), "^$"},
		"its turn still going":                {started + "," + shell, "^$"},
		"a subagent at work":                  {started + "," + child + "," + shell + "," + answered, "^$"},
		"a subagent ended, its main not told": {started + "," + child + "," + shell + "," + answered + "," + childDone, "^$"},
		"a subagent ended, its main told":     {started + "," + child + "," + shell + "," + answered + "," + childDone + "," + woken, "^msg_3\n$"},
		"work begun again":                    {started + "," + shell + "," + answered + "," + of("session.execution.started", "ses_main"), "^$"},
		"a turn that failed": {started + "," + shell + "," + event("session.execution.failed", `"sessionID":"ses_main","error":{"type":"provider.auth","message":"no"}`),
			`^msg_1\n\{"type":"error","timestamp":\d+,"sessionID":"ses_main","error":\{"type":"provider.auth","message":"no"\}\}\n$`},
	} {
		if got := probeOver(t, "["+tc.events+"]"); !regexp.MustCompile(tc.want).MatchString(got) {
			t.Errorf("%s: the word is %q, want %s", name, got, tc.want)
		}
	}
	// A SECOND INSTANCE HEARS THE SAME EVENTS LATE, up to the main's start.
	if got := probeOver(t, "[["+started+","+shell+","+answered+"],["+started+"]]"); got != "msg_2\n" {
		t.Errorf("a copy heard late: the word is %q, want it to stand", got)
	}
}

// A SESSION BESIDE THE RUN'S HOLDS NO RUN, one a plugin of the box's opened for itself or
// OpenCode for its tidy-up: neither it or a sub-agent of its at work, nor its end, which
// wakes nobody, nor a shell of its, which the client does not wait for.
//
// Mutations, each red: hear its events as the run's own; ask whose a session's own events
// are alone, not its shell's.
func TestAnOpenCodeRunIsOverWhateverASessionBesideItDoes(t *testing.T) {
	t.Parallel()
	n := 0
	event := func(kind, data string) string {
		n++
		return fmt.Sprintf(`{"id":"evt_%d","type":%q,"data":{%s}}`, n, kind, data)
	}
	begun := func(session string) string {
		return event("session.created", `"sessionID":"`+session+`"`) + "," + event("session.execution.started", `"sessionID":"`+session+`"`)
	}
	ended := func(session string) string { return event("session.execution.succeeded", `"sessionID":"`+session+`"`) }
	shell := func(id, session string) string {
		return event("shell.created", `"info":{"id":"`+id+`","metadata":{"sessionID":"`+session+`"}}`)
	}
	main := event("session.execution.started", `"sessionID":"ses_main"`)
	answered := event("session.step.ended", `"sessionID":"ses_main","assistantMessageID":"msg_1"`) + "," + ended("ses_main")
	for name, c := range map[string]struct {
		events []string
		want   string
	}{
		"at work":                  {[]string{main, begun("ses_own"), shell("sh_1", "ses_main"), answered}, "msg_1\n"},
		"the tidy-up at work":      {[]string{main, begun("ses_tidy"), shell("sh_1", "ses_main"), answered}, "msg_1\n"},
		"a shell of the tidy-up's": {[]string{main, begun("ses_tidy"), shell("sh_own", "ses_tidy"), answered}, ""},
		"its sub-agent at work":    {[]string{main, begun("ses_own"), begun("ses_ownsub"), shell("sh_1", "ses_main"), answered}, "msg_1\n"},
		"ended":                    {[]string{main, begun("ses_own"), shell("sh_1", "ses_main"), ended("ses_own"), answered}, "msg_1\n"},
		"a shell of its alone":     {[]string{main, begun("ses_own"), shell("sh_own", "ses_own"), answered}, ""},
		"a sub-agent of the run's": {[]string{main, begun("ses_sub"), shell("sh_1", "ses_main"), answered}, ""},
	} {
		dir := t.TempDir()
		with := map[string]any{"file": filepath.Join(dir, "over"), "spent": filepath.Join(dir, "spent"), "sessions": map[string]any{
			"ses_own": map[string]string{"id": "ses_own"}, "ses_ownsub": map[string]string{"id": "ses_ownsub", "parentID": "ses_own"},
			"ses_sub": map[string]string{"id": "ses_sub", "parentID": "ses_main"}, "ses_tidy": tidySession}}
		if got := probeOverWith(t, with, "["+strings.Join(c.events, ",")+"]"); got != c.want {
			t.Errorf("%s: the word is %q, want %q", name, got, c.want)
		}
	}
}

// tidySession is the session OpenCode opens for its memory's daily tidy-up, ses_tidy, as it
// answers of it.
var tidySession = map[string]any{"id": "ses_tidy", "metadata": map[string]bool{"homeMemoryMaintenance": true}}

// HOW EACH SHELL ENDED IS KEPT, ONE LINE EACH, for the run's script: its code, or
// that its time ran out, or neither for one a signal ended. One heard by two of
// the server's instances is kept once.
//
// Mutations, each red: keep one still running; keep a copy; keep no code.
func TestAnOpenCodeRunKeepsHowEachShellEnded(t *testing.T) {
	t.Parallel()
	event := func(id int, kind, data string) string {
		return fmt.Sprintf(`{"id":"evt_%d","type":%q,"data":{%s}}`, id, kind, data)
	}
	created := func(n int) string {
		return event(n, "shell.created", fmt.Sprintf(`"info":{"id":"sh_%d","status":"running"}`, n))
	}
	failed := event(11, "shell.exited", `"id":"sh_1","exit":3,"status":"exited"`)
	events := []string{created(1), created(2), created(3), created(4), failed,
		event(12, "shell.exited", `"id":"sh_2","status":"timeout"`), event(13, "shell.exited", `"id":"sh_3","status":"exited"`)}
	word := filepath.Join(t.TempDir(), "over")
	probeOverAt(t, word, "[["+strings.Join(events, ",")+"],["+failed+"]]")
	kept, err := os.ReadFile(word + ".shells")
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"type":"crewlet.shell","shell":"sh_1","status":"exited","exit":3}` + "\n" +
		`{"type":"crewlet.shell","shell":"sh_2","status":"timeout"}` + "\n" +
		`{"type":"crewlet.shell","shell":"sh_3","status":"exited"}` + "\n"
	if string(kept) != want {
		t.Errorf("it keeps\n%s\nwant\n%s", kept, want)
	}
}

// EVERY OPENCODE RUN LOADS THE PLUGIN THAT SAYS IT IS OVER, wired to its notes
// or not, capped or not, its word where the run's script looks for it, and
// each module it imports beside it, where its import resolves.
//
// Mutations: write it for a capped run alone, hand it another file, or stage
// the hold client it imports nowhere, or under another name.
func TestEveryOpenCodeRunLoadsThePluginThatSaysItIsOver(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("opencode_over.js")
	if err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]sandbox.RunRequest{"plain": {Brief: "x"},
		"capped": {Brief: "x", Limits: sandbox.Limits{MaxTurns: 3}}} {
		_, raw, b := writeOpenCodeConfigIn(t, req)
		p := executor.PathsFor(b)
		var cfg struct {
			Plugins []json.RawMessage `json:"plugins"`
		}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		var over struct {
			Package string         `json:"package"`
			Options map[string]any `json:"options"`
		}
		for _, entry := range cfg.Plugins {
			if strings.Contains(string(entry), p.OpenCodeOverPlugin()+`"`) {
				if err := json.Unmarshal(entry, &over); err != nil {
					t.Fatal(err)
				}
			}
		}
		if over.Options["file"] != p.OpenCodeOver() {
			t.Errorf("%s: the plugin writes its word at %q, want %q:\n%s", name, over.Options["file"], p.OpenCodeOver(), raw)
		}
		if written, err := b.ReadFile(t.Context(), p.OpenCodeOverPlugin()+"/index.js"); err != nil || !bytes.Equal(written, source) {
			t.Errorf("%s: the plugin in the box is not opencode_over.js (%v)", name, err)
		}
		executor.LocalImportsStaged(t, b, p.OpenCodeOverPlugin()+"/index.js", source)
	}
}

// THE RUN'S SCRIPT ENDS A CLIENT THAT ONLY A SHELL HOLDS, AND THE RUN IS WHAT
// ITS TURNS WERE: on the plugin's word it waits for the main agent's last step
// to be in the stream and for the server to list no job but shells, then kills
// the client, and the run succeeds, or fails with the error the word carries.
//
// Mutations, each red: drop the look at the stream, or at the jobs' kinds; leave
// the killed client's status; drop the failure's line or its status.
func TestAnOpenCodeScriptEndsAClientOnlyAShellHolds(t *testing.T) {
	t.Parallel()
	const failed = `{"type":"error","timestamp":1,"sessionID":"ses_main","error":{"type":"provider.auth","message":"the key was refused"}}`
	forEachShell(t, func(t *testing.T, sh boxShell) {
		run := runScript(t, scriptOpts{shell: sh, env: []string{"FAKE_OVER=msg_last", "FAKE_JOBS_BUSY=1"}})
		res := executor.OpenCode{}.Parse([]byte(run.stdout))
		if run.code != 0 || !res.Success || res.Text != "done" {
			t.Errorf("exit %d, %+v, want the finished run's success\n%s", run.code, res, run.stderr)
		}
		if got := readIn(t, run.dir, "jobs-asked"); got != "printed\nprinted\nprinted\n" {
			t.Errorf("the jobs were asked for at %q, want once the last step was printed, again while another kind ran, and a second look at shells alone", got)
		}
		assertServerStopped(t, run)

		run = runScript(t, scriptOpts{shell: sh, env: []string{"FAKE_OVER=msg_last\n" + failed}})
		res = executor.OpenCode{}.Parse([]byte(run.stdout))
		if run.code != 1 || res.Success || !strings.Contains(res.Error, "the key was refused") {
			t.Errorf("exit %d, success %v, error %q; want the failed turn's", run.code, res.Success, res.Error)
		}
	})
}

// THE STREAM SAYS HOW EACH SHELL ENDED once the client is gone, whether it ended
// by itself or the script ended it: whole lines alone, since the server may be
// writing one as the script reads them.
//
// Mutations, each red: add them only where the script ended the client; add a
// line half written.
func TestAnOpenCodeScriptSaysHowEachShellEnded(t *testing.T) {
	t.Parallel()
	const ended = `{"type":"crewlet.shell","shell":"sh_1","status":"exited","exit":3}`
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, env := range map[string][]string{"a client that ended": nil, "a client it ended": {"FAKE_OVER=msg_last"}} {
			run := runScript(t, scriptOpts{shell: sh, env: append(env, "FAKE_SHELLS="+ended+"\n"+`{"type":"crewlet.sh`)})
			var got []string
			for _, line := range strings.Split(run.stdout, "\n") {
				if strings.Contains(line, "crewlet.sh") {
					got = append(got, line)
				}
			}
			if run.code != 0 || !slices.Equal(got, []string{ended}) {
				t.Errorf("%s: exit %d, the stream says %q, want the one whole line\n%s", name, run.code, got, run.stderr)
			}
		}
	})
}

// A RUN THE ENGINE TOLD TO END ENDS WHATEVER STILL RUNS: the script does not wait
// for a subagent, and stops it, then the agent its end wakes, before it reads what
// the run spent. One nobody told to end waits for it.
//
// Mutations: wait for the subagent all the same; stop none; leave the main agent
// its last request; read the usage first; call the subagent a shell.
func TestAnOpenCodeScriptToldToEndStopsItsSubagents(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		run := runScript(t, scriptOpts{shell: sh, env: []string{"FAKE_OVER=msg_last ended\n", "FAKE_JOBS_SUB=ses_sub"}})
		res := executor.OpenCode{}.Parse([]byte(run.stdout))
		if run.code != 0 || !res.Success || res.Text != "done" {
			t.Errorf("exit %d, %+v, want the run's success\n%s", run.code, res, run.stderr)
		}
		if shells := executor.ShellsStopped(executor.OpenCode{}, []byte(run.stdout)); !slices.Equal(shells, []string{"sh_1"}) {
			t.Errorf("it says it stopped the shells %q, want the one shell", shells)
		}
		const api = "api --server http://127.0.0.1:4242 "
		var got []string
		for _, call := range run.calls[:max(run.callIndex(api+"session.list "), 0)] {
			if of, ok := strings.CutPrefix(call, api+"session.interrupt --param sessionID="); ok {
				got = append(got, of)
			}
		}
		if len(got) != 3 || got[0] != "ses_sub" || got[1] != "ses_sub" || got[2] == "ses_sub" {
			t.Errorf("before it read the usage it stopped %v, want its subagent, again, then its main agent:\n%s",
				got, strings.Join(run.calls, "\n"))
		}
		assertServerStopped(t, run)
	})
}
