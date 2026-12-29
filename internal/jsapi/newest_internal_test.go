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
// further to deliver ends there, though it counted three as it began. A BEAT ON THE WAY IS
// NEITHER: a consumer that was held back can beat once more as it goes on, from where its last
// delivery left it, and what it has yet to deliver follows.
//
// The messages are a leader's own, which no client can send: a server refuses a message
// whose reply is an acknowledgement's.
//
// Mutation: in deliveries take any delivery for the next, a first beat short of UpTo for the
// copy's end, a second one from there for a first, or one from further on for a second; or in
// beat any count for the pass's own.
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
		prove   bool
		sent    []*nats.Msg
		read    int
		resumed []string
		lost    string // what the failure says, or empty for a pass that ended
	}{
		{"every message", 40, false, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, ""},
		{"held back and let go", 40, false, []*nats.Msg{delivery(1), flow, stalled, delivery(2), delivery(3)}, 3,
			[]string{flow.Reply, "$JS.FC.LOG.pass.stalled"}, ""},
		{"a beat as it goes on", 40, false, []*nats.Msg{delivery(1), stalled, beatAt("1", "10"), delivery(2), delivery(3)}, 3,
			[]string{"$JS.FC.LOG.pass.stalled"}, ""},
		{"and as it goes on again", 40, false, []*nats.Msg{beatAt("0", "9"), delivery(1), beatAt("1", "10"), delivery(2),
			beatAt("2", "20"), delivery(3)}, 3, nil, ""},
		{"a beat before it looked past its last message", 40, true, []*nats.Msg{delivery(1), delivery(2), delivery(3),
			beatAt("3", "30"), beatAt("3", "40")}, 3, nil, ""},
		{"nothing further to deliver", 30, false, []*nats.Msg{delivery(1), beatAt("1", "30")}, 1, nil, ""},
		{"nothing at all to deliver", 30, false, []*nats.Msg{beatAt("0", "31")}, 0, nil, ""},
		{"a copy that reaches far enough", 40, true, []*nats.Msg{delivery(1), delivery(2), delivery(3), beatAt("3", "40")}, 3, nil, ""},
		{"and says so by a delivery", 30, true, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, ""},
		{"a copy that ends too soon", 40, true, []*nats.Msg{delivery(1), delivery(2), delivery(3), beatAt("3", "39"),
			beatAt("3", "39")}, 3, nil, "its copy ends at 39, before 40"},
		{"a copy that ends too soon, and short of what it counted", 40, false, []*nats.Msg{delivery(1), beatAt("1", "10"),
			beatAt("1", "10")}, 1, nil, "its copy ends at 10, before 40"},
		{"a delivery short", 40, false, []*nats.Msg{delivery(1), delivery(3)}, 1, nil, "delivery 3 arrived where 2 was next"},
		{"the last delivery short", 30, false, []*nats.Msg{delivery(1), beatAt("3", "30")}, 1, nil, "delivered 3 messages, and 1 arrived"},
		{"silence", 40, false, []*nats.Msg{delivery(1)}, 1, nil, "after 1 of 3 messages"},
		{"a consumer that ended", 40, false, []*nats.Msg{delivery(1), status("409", "Description", "Consumer Deleted")}, 1, nil,
			"409 Consumer Deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := Pass{UpTo: tc.upTo, Prove: tc.prove}
			sent := slices.Clone(tc.sent)
			next := func(context.Context) (*nats.Msg, error) {
				if len(sent) == 0 {
					return nil, context.DeadlineExceeded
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
				t.Errorf("the pass = %v, want the end of its wait", err)
			}
			if len(read) != tc.read || !slices.Equal(resumed, tc.resumed) {
				t.Errorf("it read %q and had the leader go on by %q, want %d and %q", read, resumed, tc.read, tc.resumed)
			}
		})
	}
}

// question is a [jsprovision.Question] that a case answers.
type question func(context.Context) error

func (q question) Ask(ctx context.Context) error { return q(ctx) }

