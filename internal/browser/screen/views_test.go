package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// The holder's half of a watch: the view server answering only for the
// incarnation the seat's lease names, from the hub the bridge's verdict finds,
// with only what its asker lacks, each reply holding its weight of the node's
// answer budget.

// The holder the cases' requests name, the node asking, and the seat.
const (
	viewOwner = "node-b:1d5c7e9a-0000-4000-8000-0000000000b1"
	viewAsker = "node-a"
)

var viewSeat = uuid.MustParse("7c1e3a5d-9b2f-4e60-8a14-3d5f7b9e1c20")

// openingsOf is a stand-in for the bridge's openings: one verdict and one hub
// for every job, counting what it was asked.
type openingsOf struct {
	mu      sync.Mutex
	verdict httprelay.Verdict
	hub     *Hub
	asked   int
}

func (o *openingsOf) Opening(uuid.UUID, string, string) (*Hub, httprelay.Verdict) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked++
	return o.hub, o.verdict
}

// answerMeter is a budget's meter, keeping the bytes it last held and every
// kind it waited for.
type answerMeter struct {
	mu    sync.Mutex
	held  int64
	kinds []queue.AnswerKind
}

func (m *answerMeter) AnswerWaited(kind queue.AnswerKind, _ queue.AnswerOutcome, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kinds = append(m.kinds, kind)
}

func (m *answerMeter) AnswerHeld(bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held = bytes
}

func (m *answerMeter) holding() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held
}

// newViewServer is a view server of viewOwner's over openings, on budget.
func newViewServer(t *testing.T, openings Openings, budget *queue.AnswerBudget) *viewServer {
	t.Helper()
	s, err := buildViewServer(ViewServerOptions{Node: "node-b", Owner: viewOwner, Broker: noServer{},
		Held: signedasktest.Uncounted, Wires: suiteWires(), Openings: openings, Answers: budget})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// noServer is a broker the cases never register on: they hand the server its
// requests themselves.
type noServer struct{}

func (noServer) Serve(context.Context, string, int, queue.AnswerFunc) (queue.Unsubscribe, error) {
	return nil, errors.New("no broker")
}

// viewRequestOf is a request of mode for the cases' job, as a viewer's node
// asks it: a watch or an unwatch under the next number its node draws.
func viewRequestOf(mode viewMode) viewRequest {
	req := viewRequest{V: FleetWireVersion, ID: signedask.NewID(), Deadline: time.Now().Add(2 * time.Second),
		BudgetMS: 2000, Holder: viewOwner, Node: viewAsker, Seat: viewSeat, TurnID: "turn-1",
		LaunchID: uuid.MustParse(job), Mode: mode}
	if mode != modeRead {
		req.Order = nextOrder()
	}
	return req
}

// askView has s answer req as sealed by ch, and opens the reply: false for a
// request answered with nothing.
func askView[Q signedask.Request](t *testing.T, s *viewServer, ch *signedask.Channel[Q, viewReply], req Q) (viewReply,
	bool) {
	t.Helper()
	sealed, err := ch.SealRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	return answerSealed(t, s, sealed, req)
}

// answerSealed has s answer the sealed request req, and opens the reply.
func answerSealed[Q signedask.Request](t *testing.T, s *viewServer, sealed []byte, req Q) (viewReply, bool) {
	t.Helper()
	raw, err := s.answer(t.Context(), sealed)
	if err != nil || raw == nil {
		return viewReply{}, false
	}
	id, _ := req.Binding()
	rep, why, err := suiteWires().views.OpenReply(raw, id)
	if err != nil || why != "" {
		t.Fatalf("the reply did not open: %v %s", err, why)
	}
	return rep, true
}

// watched is whether h's answer to its relay says somebody watches.
func watched(t *testing.T, h *Hub) bool {
	t.Helper()
	a, err := h.Answer(browser.PollQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Watch.On
}

// levelOf is h's poll level: it moves only as the screen turns on or off.
func levelOf(t *testing.T, h *Hub) int {
	t.Helper()
	answer, err := h.Answer(browser.PollQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return answer.Level
}

// ONLY THE INCARNATION THE SEAT'S LEASE NAMES ANSWERS A VIEW, and only from the
// hub the bridge's verdict finds: a request naming another process of this
// node is answered moved; a seat this node has not finished taking, or has
// released, moved; one it holds with no opening of the job, not_running; an
// opening serving no browser, no_screen; and a serving hub its own word with
// its id.
//
// Mutation: answer from the hub whatever the verdict, and the seat held
// elsewhere is answered ready.
func TestOnlyTheIncarnationTheSeatsLeaseNamesAnswersAView(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		serving := newHub(t, job, NewLimits(nil))
		waiting, err := NewHub(HubOptions{Launch: uuid.MustParse(job), Limits: NewLimits(nil),
			Publisher: newPublisher(t, nowhere{})})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { waiting.Close(false) })
		for _, c := range []struct {
			name    string
			holder  string
			verdict httprelay.Verdict
			hub     *Hub
			want    holderAnswer
		}{
			{"another process of this node", "node-b:another", httprelay.Serve, serving, answerMoved},
			{"a seat held elsewhere", viewOwner, httprelay.Elsewhere, serving, answerMoved},
			{"a seat held with no opening of the job", viewOwner, httprelay.Refuse, nil, answerNotRunning},
			{"an opening with no browser", viewOwner, httprelay.Serve, nil, answerNoScreen},
			{"an opening whose browser does not serve yet", viewOwner, httprelay.Serve, waiting, answerNoScreen},
			{"a serving hub", viewOwner, httprelay.Serve, serving, answerReady},
		} {
			s := newViewServer(t, &openingsOf{verdict: c.verdict, hub: c.hub}, queue.NewAnswerBudget(nil))
			req := viewRequestOf(modeRead)
			req.Holder = c.holder
			rep, ok := askView(t, s, suiteWires().views, req)
			switch {
			case !ok:
				t.Errorf("%s: answered nothing, want %s", c.name, c.want)
			case rep.Answer != c.want || rep.Holder != viewOwner || rep.Request != req.ID:
				t.Errorf("%s: answered %s by %s to %s, want %s by %s to %s", c.name, rep.Answer, rep.Holder,
					rep.Request, c.want, viewOwner, req.ID)
			case c.want == answerReady && rep.Hub != serving.ID():
				t.Errorf("%s: answered for hub %q, want %q", c.name, rep.Hub, serving.ID())
			case c.want != answerReady && (rep.Hub != "" || rep.View != nil):
				t.Errorf("%s: answered %s naming hub %q with view %v, want neither", c.name, rep.Answer, rep.Hub,
					rep.View)
			}
		}
	})
}

