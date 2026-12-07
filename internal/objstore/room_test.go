package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// fixedRoom is a storage limit with left bytes under it (capped), or the
// error its read fails with, recording what each hold took, stored and gave
// back.
type fixedRoom struct {
	left   int64
	capped bool
	err    error

	mu       sync.Mutex
	taken    int64
	stored   []int64
	released int64
	named    int64
}

func (r *fixedRoom) Hold(context.Context) (objstore.Hold, error) {
	switch {
	case r.err != nil:
		return nil, r.err
	case !r.capped:
		return nil, nil
	}
	return &fixedHold{room: r}, nil
}

func (*fixedRoom) Reserved(uint64, int64, time.Time) {}

func (r *fixedRoom) Named(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.named += n
}

// fixedHold takes from its room's left.
type fixedHold struct {
	room *fixedRoom
	n    int64
}

func (h *fixedHold) Take(n int64) bool {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	if left := r.left - r.taken; left <= 0 || n > left {
		return false
	}
	r.taken += n
	h.n += n
	return true
}

func (h *fixedHold) Stored() {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stored = append(r.stored, h.n)
	h.n = 0
}

func (h *fixedHold) Release() {
	r := h.room
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taken -= h.n
	r.released += h.n
	h.n = 0
}

// A PUT PAST THE STORAGE LIMIT IS REFUSED AS A FULL STORE IS, at the limit
// before a byte moves and over it at the byte past what is left, and the
// store holds nothing either way, every byte it took given back; a put that
// fits is stored and counted at its size, and a limit that cannot be read
// refuses the put without calling it full.
//
// Mutation: let a put at the limit through, stream past what is left, keep
// what a refused put took, or read an unread limit as no limit, and a case
// here names it.
func TestAPutPastTheStorageLimitIsRefusedAsAFullStore(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 100)
	for _, tc := range []struct {
		name   string
		room   *fixedRoom
		full   bool
		failed bool
	}{
		{"no limit is set", &fixedRoom{left: -5}, false, false},
		{"it fits with room to spare", &fixedRoom{left: 1000, capped: true}, false, false},
		{"it fits exactly", &fixedRoom{left: 100, capped: true}, false, false},
		{"the company is at its limit", &fixedRoom{left: 0, capped: true}, true, false},
		{"a lowered limit leaves the company past it", &fixedRoom{left: -400, capped: true}, true, false},
		{"the file is over what is left", &fixedRoom{left: 99, capped: true}, true, false},
		{"the limit cannot be read", &fixedRoom{err: errors.New("no answer")}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := memobj.New()
			s := newStore(t, backend)
			room := tc.room
			s.LimitRoom(room)
			// One byte a read, so the cut lands at the byte past what is left.
			o, err := s.Put(t.Context(), iotest.OneByteReader(strings.NewReader(body)), 1<<20, objstore.PutMeta{})
			var full *objstore.Full
			switch {
			case tc.full:
				if !errors.As(err, &full) || !errors.Is(err, objstore.ErrStorageLimit) || full.Remedy == "" {
					t.Fatalf("Put = %v, want a full store naming the storage limit and its remedy", err)
				}
			case tc.failed:
				if !errors.Is(err, objstore.ErrUnanswered) || errors.Is(err, objstore.ErrFull) {
					t.Fatalf("Put = %v, want it unanswered and not full", err)
				}
			case err != nil || o.Size != 100:
				t.Fatalf("Put = (%+v, %v), want it stored", o, err)
			}
			stored := 0
			switch {
			case err == nil && room.capped:
				stored = 1
				if len(room.stored) != 1 || room.stored[0] != 100 || room.taken != 100 {
					t.Errorf("the room was told it stored %v of %d taken, want the 100 bytes stored",
						room.stored, room.taken)
				}
			case err == nil:
				stored = 1
			case len(room.stored) != 0 || room.taken != 0:
				t.Errorf("a refused put kept %d bytes taken and stored %v", room.taken, room.stored)
			case tc.name == "the file is over what is left" && room.released != 99:
				t.Errorf("the refused put gave back %d bytes, want the 99 it took", room.released)
			}
			n := 0
			if err := backend.List(t.Context(), func(objstore.Info) error { n++; return nil }); err != nil {
				t.Fatal(err)
			}
			if n != stored {
				t.Errorf("the backend holds %d objects, want %d", n, stored)
			}
		})
	}
}

