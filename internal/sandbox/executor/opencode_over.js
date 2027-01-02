// crewlet.over — the plugin an OpenCode run's server loads to say when the run
// is over though a background shell still runs, for the run's script to end the
// client (opencodeover.go).
//
// THE WORD is a file, the `file` option: the id of the main session's last
// step, then, where a turn of the run's failed, the line the client prints only
// as it exits. It stands while no session works, each one that ended has been
// told to the session that began it, and a shell runs. OpenCode queues a
// subagent's end to its parent in the same publish and wakes it some 25 ms
// later, so an ended one counts as work until its parent's next step (2.3.2).
//
// WHERE THE RUN ASKS THE ENGINE (the `hold` option, its hold route) the word is
// the engine's `end` and nothing else: asked each time the main agent rests with
// a subagent or a shell still running, through the note helper's hold client
// (`helper`, its hold-stdio adapter, whose lines internal/notehelper's
// holdstdio.go gives). It then stands for good, its first line `STEP ended`,
// since what is left running is to be stopped.
//
// NO TURN ON WORK THAT ENDED with fewer than two requests left under the run's
// cap (toldSteps), or once the run is to end: its agent has answered, and a turn
// that reads what ended takes a call and an answer, so it could only end the run
// at its cap or put other words in the answer's place. OpenCode opens that turn
// itself, and holds each request until its "context" hook returns, which for this
// one is never (asked): the turn makes no request, counts as rest, and keeps the
// client waiting for good, so the word stands once nothing else works, its first
// line `STEP ended` (measured on 2.3.2 and 2.6.7).
//
// A REQUEST COUNTS AS IT IS MADE, every session's: opencode_count.js counts one at its
// step's end, which comes after its tools, and which is heard up to 20 ms after the
// hook of the session's next (measured on 2.3.2 and 2.6.7), so a subagent at its last
// would read as having one more. ONE IS TOLD AS LEFT UNTIL THE LAST ALLOWED IS
// ANSWERED: at none the engine ends the run over a subagent at work, that request
// cut with it.
//
// A SESSION BESIDE THE RUN'S (opencode_sessions.js) IS NO WORK OF THE RUN'S: no run waits
// for it, none tells the engine of it. Its requests count against the run's cap all the
// same, as opencode_count.js counts them, which counts none of a pass's: nothing of one is
// heard here.
//
// HOW EACH SHELL ENDED is a line of `file`.shells, for the run's script to add to
// the stream, which says of a command left running only that it was (2.3.2). So is
// each subagent whose end the main agent will not be told (unheard).

import { appendFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { boundedName, dated, holdThrough, toldSteps, turnOpenings, unheardClock } from "./hold_client.mjs"

// SEEN_IDS is opencode_count.js's window, for its reason: each instance's
// subscription hears an event, and a copy heard late would undo a later one.
const SEEN_IDS = 4096

// PROMPT_MS bounds the call that gives one.
const PROMPT_MS = 30_000

// wokenByWork reports whether a request of the main agent's is made only to tell it
// of work that ended: past its last answer stands nothing but OpenCode's own words
// on such work, each naming its source. EVERY MESSAGE OF THE SESSION HAS AN ID, the
// reminder OpenCode adds to a last step none, and one somebody wrote has no
// metadata, or what the plugin that wrote it gave it (words). A checkpoint has some
// and names no source: the messages it stands for are gone, so answered, off the
// session's events, says it (measured on 2.3.0, 2.3.2 and 2.6.7).
const wokenByWork = (messages, words, answered) => {
  let told = false
  for (const message of messages?.toReversed?.() ?? []) {
    if (message.role === "tool") return false
    if (typeof message.id !== "string") continue
    if (message.role === "assistant") return told && !message.content?.some?.((part) => part.type === "tool-call")
    if (message.role !== "user") continue
    if (message.metadata == null || words.has(message.id)) return false
    if (typeof message.metadata.source !== "string") return answered
    told = true
  }
  return false
}

const states = (globalThis[Symbol.for("crewlet.over")] ??= new Map())

const stateFor = (file, main, cap, counter, hold, prompt) => {
  let state = states.get(file)
  if (state) return state
  const seen = new Set()
  const parent = new Map()
  const working = new Set()
  const untold = new Set()
  const shells = new Map()
  // turns is the main session's, and startedIn when the one that started each
  // sub-agent's session opened.
  const turns = turnOpenings()
  const startedIn = new Map()
  const turnOf = (session) => (session === main ? turns.of(Date.now()) : startedIn.get(session))
  const titles = new Map()
  let step = "-"
  let failed = ""
  let begun = false
  let said = ""
  // answered is whether the main agent's last step was its answer and nothing
  // somebody wrote has reached it since, words the ids of all that anybody wrote, its
  // messages', and stopped whether its turn on work that ended is held (asked).
  const words = new Set()
  let answered = false
  let stopped = false
  // told is whether the engine told the run to end; given the number of each note
  // it said by the id the session was handed it under, note the one whose turn has
  // not ended, and heard the last whose turn has.
  let told = false
  const given = new Map()
  let note
  let heard = 0
  let tell = () => {}
  // deliver keeps a note in front of the agent in the record of tries.
  let deliver = () => {}
  const parentOf = (session) => parent.get(session) ?? main
  // asks is each session's requests: open, how many are being answered, the newest made
  // on a transcript whose last answer is last, and answered, how many have been.
  const asks = new Map()
  const asksOf = (session) => {
    if (!asks.has(session)) asks.set(session, { open: 0, answered: 0, last: undefined })
    return asks.get(session)
  }
  // closed ends a session's request being answered. One that came to nothing is so taken
  // back: no step's end counts it.
  const closed = (d) => {
    const own = asksOf(d.sessionID)
    if (own.open > 0) own.open--
    return own
  }
  // left is what the run's cap leaves past every request made, undefined with no cap,
  // none where nothing counts them; stepsLeft is what the engine is told of it.
  const left = () => {
    if (!(cap > 0)) return undefined
    const counted = counter()
    if (counted === undefined) return 0
    let made = counted.requests
    for (const [session, own] of asks) made += own.open + Math.max(0, own.answered - (counted.of.get(session) ?? 0))
    return cap - made
  }
  const stepsLeft = () => {
    const steps = left()
    if (steps === undefined) return undefined
    return steps === 0 && [...asks.values()].some((own) => own.open > 0) ? 1 : Math.max(0, steps)
  }
  const short = () => told || left() < toldSteps
  // owed is whether an ended sub-agent has yet to wake the one that began it: the
  // main agent only where that turn may still make its request.
  const owed = () => [...untold].some((id) => parentOf(id) !== main || !(stopped || (answered && short())))
  const busy = () => !begun || (working.has(main) && !stopped) || owed()
  const say = () => {
    const others = [...working].some((id) => id !== main)
    const over = hold ? told : !busy() && !others && (stopped || shells.size > 0)
    const word = !over ? "" : told && said !== "" ? said : step + (told || stopped ? " ended\n" : "\n") + failed
    if (word === said) return
    try {
      if (over) {
        writeFileSync(file + ".next", word)
        renameSync(file + ".next", file)
      } else rmSync(file, { force: true })
      said = word
    } catch (err) {
      // The run is held until the engine ends it, as it would be without this.
      process.stderr.write(`crewlet: the run's end could not be written to ${file}: ${err.message}\n`)
    }
  }
  // keep adds a line to those the run's script puts on the stream.
  const keep = (what, line) => {
    try {
      appendFileSync(file + ".shells", JSON.stringify(line) + "\n")
    } catch (err) {
      process.stderr.write(`crewlet: ${what} could not be written to ${file}.shells: ${err.message}\n`)
    }
  }
  // unheard names the main agent's sub-agents whose ends no turn will tell it.
  const named = new Set()
  const unheard = () => {
    for (const session of untold) {
      if (parentOf(session) !== main || named.has(session)) continue
      named.add(session)
      keep("a subagent nobody heard", { type: "crewlet.unheard", session })
    }
  }
  const ended = (session, error) => {
    working.delete(session)
    if (session === main && note?.delivered) {
      heard = note.said
      note = undefined
    }
    if (session !== main) {
      untold.add(session)
      if (stopped || told) unheard()
    } else if (error !== undefined && failed === "") {
      failed = JSON.stringify({ type: "error", timestamp: Date.now(), sessionID: main, error }) + "\n"
    }
  }
  // counted is what comes of a session's requests, every session's.
  const counted = {
    "session.execution.failed": closed,
    "session.execution.interrupted": closed,
    // STREAMED IS ITS ANSWER WHOLE, whatever tools it called still running.
    "session.step.streamed": (d) => {
      closed(d).answered++
    },
    // One that failed with no usage is never counted, its answer begun or not.
    "session.step.failed": (d) => {
      if (d.tokens !== undefined) return
      const own = asksOf(d.sessionID)
      if (own.open > 0) own.open--
      else own.answered--
    },
    "session.retry.scheduled": closed,
    // A COMPACTION STARTS BETWEEN A SESSION'S REQUESTS: one open was too long for its model.
    "session.compaction.started": closed,
  }
  // on is what the run's own sessions do. MEASURED on OpenCode 2.3.2, not inferred: a
  // sub-agent runs in a session of its own, created with its parent's id, and a shell's
  // info.metadata.sessionID is the session that ran it, the sub-agent's for its own
  // commands.
  const on = {
    "session.created": (d) => {
      parent.set(d.sessionID, d.parentID)
      titles.set(d.sessionID, d.title)
    },
    "session.execution.started": (d) => {
      // A SUB-AGENT'S WORK IS OF THE TURN THAT GAVE IT, each round of it anew.
      if (d.sessionID !== main) startedIn.set(d.sessionID, turnOf(parentOf(d.sessionID)))
      else if (!working.has(main)) turns.opened()
      if (d.sessionID === main) begun = true
      untold.delete(d.sessionID)
      working.add(d.sessionID)
    },
    "session.execution.succeeded": (d) => ended(d.sessionID),
    "session.execution.failed": (d) => ended(d.sessionID, d.error ?? { type: "unknown", message: "Session failed" }),
    "session.execution.interrupted": (d) => ended(d.sessionID, { type: "aborted", message: `Session interrupted: ${d.reason}` }),
    "session.step.started": (d) => {
      for (const child of untold) if (parentOf(child) === d.sessionID) untold.delete(child)
    },
    "session.step.ended": (d) => {
      if (d.sessionID !== main) return
      step = d.assistantMessageID
      answered = d.finish !== "tool-calls"
    },
    "session.inbox.enqueued": (d) => {
      if (d.sessionID === main && d.item?.type === "user") words.add(d.inboxID)
    },
    "session.inbox.delivered": (d) => {
      if (words.has(d.inboxID)) answered = false
      if (!given.has(d.inboxID)) return
      note = { said: given.get(d.inboxID), delivered: true }
      deliver(note.said)
    },
    "shell.created": (d) => {
      const owner = d.info?.metadata?.sessionID
      shells.set(d.info?.id, { command: d.info?.command, owner, opened: turnOf(owner) })
    },
    "shell.exited": (d) => {
      shells.delete(d.id)
      keep("how a shell ended", { type: "crewlet.shell", shell: d.id, status: d.status, exit: d.exit })
    },
    "shell.deleted": (d) => shells.delete(d.id),
  }
  if (hold) {
    const named = (id, kind, name, opened) => dated({ id: String(id), kind, name: boundedName(String(name ?? "")) }, opened)
    // A SHELL OF A SUBAGENT STILL AT WORK IS THAT SUBAGENT'S: each command it runs
    // is one (2.3.2), and listed they would have the main agent asked about each. One
    // left by a subagent that ended wakes it as it ends (measured on 2.3.2 and 2.6.7);
    // one OpenCode names no session for is taken for the main agent's.
    const work = () => [
      ...[...working].filter((id) => id !== main).map((id) => named(id, "subagent", titles.get(id), startedIn.get(id))),
      ...[...shells]
        .filter(([, shell]) => shell.owner === main || !working.has(shell.owner))
        .map(([id, shell]) => ({
          ...named(id, "shell", shell.command, shell.opened),
          ...(shell.owner && shell.owner !== main ? { wakes: true } : {}),
        })),
    ]
    let asked = false
    const resting = () => !busy() && note === undefined
    const report = () => {
      const left = work()
      if (!resting()) return asked ? { work: left, said: heard, working: true } : null
      if (left.length === 0) return null
      asked = true
      const steps = stepsLeft()
      return { work: left, said: heard, ...(steps === undefined ? {} : { steps_left: steps }) }
    }
    const { changed, delivered } = holdThrough({
      helper: hold.helper,
      url: hold.url,
      tries: hold.tries,
      report,
      // A REPEAT IS ADMITTED ONCE: OpenCode answers one under an id it holds with
      // the first (2.3.2), so a note said again is never put to the agent twice.
      async say(text, number) {
        if (number <= heard) {
          changed()
          return true
        }
        // NOR WITH ITS STEPS SPENT SINCE by a sub-agent at work: reported anew.
        if (stopped || short()) return false
        const id = hold.notes + String(number).padStart(8, "0")
        given.set(id, number)
        const mine = { said: number, delivered: false }
        note = mine
        tell()
        const undelivered = () => {
          if (note !== mine) return false
          note = undefined
          tell()
          return true
        }
        // NOT GIVEN once it has gone the hold's unheardMs undelivered with the
        // main agent at rest: while the agent works, OpenCode's inbox holds the
        // note behind its turn, and the engine then says it again under its id.
        unheardClock({ unheardMs: hold.unheardMs, waiting: () => working.has(main), over: () => note !== mine, lost: undelivered })
        try {
          await Promise.race([prompt({ sessionID: main, id, text }), new Promise((done) => setTimeout(done, PROMPT_MS))])
        } catch {
          return !undelivered()
        }
        return true
      },
      end() {
        told = true
        say()
      },
    })
    deliver = delivered
    let last = ""
    tell = () => {
      if (stopped && resting() && work().length === 0) {
        // NOTHING IS LEFT TO ASK ABOUT, and its turn keeps the client waiting.
        told = true
        say()
        return
      }
      const now = resting() ? JSON.stringify([stepsLeft(), ...work().map((w) => w.id)]) : ""
      if (now === last) return
      last = now
      changed()
    }
  }
  state = {
    // hear takes an event of a session that is owner's, every one's but a session's
    // beside the run for the run's own, and none of a pass's.
    hear(event, owner) {
      if (owner === "pass") return
      const id = event?.id
      if (typeof id === "string" && id !== "") {
        if (seen.has(id)) return
        seen.add(id)
        if (seen.size > SEEN_IDS) seen.delete(seen.values().next().value)
      }
      const reads = (owner === "beside" ? [counted] : [counted, on]).filter((read) => Object.hasOwn(read, event?.type))
      if (reads.length === 0) return
      for (const read of reads) read[event.type](event.data ?? {})
      say()
      tell()
    },
    // asked comes before each request, which OpenCode makes once it returns. A
    // note that waits behind the turn held is given up: it can never be delivered.
    async asked(input) {
      const session = input?.sessionID
      if (session !== main && (await whose(input)) === "pass") return
      if (session !== main || !wokenByWork(input.messages, words, answered) || !short()) {
        const own = asksOf(session)
        const last = input?.messages?.findLast?.((message) => message.role === "assistant" && typeof message.id === "string")?.id
        // THE SAME ONE AGAIN where nothing answered it since: OpenCode trims what the
        // provider refused and asks anew, with no event of it (2.6.7, 2.7.0).
        if (own.open === 0 || own.last !== last) own.open++
        own.last = last
        // The main agent's turn says it is at work itself.
        if (session !== main) tell()
        return
      }
      stopped = true
      if (note?.delivered) heard = note.said
      note = undefined
      unheard()
      say()
      tell()
      await new Promise(() => {})
    },
  }
  states.set(file, state)
  return state
}

// whose is whose the session of an event's data is (opencode_sessions.js).
const whose = (data) => globalThis[Symbol.for("crewlet.whose")]?.(data?.sessionID ?? data?.info?.metadata?.sessionID)

export default {
  id: "crewlet.over",
  async setup(ctx) {
    const file = ctx?.options?.file
    const main = globalThis.process?.env?.CREWLET_RUN_SESSION ?? ""
    if (typeof file !== "string" || file === "" || main === "") return undefined
    const { hold: url, helper, tries, notes, count, cap, unheardMs } = ctx.options
    // counter is opencode_count.js's of this run, kept in this same process.
    const counter = () => globalThis[Symbol.for("crewlet.count")]?.get(count)
    const asks = typeof url === "string" && url !== "" ? { url, helper, tries, notes, unheardMs } : undefined
    const state = stateFor(file, main, cap, counter, asks, (note) => ctx.session.prompt(note))
    try {
      await ctx.session.hook("context", state.asked)
    } catch (err) {
      process.stderr.write(`crewlet: OpenCode runs no hook before a request, so work that ends may cost this run its answer: ${err.message}\n`)
    }
    // For the server's whole life, as opencode_count.js listens.
    const listen = async () => {
      let wait = 100
      for (;;) {
        try {
          for await (const event of ctx.event.subscribe({})) {
            wait = 100
            state.hear(event, await whose(event?.data))
          }
        } catch {
          // Said by what follows: the subscription is opened again.
        }
        await new Promise((resolve) => setTimeout(resolve, wait))
        wait = Math.min(wait * 2, 2000)
      }
    }
    listen()
    return undefined
  },
}