// rawRequest is a request sent as written, for a case that sets what this
// build does not declare.
type rawRequest struct {
	id       string
	deadline time.Time
	body     map[string]any
}

func (r rawRequest) Binding() (string, time.Time) { return r.id, r.deadline }
func (r rawRequest) MarshalJSON() ([]byte, error) { return json.Marshal(r.body) }

// rawOf is req as a request sent as written, with edit's changes to its body.
func rawOf(t *testing.T, req viewRequest, edit func(body map[string]any)) rawRequest {
	t.Helper()
	encoded, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatal(err)
	}
	edit(body)
	return rawRequest{id: req.ID, deadline: req.Deadline, body: body}
}

// A VIEW REQUEST NAMING A MEMBER THIS BUILD DOES NOT DECLARE RUNS NOTHING: one
// carrying an unknown member, at its top or inside `after`, is answered
// undeclared, naming it, and takes no lease; sixty-five watchers, a negative
// count or one past its bound, a watcher with no person, a name past its
// bound, a watch drawn under no number and a read drawn under one are invalid
// and take none either. A name of iam.MaxLogin bytes, the longest
// iam.ActorFor gives, is taken.
//
// Mutations, each red: decode the request leniently, and the unknown members
// take the lease; bound a name at 32 bytes, and the longest login is refused;
// bound the count below alone, and the count past its bound takes the lease.
func TestAViewRequestNamingAMemberThisBuildDoesNotDeclareRunsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, queue.NewAnswerBudget(nil))
		raw, err := signedask.New[rawRequest, viewReply](ViewChannel, fleetRing,
			ClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		person := func(name string) Watcher { return Watcher{Person: uuid.New(), Name: name} }
		crowd := make([]Watcher, MaxNodeWatchers+1)
		for i := range crowd {
			crowd[i] = person(fmt.Sprintf("p%d", i))
		}
		for _, c := range []struct {
			name string
			edit func(body map[string]any)
			want holderAnswer
			why  string
		}{
			{"a member at the top", func(b map[string]any) { b["control"] = true }, answerUndeclared, "/control"},
			{"a member inside after", func(b map[string]any) {
				b["after"].(map[string]any)["extra"] = 1
			}, answerUndeclared, "/after/extra"},
			{"a later version", func(b map[string]any) { b["v"] = 2 }, answerUndeclared, "v is 2"},
			{"sixty-five watchers", func(b map[string]any) { b["watchers"] = crowd }, answerInvalid, "past 64"},
			{"a negative count", func(b map[string]any) { b["more"] = -1 }, answerInvalid, "more"},
			{"a count past its bound", func(b map[string]any) { b["more"] = maxMore + 1 }, answerInvalid, "more"},
			{"a watcher naming no person", func(b map[string]any) {
				b["watchers"] = []Watcher{{Name: "nobody"}}
			}, answerInvalid, "no person"},
			{"a name a byte past the longest login", func(b map[string]any) {
				b["watchers"] = []Watcher{person(strings.Repeat("a", iam.MaxLogin+1))}
			}, answerInvalid, "past"},
			{"a watch under no number", func(b map[string]any) { b["order"] = 0 }, answerInvalid, "order"},
			{"a read under a number", func(b map[string]any) { b["mode"] = string(modeRead) }, answerInvalid,
				"order"},
		} {
			before := levelOf(t, h)
			rep, ok := askView(t, s, raw, rawOf(t, viewRequestOf(modeWatch), c.edit))
			if !ok || rep.Answer != c.want || !strings.Contains(rep.Why, c.why) {
				t.Errorf("%s: answered %v %s %q, want %s naming %q", c.name, ok, rep.Answer, rep.Why, c.want, c.why)
			}
			if got := levelOf(t, h); got != before {
				t.Errorf("%s: the hub's level moved from %d to %d: the request took a lease", c.name, before, got)
			}
		}
		longest := viewRequestOf(modeWatch)
		longest.Watchers = []Watcher{person(strings.Repeat("a", iam.MaxLogin))}
		if rep, ok := askView(t, s, suiteWires().views, longest); !ok || rep.Answer != answerReady {
			t.Errorf("a watch naming a login of %d bytes was answered %s %q, want ready", iam.MaxLogin, rep.Answer,
				rep.Why)
		}
		if MaxWatcherNameBytes != iam.MaxLogin {
			t.Errorf("a watcher's name is bounded at %d bytes and a login at %d: every name iam.ActorFor gives "+
				"must fit", MaxWatcherNameBytes, iam.MaxLogin)
		}
	})
}

