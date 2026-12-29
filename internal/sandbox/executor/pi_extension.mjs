// crewlet: the extension every Pi run loads with `-e`, written into the run's
// box with the run's own settings in place of the `config` placeholder below
// (pi.go, Pi.WriteConfig; pisteer.go, piExtension). It imports Node's own
// `node:path`, `node:fs`, `node:util` and `node:child_process`, and
// pi_hold.mjs from beside it, runs in the pi process, and writes one file:
// what the agent left running as pi shut down.
//
// WHAT IT DOES, each from the settings it is written with:
//   - registers the seat's MCP servers (the tool bridge's), declared to the
//     model by name (`exposure: "direct"`), and at the first turn fails the run
//     LOUDLY where one it must hold offers no tool: pi starts a run whose server
//     is unreachable or refuses its token silently, with the tools absent; or
//     where an mcp.json entry (the home's or the repository's) shares one's
//     name, which pi would use in its place; and before every request where
//     a settings file's codemode mode leaves its tools out of the request;
//   - adds the seat's standing instructions as a prompt section of its own,
//     after pi's own prompt;
//   - adds the instructions of the checkouts there at launch as a context file
//     of the run's own, right behind the agent directory's (pirepo.go);
//   - ends a run that continues a session before its first request where pi
//     holds no message of it, which pi would answer in without a word;
//   - holds the run to its turn cap: every turn_start is one model request,
//     and the one past the cap is aborted before its request is sent;
//   - polls the notes route while the agent works and hands every note it
//     admitted to the run at pi's own step boundaries (turn_end, and
//     agent_before_settle as the run is about to finish) as a custom message
//     carrying the note's inbox id, which pi records and never sends; the
//     runner confirms a note off that record (pitranscript.go), so this posts
//     no read;
//   - asks the engine, as the agent finishes with commands of its own still
//     running, what becomes of them, and holds the run for its answer
//     (pi_hold.mjs), whose notes it hands over as a custom message too;
//   - reports each load of one of the run's own skills (a `read` of its
//     SKILL.md) to the skill route, awaited before the model sees the file;
//   - records the context pi reports at each turn's end;
//   - records what a branch summary spent, which pi's stream leaves out;
//   - hands a checkout cloned during the run its instructions and skills:
//     after each tool call it runs the note helper's pi-nested adapter and
//     adds what it prints to that tool's result (pirepo.go).
// What it records for the runner is a `custom` session entry (pi.appendEntry),
// which pi prints on its JSON stream and never sends to the model.
//
// Bounded, paced and refused as opencode_steer.js: every request is bounded,
// a failure waits a second doubling to thirty, an empty answer is never
// followed sooner than a second after its poll began, and a 401 or 404 ends
// that route's requests for the rest of the run.

import { execFile } from "node:child_process"
import { readFileSync, writeFileSync } from "node:fs"
import { dirname, resolve } from "node:path"
import { promisify } from "node:util"

import { asking, jobsOf } from "./pi_hold.mjs"

const execFileAsync = promisify(execFile)

// config is the run's, written over the placeholder by the runner; null in
// the file as embedded, where the extension does nothing.
const config = /*crewlet:config*/ null

// The custom types this extension records and hands over (pisteer.go).
const noteType = "crewlet-note"
const holdType = "crewlet-hold"
const armedType = "crewlet-armed"
const capType = "crewlet-cap"
const bridgeType = "crewlet-bridge"
const contextType = "crewlet-context"
const branchType = "crewlet-branch"

// The prompt section the seat's standing instructions are added under.
const section = "crewlet"

// pollAbortMs bounds one poll: the route holds an empty one ten seconds
// (internal/api/mcpbridge, pollHold), and the same again is room for a relay.
const pollAbortMs = 20_000
// reportAbortMs bounds one skill report, which the model's next request waits on.
const reportAbortMs = 5_000
const backoffFirstMs = 1_000
const backoffMostMs = 30_000
const pollFloorMs = backoffFirstMs

export default function (pi) {
  if (config === null || typeof config !== "object") return
  arm(pi, config)
}

