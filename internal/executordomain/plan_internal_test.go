package executordomain

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// THE EXECUTOR STATEMENTS ARE THE ONES PLANNED, AND EVERY INDEX ON THEIR
// TABLES SERVES ONE. Most run in an apply, holding the store's one writer, so
// a sort or whole-table read stalls every applier and never fails; each is
// planned as a deployment's is, with no statistics over an empty estate. Every
// module statement reading `executor_sessions`, `executor_session_tombs` or
// `executor_seat_removals` is registered ([storetest.StatementLiterals]); a
// READ seeks an index it names, and one about an order sorts nothing; a CENSUS
// reads none of them from its heap; a PASS sorts nothing; no plan is
// [storetest.Decorrelated]; every index on them is in some plan, the object
// indexes through [SessionObjectReferences] and [SessionMediaReferences]. Mutation: drop
// `executor_sessions_ended_idx`, order the head by `read_through DESC, end_seq
// ASC`, page by `version`, or read them in an unregistered literal: it goes red.
func TestTheExecutorStatementsArePlanned(t *testing.T) {
	t.Parallel()
	node, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"),
		store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	covered := []string{"executor_sessions", "executor_session_tombs", "executor_seat_removals",
		"executor_session_serves", "executor_ended_turns", "executor_ended_serves",
		"executor_session_media", "executor_session_summaries",
		"executor_box_archives", "executor_harness_files", "executor_harness_entries",
		"executor_harness_turns", "executor_harness_left_out",
		"executor_harness_removals", "executor_harness_deletes", "executor_plan_resets",
		"executor_followups"}

	used := map[string]bool{}
	var planned []string
	plan := func(t *testing.T, statement string, args []any) []string {
		t.Helper()
		steps := storetest.Plan(t, db, statement, args)
		for _, index := range storetest.IndexesIn(steps) {
			used[index] = true
		}
		if line, rewritten := storetest.Decorrelated(steps); rewritten {
			t.Errorf("the driver rewrote a subquery into a join over its whole table "+
				"at %q:\n%s", line, strings.Join(steps, "\n"))
		}
		return steps
	}
	refuseHeap := func(t *testing.T, steps []string) {
		t.Helper()
		for _, table := range covered {
			if storetest.ScansHeap(steps, table) {
				t.Errorf("this read reads %s with no index:\n%s", table,
					strings.Join(steps, "\n"))
			}
		}
	}

	for name, read := range executorReads(t) {
		planned = append(planned, read.sql)
		t.Run(name, func(t *testing.T) {
			steps := plan(t, read.sql, read.args)
			refuseHeap(t, steps)
			shown := strings.Join(steps, "\n")
			if !slices.ContainsFunc(read.indexes, func(index string) bool {
				return storetest.Seeks(steps, index)
			}) {
				t.Errorf("this read seeks none of %v:\n%s", read.indexes, shown)
			}
			if read.ordered && storetest.Sorts(steps) {
				t.Errorf("this read reaches %v and then sorts what it read:\n%s",
					read.indexes, shown)
			}
		})
	}
	for name, census := range executorCensuses() {
		planned = append(planned, census.sql)
		t.Run(name, func(t *testing.T) {
			refuseHeap(t, plan(t, census.sql, census.args))
		})
	}
	for name, pass := range executorPasses() {
		planned = append(planned, pass.sql)
		t.Run(name, func(t *testing.T) {
			if steps := plan(t, pass.sql, pass.args); storetest.Sorts(steps) {
				t.Errorf("this pass sorts the rows it reads:\n%s", strings.Join(steps, "\n"))
			}
		})
	}

	// EVERY READER IN THE SOURCE IS ONE OF THEM.
	for _, literal := range storetest.StatementLiterals(t, "internal/executordomain", covered...) {
		if !slices.ContainsFunc(planned, func(statement string) bool {
			return strings.Contains(statement, literal.Text)
		}) {
			t.Errorf("%s reads an executor table in a statement this test does not "+
				"plan — register it with the reads, the censuses or the passes:\n%s",
				literal.File, literal.Text)
		}
	}

	// AND EVERY INDEX IS IN SOME PLAN.
	for _, index := range storetest.IndexesOn(t, db, covered) {
		if !used[index] {
			t.Errorf("no registered statement reaches %s: an index no plan reaches is "+
				"a write on every apply for no reader", index)
		}
	}
}

