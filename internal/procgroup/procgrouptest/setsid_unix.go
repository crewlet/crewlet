//go:build unix

package procgrouptest

import (
	"os/exec"
	"runtime"
)

// Setsid is the shell words that start the command after them in a session of
// its own, as a process that detaches itself does: setsid(1) by its path, so
// that an empty environment finds it, and on macOS, which has none, the same
// call by the perl it ships.
func Setsid() string {
	if runtime.GOOS == "darwin" {
		return `/usr/bin/perl -MPOSIX -e 'POSIX::setsid(); exec @ARGV or die $!' --`
	}
	if path, err := exec.LookPath("setsid"); err == nil {
		return path
	}
	return "setsid"
}
