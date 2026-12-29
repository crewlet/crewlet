package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// holdHelper writes a stand-in of the note helper's hold client (hold-stdio)
// for a run's script to start: it logs its arguments and route, then each line
// the script writes it, and answers the nth report of the agent at rest with
// work with the nth of words. A word `@N <line>` waits for such a report saying
// N heard, `#N <line>` for one of N pieces of work, and `=N <line>` for one with N
// steps left; `given <line>` answers the next `given` instead, and `working <line>`
// the next report of the agent at work. It returns the helper's path and its log's.
func holdHelper(t *testing.T, words ...string) (string, string) {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the stand-in hold client runs under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	dir := t.TempDir()
	helper, log := filepath.Join(dir, "notehelper"), filepath.Join(dir, "heard.jsonl")
	said, _ := json.Marshal(words)
	writeHostProgram(t, helper, fmt.Appendf(nil, `#!%s
const fs = require("node:fs")
const log = %q
const words = %s
const waits = { "@": (r, n) => r.said >= n, "#": (r, n) => r.work.length >= n, "=": (r, n) => r.steps_left === n }
fs.appendFileSync(log, JSON.stringify({ argv: process.argv.slice(2), route: process.env.CREWLET_HOLD_URL }) + "\n")
let n = 0
let partial = ""
process.stdin.setEncoding("utf8")
process.stdin.on("data", (chunk) => {
  const lines = (partial + chunk).split("\n")
  partial = lines.pop()
  for (const line of lines) {
    fs.appendFileSync(log, line + "\n")
    const heard = JSON.parse(line)
    const word = words[n] ?? ""
    const at = /^([@#=])(\d+) /.exec(word)
    if ("given" in heard && word.startsWith("given ")) process.stdout.write(words[n++].slice(6) + "\n")
    else if (heard.report?.working && word.startsWith("working ")) process.stdout.write(words[n++].slice(8) + "\n")
    else if (heard.report && !heard.report.working && heard.report.work.length > 0 && word !== "" && !/^(given|working) /.test(word) &&
      (at === null || waits[at[1]](heard.report, Number(at[2])))) process.stdout.write(words[n++].slice(at === null ? 0 : at[0].length) + "\n")
  }
})
`, node, log, said), 0o700)
	return helper, log
}

// holdHeard is what the stand-in helper logged: how it was started, then each
// report, given and delivered the driver wrote it, in order. When the turn of each
// piece of work opened is taken out of its report and put beside it, as `opened`,
// by the piece's id (takeOpenings).
func holdHeard(t *testing.T, log string) (started map[string]any, lines []map[string]any) {
	t.Helper()
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scan.Bytes(), &line); err != nil {
			t.Fatalf("the helper logged %q: %v", scan.Text(), err)
		}
		if started == nil {
			started = line
			continue
		}
		if report, ok := line["report"].(map[string]any); ok {
			if opened := takeOpenings(report); len(opened) > 0 {
				line["opened"] = opened
			}
		}
		lines = append(lines, line)
	}
	return started, lines
}

// takeOpenings takes when the turn of each piece of report's work opened out of
// it: by the piece's id, none for one that says nothing of it.
func takeOpenings(report map[string]any) map[string]any {
	opened := map[string]any{}
	work, _ := report["work"].([]any)
	for _, w := range work {
		piece, _ := w.(map[string]any)
		if at, ok := piece["turn_opened_ms"]; ok {
			opened[fmt.Sprint(piece["id"])] = at
			delete(piece, "turn_opened_ms")
		}
	}
	return opened
}

// kimiHeldWork is the work the held cases' records leave running, as a report
// lists it.
var kimiHeldWork = []any{
	map[string]any{"id": "agent-l90zd02w", "kind": "subagent", "name": "research the flake"},
	map[string]any{"id": "bash-pjx2t8hn", "kind": "shell", "name": "make soak"},
}

// kimiHeldRecords is the main agent's record of a turn that left a sub-agent
// (agent-0, still in its turn) and a shell of pid running, in 2.7.2's shapes.
func kimiHeldRecords(pid int) map[string]string {
	return map[string]string{
		"main": `{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"user"},"promptId":"crewlet-brief-x","turnId":0,"trigger":"normal","time":1}` + "\n" +
			`{"type":"task.started","agentId":"main","info":{"taskId":"agent-l90zd02w","description":"research the flake","status":"running","detached":true,"kind":"agent","agentId":"agent-0"},"time":1}` + "\n" +
			fmt.Sprintf(`{"type":"task.started","agentId":"main","info":{"taskId":"bash-pjx2t8hn","command":"make soak","pid":%d,"status":"running","detached":true,"kind":"process"},"time":1}`, pid) + "\n" +
			`{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed","durationMs":5,"time":1}` + "\n",
		"agent-0": `{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1}` + "\n",
	}
}

