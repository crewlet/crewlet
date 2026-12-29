package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// bubbleEngine is a hold route for a case in a synctest bubble: each try is
// answered by the next of its answers (the last again once they run out) and
// kept with the bubble's clock as it came, so every interval is exact.
type bubbleEngine struct {
	mu      sync.Mutex
	answers []engineAnswer
	tries   []engineTry
	as      func() // what comes as it answers, nil for nothing
}

// engineAnswer is one answer: none at all (unreached), else its status, whether
// the engine names itself, its Retry-After (0 for none) and body.
type engineAnswer struct {
	unreached bool
	status    int
	engine    bool
	after     int
	body      string
}

// engineTry is a try as the engine heard it.
type engineTry struct {
	at     time.Time
	report holdReport
	sent   []postedWork
}

// told is the engine's own 200 answering body.
func told(body string) engineAnswer { return engineAnswer{status: 200, engine: true, body: body} }

func (e *bubbleEngine) RoundTrip(r *http.Request) (*http.Response, error) {
	var report holdReport
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &report)
	var posted struct {
		Work []postedWork `json:"work"`
	}
	_ = json.Unmarshal(raw, &posted)
	e.mu.Lock()
	n := len(e.tries)
	e.tries = append(e.tries, engineTry{at: time.Now(), report: report, sent: posted.Work})
	a := e.answers[min(n, len(e.answers)-1)]
	e.mu.Unlock()
	if e.as != nil {
		e.as()
	}
	if a.unreached {
		return nil, errors.New("connection refused")
	}
	h := http.Header{}
	if a.engine {
		h.Set("X-Crewlet-Engine", "1")
	}
	if a.after > 0 {
		h.Set("Retry-After", strconv.Itoa(a.after))
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)),
		Request: r}, nil
}

func (e *bubbleEngine) all() []engineTry {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engineTry(nil), e.tries...)
}

// since is when each try came, after start. Called only inside a bubble.
//
//fixedwait:bubble
func (e *bubbleEngine) since(start time.Time) (out []time.Duration) {
	for _, try := range e.all() {
		out = append(out, try.at.Sub(start))
	}
	return out
}

// bubbleHolder is the hold client for c on e, its clock the bubble's seconds.
func bubbleHolder(t *testing.T, e *bubbleEngine, c holdConfig) *holder {
	t.Helper()
	c.route = "https://engine.example.com/mcp/tok/hold"
	if c.tries == "" {
		c.tries = filepath.Join(t.TempDir(), "hold-tries")
	}
	h, err := newHolder(c, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	h.to.client = &http.Client{Transport: e}
	h.clock = func() string { return strconv.FormatInt(time.Now().Unix(), 10) }
	return h
}

// holding runs h on src in the bubble, once or not, and is its word when it
// returns, and a stop.
func holding(ctx context.Context, h *holder, src *holdSource, once bool,
	give func(holdWord) bool) (<-chan holdWord, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan holdWord, 1)
	go func() {
		word, err := h.hold(ctx, src, once, give)
		if err != nil {
			word = holdWord{Do: "error: " + err.Error()}
		}
		done <- word
	}()
	return done, cancel
}

// cameWithin is what ch gives within the bubble's hour, failing the case where it
// gives nothing: a client that never stops goes on trying on the bubble's
// clock, and the case would hang to the suite's timeout rather than fail.
//
//fixedwait:bubble
func cameWithin[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Hour):
		t.Fatal("nothing came within the bubble's hour")
		panic("unreached")
	}
}

// nopWriteCloser is w, closed for nothing.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// at is n seconds.
func at(n ...int) (out []time.Duration) {
	for _, s := range n {
		out = append(out, time.Duration(s)*time.Second)
	}
	return out
}

var (
	sub   = heldWork{ID: "thread-a", Kind: "subagent", Name: "survey the code"}
	shell = heldWork{ID: "call_1", Kind: "shell", Name: "make watch"}
)

