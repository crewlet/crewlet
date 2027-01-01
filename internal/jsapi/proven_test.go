package jsapi_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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

// theOld is the message a leader that was replaced since still takes for the newest.
func theOld(nc *nats.Conn, asked *jsapitest.Read) error {
	return reply(nc, asked, server.JSApiMsgGetResponse{Message: &server.StoredMsg{Subject: "log.a", Sequence: 1, Data: []byte("held")}})
}

// none is what one says that finds no message.
func none(nc *nats.Conn, asked *jsapitest.Read) error {
	return reply(nc, asked, server.JSApiMsgGetResponse{ApiResponse: server.ApiResponse{Error: server.NewJSNoMessageFoundError()}})
}

func silent(*nats.Conn, *jsapitest.Read) error { return nil }

// noPass is a server that makes a pass's consumer an ordinary one.
func noPass(_ *nats.Conn, asked *jsapitest.Read) error { return asked.Say([]byte(`{"config":{}}`)) }

// ends is a member's answer to a direct read that found nothing newer, over a copy that ends at upTo.
func ends(upTo string) answer {
	return status(nats.Header{"Status": {"204"}, "Description": {"EOB"}, server.JSUpToSequence: {upTo}})
}

// absent is that of a member whose copy holds nothing on the subject, and nobody of an account in which
// none answers.
var (
	absent = status(nats.Header{"Status": {"404"}, "Description": {"No Results"}})
	nobody = status(nats.Header{"Status": {"503"}})
)

func status(header nats.Header) answer {
	return func(nc *nats.Conn, asked *jsapitest.Read) error {
		msg := nats.NewMsg(asked.Reply())
		msg.Header = header
		return nc.PublishMsg(msg)
	}
}

// inTurn has the first questions answered as first says, one each, and the others by then.
func inTurn(then answer, first ...answer) answer {
	return func(nc *nats.Conn, asked *jsapitest.Read) error {
		if asked.N <= len(first) {
			return first[asked.N-1](nc, asked)
		}
		return then(nc, asked)
	}
}

// states is the leader's word with change made to it.
func states(change func(*server.StreamInfo)) answer {
	return func(_ *nats.Conn, asked *jsapitest.Read) error { return asked.Changed(change) }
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

// provenBy opens them, each question answered as a case says.
func provenBy(t *testing.T, info, get, direct, pass answer) provenReads {
	t.Helper()
	srv, js := leaderServerFor(t)
	if _, err := js.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"},
		AllowDirect: true}); err != nil {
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
	return provenReads{srv: srv, js: js, leader: leader.Patient(time.Minute),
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

// A MESSAGE IS THE NEWEST ONLY WHERE A COPY SHOWS THAT IT REACHES THE STREAM'S END, whoever gave it:
// one that takes itself for the leader answers from an old copy as if nothing had happened, and says
// nothing of that. One at the end itself shows it. For any other a member is asked whether there is a
// newer one, and what it says counts from a copy that reaches the end alone. One that holds nothing on
// the subject says nothing, and is no word for "nothing newer".
//
// Mutations: take the message as it comes; take a copy's word wherever it ends; take an empty one for
// nothing newer; ask one member alone; make no pass where none of them says anything; ask a member
// though the message is at the end.
func TestAMessageIsHeldToTheStreamsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		get, direct  answer
		asks, passes int
	}{
		{"nothing newer", truly, truly, 1, 0},
		{"an old one, and a member has the newer", theOld, truly, 1, 0},
		{"an old one, and two copies end before", theOld, inTurn(truly, ends("2"), ends("1")), 3, 0},
		{"an old one, and a member holds nothing there", theOld, inTurn(truly, absent), 2, 0},
		{"an old one, and every copy ends before", theOld, ends("2"), jsapi.MembersMost, 1},
		{"an old one, and no member holds anything there", theOld, absent, jsapi.MembersMost, 1},
		{"an old one, in an account where no member answers", theOld, nobody, 1, 1},
		{"nothing newer, by the pass", truly, nobody, 1, 1},
		{"none, and a member has it", none, truly, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, truly, tc.get, tc.direct, truly)
			got, err := p.read(t, jsapi.Reading{})
			isNew(t, tc.name, got, err)
			if asks, passes := p.direct.Count(), p.passes.Count(); asks != tc.asks || passes != tc.passes {
				t.Errorf("asked %d members and made %d passes; want %d and %d", asks, passes, tc.asks, tc.passes)
			}
		})
	}
	p := provenBy(t, truly, truly, truly, truly)
	got, err := p.leader.Proven(t.Context(), "log.b", jsapi.Reading{Proof: new(jsapi.Proof), Term: time.Minute, Quiet: time.Minute})
	if err != nil || string(got.Data) != "past them" {
		t.Errorf("the stream's last message = %q, %v", got.Data, err)
	}
	if asks := p.direct.Count() + p.passes.Count(); asks != 0 {
		t.Errorf("the stream's last message was held to %d other copies, want none: it is the end", asks)
	}
}

