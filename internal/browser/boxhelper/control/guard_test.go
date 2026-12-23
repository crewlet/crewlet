package control_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/control"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
)

// goneWithin bounds the wait for the probe's browser to go once a case ends:
// its group is killed, which takes it at once, so past a minute it hangs,
// never a slow machine.
const goneWithin = time.Minute

// focusWithin bounds the wait for a click's focus to cross into another
// process's frame: it takes milliseconds, so past a minute it never comes.
const focusWithin = time.Minute

// guarding is a box whose supervisor runs in the probe with the live view and
// a person's control attached, as helper.mjs composes them, its own stopped
// first: the probe asks the control's guard for its finding on the page in
// view (focused), while the model of job A, through the shim, sets each
// case's focus with its own tools.
type guarding struct {
	box   *boxhelpertest.Box
	probe *boxhelpertest.Probe
	page  *boxhelpertest.HeldPage
	model *boxhelpertest.MCP
}

// guardOn lays a box of env out as guarding says, its Chromium on PATH, as
// the probe has no browsers directory of its own, and killed once the case
// ends.
func guardOn(t *testing.T, env boxhelpertest.Env) *guarding {
	t.Helper()
	box := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.OnPath})
	if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
		t.Fatalf("ensure answered %+v", got)
	}
	box.Stop(t)
	g := &guarding{box: box, probe: box.Probe(t), page: boxhelpertest.NewHeldPage(t)}
	var started struct {
		State string `json:"state"`
	}
	g.probe.Do(map[string]any{"op": "supervise", "launch": filepath.Join(box.Folder, "launch.json"),
		"live": []string{"control"}}, &started)
	t.Cleanup(func() {
		if s := box.Supervisor(t); s.Chromium != nil && s.Chromium.PID > 0 {
			_ = procgroup.Kill(s.Chromium.PID)
			procgrouptest.AwaitGone(t, s.Chromium.PID, goneWithin)
		}
	})
	if started.State != "ready" {
		t.Fatalf("the probe's supervisor answered %+v, want ready", started)
	}
	g.model = box.MCP(t, jobA)
	g.model.Initialize("2025-11-25", map[string]any{})
	return g
}

// panel is a person's panel on the probe's supervisor, as panelOn's is on a
// box's own.
func (g *guarding) panel(t *testing.T) *panel {
	t.Helper()
	h := &holding{box: g.box, page: g.page, model: g.model}
	h.relay = h.dial(t, jobA)
	h.relay.AckEach()
	h.relay.Watch(true, browser.WatchFPS)
	return &panel{holding: h}
}

// framed waits until Playwright has told the page in view that a frame of it
// is at url, or with gone that none is.
func (g *guarding) framed(t *testing.T, url string, gone bool) {
	t.Helper()
	g.probe.Do(map[string]any{"op": "framed", "url": url, "gone": gone}, &struct{}{})
}

// open has the model navigate to path on the page's own site.
func (g *guarding) open(t *testing.T, path string) {
	t.Helper()
	acted(t, g.model.Call("browser_navigate", map[string]any{"url": g.page.URL() + path}), "the navigate to "+path)
}

// focus has the model run fn, a browser_evaluate function that focuses a
// field.
func (g *guarding) focus(t *testing.T, what, fn string) {
	t.Helper()
	acted(t, g.model.Call("browser_evaluate", map[string]any{"function": fn}), "focusing "+what)
}

// finding is the guard's finding on a field, as the probe answers it.
type finding struct {
	Class   string `json:"class"`
	Typed   bool   `json:"typed"`
	Inserts bool   `json:"inserts"`
	Picker  string `json:"picker"`
	Field   string `json:"field"`
}

// focused is the guard's finding on the page in view.
func (g *guarding) focused(t *testing.T, what string) finding {
	t.Helper()
	var got struct {
		Focused *finding `json:"focused"`
	}
	g.probe.Do(map[string]any{"op": "focused"}, &got)
	if got.Focused == nil {
		t.Fatalf("%s: the guard found no page in view", what)
	}
	return *got.Focused
}

// clickUntilUnknown clicks at x, y on the newest frame until the guard finds
// an unknown field focused, the viewer having taken a click. A load beacon
// does not say the viewer takes focus yet: a press before then lands on the
// page (pdfPage's pressed-) or, while the viewer loads, on neither, the
// focus left on the page either way (#2715). So it clicks again at every
// finding off the viewer: one more click there, while the focus crosses into
// it, leaves it there. Within focusWithin.
func (g *guarding) clickUntilUnknown(t *testing.T, c *panel, what string, x, y float64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), focusWithin)
	defer cancel()
	taken := func() int {
		n := 0
		for slices.Contains(g.page.Beacons(0), "pressed-"+strconv.Itoa(n+1)) {
			n++
		}
		return n
	}
	before, clicks := taken(), 0
	for got := g.focused(t, what); got.Class != "unknown"; got = g.focused(t, what) {
		if ctx.Err() != nil {
			t.Fatalf("%s: the guard finds %+v focused %s on, want an unknown field; the page took %d of %d clicks",
				what, got, focusWithin, taken()-before, clicks)
		}
		at := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		ok(t, what, c.apply(t, at, clickAt(x, y)), 1)
		clicks++
	}
}

// fieldID is a field id the guard names, f and a number of the boot, and
// docID a document's, p and one.
var (
	fieldID = regexp.MustCompile(`^f[1-9][0-9]{0,8}$`)
	docID   = regexp.MustCompile(`^p[1-9][0-9]{0,8}$`)
)

// passwordFrame is a page of the other site holding a password field at 10,
// 10, which answers a message with its value.
const passwordFrame = `<!doctype html><style>body{margin:0}</style>
<input id=f type=password aria-label="Framed secret"
	style="position:absolute;left:10px;top:10px;width:200px;height:30px">
<script>addEventListener('message', (e) => e.source.postMessage(document.getElementById('f').value, '*'))</script>`

