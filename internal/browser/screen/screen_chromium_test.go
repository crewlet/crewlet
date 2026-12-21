package screen_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/tools"
)

// crossJob is the launch the case's hub, relay and model connection all name.
const crossJob = "0a1b2c3d-0000-4000-8000-0000000000c1"

// crossWithin bounds a wait on what the box sends its hub across the bridge: a
// relay posts as its supervisor tells it and a page paints in milliseconds, so
// a minute is a hang, never a slow machine.
const crossWithin = time.Minute

// heard is what a [heardHub] was handed: a frame's metadata and JPEG, a
// state, a check-in, or a poll's query.
type heard struct {
	verb  string
	meta  browser.FrameMeta
	jpeg  []byte
	query browser.PollQuery
	body  []byte
}

// heardHub is a real hub as its bridge serves it, handing the case every post
// the hub read once the hub has handled it, and every poll as it came,
// whatever the hub answered: what the box sent across the bridge, which the
// hub keeps no more of than its newest; and every answer it gave a poll. A
// post is heard only after the hub's call returns, since a case acts on what
// it heard, and a state heard as read, before the hub handed it to the job's
// control, let a case end a hold the control had not yet heard armed (#2406).
type heardHub struct {
	*screen.Hub
	mu       sync.Mutex
	all      []heard
	answered []browser.PollAnswer
	came     chan struct{}
}

func (h *heardHub) hear(e heard) {
	h.mu.Lock()
	h.all = append(h.all, e)
	h.mu.Unlock()
	select {
	case h.came <- struct{}{}:
	default:
	}
}

func (h *heardHub) Frame(ctx context.Context, meta string, read func() ([]byte, error)) error {
	return h.handled(func(read func() ([]byte, error)) error { return h.Hub.Frame(ctx, meta, read) }, read,
		func(frame []byte) (heard, bool) {
			m, bad := browser.ParseFrameMeta(meta, len(frame))
			return heard{verb: "frame", meta: m, jpeg: frame}, bad == nil
		})
}

func (h *heardHub) State(ctx context.Context, read func() ([]byte, error)) error {
	return h.handled(func(read func() ([]byte, error)) error { return h.Hub.State(ctx, read) }, read,
		func(body []byte) (heard, bool) { return heard{verb: "state", body: body}, true })
}

func (h *heardHub) Checkin(ctx context.Context, read func() ([]byte, error)) error {
	return h.handled(func(read func() ([]byte, error)) error { return h.Hub.Checkin(ctx, read) }, read,
		func(body []byte) (heard, bool) { return heard{verb: "checkin", body: body}, true })
}

// handled is the hub's call take of a post read, handing the case as heard
// the body take read, once take has returned.
func (h *heardHub) handled(take func(func() ([]byte, error)) error, read func() ([]byte, error),
	as func([]byte) (heard, bool)) error {
	var body []byte
	var got bool
	err := take(func() ([]byte, error) {
		b, err := read()
		if err == nil {
			body, got = bytes.Clone(b), true
		}
		return b, err
	})
	if got {
		if e, ok := as(body); ok {
			h.hear(e)
		}
	}
	return err
}

func (h *heardHub) Poll(ctx context.Context, q browser.PollQuery) (browser.PollAnswer, <-chan struct{}, error) {
	h.hear(heard{verb: "poll", query: q})
	answer, moved, err := h.Hub.Poll(ctx, q)
	if err == nil && moved == nil {
		h.answer(answer)
	}
	return answer, moved, err
}

func (h *heardHub) Answer(q browser.PollQuery) (browser.PollAnswer, error) {
	answer, err := h.Hub.Answer(q)
	if err == nil {
		h.answer(answer)
	}
	return answer, err
}

// answer keeps an answer the hub gave a poll.
func (h *heardHub) answer(a browser.PollAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answered = append(h.answered, a)
}

// ended is the words of the ended of epoch an answer the hub gave carried,
// failing t on none.
func (h *heardHub) ended(t *testing.T, epoch int64) string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.answered {
		for _, c := range a.Commands {
			if c.Kind == browser.CommandEnded && c.Epoch == epoch {
				return c.Words
			}
		}
	}
	t.Fatalf("no answer the hub gave carried an ended of epoch %d", epoch)
	return ""
}

// polledAt holds for the relay's poll of h at level, the level of the answer it
// last read.
func polledAt(h *heardHub, level int) func(heard) bool {
	return func(e heard) bool { return e.verb == "poll" && e.query.Hub == h.ID() && e.query.Level == level }
}

// next is the first thing the hub was handed after the after-th that match
// holds, and its place, waiting for it within crossWithin.
func (h *heardHub) next(t *testing.T, what string, after int, match func(heard) bool) (heard, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), crossWithin)
	defer cancel()
	for {
		h.mu.Lock()
		seen := append([]heard(nil), h.all...)
		h.mu.Unlock()
		for i := after; i < len(seen); i++ {
			if match(seen[i]) {
				return seen[i], i + 1
			}
		}
		select {
		case <-h.came:
		case <-ctx.Done():
			t.Fatalf("the hub was handed no %s within %s", what, crossWithin)
		}
	}
}

// quietPublisher is a publisher whose broadcasts reach nobody, closed as t
// ends: a case that reads its hub alone.
func quietPublisher(t *testing.T) *screen.Publisher {
	t.Helper()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the cross case's fleet key material"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := screen.NewPublisher(screen.PublisherOptions{Broker: nowhere{}, Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(context.WithoutCancel(t.Context())) })
	return p
}

// nowhere is a broker that takes every broadcast and hands it to nobody.
type nowhere struct{}

func (nowhere) Broadcast(context.Context, string, []byte) error { return nil }

// bridged serves the real bridge's routes over HTTP with one job's session
// open on hub, as a seat's holder serves its run, and answers the job's
// browser routes, the URL its relay's wiring names, with the bridge and the
// seat the session is the run of.
func bridged(t *testing.T, hub mcpbridge.Browser) (string, *mcpbridge.Bridge, uuid.UUID) {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	bridge, err := mcpbridge.New(mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "cross-key"), BaseURL: server.URL})
	if err != nil {
		t.Fatalf("mcpbridge.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
	mux.Handle(mcpbridge.BrowserPattern, bridge.BrowserHandler())
	server.Config.Handler = mux
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "dev"}
	turn := &turnctx.Turn{RunID: "run-1", Seat: seat, Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seat}}}
	endpoint := bridge.Open(t.Context(), &mcpbridge.Session{RunID: "run-1", Launch: crossJob, Handle: "dev",
		Role: "Engineer", Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).ForTurn(turn),
		Browser: hub})
	if endpoint == "" {
		t.Fatal("the bridge minted no endpoint for the run")
	}
	return mcpbridge.BrowserURL(endpoint), bridge, uuid.MustParse(turn.AgentID())
}

