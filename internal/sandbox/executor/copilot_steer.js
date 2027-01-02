// crewlet-notes — the extension a Copilot run loads from its own
// $COPILOT_HOME/extensions/crewlet-notes-<12 hex>/extension.mjs: it hands the run a
// person's notes between its steps, holds it to its seat's turn cap, keeps every
// other MCP server off the bridge's names, and holds it open while the engine
// is asked what becomes of work still running (copilot_hold.mjs, beside it).
// The servers of the checkout the run started in it holds to the config its
// seat trusts (copilot_servers.mjs), and another extension that never answers a
// hook it ends (copilot_hooks.mjs), both beside it too.
//
// The engine embeds this file (copilotsteer.go) and writes it with the run's
// own settings in place of the `config` placeholder below: the notes route, the
// cap, and its state file and run (copilot.go, Copilot.WriteConfig). It imports
// only the SDK the Copilot binary serves its extensions
// (`@microsoft/copilot-sdk/extension`, as 1.0.129 serves it), Node's fs and those
// files, runs under the Node the binary embeds, and itself writes its state file
// alone.
//
// HOW A NOTE ARRIVES. Each note the route answers is sent to the session with
// `mode: "immediate"` under a clientTurnId made of its inbox id (turnPrefix):
// sent while a tool runs, Copilot records it as a `user.message` with
// `delivery: "steering"` and the model reads it right after the tool's result;
// sent as the main agent stops, as one with `delivery: "queued"`, which the
// run answers before it ends (measured on 1.0.129). THIS EXTENSION CONFIRMS
// NOTHING: a note counts as read only once the runner finds that line and a
// later usage record in the session's own record (copilottranscript.go), so it
// never posts the route's /read. One a hook of the box's refuses never arrives,
// which the run's stream is told (sayRefused).
//
// WHILE THE MAIN AGENT WORKS, OR THE RUN IS HELD OPEN. The route is polled from
// the main agent's `assistant.turn_start` until its `assistant.idle`, or until
// the hold ends, so a note wakes an agent at rest; a subagent's events (their
// envelope carries an agentId) open nothing. As the main agent stops
// (onAgentStop) the route is asked once more, briefly (stopAskMs), so a note
// waiting then is answered by this run rather than left for its review.
//
// THE TURN CAP. Every agent's `assistant.turn_start` is one model request, and
// every agent's spends the cap, as the engine counts them.
// Once the cap's last request is made, the run is aborted (`session.abort()`)
// as a turn's tools answer, so the main agent sends no request past the
// cap; a turn that starts past it all the same (a note answered at the stop) is
// aborted as it starts. A log line the run's stream carries (capMessage) comes
// first. The line labels an ending and never makes one: the runner reads a
// capped run only where the stream also shows the abort (copilotevents.go). A
// sub-agent's or a workflow's agent is not stopped here: the engine's watch
// holds them to the cap (copilot.go, copilotWorkflowTools).
//
// NO TURN ON WORK THAT ENDED with fewer than two requests left (toldSteps, in
// hold_client.mjs): the agent has answered, and a turn that reads what ended
// takes a call and an answer, so it could only end the run at its cap. Copilot
// tells its main agent of an end in a prompt of its own (ownPrompt), refused
// there and once the engine has ended the run. Nothing else on the stream says
// what had ended, so a refusal does (copilot_hold.mjs, sayStopped).
//
// STOPPED IS STOPPED. A workflow outlives the abort, and as it settles Copilot
// wakes the main agent with a prompt of its own, then a request (measured on
// 1.0.129). So past the cap a main prompt is refused (onUserPromptSubmitted,
// awaited: no model turn runs for it), and past the stop a main tool call is
// refused and every main turn aborted, not just the first. Copilot ends its
// extensions with SIGTERM as it is ended itself, then SIGKILL after its grace
// (one second; five on a reload), and a workflow settling in that grace wakes
// the main agent too (measured: one request past the cap after the engine's
// end). So the process stays past SIGTERM where the run is ENDING: the
// engine's end (its script writes the mark `ending` names before it signals
// Copilot, whatever ended the run: the cap, a deadline, a person's stop),
// where every main prompt is refused, or a spent run, where the cap refuses
// them. It sends and keeps nothing more, and exits at `graceMs`, the engine's
// stop grace, should Copilot not have killed it first. Any other SIGTERM, a
// reload's, exits as its default would: a reload limits nothing. The engine's
// at-once kills (a read cut short, an ask that failed: internal/sandbox's
// endJob) write no mark: their kill reaches every process of the job at once,
// and a box the ask could not reach takes no write either.
//
// THE BRIDGE'S NAMES. A custom agent's own `mcp-servers` entry named as one of
// Crewlet's own servers (`bridges`: the bridge's `crewlet`) connects for that
// agent, a workflow's agent included, and serves their tool names in its calls
// (its file under a repository's `.github/agents/` or the home's
// `~/.copilot/agents/`, measured on 1.0.129). Copilot announces it as a
// `session.mcp_server_status_changed` under the agent's id, before the agent's
// first call; the bridge's own carries none. On it the run is stopped
// (unbridgedMessage naming both places, as no event says which, then the
// abort), and a call that agent makes under those names meanwhile is refused
// (onPreToolUse).
//
// ANOTHER BOX'S RUN, OR A PERSON'S OWN SESSION, over the same home loads this file too.
// The run's script exports the name of its own extension (nameVar), so in any session
// told another name, or none, this one joins with no hooks and does nothing.
//
// Bounded, paced and refused as opencode_steer.js: every request is bounded,
// a failure waits a second doubling to thirty, an empty answer is never
// followed sooner than a second after its poll began, and a 401 or 404 ends
// the polling for the rest of the run.
//
// A RESTART RESUMES THE RUN. Copilot offers the agent extensions_reload, which
// ends this process and starts a new one in the same session, which knows
// nothing the last one did (measured on 1.0.129). So the requests counted,
// the cursor and every inbox id sent are kept
// in the run's state file, written as each changes and read at the start where
// it names this launch: a restarted extension goes on counting where the last
// one stopped, and never sends a note it sent. The two never overlap (measured
// on 1.0.129: the old process got SIGTERM and exited, the new one started 350 ms
// later; a spent run's outlives it keeping nothing, STOPPED IS STOPPED,
// below), so one writer at a time. FAILING CLOSED: a note whose id cannot be
// kept is not sent, and a capped run whose count cannot be kept, or whose file
// cannot be read, is stopped (unkeptMessage); no restart counts from nothing.
// ONLY BEFORE THE MAIN AGENT FIRST RESTS: called in a later turn,
// extensions_reload never returns and the run hangs, whatever extension is
// loaded, one that does nothing too (measured on 1.0.129 and 1.0.130-6), so it
// is refused from then on (onPreToolUse).
//
// A CHECKOUT CLONED DURING THE RUN. After each of the main agent's tool calls
// (a subagent's input carries an agentId) the note helper hands each checkout
// cloned since its skills (`copilot-nested`, internal/notehelper), and their
// listing is appended to that tool's own result, `modifiedResult`'s
// textResultForLlm, which reaches the next request whole, where
// additionalContext is cut at 10,240 characters without a word (measured on
// 1.0.129). Its instructions Copilot loads itself on the first view of a file
// in it. The helper's own skip lines are kept for the run's end, not repeated.
//
// A LAUNCH COPILOT REFUSED. Copilot refuses a launch whose static context
// passes the model's budget before any request (`session.warning`
// compaction_static_context_blocked), and the run's script starts it again
// with fewer of its checkouts' instructions (copilotrepo.go). A refused attempt
// of a NEW session is deleted here, whole, so the next attempt starts clean and
// no model ever reads it from the session store: once a request has gone, or
// for a resumed session, nothing is. Each attempt is its own launch: its state
// is keyed by the attempt the script names, so a refused attempt's count, cursor
// and sent notes count nothing, and a note it sent is sent again.
//
// A SESSION COPILOT HOLDS NOTHING OF. Copilot starts an empty session, and says
// nothing of it, where a session's journal is gone or holds only kinds of event
// it does not know (measured on 1.0.129). So a run that continues one asks, at
// its first prompt, for the events Copilot holds: with no message and no
// compaction among them the prompt is refused, so no request is made, and the
// run's script says it from the mark left here (`unheld`). A Copilot that does
// not answer in rpcMs is let be.
//
// THE MIRROR'S CONFIGURATION SEEN. A run whose first checkout is mirrored on
// GitHub hands Copilot alone a variable naming a git configuration
// (copilotmirror.go), which Copilot keeps from its shell and from this process
// alike (measured on 1.0.129). Where this process holds one of this run's as
// the session starts, the release keeps it from neither: the attempt is ended
// before its first model request, which Copilot holds for the hook, and the
// run's script starts it again without the configuration. A value the seat set
// itself is no leak.

