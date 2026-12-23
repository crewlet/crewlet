// The stand-in of Copilot's extension SDK copilotpoint_internal_test.go runs
// the question's extension against: installed by the suite as
// `node_modules/@microsoft/copilot-sdk/extension.mjs` above the home the
// question starts Copilot in, so the extension's one import resolves here. It
// answers what the `session` file of the box's home says, and, as Copilot
// 1.0.129 does, says nothing of a session whose tools were not read, nor of
// limits other than the session's own.

import { readFileSync } from "node:fs"

const says = JSON.parse(readFileSync(process.env.HOME + "/session", "utf8"))

export async function joinSession() {
  let ready = false
  return {
    rpc: {
      tools: {
        async initializeAndValidate() {
          if (says.refuses) throw new Error(says.refuses)
          ready = true
        },
      },
      metadata: {
        async contextInfo({ promptTokenLimit, outputTokenLimit }) {
          return { contextInfo: ready && promptTokenLimit === 0 && outputTokenLimit === 0 ? says.context : null }
        },
      },
      model: {
        async getCurrent() {
          return says.current
        },
        async list() {
          return { list: says.models }
        },
      },
    },
  }
}
