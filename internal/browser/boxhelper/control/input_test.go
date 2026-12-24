package control_test

import (
	"encoding/json"
	"maps"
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
	T         string                `json:"t"`
	V         int                   `json:"v"`
	Epoch     int64                 `json:"epoch"`
	Seq       int64                 `json:"seq"`
	Result    string                `json:"result"`
	Applied   int                   `json:"applied"`
	Index     *int                  `json:"index"`
	Reason    browser.RefusalReason `json:"reason"`
	Field     string                `json:"field"`
	Typed     int                   `json:"typed"`
	Copied    string                `json:"copied"`
	CopiedCut bool                  `json:"copied_cut"`
	Expected  int64                 `json:"expected"`
}

// inputAnswer is the probe's answer about its input: what its call answered,
// each record sent, each call made on the stand-in page, each batch it told
// the screen drew, each event's word to the prompts that it touched the page,
// true where it closes a popup, each entry logged, what it told the guard, and
// its clock.
type inputAnswer struct {
	Answered string `json:"answered"`
	Sent     []struct {
		Header outcome `json:"header"`
		At     int64   `json:"at"`
	} `json:"sent"`
	Applied []struct {
		Kind string `json:"kind"`
		Args []any  `json:"args"`
	} `json:"applied"`
	Drew []struct {
		Epoch        int64 `json:"epoch"`
		Seq          int64 `json:"seq"`
		DispatchedMS int64 `json:"dispatched_ms"`
		AppliedMS    int64 `json:"applied_ms"`
	} `json:"drew"`
	Touched []bool           `json:"touched"`
	Logged  []map[string]any `json:"logged"`
	Told    []string         `json:"told"`
	Now     int64            `json:"now"`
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

// batchOf is the record a relay hands on for epoch's batch seq, stamped as
// handed over now.
func batchOf(epoch, seq int64, boot string, events ...browser.Event) map[string]any {
	return map[string]any{"t": "batch", "v": 1, "epoch": epoch, "seq": seq, "boot": boot, "events": events,
		"dispatched_ms": time.Now().UnixMilli()}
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

// shifted is a mouse event of action at x, 10 on the stand-in's first frame
// with Shift held through it, a press of the left button.
func shifted(action browser.MouseAction, x float64) browser.Event {
	y := 10.0
	e := browser.Event{Kind: browser.EventMouse, Action: string(action), X: &x, Y: &y,
		Modifiers: []browser.Modifier{browser.ModifierShift}, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
	if action == browser.MouseDown {
		e.Button = browser.ButtonLeft
	}
	return e
}

// unshiftedMoves fails t where a move the input made on the stand-in page from
// the from-th call on went with Shift up, as its keyboard calls from there
// leave it, Shift down at from: each of those moves' events holds Shift.
func (p *inputProbe) unshiftedMoves(what string, from int) {
	p.t.Helper()
	shift := true
	var trace []string
	for _, c := range p.last.Applied[from:] {
		key, _ := firstString(c.Args)
		trace = append(trace, c.Kind+" "+key)
		switch {
		case c.Kind == "key_down" && key == "Shift":
			shift = true
		case c.Kind == "key_up" && key == "Shift":
			shift = false
		case c.Kind == "move" && !shift:
			p.t.Errorf("%s: a move went with Shift up, though its event holds Shift: the calls were %q", what, trace)
			return
		}
	}
	if !shift {
		p.t.Errorf("%s: Shift ended up, though the last event holds it: the calls were %q", what, trace)
	}
}

// firstString is args' first, where it is a string.
func firstString(args []any) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	s, ok := args[0].(string)
	return s, ok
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

// count is how many calls of kind the input made on the stand-in page, the
// guard's checks among them.
func (a inputAnswer) count(kind string) int {
	n := 0
	for _, c := range a.Applied {
		if c.Kind == kind {
			n++
		}
	}
	return n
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

// A BATCH THAT DREW TELLS THE SCREEN WHEN IT APPLIED: a batch whose applied
// events hold one that draws tells the screen its epoch, seq, the relay's
// handover instant and the instant its last event finished, though a later
// event was refused, and so does a release that lets go of a press, which the
// browser answers as any release; one of copy, confirm_field and a release
// with nothing pressed alone, one refused at its first event, and one whose
// only event that draws was refused tell it nothing. On the probe's clock,
// over a stand-in page, on each Node.
//
// Mutations, each red: tell the screen of every batch; stamp a batch applied
// as it arrived; read every release as drawing nothing, or as drawing.
func TestABatchThatDrewTellsTheScreenWhenItApplied(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("stall", []string{"move"})
		b := batchOf(1, 1, boot, moveTo(1), copied)
		p.do("batch", jobA, b)
		p.do("advance", 30)
		a := p.do("apply_done")
		if len(a.Drew) != 1 || a.Drew[0].Epoch != 1 || a.Drew[0].Seq != 1 ||
			a.Drew[0].DispatchedMS != b["dispatched_ms"].(int64) || a.Drew[0].AppliedMS != a.Now {
			t.Fatalf("a move, then a copy of nothing selected, done 30 ms after they came, told the screen %+v, "+
				"want batch 1/1 handed over at %d and applied at %d", a.Drew, b["dispatched_ms"], a.Now)
		}
		p.do("stall", false)
		p.do("found", safeField)
		p.send(2, copied, browser.Event{Kind: browser.EventRelease},
			browser.Event{Kind: browser.EventConfirmField, Field: "f1"})
		p.applied("a copy, a release and a word on a field", 2, 3)
		p.do("dialog", true)
		p.send(3, moveTo(2))
		p.do("dialog", false)
		p.send(4, copied, browser.Event{Kind: browser.EventTab, Tab: "t9"})
		if got := p.last.answers(4); len(got) != 1 || got[0].Applied != 1 || got[0].Reason != browser.RefusedNoTab {
			t.Fatalf("a copy then a tab of no page was answered %+v, want the copy applied and the tab refused", got)
		}
		if a := p.last; len(a.Drew) != 1 {
			t.Errorf("batches that drew nothing told the screen %+v, want only batch 1 told", a.Drew[1:])
		}
		x, y := 5.0, 5.0
		p.send(5, browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseDown), X: &x, Y: &y,
			Button: browser.ButtonRight, Frame: &browser.FrameRef{Boot: boot, Seq: 1}})
		p.send(6, browser.Event{Kind: browser.EventRelease})
		p.applied("a release of the button pressed", 6, 1)
		p.send(7, browser.Event{Kind: browser.EventRelease})
		p.applied("a release with nothing pressed", 7, 1)
		var told []int64
		for _, d := range p.last.Drew {
			told = append(told, d.Seq)
		}
		if !slices.Equal(told, []int64{1, 5, 6}) {
			t.Errorf("a press, its release and a release of nothing told the screen of batches %v, want 1, 5 and 6",
				told)
		}
	})
}

