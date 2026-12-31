package executor

import (
	"context"
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// playPiHold runs pi_hold_probe.mjs as what on input and decodes what it did
// into did.
func playPiHold(t *testing.T, what string, input, did any) {
	t.Helper()
	node := prereqtest.OnPath(t, "node", "the Pi run's hold probe runs under it", "install any current node, as ci.yml does")
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var errs strings.Builder
	cmd := exec.CommandContext(t.Context(), node, "pi_hold_probe.mjs", what, string(raw)) //nolint:gosec // the probe under test
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil || json.Unmarshal(out, did) != nil {
		t.Fatalf("the probe: %v\n%s\n%s", err, out, errs.String())
	}
}

// piProcess is one process of a look's /proc (pi_hold_probe.mjs).
type piProcess struct {
	Parent  int      `json:"parent"`
	Group   int      `json:"group"`
	Session int      `json:"session"`
	Start   int      `json:"start"`
	State   string   `json:"state,omitempty"`
	Env     []string `json:"env,omitempty"`
	Cmd     []string `json:"cmd"`
	Gone    bool     `json:"gone,omitempty"`
	Shut    bool     `json:"shut,omitempty"`
}

// WHAT A PI AGENT LEFT RUNNING IS ITS OWN COMMANDS AND NOTHING ELSE: a live
// process group whose parent is above pi, outside pi's session, started after
// pi and carrying pi's mark of this session. An earlier run's service in a kept
// box carries the same mark and is not this run's; a process that goes between
// two reads, or whose environment cannot be read, fails nothing; and of an
// environment nothing but the mark comes back.
//
// Mutations, each red: drop any one condition; take any session's mark; take
// the start as not judged; let an unreadable file throw; print a variable.
func TestWhatAPiAgentLeftRunningIsItsOwnCommandsAlone(t *testing.T) {
	t.Parallel()
	const secret = "TOKEN=planted-value"
	mark := []string{secret, "PI_SESSION_ID=s-1", "LAST=1"}
	// 10 the supervisor, leading the session; 11 the script; 20 pi.
	base := func(more map[string]piProcess) map[string]piProcess {
		all := map[string]piProcess{
			"1":  {Session: 1, Group: 1, Start: 1},
			"10": {Parent: 1, Group: 10, Session: 10, Start: 100},
			"11": {Parent: 10, Group: 10, Session: 10, Start: 110},
			"20": {Parent: 11, Group: 10, Session: 10, Start: 200},
		}
		for pid, p := range more {
			all[pid] = p
		}
		return all
	}
	for name, c := range map[string]struct {
		more map[string]piProcess
		want []string
	}{
		"a command under the supervisor": {map[string]piProcess{"30": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: mark}}, []string{"30:300 job 30"}},
		"a service that left its group and session, under pid 1": {map[string]piProcess{
			"31": {Parent: 1, Group: 31, Session: 31, Start: 300, Env: mark, Cmd: []string{"gradle", "--daemon"}}}, []string{"31:300 gradle --daemon"}},
		"two of one bash call are one, and two calls two": {map[string]piProcess{
			"32": {Parent: 10, Group: 29, Session: 29, Start: 301, Env: mark}, "33": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: mark},
			"34": {Parent: 10, Group: 34, Session: 34, Start: 302, Env: mark}}, []string{"33:300 job 33", "34:302 job 34"}},
		"no command line":                    {map[string]piProcess{"30": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: mark, Cmd: []string{}}}, []string{"30:300 named"}},
		"the mark first and last":            {map[string]piProcess{"30": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: []string{"PI_SESSION_ID=s-1"}}}, []string{"30:300 job 30"}},
		"an earlier run's, in a kept box":    {map[string]piProcess{"30": {Parent: 1, Group: 29, Session: 29, Start: 150, Env: mark}}, nil},
		"another session's":                  {map[string]piProcess{"30": {Parent: 1, Group: 29, Session: 29, Start: 300, Env: []string{"PI_SESSION_ID=s-10"}}}, nil},
		"a server's daemon, unmarked":        {map[string]piProcess{"30": {Parent: 1, Group: 29, Session: 29, Start: 300, Env: []string{secret}}}, nil},
		"the script's own, in pi's session":  {map[string]piProcess{"30": {Parent: 11, Group: 10, Session: 10, Start: 300, Env: mark}}, nil},
		"pi's own child, a call under way":   {map[string]piProcess{"30": {Parent: 20, Group: 30, Session: 30, Start: 300, Env: mark}}, nil},
		"one that ended":                     {map[string]piProcess{"30": {Parent: 1, Group: 29, Session: 29, Start: 300, Env: mark, State: "Z"}}, nil},
		"one gone between two reads":         {map[string]piProcess{"30": {Gone: true}}, nil},
		"one whose environment is shut":      {map[string]piProcess{"30": {Parent: 1, Group: 29, Session: 29, Start: 300, Shut: true}}, nil},
		"nothing but the run":                {nil, nil},
		"another of the box's under no root": {map[string]piProcess{"30": {Parent: 40, Group: 29, Session: 29, Start: 300, Env: mark}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var raw json.RawMessage
			playPiHold(t, "jobs", map[string]any{"pi": 20, "session": "s-1", "looks": []any{base(c.more)}}, &raw)
			if strings.Contains(string(raw), "planted-value") {
				t.Errorf("a look carried what an environment holds: %s", raw)
			}
			var looks [][]struct{ ID, Name string }
			if err := json.Unmarshal(raw, &looks); err != nil || len(looks) != 2 {
				t.Fatalf("the looks read %s (%v)", raw, err)
			}
			var got []string
			for _, job := range looks[0] {
				got = append(got, job.ID+" "+job.Name)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("left running %q, want %q", got, c.want)
			}
			if looks[1] != nil {
				t.Errorf("a box with no /proc reads %v, want no answer", looks[1])
			}
		})
	}
}

