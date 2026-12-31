package fleetkeys_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/secrets"
)

// file is the keys in a node's file, each made of its name. The first is the active one.
func file(names ...string) secrets.Keyring {
	ring := secrets.Keyring{ActiveID: names[0], Keys: map[string][]byte{}}
	for _, name := range names {
		key := sha256.Sum256([]byte("the key " + name))
		ring.Keys[name] = key[:]
	}
	return ring
}

// disk is what a node keeps by itself.
type disk struct {
	mu   sync.Mutex
	has  map[string]coord.FleetKey // by the names of the entries
	full error                     // what it refuses to keep anything with
}

func (d *disk) FleetKeys(context.Context) ([]coord.FleetKey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Values(d.has)), nil
}

func (d *disk) KeepFleetKeys(_ context.Context, keys []coord.FleetKey) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.full != nil {
		return d.full
	}
	d.has = map[string]coord.FleetKey{}
	for _, is := range keys {
		d.has[is.Name()] = is.Clone()
	}
	return nil
}

// keeps reports whether it has the key called id.
func (d *disk) keeps(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.ContainsFunc(slices.Collect(maps.Values(d.has)), func(is coord.FleetKey) bool { return is.ID == id })
}

func (d *disk) refuses(full error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.full = full
}

// node is how the one called name goes by the keys in store with those in its file, in a fleet that may be new.
func node(name string, store fleetkeys.Records, own fleetkeys.Keeper, names ...string) fleetkeys.Config {
	return fleetkeys.Config{Records: store, Copy: own, File: file(names...), Node: name,
		New: func(context.Context) error { return nil }}
}

func opens(t *testing.T, cfg fleetkeys.Config) *fleetkeys.Keys {
	t.Helper()
	k, err := fleetkeys.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("Open on %s: %v", cfg.Node, err)
	}
	return k
}

// active is the one that k has a node seal under.
func active(k *fleetkeys.Keys) string {
	ring, _ := k.Sealing().Ring()
	return ring.ActiveID
}

// goesBy fails the test unless each ring of k is made of those keys, and seals and signs under the first of them.
func goesBy(t *testing.T, k *fleetkeys.Keys, first string, more ...string) {
	t.Helper()
	sealsBy(t, k, first, more...)
	letsIn(t, k, first, more...)
}

// letsIn fails the test unless k signs people in under the first of those keys, and what each of them signed counts, and nothing else does.
func letsIn(t *testing.T, k *fleetkeys.Keys, first string, more ...string) {
	t.Helper()
	ring, _ := k.SignIns().Ring()
	every, _ := k.Tokens().Ring()
	var counts []string
	for _, key := range ring.Keys {
		if counts = append(counts, key.ID); !slices.Contains(every.Keys, key) {
			t.Errorf("it lets people in under a key called %s that nothing else is signed under", key.ID)
		}
	}
	slices.Sort(counts)
	if want := slices.Sorted(slices.Values(append([]string{first}, more...))); ring.ActiveID != first || !slices.Equal(counts, want) {
		t.Errorf("it signs people in under %q, and what %v signed counts, want %q and %v", ring.ActiveID, counts, first, want)
	}
}

// sealsBy is goesBy for the rings that nobody is let in by.
func sealsBy(t *testing.T, k *fleetkeys.Keys, first string, more ...string) {
	t.Helper()
	want := slices.Sorted(slices.Values(append([]string{first}, more...)))
	sealing, _ := k.Sealing().Ring()
	if has := slices.Sorted(maps.Keys(sealing.Keys)); sealing.ActiveID != first || !slices.Equal(has, want) {
		t.Errorf("it seals under %q and opens with %v, want %q and %v", sealing.ActiveID, has, first, want)
	}
	signing, _ := k.Signing().Ring()
	signed := map[string]string{}
	for _, key := range signing.Keys {
		signed[key.ID] = key.Material
	}
	tokens, _ := k.Tokens().Ring()
	minted := map[string]string{}
	for _, key := range tokens.Keys {
		minted[key.ID] = key.Material
	}
	is := map[string]string{}
	for name, key := range sealing.Keys {
		is[name] = secrets.EncodeKey(key)
	}
	if signing.ActiveID != first || !maps.Equal(signed, is) || tokens.ActiveID != first || !maps.Equal(minted, is) {
		t.Errorf("it signs records under %q and tokens under %q, want both under %q and with the keys that it seals with",
			signing.ActiveID, tokens.ActiveID, first)
	}
}

