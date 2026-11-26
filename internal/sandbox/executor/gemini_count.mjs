// crewlet's Gemini CLI count receiver: what a capped run's round cap is counted
// off beside its chat file (gemini.go, geminiCountStart; countkept.go). Gemini
// CLI exports its own telemetry here over OTLP/HTTP JSON instead of to a file,
// which grew by about 128 KB a request (measured on 0.70.0): every request's
// system instructions and tool definitions. Plain node, no imports beyond its
// own: Gemini CLI needs node, so every box that runs it has one.
//
//   node gemini-count.mjs <port file> <count file>
//
// Listens on 127.0.0.1, at a port the system picks, under a path token of 256
// random bits, and writes "<port> <token> <pid>" to the port file (beside it,
// then renamed) once it listens. Each POST to /<token>/v1/logs is counted as it
// streams in, never held: the log records whose event.name is
// gemini_cli.api_response (one an answered request, every model's), committed
// only once the whole body has arrived as one JSON object. Traces and metrics
// are read and dropped. The count file holds one line, {"started":true,
// "requests":N}, rewritten whole after each commit, and a receiver started over
// it goes on from its count. Anything else is answered 404 (another path, the
// token compared in constant time) or 405 (another method) and counts nothing.
// A count it cannot write ends it, exit 2: the run's guard then ends the run.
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
// and every occurrence in a well-formed body is one record's attribute.
const RESPONSE = Buffer.from('{"key":"event.name","value":{"stringValue":"gemini_cli.api_response"}}')

// SIGNALS are the paths under the token Gemini CLI exports to.
const SIGNALS = new Set(["v1/logs", "v1/traces", "v1/metrics"])

const token = Buffer.from(crypto.randomBytes(32).toString("hex"))
let requests = 0
try {
  const kept = JSON.parse(fs.readFileSync(countFile, "utf8"))
  if (kept?.started === true && Number.isSafeInteger(kept.requests) && kept.requests >= 0) requests = kept.requests
} catch {
  // None yet: the count starts at 0.
}

// keep writes the count whole: beside, then renamed, so a reader takes the
// last count or this one, never a part. A count not written ends the receiver.
function keep() {
  try {
    fs.writeFileSync(countFile + ".next", JSON.stringify({ started: true, requests }) + "\n", { mode: 0o600 })
    fs.renameSync(countFile + ".next", countFile)
  } catch (err) {
    process.stderr.write(`crewlet: the round cap's count could not be written to ${countFile}: ${err.message}\n`)
    process.exit(2)
  }
}

// signal is the signal path req names under the token, "" for none.
function signal(url) {
  const [pathname] = (url ?? "").split("?", 1)
  const parts = pathname.split("/")
  if (parts.length !== 4 || parts[0] !== "") return ""
  const given = Buffer.from(parts[1])
  if (given.length !== token.length || !crypto.timingSafeEqual(given, token)) return ""
  const named = parts[2] + "/" + parts[3]
  return SIGNALS.has(named) ? named : ""
}

// Scan counts RESPONSE in a body as it streams, keeping of it only the last
// needle's length less one, a copy, so no chunk outlives its own count; and
// whether the body opens with "{" and closes with "}".
class Scan {
  carry = Buffer.alloc(0)
  found = 0
  first = -1
  last = -1
  add(chunk) {
    // ONLY ONE ACROSS THE EDGE: the carry is too short to hold one, and the
    // needle cannot overlap itself.
    if (this.carry.length > 0 && Buffer.concat([this.carry, chunk.subarray(0, RESPONSE.length - 1)]).includes(RESPONSE)) {
      this.found++
    }
    for (let at = chunk.indexOf(RESPONSE); at >= 0; at = chunk.indexOf(RESPONSE, at + RESPONSE.length)) this.found++
    const keep = RESPONSE.length - 1
    const tail = chunk.length >= keep ? chunk.subarray(chunk.length - keep) : Buffer.concat([this.carry, chunk])
    this.carry = Buffer.from(tail.subarray(Math.max(0, tail.length - keep)))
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

const server = http.createServer((req, res) => {
  const named = signal(req.url)
  if (named === "") {
    req.resume()
    return answer(res, 404)
  }
  if (req.method !== "POST") {
    req.resume()
    return answer(res, 405, { allow: "POST" })
  }
  const encoding = (req.headers["content-encoding"] ?? "identity").toLowerCase()
  const json = (req.headers["content-type"] ?? "").toLowerCase().startsWith("application/json")
  if (!json || (encoding !== "identity" && encoding !== "gzip")) {
    req.resume()
    return answer(res, 415)
  }
  const body = encoding === "gzip" ? req.pipe(zlib.createGunzip()) : req
  const scan = named === "v1/logs" ? new Scan() : null
  let failed = false
  const fail = () => {
    if (failed) return
    failed = true
    req.resume()
    if (!res.headersSent) answer(res, 400)
  }
  body.on("error", fail)
  req.on("close", () => req.complete || fail())
  body.on("data", (chunk) => scan?.add(chunk))
  body.on("end", () => {
    if (failed) return
    if (scan && !scan.whole()) return answer(res, 400)
    if (scan && scan.found > 0) {
      requests += scan.found
      keep()
    }
    answer(res, 200)
  })
})

// A FEW CONNECTIONS AT ONCE: Gemini CLI holds one an exporter, three in all.
server.maxConnections = 16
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