// A REPORT GOES OUT AS THE WORK CHANGES, AT ONCE, AND WHEN DUE, and at no other
// time: nothing changed is reported again only once the engine's wait is out.
//
// Mutations: report only on a change; report again what did not change; wait
// out the interval though the work changed.
func TestAReportGoesOutAsTheWorkChangesAndWhenDue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":100}`)}}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		start := time.Now()
		_, stop := holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, true, nil)
		time.Sleep(150 * time.Second)
		synctest.Wait()
		src.set(&holdReport{Work: []heldWork{sub, shell}})
		time.Sleep(10 * time.Second)
		synctest.Wait()
		src.set(&holdReport{Work: []heldWork{sub, shell}})
		time.Sleep(80 * time.Second)
		synctest.Wait()
		stop()
		if got, want := e.since(start), at(0, 100, 150); !reflect.DeepEqual(got, want) {
			t.Errorf("it reported at %v, want %v", got, want)
		}
	})
}

// A CHANGE A REPORT HELD NEVER SENDS IT AGAIN, however late the change came:
// one made after the client turned to its next report and before it read what
// to say is in that report, so the engine's wait is waited out. The change is
// made where the client asks whose run it is ([holder.mine]), between the two:
// a Stop hook reads its mark there, as its first look comes in beside it.
//
// Mutation: take the changes said so far for read before the report is read,
// and the same report goes out twice at once.
func TestAChangeAReportHeldNeverSendsItAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":100}`)}}
		src := newHoldSource()
		h := bubbleHolder(t, e, holdConfig{})
		h.mine = func() error { src.set(&holdReport{Work: []heldWork{sub}}); return nil }
		start := time.Now()
		_, stop := holding(t.Context(), h, src, true, nil)
		time.Sleep(150 * time.Second)
		synctest.Wait()
		stop()
		if got, want := e.since(start), at(0, 100); !reflect.DeepEqual(got, want) {
			t.Errorf("it reported at %v, want %v", got, want)
		}
	})
}

// A CHANGE MADE DURING A TRY GOES OUT ONCE IT IS ANSWERED, never after the
// engine's wait: that report left before the change, so a run whose work ended
// meanwhile would rest the whole wait.
//
// Mutation: wait on the source's channel as it is after the try, and the change
// goes out only as the wait ends.
func TestAChangeMadeDuringATryGoesOutOnceItIsAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":100}`)}}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		h := bubbleHolder(t, e, holdConfig{})
		both := []heldWork{sub, shell}
		h.to.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			src.set(&holdReport{Work: both}) // a change at the first try alone
			return e.RoundTrip(r)
		})}
		start := time.Now()
		_, stop := holding(t.Context(), h, src, true, nil)
		time.Sleep(150 * time.Second)
		synctest.Wait()
		stop()
		if got, want := e.since(start), at(0, 0, 100); !reflect.DeepEqual(got, want) {
			t.Fatalf("it reported at %v, want %v", got, want)
		}
		if got := e.all()[1].report.Work; !reflect.DeepEqual(got, both) {
			t.Errorf("the report after the change holds %+v, want %+v", got, both)
		}
	})
}