function arm(pi, { servers, required, system, notes, cap, skills, skillURL, listed, mcpFiles, settingsFiles, checkouts, sections, agentDir, record, hold, left }) {
  let batch = null // the tool calls in flight, as the tool_result handler says
  for (const s of Array.isArray(servers) ? servers : []) pi.registerMcpServer(s.name, s.config)
  const polling = typeof notes === "string" && notes !== ""
  const capped = Number.isSafeInteger(cap) && cap > 0
  const skillFiles = skills !== null && typeof skills === "object" ? skills : {}
  const reporting = typeof skillURL === "string" && skillURL !== ""

  // IN MEMORY ALONE, which holds because this process is the run's: a note
  // admitted and not yet handed over is lost with it, and the route serves an
  // unconfirmed note again to the next run.
  const life = new AbortController()
  let gate = null
  let cursor = 0
  const waiting = []
  const admitted = new Set()
  let turns = 0
  let armed = false
  let checked = false
  let stopped = false
  let skillsRefused = false

  // THE SESSION'S ID IS PI'S MARK on every command it runs, read as it is now.
  let session = ""
  const look = jobsOf(process.pid)
  const jobs = () => (session === "" ? [] : look(session))
  const held = hold !== null && typeof hold === "object" ? asking({
    hold,
    jobs,
    stepsLeft: () => (capped ? Math.max(0, cap - turns) : undefined),
    note: () => answerable(),
    warn: (line) => process.stderr.write("crewlet: " + line + "\n"),
  }) : null
  let called = false // whether the request under way called a tool
  let settling = false // whether pi asked, this run, before it settled
  let completed = false // whether the last turn completed

  const open = () => {
    if (!polling || gate !== null || life.signal.aborted || stopped) return
    gate = new AbortController()
    quietly(poll(gate.signal))
  }
  const close = () => {
    if (gate === null) return
    gate.abort()
    gate = null
  }

  const poll = async (gated) => {
    let wait = 0
    while (!gated.aborted && !life.signal.aborted) {
      const began = Date.now()
      const past = cursor
      const answer = await call("GET", notes + "/notes?after=" + cursor, undefined, pollAbortMs, life.signal, gated)
      if (answer.refused) {
        life.abort()
        return
      }
      if (answer.ok && admit(answer.text)) {
        wait = 0
        const early = pollFloorMs - (Date.now() - began)
        if (cursor === past && early > 0) await sleep(early, life.signal, gated)
        continue
      }
      if (gated.aborted || life.signal.aborted) return
      wait = wait === 0 ? backoffFirstMs : Math.min(wait * 2, backoffMostMs)
      await sleep(wait, life.signal, gated)
    }
  }

  // admit keeps each note of one answer, oldest first, moving the cursor past
  // it: false for an answer that is no list of well-formed notes.
  const admit = (text) => {
    let list
    try {
      list = JSON.parse(text)?.notes
    } catch {
      return false
    }
    if (!Array.isArray(list)) return false
    for (const note of list) {
      if (!wellFormed(note)) return false
      if (note.seq <= cursor) continue
      if (!admitted.has(note.inbox)) {
        admitted.add(note.inbox)
        waiting.push(note)
        held?.person()
      }
      cursor = Math.max(cursor, note.seq)
    }
    return true
  }

  // answerable is whether a person's note waits that the run can still answer: once it
  // has made every model request its cap allows, a note handed over would need one more,
  // which the cap refuses. It waits for the run's review.
  const answerable = () => waiting.length > 0 && !(capped && turns >= cap)

  // handOver is every admitted note as the entries a boundary appends.
  const handOver = () =>
    waiting.splice(0).map((note) => ({
      type: "custom_message",
      customType: noteType,
      content: note.message,
      display: false,
      details: { inbox: note.inbox },
    }))

  // stop ends the run here: the entry that says why, a line in its error
  // stream, then the abort, which no request follows.
  const stop = (ctx, type, data, line) => {
    stopped = true
    close()
    pi.appendEntry(type, data)
    process.stderr.write("crewlet: " + line + "\n")
    ctx.abort()
  }

  // PI STARTS AN EMPTY SESSION FROM A FILE THAT IS GONE OR EMPTY, under an id of
  // its own, and leaves out entries of a kind it does not know (1.6.0 and
  // 1.11.0). Asked as pi starts, before it prints a line, and once: a session
  // opened later is the run's own doing. A pi that does not answer is let be.
  let asked = false
  pi.on("session_start", (_event, ctx) => {
    session = ctx?.sessionManager?.getSessionId?.() ?? ""
    if (asked) return
    asked = true
    const continues = continued(record)
    if (continues === "" || !holdsNothing(ctx.sessionManager, continues)) return
    process.stderr.write("crewlet: Pi holds no message of the session this run continues: " + continues + "\n")
    process.exit(1)
  })
  pi.on("before_agent_start", (event) => {
    if (typeof system === "string" && system !== "") event.systemPromptOptions.sections[section] = system
    addSections(event.systemPromptOptions.contextFiles, sections, agentDir)
    if (!armed) {
      armed = true
      pi.appendEntry(armedType, {})
    }
  })
  pi.on("agent_start", () => open())
  pi.on("agent_settled", () => {
    close()
    // A PI THAT SETTLES WITHOUT ASKING, or without waiting for the answer, ends
    // the run as one that asks nothing does. It is judged by what it does.
    const unasked = held !== null && !stopped && completed && !settling && (jobs() ?? []).length > 0
    if (held?.resting() || unasked) {
      process.stderr.write("crewlet: this Pi does not wait for an extension as its run ends (agent_before_settle), " +
        "so what the agent left running ends with the run, its agent not asked\n")
    }
    settling = false
  })
  pi.on("session_shutdown", () => {
    life.abort()
    close()
    held?.stop()
    sayLeft()
  })

  // sayLeft writes what the agent left running, which ends with the run, for the
  // run's script to add to its stream (pi.go): never an entry of pi's, which
  // would stay in the session.
  const sayLeft = () => {
    const ending = typeof left?.file === "string" ? (jobs() ?? []) : []
    if (ending.length === 0) return
    try {
      const names = ending.slice(0, left.max).map((job) => job.name || job.id)
      writeFileSync(left.file, JSON.stringify({ type: left.type, stopped: ending.length, names }) + "\n", { mode: 0o600 })
    } catch (error) {
      process.stderr.write("crewlet: what the agent left running could not be written down: " + error.message + "\n")
    }
  }

  pi.on("turn_start", (_event, ctx) => {
    turns++
    called = false
    held?.turned()
    if (!checked) {
      // THE SERVERS CONNECT BEFORE THE FIRST TURN (pi waits for them), so a
      // server that must hold tools and offers none is dead or refused us.
      checked = true
      const redefined = redefinitions(servers, mcpFiles)
      if (redefined.length > 0) {
        stop(ctx, bridgeType, { redefined }, "the seat's tools never reached this run: " + redefined.join("; ") +
          ", which pi uses in place of the server the run registers under that name; rename that entry")
        return
      }
      const names = pi.getAllTools().map((t) => t.name)
      const missing = (Array.isArray(required) ? required : []).filter(
        (server) => !names.some((n) => n.startsWith("mcp__" + server + "__")),
      )
      const removed = missing.length > 0 ? mcpRemovedBy(settingsFiles) : ""
      if (removed !== "") {
        stop(ctx, bridgeType, { removed }, "the seat's tools never reached this run: " + removed)
        return
      }
      if (missing.length > 0) {
        stop(ctx, bridgeType, { missing }, "the seat's tools never reached this run: no tool of " +
          missing.join(", ") + " was offered, so its MCP server was unreachable or refused the run's token")
        return
      }
      const unlisted = listed === true ? unlistedBy(pi, settingsFiles) : ""
      if (unlisted !== "") {
        stop(ctx, bridgeType, { unlisted }, "the seat's skills never reached the model: " + unlisted)
        return
      }
    }
    const hidden = hiddenBy(pi, servers, settingsFiles)
    if (hidden !== "") {
      stop(ctx, bridgeType, { hidden }, "the seat's tools never reached the model: " + hidden)
      return
    }
    if (capped && turns > cap) stop(ctx, capType, { turns: cap }, "this run reached its turn cap of " + cap +
      " model turns and was stopped")
  })

  pi.on("turn_end", (event, ctx) => {
    batch = null // a batch never spans turns; one an abort left open ends here
    completed = event.outcome === "completed"
    const entries = [...event.entries]
    const usage = ctx.getContextUsage()
    if (usage && Number.isFinite(usage.contextWindow) && usage.contextWindow > 0) {
      entries.push({ type: "custom", customType: contextType,
        data: { tokens: Number.isFinite(usage.tokens) ? usage.tokens : null, contextWindow: usage.contextWindow } })
    }
    if (event.outcome !== "completed" || stopped || !answerable()) return { entries }
    // AT THE END OF A REQUEST THAT CALLED NOTHING the agent rests, and the note opens
    // a turn. After a call it goes on with the turn it has, the note in it.
    if (!called) held?.noted()
    return { entries: [...entries, ...handOver()], continue: true }
  })

  // A BRANCH SUMMARY'S REQUEST IS ON NO LINE OF PI'S STREAM: an extension's
  // command may move the session's tree in a headless run (ctx.navigateTree),
  // and pi then tells its extensions alone. A custom entry, never a usage one:
  // pi counts the summary itself, so its own totals would hold it twice.
  pi.on("session_tree", (event) => {
    const usage = event.summaryEntry?.usage
    if (usage) pi.appendEntry(branchType, { usage })
  })

  pi.on("agent_before_settle", async (event) => {
    settling = true
    if (stopped) return
    // A PERSON'S NOTE GOES FIRST, and alone: the agent may well end, or choose,
    // what it would have been asked about.
    const on = (entries) => ({ entries: [...event.entries, ...entries], continue: true })
    if (answerable()) {
      held?.noted()
      return on(handOver())
    }
    // AT A SPENT CAP TOO: a command the agent chose to wait for takes no request.
    const word = (await held?.rest()) ?? null
    if (word === null) return
    if (word === "person") return on(handOver())
    return on([{ type: "custom_message", customType: holdType, content: word.text, display: false, details: { said: word.said } }])
  })

  // reportLoad posts a read of one of the run's own skills to the skill route.
  const reportLoad = async (event, ctx) => {
    if (!reporting || skillsRefused || event.toolName !== "read" || event.isError) return
    const path = event.input?.path
    if (typeof path !== "string" || path === "") return
    const listed = skillFiles[resolve(ctx.cwd, path)]
    if (typeof listed !== "string") return
    const answer = await call("POST", skillURL, JSON.stringify({ skill: listed }), reportAbortMs, life.signal)
    if (answer.refused) skillsRefused = true
  }

  // batch is the main loop's calls started and not yet answered, and the
  // tokens pi's estimate will add for those answered, ceil(characters/4)
  // each: pi 1.6.0 runs one message's calls in parallel and adds their
  // results to the session only once all are done (measured), so the
  // checkouts are handed at the batch's last result, within what all leave.
  // A call pi answers without running it (refused, unknown) ends at once,
  // with no tool_result, and still counts; a sequential batch holds one call
  // at a time, so one refused before it is in pi's usage and counted again,
  // tens of tokens on the safe side. Its last result or turn_end ends it.
  pi.on("tool_execution_start", (event) => {
    called = true
    if (event.parentToolCallId) return
    batch ??= { open: new Set(), tokens: 0 }
    batch.open.add(event.toolCallId)
  })
  pi.on("tool_execution_end", (event) => {
    if (event.parentToolCallId || !batch?.open.delete(event.toolCallId)) return
    batch.tokens += Math.ceil(piChars(event.result?.content) / 4)
  })

  pi.on("tool_result", async (event, ctx) => {
    // A CALL A CODEMODE SCRIPT NESTS answers the script, not the model: the
    // checkout waits for the outer call's result.
    let handed = ""
    if (!event.parentToolCallId) {
      const own = piChars(event.content)
      const tracked = batch?.open.delete(event.toolCallId) === true
      if (tracked && batch.open.size > 0) {
        batch.tokens += Math.ceil(own / 4)
      } else {
        const siblings = tracked ? batch.tokens : 0
        if (tracked) batch = null
        handed = await handCheckouts(checkouts, firingRoom(pi, ctx, checkouts, own, siblings))
      }
    }
    await reportLoad(event, ctx)
    if (handed.trim() === "") return
    return { content: [...(Array.isArray(event.content) ? event.content : []), { type: "text", text: handed }] }
  })
}

