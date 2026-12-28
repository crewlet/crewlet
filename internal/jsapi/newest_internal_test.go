package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	_ "unsafe" // The server's clock is linked to by name.

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A PASS THAT DID NOT COME TO ITS END SAYS SO, whatever was handed over by then: a delivery
// that never came, a leader that went quiet, a consumer that ended. And one that has nothing
// further to deliver ends there, though it counted three as it began.
//
// The messages are a leader's own, which no client can send: a server refuses a message
// whose reply is an acknowledgement's.
//
// Mutation: in deliveries take any delivery for the next, or in beat any count for the
// pass's own.
func TestAPassThatDidNotComeToItsEndIsLost(t *testing.T) {
	t.Parallel()
	const all = 3
	delivery := func(nth int) *nats.Msg {
		return &nats.Msg{Subject: fmt.Sprintf("log.%d", nth), Sub: &nats.Subscription{}, Data: []byte("held"),
			Reply: fmt.Sprintf("$JS.ACK.LOG.pass.1.%d.%d.1700000000000000000.%d", nth*10, nth, all-nth)}
	}
	status := func(code string, header ...string) *nats.Msg {
		h := nats.Header{"Status": {code}}
		for i := 0; i < len(header); i += 2 {
			h[header[i]] = []string{header[i+1]}
		}
		return &nats.Msg{Header: h}
	}
	beatAt := func(last, end string) *nats.Msg {
		return status("100", server.JSLastConsumerSeq, last, server.JSLastStreamSeq, end)
	}
	stalled := status("100", server.JSLastConsumerSeq, "1", server.JSConsumerStalled, "$JS.FC.LOG.pass.stalled")
	flow := status("100")
	flow.Reply = "$JS.FC.LOG.pass.flow"
	for _, tc := range []struct {
		name    string
		upTo    uint64
		sent    []*nats.Msg
		read    int
		resumed []string
		lost    string // what the failure says, or empty for a pass that ended
	}{
		{"every message", 0, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, ""},
		{"held back and let go", 0, []*nats.Msg{delivery(1), flow, stalled, delivery(2), delivery(3)}, 3,
			[]string{flow.Reply, "$JS.FC.LOG.pass.stalled"}, ""},
		{"nothing further to deliver", 0, []*nats.Msg{delivery(1), beatAt("1", "30")}, 1, nil, ""},
		{"nothing at all to deliver", 0, []*nats.Msg{beatAt("0", "30")}, 0, nil, ""},
		{"a copy that reaches far enough", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3), beatAt("3", "40")}, 3, nil, ""},
		{"and says so by a delivery", 30, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, ""},
		{"a copy that ends too soon", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3), beatAt("3", "39")}, 3, nil,
			"its copy ends at 39, before 40"},
		{"a delivery short", 0, []*nats.Msg{delivery(1), delivery(3)}, 1, nil, "delivery 3 arrived where 2 was next"},
		{"the last delivery short", 0, []*nats.Msg{delivery(1), beatAt("3", "30")}, 1, nil, "delivered 3 messages, and 1 arrived"},
		{"silence", 0, []*nats.Msg{delivery(1)}, 1, nil, "after 1 of 3 messages"},
		{"a consumer that ended", 0, []*nats.Msg{delivery(1), status("409", "Description", "Consumer Deleted")}, 1, nil,
			"409 Consumer Deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := Pass{Quiet: time.Minute, UpTo: tc.upTo}
			if tc.name == "silence" {
				p.Quiet = time.Millisecond
			}
			sent := slices.Clone(tc.sent)
			next := func(ctx context.Context) (*nats.Msg, error) {
				if len(sent) == 0 {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				msg := sent[0]
				sent = sent[1:]
				return msg, nil
			}
			var resumed, read []string
			err := deliveries(t.Context(), all, p, next,
				func(subject string) error { resumed = append(resumed, subject); return nil },
				func(d Delivery) { read = append(read, d.Subject) })
			switch {
			case tc.lost == "" && err != nil:
				t.Errorf("the pass = %v, want it at its end", err)
			case tc.lost != "" && (err == nil || !strings.Contains(err.Error(), tc.lost)):
				t.Errorf("the pass = %v, want it cut short with %q", err, tc.lost)
			case tc.name == "silence" && !errors.Is(err, context.DeadlineExceeded):
				t.Errorf("the pass = %v, want its quiet run out", err)
			}
			if len(read) != tc.read || !slices.Equal(resumed, tc.resumed) {
				t.Errorf("it read %q and had the leader go on by %q, want %d and %q", read, resumed, tc.read, tc.resumed)
			}
		})
	}
}