// PUTS AT ONCE TAKE THE ROOM AS THEIR BYTES MOVE, so together they never store
// more than is left: eight 1000-byte puts against 1000 bytes store one file.
//
// Mutation: check what is left once before the put, as a put that took no
// room as it went would, and all eight are stored.
func TestPutsAtOnceStoreNoMoreThanIsLeft(t *testing.T) {
	t.Parallel()
	backend := memobj.New()
	s := newStore(t, backend)
	room := &fixedRoom{left: 1000, capped: true}
	s.LimitRoom(room)
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		stored int64
	)
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			o, err := s.Put(t.Context(), iotest.OneByteReader(bytes.NewReader(make([]byte, 1000))), 1<<20,
				objstore.PutMeta{})
			switch {
			case err == nil:
				mu.Lock()
				stored += o.Size
				mu.Unlock()
			case !errors.Is(err, objstore.ErrStorageLimit):
				t.Errorf("a put past the limit = %v, want a full store", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if stored > 1000 || room.taken > 1000 {
		t.Errorf("puts at once stored %d bytes and took %d against 1000 left", stored, room.taken)
	}
	n := 0
	if err := backend.List(t.Context(), func(objstore.Info) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	if int64(n)*1000 != stored {
		t.Errorf("the backend holds %d objects for %d bytes stored", n, stored)
	}
}

// BYTES THAT SKIP THE PUT ARE HELD BEFORE THEY MOVE (an upload intent takes
// its room before it reserves), and the store the limit already counts them
// through holds its puts to nothing more.
//
// Mutation: answer Hold from the store's put alone, or keep the room on the
// unlimited store, and a case here names it.
func TestBytesThatSkipThePutAreHeldToTheStorageLimit(t *testing.T) {
	t.Parallel()
	s := newStore(t, memobj.New())
	held, err := s.Hold(t.Context())
	if err != nil || held.Take(1<<40) != nil {
		t.Fatalf("a hold with no limit = %v, want anything taken", err)
	}
	room := &fixedRoom{left: 10, capped: true}
	s.LimitRoom(room)
	held, err = s.Hold(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Take(10); err != nil {
		t.Errorf("taking what is left = %v, want it held", err)
	}
	if err := held.Take(1); !errors.Is(err, objstore.ErrStorageLimit) || !errors.Is(err, objstore.ErrFull) {
		t.Errorf("taking past what is left = %v, want a full store", err)
	}
	held.Release()
	if room.taken != 0 {
		t.Errorf("a released hold kept %d bytes", room.taken)
	}
	room.left = 0
	if _, err := s.Unlimited().Put(t.Context(), strings.NewReader("held"), 10, objstore.PutMeta{}); err != nil {
		t.Errorf("a put the limit already counts = %v, want it stored", err)
	}
	if _, err := s.Put(t.Context(), strings.NewReader("held"), 10, objstore.PutMeta{}); !errors.Is(err, objstore.ErrStorageLimit) {
		t.Errorf("the limited store's put at the limit = %v, want it refused", err)
	}
	s.Named(7)
	s.Unlimited().Named(5)
	if room.named != 7 {
		t.Errorf("the room was told %d named bytes, want the limited store's 7", room.named)
	}
}

// THE COUNT NAMES EACH OBJECT ONCE, across the tables it reads: a version
// carrying a file names the object its last version did.
func TestTheStoredBytesStatementCountsEachObjectOnce(t *testing.T) {
	t.Parallel()
	query, err := objstore.StoredBytes([]objstore.ReferenceTable{
		{Domain: "d", Table: "a", Key: "object", Hash: "sha256", Size: "size", Owner: []string{"path"},
			Standing: objstore.Required},
		{Domain: "d", Table: "b", Key: "object", Hash: "sha256", Size: "size", Owner: []string{"path"},
			Standing: objstore.Required},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query, " UNION ") || strings.Contains(query, "UNION ALL") ||
		!strings.Contains(query, "IS NOT NULL") {
		t.Errorf("the statement %q does not count each named object once", query)
	}
	if _, err := objstore.StoredBytes(nil); err == nil {
		t.Error("a count over no table was built")
	}
}
