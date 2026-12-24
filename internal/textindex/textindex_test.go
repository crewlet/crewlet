package textindex_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/textindex"
)

// counted is each term Analyze makes of text, and how many times text holds it.
func counted(text string) map[string]int {
	out := map[string]int{}
	entries, _ := textindex.Analyze(text)
	for _, e := range entries {
		out[e.Term] = e.Freq
	}
	return out
}

// ONE TOKENIZER, BOTH SIDES. An index is only as good as the promise that the
// query side ran exactly the function the write side ran — and the failure of
// that promise is silent: a query for a word plainly in the document returns
// nothing, and nothing anywhere says why.
func TestTheQuerySideTokenizesLikeTheIndexSide(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"Deploy the k8s pipeline",
		"work_items and deploy-pipeline, v2",
		"Übersicht — Q3 planning",
		"CI/CD: rollback? YES.",
		"Kubernetes集群管理, サーバーを再起動する",
	} {
		indexed := counted(text)
		queried := textindex.Terms(text)
		if len(indexed) != len(queried) {
			t.Errorf("%q indexed %d terms and queried %d: %v vs %v",
				text, len(indexed), len(queried), indexed, queried)
			continue
		}
		for _, term := range queried {
			if indexed[term] == 0 {
				t.Errorf("%q: query term %q is not in the indexed set %v",
					text, term, indexed)
			}
		}
	}
}

// The analyzer's rules, each with the failure it prevents.
func TestTheAnalyzersRules(t *testing.T) {
	t.Parallel()

	// Case folds, so a title's word matches a body's.
	if got := counted("Deploy deploy DEPLOY"); got["deploy"] != 3 {
		t.Errorf("case is not folded: %v", got)
	}

	// Hyphens and underscores split, so half a compound is findable.
	got := counted("deploy-pipeline work_items")
	for _, want := range textindex.Terms("deploy pipeline work items") {
		if got[want] == 0 {
			t.Errorf("%q did not survive splitting: %v", want, got)
		}
	}

	// Digits stay attached, so k8s and v2 are one term each rather than a
	// dropped letter and a number.
	got = counted("k8s v2 s3")
	for _, want := range []string{"k8s", "v2", "s3"} {
		if got[want] != 1 {
			t.Errorf("%q was split or dropped: %v", want, got)
		}
	}

	// A single character carries no signal and would own the largest
	// posting list in the index.
	if got := counted("a b the"); len(got) != 1 || got["the"] != 1 {
		t.Errorf("one-character tokens survived: %v", got)
	}

	// STOP WORDS ARE KEPT, deliberately: a page titled "The Why" must be
	// findable, and length normalisation already denies a common word most
	// of its influence.
	if got := counted("The Why"); len(got) != 2 {
		t.Errorf("a stop list crept in: %v", got)
	}

	// Empty in, nothing out.
	for _, text := range []string{"", "- , !"} {
		if entries, length := textindex.Analyze(text); entries != nil || length != 0 {
			t.Errorf("%q, a text with no word, produced %v and a length of %d", text, entries, length)
		}
	}
}

// A DOCUMENT'S TERMS SAY WHICH FORMS IT WROTE, and a query's which it typed: one entry a term however many
// forms it is written in, its count theirs together and Forms each form's own, empty where the term is written
// as itself alone; the terms sorted, so one text is always one answer; and the length every word.
//
// Mutation: make an entry of each form, leave a form out of the count, or name the one form that is the term
// itself, and this goes red.
func TestADocumentsTermsSayWhichFormsItWrote(t *testing.T) {
	t.Parallel()
	entries, length := textindex.Analyze("Deploys, deployed: the deploys of the pipeline. k8s 集群管理")
	want := []textindex.Entry{
		{Term: "deploy", Freq: 3, Forms: "deployed 1 deploys 2"},
		{Term: "k8s", Freq: 1},
		{Term: "of", Freq: 1},
		{Term: "pipelin", Freq: 1, Forms: "pipeline 1"},
		{Term: "the", Freq: 2},
		{Term: "管理", Freq: 1},
		{Term: "群管", Freq: 1},
		{Term: "集群", Freq: 1},
	}
	if !slices.Equal(entries, want) || length != 11 {
		t.Errorf("Analyze = %+v and a length of %d, want %+v and 11", entries, length, want)
	}
	asked := textindex.QueryTerms("deploying the pipelines deploys Deploying")
	if len(asked) != 3 || asked[0].Term != "deploy" || !slices.Equal(asked[0].Forms, []string{"deploying", "deploys"}) ||
		asked[1].Term != "the" || asked[2].Term != "pipelin" || !slices.Equal(asked[2].Forms, []string{"pipelines"}) {
		t.Errorf("QueryTerms = %+v, want each term once, in the order typed, with each form typed once", asked)
	}
}

