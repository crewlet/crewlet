package coordtest

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

var boxUseCases = []fleetCase{
	{name: "a seat's box use is kept per seat, replaced by the next and dropped alone", fn: func(h *fleetHarness) {
		swe, qa := seatID("swe"), seatID("qa")
		box := func(cpu, memory int64) coord.BoxUse {
			return coord.BoxUse{CPUMillicores: cpu, MemoryMiB: memory, At: h.now()}
		}
		eleven := make([]coord.BoxUse, coord.MaxSeatBoxUses+1)
		for i := range eleven {
			eleven[i] = box(500, 1024)
		}
		for _, bad := range []coord.SeatBoxUse{
			{Boxes: []coord.BoxUse{box(500, 1024)}},
			{Seat: swe},
			{Seat: swe, Boxes: eleven},
			{Seat: swe, Boxes: []coord.BoxUse{box(-1, 1024)}},
			{Seat: swe, Boxes: []coord.BoxUse{box(500, -1)}},
			{Seat: swe, Boxes: []coord.BoxUse{{CPUAverageMillicores: -1, At: h.now()}}},
			{Seat: swe, Boxes: []coord.BoxUse{{CPUMillicores: 500}}},
			{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024)}, Runs: coord.RunsUse{CPUSeconds: 5}},
			{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024)}, Runs: coord.RunsUse{CPUSeconds: 5, At: h.now()}},
			{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024)},
				Runs: coord.RunsUse{CPUSeconds: -5, Since: h.now(), At: h.now()}},
			{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024)},
				Runs: coord.RunsUse{MemoryMiBSeconds: -5, Since: h.now(), At: h.now()}},
		} {
			if err := h.f.PutSeatBoxUse(h.ctx, bad); err == nil {
				h.t.Errorf("PutSeatBoxUse(%+v) was kept, want a refusal", bad)
			}
		}
		if _, ok, err := h.f.SeatBoxUse(h.ctx, swe); err != nil || ok {
			h.t.Fatalf("a seat no box used answered %v (%v), want none", ok, err)
		}
		latest := box(1500, 0)
		latest.CPUAverageMillicores = 700
		second := coord.SeatBoxUse{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024), latest},
			Runs: coord.RunsUse{CPUSeconds: 1800.5, MemoryMiBSeconds: 4e6, Since: h.now().Add(-time.Hour), At: h.now()}}
		for _, u := range []coord.SeatBoxUse{
			{Seat: swe, Boxes: []coord.BoxUse{box(500, 1024)}},
			second,
			{Seat: qa, Boxes: []coord.BoxUse{box(0, 2048)}},
		} {
			if err := h.f.PutSeatBoxUse(h.ctx, u); err != nil {
				h.t.Fatalf("PutSeatBoxUse(%+v): %v", u, err)
			}
		}
		got, ok, err := h.f.SeatBoxUse(h.ctx, swe)
		if err != nil || !ok || len(got.Boxes) != 2 || got.Boxes[1].CPUMillicores != 1500 ||
			got.Boxes[1].CPUAverageMillicores != 700 || got.Boxes[1].MemoryMiB != 0 || !got.Boxes[1].At.Equal(h.now()) {
			h.t.Fatalf("swe's box use is %+v, %v (%v), want the second record kept", got, ok, err)
		}
		if r, want := got.Runs, second.Runs; r.CPUSeconds != want.CPUSeconds || !r.Since.Equal(want.Since) ||
			r.MemoryMiBSeconds != want.MemoryMiBSeconds || !r.At.Equal(want.At) {
			h.t.Errorf("what swe's runs used is kept as %+v, want %+v", r, want)
		}
		all, err := h.f.ListSeatBoxUses(h.ctx)
		if err != nil || len(all) != 2 || !slices.ContainsFunc(all, func(u coord.SeatBoxUse) bool { return u.Seat == qa }) {
			h.t.Fatalf("every box use is %+v (%v), want swe's and qa's", all, err)
		}
		if err := h.f.DeleteSeatBoxUse(h.ctx, swe); err != nil {
			h.t.Fatalf("DeleteSeatBoxUse: %v", err)
		}
		if err := h.f.DeleteSeatBoxUse(h.ctx, swe); err != nil {
			h.t.Fatalf("dropping a box use already gone: %v", err)
		}
		if _, ok, _ := h.f.SeatBoxUse(h.ctx, swe); ok {
			h.t.Error("a dropped box use is still read")
		}
		if _, ok, err := h.f.SeatBoxUse(h.ctx, qa); err != nil || !ok {
			h.t.Errorf("dropping swe's box use took qa's (%v)", err)
		}
	}},
}
