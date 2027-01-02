package whereabouts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// fleet is the record that a case writes, and the object stores that it names.
type fleet struct {
	t *testing.T

	stores map[string]*memobj.Backend

	mu     sync.Mutex
	broker *coordmemory.Fleet       // what keeps the record
	wrote  []coord.ObjectBackends   // each that this was told since it was new, in turn
	fails  map[string]error         // why a store doesn't open
	takes  map[string]time.Duration // how long one takes to, which it gives up after a minute
	keys   map[string]string        // what one is reached with that the record only names
	hidden error                    // why nobody says what that is
	slowly time.Duration            // how long it takes to say so
	opens  int                      // how many were tried
	deaf   bool                     // a watch says what there is as it begins, and nothing more
	late   chan struct{}            // or says each thing after that only once it gets one of these, where there is one
	ended  chan struct{}            // closed as a watch is to end
	cut    error                    // why nobody answers
	read   func()                   // runs once the record was read, before that is answered
	reads  int                      // how often it was
	begins func()                   // runs once a watch was asked for, before it takes what it says first
	asks   func()                   // runs once it took that, before it is answered
	behind bool                     // the record is read as it was first written
}

// client is one way to reach a store.
type client struct {
	*memobj.Backend
	as, with string
}

func newFleet(t *testing.T) *fleet {
	return &fleet{broker: coordmemory.NewFleet(), t: t, stores: map[string]*memobj.Backend{"a": memobj.New(), "b": memobj.New(), "c": memobj.New()},
		fails: map[string]error{}, takes: map[string]time.Duration{}, keys: map[string]string{}, ended: make(chan struct{})}
}

// settings are a store's in a record.
type settings struct {
	Store string `json:"store"`
	As    string `json:"as"`
}

// entry is a store of a record, "a", or "a as x" with something else in how it is reached, and "a told" one that every node is told of. One
// called "?" is a later build's.
func entry(says string) coord.ObjectBackend {
	says, told := strings.CutSuffix(says, " told")
	name, as, _ := strings.Cut(says, " as ")
	is, _ := json.Marshal(settings{name, as}) // Strings, which have no way to fail.
	return coord.ObjectBackend{Settings: is, Told: told}
}

// says has the record say that new objects go into in, and that the others may hold some.
func (f *fleet) says(in string, also ...string) coord.ObjectBackends {
	return f.writes(false, in, also)
}

// closes has it say so with the others closed.
func (f *fleet) closes(in string, also ...string) coord.ObjectBackends {
	return f.writes(true, in, also)
}

// writes has it say so. Of also, one that is said as ">b" is the one that they go into next.
func (f *fleet) writes(closed bool, in string, also []string) coord.ObjectBackends {
	f.t.Helper()
	next := coord.ObjectBackends{In: entry(in), Closed: closed}
	for _, name := range also {
		if ahead, ok := strings.CutPrefix(name, ">"); ok {
			to := entry(ahead)
			next.Next = &to
			continue
		}
		next.Also = append(next.Also, entry(name))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keeps(next)
}

// keeps has the broker keep record, each at the version after the one before. It is called with the lock held.
func (f *fleet) keeps(record coord.ObjectBackends) coord.ObjectBackends {
	f.t.Helper()
	record.Version = uint64(len(f.wrote))
	is, ok, err := f.broker.SetObjectBackends(f.t.Context(), record)
	if err != nil || !ok {
		f.t.Fatalf("SetObjectBackends(%+v) = %v, %v", record, ok, err)
	}
	f.wrote = append(f.wrote, is)
	return is
}

// goesBack has the broker put back from a copy of its store as that was at version, 0 for before there was a record. A watch of before that hears
// nothing more, and doesn't end by itself.
func (f *fleet) goesBack(version int) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	had := f.wrote[:version]
	f.broker, f.wrote = coordmemory.NewFleet(), nil
	for _, record := range had {
		f.keeps(record)
	}
}

func (f *fleet) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	f.mu.Lock()
	broker, cut, read, behind := f.broker, f.cut, f.read, f.behind
	f.read = nil
	if f.reads++; f.reads > 100 {
		cut = errForEver
	}
	f.mu.Unlock()
	if cut != nil {
		return coord.ObjectBackends{}, false, cut
	}
	is, found, err := broker.ObjectBackends(ctx)
	if behind {
		is.Version = 1
	}
	if read != nil {
		read()
	}
	return is, found, err
}

func (f *fleet) ObjectBackendsStand(ctx context.Context, version uint64) (bool, error) {
	f.mu.Lock()
	broker, cut := f.broker, f.cut
	f.mu.Unlock()
	if cut != nil {
		return false, cut
	}
	return broker.ObjectBackendsStand(ctx, version)
}

