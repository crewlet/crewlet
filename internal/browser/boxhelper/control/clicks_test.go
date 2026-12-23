package control_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/provenance"
)

// panel is a holding whose relay watches the screen, every frame acked, as
// a person's panel and its relay meet the box: epoch is the hold the case
// took last, seq its last batch, and tab the tab in view as the hold began.
type panel struct {
	*holding
	epoch, seq int64
	tab        string
}

// panelOn lays a box of env out as panel says, as o differs from the
// engine's.
func panelOn(t *testing.T, env boxhelpertest.Env, o boxhelpertest.Options) *panel {
	t.Helper()
	h := holdOn(t, env, o)
	h.relay.AckEach()
	h.relay.Watch(true, browser.WatchFPS)
	return &panel{holding: h}
}

// take places a held hold of job A's next epoch, of ttl ms.
func (c *panel) take(t *testing.T, ttl int) browser.State {
	t.Helper()
	c.epoch++
	c.seq = 0
	h := holdOf(jobA, int(c.epoch))
	h["ttl_ms"] = ttl
	c.relay.Send(h)
	s := c.asked(t, fmt.Sprintf("hold %d held", c.epoch), func(s browser.State) bool {
		return s.Hold != nil && s.Hold.Epoch == c.epoch && s.Hold.Phase == browser.HoldHeld
	})
	c.tab = front(s)
	return s
}

// handBack ends the hold the case took, and, once the end settled, the
// model's next call is told it, the box never having heard one, naming
// opened, each a tab's title and origin, as the tabs opened while it held.
func (c *panel) handBack(t *testing.T, opened ...string) {
	t.Helper()
	c.relay.Send(released)
	c.asked(t, "the hold handed back", func(s browser.State) bool { return s.Hold == nil })
	c.settled(t, c.epoch)
	r := c.model.Call("browser_snapshot", nil)
	ends := []string{lost}
	if len(opened) > 0 {
		_, after, _ := strings.Cut(r.Text(), "[untrusted:")
		b, _, _ := strings.Cut(after, " ")
		tabs := browser.TabsWords
		for _, tab := range opened {
			tabs += "\n- " + browser.OpenedWords + ": " + provenance.Fence(provenance.Boundary(b),
				provenance.SourceBrowserPage, provenance.TrustExternal, nil, tab)
		}
		ends = append(ends, tabs)
	}
	toldOnce(t, r, "the first call once the hold ended", ends...)
}

// settled waits for the end of job A's hold of epoch to settle, as the
// supervisor logs it: until then the gate refuses the model's calls in the
// hold's words, while its server is made to act on the page in view. It
// fails t where control.event_ms passed first.
func (h *holding) settled(t *testing.T, epoch int64) {
	t.Helper()
	var got settle
	h.box.AwaitLogged(t, fmt.Sprintf("hold %d", epoch), "hold_settled", func(f json.RawMessage) bool {
		got = settle{}
		return json.Unmarshal(f, &got) == nil && got.Epoch == epoch
	})
	if got.Late {
		t.Fatalf("hold %d's end settled at control.event_ms, its model's server not yet following the page in view",
			epoch)
	}
}

// settle is the fields of the supervisor's hold_settled entry.
type settle struct {
	Epoch int64 `json:"epoch"`
	Late  bool  `json:"late"`
}

// latest is the newest frame the screen has sent of tab, waiting for one
// where none has come, that match holds.
func (c *panel) latest(t *testing.T, tab string, match func(browser.FrameMeta) bool) browser.FrameMeta {
	t.Helper()
	of := func(f browser.FrameMeta) bool { return f.Tab == tab && match(f) }
	recs := c.relay.Records()
	for i := len(recs) - 1; i >= 0; i-- {
		var f browser.FrameMeta
		if recs[i].T == "frame" {
			if recs[i].Decode(t, &f); of(f) {
				return f
			}
		}
	}
	var f browser.FrameMeta
	c.relay.Next("frame", "a frame of "+tab, func(r boxhelpertest.Record) bool {
		r.Decode(t, &f)
		return of(f)
	})
	return f
}

// apply sends the hold's next batch of events, each point made on f, and
// answers its outcome.
func (c *panel) apply(t *testing.T, f browser.FrameMeta, events ...browser.Event) outcome {
	t.Helper()
	c.send(f, events...)
	return c.outcome(t, c.seq)
}

// send sends the hold's next batch of events, each point made on f.
func (c *panel) send(f browser.FrameMeta, events ...browser.Event) {
	c.seq++
	for i := range events {
		if events[i].Frame != nil {
			events[i].Frame = &browser.FrameRef{Boot: f.Boot, Seq: f.Seq}
		}
	}
	c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, events...))
}

// outcome is the answer to the hold's batch seq.
func (c *panel) outcome(t *testing.T, seq int64) outcome {
	t.Helper()
	var o outcome
	c.relay.Next("outcome", fmt.Sprintf("hold %d's batch %d answered", c.epoch, seq), func(r boxhelpertest.Record) bool {
		o = outcome{}
		r.Decode(t, &o)
		return o.Epoch == c.epoch && o.Seq == seq
	})
	return o
}