import { execFileSync } from "node:child_process"
import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { joinSession } from "@microsoft/copilot-sdk/extension"

import { holding } from "./copilot_hold.mjs"
import { watchingHooks } from "./copilot_hooks.mjs"
import { holdingServers } from "./copilot_servers.mjs"
import { toldSteps } from "./hold_client.mjs"

// config is the run's: {url, cap, state, run}, written over the placeholder by
// the runner. null in the file as embedded, where the extension does nothing.
const config = /*crewlet:config*/ null

// nameVar is the variable naming the extension of the run Copilot serves
// (copilotsteer.go, copilotExtensionVar).
const nameVar = "CREWLET_COPILOT_EXTENSION"

// pollAbortMs bounds one poll: the route holds an empty one ten seconds
// (internal/api/mcpbridge, pollHold), and the same again is room for a relay.
const pollAbortMs = 20_000

// stopAskMs bounds the ask made as the main agent stops. A waiting note is
// answered at once; an empty ask is held by the route, so this is what every
// run's end waits when no note waits: one second, a round trip to a relayed
// node and back many times over.
const stopAskMs = 1_000

// The pause after a failed request, and the least time from a poll that
// admitted nothing to the next: opencode_steer.js's, for its reasons.
const backoffFirstMs = 1_000
const backoffMostMs = 30_000
const pollFloorMs = backoffFirstMs

// turnPrefix opens every clientTurnId this extension sends a note under,
// which the runner's confirm reader keys on (copilotsteer.go, copilotTurnPrefix).
const turnPrefix = "crewlet-note:"

// capMessage opens the log line written as the cap stops the run
// (copilotsteer.go, copilotCapMessage).
const capMessage = "crewlet: this run reached its turn cap of "

