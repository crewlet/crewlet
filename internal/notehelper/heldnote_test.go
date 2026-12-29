package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// bubbleNotes is the notes' half of a Stop hook's ask in a bubble: due holds as
// the route does while no note waits, and take is served the one that does,
// once. refused and lost are how many asks and takes fail first.
type bubbleNotes struct {
	mu            sync.Mutex
	waiting       string
	changed       chan struct{}
	asks, takes   int
	failing, lost int
	refused       bool
	served        []time.Time
	onTake        func()
}

func newBubbleNotes() *bubbleNotes { return &bubbleNotes{changed: make(chan struct{})} }

// file is a note a person sends now.
func (n *bubbleNotes) file(text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.waiting = text
	close(n.changed)
	n.changed = make(chan struct{})
}

//fixedwait:bubble
func (n *bubbleNotes) waitsInBubble(ctx context.Context, _ takeConfig, bound time.Duration) (bool, error) {
	n.mu.Lock()
	n.asks++
	waiting, changed, failing, refused := n.waiting != "", n.changed, n.failing > 0, n.refused
	n.failing--
	n.mu.Unlock()
	switch {
	case refused:
		return false, errRefused
	case failing:
		return false, errors.New("polling the notes route: it answered 503")
	case waiting:
		return true, nil
	}
	hold := time.NewTimer(bound / 2)
	defer hold.Stop()
	select {
	case <-changed:
		return true, nil
	case <-hold.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (n *bubbleNotes) take(_ context.Context, _ takeConfig, boundary string) (string, string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.onTake != nil {
		n.onTake()
	}
	n.takes++
	if n.waiting == "" || boundary != boundaryFinish {
		return "", "", nil
	}
	if n.lost > 0 {
		n.lost--
		return "", "", nil
	}
	answer := `{"decision":"block","reason":"` + n.waiting + `"}`
	n.waiting = ""
	n.served = append(n.served, time.Now())
	return answer, "[crewlet take t-1]", nil
}

// on is ask with its notes n's.
//
//fixedwait:bubble
func (n *bubbleNotes) on(ask stopAsk) stopAsk {
	ask.due, ask.take = n.waitsInBubble, n.take
	return ask
}

// heldHook is one harness's Stop hook in a box holding its recorded Stop.
type heldHook struct {
	hook func(context.Context, flags, io.Reader, io.Writer, io.Writer, func(string) string, stopAsk) int
	box  func(t *testing.T) (flags, string)
	env  func(string) string
}

// heldHooks is every harness whose Stop hook holds its agent's rest, its take
// config wired to a bridge its bubble stands in for.
var heldHooks = map[string]heldHook{
	"grok": {hook: grokHook, env: hookEnv, box: func(t *testing.T) (flags, string) {
		b := newGrokBox(t)
		return b.f, b.stop
	}},
	"muse": {hook: museHook, env: museHoldEnv, box: func(t *testing.T) (flags, string) {
		return museStopBox(t), museStop
	}},
	"agy": {hook: agyHook, env: hookEnv, box: func(t *testing.T) (flags, string) {
		f, stop, _ := agyStopBox(t, 7)
		return f, stop
	}},
}

const heldTake = `{"endpoint":"http://bridge/mcp/t","tool":"steer_take","notes":"http://bridge/mcp/t/steer"}`

// A NOTE SENT WHILE THE HOOK HOLDS REACHES THE AGENT AT ONCE, on every harness
// whose Stop hook asks: the hold ends within the moment, though the engine said
// to wait an hour, and the hook hands the note over itself, its token on stderr
// alone, and beats the agent's turn. Taken once, and no number of the engine's
// notes kept, since none was said; the next Stop asks the engine again.
//
// Mutations: no watch beside the ask; the note taken and not handed over; no
// beat for its turn; the token on stdout.
func TestANoteSentWhileTheHookHoldsReachesTheAgentAtOnce(t *testing.T) {
	t.Parallel()
	for name, h := range heldHooks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, stop := h.box(t)
				write(t, f.config, heldTake)
				e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":300}`)}}
				rig, notes := &stopRig{}, newBubbleNotes()
				type answer struct{ out, errs string }
				done := make(chan answer, 1)
				go func() {
					out, errs := fireOn(t.Context(), h.hook, f, notes.on(rig.ask(e)), stop, h.env)
					done <- answer{out, errs}
				}()
				time.Sleep(20*time.Minute + 7*time.Second)
				sent := time.Now()
				notes.file("Use the release branch.")
				got := <-done
				if took := time.Since(sent); took > 100*time.Millisecond {
					t.Errorf("the note was handed over %v after it was sent, want at once", took)
				}
				if want := `{"decision":"block","reason":"Use the release branch."}`; got.out != want {
					t.Errorf("the hook answered %q, want the take's answer %q", got.out, want)
				}
				if !strings.Contains(got.errs, "[crewlet take t-1]\n") {
					t.Errorf("stderr is %q, want the take's token", got.errs)
				}
				if len(notes.served) != 1 || readSaid(f.say) != 0 || !reflect.DeepEqual(rig.beats, []int{0}) {
					t.Errorf("served %d times, said %d, beats %v: want one take, no number kept, one beat",
						len(notes.served), readSaid(f.say), rig.beats)
				}
				before := len(e.all())
				e.mu.Lock()
				e.answers = []engineAnswer{told(`{"do":"end","why":"chosen"}`)}
				e.mu.Unlock()
				if out, _ := fireOn(t.Context(), h.hook, f, notes.on(rig.ask(e)), stop, h.env); out != "" ||
					len(e.all()) != before+1 {
					t.Errorf("the next Stop answered %q after %d reports, want the engine asked once and nothing",
						out, len(e.all())-before)
				}
			})
		})
	}
}

