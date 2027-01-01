package e2e

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE STARTS WHILE ONE LOG HAS LOST TWO OF ITS THREE COPIES, in a fleet of five that keeps its majority: it
// serves every other log, and that one once it has a leader again, as a node does that ran all along.
// EVERYTHING ELSE KEEPS FIVE COPIES, so that which streams lose their majority isn't left to where the broker
// places them.
//
// Mutations: end a start on a reader without a leader, and the node doesn't come up; never place the reader
// left to the loop, and it never serves the log.
func TestANodeStartsBesideALogThatLostItsMajority(t *testing.T) {
	noParallel(t)
	const members = 5
	c := startCluster(t, members)
	for m, n := range c.nodes {
		waitFor(t, fmt.Sprintf("member %d to be hydrated and see every member live", m), c.whole(t, n))
	}
	tracker := worklet.Domain{}
	written, err := operator(t, c.nodes[0]).CreateTask(t.Context(), "before-the-loss", newTask("ENG", "before the loss"), nil)
	if err != nil {
		t.Fatalf("a task before the loss: %v", err)
	}

	keepers := c.keepsThreeOf(t, tracker.Stream().Name)
	var others []int
	for m := range members {
		if !slices.Contains(keepers, m) {
			others = append(others, m)
		}
	}
	back, ran, away := others[0], others[1], keepers[:2]
	restarts := func(m int) {
		t.Helper()
		if c.nodes[m], c.stops[m], err = buildMember(t.Context(), t, &c.boots[m], m, gitlettest.HookCommand(t)); err != nil {
			t.Fatalf("member %d doesn't start: %v", m, err)
		}
	}
	var downs sync.WaitGroup
	for _, m := range append([]int{back}, away...) {
		downs.Go(func() {
			stopAll(c.stops[m : m+1])
			c.stops[m] = teardown{}
		})
	}
	downs.Wait()
	began := time.Now()
	restarts(back)
	t.Logf("the node was up %s after its start began", time.Since(began).Round(100*time.Millisecond)) //fixedwait:measure told, and decides nothing
	states := func(m int) (ready []string, trackers string) {
		for _, row := range c.nodes[m].engine.StateLogStatus(t.Context()) {
			switch {
			case row.Name == tracker.Name() && !row.Ready:
				trackers = row.Detail
			case row.Ready:
				ready = append(ready, row.Name)
			}
		}
		return ready, trackers
	}
	waitFor(t, "the node to serve every log but the one without a leader", func() bool {
		ready, trackers := states(back)
		return len(ready) == len(c.nodes[back].engine.StateLogStatus(t.Context()))-1 && trackers != ""
	}, func() string {
		ready, trackers := states(back)
		return fmt.Sprintf("ready %v, the tracker's log: %s", ready, trackers)
	})
	reads := func(m int) error {
		_, err := c.nodes[m].engine.Tracker().Task(t.Context(), written.Key, worklet.DetailWants{},
			statelog.Freshness{Level: statelog.ReadLinearizable})
		return err
	}
	if err := reads(back); err == nil {
		t.Fatal("a log that nobody leads was read as it is now")
	}

	restarts(away[0])
	led := time.Now()
	var both sync.WaitGroup
	for m, who := range map[int]string{back: "started without its leader", ran: "ran all along"} {
		both.Go(func() {
			within, cancel := context.WithTimeout(t.Context(), waitBudget)
			defer cancel()
			for err := reads(m); err != nil; err = reads(m) {
				if within.Err() != nil {
					t.Errorf("the node that %s doesn't serve the log once it has a leader: %v", who, err)
					return
				}
				time.Sleep(20 * time.Millisecond) //fixedwait:liveness
			}
			t.Logf("the node that %s served the log %s after a keeper was up again", who,
				time.Since(led).Round(10*time.Millisecond)) //fixedwait:measure told, and decides nothing
		})
	}
	both.Wait()
	waitFor(t, "every log of it to be ready", hydrated(t, c.nodes[back].engine))
}

// keepsThreeOf has three members keep stream in place of all, and answers which.
//
// It waits for the fleet to put the stream back to five once, and lowers it again right after, since the duty of
// the fleet's settings does so at each look, half a minute apart, and would undo it under a caller that had less.
func (c *cluster) keepsThreeOf(t *testing.T, stream string) (keepers []int) {
	t.Helper()
	js, err := jetstream.New(c.conn(t, 0))
	if err != nil {
		t.Fatal(err)
	}
	s, err := js.Stream(t.Context(), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.Replicas = 3
	lower := func() {
		t.Helper()
		if _, err := js.UpdateStream(t.Context(), cfg); err != nil {
			t.Fatalf("have three members keep %s: %v", stream, err)
		}
	}
	// kept is the members that keep it, nil until so many do, each with all of it and none still on its way.
	kept := func(copies int) []string {
		info, err := s.Info(t.Context())
		if err != nil || info.Config.Replicas != copies || info.Cluster == nil || info.Cluster.Leader == "" ||
			len(info.Cluster.Replicas) != copies-1 || info.Config.Metadata[jsprovision.WholeCopies] != "" {
			return nil
		}
		names := []string{info.Cluster.Leader}
		for _, peer := range info.Cluster.Replicas {
			if !peer.Current {
				return nil
			}
			names = append(names, peer.Name)
		}
		return names
	}
	lower()
	waitFor(t, "the fleet to put it back to five", func() bool { return kept(5) != nil })
	lower()
	waitFor(t, "three members to keep the log, one of them its leader", func() bool {
		names := kept(3)
		keepers = nil
		for m, n := range c.nodes {
			if slices.Contains(names, n.id) {
				keepers = append(keepers, m)
			}
		}
		return len(keepers) == 3
	})
	return keepers
}
