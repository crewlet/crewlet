package jsapi_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// answer is what a case has a question answered with, over nc.
type answer = func(nc *nats.Conn, asked *jsapitest.Read) error

func truly(_ *nats.Conn, asked *jsapitest.Read) error { return asked.Pass() }

// oneAway is the leader's word with one of its two followers not heard from.
func oneAway(_ *nats.Conn, asked *jsapitest.Read) error {
	return asked.Changed(func(info *server.StreamInfo) { info.Cluster = awayCluster() })
}

// awayCluster is a group of three with one member not heard from.
func awayCluster() *server.ClusterInfo {
	return &server.ClusterInfo{Name: "three", Leader: "a", Replicas: []*server.PeerInfo{
		{Name: "b", Current: true, Active: time.Millisecond}, {Name: "c", Offline: true, Active: time.Hour}}}
}

// theOld is the message a leader that was replaced since still takes for the newest.
func theOld(nc *nats.Conn, asked *jsapitest.Read) error {
	return reply(nc, asked, server.JSApiMsgGetResponse{Message: &server.StoredMsg{Subject: "log.a", Sequence: 1, Data: []byte("held")}})
}

// provenReads is LOG with "held"@1 and "new"@2 on log.a and another message past them, and how
// often its readers asked: what the leader says of the stream, the leader for one message, any
// member for one, and for a pass.
type provenReads struct {
	srv                       *server.Server
	js                        jetstream.JetStream
	leader                    *jsapi.Leader
	info, get, direct, passes *jsapitest.Held
}

// provenBy opens them, the first three each answered as a case says. anyMember is whether the
// stream lets every member answer.
func provenBy(t *testing.T, anyMember bool, info, get, direct answer) provenReads {
	t.Helper()
	return provenByPasses(t, anyMember, info, get, direct, truly)
}

// provenByPasses is [provenBy] with the question for a pass answered as a case says too.
func provenByPasses(t *testing.T, anyMember bool, info, get, direct, pass answer) provenReads {
	t.Helper()
	srv, js := leaderServerFor(t)
	if _, err := js.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"},
		AllowDirect: anyMember}); err != nil {
		t.Fatal(err)
	}
	published(t, js, "log.a", []byte("new"))
	published(t, js, "log.b", []byte("past them"))
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	var answering sync.WaitGroup
	t.Cleanup(answering.Wait)
	answered := func(subject string, by answer) *jsapitest.Held {
		h := jsapitest.Hold(t, srv, subject)
		answering.Go(func() {
			for {
				asked, err := h.Next(t.Context())
				if err != nil {
					return
				}
				if err := by(js.Conn(), asked); err != nil && t.Context().Err() == nil {
					t.Errorf("answer a question on %s: %v", subject, err)
				}
			}
		})
		return h
	}
	return provenReads{srv: srv, js: js, leader: leader,
		info: answered(jsapitest.StreamInfo("LOG"), info), get: answered(jsapitest.MsgGet("LOG"), get),
		direct: answered(fmt.Sprintf(server.JSDirectMsgGetT, "LOG"), direct),
		passes: answered(jsapitest.ConsumerCreate("LOG"), pass)}
}

// read is log.a as r reads it, with waits that no loaded box runs out.
func (p provenReads) read(t *testing.T, r jsapi.Reading) (jsapi.Delivery, error) {
	t.Helper()
	if r.Proof == nil {
		r.Proof = new(jsapi.Proof)
	}
	r.Term, r.Quiet = time.Minute, time.Minute
	return p.leader.Proven(t.Context(), "log.a", r)
}

// isNew holds what was read to the newest message.
func isNew(t *testing.T, what string, got jsapi.Delivery, err error) {
	t.Helper()
	if err != nil || string(got.Data) != "new" || got.Sequence != 2 || len(got.Header) != 0 {
		t.Errorf("%s: read %q@%d %v, %v; want \"new\"@2 without a header", what, got.Data, got.Sequence, got.Header, err)
	}
}

