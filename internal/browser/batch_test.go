package browser_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
)

// The boot the batch cases' batches and frames name.
const batchBoot = "0123456789abcdef"

// at is a point's coordinate, as an event holds one.
func at(v float64) *float64 { return &v }

// everyKind is one event of every kind at its bounds, each within them.
func everyKind() []browser.Event {
	frame := &browser.FrameRef{Boot: batchBoot, Seq: 1}
	return []browser.Event{
		{Kind: browser.EventMouse, Action: "move", X: at(0), Y: at(0), Frame: frame},
		{Kind: browser.EventMouse, Action: "click", X: at(browser.MaxDeviceSize), Y: at(browser.MaxDeviceSize),
			Button: browser.ButtonRight, Clicks: browser.MaxClicks, Frame: frame,
			Modifiers: []browser.Modifier{browser.ModifierAlt, browser.ModifierControl, browser.ModifierMeta,
				browser.ModifierShift}},
		{Kind: browser.EventWheel, X: at(10.5), Y: at(20), DX: at(-browser.MaxWheelDelta), DY: at(browser.MaxWheelDelta),
			Frame: frame},
		{Kind: browser.EventKey, Action: "press", Key: browser.KeyF12, Modifiers: []browser.Modifier{browser.ModifierShift}},
		{Kind: browser.EventKey, Action: "down", Code: "KeyZ", Modifiers: []browser.Modifier{browser.ModifierControl}},
		{Kind: browser.EventText, Text: strings.Repeat("😀", browser.MaxTextChars), Source: browser.SourcePaste},
		{Kind: browser.EventText, Text: "a\tb\nc", Source: browser.SourceTyped},
		{Kind: browser.EventTab, Tab: "t123456789"},
		{Kind: browser.EventNav, Action: "reload"},
		{Kind: browser.EventDialog, Dialog: "d1", Action: "accept", Text: strings.Repeat("é", browser.MaxTextChars)},
		{Kind: browser.EventDialog, Dialog: "d2", Action: "dismiss"},
		{Kind: browser.EventSelect, Select: "s1", Value: strings.Repeat("é", browser.MaxOptionValueBytes/2)},
		{Kind: browser.EventSelect, Select: "s1"},
		{Kind: browser.EventConfirmField, Field: "f1"},
		{Kind: browser.EventConfirmField, Field: "d9"},
		{Kind: browser.EventConfirmField, Field: "p3"},
		{Kind: browser.EventCopy},
		{Kind: browser.EventRelease},
		{Kind: browser.EventText, Text: " ", Source: browser.SourceTyped,
			Modifiers: []browser.Modifier{browser.ModifierShift}},
	}
}

// batchOf is a batch of events, numbered 1, of batchBoot.
func batchOf(events ...browser.Event) browser.Batch {
	return browser.Batch{Seq: 1, Boot: batchBoot, Events: events}
}

// edited is the i-th event of everyKind with edit made to it.
func edited(i int, edit func(e *browser.Event)) browser.Event {
	e := everyKind()[i]
	edit(&e)
	return e
}

