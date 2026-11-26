// crewlet.count — the plugin a capped OpenCode run's server loads so the
// run's model requests are counted for its turn cap: each request its server
// answered, every session's, a subagent's and a compaction's included, as the
// server's own `session.usage.updated` event says it (measured on 2.3.2
// against a stand-in: one an answered request, a request retried after a 429
// or a 500 once). It keeps the count as one line rewritten whole (beside it,
// then renamed), {"started":true,"requests":N}, the same size however many
// requests the run makes, written as it loads so a capped run whose requests
// were never counted reads as such, and gone on from by a server started again.
//
// The engine embeds this file (opencodecountplugin.go) and writes it as index.js
// in a directory of its own, which the run's configuration names with the
// counter's path as its `file` option. Its one import is node's own fs.

import { readFileSync, renameSync, writeFileSync } from "node:fs"

export default {
  id: "crewlet.count",
  async setup(ctx) {
    const file = ctx?.options?.file
    if (typeof file !== "string" || file === "") return undefined
    let requests = 0
    try {
      const kept = JSON.parse(readFileSync(file, "utf8"))
      if (kept?.started === true && Number.isSafeInteger(kept.requests) && kept.requests >= 0) requests = kept.requests
    } catch {
      // None yet: the count starts at 0.
    }
    const keep = () => {
      try {
        writeFileSync(file + ".next", JSON.stringify({ started: true, requests }) + "\n")
        renameSync(file + ".next", file)
      } catch {
        // Said by the count: a count never written is requests it reads as missing.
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
