package knowledge_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/knowledge"
)

func TestScopeNormalisesAndKeepsTheOperatorsOrder(t *testing.T) {
	got := knowledge.Scope([]string{" eng ", "ENG", "ops", "", "   ", "Docs"})
	if !slices.Equal(got, []string{"ENG", "OPS", "DOCS"}) {
		t.Fatalf("Scope = %v", got)
	}
	// Nothing and nothing-but-blanks are ONE answer, so a caller cannot
	// accidentally treat a list of empty strings as a scope.
	for _, in := range [][]string{nil, {}, {"", "  "}} {
		if got := knowledge.Scope(in); got != nil {
			t.Fatalf("Scope(%v) = %#v, want nil", in, got)
		}
	}
}

// An empty scope is not "search everything": it is "search everything THIS
// SEAT's own account can read", which is only meaningful when the seat has an
// account. A seat on the shared engine credential reads nothing.
func TestUnscopedIsNotUnbounded(t *testing.T) {
	cases := []struct {
		name             string
		scope            []string
		selfAuth         bool
		allowed, unscope bool
	}{
		{"scoped, own account", []string{"ENG"}, true, true, false},
		{"scoped, shared credential", []string{"ENG"}, false, true, false},
		{"unscoped, own account", nil, true, true, true},
		{"unscoped, shared credential", nil, false, false, false},
	}
	for _, c := range cases {
		allowed, unscoped := knowledge.Permitted(c.scope, c.selfAuth)
		if allowed != c.allowed || unscoped != c.unscope {
			t.Errorf("%s: Permitted = %v/%v, want %v/%v",
				c.name, allowed, unscoped, c.allowed, c.unscope)
		}
	}
}

// A scope narrows; it never widens. A seat on a shared credential with an
// explicit scope searches that scope — the operator named it.
func TestAScopeAdmitsASeatWithNoAccountOfItsOwn(t *testing.T) {
	if allowed, unscoped := knowledge.Permitted([]string{"ENG"}, false); !allowed || unscoped {
		t.Fatalf("Permitted = %v/%v, want a scoped search", allowed, unscoped)
	}
}

func TestSnippetCutsAtASentence(t *testing.T) {
	if got := knowledge.Snippet("  Deploy   the   thing.  ", knowledge.SnippetLimit); got != "Deploy the thing." {
		t.Fatalf("Snippet collapsed to %q", got)
	}
	if got := knowledge.Snippet("", knowledge.SnippetLimit); got != "" {
		t.Fatalf("Snippet(\"\") = %q", got)
	}

	// LENGTH ONLY. A copy of this in the Confluence parser also cut at the
	// first newline or ". ", so it decapitated a page to its opening
	// sentence whatever the budget — and at limit 0, where the caller asked
	// for no cut at all.
	multi := "First line. Second sentence follows.\nAnd a third."
	if got := knowledge.Snippet(multi, 0); got != "First line. Second sentence follows. And a third." {
		t.Fatalf("an unbounded snippet was still cut: %q", got)
	}

	long := strings.Repeat("word ", 30) + "End of it. " + strings.Repeat("more ", 40)
	got := knowledge.Snippet(long, knowledge.SnippetLimit)
	if len(got) > knowledge.SnippetLimit+len(" …") {
		t.Fatalf("Snippet is %d bytes, over the %d budget", len(got), knowledge.SnippetLimit)
	}
	// A sentence boundary is preferred, and the cut is STILL MARKED: the
	// page continues past it either way, and an unmarked cut is
	// indistinguishable from a page that really does end there.
	if !strings.HasSuffix(got, "End of it. …") {
		t.Fatalf("Snippet did not cut at the sentence, marked: %q", got)
	}

	// With no sentence boundary in budget it cuts at a word and says so,
	// because a snippet ending mid-word reads as a rendering fault.
	noStop := strings.Repeat("word ", 100)
	got = knowledge.Snippet(noStop, knowledge.SnippetLimit)
	if len(got) > knowledge.SnippetLimit+3 {
		t.Fatalf("Snippet is %d bytes", len(got))
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("a mid-text cut did not mark itself: %q", got)
	}
	if strings.HasSuffix(strings.TrimSuffix(got, "…"), " ") {
		t.Fatalf("the ellipsis follows a space: %q", got)
	}

	// NEVER THROUGH A RUNE, including the no-space fallback a URL or a CJK
	// run reaches. Invalid UTF-8 reaches a model as a replacement
	// character, which only shows up once a page stops being ASCII.
	cjk := strings.Repeat("日本語", 200)
	if got := knowledge.Snippet(cjk, knowledge.SnippetLimit); !utf8.ValidString(got) {
		t.Fatalf("a snippet cut through a rune: %q", got)
	}
	if got := knowledge.Snippet(cjk, knowledge.SnippetLimit); !strings.HasSuffix(got, "…") {
		t.Fatalf("a no-space cut did not mark itself: %q", got)
	}
}

func TestQueryDefaults(t *testing.T) {
	if got := (knowledge.Query{}).Hits(); got != knowledge.DefaultLimit {
		t.Fatalf("Hits = %d, want the default %d", got, knowledge.DefaultLimit)
	}
	for _, n := range []int{0, -1} {
		if got := (knowledge.Query{Limit: n}).Hits(); got != knowledge.DefaultLimit {
			t.Fatalf("Hits(%d) = %d", n, got)
		}
	}
	if got := (knowledge.Query{Limit: 3}).Hits(); got != 3 {
		t.Fatalf("Hits = %d", got)
	}
}
