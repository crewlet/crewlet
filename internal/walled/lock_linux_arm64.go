package walled

import "golang.org/x/sys/unix"

const (
	auditArch = unix.AUDIT_ARCH_AARCH64
	muslArch  = "aarch64"

	// otherNumbers is none: a call has one number under this architecture's name.
	otherNumbers = 0
)
