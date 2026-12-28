package walled

import "golang.org/x/sys/unix"

const (
	auditArch = unix.AUDIT_ARCH_X86_64
	muslArch  = "x86_64"

	// otherNumbers is the bit in the second number that a call has here, x32's, which
	// comes under this architecture's name as well (__X32_SYSCALL_BIT).
	otherNumbers = 1 << 30
)

// otherTries are those of this architecture alone.
var otherTries = []try{
	{numberTry, func(targets) (error, error) {
		fd, _, errno := unix.Syscall(otherNumbers|unix.SYS_SOCKET, unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		return with(int(fd), wrong(errno))(nothing)
	}},
}

// numberTry is a call by its x32 number, which not every kernel has.
const numberTry = "open a socket by the call's other number"
