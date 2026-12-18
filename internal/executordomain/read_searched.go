package executordomain

import (
	"context"
	"database/sql"
	"errors"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// searchedStatement is the conversations, other than one, of a seat's ended
// rows that one harness kept and that still name a session, a row at a time,
// the newest end first: every row of a conversation is read, and the caller
// keeps its first. The rows naming a session are bounded by the seat's session
// budget, so what the read keeps is too; it walks the seat's ended rows in the
// order the budget's release walks them ([endedIdx]).
const searchedStatement = `SELECT conversation_key
	FROM executor_sessions INDEXED BY ` + endedIdx + `
	WHERE agent_handle = ? AND end_seq IS NOT NULL AND harness = ?
	  AND object IS NOT NULL AND conversation_key <> ?
	ORDER BY end_seq DESC`

// Searched is the seat's sessions a harness searching its own store is handed
// beside the one a launch of conversationKey continues (internal/executorkeep's
// "A harness searches the seat's other sessions"): the HEAD ([headOf]) of each
// of the seat's other conversations where harness kept it, whoever its turns
// worked for, never conversationKey's own nor a turn twice, the newest end
// first, at most [executorkeep.SearchedMaxSessions], each with its media and
// summary as every read of a row carries them.
func (r *Reader) Searched(ctx context.Context, handle, conversationKey, harness string,
	fresh statelog.Freshness) ([]Session, error) {

	if conversationKey == "" {
		return nil, invalid("a turn with no conversation continues no session beside which to search")
	}
	if err := checkSeat(handle, conversationKey); err != nil {
		return nil, err
	}
	if harness == "" {
		return nil, nil
	}
	var out []Session
	_, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		out = nil
		keys, keysErr := searchedConversations(ctx, tx, handle, conversationKey, harness)
		if keysErr != nil {
			return keysErr
		}
		seen := map[string]bool{}
		for _, key := range keys {
			if len(out) == executorkeep.SearchedMaxSessions {
				break
			}
			head, headErr := headOf(ctx, tx, handle, key)
			if headErr != nil {
				return headErr
			}
			// THE HEAD: a conversation another harness heads now is skipped,
			// and one a served turn of the launching conversation heads is
			// that conversation's.
			if head == nil || head.Harness != harness || !head.HasObject() ||
				head.ConversationKey == conversationKey || seen[head.Turn] {
				continue
			}
			seen[head.Turn] = true
			out = append(out, *head)
		}
		return withJoined(ctx, tx, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// searchedConversations is [searchedStatement]'s conversations, each once, in
// the order their newest row ended.
func searchedConversations(ctx context.Context, tx *sql.Tx, handle, conversationKey,
	harness string) ([]string, error) {

	rows, err := tx.QueryContext(ctx, searchedStatement, handle, harness, conversationKey)
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]bool{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys, errors.Join(rows.Err(), rows.Close())
}
