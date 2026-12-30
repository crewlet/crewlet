package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// faultyBucket fails the writes a case picks, optionally after letting them
// land — the shape of a write whose answer was lost on the way back.
type faultyBucket struct {
	jetstream.KeyValue
	fail func(ctx context.Context, value []byte) (fails, lands bool)

	// landed, when set, is told of every write that landed and was
	// answered — the instant a case can make the step AFTER a write fail.
	landed func(value []byte)
}

var errInjected = fmt.Errorf("injected: %w", nats.ErrTimeout)

func (b *faultyBucket) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	fails, lands := b.fail(ctx, value)
	if !fails {
		rev, err := b.KeyValue.Update(ctx, key, value, revision)
		if err == nil && b.landed != nil {
			b.landed(value)
		}
		return rev, err
	}
	if lands {
		if _, err := b.KeyValue.Update(ctx, key, value, revision); err != nil {
			return 0, err
		}
	}
	return 0, errInjected
}

// A CLAIM THAT FAILS PART WAY GIVES ITS RECORD BACK, SO THE RESOURCE IS
// CLAIMABLE AT ONCE — BY ITS OWNER AND BY A PEER — AND FENCING STAYS EXACT.
//
// A claim is three writes (package doc, "A claim is three writes, and the order
// carries the invariant"). A record left claiming after a failure reads as held
// to every peer and as a sibling one round trip from committing to the owner's
// retries, so the resource would be dark for a whole TTL. Each case fails one
// write, some after letting it land, then claims again at once: the claim must
// be granted, at an epoch above any token the failed call could have taken, and
// a tenure the failed call did commit must survive it.
func TestAClaimThatFailsPartWayGivesItsRecordBack(t *testing.T) {
	t.Parallel()
	// Which write a case fails, and whether it lands first.
	type write int
	const (
		theClaim    write = iota // the record, in the claiming state
		theReadBack              // the claim's own timestamp, read back by its revision
		theEpoch                 // the counter
		theCommit                // the token, into the record
	)
	cases := []struct {
		name   string
		fails  write
		lands  bool
		cancel bool
		// minted says the failed call moved the counter, which the next
		// claim is above; tenure that its tenure did commit, so a peer is
		// refused and the owner's next claim renews it at its token.
		minted, tenure bool
	}{
		// The claim landed and the caller gave up before its tenure's
		// start was read back: the read fails on the dead context with no
		// token minted, and the record is still this call's claiming one.
		{name: "the caller gave up before the read-back", fails: theReadBack, cancel: true},
		{name: "the counter cannot be advanced", fails: theEpoch},
		// The counter moved and nobody was told: that token is a gap, and
		// the next tenure is fenced above it.
		{name: "the counter moved and its answer was lost", fails: theEpoch, lands: true, minted: true},
		// The caller gave up mid-claim: the give-back is a teardown, which
		// would do nothing on the dead context.
		{name: "the caller gave up during the epoch step", fails: theEpoch, cancel: true},
		// The claiming record landed and the claim was never told: only
		// the call's own claim can say the record is its.
		{name: "the claiming record landed unannounced", fails: theClaim, lands: true},
		{name: "the commit never landed", fails: theCommit, minted: true},
		// The commit landed and its answer was lost: a TENURE, which a
		// give-back would hand to a peer while its owner may be acting on
		// it. The owner's next claim renews it.
		{name: "the commit landed unannounced", fails: theCommit, lands: true, minted: true, tenure: true},
	}
	for _, tc := range cases {
		for _, next := range []string{"the owner", "a peer"} {
			t.Run(tc.name+"/then "+next+" claims", func(t *testing.T) {
				t.Parallel()
				s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
				t.Cleanup(s.Close)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				// Exactly one write fails, the first of the kind the case
				// names; the give-back that follows is left alone.
				armed := true
				trip := func(w write) (fails, lands bool) {
					if !armed || w != tc.fails {
						return false, false
					}
					armed = false
					if tc.cancel {
						// The write fails because the caller's context ends.
						cancel()
					}
					return true, tc.lands
				}
				s.counter.kv = &faultyBucket{KeyValue: s.counter.kv,
					fail: func(context.Context, []byte) (bool, bool) { return trip(theEpoch) }}
				s.leases.kv = &faultyBucket{KeyValue: s.leases.kv,
					fail: func(_ context.Context, value []byte) (bool, bool) {
						var v leaseValue
						if err := json.Unmarshal(value, &v); err != nil {
							t.Errorf("a lease write that is not a lease record: %v", err)
							return false, false
						}
						switch {
						case v.Owner == "":
							// A tombstone: the give-back itself.
							return false, false
						case v.Epoch == claimingEpoch:
							return trip(theClaim)
						}
						return trip(theCommit)
					},
					landed: func(value []byte) {
						var v leaseValue
						if json.Unmarshal(value, &v) == nil && v.Owner != "" &&
							v.Epoch == claimingEpoch {
							// The read-back is a READ, so it is failed
							// the way a caller fails it: by giving up
							// the instant the claim it reads has landed.
							trip(theReadBack)
						}
					}}

				resource := coord.ClassSeat.Resource("ceo")
				const owner = "node-a/1"
				lease, _, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{
					Owner: owner, TTL: coordtest.LongTTL, Ungated: true,
				})
				if err == nil || lease != nil {
					t.Fatalf("the failed claim answered (%v, %v), want an error", lease, err)
				}
				if armed {
					t.Fatal("the case's write was never attempted, so it tested nothing")
				}
				var counted resourceValue
				record, err := s.counter.read.live(t.Context(), encodeResource(resource))
				if err == nil {
					err = json.Unmarshal(record.Value(), &counted)
				}
				if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
					t.Fatalf("read the counter: %v", err)
				}
				if (counted.Epoch != 0) != tc.minted {
					t.Fatalf("the failed claim left the counter at %d, want it moved: %v", counted.Epoch, tc.minted)
				}

				claimant := owner
				if next == "a peer" {
					claimant = "node-b/1"
				}
				lease, _, err = s.TryAcquire(t.Context(), resource, coord.AcquireOptions{
					Owner: claimant, TTL: coordtest.LongTTL, Ungated: true,
				})
				switch {
				case err != nil:
					t.Fatalf("%s's claim straight after answered %v — the failed claim's record "+
						"still holds the resource", next, err)
				case next == "a peer" && tc.tenure:
					if lease != nil {
						t.Fatalf("a peer took a tenure the failed call committed: %+v", *lease)
					}
				case lease == nil:
					t.Fatalf("%s's claim straight after was refused — the failed claim's "+
						"record still holds the resource", next)
				case tc.tenure && lease.Epoch != counted.Epoch:
					t.Fatalf("the owner's claim was granted at epoch %d, want its own tenure's %d", lease.Epoch,
						counted.Epoch)
				case !tc.tenure && lease.Epoch <= counted.Epoch:
					t.Fatalf("%s's claim was granted at epoch %d, want one above the %d the failed one took",
						next, lease.Epoch, counted.Epoch)
				}
			})
		}
	}
}

