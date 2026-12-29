package kv

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
)

// WHETHER THE RECORD STANDS IS WHAT MOST OF THE MEMBERS SAY. However many puts ask of it at once, each is told, though
// the leader compares none of them while another's answer is on its way. And a member that lost the others says of no
// record that it stands, though a read there still answers it for some seconds: they may have written a later one, and
// an object named on that word could be in a store that nobody looks into any more.
//
// Mutations: answer [FleetStore.ObjectBackendsStand] by a read of the record; publish past [settledBucket.settle].
func TestWhetherTheRecordStandsIsWhatMostOfTheMembersSay(t *testing.T) {
	t.Parallel()
	ctx, c := t.Context(), jetstreamtest.StartPartitionableCluster(t, 3, js.Config{})
	on := func(i int) *FleetStore {
		t.Helper()
		nc, err := c.Servers[i].Conn()
		if err != nil {
			t.Fatalf("member %d: connect: %v", i, err)
		}
		t.Cleanup(nc.Close)
		client, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("member %d: client: %v", i, err)
		}
		return openFleetOf(t, client, "stands", func(cfg *FleetConfig) { cfg.Clustered, cfg.Replicas = true, 3 })
	}
	first := on(0)
	record, ok, err := first.SetObjectBackends(ctx, coord.ObjectBackends{
		In: coord.ObjectBackend{Settings: json.RawMessage(`{"backend":"nats"}`)}})
	if err != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
	}
	leader := slices.IndexFunc(c.Configs, func(cfg js.Config) bool {
		return cfg.ServerName == streamOf(ctx, t, first.js, bucketStream(first.positions)).Cluster.Leader
	})
	if leader < 0 {
		t.Fatal("premise: no member leads the register")
	}
	f := on(leader)

	const puts = 64
	var asked sync.WaitGroup
	for range puts {
		asked.Go(func() {
			if stands, askErr := f.ObjectBackendsStand(ctx, record.Version); askErr != nil || !stands {
				t.Errorf("one of %d that ask at once is told (%v, %v), want that it stands", puts, stands, askErr)
			}
		})
	}
	asked.Wait()

	c.Partition(t, leader)
	if held, found, readErr := f.ObjectBackends(ctx); readErr != nil || !found || held.Version != record.Version {
		t.Fatalf("premise: the member that lost the others reads (%+v, %v, %v), want the record it had", held, found, readErr)
	}
	alone, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if stands, askErr := f.ObjectBackendsStand(alone, record.Version); askErr == nil {
		t.Errorf("a member that lost the others says of the record: stands %v, want no answer", stands)
	}
	c.Heal(t, leader)
	back, cancelBack := context.WithTimeout(ctx, time.Minute)
	defer cancelBack()
	for {
		stands, askErr := f.ObjectBackendsStand(back, record.Version)
		if askErr == nil && stands {
			break
		}
		if back.Err() != nil {
			t.Fatalf("with the others back the record that nobody changed is said to stand: (%v, %v)", stands, askErr)
		}
		time.Sleep(100 * time.Millisecond) //fixedwait:liveness
	}
}

// WHAT A PUT ASKS IS SMALL whatever the version it asks of, and each writes over the last one's.
func TestWhatAPutAsksIsOneSmallEntry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFleetOf(t, jsOf(embeddedNATS(t)), "asks", func(*FleetConfig) {})
	record, ok, err := f.SetObjectBackends(ctx, coord.ObjectBackends{
		In: coord.ObjectBackend{Settings: json.RawMessage(`{"backend":"nats"}`)}})
	if err != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
	}
	for range 3 {
		if stands, askErr := f.ObjectBackendsStand(ctx, record.Version); askErr != nil || !stands {
			t.Fatalf("ObjectBackendsStand = (%v, %v)", stands, askErr)
		}
	}
	entry, err := f.positions.Get(ctx, coord.ObjectBackendsStandKey())
	if err != nil || string(entry.Value()) != strconv.FormatUint(record.Version, 10) {
		t.Fatalf("what a put asked reads (%+v, %v), want the version it asked of", entry, err)
	}
	k, _ := declaredClass(positionsHolding, coord.ObjectBackendsStandKey())
	if widest := len(strconv.FormatUint(math.MaxUint64, 10)); widest > k.class.bound {
		t.Errorf("the longest version is %d bytes, past the %d its class holds", widest, k.class.bound)
	}
}
