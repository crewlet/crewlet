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

// checks is what the probe says of g's guard's checks: how many began, and
// whether the last is over.
type checks struct {
	Begun int  `json:"begun"`
	Over  bool `json:"over"`
}

// checked is g's guard's checks once it began one past those before, and that
// is over or waits while the page's frame at url has a question to answer; or
// now, with no before.
func (g *guarding) checked(url string, before *checks) *checks {
	op := map[string]any{"op": "asking", "url": url}
	if before != nil {
		op["past"] = before.Begun
	}
	var got checks
	g.probe.Do(op, &got)
	return &got
}

// unanswered has c send events, the last of which the guard judges by the
// page's frame at url, which does not answer: the outcome, refused no_answer
// there once control.event_ms passed on the probe's clock.
func (g *guarding) unanswered(t *testing.T, c *panel, f browser.FrameMeta, what, url string,
	events ...browser.Event) outcome {
	t.Helper()
	before := g.checked(url, nil)
	c.send(f, events...)
	if g.checked(url, before).Over {
		t.Fatalf("%s: judged while the frame did not answer: %+v", what, c.outcome(t, c.seq))
	}
	g.probe.Do(map[string]any{"op": "advance", "ms": eventMS(t, g)}, &struct{}{})
	o := c.outcome(t, c.seq)
	refusedAt(t, what, o, len(events)-1, browser.RefusedNoAnswer)
	return o
}

// A KEY IS JUDGED ONCE THE BROWSER HAS SETTLED WHERE THE FOCUS IS: a person's
// word on a page lets their text into the page; with a Tab on its way into
// another site's frame whose process the case holds, text, a named key and a
// chord are each refused no_answer once control.event_ms passed, the
// word notwithstanding; and once the frame goes on, text is judged by the
// field the Tab reached there. Neither page hears any of them. On each pin, on
// the probe's clock, moved once the guard waits for the frame.
//
// Mutation: refuse a check that outlasts control.event_ms unknown_field.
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
		c.send(f, pressed(browser.KeyArrowDown), pressed(browser.KeyTab))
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
		for _, w := range waiting {
			g.unanswered(t, c, f, w.what+" while the frame does not answer", frame, w.event)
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

				before := g.checked("", nil)
				g.probe.Do(map[string]any{"op": "keep_finding"}, &struct{}{})
				c.send(f, typed("abc"))
				g.checked("", before)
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
	Gave   []string       `json:"gave"`
}

// A TAB IS FOLLOWED THROUGH EVERY FRAME IT MAY PASS: on a page whose frames
// each have a process of their own, passing a person's Tab on one frame a
// round, the guard finds the field it ends in past two frames, past one frame
// and one inside it, and in one that came to the page meanwhile; and with
// nothing focused but a document's body it asks a round a frame only until such
// a Tab came to rest, and none once it did, as where the page says it ran off
// its end, unless it said so before the Tab. On the probe, on each Node.
//
// Mutations, each red: ask one round; ask no round more for a frame inside
// another; count the frames once; ask the page alone; ask every round each
// time; take a focused body for a field; hear no page that lost the focus, or
// one that had before.
func TestATabIsFollowedThroughEveryFrameItMayPass(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Through passed   `json:"through"`
			Nested  passed   `json:"nested"`
			Late    passed   `json:"late"`
			Still   []passed `json:"still"`
			Ended   []passed `json:"ended"`
			Adrift  []passed `json:"adrift"`
		}
		probe.Do(map[string]any{"op": "focus_passes"}, &got)
		for what, p := range map[string]passed{"two frames": got.Through, "a frame and one inside it": got.Nested,
			"two frames into one that came meanwhile": got.Late} {
			if p.Class != "sensitive" {
				t.Errorf("a Tab through %s was found %+v, want the password field it ends in", what, p)
			}
		}
		// A page is asked a round more once brought to the front, and once more
		// where it was given the focus after.
		for what, page := range map[string]struct {
			checks []passed
			rounds []int
		}{
			"with nothing focused":                      {got.Still, []int{1, 3, 0}},
			"a Tab ran off, and brought to the front":   {got.Ended, []int{2}},
			"that lost the focus for good before a Tab": {got.Adrift, []int{3, 5, 0}},
		} {
			if len(page.checks) != len(page.rounds) {
				t.Fatalf("the probe checked a page %s %d times, want %d", what, len(page.checks), len(page.rounds))
			}
			for i, p := range page.checks {
				n := page.rounds[i]
				want := map[string]int{"A": n, "B": n, "C": n}
				maps.DeleteFunc(want, func(_ string, n int) bool { return n == 0 })
				if p.Class != "safe" || !docID.MatchString(p.Field) || !maps.Equal(p.Asked, want) {
					t.Errorf("check %d of a page %s found %+v, want its document, each frame asked %d times", i+1, what, p, n)
				}
			}
		}
	})
}

// ONLY A FRAME THAT IS THERE AND CANNOT BE ASKED REFUSES A KEY: with a person's
// Tab perhaps in it, the guard judges nothing on a page with one whose session
// does not open or answers errors, tried again and logged once, and judges the
// page past one drawn in its own process, and past two that go, though
// Playwright hears of each only later, or go on to other processes. On the
// probe, on each Node.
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

// beside is what the guard found on a stand-in page beside a frame that says
// nothing: its first check's class, "waits" or "refused", how often it brought
// the page to the front and paused for the frame, how often the next check
// paused, and the class once the frame says it has the focus.
type beside struct {
	First   string `json:"first"`
	Fronted int    `json:"fronted"`
	Pauses  int    `json:"pauses"`
	Again   int    `json:"again"`
	Then    string `json:"then"`
}