// THE FORM TYPED COUNTS IN FULL AND ANY OTHER AT A THIRD, in one term frequency: a document that writes the
// word as it was typed outranks one that writes it as often otherwise, which is still found; and a document's
// occurrences add up before they saturate, so writing both forms is worth no more than writing one as often. Beside
// that the term's presence counts once, in whichever forms.
//
// Mutation: count every form alike, count none but the typed, or score each form on its own, and this goes red.
func TestTheFormTypedCountsMore(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 100, AvgLength: 200}
	idf := textindex.IDF(100, 10)
	asked := textindex.QueryTerms("deploying")[0]
	score := func(freq int, forms string) float64 {
		return textindex.ProseProfile.Score(idf, textindex.Posting{DocID: "d", Freq: freq,
			Typed: asked.Typed(freq, forms), Length: 200}, c)
	}
	typed, others, both := score(3, "deploying 3"), score(3, "deployed 1 deploys 2"), score(3, "deployed 1 deploying 2")
	if !(typed > both && both > others && others > 0) {
		t.Errorf("three of the form typed score %v, two of it and another %v, three others %v, want them in that "+
			"order and none 0", typed, both, others)
	}
	k1 := textindex.ProseProfile.K1()
	for _, tc := range []struct {
		freq  int
		forms string
		tf    float64
	}{
		{3, "deploying 3", 3}, {3, "deployed 1 deploys 2", 0.9}, {3, "deployed 1 deploying 2", 2.3},
		{2, "", 0.6}, // the term written as itself is a form like another
	} {
		if got, want := score(tc.freq, tc.forms), idf*(tc.tf*(k1+1)/(tc.tf+k1)+1); math.Abs(got-want) > 1e-9 {
			t.Errorf("%q scores %v, want %v: a term frequency of %v, saturated once, and the term's presence",
				tc.forms, got, want, tc.tf)
		}
	}
	if got := textindex.QueryTerms("deploy")[0].Typed(2, ""); got != 2 {
		t.Errorf("a document that writes the term as itself holds %d of the 2 the query typed, want both", got)
	}
}

// A LONG TOKEN IS CUT ON A RUNE BOUNDARY. A plain byte slice splits a
// multi-byte rune, and the invalid UTF-8 that produces is substituted by the
// JSON encoder — so the query side analyzes the same word to a different term
// and never matches it.
func TestALongTokenIsCutWithoutBreakingARune(t *testing.T) {
	t.Parallel()
	// Three-byte runes, so a byte cut at 64 lands mid-rune.
	long := strings.Repeat("ა", 40)
	terms := textindex.Terms(long)
	if len(terms) != 1 {
		t.Fatalf("terms = %v", terms)
	}
	if !utf8.ValidString(terms[0]) {
		t.Errorf("the cut term is not valid UTF-8: %q", terms[0])
	}
	if len(terms[0]) > 64 {
		t.Errorf("the term is %d bytes, past the cap", len(terms[0]))
	}
	// And the two sides still agree on it, which is the point of the cut.
	if counted(long)[terms[0]] == 0 {
		t.Error("the indexed term and the queried term differ after truncation")
	}
}

// A repeated query word must not weigh twice: that is a query language this
// seam does not offer, and somebody would find it by accident.
func TestARepeatedQueryWordCountsOnce(t *testing.T) {
	t.Parallel()
	got := textindex.Terms("deploy deploy deploy pipeline")
	if !slices.Equal(got, []string{"deploy", "pipelin"}) {
		t.Errorf("terms = %v, want the query's words once each in order", got)
	}
}

