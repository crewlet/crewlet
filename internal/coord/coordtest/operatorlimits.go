package coordtest

import (
	"context"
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
	// A STORAGE LIMIT RIDES THE RECORD with whether backups count, and one
	// below zero or past a pebibyte is refused before anything is stored.
	name: "the operator limits carry a storage limit and refuse one no store could hold",
	fn: func(h *fleetHarness) {
		gib := int64(1 << 30)
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{MaxStorageBytes: &gib,
			StorageCountsBackups: true, SetAt: h.now()})
		if err != nil || !ok || stored.MaxStorageBytes == nil || *stored.MaxStorageBytes != gib ||
			!stored.StorageCountsBackups {
			h.t.Fatalf("SetOperatorLimits = (%+v, %v, %v)", stored, ok, err)
		}
		for _, bad := range []int64{-1, coord.MaxStorageLimit + 1} {
			next := stored
			next.MaxStorageBytes = &bad
			if _, _, err := h.f.SetOperatorLimits(h.ctx, next); !errors.Is(err, coord.ErrInvalidOperatorLimits) {
				h.t.Errorf("a storage limit of %d = %v, want it refused", bad, err)
			}
		}
	},
}, {
	// A HOLD RIDES THE RECORD, read by every node through the watch: the
	// record as it stands, the marker, then each write, so lifting it reaches
	// every node as a write, and a hold with no reason or no start is refused.
	name: "the operator limits carry the company's hold, which every watch sees set and lifted",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchOperatorLimits(ctx)
		if err != nil {
			h.t.Fatalf("WatchOperatorLimits: %v", err)
		}
		if u := next(h, updates, "operator limits"); !u.Current || u.Limits != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{SetAt: h.now(),
			Hold: &coord.OperatorHold{Reason: coord.NoticeBilling, Since: h.now()}})
		if err != nil || !ok || !stored.Held() || stored.Hold.Reason != coord.NoticeBilling {
			h.t.Fatalf("SetOperatorLimits with a hold = (%+v, %v, %v)", stored, ok, err)
		}
		if u := next(h, updates, "operator limits"); u.Limits == nil || !u.Limits.Held() ||
			u.Limits.Version != stored.Version || !u.Limits.Hold.Since.Equal(h.now()) {
			h.t.Fatalf("the watch saw %+v, want the held record", u)
		}
		lifted := stored
		lifted.Hold = nil
		lifted, ok, err = h.f.SetOperatorLimits(h.ctx, lifted)
		if err != nil || !ok {
			h.t.Fatalf("lifting the hold = (%v, %v)", ok, err)
		}
		if u := next(h, updates, "operator limits"); u.Limits == nil || u.Limits.Held() ||
			u.Limits.Version != lifted.Version {
			h.t.Fatalf("the watch saw %+v, want the lifted record", u)
		}
		for _, bad := range []coord.OperatorHold{{Reason: "unpaid", Since: h.now()},
			{Reason: coord.NoticeLimit}} {
			next := lifted
			next.Hold = &bad
			if _, _, badErr := h.f.SetOperatorLimits(h.ctx, next); !errors.Is(badErr, coord.ErrInvalidOperatorLimits) {
				h.t.Errorf("a hold %+v = %v, want it refused", bad, badErr)
			}
		}
		again, err := h.f.WatchOperatorLimits(ctx)
		if err != nil {
			h.t.Fatalf("WatchOperatorLimits again: %v", err)
		}
		if u := next(h, again, "operator limits"); u.Limits == nil || u.Current ||
			u.Limits.Version != lifted.Version {
			h.t.Fatalf("a later watch's first answer = %+v, want the record as it stands", u)
		}
		if u := next(h, again, "operator limits"); !u.Current {
			h.t.Fatalf("a later watch's second answer = %+v, want the marker", u)
		}
	},
}, {
	// WITHHELD FEATURES AND THE PLAN PAGE RIDE THE RECORD, read by every node
	// through the watch as the hold is: withholding one and giving it back each
	// reach every watch as a write, and a feature no engine names is refused.
	name: "the operator limits carry withheld features and a plan page, which every watch sees change",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchOperatorLimits(ctx)
		if err != nil {
			h.t.Fatalf("WatchOperatorLimits: %v", err)
		}
		if u := next(h, updates, "operator limits"); !u.Current || u.Limits != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		const page = "https://console.example.com/companies/c1/plan"
		stored, ok, err := h.f.SetOperatorLimits(h.ctx, coord.OperatorLimits{SetAt: h.now(),
			Withheld: []coord.Feature{coord.FeatureApprovals, coord.FeatureAuditLog}, PlanPage: page})
		if err != nil || !ok || len(stored.Withheld) != 2 || stored.PlanPage != page {
			h.t.Fatalf("SetOperatorLimits withholding two features = (%+v, %v, %v)", stored, ok, err)
		}
		u := next(h, updates, "operator limits")
		if u.Limits == nil || u.Limits.Version != stored.Version {
			h.t.Fatalf("the watch saw %+v, want the record withholding two features", u)
		}
		var withheld *coord.FeatureWithheldError
		if refused := u.Limits.Withholding().Refuse(coord.FeatureAuditLog); !errors.As(refused, &withheld) ||
			withheld.PlanPage != page+"?want=audit_log" {
			h.t.Fatalf("the watched record refuses the audit log with %v, want a link to the plan page", refused)
		}
		given := stored
		given.Withheld = []coord.Feature{coord.FeatureAuditLog}
		given, ok, err = h.f.SetOperatorLimits(h.ctx, given)
		if err != nil || !ok {
			h.t.Fatalf("giving approvals back = (%v, %v)", ok, err)
		}
		u = next(h, updates, "operator limits")
		if u.Limits == nil || u.Limits.Version != given.Version ||
			u.Limits.Withholding().Refuse(coord.FeatureApprovals) != nil {
			h.t.Fatalf("the watch saw %+v, want approvals given back", u)
		}
		bad := given
		bad.Withheld = []coord.Feature{"sso"}
		if _, _, badErr := h.f.SetOperatorLimits(h.ctx, bad); !errors.Is(badErr, coord.ErrInvalidOperatorLimits) {
			h.t.Errorf("withholding a feature no engine names = %v, want it refused", badErr)
		}
	},
}, {
	// THE LAST COUNT IS THE ANSWER, whoever counted: the duty moves between
	// data nodes, and every node's object store reads the latest.
	name: "the storage count is replaced by each count and refuses one nobody could read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.StorageCount(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads a count found=%t (%v)", found, err)
		}
		east := time.FixedZone("east", 3600)
		for _, c := range []coord.StorageCount{
			{Node: "node-a", Files: 1, Bytes: 10, CountedAt: h.now().In(east)},
			{Node: "node-b", Files: 2, Bytes: 20, OtherFiles: 3, OtherBytes: 30, BackupBytes: 5,
				CountedAt: h.now().Add(time.Minute).In(east)},
		} {
			if err := h.f.RecordStorageCount(h.ctx, c); err != nil {
				h.t.Fatalf("RecordStorageCount(%+v) = %v", c, err)
			}
		}
		got, found, err := h.f.StorageCount(h.ctx)
		if err != nil || !found || got.Node != "node-b" || got.Files != 2 || got.Bytes != 20 || got.OtherFiles != 3 ||
			got.OtherBytes != 30 || got.BackupBytes != 5 || got.CountedAt.Location() != time.UTC {
			h.t.Fatalf("StorageCount = (%+v, %v, %v), want node-b's count in UTC", got, found, err)
		}
		for _, bad := range []coord.StorageCount{
			{Bytes: 1, CountedAt: h.now()},
			{Node: "a", Bytes: -1, CountedAt: h.now()},
			{Node: "a", Files: -1, CountedAt: h.now()},
			{Node: "a", OtherFiles: -1, CountedAt: h.now()},
			{Node: "a", OtherBytes: -1, CountedAt: h.now()},
			{Node: "a", Bytes: 1},
		} {
			if err := h.f.RecordStorageCount(h.ctx, bad); !errors.Is(err, coord.ErrInvalidStorageCount) {
				h.t.Errorf("RecordStorageCount(%+v) = %v, want it refused", bad, err)
			}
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
