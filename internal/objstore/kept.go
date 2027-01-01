package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// Place is one backend that a store's objects are in. Name says which one it is, and stays the same whatever changes in
// how it is reached: what was put through one client of it is found through the next.
type Place struct {
	Name    string
	Backend Backend

	// Shut is why this node doesn't reach it, which Backend answers whatever it is asked then, and nil while the node does.
	Shut error
}

// Kept is where a store's objects are: In, which every new one goes into, and Also, each other backend that may still
// hold some, which none does while nobody moves them. Word is which word of whoever says so this is: another number for
// each that comes to say something else ([Keeping.Moved]).
type Kept struct {
	In   Place
	Also []Place
	Word uint64
}

// each is every one that may hold an object, in the order they are asked.
//
// THE ONE THAT NEW OBJECTS GO INTO COMES FIRST, since whoever moves them copies them into that one and takes none away:
// an object that isn't there yet as it is asked is still in another when that one's turn comes.
func (k Kept) each() []Place { return append([]Place{k.In}, k.Also...) }

// Keeping says where a store's objects are. Whoever runs the company may have them moved while its nodes work, and each
// node hears of every step of that at its own time.
type Keeping interface {
	// Kept is where they are as this node last heard.
	Kept() Kept

	// Putting is where the object goes that is put now, and done is called once that put has ended, whatever came of it.
	// Whoever moves the objects can wait for those under way into the backend that they leave.
	Putting() (into Place, done func())

	// Signed is told that a client was given an address, at which it may put an object into the place called at by
	// itself until then. Nobody sees that put under way.
	Signed(at string, until time.Time)

	// Landed is asked of an object that is in the place called at, before anything names it: nil where it is found as
	// long as it is named, and an error where nobody can say so or whoever moves the objects no longer looks there.
	//
	// THE NODE'S OWN WORD WON'T DO: a put goes where new objects went as it began, hours before for a large one, and
	// whoever moves them waits for no node that it doesn't know to run. So it says for good, in the fleet's record, that
	// it looks into a backend once more, and only then lists it: either that listing holds the object, or whoever asks
	// here reads that it is too late.
	//
	// It is asked of one that the place refused for want of room as well, before anybody is told to make some.
	Landed(ctx context.Context, at string) error

	// Moved is asked once none of kept has an object, before anybody is told so: true where the objects may be elsewhere
	// by now, and Kept says where, and false where they are not. An error is UNKNOWN: a node that lost the others may
	// have missed that they were moved, and would take each of them to be lost.
	Moved(ctx context.Context, kept Kept) (bool, error)
}

// always is the one backend whose objects nobody moves.
type always struct{ Backend }

func (a always) Kept() Kept { return Kept{In: Place{Backend: a.Backend}} }

func (a always) Putting() (Place, func()) { return Place{Backend: a.Backend}, func() {} }

func (always) Signed(string, time.Time) {}

func (always) Landed(context.Context, string) error { return nil }

func (always) Moved(context.Context, Kept) (bool, error) { return false, nil }

// alone is the one place that the objects are in, and false while they are in several.
func (s *Store) alone() (Place, bool) {
	kept := s.keeping.Kept()
	return kept.In, len(kept.Also) == 0
}

// askNext is how long one place is waited for before the next is asked beside it ([anyOf]).
//
// TWO SECONDS, after which Amazon advises to send a small request to S3 once more, whose answers mostly take some tens of
// milliseconds. It is what a reader waits for an object while the first place doesn't answer; and one that is only slow is
// asked no second time.
const askNext = 2 * time.Second

// wherever is what ask answers of a place that has the object. It answers that there is none only where every one said so
// that may have it, and those are still all there are: one that couldn't answer may have it. What it answers is good until
// ctx ends, and drop is handed each answer that comes too late.
func wherever[T any](ctx context.Context, s *Store, ask func(context.Context, Place) (T, error), drop func(T)) (T, error) {
	for {
		kept := s.keeping.Kept()
		is, err := anyOf(ctx, kept.each(), ask, drop)
		if !errors.Is(err, ErrNotFound) {
			return is, err
		}
		again, unknown := s.keeping.Moved(ctx, kept)
		switch {
		case unknown != nil:
			return is, fmt.Errorf("whether it was moved elsewhere: %w", unknown)
		case !again:
			return is, err
		}
	}
}

