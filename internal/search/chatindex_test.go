package search_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// The chat index's own suite. What it defends is the WALK — a forward-only
// index is cheap precisely because it never re-reads, and most cases here are
// about something a forward walk could miss — and the STATISTICS, which are
// maintained rather than counted and are the searched rooms' rather than the
// company's.

// THE WALK IS FORWARD AND NEVER RE-READS HISTORY.
//
// The whole reason this index exists beside the knowledge base's rather than
// inside it. A lap over a year of chat is thousands of scans; a forward walk
// over the position of the last record that changed a row reads each message
// once and then only what changed.
func TestTheChatIndexNeverReWalksHistory(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 40, "c1", "deploy pipeline notes")
	first := sweepAll(ctx, t, indexer)
	if first != 40 {
		t.Fatalf("a first sweep indexed %d of 40 messages", first)
	}
	// NOTHING CHANGED, so a forward walk has nothing to do. An id lap
	// would re-read all forty here, which is the cost this shape exists to
	// remove.
	again, err := indexer.Sweep(ctx, time.Now())
	if err != nil {
		t.Fatalf("Sweep on a caught-up index: %v", err)
	}
	if again != 0 {
		t.Fatalf("a caught-up index re-indexed %d documents; the walk is not "+
			"forward-only and the cost of this corpus is a lap rather than a "+
			"tail", again)
	}

	writeMessages(t, db, 40, 3, "c1", "one more thing")
	third := sweepAll(ctx, t, indexer)
	if third != 3 {
		t.Fatalf("three new messages indexed %d documents", third)
	}
}

// AN EDIT RE-INDEXES AND A TOMBSTONE DROPS THE DOCUMENT.
//
// Both move the row's version, which is the watermark — so the forward walk
// picks them up with no second mechanism. The tombstone case matters: the row
// survives in the transcript so replies still resolve, and its body is
// blanked, so a document left in the index would answer a search with text the
// company removed.
func TestAnEditReIndexesAndATombstoneDropsTheDocument(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 1, "c1", "the original wording")
	sweepAll(ctx, t, indexer)
	if hits := searchChat(ctx, t, indexer, "original", "c1"); len(hits) != 1 {
		t.Fatalf("the original wording matched %d messages", len(hits))
	}

	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"a completely different sentence", 5000, "m0")
	sweepAll(ctx, t, indexer)
	if hits := searchChat(ctx, t, indexer, "original", "c1"); len(hits) != 0 {
		t.Fatalf("a term the edit removed still matches %d messages — a merge "+
			"that never deletes leaves every old word matching for ever", len(hits))
	}
	if hits := searchChat(ctx, t, indexer, "different", "c1"); len(hits) != 1 {
		t.Fatalf("the edited wording matched %d messages", len(hits))
	}

	execReplicated(t, db,
		`UPDATE chat_messages SET body = '', deleted_at = 1, version = ? WHERE id = ?`,
		6000, "m0")
	sweepAll(ctx, t, indexer)
	if hits := searchChat(ctx, t, indexer, "different", "c1"); len(hits) != 0 {
		t.Fatalf("a tombstoned message still answers a search with %d hits — "+
			"the body is blank in the transcript and the index is the only "+
			"place its text survives", len(hits))
	}
	assertIndexed(ctx, t, indexer, 0)
}

// THE PRUNE IS FOLLOWED BY THE TRANSCRIPT'S OWN FLOOR, which is what a forward
// walk cannot see for itself: a row that vanished never moves past the
// watermark.
func TestThePruneIsFollowedByTheTranscriptsFloor(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 10, "c1", "quarterly planning")
	sweepAll(ctx, t, indexer)
	if hits := searchChat(ctx, t, indexer, "planning", "c1"); len(hits) == 0 {
		t.Fatal("nothing was indexed to prune")
	}

	// The retention prune's own effect: a range delete before a cutoff.
	execReplicated(t, db, `DELETE FROM chat_messages WHERE channel_id = ? AND created_at < ?`,
		"c1", 1006)
	sweepAll(ctx, t, indexer)

	// THE INDEX'S OWN HOLDINGS, not only its answers: a search re-reads
	// every hit's row and skips one that is gone, so a pruned message the
	// index kept would never show in a result while its terms took slots
	// and weight in every ranking.
	assertIndexed(ctx, t, indexer, 4)
	for _, hit := range searchChat(ctx, t, indexer, "planning", "c1") {
		if hit.CreatedAt.Before(store.DecodeTime(1006)) {
			t.Fatalf("a pruned message posted at %v still answers searches", hit.CreatedAt)
		}
	}

	// AND A ROOM THE PRUNE EMPTIED is emptied in the index too: there is
	// no oldest message left to compare against, which is the case a
	// strictly-before delete at that oldest would miss.
	execReplicated(t, db, `DELETE FROM chat_messages WHERE channel_id = ?`, "c1")
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, 0)
	assertStatisticsCounted(ctx, t, db)
}

// A PRUNE IS FOLLOWED A BATCH AT A TIME, however much it took at once: a horizon made
// shorter takes months of messages in one record, and dropped in one transaction they
// would hold this node's only writer. The very next sweep goes on with the same rooms,
// though the company has more than one sweep visits.
//
// Mutation: read a pruned room's documents with no limit, or move the rotation on from
// a step that took a whole batch.
func TestAPruneIsFollowedABatchAtATime(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const each, quiet = search.ChatIndexBatch - 50, search.ChatPruneFollowChannels
	for i := range 2 {
		writeMessages(t, db, 1_000*i, each, "c"+itoa(i), "the standup")
	}
	for i := range quiet {
		writeMessages(t, db, 5_000+i, 1, "quiet"+itoa(i), "the standup")
	}
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, 2*each+quiet)

	execReplicated(t, db, `DELETE FROM chat_messages WHERE channel_id IN ('c0', 'c1')`)
	// A NODE THAT STARTS AGAIN goes through its rooms from the first.
	indexer = search.NewChatIndexer(db, db.Replicated().Reader())
	for _, left := range []int{2*each + quiet - search.ChatIndexBatch, quiet} {
		if _, err := indexer.Sweep(ctx, time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		assertIndexed(ctx, t, indexer, left)
		assertStatisticsCounted(ctx, t, db)
	}
}

