// serve.mjs: browser.sock, where the shim reaches Playwright MCP embedded in
// the supervisor. A connection says its hello first, within hello_ms, and is
// answered ok or refused with why; an accepted one is the box's one model
// connection, closing the one before it, and is handed to Playwright MCP's
// createConnection over newline-delimited JSON, its context the supervisor's
// browser, every message through the edits on its way: the allowed tools
// alone, and a page's words inside a fence. internal/browser/boxhelper's
// package doc carries the argument.

import { randomBytes } from "node:crypto"
import fsp from "node:fs/promises"
import net from "node:net"

import { LINE_MAX, WORD_MAX, describe, isObject } from "./common.mjs"
import { fence, neutralise, newBoundary } from "./fence.mjs"

// HELLO_MAX bounds a hello, which a few hundred bytes hold.
const HELLO_MAX = 4096

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

// NAME_MAX is how many bytes of a tool name the model sent an Unknown tool
// answer repeats: more than five times the longest the pin lists, 24, so a
// longer name is no tool's, and the model's own bytes come back bounded.
const NAME_MAX = 128

// ALLOWED is every tool the model may call and the only tools it is shown: the
// pinned server's core tools, less browser_run_code_unsafe, which runs code
// in the supervisor's own process with Playwright's API in hand. A list of
// what may pass, since the server also lists and calls by name the tools a
// page registers (WebMCP), and a later pin may add more.
export const ALLOWED = new Set([
  "browser_click",
  "browser_close",
  "browser_console_messages",
  "browser_drag",
  "browser_drop",
  "browser_emulate_media",
  "browser_evaluate",
  "browser_file_upload",
  "browser_fill_form",
  "browser_find",
  "browser_handle_dialog",
  "browser_hover",
  "browser_navigate",
  "browser_navigate_back",
  "browser_network_request",
  "browser_network_requests",
  "browser_press_key",
  "browser_resize",
  "browser_select_option",
  "browser_snapshot",
  "browser_tabs",
  "browser_take_screenshot",
  "browser_type",
  "browser_wait_for",
])

// mcpConfig is Playwright MCP's config for launch: the browser the getter
// hands it, never one it launches or isolates; no capability past the core
// tools; WebMCP off, which this path turns on by default; the browser's
// context shared, so browser_close refuses; and the outputs a model leaves
// unnamed, and each call's bounds, as launch.json states them.
export function mcpConfig(launch) {
  return {
    browser: { browserName: "chromium", isolated: false },
    capabilities: [],
    webmcp: false,
    sharedBrowserContext: true,
    outputDir: launch.output,
    outputMaxSize: launch.mcp.output_max_bytes,
    timeouts: { action: launch.mcp.action_ms, navigation: launch.mcp.navigation_ms },
  }
}

// serve listens on socket, mode 0600, and answers {close, cut, call}: close
// stops it listening, which removes the socket (libuv unlinks a listening
// pipe's path as it closes it), and ends every connection; cut(job, text) cuts
// off the calls in flight on job's model connection, and call(job, tool, args)
// makes one of its own there, bounded at the server's action bound, or answers
// undefined with none (Edits). o is {socket, protocol, helper, helloMs, clock,
// log, state, createConnection, context, config, onModel, onTabs, gate,
// onFlight}: state() is the supervisor's, context() the browser's context,
// config Playwright MCP's; onModel(job) is told a model connection's job as it
// is accepted, undefined as it closes; onTabs(job, action, answer) each
// browser_tabs call that moved the current tab; gate(job, call) is asked of
// each call of an allowed tool; onFlight(job, n, call, failed) told how many are
// in flight, and the one answered, whose answer waits for what it answers.
export async function serve(o) {
  await fsp.rm(o.socket, { force: true })
  const connections = new Set()
  const box = { model: undefined }
  const server = net.createServer((sock) => {
    connections.add(sock)
    sock.on("close", () => connections.delete(sock))
    sock.on("error", () => {})
    hello(o, sock)
      .then((said) => said === undefined || accept(o, sock, said, box))
      .catch((err) => {
        o.log("connection_failed", { error: describe(err) })
        sock.destroy()
      })
  })
  await new Promise((resolve, reject) => {
    server.once("error", reject)
    server.listen(o.socket, () => {
      server.off("error", reject)
      resolve()
    })
  })
  await fsp.chmod(o.socket, 0o600)
  return {
    close: async () => {
      box.model?.close()
      server.close()
      for (const sock of connections) sock.destroy()
    },
    cut: (job, text) => {
      if (box.model?.job === job) box.model.cut(text)
    },
    call: (job, tool, args) => (box.model?.job === job ? box.model.call(tool, args) : Promise.resolve(undefined)),
  }
}

