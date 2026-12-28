package estate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
)

// peopleLog is when the identity log these cases' rows are on was made.
var peopleLog = time.Unix(1000, 0).UTC()

// peopleAt is rows current through seq of that log.
func peopleAt(seq uint64) iamdomain.Through {
	return iamdomain.Through{KeyedTo: peopleLog, At: statelog.Position{Stream: identityStream, Seq: seq}}
}

// peopleRows is a data node's directory as the people pages read it: one person
// named for the node, and one person's sessions, a few to a part.
type peopleRows struct {
	mu       sync.Mutex
	name     string
	through  iamdomain.Through
	sessions []iamdomain.SessionRecord
	parts    int

	// stuck answers every part of the sessions with the first one.
	stuck bool

	// after runs once a part of the sessions is read.
	after func(*peopleRows)
}

func (p *peopleRows) Through() iamdomain.Through {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.through
}

func (p *peopleRows) reach(at iamdomain.Through) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.through = at
}

func (p *peopleRows) People(context.Context, iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	return iamdomain.PeoplePage{People: []iamdomain.PersonRow{{ID: "p-1", Login: p.name}}, Next: "p-1"}, nil
}

func (p *peopleRows) Person(_ context.Context, id string) (iamdomain.PersonRow, error) {
	switch id {
	case "p-1":
		return iamdomain.PersonRow{ID: id, Login: p.name}, nil
	case "p-wide":
		return iamdomain.PersonRow{ID: id, NameSealed: make([]byte, queue.MaxPayloadBytes)}, nil
	}
	return iamdomain.PersonRow{}, iamdomain.ErrNotFound
}

func (p *peopleRows) PersonByLogin(_ context.Context, login string) (iamdomain.Sighting, error) {
	return iamdomain.Sighting{ID: "p-1", Kind: iam.KindPerson, Login: login, Seat: "jane",
		Credentials: []iamdomain.Credential{{ID: "c-1", Verifier: verifier}}}, nil
}

func (p *peopleRows) PersonAtAddress(_ context.Context, blind string, end uint64) (iamdomain.PersonRow, error) {
	if end != 0 {
		return iamdomain.PersonRow{}, errors.New("held to an end that nobody read")
	}
	return iamdomain.PersonRow{ID: "p-1", EmailSealed: []byte("of " + blind)}, nil
}

func (p *peopleRows) SeatHoldersHeld(context.Context) ([]iamdomain.SeatHolder, error) {
	return []iamdomain.SeatHolder{{Seat: "jane", Person: "p-1", Stage: iam.StageActive}}, nil
}

func (p *peopleRows) Holdings(context.Context, string) (iamdomain.HoldingPage, error) {
	return iamdomain.HoldingPage{}, nil
}

func (p *peopleRows) Credentials(context.Context, string) ([]iamdomain.CredentialRow, error) {
	return nil, nil
}

func (p *peopleRows) SessionsHeld(_ context.Context, _ string, after iamdomain.SessionCursor) (
	[]iamdomain.SessionRecord, iamdomain.SessionCursor, error) {

	p.mu.Lock()
	defer p.mu.Unlock()
	var out []iamdomain.SessionRecord
	var next iamdomain.SessionCursor
	for _, row := range p.sessions {
		at := iamdomain.SessionCursor{CreatedAt: row.CreatedAt, Lineage: row.Lineage}
		if after.Lineage != "" && !p.stuck && !at.Past(after) {
			continue
		}
		if len(out) == p.parts {
			last := out[len(out)-1]
			next = iamdomain.SessionCursor{CreatedAt: last.CreatedAt, Lineage: last.Lineage}
			break
		}
		out = append(out, row)
	}
	if p.after != nil {
		p.after(p)
	}
	return out, next, nil
}

func (p *peopleRows) Invitations(context.Context, iamdomain.InvitationsQuery) (iamdomain.InvitationPage, error) {
	return iamdomain.InvitationPage{Invitations: []iamdomain.InvitationRow{{ID: "i-1", Verifier: verifier}}}, nil
}

func (p *peopleRows) SeatClaimsHeld(context.Context, fleettime.Clock) (iamdomain.SeatClaims, error) {
	return iamdomain.SeatClaims{}, nil
}

func (p *peopleRows) History(context.Context, iamdomain.HistoryQuery) (iamdomain.HistoryPage, error) {
	return iamdomain.HistoryPage{}, nil
}

