// hold_ask.js — how a run's script in JavaScript asks the engine what to do with
// the work its main agent left running (docs/reference/api-endpoints.md, the hold
// route), written beside each plugin that imports it (holdtries.go). It runs
// under Bun and node alike.
//
// A TRY IS ASKED AGAIN UNTIL IT IS ANSWERED, whatever else comes back: only the
// engine's `end`, or a token it no longer knows (401, 404), ends the run. Each is
// kept in the record the engine reads when no report reaches it
// (Paths.HoldTries): a box that stops trying is taken for gone.

import { readFileSync, renameSync, writeFileSync } from "node:fs"

// ENGINE is the header on every answer of the engine's own: a proxy's 503 has
// none, and says nothing of the engine's state.
const ENGINE = "x-crewlet-engine"

// CALL_MS bounds one request, and BEAT_MS is the longest between two whatever is
// answered: a box silent for three is ended (sandbox.HoldBeat).
const CALL_MS = 30_000
const BEAT_MS = 300_000

// FIRST_MS is the pause after a try nothing answered, doubled to MOST_MS.
const FIRST_MS = 1_000
const MOST_MS = 30_000

// clock is holdClock's reading (holdtries.go), by its rule.
const clock = () => {
  try {
    return readFileSync("/proc/uptime", "utf8").split(" ")[0]
  } catch {
    return String(Math.floor(Date.now() / 1000))
  }
}

// askHold asks at url for as long as the run goes on, and returns what to call
// when what is reported changes. report is what to send, or null with nothing to
// ask; say puts a note in front of the main agent, false where it could not; end
// is told why once, and nothing is asked after.
export function askHold({ url, tries, report, say, end }) {
  let changed = false
  let wake = () => {}
  let away = "-"
  let rested = "-"
  let unkept = false

  // pause is ms, or for good with none, cut short by a change where early.
  const pause = (ms, early) =>
    new Promise((resolve) => {
      if (early && changed) return resolve()
      let timer
      const done = () => {
        clearTimeout(timer)
        wake = () => {}
        resolve()
      }
      if (ms !== undefined) timer = setTimeout(done, ms)
      if (early) wake = done
    })

  // keep records one try: a beat's (working) never counts as made at rest.
  const keep = (status, turnedAway, working) => {
    const now = clock()
    if (turnedAway) away = now
    if (!working) rested = now
    try {
      writeFileSync(tries + ".next", `${now} ${away} ${status} ${rested}\n`)
      renameSync(tries + ".next", tries)
    } catch (err) {
      if (!unkept) process.stderr.write(`crewlet: when this run last reported could not be kept in ${tries}: ${err.message}\n`)
      unkept = true
    }
  }

  // ask makes one try: its status, 0 for no answer, and what was answered.
  const ask = async (body) => {
    let status = 0
    let turnedAway = false
    let answer
    let after = 0
    try {
      const response = await fetch(url, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(body),
        signal: AbortSignal.timeout(CALL_MS),
        timeout: false, // Bun's own idle deadline, off: CALL_MS bounds it
      })
      status = response.status
      turnedAway = (status === 502 || status === 503) && response.headers.get(ENGINE) === "1"
      after = Number(response.headers.get("retry-after")) * 1000
      const text = await response.text()
      if (response.ok) answer = JSON.parse(text)
    } catch {
      // Asked again by what follows.
    }
    keep(status, turnedAway, body.working === true)
    return { status, answer, after: after > 0 ? Math.min(after, BEAT_MS) : 0 }
  }

  const run = async () => {
    let wait = 0
    for (;;) {
      changed = false
      const body = report()
      if (body === null) {
        await pause(undefined, true)
        continue
      }
      const { status, answer, after } = await ask(body)
      const told = answer?.do
      if (told === "end" || status === 401 || status === 404) {
        end(told === "end" && typeof answer.why === "string" ? answer.why : "")
        return
      }
      const said = told !== "say" || (await say(answer.say, answer.said))
      if ((told === "say" || told === "hold") && said) {
        wait = 0
        const next = Number(answer.wait_seconds) * 1000
        await pause(next > 0 ? Math.min(next, BEAT_MS) : BEAT_MS, true)
        continue
      }
      wait = wait === 0 ? FIRST_MS : Math.min(wait * 2, MOST_MS)
      await pause(after || wait, false)
    }
  }
  run()
  return () => {
    changed = true
    wake()
  }
}
