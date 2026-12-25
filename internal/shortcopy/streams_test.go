package shortcopy

import (
	"context"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// HOW A STREAM'S COPIES STAND IS WHAT THE MEMBER THAT LEADS IT SAYS NOW, and nobody else: not what it
// said to an earlier question, nor what one says whose copy is no longer written. Where none does,
// the stream is told of all the same, without a leader. Of a stream that this member no longer
// writes nobody has to tell, and one that isn't open here yet counts by its leader's word. A copy
// on its way is said, and the stream is to be kept in as many as it goes back to.
//
// Mutation: go by another's word, or by an earlier one; leave out a stream that nobody leads, or one
// that isn't open here; give a lowered stream the count it has
// meanwhile; or take one that hasn't joined for one that has.
func TestHowTheCopiesOfAStreamStand(t *testing.T) {
	t.Parallel()
	asked := noon.Add(time.Second)
	peers := []*server.PeerInfo{{Name: "c", Peer: string(idOf("c")), Current: true}, {Name: "a", Peer: string(idOf("a")), Offline: true}}
	detail := func(leader string, change func(*server.StreamDetail)) *server.StreamDetail {
		s := &server.StreamDetail{Name: "S", RaftGroup: "S-1", Cluster: &server.ClusterInfo{Leader: leader, Replicas: peers},
			Config: &server.StreamConfig{Name: "S", Replicas: 3, Storage: server.FileStorage}}
		if change != nil {
			change(s)
		}
		return s
	}
	of := func(member string, s *server.StreamDetail, w writing) map[string]streamCopy {
		if s == nil {
			return nil
		}
		out, _ := copiesIn(&server.JSInfo{AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{*s}}}}, member)
		for stream, c := range out {
			c.writes = w
			out[stream] = c
		}
		return out
	}
	stand := []StreamPeer{{Node: "c", ID: string(idOf("c")), Current: true}, {Node: "a", ID: string(idOf("a")), Offline: true}}
	follows := detail("b", func(s *server.StreamDetail) { s.Cluster.Replicas = peers[:1] })
	for name, c := range map[string]struct {
		mine, theirs    *server.StreamDetail
		writes, writes2 writing
		// said is when b said it, and nil what is told where there is nothing to tell.
		said time.Time
		want []Stream
	}{
		"by the member that leads": {mine: follows, theirs: detail("b", nil), said: asked,
			want: []Stream{{Name: "S", Replicas: 3, Leader: "b", Peers: stand}}},
		"by this member, which leads": {mine: detail("a", func(s *server.StreamDetail) { s.Cluster.Replicas = peers[:1] }), theirs: detail("a", nil), said: asked,
			want: []Stream{{Name: "S", Replicas: 3, Leader: "a", Peers: stand[:1]}}},
		"with one that is still to join": {mine: follows, theirs: detail("b", func(s *server.StreamDetail) {
			s.Cluster.Replicas = []*server.PeerInfo{{Name: "c", Peer: string(idOf("c")), Pending: true}}
		}), said: asked, want: []Stream{{Name: "S", Replicas: 3, Leader: "b", Peers: []StreamPeer{{Node: "c", ID: string(idOf("c")), Pending: true}}}}},
		"by an earlier word":                   {mine: follows, theirs: detail("b", nil), said: noon, want: []Stream{{Name: "S", Replicas: 3}}},
		"by one that calls another the leader": {mine: follows, theirs: detail("c", nil), said: asked, want: []Stream{{Name: "S", Replicas: 3}}},
		"by a leader that no longer writes it": {mine: follows, theirs: detail("b", nil), writes2: writingStopped, said: asked, want: []Stream{{Name: "S", Replicas: 3}}},
		"no longer written here":               {mine: follows, writes: writingStopped, theirs: detail("b", nil), said: asked, want: []Stream{}},
		"not open here yet":                    {theirs: detail("b", nil), said: asked, want: []Stream{{Name: "S", Replicas: 3, Leader: "b", Peers: stand}}},
		"held by others alone":                 {theirs: detail("b", func(s *server.StreamDetail) { s.Cluster.Replicas = peers[:1] }), said: asked, want: []Stream{}},
		"with a copy being made anew": {mine: follows, said: asked, theirs: detail("b", func(s *server.StreamDetail) {
			s.Config.Replicas, s.Config.Metadata, s.Cluster.Replicas = 2, map[string]string{jsprovision.RefillCopies: "3"}, peers[1:]
		}), want: []Stream{{Name: "S", Replicas: 3, Moving: true, Leader: "b", Peers: stand[1:]}}},
		"on its way to other members": {mine: follows, said: asked, theirs: detail("b", func(s *server.StreamDetail) { s.Cluster.Desired = &server.DesiredClusterInfo{} }),
			want: []Stream{{Name: "S", Replicas: 3, Moving: true, Leader: "b", Peers: stand}}},
	} {
		r := recordOf("a")
		r.said[idOf("b")] = report{at: c.said, copies: of("b", c.theirs, c.writes2)}
		if got := r.streams(of("a", c.mine, c.writes), asked); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// THE MEMBERS ARE ASKED EACH TIME, and what keeps this member from telling is an error, never no
// streams: a node would go on that.
//
// Mutation: go by what they said before; or answer nothing for an error.
func TestTheMembersAreAskedHowTheCopiesStand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mine := with(held("a", 266, 1, 266), func(c *streamCopy) { c.copies = 3 })
		w := answering(t, func(time.Duration) streamCopy { return mine }, func(time.Duration) map[string]report {
			b := leader(held("b", 266, 1, 266))
			b.stands = Stream{Name: "S", Replicas: 3, Leader: "b"}
			return map[string]report{"b": {copies: copies(b, true)}, "c": {copies: copies(held("c", 266, 1, 266), false)}}
		})
		if got, err := w.Streams(t.Context()); err != nil || len(got) != 1 || got[0].Leader != "b" {
			t.Errorf("told %+v (%v), want S led by b", got, err)
		}
		over, end := context.WithCancel(t.Context())
		end()
		if got, err := w.Streams(over); err == nil {
			t.Errorf("told %+v after whoever asks stopped waiting", got)
		}
		w.ns = ownCopyNow(func() *streamCopy { return nil })
		if got, err := w.Streams(t.Context()); err == nil {
			t.Errorf("told %+v though its own server says nothing", got)
		}
	})
	if got, err := (*Watch)(nil).Streams(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("a member with no others tells %+v (%v)", got, err)
	}
}
