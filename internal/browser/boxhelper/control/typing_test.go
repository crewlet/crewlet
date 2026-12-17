package control_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// typingPage is a browser_evaluate function that lays out a text input #name
// at 20, 20, a textarea #notes at 20, 80 and a password field #pin at 20,
// 200, each 300 wide, #pin labelled at 340, 205, 80 by 20, and focuses focus:
// at each input a field beacons its id, how many keys went down on the page
// so far, and its value; and Control-K, the page's own shortcut, and
// PageDown, its own answer to a key, focus #pin.
func typingPage(focus string) string {
	return `() => {
		const at = (top, height) => 'position:absolute;left:20px;width:300px;top:' + top + 'px;height:' + height + 'px'
		document.body.innerHTML = '<input id=name style="' + at(20, 30) + '"><textarea id=notes style="' +
			at(80, 80) + '"></textarea><input id=pin type=password style="' + at(200, 30) + '">' +
			'<label for=pin style="position:absolute;left:340px;top:205px;width:80px;height:20px">PIN</label>'
		let downs = 0
		addEventListener('keydown', () => downs++, true)
		addEventListener('keydown', (e) => (e.ctrlKey && e.code === 'KeyK' || e.key === 'PageDown') &&
			document.getElementById('pin').focus())
		for (const f of document.querySelectorAll('input, textarea')) {
			f.addEventListener('input', () => fetch('/beacon/' + f.id + '-' + downs + '-' + encodeURIComponent(f.value)))
		}
		document.getElementById('` + focus + `').focus()
		return 'armed'
	}`
}

// awaitBeacon waits for the page's beacon want, among a page's beacons in
// flight together in any order, failing t where none comes within the
// page's bound.
func awaitBeacon(t *testing.T, page *boxhelpertest.HeldPage, want string) {
	t.Helper()
	for got := page.Beacons(1); !slices.Contains(got, want); got = page.Beacons(len(got) + 1) {
	}
}

// typingOn is a panel of env whose page is typingPage, focus focused, under
// a held hold, and the newest frame of its tab.
func typingOn(t *testing.T, env boxhelpertest.Env, focus string) (*panel, browser.FrameMeta) {
	t.Helper()
	c := panelOn(t, env, boxhelpertest.Options{})
	acted(t, c.model.Call("browser_evaluate", map[string]any{"function": typingPage(focus)}), "the fields")
	c.take(t, 30_000)
	return c, c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
}

// COMMITTED TEXT ARRIVES WHOLE WHATEVER THE LAYOUT: a person's accented
// letter and a character of a script, each as an input method commits it,
// an emoji typed, and a pasted line holding a TAB and a line feed reach a
// textarea as they were committed, inserted whole, so no key goes down on the
// page for them and no layout of the box's reads them. On each pin with its
// Node.
//
// Mutation: send text as key presses.
func TestCommittedTextArrivesWholeWhateverTheLayout(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := typingOn(t, env, "notes")
		events := []browser.Event{
			{Kind: browser.EventText, Text: "é", Source: browser.SourceIME},
			{Kind: browser.EventText, Text: "嗨", Source: browser.SourceIME},
			typed("\U0001F642"),
			{Kind: browser.EventText, Text: "line\tone\nline two", Source: browser.SourcePaste},
		}
		ok(t, "the committed text", c.apply(t, f, events...), len(events))
		awaitBeacon(t, c.page, "notes-0-é嗨\U0001F642line\tone\nline two")
	})
}

// focusPage is a browser_evaluate function that lays out a text input #name
// at 20, 20, which it focuses, a popup select #menu at 20, 70 after it in the
// tab order, a password field #pin at 20, 170, a button #go at 20, 220 and a
// checkbox #box at 20, 270, each 200 by 30; at each press, a button #mark at
// 400, 20 beacons how many it has had, the keys that went down on the page so
// far, the id of the element focused before it, and #name's and #pin's
// values.
const focusPage = `() => {
	const at = (top) => 'position:absolute;left:20px;width:200px;height:30px;top:' + top + 'px'
	document.body.innerHTML = '<input id=name style="' + at(20) + '"><select id=menu style="' + at(70) +
		'"><option>one</option><option>two</option></select><input id=pin type=password style="' + at(170) +
		'"><button id=go style="' + at(220) + '">go</button><input id=box type=checkbox style="' + at(270) + '">' +
		'<button id=mark style="position:absolute;left:400px;top:20px;width:80px;height:30px">mark</button>'
	const value = (id) => encodeURIComponent(document.getElementById(id).value)
	const keys = []
	addEventListener('keydown', (e) => keys.push(e.key), true)
	let marks = 0
	document.getElementById('mark').addEventListener('mousedown', () => fetch('/beacon/mark-' + ++marks + '-' +
		keys.join('.') + '-' + document.activeElement.id + '-' + value('name') + '-' + value('pin')))
	document.getElementById('name').focus()
	return 'armed'
}`