// IDF IS NEVER NEGATIVE. The textbook form goes negative for a term more than
// half the corpus holds — in a company wiki, the company's own name — and a
// negative weight means a document scores WORSE for containing a word the
// person searched for.
func TestIDFStaysNonNegativeForACommonTerm(t *testing.T) {
	t.Parallel()
	for _, termDocs := range []int{1, 50, 99, 100} {
		if got := textindex.IDF(100, termDocs); got < 0 {
			t.Errorf("IDF(100, %d) = %v, and a negative weight punishes a match",
				termDocs, got)
		}
	}
	// Rarer is worth more, which is the whole property.
	if textindex.IDF(100, 1) <= textindex.IDF(100, 50) {
		t.Error("a rare term does not outweigh a common one")
	}
	// A posting count above the corpus size means the index is mid-rebuild
	// and two reads saw different halves. Odd ranking is acceptable there;
	// inverted ranking is not.
	if got := textindex.IDF(10, 40); got < 0 {
		t.Errorf("a mid-rebuild count inverted the weight: %v", got)
	}
	// Nothing to divide by is zero, not a NaN that poisons a whole sum.
	for _, got := range []float64{textindex.IDF(0, 0), textindex.IDF(10, 0), textindex.IDF(0, 3)} {
		if got != 0 {
			t.Errorf("a degenerate corpus scored %v", got)
		}
	}
}

// LENGTH NORMALISATION IS WHAT MAKES THE LIST USEFUL: it stops a 20 KB
// runbook that mentions a term in passing outranking the one-paragraph page
// that is actually the answer.
func TestAShortDocumentBeatsALongOneAtEqualFrequency(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 100, AvgLength: 400}
	idf := textindex.IDF(100, 10)
	short := textindex.ProseProfile.Score(idf, textindex.Posting{DocID: "s", Freq: 3, Typed: 3, Length: 60}, c)
	long := textindex.ProseProfile.Score(idf, textindex.Posting{DocID: "l", Freq: 3, Typed: 3, Length: 4000}, c)
	if short <= long {
		t.Errorf("short %v did not beat long %v at the same frequency", short, long)
	}
}

// TERM FREQUENCY SATURATES. Without it a document ranks by how verbosely it
// repeats one word rather than by how much of the query it covers.
func TestFrequencySaturates(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 100, AvgLength: 400}
	idf := textindex.IDF(100, 10)
	at := func(freq int) float64 {
		return textindex.ProseProfile.Score(idf, textindex.Posting{DocID: "d", Freq: freq, Typed: freq, Length: 400}, c)
	}
	first, second, tenth := at(1), at(2), at(10)
	if !(second > first && tenth > second) {
		t.Fatalf("score is not monotonic in frequency: %v %v %v", first, second, tenth)
	}
	// MARGINAL gain, per occurrence: the tenth must be worth strictly less
	// than the second. Comparing totals would compare eight steps against
	// one and say nothing.
	if late, early := at(10)-at(9), second-first; late >= early {
		t.Errorf("the tenth occurrence added %v and the second added %v — "+
			"without saturation a document ranks by how verbosely it repeats "+
			"one word", late, early)
	}
	// Bounded above by idf*(K1+1), which is what saturation MEANS, past the idf
	// the term's presence adds.
	if ceiling := idf * (textindex.ProseProfile.K1() + 2); at(1_000_000) > ceiling {
		t.Errorf("score exceeded its ceiling %v", ceiling)
	}
}

