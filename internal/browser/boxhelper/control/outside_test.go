package control_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// steadyScroll is an element that keeps every scroll of its page on the main
// thread, for a page a case waits on the scroll of. Chromium animates a key's
// scroll on the compositor otherwise, timed from the key: where the main
// thread is busy past the animation's length before it hands it over, the
// animation is over as it starts, and Chromium fires scrollend, or nothing,
// and never moves the page. Two backgrounds fixed to the view are what the
// compositor cannot draw a scroll under; one alone it can.
const steadyScroll = `<i style="position:absolute;left:0;top:0;width:1px;height:1px;` +
	`background:linear-gradient(#fff,#fff) fixed,linear-gradient(#fff,#fff) fixed"></i>`

// outsidePage is a browser_evaluate function that lays out a page 4,000 px
// tall, nothing focused, holding, fixed in the view, 200 by 30, a button #go
// at 20, 20, whose click adds a history entry and a fragment, a text input #q
// at 20, 70, a password field #pin at 20, 120, an editable div #ed at 20, 170,
// a canvas #cv at 20, 220, a div #lock and a canvas #cvpw labelled Password
// at 20, 270 and 20, 320, those three focusable, and a button #mark at 400,
// 20, 80 by 30. Outside every field its shortcuts /, p and e focus #q, #pin
// and #ed, typing nothing, PageDown, anywhere, #pin, Control let go on the
// body #pin, and Shift pressed there #pin, then #cv. It beacons scrolled at
// its first scroll, #q's value at each input, and at each press on #mark how
// many it has had, the keys gone down so far (a space as Space, a / as Slash),
// the element focused before it, and #pin's and #ed's text.
const outsidePage = `() => {
	const at = (top) => 'position:fixed;left:20px;width:200px;height:30px;top:' + top + 'px'
	document.body.style.cssText = 'margin:0;height:4000px'
	document.body.innerHTML = '` + steadyScroll + `' +
		'<button id=go style="' + at(20) + '">go</button><input id=q style="' + at(70) +
		'"><input id=pin type=password style="' + at(120) + '"><div id=ed contenteditable style="' + at(170) +
		'"></div><canvas id=cv tabindex=0 style="' + at(220) + '"></canvas><div id=lock tabindex=0 ' +
		'aria-label=Password style="' + at(270) + '"></div><canvas id=cvpw tabindex=0 aria-label=Password ' +
		'style="' + at(320) + '"></canvas>' +
		'<button id=mark style="position:fixed;left:400px;top:20px;width:80px;height:30px">mark</button>'
	const byId = (id) => document.getElementById(id)
	const keys = []
	const shifted = ['pin', 'cv']
	addEventListener('keydown', (e) => {
		keys.push(e.key === ' ' ? 'Space' : e.key === '/' ? 'Slash' : e.key)
		if (e.key === 'Shift' && e.target === document.body && shifted.length > 0) byId(shifted.shift()).focus()
		const to = e.key === 'PageDown' ? 'pin' : { '/': 'q', p: 'pin', e: 'ed' }[e.key]
		if (to === undefined || e.key !== 'PageDown' && (e.target instanceof HTMLInputElement ||
			e.target.isContentEditable)) return
		e.preventDefault()
		byId(to).focus()
	}, true)
	addEventListener('keyup', (e) => {
		if (e.key === 'Control' && e.target === document.body) byId('pin').focus()
	}, true)
	byId('go').addEventListener('click', () => {
		history.pushState(null, '', '?pushed')
		location.hash = 'go'
	})
	addEventListener('scroll', () => fetch('/beacon/scrolled'), { once: true })
	byId('q').addEventListener('input', () => fetch('/beacon/q-' + encodeURIComponent(byId('q').value)))
	let marks = 0
	byId('mark').addEventListener('mousedown', () => {
		const a = document.activeElement
		fetch('/beacon/' + encodeURIComponent('mark-' + ++marks + '-' + keys.join('.') + '-' + (a.id || a.localName) +
			'-' + byId('pin').value + '-' + byId('ed').textContent))
	})
	document.activeElement.blur()
	scrollTo(0, 0)
	return 'armed'
}`

// The places on outsidePage a case presses: the middles of #go, #cv, #lock,
// #cvpw and #mark, and an empty place on the page, which a press leaves the
// focus on the body from.
var (
	onGo     = clickAt(120, 35)
	onCanvas = clickAt(120, 235)
	onLock   = clickAt(120, 285)
	onLocked = clickAt(120, 335)
	onMark   = clickAt(440, 35)
	onBody   = clickAt(700, 400)
)

// outsideOn is a panel of env whose page is outsidePage, under a held hold,
// and the newest frame of its tab.
func outsideOn(t *testing.T, env boxhelpertest.Env) (*panel, browser.FrameMeta) {
	t.Helper()
	c := panelOn(t, env, boxhelpertest.Options{})
	acted(t, c.model.Call("browser_evaluate", map[string]any{"function": outsidePage}), "the page")
	c.take(t, 30_000)
	return c, c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
}

