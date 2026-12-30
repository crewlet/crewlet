package iamdomain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE DECIDES: what a caller asks this domain to do. Each takes ONE snapshot,
// forms its expectation inside it and lets the broker arbitrate; every rule
// runs inside that snapshot, since another writer changes the state concurrently.

// Unique is one of the four values the directory keeps to one holder: a
// person's address, their login, their seat and their issuer link.
//
// Its own type, not seal.go's [Field]: a refusal naming a holder is about
// uniqueness, never sealing.
type Unique string

// The four unique values.
const (
	UniqueEmail  Unique = "email"
	UniqueLogin  Unique = "login"
	UniqueSeat   Unique = "seat"
	UniqueIssuer Unique = "issuer"
)

// ErrTaken reports an address, a login or a seat somebody else holds.
//
// It NAMES THE HOLDER, so the refusal is actionable rather than retried. A
// surface decides how much to show: an administrator is told who, an
// invitation link's holder only that it is taken.
type ErrTaken struct {
	// Field is which value is taken.
	Field Unique

	// Value is the login or seat in the clear, or an address's BLIND: this
	// package never holds an address in the clear.
	Value string

	// Person is who holds it, or empty where an open invitation does.
	Person string

	// Invitation is the open invitation holding the value, or empty. It holds an
	// ADDRESS and a SEAT until redeemed, cancelled or aged out
	// ([heldByInvitation]); the remedy branches on Field: an address is the
	// invitee's, a seat the chart's.
	Invitation string
}

func (e *ErrTaken) Error() string {
	if e.Invitation != "" {
		return fmt.Sprintf("iamdomain: the %s %s is held by open invitation %s",
			e.Field, e.Value, e.Invitation)
	}
	return fmt.Sprintf("iamdomain: the %s %s is held by person %s", e.Field,
		e.Value, e.Person)
}

// THE TWO ENROLMENTS: an administrator's create ([Writer.Create]) and an
// invitation's redemption ([Writer.Redeem]). Both create somebody WHOLE in ONE
// [OpEnrol] record formed by one decide ([Writer.enrol]) that refuses any value
// somebody else holds ([ErrTaken]), so a refusal leaves nothing half-made. Two
// verbs because they differ in seat rule, what holds a value against them, the
// credential and the answer. Every person lands on a human seat (package doc).
// A create confers only what its caller holds ([Writer.MayConfer]), the Tier A
// token included; a redemption, whose writer holds admin, only what its
// invitation carries ([Writer.redeemable]).

// Create creates a person or a service account WHOLE in ONE directory record,
// on an administrator's authority, and for a PERSON issues their first
// password link in it, shown once to the administrator, who holds every grant
// it opens ([Writer.MayConfer]). The seat is refused where a person or an open
// invitation holds it ([heldByInvitation]).
// The link is a `reset` credential ([MethodReset]) stamped with the snapshot's
// counters and derived from the person under the company's key, not minted, so
// a ledger-answered retry, which never reruns the decide, gets the link the
// first attempt issued ([Writer.firstLinkAs]). A service account gets none.
// [Creation.PersonID] is [CreatedPersonID] of the operation key, so a create
// reaching somebody who exists is [ErrOperationReused], never a rewrite.
func (w *Writer) Create(ctx context.Context, in Creation) (Created, error) {
	sealed, link, err := w.SealCreation(ctx, in)
	if err != nil {
		return Created{}, err
	}
	done, err := w.CreateSealed(ctx, sealed)
	return done.With(link), err
}

// SealedCreation is a create as its record is formed from it: plain values, with
// no address, name or link secret in the clear, so another node's rows can decide
// it ([Writer.CreateSealed]).
type SealedCreation struct {
	PersonID string
	Kind     iam.Kind
	Stage    iam.Stage

	NameSealed  string
	EmailSealed string
	EmailBlind  string

	Login  string
	Seat   string
	Grants []iam.Grant

	// Link is the first password link's credential, nil for a service account.
	Link *Credential

	OpID   string
	Reason string
}

// SealCreation is everything of a create that takes the company's keys and none
// of its rows, and the link whose secret only this caller learns ([Writer.Create]
// is it and [Writer.CreateSealed]).
func (w *Writer) SealCreation(ctx context.Context, in Creation) (
	SealedCreation, *PasswordLink, error) {

	none := SealedCreation{}
	if err := w.mayAdminister(OpEnrol); err != nil {
		return none, nil, err
	}
	if err := in.validate(w.Fleet); err != nil {
		return none, nil, err
	}
	// The writer's own authority reads nothing, so it is asked first.
	if err := w.MayConfer(nil, in.Grants); err != nil {
		return none, nil, err
	}
	// THE SEAT BEFORE THE BLIND: the blind may MINT the company's key, and a
	// refused create must refuse with the seat's remedy, having minted nothing.
	var (
		seat string
		err  error
	)
	if in.Seat != "" {
		if seat, err = w.humanSeat(ctx, in.Seat); err != nil {
			return none, nil, err
		}
	}
	blinder, blind, err := w.enrolmentBlind(ctx, in.Email)
	if err != nil {
		return none, nil, err
	}
	sealed := SealedCreation{
		PersonID: in.PersonID, Kind: in.Kind, Stage: in.Stage, EmailBlind: blind,
		Login: in.Login, Seat: seat, Grants: in.Grants, OpID: in.OpID, Reason: in.Reason,
	}
	var link *PasswordLink
	if in.Kind == iam.KindPerson {
		// A person always has an address ([Creation.validate]), so its blinder
		// derives the link.
		if link, err = firstPasswordLink(blinder, in.PersonID, in.LinkExpiresAt); err != nil {
			return none, nil, err
		}
		sealed.Link = &Credential{
			V: DocumentVersion, ID: link.Credential, Method: MethodReset,
			Verifier:  credential.ResetVerifier(link.Credential, link.Secret),
			ExpiresAt: link.ExpiresAt,
		}
	}
	if sealed.NameSealed, sealed.EmailSealed, err = w.sealPerson(in.PersonID,
		in.Name, in.Email); err != nil {
		return none, nil, err
	}
	return sealed, link, nil
}

// CreatedSealed is what a sealed create came to.
type CreatedSealed struct {
	statelog.Result

	// LinkExpiresAt is when the first password link stops opening, zero where
	// there is no link to show: [Created.Link] is nil then.
	LinkExpiresAt fleettime.Deadline

	// LinkClosed is [Created.LinkClosed].
	LinkClosed bool
}

// With is the create's answer to whoever sealed it, who alone holds link.
func (c CreatedSealed) With(link *PasswordLink) Created {
	created := Created{Result: c.Result, LinkClosed: c.LinkClosed}
	if link != nil && !c.LinkExpiresAt.IsZero() {
		shown := *link
		shown.ExpiresAt = c.LinkExpiresAt
		created.Link = &shown
	}
	return created
}

// CreateSealed decides a sealed create on the rows and publishes its record. WHAT
// THE WRITER MAY GIVE IS ASKED AGAIN: another node may have sealed it, for a party
// its own rows let.
func (w *Writer) CreateSealed(ctx context.Context, in SealedCreation) (CreatedSealed, error) {
	if err := w.mayAdminister(OpEnrol); err != nil {
		return CreatedSealed{}, err
	}
	if err := w.MayConfer(nil, in.Grants); err != nil {
		return CreatedSealed{}, err
	}
	var (
		credentials []Credential
		limit       *int
		err         error
	)
	if in.Link != nil {
		credentials = []Credential{*in.Link}
	}
	if in.Kind == iam.KindPerson {
		if limit, err = w.limitOfPeople(ctx); err != nil {
			return CreatedSealed{}, err
		}
	}
	result, _, err := w.enrol(ctx, enrolment{
		personID: in.PersonID, kind: in.Kind, stage: in.Stage,
		nameSealed: in.NameSealed, emailSealed: in.EmailSealed, blind: in.EmailBlind,
		login: in.Login, seat: in.Seat,
		credentials: credentials, grants: in.Grants,
		opID: in.OpID, reason: in.Reason, peopleLimit: limit,
	})
	switch {
	case err != nil || result.Outcome == statelog.OutcomeUnknown || in.Link == nil:
		// No link beside an outcome nobody can confirm: it may open no person,
		// and the same key's retry derives it again.
		return CreatedSealed{Result: result}, err
	case result.Collapsed:
		return w.firstLinkAs(ctx, result, in.PersonID, *in.Link)
	}
	return CreatedSealed{Result: result, LinkExpiresAt: in.Link.ExpiresAt}, nil
}

// firstPasswordLink is the first password link a created person's record
// carries, derived from them under the company's key.
func firstPasswordLink(blinder *Blinder, personID string,
	expires fleettime.Deadline) (*PasswordLink, error) {

	id, err := blinder.PasswordLinkID(personID)
	if err != nil {
		return nil, err
	}
	secret, err := blinder.PasswordLinkSecret(id)
	if err != nil {
		return nil, err
	}
	return &PasswordLink{Credential: id, Secret: secret, ExpiresAt: expires}, nil
}

// firstLinkAs reads back the first password link after the ledger answered a
// create's retry ([statelog.Result.Collapsed]): the decide never ran, so the
// rows are asked what the spend path asks ([ResetRow.Opens]), by the verifier:
//
//   - it opens: the link with its stored expiry;
//   - it no longer does (spent, revoked, ended, aged out, person removed):
//     [Created.LinkClosed], the remedy being a reset link;
//   - this node has not applied the create: [NotReadBack]. Applied with no row
//     is the removal arm, since only a removal deletes the row.
func (w *Writer) firstLinkAs(ctx context.Context, result statelog.Result,
	personID string, link Credential) (CreatedSealed, error) {

	person, counters, found, err := w.personNow(ctx, personID)
	row := ResetOf(person, link.ID, counters)
	switch {
	case err != nil:
		return CreatedSealed{Result: result}, err
	case !found && result.Outcome != statelog.OutcomeApplied:
		return CreatedSealed{Result: result}, &NotReadBack{Result: result}
	case found && row.stands(w.Fleet) && row.Verifier == link.Verifier:
		return CreatedSealed{Result: result, LinkExpiresAt: row.ExpiresAt}, nil
	}
	return CreatedSealed{Result: result, LinkClosed: true}, nil
}

