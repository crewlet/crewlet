package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE GUARD'S THIRD ARM: a machine token becomes its OWNER.
//
// What the rows mean is internal/iam/credential's table and is certified
// there; what the directory stores is internal/iamdomain's and is certified
// against a real broker there. These cases hold the GUARD to composing what
// the table said — whose principal, which grants, which seat — and to the
// three answers reaching the caller as 200, 401 and 503.

const tokenOwner = "018f3a9c-0000-7000-8000-00000000a11c"

// machineRig is one minted token, its row, and a chart that holds its owner's
// seat.
type machineRig struct {
	t         *testing.T
	presented credential.Token
	row       credential.TokenRow
	dirErr    error
	chart     *fakeChart
	admin     iam.AdminPosture
	at        time.Time

	// fleet is the arm's fleet time; zero is at, unmeasured.
	fleet fleettime.Clock

	// handed is the token the directory was last handed.
	mu     sync.Mutex
	handed credential.Token
}

func newMachineRig(t *testing.T) *machineRig {
	t.Helper()
	secret, err := credential.NewTokenSecret()
	if err != nil {
		t.Fatalf("mint a secret: %v", err)
	}
	at := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	presented := credential.Token{
		ID: "018f3a9c-0000-7000-8000-0000000000f1", Position: 40, Secret: secret,
	}
	return &machineRig{
		t: t, presented: presented, at: at,
		admin: iam.AdminServe,
		row: credential.TokenRow{
			Applied: 50, Found: true, IsToken: true,
			Verifier:  credential.TokenVerifier(presented.ID, secret),
			ExpiresAt: fleettime.StoredDeadline(at.Add(24 * time.Hour)),
			Grants:    []iam.Grant{iam.GrantWorklet, iam.GrantDoclet},
			Epoch:     2,
			Owner: credential.TokenOwner{
				Found: true, ID: tokenOwner, Kind: iam.KindPerson,
				Stage: iam.StageActive, Login: "sarah.chen",
				Grants: []iam.Grant{iam.GrantAdmin},
				Epoch:  2,
			},
		},
		chart: &fakeChart{seats: map[string]session.Seat{
			sessionSeat: {Handle: sessionSeat, Kind: "human", Unit: "platform"},
		}},
	}
}

func (m *machineRig) MachineToken(_ context.Context, presented credential.Token) (
	credential.TokenRow, error) {

	m.mu.Lock()
	m.handed = presented
	m.mu.Unlock()
	if m.dirErr != nil {
		return credential.TokenRow{}, m.dirErr
	}
	if presented.ID != m.presented.ID {
		return credential.TokenRow{Applied: m.row.Applied}, nil
	}
	return m.row, nil
}

// lastHanded is the token the directory was last handed.
func (m *machineRig) lastHanded() credential.Token {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handed
}

// guard builds a guard with the machine arm over this rig, reporting to tr.
func (m *machineRig) guard(tr *trail) *auth.Guard {
	m.t.Helper()
	b := config.DefaultBootstrap()
	b.API.Auth.Admin = m.admin
	fleet := m.fleet
	if fleet.IsZero() {
		fleet = fleettime.New(func() time.Time { return m.at }, nil)
	}
	arm, err := auth.NewTokens(auth.TokensDeps{
		Directory: m, Chart: m.chart,
		Fleet: fleet,
	})
	if err != nil {
		m.t.Fatalf("build the token arm: %v", err)
	}
	g := auth.New(&b, fleettime.New(nil, nil)).WithTokens(arm)
	if tr != nil {
		g = g.WithAudit(tr)
	}
	return g
}

// present runs one request presenting value as a bearer.
func present(t *testing.T, g *auth.Guard, method, path, value string) (
	answered, string) {

	t.Helper()
	out := answered{how: iam.Unknown}
	var token string
	handler := g.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out.principal, out.how = iam.From(r.Context())
		token, _ = auth.PresentedToken(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+value)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	result := rec.Result()
	defer result.Body.Close()
	out.status = result.StatusCode
	_ = json.NewDecoder(result.Body).Decode(&out.body)
	return out, token
}

