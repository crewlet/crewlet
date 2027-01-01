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
// that never came, a leader that went quiet, a consumer that ended, a copy that ends before the
// stream did. And one that has nothing further to deliver ends there, though it counted three
// as it began: by a delivery from the stream's end, or by a beat. A BEAT ON THE WAY IS
// NEITHER: a consumer that was held back can beat once more as it goes on, from where its last
// delivery left it, and what it has yet to deliver follows. The messages are a leader's own,
// which no client can send: a server refuses one whose reply is an acknowledgement's.
//
// Mutation: in deliveries take any delivery for the next, the last one counted for the copy's
// end, none for it, a first beat short of UpTo for it, a second one from there for a first, or
// one from further on for a second; or in beat any count for the pass's own.
func TestAPassThatDidNotComeToItsEndIsLost(t *testing.T) {
	t.Parallel()
	const all = 3
	delivery := func(nth int) *nats.Msg { return deliveryOf(nth, all) }
	// The same from a copy that ends before, so with more left at each.
	older := func(nth int) *nats.Msg {
		return &nats.Msg{Subject: fmt.Sprintf("log.old.%d", nth), Sub: &nats.Subscription{}, Data: []byte("held"),
			Reply: fmt.Sprintf("$JS.ACK.LOG.pass.1.%d.%d.1700000000000000000.%d", nth, nth, all-nth)}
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
		{"every message, the last from the stream's end", 30, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, ""},
		{"held back and let go", 30, []*nats.Msg{delivery(1), flow, stalled, delivery(2), delivery(3)}, 3,
			[]string{flow.Reply, "$JS.FC.LOG.pass.stalled"}, ""},
		{"a beat as it goes on", 30, []*nats.Msg{delivery(1), stalled, beatAt("1", "10"), delivery(2), delivery(3)}, 3,
			[]string{"$JS.FC.LOG.pass.stalled"}, ""},
		{"and as it goes on again", 30, []*nats.Msg{beatAt("0", "9"), delivery(1), beatAt("1", "10"), delivery(2),
			beatAt("2", "20"), delivery(3)}, 3, nil, ""},
		{"a beat before it looked past its last message", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3),
			beatAt("3", "30"), beatAt("3", "40")}, 3, nil, ""},
		{"nothing further to deliver", 30, []*nats.Msg{delivery(1), beatAt("1", "30")}, 1, nil, ""},
		{"nothing at all to deliver", 30, []*nats.Msg{beatAt("0", "31")}, 0, nil, ""},
		{"a copy that reaches further than its last message", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3),
			beatAt("3", "40")}, 3, nil, ""},
		{"a copy that ends too soon", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3), beatAt("3", "39"),
			beatAt("3", "39")}, 3, nil, "led before answers too: the copy read ends at 39, before 40"},
		{"a copy that ends too soon, and short of what it counted", 40, []*nats.Msg{delivery(1), beatAt("1", "10"),
			beatAt("1", "10")}, 1, nil, "led before answers too: the copy read ends at 10, before 40"},
		// A SERVER THAT LED BEFORE MAY ANSWER BESIDE THE LEADER, both delivering to the one
		// inbox: what the later one says first counts back, and the pass says who is there.
		//
		// Mutation: in deliveries, or in beat, take a number that goes back for a delivery
		// lost, or one that goes forward for a second server's.
		{"a second server's, once some have come", 30, []*nats.Msg{delivery(1), delivery(2), older(1), delivery(3)}, 2, nil,
			"led before answers too: delivery 1 arrived where 3 was next"},
		{"a second server's first", 30, []*nats.Msg{older(1), delivery(1), delivery(2), delivery(3)}, 1, nil,
			"led before answers too: delivery 1 arrived where 2 was next"},
		{"a second server's first, one more than is left", 30, []*nats.Msg{older(1), older(2), older(3), delivery(1)}, 3, nil,
			"led before answers too: delivery 1 arrived where 4 was next"},
		{"a second server with nothing to deliver", 30, []*nats.Msg{delivery(1), beatAt("0", "9"), delivery(2)}, 1, nil,
			"led before answers too: its consumer delivered 0 messages, and 1 arrived"},
		{"a delivery short", 30, []*nats.Msg{delivery(1), delivery(3)}, 1, nil, "delivery 3 arrived where 2 was next"},
		{"the last delivery short", 30, []*nats.Msg{delivery(1), beatAt("3", "30")}, 1, nil, "delivered 3 messages, and 1 arrived"},
		{"silence", 30, []*nats.Msg{delivery(1)}, 1, nil, "after 1 of 3 messages"},
		{"silence before the copy's end is shown", 40, []*nats.Msg{delivery(1), delivery(2), delivery(3)}, 3, nil, "after 3 of 3 messages"},
		{"a consumer that ended", 30, []*nats.Msg{delivery(1), status("409", "Description", "Consumer Deleted")}, 1, nil,
			"409 Consumer Deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, silence := Pass{UpTo: tc.upTo}, strings.HasPrefix(tc.name, "silence")
			// The count a pass begins with may be a second server's, so it ends none by itself.
			counts := []uint64{all}
			if tc.lost == "" {
				counts = append(counts, 0, 1, 9)
			}
			for _, counted := range counts {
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
				err := deliveries(t.Context(), counted, p, next,
					func(subject string) error { resumed = append(resumed, subject); return nil },
					func(d Delivery) { read = append(read, d.Subject) })
				switch {
				case tc.lost == "" && err != nil:
					t.Errorf("the pass told of %d = %v, want it at its end", counted, err)
				case tc.lost != "" && (err == nil || !strings.Contains(err.Error(), tc.lost)):
					t.Errorf("the pass = %v, want it cut short with %q", err, tc.lost)
				case silence && !errors.Is(err, context.DeadlineExceeded):
					t.Errorf("the pass = %v, want the end of its wait", err)
				case errors.Is(err, ErrLedBefore) != strings.Contains(tc.lost, "led before"):
					t.Errorf("the pass = %v, and whether a server that led before answered is read off it", err)
				}
				if len(read) != tc.read || !slices.Equal(resumed, tc.resumed) {
					t.Errorf("told of %d it read %q and had the leader go on by %q, want %d and %q", counted, read, resumed,
						tc.read, tc.resumed)
				}
			}
		})
	}
}