// A JOB'S NAME HOLDS NO VALUE OF PI'S ENVIRONMENT: a command line has its
// variables filled in, and its name goes to the engine, the run's record and
// its page. Each value is its variable again, wherever in a word it is, before
// the name is cut to its bound.
//
// Mutations, each red: put none back; the shortest value first; cut the name
// first; read a value's whitespace as it is; put a value's variable back in a
// name just put in; put back a short value, or the home's path.
func TestAPiJobIsNamedWithItsVariablesAsTyped(t *testing.T) {
	t.Parallel()
	const phrase = "planted horse battery staple"
	lead := strings.Repeat("a", 380)
	for name, c := range map[string]struct {
		env  map[string]string
		cmd  []string
		want string
	}{
		"in the middle of a word": {map[string]string{"DB_WORD": "planted.w+rd"}, []string{"psql", "postgres://u:planted.w+rd@db.example.com/x"},
			"psql postgres://u:$DB_WORD@db.example.com/x"},
		"every time it is there": {map[string]string{"DB_WORD": "planted-word"}, []string{"x", "planted-word", "--w=planted-word"}, "x $DB_WORD --w=$DB_WORD"},
		"one value holding another": {map[string]string{"A_PART": "planted-word", "Z_WHOLE": "planted-word@db"}, []string{"x", "planted-word@db", "planted-word"},
			"x $Z_WHOLE $A_PART"},
		"a value that is in a variable's name": {map[string]string{"DATABASE_URL": "planted-address", "KIND": "DATABASE"}, []string{"x", "planted-address"},
			"x $DATABASE_URL"},
		"a value of words, across the bound":   {map[string]string{"PHRASE": phrase}, []string{"x", lead, phrase, "-v"}, "x " + lead + " $PHRASE -v"},
		"a value of lines, split into words":   {map[string]string{"KEY": "planted\nline one\n"}, []string{"x", "planted", "line", "one"}, "x $KEY"},
		"a value of lines, as one argument":    {map[string]string{"KEY": "planted\nline one\n"}, []string{"x", "planted\nline one\n"}, "x $KEY"},
		"a short value, and the home's path":   {map[string]string{"MODE": "release", "HOME": "/home/agent"}, []string{"/home/agent/x", "release"}, "/home/agent/x release"},
		"values of seven characters and eight": {map[string]string{"SEVEN": "planted", "EIGHT": "planted8"}, []string{"x", "planted", "planted8"}, "x planted $EIGHT"},
		"nothing of the environment's in it":   {map[string]string{"DB_WORD": "planted-word"}, []string{"make", "watch"}, "make watch"},
		"an empty environment, and a long one": {nil, []string{"x", lead, strings.Repeat("b", 30)}, "x " + lead},
		"one word past the bound":              {nil, []string{lead + lead}, "named"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var looks [][]struct{ ID, Name string }
			playPiHold(t, "jobs", map[string]any{"pi": 20, "session": "s-1", "env": c.env, "looks": []any{map[string]piProcess{
				"10": {Parent: 1, Group: 10, Session: 10, Start: 100}, "20": {Parent: 10, Group: 10, Session: 10, Start: 200},
				"30": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: []string{"PI_SESSION_ID=s-1"}, Cmd: c.cmd}}}}, &looks)
			if len(looks[0]) != 1 || looks[0][0].Name != c.want {
				t.Errorf("the job is named %+v, want %q", looks[0], c.want)
			}
		})
	}
}

