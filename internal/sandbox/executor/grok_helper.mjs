// The Grok Build run's helper (grok.go), run on the node Grok Build's own
// runtime ships (`<runtime>/<build>/node/bin/node`). Every command fails
// closed: a store it cannot read is refused with a reason on stderr, exit 3,
// as is any error it did not foresee, so no failure reads as an exit 1 answer.
//
//   export <session.sqlite> <out.jsonl>
//       the session's conversation, one message a line in Cursor's own
//       ConversationHistory shape ({user}, {assistant}, {tool}), which the
//       engine's transcript reads: the session's record, which the run's
//       answer, its transcript and its hooks' receipts are read from. Each
//       answer a hook of the home's settings handed the model with a take's
//       token at its end is a line of its own after the message that carried
//       it, {user, hook: <event>, take: <token>}, out of that message's words,
//       its words without the token; a prompt Grok wrote itself is {user, own: true}
//   over <session.sqlite> <stop feedback's opening>
//       whether the main agent is done with its run, exit 0: it has answered,
//       and every sub-agent its record shows it started has ended and been
//       answered since; exit 1 where not
//   snapshot <session.sqlite> <out.sqlite>
//       a consistent copy of a store Grok may still be writing, the session's
//       archive member (VACUUM INTO, served beside its writer)
//   cut <copy.sqlite>
//       the copy, a snapshot's, cut to what a resume reads: the blobs its
//       root reaches but the messages its conversation no longer lists
//   dreamed <memory-v2 dir>
//       whether a memory-v2 Dream started in the store, exit 0: a row of
//       consolidation_operations, which a Dream writes as it claims its notes
//       (testdata/grok/2.0.15/memory/schema.sql), in the database of a scope,
//       global/ or workspaces/<key>/; exit 1 where none holds one. A launch
//       starts every database afresh, so a row is the run's
//   capturing <memory-v2 dir>
//       whether a capture job is still to settle, exit 0, printing the ids of
//       every such job, sorted, on one line: a row of capture_jobs pending or
//       running in a scope's database; exit 1 where none is
import fs from 'node:fs'
import path from 'node:path'

const refuse = (why) => {
  process.stderr.write(`crewlet: ${why}\n`)
  process.exit(3)
}

// writeWhole writes text beside file and moves it over file, so a reader
// never sees half of it.
const writeWhole = (file, text) => {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  const next = `${file}.crewlet-next`
  fs.writeFileSync(next, text, { mode: 0o600 })
  fs.renameSync(next, file)
}

const open = async (store, writable = false) => {
  if (!fs.existsSync(store)) refuse(`the session store ${store} is not in the box`)
  let sqlite
  try {
    sqlite = await import('node:sqlite')
  } catch (e) {
    refuse(`this node has no SQLite, so the session cannot be read: ${e.message}`)
  }
  try {
    return new sqlite.DatabaseSync(store, { readOnly: !writable })
  } catch (e) {
    return refuse(`the session store ${store} does not open: ${e.message}`)
  }
}

// The store keeps the conversation as content-addressed blobs (Cursor's
// layout, which Grok Build 2.0 runs): the session manifest names the latest
// root blob, a protobuf whose field 1 lists, in order, the ids of the
// conversation's messages, each a JSON blob. The root's other fields (its
// turns, token accounting, mode) hold nothing the record is read for.
function varint(b, i) {
  let x = 0
  let shift = 1
  for (let n = 0; n < 10; n++) {
    if (i >= b.length) refuse('the session store holds a truncated root record')
    const c = b[i++]
    x += (c & 127) * shift
    if (!(c & 128)) return [x, i]
    shift *= 128
  }
  return refuse('the session store holds a root record no protobuf reader reads')
}

function rootMessages(root) {
  const ids = []
  let i = 0
  while (i < root.length) {
    let key
    ;[key, i] = varint(root, i)
    const field = Math.floor(key / 8)
    const wire = key % 8
    if (wire === 0) {
      ;[, i] = varint(root, i)
    } else if (wire === 1 || wire === 5) {
      i += wire === 1 ? 8 : 4
    } else if (wire === 2) {
      let len
      ;[len, i] = varint(root, i)
      if (i + len > root.length) refuse('the session store holds a truncated root record')
      if (field === 1) {
        if (len !== 32) refuse(`the session's root names a message by a ${len}-byte id, not a sha256`)
        ids.push(root.subarray(i, i + len).toString('hex'))
      }
      i += len
    } else {
      refuse(`the session's root record holds a field of wire type ${wire}, which no reader here reads`)
    }
    if (i > root.length) refuse('the session store holds a truncated root record')
  }
  return ids
}