// A VIEW THE FLEET DID NOT SIGN IS ANSWERED WITH NOTHING: a request whose seal
// was changed, one sealed under a key this node does not hold, and a replay of
// a request already taken each get no reply, and none takes a lease.
//
// Mutations, each red: take a request under an unheld key as admitted, and it
// takes the lease; build the guard afresh for every request, and the replay
// is answered.
func TestAViewTheFleetDidNotSignIsAnsweredWithNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, queue.NewAnswerBudget(nil))
		elsewhere, err := signedask.New[viewRequest, viewReply](ViewChannel,
			recordseal.OneKey("k9", "another fleet's key material"), ClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		tampered := viewRequestOf(modeWatch)
		sealed, err := suiteWires().views.SealRequest(tampered)
		if err != nil {
			t.Fatal(err)
		}
		sealed[len(sealed)-1] ^= 0xff
		if rep, ok := answerSealed(t, s, sealed, tampered); ok {
			t.Errorf("a request whose seal was changed was answered %s", rep.Answer)
		}
		if rep, ok := askView(t, s, elsewhere, viewRequestOf(modeWatch)); ok {
			t.Errorf("a request under a key this node does not hold was answered %s", rep.Answer)
		}
		if got := levelOf(t, h); got != 0 {
			t.Errorf("an unsigned request took a lease: the hub's level is %d", got)
		}
		read := viewRequestOf(modeRead)
		once, err := suiteWires().views.SealRequest(read)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := answerSealed(t, s, once, read); !ok {
			t.Fatal("a signed read was answered with nothing")
		}
		if rep, ok := answerSealed(t, s, bytes.Clone(once), read); ok {
			t.Errorf("a replay of a request already taken was answered %s", rep.Answer)
		}
	})
}