// accept makes sock, whose hello said said, the box's one model connection,
// closing the one before it, and hands it to Playwright MCP through the
// edits. It is the model connection from this call on, before any await, so
// of two hellos accepted together the later one alone stays. Its calls in
// flight are told only while it is: the count of one closed in its place is
// none of the job's, which begins again at none with onModel.
async function accept(o, sock, said, box) {
  const edits = new Edits({
    log: o.log,
    onTabs: (action, answer) => o.onTabs(said.job, action, answer),
    gate: (call) => o.gate(said.job, call),
    onFlight: (n, call, failed) => (box.model === current ? o.onFlight(said.job, n, call, failed) : undefined),
  })
  const transport = new ModelTransport(sock, said.rest, edits, o.log)
  const current = {
    job: said.job,
    mcp: undefined,
    close() {
      sock.destroy()
      void this.mcp?.close().catch(() => {})
    },
    cut: (text) => transport.cut(text),
    call: (tool, args) => transport.call(tool, args, o.clock, o.config.timeouts.action),
  }
  const prior = box.model
  box.model = current
  o.onModel(said.job)
  prior?.close()
  sock.on("close", () => {
    if (box.model !== current) return
    box.model = undefined
    o.onModel(undefined)
  })
  current.mcp = await o.createConnection(o.config, o.context)
  if (sock.destroyed) return void current.mcp.close().catch(() => {})
  o.log("model_connected", { job: said.job })
  await current.mcp.connect(transport)
}

// hello reads sock's hello and answers it: ok, and {job, rest}, the bytes
// after it; or refused (helper_mismatch, bad_hello, not_ready before the first
// launch is served), and undefined, the connection ended. One that says
// nothing in helloMs is closed; one that closes before its first byte is
// ensure looking, and is not logged.
function hello(o, sock) {
  return new Promise((resolve) => {
    const parts = []
    let size = 0
    const answer = (fields) => `${JSON.stringify({ crewlet: "browser-mcp", v: o.protocol, ...fields })}\n`
    const finish = (said) => {
      o.clock.clearTimeout(timer)
      sock.off("data", onData)
      sock.off("close", onClose)
      resolve(said)
    }
    const refuse = (why) => {
      o.log("hello_refused", { refused: why })
      sock.end(answer({ ok: false, refused: why }))
      finish(undefined)
    }
    const timer = o.clock.setTimeout(() => {
      if (size > 0) o.log("hello_timeout", {})
      sock.destroy()
      finish(undefined)
    }, o.helloMs)
    const onClose = () => finish(undefined)
    const onData = (chunk) => {
      const nl = chunk.indexOf(10)
      parts.push(nl < 0 ? chunk : chunk.subarray(0, nl))
      size += chunk.length
      if (nl < 0) {
        if (size > HELLO_MAX) refuse("bad_hello")
        return
      }
      sock.pause()
      const why = judge(o, Buffer.concat(parts).toString("utf8"))
      if (typeof why === "string") return refuse(why)
      sock.write(answer({ ok: true }))
      finish({ job: why.job, rest: chunk.subarray(nl + 1) })
    }
    sock.on("data", onData)
    sock.on("close", onClose)
  })
}

// judge is a hello's refusal, or {job, root}: the shape first, then the
// helper's version, then whether the browser was ever up to be served. One
// during a relaunch is accepted: ensure answers found then, and the context
// getter awaits the relaunch, so refusing it would leave a harness started on
// that answer with no browser for its whole job.
function judge(o, line) {
  let h
  try {
    h = JSON.parse(line)
  } catch {
    return "bad_hello"
  }
  if (
    !isObject(h) ||
    h.crewlet !== "browser-mcp" ||
    h.v !== o.protocol ||
    typeof h.helper !== "string" ||
    !/^[0-9a-f]{16}$/.test(h.helper) ||
    typeof h.job !== "string" ||
    !UUID.test(h.job) ||
    !fileRoot(h.root)
  ) {
    return "bad_hello"
  }
  if (h.helper !== o.helper) return "helper_mismatch"
  if (o.state() === "starting") return "not_ready"
  return { job: h.job, root: h.root }
}

