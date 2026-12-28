package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/tools"
)

// A node builds a job's browser screen where the job's bridge opens: one hub
// for each opening of a job whose launch asked for a browser, on the node's
// one set of limits, serving only once the job's ensure answered ready at or
// above the floor, or at once for a job opened again from a record that says
// so.

// testScreenWires are the wires the screens of an engine a case builds by hand
// broadcast with: one fleet keyring for every such engine, as a fleet shares
// one.
var testScreenWires = sync.OnceValue(func() *screen.Wires {
	wires, err := screen.NewWires(recordseal.OneKey("screens", "the engine cases' fleet key material"))
	if err != nil {
		panic(err)
	}
	return wires
})

// testInputWires are the wires a person's hand-back crosses between such
// engines on, under the same keyring.
var testInputWires = sync.OnceValue(func() *control.Wires {
	wires, err := control.NewWires(recordseal.OneKey("screens", "the engine cases' fleet key material"))
	if err != nil {
		panic(err)
	}
	return wires
})

// screenPublisherOn is a publisher broadcasting on q, as New builds a node's,
// closed as t ends.
func screenPublisherOn(t *testing.T, q screen.Broadcaster) *screen.Publisher {
	t.Helper()
	p, err := screen.NewPublisher(screen.PublisherOptions{Broker: q, Wires: testScreenWires()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close(context.WithoutCancel(t.Context())) })
	return p
}

// The launches the cases below open a job's bridge session for, each a UUID as
// every launch the store mints is.
const (
	screenJob      = "5a8e0c42-7f13-4d96-b2a1-0c3e5d7f9b24"
	otherScreenJob = "9d4b6f18-2e7a-4c35-8f90-1b2d3e4f5a67"
)

// ensureReady is ensure's ready line for a Chromium of version, on build.
func ensureReady(version, build string) string {
	return "crewlet-browser-ensure/1 ready helper=0123456789abcdef pin=0.0.86 node=22.23.5 chromium=" +
		version + " build=" + build + " sandbox=required supervisor=started"
}

// screenState is a state a box's relay posts.
const screenState = `{"v":1,"boot":"00000000000000b2","rev":1,"running":"running",` +
	`"tabs":[{"id":"t1","title":"a page","url":"https://example.com/","front":true}]}`

// postScreenState posts screenState to the browser routes of endpoint, the
// job's own, answering the status and the refusal's code.
func postScreenState(t *testing.T, client *http.Client, endpoint string) (int, string) {
	t.Helper()
	res, err := client.Post(mcpbridge.BrowserURL(endpoint)+"/state", "application/json",
		strings.NewReader(screenState))
	if err != nil {
		t.Fatalf("post a state: %v", err)
	}
	defer res.Body.Close()
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&refusal)
	return res.StatusCode, refusal.Error
}

// screenedLaunch is a job launched in a container box whose bridge a listener
// serves: the endpoint its box was handed, the run's request, its turn, a
// run's id as a route names it, and its launch, and the engine that launched
// it; the seat and the org its turn ran on, and serve, which puts another
// node's bridge at the address the box dials, as a fleet routes a box to the
// seat's next holder.
type screenedLaunch struct {
	endpoint string
	run      sandbox.RunRequest
	turn     string
	launch   string
	client   *http.Client
	engine   *Engine
	role     *org.Role
	org      *org.Organization
	base     string
	serve    func(*mcpbridge.Bridge)
}

// launchScreened launches a seat's job, a browser seat's where browserSeat,
// in a container box whose ensure answers ensure, on an engine that arm, where
// given, readies first, as New arms a node before its host claims a seat.
func launchScreened(t *testing.T, browserSeat bool, ensure string, arm func(*Engine)) screenedLaunch {
	t.Helper()
	return launchScreenedOffering(t, browserSeat, ensure, arm, nil)
}

