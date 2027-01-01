package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// leaderReadsToken is what accountQueue's broker requires: the dial refuses an
// external server that authenticates nobody, and jsapitest's interception
// signs in with it too.
const leaderReadsToken = "leader-reads"

// accountNode and accountProcess are whose queue an [accountQueue] is.
const accountNode, accountProcess = "account.node", "account-process"

// accountQueue is a queue dialled to a broker of its own with JetStream and no
// domain — an external cluster's shape, read through the account's API — with
// one domain log provisioned, so [jsapitest] can stand between the queue's
// reads and the broker.
func accountQueue(t *testing.T, spec DomainStream) (*server.Server, *Queue) {
	t.Helper()
	ns := accountBroker(t)
	q, err := Open(t.Context(), Config{URL: ns.ClientURL(), Token: leaderReadsToken,
		ServerName: accountNode, Process: accountProcess})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	return ns, q
}

// accountBroker is [accountQueue]'s broker: JetStream with no domain, holding
// a message to the transport, and requiring leaderReadsToken, as change has it.
func accountBroker(t *testing.T, change ...func(*server.Options)) *server.Server {
	t.Helper()
	opts := &server.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true,
		JetStream: true, StoreDir: brokertest.TempDir(t),
		JetStreamMaxStore: brokertest.StoreMaxBytes,
		MaxPayload:        int32(queue.MaxPayloadBytes),
		// An external server authenticates somebody, or the dial refuses it.
		Authorization: leaderReadsToken,
	}
	for _, set := range change {
		set(opts)
	}
	ns, err := server.NewServer(opts)
	if err != nil {
		t.Fatalf("configure the broker: %v", err)
	}
	go ns.Start()
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	if !ns.ReadyForConnections(30 * time.Second) {
		t.Fatal("the broker never became ready")
	}
	return ns
}