// A BATCH IS READ WHOLE OR REFUSED NAMING ITS FIRST FAULT: every kind's event
// at its bounds is taken, as are 64 events, a seq of 2^53 - 1, text of 2,000
// code points whatever its bytes, lines and tabs kept, and 16 latency samples
// from 0 to 60,000 ms. Refused, naming the first fault's event and a closed
// word: no seq or boot, a seq below 1 or of 2^53, a boot off its grammar, 0 or
// 65 events, an unknown kind, a member another kind takes or left out, a value
// off its list, a number past its bound, text of 2,001 characters or holding a
// control but LF or tab, a code under Shift alone or none, a key and a code
// both, a frame of another boot, an id off its grammar, 17 samples, and one
// past 60,000 ms, below 0 or of no earlier batch. Mutations, each red: count
// bytes for characters; accept another kind's member, a code with Shift alone,
// a frame of another boot, a seq of 2^53, 17 samples, or a sample of 60,001 ms.
func TestABatchIsReadWholeOrRefusedNamingItsFirstFault(t *testing.T) {
	t.Parallel()
	sixtyFour := make([]browser.Event, browser.MaxBatchEvents)
	for i := range sixtyFour {
		sixtyFour[i] = everyKind()[i%len(everyKind())]
	}
	const mouse, click, wheel, key, code, text, tab, nav, dialog = 0, 1, 2, 3, 4, 5, 7, 8, 9
	const choice, confirm, copying = 11, 13, 16
	refused := func(index int, why browser.BatchFault) *browser.BatchRefusal {
		return &browser.BatchRefusal{Index: index, Why: why}
	}
	sixteen := make([]browser.LatencySample, browser.MaxLatencySamples)
	for i := range sixteen {
		sixteen[i] = browser.LatencySample{Seq: int64(i + 1), KeyToPaintMS: int64(i%2) * browser.MaxLatencyMS}
	}
	seventeenth := browser.Batch{Seq: browser.MaxLatencySamples + 1, Boot: batchBoot, Events: everyKind()}
	sample := func(seq, ms int64) []browser.LatencySample {
		return []browser.LatencySample{{Seq: 1, KeyToPaintMS: 90}, {Seq: seq, KeyToPaintMS: ms}}
	}
	for _, tc := range []struct {
		name    string
		b       browser.Batch
		latency []browser.LatencySample
		want    *browser.BatchRefusal
	}{
		{"sixteen samples at their bounds", seventeenth, sixteen, nil},
		{"17 samples", seventeenth, append(sample(2, 0), sixteen[1:]...), refused(-1, browser.FaultLatency)},
		{"a sample of 60,001 ms", seventeenth, sample(2, browser.MaxLatencyMS+1), refused(-1, browser.FaultLatency)},
		{"a sample below 0 ms", seventeenth, sample(2, -1), refused(-1, browser.FaultLatency)},
		{"a sample of seq 0", seventeenth, sample(0, 90), refused(-1, browser.FaultLatency)},
		{"a sample of the batch itself", seventeenth, sample(seventeenth.Seq, 90), refused(-1, browser.FaultLatency)},
		{"samples beside a batch refused first", batchOf(), sample(2, -1), refused(-1, browser.FaultCount)},
	} {
		if got := browser.CheckBatch(tc.b, tc.latency); (got == nil) != (tc.want == nil) ||
			got != nil && *got != *tc.want {
			t.Errorf("%s was answered %+v, want %+v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		b    browser.Batch
		want *browser.BatchRefusal
	}{
		{"an event of every kind at its bounds", batchOf(everyKind()...), nil},
		{"64 events", batchOf(sixtyFour...), nil},
		{"no seq", browser.Batch{Boot: batchBoot, Events: everyKind()}, refused(-1, browser.FaultMissing)},
		{"a seq below 1", browser.Batch{Seq: -1, Boot: batchBoot, Events: everyKind()},
			refused(-1, browser.FaultBounds)},
		{"a seq of 2^53 - 1", browser.Batch{Seq: browser.MaxBatchSeq, Boot: batchBoot, Events: everyKind()}, nil},
		{"a seq of 2^53", browser.Batch{Seq: browser.MaxBatchSeq + 1, Boot: batchBoot, Events: everyKind()},
			refused(-1, browser.FaultBounds)},
		{"no boot", browser.Batch{Seq: 1, Events: everyKind()}, refused(-1, browser.FaultMissing)},
		{"a boot in capitals", browser.Batch{Seq: 1, Boot: strings.ToUpper(batchBoot), Events: everyKind()},
			refused(-1, browser.FaultID)},
		{"no event", batchOf(), refused(-1, browser.FaultCount)},
		{"65 events", batchOf(append(sixtyFour, everyKind()[0])...), refused(-1, browser.FaultCount)},
		{"an unknown kind", batchOf(edited(mouse, func(e *browser.Event) { e.Kind = "scroll" })),
			refused(0, browser.FaultKind)},
		{"a text event naming a point", batchOf(edited(text, func(e *browser.Event) { e.X = at(1) })),
			refused(0, browser.FaultKeys)},
		{"a copy carrying text", batchOf(edited(copying, func(e *browser.Event) { e.Text = "x" })),
			refused(0, browser.FaultKeys)},
		{"a wheel naming a button", batchOf(edited(wheel, func(e *browser.Event) { e.Button = "left" })),
			refused(0, browser.FaultKeys)},
		{"a mouse event with no frame", batchOf(edited(mouse, func(e *browser.Event) { e.Frame = nil })),
			refused(0, browser.FaultMissing)},
		{"a press with no button", batchOf(edited(click, func(e *browser.Event) { e.Button = "" })),
			refused(0, browser.FaultMissing)},
		{"a mouse action off its list", batchOf(edited(mouse, func(e *browser.Event) { e.Action = "dblclick" })),
			refused(0, browser.FaultValue)},
		{"a button off its list", batchOf(edited(click, func(e *browser.Event) { e.Button = "back" })),
			refused(0, browser.FaultValue)},
		{"four clicks", batchOf(edited(click, func(e *browser.Event) { e.Clicks = browser.MaxClicks + 1 })),
			refused(0, browser.FaultBounds)},
		{"clicks on a move", batchOf(edited(mouse, func(e *browser.Event) { e.Clicks = 1 })),
			refused(0, browser.FaultKeys)},
		{"a point left of the page", batchOf(edited(mouse, func(e *browser.Event) { e.X = at(-0.5) })),
			refused(0, browser.FaultBounds)},
		{"a point past the largest device", batchOf(edited(mouse, func(e *browser.Event) {
			e.Y = at(browser.MaxDeviceSize + 0.5)
		})), refused(0, browser.FaultBounds)},
		{"a point no number", batchOf(edited(mouse, func(e *browser.Event) { e.X = at(math.NaN()) })),
			refused(0, browser.FaultBounds)},
		{"a frame of another boot", batchOf(edited(mouse, func(e *browser.Event) {
			e.Frame = &browser.FrameRef{Boot: "fedcba9876543210", Seq: 1}
		})), refused(0, browser.FaultID)},
		{"a frame below seq 1", batchOf(edited(mouse, func(e *browser.Event) {
			e.Frame = &browser.FrameRef{Boot: batchBoot}
		})), refused(0, browser.FaultBounds)},
		{"a modifier named twice", batchOf(edited(click, func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{browser.ModifierShift, browser.ModifierShift}
		})), refused(0, browser.FaultValue)},
		{"a modifier off its list", batchOf(edited(click, func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{"Hyper"}
		})), refused(0, browser.FaultValue)},
		{"a wheel one past its delta", batchOf(edited(wheel, func(e *browser.Event) {
			e.DY = at(browser.MaxWheelDelta + 1)
		})), refused(0, browser.FaultBounds)},
		{"a key action off its list", batchOf(edited(key, func(e *browser.Event) { e.Action = "tap" })),
			refused(0, browser.FaultValue)},
		{"a key and a code", batchOf(edited(code, func(e *browser.Event) { e.Key = browser.KeyEnter })),
			refused(0, browser.FaultKeys)},
		{"neither a key nor a code", batchOf(edited(key, func(e *browser.Event) { e.Key = "" })),
			refused(0, browser.FaultMissing)},
		{"a key off its list", batchOf(edited(key, func(e *browser.Event) { e.Key = "a" })),
			refused(0, browser.FaultValue)},
		{"a code off its list", batchOf(edited(code, func(e *browser.Event) { e.Code = "KeyAA" })),
			refused(0, browser.FaultValue)},
		{"a code under Shift alone", batchOf(edited(code, func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{browser.ModifierShift}
		})), refused(0, browser.FaultValue)},
		{"a code under no modifier", batchOf(edited(code, func(e *browser.Event) { e.Modifiers = nil })),
			refused(0, browser.FaultValue)},
		{"text of 2,001 characters", batchOf(edited(text, func(e *browser.Event) { e.Text += "a" })),
			refused(0, browser.FaultBounds)},
		{"text holding a carriage return", batchOf(edited(text, func(e *browser.Event) { e.Text = "a\rb" })),
			refused(0, browser.FaultValue)},
		{"text holding a C1 control", batchOf(edited(text, func(e *browser.Event) { e.Text = "a\u0085b" })),
			refused(0, browser.FaultValue)},
		{"text holding a delete", batchOf(edited(text, func(e *browser.Event) { e.Text = "\u007f" })),
			refused(0, browser.FaultValue)},
		{"text that is not UTF-8", batchOf(edited(text, func(e *browser.Event) { e.Text = "a\xffb" })),
			refused(0, browser.FaultValue)},
		{"a source off its list", batchOf(edited(text, func(e *browser.Event) { e.Source = "pasted" })),
			refused(0, browser.FaultValue)},
		{"a tab off its grammar", batchOf(edited(tab, func(e *browser.Event) { e.Tab = "t1234567890" })),
			refused(0, browser.FaultID)},
		{"a navigation off its list", batchOf(edited(nav, func(e *browser.Event) { e.Action = "home" })),
			refused(0, browser.FaultValue)},
		{"a dialog off its grammar", batchOf(edited(dialog, func(e *browser.Event) { e.Dialog = "t1" })),
			refused(0, browser.FaultID)},
		{"a dialog action off its list", batchOf(edited(dialog, func(e *browser.Event) { e.Action = "ok" })),
			refused(0, browser.FaultValue)},
		{"an answer dismissing", batchOf(edited(dialog, func(e *browser.Event) { e.Action = "dismiss" })),
			refused(0, browser.FaultKeys)},
		{"an answer of 2,001 characters", batchOf(edited(dialog, func(e *browser.Event) { e.Text += "é" })),
			refused(0, browser.FaultBounds)},
		{"a select off its grammar", batchOf(edited(choice, func(e *browser.Event) { e.Select = "d1" })),
			refused(0, browser.FaultID)},
		{"a value of 257 bytes", batchOf(edited(choice, func(e *browser.Event) { e.Value += "v" })),
			refused(0, browser.FaultBounds)},
		{"a field off its grammar", batchOf(edited(confirm, func(e *browser.Event) { e.Field = "s1" })),
			refused(0, browser.FaultID)},
		{"the first of two faults", batchOf(everyKind()[0], edited(tab, func(e *browser.Event) { e.Tab = "x" }),
			edited(nav, func(e *browser.Event) { e.Action = "home" })), refused(1, browser.FaultID)},
	} {
		got := browser.CheckBatch(tc.b, nil)
		switch {
		case tc.want == nil && got != nil:
			t.Errorf("%s was refused %+v, want it taken", tc.name, *got)
		case tc.want != nil && (got == nil || *got != *tc.want || !got.Why.Valid()):
			t.Errorf("%s was answered %+v, want %+v", tc.name, got, *tc.want)
		}
	}
}