// kimiNoteTurn is the main agent's record of the turn a prompt of id opens.
func kimiNoteTurn(id string) map[string]string {
	return map[string]string{"main": `{"type":"turn.prompt","agentId":"main","input":[{"type":"text","text":"a note"}],"origin":{"kind":"user"},"promptId":"` + id + `","turnId":1,"trigger":"normal","time":2}` + "\n" +
		`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s1","turnId":"1","step":1},"time":2}` + "\n" +
		`{"type":"turn.ended","agentId":"main","turnId":1,"reason":"completed","durationMs":5,"time":2}` + "\n"}
}

// kimiStoppedRecords is what Kimi records as the sub-agent of
// [kimiHeldRecords] is stopped, measured on 2.7.2: its task ends failed, and a
// notice opens a turn that runs whole.
func kimiStoppedRecords() map[string]string {
	return map[string]string{"agent-0": `{"type":"turn.ended","agentId":"agent-0","turnId":0,"reason":"cancelled"}` + "\n",
		"main": `{"type":"task.terminated","agentId":"main","info":{"taskId":"agent-l90zd02w","description":"research the flake","status":"failed","detached":true,"stopReason":"Aborted by the user","kind":"agent","agentId":"agent-0"},"time":3}` + "\n" +
			`{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"task","taskId":"agent-l90zd02w","status":"failed","notificationId":"task:agent-l90zd02w:failed"},` +
			`"promptId":"task:agent-l90zd02w:failed","turnId":2,"trigger":"notify","time":3}` + "\n" +
			`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s2","turnId":"2","step":1},"time":3}` + "\n" +
			`{"type":"turn.ended","agentId":"main","turnId":2,"reason":"completed","durationMs":5,"time":3}` + "\n"}
}

// kimiShell is a process leading a group of its own, as a background shell's
// is, and a channel closed once it has ended.
func kimiShell(t *testing.T) (*exec.Cmd, chan struct{}) {
	t.Helper()
	shell := exec.Command("sleep", "1000")
	shell.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	go func() { _ = shell.Wait(); close(over) }()
	t.Cleanup(func() { _ = shell.Process.Kill(); <-over })
	return shell, over
}

// A CAPPED HELD KIMI RUN SAYS WHAT ITS CAP LEAVES: each report at rest
// carries steps_left, the turn cap less the requests the run made, here the
// brief's two steps, by the name the engine's hold reads (internal/notehelper's
// hold-stdio report).
//
// Mutations: name it otherwise, or leave the steps out: red.
func TestACappedHeldKimiRunSaysWhatItsCapLeaves(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"end","why":"chosen"}`)
	records := kimiHeldRecords(shell.Process.Pid)
	step := `{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s%d","turnId":"0","step":%d},"time":1}` + "\n"
	records["main"] = strings.Replace(records["main"], `{"type":"turn.ended"`, fmt.Sprintf(step, 1, 1)+fmt.Sprintf(step, 2, 2)+
		`{"type":"turn.ended"`, 1)
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{records},
		turnCap: 50, hold: map[string]any{"url": "https://engine.example.com/mcp/the-token/hold", "helper": helper,
			"tries": filepath.Join(t.TempDir(), "hold-tries")}}
	probe.onCancel = func(string) { probe.grow(kimiStoppedRecords()) }
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	_, lines := holdHeard(t, log)
	var first map[string]any
	for _, line := range lines {
		if r, ok := line["report"].(map[string]any); ok && first == nil {
			first = r
		}
	}
	if first["steps_left"] != 48.0 || first["requests_left"] != nil {
		t.Errorf("its first report was %v, want the 48 steps a cap of 50 leaves past two as steps_left", first)
	}
}

