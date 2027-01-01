package shortcopy

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// WHAT A RESTORE PUT IN IS WHAT EVERY COPY IS HELD TO, by its own server's count: neither do copies vouch for one another that all lost the same,
// nor is one short that lacks only what the restore's later writes replaced, what grew too old meanwhile, or what a mailbox's readers had. Copies on
// servers whose clocks are apart are alike though the age limit takes more from one, as much as its clock tells.
//
// Mutations: let agreeing be enough; let them differ; hold a copy to nothing, or to every message; forgive what is young, an empty copy
// for its first message, or a mailbox whatever is gone; count a copy of another group, or one on its way; go by one server for a reader,
// want one that ends by itself, or let it stand behind or ahead; hold against it where the age limit moved it, or where one begins
// that was given nothing; want the same of two clocks, or go by no clock.
func TestEveryCopyIsHeldToWhatWasRestored(t *testing.T) {
	t.Parallel()
	is := func(msgs, first, last uint64) streamCopy { return held("any", msgs, first, last) }
	three := func(c streamCopy) []streamCopy { return []streamCopy{c, c, c} }
	kept := func(c streamCopy, keeps time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor = keeps })
	}
	// ahead is a copy that keeps an hour's messages on a server whose clock is so far ahead, and whose first message is so much younger.
	ahead := func(c streamCopy, clock, younger time.Duration) streamCopy {
		return with(kept(c, time.Hour), func(c *streamCopy) { c.at, c.firstAt = c.at.Add(clock), c.firstAt.Add(younger) })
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
		"the first grew too old on one":          {copies: []streamCopy{is(5, 1, 5), is(5, 1, 5), with(kept(is(3, 3, 5), 50*time.Minute), func(c *streamCopy) { c.firstAt = noon.Add(-45 * time.Minute) })}},
		"the first is gone, and too young":       {copies: three(kept(is(3, 3, 5), 2*time.Hour))},
		"one's clock is ahead":                   {copies: []streamCopy{kept(is(5, 1, 5), time.Hour), kept(is(5, 1, 5), time.Hour), ahead(is(3, 3, 5), 10*time.Second, 12*time.Second)}, whole: true},
		"each clock is another":                  {copies: []streamCopy{ahead(is(4, 2, 5), 2*time.Second, 2*time.Second), kept(is(5, 1, 5), time.Hour), ahead(is(3, 3, 5), 4*time.Second, 4*time.Second)}, whole: true},
		"one lacks more than its clock tells":    {copies: []streamCopy{kept(is(5, 1, 5), time.Hour), kept(is(5, 1, 5), time.Hour), ahead(is(3, 3, 5), 0, 12*time.Second)}},
		"one's clock is ahead, and it ends late": {copies: []streamCopy{kept(is(5, 1, 5), time.Hour), kept(is(5, 1, 5), time.Hour), ahead(is(4, 3, 6), 10*time.Second, 12*time.Second)}},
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
			has := holding{server: member, copies: map[string]streamCopy{"S": tc.copies[i]}, readers: map[string]map[string]*server.ConsumerInfo{}}
			if i < len(tc.at) {
				has.readers["S"] = map[string]*server.ConsumerInfo{"reader": tc.at[i]}
			}
			said[idOf(member)] = has
		}
		in := []Restored{{Stream: "S", Last: tc.last, Readers: tc.readers, Unlisted: true, State: server.StreamState{
			Msgs: 5, FirstSeq: 1, LastSeq: 5, FirstTime: noon.Add(-time.Hour), LastTime: noon.Add(-30 * time.Minute)}}}
		if short := shortOf(in, said, 3); (len(short) == 0) != tc.whole {
			t.Errorf("%s: short is %v, want it whole: %t", name, short, tc.whole)
		}
	}
}