// A PIECE OF WORK KEEPS ITS ID, or the engine asks about it as a new one: as
// its first process ends and leaves another of its group, which moves up, and
// as it runs another program in its place. A group's number taken again by
// other processes is another piece.
//
// Mutation: name a job by the oldest process each look finds; keep an id by the
// group's number alone.
func TestAPiJobKeepsItsIdAsItsProcessesChange(t *testing.T) {
	t.Parallel()
	mark := []string{"PI_SESSION_ID=s-1"}
	look := func(more map[string]piProcess) map[string]piProcess {
		more["10"] = piProcess{Parent: 1, Group: 10, Session: 10, Start: 100}
		more["20"] = piProcess{Parent: 10, Group: 10, Session: 10, Start: 200}
		return more
	}
	var looks [][]struct{ ID, Name string }
	playPiHold(t, "jobs", map[string]any{"pi": 20, "session": "s-1", "looks": []any{
		look(map[string]piProcess{"30": {Parent: 10, Group: 29, Session: 29, Start: 300, Env: mark}, "31": {Parent: 30, Group: 29, Session: 29, Start: 301, Env: mark}}),
		look(map[string]piProcess{"31": {Parent: 10, Group: 29, Session: 29, Start: 301, Env: mark}}),
		look(map[string]piProcess{"31": {Parent: 10, Group: 29, Session: 29, Start: 301, Env: mark, Cmd: []string{"other"}}}),
		look(map[string]piProcess{"99": {Parent: 10, Group: 29, Session: 29, Start: 900, Env: mark}}),
	}}, &looks)
	var got []string
	for _, l := range looks[:4] {
		if len(l) != 1 {
			t.Fatalf("the looks found %v, want one job each", looks)
		}
		got = append(got, l[0].ID+" "+l[0].Name)
	}
	if want := []string{"30:300 job 30", "30:300 job 30", "30:300 job 30", "99:900 job 99"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the job read %q, want %q", got, want)
	}
}

// playPiAsking plays steps against a run that asks and is what it did, each a
// JSON object as it was printed.
func playPiAsking(t *testing.T, stepsLeft any, steps string) []string {
	t.Helper()
	input := map[string]any{"steps": json.RawMessage(steps),
		"hold": map[string]any{"helper": "/box/notehelper", "url": "https://engine.example.com/mcp/t/hold", "tries": "/box/tries", "unheardMs": 60000}}
	if stepsLeft != nil {
		input["stepsLeft"] = stepsLeft
	}
	var did []json.RawMessage
	playPiHold(t, "asking", input, &did)
	out := make([]string, len(did))
	for i, d := range did {
		out[i] = string(d)
	}
	return out
}

const (
	piHelperStarted = `{"started":["-adapter","hold-stdio","-hold-env","CREWLET_HOLD_URL","-tries","/box/tries"]}`
	piEnded         = `{"rested":null,"listeners":0}`
	piJobA          = `[{"id":"30:300","name":"make watch"}]`
)

