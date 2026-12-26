package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// directoryOfTwo is a data node holding an administrator with a session, and a
// colleague with a machine token and a password.
type directoryOfTwo struct {
	t    *testing.T
	node *Engine

	admin, lineage, proof      string
	colleague, token, password string
}

func newDirectoryOfTwo(t *testing.T) *directoryOfTwo {
	t.Helper()
	d := &directoryOfTwo{t: t, node: bootDirectoryNode(t, nil)}
	d.admin, d.proof = d.enrol("dana.founder", founderSeat, iam.GrantAdmin)
	d.colleague, d.password = d.enrol("priya.shah", colleagueSeat)
	d.signIn()
	secret, err := credential.NewTokenSecret()
	d.must("make a token", err)
	d.token = uuid.Must(uuid.NewV7()).String()
	// MINTED BY ITS OWNER, the one a person's token is made by.
	owner := iam.Principal{ID: uuid.MustParse(d.colleague), Kind: iam.KindPerson, Login: "priya.shah",
		Seat: colleagueSeat, Stage: iam.StageActive}
	_, err = d.node.IAMWriter().As(owner).MintToken(t.Context(), iamdomain.TokenMint{PersonID: d.colleague, ID: d.token,
		Verifier: credential.TokenVerifier(d.token, secret), Lifetime: credential.DefaultTokenLifetime,
		OpID: caseOp(), Reason: "a case"})
	d.must("mint the colleague's token", err)
	return d
}

// signIn opens the administrator a session, the one every later ask is made under.
func (d *directoryOfTwo) signIn() {
	d.t.Helper()
	d.lineage = uuid.Must(uuid.NewV7()).String()
	_, err := d.node.IAMWriter().OpenSession(d.t.Context(), iamdomain.SessionStart{Lineage: d.lineage, Person: d.admin,
		OpID: statelog.StepOpID(d.lineage, "session"), AbsoluteExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour),
		ProvedAt: d.node.FleetTime().Proved(), Proof: iamdomain.SessionProof{Password: d.proof}})
	d.must("open the administrator's session", err)
}

func caseOp() string { return statelog.NewOpID(time.Now(), "case") }

func (d *directoryOfTwo) must(what string, err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatalf("%s: %v", what, err)
	}
}

func (d *directoryOfTwo) enrol(login, seat string, grants ...iam.Grant) (person, password string) {
	d.t.Helper()
	person, password = uuid.Must(uuid.NewV7()).String(), uuid.NewString()
	_, err := d.node.IAMWriter().Create(d.t.Context(), iamdomain.Creation{PersonID: person, Kind: iam.KindPerson,
		Stage: iam.StageActive, Name: login, Email: login + "@example.com", Login: login, Seat: seat, Grants: grants,
		LinkExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour), OpID: caseOp(), Reason: "a case"})
	d.must("create "+login, err)
	d.hold(person, password, iamdomain.MethodPassword, iamdomain.FieldPassword)
	return person, password
}

func (d *directoryOfTwo) hold(person, id string, method iamdomain.CredentialMethod, field iamdomain.Field) {
	d.t.Helper()
	sealed, err := d.node.PersonSealer().SealCredential(person, id, field, "stored")
	d.must("seal a credential", err)
	_, err = d.node.IAMWriter().SetCredentials(d.t.Context(), iamdomain.CredentialSet{PersonID: person,
		OpID: caseOp(), Reason: "a case", Apply: func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
			return append(held, iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id, Method: method,
				Verifier: sealed}), nil
		}})
	d.must("give them a credential", err)
}

// may sets what the administrator is granted.
func (d *directoryOfTwo) may(grants ...iam.Grant) {
	d.t.Helper()
	_, err := d.node.IAMWriter().EditPerson(d.t.Context(), iamdomain.PersonEdit{PersonID: d.admin,
		Grants: iamdomain.GrantsEdit{Set: &grants}, OpID: caseOp(), Reason: "a case"})
	d.must("set the administrator's grants", err)
}

