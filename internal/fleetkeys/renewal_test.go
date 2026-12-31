package fleetkeys_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
)

// in is the fleet's time that long from now, at which it stays.
func in(d time.Duration) fleettime.Clock {
	then := time.Now().Add(d)
	return fleettime.New(func() time.Time { return then }, nil)
}

// saying answers what those nodes say as they are asked.
func saying(nodes ...*fleetkeys.Keys) func(context.Context) ([]fleetkeys.Said, error) {
	return func(context.Context) ([]fleetkeys.Said, error) {
		var out []fleetkeys.Said
		for _, k := range nodes {
			out = append(out, k.Says())
		}
		return out, nil
	}
}

// renews has k take a renewal that somebody asks for as far as it goes, while others run beside it, and answers whom it waits for.
func renews(t *testing.T, k *fleetkeys.Keys, clock fleettime.Clock, others ...*fleetkeys.Keys) []fleetkeys.Waiting {
	t.Helper()
	did, err := k.Renew(t.Context(), clock, fleetkeys.Anew, saying(others...))
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	return did.Waits
}

// waitsFor is whom the next key waits for by k, while others run beside it.
func waitsFor(t *testing.T, k *fleetkeys.Keys, others func(context.Context) ([]fleetkeys.Said, error)) []fleetkeys.Waiting {
	t.Helper()
	waits, err := k.WaitsFor(t.Context(), others)
	if err != nil {
		t.Fatalf("WaitsFor: %v", err)
	}
	return waits
}

// looks has k read the keys.
func looks(t *testing.T, k *fleetkeys.Keys) {
	t.Helper()
	if err := k.Look(t.Context()); err != nil {
		t.Fatalf("Look: %v", err)
	}
}

// next is the key that is to come into use after the one that is, by k.
func next(t *testing.T, k *fleetkeys.Keys) string {
	t.Helper()
	is := k.Stands().Next
	if is == nil {
		t.Fatal("no key is to come into use next")
	}
	return is.ID
}

// A KEY COMES INTO USE ONCE EVERY NODE THAT RUNS HAS SAID THAT IT HAS IT, however often somebody asks until then. What was sealed
// before opens as it did, and what is derived from the keys stays as it was.
func TestARenewedKeyComesIntoUseOnceEveryNodeHasIt(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	first := active(a)
	before, _ := a.Sealing().Ring()
	made, used := in(time.Hour), in(2*time.Hour)
	silent := errors.New("no answer")
	unasked := func(context.Context) ([]fleetkeys.Said, error) { return nil, silent }
	if waits := waitsFor(t, a, unasked); waits != nil {
		t.Errorf("before another key is made the next one waits for %+v", waits)
	}
	for range 2 {
		if waits, want := renews(t, a, made, b), []fleetkeys.Waiting{{Node: "node-b"}}; !reflect.DeepEqual(waits, want) {
			t.Fatalf("the renewal waits for %+v, want %+v", waits, want)
		}
		if waits, want := waitsFor(t, a, saying(b)), []fleetkeys.Waiting{{Node: "node-b"}}; !reflect.DeepEqual(waits, want) {
			t.Errorf("the next key waits for %+v, want %+v", waits, want)
		}
	}
	if waits, err := a.WaitsFor(t.Context(), unasked); !errors.Is(err, silent) {
		t.Errorf("where the others can't be asked the next key waits for %+v (%v), want %v", waits, err, silent)
	}
	is := next(t, a)
	if next, want := a.Stands().Next, (fleetkeys.Key{ID: is, MadeAt: made.Started(), By: "node-a"}); !reflect.DeepEqual(*next, want) {
		t.Errorf("%+v comes into use next, want %+v", *next, want)
	}
	if held := stands(t, store); len(held) != 2 || !slices.Equal(inUse(held), []string{first}) {
		t.Fatalf("while node-b hasn't said that it has the next key, the store has %+v; want that one made, and %s in use alone", held, first)
	}
	goesBy(t, a, first, is)

	looks(t, b)
	_, err := a.Renew(t.Context(), used, fleetkeys.Anew, unasked)
	if held := inUse(stands(t, store)); !errors.Is(err, silent) || !slices.Equal(held, []string{first}) {
		t.Errorf("where the others can't be asked Renew = %v, and %v came into use, want %v and %s alone", err, held, silent, first)
	}
	if waits := renews(t, a, used, b); waits != nil {
		t.Errorf("the renewal waits for %+v once each node has said that it has the next key", waits)
	}
	goesBy(t, a, is, first)
	goesBy(t, b, first, is)
	looks(t, b)
	goesBy(t, b, is, first)
	want := fleetkeys.Standing{InUse: fleetkeys.Key{ID: is, MadeAt: made.Started(), By: "node-a", UsedSince: used.Started()}}
	for _, k := range []*fleetkeys.Keys{a, b} {
		if says := k.Stands(); !reflect.DeepEqual(says, want) {
			t.Errorf("%s has the keys stand as %+v, want %+v", k.Says().Node, says, want)
		}
	}
	if after, _ := a.Sealing().Ring(); !bytes.Equal(before.Derive("a purpose"), after.Derive("a purpose")) {
		t.Error("what is derived from the fleet's keys changed as they were renewed")
	}
}

