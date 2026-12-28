package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// A GRANT ENDS WHERE A PERSON HAS TO SIGN IN AGAIN FOR IT: at a time that its server set
// once, and not at one that each renewal moves on, until nobody renewed it in time.
//
// Mutation: drop Rolls from Ends, and a grant in daily use is told as about to run out.
func TestAGrantEndsOnlyWhereNoRenewalMovesItOn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	ahead, past := now.Add(time.Hour), now.Add(-time.Hour)
	for name, c := range map[string]struct {
		grant coord.OAuthGrant
		end   time.Time
		ended bool
	}{
		"a server that names no end":         {grant: coord.OAuthGrant{}},
		"an end that stays":                  {coord.OAuthGrant{Expiry: &ahead}, ahead, false},
		"an end that stays, reached":         {coord.OAuthGrant{Expiry: &now}, now, true},
		"an end that stays, gone by":         {coord.OAuthGrant{Expiry: &past}, past, true},
		"an end that moves on":               {grant: coord.OAuthGrant{Expiry: &ahead, Rolls: true}},
		"one that moved on, and nobody came": {coord.OAuthGrant{Expiry: &past, Rolls: true}, past, true},
	} {
		end, ends := c.grant.Ends(now)
		if !end.Equal(c.end) || ends != !c.end.IsZero() || c.grant.Ended(now) != c.ended {
			t.Errorf("%s: ends at %v (%t) and has ended: %t; want %v and %t", name, end, ends, c.grant.Ended(now), c.end, c.ended)
		}
	}
}