// A HELD KIMI RUN ASKS THE ENGINE AND ENDS ON ITS WORD, AND NEVER CUTS A TURN:
// resting beside a sub-agent and a shell, it reports both by the ids Kimi keeps
// for them through the helper started with the route in its environment alone;
// the engine's note goes to `/prompts`, never `/steer`, under the run's own
// hold id, and is told delivered as its turn steps in the main agent's record
// and heard as it ends. Told to end, it stops the sub-agent by a `:cancel`
// naming its agent, never the main agent's turn, leaves the shell to Kimi's own
// end, and ends once the turn Kimi opens to tell of the stop is over.
//
// Mutations: steer the note; post it without what the run is refused; tell it
// delivered off the post; cancel the session's turn, or the sub-agent by its task
// id; end the shell, or wait for it; end the run before Kimi's own turn is read over.
func TestAHeldKimiRunAsksTheEngineAndEndsOnItsWord(t *testing.T) {
	t.Parallel()
	shell, ended := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1}`,
		`{"do":"end","why":"chosen"}`)
	tries := filepath.Join(t.TempDir(), "hold-tries")
	const route = "https://engine.example.com/mcp/the-token/hold"
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
		denied: []string{"ToolOne", "ToolTwo"}, hold: map[string]any{"url": route, "helper": helper, "tries": tries}}
	probe.onPrompt = func(id string) {
		if strings.HasPrefix(id, "crewlet-hold-") {
			probe.grow(kimiNoteTurn(id))
		}
	}
	probe.onCancel = func(string) { probe.grow(kimiStoppedRecords()) }
	probe.onStop = func() { probe.grow(map[string]string{"main": kimiTaskEnds("bash-pjx2t8hn", "", "killed")}) }
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if slices.ContainsFunc(probe.calls, func(c string) bool { return strings.HasPrefix(c, "steer") }) ||
		!slices.Contains(probe.calls, "prompt crewlet-hold 00000001") || len(probe.holds) != 1 ||
		!strings.HasPrefix(probe.holds[0], "crewlet-hold-") || !strings.HasSuffix(probe.holds[0], "-00000001 HOLDNOTE 1: what becomes of it?") {
		t.Errorf("calls:\n%s\nholds %q; want the note posted once to /prompts under the run's hold id, nothing steered",
			strings.Join(probe.calls, "\n"), probe.holds)
	}
	if !slices.Equal(probe.handDisabled, []string{"ToolOne,ToolTwo"}) {
		t.Errorf("the note's disabled_tools = %q, want the run's", probe.handDisabled)
	}
	if !slices.Equal(probe.cancels, []string{`{"agent_id":"agent-0","include_background":true}`}) {
		t.Errorf("cancels %q; want the sub-agent's alone, by its agent, its background with it", probe.cancels)
	}
	if stop := slices.Index(probe.calls, "cancel"); stop < 0 || !slices.Contains(probe.calls[stop:], "wait") {
		t.Errorf("calls:\n%s\nwant the session looked at again after the stop, for the turn Kimi opens on it",
			strings.Join(probe.calls, "\n"))
	}
	select {
	case <-ended:
		t.Error("the driver ended the shell the run left, which Kimi tells its agent of in a turn")
	default:
		if strings.Contains(stdout.String(), `"type":"`+kimiShellStopped+`"`) {
			t.Errorf("the stream says the driver ended the shell the run left:\n%s", stdout)
		}
	}
	started, lines := holdHeard(t, log)
	wantArgs := []any{"-adapter", "hold-stdio", "-hold-env", holdEnv, "-tries", tries, "-tells"}
	if !reflect.DeepEqual(started["argv"], wantArgs) || started["route"] != route {
		t.Errorf("the helper was started as %v, want %v with the route in its environment", started, wantArgs)
	}
	var reports, answers []any
	for _, line := range lines {
		if r, ok := line["report"]; ok {
			reports = append(reports, r)
		} else {
			answers = append(answers, line)
		}
	}
	wantReports := []any{
		map[string]any{"work": kimiHeldWork, "said": 0.0},
		map[string]any{"work": kimiHeldWork, "said": 0.0, "working": true},
		map[string]any{"work": kimiHeldWork, "said": 1.0},
	}
	if !reflect.DeepEqual(reports, wantReports) {
		t.Errorf("it reported %v, want %v", reports, wantReports)
	}
	// THE TWO IN EITHER ORDER: the post's answer may come after the record shows
	// the note's turn.
	if want := []any{map[string]any{"given": true}, map[string]any{"delivered": 1.0}}; !reflect.DeepEqual(answers, want) &&
		!reflect.DeepEqual(answers, []any{want[1], want[0]}) {
		t.Errorf("it told the helper %v, want %v", answers, want)
	}
}

// kimiStarted is at as Kimi dates a turn's start.
func kimiStarted(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// kimiTurnEvents is the events of the main agent's turn id, begun at started and
// opened by the item opener: a message of words, then the end of its one step and its
// own, with outcome.
func kimiTurnEvents(id string, started time.Time, opener, words, outcome string) []string {
	const of = `,"session_id":"session_probe","agent_id":"main"}`
	finish := "end_turn"
	if outcome != "completed" {
		finish = "interrupted"
	}
	step := `{"index":1,"outcome":"` + outcome + `","finish_reason":"` + finish + `"}`
	return []string{
		`{"type":"turn.started","turn":{"turn_id":"` + id + `","kind":"agent","status":"running","started_at":"` + kimiStarted(started) +
			`","steps":[]}` + of,
		`{"type":"item.ended","turn_id":"` + id + `","item":` + opener + of,
		`{"type":"item.ended","turn_id":"` + id + `","item":{"type":"assistant_message","item_id":"` + id +
			`:0","step_index":1,"status":"ended","outcome":"completed","text":"` + words + `"}` + of,
		`{"type":"turn.updated","turn_id":"` + id + `","step":` + step + of,
		`{"type":"turn.ended","turn":{"turn_id":"` + id + `","kind":"agent","status":"ended","outcome":"` + outcome +
			`","steps":[` + step + `]}` + of,
	}
}