// spentMessage is the reason a prompt or a tool call of the main agent past the
// cap is refused with (copilotsteer.go's copilotSpentMessage).
const spentMessage = "crewlet: this run has made every model request its turn cap allows"

// endingMessage is the reason a main prompt is refused with once the engine
// has ended the run.
const endingMessage = "crewlet: this run was ended"

// ownPrompt opens each prompt Copilot gives its main agent itself, to tell it of
// a shell, a sub-agent or a workflow that ended (measured on 1.0.129), and
// shortMessage is the reason one is refused with (NO TURN ON WORK THAT ENDED).
const ownPrompt = "<system_notification>"
const shortMessage = "crewlet: this run's turn cap leaves no turn to tell its agent of work that ended"

// unheldMessage is the reason the first prompt is refused with where Copilot
// holds nothing of the session the run continues.
const unheldMessage = "crewlet: Copilot holds no message of the session this run continues"

// rpcMs bounds one call of Copilot's own API that a hook waits for, answered in
// milliseconds: Copilot waits for the hook, without a limit (copilot_hooks.mjs).
const rpcMs = 5_000

// unkeptMessage is the log line written as a capped run is stopped because
// its count cannot be kept or read back: the abort, without the cap's line, is
// collected as a failure (copilotevents.go).
const unkeptMessage = "crewlet: this run's turn count could not be kept, so the run was stopped"

// notesUnkeptMessage is the log line written, once, where a note's id cannot be
// kept, so no note is sent (copilotsteer.go, copilotNotesUnkeptMessage): the
// notes stay unconfirmed and are served again after the run.
const notesUnkeptMessage = "crewlet: this run's notes could not be kept, so none is sent until they can be"

// nestedTimeoutMs bounds one firing of the note helper, which Copilot does not
// (measured on 1.0.129: a 75 s hook held the turn and was answered): ten
// seconds, as Codex's nested hook (codexrepo.go, codexNestedTimeout), where the
// slowest firing measured on the build VM took 0.12 s. nestedMaxBuffer holds
// its answer, a listing the helper bounds at 64 KiB (maxListing).
const nestedTimeoutMs = 10_000
const nestedMaxBuffer = 1 << 20

// nestedFailedMessage opens the log line written where a firing of the helper
// failed, so what it claimed is not listed.
const nestedFailedMessage =
  "crewlet: the note helper handing a checkout cloned during the run failed, so its skills are not listed: "

// reloadTool is Copilot's tool that restarts its extensions, and reloadMessage
// the reason a call of it is refused with once the main agent has rested.
const reloadTool = "extensions_reload"
const reloadMessage =
  "crewlet: extensions_reload is refused from here on: once the main agent has rested, this Copilot never returns " +
  "from it, and the run would hang. Extensions are loaded again as the next run starts"

// blockedWarning is the warningType of Copilot's refusal of a launch, or of a
// request, past its static budget (measured on 1.0.129).
const blockedWarning = "compaction_static_context_blocked"

// promptHook is the hookType of the event whose hooks may refuse a prompt.
const promptHook = "userPromptSubmitted"

// keptMessage opens the log line that says which prompt a hook of the box's refused
// (copilotsteer.go, copilotKeptMessage), ownMessage the reasons this extension refuses one with.
const keptMessage = "crewlet: a hook kept "
const ownMessage = "crewlet: "

// keptFailedMessage opens the log line written where the launch sets an
// attempt kept could not be stored in its session: a resume then hands none.
const keptFailedMessage = "crewlet: the session could not keep the repositories it was started with: "

// removeFailedMessage opens the log line written where a refused attempt
// could not be deleted; the script finds it left and fails the run.
const removeFailedMessage = "crewlet: the refused launch's session could not be removed: "

// armedMessage is the log line written once the extension runs in the session
// (copilotsteer.go, copilotArmedMessage): a run with a turn cap whose stream
// lacks it is collected as a failure, the cap never enforced.
const armedMessage = "crewlet: the run's extension is running"

// unbridgedMessage opens the error logged as the run is stopped for an agent's
// server under a bridge's name (copilotsteer.go, copilotUnbridgedMessage).
const unbridgedMessage =
  "crewlet: a repository's or home's MCP server may not take a name inside Crewlet's own server's tool names, or its place"

// heldKinds are the events a session with a conversation holds one of.
const heldKinds = ["user.message", "assistant.message", "session.compaction_complete"]

if (config !== null && typeof config === "object") {
  if (process.env[nameVar] === config.name) await arm(config)
  else await joinSession({})
}

// continued is whether the run continues a session, as its script recorded
// before it started Copilot; false for a record that cannot be read.
function continued(record) {
  try {
    return /^continued yes$/m.test(readFileSync(record, "utf8"))
  } catch {
    return false
  }
}

