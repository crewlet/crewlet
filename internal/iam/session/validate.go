package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Directory is what this node's own replicated copy of the identity estate
// says about one bearer.
//
// ONE METHOD AND ONE READ, because the six facts below have to be read in ONE
// snapshot: a revocation landing between a session read and a person read
// would produce a verdict that never existed at any instant. It is also the
// only shape in which "the replicated estate is not open" is one answer rather
// than three.
//
// IT IS DEFINED HERE, by the caller, and kept to what validation needs — no
// listing, no write, no enumeration. The identity estate exports a concrete
// reader and this is the two facts of it this package uses.
type Directory interface {
	// Resolve answers everything one bearer is checked against.
	//
	// AN ERROR IS THE UNKNOWN ARM, always: a replicated estate that is not
	// open, a deferred bucket this node cannot see past, a store that
	// cannot be read. Every one of them is 503, and none of them may be
	// reported as "this session does not exist".
	Resolve(ctx context.Context, lineage, person string) (Identity, error)
}

// Identity is one read's answer.
type Identity struct {
	// Applied is how far this node's iam applier has reached
	// ([statelog.Runner.Reached]: every record through it that writes a row
	// committed), packed. It is what a bearer's start position is compared
	// against.
	Applied uint64

	// AppliedOn is when the log Applied is a position on was created.
	AppliedOn time.Time

	// Lag is how far behind the log this node is, as a duration. The
	// threshold it is compared against is [statelog.StallGrace] and is
	// NOT this package's to choose — an alarm fires at the threshold
	// another decision already made, and a second opinion about one event
	// is two numbers that drift.
	Lag time.Duration

	// Deferred reports that this node holds a record it could not decode
	// whose declared scope covers the person's bucket.
	//
	// SEPARATE FROM AN ERROR, because it is not one: the read SUCCEEDED
	// and the rows it returned are simply not known to be complete, which
	// is the framework's own coverage answer rather than a failure. It is
	// also separate from [Identity.Lag], because a node can be perfectly
	// caught up and still be holding one record from a newer peer — the
	// lag is zero and the answer is still unknown.
	Deferred bool

	// Unproven reports that these rows are a copy OUT OF SERVICE, read
	// because no other node answered: what they hold is judged as ever, and
	// an ABSENCE is unknown rather than somebody who is gone, since the
	// position beside it may cover records the rows never took.
	Unproven bool

	// Unasked reports that the session is an issuer's sign-in nobody can vouch for:
	// nobody has asked the issuer about it for the hour and the grace. The asking
	// node's own reading, never a peer's.
	Unasked bool

	// Session and Person are the rows, each three-valued in its own right
	// through its Found field.
	Session LineageRow
	Person  PersonRow

	// Generation is the fleet-wide session generation this node holds.
	Generation uint64
}

// LineageRow is the session's own row, the one its lineage names.
type LineageRow struct {
	Found bool

	// Ended reports a session that stopped — signed out, revoked or
	// expired. The row is KEPT until the sweep collects it, because "this
	// session was revoked, and when" is the sentence an investigation is
	// looking for.
	Ended bool

	// Epoch is the revocation epoch the session was opened at.
	Epoch uint64

	// ProvedAt is when the holder proved who they are to open this
	// session, or zero for one opened on no proof of a person. It is what
	// a step-up surface asks to be recent, and it is the SESSION's fact
	// rather than the person's: proof on one device says nothing about
	// another, and a step-up re-proves by opening a new session.
	ProvedAt fleettime.Proved

	// EnrolmentOnly marks a session its sign-in opened on a password alone
	// where the deployment requires a second factor the person does not
	// hold: it may enrol one and do nothing else. The session's fact, like
	// ProvedAt — decided once, by what the sign-in proved — and carried in
	// the BEARER too ([Bearer.EnrolmentOnly]), because this row is absent on
	// exactly the node that serves a session it has not applied yet. Read
	// the two together through [Validation.EnrolmentOnly], never this alone.
	EnrolmentOnly bool

	// IssuerSession is the blind of the issuer's session an issuer's sign-in
	// opened this one under, which a replacement keeps, or empty.
	IssuerSession string

	// IssuerCheck is what the issuer is asked again under, which a replacement
	// keeps, or zero for a session no issuer's sign-in opened.
	IssuerCheck IssuerCheck
}

