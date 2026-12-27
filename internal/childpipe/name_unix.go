//go:build unix

package childpipe

import (
	"errors"
	"fmt"
	"syscall"
)

// name is the word for the pipe at fd that a child has at descriptor at: the
// descriptor, then the pipe's device and inode, which a descriptor passed on, or
// a program started over in place, keeps.
func name(fd, at int) (string, error) {
	var pipe syscall.Stat_t
	if err := syscall.Fstat(fd, &pipe); err != nil {
		return "", err
	}
	if pipe.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return "", errors.New("not a pipe")
	}
	return fmt.Sprintf("%d:%d:%d", at, pipe.Dev, pipe.Ino), nil
}

// keep has no process this one starts hold fd.
func keep(fd int) { syscall.CloseOnExec(fd) }