// A NODE THAT RUNS ALONE WAITS FOR NOBODY.
func TestANodeThatRunsAloneRenewsItsKeyAtOnce(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	k := opens(t, node("node-a", store, &disk{}, "k1"))
	first := active(k)
	if waits := renews(t, k, in(time.Hour)); waits != nil {
		t.Errorf("it waits for %+v", waits)
	}
	if held := inUse(stands(t, store)); len(held) != 2 || held[0] != first || held[1] != active(k) {
		t.Errorf("%v came into use, want %s and then the new one that the node goes by, %s", held, first, active(k))
	}
}

// slow is a store that takes its time over each answer, as long as waits does.
type slow struct {
	*coordmemory.Fleet
	waits func()
}

func (s *slow) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	s.waits()
	return s.Fleet.FleetKeys(ctx)
}

// ONE REQUEST IS ONE RENEWAL, though by the end of it the new key is as old as one that is renewed.
func TestARenewalEndsHoweverSlowTheStoreIs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		waits := func() { time.Sleep(2 * fleetkeys.Anew) }
		store := &slow{coordmemory.NewFleet(), waits}
		k := opens(t, node("node-a", store, nil, "k1"))
		waits()
		ctx, over := context.WithTimeout(t.Context(), time.Hour)
		defer over()
		did, err := k.Renew(ctx, fleettime.New(nil, nil), fleetkeys.Anew, saying())
		if held := inUse(stands(t, store)); err != nil || did.Waits != nil || len(held) != 2 {
			t.Errorf("Renew = %+v, %v, and %v came into use; want one new key after the first", did, err, held)
		}
	})
}

// A KEY IS MADE WHILE NOBODY ELSE READS THEM, since a reading writes down what the node opened of them, as the making of one does. The reading
// that waited its turn before is over first.
//
// Mutation: make it beside a reading.
func TestAKeyIsMadeWhileNobodyElseReadsThem(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		k := opens(t, node("node-a", &slow{store, func() { time.Sleep(time.Second) }}, nil, "k1"))
		before := len(stands(t, store))
		var doing sync.WaitGroup
		doing.Go(func() {
			if _, err := k.Renew(t.Context(), in(time.Hour), fleetkeys.Anew, saying()); err != nil {
				t.Errorf("Renew: %v", err)
			}
		})
		synctest.Wait() // It reads for a second,
		doing.Go(func() {
			if err := k.Look(t.Context()); err != nil {
				t.Errorf("Look: %v", err)
			}
		})
		time.Sleep(3 * time.Second / 2) // and after it the other one.
		synctest.Wait()
		if n := len(stands(t, store)); n != before {
			t.Errorf("while another reads them the store has %d entries, and %d before; want none made", n, before)
		}
		doing.Wait()
		if n := len(stands(t, store)); n == before {
			t.Error("once that is over none is made either")
		}
	})
}

