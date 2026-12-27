package shortcopy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Stream is how the copies of one stream stand, as the member that leads it counts them.
type Stream struct {
	Name string
	// Replicas is how many copies it is to be kept in, and Moving whether one of them is
	// on its way: one that was short is made anew, with one fewer meanwhile
	// ([jsprovision.RefillCopies]), or the stream is to have more copies than it had, or
	// fewer, or others are to hold them.
	Replicas int
	Moving   bool
	// Leader is the member whose copy leads, empty where none does that answered. Nobody
	// tells of Peers then.
	Leader string
	// Peers are the copies beside the leader's.
	Peers []StreamPeer
}

// StreamPeer is one copy of a stream beside its leader's.
type StreamPeer struct {
	// Node is the member that holds it, or nats-server's placeholder for one it has
	// not heard from since it started. ID is its raft peer id, which tells the two
	// apart: a member's is the hash of its name.
	Node, ID string
	// Current is a copy that holds everything the stream has committed, Offline one whose
	// member is not running, and Pending one that is to be made and hasn't joined the stream's
	// raft group: only the leader takes it in, where one that has joined catches up by itself.
	Current, Offline, Pending bool
}

// streamOf is a stream as the server that made this report of it counts its copies.
func streamOf(s server.StreamDetail) Stream {
	out := Stream{Name: s.Name}
	if s.Config != nil {
		out.Replicas = jsprovision.Copies(s.Config.Replicas, s.Config.Metadata)
		out.Moving = out.Replicas > s.Config.Replicas
	}
	if s.Cluster == nil {
		return out
	}
	out.Leader, out.Moving = s.Cluster.Leader, out.Moving || s.Cluster.Desired != nil
	for _, p := range s.Cluster.Replicas {
		if p != nil {
			out.Peers = append(out.Peers, StreamPeer{Node: p.Name, ID: p.Peer, Current: p.Current, Offline: p.Offline, Pending: p.Pending})
		}
	}
	return out
}

// Streams is how the copies of every stream stand that this member writes one of, by name, for
// whoever wants to stop it. It asks now and knows within a second. A nil watch has none.
//
// FROM THE MEMBERS' OWN COUNTS, NOT A LISTING: that comes from the leader of the cluster's list of
// streams. There may be none, and a member whose own list stopped refuses it before the leader
// answers, whoever asks (measured with three members, 57 of 60 times and 60 of 60). What the leader
// of a stream says of its copies is the same in both.
func (w *Watch) Streams(ctx context.Context) ([]Stream, error) {
	if w == nil {
		return nil, nil
	}
	asked := w.hear(ctx)
	own, err := w.ownCopies()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("shortcopy: ask how the streams' copies stand: %w", ctx.Err())
	}
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.record.streams(own, asked), nil
}

// streams is [Watch.Streams] by own and what the others said since asked. One that a leader counts
// this member in, and that isn't open here yet, is among them.
func (r *record) streams(own map[string]streamCopy, asked time.Time) []Stream {
	copies := map[string]map[peerID]streamCopy{}
	for stream, c := range own {
		if c.writes != writingStopped {
			copies[stream] = map[peerID]streamCopy{r.self: c}
		}
	}
	for member, said := range r.said {
		if said.at.Before(asked) {
			continue
		}
		for stream, c := range said.copies {
			if _, held := own[stream]; !held && c.leads && slices.Contains(c.members, r.self) {
				copies[stream] = map[peerID]streamCopy{}
			}
			if copies[stream] != nil {
				copies[stream][member] = c
			}
		}
	}
	out := make([]Stream, 0, len(copies))
	for _, name := range slices.Sorted(maps.Keys(copies)) {
		s := Stream{Name: name, Replicas: own[name].stands.Replicas}
		if leader, led := leading(copies[name]); led {
			s = leader.stands
		}
		out = append(out, s)
	}
	return out
}