// A LEADER THAT HEARS FROM NO MAJORITY OF ITS GROUP LEADS NOTHING, as far as it can say: cut
// off, it goes on answering from its own copy for up to twenty seconds, and the others elect
// another after four. And one that leads for less than half a minute may have a predecessor
// that does so.
//
// Mutation: in leads count a peer that was never heard from, or none that was heard from as
// the leader answered; in settledLeader take any age.
func TestALeaderIsBelievedOnlyWhileItHearsFromItsGroup(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	const lately, longAgo, asItAnswers, never = time.Second, 5 * time.Second, time.Duration(-1), time.Duration(0)
	peers := func(heard ...time.Duration) []*server.PeerInfo {
		var out []*server.PeerInfo
		for _, d := range heard {
			out = append(out, &server.PeerInfo{Active: max(d, 0), Current: d == asItAnswers})
		}
		return out
	}
	for _, tc := range []struct {
		name           string
		cluster        *server.ClusterInfo
		leads, settled bool
	}{
		{"no cluster", nil, true, true},
		{"one copy", &server.ClusterInfo{Leader: "a", LeaderSince: ago(lately)}, true, true},
		{"three", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(lately, lately)}, true, true},
		{"three, one away", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(longAgo, lately)}, true, true},
		{"three, cut off", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(longAgo, longAgo)}, false, true},
		{"three, one never heard from", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(never, longAgo)}, false, true},
		{"three, none heard from yet", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(never, never)}, false, true},
		{"three, one heard from as it answers", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(asItAnswers, longAgo)}, true, true},
		{"five, two away", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(longAgo, lately, longAgo, lately)}, true, true},
		{"five, three away", &server.ClusterInfo{Leader: "a", LeaderSince: ago(time.Hour), Replicas: peers(longAgo, lately, longAgo, longAgo)}, false, true},
		{"a new leader", &server.ClusterInfo{Leader: "a", LeaderSince: ago(20 * time.Second), Replicas: peers(lately, lately)}, true, false},
		{"a leader of unknown age", &server.ClusterInfo{Leader: "a", Replicas: peers(lately, lately)}, true, false},
	} {
		if got := leads(tc.cluster); got != tc.leads {
			t.Errorf("%s: believed %t, want %t", tc.name, got, tc.leads)
		}
		if got := settledLeader(&server.StreamInfo{Cluster: tc.cluster, TimeStamp: now}); got != tc.settled {
			t.Errorf("%s: settled %t, want %t", tc.name, got, tc.settled)
		}
	}
}

// The server's own clock, which it keeps to itself: linked to by name, so these are what the
// server in this build goes by, and one that is renamed doesn't link.
var (
	//go:linkname serverHeartbeat github.com/nats-io/nats-server/v2/server.hbInterval
	serverHeartbeat time.Duration
	//go:linkname serverShortestElection github.com/nats-io/nats-server/v2/server.minElectionTimeout
	serverShortestElection time.Duration
	//go:linkname serverLostQuorum github.com/nats-io/nats-server/v2/server.lostQuorumInterval
	serverLostQuorum time.Duration
	//go:linkname serverLostQuorumCheck github.com/nats-io/nats-server/v2/server.lostQuorumCheck
	serverLostQuorumCheck time.Duration
)

// WHAT A LEADER'S WORD IS WORTH IS THE SERVER'S CLOCK TO SAY: it is believed for less time
// than another needs to be elected, and for more than one heartbeat lost; and the one before
// it is reckoned with for longer than it needs to notice that it leads no more.
//
// Mutation: set either bound past the server's.
func TestTheBoundsOnALeadersWordRestOnTheServersClock(t *testing.T) {
	t.Parallel()
	if heardWithin >= serverShortestElection {
		t.Errorf("a leader is believed %v after it last heard from its group, which may have elected another after %v",
			heardWithin, serverShortestElection)
	}
	if heardWithin <= 2*serverHeartbeat {
		t.Errorf("a leader is believed for %v, so one heartbeat lost of one every %v and a well one is not",
			heardWithin, serverHeartbeat)
	}
	if notices := serverLostQuorum + serverLostQuorumCheck; reignSettles <= notices {
		t.Errorf("a leader is alone %v after its election, and the one before it notices after %v at most",
			reignSettles, notices)
	}
}

// A LEADER THAT NEVER HEARS FROM A MAJORITY IS ASKED FOR AS LONG AS ITS READER HAS, and no
// longer: the read then says that the group has no leader, and hands on nothing that this
// one holds. It is asked at the pace of a group that elects, not at once again.
//
// Mutation: have [Leader.subjectsPage] read what any leader states, and its copy is listed.
func TestALeaderHeardByNobodyIsAskedForAsLongAsItsReaderHas(t *testing.T) {
	t.Parallel()
	for name, has := range map[string]time.Duration{"its caller's term": 7 * time.Second, "the client's own": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const own = 5 * time.Second
				asked := 0
				leader := &Leader{stream: "LOG", info: "info", timeout: own, paged: new(atomic.Int64),
					conn: requests(func(context.Context, string) (*nats.Msg, error) {
						asked++
						since := time.Now().Add(-time.Hour)
						data, err := json.Marshal(server.JSApiStreamInfoResponse{ApiPaged: server.ApiPaged{Total: 1},
							StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage},
								State: server.StreamState{LastSeq: 7, Subjects: map[string]uint64{"log.a": 1}},
								Cluster: &server.ClusterInfo{Leader: "a", LeaderSince: &since,
									Replicas: []*server.PeerInfo{{Name: "b", Active: time.Minute}, {Name: "c", Active: time.Minute}}}}})
						return &nats.Msg{Data: data}, err
					})}
				ctx, bound := t.Context(), own
				if has > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, has)
					defer cancel()
					bound = has
				}
				named, began := 0, time.Now()
				index, err := leader.Index(ctx, "log.>", func(names map[string]uint64) error { named += len(names); return nil })
				if took := time.Since(began); took > bound {
					t.Errorf("the read ended after %v, and it had %v", took, bound)
				}
				if !jsprovision.Leaderless(err) || index != (Index{}) || named != 0 {
					t.Errorf("a leader heard by nobody = %+v, %d names, %v, want a group without a leader", index, named, err)
				}
				if most := int(bound/jsprovision.Clustered(false).Timing().ReAsk) + 1; asked < 2 || asked > most {
					t.Errorf("it was asked %d times, want 2 to %d", asked, most)
				}
			})
		})
	}
}
