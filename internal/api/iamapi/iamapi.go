// Package iamapi serves the company's identity directory over HTTP.
//
// # Always guarded, reads included
//
// For the reason /secrets guards its listing: a map of who can reach a
// company and how is worth as much to an attacker as the grants themselves.
// There is no anonymous posture here and no read that skips the guard —
// internal/api/auth's exemption list is the whole of what is unguarded, and
// nothing under /iam is on it.
//
// # Two parties ask, and they are not the same party
//
// The person a row is ABOUT, and an admin. internal/authz holds that as one
// class rather than a condition here (`directory`), so a REST route and a
// socket frame cannot answer it differently — and the object
// a route names is a person ID, never a login, because a login is a value
// somebody changes and a self check against a mutable name opens the wrong
// row the day they swap.
//
// # A write waits for this node's own apply
//
// The administrator's next read is almost always against the node they just
// wrote through, so `200` means the rows they are about to read are the rows
// this write produced. A node that has not applied it yet answers `202` with
// the position, which is the honest version of the same promise: the record
// is durable and every node will apply it, and reading at that position is
// what makes it visible. `503` carries the op id, because the only safe retry
// is the SAME one.
//
// # Nothing here opens a sealed value it was not asked to
//
// A name and an address are ciphertext in every row, sealed under the fleet
// keyring. So the listing opens them for the page it returns and nothing more,
// and a value this node's keyring cannot open is reported as SEALED rather
// than as a failure — a state a caller renders, not an outage they retry. A
// removed person has nothing left to open: the removal erased their sealed
// values from every row.
// The Opener is required: without one every person would render as sealed.
//
// # Reads are scoped, and a seat is not a secret
//
// GET /iam/seats (iam.seats.read) shows every human seat's name and kind to
// anybody the guard resolved, since the org chart already shows them; who holds
// a seat is shown only to an admin and the holder, and open invitations and
// ?unheld=true are admin's alone (ADR-0033: one `directory` class, no separate
// reader). The seats come from one snapshot (iamdomain.Reader.SeatClaims,
// folded by ClaimsBySeat), and two rows on one seat are a 503, never a pick.
// GET /iam/node-tokens lists this node's Tier A token labels, never values,
// joined to their directory rows and marked company_writer per
// api.auth.company_writers (ADR-0030).
//
// # Nothing is conferred by default, and nobody edits their own grants
//
// grants is required on a create and an invitation, because a default would be
// a decision nobody saw being made. The directory write has no self path: the
// mount names no object and the verb's class ignores one, and the record layer
// refuses it a third time, since a caller may not confer a grant they do not
// hold. A person is never created or invited without a seat (ADR-0032): the
// missing seat is 400 seat_required before any key is read or link minted.
// A seat an open invitation holds is 409 naming it in the invitation field,
// the id its DELETE takes, never in the sentence; a node running no company
// is 409 no_active_revision (iamdomain.ErrNoCompany), not a 503 no wait clears.
//
// # A create is named by its key
//
// The person and the invitation are derived from the operation's key
// (iamdomain.CreatedPersonID, Blinder.InvitationID), so the retry an unknown
// answer asks for names what the first attempt may have created and hands back
// the same link. The key must be a uuid7, and the same key on another body is
// 409. A create is one record under a step of its key bound to the request:
// every create shares the directory's one subject, and the ledger answers an
// operation it holds before any decide runs. A mint and a password reset read
// no key, since a replay could not hand back a secret the first attempt showed
// once.
//
// # A refusal is answered by what lifts it
//
// iamdomain.Refusal: a missing permission is 403 unauthorized naming the grants
// (authz.RefusalFields); the record's own rule is 403 forbidden with no reason,
// because told to ask an administrator, an administrator was misled. A bare
// ErrRefused is an unclassified 500. Every 503 takes its hint from
// auth.RetryIdentity over its cause, none where no wait clears it, or, for a
// condition of the node that the state log didn't refuse over (a coordination
// store that didn't answer), from operator.AnswerCondition; an AST gate refuses a
// bare 503.
//
// # A mint's owner is the route's
//
// ?person= or the caller, never a body field, or anybody could mint on anybody
// by asking about themselves. A request that presented a machine token may not
// mint, since the token would renew itself with nobody present; it revokes only
// machine tokens, never its owner's password or second factor.
package iamapi

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api.iam")

