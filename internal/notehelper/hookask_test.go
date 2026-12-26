package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
)

// A STOP HOOK'S ASK IS MARKED WHILE IN FLIGHT: the run's script never ends
// its harness under an ask the engine has not answered (internal/sandbox/
// executor's grokOver), and the mark goes as the firing returns. A hook that
// still holds its mark at the engine's end marks -ended.
//
// Mutations: no mark; the mark left behind; no nonce beside the id; a hook
// holding its mark taken for one its run outlived.
func TestAStopHooksAskIsMarkedWhileInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		b.f.asking, b.f.askingNonce = filepath.Join(t.TempDir(), "hold-asking"), "0a1b2c3d"
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":60}`),
			told(`{"do":"end","why":"chosen"}`)}}
		done := make(chan struct{})
		go func() { b.fire(t.Context(), (&stopRig{}).ask(e), b.stop); close(done) }()
		synctest.Wait()
		if raw, err := os.ReadFile(b.f.asking); err != nil || string(raw) != strconv.Itoa(os.Getpid())+" 0a1b2c3d\n" ||
			len(e.all()) != 1 {
			t.Errorf("held after %d reports, the ask is marked %q (%v), want its id and nonce", len(e.all()), raw, err)
		}
		<-done
		if _, err := os.Stat(b.f.asking); !os.IsNotExist(err) {
			t.Errorf("the firing returned leaving its mark: %v", err)
		}
		if raw, err := os.ReadFile(b.f.ended); err != nil || string(raw) != "-\nchosen\n" {
			t.Errorf("a hook holding its mark marked the end %q (%v), want no report's size and the why", raw, err)
		}
	})
}

// A STOP HOOK REMOVES ITS ASK'S MARK ONLY WHILE IT IS ITS OWN: a hook its run
// outlived returns after the next job's own hook marked -asking, and that mark
// must stand, or the next job's watch would end its harness under its ask.
// A hook given -asking without a nonce asks nothing, since nothing could find
// and end it.
//
// Mutations: the mark removed whoever wrote it; an ask with no nonce.
func TestAStopHookRemovesItsAsksMarkOnlyWhileItIsItsOwn(t *testing.T) {
	t.Parallel()
	f := hookFlags(t, t.TempDir())
	f.asking, f.askingNonce = filepath.Join(t.TempDir(), "hold-asking"), "0a1b2c3d"
	ask := (&stopRig{}).ask(&bubbleEngine{})
	done := ask.rest(f)
	next := procMark(os.Getpid()+1, "4e5f")
	write(t, f.asking, string(next))
	done()
	if raw, err := os.ReadFile(f.asking); err != nil || string(raw) != string(next) {
		t.Errorf("the next job's mark reads %q (%v) once an outlived hook returned, want it standing", raw, err)
	}
	ask.rest(f)()
	if _, err := os.Stat(f.asking); !os.IsNotExist(err) {
		t.Errorf("a hook's own mark stands once it returned: %v", err)
	}

	f.askingNonce = ""
	e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
	if word, _ := (&stopRig{}).ask(e).ask(t.Context(), f, takeConfig{}, io.Discard, "grok-hook", func(context.Context) ([]heldWork, error) {
		return []heldWork{}, nil
	}, nil); word.Do != "none" || len(e.all()) != 0 {
		t.Errorf("a hook marked with no nonce asked %d times and was told %q, want nothing asked", len(e.all()), word.Do)
	}
}

// A STOP HOOK ITS RUN OUTLIVED ASKS NO MORE AND MARKS NOTHING: once -asking no
// longer holds the firing's mark (the next job's clear removed it, or that
// job's own hook marked it), the hook would write the next job's tries, and an
// `end` (its token one the engine no longer knows) would end that job's
// harness, and a `say` would write the next job's note, tries and beat. So it
// stops before its next try, a try the clear overtook keeps nothing in the
// next job's record (its note given would take that job's answer for one
// already given), and a word answered under it is heeded not at all.
//
// Mutations: no check before a try; none as the record is written; none after
// the engine's word, or one for an end alone; none as the note is handed.
func TestAStopHookItsRunOutlivedAsksNoMoreAndMarksNothing(t *testing.T) {
	t.Parallel()
	hold, end := told(`{"do":"hold","wait_seconds":60}`), told(`{"do":"end","why":"chosen"}`)
	say := told(`{"do":"say","say":"Your sub-agent finished.","said":1,"wait_seconds":60}`)
	for name, c := range map[string]struct {
		answers []engineAnswer
		at      int // the try under which the next job takes -asking, 0 for before the first
		tries   int
		hand    bool // taken instead as the note is handed, past the engine's word: its block is out
	}{
		"taken before it asks":             {answers: []engineAnswer{end}, at: 0, tries: 0},
		"taken while the engine holds it":  {answers: []engineAnswer{hold, end}, at: 1, tries: 1},
		"taken under the try that ends it": {answers: []engineAnswer{end}, at: 1, tries: 1},
		"taken under the try that says":    {answers: []engineAnswer{say}, at: 1, tries: 1},
		"taken as the note is handed":      {answers: []engineAnswer{say}, at: -1, tries: 1, hand: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b := newGrokBox(t)
				b.f.asking, b.f.askingNonce = filepath.Join(t.TempDir(), "hold-asking"), "0a1b2c3d"
				next := string(procMark(os.Getpid()+1, b.f.askingNonce))
				// The next job's clear and its own hook's first try; run on the
				// client's goroutine too, so no Fatal.
				const nextTries = "5.00 - 200 5.00 0\n"
				take := func() {
					for path, text := range map[string]string{b.f.asking: next, b.f.tries: nextTries} {
						if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
							t.Error(err)
						}
					}
				}
				e := &bubbleEngine{answers: c.answers}
				rig := &stopRig{}
				ask := rig.ask(e)
				made := ask.holder
				holders := 0
				ask.holder = func(hc holdConfig, w io.Writer) (*holder, error) {
					h, err := made(hc, w)
					if err != nil {
						return nil, err
					}
					if holders++; c.at == 0 || c.hand && holders == 2 {
						take()
					}
					h.to.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						if len(e.all())+1 == c.at {
							take()
						}
						return e.RoundTrip(r)
					})}
					return h, nil
				}
				if out := b.fire(t.Context(), ask, b.stop); (out != "") != c.hand {
					t.Errorf("an outlived hook answered %q; want its block only where it was out before the take",
						out)
				}
				if got := len(e.all()); got != c.tries {
					t.Errorf("an outlived hook tried %d times, want %d: none after the next job took -asking", got,
						c.tries)
				}
				if raw, err := os.ReadFile(b.f.ended); !os.IsNotExist(err) {
					t.Errorf("an outlived hook marked the next job's run ended: %q (%v)", raw, err)
				}
				if raw, err := os.ReadFile(b.f.asking); err != nil || string(raw) != next {
					t.Errorf("the next job's mark reads %q (%v), want it standing", raw, err)
				}
				if raw, err := os.ReadFile(b.f.say); !os.IsNotExist(err) {
					t.Errorf("an outlived hook kept the next job's note number: %q (%v)", raw, err)
				}
				if raw, err := os.ReadFile(b.f.tries); err != nil || string(raw) != nextTries {
					t.Errorf("the next job's record reads %q (%v), want %q: an outlived hook kept a try or a note "+
						"given there", raw, err, nextTries)
				}
				if len(rig.beats) != 0 {
					t.Errorf("an outlived hook started %d beats, want none", len(rig.beats))
				}
			})
		})
	}
}

// roundTripFunc is a hold route as a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