// A SHORTCUT IS TAKEN ON EVERY KEY THE BOX'S KEYBOARD TYPES A CHARACTER WITH
// BUT THE KEYPAD'S DIGITS AND POINT, AND ON NO OTHER: under Alt, Control or
// Meta a key event names a letter's, a digit's, punctuation's, Space's or a
// keypad operator's key by its place, and is refused an ISO layout's extra
// key, which the box's keyboard (Playwright's US layout) lacks, and a keypad
// digit or point, which it plays as the key it moves by, typing its character
// under Shift alone; and a code under Shift alone, Space's too, which goes as
// text.
//
// Mutation: drop Slash, Space or NumpadAdd from browser.KeyCodes.
func TestAShortcutIsTakenOnEveryCharacterKeyButTheKeypadsDigitsAndPoint(t *testing.T) {
	t.Parallel()
	shortcut := func(code browser.KeyCode, mods ...browser.Modifier) browser.Event {
		return browser.Event{Kind: browser.EventKey, Action: "press", Code: code, Modifiers: mods}
	}
	control, shift := browser.ModifierControl, browser.ModifierShift
	for _, tc := range []struct {
		e    browser.Event
		want *browser.BatchRefusal
	}{
		{shortcut(browser.CodeKeyQ, control), nil},
		{shortcut(browser.CodeDigit7, control, shift), nil},
		{shortcut(browser.CodeSlash, control), nil},
		{shortcut(browser.CodeBracketLeft, browser.ModifierAlt), nil},
		{shortcut(browser.CodeQuote, control, shift), nil},
		{shortcut(browser.CodeBackquote, browser.ModifierMeta), nil},
		{shortcut(browser.CodeSpace, control), nil},
		{shortcut(browser.CodeNumpadAdd, control, shift), nil},
		{shortcut(browser.CodeNumpadDivide, browser.ModifierMeta), nil},
		{shortcut("IntlBackslash", control), &browser.BatchRefusal{Index: 0, Why: browser.FaultValue}},
		{shortcut("Numpad7", control), &browser.BatchRefusal{Index: 0, Why: browser.FaultValue}},
		{shortcut("NumpadDecimal", control), &browser.BatchRefusal{Index: 0, Why: browser.FaultValue}},
		{shortcut(browser.CodeSpace, shift), &browser.BatchRefusal{Index: 0, Why: browser.FaultValue}},
		{shortcut(browser.CodeMinus), &browser.BatchRefusal{Index: 0, Why: browser.FaultValue}},
	} {
		got := browser.CheckBatch(batchOf(tc.e), nil)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s under %v was answered %+v, want %+v", tc.e.Code, tc.e.Modifiers, got, tc.want)
		}
	}
}

