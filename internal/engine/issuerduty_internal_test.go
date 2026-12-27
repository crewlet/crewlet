package engine

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/issuercheck"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/oidc/oidctest"
	"github.com/crewlet/crewlet/internal/statelog"
)

const issuerDutyClient = "crewlet-dashboard"

// issuerDutyRig is a node whose two people signed in through an issuer.
type issuerDutyRig struct {
	*directoryOfTwo
	issuer *oidctest.Issuer
	rp     *oidc.RelyingParty
	duty   *issuercheck.Duty

	mu    sync.Mutex
	ended []*types.IAMSessionEnded
}

func newIssuerDutyRig(t *testing.T, offline bool) *issuerDutyRig {
	t.Helper()
	r := &issuerDutyRig{directoryOfTwo: newDirectoryOfTwo(t), issuer: oidctest.New(t)}
	r.issuer.Refresh(oidctest.Refreshing{})
	var err error
	r.rp, err = oidc.New(oidc.Settings{Issuer: r.issuer.URL, ClientID: issuerDutyClient,
		RedirectURL: "https://crewlet.example.com/auth/oidc/callback", Client: r.issuer.Client(),
		OfflineAccess: offline, Fleet: r.node.FleetTime()})
	r.must("build the relying party", err)
	r.duty, err = r.node.IssuerChecks(r.rp, func() time.Duration { return 4 * time.Hour }, offline)
	r.must("build the duty", err)
	r.node.backends.Queue.AddPublishListener(func(_ context.Context, _ string, ev *events.Event) {
		if row, ok := events.DataAs[*types.IAMSessionEnded](ev); ok {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.ended = append(r.ended, row)
		}
	})
	return r
}

// through opens person, holding the password proof, a session as the issuer's sign-in of
// account did `ago`, its refresh token kept where keep.
func (r *issuerDutyRig) through(person, proof, account string, ago time.Duration, keep bool) string {
	r.t.Helper()
	flight, err := oidc.NewFlight(time.Now())
	r.must("begin a flight", err)
	where, err := r.rp.AuthorizationURL(r.t.Context(), flight, oidc.PromptDefault)
	r.must("ask the issuer", err)
	back, err := r.issuer.Authorize(where, oidctest.Person{Key: account, Email: account + "@example.com"})
	r.must("sign in at the issuer", err)
	who, err := r.rp.Redeem(r.t.Context(), flight, back.Code)
	r.must("redeem the code", err)
	check := session.IssuerCheck{ID: uuid.NewString(),
		Since: fleettime.New(func() time.Time { return time.Now().Add(-ago) }, nil).Proved()}
	if keep {
		r.must("keep the refresh token",
			r.node.IssuerCheckFiles().File(r.t.Context(), uuid.MustParse(check.ID), who, check.Since))
	}
	lineage := uuid.Must(uuid.NewV7()).String()
	_, err = r.node.IAMWriter().OpenSession(r.t.Context(), iamdomain.SessionStart{Lineage: lineage, Person: person,
		OpID: statelog.StepOpID(lineage, "session"), AbsoluteExpiresAt: r.node.FleetTime().DeadlineIn(24 * time.Hour),
		ProvedAt: r.node.FleetTime().Proved(), Proof: iamdomain.SessionProof{Password: proof}, IssuerCheck: check})
	r.must("open the session", err)
	return lineage
}

func (r *issuerDutyRig) live(lineage string) bool {
	r.t.Helper()
	held, err := r.node.SessionStanding(r.t.Context(), lineage)
	r.must("read the session", err)
	return held.Live(r.node.FleetTime())
}

// AN ACCOUNT CLOSED AT THE ISSUER, WITH NO WORD OF IT SENT, SIGNS ITS HOLDER OUT HERE at
// the next hourly question, announced with its own reason, and nobody else: not a
// colleague the issuer still knows, nor the same person's session a password opened.
//
// Mutation: read the sessions off no check, end nothing on the issuer's word, or leave
// the end unannounced.
func TestAnAccountClosedAtTheIssuerIsSignedOutAtTheNextCheck(t *testing.T) {
	t.Parallel()
	r := newIssuerDutyRig(t, false)
	closed := r.through(r.admin, r.proof, "dana", 55*time.Minute, true)
	stands := r.through(r.colleague, r.password, "priya", 55*time.Minute, true)
	r.issuer.Close("dana")

	r.must("ask the issuer again", r.duty.Step(t.Context()))
	if r.live(closed) {
		t.Error("the session outlived its account at the issuer")
	}
	if !r.live(stands) {
		t.Error("a colleague the issuer still knows was signed out")
	}
	if !r.live(r.lineage) {
		t.Error("a session a password opened was ended by the issuer's word")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ended) != 1 || r.ended[0].Lineage != closed || r.ended[0].Person != r.admin ||
		r.ended[0].Reason != types.EndIssuerRecheck {
		t.Errorf("announced %+v, want the one session ended by the issuer's check", r.ended)
	}
}

