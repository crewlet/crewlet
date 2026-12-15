package coord

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"time"
)

// The storage the company's kubernetes box homes hold, counted once by the
// fleet beside the box meter (ADR-0197): each home claim's size over its
// life, in [BoxHomeMeterShards] fixed shards of the positions register. A
// claim is filed in its shard while it exists and for [BoxMeterRetention]
// after it is gone, then folded into the shard's folded figure in the same
// write, so a shard's sum never falls. A home outlives its pod, kept for its
// conversation's next turn, so the box meter's pod time does not count it.

// BoxHomeMeters keeps the box home meter's shards.
type BoxHomeMeters interface {
	// BoxHomeMeterShard is shard's value, the empty shard at version 0
	// where none is kept.
	BoxHomeMeterShard(ctx context.Context, shard int) (BoxHomeMeterShard, error)
	// PutBoxHomeMeterShard writes s at the version it was read at (0
	// creates it), false where another write landed first.
	PutBoxHomeMeterShard(ctx context.Context, s BoxHomeMeterShard) (BoxHomeMeterShard, bool, error)
}

// BoxHomeMeterEntry is one home claim's figure, the storage it held in
// GiB-seconds, and when the meter first found the claim gone.
//
// WHOLE GiB-SECONDS, SO NO TOTAL EVER SATURATES: 2^63 of them hold 2.85
// million homes at `home_bytes`' 1 TiB ceiling for a century, 800 times the
// [MaxBoxHomeMeterHomes] × [BoxHomeMeterShards] the meter files at once, where
// MiB-milliseconds would saturate with 100 TiB held for 2.8 years. Each
// home's figure is rounded down once, from its bytes, losing under one
// GiB-second of a home of at least 1 GiB that lived at least one pass.
type BoxHomeMeterEntry struct {
	UID            string    `json:"uid"`
	HomeGiBSeconds int64     `json:"home_gib_s,omitempty"`
	Gone           time.Time `json:"gone,omitzero"`
}

// BoxHomeMeterShard is one shard: the folded figure of the homes gone past
// the retention, the homes still filed, and the API server's time of the
// claim list of the last meter pass that changed it.
type BoxHomeMeterShard struct {
	Shard        int                 `json:"shard"`
	FoldedGiBSec int64               `json:"folded_gib_s,omitempty"`
	Homes        []BoxHomeMeterEntry `json:"homes,omitempty"`
	Passed       time.Time           `json:"passed,omitzero"`

	// Version is the store's version of the shard as it was read, 0 for
	// one not kept. Not on the wire.
	Version uint64 `json:"-"`
}

const (
	// BoxHomeMeterShards is how many shards the homes are filed across: the
	// box meter's count, so a pass reads as many keys for each. A fleet
	// keeps a home per running box and per conversation kept for its next
	// turn, up to a week; see [MaxBoxHomeMeterHomes] for the size it holds.
	BoxHomeMeterShards = 32
	// MaxBoxHomeMeterHomes is how many homes one shard files, its widest
	// (147 bytes a home, 16,230 in all) within [SmallValueBytes]. Homes hash to shards
	// unevenly: simulated, some shard is full 0.3% of the time at 2,400
	// homes, live and retained, of the 3,488, and 11% at 2,700. 2,400 homes
	// of the default 10 GiB are 23 TiB, past any boxes quota seen.
	MaxBoxHomeMeterHomes = 109
	// BoxHomeMeterClass is the key class the shards are filed under.
	BoxHomeMeterClass = "box_home_meter"
)

// Stale is whether a pass that read the claims at read is too old to file a
// home in s or mark one gone: half the retention older than the last pass
// that changed s, as [BoxMeterShard.Stale] judges a pod list. It may still
// raise the homes s files.
func (s BoxHomeMeterShard) Stale(read time.Time) bool {
	return s.Passed.Sub(read) >= BoxMeterRetention/2
}

// ErrBoxHomeMeterShardFull refuses a home a full shard has no room to file.
var ErrBoxHomeMeterShardFull = errors.New("coord: the box home meter's shard files no more homes")

// BoxHomeMeterKey is shard's key.
func BoxHomeMeterKey(shard int) string { return BoxHomeMeterEntryKey(strconv.Itoa(shard)) }

// BoxHomeMeterEntryKey spells the key of the shard an entry (its number)
// names.
func BoxHomeMeterEntryKey(entry string) string { return DocumentKey(BoxHomeMeterClass, entry) }

// BoxHomeMeterEntryOf names the shard number a key holds, false for any other
// key.
func BoxHomeMeterEntryOf(key string) (string, bool) {
	entry, ok := serverOf(BoxHomeMeterClass, key)
	if !ok {
		return "", false
	}
	shard, err := strconv.Atoi(entry)
	return entry, err == nil && shard >= 0 && shard < BoxHomeMeterShards && strconv.Itoa(shard) == entry
}

// BoxHomeMeterShardOf is the shard a claim's UID is filed in.
func BoxHomeMeterShardOf(uid string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(uid))
	return int(h.Sum32() % BoxHomeMeterShards)
}