// stands is what store has, by the names.
func stands(t *testing.T, store fleetkeys.Records) []coord.FleetKey {
	t.Helper()
	held, err := store.FleetKeys(t.Context())
	if err != nil {
		t.Fatalf("FleetKeys: %v", err)
	}
	return held
}

// inUse names the keys that came into use, by the numbers of the uses.
func inUse(held []coord.FleetKey) []string {
	var out []string
	for _, is := range slices.SortedFunc(slices.Values(held), func(a, b coord.FleetKey) int { return cmp.Compare(a.Use, b.Use) }) {
		if is.Use > 0 {
			out = append(out, is.ID)
		}
	}
	return out
}

// sealedUnder is a key of that rank, sealed under those of a node's file alone.
func sealedUnder(t *testing.T, id string, rank int, names ...string) coord.FleetKey {
	t.Helper()
	return sealedAs(t, coord.FleetKey{ID: id, Rank: rank}, names...)
}

// sealedAs is one of that name, that rank and what else it says, as node-z made it.
func sealedAs(t *testing.T, is coord.FleetKey, names ...string) coord.FleetKey {
	t.Helper()
	is.MadeAt, is.By = now(), "node-z"
	about := fmt.Sprintf("fleet key %s %d", is.ID, is.Rank)
	if is.After != "" {
		about += " after " + is.After
	}
	if is.SignsOut != "" {
		about += " signs out for " + is.SignsOut
	}
	key := sha256.Sum256([]byte("the fleet's key " + is.ID))
	for _, name := range names {
		cipher, err := secrets.NewCipher(file(name))
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := cipher.Encrypt(secrets.EncodeKey(key[:]), about)
		if err != nil {
			t.Fatal(err)
		}
		is.Sealed = append(is.Sealed, sealed)
	}
	return is
}

// brings puts a key of that rank into store, sealed under those of a node's file alone, and has it come into use under that number
// where that isn't 0.
func brings(t *testing.T, store fleetkeys.Records, id string, rank, use int, names ...string) {
	t.Helper()
	puts(t, store, sealedUnder(t, id, rank, names...), use)
}

// puts is brings for any key.
func puts(t *testing.T, store fleetkeys.Records, is coord.FleetKey, use int) {
	t.Helper()
	entries := []coord.FleetKey{is}
	if use > 0 {
		is.Use, is.UsedSince, is.Store = use, now(), storeIn(t, store)
		entries = append(entries, is)
	}
	for _, is := range entries {
		if _, ok, err := store.CreateFleetKey(t.Context(), is); err != nil || !ok {
			t.Fatalf("CreateFleetKey(%s) = (%v, %v)", is.Name(), ok, err)
		}
	}
}

// comes has a key that is there come into use under that number, by an entry that is sealed under those of a node's file alone.
func comes(t *testing.T, store fleetkeys.Records, id string, rank, use int, names ...string) {
	t.Helper()
	is := sealedUnder(t, id, rank, names...)
	is.Use, is.UsedSince, is.Store = use, now(), storeIn(t, store)
	if _, ok, err := store.CreateFleetKey(t.Context(), is); err != nil || !ok {
		t.Fatalf("CreateFleetKey(%s) = (%v, %v)", is.Name(), ok, err)
	}
}

// Two of the fleet's keys, by the order of their ranks.
const second, third = "222222222222", "333333333333"

// aStore names a store whose first use a test brings.
const aStore = "5107e5107e51"

// storeIn is the name of the store that store is, as a use that is brought there has it.
func storeIn(t *testing.T, store fleetkeys.Records) string {
	t.Helper()
	for _, is := range stands(t, store) {
		if is.Use == 1 {
			return is.Store
		}
	}
	return aStore
}

// now is this instant, as a node that knows no fleet's time stamps it.
func now() fleettime.Started { return fleettime.New(nil, nil).Started() }

