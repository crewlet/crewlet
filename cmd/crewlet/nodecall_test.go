package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// endsWith is a context whose time is over as soon as over closes, so that a test ends a wait at a moment it knows.
type endsWith struct {
	context.Context
	over <-chan struct{}
}

func (c endsWith) Done() <-chan struct{} { return c.over }

func (c endsWith) Err() error {
	select {
	case <-c.over:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// overOnceSent is a context whose time is over as soon as the whole of the n-th call under it went out.
func overOnceSent(ctx context.Context, n int32) context.Context {
	over := make(chan struct{})
	var sent atomic.Int32
	return httptrace.WithClientTrace(endsWith{ctx, over}, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) {
			if sent.Add(1) == n {
				close(over)
			}
		}})
}

// silentNode is a server that takes every call whole and answers none, but for begun, which it sends first.
func silentNode(t *testing.T, begun string) *httptest.Server {
	t.Helper()
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if begun != "" {
			_, _ = io.WriteString(w, begun)
			_ = http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(node.Close)
	return node
}

// A NODE THAT TAKES A CALL AND GIVES NO ANSWER IS BUSY, AND ONE THAT TAKES NONE IS GONE. Every command tells them apart,
// whichever client it asks through: nobody is told to start a node that runs, or to look whether it does, and whoever
// gets no answer because nothing is there hears that as before.
//
// Mutation: say of every call without an answer that the node is to be started, or that it is busy.
func TestACommandTellsABusyNodeFromOneThatIsGone(t *testing.T) {
	t.Parallel()
	busy := silentNode(t, "")
	const gone = "http://127.0.0.1:1" // where nobody listens
	node := func(base string) *nodeClient { return &nodeClient{base: base, http: httpxtest.Pool(t)} }
	self := func(base string) selfMint { return selfMint{base: base, http: httpxtest.Pool(t)} }
	for name, tc := range map[string]struct {
		ask   func(ctx context.Context, base string) error
		start string // what it says to do where nothing is there
	}{
		"a question": {func(ctx context.Context, base string) error { return node(base).get(ctx, "/email/status", nil) }, "Start the node"},
		"a write": {func(ctx context.Context, base string) error {
			return node(base).postKeyed(ctx, "/x", "key", map[string]any{"a": 1}, nil)
		}, "Start the node"},
		"a file to send": {func(ctx context.Context, base string) error {
			return node(base).sendRaw(ctx, http.MethodPut, "/x", nil, []byte("a file"))
		}, ""},
		"an email's original": {func(ctx context.Context, base string) error {
			return node(base).saveOriginal(ctx, "/x", filepath.Join(t.TempDir(), "original.eml"))
		}, ""},
		"the secrets": {func(ctx context.Context, base string) error {
			return (&secretsClient{base: base, http: httpxtest.Pool(t)}).callWithin(ctx, http.MethodGet, "/secrets", "", nil, nil, 1, "")
		}, "check it is running"},
		"the company's settings": {func(ctx context.Context, base string) error {
			_, _, err := (&configClient{base: base, http: httpxtest.Pool(t), answerCap: 1}).Import(ctx, []byte("name: Acme"), "why")
			return err
		}, "check it is running"},
		"the accounts": {func(ctx context.Context, base string) error {
			_, err := (&iamClient{base: base, http: httpxtest.Pool(t)}).call(ctx, http.MethodGet, "/iam/people", nil, nil)
			return err
		}, ""},
		"a sign-in": {func(ctx context.Context, base string) error { _, _, err := self(base).signIn(ctx); return err }, ""},
		"a token of one's own": {func(ctx context.Context, base string) error {
			_, _, _, err := self(base).send(ctx, http.MethodGet, "/x", &http.Cookie{Name: "session", Value: "x"}, nil)
			return err
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// IT GIVES UP ONCE THE NODE HAS ALL OF THE CALL, which no time has to pass for.
			err := tc.ask(overOnceSent(t.Context(), 1), busy.URL)
			if err == nil || !strings.Contains(err.Error(), "the node at "+busy.URL+" took the request and did not finish answering within ") ||
				!strings.Contains(err.Error(), "It runs and is busy") {
				t.Errorf("a node that took it and is silent is told as %v, want as a busy one", err)
			}
			for _, wrong := range []string{"Start the node", "check it is running", "reach the node"} {
				if err != nil && strings.Contains(err.Error(), wrong) {
					t.Errorf("of a node that runs it says %q: %v", wrong, err)
				}
			}
			err = tc.ask(t.Context(), gone)
			if err == nil || !strings.Contains(err.Error(), "reach the node at "+gone+": ") || !strings.Contains(err.Error(), tc.start) ||
				strings.Contains(err.Error(), "busy") {
				t.Errorf("where nothing is there it says %v, want that no node was reached and %q", err, tc.start)
			}
		})
	}
}

// ONLY WHAT A NODE TOOK MAKES IT BUSY: a call whose time was over before it was sent, or while it was sent anew on
// another connection, reached nobody. Nor did one that went out on a connection whose other end was gone, which the
// system gives up after a time of its own.
//
// Mutation: go by the time alone, keep what an earlier connection took, or take every time that ran out for the
// command's own.
func TestACallThatNobodyTookSaysNothingOfABusyNode(t *testing.T) {
	t.Parallel()
	for name, send := range map[string]func(trace *httptrace.ClientTrace) error{
		"never sent": func(*httptrace.ClientTrace) error { return context.DeadlineExceeded },
		"sent in part": func(trace *httptrace.ClientTrace) error {
			trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
			return context.DeadlineExceeded
		},
		"being sent anew": func(trace *httptrace.ClientTrace) error {
			trace.WroteRequest(httptrace.WroteRequestInfo{})
			trace.GetConn("node.example.com:80")
			return context.DeadlineExceeded
		},
		"sent to nobody": func(trace *httptrace.ClientTrace) error {
			trace.WroteRequest(httptrace.WroteRequestInfo{})
			return &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
		},
	} {
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			return nil, send(httptrace.ContextClientTrace(r.Context()))
		})}
		err := (&nodeClient{base: "http://node.example.com", http: client}).get(t.Context(), "/email/status", nil)
		if err == nil || !strings.Contains(err.Error(), "reach the node at") || strings.Contains(err.Error(), "busy") {
			t.Errorf("%s: %v, want that no node was reached", name, err)
		}
	}
}

