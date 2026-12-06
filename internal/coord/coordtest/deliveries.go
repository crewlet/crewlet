package coordtest

import (
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the delivery memory ------------------------------------------------ //

var deliveryCases = []fleetCase{{
	// The memory exists so a redelivery reaching ANOTHER node, days later, is
	// still known: a node-local answer would take it for a new delivery.
	name: "a delivery one node took is remembered by every node, and one nobody took is not",
	fn: func(h *fleetHarness) {
		nodes := h.nodes(2)
		at := h.now()
		if err := nodes[0].RememberDelivery(h.ctx, "github|guid-1", at); err != nil {
			h.t.Fatalf("RememberDelivery: %v", err)
		}
		got, ok, err := nodes[1].DeliveryTaken(h.ctx, "github|guid-1")
		if err != nil || !ok || !got.Equal(at) {
			h.t.Fatalf("another node read (%v, %v, %v), want the instant it was taken", got, ok, err)
		}
		if _, ok, err := nodes[1].DeliveryTaken(h.ctx, "github|guid-2"); err != nil || ok {
			h.t.Fatalf("a delivery nobody took read as taken (%v, %v)", ok, err)
		}
	},
}, {
	// A resend is a fresh entry in the vendor's log with its own window, so
	// remembering again must move the record, or the memory lapses first.
	name: "remembering a delivery again moves its record to the later instant",
	fn: func(h *fleetHarness) {
		first, later := h.now(), h.now().Add(72*time.Hour)
		for _, at := range []time.Time{first, later} {
			if err := h.f.RememberDelivery(h.ctx, "gitlab|id-1", at); err != nil {
				h.t.Fatalf("RememberDelivery: %v", err)
			}
		}
		got, ok, err := h.f.DeliveryTaken(h.ctx, "gitlab|id-1")
		if err != nil || !ok || !got.Equal(later) {
			h.t.Fatalf("read (%v, %v, %v), want the later instant %v", got, ok, err, later)
		}
	},
}, {
	name: "an empty or oversized delivery key is refused, never filed",
	fn: func(h *fleetHarness) {
		long := strings.Repeat("k", coord.MaxDeliveryKeyBytes+1)
		for _, key := range []string{"", long} {
			if err := h.f.RememberDelivery(h.ctx, key, h.now()); err == nil {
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
				_, ok, err := node.MarkEdgeServing(h.ctx, coord.EdgeRecord{ServedAt: h.now()})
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
	name: "the edge record moves only from the version read, and reads back whole",
	fn: func(h *fleetHarness) {
		empty, err := h.f.EdgeServing(h.ctx)
		if err != nil || empty.Version != 0 || !empty.ServedAt.IsZero() {
			h.t.Fatalf("an unwritten record read (%+v, %v), want the zero record", empty, err)
		}
		first, ok, err := h.f.MarkEdgeServing(h.ctx, coord.EdgeRecord{ServedAt: h.now()})
		if err != nil || !ok {
			h.t.Fatalf("the first write did not land (%v, %v)", ok, err)
		}
		away := coord.EdgeRecord{
			ServedAt: h.now().Add(3 * time.Hour), AwayFrom: h.now(),
			AwayUntil: h.now().Add(3 * time.Hour), RememberedSince: h.now(), Version: first.Version,
		}
		if _, ok, err = h.f.MarkEdgeServing(h.ctx, away); err != nil || !ok {
			h.t.Fatalf("a write at the version read did not land (%v, %v)", ok, err)
		}
		if _, ok, err = h.f.MarkEdgeServing(h.ctx, away); err != nil || ok {
			h.t.Fatalf("a write at a stale version landed (%v, %v)", ok, err)
		}
		got, err := h.nodes(2)[1].EdgeServing(h.ctx)
		if err != nil || !got.ServedAt.Equal(away.ServedAt) || !got.AwayFrom.Equal(away.AwayFrom) ||
			!got.AwayUntil.Equal(away.AwayUntil) || !got.RememberedSince.Equal(away.RememberedSince) ||
			!got.Away() {
			h.t.Fatalf("read back (%+v, %v), want %+v", got, err, away)
		}
	},
}, {
	name: "an edge record naming no service or an absence that runs backwards is refused",
	fn: func(h *fleetHarness) {
		for _, rec := range []coord.EdgeRecord{
			{},
			{ServedAt: h.now(), AwayFrom: h.now(), AwayUntil: h.now().Add(-time.Minute)},
		} {
			if _, ok, err := h.f.MarkEdgeServing(h.ctx, rec); err == nil || ok {
				h.t.Errorf("MarkEdgeServing(%+v) = (%v, %v), want a refusal", rec, ok, err)
			}
		}
	},
}}
