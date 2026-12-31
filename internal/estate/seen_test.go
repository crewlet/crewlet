package estate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// identityLog is when the identity log of these cases was made.
var identityLog = time.Unix(1000, 0).UTC()

// rowsAt is identity rows current through seq of the log made at made.
func rowsAt(made time.Time, generation uint32, seq uint64) iamdomain.Through {
	return iamdomain.Through{KeyedTo: made,
		At: statelog.Position{Stream: identityStream, Generation: generation, Seq: seq}}
}

// applier is a data node's identity directory whose rows follow a log: they move
// where a case moves them, and a barrier appended there is applied at once unless
// the case holds the node back.
type applier struct {
	directory
	mu    sync.Mutex
	at    iamdomain.Through
	moved chan struct{}
	// end is the log's last sequence.
	end uint64
	// takes is how long an append takes, fails why it can't be made, and lags how
	// long the node needs to apply it.
	takes, lags time.Duration
	fails       error
	// abandoned is an applier that has stopped.
	abandoned bool
	asks      int
}

func applierAt(at iamdomain.Through, end uint64) *applier {
	return &applier{at: at, end: end, moved: make(chan struct{})}
}

func (a *applier) Through() iamdomain.Through {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.at
}

func (a *applier) SignInByIssuer(ctx context.Context, blind string, end uint64) (iamdomain.IssuerSignIn, error) {
	now := a.directory
	now.through = a.Through()
	return now.SignInByIssuer(ctx, blind, end)
}

// appliedSeats is who holds each seat on an applier's rows, and no other people page.
type appliedSeats struct {
	PeopleReader
	rows *applier
}

func (s appliedSeats) Through() iamdomain.Through { return s.rows.Through() }

func (s appliedSeats) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return s.rows.SeatHolders(ctx)
}

func (a *applier) move(to iamdomain.Through) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at = to
	close(a.moved)
	a.moved = make(chan struct{})
}

func (a *applier) asked() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asks
}