// IssuerCheck is one sign-in through the issuer, which it is asked about again
// while a session of it lives (ADR-0185).
type IssuerCheck struct {
	// ID is what the sign-in's refresh token is filed under
	// (internal/coord's IssuerCheck).
	ID string `json:"id"`

	// Since is when the sign-in asked the issuer: what its sessions are aged from
	// where nothing is filed under ID.
	Since fleettime.Proved `json:"since"`
}

// IsZero reports a session that no issuer's sign-in opened.
func (c IssuerCheck) IsZero() bool { return c.ID == "" }

// PersonRow is the holder's row.
type PersonRow struct {
	Found bool

	// Epoch is the person's CURRENT revocation epoch. A bearer carrying
	// anything below it is over.
	Epoch uint64

	Stage iam.Stage

	// Login and Grants are what a principal is composed from.
	Login  string
	Grants []iam.Grant

	// Seat is the seat handle this person is bound to. seat.go is what it
	// is for.
	Seat string

	// IssuerLink is the blind of the issuer's account linked to this person
	// (ADR-0185), empty for none: what an issuer's notice names them by.
	IssuerLink string
}

// Row is which row of the session table a bearer landed on.
//
// THE TABLE IS A TABLE, in one place, rather than a chain of conditions spread
// through a handler. Six rows, three columns, and the whole of what a request
// is allowed to do is the cell — so a suite can assert every cell and a reader
// can see the shape rather than reconstruct it.
type Row string

const (
	// RowValid is everything checking out: the signature verifies, the
	// row is present and live, its epoch equals the bearer's and the
	// person's, the generation matches, and neither deadline has passed.
	RowValid Row = "valid"

	// RowEnded is a session that is over: the row says ended, or the
	// person's epoch has moved past the bearer's, or the fleet-wide
	// generation has, or the person may not act, or the key that signed it
	// counts no more ([Options.Known]).
	RowEnded Row = "ended"

	// RowGone is no row, on a node whose applied position COVERS the
	// bearer's start position. That node has seen everything up to and
	// including the session's own start record, so an absent row is a
	// session that ended and was swept, not one it is waiting for.
	RowGone Row = "gone"

	// RowBehind is no row, on a node whose applied position is BELOW the
	// bearer's start position, within the stall grace. It serves reads (the
	// signature and epoch prove the sign-in; the bearer's scope says what it
	// may reach) and refuses writes with 503, but only AFTER A WAIT in the
	// request guard (internal/api/auth's session arm): a sign-in answers before
	// any node applies its session, so the first write after one lands here on
	// EVERY node for an apply's milliseconds.
	//
	// THIS ROW IS WHY THE START POSITION IS IN THE BEARER. Without it
	// [RowGone] and this row are one answer, wrong half the time: 401 signs
	// out everyone whose request reached a node a second behind, and serving
	// would honour a session that ended.
	RowBehind Row = "behind"

	// RowStalled is a node that cannot answer: the applier is more than
	// [statelog.StallGrace] behind, the person's bucket is deferred, or
	// the replicated estate could not be read at all. Or no node asks the
	// issuer about its sign-ins any more ([ErrIssuerUnasked]).
	//
	// THE DEFERRED ARM IS WHY THIS IS NOT DERIVABLE FROM THE LAG ALONE. A
	// node holding one record from a newer peer whose scope covers this
	// person is perfectly caught up and still cannot say what their rows
	// are — the lag is zero and the answer is unknown.
	RowStalled Row = "stalled"

	// RowMalformed is a value that is not a bearer of this format: a
	// forged or truncated cookie, one signed under a key this node does
	// not hold, or another application's cookie on the same host.
	//
	// SEPARATE FROM [RowEnded] although both answer 401, because they are
	// different events and an operator reading a log has to be able to
	// tell an attack from an expired session.
	RowMalformed Row = "malformed"
)

// Rows are the six, in the order the design's table states them.
//
// THERE IS NO REUSE ROW. A bearer carries nothing that tells a replayed copy
// from the cookie its owner holds — see the bearer format's doc for what the
// rotation index that used to stand for one actually detected.
var Rows = []Row{
	RowValid, RowEnded, RowGone, RowBehind, RowStalled, RowMalformed,
}

// Need is what a request is asking to do, which picks the column.
type Need string

const (
	// NeedRead is an ordinary read.
	NeedRead Need = "read"

	// NeedWrite is anything that changes state.
	NeedWrite Need = "write"

	// NeedStepUp is a step-up surface: /config, /setup, /secrets, /iam and
	// the fleet write routes.
	NeedStepUp Need = "step_up"
)

