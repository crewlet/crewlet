package browser_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
)

// refusedAs fails t unless err is an *browser.Invalid of a valid why, want,
// or, with want empty, unless err is nil.
func refusedAs(t *testing.T, what string, err error, want browser.Why) {
	t.Helper()
	var invalid *browser.Invalid
	switch {
	case want == "" && err != nil:
		t.Errorf("%s was refused (%v), want it taken", what, err)
	case want == "":
	case !errors.As(err, &invalid):
		t.Errorf("%s was answered %v, want it refused as %s", what, err, want)
	case invalid.Why != want || !invalid.Why.Valid():
		t.Errorf("%s was refused as %s (%v), want %s", what, invalid.Why, err, want)
	}
}

// encoded is a w by h JPEG as image/jpeg writes one: a baseline frame
// header, which no JFIF segment precedes.
func encoded(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, x%h, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: browser.FrameQuality}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// segments is each marker segment of a JPEG before its first scan, as the
// offset of its marker's 0xFF: a test's own walk, to rewrite one.
func segments(t *testing.T, frame []byte) []int {
	t.Helper()
	var at []int
	for i := 2; i+4 <= len(frame); {
		if frame[i] != 0xff {
			t.Fatalf("no marker at %d", i)
		}
		at = append(at, i)
		if frame[i+1] == 0xda {
			return at
		}
		i += 2 + segmentLength(frame, i)
	}
	t.Fatal("no scan")
	return nil
}

// segmentLength is the length the segment whose marker is at i states, its
// two length bytes included.
func segmentLength(frame []byte, i int) int {
	return int(frame[i+2])<<8 | int(frame[i+3])
}

// withFrameHeader is frame with its frame header's marker made marker.
func withFrameHeader(t *testing.T, frame []byte, marker byte) []byte {
	t.Helper()
	out := bytes.Clone(frame)
	for _, i := range segments(t, out) {
		if out[i+1] == 0xc0 {
			out[i+1] = marker
			return out
		}
	}
	t.Fatal("no baseline frame header")
	return nil
}

// withoutFrameHeader is frame with its frame header left out.
func withoutFrameHeader(t *testing.T, frame []byte) []byte {
	t.Helper()
	for _, i := range segments(t, frame) {
		if frame[i+1] == 0xc0 {
			end := i + 2 + segmentLength(frame, i)
			return slices.Concat(frame[:i], frame[end:])
		}
	}
	t.Fatal("no baseline frame header")
	return nil
}

// withMetadataAhead is frame with app segments of size bytes each, n of
// them, between its start of image and the rest, as an encoder's metadata
// would sit.
func withMetadataAhead(frame []byte, n, size int) []byte {
	out := bytes.Clone(frame[:2])
	for range n {
		out = append(out, 0xff, 0xe1, byte((size+2)>>8), byte(size+2))
		out = append(out, bytes.Repeat([]byte{'m'}, size)...)
	}
	return append(out, frame[2:]...)
}

// meta is frame metadata within every bound, for a w by h JPEG of n bytes.
func meta(w, h, n int) browser.FrameMeta {
	return browser.FrameMeta{V: 1, Boot: "0123456789abcdef", Seq: 7, Tab: "t3", Capture: browser.CaptureScreencast,
		AtMS: 1764000000000, Width: w, Height: h, DeviceWidth: 1280, DeviceHeight: 800, OffsetTop: 0, PageScale: 1,
		Bytes: n}
}

// take is a frame as the hub reads one: its metadata, then its bytes.
func take(t *testing.T, m browser.FrameMeta, frame []byte) error {
	t.Helper()
	header, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := browser.ParseFrameMeta(string(header), len(frame))
	if err != nil {
		return err
	}
	return browser.CheckJPEG(frame, got)
}

// A FRAME IS TAKEN ONLY WHERE ITS BYTES ARE THE JPEG ITS METADATA NAMES: a
// start and an end of image, and a frame header image/jpeg reads within the
// first 64 KiB, baseline or progressive, of the metadata's size; no pixel
// decoded. Arithmetic coding and lossless frames, a PNG, a JPEG with its end,
// its frame header or its size wrong, and one of 1281 columns are refused.
//
// Mutations, each red: skip the size check; read the header past 64 KiB; read
// the whole frame for its header.
func TestAFrameIsTakenOnlyWhereItsBytesAreTheJPEGItsMetadataNames(t *testing.T) {
	t.Parallel()
	frame := encoded(t, 320, 200)
	var pngFrame bytes.Buffer
	if err := png.Encode(&pngFrame, image.NewGray(image.Rect(0, 0, 320, 200))); err != nil {
		t.Fatal(err)
	}
	wide := encoded(t, browser.MaxFrameWidth+1, browser.MaxFrameHeight)
	late := withMetadataAhead(frame, 2, 40_000)
	for _, tc := range []struct {
		name  string
		frame []byte
		w, h  int
		want  browser.Why
	}{
		{name: "a baseline frame", frame: frame, w: 320, h: 200},
		{name: "a progressive frame", frame: withFrameHeader(t, frame, 0xc2), w: 320, h: 200},
		{name: "a frame header behind 60 KB of metadata", frame: withMetadataAhead(frame, 1, 60_000), w: 320, h: 200},
		{name: "a frame header past 64 KiB", frame: late, w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "an arithmetic-coded frame", frame: withFrameHeader(t, frame, 0xc9), w: 320, h: 200,
			want: browser.WhyNotJPEG},
		{name: "a lossless frame", frame: withFrameHeader(t, frame, 0xc3), w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "no frame header", frame: withoutFrameHeader(t, frame), w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "no start of image", frame: frame[2:], w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "no end of image", frame: frame[:len(frame)-2], w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "a PNG", frame: pngFrame.Bytes(), w: 320, h: 200, want: browser.WhyNotJPEG},
		{name: "a JPEG of another size", frame: frame, w: 320, h: 199, want: browser.WhyDimensions},
		{name: "a frame of 1281 columns", frame: wide, w: browser.MaxFrameWidth + 1, h: browser.MaxFrameHeight,
			want: browser.WhyMetadata},
	} {
		refusedAs(t, tc.name, take(t, meta(tc.w, tc.h, len(tc.frame)), tc.frame), tc.want)
	}
	if len(late) <= 64<<10 || len(late) > browser.MaxFrameBytes {
		t.Fatalf("the frame whose header lies past 64 KiB is %d bytes: it tests nothing", len(late))
	}
}