// A KEY IS RENEWED ONCE IT IS OLD ENOUGH: ninety days where nobody asks, and a minute where somebody does, so that a request which
// comes twice is one. ONE THAT SAYS THAT IT CAME INTO USE LONG AFTER NOW never would be, and was stamped by a clock that was wrong.
func TestAKeyIsRenewedOnceItIsOldEnough(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	synctest.Test(t, func(t *testing.T) {
		for what, c := range map[string]struct {
			age, now time.Duration
			renewed  bool
		}{
			"a request that comes twice":   {fleetkeys.Anew, 59 * time.Second, false},
			"a request later on":           {fleetkeys.Anew, 61 * time.Second, true},
			"nobody asks for 89 days":      {fleetkeys.Every, 89 * day, false},
			"nobody asks for 91 days":      {fleetkeys.Every, 91 * day, true},
			"it was stamped a little late": {fleetkeys.Every, -59 * time.Minute, false},
			"a clock was wrong":            {fleetkeys.Every, -61 * time.Minute, true},
		} {
			k := opens(t, node("node-a", coordmemory.NewFleet(), nil, "k1"))
			first := active(k)
			if _, err := k.Renew(t.Context(), in(c.now), c.age, saying()); err != nil {
				t.Fatalf("%s: Renew: %v", what, err)
			}
			if renewed := active(k) != first; renewed != c.renewed {
				t.Errorf("%s: the key was renewed: %v, want %v", what, renewed, c.renewed)
			}
		}
	})
}