func (f *fleet) WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error) {
	f.mu.Lock()
	broker, deaf, late, begins, asks, ended, cut := f.broker, f.deaf, f.late, f.begins, f.asks, f.ended, f.cut
	f.begins, f.asks = nil, nil
	f.mu.Unlock()
	if cut != nil {
		return nil, cut
	}
	if begins != nil {
		begins()
	}
	ctx, stop := context.WithCancel(ctx)
	updates, err := broker.WatchObjectBackends(ctx)
	if err != nil {
		stop()
		return nil, err
	}
	if asks != nil {
		asks()
	}
	out := make(chan coord.ObjectBackendsUpdate)
	go func() {
		defer close(out)
		defer stop()
		current := false
		for {
			select {
			case <-ended:
				return
			case <-ctx.Done():
				return
			case u, open := <-updates:
				if !open {
					return
				}
				if deaf && current {
					continue
				}
				if late != nil && current {
					select {
					case <-late:
					case <-ended:
						return
					case <-ctx.Done():
						return
					}
				}
				current = current || u.Current
				select {
				case out <- u:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

// silence has every watch from now on say what there is as it begins, and nothing more.
func (f *fleet) silence() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deaf = true
}

// ends has each watch there is end.
func (f *fleet) ends() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.ended)
	f.ended = make(chan struct{})
}

// fail has the store called name open no more, or again where why is nil.
func (f *fleet) fail(name string, why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fails[name] = why
}

// slows has the store called name take that long to open.
func (f *fleet) slows(name string, takes time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takes[name] = takes
}

// loses has nobody answer the node, or again where why is nil.
func (f *fleet) loses(why error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cut = why
}

func (f *fleet) name(b coord.ObjectBackend) (string, error) {
	var is settings
	if err := json.Unmarshal(b.Settings, &is); err != nil {
		return "", err
	}
	if is.Store == "?" {
		return "", errors.New("no store that this build knows")
	}
	return is.Store, nil
}

func (f *fleet) open(ctx context.Context, b coord.ObjectBackend) (whereabouts.Opened, error) {
	var none whereabouts.Opened
	var is settings
	if err := json.Unmarshal(b.Settings, &is); err != nil {
		return none, err
	}
	f.mu.Lock()
	f.opens++
	takes, fails, with := f.takes[is.Store], f.fails[is.Store], f.keys[is.Store]
	f.mu.Unlock()
	if takes > 0 {
		select {
		case <-time.After(min(takes, time.Minute)): //fixedwait:simulated a store that takes that long to open
		case <-ctx.Done():
			return none, context.Cause(ctx)
		}
	}
	switch {
	case takes > time.Minute:
		return none, errSilent
	case fails != nil:
		return none, fails
	}
	return whereabouts.Opened{Backend: &client{f.stores[is.Store], is.As, with}, Renewed: func(context.Context) (bool, error) {
		f.mu.Lock()
		slowly := f.slowly
		f.mu.Unlock()
		time.Sleep(slowly) //fixedwait:simulated a secret store that takes that long to answer
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.hidden != nil || f.keys[is.Store] != with, f.hidden
	}}, nil
}

// tried is how many stores were opened, or were to be.
func (f *fleet) tried() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opens
}

func (f *fleet) config() whereabouts.Config {
	return whereabouts.Config{Records: f, Name: f.name, Open: f.open}
}

// node is one that goes by record, and by each later one until the case is over.
func (f *fleet) node(record coord.ObjectBackends) *whereabouts.Whereabouts {
	f.t.Helper()
	w, err := whereabouts.Open(f.t.Context(), f.config(), record)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(f.t.Context())
	var running sync.WaitGroup
	running.Go(func() { w.Run(ctx, func() {}) })
	f.t.Cleanup(func() { stop(); running.Wait() })
	return w
}

// goesBy is what w goes by, "b, a (2)" for new objects in b, others in a, and the record's version.
func goesBy(w *whereabouts.Whereabouts) string {
	kept := w.Kept()
	names := []string{kept.In.Name}
	for _, p := range kept.Also {
		names = append(names, p.Name)
	}
	return fmt.Sprintf("%s (%d)", strings.Join(names, ", "), w.Record().Version)
}

var (
	errCut     = errors.New("no quorum")
	errDenied  = errors.New("access denied")
	errSilent  = errors.New("no answer in a minute")
	errForEver = errors.New("the record is read over and over")
)

// lacks is each store that w says it doesn't reach as the record says.
func lacks(w *whereabouts.Whereabouts) string {
	var names []string
	for _, u := range w.State().Unopened {
		names = append(names, u.Name)
	}
	return strings.Join(names, ", ")
}

// WHAT WAS PUT IS FOUND WHERE THE RECORD SAYS THAT ONE IS LOOKED FOR, as that is once the object is there. The node may have heard of no
// change, so that it put the object into a store that nobody looks into by then: whoever put it has to do so again. The node follows what
// it found out by that.
//
// Mutations: go by what the node heard; take a closed store for one that is looked into; leave the node with what it had.
func TestAPutGoesByTheRecordOnceItIsThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in     string
		also   []string
		closed bool
		found  []string // of a, b and c
	}{
		"nobody moved them":           {in: "a", found: []string{"a"}},
		"another is to come":          {in: "a", also: []string{">b"}, found: []string{"a"}},
		"a third is to come":          {in: "b", also: []string{"a", ">c"}, found: []string{"a", "b"}},
		"new ones go there":           {in: "b", also: []string{"a"}, found: []string{"a", "b"}},
		"for the last time":           {in: "b", also: []string{"a"}, closed: true, found: []string{"b"}},
		"they are there":              {in: "b", found: []string{"b"}},
		"to a third before that":      {in: "c", also: []string{"b", "a"}, found: []string{"a", "b", "c"}},
		"that third for the last":     {in: "c", also: []string{"b", "a"}, closed: true, found: []string{"c"}},
		"back where they came from":   {in: "a", also: []string{"b"}, found: []string{"a", "b"}},
		"and that for the last time":  {in: "a", also: []string{"b"}, closed: true, found: []string{"a"}},
		"reached another way by then": {in: "a as x", found: []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				f.silence()
				w := f.node(f.says("a"))
				synctest.Wait()
				is := f.writes(tc.closed, tc.in, tc.also)
				for _, at := range []string{"a", "b", "c"} {
					want := whereabouts.ErrLeft
					if slices.Contains(tc.found, at) {
						want = nil
					}
					if err := w.Landed(t.Context(), at); !errors.Is(err, want) {
						t.Errorf("one in %s: %v, want %v", at, err, want)
					}
				}
				synctest.Wait()
				if w.Record().Version != is.Version {
					t.Errorf("the node goes by %s, and the record is at %d", goesBy(w), is.Version)
				}
			})
		})
	}
}

// THE RECORD MAY CHANGE ONCE MORE AS IT IS READ, and what was read has to stand before anybody goes by it. Where it can't be asked, or is read
// as it was before, nobody can say: the object isn't stored then, it isn't said to be in a store that was left, and the node goes by what it did.
//
// Mutations: go by the record that was read; answer yes, or that the store was left, where nobody can say; have the node go by what was read; read on
// for as long as nothing else comes.
func TestAPutGoesByARecordThatStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.silence()
		w := f.node(f.says("a"))
		synctest.Wait()
		f.says("b", "a")
		f.read = func() { f.closes("b", "a") }
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("closed as the record was read: %v", err)
		}
		f.says("a", "b")
		f.behind = true
		if err := w.Landed(t.Context(), "a"); err == nil || !strings.Contains(err.Error(), "try again") || goesBy(w) != "b, a (3)" {
			t.Errorf("read as it was before: %v, and the node goes by %s", err, goesBy(w))
		}
		if again, err := w.Moved(t.Context(), w.Kept()); again || err == nil || goesBy(w) != "b, a (3)" {
			t.Errorf("read as it was before: %v, %v, and the node goes by %s", again, err, goesBy(w))
		}
		f.behind = false
		f.loses(errCut)
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, errCut) || errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("where nobody answers: %v", err)
		}
	})
}