// ok fails t unless o applied every one of events events.
func ok(t *testing.T, what string, o outcome, events int) {
	t.Helper()
	if o.Result != "applied" || o.Applied != events {
		t.Fatalf("%s: answered %+v, want %d events applied", what, o, events)
	}
}

// refusedAt fails t unless o refused its batch at index for why.
func refusedAt(t *testing.T, what string, o outcome, index int, why browser.RefusalReason) {
	t.Helper()
	if o.Result != "refused" || o.Index == nil || *o.Index != index || o.Applied != index || o.Reason != why {
		t.Fatalf("%s: answered %+v, want refused %s at %d", what, o, why, index)
	}
}

// pointAt is a mouse event of action with button at x, y, the frame apply's.
func pointAt(action browser.MouseAction, button browser.MouseButton, x, y float64,
	mods ...browser.Modifier) browser.Event {
	return browser.Event{Kind: browser.EventMouse, Action: string(action), X: &x, Y: &y, Button: button,
		Modifiers: mods, Frame: &browser.FrameRef{}}
}

// clickAt is a left click at x, y.
func clickAt(x, y float64) browser.Event {
	return pointAt(browser.MouseClick, browser.ButtonLeft, x, y)
}

// wheelAt is a wheel at x, y, 100 px down and across, the frame apply's.
func wheelAt(x, y float64) browser.Event {
	d := 100.0
	return browser.Event{Kind: browser.EventWheel, X: &x, Y: &y, DX: &d, DY: &d, Frame: &browser.FrameRef{}}
}

// beaconed waits for the page's beacons past the first from, and answers
// them sorted: a page's beacons are requests in flight together, so they
// arrive in any order.
func (c *panel) beaconed(from, n int) []string {
	got := c.page.Beacons(from + n)[from:]
	slices.Sort(got)
	return got
}

// gridPage is a browser_evaluate function that lays the page out as a grid
// of 80 by 50 cells, c<row>-<column>, on a document taller and wider than
// the view, whose every click beacons its cell and count, and scrolls it
// down by scroll.
func gridPage(scroll int) string {
	return `() => {
		document.body.style.cssText = 'margin:0;width:2000px;height:3000px'
		for (let r = 0; r < 60; r++) for (let c = 0; c < 25; c++) {
			const d = document.createElement('div')
			d.id = 'c' + r + '-' + c
			d.style.cssText = 'position:absolute;width:80px;height:50px;left:' + c * 80 + 'px;top:' + r * 50 + 'px'
			document.body.append(d)
		}
		document.addEventListener('click', (e) => fetch('/beacon/' + e.target.id + '-' + e.detail))
		scrollTo(0, ` + strconv.Itoa(scroll) + `)
		return scrollY
	}`
}

// A CLICK LANDS ON THE ELEMENT THE PANEL POINTED AT: a click at a point of a
// frame, viewport CSS pixels mapped from the frame's own metadata, lands on
// the element drawn there, the page scrolled, a point a fraction of a pixel
// either side of an edge rounded once, as the hit test reads it, and one at
// the viewport's last fraction kept inside it; after browser_resize the
// frame's own size bounds its points. A point past the viewport is
// out_of_view, and one on a frame the box did not send, or of another boot,
// frame_unknown. On each pin with its Node.
//
// Mutations, each red: dispatch the point unrounded; bound a point by the
// frame's own pixels; skip the frame's check.
func TestAClickLandsOnTheElementThePanelPointedAt(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": gridPage(230)}), "the grid")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(f browser.FrameMeta) bool { return f.DeviceWidth == 1280 })
		points := []struct {
			x, y float64
			cell string
		}{
			{40, 25, "c5-0"}, {640.5, 400.2, "c12-8"}, {159.4, 300, "c10-1"}, {160.4, 300, "c10-2"},
			{1279.6, 799.6, "c20-15"},
		}
		var want []string
		for _, p := range points {
			ok(t, fmt.Sprintf("the click at %v, %v", p.x, p.y), c.apply(t, f, clickAt(p.x, p.y)), 1)
			want = append(want, p.cell+"-1")
		}
		slices.Sort(want)
		if got := c.beaconed(0, len(want)); !slices.Equal(got, want) {
			t.Errorf("the clicks landed on %q, want %q", got, want)
		}
		refusedAt(t, "a click past the viewport", c.apply(t, f, clickAt(1280, 10)), 0, browser.RefusedOutOfView)
		stale := f
		stale.Seq += 10_000
		refusedAt(t, "a click on a frame never sent", c.apply(t, stale, clickAt(10, 10)), 0,
			browser.RefusedFrameUnknown)
		c.seq++
		other := clickAt(10, 10)
		other.Frame = &browser.FrameRef{Boot: "fedcba9876543210", Seq: f.Seq}
		c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, other))
		refusedAt(t, "a click on another boot's frame", c.outcome(t, c.seq), 0, browser.RefusedFrameUnknown)

		c.handBack(t)
		acted(t, c.model.Call("browser_resize", map[string]any{"width": 1600, "height": 1000}), "the resize")
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": "() => scrollTo(0, 230)"}),
			"the scroll")
		c.take(t, 30_000)
		f = c.latest(t, c.tab, func(f browser.FrameMeta) bool { return f.DeviceWidth == 1600 })
		css := func(px int) float64 { return float64(px) * float64(f.DeviceWidth) / f.PageScale / float64(f.Width) }
		ok(t, "a click past 1280 on the resized page", c.apply(t, f, clickAt(css(1256), css(520))), 1)
		if got := c.beaconed(len(want), 1); !slices.Equal(got, []string{"c17-19-1"}) {
			t.Errorf("the click on the resized page landed on %q, want c17-19", got)
		}
	})
}

