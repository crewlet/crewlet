package settingsfile

import "golang.org/x/sys/unix"

// mountedAlone reports whether something is mounted right at path, as one file given to a container
// is. A kernel before 5.8 doesn't say, and there the replacing itself is refused.
func mountedAlone(path string) bool {
	var is unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &is)
	return err == nil && is.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}
