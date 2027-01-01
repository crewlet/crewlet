package engine

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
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
	d.mintToken()
	return d
}

// mintToken has the colleague mint a machine token of theirs, d.token from here on.
func (d *directoryOfTwo) mintToken() string {
	d.t.Helper()
	secret, err := credential.NewTokenSecret()
	d.must("make a token", err)
	d.token = uuid.Must(uuid.NewV7()).String()
	// MINTED BY ITS OWNER, the one a person's token is made by.
	owner := iam.Principal{ID: uuid.MustParse(d.colleague), Kind: iam.KindPerson, Login: "priya.shah",
		Seat: colleagueSeat, Stage: iam.StageActive}
	_, err = d.node.IAMWriter().As(owner).MintToken(d.t.Context(), iamdomain.TokenMint{PersonID: d.colleague, ID: d.token,
		Verifier: credential.TokenVerifier(d.token, secret), Lifetime: credential.DefaultTokenLifetime,
		OpID: caseOp(), Reason: "a case"})
	d.must("mint the colleague's token", err)
	return d.token
}

// signIn opens the administrator a session, the one every later ask is made under.
func (d *directoryOfTwo) signIn() { d.signInTo(func(*iamdomain.SessionStart) {}) }

// signInTo is [directoryOfTwo.signIn] to a session amend makes another kind of.
func (d *directoryOfTwo) signInTo(amend func(*iamdomain.SessionStart)) {
	d.t.Helper()
	d.lineage = uuid.Must(uuid.NewV7()).String()
	start := iamdomain.SessionStart{Lineage: d.lineage, Person: d.admin,
		OpID: statelog.StepOpID(d.lineage, "session"), AbsoluteExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour),
		ProvedAt: d.node.FleetTime().Proved(), Proof: iamdomain.SessionProof{Password: d.proof}}
	amend(&start)
	_, err := d.node.IAMWriter().OpenSession(d.t.Context(), start)
	d.must("open the administrator's session", err)
}

// endInTheLogAlone signs the administrator's session lineage out where the node's applier
// waits: the log has that end, and the node's rows lack it until letGo is called, which
// answers how the sign-out went. They are signed in to another one of theirs meanwhile,
// which has ended.
func (d *directoryOfTwo) endInTheLogAlone(lineage string) (letGo func() error) {
	d.t.Helper()
	ctx := d.t.Context()
	signOut := func(lineage string) error {
		_, err := d.node.IAMWriter().CloseSession(ctx, lineage, d.admin, "a case", caseOp())
		return err
	}
	d.signIn()
	other, waits, goesOn := d.lineage, make(chan struct{}), make(chan struct{})
	d.node.SetOnIdentityMoved(func(moved iamdomain.Moved) {
		if slices.Contains(moved.Sessions, other) {
			close(waits)
			<-goesOn
		}
	})
	release := sync.OnceFunc(func() { close(goesOn) })
	d.t.Cleanup(release)
	d.must("sign the other session out", signOut(other))
	<-waits
	before, err := d.node.IdentityLogEnd(ctx)
	d.must("read how far the log goes", err)
	ended := make(chan error, 1)
	go func() { ended <- signOut(lineage) }()
	waitUntil(d.t, 20*time.Second, "the sign-out to be in the log", func() bool {
		end, err := d.node.IdentityLogEnd(ctx)
		return err == nil && end > before
	})
	return func() error {
		release()
		return <-ended
	}
}

// identityLog is the node's identity log, and where that ends now.
func (d *directoryOfTwo) identityLog() (running *runningLog, end uint64) {
	d.t.Helper()
	running = d.node.core.Load().log.Domain(iamdomain.Domain{}.Name())
	end, err := running.log.End(d.t.Context())
	d.must("read how far the identity log goes", err)
	return running, end
}

// written is what counts the changes that the identity log has taken since: its records but
// for the barriers, by which a change learns where the log ends and which change nobody.
func (d *directoryOfTwo) written() (since func() int) {
	d.t.Helper()
	_, from := d.identityLog()
	return func() (n int) {
		d.t.Helper()
		running, end := d.identityLog()
		for at := from + 1; at <= end; at++ {
			subject, _, _, _, err := running.log.At(d.t.Context(), at)
			d.must("read a record of the identity log", err)
			if subject != running.spec.SubjectPrefix+"."+statelog.BarrierKind {
				n++
			}
		}
		return n
	}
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

// newcomer is somebody to add on a seat, with everything they are called by.
func (d *directoryOfTwo) newcomer(login, seat string) iamdomain.Creation {
	return iamdomain.Creation{PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Newcomer Kowalski", Email: login + "@example.com", Login: login, Seat: seat,
		Grants: []iam.Grant{iam.GrantWorklet}, LinkExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour), OpID: caseOp(),
		Reason: "a case"}
}

// invitee is an address to invite to a seat.
func (d *directoryOfTwo) invitee(email, seat string) iamdomain.InviteMint {
	return iamdomain.InviteMint{Email: email, Seat: seat, Grants: []iam.Grant{iam.GrantWorklet},
		ExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour), OpID: uuid.Must(uuid.NewV7()).String(), Reason: "a case"}
}

// robot is a service account to add, which gets no link.
func (d *directoryOfTwo) robot(login string) iamdomain.Creation {
	return iamdomain.Creation{PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindMachine, Stage: iam.StageActive,
		Name: "Release Robot", Login: login, Grants: []iam.Grant{iam.GrantWorklet}, OpID: caseOp(), Reason: "a case"}
}

// passwordLink is a new password link for person, as a node issues it, and its secret.
func (d *directoryOfTwo) passwordLink(person string) (iamdomain.PasswordLinkIssue, string) {
	d.t.Helper()
	secret, err := credential.NewResetSecret()
	d.must("make a link", err)
	id := uuid.Must(uuid.NewV7()).String()
	return iamdomain.PasswordLinkIssue{PersonID: person, CredentialID: id, Verifier: credential.ResetVerifier(id, secret),
		ExpiresAt: d.node.FleetTime().DeadlineIn(time.Hour), OpID: caseOp(), Reason: "a case"}, secret
}

