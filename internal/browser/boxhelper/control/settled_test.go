package control_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// eventMS is control.event_ms of g's box, as its supervisor was launched.
func eventMS(t *testing.T, g *guarding) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(g.box.Folder, "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var launch struct {
		Control struct {
			EventMS int `json:"event_ms"`
		} `json:"control"`
	}
	if err := json.Unmarshal(data, &launch); err != nil || launch.Control.EventMS == 0 {
		t.Fatalf("launch.json bounds no event (control.event_ms): %v", err)
	}
	return launch.Control.EventMS
}

// asking waits until g's guard waits for n answers of the page's frame at url,
// or has made more than past findings, and is how many it has made.
func (g *guarding) asking(t *testing.T, url string, n, past int) int {
	t.Helper()
	var got struct {
		Found int `json:"found"`
	}
	g.probe.Do(map[string]any{"op": "asking", "url": url, "n": n, "found": past}, &got)
	return got.Found
}

// A KEY IS JUDGED ONCE THE BROWSER HAS SETTLED WHERE THE FOCUS IS: a person's
// word on a page lets their text into the page; with a Tab on its way into
// another site's frame whose process the case holds, text, a named key and a
// chord are each refused page_unresponsive once control.event_ms passed, the
// word notwithstanding; and once the frame goes on, text is judged by the
// field the Tab reached there. Neither page hears any of them. On each pin, on
// the probe's clock, moved once the guard waits for the frame.
//
// Mutations, each red: ask no frame; judge past a frame that does not answer.
func TestAKeyIsJudgedOnceTheBrowserHasSettledWhereTheFocusIs(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		frame := g.page.Other() + "settling-frame"
		g.page.Serve("/settling", `<!doctype html><title>Settling</title><button id=b>b</button>
<iframe src="`+frame+`"></iframe>
<script>
document.getElementById('b').focus()
addEventListener('keydown', (e) => {
	fetch('/beacon/heard-' + e.key)
	if (e.key !== 'ArrowDown') return
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/page', false)
	wait.send()
})
</script>`)
		g.page.Serve("/settling-frame", `<!doctype html><input id=f type=password>
<script>
const f = document.getElementById('f')
f.addEventListener('focus', () => fetch('/beacon/frame-focus'))
for (const heard of ['keydown', 'input']) f.addEventListener(heard, () => fetch('/beacon/heard-in-frame'))
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
})
fetch('/beacon/frame-ready')
</script>`)
		g.open(t, "settling")
		awaitBeacon(t, g.page, "frame-ready")
		c := g.panel(t)
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		id := askedFor(t, "text on the page's button", c.apply(t, f, typed("x")), 0, docID)
		ok(t, "text once the person's word names the page", c.apply(t, f, word(id), typed("x")), 2)
		awaitBeacon(t, g.page, "heard-x")

		// The arrow key's listener holds the page until the frame's process is
		// held, so the Tab after it, judged with it, finds the frame held.
		send := func(events ...browser.Event) {
			c.seq++
			c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, events...))
		}
		send(pressed(browser.KeyArrowDown), pressed(browser.KeyTab))
		g.page.Arrived("page")
		g.page.Release("stop")
		g.page.Arrived("frame")
		g.page.Release("page")
		ok(t, "a Tab into the frame", c.outcome(t, c.seq), 2)

		waiting := []struct {
			what  string
			event browser.Event
		}{
			{"text", typed("go")},
			{"a named key", pressed(browser.KeyEnter)},
			{"a chord", pressed(browser.KeyEnd, browser.ModifierControl)},
		}
		bound := eventMS(t, g)
		made := g.asking(t, frame, 0, 0)
		for i, w := range waiting {
			send(w.event)
			if g.asking(t, frame, i+1, made) > made {
				t.Fatalf("%s was judged while the frame did not answer: %+v", w.what, c.outcome(t, c.seq))
			}
			g.probe.Do(map[string]any{"op": "advance", "ms": bound}, &struct{}{})
			refusedAt(t, w.what+" while the frame does not answer", c.outcome(t, c.seq), 0, browser.RefusedPageUnresponsive)
		}
		g.page.Release("frame")
		awaitBeacon(t, g.page, "frame-focus")
		refusedAt(t, "text once the frame has the focus", c.apply(t, f, typed("go")), 0, browser.RefusedSensitiveField)
		heard := g.page.Beacons(0)
		heard = slices.DeleteFunc(heard, func(b string) bool { return !strings.HasPrefix(b, "heard-") })
		slices.Sort(heard)
		if want := []string{"heard-ArrowDown", "heard-Tab", "heard-x"}; !slices.Equal(heard, want) {
			t.Errorf("the page and its frame heard %q, want %q alone", heard, want)
		}
	})
}