const isObject = (v) => v !== null && typeof v === 'object' && !Array.isArray(v)
const text = (t) => ({ text: { text: t } })

// THE RECORD IS READ, NEVER HANDED BACK, so a part of a kind it does not
// carry (an image, a provider's own) is left out rather than refused.
// A PERSON'S PROMPT is read as written: Grok's <user_query> frame comes off,
// and a reminder of Grok's own beside it ("This session was reopened") stays
// out, as no one wrote it to the model.
const queryOpen = '<user_query>\n'
const queryClose = '\n</user_query>'
const framed = (t) => t.startsWith(queryOpen) && t.endsWith(queryClose)
function userWords(t) {
  if (t.startsWith('<system_reminder>')) return null
  return framed(t) ? t.slice(queryOpen.length, -queryClose.length) : t
}

// userLine is a prompt's line, null for one that holds no words. GROK'S OWN ARE TOLD BY
// THE FRAME THEY LACK, never by words this build knows: a brief and a Stop hook's feedback
// stand in it whole, and no notice of a sub-agent's or a command's end does, nor a
// compaction's summary (measured on 2.0.15 and 2.0.30).
function userLine(content) {
  const parts = (typeof content === 'string' ? [{ type: 'text', text: content }] : Array.isArray(content) ? content : [])
    .filter((p) => isObject(p) && p.type === 'text' && typeof p.text === 'string')
    .map((p) => p.text)
  const words = parts.map(userWords).filter((t) => t !== null)
  if (words.length === 0) return null
  const line = { user: { content: words.map(text) } }
  if (!parts.some(framed)) line.own = true
  return JSON.stringify(line)
}

// A CALL TO AN MCP SERVER'S TOOL is named as the stream names it,
// `<server>__<tool>`, with the tool's own arguments (measured on 2.0.15).
function toolCall(p) {
  let name = p.toolName
  let args = p.args ?? {}
  if (name === 'CallMcpTool' && isObject(args) && typeof args.server === 'string' && typeof args.toolName === 'string') {
    name = `${args.server}__${args.toolName}`
    args = args.arguments ?? {}
  }
  return { toolCall: { toolCallId: p.toolCallId, toolName: name, argsJson: JSON.stringify(args) } }
}

function assistantContent(content) {
  if (typeof content === 'string') return [text(content)]
  if (!Array.isArray(content)) return []
  const out = []
  for (const p of content) {
    if (!isObject(p)) continue
    if (p.type === 'text' && typeof p.text === 'string') out.push(text(p.text))
    else if (p.type === 'reasoning' && typeof p.text === 'string') out.push({ reasoning: { text: p.text } })
    else if (p.type === 'tool-call' && typeof p.toolCallId === 'string' && typeof p.toolName === 'string') out.push(toolCall(p))
  }
  return out
}

// A HOOK'S ANSWER AS 2.0.15 HANDS IT ON (measured): a PostToolUse or
// PostToolUseFailure answer at the end of the call's result, as a system
// reminder naming the hook, and a Stop block as a prompt of the stop hook's
// feedback, one answer a hook after "- ". Only an answer ending with a take's
// token, a note hook's, is taken out; any other stays where Grok put it.
const tokenAtEnd = /\[crewlet take [0-9a-f-]{36}\]\s*$/
const reminder = /\n{0,2}<system_reminder>\nContext from (PostToolUse|PostToolUseFailure) hook 'user:[^'\n]*':\n([\s\S]*?)\n<\/system_reminder>/g
const stopHead = '<user_query>\nStop hook feedback:\n- '
const stopTail = '\n\n</user_query>'

const hookLine = (event, answer) => {
  const take = answer.match(tokenAtEnd)
  const words = take ? answer.slice(0, take.index).trimEnd() : answer
  const line = { user: { content: [text(words)] }, hook: event }
  if (take) line.take = take[0].trim()
  return JSON.stringify(line)
}

function takeHooks(result, hooks) {
  return result.replace(reminder, (whole, event, answer) => {
    if (!tokenAtEnd.test(answer)) return whole
    hooks.push(hookLine(event, answer))
    return ''
  })
}

