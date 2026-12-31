package jetstreamtest

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	coordkv "github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// WHAT OTHERS SET STAYS where a node starts on a member that is cut off, which led the buckets it opens.
// The node has something to change on both: how long the one keeps its records, and the other's ceiling. It
// reads what they are set to of that member, asks for the change, and nobody answers; meanwhile
// the others set something else. Its next request is made of that too.
//
// Mutation: in jsapi's ChangeSettings read once, before all requests.
func TestWhatOthersSetStaysWhereANodeStartsCutOff(t *testing.T) {
	const cut, prefix, mark = 0, "started", "set-by-the-others"
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	conn, others := memberAPI(t, c, 1)
	started := start(t, "the first node", c.Servers[1], c.Configs[1], prefix)
	node := c.Client(t, cut)

	// set changes the stream called name as change says, by its leader's word of what it is set to.
	set := func(name string, change func(*jetstream.StreamConfig)) {
		t.Helper()
		eventually(t, time.Minute, "a change of "+name, func() bool {
			info, err := jsapi.LookupStream(t.Context(), started.JetStream(), name)
			if err != nil {
				return false
			}
			cfg := info.Config
			change(&cfg)
			_, err = others.UpdateStream(t.Context(), cfg)
			return err == nil
		})
	}
	duties := "KV_" + prefix + "_duties"
	set(duties, func(cfg *jetstream.StreamConfig) { cfg.MaxAge = time.Hour })
	set(natsobj.Stream, func(cfg *jetstream.StreamConfig) { cfg.MaxBytes = -1 })
	for _, name := range []string{duties, natsobj.Stream} {
		eventually(t, time.Minute, "the member to be cut off leading "+name, func() bool {
			if c.Servers[cut].LeadsStream(name) {
				return true
			}
			askToLead(t, conn, name, c.Configs[cut].ServerName)
			time.Sleep(time.Second) //fixedwait:liveness
			return c.Servers[cut].LeadsStream(name)
		})
	}

	c.Partition(t, cut)
	opened := make(chan error, 2)
	go func() {
		_, err := coordkv.Open(t.Context(), node.JetStream(), node.JetStream(), coordkv.Config{TTL: 30 * time.Second,
			Clustered: true, Replicas: 3, BucketPrefix: prefix, Reach: coordkv.InProcess})
		opened <- err
	}()
	go func() {
		_, err := natsobj.Open(t.Context(), node.JetStream(),
			natsobj.Config{Replicas: 3, Clustered: true, MaxBytes: 256 << 20, Explicit: true})
		opened <- err
	}()
	for _, name := range []string{duties, natsobj.Stream} {
		set(name, func(cfg *jetstream.StreamConfig) { cfg.Metadata[mark] = "yes" })
	}
	select {
	case err := <-opened:
		t.Fatalf("premise: a bucket was open before the others had set anything: %v", err)
	default:
	}
	c.Heal(t, cut)

	for range cap(opened) {
		if err := <-opened; err != nil {
			t.Errorf("the start: %v", err)
		}
	}
	for name, changed := range map[string]func(jetstream.StreamConfig) bool{
		duties:         func(cfg jetstream.StreamConfig) bool { return cfg.MaxAge == coord.MaxDutyTTL },
		natsobj.Stream: func(cfg jetstream.StreamConfig) bool { return cfg.MaxBytes == 256<<20 },
	} {
		is, err := jsapi.LookupStream(t.Context(), started.JetStream(), name)
		if err != nil {
			t.Fatal(err)
		}
		if is.Config.Metadata[mark] != "yes" || !changed(is.Config) {
			t.Errorf("%s keeps its records %v, up to %d bytes, with %v; want the node's change and the others'",
				name, is.Config.MaxAge, is.Config.MaxBytes, is.Config.Metadata)
		}
	}
}