// THE APPLIER'S PENDING COUNT ASKS THE BROKER NOTHING.
//
// The applier asks it at least once per committed run, per domain, per data
// node. A consumer info is answered only by the consumer's leader, once its
// main API queue is empty, and a member still believing in a lost leader drops
// it silently: a wait on the commit path. Every delivered record carries the
// count in its metadata, so the answer is what the pull holds: the newest
// delivery's count of what follows it, plus what it delivered that no fetch
// has taken. Each count is checked against the consumer infos the broker
// held, never the clock.
//
// Mutation: answer the count with a consumer info, and the broker holds one.
func TestTheApplierPendingCountAsksTheBrokerNothing(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	log, err := q.DomainLog(t.Context(), probeDomain().Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	cons, err := q.DomainConsumer(t.Context(), probeDomain().Name, "node-a", 0)
	if err != nil {
		t.Fatalf("open the consumer: %v", err)
	}
	t.Cleanup(cons.Close)
	const subject = "crewlet.probe.log.task.a"
	appendN(t, log, subject, 5)
	// THE CASE WAITS FOR THE CONSUMER TO COUNT ALL FIVE BEFORE THE FETCH: the
	// server acknowledges an append before it tells the stream's consumers, so
	// a fetch made as the appends return can carry a count short of them, and
	// the case holds Pending exact. Its info is asked here, before it is held.
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, err := consumerInfo(t, cons)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		if info.NumPending == 5 {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the consumer counts %d of the five appended records pending", info.NumPending)
		}
		// LIVENESS: paces a poll of the broker's own count, which decides;
		// a broker that never counts the five fails at the deadline above.
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
	held := jsapitest.Hold(t, ns, jsapitest.ConsumerInfo(probeDomain().Name, cons.Name()), nats.Token(leaderReadsToken))

	pending := func(want uint64) {
		t.Helper()
		got, err := cons.Pending(context.Background())
		if n := held.Count(); n != 0 {
			t.Errorf("Pending sent the broker %d consumer info(s): a count the pull "+
				"already holds was asked of the broker", n)
		}
		if err != nil || got != want {
			t.Fatalf("Pending = (%d, %v), want (%d, nil)", got, err, want)
		}
	}
	// A RUN PART-FETCHED: two of the five delivered, and the second's own
	// metadata counts the three behind it.
	if got, err := cons.Fetch(t.Context(), 2, 0, 30*time.Second); err != nil || len(got) != 2 {
		t.Fatalf("Fetch(2) = (%d records, %v), want 2", len(got), err)
	}
	pending(3)
	// The rest, under a request that goes on standing for its wait.
	if got, err := cons.Fetch(t.Context(), 16, 0, 30*time.Second); err != nil || len(got) != 3 {
		t.Fatalf("Fetch(16) = (%d records, %v), want the 3 behind the first", len(got), err)
	}
	pending(0)
	// WHAT THE STANDING REQUEST DELIVERS AND NO FETCH HAS TAKEN is still to
	// come for the applier: held in the pull, it is counted.
	appendN(t, log, subject, 2)
	deadline = time.Now().Add(10 * time.Second)
	for {
		got, err := cons.Pending(context.Background())
		if err != nil {
			t.Fatalf("Pending: %v", err)
		}
		if got == 2 {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("Pending = %d with two records delivered into the pull and "+
				"not taken, want 2", got)
		}
		// LIVENESS: paces a poll of the count, which decides; a pull that
		// never counts what it holds fails at the deadline above.
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}

	// AN APPLIER'S RUNS: a fetch and a count each, as nextRun asks them.
	for run := range 32 {
		appendN(t, log, subject, 3)
		got, err := cons.Fetch(t.Context(), 64, 0, 30*time.Second)
		if err != nil || len(got) == 0 {
			t.Fatalf("run %d: Fetch = (%d records, %v)", run, len(got), err)
		}
		for _, msg := range got {
			if err := msg.Ack(); err != nil {
				t.Fatalf("run %d: ack: %v", run, err)
			}
		}
		if _, err := cons.Pending(context.Background()); err != nil {
			t.Fatalf("run %d: Pending: %v", run, err)
		}
	}
	if n := held.Count(); n != 0 {
		t.Errorf("the applier's counts sent %d consumer infos to the broker, want none", n)
	}
}

// A PULL THAT HAS DELIVERED NOTHING COUNTS NOTHING, and says so rather than
// answering zero: zero is the answer that closes the applier's run as LEVEL
// with the log, which only a delivery's own count can say.
func TestAPendingCountBeforeAnyDeliveryIsUnknown(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	cons, err := q.DomainConsumer(t.Context(), probeDomain().Name, "node-a", 0)
	if err != nil {
		t.Fatalf("open the consumer: %v", err)
	}
	t.Cleanup(cons.Close)
	held := jsapitest.Hold(t, ns, jsapitest.ConsumerInfo(probeDomain().Name, cons.Name()), nats.Token(leaderReadsToken))
	if got, err := cons.Pending(context.Background()); err == nil {
		t.Errorf("Pending before any fetch = (%d, nil), want an error: nothing "+
			"has counted what follows", got)
	}
	// A PULL THAT STANDS AND HAS DELIVERED NOTHING counts nothing either.
	if got, err := cons.Fetch(t.Context(), 4, 0, 50*time.Millisecond); err != nil || len(got) != 0 {
		t.Fatalf("Fetch on an empty log = (%d records, %v), want none", len(got), err)
	}
	if got, err := cons.Pending(context.Background()); err == nil {
		t.Errorf("Pending after a fetch that delivered nothing = (%d, nil), want "+
			"an error: nothing has counted what follows", got)
	}
	if n := held.Count(); n != 0 {
		t.Errorf("an unknown count sent %d consumer infos to the broker, want none", n)
	}
}

// A GROUP'S ACKNOWLEDGEMENT FLOOR A MEMBER DROPS IS ASKED AGAIN.
//
// The trim's feed term reads it on the trim tick, which carries no deadline,
// and only the consumer's leader answers: one dropped request would wait out
// the client's five seconds and block the trim for the tick. A group never
// opened is still answered at once, and asked ONCE: with the read term an
// hour the hedge's own re-ask is out of reach, so a second request, counted
// where the broker receives them, is one asked after the answer came.
//
// Mutation: settle a not-found as the provisioning read-backs do, and it is
// asked after its answer; read it as silence, and it is asked to its bound.
func TestAGroupAckFloorAMemberDropsIsAskedAgain(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	log, err := q.DomainLog(t.Context(), probeDomain().Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	group, _, err := log.Group(t.Context(), "feed", 0)
	if err != nil {
		t.Fatalf("open the group: %v", err)
	}
	if err := group.Stop(); err != nil {
		t.Fatalf("stop the group: %v", err)
	}
	held := jsapitest.DropFirst(t, ns,
		jsapitest.ConsumerInfo(probeDomain().Name, domainGroupName(probeDomain().Name, "feed")), 1,
		nats.Token(leaderReadsToken))

	timing := q.provisioning()
	ctx, cancel := context.WithTimeout(t.Context(), 3*(timing.ReadTerm+timing.ReAsk))
	defer cancel()
	if _, exists, err := log.GroupAckFloor(ctx, "feed"); err != nil || !exists {
		t.Fatalf("GroupAckFloor behind one dropped read = (exists %v, %v): a read "+
			"the broker dropped once was not asked again", exists, err)
	}
	if got := held.Count(); got != 1 {
		t.Errorf("the broker dropped %d reads, want the 1 it was told to", got)
	}

	// THE READ TERM AN HOUR, set while nothing else uses the queue: the
	// first half is done, and its reads have returned.
	timing.ReadTerm = time.Hour
	q.timing = timing
	asked := apiRequests(t, q, jsapitest.ConsumerInfo(probeDomain().Name,
		domainGroupName(probeDomain().Name, "never")))
	if floor, exists, err := log.GroupAckFloor(t.Context(), "never"); err != nil || exists || floor != 0 {
		t.Errorf("a group never opened = (%d, %v, %v), want (0, false, nil)", floor, exists, err)
	}
	if n := len(asked()); n != 1 {
		t.Errorf("a group never opened was asked about %d times, want once: an answer "+
			"was asked again as if nobody had given it", n)
	}
}

// apiRequests listens for the requests q sends on the broker's API subjects
// matching subject from here on, and returns the subjects of those sent so
// far, in the order the broker read them.
//
// It listens on the queue's own connection, which the broker reads in order:
// a flush is answered only once the broker has handed this connection a copy
// of every request sent before it, so the result is final for those however
// late the runner delivers them.
func apiRequests(t *testing.T, q *Queue, subject string) func() []string {
	t.Helper()
	copies := make(chan *nats.Msg, 64)
	sub, err := q.nc.ChanSubscribe(subject, copies)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := q.nc.Flush(); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	var seen []string
	return func() []string {
		t.Helper()
		if err := q.nc.Flush(); err != nil {
			t.Fatalf("flush the requests on %s: %v", subject, err)
		}
		for {
			select {
			case msg := <-copies:
				seen = append(seen, msg.Subject)
			default:
				if dropped, err := sub.Dropped(); err != nil || dropped > 0 {
					t.Fatalf("the requests on %s overflowed their listener (%d dropped, %v)",
						subject, dropped, err)
				}
				return slices.Clone(seen)
			}
		}
	}
}

// A SUBSCRIPTION LISTING'S PAGES A MEMBER DROPS ARE ASKED AGAIN FOR AS LONG
// AS ITS CALLER WAITS.
//
// Only the metadata leader answers either listing, and a member believing in
// a lost leader drops a page silently. A names page is asked again a read term
// and a re-ask after it was sent; a consumers page is given the metadata
// leader's four-second wait beside the read term, the client's whole default:
// a caller whose deadline outlasts that and a re-ask has it asked again, and a
// deadline-less one (the mailbox sweep) asks it once. The first and third
// cases, about the clock, run in a synctest bubble ([inBubble]) as the metadata
// leader ([listerOn]), reading each request's instant and deadline
// ([armedWaits]); the second stays on the broker ([jsapitest]).
func TestASubscriptionListingAMemberDropsIsAskedAgain(t *testing.T) {
	t.Parallel()
	// listing is a queue holding one subscription, and the stream it is on.
	listing := func(t *testing.T) (*server.Server, *Queue, string) {
		t.Helper()
		ns, q := accountQueue(t, probeDomain())
		if _, err := q.EnsureSubscription(t.Context(), "dropped.alpha", "grp"); err != nil {
			t.Fatalf("EnsureSubscription: %v", err)
		}
		stream, err := q.streamFor(t.Context(), "dropped.alpha")
		if err != nil {
			t.Fatal(err)
		}
		return ns, q, stream
	}
	want := queue.Subscription{Topic: "dropped.alpha", Group: "grp"}

	t.Run("a caller with a deadline past a consumers page and a re-ask", func(t *testing.T) {
		t.Parallel()
		_, q, stream := listing(t)
		names, consumers := jsapitest.StreamNames(), jsapitest.ConsumerList(stream)
		// A MEMBER THAT DROPS EACH PAGE'S FIRST REQUEST, held until its
		// context ends, in front of a leader that answers the next.
		// Mutation: re-ask a page a second late, give the consumers page the
		// read term alone, abandon a request at its term or hold the caller's
		// deadline to the client's default, and a request is asked at the
		// wrong instant or carries the wrong deadline.
		pages := map[string][]byte{names: streamNamesPage(t, stream), consumers: consumersPage(t, q, stream)}
		sent := map[string]*atomic.Int32{names: new(atomic.Int32), consumers: new(atomic.Int32)}
		var asked armedWaits
		lister := listerOn(q, func(ctx context.Context, subject string) (*nats.Msg, error) {
			page, ok := pages[subject]
			if !ok {
				return nil, fmt.Errorf("the listing asked %s, which is none of its pages", subject)
			}
			if !asked.note(ctx, subject) {
				return nil, fmt.Errorf("the page on %s was asked with no deadline", subject)
			}
			if sent[subject].Add(1) == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return &nats.Msg{Subject: subject, Data: page}, nil
		})
		// A DEADLINE PAST BOTH RE-ASKS: a names page is asked again a read
		// term and a re-ask after it was sent, and a consumers page the
		// metadata leader's four-second wait later besides.
		namesAgain := jsprovision.ReadTerm + jsprovision.ReAsk
		consumersAgain := jsprovision.ReadTerm + 4*time.Second + jsprovision.ReAsk
		budget := 3*(jsprovision.ReadTerm+jsprovision.ReAsk) + 4*time.Second
		inBubble(t, func(t *testing.T) {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			got, err := lister.ListSubscriptions(ctx, "dropped.>")
			ended := time.Now()
			if err != nil {
				t.Fatalf("a listing whose pages a member dropped once failed rather than "+
					"asking again: %v", err)
			}
			if len(got) != 1 || got[0] != want {
				t.Errorf("listed %v, want [%v]", got, want)
			}
			// Exported fields, so a failure prints the durations as durations.
			type request struct {
				Page         string
				At, Deadline time.Duration
			}
			var requests []request
			for _, w := range asked.all() {
				requests = append(requests, request{w.what, w.at.Sub(start), w.deadline.Sub(start)})
			}
			wantRequests := []request{
				{names, 0, budget},
				{names, namesAgain, budget},
				{consumers, namesAgain, budget},
				{consumers, namesAgain + consumersAgain, budget},
			}
			if !slices.Equal(requests, wantRequests) {
				t.Errorf("the listing asked %+v, want %+v: each page asked again once its "+
					"term and a re-ask had passed, every request carrying the caller's "+
					"deadline", requests, wantRequests)
			}
			if took := ended.Sub(start); took != namesAgain+consumersAgain {
				t.Errorf("the listing ended %v in, want %v, when its consumers page was "+
					"answered", took, namesAgain+consumersAgain)
			}
		})
	})

	t.Run("no deadline: a names page dropped is asked again", func(t *testing.T) {
		t.Parallel()
		ns, q, _ := listing(t)
		names := jsapitest.DropFirst(t, ns, jsapitest.StreamNames(), 1, nats.Token(leaderReadsToken))
		got, err := q.ListSubscriptions(context.Background(), "dropped.>")
		if err != nil {
			t.Fatalf("a deadline-less listing whose names page the broker dropped once "+
				"failed rather than asking again: %v", err)
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("listed %v, want [%v]", got, want)
		}
		if n := names.Count(); n != 1 {
			t.Errorf("the broker held %d stream-name pages, want the 1 it dropped", n)
		}
	})

	t.Run("no deadline: a consumers page is asked once, inside the client's default", func(t *testing.T) {
		t.Parallel()
		_, q, stream := listing(t)
		names, consumers := jsapitest.StreamNames(), jsapitest.ConsumerList(stream)
		namesPage := streamNamesPage(t, stream)
		// THE CASE IS THE METADATA LEADER: the names page answered at once,
		// naming the subscription's stream, and its consumers page never.
		// Mutation: give a page more than the client's default (half a read
		// term past it, or the lookup ceiling), let a request outlive its
		// context, or read silence as anything but the broker unavailable.
		var asked armedWaits
		lister := listerOn(q, func(ctx context.Context, subject string) (*nats.Msg, error) {
			if !asked.note(ctx, subject) {
				return nil, fmt.Errorf("the page on %s was asked with no deadline", subject)
			}
			switch subject {
			case names:
				return &nats.Msg{Subject: subject, Data: namesPage}, nil
			case consumers:
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("the listing asked %s, which is none of its pages", subject)
		})
		bound := q.js.Options().DefaultTimeout
		inBubble(t, func(t *testing.T) {
			got, err := lister.ListSubscriptions(context.Background(), "dropped.>")
			ended := time.Now()
			if !errors.Is(err, queue.ErrUnavailable) {
				t.Fatalf("a deadline-less listing whose consumers page nobody answered = (%v, %v), "+
					"want the broker unavailable", got, err)
			}
			pages := asked.all()
			if len(pages) != 2 || pages[0].what != names || pages[1].what != consumers {
				t.Fatalf("the listing asked %v, want its names page and then its consumers page, "+
					"once each inside the client's %v: a consumers page's term is the metadata "+
					"leader's four-second wait beside the read term, which is the whole of that "+
					"default", pages, bound)
			}
			for _, p := range pages {
				if armed := p.deadline.Sub(p.at); armed != bound {
					t.Errorf("%v: given %v, want the client's %v default", p, armed, bound)
				}
			}
			if !ended.Equal(pages[1].deadline) {
				t.Errorf("the listing ended %v after its consumers page was asked, want at that "+
					"page's deadline, %v after", ended.Sub(pages[1].at), bound)
			}
		})
	})
}

// answeringJS is a JetStream client that ANSWERS the requests a listing or a
// stream's leader's reader puts on it ([jsapi.Meta]'s seam) with answer, and has
// no connection, so a request put anywhere else fails. A case can then be the
// leader inside a synctest bubble, which no broker's reply can enter: the
// connection's reader hands it in from outside. It embeds the interface because
// either asks only Options and Conn of the client it is built over.
type answeringJS struct {
	jetstream.JetStream
	opts   jetstream.JetStreamOptions
	answer func(ctx context.Context, subject string) (*nats.Msg, error)
}

func (f *answeringJS) Options() jetstream.JetStreamOptions { return f.opts }

// Conn is no connection.
func (f *answeringJS) Conn() *nats.Conn { return nil }

// RequestWithContext is a request put on the client, which answer answers.
func (f *answeringJS) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	return f.answer(ctx, subject)
}

// listerOn is a queue over q's own connection — up, so a page nobody answers
// is the broker unavailable — whose listings put their pages on a client that
// answer answers ([answeringJS]).
func listerOn(q *Queue, answer func(ctx context.Context, subject string) (*nats.Msg, error)) *Queue {
	return &Queue{log: q.log, nc: q.nc, js: &answeringJS{opts: q.js.Options(), answer: answer}}
}

// streamNamesPage is the metadata leader's answer to a stream names listing
// that holds one stream, name.
func streamNamesPage(t *testing.T, name string) []byte {
	t.Helper()
	page, err := json.Marshal(server.JSApiStreamNamesResponse{
		ApiResponse: server.ApiResponse{Type: server.JSApiStreamNamesResponseType},
		ApiPaged:    server.ApiPaged{Total: 1, Limit: 1024},
		Streams:     []string{name},
	})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// consumersPage is the broker's own first page of stream's consumers, asked
// on q's connection before a bubble, so that a case inside one answers with
// what the metadata leader answered.
func consumersPage(t *testing.T, q *Queue, stream string) []byte {
	t.Helper()
	req, err := json.Marshal(server.JSApiConsumersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// LIVENESS: the case's own broker answers a page at once; this only ends
	// a wait for one that never does.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	reply, err := q.nc.RequestWithContext(ctx, jsapitest.ConsumerList(stream), req)
	if err != nil {
		t.Fatalf("ask the broker for %s's consumers: %v", stream, err)
	}
	return reply.Data
}

// AN ACCOUNT LIMIT A MEMBER DROPS IS ASKED AGAIN.
//
// Only the metadata leader answers an account's JetStream info, and the state
// logs are sized from it at boot: one request a member dropped was held for
// the client's five seconds, and on a broker whose limit is the only one
// readable the sizing then had no ceiling to hold a log to.
func TestAnAccountLimitAMemberDropsIsAskedAgain(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	held := jsapitest.DropFirst(t, ns, jsapitest.AccountInfo(), 1, nats.Token(leaderReadsToken))

	timing := q.provisioning()
	ctx, cancel := context.WithTimeout(t.Context(), 3*(timing.ReadTerm+timing.ReAsk))
	defer cancel()
	if _, err := q.StreamBudget(ctx); err != nil {
		t.Fatalf("an account limit the broker dropped once was not asked again: %v", err)
	}
	if n := held.Count(); n != 1 {
		t.Errorf("the broker held %d account infos, want the 1 it dropped", n)
	}
}

// A GROUP'S ACKNOWLEDGEMENT FLOOR AND AN ACCOUNT LIMIT NOBODY ANSWERS, FOR A
// CALLER WITH NO DEADLINE (the trim tick; a boot sizing the state logs, which
// a data pod's startup window counts at five seconds), END AT THE CLIENT'S
// OWN DEFAULT: asked at none, two and four seconds, never stretched to the
// lookup ceiling of the reads asked again from the start ([askRead]).
//
// The read runs in a synctest bubble ([inBubble]) against the real broker:
// nobody answers, so every timer is the bubble's, and the three requests are
// counted where the broker holds them, behind a sentinel ([heldBefore]).
//
// Mutation: bound the read by the lookup ceiling, and it asks until the
// ceiling; bound it by a read term, and it gives up after one request.
func TestADeadlineLessReadNobodyAnswersEndsAtTheClientsDefault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		subject string
		read    func(context.Context, *Queue, *DomainLog) error
	}{
		{"a group's acknowledgement floor",
			jsapitest.ConsumerInfo(probeDomain().Name, domainGroupName(probeDomain().Name, "feed")),
			func(ctx context.Context, _ *Queue, log *DomainLog) error {
				_, _, err := log.GroupAckFloor(ctx, "feed")
				return err
			}},
		{"an account limit", jsapitest.AccountInfo(),
			func(ctx context.Context, q *Queue, _ *DomainLog) error {
				_, err := q.budget(ctx, 1, false)
				return err
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ns, q := accountQueue(t, probeDomain())
			// OPENED BEFORE THE BUBBLE: the broker answers the open, and
			// an answer the connection's reader hands to a request made in
			// a bubble is a use of the bubble from outside it.
			log, err := q.DomainLog(t.Context(), probeDomain().Name)
			if err != nil {
				t.Fatalf("open the log: %v", err)
			}
			bound := q.js.Options().DefaultTimeout
			held := jsapitest.Hold(t, ns, c.subject, nats.Token(leaderReadsToken))
			inBubble(t, func(t *testing.T) {
				start := time.Now()
				if err := c.read(context.Background(), q, log); err == nil {
					t.Fatal("a read nobody answered succeeded")
				}
				if took := time.Since(start); took != bound {
					t.Errorf("the read gave up after %v, want its client's %v default",
						took, bound)
				}
			})
			if n := heldBefore(t, q, held, c.subject); n != 3 {
				t.Errorf("the read was asked %d times inside its client's %v, want it "+
					"asked again inside it — at none, two and four seconds", n, bound)
			}
		})
	}
}

// heldBefore is how many reads held was handed before a sentinel q sends on
// subject now: every request q sent on it before, since the broker reads a
// connection in order and hands what it maps to the interception in that
// order, however late the runner delivers them.
func heldBefore(t *testing.T, q *Queue, held *jsapitest.Held, subject string) int {
	t.Helper()
	sentinel := q.nc.NewInbox()
	if err := q.nc.PublishRequest(subject, sentinel, nil); err != nil {
		t.Fatalf("send the sentinel on %s: %v", subject, err)
	}
	// LIVENESS: the sentinel reaches the interception once the reads before
	// it have; this only ends a wait for one that never does.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for {
		r, err := held.Next(ctx)
		if err != nil {
			t.Fatalf("the sentinel sent on %s never reached the interception: %v", subject, err)
		}
		if r.Reply() == sentinel {
			return r.N - 1
		}
	}
}

// A RECORD READ BY ITS POSITION ACROSS A LINK IS GIVEN ITS RECORD'S ARRIVAL,
// and a subject's newest, which a writer waits on, is not.
//
// The reply carries a whole record, base64-encoded, as large as the log's
// largest, and across a link a re-ask sent while the first reply crosses puts
// the record on the link again, ahead of the node's lease renewals. So a read
// by position is presumed lost only once its largest reply could have arrived
// (for this log's mebibyte, past any deadline here), or once the leader answers
// what was asked behind it ([jsprovision.Timing.Crossing]), which it never does
// here. The last-sequence read is on every create's path and must be asked again
// in seconds after an election: it reads headers, after the leader's index, which
// keeps the read term.
func TestARecordReadAcrossALinkIsGivenItsRecordsArrival(t *testing.T) {
	t.Parallel()
	spec := probeDomain()
	spec.MaxMessageBytes = 1 << 20
	ns, q := accountQueue(t, spec)
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	const subject = "crewlet.probe.log.task.a"
	appendN(t, log, subject, 1)
	if want, got := jsapi.Arrival(1<<20, objstore.MiBPace), log.leader.Term()-jsprovision.ReadTerm; got != want {
		t.Fatalf("the log across a link gives a record read %v beyond the read term, want "+
			"its largest message's arrival at the object store's floor, %v", got, want)
	}

	// Past two of the read term's re-asks, and well inside the crossing.
	timing := q.provisioning()
	wait := 2*(timing.ReadTerm+timing.ReAsk) + timing.ReadTerm/2
	for _, c := range []struct {
		name  string
		read  func(context.Context) error
		first string // what it asks first, whose count it is; nothing else is answered either
		asked int
	}{
		{"a record by its position", func(ctx context.Context) error {
			_, _, _, _, err := log.At(ctx, 1)
			return err
		}, jsapitest.MsgGet(spec.Name), 1},
		// AT NONE, TWO AND FOUR SECONDS.
		{"a subject's newest record", func(ctx context.Context) error {
			_, _, err := log.LastSeq(ctx, subject)
			return err
		}, jsapitest.StreamInfo(spec.Name), 3},
	} {
		held := map[string]*jsapitest.Held{}
		for _, subject := range []string{jsapitest.MsgGet(spec.Name), jsapitest.StreamInfo(spec.Name),
			jsapitest.ConsumerCreate(spec.Name)} {
			held[subject] = jsapitest.Hold(t, ns, subject, nats.Token(leaderReadsToken))
		}
		// IN A BUBBLE, so the wait ends at exactly its instant; the broker, outside
		// it, may answer nothing that is asked in one.
		inBubble(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			if err := c.read(ctx); !jsprovision.Unanswered(context.Background(), err) {
				t.Errorf("%s nobody answered ended with %v, not as a read nobody answered", c.name, err)
			}
		})
		// BEHIND ALL THE READ SENT, on every subject: a record's read asks for two
		// infos as well, the second a sixth of a second before its wait ends, and
		// one still on its way would be counted for the read after it.
		// LIVENESS: the fence reaches the interception once they have; this only
		// ends a wait for one that never does.
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		n, err := held[c.first].Fence(ctx, q.nc)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if n != c.asked {
			t.Errorf("%s across a link was asked %d times in %v, want %d", c.name, n, wait, c.asked)
		}
		for _, h := range held {
			h.Release()
		}
	}
}