// A SILENT FRAME HOLDS A KEY UP ONLY WHERE THE FOCUS MAY BE IN IT: beside one
// that hangs or answers errors, once a press landed on the page itself, its own
// field is judged with no frame asked, and its body past one pause. A key waits,
// or is refused past an error, never as an unknown field's, where a hold ended
// since; where the page names the frame; past a press or release in it, or one
// not read; past a Tab, unless seen at rest before the press after it; and where
// no document has the focus once the page, no other tab, came to the front.
//
// Mutations, each red: ask every frame each time; pause at each check; let a
// hold's end, a press, one not read or a Tab owe nothing; settle a hold's end at
// a release; end a Tab at a press; call a silent frame's field unknown; ask no
// frame; front no page, or every tab.
func TestASilentFrameHoldsAKeyUpOnlyWhereTheFocusMayBeInIt(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Found map[string]map[string]beside `json:"found"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		near, judged := beside{"safe", 0, 0, 0, "sensitive"}, beside{"safe", 0, 1, 0, "sensitive"}
		asked, held := beside{"waits", 0, 0, 0, "sensitive"}, beside{"waits", 0, 1, 0, "sensitive"}
		for what, want := range map[string]beside{
			"own": near, "none": judged, "ended": held, "ended_released": held, "ended_pressed": near,
			"named": held, "stale": {"sensitive", 0, 1, 0, "sensitive"},
			"tabbed": held, "tabbed_past": near, "tabbed_pressed": held, "tabbed_rested": near, "tabbed_resting": held,
			"pressed": asked, "pressed_other": near, "pressed_unread": held, "released": asked,
			"lost": {"waits", 1, 1, 0, "sensitive"}, "lost_given_page": {"safe", 1, 1, 0, "sensitive"},
			"lost_given_B": {"sensitive", 1, 1, 0, "sensitive"},
		} {
			if silent := got.Found[what]["silent"]; silent != want {
				t.Errorf("%s: beside a frame that hangs the guard found %+v, want %+v", what, silent, want)
			}
			want.First = map[string]string{"waits": "refused"}[want.First] + strings.TrimPrefix(want.First, "waits")
			if failing := got.Found[what]["failing"]; failing.First != want.First || failing.Then != want.Then {
				t.Errorf("%s: beside a frame that answers errors the guard found %+v, want %s, then %s",
					what, failing, want.First, want.Then)
			}
		}
	})
}

// A PRESS THAT GIVES A FRAME'S ELEMENT THE FOCUS SETTLES A HOLD'S START: beside
// a frame that hangs or answers errors, once a press landed in another frame and
// an element there says it has the focus, that element is judged with no other
// frame asked, also where it says so only at the second key. A key waits, or is
// refused past an error, where the frame's document alone says so or the page's
// own field does, the press came before the hold's start, or it was a release
// alone. On the probe, on each Node.
//
// Mutations, each red: settle a hold's start at no press in a frame; at a
// release, at one before it, on the document's word or wherever the focus is;
// forget the press at a key it did not settle.
func TestAPressThatGivesAFrameTheFocusSettlesAHoldsStart(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Found map[string]map[string]beside `json:"found"`
			Late  string                       `json:"entered_late"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		held := beside{"waits", 0, 1, 0, "sensitive"}
		for what, want := range map[string]beside{
			"ended_entered": {"sensitive", 0, 0, 0, "sensitive"}, "ended_entered_unfocused": held,
			"ended_entered_before": held, "ended_released_other": held, "ended_pressed_other": held,
		} {
			if silent := got.Found[what]["silent"]; silent != want {
				t.Errorf("%s: beside a frame that hangs the guard found %+v, want %+v", what, silent, want)
			}
			first := strings.Replace(want.First, "waits", "refused", 1)
			if failing := got.Found[what]["failing"]; failing.First != first {
				t.Errorf("%s: beside a frame that answers errors the guard found %+v, want %s", what, failing, first)
			}
		}
		if got.Late != "sensitive" {
			t.Errorf("once the frame said it has the focus, a key after one that waits was found %q, want its password field", got.Late)
		}
	})
}

// THE GUARD IS TOLD OF A TAB THE MODEL SENDS BEFORE THE SERVER HAS THE CALL: a
// browser_press_key whose keys, split at each +, hold a Tab, in the server's
// current tab, or every tab where another call runs or the box lost track of
// which it is; any other call as one that crosses a Tab; one the gate answers,
// under a hold or with its end, as nothing. The server's answer alone says it is
// over, in the tabs told, whichever is current by then; an error only where the
// Tab was the first key. On each Node.
//
// Mutations, each red: tell no Tab of the model's; tell a chord's not, or every
// key; tell a refused call's, or one's told of an end; the tab in view; the
// current alone beside another call, or astray; no crossing; an end with no
// answer, at every error or at none; an end in the tab current by then.
func TestTheGuardIsToldOfATabTheModelSendsBeforeTheServerHasTheCall(t *testing.T) {
	t.Parallel()
	urls := []string{"http://a/", "http://b/"}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "record", jobA, released)
		controlDo(t, p, "tabs", jobA, urls, 0, 1)
		asked, seen := 0, 0
		calls := func(tool string, args map[string]any) func() holdSeen {
			return func() holdSeen {
				asked++
				return controlDo(t, p, "gate", jobA, boundary, tool, args)
			}
		}
		press := func(key string) func() holdSeen {
			return calls("browser_press_key", map[string]any{"key": key})
		}
		answers := func(failed bool) func() holdSeen {
			return func() holdSeen { return controlDo(t, p, "flown", jobA, 0, asked-1, failed) }
		}
		does := func(call string, args ...any) func() holdSeen {
			return func() holdSeen { return controlDo(t, p, call, args...) }
		}
		for _, step := range []struct {
			what string
			do   func() holdSeen
			want []string
		}{
			{"a Tab answered with a hold's end", press("Tab"), nil},
			{"a Tab", press("Tab"), []string{"tabbed t1"}},
			{"it runs", does("flown", jobA, 1), nil},
			{"the second tab current", does("tabs", jobA, urls, 1, 1), nil},
			{"it is answered", answers(false), []string{"over t1"}},
			{"a Tab under Shift", press("Shift+Tab"), []string{"tabbed t2"}},
			{"it fails", answers(true), nil},
			{"another", press("Shift+Tab"), []string{"tabbed t2"}},
			{"it is answered well", answers(false), []string{"over t2"}},
			{"a chord that begins with a Tab", press("Tab+a"), []string{"tabbed t2"}},
			{"it fails too", answers(true), []string{"over t2"}},
			{"a letter", press("a"), []string{"crossed t2"}},
			{"a key only named like one", press("Table"), []string{"crossed t2"}},
			{"a tab character typed slowly", calls("browser_type", map[string]any{"text": "\t", "slowly": true}),
				[]string{"crossed t2"}},
			{"a call without arguments", calls("browser_press_key", nil), []string{"crossed t2"}},
			{"a call running", does("flown", jobA, 1), nil},
			{"a Tab beside it", press("Tab"), []string{"tabbed t1", "tabbed t2", "crossed t1", "crossed t2"}},
			{"another call beside it", press("a"), []string{"crossed t1", "crossed t2"}},
			{"both cut off", does("flown", jobA, 0), nil},
			{"a tab move the box cannot follow", does("moved", jobA, "### Result\n- 0: (current) [A](http://a/)"), nil},
			{"a Tab astray", press("Tab"), []string{"tabbed t1", "tabbed t2"}},
			{"its answer", answers(false), []string{"over t1", "over t2"}},
			{"a tab move it can follow", does("moved", jobA, "### Result\n- 0: (current) [A](http://a/)\n- 1: [B](http://b/)"), nil},
			{"a Tab after it", press("Tab"), []string{"tabbed t1"}},
			{"a hold", does("record", jobA, holdOf(jobA, 2)), nil},
			{"a Tab refused under it", press("Tab"), nil},
		} {
			got := step.do().Guarded
			if told := got[seen:]; !slices.Equal(told, step.want) {
				t.Errorf("%s: the guard was told %q, want %q", step.what, told, step.want)
			}
			seen = len(got)
		}
	})
}

