package toolsession_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/toolsession"
)

// A RETIRING SESSION ENDS EVERY LISTEN, ONE IN FLIGHT AND ONE SENT AFTER. A
// client holds subscriptions/listen open until its context ends, and the SDK's
// close waits for every request in flight but cancels only the listens it had
// registered as it began: one that reached the server just after hung Retire,
// and the harness run behind it, for good. Mutation: serve a listen without
// Server.listen, and neither listen ends.
func TestARetiringSessionEndsEveryListen(t *testing.T) {
	t.Parallel()
	d := &fakeDispatcher{offered: []toolsession.Tool{tool("read")}}
	session, err := host(t).Open(t.Context(), "crewlet", "", d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer session.Retire()
	began, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	signal := func(c chan struct{}) {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	session.Server().MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "subscriptions/listen" {
				return next(ctx, method, req)
			}
			signal(began)
			defer signal(ended)
			return next(ctx, method, req)
		}
	})
	await := func(c <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second): //fixedwait:liveness
			t.Fatalf("%s", what)
		}
	}

	listening(t, session)
	await(began, "the client never sent its listen")
	toolsession.EndListens(session.Server())
	await(ended, "a listen in flight as the session retired was never ended")

	listening(t, session)
	await(began, "the second client never sent its listen")
	await(ended, "a listen sent once the session was retiring was held open")
}

// listening connects a client with a handler for list changes, so it holds a
// listen open on the session, as Claude Code does.
func listening(t *testing.T, s *toolsession.Session) {
	t.Helper()
	conn, err := net.Dial("unix", s.Path())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "fake-cli", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {},
	})
	cs, err := c.Connect(t.Context(), &mcp.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
}
