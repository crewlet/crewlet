package live_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image/color"
	"maps"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/live"
)

// screenEvent is one thing the probe's screen did, in the probe's own words
// for it: metrics, captured (with params), started (with params), stopped,
// stop_answered, chromium_ack (with session_id) or called, each with the tab
// of the page whose session was told; forwarded (with the frame's header, its
// batch's tag among it, and its bytes' sha256); or logged.
type screenEvent struct {
	Kind         string            `json:"kind"`
	At           int64             `json:"at"`
	Tab          string            `json:"tab"`
	Params       map[string]any    `json:"params"`
	SessionID    string            `json:"session_id"`
	Seq          int64             `json:"seq"`
	Capture      string            `json:"capture"`
	AtMS         int64             `json:"at_ms"`
	DeviceWidth  int               `json:"device_width"`
	DeviceHeight int               `json:"device_height"`
	PageScale    float64           `json:"page_scale"`
	Batch        *browser.BatchTag `json:"batch"`
	SHA256       string            `json:"sha256"`
	Log          string            `json:"log"`
}

// screenAnswer is the probe's answer about its screen: everything it did so
// far, the probe's clock, and the rejections nobody handled.
type screenAnswer struct {
	Screen    []screenEvent `json:"screen"`
	Unhandled int           `json:"unhandled"`
	Now       int64         `json:"now"`
}

// of is every event of kind, in order.
func (a screenAnswer) of(kind string) []screenEvent {
	var out []screenEvent
	for _, e := range a.Screen {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// acked is whether the screen acknowledged the frame of session id to
// Chromium.
func (a screenAnswer) acked(id string) bool {
	for _, e := range a.of("chromium_ack") {
		if e.SessionID == id {
			return true
		}
	}
	return false
}

// besideACast is the first capture the screen took of a page, or the layout
// metrics it read for one, while that page's screencast ran: from its start
// until its session answered its stop. A capture makes only its own page
// draw, so another page's screencast is none of its business.
func (a screenAnswer) besideACast() (screenEvent, bool) {
	casting := map[string]bool{}
	for _, e := range a.Screen {
		switch e.Kind {
		case "started":
			casting[e.Tab] = true
		case "stop_answered":
			casting[e.Tab] = false
		case "metrics", "captured":
			if casting[e.Tab] {
				return e, true
			}
		}
	}
	return screenEvent{}, false
}

// capturedOf is how many captures the screen took of page tab.
func (a screenAnswer) capturedOf(tab string) int {
	n := 0
	for _, e := range a.of("captured") {
		if e.Tab == tab {
			n++
		}
	}
	return n
}

// screenProbe drives the probe's screen: a probe in box, its last answer,
// and the picture its page shows while nothing changes.
type screenProbe struct {
	t     *testing.T
	probe *boxhelpertest.Probe
	last  screenAnswer
	still string
}

// screenOn starts the probe's screen at fps: its page, t1, in view and
// watched, 1280 by 800, each capture answered with the still picture until
// a case says otherwise. Whatever the case does, no capture of a page may
// run beside that page's screencast, which its end checks.
func screenOn(t *testing.T, env boxhelpertest.Env, fps int) *screenProbe {
	t.Helper()
	return screenOf(t, env, fps, 1280, 800)
}

// screenOf is screenOn over a page whose viewport is width by height.
func screenOf(t *testing.T, env boxhelpertest.Env, fps, width, height int) *screenProbe {
	t.Helper()
	box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
	p := &screenProbe{t: t, probe: box.Probe(t), still: b64(solid(t, 64, 40, color.RGBA{R: 40, G: 90, B: 200, A: 255}))}
	t.Cleanup(func() {
		if e, beside := p.last.besideACast(); beside {
			t.Errorf("the screen took a capture of %s (%s at %d) while its screencast ran", e.Tab, e.Kind, e.At)
		}
	})
	p.do(map[string]any{"op": "screen", "fps": fps, "shot_b64": p.still,
		"viewport": map[string]any{"width": width, "height": height}})
	return p
}

// pictures is n pictures, each of its own colour, base64, as a changing
// page's captures show it: small JPEGs, since only their bytes are compared.
func pictures(t *testing.T, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range out {
		out[i] = b64(solid(t, 64, 40, color.RGBA{R: uint8(60 + 15*i), G: 160, B: 40, A: 255}))
	}
	return out
}

// sum is a base64 JPEG's sha256, as the probe names a frame it was handed.
func sum(t *testing.T, jpeg string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(jpeg)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func (p *screenProbe) do(command map[string]any) screenAnswer {
	p.t.Helper()
	var a screenAnswer
	p.probe.Do(command, &a)
	p.last = a
	return a
}

// cdpFrame has the session send the screen a screencast frame of session
// id, as a page that changed while it is cast does.
func (p *screenProbe) cdpFrame(id string) screenAnswer {
	p.t.Helper()
	return p.cdpFrameOf(id, b64(solid(p.t, 64, 40, color.RGBA{R: 200, G: 60, B: 40, A: 255})), 1)
}

// cdpFrameOf has the session send a screencast frame of session id showing
// jpeg, base64, of the 1280 by 800 page at scale, drawn now.
func (p *screenProbe) cdpFrameOf(id, jpeg string, scale float64) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "cdp_frame", "jpeg_b64": jpeg, "session_id": id,
		"metadata": map[string]any{"deviceWidth": 1280, "deviceHeight": 800, "offsetTop": 0, "pageScaleFactor": scale}})
}

// drawn has the session send the screen a screencast frame of session id
// showing the page changed, drawn at at on the probe's clock.
func (p *screenProbe) drawn(id string, at int64) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "cdp_frame", "session_id": id,
		"jpeg_b64": b64(solid(p.t, 64, 40, color.RGBA{R: 200, G: 60, B: 40, A: 255})),
		"metadata": map[string]any{"deviceWidth": 1280, "deviceHeight": 800, "offsetTop": 0, "pageScaleFactor": 1,
			"timestamp": float64(at) / 1000}})
}

// shots has the session answer its next captures with jpegs, base64, in
// turn, the last of them every later one.
func (p *screenProbe) shots(jpegs ...string) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "cdp_shots", "shots_b64": jpegs})
}

func (p *screenProbe) ack(seq int64) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "frame_ack", "seq": seq})
}

func (p *screenProbe) advance(ms int) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "advance", "ms": ms})
}

// batched tells the screen batch seq of epoch drew, handed over at
// dispatched and applied at applied, on the probe's clock.
func (p *screenProbe) batched(epoch, seq, dispatched, applied int64) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "batched", "epoch": epoch, "seq": seq, "dispatched_ms": dispatched,
		"applied_ms": applied})
}

// holdCaptures holds the session's answer to each capture, or with on false
// lets every one held go.
func (p *screenProbe) holdCaptures(on bool) screenAnswer {
	p.t.Helper()
	return p.do(map[string]any{"op": "cdp_hold_captures", "on": on})
}

// forwarded is every frame the screen has handed the relay.
func (p *screenProbe) forwarded() []screenEvent { return p.last.of("forwarded") }

// count is how many events of kind the screen has made so far.
func (p *screenProbe) count(kind string) int { return len(p.last.of(kind)) }

// tagOf is how a frame sent was tagged, as a failure names it.
func tagOf(f screenEvent) string {
	if f.Batch == nil {
		return fmt.Sprintf("frame %d untagged", f.Seq)
	}
	return fmt.Sprintf("frame %d tagged %d/%v after %d ms", f.Seq, f.Batch.Epoch, f.Batch.Seqs, f.Batch.BoxMS)
}

// tagged is whether the screen tagged f with epoch's seqs after boxMS.
func tagged(f screenEvent, boxMS, epoch int64, seqs ...int64) bool {
	return reflect.DeepEqual(f.Batch, &browser.BatchTag{Epoch: epoch, Seqs: seqs, BoxMS: boxMS})
}

// cast brings a screen opened on a still page to its screencast: its opening
// capture sent and answered, the next slot's capture alike it, so the
// screencast starts, and its first frame sent and answered. It answers the
// slot, in ms.
func (p *screenProbe) cast() int {
	p.t.Helper()
	slot := 1000 / browser.WatchFPS
	if f := p.forwarded(); len(f) != 1 || f[0].Capture != "screenshot" || f[0].Seq != 1 {
		p.t.Fatalf("a watched screen first sent %+v, want its opening capture, seq 1", f)
	}
	p.ack(1)
	p.advance(slot)
	if f := p.forwarded(); p.count("started") != 1 || len(f) != 2 || f[1].Capture != "screencast" {
		p.t.Fatalf("a still page's second capture started %d screencasts and sent %+v, want one, and its first frame",
			p.count("started"), f)
	}
	p.ack(2)
	return slot
}

// A STILL PAGE GOES QUIET ONCE CAST: a capture alike the one before it is
// not sent, and starts the screencast at the frame's quality and bound with
// every frame and nothing else, so no frame waits on an acknowledgement and
// none is kept to be sent later; its first frame is sent, the page as it is;
// and then, the page still, twenty slots pass with no capture, no frame and
// no other start or stop. On the probe's clock, on each Node.
//
// Mutations, each red: send a capture alike the last (the second is sent);
// limit the screencast's frames in flight; capture on at every slot while
// cast.
func TestAStillPageGoesQuietOnceCast(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		want := map[string]any{"format": "jpeg", "quality": float64(browser.FrameQuality),
			"maxWidth": float64(browser.MaxFrameWidth), "maxHeight": float64(browser.MaxFrameHeight),
			"everyNthFrame": float64(1)}
		if got := p.last.of("started")[0].Params; !maps.Equal(got, want) {
			t.Errorf("the screencast was started with %v, want %v", got, want)
		}
		if got := p.count("captured"); got != 2 {
			t.Errorf("a still page took %d captures before its screencast, want the opening one and one alike it", got)
		}
		p.advance(20 * slot)
		if c, f, s, st := p.count("captured"), len(p.forwarded()), p.count("started"), p.count("stopped"); c != 2 ||
			f != 2 || s != 1 || st != 0 {
			t.Errorf("twenty slots on, the still page had %d captures, %d frames sent, %d starts and %d stops, want "+
				"2, 2, 1 and 0", c, f, s, st)
		}
	})
}

