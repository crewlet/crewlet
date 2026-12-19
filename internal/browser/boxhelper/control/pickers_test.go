package control_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// picker is a date or time input of pickersPage: its id and kind, the top of
// its box, the Tabs from its first segment to its indicator, and keys that
// complete it after a click on that segment, with the value they make.
type picker struct {
	id, kind string
	top      int
	tabs     int
	complete []browser.Event
	value    string
}

// pickers are pickersPage's date and time inputs, 50 px apart from 20, 20. A
// year segment takes more digits than 2026 and a month's month waits after
// 12, so an ArrowRight moves on from each (measured on both pins).
var pickers = []picker{
	{"date", "date", 20, 3, []browser.Event{typed("12252026")}, "2026-12-25"},
	{"time", "time", 70, 3, []browser.Event{typed("1030A")}, "10:30"},
	{"local", "datetime-local", 120, 6, []browser.Event{typed("12252026"), pressed(browser.KeyArrowRight),
		typed("1030A")}, "2026-12-25T10:30"},
	{"month", "month", 170, 2, []browser.Event{typed("12"), pressed(browser.KeyArrowRight), typed("2026")},
		"2026-12"},
	{"week", "week", 220, 2, []browser.Event{typed("512026")}, "2026-W51"},
}

// The places on pickersPage a case presses: a date or time input's first
// segment and indicator, x; #date's label; #fixed's middle; the colour
// input's, its label's text, the ::before that label draws and the button in
// it, x, and their middle; the left of #before and #name, x, and their
// middles; and #menu's middle.
const (
	segmentX   = 34
	indicatorX = 272
	dateLabelX = 320
	dateLabelY = 36
	fixedY     = 288
	colourX    = 60
	shadeX     = 140
	drawnX     = 195
	hintX      = 245
	colourY    = 390
	fieldX     = 100
	beforeY    = 335
	nameY      = 445
	menuX      = 460
)

// middle is the middle of p's box, its segments' and indicator's y.
func (p picker) middle() float64 { return float64(p.top + 18) }

// placed is the style placing an element at left, top, width by height px.
func placed(left, top, width, height int) string {
	return fmt.Sprintf("position:absolute;left:%dpx;top:%dpx;width:%dpx;height:%dpx", left, top, width, height)
}

