package childrun

import (
	"strings"
	"testing"
)

// EVERY LINE IS HANDED ON, AND ONE LINE IS BOUNDED. The capture is the buffer
// now, so the splitter holds only the line being assembled: a line longer
// than MaxOutput is skipped to its end rather than held, and the lines after
// it still arrive — a run's record is read past MaxOutput as a pipe's was.
// The unterminated line written last is what the end's rule reads.
//
// Mutation: hold a long line whole, and the bound below is broken; stop
// handing lines on after a long one, and "late" never arrives.
func TestALineSplitterBoundsOneLineAndHandsOnTheRest(t *testing.T) {
	t.Parallel()
	var lines []string
	s := &LineSplitter{On: func(l string) { lines = append(lines, l) }}

	s.Feed([]byte("first\n"))
	chunk := []byte(strings.Repeat("x", 1<<20))
	for range MaxOutput>>20 + 1 {
		s.Feed(chunk)
	}
	if len(s.buf) > MaxOutput {
		t.Errorf("the splitter holds %d bytes of one line, past the %d-byte bound", len(s.buf), MaxOutput)
	}
	if rest := s.Rest(); len(rest) != 0 {
		t.Errorf("a line past the bound is offered as the last line (%d bytes)", len(rest))
	}
	s.Feed([]byte("\nlate\ntail"))
	if got := strings.Join(lines, "|"); got != "first|late" {
		t.Errorf("lines handed on = %q, want the short lines on either side of the long one", got)
	}
	if got := string(s.Rest()); got != "tail" {
		t.Errorf("the unterminated last line = %q, want tail", got)
	}
}
