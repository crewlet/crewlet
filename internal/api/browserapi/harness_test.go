package browserapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/tokens"
)

// launch is the job every case's run record names, and readyRun that record:
// a running job on the seat `swe`, with a ready browser that relays its screen.
var launch = uuid.MustParse("0f8c4b1e-6a3d-4c2b-9e1f-7a5d3c2b1e0f")

func readyRun() sandbox.PendingRun {
	return sandbox.PendingRun{TurnID: "t1", LaunchID: launch.String(), AgentHandle: "swe",
		AgentID: "0a1b2c3d-0000-4000-8000-000000000001", Status: sandbox.StatusRunning,
		Launch: sandbox.LaunchRecord{Browser: &types.ExecutorBrowser{State: browser.EnsureReady,
			Chromium: "158.0.8127.18", ChromiumMajor: 158}}}
}

// frames is the stream's address for readyRun's job.
var frames = "/executors/t1/browser/frames?launch_id=" + launch.String()

// The people a case asks as, each signed in with a session cookie the guard
// resolves (signIn): ana leads swe; root administers the company; bo leads ops
// alone. A seat principal is an agent, which no session resolves.
var (
	ana = iam.Principal{ID: uuid.MustParse("018f3a9c-0000-7000-8000-0000000000a1"), Login: "ana",
		Kind: iam.KindPerson, Seat: "ana", Stage: iam.StageActive}
	root = iam.Principal{ID: uuid.MustParse("018f3a9c-0000-7000-8000-0000000000a2"), Login: "root",
		Kind: iam.KindPerson, Seat: "root", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}}
	bo = iam.Principal{ID: uuid.MustParse("018f3a9c-0000-7000-8000-0000000000a3"), Login: "bo",
		Kind: iam.KindPerson, Seat: "bo", Stage: iam.StageActive}
	agent = iam.Principal{ID: uuid.New(), Login: "seat:ana", Kind: iam.KindSeat, Seat: "ana", Stage: iam.StageActive}
)

// signedIn is ana, root and bo's identity rows, which a guard resolves their
// session cookies through, each one's cookie, whose sessions a record has
// ended since (signOut), and the company their seats are resolved in, every
// seat a human one until a case publishes another (unseat).
type signedIn struct {
	people  map[string]iam.Principal
	cookies map[uuid.UUID]string
	at      time.Time

	mu    sync.Mutex
	out   map[string]bool
	moved map[string]string
}

// signIn mints a session for each of ana, root and bo on the clock's now.
func signIn(t *testing.T) *signedIn {
	t.Helper()
	at := time.Now().UTC()
	signer, err := session.New(session.Options{Material: keyring(), Clock: fleettime.New(time.Now, nil)})
	if err != nil {
		t.Fatal(err)
	}
	s := &signedIn{people: map[string]iam.Principal{}, cookies: map[uuid.UUID]string{}, at: at,
		out: map[string]bool{}, moved: map[string]string{}}
	for _, p := range []iam.Principal{ana, root, bo} {
		lineage, err := uuid.NewV7()
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := signer.Mint(session.Mint{Lineage: lineage, Person: p.ID.String(), Epoch: 3, Generation: 1,
			StartPosition: 1, SignedInAt: fleettime.StoredStarted(at), AbsoluteExpiresAt: fleettime.StoredDeadline(at.Add(8 * time.Hour))})
		if err != nil {
			t.Fatal(err)
		}
		s.people[p.ID.String()], s.cookies[p.ID] = p, cookie
	}
	return s
}

// keyring is the fleet keyring the sessions are signed under.
func keyring() runtoken.Material {
	return runtoken.Material{ActiveID: "k1",
		Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "the browser stream suite's key material"}}}
}

