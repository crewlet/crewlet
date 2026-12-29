// What a Pi run's agent left running, and asking the engine what becomes of it
// (docs/concepts/code-sandbox.md, "Who decides when a run ends"), for
// pi_extension.mjs, which imports it from beside itself. Pi keeps no list of
// background work and tells its agent of no end: a command left running with
// `&` is a process and nothing else, so what runs is read off /proc.
import { readFileSync, readdirSync } from "node:fs"

import { commandName, dated, holdThrough } from "./hold_client.mjs"

// lookMs is how often a held run looks at what runs: a job's end reaches the
// agent within it. A look took 1 to 10 ms beside 126 processes (measured).
const lookMs = 1_000

// stat is process pid as /proc says it, null once it is gone.
function stat(proc, pid) {
  try {
    const line = readFileSync(`${proc}/${pid}/stat`, "utf8")
    // The command's name is in parentheses and may hold any character.
    const f = line.slice(line.lastIndexOf(")") + 2).split(" ")
    const p = { pid: Number(pid), state: f[0], parent: Number(f[1]), group: Number(f[2]), session: Number(f[3]), start: Number(f[19]) }
    return Number.isFinite(p.start) ? p : null
  } catch {
    return null
  }
}

// marked is whether pid's environment holds pi's mark of session, which pi
// gives every command its bash tool runs and no MCP server (measured on 1.6.0
// and 1.11.0). THE MARK ALONE IS LOOKED FOR, in the bytes as read: nothing else
// of an environment is decoded, kept or said. One that cannot be read is not.
function marked(proc, pid, session) {
  try {
    const mark = Buffer.from(`\0PI_SESSION_ID=${session}\0`)
    return Buffer.concat([Buffer.of(0), readFileSync(`${proc}/${pid}/environ`), Buffer.of(0)]).includes(mark)
  } catch {
    return false
  }
}

// named is what a job is named by: pid's command line, the variables of env,
// pi's environment, in it as typed; its program's name where that names nothing.
function named(proc, pid, env) {
  const read = (file) => {
    try {
      return commandName(readFileSync(`${proc}/${pid}/${file}`, "utf8"), env)
    } catch {
      return ""
    }
  }
  return read("cmdline") || read("comm")
}

// jobsOf is a look at what the agent of pi (process pid, its environment env,
// which each command it runs is started with) left running, called with the
// session's id: each job {id, name}, null where the box keeps no /proc. A job
// is a process group, which each bash call has of its own, with a live process
//   - whose parent is an ancestor of pi, up to its session's leader, or pid 1:
//     where a command's processes go once its shell has exited;
//   - outside pi's own session, the run's script's;
//   - started after pi: an earlier run's in a kept box carries the same mark;
//   - and marked.
// ITS ID NEVER CHANGES: the oldest such process's pid and start, kept while any
// process seen in the group lives, whichever of them has ended.
export function jobsOf(pid, proc = "/proc", env = process.env) {
  let known = new Map()
  return (session) => {
    let names
    try {
      names = readdirSync(proc)
    } catch {
      return null
    }
    const all = new Map()
    for (const name of names) {
      const p = /^\d+$/.test(name) ? stat(proc, name) : null
      if (p !== null && p.state !== "Z" && p.state !== "X") all.set(p.pid, p)
    }
    const pi = all.get(pid)
    if (pi === undefined) return null
    const above = new Set([1])
    for (let p = pi; p !== undefined && p.pid !== pi.session && !above.has(p.parent); p = all.get(p.parent)) above.add(p.parent)
    const left = new Map()
    for (const p of [...all.values()].sort((a, b) => a.start - b.start || a.pid - b.pid)) {
      if (p.pid === pid || above.has(p.pid) || !above.has(p.parent) || p.session === pi.session || p.start < pi.start) continue
      if (!left.has(p.group) && marked(proc, p.pid, session)) left.set(p.group, p)
    }
    const now = new Map()
    for (const [group, first] of left) {
      const key = (p) => `${p.pid}:${p.start}`
      const seen = new Set([...all.values()].filter((p) => p.group === group).map(key))
      const was = known.get(group)
      const same = was !== undefined && [...was.seen].some((k) => seen.has(k))
      now.set(group, { id: same ? was.id : key(first), name: (same && was.name) || named(proc, first.pid, env), seen })
    }
    known = now
    return [...now.values()].map(({ id, name }) => ({ id, name }))
  }
}