// A NEW FLEET'S FIRST NODE MAKES ITS FIRST KEY, brings it into use and keeps it. Whoever starts after that reads it, and writes
// nothing.
func TestANewFleetsFirstNodeMakesItsFirstKey(t *testing.T) {
	t.Parallel()
	store, own := coordmemory.NewFleet(), &disk{}
	k := opens(t, node("node-a", store, own, "k1"))
	held := stands(t, store)
	if len(held) != 1 || held[0].Use != 1 || held[0].Rank != 1 || held[0].By != "node-a" {
		t.Fatalf("the store has %+v, want one key of node-a's in use", held)
	}
	goesBy(t, k, held[0].ID)
	if kept := own.has; len(kept) != 1 || !reflect.DeepEqual(kept[held[0].Name()], held[0]) {
		t.Errorf("the node keeps %+v, want what the store has", kept)
	}
	later := opens(t, node("node-b", store, &disk{}, "k1"))
	goesBy(t, later, held[0].ID)
	if after := stands(t, store); !reflect.DeepEqual(after, held) {
		t.Errorf("a node that starts later has the store hold\n%+v\nwant it as it was\n%+v", after, held)
	}
	mine, _ := k.Sealing().Ring()
	theirs, _ := later.Sealing().Ring()
	if derived := mine.Derive("a purpose"); derived == nil || !bytes.Equal(derived, theirs.Derive("a purpose")) {
		t.Error("two nodes derive another key each")
	}
}

// ANOTHER ONE FOR A FLEET THAT LOST ITS KEYS would open nothing that it has.
func TestAFleetThatLostItsKeysGetsNoOther(t *testing.T) {
	t.Parallel()
	store, lost := coordmemory.NewFleet(), errors.New("its logs are there")
	cfg := node("node-a", store, &disk{}, "k1")
	cfg.New = func(context.Context) error { return lost }
	if _, err := fleetkeys.Open(t.Context(), cfg); !errors.Is(err, lost) {
		t.Errorf("Open = %v, want why it isn't a new fleet", err)
	}
	if held := stands(t, store); len(held) != 0 {
		t.Errorf("a refused start made %+v", held)
	}
}

// WHOEVER MADE THE FIRST ONE GOES ON TO MAKE THE LOGS, by which a node that saw no key before takes the fleet for one that lost
// them. It looks again, and finds the key.
func TestAKeyMadeMeanwhileIsFoundBeforeTheStartIsRefused(t *testing.T) {
	t.Parallel()
	store, first := coordmemory.NewFleet(), ""
	cfg := node("node-b", store, &disk{}, "k1")
	cfg.New = func(ctx context.Context) error {
		k, err := fleetkeys.Open(ctx, node("node-a", store, &disk{}, "k1"))
		if err != nil {
			return err
		}
		first = active(k)
		return errors.New("its logs are there")
	}
	goesBy(t, opens(t, cfg), first)
}

// overtaken is a store where something comes about right before the first entry that is brought to it.
type overtaken struct {
	*coordmemory.Fleet
	by func()
}

func (o *overtaken) CreateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error) {
	if by := o.by; by != nil {
		o.by = nil
		by()
	}
	return o.Fleet.CreateFleetKey(ctx, k)
}

// OF THE KEYS THAT NODES BRING AT ONCE THE STORE TAKES ONE, which each of them goes by from then on. One that a node made for that is
// nowhere, since nothing is under it. One that it went by before stands beside the other, since something may be.
func TestNodesThatEachBringAKeyGoByTheOneThatTheStoreTook(t *testing.T) {
	t.Parallel()
	went := &disk{}
	before := active(opens(t, node("node-b", coordmemory.NewFleet(), went, "k1")))
	for what, c := range map[string]struct {
		own  *disk
		more []string
	}{
		"one that makes a key":      {&disk{}, nil},
		"one that went by a key":    {went, []string{before}},
		"one that keeps it nowhere": {nil, nil},
	} {
		store, first := &overtaken{Fleet: coordmemory.NewFleet()}, ""
		store.by = func() { first = active(opens(t, node("node-a", store.Fleet, &disk{}, "k1"))) }
		cfg := node("node-b", store, c.own, "k1")
		if c.own == nil {
			cfg.Copy = nil
		}
		goesBy(t, opens(t, cfg), first, c.more...)
		if held := stands(t, store); len(held) != 1+len(c.more) || !slices.Equal(inUse(held), []string{first}) {
			t.Errorf("%s: the store has %+v, want %s in use and %v beside it", what, held, first, c.more)
		}
	}
}