// guard resolves each person's cookie through s.
func (s *signedIn) guard(t *testing.T, b *config.Bootstrap) *auth.Guard {
	t.Helper()
	signer, err := session.New(session.Options{Material: keyring(), Clock: fleettime.New(time.Now, nil)})
	if err != nil {
		t.Fatal(err)
	}
	arm, err := auth.NewSessions(auth.SessionsDeps{Signer: signer, Directory: s, Applier: s, Chart: s,
		External: b.API.ExternalBase(), Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	return auth.New(b, fleettime.New(nil, nil)).WithSessions(arm)
}

func (s *signedIn) Resolve(_ context.Context, _, person string) (session.Identity, error) {
	p, found := s.people[person]
	s.mu.Lock()
	out := s.out[person]
	s.mu.Unlock()
	return session.Identity{Applied: 1, Generation: 1,
		Session: session.LineageRow{Found: !out, Epoch: 3, ProvedAt: fleettime.New(func() time.Time { return s.at }, nil).Proved()},
		Person: session.PersonRow{Found: found, Epoch: 3, Stage: iam.StageActive, Login: p.Login, Seat: p.Seat,
			Grants: p.Grants}}, nil
}

// signOut ends p's session, as a sign-out's record does: the guard resolves
// their cookie as nobody's from then on.
func (s *signedIn) signOut(p iam.Principal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out[p.ID.String()] = true
}

func (s *signedIn) AwaitApplied(context.Context, uint64) error { return nil }

// unseat publishes a company that no longer holds handle as a human seat: a
// kind of "" removes the seat, and any other turns it over to that kind.
func (s *signedIn) unseat(handle, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moved[handle] = kind
}

func (s *signedIn) Seat(_ context.Context, handle string) (session.Seat, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind, moved := s.moved[handle]; moved {
		return session.Seat{Handle: handle, Kind: kind}, kind != "", nil
	}
	return session.Seat{Handle: handle, Kind: session.SeatKindHuman}, true, nil
}

// assisted is p through their assistant's read grant.
func assisted(p iam.Principal) iam.Principal {
	p.Via, p.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeRead
	return p
}

// token is p through one of their machine tokens.
func token(p iam.Principal) iam.Principal {
	p.ID, p.Via = uuid.New(), iam.MachineTokenName(uuid.NewString())
	return p
}

// chart is a company where ana leads swe and bo leads ops, until a case
// publishes another (lead, leadToo); while unread is set, it answers whether a
// person leads a seat with that error, as a chart that could not be read.
type chart struct {
	mu     sync.Mutex
	leads  map[string][]string
	unread error
}

func newChart() *chart { return &chart{leads: map[string][]string{"ana": {"swe"}, "bo": {"ops"}}} }

// lead has actor lead subject alone, or nobody for "", as a published
// company would.
func (c *chart) lead(actor, subject string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leads[actor] = nil
	if subject != "" {
		c.leads[actor] = []string{subject}
	}
}

// leadToo has actor lead subject beside every seat they lead, as a published
// company would.
func (c *chart) leadToo(actor, subject string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leads[actor] = append(slices.Clone(c.leads[actor]), subject)
}

func (c *chart) Leads(_ context.Context, actor, subject string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.leads[actor], subject), c.unread
}
func (*chart) LeadsProject(context.Context, string, string) (bool, error)   { return false, nil }
func (*chart) LeadsUnit(context.Context, string, string) (bool, error)      { return false, nil }
func (*chart) LeadsContainer(context.Context, string, string) (bool, error) { return false, nil }
func (c *chart) LeadsAnyone(_ context.Context, actor string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.leads[actor]) > 0, nil
}
func (*chart) MemberOf(context.Context, string, string) (bool, error) { return false, nil }
func (*chart) SeatGranted(context.Context, string, authz.SeatGrant) (bool, error) {
	return false, nil
}

// runs are the fleet's run records, by turn, counting every read, each
// refused while unread is set.
type runs struct {
	mu     sync.Mutex
	by     map[string]sandbox.PendingRun
	unread error
	reads  atomic.Int64
}

func (r *runs) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Collect(maps.Values(r.by)), nil
}

func (r *runs) Get(_ context.Context, turnID string) (sandbox.PendingRun, bool, error) {
	r.reads.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unread != nil {
		return sandbox.PendingRun{}, false, r.unread
	}
	run, ok := r.by[turnID]
	return run, ok, nil
}

