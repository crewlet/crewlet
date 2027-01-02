package executor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

// copilotHoldEngine is the hold route a run asks, answering by the engine's own rule
// ([sandbox.RunHold.Next]) or, where silent, never.
type copilotHoldEngine struct {
	*httptest.Server
	mu      sync.Mutex
	hold    sandbox.RunHold
	reports []sandbox.HoldReport
	asked   chan struct{} // holds one word for the first report
	kept    chan struct{} // closed once a run is held on after its agent's answer
	keep    func()        // closes kept, once
}

// copilotHoldNote is a person's note, there for a run once it is held on.
const copilotHoldNote = "a person's note"

// notes answers a poll of the notes route.
func (e *copilotHoldEngine) notes(w http.ResponseWriter, r *http.Request) {
	ready := e.kept
	if r.URL.Query().Get("after") != "0" {
		ready = nil // it has the one there is: the poll waits until it is given up
	}
	select {
	case <-ready:
		_, _ = io.WriteString(w, `{"notes":[{"seq":1,"id":"r1","inbox":"i1","message":"`+copilotHoldNote+`"}]}`)
	case <-r.Context().Done():
	}
}

func newCopilotHoldEngine(t *testing.T, silent bool, choose func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold) *copilotHoldEngine {
	t.Helper()
	e := &copilotHoldEngine{asked: make(chan struct{}, 1), kept: make(chan struct{})}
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

// copilotHoldSDK is the extension SDK [copilotHoldStandIn] serves the run's
// extension, a process of its own as Copilot's are: every call goes to the
// stand-in, whose events and hook calls come back.
const copilotHoldSDK = `const waits = new Map(), handlers = []
let hooks = {}, last = 0
const call = (op, args) => new Promise((done) => { waits.set(++last, done); process.send({ id: last, op, args }) })
process.on("disconnect", () => process.exit(0))
process.on("message", async (m) => {
  if (m.event) for (const h of handlers) h(m.event)
  if (m.hook) process.send({ hooked: m.id, answer: await hooks[m.hook]?.(m.input) })
  if (m.done) waits.get(m.done)(m.answer)
})
export const joinSession = async (config) => {
  hooks = config.hooks
  process.send({ joined: true })
  const tasks = Object.fromEntries(["list", "register", "update", "cancel"].map((op) => [op, (args) => call(op, args)]))
  return { on: (h) => handlers.push(h), send: (o) => call("send", o), abort: () => call("abort"), getEvents: async () => [],
    log: (message, o) => call("log", { message, level: o?.level ?? "info" }), rpc: { tasks } }
}
`

// copilotHoldStandIn is a `copilot`, run under node, that runs the run's
// extension and plays Copilot's events as 1.0.129 and 1.0.130-6 do (measured):
// its first request starts the shells $HOME/plan.json names, each turn's last
// answers and calls nothing but, in the first it is woken to, `later`'s. It waits at rest for its background shells and for
// a client task, never for a detached shell; tells its agent of a shell's end by
// a turn, or a sub-agent's (`agent`, its work a command), but nobody of the end of a
// sub-agent's shell (`sub`); opens a turn for each message sent at rest, unless the
// run's extension refuses it; and puts what its agent was handed in $HOME/handed. Once its agent was asked, `busy` has it call a tool
// in every request. ITS ABORT IS NEVER ANSWERED while a client task runs. A
// SIGTERM has it wait 4 s for one. With `stays` prompts refused it stays with nothing
// running, until a SIGINT. A shell that is `early` ends before the turn that started it.
const copilotHoldStandIn = `import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { fork, spawn } from "node:child_process"
import { join } from "node:path"
const args = process.argv.slice(2)
if (args[0] === "--version") { console.log("GitHub Copilot CLI 1.0.129."); process.exit(0) }
if (args.includes("--list")) { console.log("{}"); process.exit(0) }
const home = process.env.HOME
const plan = JSON.parse(readFileSync(join(home, "plan.json"), "utf8"))
const sdk = join(process.env.COPILOT_HOME, "extensions", "node_modules", "@microsoft", "copilot-sdk")
mkdirSync(sdk, { recursive: true })
writeFileSync(join(sdk, "package.json"), '{"name":"@microsoft/copilot-sdk","type":"module","exports":{"./extension":"./extension.mjs"}}')
writeFileSync(join(sdk, "extension.mjs"), plan.sdk)
const tasks = new Map(), queue = [], ended = [], hooked = new Map()
let wake = () => {}, asked = 0, joined, requests = 0, later = plan.later ?? [], refused = 0
const ready = new Promise((done) => (joined = done))
const ext = fork(join(process.env.COPILOT_HOME, "extensions", process.env.CREWLET_COPILOT_EXTENSION, "extension.mjs"), { stdio: ["ignore", "ignore", "inherit", "ipc"],
  env: { ...process.env, SESSION_ID: args[args.indexOf("--session-id") + 1] } })
const tell = (m) => ext.connected && ext.send(m, () => {})
const out = (type, data = {}, agentId = undefined) => {
  const event = { type, data, timestamp: new Date().toISOString(), agentId }
  process.stdout.write(JSON.stringify(event) + "\n")
  tell({ event })
}
const aborted = () => { out("abort", { reason: "user_initiated" }); out("assistant.idle", { aborted: true }) }
const hook = (name, input = {}) => new Promise((done) => { hooked.set(++asked, done); tell({ id: asked, hook: name, input }) })
const running = (type) => [...tasks.values()].some((t) => t.type === type && t.status === "running" && t.executionMode !== "detached")
const over = (code) => { process.stdout.write(JSON.stringify({ type: "result", exitCode: code }) + "\n"); process.exit(code) }
const rpc = {
  list: () => ({ tasks: [...tasks.values()] }),
  register: (t) => { const task = { id: "client-1", type: "client", status: "running", sequence: 1, description: t.description }; tasks.set(task.id, task); return { task } },
  update: ({ id, sequence, update }) => { if (sequence > tasks.get(id).sequence) tasks.get(id).status = update.kind; wake() },
  cancel: ({ id }) => { const t = tasks.get(id); t.status = "cancelled"; try { process.kill(-t.pid, "SIGKILL") } catch {} wake() },
  send: (m) => { queue.push(m); wake() },
  log: ({ message, level }) => out("session." + level, { infoType: "notification", message }),
  abort: () => { if (running("client")) return new Promise(() => {}); aborted(); over(1) },
}
ext.on("message", async (m) => {
  if (m.joined) joined()
  if (m.hooked) hooked.get(m.hooked)(m.answer)
  if (m.op) { const answer = await rpc[m.op](m.args); tell({ done: m.id, answer }) }
})
process.on("SIGTERM", () => {
  aborted()
  const by = Date.now() + 4000
  setInterval(() => { if (!running("client") || Date.now() > by) process.exit(143) }, 20)
})
process.on("SIGINT", () => { aborted(); process.exit(130) })
const start = ({ command, detach, sub, early, agent }) => {
  const id = (agent ? "agent-" : "") + tasks.size, startedAt = new Date().toISOString()
  const proc = spawn("/bin/sh", ["-c", command], { detached: true, stdio: "ignore" })
  const task = { id, type: agent ? "agent" : "shell", status: "running", command, startedAt, executionMode: detach ? "detached" : "background", pid: proc.pid, early }
  tasks.set(id, task)
  proc.on("exit", () => {
    if (task.status === "running") {
      task.status = "completed"
      if (agent) out("subagent.completed", { toolCallId: "c" + id }, id)
      if (!sub) ended.push(task)
    }
    wake()
  })
  if (agent) {
    out("tool.execution_start", { toolCallId: "c" + id, toolName: "task", arguments: { mode: "background" } })
    out("subagent.started", { toolCallId: "c" + id }, id)
    out("tool.execution_complete", { toolCallId: "c" + id, success: true, result: { content: "Agent started in background with agent_id: " + id } })
    return
  }
  out("tool.execution_start", { toolCallId: "c" + id, toolName: "bash", arguments: { command, mode: "async" } })
  out("tool.execution_complete", { toolCallId: "c" + id, success: true, result: { content: "<command started in background with shellId: " + id + ">", structuredContent: { shellId: id } } })
}
const request = (calls, content) => {
  const turnId = String(requests++)
  out("assistant.turn_start", { turnId })
  out("model.call_start", { turnId })
  out("model.call_finished", { turnId, outcome: "success" })
  out("assistant.message", { turnId, content, toolRequests: calls.map(() => ({ name: "bash" })) })
  calls.forEach(start)
}
const handed = (words) => appendFileSync(join(home, "handed"), words.replace(/\s+/g, " ") + "\n")
await ready
await hook("onSessionStart", { source: "new" })
await hook("onUserPromptSubmitted", { prompt: "begin" })
if (plan.calls.length > 0) {
  request(plan.calls, "")
  while ([...tasks.values()].some((t) => t.early && t.status === "running")) await new Promise((done) => (wake = done))
  await hook("onPostToolUse", { toolName: "bash" })
  out("assistant.turn_end")
}
for (let woken = false; ; woken = true) {
  while (woken && plan.busy) {
    request([], "")
    await hook("onPostToolUse", { toolName: "bash" })
  }
  request(woken ? later.splice(0) : [], "done")
  out("assistant.turn_end")
  await hook("onAgentStop", { stopReason: "end_turn" })
  let delivery = "queued"
  if (queue.length === 0) {
    out("assistant.idle")
    delivery = "idle"
    for (;;) {
      while (queue.length === 0 && ended.length === 0 && ["shell", "agent", "client"].some(running)) await new Promise((done) => (wake = done))
      if (queue.length === 0 && ended.length === 0) break
      const what = (t) => t.type === "agent" ? "Agent \"" + t.id + "\" (general-purpose) has finished processing and is now idle." :
        "Shell command \"" + t.command + "\" (shellId: " + t.id + ") has completed successfully."
      const told = (t) => "<system_notification>\n" + what(t) + "\n</system_notification>"
      const answer = await hook("onUserPromptSubmitted", { prompt: ended.length > 0 ? told(ended[0]) : queue[0].prompt })
      if (answer?.decision !== "block") break
      out("session.warning", { warningType: "policy_blocked", message: answer.reason })
      out("assistant.idle")
      if (ended.shift() === undefined) queue.shift()
      refused++
    }
  }
  if (ended.length > 0) {
    const t = ended.shift()
    handed("told " + t.command)
    out("system.notification", { kind: { type: "shell_completed", shellId: t.id, startedAt: Date.parse(t.startedAt) } })
  } else if (queue.length > 0) {
    const m = queue.shift()
    handed(m.clientTurnId.split(":")[0] + " " + m.prompt)
    out("user.message", { content: m.prompt, clientTurnId: m.clientTurnId, delivery })
  } else break
}
if (plan.stays > 0 && refused >= plan.stays) await new Promise(() => {})
over(refused > 0 ? 1 : 0)
`

// A COPILOT RUN'S AGENT IS ASKED WHAT BECOMES OF THE WORK IT LEFT RUNNING, in a
// real box through the note helper, the engine's rule deciding: a detached
// shell, which Copilot itself does not wait for, holds the run as a background
// one does; a person's note reaches the agent while the run is held; so does the
// end of a sub-agent's shell, which Copilot tells nobody of; and however the run
// ends, its report names what ended with it.
//
// Mutations, each red: register no client task; leave the sub-agent's shell
// untold; close the notes at rest; abort before the client task is completed;
// complete it with the shells still running; write nothing of what was stopped,
// or print it nowhere; name a command with a variable's value; end no Copilot that
// stays, or name what had ended as stopped with it.
func TestACopilotRunAsksWhatBecomesOfTheWorkItsAgentLeft(t *testing.T) {
	t.Parallel()
	node := prereqtest.OnPath(t, "node", "the Copilot stand-in runs the run's extension under it",
		"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")")
	keep := func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		return h.Choose(sandbox.HoldKeepOpen, nil, 0, now)
	}
	type call struct {
		Command string `json:"command"`
		Detach  bool   `json:"detach,omitempty"`
		Sub     bool   `json:"sub,omitempty"`
		Early   bool   `json:"early,omitempty"`
		Agent   bool   `json:"agent,omitempty"`
	}
	// untilHanded ends once the run's agent was handed something past its brief.
	const untilHanded = `until [ -s "$HOME/handed" ]; do sleep 0.2; done`
	const asked = "crewlet-hold asked: unchosen"
	for name, c := range map[string]struct {
		calls  []call
		later  []call // started in the turn the engine's first question opens
		choose func(sandbox.RunHold, coord.StoreNow[coord.InRuns]) sandbox.RunHold
		silent bool // the engine never answers
		note   bool // a person's note comes once the run is held on
		cap    int  // the run's turn cap
		stays  int  // the prompts refused after which Copilot stays, 0 for never
		busy   bool // once asked, the agent works until it is stopped
		end    bool // ask the job to end once it has asked the engine
		capped bool // the run is stopped at its cap
		// handed is what the agent was put, stopped what ended with the run,
		// and why the engine's word on its end.
		handed, stopped []string
		why             sandbox.HoldWhy
		says            string
	}{
		"a detached shell, the agent silent": {calls: []call{{Command: "sleep 301", Detach: true}},
			handed: []string{asked, asked}, stopped: []string{"sleep 301"}, why: sandbox.WhyDefault},
		"a shell kept until it ends": {calls: []call{{Command: "sleep 4"}}, choose: keep,
			handed: []string{asked, "told sleep 4"}, why: sandbox.WhyFinished},
		"a sub-agent's shell, its end told nobody": {calls: []call{{Command: "sleep 4", Sub: true}}, choose: keep,
			handed: []string{asked, "crewlet-ended Background work left running has ended: - shell 0: sleep 4"}, why: sandbox.WhyFinished},
		"a person's note while it is held": {calls: []call{{Command: "sleep 6"}}, choose: keep, note: true,
			handed: []string{asked, "crewlet-note " + copilotHoldNote, "told sleep 6"}, why: sandbox.WhyFinished},
		"a cap spent as its agent stops": {calls: []call{{Command: "sleep 302", Detach: true}}, cap: 2,
			stopped: []string{"sleep 302"}, why: sandbox.WhyDefault},
		"a cap spent while it is held": {calls: []call{{Command: "sleep 3"}, {Command: "sleep 6"}}, choose: keep, cap: 5,
			handed: []string{asked, "told sleep 3"}, why: sandbox.WhyFinished},
		"one request left as what it kept ends": {calls: []call{{Command: "sleep 4"}}, choose: keep, cap: 4,
			handed: []string{asked}, why: sandbox.WhyFinished},
		"one request left as a sub-agent's shell ends": {calls: []call{{Command: "sleep 4", Sub: true}}, choose: keep, cap: 4,
			handed: []string{asked}, why: sandbox.WhyFinished},
		// COPILOT MAY STAY THOUGH NOTHING RUNS, as 1.0.129 once did past its refused
		// prompts: its script ends it, which stopped nothing.
		"a sub-agent, then a shell, ended with one request left, and Copilot stays": {calls: []call{{Command: untilHanded, Agent: true},
			{Command: untilHanded + "; sleep 1"}}, choose: keep, cap: 4, stays: 2, handed: []string{asked}, why: sandbox.WhyFinished},
		"one ended as its agent answered at a spent cap, and Copilot stays": {calls: []call{{Command: "true", Early: true}}, cap: 2, stays: 1},
		"a cap met at work while it is held": {calls: []call{{Command: "sleep 303", Detach: true}}, choose: keep, cap: 4, busy: true,
			capped: true, handed: []string{asked}, stopped: []string{"sleep 303"}},
		// WHAT ENDED IS NAMED AS THE AGENT TYPED IT, off its call in the
		// stream; a report, which leaves the box, has the variable.
		"a command with a variable's value in it": {calls: []call{{Command: "sleep 304; : planted-306-word", Detach: true}},
			handed: []string{asked, asked}, stopped: []string{"sleep 304; : planted-306-word"}, why: sandbox.WhyDefault},
		// A CHOICE IS FOR THE WORK OF ITS OWN TURN AND BEFORE: the engine has the
		// first here before the turn it asks in opens. The second comes a minute
		// into the next turn, or a report that travels a little longer than the
		// last would make that turn look younger than it ([RunHold.chosenFor]).
		"work of a turn after the choice": {calls: []call{{Command: "sleep 307", Detach: true}}, later: []call{{Command: "sleep 308", Detach: true}},
			choose: func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
				if h.Choice == "" {
					return h.Choose(sandbox.HoldKeepOpen, nil, 0, now)
				}
				return h.Choose(sandbox.HoldEnd, nil, 0, coord.StoreNowOn[coord.InRuns](now.Shown().Add(time.Minute)))
			}, handed: []string{asked, asked}, stopped: []string{"sleep 307", "sleep 308"}, why: sandbox.WhyChosen},
		"nothing left running": {calls: []call{}},
		"asked to end, the engine answering not": {calls: []call{{Command: "sleep 305", Detach: true}}, silent: true, end: true,
			stopped: []string{"sleep 305"}},
		"the last shell over, no answer coming": {calls: []call{{Command: "sleep 3"}}, silent: true,
			handed: []string{"told sleep 3"}, says: "crewlet: the engine did not answer within"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := newCopilotHoldEngine(t, c.silent, c.choose)
			runner, box := standInBox(t, executor.NewCopilot(), nil)
			p := executor.PathsFor(box)
			writeBoxStandIn(t, box, p.BinDir()+"/copilot-standin.mjs", copilotHoldStandIn)
			writeBoxStandIn(t, box, p.BinDir()+"/copilot", "#!/bin/sh\nexec "+shellword.Quote(node)+" "+
				shellword.Quote(p.BinDir()+"/copilot-standin.mjs")+" \"$@\"\n")
			plan, _ := json.Marshal(map[string]any{"calls": c.calls, "later": c.later, "busy": c.busy, "stays": c.stays, "sdk": copilotHoldSDK})
			if err := box.WriteFile(t.Context(), box.Home()+"/plan.json", plan); err != nil {
				t.Fatal(err)
			}
			req := sandbox.RunRequest{Brief: "begin", Hold: engine.URL + "/mcp/t/hold", Limits: sandbox.Limits{MaxTurns: c.cap},
				Env: map[string]string{"SEAT_WORD": "planted-306-word"}}
			if c.note {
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
					t.Fatalf("the run never asked the engine:\n%s", boxFile(t, box, p.Err()))
				}
				askEnd(t, runner, box, handle)
			}
			awaitOver(t, runner, box, handle, 3*time.Minute, "its longest wait is the minute an unanswered end is given")
			stream := boxFile(t, box, p.Result())
			res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			errs := boxFile(t, box, p.Err())
			if res.Success == (c.end || c.capped) || res.StoppedAtCap != c.capped || !slices.Equal(res.ShellsStopped, c.stopped) {
				t.Errorf("the run collects success %v (%s), capped %v, stopped %q, want %q\n%s\n%s", res.Success, res.Error, res.StoppedAtCap,
					res.ShellsStopped, c.stopped, errs, stream)
			}
			handed, _ := box.ReadFile(t.Context(), box.Home()+"/handed")
			if got := strings.FieldsFunc(string(handed), func(r rune) bool { return r == '\n' }); !slices.Equal(got, c.handed) {
				t.Errorf("the agent was put %q, want %q\n%s", got, c.handed, errs)
			}
			if c.says != "" && strings.Count(stream, c.says) != 1 {
				t.Errorf("the stream says %q %d times, want once:\n%s", c.says, strings.Count(stream, c.says), stream)
			}
			if asking, _ := box.ReadFile(t.Context(), p.CopilotAsking()); asking != nil {
				t.Errorf("the run is over and still names a process that holds it: %q", asking)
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
				if !report.Tells || slices.ContainsFunc(report.Work, func(w sandbox.HeldWork) bool {
					return w.Kind != sandbox.WorkShell && (w.Kind != sandbox.WorkSubagent || !slices.ContainsFunc(c.calls, func(k call) bool { return k.Agent }))
				}) {
					t.Errorf("the run reported %+v, want what its agent left, whose ends the run tells it of", report)
				}
			}
			if len(c.calls) == 0 && len(engine.reports) > 0 {
				t.Errorf("a run with nothing left running reported %+v", engine.reports)
			}
		})
	}
}
