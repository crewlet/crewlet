package jsprovision

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// countedConn is a connection a case makes anew by adding to its count.
type countedConn struct{ atomic.Uint64 }

func (c *countedConn) Renewals() uint64 { return c.Load() }

// askedAt is when each request of a read went out. A read asks each on a goroutine of
// its own, and a bubble's clock moving between two of them orders neither before the
// other for the race detector: only the lock does.
type askedAt struct {
	mu sync.Mutex
	at []time.Duration
}

// add notes a request and answers how many there are with it.
func (a *askedAt) add(at time.Duration) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at = append(a.at, at)
	return len(a.at)
}

func (a *askedAt) all() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.at)
}

// A REQUEST LOST WITH ITS CONNECTION IS ASKED AGAIN ONCE THERE IS A NEW ONE.
//
// The broker here answers only what is asked on the connection made anew, as a
// server does that closed the old one under replies too large for it. The read
// carries a reply of megabytes across a link that keeps moving, the shape that
// waited its caller's two minutes out: past its time for asking it asked nothing,
// and every request it waited for was gone.
//
// Mutation: don't watch the connection, and every case still waits. Mutation:
// leave the time for asking as it was, and the last case asks once on the new
// connection and never again.
func TestARequestLostWithItsConnectionIsAskedAgainOnTheNewOne(t *testing.T) {
	t.Parallel()
	const arrival = 11 * time.Second
	production := Clustered(true).Timing().Arriving(arrival)
	past := production.Lookup + 20*time.Second
	for _, c := range []struct {
		name string
		// drop is when the connection is made anew, from the read's start.
		drop time.Duration
		// unheard is how many requests on the new connection nobody answers.
		unheard int32
	}{
		{"inside the first request's term", 3 * time.Second, 0},
		{"past the time for asking", past, 0},
		{"past it, and the first on the new connection goes unanswered", past, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				conn := &countedConn{}
				var anew atomic.Int32
				moving := scriptedLink{moving: func() bool { return true }}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r := reading(ctx, production.Following(moving, 4*time.Minute).On(conn),
					func(ctx context.Context) (int, error) {
						if conn.Load() > 0 && anew.Add(1) > c.unheard {
							return 7, nil
						}
						<-ctx.Done()
						return 0, ctx.Err()
					})
				time.Sleep(c.drop)
				synctest.Wait()
				if r.returned() {
					t.Fatalf("the read returned (%d, %v) before its connection was made anew", r.v, r.err)
				}
				conn.Add(1)
				within := stillPeriod + time.Duration(c.unheard)*(production.ReadTerm+production.ReAsk)
				time.Sleep(within)
				synctest.Wait()
				if !r.returned() {
					cancel()
					<-r.done
					t.Fatalf("the read still waited %v after its connection was made anew, for requests "+
						"that went with the old one", within)
				}
				if r.err != nil || r.v != 7 {
					t.Fatalf("the read answered (%d, %v), want the reply on the new connection", r.v, r.err)
				}
			})
		})
	}
}

// A CONNECTION THAT STAYS CHANGES NOTHING, AND ONE DROP IS ASKED ONCE FOR.
//
// Watching the connection adds no request to a read nobody answers, and a drop
// just before a re-ask that is due anyway sends one request, not that and
// another beside it: each may bring megabytes.
//
// Mutation: ask at every look at the connection, and the first case asks more.
// Mutation: don't read the count at a re-ask, and the second asks twice.
func TestAReadAsksNoMoreThanItsConnectionLost(t *testing.T) {
	t.Parallel()
	production := Clustered(true).Timing()
	asked := func(t *testing.T, timing Timing, during func()) int32 {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		var asks atomic.Int32
		r := reading(ctx, timing, unanswered(&asks))
		during()
		n := asks.Load()
		cancel()
		<-r.done
		return n
	}
	t.Run("the connection stays", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			wait := func() { time.Sleep(production.Lookup - time.Second/2); synctest.Wait() }
			bare := asked(t, production, wait)
			if watched := asked(t, production.On(&countedConn{}), wait); watched != bare || bare < 2 {
				t.Errorf("a read asked %d requests with its connection watched and %d without, want the "+
					"same, and more than one", watched, bare)
			}
		})
	})
	t.Run("dropped just before a re-ask", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			conn := &countedConn{}
			// Between two looks at the connection, so the re-ask comes first.
			timing := production.On(conn)
			timing.ReAsk += stillPeriod / 2
			due := timing.ReadTerm + timing.ReAsk
			n := asked(t, timing, func() {
				time.Sleep(due - time.Millisecond)
				synctest.Wait()
				conn.Add(1)
				time.Sleep(time.Millisecond + stillPeriod)
				synctest.Wait()
			})
			if n != 2 {
				t.Errorf("a read whose connection dropped as its re-ask came due asked %d requests, want "+
					"the first and one more", n)
			}
		})
	})
}