// changesPeople is each change in an order one directory can take them in: what it
// is asked with, and what it answers an administrator, nil for a landed one.
func (d *directoryOfTwo) changesPeople() []struct {
	name string
	make func(estate.ChangeAuthor) error
	want error
} {
	ctx, c := d.t.Context(), d.changes()
	invitation, _, err := d.node.IAMWriter().SealInvitation(ctx, d.invitee("lee.park@example.com", colleagueSeat))
	d.must("seal an invitation", err)
	person, _, err := d.node.IAMWriter().SealCreation(ctx, d.newcomer("lee.park", colleagueSeat))
	d.must("seal a person", err)
	robot, _, err := d.node.IAMWriter().SealCreation(ctx, d.robot("ci:release"))
	d.must("seal a service account", err)
	login := "priya.kowalski"
	named, err := d.node.IAMWriter().SealName(d.colleague, "Priya Kowalski")
	d.must("seal a name", err)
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
		{"suspend", ends(c.Suspend, d.colleague), nil},
		{"reactivate", ends(c.Reactivate, d.colleague), nil},
		{"reset a second factor", ends(c.ResetSecondFactor, d.colleague), nil},
		{"give a permission", func(by estate.ChangeAuthor) error {
			_, err := c.SetGrants(ctx, by, estate.GrantsChange{Person: d.colleague, OpID: caseOp(), Reason: "a case",
				Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}})
			return err
		}, nil},
		{"change a name", func(by estate.ChangeAuthor) error {
			_, err := c.SetGrants(ctx, by, estate.GrantsChange{Person: d.colleague, OpID: caseOp(), Reason: "a case",
				NameSealed: named})
			return err
		}, nil},
		{"change a login", func(by estate.ChangeAuthor) error {
			_, err := c.SetIdentity(ctx, by, iamdomain.IdentityEdit{PersonID: d.colleague, Login: &login, OpID: caseOp(),
				Reason: "a case"})
			return err
		}, nil},
		{"issue a password link", func(by estate.ChangeAuthor) error {
			in, _ := d.passwordLink(d.colleague)
			_, err := c.IssuePasswordLink(ctx, by, in)
			return err
		}, nil},
		{"remove", ends(c.Remove, d.colleague), nil},
		{"invite", func(by estate.ChangeAuthor) error { _, err := c.Invite(ctx, by, invitation); return err }, nil},
		{"withdraw an invitation", ends(c.CancelInvitation, invitation.ID), nil},
		{"add a person", func(by estate.ChangeAuthor) error { _, err := c.Create(ctx, by, person); return err }, nil},
		{"add a service account", func(by estate.ChangeAuthor) error { _, err := c.Create(ctx, by, robot); return err }, nil},
		{"make its token", func(by estate.ChangeAuthor) error {
			_, err := c.MintToken(ctx, by, d.tokenOf(robot.PersonID))
			return err
		}, nil},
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
	for _, g := range d.changesPeople() {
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
	if got := refused("a caller signed out", d.changesPeople()[0].make(d.asker())); !got.Over {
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
	if alone {
		return d.pagesOver(d.changes(), servedByNobody, amend)
	}
	return d.pagesOver(d.changes(), func(q estate.Asker) estate.Asker { return q }, amend)
}

// pagesOver is [directoryOfTwo.pages] whose router asks changes, over what through
// makes of its queue.
func (d *directoryOfTwo) pagesOver(changes estate.PeopleChanger, through func(estate.Asker) estate.Asker,
	amend func(*iam.Principal)) PeopleWriter {

	d.t.Helper()
	served := &directoryCopy{}
	served.changeBy(changes)
	served.listBy(d.node.IAM())
	e := statelessWithDirectoryOver(d.t, served, through)
	e.core.Store(d.node.core.Load())
	p := d.administrator()
	if amend != nil {
		amend(&p)
	}
	w := e.PeopleWriter(d.node.IAMWriter(), p, serving)
	w.out = func(context.Context) bool { return true }
	return w
}

// administrator is them as a door lets them in on the rows as they stand.
func (d *directoryOfTwo) administrator() iam.Principal {
	return iam.Principal{ID: uuid.MustParse(d.admin), Kind: iam.KindPerson, Login: "dana.founder", Seat: founderSeat,
		Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantAdmin}, Via: iam.SessionName(d.lineage), AsOf: d.asker().AsOf}
}

// serving is a node's settings that let an administrator be one.
func serving(context.Context) auth.LineageSettings {
	return auth.LineageSettings{Admin: iam.AdminServe, StepUp: 15 * time.Minute, Token: config.APIToken{}}
}

// pagesChange is each change the people pages make on this node, in an order one
// directory can take them in, the last of which ends every session.
func (d *directoryOfTwo) pagesChange() []struct {
	name string
	make func(PeopleWriter) error
	want error
} {
	ctx, login, invitation := d.t.Context(), "priya.kowalski", ""
	link, _ := d.passwordLink(d.colleague)
	invited, robot := d.invitee("lee.park@example.com", colleagueSeat), d.robot("ci:release")
	stage := func(to iam.Stage) func(PeopleWriter) error {
		return func(w PeopleWriter) error { _, err := w.SetStage(ctx, d.colleague, to, caseOp(), "a case"); return err }
	}
	return []struct {
		name string
		make func(PeopleWriter) error
		want error
	}{
		{"sign one person out", func(w PeopleWriter) error {
			_, err := w.Revoke(ctx, d.colleague, caseOp(), "a case")
			return err
		}, nil},
		{"revoke a machine token", func(w PeopleWriter) error {
			_, err := w.RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: d.colleague, CredentialID: d.token,
				OpID: caseOp(), Reason: "a case"})
			return err
		}, nil},
		{"suspend", stage(iam.StageSuspended), nil},
		{"reactivate", stage(iam.StageActive), nil},
		{"reset a second factor", func(w PeopleWriter) error {
			_, err := w.ResetSecondFactor(ctx, iamdomain.SecondFactorReset{PersonID: d.colleague, OpID: caseOp(), Reason: "a case"})
			return err
		}, nil},
		{"give a permission", func(w PeopleWriter) error {
			_, err := w.EditPerson(ctx, iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case",
				Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}})
			return err
		}, nil},
		{"change a login", func(w PeopleWriter) error {
			_, err := w.SetIdentity(ctx, iamdomain.IdentityEdit{PersonID: d.colleague, Login: &login, OpID: caseOp(),
				Reason: "a case"})
			return err
		}, nil},
		{"remove a single sign-on link", func(w PeopleWriter) error {
			_, err := w.SetIssuerLink(ctx, iamdomain.IssuerLinkEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case"})
			return err
		}, iamdomain.ErrNotLinked},
		{"issue a password link", func(w PeopleWriter) error { _, err := w.IssuePasswordLink(ctx, link); return err }, nil},
		{"remove", func(w PeopleWriter) error { _, err := w.Remove(ctx, d.colleague, caseOp(), "a case"); return err }, nil},
		{"invite", func(w PeopleWriter) error {
			issued, err := w.Invite(ctx, invited)
			invitation = issued.ID
			return err
		}, nil},
		{"withdraw an invitation", func(w PeopleWriter) error {
			_, err := w.CancelInvitation(ctx, invitation, caseOp(), "a case")
			return err
		}, nil},
		{"add a service account", func(w PeopleWriter) error { _, err := w.Create(ctx, robot); return err }, nil},
		{"make a token", func(w PeopleWriter) error { _, err := w.MintToken(ctx, d.tokenOf(robot.PersonID)); return err }, nil},
		{"sign everybody out", func(w PeopleWriter) error { _, err := w.InvalidateAll(ctx, caseOp(), "a case"); return err }, nil},
	}
}