// pickersPage is a browser_evaluate function that lays out pickers, each 260
// by 32 in a 16 px font, #date labelled at 300, 26; a read-only date input
// #fixed at 20, 270, as large; a text input #before at 20, 320; a colour input
// #colour at 20, 370, 80 by 40, after it in the tab order, labelled at 120,
// 380 by a label drawing a ::before 60 px in, 30 wide, holding a button #hint
// 100 px in; a text input #name at 20, 430, focused, and a popup select #menu
// at 400, 430, 120 by 30, after it. Each input but #before and #name, the
// watched, and #menu beacon their id at each focus and at each ArrowLeft down
// how many seen, their id and the state; the watched their id and value at each
// input, #name its value and the state, #hint its clicks and the state after
// each; a Delete hides #hint. The state: how many of the watched and #menu
// have a picker open, then each watched one's value after a |.
func pickersPage() string {
	var html strings.Builder
	for _, p := range pickers {
		html.WriteString(`<input id=` + p.id + ` type=` + p.kind + ` style="` + placed(20, p.top, 260, 32) +
			`;font:16px sans-serif">`)
	}
	html.WriteString(`<label for=date style="` + placed(300, 26, 80, 20) + `">when</label>` +
		`<input id=fixed type=date readonly style="` + placed(20, 270, 260, 32) + `;font:16px sans-serif">` +
		`<input id=before style="` + placed(20, 320, 300, 30) + `">` +
		`<input id=colour type=color style="` + placed(20, 370, 80, 40) + `">` +
		`<style>#shade::before{content:"";background:#888;` + placed(60, 0, 30, 20) + `}</style>` +
		`<label id=shade for=colour style="` + placed(120, 380, 160, 20) + `">shade` +
		`<button id=hint type=button style="` + placed(100, 0, 50, 20) + `">?</button></label>` +
		`<input id=name style="` + placed(20, 430, 300, 30) + `">` +
		`<select id=menu style="` + placed(400, 430, 120, 30) + `"><option value=one>one</option>` +
		`<option value=two>two</option></select>`)
	return `() => {
		document.body.innerHTML = ` + strconv.Quote(html.String()) + `
		const beacon = (what) => fetch('/beacon/' + encodeURIComponent(what))
		const watched = [...document.querySelectorAll('input:not(#before):not(#name)')]
		const keyed = [...watched, document.getElementById('menu')]
		const state = () => '-' + keyed.filter((f) => f.matches(':open')).length +
			watched.map((f) => '|' + f.value).join('')
		let lefts = 0
		for (const f of watched) f.addEventListener('input', () => beacon(f.id + '-' + f.value))
		for (const f of keyed) {
			f.addEventListener('focus', () => beacon('focus-' + f.id))
			f.addEventListener('keydown', (e) => {
				if (e.key === 'ArrowLeft') beacon('left-' + ++lefts + '-' + f.id + state())
			})
		}
		const name = document.getElementById('name')
		name.addEventListener('input', () => beacon('name-' + name.value + state()))
		let hints = 0
		const hint = document.getElementById('hint')
		hint.addEventListener('click', () => setTimeout(() => beacon('hint-' + ++hints + state())))
		document.addEventListener('keydown', (e) => {
			if (e.key === 'Delete') hint.style.display = 'none'
		})
		name.focus()
		return 'armed'
	}`
}

// quiet is pickersPage's state with no picker open and none set: the colour
// input's own black.
var quiet = "-0" + strings.Repeat("|", len(pickers)+1) + "|#000000"

// pickersOn is a panel of env whose page is pickersPage.
func pickersOn(t *testing.T, env boxhelpertest.Env) *panel {
	t.Helper()
	c := panelOn(t, env, boxhelpertest.Options{})
	acted(t, c.model.Call("browser_evaluate", map[string]any{"function": pickersPage()}), "the pickers")
	return c
}

// taken takes a hold of the panel's next epoch and answers the newest frame
// of its tab: a case taking one for each part stays within a hold's 30 s and
// points on a frame among the last the box keeps.
func (c *panel) taken(t *testing.T) browser.FrameMeta {
	t.Helper()
	c.take(t, 30_000)
	return c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
}

// A PRESS THAT WOULD OPEN A HIDDEN PICKER IS REFUSED: a left click on each
// date and time kind's indicator, on a colour input, its label's text or a
// ::before the label draws is refused picker_hidden: #name keeps the focus and
// takes the next letter, no picker open and no value set. One on a read-only
// date's indicator, #date's label, #time's first segment or a button in the
// colour input's label opens none and is dispatched, as the field it focuses
// or the button beacons. On each pin with its Node.
//
// Mutations, each red: dispatch a press on an indicator, a colour input or its
// label; refuse every press on a date or time input, or on a read-only date's
// indicator; read every label's press as a colour input's, a label's button's
// as the label's, a pseudo-element's as on no element.
func TestAPressThatWouldOpenAHiddenPickerIsRefused(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := pickersOn(t, env)
		f := c.taken(t)
		letters := ""
		refused := func(what string, x, y float64) {
			t.Helper()
			refusedAt(t, what, c.apply(t, f, clickAt(x, y)), 0, browser.RefusedPickerHidden)
			letters += "a"
			ok(t, "#name's letter after "+what, c.apply(t, f, typed("a")), 1)
			awaitBeacon(t, c.page, "name-"+letters+quiet)
		}
		for _, p := range pickers {
			refused("a click on #"+p.id+"'s indicator", indicatorX, p.middle())
		}
		refused("a click on the colour input", colourX, colourY)
		refused("a click on the colour input's label", shadeX, colourY)
		refused("a click on the ::before the colour input's label draws", drawnX, colourY)
		lefts := 0
		dispatched := func(what string, x, y float64, focused string) {
			t.Helper()
			ok(t, what, c.apply(t, f, clickAt(x, y)), 1)
			lefts++
			ok(t, "an ArrowLeft after "+what, c.apply(t, f, pressed(browser.KeyArrowLeft)), 1)
			awaitBeacon(t, c.page, "left-"+strconv.Itoa(lefts)+"-"+focused+quiet)
		}
		dispatched("a click on #fixed's indicator", indicatorX, fixedY, "fixed")
		dispatched("a click on #date's label", dateLabelX, dateLabelY, "date")
		dispatched("a click on #time's first segment", segmentX, pickers[1].middle(), "time")
		ok(t, "a click on the button in the colour input's label", c.apply(t, f, clickAt(hintX, colourY)), 1)
		awaitBeacon(t, c.page, "hint-1"+quiet)
	})
}