// A PI RUN AT ITS AGENT'S REST ASKS, AND ENDS ON THE ENGINE'S WORD OR ITS OWN
// END, never later: each case is one way a rest ends, and what the engine was
// told by then. The engine is not told that Pi tells its agent of a job's end,
// since Pi tells nothing.
//
// Mutations, each red: ask with nothing running; ask nothing once the last job
// ended; put the engine's note to an agent at work; count a note heard before
// its turn is over, or delivered before it takes one; leave SIGTERM, pi's
// shutdown or the engine's silence unheeded; leave the listener behind; end a
// run on the engine's silence with its work still running, or a rest on a note
// the run can't answer.
func TestAPiRunAtRestAsksAndNeverOutlivesItsRun(t *testing.T) {
	t.Parallel()
	report := func(work string, said string) string {
		work = strings.ReplaceAll(work, `","name"`, `","kind":"shell","name"`)
		return `{"line":{"report":{"work":` + work + `,"said":` + said + `}}}`
	}
	working := func(work string, said string) string {
		return strings.Replace(report(work, said), `}}}`, `,"working":true}}}`, 1)
	}
	for name, c := range map[string]struct {
		stepsLeft any
		steps     string
		want      []string
	}{
		"nothing runs": {nil, `[{"rest":true},{"tick":5000}]`, []string{piEnded}},
		"no /proc, said once": {nil, `[{"jobs":null},{"rest":true},{"rest":true}]`, []string{
			`{"warned":"this box keeps no /proc, so what the agent leaves running cannot be told and ends with the run"}`, piEnded, piEnded}},
		"the engine ends it, for good": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"word":{"do":"end","why":"default"}},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), `{"closed":true}`, piEnded, piEnded}},
		"the engine's note, its turn, and what is heard of it": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"word":{"do":"say","say":"WORK RUNS","said":1}},
			{"turn":true},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"line":{"given":true}}`,
				`{"rested":{"text":"WORK RUNS","said":1},"listeners":0}`, `{"line":{"delivered":1}}`, report(piJobA, "1")}},
		"a note heard before is not put again": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"word":{"do":"say","say":"A","said":1}},
			{"turn":true},{"rest":true},{"word":{"do":"say","say":"A","said":1}}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"line":{"given":true}}`, `{"rested":{"text":"A","said":1},"listeners":0}`,
				`{"line":{"delivered":1}}`, report(piJobA, "1"), `{"line":{"given":true}}`}},
		"a note the agent took no turn on is not heard": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"word":{"do":"say","say":"A","said":1}},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"line":{"given":true}}`, `{"rested":{"text":"A","said":1},"listeners":0}`,
				report(piJobA, "0")}},
		"a job that ended while the agent worked": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"word":{"do":"say","say":"A","said":1}},
			{"turn":true},{"jobs":[]},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"line":{"given":true}}`, `{"rested":{"text":"A","said":1},"listeners":0}`,
				`{"line":{"delivered":1}}`, report(`[]`, "1")}},
		"a person's note first, and the engine's turned away meanwhile": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"note":true},
			{"word":{"do":"say","say":"WORK RUNS","said":1}},{"note":false},{"turn":true},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"rested":"person","listeners":0}`, `{"line":{"given":false}}`, report(piJobA, "0")}},
		"a person's note that waits as the rest begins": {nil, `[{"jobs":` + piJobA + `},{"note":true},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"rested":"person","listeners":0}`}},
		"a person's note the run can't answer": {0, `[{"jobs":` + piJobA + `},{"rest":true},{"came":true},{"word":{"do":"end","why":"finished"}}]`,
			[]string{piHelperStarted, strings.Replace(report(piJobA, "0"), `}}}`, `,"steps_left":0}}}`, 1), `{"closed":true}`, piEnded}},
		"the last job's end is reported, and the engine heard": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"jobs":[]},{"tick":1000},
			{"word":{"do":"say","say":"IT FINISHED","said":1}}]`,
			[]string{piHelperStarted, report(piJobA, "0"), report(`[]`, "0"), working(`[]`, "0"), `{"line":{"given":true}}`,
				`{"rested":{"text":"IT FINISHED","said":1},"listeners":0}`}},
		"the engine silent with nothing left": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"jobs":[]},{"tick":59000},{"tick":1000}]`,
			[]string{piHelperStarted, report(piJobA, "0"), report(`[]`, "0"),
				`{"warned":"the engine did not answer within 60s of the last job's end; the run ends"}`, `{"closed":true}`, piEnded}},
		"the engine silent beside running work": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"tick":7200000}]`,
			[]string{piHelperStarted, report(piJobA, "0")}},
		// WORK IS OF THE TURN THAT STARTED IT, which opened as the last rest was left.
		"a job of a later turn": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"tick":500},{"word":{"do":"say","say":"A","said":1}},
			{"turn":true},{"jobs":[{"id":"30:300","name":"make watch"},{"id":"40:400","name":"make test"}]},{"tick":300},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), working(piJobA, "0"), `{"line":{"given":true}}`, `{"rested":{"text":"A","said":1},"listeners":0}`,
				`{"line":{"delivered":1}}`, report(`[{"id":"30:300","name":"make watch"},{"id":"40:400","name":"make test","turn_opened_ms":1000500}]`, "1")}},
		"a job of a turn a person's note opened": {nil, `[{"jobs":` + piJobA + `},{"tick":500},{"noted":true},
			{"jobs":[{"id":"30:300","name":"make watch"},{"id":"40:400","name":"make test"}]},{"tick":300},{"rest":true}]`,
			[]string{piHelperStarted, report(`[{"id":"30:300","name":"make watch"},{"id":"40:400","name":"make test","turn_opened_ms":1000500}]`, "0")}},
		"SIGTERM": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"term":true},{"rest":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), `{"closed":true}`, piEnded, piEnded}},
		"pi shutting down": {nil, `[{"jobs":` + piJobA + `},{"rest":true},{"stop":true}]`,
			[]string{piHelperStarted, report(piJobA, "0"), `{"closed":true}`, piEnded}},
		"the cap's steps left are told": {3, `[{"jobs":` + piJobA + `},{"rest":true}]`,
			[]string{piHelperStarted, strings.Replace(report(piJobA, "0"), `}}}`, `,"steps_left":3}}}`, 1)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := playPiAsking(t, c.stepsLeft, c.steps); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the run did\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(c.want, "\n\t"))
			}
		})
	}
}

