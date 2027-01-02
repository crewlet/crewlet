// What a Copilot run's agent left running, and asking the engine what becomes of
// it (docs/concepts/code-sandbox.md, "Who decides when a run ends"), for
// copilot_steer.js, which imports it from beside itself.
//
// HELD OPEN BY A TASK OF ITS OWN. Copilot waits for a background shell or
// sub-agent itself, and for no detached shell, so the extension registers a
// client task as its main agent stops, which Copilot waits for whatever else
// runs, and completes it as the run is to end: Copilot then exits by itself,
// with status 0, or 1 after a prompt a hook refused, or seldom stays (sayEnded). NEVER BY
// THE STOP HOOK: a job's end is not told while the hook waits, its answer is lost
// where one ends at the same moment, and Copilot takes eight blocks in a row at
// most. All of this measured on 1.0.129 and 1.0.130-6.
import { execFileSync } from "node:child_process"
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"

import { boundedName, commandName, dated, holdThrough, toldSteps, turnOpenings } from "./hold_client.mjs"

// lookMs is how often a run being held looks at what runs.
const lookMs = 1_000

// untoldMs is how long after a job's end, the main agent at rest, Copilot has to
// tell its agent before the extension does: Copilot told of a job's end at once,
// and of a sub-agent's within a second (measured).
const untoldMs = 5_000

// rpcMs bounds one call of Copilot's own API, answered in milliseconds: one never
// answered must not keep the run open.
const rpcMs = 5_000

// taskKey names the client task that holds the run open, notePrefix opens the
// clientTurnId of the engine's notes, and toldPrefix that of the ends the
// extension tells itself.
const taskKey = "crewlet-hold"
const notePrefix = "crewlet-hold:"
const toldPrefix = "crewlet-ended:"

// bounded is what call answers, or undefined where it fails or takes rpcMs.
async function bounded(call) {
  let timer
  const late = new Promise((done) => (timer = setTimeout(done, rpcMs)))
  try {
    return await Promise.race([call(), late])
  } catch {
    return undefined
  } finally {
    clearTimeout(timer)
  }
}

// startOf is when process pid started, as copilotAsking (shellsover.go) reads
// it: the twenty-second word of its /proc line, or ps's word where there is none.
export function startOf(pid) {
  try {
    const line = readFileSync(`/proc/${pid}/stat`, "utf8")
    return line.slice(line.lastIndexOf(") ") + 2).split(" ")[19]
  } catch {
    const out = execFileSync("ps", ["-o", "lstart=", "-p", String(pid)], { encoding: "utf8", env: { ...process.env, LC_ALL: "C" } })
    return out.trim().replace(/\s+/g, " ")
  }
}

