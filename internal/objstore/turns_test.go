package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// queueing is a backend whose requests wait their turn for a while before the
// bucket answers them, as a request past s3obj's cap on connections waits for
// one: the open's before it begins the stream, a piece's before it is handed
// over. After its turn a request answers at once, or never where hang is set.
type queueing struct {
	objstore.Backend
	// open and piece are how long the open and the second piece wait, and
	// sleep waits, on the case's clock.
	open, piece time.Duration
	hang        bool
	sleep       func(ctx context.Context, d time.Duration)
}

func (q *queueing) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	q.turn(ctx, q.open)
	if q.hang && q.piece == 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r, err := q.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, err
	}
	return &queuedBody{q: q, ctx: ctx, r: r}, nil
}

// turn waits d for a turn, saying so ([objstore.WaitingTurn]).
func (q *queueing) turn(ctx context.Context, d time.Duration) {
	if d == 0 {
		return
	}
	done := objstore.WaitingTurn(ctx)
	defer done()
	q.sleep(ctx, d)
}

// queuedBody hands over its first piece at once and waits its turn before the
// second, then hangs there where its backend says to.
type queuedBody struct {
	q     *queueing
	ctx   context.Context
	r     io.ReadCloser
	reads int
}

func (b *queuedBody) Read(p []byte) (int, error) {
	b.reads++
	if b.reads == 2 {
		b.q.turn(b.ctx, b.q.piece)
		if b.q.hang {
			<-b.ctx.Done()
			return 0, b.ctx.Err()
		}
	}
	return b.r.Read(p[:min(len(p), 100)])
}

func (b *queuedBody) Close() error { return b.r.Close() }

// A WAIT FOR A TURN IS NOT A STALL: a read whose open or piece waits for one
// of its backend's connections for longer than the stall bound is read whole,
// since a queue is the backend's order, not the backend stopping; and a read
// whose backend stops after its turn is ended a stall bound after the turn
// came, never sooner and never later, so the queue moves the watchdog's start
// and nothing else.
func TestAWaitForATurnIsNotAStall(t *testing.T) {
	t.Parallel()
	// A BOUND UNDER THE READ'S DEADLINE (objstore.ReadBudget, a minute and
	// more), so the watchdog and not the deadline ends the hanging read.
	const stall = 10 * time.Second
	const wait = 5 * stall / 2
	for _, c := range []struct {
		name        string
		open, piece time.Duration
	}{
		{"an open", wait, 0},
		{"a piece", 0, wait},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				backend := &queueing{Backend: memobj.New(), sleep: func(ctx context.Context, d time.Duration) {
					select {
					case <-time.After(d):
					case <-ctx.Done():
					}
				}}
				s := newStore(t, backend)
				body := patterned(1000, 5)
				o := put(t, s, body)
				objstore.SetStall(s, stall)
				backend.open, backend.piece = c.open, c.piece

				got, err := readAll(t, s, o)
				if err != nil || !bytes.Equal(got, body) {
					t.Fatalf("a read whose %s waited %v for its turn = %d bytes, %v; want it whole",
						c.name, wait, len(got), err)
				}

				backend.hang = true
				started := time.Now()
				_, err = readAll(t, s, o)
				if !errors.Is(err, objstore.ErrStalled) {
					t.Fatalf("a read whose backend stopped after its turn = %v; want ErrStalled", err)
				}
				if took := time.Since(started); took != wait+stall {
					t.Fatalf("the read was ended %v in; want its turn's %v and a stall's %v",
						took, wait, stall)
				}
			})
		})
	}
}

// A TURN OUTSIDE A BUDGET IS NOTHING: a backend's request made with no
// budget's context waits its turn with no budget or watchdog to tell.
func TestATurnOutsideARead(t *testing.T) {
	t.Parallel()
	done := objstore.WaitingTurn(t.Context())
	done()
	done()
}

// slotted is a backend whose gets each hold one of its slots from their open
// to their close, as a request holds one of s3obj's capped connections, and
// wait their turn for one in arrival order while every slot is held
// ([objstore.WaitingTurn]). A get's body hands over its bytes as the context
// it was opened under says ([holding]).
type slotted struct {
	objstore.Backend
	slots chan struct{}
	taken atomic.Int64
	sleep func(ctx context.Context, d time.Duration) error
}

// newSlotted is a [slotted] backend of n slots, its bodies paced on the
// bubble's clock ([slotSleep]).
//
//fixedwait:bubble
func newSlotted(n int) *slotted {
	return &slotted{Backend: memobj.New(), slots: make(chan struct{}, n), sleep: slotSleep}
}

