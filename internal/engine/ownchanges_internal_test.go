package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ownChange is one change somebody makes to their own account.
type ownChange struct {
	name string
	make func(by estate.ChangeAuthor, person string) error
}

// ownChanges is each of them asked of c, in an order one account can take them in:
// the password's last, since it ends the session they are asked through.
func (d *directoryOfTwo) ownChanges(c estate.PeopleChanger) []ownChange {
	ctx := d.t.Context()
	return []ownChange{
		{"an authenticator", func(by estate.ChangeAuthor, person string) error {
			_, err := c.EnrolAuthenticator(ctx, by, iamdomain.AuthenticatorEnrolment{PersonID: person,
				CredentialID: uuid.NewString(), SealedSeed: "sealed", Step: 7, OpID: caseOp(), Reason: "a case"})
			return err
		}},
		{"recovery codes", func(by estate.ChangeAuthor, person string) error {
			_, err := c.ReplaceRecoveryCodes(ctx, by, iamdomain.RecoveryCodes{PersonID: person,
				CredentialID: uuid.NewString(), Verifiers: []string{"hash"}, OpID: caseOp(), Reason: "a case"})
			return err
		}},
		{"a link", func(by estate.ChangeAuthor, person string) error {
			_, err := c.LinkIssuer(ctx, by, iamdomain.IssuerLinkEdit{PersonID: person, Issuer: "blind-" + person,
				OpID: caseOp(), Reason: "a case"})
			return err
		}},
		{"a token", func(by estate.ChangeAuthor, person string) error {
			_, err := c.MintToken(ctx, by, d.tokenOf(person))
			return err
		}},
		{"a password", func(by estate.ChangeAuthor, person string) error {
			_, err := c.ChangePassword(ctx, by, d.passwordOf(person, d.proof))
			return err
		}},
	}
}

func (d *directoryOfTwo) tokenOf(person string) iamdomain.TokenMint {
	id := uuid.Must(uuid.NewV7()).String()
	return iamdomain.TokenMint{PersonID: person, ID: id, Verifier: credential.TokenVerifier(id, "secret"),
		Lifetime: time.Hour, OpID: caseOp(), Reason: "a case"}
}

func (d *directoryOfTwo) passwordOf(person, proved string) iamdomain.OwnPassword {
	d.t.Helper()
	id := uuid.NewString()
	sealed, err := d.node.PersonSealer().SealCredential(person, id, iamdomain.FieldPassword, "stored")
	d.must("seal a password", err)
	return iamdomain.OwnPassword{PersonID: person, Proved: proved, CredentialID: id, Verifier: sealed,
		OpID: caseOp(), Reason: "a case"}
}

// A TOKEN WHOSE ANSWER WAS LOST AFTER IT LANDED IS SHOWN TO THE SAME ASK, with what the
// record holds, and once it was revoked the ask is told that it has ended. Mutation: lose
// which of the two another node answered.
func TestATokenWhoseAnswerWasLostIsShownToTheSameAsk(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	ctx, w, in := t.Context(), d.pages(false, nil), d.tokenOf(d.admin)
	first, err := d.changes().MintToken(ctx, d.asker(), in)
	d.must("mint the token", err)
	ask := func() (minted iamdomain.TokenMinted, err error) {
		_, err = untilAnswered(func() (statelog.Result, error) {
			minted, err = w.MintToken(ctx, in)
			return minted.Result, err
		})
		return minted, err
	}
	if again, err := ask(); err != nil || !again.Result.Collapsed || !slices.Equal(again.Grants, first.Grants) ||
		!sameStored(again.ExpiresAt, first.ExpiresAt) || again.Epoch != first.Epoch {
		t.Errorf("asked for again = %+v, %v, want %+v", again, err, first)
	}
	_, err = d.node.IAMWriter().RevokeCredential(ctx, iamdomain.CredentialRevocation{PersonID: d.admin, CredentialID: in.ID,
		OpID: caseOp(), Reason: "a case"})
	d.must("revoke it", err)
	if again, err := ask(); !errors.Is(err, iamdomain.ErrEndedSince) || len(again.Grants) != 0 {
		t.Errorf("asked for again once revoked = %+v, %v, want %v", again, err, iamdomain.ErrEndedSince)
	}
}

