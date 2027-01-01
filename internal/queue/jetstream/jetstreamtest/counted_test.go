package jetstreamtest

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
)

// A MEMBER THAT IS READY IS ONE THE METADATA GROUP'S LEADER COUNTS, so whoever waited for it may stop the next: a
// majority of the fleet is one of the group too. ONE THAT THE GROUP DOESN'T TAKE IN STARTS ALL THE SAME and says so:
// here one that was taken out, which nats-server takes back five minutes later (raft.go, peerRemoveTimeout).
//
// NOT PARALLEL: this reads the process's log.
//
// Mutations: go on without asking, and the last one starts with nothing said; ask whether the leader counts anybody
// ([js] leaderCounts); take every member for one it doesn't count, and those of the new fleet say so too; wait for
// each client, and it is said again.
func TestAReadyMemberIsOneTheGroupCounts(t *testing.T) {
	var said uncountedLines
	logging.SetFile(logging.FileSink{Writer: &said})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })
	const goes = 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true, Replicas: 3})
	for i := range c.Servers {
		c.Client(t, i)
		peer := raftpeer.IDOf(c.Configs[i].ServerName)
		for at, server := range c.Servers {
			if group, err := server.MetaGroup(); err == nil && group.Leader == c.Configs[at].ServerName && !group.Counts(peer) {
				t.Errorf("member %d is ready, and the group's leader counts %+v", i, group.Peers)
			}
		}
	}
	if got := said.Load(); got != 0 {
		t.Errorf("%d members of a new fleet say that the group doesn't count them, want none", got)
	}

	c.StopMember(goes)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := c.Servers[0].RemovePeer(ctx, raftpeer.IDOf(c.Configs[goes].ServerName), nil); err != nil {
		t.Fatal(err)
	}
	back, client, err := js.Join(t.Context(), c.Configs[goes], func(*js.Server) {})
	if err != nil {
		t.Fatalf("a member that the group doesn't count yet ends with %v", err)
	}
	c.Servers[goes] = back
	c.life.Cleanup(back.Shutdown)
	t.Cleanup(func() { _ = client.Stop(context.WithoutCancel(t.Context())) })
	if err := back.AwaitClusterReady(t.Context(), 3); err != nil { // As each further client of it does.
		t.Error(err)
	}
	if got := said.Load(); got != 1 {
		t.Errorf("it is up, and %d lines say that the group doesn't count it, want one", got)
	}
}

// uncountedLines counts the log's lines that say the metadata group doesn't count a member.
type uncountedLines struct{ atomic.Int64 }

func (l *uncountedLines) Write(lines []byte) (int, error) {
	l.Add(int64(bytes.Count(lines, []byte("jetstream_member_uncounted"))))
	return len(lines), nil
}