// FRAME METADATA OUTSIDE ITS BOUNDS IS REFUSED, NEVER CLAMPED: each field is
// taken at each edge as sent and refused one past it, as is a byte count that
// is not the body's, a capture neither kind, a boot or tab of another form,
// a header past its bound or of a later version; a key this build does not
// declare is ignored, since the metadata is a report.
//
// Mutations, each red: clamp page_scale; take v 2; refuse an undeclared key.
func TestFrameMetadataOutsideItsBoundsIsRefusedNeverClamped(t *testing.T) {
	t.Parallel()
	const n = 4096
	for _, tc := range []struct {
		name   string
		change func(*browser.FrameMeta)
		bytes  int
		want   browser.Why
	}{
		{"within every bound", func(*browser.FrameMeta) {}, n, ""},
		{"a width of 1", func(m *browser.FrameMeta) { m.Width = 1 }, n, ""},
		{"a width of 0", func(m *browser.FrameMeta) { m.Width = 0 }, n, browser.WhyMetadata},
		{"a width at its bound", func(m *browser.FrameMeta) { m.Width = browser.MaxFrameWidth }, n, ""},
		{"a width past it", func(m *browser.FrameMeta) { m.Width = browser.MaxFrameWidth + 1 }, n, browser.WhyMetadata},
		{"a height of 0", func(m *browser.FrameMeta) { m.Height = 0 }, n, browser.WhyMetadata},
		{"a height at its bound", func(m *browser.FrameMeta) { m.Height = browser.MaxFrameHeight }, n, ""},
		{"a height past it", func(m *browser.FrameMeta) { m.Height = browser.MaxFrameHeight + 1 }, n,
			browser.WhyMetadata},
		{"a device width of 0", func(m *browser.FrameMeta) { m.DeviceWidth = 0 }, n, browser.WhyMetadata},
		{"a device width at its bound", func(m *browser.FrameMeta) { m.DeviceWidth = browser.MaxDeviceSize }, n, ""},
		{"a device width past it", func(m *browser.FrameMeta) { m.DeviceWidth = browser.MaxDeviceSize + 1 }, n,
			browser.WhyMetadata},
		{"a device height of 0", func(m *browser.FrameMeta) { m.DeviceHeight = 0 }, n, browser.WhyMetadata},
		{"a device height past its bound", func(m *browser.FrameMeta) { m.DeviceHeight = browser.MaxDeviceSize + 1 },
			n, browser.WhyMetadata},
		{"an offset of -1", func(m *browser.FrameMeta) { m.OffsetTop = -1 }, n, browser.WhyMetadata},
		{"an offset at its bound", func(m *browser.FrameMeta) { m.OffsetTop = browser.MaxDeviceSize }, n, ""},
		{"an offset past it", func(m *browser.FrameMeta) { m.OffsetTop = browser.MaxDeviceSize + 1 }, n,
			browser.WhyMetadata},
		{"a page scale at its least", func(m *browser.FrameMeta) { m.PageScale = browser.MinPageScale }, n, ""},
		{"a page scale below it", func(m *browser.FrameMeta) { m.PageScale = 0.09 }, n, browser.WhyMetadata},
		{"a page scale at its most", func(m *browser.FrameMeta) { m.PageScale = browser.MaxPageScale }, n, ""},
		{"a page scale past it", func(m *browser.FrameMeta) { m.PageScale = 10.01 }, n, browser.WhyMetadata},
		{"a seq of 0", func(m *browser.FrameMeta) { m.Seq = 0 }, n, browser.WhyMetadata},
		{"an instant before 1970", func(m *browser.FrameMeta) { m.AtMS = -1 }, n, browser.WhyMetadata},
		{"a byte count the body is not", func(*browser.FrameMeta) {}, n + 1, browser.WhyMetadata},
		{"a body past its bound", func(m *browser.FrameMeta) { m.Bytes = browser.MaxFrameBytes + 1 },
			browser.MaxFrameBytes + 1, browser.WhyMetadata},
		{"a capture neither kind", func(m *browser.FrameMeta) { m.Capture = "batch" }, n, browser.WhyMetadata},
		{"an upper-case boot", func(m *browser.FrameMeta) { m.Boot = "0123456789ABCDEF" }, n, browser.WhyMetadata},
		{"a tab of ten digits", func(m *browser.FrameMeta) { m.Tab = "t1234567890" }, n, browser.WhyMetadata},
		{"a tab of nine", func(m *browser.FrameMeta) { m.Tab = "t123456789" }, n, ""},
		{"a later version", func(m *browser.FrameMeta) { m.V = 2 }, n, browser.WhyMetadata},
		{"no version", func(m *browser.FrameMeta) { m.V = 0 }, n, browser.WhyMetadata},
	} {
		sent := meta(320, 200, n)
		tc.change(&sent)
		header, err := json.Marshal(sent)
		if err != nil {
			t.Fatal(err)
		}
		got, err := browser.ParseFrameMeta(string(header), tc.bytes)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && got != sent {
			t.Errorf("%s was read as %+v, want it as sent, %+v", tc.name, got, sent)
		}
	}
	sent := meta(320, 200, n)
	header, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	withKey := strings.Replace(string(header), "{", `{"later":{"epoch":4,"seq":2},`, 1)
	if got, err := browser.ParseFrameMeta(withKey, n); err != nil || got != sent {
		t.Errorf("metadata with a key this build does not declare was read as %+v (%v), want %+v", got, err, sent)
	}
	long := strings.Replace(string(header), "{", `{"pad":"`+strings.Repeat("x", browser.MaxFrameMetaBytes)+`",`, 1)
	_, err = browser.ParseFrameMeta(long, n)
	refusedAs(t, "metadata past its bound", err, browser.WhyMetadata)
	_, err = browser.ParseFrameMeta("[1]", n)
	refusedAs(t, "metadata that is no object", err, browser.WhyMetadata)
}

