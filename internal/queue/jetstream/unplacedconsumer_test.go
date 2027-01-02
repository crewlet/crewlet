package jetstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// noLeaderAnswer is what a member says of a group without a leader.
var noLeaderAnswer = &jetstream.APIError{Code: 503, ErrorCode: 10008,
	Description: "JetStream system temporarily unavailable"}

// tooFewKeepersAnswer is what the metadata leader says of a reader that it can't make, as too few of the members that
// keep its log run.
var tooFewKeepersAnswer = &jetstream.APIError{Code: 503, ErrorCode: jetstream.ErrorCode(server.JSInsufficientResourcesErr),
	Description: "insufficient resources"}

// A READER LEFT TO THE LOOP IS PLACED WHERE AN OPEN WOULD HAVE PLACED IT, whatever an earlier
// process left on the broker, and refuses a fetch until then.
//
// Mutation: keep a consumer that is found without judging it, and the one behind hands over 1 and 2
// first, the one told of more nothing.
func TestAReaderLeftToTheLoopIsPlacedAtTheCheckpoint(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_LEFT_READER_LOG"
	for name, tc := range map[string]struct {
		// read is how many records an earlier process's reader was handed and acknowledged,
		// negative where there was none.
		read  int
		after uint64
		want  []uint64
	}{
		"no process had one":                {read: -1, after: 2, want: []uint64{3, 4}},
		"no process had one, nor any rows":  {read: -1, want: []uint64{1, 2, 3, 4}},
		"it stands at the checkpoint":       {read: 2, after: 2, want: []uint64{3, 4}},
		"it stands behind the checkpoint":   {read: 0, after: 2, want: []uint64{3, 4}},
		"it was told of more than was kept": {read: 4, after: 2, want: []uint64{3, 4}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, stream, "crewlet.left.log")
			appendN(t, log, "crewlet.left.log.task", 4)
			if tc.read >= 0 {
				earlier, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
				if err != nil {
					t.Fatalf("the earlier process's open: %v", err)
				}
				if tc.read > 0 {
					fetchAll(t, earlier, tc.read)
				}
				earlier.Close()
			}
			cons, err := q.UnplacedDomainConsumer(stream, "node-a")
			if err != nil {
				t.Fatalf("UnplacedDomainConsumer: %v", err)
			}
			t.Cleanup(cons.Close)
			if cons.Placed() {
				t.Error("a reader nobody asked the broker for says that it is placed")
			}
			if msgs, err := cons.Fetch(t.Context(), 1, 0, time.Second); err == nil {
				t.Errorf("a reader that isn't placed yet was handed %v", seqsOf(msgs))
			}
			if err := cons.ResumeAt(t.Context(), tc.after); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if !cons.Placed() {
				t.Error("a reader its loop placed says that it isn't")
			}
			if got := seqsOf(fetchAll(t, cons, len(tc.want))); !slices.Equal(got, tc.want) {
				t.Errorf("placed at %d it was handed %v, want %v", tc.after, got, tc.want)
			}
		})
	}
}

// A CONSUMER THAT AN EARLIER PROCESS LEFT IS JUDGED BY WHAT THE BROKER WAS TOLD, which this
// handle can't know: one told of records past the checkpoint is made anew with a warning, as at
// an open, never moved, since an acknowledgement on its way would count for a record handed over
// again.
//
// Mutation: judge it as the loop's own ([DomainConsumer.standsAt]), and it is moved, at info.
func TestAReaderLeftToTheLoopIsJudgedAsAnOpenDoes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logged bytes.Buffer
		js := &silentJS{held: &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 5},
			AckFloor: jetstream.SequenceInfo{Stream: 5}}}
		q := fakedQueue(js, &logged)
		cons, err := q.UnplacedDomainConsumer("CREWLET_PAGES_LOG", "node-a")
		if err != nil {
			t.Fatal(err)
		}
		if err := cons.ResumeAt(t.Context(), 3); err != nil {
			t.Fatalf("ResumeAt: %v", err)
		}
		if js.moves != 0 || js.deletes != 1 || js.creates != 1 {
			t.Errorf("it was moved %d time(s), deleted %d and made %d, want 0, 1 and 1", js.moves, js.deletes, js.creates)
		}
		line := logLine(t, &logged, "jetstream_domain_consumer_rebuilt")
		for _, want := range []string{"level=WARN", string(driftAcknowledged)} {
			if !strings.Contains(line, want) {
				t.Errorf("the line lacks %q: %s", want, line)
			}
		}
	})
}

