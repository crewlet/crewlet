package jsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// passOver is one pass over LOG's subjects under filters, each delivery as
// "subject@sequence=data".
func passOver(ctx context.Context, t *testing.T, js jetstream.JetStream, p jsapi.Pass) ([]string, error) {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = leader.Newest(ctx, p, func(d jsapi.Delivery) {
		got = append(got, fmt.Sprintf("%s@%d=%s%s", d.Subject, d.Sequence, d.Data, d.Header.Get("Said")))
	})
	return got, err
}

// generous is a pass over filters whose waits no loaded box runs out.
func generous(filters ...string) jsapi.Pass {
	return jsapi.Pass{Filters: filters, Term: time.Minute, Quiet: time.Minute}
}

// A PASS IS THE NEWEST MESSAGE OF EVERY SUBJECT UNDER ITS FILTERS, in stream order: a marker
// as it is stored, and where headers alone are asked for, no data.
func TestAPassIsTheNewestMessageOfEverySubjectUnderItsFilters(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	// log.a is at 1 already.
	for _, m := range []*nats.Msg{{Subject: "log.b", Data: []byte("first")}, {Subject: "log.c.d", Data: []byte("deep")},
		{Subject: "log.b", Data: []byte("second"), Header: nats.Header{"Said": {"!"}}}, {Subject: "log.e"}} {
		if _, err := js.PublishMsg(t.Context(), m); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	headers := generous("log.b", "log.c.>")
	headers.HeadersOnly = true
	for _, tc := range []struct {
		name string
		pass jsapi.Pass
		want []string
	}{
		{"every subject", generous("log.>"), []string{"log.a@1=held", "log.c.d@3=deep", "log.b@4=second!", "log.e@5="}},
		{"one", generous("log.b"), []string{"log.b@4=second!"}},
		{"several filters", generous("log.b", "log.c.>"), []string{"log.c.d@3=deep", "log.b@4=second!"}},
		{"headers alone", headers, []string{"log.c.d@3=", "log.b@4=!"}},
		{"none", generous("log.nobody"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := passOver(t.Context(), t, js, tc.pass)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("the pass = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// A PASS THAT MUST SHOW ITS COPY'S END IS SHOWN IT, though the stream ends past the last message
// it delivers: on a subject no filter names, or with a message that was removed. What a consumer
// says of itself once it has nothing left is where the stream ends, whatever its filters, and
// whether it looks up each subject's last message as it begins or walks a stream that holds one.
//
// Mutation: set UpTo one further, and each pass is lost: the consumer's word goes no further
// than the stream does.
func TestAPassLooksPastItsLastMessageToTheStreamsEnd(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	for _, each := range []int64{1, -1} {
		stream, err := js.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"},
			MaxMsgsPerSubject: each})
		if err != nil {
			t.Fatal(err)
		}
		var last uint64
		for _, subject := range []string{"log.b", "log.c", "log.b", "log.other", "log.b.gone"} {
			ack, err := js.Publish(t.Context(), subject, []byte(subject))
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			last = ack.Sequence
		}
		if err := stream.DeleteMsg(t.Context(), last); err != nil {
			t.Fatal(err)
		}
		for want, p := range map[int]jsapi.Pass{4: generous("log.>"), 1: generous("log.b"), 2: generous("log.b", "log.c"),
			0: generous("log.b.gone")} {
			p.UpTo = last
			if got, err := passOver(t.Context(), t, js, p); err != nil || len(got) != want {
				t.Errorf("%d messages a subject, a pass over %q = %q, %v; want %d of them", each, p.Filters, got, err, want)
			}
		}
	}
}

// THE STREAM'S NEWEST MESSAGE SHOWS THE COPY'S END, read beside the filters and handed to nobody
// they do not cover: a few keys of a busy stream else wait for a heartbeat each time they are
// read. One under a filter is read once, since a server refuses filters that overlap. Over a
// copy that lacks it the pass is lost as over any that ends too soon.
//
// Mutation: in Newest leave the mark out of the filters, add one they cover, or hand it on.
func TestTheStreamsNewestMessageShowsACopysEnd(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	for _, subject := range []string{"log.b", "log.other"} {
		if _, err := js.Publish(t.Context(), subject, []byte(subject)); err != nil {
			t.Fatal(err)
		}
	}
	// What the leader is asked for, each request passed on.
	asked := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	filters := make(chan []string, 8)
	go func() {
		for {
			r, err := asked.Next(t.Context())
			if err != nil {
				return
			}
			var made server.CreateConsumerRequest
			if json.Unmarshal(r.Request(), &made) == nil {
				filters <- append(slices.Clone(made.Config.FilterSubjects), made.Config.FilterSubject)
			}
			_ = r.Pass()
		}
	}()
	for _, tc := range []struct {
		name          string
		filter, mark  string
		upTo          uint64
		want, filters []string
		short         bool
	}{
		{"beside the filter", "log.b", "log.other", 3, []string{"log.b@2=log.b"}, []string{"log.b", "log.other", ""}, false},
		{"under the filter", "log.>", "log.other", 3, []string{"log.a@1=held", "log.b@2=log.b", "log.other@3=log.other"},
			[]string{"log.>"}, false},
		{"known to nobody", "log.b", "", 3, []string{"log.b@2=log.b"}, []string{"log.b"}, false},
		{"over a copy that lacks it", "log.b", "log.other", 4, []string{"log.b@2=log.b"}, []string{"log.b", "log.other", ""}, true},
	} {
		p := generous(tc.filter)
		p.UpTo, p.Mark = tc.upTo, tc.mark
		got, err := passOver(t.Context(), t, js, p)
		if errors.Is(err, jsapi.ErrLedBefore) != tc.short || errors.Is(err, jsapi.ErrPassLost) != tc.short || !slices.Equal(got, tc.want) {
			t.Errorf("%s: the pass = %q, %v; want %q and its copy short: %v", tc.name, got, err, tc.want, tc.short)
		}
		if named := <-filters; !slices.Equal(named, tc.filters) {
			t.Errorf("%s: the leader was asked for %q, want %q", tc.name, named, tc.filters)
		}
	}
}

// A PASS THAT TWO SERVERS ANSWER IS THE LEADER'S OR NONE. One that led before and does not know
// it makes the pass's consumer too, and both deliver to the one inbox, whichever answer came
// first. Its deliveries first, the leader's count back; the leader's first, they are whole before
// the other says a word. Here it is another stream's consumer, which counts as any does.
//
// Mutation: in deliveries take a delivery that counts back for the next, or for one lost.
func TestAPassTwoServersAnswerIsTheLeadersOrLost(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "OLD", Subjects: []string{"old.>"}}); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"old.a", "log.b", "log.c"} {
		if _, err := js.Publish(t.Context(), subject, []byte(subject)); err != nil {
			t.Fatal(err)
		}
	}
	nc, held := js.Conn(), jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	for _, tc := range []struct {
		name     string
		answers  bool // the older one's answer comes first
		delivers bool // and its deliveries do
		want     []string
	}{
		{"the older one's answer and deliveries first", true, true, []string{"old.a@1=old.a"}},
		{"the leader's answer first, the older one's deliveries", false, true, []string{"old.a@1=old.a"}},
		{"the leader's first", false, false, []string{"log.a@1=held", "log.b@2=log.b", "log.c@3=log.c"}},
	} {
		type outcome struct {
			got []string
			err error
		}
		ended := make(chan outcome, 1)
		go func() {
			p := generous("log.>")
			p.UpTo = 3
			got, err := passOver(t.Context(), t, js, p)
			ended <- outcome{got, err}
		}()
		asked, err := held.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var ask server.CreateConsumerRequest
		if err := json.Unmarshal(asked.Request(), &ask); err != nil {
			t.Fatal(err)
		}
		beside, err := nc.SubscribeSync(ask.Config.DeliverSubject)
		if err != nil {
			t.Fatal(err)
		}
		// Heard by the broker before the leader is asked, which the hold does on a connection of its own.
		if err := nc.Flush(); err != nil {
			t.Fatal(err)
		}
		older := func() {
			ask.Stream, ask.Config.FilterSubject = "OLD", "old.>"
			body, err := json.Marshal(ask)
			if err != nil {
				t.Fatal(err)
			}
			reply := nc.NewInbox()
			if tc.answers {
				reply = asked.Reply()
			}
			if err := nc.PublishRequest(fmt.Sprintf(server.JSApiConsumerCreateT, "OLD")+"."+ask.Config.Name, reply, body); err != nil {
				t.Fatal(err)
			}
		}
		leader := func() {
			if err := asked.Pass(); err != nil {
				t.Fatal(err)
			}
		}
		first, then, from := leader, older, "log."
		if tc.delivers {
			first, then, from = older, leader, "old."
		}
		first()
		for delivered := false; !delivered; {
			msg, err := beside.NextMsgWithContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			meta, err := msg.Metadata()
			delivered = err == nil && strings.HasPrefix(msg.Subject, from) && meta.NumPending == 0
		}
		then()
		got := <-ended
		if !slices.Equal(got.got, tc.want) || errors.Is(got.err, jsapi.ErrLedBefore) != tc.delivers || (got.err == nil) == tc.delivers {
			t.Errorf("%s: the pass = %q, %v; want %q, and that a server that led before answered: %t", tc.name, got.got, got.err,
				tc.want, tc.delivers)
		}
		_ = beside.Unsubscribe()
	}
}

// THE NEWEST MESSAGE IS ASKED FOR BESIDE THE INDEX, its headers alone, and never waited for: one
// that was removed, one of a stream that holds nothing and one whose answer does not come leave
// the index as it is, with no subject.
//
// Mutation: in IndexAndNewest wait for it until its own term runs out; in newestSubject ask for
// its value too, or from the stream's beginning.
func TestTheNewestMessageIsAskedForBesideTheIndex(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "LOG")
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(t.Context(), "log.other", []byte("newest"))
	if err != nil {
		t.Fatal(err)
	}
	index := func(when, newest string) {
		t.Helper()
		named := 0
		got, err := leader.IndexAndNewest(t.Context(), "log.a", func(subjects map[string]uint64) error { named += len(subjects); return nil })
		if err != nil || got.Last != ack.Sequence || got.Newest != newest || named != 1 {
			t.Errorf("%s: the index = %+v, %d subjects, %v; want its end at %d, the newest on %q and 1 subject", when, got, named, err,
				ack.Sequence, newest)
		}
	}
	held := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	// Waited out, a request nobody answers takes its whole term every time, whatever the machine.
	// So one index that comes sooner shows that none waits for it.
	sooner := false
	for range 10 {
		began := time.Now()
		index("no answer for it", "")
		//fixedwait:measure a slow machine only makes one more attempt
		if sooner = time.Since(began) < jsprovision.ReadTerm; sooner {
			break
		}
	}
	if !sooner {
		t.Errorf("the index came each time only once the request beside it had run out of its %v", jsprovision.ReadTerm)
	}
	asked, err := held.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var made server.CreateConsumerRequest
	if err := json.Unmarshal(asked.Request(), &made); err != nil || !made.Config.HeadersOnly || !made.Config.Direct ||
		made.Config.DeliverPolicy != server.DeliverLast {
		t.Errorf("the newest message was asked for as %+v, %v; want the last one's headers from the leader's own copy", made.Config, err)
	}
	held.Release()
	index("it is there", "log.other")
	if err := stream.DeleteMsg(t.Context(), ack.Sequence); err != nil {
		t.Fatal(err)
	}
	index("it was removed", "")
}