// Needs are the three.
var Needs = []Need{NeedRead, NeedWrite, NeedStepUp}

// Answer is one cell of the table.
type Answer string

const (
	// AnswerServe is: this request proceeds.
	AnswerServe Answer = "serve"

	// AnswerRefuse is 401. Reached ONLY when this node KNOWS the session
	// is over — never when it merely cannot tell.
	AnswerRefuse Answer = "refuse"

	// AnswerUnavailable is 503. A browser retries it and keeps its
	// cookie, which is the whole reason the distinction exists.
	AnswerUnavailable Answer = "unavailable"

	// AnswerStepUp is: serve if this session's proof of identity is still
	// fresh, and otherwise ask for it again. It appears in the step-up
	// column and nowhere else.
	AnswerStepUp Answer = "step_up"
)

// sessionTable is the design's table, verbatim.
//
// READ IT AS THE SPECIFICATION. Every arm in [Signer.Validate] does nothing
// but decide which ROW a bearer is on; what that row is allowed to do lives
// here and nowhere else, so a change to the policy is a change to this map
// rather than a condition somebody has to find.
var sessionTable = map[Row]struct{ Reads, Writes, StepUp Answer }{
	RowValid:     {AnswerServe, AnswerServe, AnswerStepUp},
	RowEnded:     {AnswerRefuse, AnswerRefuse, AnswerRefuse},
	RowGone:      {AnswerRefuse, AnswerRefuse, AnswerRefuse},
	RowBehind:    {AnswerServe, AnswerUnavailable, AnswerUnavailable},
	RowStalled:   {AnswerUnavailable, AnswerUnavailable, AnswerUnavailable},
	RowMalformed: {AnswerRefuse, AnswerRefuse, AnswerRefuse},
}

// Code is the machine-readable reason a refusal or a 503 carries.
const (
	// CodeRevoked is what a 401 from this table says. ONE CODE for every
	// arm that refuses, deliberately: telling a caller whether their
	// session was revoked, expired, swept or never existed tells an
	// attacker the same.
	CodeRevoked = "session_revoked"

	// CodeUnavailable is what a 503 from this table says.
	CodeUnavailable = "identity_unavailable"
)

// Validation is what one bearer earned on this node.
type Validation struct {
	// Row is the table row, and it is set on every path including the
	// unparseable one.
	Row Row

	// Bearer is the parsed cookie, zero on [RowMalformed] and where the key that
	// signed it counts no more.
	Bearer Bearer

	// Ends is when the session ends under the limits in force
	// ([Bearer.EndsUnder]), zero where Bearer is.
	Ends Ends

	// Reissue is a fresh cookie value to set, or empty. It is produced on
	// a served row only, and only once the idle deadline has drifted past
	// [ReissueAfter], since a Set-Cookie on every response is a header
	// nobody needs, and set through [Issue].
	Reissue string

	// Person is the holder's row as this node has it, empty on the rows
	// that read nothing.
	Person PersonRow

	// Session is the session's own row as this node has it — when it was
	// proved — and the zero row on [RowBehind], whose whole meaning is that
	// this node has not applied it: a node that is behind serves reads on
	// the signature and the epoch, and claims no proof it cannot see. What
	// the bearer says about the session is on [Validation.Bearer], and a
	// fact both carry is read through a method that asks both —
	// [Validation.EnrolmentOnly].
	Session LineageRow

	// AsOf is which rows Person and Session were read from, zero where they
	// are.
	AsOf iam.RowsAt

	// Generation is the company's own session generation in those rows. WHAT IS
	// KEPT PAST A SESSION IS KEPT UNDER THIS ONE, never under the bearer's, which
	// whoever got hold of a key writes as high as they like: no end would reach it.
	// On [RowValid] an honest bearer states the same.
	Generation uint64

	// Detail says which fact decided, for a log line. It is NEVER sent to
	// the caller: the code is, and the code is the same for every refusal.
	Detail string

	// Err is the read failure behind [RowStalled], when there was one.
	Err error
}

// Ends is when a session ends: its absolute deadline, and the idle one its
// next request must come before.
type Ends struct {
	Absolute fleettime.Deadline
	Idle     fleettime.Deadline
}

// EndsUnder is when b ends under l: the deadlines it was signed with, or its
// sign-in and issue instants plus l where those come first, so a lowered limit
// applies at once and a raised one never stretches a session signed before it.
func (b Bearer) EndsUnder(l Limits) Ends {
	return Ends{
		Absolute: b.AbsoluteExpiresAt.Sooner(b.SignedInAt.Deadline(l.Lifetime)),
		Idle:     b.IdleExpiresAt.Sooner(b.IssuedAt.Deadline(l.Idle)),
	}
}