// A STORE MAY HAVE KEYS AND NONE IN USE, as where a write for one that was lost came late. The newest of them is gone by, and the
// fleet is no new one.
func TestTheNewestIsGoneByWhereNoneIsInUse(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	brings(t, store, third, 1, 0, "k1")
	brings(t, store, second, 2, 0, "k1")
	cfg := node("node-a", store, &disk{}, "k1")
	cfg.New = func(context.Context) error {
		t.Error("a node asks whether a fleet that has keys is a new one")
		return nil
	}
	goesBy(t, opens(t, cfg), second, third)
	if held := stands(t, store); !slices.Equal(inUse(held), []string{second}) {
		t.Errorf("%v came into use, want %s alone", inUse(held), second)
	}
}

// ANY OF ITS ENTRIES OPENS A KEY, and says what it is sealed under. So a node adds nothing to one where another has it already, and
// what it puts back opens for whoever could open it before.
func TestAKeyIsSealedAsAnyOfItsEntriesHasIt(t *testing.T) {
	t.Parallel()
	store, used := coordmemory.NewFleet(), sealedUnder(t, second, 2, "k1", "k2")
	brings(t, store, second, 2, 0, "k1")
	used.Use, used.UsedSince, used.Store = 1, now(), aStore
	if _, ok, err := store.CreateFleetKey(t.Context(), used); err != nil || !ok {
		t.Fatalf("CreateFleetKey of the use = (%v, %v)", ok, err)
	}
	held := stands(t, store)
	goesBy(t, opens(t, node("node-b", store, nil, "k2")), second)
	if after := stands(t, store); !reflect.DeepEqual(after, held) {
		t.Errorf("a node that opens the key by the entry of its use has the store hold\n%+v\nwant it as it was\n%+v", after, held)
	}

	lost, own, emptied := coordmemory.NewFleet(), &disk{}, coordmemory.NewFleet()
	first := active(opens(t, node("node-a", lost, own, "k1")))
	for _, names := range [][]string{{"k1", "k2"}, {"k1"}} { // Its own entry has both from then on, that of the use only the first.
		opens(t, node("node-a", lost, own, names...))
	}
	opens(t, node("node-a", emptied, own, "k1"))
	goesBy(t, opens(t, node("node-b", emptied, nil, "k2")), first)
}

// A NODE WHOSE FILE DOESN'T OPEN THEM ISN'T STARTED, and is told what to put into it. It writes nothing: what it has by itself
// nobody else could open.
func TestANodeThatCantOpenTheFleetsKeysDoesNotStart(t *testing.T) {
	t.Parallel()
	store, own := coordmemory.NewFleet(), &disk{}
	opens(t, node("node-a", store, nil, "k1"))
	opens(t, node("node-b", coordmemory.NewFleet(), own, "k2"))
	held := stands(t, store)
	another := node("node-b", store, own, "k1")
	another.File.Keys["k1"] = file("k9").Keys["k9"]
	for what, c := range map[string]struct {
		cfg  fleetkeys.Config
		says []string
	}{
		"another key": {node("node-b", store, own, "k2", "k3"),
			[]string{`is sealed under "k1",`, `secrets.keys has "k2" and "k3"`, `put "k1" into it`}},
		"another key of that name": {another, []string{`the key called "k1" in secrets.keys is another one`}},
	} {
		_, err := fleetkeys.Open(t.Context(), c.cfg)
		if !errors.Is(err, fleetkeys.ErrShut) {
			t.Errorf("a node with %s starts: %v", what, err)
			continue
		}
		for _, says := range append(c.says, held[0].ID) {
			if !strings.Contains(err.Error(), says) {
				t.Errorf("a node with %s is told %q, which lacks %q", what, err, says)
			}
		}
	}
	if after := stands(t, store); !reflect.DeepEqual(after, held) {
		t.Errorf("a refused start has the store hold %+v, want %+v", after, held)
	}
	if _, err := fleetkeys.Open(t.Context(), fleetkeys.Config{Records: store, Node: "node-b"}); !errors.Is(err, secrets.ErrNoKey) {
		t.Errorf("a node with no key in its file starts: %v", err)
	}
}

