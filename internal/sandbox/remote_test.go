package sandbox_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/remotetest"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The reference service's credentials in these tests: two accounts, and a
// third token of a suspended one.
const (
	remoteToken    = "box-service-token"
	otherToken     = "other-account-token"
	suspendedToken = "suspended-account-token"
)

// remoteFixture is a reference box service over a direct local backend, and
// the engine's remote backend pointed at it.
type remoteFixture struct {
	service *remotetest.Service
	backend *sandbox.BoxService
	url     string
	client  *http.Client

	mu  sync.Mutex
	now time.Time
}

// newRemote serves the reference service, through each wrap given (a test's
// stand-in for a service that misbehaves on some route).
func newRemote(t *testing.T, owner string, wrap ...func(http.Handler) http.Handler) *remoteFixture {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	f := &remoteFixture{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.service = &remotetest.Service{
		Backend: local, Placement: sandbox.Direct, Now: f.clock,
		Accounts:  map[string]string{remoteToken: "acme", otherToken: "example", suspendedToken: "paused-co"},
		Suspended: map[string]bool{"paused-co": true},
	}
	handler := f.service.Handler()
	for _, w := range wrap {
		handler = w(handler)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	f.url, f.client = srv.URL, srv.Client()
	f.backend = f.backendAs(t, owner, remoteToken)
	return f
}

func (f *remoteFixture) backendAs(t *testing.T, owner, token string) *sandbox.BoxService {
	t.Helper()
	backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
		URL: f.url, Token: token, Owner: owner, HostGrace: time.Minute, Client: f.client,
	})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	return backend
}

func (f *remoteFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *remoteFixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *remoteFixture) create(t *testing.T, turn string, env ...map[string]string) sandbox.Sandbox {
	t.Helper()
	spec := sandbox.Spec{Placement: sandbox.Remote, TurnID: turn, PauseTTLSec: 120}
	if len(env) > 0 {
		spec.Env = env[0]
	}
	box, err := f.backend.Create(t.Context(), spec)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(context.Background()) })
	return box
}

// on answers route's requests with answer and passes every other request on.
func on(route string, answer http.HandlerFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		mux := http.NewServeMux()
		mux.Handle("/", next)
		mux.HandleFunc(route, answer)
		return mux
	}
}

// refusing answers status with body.
func refusing(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func whyOf(err error) sandbox.Why {
	why, _ := sandbox.WhyOf(err)
	return why
}

// A remote box keeps the file contract every box keeps, read and written over
// the protocol through the reference service, its files edited in place in the
// backend's box the service answers for.
func TestARemoteBoxKeepsTheFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.Box(t, func(t *testing.T) (sandbox.Sandbox, sandboxtest.InPlace) {
		f := newRemote(t, "acme/node-a")
		box := f.create(t, "turn-1")
		backing, ok := f.service.Backing(box.ID())
		if !ok {
			t.Fatalf("the service holds no box %q", box.ID())
		}
		edits := hostEdits(boxproto.Home, backing.Home())
		edits.AgainByPath = true
		return sandbox.CapReads(box, sandboxtest.ReadCap), edits
	})
}

// A REMOTE READ STANDS FOR ONE VERSION OF ITS FILE ONLY AS ITS SERVICE SAYS: a
// read answered without the file's identity is refused as a service older than
// the engine, and one whose body ends without the change trailer, or with one
// that does not say the file was left alone, tells [sandbox.FileChanged],
// however the file stands at a later read.
//
// Mutations, each red: take a missing identity for an absent file; take a
// missing, garbled or changed trailer for the later read's answer.
func TestARemoteReadStandsForOneVersionOnlyAsItsServiceSays(t *testing.T) {
	t.Parallel()
	const identity = "1.2.5.3.4.1"
	answer := func(id, trailer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(boxproto.HeaderFileSize, "5")
			if id != "" {
				w.Header().Set(boxproto.HeaderFileIdentity, id)
			}
			w.Header().Set("Trailer", boxproto.HeaderFileChange)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("bytes"))
			if trailer != "" {
				w.Header().Set(boxproto.HeaderFileChange, trailer)
			}
		}
	}
	read := func(t *testing.T, h http.HandlerFunc) (sandbox.FileChange, error) {
		t.Helper()
		box := newRemote(t, "acme/node-a", on(boxproto.RouteReadFile, h)).create(t, "turn-1")
		r, _, err := box.OpenWhole(t.Context(), box.Home()+"/report.md")
		if err != nil {
			return "", err
		}
		defer func() { _ = r.Close() }()
		if got, err := io.ReadAll(r); err != nil || string(got) != "bytes" {
			t.Fatalf("reading the answer: %q, %v", got, err)
		}
		return sandbox.ChangeOf(r)
	}
	if _, err := read(t, answer("", string(sandbox.FileUnchanged))); whyOf(err) != sandbox.WhyConfiguration ||
		!strings.Contains(err.Error(), boxproto.HeaderFileIdentity) {
		t.Errorf("a read with no identity = %v (%q), want configuration naming %s", err, whyOf(err),
			boxproto.HeaderFileIdentity)
	}
	if got, err := read(t, answer(identity, string(sandbox.FileUnchanged))); err != nil || got != sandbox.FileUnchanged {
		t.Errorf("a read told unchanged of a file the same since tells %q (%v), want %q", got, err,
			sandbox.FileUnchanged)
	}
	for _, trailer := range []string{"", "garbled", string(sandbox.FileChanged)} {
		if got, err := read(t, answer(identity, trailer)); err != nil || got != sandbox.FileChanged {
			t.Errorf("a read whose trailer is %q tells %q (%v), want %q", trailer, got, err, sandbox.FileChanged)
		}
	}
}

