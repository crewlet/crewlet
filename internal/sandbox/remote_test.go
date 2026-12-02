package sandbox_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/remotetest"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// remoteToken is the reference service's credential in these tests.
const remoteToken = "box-service-token"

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

func newRemote(t *testing.T, owner string) *remoteFixture {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	f := &remoteFixture{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	f.service = &remotetest.Service{Backend: local, Placement: sandbox.Direct, Token: remoteToken, Now: f.clock}
	srv := httptest.NewServer(f.service.Handler())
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

func (f *remoteFixture) create(t *testing.T, turn string) sandbox.Sandbox {
	t.Helper()
	box, err := f.backend.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: turn, PauseTTLSec: 120})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = box.Close(context.Background()) })
	return box
}

// A remote box keeps the file contract every box keeps, read and written over
// the protocol through the reference service.
func TestARemoteBoxKeepsTheFileContract(t *testing.T) {
	t.Parallel()
	sandboxtest.Box(t, func(t *testing.T) sandbox.Sandbox {
		return sandbox.CapReads(newRemote(t, "node-a").create(t, "turn-1"), sandboxtest.ReadCap)
	})
}

// A REMOTE BOX RUNS COMMANDS AND DETACHED JOBS IN ITS HOME, and its job is
// killed as a whole. Mutation: send the command's cwd unmapped, and the
// workspace's file is not found.
func TestARemoteBoxRunsCommandsAndJobsInItsHome(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "node-a")
	box := f.create(t, "turn-1")
	if box.Home() != boxproto.Home {
		t.Fatalf("Home = %q, want the protocol's %q", box.Home(), boxproto.Home)
	}
	if err := box.WriteFile(t.Context(), box.Home()+"/workspace/note.txt", []byte("hello")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	res, err := box.Exec(t.Context(), "cat note.txt; echo oops >&2; exit 3", sandbox.ExecOptions{
		Env: map[string]string{"GREETING": "hi"},
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.ExitCode != 3 || res.Stdout != "hello" || strings.TrimSpace(res.Stderr) != "oops" {
		t.Fatalf("Exec = %+v, want exit 3, the workspace file on stdout and the error on stderr", res)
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

// A JOB ITS BOX DOES NOT KNOW IS LOST, never an error the poll retries for
// good: nothing that saw it run saw it end. Mutation: answer job_gone as an
// error, and the poll never settles.
func TestAJobItsRemoteBoxDoesNotKnowIsLost(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "node-a")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/jobs/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"job_gone","message":"no such job"}}`))
			return
		}
		f.service.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.url, f.client = srv.URL, srv.Client()
	f.backend = f.backendAs(t, "node-a", remoteToken)
	box := f.create(t, "turn-1")
	if state, err := box.Job(t.Context(), "42"); err != nil || state != sandbox.JobLost {
		t.Fatalf("Job of an unknown job = %q, %v; want lost", state, err)
	}
}

// A PAUSED REMOTE BOX IS NEVER WOKEN BY A READER: Attach refuses it, Connect
// resumes it, and a box the service removed is gone to both while a second
// removal is no error. Mutation: let Attach hand back a paused box, and the
// first assertion fails.
func TestAPausedRemoteBoxIsWokenOnlyByConnect(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "node-a")
	box := f.create(t, "turn-1")
	if err := box.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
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
	f := newRemote(t, "node-a")
	mine := f.create(t, "turn-1")
	theirs := f.backendAs(t, "node-b", remoteToken)
	other, err := theirs.Create(t.Context(), sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-2"})
	if err != nil {
		t.Fatalf("Create as node-b: %v", err)
	}
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	boxes, err := f.backend.RunBoxes()
	if err != nil {
		t.Fatalf("RunBoxes: %v", err)
	}
	if len(boxes) != 1 || boxes[0].SandboxID != mine.ID() || boxes[0].TurnID != "turn-1" ||
		boxes[0].Placement != sandbox.Remote {
		t.Fatalf("RunBoxes = %+v, want node-a's one box for turn-1 in the remote cell", boxes)
	}
	if checks, err := f.backend.CheckBoxes(); err != nil || len(checks) != 0 {
		t.Fatalf("CheckBoxes = %+v, %v; want none", checks, err)
	}
}

// A BOX NOBODY TOUCHES IS BOUNDED BY ITS LEASES: a running box past the host
// grace, a paused one past its pause TTL and the grace together; a touch
// renews the lease. Mutation: send the pause TTL alone as the paused lease, and
// the paused box is removed early.
func TestARemoteBoxNobodyTouchesIsBoundedByItsLeases(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "node-a")
	running := f.create(t, "turn-1")
	paused := f.create(t, "turn-2")
	if err := paused.Pause(t.Context()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	f.advance(50 * time.Second)
	if err := running.Touch(t.Context()); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	f.advance(50 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 0 {
		t.Fatalf("Expire after a touch = %v, want nothing lapsed", lapsed)
	}
	f.advance(15 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 1 || lapsed[0] != running.ID() {
		t.Fatalf("Expire past the grace = %v, want the running box %s", lapsed, running.ID())
	}
	f.advance(65 * time.Second)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 0 {
		t.Fatalf("Expire inside the pause TTL and grace = %v, want the paused box kept", lapsed)
	}
	f.advance(time.Minute)
	if lapsed := f.service.Expire(t.Context()); len(lapsed) != 1 || lapsed[0] != paused.ID() {
		t.Fatalf("Expire past the pause TTL and grace = %v, want the paused box %s", lapsed, paused.ID())
	}
}

// EVERY REFUSAL IS CLASSED BY WHAT CLEARS IT: a wrong token, an old protocol
// and a login of the engine host by a change of configuration, a full service
// by a wait. Mutation: class at_capacity as configuration, and a full service
// fails the launch instead of holding it.
func TestARemoteRefusalIsClassedByWhatClearsIt(t *testing.T) {
	t.Parallel()
	f := newRemote(t, "node-a")
	spec := sandbox.Spec{Placement: sandbox.Remote, TurnID: "turn-1"}

	wrong := f.backendAs(t, "node-a", "not-the-token")
	_, err := wrong.Create(t.Context(), spec)
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
		t.Errorf("a wrong token = %v (%q), want configuration", err, why)
	}

	f.service.SetFull(true)
	_, err = f.backend.Create(t.Context(), spec)
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable || !why.Waits() {
		t.Errorf("a full service = %v (%q), want provider_unavailable, which waits", err, why)
	}
	f.service.SetFull(false)

	login := spec
	login.CredentialFiles = map[string]string{".claude/.credentials.json": "/nonexistent"}
	_, err = f.backend.Create(t.Context(), login)
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyConfiguration {
		t.Errorf("a login of the engine host = %v (%q), want configuration", err, why)
	}

	if err := f.backend.Service(t.Context()); err != nil {
		t.Errorf("Service against a v1 service = %v, want nil", err)
	}
	f.service.Versions = []string{"v0"}
	if why, _ := sandbox.WhyOf(f.backend.Service(t.Context())); why != sandbox.WhyConfiguration {
		t.Errorf("Service against a service without v1 = %q, want configuration", why)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	unreachable, nerr := sandbox.NewBoxService(sandbox.BoxServiceOptions{URL: srv.URL, Token: remoteToken,
		Owner: "node-a", Client: srv.Client()})
	if nerr != nil {
		t.Fatalf("NewBoxService: %v", nerr)
	}
	_, err = unreachable.Create(t.Context(), spec)
	if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable {
		t.Errorf("a service that does not answer = %v (%q), want provider_unavailable", err, why)
	}
}

// THE SERVICE'S ADDRESS CARRIES THE ENGINE'S TOKEN AND EVERY RUN'S
// CREDENTIALS, so plain http is admitted to a loopback host alone.
func TestARemoteBoxServiceIsReachedOverTLSOffThisHost(t *testing.T) {
	t.Parallel()
	for raw, ok := range map[string]bool{
		"https://boxes.example.com":       true,
		"https://boxes.example.com/api/":  true,
		"http://127.0.0.1:8080":           true,
		"http://[::1]:8080":               true,
		"http://localhost:8080":           true,
		"http://boxes.example.com":        false,
		"boxes.example.com":               false,
		"ftp://boxes.example.com":         false,
		"https://boxes.example.com/?a=b":  false,
		"https://user@boxes.example.com/": false,
	} {
		if _, err := sandbox.RemoteServiceURL(raw); (err == nil) != ok {
			t.Errorf("RemoteServiceURL(%q) = %v, want admitted %v", raw, err, ok)
		}
	}
}
