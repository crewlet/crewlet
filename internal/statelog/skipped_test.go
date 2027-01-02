package statelog_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// skippingInputs are the facts of node-a, whose rows stand below a log's first record at
// generation 1 and re-anchor it into 3, past what an evicted node opened.
func skippingInputs(f *reanchorFixture) statelog.ReanchorInputs {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return statelog.ReanchorInputs{Node: "node-a", Stream: specOf(probeDomain{}).Name, StreamCreatedAt: created, KeyedTo: created,
		FirstSeq: 1, LastSeq: f.log.seq, Generation: 1, Abandoned: 2, ClaimsIdentity: true, RegisterReadable: true}
}

func nodeXIsGone(_ context.Context, node string, _ uint32, _ uint64) (bool, error) {
	return node == "node-x", nil
}

// ROWS GO ON IN AN OPEN GENERATION ONLY WHERE NOTHING THIS NODE HAD READ THERE OR LATER IS GIVEN UP: what it had read in
// an older one is behind that generation already, and what it had read of another log has no number here.
//
// Mutations: open a generation for either of those; leave one of the others in the open one.
func TestWhatWasReadThereOpensTheNextGeneration(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, tc := range map[string]struct {
		read   *statelog.HeldRecord
		unread string
		opens  bool
	}{
		"nothing is lost":             {},
		"read in an older generation": {read: &statelog.HeldRecord{StreamCreatedAt: created, Generation: 3, Seq: 9}},
		"read there":                  {read: &statelog.HeldRecord{StreamCreatedAt: created, Generation: 4, Seq: 9}, opens: true},
		"read in a later one":         {read: &statelog.HeldRecord{StreamCreatedAt: created, Generation: 5, Seq: 9}, opens: true},
		"read of another log":         {read: &statelog.HeldRecord{StreamCreatedAt: created.Add(-time.Hour), Generation: 5, Seq: 9}},
		"nobody can say how far":      {unread: "no space", opens: true},
	} {
		in := statelog.ReanchorInputs{StreamCreatedAt: created, Generation: 1, ReadBefore: tc.read, ReadUnread: tc.unread}
		if got := in.Register(); got.Passing || got.Over != 0 {
			t.Errorf("%s: rows that follow nothing ask who is gone as %+v, want past nothing", name, got)
		}
		in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 4}}
		if got := in.Register(); got.Passing != tc.opens || got.Over != 4 {
			t.Errorf("%s: rows that go on in 4 ask who is gone as %+v, want past it %v", name, got, tc.opens)
		}
	}
}