// SOMEBODY CHANGES THEIR OWN ACCOUNT AND NOBODY ELSE'S, AS THE ROWS IT IS MADE ON
// SAY: an administrator changes no colleague's, a token acting as its owner changes
// how they sign in for nobody, a step-up that has lapsed is asked for again, except
// by a password, which is its own proof, and a session signed out a moment ago is
// nobody's. Nothing refused is written. The CONTROL is each made by its person.
//
// Mutations: drop the author's own from any one; ask a step-up of the password; ask
// none of another; judge by the asking node's word that the session stands.
func TestSomebodysOwnChangesAreJudgedOnTheRowsTheyAreMadeOn(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	// THE COLLEAGUE'S OWN, who holds no permission; the table lets an administrator.
	administrator := d.asker()
	d.admin, d.proof = d.colleague, d.password
	d.signInTo(func(in *iamdomain.SessionStart) { in.ProvedAt = d.node.FleetTime().ProvedAgo(time.Hour) })
	provedLongAgo := iam.SessionName(d.lineage)
	d.signIn()
	refused := func(name string, err error) authz.Refused {
		t.Helper()
		var got *authz.Refused
		if !errors.As(err, &got) {
			t.Fatalf("%s = %v, want it refused by the authority table", name, err)
		}
		return *got
	}
	lapsed := func() estate.ChangeAuthor {
		by := d.asker()
		by.Credential = provedLongAgo
		return by
	}
	token := func() estate.ChangeAuthor {
		by := d.asker()
		by.Credential = iam.MachineTokenPrefix + d.token
		return by
	}
	for _, own := range d.ownChanges(d.changes()) {
		written := d.written()
		want := iamdomain.ErrOwnCopyNeeded
		if own.name == "a token" { // which an administrator makes for service accounts
			want = iamdomain.ErrRefused
		}
		if err := own.make(administrator, d.admin); !errors.Is(err, want) {
			t.Errorf("%s by an administrator = %v, want it nobody's but theirs", own.name, err)
		}
		if err := own.make(token(), d.admin); err == nil {
			t.Errorf("%s through a machine token was made", own.name)
		}
		if own.name != "a password" {
			if got := refused(own.name+", its step-up lapsed", own.make(lapsed(), d.admin)); got.Reason != authz.ReasonStepUp {
				t.Errorf("%s, its step-up lapsed = %+v, want a step-up asked for", own.name, got)
			}
		}
		if n := written(); n != 0 {
			t.Errorf("%s refused wrote %d records", own.name, n)
		}
		by := d.asker()
		if own.name == "a password" {
			by = lapsed()
		}
		if err := own.make(by, d.admin); err != nil {
			t.Errorf("%s = %v, want it made", own.name, err)
		}
	}
	// THE PASSWORD ENDED THE SESSION, so nothing more is made through it.
	written := d.written()
	for _, own := range d.ownChanges(d.changes()) {
		if got := refused(own.name+", signed out since", own.make(d.asker(), d.admin)); !got.Over {
			t.Errorf("%s, signed out since = %+v, want nobody", own.name, got)
		}
	}
	if n := written(); n != 0 {
		t.Errorf("changes of somebody signed out wrote %d records", n)
	}
}

// WHAT SOMEBODY CHANGES OF THEIR OWN IS JUDGED AGAIN IN ITS RECORD'S SNAPSHOT: signed
// out once they were let in, they change nothing. Mutation: judge them beforehand alone.
func TestAnOwnChangeIsJudgedInItsRecord(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	by, asked := d.asker(), 0
	w, err := d.changes().own(t.Context(), by, gesture{action: authz.ActionCredentialProof}, d.admin,
		func(ctx context.Context, _ *iamdomain.Reader) error {
			if asked++; asked == 1 {
				_, err := d.node.IAMWriter().CloseSession(ctx, d.lineage, d.admin, "signed out", caseOp())
				return err
			}
			return nil
		})
	d.must("let them in", err)
	written := d.written()
	_, err = w.ChangeOwnPassword(t.Context(), d.passwordOf(d.admin, d.proof))
	var refused *authz.Refused
	if !errors.As(err, &refused) || !refused.Over {
		t.Errorf("the change of somebody signed out since = %v, want nobody's", err)
	}
	if n := written(); n != 0 {
		t.Errorf("the change of somebody signed out since wrote %d records", n)
	}
}

