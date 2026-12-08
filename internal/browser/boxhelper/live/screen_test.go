package live_test

import (
	"bytes"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// any frame at all.
func anyFrame(browser.FrameMeta, []byte) bool { return true }

// cycle is n colours, red, green and blue in turn, then last.
func cycle(n int, last rgb) []string {
	var out []string
	for i := range n {
		out = append(out, []rgb{red, green, blue}[i%3].css())
	}
	return append(out, last.css())
}

// THE LAST PICTURE PAINTED ALWAYS REACHES THE RELAY: a watched page, still
// and so cast, paints forty colours as fast as it can and stops on a last,
// first as soon as it is cast and then once it has been still past a slot,
// two of the box's own title reads on, as a page at rest is clicked; each
// time a frame showing the last colour reaches relay.sock, since a change
// stops the screencast and opens the slot, and the captures after it are
// sent until two agree: a capture, or the first frame of a screencast that
// two captures agreeing mid-paint started. On each pin, each with its Node.
//
// Mutations, each red: read no screencast frame after a start's first as a
// change (the screencast stands, and the last colour is never sent); open no
// slot on a change (after the still stretch nothing captures).
func TestTheLastPicturePaintedAlwaysReachesTheRelay(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": paintPage})
		w := watch(t, env, boxhelpertest.Options{}, s.URL("/"))
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		w.nextFrame(t, "the opening capture", anyFrame)
		cast := false
		for _, paints := range []struct {
			name, when string
			still      bool
			last       rgb
		}{{"soon", "as soon as it is cast", false, magenta}, {"still", "once still past a slot", true, yellow}} {
			if !cast {
				w.nextFrame(t, "the still page cast", func(f browser.FrameMeta, _ []byte) bool {
					return f.Capture == browser.CaptureScreencast
				})
			}
			if paints.still {
				titled(t, w, "Still 0")
				titled(t, w, "Still 1")
			}
			paint(t, w.model, s, paints.name, cycle(40, paints.last)...)
			f, _ := w.nextFrame(t, "the last colour painted "+paints.when, func(_ browser.FrameMeta, frame []byte) bool {
				return shows(t, frame, paints.last)
			})
			cast = f.Capture == browser.CaptureScreencast
		}
	})
}

// titled has w's model title its one page and waits for the state carrying
// the title: a fence of one of the box's title reads, which it makes at its
// own pace (live.TitleMS), and which repaints nothing.
func titled(t *testing.T, w *watched, title string) {
	t.Helper()
	fn := "() => { document.title = " + string(mustJSON(t, title)) + "; return 1 }"
	acted(t, w.model.Call("browser_evaluate", map[string]any{"function": fn}), "titling the page")
	w.nextState(t, "the page titled "+title, func(st browser.State) bool {
		return len(st.Tabs) == 1 && st.Tabs[0].Title == title
	})
}

// framesOf is how many frames recs hold.
func framesOf(recs []boxhelpertest.Record) int {
	n := 0
	for _, rec := range recs {
		if rec.T == "frame" {
			n++
		}
	}
	return n
}

// A STILL PAGE GOES QUIET: watched, a still page's screen sends its opening
// capture, then, the next capture alike it, the screencast's first frame,
// and nothing more while nothing changes. The page takes four titles one
// after another, each read at the box's own title pace, and their states
// reach relay.sock with no frame among them; the first capture after a
// screencast is sent whatever it shows, so a quiet relay.sock is a quiet
// screen. On each pin, each with its Node, at the frame's own bound and at
// one that scales every capture.
//
// Mutations, each red: send a capture alike the one before; read the
// screencast's first frame as a change.
func TestAStillPageGoesQuiet(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		scaled := boxhelpertest.Options{Config: map[string]any{"frames": map[string]any{"max_width": 640, "max_height": 400}}}
		for _, bound := range []struct {
			name string
			o    boxhelpertest.Options
		}{{"own", boxhelpertest.Options{}}, {"scaled", scaled}} {
			t.Run(bound.name, func(t *testing.T) {
				s := newSite(t, map[string]string{"/": stillPage})
				w := watch(t, env, bound.o, s.URL("/"))
				w.relay.AckEach()
				w.relay.Watch(true, browser.WatchFPS)
				first, _ := w.nextFrame(t, "the opening capture", anyFrame)
				cast, _ := w.nextFrame(t, "the screencast's first frame", anyFrame)
				if first.Capture != browser.CaptureScreenshot || cast.Capture != browser.CaptureScreencast {
					t.Fatalf("the still page's first frames are a %s and a %s, want its opening capture and the "+
						"screencast's first frame", first.Capture, cast.Capture)
				}
				for i := range 4 {
					titled(t, w, "Quiet "+strconv.Itoa(i))
				}
				if n := framesOf(w.relay.Records()); n != 2 {
					t.Errorf("the still page's screen sent %d frames through four titles, want its two and no more", n)
				}
			})
		}
	})
}