// marker presses outsidePage's #mark on c's frame f and waits for its beacon
// to say want after its count.
type marker struct {
	c     *panel
	f     browser.FrameMeta
	marks int
}

func (m *marker) mark(t *testing.T, what, want string) {
	t.Helper()
	ok(t, "a press on #mark after "+what, m.c.apply(t, m.f, onMark), 1)
	m.marks++
	awaitBeacon(t, m.c.page, "mark-"+strconv.Itoa(m.marks)+"-"+want)
}

// TEXT OUTSIDE EVERY FIELD WAITS FOR THE PERSON'S WORD ON ITS DOCUMENT: text
// on a page's body or a button is refused unknown_field naming the page's
// document by a document's id, kept past a history entry and a fragment, no
// key of it reaching the page, while a named key goes unasked. Once a
// confirm_field names that id, each character goes as its key, a space
// scrolling the page; a paste, or text no key types, is keys_only; and the
// page loaded again takes a new id the last word does not cover. Each pin.
//
// Mutations, each red: press text outside every field unasked; name the
// focused element, not its document; key a document by its frame alone or
// by its address; answer text that reached nothing applied; press a paste.
func TestTextOutsideEveryFieldWaitsForThePersonsWordOnItsDocument(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := outsideOn(t, env)
		m := &marker{c: c, f: f}
		doc := askedFor(t, "text typed on the body", c.apply(t, f, typed("j")), 0, docID)
		ok(t, "a named key on the body", c.apply(t, f, pressed(browser.KeyF2)), 1)
		m.mark(t, "text typed on the body", "F2-body--")
		got := askedFor(t, "text typed on a button whose click moved within the document", c.apply(t, f, onGo,
			typed("j")), 1, docID)
		if got != doc {
			t.Errorf("text on a button, past a history entry and a fragment, is refused naming %s, and on the "+
				"body of its document %s: want one id", got, doc)
		}
		m.mark(t, "text typed on a button", "F2-go--")

		ok(t, "the person's word on the document, then text on the body", c.apply(t, f, onBody, word(doc),
			typed("jk")), 3)
		m.mark(t, "text the person's word let through", "F2.j.k-body--")
		ok(t, "a space on the body", c.apply(t, f, onBody, typed(" ")), 2)
		awaitBeacon(t, c.page, "scrolled")
		m.mark(t, "a space", "F2.j.k.Space-body--")

		paste := browser.Event{Kind: browser.EventText, Text: "jk", Source: browser.SourcePaste}
		refusedAt(t, "a paste on the body", c.apply(t, f, onBody, paste), 1, browser.RefusedKeysOnly)
		refusedAt(t, "an accented letter on the body", c.apply(t, f, onBody, typed("é")), 1,
			browser.RefusedKeysOnly)
		m.mark(t, "text no key types", "F2.j.k.Space-body--")

		ok(t, "the page loaded again", c.apply(t, f, browser.Event{Kind: browser.EventNav,
			Action: string(browser.NavReload)}), 1)
		askedFor(t, "text on the page loaded again", c.apply(t, f, typed("j")), 0, docID, doc)
	})
}

// A KEY THAT MOVES THE FOCUS SENDS THE REST BY ITS NEW FIELD'S RULES: once
// the person's word names the page's document, a typed / the page answers by
// focusing a text input sends the rest there inserted whole, no key down for
// it; a p focusing a password field has the rest refused sensitive_field, and
// an e focusing an editable element unknown_field naming it by its own id,
// each refusal saying one character went; the rest sent again once the
// person's word names the element reaches it, the e not twice. Each pin.
//
// Mutations, each red: read the guard once a text; insert the rest
// wherever the focus went; press the rest as keys wherever the focus went;
// say nothing of the character that went.
func TestAKeyThatMovesTheFocusSendsTheRestByItsNewFieldsRules(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := outsideOn(t, env)
		m := &marker{c: c, f: f}
		doc := askedFor(t, "text typed on the body", c.apply(t, f, typed("/")), 0, docID)
		ok(t, "a / and a search", c.apply(t, f, word(doc), typed("/ada")), 2)
		awaitBeacon(t, c.page, "q-ada")
		m.mark(t, "a / and a search", "Slash-q--")

		o := c.apply(t, f, onBody, typed("psecret"))
		refusedAt(t, "a p and a secret", o, 1, browser.RefusedSensitiveField)
		if o.Typed != 1 {
			t.Errorf("a p and a secret: the refusal says %d characters went, want the p alone", o.Typed)
		}
		m.mark(t, "a p and a secret", "Slash.p-pin--")

		o = c.apply(t, f, onBody, typed("enote"))
		ed := askedFor(t, "an e and a note", o, 1, fieldID)
		if o.Typed != 1 {
			t.Errorf("an e and a note: the refusal says %d characters went, want the e alone", o.Typed)
		}
		rest := []rune("enote")[o.Typed:]
		ok(t, "the rest once the person's word names the element", c.apply(t, f, word(ed), typed(string(rest))), 2)
		m.mark(t, "an e and the rest of a note", "Slash.p.e-ed--note")
	})
}

