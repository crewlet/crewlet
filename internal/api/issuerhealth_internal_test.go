package api

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/issuercheck"
)

// A NODE THAT ASKS NOBODY SAYS SO WHERE NOBODY ELSE DOES: how many sign-ins wait, and
// what has to run. Mutation: answer on the duty's holder alone.
func TestHealthSaysThatNoNodeAsksTheIssuer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old := iamdomain.IssuerCheckedSession{Lineage: "l", PersonID: "p",
			Check: session.IssuerCheck{ID: "sign-in", Since: fleettime.New(nil, nil).Proved()}}
		watch, err := issuercheck.NewWatch(issuercheck.WatchOptions{Passes: coordmemory.NewFleet(),
			Fleet: fleettime.New(nil, nil), Grace: func() time.Duration { return 4 * time.Hour },
			Sessions: func(context.Context) ([]iamdomain.IssuerCheckedSession, bool, error) {
				return []iamdomain.IssuerCheckedSession{old}, true, nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		a := &App{issuerWatch: watch}
		if got := a.issuerChecksHealth(); got != nil {
			t.Errorf("with nothing waiting: %+v, want nothing", got)
		}
		time.Sleep(2 * time.Hour)
		if err := watch.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := a.issuerChecksHealth(); got == nil || got.Waiting != 1 || got.SignIns != 1 ||
			got.Detail != issuerWaitingDetail {
			t.Errorf("with one waiting: %+v", got)
		}
	})
}
