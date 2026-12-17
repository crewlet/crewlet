//go:build !linux

package sandbox

import (
	"context"
	"syscall"
	"time"
)

// No other platform has what a supervisor rests on, a child subreaper (go doc
// ./internal/jobsupervisor): a direct box's job there is its process group, and
// a process that left it is reached by nothing here.

func supervised(argv []string) []string { return argv }

func supervisionGap() string {
	return "a process a run detaches from its process group outlives the run on this platform"
}

func endSupervised(context.Context, boxLayout) bool { return false }

func killBelow(context.Context, boxLayout, time.Duration) {}

func killBelowPID(context.Context, string, int, time.Duration) {}

func signalBelow(boxLayout, string, syscall.Signal) {}

func endMarked(context.Context, boxLayout, time.Duration) {}
