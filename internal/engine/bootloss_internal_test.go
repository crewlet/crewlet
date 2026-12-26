package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// A BOOT THAT FAILS ON A BROKER CONNECTION NATS CLOSED FOR GOOD SAYS WHY.
//
// The server restarts with its credentials rotated, refusing the node's on
// the reconnect and the attempt after, and the boot then reaches its first
// step needing the broker, whose own error says only that the connection is
// closed. The failed boot must carry both the classified sentence recorded on
// the queue (the cause, and the setting to change) and the step's error (where
// the boot stopped). Borrowed backends, opened exactly as OpenBackends does,
// so the boot is `crewlet run`'s.
//
// Mutation: drop lostDuring from New's failure path and the classified half
// goes red.
func TestABootThatLosesItsBrokerConnectionSaysWhy(t *testing.T) {
	t.Parallel()
	const token = "the-one-this-node-holds"
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
		o.Authorization = token
	})
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Type = config.StreamNATS
	b.Stream.URL = srv.URL()
	b.Stream.Token = token
	b.Coordination.Type = config.CoordinationEmbeddedKV
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
	lost, ok := back.Queue.(brokerLoss)
	if !ok {
		t.Fatalf("the stream is %T, which has no connection to lose", back.Queue)
	}

	// THE OPERATOR'S GESTURE, then a wait for the loss it records: the boot
	// must meet a recorded loss.
	srv.RestartAs(func(o *server.Options) { o.Authorization = "rotated" })
	select {
	case <-lost.Lost():
	case <-time.After(30 * time.Second):
		t.Fatal("the server refused the node's credentials twice and the " +
			"queue recorded no loss: the case staged nothing")
	}

	_, err = New(t.Context(), Options{Bootstrap: &b, Backends: back})
	if err == nil {
		t.Fatal("a boot over a broker connection closed for good succeeded")
	}
	for _, want := range []string{"closed this node's connection for good",
		"Authorization Violation", "stream.token", srv.HostPort()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the boot failed with %q, which does not say %q: the step's "+
				"own error reached the operator and the cause did not", err, want)
		}
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("the boot error %q carries the token the node signs in with", err)
	}
	// AND THE STEP'S OWN ERROR beside it, still in the chain for a caller
	// that asks: the cause says what to change, the step where the boot was.
	if !errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("the boot error %q no longer carries the failing step's own "+
			"error (nats: connection closed)", err)
	}
}

// A START THAT ANOTHER MEMBER'S BROKER KEEPS FROM ENDING NAMES THAT MEMBER: the step it stopped at
// only knows of a stream without a leader. One that failed for anything else, or beside members that
// all write their lists, says what it said.
//
// Mutation: name nobody, or name one for whatever a start failed at.
func TestAStartNamesTheMemberThatRefusesIt(t *testing.T) {
	t.Parallel()
	lapsed := &jsprovision.NoLeader{Group: "runs", Err: context.DeadlineExceeded}
	for name, tc := range map[string]struct {
		unlisted []string
		err      error
		says     string
	}{
		"one refuses":                       {[]string{"node-b"}, lapsed, "while \"node-b\" no longer writes its list of streams"},
		"two do":                            {[]string{"node-b", "node-c"}, lapsed, "while \"node-b\" and \"node-c\" no longer write their lists of streams"},
		"nobody does":                       {nil, lapsed, ""},
		"one does, and it isn't what fails": {[]string{"node-b"}, errStoreDown, ""},
	} {
		got := refusedDuring(t.Context(), &comparedQueue{unlisted: tc.unlisted}, tc.err)
		if !errors.Is(got, tc.err) || (tc.says == "") != (got == tc.err) || !strings.Contains(got.Error(), tc.says) { //nolint:errorlint // Whether it is the same one.
			t.Errorf("%s: %v, want %v and %q", name, got, tc.err, tc.says)
		}
	}
}