// A BATCH THAT ENDS UNDER A DIALOG TELLS THE SCREEN NOTHING: a click, applied,
// whose page opened a dialog on the page in view as it landed tells the screen
// nothing, the dialog being what it led to; and the batch answering the
// dialog, which closes it, tells the screen once it applied, though it began
// under it. On the probe's clock, over a stand-in page, on each Node.
//
// Mutations, each red: tell the screen of a batch whatever is open as it ends;
// ask whether a dialog is open as the batch begins.
func TestABatchThatEndsUnderADialogTellsTheScreenNothing(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		x, y := 5.0, 5.0
		click := browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick), X: &x, Y: &y,
			Button: browser.ButtonRight, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
		p.do("stall", []string{"up"})
		p.do("batch", jobA, batchOf(1, 1, boot, click))
		p.do("dialog", true)
		p.do("apply_done")
		p.applied("a click whose page opened a dialog", 1, 1)
		if len(p.last.Drew) != 0 {
			t.Errorf("a click whose page opened a dialog as it landed told the screen %+v, want nothing", p.last.Drew)
		}
		p.do("stall", false)
		p.send(2, browser.Event{Kind: browser.EventDialog, Dialog: "d1", Action: string(browser.DialogAccept)})
		p.applied("the dialog's answer", 2, 1)
		if d := p.last.Drew; len(d) != 1 || d[0].Seq != 2 || d[0].AppliedMS != p.last.Now {
			t.Errorf("the answer that closed the dialog told the screen %+v, want batch 2, applied at %d", d,
				p.last.Now)
		}
	})
}

// A SEQ NO NUMBER HOLDS EXACTLY IS ANSWERED NOWHERE: the box reads a batch's
// seq as a JavaScript number, so one of 2^53, past internal/browser's
// MaxBatchSeq, where two seqs read as one number, is bad_batch, ending the
// relay's connection, and one of 2^53 - 1 is taken. On the probe, on each
// Node.
//
// Mutation: read a seq as any integer.
func TestASeqNoNumberHoldsExactlyIsAnsweredNowhere(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		for _, tc := range []struct {
			seq  int64
			want string
		}{{browser.MaxBatchSeq, ""}, {browser.MaxBatchSeq + 1, "bad_batch"}} {
			if got := p.do("batch", jobA, batchOf(1, tc.seq, boot, moveTo(1))).Answered; got != tc.want {
				t.Errorf("a batch of seq %d was answered %q, want %q", tc.seq, got, tc.want)
			}
		}
	})
}

// A GAP TELLS THE SCREEN ONLY OF A BATCH APPLIED: a batch given up at its gap,
// and one waiting below it given up with it, never apply and tell the screen
// nothing; the gap's letting go of a press, in the missing batch's turn, is no
// batch and tells it nothing, though the page sees the press let go; the batch
// waiting at the seq after, admitted at the gap, tells it once it applied, the
// letting go done, with its own handover; and a release after finds nothing
// pressed and tells nothing. On the probe's clock, over a stand-in page, on
// each Node.
//
// Mutations, each red: tell the screen of the gap's letting go; tell it of a
// batch given up; play the batch after while the letting go is under way;
// keep on the box's account the press the gap let go.
func TestAGapTellsTheScreenOnlyOfABatchApplied(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		gap := int(browser.InputBudget / time.Millisecond)
		p.send(1, leftPress())
		p.send(4, moveTo(4))
		p.do("advance", gap/2)
		p.send(3, moveTo(3))
		after := batchOf(1, 5, boot, moveTo(5))
		p.do("batch", jobA, after)
		p.do("stall", []string{"up"})
		p.do("advance", gap-gap/2)
		for _, seq := range []int64{3, 4} {
			if got := p.last.answers(seq); len(got) != 1 || got[0].Result != "out_of_order" || got[0].Expected != 5 {
				t.Fatalf("batch %d, given up at batch 4's gap, was answered %+v, want out_of_order expecting 5", seq,
					got)
			}
		}
		p.do("advance", 30)
		p.do("stall", false)
		a := p.do("apply_done")
		p.applied("batch 5, admitted at batch 4's gap", 5, 1)
		var told []int64
		for _, d := range a.Drew {
			told = append(told, d.Seq)
		}
		if !slices.Equal(told, []int64{1, 5}) {
			t.Fatalf("a press, two batches given up at a gap, its letting go and the batch after told the screen "+
				"of batches %v, want 1 and 5 alone", told)
		}
		if d := a.Drew[1]; d.DispatchedMS != after["dispatched_ms"].(int64) || d.AppliedMS != a.Now {
			t.Errorf("batch 5 told the screen it was handed over at %d and applied at %d, want %d and %d, the "+
				"letting go done", d.DispatchedMS, d.AppliedMS, after["dispatched_ms"], a.Now)
		}
		p.send(6, browser.Event{Kind: browser.EventRelease})
		p.applied("a release once the gap let go", 6, 1)
		if got := p.last.Drew; len(got) != 2 {
			t.Errorf("a release once the gap let go of the press told the screen %+v, want nothing", got[2:])
		}
	})
}

