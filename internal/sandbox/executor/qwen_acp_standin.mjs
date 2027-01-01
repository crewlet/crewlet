// A stand-in for `qwen --acp` that replays Qwen Code 0.28.4's own ACP
// messages, captured on the build VM (testdata/qwen/0.28.4/acp-*.jsonl), to
// the helper the suite drives (qwen_helper_test.go). Each capture line is the
// probe's log of one message: `dir` out (the probe's) or in-* (Qwen Code's).
// The stand-in answers each request of the helper's with the capture's answer
// to the same method, and on session/prompt replays the turn: every
// notification as captured, every request Qwen Code made of its host (the
// mid-turn drain) sent again and its answer awaited, and the prompt's answer
// last. The capture's session id is replaced with the one the helper creates.
//
// Driven by its environment:
//   QWEN_FAKE_START   the capture answering initialize, session/new and the
//                     MCP status, in order (the bridge disconnected, then
//                     connected)
//   QWEN_FAKE_RELEASE the release it says at initialize that it is, the capture's
//                     own unless set
//   QWEN_FAKE_TURN    the capture whose turn session/prompt replays
//   QWEN_FAKE_HOME    the home Qwen Code records sessions under
//   QWEN_FAKE_LOG     where the stand-in writes what it saw, a JSON line each,
//                     its argv first
//   QWEN_FAKE_NEVER_CONNECT  the MCP status never says connected
//   QWEN_FAKE_AWAIT_NOTES    asks again at a drain until it has been handed
//                     notes at that many drains (1 for any set value but a
//                     count), as later tool batches would
//   QWEN_FAKE_DIE_AFTER_NOTE exits at once after it is handed a note, before
//                     recording it
//   QWEN_FAKE_SHRINK_AFTER_NOTE once handed a note, cuts the chat file back
//                     to its first reply after its first note's record, a
//                     rewrite shorter than the file was, and exits recording
//                     nothing
//   QWEN_FAKE_CHAT_SEED a chat file of Qwen Code's laid in place before the
//                     prompt is answered
//   QWEN_FAKE_TELEMETRY_SEED the file beside it that 0.31.0 records requests
//                     in, laid likewise
//   QWEN_FAKE_SEED_LATE lays both that many milliseconds after context_usage is
//                     answered, which the helper asks last before a turn's end, or,
//                     for "stop", never, and stops the helper then
//   QWEN_FAKE_TURN_MARK a file written as a turn after the brief's opens to
//                     drain a note (drain), which a test's bridge holds the
//                     note back for
//   QWEN_FAKE_COMPACT a file of one chat_compression record of Qwen Code's,
//                     recorded between the notes' records and the response
//                     after them
//   QWEN_FAKE_UNRECORDED_NOTE records nothing of the notes of that many-th
//                     drain to hand any (1 for any set value but a number),
//                     and goes on as though it had
//   QWEN_FAKE_FAIL_AFTER_NOTE fails the request that carries the notes of
//                     that many-th drain to hand any (1 for any set value but a
//                     count) once they are recorded: no reply is recorded,
//                     and the prompt is answered with an error
//   QWEN_FAKE_BACKGROUND what the turn left in the background, as JSON: launched,
//                     the calls of the agents it starts there; told, those
//                     whose end it is told of inside that turn; and asks, an
//                     answer to each ask of the session's tasks in order (the
//                     last one's tasks again), each its tasks (when one
//                     started by its starts, "brief" or "now") and then the turns Qwen
//                     Code opens, each the call it is about (toolUseId, none for
//                     a shell's), the call of the agent it gives more work
//                     (again), a note it drains and a hook keeps (drain), a
//                     hook letting a prompt by and a reply (hookSays), its
//                     reply's text and how it ends (reason, none
//                     for one only a cancel ends); stopAt, the ask at which
//                     the helper is told to stop; updates, the session/update
//                     objects the brief's turn sends first (a cron call's, a
//                     cron fire's); and, for a held run, at an ask, busy
//                     "start" or "end", a cron turn of the session's own that
//                     begins (its fire's prompt busyText, and says, what its
//                     agent says and calls before the turn ends) or ends;
//                     startTurn, a notification turn asked for there, of a
//                     shell where true, or of the sub-agent whose call it names
//                     (agent), which says text once taken; gaveUp, the tasks
//                     in their place once a refused notice is kept for good;
//                     jobsLeft, how Qwen Code sums up the jobs still due as it
//                     cancels a cron turn; and requests, the
//                     requests sub-agents make there, each of agent's and with
//                     its outcome (success where unset); wakeup,
//                     a wakeup pending from the brief's end on, beaten as a
//                     session hold as 0.33.1 and 0.34.0 beat one; fold,
//                     a scheduled fire as the next prompt after the brief
//                     comes in: its prompt, its source (cron where unset),
//                     its time (once the minute the brief's turn ended in is
//                     over, or atMs after the brief's turn ended), whether it
//                     comes after that prompt's turn shows instead (after;
//                     a blocked prompt's, after the notice of its block, or
//                     during "hook", between its hook's end and that notice),
//                     and how long that turn then says nothing (slowMs);
//                     drain, the fire's turn draining a note a hook keeps;
//                     brief, the fire coming in the brief's turn instead,
//                     after its request, before its answer, a turn of its own
//                     that says says as busy's does;
//                     early, the brief replayed in a minute's first 30 s, the
//                     minute after it no multiple of 30, its updates'
//                     @IN<ms>@ made the ISO time that far ahead and
//                     @CRONNEXT@ the schedule of the minute after, all by the
//                     clock QWEN_FAKE_CLOCK_MS stops, as the test's preload
//                     stops the helper's (testdata/qwen/schedule_clock.mjs);
//                     slowMs, how long that prompt's turn takes before its
//                     request starts;
//                     crossNotice, a sub-agent's (its call) whose end crosses
//                     that prompt's write: its display chunk and its turn's
//                     ask come as the prompt does, the turn run first where
//                     taken and, refused, asked anew as the prompt's turn
//                     ends, before its answer (0.28.4 asks for no turn while a
//                     prompt is pending); blockBrief, blockDrain (the notes
//                     of the brief's first drain to hand any), and
//                     blockPrompt (a prompt's text), the prompt a person's
//                     UserPromptSubmit hook blocks, as 0.28.4 told such a
//                     block (hook-blocked.updates.jsonl; blockHow "stop", one
//                     that stops it, hook-stopped.updates.jsonl), recorded
//                     it and ended its turn, blockSaysMs after the hook's end
//                     before saying why, a sub-agent's request starting as
//                     the hook runs and ending meanwhile, blockName and
//                     blockSource the hook's name and source in place of
//                     those recorded;
//                     usageSlowMs, how long context_usage takes to answer;
//                     noDrain, a brief's turn that asks for no notes;
//                     noRequest, a prompt's text answered with no request,
//                     its fold first;
//                     subHook, a sub-agent's UserPromptSubmit hook ending as
//                     a prompt after the brief's goes in, before its fold,
//                     and promptHook, the prompt's own letting it by;
//                     heldDrain, the first prompt's turn after the brief's
//                     draining a note a hook keeps, which ends that turn,
//                     and drainPrompt, a prompt's text whose turn does so;
//                     heldStop, how a prompt's turn after the brief's ends
//                     (end_turn where unset; max_turn_requests, as 0.28.4
//                     ends the turn that reaches the run's cap, qwen.go);
//                     heldUpdates, the session/update objects such a turn sends
//                     before its reply;
//                     cancelQuiet, a task's cancel told of in no turn, the
//                     session beaten at rest at once ("together", in the
//                     answer's own write, so the helper reads both at once);
//                     cancelEnds, how the turn telling of a cancel ends
//                     (end_turn where unset), and cancelDrains, a person's
//                     note going into that turn, which answers it
//   QWEN_FAKE_MEMORY  memory's own agents at work past the turn, as JSON: each
//                     step, after ms from the one before it (the first from
//                     the prompt's answer), a request of agent's started or
//                     ended (phase) under its id, as a session/update's
//                     executionLifecycle, as 0.28.4 sends its dream's and skill
//                     review's, its end's outcome `success` unless given, its
//                     model as below, none for "unnamed", and its promptId
//                     prompt; each
//                     logged as {memory, phase} when sent; a step naming a file
//                     under the memory's directory writes content there
//                     instead, as a rewrite of a note does, which Qwen Code
//                     announces nothing of, or removes it, given none; one with
//                     ended or failed adds that many to the requests
//                     session/stats counts, 1 before any, as 0.32.0 counts an
//                     extraction it announces nothing of, under model ("stub-model"
//                     unless given), each failed one with its status ("500" unless
//                     given) and the agent it was of (source); and one with a record
//                     writes extract-cursor.json as an extraction that ended well
//                     leaves it: "this" turn's of the session, "equal" one begun
//                     in the millisecond its last request did, "old" one in
//                     0.28.4's form, "earlier" one begun before that request,
//                     "brief" one begun with the brief's last, or "other", another
//                     session's. One whose when is "agent" is taken between two requests of the
//                     main agent's, "late" once the last one started and before
//                     its start is sent, as a helper behind in its reading finds
//                     it, "turn" between that one's end and the prompt's answer,
//                     once the helper has read all sent before, and "usage"
//                     before context_usage is answered, which it asks past the
//                     turn and before it waits. One with a turn is none of
//                     memory's: a cron turn of the session's own begins there
//                     (turn "cron", its says as busy's), or a shell's notice
//                     asks for one ("shell")
//
// A held run's helper asks for the active-work heartbeat at initialize: the
// stand-in then beats each change of what holds the session (a cron turn's
// `session` hold, a notice's from its task's end until its turn ends). A
// task's end is shown at once in a display chunk, before its turn is asked
// for (acp-notice-refused.jsonl). A prompt after the brief's is a turn of its
// own, its request started under the prompt's id and answered with one reply; a
// task's cancel is answered as 0.28.4 answers one, and a turn telling of it
// follows, its request answered with words of its own. A session/cancel ends the
// brief's turn under way, and a cron turn of the session's own with its request, the
// jobs still due summed up in the agent's frame (jobsLeft, the words) and the session
// then beaten at rest (measured on 0.28.4 and 0.34.0). A NOTICE'S TURN
// REFUSED is handled as 0.28.4 handled one on the build VM
// (acp-notice-refused.jsonl): asked again under the same turn id
// after the capture's gaps between its refused asks, then retained with the
// capture's message, its hold beaten on, until a prompt's turn ends, when it
// is asked anew before that prompt is answered.
//
// session/load answers the load of a session the helper continues as ACP's
// loadSession does: the session's history replayed first as session/update
// (one agent message here, its text replayedHistory), then the load's answer;
// the load's parameters are logged. The session's commands are listed after that
// answer, as 0.28.4 and 0.31.0 list them: at the helper's next message, so never
// while it still takes updates for the replay.
//   QWEN_FAKE_REPLAY  the updates a load replays, as JSON, in place of the one
//                     of an earlier answer
//   QWEN_FAKE_MODELS  what that answer says of models, as JSON: current, the id
//                     of the one the session is on; offered, each model the box
//                     offers as [id, model, sign-in]; and refuses, the words
//                     setting one is refused with. Unset, it says nothing of
//                     models. Each set asked for is logged as {set}
//
// Like Qwen Code it records a drained note in the session's chat file as a
// `mid_turn_user_message` record, the captured record's shape with the note's
// text, at once, BEFORE the request that carries it (as 0.28.4 does); the
// reply to that request, the captured assistant record, only once the turn
// goes on; and exits once its stdin closes.
import fs from "node:fs"
import path from "node:path"

