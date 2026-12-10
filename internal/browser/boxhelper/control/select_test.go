package control_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// stateSelect is the select a box's state offers as the box writes it, which
// browser.State does not declare.
type stateSelect struct {
	ID      string        `json:"id"`
	Tab     string        `json:"tab"`
	Cut     bool          `json:"cut"`
	Options []stateOption `json:"options"`
}

// stateOption is one option of a stateSelect.
type stateOption struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Selected bool   `json:"selected"`
	Disabled bool   `json:"disabled"`
}

// offered is the next select the box's state offers whose first option's
// value is first, under an id other than the one before.
func (c *panel) offered(t *testing.T, what, first, before string) stateSelect {
	t.Helper()
	var got stateSelect
	c.relay.Next("state", what, func(r boxhelpertest.Record) bool {
		var doc struct {
			Select *stateSelect `json:"select"`
		}
		r.Decode(t, &doc)
		if doc.Select == nil || len(doc.Select.Options) == 0 || doc.Select.Options[0].Value != first ||
			doc.Select.ID == before {
			return false
		}
		got = *doc.Select
		return true
	})
	return got
}

// chosen is a select event choosing value on the select offered as id.
func chosen(id, value string) browser.Event {
	return browser.Event{Kind: browser.EventSelect, Select: id, Value: value}
}

// selectFrame is a page of the other site, framed by selectsPage, holding a
// popup select #fsel at 10, 10 whose answers beacon, as its presses do, under
// the frame's name, its address's query.
const selectFrame = `<!doctype html><style>body{margin:0}</style>
<select id=fsel style="position:absolute;left:10px;top:10px;width:200px;height:30px">
<option value=f1>F1</option><option value=f2>F2</option></select>
<script>
const s = document.getElementById('fsel'), tag = location.search.slice(1)
addEventListener('mousedown', () => fetch('/beacon/down-' + tag), true)
s.addEventListener('input', () => fetch('/beacon/input-' + tag + '-' + s.value))
s.addEventListener('change', () => fetch('/beacon/change-' + tag + '-' + s.value))
</script>`

// selectsPage is a page scrolled down 100 px, holding a popup select #top, a
// popup select #inner in a closed shadow root, a listbox #list, and
// selectFrame twice on the other site: #oop at a fractional place behind a
// border and padding, and #scaled, transformed to three quarters. Every
// press beacons the select it landed in, a listbox's option its select, or
// else what it landed on, every select's answer its value, and each answer
// that reaches the shadow root's host its kind.
func selectsPage(other string) string {
	return `<!doctype html><title>Selects</title>
<style>body{margin:0;height:3000px} select{position:absolute;width:200px;height:30px}</style>
<select id=top style="left:20px;top:300px"><option value=va>A</option><option value=vb>B</option>
<option value=vc>C</option><option value=vd disabled>D</option></select>
<div id=host style="position:absolute;left:260px;top:300px"></div>
<select id=list size=4 style="left:500px;top:300px;height:auto"><option value=l1>L1</option>
<option value=l2>L2</option></select>
<iframe src="` + other + `frame?oop" style="position:absolute;left:20.4px;top:400.6px;width:300px;height:120px;
border:7px solid #888;padding:5px"></iframe>
<iframe src="` + other + `frame?scaled" style="position:absolute;left:400px;top:400px;width:300px;height:120px;
border:0;transform:scale(.75);transform-origin:0 0"></iframe>
<script>
const beacon = (what) => fetch('/beacon/' + what)
addEventListener('mousedown', (e) => beacon('down-' + (e.target.closest('select')?.id || e.target.id ||
	e.target.nodeName)), true)
const answers = (id, s) => {
	s.addEventListener('input', () => beacon('input-' + id + '-' + s.value))
	s.addEventListener('change', () => beacon('change-' + id + '-' + s.value))
}
answers('top', document.getElementById('top'))
answers('list', document.getElementById('list'))
const root = document.getElementById('host').attachShadow({ mode: 'closed' })
root.innerHTML = '<select style="width:200px;height:30px"><option value=x1>X1</option><option value=x2>X2</option>' +
	'</select>'
answers('inner', root.querySelector('select'))
for (const kind of ['input', 'change']) document.getElementById('host').addEventListener(kind, () => beacon(kind + '-host'))
scrollTo(0, 100)
</script>`
}

