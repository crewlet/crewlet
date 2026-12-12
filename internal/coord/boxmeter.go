package coord

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"time"
)

// What the company's kubernetes boxes used, counted once by the fleet
// (ADR-0197): box time, and CPU and memory above the default box size, as
// cumulative figures in [BoxMeterShards] fixed shards of the positions
// register. A box is filed in its pod's shard while its pod lives and for
// [BoxMeterRetention] after it is gone; it is then folded into the shard's
// folded figures in the same write, so a shard's sum never falls.

// BoxMeters keeps the box meter's shards.
type BoxMeters interface {
	// BoxMeterShard is shard's value, the empty shard at version 0 where
	// none is kept.
	BoxMeterShard(ctx context.Context, shard int) (BoxMeterShard, error)
	// PutBoxMeterShard writes s at the version it was read at (0 creates
	// it), false where another write landed first.
	PutBoxMeterShard(ctx context.Context, s BoxMeterShard) (BoxMeterShard, bool, error)
}

// BoxMeterFigures are what boxes used: box time in milliseconds, CPU above the
// default box size in millicore-milliseconds, and memory above it in
// MiB-milliseconds.
type BoxMeterFigures struct {
	BoxMS       int64 `json:"box_ms,omitempty"`
	CPUMilliMS  int64 `json:"cpu_milli_ms,omitempty"`
	MemoryMiBMS int64 `json:"memory_mib_ms,omitempty"`
}

// Plus is f and o summed, each figure held at the largest int64.
func (f BoxMeterFigures) Plus(o BoxMeterFigures) BoxMeterFigures {
	return BoxMeterFigures{BoxMS: addHeld(f.BoxMS, o.BoxMS), CPUMilliMS: addHeld(f.CPUMilliMS, o.CPUMilliMS),
		MemoryMiBMS: addHeld(f.MemoryMiBMS, o.MemoryMiBMS)}
}

func addHeld(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (f BoxMeterFigures) negative() bool { return f.BoxMS < 0 || f.CPUMilliMS < 0 || f.MemoryMiBMS < 0 }

// BoxMeterEntry is one box's figures, the most any one resource metrics sample
// said it used (what its seat's next boxes are sized from once it ends,
// ADR-0194), the instant of the last sample charged to it, and when the meter
// first found its pod gone.
type BoxMeterEntry struct {
	UID string `json:"uid"`
	BoxMeterFigures
	PeakCPUMillicores int64     `json:"peak_cpu_millicores,omitempty"`
	PeakMemoryMiB     int64     `json:"peak_memory_mib,omitempty"`
	Sampled           time.Time `json:"sampled,omitzero"`
	Gone              time.Time `json:"gone,omitzero"`
}

// Peak is the most the box was seen to use, as a seat's record keeps it.
func (e BoxMeterEntry) Peak() BoxUse {
	return BoxUse{CPUMillicores: e.PeakCPUMillicores, MemoryMiB: e.PeakMemoryMiB}
}

func (e BoxMeterEntry) negative() bool {
	return e.BoxMeterFigures.negative() || e.PeakCPUMillicores < 0 || e.PeakMemoryMiB < 0
}

// BoxMeterShard is one shard: the folded figures of the boxes gone past the
// retention, the boxes still filed, and the API server's time of the pod
// list of the last meter pass that changed it.
type BoxMeterShard struct {
	Shard  int             `json:"shard"`
	Folded BoxMeterFigures `json:"folded,omitzero"`
	Boxes  []BoxMeterEntry `json:"boxes,omitempty"`
	Passed time.Time       `json:"passed,omitzero"`

	// Version is the store's version of the shard as it was read, 0 for
	// one not kept. Not on the wire.
	Version uint64 `json:"-"`
}

const (
	// BoxMeterShards is how many shards the boxes are filed across.
	BoxMeterShards = 32
	// MaxBoxMeterBoxes is how many boxes one shard files, its widest within
	// [SmallValueBytes]. Boxes hash to shards unevenly, so some shard is
	// likely full from about 850 boxes, live and retained, of the 1,376.
	MaxBoxMeterBoxes = 43
	// MaxBoxMeterUID bounds a pod's UID, which Kubernetes issues as a UUID.
	MaxBoxMeterUID = 64
	// BoxMeterRetention is how long a gone box stays filed before it is
	// folded, never sooner: longer than any node takes from reading a pod to
	// marking its end, so a late mark raises the box's own entry rather than
	// filing the box again.
	BoxMeterRetention = 5 * time.Minute
)

// Stale is whether a pass or a count that read the pods at read is too old to
// file a box in s or mark one gone: half the retention older than the last
// pass that changed s. It may still raise the boxes s files.
func (s BoxMeterShard) Stale(read time.Time) bool {
	return s.Passed.Sub(read) >= BoxMeterRetention/2
}

// ErrBoxMeterShardFull refuses a box a full shard has no room to file.
var ErrBoxMeterShardFull = errors.New("coord: the box meter's shard files no more boxes")

// BoxMeterClass is the key class the shards are filed under.
const BoxMeterClass = "box_meter"

// BoxMeterKey is shard's key.
func BoxMeterKey(shard int) string { return BoxMeterEntryKey(strconv.Itoa(shard)) }

// BoxMeterEntryKey spells the key of the shard an entry (its number) names.
func BoxMeterEntryKey(entry string) string { return DocumentKey(BoxMeterClass, entry) }

// BoxMeterEntryOf names the shard number a key holds, false for any other key.
func BoxMeterEntryOf(key string) (string, bool) {
	entry, ok := serverOf(BoxMeterClass, key)
	if !ok {
		return "", false
	}
	shard, err := strconv.Atoi(entry)
	return entry, err == nil && shard >= 0 && shard < BoxMeterShards && strconv.Itoa(shard) == entry
}

// BoxMeterShardOf is the shard a pod's UID is filed in.
func BoxMeterShardOf(uid string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(uid))
	return int(h.Sum32() % BoxMeterShards)
}