// WHILE A MEMBER IS AWAY, THE COPY THAT ANSWERS SHOWS THAT IT IS CURRENT: the member that is away
// may lead by then, and the one that says it leads answers one message from its old copy as if
// nothing had happened. So that one isn't asked for it, and a copy that ends before the index did,
// or doesn't say where it ends, is not believed.
//
// Mutations: ask whoever takes itself for the leader; take a copy's answer wherever it ends; ask
// one member alone; ask any member though the stream doesn't let one answer.
func TestAReadIsHeldToTheStreamsEndWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	behind := func(nc *nats.Conn, asked *jsapitest.Read) error {
		value, end := nats.NewMsg(asked.Reply()), nats.NewMsg(asked.Reply())
		value.Data = []byte("held")
		value.Header = nats.Header{server.JSStream: {"LOG"}, server.JSSubject: {"log.a"}, server.JSSequence: {"1"},
			server.JSTimeStamp: {time.Unix(1, 0).UTC().Format(time.RFC3339Nano)}, server.JSNumPending: {"0"}}
		end.Header = nats.Header{"Status": {"204"}, "Description": {"EOB"}, server.JSUpToSequence: {"1"}}
		return errors.Join(nc.PublishMsg(value), nc.PublishMsg(end))
	}
	absent := func(nc *nats.Conn, asked *jsapitest.Read) error {
		end := nats.NewMsg(asked.Reply())
		end.Header = nats.Header{"Status": {"404"}, "Description": {"No Results"}}
		return nc.PublishMsg(end)
	}
	silent := func(*nats.Conn, *jsapitest.Read) error { return nil }
	for _, tc := range []struct {
		name         string
		members      []answer // that are asked, one after the other
		asks, passes int
	}{
		{"one whose copy reaches it", []answer{truly}, 1, 0},
		{"one whose copy ends before, then one that reaches it", []answer{behind, truly}, 2, 0},
		{"two whose copies end before", []answer{behind, behind, truly}, 2, 1},
		{"one that finds nothing", []answer{absent, truly}, 1, 1},
		{"one that says nothing", []answer{silent, truly}, 1, 1},
		{"none, since the leader alone answers", nil, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, tc.members != nil, oneAway, theOld, func(nc *nats.Conn, asked *jsapitest.Read) error {
				if asked.N > len(tc.members) {
					return asked.Pass()
				}
				return tc.members[asked.N-1](nc, asked)
			})
			got, err := p.read(t, jsapi.Reading{})
			isNew(t, tc.name, got, err)
			if asks, passes, gets := p.direct.Count(), p.passes.Count(), p.get.Count(); asks != tc.asks || passes != tc.passes || gets != 0 {
				t.Errorf("asked %d members, made %d passes and asked the leader for the message %d times; want %d, %d and 0",
					asks, passes, gets, tc.asks, tc.passes)
			}
		})
	}
}

// ONE WORD OF THE LEADER SERVES THE READS THAT FOLLOW IT, so that they ask for it once; a reader
// that wants its own gets it, and so does the next one once a caller was told otherwise.
//
// Mutations: keep no word; go by one that a caller ended; or by one though the reader asks anew.
func TestALeadersWordServesTheReadsAfterIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, true, truly, truly, truly)
	word := new(jsapi.Proof)
	asks := func(what string, r jsapi.Reading) int {
		t.Helper()
		before := p.info.Count()
		r.Proof = word
		got, err := p.read(t, r)
		isNew(t, what, got, err)
		return p.info.Count() - before
	}
	// ONE PAIR IN A HUNDRED IS ENOUGH: on a box as slow as that a word may be over before it is used.
	served := false
	for range 100 {
		if asks("the first", jsapi.Reading{Anew: true}) != 1 {
			t.Fatal("a reader that wants the leader's word itself did not ask for it once")
		}
		if served = asks("the next", jsapi.Reading{}) == 0; served {
			break
		}
	}
	if !served {
		t.Error("no read went by the word of the one before it")
	}
	if n := asks("anew, though a word is good", jsapi.Reading{Anew: true}); n != 1 {
		t.Errorf("a reader that wants the leader's word itself asked for it %d times, want once", n)
	}
	word.End()
	if n := asks("after a caller was told otherwise", jsapi.Reading{}); n != 1 {
		t.Errorf("asked for the leader's word %d times once a caller was told otherwise, want once", n)
	}
	if n := p.direct.Count() + p.passes.Count(); n != 0 {
		t.Errorf("%d questions to other copies while every member follows the leader, want none", n)
	}
}