// WHAT A REANCHOR SKIPS IS COUNTED BY WHO LOSES IT: this node's own records and those of any
// other that counts, and apart from them the evicted ones', which nobody is asked about. A
// case that skips nothing, or asks by itself, reads none.
//
// Mutations: leave this node's own out; count an evicted node's with the others; count past
// this node's own opener; ask in the restored case as well; count one past a stopped reanchor
// among what that drops too; take a generation whose opening record is there for one whose isn't;
// ask that of one only evicted nodes wrote in; take an evicted node's for given up where a trim took the
// record that opened its generation, which this node may have read too.
func TestAReanchorCountsWhatItSkips(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		write   func(*testing.T, *reanchorFixture)
		in      func(*statelog.ReanchorInputs)
		newest  uint64
		records int
		writers []string
		evicted int

		openerGone, unstood uint32
	}{
		"this node's and another's": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-c")
			writtenIn(t, f, 2, "node-a")
			writtenIn(t, f, 1, "node-c")
		}, newest: 3, records: 2, writers: []string{"node-a", "node-c"}, evicted: 1},
		"an evicted node's alone": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-x")
		}, evicted: 2},
		"where an evicted node wrote in a later one without its opener": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-c")
			writtenIn(t, f, 3, "node-x")
		}, in: func(in *statelog.ReanchorInputs) { in.Abandoned = 3 },
			newest: 2, records: 1, writers: []string{"node-c"}, evicted: 2},
		"up to its own opener": {write: func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 2, "node-a")
			openedBy(t, f, 3, "node-a")
			writtenIn(t, f, 2, "node-c")
		}, newest: 1, records: 1, writers: []string{"node-a"}, openerGone: 2},
		"on a log built again, from its first generation": {write: func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 1, "node-a")
		}, in: func(in *statelog.ReanchorInputs) {
			in.KeyedTo = in.KeyedTo.Add(-time.Hour)
			in.Abandoned, in.OwnOpened = 0, 2
		},
			newest: 1, records: 1, writers: []string{"node-a"}, openerGone: 1},
		"none between": {write: func(t *testing.T, f *reanchorFixture) { writtenIn(t, f, 2, "node-a") },
			in: func(in *statelog.ReanchorInputs) { in.KeyedTo, in.Abandoned = time.Time{}, 0; in.Generation = 0 }},
		"past one of its own that was stopped, each once": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-a")
			writtenIn(t, f, 3, "node-c")
		}, in: func(in *statelog.ReanchorInputs) {
			in.Abandoned, in.Followed = 3, &statelog.Followed{Opener: statelog.Opener{Generation: 2, Seq: 1, From: 1},
				Writer: "node-a", Rows: []statelog.ReanchoredRows{{Opened: 2, From: 1, Seq: 1}}, More: true, Unseen: true}
		},
			newest: 2, records: 1, writers: []string{"node-c"}, openerGone: 3},
		"an evicted node's, in a generation whose opener a trim took": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-x")
			f.log.forget(1)
		}, in: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Position, in.Trim = 2, 1, statelog.TrimmedAt{Known: true, Generation: 2}
		}, newest: 2, records: 1, writers: []string{"node-x"}, openerGone: 2, unstood: 2},
		"and in one whose opener a restore took": {write: func(t *testing.T, f *reanchorFixture) {
			openedBy(t, f, 2, "node-x")
			writtenIn(t, f, 2, "node-x")
			f.log.forget(1)
		}, in: func(in *statelog.ReanchorInputs) {
			in.FirstSeq, in.Position, in.Trim = 2, 1, statelog.TrimmedAt{Known: true, Generation: 1}
		}, evicted: 1},
		"a restored log asks by itself": {write: func(t *testing.T, f *reanchorFixture) { writtenIn(t, f, 2, "node-a") },
			in: func(in *statelog.ReanchorInputs) { in.Position = 9 }},
		"and so does one it re-anchors again": {write: func(t *testing.T, f *reanchorFixture) { writtenIn(t, f, 2, "node-a") },
			in: func(in *statelog.ReanchorInputs) { in.Diverged, in.Repeats = true, &statelog.Repeat{From: 1} }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			tc.write(t, f)
			in := skippingInputs(f)
			if tc.in != nil {
				tc.in(&in)
			}
			got, err := statelog.SkippedBy(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log, in, nodeXIsGone)
			if err != nil {
				t.Fatal(err)
			}
			newest := uint64(0)
			if got.Newest != nil {
				newest = got.Newest.Seq
			}
			if got.OpenerGone != tc.openerGone {
				t.Errorf("SkippedBy names generation %d as one whose opening record is gone, want %d", got.OpenerGone, tc.openerGone)
			}
			if got.Unstood != tc.unstood {
				t.Errorf("SkippedBy names generation %d as one this node may have stood in, want %d", got.Unstood, tc.unstood)
			}
			if newest != tc.newest || got.Records != tc.records || !slices.Equal(got.Writers, tc.writers) ||
				got.Evicted != tc.evicted || got.AtLeast {
				t.Errorf("SkippedBy = %+v (newest at %d), want the newest at %d, %d records by %v and %d of evicted nodes",
					got, newest, tc.newest, tc.records, tc.writers, tc.evicted)
			}
		})
	}
}

