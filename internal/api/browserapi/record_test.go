package browserapi_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// A STREAM IS RECORDS, EACH LENGTH-PREFIXED WITH ITS HEAD: `hello` first,
// naming the session and the job; a frame's JPEG as its payload, at its head's
// `bytes`, its metadata nested under `frame`; a view nested under `view`; and
// a `keepalive` once the stream has been quiet for [browserapi.Keepalive], and
// none while records flow. The clock is synctest's, so no case waits.
//
// Mutations: write the JPEG with no head, and the frame's record is unread; or
// keep the keepalive's timer running through each record, and a keepalive
// arrives while records flow.
func TestAStreamIsRecordsEachLengthPrefixedWithItsHead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &watches{}
		s := newSurface(t, w, readyRun())
		resp := s.serve(t, request{as: ana, target: frames})
		if code := resp.code(); code != http.StatusOK {
			t.Fatalf("answered %d, want the stream", code)
		}
		rec, hello := resp.next(t)
		if hello["kind"] != "hello" || hello["v"] != float64(browserapi.StreamVersion) || hello["bytes"] != 0.0 ||
			hello["turn_id"] != "t1" || hello["launch_id"] != launch.String() ||
			hello["max_frame_bytes"] != float64(browser.MaxFrameBytes) || len(rec.Payload) != 0 {
			t.Errorf("the stream opened with %v, want hello naming the job", hello)
		}
		if session, err := uuid.Parse(hello["session"].(string)); err != nil || session != w.specs[0].Session {
			t.Errorf("hello names the session %v, want the watch's %v", hello["session"], w.specs[0].Session)
		}
		st := w.stream(0)
		jpeg := []byte("\xff\xd8 a frame's bytes \xff\xd9")
		view := &screen.StreamView{Status: screen.Status{V: screen.StatusVersion, TurnID: "t1", LaunchID: launch,
			Outcome: screen.OutcomeReady, Watchers: []screen.StatusWatcher{{Name: "ana", You: true}}},
			Tabs: []browser.Tab{}, Boot: "0123456789abcdef", Rev: 4}
		for range 3 {
			time.Sleep(browserapi.Keepalive / 2)
			st.hand(screen.Record{View: view}, screen.Record{Frame: &browser.FrameMeta{V: 1,
				Boot: "0123456789abcdef", Seq: 7, Tab: "t", Width: 2, Height: 2, Bytes: len(jpeg)}, JPEG: jpeg})
			rec, head := resp.next(t)
			if head["kind"] != "view" || head["bytes"] != 0.0 || len(rec.Payload) != 0 {
				t.Fatalf("the stream wrote %v, want the view first", head)
			}
			if got := head["view"].(map[string]any); got["outcome"] != "ready" || got["rev"] != 4.0 {
				t.Errorf("the view is %v, want the one handed over", got)
			}
			rec, head = resp.next(t)
			if head["kind"] != "frame" || head["bytes"] != float64(len(jpeg)) || !bytes.Equal(rec.Payload, jpeg) ||
				head["frame"].(map[string]any)["seq"] != 7.0 {
				t.Errorf("the stream wrote %v with %q, want the frame with its JPEG", head, rec.Payload)
			}
		}
		time.Sleep(browserapi.Keepalive)
		if _, head := resp.next(t); head["kind"] != "keepalive" || head["bytes"] != 0.0 {
			t.Errorf("after a quiet %v the stream wrote %v, want a keepalive", browserapi.Keepalive, head)
		}
		resp.leave()
	})
}

// THE LARGEST VIEW THE HUB HOLDS IS A HEAD THE READER TAKES: a state at
// [browser.MaxStateBytes] (stateOf), decoded as the hub decodes it and shown
// at its widest beside a person's control (widestView), is written under
// [browserapi.MaxStreamHeadBytes] and read back as sent, but for
// ControlServed, which no client is told. Two fill the state: the widest
// (widestState); and `<`, one byte as plainjson writes it and six
// HTML-escaped, beside a file chooser, so one is read back too (ltState).
//
// Mutations: write the head with HTML escaping, and the `<` state is past the
// bound; bound it a byte below the widest view's head, and that is; or write
// the view without its control or its select, and it reads back short of it.
func TestTheLargestViewTheHubHoldsIsAHeadTheReaderTakes(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func() []byte{"the widest": widestState, "`<`": ltState} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw := build()
			state, err := browser.ParseState(raw)
			if err != nil || len(raw) != browser.MaxStateBytes {
				t.Fatalf("the hub took the state (%d bytes) with %v, want one at its bound, %d", len(raw), err,
					browser.MaxStateBytes)
			}
			view := widestView(t, state)
			w := &watches{}
			s := newSurface(t, w, readyRun())
			resp := s.serve(t, request{as: ana, target: frames})
			if code := resp.code(); code != http.StatusOK {
				t.Fatalf("answered %d, want the stream", code)
			}
			resp.next(t)
			w.stream(0).hand(screen.Record{View: view})
			rec, err := browserapi.ReadRecord(resp.body)
			if err != nil || rec.Kind != browserapi.KindView {
				t.Fatalf("the view was written as %v (%v), want a view record", rec.Kind, err)
			}
			var got struct {
				View screen.StreamView `json:"view"`
			}
			want := *view
			want.ControlServed = false
			if err := json.Unmarshal(rec.Head, &got); err != nil || !reflect.DeepEqual(got.View, want) {
				t.Errorf("the view read back (%v) with %d tabs, %d dialogs, %d options and control %+v, want "+
					"the view the hub held, %d tabs, %d dialogs, %d options and control %+v", err,
					len(got.View.Tabs), len(got.View.Dialogs), optionsOf(got.View.Select), got.View.Control,
					len(want.Tabs), len(want.Dialogs), optionsOf(want.Select), want.Control)
			}
			resp.leave()
		})
	}
}

