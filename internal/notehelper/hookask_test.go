package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
)

// A STOP HOOK'S ASK IS MARKED WHILE IN FLIGHT: the run's script never ends
// its harness under an ask the engine has not answered (internal/sandbox/
// executor's grokOver), and the mark goes as the firing returns.
//
// Mutations: no mark; the mark left behind; no nonce beside the id.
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
	if word, _ := (&stopRig{}).ask(e).ask(t.Context(), f, io.Discard, "grok-hook", func(context.Context) ([]heldWork, error) {
		return []heldWork{}, nil
	}, nil); word.Do != "none" || len(e.all()) != 0 {
		t.Errorf("a hook marked with no nonce asked %d times and was told %q, want nothing asked", len(e.all()), word.Do)
	}
}
