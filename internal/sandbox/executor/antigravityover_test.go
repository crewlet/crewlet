package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// agyPlayback is Antigravity CLI as a recorded run of it was (internal/notehelper's
// testdata/agy/<release>/run-<name>). It writes that run's conversations and its stream, starts
// what it left running, each command a process group of its own, and fires the run directory's
// hooks on what the run's own were given, in turn. A run that ended by itself ends so then; any
// other says how it ended once it is interrupted, a hook under way ending with it, and leaves
// its commands running, as 1.5.30 does. What 1.6.4 wrote only as it went, that it canceled
// what still ran, is there only then. One unread has its main agent's transcript be no file
// once its hooks fired, and stays until its script says so.
const agyPlayback = `
const { spawn } = require("child_process"), fs = require("fs")
const c = JSON.parse(fs.readFileSync(process.argv[2], "utf8")), dir = process.env.HOME + "/.gemini/antigravity-cli"
const lines = (file) => fs.readFileSync(c.run + "/" + file, "utf8").trim().split("\n")
const stream = lines("stream.jsonl"), result = stream.pop()
const hooks = Object.values(JSON.parse(fs.readFileSync(".agents/hooks.json", "utf8")))[0]
const late = new Set()
for (const file of fs.readdirSync(c.run + "/brain", { recursive: true })) {
  const [, messages, id] = /^(.*\/messages)\/([^/]*)\.json$/.exec(file) ?? []
  if (id && fs.readFileSync(c.run + "/brain/" + file, "utf8").includes("was canceled"))
    [id + ".json", "undelivered/" + id].forEach((name) => late.add(c.run + "/brain/" + messages + "/" + name))
}
let lay = (filter) => fs.cpSync(c.run + "/brain", dir + "/brain", { recursive: true, filter })
const over = (code) => { lay(() => true); console.log(result); process.exit(code) }
let firing
process.on("SIGINT", () => { if (firing) process.kill(-firing.pid, "SIGKILL"); over(1) })
const fire = (command, input) => new Promise((over) => {
  firing = spawn("sh", ["-c", command], { detached: true, stdio: ["pipe", "ignore", "inherit"] })
  firing.on("close", () => { firing = undefined; over() })
  firing.stdin.on("error", () => {})
  firing.stdin.end(input)
})
const play = async () => {
  lay((from) => !late.has(from))
  fs.mkdirSync(dir + "/conversations", { recursive: true })
  fs.writeFileSync(dir + "/conversations/" + JSON.parse(stream[0]).conversation_id + ".db", "store")
  c.commands.forEach((command) => spawn("sh", ["-c", command], { detached: true, stdio: "ignore" }).unref())
  stream.forEach((line) => console.log(line))
  for (const line of lines("hooks.jsonl")) {
    const given = JSON.parse(line.replaceAll("/box/.gemini/antigravity-cli", dir))
    if (c.failure && given.hookEventName === "Stop") Object.assign(given, { terminationReason: "ERROR", error: c.failure })
    for (const hook of hooks[given.hookEventName]) await fire(hook.command, JSON.stringify(given))
  }
  if (c.unread) {
    const record = dir + "/brain/" + JSON.parse(stream[0]).conversation_id + "/.system_generated/logs/transcript_full.jsonl"
    const untold = process.env.HOME + "/.crewlet/agy-state/untold"
    lay = () => {}
    fs.rmSync(record)
    fs.mkdirSync(record)
    while (!fs.existsSync(untold) || !fs.statSync(untold).size) await new Promise((look) => setTimeout(look, 20))
  }
  if (c.ends) over(0)
  setInterval(() => {}, 1000)
}
play()
`

// agyPlayed is a recorded run to play back.
type agyPlayed struct {
	release, run string
	// commands is what it leaves running, ends whether it ended by itself, unread whether its
	// main agent's transcript is no file, and failure, where set, what that one's turn failed on.
	commands     []string
	ends, unread bool
	failure      string
}