// WHOEVER IS SIGNED OUT WHILE THEIR REQUEST IS UNDER WAY CHANGES NOTHING MORE ON THIS
// NODE, as on another. It was let in before it had come in whole, which its sender may
// draw out, and what it gives would outlast their end. The CONTROL is each made
// through a session that stands.
//
// Mutations: write what the door let in; let one that is over through.
func TestAnAdministratorSignedOutMeanwhileChangesNobody(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	gone := d.node.PeopleWriter(d.node.IAMWriter(), d.administrator(), serving)
	_, err := d.node.IAMWriter().CloseSession(t.Context(), d.lineage, d.admin, "signed out", caseOp())
	d.must("sign the administrator out", err)
	d.signIn()
	w := d.node.PeopleWriter(d.node.IAMWriter(), d.administrator(), serving)
	for _, change := range d.pagesChange() {
		written := d.written()
		var refused *authz.Refused
		if err := change.make(gone); !errors.As(err, &refused) || !refused.Over || refused.Newer {
			t.Errorf("%s, signed out meanwhile = %v, want it nobody's", change.name, err)
		}
		if n := written(); n != 0 {
			t.Errorf("%s, signed out meanwhile, wrote %d records", change.name, n)
		}
		if err := change.make(w); !errors.Is(err, change.want) {
			t.Errorf("%s = %v, want %v", change.name, err, change.want)
		}
	}
}

// NOBODY CHANGES ANYBODY ON ROWS THAT LACK THEIR OWN END. These may be a minute behind the
// log, which says nothing of it: the broker arbitrates on the person who is changed. The
// change waits for the rows, writes nothing where they don't come, and is refused on them.
//
// Mutation: judge whoever asks on the rows as they are.
func TestNobodyChangesAnybodyOnRowsThatLackTheirEnd(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	w := d.node.PeopleWriter(d.node.IAMWriter(), d.administrator(), serving)
	change := func(ctx context.Context) error {
		_, err := w.EditPerson(ctx, iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case",
			Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}})
		return err
	}
	letGo := d.endInTheLogAlone(d.lineage)
	written := d.written()
	var behind *statelog.Unavailable
	if err := change(statelog.WithResolveBudget(t.Context(), time.Second)); !errors.As(err, &behind) ||
		behind.Reason != statelog.ReasonBehind {
		t.Errorf("signed out in the log alone, their change = %v, want it to wait for these rows", err)
	}
	if n := written(); n != 0 {
		t.Errorf("signed out in the log alone, their change wrote %d records", n)
	}
	d.must("sign the session out", letGo())
	var refused *authz.Refused
	if err := change(t.Context()); !errors.As(err, &refused) || !refused.Over {
		t.Errorf("signed out on the rows, their change = %v, want it nobody's", err)
	}
}

// WHAT NO ROWS SAY ANYTHING OF IS NOT ASKED OF THEM: a development principal has no
// session to end. Mutation: ask whether it stands, and nobody does.
func TestAChangeThroughNoCredentialOfTheRowsIsMade(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	p := d.administrator()
	p.Via, p.Kind, p.Login = "", iam.KindMachine, auth.DevPrincipalLoginPrefix+"laptop"
	w := d.node.PeopleWriter(d.node.IAMWriter(), p, serving)
	if _, err := w.EditPerson(t.Context(), iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case",
		Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}}); err != nil {
		t.Errorf("a change through a developer = %v, want it made", err)
	}
}

// ASK CREWLET CHANGES PEOPLE ONLY WHILE WHOEVER IT ASKS FOR IS SIGNED IN, on rows that hold
// their end: they are let in on rows that may be a minute old, and a token or a permission
// outlasts them. A request that doesn't say whom it asks for changes nobody. The CONTROL is
// a change made in the same session before it ends.
//
// Mutations: judge nothing of Ask Crewlet's; judge it by the grant's own name.
func TestAskCrewletChangesPeopleOnlyWhileWhoeverItAsksForIsSignedIn(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	_, err := d.node.IAMWriter().EditPerson(t.Context(), iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(),
		Reason: "a case", Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantAdmin}}})
	d.must("make them an administrator", err)
	browser := d.browserAt(false)
	browser.startOver(false, false)
	browser.signIn(false, false)
	// The context of Ask Crewlet's request, which is over by the time that its change is judged.
	var asks context.Context
	browser.begin(true, func(ctx context.Context, _ iam.Actor) { asks = context.WithoutCancel(ctx) })
	p, _ := iam.From(asks)
	claims, _ := auth.AssistOf(asks)
	w := d.node.PeopleWriter(d.node.IAMWriter(), p, serving)
	change := func(ctx context.Context) error {
		_, err := w.EditPerson(ctx, iamdomain.PersonEdit{PersonID: d.admin, OpID: caseOp(), Reason: "a case",
			Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}})
		return err
	}
	if err := change(asks); err != nil {
		t.Errorf("while they are signed in, their change = %v, want it made", err)
	}
	changesNobody := func(when string, change func() error) {
		t.Helper()
		written := d.written()
		var refused *authz.Refused
		if err := change(); !errors.As(err, &refused) || !refused.Over {
			t.Errorf("%s, the change = %v, want it nobody's", when, err)
		}
		if n := written(); n != 0 {
			t.Errorf("%s, the change wrote %d records", when, n)
		}
	}
	changesNobody("for nobody who is named", func() error { return change(iam.WithPrincipal(t.Context(), p)) })
	_, ended := d.node.IAMWriter().CloseSession(t.Context(), strings.TrimPrefix(claims.Credential, iam.SessionPrefix), d.colleague,
		"signed out", caseOp())
	d.must("sign them out", ended)
	changesNobody("signed out meanwhile", func() error { return change(asks) })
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
			ended, err := w.InvalidateAll(ctx, "op-1", "a case")
			return ended.Result, err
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
				over := e.endedThrough.before(&ownRows{}, true)
				facts, standing, row := liveCaller(50), iamdomain.HeldSession{Owner: callerPerson}, token
				row.Owner.ID = callerPerson
				bound, err := over.binding(iamdomain.Sighting{ID: callerPerson})
				if err = errors.Join(err, over.session(callerLineage, callerPerson, &facts),
					over.standing(t.Context(), &ownRows{tokenDirectory: answering(liveCaller(50))}, callerLineage, &standing),
					over.token(routedTokenID, &row)); err != nil {
					t.Fatal(err)
				}
				got := seen{
					session: session.Standing(openBearer, facts, nil).Row == session.RowValid,
					named:   !standing.Superseded,
					token: row.Owner.Stage.MayAct() && row.RevokedAt.IsZero() && row.Owner.Epoch <= row.Epoch &&
						row.FleetGeneration <= row.Generation,
					binding: bound.ID != "",
				}
				if got != tc.want {
					t.Errorf("still served here: %+v, want %+v", got, tc.want)
				}
			})
		})
	}
}