// A PRESS IN A COLOUR INPUT'S LABEL OPENS NO PICKER WHEREVER IT IS LET GO: a
// left press on the button in its label waits for its release, since one let
// go elsewhere in the label has the browser click the label, opening the
// picker. Let go on the label's text, it is refused picker_hidden, nothing
// sent, #name keeping the focus, and a release event lets go of nothing. Let
// go on the colour input or #hint, the press is sent first, focusing #hint, no
// picker open, kept across a move or a key on a page nothing was held on; with
// #hint gone by then, it is never sent. On each pin with its Node.
//
// Mutations, each red: send the press at once; refuse no release, or every
// one; never send it; read the release's element for the click's; keep it
// past a release event; drop it at a first move or key; miss #hint gone.
func TestAPressInAColourInputsLabelOpensNoPickerWhereverItIsLetGo(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := pickersOn(t, env)
		f := c.taken(t)
		down := pointAt(browser.MouseDown, browser.ButtonLeft, hintX, colourY)
		up := func(x float64) browser.Event { return pointAt(browser.MouseUp, browser.ButtonLeft, x, colourY) }
		backToName := clickAt(fieldX, nameY)
		ok(t, "the hold's first press, on #hint, a move and its release there", c.apply(t, f, down,
			pointAt(browser.MouseMove, "", hintX+2, colourY), up(hintX+2), backToName), 4)
		awaitBeacon(t, c.page, "hint-1"+quiet)
		ok(t, "a release event", c.apply(t, f, browser.Event{Kind: browser.EventRelease}), 1)
		ok(t, "a press on #hint after it, a key and its release there", c.apply(t, f, down,
			pressed(browser.KeyArrowLeft), up(hintX), backToName), 4)
		awaitBeacon(t, c.page, "hint-2"+quiet)
		ok(t, "a press on #hint", c.apply(t, f, down), 1)
		refusedAt(t, "its release on the label's text", c.apply(t, f, up(shadeX)), 0, browser.RefusedPickerHidden)
		ok(t, "#name's letter after it", c.apply(t, f, typed("a")), 1)
		awaitBeacon(t, c.page, "name-a"+quiet)
		ok(t, "a press on #hint, a move to the label's text, the release event and a release there",
			c.apply(t, f, down, pointAt(browser.MouseMove, "", shadeX, colourY),
				browser.Event{Kind: browser.EventRelease}, up(shadeX)), 4)
		ok(t, "#name's letter after them", c.apply(t, f, typed("a")), 1)
		awaitBeacon(t, c.page, "name-aa"+quiet)
		ok(t, "a press on #hint let go on the colour input", c.apply(t, f, down, up(colourX)), 2)
		ok(t, "an Enter on #hint", c.apply(t, f, pressed(browser.KeyEnter)), 1)
		awaitBeacon(t, c.page, "hint-3"+quiet)
		ok(t, "a press on #hint let go there", c.apply(t, f, down, up(hintX)), 2)
		awaitBeacon(t, c.page, "hint-4"+quiet)
		ok(t, "a press on #hint, the Delete that hides it and the release where it was", c.apply(t, f, down,
			pressed(browser.KeyDelete), up(hintX)), 3)
		ok(t, "#name's letter after it", c.apply(t, f, backToName, typed("a")), 2)
		awaitBeacon(t, c.page, "name-aaa"+quiet)
	})
}