// agyPlays is a box whose Antigravity CLI plays p back, its runs' scripts under sh.
func agyPlays(t *testing.T, sh boxShell, p agyPlayed) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	dir := t.TempDir()
	run, err := filepath.Abs(filepath.Join("..", "..", "notehelper", "testdata", "agy", p.release, "run-"+p.run))
	if err != nil {
		t.Fatal(err)
	}
	conf, err := json.Marshal(map[string]any{"run": run, "commands": append([]string{}, p.commands...), "ends": p.ends,
		"unread": p.unread, "failure": p.failure})
	if err != nil {
		t.Fatal(err)
	}
	agyWrite(t, filepath.Join(dir, "conf.json"), string(conf))
	agyWrite(t, filepath.Join(dir, "agy.js"), agyPlayback)
	q := shellword.Quote
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
		"case \"$1\" in --version) echo " + p.release + "; exit 0;; esac\n" +
		"exec " + q(nodeForNotes(t)) + " " + q(filepath.Join(dir, "agy.js")) + " " + q(filepath.Join(dir, "conf.json")) + " \"$@\"\n"})
	runsUnder(t, box, sh, "")
	return runner, box
}

// agyWrite writes body to path, its folder made first.
func agyWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// agyAskedTokens is what the recorded requests ns were charged: the stand-in model stated
// 68,712 input tokens and 999 more a request, 299 cached and one more, and 419 written and
// 11 more.
func agyAskedTokens(ns ...int) (input, output int) {
	for _, n := range ns {
		input += 68712 + 999*n + 299 + n
		output += 419 + 11*n
	}
	return input, output
}