// fieldsPage is a page holding a password field in each place focus can hide
// one: #top in the top document at 20, 20; one in a frame of the page's own
// origin, #same, at 30, 90; one in passwordFrame on the other site, #oop, at
// 30, 210; and one in an open (#open) and in a closed shadow root at 20, 320
// and 20, 380, the last kept as window.closedField for the page's own use.
func fieldsPage(other string) string {
	return `<!doctype html><title>Fields</title>
<style>body{margin:0} input,iframe,div{position:absolute} iframe{border:0;width:300px;height:80px}
input{width:200px;height:30px}</style>
<input id=top type=password style="left:20px;top:20px">
<iframe id=same style="left:20px;top:80px" srcdoc="<style>body{margin:0}</style>
<input id=f type=password style='position:absolute;left:10px;top:10px;width:200px;height:30px'>"></iframe>
<iframe id=oop style="left:20px;top:200px" src="` + other + `pwframe" onload="this.dataset.loaded = 1"></iframe>
<div id=open style="left:20px;top:320px"></div><div id=closed style="left:20px;top:380px"></div>
<script>
document.getElementById('open').attachShadow({ mode: 'open' }).innerHTML = '<input id=f type=password style="width:200px;height:30px">'
const root = document.getElementById('closed').attachShadow({ mode: 'closed' })
root.innerHTML = '<input id=f type=password style="width:200px;height:30px">'
window.closedField = root.querySelector('input')
</script>`
}

// sameFrameReady is the body of a browser_evaluate function that waits for
// fieldsPage's #same to hold its field, as same, then runs the rest.
const sameFrameReady = `const s = document.getElementById('same')
	while (s.contentDocument?.getElementById('f') == null) await new Promise((r) => s.addEventListener('load', r, { once: true }))
	const same = s.contentDocument.getElementById('f')`

// oopLoaded is a browser_evaluate function that waits for fieldsPage's #oop
// to load.
const oopLoaded = `async () => {
	const f = document.getElementById('oop')
	if (f.dataset.loaded !== '1') await new Promise((r) => f.addEventListener('load', r, { once: true }))
	return 'loaded'
}`

// fieldValues is a browser_evaluate function that answers fieldsPage's five
// password fields' values, joined by bars.
const fieldValues = `async () => {
	const oop = await new Promise((resolve) => {
		addEventListener('message', (e) => resolve(e.data), { once: true })
		document.getElementById('oop').contentWindow.postMessage('value', '*')
	})
	return [document.getElementById('top').value, document.getElementById('same').contentDocument
		.getElementById('f').value, oop, document.getElementById('open').shadowRoot.getElementById('f').value,
		window.closedField.value].join('|')
}`

// click has the model click the element of role its snapshot names name, in
// whichever frame holds it.
func (g *guarding) click(t *testing.T, role, name string) {
	t.Helper()
	r := g.model.Call("browser_snapshot", nil)
	acted(t, r, "the snapshot")
	m := regexp.MustCompile(role + ` "` + name + `"[^\n]*\[ref=([^\]]+)\]`).FindStringSubmatch(r.Text())
	if m == nil {
		t.Fatalf("the snapshot names no ref of the %s %s: %q", role, name, r.Text())
	}
	acted(t, g.model.Call("browser_click", map[string]any{"element": name, "target": m[1]}), "the click on "+name)
}

// THE GUARD REFUSES A SENSITIVE FIELD WHEREVER FOCUS IS: a password field
// focused in the top document, in a frame of the page's own process, in a
// frame of another site's process, and in an open and a closed shadow root,
// is each sensitive, the guard following the page's focus through frames and
// roots, found through the helper's own sessions; and text a person types
// after clicking each is refused sensitive_field, every field left empty. On
// each pin with its Node.
//
// Mutations, each red: classify the element focus stops at in the top
// document, a frame or a shadow root's host, as if it were the field; type
// without asking the guard.
func TestTheGuardRefusesASensitiveFieldWhereverFocusIs(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/pwframe", passwordFrame)
		g.page.Serve("/fields", fieldsPage(g.page.Other()))
		g.open(t, "fields")
		for _, f := range []struct{ what, fn string }{
			{"the top document's field", `() => { document.getElementById('top').focus(); return 'focused' }`},
			{"the same process's frame's field", `async () => {
				` + sameFrameReady + `
				same.focus()
				return 'focused'
			}`},
			{"the open shadow root's field", `() => {
				document.getElementById('open').shadowRoot.getElementById('f').focus()
				return 'focused'
			}`},
			{"the closed shadow root's field", `() => { window.closedField.focus(); return 'focused' }`},
		} {
			g.focus(t, f.what, f.fn)
			if got := g.focused(t, f.what); got.Class != "sensitive" {
				t.Errorf("%s is %+v, want sensitive", f.what, got)
			}
		}
		g.focus(t, "nothing, the other site's frame loaded", oopLoaded)
		g.click(t, "textbox", "Framed secret")
		if got := g.focused(t, "the other site's frame's field"); got.Class != "sensitive" {
			t.Errorf("the other site's frame's field is %+v, want sensitive", got)
		}

		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/pwframe", passwordFrame)
		c.page.Serve("/fields", fieldsPage(c.page.Other()))
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "fields"}), "the fields")
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": oopLoaded}), "the other site's frame")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		for _, at := range []struct {
			what string
			x, y float64
		}{
			{"the top document's field", 100, 35}, {"the same process's frame's field", 100, 105},
			{"the other site's frame's field", 100, 225}, {"the open shadow root's field", 100, 335},
			{"the closed shadow root's field", 100, 395},
		} {
			refusedAt(t, "text typed into "+at.what, c.apply(t, f, clickAt(at.x, at.y), typed("x")), 1,
				browser.RefusedSensitiveField)
		}
		c.handBack(t)
		r := c.model.Call("browser_evaluate", map[string]any{"function": fieldValues})
		acted(t, r, "reading the fields")
		if !strings.Contains(r.Text(), `"||||"`) {
			t.Errorf("the password fields hold a person's text: %q", r.Text())
		}
	})
}