// COVERING MORE OF THE QUERY WINS AT EQUAL FREQUENCY, which is the ranking
// property a person notices: a page that mentions both words they typed comes
// above one that mentions only the rarer.
//
// It is deliberately stated AT EQUAL FREQUENCY. A document saturating a rare
// term does out-score one covering two, and that is BM25 working rather than
// failing: a page saying "rollback" twenty times is about rollback, where one
// saying "rollback" and "deploy" twice each is clearly about neither. The
// ceiling asserted in TestFrequencySaturates is what bounds how far that can
// go.
func TestCoveringMoreOfTheQueryWins(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 100, AvgLength: 200}
	rare, common := textindex.IDF(100, 5), textindex.IDF(100, 40)
	both := textindex.Posting{DocID: "a", Freq: 2, Typed: 2, Length: 200}
	covers := textindex.ProseProfile.Score(rare, both, c) + textindex.ProseProfile.Score(common, both, c)
	one := textindex.ProseProfile.Score(rare, textindex.Posting{DocID: "b", Freq: 2, Typed: 2, Length: 200}, c)
	if covers <= one {
		t.Errorf("covering both terms (%v) lost to matching one (%v)", covers, one)
	}
	// And the common term is worth LESS than the rare one it is added to,
	// or the weighting is not doing its job.
	if textindex.ProseProfile.Score(common, both, c) >= textindex.ProseProfile.Score(rare, both, c) {
		t.Error("a term 40% of the corpus holds weighs as much as one 5% holds")
	}

	// THIS IS WHAT K1 BUYS, and the only assertion that pins its value.
	// At the tuned 1.2, covering both terms twice still beats saying the
	// rarer one ten times — which is the case the doc names: these
	// documents repeat their subject constantly, so a K1 anywhere near the
	// top of the usual range ranks by verbosity instead of by coverage.
	// (Measured: the two are equal at about 32 occurrences with K1=1.2,
	// and coverage already loses at seven with K1=2.0.)
	verbose := textindex.ProseProfile.Score(rare, textindex.Posting{DocID: "c", Freq: 10, Typed: 10, Length: 200}, c)
	if covers <= verbose {
		t.Errorf("covering both terms (%v) lost to ten occurrences of the rarer "+
			"one (%v) — K1=%v saturates too slowly for a corpus that repeats "+
			"its subject", covers, verbose, textindex.ProseProfile.K1())
	}
}

// A WORD COUNTS HOWEVER LONG THE DOCUMENT THAT HOLDS IT, in any form: a
// reference table that holds every word of a name once outranks a page that
// repeats one of them, where length normalisation alone buries it.
//
// Mutation: a presence of 0, or one weighed by the form, and the page wins.
func TestEveryWordOnceInALongDocumentBeatsOneWordRepeated(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 1000, AvgLength: 400}
	idf := textindex.IDF(1000, 20)
	for _, p := range []textindex.Profile{textindex.ProseProfile, textindex.ChatProfile} {
		page := p.Score(idf, textindex.Posting{DocID: "page", Freq: 1000, Typed: 1000, Length: 1000}, c)
		for form, typed := range map[string]int{"as typed": 1, "in another form": 0} {
			word := p.Score(idf, textindex.Posting{DocID: "table", Freq: 1, Typed: typed, Length: 1_000_000}, c)
			if table := 4 * word; table <= page {
				t.Errorf("%s: a table holding all four words %s scores %v, a page repeating one %v",
					p, form, table, page)
			}
		}
	}
}

// A DEGENERATE CORPUS DEGRADES, never divides by zero or ranks a
// length-less document above everything.
func TestScoringSurvivesAMissingCorpus(t *testing.T) {
	t.Parallel()
	idf := textindex.IDF(10, 2)
	for _, tc := range []struct {
		name string
		p    textindex.Posting
		c    textindex.Corpus
	}{
		{"no average length", textindex.Posting{DocID: "d", Freq: 2, Typed: 2, Length: 100}, textindex.Corpus{Docs: 10}},
		{"no document length", textindex.Posting{DocID: "d", Freq: 2, Typed: 2}, textindex.Corpus{Docs: 10, AvgLength: 200}},
		{"neither", textindex.Posting{DocID: "d", Freq: 2, Typed: 2}, textindex.Corpus{}},
	} {
		got := textindex.ProseProfile.Score(idf, tc.p, tc.c)
		if math.IsNaN(got) || math.IsInf(got, 0) || got < 0 {
			t.Errorf("%s scored %v", tc.name, got)
		}
	}
	// No occurrences is no contribution, never a phantom hit.
	if got := textindex.ProseProfile.Score(idf, textindex.Posting{DocID: "d", Length: 10},
		textindex.Corpus{Docs: 10, AvgLength: 10}); got != 0 {
		t.Errorf("a zero-frequency posting scored %v", got)
	}
}