// pressPage is a browser_evaluate function that puts a button #b on the
// page at 600, 400, 100 by 40, whose press beacons whether Shift and which
// buttons were down, and the keys held down on the page, in the order they
// went down; and beacons every button and key let go on the page.
const pressPage = `() => {
	const b = document.createElement('button')
	b.id = 'b'
	b.textContent = 'B'
	b.style.cssText = 'position:absolute;left:600px;top:400px;width:100px;height:40px'
	const held = new Set()
	document.addEventListener('keydown', (e) => held.add(e.key))
	b.addEventListener('mousedown', (e) => fetch('/beacon/down-' + e.shiftKey + '-' + e.buttons + '-' +
		[...held].join('+')))
	document.addEventListener('mouseup', (e) => fetch('/beacon/up-' + e.button))
	document.addEventListener('keyup', (e) => {
		held.delete(e.key)
		fetch('/beacon/keyup-' + e.key)
	})
	document.addEventListener('contextmenu', (e) => e.preventDefault())
	document.body.append(b)
	return 'armed'
}`

// A CLICK ENTERS A FRAME BESIDE ONE THAT HANGS: with another site's frame held,
// its script waiting, a click on the button of a sandboxed frame after it, in a
// process of its own, lands there. On each pin.
//
// Mutation: ask the frames one after another.
func TestAClickEntersAFrameBesideOneThatHangs(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/beside", `<!doctype html><style>body{margin:0}iframe{position:absolute;left:0;border:0}</style>
<iframe src="`+c.page.Other()+`hung" style="top:0" width=300 height=100></iframe>
<iframe src="`+c.page.Other()+`live" style="top:100px" width=300 height=100 sandbox=allow-scripts></iframe>`)
		c.page.Serve("/hung", `<!doctype html><script>
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
})
</script>`)
		c.page.Serve("/live", `<!doctype html><style>body{margin:0}</style>
