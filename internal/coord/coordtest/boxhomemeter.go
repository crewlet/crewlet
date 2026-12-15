package coordtest

import (
	"fmt"
	"math"

	"github.com/crewlet/crewlet/internal/coord"
)

var boxHomeMeterCases = []fleetCase{
	{name: "a box home meter shard is written at the version it was read, and a lost race writes nothing", fn: func(h *fleetHarness) {
		uid := homeUIDIn(3, 0)
		s, err := h.f.BoxHomeMeterShard(h.ctx, 3)
		if err != nil || s.Shard != 3 || s.Version != 0 || len(s.Homes) != 0 {
			h.t.Fatalf("an unwritten shard read %+v, %v; want shard 3, empty, at version 0", s, err)
		}
		s.Homes = []coord.BoxHomeMeterEntry{{UID: uid, HomeGiBSeconds: 1500}}
		s.Passed = h.now()
		written, landed, err := h.f.PutBoxHomeMeterShard(h.ctx, s)
		if err != nil || !landed || written.Version == 0 {
			h.t.Fatalf("creating the shard answered %+v, %t, %v", written, landed, err)
		}
		if _, landed, err = h.f.PutBoxHomeMeterShard(h.ctx, s); err != nil || landed {
			h.t.Fatalf("a second create at version 0 answered %t, %v; want a lost race", landed, err)
		}
		next := written.Clone()
		next.Homes[0].HomeGiBSeconds = 3000
		if _, landed, err = h.f.PutBoxHomeMeterShard(h.ctx, next); err != nil || !landed {
			h.t.Fatalf("an update at the read version answered %t, %v", landed, err)
		}
		if _, landed, err = h.f.PutBoxHomeMeterShard(h.ctx, next); err != nil || landed {
			h.t.Fatalf("an update at a superseded version answered %t, %v; want a lost race", landed, err)
		}
		got, err := h.f.BoxHomeMeterShard(h.ctx, 3)
		if err != nil || len(got.Homes) != 1 || got.Homes[0].HomeGiBSeconds != 3000 || !got.Passed.Equal(h.now()) {
			h.t.Fatalf("the shard read back %+v, %v", got, err)
		}
		if other, err := h.f.BoxHomeMeterShard(h.ctx, 4); err != nil || other.Version != 0 {
			h.t.Fatalf("another shard read %+v, %v; want it unwritten", other, err)
		}
		if other, err := h.f.BoxMeterShard(h.ctx, 3); err != nil || other.Version != 0 {
			h.t.Fatalf("the box meter's shard 3 read %+v, %v; want the two meters apart", other, err)
		}
	}},
	{name: "a box home meter shard refuses a home filed out of its shard, twice, misspelled, negative or past the bound", fn: func(h *fleetHarness) {
		full := coord.BoxHomeMeterShard{Shard: 5}
		for i := range coord.MaxBoxHomeMeterHomes + 1 {
			full.Homes = append(full.Homes, coord.BoxHomeMeterEntry{UID: homeUIDIn(5, i)})
		}
		for _, bad := range []coord.BoxHomeMeterShard{
			{Shard: -1},
			{Shard: coord.BoxHomeMeterShards},
			{Shard: 5, Homes: []coord.BoxHomeMeterEntry{{UID: homeUIDIn(6, 0)}}},
			{Shard: 5, Homes: []coord.BoxHomeMeterEntry{{UID: homeUIDIn(5, 0)}, {UID: homeUIDIn(5, 0)}}},
			{Shard: 5, Homes: []coord.BoxHomeMeterEntry{{UID: ""}}},
			{Shard: 5, Homes: []coord.BoxHomeMeterEntry{{UID: homeUIDIn(5, 0), HomeGiBSeconds: -1}}},
			{Shard: 5, FoldedGiBSec: -1},
			full,
		} {
			if _, _, err := h.f.PutBoxHomeMeterShard(h.ctx, bad); err == nil {
				h.t.Errorf("PutBoxHomeMeterShard(%d homes in shard %d) was kept, want a refusal", len(bad.Homes), bad.Shard)
			}
		}
		if _, err := h.f.BoxHomeMeterShard(h.ctx, coord.BoxHomeMeterShards); err == nil {
			h.t.Error("a shard past the count was read, want a refusal")
		}
	}},
	{name: "the box home meter's total sums every shard's folded and filed figures, held at the largest", fn: func(h *fleetHarness) {
		for shard, gibSeconds := range map[int]int64{0: 1000, 17: 250} {
			err := coord.ChangeBoxHomeMeterShard(h.ctx, h.f, shard, func(s *coord.BoxHomeMeterShard) (bool, error) {
				s.FoldedGiBSec = gibSeconds
				e, err := s.Entry(homeUIDIn(shard, 0))
				if err != nil {
					return false, err
				}
				e.HomeGiBSeconds = gibSeconds
				return true, nil
			})
			if err != nil {
				h.t.Fatal(err)
			}
		}
		if got, err := coord.BoxHomeMeterTotal(h.ctx, h.f); err != nil || got != 2500 {
			h.t.Fatalf("BoxHomeMeterTotal = %d, %v; want 2500", got, err)
		}
		err := coord.ChangeBoxHomeMeterShard(h.ctx, h.f, 9, func(s *coord.BoxHomeMeterShard) (bool, error) {
			s.FoldedGiBSec = math.MaxInt64
			return true, nil
		})
		if err != nil {
			h.t.Fatal(err)
		}
		if got, err := coord.BoxHomeMeterTotal(h.ctx, h.f); err != nil || got != math.MaxInt64 {
			h.t.Fatalf("BoxHomeMeterTotal past the largest = %d, %v; want it held at %d", got, err, int64(math.MaxInt64))
		}
	}},
}

// homeUIDIn is the i-th UID that files in shard of the box home meter.
func homeUIDIn(shard, i int) string {
	for n := 0; ; n++ {
		uid := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		if coord.BoxHomeMeterShardOf(uid) != shard {
			continue
		}
		if i == 0 {
			return uid
		}
		i--
	}
}