// OF TWO THAT ARE MADE AT ONCE ONE COMES INTO USE, at every node the same, and the other never does, one that only then comes to the
// store neither. The one that is made after them comes after all of them.
func TestOfTwoKeysThatAreMadeAtOnceOneComesIntoUse(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	late := &overtaken{Fleet: store}
	a, b := opens(t, node("node-a", late, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	first := active(a)
	late.by = func() { renews(t, b, in(time.Hour), a) }
	renews(t, a, in(time.Hour), b)
	looks(t, b)
	renews(t, a, in(time.Hour), b)
	var made []string
	for _, is := range stands(t, store) {
		if is.Use == 0 && is.Rank == 2 {
			made = append(made, is.ID)
		}
	}
	if slices.Sort(made); len(made) != 2 {
		t.Fatalf("%v were made at once, want one of each node's", made)
	}
	if held := inUse(stands(t, store)); !slices.Equal(held, []string{first, made[1]}) || a.Stands().Next != nil {
		t.Errorf("%v came into use, and %+v is to come: want %s and then the later one of %v, and none", held, a.Stands().Next, first, made)
	}
	goesBy(t, a, made[1], append(made[:1:1], first)...)
	const third = "ffffffffffff"
	brings(t, store, third, 2, 0, "k1")
	looks(t, b)
	if waits := renews(t, a, in(time.Hour), b); waits != nil || !slices.Equal(inUse(stands(t, store)), []string{first, made[1]}) {
		t.Errorf("once a third one has come to the store, %v came into use, and a renewal waits for %+v", inUse(stands(t, store)), waits)
	}
	renews(t, a, in(2*time.Hour), b)
	if is := next(t, a); slices.Contains(append(made, third), is) {
		t.Errorf("the next renewal brings back %s, one of those", is)
	}
}

// WHOEVER TAKES THE LAST STEP WHILE ANOTHER ONE DOES TOO takes it once: the store has one entry for it, and one of the two says that it
// brought the key into use. It is taken though nobody asks any more, and the key in use isn't old.
//
// Mutation: whoever was overtaken says it too.
func TestAKeyComesIntoUseOnceWhoeverBringsIt(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	first := active(a)
	renews(t, a, in(time.Hour), b)
	is := next(t, a)
	looks(t, b)
	var other fleetkeys.Renewed
	did, err := a.Renew(t.Context(), in(time.Hour), fleetkeys.Every, func(ctx context.Context) (_ []fleetkeys.Said, err error) {
		if other, err = b.Renew(ctx, in(time.Hour), fleetkeys.Anew, saying(a)); err != nil {
			return nil, err
		}
		return saying(b)(ctx)
	})
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if did.InUse != "" || other.InUse != is {
		t.Errorf("node-a says that it brought %q into use and node-b %q, want node-b alone to, of %s", did.InUse, other.InUse, is)
	}
	if held := inUse(stands(t, store)); !slices.Equal(held, []string{first, is}) {
		t.Errorf("%v came into use, want %s and then %s", held, first, is)
	}
	goesBy(t, a, is, first)
}

// silenced is a store that says nothing any more once a second key came into use there.
type silenced struct{ *coordmemory.Fleet }

func (s silenced) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	held, err := s.Fleet.FleetKeys(ctx)
	if len(inUse(held)) > 1 {
		return nil, coord.ErrUnavailable
	}
	return held, err
}

// A KEY THAT IS MADE ISN'T IN USE YET, AND ONE THAT IS STAYS SO WHATEVER FAILS AFTERWARDS: what a node puts on record goes by what this says.
//
// Mutations: say it of the key that was made; say nothing where the store then gives no answer.
func TestARenewalSaysWhichKeyItBroughtIntoUse(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	if did, err := a.Renew(t.Context(), in(time.Hour), fleetkeys.Anew, saying(b)); err != nil || did.InUse != "" || len(did.Waits) != 1 {
		t.Errorf("while node-b hasn't said that it has the next key the renewal is %+v (%v), want it to have brought none into use", did, err)
	}
	quiet := coordmemory.NewFleet()
	c := opens(t, node("node-c", silenced{quiet}, &disk{}, "k1"))
	did, err := c.Renew(t.Context(), in(time.Hour), fleetkeys.Anew, saying())
	if held := inUse(stands(t, quiet)); !errors.Is(err, coord.ErrUnavailable) || len(held) != 2 || did.InUse != held[1] {
		t.Errorf("node-c says that it brought %q into use (%v), want the second of %v, though the store gives no answer after it", did.InUse, err, held)
	}
}

// interrupted is a store that something happens in before it answers for the next time.
type interrupted struct {
	*coordmemory.Fleet
	do func()
}

func (i *interrupted) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	if do := i.do; do != nil {
		i.do = nil
		do()
	}
	return i.Fleet.FleetKeys(ctx)
}

// WHOEVER RUNS AS THE NEXT KEY IS MADE IS WAITED FOR, however shortly before somebody else reads that key it began to.
func TestWhoeverRunsAsTheNextKeyIsMadeIsWaitedFor(t *testing.T) {
	t.Parallel()
	store := &interrupted{Fleet: coordmemory.NewFleet()}
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	c, first := opens(t, node("node-c", store, &disk{}, "k1")), active(a)
	var run []*fleetkeys.Keys
	store.do = func() {
		run = []*fleetkeys.Keys{b, c}
		renews(t, b, in(time.Hour), a, c)
	}
	did, err := a.Renew(t.Context(), in(time.Hour), fleetkeys.Anew, func(ctx context.Context) ([]fleetkeys.Said, error) {
		return saying(run...)(ctx)
	})
	if want := []fleetkeys.Waiting{{Node: "node-c"}}; err != nil || !reflect.DeepEqual(did.Waits, want) {
		t.Errorf("the renewal waits for %+v (%v), want %+v, which hasn't read the key that node-b made", did.Waits, err, want)
	}
	if held := inUse(stands(t, store)); !slices.Equal(held, []string{first}) {
		t.Errorf("%v came into use, want %s alone", held, first)
	}
}

