package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// listed is one node's directory as the people pages read it, every row of every
// answer naming the node.
type listed struct {
	node    string
	through iamdomain.Through
}

func (l listed) Through() iamdomain.Through { return l.through }

func (l listed) People(context.Context, iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return iamdomain.PeoplePage{People: []iamdomain.PersonRow{{ID: "p-1", Login: l.node}}}, nil
}

func (l listed) Holdings(context.Context, string) (iamdomain.HoldingPage, error) {
	return iamdomain.HoldingPage{People: []iamdomain.PersonHolding{{
		Person: iamdomain.PersonRow{ID: "p-1", Login: l.node}}}}, nil
}

func (l listed) Person(_ context.Context, id string) (iamdomain.PersonRow, error) {
	return iamdomain.PersonRow{ID: id, Login: l.node}, nil
}

func (l listed) PersonByLogin(_ context.Context, login string) (iamdomain.Sighting, error) {
	return iamdomain.Sighting{ID: "p-1", Login: login, Seat: l.node}, nil
}

func (l listed) PersonAtAddress(context.Context, string, uint64) (iamdomain.PersonRow, error) {
	return iamdomain.PersonRow{ID: "p-1", Login: l.node}, nil
}

func (l listed) Credentials(context.Context, string) ([]iamdomain.CredentialRow, error) {
	return []iamdomain.CredentialRow{{ID: "c-1", Label: l.node}}, nil
}

func (l listed) Sessions(ctx context.Context, person string) ([]iamdomain.SessionRecord, error) {
	rows, _, err := l.SessionsHeld(ctx, person, iamdomain.SessionCursor{})
	return rows, err
}

func (l listed) SessionsHeld(context.Context, string, iamdomain.SessionCursor) (
	[]iamdomain.SessionRecord, iamdomain.SessionCursor, error) {
	return []iamdomain.SessionRecord{{Lineage: "s-1", UserAgent: l.node}}, iamdomain.SessionCursor{}, nil
}

func (l listed) Invitations(context.Context, iamdomain.InvitationsQuery) (iamdomain.InvitationPage, error) {
	return iamdomain.InvitationPage{Invitations: []iamdomain.InvitationRow{{ID: "i-1", InvitedBy: l.node}}}, nil
}

func (l listed) SeatClaims(context.Context, fleettime.Clock) (iamdomain.SeatClaims, error) {
	return iamdomain.SeatClaims{Bindings: []iamdomain.SeatBinding{{Person: "p-1", Login: l.node}}}, nil
}

func (l listed) SeatClaimsHeld(ctx context.Context, fleet fleettime.Clock) (iamdomain.SeatClaims, error) {
	return l.SeatClaims(ctx, fleet)
}

func (l listed) SeatHolders(context.Context) ([]iamdomain.SeatHolder, error) {
	return []iamdomain.SeatHolder{{Seat: l.node, Person: "p-1"}}, nil
}

func (l listed) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return l.SeatHolders(ctx)
}

func (l listed) History(context.Context, iamdomain.HistoryQuery) (iamdomain.HistoryPage, error) {
	return iamdomain.HistoryPage{Entries: []iamdomain.HistoryRow{{ID: "h-1", Actor: l.node}}}, nil
}

func (l listed) PositionAt(context.Context, time.Time) (uint64, error) {
	return uint64(len(l.node)), nil
}

