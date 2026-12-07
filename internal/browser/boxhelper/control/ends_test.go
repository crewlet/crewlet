package control_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/coord"
)

// endedOf is the ended record a relay of the job hands on for epoch, as a
// poll's answer carries the command, in the engine's words.
func endedOf(epoch int, words string) map[string]any {
	return map[string]any{"t": "ended", "v": 1, "epoch": epoch, "words": words}
}

// endWordsOf is the engine's words for the end of epoch, a text no page or
// server writes.
func endWordsOf(epoch int) string {
	return fmt.Sprintf("jane had your browser from 14:05 to 14:%02d UTC, and let it go.", 5+epoch)
}

// toldOnce fails t unless r is a call answered, as an error and in the
// server's place, with the words of each end in order, a blank line between,
// and browser.ClosingWords once after them.
func toldOnce(t *testing.T, r boxhelpertest.Result, what string, ends ...string) {
	t.Helper()
	want := strings.Join(append(ends, browser.ClosingWords), "\n\n")
	if r.Error != nil || !r.IsError || r.Text() != want {
		t.Fatalf("%s: answered %+v %q, want an error of %q", what, r.Error, r.Text(), want)
	}
}

// controlDo calls the probe's control, one on the probe's clock under the
// box's control and words, with args: "new" makes it, and "gate" asks its
// gate of a job.
func controlDo(t *testing.T, p *boxhelpertest.Probe, call string, args ...any) holdSeen {
	t.Helper()
	if args == nil {
		args = []any{}
	}
	var got holdSeen
	p.Do(map[string]any{"op": "control", "call": call, "args": args}, &got)
	return got
}

// told is what the probe's control's gate answers a call of job: its words
// in the server's place, or "" where the call goes on.
func told(t *testing.T, p *boxhelpertest.Probe, job string) string {
	t.Helper()
	var said string
	if seen := controlDo(t, p, "gate", job); string(seen.Answered) != "null" {
		if err := json.Unmarshal(seen.Answered, &said); err != nil {
			t.Fatalf("the gate answered %s, neither words nor nothing", seen.Answered)
		}
	}
	return said
}

// closingAfter is ends' words in order, a blank line between, and the closing
// words once after them, as deny-once tells them.
func closingAfter(ends ...string) string {
	return strings.Join(append(ends, browser.ClosingWords), "\n\n")
}

