package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
)

// answeringNode answers each request with a status and a JSON body, or with its
// context's error once that has ended, as a transport does.
type answeringNode func(*http.Request) (int, string)

func (n answeringNode) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := n(req)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: req,
		Body: io.NopCloser(strings.NewReader(body))}, nil
}

// A SLOW NODE IS WAITED FOR, however long it takes: on a loaded runner a boot
// that is doing its work outlasts any bound a wait would guess, and the wait
// decides nothing by ending. The node here applies its company and lists its
// token two minutes on, four times the bound these waits once had.
//
// Mutation: give settle or bindToken a bound of its own, and this goes red.
func TestANodeSlowToSettleIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		booted := time.Now()
		node := answeringNode(func(req *http.Request) (int, string) {
			slow := time.Since(booted) < 2*time.Minute
			switch {
			case req.URL.Path == "/iam/people":
				return http.StatusCreated, `{}`
			case req.URL.Path == "/iam/node-tokens" && slow:
				return http.StatusOK, `{"tokens":[]}`
			case req.URL.Path == "/iam/node-tokens":
				return http.StatusOK, `{"tokens":[{"id":"ops","row":"held","seat":"founder"}]}`
			case slow:
				return http.StatusOK, `{"posture":"hold","applied_epoch":0}`
			}
			return http.StatusOK, `{"posture":"serve","applied_epoch":1}`
		})
		n := &unconfiguredNode{t: t, reconciler: &engine.Reconciler{}, base: "http://node.example",
			client: &http.Client{Transport: node}, timeout: func() (time.Time, bool) { return time.Time{}, false }}
		if err := n.settle(1); err != nil {
			t.Fatalf("a node that settled late: %v", err)
		}
		booted = time.Now()
		n.bindToken("ops", "founder")
	})
}

// A REQUEST STILL OPEN WHEN THE WAIT ENDS ENDS WITH IT, so a node that hangs
// fails its test with what it last said too. The node here answers once and
// then holds the next request for as long as its context lives.
//
// Mutation: ask under the test's context instead of the wait's, and this goes
// red.
func TestAWaitEndsTheRequestItHasOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		node := answeringNode(func(req *http.Request) (int, string) {
			if asked++; asked > 1 {
				<-req.Context().Done()
			}
			return http.StatusOK, `{"tokens":[]}`
		})
		ends := time.Now().Add(time.Minute)
		n := &unconfiguredNode{t: t, reconciler: &engine.Reconciler{}, base: "http://node.example",
			client: &http.Client{Transport: node}, timeout: func() (time.Time, bool) { return ends, true }}
		err := n.await("the token was never bound", func(ctx context.Context) (bool, string) {
			_, body := n.getWithin(ctx, t, "/iam/node-tokens")
			return false, body
		})
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `{"tokens":[]}`) {
			t.Fatalf("a wait on a node that hangs answered %v, want its deadline and the node's last answer", err)
		}
	})
}

// A NODE THAT NEVER GETS THERE FAILS ITS TEST WITH WHAT IT LAST SAID, its
// health and its reconcile loop's last apply, so a stuck node is told from a
// slow one without running it again.
//
// Mutation: drop either from the error, or report the answer the ended wait
// cut short, and this goes red.
func TestANodeThatNeverSettlesSaysWhatItLastDid(t *testing.T) {
	t.Parallel()
	ctx, end := context.WithCancel(t.Context())
	defer end()
	n := &unconfiguredNode{reconciler: &engine.Reconciler{}}
	asked := 0
	err := awaitUntil(ctx, "epoch 1 was never applied", func(context.Context) (bool, string) {
		if asked++; asked == 1 {
			return false, "applied_epoch 0"
		}
		end()
		return false, "the request was canceled"
	}, n.lastAttempt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a wait whose test ended answered %v, want the test's end", err)
	}
	for _, want := range []string{"epoch 1 was never applied", "applied_epoch 0", "has concluded no apply"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the wait failed with %q, which does not say %q", err, want)
		}
	}
}