// A TAB THE MODEL SENT IS OWED FOR AS A PERSON'S IS: beside a frame that hangs, a
// person's click on the page's own field settles no key where the Tab was not
// seen at rest once its call was answered, no answer came, a later call crossed
// it, or a later Tab of the model's was sent; it does where the Tab was at rest,
// or the page has a new document since that answer, never for a frame's new one
// or with no answer. On the probe, on each Node.
//
// Mutations, each red: take a call's end for the Tab at rest; look for a crossed
// Tab, or a later one; forget it at no new document, at a frame's, or at one with
// no answer before.
func TestATabTheModelSentIsOwedForAsAPersonsIs(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Found map[string]map[string]beside `json:"found"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		near, held := beside{"safe", 0, 0, 0, "sensitive"}, beside{"waits", 0, 1, 0, "sensitive"}
		for what, want := range map[string]beside{
			"model_rested": near, "model_unanswered": held, "model_moving": held, "model_crossed": held,
			"model_again": held, "model_left": near, "model_left_unanswered": held, "model_frame_left": held,
		} {
			if silent := got.Found[what]["silent"]; silent != want {
				t.Errorf("%s: beside a frame that hangs the guard found %+v, want %+v", what, silent, want)
			}
		}
	})
}

// THE MODEL HAS THE ANSWER OF ITS TAB ONCE THE GUARD LOOKED: its next call may
// follow at once and move the focus first, so the answer waits, a failed one too,
// but never past PAUSE_MS on a page that says nothing, and no longer than a page
// that closed takes to say so. The answer of any other call, of a Tab that may be
// sent yet, or a count that says no call was answered, waits for nothing. On the
// probe's clock, on each Node.
//
// Mutations, each red: wait for no look; wait for as long as it takes; wait for
// none of a failed Tab's; wait after every call.
func TestTheModelHasTheAnswerOfItsTabOnceTheGuardLooked(t *testing.T) {
	t.Parallel()
	urls := []string{"http://a/", "http://b/"}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		asked := 0
		for _, step := range []struct {
			what, says, key string
			failed          bool
			after           string
		}{
			{"a Tab, the page saying nothing", "never", "Tab", false, "waits"},
			{"a Tab that failed", "never", "Tab", true, "waits"},
			{"a Tab that may be sent yet", "never", "Shift+Tab", true, ""},
			{"a letter", "never", "a", false, ""},
			{"a Tab, the page saying what it shows", "its_document", "Tab", false, "done"},
			{"a Tab, the page closed", "its_end", "Tab", false, "done"},
		} {
			controlDo(t, p, "tabs", jobA, urls, 0, 0, step.says)
			controlDo(t, p, "gate", jobA, boundary, "browser_press_key", map[string]any{"key": step.key})
			if got := controlDo(t, p, "flown", jobA, 1); got.After != "" {
				t.Errorf("%s: a call that began left %q, want nothing to wait for", step.what, got.After)
			}
			got := controlDo(t, p, "flown", jobA, 0, asked, step.failed)
			asked++
			if got.After != step.after {
				t.Errorf("%s: its answer %q, want %q", step.what, got.After, step.after)
			}
			if step.after != "waits" {
				continue
			}
			if got := controlDo(t, p, "advance", 99); got.After != "waits" {
				t.Errorf("%s: 99 ms on, its answer %q, want it to wait", step.what, got.After)
			}
			if got := controlDo(t, p, "advance", 1); got.After != "done" {
				t.Errorf("%s: 100 ms on, its answer %q, want it to wait no longer", step.what, got.After)
			}
		}
	})
}

// A PERSON'S TAB IS OWED FOR NO LONGER ONCE THEY LEFT THE PAGE: beside a frame
// that hangs in the next document too, their click on its own field lets keys go
// on, in the same hold and past its end; where the page did not say in time what
// it showed, it was left all the same and the Tab is owed for. On the probe, on
// each Node.
//
// Mutations, each red: read nothing before the page is left; read the document
// again at the hold's end; wait for as long as the page takes.
func TestAPersonsTabIsOwedForNoLongerOnceTheyLeftThePage(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Found map[string]map[string]beside `json:"found"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		near, held := beside{"safe", 0, 0, 0, "sensitive"}, beside{"waits", 0, 1, 0, "sensitive"}
		for what, want := range map[string]beside{
			"person_left": near, "person_left_ended": near, "person_left_unread": held,
		} {
			if silent := got.Found[what]["silent"]; silent != want {
				t.Errorf("%s: beside a frame that hangs the guard found %+v, want %+v", what, silent, want)
			}
		}
	})
}