// Directory is the read side this surface needs.
//
// CONSUMER-DEFINED and kept to what the routes read: internal/iamdomain's
// reader answers more than this — a sign-in's keyed lookups among them — and
// those are exactly what must not be reachable from a route. Naming each
// method here is what keeps the enumeration-safe half of that package out of
// an HTTP handler.
type Directory interface {
	People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)
	Person(ctx context.Context, id string) (iamdomain.PersonRow, error)

	// Holdings is a page of the directory with what each active person proves
	// themselves with, in one snapshot, which `GET /iam/check` walks.
	Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error)
	Credentials(ctx context.Context, personID string) ([]iamdomain.CredentialRow, error)
	Sessions(ctx context.Context, personID string) ([]iamdomain.SessionRecord, error)
	History(ctx context.Context, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error)
	PositionAt(ctx context.Context, at time.Time) (uint64, error)

	// PersonByLogin names who holds a login on this node, which the node
	// tokens listing asks of every `token:<id>` login.
	PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error)

	// SeatClaims is everybody bound to a seat and every OPEN invitation
	// onto one, read in ONE snapshot and judged open on fleet — which the seat
	// listing joins to the running company's human seats. One read because
	// a redemption spends its invitation and binds its person in one record:
	// read apart, a redemption landing between the two showed its seat as
	// held by neither, a vacancy offered to the next administrator.
	SeatClaims(ctx context.Context, fleet fleettime.Clock) (iamdomain.SeatClaims, error)

	// Invitations is one page of the invitations this estate holds.
	Invitations(ctx context.Context, q iamdomain.InvitationsQuery) (
		iamdomain.InvitationPage, error)
}

// Writer is one party's authority to change the identity estate, as this
// surface uses it.
//
// CONSUMER-DEFINED, and what it deliberately leaves out is [Writer.As]: that
// is how a PARTY is chosen, and a route that could choose one would be a
// route that could act as somebody else. The engine hands this surface an
// [Authority] instead, one writer per caller.
//
// EVERY WRITE ANSWERS ITS WHOLE [statelog.Result]. It used to answer a bare
// position, which cannot tell `applied` and `pending` from `unknown` — so an
// unknown outcome read as 200, and the removal, the revocation and the reset
// announced beside it had not necessarily happened.
type Writer interface {
	// Create creates a person or a service account in one record, and
	// answers a created PERSON's first password link beside the outcome —
	// derived under the company's key, which this surface does not hold, so
	// the domain is the only party that can hand it back.
	Create(ctx context.Context, in iamdomain.Creation) (iamdomain.Created, error)
	EditPerson(ctx context.Context, in iamdomain.PersonEdit) (statelog.Result, error)
	SetStage(ctx context.Context, personID string, stage iam.Stage,
		opID, reason string) (statelog.Result, error)
	RevokeCredential(ctx context.Context, in iamdomain.CredentialRevocation) (
		iamdomain.CredentialRevoked, error)
	ResetSecondFactor(ctx context.Context, in iamdomain.SecondFactorReset) (statelog.Result, error)
	IssuePasswordLink(ctx context.Context, in iamdomain.PasswordLinkIssue) (statelog.Result, error)
	MintToken(ctx context.Context, in iamdomain.TokenMint) (iamdomain.TokenMinted, error)

	// SetIdentity changes a person's login, their seat binding, or both,
	// in ONE record — so a refusal changes nothing, and the value given
	// up is freed by the record that takes the new one.
	SetIdentity(ctx context.Context, in iamdomain.IdentityEdit) (statelog.Result, error)
	Invite(ctx context.Context, in iamdomain.InviteMint) (iamdomain.InviteIssued, error)

	// CancelInvitation withdraws an invitation nobody has redeemed.
	CancelInvitation(ctx context.Context, id, opID, reason string) (statelog.Result, error)

	// MayConfer is the record's own conferral rule, asked BEFORE the first
	// record of an edit that moves a login or a seat ahead of its grants —
	// so a grant the caller may not confer is refused with nothing moved.
	MayConfer(before, after []iam.Grant) error

	Revoke(ctx context.Context, personID, opID, reason string) (statelog.Result, error)

	// SetIssuerLink removes a person's issuer link, the one change to a link
	// this surface makes: nobody links an account for somebody else
	// (ADR-0185, [iamdomain.Writer.SetIssuerLink]).
	SetIssuerLink(ctx context.Context, in iamdomain.IssuerLinkEdit) (statelog.Result, error)
	InvalidateAll(ctx context.Context, opID, reason string) (iamdomain.Ended, error)
	Remove(ctx context.Context, personID, opID, reason string) (statelog.Result, error)
}

