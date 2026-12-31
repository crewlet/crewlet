package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// told is where a store's objects are, as a test says it, each backend under the number it was first said at. late is what it answers of
// an object that landed in one of them, and asked each of those it was asked about, with what it held by then and how many puts were under
// way there. signed is each address that it was told of, with the same number. moved is asked of what none of them has, which nil says was
// moved nowhere, and missed is how often that was.
type told struct {
	kept   objstore.Kept
	called []objstore.Backend
	late   func(at objstore.Backend) error
	asked  []landing
	puts   map[string]int
	signed []address
	moved  func() (bool, error)
	missed int
}

type address struct {
	at    string
	until time.Time
	doing int
}

type landing struct {
	at    objstore.Backend
	held  []string
	doing int
}

func (h *told) Kept() objstore.Kept { return h.kept }

func (h *told) Putting() (objstore.Place, func()) {
	into := h.kept.In
	h.puts[into.Name]++
	return into, func() { h.puts[into.Name]-- }
}

func (h *told) Signed(at string, until time.Time) {
	h.signed = append(h.signed, address{at, until, h.puts[at]})
}

func (h *told) Landed(ctx context.Context, called string) error {
	n, err := strconv.Atoi(called)
	if err != nil {
		return err
	}
	l := landing{at: h.called[n], doing: h.puts[called]}
	if err = l.at.List(ctx, func(info objstore.Info) error { l.held = append(l.held, info.Name); return nil }); err != nil {
		return err
	}
	h.asked = append(h.asked, l)
	if h.late == nil {
		return nil
	}
	return h.late(l.at)
}

func (h *told) Moved(_ context.Context, kept objstore.Kept) (bool, error) {
	h.missed++
	if h.moved == nil || kept.Version != h.kept.Version {
		return kept.Version != h.kept.Version, nil
	}
	return h.moved()
}

func (h *told) say(in objstore.Backend, also ...objstore.Backend) {
	at := func(b objstore.Backend) objstore.Place {
		n := slices.Index(h.called, b)
		if n < 0 {
			n, h.called = len(h.called), append(h.called, b)
		}
		return objstore.Place{Name: strconv.Itoa(n), Backend: b}
	}
	h.kept = objstore.Kept{In: at(in), Version: h.kept.Version + 1}
	for _, b := range also {
		h.kept.Also = append(h.kept.Also, at(b))
	}
}

// keptIn is a store whose objects are in the backend in, and maybe in those of also.
func keptIn(t *testing.T, in objstore.Backend, also ...objstore.Backend) (*objstore.Store, *told) {
	t.Helper()
	h := &told{puts: map[string]int{}}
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

// NOBODY IS TOLD THAT AN OBJECT IS NOWHERE BEFORE IT IS SURE THAT THEY WERE NOT MOVED: a node that lost the others hears of no move, and
// would take each file for lost that is in the new backend alone. Where they were, that one is asked too, and where nobody can say, the
// answer is that nobody can.
//
// Mutation: answer by what the node heard; ask of the same backends once more; take what nobody can say for no.
func TestWhatIsNowhereIsAskedForWhereItWasMoved(t *testing.T) {
	t.Parallel()
	old, next, body := memobj.New(), memobj.New(), []byte("what somebody put after the move")
	o := put(t, newStore(t, next), body)
	s, h := keptIn(t, old)
	if _, err := s.Stat(t.Context(), o.Key); !errors.Is(err, objstore.ErrNotFound) || h.missed != 1 {
		t.Errorf("where they were not moved: %v after asking %d times", err, h.missed)
	}
	h.moved = func() (bool, error) { return false, errUnreachable }
	if _, err := s.Stat(t.Context(), o.Key); !errors.Is(err, errUnreachable) || errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("where nobody can say: %v", err)
	}
	h.moved = func() (bool, error) { h.say(next, old); return true, nil }
	if got, err := readAll(t, s, o); err != nil || !bytes.Equal(got, body) {
		t.Errorf("where they were moved: %q, %v", got, err)
	}
	h.missed = 0
	if _, err := s.Stat(t.Context(), o.Key); err != nil || h.missed != 0 {
		t.Errorf("one that is there: %v after asking %d times whether they were moved", err, h.missed)
	}
}

// lagging is a backend that answers what it is asked of an object that much later, or not at all where nobody waits for it by then.
type lagging struct {
	objstore.Backend
	by      time.Duration
	insists bool // it answers whoever waits
	given   atomic.Int32
	ended   atomic.Int32 // the questions that nobody waited for any more
	closed  atomic.Int32 // the bodies that it gave
}

func (b *lagging) lags(ctx context.Context) error {
	if b.insists {
		ctx = context.WithoutCancel(ctx)
	}
	select {
	case <-time.After(b.by): //fixedwait:simulated a backend that takes that long to answer
		return nil
	case <-ctx.Done():
		b.ended.Add(1)
		return ctx.Err()
	}
}

func (b *lagging) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if err := b.lags(ctx); err != nil {
		return nil, err
	}
	body, err := b.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, err
	}
	b.given.Add(1)
	return lent{body, &b.closed}, nil
}

