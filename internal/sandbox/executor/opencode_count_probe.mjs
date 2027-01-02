// The probe opencodecountplugin_test.go drives the OpenCode count plugin with: the
// plugin the engine embeds, imported from where a run's configuration names
// it (argv[2]), set up against a stand-in of the context OpenCode hands a
// plugin with argv[3] (JSON) as its options and an event subscription that
// yields argv[4] (a JSON list of events) and then ends. A list of lists sets up
// one instance a list, each after the first from the module imported afresh,
// as a server running several instances may. It waits for every instance to
// read its events and prints one JSON object: `file`, what the record it
// names holds ("" where it names none). Where the options hold `sessions`, what
// OpenCode answers of each by its id, the sessions plugin is loaded first, as in
// every run, hears nothing and keeps its lines at `spent` and, of a pass, beside
// it. Nothing here decides anything.

import { resolve } from "node:path"
import { pathToFileURL } from "node:url"
import { readFileSync } from "node:fs"

const url = pathToFileURL(process.argv[2]).href
const options = JSON.parse(process.argv[3])
const given = JSON.parse(process.argv[4])
const streams = given.length > 0 && Array.isArray(given[0]) ? given : [given]
const reads = []
if (options.sessions) {
  const sessions = (await import(pathToFileURL(resolve("opencode_sessions.js")).href)).default
  await sessions.setup({
    options: { file: options.spent, pass: options.spent + ".pass", tools: "crewlet_", told: [] },
    session: { get: async ({ sessionID }) => options.sessions[sessionID], hook: async () => {} },
    event: { subscribe: () => (async function* () { await new Promise(() => {}) })() },
  })
}
for (const [i, events] of streams.entries()) {
  const plugin = (await import(i === 0 ? url : `${url}?instance=${i}`)).default
  let served = false
  let done
  const read = new Promise((resolve) => {
    done = resolve
  })
  await plugin.setup({
    options,
    session: { hook: async () => {} },
    event: {
      subscribe() {
        if (served) return (async function* () {})()
        served = true
        return (async function* () {
          for (const event of events) yield event
          done()
        })()
      },
    },
  })
  // The generator resumes past its last event only once the plugin has read
  // it; a plugin given no file subscribes to nothing.
  if (served) reads.push(read)
}
await Promise.all(reads)
let file = ""
try {
  file = typeof options.file === "string" ? readFileSync(options.file, "utf8") : ""
} catch {
  file = ""
}
process.stdout.write(JSON.stringify({ file }) + "\n")
process.exit(0)