// THE FIRST CALL AFTER AN UNTOLD END IS REFUSED ONCE WITH EVERY END: a hold
// let go with no ended (told in its own words) and one ended in the engine's
// words leave any job's next call answered with both, oldest first, and the
// closing words once, the call after going on; an end refused during is still
// told; an ended after a lapse already told is told again, a repeat not; an
// older epoch goes first; control.untold are kept, the newest. On the probe's
// clock on each Node, and on the newest pair through relay.sock and the shim,
// the told call never run.
//
// Mutations, each red: refuse every call; repeat the closing words after each
// end; forget an end the model was refused during; drop an ended whose lapse
// was told.
func TestTheFirstCallAfterAnUntoldEndIsRefusedOnceWithEveryEnd(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "record", jobA, released)
		controlDo(t, p, "record", jobA, holdOf(jobA, 2))
		at(t, "epoch 2's ended", controlDo(t, p, "record", jobA, endedOf(2, endWordsOf(2))), "", 0, "")
		if got, want := told(t, p, jobB), closingAfter(lost, endWordsOf(2)); got != want {
			t.Errorf("the first call after two untold ends, job B's, was answered %q, want %q", got, want)
		}
		if got := told(t, p, jobB); got != "" {
			t.Errorf("the call after the ends were told was answered %q, want it to go on", got)
		}

		controlDo(t, p, "record", jobA, holdOf(jobA, 3))
		if got := told(t, p, jobA); got != refusal {
			t.Fatalf("a call while epoch 3 lives was answered %q, want its refusal", got)
		}
		advance(p, 30_000)
		if got, want := told(t, p, jobA), closingAfter(lost); got != want {
			t.Errorf("the first call after epoch 3, refused during it, lapsed was answered %q, want %q", got, want)
		}
		controlDo(t, p, "record", jobA, endedOf(3, endWordsOf(3)))
		if got, want := told(t, p, jobA), closingAfter(endWordsOf(3)); got != want {
			t.Errorf("an ended after the lapse the model was told of was answered %q, want %q", got, want)
		}
		controlDo(t, p, "record", jobA, endedOf(3, endWordsOf(9)))
		at(t, "epoch 3 again after its ended", controlDo(t, p, "record", jobA, holdOf(jobA, 3)), "", 0, "")
		if got := told(t, p, jobA); got != "" {
			t.Errorf("a repeat of epoch 3's ended was told %q, want nothing", got)
		}

		controlDo(t, p, "record", jobA, endedOf(11, endWordsOf(11)))
		controlDo(t, p, "record", jobA, endedOf(10, endWordsOf(10)))
		if got, want := told(t, p, jobA), closingAfter(endWordsOf(10), endWordsOf(11)); got != want {
			t.Errorf("an older epoch's end, come after a newer's, was answered %q, want %q", got, want)
		}
		for epoch := 4; epoch <= 8; epoch++ {
			controlDo(t, p, "record", jobA, endedOf(epoch, endWordsOf(epoch)))
		}
		newest := []string{endWordsOf(5), endWordsOf(6), endWordsOf(7), endWordsOf(8)}
		if got, want := told(t, p, jobA), closingAfter(newest...); got != want {
			t.Errorf("five untold ends were answered %q, want the newest %d, %q", got, coord.MaxBrowserControlEnds, want)
		}
	})

	h := hold(t, boxhelpertest.Options{})
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "the hold placed", jobA, 1, browser.HoldHeld)
	elsewhere := map[string]any{"url": h.page.URL() + "elsewhere"}
	if r := h.model.Call("browser_navigate", elsewhere); r.Error != nil || !r.IsError || r.Text() != refusal {
		t.Fatalf("a call while held was answered %+v %q, want the hold's refusal", r.Error, r.Text())
	}
	h.relay.Send(endedOf(1, endWordsOf(1)))
	h.expect(t, h.relay, "the hold its ended ended", "", 0, "")
	h.relay.Send(released)
	toldOnce(t, h.model.Call("browser_navigate", elsewhere), "the first call once the hold ended", endWordsOf(1))
	r := h.model.Call("browser_snapshot", nil)
	acted(t, r, "the call after the model was told")
	if !strings.Contains(r.Text(), "- Page URL: "+h.page.URL()+"\n") {
		t.Errorf("after the end was told the browser showed %q, want the page the model was on: neither call "+
			"answered in the server's place ran", r.Text())
	}
}

// UNTOLD ENDS WAIT WHILE A HOLD OF THE CALL'S JOB LIVES: with an end the model
// was not told of, a person taking the browser again has each call of the job
// refused in the new hold's words alone, the end still untold; once that hold
// ends, the first call is told both ends, oldest first. On the probe's clock
// on each Node.
//
// Mutation: answer the call with the untold ends before the live hold's
// refusal.
func TestUntoldEndsWaitWhileAHoldOfTheCallsJobLives(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "record", jobA, endedOf(1, endWordsOf(1)))
		controlDo(t, p, "record", jobA, holdOf(jobA, 2))
		for _, what := range []string{"the first call", "the next call"} {
			if got := told(t, p, jobA); got != refusal {
				t.Fatalf("%s while epoch 2 lives, epoch 1's end untold, was answered %q, want epoch 2's refusal "+
					"alone", what, got)
			}
		}
		controlDo(t, p, "record", jobA, endedOf(2, endWordsOf(2)))
		if got, want := told(t, p, jobA), closingAfter(endWordsOf(1), endWordsOf(2)); got != want {
			t.Errorf("the first call once epoch 2 ended was answered %q, want %q", got, want)
		}
	})
}