// A MEMBER THAT IS BEHIND READS WHAT THE NODE GOES BY ALREADY, which stands no more. The put is told to try again, and doesn't wait for that member.
//
// Mutation: read on for as long as nothing older comes.
func TestAPutIsToldWhereOnlyWhatItsNodeKnowsCanBeRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.silence()
		w := f.node(f.says("a"))
		synctest.Wait()
		f.says("b")
		f.behind = true
		if err := w.Landed(t.Context(), "a"); err == nil || !strings.Contains(err.Error(), "try again") || goesBy(w) != "a (1)" {
			t.Errorf("one in a: %v, and the node goes by %s", err, goesBy(w))
		}
		if again, err := w.Moved(t.Context(), w.Kept()); again || err == nil || !strings.Contains(err.Error(), "try again") {
			t.Errorf("what a doesn't have: %v, %v", again, err)
		}
		f.behind = false
		err := w.Landed(t.Context(), "a")
		if synctest.Wait(); !errors.Is(err, whereabouts.ErrLeft) || goesBy(w) != "b (2)" {
			t.Errorf("one in a, once it can be read: %v, and the node goes by %s", err, goesBy(w))
		}
	})
}

// WHAT NO STORE HAS IS NOWHERE ONLY WHILE THE RECORD IS THE ONE THAT THE NODE GOES BY. Else it goes by the next one before it answers, whose
// stores are asked then. Where nobody can say whether it is, nobody says that the object is nowhere.
//
// Mutations: go by what the node heard; answer before it goes by the next; take what nobody can say for no.
func TestWhatIsNowhereIsAskedOfTheNextRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.silence()
		w := f.node(f.says("a"))
		first := w.Kept()
		if again, err := w.Moved(t.Context(), first); again || err != nil {
			t.Errorf("where nobody moved them: %v, %v", again, err)
		}
		f.says("b", "a")
		if again, err := w.Moved(t.Context(), first); !again || err != nil || goesBy(w) != "b, a (2)" {
			t.Errorf("where they were moved: %v, %v, and the node goes by %s", again, err, goesBy(w))
		}
		if again, err := w.Moved(t.Context(), first); !again || err != nil {
			t.Errorf("where the node goes by the next already: %v, %v", again, err)
		}
		f.loses(errCut)
		if again, err := w.Moved(t.Context(), w.Kept()); again || !errors.Is(err, errCut) {
			t.Errorf("where nobody answers: %v, %v", again, err)
		}
	})
}

// A STORE THAT DOESN'T ANSWER HOLDS UP NEITHER ANOTHER ONE NOR THE NEXT RECORD. The node goes by each record as soon as it hears of it, opens what
// else that names, and serves what is in those that are open. Of what none of them has it says that it can't tell, until the silent one answers. One
// that the record names no more is tried no more, and one that it names again is, by one alone.
//
// Mutations: go by a record once its stores are open; open one after the other; take what the silent one may have for nowhere; try on what is
// named no more, or twice at once; let go of one for good that was named no more for a while.
func TestASilentStoreHoldsUpNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.slows("b", time.Hour)
		w := f.node(f.says("a"))
		store, err := objstore.NewStoreKept(w, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		inC := objstore.KeyAt(time.Now())
		if err = f.stores["c"].Put(t.Context(), inC.Name(), strings.NewReader("c's"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		f.says("a", "b")
		if _, err = w.Moved(t.Context(), w.Kept()); err != nil || goesBy(w) != "a, b (2)" {
			t.Errorf("asked whether they were moved, the node goes by %s: %v", goesBy(w), err)
		}
		f.says("a", "c", "b")
		synctest.Wait()
		if goesBy(w) != "a, c, b (3)" || lacks(w) != "b" {
			t.Errorf("the node goes by %s, and lacks %q", goesBy(w), lacks(w))
		}
		if _, err = store.Stat(t.Context(), inC); err != nil {
			t.Errorf("what c has: %v", err)
		}
		if _, err = store.Stat(t.Context(), store.Mint()); err == nil || errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what neither a nor c has: %v", err)
		}
		f.says("a", "c")
		f.says("a", "c", "b")
		synctest.Wait()
		if n := f.tried(); n != 3 || !time.Now().Equal(began) {
			t.Errorf("%d stores were tried by %s, want each of the three once and at once", n, time.Since(began))
		}
		f.says("a", "c")
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := f.tried(); n != 3 || lacks(w) != "" {
			t.Errorf("named no more, %d were tried after an hour, and the node lacks %q", n, lacks(w))
		}
		f.slows("b", 0)
		f.says("a", "c", "b")
		synctest.Wait()
		if n := f.tried(); n != 4 || goesBy(w) != "a, c, b (7)" || lacks(w) != "" {
			t.Errorf("named again and there, the node goes by %s and lacks %q after %d tries", goesBy(w), lacks(w), n)
		}
	})
}

// A NODE STARTS WITHOUT A STORE THAT DOESN'T ANSWER, unless new objects go there. One that may hold files gets ten seconds, for what only that one
// has is read as a node starts too, and the one that they go into next gets none. The node goes on to try either.
//
// Mutations: wait until each gives up; start without one that takes a second; wait for the next one; give the one that new objects go into ten
// seconds too; leave it at that.
func TestANodeStartsWithoutASilentStore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in, also    string
		takes, took time.Duration
		lacks       string
	}{
		"which may hold files":        {in: "a", also: "b", takes: time.Hour, took: 10 * time.Second, lacks: "b"},
		"which takes a second":        {in: "a", also: "b", takes: time.Second, took: time.Second},
		"which they go into next":     {in: "a", also: ">b", takes: time.Hour, lacks: "b"},
		"which new ones go into":      {in: "b", also: "a", takes: 30 * time.Second, took: 30 * time.Second},
		"which is there all the time": {in: "a", also: "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				f.slows("b", tc.takes)
				began := time.Now()
				w := f.node(f.says(tc.in, tc.also))
				if took := time.Since(began); took != tc.took || lacks(w) != tc.lacks {
					t.Errorf("it starts after %s and lacks %q, want %s and %q", took, lacks(w), tc.took, tc.lacks)
				}
				f.slows("b", 0)
				time.Sleep(time.Minute + time.Second) // The try that is under way gives up, and the next one comes a second later.
				synctest.Wait()
				if lacks(w) != "" {
					t.Errorf("once b answers the node lacks %q", lacks(w))
				}
			})
		})
	}
}