// set writes run's record, as the fleet's store would.
func (r *runs) set(run sandbox.PendingRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.by[run.TurnID] = run
}

func (r *runs) BridgeLog(context.Context, sandbox.PendingRun) (sandbox.BridgeLog, error) {
	return sandbox.BridgeLog{}, nil
}

// audit keeps every record published, each watch's and each gesture's of a
// person's control apart, refusing each while refuse is set and each `taken`
// while refuseTaken is, and keeping the next gesture's record but answering
// lose, an answer lost on its way back, where lose is set; a publish made
// while it is held waits for its release ([audit.hold]), and the next
// gesture's record waits on what a case has happen meanwhile
// ([audit.whileRecording]).
type audit struct {
	mu          sync.Mutex
	refuse      error
	refuseTaken error
	lose        error
	held        chan struct{}
	meanwhile   func()
	records     []*types.ExecutorBrowserWatched
	gestures    []*events.Event
}

func (a *audit) Publish(_ context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	held, meanwhile := a.held, func() {}
	if _, gesture := ev.Data.(*types.ExecutorBrowserControlled); gesture && a.meanwhile != nil {
		meanwhile, a.meanwhile = a.meanwhile, nil
	}
	a.mu.Unlock()
	meanwhile()
	if held != nil {
		<-held
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refuse != nil {
		return a.refuse
	}
	if g, ok := ev.Data.(*types.ExecutorBrowserControlled); ok {
		if a.refuseTaken != nil && g.Phase == types.ControlPhaseTaken {
			return a.refuseTaken
		}
		a.gestures = append(a.gestures, ev)
		lost := a.lose
		a.lose = nil
		return lost
	}
	a.records = append(a.records, ev.Data.(*types.ExecutorBrowserWatched))
	return nil
}

// hold holds every publish from now on until release, which answers each
// held one, and every one after, with refuse: nil takes it.
func (a *audit) hold() (release func(refuse error)) {
	held := make(chan struct{})
	a.mu.Lock()
	a.held = held
	a.mu.Unlock()
	return func(refuse error) {
		a.mu.Lock()
		a.refuse, a.held = refuse, nil
		a.mu.Unlock()
		close(held)
	}
}

// whileRecording has do happen while the next gesture's record is published,
// before it is, on the gesture's own goroutine: the test's, for a gesture the
// surface makes.
func (a *audit) whileRecording(do func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.meanwhile = do
}

// published is how many gesture records have been published, one published
// again counted again.
func (a *audit) published() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.gestures)
}

func (a *audit) taken() []*types.ExecutorBrowserWatched {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.records)
}

// stand is a stream the test feeds: what it hands its reader, in order, and
// then its end, which it answers from then on, as a screen.Stream does. Once
// changing, its page changes during every write: a take with nothing queued
// hands a newer frame. It keeps every admission of its person's take it is
// told.
type stand struct {
	ready    chan struct{}
	mu       sync.Mutex
	queue    []screen.Record
	ended    error
	changing bool
	seq      int64
	told     []bool
	closed   atomic.Bool
}

func (s *stand) Ready() <-chan struct{} { return s.ready }

func (s *stand) Take() (screen.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.ended != nil:
		return screen.Record{}, false, s.ended
	case len(s.queue) > 0:
		r := s.queue[0]
		s.queue = s.queue[1:]
		return r, true, nil
	case s.changing:
		s.seq++
		jpeg := []byte("\xff\xd8 a newer frame \xff\xd9")
		return screen.Record{Frame: &browser.FrameMeta{V: 1, Boot: "0123456789abcdef", Seq: s.seq, Tab: "t",
			Width: 2, Height: 2, Bytes: len(jpeg)}, JPEG: jpeg}, true, nil
	}
	return screen.Record{}, false, nil
}

func (s *stand) Close() { s.closed.Store(true) }

func (s *stand) SetTakeAdmitted(admitted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.told = append(s.told, admitted)
}

// admitted is every admission of its person's take the stream was told, in
// order.
func (s *stand) admitted() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.told)
}

// change makes the page change during every write from now on.
func (s *stand) change() {
	s.mu.Lock()
	s.changing = true
	s.mu.Unlock()
	s.signal()
}