// Authority hands this surface one party's [Writer].
//
// A FUNCTION rather than a writer: the author of an identity record belongs to
// the WRITER, never the call (a trail whose author the caller chooses is not a
// trail), so a surface serving many parties takes one each.
//
// THE GRANTS TRAVEL WITH THE PARTY: internal/iamdomain refuses a record the
// party may not author and a grant it does not hold, so a handler that skipped
// its own check still cannot make somebody an administrator.
//
// THE PARTY IS THE PRINCIPAL, WHOLE ([iam.ActorFor] derives the recorded name,
// credential and grants from it): never a field the handler fills in.
type Authority func(principal iam.Principal) Writer

// Opener opens one of a person's sealed values — [iamdomain.Sealer], over this
// node's keyring.
//
// NO CONTEXT, because nothing is fetched: the keyring is this process's own,
// so opening a value is arithmetic that either succeeds or names a value this
// ring cannot open. See [Service.open].
type Opener interface {
	Open(personID string, field iamdomain.Field, sealed string) (string, error)

	// OpenInvitation opens the address an invitation was issued to, sealed
	// as the INVITATION's own because there is no person yet
	// ([iamdomain.Sealer.SealInvitation]).
	OpenInvitation(invitationID, sealed string) (string, error)

	// Holds reports whether this node's keyring has the key a sealed value
	// names ([iamdomain.Sealer.Holds]).
	Holds(keyID string) bool
}

// Keys is the company's own keys, which sign what lets a person in.
type Keys interface {
	// SignOut has nothing count any more that one of them signed for a person before it was called, for the operation called op, and answers which
	// servers don't go by the new one yet. Called again for the same operation it makes no other.
	SignOut(ctx context.Context, op string) ([]fleetkeys.Waiting, error)
}

// Audit is where this surface's identity facts go: a credential minted or
// revoked, a second factor reset, a session ended by somebody other than its
// holder.
//
// ONE METHOD, because everything this surface records was authored by a
// caller the guard resolved: there is no failed attempt here to count, only a
// write to announce. internal/iam/authevents' Trail is what a running node
// hands in.
type Audit interface {
	Emit(ctx context.Context, payload events.Payload)
}

