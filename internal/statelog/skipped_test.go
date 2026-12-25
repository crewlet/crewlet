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

func nodeXIsGone(_ context.Context, node string, _ uint64) (bool, error) {
	return node == "node-x", nil
}

// WHAT A REANCHOR SKIPS IS COUNTED BY WHO LOSES IT: this node's own records and those of any
// other that counts, and apart from them the evicted ones', which nobody is asked about. A
// case that skips nothing, or asks by itself, reads none.
//
// Mutations: leave this node's own out; count an evicted node's with the others; count past
// this node's own opener; ask in the restored case as well.
func TestAReanchorCountsWhatItSkips(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		write   func(*testing.T, *reanchorFixture)
		in      func(*statelog.ReanchorInputs)
		newest  uint64
		records int
		writers []string
		evicted int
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
		"up to its own opener": {write: func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 2, "node-a")
			openedBy(t, f, 3, "node-a")
			writtenIn(t, f, 2, "node-c")
		}, newest: 1, records: 1, writers: []string{"node-a"}},
		"on a log built again, from its first generation": {write: func(t *testing.T, f *reanchorFixture) {
			writtenIn(t, f, 1, "node-a")
		}, in: func(in *statelog.ReanchorInputs) {
			in.KeyedTo = in.KeyedTo.Add(-time.Hour)
			in.Abandoned, in.OwnOpened = 0, 2
		},
			newest: 1, records: 1, writers: []string{"node-a"}},
		"none between": {write: func(t *testing.T, f *reanchorFixture) { writtenIn(t, f, 2, "node-a") },
			in: func(in *statelog.ReanchorInputs) { in.KeyedTo, in.Abandoned = time.Time{}, 0; in.Generation = 0 }},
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
	if got, err := ask(f); !errors.As(err, &missing) || missing.Seq != 2 {
		t.Errorf("with record 2 lost SkippedBy = %+v (%v), want it stopped there", got, err)
	}

	f = newReanchorFixture(t)
	for range 2010 {
		writtenIn(t, f, 2, "node-a")
	}
	if got, err := ask(f); err != nil || !got.AtLeast || got.Records != 2001 || got.Newest.Seq != 2010 {
		t.Errorf("of 2010 records SkippedBy counts %d (at least: %v, %v), want at least 2001", got.Records, got.AtLeast, err)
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

// ROWS OLDER THAN THIS NODE'S OWN REANCHOR ARE TOLD SO, where the log is the one they are keyed
// to and nobody else is on it: the applier has stopped, so nothing "follows" it.
//
// Mutation: answer that there is nothing to re-anchor and the applier follows the log.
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
	in.ReanchoredPeers = []string{"node-c"}
	if _, _, err = in.Case(); err == nil || !strings.Contains(err.Error(), "Adopt its snapshot") {
		t.Errorf("beside a peer that re-anchored it Case = %v, want its snapshot named", err)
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