// THE LONGEST MESSAGE THERE CAN BE IS INDEXED WHOLE. A message's postings are one range
// of the table's key, so it has room for more words than any message can hold, and one
// past them, which would be filed as the next message's, fails its batch, naming the
// message, and writes nothing.
//
// Mutation: shift a message's number by 13 bits, or drop the words past the slots.
func TestEveryWordOfTheLongestMessageIsKept(t *testing.T) {
	t.Parallel()
	// A RUN OF LETTERS TAKES TWO BYTES with what parts it from the next, and a name
	// is one more word for the runs it joins.
	if most := chatlet.MaxBody; most > search.ChatDocTermSlots {
		t.Fatalf("a message of %d bytes may hold as many words, past the %d slots it has", most, search.ChatDocTermSlots)
	}
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	body := distinctWords(0, chatlet.MaxBody/4, 3)
	if len(body) > chatlet.MaxBody {
		t.Fatalf("the longest message is %d bytes, past the %d one may be", len(body), chatlet.MaxBody)
	}
	writeChatRows(t, db,
		chatRow{id: "longest", room: "c1", author: "ada", body: body, createdAt: 1_000, version: 100},
		chatRow{id: "next", room: "c1", author: "ada", body: "the next one", createdAt: 1_001, version: 101})
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)
	all := strings.Fields(body)
	for _, word := range []string{all[0], all[len(all)/2], all[len(all)-1]} {
		if hits := searchChat(ctx, t, indexer, word, "c1"); len(hits) != 1 || hits[0].MessageID != "longest" {
			t.Errorf("%q of the longest message finds %+v", word, hits)
		}
	}

	// PAST THE SLOTS, by a row no post makes.
	writeChatRows(t, db, chatRow{id: "overlong", room: "c1", author: "ada", createdAt: 1_002, version: 102,
		body: distinctWords(0, search.ChatDocTermSlots+1, 4)})
	if _, err := indexer.Sweep(ctx, time.Now()); err == nil || !strings.Contains(err.Error(), "overlong") {
		t.Fatalf("a message of %d words swept with %v, want its batch failed naming it", search.ChatDocTermSlots+1, err)
	}
	assertIndexed(ctx, t, indexer, 2)
	assertStatisticsCounted(ctx, t, db)
}

// THE PRUNE FOLLOWER REACHES EVERY ROOM THE INDEX HOLDS, however many there are.
//
// It follows a ROTATION of [search.ChatPruneFollowChannels] rooms a sweep, so a
// sweep's cost is bounded by that rather than by the company. A follower that
// read the first sixty-four rooms on every sweep — which is what an unordered
// `GROUP BY … LIMIT` over the documents does — never reached the
// sixty-fifth, and that room's pruned messages stayed in the index for good.
func TestThePruneFollowerReachesEveryRoomTheIndexHolds(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	rooms := search.ChatPruneFollowChannels + 6
	for i := range rooms {
		writeMessages(t, db, 10*i, 2, fmt.Sprintf("r%03d", i), "the standup")
	}
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, 2*rooms)

	// THE ROOM THAT SORTS LAST loses its oldest message.
	last := fmt.Sprintf("r%03d", rooms-1)
	execReplicated(t, db, `DELETE FROM chat_messages WHERE id = ?`, "m"+itoa(10*(rooms-1)))
	for range rooms/search.ChatPruneFollowChannels + 2 {
		if _, err := indexer.Sweep(ctx, time.Now()); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
	}
	assertIndexed(ctx, t, indexer, 2*rooms-1)
	for _, hit := range searchChat(ctx, t, indexer, "standup", last) {
		if hit.MessageID == "m"+itoa(10*(rooms-1)) {
			t.Fatalf("the pruned message in %s still answers a search", last)
		}
	}
}

// AN ERASED MESSAGE LEAVES THE INDEX, and it is the one deletion a range
// cannot reach: an erase destroys ONE row wherever it sits, so the index
// follows its markers instead.
func TestAnErasedMessageLeavesTheIndex(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 3, "c1", "sensitive credential material")
	sweepAll(ctx, t, indexer)

	eraseMessages(t, db, 9000, "m1")
	sweepAll(ctx, t, indexer)

	// THE INDEX'S OWN HOLDINGS, not only its answers: a search re-reads
	// every hit's row and skips one that is gone, so an erased message the
	// index kept would never show in a result — while its terms stayed on
	// this node's disk and in every backup of it, and took slots and weight
	// in every ranking.
	assertIndexed(ctx, t, indexer, 2)
	for _, hit := range searchChat(ctx, t, indexer, "credential", "c1") {
		if hit.MessageID == "m1" {
			t.Fatal("an erased message still answers a search; the compliance " +
				"gesture destroyed the row and the index kept its text")
		}
	}
	assertStatisticsCounted(ctx, t, db)
}

// THE ERASE WALK IS FORWARD TOO, and follows each marker once.
//
// The markers are never pruned — a marker is what makes a destruction
// permanent — so a follower that read all of them on every sweep did work that
// grew with the deployment's age, and took this node's one writer every two
// seconds to do it once anything had ever been erased. Followed from a
// watermark, a caught-up index reads one empty range and reports no work.
func TestTheEraseWalkFollowsEachMarkerOnce(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 3, "c1", "sensitive credential material")
	sweepAll(ctx, t, indexer)
	eraseMessages(t, db, 9000, "m1")
	if followed := sweepAll(ctx, t, indexer); followed != 1 {
		t.Fatalf("following one erase of one message did %d units of work, want 1", followed)
	}
	again, err := indexer.Sweep(ctx, time.Now())
	if err != nil {
		t.Fatalf("Sweep on a caught-up index: %v", err)
	}
	if again != 0 {
		t.Fatalf("a caught-up index followed %d erase markers again — the walk "+
			"re-reads markers it has already followed, which is a cost that "+
			"grows for as long as the company keeps its history", again)
	}
}

