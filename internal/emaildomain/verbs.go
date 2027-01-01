package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE VERBS. internal/email/book says what each decides, and nothing here adds a rule.

// ---- an email that comes in --------------------------------------------- //

// Look is how an email that is coming stands, before any model is asked. It writes
// nothing.
func (l *Log) Look(ctx context.Context, a email.Arrival) (standing email.Standing, err error) {
	err = l.judge(ctx, func(v *view, limits book.Limits) (err error) {
		standing, err = book.Look(v, limits, a)
		return err
	})
	return standing, err
}

// Take decides what becomes of an email that came in, file being where what it says is
// stored, if it is.
//
// WHAT COMES TO NOTHING IS NOT ASKED AGAIN OF THE WHOLE LOG ([Log.settle]): that costs a
// record, and strangers bring as many emails as they like. None is harmed by it, since no
// row that is a moment behind says that an email was accepted which was not.
func (l *Log) Take(ctx context.Context, a email.Arrival, file *objstore.Object) (Decided, error) {
	var standing email.Standing
	at, err := l.decide(ctx, book.VerbTake, file, func(v book.View, limits book.Limits) (change book.Change, err error) {
		change, standing, err = book.Take(v, limits, a)
		return change, err
	})
	return filed(standing, at, err)
}

// filed is what a decision came to that keeps what an email says. NOTHING OF ONE THAT IS NOT
// WRITTEN is in it, which would say that the email was accepted.
func filed(standing email.Standing, at statelog.Position, err error) (Decided, error) {
	switch {
	case errors.Is(err, errNeedsFile):
		return Decided{NeedsFile: true}, nil
	case err != nil:
		return Decided{}, err
	}
	return Decided{Standing: standing, At: at}, nil
}

// noticeLag is how many records this node's rows may lack when they are asked whose return
// address this is. An email of ours has four more before its last bytes leave (its check is
// claimed and ended, its delivery claimed and announced), so no notice about it is faster.
const noticeLag = 3

// Returned is the email of ours that has this return address, or [email.ErrNobody]. It
// costs no record, since any stranger's server can ask.
func (l *Log) Returned(ctx context.Context, to mailtext.Address) (id uuid.UUID, err error) {
	err = l.certain(ctx, statelog.Query{Level: statelog.ReadStale, MaxLagSeq: noticeLag}, func(v *view) (err error) {
		id, err = book.Returned(v, to)
		return err
	})
	return id, err
}

// ---- an email that goes out --------------------------------------------- //

// Write decides what becomes of an email an agent wrote, file being where what it says is
// stored, if it is.
func (l *Log) Write(ctx context.Context, d email.Draft, file *objstore.Object) (Decided, error) {
	var standing email.Standing
	at, err := l.settle(ctx, book.VerbWrite, file, func(v book.View, limits book.Limits) (change book.Change, err error) {
		change, standing, err = book.Write(v, limits, d)
		return change, err
	})
	return filed(standing, at, err)
}

// Said is how an email that goes out stands, and whether its check has said its word. One
// that is not in the book, or no longer, is an [email.ErrLost].
func (l *Log) Said(ctx context.Context, id uuid.UUID) (standing email.Standing, said bool, err error) {
	err = l.certain(ctx, wholeLog, func(v *view) error {
		row, lost := v.email(id)
		if lost != nil {
			return lost // no row, and so no word: an empty one would have said its own
		}
		standing, said = book.Said(row)
		return nil
	})
	return standing, said, err
}

// Close ends the promise to answer an email.
func (l *Log) Close(ctx context.Context, id uuid.UUID, noMail bool) (Decided, error) {
	at, err := l.settle(ctx, book.VerbClose, nil, func(v book.View, limits book.Limits) (book.Change, error) {
		return book.Close(v, limits, id, noMail)
	})
	return Decided{At: at}, err
}

// ---- the loop of a mail server ------------------------------------------ //