// fakedQueue is a clustered member's queue over js, whose lines go to logged.
func fakedQueue(js jetstream.JetStream, logged *bytes.Buffer) *Queue {
	return &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.New(slog.NewTextHandler(logged, nil))}
}

// electingJS answers a lookup and a create by how long the case has run: nil leaves the
// create and a delete to silentJS, which carries them out.
type electingJS struct {
	silentJS
	since                  func() time.Duration
	lookup, create, remove func(since time.Duration) error
}

func (f *electingJS) DeleteConsumer(ctx context.Context, stream, name string) error {
	if f.remove != nil {
		if err := f.remove(f.since()); err != nil {
			return err
		}
	}
	return f.silentJS.DeleteConsumer(ctx, stream, name)
}

func (f *electingJS) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	if err := f.lookup(f.since()); err != nil {
		return nil, err
	}
	return f.silentJS.Consumer(ctx, stream, name)
}

func (f *electingJS) CreateConsumer(ctx context.Context, stream string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	if f.create != nil {
		if err := f.create(f.since()); err != nil {
			return nil, err
		}
	}
	return f.silentJS.CreateConsumer(ctx, stream, cfg)
}

// AN OPEN GOES ON WITHOUT A READER THAT HAS NO LEADER, after [resumeBound] of that answer and no
// other: silence keeps the read's own ceiling and the count, any other answer begins it anew, a
// refusal fails the open, however late, and so does the caller's own end. A reader that too few
// members are left to keep is one without a leader, also where its delete had landed.
//
// Mutations: count from the open's beginning, and the reader made at four seconds is left to the
// loop; count silence, and an unanswered lookup is given up at three; end the count by silence, and
// the open takes longer; hand over the unplaced reader for any error, or for any once the count is
// over, and the refusal is lost; leave a rebuild's create unheard, or too few keepers, and the open
// waits for the provisioning's two minutes.
func TestAnOpenGoesOnWithoutAReaderThatHasNoLeader(t *testing.T) {
	t.Parallel()
	const write = 150 * time.Millisecond // silentJS's own
	ahead := &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 5}, AckFloor: jetstream.SequenceInfo{Stream: 5}}
	refusal := &jetstream.APIError{Code: 500, ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF), Description: "failed"}
	always := func(err error) func(time.Duration) error { return func(time.Duration) error { return err } }
	until := func(led time.Duration, before, then error) func(time.Duration) error {
		return func(since time.Duration) error {
			if since < led {
				return before
			}
			return then
		}
	}
	for name, tc := range map[string]struct {
		held           *jetstream.ConsumerInfo // what the lookup finds, where it answers
		lookup, create func(time.Duration) error
		within         time.Duration // the caller's own deadline, where it has one
		placed, fails  bool
		least, most    time.Duration
	}{
		"its lookup is answered so": {lookup: always(noLeaderAnswer), least: resumeBound, most: resumeBound},
		"its create is answered so": {lookup: always(jetstream.ErrConsumerNotFound), create: always(noLeaderAnswer),
			least: resumeBound, most: resumeBound},
		"too few keep its log for a create": {lookup: always(jetstream.ErrConsumerNotFound), create: always(tooFewKeepersAnswer),
			least: resumeBound, most: resumeBound},
		"its rebuild's create is answered so": {held: ahead, lookup: always(nil), create: always(noLeaderAnswer),
			least: write + resumeBound, most: write + resumeBound},
		"too few keep its log for a rebuild's create": {held: ahead, lookup: always(nil), create: always(tooFewKeepersAnswer),
			least: write + resumeBound, most: write + resumeBound},
		"nobody answers for a second of it": {lookup: func(since time.Duration) error {
			if since >= time.Second && since < 2*time.Second {
				return nats.ErrTimeout
			}
			return noLeaderAnswer
		}, least: resumeBound, most: resumeBound},
		"its create is refused once the count is over": {lookup: always(jetstream.ErrConsumerNotFound),
			create: func(since time.Duration) error {
				if since < 2*time.Second {
					return noLeaderAnswer
				}
				time.Sleep(resumeBound) //fixedwait:simulated a broker that refuses once the count is over
				return refusal
			}, fails: true, least: resumeBound, most: 3 * resumeBound},
		"it has a leader after two seconds": {lookup: until(2*time.Second, noLeaderAnswer, jetstream.ErrConsumerNotFound),
			placed: true, least: 2 * time.Second, most: resumeBound},
		"another answer lies between two elections": {
			lookup: until(2*time.Second, noLeaderAnswer, jetstream.ErrConsumerNotFound),
			create: until(4*time.Second, noLeaderAnswer, nil), placed: true, least: 4 * time.Second, most: 5 * time.Second},
		"its lookup is never answered": {lookup: always(nats.ErrTimeout), placed: true,
			least: jsprovision.LookupBudget, most: jsprovision.LookupBudget + time.Second},
		"its lookup is refused": {lookup: always(refusal), fails: true},
		"its caller gives up first": {lookup: always(noLeaderAnswer), within: 2 * time.Second, fails: true,
			least: 2 * time.Second, most: 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var logged bytes.Buffer
				began := time.Now()
				since := func() time.Duration { return time.Since(began) }
				js := &electingJS{silentJS: silentJS{held: tc.held}, since: since, lookup: tc.lookup, create: tc.create}
				ctx := t.Context()
				if tc.within > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.within)
					defer cancel()
				}
				cons, err := fakedQueue(js, &logged).DomainConsumer(ctx, "CREWLET_PAGES_LOG", "node-a", 0)
				took := since()
				if (err != nil) != tc.fails {
					t.Fatalf("the open answered %v, want an error %v", err, tc.fails)
				}
				if took < tc.least || took > tc.most {
					t.Errorf("the open took %s, want %s to %s", took, tc.least, tc.most)
				}
				if err == nil && cons.Placed() != tc.placed {
					t.Errorf("the reader is placed %v, want %v", cons.Placed(), tc.placed)
				}
			})
		})
	}
}

