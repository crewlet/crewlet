package main

import (
	"errors"
	"os"
	"syscall"
)

// renamed is err as [os.Rename] gives one, naming both paths; nil for none.
func renamed(from, to string, err error) error {
	if err == nil {
		return nil
	}
	return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
}

// noSuchRename reports whether err is a filesystem's or a system's answer that it
// knows no such rename ([renameNoReplace], [exchangeNames]): NFS, CephFS and 9p
// answer Linux's flags with EINVAL, macOS's volumes that lack it with ENOTSUP. A plain
// rename, which replaces what stands there, is no stand-in for the first. It may stand in for the
// exchange where the file is meant to be replaced: what it displaces is then not seen
// ([replaceUnchanged]).
func noSuchRename(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported)
}
