package engine

import (
	"context"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHICH IDENTITY ROWS THE PEOPLE PAGES SHOW: this node's own, or another data
// node's while its own copy is out of service.
//
// NEVER A COPY THAT IS OUT, not one part of a page: unlike a caller's check
// ([orOwn]) nothing falls back to it, since a list is read for what it lacks
// too (who holds no way in, which seat is vacant), and a copy that stopped lacks
// rows without knowing it. With no other node answering, the page is refused.

// ownPeople is this node's own identity reader as the people pages read it.
type ownPeople interface {
	Through() iamdomain.Through
	People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error)
	Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error)
	Person(ctx context.Context, id string) (iamdomain.PersonRow, error)
	PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error)
	Credentials(ctx context.Context, person string) ([]iamdomain.CredentialRow, error)
	Sessions(ctx context.Context, person string) ([]iamdomain.SessionRecord, error)
	Invitations(ctx context.Context, q iamdomain.InvitationsQuery) (iamdomain.InvitationPage, error)
	SeatClaims(ctx context.Context, fleet fleettime.Clock) (iamdomain.SeatClaims, error)
	SeatHolders(ctx context.Context) ([]iamdomain.SeatHolder, error)
	History(ctx context.Context, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error)
	PositionAt(ctx context.Context, at time.Time) (uint64, error)
}

// PeopleRows is the identity directory as this node's people pages read it, on
// whichever node's rows each page is read from.
type PeopleRows struct {
	// own is this node's reader.
	own ownPeople

	// file is where they are read from, counted so that a page is held to its place in one.
	file statelog.Opened

	// written is the last record those rows hold ([Engine.identityWritten]).
	written func() iamdomain.Through

	// out is whether its copy is out of service now.
	out func(ctx context.Context) bool

	// peers is the router other data nodes are asked through, nil on a node
	// that has none.
	peers *estate.Router

	shown *peopleShown
}

// PeopleRows is this engine's, over a directory it holds ([Engine.IAM]).
func (e *Engine) PeopleRows() PeopleRows {
	return PeopleRows{own: e.IAM(), file: e.domainEstate(), written: e.identityWritten, out: e.identityOut, peers: e.router,
		shown: &e.peopleShown}
}

// identityWritten is the last record this node's identity rows hold: their
// checkpoint, never the position they are current through. That one goes back at
// every failed read of the log, over barriers that wrote no row, and a page held
// to it would be refused while nothing it showed is missing.
func (e *Engine) identityWritten() iamdomain.Through {
	c := e.core.Load()
	if c == nil || c.log == nil {
		return iamdomain.Through{}
	}
	running := c.log.Domain(iamdomain.Domain{}.Name())
	if running == nil {
		return iamdomain.Through{}
	}
	at := running.runner.Stance()
	return iamdomain.Through{At: at.At, KeyedTo: at.KeyedTo}
}

// peopleShown is the furthest rows a people page was shown from here, so no later
// page is older: not the next of one list, nor the same one read again once this
// node's own copy is back. ITS OWN PAGES COUNT TOO, for a copy that takes another
// node's snapshot goes back to where that one stood.
type peopleShown struct {
	mu sync.Mutex
	at iamdomain.Through
}

// saw records what an answer's rows held. Rows no order puts before what is
// held replace it: they are another log's, and a peer answers from the log the
// fleet writes.
func (s *peopleShown) saw(at iamdomain.Through) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.Known() && !s.at.Covers(at) {
		s.at = at
	}
}

func (s *peopleShown) through() iamdomain.Through {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at
}

// through is the node a page asked for in ctx is read from: nil for this one.
//
// THE ROWS IT SHOWS HOLD EVERYTHING THREE POSITIONS NAME: this node's own
// copy's; the rows the caller was admitted on ([iam.Principal.AsOf], none for a
// Tier A token, whose authority is this node's config); and the last page shown
// ([peopleShown]). An own copy back in service answers again only once it holds
// the last two.
func (p PeopleRows) through(ctx context.Context) (*estate.People, error) {
	mine, behind := p.own.Through(), false
	floor := mine
	seen := []iamdomain.Through{p.shown.through()}
	if caller, how := iam.From(ctx); how == iam.Resolved {
		seen = append(seen, iamdomain.ThroughOf(caller.AsOf))
	}
	for _, at := range seen {
		behind = behind || mine.Behind(at)
		if at.Covers(floor) {
			floor = at
		}
	}
	switch {
	case p.peers == nil, !p.out(ctx) && !behind:
		return nil, nil
	case !mine.Known():
		return nil, errPositionUnknown
	}
	peers := p.peers.People(floor, p.shown.saw)
	return &peers, nil
}

// ownAt is where this node's own rows stand while they are what is read, and
// nowhere while another node's are: its copy is out of service, or holds less
// than was shown.
func (p PeopleRows) ownAt() statelog.Position {
	held := p.own.Through()
	if p.out(context.Background()) || held.Behind(p.shown.through()) {
		return statelog.Position{}
	}
	return held.At
}

