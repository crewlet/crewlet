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
// them for a negative n, in the `logs/` of a conversation's folder.
func agyRecordedSteps(t *testing.T, n int) string {
	t.Helper()
	steps := slices.Collect(strings.Lines(agyRecorded(t, "background.transcript.jsonl")))
	if n >= 0 {
		steps = steps[:n]
	}
	file := filepath.Join(t.TempDir(), "logs", "transcript.jsonl")
	agyWrite(t, file, strings.Join(steps, ""))
	return file
}

// agyWaits has the end of each of transcript's commands, its task's number in tasks,
// wait for the agent, as agy keeps a message until it hands it over: a file in the
// `messages/` beside `logs/`, and a mark of its name in `undelivered/`.
func agyWaits(t *testing.T, transcript string, tasks ...string) {
	t.Helper()
	raw, err := os.ReadFile("../../notehelper/testdata/agy/1.5.30/message-finished.json")
	if err != nil {
		t.Fatal(err)
	}
	messages := filepath.Join(filepath.Dir(filepath.Dir(transcript)), "messages")
	for _, task := range tasks {
		agyWrite(t, filepath.Join(messages, "end-"+task+".json"), strings.ReplaceAll(string(raw), "@TASK@", "@CONVERSATION@/task-"+task))
		agyWrite(t, filepath.Join(messages, "undelivered", "end-"+task), "")
	}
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
// agent's to read it in, told of it yet or not; nor where the hook's answer goes on
// from the rest, which is handed to agy whole. ONE THE ENGINE ENDED IS OVER whatever
// waits for its agent, and so is one whose turn failed, after which agy opens no other
// and never leaves (measured on 1.5.30 and 1.6.4). Read off what 1.5.30 wrote.
//
// Mutations, each red: keep the rest past a request; keep one an answer goes on
// from; drop the answer; take an idle agent's; ask the transcript nothing; ask for
// no process; read no message that waits; go by neither the engine's end nor the
// failure; take a mark still being written for one.
func TestAnAntigravityRunIsOverOnlyWhileItsAgentRests(t *testing.T) {
	t.Parallel()
	const note, lets, failed = `{"decision":"continue","reason":"a note"}`, "{}", "background-failed.stop.json"
	const ended, marking = "printf '%s\\n' - chosen > ", ": > "
	for name, tc := range map[string]struct {
		stop, says string // the rest recorded, a turn's its agent ended for none; the hook's answer
		ends       string // what marks the engine's end as the hook returns
		idle       bool
		asked      bool // a request follows
		finished   bool // the transcript says both commands ended
		waits      bool // their ends wait for the agent
		gone       bool // no process of either is left
		over       bool
	}{
		"a command left":                        {over: true},
		"nothing left":                          {idle: true},
		"a note taken":                          {says: note},
		"let go for what waits":                 {says: lets, waits: true, gone: true},
		"a later request":                       {asked: true},
		"finished since":                        {finished: true},
		"finished since, the agent yet untold":  {waits: true},
		"ended, yet to be noted":                {gone: true},
		"ended by the engine, nothing running":  {ends: ended, waits: true, gone: true, over: true},
		"an end still being marked":             {ends: marking, waits: true, gone: true},
		"nothing left, ended by the engine":     {ends: ended, idle: true},
		"failed, its commands' ends waiting":    {stop: failed, waits: true, gone: true, over: true},
		"failed, a request after what ended it": {stop: failed, waits: true, gone: true, asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, stop, steps, shells := boxPaths(t), "background.stop.json", agyStepsAtRest, "echo 4242"
				take := "cat > /dev/null; printf '%s' " + shellword.Quote(tc.says)
				if tc.ends != "" {
					take += "; " + tc.ends + shellword.Quote(p.HoldEnded())
				}
				if tc.stop != "" {
					stop = tc.stop
				}
				if tc.finished {
					steps = -1
				}
				if tc.gone {
					shells = ":"
				}
				transcript := agyRecordedSteps(t, steps)
				if tc.waits {
					agyWaits(t, transcript, "2", "4")
				}
				rest := agyRecordedRest(t, stop, transcript)
				if tc.idle {
					rest = strings.Replace(rest, `"fullyIdle":false`, `"fullyIdle":true`, 1)
				}
				functions, over, rests, asks := executor.AgyRest(p, "{ "+take+"; }")
				script := functions + "agyshells() { " + shells + "; }\n" +
					"printf '%s' " + shellword.Quote(rest) + " | ( " + rests + " )\n"
				if tc.asked {
					script += "( " + asks + " ) < /dev/null\n"
				}
				want := tc.says + map[bool]string{true: "over\n", false: "on\n"}[tc.over]
				if got := shellRun(t, sh, script+"os=1; if "+over+"; then echo over; else echo on; fi"); got != want {
					t.Errorf("the run is %q, want %q", got, want)
				}
			})
		})
	}
}

