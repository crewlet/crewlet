//go:build darwin

package executor

import (
	"os/signal"
	"syscall"
)

// rebuildHoldsData: macOS holds no process to a data limit ([holdData]).
const rebuildHoldsData = false

// fileSizeSignalIgnored says whether this process ignores SIGXFSZ, as Go's
// runtime set it: macOS has no /proc to read the kernel's mask from.
func fileSizeSignalIgnored() (bool, error) { return signal.Ignored(syscall.SIGXFSZ), nil }
