package main

import "golang.org/x/sys/unix"

// renameNoReplace is rename_linux.go's, by renamex_np(2) with RENAME_EXCL.
func renameNoReplace(from, to string) error {
	return renamed(from, to, unix.RenamexNp(from, to, unix.RENAME_EXCL))
}

// exchangeNames is rename_linux.go's, by renamex_np(2) with RENAME_SWAP.
func exchangeNames(a, b string) error {
	return renamed(a, b, unix.RenamexNp(a, b, unix.RENAME_SWAP))
}