// WHOEVER READS THE END LEARNS WHICH SERVER HAS HOW MUCH, and which reader isn't where it was: no server that has everything is named, unless
// they all have enough and differ. Of many readers the first few are.
//
// Mutations: name a server that lacks nothing; name every reader; leave out who leads none, or that one is silent.
func TestWhatIsMissingIsSaidByServer(t *testing.T) {
	t.Parallel()
	mailbox := func(msgs, last uint64) streamCopy {
		return with(held("any", msgs, 1, last), func(c *streamCopy) { c.dropsOnAcks = true })
	}
	owed := []Owed{{Stored: noon, Messages: 7}}
	reads := func(names ...string) (all []RestoredReader) {
		for _, name := range names {
			all = append(all, RestoredReader{Name: name, Copies: 3, Owed: owed})
		}
		return all
	}
	for name, tc := range map[string]struct {
		copies  map[string]streamCopy
		readers []RestoredReader
		at      map[string]server.ConsumerInfo // every reader's, by its server
		want    []string
	}{
		"each lacks something else": {copies: map[string]streamCopy{"c": mailbox(5, 9), "a": mailbox(7, 8), "b": {}, "d": mailbox(7, 9)},
			want: []string{"a has it up to message 8 of 9", "b has it up to message 0 of 9", "c has 5 of 7 messages"}},
		"one has none, and one joins": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": with(mailbox(7, 9), func(c *streamCopy) { c.moving = true }), "c": {group: "none"}},
			want: []string{"b's copy is still joining its group or leaving it", "c has none of it"}},
		"one is silent": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": mailbox(7, 9)}, want: []string{"2 servers answered"}},
		"they differ": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": mailbox(8, 10), "c": mailbox(7, 9)},
			want: []string{"its copies aren't alike", "a has 7 messages up to 9 in the group S-1", "b has 8 messages up to 10 in the group S-1",
				"c has 7 messages up to 9 in the group S-1"}},
		"its readers are gone": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": mailbox(7, 9), "c": mailbox(7, 9)}, readers: reads("p", "q", "r", "s", "t"),
			want: []string{"its reader p is where it was on 0 of 3 servers", "its reader q is where it was on 0 of 3 servers",
				"its reader r is where it was on 0 of 3 servers", "and 2 more readers"}},
		"its reader lacks some": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": mailbox(7, 9), "c": mailbox(7, 9)}, readers: reads("p"),
			at:   map[string]server.ConsumerInfo{"a": {}, "b": {NumPending: 2, NumAckPending: 1, Cluster: &server.ClusterInfo{Leader: "b"}}, "c": {}},
			want: []string{"its reader p has 3 of its 7 messages"}},
		"nobody leads its reader": {copies: map[string]streamCopy{"a": mailbox(7, 9), "b": mailbox(7, 9), "c": mailbox(7, 9)}, readers: reads("p"),
			at: map[string]server.ConsumerInfo{"a": {}, "b": {}, "c": {}}, want: []string{"nobody leads its reader p"}},
	} {
		said := map[peerID]holding{}
		for member, c := range tc.copies {
			has := holding{server: member, copies: map[string]streamCopy{"S": c}, readers: map[string]map[string]*server.ConsumerInfo{"S": {}}}
			if c.group == "none" {
				has.copies = nil
			}
			if at, there := tc.at[member]; there {
				at.Cluster = cmp.Or(at.Cluster, &server.ClusterInfo{Leader: "another"})
				for _, one := range tc.readers {
					has.readers["S"][one.Name] = &at
				}
			}
			said[idOf(member)] = has
		}
		in := Restored{Stream: "S", Owed: owed, Readers: tc.readers, State: server.StreamState{Msgs: 7, FirstSeq: 1, LastSeq: 9, FirstTime: noon, LastTime: noon}}
		if got := shortOf([]Restored{in}, said, 3); len(got) != 1 || got[0].Stream != "S" || !slices.Equal(got[0].Lacks, tc.want) {
			t.Errorf("%s: it says %q, want %q", name, got, tc.want)
		}
	}
}