// A REPLY CARRIES ONLY WHAT ITS ASKER LACKS: the view where the asker names
// another hub, holds a view of an earlier publication, or the view changed
// since it was last sent; the frame on the same rule, to a watch alone; and a
// read's view has no tabs, boot or rev, so the page's words cross the fleet
// only for a watch.
//
// Mutations, each red: always carry the frame, and an asker holding the
// newest is sent it again; pass the tabs in a read's view; carry only what
// the numbers say, and a view or frame the sender has not yet sent is missed.
func TestAReplyCarriesOnlyWhatItsAskerLacks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, queue.NewAnswerBudget(nil))
		ask := func(mode viewMode, last after) viewReply {
			t.Helper()
			req := viewRequestOf(mode)
			req.After = last
			rep, ok := askView(t, s, suiteWires().views, req)
			if !ok {
				t.Fatalf("a %s after %+v was answered with nothing", mode, last)
			}
			return rep
		}
		numbers := func(of *Hub) after {
			of.mu.Lock()
			defer of.mu.Unlock()
			return after{Hub: of.id, ViewN: of.viewN, FrameN: of.frameN}
		}
		boot := bootOf(8)
		if err := h.State(t.Context(), readOf(stateOf(boot, 1))); err != nil {
			t.Fatal(err)
		}
		read := ask(modeRead, after{})
		switch {
		case read.View == nil:
			t.Fatal("a first read was answered with no view")
		case read.Frame != nil || read.View.Tabs != nil || read.View.Boot != "" || read.View.Rev != 0:
			t.Errorf("a read was answered with frame %v, tabs %v, boot %q, rev %d: the page's words for no watch",
				read.Frame != nil, read.View.Tabs, read.View.Boot, read.View.Rev)
		}
		if first := ask(modeWatch, after{}); first.View == nil || first.View.Rev != 1 || len(first.View.Tabs) != 1 {
			t.Fatalf("a first watch was answered with view %+v, want the view with its tabs", first.View)
		}
		synctest.Wait()
		if err := post(t, h, boot, 1); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		sent := numbers(h)
		lacked := ask(modeWatch, after{Hub: sent.Hub, ViewN: sent.ViewN})
		switch {
		case lacked.Frame == nil || lacked.Frame.Meta.Seq != 1:
			t.Errorf("a watch holding no frame was answered with frame %v, want frame 1", lacked.Frame)
		case lacked.View != nil:
			t.Errorf("a watch holding the newest view was sent it again at #%d", lacked.N)
		}
		if holding := ask(modeWatch, sent); holding.Frame != nil || holding.View != nil {
			t.Errorf("a watch holding the newest of both was answered with frame %v, view %v, want neither",
				holding.Frame != nil, holding.View != nil)
		}
		if other := ask(modeWatch, after{Hub: "another hub", ViewN: sent.ViewN, FrameN: sent.FrameN}); other.Frame ==
			nil || other.View == nil {
			t.Errorf("a watch holding another hub's was answered with frame %v, view %v, want both",
				other.Frame != nil, other.View != nil)
		}

		// A SENDER HELD BY A BROKER THAT LAGS has sent neither the newer state
		// nor the frame: the numbers say the asker holds the newest, and the
		// reply carries both all the same.
		lag := shut(nowhere{})
		held := newHubOn(t, otherJob, NewLimits(nil), newPublisher(t, lag))
		t.Cleanup(lag.open)
		slow := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: held}, queue.NewAnswerBudget(nil))
		if err := held.Watch(viewAsker, nextOrder(), nil, 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := held.State(t.Context(), readOf(stateOf(boot, 2))); err != nil {
			t.Fatal(err)
		}
		if err := post(t, held, boot, 2); err != nil {
			t.Fatal(err)
		}
		req := viewRequestOf(modeWatch)
		req.LaunchID, req.After = uuid.MustParse(otherJob), numbers(held)
		if unsent, ok := askView(t, slow, suiteWires().views, req); !ok || unsent.View == nil ||
			unsent.View.Rev != 2 || unsent.Frame == nil {
			t.Errorf("a watch whose numbers name the newest the sender sent was answered %v with view %v and "+
				"frame %v, want the state and frame it has not sent", ok, unsent.View, unsent.Frame != nil)
		}
	})
}

// fullState is the state of boot whose view encoding/json writes widest,
// MaxStateBytes to the byte. A select of MaxSelectOptions options, each `{}`,
// which the view writes with its four members, fifty-seven bytes for two; then
// words of `<`, six bytes encoded, so a byte of anything else is worth less:
// MaxTabs tabs under the shortest ids ParseState takes, rev 1 and the browser
// running; every word in the addresses, which hold the room between them, the
// first taking what does not share evenly; and no title, dialog or file
// chooser, nor any flag set, whose bytes the words would write wider.
func fullState(t *testing.T, boot string) []byte {
	t.Helper()
	options := strings.TrimSuffix(strings.Repeat(`{},`, browser.MaxSelectOptions), ",")
	build := func(url, rest int) []byte {
		var raw bytes.Buffer
		raw.WriteString(`{"v":1,"boot":"` + boot + `","rev":1,"running":"` + string(browser.RunStateRunning) +
			`","tabs":[`)
		for i := range browser.MaxTabs {
			if i > 0 {
				raw.WriteByte(',')
			}
			address := strings.Repeat("<", url)
			if i == 0 {
				address = strings.Repeat("<", url+rest)
			}
			raw.WriteString(`{"id":"t` + strconv.Itoa(i) + `","url":"` + address + `"}`)
		}
		raw.WriteString(`],"select":{"id":"s1","tab":"t0","options":[` + options + `]}}`)
		return raw.Bytes()
	}
	room := browser.MaxStateBytes - len(build(0, 0))
	raw := build(room/browser.MaxTabs, room%browser.MaxTabs)
	if _, err := browser.ParseState(raw); err != nil || len(raw) != browser.MaxStateBytes {
		t.Fatalf("the fullest state (%d bytes) was taken with %v, want one at its bound, %d", len(raw), err,
			browser.MaxStateBytes)
	}
	return raw
}