// BATCHES APPLY IN ORDER, ONCE EACH: a batch after one missing waits for it and
// then applies in its turn; one whose missing batch never comes is answered
// out_of_order once control.gap_ms, the input budget, has passed, given up with
// the one it waited for, the next expected the seq after it, and what was
// pressed is let go; a repeat of a batch applied is answered from the record,
// and of one being applied by its outcome once it comes, neither applied again;
// a batch older than the last MaxOutcomeRecords is out_of_order; and a batch
// made against another boot is refused at its first event and takes its place.
// On the probe's clock, over a stand-in page, on each Node.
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
		if len(gapped) != 1 || gapped[0].Result != "out_of_order" || gapped[0].Expected != 6 {
			t.Fatalf("batch 5, waiting %d ms for batch 4, was answered %+v, want out_of_order expecting 6, the "+
				"seq after it", gap, gapped)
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
		calls = len(p.last.Applied)
		p.send(4, moveTo(4))
		p.send(5, moveTo(5))
		if four, five := p.last.answers(4), p.last.answers(5); len(four) != 1 || four[0].Expected != 6 ||
			len(five) != 2 || five[1].Expected != 6 || len(p.last.Applied) != calls {
			t.Errorf("batches 4 and 5, given up at 5's gap, were answered %+v and %+v and made %d calls, want "+
				"out_of_order expecting 6 and none", four, five, len(p.last.Applied)-calls)
		}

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

// A BATCH GIVEN UP AT A GAP NEVER APPLIES: a batch that waited control.gap_ms
// for one missing before it is answered out_of_order naming the seq after it,
// and it and every seq before it not yet in its turn are given up for good. A
// copy of it, sent before or after the batch numbered as the box expects, is
// out_of_order and applies nothing, as is the batch it waited for, come late; a
// batch waiting below it is answered with it, once; and one waiting at the seq
// after it takes its turn at once. So a seq names one batch for good. On the
// probe's clock, over a stand-in page, on each Node.
//
// Mutations, each red: leave the next where it was, so a seq given up comes
// again in its turn; answer a batch waiting below only at its own gap; leave
// the batch at the seq after it waiting.
func TestABatchGivenUpAtAGapNeverApplies(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		gap := int(browser.InputBudget / time.Millisecond)
		outOfOrder := func(what string, seq, expected int64, n int) {
			t.Helper()
			got := p.last.answers(seq)
			if len(got) != n || got[n-1].Result != "out_of_order" || got[n-1].Expected != expected {
				t.Fatalf("%s was answered %+v, want out_of_order expecting %d as answer %d", what, got, expected, n)
			}
		}
		p.send(1, moveTo(1))
		p.send(3, moveTo(3))
		p.do("advance", gap)
		outOfOrder("batch 3, its gap past", 3, 4, 1)
		p.send(3, moveTo(3))
		outOfOrder("a copy of batch 3 before batch 4", 3, 4, 2)
		p.send(4, moveTo(4))
		p.applied("batch 4, numbered past the seq given up", 4, 1)
		p.send(3, moveTo(3))
		outOfOrder("a copy of batch 3 after batch 4", 3, 5, 3)
		p.send(2, moveTo(2))
		outOfOrder("batch 2, come late", 2, 5, 1)

		p.send(8, moveTo(8))
		p.do("advance", gap/2)
		p.send(7, moveTo(7))
		p.send(9, moveTo(9))
		p.do("advance", gap-gap/2)
		outOfOrder("batch 8, its gap past", 8, 9, 1)
		outOfOrder("batch 7, waiting below batch 8", 7, 9, 1)
		p.applied("batch 9, waiting at the seq after batch 8", 9, 1)
		p.do("advance", gap)
		outOfOrder("batch 7, past its own gap", 7, 9, 1)
		if got := p.last.moves(); !slices.Equal(got, []float64{1, 4, 9}) {
			t.Errorf("the batches moved the mouse to %v, want 1, 4 and 9 alone", got)
		}
	})
}

// A GAP LETS GO ONLY OF WHAT ITS OWN HOLD PRESSED: a batch that waits out its
// gap after its hold ended lets go of nothing the next hold pressed meanwhile,
// whether its hold ended under it or the box's books started again under the
// next and a batch of the hold before came; under its own hold, a gap still
// lets go (TestBatchesApplyInOrderOnceEach). On the probe's clock, over a
// stand-in page, on each Node.
//
// Mutation: let go at every gap, whatever hold is held.
func TestAGapLetsGoOnlyOfWhatItsOwnHoldPressed(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		gap := int(browser.InputBudget / time.Millisecond)
		p.send(1, moveTo(1))
		p.send(3, moveTo(3))
		p.do("held", jobA, 2, browser.HoldHeld)
		p.do("batch", jobA, batchOf(2, 1, boot, leftPress()))
		pressed := len(p.last.Applied)
		if got := p.last.calls(0); !slices.Contains(got, "down") {
			t.Fatalf("hold 2's press made the calls %q, want a down", got)
		}
		p.do("advance", gap)
		if got := p.last.calls(pressed); slices.Contains(got, "up") {
			t.Errorf("hold 1's batch 3, its gap past once hold 1 ended, let go of hold 2's press: the calls after it "+
				"were %q", got)
		}

		p.do("new", nil)
		p.do("held", jobA, 2, browser.HoldHeld)
		p.do("batch", jobA, batchOf(1, 3, boot, moveTo(3)))
		p.do("batch", jobA, batchOf(2, 1, boot, leftPress()))
		pressed = len(p.last.Applied)
		p.do("advance", gap)
		if got := p.last.calls(pressed); slices.Contains(got, "up") {
			t.Errorf("a batch of hold 1, its gap past at books started again under hold 2, let go of hold 2's "+
				"press: the calls after it were %q", got)
		}
	})
}