// A CHANGE OF THEIR OWN ASKED FOR AGAIN IS FOUND WHERE IT LANDED, though the session it
// is asked through is over: a new password ended it itself, and a first factor's was
// signed out meanwhile. The epoch answered is the one the first ask ended at, and
// another change through that session is refused and writes nothing.
//
// Mutations: refuse before the ledger is asked; let the change found be made.
func TestAnOwnChangeThatLandedIsFoundThoughItsSessionIsOver(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	d.admin, d.proof = d.colleague, d.password
	d.signInTo(func(in *iamdomain.SessionStart) { in.EnrolmentOnly = true })
	enrolling, restricted := d.asker(), d.lineage
	enrol := func(op string) (iamdomain.Ended, error) {
		return d.changes().EnrolAuthenticator(t.Context(), enrolling, iamdomain.AuthenticatorEnrolment{
			PersonID: d.admin, CredentialID: uuid.NewString(), SealedSeed: "sealed", Step: 7, OpID: op, Reason: "a case"})
	}
	d.signIn()
	changing, in := d.asker(), d.passwordOf(d.admin, d.proof)
	change := func(op string) (iamdomain.Ended, error) {
		in.OpID = op
		return d.changes().ChangePassword(t.Context(), changing, in)
	}
	for _, own := range []struct {
		name string
		make func(op string) (iamdomain.Ended, error)
		over func() error
	}{
		{"a first factor", enrol, func() error {
			_, err := d.node.IAMWriter().CloseSession(t.Context(), restricted, d.admin, "signed out", caseOp())
			return err
		}},
		{"a password", change, func() error { return nil }},
	} {
		op := caseOp()
		made, err := own.make(op)
		d.must(own.name, err)
		d.must("end the session of "+own.name, own.over())
		written := d.written()
		again, err := own.make(op)
		if err != nil || !durable(again.Result) || again.Result.Position != made.Result.Position || again.Epoch != made.Epoch {
			t.Errorf("%s asked for again = %+v, %v, want what the first ask made, %+v", own.name, again, err, made)
		}
		var refused *authz.Refused
		if _, err := own.make(caseOp()); !errors.As(err, &refused) || !refused.Over {
			t.Errorf("%s of another operation = %v, want it nobody's", own.name, err)
		}
		if n := written(); n != 0 {
			t.Errorf("%s asked for again wrote %d records", own.name, n)
		}
	}
}