// What opens a turn: the run's brief, a person's note, Kimi's notice of a sub-agent's
// end and a cron job's fire (2.7.2's and 2.11.1's items, measured).
const (
	kimiOpenedByBrief  = `{"type":"user_message","item_id":"crewlet-brief-x","placement":"opener","origin":{"kind":"user"},"text":"Fix the flake."}`
	kimiOpenedByNote   = `{"type":"user_message","item_id":"crewlet-note-inbox1","placement":"opener","origin":{"kind":"user"},"text":"ship it"}`
	kimiOpenedByNotice = `{"type":"notification","item_id":"task:agent-l90zd02w:failed","title":"Background agent failed"}`
	kimiOpenedByCron   = `{"type":"user_message","item_id":"msg_01MAYZ5SFDE14R30511DA2GRJA","placement":"opener","origin":{"kind":"cron"},"text":"tick"}`
)

// A KIMI RUN THE ENGINE ENDED IS AS ITS AGENT LEFT IT: a turn Kimi opens itself after
// that, to tell of the sub-agent the end stopped or on a cron job's fire, is none of the
// run's work, so its words are not the run's answer and its failure not the run's. A
// person's note's turn is the run's work as before, and so is one begun before the end.
//
// Mutations, each red: say no end on the stream, or date it at 0; judge the run by its
// last turn whoever opened it, or by none begun after the end; go by who opened a turn
// alone, or by when it began alone, in the driver or in the decoder.
func TestAKimiRunTheEngineEndedIsAsItsAgentLeftIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, opener string
		// before has the turn begin before the engine's end, not after.
		before bool
		text   string
	}{
		{"a turn on what the end stopped", kimiOpenedByNotice, false, "LEAVE IT"},
		{"a cron job's fire", kimiOpenedByCron, false, "LEAVE IT"},
		{"a person's note", kimiOpenedByNote, false, "OTHER WORDS"},
		{"a turn begun before the end", kimiOpenedByNotice, true, "OTHER WORDS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shell, _ := kimiShell(t)
			helper, _ := holdHelper(t, `{"do":"end","why":"chosen"}`)
			listed := func(id, opener, outcome string, started time.Time) map[string]any {
				return map[string]any{"turn_id": id, "started_at": kimiStarted(started), "outcome": outcome,
					"items": []json.RawMessage{json.RawMessage(opener)}, "steps": []any{map[string]any{"index": 1}}}
			}
			begun := time.Now()
			probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
				early: []map[string]any{kimiNote(1, "inbox1", "ship it")}, lastFailed: true,
				events: kimiTurnEvents("t_1", begun, kimiOpenedByBrief, "LEAVE IT", "completed"),
				turns:  []map[string]any{listed("t_1", kimiOpenedByBrief, "completed", begun)},
				hold: map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper,
					"tries": filepath.Join(t.TempDir(), "tries")}}
			probe.onCancel = func(string) {
				<-probe.sent
				started := begun
				if !tc.before {
					started = time.Now()
				}
				probe.mu.Lock()
				probe.turns = append(probe.turns, listed("t_2", tc.opener, "failed", started))
				tell := probe.tell
				probe.mu.Unlock()
				for _, event := range kimiTurnEvents("t_2", started, tc.opener, "OTHER WORDS", "failed") {
					tell(event)
				}
				probe.grow(kimiStoppedRecords())
			}
			probe.idle <- struct{}{}
			cmd, stdout := kimiDriverRun(t, probe, "")
			code := kimiDriverEnds(t, cmd)
			dec := &kimiEvents{}
			if err := eachLine(strings.NewReader(stdout.String()), dec, maxLineBytes); err != nil {
				t.Fatal(err)
			}
			res, asLeft := dec.Result(), tc.text == "LEAVE IT"
			if res.Text != tc.text || res.Success != asLeft || (code == 0) != asLeft {
				t.Errorf("the run exited %d with success %v (%s) and the answer %q, want %q and success %v:\n%s\n%s",
					code, res.Success, res.Error, res.Text, tc.text, asLeft, stdout, &probe.stderr)
			}
		})
	}
}