// EACH READER IS OWED ITS OWN MESSAGES, whoever else got further: here one has read nothing of its ten, and another one has confirmed all up to the
// thousandth. The backup still holds some that everybody has confirmed, which the servers delete sooner or later, and a copy is whole either way.
//
// Mutations: forgive all below the furthest reader; hold a copy to what everybody has confirmed; go by its count alone, or by a follower's; count what
// is out as lost, or what grew too old.
func TestEachReaderIsOwedItsOwnMessages(t *testing.T) {
	t.Parallel()
	const owed = 10
	var stored []Owed
	for i := range owed {
		stored = OwedToo(stored, noon.Add(-time.Hour).Add(time.Duration(i)*(expiryMargin/owed)))
	}
	if len(stored) != 1 || stored[0].Messages != owed {
		t.Errorf("ten messages within one margin are kept as %v, want one number", stored)
	}
	type counts struct {
		pending uint64
		out     int
		leads   bool
	}
	unread := []counts{{pending: owed, leads: true}, {}, {}}
	for name, tc := range map[string]struct {
		confirmed   uint64 // how many the backup holds that nobody is owed
		msgs, first uint64 // of every copy
		keeps       time.Duration
		reads       []counts // the first reader's, one a server
		whole       bool
	}{
		"as the backup has it":                         {confirmed: 2, msgs: 12, first: 1, reads: unread, whole: true},
		"what all have confirmed is gone":              {confirmed: 2, msgs: 10, first: 1, reads: unread, whole: true},
		"its messages are gone, and it was reset":      {confirmed: 2, msgs: 0, first: 1001, reads: []counts{{leads: true}, {}, {}}},
		"one of them is gone":                          {confirmed: 2, msgs: 9, first: 2, reads: []counts{{pending: 9, leads: true}, {}, {}}},
		"they are gone, and what nobody is owed isn't": {confirmed: 12, msgs: 12, first: 500, reads: []counts{{leads: true}, {}, {}}},
		"one is gone, and its leader still counts it":  {confirmed: 2, msgs: 9, first: 2, reads: unread},
		"only a follower counts them":                  {confirmed: 12, msgs: 12, first: 500, reads: []counts{{leads: true}, {pending: owed}, {}}},
		"nobody leads it":                              {confirmed: 2, msgs: 12, first: 1, reads: []counts{{pending: owed}, {pending: owed}, {pending: owed}}},
		"it was given some":                            {confirmed: 2, msgs: 10, first: 1, reads: []counts{{pending: 7, out: 3, leads: true}, {}, {}}, whole: true},
		"they grew too old":                            {confirmed: 2, msgs: 0, first: 1001, keeps: 50 * time.Minute, reads: []counts{{leads: true}, {}, {}}, whole: true},
		"they are gone, and too young":                 {confirmed: 2, msgs: 0, first: 1001, keeps: 2 * time.Hour, reads: []counts{{leads: true}, {}, {}}},
	} {
		said := map[peerID]holding{}
		for i, member := range []string{"a", "b", "c"} {
			is := with(held("any", tc.msgs, tc.first, 1000), func(c *streamCopy) { c.dropsOnAcks, c.keepsFor = true, tc.keeps })
			of := func(c counts) *server.ConsumerInfo {
				one := &server.ConsumerInfo{NumPending: c.pending, NumAckPending: c.out, Cluster: &server.ClusterInfo{Leader: "another"}}
				if c.leads {
					one.Cluster.Leader = member
				}
				return one
			}
			behind, ahead := of(tc.reads[i]), of(counts{leads: i == 1})
			if c := tc.reads[0]; c.out > 0 {
				behind.Delivered.Stream = uint64(c.out)
			}
			ahead.AckFloor.Stream, ahead.Delivered.Stream = 1000, 1000
			said[idOf(member)] = holding{server: member, copies: map[string]streamCopy{"S": is},
				readers: map[string]map[string]*server.ConsumerInfo{"S": {"behind": behind, "ahead": ahead}}}
		}
		in := Restored{Stream: "S", Owed: stored, State: server.StreamState{Msgs: owed + tc.confirmed, FirstSeq: 1, LastSeq: 1000,
			FirstTime: noon.Add(-time.Hour), LastTime: noon.Add(-time.Hour)}, Readers: []RestoredReader{
			{Name: "ahead", Acked: 1000, Delivered: 1000, Given: true, Copies: 3},
			{Name: "behind", Copies: 3, Owed: stored, Delivered: uint64(tc.reads[0].out), Given: tc.reads[0].out > 0}}}
		if short := shortOf([]Restored{in}, said, 3); (len(short) == 0) != tc.whole {
			t.Errorf("%s: short is %v, want it whole: %t", name, short, tc.whole)
		}
	}
}

