// Package booktest is the book of all emails in memory, and the suite that it and every
// other store of the book pass.
//
// TEST-ONLY: nothing here is linked into the binary.
package booktest

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Book is the book of all emails, as the parts of the engine call it. Each of them declares
// the verbs it needs itself. internal/email/book says what each verb decides.
type Book interface {
	Look(ctx context.Context, a email.Arrival) (email.Standing, error)
	Take(ctx context.Context, a email.Arrival) (email.Standing, error)
	Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error)
	Write(ctx context.Context, d email.Draft) (email.Standing, error)
	// Await waits until the check has said its word about an email that goes out.
	Await(ctx context.Context, id uuid.UUID) (email.Standing, error)
	Close(ctx context.Context, id uuid.UUID, noMail bool) error
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
	Claim(ctx context.Context, seen email.Message, by string) (email.Message, error)
	Ahead(ctx context.Context, id uuid.UUID, by string) error
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error
	// Body is what an email says. One that has none is an empty one.
	Body(ctx context.Context, id uuid.UUID) (email.Body, error)
	// List is the emails that f names, the newest first or the largest. The empty filter
	// names all. more says that there are others behind the last one it shows.
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Used(ctx context.Context) ([]email.Used, error)
	// WayIn is when the last email came that SPF proves, and zero where the book has none.
	WayIn(ctx context.Context) (last time.Time, err error)
	// Delete deletes the emails that f names, and says how many went. It refuses the empty
	// filter.
	Delete(ctx context.Context, f email.Filter) (int, error)
}