// peopleReads is every people read, answering the node its rows name.
var peopleReads = map[string]func(context.Context, PeopleRows) (string, error){
	"People": func(ctx context.Context, p PeopleRows) (string, error) {
		page, err := p.People(ctx, iamdomain.PeopleQuery{})
		return one(page.People, err, func(r iamdomain.PersonRow) string { return r.Login })
	},
	"Holdings": func(ctx context.Context, p PeopleRows) (string, error) {
		page, err := p.Holdings(ctx, "")
		return one(page.People, err, func(r iamdomain.PersonHolding) string { return r.Person.Login })
	},
	"Person": func(ctx context.Context, p PeopleRows) (string, error) {
		row, err := p.Person(ctx, "p-1")
		return row.Login, err
	},
	"PersonByLogin": func(ctx context.Context, p PeopleRows) (string, error) {
		row, err := p.PersonByLogin(ctx, "jane.doe")
		return row.Seat, err
	},
	"Credentials": func(ctx context.Context, p PeopleRows) (string, error) {
		rows, err := p.Credentials(ctx, "p-1")
		return one(rows, err, func(r iamdomain.CredentialRow) string { return r.Label })
	},
	"Sessions": func(ctx context.Context, p PeopleRows) (string, error) {
		rows, err := p.Sessions(ctx, "p-1")
		return one(rows, err, func(r iamdomain.SessionRecord) string { return r.UserAgent })
	},
	"Invitations": func(ctx context.Context, p PeopleRows) (string, error) {
		page, err := p.Invitations(ctx, iamdomain.InvitationsQuery{})
		return one(page.Invitations, err, func(r iamdomain.InvitationRow) string { return r.InvitedBy })
	},
	"SeatClaims": func(ctx context.Context, p PeopleRows) (string, error) {
		claims, err := p.SeatClaims(ctx, fleettime.Clock{})
		return one(claims.Bindings, err, func(r iamdomain.SeatBinding) string { return r.Login })
	},
	"SeatHolders": func(ctx context.Context, p PeopleRows) (string, error) {
		rows, err := p.SeatHolders(ctx)
		return one(rows, err, func(r iamdomain.SeatHolder) string { return r.Seat })
	},
	"History": func(ctx context.Context, p PeopleRows) (string, error) {
		page, err := p.History(ctx, iamdomain.HistoryQuery{})
		return one(page.Entries, err, func(r iamdomain.HistoryRow) string { return r.Actor })
	},
	"PositionAt": func(ctx context.Context, p PeopleRows) (string, error) {
		at, err := p.PositionAt(ctx, routedNow)
		return map[uint64]string{3: "own", 4: "peer"}[at], err
	},
}

// one is the node the one row of an answer names.
func one[T any](rows []T, err error, node func(T) string) (string, error) {
	if err != nil {
		return "", err
	}
	if len(rows) != 1 {
		return "", fmt.Errorf("%d rows, want one", len(rows))
	}
	return node(rows[0]), nil
}

// peopleThrough is rows current through seq of the identity log.
func peopleThrough(seq uint64) iamdomain.Through {
	return iamdomain.Through{KeyedTo: identityLogMade,
		At: statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Seq: seq}}
}