// A RUN OF ANTIGRAVITY CLI IS COLLECTED WITH ALL IT DID, HOWEVER IT ENDED, each release's
// recorded runs played back through the run's own script: with the answer its stream held
// back behind a command left running, that command and the jobs it set named; with its
// sub-agents' requests counted and charged, one at work as the run ended said to be cut short;
// ended by the engine, by its cap, whoever's request met it, by its own failure, or by
// itself.
//
// Mutations, each red: read no records past the stream; charge none of a sub-agent's; wait for
// a command, a timer or a cron; end no run on the engine's word, its cap or its failure; name
// no command, or no job, or one that is over; say nothing of a sub-agent cut short; read the
// stop as a failure.
func TestAnAntigravityRunIsCollectedWithAllItDid(t *testing.T) {
	t.Parallel()
	const left = "echo BEGUN; sleep 231"
	waits := []string{"while :; do sleep 0.1; done"}
	jobs := []string{"in 5m0s (once): LATER, please", "0 * * * * (recurring): EVERY hour"}
	for name, tc := range map[string]struct {
		played agyPlayed
		cap    int
		held   bool // the engine is asked, and ends the run

		text, failure     string
		capped            bool
		asked             []int // the requests charged
		shells, scheduled []string
		cut               types.SubagentGap
		gap               types.SpendGapWhy
	}{
		"at rest, a command, a timer and a cron left": {played: agyPlayed{run: "rest", commands: waits},
			text: "W1", asked: []int{1, 2, 3, 4, 5, 6, 7, 8}, shells: []string{left}, scheduled: jobs},
		"its last turn failed": {played: agyPlayed{run: "rest", commands: waits, failure: "Error 500: it broke"},
			text: "W1", failure: "Error 500: it broke", asked: []int{1, 2, 3, 4, 5, 6, 7, 8}, shells: []string{left}, scheduled: jobs},
		"ended by the engine, two sub-agents at work": {played: agyPlayed{run: "restsubs", commands: waits}, held: true,
			text: "W1", asked: []int{1, 2, 5, 6}, shells: []string{left}, cut: types.SubagentCut, gap: types.SpendWhySubagentCut},
		"at its cap, two sub-agents at work": {played: agyPlayed{run: "turn", commands: waits}, cap: 5,
			failure: "turn cap", capped: true, asked: []int{1, 2, 5}, shells: []string{left}, cut: types.SubagentCut,
			gap: types.SpendWhySubagentCut},
		"by itself, a sub-agent's work read": {played: agyPlayed{run: "forms", ends: true},
			text: "W2", asked: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		"by itself, a daemon left": {played: agyPlayed{run: "daemon", ends: true},
			text: "W1", asked: []int{1, 2}, shells: []string{"echo UP; sleep 217"}},
		"by itself, its jobs all over": {played: agyPlayed{run: "jobs", ends: true}, text: "W5",
			asked: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, shells: []string{"echo D; sleep 232"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, release := range []string{"1.5.30", "1.6.4"} {
				t.Run(release, func(t *testing.T) {
					t.Parallel()
					played := tc.played
					played.release = release
					runner, box := agyPlays(t, boxShell{}, played)
					req := sandbox.RunRequest{Brief: "go", Limits: sandbox.Limits{MaxTurns: tc.cap}}
					if tc.held {
						req.Hold = newHoldRoute(t, `{"do":"end","why":"chosen"}`).url
					}
					_, res := runToEnd(t, runner, box, req)
					input, output := agyAskedTokens(tc.asked...)
					if res.Success != (tc.failure == "") || !strings.Contains(res.Error, tc.failure) || res.StoppedAtCap != tc.capped {
						t.Errorf("success %v, at its cap %v, %q; want the failure %q; its error stream:\n%s", res.Success,
							res.StoppedAtCap, res.Error, tc.failure, boxFile(t, box, executor.PathsFor(box).Err()))
					}
					if res.Text != tc.text {
						t.Errorf("its answer is %q, want %q", res.Text, tc.text)
					}
					if res.Turns != len(tc.asked) || res.InputTokens != input || res.OutputTokens != output {
						t.Errorf("%d requests charged %d tokens in and %d out, want %d, %d and %d", res.Turns, res.InputTokens,
							res.OutputTokens, len(tc.asked), input, output)
					}
					if !slices.Equal(res.ShellsStopped, tc.shells) || !slices.Equal(res.Scheduled, tc.scheduled) {
						t.Errorf("it left the commands %q and the jobs %q, want %q and %q", res.ShellsStopped, res.Scheduled, tc.shells, tc.scheduled)
					}
					if res.SubagentGap != tc.cut || res.SpendGapWhy != tc.gap {
						t.Errorf("its sub-agents fall short by %q and its spend by %q (%q), want %q and %q", res.SubagentGap,
							res.SpendGapWhy, res.SpendGap, tc.cut, tc.gap)
					}
				})
			}
		})
	}
}

// A RUN WHOSE END COULD NOT BE TOLD SAYS WHY on its error stream, and ends as agy leaves.
//
// Mutation: say nothing of it.
func TestAnAntigravityRunSaysWhyItsEndCouldNotBeTold(t *testing.T) {
	t.Parallel()
	runner, box := agyPlays(t, boxShell{}, agyPlayed{release: "1.6.4", run: "daemon", ends: true, unread: true})
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"})
	const why = "whether the run is over could not be told: a conversation's transcript could not be read"
	if said := boxFile(t, box, executor.PathsFor(box).Err()); !res.Success || res.Text != "W1" || !strings.Contains(said, why) {
		t.Errorf("the run is %v (%s), its answer %q; want W1, and %q on its error stream:\n%s", res.Success, res.Error, res.Text, why, said)
	}
}

// A RUN'S SCRIPT ENDS IT UNDER EVERY SH A BOX MAY HAVE, on what the helper says of it.
//
// Mutation: ask the helper in words one of them reads otherwise.
func TestAnAntigravityRunEndsUnderEverySh(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		runner, box := agyPlays(t, sh, agyPlayed{release: "1.6.4", run: "rest", commands: []string{"while :; do sleep 0.1; done"}})
		if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go"}); !res.Success || res.Text != "W1" || len(res.ShellsStopped) != 1 {
			t.Errorf("the run is %v (%s), its answer %q, its commands %q; want W1 and the one it left; its error stream:\n%s", res.Success,
				res.Error, res.Text, res.ShellsStopped, boxFile(t, box, executor.PathsFor(box).Err()))
		}
	})
}