func (d *directoryOfTwo) changes() peopleChanges {
	return peopleChanges{writer: d.node.IAMWriter(), rows: d.node.IAM(), fleet: d.node.FleetTime()}
}

// asker is the administrator, admitted on the rows as they stand.
func (d *directoryOfTwo) asker() estate.ChangeAuthor {
	held := d.node.IAM().Through()
	return estate.ChangeAuthor{Credential: iam.SessionName(d.lineage), Admin: iam.AdminServe, StepUp: 15 * time.Minute,
		AsOf: iam.RowsAt{Position: uint64(held.At.Packed()), Log: held.KeyedTo}}
}

// about is a change about target, a credential of owner's where one is named.
func about(target, owner string) estate.PeopleChange {
	return estate.PeopleChange{Target: target, Owner: owner, Reason: "a case", OpID: caseOp()}
}

// takesAway is each change in an order one directory can take them in: what it
// is asked with, and what it answers an administrator, nil for a landed one.
func (d *directoryOfTwo) takesAway() []struct {
	name string
	make func(estate.ChangeAuthor) error
	want error
} {
	ctx, c := d.t.Context(), d.changes()
	nobody := uuid.Must(uuid.NewV7()).String()
	ends := func(end func(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error),
		target string) func(estate.ChangeAuthor) error {
		return func(by estate.ChangeAuthor) error { _, err := end(ctx, by, about(target, "")); return err }
	}
	revoke := func(id string) func(estate.ChangeAuthor) error {
		return func(by estate.ChangeAuthor) error {
			_, err := c.RevokeCredential(ctx, by, about(id, d.colleague))
			return err
		}
	}
	return []struct {
		name string
		make func(estate.ChangeAuthor) error
		want error
	}{
		{"sign one person out", ends(c.EndSessions, d.colleague), nil},
		{"revoke a machine token", revoke(d.token), nil},
		{"revoke a password", revoke(d.password), nil},
		{"remove a single sign-on link", ends(c.RemoveIssuerLink, d.colleague), iamdomain.ErrNotLinked},
		{"withdraw an invitation", ends(c.CancelInvitation, nobody), iamdomain.ErrNoInvitation},
		{"suspend", ends(c.Suspend, d.colleague), nil},
		{"remove", ends(c.Remove, d.colleague), nil},
		{"sign everybody out", ends(c.EndEveryone, ""), nil},
	}
}

// EVERY CHANGE IS JUDGED WHERE IT IS MADE, on those rows: the author's right taken
// away a moment before refuses each, as a refusal on NEWER rows for a caller
// admitted before it was, and as a plain one for a caller admitted since. With
// the right, each is made. Whoever's session is over is nobody there.
//
// Mutations: skip the judge of any one of them, and it lands without the right;
// judge none in the snapshot nor before; report every refusal as plain.
func TestEachChangeIsJudgedOnTheRowsItIsMadeOn(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	refused := func(name string, err error) *authz.Refused {
		t.Helper()
		var got *authz.Refused
		if !errors.As(err, &got) {
			t.Fatalf("%s = %v, want it refused by the authority table", name, err)
		}
		return got
	}
	for _, g := range d.takesAway() {
		before := d.asker()
		d.may()
		taken := d.node.IAM().Through()
		if got := refused(g.name, g.make(before)); !got.Newer || got.Over || got.Reason != authz.ReasonNoGrant ||
			iamdomain.ThroughOf(got.Rows) != taken {
			t.Errorf("%s, asked before the right went = %+v, want it refused on newer rows, through %v", g.name, got, taken)
		}
		if got := refused(g.name, g.make(d.asker())); got.Newer || got.Reason != authz.ReasonNoGrant {
			t.Errorf("%s, asked since = %+v, want it refused for good", g.name, got)
		}
		if now := d.node.IAM().Through(); now != taken {
			t.Errorf("%s wrote something for an author without the right: rows through %v, want %v", g.name, now, taken)
		}
		d.may(iam.GrantAdmin)
		if err := g.make(d.asker()); !errors.Is(err, g.want) {
			t.Errorf("%s = %v, want %v", g.name, err, g.want)
		}
	}
	// THE LAST OF THEM ENDED THE ADMINISTRATOR'S OWN SESSION.
	if got := refused("a caller signed out", d.takesAway()[0].make(d.asker())); !got.Over {
		t.Errorf("a caller signed out = %+v, want nobody", got)
	}
}

