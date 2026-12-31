package keyring_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/keyring"
)

// ring is a ring as this suite spells one.
type ring struct{ active string }

// errNoKey is what active refuses an empty ring with.
var errNoKey = errors.New("no active key")

// counted derives a ring's active key, counting how often it was asked to.
func counted(times *int) func(ring) (string, error) {
	return func(r ring) (string, error) {
		*times++
		if r.active == "" {
			return "", errNoKey
		}
		return "derived of " + r.active, nil
	}
}

// WHAT IS BUILT ON A RING FOLLOWS IT, AND DERIVES ONCE FOR EACH CHANGE: every
// signature takes the derived key, so a derivation per use would be paid on
// every record of every log.
func TestWhatIsDerivedFollowsTheRing(t *testing.T) {
	t.Parallel()
	live, times := keyring.NewLive(ring{active: "k1"}), 0
	derived, err := keyring.Derive(live, counted(&times))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := derived.Get(); got != "derived of k1" {
			t.Fatalf("under k1 it works with %q", got)
		}
	}
	if times != 1 {
		t.Errorf("an unchanged ring was derived from %d times, want once", times)
	}
	before := derived.Version()
	live.Replace(ring{active: "k2"})
	if _, version := live.Ring(); derived.Version() != version || version == before {
		t.Errorf("the ring's version went from %d to %d, and what is derived from it says %d", before, version, derived.Version())
	}
	for range 3 {
		if got := derived.Get(); got != "derived of k2" {
			t.Fatalf("after the ring moved to k2 it works with %q", got)
		}
	}
	if times != 2 {
		t.Errorf("one change had it derive %d times more, want once", times-1)
	}
}

// A RING THAT NOTHING CAN BE DERIVED FROM IS REFUSED WHERE THE SIGNER IS BUILT,
// a source that was never set included, and leaves a signer that is built
// already with the keys it had: it never comes to sign under none.
func TestARingThatCannotBeUsedIsNeverWorkedWith(t *testing.T) {
	t.Parallel()
	times := 0
	if _, err := keyring.Derive(keyring.NewLive(ring{}), counted(&times)); !errors.Is(err, errNoKey) {
		t.Errorf("a signer over an empty ring is refused with %v, want %v", err, errNoKey)
	}
	if _, err := keyring.Derive[ring](nil, counted(&times)); !errors.Is(err, errNoKey) {
		t.Errorf("a signer over no ring is refused with %v, want %v", err, errNoKey)
	}

	live := keyring.NewLive(ring{active: "k1"})
	derived, err := keyring.Derive(live, counted(&times))
	if err != nil {
		t.Fatal(err)
	}
	live.Replace(ring{})
	if got := derived.Get(); got != "derived of k1" {
		t.Errorf("after a ring with no active key it works with %q, want what k1 derived", got)
	}
	live.Replace(ring{active: "k3"})
	if got := derived.Get(); got != "derived of k3" {
		t.Errorf("after the next usable ring it works with %q", got)
	}
}

// EVERY READER ENDS AT THE LAST RING, whatever order the changes and the reads
// fell in: a value derived from an older ring that is stored last is replaced
// at the next use.
func TestEveryReaderEndsAtTheLastRing(t *testing.T) {
	t.Parallel()
	live := keyring.NewLive(ring{active: "k0"})
	derived, err := keyring.Derive(live, func(r ring) (string, error) { return r.active, nil })
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	const writers, changes = 4, 5000
	for range writers {
		wg.Go(func() {
			for range changes {
				live.Replace(ring{active: "k1"})
			}
		})
		wg.Go(func() {
			for range changes {
				derived.Get()
			}
		})
	}
	wg.Wait()
	live.Replace(ring{active: "last"})
	if got := derived.Get(); got != "last" {
		t.Errorf("after the last change it works with %q", got)
	}
	if _, version := live.Ring(); version != writers*changes+2 {
		t.Errorf("%d changes of a ring left it at version %d: two of them were taken for one", writers*changes+1, version)
	}
}