// A GIVE-BACK NEVER TAKES A SIBLING'S CLAIM.
//
// One owner runs several claims of one resource at once, and a record
// claiming under that owner may be a sibling's, one round trip from
// committing. The failed call gives back only the record carrying its OWN
// claim: here a sibling's claiming record stands in the bucket when the failed
// call looks, and it must still be there afterwards.
func TestAGiveBackLeavesASiblingsClaim(t *testing.T) {
	t.Parallel()
	s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
	t.Cleanup(s.Close)
	resource := coord.ClassSeat.Resource("ceo")
	sibling := leaseValue{
		Resource: resource, Owner: "node-a/1", Epoch: claimingEpoch,
		TTLNanos: int64(coordtest.LongTTL), Protocol: coord.ProtocolVersion,
		Claim: "the-sibling",
	}
	data, err := encodeValue(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.create(t.Context(), s.leases.kv, encodeResource(resource), data); err != nil {
		t.Fatalf("write the sibling's claiming record: %v", err)
	}
	mine := sibling
	mine.Claim = "this-call"
	s.abandon(t.Context(), s.leases, resource, mine, nil, nil, errors.New("the epoch step failed"))

	e, err := s.readOne(t.Context(), s.leases, resource)
	if err != nil {
		t.Fatal(err)
	}
	if e == nil || e.value.Owner != sibling.Owner || e.value.Claim != sibling.Claim {
		t.Fatalf("a give-back of this call's claim took the sibling's record: now %+v", e)
	}
}

// latePublish holds back the claiming write and answers its caller as a
// cancelled request is answered — with an error, before the server has seen
// it — so the case can deliver it AFTER the claim gave up.
type latePublish struct {
	jetstream.KeyValue
	mu       sync.Mutex
	key      string
	value    []byte
	revision uint64
	held     bool
}

func (b *latePublish) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	var v leaseValue
	if err := json.Unmarshal(value, &v); err == nil && v.Epoch == claimingEpoch && v.Owner != "" {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.held {
			b.key, b.value, b.revision, b.held = key, value, revision, true
			return 0, fmt.Errorf("injected: %w", context.Canceled)
		}
	}
	return b.KeyValue.Update(ctx, key, value, revision)
}