// EnrolmentOnly reports whether the session this bearer names may do nothing
// but enrol a second factor.
//
// THE UNION OF ITS TWO COPIES, and never either alone. The BEARER's is signed
// and every node holds it, which is what makes the restriction hold on a node
// serving reads it has no row for ([RowBehind], whose [Validation.Session] is
// the zero row); the ROW's is what `GET /iam/people/{id}/sessions` lists. Both
// are written from the one decision the sign-in made, and a session either of
// them calls restricted is restricted: a reading of the row alone served
// every restricted session whole for the apply latency after its sign-in, on
// every node including the one that answered it.
func (v Validation) EnrolmentOnly() bool {
	return v.Bearer.EnrolmentOnly || v.Session.EnrolmentOnly
}

// Answer is what this validation permits for one kind of request.
func (v Validation) Answer(need Need) Answer {
	cells, known := sessionTable[v.Row]
	if !known {
		// A ROW THIS BUILD CANNOT NAME REFUSES, which is the direction
		// that fails safe. The set is closed and a test walks it, so
		// reaching here means a row was added without a policy — and
		// serving by default is how a new arm ships ungated.
		return AnswerRefuse
	}
	switch need {
	case NeedRead:
		return cells.Reads
	case NeedWrite:
		return cells.Writes
	case NeedStepUp:
		return cells.StepUp
	}
	return AnswerRefuse
}

// Code is what a refusal or a 503 tells the caller.
func (v Validation) Code(need Need) string {
	switch v.Answer(need) {
	case AnswerUnavailable:
		return CodeUnavailable
	case AnswerRefuse:
		return CodeRevoked
	}
	return ""
}

// Validate resolves one cookie against this node's own rows.
//
// IT RETURNS NO ERROR, and that is the three-valued rule rather than a
// swallowed failure: a read that could not be performed is [RowStalled], which
// is an ANSWER — 503 — and carries the failure in [Validation.Err] for the
// log. Returning an error beside a verdict would give every caller two things
// to get right, and the one they would get wrong is the one that answers 401.
func (s *Signer) Validate(ctx context.Context, directory Directory,
	cookie string) Validation {

	return s.validate(ctx, directory, cookie, false)
}

// ValidateOpen is [Signer.Validate] for the bearer an OPEN CONNECTION was
// opened with (a live socket, decided again long after its handshake). A
// connection can never be handed a cookie, so two things differ.
//
// THE IDLE DEADLINE IS SET ASIDE: only a re-issue on a REST response moves it,
// so a connection's stays the handshake's plus the idle limit however busy the
// tab. An open live view is activity: the session is decided on its ROWS and
// its ABSOLUTE deadline, which no re-issue moves.
//
// AND NOTHING IS RE-ISSUED, since there is no response to carry it.
func (s *Signer) ValidateOpen(ctx context.Context, directory Directory,
	cookie string) Validation {

	return s.validate(ctx, directory, cookie, true)
}

// validate is [Signer.Validate], and [Signer.ValidateOpen] when open is true.
//
// THE KEYS ARE READ ONCE, so a cookie is re-issued under a key that ends no
// later than the one it arrived under. They may change while the rows are read,
// as everybody is signed out because somebody has the old ones: read again for
// the re-issue, they would hand that somebody a cookie under the new one.
func (s *Signer) validate(ctx context.Context, directory Directory,
	cookie string, open bool) Validation {

	keys := s.ring()
	b, err := s.parse(cookie, keys)
	switch {
	case errors.Is(err, errKeyEnded):
		return Validation{Row: RowEnded, Detail: err.Error()}
	case err != nil:
		return Validation{Row: RowMalformed, Detail: err.Error()}
	}
	// JUDGED ON THE FLEET'S TIME: another node signed the deadlines, and a
	// Deadline is never read as passed early (ADR-0203).
	limits := s.limits()
	ends := b.EndsUnder(limits)

	// THE DEADLINES FIRST, because they need nothing and because the
	// ABSOLUTE one beats everything: a re-issue moves the idle deadline
	// and never this, so a session that has reached it is over however
	// recently it was used.
	switch {
	case ends.Absolute.Passed(s.clock):
		return Validation{Row: RowEnded, Bearer: b, Ends: ends,
			Detail: "the absolute deadline has passed"}
	case !open && ends.Idle.Passed(s.clock):
		return Validation{Row: RowEnded, Bearer: b, Ends: ends,
			Detail: "the idle deadline has passed"}
	}

	// AND ONLY THEN THE ROWS. Nothing above this line reads anything, so
	// an unauthenticated caller cannot price a request by sending rubbish.
	identity, err := directory.Resolve(ctx, b.Lineage.String(), b.Person)
	v := Standing(b, identity, err)
	v.Ends = ends
	switch {
	case v.Row != RowValid && v.Row != RowBehind:
		return v
	case open:
		return v.filled(identity)
	}
	// THROUGH served, BOTH OF THEM. Both serve reads on the bearer's own
	// proof, so both must move the idle deadline: an arm that served
	// without re-issuing would let a session in continuous use on a
	// lagging node expire on the deadline it was minted with.
	return s.served(v, identity, limits, keys.counts)
}

