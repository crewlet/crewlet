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
//     over once its turn is, every subagent left in the background has
//     reported to it (settle) and its memory's own agents are done, which its
//     answer does not wait for: the finishing marker says they alone run
//     (memorySettle).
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
//   node qwen-helper.mjs place <config> <record> <from> <id>:<ms>...
//     Files the seat's earlier sessions where this working directory's dream
//     searches them, each at the time it was kept (qwendream.go).
//
//   node qwen-helper.mjs guard [--server <name>]... [--hook <name>] [--checkouts <name> --skipped <file>]
//     Exits 3, naming the file, the key and the entry, where a settings file
//     the run's system tier cannot overrule takes one of Crewlet's own servers
//     or its tools away, or, for a run with a hook, where the settings or safe
//     mode switch every hook off (qwenguard.go). A file that does not read is passed over, as Qwen Code
//     reads it as empty. Where only the checkouts' hook is off, the run goes
//     on and the skip log says so.
//
//   node qwen-helper.mjs checkouts <dir> <file> <launch>
//     Settles context.fileName as Qwen Code does (qwencheckout.go): the path in
//     dir it reads a context file at to file, and the launch config's
//     instruction files; a line for the run's skip log on stdout where it
//     names blanks alone, or no file below dir. Exits 1, naming the settings
//     file, on a value Qwen Code stops on.
//
//   node qwen-helper.mjs extensions <config>
//     Has Qwen Code install again, before it starts, each extension the seat
//     keeps by where it is from and the box lacks (qwenextensions.go). What did
//     not come is a line of the run's stream on stdout, and ends no run.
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
//
// HOLD (a run that asks the engine how it ends, config.hold). Where the main
// agent rests with work in the background, the helper reports it through the
// hold client (hold_client.mjs), says each note of the engine's to the session
// as a session/prompt of its own once the gate opens (Host.quiet), and, told
// to end, stops each sub-agent it listed. A prompt sent into a turn Qwen Code opened
// cuts it: a notification turn's notice is folded into ours, and a cron
// turn's prompt too, the fires queued behind it dropped (measured on 0.28.4).
// The gate keeps the note out of both; a cron turn starts unasked, so one that
// crosses the note is named (Host.crossings).
import { execFileSync, spawn } from "node:child_process"
import crypto from "node:crypto"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import { boundedName, dated, holdThrough, toldSteps, turnOpenings, unheardClock } from "./hold_client.mjs"

// framing is what Qwen Code puts before a drained message, in the request and
// in its record (measured on 0.28.4).
const framing = "\n[User message received during tool execution]: "

// limitExit is what the helper exits with where Qwen Code failed the turn on
// its vendor's 429 after its own retries (the session/prompt error's code):
// the status mod 256. The runner reads
// a limit only off a run that exited so (qwen.go, limitExit).
const limitExit = 429 % 256

// limitPollMs is the pause between two looks for the record of a request Qwen Code
// failed the turn on (limitSaid).
const limitPollMs = 50

// stoppedExit is what the helper exits with once a signal stopped the turn,
// as a process SIGTERM ended would.
const stoppedExit = 143

// mcpPollMs is the pause between two asks of the workspace's MCP status: the
// measured bridge went from disconnected to connected 0.4 to 0.7 s after
// session/new, so a quarter second costs at most that much of the start.
const mcpPollMs = 250

// running is whether there is a process pid, one not collected yet included.
function running(pid) {
  try {
    process.kill(pid, 0)
  } catch (error) {
    return error.code !== "ESRCH"
  }
  return true
}

// ended is whether the process whose id the file at holds is over, one its
// parent has not collected yet included, as the run's scripts tell it
// ([goneFunction], end.go). A file not there yet is a process not started.
function ended(at) {
  let pid
  try {
    pid = Number.parseInt(fs.readFileSync(at, "utf8"), 10)
  } catch {
    return false
  }
  if (!(pid > 0)) return false
  if (!running(pid)) return true
  try {
    const line = fs.readFileSync(`/proc/${pid}/stat`, "utf8")
    const words = line.slice(line.lastIndexOf(") ") + 2).split(" ")
    return /^[Xx]/.test(words[0]) || (words[0] === "Z" && Number(words[17]) <= 1)
  } catch {
    if (fs.existsSync("/proc/self/stat")) return !running(pid) // over since, or not ours to read
  }
  try {
    return execFileSync("ps", ["-o", "stat=", "-p", String(pid)], { encoding: "utf8" }).trim().startsWith("Z")
  } catch {
    return false
  }
}

// taskPollMs is the pause between two asks of what still works in the
// background; a turn's end asks at once.
const taskPollMs = 1_000

// taskTold is the ends of a background task Qwen Code tells the main agent of.
const taskTold = new Set(["completed", "failed"])

// endsWithRun is the kinds of background task that end with the run and are
// named as they do: a shell, and a monitor, which watches a command's output
// and tells the main agent of what it prints (`mon_<16 hex>`, read from
// 0.28.4's bundle).
const endsWithRun = new Set(["shell", "monitor"])

// taskOver is every state a run does not wait in. A PAUSED subagent is one:
// only a person resumes it, and no person is at a headless run.
const taskOver = new Set([...taskTold, "cancelled", "paused"])

// holdKinds is how a held run's report names each kind of task it lists: a
// monitor runs a command, as a shell does. Any other kind (a workflow) is not
// listed.
const holdKinds = new Map([["agent", "subagent"], ["shell", "shell"], ["monitor", "shell"]])

// heartbeatMs is the interval a held run asks Qwen Code to beat its active work
// at (initialize's qwen.daemon.activeWorkHeartbeat). Qwen Code beats on every
// change as well, so the interval bounds only how long a missed change keeps a
// note at the gate: 0.28.4 clamps it to 5-60 s, and its floor costs a line
// each 5 s. heartbeatCategories is what the beat holds, as measured; the gate
// reads its notification and session holds. A wakeup merely PENDING is a session
// hold too, pendingWakeup, on 0.33.1 and 0.34.0 and not on 0.28.4 (measured).
const heartbeatMs = 5_000
const heartbeatCategories = ["agent", "notification", "shell", "session", "workflow", "tool"]
const pendingWakeup = "loop-wakeup"

// holdEndBoundMs bounds how long a run the engine ended waits for the turns
// Qwen Code opens to tell of each sub-agent it stopped to START; a turn begun runs
// whole. A cancelled task's turn began 20 ms after its cancel (measured on
// 0.28.4); fifteen seconds is kimi_driver.js's bound for the same wait.
const holdEndBoundMs = 15_000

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

// replayKinds are the updates of a load's replay that tell some of the
// session's conversation, and replaysNothing how the end of a run whose
// session told none opens, before the session (resumerefusal.go).
const replayKinds = new Set(["user_message_chunk", "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update"])
const replaysNothing = "session/load: Qwen Code reads nothing of session:"

// gapSaid is what a run's session record says of a session that lost a part,
// and gapTold, gapFresh and gapOwn what its prompt does (gapBrief).
const gapSaid = "Qwen Code lost part of the session it continues, so the run was also told its history"
const gapTold = "## Part of this session is missing\n\nThis run continues your session, but Qwen Code could not read all of it: " +
  "messages, tool calls and their results from before the point where it picks up are missing from what you see above.\n\n"
const gapFresh = "What follows first is the brief written for a run that starts without this session. It tells the work so far, and may repeat " +
  "what you still have. Where it says that the run does not continue the session, that does not hold: you have the part that was read.\n\n"
const gapOwn = "## What this run is asked\n\nThis is the brief of this run, and the one to act on.\n\n"

// MEMORY'S OWN AGENTS OUTLIVE THE TURN: its extraction (an agent up to 0.31.1, and
// extractorPrefix says when since), its dream and its skill review each start as the
// brief's turn ends, and a closed stdin ends Qwen Code within 0.2 s, cutting them
// off before they write anything (measured on
// 0.28.4 and 0.30.9, testdata/qwen/<release>/dream/measured.json). Nothing of
// ACP's lists them, but each request of theirs is a session/update whose
// lifecycle names the agent `managed-...`, so the run waits until none is out
// and none has started for a while (memorySettle), as a person's headless
// `qwen -p` waits for its memory tasks. memoryAgentPrefix is that name's start, and
// reviewAgentPrefix its skill review's; every other is a pass over its notes.
const memoryAgentPrefix = "managed-"
const reviewAgentPrefix = "managed-skill-"

// THE EXTRACTION IS PLAIN REQUESTS FROM 0.32.0 (extractionAsks), which no update
// announces: an agent (extractorPrefix) runs only where they will not do. What tells
// its end is Qwen Code's own record beside the project's notes, extractRecord, which
// holds, by session, when the last extraction that ended well began: written whether
// it saved a note or none, and by the agent's too (measured on 0.28.4 and 0.32.0).
// One that failed writes nothing; extracted says when it is taken for that.
const extractorPrefix = "managed-auto-memory-extractor"
const extractRecord = "extract-cursor.json"

// keyRefused is the answers that end a request for good: Qwen Code sends none of them
// again (measured on 0.28.4 and 0.33.1).
const keyRefused = new Set(["401", "403"])

// memoryWriters is the tools whose call on a file of memory's has Qwen Code extract
// nothing from the turn (read: 0.28.4's and 0.32.0's WRITE_TOOL_NAMES).
const memoryWriters = new Set(["write_file", "edit", "replace", "create_file"])

// memoryStartMs is how long past the turn a run that has seen no memory request
// waits for one, holding its answer: the first starts within 0.1 s of the
// answer (measured, 38 runs on 0.28.4 and 0.30.9), and two seconds is room on a
// slower box. Once one was seen the answer is out (the finishing marker), and
// each agent is waited for by how its last request ended (memory).
const memoryStartMs = 2_000