// AN ANSWER THAT HOLDS THE PROCESS'S OWN WRITE NEEDS NOBODY'S WORD, and one from before it is not
// taken, whoever gives it, a word of the leader's that is good among them: the write is stored, so
// that copy is an old one.
//
// Mutations: ask for the word all the same; take whatever comes; read on an index that ends
// before the write, or take what it doesn't name for absent.
func TestAReadAfterAWriteTakesNothingFromBeforeIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, true, oneAway, truly, truly)
	// ONE IN A HUNDRED IS ENOUGH: on a box as slow as that a write may be old before it is read back.
	served := false
	for i := 0; i < 100 && !served; i++ {
		infos, word := p.info.Count(), new(jsapi.Proof)
		word.Wrote("log.a", 2, time.Now())
		got, err := p.read(t, jsapi.Reading{Proof: word})
		isNew(t, "past the write", got, err)
		served = p.info.Count() == infos
	}
	if !served {
		t.Error("every read-back asked for the leader's word")
	}
	// Each of the two that say what the leader holds, from before the write for a while.
	at := func(first int, old, then answer) answer {
		return func(nc *nats.Conn, asked *jsapitest.Read) error {
			if asked.N <= first {
				return old(nc, asked)
			}
			return then(nc, asked)
		}
	}
	ends := func(held map[string]uint64) answer {
		return func(nc *nats.Conn, asked *jsapitest.Read) error {
			return asked.Changed(func(info *server.StreamInfo) {
				info.State.LastSeq, info.State.Subjects = 1, held
				info.Cluster = awayCluster()
			})
		}
	}
	for what, tc := range map[string]struct {
		info, get answer
		others    int
	}{
		"answered from before the write":                 {oneAway, theOld, 1},
		"answered so by a leader that all follow, twice": {truly, at(2, theOld, truly), 0},
		"by an index from before it":                     {at(1, ends(map[string]uint64{"log.a": 1}), truly), at(1, theOld, truly), 0},
		"by an index that names nothing yet":             {at(1, ends(nil), truly), at(1, theOld, truly), 0},
	} {
		// JUST NOW, and so for the leader's word as well, or some time ago.
		for when, wrote := range map[string]func(*jsapi.Proof){
			"just now":      func(word *jsapi.Proof) { word.Wrote("log.a", 2, time.Now()) },
			"some time ago": func(word *jsapi.Proof) { word.WroteForGood("log.a", 2) },
		} {
			p := provenBy(t, true, tc.info, tc.get, truly)
			word := new(jsapi.Proof)
			wrote(word)
			got, err := p.read(t, jsapi.Reading{Proof: word})
			isNew(t, what+", "+when, got, err)
			// AN INDEX FROM BEFORE THE WRITE IS AN OLD LEADER'S: it is asked again, and nothing is
			// read on it.
			if n := p.direct.Count() + p.passes.Count(); n != tc.others {
				t.Errorf("%s, %s: %d questions to other copies, want %d", what, when, n, tc.others)
			}
		}
	}
}

// NOTHING FOUND IS AN ANSWER ONLY WHERE THE LEADER NAMES NOTHING: a leader that was replaced finds
// nothing for a message its successor stored, and a server says so of a file it can't read. Named
// and not found, twice, is [jsapi.ErrUnread].
//
// Mutations: take nothing found on a word that is kept; ask for the message before the names; or
// answer ErrNoMessage for one that is named.
func TestNothingFoundIsHeldToWhatTheLeaderNames(t *testing.T) {
	t.Parallel()
	none := func(nc *nats.Conn, asked *jsapitest.Read) error {
		return reply(nc, asked, server.JSApiMsgGetResponse{ApiResponse: server.ApiResponse{Error: server.NewJSNoMessageFoundError()}})
	}
	p := provenBy(t, true, truly, none, truly)
	if got, err := p.read(t, jsapi.Reading{}); !errors.Is(err, jsapi.ErrUnread) || errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a message the leader names and does not find = %q, %v; want ErrUnread", got.Data, err)
	}
	if n := p.get.Count(); n != 2 {
		t.Errorf("it was asked for %d times, want 2", n)
	}

	word := new(jsapi.Proof)
	p = provenBy(t, true, truly, func(nc *nats.Conn, asked *jsapitest.Read) error {
		if asked.N == 2 {
			return none(nc, asked)
		}
		return asked.Pass()
	}, truly)
	for _, what := range []string{"which gives the word", "on the word, not found at first"} {
		got, err := p.read(t, jsapi.Reading{Proof: word})
		isNew(t, what, got, err)
	}

	before := p.get.Count()
	if got, err := p.leader.Proven(t.Context(), "log.never", jsapi.Reading{Proof: new(jsapi.Proof)}); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a subject nobody wrote = %q, %v; want ErrNoMessage", got.Data, err)
	}
	if n := p.get.Count() - before; n != 0 {
		t.Errorf("a subject the leader does not name was asked for %d times, want never", n)
	}
}