// slottedPage is a browser_evaluate function that lays out a host whose open
// shadow root holds a colour input #c at 20, 20, 80 by 40, and a label for it
// at 20, 70, 300 by 20 in a 16 px font, its own text first, the host's span
// #lent slotted 100 px in and its button #lends 200 px in; and a text input
// #name at 20, 130, which it focuses and which beacons its value, whether #c's
// picker is open and #c's value at each input.
func slottedPage() string {
	host := `<div id=host style="position:absolute;left:0;top:0"><span id=lent>lent</span>` +
		`<button id=lends type=button slot=b>?</button></div><input id=name style="` + placed(20, 130, 300, 30) + `">`
	root := `<input id=c type=color style="` + placed(20, 20, 80, 40) + `">` +
		`<label for=c style="` + placed(20, 70, 300, 20) + `;font:16px sans-serif">own` +
		`<span style="position:absolute;left:100px"><slot></slot></span>` +
		`<span style="position:absolute;left:200px"><slot name=b></slot></span></label>`
	return `() => {
		document.body.innerHTML = ` + strconv.Quote(host) + `
		const shadow = document.getElementById('host').attachShadow({ mode: 'open' })
		shadow.innerHTML = ` + strconv.Quote(root) + `
		const c = shadow.getElementById('c')
		const name = document.getElementById('name')
		name.addEventListener('input', () =>
			fetch('/beacon/' + encodeURIComponent(name.value + '-' + c.matches(':open') + '|' + c.value)))
		name.focus()
		return 'armed'
	}`
}

// CONTENT SLOTTED INTO A COLOUR INPUT'S LABEL OPENS NO PICKER: in an open
// shadow root, a click on a span slotted into the label is refused
// picker_hidden as one on the label is, since the browser's click runs
// through the slot to the label, and a press on a button slotted there is
// held back, its release on the label's own text refused; #name keeps the
// focus, no picker open. On each pin with its Node.
//
// Mutation: read a node's parent as its parent node, never its slot.
func TestContentSlottedIntoAColourInputsLabelOpensNoPicker(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": slottedPage()}), "the label")
		f := c.taken(t)
		refusedAt(t, "a click on #lent", c.apply(t, f, clickAt(130, 80)), 0, browser.RefusedPickerHidden)
		ok(t, "#name's letter after it", c.apply(t, f, typed("a")), 1)
		awaitBeacon(t, c.page, "a-false|#000000")
		ok(t, "a press on #lends", c.apply(t, f, pointAt(browser.MouseDown, browser.ButtonLeft, 230, 80)), 1)
		refusedAt(t, "its release on the label's own text", c.apply(t, f,
			pointAt(browser.MouseUp, browser.ButtonLeft, 30, 80)), 0, browser.RefusedPickerHidden)
		ok(t, "#name's letter after it", c.apply(t, f, typed("b")), 1)
		awaitBeacon(t, c.page, "ab-false|#000000")
	})
}

