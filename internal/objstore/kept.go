package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Place is one backend that a store's objects are in. Name says which one it is, and stays the same whatever changes in
// how it is reached: what was put through one client of it is found through the next.
type Place struct {
	Name    string
	Backend Backend
}

// Kept is where a store's objects are: In, which every new one goes into, and Also, each other backend that may still
// hold some, which none does while nobody moves them. Version is that of the word that says so ([Keeping.Moved]).
type Kept struct {
	In      Place
	Also    []Place
	Version uint64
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

// wherever asks each place that may hold an object until one has it, and answers that there is none only where every one
// said so, and is still all there are: one that couldn't answer may have it.
func (s *Store) wherever(ctx context.Context, ask func(Place) error) error {
	for {
		kept := s.keeping.Kept()
		var failed error
		for _, p := range kept.each() {
			err := ask(p)
			if err == nil {
				return nil
			}
			if failed == nil || errors.Is(failed, ErrNotFound) {
				failed = err
			}
		}
		if !errors.Is(failed, ErrNotFound) {
			return failed
		}
		if again, err := s.keeping.Moved(ctx, kept); err != nil {
			return fmt.Errorf("whether it was moved elsewhere: %w", err)
		} else if !again {
			return failed
		}
	}
}

// reads is the read that of answers of a backend, made of whichever has the object.
func (s *Store) reads(of func(Backend) getter) getter {
	return func(ctx context.Context, name string, off, n int64) (body io.ReadCloser, err error) {
		err = s.wherever(ctx, func(p Place) (err error) { body, err = of(p.Backend)(ctx, name, off, n); return err })
		return body, err
	}
}

// Landed is asked of o, which a client put itself where [Store.PresignPut] signed it an address, before anything names
// it: nil where it is found as long as it is named, as [Store.Put] asks of its own.
//
// IT LOOKS EVERY TIME, also where all objects are in one place: the client may have put this one where they were as its
// address was signed, once they had all been moved from there.
func (s *Store) Landed(ctx context.Context, o Object) error {
	var at Place
	err := s.wherever(ctx, func(p Place) error { at = p; _, err := p.Backend.Stat(ctx, o.Key.Name()); return err })
	if err != nil {
		return fmt.Errorf("objstore: find %s where a client put it: %w", o.Key, err)
	}
	if err = s.keeping.Landed(ctx, at.Name); err != nil {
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