// A KIMI RUN'S RECORDED TURNS AFTER THE ENGINE'S END LEAVE ITS ANSWER ALONE
// (bgtwo.stream.jsonl, the two turns Kimi opened on its sub-agents' ends made to say
// other words, the last to fail): the first of them answers only a run that had said
// nothing, and what follows a person's note steered into one answers the note. Nor is
// a run stopped at its turn cap where that cut such a turn (bgtwocapped.stream.jsonl,
// its last turn made to end cut).
//
// Mutations, each red: take each turn's words; take none, whatever the run had said; take
// every such turn's of a run that had said nothing; go on leaving out a turn a note
// joined; read the cap's end off the last turn of all.
func TestAKimiRunsRecordedTurnsAfterTheEnginesEndLeaveItsAnswerAlone(t *testing.T) {
	t.Parallel()
	const first, second, capped = `"t_07509cf28900"`, `"t_43a19444fc35"`, `"t_ef7b603ada92"`
	lines := func(recording string) []string {
		return strings.Split(strings.TrimSpace(string(kimiFixture(t, "2.7.2", "subagents/"+recording+".stream.jsonl"))), "\n")
	}
	recorded := lines("bgtwo")
	for i, line := range recorded {
		switch {
		case strings.Contains(line, first):
			recorded[i] = strings.Replace(line, `"text":"MAIN-DONE"`, `"text":"FIRST"`, 1)
		case strings.Contains(line, second):
			recorded[i] = strings.Replace(strings.Replace(line, `"text":"MAIN-DONE"`, `"text":"SECOND"`, 1),
				`},"outcome":"completed","ended_at"`, `},"outcome":"failed","ended_at"`, 1)
		}
	}
	// endedAs is a recording with the engine's end said as turn began, and the line it is.
	endedAs := func(recorded []string, turn string) (ended []string, at int) {
		at = slices.IndexFunc(recorded, func(l string) bool {
			return strings.Contains(l, `"type":"turn.started"`) && strings.Contains(l, turn)
		})
		var opened kimiFrame
		if at < 0 || json.Unmarshal([]byte(recorded[at]), &opened) != nil {
			t.Fatalf("the recording holds no turn %s on a sub-agent's end", turn)
		}
		started, err := time.Parse(time.RFC3339, opened.Turn.StartedAt)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Insert(slices.Clone(recorded), at, fmt.Sprintf(`{"type":"%s","at":%d}`, kimiEngineEnd, started.UnixMilli())), at
	}
	ended, at := endedAs(recorded, first)
	note := `{"type":"item.ended","turn_id":` + first + `,"item":` + kimiOpenedByNote + `}`
	cut := lines("bgtwocapped")
	for i, line := range cut {
		if strings.Contains(line, `"type":"turn.ended"`) && strings.Contains(line, capped) {
			cut[i] = strings.Replace(line, `},"outcome":"completed","ended_at"`, `},"outcome":"interrupted","ended_at"`, 1)
		}
	}
	cutEnded, _ := endedAs(cut, capped)
	for _, tc := range []struct {
		name    string
		stream  []string
		text    string
		success bool
	}{
		{"as recorded", recorded, "SECOND", false},
		{"ended by the engine", ended, "MAIN-DONE", true},
		{"ended with nothing said", slices.DeleteFunc(slices.Clone(ended),
			func(l string) bool { return strings.Contains(l, `"text":"MAIN-DONE"`) }), "FIRST", true},
		{"ended, and a note steered in after", slices.Insert(slices.Clone(ended), at+3, note), "FIRST", true},
		{"cut at its turn cap", cut, "MAIN-DONE", false},
		{"ended, and cut at its turn cap after", cutEnded, "MAIN-DONE", true},
	} {
		dec := &kimiEvents{}
		for _, line := range tc.stream {
			dec.Line([]byte(line))
		}
		if res := dec.Result(); res.Text != tc.text || res.Success != tc.success {
			t.Errorf("%s: the run answers %q, success %v (%s); want %q, %v", tc.name, res.Text, res.Success, res.Error, tc.text, tc.success)
		}
	}
}

