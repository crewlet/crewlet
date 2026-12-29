package whereabouts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	*coordmemory.Fleet
	t *testing.T

	mu     sync.Mutex
	fails  map[string]error // why a store doesn't open
	opens  int              // how many were tried
	deaf   bool             // a watch says what there is as it begins, and nothing more
	late   chan struct{}    // or says each thing after that only once it gets one of these, where there is one
	ended  chan struct{}    // closed as a watch is to end
	cut    error            // why nobody answers
	read   func()           // runs once the record was read, before that is answered
	behind bool             // it is read as it was first written
}

// client is one way to reach a store.
type client struct {
	*memobj.Backend
	as string
}

func newFleet(t *testing.T) *fleet {
	return &fleet{Fleet: coordmemory.NewFleet(), t: t, fails: map[string]error{}, ended: make(chan struct{})}
}

// settings are a store's in a record.
type settings struct {
	Store string `json:"store"`
	As    string `json:"as"`
}

// entry is a store of a record, "a", or "a as x" with something else in how it is reached. One called "?" is a later build's.
func entry(says string) coord.ObjectBackend {
	name, as, _ := strings.Cut(says, " as ")
	is, _ := json.Marshal(settings{name, as}) // Strings, which have no way to fail.
	return coord.ObjectBackend{Settings: is}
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
	was, _, err := f.Fleet.ObjectBackends(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	next := coord.ObjectBackends{In: entry(in), Closed: closed, Version: was.Version}
	for _, name := range also {
		if ahead, ok := strings.CutPrefix(name, ">"); ok {
			to := entry(ahead)
			next.Next = &to
			continue
		}
		next.Also = append(next.Also, entry(name))
	}
	is, ok, err := f.SetObjectBackends(f.t.Context(), next)
	if err != nil || !ok {
		f.t.Fatalf("SetObjectBackends(%+v) = %v, %v", next, ok, err)
	}
	return is
}

func (f *fleet) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	f.mu.Lock()
	cut, read, behind := f.cut, f.read, f.behind
	f.read = nil
	f.mu.Unlock()
	if cut != nil {
		return coord.ObjectBackends{}, false, cut
	}
	is, found, err := f.Fleet.ObjectBackends(ctx)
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
	cut := f.cut
	f.mu.Unlock()
	if cut != nil {
		return false, cut
	}
	return f.Fleet.ObjectBackendsStand(ctx, version)
}

func (f *fleet) WatchObjectBackends(ctx context.Context) (<-chan coord.ObjectBackendsUpdate, error) {
	f.mu.Lock()
	deaf, late, ended, cut := f.deaf, f.late, f.ended, f.cut
	f.mu.Unlock()
	if cut != nil {
		return nil, cut
	}
	ctx, stop := context.WithCancel(ctx)
	updates, err := f.Fleet.WatchObjectBackends(ctx)
	if err != nil {
		stop()
		return nil, err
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

func (f *fleet) open(_ context.Context, b coord.ObjectBackend) (objstore.Backend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens++
	var is settings
	if err := json.Unmarshal(b.Settings, &is); err != nil {
		return nil, err
	}
	if err := f.fails[is.Store]; err != nil {
		return nil, err
	}
	return &client{memobj.New(), is.As}, nil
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
	running.Go(func() { w.Run(ctx) })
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
	return fmt.Sprintf("%s (%d)", strings.Join(names, ", "), kept.Version)
}

var errCut = errors.New("no quorum")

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
				if kept := w.Kept(); kept.Version != is.Version {
					t.Errorf("the node goes by %s, and the record is at %d", goesBy(w), is.Version)
				}
			})
		})
	}
}