// Standing is the row one read of the estate puts a bearer on — the half of
// the table that is about the ROWS, for a caller that keeps what a bearer
// stated: a browser a person is told on after its session has run out
// (internal/pushdevice), whose deadlines are then no question.
//
// A SERVING ROW comes back bare, for [Signer.validate] to finish: a request's
// re-issues through [Signer.served], and an open connection's is filled in and
// re-issues nothing; [StandingByName] fills it in as an open connection's is.
func Standing(b Bearer, identity Identity, err error) Validation {
	if err != nil {
		return Validation{Row: RowStalled, Bearer: b, Err: err,
			Detail: "this node couldn't read its identity data"}
	}
	if identity.Lag > statelog.StallGrace {
		return Validation{Row: RowStalled, Bearer: b,
			Detail: fmt.Sprintf("this node is %s behind on identity changes, "+
				"over the %s limit", identity.Lag, statelog.StallGrace)}
	}
	if identity.Deferred {
		return Validation{Row: RowStalled, Bearer: b,
			Detail: "this node has an identity change it can't read that may " +
				"affect this person"}
	}

	// THE FLEET-WIDE GENERATION, which one write moves to end every
	// session in the company — the restore runbook's last step.
	if identity.Generation > b.Generation {
		return Validation{Row: RowEnded, Bearer: b,
			Detail: "the fleet-wide session generation has moved"}
	}

	// THE PERSON. An absent person row is NOT the absent-session arm: the
	// session's start record and the person's own are different records on
	// different subjects, so a node can hold one without the other.
	if !identity.Person.Found {
		if identity.Applied >= b.StartPosition {
			if identity.Unproven {
				return unprovenAbsence(b)
			}
			return Validation{Row: RowGone, Bearer: b,
				Detail: "this node has no row for the person the bearer names"}
		}
		return Validation{Row: RowBehind, Bearer: b,
			Detail: "this node has not applied the person's row yet"}
	}
	if identity.Person.Epoch > b.Epoch {
		return Validation{Row: RowEnded, Bearer: b, Person: identity.Person,
			Detail: "the person's revocation epoch has moved past the bearer's"}
	}
	if !identity.Person.Stage.MayAct() {
		// A SUSPENDED OR RETIRED PERSON IS REFUSED HERE rather than left
		// to a grant check, because a grant check answers what somebody
		// may DO and this answers whether they are somebody at all. The
		// stage allowlist is one value wide, so a stage a newer peer
		// wrote that this build cannot name refuses.
		return Validation{Row: RowEnded, Bearer: b, Person: identity.Person,
			Detail: fmt.Sprintf("the person is %q, and only %q may act",
				identity.Person.Stage, iam.StageActive)}
	}

	// THE SESSION'S OWN ROW, and the three answers an absence has.
	switch {
	case identity.Session.Found && identity.Session.Ended:
		return Validation{Row: RowEnded, Bearer: b, Person: identity.Person,
			Detail: "the session row says it ended"}
	case identity.Session.Found && identity.Session.Epoch != b.Epoch:
		return Validation{Row: RowEnded, Bearer: b, Person: identity.Person,
			Detail: "the session row was opened at a different epoch"}
	case !identity.Session.Found && identity.Applied >= b.StartPosition && identity.Unproven:
		return unprovenAbsence(b)
	case !identity.Session.Found && identity.Applied >= b.StartPosition:
		return Validation{Row: RowGone, Bearer: b, Person: identity.Person,
			Detail: "this node covers the session's start and has no row for it"}
	case !identity.Session.Found:
		return Validation{Row: RowBehind, Bearer: b,
			Detail: "this node has not applied the session's start record yet"}
	}
	if identity.Unasked {
		return Validation{Row: RowStalled, Bearer: b, Err: ErrIssuerUnasked,
			Detail: "the issuer hasn't confirmed the sign-in for longer than the hour and the grace, and no node can say it did"}
	}
	return Validation{Row: RowValid, Bearer: b}
}