// launchScreenedOffering is [launchScreened] of a run offered surface, nil for
// one offered no tool.
func launchScreenedOffering(t *testing.T, browserSeat bool, ensure string, arm func(*Engine),
	surface *tools.Surface) screenedLaunch {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"), BaseURL: server.URL})
	// THE ADDRESS THE BOX DIALS serves whichever bridge serve last put there,
	// swapped whole so a request in flight reads one or the other.
	var serving atomic.Pointer[http.ServeMux]
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serving.Load().ServeHTTP(w, r)
	})
	serve := func(b *mcpbridge.Bridge) {
		mux := http.NewServeMux()
		mux.Handle(mcpbridge.PathPrefix+"{token}", b.Handler())
		mux.Handle(mcpbridge.BrowserPattern, b.BrowserHandler())
		serving.Store(mux)
	}
	serve(bridge)
	c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code", model: "claude-golden",
		runIn: config.PlacementContainer})
	if browserSeat {
		seat.Sandbox = &org.RoleSandbox{Browser: true}
	}
	c.Config.Providers.Sandbox = localCatalogue("")
	e, jobs := launchRig(t, c, bridge)
	provider, err := c.catalogue.Provider(sandbox.Container)
	if err != nil {
		t.Fatalf("the container cell's provider: %v", err)
	}
	provider.(*sandbox.FakeProvider).Made = func(box *sandbox.FakeSandbox) {
		box.ExecFunc = func(_ context.Context, cmd string, _ sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if cmd == boxhelper.EnsureCommand(box.Home()) {
				return sandbox.ExecResult{Stdout: shellword.LoginAnswer(ensure)}, nil
			}
			return sandbox.ExecResult{}, nil
		}
	}
	if arm != nil {
		arm(e)
	}
	turn := uuid.NewString()
	l := launcherOn(e, c, seat, turn)
	req := launchRequest(l, nil)
	if surface != nil {
		req.Surface = surface.ForTurn(l.turn)
	}
	if _, err := l.LaunchExecutor(t.Context(), req); err != nil {
		t.Fatalf("LaunchExecutor: %v", err)
	}
	started := jobs.Started()
	if len(started) != 1 {
		t.Fatalf("%d jobs started, want 1", len(started))
	}
	row, found, err := e.sandbox.Load().pending.Get(t.Context(), turn)
	if err != nil || !found {
		t.Fatalf("the launch's row: found %v, %v", found, err)
	}
	return screenedLaunch{endpoint: started[0].MCPServers[config.ToolServerName].URL, run: started[0],
		turn: turn, launch: row.LaunchID, client: server.Client(), engine: e, role: seat, org: c.Org,
		base: server.URL, serve: serve}
}

// A JOB'S SCREEN IS BUILT WHERE ITS BRIDGE OPENS, AND SERVES ONLY ONCE READY.
// A browser seat's launch builds its job's hub before the bridge files the
// opening, and it serves once ensure answered ready at or above the floor,
// the run handed where its relay posts; ready below the floor, or withheld,
// it never serves, and the run is handed nothing; a seat with no browser has
// no screen. Every one not serving answers 404 `not_found`.
//
// Mutation: build every hub serving, and the screen of a browser below the
// floor, or withheld, serves.
func TestAJobsHubIsBuiltWhereItsBridgeOpensAndServesOnlyOnceReady(t *testing.T) {
	t.Parallel()
	withheld := "crewlet-browser-ensure/1 withheld reason=chromium_missing cause=not_found"
	below := ensureReady(fmt.Sprintf("%d.0.7000.10", browser.MinChromiumMajor-1), "untested")
	for name, c := range map[string]struct {
		browserSeat bool
		ensure      string
		serves      bool
	}{
		"ready on the expected build": {true, ensureReady(browser.ExpectedChromiumVersion, "expected"), true},
		"ready below the floor":       {true, below, false},
		"withheld":                    {true, withheld, false},
		"a seat with no browser":      {false, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			job := launchScreened(t, c.browserSeat, c.ensure, nil)
			status, code := postScreenState(t, job.client, job.endpoint)
			want := sandbox.BrowserWiring{}
			if c.serves {
				want = sandbox.BrowserWiring{URL: mcpbridge.BrowserURL(job.endpoint), Job: job.launch}
				if status != http.StatusNoContent {
					t.Errorf("the relay's first state was answered %d %q, want 204", status, code)
				}
			} else if status != http.StatusNotFound || code != "not_found" {
				t.Errorf("a state was answered %d %q, want 404 not_found: no screen serves", status, code)
			}
			if job.run.Browser != want {
				t.Errorf("the run was handed %+v for its relay, want %+v", job.run.Browser, want)
			}
		})
	}
}