// AN ERASE IS FOLLOWED WHOLE ACROSS A BATCH BOUNDARY.
//
// Every marker one erase writes carries that record's position, and the
// largest erase a gesture may make fills a batch on its own. Here a small erase
// comes first, so the first ChatIndexBatch markers reach INTO the large one and
// stop inside it: a walk that advanced its watermark to the last position it
// read would step past the rest of that record, and those messages would stay
// in the index for good.
func TestAnEraseIsFollowedWholeAcrossTheBatchBoundary(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	const small = 10
	total := small + chatlet.MaxEraseMessages
	if total <= search.ChatIndexBatch {
		t.Fatalf("%d markers fit one batch of %d, so this case would not cross "+
			"the boundary it exists for", total, search.ChatIndexBatch)
	}
	// ONE MORE THAN IS ERASED, and the one kept is the OLDEST: a room whose
	// oldest message vanished reads to the prune follower as a prune, and
	// it would drop the erased documents before the new oldest whatever
	// this walk did.
	writeMessages(t, db, 0, total+1, "c1", "the leaked spreadsheet")
	sweepAll(ctx, t, indexer)

	ids := make([]string, total)
	for i := range ids {
		ids[i] = "m" + itoa(i+1)
	}
	eraseMessages(t, db, 9000, ids[:small]...)
	eraseMessages(t, db, 9001, ids[small:]...)
	sweepAll(ctx, t, indexer)

	// A batch cut inside one erase advances past the rest of it, and the
	// documents left behind are exactly what this counts.
	assertIndexed(ctx, t, indexer, 1)
}

// A TRANSCRIPT BATCH IS READ WHOLE AT ITS LAST POSITION.
//
// Every message a record changes carries that record's position, so a batch
// cut at a row count inside one position would advance the watermark past the
// rest of it and those messages would never be indexed. No record changes two
// messages today, so this writes the shape the walk must survive directly: a
// whole batch and then some at ONE position.
func TestATranscriptBatchIsReadWholeAtItsLastPosition(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	rows := make([]chatRow, 0, search.ChatIndexBatch+20)
	for i := range search.ChatIndexBatch + 20 {
		rows = append(rows, chatRow{id: fmt.Sprintf("m%04d", i), room: "c1",
			author: "founder", body: "one record moved us all",
			createdAt: int64(1000 + i), version: 777})
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, len(rows))
}

// A CHAT SEARCH WITH NO VIEWER IS REFUSED, NOT ANSWERED EMPTY.
//
// The empty slice is what a caller that lost its viewer produces, and the two
// readings differ by the whole transcript: read as "everything" it serves
// every private channel and every direct message to whoever asked.
func TestAChatSearchWithoutAViewerIsRefused(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 2, "private", "the acquisition terms")
	sweepAll(ctx, t, indexer)

	_, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "acquisition"})
	if !errors.Is(err, search.ErrNoViewer) {
		t.Fatalf("a search naming no visible channels answered %v; it must be "+
			"refused, because a caller that forgot its viewer is exactly the "+
			"one an empty answer would hide", err)
	}
}

// A SEARCH SEES ONLY THE ASKER'S OWN ROOMS — and does see them.
func TestAChatSearchIsScopedToTheViewersChannels(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 2, "open", "the shipping schedule")
	writeMessages(t, db, 10, 2, "closed", "the shipping schedule")
	sweepAll(ctx, t, indexer)

	hits := searchChat(ctx, t, indexer, "shipping", "open")
	if len(hits) != 2 {
		t.Fatalf("a search of one room found %d of its two matching messages", len(hits))
	}
	for _, hit := range hits {
		if hit.ChannelID != "open" {
			t.Fatalf("a search scoped to one room answered with a message in %s",
				hit.ChannelID)
		}
	}
}

// A MESSAGE IS FOUND IN ANY FORM OF ITS WORDS, the one that writes a word as it was typed first; and one that
// writes several forms of a word is one document of its room's count for it.
//
// Mutation: ask for words as they are typed, count every form alike, or count a document once a form, and this
// goes red.
func TestAMessageIsFoundInAnyFormOfItsWords(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 1, "c1", "we deployed it last night")
	writeMessages(t, db, 1, 1, "c1", "is deploying it still blocked")
	writeMessages(t, db, 2, 1, "c1", "it deploys, it deployed, and deployments follow")
	writeMessages(t, db, 3, 1, "c1", "集群管理器重启了")
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)

	for query, want := range map[string]struct {
		first string
		found int
	}{"deploying": {"m1", 3}, "deployed": {"m2", 3}, "集群管理": {"m3", 1}, "employer": {"", 0}} {
		hits := searchChat(ctx, t, indexer, query, "c1")
		if len(hits) != want.found || want.found > 0 && hits[0].MessageID != want.first {
			t.Errorf("%q finds %+v, want %d messages, %s first", query, hits, want.found, want.first)
		}
	}
}

// A NAME TYPED WHOLE FINDS THE MESSAGE THAT WRITES IT FIRST: a work item's key is a word and a number any message may
// hold. Its room's statistics count it as they count a word.
//
// Mutation: rank a query by its words alone, and the shorter message comes first.
func TestAWorkItemsKeyFindsTheMessageThatNamesIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 1, "c1", "did we pay the 123 dollars, or pay 123 of them twice")
	writeMessages(t, db, 1, 1, "c1", "after the review of last night's run I would rather hold PAY-123 until the next release")
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)
	hits := searchChat(ctx, t, indexer, "pay-123", "c1")
	if len(hits) != 2 || hits[0].MessageID != "m1" {
		t.Errorf("the key finds %+v, want both messages and the one that names it, m1, first", hits)
	}
}

// A HIT SAYS WHAT KIND OF AUTHOR WROTE IT, as the transcript recorded it. A
// reader fences a snippet as its author's words, and the handle alone cannot
// say who that was: the engine's own narration has no seat to resolve, and a
// person whose seat has since left the chart is still a person.
//
// Mutation: drop author_kind from the hydrate and every hit reads as nobody's.
func TestAChatHitSaysWhatKindOfAuthorWroteIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeChatRows(t, db,
		chatRow{id: "m-ada", room: "c1", author: "ada", kind: "human",
			body: "the release slipped", createdAt: 1000, version: 100},
		chatRow{id: "m-swe", room: "c1", author: "swe", kind: "agent",
			body: "the release is cut", createdAt: 1001, version: 101},
		chatRow{id: "m-sys", room: "c1", author: "", kind: "system",
			body: "the release room was archived", createdAt: 1002, version: 102},
	)
	sweepAll(ctx, t, indexer)

	want := map[string]string{"m-ada": "human", "m-swe": "agent", "m-sys": "system"}
	hits := searchChat(ctx, t, indexer, "release", "c1")
	if len(hits) != len(want) {
		t.Fatalf("the search found %d of %d messages: %+v", len(hits), len(want), hits)
	}
	for _, hit := range hits {
		if hit.AuthorKind != want[hit.MessageID] {
			t.Errorf("hit %s says its author is %q, want %q", hit.MessageID,
				hit.AuthorKind, want[hit.MessageID])
		}
	}
}