func (p *peopleRows) PositionAt(context.Context, time.Time) (uint64, error) { return 7, nil }

// openedAtMinute is a session opened at minute n, whose lineage says so.
func openedAtMinute(n int) iamdomain.SessionRecord {
	return iamdomain.SessionRecord{Lineage: "s-" + string(rune('a'+n)), PersonID: "p-1",
		CreatedAt: peopleLog.Add(time.Duration(n) * time.Minute)}
}

func lineages(rows []iamdomain.SessionRecord) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row.Lineage)
	}
	return out
}

// A PEOPLE PAGE COMES FROM ROWS THAT HOLD WHAT IT MUST: a node behind the
// position is waited for and then passed over, one on another log is passed over
// at once whatever its number, and with nobody else the page is refused, never
// answered from rows that are older. A page that names no position is answered by
// nobody, save one asked of any rows ([Router.AnyPeople]), which any node answers that
// can say what it holds. What the answer's rows held comes back with it.
//
// Mutations: drop the Covers check from holdsPeople and "behind" and "another
// log" are answered by the first node; ask it of a known position alone and the
// page that names none is; answer a page asked of any rows without asking whether the
// node can say what it holds.
func TestAPeoplePageComesFromRowsHoldingWhatItMust(t *testing.T) {
	t.Parallel()
	otherLog := peopleAt(900)
	otherLog.KeyedTo = peopleLog.Add(time.Hour)
	for name, tc := range map[string]struct {
		first, next, asked iamdomain.Through
		whatever           bool
		from               string
	}{
		"the first holds it":         {first: peopleAt(50), next: peopleAt(60), asked: peopleAt(50), from: "first"},
		"the first is behind":        {first: peopleAt(49), next: peopleAt(50), asked: peopleAt(50), from: "next"},
		"the first on another log":   {first: otherLog, next: peopleAt(50), asked: peopleAt(50), from: "next"},
		"the first can't say":        {next: peopleAt(50), asked: peopleAt(50), from: "next"},
		"neither holds it":           {first: peopleAt(49), next: peopleAt(48), asked: peopleAt(50)},
		"no position is asked for":   {first: peopleAt(50), next: peopleAt(50)},
		"a position on no known log": {first: peopleAt(50), next: peopleAt(50), asked: iamdomain.Through{At: peopleAt(1).At}},
		"any rows":                   {first: peopleAt(1), next: peopleAt(50), whatever: true, from: "first"},
		"any, and one can't say":     {next: peopleAt(1), whatever: true, from: "next"},
		"any, and neither can say":   {whatever: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				first.set(func(n *fakeNode) { n.people = &peopleRows{name: "first", through: tc.first} })
				f.other(first).set(func(n *fakeNode) { n.people = &peopleRows{name: "next", through: tc.next} })
				var held iamdomain.Through
				saw := func(at iamdomain.Through) { held = at }
				people := f.client.People(tc.asked, saw)
				if tc.whatever {
					people = f.client.AnyPeople(saw)
				}
				page, err := people.People(t.Context(), iamdomain.PeopleQuery{})
				if tc.from == "" {
					if err == nil {
						t.Fatalf("the page was answered as %+v, want it refused", page)
					}
					return
				}
				if err != nil || len(page.People) != 1 || page.People[0].Login != tc.from {
					t.Fatalf("the page = %+v, %v, want the %s node's", page, err, tc.from)
				}
				if want := map[string]iamdomain.Through{"first": tc.first, "next": tc.next}[tc.from]; held != want {
					t.Errorf("the page's rows are said to hold %+v, want %+v", held, want)
				}
			})
		})
	}
}

