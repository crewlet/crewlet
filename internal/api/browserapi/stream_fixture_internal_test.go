package browserapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// streamFixture is the stream the dashboard's reader is held to: written by
// this codec, never by hand, and rewritten by `make browser-stream`.
const streamFixture = "testdata/stream.json"

// THE STREAM THE DASHBOARD READS IS BYTE FOR BYTE THE CODEC'S. Its suite
// (dashboard/src/protocol/browserStream.test.ts) reads this file through its
// own reader and writes its records back with its own encoder, so a head the
// codec renames, nests otherwise or escapes otherwise fails here until it is
// regenerated, and there until the reader follows it. ReadRecord reads the
// stream back, so the engine's reader agrees with its writer. Mutations: write
// a frame's metadata flat, the heads HTML-escaped, or `max_frame_bytes` under
// another name, and this is red until the file is regenerated.
func TestTheStreamFixtureIsTheCodecsOwn(t *testing.T) {
	t.Parallel()
	got := renderStreamFixture(t)
	if os.Getenv("CREWLET_REGENERATE_BROWSER_STREAM") == "1" {
		if err := os.MkdirAll(filepath.Dir(streamFixture), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(streamFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(streamFixture)
	if err != nil {
		t.Fatalf("read %s: %v — `make browser-stream` writes it", streamFixture, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the stream no longer matches %s. Run `make browser-stream`, read the diff, and "+
			"follow it in the dashboard's reader, whose suite loads this file.\n--- written now ---\n%s",
			streamFixture, got)
	}
}

// fixtureRecord is one record of the fixture: its head as written, and its
// payload.
type fixtureRecord struct {
	Head    json.RawMessage `json:"head"`
	Payload []byte          `json:"payload"`
}

// renderStreamFixture writes one of each record the stream writes, its frame
// tagged with the batches it shows, through the heads and the framing the
// handler writes them with, and answers the fixture: the stream whole, and
// each record as ReadRecord reads it back.
func renderStreamFixture(t *testing.T) []byte {
	t.Helper()
	jpeg := []byte("\xff\xd8 a frame's bytes \xff\xd9")
	written := []struct {
		head    any
		payload []byte
	}{
		{helloHead{head: head{Kind: KindHello}, V: StreamVersion, Session: fixtureSession, TurnID: "turn-7",
			LaunchID: fixtureLaunch, MaxFrameBytes: browser.MaxFrameBytes}, nil},
		{viewHead{head: head{Kind: KindView}, View: fixtureView()}, nil},
		{frameHead{head: head{Kind: KindFrame, Bytes: len(jpeg)}, Frame: browser.FrameMeta{V: browser.WireVersion,
			Boot: "0123456789abcdef", Seq: 7, Tab: "t1", Capture: browser.CaptureScreenshot, AtMS: 1781524800250,
			Width: browser.MaxFrameWidth, Height: browser.MaxFrameHeight, DeviceWidth: 1280, DeviceHeight: 2400,
			OffsetTop: 640, PageScale: 1.5, Bytes: len(jpeg), Batch: &browser.BatchTag{Epoch: 3, Seqs: []int64{10, 12},
				BoxMS: 140}}}, jpeg},
		{head{Kind: KindKeepalive}, nil},
		{fixtureRefused(), nil},
		{refusalOf(&screen.Unwatchable{Outcome: screen.OutcomeNotRunning, Status: sandbox.StatusReplaced}).
			ended(types.WatchNotRunning), nil},
		{refusalOf(&screen.Unwatchable{Outcome: screen.OutcomeWithheld, Floor: browser.MinChromiumMajor,
			Browser: &screen.Browser{State: browser.EnsureWithheld, Reason: browser.ReasonPlaywrightMissing,
				Cause: browser.CauseNPMTooOld}}).ended(types.WatchNoBrowser), nil},
	}
	var stream bytes.Buffer
	for _, w := range written {
		if err := writeRecord(&stream, w.head, w.payload); err != nil {
			t.Fatalf("write %T: %v", w.head, err)
		}
	}
	var records []fixtureRecord
	for r := bytes.NewReader(stream.Bytes()); ; {
		rec, err := ReadRecord(r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the codec's reader refuses its writer's record %d: %v", len(records)+1, err)
		}
		if w := written[len(records)]; !bytes.Equal(rec.Payload, w.payload) {
			t.Fatalf("record %d read back with %q, written with %q", len(records)+1, rec.Payload, w.payload)
		}
		records = append(records, fixtureRecord{Head: rec.Head, Payload: rec.Payload})
	}
	if len(records) != len(written) {
		t.Fatalf("read back %d records of the %d written", len(records), len(written))
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(struct {
		Stream  []byte          `json:"stream"`
		Records []fixtureRecord `json:"records"`
	}{stream.Bytes(), records}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// The fixture's watch session and job, and the instants its view names.
var (
	fixtureSession = uuid.MustParse("01938a2c-5f1e-7c3a-9d4b-2e6f8a1c0b7d")
	fixtureLaunch  = uuid.MustParse("6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60")
	fixtureSince   = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	fixtureSeen    = time.Date(2026, 6, 15, 12, 0, 4, 500_000_000, time.UTC)
)

// fixtureView is a ready browser's view with every field set: two watchers and
// more; two tabs, one in front whose title opens with a right-to-left override
// and holds `<`, `>` and `&`, which HTML escaping would rewrite, and one on an
// internationalised host; two dialogs, a prompt cut to fit and a confirm; a
// file chooser; and a select cut to fit, of a disabled placeholder with an
// empty value, the chosen option and another, each page word holding `<`, `>`
// and `&` too.
func fixtureView() *screen.StreamView {
	return &screen.StreamView{Status: screen.Status{V: screen.StatusVersion, TurnID: "turn-7",
		LaunchID: fixtureLaunch, Outcome: screen.OutcomeReady, Floor: browser.MinChromiumMajor,
		Browser: &screen.Browser{State: browser.EnsureReady, Chromium: "158.0.8127.18", ChromiumMajor: 158,
			Build: browser.BuildUntested, Sandbox: browser.SandboxWaived, Outdated: true},
		Running: browser.RunStateRunning, Checkin: &screen.Checkin{Connected: true,
			Supervisor: browser.SupervisorAnswering, Since: fixtureSince}, RelaySeen: &fixtureSeen,
		Watchers:     []screen.StatusWatcher{{Name: "ana", You: true}, {Name: "ben"}},
		WatchersMore: 3, Control: &screen.StatusControl{Phase: control.PhaseHeld, Epoch: 4, Holder: "ben",
			Since: &fixtureSince}, MayControl: true},
		Tabs: []browser.Tab{
			{ID: "t1", Title: "\u202e<b>Fish & chips</b> > menu", TitleCut: true,
				URL: "https://example.com/menu?a=1&b=2", Front: true},
			{ID: "t2", Title: "Bücher", URL: "https://bücher.example/straße", URLCut: true, Loading: true},
		},
		Dialogs: []browser.Dialog{
			{ID: "d3", Tab: "t1", Type: browser.DialogPrompt, Message: "Table for <two> & a dog?\nSay > 1",
				Cut: true, Default: "<two> & more"},
			{ID: "d4", Tab: "t2", Type: browser.DialogConfirm, Message: "Leave <b>Bücher</b> & lose > 3 items?"},
		},
		FileChooser: &browser.FileChooser{Tab: "t1", Multiple: true},
		Select: &browser.Select{ID: "s5", Tab: "t1", Cut: true, Options: []browser.Option{
			{Label: "Choose <one> & go", Disabled: true},
			{Value: "fish&chips", Label: "Fish & chips > pie", Selected: true},
			{Value: "<b>", Label: "Bücher"},
		}},
		Boot: "0123456789abcdef", Rev: 12}
}

// fixtureRefused is a stream whose watcher no longer leads its seat, as a
// held stream's decision ends it: the decision's 403, refusing for `not_lead`.
func fixtureRefused() endHead {
	status, code, detail := authz.RefusalFields(authz.Decision{Reason: authz.ReasonNotLead,
		Grants: []iam.Grant{iam.GrantAdmin}})
	return refusal{status: status, code: code, detail: detail}.ended(types.WatchRefused)
}
