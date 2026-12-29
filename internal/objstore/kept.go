package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// Kept is where a store's objects are: In, which every new one goes into, and Also, each other backend that may still
// hold some, which none does while nobody moves them.
type Kept struct {
	In   Backend
	Also []Backend
}

// each is every backend that may hold an object, in the order they are asked.
func (k Kept) each() []Backend { return append([]Backend{k.In}, k.Also...) }

// Keeping says where a store's objects are. Whoever runs the company may have them moved while its nodes work, and each
// node hears of every step of that at its own time.
type Keeping interface {
	// Kept is where they are as this node last heard.
	Kept() Kept

	// Landed is asked of an object that is in the backend at, before anything names it: nil where it is found as long
	// as it is named, and an error where nobody can say so or whoever moves the objects no longer looks there.
	//
	// THE NODE'S OWN WORD WON'T DO: a put goes where new objects went as it began, hours before for a large one, and
	// whoever moves them waits for no node that it doesn't know to run. So it says for good, in the fleet's record, that
	// it looks into a backend once more, and only then lists it: either that listing holds the object, or whoever asks
	// here reads that it is too late.
	Landed(ctx context.Context, at Backend) error
}

// always is the one backend whose objects nobody moves.
type always struct{ Backend }

func (a always) Kept() Kept { return Kept{In: a.Backend} }

func (always) Landed(context.Context, Backend) error { return nil }

// alone is the one backend that the objects are in, and false while they are in several.
func (s *Store) alone() (Backend, bool) {
	kept := s.keeping.Kept()
	return kept.In, len(kept.Also) == 0
}

// wherever asks each backend that may hold an object until one has it, and answers that there is none only where every
// one said so: one that couldn't answer may have it.
func (s *Store) wherever(ask func(Backend) error) error {
	var failed error
	for _, b := range s.keeping.Kept().each() {
		err := ask(b)
		if err == nil {
			return nil
		}
		if failed == nil || errors.Is(failed, ErrNotFound) {
			failed = err
		}
	}
	return failed
}

// reads is the read that of answers of a backend, made of whichever has the object.
func (s *Store) reads(of func(Backend) getter) getter {
	return func(ctx context.Context, name string, off, n int64) (body io.ReadCloser, err error) {
		err = s.wherever(func(b Backend) (err error) { body, err = of(b)(ctx, name, off, n); return err })
		return body, err
	}
}

// Landed is asked of o, which a client put itself where [Store.PresignPut] signed it an address, before anything names
// it: nil where it is found as long as it is named, as [Store.Put] asks of its own.
//
// IT LOOKS EVERY TIME, also where all objects are in one backend: the client may have put this one where they were as its
// address was signed, once they had all been moved from there.
func (s *Store) Landed(ctx context.Context, o Object) error {
	var at Backend
	err := s.wherever(func(b Backend) error { at = b; _, err := b.Stat(ctx, o.Key.Name()); return err })
	if err != nil {
		return fmt.Errorf("objstore: find %s where a client put it: %w", o.Key, err)
	}
	if err = s.keeping.Landed(ctx, at); err != nil {
		return untaken(ctx, err)
	}
	return nil
}

// List hands visit what is held, from one backend after the other: an object that several hold comes again from each,
// first from the one that is read first. [ErrUndated] is answered once every backend was listed.
func (s *Store) List(ctx context.Context, visit func(Info) error) error {
	var undated error
	for _, b := range s.keeping.Kept().each() {
		switch err := b.List(ctx, visit); {
		case errors.Is(err, ErrUndated):
			undated = err
		case err != nil:
			return err
		}
	}
	return undated
}