// MESSAGES THAT GROW TOO OLD AT DIFFERENT TIMES ARE COUNTED APART, and a stream whose backup doesn't list them is named, not passed over.
//
// Mutations: count all as one; name none.
func TestWhatIsOwedIsCountedByAge(t *testing.T) {
	t.Parallel()
	owed := OwedToo(OwedToo(OwedToo(nil, noon.Add(-2*time.Hour)), noon.Add(-time.Hour)), noon.Add(-time.Hour+time.Second))
	c := with(held("any", 2, 2, 3), func(c *streamCopy) { c.keepsFor = 90 * time.Minute })
	if left := c.stillOwed(owed); len(owed) != 2 || left != 2 {
		t.Errorf("%d numbers, and %d messages are left after 90 minutes; want 2 of each", len(owed), left)
	}
	if names := Unlisted([]Restored{{Stream: "A"}, {Stream: "B", Unlisted: true}}); !slices.Equal(names, []string{"B"}) {
		t.Errorf("not listed is %v, want B alone", names)
	}
}

// A SERVER'S WORD COUNTS FOR THE LOOK THAT ASKED IT: one that said that it has everything and is silent until the look ends has nothing,
// and what it says after that is no answer to the next look.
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
	jsapitest.Handle(t, answers, fmt.Sprintf(countsAsked, everyServer), func(m *nats.Msg) {
		var question server.JSzOptions
		if err := json.Unmarshal(m.Data, &question); err != nil || !question.Consumer || !question.Config || !question.RaftGroups {
			t.Errorf("a server is asked %s (%v), want its copies, their settings, groups and readers", m.Data, err)
		}
		var said []answer
		select {
		case said = <-rounds:
		case <-t.Context().Done(): // A question more than there are looks.
			return
		}
		before := late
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
		// AFTER THIS LOOK'S OWN: before them, all three would have answered, and the look would end on the old words, short by chance.
		for _, one := range before {
			if err := answers.Publish(one.inbox, one.body); err != nil {
				t.Error(err)
			}
		}
	})
	if err := answers.Flush(); err != nil {
		t.Fatal(err)
	}
	in := []Restored{{Stream: "S", State: server.StreamState{Msgs: 5, FirstSeq: 1, LastSeq: 5, FirstTime: noon, LastTime: noon},
		Readers: []RestoredReader{{Name: "reader", Copies: 3}}}}
	for _, look := range []struct {
		when  string
		says  []answer
		short []ShortRestored
	}{
		{"while one lacks some", []answer{{"a", 5}, {"b", 5}, {"c", 3}}, []ShortRestored{{Stream: "S", Lacks: []string{"c has it up to message 3 of 5"}}}},
		{"while that has them and another is silent", []answer{{"a", 5}, {"c", 5}}, []ShortRestored{{Stream: "S",
			Lacks: []string{"2 servers answered", "its reader reader is where it was on 2 of 3 servers"}}}},
		{"once all have them", []answer{{"a", 5}, {"b", 5}, {"c", 5}}, nil},
	} {
		rounds <- look.says
		ctx, end := context.WithCancel(t.Context())
		if len(look.says) < 3 { // Before anybody is asked again.
			ctx, end = context.WithTimeout(t.Context(), askedAgain/2)
		}
		short, err := ShortOfRestored(ctx, asks, in, 3, 3)
		end()
		if err != nil || !reflect.DeepEqual(short, look.short) {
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
	jsapitest.Handle(t, conn, fmt.Sprintf(countsAsked, everyServer), func(m *nats.Msg) {
		for name, info := range map[string]*server.JSInfo{"holds": its, "waits": {Disabled: true}, "c": {}, "b": {}} {
			body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: name}, Data: info})
			if err == nil {
				err = conn.Publish(m.Reply, body)
			}
			if err != nil {
				t.Error(err)
			}
		}
	})
	ctx, end := context.WithTimeout(t.Context(), 5*time.Second) // One of the five says nothing, and the others have long answered by then.
	defer end()
	if names, err := Without(ctx, conn, "S", 5); err != nil || !slices.Equal(names, []string{"b", "c"}) {
		t.Errorf("without the stream are %v (%v), want the two that said so", names, err)
	}
	if names, err := Without(t.Context(), conn, "ANOTHER", 3); err != nil || !slices.Equal(names, []string{"b", "c", "holds"}) {
		t.Errorf("without another stream are %v (%v), want each that runs streams", names, err)
	}
}