// A MEMBER THAT SAYS NOTHING HOLDS A READ UP FOR A MOMENT: another is asked beside it, and the leader's
// pass begins with that, for an account where no member answers. Whichever is first is the answer, and
// what is late is taken all the same.
//
// Mutations: wait for the one that says nothing, or for the read's term; begin the pass after the last
// question; begin none; end the read with the first of the two that fails.
func TestASilentMemberHoldsAReadUpForAMoment(t *testing.T) {
	t.Parallel()
	// long is more than a member needs for its answer on a busy machine, and short has all of them given up
	// before the pass has answered.
	const long, short = 500 * time.Millisecond, time.Millisecond
	for name, tc := range map[string]struct {
		direct, pass answer
		patience     time.Duration
	}{
		"one member":                {inTurn(truly, silent), silent, long},
		"all of them":               {silent, truly, long},
		"all of them, given up":     {silent, truly, short},
		"one, and there is no pass": {inTurn(truly, silent), noPass, long},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var members atomic.Int64
			p := provenBy(t, truly, theOld, func(nc *nats.Conn, asked *jsapitest.Read) error {
				members.Add(1)
				return tc.direct(nc, asked)
			}, func(nc *nats.Conn, asked *jsapitest.Read) error {
				if n := members.Load(); tc.patience == long && n >= jsapi.MembersMost {
					t.Errorf("the pass began once all %d members had been asked, want it beside the second", n)
				}
				return tc.pass(nc, asked)
			})
			p.leader = p.leader.Patient(tc.patience)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			// A TERM AND A SILENCE LONGER THAN THE CASE, so that a read that waits for either fails.
			got, err := p.leader.Proven(ctx, "log.a", jsapi.Reading{Proof: new(jsapi.Proof), Term: time.Minute, Quiet: time.Minute})
			isNew(t, name, got, err)
		})
	}
}

// A MEMBER'S ANSWER IS TWO MESSAGES, what is newer and the end of its copy, and the end alone says that
// there is nothing newer. So an end that comes once another member was asked is still the first one's, and
// what that one brought is the answer. And what one that is behind brings meanwhile isn't another's.
//
// Mutation: listen to every member on one subject; or no more to one once the next is asked.
func TestAnAnswerInTwoPartsStaysOneMembers(t *testing.T) {
	t.Parallel()
	brings := func(nc *nats.Conn, asked *jsapitest.Read, sequence, value string) error {
		msg := nats.NewMsg(asked.Reply())
		msg.Data = []byte(value)
		msg.Header = nats.Header{server.JSStream: {"LOG"}, server.JSSubject: {"log.a"}, server.JSSequence: {sequence},
			server.JSTimeStamp: {time.Unix(1, 0).UTC().Format(time.RFC3339Nano)}, server.JSNumPending: {"0"}}
		return nc.PublishMsg(msg)
	}
	for name, tc := range map[string]struct {
		get answer
		// first is done as the first member is asked, and then as the second is.
		first func(nc *nats.Conn, first *jsapitest.Read) error
		then  func(nc *nats.Conn, first, second *jsapitest.Read) error
	}{
		"its own end, late": {theOld,
			func(nc *nats.Conn, first *jsapitest.Read) error { return brings(nc, first, "2", "new") },
			func(nc *nats.Conn, first, _ *jsapitest.Read) error { return ends("3")(nc, first) }},
		"a short one's, and then its own": {theOld,
			func(nc *nats.Conn, first *jsapitest.Read) error { return brings(nc, first, "2", "new") },
			func(nc *nats.Conn, first, second *jsapitest.Read) error {
				return errors.Join(ends("1")(nc, second), ends("3")(nc, first))
			}},
		"an older one's between them": {none, nil,
			func(nc *nats.Conn, first, second *jsapitest.Read) error {
				return errors.Join(brings(nc, second, "2", "new"), brings(nc, first, "1", "held"), ends("3")(nc, second))
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			to := make(chan *jsapitest.Read, 1)
			p := provenBy(t, truly, tc.get, inTurn(silent, func(nc *nats.Conn, asked *jsapitest.Read) error {
				to <- asked
				if tc.first == nil {
					return nil
				}
				return tc.first(nc, asked)
			}, func(nc *nats.Conn, asked *jsapitest.Read) error { return tc.then(nc, <-to, asked) }), silent)
			p.leader = p.leader.Patient(500 * time.Millisecond)
			got, err := p.read(t, jsapi.Reading{})
			isNew(t, name, got, err)
		})
	}
}