// A CLAIMING WRITE THAT LANDS AFTER ITS CLAIM GAVE UP IS REFUSED.
//
// A caller that gives up mid-claim stops waiting for a request the server has
// not yet processed, and the request lands after the give-back looked for it:
// a record carrying the claim that nothing would ever take back, held against
// its own owner — told unknown — for the record's whole TTL. So the give-back
// FENCES the key against that write where it has not landed, and the late
// write must be refused by the expectation it carries; the owner's next claim
// is granted. Both shapes of the claiming write: a create on a key with no
// record, and a takeover of a released one.
func TestAClaimingWriteThatLandsAfterItsClaimGaveUpIsRefused(t *testing.T) {
	t.Parallel()
	for _, takeover := range []bool{false, true} {
		name := "a create"
		if takeover {
			name = "a takeover"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
			t.Cleanup(s.Close)
			resource := coord.ClassSeat.Resource("ceo")
			const owner = "node-a/1"
			opts := coord.AcquireOptions{Owner: owner, TTL: coordtest.LongTTL, Ungated: true}
			if takeover {
				first, _, err := s.TryAcquire(t.Context(), resource, opts)
				if err != nil || first == nil {
					t.Fatalf("the first tenure: (%v, %v)", first, err)
				}
				if ok, err := s.Release(t.Context(), resource, owner, first.Epoch); err != nil || !ok {
					t.Fatalf("release it: (%v, %v)", ok, err)
				}
			}
			late := &latePublish{KeyValue: s.leases.kv}
			s.leases.kv = late

			if lease, _, err := s.TryAcquire(t.Context(), resource, opts); err == nil || lease != nil {
				t.Fatalf("the claim whose write was held back answered (%v, %v), want an error",
					lease, err)
			}
			late.mu.Lock()
			held := late.held
			late.mu.Unlock()
			if !held {
				t.Fatal("no claiming write was held back, so this case tested nothing")
			}
			// THE REQUEST REACHES THE SERVER NOW, after the claim gave up.
			if _, err := late.KeyValue.Update(t.Context(), late.key, late.value, late.revision); err == nil {
				t.Fatal("a claiming write that landed after its claim gave up was accepted — " +
					"a record carrying the claim that nothing will ever take back")
			}
			lease, _, err := s.TryAcquire(t.Context(), resource, opts)
			if err != nil || lease == nil {
				t.Fatalf("the owner's next claim answered (%v, %v), want it granted", lease, err)
			}
		})
	}
}