// A TOKEN ACTS AS ITS OWNER, carrying what the mint conferred that the owner
// still holds, under this node's admin posture.
//
// The control for every case below. Three narrowings compose and each is
// load-bearing: the mint's own permissions (the owner's admin was never put on
// the token), the owner's CURRENT permissions (the knowledge base withdrawn
// since), and the node's posture (a node refusing admin clamps a token minted
// with it to the apps). And admin MAY be minted onto a token, which on a
// serving node carries it whole. Mutation: take row.Grants instead of the
// effective set and the knowledge base survives its withdrawal; drop the
// posture and admin survives a refusing node.
func TestATokenActsAsItsOwnerWithTheNarrowestOfThreeGrantSets(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	got, token := present(t, m.guard(nil), http.MethodGet, "/agents",
		m.presented.Value())
	if got.status != http.StatusOK || got.how != iam.Resolved {
		t.Fatalf("status %d resolution %v, want 200 resolved (body %v)",
			got.status, got.how, got.body)
	}
	p := got.principal
	if p.ID.String() != tokenOwner || p.Login != "sarah.chen" ||
		p.Kind != iam.KindPerson {
		t.Errorf("acts as %s %s %q, want the owner", p.Kind, p.ID, p.Login)
	}
	if !slices.Equal(p.Grants, []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}) {
		t.Errorf("grants %v, want exactly what the mint conferred", p.Grants)
	}
	if token != m.presented.ID {
		t.Errorf("the request carries token %q, want %q — the mint route "+
			"cannot refuse a token it cannot see", token, m.presented.ID)
	}
	// THE DIRECTORY IS HANDED THE TOKEN WHOLE, its secret included: on a node
	// holding no identity rows the secret is what a data node's narrowed
	// answer is checked against, so a guard that handed the id alone would
	// have every token refused there. Mutation: hand the directory
	// credential.Token{ID: presented.ID} and this fails.
	if handed := m.lastHanded(); handed.ID != m.presented.ID ||
		handed.Position != m.presented.Position || handed.Secret != m.presented.Secret {
		t.Errorf("the directory was handed id %q at %d (the presented secret: %v), "+
			"want the presented token whole", handed.ID, handed.Position,
			handed.Secret == m.presented.Secret)
	}

	// THE OWNER LOST the knowledge base, and the token with them.
	withdrawn := newMachineRig(t)
	withdrawn.row.Owner.Grants = []iam.Grant{iam.GrantWorklet}
	got, _ = present(t, withdrawn.guard(nil), http.MethodGet, "/agents",
		withdrawn.presented.Value())
	if !slices.Equal(got.principal.Grants, []iam.Grant{iam.GrantWorklet}) {
		t.Errorf("grants %v: a permission the owner no longer holds survived "+
			"on their token", got.principal.Grants)
	}

	// ADMIN MINTED ONTO A TOKEN is carried whole where the node serves it.
	minted := newMachineRig(t)
	minted.row.Grants = []iam.Grant{iam.GrantAdmin}
	got, _ = present(t, minted.guard(nil), http.MethodGet, "/agents",
		minted.presented.Value())
	if !slices.Equal(got.principal.Grants, iam.AllGrants) {
		t.Errorf("grants %v, want admin and every app it includes",
			got.principal.Grants)
	}

	// THE NODE'S POSTURE clamps a token exactly as it clamps everything,
	// and takes admin alone.
	clamped := newMachineRig(t)
	clamped.row.Grants = []iam.Grant{iam.GrantAdmin}
	clamped.admin = iam.AdminRefuse
	got, _ = present(t, clamped.guard(nil), http.MethodGet, "/agents",
		clamped.presented.Value())
	if !slices.Equal(got.principal.Grants, iam.Apps) {
		t.Errorf("grants %v on a node refusing admin, want every app and no "+
			"admin", got.principal.Grants)
	}
}

