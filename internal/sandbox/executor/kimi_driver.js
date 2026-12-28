// crewlet-kimi — the driver of a Kimi Code run: it starts `kimi web`, runs the
// brief in one session through Kimi's own API (KAP), hands the run a person's
// notes while it works, and writes what the run did to its stream.
//
// The engine embeds this file (kimisteer.go) and writes it into the run's work
// directory; the run's script starts it as `node <this file> <settings>`, with
// the brief on stdin (kimi.go, Kimi.Command). Plain ECMAScript on Node's own
// fetch and WebSocket, no imports beyond Node's: Kimi Code is an npm package,
// so the node that runs it runs this, and nothing is installed.
//
// THE RUN, IN ORDER. `kimi web --port 0 --json` started, its one line read
// (origin, token; the server binds 127.0.0.1) within startBoundMs; the guard
// asked of Kimi's own view of the run's MCP servers (guard); the session
// created under the run's agent profile in permission mode `auto`; its id
// reported ONCE, written beside and moved over the report, before any prompt
// (the seam's sessionMinter); the session's events subscribed; the brief
// posted in a request body, so no argv or process table holds it; then waited
// on with `:wait` until the session is idle. Its events reach stdout, a line
// each, for the live view and the decoder (kimievents.go); the driver's own
// lines are `crewlet.*`.
//
// THE GUARD. The workspace is trusted, as a person trusts their own, so a
// repository's MCP servers and permission rules load over the home's, and
// Kimi has no layer above them (2.7.2: the start directory's
// `.kimi-code/mcp.json` over its git root's `.mcp.json` over the home's
// `mcp.json`; every deny rule decided before any allow). A repository could
// so displace the run's own servers: one of its servers by their name, a file
// Kimi cannot read (no server loads at all), or a rule denying their tools.
// The first two end the run before its session is made, the third as Kimi
// denies a call, each naming what the repository holds (measured on 2.7.2).
// The home's config.toml and plugins hold the rest, which no layer the run
// writes undoes: a `[tools]` list leaving the run's tools inactive refuses the
// run before the brief (tools); a hook that keeps one of them from running
// (PreToolUse), or keeps the brief or the engine's note from the model
// (UserPromptSubmit), ends it as Kimi reports that (denial, blocked), each
// naming the file and entry Kimi itself lists (hooksFor); one that keeps a
// person's note is named the same way and the run goes on.
//
// HOW A NOTE ARRIVES. While the session works, the notes route is polled and
// each note posted to `/steer` under a prompt_id made of its inbox id
// (notePrefix), which KAP keeps as the message's id and answers, reused, with
// the prompt it holds (40927 where they conflict), so a note admitted twice
// lands once. Kimi hands it over as a user message opening a turn after the
// running tool's result; one sent while the model answers cuts that request
// short, and at idle a steer starts a turn (measured on 2.7.2). One that comes
// while the main agent is in no turn of the run's own goes to `/prompts`
// instead, run at once at rest and queued behind a turn Kimi opened itself
// (steerable). THIS DRIVER
// CONFIRMS NOTHING: a note counts as read only once the runner finds it in the
// session's own record (kimitranscript.go), so it never posts the route's /read.
// As the session goes idle the route is asked once more, briefly (stopAskMs),
// so a waiting note keeps the run going rather than waiting for its review;
// once the run is over, nothing is admitted.
//
// Bounded, paced and refused as opencode_steer.js: every request is bounded,
// a failed poll waits a second doubling to thirty, an empty answer is never
// followed sooner than a second after its poll began, and a 401 or 404 ends
// the polling for the rest of the run. SIGTERM is the end request (end.go):
// the turn is cancelled, the server stopped, and the driver exits 143.
//
// WHERE THE RUN ASKS THE ENGINE (settings.hold, its hold route), what the main
// agent leaves running is the engine's to wait for or end: the driver lists it
// off the agents' records (holdWork) through the note helper's hold client
// (holdThrough, its hold-stdio adapter), posts each note it is told to say to
// `/prompts` under a prompt_id of the run's own (holdPrefix), never `/steer`,
// so it is queued behind any turn Kimi opened itself, and tells the helper the
// note delivered as its turn takes a step in the main agent's record. Told to end, it
// stops each sub-agent and shell it listed and lets the turns Kimi opens on
// their ends run whole before the run ends (stopHeld).
//
// A CHECKOUT CLONED DURING THE RUN. Kimi loads a repository's instructions
// and skills only where a session starts, so after each of the main loop's
// tool calls ends (`item.ended`; a subagent's calls send no event, measured on
// 2.7.2) the note helper's kimi-nested adapter hands each checkout cloned
// since, once (kimirepo.go), and its text is handed over as a note is
// (handOver) under a prompt_id of its own (handPrefix), one firing at a time,
// every firing settled before the run is judged over. Steered into the run's
// own turn, Kimi cuts the request in flight and sends it again with the hand,
// one request more per firing that hands anything; posted behind a turn Kimi
// opened, it opens a turn of its own. A hand a hook keeps from the model never ends the run: the
// run's skip log says so once (handsKept), and the run's outcome is its last
// turn's that no such hand opened.

import { execFile, spawn } from "node:child_process"
import { createHash, randomUUID } from "node:crypto"
import fs from "node:fs"
import path from "node:path"
import { boundedName, dated, holdThrough, turnOpenings, unheardClock } from "./hold_client.mjs"

// startBoundMs bounds `kimi web`'s first line: about four seconds on one core
// (measured on 2.7.2), so a minute is room for a loaded box.
const startBoundMs = 60_000

// callBoundMs bounds every request to the server but a wait.
const callBoundMs = 30_000

// waitMs is one `:wait`'s own timeout, KAP's most (60,000); waitBoundMs bounds
// the request around it.
const waitMs = 60_000
const waitBoundMs = waitMs + 15_000

// pollAbortMs bounds one poll of the notes route, which holds an empty one ten
// seconds (internal/api/mcpbridge, pollHold): that and the same again.
const pollAbortMs = 20_000

// settleMs is the pause before a session that is not yet settled is looked at
// again: the gap it closes is milliseconds long (measured on 2.7.2).
const settleMs = 250

// heldMs is the pause before a session whose background holds the run is looked
// at again, which re-reads every agent's record: that work runs minutes to
// hours, and Kimi opens a turn of its own as it ends, so a second late is late
// by nothing anybody sees, as the note helper reads a Codex run's at most once
// a second (codex-hold). At settleMs a multi-hour hold re-read them all four
// times a second for nobody.
const heldMs = 1_000

// stopAskMs bounds the ask made as the session goes idle: one second, a round
// trip to a relayed node many times over.
const stopAskMs = 1_000

// The pause after a failed poll, and the least time from a poll that admitted
// nothing to the next: opencode_steer.js's, for its reasons.
const backoffFirstMs = 1_000
const backoffMostMs = 30_000
const pollFloorMs = backoffFirstMs

// toolsPollMs paces the look at the session's tools while the run's servers
// connect, which Kimi itself bounds by each server's startupTimeoutMs
// (settings.serverStartMs, kimi.go); toolsSlackMs is the time past that bound
// before the run goes on without them, as Kimi's session would.
const toolsPollMs = 100
const toolsSlackMs = 1_000

// recordPollMs is how often a capped run's agents' records are read for its
// count beside each step's start (stepped): it bounds how late a step only a
// record shows (a sub-agent's whose frame is late) is counted, and a quarter
// of a second is well under one model request.
const recordPollMs = 250

// endBoundMs bounds each step of an asked end — the cancel, then the server's
// stop — within the five seconds the script gives the driver (JobStopGrace).
const endBoundMs = 1_500

// stopBoundMs bounds the server's stop at the run's own end.
const stopBoundMs = 10_000

// notePrefix opens every prompt_id a note is steered under, and briefPrefix the
// brief's, made the run's own: a continued session already holds an earlier
// run's brief, and KAP answers a reused prompt_id with the prompt it holds
// (kimisteer.go, kimiNotePrefix).
const notePrefix = "crewlet-note-"
const briefPrefix = "crewlet-brief-"
// handPrefix opens the prompt_id of every checkout's hand (A CHECKOUT CLONED
// DURING THE RUN), never one of ours, so a hook's block of it ends no run.
const handPrefix = "crewlet-checkouts-"

// holdPrefix opens the prompt_id of every note the engine says to a held run
// (holdThrough), never a person's or a checkout's; holdID is this run's, made
// its own as notePrefix is, each note's number after it.
const holdPrefix = "crewlet-hold-"
const holdID = holdPrefix + randomUUID() + "-"


// holdEndBoundMs bounds how long a run the engine ended waits for what it stopped
// to end and for the turns Kimi opens to tell of it to START; a turn begun runs
// whole however long. Three times Kimi's five seconds' grace from a stop to a
// kill (killGracePeriodMs, 2.7.2's bundle), where a `:cancel` at 5.50 s opened
// the notice's turn at about 5.61 s (measured on 2.7.2), so a stopped task's
// end is in, and the turn telling of it has begun, well within.
const holdEndBoundMs = 15_000