// A START IS REFUSED OVER A KEY THAT SOMETHING MAY BE UNDER, and over no other: the next one waits for the node, and one that another
// came into use before never does. Which were in use before the first of a store that took a lost one's place, it doesn't say.
func TestAStartIsRefusedOverAKeyThatSomethingMayBeUnder(t *testing.T) {
	t.Parallel()
	for what, c := range map[string]struct {
		uses    [3]int // the number under which each came into use, 0 where it hasn't
		shut    int    // the one that the node can't open
		refused bool
	}{
		"the one in use":                        {[3]int{1, 2, 0}, 1, true},
		"one that was":                          {[3]int{1, 2, 0}, 0, true},
		"one that may have been":                {[3]int{0, 1, 0}, 0, true},
		"one of those of which none is":         {[3]int{}, 2, true},
		"the next one":                          {[3]int{1, 0, 0}, 2, false},
		"one that another came into use before": {[3]int{1, 0, 2}, 1, false},
	} {
		store := coordmemory.NewFleet()
		for i, id := range []string{"111111111111", second, third} {
			under := "k1"
			if i == c.shut {
				under = "k9"
			}
			brings(t, store, id, 1+i, c.uses[i], under)
		}
		_, err := fleetkeys.Open(t.Context(), node("node-a", store, &disk{}, "k1"))
		if refused := errors.Is(err, fleetkeys.ErrShut); refused != c.refused || err != nil && !refused {
			t.Errorf("a node that can't open %s starts with %v, want it refused: %v", what, err, c.refused)
		}
	}
}

// THE KEY IN THE FILES CHANGES, AND THE FLEET'S STAY. A node with the new one beside the old one seals them under both, and from
// then on either opens them.
func TestTheKeyInTheFilesChangesWithoutTheFleets(t *testing.T) {
	t.Parallel()
	store := coordmemory.NewFleet()
	first := active(opens(t, node("node-a", store, nil, "k1")))
	brings(t, store, second, 2, 2, "k2") // Each lacks what the other has.
	for _, names := range [][]string{{"k2", "k1"}, {"k2"}, {"k1"}} {
		goesBy(t, opens(t, node("node-a", store, nil, names...)), second, first)
	}
	sealed := map[string]int{}
	for _, is := range stands(t, store) {
		sealed[is.Name()] = len(is.Sealed)
	}
	if want := map[string]int{first: 2, second: 2, "use-1": 1, "use-2": 1}; !maps.Equal(sealed, want) {
		t.Errorf("the entries are sealed so often: %v, want each key's own once under each of the two, and the others as they were: %v",
			sealed, want)
	}
}

// IT CHANGES ANY NUMBER OF TIMES, though an entry has room for so many seals alone: today's key opens the fleet's, and so does the
// active one of a file that has more keys than there is room for.
func TestTheKeyInTheFilesChangesAnyNumberOfTimes(t *testing.T) {
	t.Parallel()
	names := make([]string, 2*coord.MaxFleetKeySeals)
	for i := range names {
		names[i] = fmt.Sprintf("k%d", i)
	}
	store, own := coordmemory.NewFleet(), &disk{}
	first := active(opens(t, node("node-a", store, own, names[0])))
	for i, name := range names[1:] {
		opens(t, node("node-a", store, own, name, names[i]))
		goesBy(t, opens(t, node("node-a", store, own, name)), first)
	}

	full := coordmemory.NewFleet()
	first = active(opens(t, node("node-a", full, nil, names...)))
	for _, name := range []string{names[0], names[len(names)-1]} {
		opens(t, node("node-a", full, nil, append([]string{name}, names...)...))
		goesBy(t, opens(t, node("node-b", full, nil, name)), first)
	}
}

// A KEY WITH THE LONGEST NAME THAT A FILE TAKES seals the fleet's too: the record has room for it.
func TestAKeyOfTheLongestNameSealsTheFleets(t *testing.T) {
	t.Parallel()
	opens(t, node("node-a", coordmemory.NewFleet(), nil, strings.Repeat("k", config.MaxSecretKeyID)))
}