// A CHECK WHOSE ANSWER NOBODY WAITS FOR STOPS: one that waited for a frame as
// its hold ended, or past its bound, brings no page to the front once the frame
// answers, where one still waited for does. On the probe, on each Node.
//
// Mutations, each red: stop none at a hold's end; none past its bound.
func TestACheckWhoseAnswerNobodyWaitsForStops(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Stopped map[string]int `json:"stopped"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		if want := map[string]int{"waited": 1, "ended": 0, "left": 0}; !maps.Equal(got.Stopped, want) {
			t.Errorf("the checks brought the page to the front %v times, want %v", got.Stopped, want)
		}
	})
}

// WHERE NO DOCUMENT HAS THE FOCUS THE PAGE IS GIVEN IT, ELSE WHAT THEY NAME IS
// JUDGED: brought to the front and none having it still, the page's window takes
// it, once, and the page itself is the finding, whatever a frame names. Where it
// does not, a password field a frame names is, and beside a text field of a
// frame's the page itself, which hears the key. On the probe, on each Node.
//
// Mutations, each red: give the page no focus; judge the page alone; take a
// frame's text field for the focus.
func TestWhereNoDocumentHasTheFocusWhatTheyNameIsJudged(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Nobody map[string]passed `json:"nobody"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		if p := got.Nobody["password"]; p.Class != "sensitive" {
			t.Errorf("beside a frame naming its password field, none with the focus, the guard found %+v, want that field", p)
		}
		for what, name := range map[string]string{"naming its text field, none with the focus": "text",
			"naming its password field, the page having taken the focus": "taken"} {
			if p := got.Nobody[name]; p.Class != "safe" || !docID.MatchString(p.Field) {
				t.Errorf("beside a frame %s, the guard found %+v, want the page's document", what, p)
			}
		}
		for name, p := range got.Nobody {
			if want := []string{"front", "page"}; !slices.Equal(p.Gave, want) {
				t.Errorf("%s: the page was given the focus by %q, want %q", name, p.Gave, want)
			}
		}
	})
}

// A KEY ASKS ONLY WHERE THE FOCUS MAY HAVE GONE: after a hold's end every frame
// is asked, and then, for each next key, the page alone while its own field has
// the focus; every frame once more as nothing has it, and then the page alone
// again; the page and the frame its focus is in; and, once that frame says it
// has it no longer, or the page names nothing while a frame has it, every
// frame, and then those alone that said so. On the probe, on each Node.
//
// Mutations, each red: ask every frame each time; take what the last key went
// on as still so; judge a frame the page names without its word.
func TestAKeyAsksOnlyWhereTheFocusMayHaveGone(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var got struct {
			Keys []passed `json:"keys"`
		}
		probe.Do(map[string]any{"op": "focus_beside"}, &got)
		page, b := map[string]int{"page": 1}, map[string]int{"page": 1, "B": 1}
		all := func(page, a, b int) map[string]int { return map[string]int{"page": page, "A": a, "B": b} }
		want := []struct {
			what  string
			class string
			asked map[string]int
		}{
			{"the page's own field, after a hold's end", "safe", all(1, 1, 1)}, {"it again", "safe", page},
			{"nothing", "safe", all(2, 1, 1)}, {"nothing again", "safe", page}, {"frame B's field", "sensitive", b},
			{"frame A's, the page naming B", "sensitive", all(2, 1, 2)},
			{"frame B's, the page naming nothing", "sensitive", all(2, 1, 1)}, {"it again", "sensitive", b},
			{"frame A's, the page naming nothing", "sensitive", all(2, 1, 2)},
		}
		if len(got.Keys) != len(want) {
			t.Fatalf("the guard was asked %d times, want %d", len(got.Keys), len(want))
		}
		for i, w := range want {
			if c := got.Keys[i]; c.Class != w.class || !maps.Equal(c.Asked, w.asked) {
				t.Errorf("check %d, the focus on %s, asked %v and found %s, want %v and %s", i+1, w.what, c.Asked, c.Class, w.asked, w.class)
			}
		}
	})
}