// personNow reads a person and their counters outside a decide, false for no row.
func (w *Writer) personNow(ctx context.Context, personID string) (Person, Counters, bool, error) {
	var (
		person   Person
		counters Counters
		found    bool
	)
	err := w.db.Read(ctx, func(tx *sql.Tx) error {
		found = false
		var err error
		switch person, err = heldPerson(ctx, tx, personID); {
		case errors.Is(err, ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		found = true
		counters, err = countersOf(ctx, tx, personID)
		return err
	})
	return person, counters, found, err
}

// landedAs reads back the credential a write added, after the ledger answered a repeat
// of it ([statelog.Result.Collapsed]), by its id and its verifier, since only who holds
// the value has both. One that stands is the write's whole answer. One that doesn't any
// more, or is gone, is [ErrEndedSince]; what this node can't say of it, [ErrCollapsed].
func (w *Writer) landedAs(ctx context.Context, result statelog.Result, personID string,
	made Credential) (Credential, error) {

	person, counters, _, err := w.personNow(ctx, personID)
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %w", ErrCollapsed, err)
	}
	for _, c := range person.Credentials {
		if c.ID != made.ID {
			continue
		}
		if c.Method != made.Method || c.Verifier != made.Verifier {
			return Credential{}, ErrCollapsed
		}
		if _, over := lapsedAt(c, w.Fleet, counters); over {
			return Credential{}, ErrEndedSince
		}
		return c, nil
	}
	if result.Outcome != statelog.OutcomeApplied {
		return Credential{}, ErrCollapsed // the record may not be in these rows yet
	}
	return Credential{}, ErrEndedSince
}

// Creation is what an administrator's create needs.
type Creation struct {
	// PersonID is [CreatedPersonID] of the operation key, so a retry names the
	// same person. A uuid7: the first link is derived at its instant
	// ([Blinder.PasswordLinkID]).
	PersonID string

	// Kind is a person or a machine — a service account.
	Kind iam.Kind

	// Stage is where the principal lands; a PERSON's is [iam.StageActive] only
	// ([Creation.validate]).
	Stage iam.Stage

	// Name and Email are CLEARTEXT here and nowhere after: sealed before the
	// record is formed. A person's address is REQUIRED (the interactive login
	// key); a service account's is optional.
	Name  string
	Email string

	// Login is REQUIRED, in the kind's grammar: a person's dotted, a machine's
	// coloned.
	Login string

	Grants []iam.Grant

	// Seat is the HUMAN seat the principal is bound to, by its handle
	// (ADR-0013): REQUIRED for a person ([ErrSeatRequired]), optional for a
	// service account.
	Seat string

	// LinkExpiresAt is when a person's first password link stops opening:
	// REQUIRED and not yet passed on the fleet's time for a person (a zero
	// would mean `never`), refused for a service account. The surface mints
	// it off [credential.EnrolmentLinkLifetime] ([fleettime.Clock.DeadlineIn]).
	LinkExpiresAt fleettime.Deadline

	// OpID is the record's operation id in the state log's grammar; see
	// [Redemption.OpID].
	OpID   string
	Reason string
}

// Created is what a create answers.
type Created struct {
	statelog.Result

	// Link is the created PERSON's first password link, on a landing or a
	// ledger-answered retry while it still opens; nil otherwise. Shown once and
	// kept nowhere: the estate holds only its verifier.
	Link *PasswordLink

	// LinkClosed says a retry found the link no longer opens
	// ([Writer.firstLinkAs]): the caller hands on a reset link.
	LinkClosed bool
}

// PasswordLink is a created person's first password link: the `reset`
// credential's id and its secret, which a surface joins as `<id>.<secret>`.
type PasswordLink struct {
	// Credential is the link's credential id ([Blinder.PasswordLinkID]).
	Credential string

	// Secret opens it ([Blinder.PasswordLinkSecret]); the estate keeps only
	// [credential.ResetVerifier] of it.
	Secret string

	// ExpiresAt is when it stops opening, on the fleet's time.
	ExpiresAt fleettime.Deadline
}

// validate refuses a create that could not land, before anything is sealed,
// blinded or read. The seat and link come after findability and the login
// grammar, whose refusals name the field typed wrong.
func (in Creation) validate(fleet fleettime.Clock) error {
	if err := validateEnrolment(enrolment{
		personID: in.PersonID, kind: in.Kind, stage: in.Stage,
		name: in.Name, email: in.Email, login: in.Login, grants: in.Grants,
		opID: in.OpID, reason: in.Reason,
	}); err != nil {
		return err
	}
	switch {
	case in.Kind == iam.KindPerson && in.Seat == "":
		return fmt.Errorf("%w: creating person %s names no seat — create them "+
			"on the human seat they will hold", ErrSeatRequired, in.Login)
	case in.Kind == iam.KindPerson && in.Stage != iam.StageActive:
		// ACTIVE FROM THE MOMENT IT LANDS: under a stage that may not act the
		// link opens nothing, and one it cannot open ([ResetStages]) would
		// answer a retry with [Created.LinkClosed] where the first got a link.
		return fmt.Errorf("%w: a new person starts as %s, not %q. Add them, "+
			"then change their stage", ErrInvalid, iam.StageActive,
			in.Stage)
	case in.Kind == iam.KindMachine && !in.LinkExpiresAt.IsZero():
		return fmt.Errorf("%w: a service account has no password, so leave "+
			"out the link expiry",
			ErrInvalid)
	case in.Kind == iam.KindPerson && in.LinkExpiresAt.IsZero():
		return fmt.Errorf("%w: a new person's password link "+
			"needs an expiry date",
			ErrInvalid)
	case in.Kind == iam.KindPerson && in.LinkExpiresAt.Passed(fleet):
		return fmt.Errorf("%w: the password link's expiry date %s "+
			"has already passed", ErrInvalid,
			in.LinkExpiresAt.Shown().Format(time.RFC3339))
	}
	return nil
}

// Redeem creates the person an invitation was issued for, binding the seat it
// names and spending its link, in ONE directory record.
//
// The invitation is the authority: its grants, seat and link secret are
// checked in the record's snapshot ([Writer.redeemable]), and the trail names
// its issuer as deciding the grants. The seat must still be a human seat of the
// running company; that refusal is the link's ([ErrRefused]), its remedy a new
// invitation. Only a PERSON holds the seat against it: an older open
// invitation on the same seat must not deadlock both. A retry answered from
// the ledger is refused as a link already used ([Writer.enrol]).
func (w *Writer) Redeem(ctx context.Context, in Redemption) (Redeemed, error) {
	if err := w.mayAdminister(OpEnrol); err != nil {
		return Redeemed{}, err
	}
	if err := in.validate(); err != nil {
		return Redeemed{}, err
	}
	_, blind, err := w.enrolmentBlind(ctx, in.Email)
	if err != nil {
		return Redeemed{}, err
	}
	seat, err := w.humanSeat(ctx, in.Seat)
	switch {
	case errors.Is(err, ErrNoCompany):
		// The seat was checked against a company at issue, so a node running
		// none has not applied it yet. Never "create a company first": that is
		// advice to an administrator.
		return Redeemed{}, fmt.Errorf("%w: this invitation is for "+
			"seat %q, and this node has no company yet. Try again shortly "+
			"(%v)", statelog.ErrUnavailable, in.Seat, err)
	case errors.Is(err, statelog.ErrUnavailable):
		return Redeemed{}, err
	case err != nil:
		// The link's refusal alone: wrapping the seat check's error would tell
		// the invitee they sent a bad request.
		return Redeemed{}, forbidden("this invitation is for a "+
			"seat that's no longer available").about("invitation %s: %v",
			in.Invitation, err)
	}
	var credentials []Credential
	if in.Issuer == "" {
		credentials = []Credential{in.Password}
	}
	sealedName, sealedEmail, err := w.sealPerson(in.PersonID, in.Name, in.Email)
	if err != nil {
		return Redeemed{}, err
	}
	result, at, err := w.enrol(ctx, enrolment{
		personID: in.PersonID, kind: iam.KindPerson, stage: in.Stage,
		nameSealed: sealedName, emailSealed: sealedEmail, blind: blind,
		login: in.Login, seat: seat, issuer: in.Issuer,
		credentials: credentials, grants: in.Grants,
		invitation: in.Invitation, invitationSecret: in.InvitationSecret,
		opID: in.OpID, reason: in.Reason,
	})
	return Redeemed{Result: result, At: at}, err
}

// Redeemed is what a redemption answers.
type Redeemed struct {
	statelog.Result

	// At is the counters its record was decided at: where an issuer's word
	// that redeemed it stands ([SessionProof.VouchedAt]).
	At Counters
}

// Redemption is what redeeming an invitation needs.
type Redemption struct {
	// PersonID is minted per ATTEMPT, a uuid7: a refused attempt published
	// nothing, and the spent link keeps it single-use.
	PersonID string

	Stage iam.Stage

	// Name and Email are CLEARTEXT here and nowhere after. Email is the address
	// the invitation was issued to; the record refuses any other (holding
	// somebody's link is not holding their address).
	Name  string
	Email string

	// Login is the one the invitee chose: dotted, a person's grammar.
	Login string

	// Password is the ONE credential a redemption carries: the chosen
	// password's digest, sealed as this person's and this credential's
	// ([MethodPassword]). Nothing the invitee presented could vouch for any
	// other. Empty for a redemption through the issuer.
	Password Credential

	// Issuer is the issuer link a redemption through the issuer enrols the
	// person holding ([Blinder.IssuerSubject]), INSTEAD of a password: the
	// surface verified the issuer's address equals the invitation's. A
	// redemption carries exactly one of the two (ADR-0185).
	Issuer string

	// Grants and Seat are what the invitation carries; the record refuses
	// anything else ([Writer.redeemable]).
	Grants []iam.Grant
	Seat   string

	// Invitation is the id of the invitation this redeems.
	Invitation string

	// InvitationSecret is the secret the link carries beside its id
	// ([Blinder.InvitationSecret]), REQUIRED: the id is in every snapshot,
	// backup and proxy log, and more than the route can publish a record, so
	// the record checks it against the verifier in its own snapshot.
	InvitationSecret string

	// OpID is the record's operation id, in the state log's grammar
	// ([statelog.NewOpID], [statelog.DeriveOpID]): the ledger vouches for a
	// retry by its instant, so an id outside it reads as minted at the epoch
	// and, once the ledger loses a row, every retry answers `unknown`.
	OpID   string
	Reason string
}

// validate refuses a redemption that could not land, before anything is
// sealed, blinded or read.
func (in Redemption) validate() error {
	switch {
	case in.Invitation == "":
		return errors.New("iamdomain: a redemption names the invitation it " +
			"redeems")
	case in.Email == "":
		return fmt.Errorf("%w: redeeming an invitation enrols the address it "+
			"was issued to, and this redemption names none", ErrNotFindable)
	case in.InvitationSecret == "":
		// Refused, not invalid: the remedy is a new link, as for any dead one.
		return forbidden("this invitation needs the full link, not just "+
			"its id").about("invitation %s", in.Invitation)
	case in.Seat == "":
		// A caller's fault: every invitation holds a seat ([Writer.Invite]), and
		// [ErrSeatRequired] would ask the invitee for a field they lack.
		return fmt.Errorf("%w: redeeming an invitation binds the human seat "+
			"it holds, and this redemption names none", ErrInvalid)
	case in.Issuer != "" && (in.Password.ID != "" || in.Password.Verifier != ""):
		return fmt.Errorf("%w: a redemption through the issuer carries no "+
			"password", ErrInvalid)
	case in.Issuer == "" && (in.Password.Method != MethodPassword ||
		in.Password.ID == "" || !secrets.IsEnvelope(in.Password.Verifier)):
		return fmt.Errorf("%w: a redemption carries the password the invitee "+
			"chose, as a %s credential with an id and a sealed digest, and "+
			"nothing else", ErrInvalid, MethodPassword)
	}
	return validateEnrolment(enrolment{
		personID: in.PersonID, kind: iam.KindPerson, stage: in.Stage,
		name: in.Name, email: in.Email, login: in.Login, grants: in.Grants,
		opID: in.OpID, reason: in.Reason,
	})
}

// enrolment is one [OpEnrol] record's inputs. invitation is empty for a create:
// the one field telling the decide's two authorities apart.
type enrolment struct {
	personID         string
	kind             iam.Kind
	stage            iam.Stage
	name, email      string // in the clear, for [validateEnrolment] alone
	nameSealed       string
	emailSealed      string
	blind            string
	login, seat      string
	issuer           string
	credentials      []Credential
	grants           []iam.Grant
	invitation       string
	invitationSecret string
	opID, reason     string
	// peopleLimit bounds a create; a redemption adds nobody an invitation
	// did not already count.
	peopleLimit *int
}

// enrolmentBlind is the company's blinder and an address's blind, once this
// writer holds a keyring and, for an address, the blind-index key. No address
// is no blinder and no blind.
func (w *Writer) enrolmentBlind(ctx context.Context, email string) (
	*Blinder, string, error) {

	if w.sealer == nil || (email != "" && w.blinds == nil) {
		return nil, "", fmt.Errorf("iamdomain: this node can't add "+
			"people: it has %s", w.missingKeys())
	}
	if email == "" {
		return nil, "", nil
	}
	blinder, err := w.blinds.Blinder(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("iamdomain: this node cannot derive the "+
			"blind an address is compared by: %w", err)
	}
	blind, err := blinder.Email(email)
	if err != nil {
		return nil, "", err
	}
	return blinder, blind, nil
}

// sealPerson is a person's name and address sealed as theirs, the address empty
// where they have none. A machine has no mailbox, but its name (`Release
// pipeline, raised by Dana`) can name a person, and a removal erases it.
func (w *Writer) sealPerson(personID, name, email string) (
	sealedName, sealedEmail string, err error) {

	if sealedName, err = w.sealer.Seal(personID, FieldName, name); err != nil || email == "" {
		return sealedName, "", err
	}
	sealedEmail, err = w.sealer.Seal(personID, FieldEmail, email)
	return sealedName, sealedEmail, err
}

// enrol publishes one enrolment: the decide both verbs share, and the one
// place an [OpEnrol] record is formed.
//
// Everything a snapshot decides is formed inside the decide, which may run
// more than once, including the COUNTERS a credential is stamped with
// ([stampIssued]): a first link is ended by any move of its person's epoch or
// the session generation after its issue ([Credential.EndedBy]), so stamped
// zero it would end at the first company-wide invalidation. Sealing is the
// caller's ([Writer.sealPerson]): it reads no snapshot, and inside the decide it
// would draw a fresh nonce on every run.
func (w *Writer) enrol(ctx context.Context, e enrolment) (statelog.Result, Counters, error) {
	// THE SCOPE: the new person's bucket, every leaver whose tombstone the
	// seat's bind stamps, and for a redemption its invitation's address bucket.
	scopeOf := func(ctx context.Context, tx *sql.Tx) (_ ScopeSet, err error) {
		buckets := []Bucket{BucketOf(e.personID)}
		var leavers []string
		if e.seat != "" {
			if leavers, err = leaversOf(ctx, tx, e.seat); err != nil {
				return ScopeSet{}, err
			}
		}
		for _, leaver := range leavers {
			buckets = append(buckets, BucketOf(leaver))
		}
		if e.invitation != "" {
			buckets = append(buckets, BucketOf(e.blind))
		}
		return BucketScope(buckets...), nil
	}
	// WHO DECIDED WHAT IT CONFERS: this writer's party for a create, the
	// invitation's issuer for a redemption ([Writer.redeemable]), never the
	// redeemer.
	decidedBy, decidedVia := w.Actor, w.OperatorID
	// THE LAST RUN'S COUNTERS, which the landed record was decided at.
	var at Counters
	decide := func(tx *sql.Tx) (_ []byte, err error) {
		if err = wholeDirectory(ctx, tx); err != nil {
			return nil, err
		}
		if e.invitation != "" {
			// The one read of the invitation that decides. The redemption
			// acted through none of its issuer's credentials.
			decidedVia = ""
			decidedBy, err = w.redeemable(ctx, tx, e)
		} else {
			err = w.createsNobodyTwice(ctx, tx, e)
		}
		if err != nil {
			return nil, err
		}
		if err = peopleWithin(ctx, tx, e.peopleLimit, e.personID, w.Fleet); err != nil {
			return nil, err
		}
		if e.blind != "" {
			if err = taken(ctx, tx, UniqueEmail, e.blind, e.personID); err != nil {
				return nil, err
			}
			// AN OPEN INVITATION HOLDS ITS ADDRESS against a create. A
			// redemption IS that invitation ([Writer.redeemable]).
			if e.invitation == "" {
				if err = heldByInvitation(ctx, tx, UniqueEmail, e.blind, w.Fleet); err != nil {
					return nil, err
				}
			}
		}
		if err = taken(ctx, tx, UniqueLogin, e.login, e.personID); err != nil {
			return nil, err
		}
		if e.issuer != "" {
			if err = taken(ctx, tx, UniqueIssuer, e.issuer, e.personID); err != nil {
				return nil, err
			}
		}
		if e.seat != "" {
			if err = taken(ctx, tx, UniqueSeat, e.seat, e.personID); err != nil {
				return nil, err
			}
			// AND ITS SEAT. A redemption is held to persons alone: asked of
			// both invitations, each link would refuse the other.
			if e.invitation == "" {
				if err = heldByInvitation(ctx, tx, UniqueSeat, e.seat, w.Fleet); err != nil {
					return nil, err
				}
			}
		}
		if at, err = countersOf(ctx, tx, e.personID); err != nil {
			return nil, err
		}
		return EncodeEnrolled(Enrolled{
			V: DocumentVersion,
			Person: Person{
				V: DocumentVersion, Kind: e.kind, Stage: e.stage,
				NameSealed: e.nameSealed, EmailSealed: e.emailSealed,
				Credentials: stampIssued(nil, e.credentials, at),
				Grants:      e.grants,
			},
			Holds: Identifiers{EmailBlind: e.blind, Login: e.login,
				SeatID: e.seat, Issuer: e.issuer},
			Invitation: e.invitation,
		})
	}
	result, err := w.publishDirectory(ctx, OpEnrol, e.personID, e.opID,
		e.reason, scopeOf, decide)
	if err == nil && result.Collapsed && e.invitation != "" {
		// A REDEMPTION COLLAPSED INTO A COPY THIS CALL CANNOT PROVE ITS OWN IS
		// A LINK ALREADY USED: the ledger answers before the decide, so its
		// spent-link refusal is made here. Answered as landed, it would open a
		// session for whoever holds the link, past any second factor enrolled
		// since.
		return statelog.Result{}, Counters{}, e.alreadyEnrolled()
	}
	// An enrolment conferring anything is a grant change from nothing,
	// announced by whoever decided it.
	if added, _ := grantDelta(nil, e.grants); len(added) > 0 {
		w.announce(ctx, result, err, types.IAMGrantsChanged{
			Person: e.personID, Added: added, By: decidedBy,
			OperatorID: decidedVia, Version: result.Position.Packed(),
		})
	}
	return result, at, err
}

// createsNobodyTwice refuses a create of a person who already exists: the
// person derives from the operation key ([CreatedPersonID]), so reaching an
// existing one is a second request under one key that would rewrite them
// ([ErrOperationReused]).
//
// The create's own retry never gets here: the ledger answers before any decide
// ([statelog.Snap.Held]), and where it lost the row this refusal becomes
// `unknown` ([statelog.Result.Unvouched]). A redemption needs no guard: its
// person is fresh per attempt and the link keeps it single-use.
func (w *Writer) createsNobodyTwice(ctx context.Context, tx *sql.Tx,
	e enrolment) error {

	enrolled, err := isEnrolled(ctx, tx, e.personID)
	if err != nil || !enrolled {
		return err
	}
	return e.alreadyEnrolled()
}

// alreadyEnrolled is the refusal when what an enrolment would create exists,
// in the terms of its authority: a REDEMPTION's link has been used; an
// ADMINISTRATOR's key already names somebody, and a new person takes a new key.
func (e *enrolment) alreadyEnrolled() error {
	if e.invitation != "" {
		return forbidden("this invitation has already been used").
			about("invitation %s", e.invitation)
	}
	// Names neither person nor request: the person derives from the key.
	return fmt.Errorf("%w: it already added somebody. Use a new key to add "+
		"someone new", ErrOperationReused)
}

// isEnrolled reports whether a person row exists, in a decide's snapshot.
func isEnrolled(ctx context.Context, tx *sql.Tx, personID string) (bool, error) {
	var enrolled bool
	if err := tx.QueryRowContext(ctx, enrolledStatement, personID).
		Scan(&enrolled); err != nil {
		return false, fmt.Errorf("iamdomain: read whether %s is enrolled: %w",
			personID, err)
	}
	return enrolled, nil
}

// enrolledStatement is whether a row holds one person's key.
const enrolledStatement = `SELECT EXISTS(SELECT 1 FROM iam_people WHERE id = ?)`

// invitationStateStatement is one invitation's address, deadline, redemption
// and document, by its key: what a redemption is judged against
// ([Writer.redeemable]) and what a retried issue compares its terms with
// ([Writer.issuedBefore]).
const invitationStateStatement = `
	SELECT email_blind, expires_at, redeemed_at, document
	  FROM iam_invites WHERE id = ?`

// validateEnrolment is the validation a create and a redemption share: ids,
// kind, stage, bounds, findability and the login grammar, naming the field an
// enrolment is refused for. [Writer.record] still checks every reason.
func validateEnrolment(e enrolment) error {
	switch {
	case e.personID == "":
		return errors.New("iamdomain: an enrolment needs the person id it is " +
			"creating")
	case e.opID == "":
		return errors.New("iamdomain: an enrolment needs an operation id — " +
			"without a stable one a retry cannot tell whether it already landed")
	case e.kind != iam.KindPerson && e.kind != iam.KindMachine:
		// The directory holds people and machines only: a seat is the chart's
		// and the engine the node, so a row of either would be a second
		// answer to who they are.
		return fmt.Errorf("%w: %q isn't a kind (use %s or %s)",
			ErrNotEnrollable, e.kind, iam.KindPerson, iam.KindMachine)
	case !e.stage.Valid():
		return fmt.Errorf("%w: %q is not an enrolment stage", ErrInvalid, e.stage)
	case len(e.name) > MaxName:
		return fmt.Errorf("%w: the name is %d bytes, and the limit is %d",
			ErrInvalid, len(e.name), MaxName)
	case len(e.email) > MaxAddress:
		return fmt.Errorf("%w: the email address is %d bytes, "+
			"and the limit is %d", ErrInvalid, len(e.email), MaxAddress)
	case len(e.reason) > MaxReason:
		return fmt.Errorf("%w: the reason is %d bytes, and the limit is %d. "+
			"Keep it to a short label", ErrInvalid, len(e.reason), MaxReason)
	case e.kind == iam.KindPerson && iam.NormalizeEmail(e.email) == "":
		// Judged on what it folds to, which is what finds them.
		return fmt.Errorf("%w: a person needs an email address to sign in",
			ErrNotFindable)
	case e.kind == iam.KindMachine && e.login == "":
		// A machine needs no address but must be FINDABLE: an unnamed row is
		// a credential holder nobody can list, revoke or audit.
		return fmt.Errorf("%w: a %s needs a login", ErrNotFindable, e.kind)
	case e.login == "":
		// A PERSON NEEDS ONE TOO: without one they are recorded as
		// `anonymous` and fail [iam.Principal.Validate].
		return fmt.Errorf("%w: a person needs a login: lowercase words "+
			"joined by dots, like jane.doe", ErrInvalidLogin)
	}
	return loginFits(e.kind, e.login)
}

// redeemable refuses an enrolment its invitation does not cover, in the
// record's snapshot: a grant it did not carry, an address it was not issued to,
// a seat it did not bind, a link spent or aged out. It answers who issued it,
// who decided what the redemption confers.
//
// The fleet's time decides expiry, at its earliest, as [heldByInvitation]'s
// bound does. A zero expiry is AGED OUT, never open for ever: no writer forms
// one, and the address hold and the listing read it as closed too.
func (w *Writer) redeemable(ctx context.Context, tx *sql.Tx,
	e enrolment) (string, error) {

	var (
		held           string
		expires, spent int64
		document       []byte
	)
	err := tx.QueryRowContext(ctx, invitationStateStatement, e.invitation).
		Scan(&held, &expires, &spent, &document)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", forbidden("this node doesn't have this invitation").
			about("invitation %s", e.invitation)
	case err != nil:
		return "", fmt.Errorf("iamdomain: read invitation %s: %w", e.invitation, err)
	}
	invitation, err := DecodeInvitation(document)
	if err != nil {
		return "", fmt.Errorf("iamdomain: open invitation %s: %w", e.invitation, err)
	}
	switch {
	case !invitationAdmits(invitation.Verifier, e.invitationSecret):
		// The secret is asked here because more than the route can publish a
		// record, and the id is in every snapshot and proxy log. No verifier
		// admits nobody.
		return "", forbidden("that isn't this invitation's link").
			about("invitation %s", e.invitation)
	case held != e.blind:
		return "", forbidden("this invitation is for a different email "+
			"address").about("invitation %s", e.invitation)
	case spent != 0:
		return "", forbidden("this invitation has already been used").
			about("invitation %s", e.invitation)
	case deadlineAt(expires).Passed(w.Fleet):
		return "", forbidden("this invitation has expired").
			about("invitation %s", e.invitation)
	}
	if invitation.FirstPerson {
		// ASKED AGAIN AT THE REDEMPTION, not only at the issue: a person
		// enrolled meanwhile spends a first-person invitation unredeemed.
		if err = claimedBefore(ctx, tx, true); err != nil {
			return "", forbidden("this invitation was for the company's first "+
				"person, and somebody has joined").about("invitation %s", e.invitation)
		}
	}
	// Read through [iam.Expand]: admin offers every app, and a newer peer's
	// unknown name is kept and ignored rather than refusing the link.
	offered := iam.Expand(invitation.Grants)
	for _, g := range e.grants {
		if !slices.Contains(offered, g) {
			return "", forbidden("this invitation doesn't give %s", g).
				about("invitation %s gives %s", e.invitation,
					grantWords(invitation.Grants))
		}
	}
	// Exactly the invitation's seat: another asks for more than was offered,
	// none spends the link without the binding its issuer decided.
	if e.seat != invitation.Seat {
		return "", forbidden("this invitation is for seat %q, not %q",
			invitation.Seat, e.seat).about("invitation %s", e.invitation)
	}
	return invitation.InvitedBy, nil
}

