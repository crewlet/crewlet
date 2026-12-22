// crewlet.toolenv — the plugin an OpenCode run's server loads so the commands
// its model runs start without the run's wiring: its configuration and the
// session its notes plugin admits to. A variable the run moved for OpenCode
// alone (its data, opencodedata.go) goes back to what the box had. The
// sign-in and the rest of the run's environment stay.
//
// The engine embeds this file (opencodetoolenv.go) and writes it as index.js
// in a directory of its own, which the run's configuration names with the
// variables as its `names` option, and as `restores` each moved one with the
// variable that holds its old value, after an `=` where it had one (opencode.go,
// OpenCode.WriteConfig). Plain ECMAScript with no imports, as the notes plugin is.
//
// OpenCode builds each shell command's environment as a copy of its own and
// hands it to a plugin's `create.before` shell hook before it spawns the
// command (measured on 2.3.2). Deleting a name there removes it from that
// command alone: the server's own environment, which its providers read their
// keys from, is untouched. setup awaits the registration, and OpenCode holds
// every prompt until every plugin's setup has resolved, so no command starts
// before it.

export default {
  id: "crewlet.toolenv",
  async setup(ctx) {
    const strings = (list) => (Array.isArray(list) ? list.filter((n) => typeof n === "string" && n !== "") : [])
    const names = strings(ctx?.options?.names)
    const restores = Object.entries(ctx?.options?.restores ?? {}).filter((pair) => pair.every((n) => typeof n === "string" && n !== ""))
    if (names.length === 0 && restores.length === 0) return undefined
    await ctx.shell.hook("create.before", (command) => {
      const env = command?.env
      if (env === null || typeof env !== "object") return
      for (const name of Object.keys(env)) {
        if (names.includes(name)) delete env[name]
      }
      for (const [name, was] of restores) {
        if (typeof env[was] !== "string") continue // the run moved nothing
        if (env[was].startsWith("=")) env[name] = env[was].slice(1)
        else delete env[name] // the box had none
        delete env[was]
      }
    })
    return undefined
  },
}