// A DATA NODE OF THE BUILD BEFORE THE PEOPLE READS IS PASSED OVER by every one of them,
// as one without rows is: it ran nothing and doesn't know the name. With no other
// node a read is refused as nobody's to serve. Mutation: declare a read that isn't
// idempotent, or answer an unknown name as a failure.
func TestANodeBeforeThePeopleReadsIsPassedOver(t *testing.T) {
	t.Parallel()
	reads := map[string]func(context.Context, People) error{
		"identity.people": func(ctx context.Context, p People) error {
			_, err := p.People(ctx, iamdomain.PeopleQuery{})
			return err
		},
		"identity.holdings":        func(ctx context.Context, p People) error { _, err := p.Holdings(ctx, ""); return err },
		"identity.person":          func(ctx context.Context, p People) error { _, err := p.Person(ctx, "p-1"); return err },
		"identity.person_by_login": func(ctx context.Context, p People) error { _, err := p.PersonByLogin(ctx, "jane.doe"); return err },
		"identity.person_at_address": func(ctx context.Context, p People) error {
			row, err := p.PersonAtAddress(ctx, "a-blind")
			if err == nil && string(row.EmailSealed) != "of a-blind" {
				return fmt.Errorf("the row of another address came: %q", row.EmailSealed)
			}
			return err
		},
		"identity.credentials": func(ctx context.Context, p People) error { _, err := p.Credentials(ctx, "p-1"); return err },
		"identity.sessions":    func(ctx context.Context, p People) error { _, err := p.Sessions(ctx, "p-1"); return err },
		"identity.invitations": func(ctx context.Context, p People) error {
			_, err := p.Invitations(ctx, iamdomain.InvitationsQuery{})
			return err
		},
		"identity.seat_claims": func(ctx context.Context, p People) error { _, err := p.SeatClaims(ctx); return err },
		"identity.held_seats":  func(ctx context.Context, p People) error { _, err := p.SeatHolders(ctx); return err },
		"identity.history": func(ctx context.Context, p People) error {
			_, err := p.History(ctx, iamdomain.HistoryQuery{})
			return err
		},
		"identity.position_at": func(ctx context.Context, p People) error { _, err := p.PositionAt(ctx, peopleLog); return err },
	}
	if have := reflect.TypeFor[People]().NumMethod(); have != len(reads) {
		t.Fatalf("People has %d reads and this case asks %d", have, len(reads))
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				met := make(chan struct{}, 4)
				before := func(n *fakeNode) {
					n.people = &peopleRows{through: peopleAt(50)}
					n.olderBuild = func(r request) request {
						if r.Op == name {
							r.Op += ".undeclared"
							met <- struct{}{}
						}
						return r
					}
				}
				first.set(before)
				f.other(first).set(func(n *fakeNode) { n.people = &peopleRows{through: peopleAt(50)} })
				people := f.client.People(peopleAt(50), nil)
				if err := read(t.Context(), people); err != nil {
					t.Errorf("with one node of the older build: %v, want the other node's answer", err)
				}
				if len(met) != 1 {
					t.Errorf("the older node was asked %d times, want once before the other", len(met))
				}
				f.other(first).set(before)
				var unserved *ErrUnserved
				if err := read(t.Context(), people); !errors.As(err, &unserved) {
					t.Errorf("with both of the older build: %v, want it unserved", err)
				}
			})
		})
	}
}

// A NODE A MOMENT BEHIND IS WAITED FOR rather than passed over: with one data
// node left, a page asked for just after a change is that node's to answer once
// it has applied it. Mutation: drop the wait from holdsPeople and it is refused.
func TestANodeAMomentBehindIsWaitedForAPeoplePage(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		rows := &peopleRows{name: "data-a", through: peopleAt(49)}
		f.nodes["data-a"].set(func(n *fakeNode) { n.people = catchesUp{peopleRows: rows, to: peopleAt(50), asked: new(int)} })
		page, err := f.client.People(peopleAt(50), nil).People(t.Context(), iamdomain.PeopleQuery{})
		if err != nil || len(page.People) != 1 {
			t.Errorf("the page = %+v, %v, want the node's once it caught up", page, err)
		}
	})
}

// catchesUp is rows that reach a position after they are first asked where they
// are, as they do under a wait.
type catchesUp struct {
	*peopleRows
	to    iamdomain.Through
	asked *int
}

func (c catchesUp) Through() iamdomain.Through {
	at := c.peopleRows.Through()
	if *c.asked++; *c.asked == 1 {
		c.reach(c.to)
	}
	return at
}