// NO REFUSAL OF A BATCH QUOTES WHAT IT CARRIED: a batch refused at an event
// holding a marker, in its text, key, code, value, field, tab, dialog, select,
// action or kind, names the event's index and a closed word, never the marker,
// in the refusal or its text: a person's input is never answered back.
//
// Mutation: put the value in the refusal.
func TestNoRefusalOfABatchQuotesWhatItCarried(t *testing.T) {
	t.Parallel()
	const marker = "zq7Marker"
	for _, e := range []browser.Event{
		edited(5, func(e *browser.Event) { e.Text = marker + "\r" }),
		edited(5, func(e *browser.Event) { e.Text = strings.Repeat(marker, browser.MaxTextChars) }),
		edited(3, func(e *browser.Event) { e.Key = marker }),
		edited(4, func(e *browser.Event) { e.Code = marker }),
		edited(11, func(e *browser.Event) { e.Value = strings.Repeat(marker, 40) }),
		edited(13, func(e *browser.Event) { e.Field = marker }),
		edited(7, func(e *browser.Event) { e.Tab = marker }),
		edited(9, func(e *browser.Event) { e.Dialog = marker }),
		edited(11, func(e *browser.Event) { e.Select = marker }),
		edited(8, func(e *browser.Event) { e.Action = marker }),
		edited(15, func(e *browser.Event) { e.Kind = marker }),
		edited(9, func(e *browser.Event) { e.Action, e.Text = "dismiss", marker }),
	} {
		got := browser.CheckBatch(batchOf(everyKind()[0], e), nil)
		if got == nil {
			t.Errorf("an event of %s holding the marker was taken, want it refused", e.Kind)
			continue
		}
		said := fmt.Sprintf("%+v %v %s", *got, got, got.Error())
		if got.Index != 1 || !got.Why.Valid() || strings.Contains(said, marker) {
			t.Errorf("an event of %s was refused as %s, want its index and a closed word, never the marker",
				e.Kind, said)
		}
	}
}

