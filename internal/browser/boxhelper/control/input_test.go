package control_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// boot is the boot of the probe's stand-in page, and every frame its batches
// name.
const boot = "0123456789abcdef"

// outcome is a batch's answer as the box sends it on relay.sock.
type outcome struct {
	T        string                `json:"t"`
	V        int                   `json:"v"`
	Epoch    int64                 `json:"epoch"`
	Seq      int64                 `json:"seq"`
	Result   string                `json:"result"`
	Applied  int                   `json:"applied"`
	Index    *int                  `json:"index"`
	Reason   browser.RefusalReason `json:"reason"`
	Expected int64                 `json:"expected"`
}

// inputAnswer is the probe's answer about its input: each record sent, each
// call made on the stand-in page, each entry logged, and its clock.
type inputAnswer struct {
	Sent []struct {
		Header outcome `json:"header"`
		At     int64   `json:"at"`
	} `json:"sent"`
	Applied []struct {
		Kind string `json:"kind"`
		Args []any  `json:"args"`
	} `json:"applied"`
	Logged []map[string]any `json:"logged"`
	Now    int64            `json:"now"`
}

// inputProbe is the probe's input, as a case drives it.
type inputProbe struct {
	t     *testing.T
	probe *boxhelpertest.Probe
	last  inputAnswer
}

// inputOn is the probe's input on a box of env, its bounds config.json's
// control with over in place, and a held hold of job A's epoch 1.
func inputOn(t *testing.T, env boxhelpertest.Env, over map[string]any) *inputProbe {
	t.Helper()
	p := &inputProbe{t: t, probe: boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)}
	p.do("new", over)
	p.do("held", jobA, 1, browser.HoldHeld)
	return p
}

func (p *inputProbe) do(call string, args ...any) inputAnswer {
	p.t.Helper()
	if args == nil {
		args = []any{}
	}
	var a inputAnswer
	p.probe.Do(map[string]any{"op": "input", "call": call, "args": args}, &a)
	p.last = a
	return a
}

// send hands the input epoch 1's batch seq of events, made on frames of the
// stand-in's boot.
func (p *inputProbe) send(seq int64, events ...browser.Event) inputAnswer {
	p.t.Helper()
	return p.do("batch", jobA, batchOf(1, seq, boot, events...))
}

// batchOf is the record a relay hands on for epoch's batch seq.
func batchOf(epoch, seq int64, boot string, events ...browser.Event) map[string]any {
	return map[string]any{"t": "batch", "v": 1, "epoch": epoch, "seq": seq, "boot": boot, "events": events}
}

// moveTo is a mouse move to x, 10 on the stand-in's first frame.
func moveTo(x float64) browser.Event {
	y := 10.0
	return browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseMove), X: &x, Y: &y,
		Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
}

// leftPress is a left press at 5, 5 on the stand-in's first frame.
func leftPress() browser.Event {
	x, y := 5.0, 5.0
	return browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
		Button: browser.ButtonLeft, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
}

// answers is every outcome the input sent of seq.
func (a inputAnswer) answers(seq int64) []outcome {
	var out []outcome
	for _, s := range a.Sent {
		if s.Header.Seq == seq {
			out = append(out, s.Header)
		}
	}
	return out
}

// moves is the x of each move the input made on the stand-in page, in order.
func (a inputAnswer) moves() []float64 {
	var out []float64
	for _, c := range a.Applied {
		if c.Kind == "move" {
			x, _ := c.Args[0].(float64)
			out = append(out, x)
		}
	}
	return out
}

// calls is the kind of each call the input made on the stand-in page, from
// the from-th on.
func (a inputAnswer) calls(from int) []string {
	var out []string
	for _, c := range a.Applied[from:] {
		out = append(out, c.Kind)
	}
	return out
}

