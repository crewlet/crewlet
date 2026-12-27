package main

import "golang.org/x/sys/unix"

// renameNoReplace moves from to to by renameat2(2) with RENAME_NOREPLACE, so
// an entry already at to, of any kind, fails the move (EEXIST) and is never
// replaced, whatever came there after a check of it.
func renameNoReplace(from, to string) error {
	return renamed(from, to, unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE))
}

// exchangeNames has what stands at a and at b change places in one step
// (RENAME_EXCHANGE), so neither name is ever missing.
func exchangeNames(a, b string) error {
	return renamed(a, b, unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE))
}