// A WRITER'S LOOK AT A SUBJECT'S NEWEST RECORD DOES NOT PILE UP WHOLE REPLIES.
//
// The leader answers it with the record, which may be megabytes, and a broker
// slower than the read term builds one for every request: at that cadence to the
// read's ceiling they were more than a server lets wait for one client, and it
// closed the connection under them. So it asks as often as any read while an
// election runs, at once and two and four seconds later, and then no sooner than
// the largest reply is handled, ten seconds on.
//
// Mutation: ask at the read term throughout, and a fourth is asked.
func TestALookAtTheNewestRecordPilesUpNoReplies(t *testing.T) {
	t.Parallel()
	spec := probeDomain()
	spec.MaxMessageBytes = queue.MaxPayloadBytes
	ns, q := accountQueue(t, spec)
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	const subject = "crewlet.probe.log.task.a"
	appendN(t, log, subject, 1)

	held := jsapitest.Hold(t, ns, jsapitest.MsgGet(spec.Name), nats.Token(leaderReadsToken))
	const past = 3*(jsprovision.ReadTerm+jsprovision.ReAsk) + jsprovision.ReadTerm
	ctx, cancel := context.WithTimeout(t.Context(), past)
	defer cancel()
	if _, _, err = log.lastByWord(ctx, subject); !jsprovision.Unanswered(context.Background(), err) {
		t.Fatalf("a look nobody answered said %v, want its silence", err)
	}
	if n := held.Count(); n < 2 || n > 3 {
		t.Errorf("a look nobody answered was asked %d times in %v, want the three an election is "+
			"ridden out by", n, past)
	}
}