// fullFrame is a frame of boot at MaxFrameBytes, its metadata at its widest:
// a MaxFrameWidth by MaxFrameHeight JPEG whose header image/jpeg reads,
// padded to the bound before its end of image; seq and at_ms the widest
// int64, the widest tab id, the device and its offset at MaxDeviceSize, and
// the scale just past MinPageScale, 0.10000000000000002, the 17 significant
// digits a float64's shortest decimal runs to at most, behind `0.`.
func fullFrame(boot string) (string, []byte) {
	var small bytes.Buffer
	if err := jpeg.Encode(&small, image.NewGray(image.Rect(0, 0, browser.MaxFrameWidth, browser.MaxFrameHeight)),
		nil); err != nil {
		panic(err)
	}
	head := small.Bytes()[:small.Len()-2]
	body := append(append(bytes.Clone(head), make([]byte, browser.MaxFrameBytes-len(head)-2)...), 0xff, 0xd9)
	meta, err := json.Marshal(browser.FrameMeta{V: 1, Boot: boot, Seq: math.MaxInt64, Tab: "t999999999",
		Capture: browser.CaptureScreencast, AtMS: math.MaxInt64, Width: browser.MaxFrameWidth,
		Height: browser.MaxFrameHeight, DeviceWidth: browser.MaxDeviceSize, DeviceHeight: browser.MaxDeviceSize,
		OffsetTop: browser.MaxDeviceSize, PageScale: math.Nextafter(browser.MinPageScale, browser.MaxPageScale),
		Bytes: len(body)})
	if err != nil {
		panic(err)
	}
	return string(meta), body
}