// A RECOVERED JOB'S SCREEN SERVES AGAIN FROM ITS RECORD. A node that opens a
// running job's session again as it takes its seat over builds the job's hub
// serving where the job's record says its browser relays its screen, so the
// relay's first request reaching that node is served; where the record says
// it was withheld, there is no screen.
//
// Mutation: build a recovered job's hub waiting, and the relay's first
// request is answered 404, which ends the relay.
func TestARecoveredJobsBrowserIsServedAgainFromItsRecord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		record *types.ExecutorBrowser
		status int
	}{
		"ready at the floor": {&types.ExecutorBrowser{State: browser.EnsureReady,
			ChromiumMajor: browser.MinChromiumMajor}, http.StatusNoContent},
		"withheld": {&types.ExecutorBrowser{State: browser.EnsureWithheld,
			Reason: browser.ReasonChromiumMissing}, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := launchRecoverable(t)
			run.restart()
			row := run.row(t)
			row.Launch.Browser = c.record
			run.e.reopenAgentRun(t.Context(), row)
			if status, code := postScreenState(t, httpxtest.Pool(t), run.endpoint); status != c.status {
				t.Errorf("the relay's first state after the recovery was answered %d %q, want %d", status,
					code, c.status)
			}
		})
	}
}

// A SCREEN WHOSE OPENING IS REFUSED IS CLOSED. Built before the bridge files
// the opening, a job's hub that no opening took is closed where it was built,
// since no opening's end ever will; and a job with no browser leaves its
// session's screen nil, never a typed nil the bridge would serve.
//
// Mutation: leave the refused opening's hub open, and it answers a poll.
func TestAHubWhoseOpeningIsRefusedIsClosed(t *testing.T) {
	t.Parallel()
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "swe"}
	refused := &Engine{bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key")}),
		screenLimits: screen.NewLimits(nil), screenPublisher: screenPublisherOn(t, memory.New())}
	session := screenSession(seat)
	if _, err := refused.openBridge(t.Context(), session, newBridgeLedger(nil), nil,
		sandbox.OpenedJob{LaunchID: screenJob, Browser: sandbox.JobBrowserAsked}); err == nil {
		t.Fatal("a bridge nothing reaches opened the job's session")
	}
	if session.Browser == nil {
		t.Fatal("the refused job's session holds no screen to look at")
	}
	if _, err := session.Browser.Answer(browser.PollQuery{}); !errors.Is(err, browser.ErrScreenClosed) {
		t.Errorf("the refused opening's screen answers %v, want %v", err, browser.ErrScreenClosed)
	}

	served := &Engine{bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
		BaseURL: "https://engine.example.com"}), screenLimits: screen.NewLimits(nil),
		screenPublisher: screenPublisherOn(t, memory.New())}
	_ = served.bridge.Handler()
	bare := screenSession(seat)
	opening, err := served.openBridge(t.Context(), bare, newBridgeLedger(nil), nil,
		sandbox.OpenedJob{LaunchID: screenJob})
	if err != nil {
		t.Fatalf("openBridge: %v", err)
	}
	t.Cleanup(func() { served.bridge.Close(bare.RunID) })
	if bare.Browser != nil || opening.Browser.Set() || opening.BrowserReady != nil {
		t.Errorf("a job with no browser was given a screen %v, a relay's wiring %+v, a readiness %v",
			bare.Browser, opening.Browser, opening.BrowserReady != nil)
	}
}