// WHAT THE ASKING NODE SAYS OF ITS CALLERS IS WHAT THEY ARE JUDGED UNDER: its
// step-up window and its admin posture, whatever this node's are. A second factor
// is revoked for nobody from there.
//
// Mutations: judge under this node's window; let a second factor through.
func TestAChangeIsJudgedUnderTheAskersSettings(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	app := uuid.NewString()
	d.hold(d.colleague, app, iamdomain.MethodTOTP, iamdomain.FieldTOTP)
	suspend := func(amend func(*estate.ChangeAuthor)) *authz.Refused {
		by := d.asker()
		amend(&by)
		_, err := d.changes().Suspend(t.Context(), by, about(d.colleague, ""))
		var got *authz.Refused
		if !errors.As(err, &got) {
			t.Fatalf("the suspension = %v, want it refused", err)
		}
		return got
	}
	if got := suspend(func(by *estate.ChangeAuthor) { by.StepUp = time.Nanosecond }); got.Reason != authz.ReasonStepUp {
		t.Errorf("past the asker's step-up window = %+v, want %s", got, authz.ReasonStepUp)
	}
	if got := suspend(func(by *estate.ChangeAuthor) { by.Admin = iam.AdminRefuse }); got.Reason != authz.ReasonNoGrant {
		t.Errorf("on a node that refuses admin = %+v, want %s", got, authz.ReasonNoGrant)
	}
	if _, err := d.changes().RevokeCredential(t.Context(), d.asker(), about(app, d.colleague)); !errors.Is(err, iamdomain.ErrOwnCopyNeeded) {
		t.Errorf("revoking a second factor = %v, want %v", err, iamdomain.ErrOwnCopyNeeded)
	}
}

// pages is the administrator's people pages on a node whose own copy is out of
// service, and whose router asks the directory's own node, or nobody.
func (d *directoryOfTwo) pages(alone bool, amend func(*iam.Principal)) PeopleWriter {
	d.t.Helper()
	served, through := &directoryCopy{}, servedByNobody
	if !alone {
		served.changeBy(d.changes())
		served.listBy(d.node.IAM())
		through = func(q estate.Asker) estate.Asker { return q }
	}
	e := statelessWithDirectoryOver(d.t, served, through)
	e.core.Store(d.node.core.Load())
	p := iam.Principal{ID: uuid.MustParse(d.admin), Kind: iam.KindPerson, Login: "dana.founder", Seat: founderSeat,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}, Via: iam.SessionName(d.lineage), AsOf: d.asker().AsOf}
	if amend != nil {
		amend(&p)
	}
	w := e.PeopleWriter(d.node.IAMWriter(), p, func(context.Context) auth.LineageSettings {
		return auth.LineageSettings{Admin: iam.AdminServe, StepUp: 15 * time.Minute, Token: config.APIToken{}}
	})
	w.out = func(context.Context) bool { return true }
	return w
}