// A SNIPPET THAT DOES NOT CONTAIN THE SEARCH TERM READS AS A WRONG RESULT,
// even when the ranking is right. It centres on the match rather than showing
// the document's preamble — the match a lexical search makes, a whole term,
// never a longer word that merely holds the term's letters where the body
// holds the term whole; and where it holds no term whole, as a hit only a
// hybrid search's semantic ranker found often does, on the first word that
// holds one, never on the preamble.
//
// Mutation: centre the snippet on the first place the term occurs as a
// substring, and the window shows the longer word, not the word; or on the
// opening where no term is whole, and the window shows the preamble.
func TestASnippetCentresOnTheMatch(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("preamble words that are not the answer. ", 20) +
		"the rollback procedure is documented here. " +
		strings.Repeat("trailing filler. ", 20)

	got := textindex.Snippet(body, []string{"rollback"}, 120)
	if !strings.Contains(got, "rollback") {
		t.Fatalf("the snippet does not contain the term: %q", got)
	}
	if len(got) > 120+len("……") {
		t.Errorf("snippet is %d bytes, past its budget: %q", len(got), got)
	}
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") {
		t.Errorf("an elided snippet must say so at both ends: %q", got)
	}

	// A body that fits is returned whole, with no ellipsis claiming
	// something was cut.
	short := "the rollback procedure"
	if got := textindex.Snippet(short, []string{"rollback"}, 120); got != short {
		t.Errorf("a short body was altered: %q", got)
	}

	// No match: the opening is the honest fallback, and it still cuts.
	got = textindex.Snippet(body, []string{"nowhere"}, 60)
	if strings.HasPrefix(got, "…") {
		t.Errorf("the opening was marked as elided: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut broke a rune: %q", got)
	}

	// A cut in the middle of a multi-byte rune is the failure that reaches
	// a model as a replacement character.
	wide := strings.Repeat("é ", 200)
	if got := textindex.Snippet(wide, []string{"é"}, 61); !utf8.ValidString(got) {
		t.Errorf("the snippet is not valid UTF-8: %q", got)
	}

	// THE WHOLE TERM, where a longer word holding its letters comes first
	// and further off than the window reaches.
	inWord := "the redeployment was planned. " + strings.Repeat("trailing filler. ", 20) +
		"then the deploy failed."
	if got := textindex.Snippet(inWord, []string{"deploy"}, 60); !strings.Contains(got, "the deploy failed") {
		t.Errorf("the snippet centres on a longer word holding the term's letters: %q", got)
	}

	// A FORM OF THE TERM THAT WAS NOT TYPED, for a hit is found by any.
	inflected := strings.Repeat("preamble words that are not the answer. ", 8) +
		"Deployments are rolled back by the release train. " + strings.Repeat("trailing filler. ", 20)
	if got := textindex.Snippet(inflected, textindex.Terms("deploying"), 120); !strings.Contains(got,
		"Deployments are rolled back") || !strings.HasPrefix(got, "…") {
		t.Errorf("a body holding the term in another form reads %q, want the window around it", got)
	}

	// A WORD HOLDING A TERM, where the body holds none whole: a page only
	// the semantic ranker found, the query's words inside longer ones.
	holding := strings.Replace(inflected, "Deployments", "Redeployments", 1)
	if got := textindex.Snippet(holding, textindex.Terms("deploy rollback"), 120); !strings.Contains(got,
		"Redeployments are rolled back") || !strings.HasPrefix(got, "…") {
		t.Errorf("a body holding the terms only inside longer words reads %q, want the window around the "+
			"first word holding one", got)
	}

	// Whitespace is collapsed, so a markdown body's blank lines do not
	// spend the budget.
	if got := textindex.Snippet("a\n\n\nb   c", nil, 100); got != "a b c" {
		t.Errorf("whitespace was not collapsed: %q", got)
	}
	if got := textindex.Snippet("", []string{"x"}, 100); got != "" {
		t.Errorf("an empty body produced %q", got)
	}
}

