package shortcopy

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// WHAT A RESTORE PUT IN IS WHAT EVERY COPY IS HELD TO, by its own server's count: neither do copies vouch for one another that all lost the same,
// nor is one short that lacks only what the restore's later writes replaced, what grew too old meanwhile, or what a mailbox's readers had.
//
// Mutations: let agreeing be enough; let them differ; hold a copy to nothing, or to every message; forgive what is young, an empty copy
// for its first message, or a mailbox whatever is gone; count a copy of another group, or one on its way; go by one server for a reader,
// want one that ends by itself, or let it stand behind or ahead; hold against it where the age limit moved it, or where one begins
// that was given nothing.
func TestEveryCopyIsHeldToWhatWasRestored(t *testing.T) {
	t.Parallel()
	is := func(msgs, first, last uint64) streamCopy { return held("any", msgs, first, last) }
	three := func(c streamCopy) []streamCopy { return []streamCopy{c, c, c} }
	kept := func(c streamCopy, keeps time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor = keeps })
	}
	mailbox := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.dropsOnAcks = true }) }
	at := func(acked, delivered uint64) *server.ConsumerInfo {
		return &server.ConsumerInfo{Name: "reader", AckFloor: server.SequenceInfo{Stream: acked}, Delivered: server.SequenceInfo{Stream: delivered}}
	}
	reads := func(copies int, ends bool) []RestoredReader {
		return []RestoredReader{{Name: "reader", Acked: 2, Delivered: 3, Given: true, Copies: copies, Ends: ends}}
	}
	begins := []RestoredReader{{Name: "reader", Acked: 5, Delivered: 5, Copies: 3}}
	everywhere := []*server.ConsumerInfo{at(2, 3), at(2, 3), at(2, 3)}
	for name, tc := range map[string]struct {
		copies  []streamCopy // one a server
		last    uint64
		readers []RestoredReader
		at      []*server.ConsumerInfo // one a server
		whole   bool
	}{
		"all have it":           {copies: three(is(5, 1, 5)), whole: true},
		"one has none":          {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), is(0, 0, 0)}},
		"one doesn't answer":    {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5)}},
		"one lacks the end":     {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), is(4, 1, 4)}},
		"all agree on nothing":  {copies: three(is(0, 0, 0))},
		"all lost the messages": {copies: three(is(0, 6, 5))},
		"all lost one":          {copies: three(is(4, 1, 5))},
		"one is on its way":     {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), with(is(5, 1, 5), func(c *streamCopy) { c.moving = true })}},
		"one is of another":     {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), with(is(5, 1, 5), func(c *streamCopy) { c.group = "S-2" })}},

		"a later write replaced one":             {copies: three(is(5, 2, 6)), whole: true},
		"a later write replaced one, two gone":   {copies: three(is(4, 3, 6))},
		"one hasn't the later write":             {copies: []streamCopy{is(6, 1, 6), is(6, 1, 6), is(5, 1, 5)}},
		"all have the later write":               {copies: three(is(6, 1, 6)), last: 6, whole: true},
		"none has the write that was confirmed":  {copies: three(is(5, 1, 5)), last: 6},
		"the first grew too old":                 {copies: three(kept(is(3, 3, 5), 50*time.Minute)), whole: true},
		"the first grew too old on one":          {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), kept(is(3, 3, 5), 50*time.Minute)}},
		"the first is gone, and too young":       {copies: three(kept(is(3, 3, 5), 2*time.Hour))},
		"all grew too old":                       {copies: three(kept(is(0, 6, 5), 10*time.Minute)), whole: true},
		"all are gone, the last one too young":   {copies: three(kept(is(0, 6, 5), 50*time.Minute))},
		"a mailbox without what its reader had":  {copies: three(mailbox(is(2, 4, 5))), readers: reads(3, false), at: everywhere, whole: true},
		"a mailbox without one nobody had":       {copies: three(mailbox(is(1, 5, 5))), readers: reads(3, false), at: everywhere},
		"a log without what its reader had":      {copies: three(is(2, 4, 5)), readers: reads(3, false), at: everywhere},
		"its reader is everywhere":               {copies: three(is(5, 1, 5)), readers: reads(3, false), at: everywhere, whole: true},
		"its reader is ahead on one":             {copies: three(is(5, 1, 5)), readers: reads(3, false), at: []*server.ConsumerInfo{at(2, 3), at(2, 3), at(3, 3)}},
		"its reader was given more on one":       {copies: three(is(5, 1, 5)), readers: reads(3, false), at: []*server.ConsumerInfo{at(2, 3), at(2, 3), at(2, 4)}},
		"its reader is where age left it":        {copies: three(kept(is(1, 5, 5), 40*time.Minute)), readers: reads(3, false), at: []*server.ConsumerInfo{at(4, 4), at(2, 3), at(4, 4)}, whole: true},
		"its reader is to begin at the end":      {copies: three(is(5, 1, 5)), readers: begins, at: []*server.ConsumerInfo{at(5, 5), at(5, 0), at(5, 0)}, whole: true},
		"its reader begins before the end":       {copies: three(is(5, 1, 5)), readers: begins, at: []*server.ConsumerInfo{at(5, 5), at(5, 0), at(0, 0)}},
		"its reader is on two":                   {copies: three(is(5, 1, 5)), readers: reads(3, false), at: everywhere[:2]},
		"its reader is behind on one":            {copies: three(is(5, 1, 5)), readers: reads(3, false), at: []*server.ConsumerInfo{at(2, 3), at(2, 3), at(1, 3)}},
		"its reader was given less on one":       {copies: three(is(5, 1, 5)), readers: reads(3, false), at: []*server.ConsumerInfo{at(2, 3), at(2, 3), at(2, 2)}},
		"its reader is kept by one":              {copies: three(is(5, 1, 5)), readers: reads(1, false), at: everywhere[:1], whole: true},
		"its reader is nowhere":                  {copies: three(is(5, 1, 5)), readers: reads(1, false)},
		"a reader that ended":                    {copies: three(is(5, 1, 5)), readers: reads(1, true), whole: true},
		"a reader that ends by itself, and lost": {copies: three(is(5, 1, 5)), readers: reads(1, true), at: []*server.ConsumerInfo{at(0, 0)}},
	} {
		said := map[peerID]holding{}
		for i, member := range []string{"a", "b", "c"} {
			if i >= len(tc.copies) {
				break
			}
			has := holding{copies: map[string]streamCopy{"S": tc.copies[i]}, readers: map[string]map[string]*server.ConsumerInfo{}}
			if i < len(tc.at) {
				has.readers["S"] = map[string]*server.ConsumerInfo{"reader": tc.at[i]}
			}
			said[idOf(member)] = has
		}
		in := []Restored{{Stream: "S", Last: tc.last, Readers: tc.readers, State: server.StreamState{
			Msgs: 5, FirstSeq: 1, LastSeq: 5, FirstTime: noon.Add(-time.Hour), LastTime: noon.Add(-30 * time.Minute)}}}
		if short := shortOf(in, said, 3); (len(short) == 0) != tc.whole {
			t.Errorf("%s: short is %v, want it whole: %t", name, short, tc.whole)
		}
	}
}

