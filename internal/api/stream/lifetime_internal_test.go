package stream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/tokens"
)

// --- the harness --------------------------------------------------------- //

// answer is how a case decides a socket's credential, given the handshake
// request it is decided over.
type answer func(r *http.Request) (*http.Request, *auth.Refusal)

// resolvedAs answers p.
func resolvedAs(p iam.Principal) answer {
	return func(r *http.Request) (*http.Request, *auth.Refusal) {
		return r.WithContext(iam.WithPrincipal(r.Context(), p)), nil
	}
}

// switched answers before until flip is called, and after from then on.
type switched struct {
	mu      sync.Mutex
	flipped bool
	before  answer
	after   answer
}

func (s *switched) flip() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flipped = true
}

func (s *switched) answer(r *http.Request) (*http.Request, *auth.Refusal) {
	s.mu.Lock()
	flipped := s.flipped
	s.mu.Unlock()
	if flipped {
		return s.after(r)
	}
	return s.before(r)
}

// socketCase is one socket a case serves: who its handshake resolved, what it
// was opened with, when its credential ends and the clock that end is judged
// on (the wall clock, unmeasured, where zero), and how it is decided again, a
// published company by seat ([heldSeat] where nil).
type socketCase struct {
	principal iam.Principal
	opened    opened
	ends      time.Time
	clock     fleettime.Clock
	decide    answer
	seat      seatFunc
	query     Query

	// chat is the chat hub the socket joins, nil for none.
	chat *ChatHub
}

// served is one socket, through the same serveSocket the handler uses.
type served struct {
	conn *websocket.Conn

	// decisions counts every time the socket's credential was decided by
	// the guard (a read of the identity estate), once the decision has been
	// APPLIED: its principal set, or the ending the socket then closes with
	// decided. Counted as it began, a case that waited for its first decision
	// and then moved the answer could see that decision read the moved one.
	// Counted as it answered, before it was applied, a case that waited for
	// it and then asked a question could have the question asked as the
	// principal before it.
	decisions atomic.Int64

	// who is the principal the socket's questions are asked as, and
	// appliedAs what it was each time a decision was counted.
	who       *asking
	mu        sync.Mutex
	appliedAs []iam.Principal
}

// newDecidingService builds a service whose watches are decided through chart.
func newDecidingService(t *testing.T, chart authz.Chart) *Service {
	t.Helper()
	return newServiceWithSeats(t, chart, tokens.Seats{})
}

// newServiceWithSeats is [newDecidingService] over a chart holding seats — the
// agent seats whose trail an audience is decided against.
func newServiceWithSeats(t *testing.T, chart authz.Chart, seats tokens.Seats) *Service {
	t.Helper()
	svc, err := NewService(livestate.New(), Options{Fleet: fleettime.New(nil, nil),
		Health:    func() Health { return nodeHealth{Status: "ok"} },
		Posture:   func(Health) FramePosture { return FrameLive },
		Seats:     func() tokens.Seats { return seats },
		Roster:    func() []map[string]any { return nil },
		Org:       func() any { return map[string]any{} },
		Tools:     func() any { return nil },
		Schedules: func() any { return []any{} },
		Placement: func() (map[string]bool, error) { return map[string]bool{}, nil },
		Chart:     chart,
		Holders:   blindHolders{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Stop)
	return svc
}

// serve opens one socket on svc and reads its snapshot.
func serve(t *testing.T, svc *Service, c socketCase) *served {
	t.Helper()
	s := dial(t, svc, c)
	if got := s.read(t); got.Kind != KindSnapshot {
		t.Fatalf("first frame is %q, want the snapshot", got.Kind)
	}
	return s
}

// dial opens one socket on svc and reads nothing: for a case whose socket may
// be closed before its snapshot reaches the wire, which a decision taken as it
// starts listening can do — the snapshot is queued for the socket's writer and
// the close is written by the decision, and neither waits for the other.
func dial(t *testing.T, svc *Service, c socketCase) *served {
	t.Helper()
	if c.query == nil {
		c.query = func(context.Context, string, map[string]any) (any, error) {
			return nil, nil
		}
	}
	if c.seat == nil {
		c.seat = heldSeat
	}
	if c.clock.IsZero() {
		c.clock = fleettime.New(nil, nil)
	}
	s := &served{who: &asking{principal: c.principal}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		serveSocket(r.Context(), conn, svc, c.query, c.chat, credential{
			who:    s.who,
			opened: c.opened,
			ends:   fleettime.StoredDeadline(c.ends),
			clock:  c.clock,
			decide: func(ctx context.Context) (*http.Request, *auth.Refusal) {
				return c.decide(r.Clone(ctx))
			},
			seat: c.seat,
			applied: func() {
				s.mu.Lock()
				s.appliedAs = append(s.appliedAs, s.who.current())
				s.mu.Unlock()
				s.decisions.Add(1)
			},
		})
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	s.conn = conn
	return s
}

type frame struct {
	Kind Kind            `json:"kind"`
	Data json.RawMessage `json:"data"`
}

func (s *served) read(t *testing.T) frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, raw, err := s.conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var out frame
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func (s *served) write(t *testing.T, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if err := s.conn.Write(t.Context(), websocket.MessageText, raw); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// closedWith reads until the socket closes, and reports the close code.
// BOUNDED, so a socket nothing closed is a named failure in seconds rather
// than a suite that hangs until the binary's own timeout kills it.
func (s *served) closedWith(t *testing.T) websocket.StatusCode {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err := s.conn.Read(ctx); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}

// open proves the socket is still open: a ping answered with a pong, every
// push in between skipped.
func (s *served) open(t *testing.T) {
	t.Helper()
	s.write(t, map[string]any{"kind": "ping"})
	for {
		if got := s.read(t); got.Kind == KindPong {
			return
		}
	}
}

// settled waits until the socket's credential has been decided at least n
// times.
func (s *served) settled(t *testing.T, n int64) {
	t.Helper()
	waitUntil(t, func() bool { return s.decisions.Load() >= n },
		"the socket's credential was never decided")
}

func person(handle string) iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: handle, Kind: iam.KindPerson,
		Seat: handle, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}
}

// sessionOf is what a person's session socket was opened with.
func sessionOf(p iam.Principal) opened {
	return opened{lineage: uuid.NewString(), person: p.ID.String()}
}

// heldSeat is the guard's word on a seat the published company holds as a
// human seat: nothing to refuse.
func heldSeat(context.Context, iam.Principal) (*auth.Refusal, error) { return nil, nil }

// boundTo is a Tier A token bound to the seat handle, as the guard composes
// it: a credential whose seat its Tier A bindings resolve ([seatRuleOver]).
func boundTo(handle string) iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: iam.TokenLogin(handle), Kind: iam.KindPerson,
		Seat: handle, Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}}
}

