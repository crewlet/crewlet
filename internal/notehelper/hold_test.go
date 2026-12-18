package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine is a hold route that answers each report with the next of its
// answers, the last again once they run out, and keeps every report.
type fakeEngine struct {
	answers []func(http.ResponseWriter)
	reports record[holdReport]
	srv     *httptest.Server
}

func newFakeEngine(t *testing.T, answers ...func(http.ResponseWriter)) *fakeEngine {
	t.Helper()
	e := &fakeEngine{answers: answers}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report holdReport
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &report)
		n := len(e.reports.all()) + 1
		e.answers[min(n, len(e.answers))-1](w)
		e.reports.add(report)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *fakeEngine) got() []holdReport { return e.reports.all() }

// reported waits for n reports.
func (e *fakeEngine) reported(n int) {
	e.reports.await(func(r []holdReport) bool { return len(r) >= n })
}

// answered is an answer of the engine's: status, the header naming it, and body.
func answered(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("X-Crewlet-Engine", "1")
		if status != http.StatusOK {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func holder4(t *testing.T, e *fakeEngine, said int) (*holder, string) {
	t.Helper()
	r, err := newRoute(e.srv.URL+"/mcp/tok/hold", "the hold route")
	if err != nil {
		t.Fatal(err)
	}
	tries := filepath.Join(t.TempDir(), "hold-tries")
	n := 0
	return &holder{to: r, tries: tries, away: "-", said: said, pace: quickPacing, beat: time.Hour,
		clock: func() string { n++; return strings.Repeat("1", n) }, warn: io.Discard}, tries
}

// working lists what is set to it.
type working struct {
	mu    sync.Mutex
	now   []heldWork
	errs  int
	looks record[int]
}

func (w *working) set(work ...heldWork) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.now = work
}

func (w *working) list(context.Context) ([]heldWork, *int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.looks.add(0)
	if w.errs > 0 {
		w.errs--
		return nil, nil, &rpcError{Code: -32600, Message: "thread not loaded"}
	}
	return w.now, nil, nil
}

var (
	sub   = heldWork{ID: "thread-a", Kind: "subagent", Name: "survey the code"}
	shell = heldWork{ID: "call_1", Kind: "shell", Name: "make watch"}
)

// A RUN ASKS THE ENGINE ONLY WITH WORK TO ASK ABOUT, then once more each
// time it changes, at once, and otherwise only when due; a note already given is
// not taken twice, and a run told to end, or no longer known, ends.
//
// Mutations: ask with nothing running; report again while nothing changed; take a
// note already given; end on a 503; take a token-less answer for the run's word.
func TestARunAsksTheEngineOnlyAsItsWorkChanges(t *testing.T) {
	t.Parallel()
	// An engine asked with nothing running ends the run, so such a report shows.
	quiet := newFakeEngine(t, answered(200, `{"do":"end"}`))
	h, _ := holder4(t, quiet, 0)
	var w working
	if word, err := h.ask(t.Context(), w.list); err != nil || word.Do != "none" || len(quiet.got()) != 0 {
		t.Fatalf("with nothing running it answered %+v, %v and reported %d times", word, err, len(quiet.got()))
	}
	e := newFakeEngine(t, answered(200, `{"do":"hold","wait_seconds":7200}`))
	h, _ = holder4(t, e, 0)
	w.set(sub, shell)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan holdWord, 1)
	go func() {
		word, _ := h.ask(ctx, w.list)
		done <- word
	}()
	e.reported(1)
	// LOOKED AT AGAIN AND AGAIN, nothing changed: no second report.
	seen := len(w.looks.all())
	w.looks.await(func(l []int) bool { return len(l) >= seen+5 })
	if n := len(e.got()); n != 1 {
		t.Fatalf("with nothing changed it reported %d times", n)
	}
	w.set(sub)
	e.reported(2)
	cancel()
	<-done
	got := e.got()
	if want := []holdReport{{Work: []heldWork{sub, shell}}, {Work: []heldWork{sub}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("it reported %+v, want %+v", got, want)
	}

	for name, tc := range map[string]struct {
		answers []func(http.ResponseWriter)
		said    int
		want    holdWord
	}{
		"a note":                    {[]func(http.ResponseWriter){answered(200, `{"do":"say","say":"CLOSING","said":3}`)}, 2, holdWord{Do: "say", Say: "CLOSING", Said: 3}},
		"a note given, then an end": {[]func(http.ResponseWriter){answered(200, `{"do":"say","say":"again","said":2}`), answered(200, `{"do":"end","why":"chosen"}`)}, 2, holdWord{Do: "end"}},
		"turned away, then an end":  {[]func(http.ResponseWriter){answered(503, `{}`), answered(200, `{"do":"end","why":"check"}`)}, 0, holdWord{Do: "end"}},
		"a run no longer known":     {[]func(http.ResponseWriter){answered(404, `{}`)}, 0, holdWord{Do: "end"}},
		"an unreadable answer":      {[]func(http.ResponseWriter){answered(200, `nonsense`), answered(200, `{"do":"end"}`)}, 0, holdWord{Do: "end"}},
	} {
		e := newFakeEngine(t, tc.answers...)
		h, _ := holder4(t, e, tc.said)
		w := working{now: []heldWork{sub}}
		if word, err := h.ask(t.Context(), w.list); err != nil || word != tc.want {
			t.Errorf("%s: answered %+v, %v, want %+v", name, word, err, tc.want)
		}
	}
}

// WHAT FINISHED WITH NOTHING LEFT RUNNING IS HANDED OVER: a run asked before
// reports that nothing runs, and the engine's end then stops nothing, so the run
// goes on to hand its results over; a list that cannot be read just now is read
// again, never taken for nothing running.
//
// Mutations: stop asking once nothing runs; take the end for one with work; end
// on a list refused.
func TestWhatFinishedWithNothingRunningIsHandedOver(t *testing.T) {
	t.Parallel()
	e := newFakeEngine(t, answered(200, `{"do":"end","why":"finished"}`))
	h, _ := holder4(t, e, 1)
	w := working{errs: 2}
	if word, err := h.ask(t.Context(), w.list); err != nil || word.Do != "none" {
		t.Errorf("answered %+v, %v, want the results handed over", word, err)
	}
	if got := e.got(); len(got) != 1 || got[0].Said != 1 || got[0].Work == nil || len(got[0].Work) != 0 {
		t.Errorf("it reported %+v, want nothing running, its note heard", got)
	}
	w.set(sub)
	if word, _ := h.ask(t.Context(), w.list); word.Do != "end" {
		t.Errorf("with work running the end is taken as %+v", word)
	}
}

// EVERY TRY IS KEPT where the engine reads it, the last turned away carried
// across the run's several asks.
//
// Mutation: forget the earlier away, or keep only answered tries.
func TestEveryTryIsKept(t *testing.T) {
	t.Parallel()
	e := newFakeEngine(t, answered(503, `{}`), answered(200, `{"do":"end"}`))
	h, tries := holder4(t, e, 0)
	if _, err := h.ask(t.Context(), (&working{now: []heldWork{sub}}).list); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(tries); string(got) != "11 1 200 11\n" {
		t.Errorf("the record holds %q, want the last try's clock, the one turned away, its status and the last at rest", got)
	}
	if away, rested := lastTries(tries); away != "1" || rested != "11" {
		t.Errorf("the next ask reads the last turned away as %q and the last at rest as %q", away, rested)
	}
	if away, rested := lastTries(tries + "-none"); away != "-" || rested != "-" {
		t.Errorf("with no record the last turned away is %q and the last at rest %q", away, rested)
	}
}

// A TURN'S BEAT SAYS ONLY THAT THE AGENT HAS ONE, within every beat, and stops
// with the script that started it.
//
// Mutation: beat once and stop, or outlive the script.
func TestATurnsBeatStopsWithItsScript(t *testing.T) {
	t.Parallel()
	e := newFakeEngine(t, answered(200, `{"do":"hold","wait_seconds":7200}`))
	h, _ := holder4(t, e, 4)
	h.beat = 5 * time.Millisecond
	var mu sync.Mutex
	parent := 7
	done := make(chan struct{})
	go func() {
		h.working(t.Context(), func() int { mu.Lock(); defer mu.Unlock(); return parent })
		close(done)
	}()
	e.reported(2)
	mu.Lock()
	parent = 1
	mu.Unlock()
	// ONE BEAT MAY BE ON ITS WAY as the script goes; a second is a beat that outlived it.
	after := len(e.got()) + 2
	if _, beat := e.reports.awaitOr(done, func(r []holdReport) bool { return len(r) >= after }); beat {
		t.Fatal("the beat went on with its script gone")
	}
	for _, r := range e.got() {
		if !r.Working || r.Said != 4 || r.Work == nil || len(r.Work) != 0 {
			t.Errorf("a beat said %+v", r)
		}
	}
}