// notHeld fails t unless the input's last answer of seq refused it not_held
// at index, the events before it applied, and its calls from the from-th on
// were calls.
func (p *inputProbe) notHeld(what string, seq int64, index, from int, calls ...string) {
	p.t.Helper()
	got := p.last.answers(seq)
	if len(got) != 1 || got[0].Reason != browser.RefusedNotHeld || got[0].Index == nil || *got[0].Index != index ||
		got[0].Applied != index {
		p.t.Errorf("%s: batch %d was answered %+v, want not_held at %d", what, seq, got, index)
	}
	if made := p.last.calls(from); !slices.Equal(made, calls) {
		p.t.Errorf("%s: the page was called %q, want %q", what, made, calls)
	}
}

// applied fails t unless the input's last answer of seq applied its events,
// and no answer of seq before it did.
func (p *inputProbe) applied(what string, seq int64, events int) {
	p.t.Helper()
	got := p.last.answers(seq)
	n := 0
	for _, o := range got {
		if o.Result == "applied" {
			n++
		}
	}
	if last := len(got) - 1; n != 1 || last < 0 || got[last].Result != "applied" || got[last].Applied != events ||
		got[last].Epoch != 1 {
		p.t.Fatalf("%s: batch %d was answered %+v, want it applied once, with %d events, as its last answer", what,
			seq, got, events)
	}
}

// BATCHES APPLY IN ORDER, ONCE EACH: a batch after one missing waits for it
// and then applies in its turn; one whose missing batch never comes is
// answered out_of_order naming the seq expected once control.gap_ms, the
// input budget, has passed, and what was pressed is let go; a repeat of a
// batch applied is answered from the record, and of one being applied by its
// outcome once it comes, neither applied again; a batch older than the last
// MaxOutcomeRecords is out_of_order; and a batch made against another boot is
// refused at its first event and takes its place. On the probe's clock, over
// a stand-in page, on each Node.
//
// Mutations, each red: apply a batch as it arrives; apply a repeat again; keep
// every answer.
func TestBatchesApplyInOrderOnceEach(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		if a := p.send(2, moveTo(2)); len(a.Applied) != 0 || len(a.Sent) != 0 {
			t.Fatalf("batch 2 was applied or answered before batch 1 came: %+v", a)
		}
		p.send(1, moveTo(1))
		if got := p.last.moves(); !slices.Equal(got, []float64{1, 2}) {
			t.Fatalf("batches 2 then 1 moved the mouse to %v, want 1 then 2", got)
		}
		p.applied("the batch that came first", 1, 1)
		first := p.last.answers(1)[0]
		p.applied("the batch that waited", 2, 1)

		x, y := 5.0, 5.0
		p.send(3, browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
			Button: browser.ButtonLeft, Frame: &browser.FrameRef{Boot: boot, Seq: 1}})
		start := p.last.Now
		p.send(5, moveTo(5))
		gap := int(browser.InputBudget / time.Millisecond)
		if a := p.do("advance", gap-1); len(a.answers(5)) != 0 {
			t.Fatalf("batch 5 was answered %d ms after it came, before the gap's %d ms", a.Now-start, gap)
		}
		p.do("advance", 1)
		gapped := p.last.answers(5)
		if len(gapped) != 1 || gapped[0].Result != "out_of_order" || gapped[0].Expected != 4 {
			t.Fatalf("batch 5, waiting %d ms for batch 4, was answered %+v, want out_of_order expecting 4", gap,
				gapped)
		}
		if last := p.last.Applied[len(p.last.Applied)-1]; last.Kind != "up" {
			t.Errorf("the gap's timeout left the left button pressed: the last call was %s", last.Kind)
		}

		calls := len(p.last.Applied)
		p.send(1, moveTo(1))
		if got := p.last.answers(1); len(got) != 2 || got[1] != first || len(p.last.Applied) != calls {
			t.Errorf("a repeat of batch 1 was answered %+v and made %d calls, want its first answer again and "+
				"none", got, len(p.last.Applied)-calls)
		}
		p.send(4, moveTo(4))
		p.send(5, moveTo(5))
		p.applied("batch 5 again, once batch 4 came", 5, 1)

		p.do("stall", true)
		p.send(6, moveTo(6))
		p.send(6, moveTo(6))
		if got := p.last.answers(6); len(got) != 0 {
			t.Fatalf("batch 6 was answered %+v while it applied", got)
		}
		p.do("stall", false)
		p.do("apply_done")
		p.applied("batch 6, its repeat joining it", 6, 1)
		if got := p.last.moves(); slices.Index(got, 6) != len(got)-1 {
			t.Errorf("batch 6, sent again while it applied, moved the mouse to %v, want once", got)
		}

		for seq := int64(7); seq < 7+browser.MaxOutcomeRecords; seq++ {
			p.send(seq, moveTo(float64(seq)))
		}
		next := 7 + int64(browser.MaxOutcomeRecords)
		p.send(6, moveTo(6))
		if got := p.last.answers(6); len(got) != 2 || got[1].Result != "out_of_order" || got[1].Expected != next {
			t.Errorf("batch 6, %d batches on, was answered %+v, want out_of_order expecting %d",
				browser.MaxOutcomeRecords, got, next)
		}
		p.send(7, moveTo(7))
		if got := p.last.answers(7); len(got) != 2 || got[1] != got[0] {
			t.Errorf("batch 7, among the last %d, was answered %+v, want its record", browser.MaxOutcomeRecords, got)
		}

		calls = len(p.last.Applied)
		p.do("batch", jobA, batchOf(1, next, "fedcba9876543210", moveTo(1)))
		got := p.last.answers(next)
		if len(got) != 1 || got[0].Reason != browser.RefusedBootChanged || got[0].Index == nil || *got[0].Index != 0 ||
			len(p.last.Applied) != calls {
			t.Fatalf("a batch of another boot was answered %+v with %d calls, want boot_changed at 0 and none",
				got, len(p.last.Applied)-calls)
		}
		p.send(next+1, moveTo(1))
		p.applied("the batch after another boot's", next+1, 1)
	})
}