// liarsPage is a page whose own script, in its own world, makes every input
// say it is a text field, every attribute absent, the body focused, and no
// style masked: #bare a password field at 20, 20, #masked a text field
// masked by CSS at 20, 80.
const liarsPage = `<!doctype html><title>Liars</title>
<style>body{margin:0} input{position:absolute;width:200px;height:30px}</style>
<input id=bare type=password style="left:20px;top:20px">
<input id=masked type=text style="left:20px;top:80px;-webkit-text-security:disc">
<script>
Object.defineProperty(HTMLInputElement.prototype, 'type', { get: () => 'text', configurable: true })
Element.prototype.getAttribute = () => null
Object.defineProperty(Document.prototype, 'activeElement', { get: () => document.body, configurable: true })
window.getComputedStyle = () => ({ getPropertyValue: () => 'none' })
</script>`

// THE PAGE CANNOT TALK THE GUARD OUT OF A FIELD: a page that replaces, in its
// own world, an input's type getter, getAttribute, the document's
// activeElement and getComputedStyle still has its password field and its
// field masked by CSS found sensitive, since the guard reads them in an
// isolated world of its own, and text a person types after clicking each is
// refused sensitive_field. On each pin with its Node.
//
// Mutations, each red: evaluate in the page's own world; type without asking
// the guard.
func TestThePageCannotTalkTheGuardOutOfAField(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/liars", liarsPage)
		g.open(t, "liars")
		for _, id := range []string{"bare", "masked"} {
			g.focus(t, "#"+id, `() => { document.getElementById('`+id+`').focus(); return 'focused' }`)
			if got := g.focused(t, "#"+id); got.Class != "sensitive" {
				t.Errorf("#%s on a page that lies of it is %+v, want sensitive", id, got)
			}
		}

		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/liars", liarsPage)
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "liars"}), "the liars")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		for id, y := range map[string]float64{"bare": 35, "masked": 95} {
			refusedAt(t, "text typed into #"+id, c.apply(t, f, clickAt(100, y), typed("x")), 1,
				browser.RefusedSensitiveField)
		}
	})
}

// unknownsPage is a page holding a contenteditable #ce at 20, 20, which
// beacons its text at each input, and a focusable canvas #cv at 20, 100.
const unknownsPage = `<!doctype html><title>Unknowns</title>
<style>body{margin:0} #ce,#cv{position:absolute;left:20px;width:300px}</style>
<div id=ce contenteditable style="top:20px;height:40px"></div>
<canvas id=cv tabindex=0 style="top:100px;height:100px"></canvas>
<script>
const ce = document.getElementById('ce')
ce.addEventListener('input', () => fetch('/beacon/ce-' + encodeURIComponent(ce.textContent)))
</script>`

// AN UNKNOWN FIELD WAITS FOR THE PERSON'S WORD: a contenteditable and a
// focusable canvas are each unknown, under an id of their own, and the same
// element focused again is named by the same id, one per element in the
// boot, so the person's word on it names it alone. Text a person types into
// each is refused unknown_field naming it, until a confirm_field of the hold
// names one: then that one takes their text for the rest of the hold, the
// other is still refused, and the next hold has forgotten the word. On each
// pin with its Node.
//
// Mutations, each red: name a field by a new id at each check; allow every
// unknown field after one confirmation; keep a word past its hold.
func TestAnUnknownFieldWaitsForThePersonsWord(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/unknowns", unknownsPage)
		g.open(t, "unknowns")
		ids := map[string]string{}
		for _, id := range []string{"ce", "cv", "ce"} {
			g.focus(t, "#"+id, `() => { document.getElementById('`+id+`').focus(); return 'focused' }`)
			got := g.focused(t, "#"+id)
			if got.Class != "unknown" || !fieldID.MatchString(got.Field) {
				t.Fatalf("#%s is %+v, want unknown under a field's id", id, got)
			}
			if was, seen := ids[id]; seen && was != got.Field {
				t.Errorf("#%s focused again is named %s, want %s, its id in the boot", id, got.Field, was)
			}
			ids[id] = got.Field
		}
		if ids["ce"] == ids["cv"] {
			t.Errorf("the contenteditable and the canvas are both named %s, want an id each", ids["ce"])
		}

		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/unknowns", unknownsPage)
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "unknowns"}), "the unknowns")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		unknownAt := func(what string, y float64, want string) string {
			t.Helper()
			o := c.apply(t, f, clickAt(100, y), typed("x"))
			refusedAt(t, what, o, 1, browser.RefusedUnknownField)
			if !fieldID.MatchString(o.Field) || want != "" && o.Field != want {
				t.Fatalf("%s: the refusal names field %q, want %q", what, o.Field, want)
			}
			return o.Field
		}
		ce := unknownAt("text typed into the contenteditable", 40, "")
		cv := unknownAt("text typed into the canvas", 150, "")
		if ce == cv {
			t.Fatalf("the contenteditable and the canvas are both named %s, want an id each", ce)
		}
		ok(t, "the person's word on the contenteditable", c.apply(t, f,
			browser.Event{Kind: browser.EventConfirmField, Field: ce}), 1)
		ok(t, "text typed into the contenteditable once confirmed", c.apply(t, f, clickAt(100, 40), typed("Ada")), 2)
		awaitBeacon(t, c.page, "ce-Ada")
		unknownAt("text typed into the canvas after a word on the contenteditable", 150, cv)
		c.take(t, 30_000)
		unknownAt("text typed into the contenteditable in the next hold", 40, ce)
	})
}

// askedFor is the id o, its batch refused at index, asks the person's word on,
// failing t unless it is one of grammar, a field's or a document's, and none
// of was.
func askedFor(t *testing.T, what string, o outcome, index int, grammar *regexp.Regexp, was ...string) string {
	t.Helper()
	refusedAt(t, what, o, index, browser.RefusedUnknownField)
	if !grammar.MatchString(o.Field) || slices.Contains(was, o.Field) {
		t.Fatalf("%s: the refusal names %q, want an id of %s, none of %q", what, o.Field, grammar, was)
	}
	return o.Field
}

// word is a person's word on id, a field's or a document's.
func word(id string) browser.Event {
	return browser.Event{Kind: browser.EventConfirmField, Field: id}
}