// colourFrame is a page of the other site holding a colour input #c at 20,
// 20, 80 by 40, a label for it at 20, 70, 300 by 20 in a 16 px font, its own
// text first and a button 200 px in, and a text input #name at 20, 120,
// which beacons its value, whether #c's picker is open and #c's value at each
// input.
const colourFrame = `<!doctype html><style>body{margin:0} *{position:absolute}</style>
<input id=c type=color style="left:20px;top:20px;width:80px;height:40px">
<label for=c style="left:20px;top:70px;width:300px;height:20px;font:16px sans-serif">own<button type=button
	style="left:200px;top:0;width:40px;height:20px">?</button></label>
<input id=name style="left:20px;top:120px;width:300px;height:30px">
<script>
const c = document.getElementById('c'), name = document.getElementById('name')
name.addEventListener('input', () =>
	fetch('/beacon/' + encodeURIComponent(name.value + '-' + c.matches(':open') + '|' + c.value)))
</script>`

// framingPage is a page framing colourFrame on the other site, #oop, at 20,
// 20, 400 by 200, unbordered.
func framingPage(other string) string {
	return `<!doctype html><title>Framing</title><style>body{margin:0}</style>
<iframe id=oop src="` + other + `colourframe" onload="this.dataset.loaded = 1"
	style="position:absolute;left:20px;top:20px;width:400px;height:200px;border:0"></iframe>`
}

// A PRESS IN A COLOUR INPUT'S LABEL IN ANOTHER PROCESS'S FRAME OPENS NO
// PICKER: in a frame of the other site, drawn in a process of its own, a
// press on the button in a colour input's label is held back and its release
// on the label's own text refused picker_hidden, as in the top document,
// though each of the two points is read on a session of the frame's own;
// the frame's #name keeps the focus, no picker open. On each pin with its
// Node.
//
// Mutation: read the two points in one frame only where one session read
// both.
func TestAPressInAColourInputsLabelInAnotherProcesssFrameOpensNoPicker(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/colourframe", colourFrame)
		c.page.Serve("/framing", framingPage(c.page.Other()))
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "framing"}), "the framing page")
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": oopLoaded}), "the other site's frame")
		f := c.taken(t)
		ok(t, "a click on the frame's #name and a letter", c.apply(t, f, clickAt(100, 155), typed("a")), 2)
		awaitBeacon(t, c.page, "a-false|#000000")
		ok(t, "a press on the button in the frame's label",
			c.apply(t, f, pointAt(browser.MouseDown, browser.ButtonLeft, 250, 100)), 1)
		refusedAt(t, "its release on the label's own text", c.apply(t, f,
			pointAt(browser.MouseUp, browser.ButtonLeft, 50, 100)), 0, browser.RefusedPickerHidden)
		ok(t, "#name's letter after it", c.apply(t, f, typed("b")), 1)
		awaitBeacon(t, c.page, "ab-false|#000000")
	})
}

