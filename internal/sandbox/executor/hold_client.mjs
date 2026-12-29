// The hold client a run's own node script asks the engine through how the run
// ends where its main agent leaves work running, one copy for each such script
// (opencode_over.js, kimi_driver.js, qwen_helper.mjs, pi_hold.mjs,
// copilot_hold.mjs), written beside it in the box (holdclient.go). It runs the note helper's hold client (`-adapter
// hold-stdio`, whose lines internal/notehelper's holdstdio.go gives) for as
// long as the run goes on, and starts it again where it exits: a box that
// never starts one reports nothing, and the engine ends it as silent.
import { spawn } from "node:child_process"

// HOLD_ENV is the variable the helper reads the hold route from, set in its
// environment alone: the route names the run's token.
const HOLD_ENV = "CREWLET_HOLD_URL"

// AGAIN_MS is the pause before a helper that exited with the run going on is
// started again, doubled to AGAIN_MOST_MS.
const AGAIN_MS = 1_000
const AGAIN_MOST_MS = 30_000

// NAME_CHARS bounds what a piece of work is named by in a report, which keeps
// a report within the line the helper reads (holdLineBytes) whatever command a
// shell runs. A name is cut at a word: one the cut runs through is left out
// whole, since the helper redacts what it is sent and a credential cut short
// is no longer recognised.
const NAME_CHARS = 400

// boundedName is name held to NAME_CHARS.
export const boundedName = (name) => {
  if (name.length <= NAME_CHARS) return name
  const cut = name.slice(0, NAME_CHARS + 1)
  return cut.slice(0, Math.max(cut.search(/\s\S*$/), 0)).trimEnd()
}

// toldSteps is the fewest requests a turn that tells a run's agent of ended work takes,
// a call and the answer after it: as many as the engine asks a capped run with
// (internal/sandbox's holdAskSteps).
export const toldSteps = 2

// oneLine is text on one line, its words a space apart: a command line's
// arguments, or a value as a shell splits it into some.
const oneLine = (text) => text.replace(/[\0\s]+/g, " ").trim()

// VALUE_CHARS is the shortest value commandName puts back: a shorter one is as
// likely an ordinary word of the command as the variable.
const VALUE_CHARS = 8

// AS_IS names the variables commandName leaves filled in: paths, no secret
// among them, which an agent mostly types out itself.
const AS_IS = new Set(["HOME", "OLDPWD", "PWD", "SHELL", "_"])

