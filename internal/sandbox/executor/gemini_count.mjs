// crewlet's Gemini CLI count receiver, what a capped run's round cap is counted
// off beside its chat file (docs/concepts/code-sandbox.md, "Gemini CLI"):
//
//   node gemini-count.mjs <port file> <count file>
//
// Listens on 127.0.0.1 under a path token of 256 random bits, writes "<port>
// <token> <pid>" to the port file once it listens, and keeps one line in the
// count file, {"started":true,"requests":N,"undecided":U}, rewritten whole. U
// is the most responses a whole body it could not count may hold; a request
// bearing the token that it could not read whole ends it, exit 3, as a count
// it cannot write does, exit 2, and the run's guard then ends the run. A
// request without the token is refused and changes nothing.
import crypto from "node:crypto"
import fs from "node:fs"
import http from "node:http"
import zlib from "node:zlib"

const [portFile, countFile] = process.argv.slice(2)
if (!portFile || !countFile) {
  process.stderr.write("usage: node gemini-count.mjs <port file> <count file>\n")
  process.exit(64)
}

// RESPONSE is how one api_response record names its event in OTLP's JSON, as
// Gemini CLI's exporter writes every attribute: key, then value. A JSON string
// escapes every quote it holds, so the sequence never occurs inside a value,
// and every occurrence in a well-formed body is one record's attribute. NAME is
// the event's name alone: a body naming it more often than RESPONSE matched
// holds a record in a shape the scan does not read, and is undecided.
const RESPONSE = Buffer.from('{"key":"event.name","value":{"stringValue":"gemini_cli.api_response"}}')
const NAME = Buffer.from("gemini_cli.api_response")

// SIGNALS are the paths under the token Gemini CLI exports to.
const SIGNALS = new Set(["v1/logs", "v1/traces", "v1/metrics"])

const token = Buffer.from(crypto.randomBytes(32).toString("hex"))
let requests = 0
let undecided = 0

// keep writes the count whole: beside, then renamed, so a reader takes the
// last count or this one, never a part. A count not written ends the receiver.
function keep() {
  try {
    fs.writeFileSync(countFile + ".next", JSON.stringify({ started: true, requests, undecided }) + "\n", { mode: 0o600 })
    fs.renameSync(countFile + ".next", countFile)
  } catch (err) {
    process.stderr.write(`crewlet: the round cap's count could not be written to ${countFile}: ${err.message}\n`)
    process.exit(2)
  }
}

// route is whether url bears the token, compared in constant time, and the
// signal it names under it ("" for none).
function route(url) {
  const parts = (url ?? "").split("?", 1)[0].split("/")
  if (parts.length < 2 || parts[0] !== "") return { bearer: false, signal: "" }
  const given = Buffer.from(parts[1])
  const bearer = given.length === token.length && crypto.timingSafeEqual(given, token)
  const named = parts.slice(2).join("/")
  return { bearer, signal: bearer && SIGNALS.has(named) ? named : "" }
}

// Needle counts one needle in a body as it streams, keeping of it only its
// last needle-length-less-one bytes, a copy, so no chunk outlives its count.
class Needle {
  carry = Buffer.alloc(0)
  found = 0
  constructor(needle) {
    this.needle = needle
  }
  add(chunk) {
    const n = this.needle
    // ONLY ONE ACROSS THE EDGE: the carry is too short to hold one, and
    // neither needle can overlap itself.
    if (this.carry.length > 0 && Buffer.concat([this.carry, chunk.subarray(0, n.length - 1)]).includes(n)) this.found++
    for (let at = chunk.indexOf(n); at >= 0; at = chunk.indexOf(n, at + n.length)) this.found++
    const keep = n.length - 1
    const tail = chunk.length >= keep ? chunk.subarray(chunk.length - keep) : Buffer.concat([this.carry, chunk])
    this.carry = Buffer.from(tail.subarray(Math.max(0, tail.length - keep)))
  }
}

