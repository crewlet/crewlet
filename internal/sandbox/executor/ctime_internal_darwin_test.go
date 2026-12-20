package executor

import (
	"os"
	"syscall"
	"testing"
)

// fileCtime is the second the file at p last changed status.
func fileCtime(t *testing.T, p string) int64 {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ctimespec.Sec
}
