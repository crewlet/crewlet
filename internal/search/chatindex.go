package search

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textindex"
	"github.com/crewlet/crewlet/internal/toolname"
)

// The chat corpus's own keyword index, and why it is not the knowledge base's.
//
// Chat is NOT IN THE KNOWLEDGE CORPUS (ADR-0071). Like [TaskSource], which skips
// a work item's comment thread, a conversation ABOUT a thing would let one busy
// item outrank concise ones.
//
// [Indexer] LAPS its sources by id: wrong for millions of mostly-immutable
// documents. This walks FORWARD ONLY over `chat_messages.version`, the packed
// log position of a row's last change, from a durable watermark. What it cannot
// see is on [ChatIndexer].

// ChatIndexBatch is how many messages one index transaction carries.
//
// TWO HUNDRED and FIFTY, against the knowledge indexer's twenty, and the
// difference is the document: a page is kilobytes and a message is a sentence,
// so the per-row cost here is dominated by the transaction rather than by
// tokenising. Two hundred and fifty messages is roughly a busy channel's
// half-hour, which keeps a batch inside the node's own writer for a short
// enough time that an applier is never visibly behind one.
const ChatIndexBatch = 250

// ChatPruneFollowChannels is how many rooms one sweep's prune follower visits.
//
// SIXTY-FOUR, and the rotation is what bounds it: a visit is two index seeks —
// the oldest document this index holds for the room and the oldest message the
// room still has — so a sweep reads at most 128 rows to decide, and a company
// with a thousand rooms holding messages comes round in sixteen sweeps, about
// half a minute of idle ticks. The prune duty it follows publishes once an
// hour, so a room is caught up long before the next prune lands in it, and in
// between a search skips every pruned hit at hydration anyway.
const ChatPruneFollowChannels = 64

// chatSlotBits is how far a document's number is shifted in its postings' slots, so
// that one document's postings are one range of the table's key.
const chatSlotBits = 16

// ChatDocTermSlots is how many words one message's postings have room for, more
// than the longest message can hold.
const ChatDocTermSlots = 1 << chatSlotBits

// A chatKey is a document as a search holds it: its room's number and its own in
// one, which is all a look-up in a word's list asks.
type chatKey int64

// chatDocBits is how many bits of a key are the document's number: four billion
// messages, hundreds of years at the declared census. The look-up's statement
// spells it ([chatLookUpStatement]).
const chatDocBits = 32

func newChatKey(room, doc int64) chatKey { return chatKey(room<<chatDocBits | doc) }

// doc is the document's number.
func (k chatKey) doc() int64 { return int64(k) & (1<<chatDocBits - 1) }

// ChatIndexer maintains the inverted list over a company's chat.
//
// A VANISHED row is never silent. The retention prune is followed ROOM BY ROOM,
// comparing the oldest document held with the room's oldest message, so work is
// bounded by what was pruned. A compliance erase leaves a marker, walked
// FORWARD from its own watermark. A REPLACED estate is seen from the FILE: a
// join names its copy with a fresh [statelog.EstateInstance], every sweep
// compares it, and the index starts over a batch at a time. Per-room counts
// (`chat_index_rooms`, `chat_index_terms`) move by each write's DIFFERENCE:
// TestTheMaintainedStatisticsAreTheCountedOnes.
type ChatIndexer struct {
	// db is this node's own estate, where the index is kept, and estate the
	// replicated estate whose messages it indexes — read only, because the
	// messages are an applier's rows and the index is not. The same split
	// [Indexer] keeps, for the same reason: this is a reader that CROSSES THE
	// ESTATE BOUNDARY, so every comparison is a batch from each side rather
	// than a JOIN.
	db     *store.DB
	estate store.ReplicatedReader

	// pruneCursor is the number of the last room the prune follower's rotation
	// visited.
	//
	// IN MEMORY, for [Indexer]'s reason about its own cursors: losing it
	// costs one extra rotation over rooms that are already caught up, and a
	// durable cursor would be a second piece of state to keep in step with
	// an index that is itself rebuildable. UNGUARDED because
	// [ChatIndexer.Run] is ONE loop and every sweep runs inside it.
	pruneCursor int64

	// rebuild is a request, from whichever goroutine noticed the estate was
	// replaced, that the next sweep start over. A FLAG THE LOOP HONOURS
	// rather than a reset done where it is noticed: a reset racing a sweep
	// that had read the old watermark would have that sweep's write raise it
	// back past every row the reset meant to re-read. The loop turns it into
	// the DURABLE mark the drop works from (`chat_index_state.rebuilding`),
	// so a process that stops halfway through a drop finishes it on its next
	// start rather than resuming a walk over an index it half emptied.
	rebuild atomic.Bool

	// scan is how many of a word's postings a search reads: [maxChatPostings],
	// or a test's.
	scan int64

	// uses is whether the company uses Chatlet ([ChatIndexer.WithUse]); nil where
	// every sweep walks.
	uses func() bool
}

// NewChatIndexer builds one over this node's own store and the replicated
// estate beside it — handed in by the runtime, like [NewIndexer]'s, because
// nothing outside it reaches the estate through the node's own handle.
func NewChatIndexer(db *store.DB, estate store.ReplicatedReader) *ChatIndexer {
	return &ChatIndexer{db: db, estate: estate, scan: maxChatPostings}
}

// WithUse has this index walk the transcript only while uses says that the
// company uses Chatlet, asked at every sweep for [Indexer.WithUse]'s reason. A
// rebuild asked for meanwhile stands, and the first sweep after begins it.
// Called once, before [ChatIndexer.Run].
func (x *ChatIndexer) WithUse(uses func() bool) *ChatIndexer {
	x.uses = uses
	return x
}

// RequestRebuild asks the index to drop everything it holds and walk the
// transcript again from its start.
//
// FOR A REPLACED ESTATE, the one change a forward walk cannot see: an adoption
// puts a donor's rows in place, and rows below the watermark are never read
// again, so documents from a WRONG copy would answer searches indefinitely.
// Search is partial until the walk catches up; [ChatIndexer.Ready] says so.
//
// THE NUDGE, NOT THE GUARANTEE. The request is in memory and a stop loses it;
// what survives is the estate's instance, which every sweep compares
// ([ChatIndexer.Sweep]). This call only makes the index stop answering as
// caught up from the instant the engine knows.
func (x *ChatIndexer) RequestRebuild() { x.rebuild.Store(true) }