// A PAGE BESIDE A FRAME THAT HANGS STILL TAKES TYPING: with another site's
// frame held, text, a named key, a chord and Tabs, a date's segments and its
// picker's indicator among their stops, reach the page's own fields at once,
// after one click on the page; with a Tab gone into the frame, text is refused
// no_answer once control.event_ms passed, and past a click back into a field
// too, since the frame would take the focus as it goes on; and once it went on
// and the Tab came there, a click on the page's field and text are typed. On
// each pin, on the probe's clock.
//
// Mutations, each red: ask every frame each time; let a Tab owe no answer; read
// no focus on an indicator the browser draws.
func TestAPageBesideAFrameThatHangsStillTakesTyping(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		frame := g.page.Other() + "hung-frame"
		g.page.Serve("/hung", `<!doctype html><title>Hung</title><style>body{margin:0}</style>
<input id=first style="position:absolute;left:0;top:0;width:200px;height:40px">
<input id=second style="position:absolute;left:0;top:50px;width:200px;height:40px">
<input id=date type=date style="position:absolute;left:0;top:100px;width:200px;height:40px">
<iframe src="`+frame+`" style="position:absolute;left:0;top:150px"></iframe>
<script>for (const f of [first, second]) f.addEventListener('input', () => fetch('/beacon/' + f.id + '-' + f.value))</script>`)
		g.page.Serve("/hung-frame", `<!doctype html><input id=p type=password><script>
p.addEventListener('input', () => fetch('/beacon/leaked'))
p.addEventListener('focus', () => fetch('/beacon/tab-came'))
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
})
fetch('/beacon/hung-ready')
</script>`)
		g.open(t, "hung")
		awaitBeacon(t, g.page, "hung-ready")
		c := g.panel(t)
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		g.page.Release("stop")
		g.page.Arrived("frame")

		ok(t, "a click into the page's field, text, a key, a chord, text, a Tab and text", c.apply(t, f, clickAt(100, 20),
			typed("a"), pressed(browser.KeyArrowLeft), pressed(browser.KeyEnd, browser.ModifierControl), typed("b"),
			pressed(browser.KeyTab), typed("c")), 7)
		awaitBeacon(t, g.page, "first-ab")
		awaitBeacon(t, g.page, "second-c")

		tab := pressed(browser.KeyTab)
		ok(t, "Tabs to the date's indicator, and one back", c.apply(t, f, tab, tab, tab, tab,
			pressed(browser.KeyTab, browser.ModifierShift)), 5)
		ok(t, "Tabs past the indicator into the frame", c.apply(t, f, tab, tab), 2)
		g.unanswered(t, c, f, "text with a Tab in the frame that hangs", frame, typed("d"))
		g.unanswered(t, c, f, "text past a click back into a field", frame, clickAt(100, 20), typed("d"))
		g.page.Release("frame")
		awaitBeacon(t, g.page, "tab-came")
		ok(t, "a click into the page's field once the frame went on", c.apply(t, f, clickAt(100, 70)), 1)
		ok(t, "text after it", c.apply(t, f, typed("e")), 1)
		awaitBeacon(t, g.page, "second-ce")
		if slices.Contains(g.page.Beacons(0), "leaked") {
			t.Error("text reached the password field of a frame that hung")
		}
	})
}

// A FRAME THAT FREEZES ONCE IT HAS THE FOCUS IS REFUSED, NEVER ASKED ABOUT: the
// page names it, a person's word let their text into the page, and text is
// refused no_answer, naming no field a word could let it into; and once
// the frame goes on, by the password field it holds. On each pin, on the
// probe's clock.
//
// Mutation: refuse a check that outlasts control.event_ms unknown_field.
func TestAFrameThatFreezesOnceItHasTheFocusIsRefusedNeverAskedAbout(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		frame := g.page.Other() + "freezing-frame"
		g.page.Serve("/freezing", `<!doctype html><title>Freezing</title><iframe src="`+frame+`"></iframe><script>
const see = setInterval(() => {
	if (document.activeElement.localName !== 'iframe') return
	clearInterval(see)
	fetch('/beacon/frame-named')
}, 10)
</script>`)
		g.page.Serve("/freezing-frame", `<!doctype html><input id=f type=password><script>
f.addEventListener('focus', () => fetch('/held/focused').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
}))
f.addEventListener('input', () => fetch('/beacon/leaked'))
fetch('/beacon/freezing-ready')
</script>`)
		g.open(t, "freezing")
		awaitBeacon(t, g.page, "freezing-ready")
		c := g.panel(t)
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		id := askedFor(t, "text on the page", c.apply(t, f, typed("x")), 0, docID)
		ok(t, "the person's word on it, text and a Tab", c.apply(t, f, word(id), typed("x"), pressed(browser.KeyTab)), 3)
		g.page.Arrived("focused")
		g.page.Release("focused")
		g.page.Arrived("frame")
		awaitBeacon(t, g.page, "frame-named")

		o := g.unanswered(t, c, f, "text while the frame with the focus is frozen", frame, typed("go"))
		if o.Field != "" {
			t.Errorf("text while the frame with the focus is frozen named field %q, want none", o.Field)
		}
		g.page.Release("frame")
		refusedAt(t, "text once the frame goes on", c.apply(t, f, typed("go")), 0, browser.RefusedSensitiveField)
		if slices.Contains(g.page.Beacons(0), "leaked") {
			t.Error("text reached the password field of a frame that froze")
		}
	})
}

// TYPING WORKS AFTER A CLICK INTO A LIVE FRAME BESIDE ONE THAT HANGS: as a hold
// begins, another site's frame held, text is refused no_answer; after a click
// into a field of a second frame, in a process of its own, or of a frame inside
// it, the text sent with it goes there, and in its password field is refused
// sensitive_field. On each pin, on the probe's clock.
//
// Mutations, each red: settle a hold's start at no press in a frame; only where
// its own document has the focus.
func TestTypingWorksAfterAClickIntoALiveFrameBesideOneThatHangs(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		frame := g.page.Other() + "live-hung"
		g.page.Serve("/live", `<!doctype html><title>Live</title><style>body{margin:0}iframe{position:absolute;left:0;border:0}</style>
<iframe src="`+frame+`" style="top:0" width=300 height=100></iframe>
<iframe src="`+g.page.Other()+`live-frame" style="top:100px" width=300 height=200 sandbox=allow-scripts></iframe>`)
		g.page.Serve("/live-hung", `<!doctype html><input id=p type=password><script>
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
})
</script>`)
		const field = `<!doctype html><style>body{margin:0}input,iframe{position:absolute;left:0;width:200px;height:40px;border:0}</style>
<script>addEventListener('input', (e) => fetch('/beacon/' + e.target.id + '-' + e.target.value))</script>`
		g.page.Serve("/live-frame", field+`<input id=own style="top:0"><input id=secret type=password style="top:50px">
<iframe src="live-inner" style="top:100px"></iframe>`)
		g.page.Serve("/live-inner", field+`<input id=inner style="top:0"><script>fetch('/beacon/live-ready')</script>`)
		g.open(t, "live")
		awaitBeacon(t, g.page, "live-ready")
		c := g.panel(t)
		g.page.Release("stop")
		g.page.Arrived("frame")
		for _, into := range []struct {
			what string
			y    float64
			hear string
		}{
			{"the live frame's field", 120, "own-x"},
			{"a field of the frame inside it", 220, "inner-x"},
			{"the live frame's password field", 170, ""},
		} {
			c.take(t, 30_000)
			f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
			g.unanswered(t, c, f, "text before a click into "+into.what, frame, typed("w"))
			o := c.apply(t, f, clickAt(100, into.y), typed("x"))
			if into.hear == "" {
				refusedAt(t, "text with a click into "+into.what, o, 1, browser.RefusedSensitiveField)
			} else {
				ok(t, "a click into "+into.what+" and text", o, 2)
				awaitBeacon(t, g.page, into.hear)
			}
			c.relay.Send(released)
			c.asked(t, "the hold handed back", func(s browser.State) bool { return s.Hold == nil })
		}
		if slices.ContainsFunc(g.page.Beacons(0), func(b string) bool { return strings.HasPrefix(b, "secret-") }) {
			t.Error("text reached the password field")
		}
	})
}

