package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT ENDS A CREDENTIAL ENDS ITS OPEN CONNECTIONS WITHIN THE GRACE, a node
// behind its own log taking no longer: the figures' worst case, as openchecks.go
// adds it up.
func TestARoundsFiguresStayWithinTheGrace(t *testing.T) {
	t.Parallel()
	if worst := openCheckLag + openCheckEvery + vouchInterval + 2*openCheckBudget; worst > statelog.StallGrace {
		t.Errorf("a revoked credential keeps a connection open up to %s, past the %s grace", worst, statelog.StallGrace)
	}
}

// openBearer is the cookie the connection was opened with.
var openBearer = session.Bearer{Lineage: uuid.MustParse(callerLineage), Person: callerPerson,
	Epoch: 2, Generation: 1, StartPosition: 40}

// openRig is a node whose identity copy is out of service, its watch, and one
// connection held open on [callerLineage]'s session, decided at each move as the
// API decides one: again on a recheck and on one naming it, closed unread on one
// naming everyone.
type openRig struct {
	engine *Engine
	served *directoryCopy
	own    tokenDirectory
	watch  *vouching
	out    bool
	lag    time.Duration
	closed session.Row
}

func newOpenRig(t *testing.T) *openRig {
	t.Helper()
	rig := &openRig{served: &directoryCopy{}, out: true,
		own: rowsAt(40, tokenDirectory{err: errors.New("shut")})}
	rig.engine = statelessWithDirectory(t, rig.served)
	rig.engine.SetOnIdentityMoved(func(m iamdomain.Moved) {
		if m.Everyone {
			rig.closed = "dropped unread"
		}
		if m.Recheck || slices.Contains(m.Sessions, callerLineage) || slices.Contains(m.People, callerPerson) {
			rig.decide(t.Context())
		}
	})
	rig.watch = &vouching{lag: func(time.Time) time.Duration { return rig.lag },
		out: func(context.Context) bool { return rig.out }, moved: rig.engine.identityMoved}
	return rig
}

// rows is what a decision about the connection reads, as [Engine.callerRows]
// chooses it.
func (rig *openRig) rows() callerRows {
	rows := callerRows{own: &ownRows{tokenDirectory: rig.own}, over: &rig.engine.endedThrough}
	if rig.out {
		rows.peers = rig.engine.router
		rows.round = rig.engine.openRounds.current()
	}
	return rows
}

func (rig *openRig) decide(ctx context.Context) {
	ctx = iam.WithOpenConnection(ctx, time.Now())
	identity, err := rig.rows().session(ctx, callerLineage, callerPerson)
	if row := session.Standing(openBearer, identity, err).Row; row != session.RowValid {
		rig.closed = row
	}
}

// WHAT ENDS A SESSION REACHES A CONNECTION OPENED THROUGH A PEER on the watch's
// clock, never on this node's own applier, which stays silent throughout: a
// sign-out, a suspension and the whole company's sessions ended each close it,
// and so does every peer falling silent. Before that, and while a peer still
// answers "live", the connection stays, this copy passing the stall grace
// included. The peer applies the record as late as an answer may be old, and
// the close lands inside the grace.
//
// Mutations: let vouching.observe say nothing while the copy is out, and no case
// closes; let a round reuse the last one's answers, and the same.
func TestWhatEndsASessionReachesAConnectionOpenedThroughAPeer(t *testing.T) {
	t.Parallel()
	suspended, everyone := liveCaller(60), liveCaller(60)
	suspended.Person.Stage, suspended.Person.Epoch = iam.StageSuspended, 3
	everyone.Generation = 2
	for name, tc := range map[string]struct {
		after estate.IdentityReader
		want  session.Row
	}{
		"a sign-out":          {answering(overCaller(60)), session.RowEnded},
		"a suspension":        {answering(suspended), session.Standing(openBearer, suspended, nil).Row},
		"every session ended": {answering(everyone), session.Standing(openBearer, everyone, nil).Row},
		"no peer answering":   {nil, session.RowStalled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newOpenRig(t)
				rig.served.set(answering(liveCaller(50)))
				if tc.want == session.RowValid {
					t.Fatal("this case ends nothing")
				}
				start := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
				second := 0
				tick := func() { rig.watch.observe(t.Context(), start.Add(time.Duration(second)*time.Second)); second++ }
				for second < 90 {
					rig.lag = time.Duration(second) * time.Second
					tick()
				}
				if rig.closed != "" {
					t.Fatalf("the connection was let go (%s) while a peer answered that its session is live", rig.closed)
				}
				written := second
				for ; rig.closed == ""; tick() {
					if second-written == int(openCheckLag/time.Second) {
						rig.served.set(tc.after)
					}
					if second-written > int(statelog.StallGrace/time.Second) {
						t.Fatal("the connection outlived its session by more than the grace")
					}
				}
				if rig.closed != tc.want {
					t.Errorf("the connection was let go on %q, want %q", rig.closed, tc.want)
				}
				// THE TWO DECISIONS A SLOW PEER ADDS still fit beside it.
				if took := time.Duration(second-written)*time.Second + 2*openCheckBudget; took > statelog.StallGrace {
					t.Errorf("the connection outlived its session by up to %s, past the %s grace", took, statelog.StallGrace)
				}
			})
		})
	}
}

