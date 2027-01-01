package shortcopy

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/logging"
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
		r.before = own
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

// leadsOf is the server of member a, which leads consumers of streams: stays are those that no
// other member can take over, and leads what it is told to give up and still has.
type leadsOf struct {
	noCopies
	consumers map[string][]*server.ConsumerInfo
	stays     map[string]bool
	told      []string
	// stream is whether it leads the stream it is asked about, and yields whether that ends when it is
	// told to give it up.
	stream, yields bool
}

func (l *leadsOf) JetStreamStepdownStream(_, stream string) error {
	l.told = append(l.told, stream)
	l.stream = l.stream && !l.yields
	return nil
}

func (l *leadsOf) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	account := &server.AccountDetail{Id: server.DEFAULT_GLOBAL_ACCOUNT}
	for stream, consumers := range l.consumers {
		account.Streams = append(account.Streams, server.StreamDetail{Name: stream, Consumer: slices.Clone(consumers)})
	}
	return &server.JSInfo{AccountDetails: []*server.AccountDetail{account}}, nil
}

func (l *leadsOf) JetStreamStepdownConsumer(_, stream, consumer string) error {
	l.told = append(l.told, consumer)
	if !l.stays[consumer] {
		l.consumers[stream] = slices.DeleteFunc(l.consumers[stream], func(c *server.ConsumerInfo) bool { return c.Name == consumer })
	}
	return nil // Where nobody else can lead it as well.
}

func (l *leadsOf) JetStreamIsConsumerLeader(_, stream, consumer string) bool {
	return slices.ContainsFunc(l.consumers[stream], func(c *server.ConsumerInfo) bool { return c.Name == consumer })
}

func (l *leadsOf) JetStreamIsStreamLeader(string, string) bool { return l.stream }

// logLines is what is logged meanwhile, for a test that runs beside no other.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// taken is how many consumers each event was logged for since it was last asked.
func (l *logLines) taken(t *testing.T) map[string]int {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for line := range bytes.Lines(l.buf.Bytes()) {
		var said struct {
			Msg       string `json:"msg"`
			Consumers int    `json:"consumers"`
		}
		if err := json.Unmarshal(line, &said); err != nil {
			t.Fatal(err)
		}
		out[said.Msg] += said.Consumers
	}
	l.buf.Reset()
	return out
}