// A TRY NOTHING ANSWERED IS ASKED AGAIN, NO SOONER THAN IT SAYS, and kept: its
// status (0 for none), and whether the engine itself turned it away, which only
// the engine's own 502 or 503 says. A proxy's 401 or 404 is a failed try too:
// only the engine's own says it no longer knows the run. A wait past the beat
// is held to the beat, and failures one after another double the pause.
//
// Mutations: end on a failed try; end on a proxy's 401 or 404; ask again at
// once; count a proxy's 503 as the engine's; keep no record of a try nothing
// answered; wait out a Retry-After past the beat.
func TestATryNothingAnsweredIsAskedAgainNoSoonerThanItSays(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		first    engineAnswer
		next     int
		answered string
		away     bool
	}{
		"no answer":              {engineAnswer{unreached: true}, 1, "0", false},
		"the engine's 503":       {engineAnswer{status: 503, engine: true, after: 5}, 5, "503", true},
		"the engine's 502":       {engineAnswer{status: 502, engine: true, after: 7}, 7, "502", true},
		"a proxy's 503":          {engineAnswer{status: 503}, 1, "503", false},
		"a proxy's 502":          {engineAnswer{status: 502}, 1, "502", false},
		"a proxy's 401":          {engineAnswer{status: 401}, 1, "401", false},
		"a gateway's 404":        {engineAnswer{status: 404}, 1, "404", false},
		"a report not recorded":  {engineAnswer{status: 500, engine: true, after: 300}, 300, "500", false},
		"a wait past the beat":   {engineAnswer{status: 503, engine: true, after: 900}, 300, "503", true},
		"an answer that is none": {told(`{"do":"dance"}`), 1, "200", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: []engineAnswer{c.first, told(`{"do":"end","why":"chosen"}`)}}
				h := bubbleHolder(t, e, holdConfig{})
				src := newHoldSource()
				src.set(&holdReport{Work: []heldWork{sub}})
				start := time.Now()
				done, stop := holding(t.Context(), h, src, true, nil)
				defer stop()
				synctest.Wait()
				kept, _ := os.ReadFile(h.c.tries)
				fields := strings.Fields(string(kept))
				if len(fields) != 5 || fields[2] != c.answered || (fields[1] != "-") != c.away || fields[3] != fields[0] ||
					fields[4] != "0" {
					t.Errorf("it kept %q, want status %s, turned away: %v, made at rest", kept, c.answered, c.away)
				}
				if word := cameWithin(t, done); word.Do != "end" {
					t.Errorf("it ended on %+v", word)
				}
				if got, want := e.since(start), at(0, c.next); !reflect.DeepEqual(got, want) {
					t.Errorf("it tried at %v, want %v", got, want)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{{unreached: true}, {unreached: true}, {unreached: true},
			told(`{"do":"end"}`)}}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		start := time.Now()
		done, stop := holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, true, nil)
		defer stop()
		cameWithin(t, done)
		if got, want := e.since(start), at(0, 1, 3, 7); !reflect.DeepEqual(got, want) {
			t.Errorf("failing again and again it tried at %v, want %v", got, want)
		}
	})
}

// WHAT ENDS A RUN IS THE ENGINE'S WORD, A TOKEN IT NO LONGER KNOWS, OR A SOURCE
// GONE, and a process that decides once takes a note only above the last heard:
// an end with nothing running stops nothing, so the run hands its results over
// (`none`), as one with nothing to ask does.
//
// Mutations: take a note already heard; end on a note; take `finished` with work
// running for `none`; go on after the engine's 401 or 404; ask with nothing to
// ask; go on once the source is gone; say a note held no work, or all of it.
func TestWhatEndsARunIsTheEnginesWord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answers []engineAnswer
		work    []heldWork
		said    int
		want    holdWord
		tries   int
	}{
		"a note":                    {[]engineAnswer{told(`{"do":"say","say":"CLOSING","said":3}`)}, []heldWork{sub}, 2, holdWord{Do: "say", Say: "CLOSING", Said: 3, held: 1}, 1},
		"a note over nothing":       {[]engineAnswer{told(`{"do":"say","say":"done","said":3}`)}, []heldWork{}, 2, holdWord{Do: "say", Say: "done", Said: 3}, 1},
		"a note heard, then an end": {[]engineAnswer{told(`{"do":"say","say":"again","said":2}`), told(`{"do":"end","why":"chosen"}`)}, []heldWork{sub}, 2, holdWord{Do: "end", Why: "chosen"}, 2},
		"a token it knows not":      {[]engineAnswer{{status: 401, engine: true}}, []heldWork{sub}, 0, holdWord{Do: "end", forgot: true}, 1},
		"a run no longer known":     {[]engineAnswer{{status: 404, engine: true}}, []heldWork{sub}, 0, holdWord{Do: "end", forgot: true}, 1},
		"finished, nothing running": {[]engineAnswer{told(`{"do":"end","why":"finished"}`)}, []heldWork{}, 1, holdWord{Do: "none"}, 1},
		"finished, work running":    {[]engineAnswer{told(`{"do":"end","why":"finished"}`)}, []heldWork{sub}, 1, holdWord{Do: "end", Why: "finished"}, 1},
		"asked, nothing running":    {[]engineAnswer{told(`{"do":"end","why":"asked"}`)}, []heldWork{}, 0, holdWord{Do: "end", Why: "asked"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := &bubbleEngine{answers: c.answers}
				src := newHoldSource()
				src.set(&holdReport{Work: c.work, Said: c.said})
				done, stop := holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, true, nil)
				defer stop()
				if word := cameWithin(t, done); word != c.want || len(e.all()) != c.tries {
					t.Errorf("answered %+v after %d tries, want %+v after %d", word, len(e.all()), c.want, c.tries)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end"}`)}}
		src := newHoldSource()
		src.set(nil)
		done, stop := holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, true, nil)
		defer stop()
		if word := cameWithin(t, done); word.Do != "none" || len(e.all()) != 0 {
			t.Errorf("with nothing to ask it answered %+v after %d tries", word, len(e.all()))
		}
		src = newHoldSource()
		done, stop = holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, true, nil)
		defer stop()
		src.fail(errHoldSourceGone)
		if word := cameWithin(t, done); !strings.Contains(word.Do, errHoldSourceGone.Error()) {
			t.Errorf("with its source gone it answered %+v", word)
		}
	})
}