func (b *lagging) Stat(ctx context.Context, name string) (objstore.Info, error) {
	if err := b.lags(ctx); err != nil {
		return objstore.Info{}, err
	}
	return b.Backend.Stat(ctx, name)
}

// lent is a body that counts once it is closed.
type lent struct {
	io.ReadCloser
	closed *atomic.Int32
}

func (b lent) Close() error { b.closed.Add(1); return b.ReadCloser.Close() }

// A BACKEND THAT DOESN'T ANSWER HOLDS UP NO OTHER. The next one is asked beside it two seconds later, whichever way an object is read, and once
// that one answers the first is asked no longer. The object is read for as long as its reader takes.
//
// Mutations: ask the next one once the first gave up; leave the first asked; end the read with the question.
func TestASilentBackendHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old, next := &watching{Backend: memobj.New()}, &lagging{Backend: memobj.New(), by: time.Hour}
		body := []byte("what somebody put before the move")
		o := put(t, newStore(t, old.Backend), body)
		s, _ := keptIn(t, next, old)
		for way, read := range map[string]func() error{
			"Open": func() error {
				ended := next.ended.Load()
				r, err := s.Open(t.Context(), o)
				if err != nil {
					return err
				}
				synctest.Wait()
				if err = old.asked().Err(); err != nil || next.ended.Load() != ended+1 {
					t.Errorf("before anybody read the object, its read: %v, and %d of one question to the silent one ended", err, next.ended.Load()-ended)
				}
				got, err := io.ReadAll(r)
				if !bytes.Equal(got, body) {
					t.Errorf("read %q, want %q", got, body)
				}
				return errors.Join(err, r.Close())
			},
			"ReadAt": func() error { _, err := s.ReadAt(t.Context(), o, 0, o.Size); return err },
			"Stat":   func() error { _, err := s.Stat(t.Context(), o.Key); return err },
			"Landed": func() error { return s.Landed(t.Context(), o) },
		} {
			began, ended := time.Now(), next.ended.Load()
			err := read()
			took := time.Since(began)
			if synctest.Wait(); err != nil || took != 2*time.Second || next.ended.Load() != ended+1 {
				t.Errorf("%s: %v after %s, with %d of one question to the silent one ended", way, err, took, next.ended.Load()-ended)
			}
		}
	})
}

// WHAT A SLOW BACKEND HAS IS FOUND ALL THE SAME, once it answers, and nobody is told that an object is nowhere before that. One that answers in time
// is asked alone, and where it has none nobody waits for the next to be asked.
//
// Mutations: go by the first that answers, whatever it says; ask both at once; wait two seconds after an answer too.
func TestWhatASlowBackendHasIsFound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old, next := &counting{Backend: memobj.New()}, &lagging{Backend: memobj.New(), by: 5 * time.Second}
		body := []byte("what somebody put after the move")
		o := put(t, newStore(t, next.Backend), body)
		s, _ := keptIn(t, next, old)
		took := func(by time.Duration, what string, ask func() error, want error) {
			t.Helper()
			began := time.Now()
			if err := ask(); !errors.Is(err, want) || time.Since(began) != by {
				t.Errorf("%s: %v after %s, want %v after %s", what, err, time.Since(began), want, by)
			}
		}
		read := func() error {
			got, err := s.ReadAt(t.Context(), o, 0, o.Size)
			if err == nil && !bytes.Equal(got, body) {
				t.Errorf("read %q, want %q", got, body)
			}
			return err
		}
		none := func(within time.Duration) func() error {
			return func() error {
				ctx, done := context.WithTimeout(t.Context(), within)
				defer done()
				_, err := s.Stat(ctx, s.Mint())
				return err
			}
		}
		took(5*time.Second, "one that it has", read, nil)
		took(5*time.Second, "one that neither has", none(time.Minute), objstore.ErrNotFound)
		took(4*time.Second, "one of which it can't be asked long enough", none(4*time.Second), context.DeadlineExceeded)
		next.by = time.Second
		asked := old.gets.Load()
		took(time.Second, "one that it has, in time", read, nil)
		if n := old.gets.Load() - asked; n != 0 {
			t.Errorf("the other was asked %d times for what the first gave in time", n)
		}
		next.by = 0
		other := put(t, newStore(t, old.Backend), body)
		took(0, "one that it says at once that it hasn't", func() error { _, err := s.Stat(t.Context(), other.Key); return err }, nil)
	})
}