// THE RECORD MAY CHANGE ONCE MORE AS IT IS READ, and what was read has to stand before anybody goes by it. Where it can't be asked, or is read
// as it was before, nobody can say: the object isn't stored then, and it isn't said to be in a store that was left.
//
// Mutations: go by the record that was read; answer yes, or that the store was left, where nobody can say.
func TestAPutGoesByARecordThatStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.silence()
		w := f.node(f.says("a"))
		f.says("b", "a")
		f.read = func() { f.closes("b", "a") }
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("closed as the record was read: %v", err)
		}
		f.says("a", "b")
		f.behind = true
		if err := w.Landed(t.Context(), "a"); err == nil || errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("read as it was before: %v", err)
		}
		f.behind = false
		f.loses(errCut)
		if err := w.Landed(t.Context(), "a"); !errors.Is(err, errCut) || errors.Is(err, whereabouts.ErrLeft) {
			t.Errorf("where nobody answers: %v", err)
		}
	})
}

// WHAT NO STORE HAS IS NOWHERE ONLY WHILE THE RECORD IS THE ONE THAT THE NODE GOES BY. Else it waits until it goes by the next, whose stores are
// asked then, and no longer than an object store may stall. Where nobody can say whether it is, nobody says that the object is nowhere.
//
// Mutations: go by what the node heard; answer before it goes by the next, or never; take what nobody can say for no.
func TestWhatIsNowhereWaitsForTheNextRecord(t *testing.T) {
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

// A NODE THAT STILL OPENS THE NEXT STORE SAYS SO of what the others don't have.
//
// Mutation: wait for good; answer that it is nowhere.
func TestWhatIsNowhereWaitsNoLongerThanAStoreMayStall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		config, opens := f.config(), make(chan struct{})
		config.Open = func(ctx context.Context, b coord.ObjectBackend) (objstore.Backend, error) {
			if name, _ := f.name(b); name == "b" {
				<-opens
			}
			return f.open(ctx, b)
		}
		w, err := whereabouts.Open(t.Context(), config, f.says("a"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { w.Run(ctx) })
		f.says("a", "b")
		began := time.Now()
		if again, err := w.Moved(t.Context(), w.Kept()); again || err == nil || time.Since(began) != objstore.Stall {
			t.Errorf("after %s it answers %v, %v, want an error after %s", time.Since(began), again, err, objstore.Stall)
		}
		if goesBy(w) != "a (1)" {
			t.Errorf("the node goes by %s while it opens the next", goesBy(w))
		}
		close(opens)
		synctest.Wait()
		if goesBy(w) != "a, b (2)" {
			t.Errorf("the node goes by %s once that is open", goesBy(w))
		}
		stop()
		running.Wait()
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

// WHAT A WATCH TELLS LATE IS NO NEWS to a node that found out more by itself, as one that put an object does.
//
// Mutation: go by a watch's older answer.
func TestANodeNeverGoesBackToAnEarlierRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.late = make(chan struct{})
		w := f.node(f.says("a"))
		synctest.Wait()
		f.says("b", "a")
		f.says("c", "b", "a")
		if err := w.Landed(t.Context(), "a"); err != nil {
			t.Errorf("one in a: %v", err)
		}
		synctest.Wait()
		for _, heard := range []string{"nothing", "of the second record", "of the third"} {
			if goesBy(w) != "c, b, a (3)" {
				t.Errorf("the node goes by %s where the watch has told it %s", goesBy(w), heard)
			}
			if heard != "of the third" {
				f.late <- struct{}{}
				synctest.Wait()
			}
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
		denied := errors.New("access denied")
		f.fail("b", denied)
		f.says("a", "b")
		synctest.Wait()
		if s := w.State(); s.Version != 2 || len(s.Unopened) != 1 || s.Unopened[0].Name != "b" || !errors.Is(s.Unopened[0].Why, denied) {
			t.Errorf("the node says %+v", s)
		}
		after := put("after")
		for _, o := range []objstore.Object{before, after} {
			if _, err := store.Stat(t.Context(), o.Key); err != nil {
				t.Errorf("what a has: %v", err)
			}
		}
		if _, err := store.Stat(t.Context(), store.Mint()); !errors.Is(err, denied) || errors.Is(err, objstore.ErrNotFound) {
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
// Mutations: let go of the one that works; say nothing of the one that doesn't; open each at every record.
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
		f.fail("a", errors.New("access denied"))
		f.says("a as y")
		synctest.Wait()
		if s := w.State(); as() != "x" || len(s.Unopened) != 1 || s.Unopened[0].Name != "a" || s.Version != 3 {
			t.Errorf("it is reached as %q, and the node says %+v", as(), s)
		}
		f.fail("a", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if s := w.State(); as() != "y" || len(s.Unopened) != 0 {
			t.Errorf("once it opens it is reached as %q, and the node says %+v", as(), s)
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
		config, told := f.config(), 0
		config.Changed = func() { told++ }
		w, err := whereabouts.Open(t.Context(), config, f.says("a"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { w.Run(ctx) })
		_, one := w.Putting()
		_, other := w.Putting()
		if n := w.State().Puts; n != 0 {
			t.Errorf("%d are under way into a store that nobody leaves", n)
		}
		f.says("b", "a")
		synctest.Wait()
		into, third := w.Putting()
		if s := w.State(); into.Name != "b" || s.Puts != 2 || told != 1 {
			t.Errorf("one more goes into %s, the node says %+v and told of it %d times", into.Name, s, told)
		}
		one()
		third()
		if s := w.State(); s.Puts != 1 || told != 1 {
			t.Errorf("with one of them done the node says %+v and told of it %d times", s, told)
		}
		other()
		if s := w.State(); s.Puts != 0 || told != 2 {
			t.Errorf("with both done the node says %+v and told of it %d times", s, told)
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
		config, told := f.config(), 0
		config.Changed = func() { told++ }
		w, err := whereabouts.Open(t.Context(), config, f.says("a"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { w.Run(ctx) })
		until := func(minutes int) time.Time { return time.Now().Add(time.Duration(minutes) * time.Minute) }
		w.Signed("a", until(20))
		w.Signed("a", until(10))
		if s := w.State(); !s.Signed.IsZero() || told != 0 {
			t.Errorf("while new ones go to a the node says %+v, and told of it %d times", s, told)
		}
		f.says("b", "a")
		synctest.Wait()
		w.Signed("b", until(60))
		if s := w.State(); !s.Signed.Equal(until(20)) || told != 1 {
			t.Errorf("once a is left the node says %+v, want until %s, and told of it %d times", s, until(20), told)
		}
		w.Signed("a", until(15))
		w.Signed("a", until(30))
		if s := w.State(); !s.Signed.Equal(until(30)) || told != 2 {
			t.Errorf("with one that was given late the node says %+v, want until %s, and told of it %d times", s, until(30), told)
		}
		stop()
		running.Wait()
	})
}

// THE STORE THAT THE FILES GO INTO NEXT IS OPENED AHEAD, once, and holds up nothing while it doesn't open: nothing is in it yet, so that what
// the others don't have is nowhere. The node says that it can't reach it.
//
// Mutations: leave it for when they go there; look for files in it; open it anew as they go there.
func TestTheNextStoreIsOpenedAhead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t)
		f.fail("b", errors.New("access denied"))
		w := f.node(f.says("a", ">b"))
		store, err := objstore.NewStoreKept(w, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if s := w.State(); goesBy(w) != "a (1)" || len(s.Unopened) != 1 || s.Unopened[0].Name != "b" {
			t.Errorf("the node goes by %s and says %+v", goesBy(w), s)
		}
		if _, err = store.Stat(t.Context(), store.Mint()); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("what a doesn't have: %v", err)
		}
		f.fail("b", nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if s := w.State(); goesBy(w) != "a (1)" || len(s.Unopened) != 0 {
			t.Errorf("once b opens the node goes by %s and says %+v", goesBy(w), s)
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
	denied := errors.New("access denied")
	f.fail("b", denied)
	if _, err := whereabouts.Open(t.Context(), f.config(), f.says("b", "a")); !errors.Is(err, denied) || !strings.Contains(err.Error(), "(b)") {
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