// A SERVER WHOSE LIST OF STREAMS STOPPED REFUSES EVERY REQUEST, so its member gives up what it
// leads without one, and says so of nothing that it still leads: one that nobody else can take
// stays, which is said once, and is tried again. One of a single copy has nobody to go to.
//
// Mutation: count what was told to go for gone; say each time that some stay; take one of a
// single copy for given up; or give up those of a stream that is well.
//
//nolint:paralleltest // It reads the log, which is one for the whole process.
func TestAMemberWhoseListStoppedGivesUpItsConsumersItself(t *testing.T) {
	lines := &logLines{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	replicated := func(name string) *server.ConsumerInfo {
		return &server.ConsumerInfo{Name: name, Config: &server.ConsumerConfig{Durable: name},
			Cluster: &server.ClusterInfo{Leader: "a", Replicas: peers("b", "c")}}
	}
	alone := &server.ConsumerInfo{Name: "watch", Config: &server.ConsumerConfig{AckPolicy: server.AckNone}, Cluster: &server.ClusterInfo{Leader: "a"}}
	synctest.Test(t, func(t *testing.T) {
		ns := &leadsOf{stays: map[string]bool{"two": true}, consumers: map[string][]*server.ConsumerInfo{
			"S": {replicated("one"), replicated("two"), replicated("three"), alone}, "WELL": {replicated("other")}}}
		w := &Watch{ns: ns, leads: ns, stopped: writesAll, wake: make(chan struct{}, 1), record: recordOf("a")}
		for _, c := range []struct {
			name string
			told []string
			says map[string]int
			// then happens before.
			then func()
		}{
			{"at first", []string{"one", "two", "three"}, map[string]int{"consumer_leads_handed_over": 2, "consumer_leads_kept": 1}, func() {}},
			{"again", []string{"two"}, map[string]int{}, func() {}},
			{"once another can take it", []string{"two"}, map[string]int{"consumer_leads_handed_over": 1}, func() { clear(ns.stays) }},
			{"with nothing left", nil, map[string]int{}, func() {}},
		} {
			c.then()
			ns.told = nil
			w.handOverConsumers(nil, []string{"S"}, "b", true, time.Now())
			if says := lines.taken(t); !slices.Equal(ns.told, c.told) || !maps.Equal(says, c.says) {
				t.Errorf("%s: %q were told to go, and it says %v; want %q and %v", c.name, ns.told, says, c.told, c.says)
			}
			time.Sleep(consumersEvery)
		}
		if left := len(ns.consumers["S"]) + len(ns.consumers["WELL"]); left != 2 {
			t.Errorf("%d consumers are left, want the watch and the other stream's", left)
		}
	})
}

// ANOTHER MEMBER'S REFUSAL ISN'T THE LEADER'S ANSWER: one whose list of streams stopped refuses first
// what this member is asked, and gives its lead up all the same. So its own server says whether
// it did. Any other refusal is its own. ONE WHOSE OWN LIST STOPPED REFUSES ITSELF, so its server is
// told in process.
//
// Mutation: take that refusal for the answer, any other for somebody else's, or the lead for gone
// unasked; or ask a server that refuses.
//
//nolint:paralleltest // It reads the log, which is one for the whole process.
func TestALeadThatWentIsNotCalledKept(t *testing.T) {
	lines := &logLines{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, ServerName: "a"})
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
	refusal := make(chan *server.ApiError, 1)
	jsapitest.Handle(t, conn, "$JS.API.STREAM.LEADER.STEPDOWN.S", func(m *nats.Msg) {
		var with *server.ApiError
		select {
		case with = <-refusal:
		case <-t.Context().Done(): // A request more than there are cases.
			return
		}
		body, err := json.Marshal(server.JSApiStreamLeaderStepDownResponse{ApiResponse: server.ApiResponse{Error: with}})
		if err != nil {
			t.Error(err)
		}
		if err := m.Respond(body); err != nil {
			t.Error(err)
		}
	})
	for name, c := range map[string]struct {
		refusal *server.ApiError
		leads   bool
		want    string
		// unlisted is whether this member's own list stopped, and yields whether its stream goes
		// when its server is told in process.
		unlisted, yields bool
	}{
		"no refusal":                          {nil, true, "stream_lead_handed_over", false, false},
		"another's, and it went":              {server.NewJSClusterNotAvailError(), false, "stream_lead_handed_over", false, false},
		"another's, and it stayed":            {server.NewJSClusterNotAvailError(), true, "stream_lead_kept_by_short_copy", false, false},
		"its own, and another leads":          {server.NewJSClusterNotLeaderError(), false, "stream_lead_kept_by_short_copy", false, false},
		"its own list stopped":                {nil, true, "stream_lead_handed_over", true, true},
		"its own list stopped, and it stayed": {nil, true, "stream_lead_kept_by_short_copy", true, false},
	} {
		leads := &leadsOf{stream: c.leads, yields: c.yields}
		w := &Watch{engine: conn, leads: leads}
		if !c.unlisted {
			refusal <- c.refusal
		}
		w.handOver(handOver{pair: pair{"S", idOf("b")}, to: "b"}, c.unlisted)
		if said := slices.Collect(maps.Keys(lines.taken(t))); !slices.Equal(said, []string{c.want}) {
			t.Errorf("%s: the log says %q, want %s", name, said, c.want)
		}
		if told := len(leads.told) > 0; told != c.unlisted {
			t.Errorf("%s: its server was told in process %t, want %t", name, told, c.unlisted)
		}
	}
}