// A MACHINE TOKEN IS STEPPED UP BY CONSTRUCTION, SAYS IT IS A TOKEN, AND IS
// REFUSED EVERY GESTURE THAT NEEDS A PERSON PRESENT.
//
// A token is composed fresh for `step_up`, so the clock cannot keep it off
// person-present gestures; the credential beside it ([iam.Principal.Via]) does,
// refused on every row needing a person ([authz.Presence]). Walked with the
// principal THIS GUARD composed, asking about its own owner by id and login:
// a row needing a person admits it nowhere, one sparing the self arm only as
// its owner. internal/authz holds the table's half.
//
// Mutation: stamp a token as a session that proved nothing and it is stale;
// drop the credential and PresentedToken loses it.
func TestAMachineTokenIsSteppedUpAndSaysItIsAToken(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	m.row.Grants = iam.AllGrants
	m.row.Owner.Grants = iam.AllGrants
	got, _ := present(t, m.guard(nil), http.MethodGet, "/agents", m.presented.Value())
	if got.how != iam.Resolved {
		t.Fatalf("the token resolved %v (status %d)", got.how, got.status)
	}
	p := got.principal
	if !p.Proved(iam.RecencyStepUp, fleettime.New(func() time.Time { return m.at }, nil)) {
		t.Errorf("a machine token is stale for step_up: deadline %s at %s",
			p.ReauthAt.Shown(), m.at)
	}
	ctx := iam.WithPrincipal(t.Context(), p)
	if id, fromToken := auth.PresentedToken(ctx); !fromToken || id != m.presented.ID {
		t.Errorf("the token's principal reads as presenting %q (%v), want %q",
			id, fromToken, m.presented.ID)
	}
	walked := 0
	for _, a := range authz.Actions() {
		presence, _ := authz.PresenceOf(a)
		if presence == authz.PresenceOptional {
			continue
		}
		walked++
		for _, owner := range []string{p.ID.String(), p.Login} {
			d := authz.Decide(t.Context(), p, a, authz.Object{
				Kind: authz.KindPerson, Owner: owner, Author: owner,
			}, authz.NoChart{}, fleettime.New(func() time.Time { return m.at }, nil))
			spared := presence == authz.PresenceRequiredForOthers &&
				d.Reason == authz.ReasonSelf
			if d.Allowed && !spared {
				t.Errorf("%s (%q) about the token's own owner (%s) was "+
					"admitted through the token (%s)", a, presence, owner,
					d.Reason)
			}
		}
	}
	if walked == 0 {
		t.Fatal("no row needs a person present, so this walk certifies nothing")
	}
}

// A TOKEN THIS NODE KNOWS IS NO GOOD IS 401, COUNTED AS A FAILED BEARER.
//
// Every refusal answers the same way — the log says which fact decided, the
// caller learns only that this credential will not do. Mutation: answer a
// refusal as unknown and a pipeline retries a revoked token for ever.
func TestATokenThisNodeKnowsIsNoGoodIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*machineRig)
		value func(*machineRig) string
	}{
		{"a wrong secret", nil, func(m *machineRig) string {
			wrong := m.presented
			wrong.Secret = "00" + wrong.Secret[2:]
			if wrong.Secret == m.presented.Secret {
				wrong.Secret = "ff" + wrong.Secret[2:]
			}
			return wrong.Value()
		}},
		{"revoked", func(m *machineRig) { m.row.RevokedAt = m.at.Add(-time.Minute) }, nil},
		{"expired", func(m *machineRig) { m.row.ExpiresAt = fleettime.StoredDeadline(m.at.Add(-time.Second)) }, nil},
		{"an owner signed out everywhere since", func(m *machineRig) {
			m.row.Owner.Epoch = 3
		}, nil},
		{"an owner suspended", func(m *machineRig) {
			m.row.Owner.Stage = iam.StageSuspended
		}, nil},
		{"no such token on a node that covers its mint", func(m *machineRig) {
			m.row = credential.TokenRow{Applied: 50}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMachineRig(t)
			if tc.setup != nil {
				tc.setup(m)
			}
			value := m.presented.Value()
			if tc.value != nil {
				value = tc.value(m)
			}
			tr := newAuditTrail(t)
			got, _ := present(t, m.guard(tr), http.MethodGet, "/agents", value)
			if got.status != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401 (body %v)", got.status, got.body)
			}
			if got.how == iam.Resolved {
				t.Errorf("resolved as %v", got.principal)
			}
			if n := tr.failed(types.FailBearer); n != 1 {
				t.Errorf("counted %d bearer failures, want 1", n)
			}
		})
	}
}

