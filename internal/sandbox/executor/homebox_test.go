package executor_test

import (
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// homeBox is a box a runner reaches through its HomeFiles, staged writes and
// reach beyond the home included, which a test's wrapper embeds so its
// runner's HomeFiles takes it and reaches through it.
type homeBox interface {
	sandbox.Sandbox
	sandboxtest.StagedWrites
	sandboxtest.BeyondHome
}

// asHomeBox is box as a [homeBox]: every box a test wraps is one.
func asHomeBox(box sandbox.Sandbox) homeBox { return box.(homeBox) }
