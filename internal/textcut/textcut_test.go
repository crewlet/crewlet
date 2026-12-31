package textcut_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/textcut"
)

// A CUT NEVER PRODUCES INVALID UTF-8. This is the rule nine helpers were
// re-deriving and four of them had never learned: a plain s[:n] splits
// whatever multi-byte character straddles the boundary, and what that
// produces depends on where it goes — a JSON encoder substitutes U+FFFD, a
// model reads a replacement character, a vendor rejects the field.
func TestACutNeverLandsMidRune(t *testing.T) {
	t.Parallel()
	// Every cut position across a string whose runes are 1, 2, 3 and 4
	// bytes wide, so some boundary lands inside each width.
	const mixed = "aé€𝄞bcé€𝄞"
	for max := range len(mixed) + 4 {
		for _, tc := range []struct {
			name string
			got  string
		}{
			{"Bytes", textcut.Bytes(mixed, max)},
			{"Ellipsis", strings.TrimSuffix(textcut.Ellipsis(mixed, max), "…")},
		} {
			if !utf8.ValidString(tc.got) {
				t.Errorf("%s(%q, %d) = %q, which is not valid UTF-8",
					tc.name, mixed, max, tc.got)
			}
			if !strings.HasPrefix(mixed, tc.got) {
				t.Errorf("%s(%q, %d) = %q, which is not a prefix of the input",
					tc.name, mixed, max, tc.got)
			}
		}
	}
}

// A string within the cap is returned UNCHANGED — no marker, no copy of a
// decision nobody asked for.
func TestAShortEnoughStringIsUntouched(t *testing.T) {
	t.Parallel()
	const s = "already short"
	for _, got := range []string{
		textcut.Bytes(s, len(s)),
		textcut.Ellipsis(s, len(s)),
	} {
		if got != s {
			t.Errorf("a string at exactly the cap was changed to %q", got)
		}
	}
}

// THE MARKER IS THE POINT of Ellipsis: without it a reader cannot tell a
// severed value from a shorter one — a truncated tool argument reads as a
// different argument.
func TestEllipsisMarksWhereItCut(t *testing.T) {
	t.Parallel()
	got := textcut.Ellipsis("abcdefghij", 4)
	if got != "abcd…" {
		t.Errorf("Ellipsis = %q, want %q", got, "abcd…")
	}
	if textcut.Bytes("abcdefghij", 4) != "abcd" {
		t.Error("Bytes must not append a marker")
	}
}

// A NON-POSITIVE CAP YIELDS NOTHING rather than panicking on s[:max].
func TestANonPositiveCapYieldsNothing(t *testing.T) {
	t.Parallel()
	for _, max := range []int{0, -1} {
		if got := textcut.Bytes("abc", max); got != "" {
			t.Errorf("Bytes(_, %d) = %q", max, got)
		}
	}
}

