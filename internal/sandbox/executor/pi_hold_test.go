package executor_test

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// piHoldStandIn is a `pi`, run under node, that loads the run's extension and
// plays pi's events as 1.6.0 and 1.11.0 do (measured): its first turn runs the
// bash calls $HOME/plan.json names, each in a session and group of its own with
// pi's mark in its environment, and a `service`, a program that a call starts in
// a session of the program's own; each turn after answers and calls nothing but,
// once it has been handed a note, `later`'s. As
// the agent finishes it waits for agent_before_settle and takes another turn
// where that says to, putting what it was handed in $HOME/handed; the plan's
// `settle` has it not wait, or not ask at all. A SIGTERM shuts it down once the
// handler it waits for has returned, and it exits once nothing holds its event
// loop: what the extension leaves open keeps it.
const piHoldStandIn = `import { appendFileSync, existsSync, readFileSync } from "node:fs"
import { spawn } from "node:child_process"
import { join } from "node:path"
import { pathToFileURL } from "node:url"
const args = process.argv.slice(2)
if (args[0] === "--version") { console.log("1.6.0"); process.exit(0) }
const home = process.env.HOME
const plan = JSON.parse(readFileSync(join(home, "plan.json"), "utf8"))
const id = JSON.parse(readFileSync(args[args.indexOf("--session") + 1], "utf8").split("\n")[0]).id
const out = (o) => process.stdout.write(JSON.stringify(o) + "\n")
const handlers = new Map()
const pi = {
  on: (name, h) => handlers.set(name, [...(handlers.get(name) ?? []), h]),
  registerMcpServer: () => {},
  appendEntry: (customType, data) => out({ type: "entry_appended", entry: { type: "custom", customType, data } }),
  getAllTools: () => [], getActiveTools: () => [], getSettings: () => ({}),
}
const ctx = { cwd: process.cwd(), abort: () => {}, getContextUsage: () => undefined, sessionManager: { getSessionId: () => id } }
const fire = async (name, event) => {
  let answer
  for (const h of handlers.get(name) ?? []) answer = (await h(event, ctx)) ?? answer
  return answer
}
const over = async (code) => {
  await fire("session_shutdown", {})
  process.exitCode = code
}
let settling = Promise.resolve()
process.on("SIGTERM", () => settling.then(() => over(143)))
const bash = (file, argv) => new Promise((done) => spawn(file, argv, { detached: true, stdio: "ignore",
  env: { ...process.env, PI_SESSION_ID: id } }).on("exit", done))
// A COMMAND LEFT BEHIND IS ITSELF BEFORE ITS CALL ENDS: forked and not yet run, it is
// still listed as the shell that forked it.
const started = ' while case "$(ps -o args= -p $!)" in "/bin/sh -c "*) :;; *) false;; esac; do sleep 0.01; done'
// noted has a person's note come at this point, where the plan says so, and waits until the extension has it.
const noted = async (at) => {
  if (plan.noted !== at) return
  await fetch(plan.reached)
  while (!existsSync(join(home, "noted"))) await new Promise((done) => setTimeout(done, 20))
}
const hand = (entries) => entries.filter((entry) => entry.type === "custom_message").forEach((entry) =>
  appendFileSync(join(home, "handed"), entry.customType + " " + (entry.content.includes(plan.note) ? plan.note : entry.content) + "\n"))
const later = plan.later ?? []
const turn = async (calls, at) => {
  await fire("turn_start", {})
  for (const command of calls) {
    await fire("tool_execution_start", { toolCallId: "c" })
    if (command.service) await bash(process.execPath, ["-e",
      "require('child_process').spawn(" + JSON.stringify(command.service[0]) + "," + JSON.stringify(command.service.slice(1)) + ",{detached:true,stdio:'ignore'}).unref()"])
    else await bash("/bin/sh", ["-c", command.endsWith("&") ? command + started : command])
    await fire("tool_execution_end", { toolCallId: "c" })
  }
  await noted(at)
  out({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text: "done" }], stopReason: "stop" } })
  const end = await fire("turn_end", { outcome: "completed", entries: [] })
  if (!end?.continue) return
  hand(end.entries)
  await turn(later.splice(0))
}
await import(pathToFileURL(args[args.indexOf("-e") + 1]).href).then((m) => m.default(pi))
await fire("session_start", {})
out({ type: "session", version: 3, id, timestamp: new Date().toISOString(), cwd: process.cwd() })
await fire("before_agent_start", { systemPromptOptions: { sections: {} } })
await fire("agent_start", {})
await turn(plan.calls, "working")
if (plan.noted === "ending") await turn([], "ending")
await noted("settling")
for (;;) {
  if (plan.settle === "never asked") break
  settling = fire("agent_before_settle", { entries: [] })
  if (plan.settle === "not waited for") break
  const answer = await settling
  if (!answer?.continue) break
  hand(answer.entries)
  await turn(later.splice(0))
}
await fire("agent_settled", {})
out({ type: "agent_settled", aborted: false })
await over(0)
`