// WHAT IS LET GO IS LET GO BEFORE THE NEXT BATCH PLAYS: a key the next batch
// presses again stays pressed, the page's account and the box's alike, after
// a gap admits the batch waiting past it while the gap's letting go is under
// way, and after a hold ends with its letting go under way as the next hold's
// first batch comes; and a gap that times out while a batch is applied lets
// go only once that batch is done, in the turn of the one it gave up. On the
// probe's clock, over a stand-in page, on each Node.
//
// Mutations, each red: let go as the gap times out; play a batch while a
// letting go is under way.
func TestWhatIsLetGoIsLetGoBeforeTheNextBatchPlays(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		gap := int(browser.InputBudget / time.Millisecond)
		p.send(1, shifted(browser.MouseDown, 5))
		p.send(3, shifted(browser.MouseMove, 30))
		p.send(4, shifted(browser.MouseMove, 40))
		from := len(p.last.Applied)
		p.do("stall", []string{"up"})
		p.do("advance", gap)
		p.do("stall", false)
		p.do("apply_done")
		p.send(5, shifted(browser.MouseMove, 50))
		p.applied("batch 5, after the gap's letting go", 5, 1)
		p.unshiftedMoves("batch 4, admitted at batch 3's gap, and batch 5", from)

		p.do("new", nil)
		p.do("held", jobA, 1, browser.HoldHeld)
		p.send(1, shifted(browser.MouseDown, 5))
		from = len(p.last.Applied)
		p.do("stall", []string{"up"})
		p.do("held", jobA, 2, browser.HoldHeld)
		p.do("batch", jobA, batchOf(2, 1, boot, shifted(browser.MouseMove, 30)))
		p.do("stall", false)
		p.do("apply_done")
		if got := p.last.answers(1); len(got) != 2 || got[1].Epoch != 2 || got[1].Result != "applied" {
			t.Fatalf("hold 2's first batch was answered %+v, want applied", got)
		}
		p.unshiftedMoves("hold 2's first batch, come as hold 1's end let go", from)

		p.do("new", nil)
		p.do("held", jobA, 1, browser.HoldHeld)
		p.send(1, shifted(browser.MouseDown, 5))
		from = len(p.last.Applied)
		p.do("stall", []string{"move"})
		p.send(2, shifted(browser.MouseMove, 20))
		p.send(4, shifted(browser.MouseMove, 40))
		p.do("advance", gap)
		if got := p.last.calls(from); !slices.Equal(got, []string{"move"}) {
			t.Errorf("batch 4's gap, timed out while batch 2 was applied, made the calls %q before batch 2 was "+
				"done, want batch 2's move alone", got)
		}
		p.do("stall", false)
		p.do("apply_done")
		p.applied("batch 2, applied as batch 4's gap timed out", 2, 1)
		if got := p.last.calls(from); !slices.Equal(got, []string{"move", "up", "key_up"}) {
			t.Errorf("batch 4's gap let go in the calls %q, want after batch 2's move", got)
		}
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
// popup select's read runs past that bound is no_answer, never sent, nothing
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
		if got := p.last.answers(3); len(got) != 1 || got[0].Reason != browser.RefusedNoAnswer {
			t.Errorf("a press whose popup read hung was answered %+v, want no_answer", got)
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

// A BATCH THIS BUILD CANNOT READ IS REFUSED WHOLE: a batch holding an event of
// a kind this build does not read, one whose kind is a list naming a kind, an
// event with a member its kind does not declare or a value past its kind's, a
// key a batch does not declare, or no whole number for when the relay handed it
// over, is answered undeclared at index 0 with nothing applied, not even the
// events before it this build reads, and takes its place, so the next batch
// applies. A person's text is 1 to control.text_chars code points, well formed,
// its only controls LF and TAB, its only modifier Shift on one space typed; a
// key names a key that types no text, or under Alt, Control or Meta the place
// of one that types a character. On each Node. Mutations, each red: apply the
// events it reads; count text in UTF-16 units; read a code without a modifier
// that makes it a shortcut, or modifiers on any text.
func TestABatchThisBuildCannotReadIsRefusedWhole(t *testing.T) {
	with := func(e map[string]any, k string, v any) map[string]any {
		out := maps.Clone(e)
		out[k] = v
		return out
	}
	text := map[string]any{"kind": "text", "text": "a", "source": "typed"}
	space := map[string]any{"kind": "text", "text": " ", "source": "typed"}
	key := map[string]any{"kind": "key", "action": "press", "modifiers": []string{"Control"}, "key": "Enter"}
	code := map[string]any{"kind": "key", "action": "press", "modifiers": []string{"Control"}, "code": "KeyA"}
	accept := map[string]any{"kind": "dialog", "dialog": "d1", "action": "accept"}
	undeclared := map[string]any{
		"an event of a kind this build does not read": map[string]any{"kind": "touch"},
		"an event whose kind is a list naming a kind": map[string]any{"kind": []string{"release"}},
		"an event with a member its kind does not declare": map[string]any{"kind": "mouse", "action": "move",
			"x": 1, "y": 1, "frame": map[string]any{"boot": boot, "seq": 1}, "text": "later"},
		"text of no code point":                      with(text, "text", ""),
		"text past control.text_chars":               with(text, "text", strings.Repeat("a", browser.MaxTextChars+1)),
		"text holding a control but LF and TAB":      with(text, "text", "a\u0007b"),
		"text holding half a surrogate pair":         with(text, "text", json.RawMessage(`"a\ud800b"`)),
		"text of no source":                          map[string]any{"kind": "text", "text": "a"},
		"text of a source no person's text comes by": with(text, "source", "voice"),
		"Shift on a letter":                          with(text, "modifiers", []string{"Shift"}),
		"Shift on two spaces":                        with(with(space, "text", "  "), "modifiers", []string{"Shift"}),
		"Shift on a space pasted":                    with(with(space, "source", "paste"), "modifiers", []string{"Shift"}),
		"Control on a space":                         with(space, "modifiers", []string{"Control"}),
		"Shift and Meta on a space":                  with(space, "modifiers", []string{"Shift", "Meta"}),
		"Shift twice on a space":                     with(space, "modifiers", []string{"Shift", "Shift"}),
		"modifiers naming none on a space":           with(space, "modifiers", []string{}),
		"Shift on a space, as no list":               with(space, "modifiers", "Shift"),
		"a key of no action":                         with(key, "action", "tap"),
		"a key naming a key and a code":              with(key, "code", "KeyA"),
		"a key naming a key that types text":         with(key, "key", "a"),
		"a key naming neither":                       map[string]any{"kind": "key", "action": "press"},
		"a code under no modifier":                   with(code, "modifiers", []string{}),
		"a code under Shift alone":                   with(code, "modifiers", []string{"Shift"}),
		"a code off the list":                        with(code, "code", "IntlBackslash"),
		"a dismissal with text":                      with(with(accept, "action", "dismiss"), "text", "a"),
		"a prompt's answer of no code point":         with(accept, "text", ""),
		"a confirm_field naming no field":            map[string]any{"kind": "confirm_field", "field": "s1"},
		"a confirm_field of no field":                map[string]any{"kind": "confirm_field"},
		"a copy with a member":                       map[string]any{"kind": "copy", "text": "a"},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		keyBatch := batchOf(1, 1, boot, moveTo(1))
		keyBatch["later"] = 1
		unstamped := batchOf(1, 2, boot, moveTo(1))
		delete(unstamped, "dispatched_ms")
		stampedText := batchOf(1, 3, boot, moveTo(1))
		stampedText["dispatched_ms"] = "1764000000000"
		batches := []map[string]any{keyBatch, unstamped, stampedText}
		names := []string{"a batch with a key it does not declare", "a batch with no handover instant",
			"a batch whose handover instant is no number"}
		for what, e := range undeclared {
			names = append(names, what)
			b := batchOf(1, int64(len(batches)+1), boot)
			b["events"] = []any{moveTo(1), e}
			batches = append(batches, b)
		}
		for i, b := range batches {
			seq := int64(i + 1)
			p.do("batch", jobA, b)
			got := p.last.answers(seq)
			if len(got) != 1 || got[0].Reason != browser.RefusedUndeclared || got[0].Index == nil ||
				*got[0].Index != 0 || got[0].Applied != 0 {
				t.Errorf("%s was answered %+v, want undeclared at 0", names[i], got)
			}
		}
		if len(p.last.Applied) != 0 {
			t.Errorf("the batches this build cannot read made calls %+v on the page, want none", p.last.Applied)
		}
		next := int64(len(batches) + 1)
		widest := strings.Repeat("\U0001D11E", browser.MaxTextChars)
		p.send(next, moveTo(4), browser.Event{Kind: browser.EventText, Text: widest, Source: browser.SourcePaste},
			browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeKeyZ,
				Modifiers: []browser.Modifier{browser.ModifierMeta}}, shiftSpace)
		p.applied("the batch after them, its text at the bound in four bytes a code point, a space under Shift",
			next, 4)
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

// typed is a text event of s, as a person types it.
func typed(s string) browser.Event {
	return browser.Event{Kind: browser.EventText, Text: s, Source: browser.SourceTyped}
}

// shiftSpace is a space typed under Shift, as a person types it.
var shiftSpace = browser.Event{Kind: browser.EventText, Text: " ", Source: browser.SourceTyped,
	Modifiers: []browser.Modifier{browser.ModifierShift}}

// pressed is a press of key with mods held.
func pressed(key browser.NamedKey, mods ...browser.Modifier) browser.Event {
	return browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Key: key, Modifiers: mods}
}

// copied is a copy event.
var copied = browser.Event{Kind: browser.EventCopy}

// A safe field that takes inserted text, as the stand-in guard finds it, with
// text selected in it.
var safeField = map[string]any{"class": "safe", "typed": false, "inserts": true,
	"copied": map[string]any{"text": "a", "cut": false}}

// THE GUARD IS READ ONCE A BATCH UNTIL THE FOCUS MAY MOVE: a batch's first
// key, text or copy waits for the guard's finding on the page in view, and its
// later keys there take it, so keys held down cost one read; a press or the
// release a click lands at, a release event, a Tab, Enter or Escape, a key
// under Alt, Control or Meta, a tab, a navigation, a dialog's answer or a
// choice has the next read it again, as the next batch and another page do,
// a move, a wheel or another key not; text, after anything the page heard,
// a copy and a word alone reaching the box. Each Node, on the probe's clock.
//
// Mutations, each red: read the guard at every key; keep the finding past a
// Tab, a press, its release, a release event, a shortcut, a dialog's answer,
// a choice or onto another page, or for text past a key or a modifier let go.
func TestTheGuardIsReadOnceABatchUntilFocusMayMove(t *testing.T) {
	x, y := 5.0, 5.0
	at := func(action browser.MouseAction) browser.Event {
		return browser.Event{Kind: browser.EventMouse, Action: string(action), X: &x, Y: &y,
			Button: browser.ButtonLeft, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
	}
	wheel := browser.Event{Kind: browser.EventWheel, X: &x, Y: &y, DX: &x, DY: &y,
		Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
	reload := browser.Event{Kind: browser.EventNav, Action: string(browser.NavReload)}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("found", safeField)
		for i, c := range []struct {
			what   string
			events []browser.Event
			reads  int
		}{
			{"keys held down after text", []browser.Event{typed("ab"), pressed(browser.KeyBackspace),
				pressed(browser.KeyBackspace), pressed(browser.KeyArrowLeft, browser.ModifierShift)}, 1},
			{"text after keys, Shift let go", []browser.Event{typed("ab"), pressed(browser.KeyBackspace), typed("c")},
				3},
			{"text after text", []browser.Event{typed("a"), typed("b")}, 2},
			{"a move and a wheel between keys", []browser.Event{pressed(browser.KeyArrowLeft), moveTo(1), wheel,
				pressed(browser.KeyArrowRight)}, 1},
			{"a move and a wheel between text", []browser.Event{typed("a"), moveTo(1), wheel, typed("b")}, 2},
			{"a copy, then text", []browser.Event{copied, typed("a")}, 1},
			{"a copy and a word on a field, then text", []browser.Event{copied, {Kind: browser.EventConfirmField,
				Field: "f1"}, typed("a")}, 1},
			{"a release of the mouse between", []browser.Event{typed("a"), at(browser.MouseUp), typed("b")}, 2},
			{"a release event between", []browser.Event{typed("a"), {Kind: browser.EventRelease}, typed("b")}, 2},
			{"a Tab between", []browser.Event{typed("a"), pressed(browser.KeyTab), typed("b")}, 2},
			{"a Shift-Tab between", []browser.Event{typed("a"), pressed(browser.KeyTab, browser.ModifierShift),
				typed("b")}, 3},
			{"Enter between", []browser.Event{typed("a"), pressed(browser.KeyEnter), typed("b")}, 2},
			{"Escape between", []browser.Event{pressed(browser.KeyArrowUp), pressed(browser.KeyEscape),
				pressed(browser.KeyArrowUp)}, 2},
			{"a press between", []browser.Event{typed("a"), at(browser.MouseDown), at(browser.MouseUp),
				typed("b")}, 2},
			{"a click between", []browser.Event{typed("a"), at(browser.MouseClick), typed("b")}, 2},
			{"a navigation between", []browser.Event{typed("a"), reload, typed("b")}, 2},
			{"a tab event between", []browser.Event{typed("a"), {Kind: browser.EventTab, Tab: "t1"}, typed("b")}, 2},
			{"a dialog's answer between", []browser.Event{typed("a"), {Kind: browser.EventDialog, Dialog: "d1",
				Action: string(browser.DialogDismiss)}, typed("b")}, 2},
			{"a choice between", []browser.Event{typed("a"), chosen("s1", "b"), typed("b")}, 2},
			{"a shortcut between", []browser.Event{typed("a"), {Kind: browser.EventKey,
				Action: string(browser.KeyPress), Code: browser.CodeKeyK,
				Modifiers: []browser.Modifier{browser.ModifierControl}}, typed("b")}, 3},
			{"Alt on a named key between", []browser.Event{typed("a"), pressed(browser.KeyArrowLeft,
				browser.ModifierAlt), typed("b")}, 3},
			{"two batches", []browser.Event{typed("a")}, 1},
		} {
			seq := int64(i + 1)
			before := p.last.count("check")
			p.send(seq, c.events...)
			p.applied(c.what, seq, len(c.events))
			if got := p.last.count("check") - before; got != c.reads {
				t.Errorf("%s: the guard was read %d times, want %d", c.what, got, c.reads)
			}
		}

		p.do("new", nil)
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("found", safeField)
		p.do("stall", []string{"insert_text"})
		p.send(1, typed("a"), typed("b"))
		p.do("view", map[string]any{})
		p.do("stall", false)
		p.do("apply_done")
		p.applied("text after another page came into view", 1, 2)
		if got := p.last.count("check"); got != 2 {
			t.Errorf("text after another page came into view read the guard %d times in all, want 2", got)
		}
	})
}

// A KEY OR TEXT WAITS FOR THE GUARD, BOUNDED AS A PAGE'S CALL IS: on a page
// showing a dialog it is dialog_open, the guard never asked; a read of the
// field that outlasts control.event_ms is no_answer; and a hold that
// ended while the guard read refuses it not_held. None is inserted. The guard
// hears that a read past the bound is waited for no longer. On the probe's
// clock, its bound set here, over a stand-in page and guard, on each Node.
//
// Mutations, each red: read the guard without bound; tell it of none past it;
// skip the hold's check after the read; ask the guard before the dialog's check.
func TestAKeyOrTextWaitsForTheGuardBoundedAsAPagesCallIs(t *testing.T) {
	const eventMS = 3_000
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, map[string]any{"event_ms": eventMS})
		refused := func(what string, seq int64, why browser.RefusalReason, calls ...string) {
			t.Helper()
			got := p.last.answers(seq)
			if len(got) != 1 || got[0].Reason != why || got[0].Index == nil || *got[0].Index != 0 {
				t.Errorf("%s: batch %d was answered %+v, want %s at 0", what, seq, got, why)
			}
			var made []string
			for _, c := range p.last.Applied {
				made = append(made, c.Kind)
			}
			if !slices.Equal(made, calls) {
				t.Errorf("%s: the page was called %q, want %q", what, made, calls)
			}
		}
		p.do("dialog", true)
		p.send(1, typed("a"))
		refused("text on a page showing a dialog", 1, browser.RefusedDialogOpen)

		p.do("new", map[string]any{"event_ms": eventMS})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("stall", []string{"check"})
		p.send(1, typed("a"))
		if a := p.do("advance", eventMS-1); len(a.answers(1)) != 0 {
			t.Fatalf("text waiting on the guard was answered %+v before control.event_ms", a.answers(1))
		}
		p.do("advance", 1)
		refused("text the guard read past control.event_ms", 1, browser.RefusedNoAnswer, "check")
		if want := []string{"left"}; !slices.Equal(p.last.Told, want) {
			t.Errorf("past control.event_ms the guard was told %q, want %q", p.last.Told, want)
		}

		p.do("new", map[string]any{"event_ms": eventMS})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("stall", []string{"check"})
		p.send(1, pressed(browser.KeyEnter))
		p.do("held")
		p.do("apply_done")
		refused("a key whose hold ended while the guard read", 1, browser.RefusedNotHeld, "check")
	})
}