func (s *stand) hand(r ...screen.Record) {
	s.mu.Lock()
	s.queue = append(s.queue, r...)
	s.mu.Unlock()
	s.signal()
}

func (s *stand) end(err error) {
	s.mu.Lock()
	s.ended = err
	s.mu.Unlock()
	s.signal()
}

func (s *stand) signal() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// watches admits every watch, keeping what each was admitted with, and starts
// a stand for each it is handed. A case serves one request at a time, so the
// n-th watch started is the n-th admitted.
type watches struct {
	mu      sync.Mutex
	specs   []screen.WatchSpec
	streams []*stand
}

func (w *watches) Admit(spec screen.WatchSpec) (screen.Admission, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.specs = append(w.specs, spec)
	return screen.Admission{}, nil
}

func (w *watches) Watch(context.Context, screen.Admission) (browserapi.Watched, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	st := &stand{ready: make(chan struct{}, 1)}
	w.streams = append(w.streams, st)
	return st, nil
}

// asked is how many watches were started, each of which a node's followers
// would ask the seat's holder about.
func (w *watches) asked() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.streams)
}

func (w *watches) stream(i int) *stand {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.streams[i]
}

// spec is what the i-th watch was admitted with.
func (w *watches) spec(i int) screen.WatchSpec {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.specs[i]
}

// surface is the stream's surface over the real stream.Service (held), which
// decides each stream's credential again, and a guard that resolves the
// people's sessions; the company it decides on, the run records and audit it
// reads and writes, the watches it starts, and the node's drain.
type surface struct {
	svc      *browserapi.Service
	mux      *http.ServeMux
	guard    *auth.Guard
	held     *stream.Service
	sessions *signedIn
	chart    *chart
	runs     *runs
	audit    *audit
	watches  browserapi.Watches
	controls *controls
	views    *views
	holder   *holder
	drain    *drain
}

// drain is the node's drain as the surface is handed it: begun once a case
// begins it, answering each request it refuses with a refusal of its own,
// which it counts.
type drain struct {
	begun   atomic.Bool
	refused atomic.Int64
}

func (d *drain) Draining() bool { return d.begun.Load() }

func (d *drain) Refuse(w http.ResponseWriter, _ *http.Request) {
	d.refused.Add(1)
	httpjson.UnavailableWith(w, httpjson.CodeDraining, 30, httpjson.Detail{"detail": "the node drains"})
}

// newRuns are the fleet's records of runs.
func newRuns(records ...sandbox.PendingRun) *runs {
	r := &runs{by: map[string]sandbox.PendingRun{}}
	for _, run := range records {
		r.by[run.TurnID] = run
	}
	return r
}

// newSurface serves the stream over records, starting each watch with w.
func newSurface(t *testing.T, w browserapi.Watches, records ...sandbox.PendingRun) *surface {
	t.Helper()
	return newSurfaceOver(t, w, newRuns(records...))
}

// newSurfaceOver serves the stream over the run records r, starting each
// watch with w, its control reading the holder's view from the case's views.
func newSurfaceOver(t *testing.T, w browserapi.Watches, r *runs) *surface {
	t.Helper()
	return serveSurface(t, w, r, true, nil)
}

// newSurfaceViewing is [newSurfaceOver] whose control reads the holder's view
// through read, or from the case's views where read is nil.
func newSurfaceViewing(t *testing.T, w browserapi.Watches, r *runs, read browserapi.Views) *surface {
	t.Helper()
	return serveSurface(t, w, r, true, read)
}

// newSurfaceServingNoTake is [newSurface] on a node whose store offers no
// control class: it mounts no control and offers no take.
func newSurfaceServingNoTake(t *testing.T, w browserapi.Watches, records ...sandbox.PendingRun) *surface {
	t.Helper()
	return serveSurface(t, w, newRuns(records...), false, nil)
}