// A NODE THAT CAN'T REACH THE STORE THAT THE FILES WENT TO SERVES WHAT IT COULD BEFORE. It asks the one on that it had open, though the record names
// that no more, and puts nothing there; of what isn't there it says that it can't tell. Once it reaches the other it asks that one alone. Where the
// files come back meanwhile, the one that it had open needs no opening.
//
// Mutations: let go of it with the record, or with the next one; put there; take what it doesn't have for nowhere; ask it for good, or keep it for
// another time; open it anew.
func TestANodeServesWhatItHadUntilItReachesWhereThatWent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		store, err := objstore.NewStoreKept(w, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		put := func() (objstore.Object, error) {
			return store.Put(t.Context(), strings.NewReader("a file"), 100, objstore.PutMeta{})
		}
		before, err := put()
		if err != nil {
			t.Fatal(err)
		}
		has := func(when string, want error) {
			t.Helper()
			if _, got := store.Stat(t.Context(), before.Key); !errors.Is(got, want) {
				t.Errorf("%s what a has is answered %v, want %v", when, got, want)
			}
		}
		f.fail("b", errDenied)
		f.says("b")
		synctest.Wait()
		has("while b is out of reach", nil)
		if _, err = put(); !errors.Is(err, errDenied) {
			t.Errorf("one more is put with %v, want what keeps b from being reached", err)
		}
		if _, err = store.Stat(t.Context(), store.Mint()); !errors.Is(err, errDenied) || errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what a doesn't have: %v", err)
		}
		tried := f.tried()
		f.says("a")
		synctest.Wait()
		if _, err = put(); err != nil || goesBy(w) != "a (3)" || lacks(w) != "" || f.tried() != tried {
			t.Errorf("back in a, one is put with %v, the node goes by %s, lacks %q and opened %d more", err, goesBy(w), lacks(w), f.tried()-tried)
		}
		f.says("b")
		f.says("c", "b")
		synctest.Wait()
		has("while b is out of reach at the next record", nil)
		f.fail("b", nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		if goesBy(w) != "c, b (5)" {
			t.Errorf("once b is reached the node goes by %s", goesBy(w))
		}
		has("once b is reached", objstore.ErrNotFound)
		f.says("c", "?") // One that this build can't open.
		synctest.Wait()
		if !strings.HasSuffix(goesBy(w), ", b (6)") {
			t.Errorf("with another out of reach the node goes by %s, want b still, and not a, which it let go of", goesBy(w))
		}
	})
}

// A STORE THAT DIDN'T OPEN IS TRIED AS SOON AS THE RECORD IS WRITTEN ANEW, however long the next try was away: maybe somebody has seen to it.
//
// Mutation: wait for the next try.
func TestANewRecordHasAStoreTriedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.fail("b", errDenied)
		w := f.node(f.says("a", "b"))
		time.Sleep(time.Hour)
		synctest.Wait()
		f.fail("b", nil)
		if synctest.Wait(); lacks(w) != "b" {
			t.Fatalf("the premise: the node lacks %q", lacks(w))
		}
		f.says("a", "b", ">c")
		if synctest.Wait(); lacks(w) != "" {
			t.Errorf("with the record written anew the node lacks %q", lacks(w))
		}
	})
}

// A NODE GOES BY THE NEWEST RECORD THAT IT HEARD OF, and hears of each by a watch, which it begins again a second after one ended and later each
// time that none can be had.
//
// Mutations: watch once; begin again at once, or at the same pace for good.
func TestANodeGoesByTheNewestRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		first := f.says("a")
		w := f.node(first)
		synctest.Wait()
		f.says("a", "b")
		synctest.Wait()
		if goesBy(w) != "a, b (2)" {
			t.Fatalf("the node goes by %s, want what the watch says", goesBy(w))
		}
		f.ends()
		synctest.Wait()
		f.says("b", "a")
		synctest.Wait()
		if goesBy(w) != "a, b (2)" {
			t.Fatalf("the premise: the node goes by %s with no watch", goesBy(w))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if goesBy(w) != "b, a (3)" {
			t.Errorf("the node goes by %s a second after its watch ended", goesBy(w))
		}
		f.loses(errCut)
		f.ends()
		synctest.Wait()
		time.Sleep(3 * time.Second) // It tries after one, and after two more.
		synctest.Wait()
		f.loses(nil)
		f.says("b")
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if goesBy(w) != "b, a (3)" {
			t.Errorf("the node goes by %s after three of four seconds", goesBy(w))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if goesBy(w) != "b (4)" {
			t.Errorf("the node goes by %s after those", goesBy(w))
		}
	})
}

// WHAT A WATCH TELLS LATE IS NO NEWS to a node that found out more by itself, as one that put an object does. So it is where the store went back and
// that is at the version which the node went by as it began to watch.
//
// Mutations: go by a watch's older answer; hold it against what the node goes by as it comes; hold each against what the node went by as it began to
// watch.
func TestANodeNeverGoesBackToAnEarlierRecord(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"of a store that goes on": false, "of a store that went back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				f.late = make(chan struct{})
				w := f.node(f.says("a"))
				synctest.Wait()
				if back {
					for _, in := range []string{"b", "a", "b"} {
						f.says(in)
					}
					if err := w.Landed(t.Context(), "b"); err != nil || w.Record().Version != 4 {
						t.Fatalf("the premise: %v, and the node goes by %s", err, goesBy(w))
					}
					f.goesBack(1)
					f.ends()
					time.Sleep(time.Second)
					synctest.Wait()
					if goesBy(w) != "a (1)" {
						t.Fatalf("the premise: the node goes by %s", goesBy(w))
					}
				}
				f.says("b", "a")
				f.closes("b", "a")
				f.says("c", "b")
				if err := w.Landed(t.Context(), "b"); err != nil {
					t.Errorf("one in b: %v", err)
				}
				synctest.Wait()
				for _, heard := range []string{"nothing", "of the second record", "of the third", "of the fourth"} {
					if goesBy(w) != "c, b (4)" {
						t.Errorf("the node goes by %s where the watch has told it %s", goesBy(w), heard)
					}
					if heard != "of the fourth" {
						f.late <- struct{}{}
						synctest.Wait()
					}
				}
			})
		})
	}
}