// A READER WHOSE REBUILD DELETED IT AND COULD NOT MAKE IT AGAIN IS MADE BY THE LOOP, once enough of the members that keep
// its log are back, and till then the loop says what to change.
//
// Mutation: leave too few keepers out of what an open goes on without, and the open fails.
func TestAReaderDeletedBesideTooFewKeepersIsMadeByTheLoop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logged bytes.Buffer
		const stream = "CREWLET_PAGES_LOG"
		began, away := time.Now(), true
		js := &electingJS{silentJS: silentJS{held: &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 5},
			AckFloor: jetstream.SequenceInfo{Stream: 5}}}, since: func() time.Duration { return time.Since(began) }}
		js.lookup = func(time.Duration) error {
			if js.deletes > js.creates {
				return jetstream.ErrConsumerNotFound
			}
			return nil
		}
		js.create = func(time.Duration) error {
			if away {
				return tooFewKeepersAnswer
			}
			return nil
		}
		cons, err := fakedQueue(js, &logged).DomainConsumer(t.Context(), stream, "node-a", 3)
		if err != nil || cons.Placed() {
			t.Fatalf("the open answered %v, want a reader that isn't placed", err)
		}
		words := jsprovision.ConsumerRefusal(stream, tooFewKeepersAnswer)
		if err := cons.ResumeAt(t.Context(), 3); err == nil || words == "" || !strings.Contains(err.Error(), words) {
			t.Errorf("the loop's own attempt answers %v, want it to say: %s", err, words)
		}
		away = false
		if err := cons.ResumeAt(t.Context(), 3); err != nil || !cons.Placed() || js.creates != 1 {
			t.Errorf("with the members back the loop's attempt answers %v, and the reader was made %d time(s), want once", err, js.creates)
		}
	})
}

