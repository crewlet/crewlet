package fleetkeys_test

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
)

// signsOut has k sign everybody out for the operation called op as far as that goes, while others run beside it, and answers whom it waits for.
func signsOut(t *testing.T, k *fleetkeys.Keys, op string, others ...*fleetkeys.Keys) []fleetkeys.Waiting {
	t.Helper()
	did, err := k.SignOut(t.Context(), in(time.Hour), fleetkeys.Anew, op, saying(others...))
	if err != nil {
		t.Fatalf("SignOut: %v", err)
	}
	return did.Waits
}

// NOTHING COUNTS THAT AN OLDER KEY SIGNED FOR A PERSON ONCE EVERYBODY IS SIGNED OUT, on a node that starts later either, and until each node goes by
// the new key whoever asked is told of the one that doesn't. All that is sealed opens as it did. The same operation signs nobody out twice.
//
// Mutations: let each key count; end the older ones as the new one is made; be done as it is in use, whoever goes by it; make another one for an
// operation that is asked for again.
func TestNothingCountsThatAnOlderKeySignedForAPersonOnceEverybodyIsSignedOut(t *testing.T) {
	t.Parallel()
	store, waits := coordmemory.NewFleet(), []fleetkeys.Waiting{{Node: "node-b"}}
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	first := active(a)
	if w := signsOut(t, a, "an-operation", b); !reflect.DeepEqual(w, waits) {
		t.Fatalf("while node-b hasn't read the new key the answer waits for %+v, want %+v", w, waits)
	}
	is := next(t, a)
	goesBy(t, a, first, is) // Nobody is signed out yet.

	looks(t, b)
	if w := signsOut(t, a, "an-operation", b); !reflect.DeepEqual(w, waits) {
		t.Errorf("while node-b goes by the older key the answer waits for %+v, want %+v", w, waits)
	}
	letsIn(t, a, is)
	goesBy(t, b, first, is)
	looks(t, b)
	held := stands(t, store)
	for range 2 {
		if w := signsOut(t, a, "an-operation", b); w != nil {
			t.Errorf("once each node goes by the new key the answer waits for %+v", w)
		}
	}
	if again := stands(t, store); !reflect.DeepEqual(again, held) {
		t.Errorf("asked for again, the operation left\n%+v\nwhere there was\n%+v", again, held)
	}
	for _, k := range []*fleetkeys.Keys{a, b, opens(t, node("node-c", store, &disk{}, "k1"))} {
		sealsBy(t, k, is, first)
		letsIn(t, k, is)
	}

	signsOut(t, b, "another-operation", a)
	looks(t, a)
	signsOut(t, b, "another-operation", a)
	newest := active(b)
	sealsBy(t, b, newest, is, first)
	letsIn(t, b, newest)
	if newest == is {
		t.Error("another operation signed nobody out")
	}
}

// NO KEY THAT WAS THERE BEFORE DOES FOR A SIGN-OUT, though it only waited to come into use: whoever has the others may have it too. One that was
// made for the same operation does, and so does one that came after that.
//
// Mutations: take the next key whatever it is; take one that was made for another operation; take one that was made for this one alone; go by the
// ranks for what came after.
func TestNoKeyThatWasThereBeforeDoesForASignOut(t *testing.T) {
	t.Parallel()
	const op, fourth = "an-operation", "444444444444"
	for name, tc := range map[string]struct {
		there  []coord.FleetKey
		uses   string   // The one of them that comes into use, "" for another that is made.
		counts []string // What counts beside it.
	}{
		"none waits":                      {},
		"one waits":                       {there: []coord.FleetKey{{ID: second, Rank: 2}}},
		"one waits for another operation": {there: []coord.FleetKey{{ID: second, Rank: 2, SignsOut: "another"}}},
		"one waits for this one":          {there: []coord.FleetKey{{ID: second, Rank: 2, SignsOut: op}}, uses: second},
		"one waits that was made as the one for this one was": {
			there: []coord.FleetKey{{ID: second, Rank: 2, SignsOut: op}, {ID: third, Rank: 2}}},
		"one waits of a higher rank than the one for this one": {
			there: []coord.FleetKey{{ID: second, Rank: 2, SignsOut: op}, {ID: third, Rank: 7}}},
		"two wait that name each other": {there: []coord.FleetKey{{ID: second, Rank: 2, After: third}, {ID: third, Rank: 2, After: second}}},
		"one waits that came after the one for this one": {uses: third, counts: []string{second},
			there: []coord.FleetKey{{ID: second, Rank: 2, SignsOut: op}, {ID: third, Rank: 3, After: second}}},
		"one waits that came after another one after that": {uses: fourth, counts: []string{third}, there: []coord.FleetKey{
			{ID: second, Rank: 2, SignsOut: op}, {ID: third, Rank: 3, After: second, SignsOut: "another"}, {ID: fourth, Rank: 4, After: third}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := coordmemory.NewFleet()
			k := opens(t, node("node-a", store, &disk{}, "k1"))
			for _, is := range tc.there {
				puts(t, store, sealedAs(t, is, "k1"), 0)
			}
			before := len(stands(t, store))
			if w := signsOut(t, k, op); w != nil {
				t.Fatalf("a node that runs alone waits for %+v", w)
			}
			uses, made := tc.uses, 0
			if uses == "" {
				uses, made = active(k), 1
				if slices.ContainsFunc(tc.there, func(is coord.FleetKey) bool { return is.ID == uses }) {
					t.Errorf("%s came into use, which was there before", uses)
				}
			}
			if more := len(stands(t, store)) - before - 1; more != made { // One entry more says that it is in use.
				t.Errorf("%d keys were made, want %d", more, made)
			}
			letsIn(t, k, uses, tc.counts...)
		})
	}
}