// Ready reports whether a search is answered over every message this node
// holds, not just the part the walk has reached.
//
// MEASURED, NEVER REMEMBERED: the durable watermarks against the transcript,
// read now. No `chat_messages` row past the walk's, no `chat_deletions` marker
// past the erase walk's, no drop under way, the index built from this estate's
// copy; a flag set once would call every later search caught up. A STANDING
// REBUILD REQUEST IS NOT READY from the instant it is made. The prune follower
// has no watermark and is not measured: a search skips a hit gone from the
// transcript. THREE-VALUED: an error is "could not tell".
func (x *ChatIndexer) Ready(ctx context.Context) (bool, error) {
	if x == nil || x.rebuild.Load() {
		return false, nil
	}
	state, err := x.indexState(ctx)
	if err != nil {
		return false, err
	}
	if state.rebuilding {
		return false, nil
	}
	var (
		instance string
		behind   bool
	)
	err = x.estate.Read(ctx, func(tx *sql.Tx) error {
		var readErr error
		if instance, readErr = statelog.EstateInstance(ctx, tx); readErr != nil {
			return readErr
		}
		behind = false
		for _, past := range []struct {
			statement string
			through   int64
		}{
			{chatPastWatermarkStatement, state.through},
			{chatPastErasedStatement, state.erased},
		} {
			var one int
			switch scanErr := tx.QueryRowContext(ctx, past.statement, past.through).Scan(&one); {
			case errors.Is(scanErr, sql.ErrNoRows):
			case scanErr != nil:
				return scanErr
			default:
				behind = true
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("search: read how far the chat transcript "+
			"reaches: %w", err)
	}
	return state.builtFrom == instance && !behind, nil
}

// chatDoc is one message on its way into the index.
type chatDoc struct {
	id        string
	channelID string
	author    string
	body      string
	createdAt int64
	version   int64
	deleted   bool
}

// Sweep advances the index by at most one batch of each walk and one prune
// rotation step (while a rebuild drops the index, one batch of that drop only)
// and reports how much it did: rows walked, markers followed, documents a
// prune took and documents a rebuild dropped.
//
// ONE BATCH PER CALL, not a loop to exhaustion: the caller owns the cadence,
// and neither a backfill nor a drop (tens of millions of postings at a year of
// chat) holds this node's only writer. A zero with no error means both walks
// are caught up, no drop is under way and this rotation step found nothing
// pruned, or that the company does not use Chatlet ([ChatIndexer.WithUse]). A
// followed marker and a walked row count whatever they changed: a backlog of
// erasures for messages never indexed is work to come straight back for.
func (x *ChatIndexer) Sweep(ctx context.Context, now time.Time) (int, error) {
	if x.uses != nil && !x.uses() {
		return 0, nil
	}
	// WHICH COPY OF THE ESTATE THIS IS, read before anything is decided, so
	// a rebuild begun below records the copy it will walk.
	instance, err := x.estateInstance(ctx)
	if err != nil {
		return 0, err
	}
	if x.rebuild.Load() {
		if beginErr := x.beginRebuild(ctx, now, "requested"); beginErr != nil {
			// THE REQUEST STANDS until its mark commits: dropped with
			// the failure, it would leave the replaced estate's rows
			// unread for good.
			return 0, beginErr
		}
		// THE REQUEST IS TAKEN ONCE ITS MARK COMMITS, and not before, so
		// no instant between the two reads as ready ([ChatIndexer.Ready]):
		// the flag answers until the durable mark does. A request made
		// while the mark was committing is answered by the same rebuild,
		// whose drop has not begun.
		x.rebuild.Store(false)
	}
	state, err := x.indexState(ctx)
	if err != nil {
		return 0, err
	}
	// THE ESTATE WAS REPLACED SINCE THIS INDEX BEGAN, whether or not the
	// process that replaced it lived to say so. Not asked while a drop is
	// under way: whatever the estate is called by the time it ends, the walk
	// that follows starts from nothing and records the copy it starts on.
	if !state.rebuilding && state.builtFrom != instance {
		if state.rebuilding, err = x.followInstance(ctx, now, state, instance); err != nil {
			return 0, err
		}
	}
	if state.rebuilding {
		return x.dropStep(ctx, now)
	}
	pruned, err := x.followPrunes(ctx)
	if err != nil {
		return 0, err
	}
	followed, err := x.followErasures(ctx, now)
	if err != nil {
		return pruned, err
	}
	walked, err := x.advance(ctx, now)
	return pruned + followed + walked, err
}

// The statements the index's walks and writes issue, named so the plan gate
// explains these rather than copies of them
// (TestEveryChatIndexServesARegisteredQuery).
const (
	// chatChangedReachStatement is how far the next transcript batch
	// reaches: the position of the last of the next [ChatIndexBatch] rows
	// past the watermark, on the transcript's own watermark index.
	chatChangedReachStatement = `
		SELECT MAX(version) FROM (
		    SELECT version FROM chat_messages
		     WHERE version > ? ORDER BY version LIMIT ?)`

	// chatChangedRowsStatement reads that batch WHOLE: every row past the
	// watermark up to the position it reaches. A ROOM EVENT is read as a
	// row the index holds no document for, as a tombstone is: it is the
	// room's own change rather than anything said there, and an empty
	// document would count toward its room's statistics with no word to
	// match.
	chatChangedRowsStatement = `
		SELECT id, channel_id, author_handle, body, created_at, version,
		       deleted_at IS NOT NULL OR event <> ''
		  FROM chat_messages
		 WHERE version > ? AND version <= ?
		 ORDER BY version`

	// chatErasedReachStatement and chatErasedRowsStatement are the same
	// pair over the erase markers' positions.
	chatErasedReachStatement = `
		SELECT MAX(version) FROM (
		    SELECT version FROM chat_deletions
		     WHERE version > ? ORDER BY version LIMIT ?)`
	chatErasedRowsStatement = `
		SELECT message_id FROM chat_deletions
		 WHERE version > ? AND version <= ?
		 ORDER BY version`

	// chatLiveOldestStatement is the oldest message one room's transcript
	// still holds, on the retention prune's own index.
	chatLiveOldestStatement = `
		SELECT created_at FROM chat_messages
		 WHERE channel_id = ? ORDER BY created_at LIMIT 1`

	// chatHeldOldestStatement is the oldest document this index holds for
	// one room.
	chatHeldOldestStatement = `
		SELECT created_at FROM chat_docs
		 WHERE room = ? ORDER BY created_at LIMIT 1`

	// chatPastWatermarkStatement and chatPastErasedStatement ask whether
	// the transcript, or its erase markers, hold a row past a watermark —
	// what [ChatIndexer.Ready] asks of the index's two. A SEEK to the
	// watermark on the index the walk drives on, answered by its first row:
	// `MAX(version)` is the same question and this planner answers it with a
	// walk of the whole index, on every search.
	chatPastWatermarkStatement = `SELECT 1 FROM chat_messages WHERE version > ? LIMIT 1`
	chatPastErasedStatement    = `SELECT 1 FROM chat_deletions WHERE version > ? LIMIT 1`

	// chatRoomRotationStatement is the next step of the prune follower's
	// rotation over the rooms this index holds documents for.
	chatRoomRotationStatement = `
		SELECT room, channel_id FROM chat_index_rooms
		 WHERE room > ? ORDER BY room LIMIT ?`

	// chatHeldDocStatement is the document the index holds for one message,
	// chatPrunedDocsStatement the oldest of a room's posted before an instant,
	// and chatDropBatchStatement the next a rebuild drops: each as
	// [heldChatDocs] reads them.
	chatHeldDocStatement = `
		SELECT doc, room, speaker, length FROM chat_docs WHERE id = ?`
	chatPrunedDocsStatement = `
		SELECT doc, room, speaker, length FROM chat_docs
		 WHERE room = ? AND created_at < ? ORDER BY created_at LIMIT ?`
	chatDropBatchStatement = `
		SELECT doc, room, speaker, length FROM chat_docs
		 WHERE doc > 0 ORDER BY doc LIMIT ?`

	// chatClearPostingsStatement drops one document's postings, by its slots,
	// and says which terms they were, which a re-index or a removal takes out
	// of its room's counts.
	chatClearPostingsStatement = `
		DELETE FROM chat_postings WHERE slot >= ? AND slot < ? RETURNING term`

	chatRemoveDocStatement = `DELETE FROM chat_docs WHERE doc = ?`
	chatDocInsertStatement = `
		INSERT INTO chat_docs (doc, id, room, speaker, length, created_at, newest)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	chatDocRewriteStatement = `
		UPDATE chat_docs SET room = ?, speaker = ?, length = ? WHERE doc = ?`

	// chatLastDocStatement is the highest number given to a document, and when
	// the newest message up to there was posted.
	chatLastDocStatement = `
		SELECT doc, newest FROM chat_docs WHERE doc > 0 ORDER BY doc DESC LIMIT 1`

	// The number a room and a speaker are filed under, the filing of one the
	// index has not met, and what a batch moves in each one's statistics.
	chatRoomNumberStatement = `SELECT room FROM chat_index_rooms WHERE channel_id = ?`
	chatFileRoomStatement   = `
		INSERT INTO chat_index_rooms (channel_id, docs, tokens) VALUES (?, 0, 0) RETURNING room`
	chatMoveRoomStatement = `
		UPDATE chat_index_rooms SET docs = docs + ?, tokens = tokens + ? WHERE room = ?`
	chatSpeakerNumberStatement = `SELECT speaker FROM chat_index_speakers WHERE handle = ?`
	chatFileSpeakerStatement   = `
		INSERT INTO chat_index_speakers (handle) VALUES (?) RETURNING speaker`

	// chatForgetRoomStatement forgets a room whose documents are all gone,
	// chatForgetWriterStatement that a speaker wrote in a room once none of theirs
	// is left there, and chatForgetSpeakerStatement one left in no room.
	chatForgetRoomStatement   = `DELETE FROM chat_index_rooms WHERE room = ? AND docs <= 0`
	chatForgetWriterStatement = `
		DELETE FROM chat_index_writers WHERE speaker = ? AND room = ? AND docs <= 0`
	chatForgetSpeakerStatement = `
		DELETE FROM chat_index_speakers WHERE speaker = ?
		   AND NOT EXISTS (SELECT 1 FROM chat_index_writers AS w WHERE w.speaker = chat_index_speakers.speaker)`

	// chatWatermarkStatement and chatErasedThroughStatement read the two
	// walks' positions, and chatStateStatement the whole row: which copy of
	// the estate the index was built from, both positions and whether a
	// rebuild is dropping it.
	chatWatermarkStatement     = `SELECT through_rev FROM chat_index_state WHERE id = 1`
	chatErasedThroughStatement = `SELECT erased_through FROM chat_index_state WHERE id = 1`
	chatStateStatement         = `
		SELECT built_from, through_rev, erased_through, rebuilding
		  FROM chat_index_state WHERE id = 1`

	// chatAdvanceWatermarkStatement and chatAdvanceErasedStatement move the
	// two walks' positions, never backwards.
	chatAdvanceWatermarkStatement = `
		UPDATE chat_index_state
		   SET through_rev = MAX(through_rev, ?), updated_at = ?
		 WHERE id = 1`
	chatAdvanceErasedStatement = `
		UPDATE chat_index_state
		   SET erased_through = MAX(erased_through, ?), updated_at = ?
		 WHERE id = 1`

	// chatBeginRebuildStatement is a rebuild's durable mark: both walks back
	// at the transcript's start, and the drop under way. ONE STATEMENT, so a
	// process that stops after it finds both halves on its next start and
	// one that stops before it finds neither.
	chatBeginRebuildStatement = `
		UPDATE chat_index_state
		   SET rebuilding = 1, through_rev = 0, erased_through = 0, updated_at = ?
		 WHERE id = 1`

	// chatRecordInstanceStatement names the copy an index that has indexed
	// NOTHING is about to be built from — a fresh node's, or one whose
	// rebuild's drop has just ended — and it is the ONE writer of
	// `built_from`, so what the column names is always the copy the walk
	// began on. Conditional on the row being that index, so it can never
	// stand in for the rebuild an index that holds documents owes.
	chatRecordInstanceStatement = `
		UPDATE chat_index_state SET built_from = ?, updated_at = ?
		 WHERE id = 1 AND through_rev = 0 AND erased_through = 0 AND rebuilding = 0`

	// chatRebuiltStatement ends a rebuild's drop, so the walk starts over.
	chatRebuiltStatement = `
		UPDATE chat_index_state SET rebuilding = 0, updated_at = ? WHERE id = 1`

	// chatCorpusStatement totals every room's statistics. A WALK of the
	// rooms table, which holds one row per room with a document in it —
	// never the documents themselves.
	chatCorpusStatement = `
		SELECT COALESCE(SUM(docs), 0), COALESCE(SUM(tokens), 0) FROM chat_index_rooms`
)

// chatRebuiltDrops are what a rebuild's last step deletes once every document
// is gone: whatever statistics are left. WALKS by design, and of rows that
// should not be there — every document's drop took its own counts out — so
// what they remove is drift, which a rebuild is the one moment to discard
// rather than carry into the counts the walk starts again from.
var chatRebuiltDrops = []string{
	`DELETE FROM chat_index_terms`,
	`DELETE FROM chat_index_rooms`,
	`DELETE FROM chat_index_speakers`,
	`DELETE FROM chat_index_writers`,
}

// advance indexes the next batch of changed messages, and reports how many
// transcript rows it walked.
func (x *ChatIndexer) advance(ctx context.Context, now time.Time) (int, error) {
	through, err := x.position(ctx, chatWatermarkStatement, "the chat index watermark")
	if err != nil {
		return 0, err
	}
	docs, reached, err := x.changedSince(ctx, through)
	if err != nil {
		return 0, err
	}
	if len(docs) == 0 {
		// NOTHING PAST THE WATERMARK: every message this node holds is
		// indexed — which [ChatIndexer.Ready] measures for itself.
		return 0, nil
	}

	maxVariables := x.db.Caps().MaxVariables
	err = x.db.Tx(ctx, func(tx *sql.Tx) error {
		// FRESH PER ATTEMPT: a transaction the store retries after a
		// snapshot race runs this function again, and what the abandoned
		// attempt had gathered would count the batch twice.
		batch := newChatBatch()
		for _, doc := range docs {
			// A TOMBSTONE IS A DELETE HERE. The row survives in the
			// transcript so replies still resolve, and the body is
			// blanked — so leaving it indexed would answer a search
			// with a message whose text the company removed.
			if doc.deleted {
				if removeErr := removeChatMessage(ctx, tx, doc.id, batch); removeErr != nil {
					return removeErr
				}
				continue
			}
			if writeErr := writeChatDoc(ctx, tx, doc, batch); writeErr != nil {
				return writeErr
			}
		}
		if applyErr := batch.write(ctx, tx, maxVariables); applyErr != nil {
			return applyErr
		}
		if _, execErr := tx.ExecContext(ctx, chatAdvanceWatermarkStatement,
			reached, now.UTC().UnixMilli()); execErr != nil {
			return fmt.Errorf("search: advance the chat index watermark: %w", execErr)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("search: index a batch of chat: %w", err)
	}
	// THE ROWS WALKED, not the documents changed: a batch of tombstones for
	// messages the index never held changes nothing and still moved the
	// watermark, and reported as zero it would read to [ChatIndexer.Run] as
	// a caught-up walk and put an idle tick between every such batch.
	return len(docs), nil
}

// changedSince reads the next batch of messages past the watermark, and the
// position it reaches.
//
// A BATCH ENDS ON A WHOLE POSITION: the first [ChatIndexBatch] rows past the
// watermark, widened to every row at the last position they reach, read in one
// snapshot so the two halves agree. Every message a record changes carries that
// record's position, and a batch cut at a row count inside one position would
// advance the watermark past the rest of it — those rows would never be
// indexed. Today a record changes at most one message, so the widening adds
// nothing; it is here so that stays a property of the applier rather than an
// assumption this walk silently depends on, and it is the erase walk's rule.
func (x *ChatIndexer) changedSince(ctx context.Context, through int64) ([]chatDoc, int64, error) {
	var (
		out     []chatDoc
		reached int64
	)
	err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		out, reached = nil, 0
		var reach sql.NullInt64
		if err := tx.QueryRowContext(ctx, chatChangedReachStatement,
			through, ChatIndexBatch).Scan(&reach); err != nil {
			return err
		}
		if !reach.Valid {
			return nil
		}
		reached = reach.Int64
		rows, err := tx.QueryContext(ctx, chatChangedRowsStatement, through, reached)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var doc chatDoc
			if err := rows.Scan(&doc.id, &doc.channelID, &doc.author, &doc.body,
				&doc.createdAt, &doc.version, &doc.deleted); err != nil {
				return err
			}
			out = append(out, doc)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, fmt.Errorf("search: read the chat messages past %d: %w", through, err)
	}
	return out, reached, nil
}

// writeChatDoc files one message's document, in place of the one the index holds for
// it, and leaves its postings and what they count for to the batch.
//
// DELETE THEN INSERT rather than a merge, for the reason the knowledge indexer
// gives: a term the edit REMOVED has to go, and a merge would leave it
// matching for ever.
//
// AN EDITED MESSAGE KEEPS ITS NUMBER, and so its place among the newest a search
// reads: it was posted when it was.
func writeChatDoc(ctx context.Context, tx *sql.Tx, doc chatDoc, batch *chatBatch) error {
	entries, length := textindex.Analyze(doc.body)
	if len(entries) > ChatDocTermSlots {
		return fmt.Errorf("search: chat message %s holds %d words, past the %d the index has room for",
			doc.id, len(entries), ChatDocTermSlots)
	}
	room, err := batch.rooms.number(ctx, tx, doc.channelID)
	if err != nil {
		return err
	}
	speaker, err := batch.speakers.number(ctx, tx, doc.author)
	if err != nil {
		return err
	}
	held, err := heldChatDocs(ctx, tx, chatHeldDocStatement, doc.id)
	if err != nil {
		return err
	}
	now := heldChatDoc{room: room, speaker: speaker, length: length}
	if len(held) > 0 {
		now.doc = held[0].doc
		if err = clearChatDoc(ctx, tx, held[0], batch); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, chatDocRewriteStatement, room, speaker, length, now.doc)
	} else {
		var newest int64
		if now.doc, newest, err = batch.next(ctx, tx, doc.createdAt); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, chatDocInsertStatement, now.doc, doc.id, room, speaker,
			length, doc.createdAt, newest)
	}
	if err != nil {
		return fmt.Errorf("search: index chat message %s: %w", doc.id, err)
	}
	batch.add(now, entries)
	return nil
}

// removeChatMessage drops one message's document. A message the index does not hold
// is nothing to drop.
func removeChatMessage(ctx context.Context, tx *sql.Tx, id string, batch *chatBatch) error {
	held, err := heldChatDocs(ctx, tx, chatHeldDocStatement, id)
	if err != nil {
		return err
	}
	return removeChatDocs(ctx, tx, held, batch)
}

// removeChatDocs drops documents and their postings, and counts them out.
func removeChatDocs(ctx context.Context, tx *sql.Tx, docs []heldChatDoc, batch *chatBatch) error {
	for _, held := range docs {
		if err := clearChatDoc(ctx, tx, held, batch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, chatRemoveDocStatement, held.doc); err != nil {
			return fmt.Errorf("search: remove chat document %d from the index: %w", held.doc, err)
		}
	}
	return nil
}

// clearChatDoc drops one document's postings, and counts it out of its room and its
// speaker.
func clearChatDoc(ctx context.Context, tx *sql.Tx, held heldChatDoc, batch *chatBatch) error {
	rows, err := tx.QueryContext(ctx, chatClearPostingsStatement,
		held.doc<<chatSlotBits, (held.doc+1)<<chatSlotBits)
	if err != nil {
		return fmt.Errorf("search: clear the postings of chat document %d: %w", held.doc, err)
	}
	defer func() { _ = rows.Close() }()
	batch.count(held, -1)
	for rows.Next() {
		var term string
		if err := rows.Scan(&term); err != nil {
			return fmt.Errorf("search: scan a term of chat document %d: %w", held.doc, err)
		}
		batch.countTerm(term, held, -1)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("search: clear the postings of chat document %d: %w", held.doc, err)
	}
	return nil
}

// heldChatDoc is a document as the index holds it: its number, and the room, the
// speaker and the length it is counted under.
type heldChatDoc struct {
	doc, room, speaker int64
	length             int
}

// heldChatDocs reads the documents a statement names.
func heldChatDocs(ctx context.Context, tx *sql.Tx, statement string, args ...any) ([]heldChatDoc, error) {
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("search: read the indexed chat messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []heldChatDoc
	for rows.Next() {
		var held heldChatDoc
		if err := rows.Scan(&held.doc, &held.room, &held.speaker, &held.length); err != nil {
			return nil, fmt.Errorf("search: scan an indexed chat message: %w", err)
		}
		out = append(out, held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: read the indexed chat messages: %w", err)
	}
	return out, nil
}

// position reads one of the two walks' watermarks.
func (x *ChatIndexer) position(ctx context.Context, statement, what string) (int64, error) {
	var through int64
	err := x.db.SQL().QueryRowContext(ctx, statement).Scan(&through)
	if errors.Is(err, sql.ErrNoRows) {
		// The migration seeds the row, so its absence means a store this
		// build has not migrated — which is a caller's problem to see
		// rather than a zero to index from.
		return 0, errors.New("search: the chat index has no state row; the " +
			"node estate is behind its migrations")
	}
	if err != nil {
		return 0, fmt.Errorf("search: read %s: %w", what, err)
	}
	return through, nil
}

// Corpus reports what the whole index holds: every room's documents and their
// average length. A search ranks by the rooms it searches instead; this is the
// index's own size, for whoever reports it.
func (x *ChatIndexer) Corpus(ctx context.Context) (textindex.Corpus, error) {
	var docs, tokens int64
	err := x.db.SQL().QueryRowContext(ctx, chatCorpusStatement).Scan(&docs, &tokens)
	if err != nil {
		return textindex.Corpus{}, fmt.Errorf("search: read the chat corpus statistics: %w", err)
	}
	return corpusOf(docs, tokens), nil
}

// corpusOf is BM25's two statistics from a document and a token count.
func corpusOf(docs, tokens int64) textindex.Corpus {
	corpus := textindex.Corpus{Docs: int(docs)}
	if docs > 0 {
		corpus.AvgLength = float64(tokens) / float64(docs)
	}
	return corpus
}

// followPrunes removes the documents of messages the retention prune took, in the next
// step of a rotation over the rooms the index holds documents for, and reports how many.
//
// DERIVED, NOT SUBSCRIBED: what stands between a room's oldest document and its
// transcript's oldest message has no row, whichever record removed it, so the index
// keeps no record of how far it has followed.
//
// A step costs [ChatPruneFollowChannels] rooms and AT MOST [ChatIndexBatch] DOCUMENTS: a
// shorter horizon takes months of messages at once, and dropped in one transaction they
// would hold this node's only writer. The cursor moves only past rooms followed to their
// end, so a step that failed or took a whole batch is followed by the same rooms.
func (x *ChatIndexer) followPrunes(ctx context.Context) (int, error) {
	rooms, err := x.nextRooms(ctx)
	if err != nil {
		return 0, err
	}
	if len(rooms) == 0 {
		x.pruneCursor = 0
		return 0, nil
	}
	behind, err := x.prunedRooms(ctx, rooms)
	if err != nil {
		return 0, err
	}
	removed := 0
	if len(behind) > 0 {
		maxVariables := x.db.Caps().MaxVariables
		err = x.db.Tx(ctx, func(tx *sql.Tx) error {
			batch := newChatBatch()
			removed = 0
			for _, room := range behind {
				docs, heldErr := heldChatDocs(ctx, tx, chatPrunedDocsStatement, room.number,
					room.from, ChatIndexBatch-removed)
				if heldErr != nil {
					return heldErr
				}
				if dropErr := removeChatDocs(ctx, tx, docs, batch); dropErr != nil {
					return dropErr
				}
				removed += len(docs)
			}
			return batch.write(ctx, tx, maxVariables)
		})
		if err != nil {
			return 0, fmt.Errorf("search: follow the chat retention prune: %w", err)
		}
	}
	switch {
	case removed == ChatIndexBatch:
	case len(rooms) < ChatPruneFollowChannels:
		// THE ROTATION WRAPS: the next step starts again from the first
		// room.
		x.pruneCursor = 0
	default:
		x.pruneCursor = rooms[len(rooms)-1].number
	}
	return removed, nil
}

// chatRoom is one room the prune follower visits.
type chatRoom struct {
	number    int64
	channelID string

	// from is when the oldest message the room still has was posted: every
	// document from before it is of a message that is gone.
	from int64
}

// prunedRooms is those of rooms that hold a document older than the room's oldest
// message, each with that message's instant.
//
// STRICTLY OLDER, which is the prune's own boundary: the oldest message the
// room still has is AT the instant, and it stays indexed.
func (x *ChatIndexer) prunedRooms(ctx context.Context, rooms []chatRoom) ([]chatRoom, error) {
	held := make(map[int64]int64, len(rooms))
	for _, room := range rooms {
		var oldest int64
		err := x.db.SQL().QueryRowContext(ctx, chatHeldOldestStatement, room.number).Scan(&oldest)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return nil, fmt.Errorf("search: read the oldest indexed message in "+
				"chat room %s: %w", room.channelID, err)
		}
		held[room.number] = oldest
	}
	var behind []chatRoom
	err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		behind = nil
		for _, room := range rooms {
			indexedFrom, any := held[room.number]
			if !any {
				continue
			}
			err := tx.QueryRowContext(ctx, chatLiveOldestStatement, room.channelID).Scan(&room.from)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				// THE PRUNE EMPTIED THE ROOM, and every document
				// this index holds for it is gone from the
				// transcript.
				room.from = math.MaxInt64
			case err != nil:
				return err
			}
			if indexedFrom < room.from {
				behind = append(behind, room)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("search: read the oldest message each chat room "+
			"still holds: %w", err)
	}
	return behind, nil
}

// nextRooms reads the next step of the prune follower's rotation.
func (x *ChatIndexer) nextRooms(ctx context.Context) ([]chatRoom, error) {
	rows, err := x.db.SQL().QueryContext(ctx, chatRoomRotationStatement,
		x.pruneCursor, ChatPruneFollowChannels)
	if err != nil {
		return nil, fmt.Errorf("search: read the next chat rooms to follow: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rooms []chatRoom
	for rows.Next() {
		var room chatRoom
		if err := rows.Scan(&room.number, &room.channelID); err != nil {
			return nil, fmt.Errorf("search: scan a chat room to follow: %w", err)
		}
		rooms = append(rooms, room)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: read the next chat rooms to follow: %w", err)
	}
	return rooms, nil
}

// followErasures removes the documents of messages a compliance erase
// destroyed, and reports how many markers it followed. A FORWARD WALK over the
// markers' positions (replicated 0055) from a durable watermark of its own
// (node 0056): markers are never pruned, so a join over all of them every sweep
// would grow with the deployment's age; an idle node reads one empty range.
//
// A BATCH ENDS ON A WHOLE ERASE. One erase's markers share its record's
// position, so a batch cut inside one would advance the watermark past the
// rest, leaving those messages indexed for good. It is the first
// [ChatIndexBatch] markers widened to the last record's end (at most that plus
// chatlet.MaxEraseMessages less one), in one snapshot.
func (x *ChatIndexer) followErasures(ctx context.Context, now time.Time) (int, error) {
	through, err := x.position(ctx, chatErasedThroughStatement, "the chat erasure watermark")
	if err != nil {
		return 0, err
	}
	var erased []string
	var reached int64
	err = x.estate.Read(ctx, func(tx *sql.Tx) error {
		erased, reached = nil, 0
		var reach sql.NullInt64
		if scanErr := tx.QueryRowContext(ctx, chatErasedReachStatement,
			through, ChatIndexBatch).Scan(&reach); scanErr != nil {
			return scanErr
		}
		if !reach.Valid {
			return nil
		}
		reached = reach.Int64
		rows, queryErr := tx.QueryContext(ctx, chatErasedRowsStatement, through, reached)
		if queryErr != nil {
			return queryErr
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				return scanErr
			}
			erased = append(erased, id)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, fmt.Errorf("search: read the chat erasures past %d: %w", through, err)
	}
	if len(erased) == 0 {
		return 0, nil
	}
	maxVariables := x.db.Caps().MaxVariables
	err = x.db.Tx(ctx, func(tx *sql.Tx) error {
		batch := newChatBatch()
		for _, id := range erased {
			if removeErr := removeChatMessage(ctx, tx, id, batch); removeErr != nil {
				return removeErr
			}
		}
		if applyErr := batch.write(ctx, tx, maxVariables); applyErr != nil {
			return applyErr
		}
		if _, execErr := tx.ExecContext(ctx, chatAdvanceErasedStatement,
			reached, now.UTC().UnixMilli()); execErr != nil {
			return fmt.Errorf("search: advance the chat erasure watermark: %w", execErr)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("search: follow the chat erasures: %w", err)
	}
	return len(erased), nil
}

// beginRebuild writes a rebuild's durable mark: both walks back at the
// transcript's start, and the index's documents to be dropped a batch at a
// time by the sweeps that follow ([ChatIndexer.dropStep]).
//
// A MARK RATHER THAN THE DROP ITSELF, because the drop is the size of the
// index: measured on Turso at about twenty microseconds a posting, emptying
// the tables in one transaction would hold this node's only writer for some
// half an hour at a year of chat at the declared census, every other write
// this node makes, the audit log's included, queued behind it. And DURABLE,
// because a drop that lived in memory and stopped halfway would leave the walk
// to resume from a watermark over an index it had half emptied.
func (x *ChatIndexer) beginRebuild(ctx context.Context, now time.Time, reason string) error {
	err := x.db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, chatBeginRebuildStatement, now.UTC().UnixMilli())
		return err
	})
	if err != nil {
		return fmt.Errorf("search: mark the chat index for a rebuild: %w", err)
	}
	x.pruneCursor = 0
	log.InfoContext(ctx, "chat_index_rebuilding", "reason", reason,
		"detail", "the chat index is being dropped and walked again because "+
			"the replicated estate under it was replaced; "+toolname.SearchMessages+" "+
			"answers over what is indexed meanwhile, and Ready says false "+
			"until the walk catches up")
	return nil
}

// chatIndexState is the index's one state row, as a sweep decides from it.
type chatIndexState struct {
	// builtFrom is the estate instance the index was built from, empty
	// for one that has never recorded any.
	builtFrom string

	// through and erased are the two walks' positions.
	through, erased int64

	// rebuilding is whether a rebuild's drop is under way.
	rebuilding bool
}

// pristine reports whether the index has indexed nothing at all — which is
// what lets it adopt a copy's instance without dropping anything, since it
// holds nothing built from another one. Every document is written by the
// transcript walk in the transaction that moves its watermark, so a walk at
// zero with no drop under way holds none.
func (s chatIndexState) pristine() bool {
	return s.through == 0 && s.erased == 0 && !s.rebuilding
}

// indexState reads the index's one state row.
func (x *ChatIndexer) indexState(ctx context.Context) (chatIndexState, error) {
	var state chatIndexState
	var rebuilding int64
	err := x.db.SQL().QueryRowContext(ctx, chatStateStatement).
		Scan(&state.builtFrom, &state.through, &state.erased, &rebuilding)
	if errors.Is(err, sql.ErrNoRows) {
		return chatIndexState{}, errors.New("search: the chat index has no state " +
			"row; the node estate is behind its migrations")
	}
	if err != nil {
		return chatIndexState{}, fmt.Errorf("search: read the chat index's state: %w", err)
	}
	state.rebuilding = rebuilding != 0
	return state, nil
}

// estateInstance reads which copy of the replicated estate the index walks.
func (x *ChatIndexer) estateInstance(ctx context.Context) (string, error) {
	var instance string
	err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		var readErr error
		instance, readErr = statelog.EstateInstance(ctx, tx)
		return readErr
	})
	if err != nil {
		return "", fmt.Errorf("search: read which copy of the replicated estate "+
			"the chat index walks: %w", err)
	}
	return instance, nil
}

// followInstance answers an index built from another copy of the estate than
// the one it now walks, and reports whether a rebuild's drop is now under way.
//
// AN INDEX THAT HOLDS NOTHING RECORDS THE COPY AND WALKS IT, since there is
// nothing to drop — the first sweep of a fresh node, or the first after a
// rebuild's drop ended. ANY OTHER IS REBUILT: the copy it was built from is
// gone, and every document below its watermark may describe a row the new copy
// holds differently or not at all. The rebuild records nothing itself; its drop
// ends with an index that holds nothing, and the sweep after it records the copy
// the walk then begins on.
func (x *ChatIndexer) followInstance(ctx context.Context, now time.Time,
	state chatIndexState, instance string) (bool, error) {

	if state.pristine() {
		recorded := false
		err := x.db.Tx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, chatRecordInstanceStatement, instance,
				now.UTC().UnixMilli())
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			recorded = n == 1
			return err
		})
		if err != nil {
			return false, fmt.Errorf("search: record the copy of the estate the "+
				"chat index walks: %w", err)
		}
		if recorded {
			return false, nil
		}
	}
	log.InfoContext(ctx, "chat_index_estate_replaced",
		"built_from", state.builtFrom, "estate_instance", instance,
		"detail", "the chat index was built from another copy of the replicated "+
			"estate than the one under it now, so it is rebuilt from this one")
	if err := x.beginRebuild(ctx, now, "estate_instance_moved"); err != nil {
		return false, err
	}
	return true, nil
}

// dropStep removes the next batch of documents a rebuild drops, and reports
// how many — or, once none is left, discards whatever statistics remain and
// lifts the mark so the next sweep starts the walk over, reporting that as one
// unit of work so the caller's loop comes straight back for it.
//
// [ChatIndexBatch] DOCUMENTS A STEP, through the removal every other deletion
// takes ([removeChatDocs]), so every count moves with its document: a
// search during the drop is ranked over exactly what is held, and the
// statistics never wait at the end as one delete the size of the index. A step
// holds the writer about as long as a walk batch (345 ms of processor time
// against 298, on Turso at 6 000 messages); a whole drop costs roughly the walk
// after it, the price of never holding the writer longer.
func (x *ChatIndexer) dropStep(ctx context.Context, now time.Time) (int, error) {
	maxVariables := x.db.Caps().MaxVariables
	dropped, done := 0, false
	err := x.db.Tx(ctx, func(tx *sql.Tx) error {
		dropped, done = 0, false
		docs, err := heldChatDocs(ctx, tx, chatDropBatchStatement, ChatIndexBatch)
		if err != nil {
			return err
		}
		if len(docs) == 0 {
			for _, statement := range chatRebuiltDrops {
				if _, execErr := tx.ExecContext(ctx, statement); execErr != nil {
					return execErr
				}
			}
			if _, execErr := tx.ExecContext(ctx, chatRebuiltStatement,
				now.UTC().UnixMilli()); execErr != nil {
				return execErr
			}
			done = true
			return nil
		}
		batch := newChatBatch()
		if removeErr := removeChatDocs(ctx, tx, docs, batch); removeErr != nil {
			return removeErr
		}
		dropped = len(docs)
		return batch.write(ctx, tx, maxVariables)
	})
	if err != nil {
		return 0, fmt.Errorf("search: drop a batch of the chat index to rebuild it: %w", err)
	}
	if done {
		log.InfoContext(ctx, "chat_index_dropped",
			"detail", "the chat index is empty and its walk starts over from "+
				"the transcript's first position")
		return 1, nil
	}
	return dropped, nil
}

// chatBatch is what one transaction's writes come to: its postings, and what its
// documents change in the statistics, written once at its end ([chatBatch.write]).
//
// GATHERED rather than written per document, because a batch touches the
// same few rooms and the same common terms over and over: a write per document
// would update one room's row two hundred and fifty times in one transaction, and
// come back to a common word's page as often.
type chatBatch struct {
	rooms, speakers chatNames

	// docs and tokens are the change in how many documents each room has and how many
	// tokens those hold, writers what changes of each speaker in each room, and terms
	// of each term.
	docs, tokens map[int64]int
	writers      map[chatWriterKey]chatMove
	terms        map[chatTermKey]chatMove

	postings []chatPosting

	// last is the highest number given to a document and newest when the
	// newest message up to there was posted, once met says they were read.
	last, newest int64
	met          bool
}

// chatWriterKey is one speaker in one room.
type chatWriterKey struct{ speaker, room int64 }

// chatTermKey is one term in one room.
type chatTermKey struct {
	term string
	room int64
}

// chatMove is what a batch changes of one speaker, or one term, in one room: the change in
// how many of its documents are theirs, or hold it, and the lowest and the highest number
// of those it files, zero with none.
type chatMove struct {
	docs        int
	first, last int64
}

// with is the move with a document counted in, or out.
func (m chatMove) with(by int, doc int64) chatMove {
	m.docs += by
	if by > 0 {
		m.first, m.last = min(cmp.Or(m.first, doc), doc), max(m.last, doc)
	}
	return m
}

// moves is whether anything changes: a document filed anew may widen the ends of a count it
// leaves as it was.
func (m chatMove) moves() bool { return m.docs != 0 || m.last != 0 }

// chatPosting is one term of one document, on its way into the index at its slot.
type chatPosting struct {
	textindex.Entry
	of   heldChatDoc
	slot int64
}

// chatNames is the rooms or the speakers a batch meets: the number each is filed under.
type chatNames struct {
	what, find, file string
	numbers          map[string]int64
}

func newChatBatch() *chatBatch {
	return &chatBatch{
		rooms:    chatNames{"room", chatRoomNumberStatement, chatFileRoomStatement, map[string]int64{}},
		speakers: chatNames{"speaker", chatSpeakerNumberStatement, chatFileSpeakerStatement, map[string]int64{}},
		docs:     map[int64]int{},
		tokens:   map[int64]int{},
		writers:  map[chatWriterKey]chatMove{},
		terms:    map[chatTermKey]chatMove{},
	}
}

// number is the number a name is filed under, which it is given the first time the
// index meets it.
func (n *chatNames) number(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	if number, met := n.numbers[name]; met {
		return number, nil
	}
	var number int64
	err := tx.QueryRowContext(ctx, n.find, name).Scan(&number)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, n.file, name).Scan(&number)
	}
	if err != nil {
		return 0, fmt.Errorf("search: number the chat %s %q: %w", n.what, name, err)
	}
	n.numbers[name] = number
	return number, nil
}

// next is the number the next document is given, and when the newest message up to
// it was posted.
func (b *chatBatch) next(ctx context.Context, tx *sql.Tx, createdAt int64) (doc, newest int64, err error) {
	if !b.met {
		err := tx.QueryRowContext(ctx, chatLastDocStatement).Scan(&b.last, &b.newest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, fmt.Errorf("search: read the last number given to a chat message: %w", err)
		}
		b.met = true
	}
	b.last, b.newest = b.last+1, max(b.newest, createdAt)
	return b.last, b.newest, nil
}

// count counts one document in, or out, of its room and its speaker there.
func (b *chatBatch) count(doc heldChatDoc, by int) {
	b.docs[doc.room] += by
	b.tokens[doc.room] += by * doc.length
	writer := chatWriterKey{doc.speaker, doc.room}
	b.writers[writer] = b.writers[writer].with(by, doc.doc)
}

// add counts one document in, with the terms it holds, and takes its postings.
func (b *chatBatch) add(doc heldChatDoc, entries []textindex.Entry) {
	b.count(doc, 1)
	for place, entry := range entries {
		b.countTerm(entry.Term, doc, 1)
		b.postings = append(b.postings, chatPosting{entry, doc, doc.doc<<chatSlotBits | int64(place)})
	}
}

// countTerm counts one document in, or out, of those of its room that hold a term.
func (b *chatBatch) countTerm(term string, doc heldChatDoc, by int) {
	key := chatTermKey{term, doc.room}
	b.terms[key] = b.terms[key].with(by, doc.doc)
}

// write files the batch's postings and what it changed in the statistics, and
// forgets every room, speaker and term its documents are all gone from.
//
// FORGOTTEN rather than kept at nothing, because a term nobody says any more is
// otherwise a row per room per token ever typed, an id, a hash, a pasted log line,
// for the life of the deployment; a room with no documents is one the prune
// follower's rotation would visit for nothing, and a speaker with none a handle
// kept past every message it wrote.
//
// THE POSTINGS IN THE ORDER OF THE INDEX they are read through, so that a batch
// comes to each of its pages once.
func (b *chatBatch) write(ctx context.Context, tx *sql.Tx, maxVariables int) error {
	for room, docs := range b.docs {
		_, err := tx.ExecContext(ctx, chatMoveRoomStatement, docs, b.tokens[room], room)
		if err == nil && docs < 0 {
			_, err = tx.ExecContext(ctx, chatForgetRoomStatement, room)
		}
		if err != nil {
			return fmt.Errorf("search: adjust the statistics of chat room %d: %w", room, err)
		}
	}
	if err := b.writeWriters(ctx, tx, maxVariables); err != nil {
		return err
	}
	if err := b.writeTerms(ctx, tx, maxVariables); err != nil {
		return err
	}
	slices.SortFunc(b.postings, func(a, c chatPosting) int {
		return cmp.Or(strings.Compare(a.Term, c.Term), cmp.Compare(a.of.room, c.of.room),
			cmp.Compare(a.of.doc, c.of.doc))
	})
	if _, err := store.InsertRows(ctx, tx, maxVariables,
		`INSERT INTO chat_postings (slot, term, room, doc, speaker, line) VALUES`, `(?, ?, ?, ?, ?, ?)`, "",
		len(b.postings), func(i int) []any {
			p := b.postings[i]
			return []any{p.slot, p.Term, p.of.room, p.of.doc, p.of.speaker, fmt.Sprintf("%d %d %d %s",
				p.Freq, p.of.length, newChatKey(p.of.room, p.of.doc), p.Forms)}
		}); err != nil {
		return fmt.Errorf("search: write %d chat postings: %w", len(b.postings), err)
	}
	return nil
}

// chatCountMoves is what filing a move does to the count it finds in a table, by the rest of
// its key beside the room: an UPSERT THAT ADDS, so that what a room has not held before is
// inserted at the change. A REMOVAL LEAVES THE ENDS where they were: the document that is
// now the last would be a walk for each. One too far out has a search look where nothing is,
// or pass by what others said since, and so read a list too long for it less far back, which
// its answer says.
func chatCountMoves(table, key string) string {
	return `ON CONFLICT (` + key + `, room) DO UPDATE SET docs = ` + table + `.docs + excluded.docs,
			first = MIN(` + table + `.first, excluded.first),
			last = MAX(` + table + `.last, excluded.last)`
}

// writeWriters moves how many of each room's documents each speaker wrote, and between
// which numbers they are.
func (b *chatBatch) writeWriters(ctx context.Context, tx *sql.Tx, maxVariables int) error {
	var moved []chatWriterKey
	for key, move := range b.writers {
		if move.moves() {
			moved = append(moved, key)
		}
	}
	slices.SortFunc(moved, func(a, c chatWriterKey) int {
		return cmp.Or(cmp.Compare(a.speaker, c.speaker), cmp.Compare(a.room, c.room))
	})
	if _, err := store.InsertRows(ctx, tx, maxVariables,
		`INSERT INTO chat_index_writers (speaker, room, docs, first, last) VALUES`, `(?, ?, ?, ?, ?)`,
		chatCountMoves("chat_index_writers", "speaker"),
		len(moved), func(i int) []any {
			move := b.writers[moved[i]]
			return []any{moved[i].speaker, moved[i].room, move.docs, cmp.Or(move.first, math.MaxInt64), move.last}
		}); err != nil {
		return fmt.Errorf("search: adjust %d chat speakers' counts: %w", len(moved), err)
	}
	for _, key := range moved {
		if b.writers[key].docs >= 0 {
			continue
		}
		_, err := tx.ExecContext(ctx, chatForgetWriterStatement, key.speaker, key.room)
		if err == nil {
			_, err = tx.ExecContext(ctx, chatForgetSpeakerStatement, key.speaker)
		}
		if err != nil {
			return fmt.Errorf("search: forget what chat speaker %d no longer has in room %d: %w",
				key.speaker, key.room, err)
		}
	}
	return nil
}

// writeTerms moves how many of each room's documents hold each term, and between which
// numbers they are.
func (b *chatBatch) writeTerms(ctx context.Context, tx *sql.Tx, maxVariables int) error {
	var moved []chatTermKey
	fewer := map[int64][]string{}
	for key, move := range b.terms {
		if move.moves() {
			moved = append(moved, key)
		}
		if move.docs < 0 {
			fewer[key.room] = append(fewer[key.room], key.term)
		}
	}
	slices.SortFunc(moved, func(a, c chatTermKey) int {
		return cmp.Or(strings.Compare(a.term, c.term), cmp.Compare(a.room, c.room))
	})
	if _, err := store.InsertRows(ctx, tx, maxVariables,
		`INSERT INTO chat_index_terms (term, room, docs, first, last) VALUES`, `(?, ?, ?, ?, ?)`,
		chatCountMoves("chat_index_terms", "term"),
		len(moved), func(i int) []any {
			move := b.terms[moved[i]]
			return []any{moved[i].term, moved[i].room, move.docs, cmp.Or(move.first, math.MaxInt64), move.last}
		}); err != nil {
		return fmt.Errorf("search: adjust %d chat term counts: %w", len(moved), err)
	}
	for room, terms := range fewer {
		for some := range slices.Chunk(terms, max(1, maxVariables-1)) {
			if _, err := tx.ExecContext(ctx, chatForgetTermsStatement(len(some)),
				append([]any{room}, anys(some)...)...); err != nil {
				return fmt.Errorf("search: forget the terms chat room %d no longer says: %w", room, err)
			}
		}
	}
	return nil
}

// chatForgetTermsStatement forgets those of n terms that no document of one room
// holds any more.
func chatForgetTermsStatement(n int) string {
	return `DELETE FROM chat_index_terms WHERE room = ? AND term IN (` + binds(n) + `) AND docs <= 0`
}

// anys is a list of strings as statement arguments.
func anys(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// Run sweeps until the context ends.
//
// THE CADENCE IS THE KNOWLEDGE INDEXER'S [indexIdle], and a sweep that did
// nothing earns the sleep: a cold start and a rebuild's drop run flat out. Two
// loops, not one over both corpora, because the walks differ (forward with a
// durable watermark here, a lap by id that repairs drift there).
//
// A FAILED SWEEP IS LOGGED AND RETRIED, not fatal: the index is this node's own
// and rebuilt from rows still there, so a bad step costs `search_messages`
// slightly older answers until the next, never a node that stops indexing.
func (x *ChatIndexer) Run(ctx context.Context) {
	for {
		worked, err := x.Sweep(ctx, time.Now())
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			log.WarnContext(ctx, "chat_index_step_failed",
				"error", err.Error(),
				"detail", "the chat index is behind this node's own rows; "+
					toolname.SearchMessages+" answers over the messages it has "+
					"indexed so far and catches up on the next sweep")
		case worked > 0:
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(indexIdle):
		}
	}
}