// Validate reports why a shard cannot be kept.
func (s BoxMeterShard) Validate() error {
	switch {
	case s.Shard < 0 || s.Shard >= BoxMeterShards:
		return fmt.Errorf("coord: box meter shard %d is not one of the %d", s.Shard, BoxMeterShards)
	case len(s.Boxes) > MaxBoxMeterBoxes:
		return fmt.Errorf("coord: a box meter shard files at most %d boxes, and this one %d", MaxBoxMeterBoxes,
			len(s.Boxes))
	case s.Folded.negative():
		return errors.New("coord: a box meter's figures are never negative")
	}
	seen := make(map[string]bool, len(s.Boxes))
	for _, b := range s.Boxes {
		switch {
		case !boxUIDSpelled(b.UID):
			return fmt.Errorf("coord: a box meter entry names its pod's UID, 1 to %d lowercase letters, "+
				"digits or '-'", MaxBoxMeterUID)
		case seen[b.UID]:
			return fmt.Errorf("coord: box %s is filed twice", b.UID)
		case BoxMeterShardOf(b.UID) != s.Shard:
			return fmt.Errorf("coord: box %s is filed in shard %d, not its own", b.UID, s.Shard)
		case b.negative():
			return errors.New("coord: a box meter's figures are never negative")
		}
		seen[b.UID] = true
	}
	return nil
}

// boxUIDSpelled reports a UID of 1 to [MaxBoxMeterUID] lowercase letters,
// digits and hyphens, as Kubernetes spells one.
func boxUIDSpelled(uid string) bool {
	if uid == "" || len(uid) > MaxBoxMeterUID {
		return false
	}
	for i := 0; i < len(uid); i++ {
		if c := uid[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// Sum is every box's figures the shard holds, folded and filed.
func (s BoxMeterShard) Sum() BoxMeterFigures {
	sum := s.Folded
	for _, b := range s.Boxes {
		sum = sum.Plus(b.BoxMeterFigures)
	}
	return sum
}

// Clone is s with its boxes copied.
func (s BoxMeterShard) Clone() BoxMeterShard {
	s.Boxes = slices.Clone(s.Boxes)
	return s
}

// Find is the entry of the box uid, nil where the shard files none.
func (s *BoxMeterShard) Find(uid string) *BoxMeterEntry {
	if i := slices.IndexFunc(s.Boxes, func(b BoxMeterEntry) bool { return b.UID == uid }); i >= 0 {
		return &s.Boxes[i]
	}
	return nil
}

// Entry is the entry of the box uid, filed where the shard holds none and has
// room, [ErrBoxMeterShardFull] where it has none. A gone box is never folded
// to make room: one folded early could be filed again by a pass that read
// its pod before it went. The pointer holds until the shard's boxes next
// change.
func (s *BoxMeterShard) Entry(uid string) (*BoxMeterEntry, error) {
	if e := s.Find(uid); e != nil {
		return e, nil
	}
	if len(s.Boxes) >= MaxBoxMeterBoxes {
		return nil, ErrBoxMeterShardFull
	}
	s.Boxes = append(s.Boxes, BoxMeterEntry{UID: uid})
	return &s.Boxes[len(s.Boxes)-1], nil
}

// Settle marks every filed box whose pod is not in present gone as of now, and
// folds each gone for [BoxMeterRetention], reporting whether anything moved.
func (s *BoxMeterShard) Settle(present map[string]bool, now time.Time) bool {
	moved := false
	for i := range s.Boxes {
		b := &s.Boxes[i]
		switch {
		case present[b.UID] && !b.Gone.IsZero():
			b.Gone, moved = time.Time{}, true
		case !present[b.UID] && b.Gone.IsZero():
			b.Gone, moved = now, true
		}
	}
	before := len(s.Boxes)
	s.Boxes = slices.DeleteFunc(s.Boxes, func(b BoxMeterEntry) bool {
		if b.Gone.IsZero() || now.Sub(b.Gone) < BoxMeterRetention {
			return false
		}
		s.Folded = s.Folded.Plus(b.BoxMeterFigures)
		return true
	})
	return moved || len(s.Boxes) != before
}

// boxMeterAttempts bounds one change's compare-and-set: the meter and the
// nodes marking their boxes' ends are the only writers, a few a second.
const boxMeterAttempts = 8

// ChangeBoxMeterShard applies change to shard as kept and writes it at the
// version it read, again on a lost race; a change that reports false writes
// nothing.
func ChangeBoxMeterShard(ctx context.Context, m BoxMeters, shard int, change func(*BoxMeterShard) (bool, error)) error {
	for range boxMeterAttempts {
		s, err := m.BoxMeterShard(ctx, shard)
		if err != nil {
			return err
		}
		changed, err := change(&s)
		if err != nil || !changed {
			return err
		}
		if _, landed, err := m.PutBoxMeterShard(ctx, s); err != nil || landed {
			return err
		}
	}
	return fmt.Errorf("%w: the box meter's shard %d moved under every attempt to change it", ErrUnavailable, shard)
}

// BoxMeterTotals is every shard's sum: every box's figures, read shard by
// shard.
func BoxMeterTotals(ctx context.Context, m BoxMeters) (BoxMeterFigures, error) {
	var total BoxMeterFigures
	for shard := range BoxMeterShards {
		s, err := m.BoxMeterShard(ctx, shard)
		if err != nil {
			return BoxMeterFigures{}, err
		}
		total = total.Plus(s.Sum())
	}
	return total, nil
}