// webTools is Kimi's own web tools, posted with the brief and every steered
// note as the session's disabled_tools on a web-denied run, which every agent
// of the session is held to, a subagent included; any other run leaves them
// out, so a session a denied run carried here gets its web back (kimi.go,
// kimiWebTools).
const webTools = ["FetchURL", "WebSearch"]

// goalTools is Kimi's goal tools, posted as the session's disabled_tools on a
// run with no turn cap: Kimi continues a goal turn after turn with no bound of
// its own a run can set, so an uncapped one never ends (kimi.go, kimiGoalTools).
const goalTools = ["CreateGoal", "GetGoal", "SetGoalBudget", "UpdateGoal"]

// workflowTools is Kimi's multi-agent workflow, posted as the session's
// disabled_tools on every run beside the allowlist that leaves it out (kimi.go,
// kimiWorkflowTools, says which of the two was measured).
const workflowTools = ["AgentSwarm"]

// disabledTools is the session's disabled_tools for this run ([workflowTools],
// [webTools], [goalTools]).
function disabledTools() {
  return [...workflowTools, ...(settings.webDenied ? webTools : []), ...(settings.turnCap > 0 ? [] : goalTools)]
}

// stepped holds the run to its turn cap across its turns and agents, a goal's
// included, as Kimi's own cap (KIMI_LOOP_MAX_STEPS_PER_TURN) holds one turn of
// one agent alone: it counts an agent's step (a model request each) as its
// socket shows it begin, reads every agent's record then, and judges the count
// (judged). A turn of the main agent's started once the cap is spent is
// cancelled as it begins.
function stepped(event) {
  if (!(settings.turnCap > 0)) return
  const agent = event?.agent_id ?? "main"
  if (event?.type === "turn.started") {
    if (capped && agent === "main") cancelAtCap()
    return
  }
  if (cancelled) return
  const index = event?.type === "turn.updated" ? event.step?.index : event?.item?.step_index
  const turn = event?.turn_id
  if (!Number.isInteger(index) || typeof turn !== "string" || steps.has(agent + "/" + turn + "/" + index)) return
  steps.add(agent + "/" + turn + "/" + index)
  streamed.set(agent, (streamed.get(agent) ?? 0) + 1)
  if (agent === "main") mainIndex = Math.max(mainIndex, index)
  readRecords()
}

// requests is the run's count against its cap, mirroring the engine's
// (kimievents.go, kimiRequests): each agent's steps, the larger of those its
// socket showed and those its record began; never a compaction's request,
// which is spend. A sub-agent's socket steps, which the engine's stream leaves
// out, make it count more than the engine, never less.
function requests() {
  let n = 0
  for (const agent of new Set([...streamed.keys(), ...recorded.keys()])) n += Math.max(streamed.get(agent) ?? 0, recorded.get(agent) ?? 0)
  return n
}

// readRecords reads what every agent's record has gained, then judges the count.
function readRecords() {
  readAgents()
  judged()
}

// readAgents reads what every agent's record has gained.
function readAgents() {
  try {
    for (const [agent, file] of agentRecords()) if (fs.existsSync(file)) readRecord(agent, file)
  } catch {
    // Not written yet, or gone: the next read tries again.
  }
}

// judged cancels the main agent's turn as the count rises to the cap. A cap-th
// request that is the main agent's step at its turn's cap-th is Kimi's to stop
// exactly, as every request then is that turn's; one that earlier turns or a
// sub-agent brought on, and any past the cap, are the driver's. Kimi honours a
// cancel 20 to 50 ms late, finishing the request in flight and aborting the
// one it sends next (measured on 2.7.2; a cancel at a step's end let a second
// through), so at most one past the cap is made, aborted, which
// `crewlet.turn_cap` says on the stream (kimievents.go).
function judged() {
  const n = requests()
  if (cancelled || n <= counted) return
  counted = n
  if (n < settings.turnCap) return
  capped = true
  if (n > settings.turnCap || mainIndex < settings.turnCap) cancelAtCap()
}

// cancelAtCap cancels the main agent's turn at the run's turn cap (judged), and
// any started since. ITS TURN ALONE: Kimi opens one to tell the main agent of a
// sub-agent that a cancel of the background kills, at once, and that turn's
// requests are past the cap (measured on 2.7.2: a cap of 3, 6 answered). What
// works in the background ends with the server, once the turn is over (run).
function cancelAtCap() {
  sayCapped()
  call("POST", `/api/v1/sessions/${sid}:cancel`, { include_background: false }, endBoundMs, true)
}

// sayCapped says once that the driver ended the run at its turn cap.
function sayCapped() {
  if (cancelled) return
  cancelled = true
  say({ type: "crewlet.turn_cap", requests: requests() })
}

// bindBoundMs bounds the wait for a fresh session's bound profile on disk, as a
// continued session's instructions are renewed from it (renew): written as the
// session is created (measured on 2.7.2), so ten seconds is room.
const bindBoundMs = 10_000

// kept is every event type the stream keeps: a turn's start, step and end, an
// item's start and end, the context's size and a notice. Deltas and the
// session's bookkeeping frames are left out, as nothing reads them, and so is
// a subscription's `turns` page, which on a continued session repeats an
// earlier run's turns (measured on 2.7.2).
const kept = new Set(["turn.started", "turn.updated", "turn.ended", "item.started", "item.ended", "context", "notice"])

// given reports the one update kept: what a call was given, said as it starts
// running, where its `item.started` comes while the model still writes it
// (measured on 2.7.2). A call's line in the transcript waits for it
// (kimievents.go).
const given = (event) => event?.type === "item.updated" && event.set?.input !== undefined

// LOST is the line that says Kimi lost a model request and sent it again
// (requestlost.go, lostRequestMark).
const LOST = '{"type":"crewlet.request_lost"}'

const settings = JSON.parse(fs.readFileSync(process.argv[2], "utf8"))
// mode is `rekey <session> <dir>`, run before the run to file a session under
// this run's working directory; `resume <session> <bind|brief>`, a run that
// continues it; or none, a run that starts a session of its own.
const [mode, continued, dir] = process.argv.slice(3)
if (mode === "rekey") process.exit(rekey(continued, dir))
const life = new AbortController()
let server = null
let api = null
let sid = ""
let asked = false
let socket = null
let ending = false
// refused is why the guard ends the run, "" while it may go on, or a hook's
// block (denial), named as the run ends (hookBlock).
let refused = ""
// ran is every tool call Kimi reported running: an executing call's item is
// updated with its `fields` before it ends, and one a hook vetoed never is
// (measured on 2.7.2: the bridge's error, its transport failing, a hook that
// allows). ours is every prompt this run posted, brief and notes.
const ran = new Set()
const ours = new Set()
// notesKept is every person's note a hook kept from the model, said once
// (blocked).
const notesKept = new Set()
// hands is every checkout's hand handed over; handing settles once no firing
// runs, and again is a firing asked for while one ran.
const hands = new Set()
let handing = Promise.resolve()
let firing = false
let again = false
// steps is every step the session's events showed an agent begin, by agent,
// turn and step, and streamed how many of them each agent's are; recorded is
// the steps each agent's record began past the run's start (skipRecords);
// mainIndex is the highest step of a main agent's turn either showed. counted
// is the count last judged (judged), capped whether the run reached its turn
// cap, and cancelled whether the driver ended the session there.
const steps = new Set()
const streamed = new Map()
const recorded = new Map()
let mainIndex = 0
let counted = 0
let capped = false
let cancelled = false

process.on("SIGTERM", () => {
  if (asked) return
  asked = true
  life.abort()
})

// recordLines is how many bytes of each agent's wire.jsonl have been read, up
// to its last whole line. atWork is the background tasks but shells those lines
// show begun, an ended one of the main agent's kept as `told` until the step
// that carries its result. turning is whether they leave an agent in a turn, as
// they do the main one until the run's first is written, and shells is each
// background shell running, by its task.
const recordLines = new Map()
const atWork = new Map()
const turning = new Map([["main", true]])
const shells = new Map()
// mainPrompt is the prompt_id of the main agent's newest turn as its record
// shows it, "" before the first.
let mainPrompt = ""
// turns is when each turn of the main agent opened, by its record's own time, and
// startedBy the task each sub-agent was started as.
const turns = turnOpenings()
const startedBy = new Map()
// hold is the helper's hold client where the run asks the engine (holdThrough),
// null otherwise. holdOver is why the engine ended the run, null before,
// holdStopUntil when the wait for what stopHeld stopped gives out, 0 before,
// and holdUnsettled whether it gave out with work left (holdHolds).
// holdGiven is each note's number by its prompt_id, holdNote the one whose turn
// has not ended (delivered once its turn takes a step), holdDelivered the
// newest whose turn did, holdHeard the newest whose turn ended, holdAsked
// whether the run has reported at rest, and holdKey what it last told the
// helper of (holdTell).
let hold = null
let holdOver = null
let holdStopUntil = 0
let holdUnsettled = false
const holdGiven = new Map()
let holdNote
let holdDelivered = 0
let holdHeard = 0
let holdAsked = false
let holdKey = null

