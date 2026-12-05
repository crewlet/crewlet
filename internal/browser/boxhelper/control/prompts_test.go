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
// the supervisor's start, never from a take; and the hold's end leaves it
// open for the model, whose answer reaches the page. On each pin with its
// Node.
//
// Mutations, each red: listen for dialogs only from the take; close every
// dialog still open at a hold's end.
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
	})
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
// input #f, taking several files where multiple, and a button #go, whose
// click opens the input's file chooser once the case lets choose go, then
// leaves for another page once it lets leave- and choose go.
func chooserPage(choose string, multiple bool) string {
	return `() => {
		const f = document.createElement('input')
		f.type = 'file'
		f.id = 'f'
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
// takes several files, until the tab's next navigation or the hold's end; one
// a page opens with no hold live, which the model's connection takes as its
// own, is never in the state. On each pin with its Node: the chooser and what
// Playwright does with a listener are the pin's. A page opens a chooser only
// on a click, so the model's click arms each one before the hold is placed.
// That nothing is set on it is TestNothingIsEverSetOnAFileChooser's: an
// upload is asynchronous, so no page's word on its files can follow it.
//
// Mutations, each red: listen for the file chooser with no hold live; keep it
// past the hold's end.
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
