package executordomain

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE TURNS OF A SEAT THAT ENDED WHILE A RUN OF IT WAITED (ADR-0176), which its
// carried-on brief tells: those of the run's conversation, its own or served,
// and those on its work item.

// MaxEndedSince is how many of them [Reader.EndedSince] returns, the newest:
// EIGHT, a brief's section a run reads whole at a few hundred bytes a turn; the
// rest are counted, each readable with the seat's own session tools.
const MaxEndedSince = 8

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

	// Except are turns told to the run some other way: the run it waited for.
	Except []string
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

// The three ways a turn is one of them, each its id and its end's position. A
// SEEK EACH, bounded below by the position, never one statement with an OR,
// which the planner reads the whole seat for.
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
)

// EndedSince reads the seat's turns that ended after ask's mark in its
// conversation or on its work item, each once, in one transaction, at the level
// fresh asks for. A turn a later one of its conversation absorbed has no row
// and is not among them: the later turn carried on from it (package doc).
func (r *Reader) EndedSince(ctx context.Context, ask EndedSinceAsk,
	fresh statelog.Freshness) (EndedSince, error) {

	if err := checkSeat(ask.Handle, ask.ConversationKey); err != nil {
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
		} {
			if way.key == "" {
				continue
			}
			if err := endedInto(ctx, tx, ended, way.statement, ask.Handle, way.key, ask.After, at); err != nil {
				return fmt.Errorf("executordomain: read %s's turns ended since: %w", ask.Handle, err)
			}
		}
		for _, turn := range ask.Except {
			delete(ended, turn)
		}
		turns := make([]string, 0, len(ended))
		for turn, seq := range ended {
			turns = append(turns, turn)
			if seq > ask.Briefed {
				out.Unbriefed++
			}
		}
		slices.SortFunc(turns, func(a, b string) int { return cmp.Compare(ended[a], ended[b]) })
		out.Total = len(turns)
		for _, turn := range turns[max(0, len(turns)-MaxEndedSince):] {
			s, err := oneSession(ctx, tx, sessionStatement, ask.Handle, turn)
			if err != nil {
				return err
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