// WHAT A STORE LOST IS PUT BACK BY A NODE THAT KEEPS IT, and the one that it went by is gone by again. No other comes into use:
// nobody who doesn't know of it yet may be handed what is sealed under it.
func TestWhatTheStoreLostIsPutBack(t *testing.T) {
	t.Parallel()
	store, own := coordmemory.NewFleet(), &disk{}
	first := active(opens(t, node("node-a", store, own, "k1")))
	brings(t, store, second, 2, 2, "k1")
	brings(t, store, third, 3, 0, "k1")
	goesBy(t, opens(t, node("node-a", store, own, "k1")), second, first, third)
	since := own.has["use-2"].UsedSince

	emptied := node("node-a", coordmemory.NewFleet(), own, "k1")
	emptied.New = func(context.Context) error {
		t.Error("a node that has the keys asks whether the fleet is a new one")
		return nil
	}
	goesBy(t, opens(t, emptied), second, first, third)
	held := stands(t, emptied.Records)
	if len(held) != 3 || !slices.Equal(inUse(held), []string{second}) || held[2].Use != 1 || !held[2].UsedSince.Equal(since) {
		t.Errorf("the store has\n%+v\nwant the three keys, and %s alone in use, as the first and since %s", held, second, since.Shown())
	}

	older := coordmemory.NewFleet()
	brings(t, older, "111111111111", 1, 1, "k1")
	goesBy(t, opens(t, node("node-a", older, own, "k1")), "111111111111", first, second, third)
	if kept := slices.Collect(maps.Values(own.has)); !slices.Equal(inUse(kept), []string{"111111111111"}) {
		t.Errorf("the node goes on to keep %v as in use, want what the store has", inUse(kept))
	}
}

// AN OLDER COPY OF THE STORE HAS THEM UNDER THE KEY THAT WAS IN THE FILES THEN. A node that keeps them under today's opens them by
// that, and seals them under it for everybody else.
func TestAnOlderStoreOpensByWhatANodeKeeps(t *testing.T) {
	t.Parallel()
	store, older, own := coordmemory.NewFleet(), coordmemory.NewFleet(), &disk{}
	brings(t, store, second, 2, 1, "k1", "k2")
	brings(t, older, second, 2, 1, "k1")
	opens(t, node("node-a", store, own, "k2"))
	goesBy(t, opens(t, node("node-a", older, own, "k2")), second)
	goesBy(t, opens(t, node("node-b", older, nil, "k2")), second)
}

// ONE THAT WAS MADE WITHOUT THE FLEET JOINS ITS KEYS: what is sealed under it opens everywhere, and nothing more is. What is
// derived from the keys stays as it is.
func TestAKeyMadeWithoutTheFleetJoinsItsOwn(t *testing.T) {
	t.Parallel()
	const older, newer = "000000000000", "ffffffffffff" // than the fleet's own
	own, alone, store := &disk{}, coordmemory.NewFleet(), coordmemory.NewFleet()
	brings(t, alone, older, 1, 1, "k1")
	brings(t, alone, newer, 1, 2, "k1")
	opens(t, node("node-b", alone, own, "k1"))
	k := opens(t, node("node-a", store, nil, "k1"))
	first := active(k)
	before, _ := k.Sealing().Ring()
	joined := opens(t, node("node-b", store, own, "k1"))
	goesBy(t, joined, first, older, newer)
	if held := stands(t, store); !slices.Equal(inUse(held), []string{first}) {
		t.Errorf("%v are in use, want %s alone", inUse(held), first)
	}
	if after, _ := joined.Sealing().Ring(); !bytes.Equal(before.Derive("a purpose"), after.Derive("a purpose")) {
		t.Error("what is derived from the fleet's keys changed as another one joined them")
	}
}

// WHAT A NODE KEEPS AND CAN'T OPEN IT DOESN'T BRING, or no node that starts after that would open what the store has. It goes on to
// keep it, and brings it once the file has its key again.
func TestAKeyThatItsNodeCantOpenIsNotPutBack(t *testing.T) {
	t.Parallel()
	own, store := &disk{}, coordmemory.NewFleet()
	kept := active(opens(t, node("node-b", coordmemory.NewFleet(), own, "k1")))
	first := active(opens(t, node("node-a", store, nil, "k2")))
	goesBy(t, opens(t, node("node-b", store, own, "k2")), first)
	if held := stands(t, store); len(held) != 1 {
		t.Errorf("the store has %+v, want the fleet's own alone", held)
	}
	goesBy(t, opens(t, node("node-b", store, own, "k2", "k1")), first, kept)
}

// follows has k go by what it hears from store until the test ends.
func follows(t *testing.T, k *fleetkeys.Keys, store *coordmemory.Fleet) {
	ctx, stop := context.WithCancel(t.Context())
	var doing sync.WaitGroup
	doing.Go(func() { k.Follow(ctx, store.WatchFleetKeys, nil) })
	t.Cleanup(func() {
		stop()
		doing.Wait()
	})
	synctest.Wait()
}