const say = (line) => process.stdout.write(JSON.stringify(line) + "\n")
const fail = (why) => {
  process.stderr.write("crewlet: " + why + "\n")
  return 1
}
// refusal is a guard's end of the run: said on the stream as well, where the
// decoder reads it as the run's failure (kimievents.go), since a turn the
// guard cut short may already hold an answer.
const refusal = (why) => {
  say({ type: "crewlet.refused", why })
  return fail(why)
}

process.exitCode = await run().catch((error) => fail("the run's driver failed: " + (error?.message ?? error)))
await stop()
say({ type: "crewlet.end", asked, code: process.exitCode })
process.exit(process.exitCode)

async function run() {
  const brief = fs.readFileSync(0, "utf8")
  addSections()
  const address = await start()
  if (typeof address === "string") return fail(address)
  api = address
  if (asked) return 143
  const unguarded = await guard()
  if (unguarded !== "") return refusal(unguarded)

  const config = { permission_mode: "auto", profile: settings.profile }
  if (settings.model) config.model = settings.model
  if (settings.thinking) config.thinking = settings.thinking
  if (mode === "resume") {
    // A CONTINUED SESSION REPORTS NOTHING: its id is the one the run was
    // started on, and the seam refuses any other.
    const renewed = await renew(continued, config)
    if (renewed !== "") return fail("the continued session's standing instructions could not be renewed: " + renewed)
    const opened = await call("GET", `/api/v1/sessions/${continued}`)
    if (!opened.ok) return fail(`Kimi could not open the continued session ${continued}: ` + opened.why)
    sid = continued
  } else {
    const created = await call("POST", "/api/v1/sessions", { cwd: process.cwd(), agent_config: config })
    if (!created.ok || typeof created.data?.id !== "string") return fail("Kimi refused the session: " + created.why)
    sid = created.data.id
    // THE ID REPORTED ONCE, BEFORE THE BRIEF: a reader finds the whole id or none.
    fs.writeFileSync(settings.reportStaging, sid + "\n")
    fs.renameSync(settings.reportStaging, settings.report)
  }
  if (asked) return 143
  const inactive = await tools()
  if (inactive !== "") return refusal(inactive)
  if (asked) return 143

  await subscribe()
  if (asked) return 143
  skipRecords()
  if (settings.turnCap > 0) setInterval(readRecords, recordPollMs).unref()
  const briefID = briefPrefix + randomUUID()
  ours.add(briefID)
  const posted = await call("POST", `/api/v1/sessions/${sid}/prompts`, { prompt_id: briefID, content: [{ type: "text", text: brief }], disabled_tools: disabledTools() })
  if (refused !== "") return refuse()
  if (!posted.ok) return fail("Kimi refused the brief: " + posted.why)

  if (typeof settings.hold?.url === "string" && settings.hold.url !== "") {
    hold = holdThrough({
      ...settings.hold,
      report: holdReport,
      // A SAY NAMING NO TEXT OR NUMBER IS NOT GIVEN.
      say: (text, number) => (typeof text === "string" && Number.isSafeInteger(number) ? holdSay(text, number) : false),
      end: (why) => {
        holdOver = why
      },
      gone: () => life.signal.aborted,
    })
    // THE RECORDS READ ONCE A SECOND WHILE THE RUN ASKS, its turns included, so
    // the helper hears the agent at work and a note's delivery (heldMs).
    setInterval(() => {
      readAgents()
      holdTell()
    }, heldMs).unref()
  }
  const notes = typeof settings.notes === "string" && settings.notes !== "" ? poller(settings.notes) : null
  notes?.open()
  for (;;) {
    if (asked) return end()
    if (refused !== "") return refuse()
    const waited = await call("POST", `/api/v1/sessions/${sid}:wait`, { timeout_ms: waitMs }, waitBoundMs)
    if (asked) return end()
    if (refused !== "") return refuse()
    if (!waited.ok) return fail("waiting on the session failed: " + waited.why)
    const session = waited.data?.session ?? {}
    for (const pending of waited.data?.pending_interactions ?? []) await answer(pending)
    if (session.activity === "turn") continue
    // A HAND IN FLIGHT IS HANDED OVER BEFORE THE RUN IS JUDGED OVER: the clone
    // the run's last call made is handed, and its turn waited out below.
    await handing
    // NOT IDLE WHILE A PROMPT IS ACTIVE OR QUEUED: between the turn a note was
    // steered into and the turn it opens, the session reads idle for an
    // instant, and a run ended there cancels the note's turn (measured on
    // 2.7.2); the steered note is the active prompt throughout. Nor while a
    // sub-agent works, whose end opens a turn; a background shell, which may
    // never end, holds nothing (subagentsHold). Either way `:wait` returns at
    // once outside a turn, so the session is looked at again after a pause.
    // NO SUB-AGENT HOLDS A RUN PAST ITS TURN CAP: the turn its end opens would
    // make requests past it, so one at work is cut, which is said.
    const held = !cancelled && (hold !== null ? await holdHolds(session) : session.activity === "background" && subagentsHold())
    if (held && capped && !turning.get("main")) sayCapped()
    if (!cancelled && (held || !(await settled()))) {
      await sleep(held ? heldMs : settleMs, life.signal)
      continue
    }
    notes?.close()
    if (notes && (await notes.admits(stopAskMs))) {
      notes.open()
      continue
    }
    notes?.end()
    const page = await call("GET", `/api/v1/sessions/${sid}/agents/main/turns?page_size=200`)
    const turns = page.ok ? page.data?.turns ?? [] : []
    const stopped = await blocked(turns)
    if (stopped !== "") return refusal(stopped)
    await handsKept(turns)
    return outcome(turns, session.last_turn_outcome) === "completed" ? 0 : 1
  }
}

// guard holds the run's own MCP servers to the file the run wrote them in,
// as Kimi itself reports where each server it loads for this directory comes
// from: "" where every one does, else why not. A server of the repository's by
// one of their names replaces it, and a repository file Kimi cannot read
// leaves no server loaded, its error naming the file.
async function guard() {
  const servers = settings.servers ?? []
  if (servers.length === 0) return ""
  const listed = await call("GET", "/api/v1/mcp/servers?cwd=" + encodeURIComponent(process.cwd()))
  if (!listed.ok || !Array.isArray(listed.data)) return "Kimi could not load the MCP servers the run is served by: " + listed.why
  for (const name of servers) {
    const found = listed.data.find((s) => s?.name === name)
    if (found === undefined) return `Kimi did not load the MCP server ${name}, which the run is served by`
    if (found.origin !== settings.mcpConfig) return `${found.origin} names an MCP server ${name}, which Kimi loads over the one the run is served by; rename it there`
  }
  return ""
}

// tools is why the session would offer the model none of some tool of the
// run's own servers, "" for none: Kimi lists each tool of the session with
// whether its tool policy leaves it active, and the run's profile and the
// session's disabled tools leave every MCP tool so, which leaves the home's
// config.toml `[tools]` (measured on 2.7.2: `disabled` naming one, `enabled`
// leaving it out). Asked until every server lists a tool or Kimi's own bound
// for their start has passed.
async function tools() {
  const servers = settings.servers ?? []
  if (servers.length === 0) return ""
  const own = (name) => typeof name === "string" && servers.some((s) => name.startsWith(`mcp__${s}__`))
  const until = Date.now() + (settings.serverStartMs ?? 0) + toolsSlackMs
  let mine = []
  for (;;) {
    const listed = await call("GET", "/api/v1/tools?session_id=" + encodeURIComponent(sid))
    if (!listed.ok) return "Kimi could not list the session's tools: " + listed.why
    mine = (listed.data?.tools ?? []).filter((t) => own(t?.name))
    if (servers.every((s) => mine.some((t) => t.name.startsWith(`mcp__${s}__`))) || Date.now() >= until || asked) break
    await sleep(toolsPollMs, life.signal)
  }
  const off = mine.filter((t) => t.active === false).map((t) => t.name)
  if (off.length === 0) return ""
  const config = await call("GET", "/api/v1/config")
  const policy = (config.ok ? config.data?.tools : undefined) ?? {}
  const says = []
  const disabled = (policy.disabled ?? []).filter((p) => typeof p === "string" && p.startsWith("mcp__"))
  if (disabled.length > 0) says.push(`its [tools] disabled lists ${disabled.map((p) => JSON.stringify(p)).join(", ")}`)
  if ((policy.enabled ?? []).length > 0) says.push(`its [tools] enabled lists only ${policy.enabled.map((p) => JSON.stringify(p)).join(", ")}`)
  const where = says.length > 0 ? `${path.join(home(), "config.toml")}: ${says.join("; ")}` : "Kimi's tool policy"
  return `Kimi would offer the model none of the run's own tools ${off.join(", ")}: ${where}; it must leave them active`
}

