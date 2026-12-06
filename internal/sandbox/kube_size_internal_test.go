package sandbox

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A BOX'S USE SIZES ITS SEAT FOR A WEEK AND TEN BOXES: a use older than the
// horizon no longer counts, so a seat that went quiet asks the default again,
// and a seat keeps its last ten boxes, so one heavy box stops counting once
// ten lighter ones followed it.
//
// Mutation: read every kept use whatever its age, or keep more than ten, and
// this fails.
func TestABoxsUseSizesItsSeatForAWeekAndTenBoxes(t *testing.T) {
	t.Parallel()
	floor, ceiling := KubeSize{CPUMillicores: 500, MemoryMiB: 1024}, KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	heavy := coord.BoxUse{CPUMillicores: 1700, MemoryMiB: 3500, At: now.Add(-6 * 24 * time.Hour)}
	if got := kubeSize([]coord.BoxUse{heavy}, now, floor, ceiling); got != (KubeSize{2000, 4096}) {
		t.Fatalf("a six-day-old heavy box sizes the next as %+v, want it grown to the ceiling", got)
	}
	if got := kubeSize([]coord.BoxUse{heavy}, now.Add(2*24*time.Hour), floor, ceiling); got != floor {
		t.Errorf("an eight-day-old box sizes the next as %+v, want the default", got)
	}

	kept := []coord.BoxUse{heavy}
	light := coord.BoxUse{CPUMillicores: 600, MemoryMiB: 1500, At: now}
	for range coord.MaxSeatBoxUses - 1 {
		kept = kubeUsesAfter(kept, light)
	}
	if got := kubeSize(kept, now, floor, ceiling); got.MemoryMiB != 4096 {
		t.Fatalf("with the heavy box among the last ten the next asks %+v, want its memory", got)
	}
	kept = kubeUsesAfter(kept, light)
	if len(kept) != coord.MaxSeatBoxUses {
		t.Fatalf("the seat keeps %d boxes, want %d", len(kept), coord.MaxSeatBoxUses)
	}
	if got := kubeSize(kept, now, floor, ceiling); got != (KubeSize{700, 1792}) {
		t.Errorf("ten light boxes after the heavy one size the next as %+v, want 700m and 1792 MiB", got)
	}
	if aged := kubeUsesAfter([]coord.BoxUse{heavy}, coord.BoxUse{MemoryMiB: 1, At: now.Add(2 * 24 * time.Hour)}); len(aged) != 1 {
		t.Errorf("a box kept after the heavy one aged out keeps %d, want only itself", len(aged))
	}
}