// AN ENDED OFF ITS SHAPE IS REFUSED: an ended record whose epoch is no
// positive integer, whose words are missing, empty or past
// browser.MaxHoldWordsBytes, or which sets a key this build does not declare,
// a cause among them, is answered bad_ended, which ends its relay's
// connection: the live hold of its epoch stands and no end is kept of it. One
// whose words run to the bound is taken. On the probe's clock on each Node.
//
// Mutations, each red: take an ended of any shape; take words of any length.
func TestAnEndedOffItsShapeIsRefused(t *testing.T) {
	t.Parallel()
	refused := map[string]func(e map[string]any){
		"an epoch of no integer": func(e map[string]any) { e["epoch"] = 1.5 },
		"an epoch below 1":       func(e map[string]any) { e["epoch"] = 0 },
		"no words":               func(e map[string]any) { delete(e, "words") },
		"empty words":            func(e map[string]any) { e["words"] = "" },
		"words past the bound": func(e map[string]any) {
			e["words"] = strings.Repeat("x", browser.MaxHoldWordsBytes+1)
		},
		"a cause, a key this build does not declare": func(e map[string]any) { e["cause"] = "released" },
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		for what, change := range refused {
			e := endedOf(1, endWordsOf(1))
			change(e)
			seen := controlDo(t, p, "record", jobA, e)
			var why string
			if json.Unmarshal(seen.Answered, &why) != nil || why != "bad_ended" {
				t.Errorf("an ended of %s was answered %s, want bad_ended", what, seen.Answered)
			}
			at(t, "after an ended of "+what, seen, jobA, 1, browser.HoldHeld)
		}
		if got := told(t, p, jobB); got != "" {
			t.Errorf("after refused endeds alone, a call of another job was told %q, want no end kept", got)
		}
		words := strings.Repeat("x", browser.MaxHoldWordsBytes)
		at(t, "an ended at the bound", controlDo(t, p, "record", jobA, endedOf(1, words)), "", 0, "")
		if got, want := told(t, p, jobA), closingAfter(words); got != want {
			t.Errorf("the first call after an ended at the bound was answered %q, want %q", got, want)
		}
	})
}

// THE BOX SHOWS ONLY THE ENGINE'S WORDS: no module the helper ships holds a
// sentence of the engine's, the closing words or a person's, so what the
// model is told of the ends is config.json's words and the ended records'
// alone: with words.closing another sentence, the model is told an ended's
// words byte for byte and that sentence after them; and the box keeps as many
// untold ends as control.untold says, the newest. On the probe's clock on
// each Node.
//
// Mutations, each red: the closing words a literal in ends.mjs; the untold
// ends bounded by a literal of their own.
func TestTheBoxShowsOnlyTheEnginesWords(t *testing.T) {
	t.Parallel()
	for _, f := range boxhelper.Files() {
		for _, words := range []string{browser.ClosingWords, browser.SnapshotWords, browser.NotRunWords,
			"had your browser", "lost touch with it"} {
			if bytes.Contains(f.Body, []byte(words)) {
				t.Errorf("%s holds the engine's words %q, which config.json and the records carry", f.Name, words)
			}
		}
	}
	const closing = "A sentence of this case's, which only config.json says."
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"words": map[string]any{"closing": closing}, "control": map[string]any{
				"untold": 2}}}).Probe(t)
		controlDo(t, p, "new")
		for epoch := 1; epoch <= 3; epoch++ {
			controlDo(t, p, "record", jobA, endedOf(epoch, endWordsOf(epoch)))
		}
		want := endWordsOf(2) + "\n\n" + endWordsOf(3) + "\n\n" + closing
		if got := told(t, p, jobA); got != want {
			t.Errorf("three ends under control.untold 2 and a closing of the case's were told %q, want %q", got, want)
		}
	})
}