// Due is what can be worked now, the longest due first, and no more than one answer between
// two nodes may hold: what is left is due again with the next question.
func (l *Log) Due(ctx context.Context, r email.Ripe) (due []email.Message, err error) {
	err = l.judge(ctx, func(v *view, limits book.Limits) error {
		all, unread := book.Due(v, limits, r)
		held := statelog.RowsOf(ctx)
		for _, m := range all {
			if !held.TakeEncoded(m) {
				break
			}
			due = append(due, m)
		}
		return unread
	})
	return due, err
}

// Claim takes the next step of an email that its caller saw stand as seen does, for by, which
// names this one claim and no other.
//
// ONE THAT IS LOST IS NOT ASKED AGAIN OF THE WHOLE LOG: every server but one loses each
// email, and one that lost for want of a record finds the email due when it looks next.
func (l *Log) Claim(ctx context.Context, seen email.Message, by string) (Decided, error) {
	var claimed email.Message
	at, err := l.decide(ctx, book.VerbClaim, nil, func(v book.View, limits book.Limits) (change book.Change, err error) {
		change, claimed, err = book.Claim(v, limits, seen, by)
		return change, err
	})
	if err != nil {
		return Decided{At: at}, err
	}
	return Decided{Message: claimed, At: at}, nil
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may not.
func (l *Log) Ahead(ctx context.Context, id uuid.UUID, by string) (Decided, error) {
	at, err := l.settle(ctx, book.VerbAhead, nil, func(v book.View, limits book.Limits) (book.Change, error) {
		return book.Ahead(v, limits, id, by)
	})
	return Decided{At: at}, err
}

// End says how a step ended.
func (l *Log) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) (Decided, error) {
	at, err := l.settle(ctx, book.VerbEnd, nil, func(v book.View, limits book.Limits) (book.Change, error) {
		return book.End(v, limits, id, by, o)
	})
	return Decided{At: at}, err
}

// ---- reading ------------------------------------------------------------ //

// File is where what an email says is stored, the zero object for one that has no file.
func (l *Log) File(ctx context.Context, id uuid.UUID) (objstore.Object, error) {
	var row Row
	if err := l.certain(ctx, wholeLog, func(v *view) error {
		rows, err := v.stored(selectRows+at(book.ColumnID), id.String())
		if err == nil && len(rows) == 0 {
			err = fmt.Errorf("%w: %s", email.ErrLost, id)
		}
		if err == nil {
			row = rows[0]
		}
		return err
	}); err != nil || row.Object == "" {
		return objstore.Object{}, err
	}
	return row.object()
}

// Used is how much of each limit is used up. All of them or none: an agent that a cut list
// lacks reads as one without a budget, so more than one answer between two nodes may hold is
// refused.
func (l *Log) Used(ctx context.Context) (used []email.Used, err error) {
	err = l.judge(ctx, func(v *view, limits book.Limits) (err error) {
		all, err := book.Used(v, limits)
		held := statelog.RowsOf(ctx)
		for _, u := range all {
			if !held.TakeEncoded(u) {
				return fmt.Errorf("emaildomain: %d budgets are more than one answer holds: %w", len(all), queue.ErrTooLarge)
			}
		}
		used = all
		return err
	})
	return used, err
}

// wayInRow is the last email that SPF proves, which none of ours is. It reads back from the newest until it
// meets one, however many that takes, so it is asked only as a person looks at how email stands.
const wayInRow = `SELECT at FROM email_messages ` + newestOfAll + ` AND spf != 0 ORDER BY at DESC, id DESC LIMIT 1`

// WayIn is when the last email came that a mail server outside is seen to have brought
// ([email.Message.SPF]), and zero where the book has none.
func (l *Log) WayIn(ctx context.Context) (last time.Time, err error) {
	err = l.read(ctx, asItStands, func(v *view) (err error) {
		var at int64
		switch err = v.tx.QueryRowContext(ctx, wayInRow).Scan(&at); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("emaildomain: look for the last email from outside: %w", err)
		}
		last = store.DecodeTime(at)
		return nil
	})
	return last, err
}

// How fresh the rows of an answer are. At wholeLog they hold every record that was there
// when it was asked, which costs one more.
var (
	asItStands = statelog.Query{Level: statelog.ReadStale}
	wholeLog   = statelog.Query{Level: statelog.ReadLinearizable}
)