// A DATE OR TIME IS TYPED A KEY A CALL: text into a field the guard finds typed
// key by key goes one key a call, the guard read before each, only while the
// hold holds and no dialog is open, printable ASCII alone, since Playwright
// would press Enter for a line feed and insert any other: the text stops at
// another, keys_only, saying how many characters went. A key moving the focus
// to a password field has the rest refused sensitive_field; a hold ending
// under a key stops the text, not_held, one opening a dialog, dialog_open, and
// one past control.event_ms, page_unresponsive, uncounted, as is a rest
// inserted whole past it. On the probe's clock, over stand-ins, each Node.
// Mutations, each red: type the text in one call; skip a character past
// printable ASCII; type on under a dialog; read the guard once a text; count a
// key, or a rest inserted whole, left to run.
func TestADateOrTimeIsTypedAKeyACall(t *testing.T) {
	const eventMS = 3_000
	calendar := map[string]any{"class": "safe", "typed": true, "picker": "calendar"}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		refused := func(what string, seq int64, why browser.RefusalReason, typed, from int, calls ...string) {
			t.Helper()
			if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != why || got[0].Index == nil ||
				*got[0].Index != 0 || got[0].Typed != typed {
				t.Errorf("%s: answered %+v, want %s at 0, %d typed", what, got, why, typed)
			}
			if made := p.last.calls(from); !slices.Equal(made, calls) {
				t.Errorf("%s: the page was called %q, want %q", what, made, calls)
			}
		}
		p.do("found", calendar)
		p.send(1, typed("12\t2"))
		refused("text holding a tab", 1, browser.RefusedKeysOnly, 2, 0, "check", "type", "check", "type", "check")
		if keys := p.last.typedArgs(0); !slices.Equal(keys, []any{"1", "2"}) {
			t.Errorf("the text was typed as %q, want 1 and 2, a key a call", keys)
		}
		from := len(p.last.Applied)
		p.do("found", calendar, map[string]any{"class": "sensitive"})
		p.send(2, typed("2026"))
		refused("text whose first key moved the focus to a password field", 2, browser.RefusedSensitiveField, 1,
			from, "check", "type", "check")
		p.do("found", calendar)
		from = len(p.do("stall", []string{"type"}).Applied)
		p.send(3, typed("2026"))
		p.do("held")
		p.do("stall", false)
		p.do("apply_done")
		p.notHeld("text whose hold ended as its first key was typed", 3, 0, from, "check", "type")

		p.do("new", map[string]any{"event_ms": eventMS})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("found", calendar)
		p.do("stall", []string{"type"})
		p.send(1, typed("2026"))
		p.do("advance", eventMS)
		refused("text whose first key outlasted control.event_ms", 1, browser.RefusedPageUnresponsive, 0, 0,
			"check", "type")

		p.do("new", map[string]any{"event_ms": eventMS})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("found", calendar, map[string]any{"class": "safe", "inserts": true})
		p.do("stall", []string{"insert_text"})
		p.send(1, typed("2026"))
		p.do("advance", eventMS)
		refused("text whose rest, inserted whole, outlasted control.event_ms", 1, browser.RefusedPageUnresponsive,
			1, 0, "check", "type", "check", "insert_text")

		p.do("new", map[string]any{})
		p.do("held", jobA, 1, browser.HoldHeld)
		p.do("found", calendar)
		p.do("stall", []string{"type"})
		p.send(1, typed("2026"))
		p.do("dialog", true)
		p.do("apply_done")
		refused("text whose first key opened a dialog", 1, browser.RefusedDialogOpen, 1, 0, "check", "type")
	})
}

