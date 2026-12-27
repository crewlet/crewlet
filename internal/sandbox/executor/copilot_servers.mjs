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
// the digest (copilot-held, internal/notehelper). Anything but its clean yes
// leaves the entry out.
//
// THIS PROCESS PUTS IT BACK ITSELF TOO, in one step with a last look at the files:
// the helper, writing it after its digest, could put it over files changed since,
// while the main agent rests and Copilot reads.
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

// askMs bounds the note helper's answer, which digests a few files, and what one
// tool call or rest waits for it.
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
const looseMessage = (folder, why) =>
  `crewlet: the MCP servers of ${folder} could not be held back: as it stands now, its Copilot config is none your seat ` +
  `is known to trust, and Copilot goes on trusting it, so the servers it names may start. ${why}`
const unloadedMessage = (folder) =>
  `crewlet: the Copilot config of ${folder} is one your seat trusts again, but Copilot could not be asked to load its ` +
  "MCP servers again: those that stopped come back with the next run"
const lostMessage = (folder, why) =>
  `crewlet: the Copilot config of ${folder} is one your seat trusts again, but its folder could not be put back into ` +
  `those Copilot trusts, so its MCP servers stay off: ${why}`
const stuckMessage = "crewlet: the repository's folder could not be taken out of the folders Copilot trusts: "
const keptMessage = "Another entry of its trusted folders, which no run may take out, trusts it"

