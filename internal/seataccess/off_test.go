package seataccess_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A SEAT IS OFF ONCE ITS ACCOUNT IS IN EVERY LANE, as far as anybody knows: not while a sync
// failed, and not after a create that nobody answered.
func TestASeatIsOffOnceEveryLaneIs(t *testing.T) {
	t.Parallel()
	account := &seataccess.Account{ID: "u-1", State: seataccess.AccountActive}
	synced := func(on bool, outcome seataccess.Outcome) seataccess.LaneRecord {
		return seataccess.LaneRecord{Applied: &seataccess.Desired{Enabled: on}, Sync: &seataccess.SyncResult{At: at, Outcome: outcome}}
	}
	robot := func(lane seataccess.LaneRecord) seataccess.Record {
		return seataccess.Record{Kind: robotsKind, Handle: "sre", Account: account, Lanes: map[seataccess.Lane]seataccess.LaneRecord{robots: lane}}
	}
	suite := func(jira, confluence bool) seataccess.Record {
		return seataccess.Record{Kind: integration.KindAtlassian, Handle: "sre", Account: account, Lanes: map[seataccess.Lane]seataccess.LaneRecord{
			seataccess.LaneJira: synced(jira, seataccess.OutcomeOK), seataccess.LaneConfluence: synced(confluence, seataccess.OutcomeOK)}}
	}
	for name, tc := range map[string]struct {
		rec  seataccess.Record
		want bool
	}{
		"nothing on record":        {seataccess.Record{Kind: robotsKind}, true},
		"an account that is gone":  {seataccess.Record{Kind: robotsKind, Account: &seataccess.Account{ID: "u-1", State: seataccess.AccountClosed}}, true},
		"a create nobody answered": {seataccess.Record{Kind: robotsKind, Tried: at}, false},
		"never synced":             {seataccess.Record{Kind: robotsKind, Account: account}, false},
		"on":                       {robot(synced(true, seataccess.OutcomeOK)), false},
		"turned off":               {robot(synced(false, seataccess.OutcomeOK)), true},
		"failed since":             {robot(synced(false, seataccess.OutcomeFailed)), false},
		"waiting for a person":     {robot(synced(false, seataccess.OutcomeWaiting)), false},
		"off in one of two":        {suite(false, true), false},
		"off in both":              {suite(false, false), true},
	} {
		if got := tc.rec.Off(); got != tc.want {
			t.Errorf("%s: off = %t, want %t", name, got, tc.want)
		}
	}
}
