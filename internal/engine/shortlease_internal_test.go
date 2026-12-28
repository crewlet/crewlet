package engine

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
)

var testLease = shortLease{resource: "test/one", on: "the work", ttl: time.Minute, wait: 10 * time.Second}

// ONE HOLDS IT AT A TIME: the next waits, no longer than it said, and has it as soon as it is
// given back. A node that died at the work holds it up no longer than the lease lives.
func TestAShortLeaseIsHeldByOneAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmem.New()
		take := func(owner string, l shortLease) (func(), time.Duration, error) {
			began := time.Now()
			release, err := takeShortLease(t.Context(), store, owner, l)
			return release, time.Since(began), err
		}
		release, _, err := take("a", testLease)
		if err != nil {
			t.Fatal(err)
		}
		if _, took, err := take("b", testLease); !errors.Is(err, errLeaseHeld) || took < testLease.wait || took > testLease.wait+shortLeasePoll {
			t.Errorf("while it is held the next is told %v after %s", err, took)
		}
		other := testLease
		other.resource = "test/two"
		if _, took, err := take("b", other); err != nil || took != 0 {
			t.Errorf("another piece of work waits %s for it: %v", took, err)
		}

		time.AfterFunc(3*time.Second, release)
		if _, took, err := take("b", testLease); err != nil || took < 3*time.Second || took > 3*time.Second+shortLeasePoll {
			t.Errorf("the next has it %s after it asked, with %v, and it was given back after 3s", took, err)
		}
		patient := testLease
		patient.wait = 2 * testLease.ttl
		if _, took, err := take("c", patient); err != nil || took < testLease.ttl || took > testLease.ttl+shortLeasePoll {
			t.Errorf("one that nobody gives back is had after %s, with %v", took, err)
		}
	})
}

// WHOEVER LEAVES GIVES IT BACK all the same, and one who leaves while it waits is let go at once.
func TestAShortLeaseIsGivenBackByWhoeverLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmem.New()
		asking, leave := context.WithCancel(t.Context())
		release, err := takeShortLease(asking, store, "a", testLease)
		if err != nil {
			t.Fatal(err)
		}
		const stays = 5 * shortLeasePoll / 2
		leaving, stop := context.WithTimeout(t.Context(), stays)
		defer stop()
		began := time.Now()
		if _, err := takeShortLease(leaving, store, "b", testLease); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != stays {
			t.Errorf("one who left after %s is told %v after %s", stays, err, time.Since(began))
		}
		leave()
		release()
		began = time.Now()
		if _, err := takeShortLease(t.Context(), store, "b", testLease); err != nil || time.Since(began) != 0 {
			t.Errorf("after whoever held it left, the next has it %s later, with %v", time.Since(began), err)
		}
	})
}

// awayStore is a coordination store that does not answer.
type awayStore struct{ coord.Backend }

var errAway = errors.New("no leader")

func (awayStore) TryAcquire(context.Context, string, coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {
	return nil, "", errAway
}

// A STORE THAT DOES NOT ANSWER HOLDS NOTHING, and is not taken for another holder.
func TestAShortLeaseOfAStoreThatIsAway(t *testing.T) {
	t.Parallel()
	if _, err := takeShortLease(t.Context(), awayStore{}, "a", testLease); !errors.Is(err, errAway) || errors.Is(err, errLeaseHeld) {
		t.Errorf("it is told as %v", err)
	}
}

// askedStore is a coordination store that notes how it was last asked for a lease.
type askedStore struct {
	coord.Backend
	last coord.AcquireOptions
}

func (s *askedStore) TryAcquire(ctx context.Context, resource string, o coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {
	s.last = o
	return s.Backend.TryAcquire(ctx, resource, o)
}

// A ROLLING UPGRADE HOLDS NONE UP: the older build's nodes have no say in who takes one.
func TestAShortLeaseIsHadInARollingUpgrade(t *testing.T) {
	t.Parallel()
	store := &askedStore{Backend: coordmem.New()}
	if _, err := takeShortLease(t.Context(), store, "a", testLease); err != nil {
		t.Fatal(err)
	}
	if o := store.last; !o.Ungated || o.Owner != "a" || o.TTL != testLease.ttl {
		t.Errorf("it is asked for as %+v", o)
	}
}