// TEXT AFTER A KEY THE PAGE ANSWERED READS THE FIELD AGAIN: once the person's
// word names the page's document, a PageDown on its body that the page
// answers by focusing a password field, a key that moves no focus of the
// box's own reckoning, has the text after it refused sensitive_field, as has
// text after Control held down there, which lets Control go first, its up
// answered so: no key of either reaching the password field. On each pin
// with its Node.
//
// Mutations, each red: keep the finding for text past a named key, or past
// the modifier the text let go of.
func TestTextAfterAKeyThePageAnsweredReadsTheFieldAgain(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := outsideOn(t, env)
		m := &marker{c: c, f: f}
		doc := askedFor(t, "text typed on the body", c.apply(t, f, typed("x")), 0, docID)
		refusedAt(t, "text after a PageDown on the body", c.apply(t, f, word(doc), pressed(browser.KeyPageDown),
			typed("x")), 2, browser.RefusedSensitiveField)
		m.mark(t, "text after a PageDown on the body", "PageDown-pin--")
		control := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyControl}
		refusedAt(t, "text after Control held down on the body", c.apply(t, f, onBody, control, typed("x")), 2,
			browser.RefusedSensitiveField)
		m.mark(t, "text after Control held down on the body", "PageDown.Control-pin--")
	})
}

// TEXT READS THE FIELD AGAIN ONCE ITS OWN SHIFT IS DOWN: once the person's
// word names the page's document, a space typed under Shift on its body,
// whose Shift the page answers by focusing a password field, is refused
// sensitive_field, and one whose Shift it answers by focusing a canvas
// unknown_field naming the canvas as text typed on it does, no key of either
// reaching the field. On each pin with its Node.
//
// Mutation: type on the finding read before the text's Shift went down.
func TestTextReadsTheFieldAgainOnceItsShiftIsDown(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := outsideOn(t, env)
		m := &marker{c: c, f: f}
		doc := askedFor(t, "a space typed under Shift on the body", c.apply(t, f, shiftSpace), 0, docID)
		refusedAt(t, "a space whose Shift the page answers by focusing a password field", c.apply(t, f, word(doc),
			shiftSpace), 1, browser.RefusedSensitiveField)
		m.mark(t, "a space whose Shift focused a password field", "Shift-pin--")
		cv := askedFor(t, "a space whose Shift the page answers by focusing a canvas", c.apply(t, f, onBody,
			shiftSpace), 1, fieldID)
		m.mark(t, "a space whose Shift focused a canvas", "Shift.Shift-cv--")
		if named := askedFor(t, "text typed on the canvas", c.apply(t, f, onCanvas, typed("a")), 1,
			fieldID); named != cv {
			t.Errorf("a space whose Shift focused the canvas is refused naming %s, and text typed on it %s: want "+
				"the canvas's one id", cv, named)
		}
	})
}

// shiftPage is a browser_evaluate function that lays out a page 4,000 px
// tall, at its top, nothing focused, holding, fixed in the view, 200 by 30, a
// text input #q at 20, 20, a popup select #menu at 20, 70 and a password
// field #pin at 20, 120, and a button #mark at 400, 20, 80 by 30. It beacons
// the end of each scroll, counted, and whether it went down or up, and at
// each press on #mark how many it has had, the keys gone down so far (a
// space as Space, a key under Shift after S-), the element focused before
// it, and #q's and #pin's values.
const shiftPage = `() => {
	const at = (top) => 'position:fixed;left:20px;width:200px;height:30px;top:' + top + 'px'
	document.body.style.cssText = 'margin:0;height:4000px'
	document.body.innerHTML = '` + steadyScroll + `' +
		'<input id=q style="' + at(20) + '"><select id=menu style="' + at(70) +
		'"><option>one</option><option>two</option></select><input id=pin type=password style="' + at(120) +
		'"><button id=mark style="position:fixed;left:400px;top:20px;width:80px;height:30px">mark</button>'
	const keys = []
	addEventListener('keydown', (e) => keys.push(e.key === 'Shift' ? 'Shift' :
		(e.shiftKey ? 'S-' : '') + (e.key === ' ' ? 'Space' : e.key)), true)
	let ends = 0
	let y = scrollY
	addEventListener('scrollend', () => {
		fetch('/beacon/scrollend-' + ++ends + '-' + (scrollY > y ? 'down' : scrollY < y ? 'up' : 'nowhere'))
		y = scrollY
	})
	const value = (id) => document.getElementById(id).value
	let marks = 0
	document.getElementById('mark').addEventListener('mousedown', () => {
		const a = document.activeElement
		fetch('/beacon/' + encodeURIComponent('mark-' + ++marks + '-' + keys.join('.') + '-' + (a.id || a.localName) +
			'-' + value('q') + '-' + value('pin')))
	})
	document.activeElement.blur()
	scrollTo(0, 0)
	return 'armed'
}`