<button id=b style="position:absolute;left:0;top:0;width:200px;height:80px">b</button>
<script>b.addEventListener('click', () => fetch('/beacon/clicked')); fetch('/beacon/live')</script>`)
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "beside"}), "the page")
		awaitBeacon(t, c.page, "live")
		c.page.Release("stop")
		c.page.Arrived("frame")
		f := c.taken(t)
		ok(t, "a click on the live frame's button", c.apply(t, f, clickAt(100, 140)), 1)
		awaitBeacon(t, c.page, "clicked")
	})
}

// NO KEY OR BUTTON STAYS PRESSED AFTER CONTROL ENDS: Shift and ArrowDown a
// person held down by key events, Shift named as each one's modifier, and the
// right button they pressed under Shift, all down at that press, are let go
// at a hand-back, a lapse, a gap's timeout and a tab event, each seen by the
// page, the last two while the hold still holds; and a press still being
// made as a hand-back written with it arrives stops there, not_held, its
// Shift let go. So the model's next click reaches the page with no key held,
// Shift up and the left button alone down. On each pin with its Node.
//
// Mutations, each red: let go of nothing at a hold's end, a gap's timeout or
// a tab event; skip a press's hold check; record no key held down; press a
// key held down at once; press Shift again for its own key event.
func TestNoKeyOrButtonStaysPressedAfterControlEnds(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": pressPage}), "the button")
		acted(t, c.model.Call("browser_tabs", map[string]any{"action": "new"}), "a second tab")
		acted(t, c.model.Call("browser_tabs", map[string]any{"action": "select", "index": 0}), "the first again")
		press := func() browser.Event {
			return pointAt(browser.MouseDown, browser.ButtonRight, 100, 100, browser.ModifierShift)
		}
		shift := []browser.Modifier{browser.ModifierShift}
		holding := []browser.Event{
			{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyShift, Modifiers: shift},
			{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyArrowDown, Modifiers: shift},
			pointAt(browser.MouseDown, browser.ButtonRight, 650, 420, browser.ModifierShift),
		}
		letGo := []string{"keyup-ArrowDown", "keyup-Shift", "up-2"}
		seen := 0
		holds := func(what string, f browser.FrameMeta) {
			t.Helper()
			ok(t, what, c.apply(t, f, holding...), len(holding))
			if got := c.beaconed(seen, 1); !slices.Equal(got, []string{"down-true-2-Shift+ArrowDown"}) {
				t.Errorf("%s reached the page as %q, want Shift, ArrowDown and the right button down", what, got)
			}
			seen++
		}
		modelClicks := func(what string) {
			t.Helper()
			acted(t, c.model.Call("browser_click", map[string]any{"target": "#b"}), what)
			if got := c.beaconed(seen, 2); !slices.Equal(got, []string{"down-false-1-", "up-0"}) {
				t.Errorf("%s reached the page as %q, want no key held and the left button alone", what, got)
			}
			seen += 2
		}
		ends := func(what string) {
			t.Helper()
			if got := c.beaconed(seen, len(letGo)); !slices.Equal(got, letGo) {
				t.Errorf("%s let go of %q, want %q", what, got, letGo)
			}
			seen += len(letGo)
		}

		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		holds("the keys and the press before the hand-back", f)
		c.handBack(t)
		ends("the hand-back")
		modelClicks("the model's click after the hand-back")

		c.take(t, 10_000)
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		holds("the keys and the press before the lapse", f)
		c.asked(t, "the hold lapsed", func(s browser.State) bool { return s.Hold == nil })
		ends("the lapse")
		c.settled(t, c.epoch)
		toldOnce(t, c.model.Call("browser_snapshot", nil), "the first call once the hold lapsed", lost)
		modelClicks("the model's click after the lapse")

		c.take(t, 30_000)
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		c.seq++
		pressed := press()
		pressed.Frame = &browser.FrameRef{Boot: f.Boot, Seq: f.Seq}
		c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, pressed), released)
		refusedAt(t, "the press the hand-back came with", c.outcome(t, c.seq), 0, browser.RefusedNotHeld)
		c.asked(t, "the hold handed back with the press", func(s browser.State) bool { return s.Hold == nil })
		c.settled(t, c.epoch)
		toldOnce(t, c.model.Call("browser_snapshot", nil), "the first call once the hold ended with a press", lost)
		if got := c.beaconed(seen, 1); !slices.Equal(got, []string{"keyup-Shift"}) {
			t.Errorf("the hand-back that came with a press let go of %q, want its Shift alone", got)
		}
		seen++
		modelClicks("the model's click after a hand-back that came with a press")

		s := c.take(t, 30_000)
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		holds("the keys and the press before the gap", f)
		c.relay.Send(batchOf(c.epoch, 3, f.Boot, moveTo(1)))
		o := c.outcome(t, 3)
		if o.Result != "out_of_order" || o.Expected != 4 {
			t.Fatalf("the batch after a gap was answered %+v, want out_of_order expecting 4, the seq after it", o)
		}
		c.seq = o.Expected - 1
		ends("the gap's timeout")
		holds("the keys and the press before the tab event", f)
		other := s.Tabs[1].ID
		if other == c.tab {
			other = s.Tabs[0].ID
		}
		ok(t, "the tab event", c.apply(t, f, browser.Event{Kind: browser.EventTab, Tab: other}), 1)
		ends("the tab event")
		ok(t, "a release after the tab event let go, the hold still held", c.apply(t, f,
			browser.Event{Kind: browser.EventRelease}), 1)
	})
}

// A RELAUNCH FORGETS WHAT A PERSON PRESSED: a browser that crashes with
// Shift and the right button a person pressed comes back holding neither, so
// a release after it lets go of nothing in the browser that crashed. On the
// newest pin with its Node: the relaunch is the supervisor's.
//
// Mutation: keep what was pressed across a relaunch.
func TestARelaunchForgetsWhatAPersonPressed(t *testing.T) {
	c := panelOn(t, boxhelpertest.Newest(t), boxhelpertest.Options{})
	c.take(t, 30_000)
	f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
	ok(t, "the press", c.apply(t, f, pointAt(browser.MouseDown, browser.ButtonRight, 100, 100,
		browser.ModifierShift)), 1)
	if err := procgroup.Kill(c.box.Supervisor(t).Chromium.PID); err != nil {
		t.Fatal(err)
	}
	c.asked(t, "the browser relaunched", func(s browser.State) bool {
		return s.Running == browser.RunStateRunning && len(s.Tabs) == 1 && s.Tabs[0].ID != c.tab
	})
	ok(t, "a release after the relaunch", c.apply(t, f, browser.Event{Kind: browser.EventRelease}), 1)
	raw, err := os.ReadFile(filepath.Join(c.box.Folder, "supervisor.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), " release_failed ") {
		t.Errorf("the release after a relaunch let go in the browser that crashed:\n%s", raw)
	}
}

// dragPage is a browser_evaluate function that lays out a draggable #src and
// a drop target #dst, whose drop beacons what was dragged.
const dragPage = `() => {
	document.body.innerHTML = '<div id=src draggable=true style="position:absolute;left:100px;top:100px;' +
		'width:80px;height:80px;background:#c33">drag</div><div id=dst style="position:absolute;left:400px;' +
		'top:100px;width:120px;height:120px;background:#3c3">drop</div>'
	const src = document.getElementById('src'), dst = document.getElementById('dst')
	src.addEventListener('dragstart', (e) => e.dataTransfer.setData('text/plain', 'moved'))
	dst.addEventListener('dragover', (e) => e.preventDefault())
	dst.addEventListener('drop', (e) => {
		e.preventDefault()
		fetch('/beacon/drop-' + e.dataTransfer.getData('text/plain'))
	})
	return 'armed'
}`

// AN HTML5 DRAG COMPLETES THROUGH THE PANEL'S MOUSE: a press on a draggable
// element, moves across the page and a release on a drop target, as a
// person's drag sends them, drop what was dragged there, Playwright's mouse
// carrying the drag a headless browser holds. On each pin with its Node.
//
// Mutation: dispatch a move without Playwright's mouse.
func TestAnHtml5DragCompletesThroughThePanelsMouse(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		acted(t, c.model.Call("browser_evaluate", map[string]any{"function": dragPage}), "the drag page")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		events := []browser.Event{pointAt(browser.MouseDown, browser.ButtonLeft, 140, 140)}
		for _, x := range []float64{180, 260, 340, 420, 460} {
			events = append(events, pointAt(browser.MouseMove, "", x, 150))
		}
		events = append(events, pointAt(browser.MouseUp, browser.ButtonLeft, 460, 160))
		ok(t, "the drag", c.apply(t, f, events...), len(events))
		if got := c.beaconed(0, 1); !slices.Equal(got, []string{"drop-moved"}) {
			t.Errorf("the drag ended in %q, want what was dragged dropped", got)
		}
	})
}

// middlePage holds words to select, a field, a link, and a frame of other's
// site holding a field of its own (middleFrame): each field beacons its value
// as it changes, and the page each auxclick's button.
func middlePage(other string) string {
	return `<!doctype html><title>Middle</title>
