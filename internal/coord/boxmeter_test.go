package coord_test

import (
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

// A FULL SHARD FOLDS ITS GONE BOXES EARLY to file a new one, and refuses it
// only where every box it files is live.
func TestAFullShardFoldsGoneBoxesEarlyThenRefuses(t *testing.T) {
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
	if _, err := s.Entry(uidIn(9, coord.MaxBoxMeterBoxes)); err != nil {
		t.Fatalf("a full shard with a gone box refused a new one: %v", err)
	}
	if s.Folded.BoxMS != 1 || s.Sum() != sum {
		t.Fatalf("the early fold lost figures: %+v", s.Folded)
	}
	if _, err := s.Entry(uidIn(9, coord.MaxBoxMeterBoxes+1)); !errors.Is(err, coord.ErrBoxMeterShardFull) {
		t.Fatalf("a shard of live boxes answered %v; want it full", err)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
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
