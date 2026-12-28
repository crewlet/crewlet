package brokertest

import "golang.org/x/sys/unix"

// swap exchanges what stands at a and at b in one step.
func swap(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