// widestWires is the widest id a node runs under, and wires under the widest
// key id a keyring takes, each a byte short of one refused: a node's
// incarnation carries the one, and everything the wires seal the other.
func widestWires(t *testing.T) (string, *Wires) {
	t.Helper()
	nodeID, key := strings.Repeat("n", 64), strings.Repeat("k", 64)
	if !config.ValidNodeID(nodeID) || config.ValidNodeID(nodeID+"n") {
		t.Fatalf("%q is not the widest node id", nodeID)
	}
	wires, err := NewWires(recordseal.OneKey(key, "the widest fleet key material"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewWires(recordseal.OneKey(key+"k", "the widest fleet key material")); err == nil {
		t.Fatalf("%q is not the widest key id", key)
	}
	return nodeID, wires
}

// A VIEW ANSWER HOLDS ITS WEIGHT OF THE NODE'S BUDGET until its reply is
// written: a reply carrying a frame the frame's weight, a watch's carrying a
// view alone the view's, each at least four times the sealed bytes of the
// largest reply of its shape, every field at its widest (fullState, fullFrame,
// and the case's own); a read's none, its largest reply, the browser crashed
// out, sealing under the 32 KiB views.go bounds it by. A watch whose weight
// the budget does not free within its share of the asker's wait is answered
// busy, its lease renewed.
//
// Mutations, each red: acquire nothing, and no reply holds any of the budget;
// weigh a view reply at 1.5 MiB, four times its largest reply no longer; or
// name 128 watchers in a view, and a read's largest reply seals past 32 KiB.
func TestAViewAnswerHoldsItsWeightOfTheNodesBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The bubble's clock starts on a whole second: a nanosecond short of
		// the next, every instant the hub stamps is written at its widest.
		time.Sleep(time.Second - time.Nanosecond)
		holder := strings.Repeat("h", iam.MaxLogin)
		if !iam.ValidSeatHandle(holder) || iam.ValidSeatHandle(holder+"h") {
			t.Fatalf("%q is not the widest seat handle", holder)
		}
		// The server answers as its node's widest incarnation, under the
		// widest key id a keyring takes, each written into every reply.
		nodeID, wires := widestWires(t)
		owner := incarnation.New(nodeID)
		meter := &answerMeter{}
		budget := queue.NewAnswerBudget(meter)
		// A person takes control under the widest seat handle and epoch.
		h := newHubWith(t, &fakeControl{view: &control.View{Phase: control.PhaseTaking, Epoch: math.MaxInt64,
			Owner: uuid.New(), Holder: holder, Since: time.Now().UTC()}})
		// The hub has published 10^18 times, the fewest whose count, which
		// only its int64 bounds, runs to that type's nineteen digits.
		h.mu.Lock()
		h.n = 1e18
		h.mu.Unlock()
		s, err := buildViewServer(ViewServerOptions{Node: nodeID, Owner: owner, Broker: noServer{}, Wires: wires,
			Held: signedasktest.Uncounted, Openings: &openingsOf{verdict: httprelay.Serve, hub: h}, Answers: budget})
		if err != nil {
			t.Fatal(err)
		}
		// ask is a request of mode, naming the server's incarnation.
		ask := func(mode viewMode) viewRequest {
			req := viewRequestOf(mode)
			req.Holder = owner
			return req
		}
		boot := bootOf(9)
		if err := h.State(t.Context(), readOf(fullState(t, boot))); err != nil {
			t.Fatal(err)
		}
		// The box checks in unconnected, false being the longer word.
		if err := h.Checkin(t.Context(), readOf(checkinOf(job, false, 0))); err != nil {
			t.Fatal(err)
		}
		// Every node the hub keeps a lease for names its most people at the
		// longest name of `<` and counts the most past them, viewAsker first:
		// the hub's view names MaxViewWatchers of them and counts the rest.
		nodes, crowds := make([]string, MaxWatchNodes), make([][]Watcher, MaxWatchNodes)
		for n := range nodes {
			nodes[n], crowds[n] = fmt.Sprintf("node-%d", n), make([]Watcher, MaxNodeWatchers)
			for i := range crowds[n] {
				crowds[n][i] = Watcher{Person: uuid.New(), Name: strings.Repeat("<", MaxWatcherNameBytes)}
			}
		}
		nodes[0] = viewAsker
		// answered answers req under a reply's context, as a backend runs it,
		// sealed and opened under the server's wires, and reports the reply,
		// its sealed bytes and what it held of the budget until it was
		// written.
		answered := func(req viewRequest) (viewReply, int, int64) {
			t.Helper()
			sealed, err := wires.views.SealRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			ctx, done := queue.Replying(t.Context())
			raw, err := s.answer(ctx, sealed)
			holding := meter.holding()
			done()
			if err != nil {
				t.Fatalf("answered with nothing: %v", err)
			}
			rep, why, err := wires.views.OpenReply(raw, req.ID)
			if err != nil || why != "" {
				t.Fatalf("the reply did not open: %v %s", err, why)
			}
			return rep, len(raw), holding
		}
		// held is answered, its reply holding none of the budget once written.
		held := func(req viewRequest) (viewReply, int, int64) {
			t.Helper()
			rep, sealed, holding := answered(req)
			if after := meter.holding(); after != 0 {
				t.Errorf("a reply written still holds %d bytes of the budget", after)
			}
			return rep, sealed, holding
		}
		// untilSilent waits until the relay has gone silent since it was last
		// heard, every node's lease renewed halfway there and again at its
		// end, so none lapses as the next renewal lands: a hub drops its
		// frame with its last lease.
		untilSilent := func() {
			for range 2 {
				time.Sleep(RelaySilent / 2)
				for n, node := range nodes {
					if err := h.Watch(node, nextOrder(), crowds[n], maxMore); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		// silent is viewAsker's watch naming its people and the most past
		// them, asked once the relay has gone silent (untilSilent).
		silent := func() viewRequest {
			untilSilent()
			req := ask(modeWatch)
			req.Watchers, req.More = crowds[0], maxMore
			return req
		}
		viewRep, viewBytes, viewHeld := held(silent())
		if viewRep.View == nil || viewRep.Frame != nil || viewHeld != viewReplyWeight {
			t.Errorf("a watch's reply with its view alone held %d bytes, want %d", viewHeld, viewReplyWeight)
		}
		synctest.Wait()
		meta, body := fullFrame(boot)
		if err := h.Frame(t.Context(), meta, readOf(body)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		frameRep, frameBytes, frameHeld := held(silent())
		if frameRep.Frame == nil || frameRep.View == nil || frameHeld != frameReplyWeight {
			t.Errorf("a watch's reply with a frame and a view held %d bytes, want %d", frameHeld, frameReplyWeight)
		}
		// A read's view carries no page (TestAReplyCarriesOnlyWhatItsAskerLacks
		// holds that), so it is at its widest with the browser crashed out,
		// the widest run state, asked once the relay that posted that state
		// has gone silent again.
		if err := h.State(t.Context(), readOf([]byte(`{"v":1,"boot":"`+boot+`","rev":2,"running":"`+
			string(browser.RunStateCrashedOut)+`"}`))); err != nil {
			t.Fatal(err)
		}
		untilSilent()
		readRep, readBytes, readHeld := held(ask(modeRead))
		if readHeld != 0 {
			t.Errorf("a read's reply held %d bytes of the budget, want none", readHeld)
		}
		if v := readRep.View; v != nil && v.Running != browser.RunStateCrashedOut {
			t.Errorf("a read's view shows the browser %s, want %s, the widest run state", v.Running,
				browser.RunStateCrashedOut)
		}
		for _, c := range []struct {
			shape  string
			rep    viewReply
			weight int64
			bytes  int
		}{
			{"a view alone", viewRep, viewReplyWeight, viewBytes},
			{"a frame and a view", frameRep, frameReplyWeight, frameBytes},
			{"a read's view", readRep, 0, readBytes},
		} {
			v := c.rep.View
			if v == nil {
				t.Fatalf("the reply carrying %s carried no view", c.shape)
			}
			if v.Outcome != OutcomeHelperSilent || v.Control == nil || v.Checkin == nil ||
				len(v.Watchers) != MaxViewWatchers || v.WatchersMore != MaxWatchersMore {
				t.Errorf("the reply carrying %s shows %s, control %v, check-in %v, %d watchers and %d more; "+
					"want %s, both, %d and %d", c.shape, v.Outcome, v.Control != nil, v.Checkin != nil,
					len(v.Watchers), v.WatchersMore, OutcomeHelperSilent, MaxViewWatchers, MaxWatchersMore)
			}
			if watched := c.weight > 0; watched != (v.Select != nil && len(v.Select.Options) ==
				browser.MaxSelectOptions) {
				t.Errorf("the reply carrying %s shows the select %v, want it with every option: %v", c.shape,
					v.Select != nil, watched)
			}
			if c.rep.N < 1e18 {
				t.Errorf("the reply carrying %s counts %d publications, short of nineteen digits", c.shape, c.rep.N)
			}
			// A reply that holds none of the budget seals under the 32 KiB
			// views.go bounds it by, and every other weighs at least four
			// times its sealed bytes.
			switch {
			case c.weight == 0 && c.bytes >= 32<<10:
				t.Errorf("a reply carrying %s holds none of the budget and seals to %d bytes, past 32 KiB", c.shape,
					c.bytes)
			case c.weight > 0 && c.weight < 4*int64(c.bytes):
				t.Errorf("a reply carrying %s weighs %d bytes, under four times its %d sealed", c.shape, c.weight,
					c.bytes)
			}
		}

		release, err := budget.Acquire(t.Context(), queue.AnswerBoxRead, queue.AnswerBudgetBytes)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		for _, node := range nodes {
			if err := h.Unwatch(node, nextOrder()); err != nil {
				t.Fatal(err)
			}
		}
		before := levelOf(t, h)
		if rep, _, _ := answered(ask(modeWatch)); rep.Answer != answerBusy || rep.View != nil {
			t.Errorf("a watch past a full budget was answered %s with view %v, want busy and nothing", rep.Answer,
				rep.View != nil)
		}
		if got := levelOf(t, h); got == before {
			t.Error("a watch answered busy took no lease")
		}
	})
}

// A RENEWAL AT ITS WIDEST SEALS UNDER 32 KIB, the size MaxNodeWatchers keeps
// it to: the most people a watch names, each under the longest name, of `<`,
// which encoding/json writes as six bytes, and the most past them; every
// number at the most the holder takes; the widest node id and its
// incarnation, a run's id as the engine mints it (a uuid) and a hub's as
// NewHub draws it, and a deadline to the nanosecond under a zone's offset,
// sealed under the widest key id a keyring takes. The holder admits it.
//
// Mutations, each red: name 128 people in a renewal; take names of 128
// bytes.
func TestARenewalAtItsWidestSealsUnder32KiB(t *testing.T) {
	t.Parallel()
	nodeID, wires := widestWires(t)
	req := viewRequestOf(modeWatch)
	req.Deadline = time.Now().Truncate(time.Second).Add(2*time.Second - time.Nanosecond).
		In(time.FixedZone("", 5*3600+45*60))
	req.BudgetMS, req.Order, req.More = int64(math.MaxInt64/time.Millisecond), math.MaxInt64, maxMore
	req.Holder, req.Node, req.TurnID = incarnation.New(nodeID), nodeID, uuid.NewString()
	req.After = after{Hub: newHub(t, job, NewLimits(nil)).ID(), FrameN: math.MaxInt64, ViewN: math.MaxInt64}
	req.Watchers = make([]Watcher, MaxNodeWatchers)
	for i := range req.Watchers {
		req.Watchers[i] = Watcher{Person: uuid.New(), Name: strings.Repeat("<", MaxWatcherNameBytes)}
	}
	if why := req.check(); why != "" {
		t.Fatalf("the widest renewal breaks a bound: %s", why)
	}
	sealed, err := wires.views.SealRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := wires.views.Admit(sealed, wires.views.Guard(signedasktest.Uncounted), time.Now()); got.Disposition != signedask.Admitted {
		t.Fatalf("the widest renewal was not admitted: %s, %s", got.Disposition, got.Why)
	}
	if len(sealed) >= 32<<10 {
		t.Errorf("a renewal at its widest seals to %d bytes, past 32 KiB", len(sealed))
	}
}

// A NODE'S WATCH OLDER THAN ITS NEWEST THE HUB APPLIED IS ANSWERED OVERTAKEN:
// a watch, then the node's unwatch drawn after it, then a watch drawn between
// the two, landing last, as a renewal its viewer gave up on does: the last is
// answered overtaken and takes no lease, and a watch drawn after the unwatch
// takes one.
//
// Mutation: answer an overtaken watch as the hub's view, and the asker reads
// a lease it does not hold.
func TestANodesOlderWatchIsAnsweredOvertaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, queue.NewAnswerBudget(nil))
		ask := func(mode viewMode, order int64) viewReply {
			t.Helper()
			req := viewRequestOf(mode)
			req.Order = order
			rep, ok := askView(t, s, suiteWires().views, req)
			if !ok {
				t.Fatalf("a %s under %d was answered with nothing", mode, order)
			}
			return rep
		}
		first, gaveUp, unwatch, next := nextOrder(), nextOrder(), nextOrder(), nextOrder()
		if rep := ask(modeWatch, first); rep.Answer != answerReady || !watched(t, h) {
			t.Fatalf("a watch was answered %s, watched %v", rep.Answer, watched(t, h))
		}
		if rep := ask(modeUnwatch, unwatch); rep.Answer != answerReady || watched(t, h) {
			t.Fatalf("the node's unwatch was answered %s, watched %v", rep.Answer, watched(t, h))
		}
		if rep := ask(modeWatch, gaveUp); rep.Answer != answerOvertaken || rep.View != nil || watched(t, h) {
			t.Errorf("a watch drawn before the node's unwatch, landing after it, was answered %s with view "+
				"%v, watched %v; want overtaken, nothing, and no lease", rep.Answer, rep.View != nil, watched(t, h))
		}
		if rep := ask(modeWatch, next); rep.Answer != answerReady || !watched(t, h) {
			t.Errorf("a watch drawn after the node's unwatch was answered %s, watched %v", rep.Answer,
				watched(t, h))
		}
	})
}