// heldOpenings is the bridge's openings as a view server finds a job's hub,
// as the engine adapts them, for a bridge serving the hub through a
// [heardHub]: the bridge's verdict, and the hub the heard one wraps.
type heldOpenings struct{ bridge *mcpbridge.Bridge }

func (o heldOpenings) Opening(seat uuid.UUID, turn, launch string) (*screen.Hub, httprelay.Verdict) {
	b, verdict := o.bridge.ScreenOf(seat, turn, launch)
	if h, ok := b.(*heardHub); ok {
		return h.Hub, verdict
	}
	return nil, verdict
}

// paintedPage is a page one colour whole, which paints a list of colours on
// request, two animation frames each, and beacons once the last has been on
// screen for two more.
const paintedPage = `<!doctype html><html><head><title>Paint</title><style>
html,body{margin:0;height:100%;overflow:hidden}#c{position:fixed;inset:0;background:rgb(0,0,0)}
</style></head><body><div id=c></div><script>
const frame = () => new Promise((r) => requestAnimationFrame(() => r()))
async function paint(colours, name) {
  for (const c of colours) {
    document.getElementById("c").style.background = c
    await frame(); await frame()
  }
  await frame(); await frame()
  fetch("/beacon/" + name)
}
</script></body></html>`

// paintSite serves [paintedPage] and hands the case each beacon a page sends,
// a page's own word that what it was asked is on screen.
type paintSite struct {
	srv     *httptest.Server
	beacons chan string
}

func newPaintSite(t *testing.T) *paintSite {
	t.Helper()
	s := &paintSite{beacons: make(chan string, 16)}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, "/beacon/"); ok {
			s.beacons <- name
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, paintedPage)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// paint has the model's connection m make its page paint colours, and waits
// for the page's beacon that the last is on screen.
func (s *paintSite) paint(t *testing.T, m *boxhelpertest.MCP, name string, colours ...string) {
	t.Helper()
	list, err := json.Marshal(colours)
	if err != nil {
		t.Fatal(err)
	}
	r := m.Call("browser_evaluate", map[string]any{"function": "() => { paint(" + string(list) + ", " +
		strconv.Quote(name) + "); return 'painting' }"})
	if r.Error != nil || r.IsError {
		t.Fatalf("the paint was answered %+v %q", r.Error, r.Text())
	}
	ctx, cancel := context.WithTimeout(t.Context(), crossWithin)
	defer cancel()
	for {
		select {
		case got := <-s.beacons:
			if got == name {
				return
			}
		case <-ctx.Done():
			t.Fatalf("the page never beaconed %s within %s", name, crossWithin)
		}
	}
}

// colour is a colour as CSS names it and as a frame's pixels hold it, and
// the case's three, far apart, so JPEG's loss never takes one for another.
type colour struct{ r, g, b uint8 }

func (c colour) css() string {
	return "rgb(" + strconv.Itoa(int(c.r)) + "," + strconv.Itoa(int(c.g)) + "," + strconv.Itoa(int(c.b)) + ")"
}

var (
	green   = colour{20, 200, 20}
	yellow  = colour{230, 230, 20}
	magenta = colour{230, 20, 230}
)

// shows is whether a frame the hub was handed decodes, in the test alone, to
// c at its centre, at the size its metadata names.
func shows(t *testing.T, f heard, c colour) bool {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(f.jpeg))
	if err != nil {
		t.Fatalf("frame %d does not decode as a JPEG: %v", f.meta.Seq, err)
	}
	b := img.Bounds()
	if b.Dx() != f.meta.Width || b.Dy() != f.meta.Height {
		t.Fatalf("frame %d decodes at %dx%d and its metadata names %dx%d", f.meta.Seq, b.Dx(), b.Dy(),
			f.meta.Width, f.meta.Height)
	}
	r, g, bl, _ := img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
	near := func(a uint32, want uint8) bool { return int(a>>8)+40 >= int(want) && int(want)+40 >= int(a>>8) }
	return near(r, c.r) && near(g, c.g) && near(bl, c.b)
}

