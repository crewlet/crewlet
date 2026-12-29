package jetstreamtest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// took is how long something took since at, for a case's log: it decides nothing.
func took(at time.Time) time.Duration {
	return time.Since(at).Round(time.Millisecond) //fixedwait:measure what a start costs, which decides nothing
}

// A MEMBER THAT HEARS OF ITS OWN REMOVAL AS IT JOINS STARTS OVER, and is up in the end, with its client. The others' log of their group holds
// a removal for up to a minute, so one that somebody had back within that hears of it although it may join again. Here another takes the first
// server out once it follows them, which is that entry coming to it.
//
// Mutations: start it once; start the next one while the one before it still drops what it kept; take another report of nats-server's for
// that of its removal, and its start blames the disk.
func TestAMemberThatHearsOfItsRemovalStartsOver(t *testing.T) {
	const goes = 2
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	c.Client(t, 0) // Which makes the engine's streams.
	c.StopMember(goes)
	var began []*js.Server
	at := time.Now()
	server, client, err := js.Join(t.Context(), c.Configs[goes], func(s *js.Server) {
		if began = append(began, s); len(began) > 1 {
			return
		}
		awaitGroup(t, s, func(g js.MetaGroup) bool { return g.Leader != "" })
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := c.Servers[0].RemovePeer(ctx, raftpeer.IDOf(c.Configs[goes].ServerName)); err != nil {
			t.Error(err)
		}
		eventually(t, time.Minute, "it hearing of that", func() bool {
			_, err := s.MetaGroup()
			return errors.Is(err, js.ErrMetaGroupDown)
		})
	})
	if err != nil {
		t.Fatalf("a member that heard of its removal as it joined ends with %v", err)
	}
	c.Servers[goes] = server
	c.life.Cleanup(server.Shutdown)
	t.Cleanup(func() { _ = client.Stop(context.WithoutCancel(t.Context())) })
	t.Logf("up with server %d after %s", len(began), took(at))
	if len(began) < 2 || began[len(began)-1] != server {
		t.Fatalf("it began %d servers, want the first over and the last one kept", len(began))
	}
	for i, s := range began[:len(began)-1] {
		if s.Death() != nil {
			t.Errorf("server %d still runs", i+1)
		}
	}
	awaitStreams(t, client, "each stream answering the member that is back", func(all []js.FleetStream) bool {
		return len(all) > 0 && !slices.ContainsFunc(all, func(s js.FleetStream) bool { return s.Unread != nil })
	})
}

// A MEMBER IS READY ONCE IT KNOWS WHAT CHANGED WHILE IT WAS AWAY, and its start goes by how things are: how its streams are set, or that it was
// taken out itself. It calls itself current before it has heard from the leader at all, and the check that nats-server makes of its metadata
// says when it has. Three times over, since what else a start waits for may take as long.
//
// Mutation: read which streams it holds without that check.
func TestAMemberIsReadyOnceItKnowsWhatChangedWhileItWasAway(t *testing.T) {
	const away, name = 2, "CREWLET_CHANGES"
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	_, api := memberAPI(t, c, 0)
	cfg := jetstream.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 3}
	if _, err := api.CreateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	for _, sure := range []int{2, 1, 2} {
		c.StopMember(away)
		cfg.Metadata = map[string]string{jsprovision.WholeCopies: strconv.Itoa(sure)}
		eventually(t, time.Minute, "the stream being changed", func() bool {
			_, err := api.UpdateStream(t.Context(), cfg)
			return err == nil
		})
		back := c.restartServer(t, away)
		if err := back.AwaitClusterReady(t.Context(), 3); err != nil {
			t.Fatal(err)
		}
		if held, err := back.HeldCopies(); err != nil || held[name] != sure {
			t.Errorf("ready, it has its stream surely kept in %d copies (%v), want %d", held[name], err, sure)
		}
	}
}

