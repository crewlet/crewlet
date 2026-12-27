package emaildomain

import (
	"context"

	"github.com/crewlet/crewlet/internal/email/book"
)

// Decide lets a case make a decision of its own, so that what the store does with one is
// tried apart from what internal/email/book decides.
func (b *Book) Decide(ctx context.Context, body *File, make func(book.View, book.Limits) (book.Change, error)) error {
	return b.decide(ctx, "test", body, make)
}

// View reads the rows as a decision does.
func (b *Book) View(ctx context.Context, fn func(book.View) error) error {
	return b.read(ctx, "stale", func(v *view, _ book.Limits) error { return fn(v) })
}
