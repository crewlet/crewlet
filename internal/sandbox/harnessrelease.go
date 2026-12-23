package sandbox

import (
	"context"
	"time"
)

// HarnessRan is the harness of one collected launch, as its box named it.
type HarnessRan struct {
	Harness string
	Release string
	// RunIn is the cell the box ran in, and Node the node whose host it was on, ""
	// where the run names none.
	RunIn string
	Node  string
	// Began is when the launch began, on that node's clock.
	Began time.Time
}

// HarnessReleases is told the release each collected launch's harness ran at
// ([CoordinatorOptions.Releases]), so that a new one is noticed on its first run.
type HarnessReleases interface {
	Ran(ctx context.Context, run HarnessRan)
}

// tellRelease tells it, where the box named one.
func (c *Coordinator) tellRelease(ctx context.Context, run PendingRun, release string) {
	if c.harnessReleases == nil || release == "" {
		return
	}
	c.harnessReleases.Ran(ctx, HarnessRan{Harness: run.Harness, Release: release, RunIn: run.Placement,
		Node: run.LaunchNode, Began: run.Launch.StartedAt})
}
