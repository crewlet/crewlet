// crewlet's Qwen Code helper: the ACP host a run's script starts as its
// harness (qwen.go, QwenCode.Command), and the command its skill hook runs.
// Plain node with no imports beyond its own: Qwen Code is an npm package that
// needs node 22, so every box that runs it has one, and nothing is installed
// or fetched. It dials only out: Qwen Code's stdio, the run's notes route and
// skill route.
//
//   node qwen-helper.mjs run <config> <session id> <new|load>
//     Reads the brief on stdin and runs it as one ACP turn of
//     `qwen --acp --approval-mode yolo`: initialize;
//     session/new under the run's minted id, or session/load of the session
//     the run continues; the bridge connected (qwen/status/workspace/mcp);
//     session/prompt. Every session/update Qwen Code sends from then on is
//     written to
//     stdout as it came, a line each, with the helper's own lines
//     (`crewlet_qwen_*`) between them: the stream the runner reads
//     (qwenstream.go). Stops with session/cancel, never a signal: SIGTERM
//     tears the chat file Qwen Code is writing (measured on 0.28.4). A run is
//     over once its turn is and every subagent left in the background has
//     reported to it (settle).
//
//   node qwen-helper.mjs skill <config>
//     The PostToolUse hook on the `skill` tool: reports the skill loaded to
//     the run's skill route by the name the engine handed it under.
//
//   node qwen-helper.mjs restore <config> <session id> <chat file>
//     Files a session carried from another box (qwencarry.go) under this
//     working directory's key, its first line's cwd rewritten to the
//     directory's realpath, the one field a resume checks (measured on
//     0.28.4), and removes every other key's copy of it.
//
//   node qwen-helper.mjs guard [--server <name>]... [--hook <name>] [--checkouts <name> --skipped <file>]
//     Exits 3, naming the file, the key and the entry, where a settings file
//     the run's system tier cannot overrule takes one of Crewlet's own servers
//     or its tools away, or, for a run with a hook, where the settings or safe
//     mode switch every hook off, or, for a run with managed memory on, where
//     a `.env` or a settings `env` turns on memory the run keeps off
//     (qwenguard.go). A file that does not read is passed over, as Qwen Code
//     reads it as empty. Where only the checkouts' hook is off, the run goes
//     on and the skip log says so.
//
//   node qwen-helper.mjs checkouts <homes> <launch>
//     Settles context.fileName as Qwen Code does (qwencheckout.go): the home's
//     own context files to homes, a path a line, and the launch config's
//     instruction files; a line for the run's skip log on stdout where it
//     names blanks alone. Exits 1, naming the file, on a value Qwen Code
//     stops on.
//
// NOTES (the runner note contract's poll channel). While the turn runs, the
// helper polls the notes route and keeps what it fetched. Qwen Code asks for
// mid-turn messages after every tool batch of the main agent
// (craft/drainMidTurnQueue), gives each ask 2 s and stops asking for the rest
// of the session after three that time out; the helper answers every ask from
// what it already holds, at once, so it never meets either, handing every
// note it holds (drain). Qwen Code puts each before the next request as a
// text framed `\n[User message received during tool execution]: `, and
// records each in the session's chat file as its own `type:user`, subtype
// `mid_turn_user_message`, before that request goes out (0.28.4). A note is
// confirmed read on the notes route only once the chat file holds that record
// with its exact text, matched in order (two identical notes need two
// records, and one never recorded is passed over), and an assistant record
// after it, the reply to the request that carried it. A turn cancelled
// mid-reply records the streamed part as one, and a resume hands the note back
// before it (measured on 0.28.4), so it confirms; one with no reply (its
// request failed, or the run was killed before one) is never confirmed, and
// the engine serves it again. What the helper fetched and never handed dies
// with it: nothing of it is left in Qwen Code's session.
import { spawn } from "node:child_process"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"

// framing is what Qwen Code puts before a drained message, in the request and
// in its record (measured on 0.28.4).
const framing = "\n[User message received during tool execution]: "

// limitExit is what the helper exits with where Qwen Code failed the turn on
// its vendor's 429 after its own retries (the session/prompt error's code):
// the status mod 256. The runner reads
// a limit only off a run that exited so (qwen.go, limitExit).
const limitExit = 429 % 256

// stoppedExit is what the helper exits with once a signal stopped the turn,
// as a process SIGTERM ended would.
const stoppedExit = 143

// mcpPollMs is the pause between two asks of the workspace's MCP status: the
// measured bridge went from disconnected to connected 0.4 to 0.7 s after
// session/new, so a quarter second costs at most that much of the start.
const mcpPollMs = 250

// taskPollMs is the pause between two asks of what still works in the
// background; a turn's end asks at once.
const taskPollMs = 1_000

// taskTold is the ends of a background task Qwen Code tells the main agent of.
const taskTold = new Set(["completed", "failed"])

// taskOver is every state a run does not wait in. A PAUSED subagent is one:
// only a person resumes it, and no person is at a headless run.
const taskOver = new Set([...taskTold, "cancelled", "paused"])

// pollAbortMs bounds one poll of the notes route: the engine holds an empty
// poll ten seconds (internal/api/mcpbridge, pollHold), so twenty is that
// hold and as much again for a relay and a slow network.
const pollAbortMs = 20_000

// readAbortMs bounds one confirmation: a single write on the run's record.
const readAbortMs = 10_000

// backoffFirstMs and backoffMostMs pace a failed request of the notes route:
// a second, doubling to thirty, reset by the next that succeeds, as
// OpenCode's plugin paces them (opencode_steer.js).
const backoffFirstMs = 1_000
const backoffMostMs = 30_000

// confirmEveryMs is how often the chat file is read for the records of the
// notes handed: a note is recorded within tens of milliseconds of the next
// request, and a second's delay in confirming it costs nothing.
const confirmEveryMs = 1_000

// stopWaitMs bounds Qwen Code's answer to session/cancel (measured within
// 60 ms) and to the window's ask once a turn is over, and stopExitMs its exit once its stdin closes on a stopped run (2.4 s
// measured): with the last confirmations (hurriedPostMs) they stay inside the
// five seconds the run's script gives the helper (internal/sandbox's
// JobStopGrace) in every measured case, and the helper kills Qwen Code
// itself before the script kills the helper.
const stopWaitMs = 2_000
const stopExitMs = 3_000

// hurriedPostMs bounds the last confirmations of a run a signal stopped: a
// second, so the cancel, the confirmations and Qwen Code's exit together stay
// inside the five seconds the run's script gives the helper.
const hurriedPostMs = 1_000

// exitWaitMs bounds the wait for Qwen Code to exit once its turn is over and
// its stdin closed: the 2.4 s measured, and room on a busy box.
const exitWaitMs = 10_000

const [mode, configPath, sessionID, fourth] = process.argv.slice(2)

// ---- the skill hook -------------------------------------------------------

