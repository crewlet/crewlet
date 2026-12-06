package coordtest

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/coord"
)

var boxMeterCases = []fleetCase{
	{name: "a box meter shard is written at the version it was read, and a lost race writes nothing", fn: func(h *fleetHarness) {
		uid := boxUIDIn(3, 0)
		s, err := h.f.BoxMeterShard(h.ctx, 3)
		if err != nil || s.Shard != 3 || s.Version != 0 || len(s.Boxes) != 0 {
			h.t.Fatalf("an unwritten shard read %+v, %v; want shard 3, empty, at version 0", s, err)
		}
		s.Boxes = []coord.BoxMeterEntry{{UID: uid, BoxMeterFigures: coord.BoxMeterFigures{BoxMS: 1500},
			Sampled: h.now()}}
		written, landed, err := h.f.PutBoxMeterShard(h.ctx, s)
		if err != nil || !landed || written.Version == 0 {
			h.t.Fatalf("creating the shard answered %+v, %t, %v", written, landed, err)
		}
		if _, landed, err := h.f.PutBoxMeterShard(h.ctx, s); err != nil || landed {
			h.t.Fatalf("a second create at version 0 answered %t, %v; want a lost race", landed, err)
		}
		next := written.Clone()
		next.Boxes[0].BoxMS = 3000
		if _, landed, err := h.f.PutBoxMeterShard(h.ctx, next); err != nil || !landed {
			h.t.Fatalf("an update at the read version answered %t, %v", landed, err)
		}
		if _, landed, err := h.f.PutBoxMeterShard(h.ctx, next); err != nil || landed {
			h.t.Fatalf("an update at a superseded version answered %t, %v; want a lost race", landed, err)
		}
		got, err := h.f.BoxMeterShard(h.ctx, 3)
		if err != nil || len(got.Boxes) != 1 || got.Boxes[0].BoxMS != 3000 || !got.Boxes[0].Sampled.Equal(h.now()) {
			h.t.Fatalf("the shard read back %+v, %v", got, err)
		}
		if other, err := h.f.BoxMeterShard(h.ctx, 4); err != nil || other.Version != 0 {
			h.t.Fatalf("another shard read %+v, %v; want it unwritten", other, err)
		}
	}},
	{name: "a box meter shard refuses a box filed out of its shard, twice, misspelled, negative or past the bound", fn: func(h *fleetHarness) {
		full := coord.BoxMeterShard{Shard: 5}
		for i := range coord.MaxBoxMeterBoxes + 1 {
			full.Boxes = append(full.Boxes, coord.BoxMeterEntry{UID: boxUIDIn(5, i)})
		}
		for _, bad := range []coord.BoxMeterShard{
			{Shard: -1},
			{Shard: coord.BoxMeterShards},
			{Shard: 5, Boxes: []coord.BoxMeterEntry{{UID: boxUIDIn(6, 0)}}},
			{Shard: 5, Boxes: []coord.BoxMeterEntry{{UID: boxUIDIn(5, 0)}, {UID: boxUIDIn(5, 0)}}},
			{Shard: 5, Boxes: []coord.BoxMeterEntry{{UID: ""}}},
			{Shard: 5, Boxes: []coord.BoxMeterEntry{{UID: boxUIDIn(5, 0),
				BoxMeterFigures: coord.BoxMeterFigures{CPUMilliMS: -1}}}},
			{Shard: 5, Folded: coord.BoxMeterFigures{MemoryMiBMS: -1}},
			full,
		} {
			if _, _, err := h.f.PutBoxMeterShard(h.ctx, bad); err == nil {
				h.t.Errorf("PutBoxMeterShard(%d boxes in shard %d) was kept, want a refusal", len(bad.Boxes), bad.Shard)
			}
		}
		if _, err := h.f.BoxMeterShard(h.ctx, coord.BoxMeterShards); err == nil {
			h.t.Error("a shard past the count was read, want a refusal")
		}
	}},
	{name: "the box meter's totals sum every shard's folded and filed figures", fn: func(h *fleetHarness) {
		for shard, ms := range map[int]int64{0: 1000, 17: 250} {
			err := coord.ChangeBoxMeterShard(h.ctx, h.f, shard, func(s *coord.BoxMeterShard) (bool, error) {
				s.Folded.BoxMS = ms
				e, err := s.Entry(boxUIDIn(shard, 0))
				if err != nil {
					return false, err
				}
				e.BoxMS, e.CPUMilliMS = ms, 7
				return true, nil
			})
			if err != nil {
				h.t.Fatal(err)
			}
		}
		got, err := coord.BoxMeterTotals(h.ctx, h.f)
		if want := (coord.BoxMeterFigures{BoxMS: 2500, CPUMilliMS: 14}); err != nil || got != want {
			h.t.Fatalf("BoxMeterTotals = %+v, %v; want %+v", got, err, want)
		}
	}},
}

// boxUIDIn is the i-th UID that files in shard.
func boxUIDIn(shard, i int) string {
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