// scrolled waits for the end of page's n-th scroll, as shiftPage beacons it,
// failing t unless it went dir.
func scrolled(t *testing.T, page *boxhelpertest.HeldPage, n int, dir string) {
	t.Helper()
	prefix := "scrollend-" + strconv.Itoa(n) + "-"
	for got := page.Beacons(1); ; got = page.Beacons(len(got) + 1) {
		if i := slices.IndexFunc(got, func(b string) bool { return strings.HasPrefix(b, prefix) }); i >= 0 {
			if got[i] != prefix+dir {
				t.Fatalf("the page's scroll %d went %s, want %s", n, strings.TrimPrefix(got[i], prefix), dir)
			}
			return
		}
	}
}

// A SPACE TYPED UNDER SHIFT IS TEXT, PRESSED UNDER SHIFT WHERE IT GOES AS
// KEYS: on a page's body it waits for the person's word on its document, as
// any text does; then a space scrolls the page down and one typed under
// Shift scrolls it back up, the page hearing Space with Shift held, and a
// letter after it, as a person's Shift sends one, goes as itself, Shift let
// go. In a text input the space under Shift is inserted, a space, no Space
// key going down; a password field refuses it sensitive_field and a popup
// select picker_hidden, nothing pressed for it. Each pin.
//
// Mutations, each red: hold no text's modifier; keep a modifier through a
// text naming none; press the space into a text input; type it past the
// guard's refusals.
func TestASpaceTypedUnderShiftIsPressedUnderIt(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": shiftPage}), "the page")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		m := &marker{c: c, f: f}
		doc := askedFor(t, "a space typed under Shift on the body", c.apply(t, f, shiftSpace), 0, docID)
		ok(t, "the person's word on the document, then a space", c.apply(t, f, word(doc), typed(" ")), 2)
		scrolled(t, c.page, 1, "down")
		ok(t, "a space typed under Shift", c.apply(t, f, shiftSpace), 1)
		scrolled(t, c.page, 2, "up")
		ok(t, "a letter typed under Shift, as its text", c.apply(t, f, typed("J")), 1)
		m.mark(t, "a space, one under Shift and a letter", "Space.Shift.S-Space.J-body--")

		onQ, onPin := clickAt(120, 35), clickAt(120, 135)
		ok(t, "a space typed under Shift in a text input", c.apply(t, f, onQ, shiftSpace), 2)
		m.mark(t, "a space under Shift in a text input", "Space.Shift.S-Space.J.Shift-q- -")
		refusedAt(t, "a space typed under Shift in a password field", c.apply(t, f, onPin, shiftSpace), 1,
			browser.RefusedSensitiveField)
		refusedAt(t, "a space typed under Shift on a popup select", c.apply(t, f, onQ, pressed(browser.KeyTab),
			shiftSpace), 2, browser.RefusedPickerHidden)
		m.mark(t, "a space under Shift on a password field and a popup select",
			"Space.Shift.S-Space.J.Shift.Tab-menu- -")
	})
}

// A FIELD THAT TAKES NO INSERTED TEXT TAKES ITS KEYS ONCE NAMED, AND NOTHING
// NAMING ITSELF A SECRET TAKES TEXT: text on a canvas, a field the guard
// cannot read that takes no inserted text, is refused unknown_field naming
// the canvas by an id of its own, then, once the person's word names it,
// goes as its keys, a paste refused keys_only; a div and a canvas each
// labelled Password refuse text sensitive_field, though the person's word
// names the page's document, while a named key there goes. On each pin
// with its Node.
//
// Mutations, each red: insert text into a canvas; name only an entry
// sensitive; ask the person's word for a canvas so labelled.
func TestAFieldThatTakesNoInsertedTextTakesItsKeysOnceNamed(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c, f := outsideOn(t, env)
		m := &marker{c: c, f: f}
		cv := askedFor(t, "text on the canvas", c.apply(t, f, onCanvas, typed("ab")), 1, fieldID)
		paste := browser.Event{Kind: browser.EventText, Text: "ab", Source: browser.SourcePaste}
		ok(t, "the person's word on the canvas, then text", c.apply(t, f, onCanvas, word(cv), typed("ab")), 3)
		refusedAt(t, "a paste on the canvas", c.apply(t, f, onCanvas, paste), 1, browser.RefusedKeysOnly)
		m.mark(t, "text on the canvas", "a.b-cv--")

		doc := askedFor(t, "text on the body", c.apply(t, f, onBody, typed("x")), 1, docID)
		refusedAt(t, "text on a div labelled Password", c.apply(t, f, word(doc), onLock, typed("hunter2")), 2,
			browser.RefusedSensitiveField)
		ok(t, "a named key on it", c.apply(t, f, onLock, pressed(browser.KeyF2)), 2)
		refusedAt(t, "text on a canvas labelled Password", c.apply(t, f, onLocked, typed("s3cret")), 1,
			browser.RefusedSensitiveField)
		m.mark(t, "text on what names itself a secret", "a.b.F2-cvpw--")
	})
}