// read runs fn over this node's rows in one transaction. A node that holds a record it
// can't read answers nothing: its rows may lack an email, a count or a deletion.
//
// A COMPANY WITHOUT KEYS HAS AN EMPTY BOOK, and fn is asked of that ([Log.withoutKeys]). Rows that
// hold something all the same are of an email that came meanwhile, and its keys with it, so they
// are looked for once more; or they are of a company that lost a key.
func (l *Log) read(ctx context.Context, fresh statelog.Query, fn func(v *view) error) error {
	fresh.Scope = DomainScope()
	keys, err := l.keys(ctx)
	if errors.Is(err, ErrNoKeys) {
		var held bool
		if held, err = l.withoutKeys(ctx, fresh, fn); err != nil || !held {
			return err
		}
		if keys, err = l.keys(ctx); errors.Is(err, ErrNoKeys) {
			err = ErrKeyDeleted
		}
	}
	if err != nil {
		return fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	_, err = l.log.Read(ctx, fresh, func(tx *sql.Tx) error { return fn(newView(ctx, tx, keys)) })
	return err
}

// withoutKeys is [Log.read] in a company that has no keys, where nothing was ever sealed. It says
// whether the rows hold something all the same, and has not asked fn then.
//
// ROWS THAT ARE BEHIND DON'T SAY THAT THE BOOK IS EMPTY: they may lack what was sealed under a key
// that is gone. So they are to hold the whole log first, which costs one record. Where this node
// has them all, as it nearly always does, a question costs none.
func (l *Log) withoutKeys(ctx context.Context, fresh statelog.Query, fn func(v *view) error) (held bool, err error) {
	now := asItStands
	now.Scope = fresh.Scope
	rows, err := l.log.Read(ctx, now, func(*sql.Tx) error { return nil })
	if err != nil {
		return false, err
	}
	if rows.Lag == nil || *rows.Lag > 0 {
		fresh = wholeLog
		fresh.Scope = now.Scope
	}
	_, err = l.log.Read(ctx, fresh, func(tx *sql.Tx) error {
		if unread := tx.QueryRowContext(ctx, anything).Scan(&held); unread != nil || held {
			return unread
		}
		return fn(newView(ctx, tx, nil))
	})
	return held, err
}

// judge is [Log.read] for an answer that depends on the limits, over the rows as they
// stand. What an email says does not, so it is read where nobody can say what they are.
func (l *Log) judge(ctx context.Context, fn func(v *view, limits book.Limits) error) error {
	limits, err := l.limits(ctx)
	if err == nil {
		limits.Space, err = l.room(ctx)
	}
	if err != nil {
		return err
	}
	return l.read(ctx, asItStands, func(v *view) error { return fn(v, limits) })
}

// certain is [Log.read] for a question whose answer may be that there is no such email.
// This node's rows may be a moment behind the record of one that another node just took,
// and "no such email" drops a wake, or tells a mail server that an address stands for
// nobody. So where they hold none, they are asked again once they are as fresh as that.
func (l *Log) certain(ctx context.Context, fresh statelog.Query, fn func(v *view) error) error {
	err := l.read(ctx, asItStands, fn)
	if !errors.Is(err, email.ErrLost) && !errors.Is(err, email.ErrNobody) {
		return err
	}
	return l.read(ctx, fresh, fn)
}

// catchUp waits until this node's rows hold the whole log.
func (l *Log) catchUp(ctx context.Context) error {
	whole := wholeLog
	whole.Scope = DomainScope()
	_, err := l.log.Read(ctx, whole, func(*sql.Tx) error { return nil })
	return err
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

// anything is whether the book holds an email or an address nobody writes to first.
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

// HeldIn is [Holds] of a copy of the estate that no node runs on, and of a node's own rows while it recovers
// their log, which refuses every other read.
func HeldIn(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (held bool, err error) {
	if err = db.QueryRowContext(ctx, anything).Scan(&held); err != nil {
		return false, fmt.Errorf("emaildomain: look for an email in a copy: %w", err)
	}
	return held, nil
}
