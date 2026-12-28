package search

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textindex"
	"github.com/crewlet/crewlet/internal/words"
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

// ChatFound is what a chat search answers: the messages, best first, and what it left
// unread, nil where the messages are what weighing every one there is for the words it
// looked for would answer ([chatSearchWords]).
type ChatFound struct {
	Hits []ChatHit
	Cut  *ChatCut
}

// ChatCut is what a search left unread: words said in more messages than it reads for
// them ([chatRead.read]), looked for in the newest and, of the older, only in those a
// rarer word of the search found.
type ChatCut struct {
	// Words is each word as it was typed, in lower case.
	Words []string

	// Since is when the newest message one of them was not looked for in was
	// posted: every one posted later that says a word looked for was weighed.
	Since time.Time
}

// chatCutNamed is how many of a cut's words a sentence about it names: a long
// question has as many as it has common words, and who asked it knows them.
const chatCutNamed = 3

// String is what a reader shown a sentence is told. How to look further back is for
// each surface to add, in the names of what it can be narrowed by.
func (c ChatCut) String() string {
	named := make([]words.Said, 0, chatCutNamed+1)
	for _, word := range c.Words[:min(len(c.Words), chatCutNamed)] {
		named = append(named, words.Said(strconv.Quote(word)))
	}
	if more := len(c.Words) - len(named); more > 0 {
		named = append(named, words.Said(fmt.Sprintf("%d more of the words asked for", more)))
	}
	// UP TO THE WHOLE SECOND AFTER IT: cut to the second it fell in, the message
	// itself would stand past the time given.
	since := c.Since.UTC().Add(time.Second - 1).Truncate(time.Second)
	return fmt.Sprintf("messages up to %s that say %s may be missing, since one search reads "+
		"only the newest that say a common word", since.Format(time.RFC3339), words.Or(named))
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

// maxChatPostings is how much reading one word may cost a chat search, in postings: its
// newest.
//
// A HUNDRED THOUSAND, a tenth of a second, where a year of chat at the declared
// census is seven million messages: a word one message in seventy says is read
// whole, and only the commonest are left with older messages unread.
const maxChatPostings = 100_000

// chatWholeWords is how many words of a chat search may be read that far: one that says
// more such words reads no more than those, nor looks longer for how far than reading them
// takes ([chatRead.read] shares both out).
//
// THREE, and as much as one more to look messages up, keep every search measured within the
// second it is held to (docs/guides/search.md) on two cores of a cloud server, however long
// the question and however its messages lie: three common words take four tenths of it,
// twenty-four six, and the worst that could be made up nine. What a search of fewer words
// leaves goes to looking up.
const chatWholeWords = 3

// chatSearchWords is how many words of a question a chat search looks for, those the fewest
// messages say, once they have found as many messages as one answer can hold.
//
// TWENTY-FOUR, more than a sentence has, or a line of Chinese, where every two neighbouring
// characters are a word. Looking for all sixty of a pasted paragraph takes nine tenths of a
// second, as measured, and for its twenty-four rarest two: the others are what the most
// messages say, and tell the fewest of them apart.
const chatSearchWords = 24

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
func (x *ChatIndexer) SearchMessages(ctx context.Context, q ChatQuery) (ChatFound, error) {
	if err := knowledge.CheckQuery(q.Text); err != nil {
		return ChatFound{}, fmt.Errorf("search: %w", err)
	}
	if len(q.Channels) == 0 {
		return ChatFound{}, ErrNoViewer
	}
	terms := textindex.QueryTerms(q.Text)
	if len(terms) == 0 {
		return ChatFound{}, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = ChatSearchLimit
	}
	limit = min(limit, MaxChatSearchLimit)

	var top []Scored
	var cut *ChatCut
	err := x.db.Read(ctx, func(tx *sql.Tx) error {
		// FRESH PER ATTEMPT, for the reason a write's batch is: the store
		// retries a read that lost a snapshot race by running this again.
		r := chatRead{tx: tx, found: tally[chatKey]{tie: newestFirst}}
		top, cut = nil, nil
		words, err := r.open(ctx, q, terms)
		if err != nil {
			return err
		}
		if words, err = r.read(ctx, words, x.scan); err != nil {
			return err
		}
		if cut, err = r.cut(ctx, words, limit); err != nil {
			return err
		}
		top, err = r.best(ctx, limit)
		return err
	})
	if err != nil {
		return ChatFound{}, err
	}
	hits, err := x.hydrateChat(ctx, top, terms)
	if err != nil {
		return ChatFound{}, err
	}
	return ChatFound{Hits: hits, Cut: cut}, nil
}

// newestFirst orders two documents as good, the one numbered last first: the message
// posted last, but for one edited long after it was posted and before this node built
// its index, which it met, and numbered, as of the edit. Among the messages answered
// [ChatIndexer.hydrateChat] puts such a one where it belongs.
func newestFirst(a, b chatKey) int { return cmp.Compare(b.doc(), a.doc()) }

// chatRead is one search's reading of the index, in one snapshot.
type chatRead struct {
	tx *sql.Tx

	// corpus is what the rooms searched hold, and rooms the numbers of those that are
	// read, a JSON list: them all, or the ones the speaker asked for has written in.
	corpus textindex.Corpus
	rooms  string

	// speaker is the number of the one speaker asked for, zero for anybody, and oldest
	// and newest the lowest and the highest number of a message of theirs there.
	speaker, oldest, newest int64

	// What the words not weighed yet may still cost together, in postings: unread for
	// reading their lists, untried for looking for how far back, and unsought for looking
	// them up in what others found. bound, tries and sought are what the one being weighed
	// may of each.
	unread, untried, unsought int64
	bound, tries, sought      int64

	// from is the number of the oldest message that every word weighed so far
	// was looked for in, zero while each was looked for in all.
	from int64

	// unseen is the most a message can score that no word of the search has
	// brought in: what the words can add that left messages unread, or that
	// were weighed once the best were settled ([tally.settle]).
	unseen float64

	found tally[chatKey]
}

// chatWord is one word of a search as the index holds it, and how far back its list
// was read.
type chatWord struct {
	termList

	// rooms is the numbers of those read that say it, a JSON list, and seeks how
	// many they are; first and last are the lowest and the highest number of a
	// message of theirs that has said it.
	rooms       string
	seeks       int64
	first, last int64

	// from is the number of the oldest message its list was read from, zero
	// for a word whose list was read whole.
	from int64

	// settled is whether the best were settled before it was weighed, and
	// passed the most a message can score that was found by another word,
	// says this one, and was not weighed for it.
	settled bool
	passed  float64
}

// most is the most a word can add to what a message scores.
func (w chatWord) most() float64 { return textindex.ChatProfile.Most(w.idf) }

// mostOf is the most several words can add together.
func mostOf(words []chatWord) float64 {
	var sum float64
	for _, w := range words {
		sum += w.most()
	}
	return sum
}

// open reads what a search is ranked by, and answers its words as the index holds them,
// the rarest first; with none, no message can match.
func (r *chatRead) open(ctx context.Context, q ChatQuery, terms []textindex.QueryTerm) ([]chatWord, error) {
	// DEDUPLICATED, so a room named twice is not summed twice into the
	// statistics, and SORTED, so one set binds identically whatever order
	// it arrived in.
	rooms := slices.Clone(q.Channels)
	slices.Sort(rooms)
	named, err := json.Marshal(slices.Compact(rooms))
	if err != nil {
		return nil, fmt.Errorf("search: encode the chat rooms searched: %w", err)
	}
	var docs, tokens int64
	err = r.tx.QueryRowContext(ctx, chatRoomsStatement, string(named)).Scan(&docs, &tokens, &r.rooms)
	if err != nil {
		return nil, fmt.Errorf("search: read the statistics of the chat rooms searched: %w", err)
	}
	r.corpus, r.newest = corpusOf(docs, tokens), math.MaxInt64
	words := make([]chatWord, len(terms))
	for i, term := range terms {
		words[i].QueryTerm = term
	}
	if words, err = r.place(ctx, words); err != nil {
		return nil, err
	}
	for i := range words {
		words[i].idf = textindex.IDF(r.corpus.Docs, words[i].docs)
	}
	if q.Author == "" {
		return words, nil
	}

	// ONE SPEAKER'S MESSAGES ARE READ IN THE ROOMS THEY WROTE IN, of those searched: of
	// any other the asker must learn nothing, not that they wrote there either. One who
	// wrote in none has no room to read, and no word is said there.
	err = r.tx.QueryRowContext(ctx, chatSpeakerStatement, r.rooms, q.Author).
		Scan(&r.speaker, &r.oldest, &r.newest, &r.rooms)
	if err != nil {
		return nil, fmt.Errorf("search: read the chat speaker searched for: %w", err)
	}
	return r.place(ctx, words)
}

// place reads where the rooms read say each word, and answers those they say, the rarest
// there first.
func (r *chatRead) place(ctx context.Context, words []chatWord) ([]chatWord, error) {
	for i := range words {
		w := &words[i]
		if err := r.tx.QueryRowContext(ctx, chatTermStatement, r.rooms, w.Term).
			Scan(&w.docs, &w.first, &w.last, &w.seeks, &w.rooms); err != nil {
			return nil, fmt.Errorf("search: count the chat messages that say %q: %w", w.Term, err)
		}
	}
	words = slices.DeleteFunc(words, func(w chatWord) bool { return w.docs == 0 })
	slices.SortStableFunc(words, func(a, b chatWord) int { return cmp.Compare(a.docs, b.docs) })
	return words, nil
}

// read weighs the messages that say a search's words, the rarest word first, and answers the
// words it looked for; scan is what reading one list may cost.
//
// ONE SEARCH COSTS NO MORE FOR MORE WORDS: what a few may is shared. HALF OF THE READING IS
// KEPT FOR ALL OF THEM, evenly, so that each is looked for in the newest messages, AND HALF
// GOES TO THE RAREST FIRST, whose lists reach furthest back for it: the message a question
// is about is found by the rarest word it says, and looked up for the others. What a word
// leaves of anything goes to those after it.
//
// THE COMMONEST WORDS OF A LONG QUESTION are looked for only while the rest have found less
// than a page ([chatSearchWords]), so that none being found never means that a word was left out.
// A page is the most an answer may hold, however few are asked for: they are its first.
func (r *chatRead) read(ctx context.Context, words []chatWord, scan int64) ([]chatWord, error) {
	r.unread = min(int64(len(words)), chatWholeWords) * scan
	r.untried = chatWholeWords * scan
	r.unsought = (chatWholeWords+1)*scan - r.unread
	kept := r.unread / 2 / int64(max(1, min(len(words), chatSearchWords)))
	for i := 0; i < len(words); i++ {
		left := mostOf(words[i:])
		least := r.found.settle(MaxChatSearchLimit, left)
		after := int64(max(0, min(len(words), chatSearchWords)-i-1))
		r.bound = min(scan, r.unread-kept*after)
		r.tries, r.sought = max(0, r.untried/(after+1)), r.unsought/(after+1)
		if err := r.weigh(ctx, &words[i], left, least); err != nil {
			return nil, err
		}
		if len(r.found.scored) >= MaxChatSearchLimit {
			words = words[:min(len(words), max(i+1, chatSearchWords))]
		}
	}
	return words, nil
}

// weigh adds what each message that says a word scores for it; left is the most it
// and the words after it can add, and least what one must come to for the best page.
//
// THE LIST IS READ from its newest back, as far as its bound allows ([chatReach]), and never
// further than the words before it were, so that every message it brings in was weighed for
// them. The older messages those words found are LOOKED UP, the best of them first: they say
// a rarer word of the search, so one that says both is found however old it is. Once the
// best are settled no other message counts, and those found are all looked up where that is
// less to read.
func (r *chatRead) weigh(ctx context.Context, w *chatWord, left, least float64) error {
	w.settled = r.found.settled
	if w.settled {
		r.unseen += w.most()
		if cost := int64(len(r.found.scored)) * chatSeekCost; cost < min(int64(w.docs), r.bound) {
			r.unread -= cost
			return r.lookUp(ctx, w, r.found.scored)
		}
	}
	at, cost, beside, err := chatReach{bound: r.bound, tries: r.tries, docs: int64(w.docs), rooms: w.seeks,
		first: w.first, last: min(w.last, r.newest), floor: max(r.from, r.oldest),
		read: func(ctx context.Context, from, to, most int64) (chatStretch, error) {
			return r.stretch(ctx, w, from, to, most)
		},
		before: func(ctx context.Context, doc int64) (int64, error) { return r.before(ctx, w, doc) },
	}.back(ctx)
	if err != nil {
		return err
	}
	r.unread, r.untried = r.unread-cost, r.untried-beside
	from := max(r.from, at)
	if from <= max(w.first, r.oldest) {
		return nil
	}
	w.from = from
	if !w.settled {
		r.from = from
		r.unseen += w.most()
	}
	most := int(r.sought / chatSeekCost)
	older := r.found.bestOf(most+1, func(one tallied[chatKey]) bool {
		// NONE THAT CANNOT BE AMONG THE BEST, whatever it says.
		return one.key.doc() < from && one.score+left >= least
	})
	if len(older) > most {
		w.passed = older[most].score + left
		older = older[:most]
	}
	r.unsought -= int64(len(older)) * chatSeekCost
	return r.lookUp(ctx, w, older)
}

// stretch adds what a word scores in the messages from one number to before another, unless
// reading them costs more than a most.
func (r *chatRead) stretch(ctx context.Context, w *chatWord, from, to, most int64) (chatStretch, error) {
	// STOPPED WHERE IT COSTS MORE THAN THE MOST, whoever's the postings are, so that a
	// stretch cut short is never taken for one read whole.
	narrowed, stop := r.speaker != 0, most+1
	args := []any{w.rooms, w.Term, from, to}
	if narrowed {
		stop *= chatPassCost
		args = append([]any{r.speaker}, args...)
	}
	var all, theirs int64
	var lines sql.NullString
	if err := r.tx.QueryRowContext(ctx, chatStretchStatement(narrowed), append(args, stop)...).
		Scan(&all, &theirs, &lines); err != nil {
		return chatStretch{}, fmt.Errorf("search: read the chat postings for %q: %w", w.Term, err)
	}
	if cost := theirs + (all-theirs)/chatPassCost; cost <= most {
		return chatStretch{postings: all, cost: cost}, r.add(w, lines)
	}
	return chatStretch{postings: all, cost: all / chatPassCost, tooMuch: true}, nil
}

// before is the number of the newest message before another that says a word, zero with
// none.
func (r *chatRead) before(ctx context.Context, w *chatWord, doc int64) (int64, error) {
	var newest int64
	if err := r.tx.QueryRowContext(ctx, chatBeforeStatement, w.Term, doc, w.rooms).Scan(&newest); err != nil {
		return 0, fmt.Errorf("search: read the newest chat posting for %q before %d: %w", w.Term, doc, err)
	}
	return newest, nil
}

// lookUp adds what a word scores in those of some messages that say it.
//
// IN THE ORDER OF THE INDEX, which costs a third less than in any other.
func (r *chatRead) lookUp(ctx context.Context, w *chatWord, in []tallied[chatKey]) error {
	if len(in) == 0 {
		return nil
	}
	keys := make([]chatKey, len(in))
	for i, one := range in {
		keys[i] = one.key
	}
	slices.Sort(keys)
	list, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("search: encode %d chat messages to look up: %w", len(keys), err)
	}
	var lines sql.NullString
	if err := r.tx.QueryRowContext(ctx, chatLookUpStatement, string(list), w.Term).Scan(&lines); err != nil {
		return fmt.Errorf("search: look %q up in %d chat messages: %w", w.Term, len(keys), err)
	}
	return r.add(w, lines)
}