// EVERY TRY IS KEPT, the last turned away, the last made at rest and the note
// given carried over from the record an earlier process of the run left, and a turn's beat
// is never a try at rest. A report says the runner's own `tells` and `deaf`.
//
// Mutations: start from no record; keep a beat as a rest; drop the flags.
func TestEveryTryIsKeptAcrossTheRunsProcesses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tries := filepath.Join(t.TempDir(), "hold-tries")
		if err := os.WriteFile(tries, []byte("50 30 503 40 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end"}`)}}
		h := bubbleHolder(t, e, holdConfig{tries: tries, tells: true, deaf: true})
		h.clock = func() string { return "60" }
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{}, Working: true})
		done, stop := holding(t.Context(), h, src, false, nil)
		defer stop()
		cameWithin(t, done)
		if got, _ := os.ReadFile(tries); string(got) != "60 30 200 40 3\n" {
			t.Errorf("after a beat the record holds %q, want the earlier away, rest and note kept", got)
		}
		if r := e.all()[0].report; !r.Tells || !r.Deaf {
			t.Errorf("it reported %+v, want the runner's tells and deaf", r)
		}
		h = bubbleHolder(t, e, holdConfig{tries: tries})
		h.clock = func() string { return "70" }
		src.set(&holdReport{Work: []heldWork{sub}})
		done, stop = holding(t.Context(), h, src, true, nil)
		defer stop()
		cameWithin(t, done)
		if got, _ := os.ReadFile(tries); string(got) != "70 30 200 70 3\n" {
			t.Errorf("after a rest the record holds %q, want the rest taken", got)
		}
	})
	if last, away, _, rested, given := lastTries(filepath.Join(t.TempDir(), "none")); last != "" || away != "-" ||
		rested != "-" || given != 0 {
		t.Errorf("with no record the last turned away is %q and the last at rest %q", away, rested)
	}
}

// A CAPPED RUN'S STEPS LEFT ARE READ AS A REPORT AT REST GOES OUT, AND ONLY THEN:
// the read is the rollout's, so a beat or a look that changed nothing reads
// none, and each report at rest says what it read.
//
// Mutations: read on every look; read for a beat; report no cap.
func TestACappedRunsStepsLeftAreReadAsAReportAtRestGoesOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":100}`)}}
		h := bubbleHolder(t, e, holdConfig{})
		reads := 0
		h.stepsLeft = func(context.Context) (*int, error) { reads++; return new(9 - reads), nil }
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		_, stop := holding(t.Context(), h, src, true, nil)
		time.Sleep(150 * time.Second)
		synctest.Wait()
		src.set(&holdReport{Work: []heldWork{}, Working: true})
		synctest.Wait()
		stop()
		var left []any
		for _, try := range e.all() {
			if r := try.report.StepsLeft; r != nil {
				left = append(left, *r)
			} else {
				left = append(left, nil)
			}
		}
		if want := []any{8, 7, nil}; !reflect.DeepEqual(left, want) || reads != 2 {
			t.Errorf("it reported %v left after %d reads, want %v after two", left, reads, want)
		}
	})
}

