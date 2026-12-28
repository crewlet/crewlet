package engine

import (
	"context"
	"errors"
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
	job := func(name string, scope maintenance.Scope, keep func(context.Context, map[string]config.Module, time.Time) (int64, error)) maintenance.Job {
		return maintenance.Job{Name: name, Scope: scope, Run: func(ctx context.Context, now, _ time.Time) (int64, error) {
			company, err := e.servedFleetRevision(ctx)
			switch {
			// NO FAULT, and nothing to judge by: a fleet with no company yet,
			// and a node that is still applying the newest one.
			case errors.Is(err, maintenance.ErrNoActiveRevision), errors.Is(err, maintenance.ErrRevisionPropagating):
				log.DebugContext(ctx, "modules_not_judged", "job", name, "reason", err.Error())
				return 0, nil
			case err != nil:
				return 0, err
			}
			return keep(ctx, company.Config.Modules, now)
		}}
	}
	jobs := []maintenance.Job{job("module_files", maintenance.NodeLocal,
		func(_ context.Context, named map[string]config.Module, now time.Time) (int64, error) {
			return e.modules.Sweep(named, now.Add(-moduleFileAge))
		})}
	if e.modules.Rows == nil {
		return jobs
	}
	return append(jobs, job("module_packages", maintenance.Fleet,
		func(ctx context.Context, named map[string]config.Module, now time.Time) (int64, error) {
			return e.modules.Settle(ctx, named, now.Add(-maintenance.RevisionRetention))
		}))
}