// loginFits refuses a login outside its kind's grammar, never "either one"
// ([iam.ValidLoginFor]): a person taking `token:ops` would make the `ops` Tier
// A token act as their seat. Checked AS TYPED, so `Sarah.Chen` is refused
// naming itself, not lowered into a login nobody wrote.
func loginFits(kind iam.Kind, login string) error {
	if iam.ValidLoginFor(kind, login) {
		return nil
	}
	shape := "Use lowercase words joined by dots, like jane.doe"
	if kind == iam.KindMachine {
		shape = "Use lowercase words joined by a colon, like ci:release (or " +
			"token:<id> for an API token)"
	}
	return fmt.Errorf("%w: %q isn't a valid %s login. %s, up to %d characters",
		ErrInvalidLogin, login, kind, shape, iam.MaxLogin)
}

// ErrInvalidLogin reports a login outside its kind's grammar: its own sentinel
// so a surface answers 400.
var ErrInvalidLogin = errors.New("invalid login")

// ErrInvalid reports a value outside a bound this domain holds a record to: a
// reason past [MaxReason], a stage that is not one. A surface answers 400.
var ErrInvalid = errors.New("invalid value")

// ErrSeatRequired reports a write that would leave a PERSON without a human
// seat: a create or an invitation naming none, or an identity change clearing
// one. It wraps [ErrInvalid], so surfaces still answer 400, and is its own
// sentinel so a surface can name the field and remedy (`seat_required`): a
// seat is moved, or freed by removal, never cleared (ADR-0032).
var ErrSeatRequired = fmt.Errorf("%w: every person needs a human seat",
	ErrInvalid)

// ErrNoCompany reports a seat that cannot be checked because this node runs no
// company yet, so holds no human seat.
//
// Not [statelog.ErrUnavailable] ("come back"): waiting never clears it, a
// company declaring a human seat does (409 `no_active_revision`). It is the
// domain's reading of [session.ErrNoCompany].
var ErrNoCompany = errors.New("this node has no company yet, so " +
	"there are no seats")

// ErrNotEnrollable reports an enrolment of a kind the directory does not hold.
var ErrNotEnrollable = errors.New("only people and service " +
	"accounts can be added")

// ErrNotFindable reports an enrolment creating somebody nothing can look up: a
// person without an address (the interactive login key), or a machine without
// a login. One sentinel covers their shared consequence, a credential holder
// nobody can list, revoke or audit.
var ErrNotFindable = errors.New("missing an email or login")

// SetIdentity changes an enrolled person's LOGIN, their SEAT binding, or both,
// in ONE directory record stating the post-state, so the value given up is
// free the moment it lands.
//
// A PERSON's seat is moved, never cleared ([ErrSeatRequired], ADR-0032),
// judged on the kind the SNAPSHOT holds and before the no-op arm; a SERVICE
// ACCOUNT may be unbound. A login outside its grammar ([loginFits]), or a login
// or seat somebody or an open invitation holds ([heldByInvitation]) is refused
// naming the holder ([ErrTaken]); a change that changes nothing publishes no
// record. Every seat it binds is a human seat ([Writer.humanSeat]).
func (w *Writer) SetIdentity(ctx context.Context, in IdentityEdit) (
	statelog.Result, error) {

	placed, err := w.PlaceIdentity(ctx, in)
	if err != nil {
		return statelog.Result{}, err
	}
	return w.SetPlacedIdentity(ctx, placed)
}

// PlaceIdentity is in with its seat by the handle the organisation running here has
// for it (in memory), refusing one that isn't a human seat of it.
func (w *Writer) PlaceIdentity(ctx context.Context, in IdentityEdit) (IdentityEdit, error) {
	if err := w.mayAdminister(OpIdentity); err != nil {
		return IdentityEdit{}, err
	}
	if err := in.validate(); err != nil {
		return IdentityEdit{}, err
	}
	if in.Seat == nil || *in.Seat == "" {
		return in, nil
	}
	handle, err := w.humanSeat(ctx, *in.Seat)
	if err != nil {
		return IdentityEdit{}, err
	}
	in.Seat = &handle
	return in, nil
}

// SetPlacedIdentity records a change [Writer.PlaceIdentity] answered, here or on
// another node: ITS SEAT IS TAKEN AS STATED, since the organisation running here may
// be a revision behind the one it was chosen from.
func (w *Writer) SetPlacedIdentity(ctx context.Context, in IdentityEdit) (statelog.Result, error) {
	if err := w.mayAdminister(OpIdentity); err != nil {
		return statelog.Result{}, err
	}
	if err := in.validate(); err != nil {
		return statelog.Result{}, err
	}
	seat := in.Seat
	// THE SCOPE: the person's bucket, and the leavers of a seat it binds,
	// whose removal tombstones the bind stamps ([reboundRemovals]).
	scopeOf := func(ctx context.Context, tx *sql.Tx) (ScopeSet, error) {
		people := []string{in.PersonID}
		if seat != nil && *seat != "" {
			leavers, err := leaversOf(ctx, tx, *seat)
			if err != nil {
				return ScopeSet{}, err
			}
			people = append(people, leavers...)
		}
		return PeopleScope(people...), nil
	}
	decide := func(tx *sql.Tx) ([]byte, error) {
		if err := wholeDirectory(ctx, tx); err != nil {
			return nil, err
		}
		kind, held, err := identityOf(ctx, tx, in.PersonID)
		if err != nil {
			return nil, err
		}
		if seat != nil && *seat == "" && kind == iam.KindPerson {
			// The rule is about what the row IS, not what the caller says.
			return nil, fmt.Errorf("%w: they're a person, so their seat is "+
				"moved to another human seat or freed by removing them, "+
				"never cleared", ErrSeatRequired)
		}
		next := IdentityChange{V: DocumentVersion, Login: held.Login,
			SeatID: held.SeatID}
		if in.Login != nil {
			next.Login = *in.Login
		}
		if seat != nil {
			next.SeatID = *seat
		}
		if next.Login == held.Login && next.SeatID == held.SeatID {
			// NOTHING TO MOVE: an answer, not a refusal.
			return nil, errNothingToPublish
		}
		if next.Login != held.Login {
			if err := loginFits(kind, next.Login); err != nil {
				return nil, err
			}
			if err := taken(ctx, tx, UniqueLogin, next.Login, in.PersonID); err != nil {
				return nil, err
			}
		}
		if next.SeatID != held.SeatID && next.SeatID != "" {
			if err := taken(ctx, tx, UniqueSeat, next.SeatID, in.PersonID); err != nil {
				return nil, err
			}
			// AN OPEN INVITATION HOLDS ITS SEAT: binding somebody else there
			// would refuse its redemption.
			if err := heldByInvitation(ctx, tx, UniqueSeat, next.SeatID,
				w.Fleet); err != nil {
				return nil, err
			}
		}
		return EncodeIdentity(next)
	}
	return w.publishDirectory(ctx, OpIdentity, in.PersonID, in.OpID, in.Reason,
		scopeOf, decide)
}

// SetIssuerLink sets or clears a person's issuer link (ADR-0185) in ONE
// directory record stating the post-state ([OpLink]), so a link given up is
// free the moment it lands.
//
// WHO MAY ASK IS THE SURFACE'S: a person links only their own account, after a
// step-up and a verified ID token (internal/api/authapi), and an administrator
// only removes one (internal/api/iamapi). A link somebody else holds is
// refused naming them ([ErrTaken]); a service account holds none; a change
// that changes nothing publishes no record.
func (w *Writer) SetIssuerLink(ctx context.Context, in IssuerLinkEdit) (
	statelog.Result, error) {

	if err := w.mayAdminister(OpLink); err != nil {
		return statelog.Result{}, err
	}
	if in.PersonID == "" || in.OpID == "" {
		return statelog.Result{}, errors.New("iamdomain: an issuer link " +
			"change needs the person and an operation id")
	}
	scopeOf := func(context.Context, *sql.Tx) (ScopeSet, error) {
		return PeopleScope(in.PersonID), nil
	}
	decide := func(tx *sql.Tx) ([]byte, error) {
		if err := wholeDirectory(ctx, tx); err != nil {
			return nil, err
		}
		kind, held, err := identityOf(ctx, tx, in.PersonID)
		if err != nil {
			return nil, err
		}
		switch {
		case in.Issuer != "" && kind != iam.KindPerson:
			return nil, fmt.Errorf("%w: only a person signs in through the "+
				"issuer, and this is a %s", ErrInvalid, kind)
		case in.Issuer == "" && held.Issuer == "":
			// A REMOVAL OF NOTHING is told as that, so the surface ends no
			// session over a link that was never there.
			return nil, ErrNotLinked
		case in.Issuer == held.Issuer:
			return nil, errNothingToPublish
		case in.Issuer != "":
			if err := taken(ctx, tx, UniqueIssuer, in.Issuer, in.PersonID); err != nil {
				return nil, err
			}
		}
		return EncodeIssuerLink(IssuerLink{V: DocumentVersion, Issuer: in.Issuer})
	}
	return w.publishDirectory(ctx, OpLink, in.PersonID, in.OpID, in.Reason,
		scopeOf, decide)
}

// ErrNotLinked refuses removing the issuer link of a person who holds none.
var ErrNotLinked = errors.New("they don't sign in through the issuer")

// IssuerLinkEdit is what setting or clearing a person's issuer link needs.
type IssuerLinkEdit struct {
	PersonID string

	// Issuer is the link from this record on ([Blinder.IssuerSubject]), or
	// empty to remove the one they hold.
	Issuer string

	// Began is when the person set out to link their account, whose step-up was
	// asked for then: zero for a change asked for and made in one request.
	Began fleettime.Started

	// OpID is the record's operation id in the state log's grammar.
	OpID   string
	Reason string
}

// IdentityEdit is what changing somebody's login or seat needs.
type IdentityEdit struct {
	PersonID string

	// Login is the new login, or nil to leave it. "" is refused: a login
	// is never cleared, only changed.
	Login *string

	// Seat is the HUMAN seat to bind them to, by its handle (ADR-0013), or nil
	// to leave it. "" unbinds a SERVICE ACCOUNT and is refused for a person
	// ([ErrSeatRequired]).
	Seat *string

	OpID   string
	Reason string
}

