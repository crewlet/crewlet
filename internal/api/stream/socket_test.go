package stream_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// socketFixture is a running server plus the pieces a test drives it with.
type socketFixture struct {
	server *httptest.Server
	svc    *stream.Service
	url    string
}

func newSocket(t *testing.T, authOpts func(*config.APIAuth), query stream.Query) *socketFixture {
	t.Helper()
	return newSocketWith(t, authOpts, query, stream.Options{Fleet: fleettime.New(nil, nil)})
}

// newSocketWith is newSocket for a case whose subject is the SERVICE — its
// posture, its tick — rather than the handshake.
func newSocketWith(t *testing.T, authOpts func(*config.APIAuth), query stream.Query,
	opts stream.Options,
) *socketFixture {
	t.Helper()
	b := config.DefaultBootstrap()
	// EVERY FIXTURE IS CREDENTIALLED, because every socket is: there is no
	// anonymous-read posture any more, so a dial with nothing to present
	// is refused before the handshake and every case below would be
	// asserting the refusal rather than its own subject.
	b.API.Auth.Tokens = []config.APIToken{{ID: "founder", Token: fixtureToken}}
	if authOpts != nil {
		authOpts(&b.API.Auth)
	}
	// AND EVERY FIXTURE CREDENTIAL RECEIVES EVERY KIND, the audit feed
	// and every seat's body included: an admin's, on a node serving admin.
	// A case about what a NARROWER credential receives states its own
	// permissions — an empty list included, which is a reader of the
	// overview alone.
	if b.API.Auth.Admin == "" {
		b.API.Auth.Admin = iam.AdminServe
	}
	for i := range b.API.Auth.Tokens {
		if b.API.Auth.Tokens[i].Grants == nil {
			b.API.Auth.Tokens[i].Grants = []iam.Grant{iam.GrantAdmin}
		}
	}
	// THE DEPLOYMENT HAS AN ADDRESS, as every served one must, so a case
	// about the handshake's Origin has something to be judged against. A
	// dial from Go sends no Origin at all, which is how a non-browser
	// client reaches this path and what every other case here does.
	b.API.ExternalURL = fixtureOrigin
	guard := auth.New(&b, fleettime.New(nil, nil))
	svc := buildService(t, opts)

	srv := httptest.NewServer(stream.Handler(guard, auth.NewCSRF(&b), svc, query, nil))
	t.Cleanup(srv.Close)
	return &socketFixture{
		server: srv, svc: svc,
		url: "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/stream",
	}
}

// fixtureOrigin is where every fixture's deployment says a browser reaches it:
// NOT the test server's own address, which is the point — a deployment behind a
// proxy is reached at a public address its listener never sees as `Host`.
const fixtureOrigin = "https://crewlet.example.com"

// fixtureToken is what every fixture's default credential is, and what an
// empty argument to [socketFixture.dial] presents.
const fixtureToken = "fixture-token-long-enough-to-pass"

// dial opens a socket. An empty token presents the fixture's own credential,
// which is what an ordinary case wants; [socketFixture.dialAnonymous] is how a
// case asks for the unauthenticated arm on purpose.
func (f *socketFixture) dial(t *testing.T, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	if token == "" {
		token = fixtureToken
	}
	return f.dialWith(t, token)
}

// bearer is a handshake header presenting token, the one place a client
// other than a browser puts its credential: nothing is read off the URL.
func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// dialAnonymous opens a socket presenting NOTHING.
func (f *socketFixture) dialAnonymous(t *testing.T) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	return f.dialWith(t, "")
}

func (f *socketFixture) dialWith(t *testing.T, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	var opts *websocket.DialOptions
	if token != "" {
		opts = &websocket.DialOptions{HTTPHeader: bearer(token)}
	}
	conn, res, err := websocket.Dial(t.Context(), f.url, opts)
	if err == nil {
		t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	}
	return conn, res, err
}

// next reads one frame as a decoded map.
func next(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return got
}

// waitFor polls until cond holds, or fails with why.
//
// The engine's own goroutine acts on a frame this test wrote, so there is no
// moment the test can synchronise on other than the effect itself.
func waitFor(t *testing.T, cond func() bool, why string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(why)
}

// kindOf is a decoded frame's kind, typed. Compared as they come out of the
// decode, the JSON string "snapshot" is never equal to [stream.KindSnapshot]:
// an `any` holding a string and one holding a Kind differ in dynamic type, so
// `kindOf(frame) != stream.KindSnapshot` is true of every frame there is.
func kindOf(frame map[string]any) stream.Kind {
	kind, _ := frame["kind"].(string)
	return stream.Kind(kind)
}

func write(t *testing.T, conn *websocket.Conn, frame map[string]any) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, raw); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// --- the handshake ------------------------------------------------------- //

func TestASocketOpensAndGetsItsSnapshotImmediately(t *testing.T) {
	t.Parallel()
	// Built entirely from the in-memory projection: no database round trip
	// on connect, which is the whole reason the projection exists.
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	got := next(t, conn)
	if kindOf(got) != stream.KindSnapshot {
		t.Fatalf("first frame = %v, want a snapshot", got["kind"])
	}
	data, _ := got["data"].(map[string]any)
	for _, key := range []string{"health", "agents", "events", "executors", "tokens", "budget"} {
		if _, present := data[key]; !present {
			t.Errorf("snapshot is missing %q", key)
		}
	}
}

