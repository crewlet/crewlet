package natsobj_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
)

// A PUT WAITS FOR ITS BUFFER while the node's puts hold the whole budget, and
// stores nothing: its one message is taken from a budget no larger than the
// node counts, never allocated beside it. A put whose wait its caller ends
// says so.
//
// Mutations, each red: allocate a put's buffer without taking it from the
// budget; size the budget past what the node counts.
func TestAPutWaitsForItsBufferWhileThePutsHoldTheBudget(t *testing.T) {
	t.Parallel()
	b := open(t, memberClient(t))
	budget := natsobj.BuffersOf(b)
	if most := natsobj.BufferBytes - natsobj.PutBuffersBytes; budget.Size() > natsobj.PutBuffersBytes || most <= 0 {
		t.Fatalf("the puts take from a budget of %d bytes; the node counts %d of its %d for them",
			budget.Size(), natsobj.PutBuffersBytes, natsobj.BufferBytes)
	}
	release, err := budget.Take(t.Context(), natsobj.PutBuffersBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancelCause(t.Context())
	why := errors.New("the caller gave up")
	done := make(chan error, 1)
	go func() { done <- b.Put(ctx, "waits", strings.NewReader("a small object"), objstore.PutMeta{}) }()
	cancel(why)
	if err := <-done; !errors.Is(err, why) || !strings.Contains(err.Error(), "buffer") {
		t.Fatalf("a put with the budget held whole answered %v, want its wait for a buffer ended by its caller", err)
	}
	if _, err := b.Stat(t.Context(), "waits"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("the put that never had a buffer left an object: %v", err)
	}
}

// A BODY THAT YIELDS MORE THAN IT SAID IS REFUSED, and leaves nothing: its put
// took a buffer of the length the body gave, and a put never sends past what
// it took.
func TestABodyThatYieldsMoreThanItSaidIsRefused(t *testing.T) {
	t.Parallel()
	b := open(t, memberClient(t))
	err := b.Put(t.Context(), "lies", &understated{r: strings.NewReader(strings.Repeat("x", 100)), says: 10},
		objstore.PutMeta{})
	if err == nil || !strings.Contains(err.Error(), "said it holds") {
		t.Fatalf("a body that said 10 bytes and yielded 100 was stored: %v", err)
	}
	if _, err := b.Stat(t.Context(), "lies"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("the refused put left an object: %v", err)
	}
}

// understated is a body that says it holds says bytes, whatever it yields.
type understated struct {
	r    io.Reader
	says int
}

func (u *understated) Len() int                   { return u.says }
func (u *understated) Read(p []byte) (int, error) { return u.r.Read(p) }
