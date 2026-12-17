package executor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// AN ANTIGRAVITY RUN IS OVER WHERE ITS AGENT CAME TO REST WITH WORK RUNNING, and
// stays so only until its next request: never where nothing runs, which agy
// leaves on by itself, nor where a note goes on from the rest, which is handed
// to agy whole.
//
// Mutations, each red: keep the rest past a request; keep one a note goes on
// from; drop the note; take an idle agent's.
func TestAnAntigravityRunIsOverOnlyWhileItsAgentRests(t *testing.T) {
	t.Parallel()
	const note = `{"decision":"continue","reason":"a note"}`
	for name, tc := range map[string]struct {
		idle, noted, asked bool
		over               bool
	}{
		"a shell left":    {over: true},
		"nothing left":    {idle: true},
		"a note taken":    {noted: true},
		"a later request": {asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				take := "cat > /dev/null"
				if tc.noted {
					take += "; printf '%s' " + shellword.Quote(note)
				}
				over, rests, asks, _, _ := executor.AgyOver(boxPaths(t), "{ "+take+"; }", "")
				script := "printf '%s' '{\"hookEventName\":\"Stop\",\"fullyIdle\":" + strconv.FormatBool(tc.idle) + "}' | ( " + rests + " )\n"
				if tc.asked {
					script += "( " + asks + " ) < /dev/null\n"
				}
				want := map[bool]string{true: "over\n", false: "on\n"}[tc.over]
				if tc.noted {
					want = note + want
				}
				if got := shellRun(t, sh, script+"os=1; if "+over+"; then echo over; else echo on; fi"); got != want {
					t.Errorf("the run is %q, want %q", got, want)
				}
			})
		})
	}
}

// agyStandIn is a harness that does as 1.5.30 does over the commands it is given:
// each in a process group of its own, a step of its transcript for each, its
// Stop run as its agent comes to rest, its next request asked for once a command
// that handled its signal ends, and its own end once none runs.
const agyStandIn = `
const { spawn, spawnSync } = require("child_process"), fs = require("fs")
const c = JSON.parse(fs.readFileSync(process.argv[2], "utf8")), step = (o) => fs.appendFileSync(c.transcript, JSON.stringify(o) + "\n")
let left = 0, asked
const leave = () => { if (left === 0 && !asked) process.exit(0) }
c.shells.forEach((cmd, i) => {
  left++
  step({ step_index: i + 2, source: "MODEL", type: "GENERIC", status: "RUNNING",
    content: "Tool is running as a background task with task id: c/task-" + (i + 2) + "\nTask Description: " + cmd + "\nTask logs are available at: file:///x" })
  spawn("sh", ["-c", cmd], { detached: true, stdio: "ignore" }).on("close", (code) => {
    left--
    if (code !== 0 || asked) return leave()
    asked = spawn("sh", ["-c", c.asks], { stdio: ["ignore", "pipe", "inherit"] })
    asked.stdout.on("data", (d) => console.log("answered " + d + " with " + left + " left"))
    asked.on("close", () => { asked = undefined; leave() })
  })
})
step({ step_index: 9, source: "SYSTEM", type: "SYSTEM_MESSAGE", status: "DONE", content: "Task id \"c/task-4\" finished with result: ok" })
const ready = setInterval(() => {
  if (!c.ready.every((f) => fs.existsSync(f))) return
  clearInterval(ready)
  spawnSync("sh", ["-c", c.rests], { input: JSON.stringify({ hookEventName: "Stop", fullyIdle: false, transcriptPath: c.transcript }) })
}, 20)
`

// AN ANTIGRAVITY RUN'S SHELLS END BEFORE IT DOES, one that handles the signal and
// one deaf to it alike, agy left to print and leave; its next request is refused
// only once they are all gone, since a step still running keeps the answer back;
// and the run names those that ran, never one that had finished.
//
// Mutations, each red: signal agy in their place; leave the deaf one; answer
// while one runs; name every command the transcript says ran.
func TestAnAntigravityRunsShellsEndBeforeItDoes(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, dir := boxPaths(t), t.TempDir()
		ready := []string{filepath.Join(dir, "handles"), filepath.Join(dir, "deaf")}
		shells := []string{
			`trap 'exit 0' TERM; : > ` + ready[0] + `; while :; do sleep 0.1; done`,
			`trap '' TERM; echo "a \ b" > ` + ready[1] + `; while :; do sleep 0.1; done`,
			`trap '' TERM; while :; do sleep 0.1; done`,
		}
		conf, program := filepath.Join(dir, "conf.json"), filepath.Join(dir, "agy.js")
		_, rests, asks, answer, script := executor.AgyOver(p, "", nodeForNotes(t)+" "+shellword.Quote(program)+" "+shellword.Quote(conf))
		raw, err := json.Marshal(map[string]any{"transcript": filepath.Join(dir, "transcript.jsonl"), "shells": shells,
			"ready": ready, "rests": rests, "asks": asks})
		if err != nil {
			t.Fatal(err)
		}
		for file, body := range map[string]string{conf: string(raw), program: agyStandIn} {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := shellRun(t, sh, script)
		at := strings.LastIndex(got, "\n[") + 1
		said, named := got[:at], got[at:]
		if want := "answered " + answer + " with 0 left\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		var stopped []struct{ ID, Command string }
		if err := json.Unmarshal([]byte(named), &stopped); err != nil {
			t.Fatalf("the shells named are %q: %v", named, err)
		}
		var commands []string
		for _, s := range stopped {
			commands = append(commands, s.Command)
		}
		slices.Sort(commands)
		want := slices.Sorted(slices.Values(shells[:2]))
		if !slices.Equal(commands, want) {
			t.Errorf("the run names %q, want %q", commands, want)
		}
	})
}