// anyOf is the first of the places' answers, each asked in its turn: once the one before said that it can't help, or beside
// that one where it takes longer than [askNext], so that ONE THAT DOESN'T ANSWER HOLDS UP NO OTHER. Where none has the
// object, it is why the first of those that couldn't say so couldn't, or that there is none.
func anyOf[T any](ctx context.Context, places []Place, ask func(context.Context, Place) (T, error), drop func(T)) (T, error) {
	if len(places) == 1 {
		return ask(ctx, places[0])
	}
	type answer struct {
		at  int
		is  T
		err error
	}
	answers, over := make(chan answer), make(chan struct{})
	defer close(over)
	var stops []context.CancelFunc // of those that were asked
	later := time.NewTimer(askNext)
	defer later.Stop()
	askOne := func() {
		at := len(stops)
		asking, stop := context.WithCancel(ctx)
		stops = append(stops, stop)
		later.Reset(askNext)
		go func() {
			is, err := ask(asking, places[at])
			select {
			case answers <- answer{at, is, err}:
			case <-over:
				if err == nil {
					drop(is)
				}
			}
		}()
	}
	askOne()
	failed := make([]error, len(places))
	for heard := 0; heard < len(places); {
		select {
		case <-later.C:
			if len(stops) < len(places) {
				askOne()
			}
		case a := <-answers:
			if a.err == nil {
				for at, stop := range stops {
					if at != a.at {
						stop()
					}
				}
				return a.is, nil
			}
			stops[a.at]()
			failed[a.at] = a.err
			if heard++; len(stops) < len(places) {
				askOne()
			}
		}
	}
	unsure := func(err error) bool { return !errors.Is(err, ErrNotFound) }
	var none T
	return none, failed[max(0, slices.IndexFunc(failed, unsure))]
}

// reads is the read that of answers of a backend, made of whichever has the object.
func (s *Store) reads(of func(Backend) getter) getter {
	return func(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
		return wherever(ctx, s, func(ctx context.Context, p Place) (io.ReadCloser, error) {
			return of(p.Backend)(ctx, name, off, n)
		}, func(late io.ReadCloser) { _ = late.Close() })
	}
}

// sight is an object where somebody looked for it.
type sight struct {
	at   Place
	info Info
}

// looks looks for the object called name wherever it may be.
func (s *Store) looks(ctx context.Context, name string) (sight, error) {
	ctx, done := context.WithCancel(ctx)
	defer done()
	return wherever(ctx, s, func(ctx context.Context, p Place) (sight, error) {
		info, err := p.Backend.Stat(ctx, name)
		return sight{p, info}, err
	}, func(sight) {})
}

// Landed is asked of o, which a client put itself where [Store.PresignPut] signed it an address, before anything names
// it: nil where it is found as long as it is named, as [Store.Put] asks of its own.
//
// IT LOOKS EVERY TIME, also where all objects are in one place: the client may have put this one where they were as its
// address was signed, once they had all been moved from there.
func (s *Store) Landed(ctx context.Context, o Object) error {
	found, err := s.looks(ctx, o.Key.Name())
	if err != nil {
		return fmt.Errorf("objstore: find %s where a client put it: %w", o.Key, err)
	}
	if err = s.keeping.Landed(ctx, found.at.Name); err != nil {
		return untaken(ctx, err)
	}
	return nil
}

// List hands visit what is held, from one place after the other: an object that several hold comes again from each,
// first from the one that is read first. [ErrUndated] is answered once every one was listed.
func (s *Store) List(ctx context.Context, visit func(Info) error) error {
	var undated error
	for _, p := range s.keeping.Kept().each() {
		switch err := p.Backend.List(ctx, visit); {
		case errors.Is(err, ErrUndated):
			undated = err
		case err != nil:
			return err
		}
	}
	return undated
}