func TestTheSnapshotIsStampedByTheServicesClock(t *testing.T) {
	t.Parallel()
	// EVERY ENVELOPE TAKES ITS STAMP FROM ONE CLOCK, the service's own
	// (Options.Now), which every push already read while the handshake's
	// snapshot alone read the wall clock: under a pinned or simulated clock
	// the first frame a socket received was dated in another time than every
	// frame after it.
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	got := next(t, conn)
	if kindOf(got) != stream.KindSnapshot {
		t.Fatalf("first frame = %v, want a snapshot", got["kind"])
	}
	if want := clock.UTC().Format(time.RFC3339Nano); got["ts"] != want {
		t.Fatalf("the snapshot is stamped %v; the service's clock reads %s", got["ts"], want)
	}
}

func TestABadTokenFailsTheHandshakeRatherThanOpeningAndDying(t *testing.T) {
	t.Parallel()
	// Accepting and then closing makes the browser see a connection that
	// opened and died, which a page cannot tell from an engine that fell
	// over. Refusing the handshake is what lets the dashboard show its
	// token gate instead.
	f := newSocket(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{{ID: "founder", Token: "secret"}}
	}, nil)

	conn, res, err := f.dial(t, "wrong")
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("a wrong token opened a socket")
	}
	if res == nil {
		t.Fatalf("no handshake response: %v", err)
	}
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("handshake status = %d, want 401", res.StatusCode)
	}
}

// TestAPlainGETSeparatesARefusedCredentialFromAnAcceptedOne pins the pairing
// the dashboard's token gate is built on.
//
// A browser cannot learn WHY a handshake failed: with no close frame a refusal
// arrives as 1006, like a stopped engine. The dashboard re-asks over plain
// HTTP and reads exactly two answers:
//
//	401 → the credential was refused; prompt, and offer to forget it
//	426 → the credential was fine and only the missing Upgrade header stopped it
//
// Anything else it treats as the network, so a 400 or 500 here strands every
// reader with a stale token (see probeRefusal in dashboard/src/protocol/socket.ts).
func TestAPlainGETSeparatesARefusedCredentialFromAnAcceptedOne(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)

	get := func(t *testing.T, token string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(),
			http.MethodGet, f.server.URL+"/ws/stream", nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := f.server.Client().Do(req)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}

	// The reported failure: a browser holding a stale credential, which is
	// PRESENT and wrong and therefore refused.
	if got := get(t, "stale-from-last-deployment"); got != http.StatusUnauthorized {
		t.Errorf("a refused credential = %d, want 401 — the dashboard "+
			"cannot tell the reader their token is wrong", got)
	}
	// NO CREDENTIAL IS NOW THE SAME ANSWER, which it was not: it used to
	// be 426, because an anonymous socket would have opened. The pairing
	// the dashboard reads is unchanged — 401 means "your credential is the
	// problem" and 426 means "the engine is fine, you used the wrong
	// protocol" — and what moved is which side of it an empty credential
	// falls on.
	if got := get(t, ""); got != http.StatusUnauthorized {
		t.Errorf("no credential = %d, want 401", got)
	}
	// And the one that must NOT read as a refusal, or every reader gets a
	// token dialog for an engine that is merely restarting.
	if got := get(t, fixtureToken); got != http.StatusUpgradeRequired {
		t.Errorf("an accepted credential = %d, want 426", got)
	}
}

func TestAnUnauthenticatedSocketIsRefused(t *testing.T) {
	t.Parallel()
	// The socket carries full LLM transcripts, so it is guarded exactly as
	// the equivalent HTTP read is — which used to mean "unless
	// allow_anonymous_read is on", and now means always.
	f := newSocket(t, nil, nil)

	if conn, _, err := f.dialAnonymous(t); err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Error("a socket opened with no credential at all")
	}
	// And the counterfactual: the right token still gets in, or the
	// assertion above would pass on a fixture that refuses everything.
	conn, _, err := f.dial(t, fixtureToken)
	if err != nil {
		t.Fatalf("a valid token was refused: %v", err)
	}
	if got := next(t, conn); kindOf(got) != stream.KindSnapshot {
		t.Errorf("first frame = %v", got["kind"])
	}
}

// dialFrom opens a socket the way a BROWSER does: carrying the page's Origin.
func (f *socketFixture) dialFrom(t *testing.T, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := bearer(fixtureToken)
	header.Set("Origin", origin)
	conn, res, err := websocket.Dial(t.Context(), f.url,
		&websocket.DialOptions{HTTPHeader: header})
	if err == nil {
		t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	}
	return conn, res, err
}

// THE HANDSHAKE'S ORIGIN IS JUDGED BY THE WRITES' RULE.
//
// The socket used to leave it to its WebSocket library, which compares
// `Origin` with the request's own `Host`. The fixture's deployment is reached
// at an address that is not the test server's — exactly a deployment behind a
// proxy that rewrites `Host` to its upstream's — and its second hostname is
// named in `api.auth.allowed_origins`: both were refused at the handshake
// while every write from them was served.
func TestTheHandshakeAdmitsEveryAddressTheDeploymentIsReachedAt(t *testing.T) {
	t.Parallel()
	f := newSocket(t, func(a *config.APIAuth) {
		a.AllowedOrigins = []string{"https://ops.example.com"}
	}, nil)
	for _, origin := range []string{fixtureOrigin, "https://ops.example.com"} {
		conn, _, err := f.dialFrom(t, origin)
		if err != nil {
			t.Errorf("a handshake from %s was refused: %v", origin, err)
			continue
		}
		if got := next(t, conn); kindOf(got) != stream.KindSnapshot {
			t.Errorf("from %s: first frame = %v, want the snapshot", origin, got["kind"])
		}
	}
}