// A REMOTE BOX RUNS COMMANDS AND DETACHED JOBS IN ITS HOME, with the box's
// environment and a command's own laid over it, and its job is killed as a
// whole. Mutation: drop the box's environment in the reference service, and
// the first word is empty.
func TestARemoteBoxRunsCommandsAndJobsInItsHome(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	box := f.create(t, "turn-1", map[string]string{"FIRST": "box", "SECOND": "box"})
	if box.Home() != boxproto.Home {
		t.Fatalf("Home = %q, want the protocol's %q", box.Home(), boxproto.Home)
	}
	if err := box.WriteFile(t.Context(), box.Home()+"/workspace/note.txt", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	res, err := box.Exec(t.Context(), `cat note.txt; echo " $FIRST $SECOND"; echo oops >&2; exit 3`,
		sandbox.ExecOptions{Env: map[string]string{"SECOND": "command"}})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 3 || res.Stdout != "hello box command\n" || strings.TrimSpace(res.Stderr) != "oops" {
		t.Fatalf("Exec = %+v, want exit 3, the workspace file and the two environments on stdout", res)
	}
	id, err := box.StartBackground(t.Context(), "sleep 60", sandbox.ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if state, err := box.Job(t.Context(), id); err != nil || state != sandbox.JobRunning {
		t.Fatalf("Job = %q, %v; want running", state, err)
	}
	if err := box.KillJob(t.Context(), id); err != nil {
		t.Fatalf("KillJob: %v", err)
	}
	if state, err := box.Job(t.Context(), id); err != nil || !state.Over() {
		t.Fatalf("Job after its kill = %q, %v; want over", state, err)
	}
	if err := box.EndJob(t.Context(), id, 1); !errors.Is(err, sandbox.ErrNotJobProcess) {
		t.Fatalf("EndJob to pid 1 = %v, want ErrNotJobProcess unsent", err)
	}
}

// A HOME-RELATIVE PATH IS THE BOX'S HOME'S over the protocol, as in a local
// box: a setup step's files (a run's Gitlet credential among them) land in
// the home, written relative to it or under "~/", and read back by any name.
// No spelling leaves the home: a path climbing out of it, an absolute one
// elsewhere, or one through a link out of it is refused, and nothing lands
// where the link leads.
//
// Mutation: send a path as written (inBox), and the setup is refused.
func TestAHomeRelativePathIsTheHomesInARemoteBox(t *testing.T) {
	t.Parallel()
	box := newRemote(t, "acme/node-a").create(t, "turn-1")
	ctx := t.Context()
	if err := sandbox.ApplySetup(ctx, box, []sandbox.SetupStep{sandbox.GitAccessStep("a-token"),
		{Name: "npm", Files: map[string]string{"~/.npmrc": "registry"}}}, nil); err != nil {
		t.Fatalf("ApplySetup: %v", err)
	}
	for file, want := range map[string]string{sandbox.GitAccessFile: "a-token",
		boxproto.Home + "/" + sandbox.GitAccessFile: "a-token", "~/.npmrc": "registry",
		boxproto.Home + "/.npmrc": "registry"} {
		if got, err := box.ReadFile(ctx, file); err != nil || string(got) != want {
			t.Errorf("ReadFile(%s) = %q, %v; want %q", file, got, err, want)
		}
	}

	outside := t.TempDir()
	if err := box.WriteFile(ctx, "workspace/keep", nil); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if res, err := box.Exec(ctx, "ln -s "+shellword.Quote(outside)+" out",
		sandbox.ExecOptions{Cwd: boxproto.Home + "/workspace"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("link out of the home: %+v, %v", res, err)
	}
	for _, escape := range []string{"../escape", "~/../escape", "workspace/../../escape", "/etc/escape",
		boxproto.Home + "/../escape", "workspace/out/escape", boxproto.Home + "/workspace/out/escape"} {
		if err := box.WriteFile(ctx, escape, []byte("x")); err == nil {
			t.Errorf("WriteFile(%s) was taken, want a path out of the home refused", escape)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("the link's target holds %v (%v), want nothing written through it", entries, err)
	}
}

// A JOB ITS BOX DOES NOT KNOW IS LOST, never an error the poll retries for
// good: nothing that saw it run saw it end. Mutation: answer job_gone as an
// error, and the poll never settles.
func TestAJobItsRemoteBoxDoesNotKnowIsLost(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a", on(boxproto.RouteJob,
		refusing(http.StatusNotFound, `{"error":{"code":"job_gone","message":"no such job"}}`)))
	box := f.create(t, "turn-1")
	if state, err := box.Job(t.Context(), "42"); err != nil || state != sandbox.JobLost {
		t.Fatalf("Job of an unknown job = %q, %v; want lost", state, err)
	}
}

// A BOX REMOVED UNDER ITS RUN is gone to the engine at its next request, so its
// run is settled rather than polled for good.
func TestARemoteBoxRemovedMidRunIsGone(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	box := f.create(t, "turn-1")
	id, err := box.StartBackground(t.Context(), "sleep 60", sandbox.ExecOptions{})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if err := f.service.Remove(t.Context(), box.ID()); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := box.Job(t.Context(), id); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Job in a removed box = %v, want ErrBoxGone", err)
	}
	if _, err := f.backend.Connect(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Connect to a removed box = %v, want ErrBoxGone", err)
	}
}

// A PAUSED REMOTE BOX IS NEVER WOKEN BY A READER: Attach refuses it, Connect
// resumes it, pausing it again is no error, and a box the service removed is
// gone to both while a second removal is no error. Mutation: let Attach hand
// back a paused box, and the first assertion fails.
func TestAPausedRemoteBoxIsWokenOnlyByConnect(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	box := f.create(t, "turn-1")
	for range 2 {
		if err := box.Pause(t.Context()); err != nil {
			t.Fatalf("Pause: %v", err)
		}
	}
	if _, err := f.backend.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxPaused) {
		t.Fatalf("Attach of a paused box = %v, want ErrBoxPaused", err)
	}
	if _, err := box.Exec(t.Context(), "true", sandbox.ExecOptions{}); !errors.Is(err, sandbox.ErrBoxPaused) {
		t.Fatalf("Exec in a paused box = %v, want ErrBoxPaused", err)
	}
	woken, err := f.backend.Connect(t.Context(), box.ID())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if res, err := woken.Exec(t.Context(), "echo up", sandbox.ExecOptions{}); err != nil || res.Stdout != "up\n" {
		t.Fatalf("Exec after Connect = %+v, %v; want it running", res, err)
	}
	if err := f.backend.Kill(t.Context(), box.ID()); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if err := f.backend.Kill(t.Context(), box.ID()); err != nil {
		t.Fatalf("a second Kill = %v, want nil for a box already gone", err)
	}
	for name, reach := range map[string]func(context.Context, string) (sandbox.Sandbox, error){
		"Attach": f.backend.Attach, "Connect": f.backend.Connect,
	} {
		if _, err := reach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
			t.Errorf("%s of a removed box = %v, want ErrBoxGone", name, err)
		}
	}
}