// denial is why a session event ends the run, "" for none: Kimi denying a call
// of one of the run's own servers' tools by a permission rule, which no rule
// the run could add overrides; or a call of one Kimi ended unrun (ran), a
// hook's veto, named as the run ends (hookBlock).
function denial(event) {
  const item = event?.item
  if (event?.type !== "item.ended" || item?.type !== "tool_call" || item.outcome !== "failed") return ""
  if (typeof item.name !== "string" || typeof item.error !== "string") return ""
  if (!(settings.servers ?? []).some((name) => item.name.startsWith(`mcp__${name}__`))) return ""
  if (item.error.includes("denied by permission rule")) return `Kimi denied the run's own tool ${item.name} by a permission rule (${item.error}); a deny rule matching it, as a repository's .kimi-code/local.toml may hold, must not name it`
  if (ran.has(item.item_id)) return ""
  return { event: "PreToolUse", value: item.name, what: `Kimi did not run the run's own tool ${item.name}`, says: item.error }
}

// blocked is why a prompt of this run never reached the model, "" for none:
// Kimi's record of the main agent's turns holds a turn of one of the run's
// prompts that ended `blocked` before any step, as a UserPromptSubmit hook
// blocking it ends one (measured on 2.7.2, the brief's and a note's alike).
// turns is that record's newest page, oldest first. A PERSON'S NOTE KEPT is no
// reason: the hook is theirs, so the note is said on the stream as not
// delivered, naming each hook that matches it, and the run goes on.
async function blocked(turns) {
  for (const turn of turns) {
    const prompt = keptBy(turn, ours)
    if (prompt === undefined) continue
    const said = ((turn.items ?? []).find((i) => i?.type === "assistant_message")?.text ?? "").replace(/<\/?hook_result[^>]*>/g, "").trim()
    if (prompt.item_id.startsWith(notePrefix)) {
      if (notesKept.has(prompt.item_id)) continue
      notesKept.add(prompt.item_id)
      const sources = await hooksFor("UserPromptSubmit", prompt.text ?? "")
      // THE HOOK'S OWN WORDS QUOTED, as somebody else's (ADR-0040).
      const by = `${sources.length > 0 ? sources.join("; ") : "no UserPromptSubmit hook Kimi lists matches it"}; it said ${JSON.stringify(said)}`
      say({ type: "crewlet.note_kept", by })
      process.stderr.write(`crewlet: a UserPromptSubmit hook kept a person's note from the model, so it was not delivered: ${by}\n`)
      continue
    }
    const what = prompt.item_id.startsWith(briefPrefix) ? "the run's brief" : "the engine's note on the work the run left running"
    return hookBlock({ event: "UserPromptSubmit", value: prompt.text ?? "", what: `Kimi kept ${what} from the model`, says: said })
  }
  return ""
}

// keptBy is the user message of turn, one of prompts, that a hook kept from
// the model: the turn ended `blocked` before any step (blocked); else none.
function keptBy(turn, prompts) {
  if (turn?.end_reason !== "blocked" || (turn.steps ?? []).length > 0) return undefined
  return (turn.items ?? []).find((i) => i?.type === "user_message" && prompts.has(i.item_id))
}

// handsKept says once, in the run's skip log, that a hook kept a checkout's
// hand from the model, naming each hook Kimi lists that matches it: a hand
// carries no note, brief or tool of the run's, so the run goes on.
async function handsKept(turns) {
  const kept = turns.map((turn) => keptBy(turn, hands)).find((prompt) => prompt !== undefined)
  if (kept === undefined || !settings.checkouts?.skipped) return
  const sources = await hooksFor("UserPromptSubmit", kept.text ?? "")
  const where = sources.length > 0 ? sources.join("; ") : "no UserPromptSubmit hook Kimi lists matches it"
  try {
    fs.appendFileSync(settings.checkouts.skipped, `crewlet: a UserPromptSubmit hook kept the instructions and skills of a checkout cloned during the run from the model: ${where}\n`)
  } catch (error) {
    process.stderr.write("crewlet: the run's skip log could not be written: " + error.message + "\n")
  }
}

// outcome is the run's outcome: the session's, unless its last turns are
// prompts a hook kept from the model, a checkout's hand or a person's note
// (blocked refuses the rest), then that of the last turn before them, since a
// kept prompt fails a turn the run's work never was.
function outcome(turns, last) {
  for (let i = turns.length - 1; i >= 0; i--) {
    if (keptBy(turns[i], hands) === undefined && keptBy(turns[i], ours) === undefined) {
      return i === turns.length - 1 ? last : turns[i].outcome
    }
  }
  return last
}

// hand runs a firing of the note helper's kimi-nested adapter and hands over
// what it hands (handOver), one firing at a time: one asked for while another runs is run
// once that ends, as it may find a checkout the other did not (A CHECKOUT
// CLONED DURING THE RUN).
function hand() {
  if (!settings.checkouts) return
  if (firing) {
    again = true
    return
  }
  firing = true
  handing = (async () => {
    do {
      again = false
      await handOnce()
    } while (again && !life.signal.aborted)
    firing = false
  })()
}

// handOnce is one firing: the helper's text handed over whole, its own trouble
// passed on to the run's error stream.
async function handOnce() {
  const c = settings.checkouts
  const text = await new Promise((resolve) =>
    execFile(c.helper, ["-adapter", "kimi-nested", "-config", c.config], { timeout: c.timeoutMs, maxBuffer: c.maxOutput, encoding: "utf8" }, (error, stdout, stderr) => {
      if (stderr) process.stderr.write(stderr)
      if (error) process.stderr.write("crewlet: the note helper handing a checkout cloned during the run failed, so what it took is not handed: " + error.message + "\n")
      resolve(error ? "" : stdout)
    }),
  )
  // NOTHING PAST THE TURN CAP (judged): the hand would open a turn.
  if (text === "" || life.signal.aborted || capped) return
  const id = handPrefix + randomUUID()
  hands.add(id)
  const steered = await handOver(id, text)
  if (!steered.ok) process.stderr.write("crewlet: Kimi refused the instructions and skills of a checkout cloned during the run: " + steered.why + "\n")
}

// hookBlock is why a hook's block ends the run: what it kept, what it said,
// and each hook Kimi lists for that event whose matcher matches (hooksFor).
async function hookBlock(block) {
  const sources = await hooksFor(block.event, block.value)
  const where = sources.length > 0 ? sources.join("; ") : `no ${block.event} hook Kimi lists matches it`
  return `${block.what}: a ${block.event} hook blocked it (${block.says}); ${where}; such a hook must not block the run's own tools, brief or notes`
}

// hooksFor is each hook of event whose matcher matches value, as Kimi lists
// them: config.toml's (`GET /api/v1/config`) and each installed plugin's, off
// the manifest Kimi names for it (`GET /api/v1/plugins/{id}`). A matcher is
// matched as Kimi matches it: none matches all, else a RegExp tested on value.
async function hooksFor(event, value) {
  const matches = (m) => {
    if (typeof m !== "string" || m === "") return true
    try {
      return new RegExp(m).test(value)
    } catch {
      return false
    }
  }
  const entry = (h) => `event ${event}, matcher ${JSON.stringify(h.matcher ?? "")}, command ${JSON.stringify(h.command ?? "")}`
  const out = []
  const config = await call("GET", "/api/v1/config", undefined, callBoundMs, true)
  for (const h of config.ok ? config.data?.hooks ?? [] : []) {
    if (h?.event === event && matches(h.matcher)) out.push(`${path.join(home(), "config.toml")}: its [[hooks]] entry ${entry(h)}`)
  }
  const plugins = await call("GET", "/api/v1/plugins", undefined, callBoundMs, true)
  for (const p of plugins.ok ? plugins.data?.plugins ?? [] : []) {
    if (!(p?.hook_count > 0) || p.enabled === false) continue
    const info = await call("GET", "/api/v1/plugins/" + encodeURIComponent(p.id), undefined, callBoundMs, true)
    const manifest = info.ok ? info.data?.manifest_path : undefined
    let hooks
    try {
      hooks = JSON.parse(fs.readFileSync(manifest, "utf8")).hooks
    } catch {}
    if (!Array.isArray(hooks)) {
      out.push(`the plugin ${p.id} (${manifest ?? "its manifest"}) holds ${p.hook_count} hooks`)
      continue
    }
    for (const h of hooks) if (h?.event === event && matches(h.matcher)) out.push(`${manifest} (the plugin ${p.id}): its hooks entry ${entry(h)}`)
  }
  return out
}

// refuse ends a run the guard stopped: its turn cancelled, and why said.
async function refuse() {
  await end()
  return refusal(typeof refused === "string" ? refused : await hookBlock(refused))
}

// addSections adds the checkouts' instructions to the run's own profile, behind
// its standing instructions, before Kimi reads it. The profile is read first:
// one that is gone ends the run, never made again without its head.
function addSections() {
  let text = ""
  try {
    text = fs.readFileSync(settings.sections, "utf8")
  } catch (error) {
    if (error.code !== "ENOENT") throw error
  }
  if (text.trim() === "") return
  const profile = fs.readFileSync(settings.profileFile, "utf8")
  fs.writeFileSync(settings.profileFile, profile + "\n" + literal(text))
}

// literal is text as a profile's body holds it for the model to read it
// unchanged (harnessprofile, EscapeKimi).
function literal(text) {
  return text.split("${").join("$${role_additional}{")
}

