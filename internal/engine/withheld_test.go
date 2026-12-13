package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE IN A MAINTENANCE MODE READS WHAT THE COMPANY IS WITHHELD (ADR-0209):
// the limits record's watch publishes nothing, so it runs in every mode, and
// the reads a withheld feature refuses are refused there rather than answered
// unavailable for the whole window.
//
// Mutation: start the watch after the maintenance return, and the node never
// learns the record.
func TestAMaintenanceModeNodeLearnsWhatTheCompanyIsWithheld(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Options{Mode: statelog.ModeMaintenance})
	fleet := e.Backends().Fleet
	limits, _, err := fleet.OperatorLimits(t.Context())
	if err != nil {
		t.Fatalf("OperatorLimits: %v", err)
	}
	limits.Withheld, limits.SetAt = []coord.Feature{coord.FeatureAuditLog}, time.Now()
	if _, ok, err := fleet.SetOperatorLimits(t.Context(), limits); err != nil || !ok {
		t.Fatalf("SetOperatorLimits = (%v, %v)", ok, err)
	}
	waitFor(t, "a maintenance node to refuse the audit log", func() bool {
		var refused *coord.FeatureWithheldError
		return errors.As(e.Withheld(coord.FeatureAuditLog), &refused)
	})
}
