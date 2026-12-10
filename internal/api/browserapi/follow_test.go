package browserapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// opening is the holder's bridge as its view server finds a job's hub: it
// holds the one hub, and serves it.
type opening struct{ hub *screen.Hub }

func (o opening) Opening(uuid.UUID, string, string) (*screen.Hub, httprelay.Verdict) {
	return o.hub, httprelay.Serve
}

// started is a started client of broker, stopped as t ends.
func started(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// boot is the supervisor boot the case's box numbers its states and frames
// under.
const boot = "00000000000000c1"

// fleetOf is the stream's surface on node A over its real followers, and node
// B holding the seat of readyRun's job: its hub, which the case feeds through
// the hub's own methods, broadcast by B's publisher and answered for by B's
// view server, on one memory broker.
func fleetOf(t *testing.T, records *runs) (*surface, *screen.Hub) {
	t.Helper()
	broker, leases := memory.NewBroker(), coordmemory.New()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the frames stream's fleet key"))
	if err != nil {
		t.Fatal(err)
	}
	owner := "node-b:" + uuid.NewString()
	seat := coord.SeatResource(uuid.MustParse(readyRun().AgentID))
	if lease, _, err := leases.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: owner,
		TTL: time.Hour}); err != nil || lease == nil {
		t.Fatalf("hold the seat for node B: %v", err)
	}
	publisher, err := screen.NewPublisher(screen.PublisherOptions{Broker: started(t, broker), Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { publisher.Close(context.WithoutCancel(t.Context())) })
	hub, err := screen.NewHub(screen.HubOptions{Launch: launch, Turn: "t1", Seat: "swe", Serving: true,
		Limits: screen.NewLimits(nil), Publisher: publisher})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(false) })
	stop, err := screen.ServeViews(t.Context(), screen.ViewServerOptions{Node: "node-b", Owner: owner,
		Held:   signedasktest.Uncounted,
		Broker: started(t, broker), Wires: wires, Openings: opening{hub}, Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: "node-a",
		Broker: started(t, broker), Leases: leases, Wires: wires, Records: records})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { followers.Close(context.WithoutCancel(t.Context())) })
	return newSurfaceOver(t, browserapi.Followers(followers), records), hub
}