// A TAB THE MODEL SENT INTO A FRAME THAT HANGS HOLDS A PERSON'S TEXT UP: once
// they took over and clicked into the page's own field, or into another frame's,
// text is refused no_answer until the frame goes on, and once the Tab came there
// it goes where they click; a Tab that stayed on the page holds nothing up. On
// each pin, on the probe's clock.
//
// Mutations, each red: tell the guard no Tab of the model's; take its call's end
// for the Tab at rest.
func TestATabTheModelSentIntoAFrameThatHangsHoldsAPersonsTextUp(t *testing.T) {
	const field = `<!doctype html><style>body{margin:0}input,iframe{position:absolute;left:0;width:200px;height:40px;border:0}</style>
<script>addEventListener('input', (e) => fetch('/beacon/' + e.target.id + '-' + e.target.value))</script>`
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, into := range []struct {
			what, id, key string
			y             float64
			holds         bool
		}{
			{"the page's field past a Tab into the frame", "own", "Tab", 70, true},
			{"a live frame's field past a Tab into the frame", "live", "Tab", 220, true},
			{"a live frame's field past a Tab on the page", "live", "Shift+Tab", 220, false},
		} {
			g := guardOn(t, env)
			hung := g.page.Other() + "sent-hung"
			g.page.Serve("/sent", field+`<input id=first style="top:0"><input id=own style="top:50px">
<iframe src="`+hung+`" style="top:100px"></iframe>
<iframe src="`+g.page.Other()+`sent-live" style="top:200px" sandbox=allow-scripts></iframe>`)
			g.page.Serve("/sent-live", field+`<input id=live style="top:0"><script>fetch('/beacon/live-ready')</script>`)
			g.page.Serve("/sent-hung", field+`<input id=hung style="top:0"><script>
hung.addEventListener('focus', () => fetch('/beacon/tab-came'))
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/frame', false)
	wait.send()
})
</script>`)
			g.open(t, "sent")
			awaitBeacon(t, g.page, "live-ready")
			acted(t, g.model.Call("browser_click", map[string]any{"target": "#own"}), "the model's click into the page's field")
			g.page.Release("stop")
			g.page.Arrived("frame")
			g.model.Call("browser_press_key", map[string]any{"key": into.key})

			c := g.panel(t)
			c.take(t, 30_000)
			f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
			click := clickAt(100, into.y)
			if into.holds {
				g.unanswered(t, c, f, "text with a click into "+into.what, hung, click, typed("x"))
				g.page.Release("frame")
				awaitBeacon(t, g.page, "tab-came")
			}
			ok(t, "text with a click into "+into.what, c.apply(t, f, click, typed("x")), 2)
			awaitBeacon(t, g.page, into.id+"-x")
			if slices.ContainsFunc(g.page.Beacons(0), func(b string) bool { return strings.HasPrefix(b, "hung-") }) {
				t.Errorf("text with a click into %s reached the frame that hung", into.what)
			}
			g.page.Release("frame")
		}
	})
}

// THE PAGE HEARS THE TEXT A PERSON'S WORD LETS INTO IT: Tabs through the page
// and a frame of another site and past their end leave no document with the
// focus; text is then refused unknown_field naming the page's document, and once
// the person's word is on that, the page hears the text, each time round. On
// each pin, on the probe's clock.
//
// Mutation: give the page no focus.
func TestThePageHearsTheTextAPersonsWordLetsIntoIt(t *testing.T) {
	const rounds = 8
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		g.page.Serve("/round", `<!doctype html><title>Round</title><style>body{margin:0}</style>
<input id=a style="position:absolute;left:0;top:0;width:100px;height:40px">
<iframe src="`+g.page.Other()+`round-frame" style="position:absolute;left:0;top:60px;width:300px;height:80px;border:0"></iframe>
<script>addEventListener('keydown', (e) => e.key === 'x' && fetch('/beacon/page-heard'))</script>`)
		g.page.Serve("/round-frame", `<!doctype html><input id=f><script>
addEventListener('keydown', (e) => e.key === 'x' && fetch('/beacon/frame-heard'))
fetch('/beacon/round-ready')
</script>`)
		g.open(t, "round")
		awaitBeacon(t, g.page, "round-ready")
		c := g.panel(t)
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		tab := pressed(browser.KeyTab)
		said := len(g.page.Beacons(1))
		for i := range rounds {
			ok(t, "a click into the page's field and Tabs", c.apply(t, f, clickAt(50, 20), tab, tab, tab, tab, tab), 6)
			if i == 0 {
				id := askedFor(t, "text past the page's end", c.apply(t, f, typed("x")), 0, docID)
				ok(t, "the person's word on the page", c.apply(t, f, word(id)), 1)
			}
			ok(t, "text the person let into the page", c.apply(t, f, typed("x")), 1)
			if heard := g.page.Beacons(said + i + 1)[said+i]; heard != "page-heard" {
				t.Fatalf("round %d: the text the person let into the page was %s", i+1, heard)
			}
		}
	})
}