// movingPage moves a block across it on every animation frame, so no two
// captures of it a slot apart are alike.
const movingPage = `<!doctype html><html><head><title>Moving</title><style>
html,body{margin:0;height:100%;overflow:hidden;background:rgb(240,240,240)}
#b{position:fixed;top:300px;left:0;width:200px;height:200px;background:rgb(20,20,230)}</style></head><body>
<div id=b></div><script>
const b = document.getElementById("b")
function move(t) { b.style.left = Math.round(t / 3 % 1080) + "px"; requestAnimationFrame(move) }
requestAnimationFrame(move)
</script></body></html>`

// A PAGE THAT KEEPS CHANGING IS SENT CAPTURES ALONE, A SLOT APART: watched,
// a page that moves on every animation frame is sent nothing but captures,
// each a slot or more after the one before by the box's own clock, eight
// after the opening one; no capture of it is alike the one before, so no
// screencast frame is sent. That no screencast starts is held on the probe's
// clock (TestAPageThatKeepsChangingIsNeverCastAndGetsOneCaptureASlot): one
// started here would be stopped by the page's next frame before its first
// was sent. On each pin, each with its Node.
//
// Mutations, each red: send the screencast's frames of the moving page, as
// the screen before this one did; take a capture at every frame_ack.
func TestAPageThatKeepsChangingIsSentCapturesAloneASlotApart(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": movingPage})
		w := watch(t, env, boxhelpertest.Options{}, s.URL("/"))
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		slot := int64(1000 / browser.WatchFPS)
		var last browser.FrameMeta
		for i := range 9 {
			f, _ := w.nextFrame(t, "a frame of the moving page", anyFrame)
			if f.Capture != browser.CaptureScreenshot {
				t.Fatalf("frame %d of the moving page is a %s, want every one a capture", f.Seq, f.Capture)
			}
			if i > 0 && f.AtMS-last.AtMS < slot {
				t.Errorf("frame %d was captured %d ms after the one before, under a slot, %d ms", f.Seq,
					f.AtMS-last.AtMS, slot)
			}
			last = f
		}
	})
}

// NO FRAME LEAVES THE BOX WHILE NOBODY WATCHES: a page repainted while the
// relay's watch is off is sent nothing of through two of the box's own title
// reads, past a slot, by which a screen still running would have sent a
// capture of it; and once the watch is on again the first frame showing the
// new colour is the capture that opens the screen, numbered one past the
// frame before it. On each pin, each with its Node.
//
// Mutation: ignore a watch of on false (the repaint is captured and sent
// while off).
func TestNoFrameLeavesTheBoxWhileNobodyWatches(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": paintPage})
		w := watch(t, env, boxhelpertest.Options{}, s.URL("/"))
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		paint(t, w.model, s, "green", green.css())
		w.nextFrame(t, "a frame of the green page", func(_ browser.FrameMeta, frame []byte) bool {
			return shows(t, frame, green)
		})
		w.relay.Watch(false, browser.WatchFPS)
		paint(t, w.model, s, "yellow", yellow.css())
		titled(t, w, "Unwatched 0")
		titled(t, w, "Unwatched 1")
		for _, rec := range w.relay.Records() {
			if rec.T == "frame" && shows(t, rec.Payload, yellow) {
				t.Fatalf("frame %d shows the page repainted while nobody watched, sent before the watch was on "+
					"again", frameOf(t, rec).Seq)
			}
		}
		w.relay.Watch(true, browser.WatchFPS)
		first, _ := w.nextFrame(t, "a frame of the yellow page", func(_ browser.FrameMeta, frame []byte) bool {
			return shows(t, frame, yellow)
		})
		if first.Capture != browser.CaptureScreenshot {
			t.Errorf("the first frame of the page repainted unwatched is a %s, want the capture that opens the screen",
				first.Capture)
		}
		var seqs []int64
		for _, rec := range w.relay.Records() {
			if rec.T == "frame" {
				seqs = append(seqs, frameOf(t, rec).Seq)
			}
		}
		for i := 1; i < len(seqs); i++ {
			if seqs[i] != seqs[i-1]+1 {
				t.Errorf("the frames sent are numbered %v: a frame was numbered and never reached the relay", seqs)
				break
			}
		}
	})
}