// WHERE THE BROKER WAS PUT BACK FROM AN OLDER COPY OF ITS STORE THE NODE GOES BY THE RECORD THAT THIS HAS, as soon as it watches anew, and by each that
// is written after that, though all of them are at versions that it had gone past. So it puts where the others look and says of nothing that it is
// nowhere before it looked there. That holds as well where the version is the one that the node went by, of another record then, and where the copy is
// from before there was one.
//
// Mutations: go by a higher version alone; by the first that a watch says and by nothing lower after it; take a record at the same version for
// the same one.
func TestANodeGoesByTheRecordOfAStoreThatWentBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		to    int          // the version that the copy has
		since func(*fleet) // what is written before the node watches anew
		is    string       // what it goes by then
		puts  string       // the store that new objects go into, which a put is told of
	}{
		"to what it began with":            {to: 1, is: "a (1)", puts: "a"},
		"and was changed since":            {to: 1, since: func(f *fleet) { f.says("c", "a") }, is: "c, a (2)", puts: "c"},
		"and came to the same version":     {to: 1, since: func(f *fleet) { f.says("c", "a"); f.says("c") }, is: "c (3)", puts: "c"},
		"and went past it":                 {to: 1, since: func(f *fleet) { f.says("c", "a"); f.closes("c", "a"); f.says("c") }, is: "c (4)", puts: "c"},
		"to before there was one":          {to: 0, since: func(f *fleet) { f.says("c") }, is: "c (1)", puts: "c"},
		"to where the node was, unchanged": {to: 3, is: "b, a (3)", puts: "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				w := f.node(f.says("a"))
				f.says("a", "b")
				f.says("b", "a")
				synctest.Wait()
				if goesBy(w) != "b, a (3)" {
					t.Fatalf("the premise: the node goes by %s", goesBy(w))
				}
				f.goesBack(tc.to)
				if tc.since != nil {
					tc.since(f)
				}
				f.ends()
				time.Sleep(time.Second)
				synctest.Wait()
				if goesBy(w) != tc.is {
					t.Errorf("once it watches anew the node goes by %s, want %s", goesBy(w), tc.is)
				}
				if into, done := w.Putting(); into.Name != tc.puts {
					t.Errorf("a put goes into %s", into.Name)
				} else {
					done()
				}
				if err := w.Landed(t.Context(), tc.puts); err != nil {
					t.Errorf("one that is there: %v", err)
				}
				if again, err := w.Moved(t.Context(), w.Kept()); again || err != nil {
					t.Errorf("whether the files were moved since: %v, %v", again, err)
				}
				next := f.says("c", "b", "a")
				synctest.Wait()
				if w.Record().Version != next.Version || goesBy(w) != fmt.Sprintf("c, b, a (%d)", next.Version) {
					t.Errorf("the node goes by %s, and the record was written at %d since", goesBy(w), next.Version)
				}
			})
		})
	}
}

// A WATCH THAT BEGINS WITH NO RECORD IS AS GOOD AS ONE THAT BEGINS WITH ONE: what is written after it takes the place of what the node went by, however
// low that is. Until then the node says that there is none, and goes by what it had.
//
// Mutation: go by a higher version alone once a watch has said what it says first.
func TestTheRecordThatIsWrittenAnewIsGoneBy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		f.says("a", "b")
		synctest.Wait()
		f.goesBack(0)
		f.ends()
		time.Sleep(time.Second)
		synctest.Wait()
		if err := w.Landed(t.Context(), "a"); err == nil || errors.Is(err, whereabouts.ErrLeft) || goesBy(w) != "a, b (2)" {
			t.Errorf("with no record there: %v, and the node goes by %s", err, goesBy(w))
		}
		f.says("c")
		synctest.Wait()
		if goesBy(w) != "c (1)" {
			t.Errorf("once it is written anew the node goes by %s", goesBy(w))
		}
	})
}

// A PUT AND A LOOK FOR WHAT IS NOWHERE FIND OUT BY THEMSELVES THAT THE STORE WENT BACK, before any watch says so: the record that stands is the one
// to go by, at whatever version, and nobody is told to try again.
//
// Mutations: refuse a lower version; leave the node with what it had.
func TestAPutFindsTheRecordOfAStoreThatWentBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.silence()
		w := f.node(f.says("a"))
		synctest.Wait()
		f.says("a", "b")
		f.says("b", "a")
		f.says("b")
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, whereabouts.ErrLeft) || w.Record().Version != 4 {
			t.Fatalf("the premise: %v, and the node goes by %s", err, goesBy(w))
		}
		f.goesBack(3)
		if err := w.Landed(t.Context(), "a"); err != nil || w.Record().Version != 3 {
			t.Errorf("one in a, which is looked into by the copy: %v, and the node goes by %s", err, goesBy(w))
		}
		f.goesBack(1)
		if again, err := w.Moved(t.Context(), w.Kept()); !again || err != nil || w.Record().Version != 1 {
			t.Errorf("what neither had: %v, %v, and the node goes by %s", again, err, goesBy(w))
		}
		if again, err := w.Moved(t.Context(), w.Kept()); again || err != nil {
			t.Errorf("what that hasn't either: %v, %v", again, err)
		}
		if err := w.Landed(t.Context(), "b"); !errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("one in b, which isn't by the copy: %v", err)
		}
		synctest.Wait()
		if goesBy(w) != "a (1)" || lacks(w) != "" {
			t.Errorf("the node goes by %s and lacks %q", goesBy(w), lacks(w))
		}
	})
}

// ANOTHER RECORD AT THE VERSION THAT THE NODE GOES BY DOESN'T STAND FOR THE ONE THAT IS GONE, as a store comes to have it that went back. What was put
// where nobody looks any more has to be put again, and of a file that is where the node doesn't look yet nobody says that it is nowhere: neither who
// asked before the node went by that record, nor who had its answers from the stores of the one before.
//
// Mutations: ask the fleet about the version that the node goes by; compare versions to tell whether the files were moved.
func TestARecordStandsForNoOtherAtItsVersion(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{"a put comes first": "put", "a look for what is nowhere does": "look"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				f.silence()
				w := f.node(f.says("a"))
				synctest.Wait()
				f.says("a", "b")
				f.says("b", "a")
				if err := w.Landed(t.Context(), "b"); err != nil || goesBy(w) != "b, a (3)" {
					t.Fatalf("the premise: %v, and the node goes by %s", err, goesBy(w))
				}
				asked := w.Kept()
				f.goesBack(1)
				f.says("c", "a")
				f.says("c")
				if first == "put" {
					err := w.Landed(t.Context(), "b")
					if synctest.Wait(); !errors.Is(err, whereabouts.ErrLeft) || goesBy(w) != "c (3)" {
						t.Errorf("one in b, which is left: %v, and the node goes by %s", err, goesBy(w))
					}
				}
				again, err := w.Moved(t.Context(), asked)
				if synctest.Wait(); !again || err != nil || goesBy(w) != "c (3)" {
					t.Errorf("what neither b nor a has: %v, %v, and the node goes by %s", again, err, goesBy(w))
				}
				if again, err := w.Moved(t.Context(), w.Kept()); again || err != nil {
					t.Errorf("what c doesn't have either: %v, %v", again, err)
				}
			})
		})
	}
}