// serveSurface serves the stream over the run records r, starting each watch
// with w, and a person's control where controlled, reading the holder's view
// through read, or from the case's views where read is nil.
func serveSurface(t *testing.T, w browserapi.Watches, r *runs, controlled bool, read browserapi.Views) *surface {
	t.Helper()
	b := surfaceBootstrap()
	sessions, company := signIn(t), newChart()
	guard := sessions.guard(t, &b)
	held, err := stream.NewService(livestate.New(), stream.Options{Fleet: fleettime.New(nil, nil),
		Health:    func() stream.Health { return status("ok") },
		Posture:   func(stream.Health) stream.FramePosture { return stream.FrameLive },
		Seats:     func() tokens.Seats { return tokens.Seats{} },
		Roster:    func() []map[string]any { return nil },
		Org:       func() any { return map[string]any{} },
		Tools:     func() any { return nil },
		Schedules: func() any { return []any{} },
		Placement: func() (map[string]bool, error) { return map[string]bool{}, nil },
		Chart:     company,
		Holders:   noHolders{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.Stop)
	c, a := newControls(), &audit{}
	s := &surface{guard: guard, held: held, sessions: sessions, chart: company, runs: r, audit: a, watches: w,
		controls: c, views: &views{store: c, audit: a, by: map[uuid.UUID]screen.Status{}}, drain: &drain{}}
	s.holder = &holder{controls: s.controls}
	s.mount(t, controlled, read)
	return s
}

// surfaceBootstrap is the configuration every node of a case serves under.
func surfaceBootstrap() config.Bootstrap {
	b := config.DefaultBootstrap()
	b.API.ExternalURL = "http://127.0.0.1:8000"
	b.API.Auth.Admin = iam.AdminServe
	return b
}

// mount serves s's surface on a mux of its own, built with [surface.options].
func (s *surface) mount(t *testing.T, controlled bool, read browserapi.Views) {
	t.Helper()
	svc, err := browserapi.New(s.options(controlled, read))
	if err != nil {
		t.Fatal(err)
	}
	s.svc, s.mux = svc, http.NewServeMux()
	if err := s.svc.Routes(s.mux); err != nil {
		t.Fatal(err)
	}
}

// options are what s's surface is built with: its fleet's stream, run
// records, audit and seat holders, and a person's control where controlled,
// reading the holder's view through read, or from s's views where read is
// nil, on s's node, its drain.
func (s *surface) options(controlled bool, read browserapi.Views) browserapi.Options {
	if read == nil {
		read = s.views
	}
	b := surfaceBootstrap()
	sources := queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: s.runs, Chart: s.chart}
	o := browserapi.Options{Clock: fleettime.New(nil, nil), Watches: s.watches, Decide: sources.MayWatchBrowser,
		Recheck: sources.WatchDecision, Holds: s.held, Credentials: s.guard, Chart: s.chart,
		CrossSite: auth.NewCSRF(&b), Audit: s.audit}
	if controlled {
		o.Controls, o.Runs, o.Views, o.Inputs = s.controls, s.runs, read, s.holder
		o.Company, o.Drain = func() *org.Organization { return nil }, s.drain
	}
	return o
}

// peer is another node of s's fleet: the same store, run records, audit,
// sessions and seat holders, and views, a drain and a service of its own.
func (s *surface) peer(t *testing.T) *surface {
	t.Helper()
	p := *s
	p.views = &views{store: s.controls, audit: s.audit, by: map[uuid.UUID]screen.Status{}}
	p.drain = &drain{}
	p.mount(t, true, nil)
	return &p
}

type status string

func (s status) NodeStatus() string { return string(s) }

type noHolders struct{}

func (noHolders) HolderRecord(context.Context, string) (string, error) {
	return "", errors.New("no directory here")
}

// response is one request the surface serves, its body read as the handler
// writes it.
type response struct {
	header http.Header
	status chan int
	body   *io.PipeReader
	w      *io.PipeWriter
	once   sync.Once
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *response) Header() http.Header { return r.header }

func (r *response) WriteHeader(code int) { r.once.Do(func() { r.status <- code }) }

func (r *response) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.w.Write(p)
}

func (r *response) Flush() {}