// A WORD IS WAITED FOR AS LONG AS A LINK CAN BE CARRYING IT, for minutes where the largest message
// takes that long, AND NO LONGER ONCE THE LEADER SHOWS THAT NOTHING IS ON ITS WAY: a consumer that a
// link lost is found out in seconds. In process five seconds are all there is to wait, and nobody is
// asked.
//
// Mutations: in word wait the whole crossing whatever the leader answers; take its answer for the
// consumer's end at once; give up while the leader has not answered; ask in process too.
func TestAWordIsWaitedForAsLongAsALinkCanBeCarryingIt(t *testing.T) {
	t.Parallel()
	const crossing = PassIdle + 4*time.Minute
	for _, tc := range []struct {
		name   string
		quiet  time.Duration
		at     time.Duration // when the word arrives, 0 for never
		answer time.Duration // how long the leader takes to answer, 0 for never
		asked  bool
		took   time.Duration
	}{
		{"in process, soon", PassIdle, time.Second, time.Second, false, time.Second},
		{"in process, never", PassIdle, 0, time.Second, false, PassIdle},
		{"across a link, soon", crossing, 4 * time.Second, time.Second, false, 4 * time.Second},
		{"a large one crossing, the answer behind it", crossing, 3 * time.Minute, 3 * time.Minute, true, 3 * time.Minute},
		{"a beat just behind the answer", crossing, PassIdle + 1500*time.Millisecond, time.Second, true,
			PassIdle + 1500*time.Millisecond},
		{"its consumer gone", crossing, 0, 2 * time.Second, true, PassIdle + 3*time.Second},
		{"nobody answers", crossing, 0, 0, true, crossing},
	} {
		synctest.Test(t, func(t *testing.T) {
			want, put, began := &nats.Msg{}, false, time.Now()
			arrives := make(chan *nats.Msg, 1)
			if tc.at > 0 {
				time.AfterFunc(tc.at, func() { arrives <- want })
			}
			got, err := word(t.Context(), tc.quiet, func(ctx context.Context) (*nats.Msg, error) {
				select {
				case msg := <-arrives:
					return msg, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}, question(func(ctx context.Context) error {
				put = true
				var answered <-chan time.Time
				if tc.answer > 0 {
					answered = time.After(tc.answer)
				}
				select {
				case <-answered:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}))
			if took := time.Since(began); took != tc.took || put != tc.asked {
				t.Errorf("%s: it took %v and asked %t, want %v and %t", tc.name, took, put, tc.took, tc.asked)
			}
			if tc.at > 0 && (got != want || err != nil) || tc.at == 0 && err == nil {
				t.Errorf("%s: got %v, %v", tc.name, got, err)
			}
		})
	}
}

// A LEADER THAT HEARS FROM NO MAJORITY OF ITS GROUP LEADS NOTHING, as far as it can say: cut
// off, it goes on answering from its own copy for up to twenty seconds, and the others elect
// another after four. AND UNTIL IT HEARS FROM EVERY MEMBER one of the others may answer as the
// leader it was, whatever has passed since the election: its disk hangs, and it does not know.
//
// Mutation: in heard count a peer that was never heard from, or none that was heard from as
// the leader answered; in settled ask for a majority, or for nobody.
func TestALeaderIsBelievedOnlyWhileItHearsFromItsGroup(t *testing.T) {
	t.Parallel()
	lately, silent := &server.PeerInfo{Active: time.Second, Current: true}, &server.PeerInfo{Active: 5 * time.Second, Current: true}
	asItAnswers, never := &server.PeerInfo{Current: true}, &server.PeerInfo{}
	behind, pending := &server.PeerInfo{Active: time.Second, Lag: 7}, &server.PeerInfo{Pending: true}
	group := func(others ...*server.PeerInfo) *server.ClusterInfo {
		return &server.ClusterInfo{Leader: "a", Replicas: others}
	}
	for _, tc := range []struct {
		name           string
		cluster        *server.ClusterInfo
		leads, settled bool
	}{
		{"no cluster", nil, true, true},
		{"one copy", group(), true, true},
		{"three", group(lately, lately), true, true},
		{"three, one heard from as it answers", group(asItAnswers, lately), true, true},
		{"three, one behind", group(behind, lately), true, true},
		{"three, one silent", group(silent, lately), true, false},
		{"three, one never heard from", group(never, lately), true, false},
		{"three, one heard from as it answers and one silent", group(asItAnswers, silent), true, false},
		{"three, and one pending", group(lately, lately, pending), true, false},
		{"three, cut off", group(silent, silent), false, false},
		{"three, one silent and one never heard from", group(never, silent), false, false},
		{"three, none heard from yet", group(never, never), false, false},
		{"five", group(lately, lately, asItAnswers, lately), true, true},
		{"five, one silent", group(lately, lately, silent, lately), true, false},
		{"five, two silent", group(silent, lately, silent, lately), true, false},
		{"five, three silent", group(silent, lately, silent, silent), false, false},
	} {
		if got := leads(tc.cluster); got != tc.leads {
			t.Errorf("%s: believed %t, want %t", tc.name, got, tc.leads)
		}
		if got := settled(tc.cluster); got != tc.settled {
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
)

// WHAT A LEADER'S WORD IS WORTH IS THE SERVER'S CLOCK TO SAY: it is believed for less time
// than another needs to be elected, and for more than the two heartbeats that can lie between
// the answers of a group which is well.
//
// Mutation: set it past either.
func TestTheBoundsOnALeadersWordRestOnTheServersClock(t *testing.T) {
	t.Parallel()
	if heardWithin >= serverShortestElection {
		t.Errorf("a leader is believed %v after it last heard from its group, which may have elected another after %v",
			heardWithin, serverShortestElection)
	}
	if heardWithin <= 2*serverHeartbeat {
		t.Errorf("a leader is believed %v after it last heard from its group, whose heartbeats lie %v apart, "+
			"and twice that where one is left out after an entry", heardWithin, serverHeartbeat)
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
				leader := &Leader{stream: "LOG", info: "info", timeout: own, paged: new(atomic.Int64), proof: new(Proof),
					conn: requests(func(context.Context, string) (*nats.Msg, error) {
						asked++
						data, err := json.Marshal(server.JSApiStreamInfoResponse{ApiPaged: server.ApiPaged{Total: 1},
							StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage},
								State: server.StreamState{LastSeq: 7, Subjects: map[string]uint64{"log.a": 1}},
								Cluster: &server.ClusterInfo{Leader: "a",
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