// slotSleep waits d on the bubble's clock, or until ctx ends, with its error.
//
//fixedwait:bubble
func slotSleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *slotted) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	done := objstore.WaitingTurn(ctx)
	select {
	case s.slots <- struct{}{}:
		done()
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
	s.taken.Add(1)
	r, err := s.Backend.Get(ctx, name, off, n)
	if err != nil {
		<-s.slots
		return nil, err
	}
	h, _ := ctx.Value(holdingKey{}).(holding)
	return &slottedBody{s: s, ctx: ctx, r: r, h: h}, nil
}

// holding is how a held get's body hands over its bytes: one every pace,
// none at all after the first moved of them, and at once when pace is zero.
type holding struct {
	pace  time.Duration
	moved int
	hang  bool
}

type holdingKey struct{}

func holdingAs(ctx context.Context, h holding) context.Context {
	return context.WithValue(ctx, holdingKey{}, h)
}

type slottedBody struct {
	s     *slotted
	ctx   context.Context
	r     io.ReadCloser
	h     holding
	reads int
	once  sync.Once
}

func (b *slottedBody) Read(p []byte) (int, error) {
	if b.h.pace == 0 {
		return b.r.Read(p)
	}
	b.reads++
	if b.h.hang && b.reads > b.h.moved {
		<-b.ctx.Done()
		return 0, b.ctx.Err()
	}
	if err := b.s.sleep(b.ctx, b.h.pace); err != nil {
		return 0, err
	}
	return b.r.Read(p[:min(len(p), 1)])
}

func (b *slottedBody) Close() error {
	b.once.Do(func() { <-b.s.slots })
	return b.r.Close()
}

// holdSlots opens n reads of o that hold their slots, each as h says, and
// answers them with the error each read ends in.
func holdSlots(t *testing.T, s *objstore.Store, o objstore.Object, n int, h func(i int) holding) (
	[]io.ReadCloser, []chan error) {

	t.Helper()
	readers := make([]io.ReadCloser, n)
	ends := make([]chan error, n)
	for i := range n {
		// A SPAN FAR PAST THE CASE, so a holder's own budget never ends it.
		r, err := s.OpenSpanning(holdingAs(t.Context(), h(i)), o, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		readers[i], ends[i] = r, make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, r)
			ends[i] <- err
		}()
	}
	t.Cleanup(func() {
		for _, r := range readers {
			_ = r.Close()
		}
	})
	return readers, ends
}

// A READ'S BUDGET COUNTS FROM ITS TURN: a read that waits behind every held
// slot for longer than its whole budget is read whole once a slot frees, since
// the queue is the backend's order and shedding load is an admission limit's
// to decide, never an accidental deadline's.
//
// Mutation, red: count the budget from the open, its wait included.
func TestAReadsBudgetCountsFromItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backend := newSlotted(32)
		s := newStore(t, backend)
		objstore.SetStall(s, time.Hour)
		held := put(t, s, patterned(1000, 3))
		body := patterned(1000, 5)
		o := put(t, s, body)
		readers, _ := holdSlots(t, s, held, 32, func(int) holding { return holding{pace: time.Second} })

		read := make(chan error, 1)
		var got []byte
		go func() {
			var err error
			got, err = readAll(t, s, o)
			read <- err
		}()
		wait := objstore.ReadBudget(o.Size) + objstore.ReadBase
		time.Sleep(wait)
		synctest.Wait()
		select {
		case err := <-read:
			t.Fatalf("a read waiting its turn ended %v in, before any slot freed: %v", wait, err)
		default:
		}
		_ = readers[0].Close()
		if err := <-read; err != nil || !bytes.Equal(got, body) {
			t.Fatalf("a read that waited %v for its turn, past its %v budget = %d bytes, %v; want it whole",
				wait, objstore.ReadBudget(o.Size), len(got), err)
		}
	})
}

// A READ THAT HOLDS ITS SLOT PAST ITS BUDGET IS ENDED BY IT, a budget after
// its turn came: the wait is not counted, and the time it holds the backend
// all is, so a read trickling under the stall watchdog's notice still ends.
func TestAReadHeldPastItsBudgetIsEndedByIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backend := newSlotted(1)
		s := newStore(t, backend)
		objstore.SetStall(s, time.Hour)
		held := put(t, s, patterned(1000, 3))
		o := put(t, s, patterned(1000, 5))
		readers, _ := holdSlots(t, s, held, 1, func(int) holding { return holding{pace: time.Second} })

		read := make(chan error, 1)
		began := time.Now()
		go func() {
			r, err := s.Open(holdingAs(t.Context(), holding{pace: time.Minute}), o)
			if err == nil {
				_, err = io.Copy(io.Discard, r)
				_ = r.Close()
			}
			read <- err
		}()
		time.Sleep(objstore.ReadBase)
		_ = readers[0].Close()
		err := <-read
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, objstore.ErrStalled) {
			t.Fatalf("a read held past its budget = %v; want its budget's end", err)
		}
		if took, want := time.Since(began), objstore.ReadBase+objstore.ReadBudget(o.Size); took != want {
			t.Fatalf("the read was ended %v in; want its %v wait and its %v budget", took,
				objstore.ReadBase, objstore.ReadBudget(o.Size))
		}
	})
}