// ACROSS A LINK THE LATE ANSWER MAY BE A LARGE MESSAGE on its way, so nobody else is asked for it too, only
// the leader's pass begins. Once it came and says nothing, another member is asked.
//
// Mutations: ask another beside it, as in process; or ask nobody after it.
func TestALargeAnswerOnALinkIsNotAskedForTwice(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		late  answer
		asked int
	}{"the end of its copy": {ends("3"), 1}, "a copy that ends too soon": {ends("1"), 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := make(chan *jsapitest.Read, 1)
			keeps := func(_ *nats.Conn, asked *jsapitest.Read) error { first <- asked; return nil }
			// The first member's answer is there once the pass was begun, which itself says nothing. The two are heard
			// on subscriptions of their own, so the pass may be the first that is.
			begun := func(nc *nats.Conn, _ *jsapitest.Read) error {
				select {
				case asked := <-first:
					return tc.late(nc, asked)
				case <-t.Context().Done():
					return nil
				}
			}
			p := provenBy(t, truly, truly, inTurn(ends("3"), keeps), begun)
			p.leader = p.leader.Carrying(1<<20, time.Hour).Patient(time.Millisecond)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			got, err := p.leader.Proven(ctx, "log.a", jsapi.Reading{Proof: new(jsapi.Proof), Term: time.Minute, Quiet: time.Minute})
			isNew(t, name, got, err)
			if n := p.direct.Count(); n != tc.asked {
				t.Errorf("%d members were asked, want %d", n, tc.asked)
			}
		})
	}
}

// ONE WORD OF THE STREAM'S END SERVES THE READS THAT FOLLOW IT, so that they ask for it once; a reader
// that wants its own gets it, and so does the next one once a caller was told otherwise.
//
// Mutations: keep no word; go by one that a caller ended; or by one though the reader asks anew.
func TestTheStreamsEndServesTheReadsAfterIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, truly, truly, truly)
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
}