const env = process.env
const log = (entry) => fs.appendFileSync(env.QWEN_FAKE_LOG, JSON.stringify(entry) + "\n")
const capture = (file) => fs.readFileSync(file, "utf8").split("\n").filter((l) => l !== "").map((l) => JSON.parse(l))

const settled = (file) => {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"))
  } catch {
    return null
  }
}

// Its start: what it was started with, and, of its settings, whether it goes by
// trust and the directories it then trusts.
log({ argv: process.argv.slice(2), defaults: env.QWEN_CODE_SYSTEM_DEFAULTS_PATH ?? null,
  trust: settled(env.QWEN_CODE_SYSTEM_SETTINGS_PATH)?.security?.folderTrust?.enabled ?? null,
  trusted: settled(env.QWEN_CODE_TRUSTED_FOLDERS_PATH) })
const start = capture(env.QWEN_FAKE_START)

// replayedHistory is the text of the history a load replays.
const replayedHistory = "REPLAYED-HISTORY of the loaded session"
// replayed is the updates it is replayed in, QWEN_FAKE_REPLAY's where that is set.
const replayed = JSON.parse(env.QWEN_FAKE_REPLAY ?? "null") ??
  [{ sessionUpdate: "agent_message_chunk", content: { type: "text", text: replayedHistory } }]
