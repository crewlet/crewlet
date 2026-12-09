package sandbox

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/resource"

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

// A USE DATED AHEAD OF THE FLEET'S CLOCKS DOES NOT COUNT: a use stamped by a
// node whose clock runs further ahead than two nodes' clocks may differ sizes
// no box, and the seat's next write drops it.
//
// Mutation: count a use whatever its date ahead, and this fails.
func TestAUseDatedAheadOfTheFleetsClocksDoesNotCount(t *testing.T) {
	t.Parallel()
	floor, ceiling := KubeSize{CPUMillicores: 500, MemoryMiB: 1024}, KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	skewed := coord.BoxUse{CPUMillicores: 1700, MemoryMiB: 3500, At: now.Add(kubeUseAhead + time.Minute)}
	if got := kubeSize([]coord.BoxUse{skewed}, now, floor, ceiling); got != floor {
		t.Errorf("a use dated past the fleet's skew sizes the next box as %+v, want the default", got)
	}
	ahead := coord.BoxUse{MemoryMiB: 2000, At: now.Add(time.Hour)}
	if got := kubeSize([]coord.BoxUse{ahead}, now, floor, ceiling); got.MemoryMiB != 2304 {
		t.Errorf("a use dated within the fleet's skew sizes the next box as %+v, want its memory", got)
	}
	if kept := kubeUsesAfter([]coord.BoxUse{skewed, ahead}, coord.BoxUse{MemoryMiB: 1, At: now}); len(kept) != 2 ||
		kept[0] != ahead {
		t.Errorf("the seat's next write keeps %+v, want the use within the skew and its own", kept)
	}
}

// A METRICS SAMPLE IS READ IN WHOLE MILLICORES AND MIB, ROUNDED DOWN, from
// whatever unit the metrics API writes it in (nanocores, cores, a byte
// count, Ki, Ei).
//
// Mutation: read CPU with MilliValue (which rounds up) or memory by rounding
// up, and this fails.
func TestAMetricsSampleIsReadInWholeMillicoresAndMiBRoundedDown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cpu, memory   string
		millis, mebis int64
	}{
		{"1500m", "2Gi", 1500, 2048},
		{"123456789n", "3145729", 123, 3},
		{"999999n", "1048575", 0, 0},
		{"2", "4096Ki", 2000, 4},
		{"64", "1Ei", 64_000, 1 << 40},
	} {
		if got := kubeMillicores(resource.MustParse(c.cpu)); got != c.millis {
			t.Errorf("%s of CPU is read as %dm, want %dm", c.cpu, got, c.millis)
		}
		if got := kubeMiB(resource.MustParse(c.memory)); got != c.mebis {
			t.Errorf("%s of memory is read as %d MiB, want %d", c.memory, got, c.mebis)
		}
	}
}

// gatedUses holds every read of a seat's record until release closes, and
// counts the reads.
type gatedUses struct {
	KubeUses
	release chan struct{}

	mu    sync.Mutex
	reads int
}

func (g *gatedUses) SeatBoxUse(ctx context.Context, seat uuid.UUID) (coord.SeatBoxUse, bool, error) {
	g.mu.Lock()
	g.reads++
	g.mu.Unlock()
	<-g.release
	return g.KubeUses.SeatBoxUse(ctx, seat)
}

func (g *gatedUses) readCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads
}

// A SEAT WHOSE LEARNED SIZE WAS NOT GRANTED STARTS AT THE DEFAULT FOR AN HOUR:
// within the hour its boxes ask for the default without trying the learned
// size, and once the hour has passed the learned size is asked for again.
//
// Mutation: ignore the note, keep it past the hour, or drop it before, and
// this fails.
func TestASeatWhoseLearnedSizeWasNotGrantedStartsAtTheDefaultForAnHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		floor, ceiling := KubeSize{CPUMillicores: 500, MemoryMiB: 1024}, KubeSize{CPUMillicores: 2000, MemoryMiB: 4096}
		seat, other, ctx := uuid.New(), uuid.New(), t.Context()
		uses := map[uuid.UUID]coord.SeatBoxUse{}
		for _, s := range []uuid.UUID{seat, other} {
			uses[s] = coord.SeatBoxUse{Seat: s, Boxes: []coord.BoxUse{{CPUMillicores: 1200, MemoryMiB: 3000, At: time.Now()}}}
		}
		k := &KubeBoxes{opts: KubeBoxesOptions{DefaultSize: floor, Ceiling: ceiling}, uses: &kubeUseMemory{uses: uses}}
		learned := KubeSize{CPUMillicores: 1400, MemoryMiB: 3456}
		if got := k.sizeFor(ctx, seat); got != learned {
			t.Fatalf("the seat's box asks %+v, want its learned size", got)
		}
		k.noteUngranted(seat)
		time.Sleep(kubeUngrantedFor - time.Second)
		if got := k.sizeFor(ctx, seat); got != floor {
			t.Errorf("the seat's box a second before the hour asks %+v, want the default", got)
		}
		if got := k.sizeFor(ctx, other); got != learned {
			t.Errorf("another seat's box asks %+v, want its own learned size", got)
		}
		time.Sleep(time.Second)
		if got := k.sizeFor(ctx, seat); got != learned {
			t.Errorf("the seat's box once the hour has passed asks %+v, want its learned size again", got)
		}
	})
}

// A SEAT'S BOXES ENDING AT ONCE ON ONE NODE EACH COUNT: one box's keep of the
// seat's record waits while another's reads and writes it, so neither
// overwrites the other's use.
//
// Mutation: keep a use without the seat's lock, and this fails.
func TestASeatsBoxesEndingAtOnceOnOneNodeEachCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &gatedUses{KubeUses: &kubeUseMemory{uses: map[uuid.UUID]coord.SeatBoxUse{}},
			release: make(chan struct{})}
		k := &KubeBoxes{uses: store}
		seat, ctx := uuid.New(), t.Context()
		var ended sync.WaitGroup
		for _, memory := range []int64{1000, 2000} {
			ended.Go(func() { k.keepUse(ctx, seat, coord.BoxUse{MemoryMiB: memory}) })
		}
		synctest.Wait()
		if n := store.readCount(); n != 1 {
			t.Fatalf("%d keeps read the seat's record at once, want one while the other waits", n)
		}
		close(store.release)
		ended.Wait()
		if kept, _, _ := store.SeatBoxUse(ctx, seat); len(kept.Boxes) != 2 {
			t.Errorf("the seat keeps %+v, want both boxes", kept.Boxes)
		}
	})
}