// AN END THAT WAS KEPT SAYS NOTHING OF WHAT IS GONE SINCE: an old leader goes on giving a message that
// went by its age, and a member that holds nothing there may only be behind. So nothing found has the
// leader asked what it names, and that decides.
//
// Mutations: take the old message, or nothing found, on an end that was kept; ask the next member; or
// pause before the leader is asked.
func TestNothingFoundByAKeptEndAsksWhatTheLeaderNames(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, theOld, truly, truly)
	word := new(jsapi.Proof)
	stream, err := p.js.Stream(t.Context(), "LOG")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := p.read(t, jsapi.Reading{Proof: word}); err != nil || got.Sequence != 2 {
		t.Fatalf("read %q@%d, %v; want what there is", got.Data, got.Sequence, err)
	}
	if err := stream.Purge(t.Context(), jetstream.WithPurgeSubject("log.a")); err != nil {
		t.Fatal(err)
	}
	if got, err := p.read(t, jsapi.Reading{Proof: word}); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a message that is gone, and an old leader still gives = %q@%d, %v; want ErrNoMessage", got.Data, got.Sequence, err)
	}

	// NAMED, IT IS THERE: the member was behind, and it was not asked again before the leader was.
	p = provenBy(t, truly, theOld, inTurn(truly, absent), truly)
	word = new(jsapi.Proof)
	word.Wrote(3, time.Now())
	got, err := p.read(t, jsapi.Reading{Proof: word})
	isNew(t, "past a member that is behind", got, err)
	if infos, asks := p.info.Count(), p.direct.Count(); infos != 1 || asks != 2 {
		t.Errorf("asked the leader %d times and %d members, want 1 and 2", infos, asks)
	}

	// AND THE LEADER IS ASKED AT ONCE: nobody was replaced, so there is no word of it to wait for. HALF A
	// PAUSE is all a read has here, and one in a hundred is enough, on a box as slow as that.
	p = provenBy(t, truly, none, truly, truly)
	quick := false
	for i := 0; i < 100 && !quick; i++ {
		word := new(jsapi.Proof)
		word.Wrote(3, time.Now())
		ctx, cancel := context.WithTimeout(t.Context(), jsapi.BetweenTries/2)
		_, err := p.leader.Proven(ctx, "log.a", jsapi.Reading{Proof: word, Term: time.Minute, Quiet: time.Minute})
		quick = err == nil
		cancel()
	}
	if !quick {
		t.Error("nothing found by an end that was kept had every read wait before it asked the leader")
	}
}

// THE PROCESS'S OWN WRITE IS THE STREAM'S END AS WELL, so a read after it asks nobody for one and takes
// nothing from before it; and a leader that states an end before it, or nothing on the subject, was
// replaced and is asked again, by a reader that asks anew among them.
//
// Mutations: ask for the end all the same; hold no word, or that of a reader that asks anew, to the
// write; take what such a word doesn't name for absent.
func TestAReadAfterAWriteTakesNothingFromBeforeIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, theOld, truly, truly)
	// ONE IN A HUNDRED IS ENOUGH: on a box as slow as that a write may be old before it is read back.
	served := false
	for i := 0; i < 100 && !served; i++ {
		infos, word := p.info.Count(), new(jsapi.Proof)
		word.Wrote(2, time.Now())
		got, err := p.read(t, jsapi.Reading{Proof: word})
		isNew(t, "past the write", got, err)
		served = p.info.Count() == infos
	}
	if !served {
		t.Error("every read-back asked for the leader's word")
	}
	for what, held := range map[string]map[string]uint64{
		"an index from before it":           {"log.a": 1},
		"an index that names nothing there": nil,
	} {
		p := provenBy(t, inTurn(truly, states(func(info *server.StreamInfo) {
			info.State.LastSeq, info.State.Subjects = 1, held
		})), theOld, truly, truly)
		word := new(jsapi.Proof)
		word.Wrote(2, time.Now())
		got, err := p.read(t, jsapi.Reading{Proof: word, Anew: true})
		isNew(t, what, got, err)
		if infos := p.info.Count(); infos != 2 {
			t.Errorf("%s: the leader was asked %d times, want 2", what, infos)
		}
	}
}

// AN ELECTION IS NOT WAITED OUT TWICE: a read whose leader answers late, and which then meets a member that
// says nothing, asks the others as soon as ever, and has its answer inside its five seconds.
//
// Mutation: take the time until the leader answered for a trip, however long it was.
func TestAReadAfterAnElectionWaitsForNoSilentMemberAsLong(t *testing.T) {
	t.Parallel()
	const late = 2600 * time.Millisecond
	elected := time.NewTimer(late) //fixedwait:simulated an election that takes that long
	p := provenBy(t, inTurn(truly, func(_ *nats.Conn, asked *jsapitest.Read) error {
		<-elected.C
		return asked.Pass()
	}), truly, inTurn(truly, silent), truly)
	leader, err := jsapi.NewLeader(p.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	got, err := leader.Proven(t.Context(), "log.a", jsapi.Reading{Proof: new(jsapi.Proof), Term: time.Minute, Quiet: time.Minute})
	isNew(t, "after an election", got, err)
}

// AN INDEX SAYS WHOSE WORD IT IS, by which two that state less are told to be one leader's.
func TestAnIndexNamesTheLeaderThatGaveIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, states(func(info *server.StreamInfo) { info.Cluster = &server.ClusterInfo{Leader: "n1"} }), truly, truly, truly)
	index, err := p.leader.Index(t.Context(), "log.a", func(map[string]uint64) error { return nil })
	if err != nil || index.By != "n1" {
		t.Errorf("the index is %q's (%v), want n1's", index.By, err)
	}
}