// WHAT WAS FOUND WHERE THE FILES ARE COUNTS AS LONG AS THE NODE GOES BY THE SAME RECORD UNDER ONE WATCH. A store that went back ends the watch and may have
// the record as it was, without what came into its own bucket since; and with none on, nothing would tell the node. Nor does it go by a record that it is
// yet to hear of, or by another at the version of its own.
//
// Mutations: compare versions; count the records alone, or the watches that ended; say so with no watch on, or before that has said anything.
func TestWhatWasFoundCountsUnderOneWatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.late = make(chan struct{}) // or the node may hear of the second record before it is asked about it
		first := f.says("a")
		begins := make(chan struct{})
		f.begins = func() { <-begins }
		w := f.node(first)
		synctest.Wait()
		if _, _, ok := w.KeptBy(first); ok {
			t.Error("with a watch that has said nothing yet, what is found counts")
		}
		close(begins)
		synctest.Wait()
		by := func(record coord.ObjectBackends, want bool) uint64 {
			t.Helper()
			kept, since, ok := w.KeptBy(record)
			if ok != want || kept.In != w.Kept().In {
				t.Errorf("the node goes by %s, and says of a record at %d that it goes by it: %v, with files in %s", goesBy(w), record.Version, ok, kept.In.Name)
			}
			return since
		}
		one := by(first, true)
		if by(first, true) != one {
			t.Error("with nothing heard since, what was found doesn't count")
		}
		second := f.says("a", "b")
		by(second, false)
		f.late <- struct{}{}
		synctest.Wait()
		by(first, false)
		two := by(second, true)
		f.ends()
		synctest.Wait()
		by(second, false)
		time.Sleep(time.Second)
		synctest.Wait()
		three := by(second, true)
		f.goesBack(1)
		other := f.says("c")
		by(other, false)
		f.ends()
		time.Sleep(time.Second)
		synctest.Wait()
		by(second, false)
		if four := by(other, true); one == two || two == three || three == four {
			t.Errorf("what was found counts on: %d, with another record %d, with that watch ended %d, and with another at the same version %d", one, two, three, four)
		}
	})
}

// A PUT MAY FIND A NEWER RECORD WHILE THE FIRST ANSWER OF A WATCH IS ON ITS WAY, and the node doesn't go back for that one. So it is as well where the
// store went back, and both are at lower versions than the node had come to, or the newer one at just that.
//
// Mutations: go by a watch's first answer always; hold it against what the node goes by once the watch is there, or as it comes; tell by the version what
// the node went by as the watch was asked for.
func TestAFirstAnswerThatWasOvertakenIsNoNews(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		to          int
		before      []string // what is written before the one that the put finds
		found, next string   // what the node goes by once the put found that, and once the watch told it of the one after
	}{
		"of a store that goes on":           {to: 3, found: "c, b, a (4)", next: "c, b (5)"},
		"of a store that went back":         {to: 1, found: "c, b, a (2)", next: "c, b (3)"},
		"where that is at the same version": {to: 1, before: []string{"c"}, found: "c, b, a (3)", next: "c, b (4)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				w := f.node(f.says("a"))
				f.says("a", "b")
				f.says("b", "a")
				synctest.Wait()
				f.goesBack(tc.to)
				f.mu.Lock()
				f.asks = func() {
					for _, in := range tc.before {
						f.says(in, "a")
					}
					f.says("c", "b", "a")
					if err := w.Landed(t.Context(), "a"); err != nil || goesBy(w) != tc.found {
						t.Errorf("one in a: %v, and the node goes by %s, want %s", err, goesBy(w), tc.found)
					}
				}
				f.late = make(chan struct{})
				f.mu.Unlock()
				f.ends()
				time.Sleep(time.Second)
				synctest.Wait()
				if goesBy(w) != tc.found {
					t.Errorf("once the watch says what was before that, the node goes by %s, want %s", goesBy(w), tc.found)
				}
				f.says("c", "b")
				tells := slices.Repeat([]string{tc.found}, len(tc.before)+1)
				for _, want := range append(tells, tc.next) {
					f.late <- struct{}{}
					synctest.Wait()
					if goesBy(w) != want {
						t.Errorf("the node goes by %s, and the watch told it of %s", goesBy(w), want)
					}
				}
			})
		})
	}
}

// NOR IS WHAT A PUT FOUND THE LAST WORD: the watch that was asked for before it may say first what was written after both, and pass over the one between.
//
// Mutation: go by nothing that a watch says first once the node goes by another record than it did as it asked.
func TestAFirstAnswerIsNewsWhereItIsNewerThanWhatAPutFound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		synctest.Wait()
		f.mu.Lock()
		f.begins = func() {
			f.says("b", "a")
			if err := w.Landed(t.Context(), "a"); err != nil || goesBy(w) != "b, a (2)" {
				t.Errorf("one in a: %v, and the node goes by %s", err, goesBy(w))
			}
			f.closes("b", "a")
		}
		f.mu.Unlock()
		f.ends()
		time.Sleep(time.Second)
		synctest.Wait()
		if goesBy(w) != "b, a (3)" {
			t.Errorf("the node goes by %s, and the watch said first that they were closed", goesBy(w))
		}
	})
}

// A WATCH THAT BEGINS ANEW AND SAYS THE SAME TELLS THE NODE NOTHING: a store that didn't open is tried when it would have been.
//
// Mutation: take each first answer for another record.
func TestAWatchThatSaysTheSameChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.fail("b", errDenied)
		w := f.node(f.says("a", "b"))
		time.Sleep(time.Hour)
		synctest.Wait()
		for tried := f.tried(); f.tried() == tried; synctest.Wait() {
			time.Sleep(time.Second) // Up to right after a try, with a minute until the next.
		}
		tried := f.tried()
		f.ends()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if f.tried() != tried || lacks(w) != "b" {
			t.Errorf("with a watch begun anew %d stores were tried, and the node lacks %q", f.tried()-tried, lacks(w))
		}
	})
}