// widestView is state in a view wider than any a stream shows: its run named
// by a uuid, as the engine names one, and no record status, which only
// not_running carries, and that ends a stream; a silent holder's node at the
// widest id a node takes, beside the hub's account of the box, which a stream
// is told only beside the hub's own outcome, so never with a node; a ready
// browser, with no reason or cause, at the widest version ensure reads; 64
// watchers each named in 64 controls, six bytes each as plainjson writes
// them, and the most a hub counts past them; a person taking control under
// the widest seat handle at the widest epoch, the hub serving control; every
// instant to the nanosecond; and every flag false, the longer word.
func widestView(t *testing.T, state browser.State) *screen.StreamView {
	t.Helper()
	node, holder := strings.Repeat("n", 64), strings.Repeat("h", iam.MaxLogin)
	if !config.ValidNodeID(node) || config.ValidNodeID(node+"n") {
		t.Fatalf("%q is not the widest node id", node)
	}
	if !iam.ValidSeatHandle(holder) || iam.ValidSeatHandle(holder+"h") {
		t.Fatalf("%q is not the widest seat handle", holder)
	}
	at := time.Date(2026, 12, 7, 23, 59, 59, 999999999, time.UTC)
	watchers := make([]screen.StatusWatcher, screen.MaxViewWatchers)
	for i := range watchers {
		watchers[i] = screen.StatusWatcher{Name: strings.Repeat("\x01", screen.MaxWatcherNameBytes)}
	}
	return &screen.StreamView{Status: screen.Status{V: screen.StatusVersion, TurnID: uuid.NewString(),
		LaunchID: launch, Outcome: screen.OutcomeOwnerSilent, Node: node, Floor: browser.MinChromiumMajor,
		Browser: &screen.Browser{State: browser.EnsureReady, Chromium: "9999.9999.999999.999999",
			ChromiumMajor: 9999, Build: browser.BuildUntested, Sandbox: browser.SandboxRequired},
		Running: state.Running, Checkin: &screen.Checkin{Supervisor: browser.SupervisorAnswering, Since: at},
		RelaySeen: &at, Watchers: watchers, WatchersMore: screen.MaxWatchersMore,
		Control: &screen.StatusControl{Phase: control.PhaseTaking, Epoch: math.MaxInt64, Holder: holder,
			Since: &at}, ControlServed: true},
		Tabs: state.Tabs, Dialogs: state.Dialogs, FileChooser: state.FileChooser, Select: state.Select,
		Boot: state.Boot, Rev: state.Rev}
}

// stateOf is a state of MaxTabs tabs and MaxDialogs dialogs, each holding its
// text (the i-th tab's title and url and the i-th dialog's message and
// default, as text writes them), in the fewest bytes of its own: the shortest
// ids ParseState takes, each dialog an alert, rev 1, the browser running,
// every flag left out, so false, a file chooser only where chooser asks, and
// a select of options options, each `{}`, where there are any. Each of those
// bytes is one in the head, but an option's, where a byte of the room they
// leave is more as text (widestState).
func stateOf(chooser bool, options int, text func(field string, i int) string) []byte {
	tab := func(i int) string { return "t" + strconv.Itoa(i) }
	var raw bytes.Buffer
	raw.WriteString(`{"v":1,"boot":"0123456789abcdef","rev":1,"running":"` + string(browser.RunStateRunning) +
		`","tabs":[`)
	for i := range browser.MaxTabs {
		if i > 0 {
			raw.WriteByte(',')
		}
		raw.WriteString(`{"id":"` + tab(i) + `","title":"` + text("title", i) + `","url":"` + text("url", i) + `"}`)
	}
	raw.WriteString(`],"dialogs":[`)
	for i := range browser.MaxDialogs {
		if i > 0 {
			raw.WriteByte(',')
		}
		raw.WriteString(`{"id":"d` + strconv.Itoa(i) + `","tab":"` + tab(i) + `","type":"` +
			string(browser.DialogAlert) + `","message":"` + text("message", i) + `","default":"` +
			text("default", i) + `"}`)
	}
	raw.WriteByte(']')
	if chooser {
		raw.WriteString(`,"file_chooser":{"tab":"` + tab(0) + `"}`)
	}
	if options > 0 {
		raw.WriteString(`,"select":{"id":"s1","tab":"` + tab(0) + `","options":[` +
			strings.TrimSuffix(strings.Repeat(`{},`, options), ",") + `]}`)
	}
	raw.WriteByte('}')
	return raw.Bytes()
}

