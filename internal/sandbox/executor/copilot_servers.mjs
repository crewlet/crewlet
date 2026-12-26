// copilot_servers — holds the MCP servers of the checkout a Copilot run started
// in to the config its seat trusts, for the whole run. copilot_steer.js, beside
// it, arms it where the start was trusted.
//
// COPILOT READS A CHANGED SERVER FILE AGAIN BY ITSELF (measured on 1.0.129):
// about 0.15 s after `.mcp.json` or `.github/mcp.json` of a trusted folder
// changed, by a branch switched to or an edit, once its main agent rests, it
// starts what the file now names, whoever changed it. It asks the trusted
// folders again as it does. So at the first sign of a change this process takes
// the checkout's entry out of them AT ONCE, AND BY ITSELF: a helper started for
// it could come too late, or not at all. Only then is the note helper asked for
// the digest (copilot-held, internal/notehelper), which puts the entry back
// where the seat trusts it. Anything but its clean yes leaves the entry out.
//
// THE FILES ARE WATCHED BY THEIR DIRECTORIES, since git replaces a file rather
// than writing into it, and each directory is watched again where git replaced
// that. A look after every tool call and before every rest is the second net;
// where no watch can be set, the entry is out for the whole of every rest.
//
// THE SERVERS COME BACK where the checkout does. Copilot stops the trusted ones
// too as it reads the folder untrusted, and then reads no change by itself, so it
// is asked to reload (session.rpc.mcp.reload).

