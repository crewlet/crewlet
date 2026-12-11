package auth_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// openRig is a signed-in person whose session outlives its idle deadline, on a
// clock a case moves: the shape of a dashboard tab left open overnight.
type openRig struct {
	*signedIn
	clock    *time.Time
	absolute time.Time
}

func newOpenRig(t *testing.T) *openRig {
	t.Helper()
	s := newSignedIn(t)
	clock := s.at
	signer, err := session.New(session.Options{
		Material: sessionKeyring(),
		Clock:    fleettime.New(func() time.Time { return clock }, nil),
	})
	if err != nil {
		t.Fatalf("build a signer: %v", err)
	}
	// AN ABSOLUTE DEADLINE PAST THE IDLE ONE, so the idle deadline is the
	// one a tab open past it meets first.
	absolute := s.at.Add(config.DefaultIdleTimeout + 12*time.Hour)
	cookie, err := signer.Mint(session.Mint{
		Lineage: s.lineage, Person: sessionPerson, Epoch: 3, Generation: 1,
		StartPosition: sessionStart, SignedInAt: fleettime.StoredStarted(s.at), AbsoluteExpiresAt: fleettime.StoredDeadline(absolute),
	})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	s.signer, s.cookie = signer, cookie
	return &openRig{signedIn: s, clock: &clock, absolute: absolute}
}

// advance moves the rig's clock, the signer's and the arm's together.
func (o *openRig) advance(by time.Duration) {
	*o.clock = o.clock.Add(by)
	o.at = *o.clock
}

// handshake is the request a socket was opened with: this rig's cookie.
func (o *openRig) handshake() *http.Request {
	r := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
	o.withCookie(r)
	return r
}

// AN OPEN CONNECTION IS NOT ENDED BY ITS IDLE DEADLINE, and is by everything
// else that ends its session.
//
// A socket holds the bearer its handshake presented and can never be re-issued
// one, so its idle deadline is the handshake's plus the idle limit however busy
// the tab has been since. Decided on that, a dashboard left open past it would
// be closed by the first identity event anywhere in the company, while its
// person was at the screen. The control is the same cookie presented as a
// REQUEST at the same instant, which the idle deadline does end — so the
// served answer is the open connection's rule and not a bearer that was still
// live. And the rows still decide (a session a record ended), and so does the
// absolute deadline, which no re-issue moves.
func TestAnOpenConnectionIsNotEndedByItsIdleDeadline(t *testing.T) {
	t.Parallel()
	o := newOpenRig(t)
	g := o.guard()
	o.advance(config.DefaultIdleTimeout + time.Hour)

	if r, _ := g.Resolve(httptest.NewRecorder(), o.handshake()); func() bool {
		_, how := iam.From(r.Context())
		return how != iam.Anonymous
	}() {
		t.Fatal("the control: a request presenting a bearer past its idle " +
			"deadline was served, so the case below proves nothing")
	}
	r, refusal := g.ResolveOpen(o.handshake())
	principal, how := iam.From(r.Context())
	if how != iam.Resolved || refusal != nil || principal.Login != "sarah.chen" {
		t.Fatalf("an open connection past its idle deadline resolved %v %+v "+
			"(refusal %v), want its person: a tab left open is activity", how,
			principal, refusal)
	}
	if at, _, ok := auth.Lifetime(r.Context()); !ok || !at.Shown().Equal(o.absolute) {
		t.Errorf("its lifetime is %v (%v), want the absolute deadline %v", at, ok,
			o.absolute)
	}

	o.dir.identity.Session.Ended = true
	r, _ = g.ResolveOpen(o.handshake())
	if _, how := iam.From(r.Context()); how != iam.Anonymous {
		t.Errorf("an open connection whose session a record ended resolved %v, "+
			"want anonymous: the rows still decide", how)
	}

	o.dir.identity.Session.Ended = false
	o.advance(o.absolute.Sub(*o.clock))
	r, _ = g.ResolveOpen(o.handshake())
	if _, how := iam.From(r.Context()); how != iam.Anonymous {
		t.Errorf("an open connection at its absolute deadline resolved %v, "+
			"want anonymous: no re-issue moves that one", how)
	}
}