// WHAT THE SCRIPT SAYS OF A RUN IT ENDS is what 1.5.30 recorded: the commands
// still running at the rest, not one that had finished, whose end the agent was told
// of or not, and the failure the agent came to rest on, as JSON spells it; of
// commands since ended, none. OF A TURN A HOOK ENDED, as the run's cap does, that is
// the hook's words, which its transcript ends on and the rest's record leaves empty
// (measured on 1.5.30 and 1.6.4): a run its cap stopped is never read as answered.
//
// Mutations, each red: name a finished command, a canceled one, or one whose end
// waits; take the failure for none, or an idle rest for a failure; read a hook's
// words off the record, or any turn's off the transcript.
func TestAnAntigravityRestNamesWhatRanAndWhatFailed(t *testing.T) {
	t.Parallel()
	const failure = "generating and executing: Error 400, Message: STANDIN-REFUSED the request, Status: INVALID_ARGUMENT, Details: []"
	const said, hooked = `"terminationReason":"NO_TOOL_CALL"`, `"terminationReason":"TERMINAL_CUSTOM_HOOK"`
	const refused = "crewlet: the run is over, with only background shells left" // the words it was recorded on
	first, second := "2 while :; do date +%s >> $HOME/beat; sleep 1; done",
		`4 trap '' TERM; echo "quoted"; while :; do date +%s >> $HOME/beat; sleep 1; done`
	for name, tc := range map[string]struct {
		stop     string
		steps    int
		reason   string // why the turn ended, in place of its agent having said all
		waits    []string
		failure  string
		commands []string
	}{
		"at the rest":              {"background.stop.json", agyStepsAtRest, said, nil, "", []string{first, second}},
		"one's end waiting":        {"background.stop.json", agyStepsAtRest, said, []string{"4"}, "", []string{first}},
		"once they ended":          {"background.stop.json", -1, said, nil, "", nil},
		"a rest that failed":       {"background-failed.stop.json", -1, said, nil, failure, nil},
		"a turn a hook ended":      {"background.stop.json", -1, hooked, nil, refused, nil},
		"a hook's, saying nothing": {"background.stop.json", agyStepsAtRest, hooked, nil, "", []string{first, second}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				functions, _, _, _ := executor.AgyRest(boxPaths(t), "")
				rest, transcript := filepath.Join(t.TempDir(), "rest"), agyRecordedSteps(t, tc.steps)
				agyWaits(t, transcript, tc.waits...)
				agyWrite(t, rest, strings.Replace(agyRecordedRest(t, tc.stop, transcript), said, tc.reason, 1))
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

// A REQUEST THAT COMES ONCE THE RUN IS OVER IS REFUSED: by the run's own mark, the
// record of the ending removed as the shells are gone, and by the engine's, whose rest it
// leaves for the run's stop to read. IT WAITS FOR THAT STOP, or agy would leave on the
// refusal's words with nothing to say the run had been ended; but never as long as its
// hook's limit, past which agy sends the request. With neither mark, it is the run's next
// step.
//
// Mutations, each red: ask only for the record of the ending; take the rest from the
// stop; answer before the stop is through; wait for it past the hook's limit.
func TestAnAntigravityRequestPastTheEndIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ended   bool // the engine ended the run, and its rest's record stands
		through int  // the look at which the stop is through, 0 as the request comes, -1 for never
		refused bool
		looks   int // how many it takes, -1 for as many as its hook leaves it
	}{
		"a run that goes on":               {through: -1},
		"its stop through":                 {refused: true},
		"ended by the engine":              {ended: true, through: 3, refused: true, looks: 3},
		"ended, its stop held up for good": {ended: true, through: -1, refused: true, looks: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, looks := boxPaths(t), filepath.Join(t.TempDir(), "looks")
				_, _, asks, answer, _ := executor.AgyOver(p, "", ":")
				if tc.through != 0 {
					agyWrite(t, p.AgyAtRest(), "{}\n")
				} else {
					agyWrite(t, p.Over(), "")
				}
				if tc.ended {
					agyWrite(t, p.HoldEnded(), "-\nchosen\n")
				}
				script := `sleep() { echo "$1" >> ` + shellword.Quote(looks) + `; [ "$(($(wc -l < ` + shellword.Quote(looks) + `)))" -ne ` +
					strconv.Itoa(tc.through) + ` ] || : > ` + shellword.Quote(p.Over()) + "; }\n"
				want := map[bool]string{true: answer}[tc.refused]
				if got := shellRun(t, sh, script+"( "+asks+" ) < /dev/null"); got != want {
					t.Errorf("the request is answered %q, want %q", got, want)
				}
				if _, err := os.Stat(p.AgyAtRest()); os.IsNotExist(err) == tc.ended {
					t.Errorf("the record of the rest: %v, kept %v", err, tc.ended)
				}
				raw, err := os.ReadFile(looks)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				took, waited := strings.Fields(string(raw)), 0.0
				for _, s := range took {
					n, err := strconv.ParseFloat(s, 64)
					if err != nil {
						t.Fatalf("it looked again after %q: %v", s, err)
					}
					waited += n
				}
				switch {
				case tc.looks >= 0 && len(took) != tc.looks:
					t.Errorf("it looked %d times for the stop, want %d", len(took), tc.looks)
				case tc.looks < 0 && (waited < 2 || waited > float64(executor.AgyHookTimeout)*0.7):
					t.Errorf("it waited %.1f s for a stop whose second look takes two, under a hook's limit of %d s", waited, executor.AgyHookTimeout)
				}
			})
		})
	}
}

