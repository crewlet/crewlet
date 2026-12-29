package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// productionSeatTTL is the seat lease TTL a fleet runs on unless
// coordination.lease_ttl_seconds says otherwise (seat.SeatLeaseTTL, restated
// because this package must not import the seat layer).
const productionSeatTTL = 45 * time.Second

// TestEveryEngineDutyIsHonouredBesideTheProductionSeatTTL pins why the duty
// bucket exists, at the seat TTL a fleet really runs: in the seat lease bucket
// at 45 s every one of these duties would be refused, and the fleet would never
// sweep, retire a mailbox, reconcile an integration or prune a room. The
// contract suite's duty cases run at coordtest.LongTTL.
func TestEveryEngineDutyIsHonouredBesideTheProductionSeatTTL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, embeddedNATS(t), productionSeatTTL)

	for _, duty := range []struct {
		name string
		ttl  time.Duration
	}{
		{"scheduler", 30 * time.Second},
		{"integration-reconcile", 4*time.Minute + 30*time.Second},
		{"setup-provision-github", 5 * time.Minute},
		{"maintenance", 45 * time.Minute},
		{"chat-prune", coord.MaxDutyTTL},
	} {
		resource := coord.WorkerResource(duty.name)
		lease, _, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{
			Owner: "node-a:1", TTL: duty.ttl, Ungated: true,
		})
		if err != nil || lease == nil {
			t.Fatalf("claim %s at %v beside a %v seat bucket = (%v, %v)",
				resource, duty.ttl, productionSeatTTL, lease, err)
		}
		if ok, err := s.Renew(ctx, resource, "node-a:1", lease.Epoch, duty.ttl); err != nil || !ok {
			t.Fatalf("renew %s at %v = (%v, %v)", resource, duty.ttl, ok, err)
		}
	}

	// The seat lease bucket keeps its own ceiling: moving duties out of it
	// widened nothing for seats.
	_, _, err := s.TryAcquire(ctx, "seat:ceo", coord.AcquireOptions{
		Owner: "node-a:1", TTL: productionSeatTTL + time.Second,
	})
	if !errors.Is(err, errTTLTooLong) {
		t.Fatalf("a seat claim above the seat bucket's TTL = %v, want errTTLTooLong", err)
	}
}

// trackerClaimTTL is the TTL the tracker claims its walks at (worklet.ClaimTTL),
// restated because this package must not import the tracker.
const trackerClaimTTL = 60 * time.Second

// TestEveryCallerClaimIsHonouredBesideTheProductionSeatTTL is the same for a
// class the fleet does not own — the tracker's walk claims — at the TTL its
// caller sized it to. In the seat lease bucket at 45 s both would be refused,
// and a cross-project move or merge would fail before its first append; the
// contract suite's seat bucket (coordtest.LongTTL) is longer than either.
func TestEveryCallerClaimIsHonouredBesideTheProductionSeatTTL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, embeddedNATS(t), productionSeatTTL)

	for _, claim := range []struct {
		resource string
		ttl      time.Duration
	}{
		{"move:t", trackerClaimTTL},
		{"merge:t", trackerClaimTTL},
	} {
		lease, refused, err := s.TryAcquire(ctx, claim.resource, coord.AcquireOptions{
			Owner: "node-a/1", TTL: claim.ttl,
		})
		if err != nil || lease == nil {
			t.Fatalf("claim %s at %v beside a %v seat bucket = (%v, %q, %v)",
				claim.resource, claim.ttl, productionSeatTTL, lease, refused, err)
		}
		if ok, err := s.Renew(ctx, claim.resource, "node-a/1", lease.Epoch, claim.ttl); err != nil || !ok {
			t.Fatalf("renew %s at %v = (%v, %v)", claim.resource, claim.ttl, ok, err)
		}
	}

	// Presence keeps the seat bucket's ceiling, as the seats do.
	_, _, err := s.TryAcquire(ctx, coord.NodeResource("node-a"), coord.AcquireOptions{
		Owner: "node-a:1", TTL: productionSeatTTL + time.Second, Ungated: true,
	})
	if !errors.Is(err, errTTLTooLong) {
		t.Fatalf("a presence claim above the seat bucket's TTL = %v, want errTTLTooLong", err)
	}
}

// The duty bucket's age is raised to cover the longest duty and never lowered,
// because a lowered age would have the broker reap a peer's live long duty. The
// raise changes nothing else: what the bucket carries of its copies stays on it.
func TestTheDutyBucketAgeIsOnlyEverRaised(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	for _, tc := range []struct {
		name     string
		existing time.Duration
		want     time.Duration
	}{
		{"a younger bucket is raised to the ceiling", time.Hour, coord.MaxDutyTTL},
		{"an older bucket keeps its age", 2 * coord.MaxDutyTTL, 2 * coord.MaxDutyTTL},
		{"a bucket with no age keeps none", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			prefix := fmt.Sprintf("t%d", bucketSeq.Add(1))
			if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{
				Bucket: prefix + dutiesSuffix, TTL: tc.existing, Metadata: map[string]string{"crewlet.said": "by somebody"},
			}); err != nil {
				t.Fatalf("pre-create the duty bucket: %v", err)
			}
			s, err := Open(ctx, jsOf(nc), jsOf(nc), Config{TTL: productionSeatTTL, BucketPrefix: prefix, Reach: InProcess})
			if err != nil {
				t.Fatalf("Open over an existing duty bucket: %v", err)
			}
			status, err := s.duties.kv.Status(ctx)
			if err != nil {
				t.Fatalf("duty bucket status: %v", err)
			}
			if got := status.TTL(); got != tc.want {
				t.Fatalf("duty bucket age after Open = %v, want %v", got, tc.want)
			}
			if stream, err := js.Stream(ctx, "KV_"+s.duties.kv.Bucket()); err != nil || stream.CachedInfo().Config.Metadata["crewlet.said"] != "by somebody" {
				t.Fatalf("what the duty bucket carried is gone after Open (%v)", err)
			}
		})
	}

	// And a bucket nobody has made yet is made at the ceiling.
	s := openStore(t, nc, productionSeatTTL)
	status, err := s.duties.kv.Status(context.Background())
	if err != nil {
		t.Fatalf("duty bucket status: %v", err)
	}
	if got := status.TTL(); got != coord.MaxDutyTTL {
		t.Fatalf("a fresh duty bucket's age = %v, want coord.MaxDutyTTL (%v)", got, coord.MaxDutyTTL)
	}
}