func (a *applier) reached(ctx context.Context, at statelog.Position) error {
	for {
		a.mu.Lock()
		there, moved, abandoned := a.at.At.Packed() >= at.Packed(), a.moved, a.abandoned
		a.mu.Unlock()
		switch {
		case there:
			return nil
		case abandoned:
			return statelog.ErrWaitAbandoned
		}
		select {
		case <-moved:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (a *applier) beyond(ctx context.Context, at statelog.Position, _ time.Time) (statelog.Position, bool, error) {
	a.mu.Lock()
	a.asks++
	takes, lags, fails := a.takes, a.lags, a.fails
	a.mu.Unlock()
	select {
	case <-time.After(takes): //fixedwait:simulated how long the append takes
	case <-ctx.Done():
		return statelog.Position{}, false, ctx.Err()
	}
	if fails != nil {
		return statelog.Position{}, false, fails
	}
	a.mu.Lock()
	a.end++
	end := statelog.Position{Stream: identityStream, Generation: a.at.At.Generation, Seq: a.end}
	to := iamdomain.Through{At: end, KeyedTo: a.at.KeyedTo}
	a.mu.Unlock()
	if beyond := end.Seq <= at.Seq; !beyond {
		return statelog.Position{}, false, nil
	}
	time.AfterFunc(lags, func() { a.move(to) }) //fixedwait:simulated how long the node takes to apply it
	return end, true, nil
}

// whoMayAct is every operation that answers who may act, asked as its callers ask
// it, by a caller with no rows of its own.
var whoMayAct = map[string]func(context.Context, *Router) error{
	"identity.session": func(ctx context.Context, r *Router) error {
		_, err := r.Callers(iamdomain.Through{}).Session(ctx, sessionLineage, sessionPerson)
		return err
	},
	"identity.session_standing": func(ctx context.Context, r *Router) error {
		_, err := r.Callers(iamdomain.Through{}).SessionStanding(ctx, sessionLineage, tokenApplied)
		return err
	},
	"identity.machine_token": func(ctx context.Context, r *Router) error {
		_, err := r.Callers(iamdomain.Through{}).MachineToken(ctx, presentedToken())
		return err
	},
	"identity.binding": func(ctx context.Context, r *Router) error {
		_, _, err := r.Callers(iamdomain.Through{}).BindingByLogin(ctx, "jane.doe")
		return err
	},
	"identity.service_account": func(ctx context.Context, r *Router) error {
		_, _, err := r.Callers(iamdomain.Through{}).ServiceAccount(ctx, "ci:release")
		return err
	},
	"identity.requester": func(ctx context.Context, r *Router) error {
		_, _, err := r.Callers(iamdomain.Through{}).Requester(ctx, "jane")
		return err
	},
	"identity.sign_in": func(ctx context.Context, r *Router) error {
		_, err := r.Callers(iamdomain.Through{}).SignIn(ctx, "jane.doe", "")
		return err
	},
	"identity.sign_in_by_issuer": func(ctx context.Context, r *Router) error {
		_, err := r.Callers(iamdomain.Through{}).SignInByIssuer(ctx, "blind-of-the-issuers-account", 0)
		return err
	},
	"identity.held_seats": func(ctx context.Context, r *Router) error {
		_, err := r.AnyPeople(nil).SeatHolders(ctx)
		return err
	},
}

// unservedBy reports whether err is every node's having no answer.
func unservedBy(err error) bool {
	var unserved *ErrUnserved
	return errors.As(err, &unserved)
}

// EVERY READ OF THE IDENTITY ROWS IS DECLARED: one a right is decided on, which
// never goes back, or a people page's, which its own reader holds to what it was
// shown. Mutation: drop decidesWhoMayAct from any one of the nine.
func TestEveryIdentityReadSaysWhetherARightIsDecidedOnIt(t *testing.T) {
	t.Parallel()
	// A PAGE SHOWS ROWS AND DECIDES NOTHING, and its reader ([People]) is held to
	// what it was shown.
	shown := []string{
		"identity.credentials",
		"identity.history",
		"identity.holdings",
		"identity.invitations",
		"identity.people",
		"identity.person",
		"identity.person_at_address",
		"identity.person_by_login",
		"identity.position_at",
		"identity.seat_claims",
		"identity.sessions",
	}
	pages := func(name string) bool { return slices.Contains(shown, name) }
	found := 0
	for name, spec := range registry {
		_, asked := whoMayAct[name]
		if spec.class != opRead || spec.domain != identityDomain {
			if spec.decides || asked {
				t.Errorf("%s decides who may act and reads no identity row", name)
			}
			continue
		}
		switch {
		case spec.decides && pages(name), !spec.decides && !pages(name):
			t.Errorf("%s reads identity rows: declare it with decidesWhoMayAct, or list it among the people "+
				"pages' reads with the reader that keeps it from going back", name)
		case spec.decides != asked:
			t.Errorf("%s decides who may act = %v, and these cases ask it = %v", name, spec.decides, asked)
		}
		if spec.decides {
			found++
		}
	}
	if found != len(whoMayAct) {
		t.Errorf("%d operations decide who may act, want the %d asked here", found, len(whoMayAct))
	}
}

// NO ANSWER ABOUT WHO MAY ACT IS FROM BEFORE ONE ALREADY GIVEN, whichever of the
// nine gave it. A node that is only behind is waited for; rows of a later
// generation, or of a log made since, answer; those of a log made before, or of
// one nobody can name, don't.
//
// Mutations: leave the raise out of the router; send no [request.Seen]; let the
// server answer whatever its rows are; compare the positions alone.
func TestNoAnswerAboutWhoMayActIsFromBeforeTheLast(t *testing.T) {
	t.Parallel()
	for name, ask := range whoMayAct {
		for _, tc := range []struct {
			name   string
			other  iamdomain.Through
			served bool
		}{
			{"one record short", rowsAt(identityLog, 1, 39), false},
			{"the same rows", rowsAt(identityLog, 1, 40), true},
			{"a later generation", rowsAt(identityLog, 2, 3), true},
			{"an earlier generation", rowsAt(identityLog, 0, 900), false},
			{"a log made since", rowsAt(identityLog.Add(time.Hour), 1, 3), true},
			{"a log made before", rowsAt(identityLog.Add(-time.Hour), 1, 900), false},
			{"a log nobody can name", rowsAt(time.Time{}, 1, 900), false},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					f := newFleet(t, "data-a", "data-b")
					_, ahead := f.first(t, f.client)
					ahead.set(func(n *fakeNode) { n.applier = applierAt(rowsAt(identityLog, 1, 40), 90) })
					f.other(ahead).set(func(n *fakeNode) { n.applier = applierAt(tc.other, 90) })
					if err := ask(t.Context(), f.client); err != nil {
						t.Fatalf("the node ahead: %v", err)
					}
					ahead.set(func(n *fakeNode) { n.outOfService = true })
					if err := ask(t.Context(), f.client); tc.served && err != nil || !tc.served && !unservedBy(err) {
						t.Errorf("the other node's answer: %v, want served = %v", err, tc.served)
					}
				})
			})
		}
	}
}