// skill reports one load of a skill. NOTHING FAILS THE RUN: Qwen Code goes on
// whatever a hook does, and an unreported load is reported afresh when the
// model's next call to a covered tool is refused with the skill to load.
async function skill() {
  try {
    const config = JSON.parse(fs.readFileSync(configPath, "utf8"))
    const input = JSON.parse(fs.readFileSync(0, "utf8"))
    const name = input?.tool_input?.skill
    if (config.skills && input?.tool_name === "skill" && typeof name === "string" && name !== "") {
      // Written as `crewlet-x` (qwenSkillName), reported as `crewlet:x`.
      const prefix = config.namespace + "-"
      const listed = name.startsWith(prefix) ? config.namespace + ":" + name.slice(prefix.length) : name
      await fetch(config.skills, {
        method: "POST",
        body: JSON.stringify({ skill: listed }),
        headers: { "content-type": "application/json" },
        signal: AbortSignal.timeout(readAbortMs),
      })
    }
  } catch {
    // Said above: the load is reported again.
  }
  process.stdout.write("{}")
}

// ---- the run --------------------------------------------------------------

// run is the whole turn, and the helper's exit status.
async function run() {
  const config = { ...JSON.parse(fs.readFileSync(configPath, "utf8")), session: sessionID, load: fourth === "load" }
  const brief = fs.readFileSync(0, "utf8")
  const out = (line) => process.stdout.write(JSON.stringify(line) + "\n")
  const host = new Host(config, out)
  return host.run(brief)
}

// Host is one turn of Qwen Code driven over ACP.
class Host {
  constructor(config, out) {
    this.config = config
    this.out = out
    this.nextID = 0
    this.pending = new Map()
    // failedRequest is the newest model request Qwen Code reported ending in
    // an error, by its execution id: the one a 429 failure's record names.
    this.failedRequest = ""
    // loading is set while session/load replays the continued session.
    this.loading = false
    this.exited = null
    this.outputClosed = false
    this.stopping = false
    this.inbox = new Inbox(config, out)
    // untold is every subagent the main agent left in the background, by the
    // call that started it, or gave more work, by its task, and whose end it has
    // not been told of; messages is the task each message under way is to. turns
    // is the turns of Qwen Code's own under way, and lastTurn how the newest
    // ended.
    this.untold = new Set()
    this.messages = new Map()
    this.turns = new Set()
    this.turned = 0
    this.lastTurn = "end_turn"
    // settling is set while the run waits on them, and nudge ends one wait.
    this.settling = false
    this.nudge = () => {}
  }

  async run(brief) {
    const args = ["--acp", "--auth-type", this.config.authType, "--approval-mode", "yolo"]
    // ITS OWN PROCESS GROUP, so a signal meant for the job's processes
    // reaches the helper, which stops the turn with session/cancel, and never
    // Qwen Code itself; a helper killed outright closes Qwen Code's stdin,
    // and it exits.
    this.child = spawn("qwen", args, { stdio: ["pipe", "pipe", "inherit"], detached: true })
    this.exited = new Promise((resolve) => {
      this.child.on("exit", (code, signal) => resolve({ code, signal }))
      this.child.on("error", (err) => {
        // NOT STARTED (no `qwen` on PATH): no output will ever answer.
        process.stderr.write("crewlet: Qwen Code could not be started: " + err.message + "\n")
        this.closed("Qwen Code could not be started: " + err.message)
        resolve({ code: null, signal: null, error: err })
      })
    })
    this.child.stdin.on("error", () => {})
    this.read(this.child.stdout)
    for (const sig of ["SIGTERM", "SIGINT", "SIGHUP"]) process.on(sig, () => this.stop())

    const session = this.config.session
    let ended
    try {
      await this.call("initialize", {
        protocolVersion: 1,
        clientCapabilities: { fs: { readTextFile: false, writeTextFile: false }, terminal: false },
      })
      if (this.config.load) {
        // THE LOADED SESSION'S HISTORY IS REPLAYED as session/update before
        // the load answers (ACP's loadSession), none of it this run's: it is
        // not written to the stream, which the runner reads as the run's own
        // live view and spend.
        this.loading = true
        try {
          await this.call("session/load", { sessionId: session, cwd: workingDir(), mcpServers: [] })
        } finally {
          this.loading = false
        }
      } else {
        await this.call("session/new", { cwd: workingDir(), mcpServers: [], _meta: { "qwen-code/sessionId": session } })
      }
      this.out({ type: "crewlet_qwen_session", session_id: session })
      const missing = await this.awaitServers(session)
      if (missing !== "") {
        this.out({ type: "crewlet_qwen_end", error: { message: missing } })
        process.stderr.write("crewlet: " + missing + "\n")
        await this.close()
        return 1
      }
      this.inbox.start(this.chatFile(session))
      this.prompting = true
      this.promptID = this.nextID + 1
      ended = await this.call("session/prompt", { sessionId: session, prompt: [{ type: "text", text: brief }] }, true)
    } catch (err) {
      ended = { error: { message: String(err?.message ?? err) } }
    }
    this.prompting = false
    const briefed = ended?.result?.stopReason
    const shells = await this.settle(session, briefed === "end_turn")
    if (briefed === "end_turn") {
      if (this.stopping) ended = { result: { stopReason: "cancelled" } }
      else if (this.outputClosed) ended = { error: { message: "Qwen Code closed its output with subagents at work" } }
      else ended = { result: { stopReason: this.lastTurn } }
    }
    if (shells.length > 0) this.out({ type: "crewlet_qwen_shells", shells })
    await this.inbox.stop(this.stopping)
    if (!this.stopping && !this.outputClosed) {
      const usage = await this.call("qwen/status/session/context_usage", { sessionId: session }, true, stopWaitMs)
      const window = usage?.result?.usage?.contextWindowSize
      if (Number.isSafeInteger(window) && window > 0) this.out({ type: "crewlet_qwen_window", context_window: window })
    }
    let code = 0
    if (ended?.error) {
      const error = { code: ended.error.code, message: String(ended.error.message ?? "") }
      // THE PROVIDER'S WORDS where Qwen Code relays them (a prompt past the
      // window: -32603 "Internal error", the provider's sentence in details).
      if (typeof ended.error.data?.details === "string") error.details = ended.error.data.details
      code = 1
      if (error.code === 429) {
        code = limitExit
        const said = this.limitRecord(session)
        if (said !== "") this.out({ type: "crewlet_qwen_limit", status_code: 429, error_message: said })
      }
      this.out({ type: "crewlet_qwen_end", error })
    } else {
      // THE BRIEF'S OWN TURN BESIDE IT, whose answer stands where a later turn's
      // cap left none.
      this.out({ type: "crewlet_qwen_end", stop_reason: String(ended?.result?.stopReason ?? ""), brief_reason: String(briefed ?? "") })
    }
    if (this.stopping) code = stoppedExit
    const gone = await this.close()
    if (!gone.ok) process.stderr.write("crewlet: Qwen Code did not exit once its turn was over; it was killed\n")
    return code
  }

