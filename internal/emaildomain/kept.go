package emaildomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT IS KEPT, AND FOR HOW LONG. The engine's trash reaper deletes what is over, with email
// on or off. Nothing goes sooner to make room: somebody's email is not the engine's to give
// up, so a full space keeps new ones waiting instead ([Log.Space]).

const (
	// KeptFor is how long an email is kept, from when it came or was written: a year, in which
	// whoever wrote may come back to it, and somebody ask what an agent told them.
	KeptFor = 365 * 24 * time.Hour

	// UnreachedKeptFor is how long one is kept that reached nobody ([Unreached]): thirty days,
	// in which its writer may ask why, and an administrator see what the checks stop. Kept for
	// less, three of them would not shut their writer out. A stranger causes a thousand a day of
	// some of them at no cost, so they don't stay a year.
	UnreachedKeptFor = book.StoppedKept
)

// What reached nobody it was for: by its state one that came and was not taken, or that no agent
// was given, and one of ours that never left; and by its kind what a program or a mail server
// wrote, which wakes no agent and of which a line is kept.
var (
	unreachedStates = []email.State{email.StateRefused, email.StateChecked, email.StateHeld, email.StateStopped, email.StateDropped}
	unreachedKinds  = []email.Kind{email.KindAutomatic, email.KindReturned}
)

// Unreached is whether m reached nobody it was for, so that it is kept for [UnreachedKeptFor].
func Unreached(m email.Message) bool {
	return slices.Contains(unreachedStates, m.State) || slices.Contains(unreachedKinds, m.Kind)
}

// THE QUESTIONS BELOW NEED NO KEY, since what they ask for is not sealed. They are asked at
// all times in a company that never had an email, and asked with keys they would make them.

const (
	overOfAll   = `SELECT id FROM email_messages INDEXED BY email_messages_at_idx WHERE at < ? ORDER BY at, id LIMIT ?`
	overInState = `SELECT id FROM email_messages INDEXED BY email_messages_state_idx WHERE state = ? AND at < ? ORDER BY at, id LIMIT ?`
	// overNotices is those of unreachedKinds. One that a rule refused is found by its state.
	overNotices = `SELECT id FROM email_messages INDEXED BY email_messages_notice_idx
		WHERE state = 'closed' AND kind IN ('automatic', 'returned') AND at < ? ORDER BY at, id LIMIT ?`
	agentsOfRows = `SELECT DISTINCT agent_key FROM email_messages INDEXED BY email_messages_agent_idx WHERE agent_key != ''`
	countedOf    = `SELECT DISTINCT scope FROM email_counts WHERE used != 0`
	spaceTaken   = `SELECT counter, used FROM email_counts WHERE scope = ? AND counter IN (?, ?)`
	largestFile  = `SELECT agent_key, size FROM email_messages INDEXED BY email_messages_size_idx WHERE size != 0 ORDER BY size DESC LIMIT 1`
)

// Over is the first emails that came or were written before then, most of them at most: the
// oldest of all, or of those alone that reached nobody ([Unreached]) the oldest of each state.
func (l *Log) Over(ctx context.Context, before time.Time, most int, unreached bool) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := l.unsealed(ctx, asItStands, func(tx *sql.Tx) error {
		ids = nil
		find := func(statement string, lead ...any) error {
			if len(ids) == most {
				return nil
			}
			found, err := texts(ctx, tx, statement, append(lead, micros(before), most-len(ids))...)
			for _, text := range found {
				id, unread := uuid.Parse(text)
				ids, err = append(ids, id), errors.Join(err, unread)
			}
			return err
		}
		if !unreached {
			return find(overOfAll)
		}
		for _, state := range unreachedStates {
			if err := find(overInState, string(state)); err != nil {
				return err
			}
		}
		return find(overNotices)
	})
	return ids, err
}

// Purge deletes the email called id if it is still over ([Log.Over]), and says whether it did. One
// that its sender brought again since it was found came only now, and its agent may have it.
func (l *Log) Purge(ctx context.Context, id uuid.UUID, before time.Time, unreached bool) (bool, error) {
	f := email.Filter{ID: id, Before: before}
	at, err := l.decide(ctx, book.VerbDelete, nil, func(v book.View, _ book.Limits) (book.Change, error) {
		rows, err := v.(*view).named(f, 1)
		if err != nil || len(rows) == 0 || unreached && !Unreached(rows[0].Message) {
			return book.Change{}, err
		}
		return book.Delete(v, f, rows)
	})
	return !at.IsZero(), err
}

// Agents are the handles that the book has emails or numbers of, those of agents that the
// company has no longer among them, on rows that hold the whole log.
func (l *Log) Agents(ctx context.Context) (handles []string, err error) {
	err = l.unsealed(ctx, wholeLog, func(tx *sql.Tx) (err error) {
		if handles, err = texts(ctx, tx, agentsOfRows); err != nil {
			return err
		}
		scopes, err := texts(ctx, tx, countedOf)
		for _, scope := range scopes {
			if agent, is := book.AgentOf(scope); is && !slices.Contains(handles, agent) {
				handles = append(handles, agent)
			}
		}
		return err
	})
	return handles, err
}

// Space is how many bytes the files of emails take, by the book's reckoning.
type Space struct {
	// All is what all of them take, and New those of new writers, who may use half of the
	// room ([book.LimitSpaceNew]).
	All, New int64
	// Largest is what the largest takes, and LargestOf its agent, unless that has left.
	Largest   int64
	LargestOf string
}

// Space is how much room the files of emails take.
func (l *Log) Space(ctx context.Context) (s Space, err error) {
	err = l.unsealed(ctx, asItStands, func(tx *sql.Tx) (err error) {
		s = Space{}
		err = tx.QueryRowContext(ctx, largestFile).Scan(&s.LargestOf, &s.Largest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rows, err := tx.QueryContext(ctx, spaceTaken, coord.OrgScope, book.CounterBytes, book.CounterBytesNew)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var counter string
			var used int64
			if err := rows.Scan(&counter, &used); err != nil {
				return err
			}
			if counter == book.CounterBytes {
				s.All = used
			} else {
				s.New = used
			}
		}
		return rows.Err()
	})
	return s, err
}

// unsealed is [Log.read] for a question about nothing that is sealed.
func (l *Log) unsealed(ctx context.Context, fresh statelog.Query, fn func(tx *sql.Tx) error) error {
	fresh.Scope = DomainScope()
	if _, err := l.log.Read(ctx, fresh, fn); err != nil {
		return fmt.Errorf("emaildomain: read what is kept: %w", err)
	}
	return nil
}

// texts is a column of text.
func texts(ctx context.Context, tx *sql.Tx, statement string, args ...any) (found []string, err error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		found = append(found, text)
	}
	return found, rows.Err()
}
