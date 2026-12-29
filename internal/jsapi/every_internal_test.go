package jsapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// NOTHING IS PUT ON THE WIRE FOR A CALLER THAT HAS LEFT, though its question was refused and would go on:
// a purge sent then removes what its caller was told was never asked for. Nor on an ended context at all.
//
// Mutation: have listen publish without a look at its context.
func TestNothingIsAskedForACallerThatHasLeft(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	own := "$JS." + Domain + ".API." + "STREAM.PURGE.LOG"
	if _, err := nc.Subscribe(own, func(m *nats.Msg) { _ = m.Respond([]byte("refused")) }); err != nil {
		t.Fatal(err)
	}
	onward, err := nc.SubscribeSync(everyAnswer + ">")
	if err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	refused := func(*nats.Msg) (struct{}, error) { leave(); return struct{}{}, LeaderlessInfo() }
	_, err = heard(ctx, nc, own, nil, refused)
	var out *jsprovision.StillAsked[struct{}]
	if !errors.As(err, &out) {
		t.Fatalf("premise: a refused question = %v, want it to go on", err)
	}
	if _, err := out.Next(); !errors.Is(err, context.Canceled) {
		t.Errorf("a question that goes on after its caller left = %v, want the caller's ending", err)
	}
	if _, err := heard(ctx, nc, own, nil, refused); !errors.Is(err, context.Canceled) {
		t.Errorf("a question put after its caller left = %v, want the caller's ending", err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	if n, _, err := onward.Pending(); err != nil || n != 0 {
		t.Errorf("%d questions went out for a caller that had left, %v; want none", n, err)
	}
	if n := nc.NumSubscriptions(); n > 3 { // The two here and the client's shared inbox.
		t.Errorf("%d subscriptions are left, want the test's own and the client's inbox", n)
	}
}

// WHERE NOBODY SERVES EVERY ANSWER, A REFUSED QUESTION IS OVER AT ONCE, by the refusal: waited on, each
// one asked during an election would hold its inbox until its caller's time is up.
//
// Mutation: take "nobody serves it" for silence.
func TestAQuestionNobodyServesIsOverAtOnce(t *testing.T) {
	t.Parallel()
	nc := nobodys(t)
	own := "$JS." + Domain + ".API." + "STREAM.INFO.LOG"
	if _, err := nc.Subscribe(own, func(m *nats.Msg) { _ = m.Respond([]byte("refused")) }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := heard(ctx, nc, own, nil, func(*nats.Msg) (struct{}, error) { return struct{}{}, LeaderlessInfo() })
	var out *jsprovision.StillAsked[struct{}]
	if !errors.As(err, &out) {
		t.Fatalf("premise: a refused question = %v, want it to go on", err)
	}
	if _, err := out.Next(); !errors.Is(err, ErrLeaderless) || errors.As(err, &out) {
		t.Errorf("a question that goes on where nobody serves it = %v, want the refusal, and that it is over", err)
	}
	if n := nc.NumSubscriptions(); n > 2 { // The one here and the client's shared inbox.
		t.Errorf("%d subscriptions are left, want the test's own and the client's inbox", n)
	}
}

// nobodys is a connection to a broker that serves no JetStream at all.
func nobodys(t *testing.T) *nats.Conn {
	t.Helper()
	srv, err := server.NewServer(&server.Options{ServerName: "jsapi-nobody-test", DontListen: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
	if !srv.ReadyForConnections(30 * time.Second) {
		t.Fatal("the broker did not become ready")
	}
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}
