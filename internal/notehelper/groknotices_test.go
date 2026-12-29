package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// grokReleases are the releases whose records (testdata/grok/<release>/notices-*.jsonl) the
// notices are read off: the last Grok Build this was measured on, and the first.
var grokReleases = []string{"2.0.30", "2.0.15"}

// grokLog is release's recorded log of a run that left a sub-agent and a shell, a line
// each: its first turn started; the sub-agent ended; that turn settled; a turn opened on
// the end, and was recognised as one, and settled; and the same of the shell, whose turn
// goes on.
func grokLog(t *testing.T, release string) []string {
	t.Helper()
	return grokLines(t, release, "log")
}

// The lines of [grokLog].
const (
	grokFirstTurn = iota
	grokSubEnded
	grokFirstSettled
	grokSubTurn
	grokSubTold
	_ // its turn settled
	grokShellEnded
	grokShellTurn
)

// noticed gives b's hook the records release's notices are read off: the run's stream, and
// Grok's log, which holds an earlier run's of the same session whole as this one begins.
func (b *grokBox) noticed(t *testing.T, release string) {
	t.Helper()
	dir := t.TempDir()
	b.f.log, b.f.stream = filepath.Join(b.home, ".grok", "logs", "unified.jsonl"), filepath.Join(dir, "result.json")
	b.f.daemonStart = filepath.Join(dir, "daemon-start")
	earlier := strings.Join(grokLog(t, release)[:grokShellTurn], "")
	write(t, b.f.log, earlier)
	write(t, b.f.daemonStart, strconv.Itoa(len(earlier))+" unified.jsonl\n")
	write(t, b.f.stream, readFixture(t, "grok/"+release+"/notices-stream.jsonl"))
}

// logs has Grok's log grow by lines, and streams the run's stream.
func (b grokBox) logs(t *testing.T, lines ...string)    { t.Helper(); grow(t, b.f.log, lines...) }
func (b grokBox) streams(t *testing.T, lines ...string) { t.Helper(); grow(t, b.f.stream, lines...) }

// grow appends lines to the file at path.
func grow(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(strings.Join(lines, "")); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A HELD RUN GOES ON AS ITS HARNESS HAS SOMETHING TO TELL ITS AGENT: Grok Build opens a turn
// on each end of its agent's background work, but none before its Stop hook returns, so the
// hook lets go at the end of a piece it was handed, by that piece's own record, and for one
// Grok's log says it has opened no turn on. It answers nothing, says nothing of the
// engine's, and beats the turn Grok opens. The engine is told of no change first: it would
// take the work as over and end the run for good, or say the end a second time.
//
// Mutations, each red: ask with the look that never lets go; tell the engine that nothing
// tells the agent; answer something; start no beat; read no notice; let no capped run go
// that has two steps left.
func TestAHeldGrokRunGoesOnAsItHasSomethingToTellItsAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends   func(t *testing.T, b grokBox, log []string)
		capped bool
	}{
		"a sub-agent it lists": {ends: func(t *testing.T, b grokBox, _ []string) {
			grow(t, b.sub, `{"type":"turn_ended","status":"success"}`+"\n")
		}},
		"a shell it lists": {ends: func(t *testing.T, b grokBox, _ []string) {
			raw, _ := os.ReadFile(b.terminal)
			write(t, b.terminal, strings.Replace(string(raw), "status: running", "status: succeeded", 1))
		}},
		"a sub-agent's end in Grok's log": {ends: func(t *testing.T, b grokBox, log []string) { b.logs(t, log[grokSubEnded]) }},
		"a shell's end in Grok's log":     {ends: func(t *testing.T, b grokBox, log []string) { b.logs(t, log[grokShellEnded]) }},
		"a match in Grok's log": {ends: func(t *testing.T, b grokBox, _ []string) {
			b.logs(t, grokLines(t, grokReleases[0], "match")[0])
		}},
		"with two steps left": {capped: true, ends: func(t *testing.T, b grokBox, log []string) {
			b.logs(t, log[grokShellEnded])
		}},
	} {
		for _, release := range grokReleases {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b, rig, log := newGrokBox(t), &stopRig{}, grokLog(t, release)
					b.noticed(t, release)
					if tc.capped {
						b.capped(t, 5, 3)
					}
					b.logs(t, log[grokFirstTurn])
					e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":3600}`)}}
					done := make(chan string, 1)
					go func() { done <- b.fire(t.Context(), rig.ask(e), b.stop) }()
					time.Sleep(20 * time.Minute)
					tc.ends(t, b, log)
					came := time.Now()
					if out := cameWithin(t, done); out != "" {
						t.Errorf("the hook answered %q, want nothing", out)
					}
					if took := time.Since(came); took > 10*time.Second {
						t.Errorf("the hook let go %v after the end, want within a look", took)
					}
					for _, try := range e.all() {
						if want := (holdReport{Work: grokBoth, Tells: true}); !reflect.DeepEqual(withoutSteps(try.report), want) {
							t.Errorf("the engine was told %+v, want both pieces at work, by a harness that tells its agent "+
								"itself, and nothing else", try.report)
						}
					}
					if _, err := os.Stat(b.f.ended); !os.IsNotExist(err) || readSaid(b.f.say) != 0 ||
						!reflect.DeepEqual(rig.beats, []int{0}) {
						t.Errorf("end marked %v, said %d, beats %v: want no end, no note of the engine's kept, and the turn "+
							"beaten once", err == nil, readSaid(b.f.say), rig.beats)
					}
				})
			})
		}
	}
}