// Scan reads a logs body as it streams: its RESPONSE and NAME counts, and
// whether it opens with "{" and closes with "}".
class Scan {
  responses = new Needle(RESPONSE)
  names = new Needle(NAME)
  first = -1
  last = -1
  add(chunk) {
    this.responses.add(chunk)
    this.names.add(chunk)
    for (let i = 0; this.first < 0 && i < chunk.length; i++) if (!space(chunk[i])) this.first = chunk[i]
    for (let i = chunk.length - 1; i >= 0; i--) {
      if (space(chunk[i])) continue
      this.last = chunk[i]
      break
    }
  }
  whole() {
    return this.first === 0x7b && this.last === 0x7d
  }
}

function space(b) {
  return b === 0x20 || b === 0x0a || b === 0x0d || b === 0x09
}

function answer(res, status, headers = {}) {
  res.writeHead(status, { "content-type": "application/json", ...headers })
  res.end(status === 200 ? "{}" : "")
}

// doubt raises the undecided count by n, the most responses a body it read
// whole but could not count may hold: each names the event's name.
function doubt(n) {
  if (n === 0) return
  undecided += n
  keep()
}

// lose ends the receiver once a request bearing the token was not read whole:
// it may have held any number of responses, so the count is no longer known,
// and the run's guard ends the run (geminicountkept.go).
function lose(why) {
  process.stderr.write(`crewlet: the round cap's count receiver could not read an export (${why}), so the ` +
    "run's requests can no longer be counted\n")
  process.exit(3)
}

// refuse answers status, then ends the receiver for why.
function refuse(req, res, status, why, headers = {}) {
  req.resume()
  res.on("close", () => lose(why))
  answer(res, status, headers)
}

// TIMEOUTS, not a connection cap, keep the receiver answering: a cap is a
// count any local process could fill with idle connections, a timeout closes
// each. Headers within 2 s: an export's arrive in its first write over
// loopback. The whole request within 10 s, the OTLP exporter's own timeout, past
// which it gives the export up anyway. Checked every half second.
const server = http.createServer(
  { headersTimeout: 2000, requestTimeout: 10000, connectionsCheckingInterval: 500 },
  (req, res) => {
    const { bearer, signal } = route(req.url)
    if (!bearer) {
      req.resume()
      return answer(res, 404)
    }
    if (signal === "") return refuse(req, res, 404, `a path not exported to, ${req.url.split("/").slice(2).join("/")}`)
    if (req.method !== "POST") return refuse(req, res, 405, `a ${req.method}`, { allow: "POST" })
    const encoding = (req.headers["content-encoding"] ?? "identity").toLowerCase()
    const json = (req.headers["content-type"] ?? "").toLowerCase().startsWith("application/json")
    if (!json || (encoding !== "identity" && encoding !== "gzip")) {
      if (signal !== "v1/logs") {
        req.resume()
        return answer(res, 415)
      }
      return refuse(req, res, 415, `${req.headers["content-type"] ?? "no content type"}, ${encoding}`)
    }
    const body = encoding === "gzip" ? req.pipe(zlib.createGunzip()) : req
    const scan = signal === "v1/logs" ? new Scan() : null
    let over = false
    // A LOGS BODY NOT READ WHOLE (cut off, a gzip that does not inflate) ends
    // the count; any other signal's is dropped.
    const broken = (why) => {
      if (over) return
      over = true
      req.resume()
      if (scan) lose(why)
      if (!res.headersSent) answer(res, 400)
    }
    body.on("error", (err) => broken(err.message))
    req.on("close", () => req.complete || broken("the body was cut off"))
    body.on("data", (chunk) => scan?.add(chunk))
    body.on("end", () => {
      if (over) return
      over = true
      if (scan && !scan.whole()) {
        doubt(scan.names.found)
        return answer(res, 400)
      }
      if (scan) {
        requests += scan.responses.found
        undecided += scan.names.found - scan.responses.found
        if (scan.names.found > 0) keep()
      }
      answer(res, 200)
    })
  },
)

server.listen(0, "127.0.0.1", () => {
  keep()
  try {
    fs.writeFileSync(portFile + ".next", `${server.address().port} ${token} ${process.pid}\n`, { mode: 0o600 })
    fs.renameSync(portFile + ".next", portFile)
  } catch (err) {
    process.stderr.write(`crewlet: the round cap's count receiver could not say where it listens: ${err.message}\n`)
    process.exit(2)
  }
})
for (const sig of ["SIGTERM", "SIGINT", "SIGHUP"]) process.on(sig, () => process.exit(0))
