// opencode_sessions_probe.mjs OPTIONS STEPS: runs the sessions plugin under node, asks it
// whose each session is, and has it hear the server's events and hold each request
// (opencodesessions_test.go). It is set up twice, as a server of two instances does, each
// hearing every event, the second over an OpenCode that answers of no session and with the
// hook every request here goes through, as OpenCode runs its own work in one of its own.
// Its clock is the probe's, so nothing waits. A step is one of:
//   {"is": SESSION}     what OpenCode answers of a session from now on, by its id
//   {"hangs": ID}       a session OpenCode never answers of
//   {"ask": ID}         whose it is, asked and not waited for
//   {"request": INPUT}  a request an agent is about to send
//   {"held": INPUT}     one that another plugin then holds back for good
//   {"sends": INPUT}    a request of another kind, a text's or a title's, about to be sent
//   {"emit": [EVENT…]}  the server's events, what sessions have spent said after them
//   {"tick": MS}        time passing
// It prints one JSON object: `whose`, the answer to each ask in order, null where there is
// none yet; `kept`, what the `file` option's holds in the end, and `passed`, the `pass`
// option's `.spent`; `words`, what stands at `pass` after each step that changed it; and
// `sent`, each request as the plugin leaves it. One session it never heard of fails, as
// OpenCode's does.
import { mock } from "node:test"
import { existsSync, readFileSync } from "node:fs"
import { resolve } from "node:path"
import { pathToFileURL } from "node:url"

const immediate = setImmediate
const settle = async () => {
  for (let i = 0; i < 50; i++) await new Promise((done) => immediate(done))
}
mock.timers.enable({ apis: ["setTimeout", "Date"], now: 1_000_000 })
const options = JSON.parse(process.argv[2])
const sessions = new Map()
const get = async ({ sessionID }) => {
  if (!sessions.has(sessionID)) throw new Error(`no session ${sessionID}`)
  return sessions.get(sessionID)
}
// published is events as OpenCode has its plugins hear them (read in 2.3.2 and 2.7.0): it adds
// up what each answer spent, keeps `session.usage.recorded`, which says a summary's, a title's
// or a text's, to itself, and then says what that session has spent, but of one that is gone.
const add = (had, { input, output, reasoning, cache }) => ({
  input: had.input + input,
  output: had.output + output,
  reasoning: had.reasoning + reasoning,
  cache: { read: had.cache.read + cache.read, write: had.cache.write + cache.write },
})
const PAID = new Set(["session.step.ended", "session.step.failed", "session.usage.recorded"])
const published = (events) => {
  const after = []
  for (const { id, type, data } of events) {
    if (!PAID.has(type) || !data.tokens) continue
    const session = { id: data.sessionID, ...spentNothing, ...sessions.get(data.sessionID) }
    const spent = { cost: session.cost + data.cost, tokens: add(session.tokens, data.tokens) }
    if (sessions.has(session.id)) sessions.set(session.id, { ...session, ...spent })
    after.push({ id: id + "_totals", type: "session.usage.updated", data: { sessionID: session.id, ...spent } })
  }
  const gone = events.filter(({ type }) => type === "session.deleted").map(({ data }) => data.sessionID)
  const told = events.filter(({ type }) => type !== "session.usage.recorded")
  return [...told, ...after.filter(({ data }) => !gone.includes(data.sessionID))]
}
const spentNothing = { cost: 0, tokens: { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } } }
const heard = []
const subscribe = async function* () {
  const own = { events: [] }
  heard.push(own)
  for (;;) {
    while (own.events.length > 0) yield own.events.shift()
    await new Promise((next) => (own.deliver = next))
  }
}
const before = []
const hook = async (name, run) => before.push({ name, run })
const run = async (name, input) => {
  for (const each of before) if (each.name === name) await each.run(input)
}
const plugin = (await import(pathToFileURL(resolve("opencode_sessions.js")).href)).default
await plugin.setup({ options, session: { get, hook: async () => {} }, event: { subscribe } })
await plugin.setup({ options, session: { hook }, event: { subscribe } })
await settle()
const text = (file) => (existsSync(file) ? readFileSync(file, "utf8") : "")
const whose = []
const words = [""]
const sent = []
for (const step of JSON.parse(process.argv[3])) {
  if (step.is) sessions.set(step.is.id, { ...spentNothing, ...step.is })
  else if (step.hangs) sessions.set(step.hangs, new Promise(() => {}))
  else if (step.tick) mock.timers.tick(step.tick)
  else if (step.sends) await run("model.request", step.sends)
  else if (step.held) await run("context", step.held)
  else if (step.request) {
    await run("context", step.request)
    await run("model.request", { sessionID: step.request.sessionID, kind: "primary" })
    sent.push(step.request)
  } else if (step.ask) {
    const at = whose.push(null) - 1
    globalThis[Symbol.for("crewlet.whose")](step.ask).then((answer) => (whose[at] = answer))
  } else if (step.emit) {
    const events = published(step.emit)
    for (const own of heard) {
      own.events.push(...events)
      own.deliver?.()
    }
  }
  await settle()
  const word = text(options.pass)
  if (word !== words.at(-1)) words.push(word)
}
const report = { whose, kept: text(options.file), passed: text(options.pass + ".spent"), words: words.slice(1), sent }
process.stdout.write(JSON.stringify(report) + "\n", () => process.exit(0))