// THE BOX'S SCREEN REACHES THE HUB ONLY WHILE WATCHED, across the real bridge:
// the box helper's supervisor and its job's real relay, a page in a pinned
// Chromium, the bridge's routes over a real hub. Unwatched, the relay brings
// the hub the job's state and check-in and no frame. Watched (Hub.Watch), a
// frame of the page's new colour arrives, decoding to it at its own size.
// Unwatch moves the hub's answer at once, never a lapse waited out; the page
// repaints, and watched again its first frame is the capture that opens the
// screen, one past the last sent, so nothing was captured meanwhile; and a
// burst of paint's last colour arrives. On both pins, each with its Node.
//
// Mutations, each red: keep the lease past Hub.Unwatch; have the relay never
// tell its supervisor the watch went off; have the screen ignore on: false.
func TestTheBoxsScreenReachesTheHubOnlyWhileWatched(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		site := newPaintSite(t)
		box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
		if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
			t.Fatalf("ensure answered %+v", got)
		}
		model := box.MCP(t, crossJob)
		model.Initialize("2025-11-25", map[string]any{})
		if r := model.Call("browser_navigate", map[string]any{"url": site.srv.URL + "/"}); r.Error != nil || r.IsError {
			t.Fatalf("the first navigate was answered %+v %q", r.Error, r.Text())
		}
		raw, err := screen.NewHub(screen.HubOptions{Launch: uuid.MustParse(crossJob), Turn: "run-1", Seat: "dev",
			Serving: true, Limits: screen.NewLimits(nil), Publisher: quietPublisher(t)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close(false) })
		hub := &heardHub{Hub: raw, came: make(chan struct{}, 1)}
		routes, _, _ := bridged(t, hub)
		relay := box.Relay(t, routes, crossJob)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("the relay's log:\n%s", relay.LogText())
			}
		})
		// UNWATCHED: the relay's poll held at the hub's level, its state and its
		// check-in of the job, no frame.
		_, at := hub.next(t, "the relay's poll held at level 0", 0, polledAt(hub, 0))
		hub.next(t, "the relay's state", 0, func(h heard) bool { return h.verb == "state" })
		checkin, _ := hub.next(t, "the relay's check-in", 0, func(h heard) bool { return h.verb == "checkin" })
		var said struct {
			Job        string                     `json:"job"`
			Supervisor browser.SupervisorPresence `json:"supervisor"`
		}
		if err = json.Unmarshal(checkin.body, &said); err != nil || said.Job != crossJob ||
			said.Supervisor != browser.SupervisorAnswering {
			t.Errorf("the relay checked in with %s (%v), want its job and its supervisor answering", checkin.body, err)
		}
		hub.mu.Lock()
		for _, h := range hub.all {
			if h.verb == "frame" {
				t.Errorf("the hub was handed frame %d before anybody watched", h.meta.Seq)
				break
			}
		}
		hub.mu.Unlock()
		// WATCHED: the screen starts, and the page's new colour reaches the hub.
		if err = hub.Watch("node-a", 1, nil, 0); err != nil {
			t.Fatal(err)
		}
		site.paint(t, model, "green", green.css())
		hub.next(t, "a frame of the green page", at, func(h heard) bool { return h.verb == "frame" && shows(t, h, green) })
		// UNWATCHED AGAIN: Unwatch moves the hub's answer at once, never a
		// lapse waited out; once the relay polls at that level, the page
		// repaints, and is watched again.
		if err = hub.Unwatch("node-a", 2); err != nil {
			t.Fatal(err)
		}
		if a, err := hub.Answer(browser.PollQuery{}); err != nil || a.Level != 2 || a.Watch.On {
			t.Fatalf("right after Unwatch the hub answers %+v (%v), want level 2 with nobody watching", a, err)
		}
		_, at = hub.next(t, "the relay's poll at the level that stopped its screen", at, polledAt(hub, 2))
		site.paint(t, model, "yellow", yellow.css())
		if err = hub.Watch("node-a", 3, nil, 0); err != nil {
			t.Fatal(err)
		}
		first, at := hub.next(t, "a frame of the yellow page", at, func(h heard) bool {
			return h.verb == "frame" && shows(t, h, yellow)
		})
		var last browser.FrameMeta
		hub.mu.Lock()
		for _, h := range hub.all[:at-1] {
			if h.verb == "frame" {
				last = h.meta
			}
		}
		hub.mu.Unlock()
		if first.meta.Capture != browser.CaptureScreenshot || first.meta.Seq != last.Seq+1 {
			t.Errorf("the first frame of the page repainted unwatched is a %s numbered %d, want the capture that "+
				"opens the screen, one past the last frame sent before it, %d", first.meta.Capture, first.meta.Seq,
				last.Seq)
		}
		// A BURST OF PAINT ends on its last colour, which the captures after a
		// change send until two agree.
		colours := make([]string, 0, 13)
		for range 4 {
			colours = append(colours, green.css(), yellow.css(), green.css())
		}
		site.paint(t, model, "burst", append(colours, magenta.css())...)
		hub.next(t, "a frame of the burst's last colour", at, func(h heard) bool {
			return h.verb == "frame" && shows(t, h, magenta)
		})
	})
}

// THE BOX'S SCREEN REACHES A PERSON'S STREAM ACROSS THE FLEET: the case above
// with the fleet's half in place of Hub.Watch, the bridge's node holding the
// seat and answering its view subject over the bridge's openings, and a viewer
// node's follower feeding a person's stream, both on one broker. The stream is
// handed a frame of the page's new colour; once the follower has ended with
// the stream's close the hub is unwatched, and its relay polls at the level
// that stopped its screen; watched again, a burst's last colour reaches the
// stream. On both pins.
//
// Mutation: keep a node's lease past its unwatch, and the hub is still watched
// once the follower that asked for it has ended.
func TestTheBoxsScreenReachesAPersonsStreamAcrossTheFleet(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		site := newPaintSite(t)
		box := boxhelpertest.Start(t, env, boxhelpertest.Options{})
		if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
			t.Fatalf("ensure answered %+v", got)
		}
		model := box.MCP(t, crossJob)
		model.Initialize("2025-11-25", map[string]any{})
		if r := model.Call("browser_navigate", map[string]any{"url": site.srv.URL + "/"}); r.Error != nil || r.IsError {
			t.Fatalf("the first navigate was answered %+v %q", r.Error, r.Text())
		}
		// THE SEAT'S HOLDER, node-b: the job's hub broadcasting through the
		// node's publisher, the bridge's routes over it, the seat's lease, and
		// the node's view server over the bridge's openings.
		broker, leases := memory.NewBroker(), coordmemory.New()
		wires, err := screen.NewWires(recordseal.OneKey("k1", "the fleet case's key material"))
		if err != nil {
			t.Fatal(err)
		}
		publisher, err := screen.NewPublisher(screen.PublisherOptions{Broker: startedQueue(t, broker), Wires: wires})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { publisher.Close(context.WithoutCancel(t.Context())) })
		raw, err := screen.NewHub(screen.HubOptions{Launch: uuid.MustParse(crossJob), Turn: "run-1", Seat: "dev",
			Serving: true, Limits: screen.NewLimits(nil), Publisher: publisher})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close(false) })
		hub := &heardHub{Hub: raw, came: make(chan struct{}, 1)}
		routes, bridge, seat := bridged(t, hub)
		const owner = "node-b:5c1e0d2a-0000-4000-8000-0000000000b2"
		if lease, _, err := leases.TryAcquire(t.Context(), coord.SeatResource(seat),
			coord.AcquireOptions{Owner: owner, TTL: time.Hour}); err != nil || lease == nil {
			t.Fatalf("hold the seat for node-b: %v", err)
		}
		bridge.SeatReady(seat)
		stop, err := screen.ServeViews(t.Context(), screen.ViewServerOptions{Node: "node-b", Owner: owner,
			Held:   signedasktest.Uncounted,
			Broker: startedQueue(t, broker), Wires: wires, Openings: heldOpenings{bridge: bridge},
			Answers: queue.NewAnswerBudget(nil)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		relay := box.Relay(t, routes, crossJob)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("the relay's log:\n%s", relay.LogText())
			}
		})
		_, at := hub.next(t, "the relay's poll held at level 0", 0, polledAt(hub, 0))
		// A PERSON WATCHING from node-a, through its follower of the job.
		run := sandbox.PendingRun{TurnID: "run-1", AgentID: seat.String(), LaunchID: crossJob,
			Status: sandbox.StatusRunning, Launch: sandbox.LaunchRecord{Browser: readyAtFloor()}}
		person := uuid.New()
		watch := func() (*screen.Followers, *screen.Stream) {
			followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: "node-a",
				Broker: startedQueue(t, broker), Leases: leases, Wires: wires, Records: records{run: run}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { followers.Close(context.WithoutCancel(t.Context())) })
			admitted, err := followers.Admit(screen.WatchSpec{Run: run, Found: true,
				LaunchID: uuid.MustParse(crossJob), Session: uuid.New(), Person: person, Name: "jane"})
			if err != nil {
				t.Fatal(err)
			}
			s, err := followers.Watch(t.Context(), admitted)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			return followers, s
		}
		followers, stream := watch()
		next(t, "the holder's view naming the person as the viewer", stream, func(r screen.Record) bool {
			return r.View != nil && r.View.Outcome == screen.OutcomeReady && len(r.View.Watchers) == 1 &&
				r.View.Watchers[0].Name == "jane" && r.View.Watchers[0].You
		})
		site.paint(t, model, "green", green.css())
		next(t, "a frame of the green page", stream, func(r screen.Record) bool {
			return r.Frame != nil && shows(t, heard{meta: *r.Frame, jpeg: r.JPEG}, green)
		})
		// THE STREAM'S CLOSE: its follower unwatches the job as it ends, and
		// the followers' close waits for it, so the hub is unwatched by then,
		// and its relay polls at the level that stopped its screen.
		stream.Close()
		followers.Close(t.Context())
		answer, err := raw.Answer(browser.PollQuery{})
		if err != nil || answer.Watch.On {
			t.Fatalf("once the follower of the closed stream ended the hub answers %+v (%v), want nobody "+
				"watching", answer, err)
		}
		hub.next(t, "the relay's poll at the level that stopped its screen", at, polledAt(hub, answer.Level))
		// WATCHED AGAIN: a burst of paint ends on its last colour.
		_, stream = watch()
		colours := make([]string, 0, 13)
		for range 4 {
			colours = append(colours, green.css(), yellow.css(), green.css())
		}
		site.paint(t, model, "burst", append(colours, magenta.css())...)
		next(t, "a frame of the burst's last colour", stream, func(r screen.Record) bool {
			return r.Frame != nil && shows(t, heard{meta: *r.Frame, jpeg: r.JPEG}, magenta)
		})
	})
}