// seatRuleOver is the guard's own seat rule ([auth.Guard.SeatRefusal]) over
// the published company book, whose seats a Tier A token's bindings read.
func seatRuleOver(book *seatBook) seatFunc {
	b := config.DefaultBootstrap()
	return auth.New(&b, fleettime.New(nil, nil)).BindSeats(auth.SeatBindings{Chart: book}).SeatRefusal
}

// A DECISION IS COUNTED ONCE IT HAS ANSWERED, not as it begins.
//
// [served.settled] is what a case waits on before it moves the answer the
// next decision reads, so a decision still asking when the count moved could
// read the moved answer instead of the one the case meant it to. That race
// failed TestADecisionThatMovesWhoASocketActsAsClosesIt in CI, once in many
// runs; held open here, it fails every time.
func TestADecisionIsCountedOnceItHasAnswered(t *testing.T) {
	t.Parallel()
	ana := person("ana")
	began, release := make(chan struct{}, 1), make(chan struct{})
	s := dial(t, newDecidingService(t, authz.NoChart{}), socketCase{
		principal: ana, opened: sessionOf(ana),
		decide: func(r *http.Request) (*http.Request, *auth.Refusal) {
			signal(began)
			<-release
			return resolvedAs(ana)(r)
		},
	})
	select {
	case <-began:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the socket's first decision never began")
	}
	if got := s.decisions.Load(); got != 0 {
		t.Errorf("a decision still asking was counted (%d): a case waiting on "+
			"it could move the answer that decision then reads", got)
	}
	close(release)
	s.settled(t, 1)
}

// A DECISION IS COUNTED ONCE IT IS APPLIED, not as it answers.
//
// The guard answering a decision and the socket acting on it are two steps,
// and the socket's questions run beside them: a case that waited for a
// decision counted as it answered, then asked a question, could have it asked
// as the principal before the decision. That is how
// TestAQuestionIsAskedAsTheLastDecisionResolved failed in CI with the
// handshake's zero step-up deadline. The decision is held open here: while it
// asks nothing is counted, and once it is counted the socket already asks as
// it, the question included. Counted as it answered, the count moves while
// the socket still asks as the handshake's principal, every time.
func TestADecisionIsCountedOnceItIsApplied(t *testing.T) {
	t.Parallel()
	ana := person("ana")
	refreshed := ana
	refreshed.ReauthAt = fleettime.New(nil, nil).LapseIn(time.Hour)
	began, release := make(chan struct{}, 1), make(chan struct{})
	seen := make(chan fleettime.Lapse, 1)
	s := dial(t, newDecidingService(t, authz.NoChart{}), socketCase{
		principal: ana, opened: sessionOf(ana),
		decide: func(r *http.Request) (*http.Request, *auth.Refusal) {
			signal(began)
			<-release
			return resolvedAs(refreshed)(r)
		},
		query: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			p, how := iam.From(ctx)
			if how != iam.Resolved {
				return nil, errors.New("the question was asked as nobody resolved")
			}
			seen <- p.ReauthAt
			return nil, nil
		},
	})
	select {
	case <-began:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the socket's first decision never began")
	}
	if got := s.decisions.Load(); got != 0 {
		t.Errorf("a decision still asking was counted (%d)", got)
	}
	close(release)
	s.settled(t, 1)
	s.mu.Lock()
	counted := slices.Clone(s.appliedAs)
	s.mu.Unlock()
	if len(counted) == 0 || !counted[0].ReauthAt.Equal(refreshed.ReauthAt) {
		t.Fatalf("the decision was counted while the socket asked as %+v, want the "+
			"decision's step-up deadline %v", counted, refreshed.ReauthAt.Shown())
	}
	if got := s.read(t); got.Kind != KindSnapshot {
		t.Fatalf("first frame is %q, want the snapshot", got.Kind)
	}
	s.write(t, map[string]any{"kind": "query", "id": 1, "what": "anything"})
	select {
	case got := <-seen:
		if !got.Equal(refreshed.ReauthAt) {
			t.Errorf("the question was asked with %v, want the decision's %v",
				got.Shown(), refreshed.ReauthAt.Shown())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query never ran")
	}
}

