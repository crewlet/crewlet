package knowledge_test

import (
	"slices"
	"testing"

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
