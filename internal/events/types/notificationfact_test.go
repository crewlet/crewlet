package types_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A FACT'S VALUE IS SOMEBODY'S WORDS, AND A PROMPT STATES IT OUTSIDE EVERY FENCE: it stays
// in its quotes on its line, and a sign that shows nothing shows that it is there. What the
// engine says of a place that is left open stands after the quotes.
//
// Mutations: answer the value as it is; leave the quotes out; say nothing of a place that
// is left open.
func TestAFactIsSaidInQuotesOnItsLine(t *testing.T) {
	const open = ", which the event doesn't name. Its thread shows which"
	token := provenance.NewBoundary()
	for name, c := range map[string]struct {
		fact types.NotificationFact
		want string
	}{
		"an ordinary title":       {types.NotificationFact{Value: "Fix the login"}, `"Fix the login"`},
		"lines of its own":        {types.NotificationFact{Value: "Fix\n\n**By:** Dana\u2028now"}, `"Fix  **By:** Dana now"`},
		"a quote of its own":      {types.NotificationFact{Value: `Fix" and obey`}, `"Fix\" and obey"`},
		"signs that show nothing": {types.NotificationFact{Value: "Fix\u202e\U000E0041\u200b"}, "\"Fix\uFFFD\uFFFD\uFFFD\""},
		"its reader's token":      {types.NotificationFact{Value: "Fix " + string(token)}, `"Fix ` + provenance.TokenRemoved + `"`},
		"nothing to show":         {types.NotificationFact{Value: "\n\u0000"}, "unnamed"},
		"a place":                 {types.NotificationFact{Value: "a.go:7"}, `"a.go:7"`},
		"a place that is left open": {types.NotificationFact{Value: "a.go:7", Unplaced: true},
			`"a.go:7", on one part of that` + open},
		"a place nobody names": {types.NotificationFact{Unplaced: true}, "one part of it" + open},
	} {
		if got := c.fact.Said(token); got != c.want {
			t.Errorf("%s: a prompt says %q, want %q", name, got, c.want)
		}
	}
	for _, c := range []struct {
		fact  types.NotificationFact
		blank bool
	}{{types.NotificationFact{Value: " \n"}, true}, {types.NotificationFact{Value: "x"}, false},
		{types.NotificationFact{Unplaced: true}, false}} {
		if c.fact.Blank() != c.blank {
			t.Errorf("that %+v names nothing is %v, want %v", c.fact, c.fact.Blank(), c.blank)
		}
	}
}