// AND A PAGE ON ANOTHER SITE IS STILL REFUSED, which is the control and the
// reason the check exists: a browser attaches the session cookie to a
// cross-site page's handshake exactly as it does to its form post, and the
// socket streams the company's state to whoever opened it.
func TestAHandshakeFromAnotherSiteIsRefused(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	conn, res, err := f.dialFrom(t, "https://evil.example.com")
	if err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("a handshake from another site opened a socket")
	}
	if res == nil || res.StatusCode != http.StatusForbidden {
		t.Errorf("status = %v, want 403 csrf_origin", res)
	}
}

// A PLAIN GET IS NOT A HANDSHAKE, so its Origin is not judged: the dashboard
// re-asks this path over fetch to read a refused handshake's status, a
// same-origin GET sends no Origin, and it carries the cookie. Judged, the
// cookie-with-no-Origin arm would answer 403 and the page would report a
// withdrawn surface to somebody whose engine was merely restarting.
func TestThePlainReAskIsNotJudgedForItsOrigin(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		f.server.URL+"/ws/stream", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+fixtureToken)
	req.Header.Set("Origin", "https://evil.example.com")
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUpgradeRequired {
		t.Errorf("status = %d, want 426: a GET that asks for no upgrade "+
			"opens nothing, so there is nothing for its Origin to decide", res.StatusCode)
	}
}

// --- the live channel ----------------------------------------------------- //

func TestAnIngestedEventReachesTheSocket(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if got := next(t, conn); kindOf(got) != stream.KindSnapshot {
		t.Fatalf("first frame = %v", got["kind"])
	}

	f.svc.Ingest(livestate.Envelope{
		ID: "e1", Type: "agent_phase_started", Timestamp: "2026-06-14T12:00:00Z",
		Category: "system", Payload: map[string]any{"agent_id": "a-lead", "role": "Lead", "task_id": "t-1"},
	})

	kinds := map[stream.Kind]bool{}
	for range 2 {
		kinds[kindOf(next(t, conn))] = true
	}
	if !kinds[stream.KindEvent] || !kinds[stream.KindAgents] {
		t.Errorf("kinds = %v, want the event and the derived overlay", kinds)
	}
}

func TestAPingIsAnswered(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn) // snapshot

	write(t, conn, map[string]any{"kind": "ping"})
	if got := next(t, conn); kindOf(got) != stream.KindPong {
		t.Errorf("frame = %v, want a pong", got)
	}
}

func TestAnUnknownFrameKindIsIgnored(t *testing.T) {
	t.Parallel()
	// Unknown kinds are ignored on both ends, which is what makes new ones
	// additive rather than a coordinated release.
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{"kind": "from-the-future"})
	write(t, conn, map[string]any{"kind": "ping"})
	if got := next(t, conn); kindOf(got) != stream.KindPong {
		t.Errorf("an unknown kind broke the socket: %v", got)
	}
}

func TestAMalformedFrameDoesNotDropTheSocket(t *testing.T) {
	t.Parallel()
	// Unparseable input from a client is not a reason to drop a socket
	// that is otherwise working.
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	if err := conn.Write(t.Context(), websocket.MessageText, []byte("not json")); err != nil {
		t.Fatal(err)
	}
	write(t, conn, map[string]any{"kind": "ping"})
	if got := next(t, conn); kindOf(got) != stream.KindPong {
		t.Errorf("a malformed frame broke the socket: %v", got)
	}
}

// --- queries -------------------------------------------------------------- //

func TestAQueryIsAnsweredWithItsCorrelationID(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, func(_ context.Context, what string, params map[string]any) (any, error) {
		return map[string]any{"what": what, "role": params["role"]}, nil
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{
		"kind": "query", "id": 7, "what": "agent",
		"params": map[string]any{"role": "Lead"},
	})
	got := next(t, conn)
	if kindOf(got) != stream.KindResult || got["id"] != float64(7) || got["what"] != "agent" {
		t.Fatalf("answer = %v", got)
	}
	data, _ := got["data"].(map[string]any)
	if data["role"] != "Lead" {
		t.Errorf("params did not reach the query: %v", data)
	}
}

func TestEachQueryFailureCarriesItsOwnCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{stream.ErrUnknownQuery, stream.CodeUnknownQuery},
		{stream.RefusedFor("config", authz.Decision{Reason: authz.ReasonNoGrant,
			Grants: []iam.Grant{iam.GrantAdmin}}), stream.CodeUnauthorized},
		// A BARE REFUSAL SENTINEL NAMES NO DECISION, so it is the fault
		// it is rather than a refusal that cannot say what would change
		// it — see stream.RefusedFor.
		{stream.ErrUnauthorized, stream.CodeQueryFailed},
		{stream.ErrNotFound, stream.CodeNotFound},
		// A REFUSED REQUEST IS NOT A FAILED ONE. Left to the default it
		// reached the client as `query_failed` — retried on every poll
		// of a screen that could never succeed — and was logged by this
		// node as though its own health were in question.
		{stream.ErrBadParams, stream.CodeBadParams},
		{stream.ErrUnavailable, stream.CodeUnavailable},
		// A REVISION THIS NODE CANNOT OPEN, under the /config route's own
		// code: answered `query_failed`, a missing key read as a failure
		// nobody could explain.
		{&stream.RevisionError{What: "config", Code: stream.CodeUnreadableFleetRevision,
			Detail: "This node doesn't hold the key the fleet sealed this revision under."},
			stream.CodeUnreadableFleetRevision},
		{errors.New("the store fell over at /var/lib/crewlet/crewlet.db"), stream.CodeQueryFailed},
	} {
		f := newSocket(t, nil, func(context.Context, string, map[string]any) (any, error) {
			return nil, tc.err
		})
		conn, _, err := f.dial(t, "")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		next(t, conn)

		write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "config"})
		got := next(t, conn)
		if kindOf(got) != stream.KindError || got["error"] != tc.want {
			t.Errorf("%v: answer = %v, want %q", tc.err, got, tc.want)
		}
		// The reason reaches the log, not the client: a failure can
		// carry a database path, and holding the grant a question needs
		// does not make a reader somebody that path is meant for.
		if raw, _ := json.Marshal(got); strings.Contains(string(raw), "/var/lib") {
			t.Errorf("the failure leaked its detail to the client: %s", raw)
		}
		// AND ITS WORDS, where the engine wrote them for the reader.
		var revision *stream.RevisionError
		if errors.As(tc.err, &revision) && got["detail"] != revision.Detail {
			t.Errorf("a revision refusal carried detail %v, want %q", got["detail"],
				revision.Detail)
		}
	}
}

// A WITHHELD FEATURE'S FRAME NAMES THE FEATURE AND THE PLAN PAGE, beside its
// code, as the REST envelope does, so the dashboard links a person to where it
// is asked for; with no plan page set, the frame carries none (ADR-0209).
//
// Mutation: answer the refusal as a bare code, and the screen has no link.
func TestAWithheldFeaturesFrameNamesTheFeatureAndThePlanPage(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"https://console.example.com/plan?want=audit_log", ""} {
		f := newSocket(t, nil, func(context.Context, string, map[string]any) (any, error) {
			return nil, fmt.Errorf("the runtime audit: %w",
				&coord.FeatureWithheldError{Feature: coord.FeatureAuditLog, PlanPage: page})
		})
		conn, _, err := f.dial(t, "")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		next(t, conn)
		write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "events"})
		got := next(t, conn)
		linked, hasLink := got["plan_page"]
		if kindOf(got) != stream.KindError || got["error"] != stream.CodeFeatureWithheld ||
			got["feature"] != "audit_log" || (page != "" && linked != page) || (page == "" && hasLink) {
			t.Errorf("a withheld feature under plan page %q answered %v", page, got)
		}
	}
}