// WITHIN'S BUDGET INCLUDES ITS MARKER, which is the whole difference from
// [Ellipsis] and the reason it exists: a tracker excerpt is REFUSED above its
// cap, so a marker outside the budget turns every long comment into a failed
// write rather than a marked one.
func TestWithinCountsItsMarker(t *testing.T) {
	t.Parallel()
	const max = 12
	for name, in := range map[string]string{
		"plain ascii":   strings.Repeat("a", 100),
		"multi-byte":    strings.Repeat("é", 100),
		"mixed":         "aé" + strings.Repeat("漢", 100),
		"exactly at it": strings.Repeat("a", max),
		"just under":    strings.Repeat("a", max-1),
	} {
		t.Run(name, func(t *testing.T) {
			got := textcut.Within(in, max)
			if len(got) > max {
				t.Fatalf("Within(%d bytes, %d) = %d bytes — the marker has to "+
					"fit inside the budget or a capped field is refused",
					len(in), max, len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("Within split a rune: %q", got)
			}
			if len(in) > max && !strings.HasSuffix(got, "…") {
				t.Errorf("Within cut %q and did not say so", got)
			}
			if len(in) <= max && got != in {
				t.Errorf("Within altered a value that already fit")
			}
		})
	}
}

// AND A BUDGET TOO SMALL FOR THE MARKER YIELDS THE MARKER, not the empty
// string: something was cut, and a reader shown nothing cannot tell that from
// a value that was empty to begin with.
//
// It is the ONE case where the result exceeds max, which is why it is asserted
// rather than left to fall out of [textcut.Bytes]'s own contract — a change to
// that contract would move this silently.
func TestWithinUnderTheMarkersOwnLength(t *testing.T) {
	t.Parallel()
	for _, max := range []int{0, 1, 2} {
		if got := textcut.Within("hello", max); got != "…" {
			t.Errorf("Within(%q, %d) = %q, want the marker alone", "hello", max, got)
		}
	}
	// AND IT NEVER EXCEEDS A BUDGET IT CAN MEET.
	if got := textcut.Within("hello", 3); got != "…" {
		t.Errorf("Within(%q, 3) = %q", "hello", got)
	}
}

// AN OPENING IS MARKED WHETHER OR NOT IT FITS. A caller that kept a text
// short of its whole for a reason of its own hands over an opening that may be
// well inside the budget, and it is still not the whole: marked, within the
// budget with its marker, on a rune boundary, a prefix of what it was handed —
// and the marker alone under a budget too small to hold it, as [Within] does.
//
// Mutation: hand back an opening that fits unmarked, as Within does a value
// that fits, or count the marker outside the budget, and a row goes red.
func TestAnOpeningIsMarkedWhetherOrNotItFits(t *testing.T) {
	t.Parallel()
	const max = 12
	for name, in := range map[string]string{
		"well inside it":   "abc",
		"exactly at it":    strings.Repeat("a", max),
		"past it":          strings.Repeat("a", 100),
		"multi-byte past":  "aé" + strings.Repeat("漢", 100),
		"empty, kept none": "",
	} {
		got := textcut.Opening(in, max)
		kept, marked := strings.CutSuffix(got, "…")
		if !marked {
			t.Errorf("%s: Opening(%q, %d) = %q, which does not say it is an opening", name, in, max, got)
		}
		if len(got) > max {
			t.Errorf("%s: Opening(%d bytes, %d) = %d bytes, over the budget its marker counts in",
				name, len(in), max, len(got))
		}
		if !utf8.ValidString(kept) || !strings.HasPrefix(in, kept) {
			t.Errorf("%s: Opening(%q, %d) kept %q, which is not a prefix of the input on a "+
				"rune boundary", name, in, max, kept)
		}
	}
	for _, max := range []int{0, 1, 2} {
		if got := textcut.Opening("hello", max); got != "…" {
			t.Errorf("Opening(%q, %d) = %q, want the marker alone", "hello", max, got)
		}
	}
}

// TAIL KEEPS THE END, CUTS ON A BOUNDARY AND SAYS SO. Every cut position
// across a string of 1-, 2-, 3- and 4-byte runes: the kept text is valid
// UTF-8, is a suffix of the input, is within the budget, and carries the
// marker exactly when something was dropped.
func TestTailKeepsTheEndOnARuneBoundary(t *testing.T) {
	t.Parallel()
	const mixed = "aé€𝄞bcé€𝄞"
	for max := range len(mixed) + 4 {
		got := textcut.Tail(mixed, max)
		if max >= len(mixed) {
			if got != mixed {
				t.Errorf("Tail(%q, %d) = %q, want it untouched", mixed, max, got)
			}
			continue
		}
		kept, marked := strings.CutPrefix(got, "…")
		if !marked {
			t.Errorf("Tail(%q, %d) = %q, which does not say it cut", mixed, max, got)
		}
		if !utf8.ValidString(kept) {
			t.Errorf("Tail(%q, %d) kept %q, which is not valid UTF-8", mixed, max, kept)
		}
		if !strings.HasSuffix(mixed, kept) {
			t.Errorf("Tail(%q, %d) kept %q, which is not a suffix of the input", mixed, max, kept)
		}
		if len(kept) > max {
			t.Errorf("Tail(%q, %d) kept %d bytes, over the budget", mixed, max, len(kept))
		}
		// Never more than one rune short of the budget: the walk moves
		// forward only as far as the next boundary.
		if max-len(kept) >= utf8.UTFMax {
			t.Errorf("Tail(%q, %d) kept %d bytes, a whole rune short of the budget", mixed, max, len(kept))
		}
	}
}

// A CUT READS AT MOST ONE BYTE PAST ITS BOUND: Within, Bytes and Ellipsis of
// a text answer what they answer of its first bound+1 bytes, multibyte runes
// at the cut included, so a caller may hand them an opening that long
// (redact.Prefix's) in place of the whole.
//
// Mutation: let Bytes walk back from s[max+1], and an opening is cut
// otherwise than the whole.
func TestACutReadsAtMostOneBytePastItsBound(t *testing.T) {
	t.Parallel()
	texts := []string{
		strings.Repeat("a", 64),
		strings.Repeat("日", 30),
		strings.Repeat("aé", 30),
		strings.Repeat("😀b", 20),
		"ab" + strings.Repeat("日", 25),
	}
	for _, s := range texts {
		for n := 0; n < len(s); n++ {
			opening := s[:n+1]
			for name, cut := range map[string]func(string, int) string{
				"Within": textcut.Within, "Bytes": textcut.Bytes, "Ellipsis": textcut.Ellipsis,
			} {
				if got, want := cut(opening, n), cut(s, n); got != want {
					t.Errorf("%s(%q, %d) = %q, but of its first %d bytes %q", name, s, n, want, n+1, got)
				}
			}
		}
	}
}

// AN OMITTED TEXT SHOWS NO FRAGMENT OF ITSELF, and two different texts are
// still told apart: the property a ledger's repetition question rests on.
func TestOmittedNamesSizeAndIdentityNeverContent(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("secret body one ", 300)
	b := strings.Repeat("secret body two ", 300)
	if strings.Contains(textcut.Omitted(a), "secret") {
		t.Fatalf("an omission quoted the text: %q", textcut.Omitted(a))
	}
	if textcut.Omitted(a) == textcut.Omitted(b) {
		t.Fatal("two different texts rendered the same omission")
	}
	if again := strings.Clone(a); textcut.Omitted(again) != textcut.Omitted(a) {
		t.Fatal("one text rendered two different omissions")
	}
	if !strings.Contains(textcut.Omitted(a), "KiB") {
		t.Fatalf("an omission must say how much is missing: %q", textcut.Omitted(a))
	}
}

// A MIDDLE LEFT OUT IS SAID, AND NOTHING KEPT IS A FRAGMENT OF A LINE. Middle
// keeps whole lines from both ends within the budget, puts a note in the
// middle's place naming how much is missing and where the whole is read, and
// leaves text within its budget as it is.
//
// Mutations: keep only the start (the conclusion is lost), drop the note (the
// remainder reads as the whole), or cut inside a line (a kept line is not one
// of the text's), and a case goes red.
func TestAMiddleLeftOutIsSaidAndNoKeptLineIsAFragment(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 200 {
		lines = append(lines, fmt.Sprintf("line %03d of the account", i))
	}
	text := strings.Join(lines, "\n")
	got := textcut.Middle(text, 1000, "open the turn")
	if !strings.HasPrefix(got, "line 000 ") || !strings.HasSuffix(got, "line 199 of the account") {
		t.Errorf("both ends are not kept:\n%s", got)
	}
	note := ""
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "(") {
			note = line
			continue
		}
		if !slices.Contains(lines, line) {
			t.Errorf("kept line %q is not a whole line of the text", line)
		}
	}
	if !strings.Contains(note, "left out here: open the turn") {
		t.Errorf("the note %q does not say what is missing and where to read it", note)
	}
	if kept := len(got) - len(note) - 1; kept > 1000 {
		t.Errorf("%d bytes of content kept, past the 1000-byte budget", kept)
	}
	if short := "a short account"; textcut.Middle(short, 1000, "") != short {
		t.Error("text within its budget was altered")
	}
	words := strings.Repeat("word ", 400)
	if got := textcut.Middle(words, 200, ""); strings.Contains(got, "wor ") || strings.Contains(got, " ord") {
		t.Errorf("a line was cut inside a word: %q", got)
	}
}