// ROWS TOO OLD FOR THE CLOCK KEEP NO CONNECTION OPEN, though a request is still
// served on them until the grace: a request asks again by itself. Past the grace
// the only rows there are serve neither. THIS NODE'S OWN ROWS are held to it as
// a peer's are, where no peer answers and where the one that does is too far
// behind too. Mutations: compare a round's answer with the grace, or hold the
// peer's alone to the clock, and the connection stays.
func TestAConnectionIsNotKeptOnRowsTooOldForTheClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const kept, late, past = openCheckLag, openCheckLag + time.Second, statelog.StallGrace + time.Second
		behind := func(lag time.Duration) estate.IdentityReader {
			if lag < 0 {
				return nil
			}
			i := liveCaller(50)
			i.Lag = lag
			return answering(i)
		}
		const none = time.Duration(-1)
		for _, tc := range []struct {
			peer, own          time.Duration
			request, connected session.Row
		}{
			{kept, none, session.RowValid, ""},
			{late, none, session.RowValid, session.RowStalled},
			{past, none, session.RowStalled, session.RowStalled},
			{none, kept, session.RowValid, ""},
			{none, late, session.RowValid, session.RowStalled},
			{none, past, session.RowStalled, session.RowStalled},
			{late, late, session.RowValid, session.RowStalled},
			{past, kept, session.RowStalled, ""},
		} {
			rig := newOpenRig(t)
			if tc.own != none {
				rig.own = behind(tc.own).(tokenDirectory)
			}
			rig.served.set(behind(tc.peer))
			request := rig.rows()
			request.round = nil
			if got := callerRowOf(t, request); got != tc.request {
				t.Errorf("a request on a peer's rows %s behind and own rows %s behind is on %q, want %q",
					tc.peer, tc.own, got, tc.request)
			}
			if rig.decide(t.Context()); rig.closed != tc.connected {
				t.Errorf("a connection on a peer's rows %s behind and own rows %s behind is let go on %q, want %q",
					tc.peer, tc.own, rig.closed, tc.connected)
			}
		}
	})
}

// A TOKEN BOUND TO NOTHING KEEPS ITS CONNECTION ON ROWS OF ANY AGE, as its
// requests are served: nothing bound is the narrower answer, and that token is
// what comes to fix this node's copy. One that is bound is held to the clock.
// Mutation: weigh a binding's lag whatever it binds, and the first is let go.
func TestATokenBoundToNothingKeepsItsConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newOpenRig(t)
		rig.own = rowsAt(50, tokenDirectory{vouch: iamdomain.Vouch{Lag: 2 * statelog.StallGrace}})
		ctx := iam.WithOpenConnection(t.Context(), time.Now())
		if bound, err := boundRowOf(ctx, rig.rows(), "token:ops"); err != nil || bound.Found {
			t.Errorf("a token bound to nothing = (%+v, %v), want it to act as itself", bound, err)
		}
		rig.engine.openRounds.next()
		rig.own.vouch.Lag = openCheckLag + time.Second
		rig.own.bound = iamdomain.Sighting{ID: "018f3a9c-0000-7000-8000-00000000a11c", Kind: iam.KindMachine,
			Stage: iam.StageActive, Login: "token:ops", Seat: "platform-lead"}
		if bound, err := boundRowOf(ctx, rig.rows(), "token:ops"); !errors.Is(err, errTooFarBehind) {
			t.Errorf("a bound token on rows past the clock = (%+v, %v), want %v", bound, err, errTooFarBehind)
		}
	})
}

// PEERS SILENT TO THE END LEAVE THIS NODE'S OWN ROWS THEIR WHOLE READ, in a
// round as in a request: without it every open connection closes at every round
// and comes back on a request those same rows serve. Mutation: bound a decision
// by [peerCheckBudget] alone, and the own read begins on a context already over.
func TestSilentPeersLeaveTheOwnRowsTheirRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rows := newOpenRig(t).rows()
		synctest.Test(t, func(t *testing.T) {
			rows.round = &openRound{asks: map[any]*roundAsk{}}
			var left time.Duration
			got, err := orOwn(iam.WithOpenConnection(t.Context(), time.Now()), rows, "a caller", "a caller's rows",
				func(string) time.Duration { return 0 },
				func(ctx context.Context, _ estate.Callers) (string, error) {
					<-ctx.Done()
					return "", ctx.Err()
				},
				func(ctx context.Context, _ bool) (string, error) {
					deadline, _ := ctx.Deadline()
					left = time.Until(deadline)
					return "own", ctx.Err()
				})
			if err != nil || got != "own" {
				t.Errorf("two silent peers = (%q, %v), want this node's own rows", got, err)
			}
			if left < requestReadBudget {
				t.Errorf("the own rows had %s to be read in, want a request's %s", left, requestReadBudget)
			}
		})
	})
}