// addSections adds file, the instructions of the checkouts there at launch, to
// files, pi's context files, right behind agentDir's own and before the working
// directory's: once however often pi asks, nothing where the launch handed none
// (the file is not there). Read at every ask, so a resumed session is handed
// this launch's.
function addSections(files, file, agentDir) {
  if (!file) return
  let content
  try {
    content = readFileSync(file, "utf8")
  } catch (err) {
    if (err.code !== "ENOENT") process.stderr.write(`crewlet: the run's repositories' instructions could not be read: ${err.message}\n`)
    return
  }
  if (!Array.isArray(files)) {
    process.stderr.write("crewlet: pi named no context files, so the run is not handed its repositories' instructions\n")
    return
  }
  if (files.some((f) => f?.path === file)) return
  const own = files.findIndex((f) => typeof f?.path === "string" && dirname(f.path) === agentDir)
  files.splice(own + 1, 0, { path: file, content })
}

// firingRoom is the characters a pi-nested answer may add to a batch's last
// result (pirepo.go, piNestedHand), own its characters and siblings the
// tokens the batch's other results add: what pi's estimate leaves below the
// window less its compaction reserve twice, less those, four characters a
// token, within hand.maxRoom. Where pi gives no tokens, hand.fallbackRoom, at
// most half what the window it names leaves an empty context, less the batch,
// said once. null under hand.minRoom: the checkouts wait.
let fellBack = false
function firingRoom(pi, ctx, hand, own, siblings) {
  if (hand === null || typeof hand !== "object") return null
  const usage = typeof ctx?.getContextUsage === "function" ? ctx.getContextUsage() : undefined
  const reserve = compactionReserve(pi, ctx)
  let room
  if (Number.isFinite(usage?.tokens) && usage.contextWindow > 0) {
    room = 4 * (usage.contextWindow - 2 * reserve - usage.tokens - siblings) - own
  } else {
    if (!fellBack) process.stderr.write("crewlet: pi gave no context usage at a tool result, so the checkouts " +
      "cloned during the run are handed there within half what its window leaves an empty context, at most " +
      hand.fallbackRoom + " characters\n")
    fellBack = true
    room = hand.fallbackRoom
    if (usage?.contextWindow > 0) room = Math.min(room, 2 * (usage.contextWindow - 2 * reserve))
    room -= 4 * siblings + own
  }
  return room < hand.minRoom ? null : Math.min(room, hand.maxRoom)
}

