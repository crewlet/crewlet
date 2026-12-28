package engine

import (
	"testing"
	"time"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
)

// NO COMPANY TO JUDGE BY IS NO FAULT: a node that nobody configured, and one
// that is still applying the newest revision, let go of no package and report
// no failure, or every change of the settings would log one.
func TestNoPackageGoesByACompanyTheFleetIsNotOn(t *testing.T) {
	t.Parallel()
	fleet := &rosterFleet{memoryFleet: coordmem.NewFleet()}
	// Without a place for its files, a job that judges fails.
	e := &Engine{backends: &Backends{Fleet: fleet}, modules: &modulekeep.Packages{}}
	quiet := func(when string) {
		for _, job := range e.moduleJobs() {
			if gone, err := job.Run(t.Context(), time.Now(), time.Now()); err != nil || gone != 0 {
				t.Errorf("%s, %s let go of %d and says %v", when, job.Name, gone, err)
			}
		}
	}
	quiet("with nothing activated")
	activate(t, fleet, "rev-1")
	quiet("while the node applies the revision")
}
