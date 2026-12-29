package jsapi_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// noneHeld is an answer that the stream holds no such message.
func noneHeld(nc *nats.Conn, asked *jsapitest.Read) error {
	return reply(nc, asked, server.JSApiMsgGetResponse{ApiResponse: server.ApiResponse{Error: server.NewJSNoMessageFoundError()}})
}

// firstly is by for the first asks questions and the truth after them.
func firstly(asks int, by answer) answer {
	return func(nc *nats.Conn, asked *jsapitest.Read) error {
		if asked.N <= asks {
			return by(nc, asked)
		}
		return asked.Pass()
	}
}

// NOTHING AT A SEQUENCE IS THE WORD OF A LEADER THAT LEADS, and a message there is anybody's: the
// copy of one that was replaced holds what it held, and lacks what was stored since. So only the
// nothing costs a question, and one within half a second.
//
// Mutations: take the nothing as it comes; ask before a message is taken too; keep no word.
func TestNothingAtASequenceIsTheWordOfALeaderThatLeads(t *testing.T) {
	t.Parallel()
	t.Run("a leader that was replaced", func(t *testing.T) {
		t.Parallel()
		srv, js := leaderServerFor(t)
		leader, err := jsapi.NewLeader(js, "LOG")
		if err != nil {
			t.Fatal(err)
		}
		old := jsapitest.CopyOf(t, srv, "LOG")
		published(t, js, "log.a", []byte("since"))
		old.Leads(t)
		if msg, err := leader.Next(t.Context(), "log.>", 2); err != nil || string(msg.Data) != "since" {
			t.Errorf("the message at 2 = %q, %v; want the one stored since", msg.Data, err)
		}
	})
	t.Run("one that holds it", func(t *testing.T) {
		t.Parallel()
		p := provenBy(t, false, truly, truly, truly)
		for range 2 {
			if msg, err := p.leader.At(t.Context(), "log.a", 2); err != nil || string(msg.Data) != "new" {
				t.Fatalf("the message at 2 = %q, %v; want \"new\"", msg.Data, err)
			}
		}
		if n := p.info.Count(); n != 0 {
			t.Errorf("a message that was found cost %d questions, want none", n)
		}
	})
	t.Run("nothing there", func(t *testing.T) {
		t.Parallel()
		p := provenBy(t, false, truly, truly, truly)
		asks := func() int {
			t.Helper()
			before := p.info.Count()
			if msg, err := p.leader.At(t.Context(), "log.a", 9); !errors.Is(err, jsapi.ErrNoMessage) {
				t.Fatalf("a message past the end = %q, %v; want ErrNoMessage", msg.Data, err)
			}
			return p.info.Count() - before
		}
		if asks() == 0 {
			t.Error("nothing was found, and nobody asked whether the leader still leads")
		}
		served := false
		for range 100 { // for a slow box, as in TestALeadersWordServesTheReadsAfterIt
			if served = asks() == 0; served {
				break
			}
		}
		if !served {
			t.Error("the leader was asked anew for each nothing, though its word is good for half a second")
		}
	})
	t.Run("a member away", func(t *testing.T) {
		t.Parallel()
		p := provenBy(t, false, oneAway, firstly(3, func(nc *nats.Conn, asked *jsapitest.Read) error {
			var req server.JSApiMsgGetRequest
			if err := json.Unmarshal(asked.Request(), &req); err != nil {
				return err
			}
			if req.LastFor != "" {
				return theOld(nc, asked)
			}
			return noneHeld(nc, asked)
		}), truly) // asked for the message, for what follows it and for the newest one
		if msg, err := p.leader.At(t.Context(), "log.a", 2); err != nil || string(msg.Data) != "new" {
			t.Errorf("the message at 2 = %q, %v; want \"new\"", msg.Data, err)
		}
		if n := p.passes.Count(); n != 1 {
			t.Errorf("it took %d passes, want 1", n)
		}
	})
	t.Run("a member away, and nothing there", func(t *testing.T) {
		t.Parallel()
		p := provenBy(t, false, oneAway, truly, truly)
		if msg, err := p.leader.At(t.Context(), "log.a", 9); !errors.Is(err, jsapi.ErrNoMessage) {
			t.Errorf("a message past the end = %q, %v; want ErrNoMessage", msg.Data, err)
		}
		if n := p.passes.Count(); n != 0 {
			t.Errorf("it took %d passes, want none past the end the leader states", n)
		}
	})
}