// A REPEAT OF A BATCH HELD FOR A GAP JOINS IT: a batch sent again while it
// waits for one missing before it is never queued twice, so once the missing
// batch comes it applies once and is answered once, and no gap timer of the
// repeat answers it out_of_order later. On the probe's clock, on each Node.
//
// Mutation: queue the repeat as a batch of its own.
func TestARepeatOfABatchHeldForAGapJoinsIt(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.send(2, moveTo(2))
		p.send(2, moveTo(2))
		p.send(1, moveTo(1))
		p.do("advance", 2*int(browser.InputBudget/time.Millisecond))
		if got := p.last.moves(); !slices.Equal(got, []float64{1, 2}) {
			t.Errorf("batch 2, sent twice before batch 1, moved the mouse to %v, want 1 then 2 once", got)
		}
		p.applied("batch 2, its repeat joining it", 2, 1)
	})
}

// A RETRY OF AN APPLIED BATCH IS TOLD IT APPLIED: a batch answered while its
// hold was held is answered from the record when sent again after the hold
// ended, as its hub's retry asks, while a batch new to the box is not_held.
// On the probe's clock, on each Node.
//
// Mutation: check the hold before the record.
func TestARetryOfAnAppliedBatchIsToldItApplied(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.send(1, moveTo(1))
		p.do("held")
		p.send(1, moveTo(1))
		if got := p.last.answers(1); len(got) != 2 || got[1].Result != "applied" || got[1].Applied != 1 {
			t.Errorf("batch 1, sent again once its hold ended, was answered %+v, want applied from its record", got)
		}
		p.send(2, moveTo(2))
		if got := p.last.answers(2); len(got) != 1 || got[0].Reason != browser.RefusedNotHeld {
			t.Errorf("batch 2, new once the hold ended, was answered %+v, want not_held", got)
		}
		if got := p.last.moves(); len(got) != 1 {
			t.Errorf("the batches moved the mouse to %v, want batch 1's move alone", got)
		}
	})
}