// TEXT SENT AS KEYS STOPS AT THE FIRST READ OF A FIELD IT MAY NOT ENTER: where
// the page's own script moves the focus into a password field after the guard
// read the page for a key and before that key goes, the read before the next
// key refuses the rest sensitive_field, one character typed, and the field
// hears no more than that one, in another site's frame and in the page alike.
// On each pin, the finding kept until the browser has moved the focus.
//
// Mutations, each red: read the guard once a text.
func TestTextSentAsKeysStopsAtTheFirstReadOfAFieldItMayNotEnter(t *testing.T) {
	const field = `<input id=f type=password><script>
f.addEventListener('input', () => fetch('/beacon/field-' + f.value))
f.addEventListener('focus', () => fetch('/beacon/field-focus'))
</script>`
	for _, where := range []struct{ what, moves string }{
		{"another site's frame", "document.querySelector('iframe').focus()"},
		{"the page itself", "f.focus()"},
	} {
		t.Run(where.what, func(t *testing.T) {
			boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
				g := guardOn(t, env)
				html := field
				if where.what != "the page itself" {
					html = `<iframe src="` + g.page.Other() + `moving-field"></iframe>`
				}
				g.page.Serve("/moving", `<!doctype html><button id=b>b</button>`+html+`<script>
fetch('/held/move').then(() => `+where.moves+`)
b.focus()
onload = () => fetch('/beacon/ready')
</script>`)
				g.page.Serve("/moving-field", `<!doctype html>`+field+`<script>
addEventListener('focus', () => f.focus())
</script>`)
				g.open(t, "moving")
				awaitBeacon(t, g.page, "ready")
				c := g.panel(t)
				c.take(t, 30_000)
				f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
				id := askedFor(t, "text on the button", c.apply(t, f, typed("x")), 0, docID)
				// Chromium gives its window the focus at the first key it is sent.
				ok(t, "the person's word on it, and text", c.apply(t, f, word(id), typed("x")), 2)

				made := g.asking(t, "", 0, 0)
				g.probe.Do(map[string]any{"op": "keep_finding"}, &struct{}{})
				c.seq++
				c.relay.Send(batchOf(c.epoch, c.seq, f.Boot, typed("abc")))
				g.asking(t, "", 1, made)
				g.page.Release("move")
				awaitBeacon(t, g.page, "field-focus")
				g.probe.Do(map[string]any{"op": "give_finding"}, &struct{}{})
				o := c.outcome(t, c.seq)
				refusedAt(t, "text as the focus moves", o, 0, browser.RefusedSensitiveField)
				if o.Typed != 1 {
					t.Errorf("text as the focus moves: %d characters went, want 1", o.Typed)
				}
				for _, b := range g.page.Beacons(0) {
					if heard, is := strings.CutPrefix(b, "field-"); is && heard != "focus" && heard != "a" {
						t.Errorf("text as the focus moved reached the field as %q, want its first character at most", heard)
					}
				}
			})
		})
	}
}

// passed is what the guard found on a stand-in page, and how often it asked
// each of its frames.
type passed struct {
	Class  string         `json:"class"`
	Field  string         `json:"field"`
	Asked  map[string]int `json:"asked"`
	Logged []string       `json:"logged"`
}