// WHAT IS KNOWN OF A STREAM IS HELD AGAINST NO OTHER OF ITS NAME: one made anew counts from one again, so
// a read of it goes on at once, by an end that was kept as well. The word of the stream before it is not
// taken for the new one's.
//
// Mutations: hold the new stream to the old one's end; or take the old one's word.
func TestAStreamMadeAnewIsReadAtOnce(t *testing.T) {
	t.Parallel()
	before := states(func(info *server.StreamInfo) {
		info.Created, info.State.LastSeq = info.Created.Add(-time.Hour), 1000
	})
	p := provenBy(t, inTurn(truly, before), truly, inTurn(truly, ends("1000")), truly)
	word := new(jsapi.Proof)
	got, err := p.read(t, jsapi.Reading{Proof: word})
	isNew(t, "the stream before", got, err)
	got, err = p.read(t, jsapi.Reading{Proof: word})
	isNew(t, "the new stream", got, err)
	if infos := p.info.Count(); infos != 2 {
		t.Errorf("the leader was asked %d times, want 2: the new stream's end is less, and its own", infos)
	}

	p = provenBy(t, inTurn(truly, truly, before), truly, truly, truly)
	for _, what := range []string{"the new stream", "after a word of the one before it"} {
		got, err = p.read(t, jsapi.Reading{Proof: word, Anew: true})
		isNew(t, what, got, err)
	}
	if infos := p.info.Count(); infos != 3 {
		t.Errorf("the leader was asked %d times, want 3, the second a leader's of the stream before", infos)
	}
}

// NAMED AND NOWHERE TO BE FOUND, twice, IS [jsapi.ErrUnread]: a server says so of a file it can't read.
// What the leader doesn't name isn't there.
//
// Mutation: answer ErrNoMessage for one that is named.
func TestNothingFoundIsHeldToWhatTheLeaderNames(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, none, absent, noPass)
	if got, err := p.read(t, jsapi.Reading{}); !errors.Is(err, jsapi.ErrUnread) || errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a message the leader names and nobody finds = %q, %v; want ErrUnread", got.Data, err)
	}
	if n := p.info.Count(); n != 2 {
		t.Errorf("the leader was asked %d times whether it names it, want 2", n)
	}
	if got, err := p.leader.Proven(t.Context(), "log.never", jsapi.Reading{Proof: new(jsapi.Proof)}); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a subject nobody wrote = %q, %v; want ErrNoMessage", got.Data, err)
	}
}

// HEADERS THAT DO NOT DECODE ARE SAID, whichever copy the message is read from: without them nothing
// tells a value from the marker of a removal.
//
// Mutation: in the pass for one subject take such a message as it comes.
func TestAMessageWhoseHeadersDoNotDecodeIsSaidToBeOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ get, direct answer }{
		"of the leader":  {truly, truly},
		"of any member":  {theOld, truly},
		"through a pass": {theOld, nobody},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, truly, tc.get, tc.direct, truly)
			storeRaw(t, p.srv, "log.a", "NATS/1.0\r\nthis line names no header\r\n\r\n", "a value")
			if got, err := p.read(t, jsapi.Reading{}); !errors.Is(err, jsapi.ErrHeaders) {
				t.Errorf("read %q %v, %v; want ErrHeaders", got.Data, got.Header, err)
			}
		})
	}
}

