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
// HOW EACH SHELL ENDED is a line of `file`.shells, for the run's script to add to
// the stream, which says of a command left running only that it was (2.3.2).

import { appendFileSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { boundedName, dated, holdThrough, turnOpenings, unheardClock } from "./hold_client.mjs"

// SEEN_IDS is opencode_count.js's window, for its reason: each instance's
// subscription hears an event, and a copy heard late would undo a later one.
const SEEN_IDS = 4096

// PROMPT_MS bounds the call that gives one.
const PROMPT_MS = 30_000

const states = (globalThis[Symbol.for("crewlet.over")] ??= new Map())

const stateFor = (file, main, hold, prompt) => {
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
  const busy = () => !begun || working.has(main) || untold.size > 0
  const say = () => {
    const over = hold ? told : !busy() && working.size === 0 && shells.size > 0
    const word = !over ? "" : told && said !== "" ? said : step + (told ? " ended\n" : "\n") + failed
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
  const ended = (session, error) => {
    working.delete(session)
    if (session === main && note?.delivered) {
      heard = note.said
      note = undefined
    }
    if (session !== main) untold.add(session)
    else if (error !== undefined && failed === "") {
      failed = JSON.stringify({ type: "error", timestamp: Date.now(), sessionID: main, error }) + "\n"
    }
  }
  // MEASURED on OpenCode 2.3.2, not inferred: a sub-agent runs in a session of
  // its own, created with its parent's id, and a shell's info.metadata.sessionID
  // is the session that ran it, the sub-agent's for its own commands.
  const on = {
    "session.created": (d) => {
      parent.set(d.sessionID, d.parentID)
      titles.set(d.sessionID, d.title)
    },
    "session.execution.started": (d) => {
      // A SUB-AGENT'S WORK IS OF THE TURN THAT GAVE IT, each round of it anew.
      if (d.sessionID !== main) startedIn.set(d.sessionID, turnOf(parent.get(d.sessionID) ?? main))
      else if (!working.has(main)) turns.opened()
      if (d.sessionID === main) begun = true
      untold.delete(d.sessionID)
      working.add(d.sessionID)
    },
    "session.execution.succeeded": (d) => ended(d.sessionID),
    "session.execution.failed": (d) => ended(d.sessionID, d.error ?? { type: "unknown", message: "Session failed" }),
    "session.execution.interrupted": (d) => ended(d.sessionID, { type: "aborted", message: `Session interrupted: ${d.reason}` }),
    "session.step.started": (d) => {
      for (const child of untold) if ((parent.get(child) ?? main) === d.sessionID) untold.delete(child)
    },
    "session.step.ended": (d) => {
      if (d.sessionID === main) step = d.assistantMessageID
    },
    "session.inbox.delivered": (d) => {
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
      try {
        appendFileSync(file + ".shells", JSON.stringify({ type: "crewlet.shell", shell: d.id, status: d.status, exit: d.exit }) + "\n")
      } catch (err) {
        process.stderr.write(`crewlet: how a shell ended could not be written to ${file}.shells: ${err.message}\n`)
      }
    },
    "shell.deleted": (d) => shells.delete(d.id),
  }
  if (hold) {
    const named = (id, kind, name, opened) => dated({ id: String(id), kind, name: boundedName(String(name ?? "")) }, opened)
    // A SHELL OF A SUBAGENT STILL AT WORK IS THAT SUBAGENT'S: each command it runs
    // is one (2.3.2), and listed they would have the main agent asked about each.
    const work = () => [
      ...[...working].filter((id) => id !== main).map((id) => named(id, "subagent", titles.get(id), startedIn.get(id))),
      ...[...shells]
        .filter(([, shell]) => shell.owner === main || !working.has(shell.owner))
        .map(([id, shell]) => named(id, "shell", shell.command, shell.opened)),
    ]
    let asked = false
    const report = () => {
      const left = work()
      const resting = !busy() && note === undefined
      if (!resting) return asked ? { work: left, said: heard, working: true } : null
      if (left.length === 0) return null
      asked = true
      const stepsLeft = hold.stepsLeft()
      return { work: left, said: heard, ...(stepsLeft === undefined ? {} : { steps_left: stepsLeft }) }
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
    const key = () => (!busy() && note === undefined ? JSON.stringify(work().map((w) => w.id)) : "")
    let last = ""
    tell = () => {
      const now = key()
      if (now === last) return
      last = now
      changed()
    }
  }
  state = {
    hear(event) {
      const id = event?.id
      if (typeof id === "string" && id !== "") {
        if (seen.has(id)) return
        seen.add(id)
        if (seen.size > SEEN_IDS) seen.delete(seen.values().next().value)
      }
      const read = Object.hasOwn(on, event?.type) ? on[event.type] : undefined
      if (read === undefined) return
      read(event.data ?? {})
      say()
      tell()
    },
  }
  states.set(file, state)
  return state
}

export default {
  id: "crewlet.over",
  async setup(ctx) {
    const file = ctx?.options?.file
    const main = globalThis.process?.env?.CREWLET_RUN_SESSION ?? ""
    if (typeof file !== "string" || file === "" || main === "") return undefined
    const { hold: url, helper, tries, notes, count, cap, unheardMs } = ctx.options
    // stepsLeft is what is left under the run's cap, undefined with none, off the
    // count opencode_count.js keeps (its answered requests); none left where that
    // cannot be read.
    const stepsLeft = () => {
      if (!(cap > 0)) return undefined
      try {
        return Math.max(0, cap - JSON.parse(readFileSync(count, "utf8")).requests) || 0
      } catch {
        return 0
      }
    }
    const asks = typeof url === "string" && url !== "" ? { url, helper, tries, notes, stepsLeft, unheardMs } : undefined
    const state = stateFor(file, main, asks, (note) => ctx.session.prompt(note))
    // For the server's whole life, as opencode_count.js listens.
    const listen = async () => {
      let wait = 100
      for (;;) {
        try {
          for await (const event of ctx.event.subscribe({})) {
            wait = 100
            state.hear(event)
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
