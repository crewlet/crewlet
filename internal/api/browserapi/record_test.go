package browserapi_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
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

// THE LARGEST VIEW THE HUB HOLDS IS A HEAD THE READER TAKES: a state the box
// sends at its bounds, its dialogs at theirs and a file chooser among it,
// decoded as the hub decodes it, beside 64 watchers at the longest name and
// every fact set, is written under [browserapi.MaxStreamHeadBytes] and read
// back as sent. Two states: invalid bytes, each decoded as U+FFFD, three
// bytes; and `<`, one byte as plainjson writes it and six HTML-escaped.
//
// Mutations: write the head with HTML escaping, and the `<` state is past the
// bound; or bound it at 80 KiB, and the U+FFFD state is.
func TestTheLargestViewTheHubHoldsIsAHeadTheReaderTakes(t *testing.T) {
	t.Parallel()
	for name, fill := range map[string]struct {
		title, url, message string
	}{
		"invalid bytes": {strings.Repeat("\xff", browser.MaxTitleChars),
			strings.Repeat("\xff", (browser.MaxURLBytes-len("https://e.x/"))/3),
			strings.Repeat("\xff", browser.MaxDialogMessageChars)},
		"`<`": {strings.Repeat("<", browser.MaxTitleChars), strings.Repeat("<", 1550),
			strings.Repeat("<", browser.MaxDialogMessageChars)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var raw bytes.Buffer
			raw.WriteString(`{"v":1,"boot":"0123456789abcdef","rev":9,"running":"running","tabs":[`)
			for i := range browser.MaxTabs {
				if i > 0 {
					raw.WriteByte(',')
				}
				raw.WriteString(`{"id":"t` + strconv.Itoa(i+1) + `","title":"` + fill.title +
					`","url":"https://e.x/` + fill.url + `","front":` + strconv.FormatBool(i == 0) + `}`)
			}
			raw.WriteString(`],"dialogs":[`)
			for i := range browser.MaxDialogs {
				if i > 0 {
					raw.WriteByte(',')
				}
				raw.WriteString(`{"id":"d` + strconv.Itoa(i+1) + `","tab":"t` + strconv.Itoa(i+1) +
					`","type":"prompt","message":"` + fill.message + `","cut":true,"default":"` + fill.title + `"}`)
			}
			raw.WriteString(`],"file_chooser":{"tab":"t1","multiple":true}}`)
			state, err := browser.ParseState(raw.Bytes())
			if err != nil {
				t.Fatalf("the hub refuses the state (%d bytes): %v", raw.Len(), err)
			}
			watchers := make([]screen.StatusWatcher, screen.MaxViewWatchers)
			for i := range watchers {
				watchers[i] = screen.StatusWatcher{Name: strings.Repeat("n", screen.MaxWatcherNameBytes), You: i == 0}
			}
			view := &screen.StreamView{Status: screen.Status{V: screen.StatusVersion, TurnID: "t1", LaunchID: launch,
				Outcome: screen.OutcomeReady, Floor: browser.MinChromiumMajor,
				Browser: &screen.Browser{State: browser.EnsureReady, Chromium: "158.0.8127.18", ChromiumMajor: 158},
				Running: browser.RunStateRunning, Checkin: &screen.Checkin{Connected: true,
					Supervisor: browser.SupervisorAnswering, Since: time.Now()}, RelaySeen: new(time.Now()),
				Watchers: watchers, WatchersMore: 1 << 20}, Tabs: state.Tabs, Dialogs: state.Dialogs,
				FileChooser: state.FileChooser, Boot: state.Boot, Rev: state.Rev}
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
			if err := json.Unmarshal(rec.Head, &got); err != nil || len(got.View.Tabs) != browser.MaxTabs ||
				got.View.Tabs[0].Title != state.Tabs[0].Title || got.View.Tabs[31].URL != state.Tabs[31].URL ||
				!slices.Equal(got.View.Dialogs, state.Dialogs) || got.View.FileChooser == nil {
				t.Errorf("the view read back with %d tabs and %d dialogs (%v), want the %d and %d the hub held",
					len(got.View.Tabs), len(got.View.Dialogs), err, browser.MaxTabs, browser.MaxDialogs)
			}
			resp.leave()
		})
	}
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
