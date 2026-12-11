package slack

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A LINK'S NONCE CLAIMS FIT THE SPENDS BUCKET: its age is the longest spend
// claim it keeps, and a longer one is refused, so every link would fail to
// mint. Mutation: lower coord.MaxSpendClaimTTL below claimAge, and this is red.
func TestALinksNonceClaimsFitTheSpendsBucket(t *testing.T) {
	t.Parallel()
	if claimAge > coord.MaxSpendClaimTTL {
		t.Errorf("an install link's claims are held %v, past the spends bucket's age "+
			"coord.MaxSpendClaimTTL %v, which refuses them", claimAge, coord.MaxSpendClaimTTL)
	}
}