// counted counts how often the keys are read.
type counted struct {
	*coordmemory.Fleet
	reads atomic.Int64
}

func (c *counted) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	c.reads.Add(1)
	return c.Fleet.FleetKeys(ctx)
}

// ALL THAT THERE IS AS A WATCH BEGINS IS READ ONCE, however many they are, and then again for each change.
func TestARunningNodeReadsTheKeysOncePerChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &counted{Fleet: coordmemory.NewFleet()}
		for i := range 5 {
			brings(t, store, fmt.Sprintf("%012d", i), i+1, i+1, "k1")
		}
		k := opens(t, node("node-a", store, &disk{}, "k1"))
		for what, does := range []func(){
			func() { follows(t, k, store.Fleet) },
			func() { brings(t, store, second, 6, 0, "k1") },
		} {
			before := store.reads.Load()
			does()
			synctest.Wait()
			if read := store.reads.Load() - before; read != 1 {
				t.Errorf("for change %d it read the keys %d times, want once", what, read)
			}
		}
	})
}

// WHOEVER GOES BY WHAT THE NODE SAYS OF THEM IS TOLD ONCE IT HAS READ THEM, so that it finds what there is by then: whatever renews them waits
// for that word.
//
// Mutations: tell nobody; tell before it reads.
func TestWhoeverGoesByWhatANodeSaysIsToldOnceItHasReadThem(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		k := opens(t, node("node-a", store, &disk{}, "k1"))
		first := active(k)
		ctx, stop := context.WithCancel(t.Context())
		var said []string
		var doing sync.WaitGroup
		doing.Go(func() { k.Follow(ctx, store.WatchFleetKeys, func() { said = append(said, k.Says().Newest) }) })
		synctest.Wait()
		brings(t, store, second, 2, 0, "k1")
		synctest.Wait()
		stop()
		doing.Wait()
		if want := []string{first, second}; !slices.Equal(said, want) {
			t.Errorf("as it was told the node had %v as the newest, want %v", said, want)
		}
	})
}

// A WATCH THAT ENDS IS TAKEN UP AGAIN: within a second at first, later each time while nothing comes of it, and at least once a
// minute. Once the node has read the keys it is within a second again.
func TestAWatchThatEndsIsTakenUpAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := opens(t, node("node-a", coordmemory.NewFleet(), &disk{}, "k1"))
		ctx, stop := context.WithCancel(t.Context())
		var at []time.Duration
		began := time.Now()
		k.Follow(ctx, func(context.Context) (<-chan coord.FleetKeyUpdate, error) {
			at = append(at, time.Since(began))
			switch len(at) {
			case 9: // It says what there is, and ends.
				updates := make(chan coord.FleetKeyUpdate, 1)
				updates <- coord.FleetKeyUpdate{Current: true}
				close(updates)
				return updates, nil
			case 11:
				stop()
			}
			return nil, errors.New("no answer")
		}, nil)
		var after []time.Duration
		for i := range at[1:] {
			after = append(after, at[i+1]-at[i])
		}
		if want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 1, 2}; !slices.Equal(after, seconds(want)) {
			t.Errorf("it tried again after %v, want %v", after, seconds(want))
		}
	})
}

// seconds is each of n in seconds.
func seconds(n []time.Duration) []time.Duration {
	out := slices.Clone(n)
	for i := range out {
		out[i] *= time.Second
	}
	return out
}

// A RUNNING NODE GOES BY A NEW KEY AS SOON AS IT IS IN USE, and derives from the one that it derived from before.
func TestARunningNodeGoesByANewKey(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		k := opens(t, node("node-a", store, &disk{}, "k1", "k2"))
		first := active(k)
		before, _ := k.Sealing().Ring()
		brings(t, store, second, 2, 0, "k1") // As it opens and before it hears of changes.
		follows(t, k, store)
		goesBy(t, k, first, second)
		brings(t, store, third, 3, 2, "k1")
		synctest.Wait()
		goesBy(t, k, third, first, second)
		if after, _ := k.Sealing().Ring(); !bytes.Equal(before.Derive("a purpose"), after.Derive("a purpose")) {
			t.Error("what is derived from the fleet's keys changed as a new one came into use")
		}
		for _, is := range stands(t, store) {
			if is.Name() != "use-2" && len(is.Sealed) != 2 {
				t.Errorf("%s is sealed %d times, want once under each key in the node's file", is.Name(), len(is.Sealed))
			}
		}
	})
}