// A FRAME'S BATCH TAG IS HELD TO ITS BOUNDS: a tag naming an epoch from 1, 1
// to browser.MaxTagBatches seqs rising from 1 to browser.MaxBatchSeq and a
// box_ms from 0 to browser.MaxLatencyMS is read as sent, and one outside any
// of them refuses the frame, why metadata, never taken untagged; an untagged
// frame, or one tagged null, is taken; a tagged header read as an older build
// reads one, its struct naming no batch, reads every other field the same, so
// a tag reaching an older hub is ignored; and the widest tagged header a box
// writes, its page scale in 17 significant digits, stays under the 700 bytes
// MaxFrameMetaBytes' comment counts. Mutations, each red: accept a box_ms of
// 60,001, a seq past MaxBatchSeq, one at or below the one before it, no seq,
// or seventeen.
func TestAFramesBatchTagIsHeldToItsBounds(t *testing.T) {
	t.Parallel()
	const n = 4096
	// full is as many seqs as a tag lists, the last newest.
	full := func(newest int64) []int64 {
		seqs := make([]int64, browser.MaxTagBatches)
		for i := range seqs {
			seqs[i] = newest - int64(len(seqs)-1-i)
		}
		return seqs
	}
	for _, tc := range []struct {
		name string
		tag  *browser.BatchTag
		want browser.Why
	}{
		{"untagged", nil, ""},
		{"a tag at its least", &browser.BatchTag{Epoch: 1, Seqs: []int64{1}, BoxMS: 0}, ""},
		{"a tag at its most", &browser.BatchTag{Epoch: math.MaxInt64, Seqs: full(browser.MaxBatchSeq),
			BoxMS: browser.MaxLatencyMS}, ""},
		{"seqs apart", &browser.BatchTag{Epoch: 2, Seqs: []int64{1, 3, browser.MaxBatchSeq}, BoxMS: 10}, ""},
		{"an epoch of 0", &browser.BatchTag{Epoch: 0, Seqs: []int64{1}, BoxMS: 10}, browser.WhyMetadata},
		{"seqs null", &browser.BatchTag{Epoch: 1, BoxMS: 10}, browser.WhyMetadata},
		{"no seq", &browser.BatchTag{Epoch: 1, Seqs: []int64{}, BoxMS: 10}, browser.WhyMetadata},
		{"a seq of 0", &browser.BatchTag{Epoch: 1, Seqs: []int64{0, 1}, BoxMS: 10}, browser.WhyMetadata},
		{"a seq named twice", &browser.BatchTag{Epoch: 1, Seqs: []int64{3, 3}, BoxMS: 10}, browser.WhyMetadata},
		{"a seq below the one before", &browser.BatchTag{Epoch: 1, Seqs: []int64{4, 3}, BoxMS: 10},
			browser.WhyMetadata},
		{"a seq past MaxBatchSeq", &browser.BatchTag{Epoch: 1, Seqs: []int64{1, browser.MaxBatchSeq + 1}, BoxMS: 10},
			browser.WhyMetadata},
		{"seventeen seqs", &browser.BatchTag{Epoch: 1, Seqs: append([]int64{1}, full(90)...), BoxMS: 10},
			browser.WhyMetadata},
		{"a box_ms below 0", &browser.BatchTag{Epoch: 1, Seqs: []int64{1}, BoxMS: -1}, browser.WhyMetadata},
		{"a box_ms of 60,001", &browser.BatchTag{Epoch: 1, Seqs: []int64{1}, BoxMS: browser.MaxLatencyMS + 1},
			browser.WhyMetadata},
	} {
		sent := meta(320, 200, n)
		sent.Batch = tc.tag
		header, err := json.Marshal(sent)
		if err != nil {
			t.Fatal(err)
		}
		got, err := browser.ParseFrameMeta(string(header), n)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && !reflect.DeepEqual(got, sent) {
			t.Errorf("%s was read as %+v with tag %+v, want it as sent", tc.name, got, got.Batch)
		}
	}
	tagged := meta(320, 200, n)
	tagged.Batch = &browser.BatchTag{Epoch: 4, Seqs: []int64{7, 9}, BoxMS: 87}
	header, err := json.Marshal(tagged)
	if err != nil {
		t.Fatal(err)
	}
	null := strings.Replace(string(header), `"batch":{"epoch":4,"seqs":[7,9],"box_ms":87}`, `"batch":null`, 1)
	if got, err := browser.ParseFrameMeta(null, n); err != nil || got.Batch != nil {
		t.Errorf("a frame tagged null was read as tagged %+v (%v), want it taken untagged", got.Batch, err)
	}
	type older struct {
		V            int     `json:"v"`
		Boot         string  `json:"boot"`
		Seq          int64   `json:"seq"`
		Tab          string  `json:"tab"`
		Capture      string  `json:"capture"`
		AtMS         int64   `json:"at_ms"`
		Width        int     `json:"width"`
		Height       int     `json:"height"`
		DeviceWidth  int     `json:"device_width"`
		DeviceHeight int     `json:"device_height"`
		OffsetTop    int     `json:"offset_top"`
		PageScale    float64 `json:"page_scale"`
		Bytes        int     `json:"bytes"`
	}
	var old older
	untagged := tagged
	untagged.Batch = nil
	want, err := json.Marshal(untagged)
	if err != nil {
		t.Fatal(err)
	}
	var plain older
	if err := errors.Join(json.Unmarshal(header, &old), json.Unmarshal(want, &plain)); err != nil || old != plain {
		t.Errorf("an older reader read the tagged header as %+v (%v), want it as the untagged %+v", old, err, plain)
	}
	// A page scale as Chromium hands it over: the float just above 0.3, which
	// JSON writes as 0.30000000000000004, the most characters one from 0.1 to
	// 10 takes; a constant 0.1 + 0.2 would fold to 0.3.
	widest := browser.FrameMeta{V: 1, Boot: "0123456789abcdef", Seq: 1<<53 - 1, Tab: "t999999999",
		Capture: browser.CaptureScreenshot, AtMS: 1<<53 - 1, Width: browser.MaxFrameWidth,
		Height: browser.MaxFrameHeight, DeviceWidth: browser.MaxDeviceSize, DeviceHeight: browser.MaxDeviceSize,
		OffsetTop: browser.MaxDeviceSize, PageScale: math.Nextafter(0.3, 1), Bytes: browser.MaxFrameBytes,
		Batch: &browser.BatchTag{Epoch: 1<<53 - 1, Seqs: full(browser.MaxBatchSeq), BoxMS: browser.MaxLatencyMS}}
	if raw, err := json.Marshal(widest); err != nil || len(raw) >= 700 || len(raw) > browser.MaxFrameMetaBytes {
		t.Errorf("the widest tagged header a box writes takes %d bytes (%v), want under 700", len(raw), err)
	}
}

// A TAG TAKES IN THE BATCHES OF A FRAME NOBODY WAS HANDED: the tag of the
// frame handed on in its place lists that frame's batches before its own, the
// newest browser.MaxTagBatches of them all, at its own box_ms; an untagged one
// takes the whole tag; and a tag of another epoch, or one whose batches do not
// all come before, which a frame handed on already passed, adds nothing.
// Neither tag is changed, since the frames that carry them are shared.
// Mutations, each red: leave the older out; take the older's box_ms; keep the
// oldest; take in another epoch's, or a batch twice; append in place.
func TestATagTakesInTheBatchesOfAFrameNobodyWasHanded(t *testing.T) {
	t.Parallel()
	tag := func(epoch, box int64, seqs ...int64) *browser.BatchTag {
		// ROOM PAST ITS LAST, so a list built in place would write into it.
		return &browser.BatchTag{Epoch: epoch, Seqs: append(make([]int64, 0, 2*browser.MaxTagBatches), seqs...),
			BoxMS: box}
	}
	for _, tc := range []struct {
		name            string
		tag, last, want *browser.BatchTag
	}{
		{"neither tagged", nil, nil, nil},
		{"nothing before", tag(2, 40, 7), nil, tag(2, 40, 7)},
		{"untagged after a tag", nil, tag(2, 90, 3, 5), tag(2, 90, 3, 5)},
		{"a tag after a tag", tag(2, 40, 7, 8), tag(2, 90, 3, 5), tag(2, 40, 3, 5, 7, 8)},
		{"another epoch's", tag(3, 40, 7), tag(2, 90, 3), tag(3, 40, 7)},
		{"one already taken in", tag(2, 40, 3, 5, 7), tag(2, 90, 3, 5), tag(2, 40, 3, 5, 7)},
		{"past MaxTagBatches", tag(2, 40, 17, 18), tag(2, 90, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16),
			tag(2, 40, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18)},
	} {
		was := [2]string{fmt.Sprintf("%+v", tc.tag), fmt.Sprintf("%+v", tc.last)}
		got := tc.tag.After(tc.last)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the tag lists %+v, want %+v", tc.name, got, tc.want)
		}
		if now := [2]string{fmt.Sprintf("%+v", tc.tag), fmt.Sprintf("%+v", tc.last)}; now != was {
			t.Errorf("%s: the tags were changed from %v to %v", tc.name, was, now)
		}
		if got != nil && got != tc.tag && got != tc.last {
			for _, own := range []*browser.BatchTag{tc.tag, tc.last} {
				if past := own.Seqs[:cap(own.Seqs)]; slices.ContainsFunc(past[len(own.Seqs):],
					func(seq int64) bool { return seq != 0 }) {
					t.Errorf("%s: the list was built in place, past a tag's own: %v", tc.name, past)
				}
			}
		}
	}
}

// state is a state within every bound, of tabs.
func state(tabs ...browser.Tab) browser.State {
	return browser.State{V: 1, Boot: "0123456789abcdef", Rev: 3, Running: browser.RunStateRunning, Tabs: tabs}
}

// tab is a tab within every bound, id.
func tab(id string, front bool) browser.Tab {
	return browser.Tab{ID: id, Title: "Example", URL: "https://example.com/", Front: front}
}

// parsed is s as the hub reads it, sent as JSON.
func parsed(t *testing.T, s browser.State) (browser.State, error) {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return browser.ParseState(body)
}

