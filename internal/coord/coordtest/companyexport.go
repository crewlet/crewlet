package coordtest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// ---- company exports ----------------------------------------------------- //

var exportAsked = time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)

func companyExport(seq uint64) coord.CompanyExport {
	return coord.CompanyExport{Seq: seq, ID: uuid.New(), State: coord.CompanyExportBuilding,
		By: coord.CompanyExportByOperate, Sealed: "enc:v1:k:sealed", Verifier: strings.Repeat("ab", 32),
		RequestedAt: exportAsked}
}

// exportPart is a stored part, distinct by i.
func exportPart(i int) objstore.Object {
	return objstore.Object{Key: objstore.KeyAt(exportAsked.Add(time.Duration(i) * time.Millisecond)),
		Hash: objstore.Hash(strings.Repeat("0", 63) + string(rune('a'+i%6))), Size: int64(i + 1)}
}

// readyExport is e ready with its parts, a week to live.
func readyExport(e coord.CompanyExport, parts ...objstore.Object) coord.CompanyExport {
	e.State, e.Parts = coord.CompanyExportReady, parts
	e.Holder, e.HeldUntil = "", time.Time{}
	e.EndedAt, e.ExpiresAt = exportAsked.Add(time.Hour), exportAsked.Add(time.Hour+7*24*time.Hour)
	return e
}