// SOMEBODY SUSPENDED AND LET BACK IN THROUGH THIS SERVER IS SERVED ON ITS OWN ROWS
// AGAIN, and what is open here is told, while the session they had stays over. A
// permission taken away holds on those rows too. Mutations: leave out what a
// reactivation takes back; or what an edit takes away.
func TestAReactivationMadeElsewhereHoldsHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		served.changeBy(made{endOutcome(statelog.OutcomeApplied)})
		served.listBy(listed{through: peopleThrough(60)})
		e := statelessWithDirectory(t, served)
		var moved []iamdomain.Moved
		e.SetOnIdentityMoved(func(m iamdomain.Moved) { moved = append(moved, m) })
		w := PeopleWriter{engine: e, caller: iam.Principal{Kind: iam.KindPerson, Via: iam.SessionName(callerLineage)},
			settings: func(context.Context) auth.LineageSettings { return auth.LineageSettings{Admin: iam.AdminServe} },
			rows:     listed{through: peopleThrough(40)},
			out:      func(context.Context) bool { return true }}
		for i, stage := range []iam.Stage{iam.StageSuspended, iam.StageActive} {
			if got, err := w.SetStage(t.Context(), callerPerson, stage, "op-1", "a case"); err != nil || !durable(got) {
				t.Fatalf("moving them to %s = %+v, %v, want it to land", stage, got, err)
			}
			over := e.endedThrough.before(&ownRows{}, true)
			if bound, err := over.binding(iamdomain.Sighting{ID: callerPerson}); err != nil || (bound.ID != "") != stage.MayAct() {
				t.Errorf("%s, their login is served as %+v, %v here", stage, bound, err)
			}
			if len(moved) != i+1 {
				t.Errorf("%s: what is open here was told %d times, want %d", stage, len(moved), i+1)
			}
			facts := liveCaller(50)
			if err := over.session(callerLineage, callerPerson, &facts); err != nil {
				t.Fatal(err)
			}
			if session.Standing(openBearer, facts, nil).Row == session.RowValid {
				t.Errorf("%s, the session they had before is served", stage)
			}
		}
		// A permission taken away is held as well.
		if got, err := w.EditPerson(t.Context(), iamdomain.PersonEdit{PersonID: callerPerson, OpID: "op-2",
			Grants: iamdomain.GrantsEdit{Remove: []iam.Grant{iam.GrantDoclet}}}); err != nil || !durable(got) {
			t.Fatalf("taking a permission away = %+v, %v, want it to land", got, err)
		}
		row := iamdomain.Sighting{ID: callerPerson, Grants: []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}}
		if left, err := e.endedThrough.before(&ownRows{}, true).binding(row); err != nil ||
			!slices.Equal(left.Grants, []iam.Grant{iam.GrantWorklet}) {
			t.Errorf("they may still do %v (%v) on this server's own rows, want one permission left", left.Grants, err)
		}
	})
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

func (m made) Reactivate(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) SetGrants(context.Context, estate.ChangeAuthor, estate.GrantsChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) SetIdentity(context.Context, estate.ChangeAuthor, iamdomain.IdentityEdit) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) ResetSecondFactor(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) IssuePasswordLink(context.Context, estate.ChangeAuthor, iamdomain.PasswordLinkIssue) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) Invite(_ context.Context, _ estate.ChangeAuthor, in iamdomain.SealedInvitation) (
	iamdomain.InvitedSealed, error) {
	return iamdomain.InvitedSealed{Result: m.ended.Result, ID: in.ID, ExpiresAt: in.ExpiresAt}, nil
}

func (m made) Create(_ context.Context, _ estate.ChangeAuthor, in iamdomain.SealedCreation) (
	iamdomain.CreatedSealed, error) {
	return iamdomain.CreatedSealed{Result: m.ended.Result, LinkExpiresAt: in.Link.ExpiresAt}, nil
}

func (m made) CancelInvitation(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) ChangePassword(context.Context, estate.ChangeAuthor, iamdomain.OwnPassword) (iamdomain.Ended, error) {
	return m.ended, nil
}

func (m made) EnrolAuthenticator(context.Context, estate.ChangeAuthor, iamdomain.AuthenticatorEnrolment) (
	iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) ReplaceRecoveryCodes(context.Context, estate.ChangeAuthor, iamdomain.RecoveryCodes) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) LinkIssuer(context.Context, estate.ChangeAuthor, iamdomain.IssuerLinkEdit) (iamdomain.Ended, error) {
	return iamdomain.Ended{Result: m.ended.Result}, nil
}

func (m made) MintToken(_ context.Context, _ estate.ChangeAuthor, in iamdomain.TokenMint) (iamdomain.TokenMinted, error) {
	return iamdomain.TokenMinted{Result: m.ended.Result, Grants: in.Grants}, nil
}

// lateChanger answers that its time ran out as it made a change. At once, since an
// answer given at its asker's own deadline may or may not be heard.
type lateChanger struct{ made }

func (lateChanger) Suspend(context.Context, estate.ChangeAuthor, estate.PeopleChange) (iamdomain.Ended, error) {
	return iamdomain.Ended{}, context.DeadlineExceeded
}

func (lateChanger) IssuePasswordLink(context.Context, estate.ChangeAuthor, iamdomain.PasswordLinkIssue) (
	iamdomain.Ended, error) {
	return iamdomain.Ended{}, context.DeadlineExceeded
}

func (lateChanger) Invite(context.Context, estate.ChangeAuthor, iamdomain.SealedInvitation) (
	iamdomain.InvitedSealed, error) {
	return iamdomain.InvitedSealed{}, context.DeadlineExceeded
}

func (lateChanger) Create(context.Context, estate.ChangeAuthor, iamdomain.SealedCreation) (
	iamdomain.CreatedSealed, error) {
	return iamdomain.CreatedSealed{}, context.DeadlineExceeded
}

