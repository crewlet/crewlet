package estate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE PEOPLE PAGES THROUGH ANOTHER DATA NODE, for one whose own identity copy is
// out of service, and for a node that holds none: the directory, one person and what they hold, the
// invitations, the seats and the trail; and who holds each seat, for the party
// registry, and who has an address, for an agent's email.
//
// ROWS CROSS AS THEY ARE STORED: a name and an address sealed, opened on the
// asking node; a credential's row and an invitation's without what a secret is
// checked against. Who may read them was decided at the asking node's door.
//
// EVERY READ NAMES A POSITION its rows must hold ([Router.People]), waited for
// here and never answered short of, and every answer says what it holds, for
// the page after it to ask for.

// PeopleReader is a data node's identity directory as the people pages read it.
type PeopleReader interface {
	Through() iamdomain.Through
	People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)
	Person(ctx context.Context, id string) (iamdomain.PersonRow, error)
	PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error)
	PersonAtAddress(ctx context.Context, blind string, end uint64) (iamdomain.PersonRow, error)
	Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error)
	Credentials(ctx context.Context, personID string) ([]iamdomain.CredentialRow, error)
	SessionsHeld(ctx context.Context, personID string, after iamdomain.SessionCursor) (
		[]iamdomain.SessionRecord, iamdomain.SessionCursor, error)
	Invitations(ctx context.Context, q iamdomain.InvitationsQuery) (iamdomain.InvitationPage, error)
	SeatClaimsHeld(ctx context.Context, fleet fleettime.Clock) (iamdomain.SeatClaims, error)
	SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error)
	History(ctx context.Context, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error)
	PositionAt(ctx context.Context, at time.Time) (uint64, error)
}

var _ PeopleReader = (*iamdomain.Reader)(nil)

// PeopleHalf is a data node's people pages: its directory and the fleet's time,
// which an invitation is judged open on.
type PeopleHalf struct {
	Reader PeopleReader
	Fleet  fleettime.Clock

	// Lacks is whether these rows lack a record this node's build can't read, though
	// their copy is in service ([opHeldSeats]).
	Lacks bool
}

// heldRows is one people read's answer and what the rows held.
type heldRows[T any] struct {
	Rows T

	// Through is read AFTER the rows, so a page asked for at it is never older
	// than this one: a position read before may be short of the snapshot.
	Through iamdomain.Through
}

// peopleArgs is one people read: what is asked, and what the rows must hold.
type peopleArgs[Q any] struct {
	Query     Q
	NotBefore iamdomain.Through

	// Any is a read held to no rows ([Router.AnyPeople]). A build that doesn't
	// know it refuses the request whole, so none reads it as a position missing.
	Any bool
}

// definePeople declares one people read.
func definePeople[Q, T any](name string, read func(ctx context.Context, p PeopleHalf, q Q) (T, error)) op[
	peopleArgs[Q], heldRows[T]] {

	return define(name, opRead, identityDomain, false,
		func(ctx context.Context, b Backend, _ *Actor, a peopleArgs[Q]) (heldRows[T], error) {
			if err := holdsPeople(ctx, b, a.NotBefore, a.Any); err != nil {
				return heldRows[T]{}, err
			}
			rows, err := read(ctx, b.People, a.Query)
			if err != nil {
				return heldRows[T]{}, err
			}
			return heldRows[T]{Rows: rows, Through: b.People.Reader.Through()}, nil
		})
}