// A REFUSAL IS THE REASON A READER ISN'T MADE ALSO WHERE THE LAST REQUEST WENT UNANSWERED, as on a slow broker whose answer
// to it comes after the attempt's time: "deadline exceeded" says nothing of what to change. That nobody answered the last one is said beside it.
//
// Mutation: hand on how the last request ended, alone.
func TestARefusalOutlivesALastRequestNobodyAnswered(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logged bytes.Buffer
		const stream = "CREWLET_PAGES_LOG"
		began := time.Now()
		js := &electingJS{since: func() time.Duration { return time.Since(began) },
			lookup: func(time.Duration) error { return jetstream.ErrConsumerNotFound },
			create: func(since time.Duration) error {
				if since < resumeBound/2 {
					return tooFewKeepersAnswer
				}
				time.Sleep(resumeBound) // its answer comes after the attempt's time
				return context.DeadlineExceeded
			}}
		cons, err := fakedQueue(js, &logged).UnplacedDomainConsumer(stream, "node-a")
		if err != nil {
			t.Fatal(err)
		}
		words := jsprovision.ConsumerRefusal(stream, tooFewKeepersAnswer)
		err = cons.ResumeAt(t.Context(), 3)
		if !errors.Is(err, tooFewKeepersAnswer) || !errors.Is(err, context.DeadlineExceeded) || words == "" || !strings.Contains(err.Error(), words) {
			t.Errorf("the loop's attempt answers %v, want the refusal, that the last request went unanswered, and: %s", err, words)
		}
	})
}

// A READER LEFT TO THE LOOP AND KEPT WHERE IT STANDS, since the broker wouldn't have it deleted, is no placed one: its loop
// is told so, and puts it at the checkpoint the next time, before it fetches.
//
// Mutation: take a kept reader for one at the checkpoint, and the loop fetches what the rows hold.
func TestAReaderLeftToTheLoopAndKeptBehindIsPlacedNext(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logged bytes.Buffer
		js := &electingJS{silentJS: silentJS{held: &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 1},
			AckFloor: jetstream.SequenceInfo{Stream: 1}}}, since: func() time.Duration { return 0 },
			lookup: func(time.Duration) error { return nil },
			remove: func(time.Duration) error {
				return &jetstream.APIError{Code: 500, ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF), Description: "failed"}
			}}
		cons, err := fakedQueue(js, &logged).UnplacedDomainConsumer("CREWLET_PAGES_LOG", "node-a")
		if err != nil {
			t.Fatal(err)
		}
		if err := cons.ResumeAt(t.Context(), 3); err == nil || js.deletes+js.creates+js.moves != 0 {
			t.Errorf("a reader kept behind the checkpoint is placed (%v) after %d deletes, %d creates and %d moves, want it not to be, and none",
				err, js.deletes, js.creates, js.moves)
		}
		if err := cons.ResumeAt(t.Context(), 3); err != nil || js.moves != 1 {
			t.Errorf("the next attempt answers %v after %d move(s), want it placed by one", err, js.moves)
		}
	})
}

// WHAT WAS ACKNOWLEDGED BEFORE THE LOOP OPENED ITS READER COUNTS AS ACKNOWLEDGED: a reader that stood at the checkpoint and
// has to go back before it, as rows that were replaced do, is named by that and not by what it was handed.
//
// Mutation: note nothing as acknowledged at the loop's open, and the reader is moved, by what it was handed.
func TestAReaderTheLoopOpenedKnowsWhatWasAcknowledged(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var logged bytes.Buffer
		js := &silentJS{held: &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 3},
			AckFloor: jetstream.SequenceInfo{Stream: 3}}}
		cons, err := fakedQueue(js, &logged).UnplacedDomainConsumer("CREWLET_PAGES_LOG", "node-a")
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range []uint64{3, 2} {
			if err := cons.ResumeAt(t.Context(), at); err != nil {
				t.Fatalf("ResumeAt(%d): %v", at, err)
			}
		}
		if line := logLine(t, &logged, "jetstream_domain_consumer_rebuilt"); !strings.Contains(line, string(driftAcknowledged)) {
			t.Errorf("the line doesn't name %s: %s", driftAcknowledged, line)
		}
	})
}