// A KEY HELD DOWN STAYS DOWN UNTIL ITS UP, WHEREVER THE FOCUS WENT: a key a
// person holds down stays down through a move and a click, the modifiers
// matched to each letting go of no other key, and its up lets it go though
// the click moved the focus to a field that takes no typing: an up types
// nothing, so the guard is not read for it. A modifier's own key event,
// which a panel names among its modifiers, presses it once and lets it go
// once. On the probe, over a stand-in page and guard, on each Node.
//
// Mutations, each red: let go of every key an event does not name; read the
// guard for a held key's up; record no key held down; press a key held down
// at once; match a key event's own key as a modifier.
func TestAKeyHeldDownStaysDownUntilItsUpWhereverTheFocusWent(t *testing.T) {
	key := func(action browser.KeyAction) browser.Event {
		return browser.Event{Kind: browser.EventKey, Action: string(action), Key: browser.KeyArrowDown}
	}
	x, y := 5.0, 5.0
	click := browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick), X: &x, Y: &y,
		Button: browser.ButtonLeft, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("found", map[string]any{"class": "safe"}, map[string]any{"class": "sensitive"})
		p.send(1, key(browser.KeyDown), moveTo(1), click, key(browser.KeyUp))
		p.applied("a key held through a move and a click into a password field, then let go", 1, 4)
		want := []string{"check", "key_down", "move", "move", "down", "up", "key_up"}
		if got := p.last.calls(0); !slices.Equal(got, want) {
			t.Errorf("the page was called %q, want %q", got, want)
		}

		shift := func(action browser.KeyAction, mods ...browser.Modifier) browser.Event {
			return browser.Event{Kind: browser.EventKey, Action: string(action), Key: browser.KeyShift, Modifiers: mods}
		}
		from := len(p.last.Applied)
		p.do("found", map[string]any{"class": "safe"})
		p.send(2, shift(browser.KeyDown, browser.ModifierShift), shift(browser.KeyUp))
		p.applied("Shift held down, named among its own modifiers, then let go", 2, 2)
		if got := p.last.calls(from); !slices.Equal(got, []string{"check", "key_down", "key_up"}) {
			t.Errorf("Shift's own down and up called the page %q, want one down and one up", got)
		}
	})
}