// A NODE FOLLOWS ITS SEATS' BROWSERS' CONTROL ONLY WHERE ITS STORE OFFERS THE
// CLASS: armed over a store that offers it, a browser job's hub states the
// person's take its job's control read, and the node answers a hand-back;
// over one that does not, as a wrapper offering the coordination store alone,
// the node follows nothing and answers no hand-back, and the job's hub answers
// at once with no hold, a live take included, never holding a poll for a read
// no control would make.
//
// Mutations, each red: build the hub no control where the store offers the
// class; follow nothing anywhere; refuse a job's hub where nothing is
// followed; serve hand-backs where nothing is followed.
func TestANodeFollowsItsSeatsBrowsersControlOnlyWhereItsStoreOffersTheClass(t *testing.T) {
	t.Parallel()
	for name, offers := range map[string]bool{"a store offering the class": true, "a store offering none": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := coordmemory.New()
			var store coord.Backend = leases
			if !offers {
				store = struct{ coord.Backend }{leases}
			}
			q := memory.New()
			if err := q.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
			e := &Engine{bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
				BaseURL: "https://engine.example.com"}), screenLimits: screen.NewLimits(nil),
				screenPublisher: screenPublisherOn(t, q), screenWires: testScreenWires(), inputWires: testInputWires(),
				answerBudget: queue.NewAnswerBudget(nil), id: "node-a", incarnation: "node-a:" + uuid.NewString(),
				backends: &Backends{Queue: q, Coord: store}}
			_ = e.bridge.Handler()
			if err := e.armBrowserScreens(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				e.stopBrowserScreens(context.WithoutCancel(t.Context()))
				e.stopBrowserControls(context.WithoutCancel(t.Context()))
			})
			if (e.browserControls != nil) != offers || (e.stopInputServe != nil) != offers {
				t.Fatalf("over %s the node follows its seats' browsers' control: %v, and answers a hand-back: %v",
					name, e.browserControls != nil, e.stopInputServe != nil)
			}
			epoch := takeScreenJobsBrowser(t, leases)
			session := screenSession(&org.Role{Name: "Engineer", DeclaredHandle: "swe"})
			if _, err := e.openBridge(t.Context(), session, newBridgeLedger(nil), nil,
				sandbox.OpenedJob{LaunchID: screenJob, Browser: sandbox.JobBrowserReady}); err != nil {
				t.Fatalf("openBridge: %v", err)
			}
			t.Cleanup(func() { e.bridge.Close(session.RunID) })
			if !offers {
				if answer, err := session.Browser.Answer(browser.PollQuery{}); err != nil || answer.Hold != nil {
					t.Errorf("a hub on a node following no control answers %+v, %v; want no hold at once", answer,
						err)
				}
				return
			}
			if hold := heldOnceRead(t, session.Browser); hold.Epoch != epoch {
				t.Errorf("the job's hub states %+v, want the take's epoch %d", hold, epoch)
			}
		})
	}
}

// takeScreenJobsBrowser has a person take screenJob's browser on leases,
// answering the tenure's epoch.
func takeScreenJobsBrowser(t *testing.T, leases *coordmemory.Backend) int64 {
	t.Helper()
	record, _, err := leases.TakeBrowserControl(t.Context(), coord.BrowserControlTake{
		Launch: uuid.MustParse(screenJob), Turn: uuid.New(), Seat: uuid.New(),
		Owner: coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
			Take: uuid.New()},
		Holder: coord.BrowserControlHolder{Seat: "jane"}}, coord.BrowserControlTTL)
	if err != nil || record.Current == nil {
		t.Fatalf("take the job's browser: %v", err)
	}
	return record.Current.Epoch
}

// A JOB'S CONTROL OPENED FOR A HUB THAT IS REFUSED IS CLOSED: browserHub opens
// the job's control before its hub, and a hub NewHub refuses leaves nothing on
// the node following the job's lease, so a take of its launch is read by none.
//
// Mutation: leave the refused hub's control open, and the take is read.
func TestAJobsControlOpenedForARefusedHubIsClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		leases := &readCounted{Backend: coordmemory.New()}
		controls, err := control.NewControls(t.Context(), leases, untracedHolds{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
		e := &Engine{browserControls: controls, screenLimits: screen.NewLimits(nil)}
		session := screenSession(&org.Role{Name: "Engineer", DeclaredHandle: "swe"})
		hub, err := e.browserHub(session, sandbox.OpenedJob{LaunchID: screenJob, Browser: sandbox.JobBrowserReady})
		if !errors.Is(err, screen.ErrNoPublisher) || hub != nil {
			t.Fatalf("a hub with no publisher was answered %v, %v; want it refused", hub, err)
		}
		synctest.Wait()
		before := leases.reads()
		takeScreenJobsBrowser(t, leases.Backend)
		synctest.Wait()
		if got := leases.reads(); got != before {
			t.Errorf("a take of the refused hub's launch was read %d times; its job's control was left open",
				got-before)
		}
	})
}

