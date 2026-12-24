package search_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY STATEMENT THE CHAT INDEX ISSUES IS PLANNED ONTO THE INDEX IT NAMES, AND
// EVERY INDEX THE CHAT INDEX'S TABLES CARRY SERVES ONE OF THEM.
//
// A walk where a seek was meant leaves answers correct and costs the whole
// history on every sweep or search.
//   - The statements are the PRODUCTION ones: a source walk refuses a string
//     naming a chat table after FROM, JOIN or UPDATE that is not one of them.
//   - No plan SCANS a chat table except the declared walks.
//   - A read of a word's list is ONE SEEK A ROOM, down to the message's number, in
//     an index that answers it alone.
//   - Every index on the chat tables appears in some plan.
func TestEveryChatIndexServesARegisteredQuery(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	x := search.NewChatIndexer(db, db.Replicated().Reader())

	// A CORPUS WITH A REAL CHOICE IN IT: forty rooms, a vocabulary in which
	// the queried term is in a small share of the messages, two speakers,
	// and erasures, so a planner that drove on the documents rather than the
	// term would be choosing the larger side.
	var rows []chatRow
	for i := range 2_000 {
		body := "the standup notes from today"
		if i%25 == 0 {
			body = "the migration plan moved"
		}
		author := "ada"
		if i%2 == 0 {
			author = "bo"
		}
		rows = append(rows, chatRow{id: fmt.Sprintf("m%05d", i),
			room: fmt.Sprintf("r%03d", i%40), author: author, body: body,
			createdAt: int64(1000 + i), version: int64(100 + i)})
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, x)
	eraseMessages(t, db, 9000, "m00007", "m00011")
	sweepAll(ctx, t, x)

	type registration struct {
		statement  string
		args       []any
		replicated bool
		// reaches is every index the plan must name.
		reaches []string
		// walks is the one table this statement may SCAN, by design.
		walks string
	}
	const (
		docsKey     = "sqlite_autoindex_chat_docs_1"
		listsKey    = "COVERING INDEX chat_postings_term_idx"
		roomsKey    = "sqlite_autoindex_chat_index_rooms_1"
		speakersKey = "sqlite_autoindex_chat_index_speakers_1"
		writersKey  = "sqlite_autoindex_chat_index_writers_1"
		termsKey    = "sqlite_autoindex_chat_index_terms_1"
		numberKey   = "INTEGER PRIMARY KEY"
		messagesKey = "sqlite_autoindex_chat_messages_1"
	)
	const rooms = `[1,2,3]`
	registered := map[string]registration{
		"the transcript batch's reach": {statement: search.ChatChangedReachStatement,
			args: []any{0, search.ChatIndexBatch}, replicated: true,
			reaches: []string{"chat_messages_watermark_idx"}},
		"the transcript batch": {statement: search.ChatChangedRowsStatement,
			args: []any{0, 500}, replicated: true,
			reaches: []string{"chat_messages_watermark_idx"}},
		"the erasures' reach": {statement: search.ChatErasedReachStatement,
			args: []any{0, search.ChatIndexBatch}, replicated: true,
			reaches: []string{"chat_deletions_version_idx"}},
		"the erasures": {statement: search.ChatErasedRowsStatement,
			args: []any{0, 9000}, replicated: true,
			reaches: []string{"chat_deletions_version_idx"}},
		"a row past the transcript watermark": {statement: search.ChatPastWatermarkStatement,
			args: []any{100}, replicated: true, reaches: []string{"chat_messages_watermark_idx"}},
		"a marker past the erasure watermark": {statement: search.ChatPastErasedStatement,
			args: []any{100}, replicated: true, reaches: []string{"chat_deletions_version_idx"}},
		"a room's oldest message": {statement: search.ChatLiveOldestStatement,
			args: []any{"r001"}, replicated: true,
			reaches: []string{"chat_messages_prune_idx"}},
		"the hit hydration": {statement: search.ChatHydrateStatement(2),
			args: []any{"m00001", "m00002"}, replicated: true,
			reaches: []string{messagesKey}},

		"a room's oldest document": {statement: search.ChatHeldOldestStatement,
			args: []any{1}, reaches: []string{"chat_docs_prune_idx"}},
		"the prune rotation": {statement: search.ChatRoomRotationStatement,
			args: []any{0, search.ChatPruneFollowChannels}, reaches: []string{numberKey}},
		"what the index holds for a message": {statement: search.ChatHeldDocStatement,
			args: []any{"m00001"}, reaches: []string{docsKey}},
		"what a prune took of a room": {statement: search.ChatPrunedDocsStatement,
			args: []any{1, 1500, search.ChatIndexBatch}, reaches: []string{"chat_docs_prune_idx"}},
		"a rebuild's next batch": {statement: search.ChatDropBatchStatement,
			args: []any{search.ChatIndexBatch}, reaches: []string{numberKey}},
		"a document's postings' clear": {statement: search.ChatClearPostingsStatement,
			args: []any{1 << 16, 2 << 16}, reaches: []string{numberKey}},
		"a document's removal": {statement: search.ChatRemoveDocStatement,
			args: []any{1}, reaches: []string{numberKey}},
		"a document's write": {statement: search.ChatDocInsertStatement,
			args: []any{9_000, "m09000", 1, 1, 5, 1001, 1001}},
		"a document's write anew": {statement: search.ChatDocRewriteStatement,
			args: []any{1, 1, 5, 1}, reaches: []string{numberKey}},
		"the last number given": {statement: search.ChatLastDocStatement, reaches: []string{numberKey}},
		"a room's number": {statement: search.ChatRoomNumberStatement,
			args: []any{"r001"}, reaches: []string{roomsKey}},
		"a room's counts": {statement: search.ChatMoveRoomStatement,
			args: []any{1, 5, 1}, reaches: []string{numberKey}},
		"an emptied room's removal": {statement: search.ChatForgetRoomStatement,
			args: []any{1}, reaches: []string{numberKey}},
		"a speaker's number": {statement: search.ChatSpeakerNumberStatement,
			args: []any{"ada"}, reaches: []string{speakersKey}},
		"the removal of a room's silent speaker": {statement: search.ChatForgetWriterStatement,
			args: []any{1, 1}, reaches: []string{writersKey}},
		"a silent speaker's removal": {statement: search.ChatForgetSpeakerStatement,
			args: []any{1}, reaches: []string{numberKey, writersKey}},
		"an emptied term's removal": {statement: search.ChatForgetTermsStatement(2),
			args: []any{1, "migration", "standup"}, reaches: []string{termsKey}},

		"the searched rooms' statistics": {statement: search.ChatRoomsStatement,
			args: []any{`["r001","r002","r003"]`}, reaches: []string{roomsKey}},
		"the speaker searched for": {statement: search.ChatSpeakerStatement,
			args: []any{rooms, "ada"}, reaches: []string{speakersKey, writersKey}},
		"a term's place in the index": {statement: search.ChatTermStatement,
			args: []any{rooms, "migration"}, reaches: []string{termsKey}},
		"a word's newest before a message": {statement: search.ChatBeforeStatement,
			args: []any{"migration", 900, rooms}, reaches: []string{listsKey}},
		"a word looked up": {statement: search.ChatLookUpStatement,
			args: []any{`[4294967297,4294967338]`, "migration"}, reaches: []string{listsKey}},
		"how late to look for the newest unread": {statement: search.ChatNewestStatement,
			args: []any{1000}, reaches: []string{numberKey}},
		"since when a word was looked for": {statement: search.ChatSinceStatement,
			args: []any{1500, 1000, rooms}, reaches: []string{"chat_docs_prune_idx (room=?"}},
		"the ids found": {statement: search.ChatIDsStatement(2),
			args: []any{1, 2}, reaches: []string{numberKey}},

		"the transcript watermark": {statement: search.ChatWatermarkStatement,
			reaches: []string{numberKey}},
		"the erasure watermark": {statement: search.ChatErasedThroughStatement,
			reaches: []string{numberKey}},
		"the transcript watermark's advance": {
			statement: search.ChatAdvanceWatermarkStatement, args: []any{1, 2},
			reaches: []string{numberKey}},
		"the erasure watermark's advance": {
			statement: search.ChatAdvanceErasedStatement, args: []any{1, 2},
			reaches: []string{numberKey}},
		"the index's state": {statement: search.ChatStateStatement,
			reaches: []string{numberKey}},
		"a rebuild's mark": {statement: search.ChatBeginRebuildStatement,
			args: []any{2}, reaches: []string{numberKey}},
		"the copy a fresh index records": {statement: search.ChatRecordInstanceStatement,
			args: []any{"instance", 2}, reaches: []string{numberKey}},
		"a rebuild's end": {statement: search.ChatRebuiltStatement,
			args: []any{2}, reaches: []string{numberKey}},
		"the corpus total": {statement: search.ChatCorpusStatement,
			walks: "chat_index_rooms"},
	}
	// A LIST'S READS IN EVERY SHAPE THEY ARE ISSUED IN, with and without a speaker,
	// each with how far down the index's key its seek has to reach.
	lists := map[string]string{"a word looked up": "(term=? AND room=? AND doc=?)",
		"a word's newest before a message": "(term=? AND room=? AND doc<?)"}
	for _, narrowed := range []bool{false, true} {
		args := []any{rooms, "migration", 100, 900, 50}
		if narrowed {
			args = append([]any{1}, args...)
		}
		name := fmt.Sprintf("a stretch of a word's list (one speaker's %t)", narrowed)
		lists[name] = "(term=? AND room=? AND doc>=? AND doc<?)"
		registered[name] = registration{statement: search.ChatStretchStatement(narrowed),
			args: args, reaches: []string{listsKey}}
	}
	for _, drop := range search.ChatRebuiltDrops {
		table := strings.TrimPrefix(drop, "DELETE FROM ")
		registered["a rebuild's drop of "+table] = registration{statement: drop, walks: table}
	}

	// THE PLANS, each on the estate its statement runs against. Several of
	// the node estate's are the index's own writes, which a read transaction
	// refuses even to plan; storetest.Plan plans a write in a write one.
	plans := map[string][]string{}
	for name, r := range registered {
		var on storetest.Handle = db
		if r.replicated {
			on = db.Replicated()
		}
		plans[name] = storetest.Plan(t, on, r.statement, r.args)
	}

	for name, r := range registered {
		joined := strings.Join(plans[name], "\n")
		for _, step := range plans[name] {
			// A TABLE, never a subquery's own result (a batch's reach
			// reads its at most ChatIndexBatch positions through one)
			// nor the list a search hands over.
			if !strings.HasPrefix(step, "SCAN ") || strings.HasPrefix(step, "SCAN (") ||
				strings.HasPrefix(step, "SCAN json_each") || step == "SCAN CONSTANT ROW" {
				continue
			}
			if r.walks == "" || !strings.HasPrefix(step, "SCAN "+r.walks) {
				t.Errorf("%s walks a table:\n%s\n\nOn a corpus that grows with "+
					"the company's history that is a cost on every sweep or "+
					"search; seek it on the index the statement was written for",
					name, joined)
			}
		}
		for _, index := range r.reaches {
			if !strings.Contains(joined, index) {
				t.Errorf("%s does not reach %s:\n%s", name, index, joined)
			}
		}
	}

	// ONE SEEK A ROOM, to the message's number: a bound left to a filter reads a
	// common word's whole list for its newest, and the order of the key is what
	// keeps a search of one room to that room's part.
	for name, seek := range lists {
		if joined := strings.Join(plans[name], "\n"); !strings.Contains(joined, seek) {
			t.Errorf("%s does not seek by %s:\n%s", name, seek, joined)
		}
	}

	// THE INVERSE: an index nothing registered reaches is a copy of the row
	// order nobody reads, and one a planner can still choose — read through
	// storetest, which fails on a schema that declares none.
	declared := storetest.IndexesOn(t, db, []string{"chat_docs", "chat_postings",
		"chat_index_rooms", "chat_index_speakers", "chat_index_writers", "chat_index_terms", "chat_index_state"})
	// The transcript's two indexes the replicated schema declares for this
	// index's walks are held here too: no other reader in the tree reaches
	// them, so nothing else would notice them go unread.
	declared = append(declared, "chat_messages_watermark_idx", "chat_deletions_version_idx")
	all := ""
	for _, steps := range plans {
		all += strings.Join(steps, "\n") + "\n"
	}
	for _, index := range declared {
		if !strings.Contains(all, index) {
			t.Errorf("index %s serves no registered chat index statement:\n%s", index, all)
		}
	}

	// THE COMPLETENESS WALK: every string in the chat index's own source
	// that names a chat table after FROM, JOIN or UPDATE is part of a
	// statement planned above.
	var texts []string
	for _, r := range registered {
		texts = append(texts, normalSQL(r.statement))
	}
	for _, literal := range chatSourceLiterals(t) {
		found := false
		for _, text := range texts {
			if strings.Contains(text, normalSQL(literal)) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("the chat index issues %q, which is part of no statement "+
				"this gate plans — name it and register it here", literal)
		}
	}
}

// chatTableRead is a string naming a table after the words that read or
// rewrite one. An INSERT is not among them: what it writes has no plan to get
// wrong beyond the key its conflict clause names.
var chatTableRead = regexp.MustCompile(`(?i)\b(FROM|JOIN|UPDATE)\s+chat_`)

// chatSourceLiterals is every string literal in the chat index's own source
// that names a chat table after FROM, JOIN or UPDATE.
func chatSourceLiterals(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("chat*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	fset := token.NewFileSet()
	read := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		read++
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", fset.Position(lit.Pos()), lit.Value, err)
			}
			if chatTableRead.MatchString(text) {
				out = append(out, text)
			}
			return true
		})
	}
	if read < 2 || len(out) == 0 {
		t.Fatalf("the walk read %d files and found %d statements, so it is "+
			"looking somewhere other than the chat index's source", read, len(out))
	}
	return out
}

// normalSQL collapses a statement's whitespace, so a fragment and the
// statement built from it compare by their words.
func normalSQL(statement string) string { return strings.Join(strings.Fields(statement), " ") }
