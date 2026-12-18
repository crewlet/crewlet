package procgroup

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
)

var diagMu sync.Mutex

// Diag appends one line, stamped with the real clock (which a synctest bubble
// does not move), to $CREWLET_DIAG_DIR/<pid>.log. A throwaway diagnosis only.
func Diag(format string, args ...any) {
	dir := os.Getenv("CREWLET_DIAG_DIR")
	if dir == "" {
		return
	}
	var tv syscall.Timeval
	_ = syscall.Gettimeofday(&tv)
	diagMu.Lock()
	defer diagMu.Unlock()
	f, err := os.OpenFile(filepath.Join(dir, strconv.Itoa(os.Getpid())+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%d.%06d pid %d: %s\n", tv.Sec, tv.Usec, os.Getpid(), fmt.Sprintf(format, args...))
}