// A CLICK ON A POPUP SELECT OPENS ITS MENU IN THE PANEL: a click on one, the
// page scrolled, in the top document, a closed shadow root, and out-of-process
// frames at a fractional place behind a border and padding, and transformed,
// is not dispatched; its options are offered in the state, and the choice
// reaches the page with its input and change, only the input composed, a value
// not offered enabled option_unknown, the offer kept until a key. A listbox
// takes the click. Each point lies a pixel inside its select's edge, in a frame
// at its rounded origin or scaled, as the mouse lands. On each pin, its Node.
//
// Mutations, each red: dispatch the click; set the value without its events;
// fire the change composed; hit-test unscrolled; enter a frame at its exact
// origin, or a transformed one unscaled; keep the offer past a key.
func TestAClickOnAPopupSelectOpensItsMenuInThePanel(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/frame", selectFrame)
		c.page.Serve("/selects", selectsPage(c.page.Other()))
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "selects"}), "the selects")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		seen, last := 0, ""
		answered := func(what string, want ...string) {
			t.Helper()
			slices.Sort(want)
			if got := c.beaconed(seen, len(want)); !slices.Equal(got, want) {
				t.Errorf("%s reached the page as %q, want %q", what, got, want)
			}
			seen += len(want)
		}
		pick := func(what string, x, y float64, first, value string) stateSelect {
			t.Helper()
			ok(t, "the click on "+what, c.apply(t, f, clickAt(x, y)), 1)
			s := c.offered(t, what+" offered", first, last)
			last = s.ID
			if s.Tab != c.tab || !strings.HasPrefix(s.ID, "s") || s.Cut {
				t.Errorf("%s is offered as %+v, want on %s, whole", what, s, c.tab)
			}
			if value != "" {
				ok(t, "the choice on "+what, c.apply(t, f, chosen(s.ID, value)), 1)
			}
			return s
		}

		top := pick("the top document's select", 120, 215, "va", "")
		want := []stateOption{{Value: "va", Label: "A", Selected: true}, {Value: "vb", Label: "B"},
			{Value: "vc", Label: "C"}, {Value: "vd", Label: "D", Disabled: true}}
		if !slices.Equal(top.Options, want) {
			t.Errorf("the top document's select offers %+v, want %+v", top.Options, want)
		}
		refusedAt(t, "a value not offered", c.apply(t, f, chosen(top.ID, "nope")), 0, browser.RefusedOptionUnknown)
		refusedAt(t, "a disabled value", c.apply(t, f, chosen(top.ID, "vd")), 0, browser.RefusedOptionUnknown)
		ok(t, "the choice kept on offer", c.apply(t, f, chosen(top.ID, "vb")), 1)
		answered("the top document's choice", "input-top-vb", "change-top-vb")
		refusedAt(t, "a choice on a select no longer offered", c.apply(t, f, chosen(top.ID, "vc")), 0,
			browser.RefusedNoSelect)
		again := pick("the top document's select again", 120, 215, "va", "")
		ok(t, "an Escape with it offered", c.apply(t, f, pressed(browser.KeyEscape)), 1)
		refusedAt(t, "a choice once a key was applied", c.apply(t, f, chosen(again.ID, "vc")), 0,
			browser.RefusedNoSelect)

		pick("the closed shadow root's select", 360, 215, "x1", "x2")
		answered("the closed shadow root's choice", "input-inner-x2", "change-inner-x2", "input-host")
		pick("the bordered frame's select", 142.4, 351.6, "f1", "f2")
		answered("the bordered frame's choice", "input-oop-f2", "change-oop-f2")
		pick("the transformed frame's select", 482.5, 308.2, "f1", "f2")
		answered("the transformed frame's choice", "input-scaled-f2", "change-scaled-f2")
		pick("the top select by a point inside its edge", 219.4, 215, "va", "vc")
		answered("the choice by a point inside its edge", "input-top-vc", "change-top-vc")

		ok(t, "the click on the listbox", c.apply(t, f, clickAt(600, 205)), 1)
		answered("the listbox's click", "down-list", "input-list-l1", "change-list-l1")
	})
}

