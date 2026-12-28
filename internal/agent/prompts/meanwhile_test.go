package prompts

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// seatTurnAt is a completed turn of the seat whose end landed at position, asked
// ask, which worked for kind and name.
func seatTurnAt(position int64, ask, kind, name string) SeatTurn {
	return SeatTurn{TurnEnding: TurnEnding{Turn: fmt.Sprintf("turn-%d", position), Outcome: "completed", Ask: ask,
		EndedAt:       time.Date(2026, 11, 3, 9, 0, int(position), 0, time.UTC),
		CompletedWork: "landed " + ask}, ForKind: kind, For: name, SameConversation: true, Position: position}
}

// A CARRIED-ON RUN IS TOLD ITS SEAT'S OWN TURNS WHOLE, WHOEVER ASKED FOR THEM: each
// with whom it worked for in the engine's words, or that nobody recorded it, and
// what it was asked and landed inside its fence, oldest first. Nothing where no
// turn ended.
//
// Mutation: leave out a turn that worked for somebody else, or a turn's words, and
// this goes red.
func TestACarriedOnRunIsToldItsSeatsOwnTurnsWhole(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	item := seatTurnAt(3, "the third ask", "own", "")
	item.SameConversation, item.SameItem = false, true
	m := Meanwhile{Turns: []SeatTurn{seatTurnAt(1, "the first ask", "seat", "bob"),
		seatTurnAt(2, "the second ask", "", ""), item, seatTurnAt(4, "the fourth ask", "stranger", ""),
		seatTurnAt(5, "the emailed ask", "outsider", "")}, Total: 5, Unbriefed: 3, Briefed: 2}
	got := SeatMeanwhile(m, "swe", b)
	last := -1
	for _, want := range []string{"do not repeat or undo it unknowingly", "what to pass on to whom is yours to judge",
		"It ran in this conversation. It worked for `bob`.", "landed the first ask",
		"For whom it worked is not recorded.", "landed the second ask",
		"It ran on this work item. It was your seat's own work.", "landed the third ask",
		"It worked for somebody the company does not know.", "landed the fourth ask",
		"It worked for somebody outside the company who wrote an email.", "landed the emailed ask"} {
		at := strings.Index(got, want)
		if at <= last {
			t.Fatalf("the section does not say %q where it belongs:\n%s", want, got)
		}
		last = at
	}
	fenced := strings.Join(provenance.Fences(got, b), "\n")
	if strings.Count(got, "the first ask") != strings.Count(fenced, "the first ask") {
		t.Errorf("a turn's words are told outside their fence:\n%s", got)
	}
	if strings.Contains(got, "not told here") {
		t.Errorf("a section that tells every turn counts one left out:\n%s", got)
	}
	since := SeatMeanwhile(m.SinceBrief(), "swe", b)
	if strings.Contains(since, "the second ask") || !strings.Contains(since, "the third ask") ||
		strings.Contains(since, "not told here") {
		t.Errorf("a session holding the last brief is not told only the turns after it:\n%s", since)
	}
	// AN END NOT ON THE LOG YET holds no position, and no brief told it.
	m.Turns = append(m.Turns, seatTurnAt(0, "the fifth ask", "own", ""))
	if since := SeatMeanwhile(m.SinceBrief(), "swe", b); !strings.Contains(since, "the fifth ask") {
		t.Errorf("a session holding the last brief is not told the turn whose end is not logged yet:\n%s", since)
	}
	if said := SeatMeanwhile(Meanwhile{}, "swe", b); said != "" {
		t.Errorf("a run whose seat did nothing is told %q", said)
	}
}

// WHAT THE SECTION LEAVES OUT IS COUNTED: the read's own bound and the section's bytes
// alike, the newest told first; and the section stays within its bound, a turn past it
// alone told without its accounts. No tool is named for the rest, since none shows a turn
// whose row a later one's end took.
//
// Mutation: leave out the turns past the room uncounted, tell the oldest that fit, or
// point to the session tools, and this goes red.
func TestWhatTheSectionLeavesOutIsCounted(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	long := strings.Repeat("w", 5_000)
	m := Meanwhile{Total: 7}
	for i := range int64(4) {
		m.Turns = append(m.Turns, seatTurnAt(i+1, fmt.Sprintf("ask-%d %s", i+1, long), "seat", "bob"))
	}
	got := SeatMeanwhile(m, "swe", b)
	if len(got) > MeanwhileMaxBytes {
		t.Errorf("the section is %d bytes, past its bound of %d", len(got), MeanwhileMaxBytes)
	}
	if !strings.Contains(got, "ask-4 ") || strings.Contains(got, "ask-3 ") ||
		!strings.Contains(got, "6 earlier ones are not told here.") {
		t.Errorf("the section does not tell the newest and count the other six:\n%.600s", got)
	}
	for _, tool := range []string{toolname.ListSessions, toolname.ReadSession} {
		if strings.Contains(got, tool) {
			t.Errorf("the turns not told are looked for with %s, which shows none a later turn stands in for", tool)
		}
	}
	huge := Meanwhile{Total: 1, Turns: []SeatTurn{seatTurnAt(1, strings.Repeat("x", MeanwhileMaxBytes), "seat", "bob")}}
	if got := SeatMeanwhile(huge, "swe", b); len(got) > MeanwhileMaxBytes ||
		!strings.Contains(got, "It worked for `bob`.") || !strings.Contains(got, "too long to show here") {
		t.Errorf("one turn past the bound is told as:\n%.600s", got)
	}
}
