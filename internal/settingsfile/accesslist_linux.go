package settingsfile

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const (
	// accessList is the attribute that holds a file's access list, where it has one.
	accessList = "system.posix_acl_access"
	// attributeMost is the most the kernel keeps in one (XATTR_SIZE_MAX).
	attributeMost = 64 << 10
)

// sameAccessList gives to the access list that as has, or none: a folder may give every new file one of its own, and
// who that lets in may not have read the old one.
func sameAccessList(as, to *os.File) error {
	list := make([]byte, attributeMost)
	size, err := unix.Fgetxattr(int(as.Fd()), accessList, list)
	switch {
	case err == nil:
		return unix.Fsetxattr(int(to.Fd()), accessList, list[:size], 0)
	case !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP):
		return err
	}
	err = unix.Fremovexattr(int(to.Fd()), accessList)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	return err
}