// A NODE LISTS ONLY THE BOXES IT MADE, so its sweep reclaims none of another
// node's. Mutation: list without the owner, and node-b's box is swept by node-a.
func TestANodeListsOnlyTheRemoteBoxesItMade(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	mine := f.create(t, "turn-1")
	theirs := f.backendAs(t, "acme/node-b", remoteToken)
	other, err := theirs.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Create as node-b: %v", err)
	}
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	boxes, err := f.backend.RunBoxes(t.Context())
	if err != nil {
		t.Fatalf("RunBoxes: %v", err)
	}
	if len(boxes) != 1 || boxes[0].SandboxID != mine.ID() || boxes[0].TurnID != "turn-1" ||
		boxes[0].Placement != sandbox.Remote {
		t.Fatalf("RunBoxes = %+v, want node-a's one box for turn-1 in the remote cell", boxes)
	}
}

// A BOX BELONGS TO THE ACCOUNT WHOSE TOKEN MADE IT: another account is told it
// is gone, cannot remove it, and lists none of it, even under the same owner
// name. Mutation: drop the account check in the reference service's lookup, and
// the other account reads the box.
func TestARemoteBoxBelongsToTheCredentialThatMadeIt(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	box := f.create(t, "turn-1")
	stranger := f.backendAs(t, "acme/node-a", otherToken)
	if _, err := stranger.Attach(t.Context(), box.ID()); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach by another account = %v, want ErrBoxGone", err)
	}
	if err := stranger.Kill(t.Context(), box.ID()); err != nil {
		t.Errorf("Kill by another account = %v, want the box gone to it, which is no error", err)
	}
	if listed, err := stranger.RunBoxes(t.Context()); err != nil || len(listed) != 0 {
		t.Errorf("RunBoxes by another account = %+v, %v; want none", listed, err)
	}
	if _, err := f.backend.Attach(t.Context(), box.ID()); err != nil {
		t.Errorf("Attach by the account that made it after the other's Kill = %v, want the box still there", err)
	}
}

