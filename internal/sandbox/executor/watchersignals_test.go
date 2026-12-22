package executor_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// aloneIn is the shell that runs a whole script as its box does: at home, its
// stand-ins, in home's bin, first on PATH.
func aloneIn(t *testing.T, home string, standIns map[string]string) string {
	t.Helper()
	for name, script := range standIns {
		executor.WriteHostProgram(t, filepath.Join(home, "bin", name), script)
	}
	q := shellword.Quote
	return "export HOME=" + q(home) + " TMPDIR=" + q(home) + " PATH=" + q(filepath.Join(home, "bin")) + ":\"$PATH\"\n"
}

// agyAlone is the whole script of a new Antigravity CLI conversation whose agy
// does run, its output where its own loops read it, and the box it is for.
func agyAlone(t *testing.T, run func(p executor.Paths) string) (p executor.Paths, script string) {
	t.Helper()
	p = executor.Paths{Home: t.TempDir()}
	for file, body := range map[string]string{p.AgyStage() + "/AGENTS.md": "x\n", p.AgyAgent(): "crewlet-0123\n",
		p.AgyBrief(): "{}\n", p.JobScript(): ""} {
		plantFile(t, file, body)
	}
	executor.WriteHostProgram(t, p.AgyNoteHelper(), "#!/bin/sh\necho /srv/web > "+shellword.Quote(p.AgyCheckouts())+"/roots\n")
	return p, aloneIn(t, p.Home, map[string]string{"agy": "#!/bin/sh\n" +
		"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" + run(p)}) +
		"exec > " + shellword.Quote(p.Result()) + "\n" + executor.AgyScript(p)
}

// AN AGY RUN STOPPED BEFORE ITS AGY STARTS LEAVES NOTHING, under every sh a box
// may have: neither its run directory, which holds the run's server settings,
// nor the file of its roots, which a directory other boxes share would keep.
// The script signals itself where it has written the second.
//
// Mutation: leave the signals to the EXIT trap, and dash and busybox leave both.
func TestAnAgyRunStoppedBeforeItsAgyStartsLeavesNothing(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for signal, code := range map[string]int{"TERM": 143, "INT": 130, "HUP": 129} {
			t.Run(signal, func(t *testing.T) {
				t.Parallel()
				p, script := agyAlone(t, func(p executor.Paths) string { return ": > " + shellword.Quote(p.Home) + "/started\n" })
				const written = ` && cat "$ch/roots" > "$gn"`
				run := startPieces(t, sh, cutInto(t, script, cut{written, written + " && kill -s " + signal + " $$"})).wait()
				if run.code != code {
					t.Errorf("the script exited %d, want %d:\n%s", run.code, code, run.stderr)
				}
				if _, err := os.Stat(filepath.Join(p.Home, "started")); !os.IsNotExist(err) {
					t.Fatalf("agy started (%v), so the signal came too late to test anything", err)
				}
				if _, err := os.Stat(filepath.Join(p.Home, "crewlet-agy-run")); !os.IsNotExist(err) {
					t.Errorf("the run directory is left (%v)", err)
				}
				if left, err := os.ReadDir(p.AgyGiven()); err != nil || len(left) != 0 {
					t.Errorf("the roots left are %v (%v), want none", left, err)
				}
			})
		}
	})
}

// signalsRecorded is a `kill` that notes, in $FAKE_DIR, each loop beside a
// script as it probes (`loops`), and from `named` on that it still does
// (`idle.<pid>`), and whether each pid the script signals is one it has not
// reaped (`signalled`). The over-watch's is left out: that loop ends with the
// harness, an instant before its stop.
const signalsRecorded = `kill() {
  __me=$(exec sh -c 'echo $PPID')
  case "$1" in
  -0) [ "$__me" = "$$" ] || { echo "$__me" >> "$FAKE_DIR/loops"; [ ! -e "$FAKE_DIR/named" ] || : > "$FAKE_DIR/idle.$__me"; } ;;
  "${opid:--}") ;;
  [0-9]*) [ "$__me" != "$$" ] || if command kill -0 "$1" 2> /dev/null; then echo "$1 held"; else echo "$1 reaped"; fi >> "$FAKE_DIR/signalled" ;;
  esac
  command kill "$@"
}
`

// untilLoopsSettle is the part of a stand-in harness that waits until its
// script's loops have written files, then until each loop has probed again or is
// gone, its pid reaped.
func untilLoopsSettle(files ...string) string {
	var b strings.Builder
	for _, file := range files {
		fmt.Fprintf(&b, "until [ -s %s ]; do sleep 0.01; done\n", shellword.Quote(file))
	}
	return b.String() + `: > "$FAKE_DIR/named"
for w in $(sort -u "$FAKE_DIR/loops"); do until [ -e "$FAKE_DIR/idle.$w" ] || ! kill -0 "$w" 2> /dev/null; do sleep 0.01; done; done
`
}

