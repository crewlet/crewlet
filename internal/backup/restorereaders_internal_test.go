package backup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats-server/v2/server/archive"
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
		if len(got) != 1 || !reflect.DeepEqual(got[0], tc.want) {
			t.Errorf("%s is wanted as %+v, want %+v", name, got, tc.want)
		}
	}
}

// WHAT A READER IS OWED IS WHAT IT DIDN'T CONFIRM ITSELF of the messages that the snapshot holds: beyond its floor what it was given and is out, and all
// that it wasn't given. How far another one is doesn't matter, nor what a reader is owed that is gone with whoever made it.
//
// Mutations: go by the furthest reader; by where each was given to; by its floor alone; give everybody every subject; count a reader that ends;
// have a queue drop what nobody ever had; read on without the end's mark; list a log's messages.
func TestWhatAReaderIsOwedIsWhatItDidntConfirm(t *testing.T) {
	t.Parallel()
	place := func(at uint64) server.SequencePair { return server.SequencePair{Consumer: at, Stream: at} }
	durable := func(name string, filters ...string) *server.ConsumerConfig {
		return &server.ConsumerConfig{Durable: name, FilterSubjects: filters}
	}
	readers := []server.SnapshotConsumerState{
		{ConsumerConfig: &server.ConsumerConfig{Durable: "new", FilterSubject: "mail.a"}, ConsumerState: &server.ConsumerState{}},
		{ConsumerConfig: durable("far", "mail.b", "mail.c"), ConsumerState: &server.ConsumerState{AckFloor: place(3), Delivered: place(9),
			Pending: map[uint64]*server.Pending{8: {}, 5: {}}}},
		{ConsumerConfig: durable("every", "mail.*"), ConsumerState: &server.ConsumerState{AckFloor: place(5), Delivered: place(9)}},
		{ConsumerConfig: durable("ended", "mail.>"), ConsumerState: &server.ConsumerState{}},
		{ConsumerConfig: &server.ConsumerConfig{Name: "watch"}, ConsumerState: &server.ConsumerState{}},
	}
	readers[3].InactiveThreshold = time.Hour
	subjects := map[uint64]string{1: "mail.a", 2: "mail.b", 4: "mail.a", 5: "mail.b", 6: "mail.b", 8: "mail.c", 9: "mail.a", 10: "mail.b", 11: "mail.d", 12: "mail.d", 13: "other"}
	stored := func(seq uint64) time.Time { return time.Unix(0, 0).Add(time.Duration(seq) * time.Hour) }
	snapshot := func(whole bool) string {
		var out bytes.Buffer
		compressed := s2.NewWriter(&out)
		entries := archive.NewWriter(compressed)
		write := func(header archive.Header, what any) {
			t.Helper()
			content := []byte(nil)
			if what != nil {
				var err error
				if content, err = json.Marshal(what); err != nil {
					t.Fatal(err)
				}
			}
			header.PayloadSize = int64(len(content))
			if err := entries.WriteHeader(&header); err != nil {
				t.Fatal(err)
			}
			if _, err := entries.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		write(archive.Header{Name: "state.json"}, server.StreamState{Consumers: len(readers)})
		for _, one := range readers {
			write(archive.Header{Name: "consumers/" + cmp.Or(one.Durable, one.ConsumerConfig.Name)}, one)
		}
		for _, seq := range slices.Sorted(maps.Keys(subjects)) {
			write(archive.Header{Name: subjects[seq], Sequence: seq, Timestamp: stored(seq).UnixNano()}, "a letter")
		}
		if whole {
			write(archive.Header{}, nil)
		}
		if err := errors.Join(entries.Close(), compressed.Close()); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "S.snapshot")
		if err := os.WriteFile(file, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	for keeps, want := range map[server.RetentionPolicy]struct {
		all, first, far, every []uint64 // by their sequences
	}{
		server.InterestPolicy: {all: []uint64{1, 4, 5, 8, 9, 10, 11, 12}, first: []uint64{1, 4, 9}, far: []uint64{5, 8, 10}, every: []uint64{10, 11, 12}},
		server.WorkQueuePolicy: {all: []uint64{1, 4, 5, 8, 9, 10, 11, 12, 13}, first: []uint64{1, 4, 9}, far: []uint64{5, 8, 10},
			every: []uint64{10, 11, 12}},
		server.LimitsPolicy: {},
	} {
		file := snapshot(true)
		is, err := readersIn(t.Context(), filepath.Dir(file), StreamArtifact{Name: "S", File: filepath.Base(file)}, keeps)
		if err != nil {
			t.Fatalf("%s: %v", keeps, err)
		}
		one := func(seqs []uint64) (owed []shortcopy.Owed) {
			for _, seq := range seqs {
				owed = append(owed, shortcopy.Owed{Stored: stored(seq), Messages: 1})
			}
			return owed
		}
		if is.unlisted || !slices.Equal(is.owed, one(want.all)) {
			t.Errorf("%s: owed are %v, unlisted %t, want %v", keeps, is.owed, is.unlisted, want.all)
		}
		for name, owed := range map[string][]uint64{"new": want.first, "far": want.far, "every": want.every, "ended": nil, "watch": nil} {
			if got := is.readers[name].owed; !slices.Equal(got, one(owed)) {
				t.Errorf("%s: %q is owed %v, want %v", keeps, name, got, owed)
			}
		}
	}
	file := snapshot(false)
	if is, err := readersIn(t.Context(), filepath.Dir(file), StreamArtifact{Name: "S", File: filepath.Base(file)}, server.InterestPolicy); err == nil {
		t.Errorf("a snapshot without its end is read as whole: %v", is)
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
	was, err := readersIn(t.Context(), "testdata", StreamArtifact{Name: "CREWLET_OLD", File: file, Bytes: is.Size()}, server.InterestPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if !was.unlisted {
		t.Error("nobody is told that what its readers are owed isn't known")
	}
	for name, want := range map[string]reader{
		"mail": {acked: server.SequencePair{Consumer: 5, Stream: 5}, delivered: server.SequencePair{Consumer: 7, Stream: 7}, out: []uint64{6, 7}},
		"feed": {acked: server.SequencePair{Stream: 9}, delivered: server.SequencePair{Stream: 9}},
	} {
		got := was.readers[name]
		slices.Sort(got.out)
		if got.config.Durable != name {
			t.Errorf("%s is configured as %q", name, got.config.Durable)
		}
		if got.config = want.config; !reflect.DeepEqual(got, want) {
			t.Errorf("%s stands at %+v, want %+v", name, got, want)
		}
	}
	if len(was.readers) != 2 {
		t.Errorf("the snapshot holds %d consumers, want 2", len(was.readers))
	}
}

// says answers for each consumer as it is told to: nothing until the question ends, that there is none, an error, or where it is.
type says struct {
	jetstream.JetStream
	silent, missing string
	refused         map[string]error

	byTurn func(asked int32) error // what is said of "a" as it is asked for the nth time, nil for silence
	asked  *atomic.Int32
}

func (s says) Consumer(ctx context.Context, _, name string) (jetstream.Consumer, error) {
	if name == "a" && s.byTurn != nil {
		if err := s.byTurn(s.asked.Add(1)); err != nil {
			return nil, err
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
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
// Whatever it says is missing is looked for as long, since a cluster answers so for one that isn't assigned yet: with nothing but silence
// after that it hasn't said that one is lost. EITHER WAY IT ENDS once none has turned up for restoreConsumersWait: that one isn't there puts
// off nothing, however seldom it is said.
//
// Mutations: take silence for one that isn't there; go by such an answer for good; forget it with the first silence;
// have it put off the end.
func TestSilenceAboutAReaderIsNoLoss(t *testing.T) {
	t.Parallel()
	one := reader{config: server.ConsumerConfig{Durable: "reader"}}
	said := func(when func(asked int32) bool) says {
		return says{asked: new(atomic.Int32), byTurn: func(asked int32) error {
			if when(asked) {
				return jetstream.ErrConsumerNotFound
			}
			return nil
		}}
	}
	seldom := func() func(int32) bool {
		var last time.Time
		return func(int32) bool {
			if !last.IsZero() && time.Since(last) < restoreConsumersWait/2 { //fixedwait:measure the stand-in answers by the bubble's clock: no claim rests on it
				return false
			}
			last = time.Now()
			return true
		}
	}
	for name, tc := range map[string]struct {
		says   says
		lost   []string
		silent bool
	}{
		"all are there":                                         {},
		"one is missing":                                        {says: says{missing: "a"}, lost: []string{"a"}},
		"nothing is said of one":                                {says: says{silent: "a"}, silent: true},
		"of one, another is gone":                               {says: says{silent: "a", missing: "b"}, silent: true},
		"one isn't there at first":                              {says: said(func(asked int32) bool { return asked <= 3 }), silent: true},
		"one is missing, and now and then nothing is said":      {says: said(func(asked int32) bool { return asked%2 == 0 }), lost: []string{"a"}},
		"every 15 seconds one isn't there, and nothing between": {says: said(seldom()), silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithTimeoutCause(t.Context(), time.Hour, errors.New("it goes on for good"))
				defer stop()
				begins := time.Now()
				lost, err := lostReaders(ctx, tc.says, "S", 1, map[string]reader{"a": one, "b": one, "c": one}, func(string) {})
				if took := time.Since(begins); took > restoreConsumersWait+time.Second { //fixedwait:measure in the test's bubble, whose clock is its own
					t.Errorf("it ends after %v, want %v at most", took, restoreConsumersWait+time.Second)
				}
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
// Mutations: wait whatever the answer is; end at one that passes; ask for one that is over; miss one that ends by itself; name the
// silent one where another has an answer.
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
		"its servers are away":       {says: says{silent: "a", refused: map[string]error{"b": offline}}, is: one, wants: offline, waits: true},
		"it is over, and says so":    {says: says{refused: map[string]error{"b": jetstream.ErrNotPullConsumer}}, is: over},
		"it is over, and is missing": {says: says{missing: "b"}, is: over},
		"it ends by itself, and has": {says: says{missing: "b"}, is: ends},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				begins := time.Now()
				lost, err := lostReaders(t.Context(), tc.says, "S", 1, map[string]reader{"a": one, "b": tc.is}, nil)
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

// turningUp answers for each consumer once its time after begins has come, and until then as is, or with silence where that is nil.
type turningUp struct {
	jetstream.JetStream
	begins time.Time
	after  map[string]time.Duration
	is     error
	asked  *atomic.Int64 // now
	most   *atomic.Int64
}

func (u turningUp) Consumer(ctx context.Context, _, name string) (jetstream.Consumer, error) {
	now := u.asked.Add(1)
	defer u.asked.Add(-1)
	for most := u.most.Load(); now > most && !u.most.CompareAndSwap(most, now); most = u.most.Load() {
	}
	// AN ANSWER TAKES A MOMENT, or no two were ever asked for at once.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Millisecond): //fixedwait:simulated the moment an answer takes
	}
	switch {
	case time.Since(u.begins) >= u.after[name]: //fixedwait:measure what the stand-in answers goes by its own clock, in the test's bubble: no claim rests on it
		return standing{}, nil
	case u.is != nil:
		return nil, u.is
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// READERS THAT TURN UP ONE AFTER THE OTHER MAY TAKE THEIR TIME, as two thousand do that a cluster assigns: the wait counts from the last
// one that did. One that is lost is found among them all the same, as long after the last one, and one that nothing is said of ends the
// restore then. Many are asked for at once, so that hundreds that are silent cost no more than a few terms, and never more than that many.
//
// Mutations: count from the beginning; take an answer that it isn't there, or silence, for one that turned up; ask for one after the
// other; for all at once; wait in silence; name each that is silent; don't count them.
func TestReadersMayTurnUpOneAfterTheOther(t *testing.T) {
	t.Parallel()
	const never, many = 1000 * time.Hour, 500
	name := func(i int) string { return fmt.Sprintf("reader-%03d", i) }
	oneByOne := map[string]time.Duration{}
	for i := range 10 {
		oneByOne[name(i)] = time.Duration(i) * (restoreConsumersWait - 10*time.Second)
	}
	last := oneByOne[name(9)]
	allAtOnce := map[string]time.Duration{}
	for i := range many {
		allAtOnce[name(i)] = 5 * time.Second
	}
	silentAll := map[string]time.Duration{}
	for i := range many {
		silentAll[name(i)] = never
	}
	and := func(all map[string]time.Duration, one string, after time.Duration) map[string]time.Duration {
		all = maps.Clone(all)
		all[one] = after
		return all
	}
	for _, tc := range []struct {
		name     string
		after    map[string]time.Duration
		is       error
		lost     []string
		silent   bool
		from, to time.Duration // how long it takes
	}{
		{name: "each after the last one, of which nothing is said", after: oneByOne, from: last, to: last + restoreConsumersWait},
		{name: "each after the last one, which aren't there", after: oneByOne, is: jetstream.ErrConsumerNotFound, from: last, to: last + time.Second},
		{name: "and one never does", after: and(oneByOne, "lost", never), is: jetstream.ErrConsumerNotFound, lost: []string{"lost"},
			from: last + restoreConsumersWait, to: last + restoreConsumersWait + time.Second},
		{name: "and nothing is ever said of one", after: and(oneByOne, "silent", never), silent: true, from: last + restoreConsumersWait,
			to: last + restoreConsumersWait + time.Second},
		{name: "and nothing is ever said of hundreds", after: silentAll, silent: true, from: restoreConsumersWait, to: restoreConsumersWait + time.Second},
		{name: "hundreds are silent for a while", after: allAtOnce, from: 5 * time.Second, to: 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				readers := map[string]reader{}
				for one := range tc.after {
					readers[one] = reader{config: server.ConsumerConfig{Durable: one}}
				}
				ctx, stop := context.WithTimeoutCause(t.Context(), time.Hour, errors.New("it goes on for good"))
				defer stop()
				says := turningUp{begins: time.Now(), after: tc.after, is: tc.is, asked: new(atomic.Int64), most: new(atomic.Int64)}
				var said []string
				lost, err := lostReaders(ctx, says, "S", 1, readers, func(line string) { said = append(said, line) })
				took := time.Since(says.begins)
				if !slices.Equal(lost, tc.lost) || errors.Is(err, context.DeadlineExceeded) != tc.silent || err != nil != tc.silent {
					t.Errorf("lost is %v (%v), want %v, and an error for silence alone: %t", lost, err, tc.lost, tc.silent)
				}
				// HOW MANY, AND ONE BY ITS NAME: hundreds of names would hide what happened.
				if err != nil {
					unheard, named := 0, 0
					for one, after := range tc.after {
						if after == never {
							unheard++
						}
						if strings.Contains(err.Error(), one) {
							named++
						}
					}
					if named != 1 || !strings.Contains(err.Error(), fmt.Sprintf(" %d of the %d consumers", unheard, len(readers))) {
						t.Errorf("the error names %d readers, want one, and that it is about %d: %v", named, unheard, err)
					}
				}
				if took < tc.from || took > tc.to {
					t.Errorf("it took %v, want %v to %v", took, tc.from, tc.to)
				}
				// WHOEVER WAITS SEES THAT IT GETS ON, or that it doesn't: a round with somebody silent takes up to restoreLookMost.
				if often := int(took / (restoreSays + 2*restoreLookMost)); len(said) < often || len(said) > 0 && !strings.Contains(said[0], fmt.Sprintf(" of its %d readers", len(readers))) {
					t.Errorf("in %v it says %q, want how many of %d are there %d times at least", took, said, len(readers), often)
				}
				if most := says.most.Load(); most > restoreAsks {
					t.Errorf("%d are asked for at once, want %d at most", most, restoreAsks)
				}
			})
		})
	}
}