// A STORE THAT DOESN'T OPEN HOLDS UP NOTHING THAT ANOTHER HAS, and is asked for nothing that it could be taken not to have. It is said which
// that is and why, and it is tried again until it opens, a second later and less often from then on.
//
// Mutations: go by no record that names it; take what it may have for nowhere; leave it closed for good; say nothing of it.
func TestAStoreThatDoesNotOpenHoldsUpNothingElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		store, err := objstore.NewStoreKept(w, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		put := func(what string) objstore.Object {
			o, err := store.Put(t.Context(), strings.NewReader(what), 100, objstore.PutMeta{})
			if err != nil {
				t.Fatalf("put %q: %v", what, err)
			}
			return o
		}
		before := put("before")
		f.fail("b", errDenied)
		f.says("a", "b")
		synctest.Wait()
		if s := w.State(); s.Version != 2 || len(s.Unopened) != 1 || s.Unopened[0].Name != "b" || !errors.Is(s.Unopened[0].Why, errDenied) {
			t.Errorf("the node says %+v", s)
		}
		after := put("after")
		for _, o := range []objstore.Object{before, after} {
			if _, err := store.Stat(t.Context(), o.Key); err != nil {
				t.Errorf("what a has: %v", err)
			}
		}
		if _, err := store.Stat(t.Context(), store.Mint()); !errors.Is(err, errDenied) || errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what a doesn't have: %v", err)
		}
		tried := f.tried()
		time.Sleep(6 * time.Second) // After one second, and after two more.
		synctest.Wait()
		if n := f.tried() - tried; n != 2 {
			t.Errorf("it was tried %d times in six seconds, want 2", n)
		}
		f.fail("b", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if s := w.State(); s.Version != 2 || len(s.Unopened) != 0 {
			t.Errorf("the node says %+v once it opens", s)
		}
		if _, err := store.Stat(t.Context(), store.Mint()); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what neither has: %v", err)
		}
		tried = f.tried()
		time.Sleep(time.Hour)
		synctest.Wait()
		if f.tried() != tried {
			t.Errorf("open, it is tried again")
		}
	})
}

// A STORE IS REACHED AS IT WAS UNTIL IT OPENS AS THE RECORD SAYS: with another password that is mistyped, a node keeps the one that works, and
// says that the new one doesn't. One that nothing changed of is opened no second time.
//
// Mutations: let go of the one that works; say nothing of the one that doesn't; open each at every record, or one that is reached as it is to be
// again; go by the settings alone, whoever was told of them.
func TestAStoreIsReachedAsBeforeUntilItOpensAnew(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a as x"))
		as := func() string {
			if c, ok := w.Kept().In.Backend.(*client); ok {
				return c.as
			}
			return "no store at all"
		}
		first := w.Kept().In.Backend
		f.says("a as x", "b")
		synctest.Wait()
		if n := f.tried(); w.Kept().In.Backend != first || n != 2 {
			t.Errorf("with nothing changed of it, a is another client, after %d were opened", n)
		}
		f.fail("a", errDenied)
		f.says("a as y")
		synctest.Wait()
		if s := w.State(); as() != "x" || len(s.Unopened) != 1 || s.Unopened[0].Name != "a" || s.Version != 3 {
			t.Errorf("it is reached as %q, and the node says %+v", as(), s)
		}
		tried := f.tried()
		f.says("a as x")
		synctest.Wait()
		if s := w.State(); as() != "x" || len(s.Unopened) != 0 || f.tried() != tried {
			t.Errorf("with that taken back it is reached as %q after %d more tries, and the node says %+v", as(), f.tried()-tried, s)
		}
		f.says("a as y")
		synctest.Wait()
		f.fail("a", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if s := w.State(); as() != "y" || len(s.Unopened) != 0 {
			t.Errorf("once it opens it is reached as %q, and the node says %+v", as(), s)
		}
		before := w.Kept().In.Backend
		f.says("a as y told")
		synctest.Wait()
		if s := w.State(); w.Kept().In.Backend == before || len(s.Unopened) != 0 {
			t.Errorf("once every node is told of it, it is reached as the node's own file has it, and the node says %+v", s)
		}
	})
}

// WHAT A STORE IS REACHED WITH CHANGES WITHOUT THE RECORD, as a credential that this only names: within a minute the node opens the store anew,
// and uses the one that it has until that worked. So a credential that is mistyped, or of which only the half was changed yet, takes no file from
// anybody, and neither does one that nobody can read just now.
//
// Mutations: never ask; let go of the one that works; take no answer for a change; open each store anew at every look; wait on as long as after
// the try before.
func TestAStoreIsOpenedAnewOnceItsCredentialsAreOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a", "b"))
		for i, step := range []struct {
			with     string        // what a is to be reached with from now on
			hidden   error         // why nobody says so
			why      error         // why it doesn't open that way
			after    time.Duration // when the node is looked at
			is       string        // what it reaches a with by then
			opens    int           // how many stores it opened until then, or tried to
			unopened int
		}{
			{after: time.Hour},
			{with: "x", after: 59 * time.Second},
			{with: "x", after: time.Second, is: "x", opens: 1},
			{with: "y", hidden: errCut, after: time.Minute, is: "x"},
			{with: "y", why: errDenied, after: time.Minute, is: "x", opens: 1, unopened: 1},
			{with: "y", why: errDenied, after: time.Second, is: "x", opens: 1, unopened: 1},
			{with: "y", after: 2 * time.Second, is: "y", opens: 1},
			{with: "y", after: time.Hour, is: "y"},
		} {
			f.mu.Lock()
			f.keys["a"], f.hidden, f.fails["a"], f.opens = step.with, step.hidden, step.why, 0
			f.mu.Unlock()
			time.Sleep(step.after)
			synctest.Wait()
			c, ok := w.Kept().In.Backend.(*client)
			if s := w.State(); !ok || c.with != step.is || f.tried() != step.opens || len(s.Unopened) != step.unopened {
				t.Errorf("step %d: it is reached with %+v after %d tries, and the node says %+v; want %q after %d and %d unopened", i, c, f.tried(), s,
					step.is, step.opens, step.unopened)
			}
		}
	})
}

// WHETHER CREDENTIALS ARE OTHERS BY NOW IS ASKED BESIDE ALL ELSE: a secret store that takes its time holds up no newer record.
//
// Mutation: ask between two records.
func TestASlowSecretStoreHoldsUpNoRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		f.mu.Lock()
		f.slowly = 5 * time.Second
		f.mu.Unlock()
		time.Sleep(time.Minute)
		synctest.Wait()
		f.says("b", "a")
		synctest.Wait()
		if goesBy(w) != "b, a (2)" || lacks(w) != "" {
			t.Errorf("while it is asked about a, the node goes by %s and lacks %q", goesBy(w), lacks(w))
		}
	})
}