<style>body{margin:0}p,a{position:absolute;left:20px;margin:0;font:20px/30px monospace}
textarea{position:absolute;left:20px;top:100px;width:300px;height:60px}
iframe{position:absolute;left:400px;top:100px;width:320px;height:100px;border:0}</style>
<p style="top:20px">words the box selects</p><textarea></textarea>
<a style="top:220px" href="/opened">a link</a><iframe src="` + other + `middle-frame"></iframe>
<script>
const field = document.querySelector('textarea')
field.addEventListener('input', () => fetch('/beacon/top-' + field.value))
document.addEventListener('auxclick', (e) => fetch('/beacon/aux-' + e.button))
</script>`
}

// middleFrame is middlePage's frame: a field at 10, 10, 280 by 60.
const middleFrame = `<!doctype html><title>Frame</title>
<style>body{margin:0}textarea{position:absolute;left:10px;top:10px;width:280px;height:60px}</style>
<textarea></textarea>
<script>
const field = document.querySelector('textarea')
field.addEventListener('input', () => fetch('/beacon/oop-' + field.value))
</script>`

// A MIDDLE CLICK PASTES NOTHING OF THE BOX'S OWN: Chromium on Linux pastes
// its own selection at a middle release in a field, words a person's drag
// selected in the box among them, which the person never meant to paste; so
// a middle click in a field, of the top document or another site's frame,
// leaves only what is typed after it, while a link still opens a tab under
// it and the page hears each auxclick. On each pin with its Node.
//
// Mutation: arm no frame at a middle press, and each field takes the words.
func TestAMiddleClickPastesNothingOfTheBoxsOwn(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/middle-frame", middleFrame)
		c.page.Serve("/middle", middlePage(c.page.Other()))
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "middle"}), "the page")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		selected := func() {
			t.Helper()
			ok(t, "the drag across the words", c.apply(t, f, pointAt(browser.MouseDown, browser.ButtonLeft, 21, 35),
				pointAt(browser.MouseMove, "", 200, 35), pointAt(browser.MouseMove, "", 380, 35),
				pointAt(browser.MouseUp, browser.ButtonLeft, 380, 35)), 4)
		}
		middle := func(x, y float64) browser.Event {
			return pointAt(browser.MouseClick, browser.ButtonMiddle, x, y)
		}

		selected()
		ok(t, "a middle click in the field, and x", c.apply(t, f, middle(100, 130), typed("x")), 2)
		if got := c.beaconed(0, 2); !slices.Equal(got, []string{"aux-1", "top-x"}) {
			t.Errorf("the field heard %q, want its auxclick and x alone", got)
		}
		selected()
		ok(t, "a middle click in the frame's field, and y", c.apply(t, f, middle(500, 140), typed("y")), 2)
		if got := c.beaconed(2, 1); !slices.Equal(got, []string{"oop-y"}) {
			t.Errorf("the frame's field heard %q, want y alone", got)
		}
		ok(t, "a middle click on the link", c.apply(t, f, middle(40, 235)), 1)
		c.asked(t, "the link's tab", func(s browser.State) bool { return len(s.Tabs) == 2 })
		if got := c.beaconed(3, 1); !slices.Equal(got, []string{"aux-1"}) {
			t.Errorf("the link's middle click reached the page as %q, want its auxclick", got)
		}
	})
}

// BACK AND RELOAD WAIT FOR COMMIT, NOT FOR LOAD: a reload of a page whose
// load a subresource holds open is applied once it commits, the subresource
// still held; a back from a page that asks before it leaves is applied as
// its beforeunload dialog opens, listed in the state, and the person's
// accept completes it. On each pin with its Node.
//
// Mutations, each red: wait for load; wait for the navigation past a dialog.
func TestBackAndReloadWaitForCommitNotForLoad(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := panelOn(t, env, boxhelpertest.Options{})
		c.page.Serve("/a", "<!doctype html><title>A</title><p>a")
		// Only the reloaded b asks before it leaves: the snapshot answering the
		// model's navigation runs as a user's gesture, which lets a page ask.
		c.page.Serve("/b", `<!doctype html><title>B</title><p id=p style="height:300px">b
