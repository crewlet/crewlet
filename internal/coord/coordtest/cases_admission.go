package coordtest

import (
	"github.com/crewlet/crewlet/internal/coord"
)

// admissionCases certify the admissions, by which a node says that it may be publishing.
var admissionCases = []fleetCase{
	{name: "an admission round-trips and is withdrawn only by its own incarnation",
		fn: func(h *fleetHarness) {
			// A POSITIVE RECORD, since the absence of a publisher proves
			// nothing: one that isn't heard of may still write.
			if err := h.f.PutAdmission(h.ctx, coord.Admission{
				NodeID: "node-1", Incarnation: "node-1:a",
			}); err != nil {
				h.t.Fatalf("PutAdmission: %v", err)
			}
			admissions, err := h.f.Admissions(h.ctx)
			if err != nil || len(admissions) != 1 {
				h.t.Fatalf("Admissions = %v (err %v)", admissions, err)
			}
			if admissions[0].At.IsZero() || admissions[0].StoredAt.IsZero() {
				h.t.Fatalf("the admission reads %+v, want when it was written and stored", admissions[0])
			}

			// A LATE CLEANUP against the crashed process's identity
			// must not remove the NEWER one's.
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			if err := h.f.PutAdmission(h.ctx, coord.Admission{
				NodeID: "node-1", Incarnation: "node-1:b",
			}); err != nil {
				h.t.Fatalf("the replacement process's admission: %v", err)
			}
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			if err := h.f.ForgetAdmission(h.ctx, "node-1", "node-1:a"); err != nil {
				h.t.Fatalf("ForgetAdmission: %v", err)
			}
			admissions, err = h.f.Admissions(h.ctx)
			if err != nil || len(admissions) != 1 {
				h.t.Fatalf("a stale withdrawal removed a live admission: %v (err %v)",
					admissions, err)
			}
			if err := h.f.ForgetAdmission(h.ctx, "node-1", "node-1:b"); err != nil {
				h.t.Fatalf("withdrawing its own: %v", err)
			}
			if admissions, _ := h.f.Admissions(h.ctx); len(admissions) != 0 {
				h.t.Fatalf("%d admission(s) survive their own withdrawal", len(admissions))
			}
		}},

	{name: "an admission that names no process, or none that fits, is refused", fn: func(h *fleetHarness) {
		for _, a := range []coord.Admission{
			{Incarnation: "node-1:a"},
			{NodeID: "node-1"},
			{NodeID: "node\n1", Incarnation: "node-1:a"},
		} {
			if err := h.f.PutAdmission(h.ctx, a); err == nil {
				h.t.Errorf("PutAdmission(%+v) was taken", a)
			}
		}
		if admissions, err := h.f.Admissions(h.ctx); err != nil || len(admissions) != 0 {
			h.t.Errorf("the refused ones are kept: %v (err %v)", admissions, err)
		}
	}},
}
