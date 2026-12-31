package jsapi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// NOTHING FROM A SEQUENCE ON IS HELD TO THE STREAM'S END, and a message there is anybody's: the copy
// of a leader that was replaced holds what it held, and lacks what was stored since. So only the
// nothing costs more, and a pass only where the stream goes on past there.
//
// Mutations: take the nothing as it comes; ask before a message is taken too; look for it past the
// end; hold the pass to no end; make one over a stream that its readers
// empty, whose leader's copy it can leave short.
func TestNothingFromASequenceOnIsHeldToTheStreamsEnd(t *testing.T) {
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
	past := states(func(info *server.StreamInfo) { info.State.LastSeq = 1000 })
	keptBy := func(kept server.RetentionPolicy) answer {
		return states(func(info *server.StreamInfo) { info.Config.Retention = kept })
	}
	for name, tc := range map[string]struct {
		info, get, pass answer
		seq             uint64
		want            string // none for nothing there
		infos, passes   int
	}{
		"one that holds it": {info: truly, get: truly, pass: truly, seq: 2, want: "new"},
		// Asked for what is there, for the newest, and by its place once a pass found it.
		"one that lacks it":         {info: truly, get: inTurn(truly, none, theOld), pass: truly, seq: 2, want: "new", infos: 1, passes: 1},
		"a pass over a short copy":  {info: inTurn(truly, past), get: truly, pass: truly, seq: 3, infos: 2, passes: 2},
		"nothing of it there":       {info: truly, get: truly, pass: truly, seq: 3, infos: 1, passes: 1},
		"past the end":              {info: truly, get: truly, pass: truly, seq: 9, infos: 1},
		"a broker that makes none":  {info: truly, get: truly, pass: noPass, seq: 3, infos: 1, passes: 1},
		"a stream kept by interest": {info: keptBy(server.InterestPolicy), get: truly, pass: truly, seq: 3, infos: 1},
		"a work queue":              {info: keptBy(server.WorkQueuePolicy), get: truly, pass: truly, seq: 3, infos: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, tc.info, tc.get, truly, tc.pass)
			msg, err := p.leader.Next(t.Context(), "log.a", tc.seq)
			if tc.want == "" && !errors.Is(err, jsapi.ErrNoMessage) || tc.want != "" && (err != nil || string(msg.Data) != tc.want) {
				t.Errorf("the next on log.a from %d = %q, %v; want %q", tc.seq, msg.Data, err, tc.want)
			}
			if infos, passes := p.info.Count(), p.passes.Count(); infos != tc.infos || passes != tc.passes {
				t.Errorf("it took %d infos and %d passes, want %d and %d", infos, passes, tc.infos, tc.passes)
			}
		})
	}
}

// THE NEWEST BY ITS PLACE IS READ OFF A COPY THAT REACHES THE STREAM'S END, whatever is said to a read
// of one message, and where the leader names nothing no pass is made for it.
//
// Mutations: hold the pass to no end; take a copy that is short for what there is; make the pass for a
// subject nobody wrote.
func TestTheNewestByItsPlaceIsReadOffACopyThatReachesTheEnd(t *testing.T) {
	t.Parallel()
	how := jsapi.Pass{HeadersOnly: true, Term: time.Minute, Quiet: time.Minute}
	past := states(func(info *server.StreamInfo) { info.State.LastSeq = 1000 })
	for name, tc := range map[string]struct {
		info  answer
		infos int
	}{"at once": {truly, 1}, "after a copy that was short": {inTurn(truly, past), 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := provenBy(t, tc.info, theOld, truly, truly)
			got, err := p.leader.NewestOn(t.Context(), "log.a", how)
			if err != nil || got.Sequence != 2 || len(got.Data) > 0 {
				t.Errorf("log.a's newest = %d with %q, %v; want 2, and none of its data", got.Sequence, got.Data, err)
			}
			if n := p.get.Count(); n != 0 {
				t.Errorf("%d messages were read whole, want none", n)
			}
			if n := p.info.Count(); n != tc.infos {
				t.Errorf("the leader was asked %d times where the stream ends, want %d", n, tc.infos)
			}
		})
	}
	p := provenBy(t, truly, truly, truly, truly)
	if got, err := p.leader.NewestOn(t.Context(), "log.never", how); !errors.Is(err, jsapi.ErrNoMessage) {
		t.Errorf("a subject nobody wrote = %d, %v; want ErrNoMessage", got.Sequence, err)
	}
	if n := p.passes.Count(); n > 1 { // the one that says what the stream's newest message is
		t.Errorf("a subject nobody wrote took %d passes, want none of its own", n)
	}
	p = provenBy(t, truly, truly, truly, noPass)
	if got, err := p.leader.NewestOn(t.Context(), "log.a", how); !errors.Is(err, jsapi.ErrOtherCopy) {
		t.Errorf("on a broker that makes no pass = %d, %v; want ErrOtherCopy", got.Sequence, err)
	}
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
			p := provenBy(t, inTurn(truly, by), truly, truly, truly)
			if info, err := p.leader.Info(t.Context()); err != nil || info.State.LastSeq != 3 {
				t.Errorf("the info = %+v, %v; want the current leader's, ending at 3", info, err)
			}
			p = provenBy(t, by, truly, truly, truly)
			if info, led, err := p.leader.AnyInfo(t.Context(), jsprovision.Clustered(true).Timing()); err != nil || led || info.State.LastSeq != 1 {
				t.Errorf("what a start hears = %+v, a leader's: %v, %v; want the copy's, ending at 1", info, led, err)
			}
		})
	}
	p := provenBy(t, truly, truly, truly, truly)
	if info, led, err := p.leader.AnyInfo(t.Context(), jsprovision.Clustered(true).Timing()); err != nil || !led || info.State.LastSeq != 3 {
		t.Errorf("what a start hears from a leader = %+v, a leader's: %v, %v; want its info, ending at 3", info, led, err)
	}
}