// HEADERS THAT DO NOT DECODE ARE SAID, whichever copy the message is read from: without them nothing
// tells a value from the marker of a removal.
//
// Mutation: in [jsapi.Leader.Proven]'s pass take such a message as it comes.
func TestAMessageWhoseHeadersDoNotDecodeIsSaidToBeOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		anyMember bool
		info      answer
	}{
		"of the leader":  {true, truly},
		"of any member":  {true, oneAway},
		"through a pass": {false, oneAway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, tc.anyMember, tc.info, truly, truly)
			storeRaw(t, p.srv, "log.a", "NATS/1.0\r\nthis line names no header\r\n\r\n", "a value")
			if got, err := p.read(t, jsapi.Reading{}); !errors.Is(err, jsapi.ErrHeaders) {
				t.Errorf("read %q %v, %v; want ErrHeaders", got.Data, got.Header, err)
			}
		})
	}
}

// storeRaw stores payload on subject under header as it is, which no client library writes.
func storeRaw(t *testing.T, srv *server.Server, subject, header, payload string) {
	t.Helper()
	conn, err := srv.InProcessConn()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	const inbox = "_INBOX.raw"
	lines := bufio.NewReader(conn)
	if _, err := lines.ReadString('\n'); err != nil { // the server's greeting
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "CONNECT {\"verbose\":false,\"headers\":true,\"no_responders\":true,\"protocol\":1}\r\nSUB %s 1\r\n"+
		"HPUB %s %s %d %d\r\n%s%s\r\n", inbox, subject, inbox, len(header), len(header)+len(payload), header, payload); err != nil {
		t.Fatal(err)
	}
	// The stream's acknowledgement is what says that it is stored.
	for {
		line, err := lines.ReadString('\n')
		if err != nil || strings.HasPrefix(line, "-ERR") {
			t.Fatalf("store a message as it is: %q, %v", line, err)
		}
		if strings.Contains(line, `"seq":`) {
			return
		}
	}
}

// NO WORD IS KEPT OF A LEADER THAT DIDN'T HEAR FROM EVERY MEMBER: the one that is away may lead by the
// next read, which asks and holds the copy that answers to the stream's end as the first did.
//
// Mutation: in [jsapi.Leader.Proven] keep whatever word came.
func TestNoWordIsKeptWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	p := provenBy(t, true, oneAway, theOld, truly)
	word := new(jsapi.Proof)
	for n := 1; n <= 3; n++ {
		got, err := p.read(t, jsapi.Reading{Proof: word})
		isNew(t, fmt.Sprintf("read %d", n), got, err)
		if infos, gets := p.info.Count(), p.get.Count(); infos != n || gets != 0 {
			t.Fatalf("after %d reads the leader was asked %d times for its word and %d times for the message, want %d and 0",
				n, infos, gets, n)
		}
	}
}

// A WORD COUNTS FROM WHEN IT WAS ASKED FOR, not from when it came: whoever gave it may lead no more
// since the moment it looked, and an answer that was as long under way as a word is good for is over
// as it comes.
//
// Mutation: in [jsapi.Leader.Proven] keep the word as asked for when it came.
func TestAWordCountsFromWhenItWasAskedFor(t *testing.T) {
	t.Parallel()
	p := provenBy(t, true, func(_ *nats.Conn, asked *jsapitest.Read) error {
		time.Sleep(jsapi.ProvenFor) //fixedwait:simulated an answer that takes that long to come
		return asked.Pass()
	}, truly, truly)
	word := new(jsapi.Proof)
	for n := 1; n <= 2; n++ {
		got, err := p.read(t, jsapi.Reading{Proof: word})
		isNew(t, fmt.Sprintf("read %d", n), got, err)
		if infos := p.info.Count(); infos != n {
			t.Fatalf("after %d reads the leader was asked %d times for its word, want each to ask", n, infos)
		}
	}
}

