package shortcopy

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// A SERVER LETS GO OF ITS COPIES ONCE EVERY OTHER ONE HOLDS EVERYTHING, by their own counts: a majority that runs may be one that was emptied a
// moment ago and one that is behind. What is written meanwhile holds nothing up, since a copy that has what its leader had at the look before
// keeps up with it.
//
// Mutations: be content with a majority; take a copy that fills for whole, one of another group, or one that is on its way; pass over a stream that
// nobody leads, or that nobody else has; pass over the readers, or over how far they got; pass over the list of streams; hold a copy to the
// leader's count of now alone; want the same of two clocks; let it be enough that all have the same, or hold a stream that was made since to the one before it.
func TestACopyIsLetGoOnceEveryOtherServerHoldsItWhole(t *testing.T) {
	t.Parallel()
	a, c := idOf("a"), idOf("c") // a is the one that lets go.
	is := func(msgs, first, last uint64) streamCopy {
		return with(held("any", msgs, first, last), func(c *streamCopy) { c.leads, c.members = false, []peerID{a, idOf("b"), idOf("c")} })
	}
	leads := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.leads = true }) }
	// aged is a copy that keeps an hour's messages, on a server whose clock is so far ahead: its first message is as much younger.
	aged := func(c streamCopy, ahead time.Duration) streamCopy {
		return with(c, func(c *streamCopy) {
			c.keepsFor, c.at, c.firstAt = time.Hour, c.at.Add(ahead), c.firstAt.Add(ahead)
		})
	}
	again := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.created = noon }) }
	reader := func(acked, given uint64) map[string]*server.ConsumerInfo {
		return map[string]*server.ConsumerInfo{"reader": {Name: "reader", AckFloor: server.SequenceInfo{Stream: acked},
			Delivered: server.SequenceInfo{Consumer: given, Stream: given},
			Cluster:   &server.ClusterInfo{Leader: "b", Replicas: []*server.PeerInfo{{Name: "a", Peer: string(a)}, {Name: "c", Peer: string(c)}}}}}
	}
	type says struct {
		copies  streamCopy
		none    bool // holds no copy
		readers map[string]*server.ConsumerInfo
	}
	list := func(lag uint64, offline bool) *server.MetaClusterInfo {
		return &server.MetaClusterInfo{Leader: "b", Replicas: []*server.PeerInfo{{Name: "a", Peer: string(a), Offline: true},
			{Name: "c", Peer: string(c), Current: lag == 0, Lag: lag, Offline: offline}}}
	}
	answers := func(meta *server.MetaClusterInfo, of map[string]says) map[peerID]holding {
		out := map[peerID]holding{}
		for name, one := range of {
			has := holding{server: name, meta: meta, copies: map[string]streamCopy{"S": one.copies}, readers: map[string]map[string]*server.ConsumerInfo{"S": one.readers}}
			if one.none {
				has.copies, has.readers = nil, nil
			}
			out[idOf(name)] = has
		}
		return out
	}
	whole := map[string]says{"b": {copies: leads(is(5, 1, 5))}, "c": {copies: is(5, 1, 5)}}
	two := func(b, c says) map[string]says { return map[string]says{"b": b, "c": c} }
	for name, tc := range map[string]struct {
		now, before map[string]says
		meta        *server.MetaClusterInfo
		streams     []string
		ends        uint64 // where S ended as the restore was over, an hour before noon
		says        string
	}{
		"both have it":              {now: whole},
		"one doesn't answer":        {now: map[string]says{"b": whole["b"]}, says: "1 of 2 other servers answered"},
		"one has none of it":        {now: two(whole["b"], says{none: true}), says: `c hasn't all of "S"`},
		"one fills":                 {now: two(whole["b"], says{copies: is(3, 1, 3)}), before: two(whole["b"], says{copies: is(2, 1, 2)}), says: `c hasn't all of "S"`},
		"one has a hole":            {now: two(whole["b"], says{copies: is(4, 1, 5)}), before: whole, says: `c hasn't all of "S"`},
		"one leads what is empty":   {now: two(says{copies: leads(is(0, 0, 0))}, whole["c"]), says: `c hasn't all of "S"`},
		"one is on its way":         {now: two(whole["b"], says{copies: with(is(5, 1, 5), func(c *streamCopy) { c.moving = true })}), says: `c hasn't all of "S"`},
		"one is of another group":   {now: two(whole["b"], says{copies: with(is(5, 1, 5), func(c *streamCopy) { c.group = "S-2" })}), says: `c hasn't all of "S"`},
		"nobody leads it":           {now: two(whole["c"], whole["c"]), says: `none of them leads "S"`},
		"nobody else has one":       {now: whole, streams: []string{"S", "T"}, says: `none of them leads "T"`},
		"both have as little":       {now: two(says{copies: leads(is(0, 0, 0))}, says{copies: is(0, 0, 0)}), ends: 5, says: `b hasn't all of "S"; c hasn't all of "S"`},
		"all of it was read since":  {now: two(says{copies: leads(is(0, 6, 5))}, says{copies: is(0, 6, 5)}), ends: 5},
		"it was made again since":   {now: two(says{copies: again(leads(is(1, 1, 1)))}, says{copies: again(is(1, 1, 1))}), ends: 5},
		"it is written to":          {now: two(says{copies: leads(is(9, 1, 9))}, says{copies: is(7, 1, 7)}), before: two(says{copies: leads(is(6, 1, 6))}, says{copies: is(4, 1, 4)})},
		"and one falls behind":      {now: two(says{copies: leads(is(9, 1, 9))}, says{copies: is(5, 1, 5)}), before: two(says{copies: leads(is(6, 1, 6))}, says{copies: is(5, 1, 5)}), says: `c hasn't all of "S"`},
		"one's clock is ahead":      {now: two(says{copies: leads(aged(is(5, 1, 5), 0))}, says{copies: aged(is(3, 3, 5), 10*time.Second)})},
		"and it is written to":      {now: two(says{copies: leads(aged(is(8, 2, 9), 0))}, says{copies: aged(is(4, 4, 7), 10*time.Second)}), before: two(says{copies: leads(aged(is(6, 1, 6), 0))}, says{copies: aged(is(3, 3, 5), 10*time.Second)})},
		"and it lacks one besides":  {now: two(says{copies: leads(aged(is(5, 1, 5), 0))}, says{copies: aged(is(2, 3, 5), 10*time.Second)}), says: `c hasn't all of "S"`},
		"its reader is on both":     {now: two(says{copies: leads(is(5, 1, 5)), readers: reader(3, 4)}, says{copies: is(5, 1, 5), readers: reader(3, 4)})},
		"its reader is on one":      {now: two(says{copies: leads(is(5, 1, 5)), readers: reader(3, 4)}, says{copies: is(5, 1, 5)}), says: `c hasn't all of "S"`},
		"its reader is behind":      {now: two(says{copies: leads(is(5, 1, 5)), readers: reader(3, 4)}, says{copies: is(5, 1, 5), readers: reader(1, 4)}), before: two(says{copies: leads(is(5, 1, 5)), readers: reader(3, 4)}, says{copies: is(5, 1, 5), readers: reader(1, 4)}), says: `c hasn't all of "S"`},
		"its reader had nothing":    {now: two(says{copies: leads(is(5, 1, 5)), readers: reader(5, 0)}, says{copies: is(5, 1, 5), readers: reader(0, 0)}), before: two(says{copies: leads(is(5, 1, 5)), readers: reader(5, 0)}, says{copies: is(5, 1, 5), readers: reader(0, 0)})},
		"one is behind in the list": {now: whole, meta: list(2, false), says: "not all of them have the cluster's list of streams"},
		"one is off in the list":    {now: whole, meta: list(0, true), says: "not all of them have the cluster's list of streams"},
		"nobody leads the list":     {now: whole, meta: &server.MetaClusterInfo{}, says: "not all of them have the cluster's list of streams"},
	} {
		if tc.meta == nil {
			tc.meta = list(0, false)
		}
		if is := missingBeside(a, 2, tc.streams, Stood{At: noon.Add(-time.Hour), Ends: map[string]uint64{"S": tc.ends}}, answers(tc.meta, tc.now), answers(tc.meta, tc.before)).String(); is != tc.says {
			t.Errorf("%s: it waits for %q, want %q", name, is, tc.says)
		}
	}
	many := Missing{Servers: 2, Answered: 2, Lacks: map[string][]string{"c": {"S", "T", "U", "V", "W"}, "b": {"S"}}}.String()
	if want := `b hasn't all of "S"; c hasn't all of "S", "T", "U" and 2 more`; many != want {
		t.Errorf("of five streams it says %q, want %q", many, want)
	}
}
