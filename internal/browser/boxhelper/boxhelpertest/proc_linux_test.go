package boxhelpertest

import (
	"os"
	"testing"

	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
)

// A PROCESS WHOSE MAIN THREAD ALONE HAS EXITED STILL HAS A COMMAND LINE, which
// the kernel shows for its other threads only: this test binary, re-executed.
//
// Mutation: read the main thread's alone, and the process reads as still
// starting until the bound.
func TestAProcessWhoseMainThreadExitedHasACommandLine(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args, err := commandLine(procgrouptest.StartExitedMainThread(t, nil))
	if err != nil || len(args) != 1 || args[0] != self {
		t.Errorf("its command line is %q (%v), want %q", args, err, self)
	}
}