// A WAITER ITS CALLER GIVES UP ON TAKES NO SLOT: it returns its caller's
// error, and the slot freed after never goes to a read nobody waits for.
func TestAWaiterItsCallerGivesUpOnTakesNoSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		backend := newSlotted(32)
		s := newStore(t, backend)
		objstore.SetStall(s, time.Hour)
		held := put(t, s, patterned(1000, 3))
		o := put(t, s, patterned(1000, 5))
		readers, _ := holdSlots(t, s, held, 32, func(int) holding { return holding{pace: time.Second} })

		ctx, cancel := context.WithCancel(t.Context())
		read := make(chan error, 1)
		go func() {
			r, err := s.Open(ctx, o)
			if err == nil {
				_ = r.Close()
			}
			read <- err
		}()
		time.Sleep(objstore.ReadBase)
		cancel()
		select {
		case err := <-read:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a waiter its caller gave up on = %v; want the caller's error", err)
			}
		case <-time.After(objstore.ReadBase):
			t.Fatalf("a waiter its caller gave up on still waits %v later", objstore.ReadBase)
		}
		_ = readers[0].Close()
		synctest.Wait()
		if n := backend.taken.Load(); n != 32 {
			t.Fatalf("the backend handed out %d slots; want only the 32 held reads'", n)
		}
	})
}

// THE 33RD READ WAITS ITS TURN, AND A HOLDER THAT STALLS GIVES IT UP: a read
// queued behind 32 moving reads waits past the stall bound unended, and the
// holder whose backend then stops is ended by its own watchdog a stall after
// its last byte, its slot going to the read that waited.
func TestTheReadPastTheCapWaitsAndAStalledHolderGivesUpItsSlot(t *testing.T) {
	t.Parallel()
	const stall = 10 * time.Second
	synctest.Test(t, func(t *testing.T) {
		backend := newSlotted(32)
		s := newStore(t, backend)
		objstore.SetStall(s, stall)
		held := put(t, s, patterned(1000, 3))
		body := patterned(1000, 5)
		o := put(t, s, body)
		began := time.Now()
		readers, ends := holdSlots(t, s, held, 32, func(i int) holding {
			return holding{pace: stall / 2, moved: 4, hang: i == 0}
		})

		read := make(chan error, 1)
		var got []byte
		go func() {
			var err error
			got, err = readAll(t, s, o)
			read <- err
		}()
		err := <-ends[0]
		if !errors.Is(err, objstore.ErrStalled) {
			t.Fatalf("the holder whose backend stopped = %v; want ErrStalled", err)
		}
		if took, want := time.Since(began), 4*stall/2+stall; took != want {
			t.Fatalf("the stalled holder was ended %v in; want its last byte's %v and a stall's %v",
				took, 4*stall/2, stall)
		}
		_ = readers[0].Close()
		if err := <-read; err != nil || !bytes.Equal(got, body) {
			t.Fatalf("the read that waited %v past the cap, %v past its stall bound = %d bytes, %v; "+
				"want it whole", 3*stall, 2*stall, len(got), err)
		}
	})
}

// A BUDGET ENDS AS A DEADLINE AND COUNTS NO TURN: waits for a turn, its own
// or a budget's inside it, move its end by their length, and it ends with the
// deadline's error, which a context made from it ends with too.
func TestABudgetEndsAsADeadlineAndCountsNoTurn(t *testing.T) {
	t.Parallel()
	const budget = time.Minute
	synctest.Test(t, func(t *testing.T) {
		outer, cancel := objstore.WithBudget(t.Context(), budget)
		defer cancel()
		inner, cancelInner := objstore.WithBudget(outer, time.Hour)
		defer cancelInner()
		child, cancelChild := context.WithCancel(outer)
		defer cancelChild()
		began := time.Now()

		done := objstore.WaitingTurn(inner)
		time.Sleep(3 * budget)
		done()
		if err := outer.Err(); err != nil {
			t.Fatalf("a budget whose work waited %v for a turn ended: %v", 3*budget, err)
		}
		<-outer.Done()
		if took := time.Since(began); took != 4*budget {
			t.Fatalf("the budget ended %v in; want its %v wait and its own %v", took, 3*budget, budget)
		}
		for name, ctx := range map[string]context.Context{"the budget": outer, "a context made from it": child} {
			synctest.Wait()
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("%s ended with %v; want a deadline's error", name, ctx.Err())
			}
		}
		if at, ok := objstore.SpentAt(inner); !ok || !at.Equal(began.Add(4*budget)) {
			t.Fatalf("SpentAt = %v, %v; want the budget's end", at, ok)
		}
	})
}