// executorPlanned is one registered statement and the arguments it is planned
// with.
type executorPlanned struct {
	sql  string
	args []any
}

// executorIndexed is a registered read, the indexes any one of which it may
// seek, and whether it is about the order it reads in.
type executorIndexed struct {
	executorPlanned
	indexes []string
	ordered bool
}

// The indexes the reads are held to, beside the seven the statements name
// themselves (sessionKey, conversationIdx, lineIdx, endedIdx, seatIdx,
// heldIdx, sessionIdx).
const (
	tombKey       = "sqlite_autoindex_executor_session_tombs_1"
	removalKey    = "sqlite_autoindex_executor_seat_removals_1"
	expiryIdx     = "executor_sessions_expiry_idx"
	unendedIdx    = "executor_sessions_unended_idx"
	objectIdx     = "executor_sessions_object_idx"
	tombsAtIdx    = "executor_session_tombs_at_idx"
	removalsAtIdx = "executor_seat_removals_at_idx"
	mediaObject   = "executor_session_media_object_idx"
	archiveObject = "executor_box_archives_object_idx"
	summaryObjIdx = "executor_session_summaries_object_idx"
	harnessObjIdx = "executor_harness_files_object_idx"
)

// executorReads is every read or write of one row by its key, every read of a
// conversation, of a seat in an order or of the retention's nominations, each
// with the index it seeks.
func executorReads(t *testing.T) map[string]executorIndexed {
	seek := func(index, statement string, args ...any) executorIndexed {
		return executorIndexed{executorPlanned: executorPlanned{statement, args},
			indexes: []string{index}}
	}
	inOrder := func(index, statement string, args ...any) executorIndexed {
		read := seek(index, statement, args...)
		read.ordered = true
		return read
	}
	const (
		seat, turn, key = "ana", "turn", "chat:room"
	)
	seen := HeadSight{}.args()
	out := map[string]executorIndexed{
		// ONE TURN'S ROW, ITS TOMBSTONE AND ITS SEAT'S REMOVAL, by their keys.
		"a turn's row":               seek(sessionKey, readSessionStatement, seat, turn),
		"a turn's tombstone":         seek(tombKey, readTombStatement, seat, turn),
		"a turn's summary":           seek(summaryKey, summaryStatement, seat, turn),
		"a turn's summary released":  seek(summaryKey, releaseSummaryStatement, seat, turn),
		"a seat's removal":           seek(removalKey, readRemovalStatement, seat),
		"a seat's removal instant":   seek(removalKey, removalAtStatement, seat),
		"a session released":         seek(sessionKey, releaseStatement, 1, seat, turn),
		"a session retired":          seek(conversationIdx, retireStatement, turn, "context_exhausted", 1, seat, key, "s-1"),
		"a later capture written":    seek(sessionKey, updateCaptureStatement, updateCaptureArgs()...),
		"a captured turn ended":      seek(sessionKey, endRowStatement, endRowArgs()...),
		"a turn's row deleted":       seek(sessionKey, deleteSessionStatement, seat, turn),
		"a turn's tombstone deleted": seek(tombKey, deleteTombStatement, seat, turn),
		"a seat's removal forgotten": seek(removalKey, forgetRemovalStatement, seat, 1),
		"a turn's conversation":      seek(sessionKey, turnConversationStatement, seat, turn),
		"a turn's whole row":         seek(sessionKey, sessionStatement, seat, turn),
		"a capture read back":        seek(sessionKey, captureReadBackStatement, seat, turn),
		"a late begin written":       seek(sessionKey, updateBeginStatement, updateBeginArgs()...),
		"the conversations searched": inOrder(endedIdx, searchedStatement, seat, "hermes", key, 1),
		"an older attempt listed":    seek(conversationIdx, attemptsStatement, seat, key, "w", turn),
		"an older attempt deduped":   seek(sessionKey, dedupeStatement, seat, turn),

		// A HOLD: whether a live turn holds a row, and the bases a seat's
		// live turns hold, both through the partial index over exactly the
		// rows that hold.
		"whether a turn is held":             seek(heldIdx, heldStatement, seat, turn, turn),
		"the bases a seat's live turns hold": seek(heldIdx, heldBasesStatement, seat, turn),

		// A TURN THE READ HANDED OUT, absorbed by its key — or, should the
		// planner prefer it, through its conversation, the end's own.
		"a handed-out turn absorbed": {
			executorPlanned: executorPlanned{absorbStatement, []any{seat, turn, key, 1}},
			indexes:         []string{sessionKey, conversationIdx},
		},

		// A REMOVED SEAT'S LIVE TURNS, in the order of their key.
		"a removed seat's live turns": {
			executorPlanned: executorPlanned{seatLiveStatement, []any{seat}},
			indexes:         []string{sessionKey, endedIdx},
		},

		// THE BUDGET'S RELEASE, the oldest end first, inside the apply.
		"the seat's ended sessions": inOrder(endedIdx, seatReleasableStatement, seat, turn),

		// A LAUNCH'S READ of its conversation: the head, the newest read and
		// the newest end among equals, and its endings, the newest end first.
		"a conversation's head":    inOrder(lineIdx, headStatement, append([]any{seat, key}, seen...)...),
		"a conversation's endings": inOrder(conversationIdx, endingsStatement, slices.Concat([]any{seat, key, turn}, seen, []any{MaxEndings})...),

		// THE TURNS THAT ENDED WHILE A RUN WAITED, by each way one is its
		// business: a seek bounded by the end's position, never the seat read.
		"a conversation's turns ended since": seek(conversationIdx, conversationSinceStatement, seat, key, 1, 0),
		"a work item's turns ended since":    seek(workItemIdx, workItemSinceStatement, seat, "worklet:t-1", 1, 0),
		"the served turns ended since": {
			executorPlanned: executorPlanned{servedSinceStatement, []any{seat, key, 1, 0}},
			indexes:         []string{servesLineIdx, sessionKey},
		},
		"a conversation's taken turns ended since": seek(endedConversationIdx, takenConversationSinceStatement,
			seat, key, 1, 0),
		"a work item's taken turns ended since": seek(endedItemIdx, takenItemSinceStatement, seat, "worklet:t-1", 1, 0),
		"the taken served turns ended since":    seek(endedServesLineIdx, takenServedSinceStatement, seat, key, 1, 0),

		// WHAT IS KEPT OF A TURN WHOSE ROW A LATER END TOOK, by its key.
		"how a turn ended, before its row goes": seek(sessionKey, readEndedStatement, seat, turn),
		"how a taken turn ended":                seek(endedTurnKey, takenTurnStatement, seat, turn),
		"what a turn holds of emails":           seek(sessionKey, emailsStatement, seat, turn),
		"what a taken turn held of emails":      seek(endedTurnKey, takenEmailsStatement, seat, turn),
		"a taken turn's end deleted":            seek(endedTurnKey, deleteEndedStatement, seat, turn),
		"a taken turn's served rows deleted":    seek(endedServesKey, deleteEndedServesStatement, seat, turn),
		"that a turn served one kept": {
			executorPlanned: executorPlanned{keepServedStatement, []any{seat, turn, key, 1}},
			indexes:         []string{servesKey},
		},

		// THE TURNS A CONVERSATION READS AS SERVED, each joined to its row by
		// the row's key: the newest that names a session, the newest ends.
		"a conversation's served head": inOrder(servesLineIdx, servedHeadStatement, append([]any{seat, key}, seen...)...),
		"a conversation's served endings": inOrder(servesLineIdx, servedEndingsStatement,
			slices.Concat([]any{seat, key, turn}, seen, []any{MaxEndings})...),
		"the served turns naming a session": seek(servesLineIdx, servedSessionStatement, seat, key, "s-1"),

		// WHAT ONE TURN SERVES, by its key: whether any or one, and each drop.
		"whether a turn serves another": seek(servesKey, servesAnyStatement, seat, turn),
		"whether a turn serves one":     seek(servesKey, servesStatement, seat, turn, key),
		"a served turn absorbed":        seek(servesKey, absorbServedStatement, seat, turn, key, 1),
		"a served turn dropped":         seek(servesKey, dropServedStatement, seat, turn, key),
		"a turn's served rows deleted":  seek(servesKey, turnServedStatement, seat, turn),

		// A TURN'S MEDIA, by its key: in digest order for a read, one by its
		// digest for a carry, and every one dropped with its object; a
		// seat's for the budget, and the turns a retirement takes them from.
		"a turn's media":                      inOrder(mediaKey, mediaStatement, seat, turn),
		"a turn's media by its digest":        seek(mediaKey, mediaNamedStatement, seat, turn, "d"),
		"a turn's media dropped":              seek(mediaKey, turnMediaStatement, seat, turn),
		"the media a seat's other turns name": seek(mediaKey, seatMediaStatement, seat, turn),
		"the turns a retirement takes":        seek(conversationIdx, retiringStatement, seat, key, "s-1"),

		// A TURN'S SEALED BOX, by its key: read, taken, released, dropped
		// with its session; a seat's, oldest first, for its budget; every one
		// past its age, oldest first.
		"a turn's box archive":            seek(archiveKey, boxArchiveStatement, seat, turn),
		"a turn's box archive taken":      seek(archiveKey, takeArchiveStatement, "taker", 1, 1, seat, turn, "k1"),
		"a turn's box archive released":   seek(archiveKey, releaseArchiveStatement, seat, turn, "k1", "taker"),
		"a turn's box archive dropped":    seek(archiveKey, turnArchiveStatement, seat, turn),
		"a seat's box archives by size":   inOrder(archiveMadeIdx, seatArchivesOldestStatement, seat),
		"the box archives past their age": inOrder(archiveAgedIdx, agedBoxArchivesStatement, 1, 10),

		// A CONVERSATION'S PLAN RESET, by its key: read with each row, dropped
		// with its last row, which the conversation's index answers.
		"a conversation's plan reset":         seek(planResetKey, planResetStatement, seat, key),
		"a conversation's plan reset dropped": seek(planResetKey, dropPlanResetStatement, seat, key),
		"a conversation's row held":           seek(conversationIdx, conversationRowStatement, seat, key),

		// A SEAT'S FOLLOW-UPS, by their key: one, a seat's in id order, each
		// fire's move and drop; every seat's due by their next fire, and every
		// seat's working for one seat.
		"a follow-up":         seek(followUpKey, followUpStatement, seat, "f-1"),
		"a seat's follow-ups": inOrder(followUpKey, seatFollowUpsStatement, seat),
		"a follow-up dropped": seek(followUpKey, dropFollowUpStatement, seat, "f-1"),
		"a follow-up fired":   seek(followUpKey, firedFollowUpStatement, 2, 1, "once", seat, "f-1", 1),
		"a follow-up done":    seek(followUpKey, doneFollowUpStatement, seat, "f-1", 1),
		"the follow-ups due": inOrder(followUpDueIdx, dueFollowUpsStatement, 1, 2, 1, seat, seat,
			"f-1", MaxDueFollowUps),
		"the follow-ups working for a seat": inOrder(followUpWorkingForIdx, workingForStatement, seat, seat,
			seat, "f-1", MaxFollowUpsWorkingFor+1),

		// WHETHER A MINTED SESSION IS FRESH: any row naming its id.
		"whether a session is held": seek(sessionIdx, sessionHeldStatement, "s-1"),

		// A SEAT'S PAGE, the latest begun first.
		"the sessions that a meet may be about": inOrder(seatIdx, sessionsForStatement, sessionsForArgs(SessionsForAsk{
			Handle: seat, Sight: MeetSight{Own: key}, Item: "worklet:task/1"}, pastEveryRow)...),
		"a seat's page": inOrder(seatIdx, pageStatement, pageArgs(seat, 1<<62,
			executorkeep.EmailSight{Scope: executorkeep.EmailsAll, Turn: turn}, DefaultPageSize+1)...),

		// THE RETENTION'S NOMINATIONS, the oldest first.
		"the rows past the retention":       inOrder(expiryIdx, expiredRowsStatement, 1, 10),
		"the tombstones past the retention": inOrder(tombsAtIdx, expiredTombsStatement, 1, 10),
		"the removals past the retention":   inOrder(removalsAtIdx, expiredRemovalsStatement, 1, 10),
		"the turns that never ended":        inOrder(unendedIdx, unendedStatement, 1, 10),

		// A SEAT'S HARNESS FILES, by their keys: a set in path order, its
		// entries, provenance and left-out files, and each write's row.
		"a harness set":                   inOrder(harnessFilesKey, harnessSetStatement, seat, "claude-code"),
		"a harness set without contents":  inOrder(harnessFilesKey, harnessBareSetStatement, seat, "claude-code"),
		"a harness file":                  seek(harnessFilesKey, harnessFileStatement, seat, "claude-code", "a.md"),
		"a seat's next harness":           inOrder(harnessFilesKey, harnessNextStatement, seat, ""),
		"a seat's next harness left out":  inOrder(harnessLeftKey, harnessNextLeftOutStatement, seat, ""),
		"a harness set's versions":        inOrder(harnessFilesKey, harnessVersionsStatement, seat, "claude-code"),
		"a harness file's version":        seek(harnessFilesKey, harnessFileVersionStatement, seat, "claude-code", "a.md"),
		"a harness file removed":          seek(harnessFilesKey, removeHarnessFileStatement, seat, "claude-code", "a.md"),
		"a harness set's entries":         inOrder(harnessEntriesKey, harnessEntriesStatement, seat, "claude-code"),
		"a harness file's entries":        inOrder(harnessEntriesKey, harnessFileEntriesStatement, seat, "claude-code", "a.md"),
		"a harness file's entry turns":    seek(harnessEntriesKey, harnessFileTurnsStatement, seat, "claude-code", "a.md"),
		"a harness file's entries gone":   seek(harnessEntriesKey, removeHarnessEntriesStatement, seat, "claude-code", "a.md"),
		"whether an entry names a turn":   seek(harnessTurnIdx, harnessTurnNamedStatement, seat, "claude-code", turn),
		"a harness set's turns":           seek(harnessTurnsKey, harnessTurnsStatement, seat, "claude-code"),
		"a harness turn":                  seek(harnessTurnsKey, harnessTurnStatement, seat, "claude-code", turn),
		"a harness turn forgotten":        seek(harnessTurnsKey, forgetHarnessTurnStatement, seat, "claude-code", turn),
		"when a set's turns were as of":   seek(harnessTurnsKey, harnessTurnsAsOfStatement, seat, "claude-code"),
		"when a turn was as of":           seek(harnessTurnsKey, harnessTurnAsOfStatement, seat, "claude-code", turn),
		"a harness set's version":         seek(harnessFilesKey, harnessSetVersionStatement, seat, "claude-code"),
		"when a set's files went":         seek(harnessRemovalsKey, harnessRemovalsStatement, seat, "claude-code"),
		"what a person deleted of a set":  seek(harnessDeletesKey, harnessDeletesStatement, seat, "claude-code"),
		"when a harness file went":        seek(harnessRemovalsKey, harnessRemovalStatement, seat, "claude-code", "a.md"),
		"a removed file's instant gone":   seek(harnessRemovalsKey, dropHarnessRemovalStatement, seat, "claude-code", "a.md"),
		"a harness set's left-out files":  inOrder(harnessLeftIdx, harnessLeftOutsStatement, seat, "claude-code"),
		"a harness take's left-out files": seek(harnessLeftKey, harnessLeftOutStatement, seat, "claude-code", "op-1"),
		"a harness set's left-out takes":  inOrder(harnessLeftIdx, leftOutTakesStatement, seat, "claude-code"),
		"a harness take's row dropped":    seek(harnessLeftKey, dropLeftOutStatement, seat, "claude-code", "op-1"),
		"a harness set's unmerged texts":  inOrder(harnessUnmergedKey, harnessUnmergedStatement, seat, "claude-code"),
		"an unmerged text":                seek(harnessUnmergedKey, harnessUnmergedTextStatement, seat, "claude-code", "a.md", "d1"),
		"a set's texts a launch shows":    inOrder(harnessUnmergedKey, harnessOpenStatement, seat, "claude-code", 3),
		"a seat's next harness unmerged":  inOrder(harnessUnmergedKey, harnessNextUnmergedStatement, seat, ""),
		"an unmerged text shown": seek(harnessUnmergedKey, showHarnessUnmergedStatement, 1, seat, "claude-code", "a.md",
			"d1", 1),
		"what a job saved":             inOrder(harnessSavedKey, harnessSavedStatement, seat, "claude-code", "l1"),
		"when a person's deletes were": seek(harnessDeletesKey, harnessDeletesAtStatement, seat, "claude-code"),
		"a person's delete forgotten":  seek(harnessDeletesKey, dropHarnessDeleteStatement, seat, "claude-code", "a.md"),
		"a job's saved copies ended":   seek(harnessSavedKey, endHarnessSavedStatement, seat, "claude-code", "l1", int64(9)),
		"a refused text unkept": seek(harnessSavedKey, unkeptHarnessSavedStatement, 1, seat, "claude-code", "a.md",
			"d1", int64(9)),
		"a dead job's copies forgotten": seek(harnessSavedKey, forgetHarnessSavedStatement, seat, "claude-code", int64(9)),
		"an unmerged text dropped": seek(harnessUnmergedKey, dropHarnessUnmergedStatement, seat, "claude-code", "a.md",
			"d1", int64(9)),
		"an unmerged text lost again": seek(harnessUnmergedKey, lostAgainHarnessUnmergedStatement, int64(9), seat,
			"claude-code", "a.md", "d1", int64(9)),
	}
	// THE COLLECTOR'S, THE AUDIT'S AND THE BACKUP'S, as the object store
	// builds them from the table's declaration: the row naming a key, and a
	// page of every key named.
	among, err := SessionObjectReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question: %v", err)
	}
	out["the collector's question"] = seek(objectIdx, among, "k1", "k2")
	page, err := SessionObjectReferences.ReferencesAfter(100)
	if err != nil {
		t.Fatalf("the audit's page: %v", err)
	}
	out["the audit's page"] = inOrder(objectIdx, page, "")
	among, err = SessionMediaReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question of the media: %v", err)
	}
	out["the collector's question of the media"] = seek(mediaObject, among, "k1", "k2")
	page, err = SessionMediaReferences.ReferencesAfter(100)
	if err != nil {
		t.Fatalf("the audit's page of the media: %v", err)
	}
	out["the audit's page of the media"] = inOrder(mediaObject, page, "")
	among, err = SummaryObjectReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question of the summaries: %v", err)
	}
	out["the collector's question of the summaries"] = seek(summaryObjIdx, among, "k1", "k2")
	page, err = SummaryObjectReferences.ReferencesAfter(100)
	if err != nil {
		t.Fatalf("the audit's page of the summaries: %v", err)
	}
	out["the audit's page of the summaries"] = inOrder(summaryObjIdx, page, "")
	among, err = HarnessFileReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question of the harness files: %v", err)
	}
	out["the collector's question of the harness files"] = seek(harnessObjIdx, among, "k1", "k2")
	page, err = HarnessFileReferences.ReferencesAfter(100)
	if err != nil {
		t.Fatalf("the audit's page of the harness files: %v", err)
	}
	out["the audit's page of the harness files"] = inOrder(harnessObjIdx, page, "")
	among, err = BoxArchiveReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question of the box archives: %v", err)
	}
	out["the collector's question of the box archives"] = seek(archiveObject, among, "k1", "k2")
	return out
}