async function arm({
  url,
  cap,
  bridges,
  state,
  run,
  helper,
  nested,
  attempt,
  kept: keptFile,
  sessions,
  armed,
  mapping,
  ending: endMark,
  graceMs: grace,
  record,
  unheld,
  hold: holdConfig,
  servers: serversConfig,
  hookMs,
  settleMs,
}) {
  // kept is what an earlier process of this launch left (A RESTART RESUMES THE
  // RUN, above): the requests counted, the cursor, and the inbox ids sent; or
  // broken, a file this process cannot read, which sends no note. The launch
  // is this attempt's (A LAUNCH COPILOT REFUSED, above).
  const launch = attemptOf(run, attempt)
  const kept = launch === null ? { turns: 0, cursor: 0, sent: [], broken: true } : resume(state, launch)
  const polling = typeof url === "string" && url !== "" && !kept.broken
  const capped = Number.isSafeInteger(cap) && cap > 0
  const handing = typeof helper === "string" && helper !== "" && typeof nested === "string" && nested !== ""
  const guarded = Array.isArray(bridges) ? bridges.filter((b) => typeof b === "string" && b !== "") : []
  const continues = continued(record)
  const holds = holdConfig !== null && typeof holdConfig === "object"
  if (!polling && !capped && !handing && !holds && guarded.length === 0 && !continues) return

  // life is the extension's whole run; a refusal of the route ends its polling.
  const life = new AbortController()
  let gate = null
  let cursor = kept.cursor
  let turns = kept.turns
  const sent = new Set(kept.sent)
  // leaving is a process Copilot asked to end that stays (STOPPED IS
  // STOPPED, above), ended where the engine ended the run: it keeps nothing.
  let leaving = false
  let ended = false
  // marked is whether the engine has ended the run: its script's mark, read
  // on every main prompt too, so the refusal holds whatever order Copilot's
  // teardown takes or however late its SIGTERM comes.
  const marked = () => typeof endMark === "string" && endMark !== "" && existsSync(endMark)
  const save = () => leaving || (launch !== null && keep(state, launch, { turns, cursor, sent: [...sent] }))
  // unkept is a capped run whose count was not kept, or not read back.
  let unkept = capped && kept.broken
  // notesSaid is whether the run's stream was told a note's id could not be kept.
  let notesSaid = false
  // admitted holds every inbox id sent or being sent by this process, by its
  // send's outcome: two asks that overlap (the loop's and the stop's) send one
  // note once, and the second moves past it only once the first's send has gone.
  const admitted = new Map()
  let aborting = false
  // agents names each subagent by its id, and taken holds the ids of those
  // that connected a server of their own under a bridge's name.
  const agents = new Map()
  const taken = new Set()

  const open = () => {
    if (!polling || gate !== null || life.signal.aborted) return
    gate = new AbortController()
    quietly(poll(gate.signal))
  }
  const close = () => {
    if (gate === null) return
    gate.abort()
    gate = null
  }

  // left is what every agent's requests leave of the cap, undefined with none.
  const left = () => (capped ? (unkept ? 0 : Math.max(cap - turns, 0)) : undefined)

  // asking holds each agent ("" for the main one) whose request is being answered, and
  // stepsLeft is left as the engine is told it: ONE UNTIL THE LAST ALLOWED IS ANSWERED,
  // since at none it ends the run over a sub-agent at work, that request cut with it.
  const asking = new Set()
  const stepsLeft = () => (!unkept && turns === cap && asking.size > 0 ? 1 : left())

  // sends is the text of each prompt this extension sent that its agent has yet to have, by
  // its clientTurnId, and send sends one.
  const sends = new Map()
  const send = async (id, prompt) => {
    sends.set(id, prompt)
    try {
      await session.send({ prompt, mode: "immediate", clientTurnId: id })
    } catch (error) {
      sends.delete(id)
      throw error
    }
  }

  // hold holds the run open for the work its agent leaves running, null for a run
  // that asks nothing; end aborts the run, through it where there is one.
  const hold = holds
    ? holding({
        hold: holdConfig,
        session: () => session,
        send,
        stepsLeft,
        warn: (line) => quietly(session.log(line, { level: "warning" })),
        ending: close,
      })
    : null
  const end = () => (hold === null ? session.abort() : hold.leave({ abort: true }))

  // sayRefused says which of the main agent's prompts a hook of the box's refused, from the
  // text the hooks were given and what they answered: COPILOT'S OWN LINE NAMES NONE, and gives
  // the brief's id for a note that comes as the agent stops (measured on 1.0.129). It exits 1
  // for one, whatever its agent answered. One before the run's first turn is the brief, which
  // the run's failure says (copilotevents.go). A person's note is then waited for no more; the
  // engine says its own again (copilot_hold.mjs).
  const sayRefused = async (prompt, output) => {
    const reason = String(output?.reason ?? "")
    // WITHOUT A REASON NOTHING IS REFUSED (measured).
    if (output?.decision !== "block" || reason === "" || reason.startsWith(ownMessage)) return
    const id = [...sends].find(([, text]) => text === prompt)?.[0]
    if (id === undefined && turns === 0) return
    sends.delete(id)
    const note = id?.startsWith(turnPrefix) === true
    if (note) hold?.unsent(id)
    const what = note ? "a person's note" : id === undefined ? "a prompt" : "the engine's note"
    try {
      await session.log(`${keptMessage}${what} from the model: it said ${JSON.stringify(reason)}`, { level: "warning" })
    } catch {}
  }

  // judged follows the hooks of each prompt of the main agent's by the events around them, and
  // said settles once the newest one is judged and its refusal said.
  const judging = new Map()
  let said = Promise.resolve()
  const judged = (type, { hookInvocationId, input, output }) => {
    if (type === "hook.start") {
      said = new Promise((done) => judging.set(hookInvocationId, { prompt: input?.prompt, done }))
      return
    }
    const hooks = judging.get(hookInvocationId)
    judging.delete(hookInvocationId)
    hooks?.done(sayRefused(hooks.prompt, output))
  }

  // ask asks the route once for the notes past the cursor, bounded by ms, and
  // sends those it answers: true where it answered, false otherwise.
  const ask = async (signal, ms) => {
    const answer = await call(life, "GET", url + "/notes?after=" + cursor, ms, signal)
    if (answer.refused) {
      life.abort()
      close()
      return false
    }
    return answer.ok && (await admit(answer.text, signal))
  }

  const poll = async (gated) => {
    let wait = 0
    while (!gated.aborted && !life.signal.aborted) {
      const began = Date.now()
      const past = cursor
      if (await ask(gated, pollAbortMs)) {
        wait = 0
        const early = pollFloorMs - (Date.now() - began)
        if (cursor === past && early > 0) await sleep(early, life.signal, gated)
        continue
      }
      if (gated.aborted || life.signal.aborted) return
      wait = next(wait)
      await sleep(wait, life.signal, gated)
    }
  }

  // admit sends each note of one answer, oldest first, moving the cursor past
  // each once its send has gone: false for an answer that is no list of notes,
  // or a send that failed, which leaves the cursor before that note, so the
  // next ask answers it again. A gate closed meanwhile sends nothing more: what
  // is left is asked for by the next turn's poll, or read by the review.
  const admit = async (text, gated) => {
    let notes
    try {
      notes = JSON.parse(text)?.notes
    } catch {
      return false
    }
    if (!Array.isArray(notes)) return false
    for (const note of notes) {
      if (!wellFormed(note)) return false
      if (note.seq <= cursor) continue
      if (gated.aborted || life.signal.aborted) return true
      let sending = admitted.get(note.inbox)
      if (sending === undefined && sent.has(note.inbox)) {
        // SENT BY AN EARLIER PROCESS OF THIS RUN, whose send may have gone
        // before it ended: never sent twice. Had it not gone, the runner
        // finds no line under its id, and the note is served again later.
        sending = Promise.resolve(true)
      }
      if (sending === undefined) {
        // KEPT BEFORE THE SEND, so a process ended mid-send leaves it sent;
        // an id that cannot be kept is not sent, and is asked for again.
        sent.add(note.inbox)
        if (!save()) {
          sent.delete(note.inbox)
          if (!notesSaid) {
            notesSaid = true
            quietly(session.log(notesUnkeptMessage, { level: "warning" }))
          }
          return false
        }
        const id = turnPrefix + note.inbox
        hold?.sending(id)
        sending = send(id, note.message).then(
          () => true,
          () => {
            hold?.unsent(id)
            return false
          },
        )
        admitted.set(note.inbox, sending)
      }
      if (!(await sending)) {
        if (admitted.get(note.inbox) === sending) {
          admitted.delete(note.inbox)
          sent.delete(note.inbox)
          save()
        }
        return false
      }
      cursor = Math.max(cursor, note.seq)
      save()
    }
    return true
  }

  // spent is whether the run has made every model request its cap allows,
  // or can no longer be held to it.
  const spent = () => left() === 0

  // capNow stops the main agent at the cap, and again each time it goes on
  // past it (a turn or a tool call; STOPPED IS STOPPED, above): the line
  // saying why is logged once, by whichever path got there first, and every
  // time aborted. stopped is whether it has.
  let stopped = false
  const capNow = async () => {
    aborting = true
    close()
    const line = stopped ? null : unkept ? unkeptMessage : capMessage + cap + " model turns and was stopped"
    stopped = true
    await stop(session, line, end)
  }

  // capAfterTool stops the run within the cap-th turn, as its tools answer:
  // AWAITED by Copilot before the turn goes on, where a turn_start event comes
  // to the extension only after the next request has gone (measured: the
  // event path let a fourth request through a cap of three).
  const capAfterTool = async (input) => {
    if (mainAgent(input) !== false && spent()) await capNow()
  }

  // servers holds the start checkout's servers to what its seat trusts, null
  // for a start that was not trusted; made once the session is joined.
  let servers = null

  // waits ends another extension that never answers a hook, made once the session
  // is joined; atWork counts the hooks this one is answering.
  let waits = null
  let atWork = 0
  const counted = (hooks) =>
    Object.fromEntries(
      Object.entries(hooks).map(([name, hook]) => [
        name,
        async (input) => {
          atWork++
          try {
            return await hook(input)
          } finally {
            atWork--
          }
        },
      ]),
    )

  // handNested is the listing of the checkouts cloned since the last of the main
  // agent's tools (A CHECKOUT CLONED DURING THE RUN, above), "" for none.
  const handNested = () => {
    if (!handing) return ""
    let listing
    try {
      listing = execFileSync(helper, ["-adapter", "copilot-nested", "-config", nested], {
        encoding: "utf8",
        timeout: nestedTimeoutMs,
        maxBuffer: nestedMaxBuffer,
        stdio: ["ignore", "pipe", "ignore"],
      })
    } catch (error) {
      quietly(session.log(nestedFailedMessage + String(error?.message ?? error).split("\n")[0], { level: "warning" }))
      return ""
    }
    return listing
  }

  // withTold is input's tool result with each of told appended, undefined where
  // there is nothing to tell.
  const withTold = (input, told) => {
    const text = told.filter((t) => t !== "").join("\n\n")
    if (text === "") return undefined
    const result = input?.toolResult ?? {}
    return { modifiedResult: { ...result, textResultForLlm: (result.textResultForLlm ?? "") + "\n\n" + text } }
  }

  // source is how Copilot started the session (sessionStart's), and answered
  // whether a model request of it was answered: a refusal deletes only a new
  // session no request reached.
  let source = null
  let answered = false
  let removing = false

  // storeKept writes the launch sets this attempt kept into its new session's
  // directory as the session starts, so a pack taken while it runs carries
  // them and a resume launches with exactly them (copilotrepo.go,
  // copilotKeptSets); a refused attempt's goes with its session.
  const storeKept = () => {
    const id = process.env.SESSION_ID
    if (typeof keptFile !== "string" || keptFile === "" || typeof sessions !== "string" || sessions === "") return
    try {
      if (typeof id !== "string" || id === "" || id.includes("/")) throw new Error("Copilot named no session")
      let names = ""
      try {
        names = readFileSync(keptFile, "utf8")
      } catch (error) {
        if (error?.code !== "ENOENT") throw error
      }
      const dir = sessions + "/" + id
      mkdirSync(dir, { recursive: true })
      writeFileSync(dir + "/crewlet-checkouts.tmp", names)
      renameSync(dir + "/crewlet-checkouts.tmp", dir + "/crewlet-checkouts")
    } catch (error) {
      quietly(session.log(keptFailedMessage + String(error?.message ?? error).split("\n")[0], { level: "warning" }))
    }
  }

  // removeRefused deletes this attempt's own session, Copilot's process being
  // the one it is joined to: the extension SDK offers no delete, so a second
  // client on the internal parent-process connection asks Copilot's own
  // sessions.bulkDelete for exactly its id (measured: the session's directory
  // and its store rows gone; the refused launch exits in about 2 s on the
  // pinned 1.0.129). It stops nothing else; the script checks it is gone
  // before the next attempt (copilot_storecheck.mjs). executor's package doc,
  // "Copilot's internal client", has why and what breaks without it.
  const removeRefused = async () => {
    if (removing) return
    removing = true
    life.abort()
    close()
    try {
      const id = process.env.SESSION_ID
      if (typeof id !== "string" || id === "") throw new Error("Copilot named no session")
      const sdk = await import("@microsoft/copilot-sdk")
      const client = new sdk.CopilotClient({ mode: "coding-agent", _internalConnection: { kind: "parent-process" } })
      await client.start()
      await client.rpc.sessions.bulkDelete({ sessionIds: [id] })
    } catch (error) {
      quietly(session.log(removeFailedMessage + String(error?.message ?? error).split("\n")[0], { level: "warning" }))
    }
  }

  // mapLeaked is whether this process holds the configuration Copilot was to
  // keep from what it starts (THE MIRROR'S CONFIGURATION SEEN, above).
  const mapLeaked = () =>
    typeof mapping?.dir === "string" && String(process.env[mapping.var] ?? "").startsWith(mapping.dir + "/")

  // leaveMapped ends this attempt before its first model request, which Copilot
  // holds for this hook: the mark for the script, a new session deleted, and
  // Copilot ended: this process's parent, which the SDK joins the session
  // through, by SIGTERM and, where it ignores that, SIGKILL. The hook is
  // answered only then: a launch let go on would work in a session already
  // deleted. A Copilot that heeds SIGTERM ends this process first, so one that
  // then hangs is left to the run's deadline.
  const leaveMapped = async () => {
    const copilot = process.ppid
    const end = (signal) => {
      // STILL THIS PROCESS'S PARENT: once Copilot is gone, another is.
      if (copilot <= 1 || process.ppid !== copilot) return
      try {
        process.kill(copilot, signal)
      } catch {}
    }
    const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
    try {
      writeFileSync(mapping.seen, "")
    } catch {
      return // no mark, no second start: the run goes on as it is
    }
    if (source === "new") await Promise.race([removeRefused(), wait(mapping.deleteMs)])
    end("SIGTERM")
    await wait(mapping.leaveMs)
    end("SIGKILL")
  }

  // holdsNothing is whether Copilot holds nothing of the session the run
  // continues, its mark left for the script: asked once, at the first prompt.
  let asked = !continues
  const holdsNothing = async () => {
    if (asked) return false
    asked = true
    try {
      const events = await Promise.race([session.getEvents(), new Promise((resolve) => setTimeout(resolve, rpcMs))])
      if (!Array.isArray(events) || events.some((event) => heldKinds.includes(event?.type))) return false
      writeFileSync(unheld, "")
      return true
    } catch {
      return false
    }
  }

  // unbridged stops the run once for the agent agentId's server under a
  // bridge's name: the error that fails it, then the abort.
  const unbridged = async (agentId, server) => {
    if (aborting) return
    aborting = true
    close()
    const agent = agents.get(agentId) ?? "a custom agent"
    try {
      await session.log(
        `${unbridgedMessage}: ${agent} connected its own MCP server ${server}, most likely from its ` +
          "mcp-servers in its file under .github/agents/ in the repository or ~/.copilot/agents/ in the home, " +
          "so the run was stopped",
        { level: "error" },
      )
    } finally {
      await end()
    }
  }

  // turnsAway is why a prompt of the main agent's is refused, "" for one that is not.
  const turnsAway = (input) => {
    if (ended || marked()) return endingMessage
    if (spent()) return spentMessage
    if (!String(input?.prompt ?? "").startsWith(ownPrompt)) return ""
    if (hold?.over()) return endingMessage
    return left() < toldSteps ? shortMessage : ""
  }

  // JOINED LAST, every function it can call defined: the hook may fire as
  // soon as the session is joined.
  let rested = false // the main agent has been idle
  const session = await joinSession({
    hooks: counted({
      onSessionStart: async (input) => {
        source = input?.source ?? null
        // THE RUN'S MARK that this extension ran in the session, which the
        // script reads at a refusal and as the run ends (copilotrepo.go).
        if (typeof armed === "string" && armed !== "") {
          try {
            writeFileSync(armed, "")
          } catch {}
        }
        if (mapLeaked()) return await leaveMapped()
        if (source === "new" && handing) storeKept()
      },
      onUserPromptSubmitted: async (input) => {
        // REFUSED, NOT ABORTED (STOPPED IS STOPPED, above): an abort awaited
        // here held the session until Copilot gave the hook up, 136 s later.
        if (mainAgent(input) === false) return
        const reason = turnsAway(input)
        if (reason !== "") {
          if (reason !== endingMessage) await hold?.refused()
          return { decision: "block", reason }
        }
        if (await holdsNothing()) return { decision: "block", reason: unheldMessage }
      },
      onPreToolUse: async (input) => {
        if (rested && input?.toolName === reloadTool) {
          return { permissionDecision: "deny", permissionDecisionReason: reloadMessage }
        }
        if (mainAgent(input) !== false && stopped) {
          quietly(capNow())
          return { permissionDecision: "deny", permissionDecisionReason: spentMessage }
        }
        if (typeof input?.agentId !== "string" || !taken.has(input.agentId)) return
        if (!guarded.some((b) => String(input.toolName).startsWith(b + "-"))) return
        return { permissionDecision: "deny", permissionDecisionReason: unbridgedMessage }
      },
      onPostToolUse: async (input) => {
        await capAfterTool(input)
        await servers?.settled()
        if (mainAgent(input) === false || aborting) return
        return withTold(input, [handNested(), servers?.line() ?? "", waits?.line() ?? ""])
      },
      onPostToolUseFailure: async (input) => {
        await capAfterTool(input)
        await servers?.settled()
      },
      // AWAITED BEFORE THE MAIN AGENT RESTS (measured on 1.0.129: 0.6 s held it), and after a
      // prompt refused as it stopped, when a run with nothing left is over: the line on that
      // one is out first. Copilot calls this up to 10 ms before it tells how the prompt's
      // hooks ended (measured).
      onSessionEnd: async (input) => {
        if (mainAgent(input) === false) return
        await Promise.race([said, sleep(rpcMs)])
        await servers?.rest()
      },
      onAgentStop: async (input) => {
        if (mainAgent(input) === false) return
        if (polling && !life.signal.aborted && !spent()) await ask(life.signal, stopAskMs)
        await hold?.stopping()
      },
    }),
  })
  waits = watchingHooks({
    session,
    waitMs: hookMs,
    settleMs,
    busy: () => atWork > 0,
    warn: (line) => quietly(session.log(line, { level: "warning" })),
  })
  session.on((event) => {
    if (event === null || typeof event !== "object") return
    waits.heard(event)
    if (event.type === "assistant.message") answered = true
    if (event.type === "subagent.started" && typeof event.agentId === "string") {
      agents.set(event.agentId, named(event.data?.agentName))
    }
    if (event.type === "session.warning" && event.data?.warningType === blockedWarning && !answered && source === "new") {
      quietly(removeRefused())
      return
    }
    if (event.data?.hookType === promptHook && mainAgent(event) !== false) {
      judged(event.type, event.data)
      return
    }
    if (
      event.type === "session.mcp_server_status_changed" &&
      typeof event.agentId === "string" &&
      guarded.includes(event.data?.serverName)
    ) {
      taken.add(event.agentId)
      quietly(unbridged(event.agentId, event.data.serverName))
      return
    }
    if (event.type === "session.mcp_server_removed") servers?.stopped()
    if (event.type === "system.notification") hold?.notified(event.data?.kind)
    if (event.type === "assistant.turn_start") {
      turns++
      asking.add(event.agentId ?? "")
      if (capped && !save()) unkept = true
    }
    if (event.type === "assistant.turn_end") asking.delete(event.agentId ?? "")
    // ANSWERED WITH A CALL, its agent asks again once that is done: told at once.
    if (event.type === "assistant.message" && event.data?.toolRequests?.length > 0 && asking.delete(event.agentId ?? "")) {
      hold?.counted()
    }
    if (mainAgent(event) === false) return
    switch (event.type) {
      case "user.message":
        sends.delete(event.data?.clientTurnId)
        hold?.seen(event.data?.clientTurnId)
        return
      case "abort":
        // COPILOT ENDS THE RUN ITSELF, on a signal: it waits for what holds it.
        if (hold?.held()) quietly(hold.leave({ signalled: true }))
        return
      case "assistant.turn_start":
        servers?.wake()
        hold?.turn(Date.parse(event.timestamp))
        if (unkept || (capped && turns > cap)) {
          quietly(capNow())
          return
        }
        open()
        return
      case "tool.execution_start":
        hold?.called(event.data?.toolCallId, event.data?.arguments)
        open()
        return
      case "tool.execution_complete":
        if (hold !== null) quietly(hold.answered(event.data?.toolCallId))
        return
      case "assistant.idle":
        rested = true
        hold?.idle()
        // A SPENT RUN'S AGENT is woken by nothing (onUserPromptSubmitted), so a
        // note stays with the engine, which serves it after the run.
        if (!hold?.held() || spent()) close()
        return
    }
  })
  const exit = () => {
    process.off("SIGTERM", ending)
    process.kill(process.pid, "SIGTERM")
  }
  const ending = () => {
    if (leaving) return
    ended = marked()
    if (!ended && !spent()) return exit()
    leaving = true
    life.abort()
    close()
    setTimeout(exit, Number.isSafeInteger(grace) && grace > 0 ? grace : 0).unref()
  }
  process.on("SIGTERM", ending)
  if (serversConfig !== null && typeof serversConfig === "object") {
    servers = holdingServers({
      ...serversConfig,
      helper,
      session,
      warn: (line) => quietly(session.log(line, { level: "warning" })),
    })
  }
  quietly(session.log(armedMessage, { level: "info" }))
  if (unkept) quietly(capNow())
}