// holdsPeople is nil once this node's directory holds everything notBefore
// names, waited for within a read's budget, and why it answers nothing where it
// does not: the router asks the next node. Rows on another log are never waited
// for, since no wait orders two logs, and nothing covers a position nobody knows.
// With whatever it holds asked for (whatever), it need only know what that is, for
// the next page to be held to.
func holdsPeople(ctx context.Context, b Backend, notBefore iamdomain.Through, whatever bool) error {
	reader := b.People.Reader
	if reader == nil {
		return errNoHalf
	}
	if whatever {
		if !reader.Through().Known() {
			return declined{cause: errors.New("it can't say what its identity rows hold")}
		}
		return nil
	}
	if b.Reached != nil && reader.Through().Behind(notBefore) {
		// WHAT IT CAME TO is read again below, whatever ended the wait.
		_, _ = waitFloor(ctx, b, notBefore.At, false)
	}
	if !reader.Through().Covers(notBefore) {
		return declined{cause: fmt.Errorf("its identity rows are not known to hold "+
			"everything through %s, which this read must", notBefore.At)}
	}
	return nil
}

var (
	opPeoplePage = definePeople("identity.people",
		func(ctx context.Context, p PeopleHalf, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
			return p.Reader.People(ctx, q)
		}).rowsTo(statelog.AnswerBytes)

	opPeopleHoldings = definePeople("identity.holdings",
		func(ctx context.Context, p PeopleHalf, after string) (iamdomain.HoldingPage, error) {
			return p.Reader.Holdings(ctx, after)
		}).rowsTo(statelog.AnswerBytes)

	opPeoplePerson = definePeople("identity.person",
		func(ctx context.Context, p PeopleHalf, id string) (iamdomain.PersonRow, error) {
			return p.Reader.Person(ctx, id)
		}).oneAnswer()

	// The row a login names, narrowed to its binding: whole it holds what the
	// person's credentials are checked against.
	opPeopleByLogin = definePeople("identity.person_by_login",
		func(ctx context.Context, p PeopleHalf, login string) (Binding, error) {
			seen, err := p.Reader.PersonByLogin(ctx, login)
			return bindingOf(seen), err
		}).oneAnswer()

	// WHO HAS AN ADDRESS, by its blind ([iamdomain.Blinder.Email]) and never by the
	// address, for an agent that writes to somebody first from a node that holds no rows.
	// One blind is many addresses, so whoever asks opens the one in the row. HELD TO NO
	// END OF THE LOG, since nothing is decided on it: the server that checks and delivers
	// the email looks the receiver up again, in rows of its own.
	opPeopleByAddress = definePeople("identity.person_at_address",
		func(ctx context.Context, p PeopleHalf, blind string) (iamdomain.PersonRow, error) {
			return p.Reader.PersonAtAddress(ctx, blind, 0)
		}).oneAnswer()

	// At most [iamdomain.MaxHeldCredentials] rows, each of a label, its grants
	// and a few ids and instants.
	opPeopleCredentials = definePeople("identity.credentials",
		func(ctx context.Context, p PeopleHalf, person string) ([]iamdomain.CredentialRow, error) {
			return p.Reader.Credentials(ctx, person)
		}).cappedAt(iamdomain.MaxHeldCredentials, credentialRowBytes)

	opPeopleSessions = definePeople("identity.sessions",
		func(ctx context.Context, p PeopleHalf, q sessionsQuery) (sessionsPart, error) {
			rows, next, err := p.Reader.SessionsHeld(ctx, q.Person, q.After)
			return sessionsPart{Sessions: rows, Next: next}, err
		}).rowsTo(statelog.AnswerBytes)

	opPeopleInvitations = definePeople("identity.invitations",
		func(ctx context.Context, p PeopleHalf, q invitationsQuery) (iamdomain.InvitationPage, error) {
			page, err := p.Reader.Invitations(ctx, iamdomain.InvitationsQuery{
				After: q.After, Limit: q.Limit, All: q.All, Fleet: p.Fleet})
			for i := range page.Invitations {
				page.Invitations[i].Verifier = ""
			}
			return page, err
		}).rowsTo(statelog.AnswerBytes)

	opPeopleSeats = definePeople("identity.seat_claims",
		func(ctx context.Context, p PeopleHalf, _ struct{}) (iamdomain.SeatClaims, error) {
			return p.Reader.SeatClaimsHeld(ctx, p.Fleet)
		}).rowsTo(statelog.AnswerBytes)

	// WHO HOLDS EACH HUMAN SEAT, read whole in one snapshot — the party registry
	// is rebuilt whole from it, never patched — and refused past the answer's
	// bytes rather than cut ([iamdomain.Reader.SeatHoldersHeld]). An error is
	// UNKNOWN and crosses as one: an empty answer is a real reading ("nobody is
	// bound to anything"), and an asker that read an outage as one would hand
	// every suspended person's seat back to the chart. Whose word a message is
	// taken for is decided on it, so it never goes back behind an answer about
	// who may act either. An apply and every re-read wait for it, so it waits on a
	// silent node as briefly as a caller's check.
	opHeldSeats = definePeople("identity.held_seats",
		func(ctx context.Context, p PeopleHalf, _ struct{}) ([]iamdomain.SeatHolder, error) {
			// ROWS THAT LACK A RECORD REFUSE THIS READ ALONE, the asking node's own
			// and any other's: that record may be a suspension.
			if p.Lacks {
				return nil, &statelog.Refused{Code: statelog.RefuseDeferred, Level: statelog.ReadStale,
					Detail: "this node holds a record of the accounts that its version can't read"}
			}
			return p.Reader.SeatHoldersHeld(ctx)
		}).rowsTo(statelog.AnswerBytes).checksACaller().decidesWhoMayAct()

	opPeopleHistory = definePeople("identity.history",
		func(ctx context.Context, p PeopleHalf, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error) {
			return p.Reader.History(ctx, q)
		}).rowsTo(statelog.AnswerBytes)

	opPeoplePositionAt = definePeople("identity.position_at",
		func(ctx context.Context, p PeopleHalf, at time.Time) (uint64, error) {
			return p.Reader.PositionAt(ctx, at)
		}).oneAnswer()
)

