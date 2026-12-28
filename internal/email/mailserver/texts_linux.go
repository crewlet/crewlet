package mailserver

import (
	"os"

	"golang.org/x/sys/unix"
)

// nameless is a new file in folder that never has a name, and that nobody can give one
// (O_EXCL). Not every file system has such files, as NFS has none.
func nameless(folder string) (*os.File, error) {
	f, err := os.OpenFile(folder, unix.O_TMPFILE|unix.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return unnamed(folder)
	}
	return f, nil
}