// TEXT REACHES NO FIELD THE FOCUS LEFT: text a person types once a click
// took the focus from a password field to a button, or from a text field to
// a checkbox, or a Tab took it on to a popup select, changes no field and
// leaves the focus where it went, though the browser commits inserted text at
// the selection those fields kept: once the person's word names the page's
// document, it goes as its keys, which the page sees and which commit nothing
// there. On each pin with its Node.
//
// Mutations, each red: insert text wherever the guard lets it reach; press
// it there unasked.
func TestTextReachesNoFieldTheFocusLeft(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": focusPage}), "the fields")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		name, tab := clickAt(120, 35), pressed(browser.KeyTab)
		keys := ""
		for i, step := range []struct {
			what   string
			focus  []browser.Event
			key    string
			keys   string
			marked string
		}{
			{"text once a click took the focus from #pin to a button", []browser.Event{clickAt(120, 185),
				clickAt(120, 235)}, "x", "x", "go--"},
			{"text once a click took it from #name to a checkbox", []browser.Event{name, clickAt(30, 285)}, "y",
				".y", "box--"},
			{"text once a Tab took it from #name to a popup select", []browser.Event{name, tab}, "z", ".Tab.z",
				"menu--"},
		} {
			events := append(slices.Clone(step.focus), typed(step.key))
			if i == 0 {
				doc := askedFor(t, step.what+" before the person's word", c.apply(t, f, events...), len(step.focus),
					docID)
				events = append(slices.Clone(step.focus), word(doc), typed(step.key))
			}
			ok(t, step.what, c.apply(t, f, events...), len(events))
			keys += step.keys
			ok(t, "a press on #mark after "+step.what, c.apply(t, f, clickAt(440, 35)), 1)
			awaitBeacon(t, c.page, "mark-"+strconv.Itoa(i+1)+"-"+keys+"-"+step.marked)
		}
	})
}

// THE GUARD READS THE FIELD AGAIN ONCE THE FOCUS MAY MOVE: a Tab from a
// textarea, a click, a shortcut the page answers, a press on the password
// field's label let go by its release or by a release event, where the
// browser clicks the label, and a PageDown the page answers by focusing it,
// each in a batch of its own, move the focus from a safe field to a password
// field, and the text after each is refused sensitive_field, the text before
// it typed: a finding is kept only until an event that may move the focus,
// for text until any the page heard. On each pin with its Node.
//
// Mutations, each red: keep the finding through a batch; keep it past a key
// under Control; past a release; past a release event; for text past a key.
func TestTheGuardReadsTheFieldAgainOnceTheFocusMayMove(t *testing.T) {
	shortcut := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeKeyK,
		Modifiers: []browser.Modifier{browser.ModifierControl}}
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := typingOn(t, env, "notes")
		refusedAt(t, "the text after a Tab into the password field", c.apply(t, f, typed("a"),
			pressed(browser.KeyTab), typed("b")), 2, browser.RefusedSensitiveField)
		refusedAt(t, "the text after a click into it", c.apply(t, f, clickAt(100, 35), typed("a"),
			clickAt(100, 215), typed("b")), 3, browser.RefusedSensitiveField)
		refusedAt(t, "the text after the page's shortcut into it", c.apply(t, f, clickAt(100, 35), typed("c"),
			shortcut, typed("d")), 3, browser.RefusedSensitiveField)
		label := func(action browser.MouseAction) browser.Event {
			return pointAt(action, browser.ButtonLeft, 380, 215)
		}
		refusedAt(t, "the text after a release on its label", c.apply(t, f, clickAt(100, 35),
			label(browser.MouseDown), pressed(browser.KeyArrowLeft), label(browser.MouseUp), typed("e")), 4,
			browser.RefusedSensitiveField)
		refusedAt(t, "the text after a release event let go of a press on its label", c.apply(t, f,
			clickAt(100, 35), label(browser.MouseDown), pressed(browser.KeyArrowLeft),
			browser.Event{Kind: browser.EventRelease}, typed("e")), 4, browser.RefusedSensitiveField)
		refusedAt(t, "the text after a key the page answered by focusing it", c.apply(t, f, clickAt(100, 35),
			typed("f"), pressed(browser.KeyPageDown), typed("g")), 3, browser.RefusedSensitiveField)
		if got := c.beaconed(0, 4); !slices.Equal(got, []string{"name-1-a", "name-1-ac", "name-5-acf", "notes-0-a"}) {
			t.Errorf("the fields took %q, want the text before each move alone", got)
		}
	})
}