// A STILL PAGE DRAWN AGAIN STAYS CAST: a screencast frame alike its start's
// first, as a scaled capture's undone emulation draws late on a busy page, is
// acknowledged and changes nothing; one of the same bytes at another scale
// is a change. On the probe's clock, on each Node.
//
// Mutation: read every frame after the first as a change.
func TestAStillPageDrawnAgainStaysCast(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		p.cdpFrameOf("again", p.still, 1)
		p.advance(3 * slot)
		if c, f, st := p.count("captured"), len(p.forwarded()), p.count("stopped"); !p.last.acked("again") ||
			c != 2 || f != 2 || st != 0 {
			t.Fatalf("a frame alike the first made %d captures, %d frames sent and %d stops (acknowledged %t), "+
				"want 2, 2 and 0, acknowledged", c, f, st, p.last.acked("again"))
		}
		if p.cdpFrameOf("zoomed", p.still, 2); p.count("stopped") != 1 {
			t.Errorf("a frame of the same bytes at another scale stopped the screencast %d times, want once",
				p.count("stopped"))
		}
	})
}

// A PAGE THAT KEEPS CHANGING IS NEVER CAST AND GETS ONE CAPTURE A SLOT: each
// capture unlike the one before is sent as it is taken, a whole slot after
// the last frame sent, none taken sooner, and no screencast starts. On the
// probe's clock, on each Node.
//
// Mutations, each red: start the screencast after every capture sent; take
// a capture at every frame_ack, the slot not waited for.
func TestAPageThatKeepsChangingIsNeverCastAndGetsOneCaptureASlot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := 1000 / browser.WatchFPS
		p.shots(pictures(t, 12)...)
		for seq := int64(1); seq <= 10; seq++ {
			p.ack(seq)
			if got := p.count("captured"); got != int(seq) {
				t.Fatalf("frame %d's frame_ack took the captures to %d, want the slot waited for", seq, got)
			}
			p.advance(slot)
		}
		f := p.forwarded()
		if c, s := p.count("captured"), p.count("started"); c != 11 || len(f) != 11 || s != 0 {
			t.Fatalf("ten slots of a changing page took %d captures, sent %d frames and started %d screencasts, "+
				"want 11, 11 and none", c, len(f), s)
		}
		for i := 1; i < len(f); i++ {
			if f[i].Capture != "screenshot" || f[i].At-f[i-1].At != int64(slot) {
				t.Errorf("frame %d is a %s sent %d ms after the one before, want a capture a slot, %d ms, after it",
					f[i].Seq, f[i].Capture, f[i].At-f[i-1].At, slot)
			}
		}
	})
}

// THE SCREEN KEEPS THE FRAMES IT LAST SENT, FOR A PERSON'S POINT: past
// live.FramesKept frames sent, each of the newest FramesKept is found by its
// boot and seq, with the tab and the viewport it was sent with, and the
// older ones, and any seq of another boot, are not, so a point mapped on a
// frame the person no longer sees is never read. On the probe's clock, on
// each Node.
//
// Mutations, each red: keep every frame sent; find a frame by its seq alone.
func TestTheScreenKeepsTheFramesItLastSent(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		sent := int64(live.FramesKept + 2)
		p.shots(pictures(t, int(sent)+1)...)
		for seq := int64(1); seq < sent; seq++ {
			p.ack(seq)
			p.advance(1000 / browser.WatchFPS)
		}
		if got := len(p.forwarded()); int64(got) != sent {
			t.Fatalf("the screen sent %d frames, want %d", got, sent)
		}
		type kept struct {
			Boot         string  `json:"boot"`
			Seq          int64   `json:"seq"`
			Tab          string  `json:"tab"`
			DeviceWidth  int     `json:"device_width"`
			DeviceHeight int     `json:"device_height"`
			PageScale    float64 `json:"page_scale"`
		}
		var seqs []int64
		for seq := int64(1); seq <= sent; seq++ {
			seqs = append(seqs, seq)
		}
		const boot = "0123456789abcdef"
		var got struct {
			Kept []*kept `json:"kept"`
		}
		p.probe.Do(map[string]any{"op": "sent", "boot": boot, "seqs": seqs}, &got)
		for i, f := range got.Kept {
			seq := seqs[i]
			want := seq > sent-live.FramesKept
			switch {
			case want && f == nil:
				t.Errorf("frame %d of the last %d sent is not kept", seq, live.FramesKept)
			case !want && f != nil:
				t.Errorf("frame %d, older than the last %d sent, is kept", seq, live.FramesKept)
			case f != nil && (*f != kept{Boot: boot, Seq: seq, Tab: "t1", DeviceWidth: 1280, DeviceHeight: 800,
				PageScale: 1}):
				t.Errorf("frame %d is kept as %+v, want t1's 1280 by 800 at scale 1", seq, *f)
			}
		}
		var other struct {
			Kept []*kept `json:"kept"`
		}
		p.probe.Do(map[string]any{"op": "sent", "boot": "fedcba9876543210", "seqs": []int64{sent}}, &other)
		if other.Kept[0] != nil {
			t.Errorf("another boot's frame %d is found as %+v, want none", sent, *other.Kept[0])
		}
	})
}

// THE FIRST FRAME ASKED AFTER A BATCH APPLIED IS TAGGED AND SKIPS ITS SLOT: at
// two a second over a changing page, a capture asked before a batch applied
// waits its slot untagged; the first asked after goes as the frame before is
// acknowledged, its tag listing every batch that applied since the last,
// box_ms its at_ms less the newest's handover, however long one waited, past
// live.TagDropMS too; past control.records the oldest waiting is dropped, and
// a tag lists the newest browser.MaxTagBatches. On each Node, on the probe's
// clock. Mutations, each red: tag the frame sent after a batch whenever asked,
// or a capture by its answer; take the capture after a batch at its slot; rush
// a held frame whenever a batch waits; list only the newest; time box_ms from
// the oldest; drop a batch by its age on a changing page; keep, or list, every
// batch waiting.
func TestTheFirstFrameAskedAfterABatchAppliedIsTaggedAndSkipsItsSlot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := int64(1000 / browser.WatchFPS)
		t0 := p.forwarded()[0].At
		p.shots(pictures(t, 12)...)
		p.holdCaptures(true)
		p.ack(1)
		p.advance(int(slot))
		p.advance(100)
		p.batched(1, 1, t0+slot+50, t0+slot+90)
		p.holdCaptures(false)
		if f := p.forwarded(); len(f) != 2 || f[1].Batch != nil {
			t.Fatalf("a capture asked before the batch applied and answered after it was sent as %v, want frame 2 "+
				"untagged", tagsOf(f[1:]))
		}
		p.ack(2)
		f := p.forwarded()
		if len(f) != 3 || f[2].At != t0+slot+100 || !tagged(f[2], 50, 1, 1) {
			t.Fatalf("frame 2 acknowledged, the screen sent %v at %v, want frame 3 at once, at %d, tagged 1/[1] after "+
				"50 ms", tagsOf(f[2:]), atsOf(f[2:]), t0+slot+100)
		}
		p.advance(50)
		p.batched(1, 2, t0+slot+120, t0+slot+140)
		p.advance(20)
		p.batched(1, 3, t0+slot+155, t0+slot+165)
		p.ack(3)
		p.ack(4)
		p.advance(int(slot))
		f = p.forwarded()
		if len(f) != 5 || !tagged(f[3], 15, 1, 2, 3) || f[4].Batch != nil {
			t.Fatalf("two batches before one frame, the screen sent %v, want frame 4 tagged 1/[2 3] after 15 ms and "+
				"frame 5 untagged", tagsOf(f[3:]))
		}
		at := f[4].At
		p.batched(1, 4, at-10, at)
		p.advance(2 * live.TagDropMS)
		p.ack(5)
		if f = p.forwarded(); len(f) != 6 || !tagged(f[5], 2*live.TagDropMS+10, 1, 4) {
			t.Fatalf("a batch waiting %d ms for the frame before to be acknowledged, the screen sent %v, want frame 6 "+
				"tagged 1/[4] after %d ms", 2*live.TagDropMS, tagsOf(f[5:]), 2*live.TagDropMS+10)
		}
		p.ack(6)
		now := p.advance(0).Now
		p.holdCaptures(true)
		p.batched(1, 5, now-5, now)
		p.advance(1)
		newest := int64(5 + browser.MaxOutcomeRecords)
		for seq := int64(6); seq <= newest; seq++ {
			p.batched(1, seq, now-4, now+1)
		}
		p.holdCaptures(false)
		p.advance(int(slot))
		p.ack(7)
		var listed []int64
		for seq := newest - browser.MaxTagBatches + 1; seq <= newest; seq++ {
			listed = append(listed, seq)
		}
		if f = p.forwarded(); len(f) != 8 || f[6].Batch != nil || !tagged(f[7], slot+5, 1, listed...) {
			t.Fatalf("past %d batches waiting, the screen sent %v, want the oldest dropped, frame 7 untagged, and "+
				"frame 8 tagged 1/%v after %d ms", browser.MaxOutcomeRecords, tagsOf(f[6:]), listed, slot+5)
		}
		if f[6].At != f[5].At+slot {
			t.Errorf("frame 7, asked before the batches applied, went at %d, want its slot, %d", f[6].At,
				f[5].At+slot)
		}
	})
}