// A BOX WHOSE MAKING WAS NEVER ANSWERED is bounded all the same: it is listed
// under the node that asked, for its sweep, and removed by its lease where no
// sweep reclaims it.
func TestARemoteBoxWhoseCreateWasNotAnsweredIsStillBounded(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == boxproto.Path(boxproto.RouteCreate) {
				next.ServeHTTP(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			}
			next.ServeHTTP(w, r)
		})
	})
	_, err := f.backend.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-1"})
	if whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Fatalf("a create whose answer was lost = %v (%q), want provider_unavailable", err, whyOf(err))
	}
	listed, err := f.backend.RunBoxes(t.Context())
	if err != nil || len(listed) != 1 || listed[0].TurnID != "turn-1" {
		t.Fatalf("RunBoxes = %+v, %v; want the box made for turn-1, for the sweep", listed, err)
	}
	f.advance(3 * time.Minute)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 1 || lapsed[0] != listed[0].SandboxID {
		t.Fatalf("Expire past the grace = %v, want the unanswered box %s", lapsed, listed[0].SandboxID)
	}
}

// A BOX NOBODY TOUCHES IS BOUNDED BY ITS LEASES: a running box past the host
// grace and its margin (a minute and a minute here), a paused one past its
// pause TTL as well (two minutes here); a touch renews the lease. Mutation:
// send the pause TTL alone as the paused lease, and the paused box is removed
// with the running one.
func TestARemoteBoxNobodyTouchesIsBoundedByItsLeases(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	running := f.create(t, "turn-1")
	paused := f.create(t, "turn-2")
	if err := paused.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	f.advance(50 * time.Second)
	if err := running.Touch(t.Context()); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	f.advance(110 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 0 {
		t.Fatalf("Expire after a touch = %v, want nothing lapsed", lapsed)
	}
	f.advance(15 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 1 || lapsed[0] != running.ID() {
		t.Fatalf("Expire past the grace = %v, want the running box %s", lapsed, running.ID())
	}
	f.advance(60 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 0 {
		t.Fatalf("Expire inside the pause TTL and grace = %v, want the paused box kept", lapsed)
	}
	f.advance(10 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 1 || lapsed[0] != paused.ID() {
		t.Fatalf("Expire past the pause TTL and grace = %v, want the paused box %s", lapsed, paused.ID())
	}
}

// EVERY REFUSAL IS CLASSED BY WHAT CLEARS IT: a wrong token, a suspended
// account, an old protocol and a login of the engine host by a change of
// configuration, a full service and one that does not answer by a wait.
// Mutation: class at_capacity as configuration, and a full service fails the
// launch instead of holding it.
func TestARemoteRefusalIsClassedByWhatClearsIt(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a")
	spec := sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-1"}

	for token, want := range map[string]string{"not-the-token": "401", suspendedToken: "403"} {
		_, err := f.backendAs(t, "acme/node-a", token).Create(t.Context(), spec)
		if whyOf(err) != sandbox.WhyConfiguration || !strings.Contains(err.Error(), want) {
			t.Errorf("token %q = %v (%q), want a %s classed configuration", token, err, whyOf(err), want)
		}
	}

	f.service.SetFull(true)
	_, err := f.backend.Create(t.Context(), spec)
	if why := whyOf(err); why != sandbox.WhyProviderUnavailable || !why.Waits() {
		t.Errorf("a full service = %v (%q), want provider_unavailable, which waits", err, why)
	}
	f.service.SetFull(false)

	login := spec
	login.CredentialFiles = map[string]string{".claude/.credentials.json": "/nonexistent"}
	if _, err := f.backend.Create(t.Context(), login); whyOf(err) != sandbox.WhyConfiguration {
		t.Errorf("a login of the engine host = %v (%q), want configuration", err, whyOf(err))
	}

	if err := f.backend.Service(t.Context()); err != nil {
		t.Errorf("Service against a v1 service = %v, want nil", err)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	unreachable, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{URL: srv.URL, Token: remoteToken,
		Owner: "acme/node-a", Client: srv.Client()})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	if _, err := unreachable.Create(t.Context(), spec); whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Errorf("a service that does not answer = %v (%q), want provider_unavailable", err, whyOf(err))
	}
}

// A SERVICE THAT DOES NOT SPEAK THIS BUILD'S PROTOCOL is configuration, which no
// wait changes.
func TestARemoteServiceOfAnotherVersionIsRefused(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a", on(boxproto.RouteService, refusing(http.StatusOK, `{"versions":["v0"]}`)))
	if why := whyOf(f.backend.Service(t.Context())); why != sandbox.WhyConfiguration {
		t.Errorf("Service against a service without v1 = %q, want configuration", why)
	}
}

// A CODE THIS BUILD DOES NOT KNOW IS CLASSED BY ITS STATUS: 429 and 5xx wait,
// any other refusal, a redirect among them, is configuration. A redirect is
// never followed: it would carry the token to an address nobody configured.
func TestAnUnknownRemoteRefusalIsClassedByItsStatus(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		followed = true
		mu.Unlock()
	}))
	t.Cleanup(elsewhere.Close)
	for status, want := range map[int]sandbox.Why{
		http.StatusTooManyRequests:     sandbox.WhyProviderUnavailable,
		http.StatusInternalServerError: sandbox.WhyProviderUnavailable,
		http.StatusBadGateway:          sandbox.WhyProviderUnavailable,
		http.StatusTeapot:              sandbox.WhyConfiguration,
		http.StatusFound:               sandbox.WhyConfiguration,
	} {
		f := newRemote(t, "acme/node-a", on(boxproto.RouteService, func(w http.ResponseWriter, r *http.Request) {
			if status == http.StatusFound {
				http.Redirect(w, r, elsewhere.URL, status)
				return
			}
			refusing(status, `{"error":{"code":"something_new","message":"a reason"}}`)(w, r)
		}))
		if why := whyOf(f.backend.Service(t.Context())); why != want {
			t.Errorf("status %d with an unknown code = %q, want %q", status, why, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if followed {
		t.Error("the client followed a redirect")
	}
}

// AN ID IS ESCAPED ONCE, so one holding a slash or a space reaches the service
// as the one segment it is. Mutation: escape it into Path as well, and the
// service reads the escapes.
func TestARemoteBoxIdIsEscapedOnce(t *testing.T) {
	t.Parallel()
	const id = "pool/a b%c{x}"
	got := make(chan string, 1)
	f := newRemote(t, "acme/node-a", on(boxproto.RouteBox, func(w http.ResponseWriter, r *http.Request) {
		got <- r.PathValue("box")
		refusing(http.StatusNotFound, `{"error":{"code":"box_gone","message":"no such box"}}`)(w, r)
	}))
	if _, err := f.backend.Attach(t.Context(), id); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Fatalf("Attach = %v, want the stub's box_gone", err)
	}
	if read := <-got; read != id {
		t.Fatalf("the service read the id as %q, want %q", read, id)
	}
}

// AN ANSWER THE ENGINE CANNOT DRIVE IS CONFIGURATION, and a box made in such a
// shape is removed again: a home elsewhere, a read with no size.
func TestARemoteAnswerOutsideTheProtocolIsRefused(t *testing.T) {
	t.Parallel()
	removed := make(chan string, 1)
	f := newRemote(t, "acme/node-a",
		on(boxproto.RouteCreate, refusing(http.StatusCreated,
			`{"id":"b-1","state":"running","home":"/root","owner":"node-a","turn":"turn-1"}`)),
		on(boxproto.RouteRemove, func(w http.ResponseWriter, r *http.Request) {
			removed <- r.PathValue("box")
			w.WriteHeader(http.StatusNoContent)
		}))
	_, err := f.backend.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-1"})
	if whyOf(err) != sandbox.WhyConfiguration {
		t.Fatalf("a box with its home elsewhere = %v (%q), want configuration", err, whyOf(err))
	}
	if id := <-removed; id != "b-1" {
		t.Fatalf("removed %q, want the box the service answered, b-1", id)
	}

	g := newRemote(t, "acme/node-a", on(boxproto.RouteReadFile, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("bytes"))
	}))
	box := g.create(t, "turn-1")
	if _, err := box.ReadFile(t.Context(), box.Home()+"/report.md"); whyOf(err) != sandbox.WhyConfiguration {
		t.Fatalf("a read with no size = %v (%q), want configuration", err, whyOf(err))
	}
}

