package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textindex"
)

// Searching the company's chat, and the one thing this ranking has that the
// knowledge base's does not: a VIEWER.
//
// A private channel's contents are not a fact about the company the way a page
// is — the room's own membership decides who may read it — so every query here
// carries the set of rooms its asker may see, computed once by the caller that
// already knows the viewer. That set is REQUIRED and an empty one is REFUSED
// rather than read as "everything": the empty slice is what a caller that lost
// its viewer produces, and the two readings differ by the whole transcript.

// ChatQuery is one search over a company's chat.
type ChatQuery struct {
	// Text is what somebody typed.
	Text string

	// Channels is the set of rooms searched: the viewer's visible set, or
	// the one room of it a caller narrowed to. REQUIRED — see the file doc.
	// It is also the corpus the search is RANKED against
	// ([ChatIndexer.SearchMessages]), so it must never name a room the
	// viewer may not read.
	Channels []string

	// Author narrows to one speaker's handle, exactly as it is stored;
	// empty is anybody.
	Author string

	// Limit bounds the answer; zero takes the default.
	Limit int
}

// ChatHit is one message a search matched.
type ChatHit struct {
	MessageID  string
	ChannelID  string
	ThreadRoot string
	Author     string

	// AuthorKind is the kind the transcript recorded beside the author —
	// chat's own vocabulary (`agent`, `human`, `operator`, `system`) as the
	// row keeps it — so a reader can say who wrote the snippet without
	// resolving the handle against a chart: the engine's own narration has
	// no seat to resolve, and a person whose seat has since gone is still
	// a person.
	AuthorKind string

	// Snippet is what the message says, cut from the transcript row when
	// the hit was read, its whitespace collapsed: the whole message when it
	// fits [ChatSnippetBytes], otherwise the window that shows the most of the
	// query ([textindex.Show]), marked where it was cut.
	Snippet string

	// Matched is what of the message the query matched, as it is written.
	Matched []string

	// CreatedAt is when the message was posted — the broker's stored
	// instant, in UTC, decoded here at the edge where the row is read.
	CreatedAt time.Time
	Score     float64
}

// ErrNoViewer is a chat search that named no visible channels.
//
// ITS OWN ERROR rather than an empty result, because the two are opposite
// facts and only one of them is safe to render: a caller that genuinely has no
// visible channels is answered with no hits by the ordinary path, and a caller
// that FORGOT to resolve its viewer must not be handed one.
var ErrNoViewer = errors.New("search: a chat search needs the viewer's visible channels")

// ChatSearchLimit is the default: twenty, against the knowledge search's ten,
// since a chat hit is a sentence, not a document.
//
// MaxChatSearchLimit caps any query as typed (a seat's `limit` included). FORTY,
// because one answer is ONE TOOL RESULT under a 64 KiB ceiling (the builtin's
// ToolAnswerBytes): a hit is at most [ChatSnippetBytes] of message plus ids and
// score, FENCED as somebody else's words, about 1.25 KB as prose. Forty is
// 50 KiB, 58 KiB with a quoted character per snippet; forty-five would not fit.
//
// AS PROSE is the ceiling's to keep: a snippet dense with what JSON writes as
// six bytes (control characters, pasted escapes) is four times that, and a page
// of them is refused naming `limit`, never handed over cut.
const (
	ChatSearchLimit    = 20
	MaxChatSearchLimit = 40
)

// ChatSnippetBytes bounds a hit's snippet — beside the marks a cut leaves at
// either end of it.
//
// EXPORTED because a surface sizes its answers by it: with
// [MaxChatSearchLimit] it keeps one tool answer under its ceiling.
//
// SIX HUNDRED holds the whole of most messages (a chat hit IS the message) and
// cuts only a pasted block, around the words that made it a hit. A message may
// be tens of kilobytes, and twenty whole would be most of a megabyte handed to
// a seat as a tool result.
const ChatSnippetBytes = 600

// maxChatPostings is how many of a term's postings a chat search weighs: the
// newest ([ChatIndexer.chatPostings]).
//
// FIVE THOUSAND, where a search of pages leaves out none that could matter: a year
// of chat is millions of messages, so a common word is in hundreds of thousands of
// them, and each is read beside its document for its room.
const maxChatPostings = 5000

// chatScanBinds is how many parameters the posting scan binds besides its
// rooms: the term, the speaker and the scan budget.
const chatScanBinds = 3

// chatRoomChunk is how many rooms one statement names, from the bound
// parameters this store's driver accepts.
//
// MEASURED, never a constant: a fixed IN list of one variable per room made the
// size of an org chart decide whether chat search worked at all — the driver
// REFUSES a statement past its limit, which a caller reads as a search that
// found nothing. Read off the store's own probe ([store.Capabilities]), a
// visible set fits one statement on every driver this build ships, and the
// chunks exist for the one that would not.
func chatRoomChunk(maxVariables int) int { return max(1, maxVariables-chatScanBinds) }

