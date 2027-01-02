package wordstest

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

var page = []Word{{"company", []string{"platform"}}, {"seat", []string{"agent", "person"}}, {"box", []string{"sandbox"}}}

// A NAME WITH AN OLD WORD IS REFUSED WITH THE RIGHT ONE, AND A LIST ONLY
// SHRINKS. Mutation: drop any of the three reports of [judge], or excuse a name
// by its text alone.
func TestOnlyAnExceptionKeepsAnOldWord(t *testing.T) {
	t.Parallel()
	seat := Name{Kind: Key, At: "company.Email", Text: "seat_budget", In: "schema/company.schema.json (company.Email)"}
	elsewhere := seat
	elsewhere.At, elsewhere.In = "company.Role", "schema/company.schema.json (company.Role)"
	for name, tc := range map[string]struct {
		names  []Name
		except []string
		want   []string
	}{
		"an old word": {[]Name{seat}, nil, []string{
			"`seat_budget` in schema/company.schema.json (company.Email): say agent or person, not seat (docs/reference/words.md)"}},
		"an exception": {[]Name{seat, seat}, []string{"key company.Email seat_budget"}, nil},
		"the same name in another block": {[]Name{seat, elsewhere}, []string{"key company.Email seat_budget"}, []string{
			"`seat_budget` in schema/company.schema.json (company.Role): say agent or person, not seat (docs/reference/words.md)"}},
		"an exception that is gone": {nil, []string{"key company.Email seat_budget"}, []string{
			`internal/words/wordstest/names.txt still lists "key company.Email seat_budget", which is gone or uses no older word: take its line out`}},
		"another kind's exception": {nil, []string{"flag crewlet.runSeats seat"}, nil},
	} {
		if got := judge(page, tc.names, tc.except, []Kind{Key}); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

// WHAT IS RIGHT AS IT IS PASSES, A NEW ONE TOO, and its entry goes with the last
// of them. Mutation: leave the kept names out of [judge].
func TestAKeptNamePasses(t *testing.T) {
	t.Parallel()
	inside := Name{Kind: Route, At: "GET", Text: "/box/gitlet/{repo}", In: "the API's routes"}
	if got := judge(page, []Name{inside}, nil, []Kind{Route}); got != nil {
		t.Errorf("a sandbox's own route is refused: %q", got)
	}
	if got := judge(page, nil, nil, []Kind{Route}); len(got) != len(kept) {
		t.Errorf("with no such route left, %d entries of kept are reported, want %d: %q", len(got), len(kept), got)
	}
}

// A WORD COUNTS WHERE IT IS A WHOLE PART OF A NAME, in any case and number.
func TestAWordIsAWholePartOfAName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"seat": "seat", "seat_budget": "seat", "max-seats": "seat", "maxSeats": "seat", "seat2": "seat", "/seats/{id}": "seat",
		"companies": "company", "every_box": "box", "boxes": "box", "company_seat": "company seat",
		"inbox": "", "sandbox": "", "community": "", "seated": "", "inboxes": "", "/operator/mcp": "",
	} {
		var got []string
		for _, w := range oldIn(page, name) {
			got = append(got, w.Old)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q holds %q, want %q", name, got, want)
		}
	}
}

// THE PAGE'S TABLE IS READ WHOLE, or said to be unreadable. Mutation: take a row
// whose held word it doesn't tell a reader to leave.
func TestThePagesTableIsTheListOfWords(t *testing.T) {
	t.Parallel()
	const head = "# Words\n\n" + heldHeader + "\n|---|---|---|---|\n"
	got, err := heldOf(head + "| agent | x | seat, role | seat |\n| person | y | seat | seat |\n| node | z | | |\n\n| other | | a | a |\n")
	if err != nil || len(got) != 1 || got[0].Old != "seat" || got[0].say() != "agent or person" {
		t.Errorf("read %+v, %v; want seat, for which one says agent or person", got, err)
	}
	for name, page := range map[string]string{
		"no table":                  "# Words\n",
		"nothing held":              head + "| node | z | | |\n",
		"a held word it allows":     head + "| agent | x | role | seat |\n",
		"a row with a cell missing": head + "| agent | x | seat |\n",
	} {
		if got, err := heldOf(page); err == nil {
			t.Errorf("%s: read %+v, want a refusal", name, got)
		}
	}
	if len(Held(t)) < 4 {
		t.Errorf("%s holds %d words, want the four it began with at least", Page, len(Held(t)))
	}
}

// THE EXCEPTIONS ARE SORTED, EACH OF A KIND SOMEBODY READS, and each is there for
// a word the page holds: a line that excuses nothing hides what it was for.
func TestTheExceptionsAreInOrder(t *testing.T) {
	t.Parallel()
	held, lines := Held(t), exceptions(t)
	for _, wrong := range sourcetree.Misplaced(lines) {
		t.Errorf("%s: %s", namesFile, wrong)
	}
	for _, line := range lines {
		part := strings.SplitN(line, " ", 3)
		if len(part) != 3 || !slices.Contains(kinds, Kind(part[0])) {
			t.Errorf("%s: %q is not a kind, a place and a name", namesFile, line)
			continue
		}
		if len(oldIn(held, part[2])) == 0 {
			t.Errorf("%s: %q uses no older word: take its line out", namesFile, line)
		}
	}
}

// AN ARGUMENT WITHIN AN ARGUMENT IS ONE TOO, and a property named "properties" is
// a name.
func TestEveryArgumentOfASchemaIsRead(t *testing.T) {
	t.Parallel()
	text := map[string]any{"type": "string"}
	got := Arguments(map[string]any{"type": "object", "properties": map[string]any{
		"items":      map[string]any{"type": "array", "items": map[string]any{"properties": map[string]any{"seat": text}}},
		"properties": text,
		"either":     map[string]any{"anyOf": []any{map[string]any{"properties": map[string]any{"unit": text}}}},
	}})
	if want := []string{"either", "items", "properties", "seat", "unit"}; !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
}