// ONE THAT CAN'T OPEN THE KEY IN USE TAKES A RENEWAL NO FURTHER, whether the next key is made or not, and answers what its own file needs.
func TestANodeThatCantOpenTheKeyInUseRenewsNone(t *testing.T) {
	t.Parallel()
	store, theirs := &moved{coordmemory.NewFleet()}, coordmemory.NewFleet()
	k := opens(t, node("node-a", store, &disk{}, "k3"))
	brings(t, theirs, second, 1, 0, "k1", "k2")
	comes(t, theirs, second, 1, 1, "k1") // Its own entry has been sealed under another since.
	store.Fleet = theirs
	for _, next := range []string{"", third} {
		if next != "" {
			brings(t, theirs, next, 2, 0, "k3")
		}
		looks(t, k)
		held := stands(t, theirs)
		want := []fleetkeys.Waiting{{Node: "node-a", Needs: []string{"k1", "k2"}}}
		if waits := renews(t, k, in(time.Hour)); !reflect.DeepEqual(waits, want) || !slices.Equal(k.Needs(), want[0].Needs) {
			t.Errorf("with %q next it waits for %+v and needs %v, want %+v", next, waits, k.Needs(), want)
		}
		if after := stands(t, theirs); !reflect.DeepEqual(after, held) {
			t.Errorf("with %q next the store has\n%+v\nafter it had\n%+v", next, after, held)
		}
	}
}

// A NEXT KEY THAT A NODE CAN'T OPEN HOLDS THE RENEWAL UP, AND NOT THE NODE'S START: nothing is under that key yet. Once its file has
// what it needs, the key comes into use.
func TestANextKeyThatANodeCantOpenHoldsTheRenewalUp(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	first := active(opens(t, node("node-a", store, &disk{}, "k1", "k9")))
	brings(t, store, second, 2, 0, "k9")
	a, b := opens(t, node("node-a", store, &disk{}, "k9")), opens(t, node("node-b", store, &disk{}, "k1"))
	goesBy(t, b, first)
	says := fleetkeys.Said{Node: "node-b", Newest: first, Store: storeIn(t, store), Use: 1, Shut: []string{second}}
	if is := b.Says(); !reflect.DeepEqual(is, says) {
		t.Errorf("node-b says %+v, want %+v", is, says)
	}
	if needs := b.Needs(); needs != nil {
		t.Errorf("node-b needs %v to open the key in use, which it does", needs)
	}
	want := []fleetkeys.Waiting{{Node: "node-b", Needs: []string{"k9"}}}
	if waits := waitsFor(t, b, saying(a)); !reflect.DeepEqual(waits, want) {
		t.Errorf("by node-b itself the next key waits for %+v, want %+v", waits, want)
	}
	for _, by := range [][]*fleetkeys.Keys{{a, b}, {b, a}} { // node-b takes it no further than the other does.
		if waits := renews(t, by[0], in(time.Hour), by[1]); !reflect.DeepEqual(waits, want) || !slices.Equal(inUse(stands(t, store)), []string{first}) {
			t.Errorf("by %s the renewal waits for %+v with %v in use, want %+v with %s", by[0].Says().Node, waits, inUse(stands(t, store)), want, first)
		}
	}
	b = opens(t, node("node-b", store, &disk{}, "k9", "k1"))
	if waits := renews(t, a, in(time.Hour), b); waits != nil {
		t.Errorf("the renewal waits for %+v once each node opens the next key", waits)
	}
	goesBy(t, a, second, first)
}

