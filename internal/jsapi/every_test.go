package jsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// refusals are the two ways in which a member says that it knows no leader of a question's group: an
// error, and, asked for a stream's info, a reading of its own that names none.
func refusals(t *testing.T) (byError, byInfo []byte) {
	t.Helper()
	byError, err := json.Marshal(server.ApiResponse{Error: server.NewJSClusterNotAvailError()})
	if err != nil {
		t.Fatal(err)
	}
	byInfo, err = json.Marshal(jetstream.StreamInfo{Cluster: &jetstream.ClusterInfo{}, State: jetstream.StreamState{LastSeq: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return byError, byInfo
}

// refusing is a client of a broker whose member refuses every question of a leader on the API's own
// subject, as one does whose copy stopped while it led, and counts them. every, where it isn't nil,
// is told of each question put where all answers come back, and answers it.
func refusing(t *testing.T, infoToo bool, everyAnswer func(*nats.Msg)) (*nats.Conn, jetstream.JetStream, *counted) {
	t.Helper()
	srv, err := server.NewServer(&server.Options{ServerName: "jsapi-refusing-test", DontListen: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
	if !srv.ReadyForConnections(30 * time.Second) {
		t.Fatal("the broker did not become ready")
	}
	connect := func() *nats.Conn {
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		return nc
	}
	members, own := connect(), "$JS."+jsapi.Domain+".API."
	byError, byInfo := refusals(t)
	var first counted
	if _, err := members.Subscribe(own+">", func(m *nats.Msg) {
		first.add(m.Subject, own)
		if infoToo && strings.HasPrefix(m.Subject, own+"STREAM.INFO.") {
			_ = m.Respond(byInfo)
			return
		}
		_ = m.Respond(byError)
	}); err != nil {
		t.Fatal(err)
	}
	if everyAnswer != nil {
		if _, err := members.Subscribe(every+">", everyAnswer); err != nil {
			t.Fatal(err)
		}
	}
	if err := members.Flush(); err != nil {
		t.Fatal(err)
	}
	nc := connect()
	js, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	return nc, js, &first
}

// THE LEADER'S ANSWER IS HEARD PAST A REFUSAL, to every question this package puts to a leader: a member
// that wrongly knows none answers on the API's own subject, by an error or by an info that names none,
// and the question goes on where each member's answer comes back. Two refuse it there as well before the
// leader answers. None is put on either subject twice for it, and nothing listens on once it is answered.
//
// Mutation: take a refusal of either kind for the answer; leave a question out of what is served so; or
// keep listening.
func TestTheLeadersAnswerIsHeardPastARefusal(t *testing.T) {
	t.Parallel()
	for name, infoToo := range map[string]bool{"by an error": false, "by an info that names no leader": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, leads, _ := domainBroker(t)
			byError, byInfo := refusals(t)
			var put counted
			nc, js, first := refusing(t, infoToo, func(m *nats.Msg) {
				put.add(m.Subject, every)
				refusal := byError
				if infoToo && strings.HasPrefix(m.Subject, every+"STREAM.INFO.") {
					refusal = byInfo
				}
				_, _ = m.Respond(refusal), m.Respond(refusal)
				answer, err := leads.Request(api+strings.TrimPrefix(m.Subject, every), m.Data, 10*time.Second)
				if err != nil {
					t.Errorf("have the leader answer %s: %v", m.Subject, err)
					return
				}
				_ = m.Respond(answer.Data)
			})
			listening := nc.NumSubscriptions()
			asksTheLeader(t, js)
			if got := first.each(); !maps.Equal(got, asked) {
				t.Errorf("the questions put on the API's own subject = %v, want %v", got, asked)
			}
			if got := put.each(); !maps.Equal(got, asked) {
				t.Errorf("the questions put where every answer comes back = %v, want %v", got, asked)
			}
			// The client's own inbox for its answers is one more at most.
			if left := nc.NumSubscriptions(); left > listening+1 {
				t.Errorf("%d subscriptions are left, of %d before the questions", left, listening)
			}
		})
	}
}

// WHERE NOBODY SERVES EVERY ANSWER, A REFUSAL STANDS as it did: across the link to a member that is
// starting, or runs a build from before this, a question is refused for want of a leader until its
// asker's time is up, and never waits for an answer there.
//
// Mutation: take "nobody serves it" for the answer.
func TestWhereNobodyServesEveryAnswerARefusalStands(t *testing.T) {
	t.Parallel()
	_, js, first := refusing(t, false, nil)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), jsprovision.ReAsk+jsprovision.ReAsk/2)
	defer cancel()
	if _, err := leader.Last(ctx, "log.a"); !jsprovision.Leaderless(err) {
		t.Errorf("a question that every member refuses = %v, want it said that there is no leader", err)
	}
	if n := first.each()["STREAM.MSG.GET"]; n != 2 {
		t.Errorf("it was asked %d times in a second and a half, want at once and a second later", n)
	}
}

// wire is a broker's connection to a client that counts what the client subscribes to on it.
type wire struct {
	net.Conn
	subscribed *atomic.Int64
}

func (w wire) Write(sent []byte) (int, error) {
	// Only a line that begins so: an UNSUB doesn't, nor a reply's random token that ends in SUB.
	lines := append([]byte("\r\n"), sent...)
	w.subscribed.Add(int64(bytes.Count(lines, []byte("\r\nSUB "))))
	return w.Conn.Write(sent)
}

type wired struct {
	srv        *server.Server
	subscribed atomic.Int64
}

func (w *wired) InProcessConn() (net.Conn, error) {
	conn, err := w.srv.InProcessConn()
	return wire{conn, &w.subscribed}, err
}

// A QUESTION THAT IS ANSWERED COSTS WHAT IT DID before a member served every answer: it is put on the
// API's own subject alone, brings one message in, subscribes to nothing, which every linked leaf would
// hear of, and leaves the broker no way back to keep, though the client has asked something else before
// and listens on its shared inbox from then on.
//
// Mutation: ask first where every answer comes back; or on a subscription of the question's own.
func TestAnAnsweredQuestionCostsWhatItDid(t *testing.T) {
	t.Parallel()
	srv, _, _ := domainBroker(t)
	if err := jsapi.ServeEveryAnswer(srv); err != nil {
		t.Fatal(err)
	}
	through := &wired{srv: srv}
	nc, err := nats.Connect("", nats.InProcessServer(through))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(t.Context(), "log.d", nil); err != nil {
		t.Fatal(err)
	}
	listener, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.Close)
	elsewhere, err := listener.SubscribeSync(every + ">")
	if err == nil {
		err = listener.Flush()
	}
	if err != nil {
		t.Fatal(err)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	kept, came, subscribed := srv.SystemAccount().NumPendingAllResponses(), nc.Stats().InMsgs, through.subscribed.Load()
	if subscribed == 0 {
		t.Fatal("premise: the client's shared inbox was not seen on the wire")
	}
	const reads = 20
	for range reads {
		if _, err := leader.Last(ctx, "log.a"); err != nil {
			t.Fatal(err)
		}
	}
	// The broker has taken in all the client sent, and each of them all that was on its way.
	if err := errors.Join(nc.FlushWithContext(ctx), listener.FlushWithContext(ctx)); err != nil {
		t.Fatal(err)
	}
	// The broker forgets a way back only after it has delivered the answer, which no flush waits for.
	left := func() int { return srv.SystemAccount().NumPendingAllResponses() - kept }
	for left() > 0 && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(time.Millisecond): //fixedwait:liveness
		}
	}
	if n := left(); n > 0 {
		t.Errorf("the broker keeps the way back of %d questions of %d, each of them answered", n, reads)
	}
	if n := nc.Stats().InMsgs - came; n != reads {
		t.Errorf("%d messages came in for %d questions, want one each", n, reads)
	}
	if n := through.subscribed.Load() - subscribed; n != 0 {
		t.Errorf("the client subscribed %d times for %d questions, want never", n, reads)
	}
	if n, _, err := elsewhere.Pending(); err != nil || n != 0 {
		t.Errorf("%d questions were put where every answer comes back, %v; want none", n, err)
	}
}