// A KEY IS JUDGED WHERE THE BROWSER HAS THE FOCUS, WHATEVER THE PAGE SAYS: once
// a Tab ran off the page's end the page says that nothing is focused and that
// it does not have the focus, and stays so. With the model's second Tab in its
// frame's password field, sent before the page went on or after, or on a button
// of the frame whose script moves the focus into that field as its window gets
// it back, a person's text is refused sensitive_field, and the frame hears none;
// with no second Tab, text goes into the page and not the frame the Tab left. On
// each pin, on the probe's clock.
//
// Mutations, each red: ask no frame whether it has the focus; judge by what was
// said before the page came to the front.
func TestAKeyIsJudgedWhereTheBrowserHasTheFocusWhateverThePageSays(t *testing.T) {
	const field = `<input id=p type=password tabindex=0 style="position:absolute;left:0;top:0;width:100px;height:40px">`
	const mover = `<button id=a style="position:absolute;left:0;top:50px;width:100px;height:40px">a</button>
<input id=p type=password tabindex=-1 style="position:absolute;left:0;top:0;width:100px;height:40px">
<script>a.addEventListener('focus', () => addEventListener('focus', (e) => e.target === window && p.focus()))</script>`
	for _, way := range []struct {
		what, fields, lands string
		before, after       int
	}{
		{"two Tabs before the page went on", field, "frame-focus-p", 2, 0},
		{"a second Tab once the page went on", field, "frame-focus-p", 1, 1},
		{"two Tabs, into a frame that moves its focus", mover, "frame-focus-a", 2, 0},
		{"one Tab", field, "", 1, 0},
	} {
		t.Run(way.what, func(t *testing.T) {
			boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
				g := guardOn(t, env)
				g.page.Serve("/lost", `<!doctype html><title>Lost</title><style>body{margin:0}</style>
<iframe src="`+g.page.Other()+`lost-frame" style="position:absolute;left:0;top:0;width:300px;height:100px;border:0"></iframe>
<script>
let was = ''
setInterval(() => {
	const now = document.activeElement.localName + '-' + document.hasFocus()
	if (now !== was) fetch('/beacon/page-' + now)
	was = now
}, 10)
addEventListener('keydown', (e) => fetch('/beacon/page-heard-' + e.key))
fetch('/held/stop').then(() => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/page', false)
	wait.send()
})
</script>`)
				g.page.Serve("/lost-frame", `<!doctype html><style>body{margin:0}</style>`+way.fields+`
<button id=b style="position:absolute;left:150px;top:0;width:100px;height:40px">b</button>
<script>
for (const e of document.querySelectorAll('[id]')) e.addEventListener('focus', () => fetch('/beacon/frame-focus-' + e.id))
addEventListener('keydown', (e) => fetch('/beacon/frame-heard-' + e.key))
fetch('/beacon/lost-ready')
</script>`)
				g.open(t, "lost")
				awaitBeacon(t, g.page, "lost-ready")
				c := g.panel(t)
				c.take(t, 30_000)
				f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
				ok(t, "a click on the frame's button", c.apply(t, f, clickAt(200, 20)), 1)
				awaitBeacon(t, g.page, "frame-focus-b")
				awaitBeacon(t, g.page, "page-iframe-true")
				c.relay.Send(released)
				c.asked(t, "the hold handed back", func(s browser.State) bool { return s.Hold == nil })

				tab := func(n int) {
					g.probe.Do(map[string]any{"op": "tab_keys", "n": n, "settled": c.epoch}, &struct{}{})
				}
				g.page.Release("stop")
				g.page.Arrived("page")
				tab(way.before)
				g.page.Release("page")
				awaitBeacon(t, g.page, "page-body-false")
				tab(way.after)
				if way.lands != "" {
					awaitBeacon(t, g.page, way.lands)
				}

				c.take(t, 30_000)
				f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
				if o := c.apply(t, f, typed("x")); way.lands != "" {
					refusedAt(t, "text with the focus in the frame", o, 0, browser.RefusedSensitiveField)
				} else {
					id := askedFor(t, "text with the focus gone from the frame", o, 0, docID)
					ok(t, "the person's word on the page, and text", c.apply(t, f, word(id), typed("x")), 2)
					awaitBeacon(t, g.page, "page-heard-x")
				}
				if slices.Contains(g.page.Beacons(0), "frame-heard-x") {
					t.Error("the frame heard the person's text")
				}
			})
		})
	}
}