// A SERVICE THAT HANGS IS CUT OFF by the client's own budgets, and classed as a
// service that did not answer; a caller that gives up is its own act, never the
// service's. Mutation: drop the bookkeeping budget, and the call hangs.
func TestAHangingRemoteServiceIsCutOffAndACallersCancelIsItsOwn(t *testing.T) {
	t.Parallel()
	hang := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	f := newRemote(t, "acme/node-a", on(boxproto.RouteService, hang), on(boxproto.RouteReadFile, hang))
	box := f.create(t, "turn-1")
	sandbox.ShortenBoxServiceBudgets(f.backend, 50*time.Millisecond, 50*time.Millisecond)
	if err := f.backend.Service(t.Context()); whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Errorf("a hanging route = %v (%q), want provider_unavailable", err, whyOf(err))
	}
	if _, err := box.ReadFile(t.Context(), box.Home()+"/report.md"); whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Errorf("a read whose answer never starts = %v (%q), want provider_unavailable", err, whyOf(err))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.backend.Service(ctx); err == nil || whyOf(err) == sandbox.WhyProviderUnavailable {
		t.Errorf("a call its caller cancelled = %v (%q), want an error not classed provider_unavailable",
			err, whyOf(err))
	}
}

// A LONG REFUSAL KEEPS ITS CODE: the envelope is read whole to find it and its
// message is dropped, so a box gone with a long sentence is still gone, its
// removal is no error, and none of the sentence is repeated. Mutation: read the
// envelope only to a message's cut, and the code is lost and Kill fails.
func TestALongRemoteRefusalKeepsItsCode(t *testing.T) {
	t.Parallel()
	gone := `{"error":{"code":"box_gone","message":"` + strings.Repeat("x", 3000) + `"}}`
	f := newRemote(t, "acme/node-a", on(boxproto.RouteRemove, refusing(http.StatusNotFound, gone)),
		on(boxproto.RouteBox, refusing(http.StatusNotFound, gone)))
	if _, err := f.backend.Attach(t.Context(), "b-1"); !errors.Is(err, sandbox.ErrBoxGone) {
		t.Errorf("Attach under a long refusal = %v, want ErrBoxGone", err)
	} else if strings.Contains(err.Error(), "xxx") {
		t.Errorf("the refusal repeats the service's message: %v", err)
	}
	if err := f.backend.Kill(t.Context(), "b-1"); err != nil {
		t.Errorf("Kill of a box gone under a long refusal = %v, want nil", err)
	}
}