// copyPage is a browser_evaluate function that lays out a textarea #long at
// 20, 20 holding 2,500 code points, five a line, one of them past the basic
// plane; a text input #empty at 20, 140; a password field #pw at 20, 200,
// its secret selected and focused; a paragraph at 20, 260 whose last word is
// Lovelace, past x 80; a button at 20, 320; a card number's field at 20,
// 380; and at 20, 440 a closed shadow root holding a one-time code's field
// and, at 20, 485, a paragraph whose last word is Hopper, past x 92.
const copyPage = `() => {
	const at = (top, height) => 'position:absolute;left:20px;width:300px;margin:0;top:' + top + 'px;height:' +
		height + 'px'
	document.body.innerHTML = '<textarea id=long style="' + at(20, 100) + '"></textarea><input id=empty style="' +
		at(140, 30) + '"><input id=pw type=password style="' + at(200, 30) + '"><p style="' + at(260, 30) +
		';font:20px monospace">Ada Lovelace</p><button style="' + at(320, 30) + '">button</button>' +
		'<input autocomplete=cc-number value=4111111111111111 style="' + at(380, 30) + ';font:20px monospace">' +
		'<div id=closed style="' + at(440, 80) + '"></div>'
	document.getElementById('closed').attachShadow({ mode: 'closed' }).innerHTML =
		'<input autocomplete=one-time-code value=123456 style="position:absolute;left:0;top:0;width:300px;' +
		'height:30px;font:20px monospace"><p style="position:absolute;left:0;top:45px;margin:0;' +
		'font:20px monospace">Grace Hopper</p>'
	document.getElementById('long').value = 'a\u{1D11E}\tb\n'.repeat(500)
	const pw = document.getElementById('pw')
	pw.value = 'hunter2'
	pw.focus()
	pw.select()
	return 'armed'
}`

// COPY HANDS BACK THE SELECTION BUT NEVER A SECRET: a copy of a password
// field's selection is refused sensitive_field; nothing selected is
// no_selection; a textarea's 2,500 code points, all selected by Control-A,
// come back as the first 2,000, cut by code point, lines and tabs kept,
// marked cut, and again once a click took the focus, its selection kept
// unshown; a word double-clicked, in the document or a closed shadow root,
// comes back whole; a card number's or a closed root's one-time code's,
// left unshown by a click, is refused sensitive_field. Each pin, its Node.
//
// Mutations, each red: copy from any field; cut a copy in UTF-16 units; read
// the document's selection unfollowed; enter no closed root for it; refuse
// every field the focus left.
func TestCopyHandsBackTheSelectionButNeverASecret(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": copyPage}), "the fields")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		refusedAt(t, "a copy of the password field's selection", c.apply(t, f, copied), 0,
			browser.RefusedSensitiveField)
		refusedAt(t, "a copy with nothing selected", c.apply(t, f, clickAt(100, 155), copied), 1,
			browser.RefusedNoSelection)
		selectAll := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeKeyA,
			Modifiers: []browser.Modifier{browser.ModifierControl}}
		o := c.apply(t, f, clickAt(100, 60), selectAll, copied)
		ok(t, "the textarea's copy", o, 3)
		if want := strings.Repeat("a\U0001D11E\tb\n", 400); o.Copied != want || !o.CopiedCut {
			t.Errorf("the textarea's copy handed back %d bytes, cut %t, want its first %d code points, cut",
				len(o.Copied), o.CopiedCut, browser.MaxTextChars)
		}
		o = c.apply(t, f, clickAt(100, 335), copied)
		ok(t, "the textarea's copy once the focus left it", o, 2)
		if want := strings.Repeat("a\U0001D11E\tb\n", 400); o.Copied != want || !o.CopiedCut {
			t.Errorf("the textarea's copy once the focus left it handed back %d bytes, cut %t, want its first %d "+
				"code points, cut", len(o.Copied), o.CopiedCut, browser.MaxTextChars)
		}
		for _, w := range []struct {
			what string
			x, y float64
			want string
		}{
			{"the double-clicked word's copy", 140, 275, "Lovelace"},
			{"the copy of a word double-clicked in a closed root", 140, 497, "Hopper"},
		} {
			o = c.apply(t, f, append(doubleClickAt(w.x, w.y), copied)...)
			ok(t, w.what, o, 5)
			if o.Copied != w.want || o.CopiedCut {
				t.Errorf("%s handed back %q, cut %t, want %s whole", w.what, o.Copied, o.CopiedCut, w.want)
			}
		}
		for _, s := range []struct {
			what string
			x, y float64
		}{
			{"a card number's selection the focus left", 100, 395},
			{"a one-time code's selection, in a closed root, the focus left", 60, 455},
		} {
			refusedAt(t, s.what, c.apply(t, f, append(doubleClickAt(s.x, s.y), clickAt(100, 335), copied)...), 5,
				browser.RefusedSensitiveField)
		}
	})
}

// doubleClickAt is a person's double-click at x, y with the left button.
func doubleClickAt(x, y float64) []browser.Event {
	down := func(clicks int) browser.Event {
		e := pointAt(browser.MouseDown, browser.ButtonLeft, x, y)
		e.Clicks = clicks
		return e
	}
	up := pointAt(browser.MouseUp, browser.ButtonLeft, x, y)
	return []browser.Event{down(1), up, down(2), up}
}