// A COPY OUT OF SERVICE CHANGES NOBODY ITSELF, though its own writer would take
// each: with no other node to ask, nothing is written and the answer says so, and
// so it does for what no other node makes: a link, a stage beyond suspended
// and active, an invitation whose link was made elsewhere, and anything asked
// through a credential no other node knows. The CONTROL is another
// node, which suspends.
//
// Mutations: fall back to the own writer in any one; send what needs the own copy.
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
	name, login, seat := "Priya", "priya.kowalski", ""
	move := func(in iamdomain.IdentityEdit) error {
		in.PersonID, in.OpID, in.Reason = d.colleague, caseOp(), "a case"
		_, err := w.SetIdentity(t.Context(), in)
		return err
	}
	edit := func(edit iamdomain.PersonEdit) error {
		edit.PersonID, edit.OpID, edit.Reason = d.colleague, caseOp(), "a case"
		_, err := w.EditPerson(t.Context(), edit)
		return err
	}
	invite := func(amend func(*iamdomain.InviteMint)) error {
		in := d.invitee("lee.park@example.com", colleagueSeat)
		amend(&in)
		_, err := w.Invite(t.Context(), in)
		return err
	}
	create := func(amend func(*iamdomain.Creation)) error {
		in := d.newcomer("lee.park", colleagueSeat)
		amend(&in)
		_, err := w.Create(t.Context(), in)
		return err
	}
	_, reset := w.ResetSecondFactor(t.Context(), iamdomain.SecondFactorReset{PersonID: d.colleague, OpID: caseOp(),
		Reason: "a case"})
	for name, tc := range map[string]struct{ got, want error }{
		"with nobody to ask":    {stage(w, iam.StageSuspended), statelog.ErrUnavailable},
		"a reactivation, alone": {stage(w, iam.StageActive), statelog.ErrUnavailable},
		"a permission, alone": {edit(iamdomain.PersonEdit{Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}}),
			statelog.ErrUnavailable},
		"a second factor, alone": {reset, statelog.ErrUnavailable},
		"an invitation, alone":   {invite(func(*iamdomain.InviteMint) {}), statelog.ErrUnavailable},
		"a person, alone":        {create(func(*iamdomain.Creation) {}), statelog.ErrUnavailable},
		"a retirement":           {stage(w, iam.StageRetired), iamdomain.ErrOwnCopyNeeded},
		"a name, alone":          {edit(iamdomain.PersonEdit{Name: &name}), statelog.ErrUnavailable},
		"a login, alone":         {move(iamdomain.IdentityEdit{Login: &login}), statelog.ErrUnavailable},
		"a seat, alone":          {move(iamdomain.IdentityEdit{Seat: &seat}), statelog.ErrUnavailable},
		"a link made elsewhere": {invite(func(in *iamdomain.InviteMint) { in.Link = &iamdomain.InviteLink{} }),
			iamdomain.ErrOwnCopyNeeded},
		"a company's first":         {invite(func(in *iamdomain.InviteMint) { in.Unclaimed = true }), iamdomain.ErrOwnCopyNeeded},
		"a service account, alone":  {create(func(in *iamdomain.Creation) { *in = d.robot("ci:release") }), statelog.ErrUnavailable},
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
			ended, err := w.InvalidateAll(t.Context(), op, "a case")
			return ended.Result, err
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
		d.must("correct the token", w.engine.endedThrough.before(&ownRows{}, true).token(d.token, &row))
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

// sameStored is whether two deadlines are one, to the millisecond a row keeps.
func sameStored(a, b fleettime.Deadline) bool { return a.Shown().UnixMilli() == b.Shown().UnixMilli() }

// carried is a queue that keeps every question sent through it.
type carried struct {
	estate.Asker
	mu   sync.Mutex
	sent [][]byte
}

func (c *carried) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	c.mu.Lock()
	c.sent = append(c.sent, bytes.Clone(request))
	c.mu.Unlock()
	return c.Asker.Ask(ctx, subject, request, want)
}

func (c *carried) all() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Join(c.sent, []byte("\n"))
}

// ACCESS GIVEN THROUGH ANOTHER NODE IS WHAT THE DIRECTORY THEN HOLDS: the person let
// back in, the permission, the second factor gone, somebody new whose link opens,
// and the invitation. NOTHING SOMEBODY IS CALLED, OR A LINK OPENS BY, CROSSES IN THE
// CLEAR, read off the questions as they were sent; a login does, and is the control.
// The next people page holds each.
//
// Mutations: seal on the node that decides; put a link's secret in what crosses; drop
// saw from given; answer a link other than the one stored.
func TestAccessGivenElsewhereIsWhatTheDirectoryHolds(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	d.hold(d.colleague, uuid.NewString(), iamdomain.MethodTOTP, iamdomain.FieldTOTP)
	bus := &carried{}
	w := d.pagesOver(d.changes(), func(q estate.Asker) estate.Asker { bus.Asker = q; return bus }, nil)
	lands := func(what string, ask func() (statelog.Result, error)) {
		t.Helper()
		result, err := untilAnswered(ask)
		if err != nil || !durable(result) {
			t.Fatalf("%s = %+v, %v, want it to land", what, result, err)
		}
		if shown := w.engine.peopleShown.through(); shown.At.Packed() < result.Position.Packed() {
			t.Errorf("%s: the next people page may be read at %v, short of %v", what, shown.At, result.Position)
		}
	}
	_, err := d.changes().Suspend(ctx, d.asker(), about(d.colleague, ""))
	d.must("suspend the colleague", err)
	op := caseOp()
	lands("a reactivation", func() (statelog.Result, error) {
		return w.SetStage(ctx, d.colleague, iam.StageActive, op, "a case")
	})
	edit := iamdomain.PersonEdit{PersonID: d.colleague, OpID: caseOp(), Reason: "a case",
		Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantWorklet}}}
	lands("a permission", func() (statelog.Result, error) { return w.EditPerson(ctx, edit) })
	reset := iamdomain.SecondFactorReset{PersonID: d.colleague, OpID: caseOp(), Reason: "a case"}
	lands("a reset", func() (statelog.Result, error) { return w.ResetSecondFactor(ctx, reset) })
	row, err := d.node.IAM().Person(ctx, d.colleague)
	if err != nil || row.Stage != iam.StageActive || !slices.Equal(row.Grants, []iam.Grant{iam.GrantWorklet}) {
		t.Errorf("the colleague is %q holding %v (%v), want them active with the permission", row.Stage, row.Grants, err)
	}
	held, err := d.node.IAM().Credentials(ctx, d.colleague)
	if err != nil || slices.ContainsFunc(held, func(c iamdomain.CredentialRow) bool { return c.Method == iamdomain.MethodTOTP }) {
		t.Errorf("the colleague holds %+v (%v), want no authenticator", held, err)
	}

	_, err = d.changes().Remove(ctx, d.asker(), about(d.colleague, ""))
	d.must("free the colleague's seat", err)
	mint := d.invitee("noor.aziz@example.com", colleagueSeat)
	var issued iamdomain.InviteIssued
	lands("an invitation", func() (_ statelog.Result, err error) {
		issued, err = w.Invite(ctx, mint)
		return issued.Result, err
	})
	invitation, err := d.node.IAM().InvitationByID(ctx, issued.ID, 0)
	if err != nil || issued.Secret == "" || invitation.Seat != colleagueSeat || !sameStored(invitation.ExpiresAt, issued.ExpiresAt) ||
		invitation.Verifier != iamdomain.InvitationVerifier(issued.Secret) {
		t.Errorf("the invitation is stored as %+v (%v), want it opened by the link shown", invitation, err)
	}
	_, err = d.changes().CancelInvitation(ctx, d.asker(), about(issued.ID, ""))
	d.must("free the seat again", err)
	newcomer := d.newcomer("lee.park", colleagueSeat)
	var created iamdomain.Created
	lands("a person", func() (_ statelog.Result, err error) {
		created, err = w.Create(ctx, newcomer)
		return created.Result, err
	})
	if created.Link == nil {
		t.Fatalf("a person was added with no link: %+v", created)
	}
	opened, err := d.node.IAM().ResetByID(ctx, created.Link.Credential, 0)
	if err != nil || opened.Verifier != credential.ResetVerifier(created.Link.Credential, created.Link.Secret) {
		t.Errorf("their link is stored as %+v (%v), want it opened by the one shown", opened, err)
	}

	sent := bus.all()
	if !bytes.Contains(sent, []byte(newcomer.Login)) {
		t.Fatal("the questions can't be read off the bus, so nothing below says anything")
	}
	for what, word := range map[string]string{"an invited address": mint.Email, "an invitation's secret": issued.Secret,
		"a name": newcomer.Name, "an address": newcomer.Email, "a link's secret": created.Link.Secret} {
		if bytes.Contains(sent, []byte(word)) {
			t.Errorf("%s crossed in the clear", what)
		}
	}
}