// A TOKEN THIS NODE CANNOT CHECK IS 503, NEVER 401.
//
// A node that has not yet applied the mint the token names, one past the
// stall grace, or one that cannot read its directory at all: each is "this
// node cannot tell", and a 401 there would teach a pipeline that a credential
// is broken when the node is. Mutation: fold unknown into refused and every
// case answers 401.
func TestATokenThisNodeCannotCheckIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*machineRig)
	}{
		{"a node below the mint", func(m *machineRig) {
			m.row = credential.TokenRow{Applied: 39}
		}},
		{"a node past the stall grace", func(m *machineRig) {
			m.row.Lag = statelog.StallGrace + time.Second
		}},
		{"a directory that cannot be read", func(m *machineRig) {
			m.dirErr = errors.New("the replicated estate is not open")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMachineRig(t)
			tc.setup(m)
			tr := newAuditTrail(t)
			got, _ := present(t, m.guard(tr), http.MethodGet, "/agents",
				m.presented.Value())
			if got.status != http.StatusServiceUnavailable {
				t.Fatalf("status %d, want 503 (body %v)", got.status, got.body)
			}
			if got.body["error"] != string(httpjson.CodeIdentityUnavailable) {
				t.Errorf("code %v, want %q", got.body["error"],
					httpjson.CodeIdentityUnavailable)
			}
			if n := tr.failed(types.FailBearer); n != 0 {
				t.Errorf("counted %d failures for a token nobody refused", n)
			}
		})
	}
}

// A TOKEN WHOSE OWNER IS BOUND TO A SEAT ACTS AS THAT SEAT, through the table
// every other credential's binding goes through.
//
// A person's own token is them, and a person bound to a seat writes AS the
// seat — so the token does too, with the kind following the seat. Mutation:
// skip the binding and it acts as a bare person nobody seated.
func TestABoundOwnersTokenActsAsTheirSeat(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	m.row.Owner.Seat = sessionSeat
	m.chart.seats[sessionSeat] = session.Seat{
		Handle: sessionSeat, Kind: "human", Unit: "platform",
	}
	got, _ := present(t, m.guard(nil), http.MethodGet, "/agents",
		m.presented.Value())
	if got.status != http.StatusOK {
		t.Fatalf("status %d, want 200 (body %v)", got.status, got.body)
	}
	p := got.principal
	if p.Kind != iam.KindPerson || p.Seat != sessionSeat {
		t.Errorf("acts as %s %q, want a person at %q", p.Kind, p.Seat, sessionSeat)
	}
	if p.Position != "platform" {
		t.Errorf("position %q, want platform", p.Position)
	}

	// A SERVICE ACCOUNT bound to a seat is a machine acting as it, and the
	// kind follows the seat for Tier A's reason.
	svc := newMachineRig(t)
	svc.row.Owner.Kind, svc.row.Owner.Login = iam.KindMachine, "svc:deploy"
	svc.row.Owner.Seat = sessionSeat
	got, _ = present(t, svc.guard(nil), http.MethodGet, "/agents",
		svc.presented.Value())
	if got.principal.Kind != iam.KindPerson || got.principal.Seat != sessionSeat {
		t.Errorf("a bound service account acts as %s %q, want a person at %q",
			got.principal.Kind, got.principal.Seat, sessionSeat)
	}

	// AN UNBOUND SERVICE ACCOUNT is the machine it is.
	bare := newMachineRig(t)
	bare.row.Owner.Kind, bare.row.Owner.Login = iam.KindMachine, "svc:deploy"
	got, _ = present(t, bare.guard(nil), http.MethodGet, "/agents",
		bare.presented.Value())
	if got.principal.Kind != iam.KindMachine || got.principal.Seat != "" {
		t.Errorf("an unbound service account acts as %s %q, want the bare "+
			"machine", got.principal.Kind, got.principal.Seat)
	}
}

// A TOKEN'S PRINCIPAL SAYS WHICH ROWS ADMITTED IT, as a session's does.
// Mutation: drop AsOf from Guard.machinePrincipal.
func TestATokensPrincipalSaysWhichRowsAdmittedIt(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	m.row.AppliedOn = time.Unix(1000, 0).UTC()
	want := iam.RowsAt{Position: m.row.Applied, Log: m.row.AppliedOn}
	got, _ := present(t, m.guard(nil), http.MethodGet, "/agents", m.presented.Value())
	if got.principal.AsOf != want || want.Position == 0 {
		t.Errorf("the principal was admitted on %+v, want %+v", got.principal.AsOf, want)
	}
}