// withoutSteps is a report with the steps left out.
func withoutSteps(r holdReport) holdReport {
	r.StepsLeft = nil
	return r
}

// capped has b's run held to limit steps with made of them taken, by its daemon log.
func (b *grokBox) capped(t *testing.T, limit, made int) {
	t.Helper()
	b.f.limit, b.f.daemonLogs = limit, filepath.Join(b.home, ".grok", "agent-host", "daemon-logs")
	b.f.home = b.home
	write(t, filepath.Join(b.f.daemonLogs, "daemon-1.log"), strings.Repeat(grokStepPrefix+"{}\n", made))
}

// A GROK RUN THE ENGINE ENDED IS GIVEN NO FURTHER TURN: Grok opens one on an end once its
// Stop hook returns, past the engine's end, and past the cap where fewer steps are left than
// it takes. So an end with no steps for its turn is told to the engine at once, as untold,
// one Grok's log alone tells included, and the hook stays, the run's end marked, until the
// script has ended Grok, as it does where a notice came with the engine's word. Steps are
// counted at each look, since a sub-agent at work spends them. Any other end lets it go at
// once: Grok saves the turn's memory only after. The words the run ended on are kept.
//
// Mutations, each red: let go whatever steps are left; count them as the hook starts alone;
// stay at every end, or at none; look at no notice once told to end; leave out an end the
// Stop's list does not name; list an ended piece as at work; keep a later turn's words.
func TestAGrokRunTheEngineEndedIsGivenNoFurtherTurn(t *testing.T) {
	t.Parallel()
	const over = `{"do":"end","why":"chosen"}`
	for name, tc := range map[string]struct {
		limit, made int
		spends      bool   // the sub-agent takes one more step before it ends
		ends        string // when the sub-agent ends, "" for never
		want        []holdReport
		stays       bool
	}{
		"an end while it holds, one step left": {limit: 5, made: 4, ends: "later", stays: true,
			want: []holdReport{{Work: grokBoth, Tells: true}, {Work: grokBoth[1:], Untold: []string{grokSub}, Tells: true}}},
		"an end while it holds, its steps spent meanwhile": {limit: 5, made: 3, spends: true, ends: "later", stays: true,
			want: []holdReport{{Work: grokBoth, Tells: true}, {Work: grokBoth[1:], Untold: []string{grokSub}, Tells: true}}},
		"an end as it answered, no step left": {limit: 5, made: 5, ends: "before", stays: true,
			want: []holdReport{{Work: []heldWork{}, Untold: []string{grokSub}, Tells: true}}},
		"nothing ended, one step left":            {limit: 5, made: 4, stays: true, want: []holdReport{{Work: grokBoth, Tells: true}}},
		"nothing ended, two steps left":           {limit: 5, made: 3, want: []holdReport{{Work: grokBoth, Tells: true}}},
		"nothing ended, no cap":                   {want: []holdReport{{Work: grokBoth, Tells: true}}},
		"an end with the engine's word, no cap":   {ends: "with it", stays: true, want: []holdReport{{Work: grokBoth, Tells: true}}},
		"an end with the engine's word, one left": {limit: 5, made: 4, ends: "with it", stays: true, want: []holdReport{{Work: grokBoth, Tells: true}}},
	} {
		for _, release := range grokReleases {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b, log := newGrokBox(t), grokLog(t, release)
					b.noticed(t, release)
					b.f.report = b.f.log
					if tc.limit > 0 {
						b.capped(t, tc.limit, tc.made)
					}
					b.logs(t, log[grokFirstTurn])
					ends := func() {
						b.logs(t, log[grokSubEnded])
						grow(t, b.sub, `{"type":"turn_ended","status":"success"}`+"\n")
					}
					e, stop := &bubbleEngine{answers: []engineAnswer{told(over)}}, b.stop
					switch tc.ends {
					case "before":
						ends()
						stop = regexp.MustCompile(`"backgroundTasks":\[[^]]*\]`).ReplaceAllString(stop, `"backgroundTasks":[]`)
					case "later":
						e.answers = []engineAnswer{told(`{"do":"hold","wait_seconds":300}`), told(over)}
						if tc.spends {
							time.AfterFunc(30*time.Second, func() { grow(t, filepath.Join(b.f.daemonLogs, "daemon-1.log"), grokStepPrefix+"{}\n") })
						}
						time.AfterFunc(time.Minute, ends)
					case "with it":
						e.as = sync.OnceFunc(ends)
					}
					start := time.Now()
					out := b.fire(t.Context(), (&stopRig{}).ask(e), stop)
					tries := e.all()
					heard := tries[len(tries)-1].at
					if stayed := time.Since(heard) >= hookEndWait; out != "" || stayed != tc.stays {
						t.Errorf("told to end, the hook answered %q and stayed %v, want nothing, and still there: %v", out, time.Since(heard), tc.stays)
					}
					if at := heard.Sub(start); tc.ends == "later" && (at < time.Minute || at > time.Minute+10*time.Second) {
						t.Errorf("the engine heard of the end %v in, want within a look of it, a minute in", at)
					}
					var got []holdReport
					for _, try := range tries {
						got = append(got, withoutSteps(try.report))
					}
					if !reflect.DeepEqual(got, tc.want) {
						t.Errorf("the engine was told %+v, want %+v", got, tc.want)
					}
					mark, _ := os.ReadFile(b.f.ended)
					size, _, _ := strings.Cut(string(mark), "\n")
					if n, err := strconv.Atoi(size); err != nil || n == 0 || !strings.HasSuffix(string(mark), "\nchosen\n") {
						t.Errorf("the end marked %q, want the size of Grok's log and the engine's why", mark)
					}
					// A turn that came all the same, and ended.
					b.fire(t.Context(), (&stopRig{}).ask(e), strings.ReplaceAll(stop, "MAIN-DONE", "LATER"))
					if said, _ := os.ReadFile(b.f.out); string(said) != `"MAIN-DONE"` {
						t.Errorf("the run's last words are kept as %s, want those it was ended on", said)
					}
				})
			})
		}
	}
}