// A TAB IS FOLLOWED THROUGH EVERY FRAME IT MAY PASS: on a page whose frames
// each have a process of their own, passing a Tab on one frame a round, the
// guard finds the field it ends in past two frames, past one frame and one
// inside it, and in one that came to the page meanwhile; and asks a round a
// frame only until the focus settled with nothing focused, then one, until
// told of a Tab again. On the probe, on each Node.
//
// Mutations, each red: ask one round; ask no round more for a frame inside
// another; count the frames once; ask the frames before the page; ask every
// round each time; forget no settled page at a Tab.
func TestATabIsFollowedThroughEveryFrameItMayPass(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Through passed   `json:"through"`
			Nested  passed   `json:"nested"`
			Late    passed   `json:"late"`
			Still   []passed `json:"still"`
		}
		probe.Do(map[string]any{"op": "focus_passes"}, &got)
		for what, p := range map[string]passed{"two frames": got.Through, "a frame and one inside it": got.Nested,
			"two frames into one that came meanwhile": got.Late} {
			if p.Class != "sensitive" {
				t.Errorf("a Tab through %s was found %+v, want the password field it ends in", what, p)
			}
		}
		rounds := []int{3, 1, 3}
		if len(got.Still) != len(rounds) {
			t.Fatalf("the probe checked the quiet page %d times, want %d", len(got.Still), len(rounds))
		}
		for i, p := range got.Still {
			want := map[string]int{"A": rounds[i], "B": rounds[i], "C": rounds[i]}
			if p.Class != "safe" || !docID.MatchString(p.Field) || !maps.Equal(p.Asked, want) {
				t.Errorf("check %d of a page with nothing focused found %+v, want its document, each frame asked %d times",
					i+1, p, rounds[i])
			}
		}
	})
}

// ONLY A FRAME THAT IS THERE AND CANNOT BE ASKED REFUSES A KEY: the guard
// judges nothing on a page with one whose session does not open or answers
// errors, tried again and logged once, and judges the page past one drawn in
// its own process, and past two that go, though Playwright hears of each only
// later, or go on to other processes. On the probe, on each Node.
//
// Mutations, each red: pass a frame whose session does not open, or that
// answers errors; call it unknown; refuse one that went, one that moved, or
// one drawn in the page's process; ask no page before reading whether one
// went.
func TestOnlyAFrameThatIsThereAndCannotBeAskedRefusesAKey(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Failing map[string]passed `json:"failing"`
		}
		probe.Do(map[string]any{"op": "focus_passes"}, &got)
		for way, judged := range map[string]bool{"shared": true, "goes": true, "moves": true,
			"unopened": false, "erring": false} {
			p := got.Failing[way]
			if judged && (p.Class != "safe" || len(p.Logged) != 0) {
				t.Errorf("a page of a frame %s was found %+v, want its document", way, p)
			}
			if !judged && (p.Class != "" || !slices.Equal(p.Logged, []string{"guard_failed"})) {
				t.Errorf("a page of a frame %s was found %+v, want no finding, logged once", way, p)
			}
		}
	})
}

// THE GUARD IS TOLD OF EVERY TAB ON ITS WAY: each Tab a person sends, down,
// pressed or under Shift, and each end of a hold, past which the model sends
// its own; no other key tells it. On the probe, on each Node.
//
// Mutations, each red: tell it of no Tab; of none under a modifier; of no
// hold's end; of every key.
func TestTheGuardIsToldOfEveryTabOnItsWay(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		down := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyTab}
		for i, step := range []struct {
			what  string
			event browser.Event
			tabs  int
		}{
			{"an arrow key", pressed(browser.KeyArrowDown), 0},
			{"a Tab", pressed(browser.KeyTab), 1},
			{"a Tab under Shift", pressed(browser.KeyTab, browser.ModifierShift), 2},
			{"a Tab held down", down, 3},
		} {
			p.send(int64(i+1), step.event)
			p.applied(step.what, int64(i+1), 1)
			if p.last.Tabs != step.tabs {
				t.Errorf("after %s the guard was told of %d Tabs, want %d", step.what, p.last.Tabs, step.tabs)
			}
		}
		if got := p.do("held"); got.Tabs != 4 {
			t.Errorf("after the hold's end the guard was told of %d Tabs, want 4", got.Tabs)
		}
	})
}
