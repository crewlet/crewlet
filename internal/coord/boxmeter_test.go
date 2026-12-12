package coord_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// uidIn is the i-th UID that files in shard.
func uidIn(shard, i int) string {
	for n := 0; ; n++ {
		uid := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		if coord.BoxMeterShardOf(uid) != shard {
			continue
		}
		if i == 0 {
			return uid
		}
		i--
	}
}

// A GONE BOX STAYS FILED FOR THE RETENTION, so a late mark of its end raises
// its own entry, and is then folded in the same write: the shard's sum never
// falls, and a box seen again before it is folded is not gone.
//
// Mutation: fold a box the moment it is gone, or drop it without adding it to
// the folded figures, and this fails.
func TestAGoneBoxIsFoldedAfterTheRetentionAndTheSumNeverFalls(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := coord.BoxMeterShard{Shard: 2}
	a, b := uidIn(2, 0), uidIn(2, 1)
	for uid, ms := range map[string]int64{a: 4000, b: 9000} {
		e, err := s.Entry(uid)
		if err != nil {
			t.Fatal(err)
		}
		e.BoxMS = ms
	}
	sum := s.Sum()
	if !s.Settle(map[string]bool{b: true}, now) {
		t.Fatal("a box missing from the pods moved nothing")
	}
	if len(s.Boxes) != 2 || s.Sum() != sum {
		t.Fatalf("a box gone for no time was folded or lost: %+v", s)
	}
	e, _ := s.Entry(a)
	e.BoxMS = 5000 // a late mark of its end
	sum = s.Sum()
	if s.Settle(map[string]bool{b: true}, now.Add(coord.BoxMeterRetention-time.Second)) {
		t.Fatal("a box gone for less than the retention moved")
	}
	if !s.Settle(map[string]bool{b: true}, now.Add(coord.BoxMeterRetention)) {
		t.Fatal("a box gone for the retention was not folded")
	}
	if len(s.Boxes) != 1 || s.Boxes[0].UID != b || s.Folded.BoxMS != 5000 || s.Sum() != sum {
		t.Fatalf("after the fold the shard is %+v; want b filed and a's 5000 ms folded", s)
	}
	if !s.Settle(map[string]bool{}, now) || s.Boxes[0].Gone.IsZero() {
		t.Fatal("b's absence was not marked")
	}
	if !s.Settle(map[string]bool{b: true}, now.Add(time.Minute)) || !s.Boxes[0].Gone.IsZero() {
		t.Fatal("b seen again stays marked gone")
	}
}