func (e IdentityEdit) validate() error {
	switch {
	case e.PersonID == "" || e.OpID == "":
		return errors.New("iamdomain: an identity change needs the person and an operation id")
	case e.Login != nil && *e.Login == "":
		// A LOGIN IS NEVER CLEARED: a principal with none is recorded as
		// nobody, and a `token:<id>` machine would lose its Tier A token.
		return fmt.Errorf("%w: a login can be changed but not removed", ErrInvalidLogin)
	}
	return nil
}

// Revoke bumps a person's revocation epoch, ending every session they hold.
//
// NO GRANT IS REQUIRED: the fastest response to a stolen cookie must not need
// an administrator. The new epoch is read in the snapshot and STATED on the
// record, never incremented by the applier: two nodes at one checkpoint may
// have seen the same set in different orders.
func (w *Writer) Revoke(ctx context.Context, personID, opID, reason string) (
	statelog.Result, error) {

	ended, err := w.revoke(ctx, personID, opID, reason)
	return ended.Result, err
}

// revoke is [Writer.Revoke] with the epoch it moved the person to.
func (w *Writer) revoke(ctx context.Context, personID, opID, reason string) (Ended, error) {
	if personID == "" || opID == "" {
		return Ended{}, errors.New("iamdomain: a revocation needs " +
			"a person and an operation id")
	}
	// FORMED INSIDE THE DECIDE, which may rerun on a fresh snapshot, so the
	// mutation must be the last run's: [Writer.request] takes the record by
	// pointer.
	rec, err := w.record(PersonSubject(personID), OpRevoke, personID,
		PeopleScope(personID), nil, reason)
	if err != nil {
		return Ended{}, err
	}
	var current, epoch uint64
	decide := func(tx *sql.Tx) (err error) {
		if current, err = epochOf(ctx, tx, personID); err != nil {
			return err
		}
		if epoch, _, err = w.numberPast(ctx, tx, current); err != nil {
			return err
		}
		rec.Mutation, err = EncodeRevocation(Revocation{
			V: DocumentVersion, Epoch: epoch,
		})
		return err
	}
	result, err := w.publish(ctx,
		w.request(ctx, &rec, opID, statelog.PatternArbitrated, decide))
	return Ended{Result: result, Epoch: w.standsAt(ctx, result, epochMoved(personID, current, epoch,
		func(mutation []byte) (uint64, error) {
			r, decodeErr := DecodeRevocation(mutation)
			return r.Epoch, decodeErr
		}))}, err
}

// moved is the counter an end states, by where its answer came from.
type moved struct {
	// before and mine are what this call's own decide read and moved it to, zero where none ran.
	before, mine uint64

	// now reads it from these rows, and of from the mutation of the record that moved it.
	now func(context.Context, *sql.Tx) (uint64, error)
	of  func(mutation []byte) (uint64, error)
}

// standsAt is the counter the end that result answers moved to. OF ONE ASKED FOR AGAIN
// ([statelog.Result.Collapsed]) this call decided nothing that landed: it is what these rows hold NOW,
// and where they may not hold the record yet, what that says.
//
// TRUE WHICHEVER RECORD MOVED IT: what was opened below the counter is over, and what was opened since
// is not below it. Where the rows can't be read it is what the decide read, at most what the landed record
// moved to; where a pending record can't, what this call would have moved it to, since a number below the
// record's would leave those it ended signed in on a node that never gets it.
func (w *Writer) standsAt(ctx context.Context, result statelog.Result, m moved) uint64 {
	if !result.Collapsed {
		return m.mine
	}
	stands := m.before
	_ = w.db.Read(ctx, func(tx *sql.Tx) error {
		now, err := m.now(ctx, tx)
		stands = max(stands, now)
		return err
	})
	if result.Outcome != statelog.OutcomePending {
		return stands
	}
	to, err := w.movedBy(ctx, result.Position, m.of)
	if err != nil {
		to = m.mine
	}
	return max(stands, to)
}

// movedBy is the counter that the record at `at` moved to, read by of from its mutation.
func (w *Writer) movedBy(ctx context.Context, at statelog.Position, of func([]byte) (uint64, error)) (uint64, error) {
	body, found, err := w.publisher.Written(ctx, at)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, errors.New("iamdomain: the log no longer holds the record")
	}
	rec, err := Decode(body)
	if err != nil {
		return 0, err
	}
	return of(rec.Mutation)
}

// epochMoved is [moved] of personID's revocation epoch.
func epochMoved(personID string, before, mine uint64, of func([]byte) (uint64, error)) moved {
	return moved{before: before, mine: mine, of: of,
		now: func(ctx context.Context, tx *sql.Tx) (uint64, error) { return epochOf(ctx, tx, personID) }}
}

// InvalidateAll ends every session in the company at once, and every machine
// token. It is the last step of a restore, which rolls back revocations made
// after the copy; only a fleet-wide generation bump ends those sessions without
// knowing which they were (why a token is minted at the generation,
// [Writer.MintToken]).
//
// Unlike [Writer.Revoke] it is ADMIN'S and never through a machine token
// ([Writer.mayAdminister]; internal/authz's row also asks a person present and
// a recent proof). A Tier A token is no machine token, so the restore
// runbook's CLI step runs when nobody can sign in. The generation is stated on
// the record for [Writer.Revoke]'s reason, and answered.
func (w *Writer) InvalidateAll(ctx context.Context, opID, reason string) (Ended, error) {
	if err := w.mayAdminister(OpInvalidate); err != nil {
		return Ended{}, err
	}
	if opID == "" {
		return Ended{}, errors.New("iamdomain: invalidating every " +
			"session needs an operation id — without one a retry of the " +
			"gesture bumps the generation twice, which ends the sessions " +
			"opened between the two")
	}
	rec, err := w.record(InvalidationSubject(), OpInvalidate, "", RootScope(),
		nil, reason)
	if err != nil {
		return Ended{}, err
	}
	var current, generation uint64
	var measured bool
	decide := func(tx *sql.Tx) (err error) {
		// NEVER BUMPED IS ZERO, which every bump lands above.
		if current, err = generationOf(ctx, tx); err != nil {
			return err
		}
		if generation, measured, err = w.numberPast(ctx, tx, current); err != nil {
			return err
		}
		rec.Mutation, err = EncodeInvalidation(Invalidation{
			Generation: generation, By: w.Actor,
		})
		return err
	}
	result, err := w.publish(ctx,
		w.request(ctx, &rec, opID, statelog.PatternArbitrated, decide))
	w.announce(ctx, result, err, types.IAMSessionGenerationBumped{
		Generation: generation, By: w.Actor, OperatorID: w.OperatorID,
		Reason: reason,
	})
	return Ended{Result: result, Unmeasured: !measured && !result.Collapsed,
		Generation: w.standsAt(ctx, result, moved{before: current, mine: generation, now: generationOf,
			of: func(mutation []byte) (uint64, error) {
				i, decodeErr := DecodeInvalidation(mutation)
				return i.Generation, decodeErr
			}})}, err
}

// SetStage moves a person between enrolment stages.
func (w *Writer) SetStage(ctx context.Context, personID string, stage iam.Stage,
	opID, reason string) (statelog.Result, error) {

	ended, err := w.setStage(ctx, personID, stage, opID, reason)
	return ended.Result, err
}

// setStage is [Writer.SetStage] with the epoch a stage that may not act moved
// the person to, zero for one that may.
func (w *Writer) setStage(ctx context.Context, personID string, stage iam.Stage,
	opID, reason string) (Ended, error) {

	if err := w.mayAdminister(OpStatus); err != nil {
		return Ended{}, err
	}
	if !stage.Valid() {
		return Ended{}, fmt.Errorf("%w: %q isn't a stage "+
			"this engine knows",
			ErrInvalid, stage)
	}
	rec, err := w.record(PersonSubject(personID), OpStatus, personID,
		PeopleScope(personID), nil, reason)
	if err != nil {
		return Ended{}, err
	}
	var current, epoch uint64
	decide := func(tx *sql.Tx) (err error) {
		change := StatusChange{V: DocumentVersion, Stage: stage}
		if !stage.MayAct() {
			// A STAGE THAT MAY NOT ACT ENDS WHAT THEY HOLD, at the next
			// epoch — see [StatusChange.Epoch].
			if current, err = epochOf(ctx, tx, personID); err != nil {
				return err
			}
			if change.Epoch, _, err = w.numberPast(ctx, tx, current); err != nil {
				return err
			}
		}
		epoch = change.Epoch
		rec.Mutation, err = EncodeStatus(change)
		return err
	}
	result, err := w.publish(ctx,
		w.request(ctx, &rec, opID, statelog.PatternArbitrated, decide))
	return Ended{Result: result, Epoch: w.standsAt(ctx, result, epochMoved(personID, current, epoch,
		func(mutation []byte) (uint64, error) {
			s, decodeErr := DecodeStatus(mutation)
			return s.Epoch, decodeErr
		}))}, err
}

// Remove is the one operation here with no inverse, and it rides the DIRECTORY
// subject: it frees a login, an address and a seat.
//
// It reads what it releases inside the snapshot, for the record to carry: the
// tombstone outlives the row and answers "who held this address" (as BLINDS).
// It takes nothing, so it skips [wholeDirectory]: the framework's probe refuses
// a retained record about the same person, and [removedPersonIn] a second
// removal.
func (w *Writer) Remove(ctx context.Context, personID, opID, reason string) (
	statelog.Result, error) {

	if err := w.mayAdminister(OpRemove); err != nil {
		return statelog.Result{}, err
	}
	if personID == "" || opID == "" {
		return statelog.Result{}, errors.New("iamdomain: a removal needs a " +
			"person and an operation id")
	}
	// THE SCOPE: the person's bucket and their address's, whose rows the erasure
	// clears ([eraseSealed]).
	scopeOf := func(ctx context.Context, tx *sql.Tx) (ScopeSet, error) {
		held, err := heldIdentifiers(ctx, tx, personID)
		if err != nil {
			return ScopeSet{}, err
		}
		buckets := []Bucket{BucketOf(personID)}
		if held.EmailBlind != "" {
			buckets = append(buckets, BucketOf(held.EmailBlind))
		}
		return BucketScope(buckets...), nil
	}
	decide := func(tx *sql.Tx) ([]byte, error) {
		// NO ROW STILL PUBLISHES: a person this snapshot lacks is removed with
		// an EMPTY released set, and the tombstone holds the id against every
		// later record naming it.
		held, err := heldIdentifiers(ctx, tx, personID)
		if err != nil {
			return nil, err
		}
		return EncodeRemoval(Removal{Released: held})
	}
	return w.publishDirectory(ctx, OpRemove, personID, opID, reason, scopeOf,
		decide)
}

// heldIdentifiersStatement is the three unique values one person's row holds,
// by its key: never the issuer link, which a removal's record leaves out. A
// removal is a gate, which carries no versioned field
// ([MutationRecord.readByEveryBuild]), and the link goes with the row it deletes.
const heldIdentifiersStatement = `
	SELECT email_blind, login, seat_id FROM iam_people WHERE id = ?`

// heldIdentifiers reads the unique values a person holds in one snapshot —
// nothing, for a person this snapshot does not hold.
func heldIdentifiers(ctx context.Context, tx *sql.Tx, personID string) (
	Identifiers, error) {

	var held Identifiers
	err := tx.QueryRowContext(ctx, heldIdentifiersStatement,
		personID).Scan(&held.EmailBlind, &held.Login, &held.SeatID)
	if errors.Is(err, sql.ErrNoRows) {
		return Identifiers{}, nil
	}
	if err != nil {
		return Identifiers{}, fmt.Errorf("iamdomain: read what person %s "+
			"holds: %w", personID, err)
	}
	return held, nil
}

// OpenSession records one session beginning, and answers the two counters the
// bearer minted for it has to carry.
//
// NO GRANT: signing in is how a person acquires authority. What was proved is
// JUDGED HERE ([SessionProof]), in the snapshot the epoch and the generation are
// read from, neither ever stated by the caller: a bearer is over once either
// moves past what it carries, and a caller's value from another transaction, if
// stale, makes every new session read as ended.
func (w *Writer) OpenSession(ctx context.Context, in SessionStart) (
	SessionOpened, error) {

	if in.Lineage == "" || in.Person == "" || in.OpID == "" {
		return SessionOpened{}, errors.New("iamdomain: opening a session " +
			"needs a lineage, a person and an operation id")
	}
	if err := in.Proof.validate(in.Person); err != nil {
		return SessionOpened{}, err
	}
	rec, err := w.record(SessionSubject(in.Lineage), OpOpen, in.Person,
		PeopleScope(in.Person), nil, "")
	if err != nil {
		return SessionOpened{}, err
	}
	// THE LAST RUN'S COUNTERS, which the landed record carries.
	var opened SessionOpened
	decide := func(tx *sql.Tx) (err error) {
		now, err := countersOf(ctx, tx, in.Person)
		if err != nil {
			return err
		}
		link, err := in.Proof.judge(ctx, tx, in.Person, now)
		if err != nil {
			return err
		}
		opened = SessionOpened{Epoch: now.Epoch, Generation: now.Generation, IssuerLink: link}
		rec.Mutation, err = EncodeSession(Session{
			V: DocumentVersion, Person: in.Person, Epoch: now.Epoch,
			AbsoluteExpiresAt: in.AbsoluteExpiresAt,
			ProvedAt:          in.ProvedAt,
			EnrolmentOnly:     in.EnrolmentOnly,
			UserAgent:         clipUserAgent(in.UserAgent),
			Remote:            in.Remote,
			IssuerSession:     in.IssuerSession,
			IssuerCheck:       in.IssuerCheck,
		})
		return err
	}
	req := w.request(ctx, &rec, in.OpID, statelog.PatternCreate, decide)
	// The one write here that does not wait for its own row: see
	// [SessionStart.NoWait].
	req.NoWait, req.Session = in.NoWait, in.After
	result, err := w.publish(ctx, req)
	if err == nil && result.Collapsed {
		// A collapsed answer is a copy this call cannot prove its own, so the
		// counters may describe a decision nothing published. The generation is
		// on no row to read back, and a bearer carrying a wrong one survives a
		// fleet-wide invalidation. See [ErrCollapsed].
		return SessionOpened{Result: result}, ErrCollapsed
	}
	opened.Result = result
	return opened, err
}

// MaxSessionUserAgent is the most of a User-Agent header a session keeps, in
// bytes: past the longest a browser sends (under 300), while an arbitrarily
// long header does not ride every session row on every data node.
const MaxSessionUserAgent = 512

// clipUserAgent is ua held to [MaxSessionUserAgent] bytes, cut at a rune
// boundary.
func clipUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if len(ua) <= MaxSessionUserAgent {
		return ua
	}
	cut := MaxSessionUserAgent
	for cut > 0 && !utf8.RuneStart(ua[cut]) {
		cut--
	}
	return ua[:cut]
}

// SessionOpened is what a bearer for a session that has just begun carries
// beside its lineage.
type SessionOpened struct {
	// Result is the write's own answer. Its POSITION, which the bearer carries,
	// lets a node below it tell "not seen yet" from "ended"; an UNKNOWN outcome
	// has none, so no bearer is minted from it (zero reads as ended everywhere).
	Result statelog.Result

	// Epoch is the person's revocation epoch and Generation the fleet's session
	// generation, as the record's snapshot held them. A bearer carrying
	// anything below either is over.
	Epoch      uint64
	Generation uint64

	// IssuerLink is the blind of the issuer's account linked to the person in that
	// snapshot, empty for none: not the bearer's, but what a notice from the issuer
	// may name the session by.
	IssuerLink string
}