// A HOOK THAT COULD NOT MARK ITS RUN'S END LETS ITS HARNESS GO: the script ends a run by
// that mark alone, so nobody would come for one that stayed.
//
// Mutation: stay whatever was marked.
func TestAHookThatCouldNotMarkItsRunsEndLetsItsHarnessGo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		b.noticed(t, grokReleases[0])
		b.capped(t, 5, 4)
		b.f.ended = filepath.Join(t.TempDir(), "gone", "hold-ended")
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
		start := time.Now()
		out := b.fire(t.Context(), (&stopRig{}).ask(e), b.stop)
		if took := time.Since(start); out != "" || took > 10*time.Second || len(e.all()) != 1 {
			t.Errorf("told to end %d times, the hook answered %q and left after %v, want once, nothing, and at once",
				len(e.all()), out, took)
		}
	})
}

// A NOTICE WAITS FROM ITS LINE IN GROK'S LOG UNTIL THE TURN OPENED ON IT IS RECOGNISED: a
// sub-agent's by its own id, a shell's by its call's, which the run's stream alone pairs
// with the number Grok's log names it by. A sub-agent resumed ends again under one id, and
// waits again.
//
// Mutations, each red: take no turn for one opened; take the shell's number for the id its
// turn names.
func TestANoticeWaitsUntilItsTurnIsOpened(t *testing.T) {
	t.Parallel()
	for _, release := range grokReleases {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			b, log := newGrokBox(t), grokLog(t, release)
			b.noticed(t, release)
			n := newGrokNotices(b.f, grokSession)
			for i, line := range append(log, log[grokSubEnded], log[grokSubTold], log[grokShellTurn]) {
				b.logs(t, line)
				waits := map[int]bool{grokSubEnded: true, grokFirstSettled: true, grokSubTurn: true, grokShellEnded: true,
					grokShellTurn: true, len(log): true}[i]
				if got := n.wait(); got != waits {
					t.Errorf("past line %d a notice waits: %v, want %v: %s", i, got, waits, line)
				}
			}
		})
	}
}