// notesPerTurn is how many notes of the project's, and of the user's, Qwen Code
// rewrites for its structured recall as a turn ends (read: 0.30.9's
// MAX_FILES_PER_RUN), noteCharsPerTurn how much of their text past the front
// matter (MAX_BODY_CHARS_PER_RUN), the first taken whatever its length and a later
// one that would pass it left for the next turn, and noteFields the front matter
// it adds to one that has none of it.
const notesPerTurn = 10
const noteCharsPerTurn = 40_000
const noteFields = ["category", "keywords", "usage_scenarios"]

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
    // loading is set while session/load replays the continued session, replays
    // counts what it told of its conversation and gap is the record its newest
    // gap ends at, null for none (replayed).
    this.loading = false
    this.replays = 0
    this.gap = null
    this.exited = null
    this.outputClosed = false
    this.stopping = false
    this.inbox = new Inbox(config, out)
    this.schedule = new Schedule(config.qwenHome, scheduleNow)
    // untold is every subagent the main agent left in the background, by the
    // call that started it, or gave more work, by its task, and whose end it has
    // not been told of; messages is the task each message under way is to. turns
    // is the turns of Qwen Code's own under way, and lastTurn how the newest
    // ended that is the run's work: endedIn is the turn that had asked the model
    // last as the engine's end was said, null before it, and noteTurn the newest a
    // person's note went into (afterEnd).
    this.untold = new Set()
    this.messages = new Map()
    this.turns = new Set()
    this.turned = 0
    this.lastTurn = "end_turn"
    this.endedIn = null
    this.noteTurn = undefined
    // memoryOut is each request of memory's own agents still out, by its
    // execution, with the agent it is of; memoryAgents each agent of theirs that
    // made one, with its pass (memorySettle), when its last ended (at) and how
    // long after that it is taken as done (ms); marked how many passes the
    // finishing marker names.
    this.memoryOut = new Map()
    this.memoryAgents = new Map()
    this.marked = 0
    this.memoryWaiting = false
    // extracting is set while the turn's extraction is waited for, and extractCut
    // where the wait ended first; extractAsks is the most requests one makes
    // (extractionAsks); asked is when the newest request for a client's
    // prompt began, and learnt that of the newest prompt Qwen Code extracts from, 0
    // for none; saved is whether the newest prompt's agent wrote to its memory itself
    // (savedNote), and saving each call of its that may have.
    this.extracting = false
    this.extractCut = false
    this.extractAsks = extractionAsks()
    this.asked = 0
    this.learnt = 0
    this.saved = false
    this.saving = new Map()
    // requestsOut is every request Qwen Code announced and still has out, whoever's;
    // counts what it had counted as the newest prompt was answered (countRequests),
    // null from when another's request may be in a later count; and failedAt when
    // the extraction was first seen to have failed. mainEnd is when the main agent's
    // newest request ended, mainModel the model its newest but a hook's was on, learntEnd
    // mainEnd as learnt's turn was answered,
    // failedOn each model an announced request has failed on, whoever's, and second what
    // the person's settings named beside the run's model as it began (secondModel).
    this.requestsOut = new Set()
    this.counts = null
    this.failedAt = 0
    this.mainEnd = 0
    this.learntEnd = 0
    this.mainModel = ""
    this.failedOn = new Set()
    this.second = secondModel()
    // notes is the notes structured recall is to rewrite, the project's and the
    // user's, while they still wait (rewriting), and notesAt when the last was
    // done; remembering is set where the turn ended with any, and notesCut where
    // the run did.
    this.notes = []
    this.notesAt = 0
    this.notesCut = false
    this.remembering = false
    // settling is set while the run waits on them, and nudge ends one wait.
    this.settling = false
    this.nudge = () => {}
    // A HELD RUN'S STATE (config.hold): hold is its client, holdOver the
    // engine's end once said; listed is what the run reports running, owed
    // whether an ended sub-agent's notice is owed its main agent; heard is
    // the newest note of the engine's whose turn ended; sending is the note
    // under way, until its turn ends; beat the newest heartbeat; cronTurn
    // whether a cron fire's turn began since the last beat at rest; gated
    // wakes a note waiting at the gate; requests counts the requests of every
    // agent of the run's as each ends (counted).
    this.hold = null
    this.holdOver = null
    this.holdAsked = false
    this.holdKey = ""
    this.listed = []
    // openings is when each turn of the main agent opened, the newest under turnPrompt.
    this.openings = turnOpenings()
    this.turnPrompt = undefined
    this.owed = false
    this.heard = 0
    this.sending = null
    this.beat = { seq: 0, holds: [] }
    this.cronTurn = false
    this.gated = () => {}
    this.requests = 0
    // answered resolves once Qwen Code answered the newest prompt of the run's (fires);
    // over is whether the run is, but for what memory still saves of it.
    this.answered = Promise.resolve()
    this.over = false
    // blocked is the prompt of the run's a hook kept from the model, once one
    // did (hooked); shown whether a request of the brief's turn has started,
    // and briefOver whether a fire's turn began after it (hooked); hookEnded
    // the newest UserPromptSubmit hook of the main agent's to end, until a
    // request of its starts or a prompt is answered (hookOver).
    this.blocked = null
    this.shown = false
    this.briefOver = false
    this.hookEnded = null
  }

  async run(brief) {
    // THE RUN'S MODEL BY FLAG: a home's own `model.name` outranks OPENAI_MODEL,
    // and the paid sign-in reads that variable not at all (measured on 0.28.4).
    const { authType, model } = this.config
    const args = ["--acp", "--auth-type", authType, "--approval-mode", "yolo", ...(model ? ["--model", model] : [])]
    // ITS OWN PROCESS GROUP, so a signal meant for the job's processes
    // reaches the helper, which stops the turn with session/cancel, and never
    // Qwen Code itself; a helper killed outright closes Qwen Code's stdin,
    // and it exits.
    const env = defaultsEnv(this.config)
    trustStart(this.config)
    this.memoryBound = memoryBoundMs(this.config, env)
    this.extractBound = memoryOff(env) ? 0 : extractBoundMs(this.config, env)
    this.places = memoryPlaces(env)
    this.notes = notesWaiting(this.config, env)
    this.child = spawn("qwen", args, { stdio: ["pipe", "pipe", "inherit"], detached: true, env })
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
      const begun = await this.call("initialize", {
        protocolVersion: 1,
        clientCapabilities: { fs: { readTextFile: false, writeTextFile: false }, terminal: false },
        ...(this.config.hold ? { _meta: { "qwen.daemon.activeWorkHeartbeat": { v: 1, intervalMs: heartbeatMs,
          categories: heartbeatCategories } } } : {}),
      })
      this.extractAsks = extractionAsks(begun.result?.agentInfo?.version)
      if (this.config.load) {
        // THE LOADED SESSION'S HISTORY IS REPLAYED as session/update before
        // the load answers (ACP's loadSession), none of it this run's: it is
        // not written to the stream, which the runner reads as the run's own
        // live view and spend.
        this.loading = true
        try {
          const loaded = await this.call("session/load", { sessionId: session, cwd: workingDir(), mcpServers: [] })
          if (model) await this.onModel(session, loaded.result?.models)
        } finally {
          this.loading = false
        }
        // NOTHING OF IT READ: Qwen Code leaves out the lines it does not know
        // without a word and would answer with no memory of the conversation.
        if (this.replays === 0) throw new Error(replaysNothing + session)
        if (this.lostPart(session)) brief = this.gapBrief(brief)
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
      ended = await this.prompt(session, brief)
    } catch (err) {
      ended = { error: { message: String(err?.message ?? err) } }
    }
    this.prompting = false
    this.hookOver()
    const briefed = ended?.result?.stopReason
    const goes = briefed === "end_turn" && this.blocked === null
    const shells = this.config.hold && goes ? await this.holdSettle(session) : await this.settle(session, goes)
    this.over = true
    if (briefed === "end_turn") {
      if (this.stopping) ended = { result: { stopReason: "cancelled" } }
      else if (this.outputClosed) ended = { error: { message: "Qwen Code closed its output with subagents at work" } }
      else ended = { result: { stopReason: this.lastTurn } }
    }
    if (this.blocked !== null && !this.stopping) {
      const b = this.blocked
      const message = `Qwen Code kept ${b.what} from the model: a UserPromptSubmit hook blocked it (${b.says}); ` +
        `the hook ${b.hook}; such a hook must not block the run's own brief or the engine's notes`
      process.stderr.write("crewlet: " + message + "\n")
      ended = { error: { message } }
    }
    if (shells.length > 0) this.out({ type: "crewlet_qwen_shells", shells })
    const jobs = this.schedule.pending()
    if (jobs.length > 0) this.out({ type: "crewlet_qwen_scheduled", jobs })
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
        const said = await this.limitSaid(session)
        if (said !== "") this.out({ type: "crewlet_qwen_limit", status_code: 429, error_message: said })
      }
      this.out({ type: "crewlet_qwen_end", error })
    } else {
      // THE BRIEF'S OWN TURN BESIDE IT, whose answer stands where a later turn's
      // cap left none.
      this.out({ type: "crewlet_qwen_end", stop_reason: String(ended?.result?.stopReason ?? ""), brief_reason: String(briefed ?? "") })
    }
    // ITS ANSWER IS WHOLE IN THE STREAM before the marker says so (a file, which
    // node writes at once), and the status the marker states is the run's own
    // from then on: a stop that ends the passes takes nothing from the answer.
    if (this.stopping) code = stoppedExit
    if (briefed === "end_turn") await this.memorySettle(code)
    if (this.stopping && this.marked === 0) code = stoppedExit
    const gone = await this.close()
    if (!gone.ok) process.stderr.write("crewlet: Qwen Code did not exit once its turn was over; it was killed\n")
    return code
  }

  // onModel puts a session just loaded, of models as its answer names them, on
  // the run's model. QWEN CODE LOADS A SESSION ON THE MODEL IT WAS LAST RUN ON,
  // whatever `--model` says, wherever the box offers that one with a credential
  // (measured on 0.28.4), so a seat whose model changed kept the old one in
  // every conversation it went on with. The model is set by the id Qwen Code
  // offers it under, or, offered under none, as the one its `--model` made. A
  // refusal ends the run: it never goes on on a model its entry does not name.
  async onModel(session, models) {
    const { authType, model } = this.config
    const its = (models?.availableModels ?? []).filter(({ _meta }) => _meta?.baseModelId === model && _meta.authType === authType)
      .map(({ modelId }) => modelId)
    if ([model, ...its].includes(models?.currentModelId)) return
    const set = await this.call("session/set_config_option", { sessionId: session, configId: "model",
      value: its[0] ?? `$runtime|${authType}|${model}` }, true)
    if (set.error) {
      throw new Error(`Qwen Code did not put the session it loaded on ${model}: ` + (set.error.data?.details ?? set.error.message))
    }
  }

  // awaitServers waits for the run's MCP servers to connect, and is why the
  // run cannot start: "" once the bridge is connected from its own address
  // ([unbridged]) and each other server is too, or was given up (said on
  // stderr, with the time it was given; the run goes on without it, as Qwen
  // Code does).
  //
  // GIVEN UP is a server past its own limit, or one Qwen Code will not wait for
  // any longer: an address it shows disconnected once it was connecting or the
  // bridge is connected, and a command whose process is over. A command's state
  // says nothing: Qwen Code shows it disconnected all the while it starts
  // (measured on 0.35.1).
  async awaitServers(session) {
    const wanted = this.config.servers ?? []
    if (wanted.length === 0) return ""
    const from = Date.now()
    const starts = this.config.starts ?? {}
    const bridge = this.config.bridge
    const connecting = new Set()
    const after = new Map()
    let connected = new Set()
    const givenUp = (name) => {
      const start = starts[name]
      if (Date.now() >= from + (start?.waitMs ?? this.config.mcpWaitMs)) return true
      if (start === undefined) return false
      if (start.pid) return ended(start.pid)
      return servers.find((s) => s?.name === name)?.mcpStatus === "disconnected" && (connecting.has(name) || connected.has(bridge))
    }
    let servers = []
    for (;;) {
      const status = await this.call("qwen/status/workspace/mcp", { sessionId: session }, true)
      servers = status?.result?.servers ?? []
      connected = new Set(servers.filter((s) => s?.mcpStatus === "connected").map((s) => s.name))
      servers.forEach((s) => s?.mcpStatus === "connecting" && connecting.add(s.name))
      for (const name of wanted) {
        if (connected.has(name)) after.delete(name)
        else if (!after.has(name) && givenUp(name)) after.set(name, Date.now() - from)
      }
      if (wanted.every((name) => connected.has(name) || after.has(name))) break
      if (this.outputClosed || this.stopping) throw new Error("Qwen Code stopped before its MCP servers connected")
      await sleep(mcpPollMs)
    }
    const left = wanted.filter((name) => !connected.has(name))
    if (bridge && left.includes(bridge)) {
      return `Qwen Code did not connect the run's tool bridge (${bridge}) within ` +
        `${this.config.mcpWaitMs / 1000}s, so the run was not started`
    }
    const unbridged = this.unbridged(servers)
    if (unbridged !== "") return unbridged
    for (const name of left) {
      process.stderr.write(`crewlet: the MCP server ${name} did not start in ${(after.get(name) / 1000).toFixed(1)}s, so the run went without its tools\n`)
    }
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

  // hooked reads a UserPromptSubmit hook's block of a prompt of the run's:
  // Qwen Code keeps it from the model, says so in a chunk with no _meta right
  // after the hook's end, and ends the prompt's turn end_turn with no request,
  // a drained note's ending the turn it came into. THE CHUNK IS THE BLOCK: a
  // hook that stops the prompt (`continue: false`) ends `success`, and only
  // one that blocks it ends `blocked` (all measured on 0.28.4 with a hook in
  // the home's settings; a repository's never ran). A sub-agent's update, a
  // notice's and the session's bookkeeping can come between (blocked).
  hooked(update) {
    const meta = update?._meta
    if (meta?.parentToolCallId || meta?.executionLifecycle?.subagentId !== undefined) return
    if (meta?.qwenDiscreteMessage || meta?.backgroundTurn || !turnUpdates.has(update?.sessionUpdate)) return
    const life = meta?.hookLifecycle
    if (this.prompting && clientRequest(update)) this.shown = true
    // A FIRE'S PROMPT AFTER A PROMPT'S REQUEST STARTED opens a turn of its
    // own: that prompt's is over, and a block after it ends the fire's (block).
    if (update.sessionUpdate === "user_message_chunk" && scheduledSources.has(meta?.source)) {
      if (this.prompting && this.shown) this.briefOver = true
      if (this.sending?.delivered) this.sending.over = true
    }
    if (life !== undefined) {
      if (life.eventName !== "UserPromptSubmit" || life.phase !== "ended" || life.agentId != null) return
      if (this.hookEnded?.outcome !== "blocked" || life.outcome === "blocked") this.hookEnded = life
      // A PROMPT'S HOOK HAS RUN: a fire after it is no crossing of the prompt
      // (updated), which a hook that keeps it starts no request for.
      const mine = this.sending
      if (mine?.written && !mine.delivered) mine.shut = true
      return
    }
    if (this.hookEnded === null) return
    if (mainRequest(update)) return this.hookOver()
    const said = /^\u2717 \*\*UserPromptSubmit blocked\*\*:\s*([\s\S]*)$/.exec(String(update?.content?.text ?? ""))
    if (meta === undefined && update.sessionUpdate === "agent_message_chunk" && said) {
      const hook = this.hookEnded
      this.hookOver()
      this.block(hook, said[1].trim())
    }
  }

  // hookOver forgets the newest UserPromptSubmit hook to end: a request of the
  // main agent's started, in whatever turn, Qwen Code said it kept that
  // prompt, or a prompt was answered. NOT AT ANY OTHER UPDATE: a fire's prompt
  // or a sub-agent's update can come between the hook's end and Qwen Code's
  // word of its block.
  hookOver() {
    this.hookEnded = null
  }

  // block takes a hook's block of the prompt going in: the engine's note
  // written and not yet in front of the agent, or the brief before its turn's
  // request, ends the run failed, naming the hook, as a Kimi run does; else it
  // is a person's note, taken or drained, which the person's own hook kept:
  // named on the stream as not delivered, and the run goes on (Inbox.kept).
  block(life, says) {
    const mine = this.sending
    const hook = `${JSON.stringify(String(life.name ?? ""))} of ${hookSettings(String(life.source ?? ""), this.config.qwenHome)}`
    const engine = mine?.written && !mine.delivered && !mine.person
    if (engine || (this.prompting && !this.shown)) {
      if (this.blocked !== null) return
      const what = engine ? `the engine's note ${mine.number} on the work the run left running` : "the run's brief"
      this.blocked = { what, hook, says }
      this.gate()
      this.nudge()
      return
    }
    // THE HOOK'S OWN WORDS QUOTED, as somebody else's (ADR-0040).
    const by = `the hook ${hook}; it said ${JSON.stringify(says)}`
    // A PERSON'S PROMPT IS KEPT only before its request started: once it is in
    // front of the agent, its turn is the agent's, however a block ends it.
    if (mine?.person && !mine.delivered) mine.kept = true
    // CUT where the notes were drained into the brief's turn, which the block
    // ends there (measured on 0.28.4): a notice's turn or a fire's carries no
    // work the run was asked for. The engine's note's turn cut is not heard,
    // so the engine says that note again (holdSend). A fire's turn can drain
    // before the prompt's answer: nothing in 0.28.4 waits for that answer (the
    // one crossing measured drained 0.2 s after it). Its echo comes
    // first all the same: #executeCronPromptInner awaits that
    // user_message_chunk before its first model call, and a drain follows a
    // model response (read off 0.28.4's bundle), so hooked has ended the
    // prompt's turn before a note drained into the fire's is kept.
    const drained = this.inbox.kept().some((note) => !note.plain)
    const cut = drained && this.prompting && !this.briefOver
    if (drained && mine?.taken && !mine.person && !mine.over) mine.cut = true
    this.out({ type: "crewlet_qwen_kept", by, ...(cut ? { cut: true } : {}) })
    process.stderr.write(`crewlet: a UserPromptSubmit hook kept a person's note from the model, so it was not delivered: ${by}\n`)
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
  // background, and answers the shells and monitors still running as the run
  // ends, which end with it. Each is done once its task is and the main agent was told of it
  // (told); one the main agent stopped is told of nowhere (measured on 0.28.4),
  // nor is one that ended with too few steps left to hear it in (takesTurns).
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
      shells = endsWithRunOf(tasks)
      const held = tasks.some((t) => t?.kind === "agent" && t.isBackgrounded === true && !taskOver.has(t.status)) || this.owes(tasks)
      if (!wait || (reply && !held && this.turns.size === 0 && asked === this.turned)) break
      await this.pause(taskPollMs)
    }
    // A TURN THE STOP CUT reports its own end, with what it spent.
    if (this.stopping && this.turns.size > 0 && !this.outputClosed) await this.pause(stopWaitMs)
    this.settling = false
    return this.stopping ? [] : shells
  }

  // holdSettle is settle for a held run (config.hold): it reports what the
  // main agent leaves running through the hold client until the engine's word,
  // each note of the engine's said to the session (holdSay), and, told to end,
  // stops each sub-agent listed (holdStop). It answers the shells and monitors
  // still running as the run ends, which end with it.
  async holdSettle(session) {
    this.settling = true
    this.hold = holdThrough({
      ...this.config.hold,
      report: () => this.holdReport(),
      // A SAY NAMING NO TEXT OR NUMBER IS NOT GIVEN.
      say: (text, number) => (typeof text === "string" && Number.isSafeInteger(number) ? this.holdSay(session, text, number) : false),
      end: (why) => {
        this.holdOver = why
        this.gate()
        this.nudge()
      },
      gone: () => this.stopping || this.outputClosed || !this.settling,
    })
    let shells = []
    while (!this.stopping && !this.outputClosed && this.blocked === null) {
      const asked = this.turned
      const reply = await this.call("qwen/status/session/tasks", { sessionId: session }, true, stopWaitMs)
      if (reply?.error) {
        process.stderr.write("crewlet: Qwen Code did not list its background tasks: " + String(reply.error.message ?? "") + "\n")
        break
      }
      const tasks = Array.isArray(reply?.result?.tasks) ? reply.result.tasks : []
      shells = endsWithRunOf(tasks)
      this.listed = tasks.filter((t) => holdKinds.has(t?.kind) && !taskOver.has(t.status) && String(t.id ?? "") !== "")
      this.owed = this.owes(tasks)
      if (this.inbox.held.length > 0 && this.sending === null && this.holdOver === null && this.stepsLeft() > 0) this.personSay(session)
      this.holdTell()
      if (this.holdOver !== null) {
        // WHAT FOLLOWS IS TEARDOWN: the turn telling of a sub-agent the stop
        // ends carries none of the run's work on, nor its answer (afterEnd).
        this.endedIn = String(this.turnPrompt ?? "")
        this.out({ type: "crewlet_qwen_stands" })
        await this.holdStop(session)
        break
      }
      if (reply && this.listed.length === 0 && !this.owed && asked === this.turned && this.holdResting()) break
      await this.pause(taskPollMs)
    }
    // A NOTE A HOOK BLOCKED IS ANSWERED AFTER QWEN CODE SAYS WHY (hooked), so
    // the run waits for its answer before it tells the block.
    while (this.blocked !== null && this.sending !== null && !this.stopping && !this.outputClosed) await this.pause(taskPollMs)
    if (this.stopping && this.turns.size > 0 && !this.outputClosed) await this.pause(stopWaitMs)
    this.settling = false
    return this.stopping ? [] : shells
  }

  // owes is whether a sub-agent of tasks' ended that its main agent is still to be told
  // of, in a turn of Qwen Code's own: none where the run takes none.
  owes(tasks) {
    return this.takesTurns() && tasks.some((t) => t?.kind === "agent" && t.isBackgrounded === true && taskTold.has(t.status) &&
      (this.untold.has(t.toolUseId) || this.untold.has(t.id)))
  }

  // stepsLeft is what the run's cap leaves for every agent of its, Infinity with no cap.
  stepsLeft() {
    const cap = this.config.turnCap ?? 0
    return cap > 0 ? Math.max(0, cap - this.requests) : Infinity
  }

  // takesTurns is whether the run takes a turn Qwen Code opens itself, on work that ended
  // or a scheduled prompt: not once it is over, nor, for good, once its cap leaves fewer
  // than toldSteps. SUCH A TURN WOULD REPLACE WHAT THE AGENT ANSWERED, or end the run at
  // its cap, so none is let begin and none waited for: a notice's is refused (message)
  // and a scheduled prompt's cancelled (fires). The stream's reader marks the sub-agent
  // whose end went unheard so (qwenstream.go).
  takesTurns() {
    return !this.over && this.stepsLeft() >= toldSteps
  }

  // holdReport is what a held run tells the engine, as kimi_driver.js's: at
  // work once asked; at rest, what runs, with the steps its cap leaves;
  // null with nothing to ask.
  holdReport() {
    const work = this.listed.map((t) => dated({ id: String(t.id), kind: holdKinds.get(t.kind),
      name: boundedName(String(t.description ?? t.label ?? t.command ?? "")) }, this.openings.of(t.startTime)))
    if (!this.holdResting()) return this.holdAsked ? { work, said: this.heard, working: true } : null
    if (work.length === 0) return null
    this.holdAsked = true
    const left = this.stepsLeft()
    return { work, said: this.heard, ...(Number.isFinite(left) ? { steps_left: left } : {}) }
  }

  // holdTell tells the hold client anew as the main agent comes to rest or
  // goes to work, or what it rests beside, the note heard or the steps its cap
  // leaves change: a note heard after it counted as lost ends a turn the agent may
  // seem to rest in, and a sub-agent it rests beside spends the steps.
  holdTell() {
    if (this.hold === null) return
    const now = this.holdResting() ? JSON.stringify([this.stepsLeft(), this.heard, this.listed.map((t) => t.id)]) : ""
    if (now === this.holdKey) return
    this.holdKey = now
    this.hold.changed()
  }

  // holdResting is whether the main agent rests: behind the gate (quiet), with
  // no note of the engine's under way and no ended sub-agent's notice owed it.
  holdResting() {
    return this.quiet() && this.sending === null && !this.owed
  }

  // quiet is THE GATE a note of the engine's waits at: no _qwencode/start_turn
  // is open, the newest heartbeat holds no notification and no turn of the
  // session's own, and no cron fire began a turn since the last beat at rest.
  // A run Qwen Code beats nothing for is gated on its turns alone.
  quiet() {
    return this.turns.size === 0 && !this.cronTurn && !this.turnHeld()
  }

  // turnHeld is whether the newest beat holds a turn of Qwen Code's own, under way or
  // due. NOT A WAKEUP YET TO COME (pendingWakeup), up to an hour off and maybe set anew
  // each time: it ends with the run, which names it (Schedule). A NOTICE REFUSED IS HELD
  // FOR GOOD, its turn never to come (measured on 0.28.4 and 0.34.0), so none counts
  // where the run takes none.
  turnHeld() {
    return this.beat.holds.some((h) => (h?.category === "session" && h.id !== pendingWakeup) ||
      (h?.category === "notification" && this.takesTurns()))
  }

  // gate wakes the note waiting at the gate, if any, to look again.
  gate() {
    const waiting = this.gated
    this.gated = () => {}
    waiting()
  }

  // heartbeat reads one beat of Qwen Code's active work, for the run's session:
  // one older than a beat read is passed over, and one at rest ends the cron
  // turn seen before it, which no notice ends.
  heartbeat(params) {
    const seq = Number(params?.seq)
    if (!Number.isSafeInteger(seq) || seq <= this.beat.seq) return
    const mine = (Array.isArray(params?.sessions) ? params.sessions : []).find((x) => x?.sessionId === this.config.session)
    const holds = Array.isArray(mine?.holds) ? mine.holds : []
    this.beat = { seq, holds }
    if (!this.turnHeld()) this.cronTurn = false
    this.gate()
    this.holdTell()
  }

  // counted counts one request of the run's as it ends: the main agent's by its usage,
  // a sub-agent's by its lifecycle, which for one in the background is all Qwen Code
  // says of it (measured on 0.28.4 and 0.34.0). MEMORY'S OWN ARE NO STEPS of the run's.
  counted(update, life) {
    const meta = update?._meta
    if (update?.sessionUpdate === "agent_message_chunk" && meta?.usage && !meta.parentToolCallId) this.requests++
    const answered = life?.kind === "request" && life.phase === "ended" && life.outcome === "success"
    if (answered && life.subagentId !== undefined && !String(life.subagentId).startsWith(memoryAgentPrefix)) this.requests++
  }

  // updated reads one of the session's updates, once written: a scheduled fire's
  // prompt (a cron job's or a loop wakeup's), which begins a turn no start_turn
  // asks for (fires) and crosses a note of the engine's written and not yet in
  // front of the agent, what was due then read at once; the start of a request
  // for a client's prompt (clientRequest) puts a note written in front of the
  // agent, and nothing else does. A FIRE AFTER THAT START is a turn of its own:
  // Qwen Code starts the one queued behind a prompt before it answers that
  // prompt (measured on 0.28.4).
  updated(update, fired) {
    const mine = this.sending
    if (update?.sessionUpdate === "user_message_chunk" && scheduledSources.has(update._meta?.source)) {
      this.cronTurn = true
      if (mine?.written && !mine.delivered && !mine.shut) {
        mine.crossed.push({ job: fired, ...this.schedule.dueAt(this.schedule.now(), fired === undefined || this.config.load) })
      }
      this.fires(fired)
      return
    }
    // NOT ON ANY OTHER UPDATE: a hook's word comes before the prompt reaches
    // the model, or not, and a sub-agent's request, a notice's display chunk
    // or a session's bookkeeping can land as the note waits (measured).
    if (this.blocked === null && mine?.written && clientRequest(update)) this.holdDelivered(mine)
  }

  // fires ends the turn a scheduled prompt, job's, opens where the run takes none
  // (takesTurns): by session/cancel, after which Qwen Code opens no turn itself until the
  // next prompt, while a sub-agent or a command at work goes on (measured on 0.28.4 and
  // 0.34.0). What the agent answered stands (crewlet_qwen_stands): nothing the turn says by
  // then is the run's. ONCE THE PROMPT UNDER WAY IS ANSWERED, if any, which the cancel would
  // end with it: Qwen Code shows the fire queued behind a prompt before it answers that
  // prompt, up to 0.1 s (both), and one a note crossed is in that note's turn.
  async fires(job) {
    if (this.takesTurns()) return
    this.out({ type: "crewlet_qwen_stands" })
    this.schedule.stop(job)
    await this.answered
    this.notify("session/cancel", { sessionId: this.config.session })
  }

  // holdSay takes the engine's note number, text, for the session: given at
  // once, and said once the gate opens (holdSend). One heard before is given
  // again with nothing said; while another is under way, only that one is.
  holdSay(session, text, number) {
    if (number <= this.heard) {
      this.hold.changed()
      return true
    }
    // NONE ONCE A HOOK KEPT THE BRIEF OR A NOTE OF THE ENGINE'S: the run ends.
    if (this.blocked !== null) return false
    if (this.sending !== null) return this.sending.number === number
    const mine = { number, written: false, taken: false, delivered: false, lost: false, crossed: [] }
    this.sending = mine
    this.holdTell()
    this.holdUnheard(mine)
    this.holdSend(session, text, mine)
    return true
  }

  // holdSend writes mine as a session/prompt of its own once the gate opens,
  // never once the run stops, the engine ends it, a hook kept the run's own
  // prompt, or the note is heard or given up, nor where a sub-agent at work left too few
  // steps for it meanwhile, which the next report tells. Its turn's end has it heard,
  // unless a person's note drained into it and kept cut it (block).
  async holdSend(session, text, mine) {
    const off = () => this.stopping || this.outputClosed || this.holdOver !== null || this.blocked !== null || mine.lost ||
      mine.number <= this.heard || !this.takesTurns()
    while (!off() && !this.quiet()) await new Promise((resolve) => (this.gated = resolve))
    if (off()) {
      if (this.sending === mine) this.sending = null
      this.holdTell()
      return
    }
    mine.written = mine.taken = true
    this.out({ type: "crewlet_qwen_said", number: mine.number, message: text })
    const m = await this.prompt(session, text)
    mine.taken = false
    this.hookOver()
    this.unrequested(mine)
    const reason = m?.result?.stopReason
    if (typeof reason === "string" && this.blocked === null) {
      this.lastTurn = reason
      this.holdDelivered(mine)
      if (!mine.cut) this.heard = Math.max(this.heard, mine.number)
    } else if (this.blocked === null) {
      process.stderr.write(`crewlet: Qwen Code did not take the engine's note ${mine.number}: ${String(m?.error?.message ?? "")}\n`)
    }
    this.crossings(mine)
    if (this.sending === mine) this.sending = null
    this.gate()
    this.holdTell()
    this.nudge()
  }

  // personSay sends a person's note the run holds at rest as a prompt of its
  // own, through the gate the engine's note waits at: Qwen Code hands notes
  // only to a turn under way (craft/drainMidTurnQueue), and a run at rest may
  // have no turn again, as kimi_driver.js and opencode_steer.js find. It is
  // taken from the inbox once the gate opens, and confirmed by its record as
  // a drained note is (Inbox.record). ONE NEEDS A STEP: with none left it stays
  // unread, for the run's review, since its turn would only end the run at its cap.
  async personSay(session) {
    const mine = { person: true, written: false, taken: false, delivered: false, lost: false, crossed: [] }
    this.sending = mine
    this.holdTell()
    const off = () => this.stopping || this.outputClosed || this.holdOver !== null || this.blocked !== null || this.stepsLeft() === 0
    while (!off() && !this.quiet()) await new Promise((resolve) => (this.gated = resolve))
    const note = off() ? undefined : this.inbox.take()
    if (note !== undefined) {
      mine.written = mine.taken = true
      const m = await this.prompt(session, note)
      mine.taken = false
      this.hookOver()
      this.unrequested(mine)
      // A KEPT NOTE'S TURN IS NO TURN OF THE AGENT'S: the run's end is told by
      // the turn before it.
      if (typeof m?.result?.stopReason === "string") {
        if (!mine.kept) this.lastTurn = m.result.stopReason
      } else if (this.blocked === null) {
        process.stderr.write(`crewlet: Qwen Code did not take a person's note: ${String(m?.error?.message ?? "")}\n`)
      }
      this.crossings(mine)
    }
    if (this.sending === mine) this.sending = null
    this.gate()
    this.holdTell()
    this.nudge()
  }

  // holdUnheard gives mine up as not given, for the engine to say again, once
  // it has spent the hold's unheardMs neither in front of the agent nor waiting
  // at the gate: time behind a turn Qwen Code opened, or one it was refused, is
  // waiting, and so is time its session/prompt goes unanswered, which Qwen Code
  // runs at once (taken): neither is lost (unheardClock).
  holdUnheard(mine) {
    unheardClock({
      unheardMs: this.config.hold.unheardMs,
      waiting: () => mine.taken || (!mine.written && !this.quiet()),
      over: () => this.sending !== mine || mine.delivered,
      lost: () => {
        mine.lost = true
        this.sending = null
        this.gate()
        this.holdTell()
      },
    })
  }

  // holdDelivered tells the hold client mine is in front of the agent, where
  // it is the engine's.
  holdDelivered(mine) {
    if (mine.delivered) return
    mine.delivered = true
    if (!mine.person) this.hold?.delivered(mine.number)
  }

  // holdStop stops each sub-agent the run listed, the engine having ended it, by
  // qwen/control/session/task/cancel, and waits for the turns Qwen Code opens to
  // tell of each to START, within holdEndBoundMs: a stopped task's end is told in a
  // turn of its own, which runs whole, so a sub-agent stopped is heard (measured on
  // 0.28.4). A SHELL OR A MONITOR IS LEFT to Qwen Code's end, as in any run: one
  // stopped sooner is told in such a turn too (measured on 0.33.1), for nothing. A
  // note already written runs whole, past the bound: its prompt is the session's to
  // answer. THE BEAT AT REST THAT ENDS THE WAIT for a sub-agent comes after the last
  // cancel's answer in Qwen Code's output, counted from the beat as that answer was
  // read, not as its await resumed, by when a beat read with it has been counted,
  // nor from before the cancels, which a periodic beat passes before a stopped
  // task's turn opens. A wait the bound ends says so.
  async holdStop(session) {
    const agents = this.listed.filter((t) => t.kind === "agent")
    let beat = this.beat.seq
    for (const t of agents) {
      const done = await this.call("qwen/control/session/task/cancel", { sessionId: session, taskId: String(t.id),
        taskKind: t.kind }, true, stopWaitMs)
      beat = done?.beatSeq ?? this.beat.seq
      if (!done || done.error) {
        process.stderr.write(`crewlet: Qwen Code did not stop the ${t.kind} ${t.id} the engine ended: ` +
          `${String(done?.error?.message ?? "no answer")}\n`)
      }
    }
    const until = Date.now() + holdEndBoundMs
    while (!this.stopping && !this.outputClosed) {
      const working = this.turns.size > 0 || this.sending !== null
      if (!working && this.quiet() && (agents.length === 0 || this.beat.seq > beat)) break
      if (!working && Date.now() >= until) {
        process.stderr.write(`crewlet: Qwen Code did not settle within ${holdEndBoundMs / 1000}s of the engine's end; the run ends\n`)
        break
      }
      await this.pause(taskPollMs)
    }
  }

  // afterEnd is whether turn is one Qwen Code opened itself once the engine had
  // ended the run: it had not asked the model by then, and no person's note went
  // into it. How it ends is not how the run did, and the stream's reader keeps the
  // run's answer from the same turns (qwenstream.go, replyAsked).
  afterEnd(turn) {
    return this.endedIn !== null && turn !== this.endedIn && turn !== this.noteTurn
  }

  // unrequested forgets the fires seen as mine's prompt went in where it was
  // answered with no request started, as a prompt a hook keeps is: nothing
  // carried a fire's prompt to the model in its turn, so each fire was a turn
  // of its own that Qwen Code started before answering it (updated).
  unrequested(mine) {
    if (!mine.delivered) mine.crossed = []
  }

  // crossings names each scheduled fire whose turn began as mine's prompt
  // went in: Qwen Code folded the fire's prompt into the note's turn, and
  // cleared the fires queued behind it (measured on 0.28.4). The job folded
  // is the one whose prompt the fire's is, where one alone is; those possibly
  // dropped are the others due then (Schedule.dueAt), and where it cannot
  // tell it says so.
  crossings(mine) {
    const note = mine.person ? "a person's note" : `the engine's note ${mine.number}`
    for (const { job, dropped, unsure } of mine.crossed) {
      const folded = job === undefined ? [] : [jobName(job)]
      this.out({ type: "crewlet_qwen_crossed", folded, dropped, unsure })
      process.stderr.write(`crewlet: a scheduled fire's turn began as ${note} went in, and Qwen Code ` +
        `folded its prompt into the note's turn (${folded[0] ?? "a job the run did not see made"})` +
        (dropped.length > 0 ? `; it may have dropped the fires of ${dropped.join("; ")}` : "") +
        (unsure ? "; other scheduled prompts due then may have been dropped by Qwen Code" : "") + "\n")
    }
  }

  // pause waits ms, or until a turn ends, a signal stops the run or Qwen Code
  // goes.
  pause(ms) {
    const over = new AbortController()
    const nudged = new Promise((resolve) => (this.nudge = resolve))
    return Promise.race([sleep(ms, over.signal), nudged]).finally(() => over.abort())
  }

  // memorySettle waits for memory's own agents (memoryAgentPrefix): until no
  // request of theirs is out and each agent's own quiet time is past
  // (memoryLeft), up to memoryBoundMs, a signal or Qwen Code's going. THE FIRST
  // OF THEIR REQUESTS WRITES THE FINISHING MARKER, code in it, so the engine
  // reads the answer while they work; where none starts within memoryStartMs
  // there is none, and the run ends as one with no passes does. An agent whose
  // request ended before the wait counts while its quiet time runs: it may be
  // waiting to send it again. Notes still to be rewritten are waited for beside
  // them, as a pass of memory's (rewriting), and so is the turn's extraction, up to
  // extractBound, its marker written at once since nothing announces it
  // (extractRecord), and none where it is over already. How each pass ended is
  // recorded once the wait is over.
  async memorySettle(code) {
    this.memoryWaiting = true
    const bound = this.memoryBound
    const from = Date.now()
    const deadline = from + bound
    this.extracting = this.extractBound > 0 && this.learnt > 0 && !this.extractor() && !this.recorded()
    const working = new Set(this.memoryOut.values())
    for (const [agent, { at, ms }] of [...this.memoryAgents]) {
      if (!working.has(agent) && from - at >= ms) this.memoryAgents.delete(agent)
    }
    this.rewriting(from)
    this.notesAt = from
    this.remembering = this.notes.length > 0 || this.extracting
    while (!this.stopping && !this.outputClosed) {
      this.markFinishing(code, deadline - Date.now())
      if (this.extracting) this.extracting = !(await this.extracted())
      const now = Date.now()
      const rewriting = this.rewriting(now)
      const extracting = this.extracting ? from + this.extractBound - now : 0
      const left = Math.max(rewriting, extracting,
        this.memoryAgents.size > 0 ? this.memoryLeft(now) : from + memoryStartMs - now)
      if (left <= 0) break
      if (now >= deadline) {
        process.stderr.write(`crewlet: Qwen Code's memory agents were still at work after ${bound / 1000}s; ` +
          "the run ended without them\n")
        break
      }
      await this.pause(Math.min(left, deadline - now, rewriting > 0 || extracting > 0 ? taskPollMs : Infinity))
    }
    this.memoryWaiting = false
    this.rewriting(Date.now())
    this.notesCut = this.notes.length > 0
    this.extractCut = this.extracting && !(this.extractor() || this.recorded())
    // A REWRITE OR AN EXTRACTION STILL OUT IS COUNTED NOWHERE, in no lifecycle and no
    // usage file, so the run says its spend may be short of one (requestended.go,
    // unansweredMark).
    if (this.notesCut || this.extractCut) this.out({ type: "crewlet.request_unanswered" })
    if (this.extractCut) {
      process.stderr.write("crewlet: the run ended without Qwen Code's memory extraction, " +
        `not known to have ended ${Math.round((Date.now() - from) / 1000)}s past the turn\n`)
    }
    if (this.notesCut) {
      process.stderr.write("crewlet: the run ended with notes Qwen Code's structured recall had still to rewrite, " +
        `none done for ${Math.round((Date.now() - this.notesAt) / 1000)}s: ` +
        this.notes.flatMap((scope) => scope.files.map((one) => one.file)).join(", ") + "\n")
    }
    this.recordPasses()
  }

  // extracted reports whether the turn's extraction is over: ended well by its record,
  // gone over to an agent, which memorySettle waits for as for any, or failed.
  //
  // QWEN CODE NAMES NO FAILURE AS THE EXTRACTION'S, only its model, time and status, so
  // it is taken for one in two cases, with config.passIdleMs for the record or the agent
  // that may still come: a 401 that belongs to its key (unsigned), and any failure, or as
  // many requests ended as it makes at most (extractAsks), where nothing else can be in the
  // count (alone). Anything else that ends without a record is waited for until extractBound.
  async extracted() {
    if (this.extractor() || this.recorded()) return true
    const was = await this.counts
    const now = await this.countRequests()
    if (now === null) return false
    const failures = now.failures.filter((one) => one.source === undefined && one.at >= this.learntEnd)
    const unsigned = failures.find((one) => this.unsigned(one, now.models))
    const since = this.alone(was) ? failures.filter((one) => !was.failures.some((old) => old.at === one.at && old.model === one.model)) : []
    if (!unsigned && since.length === 0 && !(this.alone(was) && now.ended >= was.ended + this.extractAsks)) {
      this.failedAt = 0
      return false
    }
    if (this.failedAt === 0) this.failedAt = Date.now()
    if (Date.now() - this.failedAt < this.config.passIdleMs) return this.extractor() || this.recorded()
    const last = unsigned ?? since.at(-1)
    process.stderr.write("crewlet: Qwen Code's memory extraction failed" + (keyRefused.has(last?.kind) ? `: ${refusal(last)}` : "") +
      "; the turn's facts are read again on the session's next\n")
    return true
  }

  // unsigned reports whether failure, past the turn's last request by Qwen Code's own
  // clock, is a refusal the extraction cannot get past: a 401 on the model it asks, the
  // second where one is set, else the run's own (read: 0.33.1's resolveDefaultModel), which
  // it asks too where it has no row for the second, whose name is then in no count.
  // WHAT ELSE QWEN CODE ASKS THERE UNANNOUNCED, a title or a recall, goes with the same
  // key, so its refusal counts too; a 403 may be one request's own. NOT ON A MODEL AN
  // ANNOUNCED REQUEST HAS FAILED ON, such as a person's Stop hook's: the extraction's is
  // never announced. One announced under a name that counted, each model Qwen Code has
  // counted for, lacks may be any of them.
  unsigned(failure, counted) {
    const named = [this.second, secondModel()].filter((one) => typeof one === "string")
      .flatMap((one) => [one, one.slice(one.indexOf(":") + 1).trim()])
    const seconds = counted.filter((model) => named.includes(model))
    const asked = seconds.length > 0 ? seconds.includes(failure.model) : failure.model === this.mainModel
    return failure.kind === "401" && asked &&
      ![...this.failedOn].some((model) => model === failure.model || !counted.includes(model))
  }

  // alone reports whether a request Qwen Code did not announce, ended since it had counted
  // was, can only be the extraction's: no second model, whose title it would ask for (read
  // and measured), none out as the prompt was answered, no note to rewrite then (prompt),
  // and none begun since (requested).
  alone(was) {
    return was !== null && this.counts !== null && !this.second && !secondModel()
  }

  // extractor reports whether an agent extracts from the turn learnt names.
  extractor() {
    return [...this.memoryAgents].some(([agent, one]) => agent.startsWith(extractorPrefix) && one.at >= this.learnt)
  }

  // recorded reports whether extractRecord holds an extraction of this session's that
  // began no earlier than the last request of the turn learnt names: ITS, never an
  // earlier turn's of the session it continues nor another session's of the same box.
  // Both times are Qwen Code's own, by the box's one clock.
  recorded() {
    return this.places.records().some((file) => {
      const all = readSettings(file)
      const one = all?.sessions?.[this.config.session] ?? (all?.sessionId === this.config.session ? all : undefined)
      return Date.parse(one?.updatedAt) >= this.learnt
    })
  }

  // prompt gives the session text as a client's prompt and is its answer. Qwen Code
  // extracts from a turn that ends end_turn and wrote no memory itself (read: 0.28.4
  // and 0.32.0); after any other an earlier one's may still be out. WHAT IT HAS
  // COUNTED IS ASKED FOR AS THE ANSWER IS READ, since the extraction it starts then
  // may have failed before the run waits for it.
  async prompt(session, text) {
    this.saved = false
    this.failedAt = 0
    this.answered = this.call("session/prompt", { sessionId: session, prompt: [{ type: "text", text }] }, true)
    const ended = await this.answered
    const learns = ended?.result?.stopReason === "end_turn" && !this.saved
    if (learns) {
      this.learnt = this.asked
      this.learntEnd = this.mainEnd
    }
    this.counts = !learns || this.requestsOut.size > 0 || this.notes.length > 0 ? null : this.countRequests()
    return ended
  }

  // countRequests is how many of the session's requests Qwen Code says ended, each model
  // it counts for, and its newest failures, oldest first, each with its model, its time,
  // its status or error (kind) and the agent it was of (source, unset for none), null
  // where it does not say.
  async countRequests() {
    const said = await this.call("qwen/status/session/stats", { sessionId: this.config.session }, true, stopWaitMs)
    const models = said?.result?.models
    if (models === null || typeof models !== "object") return null
    const ended = Object.values(models).reduce((n, model) => n + Number(model?.api?.totalRequests), 0)
    const failures = Object.entries(models).flatMap(([model, one]) =>
      (Array.isArray(one?.failures?.recent) ? one.failures.recent : []).map((failure) => ({ ...failure, model }))).toSorted((a, b) => a.at - b.at)
    return Number.isSafeInteger(ended) ? { ended, failures, models: Object.keys(models) } : null
  }

  // requested follows every request Qwen Code announces, whoever's, for counts.
  requested(life) {
    if (life?.kind !== "request") return
    const id = String(life.executionId ?? "")
    if (life.phase === "started") {
      this.requestsOut.add(id)
      this.counts = null
    } else if (life.phase === "ended") {
      this.requestsOut.delete(id)
      if (life.outcome === "error") this.failedOn.add(life.model)
      if (life.subagentId !== undefined) return
      this.mainEnd = Number(life.endedAt)
      if (life.promptId !== "prompt_hook") this.mainModel = life.model
    }
  }

  // savedNote notes a call by which the main agent wrote to its memory itself, after
  // which Qwen Code extracts nothing from the turn (read: 0.28.4's and 0.32.0's
  // historyWritesToMemory; measured on both).
  savedNote(update) {
    const id = update?.toolCallId
    const meta = update?._meta
    if (typeof id !== "string" || meta?.parentToolCallId) return
    const input = update.rawInput
    if (input !== null && typeof input === "object" && Object.keys(input).length > 0) {
      const file = input.file_path ?? input.path ?? input.target_file
      const saves = meta?.toolName === "manage_memory" ? input.action === "remember"
        : memoryWriters.has(meta?.toolName) && typeof file === "string" && this.places.holds(file)
      if (saves) this.saving.set(id, true)
    }
    if (update.status !== "completed" && update.status !== "failed") return
    if (this.saving.delete(id) && update.status === "completed") this.saved = true
  }

  // notesTurn is where structured recall's count for a turn begins: at the start of
  // a prompt's last request, so taken at each (clientRequest). Qwen Code rewrites
  // from that request's end on, before it answers the prompt and before the wait
  // (read, 0.30.9's runManagedAutoMemoryBackgroundTasks), and what was done by then,
  // the agent's in a tool call or an earlier prompt's, counts against none of this
  // one's: THE ORDER IS QWEN CODE'S, not this reader's, which on a busy box reads
  // of the request with the first of its rewrites done. NOT AT A NOTICE'S OR A
  // FIRE'S, which start no rewriting. An earlier prompt's still going then counts
  // against this one's: with more than ten left the wait may end that many early,
  // and the next run has them rewritten.
  notesTurn(startedAt) {
    for (const scope of this.notes) {
      scope.files = scope.files.filter((one) => !one.done() || changedAfter(one.file, startedAt))
      scope.left = Math.min(notesPerTurn, scope.files.length)
      scope.chars = Infinity
    }
    this.notes = this.notes.filter((scope) => scope.files.length > 0)
  }

  // rewriting drops each note done from those that wait and is how long until the
  // next has had its time (config.noteRewriteMs), 0 or less where that is past or
  // none is waited for. ITS FILE IS ALL THAT TELLS IT: Qwen Code announces no
  // request of a rewrite and no end of them (measured on 0.28.4 and 0.31.0). A note
  // it cannot rewrite, its model's answer refused or an anchor of its own used
  // elsewhere, never changes, and is waited for once a run; so is one it leaves for
  // later unseen, under memory pressure or with an earlier turn's still going. One
  // too long for what is left of the turn's characters is not waited for.
  rewriting(now) {
    for (const scope of this.notes) {
      const waiting = scope.files.filter((one) => !one.done())
      if (waiting.length === scope.files.length) continue
      const done = scope.files.filter((one) => !waiting.includes(one))
      scope.left -= done.length
      scope.chars = Math.max(0, done.reduce((left, one) => left - one.chars, Math.min(scope.chars, noteCharsPerTurn)))
      scope.files = waiting.filter((one) => one.chars <= scope.chars)
      this.notesAt = now
    }
    this.notes = this.notes.filter((scope) => scope.left > 0 && scope.files.length > 0)
    return this.notes.length > 0 ? this.notesAt + this.config.noteRewriteMs - now : 0
  }

  // memoryLeft is how long until every agent of memory's, or of pass where
  // given, is taken as done at now, 0 or less where each is; taskPollMs while a
  // request of one is out.
  memoryLeft(now, pass) {
    const working = new Set(this.memoryOut.values())
    let left = 0
    for (const [agent, one] of this.memoryAgents) {
      if (pass !== undefined && one.pass !== pass) continue
      left = Math.max(left, working.has(agent) ? taskPollMs : one.at + one.ms - now)
    }
    return left
  }

  // memoryPasses is each pass memory's agents made, once, the rewriting of notes
  // and the extraction one of memory's.
  memoryPasses() {
    return [...new Set([...(this.remembering ? ["memory"] : []), ...[...this.memoryAgents.values()].map((one) => one.pass)])]
  }

  // markFinishing writes the finishing marker (passes.go, finishingMarker) as a
  // pass is first seen, and again as another kind joins it: whole each time,
  // its bound what is left of the wait and the room to exit after it.
  markFinishing(code, leftMs) {
    const passes = this.memoryPasses()
    if (passes.length === this.marked) return
    if (writeMarker(this.config.finishing, { v: 1, code, passes,
      bound_s: Math.ceil((Math.max(leftMs, 0) + this.config.passExitMs) / 1000) })) this.marked = passes.length
  }

  // recordPasses writes how each marked pass ended (passes.go, passesEnded):
  // done where each of its agents is (memoryLeft), else crashed where Qwen Code
  // went, else cut, by the bound or a signal, whose reason the engine that sent
  // it has; memory's is cut where a note or the extraction still waited too.
  recordPasses() {
    if (this.marked === 0) return
    const now = Date.now()
    const over = (pass) => this.memoryLeft(now, pass) <= 0 && !(pass === "memory" && (this.notesCut || this.extractCut))
    writeMarker(this.config.passesEnded, { v: 1, passes: this.memoryPasses().map((pass) => ({ pass,
      outcome: over(pass) ? "done" : this.outputClosed ? "crashed" : "cut" })) })
  }

  // memory follows one request of memory's own agents (memorySettle). AN AGENT
  // WHOSE LAST ONE FAILED MAY BE WAITING TO SEND IT AGAIN: Qwen Code ends each
  // attempt's lifecycle before the wait (read: 0.30.9's
  // loggingContentGenerator, startRequestLifecycle), so it is given
  // config.passRetryMs, but for one refused its key (agentRefused); one answered, or
  // cancelled, config.passIdleMs.
  memory(life) {
    if (life?.kind !== "request" || !String(life.subagentId ?? "").startsWith(memoryAgentPrefix)) return
    const id = String(life.executionId ?? "")
    const agent = String(life.subagentId)
    if (life.phase === "started") this.memoryOut.set(id, agent)
    else if (life.phase === "ended") this.memoryOut.delete(id)
    else return
    const settled = life.outcome === "success" || life.outcome === "cancelled"
    const one = { pass: agent.startsWith(reviewAgentPrefix) ? "skill_review" : "memory",
      at: Date.now(), ms: settled ? this.config.passIdleMs : this.config.passRetryMs }
    this.memoryAgents.set(agent, one)
    if (life.phase === "ended" && !settled) this.agentRefused(agent, one)
    this.nudge()
  }

  // agentRefused gives an agent of memory's whose request ended in an error, one,
  // config.passIdleMs alone where its key was refused: the lifecycle names no status, and
  // Qwen Code's count of requests names the agent by its kind.
  async agentRefused(agent, one) {
    const said = await this.countRequests()
    const last = said?.failures.findLast((failure) => agent.startsWith(`${failure.source}-`))
    if (!keyRefused.has(last?.kind) || this.memoryAgents.get(agent) !== one) return
    one.ms = this.config.passIdleMs
    process.stderr.write(`crewlet: Qwen Code's ${last.source} ended: ${refusal(last)}\n`)
    this.nudge()
  }

  // stop ends the turn as a signal asks: session/cancel, which Qwen Code
  // answers by ending the prompt with stopReason cancelled; the rest of the
  // run's end follows from there.
  stop() {
    if (this.stopping) return
    this.stopping = true
    this.gate()
    if (this.settling) {
      this.notify("session/cancel", { sessionId: this.config.session })
      this.nudge()
      return
    }
    if (this.memoryWaiting) {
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

  // replayed takes one update of the load's replay: Qwen Code's own word that
  // what came before a record was lost, or a piece of the conversation (0.28.4
  // and 0.31.0). A GAP COUNTS AS ONE: a session cut to its newest compaction may
  // replay nothing else, and the model is told that compaction's summary.
  replayed(update) {
    if (replayKinds.has(update?.sessionUpdate)) this.replays++
    if (update?._meta?.source === "history_gap") this.gap = String(update._meta.qwenTranscript?.sourceRecordIds?.[0] ?? "")
  }

  // lostPart reports whether the gap Qwen Code replayed hides anything from the
  // model: NOT WHERE A COMPACTION FOLLOWS IT, from whose summary on the model is
  // told the session, so the cut of a kept session before its newest compaction
  // (chattrim.go) loses nothing, though it replays as a gap too (0.28.4 and
  // 0.31.0). A file that cannot be read, or holds no such record, is taken to
  // have lost some.
  lostPart(session) {
    if (this.gap === null) return false
    let lines
    try {
      lines = fs.readFileSync(this.chatFile(session), "utf8").split("\n")
    } catch {
      return true
    }
    const record = (line) => {
      try {
        return JSON.parse(line)
      } catch {
        return null
      }
    }
    const at = this.gap === "" ? -1 : lines.findIndex((l) => l.includes(this.gap) && record(l)?.uuid === this.gap)
    return at < 0 || !lines.slice(at).some((l) => l.includes('"chat_compression"') && record(l)?.subtype === "chat_compression")
  }

  // gapBrief is the prompt of a run whose session lost a part: that it did, the
  // brief a run without the session would have been handed, which tells the
  // conversation, and brief, the run's own, WHOLE AND LAST: the engine takes
  // the run to have been told what it tells. The run's session record says so too,
  // on its `unchecked` line: `why` is a run's that did not continue (carry.go).
  gapBrief(brief) {
    process.stderr.write("crewlet: " + gapSaid + "\n")
    try {
      const at = this.config.record
      const said = fs.readFileSync(at, "utf8").replace(/^why.*$/m, (why) => why + "\nunchecked " + gapSaid)
      fs.writeFileSync(at + ".gap", said, { mode: 0o600 })
      fs.renameSync(at + ".gap", at)
    } catch (err) {
      process.stderr.write("crewlet: the run's session record does not say so: " + err.message + "\n")
    }
    let fresh = ""
    try {
      fresh = fs.readFileSync(this.config.freshBrief, "utf8")
    } catch {
      // None was written: the run is told of the loss alone.
    }
    return gapTold + (fresh.trim() === "" ? "" : gapFresh + fresh.trimEnd() + "\n\n" + gapOwn) + brief
  }

  // limitSaid is limitRecord once the record is there: QWEN CODE WRITES IT BESIDE ITS
  // ANSWER, some 2 to 10 ms after it now and then (measured on 0.31.1), and a run that
  // did not wait read a spent account as a failure of its own. One that has not come
  // within config.limitRecordMs is taken as none, and a run told to stop, or a Qwen
  // Code that is gone, waits for nothing more.
  async limitSaid(session) {
    const until = Date.now() + this.config.limitRecordMs
    for (;;) {
      const last = this.failedRequest === "" || this.stopping || this.outputClosed || Date.now() >= until
      const said = this.limitRecord(session)
      if (said !== "" || last) return said
      await sleep(limitPollMs)
    }
  }

  // limitRecord is the provider's own words for the 429 Qwen Code failed the
  // turn on: the error record of the request that failed last, in the telemetry
  // file beside its chat file (0.31.0) or in the chat file (0.28.4), "" where
  // neither names it. Both are the box's and the model's shell can write them,
  // so only the record of the failing request is read, the first naming its
  // execution id, and only after a 429 failure.
  limitRecord(session) {
    if (this.failedRequest === "") return ""
    const chat = this.chatFile(session)
    for (const file of [chat.replace(/\.jsonl$/, ".telemetry.json"), chat]) {
      let text = ""
      try {
        text = fs.readFileSync(file, "utf8")
      } catch {
        continue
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
    this.gate()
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
      // THE HEARTBEAT AS THE ANSWER WAS READ: the caller resumes only once
      // the rest of its read is handled, a beat after the answer with it
      // (holdStop).
      settle?.({ ...m, beatSeq: this.beat.seq })
      return
    }
    if (m.method === "qwen/notify/channel/active-work") {
      this.heartbeat(m.params)
      return
    }
    if (m.method === "session/update") {
      if (this.loading) {
        this.replayed(m.params?.update)
        return
      }
      const life = m.params?.update?._meta?.executionLifecycle
      if (life?.kind === "request" && life.phase === "ended" && life.outcome === "error") {
        this.failedRequest = String(life.executionId ?? "")
      }
      const update = m.params?.update
      this.hooked(update)
      this.told(update)
      this.memory(life)
      this.requested(life)
      this.counted(update, life)
      this.savedNote(update)
      // EACH TURN HAS A PROMPT ID OF ITS OWN, whoever opened it (0.33.1).
      if (mainRequest(update) && life.promptId !== this.turnPrompt) {
        this.turnPrompt = life.promptId
        this.openings.opened(life.startedAt)
      }
      if (clientRequest(update)) {
        this.asked = life.startedAt
        this.notesTurn(life.startedAt)
      }
      const fired = this.schedule.update(update)
      process.stdout.write(line + "\n")
      this.updated(update, fired)
      return
    }
    if (m.method === "_qwencode/end_turn" && this.turns.delete(m.params?.turnId)) {
      if (!this.afterEnd(m.params.turnId)) this.lastTurn = String(m.params?.reason ?? "")
      this.nudge()
      this.gate()
    }
    if (m.id === undefined) return
    switch (m.method) {
      case "_qwencode/start_turn":
        // AT ONCE, as the ask above: a late answer breaks the turn. REFUSED
        // only from a note's write until it is in front of the agent, where
        // a turn begun would be cut by the note's prompt. NEVER WHILE IT WAITS
        // AT THE GATE: Qwen Code asks again at 1, 2 and 4 s, then retains the
        // notice until a prompt's turn ends, its notification hold beaten on,
        // so the gate never opens and the note never goes (measured on 0.28.4).
        // AND WHERE THE RUN TAKES NONE (takesTurns): Qwen Code asks only between
        // the agent's turns, so what it answered last is the run's answer.
        if (!this.takesTurns() || (this.sending?.written && !this.sending.delivered)) {
          this.answer(m.id, { accepted: false })
          return
        }
        this.turned++
        this.turns.add(m.params?.turnId)
        this.answer(m.id, {})
        return
      case "craft/drainMidTurnQueue": {
        // AT ONCE, from what is held: the ask's 2 s are Qwen Code's.
        const messages = this.inbox.drain()
        if (messages.length > 0) this.noteTurn = this.turnPrompt
        this.answer(m.id, { messages })
        return
      }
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

// Schedule is the jobs the run scheduled with Qwen Code's own scheduler, read
// off its calls in the session's updates: Qwen Code lists no job to a client
// (qwen/status/session/tasks holds none). A `cron_create` call's result names
// the job it made, `Scheduled <id> (<cron>)`, and a `loop_wakeup` call's the
// one-time wakeup it set, `Loop wakeup <id> scheduled for <ISO time>`, which
// replaces the wakeup pending. Each job's prompt is kept trimmed, as Qwen Code
// keeps it; its fire is a user_message_chunk of that text from `cron` or
// `loop`. A one-time job is gone once it fires, or once its time passes; any
// job, once `cron_delete` names it (all measured on 0.28.4,
// testdata/qwen/0.28.4/schedule.updates.jsonl).
class Schedule {
  constructor(qwenHome, now) {
    // now is the clock jobs are made, fired and due by (scheduleNow).
    this.now = now
    // calls is each scheduling call's tool and input, by its id, until it
    // ends; jobs each job made and not gone, by its id, in the order made.
    // blind is set once the run cannot name every job a fire may be of: a
    // durable job an earlier run left with the project, which Qwen Code fires
    // in this one, or a fire of no job the run saw made.
    this.calls = new Map()
    this.jobs = new Map()
    this.blind = durableJobs(qwenHome)
    this.stopped = false
  }

  // update reads one session/update; the job a fire is of where its text
  // names one alone, else undefined.
  update(u) {
    if (u?.sessionUpdate === "user_message_chunk" && scheduledSources.has(u._meta?.source)) {
      return this.fired(u.content?.text, u._meta.source)
    }
    const id = u?.toolCallId
    if (typeof id !== "string" || (u.sessionUpdate !== "tool_call" && u.sessionUpdate !== "tool_call_update")) return undefined
    const call = this.calls.get(id) ?? {}
    if (typeof u._meta?.toolName === "string") call.tool = u._meta.toolName
    if (!scheduleTools.has(call.tool)) return undefined
    if (u.rawInput && typeof u.rawInput === "object" && Object.keys(u.rawInput).length > 0) call.input = u.rawInput
    this.calls.set(id, call)
    if (u.status !== "completed" && u.status !== "failed") return undefined
    this.calls.delete(id)
    const input = call.input ?? {}
    if (u.status !== "completed") return undefined
    if (call.tool === "cron_delete") {
      this.jobs.delete(String(input.id ?? ""))
      return undefined
    }
    const output = typeof u.rawOutput === "string" ? u.rawOutput : ""
    if (typeof input.prompt !== "string") return undefined
    const prompt = input.prompt.trim()
    if (call.tool === "loop_wakeup") {
      const set = /^Loop wakeup (\S+) scheduled for (\S+)/.exec(output)
      const at = set === null ? NaN : Date.parse(set[2])
      if (Number.isNaN(at)) return undefined
      for (const job of this.jobs.values()) if (job.wakeup) this.jobs.delete(job.id)
      this.jobs.set(set[1], { id: set[1], at, prompt, wakeup: true, recurring: false, made: this.now() })
      return undefined
    }
    const made = /^Scheduled (\S+) \(/.exec(output)
    if (made === null || typeof input.cron !== "string") return undefined
    this.jobs.set(made[1], { id: made[1], cron: input.cron, prompt, recurring: input.recurring !== false,
      durable: input.durable === true, made: this.now() })
    return undefined
  }

  // fired reads a fire's prompt: the job it is of where one alone of those
  // its source fires has that prompt, or a sentinel its echo is of
  // (loopEchoes); its fire then kept and a one-time job gone. A wakeup fires
  // from "loop", a cron job from "cron" (0.28.4's bundle: the scheduler names
  // an @wakeup job's fire "loop"; schedule.updates.jsonl).
  fired(text, source) {
    const echoes = loopEchoes(text)
    const of = [...this.jobs.values()].filter((job) => (source === "loop") === (job.wakeup === true) &&
      (job.prompt === text || echoes.has(job.prompt)))
    if (of.length !== 1) {
      this.blind = true
      return undefined
    }
    const job = of[0]
    job.fired = this.now()
    if (!job.recurring) this.jobs.delete(job.id)
    return job
  }

  // stop says that the run lets no scheduled prompt run any more (Host.fires), job's
  // the newest it stopped, undefined for one of no job seen made.
  stop(job) {
    this.stopped = true
    if (job !== undefined) this.jobs.set(job.id, job)
  }

  // pending is each job left, named for the run's report by its schedule, its
  // kind and its prompt: a session-only job ends as Qwen Code exits, a durable
  // one is kept with the project, which a later run may fire. A one-time job
  // whose time has passed is not left: Qwen Code fired it, or dropped it as
  // the note's turn crossed it. ONCE STOPPED, EACH IS: no fire of one ran.
  pending() {
    const now = this.now()
    return [...this.jobs.values()].filter((job) => job.recurring || this.stopped || !onceDue(job, now)).map(jobName)
  }

  // dueAt is the jobs whose fires Qwen Code may have dropped as a fire at at
  // was folded into another turn, which clears the fires queued behind it
  // (measured on 0.28.4): each recurring job with a minute due since it was
  // made or last seen firing (the folded one's own fire, so never it), and
  // each one-time job due by at, early as 0.28.4's scheduler fires one
  // (onceDue); a one-time job named is gone. unsure is set where it cannot tell: a
  // schedule it cannot read, a job it cannot see (blind), or a caller's
  // reason (a fire of no job it saw made, a continued session).
  dueAt(at, unsure) {
    const dropped = []
    for (const job of this.jobs.values()) {
      const due = job.recurring ? cronDue(job.cron, Math.max(job.made, job.fired ?? 0), at) : onceDue(job, at, true)
      if (due === undefined) unsure = true
      if (!due) continue
      dropped.push(jobName(job))
      if (!job.recurring) this.jobs.delete(job.id)
    }
    return { dropped, unsure: unsure || this.blind }
  }
}

// loopEchoes is the sentinel prompts a fire's text may be the echo of: Qwen
// Code fires a /loop job's sentinel with an echo of its own, never the prompt
// (measured on 0.28.4: `<<loop.md>>`'s told as "Loop tick — tasks from
// project loop.md"). "Loop tick — …" is a loop.md sentinel's alone, and
// "Autonomous loop tick" an autonomous one's or a loop.md one's where loop.md
// is missing (0.28.4's bundle: #executeCronPromptInner's echoText,
// LoopTickResolver.resolve); none for any other text.
const loopMdSentinels = new Set(["<<loop.md>>", "<<loop.md-dynamic>>"])
const loopSentinels = new Set([...loopMdSentinels, "<<autonomous-loop>>", "<<autonomous-loop-dynamic>>"])
function loopEchoes(text) {
  const echo = String(text ?? "").trim()
  if (echo === "Autonomous loop tick") return loopSentinels
  const loopMd = /^Loop tick \u2014 (tasks from (project|home) loop\.md|loop\.md temporarily unavailable)$/.test(echo)
  return loopMd ? loopMdSentinels : new Set()
}

// scheduledSources is the user_message_chunk sources of a scheduled fire's
// prompt, and scheduleTools the calls that make or end a job (0.28.4).
const scheduledSources = new Set(["cron", "loop"])
const scheduleTools = new Set(["cron_create", "cron_delete", "loop_wakeup"])

// cronEarlyMs is how early Qwen Code may fire a one-time job, as read off
// 0.28.4's bundle: computeJitter returns -(hash % MAX_ONESHOT_JITTER_MS), that
// bound 90e3, only where the job's next fire time's getMinutes() % 30 === 0,
// and nothing early for any other one-time job. A recurring job's jitter
// there is +(hash % min(a tenth of its period, 15 minutes)), never early, so
// dueAt counts its minutes from its last fire seen, a late fire still due.
const cronEarlyMs = 90_000

// scheduleNow is the clock the run's scheduling reads: the wall clock. A test
// stops it at a time of its own with a module it preloads (`node --import`,
// testdata/qwen/schedule_clock.mjs) that sets scheduleClock before this runs;
// no variable, flag or setting of a run's reaches it.
const scheduleClock = Symbol.for("crewlet.qwen.scheduleNow")
const scheduleNow = typeof globalThis[scheduleClock] === "function" ? globalThis[scheduleClock] : () => Date.now()

// wakeupSlackMs is how far past a fire's prompt a wakeup set for then counts
// as due by it: a wakeup fires on its own time, and the second covers the
// helper reading the fire later than Qwen Code's timer ran.
const wakeupSlackMs = 1_000

// onceDue is whether a one-time job's time has come by at: a wakeup's own
// time, a cron job's first minute since it was made. Early, as a fire at at
// reads it, a wakeup's time a second past at counts too, and a cron job's
// minute up to cronEarlyMs past at where that minute is a multiple of 30;
// undefined where the job's schedule cannot be read.
function onceDue(job, at, early = false) {
  if (job.wakeup) return job.at <= at + (early ? wakeupSlackMs : 0)
  const first = cronFirst(job.cron, job.made, at + (early ? cronEarlyMs : 0))
  if (first === undefined || first === null) return first === null ? false : undefined
  return first <= at || new Date(first).getMinutes() % 30 === 0
}

// durableJobs is whether an earlier run left durable jobs, which Qwen Code
// fires in this one: any job in a scheduled_tasks.json under its home's tmp
// directory as the run begins (0.28.4 keeps a project's under the project's
// hash, which is not worked out here, so another project's counts too). A
// home it cannot read holds none.
function durableJobs(qwenHome) {
  let dirs = []
  try {
    dirs = fs.readdirSync(path.join(qwenHome, "tmp"))
  } catch {
    return false
  }
  return dirs.some((dir) => {
    try {
      const jobs = JSON.parse(fs.readFileSync(path.join(qwenHome, "tmp", dir, "scheduled_tasks.json"), "utf8"))
      return Array.isArray(jobs) && jobs.length > 0
    } catch {
      return false
    }
  })
}

// cronDue is whether expr, a 5-field cron schedule in local time as Qwen Code
// reads one, names a minute in (from, to]; undefined where it cannot be read.
function cronDue(expr, from, to) {
  const first = cronFirst(expr, from, to)
  return first === undefined ? undefined : first !== null
}

// cronFirst is the first minute in (from, to] expr names (cronDue), null for
// none.
function cronFirst(expr, from, to) {
  const fields = String(expr).trim().split(/\s+/)
  if (fields.length !== 5) return undefined
  const bounds = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]]
  const sets = fields.map((f, i) => cronField(f, bounds[i][0], bounds[i][1]))
  if (sets.some((set) => set === undefined)) return undefined
  if (sets[4].has(7)) sets[4].add(0)
  // EITHER DAY where both day fields are restricted, as cron reads them.
  const either = fields[2] !== "*" && fields[4] !== "*"
  for (let t = Math.floor(from / 60_000) * 60_000 + 60_000; t <= to; t += 60_000) {
    const d = new Date(t)
    const dom = sets[2].has(d.getDate())
    const dow = sets[4].has(d.getDay())
    if (sets[0].has(d.getMinutes()) && sets[1].has(d.getHours()) && sets[3].has(d.getMonth() + 1) &&
      (either ? dom || dow : dom && dow)) return t
  }
  return null
}

// cronField is the values one cron field names within [lo, hi]: a list of
// `*`, a value or a range, each with an optional step; undefined for anything
// else (a name, `@daily`), which cronDue cannot read.
function cronField(field, lo, hi) {
  const out = new Set()
  for (const part of field.split(",")) {
    const m = /^(\*|(\d+)(?:-(\d+))?)(?:\/(\d+))?$/.exec(part)
    if (m === null) return undefined
    const a = m[1] === "*" ? lo : Number(m[2])
    const b = m[1] === "*" ? hi : m[3] !== undefined ? Number(m[3]) : m[4] !== undefined ? hi : a
    const step = m[4] !== undefined ? Number(m[4]) : 1
    if (a < lo || b > hi || a > b || step < 1) return undefined
    for (let v = a; v <= b; v += step) out.add(v)
  }
  return out
}

// jobName is how a run's report names a scheduled job: a cron job by its
// schedule, a wakeup by its time.
function jobName(job) {
  if (job.wakeup) return `${new Date(job.at).toISOString()} (wakeup): ${job.prompt}`
  return `${job.cron} (${job.recurring ? "recurring" : "once"}${job.durable ? ", durable" : ""}): ${job.prompt}`
}

// Inbox is the run's notes: polled from the notes route while the turn runs,
// handed at the next ask, and confirmed read once the chat file records them.
class Inbox {
  constructor(config, out) {
    this.url = config.notes ?? ""
    this.keptFile = config.kept ?? ""
    this.out = out
    // loaded says the run continues a session, whose chat file exists.
    this.loaded = config.load === true
    this.cursor = 0
    // held is fetched and not yet handed; handed is handed and not yet
    // recorded, in the order handed; matched is recorded and not yet known
    // to have reached the model plain (record); owed is confirmed and not yet
    // posted, each with the time of its record, written as its request goes
    // out, null where that does not read.
    this.held = []
    this.handed = []
    this.matched = []
    this.owed = []
    // last is the notes handed last, by one drain or take (kept).
    this.last = []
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
    if (notes.length > 0) this.last = notes
    for (const note of notes) {
      this.handed.push(note)
      this.out({ type: "crewlet_qwen_note", id: note.id, message: note.message })
    }
    return notes.map((note) => note.message)
  }

  // take hands the oldest note held as a prompt of its own, its text whole,
  // which Qwen Code records as a user message of that text alone (plain).
  take() {
    const note = this.held.shift()
    if (note === undefined) return undefined
    note.plain = true
    this.last = [note]
    this.handed.push(note)
    this.out({ type: "crewlet_qwen_note", id: note.id, message: note.message })
    return note.message
  }

  // kept drops, and returns, the notes handed last, which a hook kept from
  // the model: Qwen Code records such a prompt all the same (measured on
  // 0.28.4), so a later
  // reply must not confirm it, here or off the record after the run, which
  // skips each inbox id written to the box's record of the run's start
  // (qwenconfirm.go, qwenRunFrom).
  kept() {
    const notes = this.last
    this.last = []
    this.handed = this.handed.filter((note) => !notes.includes(note))
    this.matched = this.matched.filter((note) => !notes.includes(note))
    const ids = notes.map((note) => note.inbox).filter((id) => typeof id === "string" && /^[^\s]+$/.test(id))
    if (this.keptFile === "" || ids.length === 0) return notes
    try {
      fs.appendFileSync(this.keptFile, ids.map((id) => "kept " + id + "\n").join(""))
    } catch (err) {
      process.stderr.write(`crewlet: the run's record of a note a hook kept could not be written: ${err.message}\n`)
    }
    return notes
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
      this.held.push({ id: note.id, inbox: note.inbox, message: note.message })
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
      this.owed.push(...this.matched.splice(0).map(({ id, seen }) => ({ id, seen })))
    } else if (r?.type === "system" && r?.subtype === "chat_compression") {
      const tail = preserved(r.systemPayload)
      this.matched = this.matched.filter((note) => {
        const n = tail.get(note.message) ?? 0
        tail.set(note.message, n - 1)
        return n > 0
      })
    } else if (r?.type === "user" && (r.subtype === "mid_turn_user_message" || r.subtype === undefined)) {
      const text = r.message?.parts?.[0]?.text
      const at = this.handed.findIndex((note) => (note.plain ? r.subtype === undefined && text === note.message
        : r.subtype !== undefined && text === framing + note.message))
      if (at >= 0) {
        const seen = typeof r.timestamp === "string" ? Date.parse(r.timestamp) : NaN
        this.matched.push({ ...this.handed.splice(0, at + 1)[at], seen: Number.isNaN(seen) ? null : seen })
      }
    }
  }

  // post confirms what is owed, asked again after a failure until bound, saying
  // how long ago each was seen, afresh on every try: the node dates it by its own
  // clock.
  async post(boundMs) {
    const until = Date.now() + boundMs
    let wait = 0
    while (this.owed.length > 0 && !this.refused && Date.now() < until) {
      const ids = this.owed.map((note) => note.id)
      const ago = this.owed.filter((note) => note.seen !== null).map((note) => [note.id, Math.max(0, Date.now() - note.seen)])
      const body = JSON.stringify({ ids, seen_ago_ms: Object.fromEntries(ago) })
      const answer = await request("POST", this.url + "/read", body, Math.max(1, until - Date.now()))
      if (answer.refused) {
        this.refused = true
        return
      }
      if (answer.ok) {
        this.owed = this.owed.filter((note) => !ids.includes(note.id))
        wait = 0
        continue
      }
      wait = wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
      await sleep(Math.min(wait, Math.max(0, until - Date.now())))
    }
  }
}

// turnUpdates is the session/update kinds of a turn's own, never one of the
// session's own bookkeeping (session_info_update, available_commands_update,
// usage_update), which ACP lets come between a turn's updates at any time.
const turnUpdates = new Set(["agent_message_chunk", "agent_thought_chunk", "user_message_chunk", "tool_call", "tool_call_update", "plan"])

// hookSettings names what a hook of source came from: `user` is the home's
// settings.json, `project` that of the directory the run starts in, and
// `extensions` an extension, which Qwen Code names nowhere, so each with such a
// hook is named (measured, 0.28.4 and 0.35.1); another source is named as Qwen
// Code names it.
function hookSettings(source, home) {
  if (source === "user") return `its user settings, ${path.join(os.homedir(), ".qwen", "settings.json")}`
  if (source === "project") return `its project settings, in ${path.join(workingDir(), ".qwen")}`
  if (source === "extensions") {
    const dirs = promptHooked(home)
    if (dirs.length === 1) return `its extension ${dirs[0]}`
    return "one of its extensions" + (dirs.length === 0 ? "" : `, ${dirs.join(" or ")}`)
  }
  return `its ${source} settings`
}

// promptHooked is the directory of each extension in home with a UserPromptSubmit hook: one that
// its manifest holds, or a file of hooks at its root or in hooks/ (measured, 0.28.4 and 0.35.1).
function promptHooked(home) {
  const within = (dir) => entriesOf(dir).map((name) => path.join(dir, name))
  const versions = within(path.join(home, "extension-versions")).flatMap(within)
  return [...within(path.join(home, "extensions")), ...versions].filter((dir) => {
    const from = parsed(path.join(dir, extensionRecord))
    const at = from?.type === "link" ? String(from.source) : dir
    const files = [...within(at), ...within(path.join(at, "hooks"))].filter((file) => file.endsWith(".json"))
    return files.map(parsed).some((said) => (said?.hooks ?? said)?.UserPromptSubmit)
  })
}

// clientRequest is whether update starts a request of the main agent's for a
// client's prompt: its executionLifecycle start under the id Qwen Code gives a
// session/prompt, `<session>########<n>`. A sub-agent's, a notice's turn's and
// a scheduled fire's ids differ (`<session>#<agent>#<n>`, `…########notification…`,
// `…########cron<ms>`), and no other update of a turn carries one (all measured
// on 0.28.4: acp-notice-refused.jsonl, the probe's cron fire).
function clientRequest(update) {
  return mainRequest(update) && /########\d+$/.test(String(update._meta.executionLifecycle.promptId ?? ""))
}

// mainRequest is whether update starts a request of the main agent's, in any
// turn: a client's prompt's, a notice's or a scheduled fire's.
function mainRequest(update) {
  const life = update?._meta?.executionLifecycle
  return update?.sessionUpdate === "agent_message_chunk" && life?.kind === "request" && life.phase === "started" &&
    life.subagentId === undefined
}

// endsWithRunOf is each shell and monitor tasks lists running, which ends with
// the run, by its id and what it runs.
function endsWithRunOf(tasks) {
  return tasks.filter((t) => endsWithRun.has(t?.kind) && t.status === "running")
    .map((t) => ({ id: String(t.id ?? ""), command: String(t.description ?? t.label ?? t.command ?? "") }))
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
    // Written over only where Qwen Code wrote it: it works in the one its first line names.
    if (typeof head.cwd !== "string") throw new Error("its first line names no working directory")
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

// place files the seat's earlier sessions where this directory's dream searches
// them (qwendream.go's qwenSearched): `place <config> <record> <from> <id>:<ms>...`,
// each session's archive unpacked in <from>/<id>, its chat filed under this
// directory's key with ms as its file time, which the dream picks by. UNDER A
// NAME OF ITS OWN, a uuid as the dream wants one: the store may be a link other
// boxes write through, and a copy under the session's id could be taken for the
// session itself there, or removed as a stale copy of it. Each is named in
// <record>, with its digest, before it is there, so what a killed run left is
// known. A session the key holds itself is not filed beside it. Prints
// `<id>:<why> ` for each not filed.
function place() {
  const [record, from, ...sessions] = process.argv.slice(4)
  const { qwenHome } = JSON.parse(fs.readFileSync(configPath, "utf8"))
  for (const word of sessions) {
    const at = word.lastIndexOf(":")
    const id = word.slice(0, at)
    const dated = Number(word.slice(at + 1)) / 1000
    let why = "not_taken"
    try {
      if (fs.lstatSync(chatPath(qwenHome, id), { throwIfNoEntry: false })) why = "in_store"
      else {
        const projects = path.join(from, id, "projects")
        const chat = fs.readdirSync(projects).map((key) => path.join(projects, key, "chats", id + ".jsonl"))
          .find((file) => fs.lstatSync(file, { throwIfNoEntry: false })?.isFile())
        if (!chat) throw new Error("its archive holds no chat file of it")
        const body = fs.readFileSync(chat)
        const target = chatPath(qwenHome, crypto.randomUUID())
        fs.mkdirSync(path.dirname(target), { recursive: true })
        fs.appendFileSync(record, crypto.createHash("sha256").update(body).digest("hex") + " .qwen/" +
          path.relative(qwenHome, target) + "\n")
        // By way of a name the dream does not count, whole and dated.
        const placing = target + ".placing"
        fs.writeFileSync(placing, body, { mode: 0o600 })
        fs.utimesSync(placing, dated, dated)
        fs.renameSync(placing, target)
        fs.rmSync(path.join(from, id), { recursive: true, force: true })
        why = ""
      }
    } catch (err) {
      process.stderr.write(`crewlet: the seat's earlier session ${id} was not handed to Qwen Code's dream: ` +
        String(err?.message ?? err) + "\n")
    }
    if (why) process.stdout.write(`${id}:${why} `)
  }
  return 0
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

// checkoutNames writes to file the first path below dir, the run's own
// directory, that 0.28.4 reads a context file at ([contextNames]), nothing
// where a name leads none there, and, where the launch config is there, makes
// its instruction files those names, in that order, before its rules
// (qwencheckout.go); where the setting names blanks alone, none. Either is said
// on stdout, a line for the run's skip log: 0 done, else 1, said on stderr.
function checkoutNames(dir, file, launch) {
  try {
    const { names, blank, from } = contextNames()
    if (blank) {
      process.stdout.write(`crewlet: ${blank} sets context.fileName to blank names only, so Qwen Code loads no ` +
        "context file, nor the run its repositories': it hands their rules only to a checkout cloned during it\n")
    }
    const own = names.map((name) => path.join(dir, name)).find((at) => at.startsWith(dir + path.sep))
    if (!own && !blank) {
      process.stdout.write(`crewlet: ${from} sets context.fileName to no file below the directory it is read in, so ` +
        "the run is handed its repositories' instructions only for a checkout cloned during it\n")
    }
    fs.writeFileSync(file, own ?? "")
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
    return { names, from: file }
  }
  return { names: ["QWEN.md", "AGENTS.md"] }
}

// ---- the guard -------------------------------------------------------------

// guard is the mode above: 0 where nothing switches the servers args name off,
// else 3, said on stderr.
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
  if (hooks.length > 0) found.push(...hooksOff(hooks, "skill"))
  if (skills.length > 0) found.push(...skillsOff(skills))
  if (found.length === 0) {
    // THE CHECKOUTS' HOOK CARRIES NOTHING ELSE, so where it is off the run
    // goes on, its skip log saying so once Qwen Code stops.
    const off = checkouts.length > 0 ? hooksOff(checkouts, "") : []
    if (off.length > 0 && skipped !== "") {
      fs.appendFileSync(skipped, "crewlet: checkouts cloned during the run are not handed their instructions " +
        "and skills: " + off.join("; ") + "\n")
    }
    return 0
  }
  process.stderr.write("crewlet: Qwen Code would start without what the run's tools or skill loads go through: " +
    found.join("; ") + ". No setting of the run's undoes it, as Qwen Code adds each such list up across its " +
    "settings files and the run never switches on hooks the box switched off; remove the entry. " +
    "The run was not started.\n")
  return 3
}

// hooksOff is why Qwen Code would run none of hooks, the run's own for the tool
// matcher names, a sentence a cause, each measured: `disableAllHooks` truthy as
// JavaScript reads it ("false" too) in the highest of the system defaults, the
// home's and the working directory's settings that set it, a null setting it
// off (a working directory's null over a home's true ran the hooks); and
// QWEN_CODE_SAFE_MODE 1, true, yes or on in any case, or a settings value naming
// a variable, as Qwen Code would set it ([envSet]). The run's environment never
// holds it: the wrapper unsets it, as it does Claude Code's (qwen.go,
// QwenCode.Output). And, from 0.35.1, a file's `hooks.disabled` naming one, but
// the working directory's, which switches its own off alone.
function hooksOff(hooks, matcher) {
  const run = `the run's hook ${hooks.join(", ")}`
  const found = []
  const key = hookKey(matcher)
  for (const file of settingsFiles().slice(0, 2)) {
    if (texts(readSettings(file)?.hooks?.disabled).includes(key)) found.push(`${file}: its hooks.disabled names ${run}`)
  }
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

// hookKey is what `hooks.disabled` calls the run's own hook for the tool matcher
// names, by a digest of what it runs (0.35.1's hook-key.ts); "" for none.
function hookKey(matcher) {
  const own = readSettings(process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH)?.hooks?.PostToolUse ?? []
  const hook = own.find((entry) => entry.matcher === matcher)?.hooks[0]
  if (hook === undefined) return ""
  const runs = JSON.stringify({ type: hook.type, command: hook.command })
  return `v1:PostToolUse:${matcher || "*"}:` + crypto.createHash("sha256").update(runs).digest("hex").slice(0, 16)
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
// skills off, a sentence an entry, each measured on 0.28.4 and 0.35.1:
// `skills.disabled` or `skills.defaultDisabled` naming it by its listed name in
// any case; `skills.disabledLevels` holding "user", the level the run's skills
// directory is read at; and the tool that loads one denied ([deniesSkill]) or
// hidden by its own name; any file's entry counts.
function skillsOff(skills) {
  const fold = (name) => name.toLowerCase().trim()
  const found = []
  for (const file of settingsFiles()) {
    const s = readSettings(file)
    if (s === null) continue
    for (const key of ["disabled", "defaultDisabled"]) {
      for (const name of skills) {
        if (texts(s.skills?.[key]).some((entry) => fold(entry) === fold(name))) {
          found.push(`${file}: its skills.${key} names the run's skill ${name}`)
        }
      }
    }
    if (texts(s.skills?.disabledLevels).includes("user")) {
      found.push(`${file}: its skills.disabledLevels holds "user", the level of the run's skills ${skills.join(", ")}`)
    }
    for (const [key, entry] of denied(s)) {
      const lost = skills.filter((name) => deniesSkill(entry, name))
      if (lost.length > 0) found.push(`${file}: its ${key} entry "${entry}" denies the run's skills ${lost.join(", ")}`)
    }
    if (texts(s.tools?.disabled).some((entry) => entry.trim() === "skill")) {
      found.push(`${file}: its tools.disabled hides the tool that loads the run's skills ${skills.join(", ")}`)
    }
  }
  return found
}

// deniesSkill is whether the permission rule keeps the run from loading its
// skill name, as Qwen Code reads one: the tool that loads skills, by any of its
// three names, whole, or for the skill it names, as it is or behind `skill:` in
// any case with `*` for whatever stands there.
function deniesSkill(rule, name) {
  const [, tool, only] = /^([^(]*)(?:\((.*)\))?$/s.exec(rule.trim()) ?? []
  if (!["skill", "Skill", "SkillTool"].includes(tool?.trim())) return false
  if (!only?.includes(":")) return !only || only === name
  return only.split(",").map((part) => part.trim()).filter((part) => part !== "").every((part) => {
    const [, key, glob] = /^([a-zA-Z_]\w*)\s*:(.*)$/s.exec(part) ?? []
    if (key === undefined) return part === name
    const wild = glob.trim().replace(/[.+?^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*")
    return key === "skill" && new RegExp("^" + wild + "$", "is").test(name)
  })
}

// defaultsEnv is the environment Qwen Code starts in: the helper's, and where
// the box names a defaults file of its own (QWEN_CODE_SYSTEM_DEFAULTS_PATH),
// which 0.28.4 reads in place of Crewlet's beside the run's settings, that
// file written over Crewlet's at config.defaults, the box's keys winning, and
// named instead. Crewlet's defaults stay below every tier of the box's (qwen.go,
// qwenDefaults); a box file that does not read is passed over, as Qwen Code
// reads it as empty.
function defaultsEnv(config) {
  const theirs = process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH
  if (!theirs || !config.defaults || path.resolve(theirs) === path.resolve(config.defaults)) return process.env
  const ours = readSettings(config.defaults) ?? {}
  const merged = readSettings(theirs) ?? {}
  const memory = merged.memory !== null && typeof merged.memory === "object" && !Array.isArray(merged.memory)
    ? merged.memory : {}
  merged.memory = { ...(ours.memory ?? {}), ...memory }
  try {
    fs.writeFileSync(config.defaults, JSON.stringify(merged, null, 2))
  } catch (err) {
    process.stderr.write(`crewlet: could not write Crewlet's Qwen Code defaults under the box's ${theirs}: ${err.message}\n`)
    return process.env
  }
  return { ...process.env, QWEN_CODE_SYSTEM_DEFAULTS_PATH: config.defaults }
}

// trustStart has Qwen Code run the hooks of the settings in the directory it starts
// in, which it passes over where nobody trusted that directory (measured, 0.28.4 and
// 0.35.1): the run's own settings, which leave trust off (qwen.go, qwenSettings), switch
// it on, and the list of what a person trusts names THE WHOLE BOX, since a `qwen` the
// run starts itself in a directory on no list is refused its tools (measured, both).
// NOT IN A REPOSITORY'S CHECKOUT (inCheckout), whose hooks are not the seat's. The list
// goes first: with trust on and no list, the run itself has neither its tools nor its
// documents.
function trustStart(config) {
  if (inCheckout(config)) return
  const own = process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH
  try {
    const settings = JSON.parse(fs.readFileSync(own, "utf8"))
    settings.security.folderTrust.enabled = true
    fs.writeFileSync(process.env.QWEN_CODE_TRUSTED_FOLDERS_PATH, JSON.stringify({ "/": "TRUST_FOLDER" }))
    fs.writeFileSync(own, JSON.stringify(settings, null, 2)) // in place, so its mode stays: it holds the run's key
  } catch (err) {
    process.stderr.write(`crewlet: the hooks of ${path.join(workingDir(), ".qwen", "settings.json")} don't run: ${err.message}\n`)
  }
}

// inCheckout is whether Qwen Code starts in a repository's checkout, as it is now or as a
// launch in this box recorded it: what the `.qwen` there says is the repository's.
function inCheckout(config) {
  const at = workingDir()
  return Boolean(fs.lstatSync(path.join(at, ".git"), { throwIfNoEntry: false })) ||
    texts(parsed(config.checkouts)).some((dir) => realpath(dir) === at)
}

// extensionRecord is the file in an extension's directory where Qwen Code says where it had it
// from, and extensionManifests those it loads one by: from a directory with neither it loads
// none (measured, 0.28.4 and 0.35.1). fetchedTypes is the types of those it fetched.
const extensionRecord = ".qwen-extension-install.json"
const extensionManifests = ["qwen-extension.json", "plugin.json"]
const fetchedTypes = new Set(["git", "github-release", "npm", "archive-url"])

// nameIn is the name the manifests in dir give the extension there, as Qwen Code reads them: an
// Agent Plugin's before its own (read, 0.28.4 and 0.35.1).
function nameIn(dir) {
  const [own, plugin] = extensionManifests.map((name) => parsed(path.join(dir, name)))
  return (String(plugin?.$schema).startsWith("https://agent-plugins.org/schemas/") ? plugin : own)?.name
}

// extensions installs again each extension the box lacks (lackedExtensions), atOnce at a time and
// none past boundMs, and says which did not come and why. NO RUN ENDS OVER ONE: the seat keeps
// it, and its next run tries again.
async function extensions() {
  const config = parsed(configPath)
  const { dir, atOnce, boundMs } = config.extensions
  const store = path.join(config.qwenHome, "extension-store")
  if (inHome(store)) switchesDecide(store)
  const lacked = lackedExtensions(config)
  if (lacked.length === 0) return
  const live = new Set()
  for (const sig of ["SIGTERM", "SIGINT", "SIGHUP"]) {
    process.on(sig, () => {
      live.forEach(killGroup)
      process.exit(stoppedExit)
    })
  }
  const until = Date.now() + boundMs
  const missing = []
  let next = 0
  await Promise.all(Array.from({ length: atOnce }, async () => {
    while (next < lacked.length) {
      const i = next++
      const { name, declared } = lacked[i]
      let why
      try {
        why = await bringExtension(lacked[i], config.qwenHome, { dir: path.join(dir, String(i)), until, live })
      } catch (err) {
        why = err.message
      }
      if (why !== "") missing[i] = { name, ...(declared ? { declared: true } : {}), why }
    }
  }))
  const said = missing.filter(Boolean)
  if (said.length > 0) process.stdout.write(JSON.stringify({ type: "crewlet_qwen_extensions", missing: said }) + "\n")
  try {
    fs.rmSync(dir, { recursive: true, force: true })
  } catch {} // the clear of the next launch has what stays
}

// switchesDecide leaves it to the seat's file of switches which of the home's extensions are on.
// Qwen Code has them in a state of its own too, which stays in a kept box: a switch for one
// directory stands there when the file no longer holds it (measured, 0.35.1), and where the
// state is gone its last copy comes back, over the file (read). So the state stays, less what
// it says of the home's, and dated before the file, whose word Qwen Code then takes. What it
// says of an extension installed for one directory may stand nowhere else.
function switchesDecide(store) {
  const files = ["state.json", "state.previous.json"].map((name) => path.join(store, name))
  const state = files.map(parsed).find((read) => read?.extensions)
  files.forEach((file) => fs.rmSync(file, { force: true }))
  if (state === undefined) return
  const { legacyProjectionRemainder, ...rest } = state
  replaceFile(files[0], JSON.stringify({ ...rest, extensions: {} }, null, 2))
  fs.utimesSync(files[0], 1, 1)
}

// lackedExtensions is each extension the box lacks: one of the home's that Qwen Code fetched and
// that does not stand in the directory of its name, where an install puts it. A launch lays one by
// its record alone (memorypackages.go), and A COPY A RUN MADE in a directory of its own would end
// every start of a box that is kept, where the first stands too (measured, 0.35.1). And one that
// the directory Qwen Code starts in declares, switched on, and whose version is nowhere in the
// home. None where they would go to a place outside the box's home, by a link of the box's: what
// is there is not the seat's (memoryfolder.go).
function lackedExtensions(config) {
  const at = workingDir()
  const [installed, versioned] = ["extensions", "extension-versions"].map((name) => path.join(config.qwenHome, name))
  const lacked = (inHome(installed) ? entriesOf(installed) : []).flatMap((name) => {
    const dir = path.join(installed, name)
    const from = fs.lstatSync(dir).isDirectory() ? parsed(path.join(dir, extensionRecord)) : null
    return fetchedTypes.has(from?.type) && nameIn(dir) !== name ? [{ name, args: installArgs(from) }] : []
  })
  const declarations = path.join(at, ".qwen", "extensions.json")
  if (inCheckout(config) || !inHome(versioned) || !inHome(declarations)) return lacked
  return lacked.concat(Object.entries(parsed(declarations)?.extensions ?? {}).flatMap(([name, declared]) => {
    const from = declared?.source
    if (typeof from?.source !== "string" || declared.enabled === false || [".", ".."].includes(name)) return []
    const source = ["link", "local"].includes(from.type) ? path.resolve(at, from.source) : from.source
    const version = from.type === "link" ? `link:${realpath(source)}` : declared.versionKey
    const versions = path.join(versioned, name)
    if (entriesOf(versions).some((slot) => standing(path.join(versions, slot))?.versionKey === version)) return []
    return [{ name, declared, args: [...installArgs({ ...from, source }), "--scope", "project"] }]
  }))
}

// installArgs is the arguments by which Qwen Code installs what it had from, the source in a
// record or a declaration, again: at the newest that source has, a version or a ref asked for
// being part of it (measured, 0.28.4 and 0.35.1).
function installArgs(from) {
  if (from.type === "link") return ["link", from.source]
  return ["install", from.pluginName ? `${from.source}:${from.pluginName}` : from.source, "--consent",
    ...(from.ref ? ["--ref", from.ref] : []), ...(from.registryUrl ? ["--registry", from.registryUrl] : []),
    ...(from.autoUpdate ? ["--auto-update"] : []), ...(from.allowPreRelease ? ["--pre-release"] : [])]
}

// standing is the record of the extension that stands whole in dir, null for none: with its
// manifest, which putExtension moves there last, or a link, which has its manifest elsewhere.
function standing(dir) {
  const record = parsed(path.join(dir, extensionRecord))
  return record?.type === "link" || extensionManifests.some((name) => fs.existsSync(path.join(dir, name))) ? record : null
}

// bringExtension installs one in a home and a directory of its own under run.dir and moves what came
// to its place under home; it is why it did not come, "" where it did. IN A HOME OF ITS OWN: in
// the seat's, Qwen Code refuses one whose record stands there (measured, 0.28.4 and 0.35.1), and a
// run that is stopped meanwhile would leave half of one. JUDGED BY WHAT IS THERE: an install that
// asks a question nobody can answer ends as one that worked does (measured, both).
async function bringExtension(one, home, run) {
  const own = path.join(run.dir, "home")
  const at = path.join(run.dir, "start")
  const declarations = path.join(at, ".qwen", "extensions.json")
  // What stands in its place is no extension from here on, whatever becomes of this.
  if (!one.declared) extensionManifests.forEach((name) => fs.rmSync(path.join(home, "extensions", one.name, name), { force: true }))
  fs.rmSync(run.dir, { recursive: true, force: true })
  fs.mkdirSync(own, { recursive: true })
  fs.mkdirSync(path.dirname(declarations), { recursive: true })
  if (one.declared) fs.writeFileSync(declarations, JSON.stringify({ version: 1, extensions: { [one.name]: one.declared } }))
  const why = await runExtensions(one.args, own, at, run)
  const root = path.join(own, one.declared ? "extension-versions" : "extensions")
  const found = (name) => {
    const dir = path.join(root, name)
    return (one.declared ? entriesOf(dir).map((slot) => path.join(dir, slot)) : [dir]).find(standing)
  }
  const came = found(one.name)
  if (came === undefined) {
    // A RELEASE THAT KNOWS NO DECLARATION installed it for the home (measured, 0.28.4): its runs
    // lack nothing.
    if (one.declared && standing(path.join(own, "extensions", one.name))) return ""
    const other = entriesOf(root).find(found)
    return other === undefined ? why : `its source has one named ${other} in its place`
  }
  retell(came, own, home)
  putExtension(came, path.join(home, path.relative(own, came)))
  if (one.declared) declareAgain(one, parsed(declarations).extensions[one.name])
  return ""
}

// declareAgain puts what Qwen Code now declares of one over what the directory it starts in
// declares. BY THE PATH IT HAD THERE, for one from a directory of the box: seen from a directory of
// its own, Qwen Code says an absolute one, a link's version too.
function declareAgain({ name, declared }, now) {
  const { source, versionKey } = declared
  const was = { link: { source, versionKey }, local: { source } }[source.type]
  const file = realpath(path.join(workingDir(), ".qwen", "extensions.json"))
  const all = parsed(file)
  all.extensions[name] = { ...now, ...was }
  replaceFile(file, JSON.stringify(all, null, 2) + "\n")
}

// runExtensions runs `qwen extensions` with args in at and the home own, and is why nothing came of
// it, should nothing have. A link asks whether it may and has no flag that says so (measured,
// 0.28.4 and 0.35.1): it is told yes, and nothing else it may ask is answered.
function runExtensions(args, own, at, { until, live }) {
  return new Promise((resolve) => {
    const child = spawn("qwen", ["extensions", ...args], { cwd: at, env: { ...process.env, QWEN_HOME: own }, detached: true })
    let said = ""
    let late = false
    const timer = setTimeout(() => {
      late = true
      if (child.pid) killGroup(child.pid)
    }, Math.max(until - Date.now(), 0))
    const over = (why) => {
      clearTimeout(timer)
      live.delete(child.pid)
      resolve(late ? "the time a run has to fetch what its box lacks was over" : why)
    }
    if (child.pid) live.add(child.pid)
    for (const words of [child.stdout, child.stderr]) {
      words.setEncoding("utf8").on("data", (text) => {
        said = (said + text).slice(-saidMost)
      })
    }
    child.on("error", (err) => over("Qwen Code could not be started: " + err.message))
    child.on("close", (code) => over(code === 0 ? "its install asked for something, and nobody is there to give it" : installSaid(said)))
    child.stdin.on("error", () => {}) // over before it read it
    child.stdin.end(args[0] === "link" ? "y\n" : "")
  })
}

// saidMost is how much of an install's last words is kept, and installSaid why it failed in them,
// at most whyMost of it: what git gave up on, or else the first line that is no warning of node's.
const saidMost = 16_384
const whyMost = 500
function installSaid(said) {
  const lines = said.split("\n").map((line) => line.trim()).filter((line) => line !== "" && !/^\((?:node:\d+\) |Use `node )/.test(line))
  const why = lines.find((line) => line.startsWith("fatal: ")) ?? lines[0] ?? "Qwen Code did not say why"
  return why.replace(/^fatal: /, "").slice(0, whyMost)
}

// retell has each file under dir name to where it names from: an install writes the directory it
// installs into into the documents of a plugin of another harness (measured, 0.28.4 and 0.35.1).
function retell(dir, from, to) {
  const [was, is] = [from, to].map((name) => Buffer.from(name).toString("latin1"))
  for (const entry of fs.readdirSync(dir, { withFileTypes: true, recursive: true })) {
    if (!entry.isFile()) continue
    const file = path.join(entry.parentPath, entry.name)
    const text = fs.readFileSync(file, "latin1")
    if (text.includes(was)) fs.writeFileSync(file, text.replaceAll(was, () => is), "latin1")
  }
}

// putExtension moves what stands in came to the directory to, in place of all but the record
// there: that one is replaced near the end, since an extension without one is gone from the seat's
// set, and the manifests come last (standing).
function putExtension(came, to) {
  const last = [extensionRecord, ...extensionManifests]
  fs.mkdirSync(to, { recursive: true })
  for (const name of entriesOf(to)) {
    if (name !== extensionRecord) fs.rmSync(path.join(to, name), { recursive: true, force: true })
  }
  for (const name of entriesOf(came).sort((a, b) => last.indexOf(a) - last.indexOf(b))) {
    move(path.join(came, name), path.join(to, name))
  }
}

// move moves from to to, by way of a copy beside to where they are on two file systems.
function move(from, to) {
  try {
    fs.renameSync(from, to)
  } catch (err) {
    if (err.code !== "EXDEV") throw err
    fs.cpSync(from, to + ".crewlet", { recursive: true, verbatimSymlinks: true })
    fs.renameSync(to + ".crewlet", to)
  }
}

// inHome is whether dir, which may not be there yet, lies in the box's home, links followed.
function inHome(dir) {
  while (!fs.existsSync(dir)) dir = path.dirname(dir)
  return (realpath(dir) + path.sep).startsWith(realpath(os.homedir()) + path.sep)
}

// entriesOf is the names in dir, none for one that is not there or cannot be read.
function entriesOf(dir) {
  try {
    return fs.readdirSync(dir).sort()
  } catch {
    return []
  }
}

// killGroup kills the process pid and all it started.
function killGroup(pid) {
  try {
    process.kill(-pid, "SIGKILL")
  } catch {} // over already
}

// parsed is the JSON file holds, null for none or what is no JSON.
function parsed(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8").replace(/^\uFEFF/, ""))
  } catch {
    return null
  }
}

// secondModel is the model a person's settings name for Qwen Code to call beside the
// run's own (`fastModel`), the highest file that sets it deciding: its name, alone or
// behind its protocol (`openai:name`), without the address its menu writes past a NUL.
function secondModel() {
  const set = settingsFiles().map((file) => readSettings(file)?.fastModel).findLast((one) => one !== undefined)
  return typeof set === "string" ? set.split("\0")[0].trim() : set
}

// refusal is a refused request (countRequests) in the words of the run's log.
function refusal(failure) {
  return `the model ${JSON.stringify(failure.model)} was refused (${failure.kind}). If a row of the settings' ` +
    "modelProviders names that model, its envKey has to name a variable with a key for its endpoint"
}

// agentMinutes is Qwen Code's own limit on each of memory's agents,
// memory.agentTimeoutMinutes, as it resolves it in env: the system tier over the
// home's over the defaults file, a working directory's dropped (with a warning,
// read: 0.28.4's and 0.30.9's WORKSPACE_RESTRICTED_SETTINGS). Undefined where it is
// unset, or no value its Config keeps (null, or not at or above 0 as JavaScript
// compares); 0 is no limit.
function agentMinutes(env) {
  const system = env.QWEN_CODE_SYSTEM_SETTINGS_PATH || "/etc/qwen-code/settings.json"
  for (const file of [system, path.join(os.homedir(), ".qwen", "settings.json"),
    env.QWEN_CODE_SYSTEM_DEFAULTS_PATH || path.join(path.dirname(system), "system-defaults.json")]) {
    const memory = readSettings(file)?.memory
    if (memory === null || typeof memory !== "object" || !Object.hasOwn(memory, "agentTimeoutMinutes")) continue
    const minutes = memory.agentTimeoutMinutes
    return minutes !== null && minutes >= 0 ? Number(minutes) : undefined
  }
  return undefined
}

// memoryBoundMs is how long the run waits for memory's own agents past the turn, by
// Qwen Code's own limit on each (agentMinutes). Unset, config.memoryChainMs, the
// agents' own limits' longest chain; T, twice T, a chain being two agents; each with
// config.memoryAnswerMs for the last answer (qwen.go, qwenMemoryChain). None is past
// config.passBoundMs, the engine's bound on a harness's passes (qwen.go,
// qwenPassBound), which 0 is.
function memoryBoundMs(config, env) {
  const minutes = agentMinutes(env)
  if (minutes === undefined) return config.memoryChainMs + config.memoryAnswerMs
  return minutes === 0 ? config.passBoundMs : Math.min(2 * minutes * 60_000 + config.memoryAnswerMs, config.passBoundMs)
}

// extractionAsks is the most plain requests an extraction makes on release, an answered
// one before the last being no failure: what to keep of the person's words, and that once
// more where a fact is no exact quote of them (read: 0.32.0's extractIncrementally); from
// 0.34.0 which of their words to look at before both, which may be enough alone (read: its
// selectIncrementalChanges). One it cannot read counts as the newest: WAITED FOR TOO LONG, a
// run's end is late; too short, its memory is lost.
function extractionAsks(release) {
  const [major, minor] = String(release ?? "").split(".").map(Number)
  return major === 0 && minor < 34 ? 2 : 3
}

// extractBoundMs is how long the run waits for an extraction that is plain requests:
// Qwen Code's own limit over them all, which cuts them short where they stand, so
// with no room past it. Unset, config.memoryExtractMs (qwen.go, qwenMemoryExtract).
function extractBoundMs(config, env) {
  const minutes = agentMinutes(env)
  if (minutes === undefined) return config.memoryExtractMs
  return minutes === 0 ? config.passBoundMs : Math.min(minutes * 60_000, config.passBoundMs)
}

// memoryOff is whether the run's own settings, above every other, have memory off.
function memoryOff(env) {
  const system = env.QWEN_CODE_SYSTEM_SETTINGS_PATH
  return Boolean(system) && readSettings(system)?.memory?.enableManagedAutoMemory === false
}

// memoryBase is where Qwen Code keeps the run's memory outside its workspace.
function memoryBase(env) {
  return env.QWEN_CODE_MEMORY_BASE_DIR || path.join(os.homedir(), ".qwen-memory")
}

// projectKeys is the directories under the memory's projects/, one a workspace, none
// where it cannot be read: no run of this box's has written there.
function projectKeys(base) {
  try {
    return fs.readdirSync(path.join(base, "projects"))
  } catch {
    return []
  }
}

// memoryPlaces is where the run's memory lies: records, each file extractRecord may
// be, and holds, whether a file is one of its notes, the user's, the project's or the
// team's. QWEN_CODE_MEMORY_LOCAL moves the project's into the working directory (read:
// 0.32.0's getAutoMemoryRoot).
function memoryPlaces(env) {
  const base = memoryBase(env)
  const local = env.QWEN_CODE_MEMORY_LOCAL === "1" ? path.join(workingDir(), ".qwen") : undefined
  const states = () => local === undefined ? projectKeys(base).map((key) => path.join(base, "projects", key)) : [local]
  return {
    records: () => states().map((dir) => path.join(dir, extractRecord)),
    holds: (file) => {
      const at = path.resolve(workingDir(), file)
      return [path.join(base, "memories"), ...states().map((dir) => path.join(dir, "memory"))]
        .some((dir) => at.startsWith(dir + path.sep)) || at.includes(path.join(path.sep, ".qwen", "team-memory", path.sep))
    },
  }
}

// notesWaiting is the notes config.rewriting names, each at its file in this box
// with what tells it done and how long it was when last looked at, a rewrite
// keeping its length, by the scope Qwen Code rewrites them in, and none where the
// run's memory is off. A stored path names the run's memory directory and the
// project's by names of their own (harnessmemory.go, memoryKeyToken): the box names
// the first in its environment, and the second is the one directory there.
function notesWaiting(config, env) {
  if (memoryOff(env)) return []
  const base = memoryBase(env)
  const project = ".qwen-memory/projects/crewlet-workspace/"
  const files = (stored) => {
    if (!stored.startsWith(".qwen-memory/")) return [path.join(os.homedir(), stored)]
    if (!stored.startsWith(project)) return [path.join(base, stored.slice(".qwen-memory/".length))]
    return projectKeys(base).map((key) => path.join(base, "projects", key, stored.slice(project.length)))
  }
  return [config.rewriting?.project, config.rewriting?.user].map((notes) => ({
    files: (notes ?? []).flatMap(files).filter((file) => noteText(file) !== null).map((file) => {
      const was = noteText(file)
      const one = { file, chars: noteParts(was).chars, done: () => {
        const now = noteText(file)
        if (now !== null) one.chars = noteParts(now).chars
        return noteDone(was, now)
      } }
      return one
    }) })).filter((scope) => scope.files.length > 0)
}

// noteParts is a note's front matter, "" for none, and how many characters of it
// Qwen Code counts against a turn's: those past the front matter's closing line.
function noteParts(text) {
  const parts = /^---\r?\n([^]*?)\r?\n---([^]*)$/.exec(text)
  return { front: parts?.[1] ?? "", chars: (parts?.[2] ?? text).length }
}

// noteDone reports whether a note that read was is done being rewritten as it
// reads now: gone, or changed and with the front matter a rewrite leaves, which
// tells one from what the run's own agent changed of it.
function noteDone(was, now) {
  if (now === null) return true
  const { front } = noteParts(now)
  return now !== was && noteFields.every((field) => new RegExp(`^${field}:`, "m").test(front))
}

// changedAfter reports whether file was last written past the millisecond at, by
// the box's one clock, which stamps Qwen Code's requests too; no for one gone,
// which no rewrite leaves.
function changedAfter(file, at) {
  try {
    return Math.floor(fs.statSync(file).mtimeMs) > at
  } catch {
    return false
  }
}

// noteText is the note at file, null for none.
function noteText(file) {
  try {
    return fs.readFileSync(file, "utf8")
  } catch {
    return null
  }
}

// replaceFile writes text to file, whole or not at all: what a kill leaves beside it has the
// ending of Qwen Code's own such files, which no take keeps (qwenfolder.go).
function replaceFile(file, text) {
  fs.writeFileSync(file + ".next.tmp", text)
  fs.renameSync(file + ".next.tmp", file)
}

// writeMarker writes body to file, one JSON line, whole or not at all: the
// engine reads it from outside the box. False where it could not be, said on
// stderr: the run then ends as one with no passes does.
function writeMarker(file, body) {
  try {
    replaceFile(file, JSON.stringify(body) + "\n")
    return true
  } catch (err) {
    process.stderr.write(`crewlet: could not write ${file}: ${err.message}\n`)
    return false
  }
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

// texts is each text of values, lists or none.
function texts(...values) {
  return values.flatMap((v) => (Array.isArray(v) ? v : [])).filter((e) => typeof e === "string" && e !== "")
}

// denied is each permission rule the settings s deny by, with the key of its
// list, that of an older shape under the one it is today.
function denied(s) {
  return [...texts(s.permissions?.deny).map((rule) => ["permissions.deny", rule]),
    ...texts(s.tools?.exclude, s.excludeTools).map((rule) => ["tools.exclude", rule])]
}

// switchedOff is what the settings files below the run's take away of
// servers, a sentence each: the home's, the working directory's unless it is
// the home, and the system defaults, read as 0.28.4 reads them (its settings
// of an older shape, `excludeMCPServers`, `allowMCPServers` and
// `excludeTools`, included). `mcp.excluded` names a server by its name or a
// glob of `*` and `?`, case kept; `permissions.deny` and `tools.exclude` deny
// a server's tools by `mcp__<server>`, a tool's qualified name or a trailing
// `*` with something before it, a rule with a specifier never; `tools.disabled`
// hides a tool by its qualified name alone; and the `mcp.allowed` lists, joined
// across the files, must name the server where any file holds one (each
// measured on 0.28.4 and 0.35.1).
function switchedOff(servers) {
  const home = os.homedir()
  const files = [path.join(home, ".qwen", "settings.json")]
  if (realpath(process.cwd()) !== realpath(home)) files.push(path.join(process.cwd(), ".qwen", "settings.json"))
  files.push(process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH || path.join(path.dirname(
    process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH || "/etc/qwen-code/settings.json"), "system-defaults.json"))
  const found = []
  const allowed = []
  for (const file of files) {
    const s = readSettings(file)
    if (s === null) continue
    const why = []
    for (const name of servers) {
      const qualified = `mcp__${name}__`
      for (const entry of texts(s.mcp?.excluded, s.excludeMCPServers)) {
        if (globMatch(name, entry)) why.push(`its mcp.excluded entry "${entry}" takes the server ${name} away`)
      }
      for (const [key, entry] of denied(s)) {
        const rule = entry.trim().replace(/\(\)$/, "") // no specifier
        if (rule.includes("(")) continue
        const stem = rule.endsWith("*") ? rule.slice(0, -1) : null
        const hits = stem === null
          ? rule === `mcp__${name}` || rule.startsWith(qualified)
          : stem !== "" && (qualified.startsWith(stem) || stem.startsWith(qualified))
        if (hits) why.push(`its ${key} entry "${entry}" denies the tools of the server ${name}`)
      }
      for (const entry of texts(s.tools?.disabled)) {
        if (entry.trim().startsWith(qualified) && !entry.includes("*")) {
          why.push(`its tools.disabled entry "${entry}" hides a tool of the server ${name}`)
        }
      }
    }
    if (Array.isArray(s.mcp?.allowed) || Array.isArray(s.allowMCPServers)) {
      allowed.push({ file, entries: texts(s.mcp?.allowed, s.allowMCPServers) })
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
  // EXIT ONCE THE RUN IS OVER: a held run's hold client keeps a child, which
  // would keep node alive past it.
  process.exit(await run())
} else if (mode === "restore") {
  process.exitCode = restore()
} else if (mode === "place") {
  process.exitCode = place()
} else if (mode === "guard") {
  process.exitCode = guard(process.argv.slice(3))
} else if (mode === "checkouts") {
  process.exitCode = checkoutNames(process.argv[3], process.argv[4], process.argv[5])
} else if (mode === "extensions") {
  await extensions()
} else {
  process.stderr.write(`crewlet: qwen-helper.mjs has no mode ${JSON.stringify(mode)}\n`)
  process.exitCode = 2
}