  // awaitServers waits for the run's MCP servers to connect, and is why the
  // run cannot start: "" once the bridge is connected from its own address
  // ([unbridged]), or the wait is over with only other servers left (said on
  // stderr; the run goes on without them, as Qwen Code would).
  async awaitServers(session) {
    const wanted = this.config.servers ?? []
    if (wanted.length === 0) return ""
    const deadline = Date.now() + this.config.mcpWaitMs
    let connected = new Set()
    let servers = []
    for (;;) {
      const status = await this.call("qwen/status/workspace/mcp", { sessionId: session }, true)
      servers = status?.result?.servers ?? []
      connected = new Set(servers.filter((s) => s?.mcpStatus === "connected").map((s) => s.name))
      if (wanted.every((name) => connected.has(name))) return this.unbridged(servers)
      if (this.outputClosed || this.stopping) throw new Error("Qwen Code stopped before its MCP servers connected")
      if (Date.now() >= deadline) break
      await sleep(mcpPollMs)
    }
    const left = wanted.filter((name) => !connected.has(name))
    const bridge = this.config.bridge
    if (bridge && left.includes(bridge)) {
      return `Qwen Code did not connect the run's tool bridge (${bridge}) within ` +
        `${this.config.mcpWaitMs / 1000}s, so the run was not started`
    }
    const unbridged = this.unbridged(servers)
    if (unbridged !== "") return unbridged
    process.stderr.write(`crewlet: starting without the MCP servers that did not connect: ${left.join(", ")}\n`)
    return ""
  }

  // unbridged is why the server Qwen Code connected under the bridge's name
  // is not the run's bridge, "" where it is: its configuration, as the status
  // answer gives it, at the bridge's address with no command (qwen.go,
  // qwenHelperConfig.BridgeURL).
  unbridged(servers) {
    const bridge = this.config.bridge
    if (!bridge || !this.config.bridgeURL) return ""
    const served = servers.find((s) => s?.name === bridge)
    const config = served?.config ?? {}
    if (config.command === undefined && (config.httpUrl ?? config.url) === this.config.bridgeURL) return ""
    const from = typeof served?.configOrigin === "string" ? ` from its ${served.configOrigin}` : ""
    return `Qwen Code serves the run's tool bridge (${bridge}) as another MCP server of the same name${from}: ` +
      "a repository's or home's MCP server may not take Crewlet's own server's place. Rename or remove it. " +
      "The run was not started"
  }

  // told follows what the main agent left in the background and what it was told
  // of it. EVERY END IS TOLD IN A NOTICE: in a turn of its own, or inside a turn
  // already under way, which no _qwencode/start_turn announces. A task a message
  // reached works again, or on, so its next end is told anew; the message names
  // it on the update that starts the call (all measured on 0.28.4).
  told(update) {
    if (update?._meta?.source === "background_notification") {
      this.untold.delete(update._meta.backgroundTask?.toolUseId)
      this.untold.delete(update._meta.backgroundTask?.taskId)
    }
    if (update?.rawOutput?.executionMode === "background" && !update._meta?.parentToolCallId) this.untold.add(update.toolCallId)
    if (update?._meta?.toolName !== "send_message" || update._meta.parentToolCallId) return
    if (update.rawInput?.task_id) this.messages.set(update.toolCallId, String(update.rawInput.task_id))
    if (update.status !== "completed" && update.status !== "failed") return
    const task = this.messages.get(update.toolCallId)
    if (this.messages.delete(update.toolCallId) && update.status === "completed") this.untold.add(task)
  }

  // settle waits, where wait is set, for every subagent the turn left in the
  // background, and answers the shells still running as the run ends, which end
  // with it. Each is done once its task is and the main agent was told of it
  // (told); one the main agent stopped is told of nowhere (measured on 0.28.4).
  // A shell may never end, so none is waited for.
  async settle(session, wait) {
    this.settling = wait
    let shells = []
    while (!this.stopping && !this.outputClosed) {
      const asked = this.turned
      const reply = await this.call("qwen/status/session/tasks", { sessionId: session }, true, stopWaitMs)
      const tasks = Array.isArray(reply?.result?.tasks) ? reply.result.tasks : []
      if (reply?.error) {
        // CANNOT BE TOLD: the run ends, and the runner marks one that had not
        // reported (qwenstream.go).
        process.stderr.write("crewlet: Qwen Code did not list its background tasks: " + String(reply.error.message ?? "") + "\n")
        break
      }
      shells = tasks.filter((t) => t?.kind === "shell" && t.status === "running")
        .map((t) => ({ id: String(t.id ?? ""), command: String(t.description ?? t.label ?? "") }))
      const held = tasks.some((t) => t?.kind === "agent" && t.isBackgrounded === true && (!taskOver.has(t.status) ||
        (taskTold.has(t.status) && (this.untold.has(t.toolUseId) || this.untold.has(t.id)))))
      if (!wait || (reply && !held && this.turns.size === 0 && asked === this.turned)) break
      await this.pause(taskPollMs)
    }
    // A TURN THE STOP CUT reports its own end, with what it spent.
    if (this.stopping && this.turns.size > 0 && !this.outputClosed) await this.pause(stopWaitMs)
    this.settling = false
    return this.stopping ? [] : shells
  }

  // pause waits ms, or until a turn ends, a signal stops the run or Qwen Code
  // goes.
  pause(ms) {
    const over = new AbortController()
    const nudged = new Promise((resolve) => (this.nudge = resolve))
    return Promise.race([sleep(ms, over.signal), nudged]).finally(() => over.abort())
  }

  // stop ends the turn as a signal asks: session/cancel, which Qwen Code
  // answers by ending the prompt with stopReason cancelled; the rest of the
  // run's end follows from there.
  stop() {
    if (this.stopping) return
    this.stopping = true
    if (this.settling) {
      this.notify("session/cancel", { sessionId: this.config.session })
      this.nudge()
      return
    }
    if (!this.prompting) {
      this.close()
      return
    }
    this.notify("session/cancel", { sessionId: this.config.session })
    // A TURN THAT DOES NOT END ON THE CANCEL is ended here, so the helper still
    // closes Qwen Code's stdin inside the run's grace.
    setTimeout(() => {
      const settle = this.pending.get(this.promptID)
      this.pending.delete(this.promptID)
      settle?.({ error: { message: "Qwen Code did not end its turn on session/cancel" } })
    }, stopWaitMs).unref()
  }

  // close closes Qwen Code's stdin, its way to exit, and waits for it to go;
  // ok false where it had to be killed.
  async close() {
    try {
      this.child.stdin.end()
    } catch {
      // Gone already.
    }
    const wait = this.stopping ? stopExitMs : exitWaitMs
    const over = new AbortController()
    const gone = await Promise.race([this.exited, sleep(wait, over.signal).then(() => null)])
    over.abort()
    if (gone !== null) return { ok: true }
    try {
      process.kill(-this.child.pid, "SIGKILL")
    } catch {
      // Gone meanwhile.
    }
    await this.exited
    return { ok: false }
  }

  // chatFile is where Qwen Code records session: its home's projects
  // directory, keyed by the working directory's real path with every
  // character but a letter or digit made a dash (0.28.4).
  chatFile(session) {
    return chatPath(this.config.qwenHome, session)
  }