// A REFUSAL FRAME IS THE AUTHORITY TABLE'S MAPPING, AND NEVER A CODE THE
// SOCKET CANNOT SAY.
//
// Every refusal reason is answered with the code and fields
// [authz.RefusalFields] gives it, as REST does: `unauthorized` with the
// reason, the grants and, on an artifact refused for a role, that role;
// `not_found` with nothing for a caller with no relation. The two the mapping
// words in a code this vocabulary lacks (`step_up_required`, `token_refused`)
// are answered as the fault they would be, with no refusal.
//
// Mutation: drop the grants or the role in RefusedFor, answer every refusal
// `unauthorized`, or answer no relation as the fault: this goes red.
func TestARefusalFrameCarriesTheMappingsCodeAndFields(t *testing.T) {
	t.Parallel()
	decisions := map[string]authz.Decision{}
	for _, r := range authz.Reasons {
		d := authz.Decision{Reason: r, Grants: []iam.Grant{iam.GrantWorklet, iam.GrantAdmin}}
		switch r {
		case authz.ReasonStepUp:
			d.Recency = iam.RecencyStepUp
		case authz.ReasonRole:
			d.Role = artifacts.RoleEditor
		}
		decisions[string(r)] = d
	}
	if len(decisions) < 10 {
		t.Fatalf("read %d refusal reasons; a walk that stopped reading the "+
			"vocabulary certifies nothing", len(decisions))
	}
	f := newSocket(t, nil, func(_ context.Context, what string, _ map[string]any) (any, error) {
		return nil, stream.RefusedFor(what, decisions[what])
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)
	spoken := map[string]bool{}
	for i, r := range authz.Reasons {
		write(t, conn, map[string]any{"kind": "query", "id": i + 1, "what": string(r)})
		got := next(t, conn)
		_, code, detail := authz.RefusalFields(decisions[string(r)])
		_, reason := got["reason"]
		_, grants := got["grants"]
		_, role := got["role"]
		switch code {
		case stream.CodeUnauthorized:
			spoken[string(code)] = true
			wantGrants, _ := json.Marshal(detail[authz.DetailGrants])
			gotGrants, _ := json.Marshal(got["grants"])
			wantRole, roleNamed := detail[authz.DetailRole]
			if got["error"] != string(code) || got["reason"] != detail[authz.DetailReason] ||
				string(gotGrants) != string(wantGrants) || role != roleNamed ||
				(roleNamed && got["role"] != wantRole) {
				t.Errorf("%s: the frame = %v, want error %s, reason %v, grants %s and "+
					"role %v, as the mapping gives it", r, got, code,
					detail[authz.DetailReason], wantGrants, wantRole)
			}
		case stream.CodeNotFound:
			spoken[string(code)] = true
			if got["error"] != stream.CodeNotFound || reason || grants || role {
				t.Errorf("%s is %s to the mapping, an id nothing holds; the frame = %v, "+
					"want not_found carrying nothing", r, code, got)
			}
		default:
			if got["error"] != stream.CodeQueryFailed || reason || grants || role {
				t.Errorf("%s is %s to the mapping, which this socket cannot say; "+
					"the frame = %v, want query_failed carrying no refusal", r, code, got)
			}
		}
	}
	if !spoken[stream.CodeUnauthorized] || !spoken[stream.CodeNotFound] {
		t.Fatalf("the walk reached the codes %v, which is not every code a refusal "+
			"is spoken in here", spoken)
	}
}

// A REFUSAL CARRIES ITS SENTENCE, AND NOTHING ELSE DOES.
//
// `bad_params` is the one failure whose text is written for the caller (it
// names the parameter to change), and it reached only the debug log. An
// `unavailable` answer carries the STATE LOG's sentence under the same key
// ([statelog.ConditionSentence]), never the error behind it or the refusal's
// own detail, which is for whoever runs the node. Every other code stays bare:
// its text can carry a path.
//
// Mutation: build the `unavailable` frame by setting its Unavailable alone,
// and the state log's words never reach the frame; read the refusal's detail
// into it, and the operator's remedy does.
func TestARefusalCarriesItsSentenceAndNothingElseDoes(t *testing.T) {
	t.Parallel()
	const sentence = "days is 91, and a spend window is 1 to 90 company days — ask for at most 90"
	const remedy = "raise the stream's byte ceiling"
	full := &statelog.Refused{Code: statelog.RefuseLogFull, Detail: remedy}
	told, _ := statelog.ConditionSentence(full)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&stream.BadParamsError{What: "tokens", Detail: sentence}, sentence},
		{stream.ErrBadParams, ""},
		{fmt.Errorf("%w: tokens: %w", stream.ErrUnavailable,
			errors.New("open /var/lib/crewlet/crewlet.db: busy")), ""},
		{fmt.Errorf("%w: tokens: %w", stream.ErrUnavailable, full), told},
		{errors.New("open /var/lib/crewlet/crewlet.db: " + sentence), ""},
	} {
		f := newSocket(t, nil, func(context.Context, string, map[string]any) (any, error) {
			return nil, tc.err
		})
		conn, _, err := f.dial(t, "")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		next(t, conn)

		write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "tokens"})
		got := next(t, conn)
		detail, present := got["detail"]
		switch {
		case tc.want == "" && present:
			t.Errorf("%v: the frame carried a detail it has no business carrying: %v", tc.err, got)
		case tc.want != "" && detail != httpjson.Sentence(tc.want):
			t.Errorf("%v: detail = %v, want the refusal's own sentence %q", tc.err, detail, tc.want)
		}
		if text, _ := detail.(string); strings.Contains(text, remedy) {
			t.Errorf("%v: the frame carried the refusal's own detail: %v", tc.err, got)
		}
		if tc.want == sentence && got["error"] != stream.CodeBadParams {
			t.Errorf("%v: code = %v, want bad_params", tc.err, got["error"])
		}
	}
}

func TestAQueryWithNoSurfaceIsAnUnknownQuery(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{"kind": "query", "id": 3, "what": "agent"})
	if got := next(t, conn); got["error"] != stream.CodeUnknownQuery {
		t.Errorf("answer = %v", got)
	}
}

// THE CALLER REACHES THE QUERY, and it reaches it in the CONTEXT.
//
// The socket used to hand an operator id along as a fourth argument, converted
// from the very principal the guard had already resolved into that context —
// so a question asking who was calling read a string derived from an answer it
// could have read directly, and the two were one edit from disagreeing.
func TestTheSocketsCallerReachesTheQuery(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 1)
	f := newSocket(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{{ID: "founder", Token: "secret"}}
	}, func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		// BOTH VALUES, because the resolution is the point: a socket
		// this node could not check must not reach a query looking
		// like an anonymous one.
		principal, how := iam.From(ctx)
		if how != iam.Resolved {
			seen <- "unresolved: " + string(how)
			return nil, nil
		}
		seen <- iam.ActorFor(principal).OperatorID
		return nil, nil
	})
	conn, _, err := f.dial(t, "secret")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "config"})
	select {
	case got := <-seen:
		if got != "token:founder" {
			t.Errorf("operator = %q, want token:founder", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query never ran")
	}
}

// TestAWatchNeedsAResolvedCaller pins that a subscription is a WRITE.
//
// A watch installs a row in this node's routing index on behalf of a caller
// for the life of the socket, so an unnameable client that could install one
// would write server state anonymously. Any principal the guard resolved may
// watch and is then decided by the authority table on the seat it names.
//
// The unauthenticated arm is now the handshake's, which this asserts: no
// anonymous socket exists, so the refusal comes before a frame is read. The
// guard inside `watch` stays for the case of the socket path being declared
// exempt, which cannot be reached from here.
func TestAWatchNeedsAResolvedCaller(t *testing.T) {
	t.Parallel()
	// ADMIN, so the counterfactual below is about the credential and not
	// about whose seat "lead" is — which is watch_test.go's.
	f := newSocket(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{{ID: "founder", Token: fixtureToken,
			Grants: []iam.Grant{iam.GrantAdmin}}}
	}, nil)

	if conn, _, err := f.dialAnonymous(t); err == nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Error("a socket with no credential opened, so a watch could reach the index")
	}
	if got := f.svc.Hub().Watchers("lead"); got != 0 {
		t.Errorf("watchers = %d: an unauthenticated client wrote the index", got)
	}

	// The counterfactual: a resolved caller's watch takes, and clearing it
	// releases the bucket.
	held, _, err := f.dial(t, fixtureToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, held)
	write(t, held, map[string]any{"kind": "watch", "seat": "lead"})
	waitFor(t, func() bool { return f.svc.Hub().Watchers("lead") == 1 },
		"a resolved caller's watch never reached the index")
	write(t, held, map[string]any{"kind": "watch", "seat": ""})
	waitFor(t, func() bool { return f.svc.Hub().Watchers("lead") == 0 },
		"clearing a watch left the client in the index")
}

