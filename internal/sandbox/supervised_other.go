//go:build !linux && !darwin

package sandbox

import (
	"context"
	"os/exec"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/jobsupervisor"
)

// No other platform has what a supervisor rests on (go doc
// ./internal/jobsupervisor): a direct box's job there is its process group, and
// a process that left it is reached by nothing here.

func supervised(_ boxLayout, argv []string) []string { return argv }

const supervisorStartWait = 0

func listen(*exec.Cmd) (*jobsupervisor.Report, error) { return &jobsupervisor.Report{}, nil }

func supervisionGap() (string, error) {
	return "a process a run detaches from its process group outlives the run on this platform", nil
}

func logUnsupervised(string, string) {}

func endSupervised(context.Context, boxLayout) bool { return false }

func killBelow(context.Context, boxLayout, time.Duration) {}

func killBelowPID(context.Context, string, int, time.Duration) {}

func signalBelow(boxLayout, string, syscall.Signal) {}

func endMarked(context.Context, boxLayout, time.Duration) {}

func logLeft(boxLayout) {}