// A TOKEN'S WRITE SAYS IT WAS THE TOKEN.
//
// The arm composes a token as its OWNER — so without the credential riding
// the principal, every row a token wrote was recorded exactly as the owner's
// own, and a token minted on somebody's account filed, edited and closed
// their work with nothing saying a token was used. The author stays the owner
// (their seat, bound), and the operator is `pat:<id>` — through the one
// conversion every row-writer asks, which is also what a configuration
// revision and a stored secret record now, both halves apart. Mutation: drop
// Via from the arm and the operator is the owner's login.
func TestATokensWriteIsAttributedToTheToken(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		m := newMachineRig(t)
		want := iam.MachineTokenName(m.presented.ID)
		author := "sarah.chen"
		if bound {
			m.row.Owner.Seat = sessionSeat
			author = sessionSeat
		}
		got, _ := present(t, m.guard(nil), http.MethodPost, "/worklet/items",
			m.presented.Value())
		if got.how != iam.Resolved {
			t.Fatalf("bound=%v: resolution %v (status %d)", bound, got.how,
				got.status)
		}
		if got.principal.Via != want {
			t.Errorf("bound=%v: the principal acts through %q, want %q", bound,
				got.principal.Via, want)
		}
		actor := iam.ActorFor(got.principal)
		if actor.Name != author || actor.OperatorID != want {
			t.Errorf("bound=%v: a write is recorded as %q through %q, want %q "+
				"through %q", bound, actor.Name, actor.OperatorID, author, want)
		}
		ctx := iam.WithPrincipal(t.Context(), got.principal)
		if by := auth.AttributionOf(ctx); by != actor {
			t.Errorf("bound=%v: a revision or a secret records %+v, want the "+
				"author and the token apart, %+v", bound, by, actor)
		}
	}
	// THE CONTROL: a Tier A bearer is its own credential, and its login is
	// both the author and the credential a write records.
	b := config.Bootstrap{}
	b.API.Auth.Tokens = []config.APIToken{{ID: "ops", Token: "ops-token-value-long-enough-26",
		Grants: []iam.Grant{iam.GrantWorklet}}}
	got, _ := present(t, auth.New(&b, fleettime.New(nil, nil)), http.MethodGet, "/agents",
		"ops-token-value-long-enough-26")
	by := auth.AttributionOf(iam.WithPrincipal(t.Context(), got.principal))
	if got.how != iam.Resolved || got.principal.Via != "" ||
		by.Name != "token:ops" || by.OperatorID != "token:ops" {
		t.Errorf("a Tier A bearer resolved %v through %q, recorded as %q "+
			"through %q, want token:ops through token:ops", got.how,
			got.principal.Via, by.Name, by.OperatorID)
	}
}

// A TOKEN WHOSE SEAT IS GONE IS REFUSED NAMING IT, and one whose seat this
// node cannot resolve is 503 — the two answers every bound credential gets.
func TestABoundOwnersTokenIsHeldToTheirSeatsStanding(t *testing.T) {
	t.Parallel()
	gone := newMachineRig(t)
	gone.row.Owner.Seat = sessionSeat
	delete(gone.chart.seats, sessionSeat)
	got, _ := present(t, gone.guard(nil), http.MethodGet, "/agents",
		gone.presented.Value())
	if got.status != http.StatusForbidden ||
		got.body["error"] != string(httpjson.CodeSeatUnavailable) {
		t.Errorf("a removed seat answered %d %v, want 403 %s", got.status,
			got.body["error"], httpjson.CodeSeatUnavailable)
	}

	unreadable := newMachineRig(t)
	unreadable.row.Owner.Seat = sessionSeat
	unreadable.chart.err = errors.New("this node runs no company yet")
	got, _ = present(t, unreadable.guard(nil), http.MethodGet, "/agents",
		unreadable.presented.Value())
	if got.status != http.StatusServiceUnavailable {
		t.Errorf("an organisation this node cannot read answered %d, want 503",
			got.status)
	}
}

// A NODE WITH NO TOKEN ARM REFUSES A TOKEN-SHAPED BEARER like any other it
// does not hold: the shape chooses the arm and never admits anything.
func TestATokenIsOnlyAsGoodAsTheArmThatChecksIt(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	b := config.DefaultBootstrap()
	b.API.Auth.Admin = iam.AdminServe
	got, _ := present(t, auth.New(&b, fleettime.New(nil, nil)), http.MethodGet, "/agents",
		m.presented.Value())
	if got.status != http.StatusUnauthorized {
		t.Errorf("a node with no token arm answered %d, want 401", got.status)
	}
}