// asking holds a run at its agent's rest until the engine says what becomes of
// the jobs still running: rest() answers `person` as a person's note comes in,
// the engine's own note ({text, said}) to put to the agent, or null, the run
// ending as one that asks nothing. hold is the run's holdSettings
// (holdclient.go), jobs a look (jobsOf), stepsLeft what the turn cap leaves,
// undefined for none, and note whether a person's note waits that the run can
// answer.
//
// THE WAIT NEVER OUTLIVES ITS RUN: it ends on the engine's word, on a SIGTERM,
// which pi answers only once its handlers have returned (measured), as pi shuts
// down or settles without waiting, and, with nothing left running, once the
// engine has said nothing for unheardMs. While work runs the engine's silence
// ends nothing here: the engine ends a box it cannot hear.
export function asking({ hold, jobs, stepsLeft, note, warn }) {
  let client = null
  let left = []
  let wake = null // ends the rest under way
  let asked = false
  let over = false
  let blind = false
  let put = null // the engine's note given to the agent, its turn not over
  let heard = 0
  // opened is when the turn under way opened, undefined in the first, and
  // startedIn that of the turn each job was first seen in: every rest looks, so a
  // job new to one was started since the last.
  let opened
  const startedIn = new Map()

  const report = () => {
    const work = left.map(({ id, name }) => dated({ id, kind: "shell", name }, startedIn.get(id)))
    if (wake === null) return asked ? { work, said: heard, working: true } : null
    const steps = stepsLeft()
    return { work, said: heard, ...(steps === undefined ? {} : { steps_left: steps }) }
  }
  const stop = () => {
    over = true
    client?.stop()
    wake?.(null)
  }
  const start = () => {
    client = holdThrough({
      helper: hold.helper,
      url: hold.url,
      tries: hold.tries,
      // PI TELLS ITS AGENT OF NO JOB'S END, so the engine does.
      tells: false,
      report,
      // Taken only at rest: the engine says again what came as a person's note
      // woke the agent.
      say(text, said) {
        if (said <= heard) {
          client.changed()
          return true
        }
        if (wake === null) return false
        wake({ text, said })
        return true
      },
      end: stop,
    })
  }
  const saw = (found) => {
    left = found
    for (const { id } of left) if (!startedIn.has(id)) startedIn.set(id, opened)
  }
  const look = () => saw(jobs() ?? [])

  return {
    // rest comes with the turn a note of the engine's opened over.
    async rest() {
      if (put?.given) heard = put.said
      put = null
      if (over) return null
      const seen = jobs()
      if (seen === null) {
        if (!blind) warn("this box keeps no /proc, so what the agent leaves running cannot be told and ends with the run")
        blind = true
        return null
      }
      saw(seen)
      if (left.length === 0 && !asked) return null
      asked = true
      let timer
      let unheard = 0
      const term = () => stop()
      const woken = await new Promise((done) => {
        // ONE WORD ENDS A REST, the first: a note after it is not taken.
        wake = (word) => {
          wake = null
          done(word)
        }
        process.once("SIGTERM", term)
        if (client === null) start()
        else client.changed()
        timer = setInterval(() => {
          look()
          client.changed()
          unheard = left.length > 0 ? 0 : unheard + lookMs
          if (unheard < hold.unheardMs) return
          warn(`the engine did not answer within ${hold.unheardMs / 1000}s of the last job's end; the run ends`)
          stop()
        }, lookMs)
        if (note()) wake?.("person")
      })
      clearInterval(timer)
      process.removeListener("SIGTERM", term)
      if (woken !== null) opened = Date.now()
      if (woken?.said) put = { said: woken.said, given: false }
      client.changed()
      return woken
    },
    // noted is that a note of a person's opens the next turn, nothing asked: what
    // runs now is of a turn before it.
    noted() {
      const seen = jobs()
      if (seen === null) return
      saw(seen)
      opened = Date.now()
    },
    // person is that a person's note came in: one the run can't answer leaves it at rest.
    person() {
      if (note()) wake?.("person")
    },
    // turned is that the agent took a turn: a note of the engine's is in front of it.
    turned() {
      if (put === null || put.given) return
      put.given = true
      client.delivered(put.said)
    },
    // resting is whether a rest is under way.
    resting: () => wake !== null,
    stop,
  }
}
