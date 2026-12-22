//go:build !linux && !darwin

package jobsupervisor

import (
	"errors"
	"io"
	"time"
)

// Memory is nothing: no job here has a supervisor.
const Memory = 0

// reportWord names nothing: no supervisor here listens for a report.
func reportWord(int) (string, error) {
	return "", errors.New("a supervisor runs on Linux and macOS only")
}

// supervise has nothing to run on: no job starts under a supervisor here.
func supervise(time.Duration, string, []string, io.Writer) error {
	return errors.New("job-supervisor: this platform tells no process's job, so none runs under a supervisor")
}
