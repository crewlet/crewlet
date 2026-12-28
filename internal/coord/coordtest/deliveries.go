package coordtest

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the delivery memory ------------------------------------------------ //

func sameAbsence(a, b coord.EdgeAbsence) bool { return a.From.Equal(b.From) && a.Until.Equal(b.Until) }

var deliveryCases = []fleetCase{{
	// The memory exists so a redelivery reaching ANOTHER node, days later, is
	// still known: a node-local answer would take it for a new delivery.
	name: "a delivery one node took is remembered by every node, and one nobody took is not",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		if err := nodes[0].RememberDelivery(h.ctx, "github|guid-1"); err != nil {
			h.t.Fatalf("RememberDelivery: %v", err)
		}
		got, ok, err := nodes[1].DeliveryTaken(h.ctx, "github|guid-1")
		if err != nil || !ok || got.IsZero() {
			h.t.Fatalf("another node read (%v, %v, %v), want the instant the memory took it", got, ok, err)
		}
		if _, ok, err := nodes[1].DeliveryTaken(h.ctx, "github|guid-2"); err != nil || ok {
			h.t.Fatalf("a delivery nobody took read as taken (%v, %v)", ok, err)
		}
	},
}, {
	// A resend is a fresh entry in the vendor's log with its own window, so
	// remembering again must move the record, or the memory lapses first.
	name: "remembering a delivery again moves its record to the later stamp",
	fn: func(h *fleetHarness) {
		if err := h.f.RememberDelivery(h.ctx, "hub|id-1"); err != nil {
			h.t.Fatalf("RememberDelivery: %v", err)
		}
		first, _, err := h.f.DeliveryTaken(h.ctx, "hub|id-1")
		if err != nil {
			h.t.Fatalf("DeliveryTaken: %v", err)
		}
		h.jump(72 * time.Hour)
		if err = h.f.RememberDelivery(h.ctx, "hub|id-1"); err != nil {
			h.t.Fatalf("RememberDelivery again: %v", err)
		}
		got, ok, err := h.f.DeliveryTaken(h.ctx, "hub|id-1")
		if err != nil || !ok || got.Since(first) <= 0 {
			h.t.Fatalf("read (%v, %v, %v), want a stamp later than the first, %v", got, ok, err, first)
		}
	},
}, {
	name: "an empty or oversized delivery key is refused, never filed",
	fn: func(h *fleetHarness) {
		long := strings.Repeat("k", coord.MaxDeliveryKeyBytes+1)
		for _, key := range []string{"", long} {
			if err := h.f.RememberDelivery(h.ctx, key); err == nil {
				h.t.Errorf("RememberDelivery(%d bytes) was accepted", len(key))
			}
			if _, _, err := h.f.DeliveryTaken(h.ctx, key); err == nil {
				h.t.Errorf("DeliveryTaken(%d bytes) was answered", len(key))
			}
		}
	},
}, {
	// ONE WRITER PER VERSION: the node that records a long absence is the one
	// whose write moved the record, so two nodes returning together record
	// it once.
	name: "of two nodes writing the edge record from one version, exactly one lands",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		var wg sync.WaitGroup
		landed := make([]bool, len(nodes))
		for i, node := range nodes {
			wg.Go(func() {
				_, ok, err := node.MarkEdgeServing(h.ctx, coord.EdgeRecord{})
				if err != nil {
					h.t.Errorf("MarkEdgeServing: %v", err)
				}
				landed[i] = ok
			})
		}
		wg.Wait()
		if landed[0] == landed[1] {
			h.t.Fatalf("landed %v: exactly one create from version zero may land", landed)
		}
	},
}, {
	// THE EDGE'S INSTANTS ARE THE MEMORY'S (ADR-0210): each revision's own
	// stamp, the memory's start and an absence's end resolved from the
	// revision that wrote them without one, then carried forward.
	//
	// Mutation: resolve RememberedSince or an absence's end to each revision's own
	// stamp rather than the one carried, and this is red.
	name: "the edge record moves only from the version read, its stamps resolved once and carried",
	fn: func(h *fleetHarness) {
		empty, err := h.f.EdgeServing(h.ctx)
		if err != nil || empty.Version != 0 || !empty.StoredAt.IsZero() {
			h.t.Fatalf("an unwritten record read (%+v, %v), want the zero record", empty, err)
		}
		if _, ok, markErr := h.f.MarkEdgeServing(h.ctx, coord.EdgeRecord{}); markErr != nil || !ok {
			h.t.Fatalf("the first write did not land (%v, %v)", ok, markErr)
		}
		first, err := h.f.EdgeServing(h.ctx)
		if err != nil || first.StoredAt.IsZero() || !first.RememberedSince.Equal(first.StoredAt) {
			h.t.Fatalf("the first revision read (%+v, %v), want the memory begun at its stamp", first, err)
		}
		h.jump(2 * time.Hour)
		away := first
		away.Absences = []coord.EdgeAbsence{{From: first.StoredAt}}
		if _, ok, markErr := h.f.MarkEdgeServing(h.ctx, away); markErr != nil || !ok {
			h.t.Fatalf("a write at the version read did not land (%v, %v)", ok, markErr)
		}
		if _, ok, markErr := h.f.MarkEdgeServing(h.ctx, away); markErr != nil || ok {
			h.t.Fatalf("a write at a stale version landed (%v, %v)", ok, markErr)
		}
		ended, err := h.nodes(2)[1].EdgeServing(h.ctx)
		if err != nil || len(ended.Absences) != 1 || !ended.Absences[0].Until.Equal(ended.StoredAt) ||
			!ended.Absences[0].From.Equal(first.StoredAt) || !ended.RememberedSince.Equal(first.RememberedSince) {
			h.t.Fatalf("read back (%+v, %v); want the absence from %v to its own stamp, the memory begun at %v",
				ended, err, first.StoredAt, first.RememberedSince)
		}
		h.jump(time.Hour)
		if _, ok, markErr := h.f.MarkEdgeServing(h.ctx, ended); markErr != nil || !ok {
			h.t.Fatalf("a write carrying the stamps did not land (%v, %v)", ok, markErr)
		}
		carried, err := h.f.EdgeServing(h.ctx)
		if err != nil || !slices.EqualFunc(carried.Absences, ended.Absences, sameAbsence) || carried.StoredAt.Since(ended.StoredAt) <= 0 {
			h.t.Fatalf("read back (%+v, %v); want the absence %v carried and a later stamp",
				carried, err, ended.Absences)
		}
		now, err := coord.ReadStoreNow[coord.InDeliveries](h.ctx, h.f)
		if err != nil || !first.StoredAt.StoodFor(now, 3*time.Hour) {
			h.t.Fatalf("the edge's first stamp read against the deliveries bucket's clock (%v, %v): "+
				"not three hours old after three hours of it", now, err)
		}
	},
}, {
	name: "an edge record whose absence has no start, no end before the next or runs backwards is refused",
	fn: func(h *fleetHarness) {
		at := coord.StoredOn[coord.InDeliveries](h.now())
		before := coord.StoredOn[coord.InDeliveries](h.now().Add(-time.Minute))
		for _, rec := range []coord.EdgeRecord{
			{Absences: []coord.EdgeAbsence{{Until: at}}},
			{Absences: []coord.EdgeAbsence{{From: before}, {From: at}}},
			{Absences: []coord.EdgeAbsence{{From: at, Until: before}}},
		} {
			if _, ok, err := h.f.MarkEdgeServing(h.ctx, rec); err == nil || ok {
				h.t.Errorf("MarkEdgeServing(%+v) = (%v, %v), want a refusal", rec, ok, err)
			}
		}
	},
}}