// WHOEVER IS SIGNED OUT WHILE THEIR REQUEST IS UNDER WAY CHANGES NOTHING MORE OF THEIR
// OWN ON THIS NODE. The CONTROLS are each made through a session that stands, and a
// first factor through one that may only enrol.
//
// Mutations: write what the door let in; take one that may only enrol for nobody's.
func TestSomebodySignedOutMeanwhileChangesNothingOfTheirOwn(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	d.admin, d.proof = d.colleague, d.password
	through := func() *iamdomain.Writer {
		return d.node.OwnAccount(d.node.IAMWriter(), iam.Principal{ID: uuid.MustParse(d.colleague), Kind: iam.KindPerson,
			Login: "priya.shah", Seat: colleagueSeat, Stage: iam.StageActive, Via: iam.SessionName(d.lineage)}, serving)
	}
	d.signIn()
	gone := through()
	_, err := d.node.IAMWriter().CloseSession(t.Context(), d.lineage, d.admin, "signed out", caseOp())
	d.must("sign them out", err)
	d.signInTo(func(in *iamdomain.SessionStart) { in.EnrolmentOnly = true })
	enrolling := through()
	d.signIn()
	w, ctx := through(), t.Context()
	for _, change := range []struct {
		name string
		by   *iamdomain.Writer
		make func(*iamdomain.Writer) error
	}{
		{"an authenticator", enrolling, func(w *iamdomain.Writer) error {
			_, err := w.EnrolAuthenticator(ctx, iamdomain.AuthenticatorEnrolment{PersonID: d.admin, CredentialID: uuid.NewString(),
				SealedSeed: "sealed", Step: 7, OpID: caseOp(), Reason: "a case"})
			return err
		}},
		{"recovery codes", w, func(w *iamdomain.Writer) error {
			_, err := w.ReplaceRecoveryCodes(ctx, iamdomain.RecoveryCodes{PersonID: d.admin, CredentialID: uuid.NewString(),
				Verifiers: []string{"hash"}, OpID: caseOp(), Reason: "a case"})
			return err
		}},
		{"a link", w, func(w *iamdomain.Writer) error {
			_, err := w.SetIssuerLink(ctx, iamdomain.IssuerLinkEdit{PersonID: d.admin, Issuer: "blind", OpID: caseOp(),
				Reason: "a case"})
			return err
		}},
		{"a password", w, func(w *iamdomain.Writer) error {
			_, err := w.ChangeOwnPassword(ctx, d.passwordOf(d.admin, d.proof))
			return err
		}},
	} {
		written := d.written()
		var refused *authz.Refused
		if err := change.make(gone); !errors.As(err, &refused) || !refused.Over {
			t.Errorf("%s, signed out meanwhile = %v, want it nobody's", change.name, err)
		}
		if n := written(); n != 0 {
			t.Errorf("%s, signed out meanwhile, wrote %d records", change.name, n)
		}
		if err := change.make(change.by); err != nil {
			t.Errorf("%s = %v, want it made", change.name, err)
		}
	}
}

// THE TIME SOMEBODY TOOK AT THE ISSUER IS THEIRS: the step-up was asked for as they
// set out to link their account, and is judged as it stood then. One that had lapsed
// before they set out is refused. Mutation: judge it as it stands on their return.
func TestALinkIsJudgedOnTheStepUpItsPersonSetOutWith(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	d.admin, d.proof = d.colleague, d.password
	d.signIn()
	by := d.asker()
	by.StepUp = time.Nanosecond
	edit := iamdomain.IssuerLinkEdit{PersonID: d.admin, Issuer: "blind", OpID: caseOp(), Reason: "a case"}
	_, err := d.changes().LinkIssuer(t.Context(), by, edit)
	var refused *authz.Refused
	if !errors.As(err, &refused) || refused.Reason != authz.ReasonStepUp {
		t.Errorf("a link of somebody whose step-up had lapsed = %v, want it asked for again", err)
	}
	edit.Began = fleettime.StoredStarted(time.Unix(1, 0).UTC())
	if _, err := d.changes().LinkIssuer(t.Context(), by, edit); err != nil {
		t.Errorf("a link begun in time = %v, want it made", err)
	}
}

// A SESSION THAT MAY ONLY ENROL ENROLS A FIRST FACTOR AND NOTHING ELSE, by the rows'
// word for the session and not the asking node's: a question that says nothing of it
// still enrols none over a factor its person holds.
//
// Mutations: let it make any other change; take the asking node's word for it.
func TestASessionThatMayOnlyEnrolMakesOneChange(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	d.admin, d.proof = d.colleague, d.password
	d.signIn()
	whole := d.asker()
	d.signInTo(func(in *iamdomain.SessionStart) { in.EnrolmentOnly = true })
	changes := d.ownChanges(d.changes())
	for _, own := range changes[1:] {
		var refused *authz.Refused
		if err := own.make(d.asker(), d.admin); !errors.As(err, &refused) || !refused.Over {
			t.Errorf("%s through a session that may only enrol = %v, want it nobody's", own.name, err)
		}
	}
	enrol := changes[0]
	if err := enrol.make(d.asker(), d.admin); err != nil {
		t.Fatalf("their first authenticator = %v, want it enrolled", err)
	}
	if err := enrol.make(d.asker(), d.admin); !errors.Is(err, iamdomain.ErrFactorHeld) {
		t.Errorf("another over it = %v, want %v", err, iamdomain.ErrFactorHeld)
	}
	d.must("an authenticator in place of theirs, through a whole session", enrol.make(whole, d.admin))
}