// WHAT ANOTHER NODE TOOK AWAY IS GONE HERE AT ONCE, whatever this node's own rows
// go on saying: a removed person's session and token, the seat a login bound, one
// revoked token and nobody else's, everybody's sessions. Mutations: drop any one
// of the ends held here, or its correction of the session, the token or the
// binding.
func TestWhatIsTakenAwayElsewhereIsGoneHere(t *testing.T) {
	t.Parallel()
	token := routedToken()
	type seen struct{ session, named, token, binding bool }
	for name, tc := range map[string]struct {
		change func(context.Context, PeopleWriter) (statelog.Result, error)
		want   seen
	}{
		"suspended": {want: seen{}, change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
			return w.SetStage(ctx, callerPerson, iam.StageSuspended, "op-1", "a case")
		}},
		"removed": {want: seen{}, change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
			return w.Remove(ctx, callerPerson, "op-1", "a case")
		}},
		"signed out": {want: seen{binding: true}, change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
			return w.Revoke(ctx, callerPerson, "op-1", "a case")
		}},
		"everybody": {want: seen{binding: true}, change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
			return w.InvalidateAll(ctx, "op-1", "a case")
		}},
		"one token": {want: seen{session: true, named: true, binding: true},
			change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
				revoked, err := w.RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: callerPerson,
					CredentialID: routedTokenID, OpID: "op-1", Reason: "a case"})
				return revoked.Result, err
			}},
		"somebody else": {want: seen{session: true, named: true, token: true, binding: true},
			change: func(ctx context.Context, w PeopleWriter) (statelog.Result, error) {
				return w.Remove(ctx, uuid.NewString(), "op-1", "a case")
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.changeBy(made{endOutcome(statelog.OutcomeApplied)})
				served.listBy(listed{through: peopleThrough(50)})
				e := statelessWithDirectory(t, served)
				var moved []iamdomain.Moved
				e.SetOnIdentityMoved(func(m iamdomain.Moved) { moved = append(moved, m) })
				w := PeopleWriter{engine: e, caller: iam.Principal{Kind: iam.KindPerson, Via: iam.SessionName(callerLineage)},
					settings: func(context.Context) auth.LineageSettings { return auth.LineageSettings{Admin: iam.AdminServe} },
					rows:     listed{through: peopleThrough(40)},
					out:      func(context.Context) bool { return true }}
				if got, err := tc.change(t.Context(), w); err != nil || got.Outcome != statelog.OutcomeApplied {
					t.Fatalf("the change = %+v, %v, want it applied", got, err)
				}
				if len(moved) != 1 {
					t.Errorf("what is open here was told %d times, want once", len(moved))
				}
				over := e.endedThrough.before(nil, true)
				facts, standing, row := liveCaller(50), iamdomain.HeldSession{Owner: callerPerson}, token
				row.Owner.ID = callerPerson
				over.session(callerLineage, callerPerson, &facts)
				if err := over.standing(t.Context(), &ownRows{tokenDirectory: answering(liveCaller(50))}, callerLineage,
					&standing); err != nil {
					t.Fatal(err)
				}
				over.token(routedTokenID, &row)
				got := seen{
					session: session.Standing(openBearer, facts, nil).Row == session.RowValid,
					named:   !standing.Superseded,
					token: row.Owner.Stage.MayAct() && row.RevokedAt.IsZero() && row.Owner.Epoch <= row.Epoch &&
						row.FleetGeneration <= row.Generation,
					binding: over.binding(iamdomain.Sighting{ID: callerPerson}).ID != "",
				}
				if got != tc.want {
					t.Errorf("still served here: %+v, want %+v", got, tc.want)
				}
			})
		})
	}
}

// made is a data node that makes every change with one answer.
type made struct{ ended iamdomain.Ended }

func (m made) EndSessions(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return m.ended, nil
}

func (m made) EndEveryone(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result, Generation: 2}, nil
}

func (m made) Suspend(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return m.ended, nil
}

func (m made) Remove(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) RevokeCredential(context.Context, estate.ChangeAuthor, estate.PeopleChange) (
	iamdomain.CredentialRevoked, error) {
	return iamdomain.CredentialRevoked{Result: m.ended.Result}, nil
}