// A KEY THAT WOULD OPEN A HIDDEN PICKER IS REFUSED, AND NO OTHER: on a date or
// time input's segments Alt+ArrowDown, F4 and a space, typed or Space under
// Alt, Control or Meta; on its indicator Enter but under those, and a space;
// on the colour input that Enter and a space as on the segments; on a popup
// select, Tabbed to or offered, Alt+ArrowDown or ArrowUp, F4 but under Alt or
// Control, Enter as on the indicator, held down too, and a space typed: each,
// others held too, is refused picker_hidden. The near misses (Space under
// those on the indicator and the select among them), a read-only date's keys
// and #name's are applied, no picker opened. On each pin with its Node.
// Mutations, each red: apply every key; read the focus as on the segments
// anywhere in the input; refuse #name's keys, a near miss, or F4 on a select
// under Control; name a read-only date's picker, or no popup select's.
func TestAKeyThatWouldOpenAHiddenPickerIsRefused(t *testing.T) {
	alt, shift, control, meta := browser.ModifierAlt, browser.ModifierShift, browser.ModifierControl,
		browser.ModifierMeta
	spaces := []browser.Event{spaceUnder(control), spaceUnder(alt, shift), spaceUnder(meta)}
	onSegments := slices.Concat([]browser.Event{pressed(browser.KeyArrowDown, alt),
		pressed(browser.KeyArrowDown, alt, shift), pressed(browser.KeyF4), pressed(browser.KeyF4, control),
		typed(" ")}, spaces)
	onIndicator := []browser.Event{pressed(browser.KeyEnter), pressed(browser.KeyEnter, shift), typed(" ")}
	onColour := slices.Concat([]browser.Event{pressed(browser.KeyEnter), pressed(browser.KeyEnter, shift),
		typed(" ")}, spaces)
	onMenu := []browser.Event{pressed(browser.KeyArrowDown, alt), pressed(browser.KeyArrowUp, alt, control),
		pressed(browser.KeyF4), pressed(browser.KeyF4, shift, meta), pressed(browser.KeyEnter),
		pressed(browser.KeyEnter, shift), {Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyEnter},
		typed(" ")}
	nearSegments := []browser.Event{pressed(browser.KeyEnter), pressed(browser.KeyArrowDown, control)}
	near := []browser.Event{pressed(browser.KeyArrowDown, alt), pressed(browser.KeyF4), pressed(browser.KeyEnter, control)}
	nearIndicator := slices.Concat(near, spaces)
	nearMenu := slices.Concat([]browser.Event{pressed(browser.KeyArrowDown), pressed(browser.KeyArrowUp, meta),
		pressed(browser.KeyF4, control), pressed(browser.KeyEnter, control), pressed(browser.KeyEnter, meta)}, spaces)
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := pickersOn(t, env)
		var f browser.FrameMeta
		lefts := 0
		// each sends each of keys after focus, refused picker_hidden where
		// refuse says, else applied, and then an ArrowLeft, which the field
		// beacons, no picker open and no value set.
		each := func(id, where string, focus, keys []browser.Event, refuse bool) {
			t.Helper()
			for _, key := range keys {
				what := describeKey(key) + " on " + where
				o := c.apply(t, f, append(slices.Clone(focus), key)...)
				if refuse {
					refusedAt(t, what, o, len(focus), browser.RefusedPickerHidden)
				} else {
					ok(t, what, o, len(focus)+1)
				}
				lefts++
				ok(t, "an ArrowLeft after "+what, c.apply(t, f, pressed(browser.KeyArrowLeft)), 1)
				awaitBeacon(t, c.page, "left-"+strconv.Itoa(lefts)+"-"+id+quiet)
			}
		}
		for _, p := range pickers {
			f = c.taken(t)
			segment := []browser.Event{clickAt(segmentX, p.middle())}
			each(p.id, "#"+p.id+"'s segments", segment, onSegments, true)
			each(p.id, "#"+p.id+"'s segments", segment, nearSegments, false)
			tabs := slices.Clone(segment)
			for range p.tabs {
				tabs = append(tabs, pressed(browser.KeyTab))
			}
			each(p.id, "#"+p.id+"'s indicator", tabs, onIndicator, true)
			each(p.id, "#"+p.id+"'s indicator", tabs, nearIndicator, false)
		}
		f = c.taken(t)
		fromBefore := []browser.Event{clickAt(fieldX, beforeY), pressed(browser.KeyTab)}
		each("colour", "the colour input", fromBefore, onColour, true)
		each("colour", "the colour input", fromBefore, near, false)
		each("fixed", "a read-only date's segments", []browser.Event{clickAt(segmentX, fixedY)}, onSegments, false)
		f = c.taken(t)
		fromName := []browser.Event{clickAt(fieldX, nameY), pressed(browser.KeyTab)}
		each("menu", "the popup select", fromName, onMenu, true)
		each("menu", "the popup select", fromName, nearMenu, false)
		each("menu", "the popup select offered", []browser.Event{clickAt(menuX, nameY)}, onMenu[:1], true)
		f = c.taken(t)
		for _, key := range slices.Concat(onSegments, onIndicator, onColour, onMenu) {
			ok(t, describeKey(key)+" on #name", c.apply(t, f, clickAt(fieldX, nameY), key), 2)
		}
	})
}