// untracedHolds is a node's hold book that keeps nothing, for a case that
// records and traces no hold.
type untracedHolds struct{}

func (untracedHolds) Opened(context.Context, control.Held) error    { return nil }
func (untracedHolds) Ended(context.Context, control.Held) error     { return nil }
func (untracedHolds) Published(context.Context, control.Held) error { return nil }

// readCounted is a coordination store whose reads of a browser's control are
// counted.
type readCounted struct {
	*coordmemory.Backend
	mu    sync.Mutex
	count int
}

func (r *readCounted) BrowserControl(ctx context.Context, launch uuid.UUID) (coord.BrowserControl, bool, error) {
	r.mu.Lock()
	r.count++
	r.mu.Unlock()
	return r.Backend.BrowserControl(ctx, launch)
}

// reads is how many reads of a browser's control r was asked.
func (r *readCounted) reads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// heldOnceRead is the hold screen states of a take made before it opened,
// once its job's control has read the lease, waiting on the poll it holds
// until that read within viewedWithin.
func heldOnceRead(t *testing.T, s mcpbridge.Browser) browser.Hold {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	for {
		answer, err := s.Answer(browser.PollQuery{})
		switch {
		case err == nil && answer.Hold != nil:
			return *answer.Hold
		case err == nil:
			t.Fatalf("the job's hub states no hold of a take made before it opened: %+v", answer)
		case !errors.Is(err, browser.ErrHoldUnread):
			t.Fatalf("the job's hub answers %v", err)
		}
		_, moved, err := s.Poll(ctx, browser.PollQuery{})
		if err != nil {
			t.Fatalf("poll the job's hub: %v", err)
		}
		if moved == nil {
			continue
		}
		select {
		case <-moved:
		case <-ctx.Done():
			t.Fatalf("the job's hub stated no hold within %s of a live take", viewedWithin)
		}
	}
}

// EVERY JOB'S SCREEN ON A NODE SHARES THE NODE'S LIMITS: built on the
// engine's one set, two jobs' hubs pay into one node bucket, so one job's
// post can spend what another's then waits for. The limits' clock stands
// still, so the bucket refills nothing however long the second job's bridge
// takes to open.
//
// Mutation: build each hub on limits of its own, and the second job's post
// is taken.
func TestEveryJobsScreenOnANodeSharesItsLimits(t *testing.T) {
	t.Parallel()
	one := costlimit.Rates{PrincipalRate: 100, PrincipalBurst: 100, ScopeRate: 1, ScopeBurst: 1}
	at := time.Now()
	still := func() time.Time { return at }
	e := &Engine{bridge: bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "test-key"),
		BaseURL: "https://engine.example.com"}),
		screenLimits: screen.Limits{Frames: costlimit.New(one, still), States: costlimit.New(one, still),
			Checkins: costlimit.New(one, still), Outcomes: costlimit.New(one, still)},
		screenPublisher: screenPublisherOn(t, memory.New())}
	_ = e.bridge.Handler()
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "swe"}
	var answers []error
	for _, job := range []string{screenJob, otherScreenJob} {
		session := screenSession(seat)
		session.RunID = "run-" + job
		if _, err := e.openBridge(t.Context(), session, newBridgeLedger(nil), nil,
			sandbox.OpenedJob{LaunchID: job, Browser: sandbox.JobBrowserReady}); err != nil {
			t.Fatalf("openBridge: %v", err)
		}
		t.Cleanup(func() { e.bridge.Close(session.RunID) })
		answers = append(answers, session.Browser.State(t.Context(), func() ([]byte, error) {
			return []byte(screenState), nil
		}))
	}
	if answers[0] != nil {
		t.Fatalf("the first job's state: %v, want it taken", answers[0])
	}
	if _, ok := errors.AsType[*browser.TooFast](answers[1]); !ok {
		t.Errorf("the second job's state, past the node's bucket the first spent: %v, want it refused too fast",
			answers[1])
	}
}

