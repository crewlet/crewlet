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
	"github.com/crewlet/crewlet/internal/provenance"
)

// endedOf is the ended record a relay of the job hands on for epoch, as a
// poll's answer carries the command, in the engine's words.
func endedOf(epoch int, words string) map[string]any {
	return map[string]any{"t": "ended", "v": 1, "epoch": epoch, "words": words}
}

// toldOf is the told record a relay of the job hands on for epoch, as a poll's
// answer carries the command: the model was told of that end.
func toldOf(epoch int) map[string]any {
	return map[string]any{"t": "told", "v": 1, "epoch": epoch}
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
	return toldUnder(t, p, job, "")
}

// boundary is the fence a case's calls are fenced under on the probe.
const boundary = "ABCDEFGHIJKLMNOP"

// pageFenced is text, a page's words, inside boundary's fence.
func pageFenced(text string) string {
	return provenance.Fence(boundary, provenance.SourceBrowserPage, provenance.TrustExternal, nil, text)
}

// toldUnder is told for a call whose connection fences under b, a fresh
// fence of the probe's own for "".
func toldUnder(t *testing.T, p *boxhelpertest.Probe, job, b string) string {
	t.Helper()
	var said string
	if seen := controlDo(t, p, "gate", job, b); string(seen.Answered) != "null" {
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

// THE FIRST CALL AFTER AN UNTOLD END IS REFUSED ONCE WITH EVERY END: two ends
// (one in the hold's own words) leave any job's next call answered with both,
// oldest first, their holds' tabs, both holds' of an epoch placed again, the
// first control.report_tabs each way in the call's fence, the rest counted,
// and the closing words once, the next call going on; an end refused during
// is still told; an ended after a told lapse is told again, a repeat not; an
// older epoch goes first; control.untold are kept, the newest. On each Node's
// probe clock, and through relay.sock and the shim, the told call never run.
//
// Mutations, each red: refuse every call; repeat the closing words after each
// end; forget an end refused during; drop an ended whose lapse was told; tell
// tabs unfenced, past report_tabs, or of an epoch's last hold alone.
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

		q := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"report_tabs": 2}}}).Probe(t)
		controlDo(t, q, "new")
		controlDo(t, q, "page", "opened", pageOf("t1", "Old", "https://old.example/"))
		controlDo(t, q, "record", jobA, holdOf(jobA, 1))
		controlDo(t, q, "page", "opened", pageOf("t2", "<b>Fish & chips</b>", "https://example.com/menu"))
		controlDo(t, q, "page", "closed", pageOf("t1", "Old", "https://old.example/"))
		controlDo(t, q, "record", jobA, released)
		controlDo(t, q, "record", jobA, holdOf(jobA, 2))
		for _, id := range []string{"t3", "t4", "t5"} {
			controlDo(t, q, "page", "opened", pageOf(id, id, "https://"+id+".example/"))
		}
		controlDo(t, q, "record", jobA, endedOf(2, endWordsOf(2)))
		tabs := browser.TabsWords +
			"\n- " + browser.OpenedWords + ": " + pageFenced("<b>Fish & chips</b> (https://example.com)") +
			"\n- " + browser.OpenedWords + ": " + pageFenced("t3 (https://t3.example)") +
			"\n- " + browser.ClosedWords + ": " + pageFenced("Old (https://old.example)") +
			"\n" + fmt.Sprintf(browser.MoreWords, 2)
		if got, want := toldUnder(t, q, jobB, boundary), closingAfter(lost, endWordsOf(2), tabs); got != want {
			t.Errorf("two ends whose holds' reports name four tabs opened and one closed, under report_tabs 2, "+
				"were answered %q, want %q", got, want)
		}

		r := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"report_tabs": 2}}}).Probe(t)
		controlDo(t, r, "new")
		controlDo(t, r, "record", jobA, holdOf(jobA, 1))
		controlDo(t, r, "page", "opened", pageOf("t1", "First", "https://one.example/a"))
		controlDo(t, r, "page", "opened", pageOf("t2", "Second", "https://two.example/b"))
		advance(r, 30_000)
		controlDo(t, r, "record", jobA, holdOf(jobA, 1))
		controlDo(t, r, "page", "opened", pageOf("t3", "Third", "https://three.example/c"))
		controlDo(t, r, "record", jobA, released)
		tabs = browser.TabsWords +
			"\n- " + browser.OpenedWords + ": " + pageFenced("First (https://one.example)") +
			"\n- " + browser.OpenedWords + ": " + pageFenced("Second (https://two.example)") +
			"\n" + fmt.Sprintf(browser.MoreWords, 1)
		if got, want := toldUnder(t, r, jobB, boundary), closingAfter(lost, tabs); got != want {
			t.Errorf("an epoch's hold placed again after it lapsed, two tabs opened in the first and one in the "+
				"second, under report_tabs 2, was told %q, want %q", got, want)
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

// A WAIT'S TOLD DROPS ITS END, AND ONE BEFORE ITS END LEAVES NONE: of two
// untold ends, a told of the first, sent twice, leaves the next call answered
// with the second alone; a told of a live hold, its calls still refused, keeps
// its ended from being told, as one does a lapse after it, or an ended of an
// epoch never placed, so the next call goes on, unless control.untold newer
// tolds came between; and a told of epoch 0, or one carrying words, is
// answered bad_told, which ends the relay's connection. On each Node's probe
// clock.
//
// Mutations, each red: keep an end a told came for; record an end whose told
// came first; keep every told; take a told with a key the box does not
// declare.
func TestAWaitsToldDropsItsEndAndOneBeforeItsEndLeavesNone(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		w := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, w, "new")
		for epoch := 1; epoch <= 2; epoch++ {
			controlDo(t, w, "record", jobA, holdOf(jobA, epoch))
			controlDo(t, w, "record", jobA, endedOf(epoch, endWordsOf(epoch)))
		}
		controlDo(t, w, "record", jobA, released)
		controlDo(t, w, "record", jobA, toldOf(1))
		controlDo(t, w, "record", jobA, toldOf(1))
		if got, want := told(t, w, jobB), closingAfter(endWordsOf(2)); got != want {
			t.Errorf("two ends, the first told by a wait, were answered %q, want the second alone, %q", got, want)
		}
		controlDo(t, w, "record", jobA, holdOf(jobA, 3))
		controlDo(t, w, "record", jobA, toldOf(3))
		if got := told(t, w, jobA); got != refusal {
			t.Fatalf("a call while epoch 3 lives, a told of it come first, was answered %q, want its refusal", got)
		}
		at(t, "epoch 3's ended after its told", controlDo(t, w, "record", jobA, endedOf(3, endWordsOf(3))), "", 0, "")
		controlDo(t, w, "record", jobA, holdOf(jobA, 4))
		controlDo(t, w, "record", jobA, toldOf(4))
		advance(w, 30_000)
		controlDo(t, w, "record", jobA, toldOf(5))
		controlDo(t, w, "record", jobA, endedOf(5, endWordsOf(5)))
		if got := told(t, w, jobA); got != "" {
			t.Errorf("the call after ends whose told came first, an ended, a lapse and an epoch never placed, "+
				"was answered %q, want it to go on", got)
		}
		for epoch := 7; epoch <= 11; epoch++ {
			controlDo(t, w, "record", jobA, toldOf(epoch))
		}
		controlDo(t, w, "record", jobA, endedOf(7, endWordsOf(7)))
		if got, want := told(t, w, jobA), closingAfter(endWordsOf(7)); got != want {
			t.Errorf("epoch 7's ended after its told and four newer was answered %q, want it told, %q: the box "+
				"keeps the newest control.untold told", got, want)
		}
		for _, bad := range []map[string]any{{"t": "told", "v": 1, "epoch": 0},
			{"t": "told", "v": 1, "epoch": 6, "words": endWordsOf(6)}} {
			if seen := controlDo(t, w, "record", jobA, bad); string(seen.Answered) != `"bad_told"` {
				t.Errorf("the told %v was answered %s, want bad_told, which ends the relay's connection", bad,
					seen.Answered)
			}
		}
	})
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
// sentence of the engine's, the closing words, those the tabs are told in or
// a person's, so what the model is told of the ends is config.json's words
// and the ended records' alone: with words.closing another sentence, the
// model is told an ended's words byte for byte and that sentence after them,
// and with words.tabs, opened, closed and more others, a hold's tabs in
// those; and the box keeps as many untold ends as control.untold says, the
// newest. On the probe's clock on each Node.
//
// Mutations, each red: the closing words a literal in ends.mjs; the untold
// ends bounded by a literal of their own; the tabs' words literals.
func TestTheBoxShowsOnlyTheEnginesWords(t *testing.T) {
	t.Parallel()
	for _, f := range boxhelper.Files() {
		for _, words := range []string{browser.ClosingWords, browser.SnapshotWords, browser.NotRunWords,
			browser.TabsWords, strings.TrimPrefix(browser.MoreWords, "And %d"), "had your browser",
			"lost touch with it"} {
			if bytes.Contains(f.Body, []byte(words)) {
				t.Errorf("%s holds the engine's words %q, which config.json and the records carry", f.Name, words)
			}
		}
	}
	const closing = "A sentence of this case's, which only config.json says."
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"words": map[string]any{"closing": closing, "tabs": "Pages:", "opened": "New",
				"closed": "Gone", "more": "Plus %d."}, "control": map[string]any{"untold": 2}}}).Probe(t)
		controlDo(t, p, "new")
		for epoch := 1; epoch <= 3; epoch++ {
			controlDo(t, p, "record", jobA, endedOf(epoch, endWordsOf(epoch)))
		}
		want := endWordsOf(2) + "\n\n" + endWordsOf(3) + "\n\n" + closing
		if got := told(t, p, jobA); got != want {
			t.Errorf("three ends under control.untold 2 and a closing of the case's were told %q, want %q", got, want)
		}
		controlDo(t, p, "record", jobA, holdOf(jobA, 4))
		controlDo(t, p, "page", "opened", pageOf("t2", "Two", "https://two.example/"))
		controlDo(t, p, "page", "closed", pageOf("t2", "Two", "https://two.example/"))
		controlDo(t, p, "record", jobA, released)
		tab := pageFenced("Two (https://two.example)")
		want = lost + "\n\nPages:\n- New: " + tab + "\n- Gone: " + tab + "\n\n" + closing
		if got := toldUnder(t, p, jobA, boundary); got != want {
			t.Errorf("a hold's tabs under words of the case's were told %q, want %q", got, want)
		}
	})
}