// A CONNECTION CUT IN A LOOP IS ASKED NO FASTER THAN ONE NOBODY ANSWERS ON.
//
// Replies too large for the connection are what cut it, so an ask at every
// new one would be what cuts the next. A caller with no deadline is held to the
// ceiling it began with, however often its connection is made anew.
//
// Mutation: ask at once at every new connection, and the read asks once a look.
// Mutation: begin the ceiling afresh too, and the read never ends.
func TestAConnectionCutInALoopIsAskedNoFaster(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		production := Clustered(true).Timing()
		conn := &countedConn{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var asks atomic.Int32
		r := reading(ctx, production.On(conn), unanswered(&asks))
		cuts := int(production.Lookup / stillPeriod)
		for range cuts {
			time.Sleep(stillPeriod)
			conn.Add(1)
		}
		synctest.Wait()
		if !r.returned() {
			cancel()
			<-r.done
			t.Fatalf("a read with no deadline still ran at its ceiling of %v", production.Lookup)
		}
		usual := int32(production.Lookup / (production.ReadTerm + production.ReAsk))
		if n := asks.Load(); n > usual+1 {
			t.Errorf("a read whose connection was cut %d times asked %d requests, want at most the %d of "+
				"one nobody answers and the one at once", cuts, n, usual)
		}
	})
}

// A SECOND CUT IS NOT WAITED OUT AT THE REPLY'S TERM.
//
// A reply of megabytes across a link is presumed lost only after minutes, so a
// read that asked at once for the first cut alone would be silent again after
// the second, for longer than its caller waits.
//
// Mutation: hold the later asks to the read's own term, and the read still waits.
func TestASecondCutIsAskedForWithinSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		timing := Clustered(true).Timing().Arriving(331 * time.Second)
		conn := &countedConn{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := reading(ctx, timing.On(conn), func(ctx context.Context) (int, error) {
			if conn.Load() == 2 {
				return 7, nil
			}
			<-ctx.Done()
			return 0, ctx.Err()
		})
		for range 2 {
			time.Sleep(stillPeriod)
			conn.Add(1)
		}
		within := 2*timing.ReAsk + 2*stillPeriod
		time.Sleep(within)
		synctest.Wait()
		if !r.returned() {
			cancel()
			<-r.done
			t.Fatalf("the read still waited %v after its connection was cut a second time", within)
		}
		if r.err != nil || r.v != 7 {
			t.Fatalf("the read answered (%d, %v), want the reply on the third connection", r.v, r.err)
		}
	})
}

// A READ EASED ASKS AS OFTEN AS ANY WHILE AN ELECTION RUNS, AND SELDOM AFTER.
//
// Its reply may be megabytes, and a broker slower than the read term builds one
// for every request. Asked every two seconds to its ceiling, fifteen of them wait
// for one client, which a server closes the connection over.
//
// Mutations: give every request the read term, and it asks fifteen times; ease from
// the second request, and one lost to an election at 2 s is not asked again at 4; give
// a small question its delivery's arrival as its term ([Timing.Arriving]), and it is
// asked once in that time.
func TestAnEasedReadAsksSeldomOnceAnElectionIsOver(t *testing.T) {
	t.Parallel()
	const handling, arrival = 11 * time.Second, 40 * time.Second
	const pace = ReadTerm + ReAsk
	production := Clustered(true).Timing()
	for _, c := range []struct {
		name   string
		timing Timing
		ends   time.Duration
		asked  []time.Duration
	}{
		// The next would be due at the ceiling, past which nothing is asked.
		{"a reply of megabytes", production.Easing(handling), LookupBudget,
			[]time.Duration{0, pace, 2 * pace, 3*pace + handling}},
		// Its answer waits as long as the delivery takes to arrive.
		{"a small question behind a large delivery", production.Trailing(arrival), LookupBudget + arrival,
			[]time.Duration{0, pace, 2 * pace, 10 * time.Second, 16 * time.Second, 22 * time.Second,
				28 * time.Second, 34 * time.Second, 40 * time.Second, 46 * time.Second, 52 * time.Second,
				58 * time.Second, 64 * time.Second}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var asked askedAt
				_, err := ReadWith(t.Context(), c.timing, func(ctx context.Context) (int, error) {
					asked.add(time.Since(start))
					<-ctx.Done()
					return 0, ctx.Err()
				}, nil)
				if !Unanswered(t.Context(), err) {
					t.Fatalf("a read nobody answered said %v, want its silence", err)
				}
				if took := time.Since(start); took != c.ends {
					t.Errorf("the read ended after %v, want its ceiling, %v", took, c.ends)
				}
				if at := asked.all(); !slices.Equal(at, c.asked) {
					t.Errorf("the read asked at %v, want %v", at, c.asked)
				}
			})
		})
	}
}