// A NODE COUNTS THE PUTS THAT ARE UNDER WAY INTO A STORE THAT ITS RECORD LEAVES, and says so once the last of them is done: whoever moves the
// files may wait for them. Those into the store that new ones go to are nobody's concern.
//
// Mutations: count all of them; let one begin in the store that is left; say nothing at the last; forget one where another ends.
func TestTheLastPutIntoAStoreThatIsLeftIsTold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		told := new(atomic.Int32)
		w, err := whereabouts.Open(t.Context(), f.config(), f.says("a"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { w.Run(ctx, func() { told.Add(1) }) })
		_, one := w.Putting()
		_, other := w.Putting()
		if n := w.State().Puts; n != 0 {
			t.Errorf("%d are under way into a store that nobody leaves", n)
		}
		f.says("b", "a")
		synctest.Wait()
		into, third := w.Putting()
		if s := w.State(); into.Name != "b" || s.Puts != 2 || told.Load() != 2 {
			t.Errorf("one more goes into %s, the node says %+v and told of the record and of b %d times", into.Name, s, told.Load())
		}
		one()
		third()
		if s := w.State(); s.Puts != 1 || told.Load() != 2 {
			t.Errorf("with one of them done the node says %+v and told of it %d times", s, told.Load()-2)
		}
		other()
		if s := w.State(); s.Puts != 0 || told.Load() != 3 {
			t.Errorf("with both done the node says %+v and told of it %d times", s, told.Load()-2)
		}
		stop()
		running.Wait()
	})
}

// AN ADDRESS THAT A CLIENT WAS GIVEN COUNTS UNTIL IT RUNS OUT, whether the client uses it or not, once the store that it is into is left. The
// last to run out is what the node says.
//
// Mutations: say it of the store that new ones go to; go by the last that was given; say nothing of one that is given late.
func TestAnAddressIntoAStoreThatIsLeftIsTold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		told := new(atomic.Int32)
		w, err := whereabouts.Open(t.Context(), f.config(), f.says("a"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { w.Run(ctx, func() { told.Add(1) }) })
		until := func(minutes int) time.Time { return time.Now().Add(time.Duration(minutes) * time.Minute) }
		w.Signed("a", until(20))
		w.Signed("a", until(10))
		if s := w.State(); !s.Signed.IsZero() || told.Load() != 0 {
			t.Errorf("while new ones go to a the node says %+v, and told of it %d times", s, told.Load())
		}
		f.says("b", "a")
		synctest.Wait()
		w.Signed("b", until(60))
		if s := w.State(); !s.Signed.Equal(until(20)) || told.Load() != 2 {
			t.Errorf("once a is left the node says %+v, want until %s, and told of the record and of b %d times", s, until(20), told.Load())
		}
		w.Signed("a", until(15))
		w.Signed("a", until(30))
		if s := w.State(); !s.Signed.Equal(until(30)) || told.Load() != 3 {
			t.Errorf("with one that was given late the node says %+v, want until %s, and told of it %d times", s, until(30), told.Load()-2)
		}
		stop()
		running.Wait()
	})
}

// THE STORE THAT THE FILES GO INTO NEXT IS OPENED AHEAD, once, and holds up nothing while it doesn't open: nothing is in it yet, so that what
// the others don't have is nowhere. The node says that it can't reach it, and which of the record's stores it is. Whoever asks for it by its name
// has it once it is open.
//
// Mutations: leave it for when they go there; look for files in it; open it anew as they go there; say that it is the first, or that there is
// none; give another in its place, or one that isn't open.
func TestTheNextStoreIsOpenedAhead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.fail("b", errDenied)
		w := f.node(f.says("a", ">b"))
		store, err := objstore.NewStoreKept(w, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if s := w.State(); goesBy(w) != "a (1)" || len(s.Unopened) != 1 || s.Unopened[0].Name != "b" || s.Unopened[0].At != 1 ||
			s.Next == nil || !s.Next.Same(entry("b")) || s.NextAt != 1 {
			t.Errorf("the node goes by %s and says %+v", goesBy(w), s)
		}
		reached := func() (names string) {
			for _, name := range []string{"a", "b", "c"} {
				b, is := w.Reached(name)
				if c, ours := b.(*client); is && (!ours || c.Backend != f.stores[name]) {
					name = "another for " + name
				}
				if is {
					names += name
				}
			}
			return names
		}
		if names := reached(); names != "a" {
			t.Errorf("the node has %q open", names)
		}
		if _, err = store.Stat(t.Context(), store.Mint()); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what a doesn't have: %v", err)
		}
		f.fail("b", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if s := w.State(); goesBy(w) != "a (1)" || len(s.Unopened) != 0 || reached() != "ab" {
			t.Errorf("once b opens the node goes by %s, has %q open and says %+v", goesBy(w), reached(), s)
		}
		tried := f.tried()
		f.says("b", "a")
		synctest.Wait()
		if n := f.tried() - tried; goesBy(w) != "b, a (2)" || n != 0 {
			t.Errorf("the node goes by %s, and opened %d more", goesBy(w), n)
		}
	})
}

// A NODE STARTS WHERE IT CAN PUT: with the store that new objects go into out of reach it doesn't, and with any other it does.
//
// Mutations: start without the one; refuse to without the other.
func TestANodeStartsWhereItCanPut(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	f.fail("b", errDenied)
	if _, err := whereabouts.Open(t.Context(), f.config(), f.says("b", "a")); !errors.Is(err, errDenied) || !strings.Contains(err.Error(), "(b)") {
		t.Errorf("without the store that new objects go into: %v", err)
	}
	w, err := whereabouts.Open(t.Context(), f.config(), f.says("a", "b"))
	if err != nil || len(w.State().Unopened) != 1 {
		t.Errorf("without another: %v", err)
	}
}

// A STORE THAT ONLY A LATER BUILD KNOWS IS LIKE ONE THAT DOESN'T OPEN: what is in the others is found, and what may be in that one isn't said to
// be nowhere. An object that went into one that this build knows is judged as ever.
//
// Mutations: go by no record that names one; leave it out.
func TestAStoreOfALaterBuildIsOneThatDoesNotOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		w := f.node(f.says("a"))
		f.says("a", "?")
		synctest.Wait()
		if s := w.State(); s.Version != 2 || len(s.Unopened) != 1 || !strings.Contains(s.Unopened[0].Name, "?") {
			t.Errorf("the node says %+v", s)
		}
		if err := w.Landed(t.Context(), "a"); err != nil {
			t.Errorf("one in a: %v", err)
		}
		f.closes("?", "a")
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("one in a once that is left: %v", err)
		}
	})
}