<script>
if (performance.getEntriesByType('navigation')[0].type === 'reload') {
	onbeforeunload = (e) => { e.preventDefault(); e.returnValue = '' }
	document.write('<img src="/held/slow">')
}
</script>`)
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "a"}), "page a")
		acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "b"}), "page b")
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		reload := browser.Event{Kind: browser.EventNav, Action: string(browser.NavReload)}
		ok(t, "the reload", c.apply(t, f, reload), 1)
		c.page.Arrived("slow")
		c.page.Release("slow")
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		ok(t, "a click on b, which lets it ask before it leaves", c.apply(t, f, clickAt(50, 50)), 1)
		back := browser.Event{Kind: browser.EventNav, Action: string(browser.NavBack)}
		ok(t, "the back past a page that asks", c.apply(t, f, back), 1)
		asked := c.asked(t, "the page asking before it leaves", func(s browser.State) bool { return len(s.Dialogs) > 0 })
		listed(t, "the page asking before it leaves", asked, browser.DialogBeforeUnload, "", "")
		ok(t, "the person's leave", c.apply(t, f, browser.Event{Kind: browser.EventDialog,
			Dialog: asked.Dialogs[0].ID, Action: string(browser.DialogAccept)}), 1)
		c.asked(t, "page a, back", func(s browser.State) bool {
			return len(s.Dialogs) == 0 && strings.HasSuffix(frontURL(s), "/a")
		})
	})
}

// snapshotOf fails t unless the model's snapshot reads the page at path as
// its server's current page: the snapshot lists every tab open, so its page
// line alone says which one the server acts on.
func snapshotOf(t *testing.T, c *panel, what, path string) {
	t.Helper()
	r := c.model.Call("browser_snapshot", nil)
	acted(t, r, what)
	if !strings.Contains(r.Text(), "- Page URL: "+c.page.URL()+strings.TrimPrefix(path, "/")+"\n") {
		t.Errorf("%s reads %q, want the page at %s", what, r.Text(), path)
	}
}

// THE TAB A PERSON LEFT IS THE TAB THE MODEL ACTS ON: a person's tab event,
// and a popup the person's click opened, each move the view and the model's
// server's current tab, so after the hand-back the model's snapshot reads the
// person's tab; and a model connection that begins while held moves no view,
// its server made to act on the person's tab once the hold ends. On the
// newest pin with its Node.
//
// Mutation: bring the page to the front without selecting it in the server.
func TestTheTabAPersonLeftIsTheTabTheModelActsOn(t *testing.T) {
	c := panelOn(t, boxhelpertest.Newest(t), boxhelpertest.Options{})
	c.page.Serve("/a", `<!doctype html><title>A</title><a id=pop href="/c" target=_blank `+
		`style="position:absolute;left:0;top:0;width:300px;height:100px">pop</a>`)
	c.page.Serve("/b", "<!doctype html><title>B</title><p>b")
	c.page.Serve("/c", "<!doctype html><title>C</title><p>c")
	acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "a"}), "page a")
	acted(t, c.model.Call("browser_tabs", map[string]any{"action": "new"}), "a second tab")
	acted(t, c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "b"}), "page b")
	acted(t, c.model.Call("browser_tabs", map[string]any{"action": "select", "index": 0}), "page a again")
	s := c.take(t, 30_000)
	a, b := c.tab, s.Tabs[1].ID
	f := c.latest(t, a, func(browser.FrameMeta) bool { return true })
	ok(t, "the tab event to b", c.apply(t, f, browser.Event{Kind: browser.EventTab, Tab: b}), 1)
	c.asked(t, "b in view", func(s browser.State) bool { return front(s) == b })
	c.handBack(t)
	snapshotOf(t, c, "the model's snapshot after the tab event", "/b")

	c.take(t, 30_000)
	f = c.latest(t, b, func(browser.FrameMeta) bool { return true })
	ok(t, "the tab event to a", c.apply(t, f, browser.Event{Kind: browser.EventTab, Tab: a}), 1)
	c.asked(t, "a in view", func(s browser.State) bool { return front(s) == a })
	f = c.latest(t, a, func(browser.FrameMeta) bool { return true })
	ok(t, "the click on a's popup link", c.apply(t, f, clickAt(50, 50)), 1)
	popped := c.asked(t, "the popup in view, its title read", func(s browser.State) bool {
		return len(s.Tabs) == 3 && front(s) != a && front(s) != b &&
			slices.ContainsFunc(s.Tabs, func(tab browser.Tab) bool { return tab.Front && tab.Title == "C" })
	})
	c.handBack(t, "C ("+strings.TrimSuffix(c.page.URL(), "/")+")")
	snapshotOf(t, c, "the model's snapshot after the popup", "/c")

	c.model.Close()
	c.relay.Next("checkin", "the check-in once the model connection closed", disconnected(t))
	c.take(t, 30_000)
	c.model = c.box.MCP(t, jobA)
	c.model.Initialize("2025-11-25", map[string]any{})
	c.relay.Next("checkin", "the check-in of the model connection begun while held", func(r boxhelpertest.Record) bool {
		var in browser.Checkin
		r.Decode(t, &in)
		return in.Connected
	})
	f = c.latest(t, front(popped), func(browser.FrameMeta) bool { return true })
	ok(t, "a move on the popup once a model connection began", c.apply(t, f,
		pointAt(browser.MouseMove, "", 10, 10)), 1)
	c.handBack(t)
	snapshotOf(t, c, "the new connection's snapshot", "/c")
}

// A HAND-BACK LETS THE MODEL ON ONCE ITS SERVER FOLLOWS THE PERSON'S TAB: as
// a held hold ends over a page in view its job's server does not act on, the
// job's calls are refused in the hold's words while the control's own list
// and then select of that page run, and once both answered its next call is
// told the end, logged hold_settled; a server that answers neither within
// control.event_ms lets the model on at the bound, logged late. On each
// Node's probe clock.
//
// Mutations, each red: let the model on at the hold's end; select without
// listing; wait for the server without a bound.
func TestAHandBackLetsTheModelOnOnceItsServerFollowsThePersonsTab(t *testing.T) {
	t.Parallel()
	const eventMS = 4_000
	urls := []string{"http://a/", "http://b/"}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"event_ms": eventMS}}}).Probe(t)
		refused := func(what string) {
			t.Helper()
			if got := told(t, p, jobA); got != refusal {
				t.Fatalf("%s: the model's call was answered %q, want the hold's refusal", what, got)
			}
		}
		toldEnd := func(what string) {
			t.Helper()
			if got, want := told(t, p, jobA), closingAfter(lost); got != want {
				t.Fatalf("%s: the model's call was answered %q, want the end told, %q", what, got, want)
			}
		}
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "tabs", jobA, urls, 0, 1)
		seen := controlDo(t, p, "record", jobA, released)
		called(t, "the end", seen, map[string]any{"action": "list"})
		refused("while the list runs")
		seen = controlDo(t, p, "answer", "### Result\n- 0: (current) [A](http://a/)\n- 1: [B](http://b/)")
		called(t, "the list answered", seen, map[string]any{"action": "list"},
			map[string]any{"action": "select", "index": float64(1)})
		refused("while the select runs")
		seen = controlDo(t, p, "answer", "### Result\n- 0: [A](http://a/)\n- 1: (current) [B](http://b/)")
		settledAs(t, "the select answered", seen, 1, false)
		toldEnd("once the server followed")

		controlDo(t, p, "tabs", jobA, urls, 1, 1)
		controlDo(t, p, "record", jobA, holdOf(jobA, 2))
		controlDo(t, p, "tabs", jobA, urls, 0, 1)
		controlDo(t, p, "record", jobA, released)
		advance(p, eventMS-1)
		refused("a millisecond short of control.event_ms")
		advance(p, 1)
		settledAs(t, "control.event_ms passed", controlDo(t, p, "fields"), 2, true)
		toldEnd("at control.event_ms, the server silent")
	})
}

// A HAND-BACK WAITS FOR THE PERSON'S EVENT UNDER WAY: a held hold that ends
// while a person's reload has yet to commit refuses its job's calls in the
// hold's words until the reload is done, then lets the model on, logged
// hold_settled, so the model's next call never meets the person's event. On
// each Node's probe clock.
//
// Mutation: let the model on before the event under way is done.
func TestAHandBackWaitsForThePersonsEventUnderWay(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "tabs", jobA, []string{"http://a/"}, 0, 0)
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "record", jobA, batchOf(1, 1, boot, browser.Event{Kind: browser.EventNav,
			Action: string(browser.NavReload)}))
		controlDo(t, p, "record", jobA, released)
		if got := told(t, p, jobA); got != refusal {
			t.Fatalf("while the person's reload commits, the model's call was answered %q, want the hold's refusal",
				got)
		}
		settledAs(t, "the reload committed", controlDo(t, p, "answer", ""), 1, false)
		if got, want := told(t, p, jobA), closingAfter(lost); got != want {
			t.Errorf("once the reload committed, the model's call was answered %q, want the end told, %q", got, want)
		}
	})
}

// called fails t unless seen's control made job A's own browser_tabs calls
// with args, in order, and no other.
func called(t *testing.T, what string, seen holdSeen, args ...map[string]any) {
	t.Helper()
	match := len(seen.Calls) == len(args)
	for i := 0; match && i < len(args); i++ {
		match = seen.Calls[i].Job == jobA && seen.Calls[i].Tool == "browser_tabs" &&
			reflect.DeepEqual(seen.Calls[i].Args, args[i])
	}
	if !match {
		t.Fatalf("%s: the control's own calls are %+v, want browser_tabs with %v", what, seen.Calls, args)
	}
}

// settledAs fails t unless seen's control logged epoch's end settled last,
// late or not.
func settledAs(t *testing.T, what string, seen holdSeen, epoch int64, late bool) {
	t.Helper()
	var last *settle
	for _, e := range seen.Logged {
		if e.Kind == "hold_settled" {
			last = &settle{Epoch: e.Epoch, Late: e.Late}
		}
	}
	if last == nil || *last != (settle{Epoch: epoch, Late: late}) {
		t.Fatalf("%s: the last end settled is %+v, want epoch %d's, late %v", what, last, epoch, late)
	}
}

// NOTHING A PERSON TYPES REACHES THE BOX'S LOGS: batches of every kind of
// event this build reads, each text, value and point a marker, handed to the
// supervisor by the real relay from the bridge, applied or refused, a copy
// handing a marker back among them, leave neither supervisor.log nor the
// relay's log holding a marker or a key, and each is answered once, posted to
// the bridge. On the newest pin with its Node.
//
// Mutations, each red: log a refused batch's events; log what a copy read.
func TestNothingAPersonTypesReachesTheBoxsLogs(t *testing.T) {
	env := boxhelpertest.Newest(t)
	box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
	if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
		t.Fatalf("ensure answered %+v", got)
	}
	page := boxhelpertest.NewHeldPage(t)
	model := box.MCP(t, jobA)
	model.Initialize("2025-11-25", map[string]any{})
	acted(t, model.Call("browser_navigate", map[string]any{"url": page.URL()}), "the first navigate")
	const marker = "4417.2938"
	acted(t, model.Call("browser_evaluate", map[string]any{"function": `() => {
		document.body.innerHTML = '<input id=t value="copy-` + marker + `" style="position:absolute;left:20px;top:20px">' +
			'<input type=password style="position:absolute;left:400px;top:300px;width:100px;height:30px">'
		const t = document.getElementById('t')
		t.focus()
		t.select()
		return 'armed'
	}`}), "the fields")
	bridge := boxhelpertest.NewFakeBridge(t)
	box.Relay(t, bridge.URL(), jobA)
	bridge.Watch(true, browser.WatchFPS)
	bridge.Place(browser.Hold{Job: jobA, Epoch: 1, TTLMS: 30_000, Refusal: refusal, Cut: cutOff, Lost: lost})
	bridge.Await("the held state", 0, func(r boxhelpertest.Request) bool {
		var s browser.State
		return r.Verb == "state" && json.Unmarshal(r.Body, &s) == nil && s.Hold != nil &&
			s.Hold.Phase == browser.HoldHeld
	})
	var f browser.FrameMeta
	if err := json.Unmarshal([]byte(bridge.Await("a frame", 0, boxhelpertest.Verb("frame")).Frame), &f); err != nil {
		t.Fatal(err)
	}
	x, y, d := 417.2938, 311.2938, 4417.2938
	point := func(e browser.Event) browser.Event {
		e.X, e.Y, e.Frame = &x, &y, &browser.FrameRef{Boot: f.Boot, Seq: f.Seq}
		return e
	}
	batches := [][]browser.Event{
		{copied, {Kind: browser.EventText, Text: "text-" + marker, Source: browser.SourceTyped},
			pressed(browser.KeyBackspace), {Kind: browser.EventKey, Action: string(browser.KeyPress),
				Code: browser.CodeKeyA, Modifiers: []browser.Modifier{browser.ModifierControl}}},
		{point(browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick), Button: browser.ButtonLeft}),
			{Kind: browser.EventText, Text: "secret-" + marker, Source: browser.SourcePaste}},
		{{Kind: browser.EventConfirmField, Field: "f1"}, {Kind: browser.EventDialog, Dialog: "d1",
			Action: string(browser.DialogAccept), Text: "prompt-" + marker}},
		{point(browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseMove)}),
			point(browser.Event{Kind: browser.EventWheel, DX: &d, DY: &d}), {Kind: browser.EventRelease},
			{Kind: browser.EventNav, Action: string(browser.NavReload)}, {Kind: browser.EventTab, Tab: f.Tab}},
		{{Kind: browser.EventSelect, Select: "s1", Value: "select-" + marker}},
		{{Kind: browser.EventDialog, Dialog: "d1", Action: string(browser.DialogAccept)}},
		{point(browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick),
			Button: browser.ButtonLeft, Modifiers: []browser.Modifier{browser.ModifierAlt}}), {Kind: "later"}},
	}
	for i, events := range batches {
		bridge.Command(browser.Batch{Seq: int64(i + 1), Boot: f.Boot, Events: events}.Command(1))
	}
	posted := map[int64]int{}
	answers := map[int64]outcome{}
	for after := 0; len(posted) < len(batches); {
		r := bridge.Await("the next batch's answer", after, boxhelpertest.Verb("outcome"))
		after = r.N
		var o outcome
		if json.Unmarshal(r.Body, &o) == nil && o.T == "outcome" {
			posted[o.Seq]++
			answers[o.Seq] = o
		}
	}
	for seq, n := range posted {
		if n != 1 {
			t.Errorf("batch %d was answered %d times, want once", seq, n)
		}
	}
	if o := answers[1]; o.Result != "applied" || o.Copied != "copy-"+marker {
		t.Errorf("the batch that copies was answered %+v, want it applied, handing the marker back", o)
	}
	if o := answers[2]; o.Reason != browser.RefusedSensitiveField {
		t.Errorf("the batch typing into a password field was answered %+v, want sensitive_field", o)
	}
	for _, log := range []string{filepath.Join(box.Folder, "supervisor.log"),
		filepath.Join(box.Home, ".crewlet", boxhelpertest.RelayLog)} {
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{marker, "417.29", "Backspace", "KeyA"} {
			if strings.Contains(string(raw), word) {
				t.Errorf("%s holds a person's text, value, key or point, %s:\n%s", filepath.Base(log), word, raw)
			}
		}
	}
}
