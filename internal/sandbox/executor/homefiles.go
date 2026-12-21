package executor

import (
	"context"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// homeFiles is [sandbox.ThroughHomeFiles] of box: every file of it as a runner
// reaches it, the home's own through the links the person keeps them by, as
// the harness reading them does. EVERY ENTRY TAKES IT FIRST (box =
// homeFiles(box)), so no runner reads, writes or streams a home file around
// it (TestEveryRunnerEntryReachesItsBoxThroughHomeFiles).
func homeFiles(box sandbox.Sandbox) sandbox.Sandbox { return sandbox.ThroughHomeFiles(box) }

// clearStaged removes what home writes killed between their stage and their
// rename left in box's home ([sandbox.HomeFiles.ClearStaged]), from the clear
// before a launch alone: a launch is the home's only writer while it runs, so
// no write is under way. A CLEAR REFUSED NEVER FAILS THE LAUNCH: a run may
// plant a link, or what is no record, where the records lie, so the clear
// says so and removes whatever stands there unread, the stages it named left
// beside their files, rather than refuse every later turn in a kept home.
func clearStaged(ctx context.Context, box sandbox.Sandbox) error {
	h, ok := box.(*sandbox.HomeFiles)
	if !ok {
		return nil
	}
	err := h.ClearStaged(ctx)
	if err == nil {
		return nil
	}
	log.WarnContext(ctx, "executor_home_staged_not_cleared", "sandbox_id", box.ID(), "error", err.Error())
	p := PathsFor(box)
	return execOK(ctx, box, clearLaunchFiles(p.WorkDir(), h.RecordsDir()), "removing the home writes' records "+
		"the clear refused")
}