// --- what decides a socket ---------------------------------------------- //

// A MOVE REACHES THE SOCKETS IT NAMES, and not the ones it does not.
//
// Every identity batch that moves anybody's credential reaches every node's
// sockets, so the match is what stops one person's sign-out reading the
// directory for every tab in the company — and what makes the one tab it ended
// hear it. A Tier A token is named by the login of the directory row its seat
// binding is read from, `token:<id>`, because that row's id is one it never
// learns.
func TestAMoveReachesTheSocketsItNames(t *testing.T) {
	t.Parallel()
	session := opened{lineage: "lineage-a", person: "person-a", login: "ana.lee"}
	tierA := opened{person: "derived-id", login: "token:ci"}
	for _, c := range []struct {
		name   string
		opened opened
		moved  Moved
		want   bool
	}{
		{"its session ended", session, Moved{Sessions: []string{"lineage-a"}}, true},
		{"another session ended", session, Moved{Sessions: []string{"lineage-b"}}, false},
		{"its person moved", session, Moved{People: []string{"person-a"}}, true},
		{"somebody else moved", session, Moved{People: []string{"person-b"},
			Logins: []string{"ben.ode"}}, false},
		{"nothing moved", session, Moved{}, false},
		{"a machine token's owner moved", opened{person: "person-a"},
			Moved{People: []string{"person-a"}}, true},
		{"a Tier A token's row moved", tierA, Moved{People: []string{"machine"},
			Logins: []string{"token:ci"}}, true},
		{"another token's row moved", tierA, Moved{People: []string{"machine"},
			Logins: []string{"token:ops"}}, false},
		{"a Tier A token's session ended",
			opened{lineage: "lineage-a", login: "token:ci"},
			Moved{Sessions: []string{"lineage-a"}}, true},
	} {
		if got := c.opened.namedBy(c.moved); got != c.want {
			t.Errorf("%s: named %v, want %v", c.name, got, c.want)
		}
	}
}

// WHAT A SOCKET WAS OPENED WITH IS READ OFF THE HANDSHAKE'S RESOLUTION: a
// session by its lineage, its person and their login, a machine token by its
// owner, and a Tier A token by its own login.
func TestASocketIsOpenedWithWhatItsHandshakeResolved(t *testing.T) {
	t.Parallel()
	p := person("ana")
	lineage := uuid.NewString()
	p.Via = iam.SessionName(lineage)
	if got := openedWith(p); got.lineage != lineage ||
		got.person != p.ID.String() || got.login != "ana" {
		t.Errorf("a session socket was opened with %+v", got)
	}
	p.Via = iam.MachineTokenName(uuid.NewString())
	if got := openedWith(p); got.lineage != "" || got.person != p.ID.String() {
		t.Errorf("a machine token socket was opened with %+v", got)
	}

	b := config.DefaultBootstrap()
	b.API.Auth.Tokens = []config.APIToken{{ID: "ci", Token: "a-tier-a-token-long-enough",
		Grants: []iam.Grant{iam.GrantWorklet}}}
	b.API.Auth.Admin = iam.AdminServe
	r := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
	r.Header.Set("Authorization", "Bearer a-tier-a-token-long-enough")
	r, _ = auth.New(&b, fleettime.New(nil, nil)).Resolve(httptest.NewRecorder(), r)
	principal, how := iam.From(r.Context())
	if how != iam.Resolved {
		t.Fatalf("the Tier A token resolved %v", how)
	}
	if got := openedWith(principal); got.login != iam.TokenLogin("ci") {
		t.Errorf("a Tier A socket was opened with %+v, want its login %s", got,
			iam.TokenLogin("ci"))
	}
}