// kimiHookBlockedNote is 2.7.2's record of the engine's note a home's
// UserPromptSubmit hook blocked, posted to /prompts at rest
// (testdata/kimi/2.7.2/hook-blocked-note.json): the main agent's wire lines,
// verbatim, and its turn as /turns lists it, the note's id made id.
func kimiHookBlockedNote(t *testing.T, id string) (wire string, turn map[string]any) {
	t.Helper()
	var rec struct {
		Wire []string        `json:"wire"`
		Turn json.RawMessage `json:"turn"`
	}
	if err := json.Unmarshal(kimiFixture(t, "2.7.2", "hook-blocked-note.json"), &rec); err != nil {
		t.Fatal(err)
	}
	const recorded = `"crewlet-hold-1"`
	quoted := strconv.Quote(id)
	for _, line := range rec.Wire {
		wire += strings.ReplaceAll(line, recorded, quoted) + "\n"
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(rec.Turn), recorded, quoted)), &turn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wire, quoted) || !strings.Contains(fmt.Sprint(turn), id) {
		t.Fatalf("the recording names no note %s", recorded)
	}
	return wire, turn
}

// A NOTE A HOOK KEPT FROM KIMI'S MODEL IS NEVER READ, whatever the session
// does after: 2.7.2 records the note's user message before the hook's block,
// and a later turn's request would otherwise count it carried.
//
// Mutation: read no prompt's completion: red.
func TestANoteAHookKeptFromKimisModelIsNeverRead(t *testing.T) {
	t.Parallel()
	kept, _ := kimiHookBlockedNote(t, KimiNoteID("kept"))
	later := `{"type":"context.append_message","agentId":"main","message":{"role":"user","content":[],"id":"` +
		KimiNoteID("later") + `"}}` + "\n" + `{"type":"usage.record","agentId":"main","usage":{"inputOther":1},"usageScope":"turn"}` + "\n"
	held, err := kimiNotesHeld(t.Context(), strings.NewReader(kept+later), kimiServed("kept", "later"), nil)
	if err != nil || !slices.Equal(inboxesOf(held), []string{"later"}) {
		t.Errorf("held = %v (%v), want the later note alone", held, err)
	}
}

// A HOOK THAT KEEPS THE ENGINE'S NOTE FROM A KIMI RUN'S MODEL ENDS THE RUN AT
// ONCE, AND THE NOTE IS NEVER DELIVERED: 2.7.2 opens the note's turn, records
// the hook's word and completes the prompt `blocked`, with no step and no turn
// end (the recording), so neither the opening nor the hook's word is the note
// before the model, and only the prompt's completion says the turn is over.
// The note's unheard clock is too long to end the run in the test's time.
//
// Mutations: deliver the note as its turn opens, read no prompt's completion,
// or leave the hold's prompts out of the run's own: red.
func TestAHookThatKeepsTheEnginesNoteFromAKimiRunEndsIt(t *testing.T) {
	t.Parallel()
	shell, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1: what becomes of it?","said":1}`)
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), grows: []map[string]string{kimiHeldRecords(shell.Process.Pid)},
		hold: map[string]any{"url": "https://engine.example.com/mcp/t/hold", "helper": helper, "tries": filepath.Join(t.TempDir(), "tries"),
			"unheardMs": time.Hour.Milliseconds()}}
	probe.onPrompt = func(id string) {
		if strings.HasPrefix(id, "crewlet-hold-") {
			wire, turn := kimiHookBlockedNote(t, id)
			probe.mu.Lock()
			probe.turns = append(probe.turns, turn)
			probe.mu.Unlock()
			probe.grow(map[string]string{"main": wire})
		}
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 1 {
		t.Fatalf("the driver exited %d, want 1:\n%s", code, stdout)
	}
	if !strings.Contains(stdout.String(), `"type":"crewlet.refused"`) ||
		!strings.Contains(stdout.String(), "Kimi kept the engine's note on the work the run left running from the model: "+
			"a UserPromptSubmit hook blocked it (probe hook home blocked HOLDNOTE)") {
		t.Errorf("the run does not say the hook kept the engine's note, and why:\n%s", stdout)
	}
	_, heard := holdHeard(t, log)
	for _, h := range heard {
		if h["delivered"] != nil {
			t.Errorf("the helper heard %v: a note a hook kept counted as delivered", h)
		}
	}
}