// crossHolding is a box of one pin whose model is on a held page, its job's
// hub asking a control of the job's lease on the memory twin (S4's class),
// the real bridge's routes over the hub, the bridge and the seat its session
// is the run of, and the job's real relay; the job's control as its holder
// carries out a hand-back and its run's wait, and its session's fence.
type crossHolding struct {
	box      *boxhelpertest.Box
	page     *boxhelpertest.HeldPage
	model    *boxhelpertest.MCP
	hub      *heardHub
	job      *control.Job
	boundary provenance.Boundary
	leases   *coordmemory.Backend
	book     *tracedHolds
	bridge   *mcpbridge.Bridge
	seat     uuid.UUID
	launch   uuid.UUID
	seen     int
}

// tracedHolds is a node's hold book as a case reads it: every hold its
// controls traced, each told on came.
type tracedHolds struct {
	mu   sync.Mutex
	held []control.Held
	came chan struct{}
}

func (*tracedHolds) Opened(context.Context, control.Held) error { return nil }
func (*tracedHolds) Ended(context.Context, control.Held) error  { return nil }

func (b *tracedHolds) Published(_ context.Context, h control.Held) error {
	b.mu.Lock()
	b.held = append(b.held, h)
	b.mu.Unlock()
	select {
	case b.came <- struct{}{}:
	default:
	}
	return nil
}

// crossHold stands a crossHolding up for env, its box as o differs from the
// engine's, once the relay has polled the hub.
func crossHold(t *testing.T, env boxhelpertest.Env, o boxhelpertest.Options) *crossHolding {
	t.Helper()
	c := &crossHolding{page: boxhelpertest.NewHeldPage(t), boundary: provenance.NewBoundary(),
		leases: coordmemory.New(), launch: uuid.MustParse(crossJob), book: &tracedHolds{came: make(chan struct{}, 1)}}
	box := boxhelpertest.Start(t, env, o)
	if got := box.Ensure(t); got.Verdict != browser.EnsureReady {
		t.Fatalf("ensure answered %+v", got)
	}
	c.box = box
	c.model = box.MCP(t, crossJob)
	c.model.Initialize("2025-11-25", map[string]any{})
	if r := c.model.Call("browser_navigate", map[string]any{"url": c.page.URL()}); r.Error != nil || r.IsError {
		t.Fatalf("the first navigate was answered %+v %q", r.Error, r.Text())
	}
	controls, err := control.NewControls(t.Context(), c.leases, c.book)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
	c.job, err = controls.Open(control.JobOptions{Launch: c.launch, Turn: "run-1", Seat: "dev",
		Boundary: c.boundary})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := screen.NewHub(screen.HubOptions{Launch: c.launch, Turn: "run-1", Seat: "dev", Serving: true,
		Limits: screen.NewLimits(nil), Publisher: quietPublisher(t), Control: c.job})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close(false) })
	c.hub = &heardHub{Hub: raw, came: make(chan struct{}, 1)}
	var routes string
	routes, c.bridge, c.seat = bridged(t, c.hub)
	relay := box.Relay(t, routes, crossJob)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the relay's log:\n%s", relay.LogText())
		}
	})
	_, c.seen = c.hub.next(t, "the relay's first poll", 0, func(h heard) bool { return h.verb == "poll" })
	return c
}

// take is a person's take of the job's browser on the twin, jane holding it,
// and its owner and epoch.
func (c *crossHolding) take(t *testing.T) (coord.BrowserControlOwner, int64) {
	t.Helper()
	owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	taken, _, err := c.leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: c.launch,
		Turn: uuid.New(), Seat: uuid.New(), Owner: owner, Holder: coord.BrowserControlHolder{Seat: "jane"}},
		coord.BrowserControlTTL)
	if err != nil {
		t.Fatalf("the take on the twin: %v", err)
	}
	return owner, taken.Current.Epoch
}