// Options is what this surface is built from.
type Options struct {
	// Directory and Authority are required: a surface with a reader and
	// no writer would serve a directory nobody can change, and one with a
	// writer and no reader could not answer what it just wrote.
	Directory Directory
	Authority Authority

	// Opener opens a person's sealed name and address. REQUIRED: every
	// node holds the keyring, so a surface that opened nothing would
	// render every person in the company as sealed — a posture no running
	// node is in, and the look of a keyring nobody has.
	Opener Opener

	// Keys signs everybody out. REQUIRED: every node has them, and without them a session that somebody made with a key that got out would
	// outlast the request that is to end it.
	Keys Keys

	// ExternalBase is `api.external_url`, which is what every link this
	// surface hands out is built from: an invitation's, a password reset
	// link's, and the first password link a PERSON's create issues.
	//
	// OPTIONAL, AND ITS ABSENCE REFUSES THE GESTURES THAT HAND OUT A LINK
	// rather than the surface. The rest of the directory — reading it,
	// granting, suspending, revoking, creating a service account — needs no
	// external address at all; those three do, because a link built from a
	// bind address is one nobody outside the host can follow and the engine
	// reads no scheme or host off a request. Refusing to build over it would
	// take the directory down for a setting that affects three gestures,
	// each of which names it ([Service.linksPoint]).
	ExternalBase string

	// Bindings classifies one person's seat binding for the
	// dangling-binding arm of the report. See [Bindings].
	//
	// NIL-ABLE, AND THE ABSENCE IS THE THIRD VALUE: a node that cannot
	// ask skips the arm rather than guessing.
	Bindings Bindings

	// Seats is the company this node runs, which `GET /iam/seats` lists
	// the human seats of. REQUIRED: every node that serves this surface
	// applies the company it runs, and a listing with no company to read
	// would answer an empty list that reads as a company with no seats.
	Seats Seats

	// Admin is this node's own `api.auth.admin`, which the report reads to
	// say whose admin this node clamps away: a row holding admin on a node
	// that refuses it declares a permission this node does not honour.
	// The zero is a node whose posture nobody set, which config refuses on
	// a node that serves, and which the report reads as clamping nothing
	// rather than guessing.
	Admin iam.AdminPosture

	// TokenIDs is THIS NODE's Tier A token labels — never their values —
	// which `GET /iam/node-tokens` joins to the directory rows holding
	// their logins. REQUIRED: every node that serves this surface holds at
	// least one Tier A token (config refuses a serving node without), so a
	// surface handed none would answer an empty list that reads as a node
	// with nothing to bind, which no serving node is.
	TokenIDs func() []string

	// CompanyWriters is THIS NODE's `api.auth.company_writers`: the Tier A
	// token ids a managed company document names as its only writers
	// (ADR-0030), which `GET /iam/node-tokens` answers beside the labels.
	// Empty where the document is not managed — a real posture, and the
	// default.
	CompanyWriters []string

	// Audit records what this surface changed. REQUIRED: the directory is
	// where credentials are minted and sessions ended by somebody else,
	// and a surface that announced none of it would leave the live feed
	// silent about the writes an investigation looks for first.
	Audit Audit

	// Mail hands an issued invitation to the platform mail hook (ADR-0189).
	// NIL-ABLE, AND NIL IS PLATFORM MAIL OFF: the link is answered for its
	// issuer to send, as it always is.
	Mail Mailer

	// Now is the clock, injectable so a case can pin an expiry.
	Now func() time.Time

	// Elsewhere reports that this node's own copy of the directory is out of
	// service, so [Authority]'s writer makes the changes that take access away or
	// give it through another node and refuses every other
	// ([iamdomain.ErrOwnCopyNeeded]). Nil never is.
	Elsewhere func(context.Context) bool

	// Fleet is the fleet's time every window this surface mints or judges is
	// on: a session's liveness, and a reset link's, a first password link's,
	// an invitation's and a token's expiry (ADR-0203), held to
	// [fleettime.WindowClockErr]. Required: the engine's FleetTime().
	Fleet fleettime.Clock

	// Withheld refuses a use of a feature whatever runs the engine
	// withholds (ADR-0209): the identity trail is the audit log's. Nil
	// withholds none.
	Withheld func(coord.Feature) error
}

// Mailer queues an invitation's mail: the engine names the company and the
// inviter as the chart does, and refuses (platformmail.ErrRefused,
// platformmail.ErrFull) a mail it cannot queue.
type Mailer interface {
	MailInvitation(ctx context.Context, inv platformmail.Invitation, inviter iam.Principal) error
	// WithdrawInvitation takes a cancelled invitation's mail off the queue.
	WithdrawInvitation(ctx context.Context, id string) error
}

// Service is the surface.
type Service struct {
	directory Directory
	authority Authority
	opener    Opener
	keys      Keys
	external  string
	bindings  Bindings
	seats     Seats
	admin     iam.AdminPosture
	tokens    func() []string
	writers   []string
	audit     Audit
	mail      Mailer
	now       func() time.Time
	fleet     fleettime.Clock
	withheld  func(coord.Feature) error
	elsewhere func(context.Context) bool
}