// A NODE WHOSE IDENTITY COPY IS OUT NEVER SHOWS ITS OWN ROWS, by any people
// read: another node's that hold everything this node's own did, everything the
// caller was admitted on and everything the last page shown held, or a refusal.
// Back in service it answers from its own again only once they hold the last
// two. Rows on two logs of one generation are not ordered, so a copy in service
// is not passed over for one.
//
// Mutations, each red over every read: answer own rows where no peer does; ask a
// peer whatever the copy's state; drop the caller's rows, or the last page's,
// from PeopleRows.through.
func TestACopyOutOfServiceNeverShowsItsOwnPeople(t *testing.T) {
	t.Parallel()
	if have := reflect.TypeFor[PeopleRows]().NumMethod(); have != len(peopleReads) {
		t.Fatalf("PeopleRows has %d reads and this case asks %d", have, len(peopleReads))
	}
	otherLog := peopleThrough(900)
	otherLog.KeyedTo = identityLogMade.Add(time.Hour)
	for name, tc := range map[string]struct {
		out              bool
		own, peer, shown iamdomain.Through
		admitted         iamdomain.Through
		noPeers          bool
		want             string
		why              error
	}{
		"in service":                               {own: peopleThrough(40), peer: peopleThrough(90), want: "own"},
		"out":                                      {out: true, own: peopleThrough(40), peer: peopleThrough(40), want: "peer"},
		"out, and the peer is behind it":           {out: true, own: peopleThrough(40), peer: peopleThrough(39)},
		"out, and the peer is on another log":      {out: true, own: peopleThrough(40), peer: otherLog},
		"out, and it can't say what it held":       {out: true, peer: peopleThrough(90), why: errPositionUnknown},
		"out, the caller admitted on newer rows":   {out: true, own: peopleThrough(40), admitted: peopleThrough(50), peer: peopleThrough(49)},
		"out, and the peer holds those too":        {out: true, own: peopleThrough(40), admitted: peopleThrough(50), peer: peopleThrough(50), want: "peer"},
		"out, a page already shown further on":     {out: true, own: peopleThrough(40), shown: peopleThrough(60), peer: peopleThrough(59)},
		"back, and short of that page":             {own: peopleThrough(59), shown: peopleThrough(60), peer: peopleThrough(60), want: "peer"},
		"back, short of it, with nobody to ask":    {own: peopleThrough(59), shown: peopleThrough(60), peer: peopleThrough(59)},
		"back, and it holds that page":             {own: peopleThrough(60), shown: peopleThrough(60), peer: peopleThrough(90), want: "own"},
		"back, short of what admitted the caller":  {own: peopleThrough(59), admitted: peopleThrough(60), peer: peopleThrough(60), want: "peer"},
		"in service, the last page on another log": {own: peopleThrough(40), shown: otherLog, peer: otherLog, want: "own"},
		"a node with nobody to ask through":        {own: peopleThrough(40), noPeers: true, want: "own"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				served := &directoryCopy{}
				served.listBy(listed{node: "peer", through: tc.peer})
				router := statelessWithDirectory(t, served).router
				ctx := t.Context()
				if tc.admitted.Known() {
					ctx = iam.WithPrincipal(ctx, iam.Principal{Kind: iam.KindPerson,
						AsOf: iam.RowsAt{Position: uint64(tc.admitted.At.Packed()), Log: tc.admitted.KeyedTo}})
				}
				for read, ask := range peopleReads {
					rows := PeopleRows{file: &reopened{}, own: listed{node: "own", through: tc.own}, peers: router,
						written: func() iamdomain.Through { return tc.own },
						out:     func(context.Context) bool { return tc.out }, shown: &peopleShown{at: tc.shown}}
					if tc.noPeers {
						rows.peers = nil
					}
					got, err := ask(ctx, rows)
					if got != tc.want || (tc.want == "") != (err != nil) || (tc.why != nil && !errors.Is(err, tc.why)) {
						t.Errorf("%s was answered by %q, %v, want %q", read, got, err, tc.want)
					}
				}
			})
		})
	}
}

// NO PAGE IS OLDER THAN THE ONE SHOWN BEFORE IT: the next page of a list, and
// the same one read again once this node's own copy is back. A page from a peer
// raises what the next must hold, and so does one of this node's own, whose copy may
// be replaced by an older one; one it already covers lowers nothing. An own copy
// that goes back over barriers alone goes on answering: they wrote no row.
//
// Mutations: drop saw from PeopleRows.through and the older peer answers; drop it from
// this node's own pages and the replaced copy does; tell it there what the rows are
// current through and the barriers are waited for.
func TestNoPeoplePageIsOlderThanTheOneBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		out := true
		own, wrote := listed{node: "own", through: peopleThrough(40)}, peopleThrough(40)
		rows := PeopleRows{file: &reopened{}, own: own, written: func() iamdomain.Through { return wrote }, out: func(context.Context) bool { return out },
			peers: statelessWithDirectory(t, served).router, shown: &peopleShown{}}
		for _, step := range []struct {
			peer uint64
			out  bool
			own  uint64
			// barriers is how much of own is barriers past the last record written.
			barriers uint64
			want     string
		}{
			{peer: 60, out: true, own: 40, want: "peer"},
			{peer: 58, out: true, own: 40},
			{peer: 61, out: true, own: 40, want: "peer"},
			{peer: 60, out: true, own: 40},
			{peer: 60, own: 60},
			{peer: 62, own: 60, want: "peer"},
			{peer: 62, own: 62, want: "own"},
			{peer: 62, own: 100, want: "own"},
			{peer: 90, own: 40},
			{peer: 101, own: 40, want: "peer"},
			{peer: 62, own: 110, barriers: 5, want: "own"},
			{peer: 62, own: 105, want: "own"},
		} {
			out = step.out
			rows.own = listed{node: "own", through: peopleThrough(step.own)}
			wrote = peopleThrough(step.own - step.barriers)
			served.listBy(listed{node: "peer", through: peopleThrough(step.peer)})
			got, err := peopleReads["People"](t.Context(), rows)
			if got != step.want || (step.want == "") != (err != nil) {
				t.Fatalf("with the peer at %d and this node at %d (out %v) the page is %q's, %v, want %q",
					step.peer, step.own, step.out, got, err, step.want)
			}
		}
	})
}