// deliveryOf is the nth of a pass's all messages, at ten times its number in the stream.
func deliveryOf(nth, all int) *nats.Msg {
	return &nats.Msg{Subject: fmt.Sprintf("log.%d", nth), Sub: &nats.Subscription{}, Data: []byte("held"),
		Reply: fmt.Sprintf("$JS.ACK.LOG.pass.1.%d.%d.1700000000000000000.%d", nth*10, nth, all-nth)}
}

// status is what a server sends in place of a message, its headers a name and a value each.
func status(code string, header ...string) *nats.Msg {
	h := nats.Header{"Status": {code}}
	for i := 0; i < len(header); i += 2 {
		h[header[i]] = []string{header[i+1]}
	}
	return &nats.Msg{Header: h}
}

// beatAt is a beat of a consumer that delivered last messages and looked as far as end.
func beatAt(last, end string) *nats.Msg {
	return status("100", server.JSLastConsumerSeq, last, server.JSLastStreamSeq, end)
}

// A PASS THAT WAS TOLD NO END HAS DELIVERED ALL THAT IT COUNTED AND IS STILL THERE: a beat is no end,
// since one of a consumer that was held back can come before what it goes on with, once each time it is
// let go. Where the rest was removed before its turn, the pass is over with the second beat from one
// place, and waits for nothing more.
//
// Mutations: in deliveries end a pass without UpTo at its first beat; at its second wherever that
// stands; or at none.
func TestAPassToldNoEndIsOverOnceItsConsumerStandsStill(t *testing.T) {
	t.Parallel()
	const all = 24
	from := func(first, last int) (sent []*nats.Msg) {
		for nth := first; nth <= last; nth++ {
			sent = append(sent, deliveryOf(nth, all))
		}
		return sent
	}
	for name, tc := range map[string]struct {
		sent []*nats.Msg
		read int
	}{
		"a beat after three, and then the rest": {slices.Concat(from(1, 3), []*nats.Msg{beatAt("3", "30")}, from(4, all)), all},
		"a beat each time it is let go": {slices.Concat(from(1, 3), []*nats.Msg{beatAt("3", "30")}, from(4, 9),
			[]*nats.Msg{beatAt("9", "90")}, from(10, all)), all},
		"a beat before its first": {slices.Concat([]*nats.Msg{beatAt("0", "0")}, from(1, all)), all},
		"the rest removed":        {slices.Concat(from(1, 3), []*nats.Msg{beatAt("3", "30"), beatAt("3", "30")}), 3},
		"the rest removed, and the consumer past it by its second": {slices.Concat(from(1, 3),
			[]*nats.Msg{beatAt("3", "30"), beatAt("3", "240"), beatAt("3", "240")}), 3},
		"all of it removed": {[]*nats.Msg{beatAt("0", "240"), beatAt("0", "240")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sent, read := tc.sent, 0
			err := deliveries(t.Context(), all, Pass{}, func(context.Context) (*nats.Msg, error) {
				if len(sent) == 0 {
					return nil, context.DeadlineExceeded
				}
				msg := sent[0]
				sent = sent[1:]
				return msg, nil
			}, func(string) error { return nil }, func(Delivery) { read++ })
			if err != nil || read != tc.read || len(sent) != 0 {
				t.Errorf("the pass read %d of %d, %v, and left %d unheard; want %d read, and nothing waited for or left",
					read, all, err, len(sent), tc.read)
			}
		})
	}
}