// boxSays waits for the next state the box sent its hub reporting the job's
// hold at epoch in phase, or none where phase is empty.
func (c *crossHolding) boxSays(t *testing.T, what string, epoch int64, phase browser.HoldPhase) {
	t.Helper()
	_, c.seen = c.hub.next(t, what, c.seen, func(h heard) bool {
		var s browser.State
		if h.verb != "state" || json.Unmarshal(h.body, &s) != nil {
			return false
		}
		if phase == "" {
			return s.Hold == nil
		}
		return s.Hold != nil && *s.Hold == browser.StateHold{Job: crossJob, Epoch: epoch, Phase: phase}
	})
}

// traced is the hold of epoch the job's control traced, waiting within
// crossWithin for it.
func (c *crossHolding) traced(t *testing.T, what string, epoch int64) control.Held {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), crossWithin)
	defer cancel()
	for {
		c.book.mu.Lock()
		i := slices.IndexFunc(c.book.held, func(h control.Held) bool { return h.Tenure.Epoch == epoch })
		var h control.Held
		if i >= 0 {
			h = c.book.held[i]
		}
		c.book.mu.Unlock()
		if i >= 0 {
			return h
		}
		select {
		case <-c.book.came:
		case <-ctx.Done():
			t.Fatalf("no hold of epoch %d was traced %s within %s", epoch, what, crossWithin)
		}
	}
}

// stated is the hold the hub answers its relay's polls with now.
func (c *crossHolding) stated(t *testing.T) browser.Hold {
	t.Helper()
	answer, err := c.hub.Answer(browser.PollQuery{})
	if err != nil || answer.Hold == nil {
		t.Fatalf("the hub answers %+v (%v), want a hold stated", answer, err)
	}
	return *answer.Hold
}

// A TAKEN BROWSER HOLDS THE AGENT OFF AND TELLS IT ONCE ACROSS THE WIRE, both
// pins, each its Node, on the real supervisor, relay and bridge, the hub asking
// the job's control of its lease on the memory twin: a take while the model's
// call awaits its page holds once that call returns whole; a call while held
// gets the hub's refusal; an ended lease, or a hand-back with a note, has the
// next call refused once in the hub's words, byte for byte, the note fenced as
// the person's, the trace keeping the box's report, the result and the note;
// an end the run's wait told, the box drops; a stuck call gets the hub's cut.
//
// Mutations, each red: no hold, or no ended; nothing refused while held; no
// cut; no deny-once, report or note; the note fenced as a page's; no told, or
// no end the box drops for it.
func TestATakenBrowserHoldsTheAgentOffAndTellsItOnceAcrossTheWire(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := crossHold(t, env, boxhelpertest.Options{})
		running := c.model.Begin("browser_evaluate", map[string]any{"function": c.page.Await("taken")})
		c.page.Arrived("taken")
		owner, epoch := c.take(t)
		c.boxSays(t, "the box arming over the running call", epoch, browser.HoldArming)
		c.page.Release("taken")
		if r := running.Await(); r.Error != nil || r.IsError || !strings.Contains(r.Text(), "released taken") {
			t.Errorf("the call running at the take was answered %+v %q, want its own result", r.Error, r.Text())
		}
		c.boxSays(t, "the box holding once the call returned", epoch, browser.HoldHeld)
		refusal := c.stated(t).Refusal
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || !r.IsError || r.Text() != refusal ||
			!strings.Contains(refusal, "jane") {
			t.Errorf("a call while held was answered %+v %q, want an error of the hub's refusal %q naming jane",
				r.Error, r.Text(), refusal)
		}
		if _, ended, err := c.leases.EndBrowserControl(t.Context(), c.launch, owner, epoch,
			coord.ControlReleased); err != nil || !ended {
			t.Fatalf("release the control on the twin: %v, %v", ended, err)
		}
		c.boxSays(t, "the box letting go once the lease ended", 0, "")
		words := c.hub.ended(t, epoch)
		if !strings.Contains(words, "jane") || !strings.HasSuffix(words, ", and let it go.") {
			t.Errorf("the hub worded the end %q, want jane's release", words)
		}
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || !r.IsError ||
			r.Text() != words+"\n\n"+browser.ClosingWords {
			t.Errorf("the first call once the lease ended was answered %+v %q, want an error of the hub's words "+
				"for the end, then the closing words", r.Error, r.Text())
		}
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || r.IsError {
			t.Errorf("the call after it was answered %+v %q, want it run", r.Error, r.Text())
		}
		held := c.traced(t, "once the lease ended", epoch)
		if r := held.Report; held.Tenure.Epoch != epoch || held.Tenure.EndedBy != coord.ControlReleased ||
			held.Tenure.Holder.Seat != "jane" || !held.HeldOff || held.ArmedAt.IsZero() || r == nil ||
			r.ModelRefused != 1 || r.Cut || r.Hubs != 1 || len(r.Origins) != 0 {
			t.Errorf("the hold was traced as %+v with the report %+v, want epoch %d released by jane, armed, the "+
				"agent held off, and the box's report of one call refused by one hub, nothing cut", held, r, epoch)
		}

		// THE HAND-BACK, of a second take, with a note.
		owner, epoch = c.take(t)
		c.boxSays(t, "the box holding the second take", epoch, browser.HoldHeld)
		const note = "Signed in and approved the invoice.\nThe export is in Downloads."
		if got, why := c.job.HandBack(t.Context(), owner, epoch, control.HandBack{Result: browser.HandBackDone,
			Note: note}); got != control.InputDelivered {
			t.Fatalf("the hand-back was answered %s (%s), want it delivered", got, why)
		}
		c.boxSays(t, "the box letting go once the hand-back ended the lease", 0, "")
		words = c.hub.ended(t, epoch)
		fenced := provenance.LabelForHosted("dev", provenance.SourceBrowserHandBack,
			[]provenance.Author{{Kind: iam.ActorHuman, Seat: "jane"}}, true).Fence(c.boundary, note)
		if !strings.HasPrefix(words, "jane had control of your browser from ") || !strings.HasSuffix(words,
			", and handed it back, saying they did what they took it for. Their note:\n"+fenced) {
			t.Errorf("the hub worded the hand-back %q, want jane's, saying she did what she took it for, then "+
				"her note fenced as her words", words)
		}
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || !r.IsError ||
			r.Text() != words+"\n\n"+browser.ClosingWords {
			t.Errorf("the first call once the hand-back ended the lease was answered %+v %q, want an error of "+
				"the hub's words for the hand-back, then the closing words", r.Error, r.Text())
		}
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || r.IsError {
			t.Errorf("the call after it was answered %+v %q, want it run", r.Error, r.Text())
		}
		if handed := c.traced(t, "once the hand-back ended the lease", epoch); handed.Tenure.EndedBy !=
			coord.ControlHandedBack || handed.Result != browser.HandBackDone || handed.Note != note {
			t.Errorf("the hand-back was traced as %+v, want it handed back, done, with the note", handed)
		}

		// THE WAIT, over a third take: it answers every end no wait told, the
		// third's with the box's report of it, and the box, told so, drops that
		// end, which no call was refused for.
		owner, epoch = c.take(t)
		c.boxSays(t, "the box holding the third take", epoch, browser.HoldHeld)
		if _, ended, err := c.leases.EndBrowserControl(t.Context(), c.launch, owner, epoch,
			coord.ControlReleased); err != nil || !ended {
			t.Fatalf("release the third control on the twin: %v, %v", ended, err)
		}
		c.boxSays(t, "the box letting go once the third lease ended", 0, "")
		got, err := c.job.Wait(t.Context(), crossWithin)
		if err != nil || got.Outcome != control.OutcomeEnded || len(got.Ends) != 3 ||
			got.Ends[1].EndedBy != coord.ControlHandedBack || got.Ends[2].EndedBy != coord.ControlReleased ||
			got.Ends[2].By != "jane" || got.Ends[2].Tabs == nil {
			t.Fatalf("the run's wait answered %+v (%v), want the three ends no wait told, oldest first, the "+
				"third's with its box's report", got, err)
		}
		c.box.AwaitLogged(t, "the box dropping the end the wait told", "wait_told", func(f json.RawMessage) bool {
			var told struct {
				Epoch   int64 `json:"epoch"`
				Dropped bool  `json:"dropped"`
			}
			return json.Unmarshal(f, &told) == nil && told.Epoch == epoch && told.Dropped
		})
		if r := c.model.Call("browser_snapshot", nil); r.Error != nil || r.IsError {
			t.Errorf("the first call once the wait told the third end was answered %+v %q, want it run",
				r.Error, r.Text())
		}

		short := crossHold(t, env, boxhelpertest.Options{Config: map[string]any{
			"control": map[string]any{"arm_limit_ms": 1500}}})
		stuck := short.model.Begin("browser_evaluate", map[string]any{"function": short.page.Await("never")})
		short.page.Arrived("never")
		owner, epoch = short.take(t)
		if r := stuck.Await(); r.Error != nil || !r.IsError || r.Text() != short.stated(t).Cut {
			t.Errorf("a call running at the arming bound was answered %+v %q, want an error of the hub's cut",
				r.Error, r.Text())
		}
		short.boxSays(t, "the box holding once the bound cut the call off", epoch, browser.HoldHeld)
		if _, ended, err := short.leases.EndBrowserControl(t.Context(), short.launch, owner, epoch,
			coord.ControlReleased); err != nil || !ended {
			t.Fatalf("release the short control on the twin: %v, %v", ended, err)
		}
		if r := short.traced(t, "once the cut hold ended", epoch).Report; r == nil || !r.Cut || r.ModelRefused != 0 {
			t.Errorf("the cut hold's trace carries the report %+v, want the box's, saying the call was cut", r)
		}
	})
}

