package jobsupervisor

import (
	"fmt"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// orphansComeBack is whether a process whose parent died is this one's child.
const orphansComeBack = true

// near lists this process's children, which an orphan is one of.
var near = procgroup.Children

// gather makes this process the one the job's orphans are handed to. The error
// is a seccomp filter over the engine, since every kernel from 3.4 has it.
func gather() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("the kernel refused PR_SET_CHILD_SUBREAPER: %w", err)
	}
	return nil
}