// A CAP'S STEPS LEFT THAT CANNOT BE READ ARE A FAILED TRY, asked again as one
// nothing answered is, never the run's end; a source gone in the read is.
//
// Mutations: end on a read that failed; report without the cap; go on once
// the read finds the source gone.
func TestAStepsLeftReadThatFailsIsAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
		h := bubbleHolder(t, e, holdConfig{})
		reads := 0
		h.stepsLeft = func(context.Context) (*int, error) {
			if reads++; reads < 3 {
				return nil, errors.New("thread/loaded/list: timed out")
			}
			return new(4), nil
		}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		start := time.Now()
		done, stop := holding(t.Context(), h, src, true, nil)
		defer stop()
		if word := cameWithin(t, done); word.Do != "end" || word.Why != "chosen" {
			t.Errorf("it ended on %+v, want the engine's end", word)
		}
		tries := e.all()
		if got, want := e.since(start), at(3); !reflect.DeepEqual(got, want) || *tries[0].report.StepsLeft != 4 {
			t.Errorf("it reported at %v (%+v), want once, at 3s, with 4 left", got, tries)
		}
		h.stepsLeft = func(context.Context) (*int, error) {
			return nil, fmt.Errorf("%w: %w", errHoldSourceGone, errors.New("the app-server is gone"))
		}
		done, stop = holding(t.Context(), h, src, true, nil)
		defer stop()
		if word := cameWithin(t, done); !strings.Contains(word.Do, errHoldSourceGone.Error()) {
			t.Errorf("with its source gone in the read it answered %+v", word)
		}
	})
}

// A TURN'S BEAT SAYS ONLY THAT THE AGENT HAS ONE, within every beat whatever
// the engine's wait, and stops with the script that started it.
//
// Mutations: beat once and stop; wait out the engine's two hours; outlive the
// script.
func TestATurnsBeatStopsWithItsScript(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":7200}`)}}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{}, Said: 4, Working: true})
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		var mu sync.Mutex
		parent := 7
		go whileParent(ctx, cancel, func() int { mu.Lock(); defer mu.Unlock(); return parent }, time.Second)
		done, stop := holding(ctx, bubbleHolder(t, e, holdConfig{}), src, false, nil)
		defer stop()
		time.Sleep(650 * time.Second)
		mu.Lock()
		parent = 1
		mu.Unlock()
		cameWithin(t, done)
		if got, want := e.since(start), at(0, 300, 600); !reflect.DeepEqual(got, want) {
			t.Errorf("it beat at %v, want %v", got, want)
		}
		if ended := time.Since(start); ended > 651*time.Second {
			t.Errorf("the beat went on %v, past its script's end at 650s", ended)
		}
	})
}