// THE SCREEN STOPS WHEN ITS RELAY GOES: after the relay's bye a repainted
// page is sent nothing through two of the box's own title reads, past a
// slot, by which a screen still running would have sent a capture of it;
// once its connection closes, a new relay's hello and watch start the screen
// again under the same boot, its first frame the opening capture of the new
// picture, numbered one past the last the old relay was sent. Newest alone:
// the stop is the live view's, which no Node or pin moves.
//
// Mutation: keep the screen running once the relay says bye and its
// connection closes (the repaint is captured and sent after the bye).
func TestTheScreenStopsWhenItsRelayGoes(t *testing.T) {
	s := newSite(t, map[string]string{"/": paintPage})
	w := watch(t, boxhelpertest.Newest(t), boxhelpertest.Options{}, s.URL("/"))
	w.relay.AckEach()
	w.relay.Watch(true, browser.WatchFPS)
	paint(t, w.model, s, "green", green.css())
	w.nextFrame(t, "a frame of the green page", func(_ browser.FrameMeta, frame []byte) bool {
		return shows(t, frame, green)
	})
	w.relay.Bye()
	paint(t, w.model, s, "yellow", yellow.css())
	titled(t, w, "Gone 0")
	titled(t, w, "Gone 1")
	w.relay.Hangup()
	var last int64
	for _, rec := range w.relay.Records() {
		if rec.T != "frame" {
			continue
		}
		f := frameOf(t, rec)
		if shows(t, rec.Payload, yellow) {
			t.Fatalf("frame %d shows the page repainted after the relay's bye, sent before a relay watched again", f.Seq)
		}
		last = max(last, f.Seq)
	}
	again := w.box.DialRelay(t)
	hello := again.Hello(helperOf(t, w.box), jobA)
	var said struct {
		Boot string `json:"boot"`
	}
	hello.Decode(t, &said)
	again.AckEach()
	again.Watch(true, browser.WatchFPS)
	rec := again.Next("frame", "the new relay's first frame", func(boxhelpertest.Record) bool { return true })
	f := frameOf(t, rec)
	if said.Boot != w.boot || f.Boot != w.boot || f.Seq != last+1 || f.Capture != browser.CaptureScreenshot ||
		!shows(t, rec.Payload, yellow) {
		t.Errorf("the new relay's hello named boot %s and its first frame is %+v, want boot %s, frame %d, the "+
			"opening capture of the yellow page", said.Boot, f, w.boot, last+1)
	}
}

// stillPage counts every resize it sees, which a case reads back.
const stillPage = `<!doctype html><html><head><title>Still</title><style>
html,body{margin:0;height:100%;overflow:hidden;background:rgb(20,20,230)}</style></head><body><script>
window.resizes = 0
addEventListener("resize", () => { window.resizes += 1 })
</script></body></html>`

// greenPage is a still page of its own colour.
const greenPage = `<!doctype html><html><head><title>Green</title><style>
html,body{margin:0;height:100%;overflow:hidden;background:rgb(20,200,20)}</style></head><body></body></html>`

// A NEW PAGE IS SHOWN THOUGH THE PAGE BEFORE IT CRASHED: a watched still page
// is cast and its tab then crashes, after which the floor pin never answers
// the stop of its screencast; the model opens a new tab, and that tab's
// opening capture reaches relay.sock all the same, since a capture waits
// only for its own page's stop. On each pin, each with its Node.
//
// Mutation: await one stop for every page (on the floor pin the new tab is
// shown nothing).
func TestANewPageIsShownThoughThePageBeforeItCrashed(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": stillPage, "/green": greenPage})
		w := watch(t, env, boxhelpertest.Options{}, s.URL("/"))
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		w.nextFrame(t, "the opening capture", anyFrame)
		w.nextFrame(t, "the still page cast", func(f browser.FrameMeta, _ []byte) bool {
			return f.Capture == browser.CaptureScreencast
		})
		w.model.Call("browser_navigate", map[string]any{"url": "chrome://crash"})
		w.nextState(t, "the cast tab crashed", func(st browser.State) bool {
			return len(st.Tabs) == 1 && st.Tabs[0].Crashed
		})
		acted(t, w.model.Call("browser_tabs", map[string]any{"action": "new", "url": s.URL("/green")}), "a new tab")
		st := w.nextState(t, "the new tab in front", func(st browser.State) bool { return frontOf(st) == s.URL("/green") })
		var tab string
		for _, each := range st.Tabs {
			if each.Front {
				tab = each.ID
			}
		}
		if f, _ := w.nextFrame(t, "the new tab's first frame", func(f browser.FrameMeta, _ []byte) bool {
			return f.Tab == tab
		}); f.Capture != browser.CaptureScreenshot {
			t.Errorf("the new tab's first frame is a %s, want its opening capture", f.Capture)
		}
		w.nextFrame(t, "the new tab's green page", func(f browser.FrameMeta, frame []byte) bool {
			return f.Tab == tab && shows(t, frame, green)
		})
	})
}