// A SEARCH NARROWED TO ONE SPEAKER ANSWERS ONLY THEIR MESSAGES.
//
// The narrowing is carried by every surface that offers it — a seat's
// `search_messages` and the API's chat search both take an author — so an
// index that ignored it answered "what did Ada say about the release" with
// everybody's messages, ranked as if they were hers.
func TestAChatSearchNarrowedToASpeakerAnswersOnlyTheirs(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeChatRows(t, db,
		chatRow{id: "m-ada", room: "c1", author: "ada", body: "the release slipped",
			createdAt: 1000, version: 100},
		chatRow{id: "m-bo", room: "c1", author: "bo", body: "the release slipped again",
			createdAt: 1001, version: 101},
	)
	sweepAll(ctx, t, indexer)

	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "release",
		Channels: []string{"c1"}, Author: "ada"})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if hits := found.Hits; len(hits) != 1 || hits[0].MessageID != "m-ada" || hits[0].Author != "ada" {
		t.Fatalf("a search narrowed to ada answered %+v; want her one message", hits)
	}
	if all := searchChat(ctx, t, indexer, "release", "c1"); len(all) != 2 {
		t.Fatalf("the same search for anybody answered %d of two messages", len(all))
	}
}

// A SCORE DOES NOT MOVE WITH WHAT IS SAID IN ROOMS THE ASKER CANNOT READ.
//
// The statistics a search is ranked by are the SEARCHED rooms', never the
// company's. Taken from the company, a private room saying a word more often
// lowered that word's weight in every visible hit, so the scores — and the
// order — of a search over rooms somebody may read moved with the contents of
// rooms they are not in.
func TestAScoreDoesNotMoveWithRoomsTheAskerCannotRead(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 1, "open", "the acquisition closes friday")
	writeMessages(t, db, 1, 5, "open", "lunch plans for the offsite")
	writeMessages(t, db, 10, 3, "secret", "nothing to see")
	sweepAll(ctx, t, indexer)
	before := searchChat(ctx, t, indexer, "acquisition", "open")
	if len(before) != 1 {
		t.Fatalf("the visible room's one matching message matched %d times", len(before))
	}

	// THE ROOM NOBODY ASKING CAN READ starts saying the word constantly.
	writeMessages(t, db, 100, 40, "secret", "acquisition acquisition rumours")
	sweepAll(ctx, t, indexer)
	after := searchChat(ctx, t, indexer, "acquisition", "open")
	if len(after) != 1 || after[0].Score != before[0].Score {
		t.Fatalf("the visible hit scored %v before a private room said the word "+
			"forty times and %+v after — its score encodes how often a word is "+
			"said where the asker cannot read", before[0].Score, after)
	}
}

// THE MAINTAINED STATISTICS ARE THE COUNTED ONES, through every write the
// index makes: a post, an edit that changes words and length, a tombstone, an
// erase, a prune and a rebuild. Each is a place a count can be moved by the
// wrong amount, and a count right on inserts and wrong on edits drifts on the
// first edit with nothing to say so.
func TestTheMaintainedStatisticsAreTheCountedOnes(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 6, "c1", "one two three")
	writeMessages(t, db, 10, 6, "c2", "two three four four")
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)

	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"five six seven eight nine", 7000, "m0")
	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"two", 7001, "m11")
	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"one two three late", 7002, "m3")
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)

	// A WORD GOES FROM ONE MESSAGE TO A LATER ONE IN ONE BATCH, so its count stays
	// and its list ends further on; and an old message takes up a word that only a
	// later one had said, so that word's list begins further back.
	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"six seven eight nine late", 7003, "m0")
	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"one two three five", 7004, "m4")
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)

	// SIX TO NINE ARE m0's ALONE, so its tombstone takes each of them to
	// nothing — the counts that must be DELETED rather than kept at zero.
	execReplicated(t, db,
		`UPDATE chat_messages SET body = '', deleted_at = 1, version = ? WHERE id = ?`,
		7005, "m0")
	eraseMessages(t, db, 9000, "m2")
	execReplicated(t, db, `DELETE FROM chat_messages WHERE channel_id = ? AND created_at < ?`,
		"c2", 1013)
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)

	indexer.RequestRebuild()
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)
	assertIndexed(ctx, t, indexer, 7)
}

// A REBUILD DROPS WHAT A REPLACED ESTATE NO LONGER HOLDS, and Ready says when
// the walk has caught up again.
//
// An adoption puts a donor's file in place, and a forward walk never reads a
// row below its watermark again: a message the replaced copy had and the
// donor's does not, or a body the two copies disagree about at one position,
// stays as the index last saw it — searchable, and wrong — for as long as the
// deployment lives. Here the "donor" lacks two messages in the middle of a room
// (no prune and no erase, so neither follower can see it) and holds other words
// for a third at the same position.
func TestARebuildDropsWhatAReplacedEstateNoLongerHolds(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 5, "c1", "the original copy")
	if ready(t, indexer) {
		t.Fatal("an index that has never swept its transcript says it is caught up")
	}
	sweepAll(ctx, t, indexer)
	if !ready(t, indexer) {
		t.Fatal("an index whose walk found nothing past its watermark says it " +
			"is still behind")
	}

	execReplicated(t, db, `DELETE FROM chat_messages WHERE id IN ('m1', 'm2')`)
	execReplicated(t, db, `UPDATE chat_messages SET body = ? WHERE id = ?`,
		"what the donor says", "m3")
	sweepAll(ctx, t, indexer)
	if hits := searchChat(ctx, t, indexer, "donor", "c1"); len(hits) != 0 {
		t.Fatalf("the premise: a forward walk read a row below its watermark "+
			"(%d hits), so this case cannot show what a rebuild is for", len(hits))
	}

	indexer.RequestRebuild()
	if ready(t, indexer) {
		t.Fatal("an index asked to rebuild still says it is caught up — a search " +
			"answered before the next sweep takes the request is answered over " +
			"the index of the estate that was replaced")
	}
	if _, err := indexer.Sweep(ctx, time.Now()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if ready(t, indexer) {
		t.Fatal("an index that has just dropped everything says it is caught up")
	}
	sweepAll(ctx, t, indexer)
	if !ready(t, indexer) {
		t.Fatal("a rebuilt index that caught up says it is still behind")
	}
	assertIndexed(ctx, t, indexer, 3)
	if hits := searchChat(ctx, t, indexer, "donor", "c1"); len(hits) != 1 {
		t.Fatalf("the donor's words for m3 matched %d messages after the rebuild", len(hits))
	}
	for _, hit := range searchChat(ctx, t, indexer, "original", "c1") {
		if hit.MessageID == "m3" {
			t.Fatal("m3 still matches the words the replaced copy held")
		}
	}
	assertStatisticsCounted(ctx, t, db)
}