function stopAnswers(content) {
  if (!Array.isArray(content) || content.length !== 1) return null
  const t = content[0]?.text
  if (typeof t !== 'string' || !t.startsWith(stopHead)) return null
  let body = t.slice(stopHead.length)
  if (body.endsWith(stopTail)) body = body.slice(0, -stopTail.length)
  return body.split('\n- ')
}

function toolMessages(m, hooks) {
  if (!Array.isArray(m.content)) return []
  // A FAILED CALL IS MARKED ON ITS MESSAGE, not on its result's part.
  const failed = m.providerOptions?.cursor?.highLevelToolCallResult?.isError === true
  return m.content
    .filter((p) => isObject(p) && p.type === 'tool-result' && typeof p.toolCallId === 'string')
    .map((p) => {
      const result = takeHooks(typeof p.result === 'string' ? p.result : JSON.stringify(p.result ?? ''), hooks)
      const tool = { toolCallId: p.toolCallId, toolName: String(p.toolName ?? ''), content: [text(result)] }
      if (failed || p.isError === true) tool.isError = true
      return { tool }
    })
}

async function exportSession(store, out) {
  const lines = await sessionLines(store)
  writeWhole(out, lines.length ? `${lines.join('\n')}\n` : '')
}

async function sessionLines(store) {
  const db = await open(store)
  const row = db.prepare("select value from ItemTable where key = 'agentHost:sessionManifest'").get()
  if (!row) refuse('the session store holds no session manifest')
  let manifest
  try {
    manifest = JSON.parse(Buffer.from(row.value).toString('utf8'))
  } catch (e) {
    refuse(`the session's manifest does not read: ${e.message}`)
  }
  const root = manifest?.latestRootBlobIdHex
  if (typeof root !== 'string' || !/^[0-9a-f]{64}$/.test(root)) refuse('the session manifest names no root')
  const blob = db.prepare('select value from cursorDiskKV where key = ?')
  const get = (id) => {
    const r = blob.get(`agentKv:blob:${id}`)
    if (!r) refuse(`the session store names the blob ${id}, which it does not hold`)
    return Buffer.from(r.value)
  }
  const lines = []
  rootMessages(get(root)).forEach((id, at) => {
    let m
    try {
      m = JSON.parse(get(id).toString('utf8'))
    } catch {
      refuse(`message ${at} is a blob of a kind no reader here reads (not a JSON message)`)
    }
    if (!isObject(m)) refuse(`message ${at} is no JSON object`)
    switch (m.role) {
      // THE SYSTEM PROMPT AND GROK'S ACCOUNT OF THE BOX (<user_info>), written
      // afresh on every start, are no turn of the conversation.
      case 'system':
        return
      case 'user': {
        if (typeof m.content === 'string' && m.content.startsWith('<user_info>')) return
        const stop = stopAnswers(m.content)
        if (stop && stop.some((a) => tokenAtEnd.test(a))) {
          for (const a of stop) lines.push(hookLine('Stop', a))
          return
        }
        const line = userLine(m.content)
        if (line) lines.push(line)
        return
      }
      case 'assistant':
        lines.push(JSON.stringify({ assistant: { content: assistantContent(m.content) } }))
        return
      case 'tool': {
        const hooks = []
        for (const t of toolMessages(m, hooks)) lines.push(JSON.stringify(t))
        lines.push(...hooks)
        return
      }
    }
    refuse(`message ${at} has the role ${JSON.stringify(m.role)}, which no reader here reads`)
  })
  return lines
}

// over reads the record as the engine does ([grokEvents.record]): a call that
// left its sub-agent at work names its transcript in its result, and its end
// comes in a notice naming the call; one resumed ends by its newest call alone
// (measured on 2.0.15).
const background = /^Subagent is running in the background\.[^]*?\/([0-9a-f-]{36})\.jsonl/