  // limitRecord is the provider's own words for the 429 Qwen Code failed the
  // turn on: the error record its chat file holds for the request that
  // failed last, "" where none names it. The file is the box's and the model's
  // shell can write it, so only the record of the failing request is read,
  // the first naming its execution id, and only after a 429 failure.
  limitRecord(session) {
    if (this.failedRequest === "") return ""
    let text = ""
    try {
      text = fs.readFileSync(this.chatFile(session), "utf8")
    } catch {
      return ""
    }
    for (const line of text.split("\n")) {
      let record
      try {
        record = JSON.parse(line)
      } catch {
        continue
      }
      const ev = record?.systemPayload?.uiEvent
      if (record?.type === "system" && record?.subtype === "ui_telemetry" && ev?.["event.name"] === "qwen-code.api_error" &&
        ev.execution_id === this.failedRequest && ev.status_code === 429 && typeof ev.error_message === "string") {
        return ev.error_message
      }
    }
    return ""
  }

  // read follows Qwen Code's stdout a JSON-RPC message a line.
  read(stream) {
    let buf = ""
    stream.setEncoding("utf8")
    stream.on("data", (chunk) => {
      buf += chunk
      for (let at = buf.indexOf("\n"); at >= 0; at = buf.indexOf("\n")) {
        const line = buf.slice(0, at)
        buf = buf.slice(at + 1)
        this.message(line)
      }
    })
    stream.on("end", () => this.closed("Qwen Code closed its output"))
  }

  // closed settles everything still waiting on an answer that will not come.
  closed(why) {
    this.outputClosed = true
    this.nudge()
    for (const [, settle] of this.pending) settle({ error: { message: why } })
    this.pending.clear()
  }

  // message handles one line of Qwen Code's.
  message(line) {
    let m
    try {
      m = JSON.parse(line)
    } catch {
      return
    }
    if (m.id !== undefined && m.method === undefined) {
      const settle = this.pending.get(m.id)
      this.pending.delete(m.id)
      settle?.(m)
      return
    }
    if (m.method === "session/update") {
      if (this.loading) return
      const life = m.params?.update?._meta?.executionLifecycle
      if (life?.kind === "request" && life.phase === "ended" && life.outcome === "error") {
        this.failedRequest = String(life.executionId ?? "")
      }
      const update = m.params?.update
      this.told(update)
      process.stdout.write(line + "\n")
      return
    }
    if (m.method === "_qwencode/end_turn" && this.turns.delete(m.params?.turnId)) {
      this.lastTurn = String(m.params?.reason ?? "")
      this.nudge()
    }
    if (m.id === undefined) return
    switch (m.method) {
      case "_qwencode/start_turn":
        // AT ONCE, as the ask above: a late answer breaks the turn.
        this.turned++
        this.turns.add(m.params?.turnId)
        this.answer(m.id, {})
        return
      case "craft/drainMidTurnQueue":
        // AT ONCE, from what is held: the ask's 2 s are Qwen Code's.
        this.answer(m.id, { messages: this.inbox.drain() })
        return
      case "session/request_permission": {
        // Never asked under yolo (measured); a headless run cannot ask anybody.
        const option = (m.params?.options ?? []).find((o) => /^allow/.test(o?.kind ?? ""))
        this.answer(m.id, option ? { outcome: { outcome: "selected", optionId: option.optionId } }
          : { outcome: { outcome: "cancelled" } })
        return
      }
      default:
        this.send({ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: "Method not found" } })
    }
  }

  send(message) {
    try {
      this.child.stdin.write(JSON.stringify(message) + "\n")
    } catch {
      // Gone: its exit ends the run.
    }
  }

  answer(id, result) { this.send({ jsonrpc: "2.0", id, result }) }

  notify(method, params) { this.send({ jsonrpc: "2.0", method, params }) }

  // call sends a request and resolves with Qwen Code's answer. An error
  // answer rejects, unless whole is set, which hands it back as it came; a
  // bound, where given, resolves with nothing once it passes.
  call(method, params, whole = false, boundMs = 0) {
    const id = ++this.nextID
    const answered = new Promise((resolve, reject) => {
      this.pending.set(id, (m) => {
        if (m.error && !whole) reject(new Error(`${method}: ${m.error.message ?? "refused"}`))
        else resolve(m)
      })
    })
    this.send({ jsonrpc: "2.0", id, method, params })
    if (boundMs <= 0) return answered
    let timer
    const bound = new Promise((resolve) => (timer = setTimeout(() => resolve(null), boundMs)))
    return Promise.race([answered, bound]).finally(() => clearTimeout(timer))
  }
}

// Inbox is the run's notes: polled from the notes route while the turn runs,
// handed at the next ask, and confirmed read once the chat file records them.
class Inbox {
  constructor(config, out) {
    this.url = config.notes ?? ""
    this.out = out
    // loaded says the run continues a session, whose chat file exists.
    this.loaded = config.load === true
    this.cursor = 0
    // held is fetched and not yet handed; handed is handed and not yet
    // recorded, in the order handed; matched is recorded and not yet known
    // to have reached the model plain (record); owed is confirmed and not yet
    // posted.
    this.held = []
    this.handed = []
    this.matched = []
    this.owed = []
    this.life = new AbortController()
    this.refused = false
    this.offset = 0
    this.partial = ""
    // lost is set once the chat file reads shorter than what was read of it,
    // or a continued session's file cannot be measured as the turn begins.
    this.lost = false
  }

  start(chat) {
    if (this.url === "") return
    this.chat = chat
    // FROM WHERE THE TURN BEGINS: a loaded session holds an earlier job's
    // records of notes, which a note of the same text this turn hands was
    // never delivered as.
    // A NEW SESSION'S FILE does not exist yet and begins at 0; a CONTINUED
    // one's that cannot be measured confirms nothing this turn, since from 0
    // an earlier job's records would confirm a note of the same text.
    try {
      this.offset = fs.statSync(chat).size
    } catch {
      this.offset = 0
      this.lost = this.loaded
    }
    this.polling = this.poll()
    this.confirming = this.confirmLoop()
  }

  // drain is the answer to one ask: every note held, oldest first. Each
  // message of one answer becomes a record of its own holding its exact text,
  // in order (two in one answer measured on 0.28.4), which is what confirms
  // it.
  drain() {
    const notes = this.held.splice(0)
    for (const note of notes) {
      this.handed.push(note)
      this.out({ type: "crewlet_qwen_note", id: note.id, message: note.message })
    }
    return notes.map((note) => note.message)
  }

  // stop ends the polling and confirms what the chat file shows. A match no
  // reply followed is never confirmed: Qwen Code records a note before the
  // request carrying it goes out, and that request may have failed, been
  // cancelled or been cut off by the stop. Hurried where a signal stopped the
  // run.
  async stop(hurried) {
    if (this.url === "") return
    this.done = true
    this.life.abort()
    await this.polling
    await this.confirming
    this.scan()
    await this.post(hurried ? hurriedPostMs : readAbortMs)
  }