// piHoldEngine is the hold route a run asks, answering by the engine's own rule
// ([sandbox.RunHold.Next]) or, where silent, never.
type piHoldEngine struct {
	*httptest.Server
	mu      sync.Mutex
	hold    sandbox.RunHold
	reports []sandbox.HoldReport
	asked   chan struct{} // holds one word for the first report
	kept    chan struct{} // closed once a run is held on after its agent's answer
	keep    func()        // closes kept, once: a held run's answer does, or a stand-in at its plan's `noted`
	noted   func()        // called once the run has the person's note, nil for none
}

// piHoldNote is a person's note, there for a run once it is held on.
const piHoldNote = "a person's note"

// notes answers a poll of the notes route.
func (e *piHoldEngine) notes(w http.ResponseWriter, r *http.Request) {
	ready := e.kept
	if r.URL.Query().Get("after") != "0" {
		ready = nil // it has the one there is: the poll waits until it is given up
		if e.noted != nil {
			e.noted()
		}
	}
	select {
	case <-ready:
		_, _ = io.WriteString(w, `{"notes":[{"seq":1,"id":"r1","inbox":"i1","message":"`+piHoldNote+`"}]}`)
	case <-r.Context().Done():
	}
}

func newPiHoldEngine(t *testing.T, silent bool, choose func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold) *piHoldEngine {
	t.Helper()
	e := &piHoldEngine{asked: make(chan struct{}, 1), kept: make(chan struct{})}
	e.keep = sync.OnceFunc(func() { close(e.kept) })
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Work      []sandbox.HeldWork `json:"work"`
			Said      int                `json:"said"`
			Tells     bool               `json:"tells"`
			Working   bool               `json:"working"`
			StepsLeft *int               `json:"steps_left"`
		}
		if strings.HasSuffix(r.URL.Path, "/notes") {
			e.notes(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/reached") {
			e.keep()
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Errorf("a report reads %s: %v", raw, err)
		}
		report := sandbox.HoldReport{Work: in.Work, Said: in.Said, Tells: in.Tells, Working: in.Working, StepsLeft: -1,
			TurnAges: map[string]time.Duration{}}
		for id, ms := range turnAges(raw) {
			report.TurnAges[id] = time.Duration(ms) * time.Millisecond
		}
		if in.StepsLeft != nil {
			report.StepsLeft = *in.StepsLeft
		}
		w.Header().Set("X-Crewlet-Engine", "1")
		e.mu.Lock()
		defer e.mu.Unlock()
		e.reports = append(e.reports, report)
		if report.Said > 0 && !report.Working {
			e.keep()
		}
		select {
		case e.asked <- struct{}{}:
		default:
		}
		if silent {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		now := coord.StoreNowOn[coord.InRuns](time.Now())
		var answer sandbox.HoldAnswer
		if e.hold, answer = e.hold.Next(report, 2*time.Hour, now); answer.Do == sandbox.HoldSay && choose != nil {
			e.hold = choose(e.hold, now)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"do": answer.Do, "said": answer.Said, "why": answer.Why,
			"say": "asked: " + string(answer.Why), "wait_seconds": int(answer.Wait / time.Second)})
	}))
	t.Cleanup(e.Close)
	return e
}