// A TEXT NAMES SHIFT ALONE, ON ONE SPACE TYPED: Shift changes no space's text
// but what a page reads of its key, and any other character arrives as what
// Shift made of it. So a space typed under Shift is taken; Shift on a letter,
// on two spaces, or on a space pasted or composed is refused keys; and
// Control, Shift with Alt, Shift twice or none named on a space is refused
// value, each refusal naming its event.
//
// Mutations, each red: take Shift on any text, or on a space pasted; take any
// modifier on a space; take no modifiers on a text.
func TestATextNamesShiftAloneOnOneSpaceTyped(t *testing.T) {
	t.Parallel()
	const shiftSpace = 18
	for _, tc := range []struct {
		name string
		edit func(e *browser.Event)
		want browser.BatchFault
	}{
		{"a space typed under Shift", func(*browser.Event) {}, ""},
		{"Shift on a letter typed", func(e *browser.Event) { e.Text = "A" }, browser.FaultKeys},
		{"Shift on two spaces typed", func(e *browser.Event) { e.Text = "  " }, browser.FaultKeys},
		{"Shift on a space pasted", func(e *browser.Event) { e.Source = browser.SourcePaste }, browser.FaultKeys},
		{"Shift on a space an input method committed", func(e *browser.Event) { e.Source = browser.SourceIME },
			browser.FaultKeys},
		{"Control on a space typed", func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{browser.ModifierControl}
		}, browser.FaultValue},
		{"Shift and Alt on a space typed", func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{browser.ModifierShift, browser.ModifierAlt}
		}, browser.FaultValue},
		{"Shift twice on a space typed", func(e *browser.Event) {
			e.Modifiers = []browser.Modifier{browser.ModifierShift, browser.ModifierShift}
		}, browser.FaultValue},
		{"modifiers naming none on a space typed", func(e *browser.Event) { e.Modifiers = []browser.Modifier{} },
			browser.FaultValue},
	} {
		got := browser.CheckBatch(batchOf(everyKind()[0], edited(shiftSpace, tc.edit)), nil)
		var want *browser.BatchRefusal
		if tc.want != "" {
			want = &browser.BatchRefusal{Index: 1, Why: tc.want}
		}
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s was answered %+v, want %+v", tc.name, got, want)
		}
	}
}