// A STATE IS REFUSED WHOLE, NEVER TRIMMED: past any bound, a box's state is
// refused, and one within them is read as sent: a 33rd tab, a tab id named
// twice, two tabs in front, a title of 201 characters with its controls
// aside, an address of 2,049 bytes, an id or boot of another form, a browser
// absent, a later version or a body past 64 KiB are refused; no tab, tabs
// with none in front, and a title of 200 characters holding controls are
// taken, and a key this build does not declare is ignored.
//
// Mutations, each red: truncate titles; require one tab in front; count
// controls as characters; take a tab id twice.
func TestAStateIsRefusedWholeNeverTrimmed(t *testing.T) {
	t.Parallel()
	tabs := func(n int) []browser.Tab {
		out := make([]browser.Tab, n)
		for i := range out {
			out[i] = tab(fmt.Sprintf("t%d", i+1), i == 0)
		}
		return out
	}
	withControls := strings.Repeat("a", browser.MaxTitleChars) + "\u0007\u009b\n\u007f"
	longTitle := tab("t1", true)
	longTitle.Title = strings.Repeat("é", browser.MaxTitleChars+1)
	held := tab("t1", true)
	held.Title = withControls
	longURL := tab("t1", true)
	longURL.URL = "https://example.com/" + strings.Repeat("a", browser.MaxURLBytes-len("https://example.com/")+1)
	atURL := tab("t1", true)
	atURL.URL = "https://example.com/" + strings.Repeat("a", browser.MaxURLBytes-len("https://example.com/"))
	for _, tc := range []struct {
		name string
		s    browser.State
		want browser.Why
	}{
		{"no tab", state(), ""},
		{"tabs with none in front", state(tab("t1", false), tab("t2", false)), ""},
		{"32 tabs", state(tabs(browser.MaxTabs)...), ""},
		{"a title of 200 characters holding controls", state(held), ""},
		{"an address at its bound", state(atURL), ""},
		{"a 33rd tab", state(tabs(browser.MaxTabs + 1)...), browser.WhyState},
		{"a tab id named twice", state(tab("t1", true), tab("t2", false), tab("t1", false)), browser.WhyState},
		{"two tabs in front", state(tab("t1", true), tab("t2", true)), browser.WhyState},
		{"a title of 201 characters", state(longTitle), browser.WhyState},
		{"an address of 2,049 bytes", state(longURL), browser.WhyState},
		{"a tab id of another form", state(tab("tab1", true)), browser.WhyState},
		{"a tab id of ten digits", state(tab("t1234567890", true)), browser.WhyState},
		{"a browser absent", func() browser.State { s := state(); s.Running = "absent"; return s }(), browser.WhyState},
		{"a boot of another form", func() browser.State { s := state(); s.Boot = "0123"; return s }(), browser.WhyState},
		{"a rev of 0", func() browser.State { s := state(); s.Rev = 0; return s }(), browser.WhyState},
		{"a later version", func() browser.State { s := state(); s.V = 2; return s }(), browser.WhyState},
	} {
		got, err := parsed(t, tc.s)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && !equalStates(got, tc.s) {
			t.Errorf("%s was read as %+v, want it as sent", tc.name, got)
		}
	}
	body, err := json.Marshal(state(tab("t1", true)))
	if err != nil {
		t.Fatal(err)
	}
	withKey := strings.Replace(string(body), "{", `{"later":{"of":"a later build"},`, 1)
	if got, err := browser.ParseState([]byte(withKey)); err != nil || !equalStates(got, state(tab("t1", true))) {
		t.Errorf("a state with a key this build does not declare was read as %+v (%v)", got, err)
	}
	padded := strings.Replace(string(body), "{", `{"pad":"`+strings.Repeat("x", browser.MaxStateBytes)+`",`, 1)
	_, err = browser.ParseState([]byte(padded))
	refusedAs(t, "a state past 64 KiB", err, browser.WhyState)
}

// equalStates reports whether a and b say the same, no tab or dialog and none
// listed alike.
func equalStates(a, b browser.State) bool {
	return a.V == b.V && a.Boot == b.Boot && a.Rev == b.Rev && a.Running == b.Running &&
		slices.Equal(a.Tabs, b.Tabs) && slices.Equal(a.Dialogs, b.Dialogs) &&
		(a.FileChooser == nil) == (b.FileChooser == nil) && (a.FileChooser == nil || *a.FileChooser == *b.FileChooser) &&
		(a.Select == nil) == (b.Select == nil) && (a.Select == nil || a.Select.ID == b.Select.ID &&
		a.Select.Tab == b.Select.Tab && a.Select.Cut == b.Select.Cut && slices.Equal(a.Select.Options, b.Select.Options)) &&
		(a.Hold == nil) == (b.Hold == nil) && (a.Hold == nil || *a.Hold == *b.Hold)
}

