package costlimit_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/costlimit"
)

type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

var rates = costlimit.Rates{PrincipalRate: 2, PrincipalBurst: 4, ScopeRate: 5, ScopeBurst: 6}

func TestOnePrincipalCannotTakeMoreThanItsBucket(t *testing.T) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	l := costlimit.New(rates, c.now)
	for i := range 4 {
		if r := l.Take("s", "ana", 1); r != nil {
			t.Fatalf("charge %d refused within the burst: %+v", i, r)
		}
	}
	r := l.Take("s", "ana", 1)
	if r == nil || r.Scope != costlimit.ScopePrincipal {
		t.Fatalf("the fifth charge = %+v, want a refusal of the principal's bucket", r)
	}
	if r.RetryAfter != 500*time.Millisecond {
		t.Fatalf("RetryAfter = %s, want 500ms at two a second", r.RetryAfter)
	}
	c.at = c.at.Add(500 * time.Millisecond)
	if r := l.Take("s", "ana", 1); r != nil {
		t.Fatalf("a refilled bucket refused: %+v", r)
	}
}

func TestEverybodyTogetherCannotTakeMoreThanTheScope(t *testing.T) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	l := costlimit.New(rates, c.now)
	for i, who := range []string{"a", "b", "c", "d", "e", "f"} {
		if r := l.Take("s", who, 1); r != nil {
			t.Fatalf("charge %d refused within the scope's burst: %+v", i, r)
		}
	}
	r := l.Take("s", "g", 1)
	if r == nil || r.Scope != costlimit.ScopeShared {
		t.Fatalf("the seventh principal's charge = %+v, want the scope's refusal", r)
	}
	if r := l.Take("other", "g", 1); r != nil {
		t.Fatalf("another scope paid into the first one's bucket: %+v", r)
	}
}

func TestARefusedChargeTakesNothingFromEitherBucket(t *testing.T) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	l := costlimit.New(rates, c.now)
	if r := l.Take("s", "ana", 4); r != nil {
		t.Fatalf("a whole bucket refused when full: %+v", r)
	}
	// The principal is empty; its refusal must not drain the scope.
	if r := l.Take("s", "ana", 1); r == nil {
		t.Fatal("an empty principal bucket admitted a charge")
	}
	if r := l.Take("s", "bo", 2); r != nil {
		t.Fatalf("the scope lost what a refused charge never paid: %+v", r)
	}
}

func TestAChargeHeavierThanABucketWeighsAWholeBucket(t *testing.T) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	l := costlimit.New(rates, c.now)
	if r := l.Take("s", "ana", 100); r != nil {
		t.Fatalf("a heavy charge on a full bucket refused for ever: %+v", r)
	}
	if r := l.Take("s", "ana", 1); r == nil {
		t.Fatal("a heavy charge left tokens behind")
	}
}

func TestAZeroRateIsRefusedAtWiring(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a zero rate was accepted: that bucket never refills")
		}
	}()
	costlimit.New(costlimit.Rates{PrincipalRate: 0, PrincipalBurst: 1, ScopeRate: 1, ScopeBurst: 1}, nil)
}

// PAST THE BOUND A LIMITER LOOKS ONCE A SECOND FOR THE BUCKETS THAT HAVE REFILLED, however many
// charges come in it: a look goes through every bucket, so one at each charge would cost each the
// more the more there are. Each look forgets all that have refilled, and none that has not.
//
// Mutations, each red: look at every charge, or once and never again; keep what has refilled; forget
// what has not.
func TestRefilledBucketsAreLookedForOnceASecond(t *testing.T) {
	const heavy, quick = 1_000_000, 10 * time.Millisecond // a heavy charge refills in hours, one of 1 in quick
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	l := costlimit.New(costlimit.Rates{PrincipalRate: 100, PrincipalBurst: heavy, ScopeRate: 1e12, ScopeBurst: 1e12}, c.now)
	charge := func(who string, i, cost int) *costlimit.Refusal { return l.Take("s", fmt.Sprint(who, i), cost) }
	for i := range costlimit.MaxBuckets {
		if r := charge("heavy", i, heavy); r != nil {
			t.Fatalf("premise: the charge of %d is refused: %+v", i, r)
		}
		c.at = c.at.Add(time.Microsecond) // in which the scope refills
	}
	looks, most := 0, 0
	for i := range 350 { // three seconds and a half, and at each charge the one before it has refilled
		before := l.Buckets()
		charge("quick", i, 1)
		if l.Buckets() <= before {
			looks++
		}
		most = max(most, l.Buckets())
		c.at = c.at.Add(quick)
	}
	if looks != 3 {
		t.Errorf("in three seconds and a half it looked %d times and found some, want 3", looks)
	}
	if kept := costlimit.MaxBuckets + 1 + 101; most > kept { // the scope's, and those of a second
		t.Errorf("it kept %d buckets, want %d at most", most, kept)
	}
	if r := charge("heavy", 0, heavy); r == nil {
		t.Error("a bucket that has not refilled was forgotten: its principal has another whole one")
	}
	c.at = c.at.Add(24 * time.Hour)
	if charge("quick", 0, 1); l.Buckets() != 2 {
		t.Errorf("once all have refilled it keeps %d, want the two of the last charge", l.Buckets())
	}
}