// add adds what a word scores in the message of each line a statement answered, one row of
// them or a NULL.
func (r *chatRead) add(w *chatWord, lines sql.NullString) error {
	if !lines.Valid {
		return nil
	}
	for line := range strings.SplitSeq(lines.String, "\n") {
		p, err := readPosting(line, w.QueryTerm)
		if err != nil {
			return err
		}
		key, err := strconv.ParseInt(p.DocID, 10, 64)
		if err != nil {
			return fmt.Errorf("search: a chat posting of %q reads %q", w.Term, line)
		}
		// THE CHAT PROFILE, not the prose one. A chat corpus is bimodal,
		// one-line acknowledgements beside pasted blocks, and the prose
		// tuning's length penalty hands every query to whoever typed the
		// shortest reply.
		r.found.add(chatKey(key), textindex.ChatProfile.Score(w.idf, p, r.corpus))
	}
	return nil
}

// cut is the words of a search that left a message unread, or one another word had
// found not looked up, that could be among the best limit: nil with none.
func (r *chatRead) cut(ctx context.Context, words []chatWord, limit int) (*ChatCut, error) {
	least := r.found.least(limit)
	var out ChatCut
	var from int64
	for i := range words {
		w := &words[i]
		if w.from == 0 || w.passed < least && (w.settled || r.unseen < least) {
			continue
		}
		// WHERE IT LEFT ANY: the messages a list began with may be gone.
		older, err := r.before(ctx, w, w.from)
		if err != nil {
			return nil, err
		}
		if older > 0 {
			out.Words = append(out.Words, w.Forms[0])
			from = max(from, w.from)
		}
	}
	if len(out.Words) == 0 {
		return nil, nil
	}
	// THE NEWEST MESSAGE OF THE ROOMS READ, never of any other: when one was
	// posted in a room the asker cannot see is not theirs to know. `newest` only
	// says how late to look.
	var newest, since int64
	if err := r.tx.QueryRowContext(ctx, chatNewestStatement, from).Scan(&newest); err != nil {
		return nil, fmt.Errorf("search: read how late a chat message before %d was posted: %w", from, err)
	}
	if err := r.tx.QueryRowContext(ctx, chatSinceStatement, newest, from, r.rooms).Scan(&since); err != nil {
		return nil, fmt.Errorf("search: read since when every chat message was weighed: %w", err)
	}
	out.Since = store.DecodeTime(since)
	return &out, nil
}