// A STATE'S DIALOGS, SELECT AND FILE CHOOSER ARE HELD TO THEIR BOUNDS: taken
// as sent within them are a dialog of each type, four at once, a message of
// 1,000 characters whatever its bytes, a default of 200, a file chooser, and
// a select of 500 options, values of 256 bytes and labels of 200 characters,
// its id of nine digits, or of no option; refused whole are a fifth dialog,
// an id named twice or of another form, a tab the state does not list, a type
// no page opens, each length one past its bound, and a message of 1,000
// characters and a line feed. Nothing names none alike, null or left out.
//
// Mutations, each red: drop the tab check; count the message's bytes; count a
// value's characters; count a label's bytes.
func TestAStatesDialogsSelectAndFileChooserAreHeldToTheirBounds(t *testing.T) {
	t.Parallel()
	dialog := func(id, tab string, kind browser.DialogType) browser.Dialog {
		return browser.Dialog{ID: id, Tab: tab, Type: kind, Message: "Leave this page?"}
	}
	asking := func(dialogs []browser.Dialog, chooser *browser.FileChooser) browser.State {
		s := state(tab("t1", true), tab("t2", false), tab("t3", false), tab("t4", false), tab("t5", false))
		s.Dialogs, s.FileChooser = dialogs, chooser
		return s
	}
	with := func(d browser.Dialog, change func(*browser.Dialog)) []browser.Dialog {
		change(&d)
		return []browser.Dialog{d}
	}
	offering := func(change func(*browser.Select)) browser.State {
		options := make([]browser.Option, browser.MaxSelectOptions)
		for i := range options {
			options[i] = browser.Option{Value: strconv.Itoa(i), Label: "Option", Selected: i == 1, Disabled: i == 2}
		}
		options[7].Value = strings.Repeat("é", browser.MaxOptionValueBytes/2)
		options[499].Label = strings.Repeat("ü", browser.MaxTitleChars)
		s := browser.Select{ID: "s1", Tab: "t5", Cut: true, Options: options}
		change(&s)
		state := asking(nil, nil)
		state.Select = &s
		return state
	}
	four := []browser.Dialog{dialog("d1", "t1", browser.DialogAlert), dialog("d2", "t2", browser.DialogConfirm),
		dialog("d3", "t3", browser.DialogPrompt), dialog("d4", "t4", browser.DialogBeforeUnload)}
	alert := dialog("d1", "t1", browser.DialogAlert)
	for _, tc := range []struct {
		name string
		s    browser.State
		want browser.Why
	}{
		{"no dialog and no file chooser", asking(nil, nil), ""},
		{"a dialog of each type", asking(four, nil), ""},
		{"a message of 1,000 characters of two bytes each", asking(with(alert, func(d *browser.Dialog) {
			d.Message, d.Cut = strings.Repeat("é", browser.MaxDialogMessageChars), true
		}), nil), ""},
		{"a message of 1,000 characters on lines, holding other controls", asking(with(alert, func(d *browser.Dialog) {
			d.Message = strings.Repeat("a\n", browser.MaxDialogMessageChars/2) + "\u0007\u009b\r\u007f"
		}), nil), ""},
		{"a prompt's default of 200 characters", asking(with(alert, func(d *browser.Dialog) {
			d.Type, d.Default = browser.DialogPrompt, strings.Repeat("é", browser.MaxTitleChars)
		}), nil), ""},
		{"a file chooser on a tab the state lists", asking(nil, &browser.FileChooser{Tab: "t5", Multiple: true}), ""},
		{"a fifth dialog", asking(append(slices.Clone(four), dialog("d5", "t5", browser.DialogAlert)), nil),
			browser.WhyState},
		{"a dialog id named twice", asking([]browser.Dialog{alert, dialog("d1", "t2", browser.DialogAlert)}, nil),
			browser.WhyState},
		{"a dialog id of another form", asking(with(alert, func(d *browser.Dialog) { d.ID = "t1" }), nil),
			browser.WhyState},
		{"a dialog id of ten digits", asking(with(alert, func(d *browser.Dialog) { d.ID = "d1234567890" }), nil),
			browser.WhyState},
		{"a dialog on a tab the state does not list", asking(with(alert, func(d *browser.Dialog) { d.Tab = "t6" }),
			nil), browser.WhyState},
		{"a type no page opens", asking(with(alert, func(d *browser.Dialog) { d.Type = "print" }), nil),
			browser.WhyState},
		{"no type", asking(with(alert, func(d *browser.Dialog) { d.Type = "" }), nil), browser.WhyState},
		{"a message of 1,001 characters", asking(with(alert, func(d *browser.Dialog) {
			d.Message = strings.Repeat("a", browser.MaxDialogMessageChars+1)
		}), nil), browser.WhyState},
		{"a message of 1,000 characters and a line feed", asking(with(alert, func(d *browser.Dialog) {
			d.Message = strings.Repeat("a", browser.MaxDialogMessageChars) + "\n"
		}), nil), browser.WhyState},
		{"a default of 201 characters", asking(with(alert, func(d *browser.Dialog) {
			d.Type, d.Default = browser.DialogPrompt, strings.Repeat("a", browser.MaxTitleChars+1)
		}), nil), browser.WhyState},
		{"a file chooser on a tab the state does not list", asking(nil, &browser.FileChooser{Tab: "t6"}),
			browser.WhyState},
		{"a select of 500 options at their bounds", offering(func(s *browser.Select) {}), ""},
		{"a select of no option, its id of nine digits", offering(func(s *browser.Select) {
			s.ID, s.Options = "s123456789", nil
		}), ""},
		{"a select on a tab the state does not list", offering(func(s *browser.Select) { s.Tab = "t6" }),
			browser.WhyState},
		{"a select's id of another form", offering(func(s *browser.Select) { s.ID = "d1" }), browser.WhyState},
		{"a select's id of ten digits", offering(func(s *browser.Select) { s.ID = "s1234567890" }),
			browser.WhyState},
		{"a 501st option", offering(func(s *browser.Select) {
			s.Options = append(s.Options, browser.Option{Value: "x", Label: "x"})
		}), browser.WhyState},
		{"a value of 257 bytes in 129 characters", offering(func(s *browser.Select) {
			s.Options[7].Value += "v"
		}), browser.WhyState},
		{"a label of 201 characters", offering(func(s *browser.Select) {
			s.Options[499].Label = strings.Repeat("l", browser.MaxTitleChars+1)
		}), browser.WhyState},
	} {
		got, err := parsed(t, tc.s)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && !equalStates(got, tc.s) {
			t.Errorf("%s was read as %+v, want it as sent", tc.name, got)
		}
	}
	body, err := json.Marshal(asking(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	unsaid := string(body)
	for _, null := range []string{`"dialogs":null,`, `"file_chooser":null,`, `"select":null,`} {
		if !strings.Contains(unsaid, null) {
			t.Fatalf("a state of none says %s, want %s", unsaid, null)
		}
		unsaid = strings.Replace(unsaid, null, "", 1)
	}
	got, err := browser.ParseState([]byte(unsaid))
	if err != nil || got.Dialogs != nil || got.FileChooser != nil || got.Select != nil {
		t.Errorf("a state saying nothing of dialogs, a select or a file chooser was read as %+v %+v %+v (%v), "+
			"want none", got.Dialogs, got.FileChooser, got.Select, err)
	}
	for _, kind := range browser.DialogTypes() {
		if !kind.Valid() {
			t.Errorf("the dialog type %q is listed and not valid", kind)
		}
	}
}

// A STATE'S HOLD IS READ INTO CLOSED VALUES: the box's word on the hold it
// keeps is taken whole, arming or held, for a job its lower-case UUID names
// at an epoch of at least 1, and none is none whether it says null or nothing;
// a phase this build does not know, an epoch of 0 or below, and a job that is
// no lower-case UUID each refuse the whole state, since the seat's holder
// counts idle from it.
//
// Mutations, each red: take an unknown phase; take epoch 0; take any job.
func TestAStatesHoldIsReadIntoClosedValues(t *testing.T) {
	t.Parallel()
	const job = "0b7c9c2e-4a51-4a8e-9a43-3c1d2f5e6a7b"
	held := func(h browser.StateHold) browser.State { s := state(tab("t1", true)); s.Hold = &h; return s }
	for _, tc := range []struct {
		name string
		s    browser.State
		want browser.Why
	}{
		{"no hold", state(tab("t1", true)), ""},
		{"a hold arming", held(browser.StateHold{Job: job, Epoch: 1, Phase: browser.HoldArming}), ""},
		{"a hold held", held(browser.StateHold{Job: job, Epoch: 1 << 62, Phase: browser.HoldHeld}), ""},
		{"an unknown phase", held(browser.StateHold{Job: job, Epoch: 1, Phase: "paused"}), browser.WhyState},
		{"no phase", held(browser.StateHold{Job: job, Epoch: 1}), browser.WhyState},
		{"epoch 0", held(browser.StateHold{Job: job, Epoch: 0, Phase: browser.HoldHeld}), browser.WhyState},
		{"a negative epoch", held(browser.StateHold{Job: job, Epoch: -1, Phase: browser.HoldHeld}), browser.WhyState},
		{"no job", held(browser.StateHold{Epoch: 1, Phase: browser.HoldHeld}), browser.WhyState},
		{"a job in capitals", held(browser.StateHold{Job: strings.ToUpper(job), Epoch: 1, Phase: browser.HoldHeld}),
			browser.WhyState},
		{"a job with no hyphens", held(browser.StateHold{Job: strings.ReplaceAll(job, "-", "") + "0000",
			Epoch: 1, Phase: browser.HoldHeld}), browser.WhyState},
		{"a job a digit short", held(browser.StateHold{Job: job[1:], Epoch: 1, Phase: browser.HoldHeld}),
			browser.WhyState},
	} {
		got, err := parsed(t, tc.s)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && !equalStates(got, tc.s) {
			t.Errorf("%s was read as %+v, want it as sent", tc.name, got)
		}
	}
	body, err := json.Marshal(state(tab("t1", true)))
	if err != nil {
		t.Fatal(err)
	}
	unsaid := strings.Replace(string(body), `,"hold":null`, "", 1)
	if got, err := browser.ParseState([]byte(unsaid)); err != nil || got.Hold != nil || unsaid == string(body) {
		t.Errorf("a state saying nothing of a hold was read as %+v (%v), want no hold", got.Hold, err)
	}
	for _, p := range browser.HoldPhases() {
		if !p.Valid() {
			t.Errorf("the phase %q is listed and not valid", p)
		}
	}
}

// AN ADDRESS CARRYING A USER IS REFUSED: a tab whose address names a user,
// with a password or without, refuses its state, since every watcher would
// read it, whether or not the rest of the address parses (Chromium keeps an
// escape net/url refuses, %zz, as it is) and whatever scheme wraps it
// (view-source:, blob:); an address without one, an opaque one, and one with
// an @ outside its authority are taken.
//
// Mutations, each red: drop the user check; read the address through
// net/url; read only the scheme in front.
func TestAnAddressCarryingAUserIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		address string
		want    browser.Why
	}{
		{"https://u:p@example.com/", browser.WhyState},
		{"https://u@example.com/", browser.WhyState},
		{"https://@example.com/", browser.WhyState},
		{"HTTPS://U:P@EXAMPLE.COM/", browser.WhyState},
		{"https://user:secret@example.com/%zz", browser.WhyState},
		{"https://user:secret@example.com/a%2", browser.WhyState},
		{"https://user:secret@exa%41mple.com/", browser.WhyState},
		{"https://user:secret@example.com", browser.WhyState},
		{"view-source:https://u:p@example.com/", browser.WhyState},
		{"VIEW-SOURCE:HTTPS://U@EXAMPLE.COM/", browser.WhyState},
		{"view-source:view-source:https://u:p@example.com/", browser.WhyState},
		{"blob:https://u:p@example.com/1b4c", browser.WhyState},
		{"https://example.com/", ""},
		{"view-source:https://example.com/a@b", ""},
		{"blob:https://example.com/1b4c", ""},
		{"view-source:mailto:a@example.com", ""},
		{"https://example.com/%zz", ""},
		{"https://example.com/?to=a@example.com", ""},
		{"https://example.com/a@b#c@d", ""},
		{"mailto:a@example.com", ""},
		{"data:text/html,<p>@</p>", ""},
		{"about:blank", ""},
	} {
		tb := tab("t1", true)
		tb.URL = tc.address
		_, err := parsed(t, state(tb))
		refusedAs(t, "a tab at "+tc.address, err, tc.want)
	}
}

