package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
)

// A NODE THAT RUNS KNOWS WHAT THE COMPANY IS WITHHELD (ADR-0209): it follows the
// limits record from its boot on, so a use of a withheld feature is refused there
// rather than answered unavailable.
//
// Mutation: never start the watch, and the node never learns the record.
func TestARunningNodeLearnsWhatTheCompanyIsWithheld(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{})
	fleet := e.Backends().Fleet
	limits, _, err := fleet.OperatorLimits(t.Context())
	if err != nil {
		t.Fatalf("OperatorLimits: %v", err)
	}
	limits.Withheld, limits.SetAt = []coord.Feature{coord.FeatureAuditLog}, time.Now()
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), limits); err != nil || !ok {
		t.Fatalf("SetOperatorLimits = (%v, %v)", ok, err)
	}
	waitFor(t, "the node to refuse the audit log", func() bool {
		var refused *coord.FeatureWithheldError
		return errors.As(e.Withheld(coord.FeatureAuditLog), &refused)
	})
}