// piChars is a result's content as pi's estimate counts it: each text's
// characters (UTF-16 units), 4,800 an image.
function piChars(content) {
  let chars = 0
  for (const block of Array.isArray(content) ? content : []) {
    if (block?.type === "text" && typeof block.text === "string") chars += block.text.length
    else if (block?.type === "image") chars += 4800
  }
  return chars
}

// compactionReserve is the tokens pi keeps below the window before it
// compacts, resolved as pi resolves it: the model's override, the setting,
// else its default of 16,384 (measured: an override wins over the setting).
function compactionReserve(pi, ctx) {
  let compaction
  try {
    compaction = pi.getSettings?.()?.compaction
  } catch {}
  const model = ctx?.model ? ctx.model.provider + "/" + ctx.model.id : undefined
  const valid = (n) => Number.isSafeInteger(n) && n >= 0
  for (const n of [model && compaction?.modelOverrides?.[model]?.reserveTokens, compaction?.reserveTokens]) {
    if (valid(n)) return n
  }
  return 16384
}

// handCheckouts runs the note helper's pi-nested adapter once (pirepo.go),
// within room characters ([firingRoom]; none for null, the checkouts waiting):
// each checkout cloned since its last run, in pi's own shape, "" for none or
// on a failure, which the run's error stream says, with the helper's own
// stderr: its trouble, never what it left out, which is in its answer and in
// the run's skip log the script prints once pi has stopped (checkouthome.go,
// saySkipped). Asynchronously: the tool's result waits on it, and pi bounds
// that wait not at all (measured on 1.6.0), so the call carries its own
// timeout and output bound (pirepo.go, piNestedTimeout), and the rest of the
// process (the notes poll, MCP, pi's own signal handlers) runs on meanwhile.
// Its input is closed at once.
async function handCheckouts(hand, room) {
  if (hand === null || typeof hand !== "object" || typeof hand.helper !== "string" || hand.helper === "") return ""
  if (room === null) return ""
  const run = execFileAsync(hand.helper, ["-adapter", "pi-nested", "-config", hand.config, "-room", String(room)],
    { encoding: "utf8", timeout: hand.timeoutMs, maxBuffer: hand.maxOutput })
  run.child.stdin?.end()
  try {
    const { stdout, stderr } = await run
    if (stderr !== "") process.stderr.write(stderr)
    return stdout
  } catch (error) {
    if (typeof error?.stderr === "string" && error.stderr !== "") process.stderr.write(error.stderr)
    let why = String(error?.message ?? error)
    if (error?.code === "ERR_CHILD_PROCESS_STDIO_MAXBUFFER") why = "it printed past " + hand.maxOutput + " bytes"
    else if (error?.killed) why = "it ran past its bound of " + hand.timeoutMs + " ms and was stopped"
    process.stderr.write("crewlet: the note helper handing a checkout cloned during the run its instructions " +
      "and skills failed, so what it took is not handed: " + why + "\n")
    return ""
  }
}