// EACH EVENT APPLIES ONLY WHILE ITS EPOCH'S HOLD HOLDS: a batch is not_held
// at its first event under a hold of another epoch or one still arming; a
// hold that ends between two of its events leaves the first applied and the
// second not_held; and an event under way as its hold ends, as when a relay
// hands on a batch and the end together, makes no call after the end let go
// of the Shift it pressed, nor a tab event whose release was under way puts
// its tab in view, nor a press whose popup read was under way offers it, the
// read's frame session let go as it comes: each not_held where it stopped.
// On the probe's clock, over a stand-in page, on each Node.
//
// Mutations, each red: check the hold once a batch; check its job alone; make
// a call without checking it; keep a read's frame session past its hold.
func TestEachEventAppliesOnlyWhileItsEpochsHoldHolds(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("held", jobA, 2, browser.HoldHeld)
		p.send(1, moveTo(1))
		p.notHeld("a batch under a later epoch's hold", 1, 0, 0)
		p.do("held", jobA, 1, browser.HoldArming)
		p.send(2, moveTo(2))
		p.notHeld("a batch under its epoch's hold still arming", 2, 0, 0)

		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("stall", []string{"move"})
		p.send(3, moveTo(3), moveTo(4))
		p.do("held")
		p.do("stall", false)
		p.do("apply_done")
		p.notHeld("a batch whose hold ended between its events", 3, 1, 0, "move")

		p.do("held", jobA, 1, browser.HoldHeld)
		from := len(p.do("stall", []string{"key_down"}).Applied)
		x, y := 5.0, 5.0
		p.send(4, browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
			Button: browser.ButtonRight, Modifiers: []browser.Modifier{browser.ModifierShift},
			Frame: &browser.FrameRef{Boot: boot, Seq: 1}})
		p.do("held")
		p.do("stall", false)
		p.do("apply_done")
		p.notHeld("a press under way as its hold ended", 4, 0, from, "key_down", "key_up")

		p.do("held", jobA, 1, browser.HoldHeld)
		p.send(5, browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
			Button: browser.ButtonRight, Frame: &browser.FrameRef{Boot: boot, Seq: 1}})
		from = len(p.do("stall", []string{"up"}).Applied)
		p.send(6, browser.Event{Kind: browser.EventTab, Tab: "t1"})
		p.do("held")
		p.do("stall", false)
		p.do("apply_done")
		p.notHeld("a tab event whose release was under way as its hold ended", 6, 0, from, "up")

		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("view", map[string]any{"framed": true})
		from = len(p.do("stall", []string{"read"}).Applied)
		p.send(7, leftPress())
		p.do("held")
		p.do("apply_done")
		p.notHeld("a press whose popup read ran as its hold ended", 7, 0, from, "read", "detach")
	})
}

// A RELAUNCH FORGETS WHAT WAS PRESSED: a browser launched in place of another
// holds nothing a person pressed, so a release after a relaunch makes no call
// on the page, where one before it lets go of the button pressed. Over a
// stand-in page, on each Node.
//
// Mutation: keep what was pressed across a relaunch.
func TestARelaunchForgetsWhatWasPressed(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		x, y := 5.0, 5.0
		down := browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
			Button: browser.ButtonRight, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
		release := browser.Event{Kind: browser.EventRelease}
		if got := p.send(1, down, release).calls(0); !slices.Equal(got, []string{"move", "down", "up"}) {
			t.Fatalf("a press and a release called the page %q, want the press let go", got)
		}
		p.send(2, down)
		from := len(p.do("launched").Applied)
		p.send(3, release)
		p.applied("the release after a relaunch", 3, 1)
		if got := p.last.calls(from); len(got) != 0 {
			t.Errorf("the release after a relaunch called the page %q, want nothing of the old browser's", got)
		}
	})
}