// AN OPEN SOCKET IS CLOSED BY WHAT ENDS ITS CREDENTIAL, each answer with the
// code that says what to do about it, and kept open until then.
//
// A handshake decision alone would leave a revoked session's socket pushing
// the company's state and answering its questions for as long as the tab
// stayed open — the one surface a browser keeps open is the one a revocation
// would not reach. The control is the socket answering a ping while its
// credential still resolves: whatever closes it is the decision the move
// caused.
func TestAnOpenSocketIsClosedByWhatEndsItsCredential(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		after answer
		code  websocket.StatusCode
	}{
		{"a session that ended closes 4401",
			func(r *http.Request) (*http.Request, *auth.Refusal) {
				return r.WithContext(iam.WithAnonymous(r.Context())), nil
			}, CloseUnauthenticated},
		{"a seat that is gone closes 4403",
			func(r *http.Request) (*http.Request, *auth.Refusal) {
				return r.WithContext(iam.WithPrincipal(r.Context(), person("ana"))),
					&auth.Refusal{Status: http.StatusForbidden,
						Code: httpjson.CodeSeatUnavailable, Detail: "ana"}
			}, CloseUnauthorized},
		{"a credential this node cannot decide closes 1013",
			func(r *http.Request) (*http.Request, *auth.Refusal) {
				return r.WithContext(iam.WithUnresolved(r.Context(),
					errors.New("the identity applier is behind"))), nil
			}, CloseUndecided},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ana := person("ana")
			decide := &switched{before: resolvedAs(ana), after: c.after}
			svc := newDecidingService(t, authz.NoChart{})
			s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
				decide: decide.answer})
			s.settled(t, 1)
			s.open(t)

			decide.flip()
			svc.CredentialsMoved(Moved{People: []string{ana.ID.String()}})
			if got := s.closedWith(t); got != c.code {
				t.Fatalf("the socket closed %d, want %d", got, c.code)
			}
		})
	}
}

// AN IDENTITY MOVE DECIDES THE SOCKETS IT NAMES AND NO OTHER, and nothing but
// a move decides an open socket.
//
// Three sockets on one node, all of whose credentials would now be refused:
// the move naming a Tier A token's login closes that socket, the move naming
// one session closes that one and leaves the person's colleague open — which
// is also the proof that no timer is deciding sockets behind the moves — and
// the move naming the colleague closes theirs.
func TestAnIdentityMoveReachesTheSocketsItNames(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	ended := func(r *http.Request) (*http.Request, *auth.Refusal) {
		return r.WithContext(iam.WithAnonymous(r.Context())), nil
	}
	ana, ben := person("ana"), person("ben")
	anaSession, benSession := sessionOf(ana), sessionOf(ben)
	anaDecide := &switched{before: resolvedAs(ana), after: ended}
	benDecide := &switched{before: resolvedAs(ben), after: ended}
	first := serve(t, svc, socketCase{principal: ana, opened: anaSession, decide: anaDecide.answer})
	second := serve(t, svc, socketCase{principal: ben, opened: benSession, decide: benDecide.answer})
	ci := person("ci")
	ciDecide := &switched{before: resolvedAs(ci), after: ended}
	tierA := serve(t, svc, socketCase{principal: ci,
		opened: opened{person: "derived", login: "token:ci"}, decide: ciDecide.answer})
	first.settled(t, 1)
	second.settled(t, 1)
	tierA.settled(t, 1)
	anaDecide.flip()
	benDecide.flip()
	ciDecide.flip()

	// THE ROW A TIER A TOKEN IS BOUND THROUGH, named by its login.
	svc.CredentialsMoved(Moved{People: []string{"machine"},
		Logins: []string{"token:ci"}})
	if got := tierA.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("the Tier A socket whose row moved closed %d, want %d", got,
			CloseUnauthenticated)
	}

	svc.CredentialsMoved(Moved{Sessions: []string{anaSession.lineage}})
	if got := first.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("the socket whose session ended closed %d, want %d", got,
			CloseUnauthenticated)
	}
	second.open(t)
	if got := second.decisions.Load(); got != 1 {
		t.Fatalf("moves naming somebody else decided this socket %d times, "+
			"want once — at its registration", got)
	}

	svc.CredentialsMoved(Moved{People: []string{ben.ID.String()}})
	if got := second.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("the socket whose person moved closed %d, want %d", got,
			CloseUnauthenticated)
	}
}

// A MOVE THAT NAMES NOBODY CLOSES EVERY SOCKET, AND READS NOTHING.
//
// The fleet-wide session generation, a record this node retained, a replaced
// estate and a node that stopped vouching for its identity rows each name
// nobody. Decided by a read, every socket on the node would put one identity
// read on the store's one reserved identity connection at once; closed 1013
// instead, each tab reconnects on its backoff and its handshake decides. The
// sockets here would all still be served — the proof that the close is the
// move's and not a decision's — and the guard is never asked again.
//
// Mutation: wake every socket on such a move instead of closing it, and both
// stay open after one more read each.
func TestAMoveNamingNobodyClosesEverySocketAndReadsNothing(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	ana, ben := person("ana"), person("ben")
	first := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
		decide: resolvedAs(ana)})
	second := serve(t, svc, socketCase{principal: ben,
		opened: opened{person: "derived", login: "token:ci"}, decide: resolvedAs(ben)})
	first.settled(t, 1)
	second.settled(t, 1)

	svc.CredentialsMoved(Moved{Everyone: true})
	for _, s := range []*served{first, second} {
		if got := s.closedWith(t); got != CloseUndecided {
			t.Fatalf("a socket a move naming nobody reached closed %d, want %d",
				got, CloseUndecided)
		}
		if got := s.decisions.Load(); got != 1 {
			t.Fatalf("a move naming nobody read the socket's credential (%d "+
				"decisions, want the one at its registration)", got)
		}
	}
}