// A CHECK-IN NAMES ITS JOB AND WHETHER ITS SUPERVISOR ANSWERS: one of the
// hub's job saying its supervisor answers, or the relay's own saying none
// does, is taken; one of another job, of a later version, past its bound, or
// saying neither of its supervisor is refused.
//
// Mutations, each red: take any job; take a check-in that says nothing of
// its supervisor.
func TestACheckinNamesItsJobAndWhetherItsSupervisorAnswers(t *testing.T) {
	t.Parallel()
	const job, other = "0b7c9c2e-4a51-4a8e-9a43-3c1d2f5e6a7b", "6f1e2d3c-4b5a-4968-8776-5a4b3c2d1e0f"
	for _, tc := range []struct {
		name string
		body string
		want browser.Why
	}{
		{"one whose supervisor answers",
			`{"v":1,"job":"` + job + `","connected":true,"since_ms":12,"supervisor":"answering"}`, ""},
		{"the relay's own", `{"v":1,"job":"` + job + `","connected":false,"since_ms":0,"supervisor":"absent"}`, ""},
		{"another job's", `{"v":1,"job":"` + other + `","connected":true,"since_ms":12,"supervisor":"answering"}`,
			browser.WhyCheckin},
		{"one saying nothing of its supervisor", `{"v":1,"job":"` + job + `","connected":true,"since_ms":12}`,
			browser.WhyCheckin},
		{"one naming an unknown supervisor",
			`{"v":1,"job":"` + job + `","connected":true,"since_ms":12,"supervisor":"busy"}`, browser.WhyCheckin},
		{"a later version", `{"v":2,"job":"` + job + `","connected":true,"since_ms":12,"supervisor":"answering"}`,
			browser.WhyCheckin},
		{"one past its bound", `{"v":1,"job":"` + job + `","pad":"` + strings.Repeat("x", browser.MaxCheckinBytes) +
			`","supervisor":"answering"}`, browser.WhyCheckin},
	} {
		got, err := browser.ParseCheckin([]byte(tc.body), job)
		refusedAs(t, tc.name, err, tc.want)
		if err == nil && got.Job != job {
			t.Errorf("%s was read as %+v", tc.name, got)
		}
	}
}

// A CHECK-IN NAMES WHAT ITS BOX PLAYS: plays is read as this build knows it,
// a part a later build plays dropped and the rest kept, each once, and a
// check-in naming none, the relay's own among them, reads as nothing played,
// never refused: a check-in is a report.
//
// Mutations, each red: refuse a check-in naming an unknown play; keep an
// unknown play.
func TestACheckinNamesWhatItsBoxPlays(t *testing.T) {
	t.Parallel()
	const job = "0b7c9c2e-4a51-4a8e-9a43-3c1d2f5e6a7b"
	for _, tc := range []struct {
		plays string
		want  []browser.Play
	}{
		{`,"plays":["hold"]`, []browser.Play{browser.PlayHold}},
		{`,"plays":["hold","batch"]`, []browser.Play{browser.PlayHold, browser.PlayBatch}},
		{`,"plays":["batch","told","hold","hold","batch"]`, []browser.Play{browser.PlayBatch, browser.PlayHold}},
		{`,"plays":["batch"]`, []browser.Play{browser.PlayBatch}},
		{`,"plays":["told"]`, nil},
		{`,"plays":[]`, nil},
		{``, nil},
	} {
		body := `{"v":1,"job":"` + job + `","connected":true,"since_ms":12,"supervisor":"answering"` + tc.plays + `}`
		got, err := browser.ParseCheckin([]byte(body), job)
		if err != nil || !slices.Equal(got.Plays, tc.want) {
			t.Errorf("a check-in naming %q was read as playing %q (%v), want %q", tc.plays, got.Plays, err, tc.want)
		}
	}
}

// A CHECK-IN NAMES THE RATES ITS RELAY TAKES: rates is read as this build
// asks them, browser.WatchFPS and browser.ControlFPS, each once, any other
// dropped, and a check-in naming none, as a relay that takes the watch rate
// alone posts, reads as none named, never refused: a hub asks the control rate
// only of a box whose relay named it.
//
// Mutations, each red: keep every rate named; read no rate.
func TestACheckinNamesTheRatesItsRelayTakes(t *testing.T) {
	t.Parallel()
	const job = "0b7c9c2e-4a51-4a8e-9a43-3c1d2f5e6a7b"
	for _, tc := range []struct {
		rates string
		want  []int
	}{
		{`,"rates":[2,10]`, []int{browser.WatchFPS, browser.ControlFPS}},
		{`,"rates":[10,8,2,2,10]`, []int{browser.ControlFPS, browser.WatchFPS}},
		{`,"rates":[2]`, []int{browser.WatchFPS}},
		{`,"rates":[8]`, nil},
		{`,"rates":[]`, nil},
		{``, nil},
	} {
		body := `{"v":1,"job":"` + job + `","connected":true,"since_ms":12,"supervisor":"answering"` + tc.rates + `}`
		got, err := browser.ParseCheckin([]byte(body), job)
		if err != nil || !slices.Equal(got.Rates, tc.want) {
			t.Errorf("a check-in naming %q was read as taking %v (%v), want %v", tc.rates, got.Rates, err, tc.want)
		}
	}
}

