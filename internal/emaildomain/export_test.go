package emaildomain

import (
	"context"
	"math"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/objstore"
)

// Decide lets a case make a decision of its own, so that what the store does with one is
// tried apart from what internal/email/book decides.
func (b *Book) Decide(ctx context.Context, body *File, make func(book.View, book.Limits) (book.Change, error)) error {
	log := b.rows.(*Log)
	if body == nil {
		_, err := log.decide(ctx, book.VerbEnd, nil, make)
		return err
	}
	_, err := b.keep(ctx, *body, func(file *objstore.Object) (Decided, error) {
		at, err := log.decide(ctx, book.VerbEnd, file, make)
		return filed(email.Standing{}, at, err)
	})
	return err
}

// Until is how [Book.Await] waits, where the rows alone say when to look again.
func (m *Moves) Until(ctx context.Context, look func() (bool, error)) error {
	return m.until(ctx, math.MaxInt64, look)
}

// View reads the rows as a decision does.
func (b *Book) View(ctx context.Context, fn func(book.View) error) error {
	return b.rows.(*Log).read(ctx, asItStands, func(v *view) error { return fn(v) })
}
