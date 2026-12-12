package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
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

// A TURN OUTSIDE A STORE'S READ IS NOTHING: a backend's request made with no
// read's context (a put, a listing) waits its turn with no watchdog to tell.
func TestATurnOutsideARead(t *testing.T) {
	t.Parallel()
	done := objstore.WaitingTurn(t.Context())
	done()
	done()
}