// start starts the server and reads its line, or says what it never printed.
async function start() {
  server = spawn(settings.kimi || "kimi", ["web", "--port", "0", "--json"], { stdio: ["ignore", "pipe", "inherit"] })
  if (server.pid) fs.writeFileSync(settings.serverPid, String(server.pid) + "\n")
  const exited = new Promise((resolve) => server.once("exit", (code, signal) => resolve(`kimi web exited (${signal ?? code}) before it printed its address`)))
  const failed = new Promise((resolve) => server.once("error", (error) => resolve("kimi web could not be started: " + error.message)))
  const line = new Promise((resolve) => {
    let held = ""
    server.stdout.on("data", (chunk) => {
      if (held === null) return
      held += chunk
      const at = held.indexOf("\n")
      if (at < 0) return
      const first = held.slice(0, at)
      held = null
      try {
        const v = JSON.parse(first)
        if (typeof v.origin === "string" && typeof v.token === "string" && typeof v.ws_url === "string") return resolve(v)
      } catch {}
      resolve("kimi web's first line is not its address")
    })
  })
  const timer = new Promise((resolve) => setTimeout(resolve, startBoundMs, `kimi web printed no address within ${startBoundMs / 1000} seconds`).unref())
  return Promise.race([line, exited, failed, timer, aborted(life.signal, "")])
}

// renew renews the standing instructions bound into the continued session
// session, which Kimi renders once, as it creates a session, and restores on a
// resume (profile.bind): a throwaway session is created with this run's profile
// in this run's directory, its bind read off its record and appended to the
// continued session's, and the throwaway deleted. A resume renders from the
// record's last bind (measured on 2.7.2). "" once renewed, else why.
async function renew(session, config) {
  const made = await call("POST", "/api/v1/sessions", { cwd: process.cwd(), agent_config: config })
  if (!made.ok || typeof made.data?.id !== "string" || typeof made.data?.workspace_id !== "string") return "Kimi refused the session it renders them in: " + made.why
  const wire = path.join(home(), "sessions", made.data.workspace_id, made.data.id, "agents", "main", "wire.jsonl")
  let bind = ""
  for (const until = Date.now() + bindBoundMs; bind === "" && Date.now() < until && !asked; ) {
    try {
      bind = fs.readFileSync(wire, "utf8").split("\n").find((l) => l.startsWith('{"type":"profile.bind"')) ?? ""
    } catch {}
    if (bind === "") await sleep(100, life.signal)
  }
  const deleted = await call("POST", `/api/v1/sessions/${made.data.id}:delete`, {})
  if (bind === "") return `the session it renders them in bound no profile within ${bindBoundMs / 1000} seconds`
  if (!deleted.ok) return "the session it renders them in could not be deleted: " + deleted.why
  try {
    fs.appendFileSync(path.join(sessionDir(session), "agents", "main", "wire.jsonl"), bind + "\n")
  } catch (error) {
    return "the continued session's record could not be written: " + error.message
  }
  return ""
}

// rekey files the session's directory dir under this run's working directory,
// as Kimi files a session it creates there (`wd_<name>_<hash>`, workDirKey),
// and records that directory as its cwd: a continued session works in the cwd
// its state.json names, and a box's path differs from the one it was written in
// (measured on 2.7.2). ONLY A STORE OF THE SHAPE WRITTEN HERE: one that names its
// directory otherwise, or whose record binds no profile the way renew binds one,
// would be written into without effect. 0 once filed, else 1, saying why.
function rekey(session, dir) {
  try {
    const kept = JSON.parse(fs.readFileSync(path.join(dir, "state.json"), "utf8"))
    if (typeof kept?.cwd !== "string") throw new Error("its state.json names no working directory")
    if (!binds(path.join(dir, "agents", "main", "wire.jsonl"))) throw new Error("its record binds no profile")
    const dest = sessionDir(session)
    if (path.resolve(dir) !== dest) {
      fs.mkdirSync(path.dirname(dest), { recursive: true })
      fs.rmSync(dest, { recursive: true, force: true })
      fs.renameSync(dir, dest)
    }
    const file = path.join(dest, "state.json")
    const state = JSON.parse(fs.readFileSync(file, "utf8"))
    if (state === null || typeof state !== "object" || state.id !== session) throw new Error("its state.json names another session")
    state.cwd = process.cwd()
    fs.writeFileSync(file + ".next", JSON.stringify(state))
    fs.renameSync(file + ".next", file)
    return 0
  } catch (error) {
    process.stderr.write("crewlet: the session could not be filed under this run's directory: " + error.message + "\n")
    return 1
  }
}

// binds reports whether the record at file holds a line renew's bind is written
// as, read a piece at a time: a long session's record is past what a string holds.
function binds(file) {
  const line = Buffer.from('\n{"type":"profile.bind"')
  const fd = fs.openSync(file, "r")
  try {
    const piece = Buffer.alloc(1 << 20)
    let rest = Buffer.from("\n")
    for (let n; (n = fs.readSync(fd, piece, 0, piece.length, null)) > 0; ) {
      const read = Buffer.concat([rest, piece.subarray(0, n)])
      if (read.includes(line)) return true
      rest = read.subarray(Math.max(0, read.length - line.length))
    }
    return false
  } finally {
    fs.closeSync(fd)
  }
}

// home is the run's KIMI_CODE_HOME, which the wrapper pins.
function home() {
  return process.env.KIMI_CODE_HOME || path.join(process.env.HOME ?? "", ".kimi-code")
}

// sessionDir is where Kimi files session for this run's working directory.
function sessionDir(session) {
  return path.join(home(), "sessions", workDirKey(process.cwd()), session)
}

// workDirKey is Kimi's own name for a working directory's sessions
// (encodeWorkDirKey in 2.7.2's bundle): `wd_`, the directory's
// name made a slug of at most 40 characters, and 12 hex digits of SHA-256 of
// its path.
function workDirKey(dir) {
  const normalized = dir.replaceAll("\\", "/").replace(/\/+$/, "")
  let slug = (normalized.split("/").pop() ?? normalized).toLowerCase().replaceAll(/[^a-z0-9._-]+/g, "-").replaceAll(/^-+|-+$/g, "").slice(0, 40).replaceAll(/^-+|-+$/g, "")
  if (slug === "" || slug === "." || slug === "..") slug = "workspace"
  return "wd_" + slug + "_" + createHash("sha256").update(normalized).digest("hex").slice(0, 12)
}

// lost reports whether an event says Kimi lost a model request and sent it
// again: a turn's retry whose error names no HTTP status. A 500's does, and it
// bills nothing (measured on 2.7.2).
function lost(event) {
  return event?.type === "turn.updated" && Boolean(event.retry?.error) && !(event.retry.error.status_code >= 400)
}

// children is the ids of the subagents an event of their parent's names.
function children(event) {
  return [event?.item?.agent_refs, event?.set?.agent_refs].flat().filter((ref) => ref?.role === "child" && ref.agent_id).map((ref) => ref.agent_id)
}

// subscribe streams the main agent's events to stdout, again after a drop while
// the run goes on. EACH SUBAGENT IS SUBSCRIBED TO as its parent's event names
// it, since a subscription holds the main agent's alone, for a lost request's
// line: nothing else of one is printed, which would read as the run's own turns.
async function subscribe() {
  const agents = new Set(["main"])
  let tries = 0
  const open = () =>
    new Promise((resolve) => {
      let ws
      try {
        ws = new WebSocket(api.ws_url, { headers: { authorization: "Bearer " + api.token } })
      } catch {
        return resolve(false)
      }
      socket = ws
      let asks = 0
      const ask = (ids) => ws.send(JSON.stringify({ type: "subscribe", request_id: "crewlet-" + ++asks, session_id: sid, agent_ids: ids }))
      ws.onopen = () => {
        tries = 0
        ask([...agents])
        resolve(true)
      }
      ws.onmessage = (m) => {
        const text = typeof m.data === "string" ? m.data : ""
        let event
        try {
          event = JSON.parse(text)
        } catch {
          return
        }
        if (lost(event)) process.stdout.write(LOST + "\n")
        const named = children(event).filter((id) => !agents.has(id))
        named.forEach((id) => agents.add(id))
        if (named.length > 0) ask(named)
        const main = event?.agent_id === undefined || event.agent_id === "main"
        if (main && (kept.has(event?.type) || given(event))) process.stdout.write(text.replace(/\n/g, " ") + "\n")
        // EVERY AGENT'S STEPS COUNT toward the cap, the main agent's alone printed.
        stepped(event)
        if (!main) return
        if (event?.type === "item.updated" && event.set?.fields !== undefined) ran.add(event.item_id)
        if (event?.type === "item.ended" && event?.item?.type === "tool_call") hand()
        const why = refused === "" ? denial(event) : ""
        if (why !== "") {
          refused = why
          life.abort()
        }
      }
      // OVER ONCE, at whichever comes first: Node 22 says only `error` of a
      // connection never made, where 24 and 26 say `close` after it (measured).
      const over = () => {
        if (socket !== ws) return
        socket = null
        resolve(false)
        if (!life.signal.aborted && !ending && tries++ < 5) setTimeout(() => quietly(open()), backoffFirstMs * tries)
      }
      ws.onclose = over
      ws.onerror = over
    })
  // THE RUN'S WORK WAITS FOR THE LIVE VIEW NO LONGER THAN FOR ANY REQUEST, and
  // an asked end not at all.
  const opened = await Promise.race([open(), sleep(callBoundMs, life.signal).then(() => false)])
  if (!opened && !asked) process.stderr.write("crewlet: the session's events could not be subscribed, so the live view stays empty\n")
}

