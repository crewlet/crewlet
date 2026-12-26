//go:build !linux

package settingsfile

import "os"

// sameAccessList does nothing: elsewhere an access list is no attribute that Go's libraries can read.
func sameAccessList(_, _ *os.File) error { return nil }