// AN ANSWER LOST AFTER IT LANDED IS ASKED FOR AGAIN UNDER ITS KEY, and shows the
// link the first attempt issued, as one the ledger answered, so nobody announces it
// twice. An answer nobody gave shows no link. Mutations: derive a link of the second
// ask's own; show one beside an unknown outcome.
func TestALinkWhoseAnswerWasLostIsShownToTheSameAsk(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	late := d.pagesOver(lateChanger{}, func(q estate.Asker) estate.Asker { return q }, nil)
	w := d.pages(false, nil)
	_, err := d.changes().Remove(ctx, d.asker(), about(d.colleague, ""))
	d.must("free the colleague's seat", err)

	mint := d.invitee("noor.aziz@example.com", colleagueSeat)
	if lost, err := late.Invite(ctx, mint); err != nil || lost.Outcome != statelog.OutcomeUnknown || lost.Secret != "" ||
		lost.ID != "" {
		t.Errorf("an invitation nobody answered for = %+v, %v, want it unknown with no link", lost, err)
	}
	sealed, secret, err := d.node.IAMWriter().SealInvitation(ctx, mint)
	d.must("seal the invitation", err)
	first, err := d.changes().Invite(ctx, d.asker(), sealed)
	d.must("issue it", err)
	var again iamdomain.InviteIssued
	if _, err := untilAnswered(func() (_ statelog.Result, err error) {
		again, err = w.Invite(ctx, mint)
		return again.Result, err
	}); err != nil || !again.Collapsed || again.ID != first.ID || again.Secret != secret ||
		!sameStored(again.ExpiresAt, first.ExpiresAt) {
		t.Errorf("asked for again = %+v, %v, want %+v and its link", again, err, first)
	}
	_, err = d.changes().CancelInvitation(ctx, d.asker(), about(first.ID, ""))
	d.must("free the seat again", err)

	newcomer := d.newcomer("lee.park", colleagueSeat)
	if lost, err := late.Create(ctx, newcomer); err != nil || lost.Outcome != statelog.OutcomeUnknown || lost.Link != nil {
		t.Errorf("a person nobody answered for = %+v, %v, want it unknown with no link", lost, err)
	}
	whole, link, err := d.node.IAMWriter().SealCreation(ctx, newcomer)
	d.must("seal the person", err)
	_, err = d.changes().Create(ctx, d.asker(), whole)
	d.must("add them", err)
	var added iamdomain.Created
	if _, err := untilAnswered(func() (_ statelog.Result, err error) {
		added, err = w.Create(ctx, newcomer)
		return added.Result, err
	}); err != nil || !added.Collapsed || added.Link == nil || added.Link.Secret != link.Secret ||
		added.Link.Credential != link.Credential || !sameStored(added.Link.ExpiresAt, link.ExpiresAt) {
		t.Errorf("asked for again = %+v, %v, want the link %+v", added, err, link)
	}
}

