package engine

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// WHO A TURN IS ACTING FOR is the seat the chart holds — ONE composition, which
// the artifacts tools and the code tools both read: an agent seat as the seat
// principal, never admin, and a seat the chart does not hold is unknown rather
// than a guess.
func TestARequesterIsComposedFromTheRunningChart(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{
		{Name: "Analyst", DeclaredHandle: "analyst"},
		{Name: "Jane", DeclaredHandle: "jane", Kind: org.KindHuman},
	}}
	o.Normalize()
	e := &Engine{}
	e.epoch.current.Store(&Company{Org: o})
	r := turnRequesters{engine: e}

	p, err := r.Requester(t.Context(), "analyst")
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != iam.KindSeat || p.Seat != "analyst" || p.Can(iam.GrantAdmin) {
		t.Errorf("an agent requester composed as %+v", p)
	}
	if _, err := r.Requester(t.Context(), "nobody"); err == nil {
		t.Error("a seat the chart does not hold composed a principal")
	}
	// A PERSON'S SEAT needs the identity directory, and a node that reaches
	// none cannot say who holds it.
	if _, err := r.Requester(t.Context(), "jane"); err == nil {
		t.Error("a person's seat composed with no identity directory")
	}
}

// oneSeatDirectory is a data node's identity directory as a turn's requester
// asks it: ONE seat's holder and their grants, by its handle, from holders.
// Its whole-directory read counts its callers and answers nothing, because a
// requester that reads it reads every binding and every tombstone the company
// ever wrote.
type oneSeatDirectory struct {
	holders map[string]iamdomain.Requester
	err     error
	whole   *atomic.Int64
}

func (d oneSeatDirectory) PersonByLoginVouched(context.Context, string) (iamdomain.Sighting,
	iamdomain.Vouch, error) {
	return iamdomain.Sighting{}, iamdomain.Vouch{}, errors.New("not asked here")
}

func (d oneSeatDirectory) SignIn(context.Context, string, string) (iamdomain.SignIn, error) {
	return iamdomain.SignIn{}, errors.New("not asked here")
}

func (d oneSeatDirectory) SignInByIssuer(context.Context, string, uint64) (iamdomain.IssuerSignIn, error) {
	return iamdomain.IssuerSignIn{}, errors.New("not asked here")
}

func (d oneSeatDirectory) Through() iamdomain.Through { return iamdomain.Through{} }

func (d oneSeatDirectory) SessionStanding(context.Context, string, uint64) (iamdomain.HeldSession, error) {
	return iamdomain.HeldSession{}, errors.New("not asked here")
}

func (d oneSeatDirectory) Resolve(context.Context, string, string) (session.Identity, error) {
	return session.Identity{}, errors.New("not asked here")
}

func (d oneSeatDirectory) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return d.SeatHolders(ctx)
}

func (d oneSeatDirectory) SeatHolders(context.Context) ([]iamdomain.SeatHolder, error) {
	d.whole.Add(1)
	return nil, errors.New("the whole directory was read for one seat")
}

func (d oneSeatDirectory) Requester(_ context.Context, seat string) (iamdomain.Requester, bool, error) {
	if d.err != nil {
		return iamdomain.Requester{}, false, d.err
	}
	h, held := d.holders[seat]
	return h, held, nil
}

func (d oneSeatDirectory) MachineToken(context.Context, string) (credential.TokenRow, error) {
	return credential.TokenRow{}, errors.New("not asked here")
}