// A RECORD THAT CAN'T BE READ IS NOT "NOTHING LOST": it may be one of those, so there is no
// answer, not even below one that was found. Counting stops somewhere, and says so.
//
// Mutations: step over the one the broker lost; call a count that stopped the whole.
func TestAReanchorDoesNotGuessWhatItSkips(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	for range 3 {
		writtenIn(t, f, 2, "node-a")
	}
	f.log.forget(2)
	ask := func(f *reanchorFixture) (statelog.SkippedRecords, error) {
		return statelog.SkippedBy(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log,
			skippingInputs(f), nodeXIsGone)
	}
	var missing *statelog.MissingRecord
	if got, err := ask(f); !errors.As(err, &missing) || missing.Seq != 2 || !got.AtLeast || got.Records != 1 {
		t.Errorf("with record 2 lost SkippedBy = %+v (%v), want it stopped there, saying it counted no further", got, err)
	}

	f = newReanchorFixture(t)
	for range 2010 {
		writtenIn(t, f, 2, "node-a")
	}
	if got, err := ask(f); err != nil || !got.AtLeast || got.Records != 2001 || got.Newest.Seq != 2010 {
		t.Errorf("of 2010 records SkippedBy counts %d (at least: %v, %v), want at least 2001", got.Records, got.AtLeast, err)
	}
}

// WHAT LANDED SINCE THE COUNT IS COUNTED BY ITSELF, up to the record that opens the generation:
// what was asked about before isn't asked again.
//
// Mutations: count everything again; leave out the one right after the first count.
func TestAReanchorCountsWhatLandedSince(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	for range 3 {
		writtenIn(t, f, 2, "node-a")
	}
	in := skippingInputs(f)
	var err error
	if in.Skipped, err = statelog.SkippedBy(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true},
		f.log, in, nodeXIsGone); err != nil || in.Skipped.Records != 3 || in.Skipped.Through != 3 {
		t.Fatalf("SkippedBy = %+v (%v), want 3 records through 3", in.Skipped, err)
	}
	writtenIn(t, f, 2, "node-c")
	writtenIn(t, f, 2, "node-x")
	openedBy(t, f, 3, "node-a")
	for opened, want := range map[uint64][3]uint64{6: {4, 1, 1}, 4: {0, 0, 0}} {
		got, err := statelog.SkippedMeanwhile(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true},
			f.log, in, 3, opened, nodeXIsGone)
		newest := uint64(0)
		if got.Newest != nil {
			newest = got.Newest.Seq
		}
		if err != nil || newest != want[0] || uint64(got.Records) != want[1] || uint64(got.Evicted) != want[2] {
			t.Errorf("opened at %d SkippedMeanwhile = %+v (newest at %d, %v), want the newest at %d, %d records and %d of evicted nodes",
				opened, got, newest, err, want[0], want[1], want[2])
		}
	}
}

// WHAT LANDS MEANWHILE IS NAMED BEFORE IT IS GIVEN UP, also under the operator's word, which was given before it:
// the reanchor commits nothing, and the next one's question holds it. What this one gives up none of only moves
// its record on, past an evicted node's say.
//
// Mutations: take the word for what landed since; stop at whatever landed; try at the old end again; leave its newest record out.
func TestWhatLandsMeanwhileIsNamedBeforeItIsGivenUp(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		writer string
		stops  bool
	}{"a peer that counts": {"node-c", true}, "one that is evicted": {"node-x", false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReanchorFixture(t)
			seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
			for range 4 {
				writtenIn(t, f, 1, "node-b")
			}
			in := reanchorInputs()
			in.Position, in.Highest, in.Abandoned, in.Through = 4, 4, 2, []uint32{0}
			in.LastSeq, in.Skipped.Through = 4, 4
			deps, landed := f.deps(evictingProbe{}), 0
			deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
			deps.PeerGone = nodeXIsGone
			deps.Stream = landsBefore{landsAfter{f.log, func() {}}, func() {
				if landed++; landed <= 2 {
					writtenIn(t, f, 2, tc.writer)
				}
			}}
			guard := confirmed()
			guard.Discard = true
			plan, err := statelog.Reanchor(t.Context(), deps, in, guard)
			if tc.stops {
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "node-c wrote to") ||
					!strings.Contains(err.Error(), "nothing was committed") || f.log.seq != 5 {
					t.Fatalf("Reanchor = %+v (%v) on a log that ends at %d, want node-c's record named and nothing past it",
						plan, err, f.log.seq)
				}
				return
			}
			if err != nil || plan.Generation != 3 || plan.Discarded != nil || plan.VoidOfEvicted != 2 ||
				plan.NewestVoid == nil || plan.NewestVoid.Seq != 6 || !slices.Equal(plan.VoidWriters, []string{"node-x"}) ||
				f.log.seq != 7 {
				t.Fatalf("Reanchor = %+v (%v) on a log that ends at %d, want it open at 7 over two records of node-x's, the newest at 6",
					plan, err, f.log.seq)
			}
		})
	}
}

