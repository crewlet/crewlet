package statelog

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// evictionSubjects is a domain's eviction subjects, all that a replay asks of it.
type evictionSubjects struct{ EvictionProbe }

func (evictionSubjects) EvictionSubject(node string) Subject { return Subject{Kind: "evict", ID: node} }

// WHETHER A RECORD WAS REFUSED GOES BY ITS WRITER'S GATE NEXT BELOW IT THAT APPLIED, and where nothing shows that one did it
// may have been accepted. The gate of another node, one above the record, one whose writer stood evicted, one that a reanchor
// went past and one of another generation than the record decide nothing.
//
// WHAT APPLIED STAYS APPLIED once a later generation record says who counts from there on, but for the gates of a generation
// that one makes void.
//
// Mutations: go by the newest gate, or the first; by anybody's; by one that was dropped, or gone past, or whose writer nobody
// can place; by these rows' word; by the gate whatever the generation; name nobody's that these rows hold
// evicted; take a readmission for one that these rows apply though they hold its writer evicted, or though it is of a later
// generation, or of one that a reanchor of theirs made void; name what these rows have read; forget what applied below a later generation record; let a gate
// of a void generation hide the one below it.
func TestWhatAnEvictedNodeWroteGoesByTheGateBelowIt(t *testing.T) {
	t.Parallel()
	gate := func(seq uint64, writer, node string, gen uint32, evicts bool) gateEvent {
		return gateEvent{standingRecord: standingRecord{node: node, seq: seq, writer: writer, gen: gen, evicts: evicts}}
	}
	out := func(seq uint64, node string) gateEvent { return gate(seq, "a", node, 0, true) }
	back := func(seq uint64, node string) gateEvent { return gate(seq, "a", node, 0, false) }
	opens := func(seq uint64, writer string, gen uint32, from ...uint32) gateEvent {
		return gateEvent{standingRecord: standingRecord{seq: seq, writer: writer, gen: gen}, opens: true, decided: Decided{From: append([]uint32{}, from...)}}
	}
	// says is e, whose rows had read the log up to since when they say who counts.
	says := func(e gateEvent, since uint64) gateEvent {
		e.decided.Gates.Since = since
		return e
	}
	gonePast := reanchorRows{{from: 0, opened: 2, openerSeq: 8}} // generation 1 is void to them
	for name, tc := range map[string]struct {
		gates   []gateEvent
		trimmed bool         // whether the log lost its beginning
		held    string       // whom the rows hold evicted
		own     reanchorRows // the reanchors they stand after
		gen     uint32
		refused bool
		drops   bool
		stands  uint64 // up to where they have read
	}{
		"nobody evicted it":                                {},
		"evicted below it":                                 {gates: []gateEvent{out(3, "b")}, refused: true},
		"evicted above it":                                 {gates: []gateEvent{out(7, "b")}},
		"another evicted below it":                         {gates: []gateEvent{out(3, "c")}},
		"taken back below it":                              {gates: []gateEvent{out(2, "b"), back(3, "b")}},
		"taken back, and evicted again below it":           {gates: []gateEvent{back(2, "b"), out(3, "b")}, refused: true},
		"evicted below it, taken back above":               {gates: []gateEvent{out(3, "b"), back(7, "b")}, refused: true},
		"evicted by one that was evicted":                  {gates: []gateEvent{out(2, "c"), gate(3, "c", "b", 0, true)}},
		"evicted, and taken back by one that was not in":   {gates: []gateEvent{out(1, "c"), out(2, "b"), gate(3, "c", "b", 0, false)}, refused: true},
		"evicted in a generation that was gone past":       {gates: []gateEvent{opens(1, "c", 1, 0), gate(2, "c", "b", 1, true), out(3, "c"), opens(4, "a", 2, 0)}},
		"evicted by nobody can say whom":                   {gates: []gateEvent{gate(3, "c", "b", 0, true)}, trimmed: true},
		"in a generation past the eviction's":              {gates: []gateEvent{out(3, "b")}, gen: 1},
		"in one before the eviction's":                     {gates: []gateEvent{opens(1, "a", 1, 0), gate(3, "a", "b", 1, true)}},
		"held evicted, and the log says nothing":           {held: "b", drops: true},
		"held evicted, right above what they have read":    {held: "b", drops: true, stands: 4},
		"held evicted, in what they have read":             {held: "b", stands: 5},
		"held evicted, and taken back below":               {gates: []gateEvent{back(3, "b")}, held: "b"},
		"held evicted, and taken back by one held evicted": {gates: []gateEvent{gate(3, "c", "b", 0, false)}, held: "b c", drops: true},
		"held evicted, and evicted below":                  {gates: []gateEvent{out(3, "b")}, held: "b", refused: true},
		"held evicted, and evicted by one that was":        {gates: []gateEvent{out(2, "c"), gate(3, "c", "b", 0, true)}, held: "b", drops: true},
		"held evicted, and evicted in another generation":  {gates: []gateEvent{out(3, "b")}, held: "b", gen: 1, drops: true},
		"evicted below it, and a generation opened above":  {gates: []gateEvent{out(3, "b"), says(opens(7, "a", 1, 0), 6)}, refused: true},
		"evicted below it, then in one that was gone past": {gates: []gateEvent{out(2, "b"), opens(3, "c", 1, 0), gate(4, "c", "b", 1, true), says(opens(7, "a", 2, 0), 6)}, refused: true},
		"held evicted, and taken back in a later one":      {gates: []gateEvent{opens(1, "a", 1, 0), gate(3, "a", "b", 1, false)}, held: "b", drops: true},
		"held evicted, and taken back in one gone past":    {gates: []gateEvent{gate(3, "c", "b", 1, false)}, held: "b", own: gonePast, gen: 2, drops: true},
	} {
		f := foldedGates{events: tc.gates, whole: !tc.trimmed, reader: gateReader{probe: evictionSubjects{}, prefix: "log"}}
		f.gateView = f.replay(f.events, false)
		w := evictedWriters{gates: f.appliedByNode(), since: map[string]time.Time{}, stands: tc.stands}
		for _, node := range strings.Fields(tc.held) {
			w.since[node] = time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
		}
		w.read = f.readBy(w.since, tc.gen, tc.own)
		env := Envelope{Writer: "b", Gen: tc.gen}
		refused := w.refused(env, 5)
		if refused != tc.refused {
			t.Errorf("%s: refused = %v, want %v", name, refused, tc.refused)
		}
		if got := !refused && w.drops(env, 5); got != tc.drops {
			t.Errorf("%s: dropped though it may have been accepted = %v, want %v", name, got, tc.drops)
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

// THE WALK GOES WHEREVER ONE OF THEM GAVE SOMETHING UP, whichever is the newer, over the whole log where a trim took the record
// of another, and over all that the rows haven't read where what evicted nodes wrote is looked for too.
//
// Mutations: go by the oldest alone, or by the newest; keep to them where what evicted nodes wrote is looked for too; read
// from the log's beginning for that.
func TestTheWalkGoesWhereverSomethingWasGivenUp(t *testing.T) {
	t.Parallel()
	older := reanchorRow{from: 1, opened: 2, openerSeq: 6, lacked: 4}
	newer := reanchorRow{from: 2, opened: 3, openerSeq: 12, lacked: 10}
	for name, tc := range map[string]struct {
		rows        reanchorRows
		trimmed     reanchorRows
		reads       bool
		position    uint64
		first       uint64
		last, after uint64
	}{
		"one":                           {rows: reanchorRows{older}, first: 1, last: 5, after: 3},
		"two":                           {rows: reanchorRows{newer, older}, first: 1, last: 11, after: 3},
		"the other way round":           {rows: reanchorRows{older, newer}, first: 1, last: 11, after: 3},
		"a trim has passed the first":   {rows: reanchorRows{newer, older}, first: 5, last: 11, after: 4},
		"a trim took another's record":  {rows: reanchorRows{older}, trimmed: reanchorRows{newer}, first: 1, last: 20, after: 0},
		"what evicted nodes wrote too":  {rows: reanchorRows{newer, older}, reads: true, position: 11, first: 1, last: 20, after: 3},
		"nothing but that":              {reads: true, first: 5, last: 20, after: 4},
		"that, past what the rows read": {reads: true, position: 15, first: 5, last: 20, after: 15},
		"that, and something below":     {rows: reanchorRows{older}, reads: true, position: 15, first: 1, last: 20, after: 3},
		"none gave up any, nor is more": {first: 1, last: 0, after: 20},
	} {
		last, after := behindWithin(tc.rows, tc.trimmed, tc.reads, tc.position, LogEnds{First: tc.first, Last: 20})
		if last != tc.last || after != tc.after {
			t.Errorf("%s: the walk goes from %d to right above %d, want from %d to right above %d", name, last, after, tc.last, tc.after)
		}
	}
}

// A NODE THAT WAS TAKEN BACK IS NOT EVICTED, though the rows keep that it once was.
//
// Mutation: count it.
func TestANodeThatWasTakenBackIsNotHeldEvicted(t *testing.T) {
	t.Parallel()
	var in ReanchorInputs
	at := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	in.Reanchors.evicted = []EvictionRow{{NodeID: "b", At: at}, {NodeID: "c", At: at, Back: true}}
	if since := in.evictedSince(); len(since) != 1 || since["b"].IsZero() {
		t.Errorf("the rows hold %v evicted, want b alone", since)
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