var companyExportCases = []fleetCase{{
	// THE PROMISE THE RECORD EXISTS FOR: of any number of starts racing for
	// the next number, exactly one is written, so one export builds at a time.
	name: "of any number of starts at one number, one is written",
	fn: func(h *fleetHarness) {
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				_, won, err := h.f.StartCompanyExport(h.ctx, companyExport(1))
				if err != nil {
					h.t.Errorf("StartCompanyExport: %v", err)
				}
				if won {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			h.t.Errorf("%d starts won the number, want exactly one", wins.Load())
		}
		if all, err := h.f.ListCompanyExports(h.ctx); err != nil || len(all) != 1 {
			h.t.Errorf("after the race the exports are %+v, %v; want one", all, err)
		}
	},
}, {
	// A START AT A NUMBER HELD hands back the export holding it, unchanged,
	// so the loser learns which export it lost to.
	name: "a start at a held number hands back the export holding it",
	fn: func(h *fleetHarness) {
		first, won, err := h.f.StartCompanyExport(h.ctx, companyExport(1))
		if err != nil || !won || first.Version == 0 {
			h.t.Fatalf("first = %+v, won %v, %v", first, won, err)
		}
		held, won, err := h.f.StartCompanyExport(h.ctx, companyExport(1))
		if err != nil || won || held.ID != first.ID || held.Version != first.Version {
			h.t.Errorf("starting again = %+v, won %v, %v; want the first export", held, won, err)
		}
	},
}, {
	// OF THE NODES THAT READ ONE VERSION, ONE CLAIMS THE BUILD.
	name: "of any number of updates at one export's version, one wins",
	fn: func(h *fleetHarness) {
		started, _, err := h.f.StartCompanyExport(h.ctx, companyExport(1))
		if err != nil {
			h.t.Fatalf("start: %v", err)
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				claim := started
				claim.Holder, claim.HeldUntil = numbered(i, 8), exportAsked.Add(time.Minute)
				claim.Attempts++
				_, won, err := h.f.UpdateCompanyExport(h.ctx, claim)
				if err != nil {
					h.t.Errorf("UpdateCompanyExport: %v", err)
				}
				if won {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			h.t.Errorf("%d claims won, want exactly one", wins.Load())
		}
	},
}, {
	// AN EXPORT THAT WAS FORGOTTEN IS NEVER WRITTEN BACK by a node that read
	// it before: an update or a delete holds only at the version read.
	name: "an update and a delete hold only at the version read",
	fn: func(h *fleetHarness) {
		first, _, err := h.f.StartCompanyExport(h.ctx, companyExport(1))
		if err != nil {
			h.t.Fatalf("start: %v", err)
		}
		ready := readyExport(first, exportPart(1), exportPart(2))
		moved, won, err := h.f.UpdateCompanyExport(h.ctx, ready)
		if err != nil || !won || moved.State != coord.CompanyExportReady || len(moved.Parts) != 2 ||
			moved.Size() != 5 || moved.Version == first.Version {
			h.t.Fatalf("an update at the version read = %+v, won %v, %v", moved, won, err)
		}
		if _, won, err := h.f.UpdateCompanyExport(h.ctx, ready); err != nil || won {
			h.t.Errorf("an update at a stale version = %v, %v; want it refused", won, err)
		}
		if gone, err := h.f.DeleteCompanyExport(h.ctx, first); err != nil || gone {
			h.t.Errorf("a delete at a stale version = %v, %v; want it refused", gone, err)
		}
		if gone, err := h.f.DeleteCompanyExport(h.ctx, moved); err != nil || !gone {
			h.t.Errorf("a delete at the version read = %v, %v; want it taken", gone, err)
		}
		if _, won, err := h.f.UpdateCompanyExport(h.ctx, moved); err != nil || won {
			h.t.Errorf("an update of a removed export = %v, %v; want it refused, not written back", won, err)
		}
		if _, found, err := h.f.CompanyExport(h.ctx, 1); err != nil || found {
			h.t.Errorf("a removed export still reads (found %v, %v)", found, err)
		}
	},
}, {
	// THE NUMBERS ARE THE ORDER, so the newest export is the last listed,
	// whatever the numbers' digits.
	name: "exports list oldest first and read by their number",
	fn: func(h *fleetHarness) {
		for _, seq := range []uint64{10, 2, 9} {
			if _, _, err := h.f.StartCompanyExport(h.ctx, companyExport(seq)); err != nil {
				h.t.Fatalf("start %d: %v", seq, err)
			}
		}
		all, err := h.f.ListCompanyExports(h.ctx)
		if err != nil || len(all) != 3 || all[0].Seq != 2 || all[1].Seq != 9 || all[2].Seq != 10 {
			h.t.Fatalf("ListCompanyExports = %+v, %v; want 2, 9, then 10", all, err)
		}
		read, found, err := h.f.CompanyExport(h.ctx, 9)
		if err != nil || !found || read.ID != all[1].ID || read.Version != all[1].Version ||
			!read.RequestedAt.Equal(exportAsked) {
			h.t.Errorf("CompanyExport(9) = %+v (found %v, %v)", read, found, err)
		}
	},
}, {
	// WHAT THE COLLECTOR KEEPS IS EVERY PART OF EVERY RECORD, a building
	// export's stored parts and a failed one's included, and nothing once its
	// record is forgotten.
	name: "the parts the records name are every part of every export",
	fn: func(h *fleetHarness) {
		stored := []objstore.Object{exportPart(1), exportPart(2), exportPart(3)}
		building := companyExport(1)
		building.Parts = stored[:1]
		if _, _, err := h.f.StartCompanyExport(h.ctx, building); err != nil {
			h.t.Fatalf("start 1: %v", err)
		}
		ready, _, err := h.f.StartCompanyExport(h.ctx, readyExport(companyExport(2), stored[1:]...))
		if err != nil {
			h.t.Fatalf("start 2: %v", err)
		}
		parts, err := coord.CompanyExportParts(h.ctx, h.f)
		want := []objstore.Key{stored[0].Key, stored[1].Key, stored[2].Key}
		if err != nil || !slices.Equal(parts, want) {
			h.t.Fatalf("CompanyExportParts = %v, %v; want %v", parts, err, want)
		}
		if gone, err := h.f.DeleteCompanyExport(h.ctx, ready); err != nil || !gone {
			h.t.Fatalf("delete 2: %v %v", gone, err)
		}
		if parts, err := coord.CompanyExportParts(h.ctx, h.f); err != nil || !slices.Equal(parts, want[:1]) {
			h.t.Errorf("after the ready export was forgotten the parts are %v, %v; want %v", parts, err, want[:1])
		}
	},
}, {
	// THE SHAPES ARE THE GUARD: no sentence reaches the fleet's store through a
	// field meant for a word, and each state carries exactly its fields.
	name: "a company export that is not the promised shape is refused and leaves nothing",
	fn: func(h *fleetHarness) {
		mutate := func(change func(*coord.CompanyExport)) coord.CompanyExport {
			e := companyExport(1)
			change(&e)
			return e
		}
		ready := readyExport(companyExport(1), exportPart(1))
		failed := func(change func(*coord.CompanyExport)) coord.CompanyExport {
			e := companyExport(1)
			e.State, e.Failure = coord.CompanyExportFailed, "too_large"
			e.EndedAt, e.ExpiresAt = exportAsked, exportAsked.Add(time.Hour)
			change(&e)
			return e
		}
		for name, bad := range map[string]coord.CompanyExport{
			"no number":          mutate(func(e *coord.CompanyExport) { e.Seq = 0 }),
			"no id":              mutate(func(e *coord.CompanyExport) { e.ID = uuid.Nil }),
			"an unknown state":   mutate(func(e *coord.CompanyExport) { e.State = "queued" }),
			"words as requester": mutate(func(e *coord.CompanyExport) { e.By = "the owner" }),
			"no sealed recipient": mutate(func(e *coord.CompanyExport) {
				e.Sealed = ""
			}),
			"a long sealed recipient": mutate(func(e *coord.CompanyExport) {
				e.Sealed = plain(coord.MaxCompanyExportSealedBytes + 1)
			}),
			"a verifier not a digest": mutate(func(e *coord.CompanyExport) { e.Verifier = "secret" }),
			"a holder with no lapse":  mutate(func(e *coord.CompanyExport) { e.Holder = "node-a" }),
			"a long holder": mutate(func(e *coord.CompanyExport) {
				e.Holder, e.HeldUntil = plain(coord.MaxNodeIDBytes+1), exportAsked
			}),
			"negative attempts": mutate(func(e *coord.CompanyExport) { e.Attempts = -1 }),
			"too many parts": mutate(func(e *coord.CompanyExport) {
				for i := range coord.MaxCompanyExportParts + 1 {
					e.Parts = append(e.Parts, exportPart(i))
				}
			}),
			"a part naming no key": mutate(func(e *coord.CompanyExport) {
				e.Parts = []objstore.Object{{Hash: exportPart(1).Hash, Size: 1}}
			}),
			"not asked for": mutate(func(e *coord.CompanyExport) { e.RequestedAt = time.Time{} }),
			"a building export that ended": mutate(func(e *coord.CompanyExport) {
				e.EndedAt, e.ExpiresAt = exportAsked, exportAsked.Add(time.Hour)
			}),
			"a building export mailed": mutate(func(e *coord.CompanyExport) { e.MailedAt = exportAsked }),
			"a building export downloaded": mutate(func(e *coord.CompanyExport) {
				e.DownloadedAt = exportAsked
			}),
			"a ready export with no parts": func() coord.CompanyExport {
				e := ready
				e.Parts = nil
				return e
			}(),
			"a ready export still held": func() coord.CompanyExport {
				e := ready
				e.Holder, e.HeldUntil = "node-a", exportAsked
				return e
			}(),
			"an export expiring before it ended": func() coord.CompanyExport {
				e := ready
				e.ExpiresAt = e.EndedAt.Add(-time.Second)
				return e
			}(),
			"an ended export that never expires": func() coord.CompanyExport {
				e := ready
				e.ExpiresAt = time.Time{}
				return e
			}(),
			"a failure in words": failed(func(e *coord.CompanyExport) { e.Failure = "It ran out of room" }),
			"a failure unsaid":   failed(func(e *coord.CompanyExport) { e.Failure = "" }),
		} {
			if _, _, err := h.f.StartCompanyExport(h.ctx, bad); err == nil {
				h.t.Errorf("StartCompanyExport with %s was accepted", name)
			}
		}
		if all, _ := h.f.ListCompanyExports(context.WithoutCancel(h.ctx)); len(all) != 0 {
			h.t.Errorf("a refused export left %+v behind", all)
		}
	},
}}
