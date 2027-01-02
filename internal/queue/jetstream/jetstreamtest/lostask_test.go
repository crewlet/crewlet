package jetstreamtest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A RECORD ASKED OF A LEADER THAT IS GONE IS ASKED FOR AGAIN ONCE ANOTHER LEADS, though
// the reader's connection never dropped and a reply as large as its largest record could
// still be crossing: 43 s for the mebibyte here, five and a half minutes for the largest.
//
// The request goes with the leader: what its member passes on to it is lost, then the
// leader's routes break and the others elect. The reader is a leaf of a member that
// stays. TRAFFIC ON THE LINK IS NO SIGN OF THE REPLY, so a case keeps some crossing.
//
// Mutation: ask nothing behind a request ([jsprovision.Timing.Crossing]), and both reads
// run out.
func TestARecordAskedOfALeaderThatIsGoneIsAskedOfTheNext(t *testing.T) {
	for _, tc := range []struct {
		name string
		busy bool
	}{{"a quiet link", false}, {"a link other traffic keeps moving", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := withFreshPorts(t.Context(), t, "partitionable cluster with leaf listeners",
				func(ctx context.Context, name string) (*Cluster, error) {
					return startPartitionable(ctx, t, 3, js.Config{}, name, ways{leaves: true, read: true})
				})
			const stream, subject, body = "CREWLET_LOST_ASK", "crewlet.lostask.a", "the record"
			member := c.Client(t, 0)
			if err := member.EnsureDomainStream(t.Context(), js.DomainStream{Name: stream,
				Subjects: []string{"crewlet.lostask.>"}, MaxBytes: 16 << 20, MaxMessageBytes: 1 << 20,
				Duplicates: 2 * time.Minute}); err != nil {
				t.Fatal(err)
			}
			log, err := member.DomainLog(t.Context(), stream)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := log.Append(t.Context(), subject, "", nil, []byte(body)); err != nil {
				t.Fatal(err)
			}
			_, api := memberAPI(t, c, 0)
			info, err := api.Stream(t.Context(), stream)
			if err != nil {
				t.Fatal(err)
			}
			leads := slices.IndexFunc(c.Configs, func(cfg js.Config) bool {
				return cfg.ServerName == info.CachedInfo().Cluster.Leader
			})
			if leads < 0 {
				t.Fatalf("%s is led by %q, no member here", stream, info.CachedInfo().Cluster.Leader)
			}
			stays := (leads + 1) % len(c.Servers)

			leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf",
				LeafURLs: c.LeafURLs()[stays : stays+1], Replicas: 3, FleetAuth: fleetAuth()})
			if err != nil {
				t.Fatalf("start a leaf of member %d: %v", stays, err)
			}
			t.Cleanup(leaf.Shutdown)
			q, err := leaf.Client(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
			far, err := q.DomainLog(t.Context(), stream)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, held, err := far.At(t.Context(), 1); err != nil || !held {
				t.Fatalf("the record reads (%v, %v) across the leaf's link with its leader there", held, err)
			}
			if tc.busy {
				keepMoving(t, c.Servers[stays], leaf)
			}

			lost := c.Lose(t, stays, leads)
			// Inside the 43 s a request is otherwise waited for.
			ctx, cancel := context.WithTimeout(t.Context(), 38*time.Second)
			defer cancel()
			type read struct {
				body string
				err  error
			}
			done := make(chan read, 1)
			go func() {
				_, got, _, held, err := far.At(ctx, 1)
				if err == nil && !held {
					err = errors.New("the log holds no such record")
				}
				done <- read{string(got), err}
			}()
			poll := time.NewTicker(10 * time.Millisecond) //fixedwait:liveness
			defer poll.Stop()
			for !lost(jsapitest.MsgGet(stream)) {
				select {
				case <-poll.C:
				case r := <-done:
					t.Fatalf("the read answered (%q, %v) before its request was lost", r.body, r.err)
				}
			}
			c.Partition(t, leads)
			if r := <-done; r.err != nil || r.body != body {
				t.Errorf("the record read (%q, %v) once another member led, want it", r.body, r.err)
			}
			if err := q.Link(); err != nil {
				t.Errorf("the reader's link reads %v, so more was lost than a request", err)
			}
		})
	}
}

// keepMoving has small messages cross from a member to its leaf until the case ends.
func keepMoving(t *testing.T, member, leaf *js.Server) {
	t.Helper()
	const subject = "lostask.busy"
	near, err := member.Conn()
	if err != nil {
		t.Fatal(err)
	}
	far, err := leaf.Conn()
	if err != nil {
		t.Fatal(err)
	}
	heard := make(chan struct{}, 1)
	if _, err := far.Subscribe(subject, func(*nats.Msg) {
		select {
		case heard <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		every := time.NewTicker(10 * time.Millisecond) //fixedwait:simulated steady small traffic
		defer every.Stop()
		for {
			select {
			case <-stop:
				return
			case <-every.C:
				_ = near.Publish(subject, make([]byte, 1<<10))
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
		near.Close()
		far.Close()
	})
	select {
	case <-heard:
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("no traffic ever crossed the leaf's link")
	}
}