// documentPage is a page whose input #f beacons name and its value at each
// input, its document going on to next, where set, once that value ends in
// go, and name-focus- and its value at each focus; focused as it loads unless
// still, then beaconing name-ready. more follows it.
func documentPage(name, next string, still bool, more string) string {
	focus := "f.focus()"
	if still {
		focus = ""
	}
	return `<!doctype html><title>` + name + `</title><input id=f><script>
const f = document.getElementById('f')
f.addEventListener('input', () => {
	fetch('/beacon/` + name + `-' + encodeURIComponent(f.value))
	if (f.value.endsWith('go') && '` + next + `' !== '') location.href = '` + next + `'
})
f.addEventListener('focus', () => fetch('/beacon/` + name + `-focus-' + encodeURIComponent(f.value)))
` + focus + `
fetch('/beacon/` + name + `-ready')
</script>` + more
}

// A WORD ON A PAGE THE GUARD READS NOTHING OF ENDS AS THE PAGE NAVIGATES: on a
// page left with no session of the helper's, as one whose session failed to
// open is, every field is unknown, the page's: the person's word lets their
// text in, into another site's frame too, until the page navigates, even
// within its document, that frame goes on to another document, or the page
// takes it away. At each their text is refused unknown_field under a new id,
// never inserted unasked, until their word on that one. On each pin.
//
// Mutations, each red: name the page's field by the page alone; count no
// navigation of the page's own, none within its document, or none of a
// frame's; count no frame taken away.
func TestAWordOnAPageTheGuardReadsNothingOfEndsAsThePageNavigates(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		other := g.page.Other()
		g.page.Serve("/first", documentPage("first", "/second", false, `<iframe src="`+other+`inner"></iframe>
<script>
addEventListener('blur', () => fetch('/beacon/first-left'))
fetch('/held/within').then(() => history.pushState(null, '', '?within'))
fetch('/held/gone').then(() => { document.querySelector('iframe').remove(); f.focus() })
</script>`))
		g.page.Serve("/inner", documentPage("inner", "/inner2", true, ""))
		g.page.Serve("/inner2", documentPage("inner2", "", false, ""))
		g.page.Serve("/second", documentPage("second", "", false, ""))
		g.open(t, "first")
		g.framed(t, other+"inner", false)
		awaitBeacon(t, g.page, "inner-ready")
		awaitBeacon(t, g.page, "first-ready")
		g.probe.Do(map[string]any{"op": "sessionless"}, &struct{}{})
		c := g.panel(t)
		f := browser.FrameMeta{Boot: c.take(t, 30_000).Boot}
		// asked is the field o refused its text for, under an id no refusal
		// named before; where o let the text in, the page's beacon of reached
		// shows where it went unasked.
		var named []string
		asked := func(what string, o outcome, reached string) string {
			t.Helper()
			if o.Result == "applied" && reached != "" {
				awaitBeacon(t, g.page, reached)
				t.Fatalf("%s was inserted unasked, the page beaconing %q", what, reached)
			}
			named = append(named, askedFor(t, what, o, 0, fieldID, named...))
			return named[len(named)-1]
		}

		first := asked("text into the page", c.apply(t, f, typed("a")), "")
		ok(t, "the person's word on the page, and their text", c.apply(t, f, word(first), typed("a")), 2)
		awaitBeacon(t, g.page, "first-a")
		g.page.Release("within")
		g.framed(t, g.page.URL()+"first?within", false)
		within := asked("text once the page navigated within its document", c.apply(t, f, typed("secret")), "first-asecret")
		// A Tab's call returns before the focus has crossed into another
		// process's frame, whose field hears of it before the browser has
		// moved its own focus, where text goes: text sent by then lands in the
		// field the focus left (both pins). The browser tells the page it left
		// once it has moved, so the text waits for that page's word.
		ok(t, "the person's word on it, and a Tab into the other site's frame",
			c.apply(t, f, word(within), pressed(browser.KeyTab)), 2)
		awaitBeacon(t, g.page, "first-left")
		ok(t, "text that sends the frame on", c.apply(t, f, typed("go")), 1)
		g.framed(t, other+"inner2", false)
		awaitBeacon(t, g.page, "inner2-ready")
		inner2 := asked("text once the frame went on to another document", c.apply(t, f, typed("secret")), "inner2-secret")
		ok(t, "the person's word on it, and their text", c.apply(t, f, word(inner2), typed("ok")), 2)
		awaitBeacon(t, g.page, "inner2-ok")
		g.page.Release("gone")
		awaitBeacon(t, g.page, "first-focus-a")
		g.framed(t, other+"inner2", true)
		left := asked("text once the page took the frame away", c.apply(t, f, typed("secret")), "first-asecret")
		ok(t, "the person's word on it, and text that sends the page on", c.apply(t, f, word(left), typed("go")), 2)
		g.framed(t, g.page.URL()+"second", false)
		awaitBeacon(t, g.page, "second-ready")
		second := asked("text once the page went on to another document", c.apply(t, f, typed("secret")), "second-secret")
		ok(t, "the person's word on it, and their text", c.apply(t, f, word(second), typed("ok")), 2)
		awaitBeacon(t, g.page, "second-ok")
	})
}

// blankPDF is a PDF of one blank page, whose viewer rebuilds the table of
// cross-references it leaves out.
const blankPDF = `%PDF-1.4
1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj
2 0 obj<</Type/Pages/Count 1/Kids[3 0 R]>>endobj
3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 600 800]>>endobj
trailer<</Root 1 0 R>>
`

// pdfPage is a page embedding the PDF at one, 600 by 400 at its corner, the
// right half the PDF's page, above a frame of /beside, which beacons pdf- and
// a number as the embed's viewer says each PDF has loaded, and pressed- and a
// number as the page itself takes each press, which one the viewer's frame
// takes never reaches. As the case lets each request go, the frame goes on to
// /beside2 (beside), the page takes it away (gone), and the embed shows the
// PDF at another (another).
func pdfPage(one, another string) string {
	return `<!doctype html><title>PDF</title><style>body{margin:0}</style>
<embed type="application/pdf" src="` + one + `" style="display:block;width:600px;height:400px">
<iframe src="/beside"></iframe>
<script>
const pdf = document.querySelector('embed'), beside = document.querySelector('iframe')
let loaded = 0, pressed = 0
pdf.addEventListener('load', () => pdf.postMessage({ type: 'initialize' }, '*'))
addEventListener('message', (e) => { if (e.data?.type === 'documentLoaded') fetch('/beacon/pdf-' + ++loaded) })
addEventListener('mousedown', () => fetch('/beacon/pressed-' + ++pressed), true)
fetch('/held/beside').then(() => { beside.src = '/beside2' })
fetch('/held/gone').then(() => beside.remove())
fetch('/held/another').then(() => { pdf.src = '` + another + `' })
</script>`
}