// epochOf is one person's revocation epoch, read inside a decide. No row is
// zero, a real value: [Writer.Revoke] increments from it.
func epochOf(ctx context.Context, tx *sql.Tx, personID string) (uint64, error) {
	var epoch int64
	err := tx.QueryRowContext(ctx,
		`SELECT epoch FROM iam_revocation_epochs WHERE person_id = ?`,
		personID).Scan(&epoch)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("iamdomain: read person %s's epoch: %w",
			personID, err)
	}
	return uint64(epoch), nil
}

// generationOf is the fleet's session generation, read inside a decide. NEVER
// BUMPED IS ZERO, which a bearer minted before any invalidation carries.
func generationOf(ctx context.Context, tx *sql.Tx) (uint64, error) {
	var generation int64
	err := tx.QueryRowContext(ctx,
		`SELECT generation FROM iam_session_generation WHERE singleton = 0`).
		Scan(&generation)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("iamdomain: read the session generation: %w", err)
	}
	return uint64(generation), nil
}

// numberPast is the next number of an epoch or the generation, read inside a
// decide. A node that has not measured its clock is held to the newest record
// these rows applied ([fleettime.Clock.NumberPast]).
func (w *Writer) numberPast(ctx context.Context, tx *sql.Tx, last uint64) (next uint64, measured bool, err error) {
	applied, err := statelog.NewestIn(ctx, tx, Domain{}.Stream().Name)
	if err != nil {
		return 0, false, err
	}
	next, measured = w.Fleet.NumberPast(last, applied)
	return next, measured, nil
}

// countersOf is a person's [Counters], read inside a decide.
func countersOf(ctx context.Context, tx *sql.Tx, personID string) (Counters, error) {
	epoch, err := epochOf(ctx, tx, personID)
	if err != nil {
		return Counters{}, err
	}
	generation, err := generationOf(ctx, tx)
	if err != nil {
		return Counters{}, err
	}
	return Counters{Epoch: epoch, Generation: generation}, nil
}

// SessionStart is what opening a session needs. No epoch and no generation:
// both are read inside the decide ([Writer.OpenSession]).
type SessionStart struct {
	Lineage           string
	Person            string
	AbsoluteExpiresAt fleettime.Deadline
	OpID              string

	// Proof is what the holder proved, judged where the session is recorded.
	Proof SessionProof

	// After is what the rows the proof was checked on were current through, where
	// they were another node's: the judging snapshot holds everything through it.
	// Zero for a proof checked on this node's own.
	After statelog.Position

	// ProvedAt is when the holder proved who they are, or zero for a session
	// opened on no proof ([Session.ProvedAt]). Stamped by the WRITER, like
	// the absolute deadline beside it.
	ProvedAt fleettime.Proved

	// EnrolmentOnly opens a session that may do nothing but enrol a second
	// factor ([Session.EnrolmentOnly]); the SIGN-IN decides it.
	EnrolmentOnly bool

	// UserAgent and Remote are the browser and address that asked
	// ([Session.UserAgent]), empty where nothing names them.
	UserAgent string
	Remote    string

	// IssuerSession is the blind of the issuer's session an issuer's sign-in
	// opens this under ([Session.IssuerSession]), or empty.
	IssuerSession string

	// IssuerCheck is the sign-in the issuer is asked about again
	// ([Session.IssuerCheck]), or zero.
	IssuerCheck session.IssuerCheck

	// NoWait asks for the answer the broker's acknowledgement establishes,
	// rather than waiting for this node's applier. Correct for a SIGN-IN only
	// (never a session replacing another): its bearer carries the record's
	// POSITION, and a node below it serves on the signature and epoch alone
	// ([session.RowBehind]), so waiting costs 250-500 ms of a parked fetch for
	// a row nothing in the answer reads. Nowhere else: a directory write
	// answers once this node's rows carry it, since the next read comes here.
	NoWait bool
}

// ErrSessionEnded is a close of a session that has already ended: nothing is
// published, and whatever ended it announced the ending.
var ErrSessionEnded = errors.New("iamdomain: the session has already ended")

// CloseSession ends one session, keeping its row until the sweep collects it.
//
// The caller names the session's PERSON: validation asks whether a deferral
// covers the person's bucket, so the close is filed there (under the lineage, a
// node that could not decode it kept serving the session). The decide confirms
// the person against this node's row where there is one.
//
// A SESSION ALREADY ENDED IS REFUSED, [ErrSessionEnded], so of two closes
// racing for one session only the first lands and is announced: the second's
// expectation of the session's subject is stale once the first lands, and it
// is decided again on rows that hold the end.
func (w *Writer) CloseSession(ctx context.Context, lineage, person, reason,
	opID string) (statelog.Result, error) {

	return w.closeSession(ctx, lineage, person, reason, opID, nil)
}

// closeSession is [Writer.CloseSession]; absent is what a session with no row
// here is refused with, nil to record its close all the same.
func (w *Writer) closeSession(ctx context.Context, lineage, person, reason, opID string,
	absent error) (statelog.Result, error) {

	if lineage == "" || person == "" || opID == "" {
		return statelog.Result{}, errors.New("iamdomain: closing a session " +
			"needs a lineage, the person it belongs to and an operation id")
	}
	mutation, err := EncodeSession(Session{V: DocumentVersion, EndedReason: reason})
	if err != nil {
		return statelog.Result{}, err
	}
	rec, err := w.record(SessionSubject(lineage), OpClose, person,
		PeopleScope(person), mutation, reason)
	if err != nil {
		return statelog.Result{}, err
	}
	decide := func(tx *sql.Tx) (err error) {
		var owner string
		var endedAt int64
		err = tx.QueryRowContext(ctx,
			`SELECT person_id, ended_at FROM iam_sessions WHERE lineage = ?`, lineage).
			Scan(&owner, &endedAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return absent
		case err != nil:
			return fmt.Errorf("iamdomain: read session %s's owner: %w",
				lineage, err)
		case owner != person:
			return forbidden("that session isn't theirs").
				about("session %s belongs to person %s, not %s", lineage,
					owner, person)
		case endedAt > 0:
			return fmt.Errorf("close session %s: %w", lineage, ErrSessionEnded)
		}
		return nil
	}
	result, err := w.publish(ctx, w.request(ctx, &rec, opID, statelog.PatternArbitrated, decide))
	return result, err
}

// missingKeys names which key-bearing seam this writer lacks.
func (w *Writer) missingKeys() string {
	switch {
	case w.blinds == nil && w.sealer == nil:
		return "no email lookup key and no keyring"
	case w.blinds == nil:
		return "no email lookup key"
	default:
		return "no keyring to seal with"
	}
}

// taken refuses a value somebody other than except holds, read INSIDE a
// directory decide's snapshot, naming the holder. The statement is picked from
// [takenStatements], spelled whole: nothing a caller passes reaches the SQL,
// and the plan gate reads every statement it can pick.
func taken(ctx context.Context, tx *sql.Tx, field Unique, value,
	except string) error {

	statement, ok := takenStatements[field]
	if !ok {
		return fmt.Errorf("iamdomain: %q is not a value the directory keeps "+
			"to one holder", field)
	}
	var holder string
	err := tx.QueryRowContext(ctx, statement, value, except).Scan(&holder)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("iamdomain: read who holds the %s %s: %w", field,
			value, err)
	}
	return &ErrTaken{Field: field, Value: value, Person: holder}
}

// takenStatements is who else holds each unique value, each a seek of its own
// plain index: a PARTIAL index over non-empty rows cannot serve a bound value,
// which implies nothing about being non-empty.
var takenStatements = map[Unique]string{
	UniqueEmail:  `SELECT id FROM iam_people WHERE email_blind = ? AND id <> ? LIMIT 1`,
	UniqueLogin:  `SELECT id FROM iam_people WHERE login = ? AND id <> ? LIMIT 1`,
	UniqueSeat:   `SELECT id FROM iam_people WHERE seat_id = ? AND id <> ? LIMIT 1`,
	UniqueIssuer: `SELECT id FROM iam_people WHERE issuer_blind = ? AND id <> ? LIMIT 1`,
}

// identityOfStatement is one person's kind and unique values, by key.
const identityOfStatement = `
	SELECT kind, email_blind, login, seat_id, issuer_blind FROM iam_people WHERE id = ?`

// identityOf is an enrolled person's kind and the unique values they hold,
// read inside a decide's snapshot, or [ErrNotFound].
func identityOf(ctx context.Context, tx *sql.Tx, personID string) (
	iam.Kind, Identifiers, error) {

	var (
		kind string
		held Identifiers
	)
	err := tx.QueryRowContext(ctx, identityOfStatement,
		personID).Scan(&kind, &held.EmailBlind, &held.Login, &held.SeatID, &held.Issuer)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", Identifiers{}, fmt.Errorf("%w on this node", ErrNotFound)
	case err != nil:
		return "", Identifiers{}, fmt.Errorf("iamdomain: read person %s: %w",
			personID, err)
	}
	return iam.Kind(kind), held, nil
}

// humanSeat is THE check every binding takes, answering the handle the running
// organisation knows the seat by. Every binding names a HUMAN seat: a principal
// on an agent seat writes as an agent, and the request path refuses it
// ([session.ResolveSeat]); a Tier A token bound through its `token:<id>` row
// acts as the seat too.
//
// ADVISORY: the organisation is the applied configuration, unordered with this
// log, so a revision may remove the seat after this passes; the residue is a
// 403 naming the seat. It catches a typo or an agent's seat while somebody can
// fix it. No company is [ErrNoCompany]; no organisation or a failed lookup is
// [statelog.ErrUnavailable]. Never a bind made unchecked.
func (w *Writer) humanSeat(ctx context.Context, handle string) (string, error) {
	if w.seats == nil {
		return "", fmt.Errorf("%w: this node can't check seat %q yet. "+
			"Try again shortly", statelog.ErrUnavailable, handle)
	}
	seat, found, err := w.seats.Seat(ctx, handle)
	switch {
	case errors.Is(err, session.ErrNoCompany):
		return "", fmt.Errorf("%w: seat %q cannot be bound until the company "+
			"declaring it is running here (%w)", ErrNoCompany, handle, err)
	case err != nil:
		return "", fmt.Errorf("%w: this node couldn't read the org chart to "+
			"check seat %q: %w", statelog.ErrUnavailable, handle, err)
	case !found:
		return "", fmt.Errorf("%w: there's no seat %q in the org chart. If "+
			"it was just added, try again in a moment", ErrInvalid, handle)
	case seat.Kind != session.SeatKindHuman:
		return "", fmt.Errorf("%w: seat %q isn't a human seat (it's %s). "+
			"Pick a human seat", ErrInvalid,
			handle, seat.Kind)
	}
	return seat.Handle, nil
}

// heldPersonStatement is one person's document and stage column, by key.
const heldPersonStatement = `SELECT document, stage FROM iam_people WHERE id = ?`

// heldPerson is one person's document, read in the caller's snapshot for a
// read-modify-write, carrying the stage the ROW holds: the status op moves the
// column without authoring a document, so the column is the authority.
// Re-publishing the document's own stage could put back `active`, letting a
// suspended person in when their grants are corrected.
func heldPerson(ctx context.Context, tx *sql.Tx, personID string) (
	Person, error) {

	var (
		document []byte
		stage    string
	)
	err := tx.QueryRowContext(ctx, heldPersonStatement, personID).
		Scan(&document, &stage)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// The same words as [identityOf]'s.
		return Person{}, fmt.Errorf("%w on this node", ErrNotFound)
	case err != nil:
		return Person{}, fmt.Errorf("iamdomain: read person %q: %w", personID, err)
	}
	person, err := DecodePerson(document)
	if err != nil {
		return Person{}, fmt.Errorf("iamdomain: open person %q: %w", personID, err)
	}
	person.Stage = iam.Stage(stage)
	return person, nil
}

// SetCredentials replaces a person's credential set, reading their row inside
// the snapshot to form the new whole: a set formed from another transaction's
// read pairs an old decision with a new expectation, which the broker accepts.
//
// No grant: changing your own second factor is the ordinary case. The SURFACE
// bounds it: the route is guarded, step-up applies, and the person id comes off
// the resolved principal, not a body.
func (w *Writer) SetCredentials(ctx context.Context, in CredentialSet) (
	statelog.Result, error) {

	switch {
	case in.PersonID == "" || in.OpID == "":
		return statelog.Result{}, errors.New("iamdomain: setting credentials " +
			"needs a person and an operation id")
	case in.Apply == nil:
		return statelog.Result{}, errors.New("iamdomain: setting credentials " +
			"needs the function that forms the new set inside the snapshot — " +
			"a caller holding the current set read it in another transaction, " +
			"which is the pairing the write authority forbids")
	}
	return w.rewriteCredentials(ctx, in.PersonID, in.OpID, in.Reason, statelog.Position{},
		func(person Person) ([]Credential, error) { return in.Apply(person.Credentials) })
}

// rewriteCredentials publishes the credentials form makes of a person as the
// record's own snapshot holds them, a refusal of form's unwrapped. That snapshot
// holds everything through after.
func (w *Writer) rewriteCredentials(ctx context.Context, personID, opID, reason string,
	after statelog.Position, form func(Person) ([]Credential, error)) (statelog.Result, error) {

	var mutation []byte
	decide := func(tx *sql.Tx) error {
		person, err := heldPerson(ctx, tx, personID)
		if err != nil {
			return err
		}
		if person.Credentials, err = form(person); err != nil {
			return err
		}
		counters, err := countersOf(ctx, tx, personID)
		if err != nil {
			return err
		}
		if person.Credentials, err = fitHeld(person.Credentials, w.Fleet,
			counters, ErrInvalid); err != nil {
			return err
		}
		mutation, err = EncodePerson(person)
		return err
	}
	rec, err := w.record(PersonSubject(personID), OpUpdate, personID,
		PeopleScope(personID), nil, reason)
	if err != nil {
		return statelog.Result{}, err
	}
	req := w.request(ctx, &rec, opID, statelog.PatternArbitrated, func(tx *sql.Tx) (err error) {
		if err = decide(tx); err != nil {
			return err
		}
		rec.Mutation = mutation
		return nil
	})
	req.Session = after
	return w.publish(ctx, req)
}

// CredentialSet is what changing somebody's credentials needs.
type CredentialSet struct {
	PersonID string

	// Apply forms the new set from the current one INSIDE the snapshot, a
	// function rather than a list so expectation and decision share it. It may
	// refuse, as [PersonUpdate.Apply] may, on a rule about the set the write
	// LANDS on; the refusal leaves the decide unwrapped, unpublished.
	//
	// On a collapsed result ([statelog.Result.Collapsed]) what it formed is not
	// what landed: it may never have run, or ran in an unpublished round. A
	// caller shows what it formed (recovery codes, a seed) only on a result that
	// is not collapsed, and otherwise retries under a fresh operation id.
	Apply func([]Credential) ([]Credential, error)

	OpID   string
	Reason string
}