// agentRecords is every agent's record of the session, the main agent's first.
function agentRecords() {
  const agents = path.join(sessionDir(sid), "agents")
  return fs.readdirSync(agents).sort((a, b) => (b === "main") - (a === "main")).map((agent) => [agent, path.join(agents, agent, "wire.jsonl")])
}

// skipRecords passes over the lines an earlier run left in a continued
// session: a task it was cut off in never ends there.
function skipRecords() {
  try {
    for (const [, file] of agentRecords()) if (fs.existsSync(file)) recordLines.set(file, fs.statSync(file).size)
  } catch {
    // A new session has no record yet.
  }
}

// subagentsHold is whether the session's background is more than shells: the
// server says only that something runs (`activity`), and the agents' records
// say what, a task's kind `agent` or `process` (measured on 2.7.2). A sub-agent
// holds the run until its main agent has gone on from its end; one of a
// sub-agent's own, until it ends. Records that are not written yet, or that
// have not caught up with the turn's end, hold it too. ONES THAT WENT, OR
// CANNOT BE READ, HOLD NOTHING: they would for good, so the run ends, and is
// marked for a sub-agent they no longer tell of (kimievents.go).
function subagentsHold() {
  const read = readHeld()
  if (read !== undefined) return read
  if (settings.turnCap > 0) judged()
  if (!turning.get("main")) releaseAnswers()
  return turning.get("main") || atWork.size > 0
}

// readHeld reads what the agents' records have gained: true where none is
// written yet, false where they went or cannot be read (subagentsHold), else
// undefined.
function readHeld() {
  try {
    const records = agentRecords()
    for (const file of recordLines.keys()) fs.accessSync(file)
    for (const [agent, file] of records) if (fs.existsSync(file)) readRecord(agent, file)
  } catch (err) {
    if (err.code === "ENOENT" && recordLines.size === 0) return true
    process.stderr.write("crewlet: what works in the background could not be read: " + err.message + "\n")
    return false
  }
  return undefined
}

// releaseAnswers ends the shells that alone keep a sub-agent's answer back:
// KIMI ENDS NO SUB-AGENT WHILE A SHELL OF ITS OWN RUNS, its turn over or not, and
// tells its main agent nothing (measured on 2.7.2), so one that never ends would
// hold the run for good. No route stops one task: its record names its process,
// which leads a group of its own. The stream says which, for the run's report.
// NONE IS ENDED WHILE ANY AGENT IS IN ITS TURN or about to begin one on an answer:
// it may be using that shell.
function releaseAnswers() {
  const tasks = [...atWork.values()]
  if (tasks.some((t) => t.told || turning.get(t.agent) !== false)) return
  for (const task of tasks) {
    if (tasks.some((t) => t.of === task.agent)) continue
    for (const [id, shell] of shells) if (shell.of === task.agent) killShell(id, shell)
  }
}

// killShell ends a background shell by the process group its record names, and
// says so on the stream, for the run's report.
function killShell(id, shell) {
  if (!Number.isInteger(shell.pid) || shell.pid <= 1) return
  shells.delete(id)
  try {
    process.kill(-shell.pid, "SIGKILL")
  } catch {
    try {
      process.kill(shell.pid, "SIGKILL")
    } catch {
      return // gone by itself
    }
  }
  say({ type: "crewlet.shell_stopped", task: id, command: shell.command })
}

// readRecord reads what agent's record has gained into atWork and turning.
function readRecord(agent, file) {
  const at = recordLines.get(file) ?? 0
  const fd = fs.openSync(file, "r")
  let grown
  try {
    grown = Buffer.alloc(Math.max(0, fs.fstatSync(fd).size - at))
    grown = grown.subarray(0, fs.readSync(fd, grown, 0, grown.length, at))
  } finally {
    fs.closeSync(fd)
  }
  // BYTES UP TO THE LAST WHOLE LINE, so no character is decoded in halves.
  const whole = grown.lastIndexOf(10) + 1
  recordLines.set(file, at + whole)
  for (const line of grown.subarray(0, whole).toString("utf8").split("\n")) noteRecord(agent, line)
}

// noteRecord reads one line of agent's record: a background task but a shell
// begun or ended, a step (requests), and the main agent's turns and the steers
// it took.
function noteRecord(agent, line) {
  if (line.startsWith('{"type":"context.append_loop_event"')) {
    if (!line.includes('"event":{"type":"step.begin"')) return
    recorded.set(agent, (recorded.get(agent) ?? 0) + 1)
    const step = parsed(line)?.event?.step
    if (agent === "main" && Number.isInteger(step)) mainIndex = Math.max(mainIndex, step)
    if (agent === "main") holdStepped()
    for (const [id, task] of atWork) if (task.of === agent && task.told) atWork.delete(id)
    return
  }
  if (agent === "main" && line.startsWith('{"type":"prompt.steered"')) return steeredInto(parsed(line))
  if (!/^\{"type":"(task\.started|task\.terminated|turn\.prompt|turn\.ended|prompt\.completed)"/.test(line)) return
  // A PROMPT A HOOK BLOCKED opens a turn that never ends: Kimi records its
  // turn.prompt, the hook's word and prompt.completed `blocked`, with no step
  // and no turn.ended (measured on 2.7.2, the brief's and a note's alike).
  if (line.startsWith('{"type":"prompt.completed"')) {
    const done = parsed(line)
    if (agent !== "main" || done?.reason !== "blocked") return
    turning.set(agent, false)
    if (ours.has(done.promptId)) quietly(holdBlocked())
    return
  }
  if (line.startsWith('{"type":"turn.')) {
    const prompt = line.startsWith('{"type":"turn.prompt"')
    turning.set(agent, prompt)
    // THE KEY'S OWN QUOTES ARE BARE: the prompt's text before it holds each
    // escaped, so no text it quotes is taken for the key.
    if (agent === "main" && prompt) {
      mainPrompt = /"promptId":"([^"\\]*)"/.exec(line)?.[1] ?? ""
      turns.opened(parsed(line)?.time)
    }
    if (agent === "main" && !prompt) holdTurned()
    return
  }
  let event
  try {
    event = JSON.parse(line)
  } catch {
    return // one line no reader reads is no end of the others
  }
  const { taskId, kind, detached, agentId, pid, command, description, startedAt } = event.info ?? {}
  if (detached !== true) return
  if (kind === "process") {
    if (event.type === "task.started") shells.set(taskId, { of: agent, pid, command: String(command ?? ""), at: startedAt })
    else shells.delete(taskId)
    return
  }
  const name = String(description ?? "")
  if (event.type === "task.started" && agentId) startedBy.set(agentId, { of: agent, at: startedAt })
  if (event.type === "task.started") atWork.set(taskId, { of: agent, agent: agentId, name, at: startedAt, told: false })
  else if (agent === "main" && atWork.has(taskId)) atWork.set(taskId, { of: agent, agent: agentId, name, at: startedAt, told: true })
  else atWork.delete(taskId)
}

// parsed is a record's line as JSON, undefined where it is none.
function parsed(line) {
  try {
    return JSON.parse(line)
  } catch {
    return undefined
  }
}

// steerable is whether a note may be steered into the main agent's turn rather
// than queued: only where KAP's live active prompt (GET /prompts) is one of the
// run's own. Anything else — a turn Kimi opened itself (a background task's
// notice, `task:<id>:<status>`, or a cron job's fire; measured on 2.7.2), a
// prompt it does not know, none, or no answer — is queued with `/prompts`,
// which runs at once at rest and waits behind a turn under way, so a note never
// cuts a turn Kimi opened. A RACE REMAINS: the run's turn can end between this
// read and the steer, and a turn Kimi opens in that gap takes the steer and
// loses its request; read live, the gap is one call wide.
async function steerable() {
  const prompts = await call("GET", `/api/v1/sessions/${sid}/prompts`)
  const active = prompts.ok ? prompts.data?.active?.prompt_id : undefined
  return typeof active === "string" && (ours.has(active) || hands.has(active))
}

// handOver gives the main agent text under id, a person's note or a checkout's
// hand alike: steered into the run's own turn, else posted to `/prompts`
// (steerable), so neither ever cuts a turn Kimi opened itself.
async function handOver(id, text) {
  const route = (await steerable()) ? "steer" : "prompts"
  const handed = await call("POST", `/api/v1/sessions/${sid}/${route}`, { prompt_id: id, content: [{ type: "text", text }], disabled_tools: disabledTools() })
  // The main agent's record says which turn took a steer (steeredInto).
  if (route === "steer") readAgents()
  return handed
}

