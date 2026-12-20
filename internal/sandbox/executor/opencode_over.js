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

import { spawn } from "node:child_process"
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { createInterface } from "node:readline"

// SEEN_IDS is opencode_count.js's window, for its reason: each instance's
// subscription hears an event, and a copy heard late would undo a later one.
const SEEN_IDS = 4096

// UNHEARD_MS is how long a note given to the session may go undelivered before
// it counts as not given: the engine then says it again, under the same id.
const UNHEARD_MS = 60_000

// PROMPT_MS bounds the call that gives one.
const PROMPT_MS = 30_000

// NAME_CHARS bounds what a piece of work is named by in a report, which keeps
// a report within the line the helper reads (holdLineBytes) whatever command a
// shell runs. A name is cut at a word: one the cut runs through is left out
// whole, since the helper redacts what it is sent and a credential cut short
// is no longer recognised.
const NAME_CHARS = 400
const boundedName = (name) => {
  if (name.length <= NAME_CHARS) return name
  const cut = name.slice(0, NAME_CHARS + 1)
  return cut.slice(0, Math.max(cut.search(/\s\S*$/), 0)).trimEnd()
}

// HOLD_ENV is the variable the helper reads the hold route from, set in its
// environment alone: the route names the run's token.
const HOLD_ENV = "CREWLET_HOLD_URL"

// AGAIN_MS is the pause before a helper that exited with the run going on is
// started again, doubled to AGAIN_MOST_MS: a box that never starts one reports
// nothing, and the engine ends it as silent.
const AGAIN_MS = 1_000
const AGAIN_MOST_MS = 30_000

const states = (globalThis[Symbol.for("crewlet.over")] ??= new Map())

// holdThrough runs the helper's hold client for as long as the run goes on, and
// returns what to call when what is reported changes (changed) and when a note
// is in front of the main agent (delivered, its number), which the helper keeps
// at once. report is what to send, or null with nothing to ask; say hands a note
// to the session, false where it could not; end is told why once, and nothing
// is asked after.
const holdThrough = ({ helper, url, tries, report, say, end }) => {
  let child
  let sent
  let given = 0
  let over = false
  let again = AGAIN_MS
  // write sends to one helper: an answer goes to the helper that asked, never its
  // replacement, which asked nothing.
  const write = (to, line) => {
    try {
      to.stdin.write(JSON.stringify(line) + "\n")
    } catch {
      // The helper is gone: started again once it closes, which sends the report anew.
    }
  }
  const changed = () => {
    if (over || child === undefined) return
    const now = JSON.stringify(report())
    if (now === sent) return
    sent = now
    write(child, { report: JSON.parse(now) })
  }
  const start = () => {
    if (over) return
    // A helper just started has nothing to ask, as a null report says, so it is
    // sent the report only once there is one.
    sent = "null"
    const mine = spawn(helper, ["-adapter", "hold-stdio", "-hold-env", HOLD_ENV, "-tries", tries, "-tells"], {
      env: { ...process.env, [HOLD_ENV]: url },
      stdio: ["pipe", "pipe", "inherit"],
    })
    child = mine
    let gone = false
    const lost = (why) => {
      if (gone || over) return
      gone = true
      process.stderr.write(`crewlet: the note helper asking the engine how this run ends ${why}; started again\n`)
      setTimeout(start, again)
      again = Math.min(again * 2, AGAIN_MOST_MS)
    }
    mine.on("error", (err) => lost(`could not run: ${err.message}`))
    // On 'close', not 'exit': its output read to the end, so an `end` it said
    // before exiting is heard rather than raced by a replacement.
    mine.on("close", (code, signal) => lost(`exited (${signal ?? code})`))
    mine.stdin.on("error", () => {})
    // A HELPER STARTED AGAIN is told the newest note delivered, which one that
    // exited may not have kept.
    if (given > 0) write(mine, { delivered: given })
    createInterface({ input: mine.stdout }).on("line", async (line) => {
      let word
      try {
        word = JSON.parse(line)
      } catch {
        return
      }
      again = AGAIN_MS
      if (word?.do === "end") {
        over = true
        end(typeof word.why === "string" ? word.why : "")
      } else if (word?.do === "say") {
        write(mine, { given: (await say(word.say, word.said)) === true })
      }
    })
    changed()
  }
  start()
  const delivered = (number) => {
    if (number <= given) return
    given = number
    if (child !== undefined) write(child, { delivered: number })
  }
  return { changed, delivered }
}

const stateFor = (file, main, hold, prompt) => {
  let state = states.get(file)
  if (state) return state
  const seen = new Set()
  const parent = new Map()
  const working = new Set()
  const untold = new Set()
  const shells = new Map()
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
    "shell.created": (d) => shells.set(d.info?.id, { command: d.info?.command, owner: d.info?.metadata?.sessionID }),
    "shell.exited": (d) => shells.delete(d.id),
    "shell.deleted": (d) => shells.delete(d.id),
  }
  if (hold) {
    const named = (id, kind, name) => ({ id: String(id), kind, name: boundedName(String(name ?? "")) })
    // A SHELL OF A SUBAGENT STILL AT WORK IS THAT SUBAGENT'S: each command it runs
    // is one (2.3.2), and listed they would have the main agent asked about each.
    const work = () => [
      ...[...working].filter((id) => id !== main).map((id) => named(id, "subagent", titles.get(id))),
      ...[...shells]
        .filter(([, shell]) => shell.owner === main || !working.has(shell.owner))
        .map(([id, shell]) => named(id, "shell", shell.command)),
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
        setTimeout(undelivered, UNHEARD_MS)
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
    const { hold: url, helper, tries, notes, count, cap } = ctx.options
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
    const asks = typeof url === "string" && url !== "" ? { url, helper, tries, notes, stepsLeft } : undefined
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