// keysPage is a page holding a button #go at 20, 20, a popup select #menu at
// 20, 70, a canvas #cv at 20, 120 that takes the focus, a frame #inner of the
// page's own site at 20, 220 holding a button #in, and one of other, the other
// site, at 20, 340, which beacons far once it holds its button far. Once the
// case lets its request over go, a javascript: address puts another document
// in the page's place, which beacons over.
func keysPage(other string) string {
	return `<!doctype html><title>Keys</title>
<style>body{margin:0} body>*{position:absolute;left:20px;width:200px}</style>
<button id=go style="top:20px;height:30px">go</button>
<select id=menu style="top:70px;height:30px"><option>one</option></select>
<canvas id=cv tabindex=0 style="top:120px;height:80px"></canvas>
<iframe id=inner src="/keys-frame" style="top:220px;height:100px"></iframe>
<iframe src="` + other + `keys-far" style="top:340px;height:100px"></iframe>
<script>fetch('/held/over').then(() => { location.href = "javascript:'<img src=/beacon/over>'" })</script>`
}

// A FOCUS THAT TAKES KEYS ALONE IS NAMED BY ITS DOCUMENT: the body, the page's
// own element (which DevTools names its frame on, as on a frame's owner), a
// button, a popup select and the document holding no element are safe, taking
// no text, under one id, a document's, kept past a history entry, a fragment,
// and a frame in it going on or taken away. A canvas is named as a field. A
// new id names each other document: a frame's, of either site, the next one
// there, the page loaded again and the one a javascript: address puts in its
// place. On each pin. Mutations, each red: name no document; name the focused
// element; key a document by its frame alone, or without its own node; read a
// frame's document as the page's; count what its page is told; enter a frame
// from any element DevTools names one on; name it as a field.
func TestAFocusThatTakesKeysAloneIsNamedByItsDocument(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/keys", keysPage(g.page.Other()))
		g.page.Serve("/keys-frame", `<!doctype html><button id=in>in</button>`)
		g.page.Serve("/keys-far", `<!doctype html><button>far</button><script>fetch('/beacon/far')</script>`)
		g.open(t, "keys")
		// keysOnly is the id of what is focused once the model ran fn, or as
		// it stands where fn is "": a call of the model's racing a document a
		// javascript: address put in place may find its context destroyed.
		keysOnly := func(what, fn string) string {
			t.Helper()
			if fn != "" {
				g.focus(t, what, fn)
			}
			got := g.focused(t, what)
			if got.Class != "safe" || got.Typed || got.Inserts || got.Picker != "" && got.Picker != "menu" ||
				!docID.MatchString(got.Field) {
				t.Fatalf("%s is %+v, want safe, taking no text, under a document's id", what, got)
			}
			return got.Field
		}
		focusOn := func(id string) string {
			return `() => { document.getElementById('` + id + `').focus(); return 'focused' }`
		}
		// another is the id of a document no finding named before, in named.
		var named []string
		another := func(what, fn string) string {
			t.Helper()
			id := keysOnly(what, fn)
			if slices.Contains(named, id) {
				t.Errorf("%s is named %s, as a document before it, of %q: want an id of its own", what, id, named)
			}
			named = append(named, id)
			return id
		}
		doc := another("the body", `() => { document.activeElement.blur(); return 'blurred' }`)
		same := func(what, fn string) {
			t.Helper()
			if got := keysOnly(what, fn); got != doc {
				t.Errorf("%s is named %s, its document's body %s: want its document's one id", what, got, doc)
			}
		}
		for what, fn := range map[string]string{
			"the page's own element": `() => {
				document.documentElement.tabIndex = -1
				document.documentElement.focus()
				return 'focused'
			}`,
			"a button":       focusOn("go"),
			"a popup select": focusOn("menu"),
			"the body past a history entry and a fragment": `() => {
				history.pushState(null, '', '?pushed')
				location.hash = 'moved'
				document.activeElement.blur()
				return 'moved'
			}`,
		} {
			same(what, fn)
		}
		another("a button in a frame", `() => {
			document.getElementById('inner').contentDocument.getElementById('in').focus()
			return 'focused'
		}`)
		another("a button in the frame's next document", `() => new Promise((focused) => {
			const inner = document.getElementById('inner')
			inner.onload = () => {
				inner.contentDocument.getElementById('in').focus()
				focused('focused')
			}
			inner.src = '/keys-frame?next'
		})`)
		g.framed(t, g.page.URL()+"keys-frame?next", false)
		same("a button once the frame beside it went on", focusOn("go"))
		same("the body once the frame was taken away", `() => {
			document.getElementById('inner').remove()
			document.activeElement.blur()
			return 'removed'
		}`)
		g.framed(t, g.page.URL()+"keys-frame?next", true)
		g.focus(t, "the canvas", focusOn("cv"))
		if got := g.focused(t, "the canvas"); got.Class != "unknown" || got.Field == doc || !fieldID.MatchString(got.Field) {
			t.Errorf("the canvas is %+v, want unknown under an id of its own", got)
		}
		// The other site's frame comes last: a script moving the focus out of
		// another process's frame that a click focused fails at times, the
		// page finding it there after (2 and 3 rounds of 25, both pins), so
		// once it is there only taking the frame away moves it. The page
		// tells of its focus leaving it, which the click moves after its call
		// has returned.
		g.focus(t, "a button, the page to tell of its focus leaving it", `() => {
			document.getElementById('go').focus()
			addEventListener('blur', () => fetch('/beacon/left'), { once: true })
			return 'focused'
		}`)
		awaitBeacon(t, g.page, "far")
		g.click(t, "button", "far")
		awaitBeacon(t, g.page, "left")
		another("a button in the other site's frame", "")
		same("the document holding no element", `() => {
			document.documentElement.remove()
			return 'removed'
		}`)
		// Released, over answers every later load at once: the page loaded
		// again is read before it is let go.
		g.open(t, "keys")
		another("the body of the page loaded again", "")
		g.page.Release("over")
		awaitBeacon(t, g.page, "over")
		another("the body a javascript: address put there", "")
	})
}

