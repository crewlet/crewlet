package seataccess_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// fleetAt is a clock reading t with no measure: both edges t itself.
func fleetAt(t time.Time) fleettime.Clock { return fleettime.New(func() time.Time { return t }, nil) }

// node is one node of a fleet: its clock runs skew from the fleet's, and its
// measure of that is off by err, known within fleettime.WindowClockErr.
type node struct{ skew, err time.Duration }

// clock is n's fleet time when the fleet's true time is at.
func (n node) clock(at time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(n.skew) },
		func() (time.Duration, time.Duration, bool) { return n.skew + n.err, fleettime.WindowClockErr, true })
}

// nodes are an hour ahead, an hour behind and true, each measure off by its
// whole bound either way.
func nodes() []node {
	var out []node
	for _, skew := range []time.Duration{time.Hour, -time.Hour, 0} {
		for _, err := range []time.Duration{-fleettime.WindowClockErr, fleettime.WindowClockErr} {
			out = append(out, node{skew: skew, err: err})
		}
	}
	return out
}

// syncOn is one pass of h's sync on node n at the fleet's true time at.
func (h *harness) syncOn(t *testing.T, c *config.Company, n node, at time.Time) {
	t.Helper()
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Fleet: n.clock(at), Vendor: h.v, Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger,
		Sink: h.sink, Pass: "pass", By: "reconcile loop",
		Now: func() time.Time { return at.Add(n.skew) },
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

// settlingCompany is sre on the robots at level, with a Google Cloud server bound, as
// whose lane the cases read the tool: a module's is always the engine's own,
// so its tool reads live once nothing settles.
func settlingCompany(level string) *config.Company {
	c := company(&config.RoleConnection{Enabled: yes(), Level: level})
	c.MCPServers = []config.MCPServer{{Name: "gcp", Transport: config.TransportHTTP,
		URL: "https://mcp.gcp.example.com/", Shared: org.Off(),
		SeatCredentials: []config.SeatCredential{{Kind: "google_cloud", Key: "Authorization"}}}}
	return c
}

// A SETTLING IS NEVER CLEARED EARLY ON ANOTHER NODE, AND LATE BY AT MOST FOUR
// CAPS: the syncing node converts its vendor's guess at receipt, whichever of
// two nodes an hour apart syncs and judges, so the lane's tool waits through
// the vendor's whole window after the write and reads live within
// 4·fleettime.WindowClockErr of its end.
//
// Mutation: judge ToolOf on the judging node's raw clock, or mint the
// settling from the vendor's raw instant, and an hour's skew clears it early.
func TestASettlingIsNeverClearedEarlyOnAnotherNode(t *testing.T) {
	t.Parallel()
	const why, window = "the vendor is still applying the grant", 10 * time.Minute
	c := settlingCompany("a")
	want, _ := seataccess.DesiredOf(c, &c.Roles[0], robots)
	late := 4 * fleettime.WindowClockErr
	for _, stamp := range nodes() {
		h := newHarness()
		h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
			seataccess.OpCreate: {Reason: why, Until: at.Add(stamp.skew).Add(window)}}
		h.syncOn(t, c, stamp, at)
		lane := h.record(t).Lanes[robots]
		for _, judge := range nodes() {
			for name, tc := range map[string]struct {
				at     time.Time
				tool   seataccess.ToolState
				reason string
			}{
				"a nanosecond before the window ends": {at.Add(window - time.Nanosecond), seataccess.ToolWaiting, why},
				"four caps past it":                   {at.Add(window + late), seataccess.ToolLive, ""},
			} {
				tool, reason := seataccess.ToolOf(c, seataccess.LaneGoogleCloud, want, lane.Observed, lane.Settling, judge.clock(tc.at))
				if tool != tc.tool || reason != tc.reason {
					t.Errorf("synced on %+v, judged on %+v %s: tool %q (%q), want %q (%q)",
						stamp, judge, name, tool, reason, tc.tool, tc.reason)
				}
			}
		}
	}
}

// A SETTLING IS CONVERTED ONCE, AT RECEIPT: a later pass on a node an hour
// off keeps the deadline the receiving node minted exactly, so no node ever
// measures the vendor's guess again on its own reading.
//
// Mutation: re-mint the recorded settling on each pass's reading, and the
// later pass moves it by the hour between the nodes.
func TestASettlingIsConvertedOnceAtReceipt(t *testing.T) {
	t.Parallel()
	c := settlingCompany("a")
	h := newHarness()
	ahead, behind := node{skew: time.Hour}, node{skew: -time.Hour}
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpCreate: {Reason: "applying", Until: at.Add(ahead.skew).Add(10 * time.Minute)}}
	h.syncOn(t, c, ahead, at)
	minted := h.record(t).Lanes[robots].Settling
	if minted == nil || !minted.Until.Equal(seataccess.SettleClock(ahead.clock(at)).DeadlineIn(10*time.Minute)) {
		t.Fatalf("the receiving node recorded %+v, want its own reading plus the vendor's ten minutes", minted)
	}
	h.v.Settle = nil
	h.syncOn(t, c, behind, at.Add(time.Minute))
	if kept := h.record(t).Lanes[robots].Settling; kept == nil || !kept.Until.Equal(minted.Until) {
		t.Errorf("a quiet pass on another node recorded %+v, want %s kept as minted", kept, minted.Until.Shown())
	}
}