// A PASSWORD CHANGED THROUGH ANOTHER NODE HOLDS HERE: on this node's own rows the
// person's other sessions are over, and the one opened for the new password is served.
// Mutation: hold nothing of it here.
func TestAPasswordChangedElsewhereEndsTheirOtherSessionsHere(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		own, changed := elsewhereFor(t, made{endOutcome(statelog.OutcomeApplied)})
		ended, err := own.ChangeOwnPassword(t.Context(), iamdomain.OwnPassword{PersonID: callerPerson, OpID: "op-1"})
		if err != nil || !durable(ended.Result) {
			t.Fatalf("the change = %+v, %v, want it to land", ended, err)
		}
		facts, over := liveCaller(50), changed.endedThrough.before(&ownRows{}, true)
		if err := over.session(callerLineage, callerPerson, &facts); err != nil {
			t.Fatal(err)
		}
		if row := session.Standing(openBearer, facts, nil).Row; row == session.RowValid {
			t.Error("a session they had before is served on this node's own rows")
		}
		replacement := openBearer
		replacement.Epoch = ended.Epoch
		facts.Session.Epoch = ended.Epoch
		if v := session.Standing(replacement, facts, nil); v.Row != session.RowValid {
			t.Errorf("the session opened for the new password = %s (%s), want it served", v.Row, v.Detail)
		}
	})
}

// elsewhereFor is a caller's own account on a node whose copy is out of service and
// whose router asks changes, beside that node.
func elsewhereFor(t *testing.T, changes estate.PeopleChanger) (OwnAccountElsewhere, *Engine) {
	t.Helper()
	served := &directoryCopy{}
	served.changeBy(changes)
	served.listBy(listed{through: peopleThrough(50)})
	e := statelessWithDirectory(t, served)
	return OwnAccountElsewhere{pages: PeopleWriter{engine: e, rows: listed{through: peopleThrough(40)},
		caller: iam.Principal{ID: uuid.MustParse(callerPerson), Kind: iam.KindPerson,
			Via: iam.SessionName(callerLineage)},
		settings: func(context.Context) auth.LineageSettings { return auth.LineageSettings{Admin: iam.AdminServe} },
		out:      func(context.Context) bool { return true }}}, e
}

// A TOKEN IS MADE THROUGH ANOTHER NODE FOR ONESELF, never for somebody else, and never on
// this node's own copy while that is out of service: with nobody to ask nothing is written.
// Mutations: let an administrator make a person's; fall back to the own writer.
func TestATokenOfAPersonsIsMadeElsewhereByThemAlone(t *testing.T) {
	t.Parallel()
	d := newDirectoryOfTwo(t)
	written := d.written()
	mint := func(w PeopleWriter, in iamdomain.TokenMint) (minted iamdomain.TokenMinted, err error) {
		_, err = untilAnswered(func() (statelog.Result, error) {
			minted, err = w.MintToken(t.Context(), in)
			return minted.Result, err
		})
		return minted, err
	}
	if _, err := mint(d.pages(false, nil), d.tokenOf(d.colleague)); !errors.Is(err, iamdomain.ErrRefused) {
		t.Errorf("a token for somebody else = %v, want %v", err, iamdomain.ErrRefused)
	}
	if _, err := mint(d.pages(true, nil), d.tokenOf(d.admin)); !errors.Is(err, statelog.ErrUnavailable) {
		t.Errorf("a token with nobody to ask = %v, want %v", err, statelog.ErrUnavailable)
	}
	if n := written(); n != 0 {
		t.Errorf("tokens that nobody may make here wrote %d records", n)
	}
	in := d.tokenOf(d.admin)
	if minted, err := mint(d.pages(false, nil), in); err != nil || !durable(minted.Result) {
		t.Fatalf("their own token = %+v, %v, want it made", minted, err)
	}
	held, err := d.node.IAM().MachineToken(t.Context(), in.ID)
	if err != nil || !held.Found || held.Owner.Login != "dana.founder" {
		t.Errorf("the directory holds %+v (%v), want the token theirs", held, err)
	}
}