// A MATCH THE AGENT ASKED TO BE TOLD OF WAITS AS AN END DOES, for a turn that names the shell
// by its number where an end's names the call that left it. One the agent saw itself, waiting
// on the shell, waits still while the shell runs, as Grok opens a turn on it all the same.
//
// Mutations, each red: read no match; read one as an end; take one turn for every match; look
// for the turn under the shell's call; take a look at a shell still running for its end.
func TestAMatchWaitsUntilItsTurnIsOpened(t *testing.T) {
	t.Parallel()
	for _, release := range grokReleases {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			b, lines := newGrokBox(t), grokLines(t, release, "match")
			b.noticed(t, release)
			b.streams(t, readFixture(t, "grok/"+release+"/notices-matched.jsonl"),
				strings.Replace(readFixture(t, "grok/"+release+"/notices-await.jsonl"), `"status":"completed","exit_code":0`,
					`"status":"running","exit_code":null`, 1))
			n := newGrokNotices(b.f, grokSession)
			// Both matches, then the turn opened on each; and the shell's end, told last.
			end := grokLog(t, release)[grokShellEnded]
			for i, line := range []string{lines[0], lines[2], lines[1], lines[3], end} {
				b.logs(t, line)
				if got, want := n.wait(), i != 3; got != want {
					t.Errorf("past line %d a notice waits: %v, want %v: %s", i, got, want, line)
				}
			}
		})
	}
}

// grokLines is release's recorded lines of a kind (notices-<kind>.jsonl).
func grokLines(t *testing.T, release, kind string) []string {
	t.Helper()
	lines := strings.SplitAfter(readFixture(t, "grok/"+release+"/notices-"+kind+".jsonl"), "\n")
	return lines[:len(lines)-1]
}

// NOTICES THAT WAIT TOGETHER ARE TOLD IN ONE TURN, opened on the first; Grok's log has a line
// for each of the others and names none, so a line tells of the next that waits. None waits
// past them, and one that comes later waits as ever. Nothing of a shell whose end the agent
// saw itself, with `Await`, is among them, its end or a match before it.
//
// Mutations, each red: read no line of the others; have one tell of all; have one tell of
// the last; have one tell of a shell whose end the agent saw; take a turn on one end of a
// piece for one on each; have a match wait past the end the agent saw of its shell.
func TestNoticesThatWaitTogetherAreToldInOneTurn(t *testing.T) {
	t.Parallel()
	for _, release := range grokReleases {
		log, shared := grokLog(t, release), grokLines(t, release, "shared")
		match, shell, turn, beside, agent := shared[0], shared[1], shared[2], shared[3], log[grokSubEnded]
		for name, tc := range map[string]struct {
			seen  bool // the agent has seen the shell's end
			lines []string
			waits []bool
		}{
			"two":                    {lines: []string{match, shell, turn, beside}, waits: []bool{true, true, true, false}},
			"three":                  {lines: []string{match, shell, agent, turn, beside, beside}, waits: []bool{true, true, true, true, true, false}},
			"twice the same":         {lines: []string{agent, agent, log[grokSubTold], beside}, waits: []bool{true, true, true, false}},
			"one later":              {lines: []string{match, shell, turn, beside, agent}, waits: []bool{true, true, true, false, true}},
			"in the order they came": {lines: []string{match, shell, agent, turn, beside, log[grokSubTold]}, waits: []bool{true, true, true, true, true, false}},
			"beside a shell whose end it saw": {seen: true, lines: []string{match, shell, agent, agent, log[grokSubTold], beside},
				waits: []bool{false, false, true, true, true, false}},
		} {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				b := newGrokBox(t)
				b.noticed(t, release)
				if tc.seen {
					b.streams(t, readFixture(t, "grok/"+release+"/notices-await.jsonl"))
				}
				n := newGrokNotices(b.f, grokSession)
				for i, line := range tc.lines {
					b.logs(t, line)
					if got := n.wait(); got != tc.waits[i] {
						t.Errorf("past line %d a notice waits: %v, want %v: %s", i, got, tc.waits[i], line)
					}
				}
			})
		}
	}
}