const turn = capture(env.QWEN_FAKE_TURN)
const chatLines = fs.readFileSync(path.join(path.dirname(env.QWEN_FAKE_TURN), "chat-note.jsonl"), "utf8").split("\n")
const chatTemplate = JSON.parse(chatLines.find((l) => l.includes('"mid_turn_user_message"')))
const replyTemplate = JSON.parse(chatLines.findLast((l) => l.includes('"type":"assistant"')))

for (const sig of ["SIGTERM", "SIGINT", "SIGHUP"]) {
  process.on(sig, () => {
    log({ signal: sig })
    process.exit(128 + 15)
  })
}

// answersTo is every captured answer to method, in order, from capture.
function answersTo(capture, method) {
  const ids = new Set(capture.filter((m) => m.dir === "out" && m.method === method).map((m) => m.id))
  return capture.filter((m) => m.dir === "in-resp" && ids.has(m.id))
}
const sessionOf = (capture) => answersTo(capture, "session/new")[0]?.result?.sessionId ?? ""
// released is a captured answer to initialize, of the release the test has it be.
const released = (captured) => env.QWEN_FAKE_RELEASE === undefined ? captured : { ...captured,
  result: { ...captured.result, agentInfo: { ...captured.result.agentInfo, version: env.QWEN_FAKE_RELEASE } } }

let session = ""
// handed is how many drains have handed notes; count reads a variable that
// names a number of drains, 1 for any other set value.
let handed = 0
const count = (value) => (Number.parseInt(value ?? "", 10) > 0 ? Number.parseInt(value, 10) : 1)
const replace = (text, from) => (from === "" ? text : text.split(from).join(session))
const strip = (m) => {
  const { dir, ...message } = m
  return message
}

const status = answersTo(start, "qwen/status/workspace/mcp")
const disconnected = status.find((m) => JSON.stringify(m).includes('"disconnected"'))
const connected = status.find((m) => JSON.stringify(m).includes('"mcpStatus":"connected"'))
let statusAsks = 0
// servers is the state of each server beside the recorded one, by its name: one for
// each look, the last for every later look (QWEN_FAKE_SERVERS).
const servers = Object.entries(JSON.parse(env.QWEN_FAKE_SERVERS ?? "{}"))
const withServers = (m) => {
  const told = structuredClone(m)
  const list = (told.result ?? told).servers
  for (const [name, states] of servers) list.push({ ...list[0], name, mcpStatus: states[Math.min(statusAsks, states.length) - 1] })
  return told
}

let nextID = 1000
const waiting = new Map()
const background = JSON.parse(env.QWEN_FAKE_BACKGROUND ?? "null")
const models = JSON.parse(env.QWEN_FAKE_MODELS ?? "null")
// scheduleNow is the clock the run's schedule is told by, stopped where the
// test's preload stops the helper's (QWEN_FAKE_CLOCK_MS).
const fakeClockMs = Number(env.QWEN_FAKE_CLOCK_MS)
const scheduleNow = Number.isSafeInteger(fakeClockMs) && fakeClockMs > 0 ? () => fakeClockMs : () => Date.now()
let taskAsks = 0
// gaveUp is whether it said it keeps a notice whose turn was refused for good.
let gaveUp = false
// beating is set once the helper asked for the heartbeat, seq its last beat's;
// prompts counts the session's prompts, deferred the notification turns
// refused, briefEnded when the brief's turn ended.
let beating = false
let seq = 0
let prompts = 0
const deferred = []
let briefEnded = 0
// hookBlock is 0.28.4's updates for a prompt a UserPromptSubmit hook blocked,
// and hookStop for one a hook stopped (`continue: false`).
const hookBlock = capture(path.join(path.dirname(env.QWEN_FAKE_TURN), "hook-blocked.updates.jsonl"))
const hookStop = capture(path.join(path.dirname(env.QWEN_FAKE_TURN), "hook-stopped.updates.jsonl"))

// blocked tells of a prompt's block by a hook and ends its turn, as 0.28.4
// does: a client's prompt after the brief's, text, recorded all the same; a
// fold's fire between the hook's end and the notice of the block (during
// "hook"), or after it (after).
async function blocked(id, text, fold) {
  if (text !== undefined) recordPrompt(text)
  await blockSay(fold)
  send({ jsonrpc: "2.0", id, result: { stopReason: "end_turn" } })
}

// blockSay tells of a hook's block as blocked does, its turn left to end.
async function blockSay(fold) {
  const named = (u) => {
    const life = u._meta?.hookLifecycle
    if (!life) return u
    const { blockName: name = life.name, blockSource: source = life.source } = background ?? {}
    return { ...u, _meta: { hookLifecycle: { ...life, name, source } } }
  }
  const [started, ...rest] = (background?.blockHow === "stop" ? hookStop : hookBlock).map(named)
  update(started)
  if (background?.blockSaysMs) update(subagentRequest[0])
  for (const fields of rest.slice(0, -1)) update(fields)
  if (fold?.during === "hook") await fire(fold)
  if (background?.blockSaysMs) {
    update(subagentRequest[1])
    await new Promise((resolve) => setTimeout(resolve, background.blockSaysMs))
  }
  update(rest.at(-1))
  if (fold?.after) await fire(fold)
}

// hookRan is a UserPromptSubmit hook of agentId's (the main agent's where
// null) starting and ending, letting its prompt by, as hookBlock tells one.
function hookRan(agentId) {
  for (const u of hookBlock.slice(0, 2)) {
    const life = { ...u._meta.hookLifecycle, agentId }
    if (life.phase === "ended") life.outcome = "success"
    update({ ...u, _meta: { hookLifecycle: life } })
  }
}

// drainKept is a turn after the brief's draining a note a hook keeps: it marks
// the turn open (QWEN_FAKE_TURN_MARK), asks until it is handed a note, records
// it and tells of the block.
async function drainKept() {
  if (await drained()) return blockSay()
}