// A REMOTE BOX'S LISTINGS ARE THIS NODE'S ALONE, its check boxes among them,
// whatever owner the service answers each under. Mutation: list check boxes
// without the owner filter, and the stranger's box is reclaimed here.
func TestANodeListsOnlyTheCheckBoxesItMade(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a", on(boxproto.RouteList, refusing(http.StatusOK, `{"boxes":[`+
		`{"id":"mine","state":"running","home":"/home/user","owner":"acme/node-a","check":"attempt-1"},`+
		`{"id":"theirs","state":"running","home":"/home/user","owner":"acme/node-b","check":"attempt-2"},`+
		`{"id":"run","state":"running","home":"/home/user","owner":"acme/node-a","turn":"turn-1"}]}`)))
	checks, err := f.backend.CheckBoxes(t.Context())
	if err != nil || len(checks) != 1 || checks[0].SandboxID != "mine" || checks[0].Check != "attempt-1" {
		t.Fatalf("CheckBoxes = %+v, %v; want this node's one check box", checks, err)
	}
	runs, err := f.backend.RunBoxes(t.Context())
	if err != nil || len(runs) != 1 || runs[0].SandboxID != "run" {
		t.Fatalf("RunBoxes = %+v, %v; want this node's one run box", runs, err)
	}
}