// A LINE TOO LONG FOR ITS SHARE IS CUT INSIDE, not left out whole: a file pasted in one
// line under a question is what the reader is asked about, and cut at the line's end the
// question is all there would be. The note then stands inside the line, so neither part of
// it reads as a line of its own.
//
// Mutations: keep whole lines however little of the budget they fill, and none of the paste
// is left; set the note on a line of its own there, and what follows it reads as a line.
func TestALineTooLongForItsShareIsCutInside(t *testing.T) {
	t.Parallel()
	for name, paste := range map[string]string{
		"with words": strings.Repeat("some words ", 1000), "with no space": strings.Repeat(`{"id":1},`, 1000),
		"of three bytes a letter": strings.Repeat("\u8f93\u5165", 1000),
	} {
		t.Run(name, func(t *testing.T) {
			got := textcut.Middle("What is wrong here?\n"+paste+"\nThat was all.", 2000, "open the turn")
			head, rest, _ := strings.Cut(got, " (")
			_, tail, noted := strings.Cut(rest, "left out here: open the turn) ")
			if !noted || !utf8.ValidString(got) {
				t.Fatalf("the note does not stand inside the line: %q", got)
			}
			if !strings.HasPrefix(head, "What is wrong here?\n"+paste[:12]) ||
				!strings.HasSuffix(tail, paste[len(paste)-12:]+"\nThat was all.") {
				t.Errorf("the ends of the text are not kept: %q and %q", head, tail)
			}
			if kept := len(head) + len(tail); kept < 1900 || kept > 2000 {
				t.Errorf("%d bytes are kept, want nearly all of the 2000 there is room for", kept)
			}
		})
	}
}
