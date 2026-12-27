package executor_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
// The script signals itself as it makes the first, and where it has written the
// second.
//
// Mutations, each red: leave the signals to the EXIT trap, and dash and busybox
// leave both; set them once the run directory is made, and every sh leaves it.
func TestAnAgyRunStoppedBeforeItsAgyStartsLeavesNothing(t *testing.T) {
	t.Parallel()
	for when, stopsAt := range map[string]string{
		"its run directory made": `mkdir -m 700 "$rd"`,
		"its roots written":      ` && cat "$ch/roots" > "$gn"`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				for signal, code := range map[string]int{"TERM": 143, "INT": 130, "HUP": 129} {
					t.Run(signal, func(t *testing.T) {
						t.Parallel()
						p, script := agyAlone(t, func(p executor.Paths) string { return ": > " + shellword.Quote(p.Home) + "/started\n" })
						run := startPieces(t, sh, cutInto(t, script, cut{stopsAt, stopsAt + " && kill -s " + signal + " $$"})).wait()
						if run.code != code {
							t.Errorf("the script exited %d, want %d:\n%s", run.code, code, run.stderr)
						}
						if _, err := os.Stat(filepath.Join(p.Home, "started")); !os.IsNotExist(err) {
							t.Fatalf("agy started (%v), so the signal came too late to test anything", err)
						}
						if _, err := os.Stat(filepath.Join(p.Home, "crewlet-agy-run")); !os.IsNotExist(err) {
							t.Errorf("the run directory is left (%v)", err)
						}
						if left, err := os.ReadDir(p.AgyGiven()); err != nil && !os.IsNotExist(err) || len(left) != 0 {
							t.Errorf("the roots left are %v (%v), want none", left, err)
						}
					})
				}
			})
		})
	}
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
					"node": "#!/bin/sh\n[ \"$2\" != checkouts ] || : > \"$4\"\n[ \"$2\" = run ] || exit 0\nmkdir -p " + chats + "\necho '{\"subtype\":\"ui_telemetry\"}' > " + chats + "/" + session + ".jsonl\n" +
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

// liveNaming is how a runner's script names a session's sub-agents for the live
// count: where agent's record is, the shell that counts the lines each holds as
// the run begins and defines the naming, the naming, and the file it writes.
type liveNaming struct {
	at                  func(agent string) string
	define, name, names string
}

// liveNamings is the naming of every runner whose script has one, of a session
// it continues in p's box.
var liveNamings = map[string]func(t *testing.T, p executor.Paths) liveNaming{
	executor.ClaudeCodeName: func(_ *testing.T, p executor.Paths) liveNaming {
		define, _, _ := executor.ClaudeThreads(p, namedSession)
		return liveNaming{func(agent string) string {
			return p.ClaudeConfigDir() + "/projects/-a b/" + namedSession + "/subagents/" + agent + ".jsonl"
		}, define, "crthreads", p.ClaudeAgentRecords()}
	},
	executor.KimiName: func(_ *testing.T, p executor.Paths) liveNaming {
		return liveNaming{func(agent string) string {
			return p.KimiSessions() + "/wd_a b/session_" + namedSession + "/agents/" + agent + "/wire.jsonl"
		}, executor.KimiThreads(p, "session_"+namedSession), "crthreads", p.KimiAgentRecords()}
	},
	executor.MuseName: func(t *testing.T, p executor.Paths) liveNaming {
		session := p.MuseSessions() + "/2026/12/22/" + namedSession
		plantFile(t, session+"/session.jsonl", "{}\n")
		return liveNaming{func(agent string) string { return session + "/subagent/" + agent + "/session.jsonl" },
			executor.MuseThreads(p, namedSession), "musechildren " + shellword.Quote(session), p.MuseChildRecords()}
	},
}