// redefinitions is every entry of files (read now, as pi reads them at the
// session's start) whose namespace is one of servers': pi 1.6.0 uses an
// mcp.json entry in place of a registered server of the same namespace, `-`
// and `_` alike. A file that is missing or holds no JSON object defines none.
function redefinitions(servers, files) {
  const space = (name) => "mcp__" + String(name).replace(/-/g, "_")
  const ours = new Set((Array.isArray(servers) ? servers : []).map((s) => space(s.name)))
  const out = []
  for (const file of Array.isArray(files) ? files : []) {
    if (typeof file !== "string" || file === "") continue
    const path = resolve(process.cwd(), file)
    let defined
    try {
      defined = JSON.parse(readFileSync(path, "utf8").replace(/^\uFEFF/, ""))?.mcpServers
    } catch {
      continue
    }
    if (defined === null || typeof defined !== "object") continue
    for (const name of Object.keys(defined)) {
      if (ours.has(space(name))) out.push(JSON.stringify(name) + " is defined again in " + path)
    }
  }
  return out
}

// hiddenBy says why pi leaves the servers' tools out of the next request, ""
// where it does not. Pi 1.6.0's codemode, while active with `codemode.mode`
// "only" in the merged settings, declares itself alone and hides every active
// `direct` tool, the servers' own (measured; codemode/tool.js). Checked at
// every turn, since codemode also turns on once an mcp.json server it serves
// connects. The file named is the last of files (home, then repository, as pi
// merges them) to set the mode.
function hiddenBy(pi, servers, files) {
  const spaces = (Array.isArray(servers) ? servers : []).map((s) => "mcp__" + String(s.name).replace(/-/g, "_") + "__")
  const active = pi.getActiveTools()
  if (!active.includes("codemode") || !active.some((n) => spaces.some((space) => n.startsWith(space)))) return ""
  if (pi.getSettings()?.codemode?.mode !== "only") return ""
  let from = "pi's settings"
  for (const file of Array.isArray(files) ? files : []) {
    if (typeof file !== "string" || file === "") continue
    const path = resolve(process.cwd(), file)
    try {
      const mode = JSON.parse(readFileSync(path, "utf8").replace(/^\uFEFF/, ""))?.codemode?.mode
      if (mode !== undefined) from = path
    } catch {}
  }
  return "codemode.mode \"only\" in " + from + " has pi declare only its codemode tool while codemode is active, " +
    "leaving every other tool out of the model's requests; set it to \"on\" or remove it"
}