// A PI RUN'S AGENT IS ASKED WHAT BECOMES OF THE COMMANDS IT LEFT RUNNING, in a real
// box through the note helper, the engine's rule deciding, and the run ends whatever
// comes of it, naming what ended with it. A service that left its call's group and
// session is a command like any other. AT A SPENT CAP it asks too, since a command its
// agent chose to wait for takes no request; a person's note, whose answer would, waits.
//
// Mutations, each red: leave the listing or the ask out, or the ask at a spent cap; hand
// a note over there; tell the engine Pi tells its agent of an end; hold a run whose pi
// does not wait; leave the SIGTERM unheard; write nothing of what was left, or print it
// nowhere; name a command with its variables filled in.
func TestAPiRunAsksWhatBecomesOfTheCommandsItsAgentLeft(t *testing.T) {
	t.Parallel()
	node := prereqtest.OnPath(t, "node", "the Pi stand-in loads the run's extension under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	const unwaited = "this Pi does not wait for an extension as its run ends"
	keep := func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		return h.Choose(sandbox.HoldKeepOpen, nil, 0, now)
	}
	for name, c := range map[string]struct {
		calls  []any
		settle string
		choose func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold
		silent bool
		note   bool // a person's note comes once the run is held on
		cap    int  // the run's turn cap
		end    bool // ask the job to end once it has asked the engine
		// noted is when a person's note comes before any rest (the stand-in's
		// `noted`), the agent having chosen by then (chose, else `end`), and later
		// what it starts once it has the note.
		noted string
		later []any
		chose sandbox.HoldChoice
		// handed is what the agent was put, stopped what ended with the run,
		// and why the engine's word on its end.
		handed, stopped []string
		why             sandbox.HoldWhy
		says            string
	}{
		"a service, the agent silent": {calls: []any{map[string]any{"service": []string{"sleep", "301"}}},
			handed: []string{"crewlet-hold asked: unchosen", "crewlet-hold asked: unchosen"}, stopped: []string{"sleep 301"}, why: sandbox.WhyDefault},
		"a command kept until it ends": {calls: []any{"sleep 4 &"}, choose: keep,
			handed: []string{"crewlet-hold asked: unchosen", "crewlet-hold asked: finished"}, why: sandbox.WhyFinished},
		"a person's note while it is held": {calls: []any{"sleep 6 &"}, choose: keep, note: true,
			handed: []string{"crewlet-hold asked: unchosen", "crewlet-note " + piHoldNote, "crewlet-hold asked: finished"}, why: sandbox.WhyFinished},
		// A NOTE TAKEN AS THE AGENT RESTS OPENS A TURN, whose work the choice before it
		// was not for; one it gets at work is in the turn it has.
		"a note as its last request ends": {calls: []any{"sleep 307 &"}, noted: "ending", later: []any{"sleep 308 &"},
			handed:  []string{"crewlet-note " + piHoldNote, "crewlet-hold asked: unchosen", "crewlet-hold asked: unchosen"},
			stopped: []string{"sleep 307", "sleep 308"}, why: sandbox.WhyChosen},
		"a note as it settles": {calls: []any{"sleep 309 &"}, noted: "settling", later: []any{"sleep 310 &"},
			handed:  []string{"crewlet-note " + piHoldNote, "crewlet-hold asked: unchosen", "crewlet-hold asked: unchosen"},
			stopped: []string{"sleep 309", "sleep 310"}, why: sandbox.WhyChosen},
		"a note while it works": {calls: []any{"sleep 311 &"}, noted: "working", later: []any{"sleep 312 &"},
			handed: []string{"crewlet-note " + piHoldNote}, stopped: []string{"sleep 311", "sleep 312"}, why: sandbox.WhyChosen},
		"a spent cap, the agent silent": {calls: []any{"sleep 305 &"}, cap: 1, stopped: []string{"sleep 305"}, why: sandbox.WhyDefault},
		"a spent cap, a command kept and a note left": {calls: []any{"sleep 4 &"}, chose: sandbox.HoldKeepOpen, cap: 1, noted: "working",
			why: sandbox.WhyFinished},
		"nothing left running": {calls: []any{"true"}},
		"a command with a variable in it": {calls: []any{`sh -c 'sleep 306; :' "probe-$SEAT_WORD-end" &`},
			handed: []string{"crewlet-hold asked: unchosen", "crewlet-hold asked: unchosen"}, stopped: []string{"sh -c sleep 306; : probe-$SEAT_WORD-end"}, why: sandbox.WhyDefault},
		"a pi that does not wait":                 {calls: []any{"sleep 302 &"}, settle: "not waited for", stopped: []string{"sleep 302"}, says: unwaited},
		"a pi that does not ask":                  {calls: []any{"sleep 303 &"}, settle: "never asked", stopped: []string{"sleep 303"}, says: unwaited},
		"asked to end, the engine answering not":  {calls: []any{"sleep 304 &"}, silent: true, end: true, stopped: []string{"sleep 304"}},
		"the last command over, no answer coming": {calls: []any{"sleep 3 &"}, silent: true, says: "the engine did not answer within"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := newPiHoldEngine(t, c.silent, c.choose)
			runner, box := standInBox(t, executor.NewPi(), nil)
			bin := executor.PathsFor(box).BinDir()
			writeBoxStandIn(t, box, bin+"/pi-standin.mjs", piHoldStandIn)
			writeBoxStandIn(t, box, bin+"/pi", "#!/bin/sh\nexec "+shellword.Quote(node)+" "+shellword.Quote(bin+"/pi-standin.mjs")+" \"$@\"\n")
			if c.noted != "" {
				engine.noted = sync.OnceFunc(func() {
					engine.mu.Lock()
					defer engine.mu.Unlock()
					engine.hold = engine.hold.Choose(cmp.Or(c.chose, sandbox.HoldEnd), nil, 0, coord.StoreNowOn[coord.InRuns](time.Now()))
					if err := os.WriteFile(box.Home()+"/noted", nil, 0o600); err != nil {
						t.Error(err)
					}
				})
			}
			plan, _ := json.Marshal(map[string]any{"calls": c.calls, "settle": c.settle, "note": piHoldNote, "noted": c.noted, "later": c.later,
				"reached": engine.URL + "/reached"})
			if err := box.WriteFile(t.Context(), box.Home()+"/plan.json", plan); err != nil {
				t.Fatal(err)
			}
			req := sandbox.RunRequest{Brief: "begin", Hold: engine.URL + "/mcp/t/hold", Limits: sandbox.Limits{MaxTurns: c.cap},
				Env: map[string]string{"SEAT_WORD": "planted-306-word"}}
			if c.note || c.noted != "" {
				req.Steer = sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: engine.URL + "/mcp/t"}
			}
			handle, err := runner.Start(t.Context(), box, req)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			if c.end {
				select {
				case <-engine.asked:
				case <-time.After(time.Minute): //fixedwait:liveness
					t.Fatalf("the run never asked the engine:\n%s", boxFile(t, box, executor.PathsFor(box).Err()))
				}
				askEnd(t, runner, box, handle)
			}
			awaitOver(t, runner, box, handle, 3*time.Minute, "its longest wait is the minute an unanswered end is given")
			res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			errs := boxFile(t, box, executor.PathsFor(box).Err())
			if res.Success == c.end || !slices.Equal(res.ShellsStopped, c.stopped) {
				t.Errorf("the run collects success %v (%s), stopped %q, want %q\n%s", res.Success, res.Error, res.ShellsStopped, c.stopped, errs)
			}
			handed, _ := box.ReadFile(t.Context(), box.Home()+"/handed")
			if got := strings.FieldsFunc(string(handed), func(r rune) bool { return r == '\n' }); !slices.Equal(got, c.handed) {
				t.Errorf("the agent was put %q, want %q", got, c.handed)
			}
			if says := strings.Count(errs, "crewlet: "+c.says); c.says != "" && says != 1 || c.says == "" && strings.Contains(errs, unwaited) {
				t.Errorf("the error stream says %q %d times, want once:\n%s", c.says, says, errs)
			}
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if engine.hold.Ended != c.why {
				t.Errorf("the engine ended the run as %q, want %q", engine.hold.Ended, c.why)
			}
			for _, report := range engine.reports {
				if slices.ContainsFunc(report.Work, func(w sandbox.HeldWork) bool { return strings.Contains(w.Name, "planted-306-word") }) {
					t.Errorf("the run reported %+v, a variable's value in a name", report)
				}
				if report.Tells || slices.ContainsFunc(report.Work, func(w sandbox.HeldWork) bool { return w.Kind != sandbox.WorkShell }) {
					t.Errorf("the run reported %+v, want shells, their ends the engine's to tell", report)
				}
			}
			if c.why == "" && !c.silent && c.settle == "" && len(engine.reports) > 0 {
				t.Errorf("a run with nothing left running reported %+v", engine.reports)
			}
		})
	}
}