// A REST IN A RUN THAT IS OVER, as of the turn its refused request opened, TAKES NOTHING
// AND KEEPS NO RECORD: a note taken there would reach nobody, and the record would let
// the next request pass for one of a run that goes on.
//
// Mutations, each red: take in a run the engine ended; take in one its stop ended.
func TestAnAntigravityRestPastTheEndTakesNothing(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]func(executor.Paths) string{
		"ended by the engine": executor.Paths.HoldEnded, "ended by its stop": executor.Paths.Over,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p := boxPaths(t)
				_, _, rests, _ := executor.AgyRest(p, "{ cat > /dev/null; echo taken; }")
				agyWrite(t, mark(p), "-\nchosen\n")
				if got := shellRun(t, sh, "echo '{}' | ( "+rests+" )"); got != "" {
					t.Errorf("the rest answers %q", got)
				}
				if _, err := os.Stat(p.AgyAtRest()); !os.IsNotExist(err) {
					t.Errorf("the rest is kept (%v)", err)
				}
			})
		})
	}
}

// agyStandIn is a harness that does as 1.5.30 does over the commands it is given:
// each in a process group of its own, and so its hooks, a step of its transcript for
// each, its Stop run as its agent comes to rest, its next request asked for once a
// command that handled its signal ends, and made where that hook did not end by itself,
// and its own end once none runs. One that wakes has a message waiting for its agent as
// its Stop returns, which it opens a turn on; one that stays had a turn fail with one
// waiting, and leaves on a signal alone.
const agyStandIn = `
const { spawn, spawnSync } = require("child_process"), fs = require("fs")
const c = JSON.parse(fs.readFileSync(process.argv[2], "utf8")), step = (o) => fs.appendFileSync(c.transcript, JSON.stringify(o) + "\n")
let left = 0, asked
const leave = () => { if (left === 0 && !asked && !c.stays) process.exit(0) }
const ask = () => {
  asked = spawn("sh", ["-c", c.asks], { detached: true, stdio: ["ignore", "pipe", "inherit"] })
  asked.stdout.on("data", (d) => console.log("answered " + d + " with " + left + " left"))
  asked.on("close", (code) => { if (code !== 0) console.log("made a request"); asked = undefined; leave() })
}
if (c.stays) {
  process.on("SIGINT", () => { console.log("interrupted"); process.exit(1) })
  setTimeout(() => { console.log("never ended"); process.exit(1) }, 9000)
}
c.shells.forEach((cmd, i) => {
  left++
  step({ step_index: i + 2, source: "MODEL", type: "GENERIC", status: "RUNNING",
    content: "Tool is running as a background task with task id: c/task-" + (i + 2) + "\nTask Description: " + cmd + "\nTask logs are available at: file:///x" })
  spawn("sh", ["-c", cmd], { detached: true, stdio: "ignore" }).on("close", (code) => {
    left--
    if (code !== 0 || asked) return leave()
    ask()
  })
})
step({ step_index: 9, source: "SYSTEM", type: "SYSTEM_MESSAGE", status: "DONE", content: "Task id \"c/task-5\" finished with result: ok" })
const ready = setInterval(() => {
  if (!c.ready.every((f) => fs.existsSync(f))) return
  clearInterval(ready)
  spawnSync("sh", ["-c", c.rests], { input: JSON.stringify({ hookEventName: "Stop", fullyIdle: false, error: c.failure,
    terminationReason: c.failure ? "ERROR" : "NO_TOOL_CALL", transcriptPath: c.transcript }) })
  if (c.wakes) ask()
}, 20)
`

