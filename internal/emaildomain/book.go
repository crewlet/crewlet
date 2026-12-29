package emaildomain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/objstore"
)

// Rows is the book of all emails without what they say: every decision about them and every
// answer, made on a data node's rows. [Log] is that over a node's own, and internal/estate
// asks a data node that has them, from any node.
type Rows interface {
	Look(ctx context.Context, a email.Arrival) (email.Standing, error)
	Take(ctx context.Context, a email.Arrival, file *objstore.Object) (Decided, error)
	Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error)
	Write(ctx context.Context, d email.Draft, file *objstore.Object) (Decided, error)
	Said(ctx context.Context, id uuid.UUID) (s email.Standing, said bool, err error)
	Close(ctx context.Context, id uuid.UUID, noMail bool) (Decided, error)
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
	Claim(ctx context.Context, seen email.Message, by string) (Decided, error)
	Ahead(ctx context.Context, id uuid.UUID, by string) (Decided, error)
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) (Decided, error)
	File(ctx context.Context, id uuid.UUID) (objstore.Object, error)
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Used(ctx context.Context) ([]email.Used, error)
	WayIn(ctx context.Context) (last time.Time, err error)
	Delete(ctx context.Context, f email.Filter, goesOn bool) (Decided, error)
}

var _ Rows = (*Log)(nil)

// Book is the book of all emails, with what they say, on any node.
//
// THE BOOK SENDS WHAT AN EMAIL SAYS NOWHERE BUT SEALED. The rows may be another node's, so they
// are asked without a word of it ([email.Arrival.Unread]), and this node seals and stores the
// file itself.
type Book struct {
	rows  Rows
	files Files
	moves *Moves
	// coming are the emails that are being taken, by what each is known again by.
	coming turns
}

// NewBook builds the book over rows and files. moves tells of the rows that this node has, and
// of nothing on one that has none.
func NewBook(rows Rows, files Files, moves *Moves) (*Book, error) {
	if rows == nil || files == nil || moves == nil {
		return nil, errors.New("emaildomain: the book needs its rows, its files and what tells that the rows moved")
	}
	return &Book{rows: rows, files: files, moves: moves}, nil
}

// keep has ask decide about an email, and stores what it says once a decision wants to keep
// it.
//
// THE FILE IS STORED BEFORE THE RECORD THAT NAMES IT, and only then: most calls bring one that
// nothing is kept of. So the decision is made once without, which writes nothing, and again
// when the file is safe.
func (b *Book) keep(ctx context.Context, f File, ask func(file *objstore.Object) (Decided, error)) (email.Standing, error) {
	d, err := ask(nil)
	if err != nil || !d.NeedsFile {
		return d.Standing, err
	}
	object, err := b.files.Keep(ctx, f)
	if err != nil {
		return email.Standing{}, fmt.Errorf("emaildomain: store what an email says: %w", err)
	}
	d, err = ask(&object)
	return d.Standing, err
}

// ---- an email that comes in --------------------------------------------- //

// Look is how an email that is coming stands, before any model is asked. It writes
// nothing.
func (b *Book) Look(ctx context.Context, a email.Arrival) (email.Standing, error) {
	return b.rows.Look(ctx, a.Unread())
}

// Take decides what becomes of an email that came in. Its original is read once, and only
// where the email is kept.
//
// ONE AFTER ANOTHER, WHERE SEVERAL CONNECTIONS BRING THE SAME ONE: they wait for one check, whose
// end lets them go together, and each would store a file of up to 25 MB, of which the row names one
// and no limit counts the others. The second finds the email in the rows.
func (b *Book) Take(ctx context.Context, a email.Arrival) (email.Standing, error) {
	f := File{Body: email.Body{Text: a.Copy}, Size: a.Size}
	if a.Original != nil {
		f.Original = &exactly{from: a.Original, left: a.Size}
	}
	a = a.Unread()
	same, _ := book.Prints(a)
	done, err := b.coming.wait(ctx, same)
	if err != nil {
		return email.Standing{}, err
	}
	defer done()
	return b.keep(ctx, f, func(file *objstore.Object) (Decided, error) { return b.rows.Take(ctx, a, file) })
}

// turns let one at a time work on each thing. The zero value is ready.
type turns struct {
	mu    sync.Mutex
	taken map[[32]byte]chan struct{} // closed when whoever has the turn is done
}