// A PERSON'S SEAT IS COMPOSED FROM THAT SEAT'S HOLDER ALONE, asked of the data
// node by its handle: the person at their stage, a removed holder as nobody
// acting, a seat the directory binds to nobody as the chart's. Never by
// reading the whole directory, a cost growing with everyone the company ever
// hired or removed. An unreadable directory is unknown, never a seat nobody
// holds.
func TestAPersonRequesterIsComposedFromThatSeatsHolderAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &org.Organization{Name: "Acme", Roles: []*org.Role{
			{Name: "Jane", DeclaredHandle: "jane", Kind: org.KindHuman},
			{Name: "Priya", DeclaredHandle: "priya", Kind: org.KindHuman},
			{Name: "Omar", DeclaredHandle: "omar", Kind: org.KindHuman},
			{Name: "Lena", DeclaredHandle: "lena", Kind: org.KindHuman},
		}}
		o.Normalize()
		jane := uuid.Must(uuid.NewV7())
		priya := uuid.Must(uuid.NewV7())
		whole := &atomic.Int64{}
		served := &directoryCopy{}
		served.set(oneSeatDirectory{whole: whole, holders: map[string]iamdomain.Requester{
			"jane":  {SeatHolder: iamdomain.SeatHolder{Seat: "jane", Person: jane.String(), Stage: iam.StageActive}},
			"priya": {SeatHolder: iamdomain.SeatHolder{Seat: "priya", Person: priya.String(), Stage: iam.StageSuspended}},
			"omar":  {SeatHolder: iamdomain.SeatHolder{Seat: "omar", Person: uuid.NewString(), Removed: true}},
		}})
		e := statelessWithDirectory(t, served)
		e.epoch.current.Store(&Company{Org: o})
		r := turnRequesters{engine: e}

		for _, tc := range []struct {
			seat  string
			id    uuid.UUID
			stage iam.Stage
		}{
			{"jane", jane, iam.StageActive},
			{"priya", priya, iam.StageSuspended},
			{"omar", uuid.Nil, iam.StageRetired},
			{"lena", uuid.Nil, iam.StageActive},
		} {
			p, err := r.Requester(t.Context(), tc.seat)
			if err != nil {
				t.Errorf("seat %s: %v", tc.seat, err)
				continue
			}
			if p.Kind != iam.KindPerson || p.Seat != tc.seat || p.ID != tc.id ||
				p.Stage != tc.stage || p.Can(iam.GrantAdmin) {
				t.Errorf("seat %s composed as %+v, want the person %s at %s", tc.seat, p,
					tc.id, tc.stage)
			}
		}
		if n := whole.Load(); n != 0 {
			t.Errorf("composing four requesters read the whole directory %d times", n)
		}

		served.set(oneSeatDirectory{whole: whole, err: store.ErrNoEstate})
		if p, err := r.Requester(t.Context(), "jane"); !errors.Is(err, store.ErrNoEstate) {
			t.Errorf("an unreadable directory composed (%+v, %v), want its error", p, err)
		}
	})
}

// janeAt is a directory whose rows, current through at, hold Jane on her seat at
// stage with Doclet's permission.
func janeAt(at uint64, stage iam.Stage) tokenDirectory {
	return rowsAt(at, tokenDirectory{holder: &iamdomain.Requester{Grants: []iam.Grant{iam.GrantDoclet},
		SeatHolder: iamdomain.SeatHolder{Seat: "jane", Person: callerPerson, Stage: stage}}})
}

// THE PERSON A TURN IS WORKED FOR IS NEVER READ FROM ROWS BEHIND THIS NODE'S OWN:
// while its copy is out of service another node's answer them, and one behind
// where the copy had got to is passed over, so somebody this node knew as
// suspended is not active again. With nobody else to ask, that is unknown.
//
// Mutation: ask with no position in callerRows.requester, and the node behind
// answers.
func TestATurnsPersonIsNeverReadBehindTheOwnCopy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		e := engineWhoseCopyIsOut(t, served, 40)
		o := &org.Organization{Name: "Acme", Roles: []*org.Role{
			{Name: "Jane", DeclaredHandle: "jane", Kind: org.KindHuman}}}
		o.Normalize()
		e.epoch.current.Store(&Company{Org: o})
		r := turnRequesters{engine: e}

		served.set(janeAt(50, iam.StageActive))
		if p, err := r.Requester(t.Context(), "jane"); err != nil || !slices.Equal(p.Grants, []iam.Grant{iam.GrantDoclet}) {
			t.Errorf("a node holding as much = (%+v, %v), want Jane using Doclet", p, err)
		}
		served.set(janeAt(39, iam.StageActive))
		if p, err := r.Requester(t.Context(), "jane"); err == nil {
			t.Errorf("a node behind this one's rows was gone by: %+v", p)
		}
	})
}

// WITH NO OTHER NODE ANSWERING, THE COPY THAT IS OUT SAYS WHO HOLDS A SEAT, as it
// says whose a session is: held to its own vouch and to who was taken away
// through another node, and a seat it holds nobody on is unknown, never one the
// chart alone speaks for.
//
// Mutations, each in callerRows.requester: drop the vouch, and rows too far
// behind place Jane; leave the ends held here out, and she acts again; answer
// the absent row, and her seat is nobody's.
func TestACopyOutOfServiceSaysWhoHoldsASeatWhenNobodyElseDoes(t *testing.T) {
	t.Parallel()
	lagging := janeAt(40, iam.StageActive)
	lagging.vouch.Lag = statelog.StallGrace + time.Second
	for name, tc := range map[string]struct {
		own     tokenDirectory
		gone    string
		want    iam.Stage
		unknown bool
	}{
		"held here":                     {own: janeAt(40, iam.StageActive), want: iam.StageActive},
		"suspended here":                {own: janeAt(40, iam.StageSuspended), want: iam.StageSuspended},
		"taken away elsewhere":          {own: janeAt(40, iam.StageActive), gone: callerPerson, want: iam.StageSuspended},
		"somebody else taken away":      {own: janeAt(40, iam.StageActive), gone: callerLineage, want: iam.StageActive},
		"too far behind":                {own: lagging, unknown: true},
		"nobody on the seat, says this": {own: rowsAt(40, tokenDirectory{}), unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				router := statelessWithDirectory(t, &directoryCopy{}).router
				rows := callerRows{own: &ownRows{tokenDirectory: tc.own}, peers: router, over: &endedThrough{}}
				if tc.gone != "" {
					at := tc.own.through.At
					at.Seq = 41
					rows.over.gone(tc.gone, 3, iamdomain.Through{At: at})
				}
				got, held, err := rows.requester(t.Context(), router, "jane")
				if (err != nil) != tc.unknown || held == tc.unknown || got.Stage != tc.want {
					t.Fatalf("seat jane = (%+v, %v, %v), want stage %q, unknown = %v", got, held, err, tc.want, tc.unknown)
				}
				if tc.gone == callerPerson && got.Grants != nil {
					t.Errorf("somebody taken away still holds %v", got.Grants)
				}
			})
		})
	}
}