// widestState is stateOf at MaxStateBytes beside a select of
// MaxSelectOptions options, each `{}`, which the head writes with its four
// members, fifty-seven bytes for two, in the text that encodes widest there,
// with no file chooser, whose bytes the text writes wider than the head writes
// the chooser: every unit a bound counts (a title's, message's or default's
// character, an address's three bytes) an invalid byte, which the hub decodes
// as U+FFFD, three bytes for one; as many of them as the room left holds, the
// first, U+2028 instead, three bytes encoding/json writes as six; and an odd
// byte left a DEL, a control no title counts.
func widestState() []byte {
	units := map[string]int{"title": browser.MaxTitleChars, "url": browser.MaxURLBytes / 3,
		"message": browser.MaxDialogMessageChars, "default": browser.MaxTitleChars}
	build := func(wide, odd int) []byte {
		return stateOf(false, browser.MaxSelectOptions, func(field string, i int) string {
			var b strings.Builder
			if field == "title" && i == 0 {
				b.WriteString(strings.Repeat("\x7f", odd))
			}
			for range units[field] {
				if wide > 0 {
					b.WriteString("\u2028")
					wide--
				} else {
					b.WriteByte(0xff)
				}
			}
			return b.String()
		})
	}
	room := browser.MaxStateBytes - len(build(0, 0))
	return build(room/2, room%2)
}

// ltState is stateOf at MaxStateBytes in `<`, beside a file chooser: every
// title, message and default at its bound, and the addresses sharing what
// room is left, the first taking what does not share evenly.
func ltState() []byte {
	build := func(url, rest int) []byte {
		return stateOf(true, 0, func(field string, i int) string {
			switch {
			case field == "url" && i == 0:
				return strings.Repeat("<", url+rest)
			case field == "url":
				return strings.Repeat("<", url)
			case field == "message":
				return strings.Repeat("<", browser.MaxDialogMessageChars)
			}
			return strings.Repeat("<", browser.MaxTitleChars)
		})
	}
	room := browser.MaxStateBytes - len(build(0, 0))
	return build(room/browser.MaxTabs, room%browser.MaxTabs)
}

// optionsOf is how many options s offers, none for no select.
func optionsOf(s *browser.Select) int {
	if s == nil {
		return 0
	}
	return len(s.Options)
}

// A HEAD PAST ITS BOUND IS NEVER READ: a length past
// [browserapi.MaxStreamHeadBytes] is refused before its bytes are read, and a
// record of a kind this build does not write is refused, so a reader holds
// only what a stream can carry.
//
// Mutation: drop ReadRecord's bound, and the oversized length is read.
func TestAReaderTakesOnlyARecordAStreamCanCarry(t *testing.T) {
	t.Parallel()
	head := []byte(`{"kind":"keepalive","bytes":0,"pad":"`)
	head = append(head, bytes.Repeat([]byte("p"), browserapi.MaxStreamHeadBytes+1-len(head)-2)...)
	head = append(head, `"}`...)
	var oversized bytes.Buffer
	_ = binary.Write(&oversized, binary.BigEndian, uint32(len(head)))
	oversized.Write(head)
	if _, err := browserapi.ReadRecord(&oversized); err == nil {
		t.Errorf("a head of %d bytes, past the bound, was read", len(head))
	}
	var unknown bytes.Buffer
	text := []byte(`{"kind":"cursor","bytes":0}`)
	_ = binary.Write(&unknown, binary.BigEndian, uint32(len(text)))
	unknown.Write(text)
	if _, err := browserapi.ReadRecord(&unknown); err == nil {
		t.Error("a record of a kind this build does not write was read")
	}
	for _, k := range browserapi.StreamKinds() {
		if !k.Valid() {
			t.Errorf("%s is a kind a stream writes and reads as invalid", k)
		}
	}
}
