package backup

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A READER IS WANTED WHERE NATS-SERVER KEEPS IT, and where it was. One that isn't durable is wanted nowhere: whoever read through it is
// gone. One that was given nothing is known by that, wherever it was to begin.
//
// Mutations: want every reader in as many copies as the stream; none of its own number; take one that was given nothing for one that was.
func TestAReaderIsWantedWhereItIsKept(t *testing.T) {
	t.Parallel()
	const copies = 3
	at := func(consumer, stream uint64) server.SequencePair {
		return server.SequencePair{Consumer: consumer, Stream: stream}
	}
	for name, tc := range map[string]struct {
		is        server.ConsumerConfig
		delivered server.SequencePair
		want      shortcopy.RestoredReader
	}{
		"a durable one":              {is: server.ConsumerConfig{Durable: "reader"}, delivered: at(3, 7), want: shortcopy.RestoredReader{Delivered: 7, Given: true, Copies: 3}},
		"one that was given nothing": {is: server.ConsumerConfig{Durable: "reader"}, delivered: at(0, 7), want: shortcopy.RestoredReader{Delivered: 7, Copies: 3}},
		"one that is to be on one":   {is: server.ConsumerConfig{Durable: "reader", Replicas: 1}, want: shortcopy.RestoredReader{Copies: 1}},
		"one that is to be on five":  {is: server.ConsumerConfig{Durable: "reader", Replicas: 5}, want: shortcopy.RestoredReader{Copies: 3}},
		"one that isn't durable":     {is: server.ConsumerConfig{InactiveThreshold: 1}, want: shortcopy.RestoredReader{Ends: true}},
		"one that isn't, on three":   {is: server.ConsumerConfig{Replicas: 3}, want: shortcopy.RestoredReader{}},
		"a durable one that may end": {is: server.ConsumerConfig{Durable: "reader", InactiveThreshold: 1}, want: shortcopy.RestoredReader{Copies: 3, Ends: true}},
	} {
		tc.want.Name, tc.want.Acked = "reader", 5
		got := wanted(map[string]reader{"reader": {config: tc.is, delivered: tc.delivered, acked: at(1, 5)}}, copies)
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s is wanted as %+v, want %+v", name, got, tc.want)
		}
	}
}

// AN OLDER SERVER'S SNAPSHOT SAYS WHAT WAS STILL OUT. It is 2.14.11's own: "mail" was given seven messages and confirmed five, and "feed"
// was made behind the ninth.
//
// Mutation: leave out what was out.
func TestAnOlderSnapshotSaysWhatWasOut(t *testing.T) {
	t.Parallel()
	const file = "stream-2.14.snapshot"
	is, err := os.Stat("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	readers, err := readersIn(t.Context(), "testdata", StreamArtifact{Name: "CREWLET_OLD", File: file, Bytes: is.Size()})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]reader{
		"mail": {acked: server.SequencePair{Consumer: 5, Stream: 5}, delivered: server.SequencePair{Consumer: 7, Stream: 7}, out: []uint64{6, 7}},
		"feed": {acked: server.SequencePair{Stream: 9}, delivered: server.SequencePair{Stream: 9}},
	} {
		got := readers[name]
		slices.Sort(got.out)
		if got.config.Durable != name {
			t.Errorf("%s is configured as %q", name, got.config.Durable)
		}
		if got.config = want.config; !reflect.DeepEqual(got, want) {
			t.Errorf("%s stands at %+v, want %+v", name, got, want)
		}
	}
	if len(readers) != 2 {
		t.Errorf("the snapshot holds %d consumers, want 2", len(readers))
	}
}

// says answers for each consumer as it is told to: nothing until the question ends, that there is none, an error, or where it is.
type says struct {
	jetstream.JetStream
	silent, missing string
	refused         map[string]error
}

