package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A DEVICE SIGN-IN ANOTHER NODE STARTED IS NEVER LAPSED EARLY on a node whose
// clock runs ahead of the fleet's by more than its whole life, and lapses once
// the fleet is surely a linger past its code's expiry: the record is the
// person's to read, stamped at the starting node's latest and judged at the
// reader's earliest (ADR-0203).
//
// Mutation: judge the expiry without the linger, or on the reader's own
// clock, and this is red.
func TestADeviceSignInAnotherNodeStartedIsNeverLapsedEarly(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	const within, life, linger = 2 * time.Second, 15 * time.Minute, coord.DeviceSignInLinger
	runner := fleetAt(start, -3*time.Minute, within)
	s := coord.DeviceSignIn{StartedAt: runner.Started(), ExpiresAt: runner.DeadlineIn(life)}
	ahead := func(d time.Duration) bool { return s.Lapsed(fleetAt(start.Add(d), 40*time.Minute, within)) }
	late := 2 * (within + within)

	if ahead(life) {
		t.Error("a sign-in lapsed the moment its code expired by the fleet's time, on a node 40 minutes ahead")
	}
	if ahead(life + linger) {
		t.Error("a sign-in lapsed a linger past its expiry by the fleet's time, on a node 40 minutes ahead")
	}
	if !ahead(life + linger + late) {
		t.Errorf("a sign-in still answers %s past its linger by the fleet's time", late)
	}
}