// A FULL SHARD NEVER FOLDS A BOX EARLY: it refuses a new box while every box
// it files is live or gone for less than the retention, and files it once a
// gone box is folded.
//
// Mutation: fold a gone box to make room, or fold one before the retention,
// and this fails.
func TestAFullShardNeverFoldsABoxEarly(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := coord.BoxMeterShard{Shard: 9}
	present := map[string]bool{}
	for i := range coord.MaxBoxMeterBoxes {
		e, err := s.Entry(uidIn(9, i))
		if err != nil {
			t.Fatal(err)
		}
		e.BoxMS = 1
		present[uidIn(9, i)] = i > 0
	}
	s.Settle(present, now)
	sum := s.Sum()
	if _, err := s.Entry(uidIn(9, coord.MaxBoxMeterBoxes)); !errors.Is(err, coord.ErrBoxMeterShardFull) {
		t.Fatalf("a full shard with a box gone just now answered %v; want it full", err)
	}
	s.Settle(present, now.Add(coord.BoxMeterRetention-time.Second))
	if s.Folded.BoxMS != 0 || len(s.Boxes) != coord.MaxBoxMeterBoxes {
		t.Fatalf("a box gone for less than the retention was folded: %+v", s.Folded)
	}
	s.Settle(present, now.Add(coord.BoxMeterRetention))
	if _, err := s.Entry(uidIn(9, coord.MaxBoxMeterBoxes)); err != nil {
		t.Fatalf("a shard with a box folded refused a new one: %v", err)
	}
	if s.Folded.BoxMS != 1 || s.Sum() != sum {
		t.Fatalf("the fold lost figures: %+v", s.Folded)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A PASS OR COUNT IS STALE half the retention older than the last pass that
// changed the shard, and never on a shard no pass changed.
func TestAReadingIsStaleHalfTheRetentionBeforeTheLastPass(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if (coord.BoxMeterShard{}).Stale(now) {
		t.Fatal("a shard no pass changed calls a reading stale")
	}
	s := coord.BoxMeterShard{Passed: now}
	for _, tc := range []struct {
		from  time.Duration
		stale bool
	}{
		{time.Second, false},
		{-time.Second, false},
		{-coord.BoxMeterRetention/2 + time.Second, false},
		{-coord.BoxMeterRetention / 2, true},
	} {
		if got := s.Stale(now.Add(tc.from)); got != tc.stale {
			t.Errorf("a reading %s from the last pass: stale %v, want %v", tc.from, got, tc.stale)
		}
	}
}

// FIGURES ARE HELD AT THE LARGEST INT64 rather than wrapping below zero.
func TestBoxMeterFiguresAreHeldAtTheLargest(t *testing.T) {
	t.Parallel()
	got := coord.BoxMeterFigures{BoxMS: math.MaxInt64 - 1}.Plus(coord.BoxMeterFigures{BoxMS: 5, CPUMilliMS: 3})
	if got.BoxMS != math.MaxInt64 || got.CPUMilliMS != 3 {
		t.Fatalf("Plus = %+v", got)
	}
}

// A BOX'S PEAK IS NEVER NEGATIVE: the store refuses a shard whose entry says
// a box used less than nothing, as it refuses a negative figure, so no seat is
// sized from one.
//
// Mutation: drop the peaks from the entry's negative check, and this fails.
func TestABoxMeterEntrysPeakIsNeverNegative(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]coord.BoxMeterEntry{
		"cpu":    {UID: uidIn(3, 0), PeakCPUMillicores: -1},
		"memory": {UID: uidIn(3, 0), PeakMemoryMiB: -1},
	} {
		s := coord.BoxMeterShard{Shard: 3, Boxes: []coord.BoxMeterEntry{e}}
		if err := s.Validate(); err == nil {
			t.Errorf("a negative %s peak was kept", name)
		}
	}
	held := coord.BoxMeterEntry{UID: uidIn(3, 0), PeakCPUMillicores: 250, PeakMemoryMiB: 900}
	if got := held.Peak(); got.CPUMillicores != 250 || got.MemoryMiB != 900 {
		t.Fatalf("Peak = %+v", got)
	}
}

// THE WIDEST SHARD FITS A SMALL VALUE: every box filed with the longest UID,
// the largest figures and both instants, beside the folded figures and the
// last pass.
//
// Mutation: widen a shard or an entry past what [coord.SmallValueBytes] holds,
// and this fails.
func TestTheWidestBoxMeterShardFitsASmallValue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 6, 12, 0, 0, 123456789, time.FixedZone("far", -11*3600-59*60))
	largest := coord.BoxMeterFigures{BoxMS: math.MaxInt64, CPUMilliMS: math.MaxInt64, MemoryMiBMS: math.MaxInt64}
	s := coord.BoxMeterShard{Shard: coord.BoxMeterShards - 1, Folded: largest, Passed: at}
	for i := 0; len(s.Boxes) < coord.MaxBoxMeterBoxes; i++ {
		uid := fmt.Sprintf("%064d", i)
		if coord.BoxMeterShardOf(uid) != s.Shard {
			continue
		}
		s.Boxes = append(s.Boxes, coord.BoxMeterEntry{UID: uid, BoxMeterFigures: largest,
			PeakCPUMillicores: math.MaxInt64, PeakMemoryMiB: math.MaxInt64, Sampled: at, Gone: at})
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > coord.SmallValueBytes {
		t.Fatalf("the widest shard is %d bytes, past the %d a small value holds", len(raw), coord.SmallValueBytes)
	}
	t.Logf("the widest shard is %d of %d bytes", len(raw), coord.SmallValueBytes)
}