// A NODE'S OWN COPY IS HELD AS A PEER'S IS, both ways round. Mutation: leave the
// check, or the raise, out of the router's in-process run.
func TestTheNodesOwnCopyIsHeldToTheLastAnswerToo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ own, peer uint64 }{
		"its own answered last":    {40, 39},
		"the peer's answered last": {39, 40},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-b")
				peer := f.nodes["data-b"]
				peer.set(func(n *fakeNode) { n.applier = applierAt(rowsAt(identityLog, 1, tc.peer), 90) })
				own := &fakeNode{name: "data-a", units: chartOf("data-a"),
					applier: applierAt(rowsAt(identityLog, 1, tc.own), 90)}
				r := f.router(t, "data-a", own)
				ask := func() error {
					_, err := r.Callers(iamdomain.Through{}).Session(t.Context(), sessionLineage, sessionPerson)
					return err
				}
				first, second := own, peer
				if tc.peer > tc.own {
					first, second = peer, own
				}
				second.set(func(n *fakeNode) { n.outOfService = true })
				if err := ask(); err != nil {
					t.Fatalf("the first answer: %v", err)
				}
				first.set(func(n *fakeNode) { n.outOfService = true })
				second.set(func(n *fakeNode) { n.outOfService = false })
				if err := ask(); !unservedBy(err) {
					t.Errorf("rows one record short of the last answer's: %v, want no answer", err)
				}
			})
		})
	}
}

// A NODE A MOMENT BEHIND IS WAITED FOR, and one behind for good costs one read
// budget, whatever the number of nodes. Mutation: answer `behind` at once.
func TestANodeBehindTheLastAnswerIsWaitedFor(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a", "data-b")
		late := map[*fakeNode]*applier{}
		for _, n := range f.nodes {
			late[n] = applierAt(rowsAt(identityLog, 1, 39), 90)
			n.set(func(n *fakeNode) { n.applier = late[n] })
		}
		f.client.session.Saw(rowsAt(identityLog, 1, 40))
		_, first := f.first(t, f.client)
		time.AfterFunc(700*time.Millisecond, func() { late[first].move(rowsAt(identityLog, 1, 40)) })
		took := func() (time.Duration, error) {
			begun := time.Now()
			err := whoMayAct["identity.session"](t.Context(), f.client)
			return time.Since(begun), err
		}
		if waited, err := took(); err != nil || waited != 700*time.Millisecond {
			t.Errorf("a node 700ms behind: %v after %v, want its answer then", err, waited)
		}
		f.client.session.Saw(rowsAt(identityLog, 1, 41))
		if waited, err := took(); !unservedBy(err) || waited != statelog.ReadBudget {
			t.Errorf("both nodes behind: %v after %v, want no answer after %v", err, waited, statelog.ReadBudget)
		}
	})
}

// A LOG THAT LOST ITS END LOCKS NOBODY OUT: what was seen past it comes down to
// where it ends, and the node that said so answers within the same question. The
// next one waits for nothing, and a write's floor stays where it was.
//
// Mutations: never ask for the end; leave it off the reply; answer without holding
// it; drop what was seen rather than lower it.
func TestWhatWasSeenPastTheLogsEndComesDownToIt(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		node := applierAt(rowsAt(identityLog, 1, 30), 30)
		node.takes, node.lags = 60*time.Millisecond, 5*time.Millisecond
		f.nodes["data-a"].set(func(n *fakeNode) { n.applier = node })
		f.client.session.Saw(rowsAt(identityLog, 1, 40))
		begun := time.Now()
		if err := whoMayAct["identity.session"](t.Context(), f.client); err != nil {
			t.Fatalf("the question that found the end: %v", err)
		}
		if took := time.Since(begun); took != seenLook+65*time.Millisecond {
			t.Errorf("it took %v, want %v and the barrier", took, seenLook)
		}
		if got := f.client.session.Seen(); got != rowsAt(identityLog, 1, 31) {
			t.Errorf("what was seen is %+v, want the log's end at 31", got)
		}
		begun = time.Now()
		if err := whoMayAct["identity.binding"](t.Context(), f.client); err != nil || time.Since(begun) != 0 {
			t.Errorf("the next question: %v after %v, want an answer at once", err, time.Since(begun))
		}
		if asks := node.asked(); asks != 1 {
			t.Errorf("the log's end was asked for %d times, want once", asks)
		}
	})
}