// THE TIME A COMMAND GIVES A NODE IS ITS CLIENT'S, and its end is the busy node's too, before an answer began as in the
// middle of one. Whoever reads it is told how long the command waited.
//
// Mutation: go by the error of the caller's own context.
func TestTheEndOfAClientsTimeIsABusyNodes(t *testing.T) {
	t.Parallel()
	for name, begins := range map[string]bool{"no answer": false, "a part of one": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				client := &http.Client{Timeout: nodeRequestTimeout, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
					if !begins {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					body, rest := io.Pipe()
					context.AfterFunc(r.Context(), func() { _ = rest.CloseWithError(r.Context().Err()) })
					return &http.Response{StatusCode: http.StatusOK, Body: body, Request: r}, nil
				})}
				err := (&nodeClient{base: "http://node.example.com", http: client}).get(t.Context(), "/email/status", nil)
				if err == nil || !strings.Contains(err.Error(), "did not finish answering within 10s. It runs and is busy") {
					t.Errorf("after the ten seconds a command waits: %v, want that the node is busy", err)
				}
			})
		})
	}
}

// roundTrip is a transport that a function stands in for.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// AN ANSWER THAT STOPS IN THE MIDDLE comes from a busy node as well, and what was read by then is no answer. An
// operator who ends the command hears nothing of the node.
//
// Mutation: hand on the body as it is, or take every end of a wait for the node's silence.
func TestAnAnswerThatStopsInTheMiddleIsABusyNodes(t *testing.T) {
	t.Parallel()
	node := silentNode(t, `{"emails": [`)
	for name, tc := range map[string]struct {
		ends func(ctx context.Context) (context.Context, func())
		busy bool
	}{
		"its time is over": {func(ctx context.Context) (context.Context, func()) {
			over := make(chan struct{})
			return endsWith{ctx, over}, func() { close(over) }
		}, true},
		"somebody ended it": {func(ctx context.Context) (context.Context, func()) { return context.WithCancel(ctx) }, false},
	} {
		ctx, end := tc.ends(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, node.URL, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := callNode(httpxtest.Pool(t), node.URL, req, "")
		if err != nil {
			t.Fatalf("%s: the answer never began: %v", name, err)
		}
		end()
		_, err = io.ReadAll(resp.Body)
		if got := errors.As(err, new(*busyNode)); err == nil || got != tc.busy {
			t.Errorf("%s: the rest of the answer ends with %v, as a busy node's: %t, want %t", name, err, got, tc.busy)
		}
		_ = resp.Body.Close()
	}
}