// describeKey names a key or text event for a case's message.
func describeKey(e browser.Event) string {
	if e.Kind == browser.EventText {
		return "text " + strconv.Quote(e.Text)
	}
	var mods []string
	for _, m := range e.Modifiers {
		mods = append(mods, string(m))
	}
	key := string(e.Key)
	if key == "" {
		key = string(e.Code)
	}
	return e.Action + " " + strings.Join(append(mods, key), "+")
}

// spaceUnder is Space pressed by its place under mods, a shortcut's key.
func spaceUnder(mods ...browser.Modifier) browser.Event {
	return browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeSpace,
		Modifiers: mods}
}

// A DATE OR TIME IS TYPED WHERE ITS PICKER IS NOT DRAWN: a person's click on
// a date, time, datetime-local, month or week input's first segment focuses
// it, and their keys complete it, text typed key by key, since its segments
// take no inserted text on either pin, and an ArrowRight on from a segment
// that waits for more: the page reads its value. On each pin with its Node.
//
// Mutation: insert a date's digits whole.
func TestADateOrTimeIsTypedWhereItsPickerIsNotDrawn(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := pickersOn(t, env)
		f := c.taken(t)
		for _, p := range pickers {
			events := append([]browser.Event{clickAt(segmentX, p.middle())}, p.complete...)
			ok(t, "#"+p.id+"'s keys", c.apply(t, f, events...), len(events))
			awaitBeacon(t, c.page, p.id+"-"+p.value)
		}
	})
}