// best is the ids of the best limit messages found, each with its score.
func (r *chatRead) best(ctx context.Context, limit int) ([]Scored, error) {
	top := r.found.best(limit)
	if len(top) == 0 {
		return nil, nil
	}
	args := make([]any, len(top))
	for i, one := range top {
		args[i] = one.key.doc()
	}
	rows, err := r.tx.QueryContext(ctx, chatIDsStatement(len(top)), args...)
	if err != nil {
		return nil, fmt.Errorf("search: read which chat messages were found: %w", err)
	}
	defer func() { _ = rows.Close() }()
	ids := make(map[int64]string, len(top))
	for rows.Next() {
		var doc int64
		var id string
		if err := rows.Scan(&doc, &id); err != nil {
			return nil, fmt.Errorf("search: scan which chat message was found: %w", err)
		}
		ids[doc] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: read which chat messages were found: %w", err)
	}
	out := make([]Scored, len(top))
	for i, one := range top {
		out[i] = Scored{Key: ids[one.key.doc()], Score: one.score}
	}
	return out, nil
}

// The statements a search of the index issues, named for the plan gate's reason
// (TestEveryChatIndexServesARegisteredQuery).
//
// A LIST OF ROOMS IS ONE JSON ARGUMENT, so how many a viewer may see never meets the
// driver's bound on parameters, and CROSS JOIN keeps it first: every read of a list
// is a seek for each room.
const (
	// chatRoomsStatement is the statistics of the rooms a JSON list names, and
	// their numbers as one. CAST, or the comparison walks every room for each.
	chatRoomsStatement = `
		SELECT COALESCE(SUM(r.docs), 0), COALESCE(SUM(r.tokens), 0), json_group_array(r.room)
		  FROM json_each(?) AS j CROSS JOIN chat_index_rooms AS r
		 WHERE r.channel_id = CAST(j.value AS TEXT)`

	// chatSpeakerStatement is a speaker's number, between which numbers they have
	// written in the rooms, and in which of them: zero for one who has in none.
	chatSpeakerStatement = `
		SELECT COALESCE(MAX(w.speaker), 0), COALESCE(MIN(w.first), 0), COALESCE(MAX(w.last), 0),
		       json_group_array(w.room)
		  FROM chat_index_speakers AS s CROSS JOIN json_each(?) AS r CROSS JOIN chat_index_writers AS w
		 WHERE s.handle = ? AND w.speaker = s.speaker AND w.room = r.value`

	// chatTermStatement is how many documents of the rooms hold a term, between
	// which numbers they have, and how many of the rooms and which.
	chatTermStatement = `
		SELECT COALESCE(SUM(t.docs), 0), COALESCE(MIN(t.first), 0), COALESCE(MAX(t.last), 0),
		       COUNT(*), json_group_array(t.room)
		  FROM json_each(?) AS r CROSS JOIN chat_index_terms AS t
		 WHERE t.term = ? AND t.room = r.value`

	// chatBeforeStatement is the highest number under one that a term's postings
	// in the rooms hold.
	chatBeforeStatement = `
		SELECT COALESCE(MAX((SELECT p.doc FROM chat_postings AS p
		                      WHERE p.term = ? AND p.room = r.value AND p.doc < ?
		                      ORDER BY p.doc DESC LIMIT 1)), 0)
		  FROM json_each(?) AS r`

	// chatLookUpStatement is a term's postings in the documents of a JSON list
	// of keys ([chatKey]), as one text.
	chatLookUpStatement = `
		SELECT group_concat(p.line, char(10))
		  FROM json_each(?) AS j CROSS JOIN chat_postings AS p
		 WHERE p.term = ? AND p.room = j.value >> 32 AND p.doc = j.value & 4294967295`

	// chatNewestStatement is when the newest message numbered before one was
	// posted, in any room.
	chatNewestStatement = `SELECT newest FROM chat_docs WHERE doc < ? ORDER BY doc DESC LIMIT 1`

	// chatSinceStatement is when the newest message of the rooms numbered before
	// one was posted, of those posted by an instant: a walk of each room back
	// from there that passes only messages numbered as of a later edit.
	chatSinceStatement = `
		SELECT MAX((SELECT d.created_at FROM chat_docs AS d
		             WHERE d.room = r.value AND d.created_at <= ? AND d.doc < ?
		             ORDER BY d.created_at DESC LIMIT 1))
		  FROM json_each(?) AS r`
)

// chatStretchStatement is a term's postings in the rooms between two documents' numbers,
// stopping at a most: how many, how many of them are one speaker's where narrowed, and those
// as one text, a line a posting ([readPosting]), or a NULL. ONE ROW, since a row a posting
// takes ten times as long.
func chatStretchStatement(narrowed bool) string {
	line := `p.line`
	if narrowed {
		line = `CASE WHEN p.speaker = ? THEN p.line END`
	}
	return `
		SELECT COUNT(*), COUNT(line), group_concat(line, char(10))
		  FROM (SELECT ` + line + ` AS line
		          FROM json_each(?) AS r CROSS JOIN chat_postings AS p
		         WHERE p.term = ? AND p.room = r.value AND p.doc >= ? AND p.doc < ? LIMIT ?)`
}

// chatIDsStatement is the ids of n documents by their numbers.
func chatIDsStatement(n int) string {
	return `SELECT doc, id FROM chat_docs WHERE doc IN (` + binds(n) + `)`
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
//
// OF THOSE AS GOOD THE ONE POSTED LAST COMES FIRST, by the row's own instant.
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
	slices.SortStableFunc(hits, func(a, b ChatHit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), b.CreatedAt.Compare(a.CreatedAt))
	})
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