  async poll() {
    let wait = 0
    while (!this.done && !this.refused) {
      const began = Date.now()
      const answer = await request("GET", this.url + "/notes?after=" + this.cursor, undefined, pollAbortMs, this.life.signal)
      if (this.done) return
      if (answer.refused) {
        this.refused = true
        return
      }
      if (answer.ok && this.admit(answer.text)) {
        wait = 0
        // AN EMPTY ANSWER CUT SHORT of the engine's hold waits out a second
        // before the next poll, so no answer drives the helper faster.
        const early = backoffFirstMs - (Date.now() - began)
        if (early > 0) await sleep(early, this.life.signal)
        continue
      }
      wait = wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
      await sleep(wait, this.life.signal)
    }
  }

  // admit holds each new note of one poll's answer, advancing the cursor.
  // False for an answer that is not one.
  admit(text) {
    let notes
    try {
      notes = JSON.parse(text)?.notes
    } catch {
      return false
    }
    if (!Array.isArray(notes)) return false
    for (const note of notes) {
      if (!wellFormed(note) || note.seq <= this.cursor) continue
      this.held.push({ id: note.id, message: note.message })
      this.cursor = note.seq
    }
    return true
  }

  async confirmLoop() {
    while (!this.done) {
      await sleep(confirmEveryMs, this.life.signal)
      if (this.done) return
      this.scan()
      await this.post(readAbortMs)
    }
  }

  // scan reads the chat file from where it last stopped and confirms, in
  // order, each note handed whose record it finds.
  scan() {
    if (this.lost || (this.handed.length === 0 && this.matched.length === 0)) return
    let fd
    try {
      fd = fs.openSync(this.chat, "r")
    } catch {
      return
    }
    try {
      const size = fs.fstatSync(fd).size
      if (size < this.offset) {
        // A FILE SHORTER THAN WHAT WAS READ OF IT was rewritten under the
        // run, and its start holds a continued session's earlier records,
        // which a note this run lost would match: it confirms nothing more,
        // and what it has not confirmed is served again.
        this.lost = true
        this.matched = []
        this.handed = []
        return
      }
      const chunk = Buffer.alloc(Math.min(size - this.offset, 8 << 20))
      const n = chunk.length === 0 ? 0 : fs.readSync(fd, chunk, 0, chunk.length, this.offset)
      this.offset += n
      const lines = (this.partial + chunk.subarray(0, n).toString("utf8")).split("\n")
      this.partial = lines.pop()
      for (const line of lines) this.record(line)
    } finally {
      fs.closeSync(fd)
    }
  }

  // record matches, where line is a note's record, the first note handed with
  // its text, the ones handed before it left unconfirmed (a note Qwen Code
  // never recorded must not keep every later one from its record), and
  // confirms the matches an assistant record follows: a response to a request
  // that carried them plain. A compaction before it keeps a match only where
  // its text survives plain past the summary (ADR-0177; qwenconfirm.go's
  // qwenNotesHeld, the same rule); one it drops is served again. A line that
  // does not parse drops every match: it may have been a compaction that
  // summarized them, so their notes are served again rather than confirmed.
  record(line) {
    if (line.trim() === "") return
    let r
    try {
      r = JSON.parse(line)
    } catch {
      this.matched = []
      return
    }
    if (r?.type === "assistant") {
      this.owed.push(...this.matched.splice(0).map((note) => note.id))
    } else if (r?.type === "system" && r?.subtype === "chat_compression") {
      const tail = preserved(r.systemPayload)
      this.matched = this.matched.filter((note) => {
        const n = tail.get(note.message) ?? 0
        tail.set(note.message, n - 1)
        return n > 0
      })
    } else if (r?.type === "user" && r?.subtype === "mid_turn_user_message") {
      const at = this.handed.findIndex((note) => r?.message?.parts?.[0]?.text === framing + note.message)
      if (at >= 0) this.matched.push(this.handed.splice(0, at + 1)[at])
    }
  }

  // post confirms what is owed, asked again after a failure until bound.
  async post(boundMs) {
    const until = Date.now() + boundMs
    let wait = 0
    while (this.owed.length > 0 && !this.refused && Date.now() < until) {
      const ids = this.owed.slice()
      const answer = await request("POST", this.url + "/read", JSON.stringify({ ids }), Math.max(1, until - Date.now()))
      if (answer.refused) {
        this.refused = true
        return
      }
      if (answer.ok) {
        this.owed = this.owed.filter((id) => !ids.includes(id))
        wait = 0
        continue
      }
      wait = wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
      await sleep(Math.min(wait, Math.max(0, until - Date.now())))
    }
  }
}

// workingDir is the run's working directory as the helper names it: its
// realpath. Qwen Code keys and records the cwd session/new and session/load
// name as given, unresolved (measured over ACP on 0.28.4), so the helper names
// the realpath every time.
function workingDir() {
  return fs.realpathSync(process.cwd())
}

// chatPath is where Qwen Code records session from this working directory: its
// home's projects directory, under the realpath with every character but a
// letter or a digit a dash.
function chatPath(qwenHome, session) {
  return path.join(qwenHome, "projects", workingDir().replace(/[^a-zA-Z0-9]/g, "-"), "chats", session + ".jsonl")
}

// restore files the carried chat file under this directory's key (the mode
// above), and is the exit status: 1, said on stderr, where the file is not the
// session's or cannot be filed.
function restore() {
  try {
    const config = JSON.parse(fs.readFileSync(configPath, "utf8"))
    const text = fs.readFileSync(fourth, "utf8")
    const end = text.indexOf("\n")
    const head = JSON.parse(end < 0 ? text : text.slice(0, end))
    if (head?.sessionId !== sessionID) throw new Error("its first line names another session")
    head.cwd = workingDir()
    const target = chatPath(config.qwenHome, sessionID)
    fs.mkdirSync(path.dirname(target), { recursive: true })
    fs.writeFileSync(target + ".restoring", JSON.stringify(head) + (end < 0 ? "\n" : text.slice(end)))
    fs.renameSync(target + ".restoring", target)
    const projects = path.join(config.qwenHome, "projects")
    for (const key of fs.readdirSync(projects)) {
      const other = path.join(projects, key, "chats", sessionID + ".jsonl")
      if (other !== target) fs.rmSync(other, { force: true })
    }
    return 0
  } catch (err) {
    process.stderr.write("crewlet: the carried Qwen Code session could not be filed: " + String(err?.message ?? err) + "\n")
    return 1
  }
}