// A HUNG CALL IS ANSWERED AND LATER BATCHES GO ON: a call on the page that
// never returns is answered page_unresponsive at its event once
// control.event_ms has passed, and the next batch applies; a press whose
// popup select's read runs past that bound is answered alike, nothing
// offered, and the frame session the read opened is let go once it comes.
// On the probe's clock, its bound set here, on each Node.
//
// Mutations, each red: wait for a call without bound; keep a late read's
// frame session.
func TestAHungCallIsAnsweredAndLaterBatchesGoOn(t *testing.T) {
	const eventMS = 3_000
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, map[string]any{"event_ms": eventMS})
		p.do("stall", true)
		p.send(1, moveTo(1), moveTo(2))
		if a := p.do("advance", eventMS-1); len(a.answers(1)) != 0 {
			t.Fatalf("the hung batch was answered %+v before control.event_ms", a.answers(1))
		}
		p.do("advance", 1)
		got := p.last.answers(1)
		if len(got) != 1 || got[0].Reason != browser.RefusedPageUnresponsive || got[0].Index == nil ||
			*got[0].Index != 0 || got[0].Applied != 0 {
			t.Fatalf("the hung batch was answered %+v, want page_unresponsive at its first event", got)
		}
		p.do("stall", false)
		p.send(2, moveTo(3))
		p.applied("the batch after the hung one", 2, 1)

		p.do("view", map[string]any{"framed": true})
		from := len(p.do("stall", []string{"read"}).Applied)
		p.send(3, leftPress())
		p.do("advance", eventMS)
		p.do("apply_done")
		if got := p.last.answers(3); len(got) != 1 || got[0].Reason != browser.RefusedPageUnresponsive {
			t.Errorf("a press whose popup read hung was answered %+v, want page_unresponsive", got)
		}
		if got := p.last.calls(from); !slices.Equal(got, []string{"read", "detach"}) {
			t.Errorf("a popup read past its bound called the page %q, want its frame's session let go as it came", got)
		}
	})
}

// AN EVENT ITS PAGE CANNOT TAKE IS REFUSED WITH WHY: a batch is answered at
// the event refused, those before it applied and none after, where no page is
// in view or the page in view closed (no_tab) or crashed (page_crashed), a
// point was mapped on a frame of a tab no longer in view (tab_changed) or
// lies past the viewport of a frame drawn at page scale 2 (out_of_view), the
// last pixel inside it taking a point rounded past it, a dialog is open on
// the page a point or a choice is made on (dialog_open), or a navigation did
// not commit within control.event_ms (nav_failed). On the probe's clock, over
// a stand-in page, on each Node.
//
// Mutations, each red: skip the frame's tab check; ignore page_scale; skip
// either dialog check; wait for a navigation without bound.
func TestAnEventItsPageCannotTakeIsRefusedWithWhy(t *testing.T) {
	const eventMS = 3_000
	reload := browser.Event{Kind: browser.EventNav, Action: string(browser.NavReload)}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, map[string]any{"event_ms": eventMS})
		refused := func(what string, seq int64, index int, why browser.RefusalReason, calls ...string) {
			t.Helper()
			got := p.last.answers(seq)
			if len(got) != 1 || got[0].Reason != why || got[0].Index == nil || *got[0].Index != index ||
				got[0].Applied != index {
				t.Errorf("%s: batch %d was answered %+v, want %s at %d", what, seq, got, why, index)
			}
			var made []string
			for _, c := range p.last.Applied {
				made = append(made, c.Kind)
			}
			if !slices.Equal(made, calls) {
				t.Errorf("%s: the page was called %q, want %q", what, made, calls)
			}
		}
		for _, tc := range []struct {
			what   string
			view   map[string]any
			frame  map[string]any
			dialog bool
			events []browser.Event
			index  int
			why    browser.RefusalReason
			calls  []string
			moves  []float64
		}{
			{what: "no page in view", events: []browser.Event{moveTo(1)}, why: browser.RefusedNoTab},
			{what: "the page in view closed", view: map[string]any{"closed": true},
				events: []browser.Event{moveTo(1)}, why: browser.RefusedNoTab},
			{what: "the page in view crashed", view: map[string]any{"crashed": true},
				events: []browser.Event{reload}, why: browser.RefusedPageCrashed},
			{what: "a frame of a tab no longer in view", view: map[string]any{"id": "t2"},
				events: []browser.Event{moveTo(1)}, why: browser.RefusedTabChanged},
			{what: "a point past a zoomed frame's viewport", view: map[string]any{},
				frame: map[string]any{"page_scale": 2}, events: []browser.Event{moveTo(639.6), moveTo(640)},
				index: 1, why: browser.RefusedOutOfView, calls: []string{"move"}, moves: []float64{639}},
			{what: "a dialog open on the page", view: map[string]any{}, dialog: true,
				events: []browser.Event{reload, moveTo(1)}, index: 1, why: browser.RefusedDialogOpen,
				calls: []string{"reload"}},
			{what: "a dialog open on the page of the select chosen", view: map[string]any{}, dialog: true,
				events: []browser.Event{chosen("s1", "b")}, why: browser.RefusedDialogOpen},
		} {
			p.do("new", map[string]any{"event_ms": eventMS})
			p.do("held", jobA, 1, browser.HoldHeld)
			p.do("view", tc.view)
			p.do("frame", tc.frame)
			p.do("dialog", tc.dialog)
			p.send(1, tc.events...)
			refused(tc.what, 1, tc.index, tc.why, tc.calls...)
			if got := p.last.moves(); tc.moves != nil && !slices.Equal(got, tc.moves) {
				t.Errorf("%s: the mouse moved to %v, want %v", tc.what, got, tc.moves)
			}
		}

		p.do("new", map[string]any{"event_ms": eventMS})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("stall", []string{"reload"})
		p.send(1, moveTo(1), reload, moveTo(2))
		if a := p.do("advance", eventMS-1); len(a.answers(1)) != 0 {
			t.Fatalf("the navigation that never commits was answered %+v before control.event_ms", a.answers(1))
		}
		p.do("advance", 1)
		refused("a navigation that never commits", 1, 1, browser.RefusedNavFailed, "move", "reload")
	})
}

