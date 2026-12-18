package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/statelog"
)

// MaxDueFollowUps is the most follow-ups one page of the due ones answers:
// more than six seats at their cap coming due in one tick. A tick reads every
// page ([FollowUpCursor]), so a fire it cannot send yet never hides the rest.
const MaxDueFollowUps = 64

// FollowUpCursor is where a page of the due follow-ups resumes: past the last
// row the page before it held, in the order the pages are read. The zero
// cursor is the first page.
type FollowUpCursor struct {
	Next   time.Time
	Handle string
	ID     uuid.UUID
}

// Cursor is the cursor the page after f resumes from.
func (f FollowUp) Cursor() FollowUpCursor {
	return FollowUpCursor{Next: f.Next, Handle: f.Handle, ID: f.ID}
}

// FollowUps reads every pending follow-up of a seat, by id, at the level
// fresh asks for: what a seat's list and a person's view show. A seat holds
// at most [MaxPendingFollowUps], so one answer holds them; an answer that may
// be missing one is [ErrIncomplete].
func (r *Reader) FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) ([]FollowUp, error) {
	if err := checkSeat(handle, ""); err != nil {
		return nil, err
	}
	var out []FollowUp
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		var readErr error
		out, readErr = scanFollowUps(ctx, tx, seatFollowUpsStatement, handle)
		return readErr
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("executordomain: read %s's follow-ups: %w", handle, err)
	case !answer.Complete:
		return nil, fmt.Errorf("%w: read %s's follow-ups", ErrIncomplete, handle)
	}
	return out, nil
}

// DueFollowUps reads one page of the follow-ups of every seat due at or before
// at, past after, the oldest fire first: at most [MaxDueFollowUps] and as many
// as one answer holds ([statelog.RowsOf]). What the scheduler's duty fires.
// Read stale, as the engine's duties read: each fire is claimed on the fleet
// and its record weighed against the row in the write's own snapshot.
func (r *Reader) DueFollowUps(ctx context.Context, at time.Time, after FollowUpCursor) ([]FollowUp, error) {
	var out []FollowUp
	from := encodedInstant(after.Next)
	id := ""
	if after.ID != uuid.Nil {
		id = after.ID.String()
	}
	_, err := r.log.Read(ctx, stale.Query(DomainScope(), true), func(tx *sql.Tx) error {
		var readErr error
		out, readErr = scanFollowUps(ctx, tx, dueFollowUpsStatement, from, encodedInstant(at), from,
			after.Handle, after.Handle, id, MaxDueFollowUps)
		return readErr
	})
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the follow-ups due by %s: %w", at.Format(time.RFC3339), err)
	}
	return out, nil
}

// scanFollowUps is every row statement answers, as many as one answer holds.
func scanFollowUps(ctx context.Context, tx *sql.Tx, statement string, args ...any) ([]FollowUp, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	held := statelog.RowsOf(ctx)
	var out []FollowUp
	for rows.Next() {
		f, scanErr := scanFollowUp(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		if !held.Take(followUpBytes(f)) {
			break
		}
		out = append(out, f)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// followUpBytes is about what a follow-up weighs in an answer: its words, and
// room for its fixed fields.
func followUpBytes(f FollowUp) int {
	return len(f.Task) + len(f.ConversationKey) + len(f.Cron) + len(f.Timezone) + len(f.By) + 512
}