// drained is such a turn's ask for a note, and whether it was handed one: it marks
// the turn open for the bridge (QWEN_FAKE_TURN_MARK), asks until then, and records it.
async function drained() {
  if (env.QWEN_FAKE_TURN_MARK) fs.writeFileSync(env.QWEN_FAKE_TURN_MARK, "")
  for (let tries = 0; tries < 200; tries++) {
    const { m } = await ask("craft/drainMidTurnQueue", { sessionId: session, todoStopGuardWatchQueuedPrompt: true })
    const notes = m?.result?.messages ?? []
    if (notes.length > 0) {
      log({ drain: notes })
      record(notes)
      return true
    }
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  return false
}

// notices is the notification hold of each notice not yet told, busy whether a
// cron turn holds the session.
const notices = new Set()
let busy = false
// retryGaps and retained are 0.28.4's handling of a notice's turn refused,
// read from the capture: the gaps between the refused asks of its first turn
// id, and the update it says once it stops asking.
const refusedCapture = capture(path.join(path.dirname(env.QWEN_FAKE_TURN), "acp-notice-refused.jsonl"))
const refusedAsks = refusedCapture.filter((m) => m.dir === "in-req" && m.method === "_qwencode/start_turn")
const refusedAt = refusedAsks.filter((m) => m.params.turnId === refusedAsks[0].params.turnId).map((m) => m.at)
const retryGaps = refusedAt.slice(1).map((at, i) => at - refusedAt[i])
const retained = refusedCapture.find((m) => m.dir === "in-note" && /^Background result retained/.test(m.params?.update?.content?.text ?? "")).params.update
// subagentRequest is a sub-agent's request starting and ending, as 0.28.4
// tells one.
const subagentRequest = refusedCapture.filter((m) => m.dir === "in-note" &&
  m.params?.update?._meta?.executionLifecycle?.subagentId).map((m) => m.params.update)
let cancelled = null
const cancelArrived = new Promise((resolve) => (cancelled = resolve))
// cron is the cron turn of the session's own under way, null for none: its prompt's id,
// and whether its request has started. promptCut says a cancel came with the brief's turn
// under way (briefing).
let cron = null
let briefing = false
let promptCut = false

// cronBegins begins a cron turn by its fire's prompt; where says is given, its request
// starts, and its agent says that and calls a tool.
function cronBegins(text, says, source = "cron") {
  cron = { id: `${session}########cron${Date.now()}`, asked: false }
  update({ sessionUpdate: "user_message_chunk", content: { type: "text", text }, _meta: { source } })
  if (!says) return
  cron.asked = true
  request(cron.id, "started")
  update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: says } })
  update({ sessionUpdate: "tool_call", toolCallId: "call-" + cron.id, status: "pending", rawInput: {}, _meta: { toolName: "run_shell_command" } })
}

// cronCut ends the cron turn under way as a cancel does, its request cancelled, saying
// which jobs are left (jobsLeft).
function cronCut() {
  if (!cron.asked) request(cron.id, "started")
  if (background?.jobsLeft) update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: background.jobsLeft } })
  request(cron.id, "ended", "cancelled")
  cron = null
  busy = false
  beat()
}

function send(message) { process.stdout.write(JSON.stringify(message) + "\n") }
function emit(m, from) { process.stdout.write(replace(JSON.stringify(strip(m)), from) + "\n") }
// begun is when each request of the turn's started, by its id, and dated is m, a
// message of the capture, its request told by this box's clock, as Qwen Code
// tells one, in place of the capture's.
const begun = new Map()
function dated(m) {
  const life = m.params?.update?._meta?.executionLifecycle
  if (life?.kind !== "request") return m
  if (life.phase === "started") begun.set(life.executionId, Date.now())
  const startedAt = begun.get(life.executionId)
  if (life.phase === "started" && life.subagentId === undefined) lastAsked = startedAt
  const told = { ...life, startedAt, ...(life.phase === "ended" ? { endedAt: Date.now() } : {}) }
  const { update } = m.params
  return { ...m, params: { ...m.params, update: { ...update, _meta: { ...update._meta, executionLifecycle: told } } } }
}
function answer(id, captured, from) {
  const { dir, id: _, ...rest } = captured
  send(JSON.parse(replace(JSON.stringify({ ...rest, id }), from)))
}
function ask(method, params) {
  const id = nextID++
  const asked = Date.now()
  return new Promise((resolve) => {
    waiting.set(id, (m) => resolve({ m, ms: Date.now() - asked }))
    send({ jsonrpc: "2.0", id, method, params })
  })
}

function chatFile() {
  const key = fs.realpathSync(process.cwd()).replace(/[^a-zA-Z0-9]/g, "-")
  return path.join(env.QWEN_FAKE_HOME, "projects", key, "chats", session + ".jsonl")
}
function record(notes) {
  const lines = notes.map((note) => JSON.stringify({ ...chatTemplate, sessionId: session, message: { role: "user",
    parts: [{ text: "\n[User message received during tool execution]: " + note }] },
  systemPayload: { displayText: note } }))
  if (env.QWEN_FAKE_COMPACT) lines.push(fs.readFileSync(env.QWEN_FAKE_COMPACT, "utf8").trim())
  fs.mkdirSync(path.dirname(chatFile()), { recursive: true })
  fs.appendFileSync(chatFile(), lines.join("\n") + "\n")
}
// reply records the response to the request that carried the notes recorded
// last, as the turn goes on past it.
function reply() {
  fs.mkdirSync(path.dirname(chatFile()), { recursive: true })
  fs.appendFileSync(chatFile(), JSON.stringify({ ...replyTemplate, sessionId: session }) + "\n")
}
let owedReply = false