// rawLease reads a record back the way the store wrote it.
func rawLease(ctx context.Context, t *testing.T, l *lane, resource string) leaseValue {
	t.Helper()
	kve, err := l.kv.Get(ctx, encodeResource(resource))
	if err != nil {
		t.Fatalf("read %s from %s: %v", resource, l.kv.Bucket(), err)
	}
	var v leaseValue
	if err := json.Unmarshal(kve.Value(), &v); err != nil {
		t.Fatalf("decode %s: %v", resource, err)
	}
	return v
}

// Every lease outside seats and presence — a duty, a class a caller owns — is
// written and read in the duty bucket alone, so a seat or presence listing
// never meets one, another class's listing never opens the seat bucket, and
// the gate's view of that bucket takes in none of their writes.
func TestEveryLeaseOutsideSeatsAndPresenceLivesInTheDutyBucketAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		resource string
		class    coord.Class
		ungated  bool
	}{
		{coord.WorkerResource("scheduler"), coord.ClassWorker, true},
		{"move:task-1", coord.Class("move"), false},
	} {
		t.Run(string(tc.class), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := openStore(t, embeddedNATS(t), time.Minute)

			lease, _, err := s.TryAcquire(ctx, tc.resource, coord.AcquireOptions{
				Owner: "node-a:1", TTL: 30 * time.Second, Ungated: tc.ungated,
			})
			if err != nil || lease == nil {
				t.Fatalf("claim %s = (%v, %v)", tc.resource, lease, err)
			}
			if got := rawLease(ctx, t, s.duties, tc.resource); got.Owner != "node-a:1" {
				t.Fatalf("duty bucket record owner of %s = %q, want node-a:1", tc.resource, got.Owner)
			}
			if _, err := s.leases.kv.Get(ctx, encodeResource(tc.resource)); !errors.Is(err, jetstream.ErrKeyNotFound) {
				t.Fatalf("seat lease bucket read of %s = %v, want ErrKeyNotFound", tc.resource, err)
			}
			if got, err := s.Get(ctx, tc.resource); err != nil || got == nil || got.Owner != "node-a:1" {
				t.Fatalf("Get(%s) = (%v, %v), want node-a:1's lease", tc.resource, got, err)
			}
			if live, err := s.ListLive(ctx, tc.class); err != nil || len(live) != 1 {
				t.Fatalf("ListLive(%s) = (%v, %v), want the one lease", tc.class, live, err)
			}
			if seats, err := s.ListLive(ctx, coord.ClassSeat); err != nil || len(seats) != 0 {
				t.Fatalf("ListLive(seat) = (%v, %v), want none", seats, err)
			}
			if owned, err := s.ListOwned(ctx, "node-a:1"); err != nil || len(owned) != 1 {
				t.Fatalf("ListOwned = (%v, %v), want the one lease", owned, err)
			}
		})
	}
}

// A BUCKET'S AGE IS RAISED ONLY ON ITS LEADER'S WORD: an update writes the stream's whole
// configuration back, and a member that names no leader may know an older one. So a start that has
// nothing to raise takes the member's, and one that has says which bucket, what it wanted to raise,
// and that nobody leads; the bucket stays as it was.
//
// Mutation: in [raiseAge] write back the facts it is given.
func TestABucketsAgeIsRaisedOnlyOnItsLeadersWord(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	js := jsOf(nc)
	for _, tc := range []struct {
		name   string
		age    time.Duration
		raised bool
	}{
		{"nothing to raise", coord.MaxDutyTTL, false},
		{"younger than the ceiling", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prefix := fmt.Sprintf("t%d", bucketSeq.Add(1))
			bucket := prefix + dutiesSuffix
			if _, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bucket, TTL: tc.age}); err != nil {
				t.Fatalf("make the duty bucket: %v", err)
			}
			nobody := jsapitest.UnledAll(t, ns, jsapitest.StreamInfo("KV_"+bucket))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // which ends the wait for a leader
			defer cancel()
			_, err := Open(ctx, js, js, Config{TTL: productionSeatTTL, BucketPrefix: prefix, Reach: InProcess})
			switch {
			case !tc.raised && err != nil:
				t.Fatalf("a start with nothing to raise: %v", err)
			case tc.raised && err == nil:
				t.Fatal("the age was raised on the word of a member that names no leader")
			}
			for _, want := range []string{bucket, "1h0m0s", coord.MaxDutyTTL.String(), "no leader at the moment"} {
				if tc.raised && !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not say %q", err, want)
				}
			}
			nobody.Release()
			if set, err := jsapi.LookupStream(t.Context(), js, "KV_"+bucket); err != nil || set.Config.MaxAge != tc.age {
				t.Errorf("the bucket keeps its records for %+v, %v; want the %v it had", set, err, tc.age)
			}
		})
	}
}
