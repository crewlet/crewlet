package procgroup

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func allSpent(ctx context.Context) ([]Spent, error) { return procfs.allSpent(ctx) }

func all(ctx context.Context, mark string) ([]Seen, error) { return procfs.all(ctx, mark) }

func unshown() (Unshown, error) { return procfs.unshown() }

// procFile reads one file of a process.
func procFile(pid int, name string) ([]byte, error) {
	return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/" + name)
}

// threadsOf names a process's threads, each by its own id.
func threadsOf(pid int) ([]string, error) {
	dir, err := os.Open("/proc/" + strconv.Itoa(pid) + "/task")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Readdirnames(-1)
}

// pidSpace is the pid namespace that this process is in, as the kernel names it.
func pidSpace() (string, error) { return os.Readlink("/proc/self/ns/pid") }

// sinceBoot is how long the machine has been up by the clock that a process's start is on: BOOTTIME, where /proc/uptime
// can be a container's own (lxcfs).
func sinceBoot() (time.Duration, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &now); err != nil {
		return 0, fmt.Errorf("reading how long the machine has been up: %w", err)
	}
	return time.Duration(now.Nano()), nil
}
