package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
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
		out, readErr = scanFollowUps(ctx, tx, statelog.RowsOf(ctx), seatFollowUpsStatement, handle)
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
		out, readErr = scanFollowUps(ctx, tx, statelog.RowsOf(ctx), dueFollowUpsStatement, from, encodedInstant(at), from,
			after.Handle, after.Handle, id, MaxDueFollowUps)
		return readErr
	})
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the follow-ups due by %s: %w", at.Format(time.RFC3339), err)
	}
	return out, nil
}

// MaxFollowUpsWorkingFor is the most follow-ups one page of those working for
// one seat answers: more than six seats at their cap working for one person,
// so a person's page is almost always the only one.
const MaxFollowUpsWorkingFor = 64

// FollowUpsPage is one page of the follow-ups working for one seat, and Next
// the cursor of the page after it, "" on the last.
type FollowUpsPage struct {
	FollowUps []FollowUp
	Next      string
}

// FollowUpsWorkingFor reads one page of every seat's pending follow-ups that
// work for seat (a [types.WorkingForSeat] naming it), by seat then id, after
// cursor ("" for the first), at the level fresh asks for: what a person reads
// of the follow-ups agents keep for them, one read across every seat rather
// than one a seat. At most [MaxFollowUpsWorkingFor] and as many as one answer
// holds ([statelog.RowsOf]); a caller pages on Next. An answer that may be
// missing one is [ErrIncomplete].
func (r *Reader) FollowUpsWorkingFor(ctx context.Context, seat, cursor string,
	fresh statelog.Freshness) (FollowUpsPage, error) {

	if err := checkSeat(seat, ""); err != nil {
		return FollowUpsPage{}, err
	}
	handle, id, err := parseFollowUpCursor(cursor)
	if err != nil {
		return FollowUpsPage{}, err
	}
	var out FollowUpsPage
	answer, err := r.log.Read(ctx, fresh.Query(DomainScope(), true), func(tx *sql.Tx) error {
		out = FollowUpsPage{}
		held := statelog.RowsOf(ctx)
		read, readErr := scanFollowUps(ctx, tx, held, workingForStatement, seat, handle, handle, id,
			MaxFollowUpsWorkingFor+1)
		if readErr != nil {
			return readErr
		}
		// A PAGE CUT SHORT BY ITS BYTES goes on from its last kept row, as a
		// full one does.
		out.FollowUps = read
		if len(read) > MaxFollowUpsWorkingFor || len(read) > 0 && held.Cut() {
			out.FollowUps = read[:min(len(read), MaxFollowUpsWorkingFor)]
			last := out.FollowUps[len(out.FollowUps)-1]
			out.Next = last.Handle + "/" + last.ID.String()
		}
		return nil
	})
	switch {
	case err != nil:
		return FollowUpsPage{}, fmt.Errorf("executordomain: read the follow-ups working for %s: %w", seat, err)
	case !answer.Complete:
		return FollowUpsPage{}, fmt.Errorf("%w: read the follow-ups working for %s", ErrIncomplete, seat)
	}
	return out, nil
}

// parseFollowUpCursor reads a page cursor of [Reader.FollowUpsWorkingFor]: the
// seat and the id of the previous page's last row, or neither for the first.
func parseFollowUpCursor(cursor string) (handle, id string, err error) {
	if cursor == "" {
		return "", "", nil
	}
	handle, raw, found := strings.Cut(cursor, "/")
	parsed, parseErr := uuid.Parse(raw)
	if !found || !iam.ValidSeatHandle(handle) || parseErr != nil || parsed.String() != raw {
		return "", "", invalid("the cursor %q is not one a page of follow-ups handed out", cursor)
	}
	return handle, raw, nil
}

// scanFollowUps is every row statement answers, as many as held keeps.
func scanFollowUps(ctx context.Context, tx *sql.Tx, held *statelog.RowBytes, statement string,
	args ...any) ([]FollowUp, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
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
	size := len(f.Task) + len(f.ConversationKey) + len(f.Cron) + len(f.Timezone) + len(f.By) + 512 +
		len(f.Asked.Order) + len(f.Asked.Proposed)
	if f.WorkItem != nil {
		size += len(f.WorkItem.ID) + len(f.WorkItem.Key) + len(f.WorkItem.Project)
	}
	return size
}
