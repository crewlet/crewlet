package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// fixedRoom is a storage limit with left bytes under it (capped), or the
// error its read fails with, recording what each put took.
type fixedRoom struct {
	left   int64
	capped bool
	err    error
	took   []int64
}

func (r *fixedRoom) Left(context.Context) (int64, bool, error) { return r.left, r.capped, r.err }
func (r *fixedRoom) Took(n int64)                              { r.took = append(r.took, n) }

// A PUT PAST THE STORAGE LIMIT IS REFUSED AS A FULL STORE IS, at the limit
// before a byte moves and over it at the byte past what is left, and the
// store holds nothing either way; a put that fits is stored and counted, and
// a limit that cannot be read refuses the put without calling it full.
//
// Mutation: let a put at the limit through, stream past what is left, or
// read an unread limit as no limit, and a case here names it.
func TestAPutPastTheStorageLimitIsRefusedAsAFullStore(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 100)
	for _, tc := range []struct {
		name   string
		room   fixedRoom
		full   bool
		failed bool
	}{
		{"no limit is set", fixedRoom{left: -5}, false, false},
		{"it fits with room to spare", fixedRoom{left: 1000, capped: true}, false, false},
		{"it fits exactly", fixedRoom{left: 100, capped: true}, false, false},
		{"the company is at its limit", fixedRoom{left: 0, capped: true}, true, false},
		{"a lowered limit leaves the company past it", fixedRoom{left: -400, capped: true}, true, false},
		{"the file is over what is left", fixedRoom{left: 99, capped: true}, true, false},
		{"the limit cannot be read", fixedRoom{err: errors.New("no answer")}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backend := memobj.New()
			s := newStore(t, backend)
			room := tc.room
			s.LimitRoom(&room)
			o, err := s.Put(t.Context(), bytes.NewReader([]byte(body)), 1<<20, objstore.PutMeta{})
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
			if err == nil {
				stored = 1
				if len(room.took) != 1 || room.took[0] != 100 {
					t.Errorf("the room was told %v, want the 100 bytes stored", room.took)
				}
			} else if len(room.took) != 0 {
				t.Errorf("a refused put told the room it took %v", room.took)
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

// A PRESIGNED PUT IS ASKED ABOUT BEFORE ITS ADDRESS IS HANDED OUT, since its
// bytes never pass through the store's own put.
//
// Mutation: answer Fits from the store's put alone, and the direct upload
// past the limit is let through.
func TestBytesThatSkipThePutAreHeldToTheStorageLimit(t *testing.T) {
	t.Parallel()
	s := newStore(t, memobj.New())
	if err := s.Fits(t.Context(), 1<<40); err != nil {
		t.Fatalf("Fits with no limit = %v", err)
	}
	s.LimitRoom(&fixedRoom{left: 10, capped: true})
	if err := s.Fits(t.Context(), 10); err != nil {
		t.Errorf("Fits at what is left = %v, want it to fit", err)
	}
	if err := s.Fits(t.Context(), 11); !errors.Is(err, objstore.ErrStorageLimit) || !errors.Is(err, objstore.ErrFull) {
		t.Errorf("Fits past what is left = %v, want a full store", err)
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
