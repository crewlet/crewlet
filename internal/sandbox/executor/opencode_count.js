// crewlet.count — the plugin every OpenCode run's server loads so its agents'
// steps are counted, for its turn cap where it has one: one for each
// `session.usage.updated` the server emits, every session's (measured on 2.3.2:
// one an answered request, a retried one once), but for a compaction's, which is
// spend ([SPAN]). It keeps the count as one line rewritten whole,
// {"started":true,"requests":N,"undecided":0}, written as it loads, so a capped
// run that never loaded it reads as such (docs/concepts/code-sandbox.md,
// "OpenCode"; opencodecountplugin.go). A count it cannot write ends a capped run's
// server, marked beside the counter (.lost), failing the run; a run with no cap
// (the `capped` option false) goes on, its count left where it stood. It also marks,
// in the file its `lost` option names, that a request was lost and sent again, and
// in the one its `web` option names, that a web tool was called, any session's:
// the stream says the main session's alone. The engine writes this file as
// index.js in a directory its configuration names, the counter's path as the
// `file` option.

import { renameSync, writeFileSync } from "node:fs"

// SEEN_IDS bounds the event ids kept to drop a second delivery of one event:
// OpenCode 2.3.2 publishes each event once to every subscription of its
// location, so copies reach a second instance's subscription within the same
// publish, far inside a window of this many events (about 40 bytes an id).
const SEEN_IDS = 4096

// SPAN is the events that say whether a session is compacting: its summary's
// requests, a second attempt's too, each update its usage between the
// compaction's start and its end or failure (measured on 2.6.7). The session's
// next step ends one as well, so an end never heard hides no later step.
const SPAN = {
  "session.compaction.started": true,
  "session.compaction.ended": false,
  "session.compaction.failed": false,
  "session.step.started": false,
}

// ONE COUNT A COUNTER, PROCESS-WIDE: OpenCode 2.3.2 sets a plugin up once for
// each instance it runs in one server process, and may evaluate the module again
// for each (packages/core/src/plugin, InstancePlugins). Kept on globalThis by the
// counter's path, every instance adds to one count with one writer, so no
// instance's count overwrites another's. Its bus delivers an event to every
// subscription of the event's location, so a copy is dropped by the event's id;
// an event without one is counted by each subscription that sees it, which can
// only end a capped run early, never let it run uncounted. opencode_over.js reads it
// there too: `requests`, and `of`, how many of them each session's are.
const counters = (globalThis[Symbol.for("crewlet.count")] ??= new Map())

// UNSENT matches the words of a request whose port refused it or whose host is
// unknown (measured on 2.3.2).
const UNSENT = /^ECONNREFUSED: |\(getaddrinfo [A-Z_]+ /

// lost reports whether event says the server lost a request and sends it again:
// its retry names no status that refused it. A reply cut off mid-way names the
// 200 it began with, a 429 or a 500 its own (measured on 2.3.2). One whose
// connection was never made ([UNSENT]) was sent to nobody.
const lost = (event) => {
  if (event?.type !== "session.retry.scheduled" || !event.data?.error) return false
  return !(event.data.error.status >= 400) && !UNSENT.test(event.data.error.message ?? "")
}

// WEB is OpenCode's tools that read the web, Code Mode's `fetch` among them.
const WEB = new Set(["websearch", "webfetch", "fetch"])

// web reports whether event says a session called one of them: as a tool of its
// own, or from Code Mode's `execute`, which names what it calls as it calls it
// (measured on 2.3.2 and 2.7.0).
const web = (event) => {
  if (event?.type === "session.tool.input.started") return WEB.has(event.data?.name)
  const calls = event?.data?.metadata?.toolCalls
  return Array.isArray(calls) && calls.some((call) => WEB.has(call?.tool))
}

// mark writes the file that says what, for the engine. One it cannot write is said
// and costs the mark alone.
const mark = (file, what) => {
  if (typeof file !== "string" || file === "") return
  try {
    writeFileSync(file, "")
  } catch (err) {
    process.stderr.write(`crewlet: ${what} could not be marked in ${file}: ${err.message}\n`)
  }
}

const counterFor = (file, capped) => {
  let counter = counters.get(file)
  if (counter) return counter
  counter = { requests: 0, of: new Map(), seen: new Set(), order: [], compacting: new Set(), said: false }
  counter.keep = () => {
    try {
      writeFileSync(file + ".next", JSON.stringify({ started: true, requests: counter.requests, undecided: 0 }) + "\n")
      renameSync(file + ".next", file)
    } catch (err) {
      const why = `crewlet: the count of this run's model requests could not be written to ${file}: ${err.message}\n`
      if (!capped) {
        if (!counter.said) process.stderr.write(why)
        counter.said = true
        return
      }
      try {
        writeFileSync(file + ".lost", why)
      } catch {
        // Said by the run all the same: its server ends below, and its client with it.
      }
      process.stderr.write(why)
      process.exit(2)
    }
  }
  counter.hear = (event) => {
    const type = event?.type
    if (type !== "session.usage.updated" && !Object.hasOwn(SPAN, type ?? "")) return
    const id = event.id
    if (typeof id === "string" && id !== "") {
      if (counter.seen.has(id)) return
      counter.seen.add(id)
      counter.order.push(id)
      if (counter.order.length > SEEN_IDS) counter.seen.delete(counter.order.shift())
    }
    const session = event.data?.sessionID
    if (type !== "session.usage.updated") {
      if (SPAN[type]) counter.compacting.add(session)
      else counter.compacting.delete(session)
      return
    }
    if (counter.compacting.has(session)) return
    counter.requests++
    counter.of.set(session, (counter.of.get(session) ?? 0) + 1)
    counter.keep()
  }
  counters.set(file, counter)
  counter.keep()
  return counter
}

export default {
  id: "crewlet.count",
  async setup(ctx) {
    const file = ctx?.options?.file
    if (typeof file !== "string" || file === "") return undefined
    // ANYTHING BUT false IS CAPPED: a run is never let past its cap uncounted.
    const counter = counterFor(file, ctx.options.capped !== false)
    // LISTENS FOR THE SERVER'S WHOLE LIFE, subscribing again after a pause
    // where the subscription ends unasked. setup does not wait on it: OpenCode
    // holds every prompt until each plugin's setup has resolved.
    const listen = async () => {
      let wait = 100
      for (;;) {
        try {
          for await (const event of ctx.event.subscribe({})) {
            wait = 100
            if (lost(event)) mark(ctx.options.lost, "a model request OpenCode lost and sent again")
            if (web(event)) mark(ctx.options.web, "a session's use of the web")
            counter.hear(event)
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
