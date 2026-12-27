package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE VERBS. internal/email/book says what each decides, and nothing here adds a rule.

// ---- an email that comes in --------------------------------------------- //

// Look is how an email that is coming stands, before any model is asked. It writes
// nothing.
func (b *Book) Look(ctx context.Context, a email.Arrival) (standing email.Standing, err error) {
	err = b.read(ctx, statelog.ReadStale, func(v *view, l book.Limits) (err error) {
		standing, err = book.Look(v, l, a)
		return err
	})
	return standing, err
}

// Take decides what becomes of an email that came in. Its original is read once, and only
// where the email is kept.
func (b *Book) Take(ctx context.Context, a email.Arrival) (standing email.Standing, err error) {
	body := File{Body: email.Body{Text: a.Copy}, Size: a.Size}
	if a.Original != nil {
		body.Original = &exactly{from: a.Original, left: a.Size}
	}
	err = b.decide(ctx, "take", &body, func(v book.View, l book.Limits) (change book.Change, err error) {
		change, standing, err = book.Take(v, l, a)
		return change, err
	})
	return standing, err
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
func (b *Book) Returned(ctx context.Context, to mailtext.Address) (id uuid.UUID, err error) {
	err = b.certain(ctx, func(v *view, _ book.Limits) (err error) {
		id, err = book.Returned(v, to)
		return err
	})
	return id, err
}

// ---- an email that goes out --------------------------------------------- //

// Write decides what becomes of an email an agent wrote.
func (b *Book) Write(ctx context.Context, d email.Draft) (standing email.Standing, err error) {
	err = b.decide(ctx, "write", &File{Body: d.Body}, func(v book.View, l book.Limits) (change book.Change, err error) {
		change, standing, err = book.Write(v, l, d)
		return change, err
	})
	return standing, err
}

// awaitAgain is how often a wait looks although nothing moved. A commit ends every wait at
// once. Only rows that a snapshot of another node replaced change without one, which takes
// that node minutes anyway.
const awaitAgain = 10 * time.Second

// Await waits until the check has said its word about an email that goes out, or until ctx
// ends. An email that is not in the book, or no longer, is an [email.ErrLost].
func (b *Book) Await(ctx context.Context, id uuid.UUID) (standing email.Standing, err error) {
	again := time.NewTicker(awaitAgain)
	defer again.Stop()
	for {
		// BEFORE THE ROWS ARE READ, or a commit in between is missed.
		moved := b.moves.Next()
		var said bool
		if err := b.certain(ctx, func(v *view, _ book.Limits) error {
			row, err := v.email(id)
			if err != nil {
				return err
			}
			standing, said = book.Said(row)
			return nil
		}); err != nil || said {
			return standing, err
		}
		select {
		case <-moved:
		case <-again.C:
		case <-ctx.Done():
			return standing, ctx.Err()
		}
	}
}

// Close ends the promise to answer an email.
func (b *Book) Close(ctx context.Context, id uuid.UUID, noMail bool) error {
	return b.decide(ctx, "close", nil, func(v book.View, l book.Limits) (book.Change, error) {
		return book.Close(v, l, id, noMail)
	})
}

// ---- the loop of a mail server ------------------------------------------ //

// Due is what can be worked now, the longest due first.
func (b *Book) Due(ctx context.Context, r email.Ripe) (due []email.Message, err error) {
	err = b.read(ctx, statelog.ReadStale, func(v *view, l book.Limits) (err error) {
		due, err = book.Due(v, l, r)
		return err
	})
	return due, err
}

// Claim takes the next step of an email for by, which names this one claim and no other.
func (b *Book) Claim(ctx context.Context, id uuid.UUID, by string) (m email.Message, err error) {
	err = b.decide(ctx, "claim", nil, func(v book.View, l book.Limits) (change book.Change, err error) {
		change, m, err = book.Claim(v, l, id, by)
		return change, err
	})
	return m, err
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may not.
func (b *Book) Ahead(ctx context.Context, id uuid.UUID, by string) error {
	return b.decide(ctx, "ahead", nil, func(v book.View, l book.Limits) (book.Change, error) {
		return book.Ahead(v, l, id, by)
	})
}

// End says how a step ended.
func (b *Book) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) error {
	return b.decide(ctx, "end", nil, func(v book.View, l book.Limits) (book.Change, error) {
		return book.End(v, l, id, by, o)
	})
}

// ---- reading ------------------------------------------------------------ //

// Body is what an email says. One that has no file is an empty one.
func (b *Book) Body(ctx context.Context, id uuid.UUID) (email.Body, error) {
	o, err := b.fileOf(ctx, id)
	if err != nil || o.Key.IsZero() {
		return email.Body{}, err
	}
	return b.files.Body(ctx, o)
}

// Original is an email as it came in. Only its end says that all of it was whole.
func (b *Book) Original(ctx context.Context, id uuid.UUID) (io.ReadCloser, error) {
	o, err := b.fileOf(ctx, id)
	if err != nil {
		return nil, err
	}
	if o.Key.IsZero() {
		return nil, fmt.Errorf("%w: email %s has no file", email.ErrLost, id)
	}
	return b.files.Original(ctx, o)
}

// fileOf is the file of an email, the zero object where it has none.
func (b *Book) fileOf(ctx context.Context, id uuid.UUID) (o objstore.Object, err error) {
	err = b.certain(ctx, func(v *view, _ book.Limits) error {
		rows, err := v.stored(selectRows+at(book.ColumnID), id.String())
		switch {
		case err != nil:
			return err
		case len(rows) == 0:
			return fmt.Errorf("%w: %s", email.ErrLost, id)
		case rows[0].Object == "":
			o = objstore.Object{}
			return nil
		}
		o, err = rows[0].object()
		return err
	})
	return o, err
}

// Used is how much of each limit is used up.
func (b *Book) Used(ctx context.Context) (used []email.Used, err error) {
	err = b.read(ctx, statelog.ReadStale, func(v *view, l book.Limits) (err error) {
		used, err = book.Used(v, l)
		return err
	})
	return used, err
}

// read runs fn over this node's rows in one transaction. A node that holds a record it
// can't read answers nothing: its rows may lack an email, a count or a deletion.
func (b *Book) read(ctx context.Context, level statelog.ReadLevel, fn func(v *view, l book.Limits) error) error {
	keys, err := b.keys(ctx)
	if err != nil {
		return fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	limits, err := b.limits(ctx)
	if err != nil {
		return err
	}
	_, err = b.log.Read(ctx, statelog.Query{Level: level, Scope: DomainScope()}, func(tx *sql.Tx) error {
		return fn(newView(ctx, tx, keys), limits)
	})
	return err
}

// certain is [Book.read] for a question whose answer may be that there is no such email.
// This node's rows may be a moment behind the record of one that another node just took,
// and "no such email" drops a wake, or tells a mail server that an address stands for
// nobody. So where they hold none, they are read again once they hold the whole log.
func (b *Book) certain(ctx context.Context, fn func(v *view, l book.Limits) error) error {
	err := b.read(ctx, statelog.ReadStale, fn)
	if !errors.Is(err, email.ErrLost) && !errors.Is(err, email.ErrNobody) {
		return err
	}
	return b.read(ctx, statelog.ReadLinearizable, fn)
}

// email is one row by its id, or [email.ErrLost].
func (v *view) email(id uuid.UUID) (book.Row, error) {
	rows, err := v.Rows(book.Pick{Column: book.ColumnID, Key: id.String(), Most: 1})
	if err != nil {
		return book.Row{}, err
	}
	if len(rows) == 0 {
		return book.Row{}, fmt.Errorf("%w: %s", email.ErrLost, id)
	}
	return rows[0], nil
}

// anything is whether the book ever held an email or an address nobody writes to.
const anything = `SELECT EXISTS(SELECT 1 FROM email_messages) OR EXISTS(SELECT 1 FROM email_blocked)`

// Holds is whether the rows of log hold anything that the company's keys were needed for,
// asked of rows that hold the whole log: a key that is missing then was deleted, and must
// not be made anew.
func Holds(ctx context.Context, log *statelog.Reader) (held bool, err error) {
	_, err = log.Read(ctx, statelog.Query{Level: statelog.ReadLinearizable, Scope: DomainScope()}, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, anything).Scan(&held)
	})
	if err != nil {
		return false, fmt.Errorf("emaildomain: look for a sealed email: %w", err)
	}
	return held, nil
}