// screenSession is a session of the run run-1 on seat's turn, its surface
// empty.
func screenSession(seat *org.Role) *mcpbridge.Session {
	turn := &turnctx.Turn{RunID: "run-1", Seat: seat, Org: &org.Organization{Name: "Acme",
		Roles: []*org.Role{seat}}}
	return &mcpbridge.Session{RunID: "run-1", Handle: "swe", Role: seat.Name,
		Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).ForTurn(turn)}
}

// postScreenFrame posts the first frame of screenState's boot to the browser
// routes of endpoint, answering the status.
func postScreenFrame(t *testing.T, client *http.Client, endpoint string) int {
	t.Helper()
	var jpegBytes bytes.Buffer
	if err := jpeg.Encode(&jpegBytes, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(browser.FrameMeta{V: 1, Boot: "00000000000000b2", Seq: 1, Tab: "t1",
		Capture: browser.CaptureScreencast, AtMS: 1, Width: 8, Height: 8, DeviceWidth: 8, DeviceHeight: 8,
		PageScale: 1, Bytes: jpegBytes.Len()})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, mcpbridge.BrowserURL(endpoint)+"/frame",
		bytes.NewReader(jpegBytes.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", browser.FrameType)
	req.Header.Set(browser.FrameHeader, string(meta))
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("post a frame: %v", err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// viewedWithin bounds a wait on what another node's follower is shown of a
// job this node holds, every step of it in memory: a minute is a hang.
const viewedWithin = time.Minute

// nextRecord is the next record s hands its reader that holds, waiting for it
// within viewedWithin.
func nextRecord(t *testing.T, what string, s *screen.Stream, holds func(screen.Record) bool) screen.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	for {
		for {
			r, ok, err := s.Take()
			if err != nil {
				t.Fatalf("the stream ended %v before it was handed %s", err, what)
			}
			if !ok {
				break
			}
			if holds(r) {
				return r
			}
		}
		select {
		case <-s.Ready():
		case <-ctx.Done():
			t.Fatalf("the stream was not handed %s within %s", what, viewedWithin)
		}
	}
}

// armScreenedNode makes e node-b as New arms a node: on a memory coordination
// store offering the control class, with the fleet's wires and its queue
// started, its browser screens armed. Answers the store.
func armScreenedNode(t *testing.T, e *Engine) *coordmemory.Backend {
	t.Helper()
	leases := coordmemory.New()
	armScreenedNodeOn(t, e, leases)
	return leases
}

// armScreenedNodeOn is armScreenedNode on store, whose hubs serve no control
// where it offers no control class.
func armScreenedNodeOn(t *testing.T, e *Engine, store coord.Backend) {
	t.Helper()
	e.backends.Coord, e.id, e.incarnation = store, "node-b", "node-b:"+uuid.NewString()
	e.screenWires, e.inputWires, e.answerBudget = testScreenWires(), testInputWires(), queue.NewAnswerBudget(nil)
	// THE NODE'S QUEUE, started as a node's is before New arms its answerers:
	// the rig leaves it unstarted, and an answerer serves on a live queue.
	if err := e.backends.Queue.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.backends.Queue.Stop(context.WithoutCancel(t.Context())) })
	if err := e.armBrowserScreens(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.stopBrowserScreens(context.WithoutCancel(t.Context()))
		e.stopBrowserControls(context.WithoutCancel(t.Context()))
	})
}

// holdScreenedSeat makes job's engine, armed on leases, the seat's holder: the
// seat's lease naming its incarnation and its bridge ready for the seat. The
// turn is parked on its executor, as a launched turn parks its loop, so its
// record says the launch runs, the one a watch and a hand-back ask the holder
// of. Answers that record.
func holdScreenedSeat(t *testing.T, job screenedLaunch, leases *coordmemory.Backend) sandbox.PendingRun {
	t.Helper()
	e := job.engine
	pending := e.sandbox.Load().pending
	if parked, err := pending.MarkSuspended(t.Context(), job.turn,
		sandbox.Suspension{Launch: sandboxtest.JobOf(t, pending, job.turn),
			State: json.RawMessage(`{}`), Iteration: 1}); err != nil || !parked {
		t.Fatalf("park the turn on its executor: %v, %v", parked, err)
	}
	row, found, err := pending.Get(t.Context(), job.turn)
	if err != nil || !found || row.Status != sandbox.StatusRunning {
		t.Fatalf("the launch's row: %q, found %v, %v; want it running", row.Status, found, err)
	}
	seat := uuid.MustParse(row.AgentID)
	if lease, _, err := leases.TryAcquire(t.Context(), coord.SeatResource(seat),
		coord.AcquireOptions{Owner: e.incarnation, TTL: time.Minute}); err != nil || lease == nil {
		t.Fatalf("hold the seat for %s: %v", e.incarnation, err)
	}
	e.bridge.SeatReady(seat)
	return row
}