// New builds it, or says which half is missing.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Directory == nil:
		return nil, errors.New("iamapi: this surface needs the identity " +
			"directory's read side")
	case opts.Authority == nil:
		return nil, errors.New("iamapi: this surface needs an authority: a " +
			"writer per caller, because an identity record's author is a " +
			"property of the writer and never of the call")
	case opts.Opener == nil:
		return nil, errors.New("iamapi: this surface needs the keyring's " +
			"opener, since without it every person in the directory would render " +
			"as sealed")
	case opts.Keys == nil:
		return nil, errors.New("iamapi: this surface needs the company's own keys, since " +
			"without them signing everybody out would leave in whoever has an older one")
	case opts.Audit == nil:
		return nil, errors.New("iamapi: this surface needs an audit trail: it " +
			"mints and revokes credentials and ends other people's sessions, " +
			"and a directory that announced none of it would leave the live " +
			"feed silent about exactly those writes")
	case opts.TokenIDs == nil:
		return nil, errors.New("iamapi: this surface needs this node's Tier A " +
			"token labels: /iam/node-tokens answers which directory row each " +
			"one acts through, and an empty list would read as a node with no " +
			"token to bind")
	case opts.Seats == nil:
		return nil, errors.New("iamapi: this surface needs the company this " +
			"node runs: /iam/seats lists its human seats, and an empty list " +
			"would read as a company with none")
	case opts.Fleet.IsZero():
		return nil, errors.New("iamapi: Options.Fleet is unset; pass the engine's FleetTime()")
	}
	s := &Service{
		directory: opts.Directory, authority: opts.Authority,
		opener:   opts.Opener,
		keys:     opts.Keys,
		external: opts.ExternalBase, bindings: opts.Bindings, seats: opts.Seats,
		admin: opts.Admin, tokens: opts.TokenIDs,
		writers: sortedWriters(opts.CompanyWriters),
		audit:   opts.Audit,
		mail:    opts.Mail,
		now:     opts.Now,
		fleet:   opts.Fleet.WithinAtMost(fleettime.WindowClockErr), withheld: opts.Withheld,
		elsewhere: opts.Elsewhere,
	}
	if s.elsewhere == nil {
		s.elsewhere = func(context.Context) bool { return false }
	}
	if s.now == nil {
		s.now = func() time.Time { return time.Now().UTC() }
	}
	return s, nil
}

// sortedWriters is a managed document's writer ids as `GET /iam/node-tokens`
// answers them: sorted like the labels beside them, and an empty list rather
// than null where the document is not managed, so the field is always a list.
func sortedWriters(ids []string) []string {
	out := slices.Clone(ids)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return out
}

// writerFor is the caller's own authority to change this estate.
//
// IT TAKES THE PRINCIPAL FROM THE CONTEXT and never from a body, which is the
// whole of what makes the trail one: [iam.ActorFor] resolves a person to their
// seat handle or their login and states the KIND as a column, so a write by
// somebody at a dashboard and a write by the same person's token are two rows
// naming one party rather than two parties three rows apart.
func (s *Service) writerFor(ctx context.Context) (Writer, bool) {
	principal, how := iam.From(ctx)
	if how != iam.Resolved {
		return nil, false
	}
	return s.authority(principal), true
}

// open opens one sealed value into something a screen can render, and whether
// it did.
//
// A VALUE THAT DOES NOT OPEN IS NOT AN OUTAGE: it is under one of the fleet's
// keys that this node can't open, and the person is still somebody it knows. So
// it renders as sealed, is logged, and never takes the listing down over one row.
func (s *Service) open(ctx context.Context, personID string,
	field iamdomain.Field, sealed []byte) (string, bool) {

	if len(sealed) == 0 {
		return "", true
	}
	opened, err := s.opener.Open(personID, field, string(sealed))
	if err != nil {
		log.WarnContext(ctx, "api_iam_unseal_failed",
			"person", personID, "field", string(field), "error", err)
		return "", false
	}
	return opened, true
}
