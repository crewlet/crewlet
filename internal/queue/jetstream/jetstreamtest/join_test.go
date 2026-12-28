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