// READING AHEAD CHANGES NO ANSWER: a walk that has found its record says nothing of one below
// that it had read already, though that one is lost.
//
// Mutation: answer with the first fault of what was read together.
func TestAWalkThatFoundItsRecordAsksNothingOfThoseBelow(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	writtenIn(t, f, 2, "node-c")
	writtenIn(t, f, 2, "node-a")
	for range 3 {
		writtenIn(t, f, 2, "node-x")
	}
	f.log.forget(1)
	voids := statelog.RepeatVoids{From: 1, Opens: 3, Last: 5, Node: "node-b", Gone: nodeXIsGone}
	got, err := statelog.VoidedTail(t.Context(), probeDomain{}, specOf(probeDomain{}), probeGeneration{keeps: true}, f.log, voids)
	if err != nil || got == nil || got.Seq != 2 {
		t.Errorf("VoidedTail = %v (%v), want the record at 2, whatever is lost below it", got, err)
	}
}

// THE REFUSAL SAYS WHAT IS LOST AND NAMES THE WAY THAT LOSES NOTHING FIRST, and only the word
// goes past it, never the force flag. A peer that counts comes before it: its rows hold what
// this node's lack.
//
// Mutations: let the force flag go past it; ask before the peers; blame a replaced
// database for another node's records; give the evicted nodes' count
// where the counting stopped short.
func TestAReanchorThatSkipsRecordsAsksForTheWord(t *testing.T) {
	t.Parallel()
	in := skippingInputs(newReanchorFixture(t))
	in.LastSeq = 9
	in.Skipped = statelog.SkippedRecords{Records: 2001, AtLeast: true, Writers: []string{"node-a", "node-c"}, Evicted: 4,
		Newest: &statelog.TailRecord{Seq: 8, Kind: "task", Subject: "task.t-1", Writer: "node-a", StoredAt: in.StreamCreatedAt}}
	guard := statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Force: true}
	_, err := statelog.PermitReanchor(in, guard)
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Fatalf("PermitReanchor = %v, want it refused", err)
	}
	from := 0
	for _, says := range []string{`at least 2001 records by "node-a" and "node-c"`, "at sequence 8", "2026-01-02T03:04:05Z",
		"This node wrote there", "put that one back", "discard flag"} {
		at := strings.Index(err.Error()[from:], says)
		if at < 0 {
			t.Fatalf("the refusal says %q, want %q after what comes before it", err, says)
		}
		from += at
	}
	in.Skipped.Writers = []string{"node-c"}
	if _, err = statelog.PermitReanchor(in, guard); err == nil || strings.Contains(err.Error(), "database was replaced") ||
		!strings.Contains(err.Error(), "start it, and this node takes its snapshot") {
		t.Errorf("of node-c's alone PermitReanchor says %v, want node-c's own rows named, not a replaced database", err)
	}
	guard.Force, guard.Discard = false, true
	for least, evicted := range map[bool]int{true: 0, false: 4} {
		in.Skipped.AtLeast = least
		plan, err := statelog.PermitReanchor(in, guard)
		if err != nil || plan.Discarded == nil || plan.Discarded.Seq != 8 || plan.VoidOfEvicted != evicted {
			t.Errorf("on the word, counted short %v, PermitReanchor = %+v (%v), want the newest named and %d of evicted nodes",
				least, plan, err, evicted)
		}
	}
	guard.Discard = false
	in.ReanchoredPeers = []string{"node-c"}
	if _, err = statelog.PermitReanchor(in, guard); err == nil || strings.Contains(err.Error(), "discard flag") ||
		!strings.Contains(err.Error(), "node-c") {
		t.Errorf("with node-c re-anchored past it PermitReanchor = %v, want node-c named and no word asked for", err)
	}
}

