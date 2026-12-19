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

	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// agyStepsAtRest is how many of the recorded steps 1.5.30 had written as the
// agent of background.transcript.jsonl came to rest: two loops running, a short
// command finished. The rest say how the loops ended, one canceled, one killed.
const agyStepsAtRest = 9

// agyRecordedSteps is a transcript holding the first n of those steps, all of
// them for a negative n.
func agyRecordedSteps(t *testing.T, n int) string {
	t.Helper()
	steps := slices.Collect(strings.Lines(agyRecorded(t, "background.transcript.jsonl")))
	if n >= 0 {
		steps = steps[:n]
	}
	file := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(file, []byte(strings.Join(steps, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// agyRecordedRest is the input 1.5.30 gave the Stop of a run of ours in name,
// its conversation's transcript at transcript.
func agyRecordedRest(t *testing.T, name, transcript string) string {
	t.Helper()
	return strings.ReplaceAll(agyRecorded(t, name), "@TRANSCRIPT@", transcript)
}

// agyRecorded is a file recorded of 1.5.30, its box's home written /box.
func agyRecorded(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "agy", "1.5.30", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// AN ANTIGRAVITY RUN IS OVER WHERE ITS AGENT CAME TO REST WITH A COMMAND RUNNING,
// and stays so only until its next request: never where nothing runs, which agy
// leaves on by itself; nor where what ran has finished since, whose turn is the
// agent's to read it in; nor where a note goes on from the rest, which is handed
// to agy whole. Read off what 1.5.30 wrote.
//
// Mutations, each red: keep the rest past a request; keep one a note goes on
// from; drop the note; take an idle agent's; ask the transcript nothing; ask for
// no process.
func TestAnAntigravityRunIsOverOnlyWhileItsAgentRests(t *testing.T) {
	t.Parallel()
	const note = `{"decision":"continue","reason":"a note"}`
	for name, tc := range map[string]struct {
		idle, noted, asked, finished, gone bool
		over                               bool
	}{
		"a command left":         {over: true},
		"nothing left":           {idle: true},
		"a note taken":           {noted: true},
		"a later request":        {asked: true},
		"finished since":         {finished: true},
		"ended, yet to be noted": {gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				take := "cat > /dev/null"
				if tc.noted {
					take += "; printf '%s' " + shellword.Quote(note)
				}
				steps := agyStepsAtRest
				if tc.finished {
					steps = -1
				}
				rest := agyRecordedRest(t, "background.stop.json", agyRecordedSteps(t, steps))
				if tc.idle {
					rest = strings.Replace(rest, `"fullyIdle":false`, `"fullyIdle":true`, 1)
				}
				functions, over, rests, asks := executor.AgyRest(boxPaths(t), "{ "+take+"; }")
				script := functions + "agyshells() { echo 4242; }\n"
				if tc.gone {
					script = functions + "agyshells() { :; }\n"
				}
				script += "printf '%s' " + shellword.Quote(rest) + " | ( " + rests + " )\n"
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

// WHAT THE SCRIPT SAYS OF A RUN IT ENDS is what 1.5.30 recorded: the commands
// still running at the rest, not the one that had finished, and the failure the
// agent came to rest on, as JSON spells it; of commands since ended, none.
//
// Mutations, each red: name a finished command, or a canceled one; take the
// failure for none, or an idle rest for a failure.
func TestAnAntigravityRestNamesWhatRanAndWhatFailed(t *testing.T) {
	t.Parallel()
	const failure = "generating and executing: Error 400, Message: STANDIN-REFUSED the request, Status: INVALID_ARGUMENT, Details: []"
	for name, tc := range map[string]struct {
		stop     string
		steps    int
		failure  string
		commands []string
	}{
		"at the rest": {"background.stop.json", agyStepsAtRest, "", []string{
			"2 while :; do date +%s >> $HOME/beat; sleep 1; done",
			`4 trap '' TERM; echo "quoted"; while :; do date +%s >> $HOME/beat; sleep 1; done`}},
		"once they ended":    {"background.stop.json", -1, "", nil},
		"a rest that failed": {"background-failed.stop.json", -1, failure, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				functions, _, _, _ := executor.AgyRest(boxPaths(t), "")
				rest := filepath.Join(t.TempDir(), "rest")
				if err := os.WriteFile(rest, []byte(agyRecordedRest(t, tc.stop, agyRecordedSteps(t, tc.steps))), 0o600); err != nil {
					t.Fatal(err)
				}
				out := shellRun(t, sh, functions+`printf '{"error":"%s","shells":[%s]}' "$(agyfailed `+shellword.Quote(rest)+
					`)" "$(agyleft `+shellword.Quote(rest)+`)"`)
				var got struct {
					Error  string
					Shells []struct{ ID, Command string }
				}
				if err := json.Unmarshal([]byte(out), &got); err != nil {
					t.Fatalf("the script says %s: %v", out, err)
				}
				var commands []string
				for _, s := range got.Shells {
					commands = append(commands, s.ID+" "+s.Command)
				}
				slices.Sort(commands)
				if got.Error != tc.failure || !slices.Equal(commands, tc.commands) {
					t.Errorf("the script says it failed with %q and ran %q, want %q and %q", got.Error, commands, tc.failure, tc.commands)
				}
			})
		})
	}
}

// A REQUEST THAT COMES ONCE THE SHELLS ARE GONE IS STILL PAST THE END: the
// record of the ending is removed for it to be answered, and the run's own mark
// that it is over is what says so. With neither, it is the run's next step.
//
// Mutation: ask only for the record of the ending.
func TestAnAntigravityRequestPastTheEndIsRefused(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := boxPaths(t)
		_, _, asks, answer, _ := executor.AgyOver(p, "", ":")
		if got := shellRun(t, sh, "( "+asks+" ) < /dev/null"); got != "" {
			t.Errorf("a run that goes on is answered %q", got)
		}
		if err := os.WriteFile(p.Over(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := shellRun(t, sh, "( "+asks+" ) < /dev/null"); got != answer {
			t.Errorf("a request past the end is answered %q, want %q", got, answer)
		}
	})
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
step({ step_index: 9, source: "SYSTEM", type: "SYSTEM_MESSAGE", status: "DONE", content: "Task id \"c/task-5\" finished with result: ok" })
const ready = setInterval(() => {
  if (!c.ready.every((f) => fs.existsSync(f))) return
  clearInterval(ready)
  spawnSync("sh", ["-c", c.rests], { input: JSON.stringify({ hookEventName: "Stop", fullyIdle: false, error: c.failure, transcriptPath: c.transcript }) })
}, 20)
`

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

// AN ANTIGRAVITY RUN'S SHELLS END BEFORE IT DOES, one that handles the signal,
// one deaf to it and one whose own shell dies of it and leaves a deaf process
// behind alike, agy left to print and leave; its next request is refused
// only once they are all gone, since a step still running keeps the answer back;
// and the run names those that ran, never one that had finished, and the failure
// its agent rested on.
//
// Mutations, each red: signal agy in their place; leave the deaf one; answer
// while one runs; leave the failure out; look for the groups again before the
// second signal; name every command the transcript says ran.
func TestAnAntigravityRunsShellsEndBeforeItDoes(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, dir := boxPaths(t), t.TempDir()
		ready := []string{filepath.Join(dir, "handles"), filepath.Join(dir, "deaf"), filepath.Join(dir, "left")}
		const failure = `the model said "no" \ left`
		shells := []string{
			`trap 'exit 0' TERM; : > ` + ready[0] + `; while :; do sleep 0.1; done`,
			`trap '' TERM; echo "a \ b" > ` + ready[1] + `; while :; do sleep 0.1; done`,
			`sh -c 'trap "" TERM; echo $$ > ` + ready[2] + `; while :; do sleep 0.1; done'; :`,
			`trap '' TERM; while :; do sleep 0.1; done`,
		}
		conf, program := filepath.Join(dir, "conf.json"), filepath.Join(dir, "agy.js")
		_, rests, asks, answer, script := executor.AgyOver(p, "", nodeForNotes(t)+" "+shellword.Quote(program)+" "+shellword.Quote(conf))
		raw, err := json.Marshal(map[string]any{"transcript": filepath.Join(dir, "transcript.jsonl"), "shells": shells,
			"ready": ready, "rests": rests, "asks": asks, "failure": failure})
		if err != nil {
			t.Fatal(err)
		}
		for file, body := range map[string]string{conf: string(raw), program: agyStandIn} {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := shellRun(t, sh, script)
		at := strings.LastIndex(got, "\n{") + 1
		said, named := got[:at], got[at:]
		if want := "answered " + answer + " with 0 left\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		var end struct {
			Error  string
			Shells []struct{ ID, Command string }
		}
		if err := json.Unmarshal([]byte(named), &end); err != nil || end.Error != failure {
			t.Fatalf("the run's last line is %q (%v), want its failure %q", named, err, failure)
		}
		var commands []string
		for _, s := range end.Shells {
			commands = append(commands, s.Command)
		}
		slices.Sort(commands)
		want := slices.Sorted(slices.Values(shells[:3]))
		if !slices.Equal(commands, want) {
			t.Errorf("the run names %q, want %q", commands, want)
		}
		left, err := os.ReadFile(ready[2])
		if err != nil {
			t.Fatal(err)
		}
		if pid := strings.TrimSpace(string(left)); running(t, pid) {
			t.Errorf("process %s, which its command's shell left behind, outlived the run", pid)
		}
	})
}