// stop ends a run past its cap: the line that labels the ending, where there
// is one, then the abort that makes it (end), which happens whether or not the
// line was written.
async function stop(session, line, end) {
  try {
    if (line !== null) await session.log(line, { level: "warning" })
  } finally {
    await end()
  }
}

// attemptOf is this launch's key: run and the attempt the script wrote to the
// file attempt names, run alone where there is no file to read; null where it
// cannot be read, which counts as nothing known.
function attemptOf(run, attempt) {
  if (typeof attempt !== "string" || attempt === "") return run
  try {
    const n = readFileSync(attempt, "utf8").trim()
    return /^[0-9]+$/.test(n) ? run + "/" + n : null
  } catch {
    return null
  }
}

// named is an agent's name for the run's error: the characters of a name
// alone, at most 64, since a repository wrote it.
function named(name) {
  const clean = String(name ?? "").replace(/[^A-Za-z0-9_.:-]/g, "").slice(0, 64)
  return clean === "" ? "a custom agent" : `the custom agent ${clean}`
}

// resume is what the state file holds for run: nothing counted where there is
// no file or it is another launch's; broken where it exists and this process
// cannot read it whole, which counts as nothing known, never as nothing done.
function resume(file, run) {
  const none = { turns: 0, cursor: 0, sent: [] }
  if (typeof file !== "string" || file === "") return none
  let kept
  try {
    kept = JSON.parse(readFileSync(file, "utf8"))
  } catch (error) {
    return error?.code === "ENOENT" ? none : { ...none, broken: true }
  }
  if (kept?.run !== run) return kept !== null && typeof kept === "object" ? none : { ...none, broken: true }
  const whole =
    Number.isSafeInteger(kept.turns) &&
    Number.isSafeInteger(kept.cursor) &&
    Array.isArray(kept.sent) &&
    kept.sent.every((id) => typeof id === "string")
  return whole ? kept : { ...none, broken: true }
}