// A HELPER THAT EXITS IS STARTED AGAIN while the run is held, and never once it
// is over.
//
// Mutation: restart it after the engine's end or pi's shutdown.
func TestAPiRunsHoldClientIsStartedAgainOnlyWhileTheRunIsHeld(t *testing.T) {
	t.Parallel()
	starts := func(steps string) int {
		n := 0
		for _, d := range playPiAsking(t, nil, steps) {
			if d == piHelperStarted {
				n++
			}
		}
		return n
	}
	if n := starts(`[{"jobs":` + piJobA + `},{"rest":true},{"exit":1},{"tick":1000}]`); n != 2 {
		t.Errorf("a helper that exited while the run was held was started %d times, want twice", n)
	}
	if n := starts(`[{"jobs":` + piJobA + `},{"rest":true},{"stop":true},{"exit":0},{"tick":60000}]`); n != 1 {
		t.Errorf("a helper that exited as pi shut down was started %d times, want once", n)
	}
}

// EVERY PI RUN IS WRITTEN WHAT ITS EXTENSION IMPORTS, whether or not it asks:
// pi loads none of an extension whose import names no file. One that asks is
// written its route under either token, and one that asks in a box with no note
// helper to ask through is refused.
//
// Mutation: write the imports only where the run asks; ask through no helper.
func TestAPiRunIsWrittenWhatItAsksThrough(t *testing.T) {
	t.Parallel()
	boxAnswering := func(uname string) *sandbox.FakeSandbox {
		box := sandbox.NewFakeSandbox("b")
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == noteHelperUname {
				return sandbox.ExecResult{Stdout: uname}, nil
			}
			return sandbox.ExecResult{}, nil
		}
		return box
	}
	for _, hold := range []string{"", "https://engine.example.com/mcp/t/hold"} {
		box := boxAnswering("Linux x86_64\n")
		p := PathsFor(box)
		if _, err := (Pi{}).WriteConfig(t.Context(), box, sandbox.RunRequest{Hold: hold}, Session{}, p); err != nil {
			t.Fatalf("WriteConfig: %v", err)
		}
		localImportsStaged(t, box, p.PiExtension(), []byte(piExtensionSource))
		raw, _ := box.ReadFile(t.Context(), p.PiExtension())
		if asks := strings.Contains(string(raw), `"hold":{"url":"https://engine.example.com/mcp/t/hold","helper":"`+p.PiNoteHelper()+`"`); asks != (hold != "") {
			t.Errorf("a run wired to %q is written an extension that asks: %v", hold, asks)
		}
	}
	box := boxAnswering("Plan9 mips\n")
	if _, err := (Pi{}).WriteConfig(t.Context(), box, sandbox.RunRequest{}, Session{}, PathsFor(box)); err != nil {
		t.Errorf("a run that asks nothing, in a box with no helper: %v", err)
	}
	for _, req := range []sandbox.RunRequest{{Hold: "https://engine.example.com/mcp/t/hold"},
		{FreshWiring: &sandbox.Wiring{Hold: "https://engine.example.com/mcp/t/hold"}}} {
		if _, err := (Pi{}).WriteConfig(t.Context(), box, req, Session{}, PathsFor(box)); err == nil {
			t.Error("a run that asks was launched in a box with no note helper to ask through")
		}
	}
}