// A NEXT KEY THAT NO NODE WHICH RUNS CAN OPEN GIVES WAY TO ANOTHER, once it is as old as one that is renewed: what it was made under may
// be gone for good. One that hasn't said so might open it.
func TestANextKeyThatNobodyCanOpenGivesWay(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	store := coordmemory.NewFleet()
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k2", "k1"))
	first := active(a)
	brings(t, store, second, 2, 0, "k9")
	looks(t, b)
	both := []fleetkeys.Waiting{{Node: "node-b", Needs: []string{"k9"}}, {Node: "node-a", Needs: []string{"k9"}}}
	for what, c := range map[string]struct {
		clock  fleettime.Clock
		others func(context.Context) ([]fleetkeys.Said, error)
		want   []fleetkeys.Waiting
	}{
		"nobody asks for 89 days": {in(89 * day), saying(b), both},
		"one hasn't said so": {in(91 * day), func(context.Context) ([]fleetkeys.Said, error) { return []fleetkeys.Said{{Node: "node-b"}}, nil },
			[]fleetkeys.Waiting{{Node: "node-b"}, both[1]}},
	} {
		if did, err := a.Renew(t.Context(), c.clock, fleetkeys.Every, c.others); err != nil || !reflect.DeepEqual(did.Waits, c.want) || next(t, a) != second {
			t.Errorf("%s: it waits for %+v (%v) with %s next, want %+v with %s", what, did.Waits, err, next(t, a), c.want, second)
		}
	}
	renews(t, a, in(time.Hour), b)
	is := next(t, a)
	if held := stands(t, store); is == second || !slices.ContainsFunc(held, func(k coord.FleetKey) bool { return k.ID == is && k.Rank == 3 }) {
		t.Fatalf("%s comes into use next, of\n%+v\nwant one that was made after %s, which nobody can open", is, held, second)
	}
	looks(t, b)
	renews(t, b, in(time.Hour), a)
	goesBy(t, b, is, first)
	goesBy(t, opens(t, node("node-c", store, &disk{}, "k1")), is, first)
}

// A NODE SAYS THAT IT HAS A KEY ONCE IT KEEPS IT, by which others go on to seal under that one. Nor does it say so of one that it can
// open and doesn't go by, as in a store where it can't open the one in use.
func TestANodeSaysThatItHasAKeyOnceItKeepsIt(t *testing.T) {
	t.Parallel()
	store, own, full := &moved{coordmemory.NewFleet()}, &disk{}, errors.New("no space left on device")
	k := opens(t, node("node-a", store, own, "k1"))
	first := active(k)
	own.refuses(full)
	brings(t, store, second, 2, 0, "k1")
	if err := k.Look(t.Context()); !errors.Is(err, full) || k.Says().Newest != first {
		t.Errorf("a node that can't keep the next key says that it has %s (%v), want %s", k.Says().Newest, err, first)
	}
	own.refuses(nil)
	looks(t, k)
	if says := k.Says(); says.Newest != second {
		t.Errorf("once it keeps the next key it says that it has %s, want %s", says.Newest, second)
	}
	before := k.Says()
	store.Fleet = coordmemory.NewFleet()
	brings(t, store, "111111111111", 1, 1, "k9")
	brings(t, store, third, 3, 0, "k1")
	looks(t, k)
	goesBy(t, k, first, second)
	if says := k.Says(); says.Newest != before.Newest || says.Store != before.Store || says.Use != before.Use {
		t.Errorf("it says %+v, want that it goes by what it did in the store before: %+v", says, before)
	}
}

// A KEY THAT NOTHING IN THE FILE OPENS IS WARNED OF ONCE, however often the keys are read, and once something may be under it. The
// others are told of the one in use alone, however many there are.
func TestAKeyThatCantBeOpenedIsWarnedOfOnce(t *testing.T) {
	var said bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &said)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	store := coordmemory.NewFleet()
	k := opens(t, node("node-a", store, &disk{}, "k1"))
	for i, id := range []string{second, third} {
		brings(t, store, id, 2+i, 0, "k9")
		looks(t, k)
		if warned := strings.Count(said.String(), `"msg":"fleet_key_shut"`); warned != i {
			t.Errorf("a node is warned of a key that isn't in use yet:\n%s", said.String())
		}
		comes(t, store, id, 2+i, 2+i, "k9")
		for range 3 {
			looks(t, k)
		}
		if warned := strings.Count(said.String(), `"msg":"fleet_key_shut"`); warned != 1+i || !strings.Contains(said.String(), id) {
			t.Errorf("a node that can't open %d keys, each of which it read several times, warned %d times:\n%s", 1+i, warned, said.String())
		}
		if shut := k.Says().Shut; !slices.Equal(shut, []string{id}) {
			t.Errorf("it says that it can't open %v, want %s", shut, id)
		}
	}
}

