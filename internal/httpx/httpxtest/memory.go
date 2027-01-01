package httpxtest

import (
	"context"
	"net"
	"sync"
)

// Memory is a listener with no socket: each connection is a net.Pipe, whose far
// end it accepts as [Memory.Dial] makes it. A server behind it can be served in a
// testing/synctest bubble, where a wait on a pipe counts as durable and one on a
// socket never does, so a case about a connection that outlives its request (an
// upgrade to a WebSocket) decides on exact instants, as [InProcess] has a plain
// request do. Nothing is buffered: a write waits until it is read.
type Memory struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

// NewMemory is a listener to serve on, and to dial until it is closed.
func NewMemory() *Memory {
	return &Memory{conns: make(chan net.Conn), done: make(chan struct{})}
}

// Accept waits for the next connection dialled.
func (l *Memory) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close ends every wait on the listener, and no connection it has made.
func (l *Memory) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

// Addr names no address.
func (l *Memory) Addr() net.Addr { return memoryAddr{} }

// Dial is a new connection's near end, once Accept has taken its far end, as an
// http.Transport's DialContext.
func (l *Memory) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	near, far := net.Pipe()
	var err error
	select {
	case l.conns <- far:
		return near, nil
	case <-l.done:
		err = net.ErrClosed
	case <-ctx.Done():
		err = ctx.Err()
	}
	_, _ = near.Close(), far.Close()
	return nil, err
}

type memoryAddr struct{}

func (memoryAddr) Network() string { return "memory" }
func (memoryAddr) String() string  { return "memory" }