// A PASS OF MANY LARGE MESSAGES GOES ON TO ITS END: the leader holds back what follows a
// few MiB until it hears that they were taken in, and one never told so says nothing more.
// AND EACH CROSSES ITS CONNECTION ONCE, where on an inbox that somebody else listens on too
// the server sends it to both.
//
// Mutation: leave the leader's question unanswered in beat, and the pass is lost; listen on
// an inbox under the client's shared one (Conn.NewRespInbox), and each message comes twice.
func TestAPassOfManyLargeMessagesComesToItsEnd(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	const large, size = 24, 1<<20 - 1<<10
	for i := range large {
		if _, err := js.Publish(t.Context(), fmt.Sprintf("log.large.%d", i), make([]byte, size)); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	p := generous("log.large.*")
	p.Quiet = 5 * time.Second
	before := js.Conn().Stats().InBytes
	got, err := passOver(t.Context(), t, js, p)
	if err != nil || len(got) != large {
		t.Errorf("the pass delivered %d of %d messages, %v", len(got), large, err)
	}
	if took := js.Conn().Stats().InBytes - before; took > large*size*3/2 {
		t.Errorf("a pass of %d bytes brought %d over its connection", large*size, took)
	}
}

// A SERVER THAT READS A PASS FROM ANOTHER COPY SAYS SO, AND ITS PASS IS REFUSED. The field
// that has the leader read its own is the server's, not the client protocol's: one that does
// not know it makes an ordinary consumer, on any member's copy. Not one message of it is
// handed over, and the consumer it made is taken away.
//
// Mutation: do not look at the config the server hands back, and the pass is answered.
func TestAPassOfAServerThatReadsAnotherCopyIsRefused(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	removals := jsapitest.Hold(t, srv, jsapitest.ConsumerDelete("LOG"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		got, err := passOver(ctx, t, js, generous("log.>"))
		if len(got) != 0 {
			err = fmt.Errorf("%q was handed over: %w", got, err)
		}
		answered <- err
	}()
	asked, err := creates.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var create struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(asked.Request(), &create); err != nil || create.Config["direct"] != true {
		t.Fatalf("the pass asked for %s (%v), want a direct consumer", asked.Request(), err)
	}
	delete(create.Config, "direct")
	if err := reply(js.Conn(), asked, server.JSApiConsumerCreateResponse{
		ConsumerInfo: &server.ConsumerInfo{Config: configOf(t, create.Config), NumPending: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := <-answered; !errors.Is(err, jsapi.ErrOtherCopy) || errors.Is(err, jsapi.ErrPassLost) {
		t.Errorf("the pass = %v, want it refused as one of another copy", err)
	}
	if err := removals.GivenUp(ctx, asked); err != nil {
		t.Errorf("the consumer the server made was left to it: %v", err)
	}
}

// reply answers asked with body, as the leader would.
func reply(nc *nats.Conn, asked *jsapitest.Read, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return nc.Publish(asked.Reply(), raw)
}

// configOf is a consumer's config as a request gave it.
func configOf(t *testing.T, asked map[string]any) *server.ConsumerConfig {
	t.Helper()
	raw, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	var config server.ConsumerConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	return &config
}

// A PASS THAT NEVER BEGAN IS LOST: a leader that refuses its consumer, or does not answer for
// it, costs the pass and no more, and it is asked once. But a caller that gave up is told
// that, since no other pass would do better.
func TestAPassTheLeaderDoesNotBeginIsLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(*jsapitest.Read, context.CancelFunc) error
		term   time.Duration
		want   error
	}{
		{"refused", func(r *jsapitest.Read, _ context.CancelFunc) error { return r.Leaderless() }, time.Minute, jsapi.ErrPassLost},
		{"unanswered", func(*jsapitest.Read, context.CancelFunc) error { return nil }, 50 * time.Millisecond, jsapi.ErrPassLost},
		{"given up", func(_ *jsapitest.Read, giveUp context.CancelFunc) error { giveUp(); return nil }, time.Minute, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, js := leaderServerFor(t)
			creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
			ctx, giveUp := context.WithCancel(t.Context())
			defer giveUp()
			p := generous("log.>")
			p.Term = tc.term
			answered := make(chan error, 1)
			go func() {
				_, err := passOver(ctx, t, js, p)
				answered <- err
			}()
			asked, err := creates.Next(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.answer(asked, giveUp); err != nil {
				t.Fatal(err)
			}
			if err := <-answered; !errors.Is(err, tc.want) || errors.Is(err, jsapi.ErrPassLost) != errors.Is(tc.want, jsapi.ErrPassLost) {
				t.Errorf("the pass = %v, want %v", err, tc.want)
			}
			if n := creates.Count(); n != 1 {
				t.Errorf("the consumer was asked for %d times, want once", n)
			}
		})
	}
}

// A PASS OVER A CONNECTION THAT CLOSES IS LOST AT ONCE, not after its quiet.
//
// Mutation: do not have the subscription say that it closed, and the pass waits a minute.
func TestAPassOverAClosedConnectionIsLostAtOnce(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	if _, err := js.Publish(t.Context(), "log.b", []byte("second")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	p := generous("log.>")
	p.UpTo = 1 << 40 // so that it waits for more than it was sent
	if err := leader.Newest(ctx, p, func(jsapi.Delivery) { js.Conn().Close() }); !errors.Is(err, jsapi.ErrPassLost) {
		t.Errorf("a pass whose connection closed at its first message = %v, want it lost", err)
	}
}

// A PASS MAKES NO ROOM FOR WHAT IT WAS NOT SENT: a node lists all the time, and half a MiB
// each time is the collector's work on a small one. Counted in the whole process, the
// broker's part too, so nothing runs beside it.
//
// Mutation: receive on Conn.SubscribeSync.
func TestAPassMakesNoRoomAhead(t *testing.T) {
	_, js := leaderServerFor(t)
	const passes = 50
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range passes {
		if _, err := passOver(t.Context(), t, js, generous("log.>")); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	each := (after.TotalAlloc - before.TotalAlloc) / passes
	t.Logf("a pass of one small message allocates %d bytes, the broker's among them", each)
	if each > 256<<10 {
		t.Errorf("a pass of one small message allocates %d bytes", each)
	}
}

// A PASS LEAVES NOTHING ON THE LEADER for long, though nothing removes its consumer: with
// nobody listening on the inbox, the leader drops it by itself, for a reader that left half
// way too. It is asked to wait less for a listener than its own five seconds, which leave dozens
// of them there on a fleet that lists all the time.
//
// Mutation: do not unsubscribe, and the consumers stay; leave InactiveThreshold to the server.
func TestAPassLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	left := func() int {
		detail, err := srv.JszAccount(&server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Streams: true,
			Consumer: true, DirectConsumer: true, Config: true})
		if err != nil || len(detail.Streams) != 1 {
			t.Fatalf("the broker's own count: %+v, %v", detail, err)
		}
		for _, consumer := range detail.Streams[0].DirectConsumer {
			if stays := consumer.Config.InactiveThreshold; stays < time.Second || stays >= server.JsDeleteWaitTimeDefault {
				t.Fatalf("a consumer nobody listens to stays for %v, want a second at the least, and less than the server's own %v",
					stays, server.JsDeleteWaitTimeDefault)
			}
		}
		return len(detail.Streams[0].DirectConsumer)
	}
	if _, err := js.Publish(t.Context(), "log.b", []byte("second")); err != nil {
		t.Fatal(err)
	}
	if _, err := passOver(t.Context(), t, js, generous("log.>")); err != nil {
		t.Fatal(err)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	leaving, leave := context.WithCancel(t.Context())
	if err := leader.Newest(leaving, generous("log.>"), func(jsapi.Delivery) { leave() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("premise: a pass its reader left at the first message = %v", err)
	}
	if left() == 0 {
		t.Fatal("premise: the broker counts no consumer of a pass that just ended, so its count shows nothing")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for left() > 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("%d consumers of passes that ended are still on the leader", left())
		case <-time.After(50 * time.Millisecond): //fixedwait:liveness
		}
	}
}