// A SERVER ASKS THE OTHERS WHETHER IT MAY JOIN BEFORE IT DOES. One that may not never becomes a voter again: it reads what they keep as a
// guest, ends, and leaves its store to whoever starts it next. Where none of the others answers nobody is asked, and it starts.
//
// Mutation: ask once the server runs, and the group counts it as it asks; or fail the start where nobody answers.
func TestAServerAsksWhetherItMayJoin(t *testing.T) {
	const goes = 2
	c := StartCluster(t, 3, js.Config{Replicas: 3})
	_, api := memberAPI(t, c, 0)
	// Read from its leader, as the engine reads its records ([kv.FindNodeRemoval]): another copy may lack for a second what was just kept.
	const records, out = "RECORDS", "records.out"
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: records, Subjects: []string{out}, Replicas: 3, MaxMsgsPerSubject: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Publish(t.Context(), out, []byte(c.Configs[goes].ServerName)); err != nil {
		t.Fatal(err)
	}
	peer := raftpeer.IDOf(c.Configs[goes].ServerName)
	c.StopMember(goes)
	remove, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Servers[0].RemovePeer(remove, peer); err != nil {
		t.Fatal(err)
	}
	two := func(g js.MetaGroup) bool { return len(g.Peers) == 2 && !g.Counts(peer) }
	awaitGroup(t, c.Servers[0], two)
	// The one that went may have led the records: choosing another leader can take the others longer than a start asks for.
	eventually(t, time.Minute, "the records being read again", func() bool {
		_, err := api.Stream(t.Context(), records)
		return err == nil
	})

	errOut := errors.New("it was taken out")
	asked, stays := 0, js.MetaGroup{}
	mayJoin := func(ctx context.Context, others jetstream.JetStream) error {
		asked++
		if g, err := c.Servers[0].MetaGroup(); err != nil || !two(g) {
			t.Errorf("as it asks the group counts %+v (%v), want the other two", g.Peers, err)
		}
		seen, err := others.Stream(ctx, records)
		if err != nil {
			return err
		}
		said, err := seen.GetLastMsgForSubject(ctx, out)
		if err == nil && string(said.Data) == c.Configs[goes].ServerName {
			return errOut
		}
		return err
	}
	cfg := c.Configs[goes]
	cfg.MayJoin = mayJoin
	at := time.Now()
	if srv, err := js.StartServer(t.Context(), cfg); !errors.Is(err, errOut) {
		if err == nil {
			srv.Shutdown()
		}
		t.Fatalf("a server that was taken out starts with %v", err)
	}
	t.Logf("refused after %s", took(at))
	if g, err := c.Servers[0].MetaGroup(); err != nil || !two(g) {
		t.Errorf("afterwards the group counts %+v (%v), want the other two", g.Peers, err)
	}

	if _, err := api.Publish(t.Context(), out, []byte("somebody else")); err != nil {
		t.Fatal(err)
	}
	at = time.Now()
	c.Configs[goes].MayJoin = mayJoin
	c.Configs[goes].MayStay = func(ctx context.Context, _ jetstream.JetStream, group js.MetaGroup) error {
		if _, ends := ctx.Deadline(); !ends {
			t.Error("it asks for as long as it takes, want it held to what its client has to make its streams")
		}
		stays = group
		return errOut
	}
	c.restartServer(t, goes)
	t.Logf("started after %s", took(at))
	// It follows the others at once. They count it as one of them five minutes after they took it out, and no sooner
	// (raft.go's peerRemoveTimeout).
	awaitGroup(t, c.Servers[goes], func(g js.MetaGroup) bool { return g.Leader != "" })
	if asked != 2 {
		t.Errorf("it asked %d times, want once at each start", asked)
	}

	for i := range c.Servers {
		c.StopMember(i)
	}
	at = time.Now()
	c.restartServer(t, goes) // Nobody listens.
	t.Logf("started alone after %s", took(at))
	c.StopMember(goes)
	c.restartServer(t, 0)
	at = time.Now()
	c.restartServer(t, goes) // One listens, and can't answer.
	t.Logf("started beside one that has no quorum after %s", took(at))
	if asked != 2 {
		t.Errorf("it asked %d times, want no more where nobody answers", asked)
	}
	c.restartServer(t, 1)
	awaitGroup(t, c.Servers[goes], func(g js.MetaGroup) bool { return g.Leader != "" })

	// Having joined with nobody to ask, it asks once it can, before its client makes anything.
	if q, err := c.Servers[goes].Client(t.Context()); !errors.Is(err, errOut) {
		if err == nil {
			_ = q.Stop(t.Context())
		}
		t.Errorf("a server that may not stay gets its client with %v", err)
	}
	if !stays.Counts(peer) || len(stays.Peers) != 3 {
		t.Errorf("as it asks the group is %+v, want all three", stays.Peers)
	}
	_, api = memberAPI(t, c, 1)
	for name := range api.StreamNames(t.Context()).Name() {
		if name != records {
			t.Errorf("it made %s before it asked", name)
		}
	}
}
