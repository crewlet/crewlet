//go:build !linux

package walled

import (
	"context"
	"fmt"
	"net"
	"runtime"
)

// Process is a process behind its walls, of which there is none here.
type Process struct{}

// Start starts nothing here: every wall is Linux's, and what needs them does not go on
// without.
func Start(context.Context, Command) (*Process, error) { return nil, CanLock() }

// CanLock says here why there is no lock for a process that talks.
func CanLock() error {
	return fmt.Errorf("%w: it needs Linux, and this is %s", ErrNoLock, runtime.GOOS)
}

// Open opens nothing here.
func (*Process) Open(context.Context, *net.TCPConn) (*Channel, error) { return nil, ErrNoLock }

// Stop has nothing to stop here.
func (*Process) Stop(context.Context) error { return nil }

// Close has nothing to end here.
func (*Process) Close() error { return nil }

// Done is a process that has ended here.
func (*Process) Done() <-chan struct{} { return ended }

// Err is why there is none here.
func (*Process) Err() error { return ErrNoLock }

var ended = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Run runs nothing here.
func Run(name string, _ []string, _ Job) error {
	return fmt.Errorf("crewlet %s: %w", name, ErrNoLock)
}
