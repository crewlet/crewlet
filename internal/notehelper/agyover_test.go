package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// overs is the exit status of one look at whether b's run is over, shells being the
// commands agy runs, and what it says.
func (b agyBox) overs(t *testing.T, shells int, take bool) (int, string) {
	t.Helper()
	f := b.f
	f.shells, f.take = shells, take
	var out, errs bytes.Buffer
	code := runAgyOver(t.Context(), f, strings.NewReader(""), &out, &errs, os.Getenv)
	if out.Len() > 0 {
		t.Errorf("the look wrote %q on its stdout, want nothing", out.String())
	}
	return code, errs.String()
}

// rested keeps the main agent's rest as its Stop does, changed by change.
func (b agyBox) rested(t *testing.T, change func(*agyRest)) {
	t.Helper()
	rest := agyRest{Conversation: b.main(), Transcript: b.kept.transcript(), Ended: agySaidAll}
	if change != nil {
		change(&rest)
	}
	raw, err := json.Marshal(rest)
	if err != nil {
		t.Fatal(err)
	}
	write(t, b.state.rest(), string(raw))
}

// main is the id of b's main conversation.
func (b agyBox) main() string { return filepath.Base(filepath.Dir(string(b.kept))) }

// leaves has the conversation parent have started the sub-agent id, long done with its turn,
// which left what the call of tool with args started running. Idle is what its Stop said:
// whether agy waits for nothing of it.
func (b agyBox) leaves(t *testing.T, parent agyKeptDir, id string, idle bool, tool string, args map[string]any) {
	t.Helper()
	b.starts(t, parent, id, "Probe", 1, time.Hour)
	b.said(t, id, agyTurn{Idle: idle}, time.Hour)
	write(t, agyKept(b.f.dir, id).transcript(), agyLeaves(t, id, tool, args))
}

// A RUN IS OVER ONCE ITS MAIN AGENT RESTS WITH NOTHING TO COME TO IT, on each release's own
// record: with a command, a timer or a cron alone left. It goes on while a sub-agent
// works; while a message agy opens a turn on waits; where a command the record says runs
// is gone, whose end is on the way; and with nothing left, or a daemon alone, which agy
// leaves by itself, whichever agent's. An end the engine gave it, a turn that failed or a
// cap that was met ends it whatever is left, and none ends it before its agent rests but
// the last.
//
// Mutations, each red: end a run whose sub-agent works, or has a job to come; whose agent
// has a message to come; whose command is gone, a sub-agent's daemon taken for it or not;
// with nothing left; with a daemon left, or by a record that lags agy's own word. Wait on a
// timer or a cron; on a failed turn; on the engine's end; look at no rest.
func TestAnAgyRunIsOverOnceNothingIsToComeToItsAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run    string
		box    func(t *testing.T, r agyRun)
		shells int
		over   bool
	}{
		"a command, a timer and a cron left": {run: "rest", shells: 1, over: true},
		"a command left, and it is gone":     {run: "rest"},
		"a timer and a cron left": {run: "rest", over: true, box: func(t *testing.T, r agyRun) {
			r.kept.waits(t, "m1", r.message(t, "canceled", r.main+"/task-2"))
		}},
		"a message to come": {run: "rest", shells: 1, box: func(t *testing.T, r agyRun) {
			r.kept.waits(t, "m1", r.message(t, "running", r.main+"/task-2"))
		}},
		"its sub-agents at work": {run: "restsubs", shells: 1},
		"its sub-agent's job to come": {run: "rest", shells: 1, box: func(t *testing.T, r agyRun) {
			r.leaves(t, r.kept, agySub, false, agyScheduleTool, map[string]any{"DurationSeconds": "600"})
		}},
		"a command left, and it is gone, not its sub-agent's daemon": {run: "rest", shells: 1, box: func(t *testing.T, r agyRun) {
			r.leaves(t, r.kept, agySub, true, "run_command", map[string]any{"CommandLine": "make", "IsDaemon": true})
		}},
		"a command left, and its sub-agent's daemon": {run: "rest", shells: 2, over: true, box: func(t *testing.T, r agyRun) {
			r.leaves(t, r.kept, agySub, true, "run_command", map[string]any{"CommandLine": "make", "IsDaemon": true})
		}},
		"a command left, agy waiting for nothing": {run: "rest", shells: 1, box: func(t *testing.T, r agyRun) {
			r.rested(t, func(rest *agyRest) { rest.Idle = true })
		}},
		"a daemon left":                    {run: "daemon", shells: 1},
		"a daemon left, its jobs all over": {run: "jobs", shells: 1},
		"nothing left":                     {run: "forms"},
		"its agent at work": {run: "rest", shells: 1, box: func(t *testing.T, r agyRun) {
			if err := os.Remove(r.state.rest()); err != nil {
				t.Fatal(err)
			}
		}},
		"its sub-agents at work, the engine's end": {run: "restsubs", over: true, box: func(t *testing.T, r agyRun) {
			write(t, r.f.ended, "-\nchosen\n")
		}},
		"its sub-agents at work, a turn that failed": {run: "restsubs", over: true, box: func(t *testing.T, r agyRun) {
			r.rested(t, func(rest *agyRest) { rest.Ended, rest.Error = agyTurnFailed, "Error 500" })
		}},
		"in a turn, its cap met": {run: "turn", over: true, box: func(t *testing.T, r agyRun) {
			if err := r.state.ends(agyStop{Why: agyStopCap, Main: r.main}); err != nil {
				t.Fatal(err)
			}
		}},
		"in a turn, the engine's end": {run: "turn", box: func(t *testing.T, r agyRun) { write(t, r.f.ended, "-\nchosen\n") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, tc.run, func(t *testing.T, r agyRun) {
				r.before(t)
				r.replays(t)
				if tc.box != nil {
					tc.box(t, r)
				}
				want := exitNothing
				if tc.over {
					want = exitDone
				}
				if code, errs := r.overs(t, tc.shells, false); code != want || errs != "" {
					t.Errorf("the look exited %d and said %q, want %d", code, errs, want)
				}
				if _, err := os.Lstat(r.state.left()); err == nil {
					t.Error("a look that takes no end kept what was left")
				}
			})
		})
	}
}