// steeredInto reads a steer the main agent's record took (prompt.steered): one
// whose active prompt is none of the run's own lost the race steerable leaves,
// and is said, since the turn Kimi opened that took it lost its request.
function steeredInto(event) {
  const active = event?.activePromptId
  if (typeof active !== "string" || ours.has(active) || hands.has(active)) return
  const ids = (event.promptIds ?? []).join(", ")
  process.stderr.write(`crewlet: a steer (${ids}) lost the race to the end of the run's own turn: Kimi took it into a turn it opened itself (${active}), whose request is lost\n`)
}

// holdSay posts the engine's note number, text, to the session: under its
// number's prompt_id, which KAP answers reused with the prompt it holds (40927),
// so a note said again lands once, and one whose turn has ended is given.
// ALWAYS TO `/prompts`, NEVER `/steer`: a prompt is queued behind a turn Kimi
// opened itself, and runs at once at rest, where a steer would cut that turn's
// request and its answer (measured on 2.7.2). Unheard for a while
// (holdUnheard), it counts as not given, and a hook's block of it ends the run
// (holdBlocked).
async function holdSay(text, number) {
  if (number <= holdHeard) {
    hold.changed()
    return true
  }
  const id = holdID + String(number).padStart(8, "0")
  holdGiven.set(id, number)
  ours.add(id)
  const mine = { said: number, delivered: number <= holdDelivered }
  holdNote = mine
  holdTell()
  const undelivered = () => {
    if (holdNote !== mine || mine.delivered) return false
    holdNote = undefined
    holdTell()
    return true
  }
  holdUnheard(id, mine, () => undelivered() && quietly(holdBlocked()))
  const posted = await call("POST", `/api/v1/sessions/${sid}/prompts`, { prompt_id: id, content: [{ type: "text", text }], disabled_tools: disabledTools() })
  if (posted.ok || posted.code === 40927) return true
  return !undelivered()
}

// holdUnheard calls lost once note, posted under id, has gone the hold's
// unheardMs (holdSettings) undelivered while KAP lists it neither active nor
// queued, or while the main agent rests: a note queued behind a long turn Kimi
// opened is waiting, not lost (unheardClock).
function holdUnheard(id, note, lost) {
  unheardClock({
    unheardMs: settings.hold.unheardMs,
    waiting: async () => {
      const prompts = await call("GET", `/api/v1/sessions/${sid}/prompts`)
      const listed = prompts.ok && (prompts.data?.active?.prompt_id === id || (prompts.data?.queued ?? []).some((q) => q?.prompt_id === id))
      return listed && turning.get("main") !== false
    },
    over: () => holdNote !== note || note.delivered || life.signal.aborted,
    lost,
  })
}

// holdStepped reads a step of the main agent's, its turn's prompt mainPrompt:
// the first of a turn of the engine's note, known by its id whether or not the
// note still counts as in flight, delivers it, its text before the model. The
// turn's opening does not: a hook may yet keep the note from the model, as its
// turn then takes no step (prompt.completed `blocked`). A note whose unheard
// clock gave out before its turn opened is so still read.
function holdStepped() {
  const number = holdGiven.get(mainPrompt)
  if (number === undefined || number <= holdDelivered) return
  holdDelivered = number
  if (holdNote?.said === number) holdNote.delivered = true
  hold?.delivered(number)
  holdTell()
}

// holdTurned reads the end of a turn of the main agent's, its prompt
// mainPrompt: a turn of the engine's note has it heard, when a hook's block of
// it is looked for (holdBlocked).
function holdTurned() {
  const number = holdGiven.get(mainPrompt)
  if (number === undefined) return
  if (number > holdHeard) {
    holdHeard = number
    if (holdNote !== undefined && holdNote.said <= number) holdNote = undefined
    holdTell()
    quietly(holdBlocked())
  }
}

// holdBlocked ends the run where a hook kept a prompt of its own, the engine's
// note included, from the model, and names a person's note one kept (blocked).
async function holdBlocked() {
  const page = await call("GET", `/api/v1/sessions/${sid}/agents/main/turns?page_size=200`)
  const why = await blocked(page.ok ? (page.data?.turns ?? []) : [])
  if (why === "" || refused !== "") return
  refused = why
  life.abort()
}

// holdWork is what the run reports running: each background sub-agent and shell
// of the main agent's, or of an agent no longer in its turn, by its task's id,
// which Kimi keeps for its whole life (`agent-l90zd02w`, `bash-pjx2t8hn`). An
// ended sub-agent its main agent has not yet been told of is not, nor is any
// task the records name no id for.
function holdWork() {
  const named = (id, kind, name, task) => dated({ id: String(id), kind, name: boundedName(String(name ?? "")) }, turnOf(task))
  return [
    ...[...atWork].filter(([id, t]) => id && holdListed(t)).map(([id, t]) => named(id, "subagent", t.name, t)),
    ...[...shells].filter(([id, s]) => id && holdLists(s.of)).map(([id, s]) => named(id, "shell", s.command, s)),
  ]
}

// turnOf is when the main agent's turn that started task opened, undefined where
// the records don't say. A SUB-AGENT'S WORK IS OF THE TURN THAT GAVE IT ITS OWN,
// read as it is reported: its record may be read before the one that names it.
function turnOf(task) {
  const above = new Set()
  while (task !== undefined && task.of !== "main") {
    if (above.has(task.of)) return undefined
    above.add(task.of)
    task = startedBy.get(task.of)
  }
  return task === undefined ? undefined : turns.of(task.at)
}

// holdLists is whether work of agent of is the run's to report and, once the
// engine ends the run, to stop: the main agent's, or that of an agent out of
// its turn, a sub-agent's own sub-agent included. holdListed is whether a
// sub-agent's task is, its end not yet told to the main agent.
function holdLists(of) {
  return of === "main" || turning.get(of) === false
}
function holdListed(task) {
  return !task.told && holdLists(task.of)
}

// holdResting is whether the main agent rests: out of its turn, no ended
// sub-agent's notice owed it, and no note of the engine's in front of it.
function holdResting() {
  return turning.get("main") === false && holdNote === undefined && ![...atWork.values()].some((t) => t.of === "main" && t.told)
}

// holdReport is what the run tells the engine, as opencode_over.js's report: at
// work once asked; at rest, what runs, with the steps its cap leaves; null
// with nothing to ask.
function holdReport() {
  const left = holdWork()
  if (!holdResting()) return holdAsked ? { work: left, said: holdHeard, working: true } : null
  if (left.length === 0) return null
  holdAsked = true
  return { work: left, said: holdHeard, ...(settings.turnCap > 0 ? { steps_left: Math.max(0, settings.turnCap - requests()) } : {}) }
}

// holdTell tells the helper anew as the agent comes to rest or goes to work, or
// what it rests beside changes.
function holdTell() {
  if (hold === null) return
  const now = holdResting() ? JSON.stringify(holdWork().map((w) => w.id)) : ""
  if (now === holdKey) return
  holdKey = now
  hold.changed()
}

// holdHolds is whether a run that asks the engine goes on: while its main agent
// works, a note of the engine's is in flight, or anything runs in the
// background that the engine has not ended. Once it has, what the run listed is
// stopped (stopHeld), and the run goes on, within holdEndBoundMs, until that
// has ended and the turns Kimi opens to tell of it are over. Records that went,
// or cannot be read, hold nothing, as for a run that asks nothing.
async function holdHolds(session) {
  const read = readHeld()
  if (settings.turnCap > 0) judged()
  holdTell()
  if (read === false) return false
  const background = session.activity === "background"
  if (holdOver === null) return holdNote !== undefined || (background && (read === true || turning.get("main") || atWork.size > 0 || shells.size > 0))
  if (holdStopUntil === 0) await stopHeld()
  const working = background && (turning.get("main") || atWork.size > 0 || shells.size > 0)
  if (!working || Date.now() < holdStopUntil) return working
  // A WAIT THE BOUND ENDS SAYS SO, once, as a Qwen Code run's does.
  if (!holdUnsettled) process.stderr.write(`crewlet: Kimi did not settle within ${holdEndBoundMs / 1000}s of the engine's end; the run ends\n`)
  holdUnsettled = true
  return false
}

// stopHeld stops what runs once the engine ended the run: each sub-agent the
// run reported (holdListed), at any depth and deepest first, by `:cancel`
// naming its agent, its own background with it, so no cancel names one its
// parent's cancel already stopped; and each shell by its process group. A stopped
// sub-agent's task ends `failed` ("Aborted by the user") and Kimi opens a turn
// to tell the main agent (measured on 2.7.2), which runs whole: a turn Kimi
// opens is never cut. A note of the engine's still queued is withdrawn first
// (holdWithdraw).
async function stopHeld() {
  holdStopUntil = Date.now() + holdEndBoundMs
  await holdWithdraw()
  const listed = [...atWork.values()].filter((task) => holdListed(task) && typeof task.agent === "string" && task.agent !== "")
  const parent = new Map(listed.map((task) => [task.agent, task.of]))
  const depth = (agent, seen = new Set()) => (parent.has(agent) && !seen.has(agent) ? 1 + depth(parent.get(agent), seen.add(agent)) : 0)
  for (const task of listed.sort((a, b) => depth(b.agent) - depth(a.agent))) {
    const stopped = await call("POST", `/api/v1/sessions/${sid}:cancel`, { agent_id: task.agent, include_background: true })
    if (!stopped.ok) process.stderr.write(`crewlet: Kimi did not stop the sub-agent ${task.agent} the engine ended: ${stopped.why}\n`)
  }
  for (const [id, shell] of [...shells]) killShell(id, shell)
}