// A SERVER THAT IS SLOW ONLY MAKES THE LOOK LONGER, and one that a question didn't reach is asked again: neither holds nothing for that.
// Where all have answered and it isn't enough yet, all are asked again, and the last word of each counts.
//
// Mutations: end the look once a server had its time; ask once; go by a server's first word.
func TestALookWaitsForASlowServer(t *testing.T) {
	t.Parallel()
	in := []Restored{{Stream: "S", State: server.StreamState{Msgs: 5, FirstSeq: 1, LastSeq: 5, FirstTime: noon, LastTime: noon}}}
	whole := func(ctx context.Context, conn *nats.Conn) error {
		short, err := ShortOfRestored(ctx, conn, in, 3, 3)
		if err == nil && len(short) > 0 {
			err = fmt.Errorf("short is %v", short)
		}
		return err
	}
	gone := func(ctx context.Context, conn *nats.Conn) error {
		names, err := Without(ctx, conn, "S", 3)
		if err == nil && len(names) != 3 {
			err = fmt.Errorf("without it are only %v", names)
		}
		return err
	}
	for name, tc := range map[string]struct {
		look func(context.Context, *nats.Conn) error
		// says is which inbox server c answers in at each question, of all that came so far, and whether it holds the stream.
		says   func(inboxes []string) (inbox string, holds bool)
		others bool // whether the others hold it
	}{
		"its answer to the first question comes after the second": {look: whole, others: true, says: func(asked []string) (string, bool) {
			if len(asked) == 2 {
				return asked[0], true
			}
			return "", true
		}},
		"the first question doesn't reach it": {look: whole, others: true, says: func(asked []string) (string, bool) {
			if len(asked) == 1 {
				return "", true
			}
			return asked[len(asked)-1], true
		}},
		"it still holds what was deleted, and then doesn't": {look: gone, says: func(asked []string) (string, bool) {
			return asked[len(asked)-1], len(asked) == 1
		}},
	} {
		t.Run(name, func(t *testing.T) {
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
			answer := func(inbox, member string, holds bool) {
				info := &server.JSInfo{}
				if holds {
					c := held(member, 5, 1, 5)
					if info, err = (ownCopy{&c}).Jsz(nil); err != nil {
						t.Error(err)
						return
					}
				}
				body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: member}, Data: info})
				if err == nil {
					err = conn.Publish(inbox, body)
				}
				if err != nil {
					t.Error(err)
				}
			}
			var asked []string
			jsapitest.Handle(t, conn, fmt.Sprintf(countsAsked, everyServer), func(m *nats.Msg) {
				asked = append(asked, m.Reply)
				answer(m.Reply, "a", tc.others)
				answer(m.Reply, "b", tc.others)
				if inbox, holds := tc.says(asked); inbox != "" {
					answer(inbox, "c", holds)
				}
			})
			ctx, end := context.WithTimeout(t.Context(), time.Minute)
			defer end()
			if err := tc.look(ctx, conn); err != nil {
				t.Errorf("%v, though the third server only took its time", err)
			}
		})
	}
}
