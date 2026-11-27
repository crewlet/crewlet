// crewlet.count — the plugin a capped OpenCode run's server loads so its model
// requests are counted for its turn cap: one for each `session.usage.updated`
// the server emits, every session's (measured on 2.3.2: one an answered request,
// a retried one once). It keeps the count as one line rewritten whole,
// {"started":true,"requests":N,"undecided":0}, written as it loads, so a capped
// run that never loaded it reads as such (docs/concepts/code-sandbox.md,
// "OpenCode"; opencodecountplugin.go). A count it cannot write ends the server,
// marked beside the counter (.lost), failing the run. The engine writes
// this file as index.js in a directory its configuration names, the counter's
// path as the `file` option.

import { renameSync, writeFileSync } from "node:fs"

export default {
  id: "crewlet.count",
  async setup(ctx) {
    const file = ctx?.options?.file
    if (typeof file !== "string" || file === "") return undefined
    let requests = 0
    const keep = () => {
      try {
        writeFileSync(file + ".next", JSON.stringify({ started: true, requests, undecided: 0 }) + "\n")
        renameSync(file + ".next", file)
      } catch (err) {
        const why = `crewlet: the round cap's count could not be written to ${file}: ${err.message}\n`
        try {
          writeFileSync(file + ".lost", why)
        } catch {
          // Said by the run all the same: its server ends below, and its client with it.
        }
        process.stderr.write(why)
        process.exit(2)
      }
    }
    keep()
    // LISTENS FOR THE SERVER'S WHOLE LIFE, subscribing again after a pause
    // where the subscription ends unasked. setup does not wait on it: OpenCode
    // holds every prompt until each plugin's setup has resolved.
    const listen = async () => {
      let wait = 100
      for (;;) {
        try {
          for await (const event of ctx.event.subscribe({})) {
            wait = 100
            if (event?.type !== "session.usage.updated") continue
            requests++
            keep()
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