// A RECHECK DECIDES EVERY SOCKET AGAIN AND CLOSES ONLY WHAT ITS DECISION ENDS:
// one still served stays open, one signed out closes as signed out, and one the
// guard cannot answer for closes undecided. It names nobody, so a socket whose
// credential no list could name is reached too.
//
// Mutation: drop Recheck from CredentialsMoved, and nothing is decided again.
func TestARecheckDecidesEverySocketAndClosesOnlyWhatItEnds(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	as := func(how func(context.Context) context.Context) answer {
		return func(r *http.Request) (*http.Request, *auth.Refusal) {
			return r.WithContext(how(r.Context())), nil
		}
	}
	unknown := func(ctx context.Context) context.Context { return iam.WithUnresolved(ctx, errors.New("no answer")) }
	live, over, lost := person("ana"), person("ben"), person("ci")
	overDecide := &switched{before: resolvedAs(over), after: as(iam.WithAnonymous)}
	lostDecide := &switched{before: resolvedAs(lost), after: as(unknown)}
	kept := serve(t, svc, socketCase{principal: live, opened: sessionOf(live), decide: resolvedAs(live)})
	ended := serve(t, svc, socketCase{principal: over, opened: sessionOf(over), decide: overDecide.answer})
	untold := serve(t, svc, socketCase{principal: lost,
		opened: opened{person: "derived", login: "token:ci"}, decide: lostDecide.answer})
	for _, s := range []*served{kept, ended, untold} {
		s.settled(t, 1)
	}
	overDecide.flip()
	lostDecide.flip()

	svc.CredentialsMoved(Moved{Recheck: true})
	if got := ended.closedWith(t); got != CloseUnauthenticated {
		t.Errorf("the signed-out socket closed %d, want %d", got, CloseUnauthenticated)
	}
	if got := untold.closedWith(t); got != CloseUndecided {
		t.Errorf("the socket nobody could answer for closed %d, want %d", got, CloseUndecided)
	}
	kept.settled(t, 2)
	kept.open(t)
}

// A RECORD THAT LANDED BEFORE THE SOCKET WAS LISTENING IS NOT MISSED.
//
// The handshake is decided before the socket registers to hear moves, so a
// sign-out committed in between — a second after the page loaded — is heard by
// nobody. The socket is therefore decided once as soon as it registers, when
// the rows already hold that record: here the credential is ended from the
// start and no move is ever sent.
func TestARecordBeforeTheSocketListenedIsNotMissed(t *testing.T) {
	t.Parallel()
	ana := person("ana")
	s := dial(t, newDecidingService(t, authz.NoChart{}), socketCase{
		principal: ana, opened: sessionOf(ana),
		decide: func(r *http.Request) (*http.Request, *auth.Refusal) {
			return r.WithContext(iam.WithAnonymous(r.Context())), nil
		},
	})
	if got := s.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("a socket whose session ended before it listened closed %d, "+
			"want %d", got, CloseUnauthenticated)
	}
}

// A SOCKET IS CLOSED AT ITS CREDENTIAL'S OWN END, which no record states.
//
// A session's absolute deadline and a machine token's expiry are instants
// nothing is written at, so no move will ever say they passed: the socket's
// own timer is the one thing that notices. The control is a second socket with
// the same answer and no end, which is still open afterwards.
func TestASocketIsClosedAtItsCredentialsOwnEnd(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	ana := person("ana")
	ends := time.Now().Add(300 * time.Millisecond)
	untilEnds := func(r *http.Request) (*http.Request, *auth.Refusal) {
		if time.Now().Before(ends) {
			return resolvedAs(ana)(r)
		}
		return r.WithContext(iam.WithAnonymous(r.Context())), nil
	}
	ending := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
		ends: ends, decide: untilEnds})
	lasting := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
		decide: untilEnds})

	if got := ending.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("a socket at its credential's end closed %d, want %d", got,
			CloseUnauthenticated)
	}
	lasting.open(t)
}