// A NOTE GIVEN IS WAITED OUT, AND ONE NOT GIVEN IS ASKED AGAIN: a process that
// lives as long as its run hands each note to its runner, and goes on.
//
// Mutations: return on a note; take a note not given as given.
func TestANoteNotGivenIsAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"say","say":"hi","said":1,"wait_seconds":100}`),
			told(`{"do":"say","say":"hi","said":1,"wait_seconds":100}`), told(`{"do":"end","why":"chosen"}`)}}
		src := newHoldSource()
		src.set(&holdReport{Work: []heldWork{sub}})
		start := time.Now()
		var gave []bool
		done, stop := holding(t.Context(), bubbleHolder(t, e, holdConfig{}), src, false, func(holdWord) bool {
			gave = append(gave, len(gave) > 0)
			return gave[len(gave)-1]
		})
		defer stop()
		if word := cameWithin(t, done); word.Do != "end" || !reflect.DeepEqual(gave, []bool{false, true}) {
			t.Errorf("it ended on %+v, giving %v", word, gave)
		}
		if got, want := e.since(start), at(0, 1, 101); !reflect.DeepEqual(got, want) {
			t.Errorf("it tried at %v, want %v", got, want)
		}
	})
}

// HOLD-STDIO SPEAKS ITS LINES: each report the plugin writes goes to the engine,
// a note comes back as a `say` line answered by a `given`, and the end as an
// `end` line after which it exits; so does an input that ends. A `given` no
// note awaits (a dead helper's, answered late) is dropped, never taken for the
// next note's.
//
// Mutations: report the flags off the plugin's line; say no `say`; wait for no
// `given`; exit without the end's line; outlive the input; take a `given` no
// note awaited.
func TestHoldStdioSpeaksItsLines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"say","say":"hi","said":1,"wait_seconds":100}`),
			told(`{"do":"end","why":"chosen"}`)}}
		h := bubbleHolder(t, e, holdConfig{tells: true})
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		status := make(chan int, 1)
		// run starts hold-stdio on what it is handed, never on the case's
		// variables, which a later part sets anew while this one closes out.
		run := func(h *holder, in io.Reader, out io.WriteCloser) {
			go func() { status <- holdStdio(t.Context(), h, in, out, io.Discard); _ = out.Close() }()
		}
		run(h, inR, outW)
		lines := bufio.NewScanner(outR)
		write := func(s string) {
			if _, err := io.WriteString(inW, s+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		opened := time.Now().Add(-3 * time.Second)
		write(fmt.Sprintf(`{"report":{"work":[{"id":"call_1","kind":"shell","name":"make watch","turn_opened_ms":%d}],"said":0,"tells":false}}`,
			opened.UnixMilli()))
		if !lines.Scan() || lines.Text() != `{"do":"say","say":"hi","said":1,"wait_seconds":100}` {
			t.Fatalf("it said %q, want the note", lines.Text())
		}
		write(`{"given":true}`)
		write(`{"report":{"work":[],"said":1}}`)
		if !lines.Scan() || lines.Text() != `{"do":"end","why":"chosen"}` {
			t.Fatalf("it said %q, want the end", lines.Text())
		}
		if s := cameWithin(t, status); s != exitDone {
			t.Errorf("it exited %d", s)
		}
		_ = inW.Close()
		if r := e.all()[0].report; !r.Tells || len(r.Work) != 1 || len(e.all()) != 2 || e.all()[1].report.Said != 1 {
			t.Errorf("it reported %+v", e.all())
		}
		if got := e.all()[0]; got.ages()["call_1"] != got.at.Sub(opened) {
			t.Errorf("its work's turn is %v old, want the %v since it opened", got.ages(), got.at.Sub(opened))
		}

		h = bubbleHolder(t, &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold"}`)}}, holdConfig{})
		inR, inW = io.Pipe()
		run(h, inR, nopWriteCloser{io.Discard})
		write(`{"report":null}`)
		_ = inW.Close()
		if s := cameWithin(t, status); s != exitDone {
			t.Errorf("with its input ended it exited %d", s)
		}

		note := `{"do":"say","say":"hi","said":1,"wait_seconds":100}`
		e = &bubbleEngine{answers: []engineAnswer{told(note), told(note), told(`{"do":"end","why":"chosen"}`)}}
		h = bubbleHolder(t, e, holdConfig{})
		inR, inW = io.Pipe()
		outR, outW = io.Pipe()
		start := time.Now()
		run(h, inR, outW)
		lines = bufio.NewScanner(outR)
		write(`{"given":true}`)
		write(`{"report":{"work":[{"id":"call_1","kind":"shell","name":"make watch"}],"said":0}}`)
		for _, given := range []string{`{"given":false}`, `{"given":true}`} {
			if !lines.Scan() || lines.Text() != note {
				t.Fatalf("it said %q, want the note", lines.Text())
			}
			write(given)
		}
		if !lines.Scan() || lines.Text() != `{"do":"end","why":"chosen"}` {
			t.Fatalf("it said %q, want the end", lines.Text())
		}
		cameWithin(t, status)
		_ = inW.Close()
		// Taken for the note's, the stray `given` would wait the note out (100 s)
		// where the note not given is asked again after the first pause (1 s).
		if got, want := e.since(start), at(0, 1, 101); !reflect.DeepEqual(got, want) {
			t.Errorf("after a stray `given` it tried at %v, want %v", got, want)
		}
	})
}

