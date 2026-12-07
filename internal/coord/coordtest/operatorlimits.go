package coordtest

import (
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- operator limits ------------------------------------------------------ //

var operatorLimitsCases = []fleetCase{{
	// ONE RECORD, WRITTEN AT THE VERSION READ: two operate calls that both
	// read the limits must not both write theirs, and limits no company
	// could be held to are refused before anything is stored.
	name: "the operator limits are written once and rewritten only at their version",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.OperatorLimits(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads limits found=%t (%v)", found, err)
		}
		people, seats := 50, 10
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{
			MaxPeople: &people, MaxAgentSeats: &seats, SetAt: h.now()})
		if err != nil || !ok || stored.Version == 0 || *stored.MaxPeople != 50 {
			h.t.Fatalf("SetOperatorLimits = (%+v, %v, %v)", stored, ok, err)
		}
		if _, again, againErr := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{
			MaxPeople: &people, SetAt: h.now()}); againErr != nil || again {
			h.t.Fatalf("a write that read no limits wrote over them: (%v, %v)", again, againErr)
		}
		fewer := 20
		moved := stored
		moved.MaxPeople, moved.MaxAgentSeats = &fewer, nil
		written, ok, err := h.f.SetOperatorLimits(h.ctx, moved)
		if err != nil || !ok || written.Version == stored.Version || written.MaxAgentSeats != nil {
			h.t.Fatalf("SetOperatorLimits at its version = (%+v, %v, %v)", written, ok, err)
		}
		if _, stale, staleErr := h.f.SetOperatorLimits(h.ctx, stored); staleErr != nil || stale {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.f.OperatorLimits(h.ctx)
		if err != nil || !found || *held.MaxPeople != 20 || held.MaxAgentSeats != nil ||
			held.Version != written.Version {
			h.t.Fatalf("OperatorLimits = (%+v, %v, %v), want the last write", held, found, err)
		}
		none := 0
		bad := held
		bad.MaxPeople = &none
		if _, _, err := h.f.SetOperatorLimits(h.ctx, bad); !errors.Is(err, coord.ErrInvalidOperatorLimits) {
			h.t.Fatalf("a people limit of zero = %v, want it refused", err)
		}
	},
}, {
	// THE NOTICES RIDE THE RECORD whole, read back as written with their end
	// in UTC, and a notice no member could be shown is refused before
	// anything is stored.
	name: "the operator limits carry their notices and refuse one no member could be shown",
	fn: func(h *fleetHarness) {
		ends := h.now().Add(time.Hour).In(time.FixedZone("east", 3600))
		maintenance := coord.OperatorNotice{ID: "maint-1", Kind: coord.NoticeMaintenance,
			Severity: coord.NoticeWarning, Title: "Maintenance tonight",
			Body: "Expect a short pause around 22:00 UTC.", EndsAt: &ends}
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{SetAt: h.now(),
			Notices: []coord.OperatorNotice{maintenance}})
		if err != nil || !ok {
			h.t.Fatalf("SetOperatorLimits = (%+v, %v, %v)", stored, ok, err)
		}
		held, found, err := h.f.OperatorLimits(h.ctx)
		if err != nil || !found || len(held.Notices) != 1 {
			h.t.Fatalf("OperatorLimits = (%+v, %v, %v), want the notice", held, found, err)
		}
		if got := held.Notices[0]; got.ID != "maint-1" || got.Title != maintenance.Title ||
			got.Severity != coord.NoticeWarning || got.EndsAt == nil || !got.EndsAt.Equal(ends) || got.EndsAt.Location() != time.UTC {
			h.t.Fatalf("the notice read back as %+v, want %+v", got, maintenance)
		}
		for _, tc := range []struct {
			why     string
			notices []coord.OperatorNotice
		}{
			{"an id used twice", []coord.OperatorNotice{maintenance, maintenance}},
			{"an unknown kind", []coord.OperatorNotice{{ID: "a", Kind: "outage",
				Severity: coord.NoticeInfo, Title: "t"}}},
			{"an unknown severity", []coord.OperatorNotice{{ID: "a", Kind: coord.NoticeGeneral,
				Severity: "urgent", Title: "t"}}},
			{"no title", []coord.OperatorNotice{{ID: "a", Kind: coord.NoticeGeneral,
				Severity: coord.NoticeInfo, Title: " "}}},
			{"an id with a capital", []coord.OperatorNotice{{ID: "Maint", Kind: coord.NoticeGeneral,
				Severity: coord.NoticeInfo, Title: "t"}}},
			{"one notice too many", make([]coord.OperatorNotice, coord.MaxOperatorNotices+1)},
		} {
			bad := held
			bad.Notices = tc.notices
			if _, _, err := h.f.SetOperatorLimits(h.ctx, bad); !errors.Is(err, coord.ErrInvalidOperatorLimits) {
				h.t.Errorf("notices with %s = %v, want them refused", tc.why, err)
			}
		}
	},
}}
