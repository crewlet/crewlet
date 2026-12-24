package textindex_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/textindex"
)

// snippet is what a hit of query shows of body.
func snippet(body, query string, limit int) string {
	return textindex.Show("", body, textindex.QueryTerms(query), limit).Snippet
}

// matched is what a hit of query marks in a document.
func matched(title, body, query string) []string {
	return textindex.Show(title, body, textindex.QueryTerms(query), 200).Matched
}

// A SNIPPET THAT DOES NOT CONTAIN THE SEARCH TERM READS AS A WRONG RESULT,
// even when the ranking is right. It centres on the match rather than showing
// the document's preamble: the match a search makes, a whole term, never a longer
// word that merely holds the term's letters. A body that holds none, a page found
// by its title, keeps its opening.
//
// Mutation: centre the snippet on the first place the term occurs as a
// substring, and the window shows the longer word, not the word.
func TestASnippetCentresOnTheMatch(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("preamble words that are not the answer. ", 20) +
		"the rollback procedure is documented here. " +
		strings.Repeat("trailing filler. ", 20)

	got := snippet(body, "rollback", 120)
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
	if got := snippet(short, "rollback", 120); got != short {
		t.Errorf("a short body was altered: %q", got)
	}

	// No match: the opening is the honest fallback, and it still cuts.
	got = snippet(body, "nowhere", 60)
	if got != "preamble words that are not the answer. preamble words that…" {
		t.Errorf("a body that holds no term reads %q, want its opening, cut between two words", got)
	}

	// A MATCH NEAR THE END SHOWS WHAT LEADS UP TO IT, as much as the budget
	// holds, and claims nothing was cut after it.
	ends := strings.Repeat("preamble. ", 30) + "Then the rollback."
	if got := snippet(ends, "rollback", 60); !strings.HasPrefix(got, "…preamble. preamble.") ||
		!strings.HasSuffix(got, "Then the rollback.") {
		t.Errorf("a match at the end of a body reads %q, want the budget's worth of what leads up to it", got)
	}

	// THE WHOLE TERM, where a longer word holding its letters comes first
	// and further off than the window reaches.
	inWord := "the redeployment was planned. " + strings.Repeat("trailing filler. ", 20) +
		"then the deploy failed."
	if got := snippet(inWord, "deploy", 60); !strings.Contains(got, "the deploy failed") {
		t.Errorf("the snippet centres on a longer word holding the term's letters: %q", got)
	}

	// A FORM OF THE TERM THAT WAS NOT TYPED, for a hit is found by any.
	inflected := strings.Repeat("preamble words that are not the answer. ", 8) +
		"Deployments are rolled back by the release train. " + strings.Repeat("trailing filler. ", 20)
	if got := snippet(inflected, "deploying", 120); !strings.Contains(got, "Deployments are rolled back") ||
		!strings.HasPrefix(got, "…") {
		t.Errorf("a body holding the term in another form reads %q, want the window around it", got)
	}

	// A BODY THAT HOLDS NO TERM WHOLE KEEPS ITS OPENING: its hit was found by
	// its title, and a longer word holding the letters is not why.
	holding := strings.Replace(inflected, "Deployments", "Redeployments", 1)
	if got := snippet(holding, "deploy rollback", 120); !strings.HasPrefix(got, "preamble") {
		t.Errorf("a body holding the terms only inside longer words reads %q, want its opening", got)
	}

	// Whitespace is collapsed, so a markdown body's blank lines do not
	// spend the budget.
	if got := snippet("a\n\n\nb   c", "", 100); got != "a b c" {
		t.Errorf("whitespace was not collapsed: %q", got)
	}
	if got := snippet("", "x", 100); got != "" {
		t.Errorf("an empty body produced %q", got)
	}
}