// A DIALOG ON THE PAGE IN VIEW LEAVES THE BATCHES WAITING UNTAGGED: at two a
// second over a changing page, a dialog another tab opens drops no batch, the
// next frame tagged; a batch whose capture, asked after it applied, is held as
// Chromium holds one while a dialog is open is tagged by no frame once a
// dialog opens on the page in view, that capture sent untagged at its slot, as
// its box_ms would count the dialog's time; and the batch that answered the
// dialog, told before that capture came, is the one batch on the tag of the
// first frame asked after it applied, not of that one. On the probe's clock,
// on each Node.
//
// Mutations, each red: drop nothing as a dialog opens; drop the batches
// waiting for a dialog on any page.
func TestADialogOnThePageInViewLeavesTheBatchesWaitingUntagged(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := int64(1000 / browser.WatchFPS)
		t0 := p.forwarded()[0].At
		p.shots(pictures(t, 12)...)
		p.ack(1)
		p.advance(int(slot))
		now := p.advance(100).Now
		p.batched(1, 1, now-40, now-10)
		p.do(map[string]any{"op": "asked", "id": "t2"})
		p.ack(2)
		f := p.forwarded()
		if len(f) != 3 || !tagged(f[2], 40, 1, 1) {
			t.Fatalf("a dialog on another tab, then frame 2 acknowledged, the screen sent %v, want frame 3 tagged "+
				"1/[1] after 40 ms", tagsOf(f[1:]))
		}
		now = p.advance(50).Now
		p.batched(1, 2, now-30, now-10)
		p.holdCaptures(true)
		p.ack(3)
		p.do(map[string]any{"op": "asked", "id": "t1"})
		now = p.advance(300).Now
		p.batched(1, 3, now-20, now)
		p.holdCaptures(false)
		p.advance(int(t0 + 2*slot + 100 - now))
		p.ack(4)
		f = p.forwarded()
		if boxMS := 2*slot + 100 - (slot + 430); len(f) != 5 || f[3].Batch != nil || !tagged(f[4], boxMS, 1, 3) {
			t.Fatalf("a batch waiting as a dialog opened on the page in view, then the batch answering it, the "+
				"screen sent %v, want frame 4 untagged and frame 5 tagged 1/[3] after %d ms", tagsOf(f[3:]), boxMS)
		}
	})
}

// THE CHANGE A BATCH MAKES TO A STILL PAGE IS SENT AT ONCE, TAGGED: a page
// cast and still, a batch of a person's input applies a fifth of a slot after
// the screencast's first frame was sent, taking no capture beside the
// screencast; its change stops the screencast and is captured in the change's
// own turn, four fifths of a slot early, and sent tagged. On the probe's
// clock, on each Node.
//
// Mutation: take the capture after a batch at its slot.
func TestTheChangeABatchMakesToAStillPageIsSentAtOnceTagged(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		now := p.advance(slot / 5).Now
		if p.batched(1, 1, now-40, now-10); p.count("captured") != 2 {
			t.Fatalf("a batch applied while the page was cast took %d captures, want none", p.count("captured")-2)
		}
		p.cdpFrame("c1")
		f := p.forwarded()
		if p.count("stopped") != 1 || len(f) != 3 || f[2].Capture != "screenshot" || f[2].At != now ||
			!tagged(f[2], 40, 1, 1) {
			t.Errorf("the batch's change made %d stops and sent %v at %v, want one stop and frame 3, a capture at "+
				"once, at %d, tagged 1/[1] after 40 ms", p.count("stopped"), tagsOf(f[2:]), atsOf(f[2:]), now)
		}
	})
}

// A BATCH TWO CAPTURES THAT AGREE BRACKET IS ON NO SCREENCAST'S FIRST FRAME:
// at ten frames a second, a batch handed over as the page's capture was
// answered and applied as the next, alike it, was asked drew nothing, so the
// screencast that capture starts sends its first frame at its slot, untagged;
// the change the batch draws 115 ms on is captured at once, tagged with it.
// So too where that first frame comes 20 ms after it was drawn, past a batch
// applied in between. On the probe's clock, on each Node.
//
// Mutations, each red: ask the first frame when drawn whatever waits; take a
// batch handed over as the capture was answered, or applied as the next was
// asked, as outside the two; count a batch applied after the first frame was
// drawn; leave the batches at an untagged first frame asked.
func TestABatchTwoCapturesThatAgreeBracketIsOnNoScreencastsFirstFrame(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.ControlFPS)
		slot := int64(1000 / browser.ControlFPS)
		t0 := p.forwarded()[0].At
		p.ack(1)
		now := p.advance(int(slot / 2)).Now
		p.batched(1, 1, t0, now)
		if f := p.forwarded(); p.count("started") != 1 || len(f) != 1 {
			t.Fatalf("a batch handed over as the opening capture was answered and applied as the next, alike it, was "+
				"asked, the screen started %d screencasts and sent %v, want one start and its first frame held for "+
				"its slot", p.count("started"), tagsOf(f[1:]))
		}
		p.advance(int(slot / 2))
		f := p.forwarded()
		if len(f) != 2 || f[1].Capture != "screencast" || f[1].At != t0+slot || f[1].Batch != nil {
			t.Fatalf("the slot after, the screen sent %v at %v, want the screencast's first frame at %d, untagged",
				tagsOf(f[1:]), atsOf(f[1:]), t0+slot)
		}
		p.ack(2)
		now = p.advance(70).Now
		p.drawn("c1", now-5)
		if f = p.forwarded(); len(f) != 3 || f[2].Capture != "screenshot" || f[2].At != now ||
			!tagged(f[2], now-t0, 1, 1) {
			t.Fatalf("the batch's change drawn %d ms after it applied, the screen sent %v at %v, want frame 3, a "+
				"capture at once, at %d, tagged 1/[1] after %d ms", now-5-(t0+slot/2), tagsOf(f[2:]), atsOf(f[2:]),
				now, now-t0)
		}

		answered := now
		p.ack(3)
		p.do(map[string]any{"op": "cdp_shots", "shots_b64": []string{p.still}, "cast_late_ms": 20})
		now = p.advance(50).Now
		p.batched(1, 2, answered, now)
		now = p.advance(10).Now
		p.batched(1, 3, now-6, now-4)
		p.advance(10)
		if f = p.forwarded(); p.count("started") != 2 || len(f) != 3 {
			t.Fatalf("a first frame drawn before a batch applied came after it, the screen started %d screencasts "+
				"and sent %v, want a second start and its first frame held for its slot", p.count("started"),
				tagsOf(f[3:]))
		}
		p.advance(int(answered + slot - (now + 10)))
		if f = p.forwarded(); len(f) != 4 || f[3].Capture != "screencast" || f[3].At != answered+slot ||
			f[3].Batch != nil {
			t.Errorf("the slot after, the screen sent %v at %v, want the screencast's first frame at %d, untagged",
				tagsOf(f[3:]), atsOf(f[3:]), answered+slot)
		}
	})
}

// A SCREENCAST'S FIRST FRAME LISTS A BATCH NO TWO AGREEING CAPTURES BRACKET:
// at ten frames a second, a batch applied while the capture that finds the
// page still is answered, after it was asked, tags that screencast's first
// frame, sent at once; so does one handed over while the capture before was
// taken, which may show what the batch drew, though the capture asked after
// the batch applied agrees with it. On the probe's clock, on each Node.
//
// Mutations, each red: ask the first frame as the capture before the still
// one whatever waits; take a batch applied after the still capture was asked,
// or one handed over before the capture before it was answered, as one they
// bracket.
func TestAScreencastsFirstFrameListsABatchNoTwoAgreeingCapturesBracket(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.ControlFPS)
		slot := int64(1000 / browser.ControlFPS)
		p.holdCaptures(true)
		p.ack(1)
		p.advance(int(slot))
		now := p.advance(10).Now
		p.batched(1, 1, now-8, now-2)
		p.holdCaptures(false)
		f := p.forwarded()
		if p.count("started") != 1 || len(f) != 2 || f[1].Capture != "screencast" || f[1].At != now ||
			!tagged(f[1], 8, 1, 1) {
			t.Fatalf("a batch applied while the capture that found the page still was answered, the screen started "+
				"%d screencasts and sent %v at %v, want its first frame at once, at %d, tagged 1/[1] after 8 ms",
				p.count("started"), tagsOf(f[1:]), atsOf(f[1:]), now)
		}

		p.ack(2)
		now = p.advance(10).Now
		p.drawn("c1", now)
		p.holdCaptures(true)
		p.advance(int(slot - 10))
		now = p.advance(10).Now
		p.batched(1, 2, now-6, now-2)
		p.holdCaptures(false)
		p.ack(3)
		f = p.forwarded()
		if len(f) != 4 || f[2].Capture != "screenshot" || f[2].Batch != nil || f[3].Capture != "screencast" ||
			f[3].At != now || !tagged(f[3], 6, 1, 2) {
			t.Errorf("a batch handed over while the page's capture was taken, then a capture alike it, the screen "+
				"sent %v at %v, want frame 3 untagged and the screencast's first frame at once, at %d, tagged 1/[2] "+
				"after 6 ms", tagsOf(f[2:]), atsOf(f[2:]), now)
		}
	})
}