// A REBUILD IS DROPPED A BATCH AT A TIME, AND A RESTART FINISHES IT.
//
// The drop is the size of the index — tens of millions of postings at a year
// of chat — and emptied in one transaction it held this node's only writer for
// all of them. So a sweep drops one batch, and the rebuild is a DURABLE mark: a
// process that stops halfway through starts again with the drop, rather than
// resuming its walk from the old watermark over an index it half emptied —
// which is what leaves a message the replaced copy had and the donor's does not
// searchable for good. Here a restart is a second indexer over the same store,
// which is all a process keeps across one.
func TestARebuildIsDroppedInStepsAndARestartFinishesIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	total := 2*search.ChatIndexBatch + 10
	writeMessages(t, db, 0, total, "c1", "the original copy")
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, total)

	// THE DONOR lacks one message in the middle of the room — no prune and
	// no erase, so only a rebuild can find it.
	gone := "m" + itoa(total/2)
	execReplicated(t, db, `DELETE FROM chat_messages WHERE id = ?`, gone)
	indexer.RequestRebuild()
	if _, err := indexer.Sweep(ctx, time.Now()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	held, err := indexer.Corpus(ctx)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if held.Docs < total-search.ChatIndexBatch {
		t.Fatalf("one sweep after the request dropped %d of %d documents; a "+
			"sweep drops at most %d, or a rebuild holds this node's writer for "+
			"the whole index", total-held.Docs, total, search.ChatIndexBatch)
	}
	assertStatisticsCounted(ctx, t, db)

	restarted := search.NewChatIndexer(db, db.Replicated().Reader())
	sweepAll(ctx, t, restarted)
	if !ready(t, restarted) {
		t.Fatal("a restarted index that finished the drop and caught up says it is behind")
	}
	assertIndexed(ctx, t, restarted, total-1)
	for _, hit := range searchChat(ctx, t, restarted, "original", "c1") {
		if hit.MessageID == gone {
			t.Fatalf("%s, which the replaced estate held and the donor's does "+
				"not, still answers a search: the restart resumed the walk over "+
				"a half-dropped index rather than finishing the drop", gone)
		}
	}
	assertStatisticsCounted(ctx, t, db)
}

// A REPLACEMENT A RESTART HID FROM THE INDEX STILL REBUILDS IT.
//
// The engine asks for a rebuild when it replaces the estate under a running
// node, and that request lives in memory: a process that stops between the
// install and its next sweep loses it, and the walk resumes over the donor's
// rows from a watermark it built over the old copy's. What survives is the
// file's own name for itself — every copy of the estate carries an instance,
// the empty one on a file the node created and a fresh one minted for each
// copy an adoption installed — and the index records the one it was built
// from. Here the restart is a second indexer over the same stores, asked for
// nothing.
func TestAReplacementARestartHidFromTheIndexStillRebuildsIt(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 5, "c1", "the original copy")
	sweepAll(ctx, t, indexer)
	if got, want := builtFrom(t, db), estateInstance(t, db); got != want {
		t.Fatalf("a fresh index records it was built from %q and the estate is "+
			"%q — the first sweep records the copy it walks", got, want)
	}

	// THE DONOR'S ROWS: two messages it never had and other words for a
	// third at the same position, which no forward walk reads.
	execReplicated(t, db, `DELETE FROM chat_messages WHERE id IN ('m1', 'm2')`)
	execReplicated(t, db, `UPDATE chat_messages SET body = ? WHERE id = ?`,
		"what the donor says", "m3")
	// The premise: with the same name on the estate, a restarted index has
	// nothing to tell it the rows moved under it.
	unaware := search.NewChatIndexer(db, db.Replicated().Reader())
	sweepAll(ctx, t, unaware)
	if hits := searchChat(ctx, t, unaware, "donor", "c1"); len(hits) != 0 {
		t.Fatalf("the premise: an index whose estate kept its name re-read a row "+
			"below its watermark (%d hits)", len(hits))
	}

	// THE ADOPTION'S NAME FOR THE COPY IT INSTALLED.
	execReplicated(t, db, `UPDATE statelog_estate SET instance = ?`, "the-donors-copy")
	restarted := search.NewChatIndexer(db, db.Replicated().Reader())
	sweepAll(ctx, t, restarted)
	if !ready(t, restarted) {
		t.Fatal("a rebuilt index that caught up says it is still behind")
	}
	assertIndexed(ctx, t, restarted, 3)
	if hits := searchChat(ctx, t, restarted, "donor", "c1"); len(hits) != 1 {
		t.Fatalf("the donor's words for m3 matched %d messages: the restarted "+
			"index never saw the estate under it had been replaced", len(hits))
	}
	if got := builtFrom(t, db); got != "the-donors-copy" {
		t.Errorf("the rebuilt index records it was built from %q, want the copy "+
			"it walked — or the next sweep rebuilds it again", got)
	}
	assertStatisticsCounted(ctx, t, db)
}

// A FRESH INDEX ON AN ADOPTED ESTATE WALKS IT, AND REBUILDS NOTHING.
//
// A node whose own file is new — its index never built — beside an estate a
// join installed is the commonest way the two names first differ, and there is
// nothing to drop: an index that has indexed nothing holds nothing from another
// copy. So it records the copy and walks it, and the walk's work is the
// messages and nothing else.
func TestAFreshIndexOnAnAdoptedEstateWalksItAndRebuildsNothing(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	execReplicated(t, db, `UPDATE statelog_estate SET instance = ?`, "an-adopted-copy")
	writeMessages(t, db, 0, 7, "c1", "already here")

	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	if worked := sweepAll(ctx, t, indexer); worked != 7 {
		t.Fatalf("a fresh index walked %d units over 7 messages — the extra is a "+
			"rebuild of an index that held nothing", worked)
	}
	if got := builtFrom(t, db); got != "an-adopted-copy" {
		t.Fatalf("the index records it was built from %q, want the copy it walked", got)
	}
	assertIndexed(ctx, t, indexer, 7)
}