// peoplePage reads one page from this node's rows or another's.
func peoplePage[T any](ctx context.Context, p PeopleRows, own func(ownPeople) (T, error),
	peers func(*estate.People) (T, error)) (T, error) {

	var (
		rows T
		from *estate.People
		held [2]iamdomain.Through
	)
	// ON ONE FILE: that these rows hold what was shown before is said of a place in it.
	err := statelog.WholeOnOneFile(p.file, func() (err error) {
		if from, err = p.through(ctx); err != nil || from != nil {
			return err
		}
		// BEFORE THE ROWS AND AFTER THEM: after, as another node's answer says it
		// (estate's heldRows), and before, for a copy replaced meanwhile by an
		// older one, whose position is short of what was read.
		held[0] = p.written()
		rows, err = own(p.own)
		held[1] = p.written()
		return err
	})
	switch {
	case err != nil:
		var none T
		return none, err
	case from != nil:
		return peers(from)
	}
	p.shown.saw(held[0])
	p.shown.saw(held[1])
	return rows, nil
}

// People is one page of the directory.
func (p PeopleRows) People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.PeoplePage, error) { return r.People(ctx, q) },
		func(r *estate.People) (iamdomain.PeoplePage, error) { return r.People(ctx, q) })
}

// Holdings is one page of the directory with what each active person holds.
func (p PeopleRows) Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.HoldingPage, error) { return r.Holdings(ctx, after) },
		func(r *estate.People) (iamdomain.HoldingPage, error) { return r.Holdings(ctx, after) })
}

// Person is one directory row, or [iamdomain.ErrNotFound].
func (p PeopleRows) Person(ctx context.Context, id string) (iamdomain.PersonRow, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.PersonRow, error) { return r.Person(ctx, id) },
		func(r *estate.People) (iamdomain.PersonRow, error) { return r.Person(ctx, id) })
}

// PersonByLogin is the row a login names, narrowed to its binding where another
// node answered.
func (p PeopleRows) PersonByLogin(ctx context.Context, login string) (iamdomain.Sighting, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.Sighting, error) { return r.PersonByLogin(ctx, login) },
		func(r *estate.People) (iamdomain.Sighting, error) {
			bound, err := r.PersonByLogin(ctx, login)
			return sightingOf(bound), err
		})
}

// Credentials is what one person proves themselves with.
func (p PeopleRows) Credentials(ctx context.Context, person string) ([]iamdomain.CredentialRow, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) ([]iamdomain.CredentialRow, error) { return r.Credentials(ctx, person) },
		func(r *estate.People) ([]iamdomain.CredentialRow, error) { return r.Credentials(ctx, person) })
}

// Sessions is every session one person has, newest first.
func (p PeopleRows) Sessions(ctx context.Context, person string) ([]iamdomain.SessionRecord, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) ([]iamdomain.SessionRecord, error) { return r.Sessions(ctx, person) },
		func(r *estate.People) ([]iamdomain.SessionRecord, error) { return r.Sessions(ctx, person) })
}

// Invitations is one page of the invitations.
func (p PeopleRows) Invitations(ctx context.Context, q iamdomain.InvitationsQuery) (
	iamdomain.InvitationPage, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.InvitationPage, error) { return r.Invitations(ctx, q) },
		func(r *estate.People) (iamdomain.InvitationPage, error) { return r.Invitations(ctx, q) })
}

// SeatClaims is everybody who holds a seat or is on their way to one, judged
// open on whichever node answers.
func (p PeopleRows) SeatClaims(ctx context.Context, fleet fleettime.Clock) (iamdomain.SeatClaims, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.SeatClaims, error) { return r.SeatClaims(ctx, fleet) },
		func(r *estate.People) (iamdomain.SeatClaims, error) { return r.SeatClaims(ctx) })
}

// SeatHolders is every seat binding the directory holds, for the party registry
// ([seatDirectory]).
func (p PeopleRows) SeatHolders(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) ([]iamdomain.SeatHolder, error) { return r.SeatHolders(ctx) },
		func(r *estate.People) ([]iamdomain.SeatHolder, error) { return r.SeatHolders(ctx) })
}

// History is one page of the identity estate's trail.
func (p PeopleRows) History(ctx context.Context, q iamdomain.HistoryQuery) (iamdomain.HistoryPage, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (iamdomain.HistoryPage, error) { return r.History(ctx, q) },
		func(r *estate.People) (iamdomain.HistoryPage, error) { return r.History(ctx, q) })
}

// PositionAt resolves an instant to the newest trail position at or before it.
func (p PeopleRows) PositionAt(ctx context.Context, at time.Time) (uint64, error) {
	return peoplePage(ctx, p,
		func(r ownPeople) (uint64, error) { return r.PositionAt(ctx, at) },
		func(r *estate.People) (uint64, error) { return r.PositionAt(ctx, at) })
}