// A WRITE TO A SERVICE THAT TAKES NO BYTES is cut off once it goes the header
// budget without progress, never left to the caller's deadline. Mutation: start
// the timer only at the body's end, and the write hangs.
func TestAWriteToAServiceThatTakesNoBytesIsCutOff(t *testing.T) {
	t.Parallel()
	// A handler that reads no body never sees its client leave, so the test
	// releases it before the server closes.
	release := make(chan struct{})
	f := newRemote(t, "acme/node-a", on(boxproto.RouteWriteFile, func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(func() { close(release) })
	box := f.create(t, "turn-1")
	sandbox.ShortenBoxServiceBudgets(f.backend, time.Minute, 100*time.Millisecond)
	err := box.WriteFile(t.Context(), box.Home()+"/big.bin", make([]byte, 64<<20))
	if whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Fatalf("a write the service never reads = %v (%q), want provider_unavailable", err, whyOf(err))
	}
}

// A REDIRECT'S TARGET IS NEVER NAMED: not its password, query, host or path.
func TestARemoteRedirectNamesNoSecret(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "acme/node-a", on(boxproto.RouteService, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://user:hunter2@elsewhere.example.com/x?token=abc", http.StatusFound)
	}))
	err := f.backend.Service(t.Context())
	if whyOf(err) != sandbox.WhyConfiguration || strings.Contains(err.Error(), "hunter2") ||
		strings.Contains(err.Error(), "abc") || strings.Contains(err.Error(), "elsewhere") {
		t.Fatalf("a redirect = %v (%q), want configuration naming nothing of its target", err, whyOf(err))
	}
}

// THE BACKEND IS REFUSED A TOKEN NO BEARER HOLDS AND AN OWNER EVERY FLEET SHARES.
func TestABoxServiceIsRefusedABadTokenOrASharedOwner(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]sandbox.BoxServiceOptions{
		"a control character": {Token: "tok\x01en", Owner: "acme/node-a"},
		"a tab":               {Token: "tok\ten", Owner: "acme/node-a"},
		"a trailing newline":  {Token: "token\n", Owner: "acme/node-a"},
		"no owner":            {Token: "token"},
		"the default node id": {Token: "token", Owner: "node-0"},
	} {
		opts.URL = "https://boxes.example.com"
		if _, err := sandbox.NewBoxService(opts); err == nil {
			t.Errorf("%s: NewBoxService took it", name)
		}
	}
}

// AN ID PAST THE PROTOCOL'S BOUND never reaches a run's row: the box is refused
// as configuration, and removed again.
func TestARemoteIdPastItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("b", 257)
	f := newRemote(t, "acme/node-a", on(boxproto.RouteCreate, refusing(http.StatusCreated,
		`{"id":"`+long+`","state":"running","home":"/home/user","owner":"acme/node-a","turn":"turn-1"}`)))
	_, err := f.backend.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-1"})
	if whyOf(err) != sandbox.WhyConfiguration {
		t.Fatalf("a 257-byte box id = %v (%q), want configuration", err, whyOf(err))
	}
}

// A PROXY THAT REFUSES THE DIAL IS A SERVICE NOT REACHED: the dial is found
// wherever it stands in the transport's error, beneath the proxy's own, so an
// https service behind a proxy that is down reads as unreachable rather than
// as a connection that broke off. Mutation: look for the dial at the first
// network error alone, and the refused proxy reads as broken off.
func TestARefusedProxyIsAServiceNotReached(t *testing.T) {
	t.Parallel()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	proxy := &url.URL{Scheme: "http", Host: closed.Addr().String()}
	_ = closed.Close()
	backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
		URL: "https://boxes.example.com", Token: remoteToken, Owner: "acme/node-a",
		Client: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}},
	})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	err = backend.Service(t.Context())
	if err == nil || !strings.Contains(err.Error(), "it could not be reached") ||
		whyOf(err) != sandbox.WhyProviderUnavailable {
		t.Errorf("a service behind a proxy that refuses the dial = %v (%q), want not reached, provider_unavailable",
			err, whyOf(err))
	}
}