// heldJob is the bridge's openings as the input server finds a job's control,
// as the engine adapts them: the bridge's verdict, and the case's one job
// wherever the bridge serves its opening.
type heldJob struct {
	bridge *mcpbridge.Bridge
	job    *control.Job
}

func (o heldJob) Opening(seat uuid.UUID, turn, launch string) (*control.Job, httprelay.Verdict) {
	b, verdict := o.bridge.ScreenOf(seat, turn, launch)
	if b == nil {
		return nil, verdict
	}
	return o.job, verdict
}

// acting is a person acting in a crossHolding's browser from node-a: node-b's
// incarnation holds the seat and answers the input channel from the bridge's
// openings, node-a asks it as the route serving the person does, and node-a
// watches the job, so the box sends the frames a person's points are read
// from. owner and epoch are the person's tenure, seq their last batch, and
// handOn the panel's figures their next batch carries.
type acting struct {
	*crossHolding
	inputs     *control.Inputs
	owner      coord.BrowserControlOwner
	epoch, seq int64
	watched    int64
	handOn     []browser.LatencySample
}

// actOn arms c for a person's input across the channel, watches the job, and
// takes its browser for the person once the box holds it.
func actOn(t *testing.T, c *crossHolding) *acting {
	t.Helper()
	broker := memory.NewBroker()
	wires, err := control.NewWires(recordseal.OneKey("k1", "the input case's key material"))
	if err != nil {
		t.Fatal(err)
	}
	const holder = "node-b:5c1e0d2a-0000-4000-8000-0000000000b2"
	if lease, _, err := c.leases.TryAcquire(t.Context(), coord.SeatResource(c.seat),
		coord.AcquireOptions{Owner: holder, TTL: time.Hour}); err != nil || lease == nil {
		t.Fatalf("hold the seat for node-b: %v", err)
	}
	c.bridge.SeatReady(c.seat)
	stop, err := control.ServeInputs(t.Context(), control.InputServerOptions{Node: "node-b", Owner: holder,
		Broker: startedQueue(t, broker), Wires: wires, Openings: heldJob{bridge: c.bridge, job: c.job},
		Held: signedasktest.Uncounted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	a := &acting{crossHolding: c}
	if a.inputs, err = control.NewInputs(control.InputsOptions{Node: "node-a", Broker: startedQueue(t, broker),
		Leases: c.leases, Wires: wires}); err != nil {
		t.Fatal(err)
	}
	a.watch(t)
	a.owner, a.epoch = c.take(t)
	c.boxSays(t, "the box holding for the person", a.epoch, browser.HoldHeld)
	return a
}

// watch renews node-a's watch of the job, as its follower does.
func (a *acting) watch(t *testing.T) {
	t.Helper()
	a.watched++
	if err := a.hub.Watch("node-a", a.watched, nil, 0); err != nil {
		t.Fatal(err)
	}
}

// frame is the newest frame the box sent its hub, the one the person's panel
// shows as they point: waiting within crossWithin for the first.
func (a *acting) frame(t *testing.T) browser.FrameMeta {
	t.Helper()
	newest, _ := a.hub.next(t, "a frame of the page", 0, func(h heard) bool { return h.verb == "frame" })
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	for i := len(a.hub.all) - 1; i >= 0; i-- {
		if a.hub.all[i].verb == "frame" {
			return a.hub.all[i].meta
		}
	}
	return newest.meta
}

// act is the person's next batch of events, its points read from the newest
// frame, asked of the seat's holder through the channel as their node asks
// it, with the figures handed on: their take and the watch renewed first, and
// the batch asked again unchanged while its outcome is pending or unheard, as
// the route's retry is, until the box played it within crossWithin.
func (a *acting) act(t *testing.T, events ...browser.Event) control.InputHeard {
	t.Helper()
	a.seq++
	f := a.frame(t)
	for i := range events {
		if events[i].Frame != nil {
			events[i].Frame = &browser.FrameRef{Boot: f.Boot, Seq: f.Seq}
		}
	}
	b := browser.Batch{Seq: a.seq, Boot: f.Boot, Events: events}
	ctx, cancel := context.WithTimeout(t.Context(), crossWithin)
	defer cancel()
	for {
		if _, renewed, err := a.leases.RenewBrowserControl(ctx, a.launch, a.owner, a.epoch,
			coord.BrowserControlTTL); err != nil || !renewed {
			t.Fatalf("renew the take before batch %d: %v, %v", a.seq, renewed, err)
		}
		a.watch(t)
		heard, err := a.inputs.Ask(ctx, control.Input{Seat: a.seat, Turn: "run-1", Launch: a.launch,
			Owner: a.owner, Epoch: a.epoch, Batch: &b, Latency: a.handOn})
		switch {
		case err != nil:
			t.Fatalf("batch %d was played within no %s", a.seq, crossWithin)
		case heard.Answered && (heard.Result == control.InputApplied || heard.Result == control.InputRefused):
			a.handOn = nil
			return heard
		case heard.Answered && heard.Result != control.InputPending:
			t.Fatalf("batch %d was answered %+v, want it played", a.seq, heard)
		}
	}
}

// shown waits for the frame the box sent its hub whose tag names the person's
// batch seq, failing t on none within crossWithin.
func (a *acting) shown(t *testing.T, seq int64) {
	t.Helper()
	a.hub.next(t, fmt.Sprintf("frame tagged with batch %d", seq), 0, func(h heard) bool {
		return h.verb == "frame" && namesBatch(h.meta.Batch, a.epoch, seq)
	})
}

// tagged is whether a frame the box sent its hub named the person's batch seq
// in its tag.
func (a *acting) tagged(seq int64) bool {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	for _, h := range a.hub.all {
		if h.verb == "frame" && namesBatch(h.meta.Batch, a.epoch, seq) {
			return true
		}
	}
	return false
}

// namesBatch is whether tag lists batch seq of epoch.
func namesBatch(tag *browser.BatchTag, epoch, seq int64) bool {
	return tag != nil && tag.Epoch == epoch && slices.Contains(tag.Seqs, seq)
}

// boxFigures is each box_ms the frames the box sent its hub carried for a
// batch of the person's tenure, the first frame whose tag's newest batch is
// each, as the job's control takes them.
func (a *acting) boxFigures() []int64 {
	a.hub.mu.Lock()
	defer a.hub.mu.Unlock()
	seen := map[int64]bool{}
	var figures []int64
	for _, h := range a.hub.all {
		if b := h.meta.Batch; h.verb == "frame" && b != nil && b.Epoch == a.epoch && !seen[b.Newest()] {
			seen[b.Newest()] = true
			figures = append(figures, b.BoxMS)
		}
	}
	return figures
}

// listed waits for the next state the box sent its hub that found holds.
func (a *acting) listed(t *testing.T, what string, found func(browser.State) bool) {
	t.Helper()
	_, a.seen = a.hub.next(t, what, a.seen, func(h heard) bool {
		var s browser.State
		return h.verb == "state" && json.Unmarshal(h.body, &s) == nil && found(s)
	})
}

// played fails t unless heard says the box applied events, all of them, or,
// with why, applied events and refused the one after them for why.
func played(t *testing.T, what string, heard control.InputHeard, events int, why browser.RefusalReason) {
	t.Helper()
	p := heard.Played
	switch {
	case why == "" && (heard.Result != control.InputApplied || p.Applied != events || p.Index != nil):
		t.Fatalf("%s was played %+v, want its %d events applied", what, heard, events)
	case why != "" && (heard.Result != control.InputRefused || p.Applied != events || p.Index == nil ||
		*p.Index != events || p.Reason != why):
		t.Fatalf("%s was played %+v, want it refused %s at event %d", what, heard, why, events)
	}
}

// inputPage lays out, 300 px wide from x 20: a button #go at y 20 and a text
// field #name at 80, each beaconing as it is clicked or typed in; a password
// field #pin at 140; a button #ask at 200 whose click asks confirm() and
// beacons the answer; a popup select #pick at 260 beaconing its choice; and a
// field #word at 320 holding "Lovelace".
const inputPage = `<!doctype html><title>Input</title>
<style>body{margin:0} .at{position:absolute;left:20px;width:300px;height:30px}</style>
<button id=go class=at style="top:20px">Go</button><input id=name class=at style="top:80px">
<input id=pin type=password class=at style="top:140px"><button id=ask class=at style="top:200px">Ask</button>
<select id=pick class=at style="top:260px"><option value=tea>Tea</option><option value=coffee>Coffee</option></select>
<input id=word class=at style="top:320px" value=Lovelace>
<script>
const beacon = (what) => fetch('/beacon/' + what)
const at = (id) => document.getElementById(id)
at('go').addEventListener('click', () => beacon('go'))
for (const id of ['name', 'pin']) at(id).addEventListener('input', () => beacon(id + '-' + encodeURIComponent(at(id).value)))
at('ask').addEventListener('click', () => beacon('confirm-' + confirm('Send the invoice?')))
at('pick').addEventListener('change', () => beacon('pick-' + at('pick').value))
</script>`

// A PERSON'S CLICKS, TYPING AND ANSWERS LAND IN A REAL BROWSER ACROSS THE
// WIRE, each batch asked of the seat's holder through the input channel and
// played by the box helper in a pinned Chromium as the real relay polls the
// job's control through the bridge, its outcome handed back the same way: a
// click lands, as the page's beacon says; text lands whole in a text field,
// refused sensitive_field in a password field; a confirm() is answered by a
// dialog event, a select's option chosen by a select event; a copy hands the
// field's text back uncut; a frame after a batch carries its tag, none the
// click opening the confirm(); and the hold's trace has the box's figures and
// the panel's, once a batch. Both pins, each its Node. Mutations, each red:
// drop the guard (the box's); queue no batch; hand back no copied text, or no
// figures; hand the control no tag; tell the screen of a batch under a dialog.
func TestAPersonsClicksTypingAndAnswersLandInARealBrowserAcrossTheWire(t *testing.T) {
	// THE BOX'S WINDOW IS NO SUBJECT OF THIS CASE: a loaded machine may draw a
	// batch's change past it, which would be let go, so it is a minute here.
	window := map[string]any{"frames": map[string]any{"tag_drop_ms": browser.MaxLatencyMS}}
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		c := crossHold(t, env, boxhelpertest.Options{Config: window})
		c.page.Serve("/input", inputPage)
		if r := c.model.Call("browser_navigate", map[string]any{"url": c.page.URL() + "input"}); r.Error != nil ||
			r.IsError {
			t.Fatalf("the navigate to the input page was answered %+v %q", r.Error, r.Text())
		}
		a := actOn(t, c)
		beacons := 0
		beaconed := func(what, want string) {
			t.Helper()
			beacons++
			if got := a.page.Beacons(beacons)[beacons-1]; got != want {
				t.Errorf("the page beaconed %s as %q, want %q", what, got, want)
			}
		}
		played(t, "the click", a.act(t, clickAt(170, 35)), 1, "")
		beaconed("the click", "go")
		const words = "Grüße, Jane ✓"
		played(t, "the text typed in #name", a.act(t, clickAt(170, 95), typedText(words)), 2, "")
		beaconed("the text typed", "name-"+words)
		typed := a.seq
		a.shown(t, typed)
		a.handOn = []browser.LatencySample{{Seq: typed, KeyToPaintMS: 140}}
		played(t, "the text typed in the password field", a.act(t, clickAt(170, 155), typedText("1234")), 1,
			browser.RefusedSensitiveField)

		// A BATCH GIVES EACH MEASURE ONE FIGURE: the panel's second for the
		// typed batch is dropped.
		a.handOn = []browser.LatencySample{{Seq: typed, KeyToPaintMS: 9000}, {Seq: a.seq, KeyToPaintMS: 95}}
		played(t, "the click that asks confirm()", a.act(t, clickAt(170, 215)), 1, "")
		asking := a.seq
		var dialog string
		a.listed(t, "the confirm listed", func(s browser.State) bool {
			if len(s.Dialogs) != 1 || s.Dialogs[0].Type != browser.DialogConfirm {
				return false
			}
			dialog = s.Dialogs[0].ID
			return true
		})
		played(t, "the confirm's answer", a.act(t, browser.Event{Kind: browser.EventDialog, Dialog: dialog,
			Action: string(browser.DialogAccept)}), 1, "")
		beaconed("the confirm's answer", "confirm-true")
		a.shown(t, a.seq)

		played(t, "the click on the select", a.act(t, clickAt(170, 275)), 1, "")
		var offer string
		a.listed(t, "the select's options offered", func(s browser.State) bool {
			if s.Select == nil || len(s.Select.Options) != 2 || s.Select.Options[1].Value != "coffee" {
				return false
			}
			offer = s.Select.ID
			return true
		})
		played(t, "the choice", a.act(t, browser.Event{Kind: browser.EventSelect, Select: offer,
			Value: "coffee"}), 1, "")
		beaconed("the choice", "pick-coffee")

		selectAll := browser.Event{Kind: browser.EventKey, Action: string(browser.KeyPress), Code: browser.CodeKeyA,
			Modifiers: []browser.Modifier{browser.ModifierControl}}
		copied := a.act(t, clickAt(170, 335), selectAll, browser.Event{Kind: browser.EventCopy})
		played(t, "the copy", copied, 3, "")
		if copied.Played.Copied != "Lovelace" || copied.Played.CopiedCut {
			t.Errorf("the copy handed back %q, cut %t, want Lovelace whole", copied.Played.Copied,
				copied.Played.CopiedCut)
		}

		// THE TRACE'S FIGURES, once the frame showing the last batch came: at
		// most nineteen samples, so the nearest rank's p95 is the largest.
		a.shown(t, a.seq)
		if a.tagged(asking) {
			t.Errorf("a frame came tagged with batch %d, the click that opened the confirm(), want none", asking)
		}
		if _, ended, err := a.leases.EndBrowserControl(t.Context(), a.launch, a.owner, a.epoch,
			coord.ControlReleased); err != nil || !ended {
			t.Fatalf("release the control on the twin: %v, %v", ended, err)
		}
		l, box := a.traced(t, "once the person let go", a.epoch).Latency, a.boxFigures()
		if l == nil || l.KeyToPaint == nil || *l.KeyToPaint != (types.LatencyMeasure{Samples: 2, P50MS: 95,
			P95MS: 140}) || l.Box == nil || l.Box.Samples != len(box) || l.Box.P95MS != slices.Max(box) ||
			!slices.Contains(box, l.Box.P50MS) || l.Box.P50MS > l.Box.P95MS {
			t.Errorf("the hold's trace carries the latency %s, want the panel's two figures, 95 and 140, and the "+
				"box's of the frames tagged, %v", latencyOf(l), box)
		}
	})
}

// latencyOf is l as a failure says it.
func latencyOf(l *types.HoldLatency) string {
	if l == nil {
		return "none"
	}
	measure := func(m *types.LatencyMeasure) string {
		if m == nil {
			return "none"
		}
		return fmt.Sprintf("%+v", *m)
	}
	return "key_to_paint " + measure(l.KeyToPaint) + ", box " + measure(l.Box)
}

// clickAt is a person's left click at x, y, on the frame the batch names.
func clickAt(x, y float64) browser.Event {
	return browser.Event{Kind: browser.EventMouse, Action: string(browser.MouseClick), X: &x, Y: &y,
		Button: browser.ButtonLeft, Frame: &browser.FrameRef{}}
}

// typedText is words as a person types them into the field in focus.
func typedText(words string) browser.Event {
	return browser.Event{Kind: browser.EventText, Text: words, Source: browser.SourceTyped}
}