// A REQUEST WHOSE ASKER'S WAIT WAS SPENT BEFORE IT COULD BE ANSWERED CHANGES
// NOTHING: a watch that waited its whole wait for a slot, counted from its
// arrival (signedask.Due), is answered busy at once and takes no lease,
// though the budget is free, since nobody waits for its answer.
//
// Mutation: judge no wait before acting, and the watch takes the lease for an
// asker that has gone.
func TestARequestWhoseWaitWasSpentChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, queue.NewAnswerBudget(nil))
		req := viewRequestOf(modeWatch)
		sealed, err := suiteWires().views.SealRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		spent := time.Duration(req.BudgetMS) * time.Millisecond
		raw, err := s.answer(queue.Arriving(t.Context(), time.Now().Add(-spent)), sealed)
		if err != nil {
			t.Fatalf("a watch whose wait was spent was answered with nothing: %v", err)
		}
		rep, why, err := suiteWires().views.OpenReply(raw, req.ID)
		if err != nil || why != "" {
			t.Fatalf("the reply did not open: %v %s", err, why)
		}
		if rep.Answer != answerBusy || rep.View != nil || levelOf(t, h) != 0 {
			t.Errorf("a watch whose wait was spent was answered %s with view %v, the hub at level %d; want busy, "+
				"nothing, and no lease", rep.Answer, rep.View != nil, levelOf(t, h))
		}
	})
}