// A SIGN-IN WITH NOTHING TO ASK WITH RAISES THE ALARM AT ONCE, on the node that asks,
// naming the setting that brings a refresh token, and ends once the hour and the
// company's grace are over.
//
// Mutation: leave the reading out of the node's report, or end it at once.
func TestASignInTheIssuerCantBeAskedAboutIsToldAndEndsAfterTheGrace(t *testing.T) {
	t.Parallel()
	r := newIssuerDutyRig(t, false)
	fresh := r.through(r.admin, r.proof, "dana", time.Minute, false)
	over := r.through(r.colleague, r.password, "priya", 5*time.Hour+time.Minute, false)

	var before statelog.Reading
	r.node.issuerReading(&before)
	if before.IssuerSignIns != 0 {
		t.Errorf("before the lease is held the node reads %d sign-ins, want none", before.IssuerSignIns)
	}
	r.must("ask the issuer again", r.duty.Step(t.Context()))
	if !r.live(fresh) || r.live(over) {
		t.Errorf("standing after the check: the fresh one %t, the one past the grace %t; want the fresh one alone",
			r.live(fresh), r.live(over))
	}
	var reading statelog.Reading
	r.node.issuerReading(&reading)
	if reading.IssuerSignIns != 2 || reading.IssuerUnasked != 2 || reading.IssuerOffline {
		t.Errorf("the node reads %d sign-ins, %d of them with nothing to ask with; want both counted",
			reading.IssuerSignIns, reading.IssuerUnasked)
	}
	if !slices.ContainsFunc(statelog.Evaluate(reading), func(a statelog.Alarm) bool {
		return a.Kind == statelog.KindIssuerUnconfirmed
	}) {
		t.Error("no alarm says the issuer can't be asked")
	}
}

// ONE NODE ASKS THE ISSUER, and only one that writes: it gives the lease back once it
// writes nothing, or the duty wants it no more.
//
// Mutation: claim it whatever the node's mode, or keep it once unfit or unwanted.
func TestTheLeaseOnAskingTheIssuerIsAWritingNodes(t *testing.T) {
	t.Parallel()
	ctx, backend := t.Context(), coordmemory.New()
	idle := dutyMember(t, backend, "a", statelog.ModeMaintenance)
	holder, peer := dutyMember(t, backend, "b", statelog.ModeNormal), dutyMember(t, backend, "c", statelog.ModeNormal)
	if held, err := idle.issuerCheckClaim()(ctx, true); err != nil || held {
		t.Errorf("a node in maintenance holds the lease %t (%v)", held, err)
	}
	claim := holder.issuerCheckClaim()
	if held, err := claim(ctx, true); err != nil || !held {
		t.Fatalf("a node in service holds the lease %t (%v), want it held", held, err)
	}
	if held, err := peer.issuerCheckClaim()(ctx, true); err != nil || held {
		t.Errorf("its peer holds the lease beside it: %t (%v)", held, err)
	}
	if held, err := claim(ctx, false); err != nil || held {
		t.Errorf("a holder that wants it no more holds it still: %t (%v)", held, err)
	}
	if lease, err := backend.Get(ctx, coord.WorkerResource(issuerCheckDutyName)); err != nil || lease != nil {
		t.Errorf("the lease it wants no more was not given back: %+v, %v", lease, err)
	}
	if held, err := claim(ctx, true); err != nil || !held {
		t.Fatalf("wanting it again it holds the lease %t (%v)", held, err)
	}
	holder.mode = statelog.ModeSeal
	if held, err := claim(ctx, true); err != nil || held {
		t.Errorf("a holder that writes nothing any more holds it still: %t (%v)", held, err)
	}
	if lease, err := backend.Get(ctx, coord.WorkerResource(issuerCheckDutyName)); err != nil || lease != nil {
		t.Errorf("the lease was not given back: %+v, %v", lease, err)
	}
}