// A BATCH THIS BUILD CANNOT READ IS REFUSED WHOLE: a batch holding an event
// of a kind this build does not read, one whose kind is a list naming a kind,
// an event with a member its kind does not declare, or a key a batch does not
// declare, is answered undeclared at index 0 with nothing applied, not even
// the events before it this build reads, and takes its place, so the next
// batch applies. On each Node.
//
// Mutation: apply the events it reads.
func TestABatchThisBuildCannotReadIsRefusedWhole(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		later := moveTo(1)
		later.Kind = "key"
		member := map[string]any{"kind": "mouse", "action": "move", "x": 1, "y": 1,
			"frame": map[string]any{"boot": boot, "seq": 1}, "text": "later"}
		listed := map[string]any{"kind": []string{"release"}}
		key := batchOf(1, 4, boot, moveTo(4))
		key["later"] = 1
		for i, b := range []map[string]any{
			batchOf(1, 1, boot, moveTo(1), later),
			{"t": "batch", "v": 1, "epoch": 1, "seq": 2, "boot": boot, "events": []any{moveTo(2), member}},
			{"t": "batch", "v": 1, "epoch": 1, "seq": 3, "boot": boot, "events": []any{moveTo(3), listed}},
			key,
		} {
			seq := int64(i + 1)
			p.do("batch", jobA, b)
			got := p.last.answers(seq)
			if len(got) != 1 || got[0].Reason != browser.RefusedUndeclared || got[0].Index == nil ||
				*got[0].Index != 0 || got[0].Applied != 0 {
				t.Errorf("batch %d was answered %+v, want undeclared at 0", seq, got)
			}
		}
		if got := p.last.moves(); len(got) != 0 {
			t.Errorf("the batches this build cannot read moved the mouse to %v, want nowhere", got)
		}
		p.send(5, moveTo(5))
		p.applied("the batch after them", 5, 1)
	})
}