// A VIEW'S SHARE OF ITS ASKER'S WAIT IS COUNTED FROM ITS ARRIVAL, as the broker
// stamped it before any wait for a slot (queue.Arrived), never from when its
// answer started: a watch that waited a second for a slot waits for a full
// budget only what is left of its share, and one whose share was spent waiting
// is answered busy at once.
//
// Mutation: count the share from the answer's start, and each waits its whole
// share.
func TestAViewsShareOfItsAskersWaitIsCountedFromItsArrival(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		budget := queue.NewAnswerBudget(nil)
		h := newHub(t, job, NewLimits(nil))
		s := newViewServer(t, &openingsOf{verdict: httprelay.Serve, hub: h}, budget)
		release, err := budget.Acquire(t.Context(), queue.AnswerBoxRead, queue.AnswerBudgetBytes)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		for _, waited := range []time.Duration{time.Second, 2 * time.Second} {
			req := viewRequestOf(modeWatch)
			sealed, err := suiteWires().views.SealRequest(req)
			if err != nil {
				t.Fatal(err)
			}
			left, _ := sandbox.ShareLeft(req.BudgetMS, waited)
			start := time.Now()
			raw, err := s.answer(queue.Arriving(t.Context(), start.Add(-waited)), sealed)
			took := time.Since(start)
			if err != nil {
				t.Fatalf("a watch that waited %v for a slot was answered with nothing: %v", waited, err)
			}
			rep, why, err := suiteWires().views.OpenReply(raw, req.ID)
			if err != nil || why != "" {
				t.Fatalf("the reply did not open: %v %s", err, why)
			}
			if rep.Answer != answerBusy || took != left {
				t.Errorf("a watch that waited %v for a slot, past a full budget, was answered %s after %v; "+
					"want busy after %v, what was left of its share", waited, rep.Answer, took, left)
			}
		}
	})
}
