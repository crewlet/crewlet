// The stand-in of Copilot's extension SDK copilot_steer_internal_test.go drives
// the notes extension with: installed by the suite as
// `node_modules/@microsoft/copilot-sdk/extension.mjs` beside the extension the
// engine renders, so the extension's one import resolves here. Nothing here
// decides anything: the suite plays the session's events and hooks over this
// probe's stdin and judges what the extension did from the notes route's
// requests and these reports.
//
// Commands, one JSON object a line on stdin:
//   {"op":"event","event":E}            a session event to every handler
//   {"op":"hook","name":N,"input":I}    call the extension's hook N
//   {"op":"held","kinds":[...]}         the events session.getEvents answers from now on
//   {"op":"hold-sends"}                 sends wait, once reported, for…
//   {"op":"release-sends","fail":F}     …this, failing where F is true
//   {"op":"hold-logs"}                  logs wait, once reported, for…
//   {"op":"release-logs"}               …this
//   {"op":"tasks","tasks":[...]}        the background work rpc.tasks.list answers from now on
//   {"op":"extensions","extensions":[...]}  the extensions rpc.extensions.list answers from now on
//
// Reports, one JSON object a line on stdout: `joined` (the hooks registered),
// `holding` (hold-sends applied), `send` (the options the extension passed),
// `reload` (rpc.mcp.reload), `abort`, `log` (message, level), `hooked` (name, output), `error`, and
// `register`, `cancel` (the task's id) and `complete` for the rpc.tasks calls.

import { createInterface } from "node:readline"

const report = (fields) => process.stdout.write(JSON.stringify(fields) + "\n")
const handlers = []
let hooks = {}
let held = null
let logs = null // what the answers of session.log wait for
let kinds = null // null: a Copilot that does not answer what it holds
let work = []
let extensions = null // null: a Copilot that does not say which it runs
let client = null // the client task registered

const session = {
  on(handler) {
    handlers.push(handler)
    return () => {}
  },
  async send(options) {
    report({ op: "send", input: options })
    if (held !== null && !(await held.promise)) throw new Error("the probe failed this send")
    return "message-" + handlers.length
  },
  async getEvents() {
    if (kinds === null) throw new Error("the probe holds no answer")
    return kinds.map((type) => ({ type }))
  },
  async abort() {
    report({ op: "abort" })
  },
  async log(message, options) {
    report({ op: "log", message, level: options?.level ?? "info" })
    await logs?.promise
  },
  rpc: {
    mcp: {
      async reload() {
        report({ op: "reload" })
      },
    },
    extensions: {
      async list() {
        if (extensions === null) throw new Error("the probe holds no answer")
        return { extensions }
      },
    },
    tasks: {
      async list() {
        return { tasks: client === null ? work : [...work, client] }
      },
      async register(task) {
        report({ op: "register" })
        client = { id: "client-1", type: "client", status: "running", sequence: 1, description: task.description }
        return { task: client }
      },
      async cancel({ id }) {
        report({ op: "cancel", message: id })
        for (const t of work) if (t.id === id) t.status = "cancelled"
      },
      async update({ update }) {
        report({ op: "complete", message: update.kind })
        client.status = update.kind
      },
    },
  },
}

// A COPILOT WITH NO rpc.mcp, or one whose reload fails.
if (process.env.PROBE_RELOAD === "none") delete session.rpc.mcp
if (process.env.PROBE_RELOAD === "fails") session.rpc.mcp.reload = async () => Promise.reject(new Error("no reload"))

async function hook(name, input) {
  try {
    const output = await hooks[name]?.(input, { sessionId: "probe" })
    report({ op: "hooked", name, output: output ?? null })
  } catch (error) {
    report({ op: "error", message: String(error?.stack ?? error) })
  }
}

export async function joinSession(config) {
  hooks = config?.hooks ?? {}
  report({ op: "joined", hooks: Object.keys(hooks).sort() })
  listen()
  return session
}

let listening = false
function listen() {
  if (listening) return
  listening = true
  ;(async () => {
    for await (const line of createInterface({ input: process.stdin })) {
      if (line.trim() === "") continue
      try {
        const command = JSON.parse(line)
        if (command.op === "event") for (const h of handlers) h(command.event)
        if (command.op === "held") kinds = command.kinds
        if (command.op === "tasks") work = command.tasks
        if (command.op === "extensions") extensions = command.extensions
        if (command.op === "hold-sends") {
          let open
          held = { promise: new Promise((resolve) => (open = resolve)), open: (pass) => open(pass) }
          report({ op: "holding" })
        }
        if (command.op === "release-sends") {
          const h = held
          held = null
          h?.open(command.fail !== true)
        }
        if (command.op === "hold-logs") logs = Promise.withResolvers()
        if (command.op === "release-logs") logs.resolve()
        // NOT AWAITED HERE, so a hook waiting on a held send leaves the
        // probe reading the command that releases it.
        if (command.op === "hook") hook(command.name, command.input)
      } catch (error) {
        report({ op: "error", message: String(error?.stack ?? error) })
      }
    }
    process.exit(0)
  })()
}