func TestABadFrameTokenDoesNotDowngradeAnAuthenticatedSocket(t *testing.T) {
	t.Parallel()
	// A FRAME CARRIES NO CREDENTIAL any more (see the note above
	// [stream.Handler]), and a client built when it did still sends one.
	// Every question is asked as the principal the handshake resolved, so
	// a garbled token on one frame must change nothing: read, it would
	// answer an operator's question as somebody else, or refuse one the
	// socket had every right to ask.
	seen := make(chan string, 1)
	f := newSocket(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{{ID: "founder", Token: "secret"}}
	}, func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		// BOTH VALUES, because the resolution is the point: a socket
		// this node could not check must not reach a query looking
		// like an anonymous one.
		principal, how := iam.From(ctx)
		if how != iam.Resolved {
			seen <- "unresolved: " + string(how)
			return nil, nil
		}
		seen <- iam.ActorFor(principal).OperatorID
		return nil, nil
	})
	conn, _, err := f.dial(t, "secret")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "config", "token": "garbled"})
	select {
	case got := <-seen:
		if got != "token:founder" {
			t.Errorf("query ran as %q, want the socket's own operator: a bad "+
				"frame token demoted an authenticated socket", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query never ran")
	}
}

func TestQueriesRunConcurrentlyUpToTheBound(t *testing.T) {
	t.Parallel()
	// Concurrent so a store scan cannot stall the live feed, and bounded
	// so an unbounded fan-out cannot starve the engine's own writes. What
	// the bound is PER is the case below this one.
	entered := make(chan struct{}, stream.MaxInFlightQueries*4)
	release := make(chan struct{})
	f := newSocket(t, nil, func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)
	defer close(release)

	for i := range stream.MaxInFlightQueries * 3 {
		write(t, conn, map[string]any{"kind": "query", "id": i, "what": "events"})
	}
	// Exactly the bound get in; the rest queue behind them.
	for range stream.MaxInFlightQueries {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("queries did not run concurrently")
		}
	}
	select {
	case <-entered:
		t.Errorf("more than %d queries ran at once", stream.MaxInFlightQueries)
	case <-time.After(250 * time.Millisecond):
	}
}

// EACH SOCKET HAS ITS OWN IN-FLIGHT BUDGET, and one tab's burst does not hold
// back another's — the same person's included.
//
// The bound is a tab's share of the reader pool, which internal/store sizes as
// "two full dashboards at four queries each", so it is counted in the unit the
// pool was sized in: a socket. It used to be shared by every socket one
// principal held, which made a person's second tab wait on their first; what
// keeps a burst from starving the engine is the store's reserved connection
// for identity reads, not a cap spanning tabs. Two sockets presenting ONE
// credential is the case: the first takes its whole budget and holds it, and
// the second still runs its own four.
func TestEachSocketHasItsOwnInFlightBudget(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, stream.MaxInFlightQueries*8)
	release := make(chan struct{})
	f := newSocket(t, nil, func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	defer close(release)

	first, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, first)
	for i := range stream.MaxInFlightQueries * 2 {
		write(t, first, map[string]any{"kind": "query", "id": i, "what": "events"})
	}
	for range stream.MaxInFlightQueries {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the first socket's queries did not run")
		}
	}

	// THE SAME CREDENTIAL, a second tab, with the first's still blocked.
	second, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial a second tab: %v", err)
	}
	next(t, second)
	for i := range stream.MaxInFlightQueries {
		write(t, second, map[string]any{"kind": "query", "id": 500 + i, "what": "events"})
	}
	for range stream.MaxInFlightQueries {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("a second tab queued behind the first tab's burst")
		}
	}
	// AND STILL BOUNDED: the first socket's queued half did not get in
	// beside them.
	select {
	case <-entered:
		t.Errorf("more than %d queries ran on one socket", stream.MaxInFlightQueries)
	case <-time.After(250 * time.Millisecond):
	}
}