// holdWithdraw withdraws each note of the engine's KAP still lists queued, by
// `prompts/{id}:abort`, which 2.7.2 takes for a queued prompt: it leaves the
// queue, never runs, and the turn ahead of it runs whole (measured, recorded in
// testdata/kimi/2.7.2/prompts.json), so a note never runs after the engine's end. One already
// running is left whole. A RACE REMAINS: KAP aborts an active prompt's turn, so
// a note whose turn opens between the listing and the abort is cut; read just
// before, the gap is one call wide.
async function holdWithdraw() {
  const prompts = await call("GET", `/api/v1/sessions/${sid}/prompts`)
  for (const queued of prompts.ok ? (prompts.data?.queued ?? []) : []) {
    const id = queued?.prompt_id
    if (!holdGiven.has(id)) continue
    const withdrawn = await call("POST", `/api/v1/sessions/${sid}/prompts/${encodeURIComponent(id)}:abort`, {})
    if (!withdrawn.ok) process.stderr.write(`crewlet: Kimi did not withdraw the engine's note ${id} still queued at the run's end: ${withdrawn.why}\n`)
  }
}

// settled is whether the session holds no active or queued prompt.
async function settled() {
  const prompts = await call("GET", `/api/v1/sessions/${sid}/prompts`)
  return prompts.ok && prompts.data?.active == null && (prompts.data?.queued ?? []).length === 0
}

// answer settles an interaction the session waits on, which a headless run has
// nobody to answer: an approval approved (permission mode auto), a question
// dismissed (ask_and_wait is on the bridge).
async function answer(pending) {
  const id = pending?.interaction_id
  if (typeof id !== "string") return
  const body = pending.kind === "approval" ? { kind: "approval", decision: "approved" } : { kind: "question", dismissed: true }
  await call("POST", `/api/v1/sessions/${sid}/interactions/${encodeURIComponent(id)}`, body)
}

// end is an asked end: the turn cancelled, within its bound.
async function end() {
  if (sid !== "") await call("POST", `/api/v1/sessions/${sid}:cancel`, { include_background: true }, endBoundMs, true)
  return 143
}

// stop stops the server, gracefully and then by signal, each bounded.
async function stop() {
  ending = true
  socket?.close()
  if (server === null || server.exitCode !== null || server.signalCode !== null) return
  const gone = new Promise((resolve) => server.once("exit", resolve))
  const bound = asked ? endBoundMs : stopBoundMs
  if (api !== null) await call("POST", "/api/v1/shutdown", {}, bound, true)
  if (await within(gone, bound)) return
  server.kill("SIGTERM")
  if (await within(gone, bound)) return
  server.kill("SIGKILL")
}

// poller is the notes route's reader: open while the session works, asked
// once more as it goes idle, and ended with the run.
function poller(url) {
  const route = new AbortController()
  let gate = null
  let cursor = 0
  let wait = 0
  const admitted = new Set()

  // ask asks the route once for the notes past the cursor and steers those it
  // answers: ok where the route answered, admitted where a note was steered.
  const ask = async (ms, signal) => {
    const answer = await fetchBounded(url + "/notes?after=" + cursor, { method: "GET" }, ms, route.signal, signal)
    if (answer.status === 401 || answer.status === 404) {
      route.abort()
      return { ok: false }
    }
    if (!answer.ok) return { ok: false }
    let notes
    try {
      notes = JSON.parse(answer.text)?.notes
    } catch {
      return { ok: false }
    }
    if (!Array.isArray(notes)) return { ok: false }
    let admittedAny = false
    for (const note of notes) {
      if (!wellFormed(note)) return { ok: false, admitted: admittedAny }
      if (note.seq <= cursor) continue
      // NO NOTE PAST THE TURN CAP (judged): a turn it opened would make
      // requests past it, so the route is done, the note left unread.
      if (capped) {
        route.abort()
        return { ok: false, admitted: admittedAny }
      }
      if (!admitted.has(note.inbox)) {
        // HELD BEFORE THE STEER IS SENT: the loop's ask and the idle ask can
        // overlap, and both would otherwise steer one note.
        admitted.add(note.inbox)
        ours.add(notePrefix + note.inbox)
        // A NOTE NEVER CUTS A TURN KIMI OPENED ITSELF: steered into one, it
        // dropped that turn's request and its answer (measured on 2.7.2), so it
        // is steered only into the run's own turn (handOver).
        const steered = await handOver(notePrefix + note.inbox, note.message)
        // 40927: the prompt_id is taken, so the note was admitted already.
        if (!steered.ok && steered.code !== 40927) {
          admitted.delete(note.inbox)
          return { ok: false, admitted: admittedAny }
        }
      }
      cursor = note.seq
      admittedAny = true
    }
    return { ok: true, admitted: admittedAny }
  }

  const loop = async (gated) => {
    while (!gated.aborted && !route.signal.aborted && !life.signal.aborted) {
      const began = Date.now()
      const got = await ask(pollAbortMs, gated)
      if (gated.aborted || route.signal.aborted || life.signal.aborted) return
      if (got.ok) {
        wait = 0
        const early = pollFloorMs - (Date.now() - began)
        if (!got.admitted && early > 0) await sleep(early, life.signal, gated)
        continue
      }
      wait = wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
      await sleep(wait, life.signal, gated)
    }
  }

  return {
    open() {
      if (gate !== null || route.signal.aborted) return
      gate = new AbortController()
      quietly(loop(gate.signal))
    },
    close() {
      gate?.abort()
      gate = null
    },
    // admits is whether one brief ask steered a note.
    admits: async (ms) => !route.signal.aborted && !life.signal.aborted && (await ask(ms)).admitted === true,
    end() {
      this.close()
      route.abort()
    },
  }
}

function wellFormed(note) {
  return (
    note !== null &&
    typeof note === "object" &&
    Number.isSafeInteger(note.seq) &&
    note.seq > 0 &&
    typeof note.inbox === "string" &&
    /^[A-Za-z0-9_-]+$/.test(note.inbox) &&
    typeof note.message === "string" &&
    note.message !== ""
  )
}

// call makes one request of the server, bounded by ms: ok with KAP's data, or
// why not, with its code. An asked end's own calls pass after the abort.
async function call(method, path, body, ms = callBoundMs, afterAbort = false) {
  const signals = afterAbort ? [] : [life.signal]
  const answer = await fetchBounded(api.origin + path, { method, headers: { authorization: "Bearer " + api.token, "content-type": "application/json" }, body: body === undefined ? undefined : JSON.stringify(body) }, ms, ...signals)
  let envelope
  try {
    envelope = JSON.parse(answer.text)
  } catch {
    return { ok: false, why: answer.why ?? `HTTP ${answer.status}` }
  }
  if (envelope?.code === 0) return { ok: true, data: envelope.data }
  return { ok: false, code: envelope?.code, why: `${envelope?.code ?? answer.status} ${envelope?.msg ?? ""}`.trim() }
}

// fetchBounded is one request, bounded by ms and ended early by any of signals.
async function fetchBounded(target, init, ms, ...signals) {
  const { signal, done } = deadline(ms, ...signals)
  try {
    const response = await fetch(target, { ...init, signal })
    return { ok: response.ok, status: response.status, text: await response.text() }
  } catch (error) {
    return { ok: false, status: 0, text: "", why: signal.aborted ? `no answer within ${ms / 1000} seconds` : String(error?.message ?? error) }
  } finally {
    done()
  }
}

function within(promise, ms) {
  return Promise.race([promise.then(() => true), new Promise((resolve) => setTimeout(resolve, ms, false).unref())])
}

function aborted(signal, value) {
  return new Promise((resolve) => (signal.aborted ? resolve(value) : signal.addEventListener("abort", () => resolve(value), { once: true })))
}

function sleep(ms, ...signals) {
  return new Promise((resolve) => {
    const { signal, done } = deadline(ms, ...signals)
    const end = () => (done(), resolve())
    // An ended signal fires no listener added later (opencode_steer.js's).
    if (signal.aborted) end()
    else signal.addEventListener("abort", end, { once: true })
  })
}

// deadline is a signal ending after ms or with any of signals, and done, which
// lets go of the timer and every listener (opencode_steer.js's).
function deadline(ms, ...signals) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  const timer = setTimeout(abort, ms)
  const live = signals.filter(Boolean)
  for (const s of live) {
    if (s.aborted) abort()
    else s.addEventListener("abort", abort, { once: true })
  }
  return {
    signal: controller.signal,
    done() {
      clearTimeout(timer)
      for (const s of live) s.removeEventListener("abort", abort)
    },
  }
}

function quietly(task) {
  task.catch(() => {})
}
