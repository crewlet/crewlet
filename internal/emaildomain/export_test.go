package emaildomain

import (
	"context"

	"github.com/crewlet/crewlet/internal/email/book"
)

// Decide lets a case make a decision of its own, so that what the store does with one is
// tried apart from what internal/email/book decides.
func (b *Book) Decide(ctx context.Context, body *File, make func(book.View, book.Limits) (book.Change, error)) error {
	_, err := b.decide(ctx, book.VerbEnd, body, make)
	return err
}

// Until is how [Book.Await] waits.
func (m *Moves) Until(ctx context.Context, look func() (bool, error)) error {
	return m.until(ctx, look)
}

// View reads the rows as a decision does.
func (b *Book) View(ctx context.Context, fn func(book.View) error) error {
	return b.read(ctx, asItStands, func(v *view) error { return fn(v) })
}