// fileRoot is whether root is an absolute file: URL.
function fileRoot(root) {
  try {
    const u = new URL(root)
    return u.protocol === "file:" && u.pathname.startsWith("/") && u.host === ""
  } catch {
    return false
  }
}

// kind is what a JSON-RPC 2.0 message is, as the server's SDK tells one, or
// undefined for anything else.
function kind(m) {
  if (!isObject(m) || m.jsonrpc !== "2.0") return undefined
  const id = typeof m.id === "string" || Number.isInteger(m.id)
  if (typeof m.method === "string") {
    if (!("id" in m)) return "notification"
    return id ? "request" : undefined
  }
  return id && ("result" in m) !== ("error" in m) ? "response" : undefined
}

// TAB_MOVES is every browser_tabs action that can move which tab is current,
// as the server makes them: new, select and close, but never list.
const TAB_MOVES = new Set(["new", "select", "close"])

// CUT_REASON is the reason a call cut off (cut) is cancelled with toward the
// server, which no model reads, and OWN_REASON one of what attaches that
// passed its bound (own).
const CUT_REASON = "the box cut this call off"
const OWN_REASON = "the box's own call passed its bound"

// Edits is what the supervisor does to one model connection's messages, in
// each one's order of travel (the package doc's edits), with the table of the
// model's requests the server holds and has not answered. onTabs(action,
// answer) is told each browser_tabs call of TAB_MOVES the server answered
// without error, with its result as the server gave it, before any edit;
// gate(call) is asked of each call of an allowed tool, before the table takes
// it, call.tool with call.args, call.fence(text) putting a page's words inside
// the connection's own fence, and a text it answers is the call's answer in the
// server's place; and onFlight(n, call, failed) is told the calls in the table
// each time their number changes, with the call gate was asked of where the
// server's answer took it out, and whether that is an error: a call that ran out
// of time may still act, as may one cut off or cancelled. A promise it answers,
// which never rejects, is what that answer waits for (after).
export class Edits {
  constructor({
    boundary = newBoundary(),
    allowed = ALLOWED,
    log = () => {},
    onTabs = () => {},
    gate = () => undefined,
    onFlight = () => {},
  } = {}) {
    this.boundary = boundary
    this.allowed = allowed
    this.log = log
    this.onTabs = onTabs
    this.gate = gate
    this.onFlight = onFlight
    // pending is each request of the model's handed to the server and not
    // yet answered, by id, as {method}, and a tools/call's {tool, action,
    // asked}, asked what gate was asked of; owned each call of what attaches,
    // apart (own).
    this.pending = new Map()
    this.owned = new Map()
    // flying is the number of calls in the table onFlight was told last.
    this.flying = 0
  }

  // inFlight is the ids of the model's tools/call the server is running: in
  // at its request, out at its answer, at the model's notifications/cancelled
  // for it, after which the server never answers it, or as the connection
  // closes.
  get inFlight() {
    return [...this.pending].filter(([, call]) => call.method === "tools/call").map(([id]) => id)
  }

  // fromModel is what becomes of a message from the model's side: {toServer,
  // toModel}, the messages each way, or {refused} for one that ends the
  // connection: no JSON-RPC message, or a request reusing an id in flight.
  fromModel(m) {
    const k = kind(m)
    if (k === undefined) return { refused: "not_jsonrpc" }
    if (k === "request") {
      if (this.pending.has(m.id) || this.owned.has(m.id)) return { refused: "id_in_flight" }
      const call = { method: m.method }
      if (m.method === "tools/call") {
        const name = m.params?.name
        if (typeof name !== "string" || !this.allowed.has(name)) {
          this.log("tool_refused", {})
          return this.answerInstead(m, { error: { code: -32602, message: `Unknown tool: ${this.named(name)}` } })
        }
        // Playwright's CLI daemon's own channel into a call, read around the
        // tool's schema, which drops every other key it does not declare.
        if (isObject(m.params.arguments) && Object.hasOwn(m.params.arguments, "_meta")) {
          delete m.params.arguments._meta
          this.log("call_meta_dropped", {})
        }
        // What attaches may answer the call in the server's place: the
        // engine speaking, so it is never fenced, never handed on.
        const asked = { tool: name, args: m.params.arguments, fence: (text) => fence(this.boundary, text) }
        const said = this.gate(asked)
        if (typeof said === "string") {
          this.log("call_gated", {})
          return this.answerInstead(m, { result: { content: [{ type: "text", text: said }], isError: true } })
        }
        const action = isObject(m.params.arguments) ? m.params.arguments.action : undefined
        call.tool = name
        call.asked = asked
        if (typeof action === "string") call.action = action
      }
      this.pending.set(m.id, call)
      this.flown()
    } else if (k === "notification" && m.method === "notifications/cancelled") {
      this.pending.delete(m.params?.requestId)
      this.flown()
    }
    return { toServer: [m], toModel: [] }
  }