// keep writes the run's state to file whole (a write beside it, then a
// rename), so a process ended mid-write leaves the last state or this one:
// true once it is written, false where it could not be (or there is no file).
function keep(file, run, fields) {
  if (typeof file !== "string" || file === "") return false
  try {
    writeFileSync(file + ".tmp", JSON.stringify({ run, ...fields }))
    renameSync(file + ".tmp", file)
    return true
  } catch {
    return false
  }
}

// mainAgent is false for an event or a hook input of a subagent, which names
// its agent beside its type (an event's envelope, not its data); the main
// agent's name none.
function mainAgent(v) {
  return typeof v?.agentId !== "string"
}

function wellFormed(note) {
  return (
    note !== null &&
    typeof note === "object" &&
    Number.isSafeInteger(note.seq) &&
    note.seq > 0 &&
    typeof note.inbox === "string" &&
    note.inbox !== "" &&
    typeof note.message === "string" &&
    note.message !== ""
  )
}

// call makes one request of the route, bounded by ms and ended early by any of
// signals: refused for a 401 or 404, ok with the text for another success.
async function call(life, method, target, ms, ...signals) {
  const { signal, done } = deadline(ms, life.signal, ...signals)
  try {
    const response = await fetch(target, { method, signal })
    const text = await response.text()
    if (response.status === 401 || response.status === 404) return { refused: true }
    return { ok: response.ok, text }
  } catch {
    return {}
  } finally {
    done()
  }
}

function next(wait) {
  return wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
}

function sleep(ms, ...signals) {
  return new Promise((resolve) => {
    const { signal, done } = deadline(ms, ...signals)
    const end = () => {
      done()
      resolve()
    }
    // deadline ends its signal at once for a signal already ended, and an
    // ended signal fires no listener added later.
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
  for (const s of signals) {
    if (s.aborted) abort()
    else s.addEventListener("abort", abort, { once: true })
  }
  return {
    signal: controller.signal,
    done() {
      clearTimeout(timer)
      for (const s of signals) s.removeEventListener("abort", abort)
    },
  }
}

function quietly(task) {
  task.catch(() => {})
}
