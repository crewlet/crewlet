package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// THE SPENDS BUCKET IS OPENED AT THE LONGEST SPEND CLAIM'S LIFE: the broker
// reaps a record at the bucket's age on the leader's clock, so a shorter age
// drops a spent setup state's marker while a node still honours the state, and
// the store refuses the claim that asks for longer.
//
// Mutation: open it at coord.MaxClaimTTL, and this is red.
func TestTheSpendsBucketIsOpenedAtTheLongestSpendClaimsLife(t *testing.T) {
	t.Parallel()
	if got := coordinationStoresOf(&config.Bootstrap{}).fleet.MaxSpendClaimTTL; got != coord.MaxSpendClaimTTL {
		t.Errorf("the spends bucket is opened at %v, want coord.MaxSpendClaimTTL %v", got, coord.MaxSpendClaimTTL)
	}
}
