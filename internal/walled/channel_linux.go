package walled

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// pair is the two ends of a socket, neither of which any other process this one starts is
// handed.
func pair() (mine, its *os.File, err error) {
	ends, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("making a channel to a process: %w", err)
	}
	return os.NewFile(uintptr(ends[0]), "channel"), os.NewFile(uintptr(ends[1]), "channel"), nil
}