// A CHAT INDEX THAT TRAILS ITS TRANSCRIPT SAYS SO, whenever it trails it.
//
// Readiness was a flag set the first time the walk reached the end, so a node
// whose walk had once caught up answered every later search as caught up —
// through a backlog of messages posted since, an edit it had not re-read and
// an erasure it had not followed — until a rebuild. It is measured now: the
// index's own watermarks against the transcript's newest positions, and the
// copy it was built from against the one beside it.
func TestAChatIndexThatTrailsItsTranscriptSaysSo(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	if !ready(t, indexer) {
		t.Fatal("an index over an empty transcript says it is behind it")
	}
	writeMessages(t, db, 0, 4, "c1", "the first words")
	sweepAll(ctx, t, indexer)
	if !ready(t, indexer) {
		t.Fatal("the premise: an index that walked its whole transcript says it is behind")
	}

	for _, step := range []struct {
		name  string
		write func()
	}{
		{"messages posted since", func() { writeMessages(t, db, 4, 3, "c1", "later words") }},
		{"an edit it has not re-read", func() {
			execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
				"rewritten", 8000, "m1")
		}},
		{"an erasure it has not followed", func() { eraseMessages(t, db, 9000, "m2") }},
		{"another copy of the estate", func() {
			execReplicated(t, db, `UPDATE statelog_estate SET instance = ?`, "another-copy")
		}},
	} {
		step.write()
		if ready(t, indexer) {
			t.Fatalf("after %s the index still says it covers its transcript — a "+
				"search over it would answer as complete", step.name)
		}
		sweepAll(ctx, t, indexer)
		if !ready(t, indexer) {
			t.Fatalf("an index that swept %s says it is still behind", step.name)
		}
	}
}

// THE CHAT INDEX READS NOTHING WHILE THE COMPANY DOES NOT USE CHATLET, and walks what
// was said since on its return.
//
// Mutation: have a sweep walk whatever the company uses.
func TestAChatIndexFollowsOnlyAChatInUse(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx, uses := t.Context(), false
	indexer := search.NewChatIndexer(db, db.Replicated().Reader()).WithUse(func() bool { return uses })
	writeMessages(t, db, 0, 4, "c1", "the first words")
	if n := sweepAll(ctx, t, indexer); n != 0 || ready(t, indexer) {
		t.Fatalf("for a company that does not use Chatlet the index read %d messages (ready: %v)", n, ready(t, indexer))
	}
	uses = true
	if n := sweepAll(ctx, t, indexer); n != 4 || !ready(t, indexer) {
		t.Errorf("once the company uses Chatlet the index read %d messages of 4 (ready: %v)", n, ready(t, indexer))
	}
}

// AN INDEX BEING DROPPED IS NOT READY, WHATEVER THE TRANSCRIPT HOLDS.
//
// A rebuild resets both watermarks, so over a transcript with messages in it a
// drop under way also reads as rows past the watermark — and over one with
// none, nothing does. That is a real state: a rebuild asked for over the same
// copy whose rows have all gone, here every message the index held. The index
// still holds what it is dropping, so it is behind until the drop ends, and
// only the durable mark can say so.
func TestAnIndexBeingDroppedIsNotReady(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	total := search.ChatIndexBatch + 10
	writeMessages(t, db, 0, total, "c1", "said once")
	sweepAll(ctx, t, indexer)
	execReplicated(t, db, `DELETE FROM chat_messages`)

	indexer.RequestRebuild()
	if _, err := indexer.Sweep(ctx, time.Now()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	held, err := indexer.Corpus(ctx)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if held.Docs == 0 {
		t.Fatal("the premise: one sweep dropped the whole index, so no drop is under way")
	}
	if ready(t, indexer) {
		t.Fatalf("an index still dropping %d documents says it covers its "+
			"transcript", held.Docs)
	}
	sweepAll(ctx, t, indexer)
	if !ready(t, indexer) {
		t.Fatal("an index whose drop ended over an empty transcript says it is behind")
	}
}

// ready is the index's own answer to whether it covers its transcript, with a
// read that failed failing the case.
func ready(t *testing.T, indexer *search.ChatIndexer) bool {
	t.Helper()
	ok, err := indexer.Ready(t.Context())
	if err != nil {
		t.Fatalf("Ready: %v", err)
	}
	return ok
}

// builtFrom is the estate instance the chat index records it was built from.
func builtFrom(t *testing.T, db *store.DB) string {
	t.Helper()
	var instance string
	if err := db.SQL().QueryRowContext(t.Context(),
		`SELECT built_from FROM chat_index_state WHERE id = 1`).Scan(&instance); err != nil {
		t.Fatalf("read the chat index's built_from: %v", err)
	}
	return instance
}

// estateInstance is the replicated estate's own name for itself.
func estateInstance(t *testing.T, db *store.DB) string {
	t.Helper()
	var instance string
	if err := db.Replicated().Reader().Read(t.Context(), func(tx *sql.Tx) error {
		var err error
		instance, err = statelog.EstateInstance(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatalf("read the estate's instance: %v", err)
	}
	return instance
}

// A STRETCH OF TOMBSTONES IS WALKED WITHOUT A PAUSE.
//
// A batch of tombstones for messages the index never held — a room cleaned of
// spam before this node indexed it, or any of it after a rebuild — changes no
// document and still moves the watermark. A sweep that reported it as no work
// read to the loop as a caught-up walk, so the loop slept an idle tick between
// every such batch, and anything counting on a zero meaning "caught up" stopped
// short of the message after them.
func TestAStretchOfTombstonesIsWalkedWithoutAPause(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	stretch := search.ChatIndexBatch + 10
	writeMessages(t, db, 0, stretch, "c1", "")
	execReplicated(t, db, `UPDATE chat_messages SET deleted_at = 1`)
	writeMessages(t, db, stretch, 1, "c1", "the one that survived")
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, 1)
	if !ready(t, indexer) {
		t.Fatal("an index whose walk reached the transcript's end says it is behind")
	}
}

// A HIT CARRIES A SNIPPET OF THE MESSAGE, never the whole of a pasted block.
//
// A message may be tens of kilobytes, and twenty of them whole is most of a
// megabyte handed to a seat as one tool result. A message that fits is the
// whole message; one that does not is the window around the word that made it
// a hit. And it says which word that is, in the form the message writes.
func TestAHitCarriesASnippetOfTheMessage(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	long := strings.Repeat("filler words here ", 120) + "the needle sits here " +
		strings.Repeat("trailing words too ", 60)
	writeChatRows(t, db,
		chatRow{id: "m-long", room: "c1", author: "founder", body: long,
			createdAt: 1000, version: 100},
		chatRow{id: "m-short", room: "c1", author: "founder", body: "two short Needles",
			createdAt: 1001, version: 101},
	)
	sweepAll(ctx, t, indexer)

	found := map[string]search.ChatHit{}
	for _, hit := range searchChat(ctx, t, indexer, "needle", "c1") {
		found[hit.MessageID] = hit
	}
	if short := found["m-short"]; short.Snippet != "two short Needles" ||
		!slices.Equal(short.Matched, []string{"Needles"}) {
		t.Errorf("a message that fits came back as %q matching %q, want the whole of it and the word it writes",
			short.Snippet, short.Matched)
	}
	got := found["m-long"]
	if len(got.Snippet) > search.ChatSnippetBytes+2*len("…") || !strings.Contains(got.Snippet, "needle") ||
		!slices.Equal(got.Matched, []string{"needle"}) {
		t.Errorf("a %d-byte message came back as a %d-byte snippet %q matching %q; want at "+
			"most %d bytes around the word that matched", len(long), len(got.Snippet), got.Snippet, got.Matched,
			search.ChatSnippetBytes)
	}
}

// THE CORPUS STATISTICS ARE MAINTAINED AND STAY TRUE THROUGH AN EDIT.
//
// BM25 reads the corpus size and the average length on every query, and this
// index maintains both rather than counting them — which is only safe while an
// edit adjusts them by the DIFFERENCE.
func TestTheCorpusStatisticsSurviveAnEdit(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())

	writeMessages(t, db, 0, 5, "c1", "one two three")
	sweepAll(ctx, t, indexer)
	before, err := indexer.Corpus(ctx)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if before.Docs != 5 {
		t.Fatalf("the corpus counts %d of 5 documents", before.Docs)
	}

	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
		"one two three four five six seven eight", 7000, "m0")
	sweepAll(ctx, t, indexer)
	after, err := indexer.Corpus(ctx)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if after.Docs != 5 {
		t.Fatalf("an edit changed the document count to %d; it replaced a row "+
			"rather than adding one", after.Docs)
	}
	if !(after.AvgLength > before.AvgLength) {
		t.Fatalf("the average length did not move when a message grew from "+
			"three tokens to eight (%v then %v) — the statistics are counted "+
			"on insert and never adjusted", before.AvgLength, after.AvgLength)
	}
}