// waited is a store that doesn't answer while hold is open, and counts how often it was asked.
type waited struct {
	*coordmemory.Fleet
	asked atomic.Int64
	hold  chan struct{}
}

func (w *waited) FleetKeys(ctx context.Context) ([]coord.FleetKey, error) {
	w.asked.Add(1)
	if w.hold != nil {
		select {
		case <-w.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return w.Fleet.FleetKeys(ctx)
}

// A NODE THAT LOOKS HAS THE KEY THAT IS IN USE, heard of or not. ONE READING RUNS AT A TIME: what a reading knows of the keys is
// its own, and two would each put into the store what the other did. Whoever waits for that waits no longer than it may.
func TestALookHasTheKeyThatIsInUse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &waited{Fleet: coordmemory.NewFleet()}
		k := opens(t, node("node-a", store, &disk{}, "k1"))
		first := active(k)
		brings(t, store, second, 2, 2, "k1")
		store.asked.Store(0)
		store.hold = make(chan struct{})
		looked := make(chan error, 1)
		go func() { looked <- k.Look(t.Context()) }()
		synctest.Wait()
		impatient, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := k.Look(impatient); !errors.Is(err, context.DeadlineExceeded) || store.asked.Load() != 1 {
			t.Errorf("a second look beside one that waits for the store ends with %v, and the store was asked %d times; want it to give up, "+
				"having asked nothing", err, store.asked.Load())
		}
		goesBy(t, k, first)
		close(store.hold)
		if err := <-looked; err != nil {
			t.Fatalf("Look: %v", err)
		}
		goesBy(t, k, second, first)
	})
}

// WHAT A NODE SEALS OPENS FOR AS LONG AS ITS OWN DISK IS THERE, so it goes by no key that it can't keep.
func TestARunningNodeGoesByAKeyOnlyOnceItKeepsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store, own, full := coordmemory.NewFleet(), &disk{}, errors.New("no space left on device")
		k := opens(t, node("node-a", store, own, "k1"))
		first := active(k)
		follows(t, k, store)
		own.refuses(full)
		brings(t, store, second, 2, 2, "k1")
		synctest.Wait()
		goesBy(t, k, first)
		if _, err := fleetkeys.Open(t.Context(), node("node-a", store, own, "k1")); !errors.Is(err, full) {
			t.Errorf("a node that can't keep the keys starts: %v", err)
		}
		own.refuses(nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		goesBy(t, k, second, first)
	})
}

// A KEY THAT A RUNNING NODE CAN'T OPEN LEAVES IT WITH THE OTHERS, which every node goes on to open. Once one with both keys in
// its file has sealed it for that node, it goes by it.
func TestARunningNodeGoesOnWithoutAKeyThatItCantOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := coordmemory.NewFleet()
		k := opens(t, node("node-a", store, &disk{}, "k1"))
		first := active(k)
		follows(t, k, store)
		brings(t, store, second, 2, 2, "k2")
		synctest.Wait()
		goesBy(t, k, first)
		opens(t, node("node-b", store, &disk{}, "k1", "k2"))
		synctest.Wait()
		goesBy(t, k, second, first)
	})
}

// moved is a store that another one took the place of.
type moved struct{ *coordmemory.Fleet }

// ANOTHER COMPANY'S KEYS IN THE STORE LEAVE A RUNNING NODE WITH ITS OWN, which it puts there beside them.
func TestARunningNodeKeepsItsKeysBesideAnotherCompanys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		at, theirs := &moved{coordmemory.NewFleet()}, coordmemory.NewFleet()
		k := opens(t, node("node-a", at, &disk{}, "k1"))
		first := active(k)
		opens(t, node("node-x", theirs, nil, "their key"))
		at.Fleet = theirs
		follows(t, k, theirs)
		goesBy(t, k, first)
		if held := stands(t, theirs); len(held) != 2 || len(inUse(held)) != 1 {
			t.Errorf("the store has %+v, want theirs in use and the node's own beside it", held)
		}
	})
}
