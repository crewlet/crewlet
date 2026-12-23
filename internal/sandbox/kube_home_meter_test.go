package sandbox_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// TestAPassOfTheHomeCellCountsEachHomeAtItsBoundSizeOnTheAPIServersClock: the
// cell that keeps homes counts, in its meter pass, each home claim at the size
// its volume was bound to rather than the size it asked for, for as long as
// the API server says it has held it, and a later pass raises the figure to
// the longer hold rather than adding to it.
func TestAPassOfTheHomeCellCountsEachHomeAtItsBoundSizeOnTheAPIServersClock(t *testing.T) {
	t.Parallel()
	f := newKeptKube(t)
	f.cluster.SetNow(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	f.cluster.RoundVolumes(4 << 30)
	homes := f.homes(t, "f1eet/node-1")
	if _, _, err := homes.CreateProvisioned(t.Context(), conversing("t-held"), nil); err != nil {
		t.Fatalf("CreateProvisioned: %v", err)
	}
	pass := func(held time.Duration, want int64) {
		t.Helper()
		f.cluster.Advance(held)
		if _, err := homes.Meter(t.Context(), nil); err != nil {
			t.Fatalf("Meter: %v", err)
		}
		got, err := coord.BoxHomeMeterTotal(t.Context(), f.uses)
		if err != nil {
			t.Fatalf("BoxHomeMeterTotal: %v", err)
		}
		if got != want {
			t.Errorf("box home meter %d GiB-seconds, want %d: the 1 GiB request bound at 4 GiB", got, want)
		}
	}
	pass(time.Hour, 4*3600)
	pass(30*time.Minute, 4*5400)
}