// A SEARCH ASKED FOR MORE HITS THAN EXIST ANSWERS THE ONES THAT DO.
//
// The limit is the caller's number — a seat's `limit` argument reaches here as
// it was typed — and the ranking sized its working list by it, so a limit past
// what a slice can hold panicked the node's search on three matching messages.
func TestASearchAskedForMoreHitsThanExistAnswersThem(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 3, "c1", "the quarterly numbers")
	sweepAll(ctx, t, indexer)

	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "quarterly",
		Channels: []string{"c1"}, Limit: math.MaxInt})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(found.Hits) != 3 {
		t.Fatalf("a search for every hit answered %d of the three", len(found.Hits))
	}
}

// A SEARCH IS ANSWERED WITH AT MOST [search.MaxChatSearchLimit] HITS, whatever
// it asked for, and with [search.ChatSearchLimit] when it asked for nothing.
//
// The limit is the caller's number, typed by a seat, and an answer past the
// ceiling is one the seat's own surface refuses to hand over — so a query for
// every hit in a busy company ranked the lot and was answered with nothing.
//
// Mutation: drop the min() in SearchMessages and the unbounded query answers
// every one of the messages.
func TestAChatSearchIsHeldToTheMostOneAnswerCarries(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, search.MaxChatSearchLimit+5, "c1", "the quarterly numbers")
	sweepAll(ctx, t, indexer)

	for _, tc := range []struct {
		name  string
		limit int
		want  int
	}{
		{"unbounded", math.MaxInt, search.MaxChatSearchLimit},
		{"one past the ceiling", search.MaxChatSearchLimit + 1, search.MaxChatSearchLimit},
		{"none", 0, search.ChatSearchLimit},
		{"under the ceiling", 7, 7},
	} {
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "quarterly",
			Channels: []string{"c1"}, Limit: tc.limit})
		if err != nil {
			t.Fatalf("%s: SearchMessages: %v", tc.name, err)
		}
		if len(found.Hits) != tc.want {
			t.Errorf("%s: a search for %d hits answered %d, want %d", tc.name,
				tc.limit, len(found.Hits), tc.want)
		}
	}
}

// A CHAT QUERY PAST THE BOUND EVERY RANKED SEARCH SHARES IS REFUSED BEFORE IT
// RUNS, on the node that ranks it, whichever surface or peer asked — and before
// the viewer check, so a caller that forgot both learns the one it can fix by
// rewording. Each term is a postings read of its own here, so a pasted passage
// would otherwise be an unbounded number of them. At the bound it is a search.
func TestALongChatQueryIsRefusedBeforeItRuns(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 2, "c1", "the acquisition terms")
	sweepAll(ctx, t, indexer)

	long := strings.Repeat("acquisition ", knowledge.MaxQueryBytes/len("acquisition ")+1)
	for name, channels := range map[string][]string{
		"for a viewer": {"c1"}, "naming no viewer": nil,
	} {
		_, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: long, Channels: channels})
		if !errors.Is(err, knowledge.ErrQueryTooLong) {
			t.Errorf("a %d-byte query %s answered %v, want the query-too-long class",
				len(long), name, err)
		}
	}
	at := strings.Repeat("a", knowledge.MaxQueryBytes-len(" acquisition")) + " acquisition"
	if hits := searchChat(ctx, t, indexer, at, "c1"); len(hits) == 0 {
		t.Error("a query at the bound found nothing it contains")
	}
}

// ---- fixtures ---------------------------------------------------------- //

