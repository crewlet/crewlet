package redact

import (
	"strings"
	"testing"
)

// A LINE AN ESCAPED BREAK SPLITS ENDS AS ITS REAL LINE DOES: a logged record
// whose string opens with an escaped break holds its value on the piece after
// it, and the record still ends in the key's record's `"}`. Judged by its
// first piece alone, `{"log": "` ended in no `}`, so the record was no line of
// the wrapping, the key's own `"}` was replaced as its value and the value
// shown. A value in the first piece ends the read there.
//
// Mutation: judge each piece by its own end alone ([valueRead.ending] never
// reading the real line), and every row here shows its value.
func TestALineAnEscapedBreakSplitsEndsAsItsRealLineDoes(t *testing.T) {
	t.Parallel()
	const key = "{\"log\": \"password:\"}\n"
	for _, c := range []struct{ text, want string }{
		{key + "{\"log\": \"\\n hunter2x9\"}\n", key + "{\"log\": \"\\n [REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\r\\n hunter2x9\"}\n", key + "{\"log\": \"\\r\\n [REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\nhunter2x9\"}\n", key + "{\"log\": \"\\n[REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\t\\n hunter2x9\"}\n", key + "{\"log\": \"\\t\\n [REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\n\\n hunter2x9\"}\n", key + "{\"log\": \"\\n\\n [REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\n hunter2x9\\n more\"}\n", key + "{\"log\": \"\\n [REDACTED:password]\\n more\"}\n"},
		{key + "{\"log\": \"hunter2x9\\n more\"}\n", key + "{\"log\": \"[REDACTED:password]\\n more\"}\n"},
		{"echo \"Password:\\n\" >> k\necho \"\\n hunter2x9\" >> k\n", "echo \"Password:\\n\" >> k\necho \"\\n [REDACTED:password]\" >> k\n"},
	} {
		redactedAtEveryCut(t, c.text, c.want)
	}
}

// What a line an escaped break splits LEFT AS IT WAS stays so: a string whose
// gutter and suffix are one quote, a plain line, a quoted line, an empty
// record between, a blank record (the key's `"}` its value, as a line with no
// value below leaves it), a line opening with another gutter, which is no
// line of the wrapping, a concatenation, and a string closed after its break.
func TestWhatALineAnEscapedBreakSplitsLeftAsItWasStays(t *testing.T) {
	t.Parallel()
	const key = "{\"log\": \"password:\"}\n"
	for _, c := range []struct{ text, want string }{
		{"password:\n\\n hunter2x9\n", "password:\n\\n [REDACTED:password]\n"},
		{"\"password:\"\n\"\\n hunter2x9\"\n", "\"password:\"\n\"\\n [REDACTED:password]\"\n"},
		{"> password:\n> \\n hunter2x9\n", "> password:\n> \\n [REDACTED:password]\n"},
		{key + "{\"log\": \"\"}\n{\"log\": \"hunter2x9\"}\n", key + "{\"log\": \"\"}\n{\"log\": \"[REDACTED:password]\"}\n"},
		{key + "{\"log\": \"\\n\"}\n", "{\"log\": \"password:[REDACTED:password]\n{\"log\": \"\\n\"}\n"},
		{key + "[1] \"\\n hunter2x9\"\n", "{\"log\": \"password:[REDACTED:password]\n[1] \"\\n hunter2x9\"\n"},
		{"x := \"Password:\\n\" +\n\t\"hunter2x9\\n\" +\n\t\"more\\n\"\n", "x := \"Password:\\n\" +\n\t\"[REDACTED:password]\\n\" +\n\t\"more\\n\"\n"},
		{"text := \"Enter password:\\n\"\nfmt.Fprintf(w, \"done\\n\")\n", "text := \"Enter password:\\n[REDACTED:password]\nfmt.Fprintf(w, \"done\\n\")\n"},
	} {
		redactedAtEveryCut(t, c.text, c.want)
	}
}

// A PIECE THE GUTTER ALONE SPELLS GOES ON TO THE NEXT PIECE where the bound
// cuts its real line: the first pass reads the value in the piece after it
// with the line's end inside the bound, and its marker, longer than the value,
// pushes that end past the bound; read as cut there, the blank piece decided
// the value unread and a second pass replaced the key's `"}` too.
//
// Mutation: decide at the blank piece as [valueRead.lines] did, and a second
// pass changes the text.
func TestAPieceTheGutterAloneSpellsGoesOnPastTheBound(t *testing.T) {
	t.Parallel()
	head := "{\"log\": \"password:\"}\n{\"log\": \"\\n hunter2x9 "
	keyStart := strings.Index(head, "password")
	pushed := 0
	for pad := MaxReach - len(head) - 30; pad < MaxReach-len(head)+20; pad++ {
		text := head + strings.Repeat("x", pad) + "\"}\n"
		once := Secrets(text)
		// The line's end within the bound, and the marker carrying it
		// past: the case the rule is for.
		if lineEnd := strings.LastIndexByte(text, '\n'); lineEnd <= keyStart+MaxReach &&
			lineEnd+len(passwordMarker)-len("hunter2x9") > keyStart+MaxReach && !strings.Contains(once, "hunter2x9") {
			pushed++
		}
		if twice := Secrets(once); twice != once {
			t.Errorf("pad %d: a second pass changed the text: %q", pad, twice[:min(len(twice), 60)])
		}
		if got := streamed(text, nil); got != once {
			t.Errorf("pad %d: the stream wrote otherwise than Secrets", pad)
		}
	}
	if pushed == 0 {
		t.Fatal("no pad hid the value with the marker carrying the line past the bound: the sweep misses the case")
	}
}

// redactedAtEveryCut checks that Secrets writes want for text, that a second
// pass leaves it, and that a stream cut at every byte writes it too.
func redactedAtEveryCut(t *testing.T, text, want string) {
	t.Helper()
	if got := Secrets(text); got != want {
		t.Errorf("%q:\n got %q\nwant %q", text, got, want)
		return
	}
	if got := Secrets(want); got != want {
		t.Errorf("%q: a second pass wrote %q", text, got)
	}
	for i := 0; i < len(text); i++ {
		if got := streamed(text, []int{i}); got != want {
			t.Errorf("%q, cut at %d: the stream wrote %q", text, i, got)
		}
	}
}