// MintToken adds a machine token (a personal access token, or a service
// account's) to its owner's credentials, reading the OWNER in its own
// snapshot: what a token may carry is a fact about its owner now, and on the
// owner's subject a mint and a demotion contend. It refuses a grant the owner
// lacks ([iam.Expand]; a token narrows; admin is mintable, kept off presence
// gestures by internal/authz and [Writer.mayAdminister]) or the minting party
// lacks ([Writer.MayConfer]), another person's mint or a service account's
// without admin ([Writer.mayMintFor]), an owner who may not act or binds a Tier
// A token, and a lifetime missing or beyond [credential.MaxTokenLifetime].
// Stamped with the owner's epoch and the company's generation, it ends when
// either moves; nil grants resolve here ([Writer.tokenGrants]).
func (w *Writer) MintToken(ctx context.Context, in TokenMint) (TokenMinted, error) {
	switch {
	case in.PersonID == "" || in.ID == "" || in.OpID == "":
		return TokenMinted{}, errors.New("iamdomain: minting a token needs " +
			"its owner, its own id and an operation id")
	case in.Verifier == "":
		return TokenMinted{}, errors.New("iamdomain: minting a token needs " +
			"the verifier its secret is checked against — the secret itself " +
			"is never published")
	case len(in.Label) > MaxTokenLabel:
		return TokenMinted{}, fmt.Errorf("%w: the token label is %d bytes, "+
			"and the limit is %d", ErrInvalidToken,
			len(in.Label), MaxTokenLabel)
	case in.Lifetime <= 0:
		return TokenMinted{}, fmt.Errorf("%w: a token needs a lifetime "+
			"above zero", ErrInvalidToken)
	case in.Lifetime > credential.MaxTokenLifetime:
		return TokenMinted{}, fmt.Errorf("%w: a token can last %d days at most",
			ErrInvalidToken, int(credential.MaxTokenLifetime/(24*time.Hour)))
	}

	rec, err := w.record(PersonSubject(in.PersonID), OpUpdate, in.PersonID,
		PeopleScope(in.PersonID), nil, in.Reason)
	if err != nil {
		return TokenMinted{}, err
	}
	// THE LAST RUN'S ANSWER, which the landed record carries.
	var minted TokenMinted
	decide := func(tx *sql.Tx) (err error) {
		owner, err := heldPerson(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		if err = tokenOwnable(in.PersonID, owner); err != nil {
			return err
		}
		login, err := loginOf(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		// That row is a Tier A token's place: a token minted on it would act
		// under the config file's name.
		if owner.Kind == iam.KindMachine &&
			strings.HasPrefix(login, iam.TokenLoginPrefix) {
			return forbidden("%s belongs to an API token, not an "+
				"account, so it can't have access tokens", login)
		}
		if err = w.mayMintFor(in, owner); err != nil {
			return err
		}
		grants, err := w.tokenGrants(in.Grants, owner.Grants)
		if err != nil {
			return err
		}
		counters, err := countersOf(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		epoch, generation := counters.Epoch, counters.Generation
		// ONE READING, as SetPassword's w.Now(): the lifetime was held to its
		// ceiling as a duration, and a second stamp to compare it with would
		// be a second measure, which can refuse the longest lifetime.
		expires := w.Fleet.DeadlineIn(in.Lifetime)
		token := Credential{
			V: DocumentVersion, ID: in.ID, Method: MethodToken,
			Verifier: in.Verifier, Label: in.Label, ExpiresAt: expires,
			Grants: grants, Epoch: epoch, Generation: generation,
		}
		kept := make([]Credential, 0, len(owner.Credentials)+1)
		for _, c := range owner.Credentials {
			if c.ID == in.ID {
				// THE SAME MINT, RETRIED: a second copy of one id would be two
				// credentials a revocation names as one.
				continue
			}
			kept = append(kept, c)
		}
		kept = append(kept, token)
		// THE NEW TOKEN IS LIVE, so making room never drops it: only a
		// credential already not verifying gives up its place.
		if owner.Credentials, err = fitHeld(kept, w.Fleet, counters, ErrInvalidToken); err != nil {
			return err
		}
		minted = TokenMinted{Grants: grants, ExpiresAt: expires,
			Epoch: epoch, Generation: generation}
		rec.Mutation, err = EncodePerson(owner)
		return err
	}
	result, err := w.publish(ctx,
		w.request(ctx, &rec, in.OpID, statelog.PatternArbitrated, decide))
	if err == nil && result.Collapsed {
		// THE FIRST ANSWER WAS LOST, and the decide that formed these grants
		// may describe nothing published: what landed is read back.
		c, unshown := w.landedAs(ctx, result, in.PersonID,
			Credential{ID: in.ID, Method: MethodToken, Verifier: in.Verifier})
		return TokenMinted{Result: result, Grants: c.Grants, ExpiresAt: c.ExpiresAt,
			Epoch: c.Epoch, Generation: c.Generation}, unshown
	}
	minted.Result = result
	return minted, err
}

// TokenMint is what minting a machine token needs.
type TokenMint struct {
	// PersonID is the owner: the person or machine the token acts as. Who mints
	// is the writer's party ([Writer.Principal]), never a caller's field
	// ([Writer.mayMintFor]).
	PersonID string

	// ID is the credential's own id, minted by the caller because the verifier
	// and the value, both formed before this runs, contain it.
	ID string

	// Verifier is [credential.TokenVerifier] over the id and the secret.
	// NEVER the secret: this log is replicated, snapshotted and backed up.
	Verifier string

	Label string

	// Grants is what the token may carry, or nil for every grant the owner
	// holds that the minting party may confer. See [Writer.MintToken].
	Grants []iam.Grant

	// Lifetime is how long the token lasts: REQUIRED, and at most
	// [credential.MaxTokenLifetime]. The mint stamps its expiry from it on
	// the fleet's time ([fleettime.Clock.DeadlineIn]) and answers it in
	// [TokenMinted.ExpiresAt].
	Lifetime time.Duration

	OpID   string
	Reason string
}

// TokenMinted is what a mint landed carrying, and where.
type TokenMinted struct {
	// Result is the write's own answer. Its POSITION, which the token's value
	// carries, makes a node below it answer "not yet" rather than "no such
	// token"; an UNKNOWN outcome has none, so no value may be formed from it.
	Result statelog.Result

	Grants     []iam.Grant
	ExpiresAt  fleettime.Deadline
	Epoch      uint64
	Generation uint64
}

// MaxTokenLabel is a token label's limit in bytes: well above any name a person
// gives one, short enough to stay readable in a credential listing.
const MaxTokenLabel = 128

// ErrInvalidToken reports a malformed mint request, answered 400.
var ErrInvalidToken = errors.New("invalid token request")

// tokenGrants resolves what a token carries and refuses what it may not.
//
// OMITTED, it is every permission this build knows that the owner holds
// ([iam.AdminServe]'s effective set, admin included, in [iam.AllGrants] order;
// the node a token is presented to applies its own posture) less any the
// minting party lacks, since whoever mints is shown the value
// ([Writer.MayConfer]). So where `api.auth.admin` is `refuse` a default mint
// carries the owner's apps rather than being refused for admin. ASKED, every
// name must be one the owner holds through [iam.Expand]; an unknown name is
// refused, never carried for a year.
func (w *Writer) tokenGrants(asked, owner []iam.Grant) ([]iam.Grant, error) {
	grants := asked
	if grants == nil {
		grants = []iam.Grant{}
		for _, g := range iam.AdminServe.Effective(owner) {
			if w.Can(g) {
				grants = append(grants, g)
			}
		}
	}
	holds := iam.Expand(owner)
	for _, g := range grants {
		switch {
		case !g.Valid():
			// No permission at all ([Writer.MayConfer]), not one the owner lacks.
			return nil, forbidden("%s", iam.NotAGrant(g))
		case !slices.Contains(holds, g):
			// Worded for the owner and for an administrator minting for a service account.
			return nil, forbidden("a token can only have what its owner "+
				"has, and its owner doesn't have %s", g).
				about("the owner holds %s", grantWords(owner))
		}
	}
	if err := w.MayConfer(nil, grants); err != nil {
		return nil, err
	}
	return slices.Clone(grants), nil
}

// tokenOwnable refuses an owner no token may act as.
func tokenOwnable(personID string, owner Person) error {
	switch {
	case owner.Kind != iam.KindPerson && owner.Kind != iam.KindMachine:
		return forbidden("a token can only act for a person or a service "+
			"account").about("owner %s is a %s", personID, owner.Kind)
	case !owner.Stage.MayAct():
		return forbidden("they're %s, so a token can't act for them",
			owner.Stage).about("owner %s", personID)
	}
	return nil
}

// mayMintFor refuses a mint the writer's party ([Writer.Principal], never a
// call field) may not make on this owner's account, as the snapshot holds the
// owner. Whoever mints sees the value and the token acts as its owner, so a
// PERSON's token is minted by that person alone, compared by ID since a rename
// moves logins, admin included; a SERVICE ACCOUNT's needs admin, and only that
// refusal names a permission ([Refusal]). Nothing is minted through a machine
// token ([ErrTokenRefused]: it would renew for ever with nobody present) or the
// Dashboard Assistant ([ErrAssistRefused]); both are composed as the owner, so
// each lock reads the operator id's CLASS, as [Writer.mayAdminister] does.
func (w *Writer) mayMintFor(in TokenMint, owner Person) error {
	if strings.HasPrefix(w.OperatorID, iam.MachineTokenPrefix) {
		return forbidden("%w. A token can't create another, so sign in to "+
			"create one", ErrTokenRefused).about("through %s", w.OperatorID)
	}
	if strings.HasPrefix(w.OperatorID, iam.AssistPrefix) {
		return forbidden("%w. Create the token yourself from your account "+
			"page (%s)", ErrAssistRefused, w.OperatorID)
	}
	switch owner.Kind {
	case iam.KindPerson:
		if w.Principal == "" || w.Principal != in.PersonID {
			return forbidden("only they can create their own access "+
				"tokens. Admins create tokens for service accounts only").
				about("owner %s, a person", in.PersonID)
		}
	case iam.KindMachine:
		if !w.Can(iam.GrantAdmin) {
			return needs([]iam.Grant{iam.GrantAdmin}, "creating a token for "+
				"a service account needs %s", iam.GrantAdmin).
				about("service account %s", in.PersonID)
		}
	}
	return nil
}

// loginOf is one person's login, read inside a decide's snapshot.
func loginOf(ctx context.Context, tx *sql.Tx, personID string) (string, error) {
	var login string
	err := tx.QueryRowContext(ctx, personLoginStatement, personID).Scan(&login)
	if err != nil {
		return "", fmt.Errorf("iamdomain: read person %s's login: %w",
			personID, err)
	}
	return login, nil
}

// Invite mints an invitation to an address nobody in this company holds, onto
// a human seat nobody holds, as a DIRECTORY record: it holds an address and a
// seat for somebody with no person yet, so it is refused where a person or an
// open invitation holds either ([ErrTaken]), and races contend at the broker.
// Until redeemed, cancelled or aged out it holds both ([heldByInvitation]). The
// seat is first checked advisorily ([Writer.humanSeat]). It publishes the
// VERIFIER of the link's secret ([InvitationVerifier]); the caller shows the
// secret once. Its id is [Blinder.InvitationID] of the operation key, so a
// retry names the invitation its first attempt issued; a key that issued one
// on other terms, or no longer open, is [ErrOperationReused].
func (w *Writer) Invite(ctx context.Context, in InviteMint) (
	InviteIssued, error) {

	sealed, secret, err := w.SealInvitation(ctx, in)
	if err != nil {
		return InviteIssued{}, err
	}
	issued, err := w.InviteSealed(ctx, sealed)
	return issued.With(secret), err
}

// SealedInvitation is an invitation as its record is formed from it: plain
// values, with no address or link secret in the clear, so another node's rows can
// decide it ([Writer.InviteSealed]).
type SealedInvitation struct {
	ID          string
	EmailBlind  string
	EmailSealed string

	// Verifier is the link secret's, and Minted whether the issuer brought it
	// ([InviteMint.Link]).
	Verifier string
	Minted   bool

	Seat      string
	Grants    []iam.Grant
	ExpiresAt fleettime.Deadline
	Unclaimed bool

	OpID   string
	Reason string
}

// SealInvitation is everything of an issue that takes the company's keys and none
// of its rows, and the link's secret, which only this caller learns.
func (w *Writer) SealInvitation(ctx context.Context, in InviteMint) (
	_ SealedInvitation, secret string, err error) {

	none := SealedInvitation{}
	if err = w.mayAdminister(OpInvite); err != nil {
		return none, "", err
	}
	// WHAT IT CONFERS IS DECIDED HERE, ONCE, against the issuer; the
	// redemption reads it back.
	if err = w.MayConfer(nil, in.Grants); err != nil {
		return none, "", err
	}
	switch {
	case in.OpID == "":
		return none, "", errors.New("iamdomain: an invitation needs an " +
			"operation key — its id is derived from it")
	case iam.NormalizeEmail(in.Email) == "":
		return none, "", fmt.Errorf("%w: an invitation needs "+
			"an email address",
			ErrNotFindable)
	case len(in.Email) > MaxAddress:
		return none, "", fmt.Errorf("%w: the email address is %d "+
			"bytes, and the limit is %d", ErrInvalid,
			len(in.Email), MaxAddress)
	case in.ExpiresAt.IsZero():
		return none, "", fmt.Errorf("%w: an invitation "+
			"needs an expiry date", ErrInvalid)
	case in.Seat == "":
		return none, "", fmt.Errorf("%w: an invitation creates a person, "+
			"so it names the human seat they will hold", ErrSeatRequired)
	}
	// THE SEAT FIRST, before anything is published or MINTED: the blinder mints
	// the company's key on a fresh node's first address, and a bad seat must
	// refuse with its own remedy and nothing left behind. Whether somebody holds
	// it is asked again in the snapshot.
	seat, err := w.humanSeat(ctx, in.Seat)
	if err != nil {
		return none, "", err
	}
	if w.blinds == nil || w.sealer == nil {
		return none, "", fmt.Errorf("iamdomain: this node can't create "+
			"invitations: it has %s", w.missingKeys())
	}
	blinder, err := w.blinds.Blinder(ctx)
	if err != nil {
		return none, "", fmt.Errorf("iamdomain: this node cannot "+
			"derive the blind an invitation's address is compared by: %w", err)
	}
	blind, err := blinder.Email(in.Email)
	if err != nil {
		return none, "", fmt.Errorf("iamdomain: blind an "+
			"invitation's address: %w", err)
	}
	id, secret, verifier, err := inviteLink(blinder, in)
	if err != nil {
		return none, "", err
	}
	// SEALED AS THE INVITATION'S OWN, there being no person yet: bound to its
	// id, so it opens as nothing else ([Sealer.SealInvitation]).
	sealed, err := w.sealer.SealInvitation(id, in.Email)
	if err != nil {
		return none, "", fmt.Errorf("iamdomain: seal an "+
			"invitation's address: %w", err)
	}
	return SealedInvitation{
		ID: id, EmailBlind: blind, EmailSealed: sealed, Verifier: verifier,
		Minted: in.Link != nil, Seat: seat, Grants: in.Grants, ExpiresAt: in.ExpiresAt,
		Unclaimed: in.Unclaimed, OpID: in.OpID, Reason: in.Reason,
	}, secret, nil
}

// InvitedSealed is what a sealed invitation came to: its link's secret is with
// whoever sealed it.
type InvitedSealed struct {
	statelog.Result

	// ID names the invitation, empty where none can be named: refused, or with an
	// outcome nobody could confirm to the asker.
	ID string

	// ExpiresAt is the deadline the invitation keeps.
	ExpiresAt fleettime.Deadline
}

// With is the issue's answer to whoever sealed it, who alone holds secret.
func (i InvitedSealed) With(secret string) InviteIssued {
	issued := InviteIssued{Result: i.Result, ID: i.ID, ExpiresAt: i.ExpiresAt}
	if i.ID != "" {
		issued.Secret = secret
	}
	return issued
}

// InviteSealed decides a sealed invitation on the rows and publishes its record,
// and what the writer may give again, as [Writer.CreateSealed] does.
func (w *Writer) InviteSealed(ctx context.Context, in SealedInvitation) (InvitedSealed, error) {
	if err := w.mayAdminister(OpInvite); err != nil {
		return InvitedSealed{}, err
	}
	if err := w.MayConfer(nil, in.Grants); err != nil {
		return InvitedSealed{}, err
	}
	limit, err := w.limitOfPeople(ctx)
	if err != nil {
		return InvitedSealed{}, err
	}
	mutation, err := EncodeInvitation(Invitation{
		V: DocumentVersion, ID: in.ID, EmailBlind: in.EmailBlind, Sealed: in.EmailSealed,
		InvitedBy: w.Actor, Grants: in.Grants,
		Verifier: in.Verifier, Seat: in.Seat,
		ExpiresAt: in.ExpiresAt, FirstPerson: in.Unclaimed,
	})
	if err != nil {
		return InvitedSealed{}, err
	}
	// THE BUCKET IS THE ADDRESS'S OWN, matching the apply: a bucket derived from
	// an empty person id would put every outstanding invitation in one sweep.
	scopeOf := func(context.Context, *sql.Tx) (ScopeSet, error) {
		return BucketScope(BucketOf(in.EmailBlind)), nil
	}
	// THIS OPERATION'S OWN INVITATION FIRST: a retry is answered with the one
	// its first attempt issued rather than refused by it. Then both tables for
	// the seat and the address, which a person or an unredeemed invitation can
	// hold.
	expires := in.ExpiresAt
	decide := func(tx *sql.Tx) (_ []byte, err error) {
		expires = in.ExpiresAt
		if err = claimedBefore(ctx, tx, in.Unclaimed); err != nil {
			return nil, err
		}
		if err = w.issuedBefore(ctx, tx, in, &expires); err != nil {
			return nil, err
		}
		if err = wholeDirectory(ctx, tx); err != nil {
			return nil, err
		}
		if err = peopleWithin(ctx, tx, limit, "", w.Fleet); err != nil {
			return nil, err
		}
		if err = taken(ctx, tx, UniqueSeat, in.Seat, ""); err != nil {
			return nil, err
		}
		if err = heldByInvitation(ctx, tx, UniqueSeat, in.Seat, w.Fleet); err != nil {
			return nil, err
		}
		if err = taken(ctx, tx, UniqueEmail, in.EmailBlind, ""); err != nil {
			return nil, err
		}
		if err = heldByInvitation(ctx, tx, UniqueEmail, in.EmailBlind, w.Fleet); err != nil {
			return nil, err
		}
		return mutation, nil
	}
	result, err := w.publishDirectory(ctx, OpInvite, "", in.OpID, in.Reason,
		scopeOf, decide)
	if err == nil && result.Collapsed {
		// Answered from the ledger, so the decide never compared this call's
		// terms or read the kept deadline: read both back from the row.
		if expires, err = w.issuedAs(ctx, in, result); err != nil {
			return InvitedSealed{Result: result}, err
		}
	}
	return InvitedSealed{Result: result, ID: in.ID, ExpiresAt: expires}, err
}

// issuedAs is the invitation an operation issued, read back after the ledger
// answered its retry ([statelog.Result.Collapsed]): the deadline it keeps, or
// [ErrOperationReused] where the key issued it on other terms. With no row,
// whether THIS NODE applied the copy decides:
//
//   - not applied: it landed but its terms cannot be read yet, so
//     [NotReadBack]; the same key retried once applied is answered in full;
//   - applied: the sweep collected it, which it does only to an invitation
//     redeemed or aged out ([Writer.Sweep]), so the link admits nobody:
//     [ErrOperationReused], never a retry that would meet the same absence.
func (w *Writer) issuedAs(ctx context.Context, in SealedInvitation,
	result statelog.Result) (fleettime.Deadline, error) {

	applied := result.Outcome == statelog.OutcomeApplied

	expires := in.ExpiresAt
	err := w.db.Read(ctx, func(tx *sql.Tx) error {
		return w.issuedBefore(ctx, tx, in, &expires)
	})
	switch {
	case errors.Is(err, errNothingToPublish):
		return expires, nil
	case err != nil:
		return fleettime.Deadline{}, err
	case applied:
		return fleettime.Deadline{}, fmt.Errorf("%w: the invitation it sent has been "+
			"used or has expired. Send a new one with a new key",
			ErrOperationReused)
	}
	return fleettime.Deadline{}, &NotReadBack{Result: result, Invitation: true}
}

// NotReadBack is a create of a person, or an invitation's issue, that LANDED
// and whose answer this node cannot read back yet: the first password link or
// the invitation's terms are rows it has not applied. Only a retry under the
// SAME key hands them back.
//
// A type of its own so no surface answers it as a mere condition, telling an
// administrator a landed create did not land and sending the retry under a
// fresh key, refused by the first attempt's values and losing the link. It
// unwraps to [statelog.ErrUnavailable], since it clears by waiting.
type NotReadBack struct {
	// Result is the write's own outcome where the caller has it, never
	// unknown: the write landed.
	Result statelog.Result

	// Invitation is an invitation's issue; false for a person's create.
	Invitation bool
}

func (e *NotReadBack) Error() string {
	made := "the person"
	if e.Invitation {
		made = "the invitation"
	}
	return "iamdomain: " + made + " this key made landed, and this node " +
		"hasn't applied it yet, so only a retry under the same key reads it back"
}

// Unwrap makes it a condition that clears by waiting ([statelog.RetryAfter]).
func (e *NotReadBack) Unwrap() error { return statelog.ErrUnavailable }

// ErrOperationReused reports an operation key that already names something
// other than what this call asks for: an invitation for another address or on
// other terms, one no longer open, or a create of a person who exists.
//
// A refusal, not a dedupe: a retry is the SAME request, so answering a different
// one with the first attempt's object would hand over somebody else's.
var ErrOperationReused = errors.New("that Idempotency-Key was already used " +
	"for a different request")

// issuedBefore answers whether the invitation an operation derives was already
// issued, in the issue's snapshot: nil where not, [errNothingToPublish] where
// this is a retry that found its own, and [ErrOperationReused] where the key
// issued something this call is not. The TERMS are compared (address, grants,
// seat): the same address on other terms is a different request reusing the key.
func (w *Writer) issuedBefore(ctx context.Context, tx *sql.Tx, in SealedInvitation,
	expiresAt *fleettime.Deadline) error {

	var (
		held              string
		expires, redeemed int64
		document          []byte
	)
	err := tx.QueryRowContext(ctx, invitationStateStatement, in.ID).
		Scan(&held, &expires, &redeemed, &document)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("iamdomain: read invitation %s: %w", in.ID, err)
	}
	stored, err := DecodeInvitation(document)
	if err != nil {
		return fmt.Errorf("iamdomain: open invitation %s: %w", in.ID, err)
	}
	switch {
	case held != in.EmailBlind || !sameGrants(stored.Grants, in.Grants) ||
		stored.Seat != in.Seat || (in.Minted && stored.Verifier != in.Verifier):
		return fmt.Errorf("%w: it sent an invitation with different "+
			"details. Use a new key for a new invitation", ErrOperationReused)
	case redeemed != 0:
		return fmt.Errorf("%w: the invitation it sent has been used",
			ErrOperationReused)
	case deadlineAt(expires).Passed(w.Fleet):
		// NO EXPIRY IS AGED OUT, for [Writer.redeemable]'s reason.
		return fmt.Errorf("%w: the invitation it sent has expired. Send a "+
			"new one with a new key", ErrOperationReused)
	}
	// THE DEADLINE IT WAS ISSUED WITH is the one its link keeps: a later retry
	// is not a later invitation.
	*expiresAt = deadlineAt(expires)
	return errNothingToPublish
}

// sameGrants reports whether two grant lists confer the same set.
func sameGrants(a, b []iam.Grant) bool {
	for _, g := range a {
		if !slices.Contains(b, g) {
			return false
		}
	}
	for _, g := range b {
		if !slices.Contains(a, g) {
			return false
		}
	}
	return true
}

// InviteIssued is what an issue answers: the write's outcome, the id the link
// is built from (the one the OPERATION derives, published by this call or its
// first attempt) and the deadline the invitation keeps.
type InviteIssued struct {
	statelog.Result
	ID string

	// Secret is the half of the link that is the credential
	// ([Blinder.InvitationSecret]); the estate keeps only its verifier. Kept
	// nowhere; a retry derives it again.
	Secret string

	ExpiresAt fleettime.Deadline
}

// heldByInvitation refuses a value an OPEN invitation holds (its address or
// its seat), naming the invitation, in a directory decide's snapshot. A
// redemption never asks, being held to the people's rows alone
// ([Writer.enrol]). Open is one predicate, [openInvitation], which the listing
// and [InvitationRow.Spent] mirror. The statement comes from
// [invitedStatements], never a caller.
//
// The FLEET'S TIME decides expiry, bound at [fleettime.Clock.DeadlinesPassedBy]:
// an invitation holds its values until every node agrees it has passed, never
// freed early by a node whose clock runs ahead (ADR-0203).
func heldByInvitation(ctx context.Context, tx *sql.Tx, field Unique, value string,
	fleet fleettime.Clock) error {

	statement, ok := invitedStatements[field]
	if !ok {
		return fmt.Errorf("iamdomain: an invitation holds an address and a "+
			"seat, and %q is neither", field)
	}
	var id string
	err := tx.QueryRowContext(ctx, statement, value, openBound(fleet)).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("iamdomain: read the open invitations holding the "+
			"%s %s: %w", field, value, err)
	}
	return &ErrTaken{Field: field, Value: value, Invitation: id}
}

// openInvitation is THE predicate an invitation is outstanding by, over
// `iam_invites` and one bound, [openBound]: not redeemed, not aged out (a zero
// expiry included). See [heldByInvitation].
const openInvitation = `redeemed_at = 0 AND expires_at > ?`

// openBound is a window's column bound on fleet, [openInvitation]'s and a
// session's absolute end's: a row stays open until the fleet is surely past
// it, exactly as [InvitationRow.Spent] and [SessionRecord.Live] judge it.
func openBound(fleet fleettime.Clock) int64 {
	return millis(windowClock(fleet).DeadlinesPassedBy())
}

// windowClock is fleet as every identity window here is minted and judged on:
// a measure erring past [fleettime.WindowClockErr] counts as none (ADR-0203).
func windowClock(fleet fleettime.Clock) fleettime.Clock {
	return fleet.WithinAtMost(fleettime.WindowClockErr)
}

// invitedStatements is the newest open invitation holding each value, each a
// seek of that value's index (0041's address, 0042's seat), in the order the
// statement takes the newest by.
var invitedStatements = map[Unique]string{
	UniqueEmail: `SELECT id FROM iam_invites WHERE email_blind = ? AND ` +
		openInvitation + ` ORDER BY created_at DESC LIMIT 1`,
	UniqueSeat: `SELECT id FROM iam_invites WHERE seat_id = ? AND ` +
		openInvitation + ` ORDER BY created_at DESC LIMIT 1`,
}

// InviteMint is what issuing an invitation needs.
type InviteMint struct {
	// Email is the address it is for, in the clear; blinded for the subject and
	// sealed for the row before anything is published.
	Email string

	// Grants are what redeeming it confers, decided ONCE by its issuer, so the
	// redemption cannot ask for more than was offered.
	Grants []iam.Grant

	// Seat is the seat redeeming it BINDS the new person to, by its handle.
	// REQUIRED ([ErrSeatRequired]): a human seat nobody and no other open
	// invitation holds. See [Writer.Invite].
	Seat string

	// ExpiresAt is when it stops being redeemable, on the fleet's time
	// ([fleettime.Clock.DeadlineIn]). REQUIRED.
	ExpiresAt fleettime.Deadline

	// OpID is the operation KEY, a uuid7, from which the invitation's id is
	// derived ([Blinder.InvitationID]).
	OpID   string
	Reason string

	// Link is a link its issuer minted, or nil for one derived from OpID: the
	// invitation takes the link's id and verifier, and the issuer, holding the
	// secret, delivers it. OpID is then the link's id.
	Link *InviteLink

	// Unclaimed refuses the invitation once anybody is enrolled
	// ([ErrClaimed]), decided in the record's own snapshot.
	Unclaimed bool
}

// InviteLink is an invitation link minted outside the engine: its id, a UUIDv7,
// and [InvitationVerifier] of its secret. The engine never holds the secret.
type InviteLink struct {
	ID       string
	Verifier string
}

// ErrClaimed refuses an invitation asked only for a company nobody is enrolled
// in ([InviteMint.Unclaimed]) once somebody is.
var ErrClaimed = errors.New("iamdomain: somebody is already enrolled in this company")

// inviteLink is the invitation's id, the secret its link carries (empty for a
// link its issuer minted) and the verifier the estate keeps.
//
// DERIVED where the engine mints the link: the id from the operation key and
// the secret from the id ([Blinder.InvitationSecret]), so a retry hands back
// the first attempt's link. A minted link brings both, and its id must be the
// operation key, so a retry is the same operation.
func inviteLink(blinder *Blinder, in InviteMint) (id, secret, verifier string, err error) {
	if link := in.Link; link != nil {
		key, keyErr := operationKey(link.ID)
		if err = keyErr; err != nil || key.String() != link.ID || in.OpID != link.ID {
			return "", "", "", fmt.Errorf("%w: a minted invitation link's id is "+
				"a UUIDv7 and the operation key", ErrInvalid)
		}
		if raw, decodeErr := hex.DecodeString(link.Verifier); decodeErr != nil ||
			len(raw) != sha256.Size || link.Verifier != strings.ToLower(link.Verifier) {
			return "", "", "", fmt.Errorf("%w: a minted invitation link's verifier "+
				"is the 64 lowercase hex characters of its secret's SHA-256", ErrInvalid)
		}
		return link.ID, "", link.Verifier, nil
	}
	// THE ID IS THE OPERATION'S, derived before anything is minted: a key that
	// is not a uuid7 is refused here, with nothing left behind.
	if id, err = blinder.InvitationID(in.OpID); err != nil {
		return "", "", "", err
	}
	if secret, err = blinder.InvitationSecret(id); err != nil {
		return "", "", "", err
	}
	return id, secret, InvitationVerifier(secret), nil
}

// ErrPeopleLimit refuses an invitation or a create past the most people the
// company may hold, a limit whatever runs the engine set.
var ErrPeopleLimit = errors.New("iamdomain: the company holds as many people as it may")

// limitOfPeople is the people limit, nil where none is set.
func (w *Writer) limitOfPeople(ctx context.Context) (*int, error) {
	if w.peopleLimit == nil {
		return nil, nil
	}
	limit, set, err := w.peopleLimit(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: the company's people limit could not be read: %w",
			statelog.ErrUnavailable, err)
	}
	if !set {
		return nil, nil
	}
	return &limit, nil
}