async function replay(promptID) {
  const from = sessionOf(turn)
  const opened = turn.findIndex((m) => m.dir === "out" && m.method === "session/prompt")
  const promptCaptured = turn[opened].id
  if (background?.early) {
    const wait = () => new Date(scheduleNow()).getSeconds() > 30 || new Date(scheduleNow()).getMinutes() % 30 === 29
    while (wait()) await new Promise((resolve) => setTimeout(resolve, 50))
  }
  const next = new Date(Math.floor(scheduleNow() / 60_000) * 60_000 + 60_000)
  const cron = `${next.getMinutes()} ${next.getHours()} ${next.getDate()} ${next.getMonth() + 1} *`
  for (const fields of background?.updates ?? []) {
    update(JSON.parse(JSON.stringify(fields).replaceAll("@CRONNEXT@", cron)
      .replace(/@IN(\d+)@/g, (_, ms) => new Date(scheduleNow() + Number(ms)).toISOString())))
  }
  for (const call of background?.launched ?? []) {
    update({ sessionUpdate: "tool_call", toolCallId: call, _meta: { toolName: "agent" } })
    update({ sessionUpdate: "tool_call_update", toolCallId: call, status: "completed", rawInput: { run_in_background: true },
      rawOutput: { type: "task_execution", executionMode: "background", status: "background" }, _meta: { toolName: "agent" } })
    if (background.told?.includes(call)) {
      notice({ kind: "agent", toolUseId: call, status: "completed", taskId: "general-purpose-" + call })
      usage()
    }
  }
  briefing = true
  const between = memorySteps("agent")
  const last = turn.findLast((m) => m.params?.update?._meta?.executionLifecycle?.phase === "started")
  for (const m of turn.slice(opened + 1)) {
    if (m.dir === "in-note") {
      if (owedReply) reply()
      owedReply = false
      const told = dated(m)
      if (m === last) await lateSteps()
      emit(told, from)
    } else if (m.dir === "in-req") {
      for (const step of between.splice(0)) memoryStep(step)
      if (background?.noDrain) continue
      for (let tries = 0; ; tries++) {
        const { m: got, ms } = await ask(m.method, JSON.parse(replace(JSON.stringify(m.params), from)))
        const notes = got?.result?.messages ?? []
        log({ drain: notes, ms })
        if (notes.length > 0) {
          handed++
          if (env.QWEN_FAKE_SHRINK_AFTER_NOTE) {
            const lines = fs.readFileSync(chatFile(), "utf8").split("\n")
            const note = lines.findIndex((l) => l.includes('"mid_turn_user_message"'))
            const answered = lines.findIndex((l, i) => i > note && l.includes('"type":"assistant"'))
            fs.writeFileSync(chatFile(), lines.slice(0, answered + 1).join("\n") + "\n")
            process.exit(1)
          }
          if (env.QWEN_FAKE_DIE_AFTER_NOTE) process.exit(1)
          if (background?.blockDrain) {
            record(notes)
            await blocked(promptID)
            briefEnded = Date.now()
            return
          }
          if (!env.QWEN_FAKE_UNRECORDED_NOTE || handed !== count(env.QWEN_FAKE_UNRECORDED_NOTE)) record(notes)
          if (env.QWEN_FAKE_FAIL_AFTER_NOTE && handed === count(env.QWEN_FAKE_FAIL_AFTER_NOTE)) {
            send({ jsonrpc: "2.0", id: promptID, error: { code: -32603, message: "Internal error" } })
            return
          }
          owedReply = true
          break
        }
        if (!env.QWEN_FAKE_AWAIT_NOTES || handed >= count(env.QWEN_FAKE_AWAIT_NOTES) || tries >= 200) break
        await new Promise((resolve) => setTimeout(resolve, 50))
      }
    } else if (m.dir === "out" && m.method === "session/cancel") {
      log({ holding: true })
      await cancelArrived
    } else if (m.dir === "in-resp" && m.id === promptCaptured) {
      if (!env.QWEN_FAKE_SEED_LATE) seed(from)
      if (background?.fold?.brief) {
        await foldTurn(background.fold)
        await ask("standin/read", {}) // refused in its turn, so a cancel the fire met at once cuts the brief
      }
      if (owedReply) reply()
      owedReply = false
      briefing = false
      briefEnded = Date.now()
      if (memorySteps("turn").length > 0) await ask("standin/read", {}) // refused in its turn, so all before it is read
      for (const step of memorySteps("turn")) memoryStep(step)
      answer(promptID, promptCut ? { ...m, result: { ...m.result, stopReason: "cancelled" } } : m, from)
      if (background?.wakeup) beat()
      memory()
      return
    }
  }
}

// seed lays the files of QWEN_FAKE_CHAT_SEED and QWEN_FAKE_TELEMETRY_SEED, of the
// session from.
function seed(from) {
  fs.mkdirSync(path.dirname(chatFile()), { recursive: true })
  if (env.QWEN_FAKE_CHAT_SEED) {
    fs.appendFileSync(chatFile(), replace(fs.readFileSync(env.QWEN_FAKE_CHAT_SEED, "utf8"), from))
  }
  if (env.QWEN_FAKE_TELEMETRY_SEED) {
    fs.writeFileSync(chatFile().replace(/\.jsonl$/, ".telemetry.json"), replace(fs.readFileSync(env.QWEN_FAKE_TELEMETRY_SEED, "utf8"), from))
  }
}

// lastAsked is when the main agent's newest request began, and counted what
// session/stats says of the session's; briefAsked is lastAsked as the brief's turn ended.
let lastAsked = 0
let briefAsked = 0
const counted = { "stub-model": { api: { totalRequests: 1, totalErrors: 0 } } }
// countTold resolves once the helper has been told the count.
let toldCount = null
const countTold = new Promise((resolve) => (toldCount = resolve))

// memory sends the lifecycle of memory's own agents past the turn
// (QWEN_FAKE_MEMORY), a plain request's end once the helper has the count it asks
// for at the prompt's answer, which then never holds it, however slow the box.
async function memory() {
  briefAsked = lastAsked
  for (const step of memorySteps()) {
    if ((step.failed || step.ended) && !step.source && !step.record) await countTold
    await new Promise((resolve) => setTimeout(resolve, step.ms))
    memoryStep(step)
  }
}

// lateSteps takes the "late" ones, their files' times past the start just dated:
// the kernel dates a file by its last tick, up to 10 ms ago.
async function lateSteps() {
  const steps = memorySteps("late")
  const from = Date.now() + 20
  while (steps.length > 0 && Date.now() < from) await new Promise((resolve) => setTimeout(resolve, 5))
  for (const step of steps) memoryStep(step)
}

// memorySteps is the steps to take at when, those past the turn where unset.
function memorySteps(when) {
  return JSON.parse(env.QWEN_FAKE_MEMORY ?? "[]").filter((step) => step.when === when)
}

