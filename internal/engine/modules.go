package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/maintenance"
)

// moduleFileAge is how long a node's own copy of a package no revision it runs
// names stays: a file handed to a node waits there for the change that names
// it, and a person installs it the day they add it, or means to that week.
const moduleFileAge = 7 * 24 * time.Hour

// moduleJobs keeps the packages of the modules the fleet's revision names, and
// lets go of the others.
//
// THE COMPANY'S COPIES GO WITH THE SETTINGS THAT NAMED THEM: a package is
// removed once the fleet's revision has not named it for as long as a revision
// is kept ([maintenance.RevisionRetention]), so going back to one needs no
// registry. A NODE'S OWN go in a week: another is read from the object store.
func (e *Engine) moduleJobs() []maintenance.Job {
	if e.modules == nil {
		return nil
	}
	named := func(ctx context.Context) (map[string]config.Module, error) {
		company, err := e.servedFleetRevision(ctx)
		if err != nil {
			return nil, err
		}
		return company.Config.Modules, nil
	}
	jobs := []maintenance.Job{{Name: "module_files", Scope: maintenance.NodeLocal,
		Run: func(ctx context.Context, now, _ time.Time) (int64, error) {
			modules, err := named(ctx)
			if err != nil {
				return 0, err
			}
			return e.modules.Sweep(modules, now.Add(-moduleFileAge))
		}}}
	if e.modules.Rows == nil {
		return jobs
	}
	return append(jobs, maintenance.Job{Name: "module_packages", Scope: maintenance.Fleet,
		Run: func(ctx context.Context, now, _ time.Time) (int64, error) {
			modules, err := named(ctx)
			if err != nil {
				return 0, err
			}
			return e.modules.Settle(ctx, modules, now.Add(-maintenance.RevisionRetention))
		}})
}