// A CONSUMER THAT SAYS NOTHING IS GONE ONCE THE LEADER SHOWS THAT NOTHING IS ON ITS WAY, and no
// sooner: across a link, and between two members too, a message of megabytes can take longer than any
// silence means. A consumer that is gone is found out in five seconds where the leader answers at
// once. Where it never does, the wait has an end. A pass whose messages are all small waits five
// seconds, and nobody is asked.
//
// Mutations: in word wait the whole time whatever the leader answers; take its answer for the
// consumer's end at once; give up while the leader has not answered; ask it before anything is
// late, or where nothing large may be crossing.
func TestAConsumerIsGoneOnceNothingIsOnItsWay(t *testing.T) {
	t.Parallel()
	const crossing = PassIdle + 4*time.Minute
	const late = PassIdle - jsprovision.ReadTerm
	for _, tc := range []struct {
		name   string
		quiet  time.Duration
		at     time.Duration // when the word arrives, 0 for never
		answer time.Duration // how long the leader takes to answer, 0 for never
		asked  bool
		took   time.Duration
	}{
		{"soon", PassIdle, time.Second, time.Second, false, time.Second},
		{"soon, where a large one may be crossing", crossing, late - time.Second, time.Second, false, late - time.Second},
		{"a large one crossing, the answer behind it", crossing, 3 * time.Minute, 3 * time.Minute, true, 3 * time.Minute},
		{"a beat just behind the answer", crossing, late + 1500*time.Millisecond, time.Second, true, late + 1500*time.Millisecond},
		{"its consumer gone", crossing, 0, time.Millisecond, true, PassIdle + time.Millisecond},
		{"its consumer gone, the leader slower to answer", crossing, 0, 2 * time.Second, true, PassIdle + 2*time.Second},
		{"nobody answers", crossing, 0, 0, true, crossing},
		{"nothing large, never", PassIdle, 0, time.Second, false, PassIdle},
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
			}, func(ctx context.Context) error {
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
			})
			if took := time.Since(began); took != tc.took || put != tc.asked {
				t.Errorf("%s: it took %v and asked %t, want %v and %t", tc.name, took, put, tc.took, tc.asked)
			}
			if ended := errors.Is(err, errNoWord); ended != (tc.took == crossing) {
				t.Errorf("%s: %v, want it said that nothing came in all that time: %t", tc.name, err, tc.took == crossing)
			}
			if errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v, which says that somebody called it off", tc.name, err)
			}
			if tc.at > 0 && (got != want || err != nil) || tc.at == 0 && err == nil {
				t.Errorf("%s: got %v, %v", tc.name, got, err)
			}
		})
	}
}