// A NOTE AND THE ENGINE'S NOTE IN ONE MOMENT ARE BOTH GIVEN: a job ends and a
// person writes, and whichever the hook hands over first, the other comes at
// the next Stop: the engine's under its own number, since the report after the
// person's says it was not heard.
//
// Mutations: the engine's number kept as the person's note is handed; the note
// dropped for the word it crossed.
func TestANoteAndAJobsEndInOneMomentAreBothGiven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		write(t, b.f.config, heldTake)
		notes := newBubbleNotes()
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":300}`),
			told(`{"do":"say","say":"Your sub-agent finished.","said":1,"wait_seconds":7200}`)}}
		ask := notes.on((&stopRig{}).ask(e))
		made := ask.holder
		ask.holder = func(c holdConfig, w io.Writer) (*holder, error) {
			h, err := made(c, w)
			if err == nil {
				h.to.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if len(e.all()) == 1 {
						// Under the report of the job's end: its watch takes it first.
						notes.file("Use the release branch.")
						time.Sleep(time.Millisecond)
					}
					return e.RoundTrip(r)
				})}
			}
			return h, err
		}
		first := b.fire(t.Context(), ask, b.stop)
		if want := `{"decision":"block","reason":"Use the release branch."}`; first != want {
			t.Fatalf("the first Stop answered %q, want the person's note %q", first, want)
		}
		if readSaid(b.f.say) != 0 {
			t.Error("the engine's note is kept as heard, though the agent was never given it")
		}
		second := b.fire(t.Context(), ask, b.stop)
		if want := `{"decision":"block","reason":"Your sub-agent finished."}`; second != want {
			t.Errorf("the next Stop answered %q, want the engine's note %q", second, want)
		}
		if got := e.all()[2].report.Said; got != 0 {
			t.Errorf("the next Stop reported note %d heard, want 0", got)
		}
	})
}

// A NOTE THAT CROSSES THE RUN'S END IS READ BEFORE IT: filed as the engine
// answers `end`, with the watch already told nothing waits, it is taken as the
// hook's last step, and the end is not marked, or the run's script would end
// the harness under the note's turn. The next Stop is told `end` again and marks
// it.
//
// Mutations: no take after an `end`; the end marked though a note was handed.
func TestANoteThatCrossesTheRunsEndIsReadBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		write(t, b.f.config, heldTake)
		notes := newBubbleNotes()
		notes.refused = true // the watch sees nothing: the last step alone finds it
		notes.onTake = func() {
			if notes.takes == 1 {
				notes.waiting = "One more thing."
			}
		}
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
		rig := &stopRig{}
		out := b.fire(t.Context(), notes.on(rig.ask(e)), b.stop)
		if want := `{"decision":"block","reason":"One more thing."}`; out != want {
			t.Fatalf("the hook answered %q at the run's end, want the note %q", out, want)
		}
		if _, err := os.Stat(b.f.ended); !os.IsNotExist(err) {
			t.Errorf("the run is marked ended under the note's turn (%v)", err)
		}
		if len(rig.beats) != 1 {
			t.Errorf("the note's turn is beaten %d times, want once", len(rig.beats))
		}
		if out = b.fire(t.Context(), notes.on(rig.ask(e)), b.stop); out != "" {
			t.Errorf("the next Stop answered %q, want nothing", out)
		}
		if raw, err := os.ReadFile(b.f.ended); err != nil || string(raw) != "-\nchosen\n" {
			t.Errorf("the next Stop marked the end %q (%v), want it marked", raw, err)
		}
	})
}