// THE COPY COMING BACK DECIDES EVERY CONNECTION ONCE MORE, on its own rows: a
// decision a peer answered while the copy was already catching up may have read
// "live" from before the record this node then applied. Mutation: say nothing as
// the copy comes back, and the connection stays on the peer's last word.
func TestACopyComingBackDecidesWhatAPeerLastAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newOpenRig(t)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		rig.served.set(rowsAt(50, tokenDirectory{session: func(string, string) session.Identity {
			once.Do(func() { close(entered) })
			<-release
			return liveCaller(50)
		}}))
		start := time.Now()
		done := make(chan struct{})
		go func() { defer close(done); rig.watch.observe(t.Context(), start) }()
		<-entered
		// THE COPY IS BACK in the middle of that decision, holding the sign-out.
		close(release)
		<-done
		if rig.closed != "" {
			t.Fatalf("the peer's answer let the connection go on %q, want it kept", rig.closed)
		}
		rig.own, rig.out = answering(overCaller(60)), false
		rig.watch.observe(t.Context(), start.Add(vouchInterval))
		if rig.closed != session.RowEnded {
			t.Errorf("after the copy came back the connection is on %q, want %q", rig.closed, session.RowEnded)
		}
	})
}

// EVERY CONNECTION OF ONE SESSION COSTS A ROUND ONE ASK, and the next round one
// more; another session asks for itself; an ask that failed is asked again
// inside its round, so a reconnect is not refused on it; and a request never
// joins one. Mutations: key every ask alike and the second session is answered
// the first's facts; keep a failure and the reconnect is refused.
func TestARoundAsksOncePerCredential(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newOpenRig(t)
		var asks atomic.Int64
		var failing atomic.Bool
		gate := make(chan struct{})
		rig.served.set(rowsAt(50, tokenDirectory{session: func(lineage, _ string) session.Identity {
			asks.Add(1)
			<-gate
			i := liveCaller(50)
			if failing.Load() {
				i.Lag = openCheckLag + time.Second
			}
			if lineage != callerLineage {
				i.Person.Login = "omar"
			}
			return i
		}}))
		decide := func(rows callerRows, lineage string) (session.Identity, error) {
			return rows.session(iam.WithOpenConnection(t.Context(), time.Now()), lineage, callerPerson)
		}
		const sockets = 40
		rows := rig.rows()
		var all, ready sync.WaitGroup
		ready.Add(sockets)
		for range sockets {
			all.Go(func() {
				ready.Done()
				if i, err := decide(rows, callerLineage); err != nil || i.Person.Login != "sarah.chen" {
					t.Errorf("a socket's decision = (%+v, %v), want its own person", i, err)
				}
			})
		}
		ready.Wait()
		close(gate)
		all.Wait()
		if got := asks.Load(); got != 1 {
			t.Errorf("%d sockets of one session cost %d asks, want 1", sockets, got)
		}
		if i, err := decide(rows, uuid.NewString()); err != nil || i.Person.Login != "omar" || asks.Load() != 2 {
			t.Errorf("another session = (%+v, %v) after %d asks, want its own answer from its own ask", i, err, asks.Load())
		}
		rig.engine.openRounds.next()
		failing.Store(true)
		if _, err := decide(rig.rows(), callerLineage); err == nil || asks.Load() != 3 {
			t.Errorf("the next round = %v after %d asks, want an ask of its own, refused as too old", err, asks.Load())
		}
		failing.Store(false)
		if _, err := decide(rig.rows(), callerLineage); err != nil || asks.Load() != 4 {
			t.Errorf("after a failure in the same round = %v after %d asks, want it asked again", err, asks.Load())
		}
		request := rig.rows()
		request.round = nil
		for range 2 {
			if got := callerRowOf(t, request); got != session.RowValid {
				t.Errorf("a request is on %q, want %q", got, session.RowValid)
			}
		}
		if got := asks.Load(); got != 6 {
			t.Errorf("two requests took the asks to %d, want one each on 4", got)
		}
	})
}

// TWO TOKENS OF ONE ID AND TWO SECRETS SHARE NO ANSWER: the answer says whether
// the secret presented is the right one. Mutation: key a machine token's ask by
// its id, and the wrong secret is answered as the right one's.
func TestARoundNeverSharesOneTokensAnswerWithAnotherSecret(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newOpenRig(t)
		rig.served.set(rowsAt(50, tokenDirectory{token: routedToken()}))
		ctx := iam.WithOpenConnection(t.Context(), time.Now())
		right := credential.Token{ID: routedTokenID, Position: 40, Secret: routedTokenSecret}
		wrong := right
		wrong.Secret = "00" + routedTokenSecret[2:]
		rows := rig.rows()
		good, err := rows.machineToken(ctx, right)
		if err != nil {
			t.Fatal(err)
		}
		bad, err := rows.machineToken(ctx, wrong)
		if err != nil {
			t.Fatal(err)
		}
		if good.Verifier == bad.Verifier {
			t.Error("the wrong secret was answered with the right one's facts")
		}
	})
}