// A CREDENTIAL'S END IS MEASURED ON THE CLOCK THE GUARD JUDGED IT ON.
//
// The guard deciding the socket reads the clock the node was handed, and the
// timer read the wall clock of its own: on a node whose clock was not the wall
// clock — every suite with a fixed one — an end hours away by the guard's
// reading had passed months ago by the timer's, so the socket was decided
// once a second for as long as it stayed open, and a tab the case had not
// named closed between two of its steps now and then. The end here is an hour
// past the credential's clock and long past by the wall clock: nothing decides
// the socket again after it starts listening.
//
// Mutation: arm the timer with time.Until and it is decided again at once.
func TestACredentialsEndIsMeasuredOnTheClockItWasJudgedOn(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	svc := newDecidingService(t, authz.NoChart{})
	ana := person("ana")
	s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
		ends: fixed.Add(time.Hour), clock: fleettime.New(func() time.Time { return fixed }, nil),
		decide: resolvedAs(ana)})
	s.settled(t, 1)
	time.Sleep(1500 * time.Millisecond)
	if got := s.decisions.Load(); got != 1 {
		t.Fatalf("the socket was decided %d times, want only as it started "+
			"listening", got)
	}
	s.open(t)
}

// A SOCKET'S TIMER NEVER FIRES BEFORE THE FLEET IS SURELY PAST ITS END.
//
// Another node minted the credential, stamping its end at the fleet's latest.
// A node whose clock runs ahead by more than the whole lifetime, and whose
// measure says so, still waits until the end reads passed at the fleet's
// earliest, and no longer than the measure's width past it; once the fleet is
// surely past the end it waits nothing.
//
// Mutation: count the time left from the fleet's latest, or off the raw clock,
// and the timer fires while the guard still serves the credential.
func TestASocketsTimerNeverFiresBeforeTheFleetIsSurelyPastItsEnd(t *testing.T) {
	t.Parallel()
	const life, ahead, within = time.Hour, 2 * time.Hour, 2 * time.Second
	late := 2 * (within + within)
	start := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	at := func(fleet time.Time, skew time.Duration) fleettime.Clock {
		return fleettime.New(func() time.Time { return fleet.Add(skew) },
			func() (time.Duration, time.Duration, bool) { return skew, within, true })
	}
	ends := at(start, -3*time.Minute).DeadlineIn(life)
	cred := credential{ends: ends, clock: at(start, ahead)}
	left := cred.timeLeft()
	if !ends.Passed(at(start.Add(left), ahead)) {
		t.Errorf("a node %s ahead arms its timer for %s, and at that instant the "+
			"guard still serves a credential minted for %s", ahead, left, life)
	}
	if left > life+late {
		t.Errorf("the timer waits %s, more than %s past a %s lifetime", left, late, life)
	}
	cred.clock = at(start.Add(life+late), ahead)
	if left := cred.timeLeft(); left != 0 {
		t.Errorf("once the fleet is surely past the end the timer still waits %s", left)
	}
}

// AN END THE GUARD STILL SERVES IS DECIDED AGAIN, and the socket still closes.
//
// The timer runs on the monotonic clock and the guard compares the wall
// clock, so a wall clock stepped back fires the timer while the guard still
// serves the credential. No record is written at a deadline, so only the timer
// can decide that socket again: here the guard serves a while past the end the
// socket was told and then refuses, with no move or publish. The socket must
// close 4401, and must not have been decided in a loop meanwhile.
//
// Mutations: drop the re-arm and the socket stays open past the read's bound;
// re-arm with no floor and it is decided over and over against the same
// instant.
func TestAnEndTheGuardStillServesIsDecidedAgain(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	ana := person("ana")
	ends := time.Now().Add(200 * time.Millisecond)
	servesUntil := ends.Add(600 * time.Millisecond)
	s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana), ends: ends,
		decide: func(r *http.Request) (*http.Request, *auth.Refusal) {
			if time.Now().Before(servesUntil) {
				return resolvedAs(ana)(r)
			}
			return r.WithContext(iam.WithAnonymous(r.Context())), nil
		}})

	if got := s.closedWith(t); got != CloseUnauthenticated {
		t.Fatalf("a socket the guard served past its end, and then refused, "+
			"closed %d, want %d", got, CloseUnauthenticated)
	}
	// AS IT STARTED LISTENING, AT THE END, AND ONCE A RETRY LATER — not
	// a decision per scheduler tick in between.
	if got := s.decisions.Load(); got > 4 {
		t.Fatalf("the socket was decided %d times across a %s disagreement, "+
			"want at most 4", got, servesUntil.Sub(ends))
	}
}