// jpegSizeOf is a frame's own width and height.
func jpegSizeOf(t *testing.T, frame []byte) (int, int) {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(frame))
	if err != nil {
		t.Fatalf("a frame is no JPEG: %v", err)
	}
	return cfg.Width, cfg.Height
}

// A FRAME'S HEADER IS WHAT THE PANEL MAPS CLICKS WITH: its width and height
// are its JPEG's own, fitted under a frame bound shortened here to 640 by
// 400, and its device size the page's, 1280 by 800, then 1000 by 700 once
// the model resizes it; a still page's capture carries the metadata the
// screencast frame after it does; and captures never resize the page. On
// each pin, each with its Node.
//
// Mutation: a frame's width from its device's (640 is no device's).
func TestAFramesHeaderIsWhatThePanelMapsClicksWith(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": stillPage})
		fitted := boxhelpertest.Options{Config: map[string]any{"frames": map[string]any{"max_width": 640, "max_height": 400}}}
		w := watch(t, env, fitted, s.URL("/"))
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		opening, frame := w.nextFrame(t, "the opening capture", anyFrame)
		if wd, ht := jpegSizeOf(t, frame); opening.Capture != browser.CaptureScreenshot || opening.Width != wd ||
			opening.Height != ht || wd != 640 || ht != 400 || opening.DeviceWidth != 1280 || opening.DeviceHeight != 800 ||
			opening.OffsetTop != 0 || opening.PageScale != 1 {
			t.Errorf("the opening capture is %+v of a %d by %d JPEG, want a 640 by 400 capture of a 1280 by 800 page",
				opening, wd, ht)
		}
		cast, frame := w.nextFrame(t, "a screencast frame", func(f browser.FrameMeta, _ []byte) bool {
			return f.Capture == browser.CaptureScreencast
		})
		if wd, ht := jpegSizeOf(t, frame); cast.Width != wd || cast.Height != ht || cast.DeviceWidth != opening.DeviceWidth ||
			cast.DeviceHeight != opening.DeviceHeight || cast.OffsetTop != opening.OffsetTop || cast.PageScale != opening.PageScale {
			t.Errorf("the still page's screencast frame is %+v of a %d by %d JPEG, and its capture %+v: want the "+
				"same page, each its own JPEG's size", cast, wd, ht, opening)
		}
		acted(t, w.model.Call("browser_resize", map[string]any{"width": 1000, "height": 700}), "the resize")
		resized, frame := w.nextFrame(t, "a frame of the resized page", func(f browser.FrameMeta, _ []byte) bool {
			return f.DeviceWidth == 1000
		})
		if wd, ht := jpegSizeOf(t, frame); resized.DeviceHeight != 700 || resized.Width != wd || resized.Height != ht {
			t.Errorf("the resized page's frame is %+v of a %d by %d JPEG, want a 1000 by 700 page", resized, wd, ht)
		}
		w.relay.Watch(false, browser.WatchFPS)
		w.relay.Watch(true, browser.WatchFPS)
		captured, _ := w.nextFrame(t, "the capture opening the screen again", func(f browser.FrameMeta, _ []byte) bool {
			return f.Capture == browser.CaptureScreenshot
		})
		if captured.DeviceWidth != 1000 || captured.DeviceHeight != 700 {
			t.Errorf("the resized page's capture is %+v, want a 1000 by 700 page", captured)
		}
		r := w.model.Call("browser_evaluate", map[string]any{"function": "() => String(window.resizes)"})
		if acted(t, r, "reading the page's resizes"); !strings.Contains(r.Text(), `"1"`) {
			t.Errorf("the page saw %q resizes, want the model's one: a capture resized it", r.Text())
		}
	})
}

// noisePage paints a canvas of noise on every animation frame, which no
// JPEG of the frame's size fits under its bound.
const noisePage = `<!doctype html><html><head><title>Noise</title><style>
html,body{margin:0;overflow:hidden}canvas{display:block}</style></head><body>
<canvas id=c width=1280 height=800></canvas><script>
const c = document.getElementById("c").getContext("2d")
const img = c.createImageData(1280, 800)
const words = new Uint32Array(img.data.buffer)
function noise() {
  for (let i = 0; i < words.length; i += 16384) crypto.getRandomValues(words.subarray(i, i + 16384))
  for (let i = 3; i < img.data.length; i += 4) img.data[i] = 255
  c.putImageData(img, 0, 0)
  requestAnimationFrame(noise)
}
noise()
</script></body></html>`