// extracted writes the record of an extraction (QWEN_FAKE_MEMORY's record), the
// other sessions' entries kept, as 0.32.0 does.
function extracted(which) {
  const dir = env.QWEN_CODE_MEMORY_LOCAL === "1" ? path.join(process.cwd(), ".qwen")
    : path.join(env.QWEN_CODE_MEMORY_BASE_DIR, "projects", "-a-box")
  fs.mkdirSync(dir, { recursive: true })
  const file = path.join(dir, "extract-cursor.json")
  const began = { equal: lastAsked, earlier: lastAsked - 1, brief: briefAsked }[which] ?? lastAsked + 5
  const one = { processedOffset: 3, updatedAt: new Date(began).toISOString() }
  const sessionId = which === "other" ? "22222222-3333-4444-8555-666666666666" : session
  const was = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : {}
  fs.writeFileSync(file, JSON.stringify({ sessionId, ...one,
    ...(which === "old" ? {} : { sessions: { ...was.sessions, [sessionId]: one } }) }))
}

// memoryStep takes one step.
function memoryStep(step) {
  if (step.turn) {
    log({ memory: step.turn })
    if (step.turn === "shell") notify(`${session}########late`, { kind: "shell", taskId: "bg_late0000", status: "completed" }, "Shell command completed.")
    else cronBegins("CRONMARK late", step.says)
    return
  }
  if (step.record || step.ended || step.failed) {
    const model = (counted[step.model ?? "stub-model"] ??= { api: { totalRequests: 0, totalErrors: 0 } })
    model.api.totalRequests += (step.ended ?? 0) + (step.failed ?? 0)
    model.api.totalErrors += step.failed ?? 0
    for (let n = 0; n < (step.failed ?? 0); n++) {
      model.failures ??= { byKind: {}, recent: [] }
      model.failures.recent.push({ at: Date.now(), kind: step.status ?? "500", ...(step.source ? { source: step.source } : {}) })
    }
    if (step.record) extracted(step.record)
    log({ memory: step.record ?? "counted" })
    return
  }
  if (step.file) {
    const file = path.join(env.QWEN_CODE_MEMORY_BASE_DIR, step.file)
    if (step.content === undefined) fs.rmSync(file)
    else fs.writeFileSync(file, step.content)
    log({ memory: step.file })
    return
  }
  log({ memory: step.id, phase: step.phase })
  update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "" }, _meta: { executionLifecycle: {
    v: 1, kind: "request", executionId: step.id, promptId: step.prompt, subagentId: step.agent || undefined,
    model: step.model === "unnamed" ? undefined : step.model ?? "stub-model", phase: step.phase, ...(step.phase === "ended" ? { endedAt: Date.now(), outcome: step.outcome ?? "success" } : {}) } } })
}

// update sends one session/update of the main agent's.
const update = (fields) => send({ jsonrpc: "2.0", method: "session/update", params: { sessionId: session, update: fields } })

// notice tells the main agent of a background task's end, or is its reply; usage
// ends the request that answered it.
const notice = (task, text = "Background agent completed.", source = "background_notification") =>
  update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text }, _meta: { source, qwenDiscreteMessage: true, backgroundTask: task } })
const usage = () =>
  update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "" }, _meta: { usage: { inputTokens: 1, outputTokens: 1 } } })

// beat sends the heartbeat, holding what holds the session now, where the
// helper asked for it, in one write after before, where given.
function beat(before) {
  const holds = [...(busy ? [{ category: "session", id: "session:active-turn" }] : []),
    ...(background?.wakeup && briefEnded > 0 ? [{ category: "session", id: "loop-wakeup" }] : []),
    ...[...notices].map((id) => ({ category: "notification", id }))]
  const lines = before === undefined ? [] : [JSON.stringify(before)]
  if (beating) log({ beat: holds, at: Date.now() })
  if (beating) lines.push(JSON.stringify({ jsonrpc: "2.0", method: "qwen/notify/channel/active-work", params: { v: 1, seq: ++seq, sessions: [{ sessionId: session, holds }] } }))
  if (lines.length > 0) process.stdout.write(lines.map((line) => line + "\n").join(""))
}

// notify opens a notification turn telling of about, and runs it whole once
// accepted, by work where given (cancelTurn); one refused is asked again, and then
// retained, as 0.28.4 does. A task's end is shown first (shown), but for a notice
// retained, asked anew.
async function notify(turnId, about, text, shown = true, work = undefined) {
  const hold = about.taskId ?? turnId
  notices.add(hold)
  beat()
  if (shown) notice(about, "Background agent completed.", "background_task_completed")
  for (let tries = 0; ; tries++) {
    const told = await ask("_qwencode/start_turn", { sessionId: session, source: "background_notification", turnId, ...about })
    log({ turn: about.toolUseId ?? about.taskId, turnId, at: Date.now(), ms: told.ms, answer: told.m.result ?? told.m.error })
    if (told.m.result?.accepted !== false) break
    if (tries === retryGaps.length) {
      update(retained)
      gaveUp = true
      deferred.push(() => notify(turnId + "-again", about, text, false, work))
      return
    }
    await new Promise((resolve) => setTimeout(resolve, retryGaps[tries]))
  }
  notice(about, text)
  let reason = "end_turn"
  if (work) reason = await work(turnId)
  else usage()
  send({ jsonrpc: "2.0", method: "_qwencode/end_turn", params: { sessionId: session, reason, turnId } })
  notices.delete(hold)
  beat()
}

// cancelTurn is the turn turnId, which tells of about's cancel, as the model answers
// it: a request and its words, in the capture's order (acp-notice-refused.jsonl), and
// once more where a person's note goes into it. It answers how the turn ends.
async function cancelTurn(turnId, about) {
  const says = (text) => {
    request(turnId, "started")
    request(turnId, "ended")
    notice(about, text, "background_notification_response")
    usage()
  }
  says("CANCEL-HEARD")
  if (background?.cancelDrains && (await drained())) says("NOTE-HEARD")
  return background?.cancelEnds ?? "end_turn"
}