// outcomeOf is a batch's outcome, applied whole, as JSON with edit made to
// it.
func outcomeOf(t *testing.T, edit func(o map[string]any)) []byte {
	t.Helper()
	o := map[string]any{"t": "outcome", "v": 1, "epoch": 2, "seq": 7, "result": "applied", "applied": 3}
	edit(o)
	body, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// AN OUTCOME IS READ WITHIN ITS BOUNDS: applied whole, with a copy's 2,000
// characters whatever their bytes and cut, refused naming its reason (a field
// or document, a text's characters typed first), and out of order past its own
// seq are read as sent, a key the box adds ignored. Refused whole, why outcome,
// is each member off its list, grammar or bound, or on a result that does not
// carry it, an applied result of none, a copy with nothing applied, and an
// out_of_order expecting its own seq or one before. OutcomeKindOf reads a
// report and an outcome by t, else why report.
//
// Mutations, each red: accept copied or typed past 2,000, typed beside an
// applied result, an applied result of none, a copy beside a refusal at the
// first event or an out_of_order expecting its own seq; refuse a document.
func TestAnOutcomeIsReadWithinItsBounds(t *testing.T) {
	t.Parallel()
	refusal := func(o map[string]any) { o["result"], o["applied"], o["index"], o["reason"] = "refused", 2, 2, "no_tab" }
	unknown := func(o map[string]any) { refusal(o); o["reason"], o["field"] = "unknown_field", "f12" }
	outOfOrder := func(o map[string]any) { o["result"], o["applied"], o["expected"] = "out_of_order", 0, 8 }
	both := func(edits ...func(o map[string]any)) func(o map[string]any) {
		return func(o map[string]any) {
			for _, edit := range edits {
				edit(o)
			}
		}
	}
	longest := strings.Repeat("😀", browser.MaxTextChars)
	index := func(i int) *int { return &i }
	for _, tc := range []struct {
		name string
		edit func(o map[string]any)
		want browser.Outcome
		why  browser.Why
	}{
		{"applied whole", func(map[string]any) {}, browser.Outcome{Result: browser.BatchApplied, Applied: 3}, ""},
		{"applied, the copy cut", func(o map[string]any) { o["copied"], o["copied_cut"] = longest, true },
			browser.Outcome{Result: browser.BatchApplied, Applied: 3, Copied: longest, CopiedCut: true}, ""},
		{"applied, a key the box adds", func(o map[string]any) { o["frames"] = []int{1} },
			browser.Outcome{Result: browser.BatchApplied, Applied: 3}, ""},
		{"refused at an index", refusal, browser.Outcome{Result: browser.BatchRefused, Applied: 2,
			Index: index(2), Reason: browser.RefusedNoTab}, ""},
		{"refused at the first event", both(refusal, func(o map[string]any) { o["applied"], o["index"] = 0, 0 }),
			browser.Outcome{Result: browser.BatchRefused, Index: index(0), Reason: browser.RefusedNoTab}, ""},
		{"refused for an unknown field", unknown, browser.Outcome{Result: browser.BatchRefused, Applied: 2,
			Index: index(2), Reason: browser.RefusedUnknownField, Field: "f12"}, ""},
		{"refused for a document", both(unknown, func(o map[string]any) { o["field"] = "p123456789" }),
			browser.Outcome{Result: browser.BatchRefused, Applied: 2, Index: index(2),
				Reason: browser.RefusedUnknownField, Field: "p123456789"}, ""},
		{"refused part way through a text", both(refusal, func(o map[string]any) {
			o["reason"], o["typed"] = "sensitive_field", browser.MaxTextChars
		}), browser.Outcome{Result: browser.BatchRefused, Applied: 2, Index: index(2),
			Reason: browser.RefusedSensitiveField, Typed: browser.MaxTextChars}, ""},
		{"refused after a copy", both(refusal, func(o map[string]any) { o["copied"] = "total" }),
			browser.Outcome{Result: browser.BatchRefused, Applied: 2, Index: index(2), Reason: browser.RefusedNoTab,
				Copied: "total"}, ""},
		{"out of order", outOfOrder, browser.Outcome{Result: browser.BatchOutOfOrder, Expected: 8}, ""},
		{"another t", func(o map[string]any) { o["t"] = "hold_report" }, browser.Outcome{}, browser.WhyOutcome},
		{"a later version", func(o map[string]any) { o["v"] = 2 }, browser.Outcome{}, browser.WhyOutcome},
		{"an epoch below 1", func(o map[string]any) { o["epoch"] = 0 }, browser.Outcome{}, browser.WhyOutcome},
		{"a seq below 1", func(o map[string]any) { o["seq"] = 0 }, browser.Outcome{}, browser.WhyOutcome},
		{"a result off its list", func(o map[string]any) { o["result"] = "done" }, browser.Outcome{},
			browser.WhyOutcome},
		{"applied past 64", func(o map[string]any) { o["applied"] = browser.MaxBatchEvents + 1 }, browser.Outcome{},
			browser.WhyOutcome},
		{"copied of 2,001 characters", func(o map[string]any) { o["copied"] = longest + "a" }, browser.Outcome{},
			browser.WhyOutcome},
		{"a cut with nothing copied", func(o map[string]any) { o["copied_cut"] = true }, browser.Outcome{},
			browser.WhyOutcome},
		{"an index applied whole", func(o map[string]any) { o["index"] = 1 }, browser.Outcome{}, browser.WhyOutcome},
		{"a reason applied whole", func(o map[string]any) { o["reason"] = "no_tab" }, browser.Outcome{},
			browser.WhyOutcome},
		{"a refusal naming no index", both(refusal, func(o map[string]any) { delete(o, "index") }),
			browser.Outcome{}, browser.WhyOutcome},
		{"an index past the batch", both(refusal, func(o map[string]any) {
			o["index"], o["applied"] = browser.MaxBatchEvents, browser.MaxBatchEvents
		}), browser.Outcome{}, browser.WhyOutcome},
		{"an index other than the count applied", both(refusal, func(o map[string]any) { o["applied"] = 1 }),
			browser.Outcome{}, browser.WhyOutcome},
		{"a reason off its list", both(refusal, func(o map[string]any) { o["reason"] = "busy" }),
			browser.Outcome{}, browser.WhyOutcome},
		{"a field off an unknown field", both(refusal, func(o map[string]any) { o["field"] = "f1" }),
			browser.Outcome{}, browser.WhyOutcome},
		{"a field off its grammar", both(unknown, func(o map[string]any) { o["field"] = "s1" }),
			browser.Outcome{}, browser.WhyOutcome},
		{"an unknown field naming none", both(unknown, func(o map[string]any) { delete(o, "field") }),
			browser.Outcome{}, browser.WhyOutcome},
		{"typed applied whole", func(o map[string]any) { o["typed"] = 1 }, browser.Outcome{},
			browser.WhyOutcome},
		{"typed out of order", both(outOfOrder, func(o map[string]any) { o["typed"] = 1 }), browser.Outcome{},
			browser.WhyOutcome},
		{"typed past 2,000", both(refusal, func(o map[string]any) { o["typed"] = browser.MaxTextChars + 1 }),
			browser.Outcome{}, browser.WhyOutcome},
		{"typed below 0", both(refusal, func(o map[string]any) { o["typed"] = -1 }), browser.Outcome{},
			browser.WhyOutcome},
		{"expected applied whole", func(o map[string]any) { o["expected"] = 2 }, browser.Outcome{},
			browser.WhyOutcome},
		{"out of order naming none", both(outOfOrder, func(o map[string]any) { delete(o, "expected") }),
			browser.Outcome{}, browser.WhyOutcome},
		{"out of order expecting its own seq", both(outOfOrder, func(o map[string]any) { o["expected"] = 7 }),
			browser.Outcome{}, browser.WhyOutcome},
		{"out of order expecting an earlier seq", both(outOfOrder, func(o map[string]any) { o["expected"] = 5 }),
			browser.Outcome{}, browser.WhyOutcome},
		{"out of order applying some", both(outOfOrder, func(o map[string]any) { o["applied"] = 1 }),
			browser.Outcome{}, browser.WhyOutcome},
		{"out of order copying", both(outOfOrder, func(o map[string]any) { o["copied"] = "total" }),
			browser.Outcome{}, browser.WhyOutcome},
		{"applied whole applying none", func(o map[string]any) { o["applied"] = 0 }, browser.Outcome{},
			browser.WhyOutcome},
		{"a copy refused at the first event", both(refusal, func(o map[string]any) {
			o["applied"], o["index"], o["copied"], o["copied_cut"] = 0, 0, "total", true
		}), browser.Outcome{}, browser.WhyOutcome},
	} {
		got, err := browser.ParseOutcome(outcomeOf(t, tc.edit))
		refusedAs(t, tc.name, err, tc.why)
		if tc.why != "" {
			continue
		}
		tc.want.V, tc.want.T, tc.want.Epoch, tc.want.Seq = 1, browser.OutcomeBatch, 2, 7
		gotIndex, wantIndex := got.Index, tc.want.Index
		got.Index, tc.want.Index = nil, nil
		if got != tc.want || (gotIndex == nil) != (wantIndex == nil) || gotIndex != nil && *gotIndex != *wantIndex {
			t.Errorf("%s was read as %+v at %v, want %+v at %v", tc.name, got, gotIndex, tc.want, wantIndex)
		}
	}
	_, err := browser.ParseOutcome(append(outcomeOf(t, func(map[string]any) {}),
		strings.Repeat(" ", browser.MaxOutcomeBytes)...))
	refusedAs(t, "an outcome past its bytes", err, browser.WhyOutcome)

	for _, tc := range []struct {
		t    string
		want browser.OutcomeKind
		why  browser.Why
	}{
		{"outcome", browser.OutcomeBatch, ""},
		{"hold_report", browser.OutcomeHoldReport, ""},
		{"told", "", browser.WhyReport},
		{"", "", browser.WhyReport},
	} {
		got, err := browser.OutcomeKindOf(outcomeOf(t, func(o map[string]any) { o["t"] = tc.t }))
		refusedAs(t, "an outcome of t "+tc.t, err, tc.why)
		if got != tc.want {
			t.Errorf("an outcome of t %q is read as %q, want %q", tc.t, got, tc.want)
		}
	}
}
