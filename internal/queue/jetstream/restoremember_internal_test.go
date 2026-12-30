package jetstream

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// A STREAM IS HELD ONCE THE SERVERS HAVE ALL OF IT AND OF ITS CONSUMERS, each in as many copies as nats-server keeps it in: one that is
// behind, away or not there yet has no copy, and a reader that is kept by one server alone is waited for on no other.
//
// Mutations: count the streams' copies alone; want as many copies of every consumer; count a server that is behind, away or on its way.
func TestAStreamIsHeldWithItsConsumers(t *testing.T) {
	t.Parallel()
	has := &jetstream.PeerInfo{Current: true}
	held := &jetstream.ClusterInfo{Leader: "a", Replicas: []*jetstream.PeerInfo{has, has}}
	with := func(other jetstream.PeerInfo) *jetstream.ClusterInfo {
		return &jetstream.ClusterInfo{Leader: "a", Replicas: []*jetstream.PeerInfo{has, &other}}
	}
	alone := &jetstream.ClusterInfo{Leader: "a"}
	durable := jetstream.ConsumerConfig{Durable: "reader"}
	reads := func(is jetstream.ConsumerConfig, cluster *jetstream.ClusterInfo) []jsapi.Consumer {
		return []jsapi.Consumer{
			{Name: "held", Info: &jetstream.ConsumerInfo{Config: durable, Cluster: held}},
			{Name: "reader", Info: &jetstream.ConsumerInfo{Config: is, Cluster: cluster}},
		}
	}
	for name, tc := range map[string]struct {
		stream    *jetstream.ClusterInfo
		retention jetstream.RetentionPolicy
		consumers []jsapi.Consumer
		want      bool
	}{
		"nobody reads it":                          {stream: held, want: true},
		"no cluster":                               {},
		"no leader":                                {stream: &jetstream.ClusterInfo{Replicas: []*jetstream.PeerInfo{has, has, has}}},
		"one server alone":                         {stream: alone},
		"one that isn't current":                   {stream: with(jetstream.PeerInfo{})},
		"one that is behind":                       {stream: with(jetstream.PeerInfo{Current: true, Lag: 1})},
		"one that is away":                         {stream: with(jetstream.PeerInfo{Current: true, Offline: true})},
		"one that is on its way":                   {stream: with(jetstream.PeerInfo{Current: true, Pending: true})},
		"a reader everywhere":                      {stream: held, consumers: reads(durable, held), want: true},
		"a reader that nobody answers for":         {stream: held, consumers: []jsapi.Consumer{{Name: "reader"}}},
		"a reader without a leader":                {stream: held, consumers: reads(durable, &jetstream.ClusterInfo{})},
		"a reader that one server is behind on":    {stream: held, consumers: reads(durable, with(jetstream.PeerInfo{Current: true, Lag: 1}))},
		"a reader that is to be on one":            {stream: held, consumers: reads(jetstream.ConsumerConfig{Durable: "reader", Replicas: 1}, alone), want: true},
		"a reader that isn't durable":              {stream: held, consumers: reads(jetstream.ConsumerConfig{}, alone), want: true},
		"one that isn't durable, without a leader": {stream: held, consumers: reads(jetstream.ConsumerConfig{}, &jetstream.ClusterInfo{})},
		"one that isn't durable, of a queue":       {stream: held, retention: jetstream.WorkQueuePolicy, consumers: reads(jetstream.ConsumerConfig{}, alone)},
		"a stream that is short, its reader not":   {stream: alone, consumers: reads(durable, held)},
	} {
		stream := &jetstream.StreamInfo{Config: jetstream.StreamConfig{Retention: tc.retention}, Cluster: tc.stream}
		if got := allHeld(stream, tc.consumers, 3); got != tc.want {
			t.Errorf("%s: held %t, want %t", name, got, tc.want)
		}
	}
}

// NOBODY ASKS A RESTORE'S MEMBER HOW ITS STREAMS ARE, which nats-server answers from what it writes as it restores them: nothing compares
// its copies, answers for them as another member leaves, or looks for those that it no longer writes. A member of any other kind does all three.
//
// Mutations: start them in a restore too; start them for no member.
func TestNobodyAsksARestoresMemberHowItsStreamsAre(t *testing.T) {
	t.Parallel()
	other := loneMember(t).embedded
	restored := startedAlone(t, "restored", func(ctx context.Context, cfg Config) (*Coordination, error) {
		return OpenRestoreMember(ctx, cfg, true)
	}, (*Coordination).Close)
	for name, tc := range map[string]struct {
		is   *embeddedServer
		asks bool
	}{"a member": {other, true}, "a restore's": {restored.owned, false}} {
		if !tc.is.metaGroup {
			t.Fatalf("the premise: %s is in no group", name)
		}
		if copies, stops, steps := tc.is.copies != nil, tc.is.stopped != nil, tc.is.steps != nil; copies != tc.asks || stops != tc.asks || steps != tc.asks {
			t.Errorf("%s: its copies are compared: %t, its writes looked after: %t, it answers for them: %t, want %t", name, copies, stops, steps, tc.asks)
		}
	}
}