// THE WINDOW THAT SHOWS THE MOST OF THE QUERY, not the first word of it: a page
// opens with the words everybody writes, and the sentence that answers holds the
// rest. A name typed whole is a term like any other.
//
// Mutation: centre on the first term the body holds, or count each term as much
// however often the body holds it, and a case shows the opening.
func TestASnippetShowsTheMostOfTheQuery(t *testing.T) {
	t.Parallel()
	filler := strings.Repeat("Some more of the page goes here. ", 20)
	for _, c := range []struct{ name, body, query, want string }{
		{"two terms that stand together", "Deploys are listed by day. " + filler +
			"Undo a deploy with the rollback button. " + filler, "deploy rollback", "deploy with the rollback"},
		{"the term written once beside the ones on every line", "How do I see the page? How do I leave the page? " +
			filler + "Ask the quartermaster. " + filler, "how do i ask the quartermaster", "the quartermaster"},
		{"a name written whole", "The queue has a depth, and Crewlet counts the depth of the queue. " + filler +
			"Read crewlet.queue.depth first. " + filler, "crewlet.queue.depth", "Read crewlet.queue.depth first"},
		{"both whole, not one the window would cut", "rollback " + strings.Repeat("go on ", 17) + "then deploy. " + filler +
			"Undo a deploy with the rollback button. " + filler, "deploy rollback", "deploy with the rollback"},
		{"the first of two that show as much", "First, the rollback of a release. " + filler +
			"Then the rollback of a schema. " + filler, "rollback", "First, the rollback"},
	} {
		if got := snippet(c.body, c.query, 120); !strings.Contains(got, c.want) {
			t.Errorf("%s: a search for %q shows %q, want %q in it", c.name, c.query, got, c.want)
		}
	}
}

// A CUT NEVER TAKES THE MATCH OR SPLITS A LETTER, in a script that writes no
// space between two words among them: there every letter is a place to cut at,
// and a space may be a paragraph away.
//
// Mutation: cut each end at the nearest space, wherever that is, and the match
// goes with what was cut.
func TestASnippetOfTextWithoutSpacesKeepsItsMatch(t *testing.T) {
	t.Parallel()
	zh := strings.Repeat("升级前请先备份所有数据，并通知每一位用户。", 12)
	th := strings.Repeat("กรุณาสำรองข้อมูลทั้งหมดก่อนการอัปเกรดและแจ้งผู้ใช้ทุกคนให้ทราบ", 6)
	for _, c := range []struct {
		name, body, query, want string
		unbroken                bool // a run no cut can part stands beside the match
	}{
		{name: "Chinese", body: zh + "然后重启集群管理器，再检查日志。" + zh, query: "重启集群", want: "重启集群"},
		{name: "Chinese, a space after the match", body: zh + "然后重启集群 " + zh, query: "重启集群", want: "重启集群"},
		{name: "Thai", body: th + "จากนั้นรีสตาร์ทคลัสเตอร์แล้วตรวจสอบบันทึก" + th, query: "คลัสเตอร์", want: "คลัสเตอร์"},
		{name: "a word inside Chinese", body: zh + "用Kubernetes部署" + zh, query: "kubernetes", want: "用Kubernetes部署"},
		{name: "a word between two long ones", unbroken: true, query: "deploy", want: "deploy",
			body: strings.Repeat("a", 300) + " deploy " + strings.Repeat("b", 300)},
		{name: "the end of an address", unbroken: true, query: "deep", want: "deep/page",
			body: "https://docs.example.com/" + strings.Repeat("very/", 60) + "deep/page and more " +
				strings.Repeat("filler ", 40)},
		{name: "the start of an address", unbroken: true, query: "deep", want: "/deep/",
			body: "Read the page at https://docs.example.com/deep/" + strings.Repeat("very/", 60)},
	} {
		for limit := 60; limit <= 200; limit++ {
			got := snippet(c.body, c.query, limit)
			inner := strings.Trim(got, "…")
			first, _ := utf8.DecodeRuneInString(inner)
			if !strings.Contains(got, c.want) || !utf8.ValidString(got) || unicode.IsMark(first) ||
				len(inner) > limit {
				t.Errorf("%s: %d bytes for %q read %q, want %q whole, within them, and no letter in two", c.name,
					limit, c.query, got, c.want)
				break
			}
			// THE BUDGET IS SPENT: a cut end gives up a word at most.
			if !c.unbroken && len(inner) < limit/2 {
				t.Errorf("%s: %d bytes for %q read %q, %d of them", c.name, limit, c.query, got, len(inner))
				break
			}
		}
	}
}