// keysOnlyField is a safe focus that takes keys alone, as the stand-in guard
// finds it, under its document's id.
var keysOnlyField = map[string]any{"class": "safe", "typed": false, "inserts": false, "picker": "", "field": "p7"}

// typedArgs is the key of each type call the input made on the stand-in page
// from the from-th call on.
func (a inputAnswer) typedArgs(from int) []any {
	var keys []any
	for _, c := range a.Applied[from:] {
		if c.Kind == "type" {
			keys = append(keys, c.Args...)
		}
	}
	return keys
}

// TEXT OUTSIDE EVERY FIELD GOES A KEY A CHARACTER, THE GUARD READ BEFORE EACH:
// where the focus takes keys alone, text waits for the word on its id; then
// each printable ASCII character is typed a call, modifiers let go first but a
// space's Shift, held as into a text field, the guard read before each, a
// character no key types stopping it (keys_only). A focus a key moved that
// takes inserted text has the rest inserted whole; a sensitive or so-named one
// refuses it, an unknown one names itself, and a view gone, a crash or a dialog
// stops it, each refusal saying how many characters went. On the probe, over
// stand-ins, each Node. Mutations, each red: press text unasked; read the guard
// once a text; skip a character past printable ASCII; press on another page,
// under a dialog or on a crash; let go of no modifier; hold no space's Shift,
// or hold it only as keys; say nothing of the characters that went.
func TestTextOutsideEveryFieldGoesAKeyACharacterTheGuardReadBeforeEach(t *testing.T) {
	inserting := map[string]any{"class": "safe", "typed": false, "inserts": true, "picker": ""}
	confirm := word("p7")
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		seq := int64(0)
		// sent sends events as the next batch, the guard finding found in
		// turn, and fails t unless it is refused why at index naming field,
		// typed characters typed first, or applied where why is empty, its
		// calls on the page calls.
		sent := func(what string, found []any, events []browser.Event, index int, why browser.RefusalReason,
			field string, typed int, calls ...string) {
			t.Helper()
			seq++
			p.do("found", found...)
			from := len(p.last.Applied)
			p.send(seq, events...)
			if why == "" {
				p.applied(what, seq, len(events))
			} else if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != why || got[0].Field != field ||
				got[0].Index == nil || *got[0].Index != index || got[0].Typed != typed {
				t.Errorf("%s: answered %+v, want %s at %d naming %q, %d typed", what, got, why, index, field, typed)
			}
			if made := p.last.calls(from); !slices.Equal(made, calls) {
				t.Errorf("%s: the page was called %q, want %q", what, made, calls)
			}
		}
		keysOnly := []any{keysOnlyField}
		sent("text where the focus takes keys alone", keysOnly, []browser.Event{typed("ab")}, 0,
			browser.RefusedUnknownField, "p7", 0, "check")
		from := len(p.last.Applied)
		sent("the person's word, then text and a key", keysOnly, []browser.Event{confirm, typed("ab"),
			pressed(browser.KeyF2)}, 0, "", "", 0, "check", "type", "check", "type", "check", "key_press")
		if keys := p.last.typedArgs(from); !slices.Equal(keys, []any{"a", "b"}) {
			t.Errorf("the text was typed as %q, want a and b, a key a call", keys)
		}
		for _, c := range []struct{ what, text string }{
			{"an accented letter", "a\u00e9b"},
			{"a line feed", "a\nb"},
			{"a tab", "a\tb"},
		} {
			from = len(p.last.Applied)
			sent("text holding "+c.what, keysOnly, []browser.Event{confirm, typed(c.text)}, 1,
				browser.RefusedKeysOnly, "", 1, "check", "type", "check")
			if keys := p.last.typedArgs(from); !slices.Equal(keys, []any{"a"}) {
				t.Errorf("text holding %s was typed as %q, want a alone", c.what, keys)
			}
		}
		sent("a key focusing a text field", []any{keysOnlyField, inserting}, []browser.Event{confirm,
			typed("/ada")}, 0, "", "", 0, "check", "type", "check", "insert_text")
		if got := p.last.Applied[len(p.last.Applied)-1].Args; !slices.Equal(got, []any{"ada"}) {
			t.Errorf("the rest was inserted as %q, want ada whole", got)
		}
		sent("a key focusing a password field", []any{keysOnlyField, map[string]any{"class": "sensitive"}},
			[]browser.Event{confirm, typed("psecret")}, 1, browser.RefusedSensitiveField, "", 1, "check", "type",
			"check")
		sent("a key focusing a field naming itself a password", []any{keysOnlyField, map[string]any{"class": "safe",
			"named": true, "typed": false, "inserts": false, "picker": "", "field": "p7"}},
			[]browser.Event{confirm, typed("psecret")}, 1, browser.RefusedSensitiveField, "", 1, "check", "type",
			"check")
		sent("a key focusing an unknown field", []any{keysOnlyField, map[string]any{"class": "unknown",
			"typed": false, "inserts": true, "picker": "", "field": "f8"}}, []browser.Event{confirm, typed("enote")}, 1,
			browser.RefusedUnknownField, "f8", 1, "check", "type", "check")
		shiftDown := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyShift}
		sent("text with Shift held down", keysOnly, []browser.Event{shiftDown, confirm, typed("ab")}, 0, "", "", 0,
			"check", "key_down", "check", "key_up", "check", "type", "check", "type")
		from = len(p.last.Applied)
		sent("a space typed under Shift, then a letter", keysOnly, []browser.Event{confirm, shiftSpace, typed("j")},
			0, "", "", 0, "check", "key_down", "check", "type", "check", "key_up", "check", "type")
		sent("a space typed under Shift into a text field", []any{inserting}, []browser.Event{shiftSpace}, 0, "", "",
			0, "check", "key_down", "check", "insert_text")
		sent("a letter after it", []any{inserting}, []browser.Event{typed("j")}, 0, "", "", 0, "check", "key_up",
			"check", "insert_text")
		var args []any
		for _, c := range p.last.Applied[from:] {
			if c.Kind != "check" {
				args = append(args, c.Args...)
			}
		}
		if want := []any{"Shift", " ", "Shift", "j", "Shift", " ", "Shift", "j"}; !slices.Equal(args, want) {
			t.Errorf("a space under Shift and a letter after it, as keys and into a field, called the page with %q, "+
				"want %q", args, want)
		}

		// stopped has the first key of a text sent once the person's word
		// names its document, on a page in view, finish only once the page
		// changes as change does, and fails t unless the rest is refused why,
		// one key typed.
		stopped := func(what string, why browser.RefusalReason, change func()) {
			t.Helper()
			seq++
			p.do("view", map[string]any{})
			p.do("found", keysOnlyField)
			p.do("stall", []string{"type"})
			from := len(p.last.Applied)
			p.send(seq, confirm, typed("ab"))
			change()
			p.do("stall", false)
			p.do("apply_done")
			if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != why || got[0].Index == nil ||
				*got[0].Index != 1 || got[0].Typed != 1 {
				t.Errorf("%s: answered %+v, want %s at 1, one character typed", what, got, why)
			}
			if made := p.last.calls(from); !slices.Equal(made, []string{"check", "type"}) {
				t.Errorf("%s: the page was called %q, want one key", what, made)
			}
		}
		stopped("text whose view went as its first key was typed", browser.RefusedNoTab, func() {
			p.do("view", nil)
		})
		stopped("text whose page crashed as its first key was typed", browser.RefusedPageCrashed, func() {
			p.do("view", map[string]any{"crashed": true})
		})
		stopped("text whose first key opened a dialog", browser.RefusedDialogOpen, func() {
			p.do("dialog", true)
		})
	})
}

