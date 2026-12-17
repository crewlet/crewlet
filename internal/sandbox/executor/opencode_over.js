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

import { renameSync, rmSync, writeFileSync } from "node:fs"

// SEEN_IDS is opencode_count.js's window, for its reason: each instance's
// subscription hears an event, and a copy heard late would undo a later one.
const SEEN_IDS = 4096

const states = (globalThis[Symbol.for("crewlet.over")] ??= new Map())

const stateFor = (file, main) => {
  let state = states.get(file)
  if (state) return state
  const seen = new Set()
  const parent = new Map()
  const working = new Set()
  const untold = new Set()
  const shells = new Set()
  let step = "-"
  let failed = ""
  let begun = false
  let said = ""
  const say = () => {
    const over = begun && working.size === 0 && untold.size === 0 && shells.size > 0
    const word = over ? step + "\n" + failed : ""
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
    if (session !== main) untold.add(session)
    else if (error !== undefined && failed === "") {
      failed = JSON.stringify({ type: "error", timestamp: Date.now(), sessionID: main, error }) + "\n"
    }
  }
  const on = {
    "session.created": (d) => parent.set(d.sessionID, d.parentID),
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
    "shell.created": (d) => shells.add(d.info?.id),
    "shell.exited": (d) => shells.delete(d.id),
    "shell.deleted": (d) => shells.delete(d.id),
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
    const state = stateFor(file, main)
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