// THE LANE KEEPS WHAT ITS VENDOR APPLIES LONGEST: a quicker write after a
// grant never cuts the grant's wait short, and a longer one extends it.
//
// Mutation: record the newest step's settling in place of the longer one, and
// the grant's wait ends at the change's.
func TestALaneKeepsTheSettlingThatEndsLast(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpCreate: {Reason: "granting", Until: at.Add(10 * time.Minute)}}
	h.syncOn(t, settlingCompany("a"), node{}, at)
	grant := h.record(t).Lanes[robots].Settling

	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpLevel: {Reason: "changing", Until: at.Add(time.Minute).Add(3 * time.Minute)}}
	h.syncOn(t, settlingCompany("b"), node{}, at.Add(time.Minute))
	if got := h.record(t).Lanes[robots].Settling; got == nil || got.Reason != "granting" || !got.Until.Equal(grant.Until) {
		t.Fatalf("after a quicker change the lane waits on %+v, want the grant's %+v", got, grant)
	}

	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpLevel: {Reason: "changing", Until: at.Add(2 * time.Minute).Add(20 * time.Minute)}}
	h.syncOn(t, settlingCompany("a"), node{}, at.Add(2*time.Minute))
	want := seataccess.SettleClock(node{}.clock(at.Add(2 * time.Minute))).DeadlineIn(20 * time.Minute)
	if got := h.record(t).Lanes[robots].Settling; got == nil || got.Reason != "changing" || !got.Until.Equal(want) {
		t.Errorf("after a longer change the lane waits on %+v, want the change's to %s", got, want.Shown())
	}
}

// A LANE TURNED OFF RECORDS ITS SETTLING, for the write a vendor's read-back
// bound counts from, while its tool reads off.
//
// Mutation: drop the settling of a lane now off, and the record loses it.
func TestALaneTurnedOffRecordsItsSettling(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpCreate: {Reason: "granting", Until: at.Add(10 * time.Minute)}}
	h.syncOn(t, settlingCompany("a"), node{}, at)
	off := company(&config.RoleConnection{Enabled: no(), Level: "a"})
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpDisable: {Reason: "disabling", Until: at.Add(time.Minute).Add(20 * time.Minute)}}
	h.syncOn(t, off, node{}, at.Add(time.Minute))
	lane := h.record(t).Lanes[robots]
	disabled := seataccess.SettleClock(node{}.clock(at.Add(time.Minute))).DeadlineIn(20 * time.Minute)
	if lane.Settling == nil || lane.Settling.Reason != "disabling" || !lane.Settling.Until.Equal(disabled) {
		t.Fatalf("the lane turned off recorded %+v, want its disable's settling", lane.Settling)
	}
	want, _ := seataccess.DesiredOf(off, &off.Roles[0], robots)
	if tool, _ := seataccess.ToolOf(off, seataccess.LaneGoogleCloud, want, lane.Observed, lane.Settling,
		fleetAt(at.Add(time.Minute))); tool != seataccess.ToolOff {
		t.Errorf("the tool of a lane turned off reads %q, want off", tool)
	}
}

// A STEP THAT FAILS AFTER ITS WRITE KEEPS ITS SETTLING: the vendor applies
// what it wrote whatever came after, so the lane waits on it as on a step
// that succeeded, and the sync still fails.
//
// Mutation: take a step's settling only when it succeeded, and the lane
// records none.
func TestAStepThatFailsAfterItsWriteKeepsItsSettling(t *testing.T) {
	t.Parallel()
	h := newHarness()
	h.v.Settle = map[seataccess.Op]*seataccess.StepSettling{
		seataccess.OpCreate: {Reason: "granting", Until: at.Add(10 * time.Minute)}}
	h.v.Refuse = map[seataccess.Op]*seataccess.Refusal{
		seataccess.OpCreate: {Said: "the vendor's read-back did not show the grant"}}
	h.syncOn(t, settlingCompany("a"), node{}, at)
	lane := h.record(t).Lanes[robots]
	if lane.Sync == nil || lane.Sync.Outcome != seataccess.OutcomeFailed {
		t.Fatalf("the lane's sync is %+v, want it failed: the case's own premise", lane.Sync)
	}
	granted := seataccess.SettleClock(node{}.clock(at)).DeadlineIn(10 * time.Minute)
	if lane.Settling == nil || lane.Settling.Reason != "granting" || !lane.Settling.Until.Equal(granted) {
		t.Fatalf("the failed step's lane recorded %+v, want its write's settling", lane.Settling)
	}
}

// A SETTLING ENCODES BYTE FOR BYTE AS ITS TIME DID: the ledger's records keep
// their bytes across the retype to a fleet deadline.
func TestASettlingEncodesAsItsTimeDid(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 10, 29, 12, 10, 0, 123456789, time.UTC)
	got, err := json.Marshal(seataccess.Settling{Reason: "applying", Until: fleetAt(until).DeadlineIn(0)})
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"reason":"applying","until":"2026-10-29T12:10:00.123456789Z"}`
	if string(got) != golden {
		t.Errorf("a settling encodes as %s, want %s", got, golden)
	}
	var back seataccess.Settling
	if err := json.Unmarshal([]byte(golden), &back); err != nil || !back.Until.Equal(fleetAt(until).DeadlineIn(0)) {
		t.Errorf("the golden bytes decode to %+v, %v", back, err)
	}
}

// A SYNC WITH NO FLEET CLOCK IS REFUSED, naming the field to set: a settling
// is minted and judged only in fleet time.
func TestASyncWithNoFleetClockIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness()
	_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Vendor: h.v, Open: seataccess.OpenInput{Config: settlingCompany("a")}, Ledger: h.ledger,
		Sink: h.sink, Pass: "pass", By: "reconcile loop", Now: func() time.Time { return at },
	})
	if err == nil || !strings.Contains(err.Error(), "SyncInput.Fleet") {
		t.Errorf("a sync with no fleet clock answered %v, want a refusal naming SyncInput.Fleet", err)
	}
	if len(h.v.Applied) != 0 {
		t.Errorf("a refused sync took %q", h.v.Applied)
	}
}