// reportOf is a hold's report of epoch 3 within every bound, as JSON with
// edit made to it.
func reportOf(t *testing.T, edit func(r map[string]any)) []byte {
	t.Helper()
	tab := func(id string) map[string]any {
		return map[string]any{"id": id, "title": "Bücher", "origin": "https://bücher.example"}
	}
	r := map[string]any{"v": 1, "t": "hold_report", "epoch": 3, "id": "0123456789abcdef",
		"origins": []string{"https://example.com"}, "tabs_opened": []any{tab("t4")}, "tabs_closed": []any{tab("t2")},
		"more": 0, "model_refused": 2, "cut": true, "hubs": 1}
	edit(r)
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// A HOLD REPORT IS READ WHOLE OR REFUSED NAMING WHY: one at every bound is
// read field for field, a key it does not declare ignored, as is one naming
// the longest origin a page commits to by name; one past any bound (its bytes,
// the origins, an origin's bytes in its list or a tab's, the tabs each way, a
// tab's id or title) is refused whole, why report, as is one of another t, a
// later version, an epoch below 1, an id that is not 16 lower-case hex digits,
// a tab's id of another form, an origin carrying a user, or any count below
// zero.
//
// Mutations, each red: trim the origins rather than refuse them; take an
// outcome of another t; bound the tabs opened alone; let more or hubs fall
// below zero; hold a tab's origin to no bytes.
func TestAHoldReportIsReadWholeOrRefusedNamingWhy(t *testing.T) {
	t.Parallel()
	tabs := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = map[string]any{"id": fmt.Sprintf("t%d", i+1), "title": strings.Repeat("é", browser.MaxTitleChars),
				"origin": "https://" + strings.Repeat("a", browser.MaxOriginBytes-len("https://"))}
		}
		return out
	}
	origins := func(n, bytes int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "https://" + strings.Repeat("o", bytes-len("https://"))
		}
		return out
	}
	// longest is an https origin naming a host at DNS's 253 bytes, its labels
	// at their 63, with the root's dot and a five-digit port.
	label := strings.Repeat("a", 63)
	longest := "https://" + strings.Join([]string{label, label, label, strings.Repeat("b", 61)}, ".") + ".:65535"
	set := func(key string, v any) func(map[string]any) { return func(r map[string]any) { r[key] = v } }
	tab := func(key string, v any) func(map[string]any) {
		return func(r map[string]any) {
			m := map[string]any{"id": "t9", "title": "x", "origin": "https://example.com"}
			m[key] = v
			r["tabs_closed"] = []any{m}
		}
	}
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
		want browser.Why
	}{
		{"one within its bounds", func(map[string]any) {}, ""},
		{"one at every bound", func(r map[string]any) {
			r["origins"] = origins(browser.MaxReportOrigins, browser.MaxOriginBytes)
			r["tabs_opened"], r["tabs_closed"] = tabs(browser.MaxReportTabs), tabs(browser.MaxReportTabs)
		}, ""},
		{"one with a key it does not declare", set("applied", 4), ""},
		{"one naming the longest origin a page commits to by name", set("origins", []string{longest}), ""},
		{"one past its bytes", set("pad", strings.Repeat("x", browser.MaxOutcomeBytes)), browser.WhyReport},
		{"one naming an origin too many", set("origins", origins(browser.MaxReportOrigins+1, 20)), browser.WhyReport},
		{"one of an origin past its bytes", set("origins", origins(1, browser.MaxOriginBytes+1)), browser.WhyReport},
		{"one of an origin carrying a user", set("origins", []string{"https://jane:pw@example.com"}),
			browser.WhyReport},
		{"one naming a tab opened too many", set("tabs_opened", tabs(browser.MaxReportTabs+1)), browser.WhyReport},
		{"one naming a tab closed too many", set("tabs_closed", tabs(browser.MaxReportTabs+1)), browser.WhyReport},
		{"one of a title past its bound", tab("title", strings.Repeat("é", browser.MaxTitleChars+1)),
			browser.WhyReport},
		{"one of a tab's origin past its bytes", tab("origin", origins(1, browser.MaxOriginBytes+1)[0]),
			browser.WhyReport},
		{"one of a tab's origin carrying a user", tab("origin", "https://jane@example.com"), browser.WhyReport},
		{"one of a tab's id of another form", tab("id", "d1"), browser.WhyReport},
		{"one of a tab's id past nine digits", tab("id", "t1234567890"), browser.WhyReport},
		{"another t's", set("t", "outcome"), browser.WhyReport},
		{"a later version", set("v", 2), browser.WhyReport},
		{"epoch 0's", set("epoch", 0), browser.WhyReport},
		{"one naming no id", set("id", ""), browser.WhyReport},
		{"one of an id of another form", set("id", "0123456789ABCDEF"), browser.WhyReport},
		{"one counting refused calls below zero", set("model_refused", -1), browser.WhyReport},
		{"one counting more tabs below zero", set("more", -1), browser.WhyReport},
		{"one counting hubs below zero", set("hubs", -1), browser.WhyReport},
		{"one of no JSON object of its fields", set("origins", "https://example.com"), browser.WhyReport},
	} {
		body := reportOf(t, tc.edit)
		got, err := browser.ParseHoldReport(body)
		refusedAs(t, tc.name, err, tc.want)
		if tc.want != "" || err != nil {
			continue
		}
		var want browser.HoldReport
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) || got.T != browser.OutcomeHoldReport || got.Epoch != 3 ||
			got.ID != "0123456789abcdef" {
			t.Errorf("%s was read as %+v, want %+v", tc.name, got, want)
		}
	}
}

// A POLL QUERY CARRIES ONLY WHAT THIS BUILD DECLARES: hub, empty or 32
// lower-case hex digits, and level, a whole number, each once, are taken; a
// parameter this build does not declare, either named twice or missing, a
// hub of another form and a level that is no whole number are refused.
//
// Mutations, each red: ignore unknown parameters; take a hub named twice;
// take a signed level.
func TestAPollQueryCarriesOnlyWhatThisBuildDeclares(t *testing.T) {
	t.Parallel()
	const hub = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		query string
		want  browser.Why
		read  browser.PollQuery
	}{
		{"hub=&level=0", "", browser.PollQuery{}},
		{"hub=" + hub + "&level=7", "", browser.PollQuery{Hub: hub, Level: 7}},
		{"hub=&level=0&cursor=3", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&hub=" + hub + "&level=0", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&level=1", browser.WhyQuery, browser.PollQuery{}},
		{"level=0", browser.WhyQuery, browser.PollQuery{}},
		{"hub=", browser.WhyQuery, browser.PollQuery{}},
		{"hub=" + strings.ToUpper(hub) + "&level=0", browser.WhyQuery, browser.PollQuery{}},
		{"hub=" + hub[1:] + "&level=0", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=-1", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=%2B1", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=1.5", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=99999999999999999999", browser.WhyQuery, browser.PollQuery{}},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := browser.ParsePollQuery(q)
		refusedAs(t, "?"+tc.query, err, tc.want)
		if err == nil && got != tc.read {
			t.Errorf("?%s was read as %+v, want %+v", tc.query, got, tc.read)
		}
	}
}