import { execFile } from "node:child_process"
import { readFileSync, realpathSync, renameSync, rmSync, statSync, watch, writeFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"

// serverFiles are the files of a checkout Copilot reads its servers from and
// reads again on a change: of its other config a change alone starts nothing.
const serverFiles = [".mcp.json", ".github/mcp.json"]

// askMs bounds the note helper's answer: it digests a few files, and may wait
// for another run's hold of config.json.
const askMs = 10_000

// settleMs is when a refused digest is taken once more: git writes a server file
// before the rest of a branch, whose digest is then nobody's.
const settleMs = 1_000

// writeTries is how often config.json is read again where another program
// wrote it meanwhile (internal/notehelper, trustsTries).
const writeTries = 5

// staged opens the name of config.json's next content, which the next start
// removes where a process cut short left one (internal/notehelper, trustsStaged).
const staged = ".crewlet-trusts-"

// The lines the main agent is told, each once a change.
const heldMessage = (folder) =>
  `crewlet: the MCP servers of ${folder} are held back: as it stands now, its Copilot config is none your seat is known ` +
  "to trust, as after switching to another branch or editing `.mcp.json` or `.github/mcp.json`. The servers it had may " +
  "stop once you next wait, and none it names now starts. They come back once the checkout holds a config your seat " +
  "trusts. To have this one load from the next run on, trust it with `trust_repository_config`"
const backMessage = (folder) =>
  `crewlet: the Copilot config of ${folder} is one your seat trusts again, so its MCP servers are back`
const stuckMessage = "crewlet: the repository's folder could not be taken out of the folders Copilot trusts: "

// holdingServers is the hold of the run whose start left its checkout, and then
// the entries of the engine's that trust it, as one JSON list in the file mark;
// null where the start was not trusted, or by somebody's own entry alone, which stays
// their answer. file is Copilot's config.json, helper the note helper, launch the
// launch config it reads, and warn logs one line.
export function holdingServers({ file, mark, helper, launch, session, warn }) {
  let marked = []
  try {
    marked = JSON.parse(readFileSync(mark, "utf8"))
  } catch {}
  const [folder, ...entries] = marked
  if (entries.length === 0) return null

  let seen = content(folder)
  let out = false // the entry is taken out
  let held = false // the seat trusts none of what stands there
  let told = false // the main agent was told so
  let resting = false // the main agent rests
  let dropped = false // Copilot stopped a server while the entry was out
  let stuck = false
  let asking = null
  let again = false
  let settle = null

  const takeOut = () => {
    out = true
    try {
      drop(file, entries)
    } catch (error) {
      if (stuck) return
      stuck = true
      warn(stuckMessage + String(error?.message ?? error).split("\n")[0])
    }
  }

  // verdict is the helper's: whether Copilot may trust the folder as it stands.
  const verdict = () =>
    new Promise((resolve) => {
      const options = { encoding: "utf8", timeout: askMs, killSignal: "SIGKILL" }
      try {
        const child = execFile(helper, ["-adapter", "copilot-held", "-config", launch], options, (error, answer) =>
          resolve(error === null && answer === "trusted\n"),
        )
        child.stdin?.end()
      } catch {
        resolve(false)
      }
    })

  // exposed is whether the main agent rests with a directory no watch covers: a
  // change there would be heard by Copilot alone, so the entry stays out.
  const exposed = () => resting && !watched.whole()

  // ask takes the verdict, or joins the one being taken: TAKEN ONCE MORE ONLY WHERE
  // THE FILES CHANGED UNDER IT (changed), which the helper may have judged as they
  // stood before. Were it so for each tool call, calls faster than the helper would
  // keep it from ever ending, and the servers from coming back.
  const ask = (changed = false) => {
    if (asking !== null) {
      again ||= changed
      return asking
    }
    if (exposed()) {
      takeOut()
      return null
    }
    asking = (async () => {
      let yes
      do {
        again = false
        const wasOut = out
        yes = await verdict()
        const now = content(folder)
        if (now !== seen) {
          seen = now
          again = true
        }
        if (again || !yes || exposed()) takeOut()
        else if (wasOut) back()
      } while (again)
      held = !yes
    })().finally(() => {
      asking = null
    })
    return asking
  }

  const back = () => {
    out = false
    if (!dropped && !resting) return
    dropped = false
    session.rpc.mcp.reload().catch((error) => warn("crewlet: Copilot did not reload the repository's servers: " + error))
  }

  // look is one look at the files: a change takes the entry out before
  // anything else is done.
  const look = () => {
    const now = content(folder)
    if (now === seen) return
    seen = now
    takeOut()
    void ask(true)
    clearTimeout(settle)
    settle = setTimeout(() => {
      if (out) void ask(true)
    }, settleMs)
    settle.unref()
  }

  const watched = watching(folder, look)

  // settled is a look, an entry that is out asked for anew. ONLY A CHANGE NOT YET
  // JUDGED IS WAITED FOR, so a helper that hangs holds one tool call, not each.
  const settled = async () => {
    look()
    if (out) void ask()
    if (!held) await asking
  }

  // THE START'S OWN VERDICT, for a change between the launch's look and this
  // one, or a process restarted in the run (extensions_reload).
  void ask()

  return {
    settled,
    // rest is called before the main agent rests, and awaited.
    async rest() {
      await settled()
      resting = true
      if (exposed()) takeOut()
    },
    // wake is called as the main agent goes on.
    wake() {
      if (!resting) return
      resting = false
      if (out) void ask()
    },
    // stopped is a server of the session gone.
    stopped() {
      if (out) dropped = true
    },
    // line is what the main agent is to be told now, "" for nothing.
    line() {
      if (held === told) return ""
      told = held
      return held ? heldMessage(folder) : backMessage(folder)
    },
  }
}

// content is what stands in folder's server files, a missing one apart from an
// empty one, and one that cannot be read by why.
function content(folder) {
  return JSON.stringify(
    serverFiles.map((rel) => {
      try {
        return readFileSync(join(folder, rel), "utf8")
      } catch (error) {
        return { missing: String(error?.code ?? error) }
      }
    }),
  )
}

// watching calls changed for every change in the directories folder's server
// files stand in, where a link of theirs leads too; whole is whether each of
// them is watched.
function watching(folder, changed) {
  const watches = new Map()
  let whole = false
  const again = () => {
    const dirs = new Set([folder])
    for (const rel of serverFiles) {
      const path = join(folder, rel)
      dirs.add(dirname(path))
      try {
        dirs.add(dirname(realpathSync(path)))
      } catch {}
    }
    whole = true
    for (const [dir, w] of watches) {
      if (dirs.has(dir)) continue
      w.watcher.close()
      watches.delete(dir)
    }
    for (const dir of dirs) {
      let id
      try {
        const at = statSync(dir)
        id = at.dev + ":" + at.ino
      } catch {
        // NOT THERE: its parent, watched, tells when it comes.
        watches.get(dir)?.watcher.close()
        watches.delete(dir)
        continue
      }
      if (watches.get(dir)?.id === id) continue
      watches.get(dir)?.watcher.close()
      watches.delete(dir)
      try {
        const watcher = watch(dir, { persistent: false }, () => {
          again()
          changed()
        })
        watcher.on("error", () => {
          if (watches.get(dir)?.watcher !== watcher) return
          watcher.close()
          watches.delete(dir)
          whole = false
        })
        watches.set(dir, { id, watcher })
      } catch {
        whole = false
      }
    }
  }
  again()
  return {
    whole() {
      again()
      return whole
    },
  }
}

// drop takes entries out of the trusted folders config.json at file lists, the rest
// of the file as it stands, and replaces the file whole where its links lead.
// It takes no lock, which could be held longer than Copilot waits: what another
// run's start writes in the same instant the next look sets right.
function drop(file, entries) {
  for (let i = 0; i < writeTries; i++) {
    let at, raw
    try {
      at = realpathSync(file)
      raw = readFileSync(at, "utf8")
    } catch (error) {
      if (error?.code === "ENOENT") return
      throw error
    }
    const next = without(raw, entries)
    if (next === raw) return
    const mode = statSync(at).mode & 0o777
    if ((mode & 0o222) === 0) throw new Error(at + " is read-only")
    const beside = join(dirname(at), staged + process.pid + "-" + basename(at))
    try {
      writeFileSync(beside, next, { mode })
      if (readFileSync(at, "utf8") !== raw) continue
      renameSync(beside, at)
      return
    } catch (error) {
      if (error?.code !== "ENOENT") throw error // another start took the staged file for a leftover
    } finally {
      rmSync(beside, { force: true })
    }
  }
  throw new Error(file + " keeps changing")
}

// folderList is a member of a JSON object whose value lists strings alone, its
// name, the list, and what stands between them.
const folderList = /("(?:[^"\\]|\\.)*")(\s*:\s*)(\[(?:[\s,]|"(?:[^"\\]|\\.)*")*\])/g

// without is raw, a config.json, with none of entries in its lists of trusted
// folders, whichever spelling of their name Copilot takes (copilottrust, isKey).
function without(raw, entries) {
  return raw.replace(folderList, (member, name, colon, value) => {
    try {
      if (JSON.parse(name).replace(/[_-]/g, "").toLowerCase() !== "trustedfolders") return member
      const folders = JSON.parse(value)
      const left = folders.filter((f) => !entries.includes(f))
      return left.length < folders.length ? name + colon + JSON.stringify(left) : member
    } catch {
      return member // no member's name, but the text between two strings
    }
  })
}