// THE STOP TAKES THE END ONCE, with what was left then: the commands still running, the jobs
// to come by when and what, the main agent's first and then its sub-agents', theirs too,
// each once, but none of one that was killed, whose commands ended with it; and the failure
// the main agent had come to rest on or its cap's words. Its rest is the stop's after that,
// so the agent's next request, which comes too late, is refused; and one that came first
// keeps the run going, nothing taken.
//
// Mutations, each red: leave a command, a job, a sub-agent's of either or the failure out;
// name a killed one's, or one's twice; name the cap by nothing; take the end of a run whose
// agent went on; leave the rest where the agent takes it back.
func TestTheStopTakesTheEndWithWhatWasLeft(t *testing.T) {
	t.Parallel()
	rest := func(id string) agyLeft {
		return agyLeft{Shells: []agyShell{{ID: id + "/task-2", Command: "echo BEGUN; sleep 231"}},
			Scheduled: []string{"in 5m0s (once): LATER, please", "0 * * * * (recurring): EVERY hour"}}
	}
	for name, tc := range map[string]struct {
		run  string
		box  func(t *testing.T, r agyRun)
		want func(id string) agyLeft
	}{
		"at rest": {run: "rest", want: rest},
		"at rest, its sub-agents' left too": {run: "rest", box: func(t *testing.T, r agyRun) {
			sub, nested := agyKept(r.f.dir, agySub), agyKept(r.f.dir, agyNestedSub)
			r.leaves(t, r.kept, agySub, false, "run_command", map[string]any{"CommandLine": "make"})
			r.leaves(t, sub, agyNestedSub, false, agyScheduleTool, map[string]any{"DurationSeconds": "600", "Prompt": "NESTED"})
			r.starts(t, nested, agySub, "Probe", 1, time.Hour)
			killed := strings.Replace(agySub, "0", "1", 1)
			r.leaves(t, r.kept, killed, false, "run_command", map[string]any{"CommandLine": "make"})
			r.kills(t, r.kept, killed)
			write(t, r.f.ended, "-\nchosen\n")
		}, want: func(id string) agyLeft {
			left := rest(id)
			left.Shells = append(left.Shells, agyShell{ID: agySub + "/task-2", Command: "make"})
			left.Scheduled = append(left.Scheduled, "in 10m0s (once): NESTED")
			return left
		}},
		"on a failure": {run: "rest", box: func(t *testing.T, r agyRun) {
			r.rested(t, func(rest *agyRest) { rest.Ended, rest.Error = agyTurnFailed, "Error 500: it broke" })
		}, want: func(id string) agyLeft {
			left := rest(id)
			left.Error = "Error 500: it broke"
			return left
		}},
		"at its cap": {run: "turn", box: func(t *testing.T, r agyRun) {
			if err := r.state.ends(agyStop{Why: agyStopCap, Main: r.main}); err != nil {
				t.Fatal(err)
			}
		}, want: func(id string) agyLeft {
			return agyLeft{Error: agyCapWords, Shells: []agyShell{{ID: id + "/task-4", Command: "echo BEGUN; sleep 231"}}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachAgyRun(t, tc.run, func(t *testing.T, r agyRun) {
				r.before(t)
				r.replays(t)
				if tc.box != nil {
					tc.box(t, r)
				}
				if code, errs := r.overs(t, 1, true); code != exitDone || errs != "" {
					t.Fatalf("taking the end exited %d and said %q", code, errs)
				}
				var left agyLeft
				if want := tc.want(r.main); !readAgyFile(r.state.left(), &left) || !reflect.DeepEqual(left, want) {
					t.Errorf("the run is said to have left %+v, want %+v", left, want)
				}
				if _, err := os.Lstat(r.state.rest()); err == nil {
					t.Error("the main agent's rest is there for its next request to take back")
				}
			})
		})
	}
	t.Run("its agent went on", func(t *testing.T) {
		t.Parallel()
		eachAgyRun(t, "rest", func(t *testing.T, r agyRun) {
			r.before(t)
			r.replays(t)
			if code, _ := r.overs(t, 1, false); code != exitDone {
				t.Fatalf("the first look exited %d, want the run over", code)
			}
			if err := os.Remove(r.state.rest()); err != nil {
				t.Fatal(err)
			}
			code, _ := r.overs(t, 1, true)
			if _, err := os.Lstat(r.state.left()); code != exitNothing || err == nil {
				t.Errorf("the second look exited %d, what was left kept: %v; want the run to go on, nothing taken", code, err == nil)
			}
		})
	})
}

// EITHER THE STOP TAKES THE RUN'S END OR THE AGENT'S NEXT REQUEST GOES OUT, tried at the same
// moment: with both, the request's words would be lost; with neither, the run would wait for
// an agent it had refused.
//
// Mutation: take the end of a run whose agent went on as it was being judged.
func TestARunsEndAndItsNextRequestAreNeverBothTaken(t *testing.T) {
	t.Parallel()
	eachAgyRun(t, "rest", func(t *testing.T, r agyRun) {
		r.before(t)
		r.replays(t)
		asks, err := json.Marshal(agyHookInput{Event: "PreInvocation", Conversation: r.main, Root: r.main, Transcript: r.kept.transcript()})
		if err != nil {
			t.Fatal(err)
		}
		for round := range 300 {
			r.rested(t, nil)
			ctx, over := context.WithCancel(t.Context())
			begin, answered := make(chan struct{}), make(chan string, 1)
			go func() {
				<-begin
				answered <- r.fire(ctx, hookAsk, string(asks))
			}()
			close(begin)
			code, errs := r.overs(t, 1, true)
			over()
			if taken, refused := code == exitDone, agyRefusedWith(t, <-answered) != ""; taken != refused || errs != "" {
				t.Fatalf("round %d: the end is taken: %v (%q), and the request refused: %v; want both or neither", round, taken, errs, refused)
			}
			for _, kept := range []string{r.state.ending(), r.state.left(), r.state.stop()} {
				if err := os.Remove(kept); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
		}
	})
}

// A TURN A HOOK ENDED FAILED ON THE HOOK'S WORDS, which agy gives its Stop none of and
// writes in the conversation's last line alone; any other line there is no failure, and
// neither are the words the run's own hook refuses an agent's turn with whose answer stands.
//
// Mutations, each red: go by what the Stop was told; take those words for a failure.
func TestATurnAHookEndedFailedOnTheHooksWords(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	rest := agyRest{Transcript: b.kept.transcript(), Ended: agyHookEnded}
	if got := rest.failed(); got != "" {
		t.Errorf("a turn whose last line is no refusal failed on %q, want nothing", got)
	}
	write(t, b.kept.transcript(), agyLines(t, map[string]any{"step_index": 1, "source": "SYSTEM_SDK", "type": agyRefusal,
		"status": agyWhole, "error": "a policy of the checkout's: no"}))
	if got, want := rest.failed(), "a policy of the checkout's: no"; got != want {
		t.Errorf("the turn failed on %q, want %q", got, want)
	}
	write(t, b.kept.transcript(), agyLines(t, map[string]any{"step_index": 1, "source": "SYSTEM_SDK", "type": agyRefusal,
		"status": agyWhole, "error": overWords}))
	if got := rest.failed(); got != "" {
		t.Errorf("a turn refused with its answer given failed on %q, want nothing", got)
	}
	rest.Ended, rest.Error = agyTurnFailed, "Error 500"
	if got := rest.failed(); got != "Error 500" {
		t.Errorf("a turn that failed by itself failed on %q, want its Stop's words", got)
	}
}

// WHAT CANNOT BE READ IS SAID, and ends nothing: the run goes on to its own end, its
// script told to look again.
//
// Mutation: take what cannot be read for nothing left.
func TestAConversationThatCannotBeReadEndsNothing(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.rested(t, nil)
	if err := os.Remove(b.kept.transcript()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b.kept.transcript(), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, errs := b.overs(t, 1, false); code != exitError || !strings.Contains(errs, "whether the run is over could not be told") {
		t.Errorf("the look exited %d and said %q, want it to say so", code, errs)
	}
}

// A HOME THAT IS KEPT HANDS A RUN NOTHING OF ITS LAST ONE: its state begins empty, and each
// conversation there is read past what it held, however the last run left it.
//
// Mutations: keep the last run's state; read a conversation from its start.
func TestARunBeginsPastWhatItsHomeHeld(t *testing.T) {
	t.Parallel()
	b := newAgyBox(t)
	b.said(t, agyMain, agyTurn{Asking: true}, time.Hour)
	b.capped(t, 5, 5)
	b.rested(t, nil)
	if err := b.state.ends(agyStop{Why: agyStopOver, Main: agyMain}); err != nil {
		t.Fatal(err)
	}
	b.starts(t, b.kept, agySub, "Probe", 1, 0)
	b.launches(t)
	if made, err := b.state.made(); made != 0 || err != nil {
		t.Errorf("the run begins with %d requests made (%v), want none", made, err)
	}
	if stop := b.state.ended(); stop != (agyStop{}) {
		t.Errorf("the run begins ended: %+v", stop)
	}
	if turn, at, err := b.state.said(agyMain); turn != (agyTurn{}) || !at.IsZero() || err != nil {
		t.Errorf("the run begins with its conversation in %+v since %v (%v), want nothing said", turn, at, err)
	}
	size, err := os.Stat(b.kept.transcript())
	if err != nil {
		t.Fatal(err)
	}
	known, err := readAgyLaunched(b.state)
	if want := (agyLaunched{agyMain: size.Size(), agySub: 0}); err != nil || !reflect.DeepEqual(known, want) {
		t.Errorf("the run knows of %v (%v), want %v", known, err, want)
	}
	if work, err := b.watch(t).look(t.Context()); err != nil || len(work) != 0 {
		t.Errorf("the last run's work is listed as this one's: %+v (%v)", work, err)
	}
}

// THE LAUNCH AND THE LOOK SAY WHAT THEY LACK, as a script that names no directory would
// have every run go on for ever.
//
// Mutation: take an empty flag.
func TestAgysOneShotsRefuseAnIncompleteLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i, run := range []func() int{
		func() int { return runAgyLaunch(t.Context(), flags{dir: dir}, nil, nil, &bytes.Buffer{}, nil) },
		func() int { return runAgyLaunch(t.Context(), flags{state: dir}, nil, nil, &bytes.Buffer{}, nil) },
		func() int { return runAgyOver(t.Context(), flags{dir: dir}, nil, nil, &bytes.Buffer{}, nil) },
		func() int { return runAgyOver(t.Context(), flags{state: dir}, nil, nil, &bytes.Buffer{}, nil) },
		func() int {
			return runAgyRecords(t.Context(), flags{state: dir, dir: dir}, nil, nil, &bytes.Buffer{}, nil)
		},
	} {
		if code := run(); code != exitUsage {
			t.Errorf("line %d exited %d, want %d", i, code, exitUsage)
		}
	}
}