// AN END FOUND TOO LATE TO REACH SERVES THE NEXT QUESTION: this one has no answer,
// and what was seen has come down all the same. Mutation: carry the end on an
// answer alone.
func TestAnEndFoundTooLateServesTheNextQuestion(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		f := newFleet(t, "data-a")
		node := applierAt(rowsAt(identityLog, 1, 30), 30)
		node.takes, node.lags = 800*time.Millisecond, 500*time.Millisecond
		f.nodes["data-a"].set(func(n *fakeNode) { n.applier = node })
		f.client.session.Saw(rowsAt(identityLog, 1, 40))
		begun := time.Now()
		if err := whoMayAct["identity.session"](t.Context(), f.client); !unservedBy(err) || time.Since(begun) != statelog.ReadBudget {
			t.Errorf("the first question: %v after %v, want no answer after %v", err, time.Since(begun), statelog.ReadBudget)
		}
		if got := f.client.session.Seen(); got != rowsAt(identityLog, 1, 31) {
			t.Errorf("what was seen is %+v, want the log's end at 31", got)
		}
		if err := whoMayAct["identity.session"](t.Context(), f.client); err != nil {
			t.Errorf("the next question: %v", err)
		}
		if asks := node.asked(); asks != 1 {
			t.Errorf("the log's end was asked for %d times, want once", asks)
		}
	})
}

// WHERE NOBODY CAN SAY WHERE THE LOG ENDS, WHAT WAS SEEN STANDS, and there is no
// answer: an append refused, one that found the position on the log, an applier
// that stopped. Mutation: answer once the append has failed.
func TestWhatWasSeenStandsWhereTheEndIsUnknown(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*applier){
		"the append is refused":   func(a *applier) { a.fails = errors.New("the log is full") },
		"the append never ends":   func(a *applier) { a.takes = time.Hour },
		"the position is there":   func(a *applier) { a.end = 90 },
		"the applier has stopped": func(a *applier) { a.abandoned = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				f := newFleet(t, "data-a", "data-b")
				for _, n := range f.nodes {
					node := applierAt(rowsAt(identityLog, 1, 30), 30)
					set(node)
					n.set(func(n *fakeNode) { n.applier = node })
				}
				f.client.session.Saw(rowsAt(identityLog, 1, 40))
				begun := time.Now()
				if err := whoMayAct["identity.session"](t.Context(), f.client); !unservedBy(err) {
					t.Errorf("the question: %v, want no answer", err)
				} else if !strings.Contains(err.Error(), "data-a") {
					t.Errorf("%v names no node", err)
				}
				if took := time.Since(begun); took > statelog.ReadBudget {
					t.Errorf("it took %v, want no more than one budget", took)
				}
				if got := f.client.session.Seen(); got != rowsAt(identityLog, 1, 40) {
					t.Errorf("what was seen is %+v, want it to stand at 40", got)
				}
			})
		})
	}
}

// WHAT WAS SEEN ONLY GOES UP, whatever order the answers arrive in, and comes down
// only to an end found for exactly what is held, leaving a write's floor alone.
//
// Mutations: take every answer's position; lower whatever is held; lower the
// write's floor with it.
func TestWhatWasSeenGoesUpAndComesDownOnlyForWhatItIs(t *testing.T) {
	t.Parallel()
	s := NewSession()
	s.Observe(rowsAt(identityLog, 1, 60).At)
	s.Saw(rowsAt(identityLog, 1, 40))
	s.Saw(rowsAt(identityLog, 1, 39))
	s.Saw(rowsAt(time.Time{}, 1, 900))
	if got := s.Seen(); got != rowsAt(identityLog, 1, 40) {
		t.Fatalf("after a late answer it is %+v, want 40", got)
	}
	s.Saw(rowsAt(identityLog, 1, 41))
	s.Lower(rowsAt(identityLog, 1, 40), rowsAt(identityLog, 1, 31))
	if got := s.Seen(); got != rowsAt(identityLog, 1, 41) {
		t.Errorf("raised while the end was asked for, it is %+v, want 41", got)
	}
	s.Lower(rowsAt(identityLog, 1, 41), rowsAt(identityLog, 1, 42))
	s.Lower(rowsAt(identityLog, 1, 41), rowsAt(identityLog, 2, 3))
	s.Lower(rowsAt(identityLog, 1, 41), iamdomain.Through{})
	if got := s.Seen(); got != rowsAt(identityLog, 1, 41) {
		t.Errorf("an end that is none for it moved it to %+v, want 41", got)
	}
	s.Lower(rowsAt(identityLog, 1, 41), rowsAt(identityLog, 1, 31))
	if got := s.Seen(); got != rowsAt(identityLog, 1, 31) {
		t.Errorf("past the log's end it is %+v, want the end at 31", got)
	}
	if got := s.Floors([]string{identityStream}); !slices.Equal(got, []statelog.Position{rowsAt(identityLog, 1, 60).At}) {
		t.Errorf("the write's floor is %v, want it where it was", got)
	}
}