// WHILE THE COPY IS IN SERVICE THE ROUTER IS STILL ASKED, which reads this copy
// where it can vouch and moves on where it can't: rows catching up after a start
// leave the person to a node that is current. Mutation: read this node's own rows
// in callerRows.requester whenever they are in service.
func TestARequesterIsAskedOfANodeThatIsCurrent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		served.set(janeAt(50, iam.StageSuspended))
		router := statelessWithDirectory(t, served).router
		behind := janeAt(40, iam.StageActive)
		behind.vouch.Lag = statelog.StallGrace + time.Second
		rows := callerRows{own: &ownRows{tokenDirectory: behind}}
		got, held, err := rows.requester(t.Context(), router, "jane")
		if err != nil || !held || got.Stage != iam.StageSuspended {
			t.Errorf("seat jane = (%+v, %v, %v), want the current node's word", got, held, err)
		}
	})
}

// A PERSON REQUESTER USES THE APPS THEIR GRANTS NAME, AND NO MORE (ADR-0109):
// every app admin includes where they hold admin, never admin itself nor a
// name this build does not know; none at a stage that may not act, for a
// removed holder, or on a seat the directory binds to nobody. An agent seat
// uses every app.
//
// Mutation: give every person every app, and the worklet-only person reads as
// using Doclet.
func TestTheRequesterCarriesTheirApps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		o := &org.Organization{Name: "Acme", Roles: []*org.Role{
			{Name: "Analyst", DeclaredHandle: "analyst"},
			{Name: "Jane", DeclaredHandle: "jane", Kind: org.KindHuman},
			{Name: "Priya", DeclaredHandle: "priya", Kind: org.KindHuman},
			{Name: "Omar", DeclaredHandle: "omar", Kind: org.KindHuman},
			{Name: "Noor", DeclaredHandle: "noor", Kind: org.KindHuman},
			{Name: "Lena", DeclaredHandle: "lena", Kind: org.KindHuman},
		}}
		o.Normalize()
		served := &directoryCopy{}
		served.set(oneSeatDirectory{whole: &atomic.Int64{}, holders: map[string]iamdomain.Requester{
			"jane": {SeatHolder: iamdomain.SeatHolder{Seat: "jane", Person: uuid.NewString(), Stage: iam.StageActive},
				Grants: []iam.Grant{iam.GrantWorklet, "a-later-build's-app"}},
			"priya": {SeatHolder: iamdomain.SeatHolder{Seat: "priya", Person: uuid.NewString(), Stage: iam.StageActive},
				Grants: []iam.Grant{iam.GrantAdmin}},
			"omar": {SeatHolder: iamdomain.SeatHolder{Seat: "omar", Person: uuid.NewString(), Stage: iam.StageSuspended},
				Grants: []iam.Grant{iam.GrantWorklet}},
			"noor": {SeatHolder: iamdomain.SeatHolder{Seat: "noor", Person: uuid.NewString(), Removed: true}},
		}})
		e := statelessWithDirectory(t, served)
		e.epoch.current.Store(&Company{Org: o})
		r := turnRequesters{engine: e}

		for _, tc := range []struct {
			seat string
			uses []iam.Grant
		}{
			{"analyst", iam.Apps},
			{"jane", []iam.Grant{iam.GrantWorklet}},
			{"priya", iam.Apps},
			{"omar", nil},
			{"noor", nil},
			{"lena", nil},
		} {
			p, err := r.Requester(t.Context(), tc.seat)
			if err != nil {
				t.Errorf("seat %s: %v", tc.seat, err)
				continue
			}
			for _, app := range iam.Apps {
				if got, want := p.Can(app), slices.Contains(tc.uses, app); got != want {
					t.Errorf("seat %s's requester uses %s: %v, want %v (grants %v)", tc.seat, app, got, want,
						p.Grants)
				}
			}
			if p.Can(iam.GrantAdmin) || slices.Contains(p.Grants, iam.GrantAdmin) {
				t.Errorf("seat %s's requester carries admin: %v", tc.seat, p.Grants)
			}
			if slices.ContainsFunc(p.Grants, func(g iam.Grant) bool { return !g.Valid() }) {
				t.Errorf("seat %s's requester carries a grant this build does not know: %v", tc.seat, p.Grants)
			}
		}
	})
}
