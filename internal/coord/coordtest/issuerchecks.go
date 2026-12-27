package coordtest

import (
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// ---- the issuer checks -------------------------------------------------- //

// issuerCheckOf is a sign-in's check, last answered at minute.
func issuerCheckOf(id uuid.UUID, sealed string, minute int) coord.IssuerCheck {
	at := func() time.Time { return time.Date(2026, 12, 1, 9, minute, 0, 0, time.UTC) }
	return coord.IssuerCheck{ID: id, Sealed: sealed, Answered: fleettime.New(at, nil).Proved()}
}

// newIssuerCheck writes a new sign-in's check, failing the case on an error.
func (h *fleetHarness) newIssuerCheck(sealed string) coord.IssuerCheck {
	h.t.Helper()
	c, created, err := h.f.CreateIssuerCheck(h.ctx, issuerCheckOf(uuid.New(), sealed, 1))
	if err != nil || !created || c.Version == 0 {
		h.t.Fatalf("CreateIssuerCheck = (%+v, %v, %v)", c, created, err)
	}
	return c
}

// issuerCheck reads id's check, failing the case on an error.
func (h *fleetHarness) issuerCheck(id uuid.UUID) (coord.IssuerCheck, bool) {
	h.t.Helper()
	c, ok, err := h.f.IssuerCheck(h.ctx, id)
	if err != nil {
		h.t.Fatalf("IssuerCheck: %v", err)
	}
	return c, ok
}

var issuerCheckCases = []fleetCase{{
	name: "a check is read back under its own sign-in alone",
	fn: func(h *fleetHarness) {
		a, b := h.newIssuerCheck("sealed-a"), h.newIssuerCheck("sealed-b")
		for _, want := range []coord.IssuerCheck{a, b} {
			got, ok := h.issuerCheck(want.ID)
			if !ok || got.ID != want.ID || got.Sealed != want.Sealed || !got.Answered.Equal(want.Answered) ||
				got.Version != want.Version {
				h.t.Errorf("the check reads %+v, %v, want %+v", got, ok, want)
			}
		}
		if got, ok := h.issuerCheck(uuid.New()); ok {
			h.t.Errorf("a sign-in with no check reads %+v", got)
		}
		all, err := h.f.ListIssuerChecks(h.ctx)
		if err != nil || len(all) != 2 || all[0].ID.String() > all[1].ID.String() {
			h.t.Errorf("ListIssuerChecks = %+v, %v, want both by id", all, err)
		}
		if _, again, err := h.f.CreateIssuerCheck(h.ctx, issuerCheckOf(a.ID, "another", 2)); err != nil || again {
			h.t.Errorf("a second check for one sign-in was created: %v, %v", again, err)
		}
	},
}, {
	// A SPENT TOKEN NEVER COMES BACK: a holder that lost the duty while it asked
	// writes over nothing its successor wrote.
	name: "a check is rewritten and removed only at the version read",
	fn: func(h *fleetHarness) {
		first := h.newIssuerCheck("sealed-1")
		second := first
		second.Sealed = "sealed-2"
		moved, ok, err := h.f.UpdateIssuerCheck(h.ctx, second)
		if err != nil || !ok || moved.Version == first.Version {
			h.t.Fatalf("UpdateIssuerCheck = (%+v, %v, %v)", moved, ok, err)
		}
		if _, ok, err := h.f.UpdateIssuerCheck(h.ctx, first); err != nil || ok {
			h.t.Errorf("an update at a version that moved: %v, %v", ok, err)
		}
		if gone, err := h.f.DeleteIssuerCheck(h.ctx, first.ID, first.Version); err != nil || gone {
			h.t.Errorf("a removal at a version that moved: %v, %v", gone, err)
		}
		if got, ok := h.issuerCheck(first.ID); !ok || got.Sealed != "sealed-2" {
			h.t.Errorf("the check reads %+v, %v, want the second token", got, ok)
		}
		if gone, err := h.f.DeleteIssuerCheck(h.ctx, first.ID, moved.Version); err != nil || !gone {
			h.t.Errorf("DeleteIssuerCheck = %v, %v", gone, err)
		}
		if got, ok := h.issuerCheck(first.ID); ok {
			h.t.Errorf("a removed check reads %+v", got)
		}
		if _, ok, err := h.f.UpdateIssuerCheck(h.ctx, moved); err != nil || ok {
			h.t.Errorf("an update of a removed check: %v, %v", ok, err)
		}
	},
}, {
	name: "two that rewrite one check at once leave one of them told",
	fn: func(h *fleetHarness) {
		held := h.newIssuerCheck("sealed")
		var wg sync.WaitGroup
		wrote := make(chan string, 4)
		for i, node := range h.nodes(4) {
			wg.Go(func() {
				next := held
				next.Sealed = strings.Repeat("s", i+1)
				if _, ok, err := node.UpdateIssuerCheck(h.ctx, next); err != nil {
					h.t.Errorf("UpdateIssuerCheck: %v", err)
				} else if ok {
					wrote <- next.Sealed
				}
			})
		}
		wg.Wait()
		close(wrote)
		var told []string
		for sealed := range wrote {
			told = append(told, sealed)
		}
		if got, ok := h.issuerCheck(held.ID); !ok || len(told) != 1 || got.Sealed != told[0] {
			h.t.Errorf("%v were told they wrote, and the check reads %+v, %v", told, got, ok)
		}
	},
}, {
	name: "a check stands its whole time from its last write",
	fn: func(h *fleetHarness) {
		held := h.newIssuerCheck("sealed")
		h.jump(coord.IssuerCheckRetention - time.Minute)
		if _, ok, err := h.f.UpdateIssuerCheck(h.ctx, held); err != nil || !ok {
			h.t.Fatalf("UpdateIssuerCheck = %v, %v", ok, err)
		}
		h.jump(coord.IssuerCheckRetention - time.Minute)
		if _, ok := h.issuerCheck(held.ID); !ok {
			h.t.Error("inside its time from the second write the check is gone")
		}
	},
}, {
	name: "a check that lacks a part, or is past its bound, is refused",
	fn: func(h *fleetHarness) {
		for name, bad := range map[string]coord.IssuerCheck{
			"no id":      issuerCheckOf(uuid.Nil, "sealed", 1),
			"no token":   issuerCheckOf(uuid.New(), "", 1),
			"too long":   issuerCheckOf(uuid.New(), strings.Repeat("s", coord.MaxIssuerCheckSealed+1), 1),
			"no instant": {ID: uuid.New(), Sealed: "sealed"},
		} {
			if _, _, err := h.f.CreateIssuerCheck(h.ctx, bad); err == nil {
				h.t.Errorf("a check with %s was created", name)
			}
			bad.Version = 1
			if _, _, err := h.f.UpdateIssuerCheck(h.ctx, bad); err == nil {
				h.t.Errorf("a check with %s was written", name)
			}
		}
	},
}, {
	name: "the last pass is every node's, apart from the checks",
	fn: func(h *fleetHarness) {
		if p, ok, err := h.f.IssuerPass(h.ctx); err != nil || ok {
			h.t.Fatalf("before any pass one reads %+v, %v, %v", p, ok, err)
		}
		if err := h.f.PutIssuerPass(h.ctx, coord.IssuerPass{}); err == nil {
			h.t.Error("a pass with no instant was kept")
		}
		for _, minute := range []int{1, 7} {
			want := coord.IssuerPass{Finished: issuerCheckOf(uuid.New(), "sealed", minute).Answered}
			if err := h.f.PutIssuerPass(h.ctx, want); err != nil {
				h.t.Fatalf("PutIssuerPass: %v", err)
			}
			for _, node := range h.nodes(2) {
				if got, ok, err := node.IssuerPass(h.ctx); err != nil || !ok || !got.Finished.Equal(want.Finished) {
					h.t.Errorf("the last pass reads %+v, %v, %v, want %+v", got, ok, err, want)
				}
			}
		}
		if all, err := h.f.ListIssuerChecks(h.ctx); err != nil || len(all) != 0 {
			h.t.Errorf("the checks list %+v, %v, want none", all, err)
		}
	},
}}