// WHAT TWO SERVERS GIVE AT ONCE IS GIVEN ONCE, and the other is told who holds it:
// an address and a seat by invitation, a login and a seat to a person. Mutation:
// answer a refusal every node would give as this server's trouble.
func TestWhatTwoServersGiveAtOnceIsGivenOnce(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	_, err := d.changes().Remove(ctx, d.asker(), about(d.colleague, ""))
	d.must("free the colleague's seat", err)
	servers := [2]PeopleWriter{d.pages(false, nil), d.pages(false, nil)}
	// once gives something on both servers: one lands.
	once := func(what string, give func(w PeopleWriter) func() (statelog.Result, error)) {
		t.Helper()
		var (
			errs  [2]error
			taken *iamdomain.ErrTaken
			wg    sync.WaitGroup
		)
		for i, w := range servers {
			ask := give(w)
			wg.Go(func() { _, errs[i] = untilAnswered(ask) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.As(errors.Join(errs[:]...), &taken) ||
			taken.Invitation == "" && taken.Person == "" {
			t.Fatalf("%s given on two servers at once = %v and %v, want one to land and the other told who holds it",
				what, errs[0], errs[1])
		}
	}
	landed := make(chan string, 2)
	once("an invitation", func(w PeopleWriter) func() (statelog.Result, error) {
		in := d.invitee("noor.aziz@example.com", colleagueSeat)
		return func() (statelog.Result, error) {
			issued, err := w.Invite(ctx, in)
			if err == nil {
				landed <- issued.ID
			}
			return issued.Result, err
		}
	})
	_, err = d.changes().CancelInvitation(ctx, d.asker(), about(<-landed, ""))
	d.must("free the seat again", err)
	once("a person", func(w PeopleWriter) func() (statelog.Result, error) {
		in := d.newcomer("lee.park", colleagueSeat)
		return func() (statelog.Result, error) { created, err := w.Create(ctx, in); return created.Result, err }
	})
}

// A NAME, A LOGIN AND A SEAT CHANGED THROUGH ANOTHER NODE ARE WHAT THE DIRECTORY THEN
// HOLDS, by an administrator who changes their own login on the way. The name crosses
// sealed. THE SEAT IS CHECKED IN THE ORGANISATION RUNNING HERE, and one the other node's
// doesn't have yet is taken from here; one somebody holds is refused naming them.
//
// Mutations: send the name in the clear; ask the other node's organisation; ask none;
// hold none.
func TestANameALoginAndASeatChangedElsewhere(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	bus := &carried{}
	w := d.pagesOver(d.changes(), func(q estate.Asker) estate.Asker { bus.Asker = q; return bus }, nil)
	name, own, login, taken, unheard := "Priya Kowalski", "dana.new", "priya.kowalski", founderSeat, "head-of-nothing"
	edit := iamdomain.PersonEdit{PersonID: d.colleague, Name: &name, OpID: caseOp(), Reason: "a case"}
	move := func(in iamdomain.IdentityEdit) func() (statelog.Result, error) {
		in.OpID, in.Reason = caseOp(), "a case"
		return func() (statelog.Result, error) { return w.SetIdentity(ctx, in) }
	}
	for _, step := range []struct {
		what string
		ask  func() (statelog.Result, error)
		held string
	}{
		{"their own login", move(iamdomain.IdentityEdit{PersonID: d.admin, Login: &own}), d.admin},
		{"a name", func() (statelog.Result, error) { return w.EditPerson(ctx, edit) }, ""},
		{"a login", move(iamdomain.IdentityEdit{PersonID: d.colleague, Login: &login}), d.colleague},
	} {
		result, err := untilAnswered(step.ask)
		if err != nil || !durable(result) {
			t.Fatalf("%s = %+v, %v, want it to land", step.what, result, err)
		}
		if shown := w.engine.peopleShown.through(); shown.At.Packed() < result.Position.Packed() {
			t.Errorf("%s: the next people page may be read at %v, short of %v", step.what, shown.At, result.Position)
		}
		if at, held := w.engine.endedThrough.held.seats[step.held]; held != (step.held != "") || held && at.At != result.Position {
			t.Errorf("%s: held here until %v (%v), want %v", step.what, at.At, held, result.Position)
		}
	}
	row, err := d.node.IAM().Person(ctx, d.colleague)
	d.must("read the colleague", err)
	opened, err := d.node.PersonSealer().Open(d.colleague, iamdomain.FieldName, string(row.NameSealed))
	if err != nil || opened != name || row.Login != login || row.Seat != colleagueSeat {
		t.Errorf("the colleague is %q, %q on %q (%v), want %q, %q on their seat", opened, row.Login, row.Seat, err, name, login)
	}
	if sent := bus.all(); bytes.Contains(sent, []byte(name)) || !bytes.Contains(sent, []byte(login)) {
		t.Error("the name crossed in the clear, or the questions can't be read off the bus")
	}

	var holder *iamdomain.ErrTaken
	if _, err := untilAnswered(move(iamdomain.IdentityEdit{PersonID: d.colleague, Seat: &taken})); !errors.As(err, &holder) ||
		holder.Person != d.admin {
		t.Errorf("a seat somebody holds = %v, want it refused naming them", err)
	}
	asked := len(bus.sent)
	unknownSeat := iamdomain.IdentityEdit{PersonID: d.colleague, Seat: &unheard, OpID: caseOp(), Reason: "a case"}
	if _, err := w.SetIdentity(ctx, unknownSeat); !errors.Is(err, iamdomain.ErrInvalid) || len(bus.sent) != asked {
		t.Errorf("a seat this organisation lacks = %v after %d questions, want it refused here", err, len(bus.sent)-asked)
	}
	if _, err := d.changes().SetIdentity(ctx, d.asker(), unknownSeat); err != nil {
		t.Errorf("a seat the other node's organisation lacks = %v, want it taken as stated", err)
	}
	if row, err = d.node.IAM().Person(ctx, d.colleague); err != nil || row.Seat != unheard {
		t.Errorf("the colleague is on %q (%v), want %q", row.Seat, err, unheard)
	}
}

// A CHANGE OF LOGIN OR SEAT SENT AGAIN AFTER A LOST ANSWER HOLDS HERE AS THE FIRST
// WOULD HAVE: under the same key until this node's own rows hold the first's record,
// under a new one, which writes none, until they hold what the rows that showed it did.
// Until then the own rows say nothing about that person's login or seat. A node that
// wrote nothing and doesn't say where its rows stood leaves nothing to hold, so its
// answer is unknown.
//
// Mutations: hold nothing for one with no position; take that answer as done.
func TestAMoveSentAgainHoldsHere(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	w := d.pages(false, nil)
	login := "priya.kowalski"
	in := iamdomain.IdentityEdit{PersonID: d.colleague, Login: &login, OpID: caseOp(), Reason: "a case"}
	first, err := untilAnswered(func() (statelog.Result, error) { return w.SetIdentity(t.Context(), in) })
	if err != nil || first.Position.IsZero() {
		t.Fatalf("the login = %+v, %v, want its record", first, err)
	}
	for what, op := range map[string]string{"the same key": in.OpID, "a new key": caseOp()} {
		w.engine.endedThrough.held = endedView{} // the first's answer never came
		in.OpID = op
		again, err := untilAnswered(func() (statelog.Result, error) { return w.SetIdentity(t.Context(), in) })
		if err != nil || !durable(again) || again.Position.IsZero() != (what == "a new key") {
			t.Errorf("%s: %+v, %v, want it to land, with a record only under the first's key", what, again, err)
		}
		held := w.engine.endedThrough.held
		if at := held.seats[d.colleague]; !at.Known() || at.At.Packed() < first.Position.Packed() {
			t.Errorf("%s: held here until %+v, want at least the first's record, %v", what, at, first.Position)
		}
		if err := held.seated(d.colleague); !errors.Is(err, errMovedSince) {
			t.Errorf("%s: the own rows alone say their seat (%v), want them not to", what, err)
		}
	}
	unsaid := d.pagesOver(made{iamdomain.Ended{Result: statelog.Result{Outcome: statelog.OutcomeApplied}}},
		func(q estate.Asker) estate.Asker { return q }, nil)
	if got, err := unsaid.SetIdentity(t.Context(), in); err != nil || got.Outcome != statelog.OutcomeUnknown || got.OpID != in.OpID {
		t.Errorf("a node that doesn't say where its rows stood = %+v, %v, want it unknown", got, err)
	}
}

// A PASSWORD LINK ISSUED THROUGH ANOTHER NODE OPENS AS IT WAS SHOWN, and its secret never
// leaves the node that shows it. The one before it ends. ONE WHOSE ANSWER WAS LOST is
// asked for again and shown, by the same request; one no longer standing is not, nor one
// nobody answers for.
//
// Mutations: send the secret; answer a repeat without reading back; hold nothing for the
// next people page.
func TestAPasswordLinkIssuedElsewhere(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	bus := &carried{}
	w := d.pagesOver(d.changes(), func(q estate.Asker) estate.Asker { bus.Asker = q; return bus }, nil)
	issue := func(in iamdomain.PasswordLinkIssue) (statelog.Result, error) {
		return untilAnswered(func() (statelog.Result, error) { return w.IssuePasswordLink(ctx, in) })
	}
	opens := func(id, secret string) bool {
		t.Helper()
		row, err := d.node.IAM().ResetByID(ctx, id, 0)
		d.must("read the link", err)
		return row.Opens(secret, d.node.FleetTime())
	}

	first, firstSecret := d.passwordLink(d.colleague)
	landed, err := issue(first)
	if err != nil || !durable(landed) || !opens(first.CredentialID, firstSecret) {
		t.Fatalf("a link = %+v, %v, want one that opens", landed, err)
	}
	if shown := w.engine.peopleShown.through(); shown.At.Packed() < landed.Position.Packed() {
		t.Errorf("the next people page may be read at %v, short of %v", shown.At, landed.Position)
	}
	if again, err := issue(first); err != nil || !again.Collapsed {
		t.Errorf("the same request again = %+v, %v, want the link it made", again, err)
	}
	second, secret := d.passwordLink(d.colleague)
	if _, err := issue(second); err != nil || !opens(second.CredentialID, secret) || opens(first.CredentialID, firstSecret) {
		t.Errorf("a second link = %v, want it to open and the first not to", err)
	}
	if _, err := issue(first); !errors.Is(err, iamdomain.ErrEndedSince) {
		t.Errorf("the first again, ended since = %v, want %v", err, iamdomain.ErrEndedSince)
	}
	if sent := bus.all(); bytes.Contains(sent, []byte(secret)) || !bytes.Contains(sent, []byte(second.CredentialID)) {
		t.Error("the link's secret crossed, or the questions can't be read off the bus")
	}
	late := d.pagesOver(lateChanger{}, func(q estate.Asker) estate.Asker { return q }, nil)
	if lost, err := late.IssuePasswordLink(ctx, second); err != nil || lost.Outcome != statelog.OutcomeUnknown {
		t.Errorf("a link nobody answered for = %+v, %v, want it unknown", lost, err)
	}
}

// A SERVICE ACCOUNT AND ITS TOKEN MADE THROUGH ANOTHER NODE ARE WHAT THE DIRECTORY THEN
// HOLDS, the token's secret never leaving the node that shows it, and asked for again
// after a lost answer each is the first. THE TOKEN CARRIES WHAT ITS ACCOUNT HOLDS there
// and no more, and none is made through a token. The next people page holds both.
//
// Mutations: give a service account a link; send the secret; give the token what its
// author holds; hold nothing for the next people page.
func TestAServiceAccountAndItsTokenMadeElsewhere(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx := t.Context()
	bus := &carried{}
	w := d.pagesOver(d.changes(), func(q estate.Asker) estate.Asker { bus.Asker = q; return bus }, nil)
	in := d.robot("ci:release")
	create := func() (created iamdomain.Created, err error) {
		_, err = untilAnswered(func() (statelog.Result, error) {
			created, err = w.Create(ctx, in)
			return created.Result, err
		})
		return created, err
	}
	mint := func(w PeopleWriter, in iamdomain.TokenMint) (minted iamdomain.TokenMinted, err error) {
		_, err = untilAnswered(func() (statelog.Result, error) {
			minted, err = w.MintToken(ctx, in)
			return minted.Result, err
		})
		return minted, err
	}
	shown := func(what string, landed statelog.Result) {
		t.Helper()
		if page := w.engine.peopleShown.through(); page.At.Packed() < landed.Position.Packed() {
			t.Errorf("%s: the next people page may be read at %v, short of %v", what, page.At, landed.Position)
		}
	}

	made, err := create()
	if err != nil || !durable(made.Result) || made.Link != nil {
		t.Fatalf("a service account = %+v, %v, want it made with no link", made, err)
	}
	shown("the account", made.Result)
	if again, err := create(); err != nil || !again.Collapsed {
		t.Errorf("the account asked for again = %+v, %v, want the first", again, err)
	}
	row, err := d.node.IAM().Person(ctx, in.PersonID)
	if err != nil || row.Kind != iam.KindMachine || row.Login != in.Login || !slices.Equal(row.Grants, in.Grants) {
		t.Errorf("the directory holds %+v (%v), want the service account", row, err)
	}

	secret, err := credential.NewTokenSecret()
	d.must("make a token", err)
	token := d.tokenOf(in.PersonID)
	token.Verifier = credential.TokenVerifier(token.ID, secret)
	minted, err := mint(w, token)
	if err != nil || !durable(minted.Result) || !slices.Equal(minted.Grants, in.Grants) {
		t.Fatalf("its token = %+v, %v, want one that carries %v", minted, err, in.Grants)
	}
	shown("the token", minted.Result)
	if again, err := mint(w, token); err != nil || !again.Result.Collapsed || !slices.Equal(again.Grants, in.Grants) {
		t.Errorf("the token asked for again = %+v, %v, want the first", again, err)
	}
	held, err := d.node.IAM().MachineToken(ctx, token.ID)
	if err != nil || held.Verifier != token.Verifier || held.Owner.Login != in.Login {
		t.Errorf("the directory holds %+v (%v), want the account's token", held, err)
	}
	if sent := bus.all(); bytes.Contains(sent, []byte(secret)) || !bytes.Contains(sent, []byte(token.ID)) {
		t.Error("the token's secret crossed, or the questions can't be read off the bus")
	}

	more := d.tokenOf(in.PersonID)
	more.Grants = []iam.Grant{iam.GrantAdmin}
	if _, err := mint(w, more); !errors.Is(err, iamdomain.ErrRefused) {
		t.Errorf("a token with more than its account holds = %v, want %v", err, iamdomain.ErrRefused)
	}
	d.admin = d.colleague
	byToken := d.asker()
	byToken.Credential = iam.MachineTokenPrefix + d.token
	if _, err := d.changes().MintToken(ctx, byToken, d.tokenOf(in.PersonID)); err == nil {
		t.Error("a token was made through a token")
	}
}
