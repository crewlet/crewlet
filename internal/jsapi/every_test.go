package jsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// every is what [jsapi.ServeEveryAnswer]'s subjects begin with, and api what the account's own do.
const every, api = "$CREWLET.API.", "$JS.API."

// domainBroker is a broker that serves the embedded fleet's domain, a stream LOG on it with a
// consumer and three messages, and a client as a node of the fleet has it.
func domainBroker(t *testing.T) (*server.Server, *nats.Conn, jetstream.JetStream) {
	t.Helper()
	srv, nc := testBrokerIn(t, "jsapi-every-test", brokertest.TempDir(t), jsapi.Domain)
	js, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := js.CreateConsumer(t.Context(), "LOG", jetstream.ConsumerConfig{Durable: "reader"}); err != nil {
		t.Fatalf("create the consumer: %v", err)
	}
	for _, subject := range []string{"log.a", "log.b", "log.c"} {
		if _, err := js.Publish(t.Context(), subject, []byte("held")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	return srv, nc, js
}

// asksTheLeader puts every question that this package puts to a leader, and fails the case where
// one isn't answered as a stream of three messages, of which it removes two, has it.
func asksTheLeader(t *testing.T, js jetstream.JetStream) {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := jsapi.NewMeta(js)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	msg, err := leader.Last(ctx, "log.a")
	if err != nil || msg.Sequence != 1 {
		t.Errorf("the newest message = %+v, %v; want the first", msg, err)
	}
	info, err := leader.Info(ctx)
	if err != nil || info.State.LastSeq != 3 {
		t.Errorf("the stream's info = %+v, %v; want three messages in it", info, err)
	}
	if err := leader.Delete(ctx, 1); err != nil {
		t.Errorf("remove the first: %v", err)
	}
	if purged, err := leader.Purge(ctx, jsprovision.Clustered(false).Timing(), "log.b", 0); err != nil || purged != 1 {
		t.Errorf("purge the second = %d, %v; want one gone", purged, err)
	}
	var streams, readers, listed []string
	if err := meta.StreamNames(ctx, func(name string) error { streams = append(streams, name); return nil }); err != nil {
		t.Errorf("the streams' names: %v", err)
	}
	if err := meta.ConsumerNames(ctx, "LOG", func(name string) error { readers = append(readers, name); return nil }); err != nil {
		t.Errorf("the consumers' names: %v", err)
	}
	if err := meta.Consumers(ctx, "LOG", func(c jsapi.Consumer) error { listed = append(listed, c.Name); return nil }); err != nil {
		t.Errorf("the consumers: %v", err)
	}
	if !slices.Equal(streams, []string{"LOG"}) || !slices.Equal(readers, []string{"reader"}) || !slices.Equal(listed, readers) {
		t.Errorf("listed %v, %v and %v; want LOG, and its one reader twice", streams, readers, listed)
	}
}

// counted is how often each question was put on a subject under pre, each named as in the API.
type counted struct {
	mu   sync.Mutex
	asks map[string]int
}

func (c *counted) add(subject, pre string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asks == nil {
		c.asks = map[string]int{}
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(subject, pre), ".LOG")
	c.asks[name]++
}

func (c *counted) each() map[string]int { c.mu.Lock(); defer c.mu.Unlock(); return maps.Clone(c.asks) }

// asked are the questions of [asksTheLeader], each put once.
var asked = map[string]int{"STREAM.MSG.GET": 1, "STREAM.INFO": 1, "STREAM.MSG.DELETE": 1, "STREAM.PURGE": 1,
	"STREAM.NAMES": 1, "CONSUMER.NAMES": 1, "CONSUMER.LIST": 1}

// THE LEADER'S ANSWER IS HEARD PAST A REFUSAL, to every question this package puts to a leader: a
// member that wrongly knows none answers first, and the leader's word to the same request comes
// after it. None is asked twice for it, and nothing listens on once a question is answered.
//
// Mutation: take the first answer; leave a question out of what is served so; or keep listening.
func TestTheLeadersAnswerIsHeardPastARefusal(t *testing.T) {
	t.Parallel()
	srv, nc, js := domainBroker(t)
	members, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(members.Close)
	var put counted
	if _, err := members.Subscribe(every+">", func(m *nats.Msg) {
		put.add(m.Subject, every)
		refusal, _ := json.Marshal(server.ApiResponse{Error: server.NewJSClusterNotAvailError()})
		if strings.HasPrefix(m.Subject, every+"STREAM.INFO.") {
			// A member's own reading, which names no leader.
			refusal, _ = json.Marshal(jetstream.StreamInfo{Cluster: &jetstream.ClusterInfo{}, State: jetstream.StreamState{LastSeq: 1}})
		}
		_ = m.Respond(refusal)
		answer, err := members.Request("$JS."+jsapi.Domain+".API."+strings.TrimPrefix(m.Subject, every), m.Data, 10*time.Second)
		if err != nil {
			t.Errorf("have the leader answer %s: %v", m.Subject, err)
			return
		}
		_ = m.Respond(answer.Data)
	}); err != nil {
		t.Fatal(err)
	}
	if err := members.Flush(); err != nil {
		t.Fatal(err)
	}
	listening := nc.NumSubscriptions()
	asksTheLeader(t, js)
	if got := put.each(); !maps.Equal(got, asked) {
		t.Errorf("the questions put where every answer comes back = %v, want %v", got, asked)
	}
	// The client's own inbox for its answers is one more at most.
	if left := nc.NumSubscriptions(); left > listening+1 {
		t.Errorf("%d subscriptions are left, of %d before the questions", left, listening)
	}
}

// NOTHING OF A QUESTION IS LEFT ONCE IT IS ANSWERED, and its answer comes in once, though the
// client has asked something else before and listens on its shared inbox from then on: the broker
// keeps the way back for as long as anybody listens on it.
//
// Mutation: hear the answers on an inbox under the client's shared one.
func TestAnAnsweredQuestionLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	srv, nc, js := domainBroker(t) // Whose client has published, and heard so on its shared inbox.
	if err := jsapi.ServeEveryAnswer(srv); err != nil {
		t.Fatal(err)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	kept, came := srv.SystemAccount().NumPendingAllResponses(), nc.Stats().InMsgs
	const reads = 20
	for range reads {
		if _, err := leader.Last(ctx, "log.a"); err != nil {
			t.Fatal(err)
		}
	}
	// The broker has taken in all the client sent, and the client all that was on its way.
	if err := nc.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if left := srv.SystemAccount().NumPendingAllResponses() - kept; left != 0 {
		t.Errorf("the broker keeps the way back of %d questions of %d, each of them answered", left, reads)
	}
	if n := nc.Stats().InMsgs - came; n != reads {
		t.Errorf("%d messages came in for %d questions, want one each", n, reads)
	}
}

// EVERY MEMBER SERVES EACH OF THEM ([jsapi.ServeEveryAnswer]), so none is put where only the first
// answer comes back. AND WHERE NO MEMBER DOES, all of them go there and are answered as ever: a
// leaf's member that is starting, or runs a build from before this, says that nobody serves it.
//
// Mutation: leave a question out of the ones served; or take "nobody serves it" for an answer.
func TestEveryQuestionOfALeaderIsServedWithEveryAnswer(t *testing.T) {
	t.Parallel()
	for name, serves := range map[string]bool{"a member of this build": true, "a member of another": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, nc, js := domainBroker(t)
			if serves {
				if err := jsapi.ServeEveryAnswer(srv); err != nil {
					t.Fatal(err)
				}
			}
			var first counted
			if _, err := nc.Subscribe(api+">", func(m *nats.Msg) { first.add(m.Subject, api) }); err != nil {
				t.Fatal(err)
			}
			asksTheLeader(t, js)
			if err := nc.Flush(); err != nil {
				t.Fatal(err)
			}
			want := asked
			if serves {
				want = nil
			}
			if got := first.each(); !maps.Equal(got, want) {
				t.Errorf("the questions put where the first answer counts = %v, want %v", got, want)
			}
		})
	}
}