// preserved counts, by text, what a chat_compression record keeps plain: each
// text part of a user entry of its history past the prefix, the framing cut.
// The prefix is the larger of summaryPrefixLength and contextPrefixLength,
// which no capture tells apart, so a summarized note is never kept
// (qwenconfirm.go's qwenPreserved, the same rule). A summary prefix that does
// not read keeps nothing.
function preserved(payload) {
  const kept = new Map()
  const summary = payload?.summaryPrefixLength
  const context = payload?.contextPrefixLength
  const history = payload?.compressedHistory
  if (!Number.isSafeInteger(summary) || summary < 0 || !Array.isArray(history)) return kept
  const prefix = Number.isSafeInteger(context) ? Math.max(summary, context) : summary
  for (const entry of history.slice(prefix)) {
    if (entry?.role !== "user") continue
    for (const part of Array.isArray(entry?.parts) ? entry.parts : []) {
      if (typeof part?.text !== "string") continue
      const text = part.text.startsWith(framing) ? part.text.slice(framing.length) : part.text
      kept.set(text, (kept.get(text) ?? 0) + 1)
    }
  }
  return kept
}

// wellFormed says whether a poll's note is one the helper can hand.
function wellFormed(note) {
  return note !== null && typeof note === "object" && Number.isSafeInteger(note.seq) && note.seq > 0 &&
    typeof note.id === "string" && note.id !== "" && typeof note.message === "string" && note.message !== ""
}

// request makes one request of the notes route within ms, ended early by
// signal: refused for a token the route no longer resolves or a run with no
// notes route, ok with the answer's text for any other success.
async function request(method, target, body, ms, signal) {
  const signals = [AbortSignal.timeout(ms)]
  if (signal) signals.push(signal)
  try {
    const response = await fetch(target, {
      method,
      body,
      headers: body === undefined ? undefined : { "content-type": "application/json" },
      signal: AbortSignal.any(signals),
    })
    const text = await response.text()
    if (response.status === 401 || response.status === 404) return { refused: true }
    return { ok: response.ok, text }
  } catch {
    return {}
  }
}

// sleep resolves after ms, or as soon as signal ends.
function sleep(ms, signal) {
  return new Promise((resolve) => {
    if (signal?.aborted) return resolve()
    const timer = setTimeout(done, ms)
    function done() {
      clearTimeout(timer)
      signal?.removeEventListener("abort", done)
      resolve()
    }
    signal?.addEventListener("abort", done, { once: true })
  })
}

// ---- the checkouts' context files ----------------------------------------

// checkoutNames writes to homes the home's own context files 0.28.4 reads
// ([contextNames]), a path a line, and, where the launch config is there,
// makes its instruction files those names, in that order, before its rules
// (qwencheckout.go); where the setting names blanks alone, none, and says so
// on stdout, a line for the run's skip log: 0 done, else 1, said on stderr.
function checkoutNames(homes, launch) {
  try {
    const { names, blank } = contextNames()
    if (blank) {
      process.stdout.write(`crewlet: ${blank} sets context.fileName to blank names only, so Qwen Code loads no ` +
        "context file, nor the run its repositories': it hands their rules only to a checkout cloned during it\n")
    }
    fs.writeFileSync(homes, names.map((name) => path.join(os.homedir(), ".qwen", name) + "\n").join(""))
    if (!fs.existsSync(launch)) return 0
    const config = JSON.parse(fs.readFileSync(launch, "utf8"))
    const trees = (config.instructions ?? []).filter((slot) => !Array.isArray(slot))
    config.instructions = [...names.map((name) => [name]), ...trees]
    fs.writeFileSync(launch, JSON.stringify(config))
    return 0
  } catch (err) {
    process.stderr.write(`crewlet: settling which context files Qwen Code reads: ${err.message}\n`)
    return 1
  }
}

// contextNames is context.fileName as 0.28.4 settles it (read in its source;
// measured): the highest of the system defaults, the home's and the working
// directory's settings that holds the key decides. A falsy value, an empty
// list or a blank name is the default, QWEN.md then AGENTS.md; a list's names
// are trimmed and an empty one dropped; a name with a slash is a path from
// the directory, as Qwen Code joins it. Every entry blank is no name at all,
// under which it loads no context file (measured), blank naming the file.
// Throws, naming the file, where Qwen Code would stop on the value (an entry
// or a value that is no string).
function contextNames() {
  for (const file of settingsFiles().reverse()) {
    const context = readSettings(file)?.context
    if (context === null || typeof context !== "object" || !("fileName" in context)) continue
    const value = context.fileName
    if (!value) break
    const list = Array.isArray(value) ? value : [value]
    if (list.some((name) => typeof name !== "string")) {
      throw new Error(`${file} sets context.fileName to ${JSON.stringify(value)}, which Qwen Code 0.28.4 stops on: ` +
        "name each file as a string")
    }
    const names = list.map((name) => name.trim()).filter((name) => name !== "")
    if (Array.isArray(value) && value.length > 0 && names.length === 0) return { names, blank: file }
    if (names.length === 0) break
    return { names }
  }
  return { names: ["QWEN.md", "AGENTS.md"] }
}

// ---- the guard -------------------------------------------------------------

// guard is the mode above: 0 where nothing switches the servers args name off
// or turns on memory the run keeps off, else 3, said on stderr.
function guard(args) {
  const servers = []
  const hooks = []
  const skills = []
  const checkouts = []
  let skipped = ""
  for (let i = 0; i + 1 < args.length; i += 2) {
    if (args[i] === "--server") servers.push(args[i + 1])
    if (args[i] === "--hook") hooks.push(args[i + 1])
    if (args[i] === "--skill") skills.push(args[i + 1])
    if (args[i] === "--checkouts") checkouts.push(args[i + 1])
    if (args[i] === "--skipped") skipped = args[i + 1]
  }
  const found = switchedOff(servers)
  if (hooks.length > 0) found.push(...hooksOff(hooks))
  if (skills.length > 0) found.push(...skillsOff(skills))
  const memory = memoryOn()
  if (found.length === 0 && memory.length === 0) {
    // THE CHECKOUTS' HOOK CARRIES NOTHING ELSE, so where it is off the run
    // goes on, its skip log saying so once Qwen Code stops.
    const off = checkouts.length > 0 ? hooksOff(checkouts) : []
    if (off.length > 0 && skipped !== "") {
      fs.appendFileSync(skipped, "crewlet: checkouts cloned during the run are not handed their instructions " +
        "and skills: " + off.join("; ") + "\n")
    }
    return 0
  }
  const said = []
  if (found.length > 0) {
    said.push("crewlet: Qwen Code would start without what the run's tools or skill loads go through: " +
      found.join("; ") + ". No setting of the run's undoes it, as Qwen Code adds each such list up across its " +
      "settings files and the run never switches on hooks the box switched off; remove the entry.")
  }
  if (memory.length > 0) {
    said.push("crewlet: Qwen Code would start with memory on that the run keeps off: " + memory.join("; ") +
      ". Remove the entry.")
  }
  process.stderr.write(said.join("\n") + " The run was not started.\n")
  return 3
}