  // cut is every call in flight cut off with text: each answered toward the
  // model as an error saying it, and cancelled toward the server, which the
  // pinned SDK aborts and answers no more, so the table forgets it and any
  // late answer is dropped as one the model cancelled. {toModel, toServer}.
  cut(text) {
    const toModel = []
    const toServer = []
    for (const id of this.inFlight) {
      this.pending.delete(id)
      toModel.push(JSON.stringify({ jsonrpc: "2.0", id, result: { content: [{ type: "text", text }], isError: true } }))
      toServer.push({ jsonrpc: "2.0", method: "notifications/cancelled", params: { requestId: id, reason: CUT_REASON } })
    }
    if (toModel.length > 0) this.log("calls_cut", { calls: toModel.length })
    this.flown()
    return { toModel, toServer }
  }

  // own is a tools/call of what attaches, never the model's: its id crewlet-
  // and 32 hex digits, kept apart from the model's table, so it is never
  // counted in flight, gated or cut, and its result goes to answer and, for a
  // tab move, to onTabs as a model's does, never to the model; an error, or
  // none, answers undefined. {message, cancel}: the request toward the server,
  // and cancel(), which forgets the call, answers it undefined, and is the
  // cancellation toward the server, or undefined once it was answered.
  own(tool, args, answer) {
    const id = `crewlet-${randomBytes(16).toString("hex")}`
    this.owned.set(id, { tool, action: isObject(args) ? args.action : undefined, answer })
    const cancel = () => {
      const call = this.owned.get(id)
      if (call === undefined) return undefined
      this.owned.delete(id)
      call.answer(undefined)
      return { jsonrpc: "2.0", method: "notifications/cancelled", params: { requestId: id, reason: OWN_REASON } }
    }
    return { message: { jsonrpc: "2.0", id, method: "tools/call", params: { name: tool, arguments: args } }, cancel }
  }

  // flown tells onFlight the calls in flight, where their number changed, and
  // the one the server answered, failed or not, and answers what it answered.
  flown(answered, failed) {
    const n = this.inFlight.length
    if (n === this.flying) return undefined
    this.flying = n
    return this.onFlight(n, answered, failed)
  }

  // answerInstead is the one place a request of the model's is answered in
  // the server's place, with reply, and never handed to it, so it never
  // enters the table.
  answerInstead(m, reply) {
    return { toServer: [], toModel: [JSON.stringify({ jsonrpc: "2.0", id: m.id, ...reply })] }
  }