// THE ARM REFUSES TO BE BUILT HALF-WIRED, naming which half: a token's expiry
// judged on no fleet time would read a wall clock that may run ahead.
func TestTheTokenArmNeedsItsDirectoryChartAndFleetTime(t *testing.T) {
	t.Parallel()
	m := newMachineRig(t)
	fleet := fleettime.New(func() time.Time { return m.at }, nil)
	if _, err := auth.NewTokens(auth.TokensDeps{Chart: m.chart, Fleet: fleet}); err == nil {
		t.Error("built with no directory")
	}
	if _, err := auth.NewTokens(auth.TokensDeps{Directory: m, Fleet: fleet}); err == nil {
		t.Error("built with no chart")
	}
	if _, err := auth.NewTokens(auth.TokensDeps{Directory: m, Chart: m.chart}); err == nil {
		t.Error("built with no fleet time")
	}
}

// A TIER A TOKEN PROVES ITSELF ON THE CAPPED CLOCK: the guard stamps the
// proof a token presented here makes on the fleet's time held to
// [fleettime.WindowClockErr], so on a node two hours ahead measured to within a
// nanosecond more, the proof is the raw clock's and the step-up window runs
// whole from it; at the cap, from the fleet's earliest.
//
// Mutation: build the guard on the clock as handed, and this is red.
func TestATierATokensProofIsStampedOnTheCappedClock(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	const ahead, value = 2 * time.Hour, "ops-token-value-long-enough-26"
	b := config.Bootstrap{}
	b.API.Auth.Tokens = []config.APIToken{{ID: "ops", Token: value, Grants: []iam.Grant{iam.GrantWorklet}}}
	for _, tc := range []struct {
		within, proved time.Duration
	}{{fleettime.WindowClockErr, -fleettime.WindowClockErr}, {fleettime.WindowClockErr + time.Nanosecond, ahead}} {
		fleet := fleettime.New(func() time.Time { return at.Add(ahead) },
			func() (time.Duration, time.Duration, bool) { return ahead, tc.within, true })
		got, _ := present(t, auth.New(&b, fleet), http.MethodGet, "/agents", value)
		want := fleettime.New(func() time.Time { return at.Add(tc.proved) }, nil).Proved().
			Lapse(config.DefaultStepUp)
		if got.how != iam.Resolved || !got.principal.ReauthAt.Equal(want) {
			t.Errorf("on a measure within %s the token resolved %v with its proof good until %s, "+
				"want %s", tc.within, got.how, got.principal.ReauthAt.Shown(), want.Shown())
		}
	}
}

// A TOKEN'S LIFETIME IS CARRIED ON THE CAPPED CLOCK: the clock a request
// through a machine token carries to whatever ends with it (a live view's
// timer) counts a measure past [fleettime.WindowClockErr] as none, so on a node two
// hours ahead it reads the raw clock; at the cap, the fleet's latest.
//
// Mutation: build the arm on the clock as handed, and this is red.
func TestATokensLifetimeIsCarriedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	const ahead = 2 * time.Hour
	for _, tc := range []struct {
		within, reads time.Duration
	}{{fleettime.WindowClockErr, fleettime.WindowClockErr}, {fleettime.WindowClockErr + time.Nanosecond, ahead}} {
		m := newMachineRig(t)
		m.fleet = fleettime.New(func() time.Time { return m.at.Add(ahead) },
			func() (time.Duration, time.Duration, bool) { return ahead, tc.within, true })
		pat := httptest.NewRequest(http.MethodGet, auth.SocketPath, nil)
		pat.Header.Set("Authorization", "Bearer "+m.presented.Value())
		r, _ := m.guard(nil).Resolve(httptest.NewRecorder(), pat)
		_, clock, ok := auth.Lifetime(r.Context())
		if !ok {
			t.Fatalf("on a measure within %s the token carried no lifetime", tc.within)
		}
		if want := fleettime.StoredDeadline(m.at.Add(tc.reads)); !clock.DeadlineIn(0).Equal(want) {
			t.Errorf("on a measure within %s the carried clock stamps now as %s, want %s",
				tc.within, clock.DeadlineIn(0).Shown(), want.Shown())
		}
	}
}