// A QUESTION THAT WAITS HOLDS LITTLE: while a stream has no leader every one of a node's readers listens
// for one at once, for up to half a minute. NOT PARALLEL, since what is measured is the test binary's heap.
//
// Mutation: listen as Conn.SubscribeSync does, with room for 64 Ki messages made ahead.
func TestQuestionsThatWaitHoldLittle(t *testing.T) {
	const reads, most = 100, 16 << 20 // Of half a MiB each, they would hold fifty.
	waiting := make(chan struct{}, 1<<10)
	byError, _ := refusals(t)
	_, js, _ := refusing(t, false, func(m *nats.Msg) { _ = m.Respond(byError); waiting <- struct{}{} })
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	held := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := held()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reading sync.WaitGroup
	for range reads {
		reading.Go(func() {
			if _, err := leader.Last(ctx, "log.a"); !errors.Is(err, context.Canceled) {
				t.Errorf("a read that nobody answered = %v, want its caller's ending", err)
			}
		})
	}
	for range reads {
		<-waiting
	}
	if grown := held() - before; grown > most {
		t.Errorf("%d questions that wait hold %d KiB, want %d at most", reads, grown>>10, most>>10)
	}
	cancel()
	reading.Wait()
}

// EVERY MEMBER SERVES EACH OF THEM ([jsapi.ServeEveryAnswer]): a question that is refused is put there
// next, and one left out would be refused for good.
//
// Mutation: leave a question out of the ones served.
func TestEveryQuestionOfALeaderIsServedWithEveryAnswer(t *testing.T) {
	t.Parallel()
	srv, nc, js := domainBroker(t)
	if err := jsapi.ServeEveryAnswer(srv); err != nil {
		t.Fatal(err)
	}
	questions, err := nc.SubscribeSync(api + ">")
	if err != nil {
		t.Fatal(err)
	}
	asksTheLeader(t, js)
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	n, _, err := questions.Pending()
	if err != nil || n != len(asked) {
		t.Fatalf("%d questions were heard, %v; want %d", n, err, len(asked))
	}
	for range n {
		question, err := questions.NextMsg(time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := nc.Request(every+strings.TrimPrefix(question.Subject, api), question.Data, time.Minute); err != nil {
			t.Errorf("%s put where every answer comes back: %v, want it answered", question.Subject, err)
		}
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
