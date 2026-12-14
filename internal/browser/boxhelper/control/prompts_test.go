package control_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// The words the cases' pages ask a person, each holding `<`, `>` and `&`,
// which a page writes as itself and nothing on the way may rewrite.
const (
	confirmWords  = "Keep <b>this</b> & go on?"
	alertWords    = "Nobody <answers> & so on"
	hoverWords    = "Moved <over> & held"
	promptWords   = "Name it, <then> & go:\nline two"
	promptDefault = "a <default> & more"
)

// jsText is s as a JavaScript string literal, written as itself.
func jsText(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// asked is the next state the case's relay carries that match holds, as the
// hub reads it: a state the hub refuses fails the case.
func (h *holding) asked(t *testing.T, what string, match func(browser.State) bool) browser.State {
	t.Helper()
	var got browser.State
	h.relay.Next("state", what, func(r boxhelpertest.Record) bool {
		var doc map[string]json.RawMessage
		r.Decode(t, &doc)
		delete(doc, "t")
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		s, err := browser.ParseState(body)
		if err != nil {
			t.Fatalf("%s: the hub refuses the box's state %s: %v", what, r.Header, err)
		}
		if !match(s) {
			return false
		}
		got = s
		return true
	})
	return got
}

// front is the id of s's tab in front, "" where none is.
func front(s browser.State) string {
	for _, tab := range s.Tabs {
		if tab.Front {
			return tab.ID
		}
	}
	return ""
}

// disconnected matches the check-in that says the job's model connection no
// longer holds the browser.
func disconnected(t *testing.T) func(boxhelpertest.Record) bool {
	return func(r boxhelpertest.Record) bool {
		var c browser.Checkin
		r.Decode(t, &c)
		return !c.Connected
	}
}

// askButton is a browser_evaluate function that puts a button #ask on the
// page, whose click opens a confirm of words and fetches answered- and the
// answer.
func askButton(t *testing.T, words string) string {
	return `() => {
		const b = document.createElement('button')
		b.id = 'ask'
		b.textContent = 'Ask'
		b.onclick = () => fetch('/held/answered-' + confirm(` + jsText(t, words) + `))
		document.body.append(b)
		return 'armed'
	}`
}

// listed fails t unless s lists one dialog, of kind, on the tab in front,
// with message and def as its page wrote them.
func listed(t *testing.T, what string, s browser.State, kind browser.DialogType, message, def string) {
	t.Helper()
	want := []browser.Dialog{{Tab: front(s), Type: kind, Message: message, Default: def}}
	got := slices.Clone(s.Dialogs)
	for i := range got {
		if !strings.HasPrefix(got[i].ID, "d") {
			t.Errorf("%s: dialog %d's id is %q", what, i, got[i].ID)
		}
		got[i].ID = ""
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: the state lists %+v, want %+v", what, s.Dialogs, want)
	}
}

// A DIALOG NOBODY WOULD ANSWER IS CLOSED AS PLAYWRIGHT CLOSES IT: the box
// listens for every dialog, and a listener stops Playwright's own default, so
// the box applies it itself. A confirm its page opens while the model's
// connection listens on that page is held for the model, listed in the state
// as the page wrote it, until the model answers it; with no model connection
// and no hold, an alert is dismissed and a beforeunload accepted, so the page
// goes on as it would without the box's listener, and neither is listed. On
// each pin with its Node: the dialogs and Playwright's emitter are the pin's.
//
// Mutations, each red: let every dialog wait; dismiss a beforeunload; close
// a dialog the model's connection listens for.
func TestADialogNobodyWouldAnswerIsClosedAsPlaywrightClosesIt(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		h := holdOn(t, env, boxhelpertest.Options{})
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": askButton(t, confirmWords)}),
			"the button that asks")
		if r := h.model.Call("browser_click", map[string]any{"target": "#ask"}); r.Error != nil {
			t.Fatalf("the click that opens the confirm was answered %+v", r.Error)
		}
		shown := h.asked(t, "the confirm the model's connection listens for", func(s browser.State) bool {
			return len(s.Dialogs) > 0
		})
		listed(t, "the confirm held for the model", shown, browser.DialogConfirm, confirmWords, "")
		answering := h.model.Begin("browser_handle_dialog", map[string]any{"accept": true})
		h.page.Arrived("answered-true")
		h.page.Release("answered-true")
		acted(t, answering.Await(), "the model's answer to the confirm")
		h.asked(t, "no dialog once the model answered it", func(s browser.State) bool { return len(s.Dialogs) == 0 })

		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": `() => {
			addEventListener('beforeunload', (e) => { e.preventDefault(); e.returnValue = '' })
			fetch('/held/alert')
				.then(() => { alert(` + jsText(t, alertWords) + `); return fetch('/held/alerted') })
				.then(() => { location.href = '/held/left' })
			return 'armed'
		}`}), "the alert and the leaving, armed")
		acted(t, h.model.Call("browser_click", map[string]any{"target": "p"}), "a click, so the page may ask to stay")
		h.model.Close()
		h.relay.Next("checkin", "the check-in once the model connection closed", disconnected(t))
		h.page.Release("alert")
		h.page.Arrived("alerted")
		h.page.Release("alerted")
		h.page.Arrived("left")
		for _, r := range h.relay.Records() {
			if r.T == "state" && (strings.Contains(string(r.Header), "Nobody") ||
				strings.Contains(string(r.Header), `"beforeunload"`)) {
				t.Errorf("a dialog nobody would answer was listed: %s", r.Header)
			}
		}
	})
}

// A DIALOG OPEN BEFORE THE TAKE IS SHOWN TO THE PERSON: a confirm the model's
// own click opened, which its connection holds, is listed in the state the
// hold placed after it is reported in, since the box listens for dialogs from
// the supervisor's start, never from a take; the hold's end leaves it open
// for the model, whose answer reaches the page; and the next one, the
// person's dismiss answers. On each pin with its Node.
//
// Mutations, each red: listen for dialogs only from the take; close every
// dialog still open at a hold's end; accept a dialog the person dismisses.
func TestADialogOpenBeforeTheTakeIsShownToThePerson(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		h := holdOn(t, env, boxhelpertest.Options{})
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": askButton(t, confirmWords)}),
			"the button that asks")
		if r := h.model.Call("browser_click", map[string]any{"target": "#ask"}); r.Error != nil {
			t.Fatalf("the click that opens the confirm was answered %+v", r.Error)
		}
		h.relay.Send(holdOf(jobA, 1))
		taken := h.asked(t, "the hold placed over the open confirm", func(s browser.State) bool {
			return s.Hold != nil && s.Hold.Epoch == 1 && len(s.Dialogs) > 0
		})
		listed(t, "the confirm open at the take", taken, browser.DialogConfirm, confirmWords, "")
		h.relay.Send(released)
		h.asked(t, "the hold released", func(s browser.State) bool { return s.Hold == nil })
		toldOnce(t, h.model.Call("browser_snapshot", nil), "the first call once the hold ended", lost)
		answering := h.model.Begin("browser_handle_dialog", map[string]any{"accept": true})
		h.page.Arrived("answered-true")
		h.page.Release("answered-true")
		acted(t, answering.Await(), "the model's answer to the confirm the hold left open")
		h.asked(t, "no dialog once the model answered it", func(s browser.State) bool { return len(s.Dialogs) == 0 })

		if r := h.model.Call("browser_click", map[string]any{"target": "#ask"}); r.Error != nil {
			t.Fatalf("the click that opens the next confirm was answered %+v", r.Error)
		}
		h.relay.Send(holdOf(jobA, 2))
		next := h.asked(t, "the next hold held over the next confirm", func(s browser.State) bool {
			return s.Hold != nil && s.Hold.Epoch == 2 && s.Hold.Phase == browser.HoldHeld && len(s.Dialogs) > 0
		})
		c := &panel{holding: h, epoch: 2}
		ok(t, "the person's dismiss", c.apply(t, browser.FrameMeta{Boot: next.Boot}, browser.Event{
			Kind: browser.EventDialog, Dialog: next.Dialogs[0].ID, Action: string(browser.DialogDismiss)}), 1)
		h.page.Arrived("answered-false")
		h.page.Release("answered-false")
		h.asked(t, "no dialog once the person dismissed it", func(s browser.State) bool { return len(s.Dialogs) == 0 })
	})
}

// dialogsPage is a browser_evaluate function that puts on the page a button
// for each dialog a person answers, #alert, opening it on a press, #confirm,
// #prompt, and #hover, opening an alert once as the mouse moves over it, 60 px
// apart from 20, 20, each beaconing its answer, and asks before the page
// leaves.
func dialogsPage(t *testing.T) string {
	return `() => {
		const add = (id, top, f, on = 'onclick') => {
			const b = document.createElement('button')
			b.id = id
			b.textContent = id
			b.style.cssText = 'position:absolute;left:20px;top:' + top + 'px;width:200px;height:40px'
			b[on] = f
			document.body.append(b)
		}
		add('alert', 20, () => { alert(` + jsText(t, alertWords) + `); fetch('/beacon/alert-done') }, 'onmousedown')
		add('confirm', 80, () => fetch('/beacon/confirm-' + confirm(` + jsText(t, confirmWords) + `)))
		add('prompt', 140, () => fetch('/beacon/prompt-' + encodeURIComponent(prompt(` + jsText(t, promptWords) +
		`, ` + jsText(t, promptDefault) + `))))
		let over = false
		add('hover', 200, () => {
			if (over) return
			over = true
			alert(` + jsText(t, hoverWords) + `)
			fetch('/beacon/hover-done')
		}, 'onmouseover')
		onbeforeunload = (e) => { e.preventDefault(); e.returnValue = '' }
		return 'armed'
	}`
}

// AN OPEN DIALOG REACHES THE PANEL AND THE ANSWER CLOSES IT: an alert a
// person's press opens, a confirm and a prompt with a default their clicks
// open, an alert a wheel's move opens, each event applied as its dialog opens
// though the browser holds the press or the wheel, and a page asking before a
// person's reload leaves it, are each listed in the state, refuse a click
// under them (dialog_open), and are answered by the person's dialog event:
// the page reads the answer, a prompt its default or the person's text once
// their word names it; an answer to one closed is no_dialog, and the model's
// next call meets no dialog its server holds. On each pin with its Node.
//
// Mutations, each red: wait for a press or a wheel past its dialog; answer a
// prompt with nothing, or with its default whatever its text; click under one.
func TestAnOpenDialogReachesThePanelAndTheAnswerClosesIt(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": dialogsPage(t)}), "the buttons")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		seen, closed := 0, ""
		for _, d := range []struct {
			what       string
			open       browser.Event
			kind       browser.DialogType
			words, def string
			action     browser.DialogAction
			text       string
			beacon     string
		}{
			{"the press's alert", clickAt(120, 40), browser.DialogAlert, alertWords, "", browser.DialogAccept, "",
				"alert-done"},
			{"the confirm", clickAt(120, 100), browser.DialogConfirm, confirmWords, "", browser.DialogDismiss, "",
				"confirm-false"},
			{"the prompt", clickAt(120, 160), browser.DialogPrompt, promptWords, promptDefault, browser.DialogAccept,
				"", "prompt-" + promptDefault},
			{"the prompt answered in the person's words", clickAt(120, 160), browser.DialogPrompt, promptWords,
				promptDefault, browser.DialogAccept, "Ada <Lovelace> & co", "prompt-Ada <Lovelace> & co"},
			{"the wheel's alert", wheelAt(120, 220), browser.DialogAlert, hoverWords, "", browser.DialogAccept, "",
				"hover-done"},
		} {
			ok(t, "the event that opens "+d.what, c.apply(t, f, d.open), 1)
			s := c.asked(t, d.what+" listed", func(s browser.State) bool { return len(s.Dialogs) > 0 })
			listed(t, d.what, s, d.kind, d.words, d.def)
			refusedAt(t, "a click under "+d.what, c.apply(t, f, clickAt(*d.open.X, *d.open.Y)), 0,
				browser.RefusedDialogOpen)
			closed = s.Dialogs[0].ID
			answer := []browser.Event{{Kind: browser.EventDialog, Dialog: closed, Action: string(d.action), Text: d.text}}
			if d.text != "" {
				answer = append([]browser.Event{{Kind: browser.EventConfirmField, Field: closed}}, answer...)
			}
			ok(t, "the answer to "+d.what, c.apply(t, f, answer...), len(answer))
			if got := c.page.Beacons(seen + 1)[seen]; got != d.beacon {
				t.Errorf("the page read the answer to %s as %q, want %q", d.what, got, d.beacon)
			}
			seen++
			c.asked(t, "no dialog once answered", func(s browser.State) bool { return len(s.Dialogs) == 0 })
		}
		refusedAt(t, "an answer to a dialog closed", c.apply(t, f, browser.Event{Kind: browser.EventDialog,
			Dialog: closed, Action: string(browser.DialogAccept)}), 0, browser.RefusedNoDialog)
		ok(t, "the reload of a page that asks", c.apply(t, f,
			browser.Event{Kind: browser.EventNav, Action: string(browser.NavReload)}), 1)
		s := c.asked(t, "the page asking before it leaves", func(s browser.State) bool { return len(s.Dialogs) > 0 })
		listed(t, "the page asking before it leaves", s, browser.DialogBeforeUnload, "", "")
		ok(t, "the person's leave", c.apply(t, f, browser.Event{Kind: browser.EventDialog, Dialog: s.Dialogs[0].ID,
			Action: string(browser.DialogAccept)}), 1)
		c.asked(t, "no dialog once the page left", func(s browser.State) bool { return len(s.Dialogs) == 0 })
		c.handBack(t)
		r := c.model.Call("browser_snapshot", nil)
		acted(t, r, "the model's next call")
		if strings.Contains(r.Text(), "can be handled by") {
			t.Errorf("the model's next call meets a dialog its server still holds: %q", r.Text())
		}
	})
}

// A PROMPT'S TEXT IS GUARDED AS AN UNKNOWN FIELD: a page's prompt can ask
// for anything and the guard sees no field in one, so a person's answer with
// text is refused unknown_field naming the dialog, which stays open, until a
// confirm_field of the hold names it; a word on another id lets nothing in.
// On the newest pin with its Node: the guard is the box's.
//
// Mutation: answer a prompt's text unguarded.
func TestAPromptsTextIsGuardedAsAnUnknownField(t *testing.T) {
	c := panelOn(t, boxhelpertest.Newest(t), boxhelpertest.Options{})
	acted(t, c.model.Call("browser_evaluate", map[string]any{"function": dialogsPage(t)}), "the buttons")
	c.take(t, 30_000)
	f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
	ok(t, "the click that opens the prompt", c.apply(t, f, clickAt(120, 160)), 1)
	d := c.asked(t, "the prompt listed", func(s browser.State) bool { return len(s.Dialogs) > 0 }).Dialogs[0].ID
	answer := browser.Event{Kind: browser.EventDialog, Dialog: d, Action: string(browser.DialogAccept), Text: "Ada"}
	o := c.apply(t, f, answer)
	refusedAt(t, "the answer in the person's words", o, 0, browser.RefusedUnknownField)
	if o.Field != d {
		t.Errorf("the answer in the person's words was refused naming field %q, want the prompt's %s", o.Field, d)
	}
	refusedAt(t, "the answer after a word on another id", c.apply(t, f,
		browser.Event{Kind: browser.EventConfirmField, Field: "d999999999"}, answer), 1, browser.RefusedUnknownField)
	ok(t, "the answer after the word on the prompt", c.apply(t, f,
		browser.Event{Kind: browser.EventConfirmField, Field: d}, answer), 2)
	if got := c.page.Beacons(1); !slices.Equal(got, []string{"prompt-Ada"}) {
		t.Errorf("the page read the prompt's answer as %q, want the person's words", got)
	}
}

// A DIALOG LEFT OPEN AT A HOLD'S END IS CLOSED AS PLAYWRIGHT WOULD: with no
// model connection, a prompt a page opens during a hold is kept for the
// person and listed, its message's lines and its default as the page wrote
// them; once the hold ends, nobody would answer it, so it is dismissed and the
// page reads null, as with no listener. On each pin with its Node.
//
// Mutation: leave a dialog open at a hold's end.
func TestADialogLeftOpenAtAHoldsEndIsClosedAsPlaywrightWould(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		h := holdOn(t, env, boxhelpertest.Options{})
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": `() => {
			fetch('/held/prompt').then(() =>
				fetch('/held/prompted-' + prompt(` + jsText(t, promptWords) + `, ` + jsText(t, promptDefault) + `)))
			return 'armed'
		}`}), "the prompt, armed")
		h.model.Close()
		h.relay.Next("checkin", "the check-in once the model connection closed", disconnected(t))
		h.relay.Send(holdOf(jobA, 1))
		h.asked(t, "the hold placed with no model connection", func(s browser.State) bool {
			return s.Hold != nil && s.Hold.Phase == browser.HoldHeld
		})
		h.page.Release("prompt")
		shown := h.asked(t, "the prompt opened during the hold", func(s browser.State) bool {
			return len(s.Dialogs) > 0
		})
		listed(t, "the prompt opened during the hold", shown, browser.DialogPrompt, promptWords, promptDefault)
		h.relay.Send(released)
		h.page.Arrived("prompted-null")
		h.page.Release("prompted-null")
		h.asked(t, "neither hold nor dialog once the hold ended", func(s browser.State) bool {
			return s.Hold == nil && len(s.Dialogs) == 0
		})
	})
}

// chooserPage is a browser_evaluate function that puts on the page a file
// input #f at 0, 100, 200 by 40, taking several files where multiple, and a
// button #go, whose click opens the input's file chooser once the case lets
// choose go, then leaves for another page once it lets leave- and choose go.
func chooserPage(choose string, multiple bool) string {
	return `() => {
		const f = document.createElement('input')
		f.type = 'file'
		f.id = 'f'
		f.style.cssText = 'position:absolute;left:0;top:100px;width:200px;height:40px'
		f.multiple = ` + map[bool]string{true: "true", false: "false"}[multiple] + `
		const go = document.createElement('button')
		go.id = 'go'
		go.textContent = 'Go'
		go.onclick = () => fetch('/held/` + choose + `')
			.then(() => { f.click(); return fetch('/held/leave-` + choose + `') })
			.then(() => { location.href = '/?left' })
		document.body.append(f, go)
		return 'armed'
	}`
}

// A FILE CHOOSER ASKED DURING A HOLD IS A BANNER: a file chooser a page opens
// while a person holds the browser is in the state, its tab and whether it
// takes several files, until the tab's next navigation, the person's next
// event on it or the hold's end; one opened with no hold live, the model's
// connection's own, never is. On each pin with its Node, whose chooser it is.
// The model's click arms the first two before the hold is placed, and the
// person's click on the file input opens the third under it. That nothing
// is set on it is TestNothingIsEverSetOnAFileChooser's, since no page's word
// on its files can follow an upload.
//
// Mutations, each red: listen for the file chooser with no hold live; keep it
// past the hold's end; keep it past the person's next event.
func TestAFileChooserAskedDuringAHoldIsABanner(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		h := holdOn(t, env, boxhelpertest.Options{})
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": chooserPage("choose", true)}),
			"the page whose button asks for files")
		clicking := h.model.Begin("browser_click", map[string]any{"target": "#go"})
		h.page.Arrived("choose")
		h.relay.Send(holdOf(jobA, 1))
		h.asked(t, "the hold placed after the click", func(s browser.State) bool { return s.Hold != nil })
		h.page.Release("choose")
		banner := h.asked(t, "the file chooser the page opened during the hold", func(s browser.State) bool {
			return s.FileChooser != nil
		})
		if got, want := *banner.FileChooser, (browser.FileChooser{Tab: front(banner), Multiple: true}); got != want ||
			banner.Hold == nil {
			t.Errorf("the state names the file chooser %+v with hold %+v, want %+v during the hold", got,
				banner.Hold, want)
		}
		if r := clicking.Await(); r.Error != nil {
			t.Fatalf("the click that armed the chooser was answered %+v", r.Error)
		}
		h.page.Release("leave-choose")
		h.asked(t, "no file chooser once its tab navigated, the hold still live", func(s browser.State) bool {
			return s.Hold != nil && s.FileChooser == nil && strings.HasSuffix(frontURL(s), "/?left")
		})
		h.relay.Send(released)
		h.asked(t, "the hold released", func(s browser.State) bool { return s.Hold == nil })

		toldOnce(t, h.model.Call("browser_snapshot", nil), "the first call once the hold ended", lost)
		acted(t, h.model.Call("browser_file_upload", nil), "the model letting its chooser go, uploading nothing")
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": chooserPage("again", false)}),
			"the next page whose button asks for a file")
		acted(t, h.model.Call("browser_click", map[string]any{"target": "#f"}), "the model's own click on the input")
		acted(t, h.model.Call("browser_file_upload", nil), "the model letting its chooser go")
		clicking = h.model.Begin("browser_click", map[string]any{"target": "#go"})
		h.page.Arrived("again")
		h.relay.Send(holdOf(jobA, 2))
		h.asked(t, "the next hold placed, the model's own chooser not in it", func(s browser.State) bool {
			return s.Hold != nil && s.Hold.Epoch == 2 && s.FileChooser == nil
		})
		h.page.Release("again")
		banner = h.asked(t, "the next file chooser", func(s browser.State) bool { return s.FileChooser != nil })
		if got, want := *banner.FileChooser, (browser.FileChooser{Tab: front(banner)}); got != want {
			t.Errorf("the state names the next file chooser %+v, want %+v", got, want)
		}
		if r := clicking.Await(); r.Error != nil {
			t.Fatalf("the click that armed the next chooser was answered %+v", r.Error)
		}
		h.relay.Send(released)
		h.asked(t, "no file chooser once the hold ended", func(s browser.State) bool {
			return s.Hold == nil && s.FileChooser == nil
		})

		toldOnce(t, h.model.Call("browser_snapshot", nil), "the first call once the next hold ended", lost)
		acted(t, h.model.Call("browser_file_upload", nil), "the model letting the next chooser go")
		acted(t, h.model.Call("browser_navigate", map[string]any{"url": h.page.URL()}), "a fresh page")
		acted(t, h.model.Call("browser_evaluate", map[string]any{"function": chooserPage("third", false)}),
			"the third page, whose file input the person clicks")
		h.relay.AckEach()
		h.relay.Watch(true, browser.WatchFPS)
		c := &panel{holding: h, epoch: 2}
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		ok(t, "the person's click on the file input", c.apply(t, f, clickAt(100, 120)), 1)
		banner = h.asked(t, "the file chooser the person's click opened", func(s browser.State) bool {
			return s.FileChooser != nil
		})
		if got, want := *banner.FileChooser, (browser.FileChooser{Tab: c.tab}); got != want {
			t.Errorf("the state names the third file chooser %+v, want %+v", got, want)
		}
		ok(t, "the person's move on the chooser's tab", c.apply(t, f, pointAt(browser.MouseMove, "", 10, 10)), 1)
		h.asked(t, "no file chooser once the person moved on its tab", func(s browser.State) bool {
			return s.Hold != nil && s.FileChooser == nil
		})
	})
}

// chooserSeen is the probe's answer to a chooser_reads op.
type chooserSeen struct {
	Reads []string `json:"reads"`
	Seen  []struct {
		What   string `json:"what"`
		Fields struct {
			FileChooser *browser.FileChooser `json:"file_chooser"`
		} `json:"fields"`
	} `json:"seen"`
}

// NOTHING IS EVER SET ON A FILE CHOOSER: of a file chooser a page asks, the
// control reads whether it takes several files and nothing more, so nothing
// reaches the box from a person watching; it listens for one only while a
// hold lives, and the state names it until its page's main frame navigates,
// a frame inside it moving nothing, or the hold ends. On the probe, over a
// stand-in browser whose choosers record what is read of them, on each Node.
//
// Mutations, each red: set a file on the chooser; listen with no hold live;
// let a frame's navigation clear it.
func TestNothingIsEverSetOnAFileChooser(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		var got chooserSeen
		boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(map[string]any{"op": "chooser_reads"}, &got)
		if want := []string{"isMultiple", "isMultiple"}; !slices.Equal(got.Reads, want) {
			t.Errorf("the control read %q of the choosers asked, want %q: one each during the hold", got.Reads, want)
		}
		want := map[string]*browser.FileChooser{
			"asked before any hold":         nil,
			"asked during the hold":         {Tab: "t1", Multiple: true},
			"a frame of its page navigated": {Tab: "t1", Multiple: true},
			"its page navigated":            nil,
			"asked again":                   {Tab: "t1"},
			"the hold ended":                nil,
		}
		if len(got.Seen) != len(want) {
			t.Fatalf("the probe reported %d steps, want %d", len(got.Seen), len(want))
		}
		for _, step := range got.Seen {
			w, c := want[step.What], step.Fields.FileChooser
			if (w == nil) != (c == nil) || w != nil && *w != *c {
				t.Errorf("%s: the state names the file chooser %+v, want %+v", step.What, c, w)
			}
		}
	})
}

// heldOver is a step of the probe's answer to a hold_over op: what was done to
// the confirm so far, the hold's epoch (0 for none), the dialogs' types, the
// file chooser, and how many listen for one on the page.
type heldOver struct {
	What          string               `json:"what"`
	Done          []string             `json:"done"`
	Epoch         int64                `json:"epoch"`
	Dialogs       []browser.DialogType `json:"dialogs"`
	FileChooser   *browser.FileChooser `json:"file_chooser"`
	ChoosersHeard int                  `json:"choosers_heard"`
}

// A LATER HOLD PLACED OVER ANOTHER KEEPS ITS DIALOGS FOR ITS PERSON: a hold of
// a later epoch, which a relay hands on before the earlier's ended, ends the
// live hold and is placed as one change, no state naming a moment with no
// hold, so a confirm kept for the person holding the browser is neither
// accepted nor dismissed, since the next would answer it, and is listed beside
// the later hold; the file chooser asked during the earlier goes with it, the
// page still listened to. Once no hold lives, the confirm nobody would answer
// is closed as Playwright would. On the probe, over a stand-in browser, on
// each Node.
//
// Mutations, each red: tell the earlier hold's end before placing the later;
// keep the file chooser past its hold's end.
func TestALaterHoldPlacedOverAnotherKeepsItsDialogsForItsPerson(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		var got struct {
			Seen []heldOver `json:"seen"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t).Do(
			map[string]any{"op": "hold_over"}, &got)
		confirm := []browser.DialogType{browser.DialogConfirm}
		chooser := &browser.FileChooser{Tab: "t1", Multiple: true}
		want := []heldOver{
			{What: "epoch 1 placed", Epoch: 1, ChoosersHeard: 1},
			{What: "a confirm nothing else listens for", Epoch: 1, Dialogs: confirm, ChoosersHeard: 1},
			{What: "a file chooser", Epoch: 1, Dialogs: confirm, FileChooser: chooser, ChoosersHeard: 1},
			{What: "epoch 2 placed over epoch 1", Epoch: 2, Dialogs: confirm, ChoosersHeard: 1},
			{What: "released", Done: []string{"dismissed"}},
		}
		if len(got.Seen) != len(want) {
			t.Fatalf("the probe reported %d steps, want %d", len(got.Seen), len(want))
		}
		for i, w := range want {
			g := got.Seen[i]
			if g.What != w.What || !slices.Equal(g.Done, w.Done) || g.Epoch != w.Epoch ||
				!slices.Equal(g.Dialogs, w.Dialogs) || (g.FileChooser == nil) != (w.FileChooser == nil) ||
				g.FileChooser != nil && *g.FileChooser != *w.FileChooser || g.ChoosersHeard != w.ChoosersHeard {
				t.Errorf("step %d: got %+v (file chooser %+v), want %+v (file chooser %+v)", i, g, g.FileChooser, w,
					w.FileChooser)
			}
		}
	})
}