// A POLL IS READ WITH OR WITHOUT ITS AFTER: after, named once as a whole
// number, is the cursor whose commands it passes, 0 and the largest a cursor
// takes among them, and the poll is read as naming one; a poll naming none, as
// a relay's first poll to a hub names none and a relay that reads no commands
// names none ever, is read as after 0, the hub's word for nothing passed, and
// as naming none; one named twice, signed, of a fraction or past what a cursor
// holds is refused.
//
// Mutations, each red: require after; read a signed after; read after=0 as
// naming none.
func TestAPollIsReadWithOrWithoutItsAfter(t *testing.T) {
	t.Parallel()
	const hub = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		query string
		want  browser.Why
		read  browser.PollQuery
	}{
		{"hub=" + hub + "&level=4", "", browser.PollQuery{Hub: hub, Level: 4}},
		{"hub=" + hub + "&level=4&after=0", "", browser.PollQuery{Hub: hub, Level: 4, NamesAfter: true}},
		{"hub=" + hub + "&level=4&after=18", "", browser.PollQuery{Hub: hub, Level: 4, After: 18, NamesAfter: true}},
		{"hub=&level=0&after=9223372036854775807", "", browser.PollQuery{After: 9223372036854775807,
			NamesAfter: true}},
		{"hub=&level=0&after=3&after=4", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&after=-1", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&after=%2B1", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&after=1.5", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&after=", browser.WhyQuery, browser.PollQuery{}},
		{"hub=&level=0&after=9223372036854775808", browser.WhyQuery, browser.PollQuery{}},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := browser.ParsePollQuery(q)
		refusedAs(t, "?"+tc.query, err, tc.want)
		if err == nil && got != tc.read {
			t.Errorf("?%s was read as %+v, want %+v", tc.query, got, tc.read)
		}
	}
}

// THE CLOSING WORDS ARE THE SNAPSHOT AND NOT-RUN SENTENCES: what closes the
// words a model is told of the ends is the two sentences, the fresh snapshot's
// and the call not run, in that order and spelled once each, every one a whole
// sentence true of any end whoever held the browser.
//
// Mutations, each red: spell the closing words apart from the two sentences;
// leave a name to fill in the snapshot's sentence.
func TestTheClosingWordsAreTheSnapshotAndNotRunSentences(t *testing.T) {
	t.Parallel()
	if want := browser.SnapshotWords + " " + browser.NotRunWords; browser.ClosingWords != want {
		t.Errorf("the closing words are %q, want the snapshot's sentence and the call not run's, %q",
			browser.ClosingWords, want)
	}
	for name, sentence := range map[string]string{"snapshot": browser.SnapshotWords,
		"not run": browser.NotRunWords} {
		if strings.Count(sentence, ".") != 1 || !strings.HasSuffix(sentence, ".") ||
			strings.ContainsAny(sentence, "\n%{}") {
			t.Errorf("the %s words %q are not one whole sentence of the engine's", name, sentence)
		}
	}
	if !strings.Contains(browser.SnapshotWords, "snapshot") || !strings.Contains(browser.SnapshotWords, "they") ||
		!strings.Contains(browser.NotRunWords, "not run") {
		t.Errorf("the closing words %q do not tell the model to read the page afresh and that its call was not run",
			browser.ClosingWords)
	}
}

// AN END, A TOLD AND A BATCH ARE THE KINDS OF COMMAND THIS BUILD CARRIES:
// CommandKinds names ended, told and batch, and only they are valid, so a
// kind a later build adds and none at all, read off the wire, are values this
// build knows it does not carry. A told goes with no words, as the box reads
// it: every member of a command but the batch's is always sent.
//
// Mutations, each red: leave told out of the kinds; take any kind as valid;
// leave a told's words out of its encoding.
func TestAnEndATellingAndABatchAreTheKindsOfCommandThisBuildCarries(t *testing.T) {
	t.Parallel()
	want := []browser.CommandKind{browser.CommandEnded, browser.CommandTold, browser.CommandBatch}
	if got := browser.CommandKinds(); !slices.Equal(got, want) {
		t.Errorf("the kinds of command this build carries are %q, want %q", got, want)
	}
	for kind, valid := range map[browser.CommandKind]bool{browser.CommandEnded: true, browser.CommandTold: true,
		browser.CommandBatch: true, "later": false, "": false} {
		if kind.Valid() != valid {
			t.Errorf("the kind %q is valid %v, want %v", kind, kind.Valid(), valid)
		}
	}
	raw, err := json.Marshal(browser.Command{Seq: 3, Kind: browser.CommandTold, Epoch: 2})
	if want := `{"seq":3,"kind":"told","epoch":2,"words":""}`; err != nil || string(raw) != want {
		t.Errorf("a told is encoded %s (%v), want %s", raw, err, want)
	}
}

// THE WIRE'S ANSWERS SAY EVERY FIELD: a poll's answer names its version, hub,
// level, watch, hold, cursor and commands, the watch whether it is on and its
// rate, a hold its job, epoch, lifetime and words, and a command its seq,
// kind, epoch and words, false, 0, "", a null hold and an empty list of
// commands included, since a relay reads a missing field as nothing said;
// and a relay's wiring is the v, url and job it is started on.
//
// Mutations, each red: omit a watch that is off; omit a null hold; omit a
// cursor of 0.
func TestTheWiresAnswersSayEveryField(t *testing.T) {
	t.Parallel()
	answer, err := json.Marshal(browser.PollAnswer{Commands: []browser.Command{}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":0,"hub":"","level":0,"watch":{"on":false,"fps":0},"hold":null,"cursor":0,"commands":[]}`
	if string(answer) != want {
		t.Errorf("an answer of zeros is %s, want %s", answer, want)
	}
	held, err := json.Marshal(browser.PollAnswer{Hold: &browser.Hold{}, Commands: []browser.Command{{}}})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"v":0,"hub":"","level":0,"watch":{"on":false,"fps":0},"hold":{"job":"","epoch":0,"ttl_ms":0,` +
		`"refusal":"","cut":"","lost":""},"cursor":0,"commands":[{"seq":0,"kind":"","epoch":0,"words":""}]}`
	if string(held) != want {
		t.Errorf("a hold and a command of zeros are %s, want %s", held, want)
	}
	const route, job = "http://host.example:8000/mcp/x/browser", "0b7c9c2e-4a51-4a8e-9a43-3c1d2f5e6a7b"
	wiring, err := json.Marshal(browser.RelayWiring{V: browser.RelayWiringVersion, URL: route, Job: job})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":1,"url":"` + route + `","job":"` + job + `"}`; string(wiring) != want {
		t.Errorf("a wiring is %s, want %s", wiring, want)
	}
}

// A TOO-FAST REFUSAL SAYS WHEN TO SEND AGAIN: the wait a limit gave travels
// with the refusal, whatever wraps it, for the bridge to answer as its
// Retry-After, rounded up. Its text names none, which it could say only as
// the machine prints it.
//
// Mutation: print the wait in the refusal's text.
func TestATooFastRefusalSaysWhenToSendAgain(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("the job's frames: %w", &browser.TooFast{RetryAfter: 1500 * time.Millisecond})
	var tooFast *browser.TooFast
	if !errors.As(err, &tooFast) || tooFast.RetryAfter != 1500*time.Millisecond {
		t.Errorf("a too-fast refusal reads %v, want one that waits 1.5s", err)
	}
	if strings.Contains(err.Error(), "1.5") {
		t.Errorf("a too-fast refusal's text %q prints its wait", err)
	}
	if !errors.Is(fmt.Errorf("posting: %w", browser.ErrScreenClosed), browser.ErrScreenClosed) {
		t.Error("a closed screen is not found through a wrap")
	}
}