// A QUESTION ITS CLIENT STOPPED WAITING FOR STOPS, AND FREES ITS SLOT: a frame
// naming its wait (`wait_ms`) is asked under a deadline that ends the question
// once the wait has passed, with no answer sent, so the socket's slots and the
// engine's (a transcript read's, which ends with its context) are free for the
// next question; a frame naming none is asked for as long as the socket lasts.
//
// Mutation: ask every question under the socket's context alone, and the
// abandoned questions hold the socket's slots until it closes.
func TestAQueryItsClientStoppedWaitingForStopsAndFreesItsSlot(t *testing.T) {
	t.Parallel()
	ended := make(chan error, stream.MaxInFlightQueries)
	f := newSocket(t, nil, func(ctx context.Context, what string, _ map[string]any) (any, error) {
		_, bounded := ctx.Deadline()
		if what == "events" {
			return bounded, nil
		}
		<-ctx.Done()
		ended <- context.Cause(ctx)
		return nil, ctx.Err()
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	for i := range stream.MaxInFlightQueries {
		write(t, conn, map[string]any{"kind": "query", "id": i, "what": "executor_session", "wait_ms": 1})
	}
	for range stream.MaxInFlightQueries {
		if cause := <-ended; !errors.Is(cause, context.DeadlineExceeded) {
			t.Fatalf("an abandoned question ended %v, want its client's wait passed", cause)
		}
	}
	write(t, conn, map[string]any{"kind": "query", "id": 100, "what": "events"})
	got := next(t, conn)
	if kindOf(got) != stream.KindResult || got["id"] != float64(100) {
		t.Fatalf("the frame after the abandoned questions = %v, want the next question's answer and none of "+
			"theirs", got)
	}
	if got["data"] != false {
		t.Errorf("a question naming no wait is asked under a deadline")
	}
}

// A QUESTION ITS CLIENT CANCELS STOPS AT ONCE, AND FREES ITS SLOT: a
// `query_cancel` frame naming a question in flight ends it with no answer sent,
// though its wait is minutes off, so the socket's slots and the engine's (a
// transcript read's) are free for the next question; one naming no question in
// flight changes nothing.
//
// Mutation: ignore the frame, and the cancelled questions hold every slot until
// their wait passes.
func TestAQueryItsClientCancelsStopsAtOnceAndFreesItsSlot(t *testing.T) {
	t.Parallel()
	ended := make(chan error, stream.MaxInFlightQueries)
	f := newSocket(t, nil, func(ctx context.Context, what string, _ map[string]any) (any, error) {
		if what == "events" {
			return "answered", nil
		}
		<-ctx.Done()
		ended <- context.Cause(ctx)
		return nil, ctx.Err()
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	for i := range stream.MaxInFlightQueries {
		write(t, conn, map[string]any{"kind": "query", "id": i, "what": "executor_session", "wait_ms": 600_000})
	}
	write(t, conn, map[string]any{"kind": "query_cancel", "id": 99})
	for i := range stream.MaxInFlightQueries {
		write(t, conn, map[string]any{"kind": "query_cancel", "id": i})
	}
	for range stream.MaxInFlightQueries {
		if cause := <-ended; !errors.Is(cause, context.Canceled) {
			t.Fatalf("a cancelled question ended %v, want cancelled", cause)
		}
	}
	write(t, conn, map[string]any{"kind": "query", "id": 100, "what": "events"})
	if got := next(t, conn); kindOf(got) != stream.KindResult || got["id"] != float64(100) {
		t.Fatalf("the frame after the cancelled questions = %v, want the next question's answer and none of "+
			"theirs", got)
	}
}

// A QUESTION THAT PANICS IS ANSWERED AS FAILED, AND THE SOCKET AND THE PROCESS
// GO ON, as net/http answers a request whose handler panicked: [panics] hears
// the panic once, in [panics.ScopeAPI], the question is answered
// `query_failed`, and the socket answers the next question.
//
// Mutation: drop the query goroutine's containment, and the panic ends the
// test binary.
func TestAQueryThatPanicsIsAnsweredAsFailedAndTheSocketGoesOn(t *testing.T) {
	t.Parallel()
	defect := errors.New("a question's own defect")
	var mu sync.Mutex
	var heard []panics.Scope
	defer panics.Observe(func(p *panics.Panic) {
		if err, ok := p.Value.(error); ok && errors.Is(err, defect) {
			mu.Lock()
			heard = append(heard, p.Scope)
			mu.Unlock()
		}
	})()
	f := newSocket(t, nil, func(_ context.Context, what string, _ map[string]any) (any, error) {
		if what == "executor_session" {
			panic(defect)
		}
		return "answered", nil
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)

	write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "executor_session"})
	got := next(t, conn)
	if kindOf(got) != stream.KindError || got["id"] != float64(1) || got["error"] != stream.CodeQueryFailed {
		t.Fatalf("the answer to a question that panicked = %v, want its error query_failed", got)
	}
	write(t, conn, map[string]any{"kind": "query", "id": 2, "what": "events"})
	if got = next(t, conn); kindOf(got) != stream.KindResult || got["id"] != float64(2) {
		t.Fatalf("the answer after a question that panicked = %v, want the next question's result", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(heard) != 1 || heard[0] != panics.ScopeAPI {
		t.Errorf("panics heard the question's panic in %v, want once in %q", heard, panics.ScopeAPI)
	}
}

// A READ THAT TAKES ITS WAIT LEAVES THE SOCKET'S OTHER QUESTIONS ANSWERED: a
// transcript page may take minutes in one of the socket's slots
// ([stream.MaxInFlightQueries]), and every other question the tab asks
// meanwhile is answered from the slots left.
//
// Mutation: hold every query to one slot, and the questions after the read
// wait behind it.
func TestAReadInFlightLeavesTheSocketsOtherQuestionsAnswered(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, func(ctx context.Context, what string, _ map[string]any) (any, error) {
		if what == "executor_session" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return "answered", nil
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)
	write(t, conn, map[string]any{"kind": "query", "id": 0, "what": "executor_session", "wait_ms": 600_000})
	for i := 1; i <= 2*stream.MaxInFlightQueries; i++ {
		write(t, conn, map[string]any{"kind": "query", "id": i, "what": "events"})
		if got := next(t, conn); kindOf(got) != stream.KindResult || got["id"] != float64(i) {
			t.Fatalf("question %d, asked while a read was in flight, was answered %v", i, got)
		}
	}
}

func TestASlowQueryDoesNotStallTheLiveFeed(t *testing.T) {
	t.Parallel()
	// The reason queries run off the read loop at all.
	release := make(chan struct{})
	f := newSocket(t, nil, func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)
	defer close(release)

	write(t, conn, map[string]any{"kind": "query", "id": 1, "what": "events"})
	f.svc.Ingest(livestate.Envelope{
		ID: "e1", Type: "agent_phase_started", Timestamp: "2026-06-14T12:00:00Z",
		Category: "system", Payload: map[string]any{"agent_id": "a-lead", "role": "Lead", "task_id": "t-1"},
	})
	if got := next(t, conn); kindOf(got) != stream.KindEvent {
		t.Errorf("frame = %v, want the live event through a blocked query", got["kind"])
	}
}

func TestADisconnectedClientLeavesTheHub(t *testing.T) {
	t.Parallel()
	f := newSocket(t, nil, nil)
	conn, _, err := f.dial(t, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	next(t, conn)
	if got := f.svc.Hub().Clients(); got != 1 {
		t.Fatalf("clients = %d, want 1", got)
	}

	_ = conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if f.svc.Hub().Clients() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("clients = %d after a disconnect, want 0", f.svc.Hub().Clients())
}

// EVERY RESOLVED PRINCIPAL OPENS THE SOCKET, a principal holding no
// permission at all included, and receives the overview and nothing else.
//
// The overview (roster, what each seat is doing, org chart, spend, schedules)
// is everybody's (ADR-0033). What a reader may not read is withheld by the
// audience, kind by kind: the audit feed is an admin's, so the overview
// reader's snapshot carries no `events` key.
//
// Mutation: refuse a principal holding no permission at the handshake, or give
// the overview reader the audit feed, and this fails.
func TestEveryResolvedPrincipalOpensTheSocket(t *testing.T) {
	t.Parallel()
	const overviewToken = "a-token-carrying-no-permission-at-all"
	f := newSocket(t, func(a *config.APIAuth) {
		a.Tokens = []config.APIToken{
			{ID: "founder", Token: fixtureToken},
			{ID: "viewer", Token: overviewToken, Grants: []iam.Grant{}},
		}
	}, nil)
	conn, _, err := f.dial(t, overviewToken)
	if err != nil {
		t.Fatalf("a resolved principal holding no permission was refused the "+
			"socket: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	snapshot := next(t, conn)
	if snapshot["kind"] != string(stream.KindSnapshot) {
		t.Fatalf("first frame is %v, want the snapshot", snapshot["kind"])
	}
	data, _ := snapshot["data"].(map[string]any)
	if _, ok := data["agents"]; !ok {
		t.Errorf("the overview reader's snapshot has no roster: %v", data)
	}
	if _, ok := data["events"]; ok {
		t.Error("the overview reader's snapshot carries the audit feed, which " +
			"is an admin's")
	}
}

// A PRINCIPAL WHOSE STAGE MAY NOT ACT IS REFUSED THE SOCKET, before the
// upgrade and naming the stage.
//
// The socket states the authority table's first check itself rather than
// relying on the guard in front of it: a principal reaching this handler by
// another path must not open a stream because a layer above held the check.
// Refused before the upgrade, where a page's HTTP re-ask can read the status.
// The principal is placed on the request as the guard's middleware places one,
// since no credential the guard serves resolves to a stage that may not act.
//
// Mutation: drop the stage check, and the suspended person's request is
// upgraded (426 to a plain GET), not refused.
func TestAPrincipalWhoseStageMayNotActIsRefusedTheSocket(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.API.Auth.Tokens = []config.APIToken{{ID: "founder", Token: fixtureToken,
		Grants: []iam.Grant{iam.GrantAdmin}}}
	b.API.Auth.Admin = iam.AdminServe
	b.API.ExternalURL = fixtureOrigin
	handler := stream.Handler(auth.New(&b, fleettime.New(nil, nil)), auth.NewCSRF(&b),
		buildService(t, stream.Options{Fleet: fleettime.New(nil, nil)}), nil, nil)

	for _, stage := range []iam.Stage{iam.StageActive, iam.StageSuspended,
		iam.StageRetired} {
		p := iam.Principal{Login: "jo.park", Kind: iam.KindPerson, Seat: "analyst",
			Stage: stage, Grants: []iam.Grant{iam.GrantAdmin}}
		req := httptest.NewRequest(http.MethodGet, "/ws/stream", nil)
		req = req.WithContext(iam.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if stage.MayAct() {
			if rec.Code == http.StatusForbidden {
				t.Errorf("an %s person was refused the socket: %s", stage,
					rec.Body.String())
			}
			continue
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("a %s person's handshake answered %d, want 403 before the "+
				"upgrade", stage, rec.Code)
			continue
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("the refusal is not the engine's envelope: %v", err)
		}
		if body["reason"] != "stage" {
			t.Errorf("a %s person's refusal names reason %v, want the stage",
				stage, body["reason"])
		}
	}
}