// Validate reports why a shard cannot be kept.
func (s BoxHomeMeterShard) Validate() error {
	switch {
	case s.Shard < 0 || s.Shard >= BoxHomeMeterShards:
		return fmt.Errorf("coord: box home meter shard %d is not one of the %d", s.Shard, BoxHomeMeterShards)
	case len(s.Homes) > MaxBoxHomeMeterHomes:
		return fmt.Errorf("coord: a box home meter shard files at most %d homes, and this one %d",
			MaxBoxHomeMeterHomes, len(s.Homes))
	case s.FoldedGiBSec < 0:
		return errors.New("coord: a box home meter's figures are never negative")
	}
	seen := make(map[string]bool, len(s.Homes))
	for _, h := range s.Homes {
		switch {
		case !boxUIDSpelled(h.UID):
			return fmt.Errorf("coord: a box home meter entry names its claim's UID, 1 to %d lowercase "+
				"letters, digits or '-'", MaxBoxMeterUID)
		case seen[h.UID]:
			return fmt.Errorf("coord: home %s is filed twice", h.UID)
		case BoxHomeMeterShardOf(h.UID) != s.Shard:
			return fmt.Errorf("coord: home %s is filed in shard %d, not its own", h.UID, s.Shard)
		case h.HomeGiBSeconds < 0:
			return errors.New("coord: a box home meter's figures are never negative")
		}
		seen[h.UID] = true
	}
	return nil
}

// Sum is every home's figure the shard holds, folded and filed.
func (s BoxHomeMeterShard) Sum() int64 {
	sum := s.FoldedGiBSec
	for _, h := range s.Homes {
		sum = addHeld(sum, h.HomeGiBSeconds)
	}
	return sum
}

// Clone is s with its homes copied.
func (s BoxHomeMeterShard) Clone() BoxHomeMeterShard {
	s.Homes = slices.Clone(s.Homes)
	return s
}

// Find is the entry of the home uid, nil where the shard files none.
func (s *BoxHomeMeterShard) Find(uid string) *BoxHomeMeterEntry {
	if i := slices.IndexFunc(s.Homes, func(h BoxHomeMeterEntry) bool { return h.UID == uid }); i >= 0 {
		return &s.Homes[i]
	}
	return nil
}

// Entry is the entry of the home uid, filed where the shard holds none and
// has room, [ErrBoxHomeMeterShardFull] where it has none. A gone home is never
// folded to make room, as [BoxMeterShard.Entry] says why. The pointer holds
// until the shard's homes next change.
func (s *BoxHomeMeterShard) Entry(uid string) (*BoxHomeMeterEntry, error) {
	if e := s.Find(uid); e != nil {
		return e, nil
	}
	if len(s.Homes) >= MaxBoxHomeMeterHomes {
		return nil, ErrBoxHomeMeterShardFull
	}
	s.Homes = append(s.Homes, BoxHomeMeterEntry{UID: uid})
	return &s.Homes[len(s.Homes)-1], nil
}

// Settle marks every filed home whose claim is not in present gone as of now,
// and folds each gone for [BoxMeterRetention], reporting whether anything
// moved.
func (s *BoxHomeMeterShard) Settle(present map[string]bool, now time.Time) bool {
	moved := false
	for i := range s.Homes {
		h := &s.Homes[i]
		switch {
		case present[h.UID] && !h.Gone.IsZero():
			h.Gone, moved = time.Time{}, true
		case !present[h.UID] && h.Gone.IsZero():
			h.Gone, moved = now, true
		}
	}
	before := len(s.Homes)
	s.Homes = slices.DeleteFunc(s.Homes, func(h BoxHomeMeterEntry) bool {
		if h.Gone.IsZero() || now.Sub(h.Gone) < BoxMeterRetention {
			return false
		}
		s.FoldedGiBSec = addHeld(s.FoldedGiBSec, h.HomeGiBSeconds)
		return true
	})
	return moved || len(s.Homes) != before
}

// ChangeBoxHomeMeterShard applies change to shard as kept and writes it at the
// version it read, again on a lost race; a change that reports false writes
// nothing.
func ChangeBoxHomeMeterShard(ctx context.Context, m BoxHomeMeters, shard int,
	change func(*BoxHomeMeterShard) (bool, error)) error {
	for range boxMeterAttempts {
		s, err := m.BoxHomeMeterShard(ctx, shard)
		if err != nil {
			return err
		}
		changed, err := change(&s)
		if err != nil || !changed {
			return err
		}
		if _, landed, err := m.PutBoxHomeMeterShard(ctx, s); err != nil || landed {
			return err
		}
	}
	return fmt.Errorf("%w: the box home meter's shard %d moved under every attempt to change it",
		ErrUnavailable, shard)
}

// BoxHomeMeterTotal is every shard's sum in GiB-seconds: every home's figure,
// read shard by shard.
func BoxHomeMeterTotal(ctx context.Context, m BoxHomeMeters) (int64, error) {
	var total int64
	for shard := range BoxHomeMeterShards {
		s, err := m.BoxHomeMeterShard(ctx, shard)
		if err != nil {
			return 0, err
		}
		total = addHeld(total, s.Sum())
	}
	return total, nil
}