// THE WORD FOR ONE GENERATION NAMES THE OWN ONE THAT GOES WITH IT: this node was evicted since its record, by one
// that a trimmed log can't place, so the run opens the next and gives up what its own earlier generation holds
// as well. The question that asks for the flag has it, since with the flag nobody is asked again.
//
// Mutation: ask about the generations below alone.
func TestTheWordForOneGenerationNamesTheOwnOneThatGoesWithIt(t *testing.T) {
	t.Parallel()
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 4}, keyedCreated)
	writtenIn(t, f, 0, "node-b")
	writtenIn(t, f, 1, "node-c")
	openedBy(t, f, 2, "node-a")
	writtenIn(t, f, 2, "node-a")
	f.log.put(probePrefix+".eviction.node-a", "gate-a", []byte(`{"writer":"node-e","evicts":true}`))
	f.log.forget(1)
	deps := f.deps(evictingProbe{})
	deps.PeerGone = nodeXIsGone
	deps.Evictions = func(context.Context) ([]statelog.EvictionRow, error) { return nil, nil }
	in := reanchorInputs()
	in.Position, in.Highest, in.Through = 4, 4, []uint32{0}
	in.FirstSeq, in.LastSeq, in.Trimmed, in.OwnOpened, in.Node = 2, 5, true, 2, "node-a"
	var err error
	if in.Skipped, err = statelog.SkippedBy(t.Context(), deps.Domain, deps.Spec, deps.Record, f.log, in, nodeXIsGone); err != nil ||
		in.Skipped.Newest == nil || in.Skipped.Newest.Seq != 2 {
		t.Fatalf("SkippedBy = %+v (%v), want node-c's record at 2 alone", in.Skipped, err)
	}
	guard := confirmed()
	guard.Force = true
	_, err = statelog.Reanchor(t.Context(), deps, in, guard)
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "discard flag") ||
		!strings.Contains(err.Error(), "at sequence 4,") || !strings.Contains(err.Error(), `by "node-a" and "node-c"`) {
		t.Fatalf("Reanchor = %v, want the newest of both generations named", err)
	}
	guard.Discard = true
	plan, err := statelog.Reanchor(t.Context(), deps, in, guard)
	if err != nil || plan.Generation != 3 || plan.Discarded == nil || plan.Discarded.Seq != 4 {
		t.Fatalf("on the word Reanchor = %+v (%v), want it into 3, without the record at 4", plan, err)
	}
}