// accounts binds a connection to the account it names as its user, and refuses one that names none.
type accounts struct{ srv *server.Server }

func (a *accounts) Check(c server.ClientAuthentication) bool {
	acc, err := a.srv.LookupAccount(c.GetOpts().Username)
	if err != nil {
		return false
	}
	c.RegisterUser(&server.User{Username: acc.Name, Account: acc})
	return true
}

// NOBODY GETS THERE WHO COULDN'T ASK THE API ITSELF: the subjects are the global account's alone,
// which is the one that JetStream serves. A connection of the server's own system account, or of
// another one, finds nobody there.
//
// Mutation: import the questions into every account the server has.
func TestOnlyWhoReachesTheAPIReachesEveryAnswer(t *testing.T) {
	t.Parallel()
	auth := &accounts{}
	srv, err := server.NewServer(&server.Options{ServerName: "jsapi-reach-test", JetStream: true, JetStreamDomain: jsapi.Domain,
		DontListen: true, StoreDir: brokertest.TempDir(t), JetStreamMaxStore: brokertest.StoreMaxBytes,
		CustomClientAuthentication: auth})
	if err != nil {
		t.Fatal(err)
	}
	auth.srv = srv
	go srv.Start()
	if !srv.ReadyForConnections(30 * time.Second) {
		srv.Shutdown()
		t.Fatal("the broker did not become ready")
	}
	t.Cleanup(func() { stopIdle(srv) })
	const other = "OTHER"
	srv.LookupOrRegisterAccount(other)
	if err := jsapi.ServeEveryAnswer(srv); err != nil {
		t.Fatal(err)
	}
	for account, reaches := range map[string]bool{
		server.DEFAULT_GLOBAL_ACCOUNT: true, srv.SystemAccount().Name: false, other: false,
	} {
		nc, err := nats.Connect("", nats.InProcessServer(srv), nats.UserInfo(account, ""))
		if err != nil {
			t.Fatalf("connect to account %s: %v", account, err)
		}
		t.Cleanup(nc.Close)
		_, err = nc.Request(every+"STREAM.NAMES", nil, 10*time.Second)
		if reaches && err != nil || !reaches && !errors.Is(err, nats.ErrNoResponders) {
			t.Errorf("a connection of account %s asks there: %v; want it answered %t", account, err, reaches)
		}
	}
}