func (s says) Consumer(ctx context.Context, _, name string) (jetstream.Consumer, error) {
	switch name {
	case s.silent:
		<-ctx.Done()
		return nil, ctx.Err()
	case s.missing:
		return nil, jetstream.ErrConsumerNotFound
	}
	if err := s.refused[name]; err != nil {
		return nil, err
	}
	return standing{}, nil
}

type standing struct{ jetstream.Consumer }

func (standing) CachedInfo() *jetstream.ConsumerInfo { return &jetstream.ConsumerInfo{} }

// A BROKER THAT DOESN'T SAY WHERE A READER IS HASN'T LOST IT: the restore ends with that, and doesn't delete a stream which may be right.
// Whatever it says is missing is looked for as long, since a cluster answers so for one that isn't assigned yet.
//
// Mutation: take silence for one that isn't there.
func TestSilenceAboutAReaderIsNoLoss(t *testing.T) {
	t.Parallel()
	one := reader{config: server.ConsumerConfig{Durable: "reader"}}
	for name, tc := range map[string]struct {
		says   says
		lost   []string
		silent bool
	}{
		"all are there":           {},
		"one is missing":          {says: says{missing: "a"}, lost: []string{"a"}},
		"nothing is said of one":  {says: says{silent: "a"}, silent: true},
		"of one, another is gone": {says: says{silent: "a", missing: "b"}, silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				lost, err := lostReaders(t.Context(), tc.says, "S", 1, map[string]reader{"a": one, "b": one, "c": one})
				if !slices.Equal(lost, tc.lost) || errors.Is(err, context.DeadlineExceeded) != tc.silent || err != nil != tc.silent {
					t.Errorf("lost is %v (%v), want %v, and an error for silence alone: %t", lost, err, tc.lost, tc.silent)
				}
			})
		})
	}
}

// AN ANSWER THAT NO WAIT CHANGES IS NO SILENCE: it ends the comparison at once, and is said as it is, though another reader is silent. One
// of a server that can't answer now is waited out. A reader that isn't durable is over, so nobody asks for it.
//
// Mutations: wait whatever the answer is; end at one that passes; ask for one that is over; miss one that ends by itself.
func TestAnAnswerThatStaysEndsTheQuestion(t *testing.T) {
	t.Parallel()
	one, over := reader{config: server.ConsumerConfig{Durable: "reader"}}, reader{config: server.ConsumerConfig{Name: "reader"}}
	ends := reader{config: server.ConsumerConfig{Durable: "reader", InactiveThreshold: time.Second}}
	refused := &jetstream.APIError{Code: 400, ErrorCode: 10025, Description: "bad request"}
	offline := &jetstream.APIError{Code: 500, ErrorCode: 10119, Description: "consumer is offline"}
	for name, tc := range map[string]struct {
		says  says
		is    reader
		wants error
		waits bool
	}{
		"it is of the other kind":    {says: says{silent: "a", refused: map[string]error{"b": jetstream.ErrNotPullConsumer}}, is: one, wants: jetstream.ErrNotPullConsumer},
		"the question is refused":    {says: says{refused: map[string]error{"b": refused}}, is: one, wants: refused},
		"its servers are away":       {says: says{refused: map[string]error{"b": offline}}, is: one, wants: offline, waits: true},
		"it is over, and says so":    {says: says{refused: map[string]error{"b": jetstream.ErrNotPullConsumer}}, is: over},
		"it is over, and is missing": {says: says{missing: "b"}, is: over},
		"it ends by itself, and has": {says: says{missing: "b"}, is: ends},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				begins := time.Now()
				lost, err := lostReaders(t.Context(), tc.says, "S", 1, map[string]reader{"a": one, "b": tc.is})
				if len(lost) > 0 || !errors.Is(err, tc.wants) {
					t.Errorf("lost is %v (%v), want none and %v", lost, err, tc.wants)
				}
				if took := time.Since(begins); (took >= restoreConsumersWait) != tc.waits {
					t.Errorf("it took %v, want all of %v: %t", took, restoreConsumersWait, tc.waits)
				}
			})
		})
	}
}