// A CREDENTIAL'S LIFETIME IS ITS OWN END, and a credential with none has none.
//
// A connection held past its handshake learns when its credential ends on its
// own from here, because no record is written at that instant: a session's
// absolute deadline, a machine token's expiry — and nothing for a Tier A
// token, which ends when the configuration stops naming it, where a lifetime
// read as the zero instant would close every break-glass socket at once.
func TestACredentialsLifetimeIsItsOwnEnd(t *testing.T) {
	t.Parallel()
	s := newSignedIn(t)
	g := s.guard()

	cookie := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
	s.withCookie(cookie)
	r, _ := g.Resolve(httptest.NewRecorder(), cookie)
	if at, _, ok := auth.Lifetime(r.Context()); !ok || !at.Shown().Equal(s.at.Add(8*time.Hour)) {
		t.Errorf("a session's lifetime is %v (%v), want its absolute deadline", at, ok)
	}

	tierA := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
	tierA.Header.Set("Authorization", "Bearer a-tier-a-token")
	r, _ = g.Resolve(httptest.NewRecorder(), tierA)
	if _, how := iam.From(r.Context()); how != iam.Resolved {
		t.Fatalf("the Tier A token did not resolve (%v), so its lifetime says nothing", how)
	}
	if at, _, ok := auth.Lifetime(r.Context()); ok {
		t.Errorf("a Tier A token has a lifetime of %v: it ends when the "+
			"configuration stops naming it, and no sooner", at)
	}

	m := newMachineRig(t)
	pat := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
	pat.Header.Set("Authorization", "Bearer "+m.presented.Value())
	r, _ = m.guard(nil).Resolve(httptest.NewRecorder(), pat)
	if at, _, ok := auth.Lifetime(r.Context()); !ok || !at.Equal(m.row.ExpiresAt) {
		t.Errorf("a machine token's lifetime is %v (%v), want its expiry %v", at, ok,
			m.row.ExpiresAt)
	}
}

// seatedArm is one arm that seats a credential, the organisation it alone
// reads, how a request presents its credential, and whether an assistant
// grant acts through that credential, a person's session alone.
type seatedArm struct {
	name     string
	chart    *fakeChart
	present  func(*http.Request)
	assisted bool
}

// written is the status and body a seat rule's answer is written as, an error
// answering as no refusal at all.
func written(r *auth.Refusal, err error) string {
	if err != nil || r == nil {
		return fmt.Sprintf("no refusal (%v)", err)
	}
	w := httptest.NewRecorder()
	r.Write(w)
	return fmt.Sprintf("%d %s", w.Code, w.Body)
}

// seatedArms is a guard over the three arms that seat a credential, each over
// an organisation of its own holding platform-lead: a signed-in person's
// session, a machine token whose owner holds the seat, and the `ops` Tier A
// token bound to it.
func seatedArms(t *testing.T) (*auth.Guard, []seatedArm) {
	t.Helper()
	person, machine := newSignedIn(t), newMachineRig(t)
	machine.row.Owner.Seat = sessionSeat
	binding, tierA := boundOps()
	b := config.DefaultBootstrap()
	b.API.Auth.Tokens = []config.APIToken{{ID: "ops", Token: opsToken, Grants: []iam.Grant{iam.GrantWorklet}}}
	b.API.Auth.Admin = iam.AdminServe
	b.API.ExternalURL = "http://127.0.0.1:8000"
	sessions, err := auth.NewSessions(auth.SessionsDeps{Signer: person.signer, Directory: person.dir,
		Applier: person.dir, Chart: person.chart, External: b.API.ExternalBase(),
		Now: func() time.Time { return person.at }})
	if err != nil {
		t.Fatalf("build the session arm: %v", err)
	}
	tokens, err := auth.NewTokens(auth.TokensDeps{Directory: machine, Chart: machine.chart,
		Now:   func() time.Time { return machine.at },
		Fleet: fleettime.New(func() time.Time { return machine.at }, nil)})
	if err != nil {
		t.Fatalf("build the token arm: %v", err)
	}
	bearer := func(value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+value) }
	}
	g := auth.New(&b).BindSeats(auth.SeatBindings{Directory: binding, Chart: tierA}).
		WithSessions(sessions).WithTokens(tokens)
	return g, []seatedArm{
		{"a signed-in person", person.chart, person.withCookie, true},
		{"a bound owner's machine token", machine.chart, bearer(machine.presented.Value()), false},
		{"a bound Tier A token", tierA, bearer(opsToken), false},
	}
}