// EACH SUB-AGENT IS NAMED WITH THE LINES IT HELD ITSELF AS THE RUN BEGAN, one
// that began since with none and one gone since not at all, IN ONE PASS over
// both lists: the watcher names them each second, and a session keeps every
// sub-agent of all its runs.
//
// Mutations, each red: look each up in the whole list; keep the last one's lines
// for a sub-agent that was not listed.
func TestEverySubAgentIsNamedWithItsOwnLinesInOnePass(t *testing.T) {
	t.Parallel()
	const agents = 60
	for harness, naming := range liveNamings {
		t.Run(harness, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p := executor.Paths{Home: t.TempDir()}
				plantFile(t, p.JobScript(), "")
				named := naming(t, p)
				at := named.at
				late := []string{at("agent-7x"), at("agent-3x")}
				want := []string{"0 " + late[0], "0 " + late[1]}
				for i := range agents {
					agent := fmt.Sprintf("agent-%d", i)
					plantFile(t, at(agent), strings.Repeat("{}\n", i+1))
					if agent != "agent-7" {
						want = append(want, fmt.Sprintf("%d %s", i+1, at(agent)))
					}
				}
				slices.SortFunc(want, func(a, b string) int { return strings.Compare(a[strings.Index(a, "/"):], b[strings.Index(b, "/"):]) })
				q := shellword.Quote
				run := startPieces(t, sh, named.define+"rm "+q(at("agent-7"))+"\nfor f in "+q(late[0])+" "+q(late[1])+`; do mkdir -p "${f%/*}"; : > "$f"; done
read() { echo read >> looks; command read "$@"; }
sed() { echo sed >> looks; command sed "$@"; }
`+named.name+"\n").wait()
				if got := strings.Split(strings.TrimSpace(readIn(t, "", named.names)), "\n"); run.code != 0 || !slices.Equal(got, want) {
					t.Errorf("exit %d, the list reads\n%s\nwant\n%s\nthe script said:\n%s", run.code, strings.Join(got, "\n"),
						strings.Join(want, "\n"), run.stderr)
				}
				// EACH LIST GOES THROUGH ONE sed, and each line of both is read once,
				// beside a line of neither (a glob nothing matched, `wc`'s total), the
				// mark that both came whole and the end.
				looks := readIn(t, run.dir, "looks")
				if seds, reads := strings.Count(looks, "sed\n"), strings.Count(looks, "read\n"); reads == 0 || reads > 2*agents+4 || seds > 2 {
					t.Errorf("one naming of %d sub-agents ran sed %d times and read %d lines, want each list read once", agents, seds, reads)
				}
			})
		})
	}
}

// A NAMING THAT WAS NOT WHOLE LEAVES THE LAST GOOD NAMES, and none where there
// are none yet, saying it failed: the count takes a record's lines before once,
// as it is first named, so one named with none would count an earlier run's
// requests as this one's for good. The next naming writes them all. Kimi Code's
// main agent, named apart, is held to the same.
//
// Mutations, each red: go on where the lines before were not read; or take a list
// unread, a sort cut short or a name unwritten for the whole.
func TestANamingThatWasNotWholeLeavesTheLastGoodNames(t *testing.T) {
	t.Parallel()
	const sed, sort = `sed() { if [ -n "$broken" ] && `, `sort() { if [ -n "$broken" ]; then `
	for how, stands := range map[string]string{
		"the lines before unread":       sed + `[ "$1" = -n ]; then return 1; fi; command sed "$@"; }`,
		"the lines before read in part": sed + `[ "$1" = -n ]; then command sed "$@" | head -n 1; return 1; fi; command sed "$@"; }`,
		"the list unread":               sed + `[ "$1" != -n ]; then return 1; fi; command sed "$@"; }`,
		"unsorted":                      sort + `cat > /dev/null; return 1; fi; command sort "$@"; }`,
		"sorted in part":                sort + `command sort "$@" | head -n 2; return 1; fi; command sort "$@"; }`,
		"a name unwritten":              `printf() { if [ -n "$broken" ] && [ "$1" = '%s %s\n' ]; then return 1; fi; command printf "$@"; }`,
	} {
		for harness, naming := range liveNamings {
			t.Run(harness+"/"+how, func(t *testing.T) {
				t.Parallel()
				forEachShell(t, func(t *testing.T, sh boxShell) {
					p := executor.Paths{Home: t.TempDir()}
					plantFile(t, p.JobScript(), "")
					named := naming(t, p)
					earlier := []string{"agent-b", "agent-c"}
					main := ""
					if harness == executor.KimiName {
						earlier = append(earlier, "main")
						main = named.at("main") + "\n3\n"
					}
					for i, agent := range earlier {
						plantFile(t, named.at(agent), strings.Repeat("{}\n", i+1))
					}
					q := shellword.Quote
					late := named.at("agent-d")
					run := startPieces(t, sh, named.define+stands+`
names() { broken=$1; if `+named.name+`; then echo whole; else echo failed; fi; broken=
for f in `+q(named.names)+" "+q(p.CountRecord())+`; do [ ! -e "$f" ] || cat "$f"; done; }
names 1; names ""
mkdir -p `+q(filepath.Dir(late))+" && : > "+q(late)+`
names 1; names ""
`).wait()
					good := "1 " + named.at("agent-b") + "\n2 " + named.at("agent-c") + "\n"
					want := "failed\nwhole\n" + good + main + "failed\n" + good + main + "whole\n" + good + "0 " + late + "\n" + main
					if run.code != 0 || run.stdout != want {
						t.Errorf("exit %d, the namings and what each left:\n%s\nwant\n%s\nthe script said:\n%s", run.code,
							run.stdout, want, run.stderr)
					}
				})
			})
		}
	}
}