// THE GO CLOCK IS THE SHELL'S: the record's readings are compared with the
// box's own, which the executor reads by its rule (internal/sandbox/executor's
// holdClock, quoted here), so the helper's must lie between two of its own.
//
// Mutation, red: read the wall clock where /proc/uptime is there.
func TestTheHoldClockIsTheShells(t *testing.T) {
	t.Parallel()
	const rule = `{ cut -d ' ' -f 1 /proc/uptime 2> /dev/null || date +%s; }`
	shell := func() float64 {
		out, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", rule).Output()
		if err != nil {
			t.Fatal(err)
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := shell()
	got, err := strconv.ParseFloat(holdClock(), 64)
	after := shell()
	if err != nil || got < before || got > after {
		t.Errorf("the helper's clock read %s between the shell's %v and %v", holdClock(), before, after)
	}
}

// A HELD NAME LEAVES THE BOX REDACTED, whichever adapter read it: no
// credential shape is left in a name codex-hold builds or in a line hold-stdio
// reads, and one that straddles the bound is redacted before the cut.
//
// Mutations: send a name as written; redact after the cut; leave hold-stdio's
// names as the plugin wrote them.
func TestAHeldNameLeavesTheBoxRedacted(t *testing.T) {
	t.Parallel()
	for _, s := range redacttest.Shapes() {
		name := `deploy --credential "` + s.Sample + `" &`
		if got := holdName(name); strings.Contains(got, s.Sample) || !strings.Contains(got, redact.Marker) {
			t.Errorf("%s: the name went out as %q", s.Name, got)
		}
		src := newHoldSource()
		line, _ := json.Marshal(map[string]any{"report": holdReport{Work: []heldWork{{ID: "sh_1", Kind: "shell", Name: name}}}})
		readHoldLines(bytes.NewReader(append(line, '\n')), src, make(chan bool, 1), func(int) {}, io.Discard)
		if r, _, _, err := src.now(); err != nil || r == nil || len(r.Work) != 1 || strings.Contains(r.Work[0].Name, s.Sample) {
			t.Errorf("%s: hold-stdio took the plugin's report as %+v (%v)", s.Name, r, err)
		}
	}
	const key = "sk-ant-api03-"
	straddling := strings.Repeat("a ", (holdNameBytes-20)/2) + key + strings.Repeat("Q", 40)
	if got := holdName(straddling); strings.Contains(got, key) || len(got) > holdNameBytes {
		t.Errorf("a key across the bound went out as %q", got[max(len(got)-40, 0):])
	}
}

// A NOTE PUT IN FRONT OF THE AGENT IS KEPT AT ONCE, not with the next try: a
// run that ends before reporting it is otherwise resumed with an answer it
// already had. Never one before any try (no note comes before one), never a
// number going back, and read again by a later process of the run.
//
// Mutations: keep it only with the next try; keep an older number over a
// newer; forget it across processes; write a record before any try.
func TestANoteDeliveredIsKeptAtOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "hold-tries")
	h := &holder{c: holdConfig{tries: path, name: "test"}, away: "-", rested: "-", warn: io.Discard,
		clock: func() string { return "12.50" }}
	h.delivered(2)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a note before any try wrote a record (%v)", err)
	}
	h.keep(200, false, false)
	read := func() []string {
		raw, _ := os.ReadFile(path)
		return strings.Fields(string(raw))
	}
	if got := read(); len(got) != 5 || got[4] != "2" {
		t.Fatalf("the first try kept %q, want the note given before it", got)
	}
	h.delivered(5)
	if got := read(); len(got) != 5 || got[4] != "5" || got[2] != "200" || got[0] != "12.50" {
		t.Errorf("a note delivered kept %q, want note 5 beside the last try as it was", got)
	}
	h.delivered(4)
	h.keep(200, false, true)
	if got := read(); got[4] != "5" {
		t.Errorf("an older note or a later try kept %q, want note 5 still", got)
	}
	if last, _, status, _, given := lastTries(path); given != 5 || last != "12.50" || status != 200 {
		t.Errorf("a later process reads note %d as given beside try %q (%d), want 5 beside 12.50 (200)",
			given, last, status)
	}
}

// A DELIVERY IS A LINE OF ITS OWN carrying a note's number: one beside a
// report, or that names no note, is left, never read as a delivery.
//
// Mutation: read `delivered` beside another key, or a number below 1.
func TestHoldStdioReadsADeliveryAlone(t *testing.T) {
	t.Parallel()
	var got []int
	in := strings.Join([]string{
		`{"delivered":3}`, `{"delivered":0}`, `{"delivered":"4"}`, `{"delivered":5,"given":true}`,
		`{"delivered":6,"report":null}`, `{"delivered":7}`,
	}, "\n") + "\n"
	readHoldLines(strings.NewReader(in), newHoldSource(), make(chan bool, 1), func(n int) { got = append(got, n) },
		io.Discard)
	if !reflect.DeepEqual(got, []int{3, 7}) {
		t.Errorf("it read deliveries %v, want [3 7]", got)
	}
}
