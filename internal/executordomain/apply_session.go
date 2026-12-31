package executordomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/store"
)

// THE SESSION CASES: a begin, a capture, an end and a retention delete on a
// conversation's subject, and a seat's removal and its retention on the seat's.
// Each reads its rows IN THIS TRANSACTION through the decide's own helpers
// ([readSession], [readTomb], [readRemoval], [seatPlan], [expiredIn],
// [baseStands], [held]), so both hold one rule: the decide refuses what it can
// see, and the apply repeats every deterministic guard for what changed since.
//
// Every release skips a held row (package doc, "A turn's first read holds its
// base"), asked per row ([held], [heldBases]) rather than in a subquery the
// planner rewrites into a read of the whole table (storetest.Decorrelated).
// Every statement is named, so the plan gate plans these very statements
// (TestTheExecutorStatementsArePlanned).

// THE INDEX A STATEMENT WAS WRITTEN FOR, which it names with `INDEXED BY`.
// Every index on executor_sessions leads with the seat's handle, and the
// planner, which keeps no statistics, otherwise seeks on the handle alone
// through whichever such index it takes, reading every row of the seat inside
// an apply that holds the store's one writer. The hint also makes a schema
// change that drops the index fail the statement loudly rather than slow it.
const (
	// sessionKey is the index executor_sessions' primary key (agent_handle,
	// turn_id) builds: one turn's row.
	sessionKey = "sqlite_autoindex_executor_sessions_1"

	// conversationIdx is a conversation's rows in the order they ended: its
	// endings and an end's dedupe.
	conversationIdx = "executor_sessions_conversation_idx"

	// lineIdx is a conversation's rows in its LINE's order — by where each
	// turn read the conversation, then by its end: its head, the newest of
	// them ([Head.Session]).
	lineIdx = "executor_sessions_line_idx"

	// workItemIdx orders a seat's ended turns on one work item by their
	// end, over the rows that name one ([Reader.EndedSince]).
	workItemIdx = "executor_sessions_work_item_idx"

	// endedIdx is a seat's rows in the order they ended: the budget's
	// release, oldest first.
	endedIdx = "executor_sessions_ended_idx"

	// seatIdx is a seat's rows in the order they began: its page.
	seatIdx = "executor_sessions_seat_idx"

	// sessionIdx is the rows naming one session id, whatever their seat:
	// whether a minted id is fresh ([Reader.SessionHeld]).
	sessionIdx = "executor_sessions_session_idx"

	// heldIdx is the bases live turns hold: a PARTIAL index over exactly the
	// rows that hold one (live, no capture landed, naming a base), whose
	// predicate every statement through it repeats word for word, which is
	// what lets the planner and the hint use it.
	heldIdx = "executor_sessions_held_idx"

	// servesKey is the index executor_session_serves' primary key
	// (agent_handle, turn_id, conversation_key) builds: the conversations one
	// turn serves beyond its own, and one of them.
	servesKey = "sqlite_autoindex_executor_session_serves_1"

	// servesLineIdx is the turns a conversation reads as served, in the
	// order their ends applied: its served head and endings.
	servesLineIdx = "executor_session_serves_line_idx"

	// mediaKey is the index executor_session_media's primary key
	// (agent_handle, turn_id, digest) builds: one turn's media, one of them by
	// its digest, and a seat's by the key's first column.
	mediaKey = "sqlite_autoindex_executor_session_media_1"
	// summaryKey is the index executor_session_summaries' primary key
	// (agent_handle, turn_id) builds: one turn's summary.
	summaryKey = "sqlite_autoindex_executor_session_summaries_1"

	// endedTurnKey is one kept ended turn, by its key; endedConversationIdx
	// and endedItemIdx a seat's of one conversation and of one work item, by
	// their end ([Reader.EndedSince]).
	endedTurnKey         = "sqlite_autoindex_executor_ended_turns_1"
	endedConversationIdx = "executor_ended_turns_conversation_idx"
	endedItemIdx         = "executor_ended_turns_work_item_idx"

	// endedServesKey is the conversations one ended turn served that read it
	// no longer, by its key, and endedServesLineIdx those of a conversation, by
	// their end.
	endedServesKey     = "sqlite_autoindex_executor_ended_serves_1"
	endedServesLineIdx = "executor_ended_serves_line_idx"
)

// Tombstone reasons: why a turn takes no further record.
const (
	// tombEnded is a turn its own `end` closed.
	tombEnded = "ended"

	// tombSeatRemoved is a live turn whose seat the company removed.
	tombSeatRemoved = "seat_removed"
)

// The statements a decide and an apply read the rows they decide from by.
const (
	// readSessionStatement is one turn's row, by its key.
	readSessionStatement = `
		SELECT conversation_key, work_key, session_id, launch_seq, capture_seq, read_through,
		       absorbs, end_seq, object, object_hash, object_size, base_turn, last_at, emails
		FROM executor_sessions INDEXED BY ` + sessionKey + ` WHERE agent_handle = ? AND turn_id = ?`

	// readTombStatement is one turn's tombstone, by its key.
	readTombStatement = `
		SELECT conversation_key, at FROM executor_session_tombs
		WHERE agent_handle = ? AND turn_id = ?`

	// readRemovalStatement is where a seat's rows were last removed.
	readRemovalStatement = `
		SELECT at_seq FROM executor_seat_removals WHERE agent_handle = ?`

	// seatBytesStatement is the object bytes a seat's other turns name.
	seatBytesStatement = `
		SELECT COALESCE(SUM(object_size), 0) FROM executor_sessions
		WHERE agent_handle = ? AND object IS NOT NULL AND turn_id <> ?`

	// seatReleasableStatement is a seat's ended sessions in the order the
	// budget releases them: the oldest end first. AN END'S POSITION IS
	// UNIQUE among the rows that hold one, so it alone is a total order, and
	// the seat's index on it serves the order without a sort.
	seatReleasableStatement = `
		SELECT turn_id, object_size FROM executor_sessions INDEXED BY ` + endedIdx + `
		WHERE agent_handle = ? AND end_seq IS NOT NULL AND object IS NOT NULL
		  AND turn_id <> ?
		ORDER BY end_seq`

	// heldStatement is whether a live turn of the seat other than one holds
	// an ended turn as its base: one point read of the bases' index.
	heldStatement = `
		SELECT 1 FROM executor_sessions INDEXED BY ` + heldIdx + `
		WHERE agent_handle = ? AND base_turn = ? AND end_seq IS NULL AND launch_seq = 0
		  AND base_turn <> '' AND turn_id <> ? LIMIT 1`

	// heldBasesStatement is every base the seat's live turns other than one
	// hold, read once before the budget's release walks rather than per row.
	heldBasesStatement = `
		SELECT base_turn FROM executor_sessions INDEXED BY ` + heldIdx + `
		WHERE agent_handle = ? AND end_seq IS NULL AND launch_seq = 0
		  AND base_turn <> '' AND turn_id <> ?`

	// servesAnyStatement is whether a turn serves a conversation beyond its
	// own; servesStatement whether it serves one.
	servesAnyStatement = `
		SELECT 1 FROM executor_session_serves INDEXED BY ` + servesKey + `
		WHERE agent_handle = ? AND turn_id = ? LIMIT 1`
	servesStatement = `
		SELECT 1 FROM executor_session_serves INDEXED BY ` + servesKey + `
		WHERE agent_handle = ? AND turn_id = ? AND conversation_key = ?`

	// mediaNamedStatement is one media object a turn's row names, by its
	// digest: what a carry is held to.
	mediaNamedStatement = `
		SELECT object, object_hash, object_size, content_key
		FROM executor_session_media INDEXED BY ` + mediaKey + `
		WHERE agent_handle = ? AND turn_id = ? AND digest = ?`

	// seatMediaStatement is every media object a seat's turns other than one
	// name, each row with its turn: the budget's census of them.
	seatMediaStatement = `
		SELECT turn_id, object, object_size FROM executor_session_media INDEXED BY ` + mediaKey + `
		WHERE agent_handle = ? AND turn_id <> ?`

	// retiringStatement is the turns [retireStatement] takes a session off,
	// read first so each one's media go with it.
	retiringStatement = `
		SELECT turn_id FROM executor_sessions INDEXED BY ` + conversationIdx + `
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq IS NOT NULL
		  AND session_id = ? AND object IS NOT NULL`

	// servedSessionStatement is the turns a conversation reads as served whose
	// rows still name one session, which an end retiring that session drops.
	servedSessionStatement = `
		SELECT v.turn_id
		  FROM executor_session_serves AS v INDEXED BY ` + servesLineIdx + `
		 CROSS JOIN executor_sessions AS s INDEXED BY ` + sessionKey + `
		 WHERE v.agent_handle = ? AND v.conversation_key = ?
		   AND s.agent_handle = v.agent_handle AND s.turn_id = v.turn_id
		   AND s.session_id = ? AND s.object IS NOT NULL`
)

