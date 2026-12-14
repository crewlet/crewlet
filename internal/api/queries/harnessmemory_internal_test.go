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
	shown, _, cut, err := harnessParts(parts, []executordomain.HarnessEntry{{Key: "beta", Turn: "turn-b"}}, 1<<10)
	if err != nil || cut || shown[0].Key != "alpha" || shown[0].Turn != "" || shown[1].Key != "beta" ||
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

// THE VIEW'S BOUND IS HELD ACROSS PARTS AS THEY ARE SENT, ON A RUNE
// BOUNDARY, at every bound from nothing to the whole: what is sent of the
// parts, their JSON and a comma each (escapes, keys, turns and reads
// included), is within it; every part but the last sent is whole and the last
// is a prefix on a rune boundary; the rest are counted; nothing more fits
// (the next rune, of the last part or the next one, would cross it); and cut
// says whether any text was left out.
//
// Mutation: measure a part by its text alone, cut at `>=`, cut mid-rune, keep
// parts after the cut, miscount them, or leave the mark off, and a check goes
// red.
func TestTheViewsBoundIsHeldAcrossPartsOnARuneBoundary(t *testing.T) {
	t.Parallel()
	parts := []executorkeep.Entry{{Key: "a", Text: "ab<d"}, {Key: "b", Text: "é€ü"}, {Key: "c", Text: `"z`}}
	read := &executorkeep.TurnProvenance{Turn: "turn-b", Authors: []executorkeep.EntryAuthor{{Seat: "bo"}}}
	entries := []executordomain.HarnessEntry{{Key: "b", Turn: "turn-b", Provenance: read}}
	cost := func(key, text string) int {
		t.Helper()
		part := HarnessFilePart{Key: key, Text: text}
		if key == "b" {
			part.Turn, part.Read = "turn-b", turnRead(read)
		}
		n, err := partBytes(part)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	whole := 0
	for _, p := range parts {
		whole += cost(p.Key, p.Text)
	}
	for bound := 0; bound <= whole+1; bound++ {
		shown, omitted, cut, err := harnessParts(parts, entries, bound)
		if err != nil {
			t.Fatal(err)
		}
		spent := 0
		for i, p := range shown {
			spent += cost(p.Key, p.Text)
			if p.Key != parts[i].Key || !utf8.ValidString(p.Text) || !strings.HasPrefix(parts[i].Text, p.Text) ||
				(i < len(shown)-1 && p.Text != parts[i].Text) {
				t.Errorf("bound %d: part %d reads %q of %q, want it whole, or the last a prefix on a rune "+
					"boundary", bound, i, p.Text, parts[i].Text)
			}
		}
		if spent > bound || len(shown)+omitted != len(parts) {
			t.Errorf("bound %d: sends %d bytes of %d parts and counts %d omitted", bound, spent, len(shown), omitted)
		}
		// NOTHING MORE FITS: the next rune, of the last part or the next one.
		next := len(shown)
		var more int
		switch {
		case next > 0 && shown[next-1].Text != parts[next-1].Text:
			last := shown[next-1]
			rest := parts[next-1].Text[len(last.Text):]
			_, size := utf8.DecodeRuneInString(rest)
			more = spent - cost(last.Key, last.Text) + cost(last.Key, parts[next-1].Text[:len(last.Text)+size])
		case next < len(parts):
			_, size := utf8.DecodeRuneInString(parts[next].Text)
			more = spent + cost(parts[next].Key, parts[next].Text[:size])
		}
		wantCut := more != 0
		if cut != wantCut || (wantCut && more <= bound) {
			t.Errorf("bound %d: cut=%v with %d bytes sent, and the next rune would take it to %d: want what "+
				"fits, cut where text is left", bound, cut, spent, more)
		}
	}
}
