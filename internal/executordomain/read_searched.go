package executordomain

import (
	"context"
	"database/sql"
	"errors"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// searchedStatement is the conversations, other than one, of a seat's ended
// rows that one harness kept after an instant and that still name a session, a
// row at a time, the newest end first: every row of a conversation is read, and
// the caller keeps its first. KEPT is the later of the capture and the end: a
// session is captured while its turn still runs, and until the turn ends no
// read hands it, so one dated by its capture alone could pass a reader by. The
// rows naming a session are bounded by the seat's session budget, so what the
// read keeps is too; it walks the seat's ended rows in the order the budget's
// release walks them ([endedIdx]).
const searchedStatement = `SELECT conversation_key, captured_at, ended_at
	FROM executor_sessions INDEXED BY ` + endedIdx + `
	WHERE agent_handle = ? AND end_seq IS NOT NULL AND harness = ?
	  AND object IS NOT NULL AND conversation_key <> ? AND max(captured_at, ended_at) > ?
	ORDER BY end_seq DESC`

// SearchedHeads is [Reader.Searched]'s answer: the heads a launch hands its
// run, at most [executorkeep.SearchedMaxSessions]; the turns of the heads past
// them, as many again at most, named cut; and how many conversations past those
// the read did not read the heads of.
type SearchedHeads struct {
	Sessions  []Session
	Cut       []string
	CutUnread int
}

// SearchedRead is the level a launch reads the seat's other sessions at:
// `consistent_prefix`, this node's copy as it stands. A session another node
// kept a moment ago and this copy has not applied is searched by the next
// launch, which asks past the newest one this read handed and never past the
// launch's own instant; no barrier is paid for it, and the read is no
// linearizable one [LinearizableReadsPerSeatDay] counts.
func SearchedRead() statelog.Freshness {
	return statelog.Freshness{Level: statelog.ReadConsistentPrefix}
}

// Searched is the seat's sessions a harness searching its own store is handed
// beside the one a launch of conversationKey continues (internal/executorkeep's
// "A harness searches the seat's other sessions"): the HEAD ([headOf]) of each
// of the seat's other conversations where harness kept it, whoever its turns
// worked for, kept within kept, never conversationKey's own nor a turn twice,
// the newest end first, at most [executorkeep.SearchedMaxSessions], each with
// its media as every read of a row carries them (no summary is loaded). The
// heads past the bound are named cut, up to as many again, and the
// conversations past those counted unread. A conversation whose newest such row
// was kept outside kept is none of these: its harness has no use for it yet, or
// any more. NOR IS ONE WHOSE HEAD SIGHT DOES NOT SHOW, whatever else of it does: what
// the harness is handed it reads whole.
func (r *Reader) Searched(ctx context.Context, handle, conversationKey, harness string,
	kept executorkeep.SearchedKept, sight executorkeep.EmailSight, fresh statelog.Freshness) (SearchedHeads, error) {

	if err := checkSight(sight); err != nil {
		return SearchedHeads{}, err
	}
	if conversationKey == "" {
		return SearchedHeads{}, invalid("a turn with no conversation continues no session beside which to search")
	}
	if err := checkSeat(handle, conversationKey); err != nil {
		return SearchedHeads{}, err
	}
	if harness == "" {
		return SearchedHeads{}, nil
	}
	var out SearchedHeads
	_, err := r.log.Read(ctx, fresh.Query(SeatScope(handle), true), func(tx *sql.Tx) error {
		out = SearchedHeads{}
		keys, keysErr := searchedConversations(ctx, tx, handle, conversationKey, harness, kept)
		if keysErr != nil {
			return keysErr
		}
		seen := map[string]bool{}
		for i, key := range keys {
			if len(out.Cut) == executorkeep.SearchedMaxSessions {
				out.CutUnread = len(keys) - i
				break
			}
			head, headErr := headOf(ctx, tx, handle, key, HeadSight{})
			if headErr != nil {
				return headErr
			}
			// THE HEAD: a conversation another harness heads now is skipped,
			// and one a served turn of the launching conversation heads is
			// that conversation's. Its head may have been kept before a turn
			// that read the conversation earlier was.
			if head == nil || head.Harness != harness || !head.HasObject() ||
				head.ConversationKey == conversationKey || seen[head.Turn] ||
				!kept.Holds(head.CapturedAt, head.EndedAt) || !sight.Shows(head.Turn, head.Emails) {
				continue
			}
			seen[head.Turn] = true
			if len(out.Sessions) < executorkeep.SearchedMaxSessions {
				out.Sessions = append(out.Sessions, *head)
			} else {
				out.Cut = append(out.Cut, head.Turn)
			}
		}
		return withJoined(ctx, tx, out.Sessions)
	})
	if err != nil {
		return SearchedHeads{}, err
	}
	return out, nil
}

// searchedConversations is [searchedStatement]'s conversations, each once, in
// the order their newest row ended: those whose newest one was kept within kept.
func searchedConversations(ctx context.Context, tx *sql.Tx, handle, conversationKey,
	harness string, kept executorkeep.SearchedKept) ([]string, error) {

	rows, err := tx.QueryContext(ctx, searchedStatement, handle, harness, conversationKey,
		store.EncodeTime(kept.After))
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]bool{}
	for rows.Next() {
		var key string
		var captured, ended int64
		if err = rows.Scan(&key, &captured, &ended); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !seen[key] {
			seen[key] = true
			if kept.Holds(store.DecodeTime(captured), store.DecodeTime(ended)) {
				keys = append(keys, key)
			}
		}
	}
	return keys, errors.Join(rows.Err(), rows.Close())
}