// A HANDLE THAT NAMES NO CONSUMER YET TAKES WHAT A STOP, AN ADOPTION AND A REANCHOR DO TO IT: a
// close ends it for good, and a reset places it.
//
// Mutation: leave a reader that was reset unopened, and its loop makes the consumer anew to go back to
// the checkpoint, where it only has to be moved.
func TestAReaderNotPlacedYetIsClosedAndReset(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_RESET_READER_LOG"
	q, log := openDomain(t, stream, "crewlet.reset.log")
	appendN(t, log, "crewlet.reset.log.task", 3)
	unplaced := func(node string) *DomainConsumer {
		cons, err := q.UnplacedDomainConsumer(stream, node)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cons.Close)
		return cons
	}

	closed := unplaced("node-a")
	closed.Close()
	if err := closed.ResumeAt(t.Context(), 0); !errors.Is(err, errHandleClosed) {
		t.Errorf("a closed reader placed by its loop answers %v, want %v", err, errHandleClosed)
	}

	reset := unplaced("node-b")
	if err := reset.Reset(t.Context(), 1); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	made, err := consumerInfo(t, reset)
	if err != nil {
		t.Fatal(err)
	}
	if got := seqsOf(fetchUnacked(t, reset, 1)); !slices.Equal(got, []uint64{2}) {
		t.Fatalf("reset to 1 it was handed %v, want 2", got)
	}
	if err := reset.ResumeAt(t.Context(), 1); err != nil {
		t.Fatalf("ResumeAt after the reset: %v", err)
	}
	kept, err := consumerInfo(t, reset)
	if err != nil {
		t.Fatal(err)
	}
	if !kept.Created.Equal(made.Created) {
		t.Error("the loop made a reader anew that a reset had placed, where moving it was enough")
	}
	if got := seqsOf(fetchAll(t, reset, 2)); !slices.Equal(got, []uint64{2, 3}) {
		t.Errorf("put back at 1 it was handed %v, want 2 and 3", got)
	}
}

// WHAT SOMEBODY HAS TO CHANGE IS SAID BY THE LOOP TOO, in an open's own words: where nobody led
// the log as its node started, the loop is the first to ask for the reader.
//
// Mutation: hand on the broker's words alone, and nothing says what to change.
func TestARefusalOfAReaderLeftToTheLoopSaysWhatToChange(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, queue.MaxPayloadBytes, func(o *server.Options) { o.JetStreamLimits.DefaultMaxConsumers = 1 })
	q, err := Open(t.Context(), Config{URL: srv.URL(), Token: externaltest.Token})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	const stream = "CREWLET_LIMITED_READER_LOG"
	if err := q.EnsureDomainStream(t.Context(), DomainStream{Name: stream, Subjects: []string{"limited.reader.>"},
		MaxBytes: 1 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DomainConsumer(t.Context(), stream, "node-a", 0); err != nil {
		t.Fatalf("the one reader the server allows: %v", err)
	}
	_, opened := q.DomainConsumer(t.Context(), stream, "node-b", 0)
	left, err := q.UnplacedDomainConsumer(stream, "node-b")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(left.Close)
	words := jsprovision.ConsumerRefusal(stream, opened)
	if words == "" {
		t.Fatalf("the open's refusal says nothing of what to change: %v", opened)
	}
	if err := left.ResumeAt(t.Context(), 0); err == nil || strings.Count(err.Error(), words) != 1 {
		t.Errorf("the loop's refusal is %v, want it to say once: %s", err, words)
	}
	if strings.Count(opened.Error(), words) != 1 {
		t.Errorf("the open's refusal is %v, want it to say once: %s", opened, words)
	}
}