// WHAT WAS ANYWHERE BEFORE STAYS ENDED, however late it comes and whatever its rank: a node that was away brings a key out of a store that was lost,
// or out of what came after the backup which the store came back from. There it was in use under the number that the sign-out has now. What is
// sealed under it opens. It never comes into use, so the next renewal makes another one.
//
// Mutations: go by the ranks for what came after; have the newest of all come next.
func TestWhatWasAnywhereBeforeStaysEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ backup bool }{"a lost store's": {}, "from after the backup": {backup: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before, own := coordmemory.NewFleet(), &disk{}
			brings(t, before, second, 1, 1, "k1")
			held := stands(t, before)
			brings(t, before, third, 7, 2, "k1")
			opens(t, node("node-b", before, own, "k1"))
			store := coordmemory.NewFleet()
			if tc.backup {
				store = restored(t.Context(), held)
			}
			a := opens(t, node("node-a", store, &disk{}, "k1"))
			first := active(a)
			signsOut(t, a, "an-operation")
			is := active(a)

			b := opens(t, node("node-b", store, own, "k1"))
			looks(t, a)
			ended := slices.Compact(slices.Sorted(slices.Values([]string{first, second, third})))
			for what, k := range map[string]*fleetkeys.Keys{"node-a": a, "node-b": b} {
				sealsBy(t, k, is, ended...)
				letsIn(t, k, is)
				if says := k.Says(); k.Stands().Next != nil || says.Newest != is {
					t.Errorf("%s has %+v come next and says that %s is the newest, want none, and %s", what, k.Stands().Next, says.Newest, is)
				}
			}
			renews(t, a, in(2*time.Hour), b)
			looks(t, b)
			renews(t, a, in(2*time.Hour), b)
			newest := active(a)
			sealsBy(t, a, newest, append(ended, is)...)
			letsIn(t, a, newest, is)
		})
	}
}

// TWO THAT SIGN EVERYBODY OUT AT ONCE DO IT ONCE: the later one's key came after the other's, so that it is over for both once that is in use.
//
// Mutation: have a key come after what is in use alone.
func TestTwoThatSignEverybodyOutAtOnceDoItOnce(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	signsOut(t, a, "one", b)
	looks(t, b)
	signsOut(t, b, "another", a)
	looks(t, a)
	signsOut(t, a, "one", b)
	looks(t, b)
	for op, k := range map[string][]*fleetkeys.Keys{"one": {a, b}, "another": {b, a}} {
		if w := signsOut(t, k[0], op, k[1]); w != nil {
			t.Errorf("%s waits for %+v once both go by a key that was made after both were asked for", op, w)
		}
	}
	if held := stands(t, store); len(inUse(held)) != 2 || len(held) != 4 { // The first one's use, two keys, and one's use.
		t.Errorf("the store has\n%+v\nwant that two keys were made, and one of them came into use", held)
	}
}

// WHAT A NODE SAID OF A STORE THAT WAS LOST SAYS NOTHING OF THE ONE THAT TOOK ITS PLACE, though the number is higher: here it may go by an older key.
//
// Mutation: go by the number alone.
func TestASignOutIsNotOverByWhatWasSaidOfALostStore(t *testing.T) {
	t.Parallel()
	store := &moved{coordmemory.NewFleet()}
	a, b := opens(t, node("node-a", store, &disk{}, "k1")), opens(t, node("node-b", store, &disk{}, "k1"))
	for _, after := range []time.Duration{time.Hour, 2 * time.Hour} {
		renews(t, a, in(after), b)
		looks(t, b)
		renews(t, a, in(after), b)
		looks(t, b)
	}
	store.Fleet = coordmemory.NewFleet()
	looks(t, a)
	puts(t, store, sealedAs(t, coord.FleetKey{ID: second, Rank: 9, SignsOut: "an-operation"}, "k1"), 2)
	if says := b.Says(); says.Use != 3 {
		t.Fatalf("node-b says that it goes by use %d of the store that is lost, want 3", says.Use)
	}
	if w, want := signsOut(t, a, "an-operation", b), []fleetkeys.Waiting{{Node: "node-b"}}; !reflect.DeepEqual(w, want) {
		t.Errorf("by what node-b said of the store that was lost the answer waits for %+v, want %+v", w, want)
	}
	looks(t, b)
	if w := signsOut(t, a, "an-operation", b); w != nil {
		t.Errorf("once node-b goes by the new key the answer waits for %+v", w)
	}
	letsIn(t, b, second)
}

