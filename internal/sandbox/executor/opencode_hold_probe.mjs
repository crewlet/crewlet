// opencode_hold_probe.mjs OPTIONS STEPS: runs the over plugin under node in a run
// that asks the engine, playing STEPS against it, and prints what it did
// (opencodehold_test.go). Its clock is the probe's, so nothing waits, and so is
// the box's (/proc/uptime, from 1000 s). A step is one of:
//   {"emit": [EVENT…]}                 the server's events
//   {"answer": {status, headers, do…}} the engine's answer to the report in flight
//   {"tick": MS}                       time passing
//   {"prompt": "fails"}                the session refusing the next note
// After each it waits for nothing but the plugin's own promises to settle.
import { mock } from "node:test"
import fs, { existsSync, readFileSync } from "node:fs"
import { syncBuiltinESMExports } from "node:module"
import { resolve } from "node:path"
import { pathToFileURL } from "node:url"

const immediate = setImmediate
const settle = async () => {
  for (let i = 0; i < 50; i++) await new Promise((done) => immediate(done))
}
mock.timers.enable({ apis: ["setTimeout"] })
let uptime = 1000
const read = fs.readFileSync
fs.readFileSync = (file, ...rest) => (file === "/proc/uptime" ? `${uptime.toFixed(2)} 0\n` : read(file, ...rest))
syncBuiltinESMExports()

const options = JSON.parse(process.argv[2])
const did = []
const waiting = []
let takes = []
globalThis.fetch = (url, init) => {
  did.push({ asked: JSON.parse(init.body), at: String(url), method: init.method })
  return new Promise((answer, fail) => waiting.push({ answer, fail }))
}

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
  } else if (step.answer) {
    const { status = 200, headers = {}, ...body } = step.answer
    const asked = waiting.shift()
    if (asked === undefined) did.push({ unasked: step.answer })
    else if (status === 0) asked.fail(new Error("unreachable"))
    else asked.answer(new Response(JSON.stringify(body), { status, headers }))
  } else if (step.tick) {
    uptime += step.tick / 1000
    mock.timers.tick(step.tick)
  }
  else if (step.prompt) takes.push(step.prompt)
  await settle()
  did.push({ word: existsSync(options.file) ? readFileSync(options.file, "utf8") : "" })
}
const tries = existsSync(options.tries ?? "") ? readFileSync(options.tries, "utf8") : ""
process.stdout.write(JSON.stringify({ did, waiting: waiting.length, tries }) + "\n", () => process.exit(0))
