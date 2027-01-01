// Where the box's Qwen Code compresses a continued session, asked of Qwen Code
// itself over ACP, in a start of its own that sends no message (qwenpoint.go):
// the threshold it states for a session created as the run's is, on the run's
// model and under its environment and settings. One JSON line on stdout:
//
//   release  the release it says it is, alone where that is not the one asked
//            for, whose answers nothing here has measured
//   point    the tokens it compresses at, rounded up to a whole one
//   moved    what the box sets that the threshold does not say, each a file or
//            a variable's name, never a value
//
// Exits 1 where it got no answer, why as the first line on stderr.
//
// Arguments: the release, the sign-in, the model.
import { spawn } from "node:child_process"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import readline from "node:readline"

const [release, auth, model] = process.argv.slice(1)

// moving names what has the first request drop images or refuse to go out, with
// no part in the threshold (read in 0.28.4: resolveCompactionTuning,
// resolveSlimmingConfig, getSessionTokenLimit). Searched for raw, since a
// comment or a `$VAR` names one as surely, and a find only tells the run more.
const variables = ["QWEN_COMPACT_SCREENSHOT", "QWEN_IMAGE_"]
const moving = ["chatCompression", "sessionTokenLimit", ...variables]

// moved searches what a run's Qwen Code loads of this box: the workspace's
// settings, the home's, those of the seat's its start brings either, which are
// the question's system settings, and a defaults file the box names; each `.env`
// up the tree and in the home, and the environment.
function moved() {
  const home = os.homedir()
  const names = (words) => (file) => {
    try {
      if (!fs.statSync(file).isFile()) return false
      const text = fs.readFileSync(file, "utf8")
      return words.some((word) => text.includes(word))
    } catch {
      return false
    }
  }
  const seats = process.env.QWEN_CODE_SYSTEM_SETTINGS_PATH
  const settings = [path.resolve(".qwen", "settings.json"), path.join(home, ".qwen", "settings.json"), seats]
  if (process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH) settings.push(process.env.QWEN_CODE_SYSTEM_DEFAULTS_PATH)
  const dirs = [process.cwd()]
  while (path.dirname(dirs.at(-1)) !== dirs.at(-1)) dirs.push(path.dirname(dirs.at(-1)))
  const dotenvs = [...dirs, home].flatMap((dir) => [path.join(dir, ".qwen", ".env"), path.join(dir, ".env")])
  const found = settings.filter(names(moving)).map((file) => (file === seats ? "the seat's settings" : file))
  return [...new Set([...found, ...dotenvs.filter(names(variables)),
    ...Object.keys(process.env).filter((name) => variables.some((v) => name.startsWith(v)))])]
}

// IN SAFE MODE, UNRECORDED AND UNSCHEDULED: no hook, extension, MCP server or
// memory of the box's starts, no chat file is written and no task due in this
// directory runs, while the threshold is the run's own (measured). Out of it a
// seat's team memory, its sync on, commits and pushes as the session starts.
// Statistics are off, as the run's settings have them, and the run's identity
// file, which is written only later and refused while it is missing, is named
// by none.
const child = spawn("qwen", ["--acp", "--auth-type", auth, "--model", model, "--approval-mode", "yolo", "--safe-mode",
  "--chat-recording", "false"], {
  stdio: ["pipe", "pipe", "pipe"],
  env: { ...process.env, QWEN_USAGE_STATISTICS_ENABLED: "false", QWEN_CODE_DISABLE_CRON: "1", QWEN_SYSTEM_IDENTITY_MD: "false" },
})
let words = ""
child.stderr.on("data", (d) => (words += d))
child.stdin.on("error", () => {})
const ended = new Promise((_, reject) => {
  child.on("error", (err) => reject(new Error("it could not be started: " + err.message)))
  child.on("close", (code, signal) => reject(new Error(`it exited ${code ?? signal}: ${words.replace(/\s+/g, " ").trim()}`)))
})
ended.catch(() => {})

const waiting = new Map()
readline.createInterface({ input: child.stdout }).on("line", (line) => {
  let said
  try {
    said = JSON.parse(line)
  } catch {
    return
  }
  if (said?.method === undefined) waiting.get(said?.id)?.(said)
})

function ask(method, params) {
  const id = waiting.size + 1
  const answer = new Promise((resolve, reject) => {
    waiting.set(id, ({ result, error }) => {
      if (error) reject(new Error(`${method}: ${error.data?.details ?? error.message}`))
      else resolve(result)
    })
  })
  child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n")
  return Promise.race([answer, ended])
}

async function question() {
  const { agentInfo } = await ask("initialize", { protocolVersion: 1, clientCapabilities: {} })
  if (agentInfo?.version !== release) return { release: agentInfo?.version }
  const { sessionId } = await ask("session/new", { cwd: process.cwd(), mcpServers: [] })
  const { usage } = await ask("qwen/status/session/context_usage", { sessionId })
  return { release, point: Math.ceil(usage?.breakdown?.thresholds?.auto), moved: moved() }
}

try {
  console.log(JSON.stringify(await question()))
} catch (err) {
  console.error(err.message)
  process.exitCode = 1
}
child.stdin.end()