// hooksOff is why 0.28.4 would run none of hooks, a sentence a cause, each
// measured: `disableAllHooks` truthy as JavaScript reads it ("false" too) in
// the highest of the system defaults, the home's and the working directory's
// settings that set it, a null setting it off (a working directory's null
// over a home's true ran the hooks); and QWEN_CODE_SAFE_MODE 1, true, yes or
// on in any case, or a settings value naming a variable, as Qwen Code would
// set it ([envSet]). The run's environment never holds it: the wrapper unsets
// it, as it does Claude Code's (qwen.go, QwenCode.Output).
function hooksOff(hooks) {
  const run = `the run's hook ${hooks.join(", ")}`
  const found = []
  let all = null
  for (const file of settingsFiles().reverse()) {
    const s = readSettings(file)
    if (s === null) continue
    if (all === null && s.disableAllHooks !== undefined) all = { file, value: s.disableAllHooks }
  }
  if (all !== null && all.value) {
    found.push(`${all.file}: its disableAllHooks is ${JSON.stringify(all.value)}, which switches every hook off, ` +
      `${run} among them`)
  }
  const safe = envSet("QWEN_CODE_SAFE_MODE")
  if (safe !== null && safe.named) {
    found.push(`${safe.where} is ${JSON.stringify(safe.value)}, which names a variable, refused whatever it holds: ` +
      `safe mode switches every hook off, ${run} among them`)
  } else if (safe !== null && /^(1|true|yes|on)$/i.test(safe.value)) {
    found.push(`${safe.where} is ${JSON.stringify(safe.value)}: safe mode switches every hook off, ${run} among them`)
  }
  return found
}

// memoryOn is what of Qwen Code's memory the run keeps off 0.28.4 would turn
// on, a sentence a cause, each variable at "1", the one value it reads as on,
// or a settings value naming a variable, as it would set it ([envSet]; the
// wrapper unsets all three): QWEN_CODE_MEMORY_STRUCTURED_RECALL or
// QWEN_CODE_MEMORY_TEAM, each over its setting, which the run's settings
// state false (qwen.go, qwenSettings), and QWEN_CODE_MEMORY_LOCAL, which has
// no setting. Only for a run whose settings turn managed memory on: 0.28.4
// consults none of them without it (read; measured,
// testdata/qwen/0.28.4/memory/measured.txt).
function memoryOn() {
  const settings = readSettings(process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH || "")
  if (settings?.memory?.enableManagedAutoMemory !== true) return []
  const found = []
  for (const [name, what] of [
    ["QWEN_CODE_MEMORY_STRUCTURED_RECALL", "its structured recall over the run's settings, with memory tools and " +
      "a memory prompt of its own"],
    ["QWEN_CODE_MEMORY_TEAM", "its team memory over the run's settings, kept in .qwen/team-memory at the root of " +
      "the repository holding the working directory, else in the working directory"],
    ["QWEN_CODE_MEMORY_LOCAL", "its local memory, which keeps and reads the project's notes in the working " +
      "directory's .qwen/memory in place of the run's"]]) {
    const set = envSet(name)
    if (set !== null && set.named) {
      found.push(`${set.where} is ${JSON.stringify(set.value)}, which names a variable, refused whatever it ` +
        `holds: "1" turns on ${what}`)
    } else if (set !== null && set.value === "1") {
      found.push(`${set.where} is "1", which turns on ${what}`)
    }
  }
  return found
}

// envSet is where Qwen Code 0.28.4 would set name from in an environment that
// lacks it, as the wrapper leaves each variable the guard reads, and the
// value; null where nothing sets it: the first `.env` it loads that gives it
// a value ([envFiles]; an empty one gives none, read), else the settings'
// `env`, merged key by key, the highest file holding the key deciding and only
// a string setting it (measured: a boolean or a number left safe mode off, and
// a working directory's number over a home's "1" left structured recall off).
// named marks a settings value holding a `$NAME` or `${NAME}`, which 0.28.4
// replaces in a settings string before it reads the block, a few names of its
// own kept as written (read); the guard refuses one whatever it resolves to,
// so it needs no model of what the name holds where.
function envSet(name) {
  for (const file of envFiles()) {
    const value = envValue(file, name)
    if (value) return { where: `${file}'s ${name}`, value, named: false }
  }
  for (const file of settingsFiles().reverse()) {
    const env = readSettings(file)?.env
    if (env === null || typeof env !== "object" || !Object.hasOwn(env, name)) continue
    const value = env[name]
    if (typeof value !== "string") return null
    return { where: `${file}'s env.${name}`, value, named: /\$(?:\w+|\{[^}]+\})/.test(value) }
  }
  return null
}

// skillsOff is what of the settings files below the run's switches one of
// skills off, a sentence an entry, each measured on 0.28.4: `skills.disabled`
// or `skills.defaultDisabled` naming it by its listed name in any case, or
// `skills.disabledLevels` holding "user", the level the run's skills directory
// is read at; any file's entry counts.
function skillsOff(skills) {
  const fold = (name) => String(name).toLowerCase().trim()
  const list = (value) => (Array.isArray(value) ? value : [])
  const found = []
  for (const file of settingsFiles()) {
    const s = readSettings(file)
    if (s === null) continue
    for (const key of ["disabled", "defaultDisabled"]) {
      for (const name of skills) {
        if (list(s.skills?.[key]).some((entry) => fold(entry) === fold(name))) {
          found.push(`${file}: its skills.${key} names the run's skill ${name}`)
        }
      }
    }
    if (list(s.skills?.disabledLevels).includes("user")) {
      found.push(`${file}: its skills.disabledLevels holds "user", the level of the run's skills ${skills.join(", ")}`)
    }
  }
  return found
}

// settingsFiles is the settings files below the run's system tier, lowest
// first: the system defaults, the home's, and the working directory's unless
// it is the home (measured on 0.28.4: a higher one's value wins).
function settingsFiles() {
  const home = os.homedir()
  const files = [process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH || path.join(path.dirname(
    process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH || "/etc/qwen-code/settings.json"), "system-defaults.json"),
  path.join(home, ".qwen", "settings.json")]
  if (realpath(process.cwd()) !== realpath(home)) files.push(path.join(process.cwd(), ".qwen", "settings.json"))
  return files
}

// envFiles is the `.env` files 0.28.4 loads, in the order it fills from them:
// walking up from the working directory to the home, the first directory's
// `.qwen/.env` or else its `.env`, then the home's `.qwen/.env` and `.env`,
// each that is there (read off its findEnvFiles; measured: the working
// directory's value first, a home file's where the working directory's sets
// none, and never `.gemini/.env` or a `.env` above the home).
function envFiles() {
  const home = os.homedir()
  const homes = [path.join(home, ".qwen", ".env"), path.join(home, ".env")].filter((f) => fs.existsSync(f))
  for (let dir = realpath(process.cwd()); dir !== home; ) {
    const first = [path.join(dir, ".qwen", ".env"), path.join(dir, ".env")].find((f) => fs.existsSync(f))
    if (first !== undefined) return [first, ...homes]
    const parent = path.dirname(dir)
    if (parent === dir) break
    dir = parent
  }
  return homes
}

// envValue is name's value in the `.env` file as 0.28.4 reads one
// ([dotenvParse]); null where it sets none or cannot be read.
function envValue(file, name) {
  let text
  try {
    text = fs.readFileSync(file, "utf8")
  } catch {
    return null
  }
  const parsed = dotenvParse(text)
  return Object.hasOwn(parsed, name) ? parsed[name] : null
}