// reason is error's first line.
const reason = (error) => String(error?.message ?? error).split("\n")[0]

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
  const own = entries[entries.length - 1] // the start's own spelling

  let seen = content(folder)
  let out = false // the entry is taken out
  let held = false // the seat trusts none of what stands there
  let kept = false // an entry no run may take out trusts what the seat does not
  let told = "" // what the main agent was told last, "" for servers as at the start
  let resting = false // the main agent rests
  let dropped = false // Copilot stopped a server while the entry was out
  let stuck = "" // why the entry could not be taken out
  let lost = "" // why it could not be put back
  let unloaded = false // servers Copilot stopped, and could not be asked to load again
  let refused = false // a reload failed, which was said
  let asking = null
  let again = false
  let settle = null

  const takeOut = () => {
    out = true
    try {
      rewrite(file, (raw) => without(raw, entries))
      stuck = ""
    } catch (error) {
      if (stuck === "") warn(stuckMessage + reason(error))
      stuck = reason(error)
    }
  }

  // putIn puts the entry back, false where it could not be: it then stays out.
  const putIn = () => {
    try {
      rewrite(file, (raw) => withEntry(raw, own))
      lost = ""
      return true
    } catch (error) {
      if (lost === "") {
        warn("crewlet: the repository's folder could not be put back into the folders Copilot trusts: " + reason(error))
      }
      lost = reason(error)
      return false
    }
  }

  // verdict is the helper's: "trusted" where the seat trusts the folder as it
  // stands, "kept" where another's entry trusts it all the same, or anything else.
  const verdict = () =>
    new Promise((resolve) => {
      const options = { encoding: "utf8", timeout: askMs, killSignal: "SIGKILL" }
      try {
        const child = execFile(helper, ["-adapter", "copilot-held", "-config", launch], options, (error, answer) =>
          resolve(error === null ? answer : ""),
        )
        child.stdin?.end()
      } catch {
        resolve("")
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
        const answer = await verdict()
        yes = answer === "trusted\n"
        kept = answer === "kept\n"
        // FROM HERE TO THE ENTRY'S RETURN NOTHING ELSE RUNS: a change after this look
        // is one the watch hears of, and look takes the entry out for.
        const now = content(folder)
        if (now !== seen) {
          seen = now
          again = true
        }
        if (again || !yes || exposed() || !putIn()) takeOut()
        else void back(wasOut)
      } while (again)
      held = !yes
    })().finally(() => {
      asking = null
    })
    return asking
  }

  // back is the entry in again. A COPILOT WITH NO reload, or whose reload fails, ends
  // no hold: it is said once, and the agent is told what stays off.
  const back = async (wasOut) => {
    out = false
    if (!wasOut || (!dropped && !resting)) return
    const stopped = dropped
    dropped = false
    try {
      await session.rpc.mcp.reload()
      unloaded = false
    } catch (error) {
      if (!refused) warn("crewlet: Copilot did not reload the repository's servers: " + reason(error))
      refused = true
      unloaded ||= stopped
    }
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
  // JUDGED IS WAITED FOR, so a helper that hangs holds one tool call, not each; and
  // for askMs, since files that keep changing keep it asked. The entry is out then.
  const settled = async () => {
    look()
    if (out) void ask()
    if (held || asking === null) return
    let late
    const over = new Promise((resolve) => {
      late = setTimeout(() => {
        if (asking !== null) takeOut()
        resolve()
      }, askMs)
    })
    await Promise.race([asking, over])
    clearTimeout(late)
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
      let now = ""
      if (held && stuck !== "") now = looseMessage(folder, "Its folder could not be taken out of those Copilot trusts: " + stuck)
      else if (held && kept) now = looseMessage(folder, keptMessage)
      else if (held) now = heldMessage(folder)
      else if (lost !== "") now = lostMessage(folder, lost)
      else if (unloaded) now = unloadedMessage(folder)
      if (now === told) return ""
      told = now
      return now === "" ? backMessage(folder) : now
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

// rewrite puts what change makes of the config.json at file in its place, replacing
// the file whole where its links lead; one that is not there trusts nothing.
// It takes no lock, which could be held longer than Copilot waits: what another
// run's start writes in the same instant the next look sets right. What Copilot saves
// between the last look and the rename is lost: Node has no call by which two files
// change places, as the note helper's do (replaceUnchanged), and the helper may be late.
function rewrite(file, change) {
  for (let i = 0; i < writeTries; i++) {
    let at, raw
    try {
      at = realpathSync(file)
      raw = readFileSync(at, "utf8")
    } catch (error) {
      if (error?.code !== "ENOENT") throw error
      change("{}")
      return
    }
    const next = change(raw)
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

// listsFolders is whether Copilot takes name for its lists of trusted folders
// (copilottrust, isKey).
const listsFolders = (name) => name.replace(/[_-]/g, "").toLowerCase() === "trustedfolders"

// listed is the folders raw, a config.json, trusts, as a JSON reader takes it past
// the comment lines it opens with (copilottrust, commentLines).
function listed(raw) {
  let config = null
  try {
    config = JSON.parse(raw.replace(/^(?:[^\S\r\n]*\/\/[^\r\n]*(?:\r\n|\r|\n|$))*/, "") || "{}")
  } catch {
    // SAID WITHOUT THE PARSER'S WORDS, which quote the file, and it holds the login.
  }
  if (config === null) throw new Error("Copilot's config.json holds no JSON object")
  return Object.keys(config).filter(listsFolders).flatMap((name) => config[name] ?? [])
}

// relisted is raw with change made of each of its lists of trusted folders.
function relisted(raw, change) {
  return raw.replace(folderList, (member, name, colon, value) => {
    let folders
    try {
      if (!listsFolders(JSON.parse(name))) return member
      folders = JSON.parse(value)
    } catch {
      return member // no member's name, but the text between two strings
    }
    const next = change(folders)
    return next.length === folders.length ? member : name + colon + JSON.stringify(next)
  })
}

// without is raw with none of entries listed, AS A JSON READER THEN FINDS IT, since a
// list written in a way folderList does not take would go on trusting them.
function without(raw, entries) {
  const next = relisted(raw, (folders) => folders.filter((f) => !entries.includes(f)))
  if (listed(next).some((f) => entries.includes(f))) throw new Error("its list of trusted folders could not be edited")
  return next
}

// withEntry is raw with entry listed; one whose list is gone is not given another.
function withEntry(raw, entry) {
  if (listed(raw).includes(entry)) return raw
  const next = relisted(raw, (folders) => [...folders, entry])
  if (!listed(next).includes(entry)) throw new Error("it lists no trusted folders any more")
  return next
}