// A KEY COMES INTO USE IN THE STORE ALONE WHOSE NODES WERE ASKED. Where that one is lost as the key is brought into use, and a node
// that nobody asked has started in the one that takes its place, the key is still to come there, and does once that node has it.
//
// Mutations: have a use count in whatever store it comes to; bring the next one under the number after the last that counts; forget the
// key of one that doesn't.
func TestAKeyComesIntoUseInTheStoreAloneWhoseNodesWereAsked(t *testing.T) {
	t.Parallel()
	store, own := &overtaken{Fleet: coordmemory.NewFleet()}, &disk{}
	a := opens(t, node("node-a", store, &disk{}, "k1"))
	first := active(opens(t, node("node-b", store, own, "k1"))) // It stops.
	var b *fleetkeys.Keys
	lost := func() {
		store.Fleet = coordmemory.NewFleet()
		b = opens(t, node("node-b", store, own, "k1"))
	}
	asked := 0
	renew := func() []fleetkeys.Waiting {
		did, err := a.Renew(t.Context(), in(time.Hour), fleetkeys.Anew, func(context.Context) ([]fleetkeys.Said, error) {
			switch asked++; {
			case asked == 1: // Nobody runs beside it.
				store.by = lost
				return nil, nil
			case asked > 3:
				t.Fatal("the renewal asks over and over")
			}
			return []fleetkeys.Said{b.Says()}, nil
		})
		if err != nil {
			t.Fatalf("Renew: %v", err)
		}
		return did.Waits
	}
	waits := renew()
	is := next(t, a)
	if held := stands(t, store); !slices.Equal(inUse(held), []string{first, is}) {
		t.Fatalf("the store has %+v, want the use there that was brought to the lost one", held)
	}
	if len(waits) != 1 || waits[0].Node != "node-b" {
		t.Errorf("the renewal waits for %+v, want for node-b, which wasn't asked", waits)
	}
	looks(t, b)
	for what, k := range map[string]*fleetkeys.Keys{"node-a": a, "node-b": b} {
		if goesBy(t, k, first, is); next(t, k) != is {
			t.Errorf("%s has %s come next, want %s", what, next(t, k), is)
		}
	}
	if waits = renew(); len(waits) != 0 {
		t.Errorf("once node-b has the key the renewal waits for %+v", waits)
	}
	looks(t, b)
	goesBy(t, b, is, first)

	alone := sealedUnder(t, third, 3, "k1")
	alone.Use, alone.UsedSince, alone.Store = 4, now(), aStore
	if _, ok, err := store.CreateFleetKey(t.Context(), alone); err != nil || !ok {
		t.Fatalf("CreateFleetKey(%s) = (%v, %v)", alone.Name(), ok, err)
	}
	if looks(t, b); next(t, b) != third {
		t.Errorf("%s comes next, want %s, which only a use for another store has", next(t, b), third)
	}
}

// WHAT A RENEWAL HAD MADE GOES ON IN A STORE THAT TOOK THE PLACE OF A LOST ONE, from what the nodes keep.
func TestARenewalGoesOnInAStoreThatWasLost(t *testing.T) {
	t.Parallel()
	store := &moved{coordmemory.NewFleet()}
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	first := active(a)
	renews(t, a, in(time.Hour), b)
	is := next(t, a)
	store.Fleet = coordmemory.NewFleet()
	looks(t, b) // It hasn't heard of the next one.
	if b.Stands().Next != nil {
		t.Fatalf("node-b has %+v come next, which nobody told it of", b.Stands().Next)
	}
	looks(t, a)
	if waits := renews(t, a, in(time.Hour), b); len(waits) != 1 || next(t, a) != is {
		t.Errorf("the renewal waits for %+v with %s next, want for node-b and with %s", waits, next(t, a), is)
	}
	looks(t, b)
	renews(t, b, in(time.Hour), a)
	goesBy(t, b, is, first)
}