// A SUB-AGENT THE ENGINE STOPPED IS NO ALARM: its task ends `failed` ("Aborted by
// the user", the line measured on 2.7.2), and the turn Kimi opens to tell the
// main agent hears it, so the run is not marked; a run that ends before that turn
// is.
//
// Mutation: read a task ended so as nothing, and the sub-agent stays unheard.
func TestAKimiSubAgentTheEngineStoppedIsNoAlarm(t *testing.T) {
	t.Parallel()
	lines := []string{
		`{"type":"` + kimiUsageMark + `"}`,
		`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"a","turnId":"0","step":1}}`,
		`{"type":"usage.record","agentId":"main","usage":{"inputOther":100,"output":10,"inputCacheCreation":0},"usageScope":"turn"}`,
		`{"type":"subagent.spawned","subagentId":"agent-0","parentToolCallId":"call_1","parentAgentId":"main","callerAgentId":"main","runInBackground":true,"taskId":"agent-2x2hfn06"}`,
		`{"type":"subagent.started","subagentId":"agent-0"}`,
		`{"type":"turn.ended","agentId":"main","turnId":0,"reason":"completed"}`,
		`{"type":"task.terminated","agentId":"main","info":{"taskId":"agent-2x2hfn06","description":"sub 2","status":"failed","detached":true,"startedAt":1797718107034,"endedAt":1797718109996,"stopReason":"Aborted by the user","timeoutMs":7200000,"kind":"agent","agentId":"agent-0","subagentType":"coder","parentToolCallId":"call_e348a0fe0967","model":"__kimi_env_model__","thinkingEffort":"on"},"time":1797718110001}`,
	}
	told := []string{
		`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"b","turnId":"1","step":1}}`,
		`{"type":"usage.record","agentId":"main","usage":{"inputOther":110,"output":10,"inputCacheCreation":0},"usageScope":"turn"}`,
		`{"type":"turn.ended","agentId":"main","turnId":1,"reason":"completed"}`,
	}
	if gap, worked := subagentsOf(Kimi{}, append(slices.Clone(lines), told...)); gap != "" || worked {
		t.Errorf("a sub-agent stopped and told of marks the run %q, cut at work %v; want neither", gap, worked)
	}
	if gap, _ := subagentsOf(Kimi{}, lines); gap == "" {
		t.Error("a sub-agent stopped and never told of leaves the run unmarked")
	}
}