// jobsOf keeps what Copilot's task list says of each piece of work: whether it
// runs, and whether its end was told. EACH HAS AN ID OF ITS OWN: Copilot uses a
// shell's id again, so its start is in it, and a sub-agent given more work keeps
// its id, so each round of work after the first is numbered. turnAt is when the
// main agent's turn under way at an instant opened.
export function jobsOf(own, turnAt = () => undefined) {
  const jobs = new Map()
  const kinds = { shell: "shell", agent: "subagent" }
  const nameOf = (t) => (t.type === "shell" ? commandName(t.command ?? "") : boundedName(t.description ?? "")) || t.type

  // took is one look at the list, at the time now.
  const took = (tasks, now) => {
    const seen = new Set()
    for (const t of tasks) {
      // OURS holds the run, and is none of its work. A call that blocks is
      // its sub-agent's own, which the sub-agent stands for.
      if (t.id === own() || (t.type === "shell" && t.executionMode === "sync")) continue
      const key = t.type === "shell" ? `shell-${t.id}-${Date.parse(t.startedAt)}` : t.id
      seen.add(key)
      const job = jobs.get(key)
      if (t.status !== "running") {
        // Stopped by its agent or the run: nobody waits to be told.
        if (job !== undefined) ended(job, now, t.status === "cancelled")
      } else if (job === undefined) {
        jobs.set(key, { key, task: t.id, kind: kinds[t.type] ?? "unknown", name: nameOf(t), round: 1, runs: true, told: false, opened: turnAt(Date.parse(t.startedAt)) })
      } else if (!job.runs) {
        Object.assign(job, { round: job.round + 1, runs: true, told: false, opened: turnAt(now) })
      }
    }
    for (const job of jobs.values()) if (!seen.has(job.key)) ended(job, now, false)
  }
  const ended = (job, now, told) => {
    if (!job.runs) return
    job.runs = false
    job.at = now
    job.told ||= told
  }
  return {
    took,
    // left is the work a report lists: AN END NOBODY TOLD STAYS LISTED, or the
    // engine would end the run before its agent hears of it.
    left: () =>
      [...jobs.values()]
        .filter((job) => job.runs || !job.told)
        .map(({ key, kind, name, round, opened }) => dated({ id: round === 1 ? key : `${key}:${round}`, kind, name }, opened)),
    // told is that an agent was told of the end of the task id, a shell's by its start too.
    told(id, startedAt) {
      for (const job of jobs.values()) {
        if (job.task === id && (startedAt === undefined || job.key === `shell-${id}-${startedAt}`)) job.told = true
      }
    },
    // read is that the main agent's own call named the tasks ids, ended or not.
    read(ids) {
      for (const job of jobs.values()) if (!job.runs && ids.includes(job.task)) job.told = true
    },
    // untold is the ends nobody told since before.
    untold: (before) => [...jobs.values()].filter((job) => !job.runs && !job.told && job.at <= before),
  }
}

