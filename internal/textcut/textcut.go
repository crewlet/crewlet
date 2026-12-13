// Package textcut shortens a string without breaking it.
//
// It replaced four helpers — three named truncate, in internal/agent/extension,
// internal/learning and internal/providers/llm/harness, plus internal/learning's
// preview — which were four copies of one rule. They already agreed on the hard
// part, walk back to a rune boundary, and disagreed on the easy one: two
// appended "…" and two appended "...", so the same cut read differently
// depending on which subsystem made it. Copies that agree today are copies
// that can stop agreeing. A fifth, the sandbox runner's private tail cut and
// the only one that kept the END, became [Tail] — and so did a sixth, the
// in-flight progress frame's own end-of-round cut in internal/agent/runner,
// the same rule written out again under the name of the bound it served.
//
// The rule they each re-derive is this: a plain s[:n] splits whatever
// multi-byte character straddles the boundary and yields invalid UTF-8. What
// that produces depends on where it goes — a JSON encoder substitutes U+FFFD,
// a model reads a replacement character, a terminal prints a box — so a
// byte-cutting version is not "faster", it is wrong in a way that only appears
// once the input stops being ASCII, which in a company's traffic is a matter
// of when rather than whether.
//
// # Cutting is the last resort, not the first
//
// Most of what this package once shortened is no longer shortened at all, and
// that is the better fix wherever it is available: content a turn reasons over
// is passed whole, a value with a vendor limit is REFUSED with a message
// naming the field rather than silently cut to fit, and text that genuinely
// has to fit a budget a model reads is left out in whole lines, described by
// its size ([Omitted]), or kept at both ends with a note where its middle was
// ([Middle]), saying what is missing and where to read it whole — never cut at
// one end, which reads as the whole.
// What is left here is the cases where no reader takes the text for the whole
// of something: a diagnostic or a process's tail past a transport ceiling, a
// marked preview of what the reader can open (a search snippet, an inbox
// excerpt, a session's transcript entry), an identifier with a length limit — which keeps a digest of the
// whole beside the cut, so two that shorten alike still differ — and
// EMBEDDING INPUT, which no reader sees at all: its bound is the embedding
// model's, its rule is internal/providers/embeddings (Opening for a caller
// that embeds an opening, EmbedWhole for one that represents the whole text),
// and it is unmarked because a marker there would be a token in the vector
// rather than a note about one. Every cut is one of those, and a cut that is
// none of them is the bug this package was written to remove.
//
// Budgets are BYTES, never runes: every bound here is a size something else
// enforces. Text a model or a person acts on is never cut at one end here;
// where a bound is genuine it is refused naming the limit, left out with a
// note, described by its size, or kept at both ends with the note between.
package textcut

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// marker is what every cut here that says so is marked with, spelled once
// ([Ellipsis] says why it is this spelling).
const marker = "…"

// Ellipsis is the common case: at most max bytes of CONTENT, cut on a rune
// boundary, with a marker where it was cut.
//
// Where the budget is a ceiling something enforces, use [Within]. The marker
// keeps a reader from mistaking the remainder for the whole (a severed tool
// argument) and is NOT counted against max: a caller needing the total bounded
// passes a smaller max. ONE SPELLING, "…" rather than "...": one rune where the
// other is three, and every caller renders into a budget.
func Ellipsis(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return Bytes(s, max) + marker
}

// Within is at most max bytes INCLUDING the marker, cut on a rune boundary.
//
// [Ellipsis] does not count its marker against max, right where the budget is
// advisory and wrong where it is a CEILING somebody enforces: a tracker
// notification's excerpt is refused at MaxExcerpt by
// [github.com/crewlet/crewlet/internal/worklet.Notify.Validate], so a marker
// pushing a cut excerpt three bytes over would turn every long comment into a
// REFUSED WRITE rather than a marked one.
//
// A max too small to hold the marker yields the marker ALONE, not the empty
// string (it falls out of [Bytes]): a reader shown nothing cannot tell a cut
// from an empty value. It is the one case where the result exceeds max.
func Within(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return Bytes(s, max-len(marker)) + marker
}

// Opening is s — the opening of a text it was already kept short of — at most
// max bytes INCLUDING the marker, cut on a rune boundary, and marked whether or
// not it had to be cut further to fit.
//
// [Within] marks only what it cuts itself, which is right for a value it is
// handed whole. It is wrong for an opening a caller kept short for a reason
// of its own — the part of a text a redaction could settle, say — which can be
// well inside max and is still not the whole: unmarked, a reader takes it for
// all there was. The same two rules hold as for Within: the marker is inside
// the budget, and a max too small to hold it yields the marker alone.
func Opening(s string, max int) string {
	return Bytes(s, max-len(marker)) + marker
}