// held answers a held run's prompt after the brief: its turn, with the fold
// first where one is due; the notices retained are asked anew before the
// answer and told after it.
let heldDrained = false
async function held(id, text) {
  log({ prompt: text, at: Date.now() })
  if (background?.blockPrompt === text) {
    await blocked(id, text, background.fold)
    beat()
    return
  }
  const n = prompts
  const call = background?.crossNotice
  if (call && !crossed) {
    crossed = true
    await cross(call)
  }
  if (background?.slowMs) await new Promise((resolve) => setTimeout(resolve, background.slowMs))
  recordPrompt(text)
  const fold = background?.fold
  if (background?.subHook) hookRan("subagent-1")
  if (background?.promptHook) hookRan(null)
  if (fold && !fold.after) await fire(fold)
  if (background?.noRequest === text) {
    send({ jsonrpc: "2.0", id, result: { stopReason: "end_turn" } })
    beat()
    return
  }
  request(`${session}########${n}`, "started")
  if ((background?.heldDrain && !heldDrained) || background?.drainPrompt === text) {
    heldDrained = true
    request(`${session}########${n}`, "ended")
    await drainKept()
    send({ jsonrpc: "2.0", id, result: { stopReason: "end_turn" } })
    beat()
    return
  }
  for (const fields of background?.heldUpdates ?? []) update(fields)
  update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "NOTE-HEARD" } })
  request(`${session}########${n}`, "ended")
  usage()
  reply()
  if (fold?.after) await foldTurn(fold)
  const told = deferred.splice(0).map((again) => again())
  send({ jsonrpc: "2.0", id, result: { stopReason: background?.heldStop ?? "end_turn" } })
  beat()
  await Promise.all(told)
}

// recordPrompt records a client's prompt as 0.28.4 does: a user message of its
// text.
function recordPrompt(text) {
  const { subtype: _, systemPayload: __, ...plain } = chatTemplate
  fs.mkdirSync(path.dirname(chatFile()), { recursive: true })
  fs.appendFileSync(chatFile(), JSON.stringify({ ...plain, sessionId: session, message: { role: "user", parts: [{ text }] } }) + "\n")
}

// request tells a request of the main agent's for promptId starting or ending, or of
// the sub-agent agent's where given, as 0.28.4 tells one (acp-note.jsonl).
const request = (promptId, phase, outcome = "success", agent = undefined) => send(dated({ jsonrpc: "2.0", method: "session/update", params: { sessionId: session,
  update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "" },
    _meta: { executionLifecycle: { v: 1, kind: "request", executionId: "exec-" + promptId, sessionId: session, promptId,
      subagentId: agent, model: "stub-model", phase, ...(phase === "ended" ? { durationMs: 1, outcome } : {}) } } } } }))

// cross is a sub-agent's end crossing a prompt's write: its display chunk and
// its turn's ask as the prompt comes, its turn run where taken and, refused,
// asked anew as the prompt's turn ends.
let crossed = false
async function cross(call) {
  const about = { kind: "agent", toolUseId: call, status: "completed", taskId: "general-purpose-" + call }
  const turnId = `${session}########notification-${call}`
  notices.add(about.taskId)
  beat()
  notice(about, "Background agent completed.", "background_task_completed")
  const told = await ask("_qwencode/start_turn", { sessionId: session, source: "background_notification", turnId, ...about })
  log({ turn: call, turnId, at: Date.now(), ms: told.ms, answer: told.m.result ?? told.m.error })
  if (told.m.result?.accepted === false) {
    deferred.push(() => notify(turnId + "-again", about, "Background agent completed.", false))
    return
  }
  notice(about)
  usage()
  send({ jsonrpc: "2.0", method: "_qwencode/end_turn", params: { sessionId: session, reason: "end_turn", turnId } })
  notices.delete(about.taskId)
  beat()
}

// foldTurn fires fold, its turn draining a note a hook keeps where
// fold.drain, the session beaten at rest as the block ends that turn.
async function foldTurn(fold) {
  await fire(fold)
  if (!fold.drain) return
  await drainKept()
  beat()
}

// fire sends fold's scheduled fire at its time.
async function fire(fold) {
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const at = fold.atMs !== undefined ? briefEnded + fold.atMs : Math.floor(briefEnded / 60_000) * 60_000 + 60_100
  while (Date.now() < at) await pause(50)
  if (fold.brief) cronBegins(fold.prompt, fold.says, fold.source)
  else update({ sessionUpdate: "user_message_chunk", content: { type: "text", text: fold.prompt }, _meta: { source: fold.source ?? "cron" } })
  if (fold.slowMs) await pause(fold.slowMs)
}

// started is task t with its startTime, by its starts: "brief", as the brief's
// turn ended, or "now", as it is first listed.
const startTimes = new Map()
function started({ starts, ...t }) {
  if (starts === undefined) return t
  if (!startTimes.has(t.id)) startTimes.set(t.id, starts === "brief" ? briefEnded : Date.now())
  return { ...t, startTime: startTimes.get(t.id) }
}

// tasks answers an ask of the session's tasks and opens the turns due after it,
// each told of as 0.28.4 tells one.
async function tasks(id) {
  if (background === null) return send({ jsonrpc: "2.0", id, result: { v: 1, sessionId: session, tasks: [] } })
  if (taskAsks + 1 === background.stopAt) process.kill(process.ppid, "SIGTERM")
  const due = taskAsks < background.asks.length
  const now = background.asks[Math.min(taskAsks++, background.asks.length - 1)]
  if (due && now.busy === "start") {
    busy = true
    beat()
    cronBegins(now.busyText ?? "CRONMARK busy", now.says)
  }
  if (due && now.busy === "end") {
    if (cron?.asked) request(cron.id, "ended")
    cron = null
    busy = false
    beat()
  }
  for (const [i, { agent, outcome }] of (due ? now.requests ?? [] : []).entries()) {
    const id = `${session}#${agent}#${taskAsks}-${i}`
    request(id, "started", undefined, agent)
    request(id, "ended", outcome, agent)
  }
  if (due && now.startTurn?.agent) notify(`${session}########notification${taskAsks}`, { kind: "agent", toolUseId: now.startTurn.agent,
    taskId: "general-purpose-" + now.startTurn.agent, status: "completed" }, "Background agent completed.", true, (turnId) => {
    request(turnId, "started")
    notice({ kind: "agent", toolUseId: now.startTurn.agent, status: "completed" }, now.startTurn.text, "background_notification_response")
    request(turnId, "ended")
    usage()
    return "end_turn"
  })
  else if (due && now.startTurn) notify(`${session}########busy${taskAsks}`, { kind: "shell", taskId: "bg_busy0000", status: "completed" },
    "Shell command completed.")
  send({ jsonrpc: "2.0", id, result: { v: 1, sessionId: session, tasks: (gaveUp && now.gaveUp || now.tasks).map(started) } })
  for (const [i, t] of (due ? now.turns ?? [] : []).entries()) {
    const turnId = `${session}########notification${taskAsks}-${i}`
    const about = { kind: t.toolUseId ? "agent" : "shell", toolUseId: t.toolUseId, status: "completed",
      taskId: t.toolUseId && "general-purpose-" + t.toolUseId }
    const told = await ask("_qwencode/start_turn", { sessionId: session, source: "background_notification", turnId, ...about })
    log({ turn: t.toolUseId ?? "shell", ms: told.ms, answer: told.m.result ?? told.m.error })
    notice(about)
    if (t.drain) await drainKept()
    if (t.hookSays) {
      hookRan(null)
      request(turnId, "started")
      update({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: t.hookSays } })
      usage()
    }
    if (t.again) {
      const call = { toolCallId: "send-" + turnId, _meta: { toolName: "send_message" } }
      update({ ...call, sessionUpdate: "tool_call", status: "pending", rawInput: {}, _meta: { toolName: "tool_call" } })
      update({ ...call, sessionUpdate: "tool_call_update", status: "in_progress", rawInput: { task_id: "general-purpose-" + t.again } })
      update({ ...call, sessionUpdate: "tool_call_update", status: "completed", rawOutput: "Continued" })
    }
    if (t.text) {
      request(turnId, "started")
      notice(about, t.text, "background_notification_response")
      request(turnId, "ended")
      usage()
    }
    if (!t.reason) await cancelArrived
    send({ jsonrpc: "2.0", method: "_qwencode/end_turn", params: { sessionId: session, reason: t.reason ?? "cancelled", turnId } })
  }
}