// A FIRST FRAME LISTS NO BRACKETED BATCH BESIDE ONE IT SHOWS: at ten frames a
// second, a screencast's first frame lists a batch handed over while the
// capture before the still one was taken, not one those two captures, which
// agree, bracket after it, which waits for the change it draws, captured at
// once and tagged with it; and lists a batch applied while the still capture
// was answered, not one they bracket before it, let go, as a tag lists
// batches in order. On the probe's clock, on each Node.
//
// Mutations, each red: list every batch the frame's drawing follows once it
// shows one; keep the bracketed batch before one listed; let go the one after
// the newest listed; leave that one unasked.
func TestAFirstFrameListsNoBracketedBatchBesideOneItShows(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.ControlFPS)
		slot := int64(1000 / browser.ControlFPS)
		p.ack(1)
		p.advance(int(slot))
		if f := p.forwarded(); len(f) != 2 || f[1].Capture != "screencast" {
			t.Fatalf("a still page's second capture sent %v, want the screencast's first frame", tagsOf(f[1:]))
		}
		p.ack(2)
		now := p.advance(10).Now
		p.drawn("c1", now)
		p.holdCaptures(true)
		p.advance(int(slot - 10))
		now = p.advance(10).Now
		p.batched(1, 1, now-6, now-2)
		p.holdCaptures(false)
		answered := now
		now = p.advance(5).Now
		p.batched(1, 2, answered+1, now-1)
		p.ack(3)
		f := p.forwarded()
		if len(f) != 4 || f[2].Capture != "screenshot" || f[2].Batch != nil || f[3].Capture != "screencast" ||
			f[3].At != now || !tagged(f[3], 11, 1, 1) {
			t.Fatalf("a batch handed over while the page's capture was taken and one handed over once it was "+
				"answered, then a capture alike it, the screen sent %v at %v, want frame 3 untagged and the "+
				"screencast's first frame at once, at %d, tagged 1/[1] after 11 ms", tagsOf(f[2:]), atsOf(f[2:]), now)
		}
		p.ack(4)
		now = p.advance(50).Now
		p.drawn("c2", now-5)
		if f = p.forwarded(); len(f) != 5 || f[4].Capture != "screenshot" || f[4].At != now ||
			!tagged(f[4], now-(answered+1), 1, 2) {
			t.Fatalf("the bracketed batch's change drawn 45 ms after it applied, the screen sent %v at %v, want "+
				"frame 5, a capture at once, at %d, tagged 1/[2] after %d ms", tagsOf(f[4:]), atsOf(f[4:]), now,
				now-(answered+1))
		}

		answered = now
		now = p.advance(5).Now
		p.batched(1, 3, answered+1, now-1)
		p.holdCaptures(true)
		p.ack(5)
		now = p.advance(10).Now
		p.batched(1, 4, now-8, now-2)
		p.holdCaptures(false)
		if f = p.forwarded(); len(f) != 6 || f[5].Capture != "screencast" || f[5].At != now ||
			!tagged(f[5], 8, 1, 4) {
			t.Fatalf("a batch the next two captures bracket, then one applied while the second was answered, the "+
				"screen sent %v at %v, want the screencast's first frame at once, at %d, tagged 1/[4] after 8 ms",
				tagsOf(f[5:]), atsOf(f[5:]), now)
		}
		sent := now
		p.ack(6)
		now = p.advance(30).Now
		p.drawn("c3", now)
		p.advance(int(sent + slot - now))
		if f = p.forwarded(); len(f) != 7 || f[6].Capture != "screenshot" || f[6].At != sent+slot ||
			f[6].Batch != nil {
			t.Errorf("a change drawn 41 ms after the batch let go applied, the screen sent %v at %v, want frame 7, "+
				"a capture at its slot, at %d, untagged", tagsOf(f[6:]), atsOf(f[6:]), sent+slot)
		}
	})
}

// A RESIZE IS A BATCH'S DOING ONLY WITHIN THE WINDOW: a page cast and still,
// a batch applied 20 ms before the page is resized, as a click that opens a
// panel does, is on the tag of the capture taken at once after it, and one
// applied live.TagDropMS before is on none, the capture at its slot. On the
// probe's clock, on each Node.
//
// Mutation: keep every batch waiting as the page is resized.
func TestAResizeIsABatchsDoingOnlyWithinTheWindow(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		now := p.advance(slot).Now
		p.batched(1, 1, now-40, now-20)
		p.do(map[string]any{"op": "cdp_resized", "times": 1})
		f := p.forwarded()
		if len(f) != 3 || f[2].Capture != "screenshot" || f[2].At != now || !tagged(f[2], 40, 1, 1) {
			t.Fatalf("a batch applied 20 ms before the page was resized, the screen sent %v at %v, want frame 3, a "+
				"capture at once, at %d, tagged 1/[1] after 40 ms", tagsOf(f[2:]), atsOf(f[2:]), now)
		}
		p.ack(3)
		cast := p.advance(slot).Now
		p.ack(4)
		p.batched(1, 2, cast-40, cast-20)
		resized := p.advance(live.TagDropMS - 20).Now
		p.do(map[string]any{"op": "cdp_resized", "times": 1})
		p.advance(int(cast + int64(slot) - resized))
		if f = p.forwarded(); len(f) != 5 || f[4].Capture != "screenshot" || f[4].At != cast+int64(slot) ||
			f[4].Batch != nil {
			t.Errorf("a batch applied %d ms before the page was resized, the screen sent %v at %v, want frame 5, a "+
				"capture at its slot, at %d, untagged", live.TagDropMS, tagsOf(f[4:]), atsOf(f[4:]),
				cast+int64(slot))
		}
	})
}

// A BATCH A STILL PAGE DRAWS NOTHING FOR IS ON NO TAG: a change a page cast
// and still draws a millisecond within live.TagDropMS of a batch applying is
// taken as that batch's, however late the box takes the frame that says so;
// one drawn live.TagDropMS after is not, and its frame lists only a batch that
// applied since, so no figure counts a batch's wait for what it never changed,
// as the moves of a drag before the one that drops, or a release that changes
// nothing; and a change with no batch within it is untagged. On the probe's
// clock, on each Node.
//
// Mutations, each red: keep every batch waiting for the next change; judge the
// change by when its frame came; judge it as its capture is sent; let a batch
// go a millisecond early.
func TestABatchAStillPageDrawsNothingForIsOnNoTag(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		// still acknowledges frame seq, the capture of a change, and lets the
		// page settle into a screencast again, its first frame acknowledged:
		// the clock then.
		still := func(seq int64) int64 {
			t.Helper()
			p.ack(seq)
			p.advance(slot)
			if f := p.forwarded(); len(f) != int(seq)+1 || f[seq].Capture != "screencast" || f[seq].Batch != nil {
				t.Fatalf("the page settled after frame %d, the screen sent %v, want a screencast's first frame, "+
					"untagged", seq, tagsOf(f[seq:]))
			}
			p.ack(seq + 1)
			return p.advance(0).Now
		}
		const late = 300
		now := p.advance(slot).Now
		p.batched(1, 1, now-40, now-10)
		p.advance(live.TagDropMS - 11 + late)
		p.drawn("c1", now-10+live.TagDropMS-1)
		f := p.forwarded()
		if want := int64(live.TagDropMS + 29 + late); len(f) != 3 || !tagged(f[2], want, 1, 1) {
			t.Fatalf("a change drawn %d ms after a batch applied, its frame %d ms late, was sent as %v, want frame 3 "+
				"tagged 1/[1] after %d ms", live.TagDropMS-1, late, tagsOf(f[2:]), want)
		}

		now = still(3)
		p.batched(1, 2, now-40, now-10)
		p.batched(1, 3, now-20, now-9)
		p.advance(live.TagDropMS - 10)
		p.batched(1, 5, now+live.TagDropMS-60, now+live.TagDropMS-30)
		p.drawn("c2", now-10+live.TagDropMS)
		f = p.forwarded()
		if len(f) != 5 || !tagged(f[4], 50, 1, 3, 5) {
			t.Fatalf("a change drawn %d, %d and 20 ms after batches 2, 3 and 5 applied was sent as %v, want frame 5 "+
				"tagged 1/[3 5] after 50 ms", live.TagDropMS, live.TagDropMS-1, tagsOf(f[4:]))
		}

		now = still(5)
		p.batched(1, 6, now-40, now-10)
		p.advance(live.TagDropMS)
		p.cdpFrame("c3")
		p.advance(slot)
		if f = p.forwarded(); len(f) != 7 || f[6].Batch != nil {
			t.Errorf("a change %d ms after the only batch applied was sent as %v, want frame 7 untagged",
				live.TagDropMS+10, tagsOf(f[6:]))
		}
	})
}