  // fromServer is what becomes of a message from the server: {toModel,
  // toServer, after}, the lines toward the model, the messages back, and what
  // the lines wait for, if anything. The call is out of the table by then, so
  // a cut answers it no second time.
  fromServer(m) {
    const none = { toModel: [], toServer: [] }
    const k = kind(m)
    if (k === "response") {
      const own = this.owned.get(m.id)
      if (own !== undefined) {
        this.owned.delete(m.id)
        const result = "result" in m && m.result?.isError !== true ? m.result : undefined
        if (own.tool === "browser_tabs" && TAB_MOVES.has(own.action) && result !== undefined) {
          this.onTabs(own.action, result)
        }
        own.answer(result)
        return none
      }
      if (!this.pending.has(m.id)) {
        // One the model cancelled, or none of its requests asked for.
        this.log("answer_dropped", {})
        return none
      }
      const call = this.pending.get(m.id)
      const method = call.method
      const failed = !("result" in m) || m.result?.isError === true
      this.pending.delete(m.id)
      const after = this.flown(call.asked, failed)
      if (call.tool === "browser_tabs" && TAB_MOVES.has(call.action) && !failed) {
        this.onTabs(call.action, m.result)
      }
      let out = m
      if (method === "tools/call") out = "error" in m ? this.callError(m) : this.fenced(m)
      else if (method === "tools/list" && "result" in m) out = this.listed(m)
      return { toModel: this.lines(out, method), toServer: [], after }
    }
    if (k === "request") {
      if (m.method === "roots/list" || m.method === "ping") return { toModel: this.lines(m), toServer: [] }
      this.log("request_refused", { method: m.method.slice(0, WORD_MAX) })
      return { toModel: [], toServer: [{ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: "Method not found" } }] }
    }
    if (k === "notification") {
      switch (m.method) {
        case "notifications/progress": {
          // Nothing fences a progress message, so the model is told how far,
          // never in whose words.
          const { message: _, ...params } = isObject(m.params) ? m.params : {}
          return { toModel: this.lines({ ...m, params }), toServer: [] }
        }
        case "notifications/cancelled":
        case "notifications/tools/list_changed":
          return { toModel: this.lines(m), toServer: [] }
      }
      this.log("notification_dropped", { method: m.method.slice(0, WORD_MAX) })
      return none
    }
    this.log("server_message_dropped", {})
    return none
  }

  // closed forgets every request in flight: the connection ended, and the
  // server answers none of them, each call of what attaches answered
  // undefined.
  closed() {
    this.pending.clear()
    this.flown()
    for (const own of this.owned.values()) own.answer(undefined)
    this.owned.clear()
  }

  // fenced is a tools/call result as the model reads it: each text item
  // inside the connection's fence, each image as it is, any other item
  // dropped, and nothing of the result but those and isError.
  fenced(m) {
    const r = isObject(m.result) ? m.result : {}
    const content = []
    let dropped = 0
    for (const item of Array.isArray(r.content) ? r.content : []) {
      if (item?.type === "text" && typeof item.text === "string") {
        content.push({ type: "text", text: fence(this.boundary, item.text) })
      } else if (item?.type === "image" && typeof item.data === "string" && typeof item.mimeType === "string") {
        content.push({ type: "image", data: item.data, mimeType: item.mimeType })
      } else {
        dropped += 1
      }
    }
    if (dropped > 0) this.log("content_dropped", { items: dropped })
    return { jsonrpc: "2.0", id: m.id, result: { content, ...(r.isError === true ? { isError: true } : {}) } }
  }

  // callError is a tools/call the server answered with an error: its code and
  // its words, neutralised, since no fence wraps them.
  callError(m) {
    const { code, message } = isObject(m.error) ? m.error : {}
    return {
      jsonrpc: "2.0",
      id: m.id,
      error: { code: Number.isInteger(code) ? code : -32603, message: neutralise(this.boundary, String(message ?? "")) },
    }
  }

  // listed is a tools/list result with every tool outside the list removed.
  listed(m) {
    const tools = Array.isArray(m.result?.tools) ? m.result.tools : []
    const shown = tools.filter((tool) => this.allowed.has(tool?.name))
    if (shown.length < tools.length) this.log("tools_hidden", { tools: tools.length - shown.length })
    return { jsonrpc: "2.0", id: m.id, result: { tools: shown } }
  }

  // named is a tool name the model sent, as an Unknown tool answer repeats
  // it: neutralised, then cut to NAME_MAX bytes, never inside a character.
  named(name) {
    const text = neutralise(this.boundary, typeof name === "string" ? name : (JSON.stringify(name) ?? ""))
    let out = ""
    let bytes = 0
    for (const ch of text) {
      bytes += Buffer.byteLength(ch)
      if (bytes > NAME_MAX) break
      out += ch
    }
    return out
  }

  // lines is m as the lines toward the model: past LINE_MAX, an answer to a
  // tools/call is replaced by an error result saying so, an answer to any
  // other request by an error, and anything else is dropped.
  lines(m, method) {
    const text = JSON.stringify(m)
    const n = Buffer.byteLength(text)
    if (n <= LINE_MAX) return [text]
    this.log("answer_too_long", { bytes: n })
    const words = `The browser's answer was ${n} bytes, more than this box passes on. Ask for less: a smaller screenshot or snapshot.`
    if (method === "tools/call") {
      return [JSON.stringify({ jsonrpc: "2.0", id: m.id, result: { content: [{ type: "text", text: words }], isError: true } })]
    }
    if (method !== undefined) return [JSON.stringify({ jsonrpc: "2.0", id: m.id, error: { code: -32603, message: words } })]
    return []
  }
}