func (m made) RemoveIssuerLink(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) CancelInvitation(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

// lateChanger answers that its time ran out as it made a change. At once, since an
// answer given at its asker's own deadline may or may not be heard.
type lateChanger struct{ made }

func (lateChanger) Suspend(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{}, context.DeadlineExceeded
}

// A COPY OUT OF SERVICE CHANGES NOBODY ITSELF, though its own writer would take
// each: with no other node to ask, nothing is written and the answer says so, and
// so it does for what lets somebody in, or is asked through a credential no other
// node knows. The CONTROL is another node, which suspends.
//
// Mutations: fall back to the own writer; send a reactivation, or an assistant's.
func TestACopyOutOfServiceChangesNobodyItself(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	w := d.pages(true, nil)
	assistant := d.pages(true, func(p *iam.Principal) { p.Via = iam.AssistName(uuid.New()) })
	developer := d.pages(true, func(p *iam.Principal) {
		p.Via, p.Kind, p.Login = "", iam.KindMachine, auth.DevPrincipalLoginPrefix+"laptop"
	})
	before := d.node.IAM().Through()
	stage := func(w PeopleWriter, to iam.Stage) error {
		_, err := w.SetStage(t.Context(), d.colleague, to, caseOp(), "a case")
		return err
	}
	_, link := w.SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{PersonID: d.colleague, OpID: caseOp(),
		Issuer: "blind", Reason: "a case"})
	for name, tc := range map[string]struct{ got, want error }{
		"with nobody to ask":        {stage(w, iam.StageSuspended), statelog.ErrUnavailable},
		"a reactivation":            {stage(w, iam.StageActive), iamdomain.ErrOwnCopyNeeded},
		"a link":                    {link, iamdomain.ErrOwnCopyNeeded},
		"the assistant's":           {stage(assistant, iam.StageSuspended), iamdomain.ErrOwnCopyNeeded},
		"a development principal's": {stage(developer, iam.StageSuspended), iamdomain.ErrOwnCopyNeeded},
	} {
		if !errors.Is(tc.got, tc.want) {
			t.Errorf("%s = %v, want %v", name, tc.got, tc.want)
		}
	}
	if now := d.node.IAM().Through(); now != before {
		t.Errorf("the own rows moved to %v, want %v: something was written here", now, before)
	}
	through, op := d.pages(false, nil), caseOp()
	if result, err := untilAnswered(func() (statelog.Result, error) {
		return through.SetStage(t.Context(), d.colleague, iam.StageSuspended, op, "a case")
	}); err != nil || !durable(result) {
		t.Errorf("through a data node = %+v, %v, want them suspended", result, err)
	}
	if row, err := d.node.IAM().Person(t.Context(), d.colleague); err != nil || row.Stage != iam.StageSuspended {
		t.Errorf("the colleague is %q (%v), want suspended", row.Stage, err)
	}
}

// untilAnswered asks for one change again while nobody answered, as a person does:
// the node asked is a real one, on the machine's clock.
func untilAnswered(ask func() (statelog.Result, error)) (result statelog.Result, err error) {
	for range 10 {
		if result, err = ask(); err != nil || result.Outcome != statelog.OutcomeUnknown {
			return result, err
		}
	}
	return result, err
}

// A SIGN-OUT ASKED FOR AGAIN HOLDS HERE AS THE FIRST WOULD HAVE: its answer was
// lost, and once the other data nodes are gone too, this node's own rows let nobody
// back in on the token they still hold. Mutation: hold what the repeat's own decision
// read, and both are served.
func TestASignOutAskedForAgainHoldsHere(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	stood, err := d.node.IAM().MachineToken(t.Context(), d.token)
	d.must("read the token", err)
	for name, tc := range map[string]struct {
		lost  func(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error)
		again func(w PeopleWriter, op string) (statelog.Result, error)
	}{
		"one person's": {d.changes().EndSessions, func(w PeopleWriter, op string) (statelog.Result, error) {
			return w.Revoke(t.Context(), d.colleague, op, "a case")
		}},
		"everybody's": {d.changes().EndEveryone, func(w PeopleWriter, op string) (statelog.Result, error) {
			return w.InvalidateAll(t.Context(), op, "a case")
		}},
	} {
		in := about(d.colleague, "")
		if first, err := tc.lost(t.Context(), d.asker(), in); err != nil || !durable(first.Result) {
			t.Fatalf("%s = %+v, %v, want it to land", name, first, err)
		}
		d.signIn() // Everybody's end ended the session it was asked under.
		w := d.pages(false, nil)
		if result, err := untilAnswered(func() (statelog.Result, error) { return tc.again(w, in.OpID) }); err != nil ||
			!durable(result) || !result.Collapsed {
			t.Fatalf("%s asked for again = %+v, %v, want the one that landed", name, result, err)
		}
		row := stood
		w.engine.endedThrough.before(nil, true).token(d.token, &row)
		if row.Owner.Epoch <= row.Epoch && row.FleetGeneration <= row.Generation {
			t.Errorf("%s: the token is served on this node's own rows, at epoch %d and generation %d", name,
				row.Owner.Epoch, row.FleetGeneration)
		}
	}
}