// dotenvLine and dotenvParse are dotenv 17.4.2's LINE and parse (lib/main.js;
// BSD-2-Clause, its notice in third_party/dotenv@17.4.2), the parser 0.28.4
// bundles and reads every `.env` with, so the guard reads a line as Qwen Code
// does, which a parse of its own would not: `KEY=value` or `KEY: value`; a
// value quoted with ', " or ` spans lines and may be followed by a comment,
// its quotes stripped and, in ", \n and \r expanded; an unquoted one ends at
// `#`; a key's last assignment wins.
const dotenvLine =
  /(?:^|^)\s*(?:export\s+)?([\w.-]+)(?:\s*=\s*?|:\s+?)(\s*'(?:\\'|[^'])*'|\s*"(?:\\"|[^"])*"|\s*`(?:\\`|[^`])*`|[^#\r\n]+)?\s*(?:#.*)?(?:$|$)/mg

function dotenvParse(src) {
  const obj = {}
  const lines = src.replace(/\r\n?/mg, "\n")
  let match
  while ((match = dotenvLine.exec(lines)) != null) {
    const key = match[1]
    let value = (match[2] || "").trim()
    const maybeQuote = value[0]
    value = value.replace(/^(['"`])([\s\S]*)\1$/mg, "$2")
    if (maybeQuote === '"') {
      value = value.replace(/\\n/g, "\n")
      value = value.replace(/\\r/g, "\r")
    }
    obj[key] = value
  }
  return obj
}

// switchedOff is what the settings files below the run's take away of
// servers, a sentence each: the home's, the working directory's unless it is
// the home, and the system defaults, read as 0.28.4 reads them (its settings
// of an older shape, `excludeMCPServers`, `allowMCPServers` and
// `excludeTools`, included). `mcp.excluded` names a server by its name or a
// glob of `*` and `?`, case kept; `permissions.deny` and `tools.exclude` deny
// a server's tools by `mcp__<server>`, a tool's qualified name or a trailing
// `*`, a rule with a specifier never; `tools.disabled` hides a tool by its
// qualified name alone; and the `mcp.allowed` lists, joined across the files,
// must name the server where any file holds one (each measured on 0.28.4).
function switchedOff(servers) {
  const home = os.homedir()
  const files = [path.join(home, ".qwen", "settings.json")]
  if (realpath(process.cwd()) !== realpath(home)) files.push(path.join(process.cwd(), ".qwen", "settings.json"))
  files.push(process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH || path.join(path.dirname(
    process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH || "/etc/qwen-code/settings.json"), "system-defaults.json"))
  const list = (...values) =>
    values.flatMap((v) => (Array.isArray(v) ? v : [])).filter((e) => typeof e === "string" && e !== "")
  const found = []
  const allowed = []
  for (const file of files) {
    const s = readSettings(file)
    if (s === null) continue
    const why = []
    for (const name of servers) {
      const qualified = `mcp__${name}__`
      for (const entry of list(s.mcp?.excluded, s.excludeMCPServers)) {
        if (globMatch(name, entry)) why.push(`its mcp.excluded entry "${entry}" takes the server ${name} away`)
      }
      for (const [key, entries] of [["permissions.deny", list(s.permissions?.deny)],
        ["tools.exclude", list(s.tools?.exclude, s.excludeTools)]]) {
        for (const entry of entries) {
          if (entry.includes("(")) continue
          const prefix = entry.endsWith("*") ? entry.slice(0, -1) : null
          const hits = prefix === null
            ? entry === `mcp__${name}` || entry.startsWith(qualified)
            : qualified.startsWith(prefix) || prefix.startsWith(qualified)
          if (hits) why.push(`its ${key} entry "${entry}" denies the tools of the server ${name}`)
        }
      }
      for (const entry of list(s.tools?.disabled)) {
        if (entry.startsWith(qualified) && !entry.includes("*")) {
          why.push(`its tools.disabled entry "${entry}" hides a tool of the server ${name}`)
        }
      }
    }
    if (Array.isArray(s.mcp?.allowed) || Array.isArray(s.allowMCPServers)) {
      allowed.push({ file, entries: list(s.mcp?.allowed, s.allowMCPServers) })
    }
    if (why.length > 0) found.push(`${file}: ${why.join(", ")}`)
  }
  for (const name of servers) {
    if (allowed.length === 0 || allowed.some(({ entries }) => entries.some((e) => globMatch(name, e)))) continue
    for (const { file, entries } of allowed) {
      found.push(`${file}: its mcp.allowed ${JSON.stringify(entries)} leaves the server ${name} out`)
    }
  }
  return found
}

// globMatch is Qwen Code's own match of a server name against an
// `mcp.excluded` or `mcp.allowed` entry: equal, or a glob of `*` and `?`.
function globMatch(name, pattern) {
  if (!pattern.includes("*") && !pattern.includes("?")) return name === pattern
  const re = pattern.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".")
  return new RegExp("^" + re + "$", "s").test(name)
}

// readSettings is the settings object file holds, its comments and a leading
// byte-order mark stripped as Qwen Code strips them; null for none, or one
// that does not read as one.
function readSettings(file) {
  try {
    const text = fs.readFileSync(file, "utf8").replace(/^\uFEFF/, "")
    const settings = JSON.parse(withoutComments(text))
    return settings !== null && typeof settings === "object" && !Array.isArray(settings) ? settings : null
  } catch {
    return null
  }
}

// withoutComments is text less its `//` and `/* */` comments outside strings.
function withoutComments(text) {
  let out = ""
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (c === '"') {
      let j = i + 1
      while (j < text.length && text[j] !== '"') j += text[j] === "\\" ? 2 : 1
      out += text.slice(i, j + 1)
      i = j
    } else if (c === "/" && text[i + 1] === "/") {
      while (i < text.length && text[i] !== "\n") i++
      out += "\n"
    } else if (c === "/" && text[i + 1] === "*") {
      const end = text.indexOf("*/", i + 2)
      i = end < 0 ? text.length : end + 1
    } else {
      out += c
    }
  }
  return out
}

// realpath is dir resolved through its links, as given where it does not
// resolve.
function realpath(dir) {
  try {
    return fs.realpathSync(dir)
  } catch {
    return path.resolve(dir)
  }
}

// LAST, once every class above is defined: a class is not hoisted, and the
// run's Host would not yet exist where the mode is read.
if (mode === "skill") {
  await skill()
} else if (mode === "run") {
  process.exitCode = await run()
} else if (mode === "restore") {
  process.exitCode = restore()
} else if (mode === "guard") {
  process.exitCode = guard(process.argv.slice(3))
} else if (mode === "checkouts") {
  process.exitCode = checkoutNames(process.argv[3], process.argv[4])
} else {
  process.stderr.write(`crewlet: qwen-helper.mjs has no mode ${JSON.stringify(mode)}\n`)
  process.exitCode = 2
}