// A NODE THAT CAN'T OPEN THE KEY IN USE LETS NOBODY IN BY ONE THAT WAS ENDED: it signs people in under a key that no other node has. It goes on to
// seal under the last one that it opens. A sign-out is over all the same, since none of the ended ones counts there.
//
// Mutations: leave the ring as it was; go by the key that the node seals under for what counts; say that it goes by that one's use.
func TestANodeThatCantOpenTheKeyInUseLetsNobodyInByOneThatWasEnded(t *testing.T) {
	t.Parallel()
	const op = "an-operation"
	for name, tc := range map[string]struct {
		then   func(t *testing.T, store fleetkeys.Records) // The keys that come into use after the first one, of which the node lacks the last one.
		counts string                                      // The one of those that it opens which lets a person in, and which it seals under.
	}{
		"which signed everybody out": {then: func(t *testing.T, store fleetkeys.Records) {
			puts(t, store, sealedAs(t, coord.FleetKey{ID: second, Rank: 2, SignsOut: op}, "k9"), 2)
		}},
		"which came after one that did": {counts: second, then: func(t *testing.T, store fleetkeys.Records) {
			puts(t, store, sealedAs(t, coord.FleetKey{ID: second, Rank: 2, SignsOut: op}, "k1", "k9"), 2)
			puts(t, store, sealedAs(t, coord.FleetKey{ID: third, Rank: 3, After: second}, "k9"), 3)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := coordmemory.NewFleet()
			a := opens(t, node("node-a", store, &disk{}, "k1"))
			opens(t, node("node-b", store, &disk{}, "k1", "k9"))
			b, first := opens(t, node("node-b", store, &disk{}, "k9")), active(a)
			tc.then(t, store)
			looks(t, a)
			if under, want := active(a), cmp.Or(tc.counts, first); under != want {
				t.Errorf("it seals under %s, want %s", under, want)
			}
			uses := inUse(stands(t, store))
			want := fleetkeys.Said{Node: "node-a", Newest: tc.counts, Store: storeIn(t, store), Use: len(uses), Shut: uses[len(uses)-1:]}
			if says := a.Says(); !reflect.DeepEqual(says, want) {
				t.Errorf("it says %+v, want %+v", says, want)
			}
			if ring, _ := a.SignIns().Ring(); tc.counts != "" {
				letsIn(t, a, tc.counts)
			} else if !ring.Usable() || len(ring.Keys) != 1 || ring.ActiveID == first {
				t.Errorf("it signs people in under %q of %d keys, want one alone that no other node has", ring.ActiveID, len(ring.Keys))
			}
			if w := signsOut(t, b, op, a); w != nil {
				t.Errorf("whoever signs everybody out waits for %+v, though none of the ended ones counts anywhere", w)
			}
		})
	}
}

// WHAT A KEY SAYS OF A SIGN-OUT IS PART OF WHAT IT IS SEALED FOR: with that taken from it, given to it or changed it doesn't open.
func TestNobodyChangesWhatAKeySaysOfASignOut(t *testing.T) {
	t.Parallel()
	type words struct{ signsOut, after string }
	for name, tc := range map[string]struct {
		sealed, says words
		opens        bool
	}{
		"as it was made":                   {words{"an-operation", third}, words{"an-operation", third}, true},
		"it signs nobody out":              {words{"an-operation", third}, words{"", third}, false},
		"it signs out for another":         {words{"an-operation", third}, words{"another", third}, false},
		"it came after none":               {words{"an-operation", third}, words{"an-operation", ""}, false},
		"it came after another":            {words{"", third}, words{"", "444444444444"}, false},
		"it signs out, and never did":      {words{}, words{"an-operation", ""}, false},
		"it came after one, and never did": {words{}, words{"", third}, false},
	} {
		store := coordmemory.NewFleet()
		k := opens(t, node("node-a", store, &disk{}, "k1"))
		is := sealedAs(t, coord.FleetKey{ID: second, Rank: 2, SignsOut: tc.sealed.signsOut, After: tc.sealed.after}, "k1")
		is.SignsOut, is.After = tc.says.signsOut, tc.says.after
		puts(t, store, is, 0)
		looks(t, k)
		if says := k.Says(); (says.Newest == second) != tc.opens || slices.Equal(says.Shut, []string{second}) == tc.opens {
			t.Errorf("%s: the node says %+v, want that it opens it: %v", name, says, tc.opens)
		}
	}
}

// WHERE THE OTHERS CAN'T BE ASKED NOBODY SAYS THAT IT IS OVER, though the key is in use.
func TestASignOutIsNotOverWhereNobodyCanBeAsked(t *testing.T) {
	t.Parallel()
	k, silent := opens(t, node("node-a", coordmemory.NewFleet(), &disk{}, "k1")), errors.New("no answer")
	signsOut(t, k, "an-operation")
	did, err := k.SignOut(t.Context(), in(time.Hour), fleetkeys.Anew, "an-operation",
		func(context.Context) ([]fleetkeys.Said, error) { return nil, silent })
	if !errors.Is(err, silent) {
		t.Errorf("SignOut = (%+v, %v), want %v", did, err, silent)
	}
}