// The statements an apply writes the rows with.
const (
	// releaseStatement takes an ended turn's object off its row, keeping
	// the row's ending.
	releaseStatement = `
		UPDATE executor_sessions INDEXED BY ` + sessionKey + ` SET object = NULL, object_hash = '',
			object_size = 0, content_key = '', archive_bytes = 0, plain_bytes = 0, version = ?
		WHERE agent_handle = ? AND turn_id = ?`

	// retireStatement takes a spent session off every ended row of one
	// conversation that names it, saying which turn spent it and how.
	retireStatement = `
		UPDATE executor_sessions INDEXED BY ` + conversationIdx + ` SET object = NULL, object_hash = '',
			object_size = 0, content_key = '', archive_bytes = 0, plain_bytes = 0, retired_by = ?, retired_loss = ?,
			version = ?
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq IS NOT NULL
		  AND session_id = ? AND object IS NOT NULL`

	// insertCaptureStatement is a turn's first capture where no begin of
	// it landed first: the row begins here, at first_seq.
	insertCaptureStatement = `
		INSERT INTO executor_sessions (
			agent_handle, turn_id, conversation_key, work_key, harness, harness_version,
			entry, session_id, object, object_hash, object_size, content_key, archive_format,
			launch_seq, capture_seq, home, workspace, context_tokens, interrupted, trimmed, shed_plans,
			archive_bytes, plain_bytes, captured_at, read_through, absorbs, last_at, first_seq, version, emails)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// updateCaptureStatement is a later capture of a live turn, or its first
	// onto the row its begin wrote: every value, first read and work key
	// included, is the one [applyCapture] decided. It leaves the base as the
	// begin wrote it; the capture's own launch_seq is what lifts the hold.
	updateCaptureStatement = `
		UPDATE executor_sessions INDEXED BY ` + sessionKey + ` SET work_key = ?, harness = ?, harness_version = ?,
			entry = ?, session_id = ?, object = ?, object_hash = ?, object_size = ?,
			content_key = ?, archive_format = ?, launch_seq = ?, capture_seq = ?,
			home = ?, workspace = ?, context_tokens = ?, interrupted = ?, trimmed = ?, shed_plans = ?, archive_bytes = ?,
			plain_bytes = ?, captured_at = ?, read_through = ?, absorbs = ?, last_at = ?, version = ?, emails = ?
		WHERE agent_handle = ? AND turn_id = ? AND end_seq IS NULL AND version < ?`

	// insertBeginStatement is the row of a turn whose begin landed before
	// any capture: its first read and the base it holds, naming no object,
	// at launch 0, so the bases' index lists it while it holds one.
	insertBeginStatement = `
		INSERT INTO executor_sessions (agent_handle, turn_id, conversation_key, work_key,
			read_through, absorbs, base_turn, last_at, first_seq, version, emails)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// updateBeginStatement is a begin landing on the row a capture of the
	// turn wrote first with no read: the read and the base the row names
	// from then on. It holds nothing, the row having landed a capture. Every
	// value is the one [applyBegin] decided from the row.
	updateBeginStatement = `
		UPDATE executor_sessions INDEXED BY ` + sessionKey + ` SET work_key = ?, read_through = ?,
			absorbs = ?, base_turn = ?, version = ?, emails = ?
		WHERE agent_handle = ? AND turn_id = ? AND end_seq IS NULL AND version < ?`

	// endRowStatement stamps a turn's end on the row a capture of it, or its
	// begin, wrote.
	endRowStatement = `
		UPDATE executor_sessions INDEXED BY ` + sessionKey + ` SET work_key = ?, ended_at = ?, end_seq = ?,
			outcome = ?, delivered = ?, ending = ?, ask_excerpt = ?, work_item = ?, worked_for_kind = ?,
			worked_for = ?, worked_for_words = ?, last_at = ?, version = ?, emails = ?
		WHERE agent_handle = ? AND turn_id = ? AND end_seq IS NULL`

	// insertEndingStatement is the ended row of a turn that has none: it
	// captured nothing and no begin of it landed, so its ending alone, naming
	// no object.
	insertEndingStatement = `
		INSERT INTO executor_sessions (agent_handle, turn_id, conversation_key,
			work_key, ended_at, end_seq, outcome, delivered, ending, ask_excerpt,
			work_item, worked_for_kind, worked_for, worked_for_words, last_at, first_seq, version, emails)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// attemptsStatement is the older ended attempts at one unit of work in
	// a conversation, each with whether its reply went out.
	attemptsStatement = `
		SELECT turn_id, delivered FROM executor_sessions INDEXED BY ` + conversationIdx + `
		WHERE agent_handle = ? AND conversation_key = ? AND end_seq IS NOT NULL
		  AND work_key = ? AND turn_id <> ?`

	// dedupeStatement deletes one of those attempts, by its key: one at a
	// time, each the apply found no live turn holding ([held]).
	dedupeStatement = `
		DELETE FROM executor_sessions INDEXED BY ` + sessionKey + `
		WHERE agent_handle = ? AND turn_id = ? AND end_seq IS NOT NULL`

	// absorbStatement deletes one ended turn the ending turn's first read
	// handed out, by its key, and only where it ended at or before that read
	// (a read can show no turn that ended after it).
	absorbStatement = `
		DELETE FROM executor_sessions INDEXED BY ` + sessionKey + `
		WHERE agent_handle = ? AND turn_id = ? AND conversation_key = ?
		  AND end_seq IS NOT NULL AND end_seq <= ?`

	// insertServedStatement is one conversation an ending turn served beyond
	// its own, placed at the end's position.
	insertServedStatement = `
		INSERT INTO executor_session_serves (agent_handle, turn_id, conversation_key, end_seq)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id, conversation_key) DO NOTHING`

	// absorbServedStatement deletes one turn a conversation reads as served
	// that the ending turn's first read handed out, by its key, and only where
	// it was placed at or before that read, as [absorbStatement] does.
	absorbServedStatement = `
		DELETE FROM executor_session_serves INDEXED BY ` + servesKey + `
		WHERE agent_handle = ? AND turn_id = ? AND conversation_key = ? AND end_seq <= ?`

	// keepServedStatement keeps, of one turn a conversation reads as served,
	// that it served it, as [absorbServedStatement] or [dropServedStatement]
	// takes it: its row stands for as long as one serves ([served]).
	keepServedStatement = `
		INSERT INTO executor_ended_serves (agent_handle, turn_id, conversation_key, end_seq, ended_at)
		SELECT v.agent_handle, v.turn_id, v.conversation_key, v.end_seq, s.ended_at
		FROM executor_session_serves AS v INDEXED BY ` + servesKey + `
		CROSS JOIN executor_sessions AS s INDEXED BY ` + sessionKey + `
		WHERE v.agent_handle = ? AND v.turn_id = ? AND v.conversation_key = ? AND v.end_seq <= ?
		  AND s.agent_handle = v.agent_handle AND s.turn_id = v.turn_id AND s.end_seq IS NOT NULL
		ON CONFLICT (agent_handle, turn_id, conversation_key) DO NOTHING`

	// readEndedStatement is what [keepEndedStatement] keeps of an ended turn's
	// row, read before a later turn's end takes it.
	readEndedStatement = `
		SELECT conversation_key, end_seq, ended_at, outcome, delivered, ending, ask_excerpt, work_item,
		       worked_for_kind, worked_for, worked_for_words, emails
		FROM executor_sessions INDEXED BY ` + sessionKey + `
		WHERE agent_handle = ? AND turn_id = ? AND end_seq IS NOT NULL`
	keepEndedStatement = `
		INSERT INTO executor_ended_turns (agent_handle, turn_id, conversation_key, end_seq, ended_at,
			outcome, delivered, ending, ask_excerpt, work_item, worked_for_kind, worked_for, worked_for_words, emails)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// deleteEndedStatement and deleteEndedServesStatement remove what is kept of
	// one ended turn, seatEndedStatement and seatEndedServesStatement of every
	// one a removed seat had.
	deleteEndedStatement = `
		DELETE FROM executor_ended_turns INDEXED BY ` + endedTurnKey + ` WHERE agent_handle = ? AND turn_id = ?`
	deleteEndedServesStatement = `
		DELETE FROM executor_ended_serves INDEXED BY ` + endedServesKey + ` WHERE agent_handle = ? AND turn_id = ?`
	seatEndedStatement       = `DELETE FROM executor_ended_turns WHERE agent_handle = ?`
	seatEndedServesStatement = `DELETE FROM executor_ended_serves WHERE agent_handle = ?`

	// dropServedStatement deletes one turn a conversation reads as served.
	dropServedStatement = `
		DELETE FROM executor_session_serves INDEXED BY ` + servesKey + `
		WHERE agent_handle = ? AND turn_id = ? AND conversation_key = ?`

	// turnServedStatement deletes every conversation one turn serves beyond
	// its own, with its row; seatServedStatement every one a removed seat's
	// turns serve.
	turnServedStatement = `
		DELETE FROM executor_session_serves INDEXED BY ` + servesKey + `
		WHERE agent_handle = ? AND turn_id = ?`
	seatServedStatement = `DELETE FROM executor_session_serves WHERE agent_handle = ?`

	// insertMediaStatement names one media object on a turn's row;
	// turnMediaStatement takes every one off it, with its object or its row;
	// seatMediaDeleteStatement every one a removed seat's rows name.
	insertMediaStatement = `
		INSERT INTO executor_session_media (agent_handle, turn_id, digest, object, object_hash,
			object_size, content_key, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	turnMediaStatement = `
		DELETE FROM executor_session_media INDEXED BY ` + mediaKey + `
		WHERE agent_handle = ? AND turn_id = ?`
	seatMediaDeleteStatement = `DELETE FROM executor_session_media WHERE agent_handle = ?`
	// turnArchiveStatement takes the sealed box a turn left off with its
	// row's session ([releaseSessionObjects]); seatArchivesStatement every
	// one a removed seat's turns left.
	turnArchiveStatement  = `DELETE FROM executor_box_archives INDEXED BY ` + archiveKey + ` WHERE agent_handle = ? AND turn_id = ?`
	seatArchivesStatement = `DELETE FROM executor_box_archives WHERE agent_handle = ?`
	// insertSummaryStatement names the summary an end named on its turn's
	// row ([executorkeep.Ending.Summary]); releaseSummaryStatement takes one
	// turn's off with its row's session or its row, and seatSummariesStatement
	// every one a removed seat's rows keep.
	insertSummaryStatement = `
		INSERT INTO executor_session_summaries (agent_handle, turn_id, object, object_hash, object_size,
			content_key, harness, session_id, kept_at, bytes, kept_bytes, cut, launch_seq, capture_seq, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`
	releaseSummaryStatement = `
		DELETE FROM executor_session_summaries INDEXED BY ` + summaryKey + `
		WHERE agent_handle = ? AND turn_id = ?`
	seatSummariesStatement = `DELETE FROM executor_session_summaries WHERE agent_handle = ?`

	// tombStatement writes a turn's tombstone, keeping the first one a turn
	// was given.
	tombStatement = `
		INSERT INTO executor_session_tombs
			(agent_handle, turn_id, conversation_key, at_seq, at, reason)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_handle, turn_id) DO NOTHING`

	// deleteSessionStatement and deleteTombStatement remove one turn's row
	// and its tombstone past the retention.
	deleteSessionStatement = `
		DELETE FROM executor_sessions INDEXED BY ` + sessionKey + ` WHERE agent_handle = ? AND turn_id = ?`
	deleteTombStatement = `
		DELETE FROM executor_session_tombs WHERE agent_handle = ? AND turn_id = ?`

	// seatLiveStatement is a removed seat's turns that had not ended, in
	// the order of their key.
	seatLiveStatement = `
		SELECT turn_id, conversation_key FROM executor_sessions
		WHERE agent_handle = ? AND end_seq IS NULL ORDER BY turn_id`

	// seatRowsStatement deletes every row a removed seat holds.
	seatRowsStatement = `DELETE FROM executor_sessions WHERE agent_handle = ?`

	// removeSeatStatement records where a seat's rows were removed, moving
	// only forward.
	removeSeatStatement = `
		INSERT INTO executor_seat_removals (agent_handle, at_seq, at)
		VALUES (?, ?, ?)
		ON CONFLICT (agent_handle) DO UPDATE SET
			at_seq = excluded.at_seq, at = excluded.at
		WHERE excluded.at_seq > executor_seat_removals.at_seq`

	// forgetRemovalStatement deletes a seat's record of its removal past
	// the retention's cutoff.
	forgetRemovalStatement = `
		DELETE FROM executor_seat_removals WHERE agent_handle = ? AND at <= ?`
)

// sessionRow is what a decide and an apply read of one turn's row.
type sessionRow struct {
	conversationKey string
	workKey         string
	sessionID       string
	launchSeq       int64
	captureSeq      int64
	readThrough     int64
	absorbs         string
	ended           bool
	endSeq          int64
	hasObject       bool
	object          string
	objectHash      string
	objectSize      int64
	baseTurn        string
	lastAt          int64
	emails          executorkeep.EmailHeld
}

// holds is what row's turn, of conversation, holds of its agent's emails now that a record says more.
func (row sessionRow) holds(conversation string, more executorkeep.EmailHeld) string {
	return string(holding(conversation, row.emails).With(more))
}

// holding is what a turn of conversation that holds more has of its agent's emails: its own
// conversation's too, which a row says like any other so that a read asks one thing of it. A RECORD SAYS IT
// AS WELL, though its applier adds it: an older build, which keeps no such column, then retains the record
// rather than hold a row that says nothing once it is upgraded.
func holding(conversation string, more executorkeep.EmailHeld) executorkeep.EmailHeld {
	return executorkeep.EmailOf(conversation).With(more)
}

// readSession is one turn's row, and false where there is none.
func readSession(ctx context.Context, tx *sql.Tx, handle, turn string) (sessionRow, bool, error) {
	var (
		row    sessionRow
		endSeq sql.NullInt64
		object sql.NullString
	)
	err := tx.QueryRowContext(ctx, readSessionStatement, handle, turn).Scan(
		&row.conversationKey, &row.workKey, &row.sessionID, &row.launchSeq, &row.captureSeq,
		&row.readThrough, &row.absorbs, &endSeq, &object, &row.objectHash, &row.objectSize,
		&row.baseTurn, &row.lastAt, &row.emails)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return sessionRow{}, false, nil
	case err != nil:
		return sessionRow{}, false, fmt.Errorf("executordomain: read %s's turn %s: %w",
			handle, turn, err)
	}
	row.ended, row.endSeq = endSeq.Valid, endSeq.Int64
	row.hasObject, row.object = object.Valid, object.String
	return row, true, nil
}

// tombRow is one turn's tombstone.
type tombRow struct {
	conversationKey string
	at              int64
}

// readTomb is one turn's tombstone, and false where there is none.
func readTomb(ctx context.Context, tx *sql.Tx, handle, turn string) (tombRow, bool, error) {
	var tomb tombRow
	err := tx.QueryRowContext(ctx, readTombStatement, handle, turn).Scan(
		&tomb.conversationKey, &tomb.at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return tombRow{}, false, nil
	case err != nil:
		return tombRow{}, false, fmt.Errorf("executordomain: read %s's tombstone of "+
			"turn %s: %w", handle, turn, err)
	}
	return tomb, true, nil
}

// readRemoval is the packed position a seat's rows were last removed at, zero
// where they never were (or that removal is past the retention).
func readRemoval(ctx context.Context, tx *sql.Tx, handle string) (int64, error) {
	var at int64
	err := tx.QueryRowContext(ctx, readRemovalStatement, handle).Scan(&at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("executordomain: read seat %s's removal: %w", handle, err)
	}
	return at, nil
}

// newer reports whether a capture's ordinals are past the row's: a later
// launch, or a later capture of the same launch.
func newer(launch, capture, rowLaunch, rowCapture int64) bool {
	return launch > rowLaunch || (launch == rowLaunch && capture > rowCapture)
}

// sameWork reports whether a record's work key agrees with the row's: A TURN
// HAS ONE UNIT OF WORK, the first non-empty key any record about it carried,
// and a record naming another is about some other dispatch. An empty key on
// either side claims nothing.
func sameWork(rowKey, recordKey string) bool {
	return rowKey == "" || recordKey == "" || rowKey == recordKey
}

// nameable reports whether a capture names an object every reader of the row
// can parse: a key in the store's canonical spelling and a SHA-256 digest. A row
// naming anything else would fail the collector, its audit, the backup and every
// head and page read of the seat, on every node, for as long as it stays.
func nameable(object, hash string) bool {
	_, keyErr := objstore.ParseKey(object)
	_, hashErr := objstore.ParseHash(hash)
	return keyErr == nil && hashErr == nil
}

// canonicalTurn reports whether s is a turn id in its one spelling: a UUID in
// canonical lowercase form. A run is keyed by its id as the engine minted it,
// so a turn spelled two ways (braced, uppercase, a URN, undashed) would be two
// rows, two conversation subjects and two associated data for one run, and the
// retention's check of the run's liveness would miss the other spelling.
func canonicalTurn(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

// absorbsOf is the turns a capture says its first read handed out, checked,
// and whether they could be: at most [MaxAbsorbs] canonical turn ids, none
// twice, never the capturing turn's own, and only beside a read
// ([Capture.ReadThrough]) they were handed out by.
func absorbsOf(turns []string, own string, readThrough int64) ([]string, bool) {
	if len(turns) == 0 {
		return nil, true
	}
	if readThrough <= 0 || len(turns) > MaxAbsorbs {
		return nil, false
	}
	seen := make(map[string]bool, len(turns))
	for _, t := range turns {
		if !canonicalTurn(t) || t == own || seen[t] {
			return nil, false
		}
		seen[t] = true
	}
	return turns, true
}

// heldServed is the other conversations an end served that a row can name, in
// order, and what was left out of served: a key past its bound or none at all,
// one named twice, the turn's own, and each past [MaxServed]. One bad key never
// costs the others theirs.
func heldServed(served []string, own string) ([]string, []executorkeep.Left) {
	var (
		held []string
		left []executorkeep.Left
	)
	for _, key := range served {
		why := ""
		switch err := checkText("the key", key, ConversationKeyMaxBytes); {
		case key == "":
			why = "a conversation with no key"
		case key == own:
			why = "the turn's own conversation"
		case slices.Contains(held, key):
			why = "a conversation named twice"
		case err != nil:
			why = err.Error()
		case len(held) == MaxServed:
			why = fmt.Sprintf("a conversation past the %d an end names", MaxServed)
		}
		if why != "" {
			left = append(left, executorkeep.Left{Part: "served", Why: why})
			continue
		}
		held = append(held, key)
	}
	return held, left
}

// held is the end as its row can hold it, and each part that had to be left out
// ([executorkeep.Ending.Held], and the same for what stands beside the ending).
// READS NOTHING BUT THE RECORD, so every node leaves out the same.
func (p End) held() (End, []executorkeep.Left) {
	ending, left := p.Ending.Held()
	p.Ending = ending
	if len(p.AskExcerpt) > AskExcerptMaxBytes {
		left = append(left, executorkeep.Left{Part: "ask_excerpt",
			Why: fmt.Sprintf("it is %d bytes and the maximum is %d", len(p.AskExcerpt), AskExcerptMaxBytes)})
		p.AskExcerpt = ""
	}
	if !executorkeep.WorkItemWithin(p.WorkItem) {
		left = append(left, executorkeep.Left{Part: "work_item",
			Why: fmt.Sprintf("it is no reference of at most %d bytes that JSON writes as themselves",
				executorkeep.WorkItemMaxBytes)})
		p.WorkItem = ""
	}
	if !p.WorkedFor.Within() {
		left = append(left, executorkeep.Left{Part: "worked_for",
			Why: fmt.Sprintf("its kind is no word, its name is past %d bytes, or whose words came with it past %d",
				executorkeep.ActorMaxBytes, executorkeep.EmailHeldMaxBytes)})
		p.WorkedFor = nil
	}
	served, more := heldServed(p.Served, p.ConversationKey)
	p.Served = served
	return p, append(left, more...)
}

// splitAbsorbs reads a row's absorbs column back: turn ids a comma apart,
// which a canonical turn id never holds.
func splitAbsorbs(column string) []string {
	if column == "" {
		return nil
	}
	return strings.Split(column, ",")
}

// seatPlan is which ended turns' sessions a capture of size bytes and media on
// turn must release for the seat to hold budget, and whether it fits at all. A
// media object counts once however many rows, the capture's included, name it.
//
// THE OLDEST ENDINGS GO FIRST, never a live turn's session (its next launch
// continues it), this turn's own (being replaced) or a base another live turn
// holds ([heldBases]). A base THIS turn holds is released: this capture is the
// turn's first landed one and lifts the hold, its own session now holding all
// the base did, which is what lets a seat at its budget's floor take a
// continued turn's first capture at all. An end's position is unique, so every
// node releases the same sessions; none fitting, the capture is refused whole.
func seatPlan(ctx context.Context, tx *sql.Tx, handle, turn string, size int64, media []CaptureMedia,
	budget int64) ([]string, bool, error) {

	var occupied int64
	if err := tx.QueryRowContext(ctx, seatBytesStatement, handle, turn).Scan(&occupied); err != nil {
		return nil, false, fmt.Errorf("executordomain: read %s's session bytes: %w", handle, err)
	}
	named, err := seatMediaOf(ctx, tx, handle, turn)
	if err != nil {
		return nil, false, err
	}
	for _, m := range media {
		named.name(turn, m.Object, m.ObjectSize)
	}
	need := occupied + size + named.bytes()
	if need <= budget {
		return nil, true, nil
	}
	// The holds (a handful) are read whole first, so no statement runs while
	// the walk's rows are open.
	holds, err := heldBases(ctx, tx, handle, turn)
	if err != nil {
		return nil, false, err
	}
	rows, queryErr := tx.QueryContext(ctx, seatReleasableStatement, handle, turn)
	if queryErr != nil {
		return nil, false, fmt.Errorf("executordomain: read %s's ended sessions: %w",
			handle, queryErr)
	}
	defer func() { _ = rows.Close() }()
	var release []string
	for rows.Next() {
		var (
			ended string
			bytes int64
		)
		if scanErr := rows.Scan(&ended, &bytes); scanErr != nil {
			return nil, false, scanErr
		}
		if holds[ended] {
			continue
		}
		release = append(release, ended)
		if need -= bytes + named.release(ended); need <= budget {
			return release, true, rows.Err()
		}
	}
	return nil, false, rows.Err()
}

// seatMedia is the media objects a seat's rows name, each counted once: the
// turns naming it and its size.
type seatMedia struct {
	namers map[string]map[string]bool
	sizes  map[string]int64
	byTurn map[string][]string
}

// seatMediaOf is every media object the seat's turns other than turn name,
// read whole and closed before the budget's release walk opens its rows.
func seatMediaOf(ctx context.Context, tx *sql.Tx, handle, turn string) (*seatMedia, error) {
	out := &seatMedia{namers: map[string]map[string]bool{}, sizes: map[string]int64{},
		byTurn: map[string][]string{}}
	rows, err := tx.QueryContext(ctx, seatMediaStatement, handle, turn)
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the media %s's sessions name: %w", handle, err)
	}
	for rows.Next() {
		var (
			namer, object string
			size          int64
		)
		if scanErr := rows.Scan(&namer, &object, &size); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out.name(namer, object, size)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// name counts object as named by turn.
func (m *seatMedia) name(turn, object string, size int64) {
	if m.namers[object] == nil {
		m.namers[object], m.sizes[object] = map[string]bool{}, size
	}
	m.namers[object][turn] = true
	m.byTurn[turn] = append(m.byTurn[turn], object)
}

// bytes is every named object's size, each once.
func (m *seatMedia) bytes() int64 {
	var total int64
	for object := range m.namers {
		total += m.sizes[object]
	}
	return total
}

// release takes turn's rows off, answering the bytes of each object no row
// names any more.
func (m *seatMedia) release(turn string) int64 {
	var freed int64
	for _, object := range m.byTurn[turn] {
		delete(m.namers[object], turn)
		if len(m.namers[object]) == 0 {
			delete(m.namers, object)
			freed += m.sizes[object]
		}
	}
	delete(m.byTurn, turn)
	return freed
}

// carryGone is the digest of the first media a capture carries that neither the
// turn's own row nor the base that row holds names, live and as the capture
// names it, or "" where every carry is found (ADR-0027's amendment "a session's
// media, carried"). A row naming media names its object, so a found carry is
// live. The writer refuses by it ([ErrCarryGone]) and the apply repeats it.
func carryGone(ctx context.Context, tx *sql.Tx, handle, turn string, row sessionRow, found bool,
	media []CaptureMedia) (string, error) {

	var base string
	if found && executorkeep.BaseHeld(row.ended, row.launchSeq) {
		base = row.baseTurn
	}
	for _, m := range media {
		if !m.Carried {
			continue
		}
		named, err := mediaNamed(ctx, tx, handle, turn, m)
		if err == nil && !named && base != "" {
			named, err = mediaNamed(ctx, tx, handle, base, m)
		}
		if err != nil || !named {
			return m.Digest, err
		}
	}
	return "", nil
}

// mediaNamed reports whether turn's row names m: its digest, on the very object.
func mediaNamed(ctx context.Context, tx *sql.Tx, handle, turn string, m CaptureMedia) (bool, error) {
	var (
		object, hash, contentKey string
		size                     int64
	)
	err := tx.QueryRowContext(ctx, mediaNamedStatement, handle, turn, m.Digest).Scan(
		&object, &hash, &size, &contentKey)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read %s's media %s of turn %s: %w", handle, m.Digest,
			turn, err)
	}
	return object == m.Object && hash == m.ObjectHash && size == m.ObjectSize && contentKey == m.ContentKey, nil
}

// mediaWellFormed reports whether a capture's media set is one every reader of
// its rows parses ([checkMedia]'s shape): within the cap, each digest and
// object once, never the session's own object, beside an archive size
// [archiveSized] takes.
func mediaWellFormed(p Capture) bool {
	if len(p.Media) > executorkeep.MediaMaxCount || !archiveSized(len(p.Media), p.ArchiveBytes) {
		return false
	}
	digests := make(map[string]bool, len(p.Media))
	objects := map[string]bool{p.Object: true}
	for _, m := range p.Media {
		if !executorkeep.ValidMediaDigest(m.Digest) || digests[m.Digest] || objects[m.Object] ||
			m.ObjectSize <= 0 || !nameable(m.Object, m.ObjectHash) {
			return false
		}
		digests[m.Digest], objects[m.Object] = true, true
	}
	return true
}

// archiveSized reports whether a capture naming media media objects states
// the archive they restore to as one a take writes ([Capture.ArchiveBytes]):
// 1 to [executorkeep.ArchiveMaxBytes] beside media, and none beside none.
func archiveSized(media int, archiveBytes int64) bool {
	return archiveBytes >= 0 && archiveBytes <= executorkeep.ArchiveMaxBytes && (archiveBytes > 0) == (media > 0)
}

// shedWellFormed reports whether a capture's shed plan files are what a pack
// names ([executorkeep.ShedPlans.Within]), or none.
func shedWellFormed(shed *executorkeep.ShedPlans) bool { return shed == nil || shed.Within() }

// shedColumn is the shed_plans column's value of shed: its JSON, "" for none.
// A well-formed shed always marshals ([shedWellFormed] is checked first).
func shedColumn(shed *executorkeep.ShedPlans) string {
	if shed == nil {
		return ""
	}
	b, err := json.Marshal(shed)
	if err != nil {
		return ""
	}
	return string(b)
}

// plainSized reports whether a capture states its plaintext as a take does
// ([Capture.PlainBytes]): 0 to [executorkeep.SessionPlainMaxBytes].
func plainSized(plain int64) bool { return plain >= 0 && plain <= executorkeep.SessionPlainMaxBytes }

// nameMedia replaces the media a turn's row names with its capture's whole set.
func nameMedia(ctx context.Context, tx *sql.Tx, c applyContext, p Capture) (int, error) {
	written, err := dropMedia(ctx, tx, c, p.Handle, p.Turn)
	if err != nil {
		return written, err
	}
	for _, m := range p.Media {
		res, insertErr := tx.ExecContext(ctx, insertMediaStatement, p.Handle, p.Turn, m.Digest, m.Object,
			m.ObjectHash, m.ObjectSize, m.ContentKey, c.packed)
		if insertErr != nil {
			return written, fmt.Errorf("executordomain: name %s's media %s of turn %s at %s: %w",
				p.Handle, m.Digest, p.Turn, c.position, insertErr)
		}
		written += affected(res)
	}
	return written, nil
}

// dropMedia takes every media object off one turn's row, for a capture naming
// its whole set again ([nameMedia]); a release takes them with the rest of
// what the session keeps apart ([releaseSessionObjects]).
func dropMedia(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn string) (int, error) {
	res, err := tx.ExecContext(ctx, turnMediaStatement, handle, turn)
	if err != nil {
		return 0, fmt.Errorf("executordomain: drop %s's media of turn %s at %s: %w",
			handle, turn, c.position, err)
	}
	return affected(res), nil
}

// releaseSessionObjects takes off what goes with one turn's session, or with
// every session of handle's seat where turn is "": its media and the sealed
// box the turn left (ADR-0204). THE ONE RELEASE every site taking a session off
// a row, or deleting the row, calls (the seat's budget, a retirement, an
// absorption or a dedupe, the retention and the seat's removal), so no site can
// take the session and leave what was kept for it: a box archive outliving its
// session is one no next turn continues, kept for its seven days. A capture
// replacing its row's media is no release ([nameMedia]).
func releaseSessionObjects(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn string) (int, error) {
	statements, args := []string{turnMediaStatement, turnArchiveStatement}, []any{handle, turn}
	if turn == "" {
		statements, args = []string{seatMediaDeleteStatement, seatArchivesStatement}, []any{handle}
	}
	written := 0
	for _, statement := range statements {
		res, err := tx.ExecContext(ctx, statement, args...)
		if err != nil {
			return written, fmt.Errorf("executordomain: release what %s's session of turn %q keeps "+
				"apart at %s: %w", handle, turn, c.position, err)
		}
		written += affected(res)
	}
	return written, nil
}

// held reports whether a live turn of handle's seat other than except holds
// turn as its base: its row names turn, has not ended and has landed no
// capture of its own. What every release of one row asks before it takes it.
func held(ctx context.Context, tx *sql.Tx, handle, turn, except string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, heldStatement, handle, turn, except).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read whether %s's turn %s is held: %w",
			handle, turn, err)
	}
	return true, nil
}

// served reports whether turn of handle's seat serves a conversation beyond its
// own: conversationKey, or any where it is "". What an absorption or a dedupe
// in the turn's own conversation asks before it takes the turn's row, and what
// a begin asks of a base read as served.
func served(ctx context.Context, tx *sql.Tx, handle, turn, conversationKey string) (bool, error) {
	statement, args := servesAnyStatement, []any{handle, turn}
	if conversationKey != "" {
		statement, args = servesStatement, append(args, conversationKey)
	}
	var one int
	err := tx.QueryRowContext(ctx, statement, args...).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("executordomain: read the conversations %s's turn %s serves: %w",
			handle, turn, err)
	}
	return true, nil
}

// heldBases is every base the live turns of handle's seat other than except
// hold, read in one pass of the bases' index.
func heldBases(ctx context.Context, tx *sql.Tx, handle, except string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, heldBasesStatement, handle, except)
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the bases %s's live turns hold: %w", handle, err)
	}
	out := map[string]bool{}
	for rows.Next() {
		var base string
		if scanErr := rows.Scan(&base); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out[base] = true
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// baseStands is why a begin's base cannot be held, or "" where it can: the base
// turn's row is still there, ended at or before the read that saw it, in the
// begin's conversation or serving it ([served]), and naming the very session
// that read saw. The apply
// decides the row's base by it, and the writer says by it why a begin holds
// nothing.
//
// Anything else is a base that moved between the read and the record (absorbed,
// deduped, released past the budget, deleted by the retention, or its seat
// removed), so the begin holds nothing rather than a row naming another session.
func baseStands(ctx context.Context, tx *sql.Tx, handle, conversationKey string,
	readThrough int64, baseTurn, object, hash string) (string, error) {

	row, found, err := readSession(ctx, tx, handle, baseTurn)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "the base turn's row is gone: another turn's end absorbed or deduped it, " +
			"the retention deleted it or its seat was removed", nil
	case !row.ended || row.endSeq > readThrough:
		return "the base turn's row is not the ended turn the read saw", nil
	case row.conversationKey != conversationKey:
		serves, servesErr := served(ctx, tx, handle, baseTurn, conversationKey)
		if servesErr != nil || !serves {
			return "the base turn is another conversation's, and no longer serves this one", servesErr
		}
	}
	if !row.hasObject || row.object != object || row.objectHash != hash {
		return "the base turn's row no longer names the session the read saw: the seat's " +
			"budget or its turn's end released it", nil
	}
	return "", nil
}

// expiredIn reports whether a turn has a row or a tombstone in conversation
// whose last instant is at or before cutoff (a broker instant as the estate
// stores one): what a retention delete removes, decided by the writer and again
// by the applier.
//
// A TURN THAT NEVER ENDED IS TAKEN TOO: the duty never nominates a turn whose
// run the fleet still holds, so such a row lost its end, and only the retention
// bounds it. A ROW A LIVE TURN HOLDS AS ITS BASE IS NOT, however old ([held]); a
// lost holder is ended within [LostAfter], so a later pass takes the row.
func expiredIn(ctx context.Context, tx *sql.Tx, handle, conversationKey, turn string,
	cutoff int64) (bool, error) {

	row, found, err := readSession(ctx, tx, handle, turn)
	if err != nil {
		return false, err
	}
	if found {
		if row.conversationKey != conversationKey || row.lastAt > cutoff {
			return false, nil
		}
		holds, holdErr := held(ctx, tx, handle, turn, turn)
		return !holds, holdErr
	}
	marker, tombed, tombErr := readTomb(ctx, tx, handle, turn)
	if tombErr != nil || !tombed {
		return false, tombErr
	}
	return marker.conversationKey == conversationKey && marker.at <= cutoff, nil
}

// applyConversation dispatches a record on a conversation's subject.
//
// THE SUBJECT IS HELD TO THE PAYLOAD: a record whose payload names a turn of
// another conversation than the subject it was arbitrated on writes nothing,
// because the arbitration it passed was about a different object.
func applyConversation(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	on := func(handle, conversationKey, turn string, apply func() (int, error)) (int, error) {
		if !c.on(ConversationSubject(handle, conversationKey, turn)) {
			return c.refused(handle, turn, "it was published on another subject than the conversation it names")
		}
		return apply()
	}
	switch p := payload.(type) {
	case Begin:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyBegin(ctx, tx, c, p) })
	case Capture:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyCapture(ctx, tx, c, p) })
	case End:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyEnd(ctx, tx, c, p) })
	case Delete:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyDelete(ctx, tx, c, p) })
	case BoxArchive:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyBoxArchive(ctx, tx, c, p) })
	case PlansReset:
		return on(p.Handle, p.ConversationKey, p.Turn, func() (int, error) { return applyPlansReset(ctx, tx, c, p) })
	}
	return 0, fmt.Errorf("executordomain: the %s record at %s carries a %T",
		c.record.Op, c.position, payload)
}

// flag is a boolean as the estate stores one.
func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}

// on reports whether the record was published on subject.
func (c applyContext) on(subject Subject) bool { return c.record.Subject == subject }

// otherThanItsRow is what is wrong with a record about a turn whose row says
// otherwise: a turn is of one conversation and one unit of work, first to last.
const otherThanItsRow = "it names another conversation or unit of work than its turn's row"

// leftOut names the parts an end is kept without, and why.
func leftOut(left []executorkeep.Left) string {
	said := make([]string, 0, len(left))
	for _, l := range left {
		said = append(said, l.Part+" ("+l.Why+")")
	}
	return strings.Join(said, ", ")
}

// captureFault is what is wrong with a capture no build may record, "" for none.
func captureFault(p Capture) string {
	why := unnamed(p.Handle, p.Turn)
	_, absorbs := absorbsOf(p.Absorbs, p.Turn, p.ReadThrough)
	switch {
	case why != "":
		return why
	case p.ObjectSize <= 0 || !nameable(p.Object, p.ObjectHash):
		return "its object, object_hash or object_size names no object a reader can open"
	case p.SeatBudget <= 0:
		return "its seat_budget is none"
	case p.ContextTokens < 0:
		return "its context_tokens are below none"
	case !plainSized(p.PlainBytes):
		return "its plain_bytes are not what a take states"
	case !absorbs:
		return "its absorbs are not what a head read hands out"
	case !mediaWellFormed(p):
		return "its media or archive_bytes are not what a capture keeps"
	case !shedWellFormed(p.ShedPlans):
		return "its shed_plans are not what a pack names"
	}
	return ""
}

// beginFault is what is wrong with a begin no build may record, "" for none.
func beginFault(p Begin) string {
	why := unnamed(p.Handle, p.Turn)
	absorbs, wellFormed := absorbsOf(p.Absorbs, p.Turn, p.ReadThrough)
	switch {
	case why != "":
		return why
	case p.ConversationKey == "":
		return "it names no conversation"
	case p.ReadThrough <= 0:
		return "its read_through names no read"
	case !wellFormed:
		return "its absorbs are not what a head read hands out"
	case !p.baseShaped(absorbs):
		return "its base_turn, base_object or base_hash is no session its read handed out"
	}
	return ""
}

// applyCapture names a new object for a live turn, releasing the seat's
// oldest ended sessions first where its budget needs the room.
//
// A CAPTURE NAMING WHAT NO READER CAN PARSE WRITES NOTHING ([nameable],
// [absorbsOf]): the writer refuses it too, and the applier holds a record that
// skipped the writer to the rule rather than write a row every reader fails on.
func applyCapture(ctx context.Context, tx *sql.Tx, c applyContext, p Capture) (int, error) {
	if why := captureFault(p); why != "" {
		return c.refused(p.Handle, p.Turn, why)
	}
	// THE SEAT'S REMOVAL FIRST: a capture decided before a removal it did
	// not see is a turn of the seat the company removed, whether or not the
	// removal found a row of it to tombstone.
	removal, err := readRemoval(ctx, tx, p.Handle)
	if err != nil {
		return 0, err
	}
	if removal > p.SeenRemoval {
		return 0, nil
	}
	if _, tombed, tombErr := readTomb(ctx, tx, p.Handle, p.Turn); tombErr != nil || tombed {
		return 0, tombErr
	}
	row, found, err := readSession(ctx, tx, p.Handle, p.Turn)
	if err != nil {
		return 0, err
	}
	if found && (row.conversationKey != p.ConversationKey || !sameWork(row.workKey, p.WorkKey)) {
		return c.refused(p.Handle, p.Turn, otherThanItsRow)
	}
	if found && (row.ended || !newer(p.LaunchSeq, p.CaptureSeq, row.launchSeq, row.captureSeq)) {
		return 0, nil
	}
	// A CARRY IS FOUND BEFORE ANY RELEASE, which may take the base it names.
	if gone, goneErr := carryGone(ctx, tx, p.Handle, p.Turn, row, found, p.Media); goneErr != nil || gone != "" {
		return 0, goneErr
	}
	release, fits, err := seatPlan(ctx, tx, p.Handle, p.Turn, p.ObjectSize, p.Media, p.SeatBudget)
	if err != nil || !fits {
		return 0, err
	}
	written := 0
	for _, turn := range release {
		// THE OBJECT GOES AND THE ENDING STAYS: the budget bounds bytes in
		// the object store, and the ending is the account no transcript carries.
		res, releaseErr := tx.ExecContext(ctx, releaseStatement, c.packed, p.Handle, turn)
		if releaseErr != nil {
			return written, fmt.Errorf("executordomain: release %s's session of turn %s "+
				"at %s: %w", p.Handle, turn, c.position, releaseErr)
		}
		written += affected(res)
		n, releaseErr := releaseSessionObjects(ctx, tx, c, p.Handle, turn)
		if releaseErr != nil {
			return written, releaseErr
		}
		written += n
	}
	// THE TURN'S FIRST READ AND ITS WORK KEY STAND, decided here from the
	// row: a relaunch reads the turn's own row, not the head, and the work key
	// is the first non-empty one any record about the turn carried.
	readThrough, absorbed, work := p.ReadThrough, strings.Join(p.Absorbs, ","), p.WorkKey
	var res sql.Result
	if found {
		if row.readThrough > 0 {
			readThrough, absorbed = row.readThrough, row.absorbs
		}
		if row.workKey != "" {
			work = row.workKey
		}
		res, err = tx.ExecContext(ctx, updateCaptureStatement,
			work, p.Harness, p.HarnessVersion, p.Entry, p.SessionID, p.Object, p.ObjectHash, p.ObjectSize,
			p.ContentKey, p.ArchiveFormat, p.LaunchSeq, p.CaptureSeq, p.Home, p.Workspace,
			p.ContextTokens, flag(p.Interrupted), flag(p.Trimmed), shedColumn(p.ShedPlans), p.ArchiveBytes,
			p.PlainBytes, c.at(), readThrough, absorbed, c.at(), c.packed, row.holds(p.ConversationKey, p.Emails),
			p.Handle, p.Turn, c.packed)
	} else {
		res, err = tx.ExecContext(ctx, insertCaptureStatement,
			p.Handle, p.Turn, p.ConversationKey, work, p.Harness, p.HarnessVersion, p.Entry,
			p.SessionID, p.Object, p.ObjectHash, p.ObjectSize, p.ContentKey, p.ArchiveFormat,
			p.LaunchSeq, p.CaptureSeq, p.Home, p.Workspace, p.ContextTokens, flag(p.Interrupted),
			flag(p.Trimmed), shedColumn(p.ShedPlans), p.ArchiveBytes, p.PlainBytes, c.at(), readThrough, absorbed,
			c.at(), c.packed, c.packed, row.holds(p.ConversationKey, p.Emails))
	}
	if err != nil {
		return written, fmt.Errorf("executordomain: record %s's capture of turn %s at %s: %w",
			p.Handle, p.Turn, c.position, err)
	}
	if affected(res) == 0 {
		return written, nil
	}
	n, err := nameMedia(ctx, tx, c, p)
	return written + affected(res) + n, err
}

// applyBegin records a turn's first read of its conversation and the base that
// read froze, which the row holds while it is live and has landed no capture.
// It repeats the decide's guards ([Writer.Begin]) in log order:
//   - the shape: a read, its turns as [absorbsOf] holds them, and a base among
//     them naming a parseable session ([Begin.baseShaped]), or none;
//   - no seat removal newer than the decide saw, and no tombstone of the turn;
//   - no row, or a live one of the same conversation and work with no read
//     yet: a turn's FIRST READ STANDS, so a retried or late begin writes nothing;
//   - a base held only where [baseStands], else written as none.
//
// Begins, ends and retention deletes share one subject, so the log's first
// decides: an end first leaves no base, a begin first holds it ([held]).
func applyBegin(ctx context.Context, tx *sql.Tx, c applyContext, p Begin) (int, error) {
	if why := beginFault(p); why != "" {
		return c.refused(p.Handle, p.Turn, why)
	}
	removal, err := readRemoval(ctx, tx, p.Handle)
	if err != nil {
		return 0, err
	}
	if removal > p.SeenRemoval {
		return 0, nil
	}
	if _, tombed, tombErr := readTomb(ctx, tx, p.Handle, p.Turn); tombErr != nil || tombed {
		return 0, tombErr
	}
	row, found, err := readSession(ctx, tx, p.Handle, p.Turn)
	if err != nil {
		return 0, err
	}
	if found && (row.conversationKey != p.ConversationKey || !sameWork(row.workKey, p.WorkKey)) {
		return c.refused(p.Handle, p.Turn, otherThanItsRow)
	}
	if found && (row.ended || row.readThrough > 0) {
		return 0, nil
	}
	base := p.BaseTurn
	if base != "" {
		why, standErr := baseStands(ctx, tx, p.Handle, p.ConversationKey, p.ReadThrough,
			p.BaseTurn, p.BaseObject, p.BaseHash)
		if standErr != nil {
			return 0, standErr
		}
		if why != "" {
			base = ""
		}
	}
	absorbed := strings.Join(p.Absorbs, ",")
	var res sql.Result
	if found {
		work := p.WorkKey
		if row.workKey != "" {
			work = row.workKey
		}
		res, err = tx.ExecContext(ctx, updateBeginStatement,
			work, p.ReadThrough, absorbed, base, c.packed, row.holds(p.ConversationKey, p.Emails),
			p.Handle, p.Turn, c.packed)
	} else {
		res, err = tx.ExecContext(ctx, insertBeginStatement,
			p.Handle, p.Turn, p.ConversationKey, p.WorkKey, p.ReadThrough, absorbed, base,
			c.at(), c.packed, c.packed, row.holds(p.ConversationKey, p.Emails))
	}
	if err != nil {
		return 0, fmt.Errorf("executordomain: record %s's begin of turn %s at %s: %w",
			p.Handle, p.Turn, c.position, err)
	}
	return affected(res), nil
}

// baseShaped reports a begin's base as a read hands one out: none at all, or one
// of absorbs naming a session every reader can parse ([nameable]). [absorbsOf]
// passes only canonical turn ids other than the beginning turn's, so a base
// among them needs no test of either.
func (p Begin) baseShaped(absorbs []string) bool {
	if p.BaseTurn == "" {
		return p.BaseObject == "" && p.BaseHash == ""
	}
	return slices.Contains(absorbs, p.BaseTurn) && nameable(p.BaseObject, p.BaseHash)
}

// endBody is an end's payload with its ending as the bytes the record carries,
// which the row keeps exactly: every node writes the bytes the record holds,
// whatever its own build would encode the same ending as.
type endBody struct {
	Ending json.RawMessage `json:"ending"`
}

// endingBytes is the ending a record carries as its row keeps it: the record's
// own bytes, or, where a part of it was left out ([executorkeep.Ending.Held]),
// the record's own members but those, never the struct encoded again, which
// would drop what a newer build wrote beside them.
func endingBytes(mutation json.RawMessage, left []executorkeep.Left) (string, error) {
	var body endBody
	if err := json.Unmarshal(mutation, &body); err != nil {
		return "", err
	}
	if len(left) == 0 {
		return string(body.Ending), nil
	}
	members := map[string]json.RawMessage{}
	if err := json.Unmarshal(body.Ending, &members); err != nil {
		return "", err
	}
	// FOLDED, as the decoder matched the member to the field it was judged as.
	maps.DeleteFunc(members, func(key string, _ json.RawMessage) bool {
		return slices.ContainsFunc(left, func(l executorkeep.Left) bool { return strings.EqualFold(l.Part, key) })
	})
	kept, err := json.Marshal(members)
	return string(kept), err
}

// applyEnd stamps how a turn ended and tombstones it; with a row it absorbs
// what the turn's first launch was handed and dedupes on the work key.
//
// THE END IS AUTHORITATIVE FOR THE WORK KEY: a keyless row takes the end's, so
// the next attempt at the work finds this one to dedupe; an end naming another
// key than the row's writes nothing, as the decide refuses it.
//
// THE ROW KEEPS THE SESSION IT NAMES, whatever unkept attempt the end names: it
// holds the turn up to it, and reads as one the turn went on past
// ([Session.WentOn]). A PART OUTSIDE ITS BOUNDS IS LEFT OUT ALONE ([End.held]).
func applyEnd(ctx context.Context, tx *sql.Tx, c applyContext, p End) (int, error) {
	if why := unnamed(p.Handle, p.Turn); why != "" {
		return c.refused(p.Handle, p.Turn, why)
	}
	p, left := p.held()
	if _, tombed, tombErr := readTomb(ctx, tx, p.Handle, p.Turn); tombErr != nil || tombed {
		return 0, tombErr
	}
	row, found, err := readSession(ctx, tx, p.Handle, p.Turn)
	if err != nil {
		return 0, err
	}
	if found && (row.conversationKey != p.ConversationKey || !sameWork(row.workKey, p.WorkKey)) {
		return c.refused(p.Handle, p.Turn, otherThanItsRow)
	}
	if found && row.ended {
		return 0, nil
	}
	if !found {
		// A TURN WITH NO ROW HAD NOTHING FOR A REMOVAL TO TOMBSTONE, so its
		// end is held to the removal it saw. A row needs no such check: the
		// removal deleted every row, so one now is the seat's next tenure's,
		// written by a record already held to the removal it saw.
		removal, removalErr := readRemoval(ctx, tx, p.Handle)
		if removalErr != nil {
			return 0, removalErr
		}
		if removal > p.SeenRemoval {
			return 0, nil
		}
	}
	if len(left) > 0 {
		c.malformed(p.Handle, p.Turn, "it ends the turn without "+leftOut(left))
	}
	ending, err := endingBytes(c.record.Mutation, left)
	if err != nil {
		return 0, fmt.Errorf("executordomain: the end at %s: %w", c.position, err)
	}
	work := p.WorkKey
	if found && row.workKey != "" {
		work = row.workKey
	}
	delivered := p.Ending.Delivered
	written := 0
	// ONLY A TURN WHOSE ROW KEEPS A SESSION ABSORBS AND DEDUPES: no other holds what
	// its read handed out, so those turns are told again rather than lost with it.
	keepsSession := found && row.hasObject &&
		!slices.ContainsFunc(p.Ending.SpentSessions, func(s executorkeep.SpentSession) bool {
			return s.Session == row.sessionID
		})
	if keepsSession && p.ConversationKey != "" {
		absorbed, merged, absorbErr := absorb(ctx, tx, c, p, work, row)
		if absorbErr != nil {
			return 0, absorbErr
		}
		written += absorbed
		delivered = delivered || merged
	}
	var worked executorkeep.WorkedFor
	if p.WorkedFor != nil {
		worked = *p.WorkedFor
	}
	var res sql.Result
	if found {
		res, err = tx.ExecContext(ctx, endRowStatement,
			work, c.at(), c.packed, string(p.Ending.Outcome), flag(delivered),
			ending, p.AskExcerpt, p.WorkItem, string(worked.Kind), worked.Name, worked.WordsOf,
			c.at(), c.packed, row.holds(p.ConversationKey, p.Emails), p.Handle, p.Turn)
	} else {
		// NOTHING WAS CAPTURED OR BEGUN: an ended row naming no object keeps
		// the ending alone for the conversation's next turn. It absorbs
		// nothing, having read nothing to stand in for.
		res, err = tx.ExecContext(ctx, insertEndingStatement,
			p.Handle, p.Turn, p.ConversationKey, work, c.at(), c.packed,
			string(p.Ending.Outcome), flag(delivered), ending, p.AskExcerpt,
			p.WorkItem, string(worked.Kind), worked.Name, worked.WordsOf, c.at(), c.packed, c.packed,
			row.holds(p.ConversationKey, p.Emails))
	}
	if err != nil {
		return written, fmt.Errorf("executordomain: end %s's turn %s at %s: %w",
			p.Handle, p.Turn, c.position, err)
	}
	written += affected(res)
	named, err := nameSummary(ctx, tx, c, p)
	if err != nil {
		return written, err
	}
	written += named
	retired, err := retireSpent(ctx, tx, c, p)
	if err != nil {
		return written, err
	}
	written += retired
	for _, key := range p.Served {
		res, err = tx.ExecContext(ctx, insertServedStatement, p.Handle, p.Turn, key, c.packed)
		if err != nil {
			return written, fmt.Errorf("executordomain: record that %s's turn %s served %q at %s: %w",
				p.Handle, p.Turn, key, c.position, err)
		}
		written += affected(res)
	}
	n, err := tomb(ctx, tx, c, p.Handle, p.Turn, p.ConversationKey, tombEnded)
	return written + n, err
}

// nameSummary names on the ending turn's row the newest summary its end names
// ([executorkeep.Ending.Summary]), one every reader can parse ([End.held]).
// A SPENT OR BUDGET-RELEASED SESSION KEEPS IT: a summary is what a run
// that cannot continue the session starts from, and the seat's budget counts
// none, so only what deletes the row releases it ([releaseSummary]).
func nameSummary(ctx context.Context, tx *sql.Tx, c applyContext, p End) (int, error) {
	summary := p.Ending.Summary
	if summary == nil {
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, insertSummaryStatement, p.Handle, p.Turn, summary.Object.Key.String(),
		string(summary.Object.Hash), summary.Object.Size, summary.ContentKey, summary.Harness, summary.Session,
		store.EncodeTime(summary.At), summary.Bytes, summary.Kept, flag(summary.Cut), summary.Place.LaunchSeq,
		summary.Place.CaptureSeq, c.packed)
	if err != nil {
		return 0, fmt.Errorf("executordomain: name %s's summary of turn %s at %s: %w",
			p.Handle, p.Turn, c.position, err)
	}
	return affected(res), nil
}

// releaseSummary takes one turn's summary off with its row.
func releaseSummary(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn string) (int, error) {
	res, err := tx.ExecContext(ctx, releaseSummaryStatement, handle, turn)
	if err != nil {
		return 0, fmt.Errorf("executordomain: release %s's summary of turn %s at %s: %w",
			handle, turn, c.position, err)
	}
	return affected(res), nil
}

// retireSpent takes each session a launch of the turn spent off every ended row
// of its conversation, its own included, keeping how it was spent on each
// ([Session.RetiredLoss]). Held rows too: a hold keeps a session for a relaunch
// to continue, which would only meet the same end. A row the conversation reads
// as served is another conversation's too, so the conversation stops reading it
// instead, and the row keeps its session for the conversations that still read it.
func retireSpent(ctx context.Context, tx *sql.Tx, c applyContext, p End) (int, error) {
	if p.ConversationKey == "" {
		return 0, nil
	}
	written := 0
	for _, spent := range p.Ending.SpentSessions {
		session := spent.Session
		retiring, listErr := turnsNaming(ctx, tx, retiringStatement, p.Handle, p.ConversationKey, session)
		if listErr != nil {
			return written, listErr
		}
		res, err := tx.ExecContext(ctx, retireStatement, p.Turn, string(spent.Loss), c.packed, p.Handle,
			p.ConversationKey, session)
		if err != nil {
			return written, fmt.Errorf("executordomain: retire %s's session %s at %s: %w",
				p.Handle, session, c.position, err)
		}
		written += affected(res)
		for _, turn := range retiring {
			n, releaseErr := releaseSessionObjects(ctx, tx, c, p.Handle, turn)
			if releaseErr != nil {
				return written, releaseErr
			}
			written += n
		}
		turns, listErr := servedNaming(ctx, tx, p.Handle, p.ConversationKey, session)
		if listErr != nil {
			return written, listErr
		}
		for _, turn := range turns {
			n, dropErr := takeServed(ctx, tx, c, dropServedStatement, p.Handle, turn, p.ConversationKey)
			if dropErr != nil {
				return written, dropErr
			}
			written += n
		}
	}
	return written, nil
}

// servedNaming is the turns conversationKey reads as served whose rows name
// session, read whole and closed before any is dropped.
func servedNaming(ctx context.Context, tx *sql.Tx, handle, conversationKey, session string) ([]string, error) {
	return turnsNaming(ctx, tx, servedSessionStatement, handle, conversationKey, session)
}

// turnsNaming is the turn ids statement lists for handle, conversationKey and
// session, read whole and closed before any is written.
func turnsNaming(ctx context.Context, tx *sql.Tx, statement, handle, conversationKey, session string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, statement, handle, conversationKey, session)
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the turns of %s's conversation naming session %s: %w",
			handle, session, err)
	}
	var out []string
	for rows.Next() {
		var turn string
		if scanErr := rows.Scan(&turn); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		out = append(out, turn)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// absorb takes the ended rows the ending turn stands in for off its conversation
// ([keepEnded]), and reports whether an older attempt delivered the work's reply:
//   - exactly the turns its first read handed out ([Capture.Absorbs]) that
//     ended at or before that read; one the read left out (past [MaxEndings],
//     or ended later) stays for the next read to show, never gone untold;
//   - every older attempt at the same work, shown or not, its `delivered`
//     merged even where held. AN EMPTY WORK KEY NEVER DEDUPES (ADR-0017), or
//     every keyless turn would erase its keyless siblings.
//
// Neither takes a row a live turn holds ([held]) or another conversation reads
// as served ([served]); a later end shown it does. A deleted row's tombstone is
// its own `end`'s. A served turn is absorbed off this conversation alone.
func absorb(ctx context.Context, tx *sql.Tx, c applyContext, p End, work string,
	row sessionRow) (int, bool, error) {

	written, delivered := 0, false
	if work != "" {
		attempts, listErr := olderAttempts(ctx, tx, p.Handle, p.ConversationKey, work, p.Turn)
		if listErr != nil {
			return 0, false, listErr
		}
		for _, older := range attempts {
			delivered = delivered || older.delivered
			n, dropErr := dropUnheld(ctx, tx, c, dedupeStatement, p.Handle, older.turn, p.Turn,
				p.Handle, older.turn)
			if dropErr != nil {
				return written, false, dropErr
			}
			written += n
		}
	}
	if row.readThrough <= 0 {
		return written, delivered, nil
	}
	for _, shown := range splitAbsorbs(row.absorbs) {
		n, dropErr := dropUnheld(ctx, tx, c, absorbStatement, p.Handle, shown, p.Turn,
			p.Handle, shown, p.ConversationKey, row.readThrough)
		if dropErr != nil {
			return written, false, dropErr
		}
		written += n
		// NO HOLD IS ASKED: dropping what the conversation reads releases no
		// session, which stays on the turn's own row for whoever holds it.
		if n, dropErr = takeServed(ctx, tx, c, absorbServedStatement, p.Handle, shown, p.ConversationKey,
			row.readThrough); dropErr != nil {
			return written, false, dropErr
		}
		written += n
	}
	return written, delivered, nil
}

// attempt is one older ended attempt at a unit of work.
type attempt struct {
	turn      string
	delivered bool
}

// olderAttempts lists the older ended attempts at work in a conversation, read
// whole and closed before any of them is deleted.
func olderAttempts(ctx context.Context, tx *sql.Tx, handle, conversationKey, work,
	turn string) ([]attempt, error) {

	rows, err := tx.QueryContext(ctx, attemptsStatement, handle, conversationKey, work, turn)
	if err != nil {
		return nil, fmt.Errorf("executordomain: read the attempts at %s's work %s: %w",
			handle, work, err)
	}
	var out []attempt
	for rows.Next() {
		var (
			a         attempt
			delivered int
		)
		if scanErr := rows.Scan(&a.turn, &delivered); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		a.delivered = delivered == 1
		out = append(out, a)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}

// takeServed runs statement, a delete of what handle's conversationKey reads as
// served of turn, first keeping that turn served it ([keepServedStatement]): a run
// of that conversation that waited is told the turn all the same. through is the
// newest position statement takes, any where it is not given.
func takeServed(ctx context.Context, tx *sql.Tx, c applyContext, statement, handle, turn,
	conversationKey string, through ...any) (int, error) {

	upTo := through
	if len(upTo) == 0 {
		upTo = []any{int64(math.MaxInt64)}
	}
	written := 0
	for _, one := range []struct {
		sql  string
		more []any
	}{{keepServedStatement, upTo}, {statement, through}} {
		res, err := tx.ExecContext(ctx, one.sql, append([]any{handle, turn, conversationKey}, one.more...)...)
		if err != nil {
			return written, fmt.Errorf("executordomain: take %s's served turn %s at %s: %w",
				handle, turn, c.position, err)
		}
		written += affected(res)
	}
	return written, nil
}

// endedTurn is what [keepEnded] keeps of an ended turn's row.
type endedTurn struct {
	conversationKey, outcome, ending, ask, workItem string
	worked                                          executorkeep.WorkedFor
	emails                                          string
	endSeq, endedAt                                 int64
	delivered                                       int
}

// readEnded is handle's turn's ended row as [keepEnded] keeps it, false where
// it has none.
func readEnded(ctx context.Context, tx *sql.Tx, handle, turn string) (endedTurn, bool, error) {
	var (
		row endedTurn
		raw string
	)
	err := tx.QueryRowContext(ctx, readEndedStatement, handle, turn).Scan(&row.conversationKey, &row.endSeq,
		&row.endedAt, &row.outcome, &row.delivered, &raw, &row.ask, &row.workItem, &row.worked.Kind, &row.worked.Name,
		&row.worked.WordsOf, &row.emails)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, fmt.Errorf("executordomain: read how %s's turn %s ended: %w", handle, turn, err)
	}
	var ending executorkeep.Ending
	if err = json.Unmarshal([]byte(raw), &ending); err != nil {
		return row, false, fmt.Errorf("executordomain: %s's turn %s's ending: %w", handle, turn, err)
	}
	told, err := json.Marshal(ending.Told())
	row.ending = string(told)
	return row, true, err
}

// keepEnded keeps what a run of the seat that waited is told of turn, whose row a later
// turn's end just took ([Reader.EndedSince]): how it ended and its words, never its session.
// THE LATER TURN DOES NOT SAY IT: it was told of this one, but its own row holds its
// own ask and what it landed.
func keepEnded(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn string, row endedTurn) (int, error) {
	res, err := tx.ExecContext(ctx, keepEndedStatement, handle, turn, row.conversationKey, row.endSeq, row.endedAt,
		row.outcome, row.delivered, row.ending, row.ask, row.workItem, string(row.worked.Kind), row.worked.Name,
		row.worked.WordsOf, row.emails)
	if err != nil {
		return 0, fmt.Errorf("executordomain: keep how %s's turn %s ended at %s: %w", handle, turn, c.position, err)
	}
	return affected(res), nil
}

// dropUnheld runs statement, a delete of one ended turn's row, unless a live
// turn of the seat other than except, the one ending, holds that turn as its base or
// another conversation reads it as served, and keeps how the turn ended ([keepEnded]).
func dropUnheld(ctx context.Context, tx *sql.Tx, c applyContext, statement, handle, turn,
	except string, args ...any) (int, error) {

	holds, err := held(ctx, tx, handle, turn, except)
	if err != nil || holds {
		return 0, err
	}
	if holds, err = served(ctx, tx, handle, turn, ""); err != nil || holds {
		return 0, err
	}
	ended, found, err := readEnded(ctx, tx, handle, turn)
	if err != nil || !found {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, fmt.Errorf("executordomain: delete %s's turn %s at %s: %w",
			handle, turn, c.position, err)
	}
	written := affected(res)
	if written == 0 {
		return 0, nil
	}
	n, err := keepEnded(ctx, tx, c, handle, turn, ended)
	if written += n; err != nil {
		return written, err
	}
	n, err = releaseSessionObjects(ctx, tx, c, handle, turn)
	if written += n; err != nil {
		return written, err
	}
	n, err = releaseSummary(ctx, tx, c, handle, turn)
	return written + n, err
}

// tomb writes a turn's tombstone, keeping the first one a turn was given.
func tomb(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn,
	conversationKey, reason string) (int, error) {

	res, err := tx.ExecContext(ctx, tombStatement,
		handle, turn, conversationKey, c.packed, c.at(), reason)
	if err != nil {
		return 0, fmt.Errorf("executordomain: tombstone %s's turn %s at %s: %w",
			handle, turn, c.position, err)
	}
	return affected(res), nil
}

// applyDelete removes one turn's row and tombstone past the retention, decided
// again here against the row's own last instant ([expiredIn]): a turn captured
// since the duty nominated it stays. A turn whose row an absorption took
// already is removed by its tombstone's instant.
func applyDelete(ctx context.Context, tx *sql.Tx, c applyContext, p Delete) (int, error) {
	if why := unnamed(p.Handle, p.Turn); why != "" {
		return c.refused(p.Handle, p.Turn, why)
	}
	conversation, found, err := conversationOf(ctx, tx, p.Handle, p.Turn)
	if err != nil {
		return 0, err
	}
	if found && conversation != p.ConversationKey {
		return c.refused(p.Handle, p.Turn, otherThanItsRow)
	}
	due, err := expiredIn(ctx, tx, p.Handle, p.ConversationKey, p.Turn, store.EncodeTime(p.Cutoff))
	if err != nil || !due {
		return 0, err
	}
	return removeTurn(ctx, tx, c, p.Handle, p.Turn)
}

// conversationOf is the conversation a turn is of, by its row or, once that is
// gone, by its tombstone; false where the seat holds neither.
func conversationOf(ctx context.Context, tx *sql.Tx, handle, turn string) (string, bool, error) {
	row, found, err := readSession(ctx, tx, handle, turn)
	if err != nil || found {
		return row.conversationKey, found, err
	}
	marker, tombed, err := readTomb(ctx, tx, handle, turn)
	return marker.conversationKey, tombed, err
}

// removeTurn deletes one turn's row, its tombstone, its summary, what is kept of
// how it ended once a later end took its row ([keepEnded]), and what its
// session keeps apart ([releaseSessionObjects]).
//
// THE TOMBSTONE GOES TOO, unlike any other delete's: it refuses a record
// decided before the row went, and past the retention none can land. The term
// is at least a day past the row's last instant, beyond objstore.RecordWithin
// for any capture, and the duty never nominates a live run's turn. A run's
// late-retried `end` writes an ending-only row the retention takes in its
// turn; a kept tombstone would only be one more row to take a term later.
func removeTurn(ctx context.Context, tx *sql.Tx, c applyContext, handle, turn string) (int, error) {
	row, _, readErr := readSession(ctx, tx, handle, turn)
	if readErr != nil {
		return 0, readErr
	}
	written := 0
	for _, statement := range []string{deleteSessionStatement, deleteTombStatement, turnServedStatement,
		releaseSummaryStatement, deleteEndedStatement, deleteEndedServesStatement} {
		res, err := tx.ExecContext(ctx, statement, handle, turn)
		if err != nil {
			return written, fmt.Errorf("executordomain: delete %s's turn %s at %s: %w",
				handle, turn, c.position, err)
		}
		written += affected(res)
	}
	n, err := releaseSessionObjects(ctx, tx, c, handle, turn)
	if err != nil {
		return written + n, err
	}
	// THE CONVERSATION'S RESET GOES WITH ITS LAST ROW: nothing is left for it
	// to hide, and a key used again starts a new conversation.
	dropped, err := dropPlanReset(ctx, tx, c, handle, row.conversationKey)
	return written + n + dropped, err
}

// applySeat dispatches a record on a seat's subject: the seat's removal, or the
// retention of that removal.
func applySeat(ctx context.Context, tx *sql.Tx, c applyContext, payload any) (int, error) {
	on := func(handle string, apply func() (int, error)) (int, error) {
		switch {
		case !present(handle):
			return c.refused(handle, "", "it names no seat")
		case !c.on(SeatSubject(handle)):
			return c.refused(handle, "", "it was published on another subject than the seat it names")
		}
		return apply()
	}
	switch p := payload.(type) {
	case SeatDelete:
		return on(p.Handle, func() (int, error) { return removeSeat(ctx, tx, c, p.Handle) })
	case Delete:
		return on(p.Handle, func() (int, error) { return forgetRemoval(ctx, tx, c, p) })
	case FollowUpSet:
		return on(p.Handle, func() (int, error) { return applyFollowUpSet(ctx, tx, c, p) })
	case FollowUpCancel:
		return on(p.Handle, func() (int, error) { return applyFollowUpCancel(ctx, tx, c, p) })
	case FollowUpFired:
		return on(p.Handle, func() (int, error) { return applyFollowUpFired(ctx, tx, c, p) })
	}
	return 0, fmt.Errorf("executordomain: the %s record at %s carries a %T",
		c.record.Op, c.position, payload)
}

// forgetRemoval takes a seat's removal off past the retention.
func forgetRemoval(ctx context.Context, tx *sql.Tx, c applyContext, p Delete) (int, error) {
	if p.Turn != "" || p.ConversationKey != "" {
		return c.refused(p.Handle, p.Turn, "it names a turn or a conversation on its seat's subject")
	}
	res, err := tx.ExecContext(ctx, forgetRemovalStatement, p.Handle, store.EncodeTime(p.Cutoff))
	if err != nil {
		return 0, fmt.Errorf("executordomain: forget seat %s's removal at %s: %w",
			p.Handle, c.position, err)
	}
	return affected(res), nil
}

// removeSeat removes every row a removed seat holds, its harness files and
// follow-ups included, tombstoning the turns that had not ended, and records
// the position it applied at.
//
// A TURN WITH A LIVE ROW IS TOMBSTONED, so a later capture is refused as any
// ended turn's is. A turn with no row yet (a first capture or a captureless
// end, decided before the removal and landing after) has nothing to tombstone
// and is refused by the removal's position, which every capture and end
// carries as its decide saw it ([Capture.SeenRemoval]).
func removeSeat(ctx context.Context, tx *sql.Tx, c applyContext, handle string) (int, error) {
	type live struct{ turn, conversationKey string }
	var open []live
	rows, err := tx.QueryContext(ctx, seatLiveStatement, handle)
	if err != nil {
		return 0, fmt.Errorf("executordomain: read %s's live turns at %s: %w",
			handle, c.position, err)
	}
	for rows.Next() {
		var l live
		if scanErr := rows.Scan(&l.turn, &l.conversationKey); scanErr != nil {
			_ = rows.Close()
			return 0, scanErr
		}
		open = append(open, l)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	written := 0
	for _, l := range open {
		n, tombErr := tomb(ctx, tx, c, handle, l.turn, l.conversationKey, tombSeatRemoved)
		if tombErr != nil {
			return written, tombErr
		}
		written += n
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{seatRowsStatement, []any{handle}},
		{seatServedStatement, []any{handle}},
		{seatEndedStatement, []any{handle}},
		{seatEndedServesStatement, []any{handle}},
		{seatSummariesStatement, []any{handle}},
		{seatHarnessFilesStatement, []any{handle}},
		{seatHarnessEntriesStatement, []any{handle}},
		{seatHarnessTurnsStatement, []any{handle}},
		{seatHarnessLeftOutStatement, []any{handle}},
		{seatHarnessRemovalsStatement, []any{handle}},
		{seatHarnessUnmergedStatement, []any{handle}},
		{seatHarnessSavedStatement, []any{handle}},
		{seatHarnessDeletesStatement, []any{handle}},
		{seatPlanResetsStatement, []any{handle}},
		{seatFollowUpsDropStatement, []any{handle}},
		{removeSeatStatement, []any{handle, c.packed, c.at()}},
	} {
		res, execErr := tx.ExecContext(ctx, statement.sql, statement.args...)
		if execErr != nil {
			return written, fmt.Errorf("executordomain: remove seat %s at %s: %w",
				handle, c.position, execErr)
		}
		written += affected(res)
	}
	n, err := releaseSessionObjects(ctx, tx, c, handle, "")
	return written + n, err
}