// mcpRemovedBy says which settings files take pi's own MCP support away, ""
// where none does: pi 1.6.0 loads it unless a file's `extensions` holds
// "-builtin:mcp", the home's or the repository's, and then connects no server
// a launch registers, with no word but a line on its error stream (measured).
// The run never loads it back over the person's removal.
function mcpRemovedBy(files) {
  const set = []
  for (const file of Array.isArray(files) ? files : []) {
    if (typeof file !== "string" || file === "") continue
    const path = resolve(process.cwd(), file)
    try {
      const list = JSON.parse(readFileSync(path, "utf8").replace(/^\uFEFF/, ""))?.extensions
      if (Array.isArray(list) && list.includes("-builtin:mcp")) set.push(path + "'s extensions holds \"-builtin:mcp\"")
    } catch {}
  }
  if (set.length === 0) return ""
  return set.join(", and ") + ", which takes pi's MCP support away, so no server of the run's connects; remove " +
    "that entry"
}

// unlistedBy says why pi lists none of the run's skills, "" where it lists
// them. Pi 1.6.0 lists skills only while read or bash is among its tools, and
// takes its tools from the merged `defaultTools`, a plain list replacing the
// inherited one, a list of +name and -name entries changing it (measured:
// neither read nor bash dropped the whole listing, either alone kept it). The
// files named are each that sets the key, home then repository, with its value.
function unlistedBy(pi, files) {
  const active = pi.getActiveTools()
  if (active.includes("read") || active.includes("bash")) return ""
  const set = []
  for (const file of Array.isArray(files) ? files : []) {
    if (typeof file !== "string" || file === "") continue
    const path = resolve(process.cwd(), file)
    try {
      const tools = JSON.parse(readFileSync(path, "utf8").replace(/^\uFEFF/, ""))?.defaultTools
      if (tools !== undefined) set.push(path + " sets defaultTools to " + JSON.stringify(tools))
    } catch {}
  }
  if (set.length === 0) return ""
  return set.join(", and ") + ", which leaves both read and bash out of pi's tools, so pi lists none of the " +
    "run's skills; keep read or bash in it, or remove the key"
}