// swapped is an own copy replaced by an older one under a read of it.
type swapped struct {
	listed
	replace func()
}

func (s swapped) People(ctx context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	page, err := s.listed.People(ctx, q)
	s.replace()
	return page, err
}

// A PAGE READ AS THIS NODE'S COPY WAS REPLACED COUNTS FOR WHAT IT WAS READ FROM,
// not for the older copy that is there by the end of it. Mutation: record what the
// rows hold after the read alone.
func TestAPageReadAsTheCopyIsReplacedCountsForTheRowsItWasReadFrom(t *testing.T) {
	t.Parallel()
	wrote := peopleThrough(60)
	rows := PeopleRows{file: &reopened{}, written: func() iamdomain.Through { return wrote }, out: func(context.Context) bool { return false },
		own:   swapped{listed{node: "own", through: peopleThrough(60)}, func() { wrote = peopleThrough(40) }},
		shown: &peopleShown{}}
	if _, err := rows.People(t.Context(), iamdomain.PeopleQuery{}); err != nil {
		t.Fatal(err)
	}
	if got := rows.shown.through(); got != peopleThrough(60) {
		t.Errorf("the next page is held to %s, want the replaced copy's %s", got.At, peopleThrough(60).At)
	}
}

// OF TWO PAGES READ AT ONCE THE OLDER LOWERS NOTHING, though it is shown last: it was
// asked for before the newer one was seen. Mutation: record whatever came last.
func TestAPageReadBesideANewerOneLowersNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		served := &directoryCopy{}
		rows := PeopleRows{file: &reopened{}, own: listed{node: "own", through: peopleThrough(40)},
			out:   func(context.Context) bool { return true },
			peers: statelessWithDirectory(t, served).router, shown: &peopleShown{}}
		asked, err := rows.through(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		served.listBy(listed{node: "peer", through: peopleThrough(60)})
		if _, err := rows.People(t.Context(), iamdomain.PeopleQuery{}); err != nil {
			t.Fatal(err)
		}
		served.listBy(listed{node: "peer", through: peopleThrough(50)})
		if _, err := asked.People(t.Context(), iamdomain.PeopleQuery{}); err != nil {
			t.Fatal(err)
		}
		if got := rows.shown.through(); got != peopleThrough(60) {
			t.Errorf("the next page is asked for at %s, want the newer one's %s", got.At, peopleThrough(60).At)
		}
	})
}

// A PAGE OF THIS NODE'S OWN IS HELD TO WHAT WAS SHOWN IN THE FILE IT IS READ FROM: over a file
// replaced since, both begin again, and nothing is shown over two.
//
// Mutation: read the page from whatever file is there.
func TestAPeoplePageIsOfTheFileItWasHeldTo(t *testing.T) {
	t.Parallel()
	for swaps, want := range []int{1, 2, 2} {
		read := 0
		rows := PeopleRows{file: &reopened{swaps: uint64(swaps)}, written: func() iamdomain.Through { return peopleThrough(60) },
			out:   func(context.Context) bool { return false },
			own:   swapped{listed{node: "own", through: peopleThrough(60)}, func() { read++ }},
			shown: &peopleShown{}}
		_, err := rows.People(t.Context(), iamdomain.PeopleQuery{})
		if read != want || (swaps == 2) != errors.Is(err, statelog.ErrFileReplaced) || (swaps == 2) == rows.shown.through().Known() {
			t.Errorf("over %d swaps the page was read %d times (%v), and the next is held to %s", swaps, read, err, rows.shown.through().At)
		}
	}
}