// A PASS OVER A COPY THAT ENDS BEFORE THE STREAM DOES IS NO ANSWER, whatever it found on the subject:
// another is made, on a word of its own.
//
// Mutation: in [jsapi.Leader.Proven] make the pass without the end it has to reach.
func TestAPassForOneSubjectReachesTheStreamsEnd(t *testing.T) {
	t.Parallel()
	p := provenBy(t, false, func(_ *nats.Conn, asked *jsapitest.Read) error {
		return asked.Changed(func(info *server.StreamInfo) {
			info.Cluster = awayCluster()
			if asked.N == 1 {
				info.State.LastSeq = 99
			}
		})
	}, theOld, truly)
	got, err := p.read(t, jsapi.Reading{})
	isNew(t, "the pass that reached it", got, err)
	if infos, passes := p.info.Count(), p.passes.Count(); infos != 2 || passes != 2 {
		t.Errorf("asked for the leader's word %d times and made %d passes; want 2 and 2, the first short of the end", infos, passes)
	}
}

// A READ THAT CAN'T YET BE ANSWERED DOESN'T HAMMER THE BROKER: while a leader that was replaced goes on
// answering from before the process's own write, it is asked again after a pause.
//
// Mutation: leave out the pause between two tries.
func TestAReadWaitsBeforeItAsksAnOldLeaderAgain(t *testing.T) {
	t.Parallel()
	p := provenBy(t, true, truly, theOld, truly)
	word := new(jsapi.Proof)
	word.WroteForGood("log.a", 2)
	const pauses = 10
	ctx, cancel := context.WithTimeout(t.Context(), pauses*jsapi.BetweenTries)
	defer cancel()
	if d, err := p.leader.Proven(ctx, "log.a", jsapi.Reading{Proof: word, Term: time.Minute, Quiet: time.Minute}); err == nil {
		t.Errorf("read %q@%d from before the process's own write", d.Data, d.Sequence)
	}
	// TWICE AS MANY AT MOST, for a box where the end of the wait is noticed late.
	if gets := p.get.Count(); gets < 2 || gets > 2*pauses {
		t.Errorf("asked an old leader %d times while %d pauses last, want 2 to %d", gets, pauses, 2*pauses)
	}
}

// ONE BOUND HOLDS ALL THAT A READ ASKS, its last resort too, where nothing can say whose copy it hears:
// a caller without a deadline waits for a leader that takes long for its word and then says nothing no
// longer than for one that says nothing at all.
//
// Mutation: in [jsapi.Leader.Proven] give the last resort a bound of its own.
func TestTheLastResortIsInTheReadsOwnBound(t *testing.T) {
	t.Parallel()
	const bound, late = 6 * time.Second, 5 * time.Second
	p := provenByPasses(t, false, func(_ *nats.Conn, asked *jsapitest.Read) error {
		time.Sleep(late) //fixedwait:simulated a leader that takes almost the whole bound for its word
		return oneAway(nil, asked)
	}, func(*nats.Conn, *jsapitest.Read) error { return nil }, truly,
		func(nc *nats.Conn, asked *jsapitest.Read) error { return asked.Say([]byte(`{"config":{}}`)) })
	js, err := jetstream.New(p.js.Conn(), jetstream.WithDefaultTimeout(bound))
	if err != nil {
		t.Fatal(err)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	// HALFWAY between the two bounds, both of which run from the same moment here.
	between, cancel := context.WithTimeout(t.Context(), late+bound-late/2)
	defer cancel()
	unproven := 0
	if d, err := leader.Proven(t.Context(), "log.a", jsapi.Reading{Proof: new(jsapi.Proof), Term: time.Minute, Quiet: time.Minute,
		Unproven: func(error) { unproven++ }}); err == nil {
		t.Errorf("read %q@%d though nobody answered for the message", d.Data, d.Sequence)
	}
	if unproven != 1 || p.get.Count() == 0 {
		t.Fatalf("the last resort was taken %d times and asked %d times, so the case says nothing", unproven, p.get.Count())
	}
	if between.Err() != nil {
		t.Errorf("the read was not over after its bound, %v, and half of what its first question took on top", bound)
	}
}