// A SEAT DECIDED IN MEMORY IS REFUSED AS A REQUEST PRESENTING IT IS.
//
// A connection held open is decided on each published company by SeatRefusal,
// in memory, and ends with its answer, so that answer must be the guard's own
// to a request presenting the credential now. Each arm that seats a credential
// reads a chart of its own here, and only its chart moves: a seat held is
// nothing to refuse, one removed or turned over to an agent the twin's 403
// byte for byte, and one unreadable an error where the twin is 503. An
// assistant grant through the person's session is answered as the session is.
// Mutations: read every credential's seat in one arm's chart, refuse in words
// other than the guard's, answer an unreadable chart as a seat held, or seat
// an assistant grant in no arm, and a case is red.
func TestASeatDecidedInMemoryIsRefusedAsARequestPresentingItIs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		move   func(*fakeChart)
		status int
	}{
		{"removed", func(chart *fakeChart) { delete(chart.seats, sessionSeat) }, http.StatusForbidden},
		{"turned over to an agent", func(chart *fakeChart) {
			chart.seats[sessionSeat] = session.Seat{Handle: sessionSeat, Kind: "agent"}
		}, http.StatusForbidden},
		{"unreadable", func(chart *fakeChart) { chart.err = errors.New("this node runs no company yet") },
			http.StatusServiceUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g, arms := seatedArms(t)
			for _, arm := range arms {
				opening := httptest.NewRequest(http.MethodGet, "/agents", nil)
				arm.present(opening)
				resolved, refused := g.Resolve(httptest.NewRecorder(), opening)
				p, how := iam.From(resolved.Context())
				if how != iam.Resolved || refused != nil || p.Seat != sessionSeat {
					t.Fatalf("%s resolved %s at %q, refused %v; want resolved at its seat", arm.name, how,
						p.Seat, refused)
				}
				if got, err := g.SeatRefusal(t.Context(), p); got != nil || err != nil {
					t.Errorf("%s's seat, held, is answered %+v, %v; want nothing to refuse", arm.name, got, err)
				}
				c.move(arm.chart)
				got, err := g.SeatRefusal(t.Context(), p)
				if arm.assisted {
					grant := p
					grant.Via, grant.AssistScope = iam.AssistName(uuid.New()), iam.AssistScopeRead
					viaGrant, grantErr := g.SeatRefusal(t.Context(), grant)
					if written(viaGrant, grantErr) != written(got, err) || (grantErr == nil) != (err == nil) {
						t.Errorf("%s's assistant grant is answered %s, its session %s", arm.name,
							written(viaGrant, grantErr), written(got, err))
					}
				}
				fresh := httptest.NewRequest(http.MethodGet, "/agents", nil)
				arm.present(fresh)
				twin := httptest.NewRecorder()
				g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				})).ServeHTTP(twin, fresh)
				if twin.Code != c.status {
					t.Fatalf("%s: a request presenting it now is answered %d, want %d", arm.name, twin.Code,
						c.status)
				}
				if c.status == http.StatusServiceUnavailable {
					if got != nil || err == nil {
						t.Errorf("%s: an organisation this node cannot read is answered %+v, %v; want an error",
							arm.name, got, err)
					}
					continue
				}
				if err != nil || got == nil {
					t.Fatalf("%s: a seat gone is answered %+v, %v; want the guard's refusal", arm.name, got, err)
				}
				if rule, request := written(got, err), fmt.Sprintf("%d %s", twin.Code, twin.Body); rule != request {
					t.Errorf("%s: the seat rule refuses %s, a request presenting the credential %s", arm.name,
						rule, request)
				}
			}
		})
	}
}