// peopleWithin refuses one more person where the company already holds limit:
// its persons at every stage (a retired one is reinstated by a stage change
// nothing counts), except aside, and its open invitations. Every add is on the
// directory subject, so two racing are decided one after the other.
func peopleWithin(ctx context.Context, tx *sql.Tx, limit *int, except string, fleet fleettime.Clock) error {
	if limit == nil {
		return nil
	}
	var held int
	if err := tx.QueryRowContext(ctx, peopleHeldStatement, string(iam.KindPerson),
		except, openBound(fleet)).Scan(&held); err != nil {
		return fmt.Errorf("iamdomain: count the company's people: %w", err)
	}
	if held >= *limit {
		return fmt.Errorf("%w: it holds %d people and open invitations, and its limit is %d",
			ErrPeopleLimit, held, *limit)
	}
	return nil
}

// peopleHeldStatement counts what a people limit counts.
const peopleHeldStatement = `SELECT
	(SELECT COUNT(*) FROM iam_people WHERE kind = ? AND id <> ?) +
	(SELECT COUNT(*) FROM iam_invites WHERE ` + openInvitation + `)`

// claimedBefore refuses an invitation asked only for an unclaimed company
// ([InviteMint.Unclaimed]) where a person already holds a row.
func claimedBefore(ctx context.Context, tx *sql.Tx, unclaimed bool) error {
	if !unclaimed {
		return nil
	}
	var held bool
	if err := tx.QueryRowContext(ctx, anyPersonStatement, string(iam.KindPerson)).
		Scan(&held); err != nil {
		return fmt.Errorf("iamdomain: read whether a person is enrolled: %w", err)
	}
	if held {
		return ErrClaimed
	}
	return nil
}