// holding holds a run open from its main agent's first stop with work running
// until the engine says it ends. hold is the run's settings (copilotsteer.go,
// copilotHold), session answers the session joined, send gives it a prompt under a
// clientTurnId, stepsLeft is what the turn cap leaves (undefined for none), warn says a
// line on the run's stream, and ending is called once the run takes no more notes at rest.
export function holding({ hold, session, send, stepsLeft, warn, ending }) {
  let task = null // the client task holding the run, {id, sequence}
  let client = null
  let timer = null
  let resting = false // the main agent is idle
  let restedAt = 0
  let over = false // the run is to end: nothing is asked or taken after
  let put = null // the engine's note given to the session, {said, given}
  let heard = 0 // the engine's newest note whose turn ended
  let unheard = 0
  let looking = null
  let left = Promise.resolve()
  // sent holds each message given to the session and not yet in front of the
  // agent, by its clientTurnId, with how long the agent has rested since.
  const sent = new Map()
  const calls = new Map()
  const turns = turnOpenings()
  let stopped = true // the next request opens a turn
  const jobs = jobsOf(() => task?.id, turns.of)

  const settled = () => resting && sent.size === 0 && put === null

  const look = () =>
    (looking ??= (async () => {
      const listed = await bounded(() => session().rpc.tasks.list())
      looking = null
      if (!Array.isArray(listed?.tasks)) return false
      jobs.took(listed.tasks, Date.now())
      return true
    })())

  const report = () => {
    if (task === null || over) return null
    const work = jobs.left()
    if (!settled()) return { work, said: heard, working: true }
    const steps = stepsLeft()
    return { work, said: heard, ...(steps === undefined ? {} : { steps_left: steps }) }
  }

  // give sends the session one message, on its record until it is in front of
  // the agent.
  const give = async (id, prompt) => {
    sent.set(id, 0)
    try {
      await send(id, prompt)
      return true
    } catch {
      sent.delete(id)
      return false
    }
  }

  // tell tells the main agent of the ends Copilot told nobody: a sub-agent's
  // shell that ended after the sub-agent did. WITH STEPS SHORT NOBODY IS TOLD OF
  // ANY, Copilot's own word refused too (copilot_steer.js), so none is waited for.
  const tell = async () => {
    const now = Date.now()
    const short = stepsLeft() < toldSteps
    if (!settled() || (!short && now - restedAt < untoldMs)) return
    const ends = jobs.untold(short ? now : now - untoldMs)
    if (ends.length === 0) return
    const mark = () => ends.forEach((job) => (job.told = true))
    if (short) return mark()
    const lines = ends.map((job) => `- ${job.kind} ${job.task}: ${job.name}`)
    const words = "Background work left running has ended:\n" + lines.join("\n")
    if (await give(toldPrefix + ends[0].key, words)) mark()
  }

  // running is the work that runs, undefined where Copilot does not say.
  const running = async () => {
    const listed = await bounded(() => session().rpc.tasks.list())
    if (Array.isArray(listed?.tasks)) return listed.tasks.filter((t) => t.id !== task?.id && t.status === "running")
  }

  // sayStopped writes the shells that end with the run for its script to put on the
  // stream (copilotevents.go), WHOLE: nothing else says that one ended whose agent was
  // not told (copilot_steer.js, NO TURN ON WORK THAT ENDED).
  let said = false
  const sayStopped = (work) => {
    const shells = work.filter((t) => t.type === "shell").map((t) => ({ id: t.id, command: commandName(t.command ?? "") }))
    said = true
    try {
      writeFileSync(hold.stopped, JSON.stringify({ type: hold.stoppedType, shells }) + "\n", { mode: 0o600 })
    } catch (error) {
      warn("crewlet: what ended with this run could not be written down: " + String(error?.message ?? error))
    }
  }

  // sayEnded marks the run over for its script, which ends a Copilot that stays: 1.0.129
  // did once, nothing running and no request out, and in no run like it since.
  const sayEnded = () => {
    try {
      writeFileSync(hold.ended, "ended\n", { mode: 0o600 })
    } catch (error) {
      warn("crewlet: this run's end could not be marked, so its script may not end a Copilot that stays: " + String(error?.message ?? error))
    }
  }

  // leave ends the hold, and with abort the run: EVERYTHING RUNNING CANCELLED,
  // THEN THE TASK COMPLETED, THEN THE ABORT, the one place that does any of
  // them. Copilot exits only once nothing runs, and its abort never returns
  // while a client task does (measured: the run hung). One leave at a time.
  // signalled is a Copilot ending by itself, whose end is its signal's sender's to see to.
  const leave = ({ abort = false, signalled = false } = {}) => {
    over = true
    ending()
    client?.stop()
    clearInterval(timer)
    left = left.catch(() => {}).then(async () => {
      if (client !== null) {
        const work = await running()
        if (work !== undefined && task !== null) sayStopped(work)
        await Promise.all((work ?? []).map((t) => bounded(() => session().rpc.tasks.cancel({ id: t.id }))))
        if (task !== null && !signalled) sayEnded()
      }
      if (task !== null) {
        const { id, sequence } = task
        // FIRST, since Copilot exits as the task completes, and this process
        // with it; and one that never answers leaves the run to its script.
        rmSync(hold.asking, { force: true })
        await bounded(() => session().rpc.tasks.update({ id, sequence: sequence + 1, update: { kind: "completed" } }))
        task = null
      }
      if (abort) await session().abort()
    })
    return left
  }

  const end = () => {
    over = true
    ending()
    if (settled()) return leave()
  }

  const tick = async () => {
    await look()
    if (resting) {
      for (const [id, ms] of sent) {
        if (ms + lookMs < hold.unheardMs) sent.set(id, ms + lookMs)
        else sent.delete(id)
      }
      // LOST: the engine says it again, its number never reported.
      if (put !== null && !put.given && !sent.has(notePrefix + put.said)) put = null
    }
    if (over) return void (settled() && leave())
    await tell()
    client.changed()
    unheard = settled() && jobs.left().length === 0 ? unheard + lookMs : 0
    if (unheard < hold.unheardMs) return
    warn(`crewlet: the engine did not answer within ${hold.unheardMs / 1000}s of the last job's end; the run ends`)
    leave()
  }

  // start holds the run open and begins asking. THE PROCESS THAT ASKS IS NAMED
  // with its start, so the run's script ends no run it holds, and no later
  // process under its number passes for it (shellsover.go, copilotAsking).
  const start = async () => {
    const ours = { type: "client", clientTaskId: taskKey, description: "Crewlet holds this run open", cancellable: false }
    const made = await bounded(() => session().rpc.tasks.register(ours))
    if (made?.task === undefined) return warn("crewlet: Copilot would not hold this run open, so its shells end with it")
    task = made.task
    try {
      writeFileSync(hold.asking + ".next", `${process.pid} ${startOf(process.pid)}\n`)
      renameSync(hold.asking + ".next", hold.asking)
    } catch (error) {
      warn("crewlet: this run could not be marked held, so its shells end with it: " + String(error?.message ?? error))
      return leave()
    }
    client = holdThrough({
      helper: hold.helper,
      url: hold.url,
      tries: hold.tries,
      report,
      async say(text, said) {
        if (said <= heard) {
          client.changed()
          return true
        }
        // NOR WITH ITS STEPS SPENT SINCE by a sub-agent at work: reported anew.
        if (over || !settled() || stepsLeft() < toldSteps) return false
        put = { said, given: false }
        if (await give(notePrefix + said, text)) return true
        put = null
        return false
      },
      end,
    })
    timer = setInterval(() => tick().catch(() => {}), lookMs)
  }

  return {
    // held is whether the run is held open, so notes are still taken at rest,
    // and over whether it is to end.
    held: () => task !== null && !over,
    over: () => over,
    // stopping comes as the main agent stops, awaited by Copilot, so the run is
    // held before the agent is idle.
    async stopping() {
      stopped = true
      if (over) return leave()
      if (!(await look()) || task !== null || jobs.left().length === 0) return
      await start()
    },
    // idle comes as the main agent rests, and turn with each of its requests, at.
    // THE FIRST AFTER A STOP OPENS A TURN: Copilot opens one of its own with no
    // idle before it (measured on 1.0.129). A turn that failed ends in idle alone,
    // with no stop.
    idle() {
      resting = true
      stopped = true
      restedAt = Date.now()
      if (put?.given) {
        heard = put.said
        put = null
      }
      if (over) {
        if (settled()) leave()
        return
      }
      client?.changed()
    },
    turn(at) {
      // What ran as a prompt was refused is not what runs once another opened a turn.
      if (said && task === null && !over) rmSync(hold.stopped, { force: true })
      said = false
      if (stopped) turns.opened(Number.isFinite(at) ? at : Date.now())
      stopped = false
      resting = false
      client?.changed()
    },
    // refused is that Copilot's own prompt on an end was: A RUN NOTHING HOLDS says then
    // what runs on, as its script may end it from here on (shellsover.go, copilotOver).
    async refused() {
      if (task !== null || over) return
      const work = await running()
      if (work !== undefined) sayStopped(work)
    },
    // counted is that what the cap leaves changed with the main agent at rest.
    counted: () => client?.changed(),
    // sending, unsent and seen follow a person's note: the run ends only once
    // the agent has had it. seen is any message in front of the agent.
    sending: (id) => sent.set(id, 0),
    unsent: (id) => sent.delete(id),
    seen(id) {
      if (!sent.delete(id)) return
      resting = false
      if (put !== null && id === notePrefix + put.said) {
        put.given = true
        client.delivered(put.said)
      }
      client?.changed()
    },
    // notified is Copilot's own word to an agent of what ended.
    notified(kind) {
      if (typeof kind?.shellId === "string") jobs.told(kind.shellId, kind.startedAt)
      if (typeof kind?.agentId === "string") jobs.told(kind.agentId)
    },
    // called and answered follow the main agent's own calls that name a task.
    called(id, input) {
      const ids = [input?.shellId, input?.agent_id, ...(Array.isArray(input?.agent_ids) ? input.agent_ids : [])]
      if (ids.some((v) => typeof v === "string")) calls.set(id, ids)
    },
    async answered(id) {
      const ids = calls.get(id)
      calls.delete(id)
      if (ids !== undefined && (await look())) jobs.read(ids)
    },
    leave,
  }
}