// A SELECT OFFERED KEEPS ITS RELEASE ACROSS ITS PAGE'S FIRST EVENTS: a left
// press landing on a popup select as the hold's first input on its page is
// offered, not dispatched, and a move before its release lets go of nothing,
// so the release is swallowed as the offer's, never sent alone, a mouseup
// with no press: the first event on a page lets go of what another page held,
// but an offer names its own page. On the probe, over a stand-in page, on
// each Node.
//
// Mutation: forget the offer as the first event on a page lets go.
func TestASelectOfferedKeepsItsReleaseAcrossItsPagesFirstEvents(t *testing.T) {
	release := leftPress()
	release.Action = string(browser.MouseUp)
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		from := len(p.do("view", map[string]any{"framed": true}).Applied)
		p.send(1, leftPress(), moveTo(1), release)
		p.applied("a press on a popup select, a move and its release", 1, 3)
		if got := p.last.calls(from); !slices.Equal(got, []string{"read", "move"}) {
			t.Errorf("the page was called %q, want the select read and the move alone", got)
		}
	})
}

// THE BOX READS EVERY EVENT THE ENGINE LISTS AND REFUSES IN ITS REASONS:
// input.mjs's kinds and closed lists are internal/browser's, so a batch the
// hub takes is one the box reads, and one the box reads the hub takes; and its
// reasons are the engine's, so each refusal it answers is one the engine
// reads. On each Node.
//
// Mutations, each red: drop a button from input.mjs's list; drop
// picker_hidden from its reasons.
func TestTheBoxReadsEveryEventTheEngineListsAndRefusesInItsReasons(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		var got struct {
			Kinds         []string `json:"kinds"`
			MouseActions  []string `json:"mouse_actions"`
			Buttons       []string `json:"buttons"`
			Modifiers     []string `json:"modifiers"`
			NavActions    []string `json:"nav_actions"`
			DialogActions []string `json:"dialog_actions"`
			KeyActions    []string `json:"key_actions"`
			NamedKeys     []string `json:"named_keys"`
			KeyCodes      []string `json:"key_codes"`
			TextSources   []string `json:"text_sources"`
			Reasons       []string `json:"reasons"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(map[string]any{"op": "input_lists"}, &got)
		for name, l := range map[string]struct{ box, engine []string }{
			"kinds":          {got.Kinds, sorted(browser.EventKinds())},
			"mouse_actions":  {got.MouseActions, sorted(browser.MouseActions())},
			"buttons":        {got.Buttons, sorted(browser.MouseButtons())},
			"modifiers":      {got.Modifiers, sorted(browser.Modifiers())},
			"nav_actions":    {got.NavActions, sorted(browser.NavActions())},
			"dialog_actions": {got.DialogActions, sorted(browser.DialogActions())},
			"key_actions":    {got.KeyActions, sorted(browser.KeyActions())},
			"named_keys":     {got.NamedKeys, sorted(browser.NamedKeys())},
			"key_codes":      {got.KeyCodes, sorted(browser.KeyCodes())},
			"text_sources":   {got.TextSources, sorted(browser.TextSources())},
			"reasons":        {got.Reasons, sorted(browser.RefusalReasons())},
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

// A PERSON'S EVENT ON THE PAGE IN VIEW ENDS ITS FILE CHOOSER: each event
// applied on the page in view tells the prompts it touched that page, which
// ends the page's file chooser in the state, a press, a wheel, a key and
// text, which may close a popup, withdrawing its select offered too, and a
// move and a copy keeping that offer, the pointer crossing to the menu and a
// copy changing nothing; a confirm_field, a word to the box on no page,
// tells nothing. On the probe, over a stand-in page, guard and prompts, on
// each Node.
//
// Mutations, each red: tell nothing at a copy; withdraw the offer at a copy;
// tell nothing at a key or text.
func TestAPersonsEventOnThePageInViewEndsItsFileChooser(t *testing.T) {
	x, y, d := 5.0, 5.0, 40.0
	wheel := browser.Event{Kind: browser.EventWheel, X: &x, Y: &y, DX: &d, DY: &d,
		Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
	cases := []struct {
		what string
		e    browser.Event
		want []bool
	}{
		{"a move", moveTo(1), []bool{false}},
		{"a press", leftPress(), []bool{true}},
		{"a wheel", wheel, []bool{true}},
		{"a key", pressed(browser.KeyArrowLeft), []bool{true}},
		{"text", typed("a"), []bool{true}},
		{"a copy", copied, []bool{false}},
		{"a confirm_field", browser.Event{Kind: browser.EventConfirmField, Field: "f1"}, nil},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("found", safeField)
		for i, c := range cases {
			from := len(p.last.Touched)
			p.send(int64(i+1), c.e)
			p.applied(c.what, int64(i+1), 1)
			if got := p.last.Touched[from:]; !slices.Equal(got, c.want) {
				t.Errorf("%s told the prompts %v, want %v, true where it withdraws a select offered", c.what, got,
					c.want)
			}
		}
	})
}