// A FRAME OVER ITS BOUND NEVER LEAVES THE BOX: on a page of noise, whose
// every frame passes the frame bound (shortened here to 128 KiB, a case of
// the bound), no frame past it reaches relay.sock; each is logged and
// replaced by one capture of the 1280 by 800 page at half the size and lower
// quality, which fits. Newest alone: the bound and the replacement are the
// supervisor's, which no pin moves.
//
// Mutation: send a frame whatever its size.
func TestAFrameOverItsBoundNeverLeavesTheBox(t *testing.T) {
	const bound = 128 << 10
	s := newSite(t, map[string]string{"/": noisePage})
	shortened := boxhelpertest.Options{Config: map[string]any{"frames": map[string]any{"max_bytes": bound}}}
	w := watch(t, boxhelpertest.Newest(t), shortened, s.URL("/"))
	w.relay.AckEach()
	w.relay.Watch(true, browser.WatchFPS)
	for range 6 {
		f, frame := w.nextFrame(t, "a frame of the noise", anyFrame)
		if len(frame) > bound || f.Capture != browser.CaptureScreenshot || f.Width != 640 || f.Height != 400 ||
			f.DeviceWidth != 1280 || f.DeviceHeight != 800 {
			t.Errorf("a frame of the noise is %+v, %d bytes: want a 640 by 400 capture of the 1280 by 800 page within "+
				"%d bytes", f, len(frame), bound)
		}
	}
	log, err := os.ReadFile(filepath.Join(w.box.Folder, "supervisor.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "frame_oversize") {
		t.Error("supervisor.log records no frame over its bound, and every frame of noise is")
	}
}

// stillNoisePage paints a 1000 by 700 canvas of noise once: at the frame's
// quality and its own size a capture of it passes 128 KiB, about 360 KiB on
// each pin, and at half the size and the oversize quality one takes about 31.
const stillNoisePage = `<!doctype html><html><head><title>Still noise</title><style>
html,body{margin:0;overflow:hidden}canvas{display:block}</style></head><body>
<canvas id=c width=1000 height=700></canvas><script>
const c = document.getElementById("c").getContext("2d")
const img = c.createImageData(1000, 700)
const words = new Uint32Array(img.data.buffer)
for (let i = 0; i < words.length; i += 16384) crypto.getRandomValues(words.subarray(i, i + 16384))
for (let i = 3; i < img.data.length; i += 4) img.data[i] = 255
c.putImageData(img, 0, 0)
</script></body></html>`

// A STILL PAGE PAST THE BYTE BOUND IS CAST AS IT WAS CAPTURED: a page of still
// noise, resized to 1000 by 700, within the frame's bound each way, under a
// byte bound shortened to 128 KiB, is captured at half its size and the
// oversize quality, 500 by 350, and the screencast that then stands watch
// sends its first frame at that size too, where one bounded by the frame's
// bound halved would fit the page into 571 by 400. On each pin, each with
// its Node.
//
// Mutation: bound the screencast by the frame's bound at the oversize scale.
func TestAStillPagePastTheByteBoundIsCastAsItWasCaptured(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/": stillNoisePage})
		shortened := boxhelpertest.Options{Config: map[string]any{"frames": map[string]any{"max_bytes": 128 << 10}}}
		w := watch(t, env, shortened, s.URL("/"))
		acted(t, w.model.Call("browser_resize", map[string]any{"width": 1000, "height": 700}), "the resize")
		w.relay.AckEach()
		w.relay.Watch(true, browser.WatchFPS)
		captured, _ := w.nextFrame(t, "the opening capture", anyFrame)
		cast, frame := w.nextFrame(t, "the screencast's first frame", func(f browser.FrameMeta, _ []byte) bool {
			return f.Capture == browser.CaptureScreencast
		})
		if wd, ht := jpegSizeOf(t, frame); captured.Capture != browser.CaptureScreenshot || captured.Width != 500 ||
			captured.Height != 350 || cast.Width != 500 || cast.Height != 350 || wd != 500 || ht != 350 {
			t.Errorf("the still page past the bound was captured as %+v and cast as %+v of a %d by %d JPEG, want both "+
				"500 by 350", captured, cast, wd, ht)
		}
	})
}