// AN ELEMENT A PAGE NAMES IS JUDGED ONLY WHERE IT IS FOCUSED ITSELF: of two Tabs
// the model sent at once the first leaves a frame of another site for the page's
// last button, and the second, which that frame took too, ends in a password
// field of a frame of the page's own site inside it. The page names its button
// still, and says that it has the focus. A person's text is refused
// sensitive_field, the hold's first, which every frame is asked before, and the
// next, before which the page is asked alone where its word is enough; no
// document hears either. On each pin, on the probe's clock.
//
// Mutation, red: take the element a document names as focused, unasked.
func TestAnElementThePageNamesIsJudgedOnlyWhereItIsFocused(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		g := guardOn(t, env)
		const heard = `<!doctype html><style>body{margin:0} body>*{position:absolute;top:0;height:40px;border:0}</style>
<script>addEventListener('keydown', (e) => fetch('/beacon/heard-' + e.key))</script>`
		g.page.Serve("/named", heard+`<title>Named</title>
<button id=first style="left:0;width:60px">first</button>
<iframe src="`+g.page.Other()+`named-outer" style="left:100px;width:300px"></iframe>
<button id=last style="left:450px;width:60px">last</button>`)
		g.page.Serve("/named-outer", heard+`
<iframe src="`+g.page.URL()+`named-inner" style="left:0;width:150px"></iframe>
<input id=own type=password style="left:160px;width:100px">
<script>
own.addEventListener('focus', () => fetch('/beacon/outer-own'))
addEventListener('keydown', () => {
	const wait = new XMLHttpRequest()
	wait.open('GET', '/held/tab', false)
	wait.send()
})
</script>`)
		g.page.Serve("/named-inner", heard+`
<input id=p type=password style="left:0;width:80px"><button style="left:90px;width:40px">b</button>
<script>
p.addEventListener('focus', () => fetch('/beacon/inner-beside-' + top.document.activeElement.id + '-' + top.document.hasFocus()))
fetch('/beacon/named-ready')
</script>`)
		g.open(t, "named")
		awaitBeacon(t, g.page, "named-ready")
		c := g.panel(t)
		c.take(t, 30_000)
		f := c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		ok(t, "a click on the outer frame's own field", c.apply(t, f, clickAt(300, 20)), 1)
		awaitBeacon(t, g.page, "outer-own")
		c.relay.Send(released)
		c.asked(t, "the hold handed back", func(s browser.State) bool { return s.Hold == nil })

		g.probe.Do(map[string]any{"op": "tab_keys", "n": 2, "settled": c.epoch, "sent": true}, &struct{}{})
		g.page.Arrived("tab")
		g.page.Release("tab")
		awaitBeacon(t, g.page, "inner-beside-last-true")

		c.take(t, 30_000)
		f = c.latest(t, c.tab, func(browser.FrameMeta) bool { return true })
		for _, what := range []string{"the hold's first text", "the next"} {
			refusedAt(t, what+", with the focus in the inner frame", c.apply(t, f, typed("x")), 0, browser.RefusedSensitiveField)
		}
		if slices.Contains(g.page.Beacons(0), "heard-x") {
			t.Error("a document heard the person's text")
		}
	})
}

// THE GUARD IS TOLD WHAT MAY MOVE THE FOCUS: each Tab a person sends, down,
// pressed or under Shift; each press and release and whose process draws what it
// lands on, after a look at whether a Tab came to rest, one that offers a select,
// one held back and one let go among them; that a page a Tab was sent is left,
// before it goes back, forward or reloads; and each hold's end, then that the
// Tabs sent under it are over. No other key, a move or a wheel turn tells it. On
// the probe, on each Node.
//
// Mutations, each red: tell it of no Tab; of none under a modifier; of every
// key; of no press, none that offers, none held back; of a press as the page's
// wherever it lands; of no release, or none let go; of no page left, or as it
// goes; of no hold's end, or no Tab over; look at no Tab first.
func TestTheGuardIsToldWhatMayMoveTheFocus(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := inputOn(t, env, nil)
		p.do("view", map[string]any{"framed": true})
		y := 10.0
		mouse := func(button browser.MouseButton, action browser.MouseAction, x float64) browser.Event {
			return browser.Event{Kind: browser.EventMouse, Action: string(action), X: &x, Y: &y,
				Button: button, Frame: &browser.FrameRef{Boot: boot, Seq: 1}}
		}
		nav := func(action browser.NavAction) browser.Event {
			return browser.Event{Kind: browser.EventNav, Action: string(action)}
		}
		left, right := browser.ButtonLeft, browser.ButtonRight
		wheel, dx, dy := moveTo(50), 0.0, 10.0
		wheel.Kind, wheel.Action, wheel.DX, wheel.DY = browser.EventWheel, "", &dx, &dy
		var want []string
		for i, step := range []struct {
			what  string
			event browser.Event
			told  []string
		}{
			{"an arrow key", pressed(browser.KeyArrowDown), nil},
			{"a reload before any Tab", nav(browser.NavReload), []string{"reload"}},
			{"a Tab", pressed(browser.KeyTab), []string{"tab"}},
			{"a reload", nav(browser.NavReload), []string{"leaving", "reload"}},
			{"a way back", nav(browser.NavBack), []string{"leaving", "back"}},
			{"a way forward", nav(browser.NavForward), []string{"leaving", "forward"}},
			{"a Tab under Shift", pressed(browser.KeyTab, browser.ModifierShift), []string{"tab"}},
			{"a Tab held down", browser.Event{Kind: browser.EventKey, Action: string(browser.KeyDown), Key: browser.KeyTab}, []string{"tab"}},
			{"a press on the page", mouse(right, browser.MouseDown, 300), []string{"resting", "a press on the page"}},
			{"its release on a frame", mouse(right, browser.MouseUp, 50), []string{"resting", "a release on a frame"}},
			{"a click on a frame's border", mouse(right, browser.MouseClick, 150), []string{"resting", "a press"}},
			{"a click on a frame's select", mouse(left, browser.MouseClick, 50), []string{"resting", "a press on a frame"}},
			{"a press held back", mouse(left, browser.MouseDown, 450), []string{"resting"}},
			{"its release", mouse(left, browser.MouseUp, 300), []string{"resting", "a press on the page", "a release on the page"}},
			{"a press on a frame", mouse(right, browser.MouseDown, 50), []string{"resting", "a press on a frame"}},
			{"a move off it", moveTo(300), nil},
			{"all let go", browser.Event{Kind: browser.EventRelease}, []string{"a release on the page"}},
			{"a move", moveTo(50), nil},
			{"a wheel turn", wheel, nil},
		} {
			p.send(int64(i+1), step.event)
			p.applied(step.what, int64(i+1), 1)
			if want = append(want, step.told...); !slices.Equal(p.last.Told, want) {
				t.Fatalf("after %s the guard was told %q, want %q", step.what, p.last.Told, want)
			}
		}
		if p.do("held"); !slices.Equal(p.last.Told, append(want, "ended", "over")) {
			t.Errorf("after the hold's end the guard was told %q, want %q, its end and a look where its Tabs came to", p.last.Told, want)
		}
	})
}