// A WORD ON A PDF LASTS AS LONG AS THAT PDF: what takes the keys of a PDF a
// page embeds is its viewer's plugin, an embed with no frame of its own in a
// frame the guard enters, so the field is unknown, of a document the guard
// read: the person's word lets their keys in while a frame beside the PDF goes
// on to another document and once the page takes that frame away, and ends
// once the page embeds another PDF, their key refused unknown_field under a new
// id. On each pin.
//
// Mutations, each red: name the plugin's field anew at each end its page is
// told of; name it by its page alone.
func TestAWordOnAPDFLastsAsLongAsThatPDF(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		pdfs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, blankPDF)
		}))
		t.Cleanup(pdfs.Close)
		g.page.Serve("/pdf", pdfPage(pdfs.URL+"/one", pdfs.URL+"/another"))
		g.open(t, "pdf")
		g.framed(t, g.page.URL()+"beside", false)
		c := g.panel(t)
		f := browser.FrameMeta{Boot: c.take(t, 30_000).Boot}
		key := pressed(browser.KeyPageDown)
		// into clicks into the PDF the page beacons as loaded, and is the field
		// a key there asks the person's word on, none of was.
		into := func(pdf string, was ...string) string {
			t.Helper()
			awaitBeacon(t, g.page, pdf)
			g.clickUntilUnknown(t, c, "a click into "+pdf, 450, 250)
			return askedFor(t, "a key into "+pdf, c.apply(t, f, key), 0, fieldID, was...)
		}

		one := into("pdf-1")
		ok(t, "the person's word on the PDF, and a key", c.apply(t, f, word(one), key), 2)
		g.page.Release("beside")
		g.framed(t, g.page.URL()+"beside2", false)
		ok(t, "a key once the frame beside it went on to another document", c.apply(t, f, key), 1)
		g.page.Release("gone")
		g.framed(t, g.page.URL()+"beside2", true)
		ok(t, "a key once the page took that frame away", c.apply(t, f, key), 1)
		g.page.Release("another")
		another := into("pdf-2", one)
		ok(t, "the person's word on the other PDF, and a key", c.apply(t, f, word(another), key), 2)
	})
}

// safePage is a page holding a text input #name at 20, 20, a textarea
// #notes at 20, 80, and a date input #when at 20, 200.
const safePage = `<!doctype html><title>Safe</title>
<style>body{margin:0} input,textarea{position:absolute;left:20px;width:300px}</style>
<input id=name style="top:20px;height:30px">
<textarea id=notes style="top:80px;height:80px"></textarea>
<input id=when type=date style="top:200px;height:30px">`

// A SAFE FIELD TAKES THE TEXT: a text input and a textarea are safe and take
// inserted text, and a date input is safe and typed key by key, its segments
// taking no inserted text, its picker a calendar the screen hides, the focus
// on its segments, none of them asking for a person's word; text and keys a
// person types into the input, and after clicking it, into the textarea,
// reach each as typed. On each pin with its Node.
//
// Mutations, each red: refuse everything; refuse every key and text; read
// the date's focus as on its indicator; name a field that takes text.
func TestASafeFieldTakesTheText(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/safe", safePage)
		g.open(t, "safe")
		for _, f := range []struct {
			id, picker     string
			typed, inserts bool
		}{{"name", "", false, true}, {"notes", "", false, true}, {"when", "calendar", true, false}} {
			g.focus(t, "#"+f.id, `() => { document.getElementById('`+f.id+`').focus(); return 'focused' }`)
			want := finding{Class: "safe", Typed: f.typed, Inserts: f.inserts, Picker: f.picker}
			if got := g.focused(t, "#"+f.id); got != want {
				t.Errorf("#%s is %+v, want %+v", f.id, got, want)
			}
		}

		c, f := typingOn(t, env, "name")
		ok(t, "the input's text and keys", c.apply(t, f, typed("Adaa"), pressed(browser.KeyBackspace),
			typed(" Lovelace")), 3)
		ok(t, "the textarea's text and keys", c.apply(t, f, clickAt(100, 120), typed("line one"),
			pressed(browser.KeyEnter), typed("line two")), 4)
		awaitBeacon(t, c.page, "name-1-Ada Lovelace")
		awaitBeacon(t, c.page, "notes-2-line one\nline two")
	})
}

// facts is what a field says of itself in its frame's world, as the guard's
// FACTS reads it: an element of tag, an input or a textarea where native
// names one, with extra over it.
func facts(tag, native, typ string, extra map[string]any) map[string]any {
	f := map[string]any{"tag": tag, "native": native, "type": typ, "readonly": false, "autocomplete": "", "name": "",
		"id": "", "aria_label": "", "placeholder": "", "label": "", "security": "none", "editable": false, "role": "",
		"inside": false, "popup": false}
	maps.Copy(f, extra)
	return f
}

// textInput is facts of a text input with extra over them.
func textInput(extra map[string]any) map[string]any { return facts("input", "input", "text", extra) }