// A SERVER'S WORD COUNTS FOR THE LOOK THAT ASKED IT: one that said that it has everything and is silent now has nothing, and what it says
// too late is no answer to the next look.
//
// Mutations: ask in one inbox for all looks; leave the readers out of the question.
func TestAServersWordCountsForOneLook(t *testing.T) {
	t.Parallel()
	ns, err := server.NewServer(&server.Options{ServerName: "a", DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	var conns [2]*nats.Conn
	for i := range conns {
		if conns[i], err = nats.Connect("", nats.InProcessServer(ns)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conns[i].Close)
	}
	asks, answers := conns[0], conns[1]
	type answer struct {
		member string
		msgs   uint64
	}
	rounds := make(chan []answer, 1)
	type word struct {
		inbox string
		body  []byte
	}
	var late []word // What was said to the look before, which reaches it once it is over.
	if _, err := answers.Subscribe(fmt.Sprintf(countsAsked, everyServer), func(m *nats.Msg) {
		var question server.JSzOptions
		if err := json.Unmarshal(m.Data, &question); err != nil || !question.Consumer || !question.Config || !question.RaftGroups {
			t.Errorf("a server is asked %s (%v), want its copies, their settings, groups and readers", m.Data, err)
		}
		said := <-rounds
		for _, before := range late {
			if err := answers.Publish(before.inbox, before.body); err != nil {
				t.Error(err)
			}
		}
		late = nil
		for _, a := range said {
			c := held(a.member, a.msgs, 1, a.msgs)
			info, err := ownCopy{&c}.Jsz(nil)
			if err != nil {
				t.Error(err)
				return
			}
			info.AccountDetails[0].Streams[0].Consumer = []*server.ConsumerInfo{{Name: "reader"}}
			body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: a.member}, Data: info})
			if err == nil {
				err = m.Respond(body)
			}
			if err != nil {
				t.Error(err)
			}
			late = append(late, word{m.Reply, body})
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := answers.Flush(); err != nil {
		t.Fatal(err)
	}
	in := []Restored{{Stream: "S", State: server.StreamState{Msgs: 5, FirstSeq: 1, LastSeq: 5, FirstTime: noon, LastTime: noon},
		Readers: []RestoredReader{{Name: "reader", Copies: 3}}}}
	for _, look := range []struct {
		when  string
		says  []answer
		short []string
	}{
		{"while one lacks some", []answer{{"a", 5}, {"b", 5}, {"c", 3}}, []string{"S"}},
		{"while that has them and another is silent", []answer{{"a", 5}, {"c", 5}}, []string{"S"}},
		{"once all have them", []answer{{"a", 5}, {"b", 5}, {"c", 5}}, nil},
	} {
		rounds <- look.says
		if short, err := ShortOfRestored(t.Context(), asks, in, 3); err != nil || !slices.Equal(short, look.short) {
			t.Errorf("%s short is %v (%v), want %v", look.when, short, err, look.short)
		}
	}
}

// WHO HOLDS NOTHING OF A STREAM SAYS SO ITSELF: one that holds it isn't named, nor one that runs no streams yet, nor one that is silent.
//
// Mutations: name one that holds it; take one without JetStream for one without the stream.
func TestWhoHoldsNothingSaysSoItself(t *testing.T) {
	t.Parallel()
	ns, err := server.NewServer(&server.Options{ServerName: "a", DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	conn, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	holds := held("holds", 5, 1, 5)
	its, err := ownCopy{&holds}.Jsz(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Subscribe(fmt.Sprintf(countsAsked, everyServer), func(m *nats.Msg) {
		for name, info := range map[string]*server.JSInfo{"holds": its, "waits": {Disabled: true}, "c": {}, "b": {}} {
			body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: name}, Data: info})
			if err == nil {
				err = conn.Publish(m.Reply, body)
			}
			if err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if names, err := Without(t.Context(), conn, "S", 5); err != nil || !slices.Equal(names, []string{"b", "c"}) {
		t.Errorf("without the stream are %v (%v), want the two that said so", names, err)
	}
	if names, err := Without(t.Context(), conn, "ANOTHER", 3); err != nil || !slices.Equal(names, []string{"b", "c", "holds"}) {
		t.Errorf("without another stream are %v (%v), want each that runs streams", names, err)
	}
}