// A PUBLISHED COMPANY DECIDES EACH SOCKET IN MEMORY, and reads no identity.
//
// The org a seat binding resolves through may have moved and nothing on the
// identity log says so. Every apply publishes a company, so deciding each
// socket by the guard would be an identity read per open tab: the guard's seat
// rule decides it over the company just published instead. A seat the socket
// saw held and no longer a human seat is the guard's `seat_unavailable`
// (4403); one it never saw held, or one this node cannot say, the handshake's
// (1013); a seat still held, the control, keeps it. The guard is never asked
// again. Mutations: close every seat that fails to match 4403, and the unseen
// seat is told access was withdrawn; keep a seat this node cannot say, and
// its socket stays open.
func TestAPublishedCompanyDecidesEachSocketInMemory(t *testing.T) {
	t.Parallel()
	held := map[string]string{"ana": session.SeatKindHuman}
	unreadable := errors.New("this node runs no company yet")
	for _, c := range []struct {
		name          string
		before, after map[string]string
		afterErr      error
		code          websocket.StatusCode
	}{
		{"still held, the control", held, held, nil, 0},
		{"removed", held, map[string]string{}, nil, CloseUnauthorized},
		{"turned over to an agent", held, map[string]string{"ana": "agent"}, nil, CloseUnauthorized},
		{"never seen published", map[string]string{}, map[string]string{}, nil, CloseUndecided},
		{"one this node cannot say", held, held, unreadable, CloseUndecided},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			book := &seatBook{seats: c.before}
			svc := newDecidingService(t, authz.NoChart{})
			ana := boundTo("ana")
			s := serve(t, svc, socketCase{principal: ana, opened: openedWith(ana),
				decide: resolvedAs(ana), seat: seatRuleOver(book)})
			s.settled(t, 1)
			book.set(c.after, c.afterErr)
			svc.CompanyPublished()
			if c.code == 0 {
				// ONCE BEFORE THE PUBLISH, as the socket started
				// listening — its decision kept the seat — and once for
				// it.
				waitUntil(t, func() bool { return book.asked() >= 2 },
					"the published company was never asked about the seat")
				s.open(t)
			} else if got := s.closedWith(t); got != c.code {
				t.Fatalf("the socket closed %d, want %d", got, c.code)
			}
			if got := s.decisions.Load(); got != 1 {
				t.Fatalf("a published company read the socket's credential (%d "+
					"decisions, want the one at its registration)", got)
			}
		})
	}
}

// A DECISION THAT KEEPS THE SEAT LEARNS NOTHING ABOUT IT.
//
// The published-company decision tells a seat removed (4403) from one not yet
// seen held (1013) by whether this socket saw it held. A guard decision that
// leaves the principal on the same seat cannot change that, so it reads
// nothing: learned again after every decision, it was read from whatever
// company was published as the decision ended, and one that had just dropped
// the seat left the socket believing it was never held, so the next publish
// closed it 1013 rather than 4403 `seat_unavailable`. (A decision that MOVES
// the seat closes the socket: TestADecisionThatMovesWhoASocketActsAsClosesIt.)
//
// Mutation: learn it after every decision, and the dropped seat closes 1013.
func TestADecisionThatKeepsTheSeatLearnsNothingAboutIt(t *testing.T) {
	t.Parallel()
	ana := boundTo("ana")
	book := &seatBook{seats: map[string]string{"ana": session.SeatKindHuman}}
	svc := newDecidingService(t, authz.NoChart{})
	s := serve(t, svc, socketCase{principal: ana, opened: openedWith(ana), seat: seatRuleOver(book),
		decide: func(r *http.Request) (*http.Request, *auth.Refusal) {
			book.set(map[string]string{}, nil)
			return resolvedAs(ana)(r)
		}})
	s.settled(t, 1)
	waitUntil(t, func() bool { return book.asked() >= 1 },
		"the handshake never learned whether the company holds the seat")
	svc.CompanyPublished()
	if got := s.closedWith(t); got != CloseUnauthorized {
		t.Fatalf("the socket closed %d, want %d", got, CloseUnauthorized)
	}
}

// seatBook is a published company's seats, each one's kind by its handle, as
// the guard's seat rule reads them ([session.Chart]): changeable while
// connections are open, unreadable while err is set, counting each read.
type seatBook struct {
	mu    sync.Mutex
	seats map[string]string
	err   error
	n     int
}

func (b *seatBook) Seat(_ context.Context, handle string) (session.Seat, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n++
	if b.err != nil {
		return session.Seat{}, false, b.err
	}
	kind, ok := b.seats[handle]
	return session.Seat{Handle: handle, Kind: kind}, ok, nil
}

func (b *seatBook) set(seats map[string]string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seats, b.err = seats, err
}

func (b *seatBook) asked() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

// A QUESTION IS ASKED AS THE LAST DECISION RESOLVED, from the decision on.
//
// The question is asked as whoever the LAST decision resolved, never as
// whoever opened the socket: a decision that keeps the actor — the same
// login, seat and grants — still moves what rides with them, here the
// step-up deadline. Mutation: drop the set and the question is asked with the
// handshake's.
func TestAQuestionIsAskedAsTheLastDecisionResolved(t *testing.T) {
	t.Parallel()
	ana := person("ana")
	refreshed := ana
	refreshed.ReauthAt = fleettime.New(nil, nil).LapseIn(time.Hour)
	decide := &switched{before: resolvedAs(ana), after: resolvedAs(refreshed)}
	seen := make(chan fleettime.Lapse, 4)
	svc := newDecidingService(t, authz.NoChart{})
	s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
		decide: decide.answer,
		query: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			p, how := iam.From(ctx)
			if how != iam.Resolved {
				return nil, errors.New("the question was asked as nobody resolved")
			}
			seen <- p.ReauthAt
			return nil, nil
		}})
	s.settled(t, 1)
	decide.flip()
	svc.CredentialsMoved(Moved{People: []string{ana.ID.String()}})
	s.settled(t, 2)
	s.write(t, map[string]any{"kind": "query", "id": 1, "what": "anything"})
	select {
	case got := <-seen:
		if !got.Equal(refreshed.ReauthAt) {
			t.Fatalf("the question was asked with %v, want the last decision's %v",
				got.Shown(), refreshed.ReauthAt.Shown())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the query never ran")
	}
}

