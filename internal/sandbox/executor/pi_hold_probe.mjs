// pi_hold_probe.mjs WHAT INPUT: plays pi_hold.mjs under node (pihold_internal_test.go)
// and prints what it did, one JSON array.
//
// `jobs`: INPUT is {"pi": PID, "session": ID, "env": {…}, "looks": [LOOK…]}, env
// pi's own environment and each LOOK the
// processes a look finds in a /proc of the probe's own, by pid: parent, group,
// session, start, state, env, cmd; "gone" for one whose files went between two
// reads, "shut" for one whose environment cannot be read. Prints each look's jobs.
//
// `asking`: INPUT is {"hold": {…}, "steps": [STEP…]}. The helper is a stand-in
// and the clock the probe's, so nothing waits. A step is one of:
//   {"jobs": [JOB…]}    what a look finds from now on (null: no /proc)
//   {"rest": true}      the agent comes to rest; its answer is printed as it comes
//   {"word": {do…}}     a line the helper writes
//   {"exit": CODE}      the helper exiting
//   {"note": BOOL}      whether a person's note waits that the run can answer, saying so where it does
//   {"came": true}      a person's note comes in, whatever waits
//   {"noted": true}     a person's note opens the next turn, nothing asked
//   {"turn": true}      the agent takes a turn
//   {"term": true}      a SIGTERM
//   {"stop": true}      pi shutting down
//   {"tick": MS}        time passing
import childProcess from "node:child_process"
import { EventEmitter } from "node:events"
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { syncBuiltinESMExports } from "node:module"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { PassThrough } from "node:stream"
import { mock } from "node:test"
import { pathToFileURL } from "node:url"

const [what, raw] = process.argv.slice(2)
const input = JSON.parse(raw)
const did = []
const load = async () => import(pathToFileURL(resolve("pi_hold.mjs")).href)

async function looks() {
  const { jobsOf } = await load()
  const root = mkdtempSync(join(tmpdir(), "crewlet-proc-"))
  const proc = join(root, "proc")
  const look = jobsOf(input.pi, proc, input.env ?? {})
  for (const [n, processes] of input.looks.entries()) {
    const at = join(root, String(n))
    mkdirSync(at)
    for (const [pid, p] of Object.entries(processes)) {
      const dir = join(at, pid)
      mkdirSync(dir)
      if (p.gone) continue
      const fields = [p.state ?? "S", p.parent, p.group, p.session, ...Array(15).fill(0), p.start, 0]
      writeFileSync(join(dir, "stat"), `${pid} (a) b (c) ${fields.join(" ")}\n`)
      writeFileSync(join(dir, "comm"), "named\n")
      writeFileSync(join(dir, "cmdline"), (p.cmd ?? ["job", pid]).map((word) => word + "\0").join(""))
      if (p.shut) mkdirSync(join(dir, "environ"))
      else writeFileSync(join(dir, "environ"), (p.env ?? []).map((v) => v + "\0").join(""))
    }
    rmSync(proc, { force: true })
    symlinkSync(at, proc)
    did.push(look(input.session))
  }
  rmSync(proc, { force: true })
  did.push(look(input.session))
  rmSync(root, { recursive: true, force: true })
}

async function asks() {
  const immediate = setImmediate
  const settle = async () => {
    for (let i = 0; i < 50; i++) await new Promise((done) => immediate(done))
  }
  mock.timers.enable({ apis: ["setTimeout", "setInterval", "Date"], now: 1_000_000 })
  let helper
  childProcess.spawn = (_file, args) => {
    const child = new EventEmitter()
    child.stdout = new PassThrough()
    child.stdin = new PassThrough()
    child.stdin.on("data", (chunk) => {
      for (const line of String(chunk).split("\n")) if (line !== "") did.push({ line: JSON.parse(line) })
    })
    child.stdin.end = () => did.push({ closed: true })
    did.push({ started: args })
    helper = child
    return child
  }
  syncBuiltinESMExports()
  const { asking } = await load()
  let jobs = []
  let waits = false
  const held = asking({ hold: input.hold, jobs: () => jobs, stepsLeft: () => input.stepsLeft, note: () => waits,
    warn: (line) => did.push({ warned: line }) })
  const own = process.listenerCount("SIGTERM")
  for (const step of input.steps) {
    if (step.jobs !== undefined) jobs = step.jobs
    if (step.rest) held.rest().then((word) => did.push({ rested: word, listeners: process.listenerCount("SIGTERM") - own }))
    if (step.word) helper.stdout.write(JSON.stringify(step.word) + "\n")
    if (step.exit !== undefined) {
      helper.stdout.end()
      helper.emit("close", step.exit, null)
    }
    if (step.note !== undefined) {
      waits = step.note
      if (waits) held.person()
    }
    if (step.came) held.person()
    if (step.noted) held.noted()
    if (step.turn) held.turned()
    if (step.term) process.emit("SIGTERM")
    if (step.stop) held.stop()
    if (step.tick) mock.timers.tick(step.tick)
    await settle()
  }
}

await (what === "jobs" ? looks() : asks())
process.stdout.write(JSON.stringify(did) + "\n", () => process.exit(0))