// request is a GET of target as `as`: a person by their session cookie,
// naming them as its reader unless unnamed, through the guard; anybody else
// (an agent, an assistant, a machine token) resolved as the guard would hand
// them over, with no cookie. A handshake asks to become a WebSocket.
type request struct {
	as        iam.Principal
	target    string
	unnamed   bool
	handshake bool
}

// serve sends q.
func (s *surface) serve(t *testing.T, q request) *response {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, q.target, nil)
	if q.handshake {
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
	}
	var h http.Handler = s.mux
	if cookie, person := s.sessions.cookies[q.as.ID]; person && q.as.Via == "" {
		r.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: cookie})
		if !q.unnamed {
			r.Header.Set("X-Crewlet-Reader", q.as.ID.String())
		}
		h = s.guard.Middleware(s.mux)
	} else {
		r = r.WithContext(iam.WithPrincipal(r.Context(), q.as))
	}
	body, w := io.Pipe()
	resp := &response{header: http.Header{}, status: make(chan int, 1), body: body, w: w, cancel: cancel,
		done: make(chan struct{})}
	go func() {
		defer close(resp.done)
		defer func() { _ = w.Close() }()
		h.ServeHTTP(resp, r)
	}()
	return resp
}

// code is the response's status, once written.
func (r *response) code() int { return <-r.status }

// refusal is a refused response's envelope, the handler having returned.
func (r *response) refusal(t *testing.T) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.NewDecoder(r.body).Decode(&body); err != nil {
		t.Fatalf("a refusal's body is no JSON object: %v", err)
	}
	<-r.done
	return body
}

// next is the stream's next record, its head decoded into a map.
func (r *response) next(t *testing.T) (browserapi.Record, map[string]any) {
	t.Helper()
	rec, err := browserapi.ReadRecord(r.body)
	if err != nil {
		t.Fatalf("the stream's next record: %v", err)
	}
	var head map[string]any
	if err := json.Unmarshal(rec.Head, &head); err != nil {
		t.Fatal(err)
	}
	return rec, head
}

// leave is the reader closing its stream, and waits for the handler to
// return.
func (r *response) leave() {
	r.cancel()
	_ = r.body.Close()
	<-r.done
}

// rest is every record the stream writes until it closes, the handler having
// returned.
func (r *response) rest(t *testing.T) []browserapi.Record {
	t.Helper()
	var records []browserapi.Record
	for {
		rec, err := browserapi.ReadRecord(r.body)
		if errors.Is(err, io.EOF) {
			<-r.done
			return records
		}
		if err != nil {
			t.Fatalf("the stream's next record: %v", err)
		}
		records = append(records, rec)
	}
}

// endWithin reads the stream to its `end` record, past every other, and on to
// the close that follows it, answering the end's head decoded into a map. A
// stream with no end within d by the bubble's clock fails the case, so a
// stream left open is red rather than read for ever.
//
//fixedwait:bubble
func (r *response) endWithin(t *testing.T, d time.Duration) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); {
		rec, head := r.next(t)
		if rec.Kind != browserapi.KindEnd {
			continue
		}
		if after := r.rest(t); len(after) > 0 {
			t.Errorf("the stream wrote %d records past its end, the first a %s", len(after), after[0].Kind)
		}
		return head
	}
	t.Fatalf("the stream did not end within %v", d)
	return nil
}

// endAmong reads the stream's next n records at most and requires its `end`
// among them, then the close that follows it, answering the end's head. A
// stream that keeps writing past what ended it fails the case at the n-th
// record, its reader then leaving, rather than being read for ever.
func (r *response) endAmong(t *testing.T, n int) map[string]any {
	t.Helper()
	var kinds []browserapi.StreamKind
	for range n {
		rec, head := r.next(t)
		if rec.Kind != browserapi.KindEnd {
			kinds = append(kinds, rec.Kind)
			continue
		}
		if after := r.rest(t); len(after) > 0 {
			t.Errorf("the stream wrote %d records past its end, the first a %s", len(after), after[0].Kind)
		}
		return head
	}
	r.leave()
	t.Fatalf("the stream wrote %v and no end", kinds)
	return nil
}