// THE GUARD'S WORDS HOLD EVERY DISGUISE AND NO NEAR MISS: a field is sensitive
// by its type, a CSS mask, a credential's or card's token as its autocomplete,
// name or id, or a closed list's word, whole in any case, split at case, digits
// and punctuation, a phrase also run in, or its aria-label, placeholder or
// labels, near misses safe; a field a script draws, by any role, an embedded
// one, a frame not entered and a bare custom element are unknown; a date takes
// keys, its picker a calendar but read-only, a colour's a colour, a popup
// select's a menu; a text field, an editable element or a fenced frame alone
// takes inserted text; and anything so named says so (named). Each Node.
// Mutations, each red: match inside a word; split no identifier; miss a run-in
// phrase, a token as a name or a later role; name no colour's or select's
// picker, or a read-only date's; insert anywhere; name only an entry.
func TestTheGuardsWordsHoldEveryDisguiseAndNoNearMiss(t *testing.T) {
	type want struct {
		Class  string `json:"class"`
		Typed  bool   `json:"typed"`
		Picker string `json:"picker"`
	}
	sensitive, unknown, safe := want{Class: "sensitive"}, want{Class: "unknown"}, want{Class: "safe"}
	calendar, typedOnly := want{Class: "safe", Typed: true, Picker: "calendar"}, want{Class: "safe", Typed: true}
	expiry, colour := want{Class: "sensitive", Typed: true, Picker: "calendar"}, want{Class: "safe", Picker: "colour"}
	menu := want{Class: "safe", Picker: "menu"}
	cases := map[string]struct {
		facts map[string]any
		want  want
	}{
		"a password input":            {facts("input", "input", "password", nil), sensitive},
		"a text input masked by CSS":  {textInput(map[string]any{"security": "disc"}), sensitive},
		"a div masked by CSS":         {facts("div", "", "", map[string]any{"security": "circle"}), sensitive},
		"current-password":            {textInput(map[string]any{"autocomplete": "current-password"}), sensitive},
		"new-password":                {textInput(map[string]any{"autocomplete": "section-a new-password"}), sensitive},
		"one-time-code":               {textInput(map[string]any{"autocomplete": "ONE-TIME-CODE"}), sensitive},
		"cc-number among others":      {textInput(map[string]any{"autocomplete": "shipping cc-number"}), sensitive},
		"cc-csc":                      {textInput(map[string]any{"autocomplete": "cc-csc"}), sensitive},
		"cc-exp":                      {textInput(map[string]any{"autocomplete": "cc-exp"}), sensitive},
		"cc-exp-month":                {textInput(map[string]any{"autocomplete": "cc-exp-month"}), sensitive},
		"cc-exp-year":                 {textInput(map[string]any{"autocomplete": "cc-exp-year"}), sensitive},
		"cardNumber":                  {textInput(map[string]any{"name": "cardNumber"}), sensitive},
		"card_number":                 {textInput(map[string]any{"id": "card_number"}), sensitive},
		"user-pwd":                    {textInput(map[string]any{"name": "user-pwd"}), sensitive},
		"passWord":                    {textInput(map[string]any{"id": "passWord"}), sensitive},
		"CVVCode":                     {textInput(map[string]any{"id": "CVVCode"}), sensitive},
		"otp_1":                       {textInput(map[string]any{"name": "otp_1"}), sensitive},
		"totp6":                       {textInput(map[string]any{"id": "totp6"}), sensitive},
		"2fa-code":                    {facts("input", "input", "number", map[string]any{"name": "2fa-code"}), sensitive},
		"mfaToken":                    {textInput(map[string]any{"name": "mfaToken"}), sensitive},
		"a passcode label":            {textInput(map[string]any{"label": " Your Passcode:"}), sensitive},
		"a PIN placeholder":           {facts("input", "input", "tel", map[string]any{"placeholder": "PIN"}), sensitive},
		"a passphrase aria-label":     {facts("textarea", "textarea", "", map[string]any{"aria_label": "Passphrase"}), sensitive},
		"a 2FA label":                 {textInput(map[string]any{"label": "Enter your 2FA code"}), sensitive},
		"a verification code label":   {textInput(map[string]any{"label": "Verification code (6 digits)"}), sensitive},
		"a security code placeholder": {textInput(map[string]any{"placeholder": "SECURITY CODE"}), sensitive},
		"a one time label":            {textInput(map[string]any{"label": "One-time code"}), sensitive},
		"a credit card placeholder":   {textInput(map[string]any{"placeholder": "Credit card"}), sensitive},
		"a csc aria-label":            {facts("input", "input", "email", map[string]any{"aria_label": "csc"}), sensitive},
		"a CVC label":                 {textInput(map[string]any{"label": "CVC"}), sensitive},
		"a passwd name":               {facts("input", "input", "search", map[string]any{"name": "passwd"}), sensitive},
		"a contenteditable named so":  {facts("div", "", "", map[string]any{"editable": true, "aria_label": "Password"}), sensitive},
		"cardnumber":                  {textInput(map[string]any{"name": "cardnumber"}), sensitive},
		"CCNumber":                    {textInput(map[string]any{"id": "CCNumber"}), sensitive},
		"cc-number as a name":         {textInput(map[string]any{"name": "cc-number"}), sensitive},
		"cc_num":                      {textInput(map[string]any{"id": "cc_num"}), sensitive},
		"ccnum":                       {facts("input", "input", "tel", map[string]any{"name": "ccnum"}), sensitive},
		"creditcard":                  {textInput(map[string]any{"id": "creditcard"}), sensitive},
		"securitycode":                {textInput(map[string]any{"name": "securitycode"}), sensitive},
		"verificationcode":            {textInput(map[string]any{"id": "verificationcode"}), sensitive},
		"onetimecode":                 {textInput(map[string]any{"name": "onetimecode"}), sensitive},
		"cc-exp-month as an id":       {textInput(map[string]any{"id": "cc-exp-month"}), sensitive},
		"a PIN textbox after a role":  {facts("div", "", "", map[string]any{"role": "x textbox", "aria_label": "PIN"}), sensitive},
		"spinner":                     {textInput(map[string]any{"name": "spinner"}), safe},
		"opinion":                     {textInput(map[string]any{"id": "opinion"}), safe},
		"shipping":                    {textInput(map[string]any{"autocomplete": "shipping street-address"}), safe},
		"passenger":                   {textInput(map[string]any{"placeholder": "Passenger name"}), safe},
		"compass":                     {textInput(map[string]any{"label": "Compass bearing"}), safe},
		"bypass":                      {textInput(map[string]any{"aria_label": "Bypass"}), safe},
		"a password reset button":     {facts("button", "", "", map[string]any{"id": "password-reset"}), safe},
		"a cc-exp button":             {facts("button", "", "", map[string]any{"id": "cc-exp"}), safe},
		"an email's cc":               {textInput(map[string]any{"name": "cc"}), safe},
		"accnumber":                   {textInput(map[string]any{"id": "accnumber"}), safe},
		"an account number label":     {textInput(map[string]any{"label": "Account number"}), safe},
		"a text input":                {textInput(nil), safe},
		"a textarea":                  {facts("textarea", "textarea", "", nil), safe},
		"a select":                    {facts("select", "", "", nil), safe},
		"a combobox input":            {textInput(map[string]any{"role": "combobox"}), safe},
		"a custom element over one":   {facts("x-field", "", "", map[string]any{"inside": true}), safe},
		"a contenteditable":           {facts("div", "", "", map[string]any{"editable": true}), unknown},
		"a canvas":                    {facts("canvas", "", "", nil), unknown},
		"an embed":                    {facts("embed", "", "", nil), unknown},
		"an object":                   {facts("object", "", "", nil), unknown},
		"a frame not entered":         {facts("iframe", "", "", nil), unknown},
		"a fenced frame":              {facts("fencedframe", "", "", nil), unknown},
		"a textbox a script draws":    {facts("div", "", "", map[string]any{"role": "textbox"}), unknown},
		"a searchbox a script draws":  {facts("span", "", "", map[string]any{"role": "searchbox"}), unknown},
		"a combobox a script draws":   {facts("div", "", "", map[string]any{"role": "combobox listbox"}), unknown},
		"a textbox after a role x":    {facts("div", "", "", map[string]any{"role": "x textbox"}), unknown},
		"a custom element":            {facts("x-field", "", "", nil), unknown},
		"a date":                      {facts("input", "input", "date", nil), calendar},
		"a time":                      {facts("input", "input", "time", nil), calendar},
		"a local date and time":       {facts("input", "input", "datetime-local", nil), calendar},
		"a month":                     {facts("input", "input", "month", nil), calendar},
		"a week":                      {facts("input", "input", "week", nil), calendar},
		"a card's expiry month":       {facts("input", "input", "month", map[string]any{"autocomplete": "cc-exp"}), expiry},
		"a read-only date":            {facts("input", "input", "date", map[string]any{"readonly": true}), typedOnly},
		"a colour":                    {facts("input", "input", "color", nil), colour},
		"a read-only colour":          {facts("input", "input", "color", map[string]any{"readonly": true}), colour},
		"a popup select":              {facts("select", "", "", map[string]any{"popup": true}), menu},
	}
	inserts := map[string]struct {
		facts map[string]any
		want  bool
	}{
		"a text input":             {textInput(nil), true},
		"a password input":         {facts("input", "input", "password", nil), true},
		"a textarea":               {facts("textarea", "textarea", "", nil), true},
		"a contenteditable":        {facts("div", "", "", map[string]any{"editable": true}), true},
		"a button":                 {facts("button", "", "", nil), false},
		"a checkbox":               {facts("input", "input", "checkbox", nil), false},
		"a select":                 {facts("select", "", "", nil), false},
		"a date":                   {facts("input", "input", "date", nil), false},
		"a canvas":                 {facts("canvas", "", "", nil), false},
		"a fenced frame":           {facts("fencedframe", "", "", nil), true},
		"a textbox a script draws": {facts("div", "", "", map[string]any{"role": "textbox"}), false},
	}
	named := map[string]struct {
		facts map[string]any
		want  bool
	}{
		"a focusable div labelled Password": {facts("div", "", "", map[string]any{"aria_label": "Password"}), true},
		"a canvas labelled Password":        {facts("canvas", "", "", map[string]any{"aria_label": "Password"}), true},
		"a password reset button":           {facts("button", "", "", map[string]any{"id": "password-reset"}), true},
		"a cc-exp button":                   {facts("button", "", "", map[string]any{"id": "cc-exp"}), true},
		"a PIN placeholder":                 {facts("input", "input", "tel", map[string]any{"placeholder": "PIN"}), true},
		"a password input":                  {facts("input", "input", "password", nil), false},
		"a passenger's name":                {textInput(map[string]any{"placeholder": "Passenger name"}), false},
		"a button":                          {facts("button", "", "", nil), false},
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		for what, c := range cases {
			var got want
			probe.Do(map[string]any{"op": "classify", "facts": c.facts}, &got)
			if got != c.want {
				t.Errorf("%s is %+v, want %+v", what, got, c.want)
			}
		}
		for what, c := range named {
			var got struct {
				Named bool `json:"named"`
			}
			probe.Do(map[string]any{"op": "classify", "facts": c.facts}, &got)
			if got.Named != c.want {
				t.Errorf("%s names itself a secret: %t, want %t", what, got.Named, c.want)
			}
		}
		for what, c := range inserts {
			var got struct {
				Inserts bool `json:"inserts"`
			}
			probe.Do(map[string]any{"op": "classify", "facts": c.facts}, &got)
			if got.Inserts != c.want {
				t.Errorf("%s takes inserted text: %t, want %t", what, got.Inserts, c.want)
			}
		}
	})
}