// THE BEAT OF A TURN PAST THE RUN'S END KEEPS ITS MARK UNTIL ITS NEXT STOP: told
// `end`, it reports on at its beat, and -beat stands, by which the run's script
// tells a turn under way from the agent's rest. One nobody stops, its script
// killed, ends by itself once the engine forgets the run.
//
// Mutations, each red: the mark removed as the engine answers `end`; a beat that
// outlives a run the engine forgot.
func TestABeatToldTheRunIsOverKeepsItsMark(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		mark := procMark(4242, "0a1b")
		write(t, b.f.beat, string(mark))
		const beats = 12 // in the hour below, the first at its start
		e := &bubbleEngine{answers: append(slices.Repeat([]engineAnswer{told(`{"do":"end","why":"chosen"}`)}, beats),
			engineAnswer{status: http.StatusNotFound, engine: true})}
		h, err := (&stopRig{}).ask(e).holder(holdConfig{route: hookRoute, tries: b.f.tries, name: "hook-beat"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { beatTurn(t.Context(), h, 0, b.f.beat, mark, strings.NewReader("")); close(ended) }()
		time.Sleep(time.Hour - time.Minute)
		if raw, err := os.ReadFile(b.f.beat); err != nil || string(raw) != string(mark) || len(e.all()) != beats {
			t.Errorf("an hour past the end -beat reads %q (%v) after %d reports, want it standing after %d", raw,
				err, len(e.all()), beats)
		}
		time.Sleep(2 * time.Minute)
		select {
		case <-ended:
		default:
			t.Error("the beat of a run the engine forgot goes on")
		}
		if _, err := os.Stat(b.f.beat); !os.IsNotExist(err) {
			t.Errorf("the mark of a beat whose run the engine forgot stands: %v", err)
		}
	})
}

// THE WATCH OUTLASTS WHAT CANNOT ANSWER IT AND NEVER SPINS: a route answering
// 503 and a take answered nothing though a note waits are asked again on the
// backoff, and the note is handed over once both answer. So is a route that
// refuses the hook, as a node of an older build has none and the seat may move
// back: the hold goes on to its own end, asked about every thirty seconds.
//
// Mutations: a failed ask that ends the watch; one asked again with no pause; a
// refusal that ends the watch, or the hold.
func TestTheWatchForANoteOutlastsAFailureAndNeverSpins(t *testing.T) {
	t.Parallel()
	hold := told(`{"do":"hold","wait_seconds":300}`)
	t.Run("failures", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			b := newGrokBox(t)
			write(t, b.f.config, heldTake)
			notes := newBubbleNotes()
			notes.failing = 3
			start := time.Now()
			done := make(chan string, 1)
			go func() {
				done <- b.fire(t.Context(), notes.on((&stopRig{}).ask(&bubbleEngine{answers: []engineAnswer{hold}})), b.stop)
			}()
			time.Sleep(time.Second / 2)
			notes.mu.Lock()
			notes.lost = 3
			notes.mu.Unlock()
			notes.file("Use the release branch.")
			if out := <-done; !strings.Contains(out, "Use the release branch.") {
				t.Fatalf("the hook answered %q, want the note", out)
			}
			// 1+2+4 s of failed asks, then 8+16+30 s of takes answered nothing.
			if took := time.Since(start); took != 61*time.Second || notes.asks != 7 {
				t.Errorf("handed over after %v and %d asks, want 61 s and 7", took, notes.asks)
			}
		})
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			b := newGrokBox(t)
			write(t, b.f.config, heldTake)
			notes := newBubbleNotes()
			notes.refused = true
			e := &bubbleEngine{answers: []engineAnswer{hold, hold, told(`{"do":"end","why":"chosen"}`)}}
			// Ten minutes of hold: asks at 0, 1, 3, 7, 15, 31 s, then every 30 s.
			if out := b.fire(t.Context(), notes.on((&stopRig{}).ask(e)), b.stop); out != "" || notes.asks != 24 ||
				len(e.all()) != 3 {
				t.Errorf("answered %q after %d asks and %d reports, want nothing, 24 asks, and the hold to its end",
					out, notes.asks, len(e.all()))
			}
		})
	})
}

