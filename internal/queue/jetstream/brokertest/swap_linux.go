package brokertest

import "golang.org/x/sys/unix"

// swap exchanges what stands at a and at b in one step.
func swap(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}