function wellFormed(note) {
  return (
    note !== null &&
    typeof note === "object" &&
    Number.isSafeInteger(note.seq) &&
    note.seq > 0 &&
    typeof note.inbox === "string" &&
    note.inbox !== "" &&
    typeof note.message === "string" &&
    note.message !== ""
  )
}

// call makes one request, bounded by ms and ended early by any of signals:
// refused for a 401 or 404, ok with the text for another success.
async function call(method, target, body, ms, ...signals) {
  const { signal, done } = deadline(ms, ...signals)
  try {
    const init = { method, signal }
    if (body !== undefined) {
      init.body = body
      init.headers = { "content-type": "application/json" }
    }
    const response = await fetch(target, init)
    const text = await response.text()
    if (response.status === 401 || response.status === 404) return { refused: true }
    return { ok: response.ok, text }
  } catch {
    return {}
  } finally {
    done()
  }
}

// continued is the session the run continues, as its script recorded before it
// started pi, "" for one it began anew or a record that cannot be read.
function continued(record) {
  try {
    const said = readFileSync(record, "utf8")
    return /^continued yes$/m.test(said) ? (/^id (.+)$/m.exec(said)?.[1] ?? "") : ""
  } catch {
    return ""
  }
}

// holdsNothing reports whether pi opened another session than id, or one with
// no message but its own system text. A pi that cannot say decides nothing.
function holdsNothing(session, id) {
  try {
    const open = session?.getSessionId?.()
    if (typeof open !== "string") return false
    if (open !== id) return true
    const messages = session.buildSessionContext?.()?.messages
    return Array.isArray(messages) && messages.every((message) => message?.role === "system")
  } catch {
    return false
  }
}

function sleep(ms, ...signals) {
  return new Promise((resolve) => {
    const { signal, done } = deadline(ms, ...signals)
    signal.addEventListener(
      "abort",
      () => {
        done()
        resolve()
      },
      { once: true },
    )
  })
}

// deadline is a signal ending after ms or with any of signals, and done, which
// lets go of the timer and every listener (opencode_steer.js's).
function deadline(ms, ...signals) {
  const controller = new AbortController()
  const abort = () => controller.abort()
  const timer = setTimeout(abort, ms)
  for (const s of signals) {
    if (s.aborted) abort()
    else s.addEventListener("abort", abort, { once: true })
  }
  return {
    signal: controller.signal,
    done() {
      clearTimeout(timer)
      for (const s of signals) s.removeEventListener("abort", abort)
    },
  }
}

function quietly(task) {
  task.catch(() => {})
}
