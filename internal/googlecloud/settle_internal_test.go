package googlecloud

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// skewed is a node whose clock runs skew from the fleet's, its measure off by
// err within iam.WindowClockErr, read when the fleet's true time is at.
func skewed(skew, err time.Duration, at time.Time) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew + err, iam.WindowClockErr, true })
}

// written is a lane's settling for a write of reason at the fleet's true time
// at, minted as the sync mints it on a node skew off.
func written(reason string, skew, err time.Duration, at time.Time) *seataccess.Settling {
	return &seataccess.Settling{Reason: reason,
		Until: seataccess.SettleClock(skewed(skew, err, at)).DeadlineIn(settleWindow(reason))}
}

// fold is what a lane records of two settlings: the one Google applies longer.
func fold(a, b *seataccess.Settling) *seataccess.Settling {
	if a.Until.Later(b.Until).Equal(a.Until) {
		return a
	}
	return b
}

// EACH SPAN IS NEVER EARLIER THAN THE RAW TERM IT REPLACED, for every write
// the recorded settling holds, minted on a node an hour ahead and judged on
// one an hour behind, or the other way: a stale read is read again until
// observeBudget past each write (the raw lastWrite term), and a refused token
// is Google still granting until GrantSettle past each creation and grant
// (the raw CreatedAt and grant terms; a change was never one). The folds hold a grant with a quicker change after it, which
// keeps the grant, and with a longer one, which keeps the change.
//
// Mutation: drop the span's floor at the settling's own end, and a grant's
// observe bound ends seven minutes before the change folded under it.
func TestEachSpanIsNeverEarlierThanTheRawTermItReplaced(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	type write struct {
		reason string
		at     time.Time
	}
	cases := map[string][]write{
		"a creation":                   {{ReasonCreating, t0}},
		"a grant":                      {{ReasonGranting, t0}},
		"a change":                     {{ReasonApplying, t0}},
		"a grant, then a quick change": {{ReasonGranting, t0}, {ReasonApplying, t0.Add(2 * time.Minute)}},
		"a grant, then a long change":  {{ReasonGranting, t0}, {ReasonApplying, t0.Add(8 * time.Minute)}},
	}
	most := iam.WindowClockErr
	for name, writes := range cases {
		for _, skew := range []time.Duration{time.Hour, -time.Hour} {
			for _, err := range []time.Duration{-most, most} {
				var rec *seataccess.Settling
				for _, w := range writes {
					s := written(w.reason, skew, err, w.at)
					if rec == nil {
						rec = s
					} else {
						rec = fold(rec, s)
					}
				}
				for _, w := range writes {
					spans := map[time.Duration]fleettime.Deadline{observeBudget: settledBy(rec, observeBudget)}
					if w.reason != ReasonApplying {
						spans[GrantSettle] = GrantSettled(seataccess.Record{Lanes: map[seataccess.Lane]seataccess.LaneRecord{
							seataccess.LaneGoogleCloud: {Settling: rec}}})
					}
					for span, got := range spans {
						judge := seataccess.SettleClock(skewed(-skew, -err, w.at.Add(span-time.Nanosecond)))
						if got.Passed(judge) {
							t.Errorf("%s, stamped %s off: %s past the %s write passed early",
								name, skew, span, w.reason)
						}
					}
				}
			}
		}
	}
	if got := settledBy(nil, GrantSettle); !got.IsZero() {
		t.Errorf("a lane with no settling waits until %s", got.Shown())
	}
}

// AN OBSERVE WITH A SETTLING TO JUDGE AND NO FLEET CLOCK IS REFUSED, naming the
// field to set, before anything is read from Google.
func TestAnObserveWithNoFleetClockIsRefused(t *testing.T) {
	t.Parallel()
	rec := seataccess.Record{Account: &seataccess.Account{ID: "100"},
		Lanes: map[seataccess.Lane]seataccess.LaneRecord{seataccess.LaneGoogleCloud: {
			Settling: written(ReasonGranting, 0, 0, time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))}}}
	_, err := (&accessSession{}).observe(t.Context(), rec, fleettime.Clock{})
	if err == nil || !strings.Contains(err.Error(), "ObserveInput.Fleet") {
		t.Errorf("an observe with no fleet clock answered %v, want a refusal naming ObserveInput.Fleet", err)
	}
}
