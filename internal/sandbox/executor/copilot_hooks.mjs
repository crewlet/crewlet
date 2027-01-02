// copilot_hooks — ends an extension that never answers one of Copilot's hooks.
// copilot_steer.js, beside it, hands it the session's events.
//
// COPILOT WAITS FOR AN EXTENSION'S HOOK WITHOUT A LIMIT (measured on 1.0.129:
// seven minutes at each of six hooks, and no end), where a hooks file's command has
// thirty seconds, or the timeoutSec it names. A person sees that and stops it. Nobody
// is at a run, so an extension that hangs would hold it for good, and every later
// run that loads it.
//
// ITS PROCESS IS ENDED, as Copilot ends its extensions itself: SIGTERM, then
// SIGKILL. Copilot takes its hook for answered and goes on at once, with that
// extension failed until it loads its extensions again. Copilot's own call to
// switch one off (extensions.disable) writes the person's settings.
//
// ONE AFTER ANOTHER, since Copilot does not say whom it waits for: `hook.start` and
// `hook.end` stand around every handler of an event together, a hooks file's
// commands and each extension's, which it calls one after another. So the other
// extensions are ended in turn until the event is answered. One still waited for
// with none left is a command's, which has its own limit.

import { dirname } from "node:path"

import { startOf } from "./copilot_hold.mjs"

// steps is how many timers the wait is taken in: a box that was paused, or a
// machine that slept, then counts as one of them, and not as time to answer.
const steps = 10

// graceMs is what an extension has between the two signals, as from Copilot as it
// exits.
const graceMs = 1_000

// rpcMs bounds the one call of Copilot's own API, answered in milliseconds.
const rpcMs = 5_000

// ours is the name of a run's extension, any box's over this home
// (copilotsteer.go, copilotExtensionName): one not this run's has no hook.
const ours = /^crewlet-notes-[0-9a-f]{12}$/

// waitedMessage opens the line that says what was done (copilotsteer.go,
// copilotWaitedMessage).
const waitedMessage = "crewlet: Copilot was still waiting for a hook"

// shown is how many of the extensions it ended a line names.
const shown = 5

const sleep = (ms) => new Promise((done) => setTimeout(done, ms).unref())

// started is startOf, undefined of a process that has gone or where nothing says.
const started = (pid) => {
  try {
    return startOf(pid)
  } catch {
    return undefined
  }
}

// named is extension as a line says it, its name and directory quoted: a
// repository may have written both.
const named = ({ name, modulePath }) => {
  const dir = typeof modulePath === "string" ? ` (${JSON.stringify(dirname(modulePath).slice(-200))})` : ""
  return JSON.stringify(String(name).slice(0, 64)) + dir
}

// span is ms as a line says it.
const span = (ms) => (ms < 120_000 ? `${ms / 1000} seconds` : `${Math.round(ms / 60_000)} minutes`)

// watchingHooks sees to it that no event's hooks are waited for much longer than
// waitMs: the other extensions are then ended, each settleMs after the one before,
// which is what the hooks after that one's have to answer in. busy is whether this
// extension is answering a hook, when the wait may be for it, and warn logs a line.
export function watchingHooks({ session, waitMs, settleMs, busy, warn }) {
  const out = new Map() // the events being answered, by their invocation
  let told = [] // what the main agent is still to be told
  let freeing = false // an event is being seen to, one at a time

  const wait = (hook, left) => {
    hook.timer = setTimeout(() => {
      if (left > 1 || busy() || freeing) return wait(hook, Math.max(left - 1, 1))
      freeing = true
      free(hook)
        .catch(() => {})
        .finally(() => (freeing = false))
    }, waitMs / steps)
    hook.timer.unref()
  }

  // running is the extensions Copilot runs beside Crewlet's own, undefined where it
  // does not say.
  const running = async () => {
    try {
      const { extensions } = await Promise.race([session.rpc.extensions.list(), sleep(rpcMs)])
      return extensions.filter((e) => e.status === "running" && Number.isSafeInteger(e.pid) && e.pid > 1 && !ours.test(e.name))
    } catch {
      return undefined
    }
  }

  // end ends the extension at pid, and waits for the event to be answered. STILL THE
  // SAME PROCESS at the second signal: its number may be another's once it has gone.
  const end = async (pid, hook) => {
    const began = started(pid)
    const signal = (name) => {
      try {
        process.kill(pid, name)
      } catch {} // it has gone
    }
    signal("SIGTERM")
    setTimeout(() => started(pid) === began && signal("SIGKILL"), graceMs).unref()
    await Promise.race([hook.answered, sleep(graceMs + settleMs)])
  }

  const free = async (hook) => {
    const ended = []
    let others
    while (out.has(hook.id)) {
      others = await running()
      const next = others?.find((e) => !ended.some(({ pid }) => pid === e.pid))
      if (next === undefined || !out.has(hook.id)) break
      ended.push(next)
      await end(next.pid, hook)
    }
    const waiting = out.has(hook.id)
    const line = `${waitedMessage} (${hook.type}) after ${span(waitMs)}`
    if (waiting && others === undefined) {
      if (!hook.unlisted) warn(`${line}, and does not say which extensions it runs, so the run waits on`)
      hook.unlisted = true
      wait(hook, 1)
    }
    if (ended.length === 0) return
    const more = ended.length - shown
    const names = ended.slice(0, shown).map(named).join(", ") + (more > 0 ? ` and ${more} more` : "")
    const one = ended.length === 1
    let did = `${line}. It does not say whose, so these extensions were ended in turn until it was answered: ${names}`
    if (one) did = `${line}, so the extension ${names} was ended`
    if (waiting) did = `${line}, and still is with ${one ? "this extension" : "these extensions"} ended: ${names}`
    warn(did)
    const refused = ". The tool call that waited was refused for that alone, and can be made again"
    told.push(
      `${did}. What was ended is gone for the rest of this run, with its hooks and tools. A later run that loads it ` +
        `waits as long again for a hook it does not answer${hook.type === "preToolUse" && hook.main ? refused : ""}`,
    )
  }

  const answered = (id) => {
    const hook = out.get(id)
    if (hook === undefined) return
    out.delete(id)
    clearTimeout(hook.timer)
    hook.answer()
  }

  return {
    // heard takes one event of the session: an agent's own names it.
    heard({ type, agentId, data }) {
      const id = data?.hookInvocationId
      if (type === "hook.end") return answered(id)
      if (type !== "hook.start") return
      const hook = { id, main: agentId === undefined, type: String(data.hookType).replace(/[^A-Za-z]/g, "").slice(0, 40) }
      hook.answered = new Promise((done) => (hook.answer = done))
      out.set(id, hook)
      wait(hook, steps)
    },
    // line is what the main agent is to be told with its next tool result, once.
    line() {
      const lines = told.join("\n\n")
      told = []
      return lines
    },
  }
}
