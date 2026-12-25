package jetstreamtest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A NODE TRIED AGAIN AND AGAIN ON A VOLUME IT CAN'T WRITE COSTS THE FLEET NOTHING: it never
// joins, and what the others ask is answered throughout. Mended, it is a member again.
//
// Not parallel, as every case that restarts a member (TestARestartedMemberRejoinsAsItself).
//
// Mutations: try the directory once the broker runs; don't try it.
func TestStartsOnAVolumeThatCannotBeWrittenLeaveTheFleetAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	c := StartCluster(t, 3, js.Config{})
	bad := (leaderOf(t, c) + 1) % len(c.Servers)
	name, dir := c.Configs[bad].ServerName, c.Configs[bad].StoreDir
	const stream = "ASKED"
	var others []int
	var asks []jetstream.JetStream
	for i := range c.Servers {
		if i != bad {
			_, api := memberAPI(t, c, i)
			others, asks = append(others, i), append(asks, api)
		}
	}
	if _, err := asks[0].CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"},
		Replicas: 3, MaxBytes: 1 << 20}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}

	c.StopMember(bad)
	list := shortcopy.GroupDir(dir, shortcopy.ListGroup)
	if err := os.Chmod(list, 0o500); err != nil { //nolint:gosec // the case's own directory
		t.Fatal(err)
	}
	open := func() { _ = os.Chmod(list, 0o700) } //nolint:gosec // as the broker made it, for its owner
	t.Cleanup(open)
	// The stop itself leaves the stream or the fleet without a leader for a moment.
	for i, api := range asks {
		answered := func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err := api.Stream(ctx, stream)
			return err == nil
		}
		for deadline := time.Now().Add(30 * time.Second); !answered(); {
			if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
				t.Fatalf("member %d never answered once %s had stopped", others[i], name)
			}
			time.Sleep(50 * time.Millisecond) //fixedwait:liveness
		}
	}

	ended := make(chan []error, 1)
	go func() {
		var starts []error
		for range 3 {
			srv, err := js.StartServer(t.Context(), c.Configs[bad])
			if err == nil {
				srv.Shutdown()
			}
			starts = append(starts, err)
		}
		ended <- starts
	}()
	// Once more after the last start, so each member is asked at least once.
	var starts []error
	for last := false; !last; {
		select {
		case starts = <-ended:
			last = true
		default:
		}
		for i, api := range asks {
			if _, err := api.Stream(t.Context(), stream); err != nil {
				t.Errorf("member %d asks for the stream: %v", others[i], err)
			}
			if slices.Contains(c.Servers[others[i]].RoutePeers(), name) && !last {
				t.Errorf("member %d has a route to %s, which can't write its list", others[i], name)
			}
		}
	}
	for i, err := range starts {
		if !errors.Is(err, js.ErrStoreUnwritable) {
			t.Errorf("start %d: %v, want ErrStoreUnwritable", i+1, err)
		}
	}
	if t.Failed() {
		return
	}

	open()
	back := c.RestartMember(t, bad)
	if got := back.StoppedWrites(); len(got) != 0 {
		t.Errorf("the mended member no longer writes %+v, want nothing", got)
	}
}

// A LIST THAT STOPS WHILE THE MEMBER GETS READY ENDS THE START, with the server's cause rather
// than the wait's: the trial can't see what fails only the server's own files, and the member
// refuses the fleet's asks for as long as it waits.
//
// Not parallel, as every case that restarts a member.
//
// Mutation: wait on.
func TestAListThatStopsEndsTheWaitForTheFleet(t *testing.T) {
	c := StartCluster(t, 3, js.Config{})
	leaderOf(t, c)
	for i := range c.Servers {
		c.StopMember(i)
	}
	// The vote. Two members of three need each other's to have a leader, so neither is ready
	// before this one was to write its own.
	const vote = "tav.idx.tmp"
	if err := os.Symlink(vote, filepath.Join(shortcopy.GroupDir(c.Configs[0].StoreDir, shortcopy.ListGroup), vote)); err != nil {
		t.Fatal(err)
	}
	var back []*js.Server
	for i := range 2 {
		srv, err := js.StartServer(t.Context(), c.Configs[i])
		if err != nil {
			t.Fatalf("start member %d: %v", i, err)
		}
		t.Cleanup(srv.Shutdown)
		back = append(back, srv)
	}
	if err := back[0].AwaitClusterReady(t.Context(), 3); !errors.Is(err, js.ErrStoreUnwritable) || !strings.Contains(err.Error(), "write error") {
		t.Errorf("the wait: %v, want ErrStoreUnwritable with the server's write error", err)
	}
}