// Bytes is at most max bytes, cut on a rune boundary, with no marker.
//
// For the callers where the value is consumed by something that does not read
// prose — a fixed-width field, a fingerprint input — and an appended character
// would be part of the value rather than a note about it.
func Bytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	// Walk back to the start of the rune that straddles the cut. At most
	// three steps: a UTF-8 encoding is four bytes at its longest.
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// Tail is the LAST at most max bytes of s, starting on a rune boundary, with a
// marker in front where it was cut.
//
// The mirror of [Ellipsis], for text whose useful end is the end: a process's
// own account of itself watched live (the last KiB of a running executor's
// activity log or stderr) and the end of a line too long to keep whole, where a
// process says what went wrong. It is never how a whole log is bounded for a
// record: that keeps whole lines from both ends and counts the middle, because
// a log's opening is its plan. The same two rules hold: the marker is not
// counted against max, and the cut never lands inside a rune (a slice taken
// from the end begins mid-rune on non-ASCII text, which a JSON encoder turns
// into U+FFFD). The budget is BYTES, not runes: the bound is an event's size.
func Tail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 0 {
		return marker
	}
	// Walk FORWARD to the start of the rune that straddles the cut. At most
	// three steps, for the reason [Bytes] gives.
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return marker + s[start:]
}

// Omitted is how a caller renders a text it cannot carry: its size and a digest
// of it, never a fragment of it.
//
// A FRAGMENT IS THE ONE THING IT MAY NOT SHOW, because a reader handed the
// first two hundred bytes of a message reads them as the message. A size says
// how much is missing, and the digest is what still lets a reader tell two
// omitted values apart: the round-cap judge's whole question is whether two
// calls were the same call, and two identical bodies share a digest where two
// different ones do not.
func Omitted(text string) string {
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("(%s not shown, digest %s)", Size(len(text)), hex.EncodeToString(sum[:4]))
}

// Size is n bytes as a reader says it: bytes, whole KiB, or MiB to a tenth.
func Size(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

// Middle is text held to budget bytes by leaving out its MIDDLE, with a note in
// its place saying how much was left out and where the whole is read: the
// start, up to a quarter of the budget, holds what the text set out to say or
// was asked, and the end, the rest, where it concluded. Text within budget is
// returned as it is.
//
// WHOLE LINES where the text has them, so no kept line reads as a whole one it
// is not; within a single line too long for its share, whole words, and runes
// only for a run with no space at all. The note is outside the budget, which
// bounds content, and where names where the reader finds the whole ("open the
// turn"), or is "" where nothing holds it.
//
// It is the bound for text a model or a person acts on and no reader can page:
// a note that says what is missing is honest where a cut, which reads as the
// whole, is not.
func Middle(text string, budget int, where string) string {
	if len(text) <= budget {
		return text
	}
	headBudget := max(budget/4, 0)
	head := keepStart(text, headBudget)
	tail := keepEnd(text[len(head):], max(budget-len(head), 0))
	left := len(text) - len(head) - len(tail)
	note := "(" + Size(left) + " left out here"
	if where != "" {
		note += ": " + where
	}
	note += ")"
	return head + sep(head) + note + sepAfter(tail) + tail
}

// keepStart is the longest start of text within n bytes ending on a line's
// end, else a word's, else a rune boundary.
func keepStart(text string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(text) <= n {
		return text
	}
	cut := Bytes(text, n)
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		return cut[:i+1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		return cut[:i+1]
	}
	return cut
}

// keepEnd is the longest end of text within n bytes starting on a line's
// start, else a word's, else a rune boundary.
func keepEnd(text string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(text) <= n {
		return text
	}
	start := len(text) - n
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	end := text[start:]
	if start > 0 && text[start-1] == '\n' {
		return end
	}
	if i := strings.IndexByte(end, '\n'); i >= 0 && i+1 < len(end) {
		return end[i+1:]
	}
	if i := strings.IndexByte(end, ' '); i >= 0 && i+1 < len(end) {
		return end[i+1:]
	}
	return end
}

// sep and sepAfter set the note on a line of its own where its neighbours are
// lines, and inline with a space where they are words.
func sep(head string) string {
	if head == "" || head[len(head)-1] == '\n' {
		return ""
	}
	return " "
}

func sepAfter(tail string) string {
	switch {
	case tail == "":
		return ""
	case strings.IndexByte(tail, '\n') >= 0:
		return "\n"
	default:
		return " "
	}
}