// ModelTransport is the server's transport over one model connection:
// newline-delimited JSON of at most LINE_MAX a line, each message through
// edits on its way. A line past the bound, one that is not JSON, or one the
// edits refuse ends the connection.
export class ModelTransport {
  constructor(sock, rest, edits, log) {
    this.sock = sock
    // rest is what came after the hello, read as the first chunk once the
    // server has started, so a message sent with the hello is answered.
    this.rest = rest
    this.parts = []
    this.size = 0
    this.edits = edits
    this.log = log
  }

  async start() {
    this.sock.on("data", (chunk) => this.feed(chunk))
    this.sock.on("close", () => {
      this.edits.closed()
      this.onclose?.()
    })
    this.sock.on("error", (err) => this.onerror?.(err))
    const rest = this.rest
    this.rest = undefined
    this.feed(rest)
    this.sock.resume()
  }

  feed(chunk) {
    let rest = chunk
    for (;;) {
      if (this.sock.destroyed) return
      const nl = rest.indexOf(10)
      if (nl < 0) {
        if (rest.length > 0) this.parts.push(rest)
        this.size += rest.length
        if (this.size > LINE_MAX) this.end("line_too_long")
        return
      }
      const line = Buffer.concat([...this.parts, rest.subarray(0, nl)])
      this.parts = []
      this.size = 0
      rest = rest.subarray(nl + 1)
      if (line.length > LINE_MAX) return this.end("line_too_long")
      if (line.length === 0) continue
      let message
      try {
        message = JSON.parse(line.toString("utf8"))
      } catch {
        return this.end("not_json")
      }
      const out = this.edits.fromModel(message)
      if (out.refused !== undefined) return this.end(out.refused)
      for (const l of out.toModel) void this.write(l)
      for (const m of out.toServer) this.onmessage?.(m)
    }
  }

  end(why) {
    this.log("connection_refused", { refused: why })
    this.sock.destroy()
  }

  // cut cuts off every call in flight with text (Edits), its cancels reaching
  // the server on a later tick, as the edits' other messages to it do.
  cut(text) {
    const out = this.edits.cut(text)
    for (const l of out.toModel) void this.write(l)
    for (const m of out.toServer) queueMicrotask(() => this.onmessage?.(m))
  }

  // call is what attaches calling tool with args on this connection (Edits'
  // own), answered with the server's result, or undefined where it answered an
  // error, the connection was not yet served or closed, or ms passed on clock
  // first, the call then cancelled toward the server.
  call(tool, args, clock, ms) {
    if (this.onmessage === undefined || this.sock.destroyed) return Promise.resolve(undefined)
    return new Promise((resolve) => {
      let timer
      const own = this.edits.own(tool, args, (result) => {
        clock.clearTimeout(timer)
        resolve(result)
      })
      timer = clock.setTimeout(() => {
        const cancel = own.cancel()
        if (cancel === undefined) return
        this.log("own_call_cut", { tool: String(tool).slice(0, NAME_MAX) })
        this.onmessage?.(cancel)
      }, ms)
      queueMicrotask(() => this.onmessage?.(own.message))
    })
  }

  // send is the server's message on its way to the model, through the edits,
  // once what it waits for is done, any other going ahead of it; an answer the
  // edits give the server instead reaches it on a later tick, never inside the
  // send that asked.
  async send(message) {
    const out = this.edits.fromServer(message)
    for (const m of out.toServer) queueMicrotask(() => this.onmessage?.(m))
    if (out.after !== undefined) await out.after
    for (const l of out.toModel) await this.write(l)
  }

  async write(line) {
    if (this.sock.destroyed) return
    if (!this.sock.write(`${line}\n`)) {
      await new Promise((resolve) => {
        this.sock.once("drain", resolve)
        this.sock.once("close", resolve)
      })
    }
  }

  async close() {
    this.sock.destroy()
  }
}