// TEXT READS THE FIELD AGAIN ONCE THE MODIFIERS HELD CHANGE: text after
// Shift held down lets it go first, and a space typed under Shift presses
// it, which the page hears, so the guard is read again before any key: where
// the page answered by focusing a password field the text is refused
// sensitive_field, and where it opened a dialog dialog_open, nothing typed.
// On the probe, over stand-ins, each Node.
//
// Mutations, each red: type on the finding read before the modifier went
// up or down; look for a dialog only before letting it go.
func TestTextReadsTheFieldAgainOnceTheModifiersHeldChange(t *testing.T) {
	confirm := word("p7")
	shiftDown := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyShift}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		// refused fails t unless the input's last answer of seq refused it
		// why at index, nothing typed, its calls from the from-th on calls.
		refused := func(what string, seq int64, index int, why browser.RefusalReason, from int, calls ...string) {
			t.Helper()
			if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != why || got[0].Index == nil ||
				*got[0].Index != index || got[0].Typed != 0 {
				t.Errorf("%s: answered %+v, want %s at %d, nothing typed", what, got, why, index)
			}
			if made := p.last.calls(from); !slices.Equal(made, calls) {
				t.Errorf("%s: the page was called %q, want %q", what, made, calls)
			}
		}
		p.do("found", keysOnlyField, keysOnlyField, map[string]any{"class": "sensitive"})
		from := len(p.last.Applied)
		p.send(1, shiftDown, confirm, typed("ab"))
		refused("text whose letting go of Shift the page answers by focusing a password field", 1, 2,
			browser.RefusedSensitiveField, from, "check", "key_down", "check", "key_up", "check")

		p.do("found", keysOnlyField)
		p.do("stall", []string{"key_up"})
		from = len(p.last.Applied)
		p.send(2, shiftDown, confirm, typed("ab"))
		p.do("dialog", true)
		p.do("stall", false)
		p.do("apply_done")
		refused("text whose letting go of Shift the page answers by opening a dialog", 2, 2,
			browser.RefusedDialogOpen, from, "check", "key_down", "check", "key_up")

		p.do("dialog", false)
		p.do("found", keysOnlyField, map[string]any{"class": "sensitive"})
		from = len(p.last.Applied)
		p.send(3, confirm, shiftSpace)
		refused("a space whose Shift the page answers by focusing a password field", 3, 1,
			browser.RefusedSensitiveField, from, "check", "key_down", "check")
		from = len(p.last.Applied)
		p.send(4, browser.Event{Kind: browser.EventRelease})
		p.applied("a release after it", 4, 1)
		if made := p.last.calls(from); !slices.Equal(made, []string{"key_up"}) {
			t.Errorf("a release after a space refused under Shift called the page %q, want Shift let go", made)
		}
	})
}

