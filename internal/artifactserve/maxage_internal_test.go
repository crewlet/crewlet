package artifactserve

import (
	"strconv"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactserve/ticket"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// A FILE'S MAX-AGE NEVER OUTLIVES ITS TICKET ON THE SERVING NODE: on a node
// half an hour ahead of the minter and on one as far behind, each measured to
// within two seconds, a ticketed file is kept for the whole seconds its ticket
// has left on the clock Open judges it on, cut down, never past an hour, and
// for none once Open there refuses it.
//
// Mutation: count the age from the node's own clock, and the node ahead
// answers none for a ticket with ten minutes left, the node behind forty.
func TestAFilesMaxAgeNeverOutlivesItsTicketOnTheServingNode(t *testing.T) {
	t.Parallel()
	minted := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	const within = 2 * time.Second
	claims := artifacts.TicketClaims{Expires: fleettime.New(func() time.Time { return minted }, nil).
		DeadlineIn(artifacts.TicketLifetime)}
	for _, off := range []time.Duration{30 * time.Minute, -30 * time.Minute} {
		var fleet time.Time
		own := func() time.Time { return fleet.Add(off) }
		codec, err := ticket.New(runtoken.OneKey("k1", "the-fleet-key"), fleettime.New(own,
			func() (time.Duration, time.Duration, bool) { return off, within, true }))
		if err != nil {
			t.Fatal(err)
		}
		h := &Handler{tickets: codec, now: own}
		for _, tc := range []struct {
			name string
			at   time.Time
			want int64
		}{
			{"just minted, held to an hour", minted, maxSubresourceAge},
			{"ten minutes left", minted.Add(50 * time.Minute), 600 + 2},
			{"a second and a half left", minted.Add(artifacts.TicketLifetime + 500*time.Millisecond), 1},
			{"passed where Open judges", minted.Add(artifacts.TicketLifetime + within), 0},
			{"long passed", minted.Add(2 * artifacts.TicketLifetime), 0},
		} {
			fleet = tc.at
			got := h.subresourceCache(claims)
			if want := "private, max-age=" + strconv.FormatInt(tc.want, 10) + ", immutable"; got != want {
				t.Errorf("%s, on a node off by %s: %q, want %q", tc.name, off, got, want)
			}
			left := claims.Expires.Until(codec.Clock())
			if passed := claims.Expires.Passed(codec.Clock()); passed != (tc.want == 0) ||
				time.Duration(tc.want)*time.Second > left {
				t.Errorf("%s, on a node off by %s: an age of %ds against %s left (passed %t) on Open's clock",
					tc.name, off, tc.want, left, passed)
			}
		}
	}
}