// A PAGE COME INTO VIEW IS A BATCH'S DOING ONLY WITHIN THE WINDOW: a page cast
// and still, a batch applied 20 ms before another page comes into view, as a
// click that opens a tab does, is on the tag of that page's opening capture,
// and one applied live.TagDropMS before is on none, what came being none of
// its doing. On the probe's clock, on each Node.
//
// Mutation: keep every batch waiting as a page comes into view.
func TestAPageComeIntoViewIsABatchsDoingOnlyWithinTheWindow(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		now := p.advance(slot).Now
		p.batched(1, 1, now-40, now-20)
		p.do(map[string]any{"op": "show", "id": "t2"})
		f := p.forwarded()
		if len(f) != 3 || f[2].Tab != "t2" || !tagged(f[2], 40, 1, 1) {
			t.Fatalf("a batch applied 20 ms before page t2 came into view, the screen sent %v of %s, want frame 3 of "+
				"t2 tagged 1/[1] after 40 ms", tagsOf(f[2:]), f[len(f)-1].Tab)
		}
		p.ack(3)
		p.advance(slot)
		p.ack(4)
		now = p.advance(0).Now
		p.batched(1, 2, now-40, now-20)
		p.advance(live.TagDropMS - 20)
		p.do(map[string]any{"op": "show", "id": "t3"})
		p.advance(slot)
		if f = p.forwarded(); len(f) != 5 || f[4].Tab != "t3" || f[4].Batch != nil {
			t.Errorf("a batch applied %d ms before page t3 came into view, the screen sent %v of %s, want frame 5 of "+
				"t3 untagged", live.TagDropMS, tagsOf(f[4:]), f[len(f)-1].Tab)
		}
	})
}

// A TAG LISTS THE NEWEST HOLD'S BATCHES ITS FRAME FIRST SHOWS: at two frames a
// second over a changing page, two batches of one hold and then the first and
// third of the next, told while a frame awaits its acknowledgement, tag the
// frame asked once it is with the newer hold's two, never the second, which
// drew nothing and the screen was not told of, box_ms the third's; the older
// hold's, its batches past their hold, go with them, listed by no frame. On
// the probe's clock, on each Node.
//
// Mutations, each red: list the batches of any hold; time box_ms from the
// oldest batch's handover; leave the older hold's waiting.
func TestATagListsTheNewestHoldsBatchesItsFrameFirstShows(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := int64(1000 / browser.WatchFPS)
		p.shots(pictures(t, 3)...)
		now := p.advance(100).Now
		p.batched(1, 7, now-60, now-50)
		p.batched(1, 8, now-45, now-40)
		p.batched(2, 1, now-35, now-30)
		p.batched(2, 3, now-25, now-20)
		p.ack(1)
		p.ack(2)
		p.advance(int(slot))
		if f := p.forwarded(); len(f) != 3 || f[1].At != now || !tagged(f[1], 25, 2, 1, 3) || f[2].Batch != nil {
			t.Errorf("four batches of two holds before one frame, the screen sent %v at %v, want frame 2 at once, "+
				"at %d, tagged 2/[1 3] after 25 ms, and frame 3 untagged", tagsOf(f[1:]), atsOf(f[1:]), now)
		}
	})
}

// A CAPTURE A BATCH RUSHED THAT FAILS IS TAKEN AGAIN ONLY A SLOT ON: at two
// frames a second over a changing page, a batch applied a fifth of a slot
// after the last frame has a capture taken at once, which fails; the next is
// taken a whole slot after it, not at once, and its frame goes tagged with
// the batch, so a page whose captures fail while a batch waits is captured
// no faster. On the probe's clock, on each Node.
//
// Mutation: rush a capture for a waiting batch whether or not one was asked
// since it was told.
func TestACaptureABatchRushedThatFailsIsTakenAgainOnlyASlotOn(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := int64(1000 / browser.WatchFPS)
		p.shots(pictures(t, 3)...)
		p.ack(1)
		now := p.advance(int(slot / 5)).Now
		p.do(map[string]any{"op": "cdp_fail", "times": 1})
		tried := p.count("metrics")
		p.batched(1, 1, now-30, now-10)
		if got := p.count("metrics") - tried; got != 1 || len(p.forwarded()) != 1 {
			t.Fatalf("a batch whose capture failed had %d captures tried and sent %d frames at once, want one tried "+
				"and none sent", got, len(p.forwarded())-1)
		}
		p.advance(int(slot) - 1)
		if got := p.count("metrics") - tried; got != 1 {
			t.Fatalf("the capture that failed was tried %d more times within its slot, want none", got-1)
		}
		p.advance(1)
		f := p.forwarded()
		if len(f) != 2 || f[1].At != now+slot || !tagged(f[1], slot+30, 1, 1) {
			t.Errorf("a slot after the failed capture the screen sent %v at %v, want frame 2 at %d tagged 1/[1] "+
				"after %d ms", tagsOf(f[1:]), atsOf(f[1:]), now+slot, slot+30)
		}
	})
}

// A TAG THE HUB WOULD REFUSE GOES UNTAGGED: a batch handed over more than
// frames.box_ms_max before the frame showing it, as a clock that jumped or a
// play that ran long leaves it, or after that frame, has the frame sent at
// once but untagged, logged tag_dropped, since the hub refuses a frame whose
// tag is outside 0 to browser.MaxLatencyMS whole; a batch within both after
// them tags its frame. On the probe's clock, on each Node.
//
// Mutations, each red: tag past the upper bound; tag below the lower bound;
// tag whatever box_ms is.
func TestATagTheHubWouldRefuseGoesUntagged(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		p.shots(pictures(t, 4)...)
		dropped := func() int {
			n := 0
			for _, e := range p.last.of("logged") {
				if e.Log == "tag_dropped" {
					n++
				}
			}
			return n
		}
		for i, tc := range []struct {
			name     string
			handover int64
		}{
			{"past frames.box_ms_max before its frame", -(browser.MaxLatencyMS + 20)},
			{"after its frame", 50},
		} {
			seq := int64(i + 1)
			p.ack(seq)
			now := p.advance(100).Now
			p.batched(1, seq, now+tc.handover, now-10)
			if f := p.forwarded(); len(f) != i+2 || f[i+1].At != now || f[i+1].Batch != nil || dropped() != i+1 {
				t.Fatalf("a batch handed over %s: the screen sent %v at %v and logged %d tags dropped, want frame %d "+
					"at once, at %d, untagged, and %d dropped", tc.name, tagsOf(f[1:]), atsOf(f[1:]), dropped(), i+2,
					now, i+1)
			}
		}
		p.ack(3)
		now := p.advance(100).Now
		p.batched(1, 3, now-30, now-10)
		if f := p.forwarded(); len(f) != 4 || !tagged(f[3], 30, 1, 3) {
			t.Errorf("a batch within the bounds after them had the screen send %v, want frame 4 tagged 1/[3] after "+
				"30 ms", tagsOf(f[3:]))
		}
	})
}

// A RATE THAT RISES RETIMES THE SLOT WAITING: at two frames a second over a
// changing page, a slot waiting its half second as the watch's rate rises to
// browser.ControlFPS opens a tenth of a second after the last frame sent, not
// half a second, so a person who takes the browser sees the faster pace at
// once. On the probe's clock, on each Node.
//
// Mutation: keep a slot timed at the rate it was armed at.
func TestARateThatRisesRetimesTheSlotWaiting(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		control := int64(1000 / browser.ControlFPS)
		p.shots(pictures(t, 3)...)
		p.ack(1)
		p.do(map[string]any{"op": "watch", "on": true, "fps": browser.ControlFPS})
		p.advance(int(control))
		if f := p.forwarded(); len(f) != 2 || f[1].At-f[0].At != control {
			t.Errorf("the rate risen to %d a second, the screen sent %v at %v, want frame 2 %d ms after frame 1",
				browser.ControlFPS, tagsOf(f), atsOf(f), control)
		}
	})
}

// tagsOf is how each frame of f was tagged.
func tagsOf(f []screenEvent) []string {
	out := make([]string, len(f))
	for i, e := range f {
		out[i] = tagOf(e)
	}
	return out
}

// atsOf is when each frame of f was sent, on the probe's clock.
func atsOf(f []screenEvent) []int64 {
	out := make([]int64, len(f))
	for i, e := range f {
		out[i] = e.At
	}
	return out
}

// NO CAPTURE RUNS WHILE A SCREENCAST DOES: a change stops the screencast,
// and the slot's capture waits for the session's answer to the stop, held
// here past the slot, and is taken once it comes; every case's end checks
// the same of all the screen did. On the probe's clock, on each Node.
//
// Mutations, each red: take the capture without awaiting the stop; leave
// the screencast running while the captures take over.
func TestNoCaptureRunsWhileAScreencastDoes(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		captured := p.count("captured")
		p.do(map[string]any{"op": "cdp_hold", "on": true})
		p.cdpFrame("c1")
		p.advance(2 * slot)
		if p.count("stopped") != 1 || p.count("captured") != captured {
			t.Fatalf("with the stop unanswered past the slot, the screen stopped %d times and took %d captures, "+
				"want one stop and none", p.count("stopped"), p.count("captured")-captured)
		}
		p.do(map[string]any{"op": "cdp_hold", "on": false})
		if f := p.forwarded(); p.count("captured") != captured+1 || len(f) != 3 || f[2].Capture != "screenshot" {
			t.Fatalf("the stop answered, the screen took %d captures and sent %+v, want the slot's capture sent",
				p.count("captured")-captured, f[2:])
		}
		if e, beside := p.last.besideACast(); beside {
			t.Errorf("the screen took a capture (%s at %d) while its screencast ran", e.Kind, e.At)
		}
	})
}