// running reports whether pid runs; one only its parent has yet to reap does not.
func running(t *testing.T, pid string) bool {
	t.Helper()
	n, err := strconv.Atoi(pid)
	if err != nil {
		t.Fatalf("the pid recorded is %q", pid)
	}
	if stat, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil && strings.Contains(string(stat), ") Z ") {
		return false
	}
	return syscall.Kill(n, 0) == nil
}

// THE COMMANDS AN ANTIGRAVITY RUN LEFT END WITH IT, agy gone first and leaving them, as
// 1.5.30 does interrupted (measured): one that handles its signal, one deaf to it, and one
// whose own shell dies of it and leaves a deaf process behind. AGY FIRST: it starts a hook as
// it does a command, and sends the request whose hook a signal ended (measured on 1.6.5 too).
// Whether the run is over is asked with how many of them there are, the hook among them.
//
// Mutations, each red: signal none; leave the deaf one; look for the groups once agy is gone,
// or again before the second signal; signal them before the interrupt; say one more is there.
func TestTheCommandsAnAntigravityRunLeftEndWithIt(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, dir := boxPaths(t), t.TempDir()
		pids := []string{filepath.Join(dir, "handles"), filepath.Join(dir, "deaf"), filepath.Join(dir, "left")}
		commands := []string{
			`trap 'exit 0' TERM; echo $$ > ` + pids[0] + `; while :; do sleep 0.1; done`,
			`trap '' TERM; echo $$ > ` + pids[1] + `; while :; do sleep 0.1; done`,
			`sh -c 'trap "" TERM; echo $$ > ` + pids[2] + `; while :; do sleep 0.1; done'; :`,
		}
		conf, err := json.Marshal(map[string]any{"commands": commands, "ready": pids})
		if err != nil {
			t.Fatal(err)
		}
		agyWrite(t, filepath.Join(dir, "conf.json"), string(conf))
		agyWrite(t, filepath.Join(dir, "leaves.js"), `
const { spawn } = require("child_process"), fs = require("fs"), c = JSON.parse(fs.readFileSync(process.argv[2], "utf8"))
const start = (command) => spawn("sh", ["-c", command], { detached: true, stdio: "ignore" })
const hook = start("while :; do sleep 0.1; done").on("close", () => console.log("made a request"))
process.on("SIGINT", () => { process.kill(-hook.pid, "SIGKILL"); console.log("interrupted"); process.exit(1) })
c.commands.forEach((command) => start(command).unref())
setInterval(() => { if (c.ready.every((file) => fs.existsSync(file) && fs.statSync(file).size)) fs.writeFileSync(process.argv[2] + ".ready", "") }, 20)
`)
		q, asked := shellword.Quote, filepath.Join(dir, "asked")
		agyWrite(t, p.AgyRest(), "{}")
		executor.WriteHostProgram(t, p.AgyNoteHelper(), "#!/bin/sh\necho \"$@\" >> "+q(asked)+"\n")
		harness := q(nodeForNotes(t)) + " " + q(filepath.Join(dir, "leaves.js")) + " " + q(filepath.Join(dir, "conf.json"))
		said := shellRun(t, sh, "sleep() { command sleep 0.05; }\n"+
			executor.AgyEnds(p, harness, "[ -e "+q(filepath.Join(dir, "conf.json.ready"))+" ]"))
		if want := "interrupted\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		looks, err := os.ReadFile(asked)
		if err != nil || strings.Count(string(looks), " -shells 4") != strings.Count(string(looks), "\n") {
			t.Errorf("of a hook and three commands the run's helper was asked (%v)\n%s\nwant four each time", err, looks)
		}
		for _, file := range pids {
			pid, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if running(t, strings.TrimSpace(string(pid))) {
				t.Errorf("the command %s outlived the run", filepath.Base(file))
			}
		}
	})
}
