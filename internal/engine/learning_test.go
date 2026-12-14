package engine_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
)

// reflecting reports whether e has built the reflect dispatcher, which the
// seats it holds hand their turns' reflection wakes to.
func reflecting(_ *testing.T, e *engine.Engine) bool { return engine.Reflects(e) }

// THE FIRST COMPANY ON AN UNCONFIGURED NODE REFLECTS: boot builds the
// dispatcher only for a company it already has, so the first apply on a fresh
// node (from the dashboard or the first PUT /config) must build it, not only
// swap the workers behind one.
func TestTheFirstCompanyOnAnUnconfiguredNodeReflects(t *testing.T) {
	t.Parallel()
	e := unconfiguredEngine(t)
	if reflecting(t, e) {
		t.Fatal("an unconfigured node built a dispatcher before it has an " +
			"org to resolve seats against")
	}
	if _, _, err := e.Apply(t.Context(), parsedCompany(t, companyDoc), time.Now()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !reflecting(t, e) {
		t.Fatal("the first company applied to a fresh node reflects on no turn " +
			"until the process restarts")
	}
}
