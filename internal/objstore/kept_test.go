package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// told is where a store's objects are, as a test says it. late is what it answers of an object that landed in one of them,
// and asked each of those it was asked about, with what it held by then.
type told struct {
	kept  objstore.Kept
	late  func(at objstore.Backend) error
	asked []landing
}

type landing struct {
	at   objstore.Backend
	held []string
}

func (h *told) Kept() objstore.Kept { return h.kept }

func (h *told) Landed(ctx context.Context, at objstore.Backend) error {
	l := landing{at: at}
	if err := at.List(ctx, func(info objstore.Info) error { l.held = append(l.held, info.Name); return nil }); err != nil {
		return err
	}
	h.asked = append(h.asked, l)
	if h.late == nil {
		return nil
	}
	return h.late(at)
}

func (h *told) say(in objstore.Backend, also ...objstore.Backend) {
	h.kept = objstore.Kept{In: in, Also: also}
}

// keptIn is a store whose objects are in the backend in, and maybe in those of also.
func keptIn(t *testing.T, in objstore.Backend, also ...objstore.Backend) (*objstore.Store, *told) {
	t.Helper()
	h := &told{}
	h.say(in, also...)
	s, err := objstore.NewStoreKept(h, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}

// AN OBJECT IS READ FROM WHEREVER IT IS while the company's are moved, whichever way it is read, and the backend that new ones go into
// is asked first. One that can't answer keeps nobody from what another has; but it may have what none of the others has, so nobody is
// told then that there is none, for which a reader would take a file to be lost.
//
// Mutation: ask the one that new objects go into alone, for any of the four; ask it last; stop at one that can't answer; answer what
// the last one said.
func TestAnObjectIsReadFromWhereverItIs(t *testing.T) {
	t.Parallel()
	old, next := &counting{Backend: memobj.New()}, memobj.New()
	body := []byte("what somebody put before the move")
	o := put(t, newStore(t, old), body)
	s, h := keptIn(t, next, old)
	reads := map[string]func(o objstore.Object) ([]byte, error){
		"Open": func(o objstore.Object) ([]byte, error) { return readAll(t, s, o) },
		"OpenServed": func(o objstore.Object) ([]byte, error) {
			r, err := s.OpenServed(t.Context(), o)
			if err != nil {
				return nil, err
			}
			defer func() { _ = r.Close() }()
			return io.ReadAll(r)
		},
		"ReadAt": func(o objstore.Object) ([]byte, error) { return s.ReadAt(t.Context(), o, 0, o.Size) },
		"Stat": func(o objstore.Object) ([]byte, error) {
			if info, err := s.Stat(t.Context(), o.Key); err != nil || info.Size != o.Size {
				return nil, fmt.Errorf("%+v: %w", info, err)
			}
			return body, nil
		},
	}
	has := func(when string) {
		t.Helper()
		for way, read := range reads {
			if got, err := read(o); err != nil || !bytes.Equal(got, body) {
				t.Errorf("%s %s: %q, %v", way, when, got, err)
			}
		}
	}
	none := objstore.Object{Key: objstore.KeyAt(time.Now()), Hash: o.Hash, Size: o.Size}
	fails := func(when string, want, not error) {
		t.Helper()
		for way, read := range reads {
			if _, err := read(none); !errors.Is(err, want) || errors.Is(err, not) {
				t.Errorf("%s %s: %v, want %v", way, when, err, want)
			}
		}
	}
	has("of an object that only the old one has")
	fails("of one that neither has", objstore.ErrNotFound, errUnreachable)
	if err := next.Put(t.Context(), o.Key.Name(), bytes.NewReader(body), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	asked := old.gets.Load()
	has("of an object that both have")
	if n := old.gets.Load() - asked; n != 0 {
		t.Errorf("the old one was asked for %d objects that the new one has", n)
	}
	h.say(unreachable{next}, old)
	has("of an object that the old one has while the new one can't answer")
	fails("of one that the old one doesn't have while the new one can't answer", errUnreachable, objstore.ErrNotFound)
	h.say(next, unreachable{old})
	fails("of one that the new one doesn't have while the old one can't answer", errUnreachable, objstore.ErrNotFound)
}

var errUnreachable = errors.New("the bucket can't be reached")

// unreachable is a backend that answers nothing.
type unreachable struct{ objstore.Backend }

func (unreachable) Get(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, errUnreachable
}

func (unreachable) Stat(context.Context, string) (objstore.Info, error) {
	return objstore.Info{}, errUnreachable
}

func (unreachable) List(context.Context, func(objstore.Info) error) error { return errUnreachable }

func (unreachable) Delete(context.Context, string) error { return errUnreachable }

// turning is a body whose last byte is read once turn has run.
type turning struct {
	r    io.Reader
	turn func()
}

func (b *turning) Read(p []byte) (int, error) {
	n, err := b.r.Read(p[:min(len(p), 8)])
	if err == io.EOF {
		b.turn()
	}
	return n, err
}

// A PUT IS STORED ONCE ITS OBJECT IS SURE TO BE FOUND WHERE IT LANDED: it goes where new objects went as it began, and whoever moves
// the company's may have turned to another backend since. So it asks once the object is there, of the one that it is in, whatever its
// node has heard by then: asked before, the last look into that one could come between.
//
// Mutation: ask nobody; ask before the object is stored; ask of where new objects go by then.
func TestAPutAsksWhetherItsObjectIsFound(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	s, h := keptIn(t, old, next)
	o, err := s.Put(t.Context(), &turning{strings.NewReader("a file that takes long"), func() { h.say(next, old) }}, 100, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.asked) != 1 || h.asked[0].at != objstore.Backend(old) || !slices.Equal(h.asked[0].held, []string{o.Key.Name()}) {
		t.Errorf("asked %+v, want once, of the old one, which has it", h.asked)
	}
}

// ONE THAT NOBODY LOOKS FOR ANY MORE WAS NOT STORED, and neither was one of which nobody can say: a row would name what is lost once its
// backend is left. Whoever put it is told to do so again, as of any put that the store didn't take, and the company's storage limit gets
// back what it took.
//
// Mutation: answer it as stored; count it as stored; tell it as a full store.
func TestAPutThatIsNotFoundIsRefused(t *testing.T) {
	t.Parallel()
	s, h := keptIn(t, memobj.New())
	room := &fixedRoom{left: 100, capped: true}
	s.LimitRoom(room)
	h.late = func(objstore.Backend) error { return errUnreachable }
	o, err := s.Put(t.Context(), strings.NewReader("twelve bytes"), 100, objstore.PutMeta{})
	if !errors.Is(err, objstore.ErrUnanswered) || !errors.Is(err, errUnreachable) || errors.Is(err, objstore.ErrFull) {
		t.Errorf("answered %+v, %v, want one that the store didn't answer", o, err)
	}
	if len(room.stored) != 0 || room.taken != 0 {
		t.Errorf("the limit counts %v stored and %d taken, want nothing", room.stored, room.taken)
	}
}

// WHAT A CLIENT PUT ITSELF IS ASKED OF AS WELL, of the backend that has it: the address it was given names the one that new objects went
// into then, where nobody may look any more. One that nobody has, or of which nobody can say, isn't found.
//
// Mutation: ask of where new objects go; take it to be in the only one that is left; answer for one that nobody has.
func TestAClientsOwnUploadIsAskedOfWhereItIs(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	o := put(t, newStore(t, old), []byte("what a browser sent"))
	s, h := keptIn(t, next, old)
	if err := s.Landed(t.Context(), o); err != nil || len(h.asked) != 1 || h.asked[0].at != objstore.Backend(old) {
		t.Errorf("one in the old one: %v after asking %+v", err, h.asked)
	}
	h.say(old)
	if err := s.Landed(t.Context(), o); err != nil || len(h.asked) != 2 || h.asked[1].at != objstore.Backend(old) {
		t.Errorf("one while nobody moves them: %v after asking %+v", err, h.asked)
	}
	h.say(next)
	if err := s.Landed(t.Context(), o); !errors.Is(err, objstore.ErrNotFound) || len(h.asked) != 2 {
		t.Errorf("one that was put where they were before: %v after asking %+v", err, h.asked)
	}
	h.say(old)
	h.late = func(objstore.Backend) error { return errUnreachable }
	if err := s.Landed(t.Context(), o); !errors.Is(err, objstore.ErrUnanswered) {
		t.Errorf("one of which nobody can say: %v", err)
	}
	h.say(next, memobj.New())
	if err := s.Landed(t.Context(), o); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("one that nobody has: %v", err)
	}
}

// AN OBJECT THAT IS DELETED IS NOWHERE, whichever backend a later read would ask; and where one of them can't be reached, that is said,
// and it is gone from the others.
//
// Mutation: delete it from the one that new objects go into; stop at the first that fails.
func TestADeletedObjectIsNowhere(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	s, h := keptIn(t, next, old)
	for _, b := range []objstore.Backend{next, old} {
		o := put(t, newStore(t, b), []byte("somewhere"))
		if err := s.Delete(t.Context(), o.Key); err != nil {
			t.Fatal(err)
		}
	}
	if held := slices.Concat(names(t, old), names(t, next)); len(held) != 0 {
		t.Errorf("%v are still held", held)
	}
	o := put(t, newStore(t, old), []byte("somewhere"))
	h.say(unreachable{next}, old)
	if err := s.Delete(t.Context(), o.Key); !errors.Is(err, errUnreachable) {
		t.Errorf("a deletion that one didn't answer: %v", err)
	}
	if held := names(t, old); len(held) != 0 {
		t.Errorf("%v are still held by the one that did", held)
	}
}

// WHAT ONLY ONE BACKEND CAN DO IS ASKED OF NO TWO: objects in several are listed in no one order, and a batch deletion is one
// request to one. Whoever asks for either has a way without it, and takes it until the move is over.
//
// Mutation: answer for the one that new objects go into.
func TestObjectsInSeveralAreListedAndDeletedByName(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	s, h := keptIn(t, next, old)
	through := objstore.KeyAt(time.Now())
	list := func() error {
		return s.ListKeys(t.Context(), objstore.Key{}, through, func(objstore.Key, objstore.Info) error { return nil })
	}
	remove := func() error { _, err := s.DeleteKeys(t.Context(), []objstore.Key{through}); return err }
	if s.Ranged() || s.BatchDeletes() || !errors.Is(list(), objstore.ErrUnordered) || !errors.Is(remove(), objstore.ErrNoBatch) {
		t.Errorf("in two: ranged %v, %v; batches %v, %v", s.Ranged(), list(), s.BatchDeletes(), remove())
	}
	h.say(next)
	if !s.Ranged() || !s.BatchDeletes() || list() != nil || remove() != nil {
		t.Errorf("in one: ranged %v, %v; batches %v, %v", s.Ranged(), list(), s.BatchDeletes(), remove())
	}
}

// A CLIENT PUTS WHERE NEW OBJECTS GO, so a signed address is that backend's alone, and there is none where it offers none.
//
// Mutation: have the first that offers one sign it.
func TestADirectUploadGoesWhereNewObjectsGo(t *testing.T) {
	t.Parallel()
	bucket := &signer{Backend: memobj.New(), available: true}
	s, h := keptIn(t, memobj.New(), bucket)
	if offered, why := s.DirectUpload(); offered || why == "" {
		t.Errorf("offered %v, %q while new objects go to a backend that signs nothing", offered, why)
	}
	if _, err := s.PresignPut(t.Context(), s.Mint(), validRequest()); !errors.Is(err, objstore.ErrDirectUnavailable) || len(bucket.asked) != 0 {
		t.Errorf("answered %v, and the one being left was asked for %v", err, bucket.asked)
	}
	h.say(bucket, memobj.New())
	if offered, _ := s.DirectUpload(); !offered {
		t.Error("offered none while new objects go to a backend that signs them")
	}
	if _, err := s.PresignPut(t.Context(), s.Mint(), validRequest()); err != nil || len(bucket.asked) != 1 {
		t.Errorf("answered %v after %d were signed", err, len(bucket.asked))
	}
}

// reserving is a backend that holds a reservation.
type reserving struct {
	*memobj.Backend
	usage objstore.Usage
}

func (b reserving) Usage(context.Context) (objstore.Usage, error) { return b.usage, nil }

// A RESERVATION IS WATCHED AS LONG AS ANY OBJECT MAY BE UNDER IT, not only while new ones go there.
//
// Mutation: ask the one that new objects go into.
func TestAReservationIsWatchedUntilItIsLeft(t *testing.T) {
	t.Parallel()
	broker := reserving{memobj.New(), objstore.Usage{Bytes: 9, MaxBytes: 10}}
	s, h := keptIn(t, memobj.New(), broker)
	if got, held, err := s.Usage(t.Context()); err != nil || !held || got != broker.usage {
		t.Errorf("while it is being left: %+v, %v, %v", got, held, err)
	}
	h.say(memobj.New())
	if _, held, err := s.Usage(t.Context()); err != nil || held {
		t.Errorf("once it was left: held %v, %v", held, err)
	}
}

// A LISTING SHOWS WHAT EVERY BACKEND HOLDS, first the one that is read first, and goes on past one that couldn't date everything: it says
// so at its end. One that fails ends it, for what it holds is unknown.
//
// Mutation: list the one that new objects go into; stop at an undated one; pass over one that fails.
func TestAListingShowsWhatEveryBackendHolds(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	inOld, inNext := put(t, newStore(t, old), []byte("before")), put(t, newStore(t, next), []byte("after"))
	list := func(s *objstore.Store) (held []string, err error) {
		err = s.List(t.Context(), func(info objstore.Info) error { held = append(held, info.Name); return nil })
		return held, err
	}
	want := []string{inNext.Key.Name(), inOld.Key.Name()}
	s, h := keptIn(t, next, old)
	if got, err := list(s); err != nil || !slices.Equal(got, want) {
		t.Errorf("listed %v, %v, want %v", got, err, want)
	}
	h.say(undated{next}, old)
	if got, err := list(s); !errors.Is(err, objstore.ErrUndated) || !slices.Equal(got, want) {
		t.Errorf("past one that couldn't date everything: %v, %v, want %v and that said", got, err, want)
	}
	h.say(unreachable{next}, old)
	if got, err := list(s); !errors.Is(err, errUnreachable) || len(got) != 0 {
		t.Errorf("past one that failed: %v, %v", got, err)
	}
}

// undated is a backend that couldn't date everything it holds.
type undated struct{ objstore.Backend }

func (b undated) List(ctx context.Context, visit func(objstore.Info) error) error {
	if err := b.Backend.List(ctx, visit); err != nil {
		return err
	}
	return fmt.Errorf("one more: %w", objstore.ErrUndated)
}
