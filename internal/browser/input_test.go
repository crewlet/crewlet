package browser_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
)

// EVERY INPUT LIST IS READ BY ITS VALID: each closed list of a person's input
// is what its Valid reads, so a value off the wire is valid exactly where its
// list names it, and a gate reading the list reads what Valid does. Every
// value of every list, the empty string and near misses are put to each: the
// typing lists' keys, codes and sources among them, a batch's faults and
// results, what a box plays and the results a person hands the browser back
// with, and a key or a result a list's case, count or spelling misses.
//
// Mutation: answer a value in a Valid that its list leaves out.
func TestEveryInputListIsReadByItsValid(t *testing.T) {
	t.Parallel()
	lists := map[string]struct {
		list  []string
		valid func(string) bool
	}{
		"event kinds":     {strs(browser.EventKinds()), func(s string) bool { return browser.EventKind(s).Valid() }},
		"mouse actions":   {strs(browser.MouseActions()), func(s string) bool { return browser.MouseAction(s).Valid() }},
		"mouse buttons":   {strs(browser.MouseButtons()), func(s string) bool { return browser.MouseButton(s).Valid() }},
		"modifiers":       {strs(browser.Modifiers()), func(s string) bool { return browser.Modifier(s).Valid() }},
		"nav actions":     {strs(browser.NavActions()), func(s string) bool { return browser.NavAction(s).Valid() }},
		"dialog actions":  {strs(browser.DialogActions()), func(s string) bool { return browser.DialogAction(s).Valid() }},
		"key actions":     {strs(browser.KeyActions()), func(s string) bool { return browser.KeyAction(s).Valid() }},
		"named keys":      {strs(browser.NamedKeys()), func(s string) bool { return browser.NamedKey(s).Valid() }},
		"key codes":       {strs(browser.KeyCodes()), func(s string) bool { return browser.KeyCode(s).Valid() }},
		"text sources":    {strs(browser.TextSources()), func(s string) bool { return browser.TextSource(s).Valid() }},
		"refusal reasons": {strs(browser.RefusalReasons()), func(s string) bool { return browser.RefusalReason(s).Valid() }},
		"command kinds":   {strs(browser.CommandKinds()), func(s string) bool { return browser.CommandKind(s).Valid() }},
		"batch faults":    {strs(browser.BatchFaults()), func(s string) bool { return browser.BatchFault(s).Valid() }},
		"batch results":   {strs(browser.BatchResults()), func(s string) bool { return browser.BatchResult(s).Valid() }},
		"plays":           {strs(browser.Plays()), func(s string) bool { return browser.Play(s).Valid() }},
		"hand-back results": {strs(browser.HandBackResults()),
			func(s string) bool { return browser.HandBackResult(s).Valid() }},
	}
	candidates := []string{"", "Mouse", "shift", "alt", "told", "dblclick", "back ", "applied", "Space", "enter",
		"F13", "F0", "KeyAA", "Keya", "Digit10", "Digit", "a", "1", "pasted", "IME", "hold", "Spacebar", "Done",
		"couldn't", "IntlBackslash", "Numpad7", "NumpadDecimal", "NumpadEnter", "slash", "/"}
	for _, l := range lists {
		candidates = append(candidates, l.list...)
	}
	for name, l := range lists {
		if len(l.list) == 0 {
			t.Errorf("%s list nothing", name)
		}
		for _, v := range candidates {
			if got, want := l.valid(v), slices.Contains(l.list, v); got != want {
				t.Errorf("%s: %q is valid %v, want %v as the list says", name, v, got, want)
			}
		}
	}
}

// strs is a list of a string type's values as strings.
func strs[S ~string](list []S) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}

// A BATCH IS QUEUED AS A COMMAND CARRYING IT WHOLE: a batch queued for an
// epoch is a command of kind batch naming the batch's seq, boot and events,
// each event with exactly the members its kind sets, a point at 0 included,
// since 0 is a point, and a typing event's key, code, text, a space's Shift
// and field among them; and an ended command carries no member of a batch's.
//
// Mutations, each red: send a batch's members on an ended; leave a batch's
// events out.
func TestABatchIsQueuedAsACommandCarryingItWhole(t *testing.T) {
	t.Parallel()
	zero, y := 0.0, 12.5
	batch := browser.Batch{Seq: 3, Boot: "0123456789abcdef", Events: []browser.Event{
		{Kind: browser.EventMouse, Action: string(browser.MouseClick), X: &zero, Y: &y, Button: browser.ButtonLeft,
			Clicks: 2, Modifiers: []browser.Modifier{browser.ModifierShift},
			Frame: &browser.FrameRef{Boot: "0123456789abcdef", Seq: 9}},
		{Kind: browser.EventSelect, Select: "s1", Value: "de"},
		{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyTab},
		{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeKeyA,
			Modifiers: []browser.Modifier{browser.ModifierControl}},
		{Kind: browser.EventText, Text: "é\t嗨", Source: browser.SourceIME},
		{Kind: browser.EventText, Text: " ", Source: browser.SourceTyped,
			Modifiers: []browser.Modifier{browser.ModifierShift}},
		{Kind: browser.EventConfirmField, Field: "d2"},
		{Kind: browser.EventDialog, Dialog: "d2", Action: string(browser.DialogAccept), Text: "an answer"},
		{Kind: browser.EventCopy},
		{Kind: browser.EventRelease},
	}}
	got, err := json.Marshal(batch.Command(2))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"seq":0,"kind":"batch","epoch":2,"words":"","batch":3,"boot":"0123456789abcdef","events":[` +
		`{"kind":"mouse","action":"click","x":0,"y":12.5,"button":"left","clicks":2,"modifiers":["Shift"],` +
		`"frame":{"boot":"0123456789abcdef","seq":9}},{"kind":"select","select":"s1","value":"de"},` +
		`{"kind":"key","action":"down","key":"Tab"},` +
		`{"kind":"key","action":"press","modifiers":["Control"],"code":"KeyA"},` +
		`{"kind":"text","text":"é\t嗨","source":"ime"},` +
		`{"kind":"text","modifiers":["Shift"],"text":" ","source":"typed"},{"kind":"confirm_field","field":"d2"},` +
		`{"kind":"dialog","action":"accept","text":"an answer","dialog":"d2"},{"kind":"copy"},` +
		`{"kind":"release"}]}`
	if string(got) != want {
		t.Errorf("the batch's command is\n%s, want\n%s", got, want)
	}
	ended, err := json.Marshal(browser.Command{Seq: 1, Kind: browser.CommandEnded, Epoch: 2, Words: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"seq":1,"kind":"ended","epoch":2,"words":"w"}`; string(ended) != want {
		t.Errorf("an ended command is %s, want %s", ended, want)
	}
}