// A KEY THAT OPENS A HIDDEN PICKER IS REFUSED BEFORE ANYTHING IS PRESSED:
// where the guard names the focused field's picker, each key that opens it,
// named or by its place (Space), pressed or held down, others held too, and
// text holding a space, is refused picker_hidden, the page called for nothing
// but the guard's check, not even a modifier, nor the person's word asked on a
// colour input's or a select's document. The same keys let go, the near misses
// and every key and a space in a text field are applied. On the probe, over
// stand-ins, on each Node. Mutations, each red: apply every key; refuse a key
// let go; refuse Enter under Alt, Control or Meta; press the modifiers before
// the refusal; ask for the word on a colour input's or a select's space first;
// refuse a space in a text field; refuse F4 on a select under Alt or Control;
// read a key by its name alone.
func TestAKeyThatOpensAHiddenPickerIsRefusedBeforeAnythingIsPressed(t *testing.T) {
	alt, shift, control, meta := browser.ModifierAlt, browser.ModifierShift, browser.ModifierControl,
		browser.ModifierMeta
	key := func(action browser.KeyAction, k browser.NamedKey, mods ...browser.Modifier) browser.Event {
		return browser.Event{Kind: browser.EventKey, Action: string(action), Key: k, Modifiers: mods}
	}
	type on struct {
		picker string
		e      browser.Event
	}
	refused := []on{
		{"calendar", pressed(browser.KeyArrowDown, alt)},
		{"calendar", key(browser.KeyDown, browser.KeyArrowDown, alt, shift)},
		{"calendar", pressed(browser.KeyArrowDown, alt, control, meta)},
		{"calendar", pressed(browser.KeyF4)},
		{"calendar", key(browser.KeyDown, browser.KeyF4, control)},
		{"calendar", pressed(browser.KeyF4, alt, control, meta, shift)},
		{"calendar", typed("12 25")},
		{"indicator", pressed(browser.KeyEnter)},
		{"indicator", key(browser.KeyDown, browser.KeyEnter, shift)},
		{"indicator", typed("12 25")},
		{"colour", pressed(browser.KeyEnter)},
		{"colour", key(browser.KeyDown, browser.KeyEnter, shift)},
		{"colour", typed(" ")},
		{"calendar", spaceUnder(control)},
		{"calendar", spaceUnder(alt, shift)},
		{"colour", spaceUnder(meta)},
		{"colour", browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Code: browser.CodeSpace,
			Modifiers: []browser.Modifier{control}}},
		{"menu", pressed(browser.KeyArrowDown, alt)},
		{"menu", key(browser.KeyDown, browser.KeyArrowUp, alt, control)},
		{"menu", pressed(browser.KeyF4)},
		{"menu", pressed(browser.KeyF4, shift, meta)},
		{"menu", pressed(browser.KeyEnter)},
		{"menu", key(browser.KeyDown, browser.KeyEnter, shift)},
		{"menu", typed("a b")},
	}
	applied := []on{
		{"calendar", key(browser.KeyUp, browser.KeyArrowDown, alt)},
		{"calendar", key(browser.KeyUp, browser.KeyF4)},
		{"calendar", pressed(browser.KeyArrowDown)},
		{"calendar", pressed(browser.KeyArrowDown, control)},
		{"calendar", pressed(browser.KeyArrowUp, alt)},
		{"calendar", pressed(browser.KeyEnter)},
		{"calendar", typed("1225")},
		{"indicator", pressed(browser.KeyArrowDown, alt)},
		{"indicator", pressed(browser.KeyF4)},
		{"indicator", pressed(browser.KeyEnter, alt)},
		{"indicator", pressed(browser.KeyEnter, control, shift)},
		{"indicator", pressed(browser.KeyEnter, meta)},
		{"indicator", key(browser.KeyUp, browser.KeyEnter)},
		{"indicator", typed("1225")},
		{"colour", key(browser.KeyUp, browser.KeyEnter)},
		{"colour", pressed(browser.KeyEnter, meta)},
		{"colour", pressed(browser.KeyArrowDown, alt)},
		{"colour", pressed(browser.KeyF4)},
		{"menu", pressed(browser.KeyArrowDown)},
		{"menu", pressed(browser.KeyArrowUp, meta)},
		{"menu", pressed(browser.KeyF4, alt)},
		{"menu", pressed(browser.KeyF4, control, shift)},
		{"menu", pressed(browser.KeyEnter, control)},
		{"menu", key(browser.KeyUp, browser.KeyArrowDown, alt)},
		{"", pressed(browser.KeyArrowDown, alt)},
		{"", pressed(browser.KeyF4)},
		{"", pressed(browser.KeyEnter)},
		{"", typed(" ")},
		{"", spaceUnder(control)},
		{"indicator", spaceUnder(control)},
		{"menu", spaceUnder(alt)},
		{"colour", browser.Event{Kind: browser.EventKey, Action: string(browser.KeyUp), Code: browser.CodeSpace,
			Modifiers: []browser.Modifier{control}}},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		seq := int64(0)
		// find has the guard find a field of picker: a date's segments or
		// indicator, typed key by key; a colour input or a select, taking keys
		// alone, under its document's id; or, with none, a text field.
		find := func(picker string) {
			typed := picker == "calendar" || picker == "indicator"
			found := map[string]any{"class": "safe", "typed": typed, "inserts": picker == "", "picker": picker}
			if !typed && picker != "" {
				found["field"] = "p9"
			}
			p.do("found", found)
		}
		for _, c := range refused {
			seq++
			find(c.picker)
			from := len(p.last.Applied)
			p.send(seq, c.e)
			what := describeKey(c.e) + " on a " + c.picker + " picker's field"
			if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != browser.RefusedPickerHidden ||
				got[0].Index == nil || *got[0].Index != 0 {
				t.Errorf("%s: answered %+v, want picker_hidden at 0", what, got)
			}
			if made := p.last.calls(from); !slices.Equal(made, []string{"check"}) {
				t.Errorf("%s: the page was called %q, want the guard's check alone", what, made)
			}
		}
		for _, c := range applied {
			seq++
			find(c.picker)
			p.send(seq, c.e)
			p.applied(describeKey(c.e)+" on a field whose picker is "+strconv.Quote(c.picker), seq, 1)
		}
	})
}
