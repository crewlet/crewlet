package kv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// oldLeader is a leader of a bucket's stream that was replaced and hasn't heard, as those that read
// one key meet it.
type oldLeader struct {
	held *jsapitest.Held
	// left is how many reads it still answers, with what it held of the key as it was made. The
	// others hear the truth.
	left atomic.Int64
}

// oldLeaderOf is one of kv's that holds of key what the bucket does now.
func oldLeaderOf(t *testing.T, ns *server.Server, kv jetstream.KeyValue, key string) *oldLeader {
	t.Helper()
	nc, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	ask, err := json.Marshal(server.JSApiMsgGetRequest{LastFor: bucketSubjects(kv) + key})
	if err != nil {
		t.Fatal(err)
	}
	holds, err := nc.RequestWithContext(t.Context(), jsapitest.MsgGet(bucketStream(kv)), ask)
	if err != nil {
		t.Fatal(err)
	}
	old := &oldLeader{held: jsapitest.Hold(t, ns, jsapitest.MsgGet(bucketStream(kv)))}
	go func() {
		for {
			asked, err := old.held.Next(t.Context())
			if err != nil {
				return
			}
			if old.left.Add(-1) >= 0 && bytes.Equal(asked.Request(), ask) {
				_ = asked.Say(holds.Data)
			} else {
				_ = asked.Pass()
			}
		}
	}()
	return old
}