// A STREAM'S INFO IS THE WORD OF A LEADER THAT HEARS A MAJORITY: one that was cut off goes on
// answering for up to twenty seconds, with the ends of its own copy. A start takes that where
// nobody else answers, as it takes any member's.
//
// Mutations: take the info of whoever names itself; have a start wait for a leader too.
func TestAnInfoIsTheWordOfALeaderThatHearsAMajority(t *testing.T) {
	t.Parallel()
	alone := func(_ *nats.Conn, asked *jsapitest.Read) error {
		return asked.Changed(func(info *server.StreamInfo) {
			info.State.LastSeq = 1
			info.Cluster = &server.ClusterInfo{Name: "three", Leader: "a", Replicas: []*server.PeerInfo{
				{Name: "b", Active: time.Minute}, {Name: "c", Active: time.Minute}}}
		})
	}
	unled := func(_ *nats.Conn, asked *jsapitest.Read) error {
		return asked.Changed(func(info *server.StreamInfo) {
			info.State.LastSeq = 1
			info.Cluster = &server.ClusterInfo{Name: "three"}
		})
	}
	for name, by := range map[string]answer{"one cut off": alone, "one without a leader": unled} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, false, firstly(1, by), truly, truly)
			if info, err := p.leader.Info(t.Context()); err != nil || info.State.LastSeq != 3 {
				t.Errorf("the info = %+v, %v; want the current leader's, ending at 3", info, err)
			}
			p = provenBy(t, false, by, truly, truly)
			if info, led, err := p.leader.AnyInfo(t.Context(), jsprovision.Clustered(true).Timing()); err != nil || led || info.State.LastSeq != 1 {
				t.Errorf("what a start hears = %+v, a leader's: %v, %v; want the copy's, ending at 1", info, led, err)
			}
		})
	}
	p := provenBy(t, false, truly, truly, truly)
	if info, led, err := p.leader.AnyInfo(t.Context(), jsprovision.Clustered(true).Timing()); err != nil || !led || info.State.LastSeq != 3 {
		t.Errorf("what a start hears from a leader = %+v, a leader's: %v, %v; want its info, ending at 3", info, led, err)
	}
}

// THE LEADER'S WORD COMES WITH EVERY INFO, so a reader that has just asked where a stream ends
// asks nothing more for its newest message, and no longer goes by it once a write was refused.
//
// Mutation: keep it of an index alone.
func TestAnInfoServesTheReadsAfterIt(t *testing.T) {
	t.Parallel()
	p := provenBy(t, false, truly, truly, truly)
	word := new(jsapi.Proof)
	leader := p.leader.Sharing(word)
	asks := func() int {
		t.Helper()
		before := p.info.Count()
		got, err := leader.Proven(t.Context(), "log.a", jsapi.Reading{HeadersOnly: true, Term: time.Minute, Quiet: time.Minute})
		if err != nil || got.Sequence != 2 {
			t.Fatalf("log.a's newest = %d, %v; want 2", got.Sequence, err)
		}
		return p.info.Count() - before
	}
	served := false
	for range 100 { // for a slow box, as in TestALeadersWordServesTheReadsAfterIt
		word.End() // the one that came with the read before
		if _, err := leader.Info(t.Context()); err != nil {
			t.Fatal(err)
		}
		if served = asks() == 0; served {
			break
		}
	}
	if !served {
		t.Error("no read went by the word that came with an info")
	}
	word.End()
	if n := asks(); n != 1 {
		t.Errorf("asked for the leader's word %d times once a write was refused, want once", n)
	}
}