// TEXT THAT WOULD REACH NOTHING IS REFUSED BEFORE ANYTHING IS PRESSED: where
// the focus takes keys alone, a paste, whose characters would each be a key
// the person never pressed, and text whose first character no key types are
// keys_only before the person's word is asked for, as is such text into a
// date's segments or on a canvas, the page called for nothing but the check,
// no modifier let go. A paste into a date's segments is typed a key a call,
// the modifier let go first. On the probe, over stand-ins, on each Node.
//
// Mutations, each red: answer text that reached nothing applied; press a
// paste outside every field; ask for the word first; let go of the modifiers
// before the refusal, or not before the first key.
func TestTextThatWouldReachNothingIsRefusedBeforeAnythingIsPressed(t *testing.T) {
	calendar := map[string]any{"class": "safe", "typed": true, "inserts": false, "picker": "calendar"}
	canvas := map[string]any{"class": "unknown", "typed": false, "inserts": false, "picker": "", "field": "f9"}
	paste := func(s string) browser.Event {
		return browser.Event{Kind: browser.EventText, Text: s, Source: browser.SourcePaste}
	}
	shiftDown := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyShift}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("found", keysOnlyField)
		p.send(1, shiftDown)
		p.applied("Shift held down outside every field", 1, 1)
		for i, c := range []struct {
			what  string
			found map[string]any
			e     browser.Event
		}{
			{"a paste outside every field", keysOnlyField, paste("ab")},
			{"an accented letter outside every field", keysOnlyField, typed("\u00e9")},
			{"a line feed outside every field", keysOnlyField, typed("\na")},
			{"a paste on a canvas", canvas, paste("ab")},
			{"an accented letter in a date's segments", calendar, typed("\u00e9")},
		} {
			seq := int64(i + 2)
			p.do("found", c.found)
			from := len(p.last.Applied)
			p.send(seq, c.e)
			if got := p.last.answers(seq); len(got) != 1 || got[0].Reason != browser.RefusedKeysOnly ||
				got[0].Index == nil || *got[0].Index != 0 || got[0].Typed != 0 {
				t.Errorf("%s: answered %+v, want keys_only at 0, nothing typed", c.what, got)
			}
			if made := p.last.calls(from); !slices.Equal(made, []string{"check"}) {
				t.Errorf("%s: the page was called %q, want the guard's check alone", c.what, made)
			}
		}
		p.do("found", calendar)
		from := len(p.last.Applied)
		p.send(7, paste("2026"))
		p.applied("a paste into a date's segments", 7, 1)
		if keys := p.last.typedArgs(from); !slices.Equal(keys, []any{"2", "0", "2", "6"}) {
			t.Errorf("the paste was typed as %q, want 2, 0, 2 and 6, a key a call", keys)
		}
		if made := p.last.calls(from); len(made) < 2 || made[1] != "key_up" {
			t.Errorf("the paste into a date's segments called the page %q, want Shift let go before its first key",
				made)
		}
	})
}