// screenOf is a state of one tab and a frame after it, the box's posts as the
// hub reads them: the frame's header and its JPEG.
func screenOf(t *testing.T) (state []byte, meta string, jpg []byte) {
	t.Helper()
	var img bytes.Buffer
	if err := jpeg.Encode(&img, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	header, err := json.Marshal(browser.FrameMeta{V: 1, Boot: boot, Seq: 1, Tab: "t1",
		Capture: browser.CaptureScreencast, AtMS: 1, Width: 8, Height: 8, DeviceWidth: 8, DeviceHeight: 8,
		PageScale: 1, Bytes: img.Len()})
	if err != nil {
		t.Fatal(err)
	}
	return []byte(`{"v":1,"boot":"` + boot + `","rev":1,"running":"running","tabs":[{"id":"t1",` +
		`"title":"The docs","url":"https://example.com/docs","front":true}]}`), string(header), img.Bytes()
}

// readOf hands a post's body to the hub.
func readOf(body []byte) func() ([]byte, error) { return func() ([]byte, error) { return body, nil } }

// A STREAM WRITES WHAT THE FOLLOWER TAKES, over node A's real followers and
// node B holding the seat, the box's posts fed to B's hub through its own
// methods: the reader's view, marking them among the watchers, its tabs `[]`
// and `running` "" before the box's first state; the view of that state; the
// frame B broadcasts once they watch, its JPEG the record's payload; and a
// stream opened beside it is handed the newest view before the newest frame.
// A run parked on a question holding its box is watched, never refused: its
// stream opens on a `box_paused` view and stays open across renewals.
//
// Mutations: hand the newest frame before the newest view; drop the reader's
// `you`; send a view's tabs as null; or refuse the parked run 409.
func TestAStreamWritesWhatTheFollowerTakes(t *testing.T) {
	t.Parallel()
	view := func(t *testing.T, head map[string]any) map[string]any {
		t.Helper()
		if head["kind"] != string(browserapi.KindView) {
			t.Fatalf("the stream wrote %v, want a view", head)
		}
		return head["view"].(map[string]any)
	}
	reader := func(t *testing.T, v map[string]any) {
		t.Helper()
		watchers, _ := v["watchers"].([]any)
		if len(watchers) != 1 || watchers[0].(map[string]any)["name"] != "ana" ||
			watchers[0].(map[string]any)["you"] != true {
			t.Errorf("the view lists %v watching, want ana marked as its reader", v["watchers"])
		}
	}
	t.Run("a running job", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			s, hub := fleetOf(t, newRuns(readyRun()))
			state, meta, jpg := screenOf(t)
			first := s.serve(t, request{as: ana, target: frames})
			if code := first.code(); code != http.StatusOK {
				t.Fatalf("answered %d, want the stream", code)
			}
			first.next(t)
			_, head := first.next(t)
			v := view(t, head)
			reader(t, v)
			if tabs, ok := v["tabs"].([]any); v["outcome"] != string(screen.OutcomeReady) || !ok || len(tabs) != 0 ||
				v["running"] != "" {
				t.Errorf("the view before any state is %v, want the ready browser, tabs [] and running \"\"", v)
			}
			if err := hub.State(t.Context(), readOf(state)); err != nil {
				t.Fatal(err)
			}
			_, head = first.next(t)
			if v := view(t, head); len(v["tabs"].([]any)) != 1 || v["running"] != string(browser.RunStateRunning) {
				t.Errorf("the view of the box's state is %v, want its one tab running", v)
			}
			if err := hub.Frame(t.Context(), meta, readOf(jpg)); err != nil {
				t.Fatal(err)
			}
			for {
				rec, head := first.next(t)
				if rec.Kind != browserapi.KindFrame {
					continue
				}
				if !bytes.Equal(rec.Payload, jpg) || head["bytes"] != float64(len(jpg)) {
					t.Errorf("the frame record carries %d bytes under %v, want the box's JPEG", len(rec.Payload),
						head)
				}
				break
			}
			beside := s.serve(t, request{as: ana, target: frames})
			if code := beside.code(); code != http.StatusOK {
				t.Fatalf("answered %d, want the stream", code)
			}
			beside.next(t)
			_, head = beside.next(t)
			reader(t, view(t, head))
			if rec, head := beside.next(t); rec.Kind != browserapi.KindFrame || !bytes.Equal(rec.Payload, jpg) {
				t.Errorf("after its view the stream beside wrote %v, want the newest frame", head)
			}
			first.leave()
			beside.leave()
		})
	})
	t.Run("a run parked on a question", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			parked := readyRun()
			parked.Status, parked.SandboxID, parked.UpdatedAt = sandbox.StatusAwaiting, "box-1", time.Now().UTC()
			s, _ := fleetOf(t, newRuns(parked))
			resp := s.serve(t, request{as: ana, target: frames})
			if code := resp.code(); code != http.StatusOK {
				resp.leave()
				t.Fatalf("a parked run holding its box was answered %d, want it watched", code)
			}
			resp.next(t)
			_, head := resp.next(t)
			if v := view(t, head); v["outcome"] != string(screen.OutcomeBoxPaused) {
				t.Errorf("the parked run's view is %v, want box_paused", v)
			}
			for until := time.Now().Add(3 * screen.WatchLapse); time.Now().Before(until); {
				if rec, head := resp.next(t); rec.Kind == browserapi.KindEnd {
					t.Fatalf("the parked run's stream ended %v, want it open", head)
				}
			}
			resp.leave()
			records := s.audit.taken()
			if len(records) != 2 || records[1].EndedBy != "closed" {
				t.Errorf("the parked run's watch was recorded %+v, want it open until its reader left", records)
			}
		})
	})
}