// A HARNESS IS LET TELL ITS AGENT ONLY BY A COUNT READ PAST THE END IT TELLS OF: a
// sub-agent's last request is made before it ends, so a count read before the look that
// finds it ended may miss that one, and the turn the harness opens then goes past the cap.
// With steps enough it is let, and a look that finds nothing to tell is the look asked.
//
// Mutations: count before the look; let it whatever is left; look as with too few steps
// where nothing ended.
func TestAHarnessIsLetTellItsAgentByStepsCountedPastTheEnd(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, after int  // the steps left as the look begins, and once it is over
		lets          bool // the look finds the harness has something to tell
		short         bool // the look of an agent with too few steps is given
	}{
		"its last request made as it looked": {before: 2, after: 1, lets: true, short: true},
		"steps enough":                       {before: 2, after: 2, lets: true},
		"nothing to tell, too few steps":     {before: 1, after: 1},
		"too few steps":                      {before: 1, after: 1, lets: true, short: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left, short := c.before, false
			look := byStepsLeft(func(context.Context) (*int, error) {
				return new(left), nil
			}, func(context.Context) ([]heldWork, error) {
				left = c.after
				if c.lets {
					return nil, errHookLets
				}
				return grokBoth, nil
			}, func(context.Context) ([]heldWork, error) {
				short = true
				return []heldWork{{ID: "1", untold: true}}, nil
			})
			work, err := look(t.Context())
			if let := errors.Is(err, errHookLets); short != c.short || let != (c.lets && !c.short) ||
				!c.lets && !reflect.DeepEqual(work, grokBoth) {
				t.Errorf("told as an agent with too few steps: %v, let: %v, the look %+v; want %v, %v", short, let, work,
					c.short, c.lets && !c.short)
			}
		})
	}
}

// A RUN WITH NO STEP LEFT UNDER ITS CAP IS HANDED NO NOTE: its agent could not
// act on it, and taken it would count as read. The note is not taken, at the
// Stop, while the hook holds or at its end, so it waits for the run's review;
// with a step left it is handed over at once, and so is one whose count is
// unknown. THE LAST STEP IS SPENT AS IT IS ASKED, though a report says one is left
// until it is answered.
//
// Mutations: the cap unasked at the Stop; while the hook holds; at its end; a note
// handed over by what a report says is left.
func TestARunWithNoStepLeftIsHandedNoNote(t *testing.T) {
	t.Parallel()
	hold, end := told(`{"do":"hold","wait_seconds":300}`), told(`{"do":"end","why":"chosen"}`)
	for name, c := range map[string]struct {
		made  int
		open  bool // the newest is still being answered
		takes int
		note  bool
	}{"spent": {made: 10}, "spent, its last being answered": {made: 10, open: true},
		"one left": {made: 9, takes: 1, note: true}, "unknown": {made: -1, takes: 1, note: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newGrokBox(t)
				notes := newBubbleNotes()
				look := func(context.Context) ([]heldWork, error) { return grokBoth, nil }
				steps := &capSteps{limit: 10, made: func() (int, bool, error) {
					if c.made < 0 {
						return 0, false, errCountUnknown
					}
					return c.made, c.open, nil
				}}
				time.AfterFunc(time.Minute, func() { notes.file("Use the release branch.") })
				cfg := takeConfig{Endpoint: "http://bridge/mcp/t", Tool: "steer_take", Notes: "http://bridge/mcp/t/steer"}
				word, _ := notes.on((&stopRig{}).ask(&bubbleEngine{answers: []engineAnswer{hold, hold, end}})).ask(t.Context(),
					b.f, cfg, io.Discard, "grok-hook", look, steps)
				if (word.Do == doNote) != c.note || notes.takes != c.takes {
					t.Errorf("made %d of 10, the ask is %q after %d takes, want a note %v and %d takes", c.made, word.Do,
						notes.takes, c.note, c.takes)
				}
			})
		})
	}
	// The Stop's own take, by each hook's own count off its harness's record.
	for name, stop := range map[string]func(t *testing.T, ask stopAsk){
		"grok": func(t *testing.T, ask stopAsk) {
			b := newGrokBox(t)
			write(t, b.f.config, heldTake)
			logs := t.TempDir()
			b.f.limit, b.f.daemonLogs, b.f.daemonStart, b.f.home = 1, logs, filepath.Join(logs, "daemon-start"), logs
			write(t, filepath.Join(logs, "daemon-1.log"),
				`@anysphere/agent: Running step {"loop":"local_loop","action":"userMessageAction"}`+"\n")
			write(t, b.f.daemonStart, "")
			b.fire(t.Context(), ask, b.stop)
		},
		"agy": func(t *testing.T, ask stopAsk) {
			f, in, _ := agyStopBox(t, 7)
			write(t, f.config, heldTake)
			f.stream, f.fired, f.stepCap = filepath.Join(t.TempDir(), "stream"), filepath.Join(t.TempDir(), "fired"), 1
			write(t, f.stream, "")
			if err := agyFired(f.fired); err != nil {
				t.Fatal(err)
			}
			fireOn(t.Context(), agyHook, f, ask, in, hookEnv)
		},
		"muse": func(t *testing.T, ask stopAsk) {
			f := museStopBox(t)
			write(t, f.config, heldTake)
			f.limit = 1
			main, _, err := readRecordPointer(f.pointer)
			if err != nil {
				t.Fatal(err)
			}
			write(t, main, `{"payload_type":"runtime.session","payload":{"event":{`+museTraceNeedle+`}}}`+"\n")
			fireOn(t.Context(), museHook, f, ask, museStop, museHoldEnv)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				notes := newBubbleNotes()
				notes.waiting = "Use the release branch."
				stop(t, notes.on((&stopRig{}).ask(&bubbleEngine{answers: []engineAnswer{end}})))
				if notes.takes != 0 {
					t.Errorf("a run with no step left took notes %d times, want none", notes.takes)
				}
			})
		})
	}
}