// A NODE READS NOTHING FROM BEFORE ITS OWN WRITE, whatever the write was: a leader that was replaced
// answers from before it for a while, and what it said of the stream's end may still be good as the
// write goes to the next one. What it says is held to the write, and a copy that has it answers.
//
// Mutations: in [settledBucket.settle] tell the proof of no write; write past it, as the handle's own
// Put, Delete or Purge do.
func TestANodeReadsNothingFromBeforeItsOwnWrite(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, "own")
	bucket := f.budgets
	put := func(t *testing.T, key, value string) uint64 {
		t.Helper()
		revision, err := bucket.Put(t.Context(), key, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	for i, tc := range []struct {
		name   string
		before func(t *testing.T, key string)                         // what the old leader holds
		write  func(ctx context.Context, key string, at uint64) error // over it, at its revision
		want   string                                                 // what the key holds then, "" for nothing
	}{
		{name: "a put", want: "new", write: func(ctx context.Context, key string, _ uint64) error {
			_, err := bucket.Put(ctx, key, []byte("new"))
			return err
		}},
		{name: "an update", want: "new", write: func(ctx context.Context, key string, at uint64) error {
			_, err := bucket.Update(ctx, key, []byte("new"), at)
			return err
		}},
		{name: "a delete", write: func(ctx context.Context, key string, _ uint64) error {
			return bucket.Delete(ctx, key)
		}},
		{name: "a delete at its revision", write: func(ctx context.Context, key string, at uint64) error {
			return bucket.Delete(ctx, key, lastRevision(at))
		}},
		{name: "a purge", write: func(ctx context.Context, key string, _ uint64) error {
			return bucket.Purge(ctx, key)
		}},
		{name: "a create over a delete", want: "new",
			before: func(t *testing.T, key string) {
				t.Helper()
				if err := bucket.Delete(t.Context(), key); err != nil {
					t.Fatal(err)
				}
			},
			write: func(ctx context.Context, key string, _ uint64) error {
				_, err := createKey(ctx, f.js, bucket, key, []byte("new"), nil)
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// ONE IN TWENTY IS ENOUGH: on a box as slow as that the write may be old before it is read back.
			var got string
			for try := range 20 {
				key := fmt.Sprintf("k%d-%d", i, try)
				at := put(t, key, "old")
				if tc.before != nil {
					tc.before(t, key)
				}
				old := oldLeaderOf(t, ns, bucket, key)
				if err := tc.write(t.Context(), key, at); err != nil {
					t.Fatal(err)
				}
				const answers = 2
				old.left.Store(answers)
				kve, err := f.get(t.Context(), bucket, key)
				old.held.Release()
				switch {
				case old.left.Load() == answers:
					t.Fatal("the read asked nobody who leads, so the case says nothing")
				case errors.Is(err, jetstream.ErrKeyNotFound):
					got = ""
				case err != nil:
					t.Fatalf("read back: %v", err)
				default:
					got = string(kve.Value())
				}
				if got == tc.want {
					return
				}
			}
			t.Errorf("after the node's own write the key reads %q, want %q", got, tc.want)
		})
	}
}

// madeAnew deletes the stream of kv and makes it again as it was set, with nothing in it.
func madeAnew(t *testing.T, client jetstream.JetStream, kv jetstream.KeyValue) {
	t.Helper()
	stream, err := client.Stream(t.Context(), bucketStream(kv))
	if err != nil {
		t.Fatal(err)
	}
	if err = client.DeleteStream(t.Context(), bucketStream(kv)); err != nil {
		t.Fatal(err)
	}
	if _, err = client.CreateStream(t.Context(), stream.CachedInfo().Config); err != nil {
		t.Fatal(err)
	}
}

// A BUCKET MADE ANEW IS READ AT ONCE by a node that goes on: it counts from one again, below what the
// node wrote to the one before it, which says nothing of this one. Held to that, a read would ask again
// every tenth of a second for three seconds, and a claim or a renewal with less left would be lost.
//
// COUNTED IN MESSAGES, not in time: sixty and more go out in those three seconds.
//
// Mutations: [settledBucket.of] leaves the bucket the proof it had, which knows no stream; [raiseAge]
// answers facts without theirs; or [jsapi.Proof] holds a later stream to the end of the one before it.
func TestABucketMadeAnewIsReadAtOnce(t *testing.T) {
	t.Parallel()
	const most = 30
	const owner = "node-a:1"
	// onlyWrote is a node whose first question about the bucket comes once that was made anew.
	onlyWrote := func(t *testing.T, l *lane) *coord.Lease {
		t.Helper()
		for range 50 {
			if _, err := l.kv.Put(t.Context(), "k", []byte("old")); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	finds := func(t *testing.T, l *lane) error {
		t.Helper()
		if _, err := l.read.last(t.Context(), "k"); !errors.Is(err, jetstream.ErrKeyNotFound) {
			return fmt.Errorf("the key reads %w, want absent", err)
		}
		return nil
	}
	for name, tc := range map[string]struct {
		duties bool
		before func(t *testing.T, l *lane) *coord.Lease
		after  func(t *testing.T, s *Store, held *coord.Lease) error
	}{
		"a first read, by a node that only wrote": {before: onlyWrote,
			after: func(t *testing.T, s *Store, _ *coord.Lease) error { t.Helper(); return finds(t, s.leases) }},
		"a first read of a bucket whose age was raised": {duties: true, before: onlyWrote,
			after: func(t *testing.T, s *Store, _ *coord.Lease) error { t.Helper(); return finds(t, s.duties) }},
		"a renewal": {
			after: func(t *testing.T, s *Store, held *coord.Lease) error {
				t.Helper()
				if ok, err := s.Renew(t.Context(), knownSeat(0), owner, held.Epoch, knownTTL); err != nil || ok {
					return fmt.Errorf("Renew = (%v, %w), want the lease gone", ok, err)
				}
				return nil
			},
		},
		"another's claim": {
			after: func(t *testing.T, s *Store, held *coord.Lease) error {
				t.Helper()
				if won := claimUngated(t.Context(), t, s, knownSeat(0), "node-b:1", knownTTL); won.Epoch <= held.Epoch {
					return fmt.Errorf("won at epoch %d, want one past %d", won.Epoch, held.Epoch)
				}
				return nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, nc := embeddedServer(t)
			const prefix = "anew"
			if _, err := jsOf(nc).CreateKeyValue(t.Context(), jetstream.KeyValueConfig{
				Bucket: prefix + dutiesSuffix, TTL: time.Hour}); err != nil { // Younger than the longest duty.
				t.Fatal(err)
			}
			s := openStoreAt(t, jsOf(nc), InProcess, knownTTL, prefix)
			of := s.leases
			if tc.duties {
				of = s.duties
			}
			var held *coord.Lease
			if tc.before != nil {
				held = tc.before(t, of)
			} else {
				for n := range 5 { // The stream's end is past what the one made anew will reach.
					claimUngated(t.Context(), t, s, knownSeat(n+1), owner, knownTTL)
				}
				held = claimUngated(t.Context(), t, s, knownSeat(0), owner, knownTTL)
			}
			madeAnew(t, jsOf(nc), of.kv)
			var err error
			if sent := published(nc, func() { err = tc.after(t, s, held) }); sent > most {
				t.Errorf("it took %d messages, want %d at most", sent, most)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// A REMOVAL IS STORED AS THE CLIENT'S OWN IS, header for header, though this package publishes it itself:
// a purge without its rollup would leave the key's history behind it in a bucket that keeps one.
//
// Mutation: purge with no rollup.
func TestARemovalIsStoredAsTheClientsOwnIs(t *testing.T) {
	t.Parallel()
	_, nc := embeddedServer(t)
	client := jsOf(nc)
	ours := openFleetForTest(t, nc, "removal").budgets
	theirs, err := client.KeyValue(t.Context(), ours.Bucket())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.Stream(t.Context(), bucketStream(ours))
	if err != nil {
		t.Fatal(err)
	}
	for name, remove := range map[string]func(jetstream.KeyValue, string) error{
		"a delete": func(kv jetstream.KeyValue, key string) error { return kv.Delete(t.Context(), key) },
		"a purge":  func(kv jetstream.KeyValue, key string) error { return kv.Purge(t.Context(), key) },
	} {
		stored := map[string]nats.Header{}
		for key, kv := range map[string]jetstream.KeyValue{"ours": ours, "theirs": theirs} {
			if err := remove(kv, key); err != nil {
				t.Fatal(err)
			}
			msg, err := stream.GetLastMsgForSubject(t.Context(), bucketSubjects(ours)+key)
			if err != nil {
				t.Fatal(err)
			}
			for _, said := range []string{server.JSStream, server.JSSubject, server.JSSequence, server.JSTimeStamp} {
				msg.Header.Del(said) // The server's own words beside a message, none of them stored.
			}
			stored[key] = msg.Header
		}
		if len(stored["theirs"]) == 0 || !maps.EqualFunc(stored["ours"], stored["theirs"], slices.Equal) {
			t.Errorf("%s is stored with %v, the client's own with %v", name, stored["ours"], stored["theirs"])
		}
	}
}

// aWriteBehind answers every read by key of kv as a leader does that has not heard of the newest write
// to it: twice with what the key held before, then with what it holds. It answers how often it did.
func aWriteBehind(t *testing.T, ns *server.Server, kv jetstream.KeyValue) *atomic.Int64 {
	t.Helper()
	held := jsapitest.Hold(t, ns, jsapitest.MsgGet(bucketStream(kv)))
	var behind atomic.Int64
	type of struct {
		holds []byte
		times int
	}
	go func() {
		last := map[string]of{} // by question, which names the key
		for {
			asked, err := held.Next(t.Context())
			if err != nil {
				return
			}
			now, err := asked.Truth()
			if err != nil {
				return
			}
			key := string(asked.Request())
			if was, ok := last[key]; ok && !bytes.Equal(was.holds, now) && was.times < 2 {
				last[key] = of{was.holds, was.times + 1}
				behind.Add(1)
				now = was.holds
			} else {
				last[key] = of{holds: now}
			}
			_ = asked.Say(now)
		}
	}()
	return &behind
}

// A SEAT'S WHOLE LIFE GOES RIGHT THROUGH A LEADER THAT IS A WRITE BEHIND, read over either of the
// store's connections: a claim takes its own read-back, a renewal finds its tenure, and a seat that
// was given back is nobody's as soon as it is asked for, though the connection that asks isn't the
// one that gave it back. So does a hold of a browser, whose end reads its own instant back.
//
// Mutations: give the handle over the other connection a proof of its own ([settledBucket.over]); in
// [settledBucket.settle] tell the proof of no write.
func TestASeatsLifeGoesRightThroughALeaderAWriteBehind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ns, nc := embeddedServer(t)
	s := openStore(t, nc, knownTTL)
	seats, duties := aWriteBehind(t, ns, s.leases.kv), aWriteBehind(t, ns, s.duties.kv)
	seat := knownSeat(0)
	var most int64
	for round := range 5 { // of which one is enough on a box where a write is old before it is read back
		owner := fmt.Sprintf("node-%d:1", round)
		lease := claimUngated(ctx, t, s, seat, owner, knownTTL)
		if at, err := s.Get(ctx, seat); err != nil || at == nil || at.Owner != owner || at.Epoch != lease.Epoch {
			t.Fatalf("round %d: the seat claimed by %s reads as %+v, %v", round, owner, at, err)
		}
		if ok, err := s.Release(ctx, seat, owner, lease.Epoch); err != nil || !ok {
			t.Fatalf("round %d: give the seat back = (%v, %v)", round, ok, err)
		}
		if at, err := s.Get(ctx, seat); err != nil || at != nil {
			t.Fatalf("round %d: the seat that was given back reads as %+v, %v; want nobody's", round, at, err)
		}
		launch := uuid.New()
		take := controlTake(launch)
		control, taken, err := s.TakeBrowserControl(ctx, take, knownTTL)
		if err != nil || taken != coord.ControlTaken {
			t.Fatalf("round %d: take the browser = (%q, %v)", round, taken, err)
		}
		after, ok, err := s.EndBrowserControl(ctx, launch, take.Owner, control.Current.Epoch, coord.ControlReleased)
		if _, held := after.Held(); err != nil || !ok || held {
			t.Fatalf("round %d: end the hold = (%+v, %v, %v), want it over", round, after, ok, err)
		}
		most = max(most, min(seats.Load(), duties.Load()))
	}
	if most == 0 {
		t.Error("no read met the leader that is behind, so the case says nothing")
	}
}

// unanswered is a client whose writes are stored and never acknowledged.
type unanswered struct{ jetstream.JetStream }

func (u unanswered) PublishMsg(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	if _, err := u.JetStream.PublishMsg(ctx, m, opts...); err != nil {
		return nil, err
	}
	return nil, errAnswerLost
}

// unansweredBucket is a handle of such a client's.
type unansweredBucket struct{ jetstream.KeyValue }

func (u unansweredBucket) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if _, err := u.KeyValue.Put(ctx, key, value); err != nil {
		return 0, err
	}
	return 0, errAnswerLost
}

// A WRITE WHOSE ANSWER WAS LOST ENDS THE LEADER'S WORD, since it may be stored at a revision nobody
// told: the next read asks where the stream ends, and doesn't go by a word from before it.
//
// Mutation: in [settledBucket.settle] end the word on a refusal alone.
func TestAWriteWithNoAnswerEndsTheLeadersWord(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, "lost")
	told, ok := f.budgets.(settledBucket)
	if !ok {
		t.Fatalf("the fleet's bucket is a %T", f.budgets)
	}
	lost := told.over(unanswered{told.js}, unansweredBucket{told.KeyValue})
	infos := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(told)))
	go func() {
		for {
			asked, err := infos.Next(t.Context())
			if err != nil {
				return
			}
			_ = asked.Pass()
		}
	}()
	for name, write := range map[string]func(ctx context.Context, key string, at uint64) error{
		"a put": func(ctx context.Context, key string, _ uint64) error {
			_, err := lost.Put(ctx, key, []byte("new"))
			return err
		},
		"an update": func(ctx context.Context, key string, at uint64) error {
			_, err := lost.Update(ctx, key, []byte("new"), at)
			return err
		},
		"a delete": func(ctx context.Context, key string, _ uint64) error { return lost.Delete(ctx, key) },
	} {
		// asks is how often a read of key asks for the leader's word.
		asks := func(key string) int {
			t.Helper()
			before := infos.Count()
			if _, err := f.get(t.Context(), told, key); err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
				t.Fatal(err)
			}
			return infos.Count() - before
		}
		byWord := false
		for i := 0; i < 100 && !byWord; i++ { // one is enough on a box where a word is over before it is used
			key := fmt.Sprintf("k-%s-%d", name[len(name)-3:], i)
			at, err := told.Put(t.Context(), key, []byte("old"))
			if err != nil {
				t.Fatal(err)
			}
			asks("other")
			byWord = asks(key) == 0
			if err := write(t.Context(), key, at); !errors.Is(err, errAnswerLost) {
				t.Fatalf("%s with no answer = %v, want %v", name, err, errAnswerLost)
			}
			if asks(key) == 0 {
				t.Errorf("after %s whose answer was lost a read went by the word from before it", name)
			}
		}
		if !byWord {
			t.Errorf("%s: no read before it went by the leader's word, so the case says nothing", name)
		}
	}
}

// A RECORD THAT ANOTHER WROTE SINCE IS NOT THIS CALLER'S READ-BACK: a claim that was taken over goes
// round, and a hold's end that a later take covered tells of the take, never of its record's instant
// as if it were its own.
//
// Mutations: in [Store.claimedAt], and in [Store.endedAt], take the record of whatever revision.
func TestAReadBackIsOfTheCallersOwnRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ns, nc := embeddedServer(t)
	s := openStore(t, nc, knownTTL)
	peer := peerOf(t, ns, s)
	seat := knownSeat(0)
	lease := claimUngated(ctx, t, s, seat, "node-a:1", knownTTL)
	claimed, err := s.readOne(ctx, s.leases, seat)
	if err != nil || claimed == nil {
		t.Fatalf("read the claim = %+v, %v", claimed, err)
	}
	if _, taken, err := s.claimedAt(ctx, s.leases, seat, claimed.revision); err != nil || taken {
		t.Fatalf("the claim's own record reads back as taken %v, %v; want the caller's", taken, err)
	}
	if ok, err := peer.Renew(ctx, seat, "node-a:1", lease.Epoch, knownTTL); err != nil || !ok {
		t.Fatalf("renew it elsewhere = (%v, %v)", ok, err)
	}
	if _, taken, err := s.claimedAt(ctx, s.leases, seat, claimed.revision); err != nil || !taken {
		t.Errorf("a record written since reads back as taken %v, %v; want taken", taken, err)
	}

	launch := uuid.New()
	take := controlTake(launch)
	control, taken, err := s.TakeBrowserControl(ctx, take, knownTTL)
	if err != nil || taken != coord.ControlTaken {
		t.Fatalf("take the browser = (%q, %v)", taken, err)
	}
	if _, ok, err := s.EndBrowserControl(ctx, launch, take.Owner, control.Current.Epoch,
		coord.ControlReleased); err != nil || !ok {
		t.Fatalf("end the hold = (%v, %v)", ok, err)
	}
	resource := coord.BrowserControlResource(launch)
	tombstone, err := s.readOne(ctx, s.duties, resource)
	if err != nil || tombstone == nil {
		t.Fatalf("read the end = %+v, %v", tombstone, err)
	}
	take.Owner.Take = uuid.New()
	next, taken, err := peer.TakeBrowserControl(ctx, take, knownTTL)
	if err != nil || taken != coord.ControlTaken {
		t.Fatalf("take it again elsewhere = (%q, %v)", taken, err)
	}
	got, ok, err := s.endedAt(ctx, launch, tombstone.revision)
	if held, live := got.Held(); err != nil || !ok || !live || held.Epoch != next.Current.Epoch {
		t.Errorf("an end that a later take covered = (%+v, %v, %v), want the take's hold at epoch %d", got, ok, err,
			next.Current.Epoch)
	}
}
