package kv

import (
	"context"
	"strconv"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the box home meter's shards --------------------------------------- //

// boxHomeMeterClass is the box home meter's shards, one entry per shard
// number.
var boxHomeMeterClass = entryClass[coord.BoxHomeMeterShard]{
	name:   "the box home meter",
	filter: coord.DocumentFilter(coord.BoxHomeMeterClass),
	key:    coord.BoxHomeMeterEntryKey,
	entry:  coord.BoxHomeMeterEntryOf,
	stored: func(s coord.BoxHomeMeterShard, entry string, version uint64) coord.BoxHomeMeterShard {
		s.Shard, _ = strconv.Atoi(entry)
		s.Version = version
		s.Passed = s.Passed.UTC()
		for i := range s.Homes {
			s.Homes[i].Gone = s.Homes[i].Gone.UTC()
		}
		return s
	},
}

// BoxHomeMeterShard is shard's value, the empty shard at version 0 where none
// is kept: read from the stream leader, so no read answers less than a write
// already acknowledged.
func (f *FleetStore) BoxHomeMeterShard(ctx context.Context, shard int) (coord.BoxHomeMeterShard, error) {
	empty := coord.BoxHomeMeterShard{Shard: shard}
	if err := empty.Validate(); err != nil {
		return coord.BoxHomeMeterShard{}, err
	}
	s, found, err := boxHomeMeterClass.read(ctx, f, strconv.Itoa(shard))
	switch {
	case err != nil:
		return coord.BoxHomeMeterShard{}, err
	case !found:
		return empty, nil
	}
	return s, nil
}

// PutBoxHomeMeterShard writes s at the version it was read at (0 creates it),
// false where another write landed first.
func (f *FleetStore) PutBoxHomeMeterShard(ctx context.Context, s coord.BoxHomeMeterShard) (coord.BoxHomeMeterShard, bool, error) {
	if err := s.Validate(); err != nil {
		return coord.BoxHomeMeterShard{}, false, err
	}
	entry := strconv.Itoa(s.Shard)
	if s.Version == 0 {
		return boxHomeMeterClass.create(ctx, f, entry, s)
	}
	return boxHomeMeterClass.update(ctx, f, entry, s, s.Version)
}