// updateCaptureArgs are updateCaptureStatement's arguments, in its order.
func updateCaptureArgs() []any {
	return []any{"w", "claude-code", "2.1", "entry", "session", "object", "hash", 1, "k1", 1, 1, 1,
		"/home", "/work", 1, 0, 0, "", 0, 0, 1, 1, "", 1, 1, "email", "ana", "turn", 1}
}

// updateBeginArgs are updateBeginStatement's arguments, in its order.
func updateBeginArgs() []any {
	return []any{"w", 1, "", "base", 1, "email", "ana", "turn", 1}
}

// endRowArgs are endRowStatement's arguments, in its order.
func endRowArgs() []any {
	return []any{"w", 1, 1, "completed", 0, "{}", "ask", "worklet:t-1", "seat", "lead", "", 1, 1, "email", "ana", "turn"}
}

// executorCensuses is every statement whose question names a set of rows it
// reads whole — a seat's held bytes, a conversation's counts, a seat's rows
// and served rows deleted at its removal — held to no heap scan of a covered
// table.
func executorCensuses() map[string]executorPlanned {
	others := append([]any{"ana", "chat:room", "turn"}, HeadSight{}.args()...)
	return map[string]executorPlanned{
		"a seat's named bytes":                 {seatBytesStatement, []any{"ana", "turn"}},
		"a conversation's endings":             {endingsCountStatement, others},
		"a conversation's sessions":            {siblingsCountStatement, others},
		"a removed seat's rows deleted":        {seatRowsStatement, []any{"ana"}},
		"a conversation's served endings":      {servedEndingsCountStatement, others},
		"a conversation's served sessions":     {servedSiblingsCountStatement, others},
		"a removed seat's served rows deleted": {seatServedStatement, []any{"ana"}},
		"a removed seat's taken turns":         {seatEndedStatement, []any{"ana"}},
		"a removed seat's taken served rows":   {seatEndedServesStatement, []any{"ana"}},
		"a removed seat's media deleted":       {seatMediaDeleteStatement, []any{"ana"}},
		"a removed seat's summaries deleted":   {seatSummariesStatement, []any{"ana"}},
		"a removed seat's harness files":       {seatHarnessFilesStatement, []any{"ana"}},
		"a removed seat's harness entries":     {seatHarnessEntriesStatement, []any{"ana"}},
		"a removed seat's harness turns":       {seatHarnessTurnsStatement, []any{"ana"}},
		"a removed seat's harness left-out":    {seatHarnessLeftOutStatement, []any{"ana"}},
		"a removed seat's harness removals":    {seatHarnessRemovalsStatement, []any{"ana"}},
		"a removed seat's unmerged texts":      {seatHarnessUnmergedStatement, []any{"ana"}},
		"a removed seat's saved copies":        {seatHarnessSavedStatement, []any{"ana"}},
		"a removed seat's person deletes":      {seatHarnessDeletesStatement, []any{"ana"}},
		// A set's few, thirty-two at most.
		"whether an unmerged text names a turn": {harnessUnmergedTurnStatement, []any{"ana", "claude-code", "turn"}},
		"a removed seat's box archives":         {seatArchivesStatement, []any{"ana"}},
		"a removed seat's plan resets":          {seatPlanResetsStatement, []any{"ana"}},
		"a seat's follow-ups counted":           {seatFollowUpCountStatement, []any{"ana"}},
		"a removed seat's follow-ups":           {seatFollowUpsDropStatement, []any{"ana"}},
	}
}

// executorPasses is every statement that reads every row it names by
// definition: the seats holding rows, the objects by sealing key, and the
// bases every live turn holds, the last a pass of the partial index alone.
func executorPasses() map[string]executorPlanned {
	return map[string]executorPlanned{
		"the seats holding sessions":       {handlesStatement, []any{"ana"}},
		"the seats holding harness files":  {harnessHandlesStatement, []any{"ana"}},
		"the seats holding follow-ups":     {followUpHandlesStatement, []any{"ana"}},
		"the sessions by sealing key":      {sealedKeysStatement, nil},
		"the media by sealing key":         {sealedMediaKeysStatement, nil},
		"the summaries by sealing key":     {sealedSummaryKeysStatement, nil},
		"the harness files by sealing key": {sealedHarnessKeysStatement, nil},
		"the bases every live turn holds":  {heldEverywhereStatement, nil},
	}
}
