package queries

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// lineFormat is a format of one entry per line, keyed by the line's first
// word: an index, as a later build's runner keeps one.
type lineFormat struct{}

func (lineFormat) Name() string { return "lines" }

func (lineFormat) Split(content string) ([]executorkeep.Entry, error) {
	var out []executorkeep.Entry
	for line := range strings.SplitSeq(content, "\n") {
		if line != "" {
			key, _, _ := strings.Cut(line, " ")
			out = append(out, executorkeep.Entry{Key: key, Text: line + "\n"})
		}
	}
	return out, nil
}

func (lineFormat) Join(entries []executorkeep.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Text)
	}
	return b.String()
}

func (lineFormat) Refers(string, executorkeep.Entry) (string, bool) { return "", false }

// failingFormat cannot split anything, and says why quoting the file.
type failingFormat struct{ lineFormat }

func (failingFormat) Name() string { return "failing" }

func (failingFormat) Split(content string) ([]executorkeep.Entry, error) {
	return nil, errors.New("no header in " + strings.SplitN(content, "\n", 2)[0])
}

// emptyFormat finds no entry in anything.
type emptyFormat struct{ lineFormat }

func (emptyFormat) Name() string { return "empty" }

func (emptyFormat) Split(string) ([]executorkeep.Entry, error) { return nil, nil }

// testFormats are the formats these cases split by, handed to the split
// directly: the build's registry holds whole_file alone, and no production
// hook adds a test format to it.
func testFormats() executorkeep.Formats {
	formats := executorkeep.BuiltinFormats()
	for _, f := range []executorkeep.Format{lineFormat{}, failingFormat{}, emptyFormat{}} {
		formats[f.Name()] = f
	}
	return formats
}

// A FORMAT THAT SPLITS A FILE SHOWS IT BY ENTRY, each carrying the turn its
// row names for that key; a key the row does not name carries none.
//
// Mutation: show a split file whole, or pair a part with another key's turn,
// and the check goes red.
func TestAFileItsFormatSplitsIsShownByEntry(t *testing.T) {
	t.Parallel()
	parts, whole := splitHarnessFile(testFormats(), "lines", "alpha one\nbeta two\n")
	if whole != "" || len(parts) != 2 {
		t.Fatalf("a file of a splitting format reads %v (whole: %q), want its two entries", parts, whole)
	}
	shown, cut := harnessParts(parts, []executordomain.HarnessEntry{{Key: "beta", Turn: "turn-b"}}, 1<<10)
	if cut || shown[0].Key != "alpha" || shown[0].Turn != "" || shown[1].Key != "beta" ||
		shown[1].Turn != "turn-b" || shown[1].Text != "beta two\n" {
		t.Errorf("the entries read %+v, want alpha with no turn and beta by turn-b", shown)
	}
}

// A FILE WHOSE FORMAT FINDS NO ENTRY IN IT IS SHOWN WHOLE, saying so: a
// format answering no entry for text would show the text as nothing. An
// empty file of such a format is simply empty.
//
// Mutation: show the file as no parts, or say nothing of why, and the check
// goes red.
func TestAFileWithNoFormatEntriesIsShownWhole(t *testing.T) {
	t.Parallel()
	parts, whole := splitHarnessFile(testFormats(), "empty", "some text")
	if len(parts) != 1 || parts[0].Text != "some text" || parts[0].Key != "" || !strings.Contains(whole, "empty") {
		t.Errorf("a file its format finds no entry in reads %v (whole: %q), want it whole, saying so",
			parts, whole)
	}
	if parts, whole := splitHarnessFile(testFormats(), "empty", ""); len(parts) != 0 || whole != "" {
		t.Errorf("an empty file reads %v (whole: %q), want nothing to show and nothing to say", parts, whole)
	}
}

// A FILE ITS FORMAT CANNOT SPLIT IS SHOWN WHOLE WITH THE REASON: the
// format's own error, naming the format.
//
// Mutation: refuse the read, show nothing, or drop the error, and the check
// goes red.
func TestAFileItsFormatCannotSplitIsShownWholeWithTheReason(t *testing.T) {
	t.Parallel()
	content := "line one\nline two\n"
	parts, whole := splitHarnessFile(testFormats(), "failing", content)
	if len(parts) != 1 || parts[0].Text != content || !strings.Contains(whole, `"failing"`) ||
		!strings.Contains(whole, "no header in line one") {
		t.Errorf("a file its format cannot split reads %v (whole: %q), want it whole with the format's error",
			parts, whole)
	}
}

// THE VIEW'S BOUND IS HELD ACROSS PARTS, ON A RUNE BOUNDARY: parts within it
// are whole, the part crossing it is cut to what fits without splitting a
// rune, none follow it, and the answer says it was cut; parts ending exactly
// at it are whole and not cut.
//
// Mutation: cut at `>=`, cut mid-rune, keep parts after the cut, or leave the
// mark off, and a check goes red.
func TestTheViewsBoundIsHeldAcrossPartsOnARuneBoundary(t *testing.T) {
	t.Parallel()
	parts := []executorkeep.Entry{{Key: "a", Text: "abcd"}, {Key: "b", Text: "é€ü"}, {Key: "c", Text: "z"}}
	for _, c := range []struct {
		bound int
		texts []string
		cut   bool
	}{
		{bound: 12, texts: []string{"abcd", "é€ü", "z"}},
		{bound: 11, texts: []string{"abcd", "é€ü"}, cut: true},
		// MID-RUNE: past "abcd", é takes two bytes, € three and ü two.
		{bound: 10, texts: []string{"abcd", "é€"}, cut: true},
		{bound: 9, texts: []string{"abcd", "é€"}, cut: true},
		{bound: 8, texts: []string{"abcd", "é"}, cut: true},
		{bound: 7, texts: []string{"abcd", "é"}, cut: true},
		{bound: 5, texts: []string{"abcd"}, cut: true},
		{bound: 4, texts: []string{"abcd"}, cut: true},
	} {
		shown, cut := harnessParts(parts, nil, c.bound)
		var texts []string
		for _, p := range shown {
			if !utf8.ValidString(p.Text) {
				t.Errorf("bound %d: part %s is cut mid-rune: %q", c.bound, p.Key, p.Text)
			}
			texts = append(texts, p.Text)
		}
		if cut != c.cut || strings.Join(texts, "|") != strings.Join(c.texts, "|") {
			t.Errorf("bound %d shows %q (cut %v), want %q (cut %v)", c.bound, texts, cut, c.texts, c.cut)
		}
	}
}
