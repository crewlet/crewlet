package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A COMPANY THAT LOST ITS SERVERS GOES ON WITH ONE: a backup of three, which kept each stream in three copies and were told to, comes back onto
// a server with a broker of its own, a new one or one of the three with all that it holds. It has what was written before the backup and nothing
// of after, its agent and new work, each stream once, and nobody waits for the lost ones: the trim counts one node, and the agent doesn't wait
// for the one it was on, though nobody is signed in for it.
//
// ONTO A NATS CLUSTER THAT SOMEBODY ELSE RUNS it comes back with its three copies and what it was told, though the node's file says nothing of
// copies, and the trim counts the others, which may start there again. So may the one that its agent was on, and it goes to this one once it is
// signed in here.
//
// Mutations: restore each stream as the backup has it; as the node's file says; restore the lost servers' records; leave the number of copies that
// the fleet was told, or take it out everywhere; on one of the three, ask its broker what it holds, or leave what that can't open; leave the
// agent where it was.
func TestAFleetsBackupComesBackOntoOneServer(t *testing.T) {
	noParallel(t)
	c := startCluster(t, fleetSize)
	c.hydrated(t)
	const title, lost = "written on three servers", "written after the backup"
	before, err := operator(t, c.nodes[1]).CreateTask(t.Context(), "fleet-1", newTask("ENG", title), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.nodes[2].engine.FleetSettings().Change(t.Context(), engine.FleetSettingsChange{Patch: json.RawMessage(`{"stream":{"replicas":3}}`),
		By: iam.Actor{Kind: iam.ActorHuman, Name: "ada"}, Trusted: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first server to have the task", func() bool { return hasTask(t, c.nodes[0], before.Key, title) })
	dir := filepath.Join(t.TempDir(), "backup")
	m := takeBackup(t, c.nodes[0], dir)
	if had, err := m.StreamsCopies(); err != nil || had != fleetSize {
		t.Fatalf("the premise: the backup has each stream in %d copies (%v), want %d", had, err, fleetSize)
	}
	after, err := operator(t, c.nodes[1]).CreateTask(t.Context(), "fleet-2", newTask("ENG", lost), nil)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first server to have the later task", func() bool { return hasTask(t, c.nodes[0], after.Key, lost) })
	stopAll(c.stops)
	c.stops = nil

	at := brokertest.TempDir(t)
	alone := func(b *config.Bootstrap) {
		*b = c.boots[0]
		b.Stream.Cluster, b.Stream.Replicas = config.DefaultBootstrap().Stream.Cluster, 1
	}
	broker := externalCluster(t)
	for _, onto := range []struct {
		name           string
		is             func(b *config.Bootstrap)
		held           bool
		copies, nodes  int // that each stream is kept in then, and that the trim counts
		untold         int
		leftOut, reads []string // reads is what it says of the copies
	}{
		{name: "a new one", is: func(b *config.Bootstrap) {
			alone(b)
			b.Store.Path, b.Store.ReplicatedPath = filepath.Join(at, "crewlet.db"), ""
			brokertest.StoreIn(&b.Stream, filepath.Join(at, "stream"))
		}, copies: 1, nodes: 1, untold: fleetSize, leftOut: []string{"node-1", "node-2"},
			reads: []string{"each stream is to be kept in 1 copy, since the broker is one server: the backup had 3"}},
		{name: "one of the three", is: alone, held: true, copies: 1, nodes: 1, untold: fleetSize, leftOut: []string{"node-1", "node-2"},
			reads: []string{"each stream is to be kept in 1 copy, since the broker is one server: the backup had 3"}},
		{name: "an external cluster", is: func(b *config.Bootstrap) {
			alone(b)
			b.Store.Path, b.Store.ReplicatedPath = filepath.Join(at, "external", "crewlet.db"), ""
			b.Stream = config.Stream{Type: config.StreamNATS, URL: broker, Token: externaltest.Token, Replicas: 1}
		}, copies: fleetSize, nodes: fleetSize},
	} {
		t.Run(onto.name, func(t *testing.T) {
			var target config.Bootstrap
			onto.is(&target)
			if onto.held {
				report, err := engine.Restore(t.Context(), &target, engine.RestoreOptions{From: dir})
				if !errors.Is(err, engine.ErrNotEmpty) {
					t.Fatalf("a restore over what it holds: %v, want ErrNotEmpty", err)
				}
				for _, stream := range m.Streams {
					if !slices.Contains(report.Held, "the stream "+stream.Name) {
						t.Errorf("the refusal doesn't name the stream %s, which it holds: %q", stream.Name, report.Held)
					}
				}
			}
			var said []string
			report, err := engine.Restore(t.Context(), &target, engine.RestoreOptions{From: dir, Force: onto.held,
				Progress: func(line string) { said = append(said, line) }})
			if err != nil {
				t.Fatalf("restore onto one server: %v", err)
			}
			if says := slices.DeleteFunc(said, func(line string) bool { return !strings.Contains(line, " to be kept in ") }); !slices.Equal(says, onto.reads) {
				t.Errorf("of the copies it says %q, want %q", says, onto.reads)
			}
			if !slices.Equal(report.LeftOut, onto.leftOut) || report.Copies != onto.copies || report.UntoldCopies != onto.untold || report.ToldCopies != 0 {
				t.Errorf("it leaves out %q, makes %d copies, and takes %d out of the fleet's settings and sets %d there, want %q, %d, %d and none",
					report.LeftOut, report.Copies, report.UntoldCopies, report.ToldCopies, onto.leftOut, onto.copies, onto.untold)
			}
			n := startNode(t, nodeSpec{doc: func(model *scriptedModel) string { return fleetCompanyDoc(model, false) }, boot: onto.is})
			if onto.nodes > 1 {
				signsIn(t, n)
			}
			conn := n.engine.Backends().Conn() // Of its own broker alone.
			if target.Stream.URL != "" {
				if conn, err = nats.Connect(target.Stream.URL, nats.Token(target.Stream.Token)); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
			}
			goesOnWith(t, n, conn, onto.copies, before.Key, title, after.Key, lost)
			// The lost ones' presence leases came back with it, and each lapses a lease's time after its last beat: the agent
			// runs once this one's own has, which may be before the others'.
			var trim statelog.Report
			waitFor(t, "the lost servers' presence leases to lapse", func() bool {
				trim, _ = n.engine.RetentionReport(t.Context())
				return !slices.ContainsFunc(trim.Nodes, func(at statelog.NodeReport) bool { return at.Live && at.NodeID != target.Node.ID })
			})
			if len(trim.Nodes) != onto.nodes {
				t.Errorf("the trim counts %+v, want %d nodes", trim.Nodes, onto.nodes)
			}
			if is := settingsOfTheFleet(t, n)[copiesPath]; (is.Value != nil) != (onto.untold == 0) {
				t.Errorf("the fleet is set to %v copies, want what it was told to stand: %t", is.Value, onto.untold == 0)
			}
		})
	}
}

// externalCluster is the addresses of three NATS servers in a cluster that somebody else runs, whose account has room for three copies.
func externalCluster(t *testing.T) string {
	t.Helper()
	mesh, urls := jetstreamtest.StartDirectMesh(t.Context(), t, fleetSize), []string(nil)
	for i := range fleetSize {
		port, routes, _ := mesh.Member(i)
		srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) {
			o.ServerName, o.Routes = fmt.Sprint("nats-", i), server.RoutesFromStr(strings.Join(routes, ","))
			o.Cluster = server.ClusterOpts{Name: mesh.ClusterName(), Host: clusterHost, Port: port}
		})
		if err := srv.NATS().GlobalAccount().UpdateJetStreamLimits(map[string]server.JetStreamAccountLimits{"": {
			MaxMemory: -1, MaxStore: fleetSize * brokertest.StoreMaxBytes, MaxStreams: -1, MaxConsumers: -1, MaxAckPending: -1,
			MemoryMaxStreamBytes: -1, StoreMaxStreamBytes: -1}}); err != nil {
			t.Fatal(err)
		}
		urls = append(urls, srv.URL())
	}
	return strings.Join(urls, ",")
}

// goesOnWith holds n, a new node that a fleet's backup is on, to a company that works: it has the task has with that title and not the one called
// lost, takes another, runs its agent, and has each stream of its broker, which conn is to, kept in so many copies.
func goesOnWith(t *testing.T, n *node, conn *nats.Conn, copies int, has, title, lost, lostTitle string) {
	t.Helper()
	waitFor(t, "the node to have the task", func() bool { return hasTask(t, n, has, title) })
	if hasTask(t, n, lost, lostTitle) {
		t.Errorf("it has %s, which was written after the backup", lost)
	}
	waitFor(t, "the node to take another", func() bool {
		is, err := operator(t, n).CreateTask(t.Context(), "alone-1", newTask("ENG", "written after the restore"), nil)
		return err == nil && is.Key != has
	})
	waitFor(t, "the agent to be on it", func() bool {
		_, health := tierA(t, n, http.MethodGet, "/health", nil)
		return fmt.Sprint(health["seats"]) == "[ceo]"
	})
	js, err := n.engine.Backends().API().Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	streams := js.ListStreams(t.Context())
	for is := range streams.Info() {
		if is.Config.Replicas != copies {
			t.Errorf("%s is kept in %d copies, want %d", is.Config.Name, is.Config.Replicas, copies)
		}
	}
	if err := streams.Err(); err != nil {
		t.Fatal(err)
	}
}

// signsIn has n's machine signed in for its agents' runs, as a login there does.
func signsIn(t *testing.T, n *node) {
	t.Helper()
	provider, _ := n.engine.Company().Models.Provider("coder")
	login := filepath.Join(provider.(*harness.Provider).Workspace().CredentialsDir(), ".credentials.json")
	if err := errors.Join(os.MkdirAll(filepath.Dir(login), 0o700),
		os.WriteFile(login, []byte(`{"claudeAiOauth":{"accessToken":"a","refreshToken":"b"}}`), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// hasTask reports whether n reads the task called key with that title.
func hasTask(t *testing.T, n *node, key, title string) bool {
	t.Helper()
	is, err := n.engine.Tracker().Task(t.Context(), key, worklet.DetailWants{}, statelog.Freshness{Level: statelog.ReadSession})
	return err == nil && is.Task.Title == title
}