// A DECISION THAT MOVES WHO A SOCKET ACTS AS CLOSES IT, 1013.
//
// A rename, a seat bound or unbound, a permission given or taken: kept open,
// the socket answered as the new principal while the tab still named the old
// one, because a tab asks who it is (the `viewer` question) only on a
// reconnect. Closed 1013, the reconnect's handshake decides the new principal.
// A permission TAKEN is this case, never a 4403: an open socket needs no
// permission (ADR-0033), so losing one changes what it carries, not whether
// it may be open. The CONTROL, the same actor, keeps the socket open.
//
// Mutation: carry on past a moved principal and every case but the control
// stays open; compare the login alone and the seat and permission cases do.
func TestADecisionThatMovesWhoASocketActsAsClosesIt(t *testing.T) {
	t.Parallel()
	ana := person("ana")
	for _, tc := range []struct {
		name  string
		after func(p iam.Principal) iam.Principal
	}{
		{"the same actor (the control)", func(p iam.Principal) iam.Principal {
			p.Grants = []iam.Grant{iam.GrantWorklet, iam.GrantWorklet}
			return p
		}},
		{"unbound from the seat", func(p iam.Principal) iam.Principal {
			p.Seat = ""
			return p
		}},
		{"bound to another seat", func(p iam.Principal) iam.Principal {
			p.Seat = "bo"
			return p
		}},
		{"renamed", func(p iam.Principal) iam.Principal {
			p.Login = "ana.ops"
			return p
		}},
		{"given a permission", func(p iam.Principal) iam.Principal {
			p.Grants = []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}
			return p
		}},
		{"its last permission taken", func(p iam.Principal) iam.Principal {
			p.Grants = []iam.Grant{}
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decide := &switched{before: resolvedAs(ana), after: resolvedAs(tc.after(ana))}
			svc := newDecidingService(t, authz.NoChart{})
			s := serve(t, svc, socketCase{principal: ana, opened: sessionOf(ana),
				decide: decide.answer})
			s.settled(t, 1)
			decide.flip()
			svc.CredentialsMoved(Moved{People: []string{ana.ID.String()}})
			s.settled(t, 2)
			if strings.HasPrefix(tc.name, "the same actor") {
				s.open(t)
				return
			}
			if got := s.closedWith(t); got != CloseUndecided {
				t.Fatalf("the socket closed %d, want %d", got, CloseUndecided)
			}
		})
	}
}

// A LEAD MOVED OFF A TEAM IS CLOSED TO RECONNECT, and so is one moved onto one.
//
// Whose trail an open socket reads is decided at its handshake from the chart
// ([Service.AudienceFor]) and kept while it is open, so a publish that moves
// the lead relation would leave a lead taken off a team still receiving its
// transcripts, and one put on a team never receiving them. The publish decides
// the audience again, in memory, and a socket whose audience changes closes
// 1013 for the reconnect to build the new one. The CONTROL, a publish leaving
// the relation as it was, keeps the socket open.
//
// Mutation: skip the audience check on a publish, and the moved lead's socket
// stays open; close on every publish, and the control does not.
func TestALeadMovedOffATeamIsClosedToReconnect(t *testing.T) {
	t.Parallel()
	seats := tokens.Seats{"agent-sarah": {Handle: "sarah-chen"}}
	for _, tc := range []struct {
		name          string
		before, after bool
		code          websocket.StatusCode
	}{
		{"still leading the team, the control", true, true, 0},
		{"moved off the team", true, false, CloseUndecided},
		{"moved onto the team", false, true, CloseUndecided},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chart := &mutableChart{}
			chart.set(tc.before, nil)
			svc := newServiceWithSeats(t, chart, seats)
			lead := person("platform-lead")
			if got := svc.AudienceFor(t.Context(), lead).Body("agent-sarah"); got != tc.before {
				t.Fatalf("before the publish the lead reads the seat's body = %v, "+
					"want %v — the case is not the one it names", got, tc.before)
			}
			s := serve(t, svc, socketCase{principal: lead, opened: sessionOf(lead),
				decide: resolvedAs(lead)})
			s.settled(t, 1)
			asked := chart.asked.Load()
			chart.set(tc.after, nil)
			svc.CompanyPublished()
			if tc.code == 0 {
				waitUntil(t, func() bool { return chart.asked.Load() > asked },
					"the published company was never decided against the chart")
				s.open(t)
				return
			}
			if got := s.closedWith(t); got != tc.code {
				t.Fatalf("the socket closed %d, want %d", got, tc.code)
			}
		})
	}
}