// ROWS OLDER THAN THIS NODE'S OWN REANCHOR ARE TOLD SO, where the log is the one they are keyed
// to and nobody else is on it: the applier has stopped, so nothing "follows" it.
//
// TOLD TO START EMPTY on a trimmed log too, where an empty database goes on with the force flag and
// what the trim took is lost with the copy: that is said, or the last node would think it has no way.
//
// Mutations: answer that there is nothing to re-anchor and the applier follows the log; say nothing of
// what an empty database loses on a trimmed log.
func TestRowsOlderThanTheNodesOwnReanchorAreToldSo(t *testing.T) {
	t.Parallel()
	in := skippingInputs(newReanchorFixture(t))
	in.LastSeq, in.Abandoned, in.OwnOpened = 9, 0, 2
	_, _, err := in.Case()
	if err == nil || strings.Contains(err.Error(), "the applier follows it") {
		t.Fatalf("Case = %v, want the older rows named", err)
	}
	for _, says := range []string{"this node's own record that opened generation 2", "replaced by an older copy",
		"put the replaced database back", "start it empty"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("Case = %v, want %q in it", err, says)
		}
	}
	in.FirstSeq = 2
	if _, _, err = in.Case(); err == nil || !strings.Contains(err.Error(), "start it empty") ||
		!strings.Contains(err.Error(), "with the force flag") || !strings.Contains(err.Error(), "LOSES what the trim took below 2") ||
		!strings.Contains(err.Error(), "put the replaced database back") {
		t.Errorf("on a trimmed log Case = %v, want an empty database named as the way on, and what it costs", err)
	}
	in.ReanchoredPeers = []string{"node-c"}
	if which, at, passed := in.Case(); which != statelog.ReanchorPassed || at != 1 || passed != nil {
		t.Errorf("beside a peer that re-anchored it, on a log from 2, Case = %q at %d (%v), want the trim's, which the peers "+
			"are weighed over", which, at, passed)
	}
	in.FirstSeq = 1
	if _, _, err = in.Case(); err == nil || !strings.Contains(err.Error(), "Adopt its snapshot") ||
		!strings.Contains(err.Error(), "this node opened generation 2 itself") || !strings.Contains(err.Error(), "Or evict a peer") {
		t.Errorf("beside a peer that re-anchored it, Case = %v, want its snapshot named, whose generation it is, and an eviction", err)
	}
}

// ROWS THAT GO ON IN AN OPEN GENERATION MEET MORE PEERS than those at their own: one left between the
// two holds more than they do. Who stands in the open one, or above it, is past them, and one below it
// is not, unless nobody was ever seen in it: then it made nothing void.
//
// Mutations: weigh the peers at the rows' own generation alone; call a generation nobody was seen in
// the one that others are past them from.
func TestRowsThatGoOnInAnOpenGenerationMeetThePeersBelowIt(t *testing.T) {
	t.Parallel()
	in := statelog.ReanchorInputs{Generation: 1}
	beside := func() (at []uint32) {
		for gen := range uint32(6) {
			if in.Beside(gen) {
				at = append(at, gen)
			}
		}
		return at
	}
	if got := beside(); !slices.Equal(got, []uint32{1}) || in.Followed.PassesFrom() != 0 {
		t.Errorf("rows that follow nothing are weighed beside generations %v, passed from %d, want 1 and 0", got, in.Followed.PassesFrom())
	}
	in.Followed = &statelog.Followed{Opener: statelog.Opener{Generation: 4}}
	if got := beside(); !slices.Equal(got, []uint32{1, 2, 3}) || in.Followed.PassesFrom() != 4 {
		t.Errorf("rows that go on in 4 are weighed beside generations %v, passed from %d, want 1 to 3 and 4", got, in.Followed.PassesFrom())
	}
	in.Followed.Unseen = true
	if got := in.Followed.PassesFrom(); got != 0 {
		t.Errorf("a generation nobody was seen in passes these rows from %d, want 0", got)
	}
}

// AN EVICTED NODE'S GENERATION IS ABANDONED ONLY WHERE IT WAS THAT NODE'S: another that isn't
// evicted opened it, this one included, and an evicted one took its rows.
//
// Mutation: abandon it whoever opened it.
func TestAGenerationSomebodyElseOpenedIsNotAbandoned(t *testing.T) {
	t.Parallel()
	evicted := map[string]bool{"node-x": true, "node-y": true}
	for opener, want := range map[string]uint32{"node-a": 0, "node-c": 0, "node-x": 2, "node-y": 2, "": 2} {
		in := statelog.ReanchorInputs{Node: "node-a", Generation: 1}
		in.AbandonStood(2, map[uint32]string{2: opener}, evicted)
		if in.Abandoned != want {
			t.Errorf("opened by %q, node-x's generation 2 leaves %d abandoned, want %d", opener, in.Abandoned, want)
		}
	}
}
