package coordtest

import (
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- a send claim's stored instant --------------------------------------- //

// A SEND CLAIM IS AGED ON THE STORE'S CLOCK, NEVER THE CLAIMING NODE'S: an
// insight's and an issue report's `sending` record is judged stale by the
// instant the store took it ([coord.Stored]), so every read hands it back,
// the held record a claim's rule is asked about included, a write's answer is
// told none, and nothing the writer put in the field, nor its own stamp, stands
// in for it. Held by equality alone, which no clock's pace decides.
var sendClaimCases = []fleetCase{{
	name: "an issue report's claim is read back with the instant its store took it",
	fn: func(h *fleetHarness) {
		claim := h.issueReport(coord.IssueReportSending, h.now())
		claim.StoredAt = coord.StoredOn[coord.InPositions](h.now().Add(-time.Hour))
		read := func() (time.Time, time.Time) {
			got, found, err := h.f.IssueReport(h.ctx, issueReportFingerprint)
			listed, lerr := h.f.ListIssueReports(h.ctx)
			if err != nil || !found || lerr != nil || len(listed) != 1 {
				h.t.Fatalf("read back: found %v, %v; listed %d, %v", found, err, len(listed), lerr)
			}
			return got.StoredAt.Shown(), listed[0].StoredAt.Shown()
		}
		sendClaimStored(h, claim.StoredAt.Shown(), claim.ClaimedAt, read, func(open func(time.Time) bool) time.Time {
			wrote, won, err := h.f.ClaimIssueReport(h.ctx, claim,
				func(held coord.IssueReport) bool { return open(held.StoredAt.Shown()) })
			if err != nil || !won {
				h.t.Fatalf("ClaimIssueReport: won %v, %v", won, err)
			}
			return wrote.StoredAt.Shown()
		})
	},
}, {
	name: "an insight's claim is read back with the instant its store took it",
	fn: func(h *fleetHarness) {
		claim := insightRecord("wake.noop_share", coord.InsightSending)
		claim.ClaimedAt, claim.StoredAt = h.now(), coord.StoredOn[coord.InPositions](h.now().Add(-time.Hour))
		read := func() (time.Time, time.Time) {
			got, found, err := h.f.InsightRecord(h.ctx, claim.Class, claim.Week)
			listed, lerr := h.f.ListInsightRecords(h.ctx)
			if err != nil || !found || lerr != nil || len(listed) != 1 {
				h.t.Fatalf("read back: found %v, %v; listed %d, %v", found, err, len(listed), lerr)
			}
			return got.StoredAt.Shown(), listed[0].StoredAt.Shown()
		}
		sendClaimStored(h, claim.StoredAt.Shown(), claim.ClaimedAt, read, func(open func(time.Time) bool) time.Time {
			wrote, won, err := h.f.ClaimInsightRecord(h.ctx, claim,
				func(held coord.InsightRecord) bool { return open(held.StoredAt.Shown()) })
			if err != nil || !won {
				h.t.Fatalf("ClaimInsightRecord: won %v, %v", won, err)
			}
			return wrote.StoredAt.Shown()
		})
	},
}}

// sendClaimStored claims twice and holds what each read and the second claim's
// rule are told: offered is the instant the writer put in the field and stamped
// its own; read answers a single read's and a listing's; claim writes, asking
// its rule about the held record's instant, and answers the write's.
func sendClaimStored(h *fleetHarness, offered, stamped time.Time, read func() (time.Time, time.Time),
	claim func(open func(time.Time) bool) time.Time) {

	h.t.Helper()
	if wrote := claim(func(time.Time) bool { return true }); !wrote.IsZero() {
		h.t.Errorf("a claim answered stored at %v: a write's answer is told no stored instant", wrote)
	}
	got, listed := read()
	switch {
	case got.IsZero() || got.Location() != time.UTC:
		h.t.Fatalf("a read answered stored at %v, want the store's instant in UTC", got)
	case got.Equal(offered) || got.Equal(stamped):
		h.t.Errorf("a read answered stored at %v: the writer's offer %v or its stamp %v stands in for "+
			"the store's", got, offered, stamped)
	case !listed.Equal(got):
		h.t.Errorf("a listing answered stored at %v and a read %v: one record, one instant", listed, got)
	}
	var asked time.Time
	claim(func(held time.Time) bool { asked = held; return true })
	if !asked.Equal(got) {
		h.t.Errorf("a claim's rule was asked about a record stored at %v, want %v, as a read answers it",
			asked, got)
	}
}
