// opencode_hold_probe.mjs OPTIONS STEPS: runs the over plugin under node in a run
// that asks the engine, playing its note helper's hold client (hold-stdio)
// against it, and prints what it did (opencodehold_test.go). The count plugin is
// loaded before it, as in every run, unless OPTIONS say `uncounted`, and has counted
// their `spent`. So is the sessions plugin where they hold `sessions`, what OpenCode
// answers of each by its id, its lines kept at `kept`. Its clock is the probe's, so
// nothing waits. A step is one of:
//   {"emit": [EVENT…]}  the server's events
//   {"word": {do…}}     a line the helper writes: a note to give, or the end
//   {"exit": CODE}      the helper exiting, its output closed ("open": its
//                       output not yet read to the end)
//   {"close": CODE}     the exited helper's output closing
//   {"tick": MS}        time passing
//   {"prompt": "fails"} the session refusing the next note ("hangs": never
//                       answering it)
//   {"request": INPUT}  a request about to be made, INPUT its "context" hook's:
//                       held where the hook has not returned
//   {"spent": N}        the count of steps come to N, by those of a session of its own
// After each it waits for nothing but the plugin's own promises to settle.
import { mock } from "node:test"
import childProcess from "node:child_process"
import { existsSync, readFileSync } from "node:fs"
import { syncBuiltinESMExports } from "node:module"
import { resolve } from "node:path"
import { PassThrough } from "node:stream"
import { EventEmitter } from "node:events"
import { pathToFileURL } from "node:url"

const immediate = setImmediate
const closed = (gone, code) => {
  gone.stdout.end()
  gone.emit("close", code, null)
}
const settle = async () => {
  for (let i = 0; i < 50; i++) await new Promise((done) => immediate(done))
}
mock.timers.enable({ apis: ["setTimeout", "setInterval", "Date"], now: 1_000_000 })

const options = JSON.parse(process.argv[2])
const did = []
let helper
let starts = 0
childProcess.spawn = (file, args, opts) => {
  const n = starts++
  const child = new EventEmitter()
  child.stdout = new PassThrough()
  child.stdin = new PassThrough()
  let partial = ""
  child.stdin.on("data", (chunk) => {
    const lines = (partial + chunk).split("\n")
    partial = lines.pop()
    for (const line of lines) did.push({ line: JSON.parse(line), helper: n })
  })
  did.push({ started: { file, args, route: opts?.env?.CREWLET_HOLD_URL ?? null, stdio: opts?.stdio } })
  helper = child
  return child
}
syncBuiltinESMExports()

let takes = []
const heard = []
const subscribe = async function* () {
  const own = { events: [] }
  heard.push(own)
  for (;;) {
    while (own.events.length > 0) yield own.events.shift()
    await new Promise((next) => (own.deliver = next))
  }
}
const emit = (events) => {
  for (const own of heard) {
    own.events.push(...events)
    own.deliver?.()
  }
}
const spend = (requests) => {
  const made = JSON.parse(readFileSync(options.count, "utf8")).requests
  const one = (_, i) => ({ id: `spent_${made + i}`, type: "session.step.ended", data: { sessionID: "ses_spent" } })
  emit(Array.from({ length: requests - made }, one))
}
const load = async (file) => (await import(pathToFileURL(resolve(file)).href)).default
if (options.sessions) {
  const get = async ({ sessionID }) => options.sessions[sessionID]
  const own = { file: options.kept, pass: options.kept + ".pass", tools: "crewlet_", told: [] }
  await (await load("opencode_sessions.js")).setup({ options: own, session: { get, hook: async () => {} }, event: { subscribe } })
}
if (!options.uncounted) await (await load("opencode_count.js")).setup({ options: { file: options.count }, event: { subscribe } })
let before
const plugin = await load("opencode_over.js")
await plugin.setup({
  options,
  event: { subscribe },
  session: {
    hook: async (name, fn) => {
      if (name === "context") before = fn
    },
    prompt: async (note) => {
      did.push({ prompted: note })
      const take = takes.shift()
      if (take === "fails") throw new Error("no")
      if (take === "hangs") await new Promise(() => {})
    },
  },
})
await settle()
if (options.spent) spend(options.spent)
await settle()
for (const step of JSON.parse(process.argv[3])) {
  if (step.emit) emit(step.emit)
  else if (step.word) helper.stdout.write(JSON.stringify(step.word) + "\n")
  else if (step.exit !== undefined) {
    helper.emit("exit", step.exit, null)
    if (!step.open) closed(helper, step.exit)
  } else if (step.close !== undefined) closed(helper, step.close)
  else if (step.tick) mock.timers.tick(step.tick)
  else if (step.prompt) takes.push(step.prompt)
  else if (step.spent) spend(step.spent)
  let made = false
  if (step.request) before(step.request).then(() => (made = true))
  await settle()
  if (step.request) did.push({ held: !made })
  did.push({ word: existsSync(options.file) ? readFileSync(options.file, "utf8") : "" })
}
process.stdout.write(JSON.stringify({ did }) + "\n", () => process.exit(0))