// A BODY THAT COMES TOO LATE IS CLOSED, for it may hold a connection that nobody would give back.
//
// Mutation: leave it.
func TestABodyThatComesTooLateIsClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old, next := memobj.New(), &lagging{Backend: memobj.New(), by: 3 * time.Second, insists: true}
		o := put(t, newStore(t, old), []byte("in both"))
		if err := next.Backend.Put(t.Context(), o.Key.Name(), strings.NewReader("in both"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		s, _ := keptIn(t, next, old)
		if got, err := readAll(t, s, o); err != nil || string(got) != "in both" || next.given.Load() != 0 {
			t.Fatalf("read %q, %v, with %d given by the late one", got, err, next.given.Load())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if given, closed := next.given.Load(), next.closed.Load(); given != 1 || closed != 1 {
			t.Errorf("%d bodies came too late, and %d were closed", given, closed)
		}
	})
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
// It counts as under way until that is answered.
//
// Mutation: ask nobody; ask before the object is stored; ask of where new objects go by then; have it end before it asked, or never.
func TestAPutAsksWhetherItsObjectIsFound(t *testing.T) {
	t.Parallel()
	old, next := memobj.New(), memobj.New()
	s, h := keptIn(t, old, next)
	o, err := s.Put(t.Context(), &turning{strings.NewReader("a file that takes long"), func() { h.say(next, old) }}, 100, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.asked) != 1 || h.asked[0].at != objstore.Backend(old) || !slices.Equal(h.asked[0].held, []string{o.Key.Name()}) ||
		h.asked[0].doing != 1 {
		t.Errorf("asked %+v, want once, of the old one, which has it, with this put under way there", h.asked)
	}
	for at, doing := range h.puts {
		if doing != 0 {
			t.Errorf("%d puts are under way into %s once it is over", doing, at)
		}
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

// A STORE IS FULL FOR WHOEVER PUTS AN OBJECT ONLY WHILE THEY GO THERE. Of one that they have left since, or of which nobody can say, it is to be put again,
// as of one that took it: nobody has room to make there. One that is refused for anything else is put again anyway.
//
// Mutations: ask nobody of one that is refused for want of room; tell a full store as one that didn't answer; ask of each that is refused.
func TestAStoreThatObjectsHaveLeftIsNotSaidToBeFull(t *testing.T) {
	t.Parallel()
	full := fmt.Errorf("natsobj: put files/x: %w", objstore.ErrFull)
	for name, tc := range map[string]struct {
		refused, late error
		is, isNot     error
		asked         int
	}{
		"they go there":            {refused: full, is: objstore.ErrFull, isNot: objstore.ErrUnanswered, asked: 1},
		"they have left it":        {refused: full, late: errUnreachable, is: objstore.ErrUnanswered, isNot: objstore.ErrFull, asked: 1},
		"it is refused as it hung": {refused: errUnreachable, is: objstore.ErrUnanswered, isNot: objstore.ErrFull},
	} {
		s, h := keptIn(t, &refusing{memobj.New(), tc.refused, nil})
		h.late = func(objstore.Backend) error { return tc.late }
		_, err := s.Put(t.Context(), strings.NewReader("twelve bytes"), 100, objstore.PutMeta{})
		if !errors.Is(err, tc.is) || errors.Is(err, tc.isNot) || len(h.asked) != tc.asked {
			t.Errorf("%s: answered %v after asking %d times, want %v and not %v, after %d", name, err, len(h.asked), tc.is, tc.isNot, tc.asked)
		}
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

// A CLIENT PUTS WHERE NEW OBJECTS GO, so a signed address is that backend's alone, and there is none where it offers none. Whoever moves
// the objects may wait for what comes in that way: it is told of each address, and until when that is good, before the signing is done.
//
// Mutations: have the first that offers one sign it; tell nobody of it, or of one that wasn't signed.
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
	bucket.fails = errUnreachable
	if _, err := s.PresignPut(t.Context(), s.Mint(), validRequest()); !errors.Is(err, errUnreachable) || len(h.signed) != 0 {
		t.Errorf("one that it can't sign: %v, told of %v", err, h.signed)
	}
	bucket.fails = nil
	signed, err := s.PresignPut(t.Context(), s.Mint(), validRequest())
	if err != nil || len(bucket.asked) != 2 {
		t.Errorf("answered %v after %d were signed", err, len(bucket.asked))
	}
	if want := []address{{h.kept.In.Name, signed.Expires, 1}}; !slices.Equal(h.signed, want) || h.puts[h.kept.In.Name] != 0 {
		t.Errorf("told of %v, want %v, and %d are under way still", h.signed, want, h.puts[h.kept.In.Name])
	}
}

// WHETHER A BACKEND OFFERS ONE CAN'T BE SAID WHILE THIS NODE DOESN'T REACH IT, so that whoever asks for an address is to try again, where one that signs
// none is a reason to send the bytes through the engine. Health says so in words of the engine's own, for anybody reads that: why it is out of
// reach may name the bucket and quote its provider.
//
// Mutations: take it for one that offers none; have it sign; say why in health.
func TestADirectUploadWaitsForABackendOutOfReach(t *testing.T) {
	t.Parallel()
	bucket := &signer{Backend: memobj.New(), available: true}
	s, h := keptIn(t, bucket)
	h.kept.In.Shut = fmt.Errorf("bucket acme-files: %w", errUnreachable)
	if offered, why := s.DirectUpload(); offered || strings.Contains(why, "acme-files") || !strings.Contains(why, "does not reach") {
		t.Errorf("offered %v, %q", offered, why)
	}
	_, err := s.PresignPut(t.Context(), s.Mint(), validRequest())
	if !errors.Is(err, objstore.ErrUnanswered) || !errors.Is(err, errUnreachable) || errors.Is(err, objstore.ErrDirectUnavailable) || len(bucket.asked) != 0 {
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
