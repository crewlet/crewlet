package auth_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A RESOLVER OVER GIVEN ROWS NEEDS THE ROWS AND THE CLOCK their deadlines are
// judged on. Mutation: drop either refusal.
func TestAResolverOverRowsNeedsBoth(t *testing.T) {
	t.Parallel()
	if _, err := auth.LineagesOver(nil, auth.LineageSettings{}, fleettime.New(nil, nil)); err == nil {
		t.Error("a resolver was built over no rows")
	}
	if _, err := auth.LineagesOver(struct{ auth.LineageRows }{}, auth.LineageSettings{}, fleettime.Clock{}); err == nil {
		t.Error("a resolver was built on no clock")
	}
}