// EVERY DIALOG A PAGE OPENS IS TOLD TO THE SCREEN: the control tells its
// view's screen of each dialog as the page in view opens it, by that page,
// whether nobody would answer it, so it is closed, or it is kept for the
// person holding the browser, so the screen tags no batch across it
// (internal/browser/boxhelper/live's package doc). On the probe, over a
// stand-in browser, on each Node.
//
// Mutations, each red: tell the screen of no dialog; tell it only of one kept.
func TestEveryDialogAPageOpensIsToldToTheScreen(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		var got struct {
			Asked   []string             `json:"asked"`
			Done    []string             `json:"done"`
			Dialogs []browser.DialogType `json:"dialogs"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t).Do(
			map[string]any{"op": "dialog_asked"}, &got)
		if !slices.Equal(got.Asked, []string{"t1", "t1"}) || !slices.Equal(got.Done, []string{"alert dismissed"}) ||
			!slices.Equal(got.Dialogs, []browser.DialogType{browser.DialogConfirm}) {
			t.Errorf("an alert before any hold and a confirm during one told the screen of dialogs on %q, were "+
				"answered %q and left %q listed, want both told on t1, the alert dismissed and the confirm listed",
				got.Asked, got.Done, got.Dialogs)
		}
	})
}

// frontURL is the address of s's tab in front, "" where none is.
func frontURL(s browser.State) string {
	for _, tab := range s.Tabs {
		if tab.Front {
			return tab.URL
		}
	}
	return ""
}

// dialogIDs is the probe's answer to a dialog_ids op.
type dialogIDs struct {
	Numbered   []string `json:"numbered"`
	IDs        []string `json:"ids"`
	Added      string   `json:"added"`
	Tabs       []string `json:"tabs"`
	BootBefore string   `json:"boot_before"`
	Boot       string   `json:"boot"`
}

// DIALOG IDS RUN OUT INTO A NEW BOOT: what pages ask numbers its dialogs d1 on
// in the registry's boot, and once the next number would take a tenth digit,
// which the hub refuses, the registry draws a new boot, numbering its pages
// again from t1 and the open dialogs from d1, the next dialog after them,
// and restarts no browser for it; a number within nine digits draws none. On
// the probe, on each Node.
//
// Mutation: a tenth digit (d1000000000).
func TestDialogIdsRunOutIntoANewBoot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		for _, tc := range []struct {
			next, open int
			want       dialogIDs
		}{
			{next: 999_999_998, open: 2, want: dialogIDs{Numbered: []string{"d999999998", "d999999999"},
				IDs: []string{"d1", "d2"}, Added: "d3", Tabs: []string{"t1", "t2"}, Boot: "00000000000000a1"}},
			{next: 999_999_998, open: 1, want: dialogIDs{Numbered: []string{"d999999998"},
				IDs: []string{"d999999998"}, Added: "d999999999", Tabs: []string{"t41", "t42"},
				Boot: "00000000000000f0"}},
		} {
			var got dialogIDs
			probe.Do(map[string]any{"op": "dialog_ids", "next": tc.next, "open": tc.open, "tabs": 2, "tabs_from": 41},
				&got)
			tc.want.BootBefore = "00000000000000f0"
			if !slices.Equal(got.Numbered, tc.want.Numbered) || !slices.Equal(got.IDs, tc.want.IDs) ||
				got.Added != tc.want.Added || !slices.Equal(got.Tabs, tc.want.Tabs) ||
				got.BootBefore != tc.want.BootBefore || got.Boot != tc.want.Boot {
				t.Errorf("from %d, %d open: got %+v, want %+v", tc.next, tc.open, got, tc.want)
			}
			for _, id := range append(got.IDs, got.Added) {
				if len(id) > 10 {
					t.Errorf("from %d: the id %s takes a tenth digit", tc.next, id)
				}
			}
		}
	})
}
