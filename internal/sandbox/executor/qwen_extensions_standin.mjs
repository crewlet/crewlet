// A stand-in for `qwen extensions install` and `link` as 0.28.4 and 0.35.1 do them (measured), for the
// helper's `extensions` mode (qwenextensionsfetch_internal_test.go, qwenextensions_test.go): what it
// installs, in $QWEN_HOME, is named as the last word of its source, and does what that name says:
//   gone     it can't be had, and the install says why among other words
//   odd      it fails in a long line of its own, and mute without one
//   asks     it asks a question nobody answers, and installs nothing
//   renamed  its source has one named other now
//   stuck    the first time, a directory in it can't be moved, nor removed
//   slow     it never ends, nor does what it starts
//   beside-* it waits for another to run beside it
// Each call is a line of $SAW, and each that runs one of $SAW.runs, `+` as it starts and `-` as it ends.
// Where $QWEN_OLD is set it knows of no directory's own extensions, as 0.28.4.
import { spawn } from "node:child_process"
import fs from "node:fs"
import path from "node:path"

const [, verb, source, ...flags] = process.argv.slice(2)
const { QWEN_HOME: home, SAW: saw } = process.env
const scoped = flags.includes("--scope") && !process.env.QWEN_OLD
const declarations = path.resolve(".qwen", "extensions.json")
const declared = fs.existsSync(declarations) ? JSON.parse(fs.readFileSync(declarations, "utf8")) : { version: 1, extensions: {} }

fs.mkdirSync(home, { recursive: true })
fs.appendFileSync(saw, JSON.stringify({
  argv: process.argv.slice(2).join(" "), user: process.env.HOME, home, input: fs.readFileSync(0, "utf8"),
  declared: Object.keys(declared.extensions), around: [...fs.readdirSync(home), ...fs.readdirSync(".")],
}) + "\n")
fs.appendFileSync(saw + ".runs", "+")
process.on("exit", () => fs.appendFileSync(saw + ".runs", "-"))

const fails = (...words) => {
  for (const line of words) console.error(line)
  process.exit(1)
}
const called = source.split(/[/:]/).pop().replace(/[@.].*/, "")
if (called === "gone") {
  fails("(node:7) [UNLISTED] Warning: a word of node's", "(Use `node --trace-warnings ...` to show where)",
    "Failed to clone it: Cloning into '.'...", `fatal: unable to access '${source}': refused`, "fatal: and more")
}
if (called === "odd") fails("(node:7) [UNLISTED] Warning: a word of node's", "", "  Extension odd is " + "x".repeat(600), "more")
if (called === "mute") fails()
if (called === "asks") process.exit(0)
if (called === "slow") {
  const child = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], { stdio: "ignore" })
  fs.writeFileSync(saw + ".pids.next", `${process.pid} ${child.pid}\n`)
  fs.renameSync(saw + ".pids.next", saw + ".pids")
  await new Promise(() => {}) // the child keeps it
}
if (called.startsWith("beside-")) {
  while (fs.readFileSync(saw + ".runs", "utf8").split("+").length < 3) await new Promise((next) => setTimeout(next, 20))
  await new Promise((next) => setTimeout(next, 300)) // the time one too many would take to start
}

const name = called === "renamed" ? "other" : called
const root = scoped ? path.join("extension-versions", name, "2.0.0-new") : path.join("extensions", name)
const put = (rel, text) => {
  const file = path.join(home, root, rel)
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, text)
}
const type = { link: "link" }[verb] ?? (source.startsWith("/") ? "local" : source.endsWith(".zip") ? "archive-url" :
  source.includes("//") ? "git" : "npm")
const versionKey = type === "link" ? `link:${source}` : `${type}:${source}:new`
put(".qwen-extension-install.json", JSON.stringify({ source, type, gitCommit: "new", ...(scoped ? { versionKey } : {}) }, null, 2))
if (type !== "link") {
  put("qwen-extension.json", JSON.stringify({ name, version: "2.0.0" }))
  put("commands/go.md", `Read ${path.join(home, root)}/guide.md, ${path.join(home, root)}/more.md\n`)
}
if (called === "stuck" && !fs.existsSync(saw + ".stuck")) {
  fs.writeFileSync(saw + ".stuck", "")
  put("zz/shut", "")
  fs.chmodSync(path.join(home, root, "zz"), 0o500)
}
if (scoped) {
  const was = declared.extensions[name]
  declared.extensions[name] = { ...was, source: { type, source, gitCommit: "new" }, versionKey, enabled: was?.enabled ?? true }
  fs.mkdirSync(path.dirname(declarations), { recursive: true })
  fs.writeFileSync(declarations, JSON.stringify(declared))
}
