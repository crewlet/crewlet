package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// A WAITING PUT IS NEVER PASSED BY SMALLER ONES BEHIND IT: a take that does
// not fit holds every take asked after it, however small and however much is
// free, until it is let out. A budget that let the small ones by while room
// was free would starve a whole part behind a stream of small puts.
//
// Mutation: take by trying until one fits (a TryAcquire loop), and this goes
// red.
func TestAWaitingPutIsNeverPassedBySmallerOnesBehindIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := objstore.NewBuffers(10)
		first, err := b.Take(t.Context(), 6)
		if err != nil {
			t.Fatal(err)
		}
		var (
			mu    sync.Mutex
			order []string
		)
		took := func(who string) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, who)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			release, err := b.Take(t.Context(), 8)
			if err != nil {
				t.Error(err)
				return
			}
			took("large")
			release()
		})
		synctest.Wait()
		// SMALL PUTS KEEP ARRIVING while four bytes are free.
		for range 4 {
			wg.Go(func() {
				release, err := b.Take(t.Context(), 1)
				if err != nil {
					t.Error(err)
					return
				}
				took("small")
				release()
			})
			synctest.Wait()
		}
		mu.Lock()
		passed := len(order)
		mu.Unlock()
		if passed != 0 {
			t.Fatalf("%d takes behind a waiting one were let out while it waited: %v", passed, order)
		}
		first()
		wg.Wait()
		if !slices.Contains(order, "large") || len(order) != 5 {
			t.Fatalf("once the first take was given back, %v were let out, want the waiting one and "+
				"the four behind it", order)
		}
	})
}

// A TAKE THE BUDGET CANNOT ADMIT IS REFUSED, never waited on for ever: none,
// or more than the whole budget. A wait its context ends gives nothing back
// it did not take, and says why it ended.
func TestATakeOutsideTheBudgetIsRefusedAndAnEndedWaitHoldsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := objstore.NewBuffers(10)
		for _, n := range []int64{0, -1, 11} {
			if _, err := b.Take(t.Context(), n); err == nil {
				t.Errorf("a take of %d of a budget of 10 was admitted", n)
			}
		}
		held, err := b.Take(t.Context(), 10)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancelCause(t.Context())
		why := errors.New("the put's caller gave up")
		done := make(chan error, 1)
		go func() {
			_, err := b.Take(ctx, 4)
			done <- err
		}()
		synctest.Wait()
		cancel(why)
		if err := <-done; !errors.Is(err, why) {
			t.Fatalf("an ended wait answered %v, want its context's cause", err)
		}
		held()
		held()
		if again, err := b.Take(t.Context(), 10); err != nil {
			t.Fatalf("the whole budget is not free once its one take is given back, twice: %v", err)
		} else {
			again()
		}
	})
}

// A BODY SAYS THE MOST IT YIELDS where it can: a reader that tells what it
// holds unread, or a put's own reader, which is the least of that and the
// put's limit. A body that says nothing is unknown.
func TestABodySaysTheMostItYields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		r     io.Reader
		most  int64
		known bool
	}{
		{"bytes", bytes.NewReader(make([]byte, 12)), 12, true},
		{"string", strings.NewReader("seven b"), 7, true},
		{"buffer", bytes.NewBufferString("four"), 4, true},
		{"unknown", io.MultiReader(strings.NewReader("x")), 0, false},
	} {
		if most, known := objstore.MostOf(tc.r); most != tc.most || known != tc.known {
			t.Errorf("%s: says %d (%v), want %d (%v)", tc.name, most, known, tc.most, tc.known)
		}
	}
}

// AN OBJECT READ BACK SAYS WHAT IS LEFT OF IT, so a copy of it, a migration's,
// takes a buffer of its size rather than a whole part.
//
// Mutation: let an opened object say nothing, and this goes red.
func TestAnObjectReadBackSaysWhatIsLeftOfIt(t *testing.T) {
	t.Parallel()
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	o, err := store.Put(t.Context(), strings.NewReader("twelve bytes"), 100, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := store.Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if most, known := objstore.MostOf(r); most != 12 || !known {
		t.Fatalf("an object of 12 bytes opened says %d (%v)", most, known)
	}
	if _, err := io.ReadFull(r, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	if most, _ := objstore.MostOf(r); most != 7 {
		t.Fatalf("an object of 12 bytes with 5 read says %d are left", most)
	}
}

// A PUT TELLS ITS BACKEND THE MOST ITS BODY YIELDS: the least of what the
// body says and the put's limit, which a body that says nothing is held to.
//
// Mutation: hand the backend the caller's reader, or the limit alone, and
// this goes red.
func TestAPutTellsItsBackendTheMostItsBodyYields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		body  io.Reader
		limit int64
		most  int64
	}{
		{"a short body", bytes.NewReader(make([]byte, 12)), 100, 12},
		{"a body that says nothing", io.MultiReader(strings.NewReader("x")), 100, 100},
		{"a body past the limit", bytes.NewReader(make([]byte, 200)), 100, 100},
	} {
		rec := &mostRecorder{Backend: memobj.New()}
		store, err := objstore.NewStore(rec)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = store.Put(t.Context(), tc.body, tc.limit, objstore.PutMeta{})
		if rec.most != tc.most || !rec.known {
			t.Errorf("%s: the backend was told %d (%v), want %d", tc.name, rec.most, rec.known, tc.most)
		}
	}
}

// mostRecorder is a backend that records what each put's body says it holds.
type mostRecorder struct {
	objstore.Backend
	most  int64
	known bool
}

func (m *mostRecorder) Put(ctx context.Context, name string, r io.Reader, meta objstore.PutMeta) error {
	m.most, m.known = objstore.MostOf(r)
	return m.Backend.Put(ctx, name, r, meta)
}
