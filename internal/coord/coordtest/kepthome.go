package coordtest

import (
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// keptHomeCases hold what became of each kept home to one record per turn: the
// keep's never writes over a reason already there, a later reason replaces the
// one before only as read, so of two written at one version one lands and the
// other reads it, and a removal at a superseded version removes nothing.
var keptHomeCases = []fleetCase{
	{name: "a kept home's record is created once, replaced by the next reason and removed only as read", fn: func(h *fleetHarness) {
		for _, bad := range []coord.KeptHome{
			{Loss: string(executorkeep.BoxGone)},
			{Turn: "t1"},
			{Turn: strings.Repeat("t", coord.MaxKeptHomeTurnBytes+1), Loss: string(executorkeep.BoxGone)},
			{Turn: "t1", Loss: strings.Repeat("l", coord.MaxKeptHomeLossBytes+1)},
		} {
			if created, err := h.f.CreateKeptHome(h.ctx, bad); err == nil || created {
				h.t.Errorf("CreateKeptHome(%+v) = %v, %v; want a refusal", bad, created, err)
			}
			if updated, err := h.f.UpdateKeptHome(h.ctx, bad); err == nil || updated {
				h.t.Errorf("UpdateKeptHome(%+v) = %v, %v; want a refusal", bad, updated, err)
			}
		}
		if _, ok, err := h.f.KeptHome(h.ctx, "t1"); err != nil || ok {
			h.t.Fatalf("a turn that left no home answered %v (%v), want none", ok, err)
		}
		if created, err := h.f.CreateKeptHome(h.ctx, coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxGone)}); err != nil || !created {
			h.t.Fatalf("CreateKeptHome = %v, %v; want it written", created, err)
		}
		update := func(what string, rec coord.KeptHome, want bool) {
			h.t.Helper()
			if updated, err := h.f.UpdateKeptHome(h.ctx, rec); err != nil || updated != want {
				h.t.Fatalf("%s = %v, %v; want %v", what, updated, err, want)
			}
		}
		create := func(what string, rec coord.KeptHome, want bool) {
			h.t.Helper()
			if created, err := h.f.CreateKeptHome(h.ctx, rec); err != nil || created != want {
				h.t.Fatalf("%s = %v, %v; want %v", what, created, err, want)
			}
		}
		first, ok, err := h.f.KeptHome(h.ctx, "t1")
		if err != nil || !ok || first.Turn != "t1" || first.Loss != "gone" || first.Version == 0 ||
			first.StoredAt.IsZero() {
			h.t.Fatalf("the record read back %+v, %v (%v), want it stamped and versioned", first, ok, err)
		}
		update("a write at no version", coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxAged)}, false)
		update("a write at another version", coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxAged), Version: first.Version + 1}, false)
		update("a write as read", coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxAged), Version: first.Version}, true)
		update("a second write at the version read", coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxTaken), Version: first.Version}, false)
		create("creating over a record", coord.KeptHome{Turn: "t1", Loss: string(executorkeep.BoxGone)}, false)
		create("another turn's record", coord.KeptHome{Turn: "t.2", Loss: string(executorkeep.BoxEvicted)}, true)
		all, err := h.f.ListKeptHomes(h.ctx)
		if err != nil || len(all) != 2 || all[0].Turn != "t.2" || all[1].Turn != "t1" || all[1].Loss != "aged" ||
			all[1].StoredAt.IsZero() {
			h.t.Fatalf("every record = %+v (%v), want t.2's and t1's, t1 aged", all, err)
		}
		if removed, err := h.f.DeleteKeptHome(h.ctx, "t1", first.Version); err != nil || removed {
			h.t.Fatalf("removing at a superseded version = %v, %v; want nothing removed", removed, err)
		}
		if removed, err := h.f.DeleteKeptHome(h.ctx, "t1", all[1].Version); err != nil || !removed {
			h.t.Fatalf("removing as read = %v, %v", removed, err)
		}
		if _, ok, _ := h.f.KeptHome(h.ctx, "t1"); ok {
			h.t.Error("a removed record is still read")
		}
		if got, ok, err := h.f.KeptHome(h.ctx, "t.2"); err != nil || !ok || got.Loss != "evicted" {
			h.t.Errorf("removing t1's record left t.2's %+v, %v (%v)", got, ok, err)
		}
	}},
	{name: "of two nodes writing why a kept home went, one lands and the other reads it", fn: func(h *fleetHarness) {
		writers := map[string]coord.Fleet{
			string(executorkeep.BoxTaken): h.f, string(executorkeep.BoxAged): h.node()}
		race := func(write func(f coord.Fleet, loss string) (bool, error)) {
			h.t.Helper()
			var (
				wg   sync.WaitGroup
				mu   sync.Mutex
				wins []string
			)
			for loss, f := range writers {
				wg.Go(func() {
					wrote, err := write(f, loss)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						h.t.Errorf("writing %s: %v", loss, err)
					} else if wrote {
						wins = append(wins, loss)
					}
				})
			}
			wg.Wait()
			if len(wins) != 1 {
				h.t.Fatalf("writers that won = %v, want exactly one", wins)
			}
			for loss, f := range writers {
				if got, ok, err := f.KeptHome(h.ctx, "t1"); err != nil || !ok || got.Loss != wins[0] {
					h.t.Fatalf("the writer of %s then reads %+v, %v (%v), want %s", loss, got, ok, err, wins[0])
				}
			}
		}
		race(func(f coord.Fleet, loss string) (bool, error) {
			return f.CreateKeptHome(h.ctx, coord.KeptHome{Turn: "t1", Loss: loss})
		})
		read, _, err := h.f.KeptHome(h.ctx, "t1")
		if err != nil {
			h.t.Fatalf("KeptHome: %v", err)
		}
		race(func(f coord.Fleet, loss string) (bool, error) {
			return f.UpdateKeptHome(h.ctx, coord.KeptHome{Turn: "t1", Loss: loss, Version: read.Version})
		})
	}},
}