// A LEADER THAT HEARS FROM NO MAJORITY OF ITS GROUP LEADS NOTHING, as far as it can say: cut
// off, it goes on answering from its own copy for up to twenty seconds, and the others elect
// another after four.
//
// Mutation: in heard count a peer that was never heard from, or none that was heard from as
// the leader answered.
func TestALeaderIsBelievedOnlyWhileItHearsFromItsGroup(t *testing.T) {
	t.Parallel()
	lately, silent := &server.PeerInfo{Active: time.Second, Current: true}, &server.PeerInfo{Active: 5 * time.Second, Current: true}
	asItAnswers, never := &server.PeerInfo{Current: true}, &server.PeerInfo{}
	behind, pending := &server.PeerInfo{Active: time.Second, Lag: 7}, &server.PeerInfo{Pending: true}
	group := func(others ...*server.PeerInfo) *server.ClusterInfo {
		return &server.ClusterInfo{Leader: "a", Replicas: others}
	}
	for _, tc := range []struct {
		name    string
		cluster *server.ClusterInfo
		leads   bool
	}{
		{"no cluster", nil, true},
		{"one copy", group(), true},
		{"three", group(lately, lately), true},
		{"three, one heard from as it answers", group(asItAnswers, lately), true},
		{"three, one behind", group(behind, lately), true},
		{"three, one silent", group(silent, lately), true},
		{"three, one never heard from", group(never, lately), true},
		{"three, one heard from as it answers and one silent", group(asItAnswers, silent), true},
		{"three, and one pending", group(lately, lately, pending), true},
		{"three, cut off", group(silent, silent), false},
		{"three, one silent and one never heard from", group(never, silent), false},
		{"three, none heard from yet", group(never, never), false},
		{"five", group(lately, lately, asItAnswers, lately), true},
		{"five, one silent", group(lately, lately, silent, lately), true},
		{"five, two silent", group(silent, lately, silent, lately), true},
		{"five, three silent", group(silent, lately, silent, silent), false},
	} {
		if got := leads(tc.cluster); got != tc.leads {
			t.Errorf("%s: believed %t, want %t", tc.name, got, tc.leads)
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
				leader := &Leader{stream: "LOG", info: "info", timeout: own, paged: new(atomic.Int64),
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

// WHAT FOLLOWS ON A STREAM OF LARGE MESSAGES IS WAITED FOR AS A PASS OVER THEM IS: one of them can be crossing
// ahead of the answer.
//
// Mutation: have a reader that carries them wait [PassIdle].
func TestAReaderOfLargeMessagesGivesItsPassesTheirCrossing(t *testing.T) {
	t.Parallel()
	for pace, want := range map[time.Duration]time.Duration{0: 37 * time.Second, 30 * time.Second: 245 * time.Second} {
		if got := new(Leader).Carrying(8<<20, pace).quiet.Round(time.Second); got != want {
			t.Errorf("at %v a mebibyte a pass of messages of 8 MiB is lost after %v without a word, want %v", pace, got, want)
		}
	}
}

// THE LEADER'S WORD IS WAITED FOR LONGER EACH TIME: one given up sooner than what is ahead of it has
// crossed never comes, however often it is asked for.
//
// Mutation: wait as long each time.
func TestTheLeadersWordIsGivenLongerEachTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const crossing = 3 * PassIdle // more than the first two are given
		var given []time.Duration
		if err := patiently(t.Context(), func(ctx context.Context) (*nats.Msg, error) {
			until, _ := ctx.Deadline()
			if given = append(given, time.Until(until)); len(given) > 3 {
				return &nats.Msg{}, nil // It would never come.
			}
			select {
			case <-time.After(crossing):
				return &nats.Msg{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}); err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{PassIdle, 2 * PassIdle, 4 * PassIdle}; !slices.Equal(given, want) {
			t.Errorf("a word was waited for as long as %v, want %v", given, want)
		}
	})
}