// ONLY A NOTICE BOTH RECORDS TELL WHOLE LETS A HELD RUN GO: let go for a turn Grok never
// opens, its agent rests with nobody holding it. So an end the agent saw itself,
// another session's, an earlier run's, one of a piece the stream names nowhere, a line not
// whole yet, and a log or a stream that cannot be read leave the run held for all it left.
//
// Mutations, each red: read past no launch's size; take any session's; take an end the agent
// saw for one that waits; take a piece the stream does not name for one; go by the log alone.
func TestOnlyANoticeBothRecordsTellLetsAGrokRunGo(t *testing.T) {
	t.Parallel()
	for name, lay := range map[string]func(t *testing.T, b *grokBox, log []string, release string){
		"an earlier run's": func(*testing.T, *grokBox, []string, string) {},
		"one its agent saw": func(t *testing.T, b *grokBox, log []string, release string) {
			b.streams(t, readFixture(t, "grok/"+release+"/notices-await.jsonl"))
			b.logs(t, log[grokShellEnded])
		},
		"another session's": func(t *testing.T, b *grokBox, log []string, _ string) {
			b.logs(t, strings.ReplaceAll(log[grokShellEnded], grokSession, "11111111-2222-4333-8444-555555555555"))
		},
		"a piece the stream names nowhere": func(t *testing.T, b *grokBox, log []string, _ string) {
			b.logs(t, strings.ReplaceAll(log[grokShellEnded], grokShellID, "999999"))
		},
		"a line not whole yet": func(t *testing.T, b *grokBox, log []string, _ string) {
			b.logs(t, strings.TrimSuffix(log[grokShellEnded], "\n"))
		},
		"a launch that measured no log": func(t *testing.T, b *grokBox, log []string, _ string) {
			write(t, b.f.daemonStart, "0 daemon-1.log\n")
			b.logs(t, log[grokShellEnded])
		},
		"no log": func(t *testing.T, b *grokBox, _ []string, _ string) {
			if err := os.Remove(b.f.log); err != nil {
				t.Fatal(err)
			}
		},
		"no stream": func(t *testing.T, b *grokBox, log []string, _ string) {
			b.logs(t, log[grokShellEnded])
			if err := os.Remove(b.f.stream); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for _, release := range grokReleases {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				b := newGrokBox(t)
				b.noticed(t, release)
				lay(t, &b, grokLog(t, release), release)
				work, err := newGrokWatch(b.input(t), b.f).asked(t.Context())
				if err != nil || !reflect.DeepEqual(work, grokBoth) {
					t.Errorf("the look is %+v (%v), want both pieces at work", work, err)
				}
			})
		}
	}
}

// A SHELL IS PAIRED WITH ITS CALL BY THE NUMBER GROK'S WORDS NAME LAST, its command standing
// before it, or by the file its output is kept in where they name none.
//
// Mutations, each red: the first number of the words; the file alone.
func TestAShellIsPairedWithItsCallByItsNumber(t *testing.T) {
	t.Parallel()
	for name, words := range map[string]string{
		"its words name it":               `"output_file":"","summary":"Command \"run task 7 now\" is still running after 0.5s (block_until_ms) and has been moved to the background as task 856582."`,
		"its words name it over a line":   `"output_file":"","summary":"Command \"echo a\necho b\" is still running after 1s (block_until_ms) and has been moved to the background as task 856582."`,
		"its file does, and no word":      `"output_file":"/box/.grok/agent-host/projects/box/terminals/856582.txt","summary":"Command started in the background."`,
		"both do, its command a number's": `"output_file":"/box/.grok/agent-host/projects/box/terminals/856582.txt","summary":"Command \"task 9 \" moved to the background as task 856582."`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := &grokNotices{calls: map[string]string{}, seen: map[string]bool{}}
			n.streamed([]byte(`{"type":"tool_call_update","rawOutput":{"type":"BackgroundTaskStarted","task_id":"call_9",` + words + `}}` + "\n"))
			if want := map[string]string{grokShellID: "call_9"}; !reflect.DeepEqual(n.calls, want) {
				t.Errorf("the shell is paired %v, want %v", n.calls, want)
			}
		})
	}
}
