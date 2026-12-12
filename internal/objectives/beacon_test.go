package objectives_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactserve/ticket"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// beaconAt is a beacon over a recording meter on a test clock.
func beaconAt(t *testing.T) (*objectives.Beacon, *objectives.Meter, *recorded, *clock) {
	t.Helper()
	c := newClock()
	rec := newRecorded()
	m := objectives.NewMeter(rec, c.now)
	b, err := objectives.NewBeacon(m, c.now, fleettime.New(c.now, nil))
	if err != nil {
		t.Fatal(err)
	}
	return b, m, rec, c
}

// report is a plausible report of frame by viewer, its ticket minted a
// minute before now on c's own clock.
func report(c *clock, viewer, frame string, outcome objectives.ReadyOutcome, elapsed time.Duration) objectives.ReadyReport {
	return objectives.ReadyReport{Viewer: viewer, Frame: frame,
		Expires: fleettime.New(c.now, nil).DeadlineIn(artifacts.TicketLifetime - time.Minute),
		Outcome: outcome, Elapsed: elapsed}
}

// AN ADMITTED REPORT IS ONE EVENT: the histogram by outcome and one
// artifact_ready event, good or bad by the bound.
func TestAReadyReportIsOneEvent(t *testing.T) {
	t.Parallel()
	b, _, rec, c := beaconAt(t)
	if err := b.Accept(report(c, "jane", "f1", objectives.ReadyOK, 800*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := b.Accept(report(c, "jane", "f2", objectives.ReadyOK, 4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := b.Accept(report(c, "jane", "f3", objectives.ReadyFailed, time.Second)); err != nil {
		t.Fatal(err)
	}
	ready := rec.observed[key(metrics.ArtifactsReadyDuration, metrics.Attrs{"outcome": "ready"})]
	failed := rec.observed[key(metrics.ArtifactsReadyDuration, metrics.Attrs{"outcome": "failed"})]
	if len(ready) != 2 || len(failed) != 1 || ready[0] != 800*time.Millisecond {
		t.Errorf("ready %v failed %v", ready, failed)
	}
	good := rec.adds[key(metrics.ObjectivesEvents, metrics.Attrs{"objective": "artifact_ready", "outcome": "good"})]
	bad := rec.adds[key(metrics.ObjectivesEvents, metrics.Attrs{"objective": "artifact_ready", "outcome": "bad"})]
	if good != 1 || bad != 2 {
		t.Errorf("good %d bad %d: a slow ready and a failure are both bad, want 1 and 2", good, bad)
	}
}

// EACH FRAME REPORTS ONCE, so one page cannot be counted twice.
func TestEachFrameReportsOnce(t *testing.T) {
	t.Parallel()
	b, _, rec, c := beaconAt(t)
	if err := b.Accept(report(c, "jane", "f1", objectives.ReadyOK, time.Second)); err != nil {
		t.Fatal(err)
	}
	err := b.Accept(report(c, "jane", "f1", objectives.ReadyFailed, time.Second))
	if !errors.Is(err, objectives.ErrReported) {
		t.Errorf("a second report of one frame answered %v, want ErrReported", err)
	}
	if n := len(rec.observed[key(metrics.ArtifactsReadyDuration, metrics.Attrs{"outcome": "failed"})]); n != 0 {
		t.Errorf("the refused report was counted %d times", n)
	}
}

// A REPORT THAT COULD NOT HAVE BEEN MEASURED IS REFUSED and counted nowhere.
func TestAnImplausibleReportIsRefused(t *testing.T) {
	t.Parallel()
	b, _, rec, c := beaconAt(t)
	ended := report(c, "jane", "f5", objectives.ReadyOK, time.Second)
	ended.Expires = fleettime.New(c.now, nil).DeadlineIn(0)
	for name, r := range map[string]objectives.ReadyReport{
		"longer than the frame has existed": report(c, "jane", "f1", objectives.ReadyOK, 3*time.Minute),
		"a negative time":                   report(c, "jane", "f2", objectives.ReadyOK, -time.Second),
		"an outcome outside the set":        report(c, "jane", "f3", "rendered", time.Second),
		"no viewer":                         report(c, " ", "f4", objectives.ReadyOK, time.Second),
		"a ticket that has ended":           ended,
	} {
		if err := b.Accept(r); !errors.Is(err, objectives.ErrImplausible) {
			t.Errorf("%s: %v, want ErrImplausible", name, err)
		}
	}
	if len(rec.observed) != 0 || len(rec.adds) != 0 {
		t.Errorf("refused reports were counted: %v %v", rec.observed, rec.adds)
	}
	// A refused report does not spend the frame: its real report is admitted.
	if err := b.Accept(report(c, "jane", "f1", objectives.ReadyOK, time.Second)); err != nil {
		t.Errorf("the frame's plausible report after an implausible one: %v", err)
	}
}

// ONE CREDENTIAL IS HELD TO ITS RATE, and another is not charged for it.
func TestOneCredentialIsHeldToItsRate(t *testing.T) {
	t.Parallel()
	b, _, _, c := beaconAt(t)
	for i := range objectives.ReadyReportsBurst {
		if err := b.Accept(report(c, "jane", fmt.Sprintf("f%d", i), objectives.ReadyOK, time.Second)); err != nil {
			t.Fatalf("report %d inside the burst: %v", i, err)
		}
	}
	err := b.Accept(report(c, "jane", "past", objectives.ReadyOK, time.Second))
	var throttled *objectives.Throttled
	if !errors.As(err, &throttled) || throttled.RetryAfter <= 0 || throttled.RetryAfter > time.Second {
		t.Fatalf("the report past the burst: %v, want throttled for at most a second", err)
	}
	if err := b.Accept(report(c, "bob", "bob1", objectives.ReadyOK, time.Second)); err != nil {
		t.Errorf("another credential was charged for jane's reports: %v", err)
	}
	c.advance(time.Second)
	if err := b.Accept(report(c, "jane", "past", objectives.ReadyOK, time.Second)); err != nil {
		t.Errorf("a second later the bucket holds one again: %v", err)
	}
}

// THE BEACON NEEDS A METER AND THE FLEET'S TIME: a beacon judging a ticket on
// no clock would read this node's own, which a node ahead of the minter reads
// as ended early.
func TestTheBeaconNeedsAMeterAndAClock(t *testing.T) {
	t.Parallel()
	if _, err := objectives.NewBeacon(nil, nil, fleettime.New(nil, nil)); err == nil {
		t.Error("a beacon with no meter was built")
	}
	if _, err := objectives.NewBeacon(objectives.NewMeter(nil, nil), nil, fleettime.Clock{}); err == nil {
		t.Error("a beacon with no clock was built")
	}
}

// edge is a node's fleet time at the fleet's own instant at, its measure
// saying it stands off by off, to within err.
func edge(at time.Time, off, err time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at },
		func() (time.Duration, time.Duration, bool) { return off, err, true })
}

// AN HONEST REPORT IS ADMITTED WITH BOTH EDGES AT THE CAP, and one a
// nanosecond longer is not: the minter's measure errs iam.WindowClockErr late
// (its latest stamps two caps past the fleet's time) and the judge's as far
// early (its earliest reads two caps short), so the lifetime less the time
// left undercounts the true time by four caps, which the bound gives back.
//
// Mutation: drop the four caps, and the honest report is refused.
func TestAnHonestReportIsAdmittedWithBothEdgesAtTheCap(t *testing.T) {
	t.Parallel()
	minted := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	const elapsed = 10 * time.Minute
	expires := edge(minted, -iam.WindowClockErr, iam.WindowClockErr).DeadlineIn(artifacts.TicketLifetime)
	judge := edge(minted.Add(elapsed), iam.WindowClockErr, iam.WindowClockErr)
	for _, tc := range []struct {
		elapsed time.Duration
		admit   bool
	}{{elapsed, true}, {elapsed + time.Nanosecond, false}} {
		b, err := objectives.NewBeacon(objectives.NewMeter(nil, nil), nil, judge)
		if err != nil {
			t.Fatal(err)
		}
		err = b.Accept(objectives.ReadyReport{Viewer: "jane", Frame: "f1", Expires: expires,
			Outcome: objectives.ReadyOK, Elapsed: tc.elapsed})
		if admitted := err == nil; admitted != tc.admit || (!admitted && !errors.Is(err, objectives.ErrImplausible)) {
			t.Errorf("a report of %s, the true time %s: %v, want admitted %t", tc.elapsed, elapsed, err, tc.admit)
		}
	}
}

// A REPORT WHOSE TICKET OPENS IS NEVER REFUSED AS ENDED on a node ahead of
// the minter: the ticket's codec and the beacon judge its expiry on one
// fleet's time, so a node whose own clock runs half an hour ahead, measured,
// admits the report of a ticket with ten minutes left.
//
// Mutation: judge the expiry on the node's own clock, and it is refused.
func TestAReportWhoseTicketOpensIsNeverRefusedAsEndedOnANodeAhead(t *testing.T) {
	t.Parallel()
	minted := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	const ahead = 30 * time.Minute
	m := runtoken.OneKey("k1", "the-fleet-key")
	minter, err := ticket.New(m, edge(minted, 0, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	in := artifacts.TicketClaims{Artifact: artifacts.IDFor("op-1"), Version: 1, Principal: "designer",
		Lineage: "session:6f2c4d0e-8a40-4c55-9a4f-0d7f1b2a3c4d", Document: "index.html",
		Nonce: "q3yC1bRrX0m9t2vKpZ8wLg", Expires: minter.Clock().DeadlineIn(artifacts.TicketLifetime)}
	tok, err := minter.Mint(in)
	if err != nil {
		t.Fatal(err)
	}
	at := minted.Add(50*time.Minute + ahead)
	judge := fleettime.New(func() time.Time { return at },
		func() (time.Duration, time.Duration, bool) { return ahead, time.Second, true })
	server, err := ticket.New(m, judge)
	if err != nil {
		t.Fatal(err)
	}
	claims, verdict, err := server.Open(tok)
	if verdict != ticket.Valid {
		t.Fatalf("the ticket opened %v (%v) on the node ahead, want valid", verdict, err)
	}
	b, err := objectives.NewBeacon(objectives.NewMeter(nil, nil), nil, judge)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Accept(objectives.ReadyReport{Viewer: claims.Lineage, Frame: claims.Nonce,
		Expires: claims.Expires, Outcome: objectives.ReadyOK, Elapsed: 2 * time.Second}); err != nil {
		t.Errorf("a report of a ticket the node opened: %v, want admitted", err)
	}
}