async function over(store, feedback) {
  let calls = new Map()
  let agents = new Map()
  let answered = false
  for (const line of await sessionLines(store)) {
    const { user, own, hook, assistant, tool } = JSON.parse(line)
    answered = false
    if (assistant) {
      for (const [id, ended] of calls) if (ended) calls.delete(id)
      const made = assistant.content.filter((p) => p.toolCall).map((p) => p.toolCall)
      for (const c of made) if (c.toolName === 'Task') calls.set(c.toolCallId, false)
      answered = made.length === 0
    } else if (tool && calls.has(tool.toolCallId)) {
      const left = background.exec(tool.content[0].text.text)
      if (!left) calls.set(tool.toolCallId, true)
      else {
        calls.delete(agents.get(left[1]))
        agents.set(left[1], tool.toolCallId)
      }
    } else if (user && !hook) {
      const words = user.content[0].text.text
      if (own) {
        if (words.startsWith('<system_notification>'))
          for (const [, id] of words.matchAll(/^tool_call_id: (.+)$/gm)) if (calls.has(id)) calls.set(id, true)
      } else if (!words.startsWith(feedback)) {
        calls = new Map()
        agents = new Map()
      }
    }
  }
  return answered && calls.size === 0
}

async function snapshot(store, out) {
  const db = await open(store)
  fs.mkdirSync(path.dirname(out), { recursive: true })
  fs.rmSync(out, { force: true })
  try {
    db.exec(`VACUUM INTO '${out.replaceAll("'", "''")}'`)
  } catch (e) {
    refuse(`the session store ${store} could not be copied: ${e.message}`)
  }
}

// fields is a protobuf message's length-delimited fields, null where b does
// not read as one whole: a nested field is often plain bytes.
function fields(b) {
  const out = []
  let i = 0
  const vi = () => {
    let x = 0
    for (let n = 0, shift = 1; n < 10 && i < b.length; n++, shift *= 128) {
      const c = b[i++]
      x += (c & 127) * shift
      if (!(c & 128)) return x
    }
    return -1
  }
  while (i < b.length) {
    const key = vi()
    const wire = key % 8
    if (key < 8) return null
    if (wire === 0) {
      if (vi() < 0) return null
    } else if (wire === 1 || wire === 5) i += wire === 1 ? 8 : 4
    else if (wire === 2) {
      const len = vi()
      if (len < 0 || i + len > b.length) return null
      out.push(b.subarray(i, i + len))
      i += len
    } else return null
  }
  return i === b.length ? out : null
}

// names is every blob b names: a 32-byte field holding a held blob's id,
// nested messages read through. A JSON blob names none (measured on 2.0.15:
// a byte search for every id in every blob found the same ones).
function names(b, held, out, depth = 0) {
  if (b[0] === 0x7b || b[0] === 0x5b || depth > 16) return
  for (const f of fields(b) ?? []) {
    const id = f.length === 32 ? f.toString('hex') : ''
    if (held.has(id)) out.push(id)
    else names(f, held, out, depth + 1)
  }
}

// THE CUT (measured on 2.0.15): every root a session's store wrote is kept,
// and its turns name each message they held, but a resume reads the newest
// root alone and sends only the conversation it lists, which a compaction
// replaced with its summary. A copy without the rest, restored in another
// home, sent every request the whole one did, a later compaction's too.
async function cut(store) {
  const db = await open(store, true)
  const blob = db.prepare('select value from cursorDiskKV where key = ?')
  const held = new Set(db.prepare("select key from cursorDiskKV where key like 'agentKv:blob:%'").all()
    .map((r) => r.key.slice('agentKv:blob:'.length)))
  const get = (id) => {
    const r = blob.get(`agentKv:blob:${id}`)
    if (!r) refuse(`the session store names the blob ${id}, which it does not hold`)
    return Buffer.from(r.value)
  }
  const row = db.prepare("select value from ItemTable where key = 'agentHost:sessionManifest'").get()
  let root
  try {
    root = JSON.parse(Buffer.from(row.value).toString('utf8')).latestRootBlobIdHex
  } catch {
    refuse('the session store holds no manifest naming its root')
  }
  if (!held.has(root)) refuse('the session manifest names no root the store holds')
  const listed = new Set(rootMessages(get(root)))
  const keep = new Set()
  const todo = [root]
  while (todo.length) {
    const id = todo.pop()
    if (keep.has(id)) continue
    const b = get(id)
    if (!listed.has(id) && b[0] === 0x7b) {
      let m
      try {
        m = JSON.parse(b.toString('utf8'))
      } catch {}
      if (isObject(m) && typeof m.role === 'string') continue
    }
    keep.add(id)
    names(b, held, todo)
  }
  for (const id of listed) if (!keep.has(id)) refuse(`the conversation lists the message ${id}, which the store does not hold`)
  const drop = db.prepare('delete from cursorDiskKV where key = ?')
  try {
    db.exec('BEGIN')
    for (const id of held) if (!keep.has(id)) drop.run(`agentKv:blob:${id}`)
    db.exec('COMMIT')
    db.exec('VACUUM')
  } catch (e) {
    refuse(`the session store ${store} could not be cut: ${e.message}`)
  }
}