// WHAT THE CHAT PROFILE BUYS, stated as the behaviour it exists for.
//
// The corpus is bimodal: a two-token acknowledgement beside a paragraph that
// actually answers the question. Under the prose tuning the acknowledgement
// WINS — its length normalisation is built for a corpus where a three-line
// page mentioning a term is usually about that term, and on chat that
// assumption inverts. Under the chat tuning the paragraph wins.
//
// Measured at these values, per unit of IDF: prose weighs the acknowledgement
// 2.68 and the paragraph 2.29; chat weighs them 2.19 and 2.45. That reversal
// is the whole of the change, and it is why neither value may be tidied
// toward the other.
func TestTheChatProfileRanksTheAnswerAboveTheAcknowledgement(t *testing.T) {
	t.Parallel()
	c := textindex.Corpus{Docs: 1000, AvgLength: 200}
	idf := textindex.IDF(1000, 50)
	// "ok" — the query's word is the whole message.
	ack := textindex.Posting{DocID: "ack", Freq: 1, Typed: 1, Length: 2}
	// A considered reply that uses the word three times in four hundred.
	answer := textindex.Posting{DocID: "answer", Freq: 3, Typed: 3, Length: 400}

	if p := textindex.ProseProfile; p.Score(idf, ack, c) <= p.Score(idf, answer, c) {
		t.Fatalf("the prose profile already prefers the substantive message "+
			"(%v vs %v) — then the chat profile buys nothing and one tuning "+
			"would do", p.Score(idf, ack, c), p.Score(idf, answer, c))
	}
	p := textindex.ChatProfile
	if got, want := p.Score(idf, ack, c), p.Score(idf, answer, c); got >= want {
		t.Fatalf("the chat profile scores the acknowledgement %v and the "+
			"answer %v: on a corpus of one-liners and pasted blocks that hands "+
			"every query to whoever typed the shortest reply", got, want)
	}
}

// THE TWO PROFILES DIFFER IN EXACTLY ONE PARAMETER.
//
// One arithmetic, two tunings. A second saturation value would be a second
// ranking to re-measure for a difference nobody has evidence for: a person who
// says a word twice in a message means it as much as a page that says it
// twice.
func TestTheProfilesDifferOnlyInLengthNormalisation(t *testing.T) {
	t.Parallel()
	prose, chat := textindex.ProseProfile, textindex.ChatProfile
	if prose.K1() != chat.K1() {
		t.Errorf("the profiles saturate term frequency differently (%v and %v) "+
			"— say why at the tuning or make them one value",
			prose.K1(), chat.K1())
	}
	if !(chat.B() < prose.B()) {
		t.Errorf("chat normalises length by %v and prose by %v: the weaker "+
			"penalty belongs to the bimodal corpus", chat.B(), prose.B())
	}
}

// AN UNTUNED PROFILE RANKS NOTHING, rather than silently ranking by a default.
//
// The zero value of a Profile is a caller that never chose a tuning. Scoring
// it with prose's numbers would produce a result list indistinguishable from a
// tuned one, and the corpus whose tuning was forgotten would simply be ranked
// wrong for ever.
func TestAnUntunedProfileRanksNothing(t *testing.T) {
	t.Parallel()
	var unset textindex.Profile
	if unset.Valid() {
		t.Fatalf("the zero profile %q reports itself tuned", unset)
	}
	c := textindex.Corpus{Docs: 1000, AvgLength: 200}
	got := unset.Score(textindex.IDF(1000, 50),
		textindex.Posting{DocID: "d", Freq: 5, Typed: 5, Length: 100}, c)
	if got != 0 {
		t.Fatalf("the zero profile scored %v, so a corpus whose tuning was "+
			"forgotten would rank plausibly and wrongly", got)
	}
	for _, p := range []textindex.Profile{textindex.ProseProfile, textindex.ChatProfile} {
		if !p.Valid() {
			t.Errorf("shipped profile %q has no tuning", p)
		}
	}
}