// A CHANGE IS MADE ON ROWS HOLDING ALL THE CALLER SAW: this node's own rows, those
// they were admitted on and the people page they chose the person from. Mutation:
// drop any one of the three from the floor.
func TestAChangeIsMadeOnRowsHoldingWhatTheCallerSaw(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asOf := func(seq uint64) iam.RowsAt {
			at := peopleThrough(seq)
			return iam.RowsAt{Position: uint64(at.At.Packed()), Log: at.KeyedTo}
		}
		for name, tc := range map[string]struct {
			own, admitted, shown uint64
			made                 bool
		}{
			"rows holding all three":     {50, 50, 50, true},
			"short of this node's own":   {51, 40, 40, false},
			"short of the caller's":      {40, 51, 40, false},
			"short of the page they saw": {40, 40, 51, false},
		} {
			served := &directoryCopy{}
			served.changeBy(made{endOutcome(statelog.OutcomeApplied)})
			served.listBy(listed{through: peopleThrough(50)})
			e := statelessWithDirectory(t, served)
			e.peopleShown.saw(peopleThrough(tc.shown))
			w := PeopleWriter{engine: e, rows: listed{through: peopleThrough(tc.own)},
				caller:   iam.Principal{Kind: iam.KindPerson, Via: iam.SessionName(callerLineage), AsOf: asOf(tc.admitted)},
				settings: func(context.Context) auth.LineageSettings { return auth.LineageSettings{Admin: iam.AdminServe} },
				out:      func(context.Context) bool { return true }}
			_, err := w.CancelInvitation(t.Context(), uuid.NewString(), "op-1", "a case")
			if (err == nil) != tc.made || err != nil && !errors.Is(err, statelog.ErrUnavailable) {
				t.Errorf("%s: the change = %v, want it made = %v", name, err, tc.made)
			}
		}
	})
}

// A CHANGE NOBODY ANSWERED IS UNKNOWN, NEVER "NOT MADE", under the operation it
// was asked by, and holds nothing here: whether the one node asked said nothing,
// or that its time was up. Mutations: answer the router's fault; or the node's.
func TestAChangeNobodyAnsweredIsUnknown(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		node    estate.PeopleChanger
		through func(estate.Asker) estate.Asker
	}{
		"its answer never came": {made{endOutcome(statelog.OutcomeApplied)},
			func(estate.Asker) estate.Asker { return silentAsker{} }},
		"its time was up": {lateChanger{}, func(q estate.Asker) estate.Asker { return q }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { changeUnanswered(t, tc.node, tc.through) })
		})
	}
}

func changeUnanswered(t *testing.T, node estate.PeopleChanger, through func(estate.Asker) estate.Asker) {
	served := &directoryCopy{}
	served.changeBy(node)
	served.listBy(listed{through: peopleThrough(50)})
	e := statelessWithDirectoryOver(t, served, through)
	w := PeopleWriter{engine: e, caller: iam.Principal{Kind: iam.KindPerson, Via: iam.SessionName(callerLineage)},
		settings: func(context.Context) auth.LineageSettings { return auth.LineageSettings{Admin: iam.AdminServe} },
		rows:     listed{through: peopleThrough(40)},
		out:      func(context.Context) bool { return true }}
	got, err := w.SetStage(t.Context(), callerPerson, iam.StageSuspended, "op-1", "a case")
	if err != nil || got.Outcome != statelog.OutcomeUnknown || got.OpID != "op-1" {
		t.Errorf("the change = %+v, %v, want it unknown under op-1", got, err)
	}
	if len(e.endedThrough.held.people) != 0 {
		t.Errorf("held here as ended: %v, want nobody", e.endedThrough.held.people)
	}
}