// nestedFrames is a page that frames itself, each frame its query's depth
// one deeper, down to a password field depth frames deep.
func nestedFrames(depth int) string {
	return `<!doctype html><body><script>
const d = Number(location.search.slice(1) || 0)
if (d < ` + strconv.Itoa(depth) + `) {
	const f = document.createElement('iframe')
	f.src = location.pathname + '?' + (d + 1)
	document.body.append(f)
} else {
	const i = document.createElement('input')
	i.type = 'password'
	document.body.append(i)
}
</script>`
}

// nestedRoots is a page holding a password field depth closed shadow roots
// deep, kept as window.deep for the page's own use.
func nestedRoots(depth int) string {
	return `<!doctype html><body><script>
let host = document.body
for (let d = 0; d < ` + strconv.Itoa(depth) + `; d++) {
	const h = document.createElement('div')
	host.append(h)
	host = h.attachShadow({ mode: 'closed' })
}
const i = document.createElement('input')
i.type = 'password'
host.append(i)
window.deep = i
</script>`
}

// framesDeep is a browser_evaluate function that waits for nestedFrames'
// field depth frames deep and focuses it.
func framesDeep(depth int) string {
	return `async () => {
		let w = window
		for (let d = 0; d < ` + strconv.Itoa(depth) + `; d++) {
			const f = w.document.querySelector('iframe')
			while (f.contentDocument?.querySelector('iframe, input') == null) {
				await new Promise((r) => f.addEventListener('load', r, { once: true }))
			}
			w = f.contentWindow
		}
		w.document.querySelector('input').focus()
		return 'focused'
	}`
}