// credentialRowBytes is the most one credential's row encodes to: a label of
// [iamdomain.MaxTokenLabel] bytes, each written as six, every grant, a keyring
// key's id, and the ids and instants beside them. Two KiB, half as much again
// as the widest.
const credentialRowBytes = 2 << 10

type sessionsQuery struct {
	Person string
	After  iamdomain.SessionCursor
}

// sessionsPart is as many of one person's sessions as one answer holds.
type sessionsPart struct {
	Sessions []iamdomain.SessionRecord
	Next     iamdomain.SessionCursor
}

type invitationsQuery struct {
	After string
	Limit int
	All   bool
}

// People is the people pages, read on a data node whose rows hold everything a
// position names.
type People struct {
	r         *Router
	notBefore iamdomain.Through
	whatever  bool
	saw       func(iamdomain.Through)
}

// People answers the people pages. notBefore is what the answering rows must
// hold, and one that is not known ([iamdomain.Through.Known]) is answered by
// nobody. saw is told what each answer's rows held.
func (r *Router) People(notBefore iamdomain.Through, saw func(iamdomain.Through)) People {
	return People{r: r, notBefore: notBefore, saw: saw}
}

// AnyPeople is [Router.People] for a node that holds no identity rows and was shown
// none: whichever data node the router asks first answers, one behind its log only
// where no other does ([Router.route]). NEVER FOR A NODE WITH A COPY OF ITS OWN,
// which would be shown rows older than it held.
func (r *Router) AnyPeople(saw func(iamdomain.Through)) People {
	return People{r: r, whatever: true, saw: saw}
}

// askPeople asks one people read, and tells whoever asked what its rows held.
func askPeople[Q, T any](ctx context.Context, p People, o op[peopleArgs[Q], heldRows[T]], q Q) (T, error) {
	answer, err := call(ctx, p.r, o, nil, peopleArgs[Q]{Query: q, NotBefore: p.notBefore,
		Any: p.whatever})
	if err != nil {
		// THE READ IS NAMED, so a page too large to cross says which one it is.
		var none T
		return none, fmt.Errorf("estate: read %s through another data node: %w", o.spec.name, err)
	}
	if p.saw != nil {
		p.saw(answer.Through)
	}
	return answer.Rows, nil
}

