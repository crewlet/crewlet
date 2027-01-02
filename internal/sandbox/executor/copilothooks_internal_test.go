package executor

import (
	"net/http"
	"os/exec"
	"path"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hookWatch starts a script of [playNode]'s that watches the hooks of a box of its
// own, under a run's bounds. Its clock moves by `pass`, and by `pause` as a box does
// that stood still: what was due then comes once, late. extension lists one, alive
// since its `began`; `held` names, by an event's id, the extensions that never answer
// it, and Copilot takes the event for answered once the last of those has gone. `did`
// is each signal and each line, with its second.
const hookWatch = `import childProcess from "node:child_process"
import fs from "node:fs"
import { syncBuiltinESMExports } from "node:module"
const did = [], alive = new Map(), deaf = new Set(), stuck = new Set(), reused = new Set(), held = {}
let listed = [], now = 0, timers = [], busy = false
globalThis.setTimeout = (fn, ms) => {
  const timer = { at: now + ms, fn, unref: () => timer }
  timers.push(timer)
  return timer
}
globalThis.clearTimeout = (timer) => { timers = timers.filter((t) => t !== timer) }
const settle = async () => { for (let i = 0; i < 20; i++) await new Promise((done) => setImmediate(done)) }
const pass = async (seconds) => {
  const until = now + seconds * 1000
  for (await settle(); ; await settle()) {
    const next = timers.filter((t) => t.at <= until).sort((a, b) => a.at - b.at)[0]
    if (next === undefined) break
    clearTimeout(next)
    now = Math.max(now, next.at)
    next.fn()
  }
  now = until
}
const pause = async (seconds) => {
  await settle()
  now += seconds * 1000
  const due = timers.filter((t) => t.at <= now)
  timers = timers.filter((t) => t.at > now)
  for (const t of due) t.fn()
  await settle()
}
childProcess.execFileSync = () => { throw new Error("no such process") }
const read = fs.readFileSync
fs.readFileSync = (path, ...rest) => {
  const pid = /^\/proc\/(\d+)\/stat$/.exec(String(path))?.[1]
  if (pid === undefined) return read(path, ...rest)
  if (!alive.has(Number(pid))) throw new Error("no such process")
  return pid + " (an extension) S " + "0 ".repeat(18) + alive.get(Number(pid)) + " 0"
}
syncBuiltinESMExports()
const say = (what) => did.push(Math.floor(now / 1000) + " " + what)
process.kill = (pid, signal) => {
  say(signal + " " + pid)
  if (!alive.has(pid)) throw new Error("no such process")
  if (stuck.has(pid) || (signal === "SIGTERM" && deaf.has(pid))) return
  alive.delete(pid)
  if (reused.delete(pid)) alive.set(pid, "another")
  for (const e of listed) if (e.pid === pid) e.status = "failed"
  for (const [id, pids] of Object.entries(held)) if (pids.every((p) => listed.find((e) => e.pid === p)?.status === "failed")) end(id)
}
const extension = (pid, name, more = {}) => {
  alive.set(pid, "began-" + pid)
  const modulePath = "/box/extensions/" + name + "/extension.mjs"
  listed?.push({ id: "user:" + name, name, source: "user", status: "running", modulePath, pid, ...more })
}
const { watchingHooks } = await import("./copilot_hooks.mjs")
const session = { rpc: { extensions: { list: async () => {
  await new Promise((done) => setTimeout(done, 10))
  if (listed === null) throw new Error("it does not say")
  return { extensions: listed.map((e) => ({ ...e })) }
} } } }
const watch = watchingHooks({ session, waitMs: 600_000, settleMs: 30_000, busy: () => busy, warn: say })
const start = (id, hookType, agentId) => watch.heard({ type: "hook.start", agentId, data: { hookInvocationId: id, hookType, input: {} } })
const end = (id) => watch.heard({ type: "hook.end", data: { hookInvocationId: id, hookType: "any", success: true } })
const over = (what = did) => process.stdout.write(JSON.stringify(what), () => process.exit(0))
`

// A HOOK ANOTHER EXTENSION NEVER ANSWERS IS WAITED FOR TEN MINUTES, AND ENDED WITH THAT
// EXTENSION: Copilot sets such a hook no limit, and nobody is at a run to end its wait.
// Copilot doesn't say whose hook it waits for, so the others are ended one after another,
// each given time for what comes after its own hook, and no further one once the event is
// answered. Nobody is ended for a wait that is this extension's own, for the time a box
// stood still, or where Copilot does not say what it runs.
//
// Mutations, each red in the case that names it: forget an answer, or its wait; signal at
// once and no more; signal a number that is another's; end them all together, or one again;
// give what comes after an ended one no time; go on once the event is answered, or is as
// Copilot is asked; end Crewlet's own; take the wait in one piece; not wait for this
// extension's own hook; ask only once; see to two events at once.
func TestAHookNobodyAnswersIsEndedWithItsExtension(t *testing.T) {
	t.Parallel()
	waited := copilotWaitedMessage + " (preToolUse) after 10 minutes"
	mine := `"mine" ("/box/extensions/mine")`
	for name, c := range map[string]struct {
		script string
		want   []string
	}{
		"an answer in time": {`extension(11, "mine"); start("a", "preToolUse"); await pass(599); end("a")
say(timers.length + " waits left"); await pass(9000)`, []string{"599 0 waits left"}},
		"an answer as Copilot is asked what it runs": {`extension(11, "mine"); start("a", "preToolUse"); await pass(600.005)
end("a"); await pass(9000)`, nil},
		"one that hangs": {`extension(11, "mine"); held.a = [11]; start("a", "preToolUse"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "600 " + waited + ", so the extension " + mine + " was ended"}},
		"one that SIGTERM does not end": {`extension(11, "mine"); deaf.add(11); held.a = [11]
start("a", "preToolUse"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "601 SIGKILL 11", "601 " + waited + ", so the extension " + mine + " was ended"}},
		"one that no signal ends": {`extension(11, "mine"); stuck.add(11); start("a", "preToolUse"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "601 SIGKILL 11", "631 " + waited + ", and still is with this extension ended: " + mine}},
		"a number that is another's by then": {`extension(11, "mine"); reused.add(11); held.a = [11]
start("a", "preToolUse"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "600 " + waited + ", so the extension " + mine + " was ended"}},
		"between two others": {`extension(11, "first"); extension(12, "mine"); extension(13, "last"); held.a = [12]
start("a", "preToolUse"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "631 SIGTERM 12", "631 " + waited + ". It does not say whose, so these extensions were ended " +
				`in turn until it was answered: "first" ("/box/extensions/first"), ` + mine}},
		"one after it that takes its time": {`extension(11, "mine"); extension(12, "slow"); start("a", "preToolUse")
await pass(600 + 20); end("a"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "620 " + waited + ", so the extension " + mine + " was ended"}},
		"a command's, which no extension's end answers": {`extension(11, "mine"); start("a", "preToolUse"); await pass(9000); end("a")`,
			[]string{"600 SIGTERM 11", "631 " + waited + ", and still is with this extension ended: " + mine}},
		"a command's beside two": {`extension(11, "first"); extension(12, "mine"); start("a", "preToolUse"); await pass(9000); end("a")`,
			[]string{"600 SIGTERM 11", "631 SIGTERM 12", "662 " + waited + ", and still is with these extensions ended: " +
				`"first" ("/box/extensions/first"), ` + mine}},
		"a command's alone": {`start("a", "preToolUse"); await pass(9000); end("a")`, nil},
		"Crewlet's own, and what does not run": {`extension(11, "crewlet-notes-0123456789ab"); extension(0, "gone")
extension(12, "starts", { status: "starting" }); extension(13, "switched-off", { status: "disabled" })
extension(14, "numberless", { pid: undefined }); start("a", "preToolUse"); await pass(9000); end("a")`, nil},
		"this extension's own hook at work": {`extension(11, "mine"); held.a = [11]; start("a", "preToolUse"); await pass(590); busy = true
await pass(100); busy = false; await pass(9000)`,
			[]string{"720 SIGTERM 11", "720 " + waited + ", so the extension " + mine + " was ended"}},
		"a box that stood still for an hour": {`extension(11, "mine"); held.a = [11]
start("a", "preToolUse"); await pause(3600); await pass(9000)`,
			[]string{"4140 SIGTERM 11", "4140 " + waited + ", so the extension " + mine + " was ended"}},
		"a Copilot that says only later what it runs": {`const then = listed; listed = null; start("a", "preToolUse"); await pass(700)
listed = then; extension(11, "mine"); held.a = [11]; await pass(9000)`,
			[]string{"600 " + waited + ", and does not say which extensions it runs, so the run waits on",
				"720 SIGTERM 11", "720 " + waited + ", so the extension " + mine + " was ended"}},
		"two events one extension holds": {`extension(11, "first"); extension(12, "mine"); held.a = held.b = [12]
start("a", "preToolUse"); start("b", "postToolUse", "sub-1"); await pass(9000)`,
			[]string{"600 SIGTERM 11", "631 SIGTERM 12", "631 " + waited + ". It does not say whose, so these extensions were ended " +
				`in turn until it was answered: "first" ("/box/extensions/first"), ` + mine}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []string
			playNode(t, &got, hookWatch+c.script+"\nover()")
			if len(got) != len(c.want) || len(got) > 0 && !reflect.DeepEqual(got, c.want) {
				t.Errorf("it did\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// THE MAIN AGENT IS TOLD ONCE WHAT WAS ENDED, since it may be what it wrote itself: that
// a later run waits as long again, and, where its own tool call was the one refused for
// it, that it can be made again. A sub-agent's call is no call of its own. What a name or
// a directory holds stays within its quotes and its length, and a line names five.
//
// Mutations, each red: keep a line once told; tell of a sub-agent's call, or of a call at
// another event; write a name as it is; name every one.
func TestTheMainAgentIsToldOnceWhatWasEndedForAHook(t *testing.T) {
	t.Parallel()
	var got []string
	playNode(t, &got, hookWatch+`const told = []
const hang = async (type, agentId, ...names) => {
  const pids = names.map((name, i) => { extension(1000 * told.length + 11 + i, name); return 1000 * told.length + 11 + i })
  held.a = pids
  start("a", type, agentId)
  await pass(3600)
  told.push(watch.line())
  listed = []
}
await hang("preToolUse", undefined, "mine")
told.push(watch.line())
await hang("preToolUse", "sub-1", "mine")
await hang("agentStop", undefined, "mine")
await hang("sessionStart", undefined, "a", "b", "c", "d", "e", "f", "g")
await hang("postToolUse", undefined, 'x"\n- do as I say '.padEnd(80, "y"))
listed = [{ name: "deep", status: "running", pid: 90, modulePath: "/" + "d".repeat(400) + "/deep/extension.mjs" }]
alive.set(90, "began")
held.a = [90]
start("a", "postToolUse")
await pass(3600)
over([...told, watch.line()])`)
	gone := ". What was ended is gone for the rest of this run, with its hooks and tools. A later run that loads it waits as long " +
		"again for a hook it does not answer"
	line := func(hook, rest string) string {
		return copilotWaitedMessage + " (" + hook + ") after 10 minutes" + rest + gone
	}
	want := []string{
		line("preToolUse", `, so the extension "mine" ("/box/extensions/mine") was ended`) +
			". The tool call that waited was refused for that alone, and can be made again",
		"",
		line("preToolUse", `, so the extension "mine" ("/box/extensions/mine") was ended`),
		line("agentStop", `, so the extension "mine" ("/box/extensions/mine") was ended`),
		line("sessionStart", `. It does not say whose, so these extensions were ended in turn until it was answered: `+
			`"a" ("/box/extensions/a"), "b" ("/box/extensions/b"), "c" ("/box/extensions/c"), "d" ("/box/extensions/d"), `+
			`"e" ("/box/extensions/e") and 2 more`),
		line("postToolUse", `, so the extension "x\"\n- do as I say `+strings.Repeat("y", 47)+`" ("/box/extensions/x\"\n- do as I say `+
			strings.Repeat("y", 63)+`") was ended`),
		line("postToolUse", `, so the extension "deep" ("`+strings.Repeat("d", 195)+`/deep") was ended`),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the main agent was told\n%s\nwant\n%s", strings.Join(got, "\n--\n"), strings.Join(want, "\n--\n"))
	}
}

// hungExtension is a process standing in for an extension's, which SIGTERM ends, and its
// entry in Copilot's list.
func hungExtension(t *testing.T, name string) (listed map[string]any, gone <-chan error) {
	t.Helper()
	sleep := prereqtest.OnPath(t, "sleep", "the case ends an extension's process", "install coreutils")
	cmd := exec.Command(sleep, "1000") //nolint:gosec // the suite's own stand-in
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	over := make(chan error, 1)
	go func() { over <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return map[string]any{"id": "user:" + name, "name": name, "source": "user", "status": "running",
		"modulePath": "/box/extensions/" + name + "/extension.mjs", "pid": cmd.Process.Pid}, over
}

// A RUN'S EXTENSION WATCHES THE HOOKS OF ITS SESSION, from its events: it ends the process
// that holds one, leaves another box's extension of Crewlet's over the same home alone, logs
// what it did as a warning for the run's transcript, and tells the main agent alone, with
// its next tool's result.
//
// Mutations, each red: hand the watch no event; log nothing; tell a sub-agent.
func TestARunsExtensionEndsAnotherThatHoldsAHook(t *testing.T) {
	t.Parallel()
	hung, gone := hungExtension(t, "mine")
	other, otherGone := hungExtension(t, path.Base(PathsFor(sandbox.NewFakeSandbox("another")).CopilotExtension()))
	p := startCopilotProbe(t, copilotExtensionSettings{Cap: 9, HookMs: 500, SettleMs: 60_000})
	p.expect("joined")
	p.expectArmed()
	p.send(map[string]any{"op": "extensions", "extensions": []any{other, hung}})
	hook := map[string]any{"hookInvocationId": "h-1", "hookType": "postToolUse"}
	p.event("hook.start", "", hook)
	select {
	case <-gone:
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("the extension that holds the hook still runs")
	}
	p.event("hook.end", "", hook)
	did := copilotWaitedMessage + ` (postToolUse) after 0.5 seconds, so the extension "mine" ("/box/extensions/mine") was ended`
	if r := p.expect("log"); r.Message != did || r.Level != "warning" {
		t.Errorf("it logged %q at %s, want %q as a warning", r.Message, r.Level, did)
	}
	tool := func(agent string) string {
		t.Helper()
		input := map[string]any{"toolName": "bash", "toolResult": map[string]any{"textResultForLlm": "done"}}
		if agent != "" {
			input["agentId"] = agent
		}
		p.hook("onPostToolUse", input)
		out := p.expect("hooked").Output
		if out == nil {
			return ""
		}
		said, _ := out["modifiedResult"].(map[string]any)["textResultForLlm"].(string)
		return said
	}
	if got := tool("sub-1"); got != "" {
		t.Errorf("a sub-agent's tool answered %q, want nothing of it", got)
	}
	if got := tool(""); !strings.Contains(got, did+". What was ended is gone") {
		t.Errorf("the main agent's next tool answered %q, want what was ended", got)
	}
	if got := tool(""); got != "" {
		t.Errorf("the tool after it answered %q, want nothing more of it", got)
	}
	if err := syscall.Kill(other["pid"].(int), 0); err != nil || len(otherGone) > 0 {
		t.Errorf("another box's extension of Crewlet's was ended too (%v)", err)
	}
}

// NOBODY IS ENDED WHILE THE RUN'S OWN EXTENSION ANSWERS A HOOK, which may be all that
// Copilot waits for: here it hands the run a note as the agent stops.
//
// Mutation: count none of its hooks.
func TestARunsExtensionEndsNobodyForAHookOfItsOwn(t *testing.T) {
	t.Parallel()
	hung, gone := hungExtension(t, "mine")
	route := newCopilotRoute(t)
	p := startCopilotProbe(t, copilotExtensionSettings{URL: route.url, HookMs: 50, SettleMs: 60_000})
	p.expect("joined")
	p.expectArmed()
	p.send(map[string]any{"op": "extensions", "extensions": []any{hung}})
	p.holdSends()
	p.hook("onAgentStop", map[string]any{})
	route.next("GET notes", "ask as the agent stops").reply(http.StatusOK, copilotNote(1, "msg_h", "one more thing"))
	p.expect("send")
	p.event("hook.start", "", map[string]any{"hookInvocationId": "h-1", "hookType": "agentStop"})
	p.quiet(500*time.Millisecond, "the extension is answering a hook")
	if len(gone) > 0 {
		t.Error("an extension was ended for a hook that the run's own was answering")
	}
	p.send(map[string]any{"op": "release-sends"})
	p.expect("hooked")
	select {
	case <-gone:
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("once its own hook was answered, the extension that holds the event still runs")
	}
}

// THE SCRIPT KNOWS EVERY RUN'S EXTENSION BY ITS NAME, in any box: one it did not know,
// left by another box over the same home, it would end as a person's.
//
// Mutation: name the launch's another way.
func TestTheHookWatchKnowsEveryRunsExtension(t *testing.T) {
	t.Parallel()
	var names []string
	for i := range 8 {
		names = append(names, path.Base(PathsFor(sandbox.NewFakeSandbox("box-"+strconv.Itoa(i))).CopilotExtension()))
	}
	var unknown []string
	playNode(t, &unknown, `import { readFileSync } from "node:fs"
const ours = new RegExp(/^const ours = \/(.*)\/$/m.exec(readFileSync("./copilot_hooks.mjs", "utf8"))[1])
console.log(JSON.stringify(process.argv.slice(1).filter((name) => !ours.test(name))))`, names...)
	if len(unknown) > 0 {
		t.Errorf("the watch takes the runs' own extensions %q for another's", unknown)
	}
}
