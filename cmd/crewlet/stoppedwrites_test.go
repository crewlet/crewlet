package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE ALARM GETS OUT WHERE THE STREAM NOBODY WRITES IS THE FLEET'S OWN LEASES, which a
// node's heartbeat, and what its peers know of it, are records of. On a node alone that is
// every other way to say anything, so the case reads it as an operator does.
//
// Mutation: read this node's alarms off its heartbeat, and `/fleet` says it has none.
func TestStoppedWritesAreSaidWithTheLeasesThemselvesStopped(t *testing.T) {
	t.Parallel()
	const kind = string(statelog.KindStreamWritesStopped)
	n := bootUnconfiguredWith(t, "a-test-token-long-enough-for-tier-a", func(b *config.Bootstrap) {
		b.Coordination.Type = config.CoordinationEmbeddedKV
	})
	if err := n.e.Start(t.Context()); err != nil {
		t.Fatalf("start the node: %v", err)
	}
	n.reconcile()

	// THE PREMISE: the node's heartbeat has said that nothing is wrong.
	type fleetRow struct {
		Alarms *[]struct {
			Kind string `json:"kind"`
		} `json:"alarms"`
	}
	row := func(ctx context.Context) fleetRow {
		_, body := n.getWithin(ctx, t, "/fleet")
		var fleet struct {
			Nodes []fleetRow `json:"nodes"`
		}
		_ = json.Unmarshal([]byte(body), &fleet)
		if len(fleet.Nodes) != 1 {
			return fleetRow{}
		}
		return fleet.Nodes[0]
	}
	if err := n.await("the node never said its alarms in /fleet", func(ctx context.Context) (bool, string) {
		return row(ctx).Alarms != nil, ""
	}); err != nil {
		t.Fatal(err)
	}

	queue, embedded := n.e.Backends().Queue.(*jetstream.Queue)
	if !embedded {
		t.Fatalf("the node's queue is %T, want its own broker's", n.e.Backends().Queue)
	}
	api, err := natsjs.New(queue.Conn())
	if err != nil {
		t.Fatalf("the broker's API: %v", err)
	}
	const bucket = "crewlet_leases"
	brokertest.StopWrites(t, api, n.boot.Stream.StoreDir, "KV_"+bucket, "$KV."+bucket+".filler", func(err error) bool {
		return errors.Is(err, context.DeadlineExceeded)
	})

	if err := n.await("/health never counted the alarm", func(ctx context.Context) (bool, string) {
		_, body := n.getWithin(ctx, t, "/health")
		var health struct {
			Alarms struct {
				Worst string `json:"worst"`
			} `json:"alarms"`
		}
		_ = json.Unmarshal([]byte(body), &health)
		return health.Alarms.Worst == kind, body
	}); err != nil {
		t.Fatal(err)
	}
	if said := row(t.Context()).Alarms; said == nil || len(*said) != 1 || (*said)[0].Kind != kind {
		t.Errorf("/fleet gives this node's alarms as %+v, want %s", said, kind)
	}
	// The dashboard's page and the CLI both read this one.
	if _, body := n.get(t, "/worklet/retention"); !strings.Contains(body, `"kind":"`+kind+`"`) ||
		!strings.Contains(body, "KV_"+bucket) {
		t.Errorf("the retention report doesn't name the alarm and its stream: %s", body)
	}
	_, stderr, err := cliIn(t, tokenEnviron(n.token), "retention", "status", bootstrapForURL(t, n.base))
	if err == nil || !strings.Contains(stderr, "KV_"+bucket) {
		t.Errorf("`crewlet retention status` ended with %v and said %q, want it to fail naming the stream", err, stderr)
	}
}