// A HIT SAYS WHAT IT MATCHED AS ITS DOCUMENT WRITES IT, so a reader marks those
// words and no other: the forms of a word nobody typed, and never the start of a
// longer word that only looks like it.
//
// Mutations: answer the terms, or the forms typed, and the first case goes red;
// tell two words apart by their lower case, and the Turkish one does.
func TestAHitSaysWhatItMatchedAsItIsWritten(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, title, body, query string
		want                     []string
	}{
		{"the forms written, the title's first", "Deploying", "We deployed. Deploys run daily; a redeploy is no deploy.",
			"deploy", []string{"Deploying", "deployed", "Deploys", "deploy"}},
		{"once whatever the case", "", "Go, GO and go.", "go", []string{"Go"}},
		{"in each case a screen tells apart", "İş planı", "Bu iş bitti. İŞ, iş.", "iş", []string{"İş", "iş"}},
		{"an accent as it is written", "", "Café, cafe\u0301 and cafe.", "cafe", []string{"Café", "cafe\u0301", "cafe"}},
		{"a name, and its words where they stand alone", "", "crewlet.queue.depth is the depth of a queue.",
			"crewlet.queue.depth", []string{"crewlet.queue.depth", "depth", "queue"}},
		{"a name in an address", "", "See https://docs.example.com/guides.", "docs.example.com/guides",
			[]string{"docs.example.com/guides"}},
		{"a phrase without spaces", "", "升级前请先重启集群，再检查集群。", "重启集群", []string{"重启集群", "集群"}},
		{"a word beside one", "", "用Kubernetes部署", "kubernetes 部署", []string{"Kubernetes", "部署"}},
		{"a word longer than a term", "", "x" + strings.Repeat("y", 80) + " z", "x" + strings.Repeat("y", 80),
			[]string{"x" + strings.Repeat("y", 80)}},
		{"nothing", "Deploying", "We deployed.", "rollback", nil},
		{"no query", "Deploying", "We deployed.", "", nil},
	} {
		if got := matched(c.title, c.body, c.query); !slices.Equal(got, c.want) {
			t.Errorf("%s: a search for %q matched %q, want %q", c.name, c.query, got, c.want)
		}
	}
}

// WHAT A HIT CARRIES IS BOUNDED, whatever its document writes: one text repeats
// a character for a page, and another writes a word in every case there is.
func TestWhatAHitMatchedIsBounded(t *testing.T) {
	t.Parallel()
	for name, got := range map[string][]string{
		"a character written a thousand times": matched("", strings.Repeat("哈", 1000), "哈哈"),
		"a word beside a blob":                 matched("", strings.Repeat("a", 5000)+" beside", strings.Repeat("a", 400)+" beside"),
	} {
		if len(got) == 0 {
			t.Errorf("%s: matched nothing, want what fits", name)
		}
		for _, m := range got {
			if len(m) > 256 {
				t.Errorf("%s: a match of %d bytes, past 256", name, len(m))
			}
		}
	}
	var many, query strings.Builder
	for i := range 90 {
		fmt.Fprintf(&many, "word%dx ", i)
		fmt.Fprintf(&query, "word%dx ", i)
	}
	if got := matched("Word80x", many.String(), query.String()); len(got) != 64 || got[0] != "Word80x" ||
		got[1] != "word0x" {
		t.Errorf("90 words matched come back as %d, from %q, want 64 of them and the title's first", len(got),
			got[:min(2, len(got))])
	}
}

// A SNIPPET IS CENTRED ON THE WORD ITS CALLER FINDS. SnippetFrom hands its
// caller the body as the snippet is cut from it, its whitespace folded, and
// centres on the offset the caller answers, as Show centres on its own; where
// the caller finds nothing, or answers past the body's end, the snippet is the
// body's opening.
//
// Mutation: hand the caller the body before its whitespace is folded, or centre
// on an offset past the body's end, and a check goes red.
func TestASnippetIsCentredOnTheWordItsCallerFinds(t *testing.T) {
	t.Parallel()
	body := "token [REDACTED:github-token]" + strings.Repeat(" \n   filler", 40) + " and the token was rotated"
	folded := strings.Join(strings.Fields(body), " ")
	own := strings.LastIndex(folded, "token was")
	got := textindex.SnippetFrom(body, 120, func(text string) int {
		if text != folded {
			t.Errorf("the caller is handed %q, want the body folded as the snippet is cut from it", text)
		}
		return own
	})
	if !strings.Contains(got, "the token was rotated") || !strings.HasPrefix(got, "…") {
		t.Errorf("the snippet centred on the caller's word reads %q, want the window around it", got)
	}
	opening := textindex.SnippetFrom(body, 120, func(string) int { return -1 })
	if !strings.HasPrefix(opening, "token [REDACTED:github-token]") {
		t.Errorf("the snippet the caller finds nothing for reads %q, want the body's opening", opening)
	}
	if past := textindex.SnippetFrom(body, 120, func(text string) int { return len(text) + 100 }); past != opening {
		t.Errorf("the snippet a caller answers past the body's end for reads %q, want the body's opening", past)
	}
	if whole, want := snippet(body, "rotated", 120), textindex.SnippetFrom(body, 120,
		func(text string) int { return strings.Index(text, "rotated") }); whole != want {
		t.Errorf("Show reads %q, and SnippetFrom centred on the same word %q", whole, want)
	}
}