// PLAIN HTTP NEVER GOES THROUGH A PROXY: the URL rule admits it to this machine
// alone, and a proxy from the environment would carry the token and every run's
// credentials in the clear; https keeps the proxy the transport names.
// Mutation: leave the transport's proxy as it was, and the http request is
// proxied.
func TestAPlainHTTPBoxServiceIsNeverProxied(t *testing.T) {
	t.Parallel()
	proxy, _ := url.Parse("http://proxy.example.com:3128")
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	sandbox.DirectPlainHTTP(transport)
	for raw, want := range map[string]*url.URL{
		"http://localhost:8480/v1/service":     nil,
		"http://127.0.0.1:8480/v1/service":     nil,
		"https://boxes.example.com/v1/service": proxy,
	} {
		req := httptest.NewRequest(http.MethodGet, raw, nil)
		got, err := transport.Proxy(req)
		if err != nil || (got == nil) != (want == nil) || (got != nil && got.String() != want.String()) {
			t.Errorf("proxy for %s = %v, %v; want %v", raw, got, err, want)
		}
	}
	backend, err := sandbox.NewBoxService(sandbox.BoxServiceOptions{
		URL: "http://localhost:8480", Token: remoteToken, Owner: "acme/node-a",
	})
	if err != nil {
		t.Fatalf("NewBoxService: %v", err)
	}
	if got, _ := sandbox.BoxServiceProxy(backend, httptest.NewRequest(http.MethodGet,
		"http://localhost:8480/v1/service", nil)); got != nil {
		t.Errorf("the backend's own client proxies a plain http request through %v", got)
	}
}

// A REFUSAL NEVER CARRIES THE TOKEN ONWARD: a service's message, which may echo
// it or an Authorization header, is never repeated in the refusal a log, the
// probe's detail on the node status record or a person's screen shows.
// Mutation: keep the service's sentence as written, and its words reach the
// probe's detail.
func TestARemoteRefusalNeverCarriesTheToken(t *testing.T) {
	t.Parallel()
	echo := `{"error":{"code":"unauthorized","message":"token ` + remoteToken +
		` refused; got Authorization: Bearer leaked-value-123 ` + strings.Repeat("x", 3000) + `"}}`
	f := newRemote(t, "acme/node-a", on(boxproto.RouteService, refusing(http.StatusUnauthorized, echo)))
	err := f.backend.Service(t.Context())
	if err == nil {
		t.Fatal("Service took a refusal")
	}
	probe := sandbox.ProbeRemote(t.Context(), f.backend)
	for name, text := range map[string]string{"the error": err.Error(), "the probe's detail": probe.Detail} {
		if strings.Contains(text, remoteToken) || strings.Contains(text, "leaked-value-123") ||
			strings.Contains(text, "refused;") {
			t.Errorf("%s carries the service's words: %s", name, text)
		}
	}
}

// A SERVICE'S OWN WORDS NEVER CARRY THE TOKEN ONWARD, wherever they stand: a
// refusal code this build does not know is shown as unknown, and a version
// list is counted, never named. Mutation: show the service's code or versions
// as written, and the token reaches the probe.
func TestAServicesCodeAndVersionsNeverCarryTheToken(t *testing.T) {
	t.Parallel()
	for name, route := range map[string]func(http.Handler) http.Handler{
		"an unknown code": on(boxproto.RouteService, refusing(http.StatusUnauthorized,
			`{"error":{"code":"echo-`+remoteToken+`","message":"refused"}}`)),
		"a version list": on(boxproto.RouteService, refusing(http.StatusOK,
			`{"versions":["v0","echo-`+remoteToken+`"]}`)),
	} {
		f := newRemote(t, "acme/node-a", route)
		err := f.backend.Service(t.Context())
		if err == nil {
			t.Fatalf("%s: Service took it", name)
		}
		probe := sandbox.ProbeRemote(t.Context(), f.backend)
		for what, text := range map[string]string{"the error": err.Error(), "the probe's detail": probe.Detail} {
			if strings.Contains(text, remoteToken) {
				t.Errorf("%s: %s carries the token: %s", name, what, text)
			}
		}
		if name == "a version list" && (!strings.Contains(err.Error(), "it lists 2 other versions") ||
			strings.Contains(err.Error(), "v0")) {
			t.Errorf("%s: %v, want the versions counted and none named", name, err)
		}
	}
}
