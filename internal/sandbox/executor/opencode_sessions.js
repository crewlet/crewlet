// crewlet.sessions — the plugin an OpenCode run's server loads to tell the run's own
// sessions from the others that work in it, and to keep what each of them spends
// (opencodesessions.go). THE RUN'S are its own and every one under it, each sub-agent's.
// Any other is BESIDE THE RUN: a plugin of the box's opened it for work of its own.
//
// OUR OTHER PLUGINS ASK IT, a function on globalThis, whose a session is: "run" or
// "beside". It is the run's where OpenCode does not say: a run that waits for another's
// work ends later, one that lets a sub-agent's go loses it. ONE ANSWER A SESSION, FOR
// GOOD: one that changed sides once its work began would leave the run waiting for its end.
//
// WHAT EACH SESSION SPENT IN THIS SERVER is in the `file` option's, one line a session, for
// the run's script to put on the stream: no list it can ask for holds one that something
// deleted, says which of the others worked here, or is there once the server is lost.
// `beside` is on that of one that is none of the run's. `unsaid` is on that of one with a
// request whose tokens nobody has said: under way, which the server's end cuts, or stopped.
// OpenCode says a step began only as its answer does, so nothing else tells.
//
// A TEXT that a plugin, Code Mode or the keeping warm of a prompt cache has a model write
// beside the agent's work is `side` in its place, and one that failed stays so: OpenCode
// says nothing of it. NEVER A TITLE, which a session opened with none asks for as it begins:
// each one that failed would mark a run for a few hundred tokens.

import { renameSync, writeFileSync } from "node:fs"

// LOOK_MS bounds one look at a session, which took OpenCode up to 5 ms (measured on
// 2.3.2 and 2.7.0).
const LOOK_MS = 5_000

// SEEN_IDS is opencode_count.js's window, for its reason.
const SEEN_IDS = 4096

// TOTALS is the event that says what a session has spent, one after each answer it pays for:
// a step's, each of a summary's, and a title's and a text's, which a plugin hears of in
// nothing else (read in 2.3.2 and 2.7.0). STEPS and SUMMED are those that say what a step
// spent, a failed one's where it was answered, and a summary as it is over.
const TOTALS = "session.usage.updated"
const STEPS = new Set(["session.step.ended", "session.step.failed"])
const SUMMED = new Set(["session.compaction.ended", "session.compaction.failed"])

// ENDS is the events that an agent's request is over with (opencode_over.js, `counted`), and
// STOPPED the errors that say of a step and of a summary that somebody stopped it (read in
// 2.3.2 and 2.7.0).
const ENDS = new Set([
  ...STEPS,
  "session.retry.scheduled",
  "session.compaction.started",
  "session.execution.failed",
  "session.execution.interrupted",
])
const STOPPED = new Set(["aborted", "compaction.interrupted"])

// figures is what a session or an event says was spent: its cost, then each kind of token.
const figures = ({ cost, tokens } = {}) => {
  const { input, output, reasoning, cache } = tokens ?? {}
  return [cost, input, output, reasoning, cache?.read, cache?.write].map((n) => n ?? 0)
}
const tokensIn = ([, ...kinds]) => kinds.reduce((sum, n) => sum + n, 0)

// put writes file whole, so nobody reads half of it.
const put = (file, text) => {
  writeFileSync(file + ".next", text)
  renameSync(file + ".next", file)
}