// A SCRIPT SIGNALS NO LOOP OF ITS OWN IT HAS ALREADY REAPED: one that has
// written all it is for, long before its harness ends, stays until it is told,
// or its pid could be another process's by then, in a `direct` box any of the
// engine's user's.
//
// Mutations, each red: end the loop that names agy's conversation, the one that
// stops a refused tool, or the one that names Qwen Code's chat, once it has.
func TestAScriptSignalsNoLoopItHasReaped(t *testing.T) {
	t.Parallel()
	const session = "0b5e0000-0000-4000-8000-0000000000d1"
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, tc := range map[string]struct {
			script func(t *testing.T) string
			loops  int
		}{
			"agy": {func(t *testing.T) string {
				// ITS REFUSED TOOL RAN, so the script tells it to end too.
				_, script := agyAlone(t, func(p executor.Paths) string {
					return "trap '' TERM\ncat > /dev/null\n" +
						`printf '{"event":"init","conversation_id":"` + session + `"}\n'` + "\n" +
						`printf '{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"schedule"}}\n{}\n'` + "\n" +
						untilLoopsSettle(p.SessionReport(), p.AgyDenied())
				})
				return script
			}, 2},
			"qwen": {func(t *testing.T) string {
				p := executor.Paths{Home: t.TempDir()}
				plantFile(t, p.JobScript(), "")
				chats := shellword.Quote(p.QwenDir() + "/projects/-p/chats")
				return aloneIn(t, p.Home, map[string]string{
					"qwen": "#!/bin/sh\necho " + qwenCapturedRelease + "\n",
					"node": "#!/bin/sh\n[ \"$2\" = run ] || exit 0\nmkdir -p " + chats + "\necho '{}' > " + chats + "/" + session + ".jsonl\n" +
						untilLoopsSettle(p.CountRecord()),
				}) + executor.QwenScript(p, session)
			}, 1},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				run := startPieces(t, sh, signalsRecorded+tc.script(t)).wait()
				if run.code != 0 {
					t.Fatalf("the script exited %d:\n%s", run.code, run.stderr)
				}
				// ITS FIRST SIGNAL TO EACH: a loop may go between a later probe and its signal.
				first := map[string]string{}
				for _, line := range strings.Split(strings.TrimSpace(readIn(t, run.dir, "signalled")), "\n") {
					pid, whose, _ := strings.Cut(line, " ")
					if _, seen := first[pid]; !seen {
						first[pid] = whose
					}
				}
				held := 0
				for pid, whose := range first {
					if whose == "held" {
						held++
					} else {
						t.Errorf("the script signalled %s, a loop's it had reaped", pid)
					}
				}
				if held != tc.loops && !t.Failed() {
					t.Errorf("the script signalled %d loops of its own, want %d: %v", held, tc.loops, first)
				}
			})
		}
	})
}

// namedAgents is the box of a Claude Code session with the sub-agents earlier,
// each holding as many lines as its place, and where a sub-agent's transcript
// is.
func namedAgents(t *testing.T, earlier ...string) (p executor.Paths, at func(agent string) string) {
	t.Helper()
	p = executor.Paths{Home: t.TempDir()}
	at = func(agent string) string {
		return p.ClaudeConfigDir() + "/projects/-a b/" + namedSession + "/subagents/" + agent + ".jsonl"
	}
	plantFile(t, p.JobScript(), "")
	for i, agent := range earlier {
		plantFile(t, at(agent), strings.Repeat("{}\n", i+1))
	}
	return p, at
}

const namedSession = "0b5e0000-0000-4000-8000-0000000000d2"

// THE LAST NAMING STANDS OVER A KILLED WATCHER'S: what the watcher left running,
// here its sort, held past the grace, writes its older list on into a file of
// its own, never into the one the script moved into place.
//
// Mutation: write into the staging file the watcher left, and the list loses
// the sub-agent that started last.
func TestARunsLastNamingStandsOverAKilledWatchers(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		p, at := namedAgents(t, "agent-b", "agent-c")
		define, start, stop := executor.ClaudeThreads(p, namedSession)
		// THE SCRIPT IS OVER ONCE THE HELD SORT'S NAMING IS, which holds its output.
		run := startPieces(t, sh, `sort() { if ( set -C; : > held ) 2> /dev/null; then until [ -e over ]; do command sleep 0.01; done; fi; command sort "$@"; }
`+executor.EndFunction(300*time.Millisecond)+define+start+"until [ -e held ]; do sleep 0.01; done\n: > "+shellword.Quote(at("agent-a"))+
			"\n"+stop+"crthreads\n: > over\n").wait()
		want := "0 " + at("agent-a") + "\n1 " + at("agent-b") + "\n2 " + at("agent-c") + "\n"
		if got := readIn(t, "", p.ClaudeAgentRecords()); run.code != 0 || got != want {
			t.Errorf("exit %d, the list reads\n%s\nwant\n%s\nthe script said:\n%s", run.code, got, want, run.stderr)
		}
	})
}