// People is one page of the directory.
func (p People) People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return askPeople(ctx, p, opPeoplePage, q)
}

// Holdings is one page of the directory with what each active person holds.
func (p People) Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error) {
	return askPeople(ctx, p, opPeopleHoldings, after)
}

// Person is one directory row, or [iamdomain.ErrNotFound].
func (p People) Person(ctx context.Context, id string) (iamdomain.PersonRow, error) {
	return askPeople(ctx, p, opPeoplePerson, id)
}

// PersonByLogin is the binding of the row a login names.
func (p People) PersonByLogin(ctx context.Context, login string) (Binding, error) {
	return askPeople(ctx, p, opPeopleByLogin, login)
}

// PersonAtAddress is the row of whoever has an address that blinds so, and the zero row for
// nobody.
func (p People) PersonAtAddress(ctx context.Context, blind string) (iamdomain.PersonRow, error) {
	return askPeople(ctx, p, opPeopleByAddress, blind)
}

// Credentials is what one person proves themselves with.
func (p People) Credentials(ctx context.Context, person string) ([]iamdomain.CredentialRow, error) {
	return askPeople(ctx, p, opPeopleCredentials, person)
}

// Sessions is every session one person has, newest first, read in parts and
// joined here. EACH PART IS AT LEAST AS NEW AS THE ONE BEFORE, whichever node
// answers it, and goes on from a row rather than a count, so a session that
// stood through the whole read is in it once. A part that does not go on is
// refused, or a node ordering them another way loops for ever.
func (p People) Sessions(ctx context.Context, person string) ([]iamdomain.SessionRecord, error) {
	saw := p.saw
	p.saw = func(held iamdomain.Through) {
		p.notBefore, p.whatever = held, false
		if saw != nil {
			saw(held)
		}
	}
	var out []iamdomain.SessionRecord
	for after := (iamdomain.SessionCursor{}); ; {
		part, err := askPeople(ctx, p, opPeopleSessions, sessionsQuery{Person: person, After: after})
		if err != nil {
			return nil, err
		}
		out = append(out, part.Sessions...)
		if part.Next.Lineage == "" {
			return out, nil
		}
		if after.Lineage != "" && !part.Next.Past(after) {
			return nil, fmt.Errorf("estate: a data node's sessions of %s go on at %s, which is "+
				"not past %s", person, part.Next.Lineage, after.Lineage)
		}
		after = part.Next
	}
}

// Invitations is one page of the invitations, open ones judged on the answering
// node's reading of the fleet's time.
func (p People) Invitations(ctx context.Context, q iamdomain.InvitationsQuery) (iamdomain.InvitationPage, error) {
	return askPeople(ctx, p, opPeopleInvitations, invitationsQuery{After: q.After, Limit: q.Limit, All: q.All})
}

// SeatClaims is everybody who holds a seat or is on their way to one.
func (p People) SeatClaims(ctx context.Context) (iamdomain.SeatClaims, error) {
	return askPeople(ctx, p, opPeopleSeats, struct{}{})
}

// SeatHolders is every seat binding the directory holds. An error is UNKNOWN,
// never an empty directory.
func (p People) SeatHolders(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return askPeople(ctx, p, opHeldSeats, struct{}{})
}

// History is one page of the identity estate's trail.
func (p People) History(ctx context.Context, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error) {
	return askPeople(ctx, p, opPeopleHistory, q)
}

// PositionAt resolves an instant to the newest trail position at or before it.
func (p People) PositionAt(ctx context.Context, at time.Time) (uint64, error) {
	return askPeople(ctx, p, opPeoplePositionAt, at)
}