// ONE PERSON'S SESSIONS, JOINED FROM PARTS TWO NODES ANSWERED, HOLD EACH THAT
// STOOD THROUGH THE READ ONCE. The first part's node ends the newest session and
// goes out of service; the next part comes from the other node, whose rows hold
// that and a session opened since. A count of rows would skip one of the older
// sessions, or answer one twice. A node behind the first part answers no part
// after it, so nothing ended there reads as open here.
//
// Mutations: page by offset in SessionsHeld; drop the position each part raises
// in People.Sessions, and the node behind answers the second part.
func TestSessionsJoinedFromPartsHoldEachOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		next iamdomain.Through
		want []string
	}{
		"the next node holds the first part": {next: peopleAt(60), want: []string{"s-f", "s-e", "s-d", "s-c", "s-b", "s-a"}},
		"the next node is behind it":         {next: peopleAt(59)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				_, first := f.first(t, f.client)
				first.set(func(n *fakeNode) {
					n.people = &peopleRows{through: peopleAt(60), parts: 2, sessions: []iamdomain.SessionRecord{
						openedAtMinute(5), openedAtMinute(4), openedAtMinute(3), openedAtMinute(2), openedAtMinute(1), openedAtMinute(0)},
						after: func(*peopleRows) { first.set(func(n *fakeNode) { n.outOfService = true }) }}
				})
				f.other(first).set(func(n *fakeNode) {
					n.people = &peopleRows{through: tc.next, parts: 2, sessions: []iamdomain.SessionRecord{
						openedAtMinute(6), openedAtMinute(4), openedAtMinute(3), openedAtMinute(2), openedAtMinute(1), openedAtMinute(0)}}
				})
				got, err := f.client.People(peopleAt(50), nil).Sessions(t.Context(), "p-1")
				if tc.want == nil {
					if err == nil {
						t.Fatalf("the sessions were answered as %v from rows older than their first part", lineages(got))
					}
					return
				}
				if err != nil || !slices.Equal(lineages(got), tc.want) {
					t.Errorf("the sessions = %v, %v, want %v", lineages(got), err, tc.want)
				}
			})
		})
	}
}

// A PART THAT DOES NOT GO ON IS REFUSED, or one node answering the same part
// again holds the page for ever. Mutation: drop the Past check from
// People.Sessions and the read never ends.
func TestASessionsPartThatDoesNotGoOnIsRefused(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) {
			n.people = &peopleRows{through: peopleAt(50), parts: 1, stuck: true,
				sessions: []iamdomain.SessionRecord{openedAtMinute(2), openedAtMinute(1)}}
		})
		got, err := f.client.People(peopleAt(50), nil).Sessions(t.Context(), "p-1")
		if err == nil || !strings.Contains(err.Error(), "not past") {
			t.Errorf("the sessions = %v, %v, want the part that repeats refused", lineages(got), err)
		}
	})
}

// NO PEOPLE READ CARRIES WHAT A SECRET IS CHECKED AGAINST. A login's row crosses
// as its binding and an invitation without its verifier. Mutations: answer the
// Sighting in opPeopleByLogin; drop the blanking in opPeopleInvitations.
func TestNoPeopleReadCarriesWhatASecretIsCheckedAgainst(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.people = &peopleRows{through: peopleAt(50)} })
		people := f.client.People(peopleAt(50), nil)
		bound, err := people.PersonByLogin(t.Context(), "jane.doe")
		if err != nil || bound.ID != "p-1" || bound.Seat != "jane" {
			t.Fatalf("the binding = %+v, %v", bound, err)
		}
		invited, err := people.Invitations(t.Context(), iamdomain.InvitationsQuery{})
		if err != nil || len(invited.Invitations) != 1 {
			t.Fatalf("the invitations = %+v, %v", invited, err)
		}
		for _, answer := range []any{bound, invited} {
			raw, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), verifier) {
				t.Errorf("%T crossed with a verifier in it: %s", answer, raw)
			}
		}
	})
}

// A ROW NO MESSAGE CARRIES IS AN ERROR THAT NAMES THE READ, never an empty page
// that asks for itself again, and nobody's row is still that. Mutation: drop the
// operation's name from askPeople's error.
func TestARowNoMessageCarriesIsAnErrorNamingTheRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		f.nodes["data-a"].set(func(n *fakeNode) { n.people = &peopleRows{through: peopleAt(50)} })
		people := f.client.People(peopleAt(50), nil)
		if _, err := people.Person(t.Context(), "p-wide"); !errors.Is(err, queue.ErrTooLarge) ||
			!strings.Contains(err.Error(), "identity.person ") {
			t.Errorf("a row too large to cross = %v, want an error naming identity.person", err)
		}
		if _, err := people.Person(t.Context(), "p-9"); !errors.Is(err, iamdomain.ErrNotFound) {
			t.Errorf("a person nobody holds = %v, want it said", err)
		}
	})
}