// agyRun has the stand-in, as conf has it, come to rest under p's script, its Stop
// around take, and answers what the script printed: what the stand-in said and how the
// run ended, and what the run's last line says of it. before goes ahead of the script.
func agyRun(t *testing.T, sh boxShell, p executor.Paths, take, before string, conf map[string]any) (said string, end agyEnd) {
	t.Helper()
	dir := t.TempDir()
	file, program := filepath.Join(dir, "conf.json"), filepath.Join(dir, "agy.js")
	_, rests, asks, _, script := executor.AgyOver(p, take, nodeForNotes(t)+" "+shellword.Quote(program)+" "+shellword.Quote(file))
	conf["transcript"], conf["rests"], conf["asks"] = filepath.Join(dir, "transcript.jsonl"), rests, asks
	raw, err := json.Marshal(conf)
	if err != nil {
		t.Fatal(err)
	}
	agyWrite(t, file, string(raw))
	agyWrite(t, program, agyStandIn)
	got := shellRun(t, sh, before+script)
	at := strings.LastIndex(got, "\n{") + 1
	if err := json.Unmarshal([]byte(got[at:]), &end); err != nil {
		t.Fatalf("the run's last line is %q: %v", got[at:], err)
	}
	return got[:at], end
}

// agyEnd is the line a run's script ends its stream with: how the script ended it.
type agyEnd struct {
	Error  string
	Shells []struct{ ID, Command string }
}

// A RUN THE ENGINE ENDED GETS NO FURTHER REQUEST, though a message that waits has agy
// open a turn as its Stop hook returns: it is refused once the script has ended the run,
// which so ends on its answer, agy leaving by itself.
//
// Mutations, each red: end the run over a command left alone; answer before the stop; end
// the hook that waits for the stop as one of the agent's commands.
func TestAnEndedAntigravityRunGetsNoFurtherRequest(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p := boxPaths(t)
		take := "{ cat > /dev/null; printf '%s\\n' - chosen > " + shellword.Quote(p.HoldEnded()) + "; }"
		said, end := agyRun(t, sh, p, take, "", map[string]any{"shells": []string{}, "ready": []string{}, "wakes": true})
		if want := "answered " + executor.AgyOverAnswer + " with 0 left\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		if end.Error != "" || len(end.Shells) != 0 {
			t.Errorf("the run ends on %+v, want no failure and no command", end)
		}
	})
}

// A RUN WHOSE TURN FAILED WITH NOTHING LEFT RUNNING IS ENDED, as agy neither opens a
// turn on a message that came while its Stop hook held nor leaves (measured on 1.5.30
// and 1.6.4), and its failure is the run's.
//
// Mutations, each red: end the run over a command left alone; leave the failure out.
func TestAnAntigravityRunWhoseTurnFailedIsEnded(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		const failure = "generating and executing: Error 500"
		said, end := agyRun(t, sh, boxPaths(t), "", "sleep() { command sleep 0.05; }\n",
			map[string]any{"shells": []string{}, "ready": []string{}, "stays": true, "failure": failure})
		if want := "interrupted\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		if end.Error != failure || len(end.Shells) != 0 {
			t.Errorf("the run ends on %+v, want its failure %q and no command", end, failure)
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
		said, end := agyRun(t, sh, p, "", "", map[string]any{"shells": shells, "ready": ready, "failure": failure})
		if want := "answered " + executor.AgyOverAnswer + " with 0 left\ncode 0 over 1\n"; said != want {
			t.Errorf("the run said %q, want %q", said, want)
		}
		if end.Error != failure {
			t.Fatalf("the run ends on the failure %q, want %q", end.Error, failure)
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
