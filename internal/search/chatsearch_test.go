package search_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/textindex"
)

// What a chat search does with a word said in more messages than it reads: how far
// back it looks, what it finds beyond that, and what it says it did not read.

// AN ANSWER THAT NAMES NO CUT WORD IS WHAT WEIGHING EVERY MESSAGE ANSWERS, and one
// that names some is that ranking for every message posted since. Asked here of random
// questions, in random rooms, of anybody or of one speaker, at bounds a few messages
// wide and up, against a ranking of the messages themselves; over words said evenly,
// long ago, lately and all at once; and over an index that met old messages after newer
// ones, as one built after they were edited does. The instant is that of a message of the
// rooms searched: when one was posted in another is not the asker's to know.
//
// Mutation: say nothing of a cut word, look none of the older messages up, take a
// message a cut word was not looked for in for one that does not say it, or take
// the instant of the message before the reach, or of any room's, for that of the newest
// one left unread.
func TestAChatSearchAnswersWhatWeighingEveryMessageWould(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rng := rand.New(rand.NewPCG(7, 11))
	const total = 600
	company := chatCompany(rng, total)
	writeChatRows(t, db, company...)
	sweepAll(ctx, t, indexer)

	cuts, exact := 0, 0
	ask := func(questions int) {
		t.Helper()
		messages := analyzed(company)
		for range questions {
			q := chatQuestion(rng)
			bound := []int64{1, 6, 15, 40, 120, 1_000}[rng.IntN(6)]
			search.SetChatScan(indexer, bound)
			found, err := indexer.SearchMessages(ctx, q)
			if err != nil {
				t.Fatalf("%+v at %d: %v", q, bound, err)
			}
			whole := weighEveryMessage(messages, q)
			if found.Cut == nil {
				holdsRanking(t, fmt.Sprintf("%+v at %d", q, bound), found.Hits, whole, q.Limit)
				if len(whole) > int(bound) {
					exact++
				}
				continue
			}
			cuts++
			if !slices.ContainsFunc(company, func(row chatRow) bool {
				return row.createdAt == store.EncodeTime(found.Cut.Since) && slices.Contains(q.Channels, row.room)
			}) {
				t.Fatalf("%+v at %d (%s): nothing was posted in the rooms searched at that instant", q, bound, found.Cut)
			}
			holdsRankingSince(t, fmt.Sprintf("%+v at %d (%s)", q, bound, found.Cut), found.Hits, whole, q.Limit,
				found.Cut.Since)
		}
	}
	ask(250)

	// AN EDIT MOVES A MESSAGE IN THE WALK'S ORDER, so an index built again meets it
	// after messages posted long after it.
	for i := range 40 {
		at := rng.IntN(total)
		company[at].body = "often " + company[rng.IntN(total)].body
		company[at].version = int64(5_000 + i)
		execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`,
			company[at].body, company[at].version, company[at].id)
	}
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)
	ask(100)
	indexer.RequestRebuild()
	sweepAll(ctx, t, indexer)
	ask(250)
	if cuts < 100 || exact < 25 {
		t.Fatalf("%d answers named a cut word and %d left messages unread and named none, so the case shows little",
			cuts, exact)
	}
}

// chatCompany is n messages by six speakers in five rooms. Their words are said as a
// company says them: some all the time, some only early or only late, one in a burst.
func chatCompany(rng *rand.Rand, n int) []chatRow {
	said := func(word string, i int) bool {
		at := float64(i) / float64(n)
		p := map[string]float64{"always": 0.7, "often": 0.3, "rare": 0.03}[word]
		switch {
		case word == "early" && at < 0.35, word == "late" && at > 0.7, word == "burst" && at > 0.5 && at < 0.6:
			p = 0.8
		case word == "late" || word == "burst":
			p = 0.02
		}
		return rng.Float64() < p
	}
	rows := make([]chatRow, n)
	for i := range rows {
		var body []string
		for _, word := range chatCompanyWords {
			for range 1 + rng.IntN(2) {
				if said(word, i) {
					body = append(body, word)
				}
			}
		}
		for range rng.IntN(8) {
			body = append(body, fmt.Sprintf("filler%d", rng.IntN(50)))
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: fmt.Sprintf("room%d", min(rng.IntN(8), 4)),
			author: fmt.Sprintf("seat%d", min(rng.IntN(9), 5)), body: strings.Join(body, " "),
			createdAt: int64(1_000 + 10*i), version: int64(100 + i)}
	}
	return rows
}

var chatCompanyWords = []string{"always", "often", "early", "late", "burst", "rare"}

// chatQuestion is one search of that company.
func chatQuestion(rng *rand.Rand) search.ChatQuery {
	words := slices.Clone(chatCompanyWords)
	rng.Shuffle(len(words), func(i, j int) { words[i], words[j] = words[j], words[i] })
	rooms := []string{"room0", "room1", "room2", "room3", "room4"}
	rng.Shuffle(len(rooms), func(i, j int) { rooms[i], rooms[j] = rooms[j], rooms[i] })
	q := search.ChatQuery{Text: strings.Join(words[:1+rng.IntN(len(words))], " "), Channels: rooms[:1+rng.IntN(5)],
		Limit: []int{1, 3, 10, 40}[rng.IntN(4)]}
	if rng.IntN(3) == 0 {
		q.Author = fmt.Sprintf("seat%d", rng.IntN(6))
	}
	return q
}

// analyzedMessage is a message and the words it says.
type analyzedMessage struct {
	row     chatRow
	entries map[string]textindex.Entry
	length  int
}

func analyzed(rows []chatRow) []analyzedMessage {
	out := make([]analyzedMessage, len(rows))
	for i, row := range rows {
		entries, length := textindex.Analyze(row.body)
		out[i] = analyzedMessage{row, make(map[string]textindex.Entry, len(entries)), length}
		for _, e := range entries {
			out[i].entries[e.Term] = e
		}
	}
	return out
}

// weighedMessage is a message and what it scores, weighed off its text.
type weighedMessage struct {
	id     string
	posted int64
	score  float64
}

// weighEveryMessage is the ranking a search answers, made by reading every message.
func weighEveryMessage(messages []analyzedMessage, q search.ChatQuery) []weighedMessage {
	asked := textindex.QueryTerms(q.Text)
	searched := make([]analyzedMessage, 0, len(messages))
	tokens, holding := 0, map[string]int{}
	for _, one := range messages {
		if !slices.Contains(q.Channels, one.row.room) {
			continue
		}
		for _, word := range asked {
			if _, says := one.entries[word.Term]; says {
				holding[word.Term]++
			}
		}
		searched = append(searched, one)
		tokens += one.length
	}
	corpus := textindex.Corpus{Docs: len(searched), AvgLength: float64(tokens) / float64(max(1, len(searched)))}
	var out []weighedMessage
	for _, one := range searched {
		if q.Author != "" && one.row.author != q.Author {
			continue
		}
		var score float64
		for _, asked := range asked {
			if e, says := one.entries[asked.Term]; says {
				score += textindex.ChatProfile.Score(textindex.IDF(corpus.Docs, holding[asked.Term]),
					textindex.Posting{Freq: e.Freq, Typed: asked.Typed(e.Freq, e.Forms), Length: one.length}, corpus)
			}
		}
		if score > 0 {
			out = append(out, weighedMessage{one.row.id, one.row.createdAt, score})
		}
	}
	slices.SortStableFunc(out, func(a, b weighedMessage) int { return cmp.Compare(b.score, a.score) })
	return out
}

// sameScore is whether two sums of the same scores, added in other orders, are one.
func sameScore(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// holdsRanking fails the case unless hits is the best limit of the ranking. Two
// messages as good may stand in either order.
func holdsRanking(t *testing.T, asked string, hits []search.ChatHit, whole []weighedMessage, limit int) {
	t.Helper()
	scores := make(map[string]float64, len(whole))
	for _, one := range whole {
		scores[one.id] = one.score
	}
	if want := min(limit, len(whole)); len(hits) != want {
		t.Fatalf("%s: answered %d messages of the %d that match", asked, len(hits), want)
	}
	for i, hit := range hits {
		if !sameScore(hit.Score, whole[i].score) || !sameScore(hit.Score, scores[hit.MessageID]) {
			t.Fatalf("%s: the answer's message %d is %s at %v, which scores %v; the best there is %s at %v",
				asked, i, hit.MessageID, hit.Score, scores[hit.MessageID], whole[i].id, whole[i].score)
		}
	}
}

// holdsRankingSince fails the case unless hits ranks every message posted after an
// instant as the whole ranking does, and overstates none.
func holdsRankingSince(t *testing.T, asked string, hits []search.ChatHit, whole []weighedMessage, limit int,
	since time.Time) {

	t.Helper()
	answered := make(map[string]float64, len(hits))
	least := 0.0
	for _, hit := range hits {
		answered[hit.MessageID] = hit.Score
		least = hit.Score
	}
	if len(hits) < limit {
		least = 0
	}
	for _, one := range whole {
		score, is := answered[one.id]
		switch {
		case is && score > one.score && !sameScore(score, one.score):
			t.Fatalf("%s: %s is answered at %v and scores %v", asked, one.id, score, one.score)
		case one.posted <= store.EncodeTime(since):
		case is && !sameScore(score, one.score):
			t.Fatalf("%s: %s, posted since, is answered at %v and scores %v", asked, one.id, score, one.score)
		case !is && one.score > least && !sameScore(one.score, least):
			t.Fatalf("%s: %s, posted since, scores %v and is left out of an answer whose last scores %v",
				asked, one.id, one.score, least)
		}
	}
}

// A COMMON WORD IS LOOKED FOR AS FAR BACK AS THE BOUND ALLOWS, however its messages lie:
// evenly, all long ago, lately or at once. Reading those posted since the answer says
// costs over three quarters of the bound and no more than it, where passing by
// another speaker's costs half of reading one, rounded down for each stretch.
//
// Mutation: read the newest that are sure to fit and no more, or charge every
// speaker's alike.
func TestACommonWordIsLookedForAsFarBackAsTheBoundAllows(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const total = 1_200
	says := map[string]func(i int) bool{
		"evenly": func(i int) bool { return i%3 == 0 },
		"before": func(i int) bool { return i < 400 },
		"after":  func(i int) bool { return i >= 800 },
		"atonce": func(i int) bool { return i >= 500 && i < 900 && i%2 == 0 },
		"ends":   func(i int) bool { return i < 200 || i >= 1_100 },
	}
	words := slices.Sorted(maps.Keys(says))
	rows := make([]chatRow, total)
	speaker := func(i int) string { return []string{"ada", "bo", "bo", "bo", "bo", "bo"}[i%7%6] }
	for i := range rows {
		body := "nothing"
		for _, word := range words {
			if says[word](i) {
				body += " " + word
			}
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: fmt.Sprintf("room%d", i%4), author: speaker(i),
			body: body, createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)

	for _, word := range words {
		for _, author := range []string{"", "ada", "bo"} {
			for _, bound := range []int64{40, 100} {
				search.SetChatScan(indexer, bound)
				found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: word, Author: author,
					Channels: []string{"room0", "room1", "room2", "room3"}})
				if err != nil {
					t.Fatal(err)
				}
				if found.Cut == nil || !slices.Equal(found.Cut.Words, []string{word}) {
					t.Fatalf("%q of %q at %d answers the cut %v, want the word", word, author, bound, found.Cut)
				}
				passed, read := int64(0), int64(0)
				for i, row := range rows {
					if says[word](i) && row.createdAt > store.EncodeTime(found.Cut.Since) {
						passed++
						if author == "" || row.author == author {
							read++
						}
					}
				}
				cost, rounded := read, int64(0)
				if author != "" {
					cost, rounded = read+(passed-read)/2, 4
				}
				if cost > bound+rounded || bound-cost > bound/4 {
					t.Errorf("%q of %q at %d was looked for in %d messages since %v, %d of them read, a cost of %d",
						word, author, bound, passed, found.Cut.Since.UnixMicro(), read, cost)
				}
			}
		}
	}
}

// A LONG SEARCH READS NO MORE THAN A SHORT ONE: more common words than may each be read as
// far back as the bound allows share what those would, so a pasted paragraph costs no more
// than a phrase, and the commonest is looked for in half an even share of its newest
// messages. What a rarer word does not need goes to the commoner ones, and no more.
//
// Mutation: bound each word alone, and a long search reads as many times more; keep nothing
// for the later ones, and the last is looked for in no message; keep what the rare ones
// left, and it is read by nobody; or charge a word nothing for what it read, and the last
// one reads what is not left.
func TestALongSearchReadsNoMoreThanAShortOne(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const bound, whole = 40, search.ChatWholeWords
	named := func(what string, n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("%s%d", what, i))
		}
		return out
	}
	// The oldest say a rare word each, the next every one of a few words said
	// thirty-two times, and the rest every common one.
	const often = whole * bound / (whole + 1)
	rare, some, common := named("rare", whole), named("some", whole), named("common", 2*whole)
	rows := make([]chatRow, 400)
	for i := range rows {
		body := strings.Join(common, " ")
		switch {
		case i < whole:
			body = rare[i]
		case i < whole+often:
			body = strings.Join(some, " ")
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, bound)

	for name, one := range map[string]struct {
		asked [][]string
		share int
	}{
		"as many common words as may be read whole": {[][]string{common[:whole]}, bound},
		"twice as many":           {[][]string{common}, bound / 4},
		"beside as many rare":     {[][]string{rare, common[:whole]}, bound - whole},
		"one beside as many some": {[][]string{some, common[:1]}, often},
	} {
		asked := strings.Join(slices.Concat(one.asked...), " ")
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: asked, Channels: []string{"ops"},
			Limit: search.MaxChatSearchLimit})
		if err != nil {
			t.Fatal(err)
		}
		if found.Cut == nil {
			t.Fatalf("%s: the answer to %q names no word it left messages unread for", name, asked)
		}
		read := 0
		for _, row := range rows {
			if row.createdAt > store.EncodeTime(found.Cut.Since) {
				read++
			}
		}
		if read > one.share || one.share-read > one.share/4 {
			t.Errorf("%s: a common word of %q was looked for in %d messages, want at most %d and over three "+
				"quarters of them", name, asked, read, one.share)
		}
	}
}

// A MESSAGE THAT NO WORD BROUGHT IN MAY BEAT THE BEST BY TWO WORDS TOGETHER, where neither would
// alone: one the search read too little of, and a commoner one it looked for in the messages
// found by then alone, the best being settled. The word it left unread is named.
//
// Mutation: count for such a message only the words that were read in part.
func TestAMessageNoWordBroughtInCountsAllItMaySay(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rows := make([]chatRow, 600)
	for i := range rows {
		body := "nothing said"
		switch {
		case i == 0:
			body = strings.Repeat("backup common ", 8)
		case i < 160:
			body = "backup filler filler filler filler filler filler"
		case i < 460:
			body = "common said"
		case i >= 555:
			body = "seldom filler filler filler"
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, 60)
	q := search.ChatQuery{Text: "seldom backup common", Channels: []string{"ops"}, Limit: search.MaxChatSearchLimit}
	if best := weighEveryMessage(analyzed(rows), q)[0]; best.id != rows[0].id {
		t.Fatalf("the best is %s, so the case shows nothing", best.id)
	}
	found, err := indexer.SearchMessages(ctx, q)
	if err != nil || found.Cut == nil || !slices.Equal(found.Cut.Words, []string{"backup"}) {
		t.Fatalf("the answer without the best message names %+v (%v), want the word backup", found.Cut, err)
	}
}

// THE RAREST OF MANY WORDS REACHES FURTHEST BACK FOR THEM ALL: what a question is about is said
// in an old message that says its rarest word, and an even share of the reading would leave
// it unread.
//
// Mutation: give each word an even share, and half of the messages found say none but the
// common ones.
func TestTheRarestOfManyWordsReachesFurthest(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const bound = search.MaxChatSearchLimit
	common := "alpha beta gamma delta epsilon"
	rows := make([]chatRow, 400)
	for i := range rows {
		body := common
		if i < 60 {
			body = "seldom"
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, bound)
	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: common + " seldom", Channels: []string{"ops"}, Limit: bound})
	if err != nil || len(found.Hits) != bound {
		t.Fatalf("%d messages are found (%v), want %d", len(found.Hits), err, bound)
	}
	for i, hit := range found.Hits {
		if want := fmt.Sprintf("m%05d", 59-i); hit.MessageID != want {
			t.Fatalf("message %d found is %s, want %s: the newest %d that say the rarest word", i, hit.MessageID, want, bound)
		}
	}
}

// LOOKING FOR HOW FAR BACK A LIST MAY BE READ IS PAID FOR BY THE WHOLE SEARCH, each word having
// an even share of what those before it left. A word said all the time long ago and now and
// then since takes several tries: alone it has them, and is read as far back as it may be;
// behind another such word it has half of them for certain, and is not where it needs more.
//
// Mutation: allow each word no more tries than its list may cost, and the one alone is read
// less far; let the first word take them all, and the second is read in the newest messages
// alone; or charge a word nothing for its tries, and a search of many hard words costs as
// many times one's.
func TestLookingForHowFarIsPaidForByTheWholeSearch(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	says := map[string]func(i int) bool{
		"rollback": func(i int) bool { return i < 100 || i%25 == 24 },
		"deploy":   func(i int) bool { return i >= 400 && i < 900 || i%60 == 59 },
		"canary":   func(i int) bool { return i < 200 || i%50 == 49 },
		"staging":  func(i int) bool { return i < 900 || i%100 == 99 },
	}
	rows := make([]chatRow, 1_200)
	for i := range rows {
		body := "nothing"
		for word, said := range says {
			if said(i) {
				body += " " + word
			}
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	for _, one := range []struct {
		beside, word string
		bound        int64
		least, most  int64
	}{
		{"", "deploy", 20, 15, 20},
		{"rollback", "deploy", 20, 1, 10},
		{"canary", "staging", 30, 23, 30},
	} {
		search.SetChatScan(indexer, one.bound)
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: one.beside + " " + one.word,
			Channels: []string{"ops"}, Limit: search.MaxChatSearchLimit})
		if err != nil || found.Cut == nil || !slices.Contains(found.Cut.Words, one.word) {
			t.Fatalf("%q beside %q is answered as cut by %+v (%v)", one.word, one.beside, found.Cut, err)
		}
		read := int64(0)
		for i, row := range rows {
			if says[one.word](i) && row.createdAt > store.EncodeTime(found.Cut.Since) {
				read++
			}
		}
		if read < one.least || read > one.most {
			t.Errorf("%q beside %q is looked for in %d messages that say it, want %d to %d", one.word, one.beside,
				read, one.least, one.most)
		}
	}
}

// WHAT A RARER WORD FOUND IS LOOKED UP FOR AN EVEN SHARE TOO, of what one list may cost, and
// a word whose share ran out says so: nine old messages say a rare word and every common
// one, and each common one may be looked up in one or two of them, so the sixth best
// answered may be short of any.
//
// Mutation: look up whatever was found, and no word is named; or charge a word nothing
// for it, and the last ones look all nine up.
func TestWhatARarerWordFoundIsLookedUpForAnEvenShare(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	// What looking all nine up costs, so that it is never done in place of reading a list.
	const bound, common = 9 * 4, 2 * search.ChatWholeWords
	var words []string
	for i := range common {
		words = append(words, fmt.Sprintf("common%d", i))
	}
	rows := make([]chatRow, 400)
	for i := range rows {
		body := strings.Join(words, " ")
		if i < 9 {
			body += " seldom"
		}
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, bound)
	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "seldom " + strings.Join(words, " "),
		Channels: []string{"ops"}, Limit: 6})
	if err != nil {
		t.Fatal(err)
	}
	if found.Cut == nil {
		t.Fatal("an answer whose words were not all looked for in what the rare one found names none")
	}
	if named := slices.Sorted(slices.Values(found.Cut.Words)); !slices.Equal(named, words) {
		t.Errorf("an answer whose every common word was looked for in one or two of the nine messages the rare "+
			"one found names %q", named)
	}
	if len(found.Hits) != 6 || store.EncodeTime(found.Hits[0].CreatedAt) != 1_008 {
		t.Errorf("the newest that says them all is not first: %+v", found.Hits)
	}
}

// AN OLD MESSAGE THAT SAYS A RARER WORD BESIDE A COMMON ONE IS FOUND, and first, at
// what it scores: the common word is looked up in the messages the rarer one found.
// The answer still says since when it was looked for, while a message that says it
// alone could be among the best, and stops saying so once none could.
//
// Mutation: weigh a cut word in the messages its list was read for alone, and the old
// message ranks below every newer one that says the rarer word; or name every cut
// word, whatever the answer holds.
func TestAnOldMessageThatSaysARarerWordBesideACommonOneIsFound(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const bound = 60
	rows := []chatRow{{id: "both", body: "the deploy broke and the rollback fixed it"}}
	for i := range 200 {
		rows = append(rows, chatRow{id: fmt.Sprintf("m%05d", i), body: "another deploy went out"})
	}
	for i := range 20 {
		rows = append(rows, chatRow{id: fmt.Sprintf("r%05d", i), body: "the printer broke and the rollback fixed it"})
	}
	for i := range rows {
		rows[i].room, rows[i].author = "ops", "ada"
		rows[i].createdAt, rows[i].version = int64(1_000+i), int64(100+i)
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)

	all := search.ChatQuery{Text: "Deploy rollback", Channels: []string{"ops"}, Limit: search.MaxChatSearchLimit}
	whole, err := indexer.SearchMessages(ctx, all)
	if err != nil || whole.Cut != nil {
		t.Fatalf("read whole, the words are cut as %v (%v)", whole.Cut, err)
	}
	search.SetChatScan(indexer, bound)
	found, err := indexer.SearchMessages(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Hits) == 0 || found.Hits[0].MessageID != "both" || !sameScore(found.Hits[0].Score, whole.Hits[0].Score) {
		t.Fatalf("the old message that says both is not first at %v: %+v", whole.Hits[0].Score, found.Hits)
	}
	if found.Cut == nil || !slices.Equal(found.Cut.Words, []string{"deploy"}) ||
		store.EncodeTime(found.Cut.Since) <= 1_000 {
		t.Fatalf("the answer names the cut %v, want deploy, since a message later than the first", found.Cut)
	}

	// THE FIVE BEST SAY THE RARER WORD, and outrank any that says the common one alone. Twenty
	// say it, too many to look the common one up in for less than reading its list.
	few, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "deploy rollback", Channels: []string{"ops"}, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if few.Cut != nil || len(few.Hits) != 5 || few.Hits[0].MessageID != "both" {
		t.Fatalf("an answer no unread message could be in names the cut %v and holds %+v", few.Cut, few.Hits)
	}
}

// AN OLD MESSAGE IS LOOKED UP WHILE IT MAY BE AMONG THE BEST, however little the rarer word
// gave it: a long one that says that word once and the common one over and over beats a
// short one that says the rarer alone, which scores far more until the common one is
// weighed. A page of the short ones and thirty long are asked for the best one, the best
// two and so on, so that each stands at the edge of some answer.
//
// Mutation: look up those that are among the best already, or that half of what the words
// left can add would bring there.
func TestAnOldMessageIsLookedUpWhileItMayBeAmongTheBest(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	company := make([]chatRow, 660)
	for i := range company {
		body := []string{"common once more", "nothing once more"}[i%2]
		switch long := i - search.MaxChatSearchLimit; {
		case long < 0:
			body = "seldom"
		case long < 30:
			body = "seldom" + strings.Repeat(" common", 8) + strings.Repeat(" filler", 2*long)
		}
		company[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "ada", body: body,
			createdAt: int64(1_000 + i), version: int64(100 + i)}
	}
	writeChatRows(t, db, company...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, 150)
	messages, whole := analyzed(company), 0
	for limit := 1; limit <= search.MaxChatSearchLimit; limit++ {
		q := search.ChatQuery{Text: "seldom common", Channels: []string{"ops"}, Limit: limit}
		found, err := indexer.SearchMessages(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if found.Cut == nil {
			whole++
			holdsRanking(t, fmt.Sprintf("the best %d", limit), found.Hits, weighEveryMessage(messages, q), limit)
		}
	}
	if whole < search.MaxChatSearchLimit/2 {
		t.Fatalf("only %d answers left nothing out, so the case shows little", whole)
	}
}

// A STRETCH THAT HOLDS TOO MANY IS NOT TAKEN FOR READ, though none of what was read of it is
// the speaker's: what they say in the rest of it would be missing from an answer that says
// nothing of it. Two hundred speakers say a word once each, one after the other, between
// its being said now and then and hardly ever.
//
// Mutation: read of one speaker's stretch one posting fewer than shows it holds too many.
func TestAStretchThatHoldsTooManyIsNotTakenForRead(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const speakers = 200
	var rows []chatRow
	say := func(author, body string) {
		rows = append(rows, chatRow{id: fmt.Sprintf("m%05d", len(rows)), room: "ops", author: author, body: body,
			createdAt: int64(1_000 + len(rows)), version: int64(100 + len(rows))})
	}
	each := func(body string) {
		for i := range speakers {
			say(fmt.Sprintf("seat%d", i), body)
		}
	}
	each("hello")
	for i := range 400 {
		say("bo", []string{"a deploy", "nothing"}[min(i%40, 1)])
	}
	said := len(rows)
	each("the deploy broke")
	for range 300 {
		say("bo", "nothing")
	}
	say("bo", "a deploy")
	each("goodbye")
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	found := 0
	for _, bound := range []int64{10, 20} {
		search.SetChatScan(indexer, bound)
		for i, row := range rows[said : said+speakers] {
			got, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "deploy", Channels: []string{"ops"}, Author: row.author})
			if err != nil {
				t.Fatal(err)
			}
			found += len(got.Hits)
			if len(got.Hits) == 0 && (got.Cut == nil || row.createdAt > store.EncodeTime(got.Cut.Since)) {
				t.Errorf("at %d the message of speaker %d, posted at %d, is not found, and the cut is %+v", bound, i,
					row.createdAt, got.Cut)
			}
		}
	}
	if found < 20 {
		t.Fatalf("%d of the messages are found, so the case shows little", found)
	}
}

// AN OLD MESSAGE THAT SAYS ONLY COMMON WORDS IS NOT FOUND, AND THE ANSWER SAYS SO: the
// words, and since when every message was weighed. Narrowed to the room it was posted
// in, or to who posted it, the same words reach back to it. ONE SPEAKER'S are read from
// their last message to their first, and what others said before or since is no matter; of
// one who wrote only in a room the asker may not read, the answer is the one for a handle
// nobody has.
//
// Mutation: drop the report and the short answer reads as a whole one; read a speaker's
// words from the newest anybody posted, or name what others said before their first; or
// place a speaker by the whole company's messages.
func TestAnAnswerNamesTheCommonWordsItCutAndNarrowingReachesFurther(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rows := []chatRow{{id: "both", room: "quiet", author: "ada", body: "the deploy broke and the rollback fixed it"}}
	for range 120 {
		rows = append(rows, chatRow{id: fmt.Sprintf("h%05d", len(rows)), room: "hidden", author: "eve", body: "a deploy, a rollback"})
	}
	for i := range 240 {
		body := "another deploy went out"
		if i%2 == 0 {
			body = "one more rollback"
		}
		author := "bo"
		switch {
		case i < 5:
			author = "dee"
		case i >= 230:
			author = "cy"
		}
		rows = append(rows, chatRow{id: fmt.Sprintf("m%05d", i), room: "busy", author: author, body: body})
	}
	for i := range rows {
		rows[i].createdAt, rows[i].version = int64(1_000+i), int64(100+i)
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, 40)

	ask := func(q search.ChatQuery) ([]string, *search.ChatCut) {
		t.Helper()
		q.Text = "deploy rollback"
		found, err := indexer.SearchMessages(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(found.Hits))
		for i, hit := range found.Hits {
			ids[i] = hit.MessageID
		}
		return ids, found.Cut
	}
	both := []string{"busy", "quiet"}
	found, cut := ask(search.ChatQuery{Channels: both})
	if slices.Contains(found, "both") {
		t.Fatal("the premise: the oldest message is found at a bound of forty messages a word")
	}
	if cut == nil || len(cut.Words) != 2 || !slices.Contains(cut.Words, "deploy") ||
		!slices.Contains(cut.Words, "rollback") || store.EncodeTime(cut.Since) <= 1_000 {
		t.Fatalf("the answer that misses it names %v, want both words and since when", cut)
	}
	for name, one := range map[string]struct {
		asked search.ChatQuery
		found int
	}{
		"its room":                     {search.ChatQuery{Channels: []string{"quiet"}}, 1},
		"who posted it":                {search.ChatQuery{Channels: both, Author: "ada"}, 1},
		"who has written since":        {search.ChatQuery{Channels: both, Author: "cy"}, 10},
		"who has written none since":   {search.ChatQuery{Channels: both, Author: "dee"}, 5},
		"who wrote in no room of them": {search.ChatQuery{Channels: both, Author: "eve"}, 0},
		"a handle nobody has":          {search.ChatQuery{Channels: both, Author: "nobody"}, 0},
	} {
		found, cut := ask(one.asked)
		if len(found) != one.found || cut != nil || one.found == 1 && found[0] != "both" {
			t.Errorf("narrowed to %s the answer is %v, and the cut %v", name, found, cut)
		}
	}
}

// ONE SPEAKER'S WORDS ARE READ THE RAREST FIRST WHERE THEY WROTE, whatever other rooms say:
// a word all the rooms say all the time and theirs hardly ever finds their old message,
// which the word only their room says would have kept from being read that far.
//
// Mutation: keep the order of the rooms searched.
func TestASpeakersWordsAreReadTheRarestWhereTheyWroteFirst(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rows := []chatRow{{id: "old", room: "theirs", author: "ada", body: "the offsite moved"}}
	for i := range 300 {
		rows = append(rows, chatRow{id: fmt.Sprintf("o%05d", i), room: "others", author: "bo", body: "the offsite is on"})
	}
	for i := range 200 {
		rows = append(rows, chatRow{id: fmt.Sprintf("t%05d", i), room: "theirs", author: "ada", body: "the printer jams"})
	}
	for i := range rows {
		rows[i].createdAt, rows[i].version = int64(1_000+i), int64(100+i)
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	search.SetChatScan(indexer, 20)
	found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "offsite printer", Author: "ada",
		Channels: []string{"theirs", "others"}, Limit: 40})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(found.Hits, func(h search.ChatHit) bool { return h.MessageID == "old" }) {
		t.Errorf("the one message of ada's that says the offsite is not among the %d answered, cut as %v",
			len(found.Hits), found.Cut)
	}
}

// A LONG QUESTION IS ANSWERED BY ITS RAREST WORDS once those have found a page, wherever in it
// they stand: a message found by the rarest scores for the last of those beside it, and for
// no commoner one.
//
// Mutation: look for every word, for one fewer, or for the first of them.
func TestALongQuestionIsAnsweredByItsRarestWords(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	const looked = search.ChatSearchWords
	words := make([]string, looked+3)
	for i := range words {
		words[i] = fmt.Sprintf("word%d", i)
	}
	rows := []chatRow{{body: strings.Join([]string{words[0], words[looked-1], words[looked]}, " ")}}
	for i, word := range words[1:] {
		for range 2 * (i + 2) {
			rows = append(rows, chatRow{body: "only " + word})
		}
	}
	for i := range rows {
		rows[i].id, rows[i].room, rows[i].author = fmt.Sprintf("m%05d", i), "ops", "ada"
		rows[i].createdAt, rows[i].version = int64(1_000+i), int64(100+i)
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	scores := func(rarest int) float64 {
		t.Helper()
		asked := slices.Clone(words[:rarest])
		slices.Reverse(asked)
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: strings.Join(asked, " "), Channels: []string{"ops"}})
		if err != nil || found.Cut != nil || len(found.Hits) == 0 || found.Hits[0].MessageID != "m00000" {
			t.Fatalf("a question of the %d rarest words is answered as %+v (%v)", rarest, found, err)
		}
		return found.Hits[0].Score
	}
	fewer, most, all := scores(looked-1), scores(looked), scores(len(words))
	if most <= fewer || !sameScore(all, most) {
		t.Errorf("the message that says the rarest word scores %v of %d words, %v of %d and %v of %d: want the "+
			"second above the first, and the third the same", fewer, looked-1, most, looked, all, len(words))
	}
}

// A LONG QUESTION GOES ON TO ITS COMMONER WORDS while the rarest have found less than a page,
// so that nothing found never means that a word was left out: the one message of a speaker's
// says none of the many words that others say less often. HOW MANY ARE ASKED FOR CHANGES
// NOTHING of it: the best scores for the commonest word whether one is or a page.
//
// Mutation: look for the rarest alone, however little they find, or go on only until as many
// as asked for are found.
func TestALongQuestionGoesOnWhileItFindsLessThanAPage(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rows := []chatRow{{id: "hers", author: "ada", body: "deploy"}, {body: "deploy"}, {id: "both", body: "word0 deploy"}}
	asked := "deploy word0"
	for i := 1; i < search.ChatSearchWords; i++ {
		word := fmt.Sprintf("word%d", i)
		rows, asked = append(rows, chatRow{body: word}), asked+" "+word
	}
	for i := range rows {
		rows[i].room, rows[i].createdAt, rows[i].version = "ops", int64(1_000+i), int64(100+i)
		rows[i].id, rows[i].author = cmp.Or(rows[i].id, fmt.Sprintf("m%05d", i)), cmp.Or(rows[i].author, "bo")
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	ask := func(author string, limit int) []search.ChatHit {
		t.Helper()
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: asked, Channels: []string{"ops"},
			Author: author, Limit: limit})
		if err != nil || found.Cut != nil || len(found.Hits) == 0 {
			t.Fatalf("a long question asked of %q finds %d messages and leaves %+v unread (%v)", author,
				len(found.Hits), found.Cut, err)
		}
		return found.Hits
	}
	if hers := ask("ada", search.MaxChatSearchLimit); len(hers) != 1 || hers[0].MessageID != "hers" {
		t.Errorf("asked of the one speaker who says only its commonest word, a long question finds %+v", hers)
	}
	all, first := ask("", search.MaxChatSearchLimit), ask("", 1)
	if len(all) != len(rows) {
		t.Errorf("a long question finds %d messages, want all %d that say a word of it", len(all), len(rows))
	}
	if all[0].MessageID != "both" || first[0].MessageID != "both" || !sameScore(all[0].Score, first[0].Score) {
		t.Errorf("the best of a page is %s at %v, and alone %s at %v", all[0].MessageID, all[0].Score,
			first[0].MessageID, first[0].Score)
	}
}

// A WORD READ TO THE END OF ITS LIST IS NOT NAMED, where the bound was all but spent on it
// and the messages its list began with are gone: the index keeps where a list began.
// Asked of one speaker, whose messages and the others passed by cost less than the bound
// where the list holds more of them.
//
// Mutation: name a word by how far its list was read, not by whether it leaves any.
func TestAWordReadToTheEndOfItsListIsNotNamed(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	rows := make([]chatRow, 60)
	for i := range rows {
		rows[i] = chatRow{id: fmt.Sprintf("m%05d", i), room: "ops", author: "bo", body: "another deploy went out",
			createdAt: int64(1_000 + i), version: int64(100 + i)}
		if i%4 == 0 {
			rows[i].author = "ada"
		}
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	execReplicated(t, db, `DELETE FROM chat_messages WHERE created_at < ?`, 1_020)
	sweepAll(ctx, t, indexer)
	assertIndexed(ctx, t, indexer, 40)

	for bound, cut := range map[int64]bool{30: false, 20: true} {
		search.SetChatScan(indexer, bound)
		found, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "deploy", Author: "ada",
			Channels: []string{"ops"}, Limit: 40})
		if err != nil {
			t.Fatal(err)
		}
		if (found.Cut != nil) != cut || !cut && len(found.Hits) != 10 {
			t.Errorf("at %d the ten of forty messages that are ada's are answered as %d, the cut %v", bound,
				len(found.Hits), found.Cut)
		}
	}
}

// A CUT OF MANY WORDS NAMES A FEW AND COUNTS THE REST: a long question's would list the
// question back.
//
// Mutation: name every word.
func TestACutOfManyWordsNamesAFew(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]string{
		"deploy":                       `that say "deploy" may`,
		"deploy rollback staging":      `that say "deploy", "rollback" or "staging" may`,
		"what did we decide about the": `that say "what", "did", "we" or 3 more of the words asked for may`,
	} {
		if said := (search.ChatCut{Words: strings.Fields(words)}).String(); !strings.Contains(said, want) {
			t.Errorf("a cut of %q is told as %q, want it to say %q", words, said, want)
		}
	}
}

// A CUT IS TOLD UP TO THE WHOLE SECOND AFTER IT, so the message it names is not past the time
// given.
//
// Mutation: cut the instant to its second.
func TestACutIsToldNoEarlierThanItIs(t *testing.T) {
	t.Parallel()
	for after, want := range map[time.Duration]string{0: "09:00:00Z", time.Microsecond: "09:00:01Z",
		time.Second - time.Microsecond: "09:00:01Z", time.Second: "09:00:01Z"} {
		cut := search.ChatCut{Words: []string{"deploy"}, Since: time.Date(2031, 4, 1, 9, 0, 0, 0, time.UTC).Add(after)}
		if said := cut.String(); !strings.HasPrefix(said, "messages up to 2031-04-01T"+want+" that say") {
			t.Errorf("a cut %s past nine is told as %q, want it up to %s", after, said, want)
		}
	}
}

// OF TWO MESSAGES AS GOOD THE NEWEST COMES FIRST, whichever rooms they are in: an old
// answer to a question asked every week is the one less likely to hold. The newest fill a
// short answer, and one edited long after it was posted, which the index met as of the
// edit, comes where it was posted.
//
// Mutation: order a tie by the key, and the room met last comes first; or leave the
// messages answered in the order the index numbered them.
func TestOfTwoChatMessagesAsGoodTheNewestComesFirst(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	var rows []chatRow
	for i := range 9 {
		rows = append(rows, chatRow{id: "m" + itoa(9-i), room: "c" + itoa(i%3), author: "ada", body: "the offsite is on",
			createdAt: int64(1_000 + i), version: int64(100 + i)})
	}
	writeChatRows(t, db, rows...)
	sweepAll(ctx, t, indexer)
	rooms := []string{"c0", "c1", "c2"}
	few, err := indexer.SearchMessages(ctx, search.ChatQuery{Text: "offsite", Channels: rooms, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(few.Hits) != 3 || store.EncodeTime(few.Hits[2].CreatedAt) != 1_006 {
		t.Fatalf("of nine messages that say one thing the newest three are answered as %+v", few.Hits)
	}
	writeChatRows(t, db, chatRow{id: "m0", room: "c1", author: "ada", body: "the offsite is on",
		createdAt: 900, version: 500})
	sweepAll(ctx, t, indexer)
	hits := searchChat(ctx, t, indexer, "offsite", rooms...)
	if len(hits) != 10 {
		t.Fatalf("ten messages that say one thing are answered as %+v", hits)
	}
	for i, hit := range hits[1:] {
		if store.EncodeTime(hits[i].CreatedAt) <= store.EncodeTime(hit.CreatedAt) {
			t.Fatalf("of ten messages that say one thing the one posted at %v is answered before the one at %v",
				hits[i].CreatedAt, hit.CreatedAt)
		}
	}
}

// A HANDLE GOES WITH THE LAST MESSAGE IT WROTE. The index numbers its speakers, and a
// number kept past the messages would keep the handle of a person the company erased.
//
// Mutation: keep a speaker's row at no messages.
func TestASpeakersHandleGoesWithTheirLastMessage(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeChatRows(t, db,
		chatRow{id: "a1", room: "c1", author: "ada", body: "one", createdAt: 1_000, version: 100},
		chatRow{id: "a2", room: "c1", author: "ada", body: "two", createdAt: 1_001, version: 101},
		chatRow{id: "b1", room: "c1", author: "bo", body: "three", createdAt: 1_002, version: 102})
	sweepAll(ctx, t, indexer)
	speakers := func() []string {
		t.Helper()
		return chatNamesHeld(ctx, t, db, `SELECT handle FROM chat_index_speakers ORDER BY handle`)
	}
	eraseMessages(t, db, 9_000, "a2")
	sweepAll(ctx, t, indexer)
	if got := speakers(); !slices.Equal(got, []string{"ada", "bo"}) {
		t.Fatalf("with one of ada's messages left the index names %v", got)
	}
	eraseMessages(t, db, 9_001, "a1")
	sweepAll(ctx, t, indexer)
	if got := speakers(); !slices.Equal(got, []string{"bo"}) {
		t.Fatalf("with none of ada's messages left the index still names %v", got)
	}
	// AND A NUMBER TAKEN UP AGAIN is its new holder's alone.
	writeChatRows(t, db, chatRow{id: "c1", room: "c2", author: "cy", body: "four", createdAt: 1_003, version: 103})
	sweepAll(ctx, t, indexer)
	assertStatisticsCounted(ctx, t, db)
	if hits := searchChat(ctx, t, indexer, "three", "c1"); len(hits) != 1 || hits[0].Author != "bo" {
		t.Fatalf("bo's message answers as %+v", hits)
	}
}

// AN EDITED MESSAGE KEEPS ITS PLACE AMONG THE MESSAGES: it was posted when it was, and
// one given a new number would take up the newest of a common word's reading.
//
// Mutation: number a message again when it is indexed again.
func TestAnEditedMessageKeepsItsPlace(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	ctx := t.Context()
	indexer := search.NewChatIndexer(db, db.Replicated().Reader())
	writeMessages(t, db, 0, 6, "c1", "the original wording")
	sweepAll(ctx, t, indexer)
	order := func() []string {
		t.Helper()
		return chatNamesHeld(ctx, t, db, `SELECT id FROM chat_docs WHERE doc > 0 ORDER BY doc`)
	}
	before := order()
	execReplicated(t, db, `UPDATE chat_messages SET body = ?, version = ? WHERE id = ?`, "reworded since", 5_000, "m2")
	sweepAll(ctx, t, indexer)
	if after := order(); !slices.Equal(before, after) || len(after) != 6 {
		t.Fatalf("an edit moved the messages from %v to %v", before, after)
	}
}

// chatNamesHeld is one column of the index, read whole.
func chatNamesHeld(ctx context.Context, t *testing.T, db *store.DB, query string) []string {
	t.Helper()
	rows, err := db.SQL().QueryContext(ctx, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}
