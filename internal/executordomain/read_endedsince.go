package executordomain

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE TURNS OF A SEAT THAT ENDED WHILE A RUN OF IT WAITED (ADR-0176), which its
// carried-on brief tells: those of the run's conversation, its own or served,
// and those on its work item.

// MaxEndedSince is how many of them [Reader.EndedSince] returns, the newest:
// SIXTEEN, as [MaxEndings]. Each short turn of a busy chat counts, and at some 850
// bytes a turn sixteen fill the brief's section (prompts.MeanwhileMaxBytes, 16,000
// bytes), so the bytes decide how many are told; the rest are counted.
const MaxEndedSince = 16

// EndedSinceAsk is what [Reader.EndedSince] is asked: the seat, the run's
// conversation and work item (either "" for none), and from when.
type EndedSinceAsk struct {
	Handle          string
	ConversationKey string
	WorkItem        string

	// After is the packed position the run's turn first read its
	// conversation at, and At, where that is zero, the instant its run began.
	After int64
	At    time.Time

	// Briefed is the packed position the run's last brief told through, zero
	// where no brief of it told any.
	Briefed int64

	// Seen is which turns the run's own is told of ([HeadSight]). One that it doesn't show is not
	// counted either.
	Seen HeadSight
}

// EndedSince is the turns [Reader.EndedSince] found.
type EndedSince struct {
	// Turns are the newest of them, at most [MaxEndedSince], in the order they
	// ended, and Total how many there are.
	Turns []Session
	Total int

	// Unbriefed is how many of Total ended after the run's last brief
	// ([EndedSinceAsk.Briefed]).
	Unbriefed int

	// Position is the checkpoint the answer was read at.
	Position statelog.Position
}

// The ways a turn is one of them, each its id and its end's position: by its
// conversation, by its item and by a conversation it served, each while its row
// stands and once a later turn's end took it ([keepEnded]). A SEEK EACH, bounded
// below by the position, never one statement with an OR, which the planner reads
// the whole seat for.
const (
	conversationSinceStatement = `
		SELECT turn_id, end_seq FROM executor_sessions INDEXED BY ` + conversationIdx + `
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq > ? AND ended_at > ?`
	workItemSinceStatement = `
		SELECT turn_id, end_seq FROM executor_sessions INDEXED BY ` + workItemIdx + `
		WHERE agent_handle = ? AND work_item = ? AND work_item <> '' AND end_seq > ? AND ended_at > ?`
	servedSinceStatement = `
		SELECT v.turn_id, v.end_seq FROM executor_session_serves AS v INDEXED BY ` + servesLineIdx + `
		CROSS JOIN executor_sessions AS s INDEXED BY ` + sessionKey + `
		WHERE v.agent_handle = ? AND v.conversation_key = ? AND v.end_seq > ?
		  AND s.agent_handle = v.agent_handle AND s.turn_id = v.turn_id AND s.ended_at > ?`

	takenConversationSinceStatement = `
		SELECT turn_id, end_seq FROM executor_ended_turns INDEXED BY ` + endedConversationIdx + `
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq > ? AND ended_at > ?`
	takenItemSinceStatement = `
		SELECT turn_id, end_seq FROM executor_ended_turns INDEXED BY ` + endedItemIdx + `
		WHERE agent_handle = ? AND work_item = ? AND work_item <> '' AND end_seq > ? AND ended_at > ?`
	takenServedSinceStatement = `
		SELECT turn_id, end_seq FROM executor_ended_serves INDEXED BY ` + endedServesLineIdx + `
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq > ? AND ended_at > ?`

	// takenTurnStatement is one ended turn as [keepEnded] keeps it, by its key.
	takenTurnStatement = `
		SELECT conversation_key, end_seq, ended_at, outcome, delivered, ending, ask_excerpt, work_item,
		       worked_for_kind, worked_for, worked_for_words, emails
		FROM executor_ended_turns INDEXED BY ` + endedTurnKey + ` WHERE agent_handle = ? AND turn_id = ?`

	// emailsStatement and takenEmailsStatement are what one of them holds of its agent's emails and whom it
	// worked for with whose words, on its row and once a later turn's end took that.
	emailsStatement = `
		SELECT emails, worked_for_kind, worked_for, worked_for_words
		FROM executor_sessions INDEXED BY ` + sessionKey + ` WHERE agent_handle = ? AND turn_id = ?`
	takenEmailsStatement = `
		SELECT emails, worked_for_kind, worked_for, worked_for_words
		FROM executor_ended_turns INDEXED BY ` + endedTurnKey + ` WHERE agent_handle = ? AND turn_id = ?`
)

