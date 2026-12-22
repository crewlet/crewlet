package programtest_test

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/programtest"
)

// A PROGRAM RUNS THE MOMENT IT IS WRITTEN, whatever this process is forking
// meanwhile. Eight goroutines fork beside 64 programs written and run at once:
// the forks are the point, since only a descriptor a fork took refuses the run.
//
// Mutation: write without the fork lock, and a share of the programs is
// refused as the file being busy.
func TestAProgramRunsTheMomentItIsWritten(t *testing.T) {
	t.Parallel()
	stop := make(chan struct{})
	var forkers sync.WaitGroup
	for range 8 {
		forkers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = exec.Command("/bin/sh", "-c", ":").Run() //nolint:noctx // a fork, not a subject
				}
			}
		})
	}
	t.Cleanup(func() { close(stop); forkers.Wait() })

	dir := t.TempDir()
	var runs sync.WaitGroup
	refused := make(chan error, 64)
	for i := range 64 {
		runs.Go(func() {
			path := filepath.Join(dir, "program-"+strconv.Itoa(i))
			err := programtest.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700)
			if err == nil {
				err = exec.Command(path).Run() //nolint:noctx // the program's one run
			}
			if err != nil {
				refused <- err
			}
		})
	}
	runs.Wait()
	close(refused)
	if n := len(refused); n > 0 {
		t.Fatalf("%d of 64 programs could not be run the moment they were written: %v", n, <-refused)
	}
}