// chatRow is one transcript row as the applier writes it, for the fields the
// index reads.
type chatRow struct {
	id, room, author, body string
	createdAt, version     int64
	// kind is the author's kind as the transcript records it: a person's
	// where a case names none.
	kind string
}

// writeChatRows puts rows into the replicated transcript in one transaction.
func writeChatRows(t *testing.T, db *store.DB, rows ...chatRow) {
	t.Helper()
	err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for i, r := range rows {
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO chat_messages (id, channel_id, thread_root, author_handle,
				                           author_kind, body, links, channel_seq,
				                           created_at, version, document)
				VALUES (?, ?, '', ?, ?, ?, '', ?, ?, ?, X'')`,
				r.id, r.room, r.author, cmp.Or(r.kind, "human"), r.body, i+1, r.createdAt,
				r.version); err != nil {
				return fmt.Errorf("insert message %s: %w", r.id, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// writeMessages puts n messages into one room of the replicated transcript, as
// the applier would. The version carries the walk, and created_at carries the
// prune.
func writeMessages(t *testing.T, db *store.DB, from, n int, channel, body string) {
	t.Helper()
	rows := make([]chatRow, 0, n)
	for i := range n {
		rows = append(rows, chatRow{id: "m" + itoa(from+i), room: channel,
			author: "founder", body: body, createdAt: int64(1000 + from + i),
			version: int64(100 + from + i)})
	}
	writeChatRows(t, db, rows...)
}

// assertIndexed fails the case unless the index holds exactly want documents
// — its own holdings, which a search cannot show: every hit is re-read from
// the transcript and one whose row is gone is skipped.
func assertIndexed(ctx context.Context, t *testing.T, indexer *search.ChatIndexer, want int) {
	t.Helper()
	corpus, err := indexer.Corpus(ctx)
	if err != nil {
		t.Fatalf("Corpus: %v", err)
	}
	if corpus.Docs != want {
		t.Fatalf("the index holds %d documents, want %d — a removed message's "+
			"document survived, and with it its words", corpus.Docs, want)
	}
}

// assertStatisticsCounted fails the case unless every room's maintained
// statistics and every term count equal what the documents and postings the
// index holds count to — and no count was kept at zero — and no term's list
// ends nearer than its postings do.
func assertStatisticsCounted(ctx context.Context, t *testing.T, db *store.DB) {
	t.Helper()
	counted := func(query string) map[string][2]int64 {
		rows, err := db.SQL().QueryContext(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer func() { _ = rows.Close() }()
		out := map[string][2]int64{}
		for rows.Next() {
			var key string
			var a, b int64
			if err := rows.Scan(&key, &a, &b); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			out[key] = [2]int64{a, b}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return out
	}
	held := counted(`SELECT channel_id, docs, tokens FROM chat_index_rooms`)
	want := counted(`
		SELECT r.channel_id, COUNT(*), SUM(d.length)
		  FROM chat_docs d JOIN chat_index_rooms r ON r.room = d.room GROUP BY r.channel_id`)
	if !maps.Equal(held, want) {
		t.Errorf("the maintained room statistics are %v and the documents count "+
			"to %v", held, want)
	}
	held = counted(`SELECT s.handle || '@' || w.room, w.docs, 0
		  FROM chat_index_speakers s LEFT JOIN chat_index_writers w ON w.speaker = s.speaker`)
	want = counted(`
		SELECT s.handle || '@' || d.room, COUNT(*), 0
		  FROM chat_docs d JOIN chat_index_speakers s ON s.speaker = d.speaker GROUP BY s.handle, d.room`)
	if !maps.Equal(held, want) {
		t.Errorf("the maintained speaker counts are %v and the documents count to %v", held, want)
	}
	held = counted(`SELECT term || '@' || room, docs, 0 FROM chat_index_terms`)
	want = counted(`SELECT term || '@' || room, COUNT(*), 0 FROM chat_postings GROUP BY term, room`)
	if !maps.Equal(held, want) {
		t.Errorf("the maintained term counts are %v and the postings count to %v",
			held, want)
	}
	for what, ends := range map[string][2]string{
		"said": {`SELECT term || '@' || room, first, last FROM chat_index_terms`,
			`SELECT term || '@' || room, MIN(doc), MAX(doc) FROM chat_postings GROUP BY term, room`},
		"written": {`SELECT speaker || '@' || room, first, last FROM chat_index_writers`,
			`SELECT speaker || '@' || room, MIN(doc), MAX(doc) FROM chat_docs GROUP BY speaker, room`},
	} {
		held := counted(ends[0])
		for key, in := range counted(ends[1]) {
			if held[key][0] > in[0] || held[key][1] < in[1] {
				t.Errorf("%s is %s in documents %d to %d and kept as in %d to %d", key, what, in[0], in[1],
					held[key][0], held[key][1])
			}
		}
	}
}

// eraseMessages is a compliance erase's effect on the transcript, as the
// applier writes it: the rows gone, and a marker for each carrying the erase's
// own position — one transaction, as one record's apply is.
func eraseMessages(t *testing.T, db *store.DB, position int64, ids ...string) {
	t.Helper()
	err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(t.Context(),
				`DELETE FROM chat_messages WHERE id = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO chat_deletions (message_id, channel_id, erased_at, op_id, by, version)
				VALUES (?, 'c1', ?, ?, 'founder', ?)`,
				id, position, "op-"+itoa(int(position)), position); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("erase %d messages: %v", len(ids), err)
	}
}

func execReplicated(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("write the transcript: %v", err)
	}
}

// sweepAll runs the indexer until a sweep finds nothing to do, and reports
// what it did.
func sweepAll(ctx context.Context, t *testing.T, indexer *search.ChatIndexer) int {
	t.Helper()
	total := 0
	for range 100 {
		n, err := indexer.Sweep(ctx, time.Now())
		if err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		if n == 0 {
			return total
		}
		total += n
	}
	t.Fatal("the index never caught up in a hundred sweeps")
	return total
}

func searchChat(ctx context.Context, t *testing.T, indexer *search.ChatIndexer,
	text string, channels ...string) []search.ChatHit {

	t.Helper()
	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: text, Channels: channels})
	if err != nil {
		t.Fatalf("SearchMessages(%q): %v", text, err)
	}
	return found.Hits
}

func itoa(n int) string { return fmt.Sprint(n) }
