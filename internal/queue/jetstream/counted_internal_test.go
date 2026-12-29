package jetstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/logging"
)

// A START WAITS UNTIL THE METADATA GROUP COUNTS ITS MEMBER, asking again after a "no" and after no answer
// alike, and FOR ITS BOUND AT MOST. NO ANSWER IS NO "NO": where no leader said anything, that is what it ends
// with. What ends the start ends the wait too.
//
// Mutations: take no answer for a "yes", or for a "no"; forget a leader's "no" once nobody answers; wait without
// the bound; ask once without a bound of its own, and a question that was lost takes the whole wait; look at what
// ends the start before the wait alone.
func TestAStartWaitsUntilTheGroupCountsItsMember(t *testing.T) {
	t.Parallel()
	const poll, bound = 100 * time.Millisecond, countedWithin
	no := func(context.Context) (bool, error) { return false, nil }
	yes := func(context.Context) (bool, error) { return true, nil }
	lost := func(ctx context.Context) (bool, error) { <-ctx.Done(); return false, ctx.Err() }
	failed := func(context.Context) (bool, error) { return false, errors.New("no connection") }
	errOut := errors.New("it was taken out")
	for name, c := range map[string]struct {
		// says is what each ask is answered, the last one from then on.
		says []func(context.Context) (bool, error)
		// out is when the member hears that it was taken out, and left when its start is given up; zero is never.
		out, left time.Duration
		counted   bool
		want      error
		took      time.Duration
	}{
		"counted at once":              {says: []func(context.Context) (bool, error){yes}, counted: true},
		"counted at the third ask":     {says: []func(context.Context) (bool, error){no, no, yes}, counted: true, took: 2 * poll},
		"the first question got lost":  {says: []func(context.Context) (bool, error){lost, yes}, counted: true, took: time.Second + poll},
		"never counted":                {says: []func(context.Context) (bool, error){no}, took: bound},
		"no leader answers":            {says: []func(context.Context) (bool, error){lost}, want: errCountUnread, took: bound},
		"nobody can be asked":          {says: []func(context.Context) (bool, error){failed}, want: errCountUnread, took: bound},
		"a no, and then no answer":     {says: []func(context.Context) (bool, error){no, lost}, took: bound},
		"taken out while it waits":     {says: []func(context.Context) (bool, error){no}, out: 3 * poll, want: errOut, took: 3 * poll},
		"its start given up meanwhile": {says: []func(context.Context) (bool, error){no}, left: 3*poll + poll/2, want: context.Canceled, took: 3*poll + poll/2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				if c.left > 0 {
					defer time.AfterFunc(c.left, leave).Stop()
				}
				began, asks := time.Now(), 0
				counts := func(ctx context.Context) (bool, error) {
					asks++
					return c.says[min(asks, len(c.says))-1](ctx)
				}
				stopped := func() error {
					if c.out > 0 && time.Since(began) >= c.out {
						return errOut
					}
					return nil
				}
				counted, err := pollCounted(ctx, readiness{poll: poll, counted: bound}, counts, stopped)
				if counted != c.counted || !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
					t.Errorf("it ends with %v, %v, want %v, %v", counted, err, c.counted, c.want)
				}
				if took := time.Since(began); took != c.took {
					t.Errorf("it waited %s over %d asks, want %s", took, asks, c.took)
				}
			})
		})
	}
}

// ONLY THE LEADER SAYS WHO COUNTS. Every member hears the question, and one that isn't the leader has this member
// in its list a tenth of a second sooner, so its answer would end the wait too early, or late with a list of its own.
//
// Mutation: ask without LeaderOnly, and the member that isn't the leader is heard first.
func TestOnlyTheLeaderSaysWhoCounts(t *testing.T) {
	t.Parallel()
	conn, err := nats.Connect("", nats.InProcessServer(plainServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	lists := func(peers ...string) []byte {
		meta := &server.MetaClusterInfo{Peer: "leader"}
		for _, peer := range peers {
			meta.Replicas = append(meta.Replicas, &server.PeerInfo{Peer: peer})
		}
		answer, err := json.Marshal(map[string]any{"data": server.JSInfo{Meta: meta}})
		if err != nil {
			t.Error(err)
		}
		return answer
	}
	if _, err := conn.Subscribe(metaLeaderAsked, func(asked *nats.Msg) {
		var options server.JSzOptions
		if err := json.Unmarshal(asked.Data, &options); err != nil {
			t.Error(err)
		}
		if !options.LeaderOnly {
			_ = asked.Respond(lists("known to both", "known to the other alone"))
		}
		_ = asked.Respond(lists("known to both"))
	}); err != nil {
		t.Fatal(err)
	}
	for peer, want := range map[string]bool{"leader": true, "known to both": true, "known to the other alone": false} {
		if counted, err := leaderCounts(t.Context(), conn, peer); err != nil || counted != want {
			t.Errorf("the member %q: counted %v, %v, want %v", peer, counted, err, want)
		}
	}
}

// A MEMBER THAT CAN'T ASK STARTS ALL THE SAME, and says that nobody told it, not that the group doesn't count it.
// What ends the start is heard whether it asks or not.
//
// NOT PARALLEL: this reads the process's log.
//
// Mutations: end the start where the system account takes no connection; say "uncounted" of it; answer nil for a
// broker that asks nobody.
func TestAStartThatCantAskGoesOn(t *testing.T) {
	var said lines
	logging.SetFile(logging.FileSink{Writer: &said})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })
	system, err := newProcessUser("system account")
	if err != nil {
		t.Fatal(err)
	}
	// This server takes no key at all, so every connection as that user fails.
	member := func() *embeddedServer {
		return &embeddedServer{ns: plainServer(t), metaGroup: true, auth: &brokerAuth{system: system}, asksCounted: new(atomic.Bool),
			ready: readiness{poll: time.Millisecond, counted: 20 * time.Millisecond}}
	}
	if err := member().awaitCounted(t.Context(), func() error { return nil }); err != nil {
		t.Errorf("a start that can't ask ends with %v, want it to go on", err)
	}
	if unread, uncounted := said.count("jetstream_member_count_unread"), said.count("jetstream_member_uncounted"); unread != 1 || uncounted != 0 {
		t.Errorf("it says %d times that nobody told it and %d times that it isn't counted, want 1 and 0", unread, uncounted)
	}
	errOut := errors.New("it was taken out")
	leaf := &embeddedServer{leaf: true}
	for name, e := range map[string]*embeddedServer{"a member": member(), "a leaf, which asks nobody": leaf} {
		if err := e.awaitCounted(t.Context(), func() error { return errOut }); !errors.Is(err, errOut) {
			t.Errorf("%s that was taken out ends with %v, want %v", name, err, errOut)
		}
	}
}

// plainServer is a server with no JetStream, no cluster and no accounts of its own, reached in process.
func plainServer(t *testing.T) *server.Server {
	t.Helper()
	ns, err := server.NewServer(&server.Options{DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	if !ns.ReadyForConnections(30 * time.Second) {
		t.Fatal("the server never became ready")
	}
	return ns
}

// lines is the log as this process wrote it.
type lines struct {
	mu   sync.Mutex
	said bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.said.Write(p)
}

func (l *lines) count(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Count(l.said.Bytes(), []byte(event))
}
