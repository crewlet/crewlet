package executor

import (
	"regexp"
	"strings"

	"github.com/crewlet/crewlet/internal/runstep"
)

// cutShort is printed, all that is held of what a command printed, with
// [runstep.Cut] for the end nobody kept.
func cutShort(printed string) string {
	return strings.TrimRight(printed, "\r\n") + "\n" + runstep.Cut
}

// bothEnds is what a command printed, of which start and end alone are held:
// their whole lines, since half a line may hold half a secret, which no redaction
// knows. The end of one that ends on no whole line is left out ([cutShort]).
func bothEnds(start, end string) string {
	if at := strings.LastIndexByte(start, '\n'); at >= 0 {
		start = start[:at]
	}
	if _, end, _ = strings.Cut(end, "\n"); strings.TrimSpace(end) == "" {
		return cutShort(start)
	}
	return start + "\n" + end
}

// withoutMiddle is printed, what a harness shows of a long output, by its whole
// lines on both sides of the harness's own words for what it left out between
// them, which leftOut matches ([bothEnds]): it cuts inside a line.
func withoutMiddle(printed string, leftOut *regexp.Regexp) string {
	at := leftOut.FindStringIndex(printed)
	if at == nil {
		return printed
	}
	return bothEnds(printed[:at[0]], printed[at[1]:])
}

// endHeld is how much of each end of what a command printed is held, in bytes:
// several times the line a step tells of each ([runstep.LineLimit]).
const endHeld = 1 << 10

// printedEnds is what a command that still runs has printed, held by its ends.
type printedEnds struct {
	start, end string
	// over is whether anything between them was let go.
	over bool
}

// add is p with text, printed after it.
func (p printedEnds) add(text string) printedEnds {
	if room := endHeld - len(p.start); p.end == "" && room > 0 {
		n := min(room, len(text))
		p.start, text = p.start+text[:n], text[n:]
	}
	if p.end += text; len(p.end) > endHeld {
		// A copy, or the slice would hold on to all of the text it is cut from.
		p.end, p.over = strings.Clone(p.end[len(p.end)-endHeld:]), true
	}
	return p
}

// String is what the command printed, its middle left out where p let go of it.
func (p printedEnds) String() string {
	if !p.over {
		return p.start + p.end
	}
	return bothEnds(p.start, p.end)
}
