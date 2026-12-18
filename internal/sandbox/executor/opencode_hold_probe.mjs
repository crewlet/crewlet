// opencode_hold_probe.mjs OPTIONS STEPS: runs the over plugin under node in a run
// that asks the engine, playing its note helper's hold client (hold-stdio)
// against it, and prints what it did (opencodehold_test.go). Its clock is the
// probe's, so nothing waits. A step is one of:
//   {"emit": [EVENT…]}  the server's events
//   {"word": {do…}}     a line the helper writes: a note to give, or the end
//   {"exit": CODE}      the helper exiting
//   {"tick": MS}        time passing
//   {"prompt": "fails"} the session refusing the next note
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
const settle = async () => {
  for (let i = 0; i < 50; i++) await new Promise((done) => immediate(done))
}
mock.timers.enable({ apis: ["setTimeout"] })

const options = JSON.parse(process.argv[2])
const did = []
let helper
childProcess.spawn = (file, args, opts) => {
  const child = new EventEmitter()
  child.stdout = new PassThrough()
  child.stdin = new PassThrough()
  let partial = ""
  child.stdin.on("data", (chunk) => {
    const lines = (partial + chunk).split("\n")
    partial = lines.pop()
    for (const line of lines) did.push({ line: JSON.parse(line) })
  })
  did.push({ started: { file, args, route: opts?.env?.CREWLET_HOLD_URL ?? null, stdio: opts?.stdio } })
  helper = child
  return child
}
syncBuiltinESMExports()

let takes = []
let deliver
const events = []
async function* subscribe() {
  for (;;) {
    while (events.length > 0) yield events.shift()
    await new Promise((next) => (deliver = next))
  }
}
const plugin = (await import(pathToFileURL(resolve("opencode_over.js")).href)).default
await plugin.setup({
  options,
  event: { subscribe },
  session: {
    prompt: async (note) => {
      did.push({ prompted: note })
      if (takes.shift() === "fails") throw new Error("no")
    },
  },
})
await settle()
for (const step of JSON.parse(process.argv[3])) {
  if (step.emit) {
    events.push(...step.emit)
    deliver?.()
  } else if (step.word) helper.stdout.write(JSON.stringify(step.word) + "\n")
  else if (step.exit !== undefined) {
    const gone = helper
    gone.stdout.end()
    gone.emit("exit", step.exit, null)
  } else if (step.tick) mock.timers.tick(step.tick)
  else if (step.prompt) takes.push(step.prompt)
  await settle()
  did.push({ word: existsSync(options.file) ? readFileSync(options.file, "utf8") : "" })
}
process.stdout.write(JSON.stringify({ did }) + "\n", () => process.exit(0))
