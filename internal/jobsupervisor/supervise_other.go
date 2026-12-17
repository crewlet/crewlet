//go:build !linux

package jobsupervisor

import (
	"errors"
	"io"
	"time"
)

// supervise has nothing to run on: no job starts under a supervisor here.
func supervise(time.Duration, []string, io.Writer) error {
	return errors.New("job-supervisor: this platform has no child subreaper, so no job runs under a supervisor")
}