// A KIMI RUN ASKS THE ENGINE ONLY WHERE IT HAS A ROUTE, through the note helper
// it writes, and its session outlives any hold: the settings name the route,
// the helper and the record of tries, under either of the job's bridge tokens;
// a box with no helper build refuses a run that asks; and Kimi's idle reclaim
// is pinned past the longest check interval and its beat, on a run that asks
// alone.
//
// Mutations: name no hold, or the run's route in the other session's settings;
// start a run that asks without the helper; pin the reclaim within a check, or
// on a run that asks nothing.
func TestAKimiRunAsksTheEngineOnlyWhereItHasARoute(t *testing.T) {
	t.Parallel()
	const route, fresh = "https://engine.example.com/mcp/the-token/hold", "https://engine.example.com/mcp/other/hold"
	machine := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	boxOf := func(answer string) *sandbox.FakeSandbox {
		box := sandbox.NewFakeSandbox("box-kimi")
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == noteHelperUname {
				return sandbox.ExecResult{Stdout: answer}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		return box
	}
	for _, hold := range []string{route, ""} {
		box := boxOf("Linux " + machine + "\n")
		paths := PathsFor(box)
		req := sandbox.RunRequest{Brief: "x", Hold: hold, FreshWiring: &sandbox.Wiring{Hold: map[string]string{route: fresh}[hold]}}
		if _, err := (Kimi{}).WriteConfig(t.Context(), box, req, Session{}, paths); err != nil {
			t.Fatalf("WriteConfig: %v", err)
		}
		for file, want := range map[string]string{paths.KimiSettings(): hold, paths.KimiSettingsFresh(): req.FreshWiring.Hold} {
			var settings kimiSettings
			readJSON(t, box, file, &settings)
			var named *holdSettings
			if want != "" {
				named = &holdSettings{URL: want, Helper: paths.KimiNoteHelper(), Tries: paths.HoldTries(), UnheardMs: 60_000}
			}
			if !reflect.DeepEqual(settings.Hold, named) {
				t.Errorf("%s names the hold %+v, want %+v", file, settings.Hold, named)
			}
		}
		pinned := ""
		for _, p := range (Kimi{}).Pins(t.Context(), req, paths) {
			if p.Name == "KIMI_CODE_SESSION_IDLE_RECLAIM_MS" {
				pinned = p.Value
			}
		}
		least := (time.Duration(config.MaxHoldCheckSeconds)*time.Second + 2*sandbox.HoldBeat).Milliseconds()
		switch {
		case hold == "" && pinned != "":
			t.Errorf("a run that asks nothing pins the idle reclaim to %s", pinned)
		case hold != "" && pinned != fmt.Sprint(least):
			t.Errorf("a run that asks pins the idle reclaim to %q, want the longest check and two beats, %d", pinned, least)
		}
	}
	for _, req := range []sandbox.RunRequest{{Brief: "x", Hold: route}, {Brief: "x", FreshWiring: &sandbox.Wiring{Hold: fresh}},
		{Brief: "x"}} {
		box := boxOf("Linux riscv64\n")
		_, err := (Kimi{}).WriteConfig(t.Context(), box, req, Session{}, PathsFor(box))
		switch asks := kimiHeld(req); {
		case asks && (!errors.Is(err, errNoHelperBuild) || !strings.Contains(err.Error(), "asks how it ends")):
			t.Errorf("a run that asks, in a box with no helper build: WriteConfig answered %v, want the refusal", err)
		case !asks && err != nil:
			t.Errorf("a run that asks nothing, in a box with no helper build: WriteConfig answered %v, want it started", err)
		}
	}
}

// KIMI WORK IS OF THE MAIN AGENT'S TURN THAT STARTED IT, by the times its records
// give: what an earlier turn left keeps that turn's, what a later one starts has the
// later one's, and a command a sub-agent left is of the turn that gave the sub-agent
// its work, whenever the sub-agent started it.
//
// Mutations: date by the newest turn; date a sub-agent's command by its own start.
func TestAHeldKimiRunSaysWhichTurnStartedItsWork(t *testing.T) {
	t.Parallel()
	command, _ := kimiShell(t)
	helper, log := holdHelper(t, `{"do":"say","say":"HOLDNOTE 1","said":1}`, `@1 {"do":"end","why":"chosen"}`)
	line := func(format string, args ...any) string { return fmt.Sprintf(format, args...) + "\n" }
	prompt := func(id string, turn, at int) string {
		return line(`{"type":"turn.prompt","agentId":"main","input":[],"origin":{"kind":"user"},"promptId":%q,"turnId":%d,"trigger":"normal","time":%d}`, id, turn, at)
	}
	ends := func(agent string, turn int) string {
		return line(`{"type":"turn.ended","agentId":%q,"turnId":%d,"reason":"completed","durationMs":5,"time":1}`, agent, turn)
	}
	shell := func(agent, id string, at int) string {
		return line(`{"type":"task.started","agentId":%q,"info":{"taskId":%q,"command":"make %s","pid":%d,"status":"running","detached":true,"kind":"process","startedAt":%d},"time":%[5]d}`, agent, id, id, command.Process.Pid, at)
	}
	probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), hold: map[string]any{"url": "https://engine.example.com/mcp/the-token/hold",
		"helper": helper, "tries": filepath.Join(t.TempDir(), "hold-tries")},
		grows: []map[string]string{{
			"main": prompt("crewlet-brief-x", 0, 1000) + shell("main", "bash-a", 1500) +
				line(`{"type":"task.started","agentId":"main","info":{"taskId":"agent-s","description":"look","status":"running","detached":true,"kind":"agent","agentId":"agent-0","startedAt":1600},"time":1600}`) +
				ends("main", 0),
			"agent-0": line(`{"type":"turn.prompt","agentId":"agent-0","input":[],"turnId":0,"time":1600}`),
		}}}
	probe.onCancel = func(string) {
		stopped := kimiStoppedRecords()
		for agent, records := range stopped {
			stopped[agent] = strings.ReplaceAll(records, "agent-l90zd02w", "agent-s")
		}
		probe.grow(stopped)
	}
	probe.onPrompt = func(id string) {
		if !strings.HasPrefix(id, "crewlet-hold-") {
			return
		}
		probe.grow(map[string]string{
			"agent-0": shell("agent-0", "bash-s", 5600) + ends("agent-0", 0),
			"main": prompt(id, 1, 5000) + line(`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s1","turnId":"1","step":1},"time":5100}`) +
				shell("main", "bash-b", 5500) + ends("main", 1),
		})
	}
	probe.idle <- struct{}{}
	cmd, stdout := kimiDriverRun(t, probe, "")
	if code := kimiDriverEnds(t, cmd); code != 0 {
		t.Fatalf("the driver exited %d, want 0:\n%s\n%s", code, stdout, probe.stderr.String())
	}
	_, lines := holdHeard(t, log)
	var last map[string]any
	for _, l := range lines {
		if r, ok := l["report"].(map[string]any); ok && r["said"] == 1.0 && r["working"] == nil {
			last, _ = l["opened"].(map[string]any)
		}
	}
	want := map[string]any{"bash-a": 1000.0, "agent-s": 1000.0, "bash-s": 1000.0, "bash-b": 5000.0}
	if !reflect.DeepEqual(last, want) {
		t.Errorf("after its second turn the run dates its work %v, want %v", last, want)
	}
}