// A BATCH PAST ANY BOUND IS REFUSED WHOLE: a batch at each bound of
// config.json's control and frames, the engine's, is read, and one a step
// past it is answered undeclared at index 0, nothing applied: the events a
// batch carries (MaxBatchEvents), a press's clicks (MaxClicks), a wheel's
// delta (MaxWheelDelta), a chosen value's bytes (MaxOptionValueBytes), a
// point's x and y (MaxDeviceSize), and a modifier named once. On each Node.
//
// Mutation: read past any one of them.
func TestABatchPastAnyBoundIsRefusedWhole(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		at := func(v float64) *float64 { return &v }
		frame := &browser.FrameRef{Boot: boot, Seq: 1}
		press := func(clicks int, mods ...browser.Modifier) []browser.Event {
			return []browser.Event{{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: at(1), Y: at(1),
				Button: browser.ButtonRight, Clicks: clicks, Modifiers: mods, Frame: frame}}
		}
		wheel := func(d float64) []browser.Event {
			return []browser.Event{{Kind: browser.EventWheel, X: at(1), Y: at(1), DX: at(d), DY: at(0), Frame: frame}}
		}
		point := func(x, y float64) []browser.Event {
			return []browser.Event{{Kind: browser.EventMouse, Action: string(browser.MouseMove), X: at(x), Y: at(y),
				Frame: frame}}
		}
		chosen := func(bytes int) []browser.Event {
			return []browser.Event{{Kind: browser.EventSelect, Select: "s1", Value: strings.Repeat("v", bytes)}}
		}
		moves := func(n int) []browser.Event { return slices.Repeat([]browser.Event{moveTo(1)}, n) }
		most := float64(browser.MaxDeviceSize)
		seq := int64(0)
		for _, tc := range []struct {
			what   string
			within []browser.Event
			past   [][]browser.Event
		}{
			{"the events a batch carries", moves(browser.MaxBatchEvents), [][]browser.Event{moves(browser.MaxBatchEvents + 1)}},
			{"a press's clicks", press(browser.MaxClicks), [][]browser.Event{press(browser.MaxClicks + 1)}},
			{"a wheel's delta", wheel(browser.MaxWheelDelta), [][]browser.Event{wheel(browser.MaxWheelDelta + 1)}},
			{"a chosen value's bytes", chosen(browser.MaxOptionValueBytes),
				[][]browser.Event{chosen(browser.MaxOptionValueBytes + 1)}},
			{"a point", point(most, most), [][]browser.Event{point(most+1, 0), point(0, most+1)}},
			{"a modifier", press(1, browser.ModifierShift),
				[][]browser.Event{press(1, browser.ModifierShift, browser.ModifierShift)}},
		} {
			seq++
			if got := p.send(seq, tc.within...).answers(seq); len(got) != 1 || got[0].Reason == browser.RefusedUndeclared {
				t.Errorf("%s at its bound: batch %d was answered %+v, want it read", tc.what, seq, got)
			}
			for _, events := range tc.past {
				seq++
				calls := len(p.last.Applied)
				got := p.send(seq, events...).answers(seq)
				if len(got) != 1 || got[0].Reason != browser.RefusedUndeclared || got[0].Index == nil ||
					*got[0].Index != 0 || len(p.last.Applied) != calls {
					t.Errorf("%s past its bound: batch %d was answered %+v, want undeclared at 0", tc.what, seq, got)
				}
			}
		}
	})
}

// THE BOX READS EVERY EVENT KIND AND VALUE THE ENGINE LISTS: input.mjs's kinds
// and closed lists are internal/browser's, so a batch the hub takes is one
// the box reads, and one the box reads the hub takes. On each Node.
//
// Mutation: drop a button from input.mjs's list.
func TestTheBoxReadsEveryEventKindAndValueTheEngineLists(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		var got struct {
			Kinds         []string `json:"kinds"`
			MouseActions  []string `json:"mouse_actions"`
			Buttons       []string `json:"buttons"`
			Modifiers     []string `json:"modifiers"`
			NavActions    []string `json:"nav_actions"`
			DialogActions []string `json:"dialog_actions"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(map[string]any{"op": "input_lists"}, &got)
		for name, l := range map[string]struct{ box, engine []string }{
			"kinds":          {got.Kinds, sorted(browser.EventKinds())},
			"mouse_actions":  {got.MouseActions, sorted(browser.MouseActions())},
			"buttons":        {got.Buttons, sorted(browser.MouseButtons())},
			"modifiers":      {got.Modifiers, sorted(browser.Modifiers())},
			"nav_actions":    {got.NavActions, sorted(browser.NavActions())},
			"dialog_actions": {got.DialogActions, sorted(browser.DialogActions())},
		} {
			if !slices.Equal(slices.Sorted(slices.Values(l.box)), l.engine) {
				t.Errorf("the box reads %s %q, and the engine lists %q", name, l.box, l.engine)
			}
		}
	})
}

// sorted is list's values as strings, in order.
func sorted[S ~string](list []S) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	slices.Sort(out)
	return out
}
