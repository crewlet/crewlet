package main

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
)

// failing is a stdout the harness stopped reading.
type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A NOTE NEVER WRITTEN IS NEVER HEARD: a block the harness did not take keeps
// no note's number and starts no beat, so the next Stop reports the last note
// heard and the engine says it again.
//
// Mutation: keep the number as the engine answers.
func TestANoteNeverWrittenIsNeverHeard(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		e := &bubbleEngine{answers: []engineAnswer{told(`{"do":"say","say":"Your sub-agent finished.","said":1}`)}}
		rig := &stopRig{}
		grokHook(t.Context(), b.f, strings.NewReader(b.stop), failing{}, io.Discard, hookEnv, rig.ask(e))
		if readSaid(b.f.say) != 0 || len(rig.beats) != 0 {
			t.Errorf("said %d, beats %v: want no note heard and no beat", readSaid(b.f.say), rig.beats)
		}
	})
}

// AN UNANSWERED ASK SAYS SO: the hook's stderr names the limit it gave up at,
// which the harness keeps beside the run.
//
// Mutation: give up in silence.
func TestAnUnansweredAskSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b := newGrokBox(t)
		b.f.hookSeconds = 120
		e := &bubbleEngine{answers: []engineAnswer{{unreached: true}}}
		_, errs := fireOn(t.Context(), grokHook, b.f, (&stopRig{}).ask(e), b.stop, hookEnv)
		if !strings.Contains(errs, "no answer within the hook's limit (2m0s); the finish goes on unasked") {
			t.Errorf("the hook said %q, want the limit it gave up at", errs)
		}
	})
}