// sessionsOf is the run's whose session is main. A session's place is "run", "beside", or
// undefined where OpenCode does not say. No walk up goes round: a session is made after
// the one it is under.
const sessionsOf = (main, file, get) => {
  const places = new Map()
  const asks = new Map()
  const lines = new Map()
  const seen = new Set()
  // of is what a session spent here, and its requests. heard is what its steps and summaries
  // said one by one, before and now its totals as it was first seen and since. open is how
  // many of its agent's requests are being answered, the newest made on a transcript whose
  // last answer is last, and made that of the one being made up; summing, 1 while it is
  // summarized; texts, how many it has a model write beside both; due, how many totals are to
  // follow steps; cut, whether any was stopped.
  const of = (id) => {
    if (!asks.has(id)) asks.set(id, { open: 0, summing: 0, texts: 0, due: 0, cut: false, heard: figures() })
    return asks.get(id)
  }
  // spent is the larger of the two. Totals alone hold all, but they follow an answer, and
  // come no more for a session deleted since.
  const spent = ({ heard, before, now }) => {
    const gained = before && now ? now.map((n, kind) => n - before[kind]) : heard
    return tokensIn(gained) < tokensIn(heard) ? heard : gained
  }
  const keep = (id, place) => {
    const own = of(id)
    const beside = place !== undefined && place !== "run"
    const unsaid = own.cut || own.open + own.summing > 0
    const side = own.texts > 0
    const all = spent(own)
    const [cost, input, output, reasoning, read, write] = all
    const tokens = { input, output, reasoning, cache: { read, write } }
    const said = { id, cost, tokens, ...(beside && { beside }), ...(unsaid && { unsaid }), ...(side && { side }) }
    const line = JSON.stringify({ type: "crewlet.spent", spent: said }) + "\n"
    const nothing = !unsaid && !side && tokensIn(all) === 0 && !lines.has(id)
    if (nothing || line === lines.get(id)) return
    lines.set(id, line)
    try {
      put(file, [...lines.values()].join(""))
    } catch (err) {
      process.stderr.write(`crewlet: what session ${id} spent could not be written to ${file}: ${err.message}\n`)
    }
  }
  const look = async (id) => {
    let timer
    const late = new Promise((done) => (timer = setTimeout(done, LOOK_MS)))
    const session = await Promise.race([get({ sessionID: id }), late]).catch(() => undefined)
    clearTimeout(timer)
    if (session?.tokens) of(id).before = figures(session)
    if (id === main) return "run"
    return session?.parentID ? placeOf(session.parentID) : session && "beside"
  }
  const placeOf = (id) => {
    if (!places.has(id)) places.set(id, look(id))
    return places.get(id)
  }
  return {
    whose: async (id) => (typeof id === "string" && id !== main && (await placeOf(id))) || "run",
    // asked comes as a request of an agent's is made up.
    async asked({ sessionID: id, messages }) {
      const last = messages?.findLast?.((message) => message.role === "assistant" && typeof message.id === "string")?.id
      await placeOf(id)
      of(id).made = last
    },
    // sends comes as one goes out, an agent's (`primary`) or another: NEVER FROM `asked`, as
    // opencode_over.js holds some there for good.
    async sends({ sessionID: id, kind }) {
      const place = await placeOf(id)
      const own = of(id)
      if (kind === "generate") own.texts++
      if (kind === "primary") {
        // THE SAME ONE AGAIN where nothing answered it since, as opencode_over.js counts them.
        if (own.open === 0 || own.last !== own.made) own.open++
        own.last = own.made
      }
      keep(id, place)
    },
    async hear(event) {
      const type = event?.type
      const { sessionID: id, cost, tokens, error } = event?.data ?? {}
      if (typeof id !== "string") return
      if (typeof event.id === "string" && event.id !== "") {
        if (seen.has(event.id)) return
        seen.add(event.id)
        if (seen.size > SEEN_IDS) seen.delete(seen.values().next().value)
      }
      const place = await placeOf(id)
      const own = of(id)
      const said = tokens !== undefined && (STEPS.has(type) || SUMMED.has(type))
      if (said) own.heard = figures({ cost, tokens }).map((n, kind) => n + own.heard[kind])
      if (said && STEPS.has(type)) own.due++
      if (type === TOTALS) {
        own.now = figures({ cost, tokens })
        // ONE THAT FOLLOWS NO STEP is taken for a text's where one is out: a summary's or a
        // title's comes beside it too seldom to be told apart.
        if (own.due > 0) own.due--
        else if (own.texts > 0) own.texts--
      }
      const { open, summing } = own
      if (ENDS.has(type) && open > 0) own.open--
      if (type === "session.compaction.started") own.summing = 1
      else if (SUMMED.has(type)) own.summing = 0
      const over = own.open + own.summing < open + summing
      // ONE STOPPED UNDER WAY may have been answered for all that anybody says of it. A
      // summary is several requests, and says what those before it spent.
      const stopped = STOPPED.has(error?.type) || type === "session.execution.interrupted"
      if (over && stopped && (!said || SUMMED.has(type))) own.cut = true
      keep(id, place)
    },
  }
}

export default {
  id: "crewlet.sessions",
  async setup(ctx) {
    const file = ctx?.options?.file
    const main = globalThis.process?.env?.CREWLET_RUN_SESSION ?? ""
    if (typeof file !== "string" || file === "" || main === "") return undefined
    // ONE FOR THE SERVER, which sets a plugin up for each instance it runs.
    const get = async (session) => ctx.session.get(session)
    const sessions = (globalThis[Symbol.for("crewlet.sessions")] ??= sessionsOf(main, file, get))
    globalThis[Symbol.for("crewlet.whose")] = sessions.whose
    try {
      await ctx.session.hook("context", sessions.asked)
      await ctx.session.hook("model.request", sessions.sends)
    } catch (err) {
      const why = "one cut in this run may go unsaid"
      process.stderr.write(`crewlet: OpenCode runs no hook before a request, so ${why}: ${err.message}\n`)
    }
    // For the server's whole life, as opencode_count.js listens.
    const listen = async () => {
      let wait = 100
      for (;;) {
        try {
          for await (const event of ctx.event.subscribe({})) {
            wait = 100
            await sessions.hear(event)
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