// askPage holds a popup select #ask, whose third option repeats the first's
// value and whose change asks confirm, beaconing the answer, beside a select
// #off in a disabled fieldset.
const askPage = `<!doctype html><title>Ask</title>
<style>select{position:absolute;top:20px;width:200px;height:30px}</style>
<select id=ask style="left:20px"><option value=a>A</option><option value=b>B</option><option value=a>A2</option></select>
<fieldset disabled><select id=off style="left:260px"><option value=o1>O1</option></select></fieldset>
<script>
const s = document.getElementById('ask')
s.addEventListener('change', () => fetch('/beacon/answered-' + confirm('sure?')))
</script>`

// A CHOICE WHOSE PAGE ASKS IS APPLIED AS ITS DIALOG OPENS: a click on a
// disabled select is no offer, and a select's options are offered each value
// once, marked cut; a choice whose change asks confirm is applied as the
// confirm opens, which the browser holds until it is answered, the offer gone
// from the state as the choice is made, and the person's answer reaches the
// page next; and a click on the select read as a hand-back written with it
// arrives offers nothing, not_held. On each pin with its Node.
//
// Mutations, each red: offer a disabled select; offer a repeated value; wait
// for the choice's call to return; withdraw the offer once it returns; offer
// a read without checking the hold.
func TestAChoiceWhosePageAsksIsAppliedAsItsDialogOpens(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/ask", askPage)
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "ask"}), "the page")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		ok(t, "the click on the disabled select", c.apply(t, f, clickAt(360, 35)), 1)
		ok(t, "the click on the select", c.apply(t, f, clickAt(120, 35)), 1)
		s := c.offered(t, "the select offered", "a", "")
		var values []string
		for _, o := range s.Options {
			values = append(values, o.Value)
		}
		if s.ID != "s1" || !slices.Equal(values, []string{"a", "b"}) || !s.Cut {
			t.Errorf("the select is offered as %+v, want s1, the boot's first, each value once and cut", s)
		}
		ok(t, "the choice whose page asks", c.apply(t, f, chosen(s.ID, "b")), 1)
		var asked struct {
			Dialogs []struct {
				ID string `json:"id"`
			} `json:"dialogs"`
			Select *stateSelect `json:"select"`
		}
		c.relay.Next("state", "the confirm", func(r boxhelpertest.Record) bool {
			asked.Select = nil
			r.Decode(t, &asked)
			return len(asked.Dialogs) > 0
		})
		if asked.Select != nil {
			t.Errorf("the state asking the confirm offers %+v, want the select withdrawn as it was chosen",
				asked.Select)
		}
		ok(t, "the person's answer", c.apply(t, f, browser.Event{Kind: browser.EventDialog,
			Dialog: asked.Dialogs[0].ID, Action: string(browser.DialogDismiss)}), 1)
		if got := c.beaconed(0, 1); !slices.Equal(got, []string{"answered-false"}) {
			t.Errorf("the confirm was answered %q, want the person's dismissal", got)
		}
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		click := clickAt(120, 35)
		click.Frame = &browser.FrameRef{Boot: f.Boot, Seq: f.Seq}
		c.seq++
		c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, click), released)
		refusedAt(t, "the click the hand-back came with", c.outcome(t, c.seq), 0, browser.RefusedNotHeld)
	})
}

// SELECT IDS RUN OUT INTO A NEW BOOT: a select offered takes an id from s1 on
// in the registry's boot, and once the next would take a tenth digit, which
// the hub refuses, the registry draws a new boot, numbering its pages again,
// and the select takes s1; an id within nine digits draws none. On the probe,
// on each Node.
//
// Mutation: a tenth digit (s1000000000).
func TestSelectIdsRunOutIntoANewBoot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		type offer struct {
			ID   string `json:"id"`
			Boot string `json:"boot"`
		}
		var got struct {
			Offered []offer  `json:"offered"`
			Tabs    []string `json:"tabs"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t).Do(map[string]any{"op": "select_ids",
			"next": 999_999_999}, &got)
		want := []offer{{ID: "s999999999", Boot: "00000000000000f0"}, {ID: "s1", Boot: "00000000000000a1"}}
		if !slices.Equal(got.Offered, want) || !slices.Equal(got.Tabs, []string{"t1"}) {
			t.Errorf("selects offered from s999999999 took %+v over tabs %q, want %+v over t1", got.Offered, got.Tabs,
				want)
		}
	})
}
