package main

import (
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

// A STOP HOOK'S ASK IS MARKED WHILE IN FLIGHT: the run's script never ends
// its harness under an ask the engine has not answered (internal/sandbox/
// executor's grokOver), and the mark goes as the firing returns.
//
// Mutations: no mark; the mark left behind.
func TestAStopHooksAskIsMarkedWhileInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		b.f.asking = filepath.Join(t.TempDir(), "hold-asking")
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"hold","wait_seconds":60}`),
			told(`{"do":"end","why":"chosen"}`)}}
		done := make(chan struct{})
		go func() { b.fire(t.Context(), (&stopRig{}).ask(e), b.stop); close(done) }()
		synctest.Wait()
		if _, err := os.Stat(b.f.asking); err != nil || len(e.all()) != 1 {
			t.Errorf("held after %d reports, the ask is unmarked: %v", len(e.all()), err)
		}
		<-done
		if _, err := os.Stat(b.f.asking); !os.IsNotExist(err) {
			t.Errorf("the firing returned leaving its mark: %v", err)
		}
	})
}