// NO CAPTURE RUNS WHILE A PAGE'S SECOND SCREENCAST DOES: a page is cast, a
// change stops the screencast and its stop is answered, and the page, still
// again, is cast again; a second change stops that screencast while the
// session holds its answer, and four slots pass with no capture of the page,
// though its first stop was answered long before; once the answer comes,
// the slot's capture is taken, sent. On the probe's clock, on each Node.
//
// Mutation: await the page's first stop rather than its last.
func TestNoCaptureRunsWhileAPagesSecondScreencastDoes(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		p.cdpFrame("c1")
		if p.count("stopped") != 1 || p.count("stop_answered") != 1 {
			t.Fatalf("a change stopped the screencast %d times, answered %d times, want one stop, answered",
				p.count("stopped"), p.count("stop_answered"))
		}
		p.advance(slot)
		p.ack(3)
		p.advance(slot)
		if f := p.forwarded(); p.count("started") != 2 || len(f) != 4 || f[3].Capture != "screencast" {
			t.Fatalf("the page still again, the screen started %d screencasts and sent %+v, want its second start "+
				"and first frame", p.count("started"), f[2:])
		}
		p.ack(4)
		captured := p.last.capturedOf("t1")
		p.do(map[string]any{"op": "cdp_hold", "on": true})
		p.cdpFrame("c2")
		p.advance(4 * slot)
		if p.count("stopped") != 2 || p.count("stop_answered") != 1 || p.last.capturedOf("t1") != captured {
			t.Fatalf("with its second stop unanswered four slots on, the page had %d stops, %d answered, and %d more "+
				"captures, want 2, 1 and none", p.count("stopped"), p.count("stop_answered"),
				p.last.capturedOf("t1")-captured)
		}
		p.do(map[string]any{"op": "cdp_hold", "on": false})
		if f := p.forwarded(); p.last.capturedOf("t1") != captured+1 || len(f) != 5 || f[4].Capture != "screenshot" {
			t.Errorf("the second stop answered, the screen took %d captures of the page and sent %+v, want the "+
				"slot's capture sent", p.last.capturedOf("t1")-captured, f[4:])
		}
	})
}

// A CAPTURE WAITS ONLY FOR ITS OWN PAGE'S STOP: page t1 is cast, and the view
// moves to t2 while t1 leaves the stop of its screencast unanswered, as the
// floor pin leaves the stop of a page whose main thread is busy until it is
// free, and a crashed page's for good; t2's opening capture is taken and
// sent at the next slot all the same. Back on t1, its stop still unanswered,
// no capture of t1 is taken until the answer comes, and then one is, sent.
// On the probe's clock, on each Node.
//
// Mutations, each red: await one stop for every page; keep the stop awaited
// on the run, not its page.
func TestACaptureWaitsOnlyForItsOwnPagesStop(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		p.do(map[string]any{"op": "cdp_hold", "on": true})
		p.do(map[string]any{"op": "show", "id": "t2"})
		p.advance(slot)
		f := p.forwarded()
		if p.count("stopped") != 1 || len(f) != 3 || f[2].Tab != "t2" || f[2].Capture != "screenshot" {
			t.Fatalf("the view moved on with t1's stop unanswered, and the screen stopped %d screencasts and sent %+v, "+
				"want t1's stopped and t2's opening capture", p.count("stopped"), f[2:])
		}
		p.ack(3)
		p.do(map[string]any{"op": "show", "id": "t1"})
		p.advance(2 * slot)
		if n := p.last.capturedOf("t1"); n != 2 {
			t.Fatalf("back on t1, its stop unanswered, the screen took %d more captures of it, want none", n-2)
		}
		p.do(map[string]any{"op": "cdp_hold", "on": false})
		if f := p.forwarded(); p.last.capturedOf("t1") != 3 || len(f) != 4 || f[3].Tab != "t1" ||
			f[3].Capture != "screenshot" {
			t.Errorf("t1's stop answered, the screen took %d captures of it and sent %+v, want its opening capture "+
				"sent", p.last.capturedOf("t1")-2, f[3:])
		}
	})
}

// A NEW DOCUMENT STARTS THE SCREEN AGAIN: a capture asked as its page
// navigates, which Chromium never answers, holds the screen up until the
// page's main frame commits the new document, which opens the run again with
// one capture, sent though it shows what the last frame did; a frame inside
// the page committing one starts nothing. On the probe's clock, on each Node.
//
// Mutations, each red: start nothing on a commit; start again on a frame's.
func TestANewDocumentStartsTheScreenAgain(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := 1000 / browser.WatchFPS
		p.ack(1)
		p.do(map[string]any{"op": "cdp_hang", "on": true})
		p.advance(slot)
		p.do(map[string]any{"op": "cdp_hang", "on": false})
		p.advance(2 * slot)
		if n, f := p.count("captured"), p.forwarded(); n != 2 || len(f) != 1 {
			t.Fatalf("a capture never answered held up %d captures and %d frames sent, want 2 and the opening one",
				n, len(f))
		}
		p.do(map[string]any{"op": "cdp_navigated", "sub": true})
		if n := p.count("captured"); n != 2 {
			t.Fatalf("a frame inside the page committing a document started %d captures, want none", n-2)
		}
		p.do(map[string]any{"op": "cdp_navigated", "sub": false})
		if f := p.forwarded(); p.count("captured") != 3 || len(f) != 2 || f[1].Capture != "screenshot" ||
			f[1].SHA256 != sum(t, p.still) {
			t.Errorf("the main frame committing a document took %d captures and sent %+v, want one, sent as the "+
				"run's opening capture", p.count("captured")-2, f[1:])
		}
	})
}

// A CHANGE STOPS THE SCREENCAST AT ONCE, AND THE CAPTURES TAKE OVER: a frame
// after a start's first, mid-slot, stops the screencast in its own turn,
// never at a slot; a frame that comes once the stop is sent starts and
// stops nothing; the next slot's capture is sent though it is alike the
// capture before the screencast, since the page changed; and the next
// capture alike that one starts the screencast again, its first frame sent.
// On the probe's clock, on each Node.
//
// Mutations, each red: stop at the next slot rather than at once; compare
// the first capture after a change; read a frame after the stop as a
// change.
func TestAChangeStopsTheScreencastAtOnceAndTheCapturesTakeOver(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		p.advance(slot / 5)
		p.cdpFrame("c1")
		if p.count("stopped") != 1 {
			t.Fatalf("a change mid-slot stopped the screencast %d times in its turn, want once", p.count("stopped"))
		}
		p.cdpFrame("c2")
		p.advance(slot - slot/5 - 1)
		if p.count("stopped") != 1 || p.count("started") != 1 || p.count("captured") != 2 {
			t.Fatalf("a frame after the stop, and the slot's last ms, made %d stops, %d starts and %d captures, want "+
				"1, 1 and 2", p.count("stopped"), p.count("started"), p.count("captured"))
		}
		p.advance(1)
		f := p.forwarded()
		if len(f) != 3 || f[2].Capture != "screenshot" || f[2].SHA256 != sum(t, p.still) {
			t.Fatalf("at the slot after a change the screen sent %+v, want its capture, alike the last and sent", f[2:])
		}
		p.ack(3)
		p.advance(slot)
		f = p.forwarded()
		if s := p.count("started"); s != 2 || len(f) != 4 || f[3].Capture != "screencast" || !p.last.acked("start2") {
			t.Errorf("once the page was still again the screen started %d screencasts and sent %+v, want a second "+
				"start, its first frame sent and acknowledged", s, f[3:])
		}
	})
}

// A CHANGE AFTER A QUIET CAST IS CAPTURED AT ONCE: a page cast and still for
// three slots, no slot pending and no frame in flight, then changes, as a
// page at rest does when it is clicked; the change stops the screencast and
// opens the slot, long due, so its capture is taken and sent in the change's
// own turn, and the page cast again once still. On the probe's clock, on each
// Node.
//
// Mutation: open no slot on a change (nothing captures the page again).
func TestAChangeAfterAQuietCastIsCapturedAtOnce(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		changed := p.advance(3 * slot).Now
		p.cdpFrame("c1")
		f := p.forwarded()
		if p.count("stopped") != 1 || p.count("captured") != 3 || len(f) != 3 || f[2].Capture != "screenshot" ||
			f[2].At != changed {
			t.Fatalf("a change three slots into a quiet cast made %d stops and %d captures and sent %+v, want one stop "+
				"and one capture sent at once, at %d", p.count("stopped"), p.count("captured")-2, f[2:], changed)
		}
		p.ack(3)
		p.advance(slot)
		if f := p.forwarded(); p.count("started") != 2 || len(f) != 4 || f[3].Capture != "screencast" {
			t.Errorf("the page still again, the screen started %d screencasts and sent %+v, want its second start "+
				"and first frame", p.count("started"), f[3:])
		}
	})
}

// EVERY SCREENCAST FRAME IS ACKNOWLEDGED AS IT COMES: a start's first frame
// is acknowledged to Chromium as it arrives, before its post is answered; a
// change as it stops the screencast; and a frame that comes after the stop
// as it comes. On the probe's clock, on each Node.
//
// Mutations, each red: acknowledge a first frame once its frame_ack comes;
// leave a frame after the stop unacknowledged.
func TestEveryScreencastFrameIsAcknowledgedAsItComes(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		p.ack(1)
		p.advance(1000 / browser.WatchFPS)
		if f := p.forwarded(); len(f) != 2 || !p.last.acked("start1") {
			t.Fatalf("the start's first frame was sent as %+v and acknowledged %v before its post was answered, want "+
				"it sent and acknowledged", f[1:], p.last.acked("start1"))
		}
		p.ack(2)
		for _, id := range []string{"c1", "c2"} {
			if p.cdpFrame(id); !p.last.acked(id) {
				t.Errorf("frame %s was not acknowledged to Chromium as it came", id)
			}
		}
	})
}