// EndedSince reads the seat's turns that ended after ask's mark in its
// conversation or on its work item, each once, in one transaction, at the level
// fresh asks for. EACH OF SEVERAL IN A ROW: one whose row a later turn's end took
// is told as [keepEnded] kept it, without its session.
func (r *Reader) EndedSince(ctx context.Context, ask EndedSinceAsk,
	fresh statelog.Freshness) (EndedSince, error) {

	if err := checkSeat(ask.Handle, ask.ConversationKey); err != nil {
		return EndedSince{}, err
	}
	if err := checkSight(ask.Seen.Emails); err != nil {
		return EndedSince{}, err
	}
	var at int64
	if ask.After == 0 && !ask.At.IsZero() {
		at = store.EncodeTime(ask.At)
	}
	var out EndedSince
	answer, err := r.log.Read(ctx, fresh.Query(SeatScope(ask.Handle), false), func(tx *sql.Tx) error {
		out = EndedSince{}
		ended := map[string]int64{}
		for _, way := range []struct{ statement, key string }{
			{conversationSinceStatement, ask.ConversationKey},
			{servedSinceStatement, ask.ConversationKey},
			{workItemSinceStatement, ask.WorkItem},
			{takenConversationSinceStatement, ask.ConversationKey},
			{takenServedSinceStatement, ask.ConversationKey},
			{takenItemSinceStatement, ask.WorkItem},
		} {
			if way.key == "" {
				continue
			}
			if err := endedInto(ctx, tx, ended, way.statement, ask.Handle, way.key, ask.After, at); err != nil {
				return fmt.Errorf("executordomain: read %s's turns ended since: %w", ask.Handle, err)
			}
		}
		turns := make([]string, 0, len(ended))
		for turn, seq := range ended {
			shown, err := shows(ctx, tx, ask.Seen, ask.Handle, turn)
			if err != nil {
				return err
			}
			if !shown {
				continue
			}
			turns = append(turns, turn)
			if seq > ask.Briefed {
				out.Unbriefed++
			}
		}
		slices.SortFunc(turns, func(a, b string) int { return cmp.Compare(ended[a], ended[b]) })
		out.Total = len(turns)
		for _, turn := range turns[max(0, len(turns)-MaxEndedSince):] {
			s, err := oneSession(ctx, tx, sessionStatement, ask.Handle, turn)
			if err == nil && s == nil {
				s, err = takenTurn(ctx, tx, ask.Handle, turn)
			}
			if err != nil {
				return err
			}
			if s == nil {
				return fmt.Errorf("executordomain: %s's turn %s is kept as served and on no row", ask.Handle, turn)
			}
			out.Turns = append(out.Turns, *s)
		}
		return withJoined(ctx, tx, out.Turns)
	})
	if err != nil {
		return EndedSince{}, err
	}
	out.Position = answer.Position
	return out, nil
}

// takenTurn is handle's turn as [keepEnded] kept it once a later turn's end took its
// row: a [Session] of how it ended alone, nil where none is kept.
func takenTurn(ctx context.Context, tx *sql.Tx, handle, turn string) (*Session, error) {
	var (
		endSeq, endedAt int64
		outcome, ending string
		worked          executorkeep.WorkedFor
		delivered       int
	)
	s := &Session{Handle: handle, Turn: turn, Ending: &executorkeep.Ending{}}
	err := tx.QueryRowContext(ctx, takenTurnStatement, handle, turn).Scan(&s.ConversationKey, &endSeq, &endedAt,
		&outcome, &delivered, &ending, &s.AskExcerpt, &s.WorkItem, &worked.Kind, &worked.Name, &worked.WordsOf, &s.Emails)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("executordomain: read how %s's turn %s ended: %w", handle, turn, err)
	}
	if err = json.Unmarshal([]byte(ending), s.Ending); err != nil {
		return nil, fmt.Errorf("executordomain: %s's turn %s's ending: %w", handle, turn, err)
	}
	s.Ending.Outcome, s.Ending.Delivered = executorkeep.ReadOutcome(outcome), delivered == 1
	s.EndedAt, s.EndedAtPosition = store.DecodeTime(endedAt), statelog.Unpack(Domain{}.Stream().Name, endSeq)
	if worked.Kind != "" {
		s.WorkedFor = &worked
	}
	return s, nil
}

// shows reports whether seen shows handle's ended turn, whose row stands or was taken. One that is on
// neither is shown: that the seat has it nowhere is its reader's to say.
func shows(ctx context.Context, tx *sql.Tx, seen HeadSight, handle, turn string) (bool, error) {
	for _, statement := range []string{emailsStatement, takenEmailsStatement} {
		var (
			held   executorkeep.EmailHeld
			worked executorkeep.WorkedFor
		)
		err := tx.QueryRowContext(ctx, statement, handle, turn).Scan(&held, &worked.Kind, &worked.Name, &worked.WordsOf)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return false, fmt.Errorf("executordomain: read what %s's turn %s holds of emails: %w", handle, turn, err)
		}
		return seen.Shows(turn, held, &worked), nil
	}
	return true, nil
}

// takenOf is the [TakenError] of handle's turn, nil where the seat keeps nothing
// of its end, or keeps one that sight doesn't show.
func takenOf(ctx context.Context, tx *sql.Tx, handle, turn string, sight executorkeep.EmailSight) (*TakenError, error) {
	s, err := takenTurn(ctx, tx, handle, turn)
	if err != nil || s == nil || !sight.Shows(turn, s.Emails) {
		return nil, err
	}
	out := &TakenError{Handle: handle, Turn: turn, Ending: *s.Ending, Emails: s.Emails}
	head, err := headOf(ctx, tx, handle, s.ConversationKey, HeadSight{})
	if err == nil && head != nil && sight.Shows(head.Turn, head.Emails) {
		out.CarriedIn = head.Turn
	}
	return out, err
}

// endedInto adds the turns statement answers to ended, each with its end's
// position.
func endedInto(ctx context.Context, tx *sql.Tx, ended map[string]int64, statement string, args ...any) error {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			turn string
			seq  int64
		)
		if err = rows.Scan(&turn, &seq); err != nil {
			return errors.Join(err, rows.Close())
		}
		ended[turn] = seq
	}
	return errors.Join(rows.Err(), rows.Close())
}
