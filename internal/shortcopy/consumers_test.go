package shortcopy

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// Each look that finds a copy short takes the stream's consumers off it, the first one too,
// and on a mailbox as well.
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
		{time.Millisecond, "c", 266, []string{"BUCKET", "MAIL"}},
		{3 * time.Second, "b", 197, nil},
	} {
		now := noon.Add(c.after)
		r.look(own, theirs(c.member, c.msgs), now)
		if got := r.giveUp(now); !slices.Equal(got, c.want) {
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

// A consumer is given up once for the answers of all members to one question, and again where
// this member still leads it a second later. Another one won in between goes at once.
func TestAConsumerIsGivenUpOnceForAllAnswers(t *testing.T) {
	t.Parallel()
	r := newRecord("a")
	for _, c := range []struct {
		after  time.Duration
		stream string
		led    []string
		want   []string
	}{
		{0, "S", []string{"one"}, []string{"one"}},
		{time.Millisecond, "S", []string{"one"}, nil},
		{500 * time.Millisecond, "S", []string{"one", "two"}, []string{"two"}},
		{500 * time.Millisecond, "OTHER", []string{"one"}, []string{"one"}},
		{consumersEvery, "S", []string{"one", "two"}, []string{"one"}},
		{consumersEvery + 500*time.Millisecond, "S", []string{"one", "two"}, []string{"two"}},
	} {
		if got := r.moves(c.stream, c.led, noon.Add(c.after)); !slices.Equal(got, c.want) {
			t.Errorf("after %s, leading %q on %s: gives up %q, want %q", c.after, c.led, c.stream, got, c.want)
		}
	}
	if r.moves("S", nil, noon.Add(time.Hour)); len(r.moved) != 0 {
		t.Errorf("an hour later %d hand-overs are still kept", len(r.moved))
	}
}

// A consumer won back goes again at once: it steps over what the copy lacks from the election
// on. The win of another member, or on another stream, changes nothing.
func TestAConsumerWonBackIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		leader, stream string
		want           int
	}{
		"won back":          {"a", "S", 1},
		"won by another":    {"b", "S", 0},
		"on another stream": {"a", "OTHER", 0},
	} {
		w := &Watch{wake: make(chan struct{}, 1), record: newRecord("a")}
		w.record.look(copies(held("a", 197, 70, 266), false), copies(held("b", 266, 1, 266), false), noon)
		w.record.moves("S", []string{"one"}, noon)
		adv, err := json.Marshal(server.JSConsumerLeaderElectedAdvisory{Stream: c.stream, Consumer: "one", Leader: c.leader,
			Account: server.DEFAULT_GLOBAL_ACCOUNT})
		if err != nil {
			t.Fatal(err)
		}
		w.consumerElected(&nats.Msg{Data: adv})
		if asks := len(w.wake); asks != 0 != (c.leader == "a") {
			t.Errorf("%s: %d looks asked for", name, asks)
		}
		if got := w.record.moves("S", []string{"one"}, noon); len(got) != c.want {
			t.Errorf("%s: gives up %q, want %d", name, got, c.want)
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