// commandName names a piece of work by line, the command line of its process as
// /proc has it, WITH ITS VARIABLES AS TYPED: a shell has filled them in, and a
// name leaves the box, for the run's record and its page. Each value of env,
// the environment the harness starts its commands with, is its variable again,
// all in one pass, the longest first: one that holds another goes whole, and a
// variable's name put in is not read again. BOUNDED LAST: a value cut short is
// no longer found.
export function commandName(line, env = process.env) {
  const names = new Map()
  for (const [name, set] of Object.entries(env)) {
    const value = oneLine(set)
    if (value.length >= VALUE_CHARS && !AS_IS.has(name) && !names.has(value)) names.set(value, name)
  }
  let command = oneLine(line)
  if (names.size > 0) {
    const values = [...names.keys()].sort((a, b) => b.length - a.length)
    const any = new RegExp(values.map((value) => value.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&")).join("|"), "g")
    command = command.replace(any, (value) => "$" + names.get(value))
  }
  return boundedName(command)
}

// turnOpenings keeps when each turn of a run's main agent opened, for the engine to
// tell what the agent's choice was made for (internal/notehelper's turnage.go). A
// TURN IS FROM REST TO REST, however many requests it makes. of is the opening of
// the turn that work begun at started belongs to, undefined where none is known:
// such work is reported with no turn, which leaves it to the choice, as `dated`
// has it. Every instant is one clock's, the box's, in milliseconds since 1970.
export function turnOpenings() {
  const openings = []
  return {
    // A whole millisecond, whatever the harness wrote: the helper takes no other.
    opened(at = Date.now()) {
      const ms = Math.floor(at)
      if (Number.isFinite(ms) && ms > (openings.at(-1) ?? 0)) openings.push(ms)
    },
    of: (started) => openings.findLast((at) => at <= started),
  }
}

// dated is a piece of work with the opening of the turn that started it.
export const dated = (work, opened) => (opened === undefined ? work : { ...work, turn_opened_ms: opened })

// unheardClock calls lost once a note given to the session has gone unheardMs
// undelivered while not waiting: waiting says whether it waits behind a turn
// of the harness's own (queued behind it, or the agent at work), time that is
// not counted, and may answer a promise; over says the note needs no more
// watching (delivered, or replaced). A note queued behind a long turn is
// waiting, not lost. It looks every twelfth of the bound: a note is given up
// at most 5 s past a minute's bound, for twelve looks a minute, each one call
// of a harness's prompt listing at most.
export function unheardClock({ unheardMs, waiting, over, lost }) {
  const step = unheardMs / 12
  let unheard = 0
  const count = (waits) => {
    if (over()) return
    if (!waits) unheard += step
    if (unheard >= unheardMs) lost()
    else setTimeout(look, step).unref?.()
  }
  const look = () => {
    if (over()) return
    const waits = waiting()
    if (waits instanceof Promise) waits.then(count, () => count(false))
    else count(waits)
  }
  setTimeout(look, step).unref?.()
}

// holdThrough runs the helper for as long as the run goes on, and returns what
// to call when what is reported changes (changed) and when a note is in front
// of the main agent (delivered, its number), which the helper keeps at once.
// report is
// what to send, or null with nothing to ask; say hands a note to the session,
// resolving false where it could not; end is told why once, and nothing is
// asked after; gone, where given, says the run is over and no helper is to be
// started again. tells is whether the harness itself tells its main agent of
// the end of what it left running; where it does not, the engine does. stop ends
// the asking from the run's side.
//
// WHAT ITS CAP LEAVES IS NEWS ONLY AS TOO LITTLE IS LEFT, to be told with or at all: a
// sub-agent the agent rests beside spends it request by request, and each report is
// written to the run's record.
export function holdThrough({ helper, url, tries, report, say, end, gone = () => false, tells = true }) {
  let child
  let sent
  let given = 0
  let over = false
  let again = AGAIN_MS
  // write sends to one helper: an answer goes to the helper that asked, never its
  // replacement, which asked nothing.
  const write = (to, line) => {
    try {
      to.stdin.write(JSON.stringify(line) + "\n")
    } catch {
      // The helper is gone: started again once it closes, which sends the report anew.
    }
  }
  const changed = () => {
    if (over || child === undefined) return
    const now = report()
    const key = JSON.stringify(now, (name, value) => (name === "steps_left" ? Math.min(value, toldSteps) : value))
    if (key === sent) return
    sent = key
    write(child, { report: now })
  }
  const start = () => {
    if (over || gone()) return
    // A helper just started has nothing to ask, as a null report says, so it is
    // sent the report only once there is one.
    sent = "null"
    const mine = spawn(helper, ["-adapter", "hold-stdio", "-hold-env", HOLD_ENV, "-tries", tries, ...(tells ? ["-tells"] : [])], {
      env: { ...process.env, [HOLD_ENV]: url },
      stdio: ["pipe", "pipe", "inherit"],
    })
    child = mine
    let lost = false
    const restart = (why) => {
      if (lost || over || gone()) return
      lost = true
      process.stderr.write(`crewlet: the note helper asking the engine how this run ends ${why}; started again\n`)
      setTimeout(start, again).unref()
      again = Math.min(again * 2, AGAIN_MOST_MS)
    }
    mine.on("error", (err) => restart(`could not run: ${err.message}`))
    // On 'close', not 'exit': its output read to the end, so an `end` it said
    // before exiting is heard rather than raced by a replacement.
    mine.on("close", (code, signal) => restart(`exited (${signal ?? code})`))
    mine.stdin.on("error", () => {})
    // A HELPER STARTED AGAIN is told the newest note delivered, which one that
    // exited may not have kept.
    if (given > 0) write(mine, { delivered: given })
    let partial = ""
    mine.stdout.setEncoding("utf8")
    mine.stdout.on("data", (chunk) => {
      const lines = (partial + chunk).split("\n")
      partial = lines.pop()
      for (const line of lines) {
        let word
        try {
          word = JSON.parse(line)
        } catch {
          continue
        }
        again = AGAIN_MS
        if (word?.do === "end") {
          over = true
          end(typeof word.why === "string" ? word.why : "")
        } else if (word?.do === "say") {
          Promise.resolve()
            .then(() => say(word.say, word.said))
            .then((given) => write(mine, { given: given === true }), () => write(mine, { given: false }))
        }
      }
    })
    changed()
  }
  start()
  const delivered = (number) => {
    if (number <= given) return
    given = number
    if (child !== undefined) write(child, { delivered: number })
  }
  const stop = () => {
    over = true
    child?.stdin.end()
  }
  return { changed, delivered, stop }
}