// wait waits for the turn of key, and answers what ends it.
func (t *turns) wait(ctx context.Context, key [32]byte) (done func(), err error) {
	for {
		t.mu.Lock()
		theirs, taken := t.taken[key]
		if !taken {
			ours := make(chan struct{})
			if t.taken == nil {
				t.taken = map[[32]byte]chan struct{}{}
			}
			t.taken[key] = ours
			t.mu.Unlock()
			return func() {
				t.mu.Lock()
				delete(t.taken, key)
				t.mu.Unlock()
				close(ours)
			}, nil
		}
		t.mu.Unlock()
		select {
		case <-theirs:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// exactly reads an original of a stated size, and fails where it is shorter or longer: what
// is kept of an email has to be all of it.
type exactly struct {
	from io.Reader
	left int64
}

// Read is [io.Reader].
func (e *exactly) Read(p []byte) (int, error) {
	n, err := e.from.Read(p)
	switch e.left -= int64(n); {
	case e.left < 0:
		return 0, errors.New("emaildomain: the original is longer than its size says")
	case errors.Is(err, io.EOF) && e.left > 0:
		return n, fmt.Errorf("emaildomain: the original ends too early: %w", io.ErrUnexpectedEOF)
	}
	return n, err
}

// Returned is the email of ours that has this return address, or [email.ErrNobody].
func (b *Book) Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error) {
	return b.rows.Returned(ctx, to)
}

// ---- an email that goes out --------------------------------------------- //

// Write decides what becomes of an email an agent wrote.
func (b *Book) Write(ctx context.Context, d email.Draft) (email.Standing, error) {
	f := File{Body: d.Body}
	d = d.Unread()
	return b.keep(ctx, f, func(file *objstore.Object) (Decided, error) { return b.rows.Write(ctx, d, file) })
}

// awaitEvery is how often a node that has no rows asks for the word of a check: a check takes
// three to six seconds, so whoever waits hears it a second later on average.
const awaitEvery = 2 * time.Second

// Await waits until the check has said its word about an email that goes out, or until ctx
// ends. An email that is not in the book, or no longer, is an [email.ErrLost].
//
// EACH LOOK IS A QUESTION OF ITS OWN, which is answered at once. One that waited on the other
// node would hold one of the few answers that node gives at a time (internal/estate), for as
// long as a model thinks. ONE THAT FAILS IS ASKED AGAIN: a data node that starts anew is back
// before a slow check is over. What the last one failed with is told with the end of ctx.
func (b *Book) Await(ctx context.Context, id uuid.UUID) (email.Standing, error) {
	var standing email.Standing
	var failed error
	err := b.moves.until(ctx, awaitEvery, func() (said bool, err error) {
		standing, said, failed = b.rows.Said(ctx, id)
		if errors.Is(failed, email.ErrLost) || errors.Is(failed, ErrUnreadable) {
			return false, failed
		}
		return said && failed == nil, nil
	})
	switch {
	case err == nil:
		return standing, nil
	case failed != nil && !errors.Is(err, failed):
		err = fmt.Errorf("%w: %w", err, failed)
	}
	return email.Standing{}, err
}

// Close ends the promise to answer an email.
func (b *Book) Close(ctx context.Context, id uuid.UUID, noMail bool) error {
	_, err := b.rows.Close(ctx, id, noMail)
	return err
}

// ---- the loop of a mail server ------------------------------------------ //

// Due is what can be worked now, the longest due first.
func (b *Book) Due(ctx context.Context, r email.Ripe) ([]email.Message, error) {
	return b.rows.Due(ctx, r)
}

// Claim takes the next step of an email that its caller saw stand as seen does, for by, which
// names this one claim and no other.
func (b *Book) Claim(ctx context.Context, seen email.Message, by string) (email.Message, error) {
	d, err := b.rows.Claim(ctx, seen, by)
	return d.Message, err
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may not.
func (b *Book) Ahead(ctx context.Context, id uuid.UUID, by string) error {
	_, err := b.rows.Ahead(ctx, id, by)
	return err
}

// End says how a step ended.
func (b *Book) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error {
	_, err := b.rows.End(ctx, id, by, o)
	return err
}

// ---- reading ------------------------------------------------------------ //

// Body is what an email says. One that has no file is an empty one.
func (b *Book) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	o, err := b.rows.File(ctx, id)
	if err != nil || o.Key.IsZero() {
		return email.Body{}, err
	}
	return b.files.Body(ctx, o)
}

// Original is an email as it came in. Only its end says that all of it was whole.
func (b *Book) Original(ctx context.Context, id uuid.UUID) (io.ReadCloser, error) {
	o, err := b.rows.File(ctx, id)
	if err != nil {
		return nil, err
	}
	if o.Key.IsZero() {
		return nil, fmt.Errorf("%w: email %s has no file", email.ErrLost, id)
	}
	return b.files.Original(ctx, o)
}

// List is the emails that f names, the newest first or the largest, [ListMost] at most, and
// whether there are more behind the last of them. The next ones begin there
// ([email.Filter.BeforeID]).
func (b *Book) List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error) {
	return b.rows.List(ctx, f)
}

// Used is how much of each limit is used up.
func (b *Book) Used(ctx context.Context) ([]email.Used, error) { return b.rows.Used(ctx) }

// WayIn is when the last email came that a mail server outside is seen to have brought
// ([email.Message.SPF]), and zero where the book has none.
func (b *Book) WayIn(ctx context.Context) (time.Time, error) { return b.rows.WayIn(ctx) }

// Delete deletes the emails that f names and says how many went, a record for each
// [deleteMost] of them. One that fails leaves those before it deleted, and what is left is
// what the next call finds.
func (b *Book) Delete(ctx context.Context, f email.Filter) (gone int, err error) {
	for goesOn := false; ; goesOn = true {
		d, err := b.rows.Delete(ctx, f, goesOn)
		if gone += d.Gone; err != nil || !d.More {
			return gone, err
		}
	}
}