// CancelInvitation withdraws an invitation nobody has redeemed (open, or aged
// out and not yet collected), so its link opens nothing and the address AND the
// seat it held are free the moment the record lands. It rides the directory
// subject, where both are held, so a racing issue contends at the broker; it
// takes nothing, so it skips [wholeDirectory] for [Writer.Remove]'s reason. An
// invitation it does not hold is [ErrNoInvitation] (never issued, cancelled or
// collected, which a link cannot tell apart), a redeemed one
// [InvitationRedeemed]: what undoes it is removing that person.
func (w *Writer) CancelInvitation(ctx context.Context, id, opID, reason string) (
	statelog.Result, error) {

	if err := w.mayAdminister(OpCancel); err != nil {
		return statelog.Result{}, err
	}
	if id == "" || opID == "" {
		return statelog.Result{}, errors.New("iamdomain: cancelling an " +
			"invitation needs its id and an operation id")
	}
	// THE BUCKET IS THE ADDRESS'S, as the issue's was; an invitation this
	// snapshot lacks has none and the decide refuses it, so the id's bucket is
	// only a scope that encodes.
	scopeOf := func(ctx context.Context, tx *sql.Tx) (ScopeSet, error) {
		held, found, err := invitationIn(ctx, tx, id)
		if err != nil || !found {
			return BucketScope(BucketOf(id)), err
		}
		return BucketScope(BucketOf(held.Blind)), nil
	}
	decide := func(tx *sql.Tx) ([]byte, error) {
		held, found, err := invitationIn(ctx, tx, id)
		switch {
		case err != nil:
			return nil, err
		case !found:
			return nil, fmt.Errorf("%w: %s", ErrNoInvitation, id)
		case held.Person != "":
			return nil, &InvitationRedeemed{ID: id, Person: held.Person}
		}
		return EncodeCancellation(Cancellation{
			V: DocumentVersion, Invitation: id, EmailBlind: held.Blind,
		})
	}
	return w.publishDirectory(ctx, OpCancel, "", opID, reason, scopeOf, decide)
}

// invitationInStatement is one invitation's address blind and redeemer, by key.
const invitationInStatement = `
	SELECT email_blind, person_id FROM iam_invites WHERE id = ?`

// invitationIn is the address blind and redeemer of one invitation, in a
// decide's snapshot; false for an id it does not hold.
func invitationIn(ctx context.Context, tx *sql.Tx, id string) (
	InvitationRow, bool, error) {

	var held InvitationRow
	err := tx.QueryRowContext(ctx, invitationInStatement, id).
		Scan(&held.Blind, &held.Person)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return InvitationRow{}, false, nil
	case err != nil:
		return InvitationRow{}, false, fmt.Errorf("iamdomain: read "+
			"invitation %s: %w", id, err)
	}
	return held, true, nil
}

// ErrNoInvitation reports an invitation this estate does not hold: never
// issued, cancelled, or collected by the sweep.
var ErrNoInvitation = errors.New("no such invitation")

// InvitationRedeemed refuses the cancellation of an invitation somebody
// redeemed, naming the person it created.
type InvitationRedeemed struct {
	ID     string
	Person string
}

func (e *InvitationRedeemed) Error() string {
	return fmt.Sprintf("iamdomain: invitation %s was redeemed and created "+
		"person %s — it cannot be cancelled; remove the person instead",
		e.ID, e.Person)
}

// SetPassword replaces a person's password and moves their revocation epoch,
// in ONE record ([OpPassword]): every session and machine token they hold ends
// with the password it replaces. Both callers, a person CHANGING their own and
// one SPENDING a reset link, set a password somebody else may have had, and
// both revoke every reset link, so a link is never a second way back in.
//
// No grant: neither caller holds one. [PasswordSet.Check] bounds it, run in the
// record's snapshot, so a password changed since the proof, or a link spent by
// another tab, is refused with nothing published.
func (w *Writer) SetPassword(ctx context.Context, in PasswordSet) (
	statelog.Result, error) {

	ended, err := w.setPassword(ctx, in)
	return ended.Result, err
}

// setPassword is [Writer.SetPassword], answering the epoch it ended their
// sessions at too.
func (w *Writer) setPassword(ctx context.Context, in PasswordSet) (Ended, error) {
	switch {
	case in.PersonID == "" || in.OpID == "":
		return Ended{}, errors.New("iamdomain: setting a password " +
			"needs a person and an operation id")
	case in.CredentialID == "":
		return Ended{}, errors.New("iamdomain: setting a password " +
			"needs the id of the credential its digest was sealed as")
	}
	rec, err := w.record(PersonSubject(in.PersonID), OpPassword, in.PersonID,
		PeopleScope(in.PersonID), nil, in.Reason)
	if err != nil {
		return Ended{}, err
	}
	var current, epoch uint64
	decide := func(tx *sql.Tx) error {
		person, err := heldPerson(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		if person.Kind != iam.KindPerson {
			return forbidden("only people have passwords").
				about("%s is a %s", in.PersonID, person.Kind)
		}
		counters, err := countersOf(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		if in.Check != nil {
			if err = in.Check(person, counters); err != nil {
				return err
			}
		}
		current = counters.Epoch
		if epoch, _, err = w.numberPast(ctx, tx, current); err != nil {
			return err
		}
		now := w.Now()
		kept := make([]Credential, 0, len(person.Credentials)+1)
		for _, c := range RevokeResetLinks(person.Credentials, now) {
			// REPLACED, not revoked: a second password on the row would
			// be a second password that works.
			if c.Method == MethodPassword {
				continue
			}
			if c.Method == MethodReset && c.ID == in.Spends {
				c.Spent = true
			}
			kept = append(kept, c)
		}
		kept = append(kept, Credential{
			V: DocumentVersion, ID: in.CredentialID, Method: MethodPassword,
			Verifier: in.Verifier,
		})
		if person.Credentials, err = fitHeld(kept, w.Fleet, counters, ErrInvalid); err != nil {
			return err
		}
		rec.Mutation, err = EncodePasswordChange(PasswordChange{
			V: DocumentVersion, Person: person, Epoch: epoch,
		})
		return err
	}
	result, unwritten := w.publish(ctx,
		w.request(ctx, &rec, in.OpID, statelog.PatternArbitrated, decide))
	return Ended{Result: result, Epoch: w.standsAt(ctx, result, epochMoved(in.PersonID, current, epoch,
		func(mutation []byte) (uint64, error) {
			c, err := DecodePasswordChange(mutation)
			return c.Epoch, err
		}))}, unwritten
}

// RevokeResetLinks answers a copy of held with every outstanding reset link
// revoked at now. Three records end a person's links through it: a password
// set ([Writer.SetPassword]), a new link's issue (one per person), and an edit
// ADDING a grant ([Writer.UpdatePerson]), since a link was judged against its
// issuer's grants at its issue. What ends sessions and tokens ends links by
// moving a counter instead ([Credential.EndedBy]).
func RevokeResetLinks(held []Credential, now time.Time) []Credential {
	out := slices.Clone(held)
	for i, c := range out {
		if c.Method == MethodReset && c.RevokedAt.IsZero() {
			out[i].RevokedAt = now
		}
	}
	return out
}

// PasswordSet is what replacing somebody's password needs.
type PasswordSet struct {
	PersonID string

	// CredentialID is the new password's credential, minted by the caller,
	// whose seal binds the digest to it and which names it as what a session it
	// then opens was proved by, and Verifier that sealed digest
	// ([MethodPassword]), never the password.
	CredentialID string
	Verifier     string

	// Check is the caller's proof, judged in the record's snapshot against the
	// person and their [Counters], for [CredentialSet.Apply]'s reason. It may
	// refuse; it forms nothing.
	Check func(Person, Counters) error

	// Spends is the reset link this password is set from, marked
	// [Credential.Spent]; empty for a person changing their own.
	Spends string

	OpID   string
	Reason string
}

// UpdatePerson rewrites one person's document (grants, name), forming the new
// whole INSIDE the snapshot, for [Writer.SetCredentials]'s reason. It changes
// what a person holds, never their kind or stage ([keepsStanding]).
//
// The self-escalation rule is enforced HERE, the last frame every path passes:
// nobody confers a grant they do not hold, themselves included
// ([Writer.MayConfer]). A grant gained ([grantDelta]) revokes every outstanding
// reset link in the same record: a link was judged against its issuer's grants
// at its issue, and its issuer can spend it. Taking one away revokes nothing.
func (w *Writer) UpdatePerson(ctx context.Context, in PersonUpdate) (
	statelog.Result, error) {

	if err := w.mayAdminister(OpUpdate); err != nil {
		return statelog.Result{}, err
	}
	switch {
	case in.PersonID == "" || in.OpID == "":
		return statelog.Result{}, errors.New("iamdomain: updating a person " +
			"needs a person and an operation id")
	case in.Apply == nil:
		return statelog.Result{}, errors.New("iamdomain: updating a person " +
			"needs the function that forms the new document inside the " +
			"snapshot — a caller holding the current one read it in another " +
			"transaction, which is the pairing the write authority forbids")
	}
	// THE NAME IS SEALED ONCE, BEFORE THE DECIDE: a rerun would draw a fresh
	// nonce.
	sealedName := in.NameSealed
	if in.Name != nil {
		var err error
		if sealedName, err = w.SealName(in.PersonID, *in.Name); err != nil {
			return statelog.Result{}, err
		}
	}
	var mutation []byte
	// THE LAST RUN'S BEFORE AND AFTER, the pair the landed record carries.
	var before, after []iam.Grant
	decide := func(tx *sql.Tx) (err error) {
		person, err := heldPerson(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		if sealedName != "" {
			person.NameSealed = sealedName
		}
		updated, err := in.Apply(person)
		if err != nil {
			return err
		}
		if err = keepsStanding(person, updated); err != nil {
			return err
		}
		if err = w.MayConfer(person.Grants, updated.Grants); err != nil {
			return err
		}
		added, _ := grantDelta(person.Grants, updated.Grants)
		counters, err := countersOf(ctx, tx, in.PersonID)
		if err != nil {
			return err
		}
		// A RESET LINK THIS RECORD ISSUES IS STAMPED WITH THE COUNTERS, as a
		// token is.
		updated.Credentials = stampIssued(person.Credentials,
			updated.Credentials, counters)
		// A GRANT GAINED ENDS EVERY OUTSTANDING RESET LINK, in this record.
		if len(added) > 0 {
			updated.Credentials = RevokeResetLinks(updated.Credentials, w.Now())
		}
		if updated.Credentials, err = fitHeld(updated.Credentials, w.Fleet,
			counters, ErrInvalid); err != nil {
			return err
		}
		before, after = slices.Clone(person.Grants), slices.Clone(updated.Grants)
		mutation, err = EncodePerson(updated)
		return err
	}
	rec, err := w.record(PersonSubject(in.PersonID), OpUpdate, in.PersonID,
		PeopleScope(in.PersonID), nil, in.Reason)
	if err != nil {
		return statelog.Result{}, err
	}
	req := w.request(ctx, &rec, in.OpID, statelog.PatternArbitrated, func(tx *sql.Tx) (err error) {
		if err = decide(tx); err != nil {
			return err
		}
		rec.Mutation = mutation
		return nil
	})
	result, err := w.publish(ctx, req)
	// ONE ROW PER WRITE THAT MOVED A GRANT, none for a name-only change: it
	// answers "who can do what, and since when".
	if added, removed := grantDelta(before, after); len(added)+len(removed) > 0 {
		w.announce(ctx, result, err, types.IAMGrantsChanged{
			Person: in.PersonID, Added: added, Removed: removed, By: w.Actor,
			OperatorID: w.OperatorID, Version: result.Position.Packed(),
		})
	}
	return result, err
}

// keepsStanding refuses a content record that would move what a person IS
// rather than what they hold. A KIND never changes: login grammar, address
// requirement and seat rule were judged for the kind created, and the applier
// writes whatever kind a document states; the remedy is a removal and a new
// create. A STAGE moves only through [Writer.SetStage], which ends what a stage
// that may not act holds ([StatusChange.Epoch]); moved here, a suspension would
// end no session or token.
func keepsStanding(held, updated Person) error {
	switch {
	case updated.Kind != held.Kind:
		return fmt.Errorf("%w: an account's kind can't change (this one is a "+
			"%s). Remove it and add a %s instead", ErrInvalid,
			held.Kind, updated.Kind)
	case updated.Stage != held.Stage:
		return fmt.Errorf("%w: a stage can't be changed with an edit. Use a "+
			"stage change instead", ErrInvalid)
	}
	return nil
}

// MayConfer refuses a change that ADDS a grant this writer's party does not
// hold, compared through [iam.Expand]. Only additions are checked: nobody
// escalates by narrowing, and whoever may edit a row must be able to withdraw
// what a leaver held. An unknown name (a newer peer's) may be kept and removed,
// never added, for [iam.Principal.Can]'s reason. A permission the party lacks
// is named ([Refusal.Grants]); an unknown name names none.
//
// Exported for the surface that asks it before an edit's first record, so an
// edit moving a seat or login first is refused with nothing moved; the
// record's decide asks again in its snapshot, the authority.
func (w *Writer) MayConfer(before, after []iam.Grant) error {
	held := iam.Expand(before)
	for _, g := range after {
		if slices.Contains(held, g) || w.Can(g) {
			continue
		}
		if !g.Valid() {
			return forbidden("%s", iam.NotAGrant(g))
		}
		return needs([]iam.Grant{g}, "you can't give %s because you don't "+
			"have it", g).about("the party holds %s", grantWords(w.Grants))
	}
	return nil
}

// SealName is name sealed as personID's, never empty: "" is a name to set, too.
func (w *Writer) SealName(personID, name string) (string, error) {
	if len(name) > MaxName {
		return "", fmt.Errorf("%w: the name is %d bytes, and the limit is %d", ErrInvalid, len(name), MaxName)
	}
	if w.sealer == nil {
		return "", fmt.Errorf("iamdomain: this node can't change names: it has %s", w.missingKeys())
	}
	return w.sealer.Seal(personID, FieldName, name)
}

// PersonUpdate is what rewriting one person's document needs.
type PersonUpdate struct {
	PersonID string

	// Name is a new name in the CLEAR, or nil to leave it ("" is a real
	// setting). Sealed once before the decide and placed on the document
	// [PersonUpdate.Apply] is handed, which may still overwrite it.
	Name *string

	// NameSealed is a new name as another node sealed it ([Writer.SealName]), empty
	// for none.
	NameSealed string

	// Apply forms the new document from the current one INSIDE the snapshot, a
	// function for [CredentialSet.Apply]'s reason. It may refuse, unwrapped,
	// for anything this package cannot judge, but may NOT move the kind or
	// stage ([keepsStanding]). On a COLLAPSED result what it formed may not be
	// what landed, as for [CredentialSet.Apply].
	Apply func(Person) (Person, error)

	OpID   string
	Reason string
}
