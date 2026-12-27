package walled

import "golang.org/x/sys/unix"

const (
	auditArch = unix.AUDIT_ARCH_X86_64
	muslArch  = "x86_64"

	// otherNumbers is the bit in the second number that a call has here, x32's, which
	// comes under this architecture's name as well (__X32_SYSCALL_BIT).
	otherNumbers = 1 << 30
)
