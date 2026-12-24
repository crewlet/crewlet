package textindex_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/textindex"
)

// namesOf is each name a ranked search indexes text under: its terms that are
// the term of no word.
func namesOf(text string) []string {
	words := textindex.Terms(text)
	names := []string{}
	entries, _ := textindex.Analyze(text)
	for _, e := range entries {
		if !slices.Contains(words, e.Term) {
			names = append(names, e.Term)
		}
	}
	return names
}

// A NAME IS WORDS JOINED BY ONE CHARACTER EACH, kept as it is written: folded as its words are, whatever its
// words' length, and no part of what stands around it. What is written with more between two words, or in a
// script without spaces, joins nothing.
//
// Mutations, each red: join across two joiners; keep a joiner nothing follows; leave out a joiner of the five or
// add another; go on with a name into a script without spaces; stem a name; fold no accent.
func TestANameIsWordsEachJoinedByOneCharacter(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"the metric `crewlet.tracker.coverage` says": {"crewlet.tracker.coverage"},
		"see internal/search/fanout.go.":             {"internal/search/fanout.go"},
		"/etc/crewlet/ is no name, PAY-123 is":       {"etc/crewlet", "pay-123"},
		"https://docs.example.com/guides?q=1":        {"docs.example.com/guides"},
		"localhost:8080, ghcr.io/crewlet/crewlet:v2": {"ghcr.io/crewlet/crewlet:v2", "localhost:8080"},
		"MAX_POSTING_SCAN=5000":                      {"max_posting_scan"},
		"on 2026-12-24 we ran 1.27.0, e.g. twice":    {"1.27.0", "2026-12-24", "e.g"},
		"a well-known deploys-page":                  {"deploys-page", "well-known"},
		"Café-Bar and cafe\u0301-bar":                {"cafe-bar"},
		"हिन्दी-में":                                 {"हिन्दी-में"},

		"wait...what, a -- b, mcp__github, std::string": {},
		"ada@example, crewlet#3350, a+b, C:\\new":       {},
		"a line\nand/\nanother":                         {},
		"请看config.yaml文件，集群-管理":                         {"config.yaml"},
	} {
		if got := namesOf(text); !slices.Equal(got, want) {
			t.Errorf("%q writes the names %q, want %q", text, got, want)
		}
	}
}

// A NAME IS KEPT WHOLE OR NOT AT ALL: one past the longest term is no term, where a word is cut there, since a name cut
// is found by every other that begins as it does. What follows its last word is not of its length.
//
// Mutation: cut a long name, or count the joiner after it, and this goes red.
func TestANameIsKeptWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	longest := "ab/" + strings.Repeat("c", textindex.MaxTermLength-3)
	for _, tc := range []struct {
		text string
		want []string
	}{
		{longest, []string{longest}},
		{longest + ".", []string{longest}},
		{longest + "d", []string{}},
		{longest + "d.", []string{}},
		{longest + "/d", []string{}},
		{longest + "/d. e/f", []string{"e/f"}},
		{"ab/" + strings.Repeat("ж", 31), []string{}},
	} {
		if got := namesOf(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("%q writes the names %q, want %q", tc.text, got, tc.want)
		}
	}
}

// A NAME STANDS BESIDE ITS WORDS AND TAKES NOTHING FROM THEM: the words of a text are the terms they were, as often, and
// its length is its words alone, so a page of names is no longer than one of as many words. A text of nothing but a
// name of single letters is that name.
//
// Mutation: count a name in the length, or keep it in place of its words, and this goes red.
func TestANameStandsBesideItsWords(t *testing.T) {
	t.Parallel()
	joined, length := textindex.Analyze("deploy-pipeline and deploy/pipeline")
	apart, same := textindex.Analyze("deploy pipeline and deploy pipeline")
	words := slices.DeleteFunc(slices.Clone(joined), func(e textindex.Entry) bool {
		return strings.ContainsAny(e.Term, "-/")
	})
	if !slices.Equal(words, apart) || length != same {
		t.Errorf("joined, the words are %+v of a length of %d, want %+v and %d", words, length, apart, same)
	}
	if len(joined) != len(apart)+2 {
		t.Errorf("Analyze = %+v, want its two names beside its words", joined)
	}
	if entries, length := textindex.Analyze("1.2"); len(entries) != 1 || entries[0].Term != "1.2" || length != 0 {
		t.Errorf("Analyze of a name of single letters = %+v and %d, want the name, and no word", entries, length)
	}
}

// A SEARCH THAT WANTS EVERY WORD ASKS FOR NO NAME, so a text that writes the words of one apart still holds every one
// of them; a ranked search asks for the name too, after its words, once however often it is typed.
//
// Mutation: give Terms the names, and the text apart is no match.
func TestOnlyARankedSearchAsksForANameWhole(t *testing.T) {
	t.Parallel()
	const query = "Deploy-Pipeline deploy-pipeline"
	if got, want := textindex.Terms(query), []string{"deploy", "pipelin"}; !slices.Equal(got, want) {
		t.Errorf("Terms(%q) = %q, want its words' %q", query, got, want)
	}
	if _, all := textindex.Plain.Find("the deploy of the pipeline", textindex.Terms(query)); !all {
		t.Errorf("a text that writes the words of %q apart does not hold every one", query)
	}
	asked := textindex.QueryTerms(query)
	if len(asked) != 3 || asked[2].Term != "deploy-pipeline" || !slices.Equal(asked[2].Forms, []string{"deploy-pipeline"}) {
		t.Errorf("QueryTerms(%q) = %+v, want its two words and the name, once", query, asked)
	}
	if asked[2].Typed(4, "") != 4 {
		t.Errorf("a name's 4 occurrences count as %d typed", asked[2].Typed(4, ""))
	}
}