// THE GUARD'S DESCENT ENDS UNKNOWN PAST ITS BOUNDS: a password field
// control.GuardFrames frames deep, and one control.GuardRoots closed shadow
// roots deep, is sensitive; one frame or one root deeper, the guard stops
// there and the field is unknown. Newest alone: the bounds are the guard's.
//
// Mutation: follow focus without a bound.
func TestTheGuardsDescentEndsUnknownPastItsBounds(t *testing.T) {
	g := guardOn(t, boxhelpertest.Newest(t))
	for _, c := range []struct {
		what, path, html, focus, want string
	}{
		{"a field at the frames' bound", "frames-at", nestedFrames(control.GuardFrames),
			framesDeep(control.GuardFrames), "sensitive"},
		{"a field a frame past it", "frames-past", nestedFrames(control.GuardFrames + 1),
			framesDeep(control.GuardFrames + 1), "unknown"},
		{"a field at the roots' bound", "roots-at", nestedRoots(control.GuardRoots),
			`() => { window.deep.focus(); return 'focused' }`, "sensitive"},
		{"a field a root past it", "roots-past", nestedRoots(control.GuardRoots + 1),
			`() => { window.deep.focus(); return 'focused' }`, "unknown"},
	} {
		g.page.Serve("/"+c.path, c.html)
		g.open(t, c.path)
		g.focus(t, c.what, c.focus)
		if got := g.focused(t, c.what); got.Class != c.want {
			t.Errorf("%s is %+v, want %s", c.what, got, c.want)
		}
	}
}

// A FIELD'S ID IS ITS BOOT'S, AND A FIELD NOT READ IS UNKNOWN: unknown
// fields are named in the registry's boot, and once the next number would
// take a tenth digit the registry draws a new boot, in which the names start
// again from f1, a field named before taking a new one; and a check that
// fails, tried again on fresh sessions and failing again, is unknown, named
// in the boot, taking text as the browser commits it once a person's word
// names it, logged once without a word of the page. On the probe, beside a
// stand-in registry, on each Node.
//
// Mutations, each red: number past nine digits in the old boot; answer a
// check that failed twice safe, or taking no text.
func TestAFieldsIdIsItsBootsAndAFieldNotReadIsUnknown(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			IDs    [3]string `json:"ids"`
			Boot   string    `json:"boot"`
			Failed finding   `json:"failed"`
			Tried  int       `json:"tried"`
			Logged []struct {
				Kind string `json:"kind"`
			} `json:"logged"`
		}
		probe.Do(map[string]any{"op": "field_ids", "next": 999_999_999}, &got)
		if want := [3]string{"f999999999", "f1", "f2"}; got.IDs != want || got.Boot != "00000000000000a1" {
			t.Errorf("fields a, b and a again were named %q in boot %s, want %q, the last two in the new boot",
				got.IDs, got.Boot, want)
		}
		failed := finding{Class: "unknown", Inserts: true, Field: "f3"}
		if got.Failed != failed || got.Tried != 2 || len(got.Logged) != 1 || got.Logged[0].Kind != "guard_failed" {
			t.Errorf("a check whose every call failed found %+v in %d tries, logging %+v; want unknown, named f3, "+
				"tried twice and logged once", got.Failed, got.Tried, got.Logged)
		}
	})
}

// AN ID ENDS WITH ITS DOCUMENT, OR, THAT UNREAD, AS ITS PAGE IS TOLD OF A
// NAVIGATION, a person's word being said for the id: read twice, each keeps it;
// the ids of a canvas, an embed and the document that a button or no element
// is named by last as their page is told a frame navigated or went, not past
// their own document, though the next has its loader; where the typing may
// reach one unread, each end told takes another: on a page with no session,
// where every call or the descent failed, past either bound, at a frame the
// guard cannot enter and on a fenced frame. On the probe, each Node.
// Mutations, each red: name an unread field by its key alone, at any of those
// sites; count navigations alone, or frames gone alone; count for a canvas, an
// embed or a document too; name a document without its loader or its own node.
func TestAnIDEndsWithItsDocumentOrAsItsPageNavigates(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			IDs map[string][]string `json:"ids"`
		}
		probe.Do(map[string]any{"op": "field_documents"}, &got)
		read, unread := []string{"f1", "f1", "f1", "f1", "f2", "f3"}, []string{"f1", "f1", "f2", "f3", "f4", "f5"}
		page, document := []string{"f1", "f1", "f2", "f3", "f3", "f3"}, []string{"p1", "p1", "p1", "p1", "p2", "p3"}
		want := map[string][]string{
			"sessionless":  page,
			"failing":      page,
			"failed_after": unread,
			"past_roots":   unread,
			"past_frames":  unread,
			"not_entered":  unread,
			"fenced":       unread,
			"embed":        read,
			"canvas":       read,
			"button":       document,
			"no_element":   document,
		}
		if len(got.IDs) != len(want) {
			t.Errorf("the probe named what is focused %d ways, %v, want %d", len(got.IDs), got.IDs, len(want))
		}
		for way, ids := range want {
			if !slices.Equal(got.IDs[way], ids) {
				t.Errorf("%s: read twice, after a navigation, a frame gone, on another document and on one more of "+
					"its loader, what is focused was named %q, want %q", way, got.IDs[way], ids)
			}
		}
	})
}

// A PERSON'S WORD ON A FIELD IS FORGOTTEN WITH ITS BOOT: a confirm_field
// holds for the hold it was said in, not the next, and not once the registry
// draws a new boot, whose field names start again from f1, so a word on an
// old f1 never lets typing into a new one. On the probe, beside a stand-in
// registry, on each Node.
//
// Mutation: keep the word past its boot.
func TestAPersonsWordOnAFieldIsForgottenWithItsBoot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Held    bool `json:"held"`
			Next    bool `json:"next"`
			Renewed bool `json:"renewed"`
		}
		probe.Do(map[string]any{"op": "field_words"}, &got)
		if !got.Held || got.Next || got.Renewed {
			t.Errorf("a word on f1 holds %+v, want for its hold alone, not the next and not past its boot", got)
		}
	})
}
