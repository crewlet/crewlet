package walled

import "golang.org/x/sys/unix"

const (
	auditArch = unix.AUDIT_ARCH_AARCH64
	muslArch  = "aarch64"

	// otherNumbers is none: a call has one number under this architecture's name.
	otherNumbers = 0
)

// otherTries are those of this architecture alone.
var otherTries []try

// numberTry is a call by a second number, which there is not.
const numberTry = ""
