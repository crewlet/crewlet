package executordomain

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// MeetSight is which of a seat's ended sessions a turn of that seat goes on with that a meet starts. IT THEN HAS ALL
// THAT STANDS IN THE SESSION. In the meet's own conversation that is what any turn has that starts there. In another
// one it is only what the meet's work may have: no email that this work may not see, and nothing from work that came
// with other words from outside the company. In an email's conversation it goes on with none, since a turn there sees
// that email whoever it is for (internal/agent/builtin's EmailSightOf).
type MeetSight struct {
	// Own is the meet's own conversation, which There bounds, and Elsewhere every other one but an email's.
	Own       string
	There     HeadSight
	Elsewhere HeadSight
}

// in is the bound in conversation, false where the turn goes on with nothing.
func (m MeetSight) in(conversation string) (HeadSight, bool) {
	if conversation == m.Own {
		return m.There, conversation != ""
	}
	return m.Elsewhere, conversation != "" && !types.InEmail(conversation)
}

// GoesOn reports whether the turn goes on with the session that turn left in conversation, which holds emails and
// whose work was for worked, nil where its end could not say.
func (m MeetSight) GoesOn(conversation, turn string, emails executorkeep.EmailHeld, worked *executorkeep.WorkedFor) bool {
	seen, may := m.in(conversation)
	return may && seen.Shows(turn, emails, worked)
}

// meetsSQL is [MeetSight.GoesOn] over a turn's row, and [MeetSight.args] what it is asked with.
var meetsSQL = `conversation_key <> '' AND ((conversation_key = ? AND ` + goesOnSQL("") + `)
	    OR (conversation_key <> ? AND ` + goesOnSQL("") + `
	        AND substr(conversation_key, 1, ` + strconv.Itoa(len(types.EmailSource)+1) + `) <> '` + types.EmailSource + `:'))`

func (m MeetSight) args() []any {
	return append(append(append([]any{m.Own}, m.There.args()...), m.Own), m.Elsewhere.args()...)
}

// SessionsForAsk is what a meet asks of the sessions that Handle's seat has ended ([Reader.SessionsFor]).
type SessionsForAsk struct {
	Handle string
	Sight  MeetSight

	// Item is the work item that each is charged to, "" for any of which something can be told: its item, or what was
	// asked. That is told only to a run for the very same person, whom Works names, and never of a session that holds
	// an email.
	Item  string
	Works executorkeep.WorkedFor

	// Limit is the most sessions answered, at most [MaxPageSize].
	Limit int
}

// sessionsForStatement is a seat's rows after a cursor that such a meet may be about, the latest begun first. EACH
// BOUND STANDS BEFORE THE LIMIT: an agent that answers email ends its turns in a conversation for every thread, so a
// page of all its rows can hold none that a meet goes on with.
var sessionsForStatement = `SELECT ` + sessionColumns + `, first_seq
	FROM executor_sessions INDEXED BY ` + seatIdx + `
	WHERE agent_handle = ? AND first_seq < ? AND end_seq IS NOT NULL AND object IS NOT NULL AND ` + meetsSQL + `
	  AND ((? <> '' AND work_item = ?) OR (? = '' AND (work_item <> '' OR (emails = '' AND ask_excerpt <> ''
	    AND ((worked_for <> '' AND worked_for = ? AND worked_for_kind = ?) OR (? = 1 AND worked_for_kind = '` +
	string(executorkeep.WorkedForOwn) + `'))))))
	ORDER BY first_seq DESC LIMIT ?`

// sessionsForArgs is what [sessionsForStatement] is asked with.
func sessionsForArgs(ask SessionsForAsk, after int64) []any {
	theirs := 0 // whether the run works for the seat itself, as the seat's own work does
	if ask.Works.Kind == executorkeep.WorkedForSeat && ask.Works.Name == ask.Handle {
		theirs = 1
	}
	args := append([]any{ask.Handle, after}, ask.Sight.args()...)
	return append(args, ask.Item, ask.Item, ask.Item, ask.Works.Name, string(ask.Works.Kind), theirs, MaxPageSize)
}

// SessionsFor is the sessions that ask's meet may be about, the latest begun first: of each conversation the one that a
// turn which the meet starts there goes on with, where a session is kept.
func (r *Reader) SessionsFor(ctx context.Context, ask SessionsForAsk, fresh statelog.Freshness) ([]Session, error) {
	if err := checkSeat(ask.Handle, ask.Sight.Own); err != nil {
		return nil, err
	}
	for _, seen := range []HeadSight{ask.Sight.There, ask.Sight.Elsewhere} {
		if err := checkSight(seen.Emails); err != nil {
			return nil, err
		}
	}
	limit := min(max(ask.Limit, 1), MaxPageSize)
	var out []Session
	_, err := r.log.Read(ctx, fresh.Query(SeatScope(ask.Handle), true), func(tx *sql.Tx) error {
		out = nil
		held := statelog.RowsOf(ctx)
		for after := int64(pastEveryRow); ; {
			read, begun, err := sessionsBegun(ctx, tx, sessionsForStatement, sessionsForArgs(ask, after)...)
			if err != nil {
				return err
			}
			for _, s := range read {
				// THE ONE THAT ITS CONVERSATION GOES ON WITH, as the turn will read it: a row beside that is told of alone.
				seen, _ := ask.Sight.in(s.ConversationKey)
				head, err := headOf(ctx, tx, ask.Handle, s.ConversationKey, seen)
				if err != nil {
					return err
				}
				if head == nil || head.Turn != s.Turn {
					continue
				}
				if !held.TakeEncoded(s) {
					return nil
				}
				if out = append(out, s); len(out) == limit {
					return nil
				}
			}
			if len(read) < MaxPageSize {
				return nil
			}
			after = begun[len(begun)-1]
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// sessionsBegun is the rows that statement selects, each with the position it began at, which it names last.
func sessionsBegun(ctx context.Context, tx *sql.Tx, statement string, args ...any) (read []Session, begun []int64,
	err error) {

	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var first int64
		s, scanErr := scanSession(trailing{rows, &first})
		if scanErr != nil {
			_ = rows.Close()
			return nil, nil, scanErr
		}
		read, begun = append(read, s), append(begun, first)
	}
	return read, begun, errors.Join(rows.Err(), rows.Close())
}
