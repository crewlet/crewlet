package statelog

import (
	"slices"
	"testing"
	"time"
)

// WHETHER A RECORD WAS EVER ACCEPTED GOES BY ITS WRITER'S GATE NEXT BELOW IT, and by these rows' word only where the log has
// none there. The gate of another node, one above the record, and one of a generation that its writer has left behind
// decide nothing.
//
// Mutations: go by the newest gate, or the first; by anybody's; by the rows' word alone, or never; by the gate whatever the
// generation; take an instant that is the eviction's own for one before it.
func TestWhatAnEvictedNodeWroteGoesByTheGateBelowIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	out := func(node string, seq uint64) standingRecord {
		return standingRecord{node: node, seq: seq, evicts: true}
	}
	back := func(node string, seq uint64) standingRecord { return standingRecord{node: node, seq: seq} }
	for name, tc := range map[string]struct {
		gates   []standingRecord
		since   time.Time // zero where the rows don't hold it evicted
		gen     uint32
		stored  time.Time
		refused bool
		before  bool
	}{
		"nobody evicted it":                       {},
		"evicted below it":                        {gates: []standingRecord{out("b", 3)}, refused: true},
		"evicted above it":                        {gates: []standingRecord{out("b", 7)}},
		"another evicted below it":                {gates: []standingRecord{out("c", 3)}},
		"taken back below it":                     {gates: []standingRecord{out("b", 2), back("b", 3)}},
		"taken back, and evicted again below it":  {gates: []standingRecord{back("b", 2), out("b", 3)}, refused: true},
		"evicted below it, taken back above":      {gates: []standingRecord{out("b", 3), back("b", 7)}, refused: true},
		"in a generation past the eviction's":     {gates: []standingRecord{out("b", 3)}, gen: 1},
		"before the rows' eviction":               {since: at, stored: at.Add(-time.Millisecond), before: true},
		"at the rows' eviction":                   {since: at, stored: at, refused: true},
		"after the rows' eviction":                {since: at, stored: at.Add(time.Millisecond), refused: true},
		"after it, but taken back below":          {gates: []standingRecord{back("b", 3)}, since: at, stored: at.Add(time.Millisecond)},
		"before it, and evicted on the log below": {gates: []standingRecord{out("b", 3)}, since: at, stored: at.Add(-time.Millisecond), refused: true},
	} {
		w := evictedWriters{gates: map[string][]standingRecord{}, since: map[string]time.Time{}}
		for _, gate := range tc.gates {
			w.gates[gate.node] = append(w.gates[gate.node], gate)
		}
		if !tc.since.IsZero() {
			w.since["b"] = tc.since
		}
		env := Envelope{Writer: "b", Gen: tc.gen}
		if got := w.refused(env, 5, tc.stored); got != tc.refused {
			t.Errorf("%s: refused = %v, want %v", name, got, tc.refused)
		}
		if got := w.before(env, 5, tc.stored); got != tc.before {
			t.Errorf("%s: accepted before an eviction that the log doesn't show = %v, want %v", name, got, tc.before)
		}
	}
}

// THE WALK FOR WHAT WAS GIVEN UP LEAVES OUT NONE OF IT, whatever a reanchor gave up by and wherever it is over: no record that
// lies outside of where the walk goes was given up.
//
// Mutations: begin at the generation record although the rows lacked some below it, or although it abandoned a generation;
// call it nothing where one of the three gave something up; end where it is over although it abandoned a generation, which
// lies past that too; count what a trim had taken as given up.
func TestNothingThatWasGivenUpLiesOutsideOfTheWalk(t *testing.T) {
	t.Parallel()
	gaveAny := false
	at := []uint64{0, 1, 4, 6, 8}
	for _, from := range []uint32{0, 1, 2} {
		for _, stale := range []uint64{0, 6} {
			for _, lacked := range []uint64{0, 1, 4, 6} {
				for _, end := range at {
					for _, until := range at {
						r := reanchorRow{from: from, opened: 3, openerSeq: 6, staleAfter: stale, lacked: lacked, end: end, until: until}
						past, to := r.gaveUpWithin()
						for gen := range uint32(4) {
							for seq := uint64(1); seq < 10; seq++ {
								if !r.gaveUp(gen, seq) {
									continue
								}
								if gaveAny = true; seq <= past || seq > to {
									t.Errorf("%+v gave up the record of generation %d at %d, and the walk goes from %d to past %d", r, gen, seq,
										to, past)
								}
							}
						}
					}
				}
			}
		}
	}
	if !gaveAny {
		t.Fatal("no row gave anything up")
	}
	// Nor is what a trim had taken given up: [Regained] asks about that.
	r := reanchorRow{from: 1, opened: 3, openerSeq: 6, missed: missedRecords{{Held: 1, From: 1, To: 3}}}
	if !r.overtakes(1, 2) || r.gaveUp(1, 2) {
		t.Errorf("the record a trim had taken counts as void %v and as given up %v, want it void alone", r.overtakes(1, 2), r.gaveUp(1, 2))
	}
}

// A COUNT SAYS WHERE IT STOPPED: up to [skippedCounted] records below its newest it is exact, and past that "at least", with
// nothing added. A walk that counts more than one kind goes on until each has come that far, so one can be reached earlier.
//
// Mutations: count on past it; call the count exact.
func TestACountStopsFarBelowItsNewest(t *testing.T) {
	t.Parallel()
	var s SkippedRecords
	if s.enough(1) {
		t.Fatal("a count that has found nothing yet is through")
	}
	const newest = skippedCounted + 10
	s.adds(&TailRecord{Seq: newest, Writer: "b"})
	s.adds(&TailRecord{Seq: 10, Writer: "a"})
	if s.Records != 2 || s.AtLeast || s.Newest.Seq != newest || !slices.Equal(s.Writers, []string{"a", "b"}) {
		t.Errorf("two records within reach count as %+v", s)
	}
	s.adds(&TailRecord{Seq: 9, Writer: "c"})
	if s.Records != 2 || !s.AtLeast || !slices.Equal(s.Writers, []string{"a", "b"}) {
		t.Errorf("one further down counts as %+v, want at least the two", s)
	}
}
