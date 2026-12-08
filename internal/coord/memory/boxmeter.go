package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the box meter's shards -------------------------------------------- //

// BoxMeterShard is shard's value, the empty shard at version 0 where none is
// kept.
func (f *Fleet) BoxMeterShard(_ context.Context, shard int) (coord.BoxMeterShard, error) {
	empty := coord.BoxMeterShard{Shard: shard}
	if err := empty.Validate(); err != nil {
		return coord.BoxMeterShard{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.boxMeter[shard]
	if !ok {
		return empty, nil
	}
	return s.Clone(), nil
}

// PutBoxMeterShard writes s at the version it was read at (0 creates it),
// false where another write landed first.
func (f *Fleet) PutBoxMeterShard(_ context.Context, s coord.BoxMeterShard) (coord.BoxMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxMeterShard{}, false, err
	}
	if err := holdRecord(coord.BoxMeterKey(s.Shard), s, coord.SmallValueBytes); err != nil {
		return coord.BoxMeterShard{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.boxMeter[s.Shard].Version != s.Version {
		return coord.BoxMeterShard{}, false, nil
	}
	f.boxMeterV++
	s = s.Clone()
	s.Version = f.boxMeterV
	f.boxMeter[s.Shard] = s
	return s.Clone(), true, nil
}