// FRAMES ARE PACED TO THEIR RATE WITH ONE IN FLIGHT: at 2 and at 10 frames a
// second, a changing page's next capture waits for the frame in flight's
// frame_ack however long that takes, and the one after leaves a whole slot
// after the last, never sooner. On the probe's clock, on each Node.
//
// Mutations, each red: take the capture as the slot comes, the frame in
// flight unanswered; send the next frame as its frame_ack comes.
func TestFramesArePacedToTheirRateWithOneInFlight(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, fps := range []int{browser.WatchFPS, 10} {
			slot := 1000 / fps
			p := screenOn(t, env, fps)
			p.shots(pictures(t, 4)...)
			p.advance(10 * slot)
			if f := p.forwarded(); len(f) != 1 || p.count("captured") != 1 {
				t.Fatalf("at %d a second, the screen took %d captures and sent %+v beside the frame in flight", fps,
					p.count("captured"), f)
			}
			p.ack(1)
			if f := p.forwarded(); len(f) != 2 || f[1].Capture != "screenshot" {
				t.Fatalf("at %d a second, no capture was sent once the frame in flight was answered: %+v", fps, f)
			}
			p.ack(2)
			p.advance(slot - 1)
			if f := p.forwarded(); len(f) != 2 {
				t.Fatalf("at %d a second, a frame left %d ms after the last: %+v", fps, slot-1, f)
			}
			p.advance(1)
			if f := p.forwarded(); len(f) != 3 || f[2].At-f[1].At != int64(slot) {
				t.Fatalf("at %d a second, frames left at %+v, want %d ms apart", fps, f, slot)
			}
		}
	})
}

// NO CAPTURE IS TAKEN WHILE A FRAME AWAITS ITS FRAME_ACK: a change while the
// screencast's first frame awaits its frame_ack stops the screencast at
// once, but no capture is taken however many slots pass until the frame_ack
// comes, and one is taken then, so the picture sent is the page as it is
// then. On the probe's clock, on each Node.
//
// Mutation: take a slot's capture while a frame awaits its frame_ack, held
// for it.
func TestNoCaptureIsTakenWhileAFrameAwaitsItsFrameAck(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := 1000 / browser.WatchFPS
		p.ack(1)
		p.advance(slot)
		if f := p.forwarded(); len(f) != 2 || f[1].Capture != "screencast" {
			t.Fatalf("a still page sent %+v, want its opening capture and the screencast's first frame", f)
		}
		p.cdpFrame("c1")
		p.advance(5 * slot)
		if p.count("stopped") != 1 || p.count("captured") != 2 {
			t.Fatalf("with the first frame unanswered, a change stopped %d screencasts and five slots took %d "+
				"captures, want one stop and none", p.count("stopped"), p.count("captured")-2)
		}
		p.ack(2)
		if f := p.forwarded(); p.count("captured") != 3 || len(f) != 3 || f[2].Capture != "screenshot" {
			t.Errorf("the first frame answered, the screen took %d captures and sent %+v, want one capture sent",
				p.count("captured")-2, f[2:])
		}
	})
}

// THE LAST PICTURE ARRIVES AFTER A BURST OF CHANGES: a burst of frames while
// cast stops the screencast once, and the captures that follow are sent
// until two agree, so the last capture sent, and the frame that starts the
// screencast again, are the picture the page settled on. On the probe's
// clock, on each Node.
//
// Mutations, each red: start the screencast once a capture is sent after a
// change; stop it for each frame of the burst.
func TestTheLastPictureArrivesAfterABurstOfChanges(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		settling := pictures(t, 3)
		p.shots(settling...)
		for _, id := range []string{"b1", "b2", "b3", "b4", "b5"} {
			p.cdpFrame(id)
		}
		if p.count("stopped") != 1 {
			t.Fatalf("a burst of five frames stopped the screencast %d times, want once", p.count("stopped"))
		}
		for seq := int64(3); p.count("started") < 2 && seq < 12; seq++ {
			p.advance(slot)
			p.ack(seq)
		}
		f := p.forwarded()
		var shots []string
		for _, e := range f[2:] {
			if e.Capture == "screenshot" {
				shots = append(shots, e.SHA256)
			}
		}
		final := sum(t, settling[len(settling)-1])
		if len(shots) != len(settling) || shots[len(shots)-1] != final || f[len(f)-1].Capture != "screencast" ||
			f[len(f)-1].SHA256 != final {
			t.Errorf("after the burst the screen sent %+v, want each picture the page passed through and then the "+
				"screencast's first frame, both last ones the page as it settled", f[2:])
		}
	})
}

// A RESIZE ENDS A CAST, AND A CAPTURE READS THE SIZE AFRESH: three resizes of
// the page while cast stop the screencast once, at once, and the next slot
// takes one capture, its layout metrics read again, sent; while the
// captures run a resize takes none of its own. On the probe's clock, on
// each Node.
//
// Mutations, each red: ignore a resize while cast; capture on a resize.
func TestAResizeEndsACastAndACaptureReadsTheSizeAfresh(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		metrics := p.count("metrics")
		p.do(map[string]any{"op": "cdp_resized", "times": 3})
		if p.count("stopped") != 1 {
			t.Fatalf("three resizes while cast stopped the screencast %d times at once, want once", p.count("stopped"))
		}
		p.advance(slot)
		if f := p.forwarded(); p.count("metrics") != metrics+1 || len(f) != 3 || f[2].Capture != "screenshot" {
			t.Fatalf("the slot after the resizes read the metrics %d times and sent %+v, want one capture sent",
				p.count("metrics")-metrics, f[2:])
		}
		p.do(map[string]any{"op": "cdp_resized", "times": 2})
		if p.count("metrics") != metrics+1 {
			t.Errorf("resizes while the captures run took %d captures of their own, want none",
				p.count("metrics")-metrics-1)
		}
	})
}

// A CAPTURE OF A PAGE RESIZED OR ZOOMED IS SENT THOUGH ITS BYTES ARE ALIKE: the
// page's device size, or its scale, changes between two captures of the same
// bytes, and the second is sent with the page's new size and scale, which the
// panel maps clicks with, where its bytes alone would have it unsent; the
// capture after it, alike in all three, starts the screencast. On the
// probe's clock, on each Node.
//
// Mutation: compare a capture's bytes alone.
func TestACaptureOfAPageResizedOrZoomedIsSentThoughItsBytesAreAlike(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, tc := range []struct {
			what          string
			width, height int
			scale         float64
		}{{"resized", 2560, 1600, 1}, {"zoomed", 1280, 800, 2}} {
			p := screenOn(t, env, browser.WatchFPS)
			slot := 1000 / browser.WatchFPS
			p.ack(1)
			p.do(map[string]any{"op": "cdp_viewport", "width": tc.width, "height": tc.height, "scale": tc.scale})
			p.advance(slot)
			f := p.forwarded()
			if len(f) != 2 || f[1].Capture != "screenshot" || f[1].DeviceWidth != tc.width ||
				f[1].DeviceHeight != tc.height || f[1].PageScale != tc.scale || p.count("started") != 0 {
				t.Fatalf("a page %s under the same bytes sent %+v and started %d screencasts, want its capture sent, "+
					"%d by %d at scale %g", tc.what, f[1:], p.count("started"), tc.width, tc.height, tc.scale)
			}
			p.ack(2)
			p.advance(slot)
			if f := p.forwarded(); p.count("started") != 1 || len(f) != 3 || f[2].Capture != "screencast" {
				t.Errorf("the page %s and still, the screen started %d screencasts and sent %+v, want its start and "+
					"first frame", tc.what, p.count("started"), f[2:])
			}
		}
	})
}

// A FIRST FRAME THE HUB WOULD REFUSE IS DROPPED, THE PAGE STILL CAST: a
// start's first frame past frames.max_bytes, or one the hub would refuse,
// is acknowledged, logged and never sent, and the screencast stands: no
// stop, and no capture beside it. On the probe's clock, on each Node.
//
// Mutations, each red: send the first frame whatever its size; read a
// dropped first frame as a change.
func TestAFirstFrameTheHubWouldRefuseIsDroppedThePageStillCast(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, tc := range []struct{ what, jpeg, log string }{
			{"past the bound", b64(make([]byte, browser.MaxFrameBytes+1)), "frame_oversize"},
			{"the hub would refuse", b64([]byte("no JPEG")), "frame_dropped"},
		} {
			p := screenOn(t, env, browser.WatchFPS)
			p.do(map[string]any{"op": "cdp_shots", "shots_b64": []string{p.still}, "cast_b64": tc.jpeg})
			p.ack(1)
			p.advance(1000 / browser.WatchFPS)
			p.advance(10 * 1000 / browser.WatchFPS)
			logged := false
			for _, e := range p.last.of("logged") {
				logged = logged || e.Log == tc.log
			}
			if f := p.forwarded(); len(f) != 1 || p.count("started") != 1 || p.count("stopped") != 0 ||
				p.count("captured") != 2 || !p.last.acked("start1") || !logged {
				t.Errorf("a first frame %s: %d frames sent, %d starts, %d stops, %d captures, acknowledged %v, %s "+
					"logged %v; want it dropped, acknowledged and logged, and the page still cast", tc.what, len(f),
					p.count("started"), p.count("stopped"), p.count("captured"), p.last.acked("start1"), tc.log, logged)
			}
		}
	})
}

