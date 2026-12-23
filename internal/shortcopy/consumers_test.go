package shortcopy

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// The first look that finds a copy short takes the stream's consumers off it, a mailbox's
// too, and the looks after it do again, a second apart at least.
func TestAShortCopysConsumersAreGivenUp(t *testing.T) {
	t.Parallel()
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	r := newRecord("a")
	own := map[string]streamCopy{"BUCKET": held("a", 197, 70, 266), "MAIL": with(held("a", 197, 70, 266), mailbox),
		"WHOLE": held("a", 266, 1, 266)}
	theirs := func(member string, msgs uint64) map[string]streamCopy {
		out := map[string]streamCopy{}
		for stream := range own {
			out[stream] = held(member, msgs, 1, 266)
		}
		return out
	}
	for _, c := range []struct {
		after  time.Duration
		member string
		msgs   uint64
		want   []string
	}{
		{0, "b", 266, []string{"BUCKET", "MAIL"}},
		{500 * time.Millisecond, "c", 266, nil},
		{time.Second, "c", 266, []string{"BUCKET", "MAIL"}},
		{3 * time.Second, "b", 197, nil},
	} {
		now := noon.Add(c.after)
		r.look(own, theirs(c.member, c.msgs), now)
		if got := r.giveUp(c.member, now); !slices.Equal(got, c.want) {
			t.Errorf("after %s, against %s with %d: gives up %q, want %q", c.after, c.member, c.msgs, got, c.want)
		}
		// A consumer won on a stream not compared with every member's may be on a short copy.
		if whole := c.after > 0; !r.suspect("BUCKET") || r.suspect("WHOLE") == whole || !r.suspect("NEW") {
			t.Errorf("after %s: the short copy suspect %t, the whole one %t, one not seen yet %t; want true, %t, true", c.after,
				r.suspect("BUCKET"), r.suspect("WHOLE"), r.suspect("NEW"), !whole)
		}
		if !r.unsettled(now) {
			t.Errorf("after %s: a short copy may wait a minute for the next look", c.after)
		}
	}
}

// Only the replicated consumers this member leads can be led by another instead.
func TestConsumersLedReadsTheOnesAnotherCouldLead(t *testing.T) {
	t.Parallel()
	led := func(name, by string, others ...string) *server.ConsumerInfo {
		c := &server.ConsumerInfo{Name: name, Cluster: &server.ClusterInfo{Leader: by}}
		for _, o := range others {
			c.Cluster.Replicas = append(c.Cluster.Replicas, &server.PeerInfo{Name: o})
		}
		return c
	}
	streams := []server.StreamDetail{{Name: "S", Consumer: []*server.ConsumerInfo{led("mine", "a", "b", "c"),
		led("theirs", "b", "a", "c"), led("alone", "a"), {Name: "nobody's"}, nil}}}
	got := consumersLed(&server.JSInfo{AccountDetails: []*server.AccountDetail{nil,
		{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: streams}, {Id: "OTHER", Streams: streams}}}, "a")
	if !maps.EqualFunc(got, map[string][]string{"S": {"mine"}}, slices.Equal) {
		t.Errorf("reads %v, want S's consumer mine alone", got)
	}
}