// A VIEWER ON ANOTHER NODE IS SHOWN THE SCREEN OF A JOB THIS NODE HOLDS: the
// node holding a browser seat answers its view subject from its bridge's
// openings, so another node's follower of the job, on the same broker, is
// shown the state the box posted through the job's routes, then a frame once
// its watch took the hub's lease; and the stream's close leaves the hub
// unwatched within a second, its node's pace for asking a launch's holder.
//
// Mutations, each red: have heldScreens find no hub; register no view server.
func TestAViewerOnAnotherNodeIsShownTheScreenOfAJobThisNodeHolds(t *testing.T) {
	t.Parallel()
	job := launchScreened(t, true, ensureReady(browser.ExpectedChromiumVersion, "expected"), nil)
	e := job.engine
	leases := armScreenedNode(t, e)
	row := holdScreenedSeat(t, job, leases)
	seat := uuid.MustParse(row.AgentID)
	pending := e.sandbox.Load().pending
	if status, code := postScreenState(t, job.client, job.endpoint); status != http.StatusNoContent {
		t.Fatalf("the relay's state was answered %d %q", status, code)
	}
	viewer := e.backends.Queue.(*memory.Queue).Broker().Client()
	if err := viewer.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: "node-a", Broker: viewer,
		Leases: leases, Wires: testScreenWires(), Records: pending})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { followers.Close(context.WithoutCancel(t.Context())) })
	admitted, err := followers.Admit(screen.WatchSpec{Run: row, Found: true,
		LaunchID: uuid.MustParse(job.launch), Session: uuid.New(), Person: uuid.New(), Name: "jane"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := followers.Watch(t.Context(), admitted)
	if err != nil {
		t.Fatal(err)
	}
	nextRecord(t, "a view of the state the box posted", s, func(r screen.Record) bool {
		return r.View != nil && r.View.Outcome == screen.OutcomeReady && len(r.View.Tabs) == 1 &&
			r.View.Tabs[0].Title == "a page"
	})
	if status := postScreenFrame(t, job.client, job.endpoint); status != http.StatusNoContent {
		t.Fatalf("the relay's frame was answered %d", status)
	}
	nextRecord(t, "the frame the box posted once watched", s, func(r screen.Record) bool {
		return r.Frame != nil && r.Frame.Seq == 1
	})
	browserOf, _ := e.bridge.ScreenOf(seat, job.turn, job.launch)
	opened, _ := browserOf.(*browserOpening)
	if opened == nil || opened.Hub == nil {
		t.Fatal("the job's opening holds no hub")
	}
	hub := opened.Hub
	answer, err := hub.Answer(browser.PollQuery{})
	if err != nil || !answer.Watch.On {
		t.Fatalf("the hub answers %+v (%v), want it watched", answer, err)
	}
	_, moved, err := hub.Poll(t.Context(), browser.PollQuery{Hub: hub.ID(), Level: answer.Level})
	if err != nil || moved == nil {
		t.Fatalf("a poll at the hub's level was not held: %v", err)
	}
	s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), viewedWithin)
	defer cancel()
	select {
	case <-moved:
	case <-ctx.Done():
		t.Fatalf("the hub's level did not move within %s of its last stream's close", viewedWithin)
	}
	if answer, err := hub.Answer(browser.PollQuery{}); err != nil || answer.Watch.On {
		t.Errorf("once its last stream closed the hub answers %+v (%v), want nobody watching", answer, err)
	}
}