// A PAGE WHOSE CAPTURES PASS THE BOUND IS CAST AS IT WAS CAPTURED: a capture
// past frames.max_bytes is taken again at the oversize quality and scale,
// and sent where that fits; two such alike start the screencast at that
// quality and bounded by that capture's own size, so its first frame comes
// as the capture did: of a page at the frame's bound, the bound halved; of
// one smaller each way, 1000 by 700, that page halved, where the bound
// halved would fit it at 571 by 400. On the probe's clock, on each Node.
//
// Mutations, each red: start the screencast at the frame's own quality and
// bound; bound it by the frame's bound at the oversize scale.
func TestAPageWhoseCapturesPassTheBoundIsCastAsItWasCaptured(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, tc := range []struct{ width, height, castWidth, castHeight int }{
			{browser.MaxFrameWidth, browser.MaxFrameHeight, browser.MaxFrameWidth / 2, browser.MaxFrameHeight / 2},
			{1000, 700, 500, 350},
		} {
			p := screenOf(t, env, browser.WatchFPS, tc.width, tc.height)
			slot := 1000 / browser.WatchFPS
			big, small := b64(make([]byte, browser.MaxFrameBytes+1)), pictures(t, 1)[0]
			p.shots(big, small, big, small)
			p.ack(1)
			p.advance(slot)
			p.ack(2)
			p.advance(slot)
			f := p.forwarded()
			if len(f) != 3 || f[1].Capture != "screenshot" || f[1].SHA256 != sum(t, small) ||
				f[2].Capture != "screencast" || p.count("started") != 1 {
				t.Fatalf("a %d by %d page whose captures pass the bound sent %+v and started %d screencasts, want its "+
					"capture at the oversize pair, then the screencast's first frame", tc.width, tc.height, f[1:],
					p.count("started"))
			}
			captured := p.last.of("captured")
			if len(captured) != 5 {
				t.Fatalf("the page was captured %d times, want the opening capture and two pairs, each one past the "+
					"bound and its replacement", len(captured))
			}
			if clip, _ := captured[2].Params["clip"].(map[string]any); captured[2].Params["quality"] !=
				float64(live.OversizeQuality) || clip["scale"] != live.OversizeScale {
				t.Errorf("the capture replacing one past the bound was taken with %v, want quality %d at scale %g",
					captured[2].Params, live.OversizeQuality, live.OversizeScale)
			}
			want := map[string]any{"format": "jpeg", "quality": float64(live.OversizeQuality),
				"maxWidth": float64(tc.castWidth), "maxHeight": float64(tc.castHeight), "everyNthFrame": float64(1)}
			if got := p.last.of("started")[0].Params; !maps.Equal(got, want) {
				t.Errorf("a %d by %d page's screencast was started with %v, want %v", tc.width, tc.height, got, want)
			}
		}
	})
}

// A WATCH THAT ENDS STOPS WHATEVER RUNS, AND THE NEXT OPENS WITH A CAPTURE: a
// watch of off, the relay's going and the page in view closing each stop
// the screencast running then, and nothing is captured or sent after; a
// watch of on again opens with a capture, sent though it is alike the last,
// since a watcher may have been shown nothing of the page. On the probe's
// clock, on each Node.
//
// Mutations, each red: leave the screencast running once the watch ends;
// compare a run's opening capture with the run's before it.
func TestAWatchThatEndsStopsWhateverRunsAndTheNextOpensWithACapture(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		for i, end := range []map[string]any{
			{"op": "watch", "on": false, "fps": browser.WatchFPS}, {"op": "relay_gone"}, {"op": "page_closed"},
		} {
			p.do(end)
			captured, sent := p.count("captured"), len(p.forwarded())
			p.advance(5 * slot)
			if p.count("stopped") != i+1 || p.count("captured") != captured || len(p.forwarded()) != sent {
				t.Fatalf("after %v the screen stopped %d screencasts, then took %d captures and sent %d frames, want "+
					"its one stopped and nothing after", end["op"], p.count("stopped"), p.count("captured")-captured,
					len(p.forwarded())-sent)
			}
			if i == 2 {
				break
			}
			p.do(map[string]any{"op": "watch", "on": true, "fps": browser.WatchFPS})
			f := p.forwarded()
			if len(f) != sent+1 || f[sent].Capture != "screenshot" || f[sent].SHA256 != sum(t, p.still) {
				t.Fatalf("watched again after %v, the screen sent %+v, want its opening capture, alike the last",
					end["op"], f[sent:])
			}
			p.ack(f[sent].Seq)
			p.advance(slot)
			if f := p.forwarded(); p.count("started") != i+2 || len(f) != sent+2 || f[sent+1].Capture != "screencast" {
				t.Fatalf("the still page, watched again, started %d screencasts and sent %+v, want its next start "+
					"and first frame", p.count("started"), f[sent:])
			}
			p.ack(f[sent].Seq + 1)
		}
	})
}

// THE SCREEN STOPS WHEN ITS RELAY'S CONNECTION CLOSES WITHOUT A BYE: a relay
// dials the live view's own relay.sock, says hello and watches a page that
// keeps changing, and is sent a capture a slot; it acknowledges its last
// frame, so the next capture waits for its slot alone, and its connection
// closes with no bye, as a killed relay's does; once the live view is told,
// five slots pass with no capture and no screencast, where a screen still
// watched would capture the page for nobody. On the probe's clock and a page
// its session plays, on each Node: with the relay gone nothing reaches
// relay.sock, so no real browser's case can see what the screen does then.
//
// Mutation: leave the screen watched once the relay's connection closes.
func TestTheScreenStopsWhenItsRelaysConnectionClosesWithoutABye(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
		p := &screenProbe{t: t, probe: box.Probe(t)}
		changing := pictures(t, 12)
		p.do(map[string]any{"op": "live", "job": jobA, "shot_b64": changing[0]})
		p.shots(changing...)
		relay := box.DialRelay(t)
		if got := relay.Hello(helperOf(t, box), jobA); got.T != "hello" {
			t.Fatalf("the relay's hello was answered %s", got.Header)
		}
		relay.Watch(true, browser.WatchFPS)
		slot := 1000 / browser.WatchFPS
		f := frameOf(t, relay.Next("frame", "the opening capture", func(boxhelpertest.Record) bool { return true }))
		for range 3 {
			p.advance(slot)
			relay.Ack(f.Boot, f.Seq)
			next := frameOf(t, relay.Next("frame", "the capture due once its frame_ack came",
				func(boxhelpertest.Record) bool { return true }))
			if next.Capture != browser.CaptureScreenshot || next.Seq != f.Seq+1 {
				t.Fatalf("after frame %d's frame_ack the changing page was sent %+v, want its capture, frame %d", f.Seq,
					next, f.Seq+1)
			}
			f = next
		}
		relay.Ack(f.Boot, f.Seq)
		relay.Hangup()
		p.do(map[string]any{"op": "relay_closed"})
		metrics, captured, started := p.count("metrics"), p.count("captured"), p.count("started")
		p.advance(5 * slot)
		if p.count("metrics") != metrics || p.count("captured") != captured || p.count("started") != started {
			t.Errorf("five slots after the relay's connection closed, the screen read the page's metrics %d times, "+
				"captured it %d times and started %d screencasts, want none of each", p.count("metrics")-metrics,
				p.count("captured")-captured, p.count("started")-started)
		}
	})
}

// THE SCREEN LEAVES NO REJECTION UNHANDLED: with every call of its session
// failing, as a page's that is going, a change mid-screencast, captures
// that go on failing and its page closing, the screen logs each failure, a
// capture's once until one succeeds, and stops, and the probe sees no
// rejection nobody handled, which Playwright MCP would put in the model's
// next answer. On the probe's clock, on each Node.
//
// Mutations, each red: drop the catch from the acknowledgement to
// Chromium; log every failed capture.
func TestTheScreenLeavesNoRejectionUnhandled(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := screenOn(t, env, browser.WatchFPS)
		slot := p.cast()
		p.do(map[string]any{"op": "cdp_fail"})
		p.cdpFrame("c1")
		for range 3 {
			p.advance(slot)
		}
		a := p.do(map[string]any{"op": "page_closed"})
		failed := 0
		for _, e := range a.of("logged") {
			if e.Log == "screen_failed" {
				failed++
			}
		}
		if len(a.of("stopped")) != 1 || p.count("metrics") != 2+3 || failed != 3 {
			t.Errorf("the screen whose every call failed stopped %d times, tried %d captures and logged %d failures, "+
				"want one stop, three tries, and the acknowledgement, the stop and the first capture logged",
				len(a.of("stopped")), p.count("metrics")-2, failed)
		}
		if a.Unhandled != 0 {
			t.Errorf("the screen left %d rejections unhandled", a.Unhandled)
		}
	})
}

// A CAPTURE IS SCALED ONLY WHERE IT MUST BE: a page within the frame's bound
// is captured as it is shown, with no clip, so no device emulation runs;
// a page past it is clipped to its visual viewport and scaled to fit. On
// the probe's clock, on each Node.
//
// Mutation: clip every capture.
func TestACaptureIsScaledOnlyWhereItMustBe(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		for _, tc := range []struct {
			width, height int
			scale         float64
		}{{1280, 800, 0}, {2560, 1600, 0.5}} {
			p := screenOf(t, env, browser.WatchFPS, tc.width, tc.height)
			captured := p.last.of("captured")
			if len(captured) != 1 {
				t.Fatalf("a %d by %d page was captured %d times as its screen opened, want once", tc.width, tc.height,
					len(captured))
			}
			clip, clipped := captured[0].Params["clip"].(map[string]any)
			switch {
			case tc.scale == 0 && clipped:
				t.Errorf("a %d by %d page, within the bound, was captured with the clip %v, want none", tc.width,
					tc.height, clip)
			case tc.scale > 0 && (!clipped || clip["scale"] != tc.scale):
				t.Errorf("a %d by %d page was captured with the clip %v, want one at scale %g", tc.width, tc.height, clip,
					tc.scale)
			}
		}
	})
}