// commandsOwed says a load was answered and its session's commands not yet listed.
let commandsOwed = false
let buf = ""
process.stdin.setEncoding("utf8")
process.stdin.on("data", (chunk) => {
  buf += chunk
  for (let at = buf.indexOf("\n"); at >= 0; at = buf.indexOf("\n")) {
    const line = buf.slice(0, at)
    buf = buf.slice(at + 1)
    const m = JSON.parse(line)
    if (m.method === undefined) {
      waiting.get(m.id)?.(m)
      waiting.delete(m.id)
      continue
    }
    log({ method: m.method })
    if (commandsOwed) {
      commandsOwed = false
      send({ jsonrpc: "2.0", method: "session/update", params: { sessionId: session, update: {
        sessionUpdate: "available_commands_update", availableCommands: [{ name: "init", description: "Analyzes the project" }] } } })
    }
    switch (m.method) {
      case "initialize":
        answer(m.id, released(answersTo(start, "initialize")[0]), "")
        if (m.params?._meta?.["qwen.daemon.activeWorkHeartbeat"]) {
          log({ heartbeat: m.params._meta["qwen.daemon.activeWorkHeartbeat"] })
          beating = true
        }
        break
      case "session/new":
        session = m.params?._meta?.["qwen-code/sessionId"] ?? ""
        answer(m.id, answersTo(start, "session/new")[0], sessionOf(start))
        break
      case "session/load":
        session = m.params?.sessionId ?? ""
        log({ load: m.params })
        for (const update of replayed) send({ jsonrpc: "2.0", method: "session/update", params: { sessionId: session, update } })
        send({ jsonrpc: "2.0", id: m.id, result: models === null ? {} : { models: { currentModelId: models.current,
          availableModels: models.offered.map(([modelId, baseModelId, authType]) => ({ modelId, name: baseModelId,
            description: null, _meta: { contextLimit: 200000, authType, baseModelId, isRuntime: modelId.startsWith("$runtime|") } })) } } })
        commandsOwed = true
        break
      case "session/set_config_option":
        log({ set: m.params })
        if (models?.refuses) send({ jsonrpc: "2.0", id: m.id, error: { code: -32603, message: "Internal error", data: { details: models.refuses } } })
        else send({ jsonrpc: "2.0", id: m.id, result: { configOptions: [] } })
        break
      case "qwen/status/workspace/mcp":
        statusAsks++
        answer(m.id, withServers(env.QWEN_FAKE_NEVER_CONNECT || statusAsks === 1 ? disconnected : connected), sessionOf(start))
        break
      case "qwen/status/session/context_usage": {
        for (const step of memorySteps("usage")) memoryStep(step)
        const window = () => answer(m.id, answersTo(turn, m.method)[0] ?? answersTo(capture(path.join(path.dirname(env.QWEN_FAKE_TURN),
          "acp-note.jsonl")), m.method)[0], sessionOf(turn))
        if (background?.usageSlowMs) setTimeout(window, background.usageSlowMs)
        else window()
        const late = env.QWEN_FAKE_SEED_LATE
        if (late === "stop") setTimeout(() => process.kill(process.ppid, "SIGTERM"), 200)
        else if (late) setTimeout(() => seed(sessionOf(turn)), Number(late))
        break
      }
      case "qwen/status/session/stats":
        send({ jsonrpc: "2.0", id: m.id, result: { v: 1, sessionId: session, models: counted } })
        toldCount()
        break
      case "qwen/status/session/tasks":
        tasks(m.id)
        break
      case "session/prompt":
        if (prompts++ === 0 && background?.blockBrief) blocked(m.id)
        else if (prompts === 1) {
          log({ brief: m.params?.prompt?.[0]?.text ?? "" })
          replay(m.id)
        } else held(m.id, m.params?.prompt?.[0]?.text ?? "")
        break
      case "qwen/control/session/task/cancel": {
        log({ cancel: m.params })
        const stopped = { jsonrpc: "2.0", id: m.id, result: { cancelled: true, status: "cancelled" } }
        if (background?.cancelQuiet === "together") {
          beat(stopped)
          break
        }
        send(stopped)
        if (background?.cancelQuiet) {
          beat()
          break
        }
        const agent = m.params?.taskKind === "agent"
        const call = agent ? String(m.params.taskId).replace(/^general-purpose-/, "") : undefined
        const about = { kind: m.params?.taskKind, toolUseId: call, taskId: m.params?.taskId, status: "cancelled" }
        notify(`${session}########cancel-${m.params?.taskId}`, about,
          agent ? "Background agent was cancelled." : "Shell command was cancelled.", true, (turnId) => cancelTurn(turnId, about))
        break
      }
      case "session/cancel":
        cancelled()
        promptCut = briefing
        if (cron !== null) cronCut()
        break
      default:
        send({ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: "Method not found" } })
    }
  }
})
process.stdin.on("end", () => {
  log({ stdin: "closed" })
  process.exit(0)
})
