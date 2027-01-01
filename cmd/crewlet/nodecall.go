package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// callNode sends req to the running node at base. EVERY COMMAND THAT ASKS ONE GOES THROUGH HERE, since what it
// tells of a call without an answer depends on how far the call came. Nothing took it: lost says what to do
// then, as starting the node. The node took it: that one runs, and whoever is told to start it looks for a
// fault that isn't there ([busyNode]).
func callNode(client *http.Client, base string, req *http.Request, lost string) (*http.Response, error) {
	began := time.Now()
	// WHETHER THE WHOLE OF IT WENT OUT, on the connection that it was sent on last: a call can be sent anew.
	var took atomic.Bool
	trace := &httptrace.ClientTrace{
		GetConn:      func(string) { took.Store(false) },
		WroteRequest: func(sent httptrace.WroteRequestInfo) { took.Store(sent.Err == nil) },
	}
	late := func(err error) error {
		// ONLY THE END OF THE COMMAND'S OWN TIME: a connection that the system gives up timed out as well, and has
		// nobody at its other end.
		if !took.Load() || !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return &busyNode{base: base, waited: time.Since(began), err: err}
	}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err == nil {
		resp.Body = lateAnswer{resp.Body, late}
		return resp, nil
	}
	if err = late(err); errors.As(err, new(*busyNode)) {
		return nil, err
	}
	if lost != "" {
		lost = "\n\n" + lost
	}
	return nil, fmt.Errorf("reach the node at %s: %w%s", base, err, lost)
}

// busyNode is a call that a node took and didn't answer, or not to the end, in the time its command had for it.
// ASKED AGAIN IT MAY ANSWER. What it did with a write is as unknown as without any answer ([noAnswer]), so that
// asking again is right is for the command to say.
type busyNode struct {
	base   string
	waited time.Duration
	err    error
}

func (b *busyNode) Error() string {
	return fmt.Sprintf("the node at %s took the request and did not finish answering within %s. It runs and is busy: give "+
		"it a moment before you ask again, or pass -api to name another one", b.base, statelog.Spoken(b.waited))
}

func (b *busyNode) Unwrap() error { return b.err }

// lateAnswer is the body of a node's answer, whose end can come too late as well.
type lateAnswer struct {
	io.ReadCloser
	late func(error) error
}

func (a lateAnswer) Read(p []byte) (int, error) {
	n, err := a.ReadCloser.Read(p)
	if err != nil {
		err = a.late(err)
	}
	return n, err
}
