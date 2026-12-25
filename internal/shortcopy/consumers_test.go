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
	r := recordOf("a")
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
		if !r.suspect("BUCKET", now) || r.suspect("WHOLE", now) || !r.suspect("NEW", now) {
			t.Errorf("after %s: the short copy suspect %t, the whole one %t, one not seen yet %t; want true, false, true", c.after,
				r.suspect("BUCKET", now), r.suspect("WHOLE", now), r.suspect("NEW", now))
		}
		if !r.unsettled(now) {
			t.Errorf("after %s: a short copy may wait a minute for the next look", c.after)
		}
	}
}

// A MEMBER THAT WINS A CONSUMER ASKS ONLY WHERE AN ANSWER CAN TELL IT SOMETHING. Members that
// are there and whose copy this one was never compared with can; one that stopped can't, and the
// others win its consumers by the hundred then.
func TestAConsumerWonIsAReasonToAskWhereSomebodyCanAnswer(t *testing.T) {
	t.Parallel()
	own := map[string]streamCopy{"S": held("a", 266, 1, 266)}
	answer := func(c streamCopy) map[string]streamCopy { return map[string]streamCopy{"S": c} }
	whole, behind := answer(held("c", 266, 1, 266)), answer(held("c", 270, 1, 300))
	elsewhere := answer(with(held("c", 266, 1, 266), func(c *streamCopy) { c.group = "another" }))
	for name, c := range map[string]struct {
		answers []map[string]streamCopy
		later   time.Duration
		want    bool
	}{
		"the other never answered":             {nil, 0, false},
		"compared":                             {[]map[string]streamCopy{whole}, 0, false},
		"compared, and stopped since":          {[]map[string]streamCopy{whole}, time.Hour, false},
		"there, and not compared":              {[]map[string]streamCopy{elsewhere}, 0, true},
		"there, and the counts tell nothing":   {[]map[string]streamCopy{behind}, 0, true},
		"compared, and its counts moved since": {[]map[string]streamCopy{whole, behind}, 0, false},
		"stopped before it was compared":       {[]map[string]streamCopy{elsewhere}, maxUnseen, false},
	} {
		r := recordOf("a")
		r.look(own, answer(held("b", 266, 1, 266)), noon)
		for _, a := range c.answers {
			r.look(own, a, noon)
			r.said[idOf("c")] = report{at: noon, copies: a}
		}
		clear(r.heard) // a question since then that nobody answered yet
		if got := r.suspect("S", noon.Add(c.later)); got != c.want {
			t.Errorf("%s: asks %t, want %t", name, got, c.want)
		}
	}
	r := recordOf("a")
	r.look(own, answer(held("b", 266, 1, 266)), noon)
	r.hearsOff(idOf("c"), "", own, noon)
	if r.suspect("S", noon) {
		t.Error("one that has its streams off is asked")
	}
}

// A consumer is given up once for the answers of all members to one question, and again where
// this member still leads it a second later. Another one won in between goes at once.
func TestAConsumerIsGivenUpOnceForAllAnswers(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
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
		w := &Watch{ns: ownCopy{}, stopped: writesAll, wake: make(chan struct{}, 1), record: recordOf("a")}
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

// Only the replicated consumers this member leads can be led by another instead. Of those it
// holds alone only one that keeps nothing may be removed: whoever reads through it opens
// another, and no letter is dropped with it.
//
// Mutation: take one with a name to come back to for alone, or one that acknowledges.
func TestConsumersLedReadsTheOnesAnotherCouldLead(t *testing.T) {
	t.Parallel()
	set := func(c *server.ConsumerInfo, cfg server.ConsumerConfig) *server.ConsumerInfo {
		c.Config = &cfg
		return c
	}
	led := func(name, by string, others ...string) *server.ConsumerInfo {
		c := &server.ConsumerInfo{Name: name, Cluster: &server.ClusterInfo{Leader: by}}
		for _, o := range others {
			c.Cluster.Replicas = append(c.Cluster.Replicas, &server.PeerInfo{Name: o})
		}
		return c
	}
	streams := []server.StreamDetail{{Name: "S", Consumer: []*server.ConsumerInfo{led("mine", "a", "b", "c"),
		led("theirs", "b", "a", "c"), led("not told", "a"), {Name: "nobody's"}, nil,
		set(led("a watch", "a"), server.ConsumerConfig{AckPolicy: server.AckNone}),
		set(led("another's watch", "b"), server.ConsumerConfig{AckPolicy: server.AckNone}),
		set(led("one to come back to", "a"), server.ConsumerConfig{AckPolicy: server.AckNone, Durable: "one to come back to"}),
		set(led("a mailbox's", "a"), server.ConsumerConfig{AckPolicy: server.AckExplicit})}}}
	got, alone := consumersLed(&server.JSInfo{AccountDetails: []*server.AccountDetail{nil,
		{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: streams}, {Id: "OTHER", Streams: streams}}}, "a")
	if !maps.EqualFunc(got, map[string][]string{"S": {"mine"}}, slices.Equal) || !maps.EqualFunc(alone, map[string][]string{"S": {"a watch"}}, slices.Equal) {
		t.Errorf("reads %v and alone %v, want S's consumer mine, and its watch alone", got, alone)
	}
}