// ErrIssuerUnasked is a session no row ends, of a sign-in through the issuer that no
// node asks it about any more ([Identity.Unasked]).
var ErrIssuerUnasked = errors.New("session: nobody asks the issuer whether this sign-in still stands")

// unprovenAbsence is a row missing from a copy that is out of service
// ([Identity.Unproven]): 503, never a sign-out.
func unprovenAbsence(b Bearer) Validation {
	return Validation{Row: RowStalled, Bearer: b,
		Detail: "this node's identity data is out of service and doesn't hold " +
			"a row the session needs"}
}

// StandingByName is the row one read of the estate puts a session on for a
// caller holding the session's NAME rather than its bearer: a view ticket,
// decided again on the artifact origin, where no cookie travels.
//
// THE SAME TABLE AS A BEARER, over the facts the rows keep: the epoch and start
// the bearer carries are read from the session's own row, so every state lands
// where it does for a cookie. The row cannot say the generation at the
// session's start or the two signed deadlines: the caller decides those first
// ([iamdomain.Reader.SessionStanding]; a ticket never outlives its deadline).
//
// A serving row comes back with the person and the session filled in, for the
// caller to compose a principal from.
func StandingByName(lineage uuid.UUID, person string, identity Identity, err error) Validation {
	// AN ABSENT ROW STATES NO EPOCH, so it is read as the person's own and
	// the absent-row arm says what happened, rather than an epoch check
	// against a zero no session was ever opened at.
	epoch := identity.Session.Epoch
	if !identity.Session.Found {
		epoch = identity.Person.Epoch
	}
	b := Bearer{Lineage: lineage, Person: person, Epoch: epoch,
		Generation: identity.Generation}
	v := Standing(b, identity, err)
	if v.Row == RowValid {
		v = v.filled(identity)
	}
	return v
}

// filled is a serving row with what its principal is composed from.
func (v Validation) filled(identity Identity) Validation {
	v.Person, v.Session, v.Generation = identity.Person, identity.Session, identity.Generation
	v.AsOf = iam.RowsAt{Position: identity.Applied, Log: identity.AppliedOn}
	return v
}

// StandingOf is the row one read of the estate puts a PERSON on, for work done
// for somebody who need not be signed in: whether they are somebody at all, and
// may act.
//
// THE SAME TABLE AGAIN, asked with what the rows hold now, so nothing that ends
// only a sign-in decides: not the company's session generation, not their own
// epoch, not a session's row, which the identity may carry and this never
// reads. since is an identity-log position they are known to have existed at,
// which tells somebody who is gone from somebody this node has not heard of
// yet; at 0 whoever this node holds no row for is gone.
//
// A serving row comes back with the person filled in.
func StandingOf(person string, since uint64, identity Identity, err error) Validation {
	identity.Session = LineageRow{Found: true, Epoch: identity.Person.Epoch}
	b := Bearer{Person: person, Epoch: identity.Person.Epoch, Generation: identity.Generation,
		StartPosition: since}
	v := Standing(b, identity, err)
	if v.Row == RowValid {
		v.Person = identity.Person
	}
	return v
}

// served finishes a row that is allowed to serve, re-issuing the cookie once
// it is staler than [reissueAfter] its idle window.
//
// THE RE-ISSUE IS FREE — the deadline is in the signature, so nothing is
// written — and the only cost being managed is a Set-Cookie header, which is
// why the throttle exists at all. Its idle window is the shorter of the one it
// was issued with and the limit in force, so a raised limit stretches no
// session signed in before it.
func (s *Signer) served(v Validation, identity Identity, limits Limits, keys runtoken.DomainKeys) Validation {

	b := v.Bearer
	out := Validation{Row: v.Row, Bearer: b, Ends: v.Ends, Detail: v.Detail}.filled(identity)
	window := min(b.idle, limits.Idle)
	if b.IssuedAt.Age(s.clock) < reissueAfter(window) {
		return out
	}
	out.Reissue = s.issue(b, window, keys)
	return out
}
