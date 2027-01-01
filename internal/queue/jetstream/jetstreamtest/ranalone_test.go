package jetstreamtest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A SERVER THAT RAN ALONE DOESN'T JOIN A CLUSTER WITH ITS STREAMS (#4379), which that would delete, or put an empty one
// in the place of. NOR DOES ONE THAT WAS A MEMBER BEFORE: what it took alone would stay in its copy under the numbers of
// the others' messages. The start is refused before another member hears of it, and alone it goes on with all it had.
// With a new directory it is a member, and has what the others hold. So is one that ran alone and never had a stream.
//
// Not parallel, as every case that restarts a member.
//
// Mutations: start it; ask the others first; leave the mark of a store without streams.
func TestAServerThatRanAloneBringsNoStreamsIntoACluster(t *testing.T) {
	c := StartCluster(t, 3, js.Config{})
	const joins, stream = 2, "KEPT"
	name := c.Configs[joins].ServerName
	conf := jetstream.StreamConfig{Name: stream, Subjects: []string{"kept"}, Replicas: 3}
	_, api := memberAPI(t, c, 0)
	write := func(api jetstream.JetStream, body string) {
		t.Helper()
		if _, err := api.Publish(t.Context(), "kept", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	// alone runs the server of dir alone.
	alone := func(dir string, use func(jetstream.JetStream)) {
		t.Helper()
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: name, StoreDir: dir, StoreMaxBytes: c.Configs[joins].StoreMaxBytes, FleetAuth: c.Configs[joins].FleetAuth})
		if err != nil {
			t.Fatalf("start it alone: %v", err)
		}
		defer srv.Shutdown()
		conn, err := srv.Conn()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		own, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		use(own)
	}
	// has has it create the stream, as an engine does at each start: a server alone passes over one of three copies until then.
	has := func(own jetstream.JetStream) uint64 {
		t.Helper()
		single := conf
		single.Replicas = 1
		kept, err := own.CreateOrUpdateStream(t.Context(), single)
		if err != nil {
			t.Fatal(err)
		}
		return kept.CachedInfo().State.Msgs
	}
	takes := func(own jetstream.JetStream) {
		t.Helper()
		has(own)
		write(own, "taken alone")
	}
	refused := func(dir, way string) {
		t.Helper()
		member := c.Configs[joins]
		member.StoreDir = dir
		member.MayJoin = func(context.Context, jetstream.JetStream) error { return errors.New("the others were asked first") }
		srv, err := js.StartServer(t.Context(), member)
		if err == nil {
			srv.Shutdown()
		}
		if !errors.Is(err, js.ErrStoreRanAlone) || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), way) {
			t.Fatalf("its start as a member: %v, want ErrStoreRanAlone for %s and %q", err, dir, way)
		}
		for _, other := range []int{0, 1} {
			if slices.Contains(c.Servers[other].RoutePeers(), name) {
				t.Errorf("member %d has a route to it", other)
			}
		}
	}
	holds := func(dir string, want uint64) {
		t.Helper()
		alone(dir, func(own jetstream.JetStream) {
			if held := has(own); held != want {
				t.Errorf("alone again in %s it holds %d messages, want %d", dir, held, want)
			}
		})
	}

	if _, err := api.CreateStream(t.Context(), conf); err != nil {
		t.Fatal(err)
	}
	write(api, "before")
	eventually(t, time.Minute, "the member to hold the first message", func() bool {
		kept, err := api.Stream(t.Context(), stream)
		if err != nil || kept.CachedInfo().Cluster == nil || kept.CachedInfo().State.Msgs != 1 {
			return false
		}
		in := kept.CachedInfo().Cluster
		return len(in.Replicas) == 2 && !slices.ContainsFunc(in.Replicas, func(p *jetstream.PeerInfo) bool { return !p.Current || p.Lag > 0 })
	})
	c.StopMember(joins)

	never := brokertest.TempDir(t)
	alone(never, takes)
	refused(never, "restore the backup onto all servers of the new cluster at once")
	holds(never, 1)

	was := c.Configs[joins].StoreDir
	alone(was, takes)
	write(api, "taken by the others")
	refused(was, "it copies what the others hold")
	holds(was, 2)

	empty := brokertest.TempDir(t)
	alone(empty, func(jetstream.JetStream) {})
	c.Configs[joins].StoreDir = empty
	c.restartServer(t, joins)
	eventually(t, 2*time.Minute, "the member with a new directory to have both messages of the others", func() bool {
		kept, err := api.Stream(t.Context(), stream)
		if err != nil || kept.CachedInfo().Cluster == nil {
			return false
		}
		return slices.ContainsFunc(kept.CachedInfo().Cluster.Replicas, func(p *jetstream.PeerInfo) bool { return p.Name == name && p.Current && p.Lag == 0 })
	})
	c.StopMember(joins)
	c.restartServer(t, joins) // With streams of its own now, and no mark.
}