// AN INFO NEVER OVERTAKES A RECORD THAT IS ON ITS WAY, which is all a read across a
// link knows a request was dropped by ([jsprovision.Timing.Crossing]). Read in
// nats-server v2.15.4: one queue holds a server's answers in the order they are ready.
// The info here is asked once part of the record's reply has crossed, and answered
// while most of it still waits.
//
// A server that sent its small answers first turns this red, and the reads that lean on
// the order with it. Mutation: ask for the info ahead of the record.
func TestAnInfoNeverOvertakesARecordOnItsWay(t *testing.T) {
	t.Parallel()
	ns := accountBroker(t)
	spec := probeDomain()
	near, err := nats.Connect(ns.ClientURL(), nats.Token(leaderReadsToken))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(near.Close)
	js, err := jetstream.New(near)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: spec.Name, Subjects: spec.Subjects}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(t.Context(), "crewlet.probe.log.task.a", make([]byte, 6<<20)); err != nil {
		t.Fatal(err)
	}

	relay := linktest.SlowEachWay(t, ns.Addr().String(), 4<<20)
	var crossed atomic.Int64
	partly := make(chan struct{})
	relay.Watch(func(c linktest.Crossing) {
		if c.Way != linktest.ToNode {
			return
		}
		if n := crossed.Add(int64(c.Bytes)); n >= 1<<20 && n-int64(c.Bytes) < 1<<20 {
			close(partly)
		}
	})
	far, err := nats.Connect("nats://"+relay.Addr(), nats.Token(leaderReadsToken))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(far.Close)
	heard := make(chan *nats.Msg, 2)
	inbox := far.NewInbox()
	if _, err := far.ChanSubscribe(inbox+".*", heard); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := far.PublishRequest(jsapitest.MsgGet(spec.Name), inbox+".record", []byte(`{"seq":1}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-partly:
	case <-ctx.Done():
		t.Fatal("no part of the record's reply ever crossed")
	}
	if err := far.PublishRequest(jsapitest.StreamInfo(spec.Name), inbox+".info", nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"record", "info"} {
		select {
		case msg := <-heard:
			if got := strings.TrimPrefix(msg.Subject, inbox+"."); got != want {
				t.Fatalf("the %s was heard where the %s was due: a server's answers no longer keep "+
					"the order they are ready in", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("the %s was never heard", want)
		}
	}
}

// A RECORD CROSSING SLOWLY IS NOT ASKED FOR TWICE, though the leader was asked something
// behind it meanwhile: that answer waits behind the record's. The order is held by
// signals: the question reaches the leader once part of the record has crossed, and the
// rest crosses once it has. A leader still building the record would answer the question
// first, and be asked again as it should ([jsprovision.Timing.Crossing]).
//
// Mutation: presume the request lost once the question is asked, not answered, and the
// record is built and carried a second time.
func TestARecordCrossingSlowlyIsNotAskedForTwice(t *testing.T) {
	t.Parallel()
	ns, near := accountQueue(t, slowlyRead())
	log, err := near.DomainLog(t.Context(), slowlyRead().Name)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 1<<20-1<<10)
	if _, _, err := log.Append(t.Context(), "crewlet.probe.log.task.a", "", nil, body); err != nil {
		t.Fatal(err)
	}
	spy, err := nats.Connect(ns.ClientURL(), nats.Token(leaderReadsToken))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(spy.Close)

	relay := linktest.SlowEachWay(t, ns.Addr().String(), 200<<10)
	q, err := Open(t.Context(), Config{URL: "nats://" + relay.Addr(), Token: leaderReadsToken})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	if log, err = q.DomainLog(t.Context(), slowlyRead().Name); err != nil {
		t.Fatal(err)
	}
	var records atomic.Int32
	if _, err := spy.Subscribe(jsapitest.MsgGet(slowlyRead().Name), func(*nats.Msg) { records.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := spy.Flush(); err != nil {
		t.Fatal(err)
	}
	questions := jsapitest.Hold(t, ns, jsapitest.StreamInfo(slowlyRead().Name), nats.Token(leaderReadsToken))
	var crossed atomic.Int64
	partly, asked := make(chan struct{}), make(chan struct{})
	ended := t.Context().Done()
	relay.Watch(func(c linktest.Crossing) {
		const part = 256 << 10 // of a reply of 1.4 MB, and more than all else that crosses
		if c.Way != linktest.ToNode {
			return
		}
		n := crossed.Add(int64(c.Bytes))
		if n >= part && n-int64(c.Bytes) < part {
			close(partly)
		}
		if n >= part {
			select {
			case <-asked:
			case <-ended:
			}
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type read struct {
		bytes int
		held  bool
		err   error
	}
	heard := make(chan read, 1)
	go func() {
		_, got, _, held, err := log.At(ctx, 1)
		heard <- read{len(got), held, err}
	}()
	question, err := questions.Next(ctx)
	if err != nil {
		t.Fatalf("the leader was asked nothing behind the record, so nothing here is put to the test: %v", err)
	}
	select {
	case <-partly:
	case <-ctx.Done():
		t.Fatal("no part of the record's reply ever crossed")
	}
	if err := question.Pass(); err != nil {
		t.Fatal(err)
	}
	close(asked)
	if got := <-heard; got.err != nil || !got.held || got.bytes != len(body) {
		t.Fatalf("the record read (%d bytes, %v, %v), want its %d", got.bytes, got.held, got.err, len(body))
	}
	if err := spy.Flush(); err != nil {
		t.Fatal(err)
	}
	if n := records.Load(); n != 1 {
		t.Errorf("a record on its way was asked for %d times, want once (its reader's connection was made "+
			"anew %d times meanwhile, which loses what was on its way)", n, q.nc.Stats().Reconnects)
	}
}

// slowlyRead is a log of records of up to a mebibyte.
func slowlyRead() DomainStream {
	spec := probeDomain()
	spec.MaxMessageBytes = 1 << 20
	return spec
}

// A QUEUE'S LINK IS READ OFF HOW ITS OWN CONNECTION WAS MADE, where the queue
// is built.
//
// TestOnlyAMembersOwnConnectionCrossesNoLink holds the reading (linkOf); this
// holds the one site that hands it to a queue, on real queues opened as a
// node opens them. A member paced as if across a link holds its reads and
// writes to crossings they never make; an unpaced leaf or external client
// holds a large write to the request term alone; a leaf taken for no leaf asks
// the leader for a reply its link closes on; an external client taken for a
// leaf reads through consumers what one request of the leader answers.
//
// Mutation: build a queue with any link but its connection's reading.
func TestAQueueIsPacedByHowItsOwnConnectionWasMade(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	for _, c := range []struct {
		name    string
		q       *Queue
		want    link
		metered bool // the connection's link carries its meter (a member's crosses none)
	}{
		{"a member's own client", openForTest(t, Config{}), link{}, false},
		{"a leaf's client", openLeafForTest(t, Config{}), link{pace: objstore.MiBPace, leaf: true}, true},
		{"a client of an external cluster", newQueueWith(t, Config{URL: srv.URL(),
			Token: externaltest.Token}), link{pace: objstore.MiBPace}, true},
	} {
		got := c.q.link
		if metered := got.meter != nil; metered != c.metered {
			t.Errorf("%s's link is metered %v, want %v", c.name, metered, c.metered)
		}
		// The link's window is its own too: one of the link's size wherever
		// it is metered, and compared apart, as the meter is.
		if windowed := got.window != nil; windowed != c.metered ||
			(windowed && got.window.Size() != jsapi.LinkWindow) {
			t.Errorf("%s's link window is %v, want one of %d bytes only across a link", c.name,
				got.window, jsapi.LinkWindow)
		}
		got.meter, got.window = nil, nil
		if got != c.want {
			t.Errorf("%s crosses %+v, want %+v", c.name, got, c.want)
		}
	}
}

// A MEMBER'S DEAD LETTERS ARE READ GIVEN THE HANDLING OF THE LARGEST REPLY.
//
// A member's own connection crosses no link, but a dead letter may be as large
// as the transport, and the leader's reply to a read of one (eleven megabytes,
// base64 in JSON) is built by the leader and decoded here. At the bare read
// term it is asked again at two and four seconds while the leader still builds
// the first reply under load, each re-ask another whole reply, and none is
// answered inside five seconds. So its term is the read term plus the
// handling of a reply at the transport's ceiling, at no pace.
//
// Mutation: read a member's dead letters through the plain leader, and its
// term is the bare read term.
func TestAMembersDeadLettersAreReadGivenTheHandlingOfTheLargestReply(t *testing.T) {
	t.Parallel()
	q := openForTest(t, Config{})
	letters, err := q.deadLetters(t.Context(), topics.DeadLetter("member.letters", "grp"))
	if err != nil {
		t.Fatalf("open the dead letters: %v", err)
	}
	if letters.copies != nil {
		t.Fatal("a member's own connection reads its dead letters through copies, where no leaf's " +
			"link stands between it and the leader")
	}
	want := jsprovision.ReadTerm + jsapi.Handling(int(q.nc.MaxPayload()))
	if got := letters.leader.Term(); got != want {
		t.Errorf("a member's dead letters are read at a term of %v, want the read term and the "+
			"handling of a reply as large as the transport carries, %v", got, want)
	}
}

// ONLY A CONNECTION TO THE NODE'S OWN MEMBER CROSSES NO LINK, AND ONLY A
// LEAF'S CROSSES A LEAF'S: the facts the object store's AcrossLink and the copy
// reads decide by, read off how the connection was made. A member's own is given
// no pace, and its record read the reply's handling and no crossing (it crosses
// at most a cluster route). A leaf's and an external cluster's client are paced
// at the object store's floor, the slowest a link may be, and carry their link's
// meter; only the leaf's has a server on its side holding what crosses to its
// max_payload, which no server holds a delivery to its own client to.
//
// Mutation: change any row's pace, leaf flag, meter or window, provision every
// connection alike, or give a member's record read no handling, and it goes red.
func TestOnlyAMembersOwnConnectionCrossesNoLink(t *testing.T) {
	t.Parallel()
	// THE METER IS THE LINK'S: a leaf's tunnel's, the external dial's own,
	// and none for a member, whatever a dial would have handed it.
	tunnelled, dialled := &LinkMeter{}, &LinkMeter{}
	for _, c := range []struct {
		name     string
		embedded *embeddedServer
		want     link
	}{
		{"a member's own client", &embeddedServer{}, link{}},
		{"a leaf's client", &embeddedServer{leaf: true, tunnel: &tunnel{meter: tunnelled}},
			link{pace: objstore.MiBPace, leaf: true, meter: tunnelled}},
		{"a client of an external cluster", nil, link{pace: objstore.MiBPace, meter: dialled}},
	} {
		got := linkOf(c.embedded, dialled)
		// ITS LINK'S ONE WINDOW, of the link's size, wherever it crosses
		// one: compared apart, since each link makes its own.
		if across := c.want.pace > 0; (got.window != nil) != across ||
			(across && got.window.Size() != jsapi.LinkWindow) {
			t.Errorf("%s: its link's window is %+v, want one of %d bytes only across a link",
				c.name, got.window, jsapi.LinkWindow)
		}
		got.window = nil
		if got != c.want {
			t.Errorf("%s: its connection crosses %+v, want %+v", c.name, got, c.want)
		}
		// AND THE REPLY TO A CONSUMER'S CREATE CROSSES IT TOO, before another
		// is asked for ([jsapi.Across]).
		q, own := &Queue{cfg: Config{ClusterName: "fleet"}, link: got}, jsprovision.ReadTerm
		if c.want.pace > 0 {
			own = jsapi.RequestTerm
		}
		if term := q.provisioning().OwnTerm; term != own {
			t.Errorf("%s: a consumer it alone reads is taken for lost after %v, want %v", c.name, term, own)
		}
	}

	// A MEMBER'S OWN LOG: its record read is given the handling of a reply of
	// its largest record, and no crossing.
	q := openForTest(t, Config{})
	spec := probeDomain()
	spec.MaxMessageBytes = 1 << 20
	if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	if want, got := jsapi.Handling(int(spec.MaxMessageBytes)), log.leader.Term()-jsprovision.ReadTerm; got != want {
		t.Errorf("a member's record read is given %v beyond the read term, want the handling of a reply "+
			"of its largest record and no crossing, %v", got, want)
	}
}

// A DOMAIN CONSUMER'S OPEN WAITS OUT A LOOKUP ANSWERED THAT THE GROUP HAS NO
// LEADER: a node restarting while a group or the metadata group elects is told
// 503, err_code 10008, which says nothing about its consumer, and its boot
// failed on that first answer rather than waiting inside its deadline (#2770).
// Released, the next lookup finds no consumer and the open creates it.
//
// Mutation: take a leaderless answer as one in jsprovision's hedge, and the
// open returns the election.
func TestADomainConsumersOpenWaitsOutALeaderlessLookup(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	stream := probeDomain().Name
	held := jsapitest.Hold(t, ns, jsapitest.ConsumerInfo(stream, domainConsumerName(stream, "node-a")),
		nats.Token(leaderReadsToken))
	type opened struct {
		cons *DomainConsumer
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
		done <- opened{cons, err}
	}()
	first, err := held.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	if err := first.Leaderless(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("the open failed on a leaderless lookup: %v", got.err)
	}
	got.cons.Close()
}