// SearchMessages ranks a company's chat against a query.
//
// IT RAISES rather than answering empty: "the store would not answer" and
// "nothing matched" are different facts, and the seam above turns a failure
// into the empty block a turn tolerates. A QUERY PAST [knowledge.MaxQueryBytes]
// IS REFUSED first, as [FanOut.Search] does: each term is a postings read.
//
// Ranked by the rooms it searches: document count, average length and term
// document frequencies are SUMMED OVER [ChatQuery.Channels], never the
// company's, or a score would move with words said in rooms the asker cannot
// read. A [ChatQuery.Author] narrows postings, not statistics. The ranking is
// read in ONE SNAPSHOT, so statistics and postings agree.
func (x *ChatIndexer) SearchMessages(ctx context.Context, q ChatQuery) ([]ChatHit, error) {
	if err := knowledge.CheckQuery(q.Text); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if len(q.Channels) == 0 {
		return nil, ErrNoViewer
	}
	terms := textindex.QueryTerms(q.Text)
	if len(terms) == 0 {
		return nil, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = ChatSearchLimit
	}
	limit = min(limit, MaxChatSearchLimit)
	// DEDUPLICATED, so a room named twice is not summed twice into the
	// statistics, and SORTED, so one set binds identically whatever order
	// it arrived in.
	rooms := slices.Clone(q.Channels)
	slices.Sort(rooms)
	rooms = slices.Compact(rooms)
	chunk := chatRoomChunk(x.db.Caps().MaxVariables)

	var found tally
	err := x.db.Read(ctx, func(tx *sql.Tx) error {
		// FRESH PER ATTEMPT, for the reason a write's delta is: the store
		// retries a read that lost a snapshot race by running this again.
		found = tally{}
		corpus, err := x.roomsCorpus(ctx, tx, rooms, chunk)
		if err != nil || corpus.Docs == 0 {
			return err
		}
		for _, term := range terms {
			docs, err := x.termDocs(ctx, tx, term.Term, rooms, chunk)
			if err != nil {
				return err
			}
			if docs == 0 {
				continue
			}
			postings, err := x.chatPostings(ctx, tx, term, rooms, q.Author, chunk)
			if err != nil {
				return err
			}
			idf := textindex.IDF(corpus.Docs, docs)
			for _, p := range postings {
				// THE CHAT PROFILE, not the prose one. A chat corpus
				// is bimodal — one-line acknowledgements beside
				// pasted blocks — and the prose tuning's length
				// penalty hands every query to whoever typed the
				// shortest reply.
				found.add(p.DocID, textindex.ChatProfile.Score(idf, p, corpus))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return x.hydrateChat(ctx, found.best(limit), terms)
}

// roomsCorpus sums the searched rooms' statistics.
func (x *ChatIndexer) roomsCorpus(ctx context.Context, tx *sql.Tx, rooms []string,
	chunk int) (textindex.Corpus, error) {

	var docs, tokens int64
	for part := range slices.Chunk(rooms, chunk) {
		var d, t int64
		if err := tx.QueryRowContext(ctx, chatRoomsCorpusStatement(len(part)),
			anys(part)...).Scan(&d, &t); err != nil {
			return textindex.Corpus{}, fmt.Errorf("search: read the statistics of "+
				"the chat rooms searched: %w", err)
		}
		docs, tokens = docs+d, tokens+t
	}
	return corpusOf(docs, tokens), nil
}

// termDocs sums how many of the searched rooms' documents carry a term.
func (x *ChatIndexer) termDocs(ctx context.Context, tx *sql.Tx, term string,
	rooms []string, chunk int) (int, error) {

	total := 0
	for part := range slices.Chunk(rooms, chunk) {
		var n int
		if err := tx.QueryRowContext(ctx, chatTermDocsStatement(len(part)),
			append([]any{term}, anys(part)...)...).Scan(&n); err != nil {
			return 0, fmt.Errorf("search: count the chat documents carrying %q: %w", term, err)
		}
		total += n
	}
	return total, nil
}

// chatPostings reads one term's postings in the searched rooms, narrowed to one
// speaker when the query names one. AT MOST [maxChatPostings], the NEWEST: the
// scan walks backwards by message id, a UUIDv7 carrying its post's instant.
//
// ONE BUDGET ACROSS EVERY CHUNK, not one each, or the scan would grow with the
// room count. Chunks are disjoint (a document lives in one room), so
// concatenating them is exact under the budget; past it, the postings are the
// newest of the first chunks. That needs a viewer who may read more rooms than
// one statement binds, tens of thousands ([chatRoomChunk]), against at most a
// thousand live rooms.
func (x *ChatIndexer) chatPostings(ctx context.Context, tx *sql.Tx, asked textindex.QueryTerm,
	rooms []string, author string, chunk int) ([]textindex.Posting, error) {

	term := asked.Term
	var postings []textindex.Posting
	budget := maxChatPostings
	for part := range slices.Chunk(rooms, chunk) {
		if budget <= 0 {
			break
		}
		args := make([]any, 0, len(part)+chatScanBinds)
		args = append(args, term)
		args = append(args, anys(part)...)
		if author != "" {
			args = append(args, author)
		}
		args = append(args, budget)
		rows, err := tx.QueryContext(ctx,
			chatPostingScanStatement(len(part), author != ""), args...)
		if err != nil {
			return nil, fmt.Errorf("search: read the chat postings for %q: %w", term, err)
		}
		for rows.Next() {
			var p textindex.Posting
			var forms string
			if err := rows.Scan(&p.DocID, &p.Freq, &forms, &p.Length); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("search: scan a chat posting for %q: %w", term, err)
			}
			p.Typed = asked.Typed(p.Freq, forms)
			postings = append(postings, p)
			budget--
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("search: read the chat postings for %q: %w", term, err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("search: read the chat postings for %q: %w", term, err)
		}
	}
	return postings, nil
}

// chatRoomsCorpusStatement sums n rooms' statistics.
func chatRoomsCorpusStatement(n int) string {
	return `SELECT COALESCE(SUM(docs), 0), COALESCE(SUM(tokens), 0)
		  FROM chat_index_rooms WHERE channel_id IN (` + binds(n) + `)`
}

// chatTermDocsStatement sums one term's document count over n rooms.
func chatTermDocsStatement(n int) string {
	return `SELECT COALESCE(SUM(docs), 0) FROM chat_index_terms
		 WHERE term = ? AND channel_id IN (` + binds(n) + `)`
}

// chatPostingScanStatement is one term's postings in n rooms, narrowed to one
// speaker when narrowed is set. CROSS JOIN keeps the term's list first: joined
// plainly, one room and one speaker make the planner walk the whole room.
func chatPostingScanStatement(n int, narrowed bool) string {
	speaker := ""
	if narrowed {
		speaker = ` AND d.author = ?`
	}
	return `SELECT p.doc_id, p.freq, p.forms, d.length
		  FROM chat_postings p
		  CROSS JOIN chat_docs d ON d.id = p.doc_id
		 WHERE p.term = ? AND d.channel_id IN (` + binds(n) + `)` + speaker + `
		 ORDER BY p.doc_id DESC
		 LIMIT ?`
}

// chatHydrateStatement reads n messages' rows from the transcript.
func chatHydrateStatement(n int) string {
	return `SELECT id, channel_id, thread_root, author_handle, author_kind, body,
		       created_at, deleted_at IS NOT NULL
		  FROM chat_messages WHERE id IN (` + binds(n) + `)`
}

// hydrateChat turns the best-scored ids into hits, reading the message rows
// themselves.
//
// FROM THE TRANSCRIPT, not the index, which keeps no copy of what a message
// says: a copy would double the largest thing on this disk to save one read,
// and the transcript is current where a copy is only as current as the walk.
//
// A MESSAGE THE INDEX HAS AND THE TRANSCRIPT NO LONGER DOES IS SKIPPED, not
// raised: that is the ordinary window before the index follows a prune, erase
// or tombstone, and failing there would turn seconds of catch-up into an outage.
func (x *ChatIndexer) hydrateChat(ctx context.Context, top []Scored,
	query []textindex.QueryTerm) ([]ChatHit, error) {

	if len(top) == 0 {
		return nil, nil
	}
	ids := make([]string, len(top))
	for i, one := range top {
		ids[i] = one.Key
	}
	chunk := max(1, x.estate.Caps().MaxVariables)
	found := make(map[string]ChatHit, len(top))
	err := x.estate.Read(ctx, func(tx *sql.Tx) error {
		clear(found)
		for part := range slices.Chunk(ids, chunk) {
			if err := hydrateChunk(ctx, tx, part, query, found); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("search: hydrate the chat hits: %w", err)
	}
	hits := make([]ChatHit, 0, len(top))
	for _, one := range top {
		if hit, ok := found[one.Key]; ok {
			hit.Score = one.Score
			hits = append(hits, hit)
		}
	}
	return hits, nil
}

// hydrateChunk reads one chunk of hits into found, leaving out every message
// tombstoned since it was indexed.
func hydrateChunk(ctx context.Context, tx *sql.Tx, ids []string, query []textindex.QueryTerm,
	found map[string]ChatHit) error {

	rows, err := tx.QueryContext(ctx, chatHydrateStatement(len(ids)), anys(ids)...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var hit ChatHit
		var body string
		var createdAt int64
		var deleted bool
		if err := rows.Scan(&hit.MessageID, &hit.ChannelID, &hit.ThreadRoot,
			&hit.Author, &hit.AuthorKind, &body, &createdAt, &deleted); err != nil {
			return err
		}
		if deleted {
			continue
		}
		hit.CreatedAt = store.DecodeTime(createdAt)
		shown := textindex.Show("", body, query, ChatSnippetBytes)
		hit.Snippet, hit.Matched = shown.Snippet, shown.Matched
		found[hit.MessageID] = hit
	}
	return rows.Err()
}