// held is the column of every row of table matching where in the database of
// a memory-v2 scope under dir, global/ or workspaces/<key>/: none where no
// scope's database holds the table. A scope or database that is a link, or one
// that does not read, is refused: what it holds is not known.
async function held(dir, table, where, column) {
  const lst = (p) => {
    try {
      return fs.lstatSync(p)
    } catch (e) {
      if (e.code === 'ENOENT') return null
      return refuse(`the memory store ${p} could not be read: ${e.message}`)
    }
  }
  const rows = []
  const top = lst(dir)
  if (!top) return rows
  if (!top.isDirectory()) refuse(`the memory store ${dir} is no directory`)
  const scopes = [path.join(dir, 'global')]
  const workspaces = path.join(dir, 'workspaces')
  const w = lst(workspaces)
  if (w && !w.isDirectory()) refuse(`the memory store's ${workspaces} is no directory`)
  if (w) for (const name of fs.readdirSync(workspaces)) scopes.push(path.join(workspaces, name))
  for (const scope of scopes) {
    const s = lst(scope)
    if (!s) continue
    if (!s.isDirectory()) refuse(`the memory scope ${scope} is no directory`)
    const store = path.join(scope, 'memory_state.sqlite')
    const f = lst(store)
    if (!f) continue
    if (!f.isFile()) refuse(`the memory database ${store} is no file`)
    const db = await open(store)
    try {
      const has = db.prepare("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?").get(table)
      if (has) for (const r of db.prepare(`SELECT ${column} AS v FROM ${table} WHERE ${where}`).all()) rows.push(String(r.v))
    } catch (e) {
      refuse(`the memory database ${store} does not read: ${e.message}`)
    } finally {
      db.close()
    }
  }
  return rows
}

// dreamed: a Dream's claim, a row of consolidation_operations, which Grok
// creates with a workspace's database and a claim, batch Dream's too, inserts
// before any model call (2.0.15's SQL).
const dreamed = async (dir) => (await held(dir, 'consolidation_operations', '1', '1')).length > 0

// capturing: the ids of the capture jobs not yet settled, pending or running in
// capture_jobs (2.0.15's schema), one waiting to be retried included, sorted.
const capturing = async (dir) => (await held(dir, 'capture_jobs', "status IN ('pending', 'running')", 'job_id')).sort()

const [cmd, ...args] = process.argv.slice(2)
try {
  switch (cmd) {
    case 'export':
      if (args.length !== 2) refuse('export takes <session.sqlite> <out.jsonl>')
      await exportSession(args[0], args[1])
      break
    case 'over':
      if (args.length !== 2) refuse("over takes <session.sqlite> <stop feedback's opening>")
      process.exit((await over(...args)) ? 0 : 1)
      break
    case 'snapshot':
      if (args.length !== 2) refuse('snapshot takes <session.sqlite> <out.sqlite>')
      await snapshot(args[0], args[1])
      break
    case 'cut':
      if (args.length !== 1) refuse('cut takes <copy.sqlite>')
      await cut(args[0])
      break
    case 'dreamed':
      if (args.length !== 1) refuse('dreamed takes <memory-v2 dir>')
      process.exit((await dreamed(args[0])) ? 0 : 1)
      break
    case 'capturing':
      if (args.length !== 1) refuse('capturing takes <memory-v2 dir>')
      {
        // EXIT BY CODE, not process.exit: a pipe's write may still be out
        // (asynchronous off Linux), and the ids are the answer.
        const jobs = await capturing(args[0])
        if (jobs.length > 0) process.stdout.write(jobs.join(' ') + '\n')
        process.exitCode = jobs.length > 0 ? 0 : 1
      }
      break
    default:
      refuse(`unknown command ${JSON.stringify(cmd)}`)
  }
} catch (e) {
  refuse(`the helper failed: ${e && e.message ? e.message : e}`)
}