// THE HOOK READS THE ROUTE'S OWN WORDS, over HTTP: true and false as answered, a
// refusal as [errRefused], and an answer that says neither, or a 503, as a
// failure to ask again, the run's token in none of them.
//
// Mutation: an answer with no `waiting` read as false.
func TestWhetherANoteWaitsIsReadOffTheRoute(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status int
		body   string
		due    bool
		err    string
	}{
		"waits":        {200, `{"waiting":true}`, true, ""},
		"none waits":   {200, `{"waiting":false}`, false, ""},
		"another page": {200, `{"notes":[]}`, false, "does not say"},
		"no route":     {404, `{}`, false, errRefused.Error()},
		"stopping":     {503, `{}`, false, "503"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = r.Method + " " + r.URL.Path
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			t.Cleanup(srv.Close)
			due, err := noteDue(t.Context(), takeConfig{Notes: srv.URL + "/mcp/" + testToken + "/steer"}, 10*time.Second)
			if due != c.due || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("answered %v, %v; want %v and an error saying %q", due, err, c.due, c.err)
			}
			if err != nil && strings.Contains(err.Error(), testToken) {
				t.Errorf("the error holds the run's token: %v", err)
			}
			if want := "GET /mcp/" + testToken + "/steer/waiting"; asked != want {
				t.Errorf("the hook asked %q, want %q", asked, want)
			}
		})
	}
}

// A HOLD'S SOURCE THAT ENDS CUTS EVERY PAUSE SHORT, the one after a try the
// engine did not answer among them, or a note would wait out its backoff.
//
// Mutation: that pause cut short by nothing.
func TestANoteCutsAFailedReportsPauseShort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		write(t, b.f.config, heldTake)
		notes := newBubbleNotes()
		e := &bubbleEngine{answers: []engineAnswer{{status: 503, engine: true, after: 240}}}
		done := make(chan string, 1)
		go func() { done <- b.fire(t.Context(), notes.on((&stopRig{}).ask(e)), b.stop) }()
		time.Sleep(30 * time.Second)
		sent := time.Now()
		notes.file("Use the release branch.")
		if out := <-done; !strings.Contains(out, "Use the release branch.") || time.Since(sent) > time.Second {
			t.Errorf("the hook answered %q %v after the note was sent, want the note at once", out, time.Since(sent))
		}
	})
}

// The take config an older build wrote names no notes route: the hook holds as
// before and takes once more at its end.
//
// Mutation: a watch on a config with no route.
func TestAHookWithNoNotesRouteHoldsAsBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		write(t, b.f.config, `{"endpoint":"http://bridge/mcp/t","tool":"steer_take"}`)
		notes := newBubbleNotes()
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":60}`), told(`{"do":"end"}`)}}
		if out := b.fire(t.Context(), notes.on((&stopRig{}).ask(e)), b.stop); out != "" || notes.asks != 0 || notes.takes != 2 {
			t.Errorf("answered %q after %d asks and %d takes, want nothing, none and two", out, notes.asks, notes.takes)
		}
	})
}