// AN OLD ONE WHOSE HEADERS DO NOT DECODE IS NO ANSWER where a newer message is there: a leader that was
// replaced holds what it held, and what was stored since may be what mended it.
//
// Mutation: end the read with the first one.
func TestAnOldMessageWhoseHeadersDoNotDecodeEndsNoRead(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, func(nc *nats.Conn, asked *jsapitest.Read) error {
		return reply(nc, asked, server.JSApiMsgGetResponse{Message: &server.StoredMsg{Subject: "log.a", Sequence: 1,
			Header: []byte("NATS/1.0\r\nthis line names no header\r\n\r\n"), Data: []byte("held")}})
	}, truly, truly)
	if got, err := p.read(t, jsapi.Reading{}); err != nil || string(got.Data) != "new" {
		t.Errorf("read %q, %v; want the newer one", got.Data, err)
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

// A WORD COUNTS FROM WHEN IT WAS ASKED FOR, not from when it came: whoever gave it may lead no more
// since the moment it looked, and an answer that was as long under way as a word is good for is over
// as it comes.
//
// Mutation: in [jsapi.Leader.Proven] keep the word as asked for when it came.
func TestAWordCountsFromWhenItWasAskedFor(t *testing.T) {
	t.Parallel()
	p := provenBy(t, func(_ *nats.Conn, asked *jsapitest.Read) error {
		time.Sleep(jsapi.ProvenFor) //fixedwait:simulated an answer that takes that long to come
		return asked.Pass()
	}, truly, truly, truly)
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
// Mutation: in the pass for one subject leave out the end it has to reach.
func TestAPassForOneSubjectReachesTheStreamsEnd(t *testing.T) {
	t.Parallel()
	p := provenBy(t, inTurn(truly, states(func(info *server.StreamInfo) {
		info.Created, info.State.LastSeq = info.Created.Add(-time.Hour), 99
	})), theOld, nobody, truly)
	word := new(jsapi.Proof)
	got, err := p.read(t, jsapi.Reading{Proof: word, Anew: true})
	isNew(t, "the pass that reached it", got, err)
	if infos, passes := p.info.Count(), p.passes.Count(); infos != 2 || passes != 2 {
		t.Errorf("asked for the leader's word %d times and made %d passes; want 2 and 2, the first short of the end", infos, passes)
	}
}

// A READ THAT CAN'T YET BE ANSWERED DOESN'T HAMMER THE BROKER: while a leader that was replaced goes on
// answering from before what is known, it is asked again after a pause.
//
// Mutation: leave out the pause between two tries.
func TestAReadWaitsBeforeItAsksAnOldLeaderAgain(t *testing.T) {
	t.Parallel()
	p := provenBy(t, states(func(info *server.StreamInfo) { info.State.LastSeq = 1 }), theOld, truly, truly)
	word := new(jsapi.Proof)
	word.Wrote(2, time.Now())
	const pauses = 10
	ctx, cancel := context.WithTimeout(t.Context(), pauses*jsapi.BetweenTries)
	defer cancel()
	if d, err := p.leader.Proven(ctx, "log.a", jsapi.Reading{Proof: word, Anew: true, Term: time.Minute, Quiet: time.Minute}); err == nil {
		t.Errorf("read %q@%d by the word of a leader that was replaced", d.Data, d.Sequence)
	}
	// TWICE AS MANY AT MOST, for a box where the end of the wait is noticed late.
	if infos := p.info.Count(); infos < 2 || infos > 2*pauses {
		t.Errorf("asked an old leader %d times while %d pauses last, want 2 to %d", infos, pauses, 2*pauses)
	}
}

// WHERE NOTHING SAYS WHOSE COPY IT IS, on a broker of somebody else's that answers no direct read and
// makes no such pass, whoever takes itself for the leader is taken at its word, and the caller is told
// why. One that has no use for such an answer gets none.
//
// Mutations: take it unsaid; or refuse it always.
func TestTheLastResortIsSaid(t *testing.T) {
	t.Parallel()
	p := provenBy(t, truly, truly, nobody, noPass)
	var why error
	got, err := p.read(t, jsapi.Reading{Unproven: func(err error) { why = err }})
	isNew(t, "the last resort", got, err)
	if !errors.Is(why, jsapi.ErrOtherCopy) {
		t.Errorf("the caller was told %v, want that no copy is known to be the leader's", why)
	}
	if got, err := p.read(t, jsapi.Reading{}); !errors.Is(err, jsapi.ErrOtherCopy) {
		t.Errorf("without a use for it = %q, %v; want ErrOtherCopy", got.Data, err)
	}
}
