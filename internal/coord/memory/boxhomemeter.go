package memory

import (
	"context"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the box home meter's shards --------------------------------------- //

// BoxHomeMeterShard is shard's value, the empty shard at version 0 where none
// is kept.
func (f *Fleet) BoxHomeMeterShard(_ context.Context, shard int) (coord.BoxHomeMeterShard, error) {
	empty := coord.BoxHomeMeterShard{Shard: shard}
	if err := empty.Validate(); err != nil {
		return coord.BoxHomeMeterShard{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.boxHomeMeter[shard]
	if !ok {
		return empty, nil
	}
	return s.Clone(), nil
}

// PutBoxHomeMeterShard writes s at the version it was read at (0 creates it),
// false where another write landed first.
func (f *Fleet) PutBoxHomeMeterShard(_ context.Context, s coord.BoxHomeMeterShard) (coord.BoxHomeMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxHomeMeterShard{}, false, err
	}
	if err := holdRecord(coord.BoxHomeMeterKey(s.Shard), s, coord.SmallValueBytes); err != nil {
		return coord.BoxHomeMeterShard{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.boxHomeMeter[s.Shard].Version != s.Version {
		return coord.BoxHomeMeterShard{}, false, nil
	}
	f.boxHomeMeterV++
	s = s.Clone()
	s.Version = f.boxHomeMeterV
	f.boxHomeMeter[s.Shard] = s
	return s.Clone(), true, nil
}
