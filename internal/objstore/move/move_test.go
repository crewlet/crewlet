package move

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// store is the twin, with what a store can do to a pass. A nil hook does nothing.
type store struct {
	*memobj.Backend

	mu sync.Mutex
	// puts is each name that was put, and sizes how large its body said it would be, -1 where it didn't.
	puts  []string
	sizes []int64
	// ranges is how many ranged listings were begun, and listed how many names either kind handed on.
	ranges, listed int

	onPut   func(ctx context.Context, name string) error
	onGet   func(name string) error
	onStat  func(name string, i objstore.Info) (objstore.Info, error)
	onList  func() error
	onClock func() error
	reorder func([]objstore.Info)
	undated map[string]bool
	hidden  map[string]bool // what no listing says anything of
}

func newStore() *store { return &store{Backend: memobj.New()} }

func (s *store) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	size, known := objstore.MostOf(r)
	if !known {
		size = -1
	}
	s.mu.Lock()
	s.puts, s.sizes = append(s.puts, name), append(s.sizes, size)
	s.mu.Unlock()
	if s.onPut != nil {
		if err := s.onPut(ctx, name); err != nil {
			return err
		}
	}
	return s.Backend.Put(ctx, name, r, m)
}

func (s *store) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if s.onGet != nil {
		if err := s.onGet(name); err != nil {
			return nil, err
		}
	}
	return s.Backend.Get(ctx, name, off, n)
}

func (s *store) Stat(ctx context.Context, name string) (objstore.Info, error) {
	i, err := s.Backend.Stat(ctx, name)
	if err == nil && s.onStat != nil {
		return s.onStat(name, i)
	}
	return i, err
}

func (s *store) Clock(ctx context.Context) (time.Time, error) {
	if s.onClock != nil {
		if err := s.onClock(); err != nil {
			return time.Time{}, err
		}
	}
	return s.Backend.Clock(ctx)
}

func (s *store) List(ctx context.Context, visit func(objstore.Info) error) error {
	return s.dated(s.Backend.List(ctx, s.hiding(visit)))
}

func (s *store) ListRange(ctx context.Context, after, through string, visit func(objstore.Info) error) error {
	s.mu.Lock()
	s.ranges++
	s.mu.Unlock()
	if s.onList != nil {
		if err := s.onList(); err != nil {
			return err
		}
	}
	if s.reorder == nil {
		return s.dated(s.Backend.ListRange(ctx, after, through, s.hiding(visit)))
	}
	var all []objstore.Info
	if err := s.Backend.ListRange(ctx, after, through, func(i objstore.Info) error {
		all = append(all, i)
		return nil
	}); err != nil {
		return err
	}
	s.reorder(all)
	for _, i := range all {
		if err := visit(i); err != nil {
			return err
		}
	}
	return nil
}

// hiding leaves out what is hidden, and what the store has no date for, which [store.dated] then says.
func (s *store) hiding(visit func(objstore.Info) error) func(objstore.Info) error {
	return func(i objstore.Info) error {
		if s.undated[i.Name] || s.hidden[i.Name] {
			return nil
		}
		s.mu.Lock()
		s.listed++
		s.mu.Unlock()
		return visit(i)
	}
}

func (s *store) dated(err error) error {
	if err == nil && len(s.undated) > 0 {
		return objstore.ErrUndated
	}
	return err
}

// taken is each name put since the last call, in their order.
func (s *store) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Sorted(slices.Values(s.puts))
	s.puts = nil
	return names
}

// listsWhole hides that a store can list a range, as the broker's can't.
type listsWhole struct{ objstore.Backend }

// rows is what the company's rows say, of which a node that is behind holds only some.
type rows struct {
	t      *testing.T
	named  map[objstore.Key]objstore.Reference
	unseen map[objstore.Key]bool // by a read that needn't be current
	broken bool                  // whether some row can't be read
	unread string                // what else can't be that may name one
	others []objstore.Key        // what something else names
	spared []objstore.Key        // what a reader goes on without
	unsaid error                 // why that can't be said
	fails  error
	asked  int // how often what a store lacks was
}

func (r *rows) Named(_ context.Context, among []objstore.Key, current bool) (map[objstore.Key]objstore.Reference, bool, error) {
	if len(among) > objstore.WalkPage {
		r.t.Errorf("asked for the rows of %d objects at once, past the %d a statement takes", len(among), objstore.WalkPage)
	}
	named := map[objstore.Key]objstore.Reference{}
	for _, k := range among {
		if row, ok := r.named[k]; ok && (current || !r.unseen[k]) {
			named[k] = row
		}
	}
	return named, !r.broken, r.fails
}

func (r *rows) Expendable(_ context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error) {
	named := map[objstore.Key]struct{}{}
	for _, k := range r.spared {
		if slices.Contains(among, k) {
			named[k] = struct{}{}
		}
	}
	return named, r.unsaid
}

// Lacking asks in for each by its name, as the rows were when it was asked.
func (r *rows) Lacking(ctx context.Context, in objstore.Backend, found func(objstore.Reference, bool) error) (string, error) {
	r.asked++
	named := maps.Clone(r.named)
	for _, k := range slices.SortedFunc(maps.Keys(named), objstore.Key.Compare) {
		row := named[k]
		i, err := in.Stat(ctx, k.Name())
		if err == nil && fits(i, row.Object.Size, row.Object.Hash) {
			continue
		}
		if err = found(row, err != nil && !errors.Is(err, objstore.ErrNotFound)); err != nil {
			return "", err
		}
	}
	for _, k := range r.others {
		_, err := in.Stat(ctx, k.Name())
		if err == nil {
			continue
		}
		if err = found(objstore.Reference{Object: objstore.Object{Key: k}}, !errors.Is(err, objstore.ErrNotFound)); err != nil {
			return "", err
		}
	}
	return r.unread, r.fails
}

// company is a store that its files are in, one that they go to, and its rows.
type company struct {
	t      *testing.T
	at, to *store
	rows   *rows
	proves bool // whether a pass asks the rows
	spares bool // whether the store that they go to is spared what a reader goes on without
	next   int

	givenUp []objstore.Place // each store besides that they may be in and that was given up
	last    bool             // whether those are asked no more after a pass
}

func newCompany(t *testing.T) *company {
	return &company{t: t, at: newStore(), to: newStore(), rows: &rows{t: t,
		named: map[objstore.Key]objstore.Reference{}, unseen: map[objstore.Key]bool{}}}
}

// key is one more key, after each before it.
func (c *company) key() objstore.Key {
	c.next++
	return objstore.KeyAt(time.Date(2026, 1, 1, 0, 0, 0, c.next*int(time.Millisecond), time.UTC))
}

// hold has b hold data under name.
func (c *company) hold(b *store, name, data string) {
	c.t.Helper()
	if err := b.Backend.Put(c.t.Context(), name, strings.NewReader(data), objstore.PutMeta{}); err != nil {
		c.t.Fatal(err)
	}
}

// file has the store that the files are in hold one whose bytes are data, and a row name it, and answers what it is held under.
func (c *company) file(called, data string) string {
	k := c.key()
	c.hold(c.at, k.Name(), data)
	c.row(k, called, data)
	return k.Name()
}

func (c *company) row(k objstore.Key, called, data string) {
	c.rows.named[k] = objstore.Reference{NamedBy: called, Standing: objstore.Required,
		Object: objstore.Object{Key: k, Size: int64(len(data)), Hash: objstore.HashOf([]byte(data))}}
}

// stray has the store that the files are in hold an object that no row names.
func (c *company) stray(data string) string {
	name := c.key().Name()
	c.hold(c.at, name, data)
	return name
}

// pass runs one over windows of n names.
func (c *company) pass(n int, more ...objstore.Backend) (Report, error) {
	return c.over(c.t.Context(), n, c.to, append([]objstore.Backend{c.at}, more...)...)
}

func (c *company) over(ctx context.Context, n int, to objstore.Backend, from ...objstore.Backend) (Report, error) {
	c.t.Helper()
	p, err := newPass(Options{From: from, GivenUp: c.givenUp, Last: c.last, To: to, Rows: c.rows, Proves: c.proves, Spares: c.spares})
	if err != nil {
		c.t.Fatal(err)
	}
	p.window = n
	return p.run(ctx)
}

// done is [company.pass], of which nothing may be left to do.
func (c *company) done(n int, more ...objstore.Backend) Report {
	c.t.Helper()
	r, err := c.pass(n, more...)
	if err != nil || !r.Done() {
		c.t.Fatalf("the pass = %+v, %v; want everything where it goes", r, err)
	}
	return r
}

// contents is what b holds, by name.
func contents(t *testing.T, b *store) map[string]string {
	t.Helper()
	held := map[string]string{}
	if err := b.Backend.List(t.Context(), func(i objstore.Info) error {
		held[i.Name] = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name := range held {
		held[name] = read(t, b, name)
	}
	return held
}

func read(t *testing.T, b *store, name string) string {
	t.Helper()
	ctx, cancel := objstore.WithBudget(t.Context(), time.Minute)
	defer cancel()
	body, err := b.Backend.Get(ctx, name, 0, -1)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// A PASS COPIES EVERYTHING THAT IS LISTED UNDER THE ENGINE'S NAMES, whether a row names it or not and whether this build can
// read its name or not, and nothing else; and what is there already it leaves alone. Whatever order the stores keep, and
// however few names it holds at once.
func TestAPassCopiesWhateverIsListed(t *testing.T) {
	t.Parallel()
	for _, window := range []int{1, 2, 3, 100} {
		for _, ordered := range []string{"both", "neither", "from", "to"} {
			t.Run(fmt.Sprintf("%d names at once, in order: %s", window, ordered), func(t *testing.T) {
				t.Parallel()
				c := newCompany(t)
				want := map[string]string{}
				for i := range 7 {
					data := strings.Repeat("a file ", i) // the first is empty
					want[c.file(fmt.Sprintf("team/%d.md", i), data)] = data
					data = strings.Repeat("a stray ", i)
					want[c.stray(data)] = data
				}
				for _, name := range []string{"files/", "files/v2/part-1", "files/~"} {
					c.hold(c.at, name, name)
					want[name] = name
				}
				delete(want, "files/") // the folder itself, which some consoles make
				for _, name := range []string{"a", "file", "files", "files.txt", "files0", "filesystem/x", "z"} {
					c.hold(c.at, name, "somebody else's")
				}
				there := slices.Sorted(maps.Keys(want))[2:5]
				for _, name := range there {
					c.hold(c.to, name, want[name])
				}
				var from, to objstore.Backend = c.at, c.to
				if ordered == "neither" || ordered == "to" {
					from = listsWhole{from}
				}
				if ordered == "neither" || ordered == "from" {
					to = listsWhole{to}
				}

				r, err := c.over(t.Context(), window, to, from)
				if err != nil || !r.Done() || r.Held.Objects != len(there) || r.Copied.Objects != len(want)-len(there) ||
					r.Left != 0 || r.Gone != 0 {
					t.Fatalf("the pass = %+v, %v; want %d there already and %d copied", r, err, len(there), len(want)-len(there))
				}
				if got := contents(t, c.to); !maps.Equal(got, want) {
					t.Errorf("the store they go to holds %q, want %q", got, want)
				}
				size := 0
				for _, data := range want {
					size += len(data)
				}
				if int64(size) != r.Held.Bytes+r.Copied.Bytes {
					t.Errorf("the pass says %d and %d bytes, want %d together", r.Held.Bytes, r.Copied.Bytes, size)
				}

				c.to.taken()
				r, err = c.over(t.Context(), window, to, from)
				if again := c.to.taken(); err != nil || r.Held.Objects != len(want) || len(again) != 0 {
					t.Errorf("a second pass = %+v, %v, and stored %q again; want all there already", r, err, again)
				}
			})
		}
	}
}

// A STORE CAN BE SPARED WHAT A READER GOES ON WITHOUT, which stays where it is then, and holds nothing up. Anything else comes along, what no row
// names too, and so does all of it where the store has a place for it. Rows that can't be read end the pass, before it has copied any of that.
//
// Mutations: copy it into each store; leave it in each; leave what no row names too; count nothing; go on where the rows can't be read.
func TestAStoreIsSparedWhatAReaderGoesOnWithout(t *testing.T) {
	t.Parallel()
	for _, spares := range []bool{false, true} {
		c := newCompany(t)
		file, box, stray := c.file("ENG/a", "a file"), c.stray("a sealed box"), c.stray("an upload that nothing names yet")
		key, err := objstore.KeyOfName(box)
		if err != nil {
			t.Fatal(err)
		}
		c.rows.spared, c.spares, c.proves = []objstore.Key{key}, spares, true
		r := c.done(2)
		want, left := map[string]string{file: "a file", box: "a sealed box", stray: "an upload that nothing names yet"}, 0
		if spares {
			delete(want, box)
			left = 1
		}
		if got := contents(t, c.to); !maps.Equal(got, want) || r.Left != left || r.Copied.Objects != len(want) || !r.Proven {
			t.Errorf("spared it (%t) the store has %v, and the pass says %+v", spares, got, r)
		}
	}
	c := newCompany(t)
	c.file("ENG/a", "a file")
	c.spares, c.rows.unsaid = true, errors.New("the log is closed")
	if r, err := c.pass(2); !errors.Is(err, c.rows.unsaid) || r.Copied.Objects != 0 {
		t.Errorf("with rows that can't be read the pass says %+v, %v", r, err)
	}
}

// A PUT IS TOLD HOW LARGE ITS OBJECT IS, so that a store takes a buffer of that size for it rather than a whole part.
func TestAPutKnowsHowLargeItsObjectIs(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.file("", "twelve bytes")
	c.stray("five!")
	c.done(10)
	if got := slices.Sorted(slices.Values(c.to.sizes)); !slices.Equal(got, []int64{5, 12}) {
		t.Errorf("the puts were told sizes of %d bytes, want 5 and 12", got)
	}
}

// SEVERAL STORES ARE COPIED FROM AS ONE: each object once, from whichever has it.
func TestAPassTakesSeveralStoresAsOne(t *testing.T) {
	t.Parallel()
	c, other := newCompany(t), newStore()
	want := map[string]string{}
	for i := range 9 {
		name, data := c.file("", fmt.Sprint(i)), fmt.Sprint(i)
		want[name] = data
		if i%3 != 0 {
			c.hold(other, name, data)
		}
		if i%3 == 2 {
			if err := c.at.Delete(t.Context(), name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if r := c.done(2, other); r.Copied.Objects != len(want) || r.Gone != 0 {
		t.Errorf("the pass = %+v, want %d copied", r, len(want))
	}
	if got := c.to.taken(); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Errorf("it stored %q, want each of %q once", got, slices.Sorted(maps.Keys(want)))
	}
	if got := contents(t, c.to); !maps.Equal(got, want) {
		t.Errorf("the store they go to holds %q, want %q", got, want)
	}
}

// A STORE THAT KEEPS ITS NAMES IN ORDER IS LISTED ONCE FOR ALL WINDOWS, but for the name that says there is another.
func TestAnOrderedStoreIsListedOnce(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	for i := range 20 {
		c.file("", fmt.Sprint(i))
	}
	c.done(4)
	if c.at.ranges != 5 || c.at.listed != 24 || c.to.listed != 0 {
		t.Errorf("five windows of twenty names listed %d names in %d ranges, and %d where they go; want 24, 5 and none",
			c.at.listed, c.at.ranges, c.to.listed)
	}
}

// A STORE THAT BREAKS THE ORDER IT PROMISES HIDES NOTHING: its whole listing is read from then on.
func TestAListingOutOfOrderHidesNothing(t *testing.T) {
	t.Parallel()
	for name, reorder := range map[string]func([]objstore.Info){
		"the last first": slices.Reverse[[]objstore.Info],
		"one twice": func(all []objstore.Info) {
			if len(all) > 1 {
				all[0] = all[1]
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			for i := range 6 {
				c.file("", fmt.Sprint(i))
			}
			c.at.reorder = reorder
			if r := c.done(2); r.Copied.Objects != 6 || c.at.ranges != 1 {
				t.Errorf("the pass = %+v after %d ranges, want 6 copied after one", r, c.at.ranges)
			}
		})
	}
}

// AN OBJECT THAT ITS STORE HAS NO DATE FOR ENDS THE PASS, since a listing leaves it out and nothing else would tell of it:
// one past the names that a window takes too. Where the files go it is copied again.
func TestAnEntryWithoutADateIsNeverPassedOver(t *testing.T) {
	t.Parallel()
	for _, ordered := range []bool{true, false} {
		c := newCompany(t)
		var from, to objstore.Backend = c.at, c.to
		if !ordered {
			from, to = listsWhole{from}, listsWhole{to}
		}
		names := []string{c.file("", "0"), c.file("", "1"), c.file("", "2")}
		c.at.undated = map[string]bool{names[0]: true}
		if r, err := c.over(t.Context(), 1, to, from); !errors.Is(err, objstore.ErrUndated) {
			t.Errorf("in order %t: a pass over an object without a date = %+v, %v; want ErrUndated", ordered, r, err)
		}
		c.at.undated = nil
		c.done(1)
		c.to.undated = map[string]bool{names[1]: true}
		c.to.taken()
		if r, err := c.over(t.Context(), 1, to, from); err != nil || !r.Done() || !slices.Equal(c.to.taken(), names[1:2]) {
			t.Errorf("in order %t: the pass = %+v, %v; want the one without a date copied again", ordered, r, err)
		}
	}
}

// A FILE THAT NO STORE GIVES BACK WHOLE IS SAID, WITH ITS NAME, and holds the move up. What the company isn't owed doesn't:
// that is decided over rows as new as the logs, and never while some can't be read.
func TestWhatNoStoreGivesBackWhole(t *testing.T) {
	t.Parallel()
	damaged := func(c *company, name string) string { c.at.Corrupt(name, []byte("not that")); return name }
	for name, tc := range map[string]struct {
		arrange                func(c *company) string
		damaged, failed, left  int
		called, otherwise, why string
	}{
		"a file": {arrange: func(c *company) string { return damaged(c, c.file("team/plan.md", "the plan")) },
			damaged: 1, called: "team/plan.md"},
		"a file whose row this node hasn't read yet": {arrange: func(c *company) string {
			name := damaged(c, c.file("team/plan.md", "the plan"))
			for k := range c.rows.named {
				c.rows.unseen[k] = true
			}
			return name
		}, damaged: 1, called: "team/plan.md"},
		"no file":                    {arrange: func(c *company) string { return damaged(c, c.stray("a stray")) }, left: 1},
		"while a row can't be read":  {arrange: func(c *company) string { c.rows.broken = true; return damaged(c, c.stray("a stray")) }, failed: 1, why: "can't read every row"},
		"a name that no row can say": {arrange: func(c *company) string { c.hold(c.at, "files/v2/x", "newer"); return damaged(c, "files/v2/x") }, failed: 1, why: "can't read every row"},
		"a file that is cut short": {arrange: func(c *company) string {
			name := c.file("team/plan.md", "the plan")
			c.hold(c.at, name, "the") // whole by the store's word, and not by the row's
			return name
		}, damaged: 1, called: "team/plan.md"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			bad, good := tc.arrange(c), c.file("team/other.md", "whole")
			r, err := c.pass(10)
			if err != nil || r.Damaged.Count != tc.damaged || r.Failed.Count != tc.failed || r.Left != tc.left ||
				r.Copied.Objects != 1 || r.Done() != (tc.left == 1) {
				t.Fatalf("the pass = %+v, %v; want %d damaged, %d failed, %d left and 1 copied", r, err, tc.damaged, tc.failed, tc.left)
			}
			for _, o := range slices.Concat(r.Damaged.First, r.Failed.First) {
				if o.Name != bad || o.NamedBy != tc.called || !errors.Is(o.Why, objstore.ErrCorrupt) || !strings.Contains(o.Why.Error(), tc.why) {
					t.Errorf("it says %+v, want %s of %q", o, bad, tc.called)
				}
			}
			if got := slices.Collect(maps.Keys(contents(t, c.to))); !slices.Equal(got, []string{good}) {
				t.Errorf("the store they go to holds %q, want %q alone", got, good)
			}
		})
	}
}

// WHAT IS DAMAGED IS JUDGED AS THE PASS GOES, never kept until its end: a store may have lost the bytes of all it lists, or all that the rows
// name.
//
// Mutations: judge at the end alone, or only what a listing named.
func TestWhatIsDamagedIsJudgedOnTheWay(t *testing.T) {
	t.Parallel()
	const files = 4 * objstore.WalkPage
	for name, tc := range map[string]struct {
		damage     func(c *company)
		left, lost int
	}{
		"what a store lists": {left: files, damage: func(c *company) { c.at.Corrupt(c.stray("a stray"), []byte("not that")) }},
		"what the rows name": {lost: files, damage: func(c *company) { c.row(c.key(), "team/plan.md", "the plan") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			for range files {
				tc.damage(c)
			}
			p, err := newPass(Options{From: []objstore.Backend{c.at}, To: c.to, Rows: c.rows, Proves: true})
			if err != nil {
				t.Fatal(err)
			}
			p.window = objstore.WalkPage
			most := 0
			p.seen = func(Report) { most = max(most, len(p.damaged)) }
			// One question's worth, and what the other copiers had in hand as it was full.
			const atMost = objstore.WalkPage + Copies
			if r, err := p.run(t.Context()); err != nil || r.Left != tc.left || r.Lost.Count != tc.lost || most > atMost {
				t.Errorf("the pass left %d and lost %d, %v, and kept %d at once; want %d and %d, and at most %d",
					r.Left, r.Lost.Count, err, most, tc.left, tc.lost, atMost)
			}
		})
	}
}

// ANOTHER STORE MAY GIVE BACK WHAT ONE CAN'T: it is damaged only where no store has it whole, and never where one didn't
// answer.
func TestADamagedFileIsTakenFromAnotherStore(t *testing.T) {
	t.Parallel()
	c, other := newCompany(t), newStore()
	name := c.file("team/plan.md", "the plan")
	c.hold(other, name, "the plan")
	c.at.Corrupt(name, []byte("not that"))

	unreachable := errors.New("no route to the store")
	other.onGet = func(string) error { return unreachable }
	if r, err := c.pass(10, other); err != nil || r.Failed.Count != 1 || r.Damaged.Count != 0 ||
		!errors.Is(r.Failed.First[0].Why, unreachable) || r.Failed.First[0].NamedBy != "team/plan.md" {
		t.Fatalf("with one store damaged and the other away the pass = %+v, %v; want it tried again", r, err)
	}
	other.onGet = nil
	c.done(10, other)
	if got := read(t, c.to, name); got != "the plan" {
		t.Errorf("the store they go to holds %q", got)
	}
}

// WHAT IS DELETED WHILE A PASS IS UNDER WAY IS NO FAILURE of it.
func TestWhatIsDeletedMeanwhileIsGone(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	deleted := map[string]bool{c.file("team/plan.md", "the plan"): true, c.stray("a stray"): true}
	c.file("team/other.md", "whole")
	c.at.onGet = func(name string) error {
		if !deleted[name] {
			return nil
		}
		return c.at.Delete(context.Background(), name)
	}
	if r := c.done(10); r.Gone != 2 || r.Copied.Objects != 1 {
		t.Errorf("the pass = %+v, want 2 gone and 1 copied", r)
	}
}

// ONE OBJECT'S FAILURE IS ITS OWN: the others are copied, it is said why, and the next pass copies it.
func TestOneFailureDoesntEndAPass(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store is busy")
	for name, spoil := range map[string]func(c *company, name string){
		"it can't be read": func(c *company, name string) {
			c.at.onGet = func(n string) error {
				if n == name {
					return refused
				}
				return nil
			}
		},
		"it can't be stored": func(c *company, name string) {
			c.to.onPut = func(_ context.Context, n string) error {
				if n == name {
					return refused
				}
				return nil
			}
		},
		// A STORE'S WORD THAT IT HAS NO SUCH THING is about the read where the object comes from alone.
		"it is refused as if it weren't there": func(c *company, name string) {
			c.to.onPut = func(_ context.Context, n string) error {
				if n == name {
					return errors.Join(refused, objstore.ErrNotFound)
				}
				return nil
			}
		},
		"it is refused as if it were damaged": func(c *company, name string) {
			c.to.onPut = func(_ context.Context, n string) error {
				if n == name {
					return errors.Join(refused, objstore.ErrCorrupt)
				}
				return nil
			}
		},
		"it can't be asked for": func(c *company, name string) {
			c.to.onStat = func(n string, i objstore.Info) (objstore.Info, error) {
				if n == name {
					return i, refused
				}
				return i, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			var names []string
			for i := range 9 {
				names = append(names, c.file(fmt.Sprintf("team/%d.md", i), fmt.Sprint(i)))
			}
			spoil(c, names[4])
			r, err := c.pass(2)
			if err != nil || r.Copied.Objects != 8 || r.Failed.Count != 1 || r.Done() || r.Gone+r.Left+r.Damaged.Count != 0 {
				t.Fatalf("the pass = %+v, %v; want 8 copied and 1 failed", r, err)
			}
			if o := r.Failed.First[0]; o.Name != names[4] || o.NamedBy != "team/4.md" || !errors.Is(o.Why, refused) {
				t.Errorf("it says %+v, want %s of team/4.md and why", o, names[4])
			}
			c.at.onGet, c.to.onPut, c.to.onStat = nil, nil, nil
			c.done(2)
			if got := read(t, c.to, names[4]); got != "4" {
				t.Errorf("a second pass left %q", got)
			}
		})
	}
}

// A COPY IS WHAT THE STORE HOLDS, never what it took.
func TestWhatAStoreTookAndDoesntHoldIsNoCopy(t *testing.T) {
	t.Parallel()
	for name, onStat := range map[string]func(string, objstore.Info) (objstore.Info, error){
		"nothing": func(string, objstore.Info) (objstore.Info, error) { return objstore.Info{}, objstore.ErrNotFound },
		"less":    func(_ string, i objstore.Info) (objstore.Info, error) { i.Size--; return i, nil },
		"others": func(_ string, i objstore.Info) (objstore.Info, error) {
			i.Digest = objstore.Hash(strings.Repeat("0", len(i.Digest)))
			return i, nil
		},
	} {
		c := newCompany(t)
		c.file("team/plan.md", "the plan")
		c.stray("a stray")
		c.to.onStat = onStat
		if r, err := c.pass(10); err != nil || r.Failed.Count != 2 || r.Copied.Objects != 0 {
			t.Errorf("a store that holds %s of what it took: the pass = %+v, %v; want both failed", name, r, err)
		}
	}
}

// A STORE THAT FAILS ONE OBJECT AFTER THE OTHER ENDS THE PASS, and one that has no room does so at once.
func TestAFailingStoreEndsThePass(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store is away")
	for name, tc := range map[string]struct {
		why      error
		from, to func(*company, error)
		most     int
	}{
		"where they are": {why: refused, most: failedInARow + Copies,
			from: func(c *company, err error) { c.at.onGet = func(string) error { return err } }},
		"where they go": {why: refused, most: failedInARow + Copies,
			to: func(c *company, err error) { c.to.onPut = func(context.Context, string) error { return err } }},
		"without room": {why: objstore.ErrFull, most: Copies,
			to: func(c *company, err error) { c.to.onPut = func(context.Context, string) error { return err } }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			for i := range 3 * failedInARow {
				c.file("", fmt.Sprint(i))
			}
			for _, breaks := range []func(*company, error){tc.from, tc.to} {
				if breaks != nil {
					breaks(c, tc.why)
				}
			}
			r, err := c.pass(7)
			if !errors.Is(err, tc.why) || r.Failed.Count == 0 || r.Failed.Count > tc.most || r.Copied.Objects != 0 {
				t.Errorf("the pass = %d failed and %d copied, %v; want it ended by at most %d", r.Failed.Count, r.Copied.Objects, err, tc.most)
			}
		})
	}
}

// AN ANSWER BETWEEN THEM SAYS THAT A STORE WORKS, so that failures all over a large one never end a pass, however many. The
// report counts them all, and names the first hundred.
func TestFailuresApartDontEndAPass(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	bad := map[string]bool{}
	for i := range 8 * failedInARow {
		if name := c.file("", fmt.Sprint(i)); i%2 == 0 {
			bad[name] = true
		}
	}
	c.to.onPut = func(_ context.Context, name string) error {
		if bad[name] {
			return errors.New("the store is busy")
		}
		return nil
	}
	r, err := c.pass(1000)
	if err != nil || r.Failed.Count != len(bad) || r.Copied.Objects != 8*failedInARow-len(bad) || len(r.Failed.First) != Shown {
		t.Errorf("the pass = %d failed (%d named) and %d copied, %v; want %d and the rest", r.Failed.Count, len(r.Failed.First),
			r.Copied.Objects, err, len(bad))
	}
}

// WHERE THE STORES HOLD DIFFERENT BYTES UNDER ONE NAME THE ROW SAYS WHICH ARE RIGHT, whichever that is. What no row names
// stays as it is where it goes, and what nobody can tell isn't decided.
func TestARowSaysWhichOfTwoIsRight(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		name            string // what it is held under, a key's of its own where it says nothing
		row, there      string
		unseen, broken  bool
		want            string
		held, copied    int
		failed, damaged int
	}{
		"what is there":                  {row: "new", there: "new", want: "new", held: 1},
		"what comes":                     {row: "the one", there: "new", want: "the one", copied: 1},
		"what comes, of the same length": {row: "the one", there: "another", want: "the one", copied: 1},
		"what comes, by a later row":     {row: "the one", there: "new", unseen: true, want: "the one", copied: 1},
		"neither":                        {row: "neither", there: "new", want: "new", damaged: 1},
		"no row":                         {there: "new", want: "new", held: 1},
		"nobody can tell":                {there: "new", broken: true, want: "new", failed: 1},
		"a name that no row can say":     {name: "files/v2/x", there: "new", want: "new", failed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			k := c.key()
			under := cmp.Or(tc.name, k.Name())
			c.hold(c.at, under, "the one")
			c.hold(c.to, under, tc.there)
			if tc.row != "" {
				c.row(k, "team/plan.md", tc.row)
			}
			c.rows.unseen[k], c.rows.broken = tc.unseen, tc.broken
			r, err := c.pass(10)
			if err != nil || r.Held.Objects != tc.held || r.Copied.Objects != tc.copied || r.Failed.Count != tc.failed || r.Damaged.Count != tc.damaged {
				t.Errorf("the pass = %+v, %v; want %d held, %d copied, %d failed, %d damaged", r, err, tc.held, tc.copied, tc.failed, tc.damaged)
			}
			if got := read(t, c.to, under); got != tc.want {
				t.Errorf("the store they go to holds %q, want %q", got, tc.want)
			}
		})
	}
}

// ROWS THAT CAN'T BE READ END THE PASS, whatever they were asked for.
func TestRowsThatCantBeReadEndThePass(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.file("team/plan.md", "the plan")
	c.rows.fails = errors.New("the database is closed")
	if r, err := c.pass(10); !errors.Is(err, c.rows.fails) || r.Copied.Objects != 0 {
		t.Errorf("the pass = %+v, %v; want the rows' failure", r, err)
	}
}

// WHAT A LISTING LEAVES OUT IS COPIED BY ITS NAME, where a row names it, by the pass that is told to ask for that. One that goes ahead of it
// asks no rows.
//
// Mutations: ask nothing; ask in each pass; ask before the rest is copied, or count again what it copied.
func TestWhatAListingLeavesOutIsCopiedByItsName(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	listed, hidden := c.file("team/plan.md", "the plan"), c.file("team/other.md", "in no listing")
	c.at.hidden = map[string]bool{hidden: true}
	if r := c.done(10); r.Copied.Objects != 1 || r.Proven || c.rows.asked != 0 {
		t.Errorf("one that goes ahead = %+v, and the rows were asked %d times what the store lacks", r, c.rows.asked)
	}
	c.proves = true
	stray := c.stray("a stray")
	if r := c.done(10); r.Held.Objects != 1 || r.Copied.Objects != 2 || !r.Proven || r.Unread != "" || r.Lost.Count != 0 || c.rows.asked != 1 {
		t.Errorf("one that asks = %+v, and the rows were asked %d times; want both of them copied", r, c.rows.asked)
	}
	want := map[string]string{listed: "the plan", hidden: "in no listing", stray: "a stray"}
	if got := contents(t, c.to); !maps.Equal(got, want) {
		t.Errorf("the store they go to holds %q, want %q", got, want)
	}
}

// WHAT SOMETHING ELSE THAN A ROW NAMES IS COPIED TOO, as its store says that it is, and what no store has of that holds nothing up: the company
// is owed a file by its row.
//
// Mutations: leave it out; hold it to a hash that nobody said; wait for what no store has, or call it lost.
func TestWhatIsNamedByNoRowIsCopiedByItsName(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.proves = true
	waits, gone := c.key(), c.key()
	c.hold(c.at, waits.Name(), "a memory that waits")
	c.at.hidden = map[string]bool{waits.Name(): true}
	c.rows.others = []objstore.Key{waits, gone}
	if r := c.done(10); r.Copied.Objects != 1 || !r.Proven || r.Left != 1 || r.Lost.Count != 0 {
		t.Errorf("the pass = %+v, want the one copied and nothing lost", r)
	}
	if got, want := contents(t, c.to), map[string]string{waits.Name(): "a memory that waits"}; !maps.Equal(got, want) {
		t.Errorf("the store they go to holds %q, want %q", got, want)
	}
}

// WHAT A ROW NAMES AND NO STORE GIVES BACK IS SAID FOR WHAT IT IS. A store that has it damaged, or doesn't answer, may still be what it comes
// back from, so that holds the move up. What none of them has was lost before, and there is nothing to wait for. And of a file that was deleted
// meanwhile there is nothing to say.
//
// Mutations: wait for what no store has; count it as deleted; say of a deleted one that it was lost.
func TestWhatARowNamesAndNoStoreGivesBack(t *testing.T) {
	t.Parallel()
	away := errors.New("the store is away")
	for name, tc := range map[string]struct {
		arrange                     func(c *company, name string)
		damaged, lost, failed, left int
		why                         error
	}{
		"it is damaged": {arrange: func(c *company, name string) { c.at.Corrupt(name, []byte("not that")) }, damaged: 1, why: objstore.ErrCorrupt},
		"the store doesn't answer": {arrange: func(c *company, _ string) { c.at.onGet = func(string) error { return away } },
			failed: 1, why: away},
		"no store has it": {arrange: func(c *company, name string) { _ = c.at.Delete(c.t.Context(), name) }, lost: 1, why: objstore.ErrNotFound},
		"it is deleted meanwhile": {arrange: func(c *company, _ string) {
			c.at.onGet = func(name string) error {
				clear(c.rows.named)
				return c.at.Delete(context.Background(), name)
			}
		}, left: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			c.proves = true
			hidden := c.file("team/plan.md", "the plan")
			c.at.hidden = map[string]bool{hidden: true}
			tc.arrange(c, hidden)
			r, err := c.pass(10)
			if err != nil || r.Damaged.Count != tc.damaged || r.Lost.Count != tc.lost || r.Failed.Count != tc.failed || r.Left != tc.left ||
				r.Gone != 0 || !r.Proven || r.Done() != (tc.damaged+tc.failed == 0) {
				t.Fatalf("the pass = %+v, %v; want %d damaged, %d lost, %d failed and %d left", r, err, tc.damaged, tc.lost, tc.failed, tc.left)
			}
			for _, o := range slices.Concat(r.Damaged.First, r.Lost.First, r.Failed.First) {
				if o.Name != hidden || o.NamedBy != "team/plan.md" || !errors.Is(o.Why, tc.why) {
					t.Errorf("it says %+v, want %v of the plan", o, tc.why)
				}
			}
		})
	}
}

// A FILE IS LOST ONLY WHERE THE STORE THAT THEY GO TO SAYS THAT IT HASN'T GOT IT: no other ever had one that was put there since they go there,
// and of many questions a store may leave one without an answer. Nor is one copied again that it has. Where it never answers for it, the next
// pass tries once more.
//
// Mutations: take its silence for "not there"; ask the others first; go by whatever it holds under the name.
func TestWhatAStoreDidntAnswerForIsntLost(t *testing.T) {
	t.Parallel()
	silent := errors.New("no answer")
	for name, tc := range map[string]struct {
		arrange              func(c *company, k objstore.Key)
		silences             int // how many questions in a row the store leaves without an answer
		held, copied, failed int
	}{
		"a file, once":              {silences: 1, arrange: func(c *company, k objstore.Key) { c.row(k, "team/new.md", "a new file") }},
		"what a record names, once": {silences: 1, arrange: func(c *company, k objstore.Key) { c.rows.others = []objstore.Key{k} }},
		"a file that another store has too, once": {silences: 1, held: 1, arrange: func(c *company, k objstore.Key) {
			c.row(k, "team/new.md", "a new file")
			c.hold(c.at, k.Name(), "a new file")
		}},
		"a file, for good": {silences: 100, failed: 1, arrange: func(c *company, k objstore.Key) { c.row(k, "team/new.md", "a new file") }},
		"a file that it has the bytes of another for": {copied: 1, arrange: func(c *company, k objstore.Key) {
			c.row(k, "team/new.md", "the plan")
			c.hold(c.at, k.Name(), "the plan")
			c.at.hidden = map[string]bool{k.Name(): true}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCompany(t)
			c.proves = true
			k, asked := c.key(), 0
			c.hold(c.to, k.Name(), "a new file")
			tc.arrange(c, k)
			c.to.onStat = func(_ string, i objstore.Info) (objstore.Info, error) {
				if asked++; asked <= tc.silences {
					return objstore.Info{}, silent
				}
				return i, nil
			}
			r, err := c.pass(10)
			if err != nil || r.Lost.Count != 0 || r.Damaged.Count != 0 || r.Left != 0 || r.Held.Objects != tc.held || r.Copied.Objects != tc.copied ||
				r.Failed.Count != tc.failed || !r.Proven {
				t.Fatalf("the pass = %+v, %v; want %d there, %d copied and %d to be tried again", r, err, tc.held, tc.copied, tc.failed)
			}
			for _, o := range r.Failed.First {
				if o.Name != k.Name() || o.NamedBy != "team/new.md" || !errors.Is(o.Why, silent) {
					t.Errorf("it says %+v", o)
				}
			}
		})
	}
}

// A STORE THAT WAS GIVEN UP IS ASKED ALL THE SAME, and for what a row names once more: what it gives back is copied, and what it leaves open keeps nothing
// else from being, counts as nothing, and is said. Only the last pass that asks it takes that for what isn't there.
//
// Mutations: go on without it; ask it once; let what it leaves open fail, or be lost, before the last pass; say nothing of it, or of another store; call what is
// damaged there damaged.
func TestAStoreThatWasGivenUpIsAskedAllTheSame(t *testing.T) {
	t.Parallel()
	away := errors.New("no answer")
	stumbles := func(name string, times int) func(string) error {
		asked := 0
		return func(n string) error {
			if n != name {
				return nil
			}
			if asked++; asked > times {
				return nil
			}
			return away
		}
	}
	for name, tc := range map[string]struct {
		arrange            func(c *company, old *store, plan, stray string)
		copied, lost, gone int
		open               error
	}{
		"it works": {copied: 2},
		"it can't be listed": {arrange: func(_ *company, old *store, _, _ string) { old.onList = func() error { return away } },
			copied: 1, open: away},
		"it doesn't say when it took one": {arrange: func(_ *company, old *store, plan, _ string) { old.undated = map[string]bool{plan: true} },
			copied: 2, open: objstore.ErrUndated},
		"it can't be opened": {arrange: func(c *company, _ *store, _, _ string) { c.givenUp[0] = objstore.Place{Name: "old", Shut: away} },
			lost: 1, open: away},
		"it stumbles over a file": {arrange: func(_ *company, old *store, plan, _ string) { old.onGet = stumbles(plan, 1) }, copied: 2},
		"it never gives a file back": {arrange: func(_ *company, old *store, plan, _ string) { old.onGet = stumbles(plan, 100) },
			copied: 1, lost: 1, open: away},
		"nor what no row names": {arrange: func(_ *company, old *store, _, stray string) { old.onGet = stumbles(stray, 100) },
			copied: 1, gone: 1, open: away},
		"a file is damaged in it": {arrange: func(_ *company, old *store, plan, _ string) { old.Corrupt(plan, []byte("not that")) },
			copied: 1, lost: 1, open: objstore.ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, other := newCompany(t), newStore()
			c.proves = true
			plan, stray := c.file("team/plan.md", "the plan"), c.stray("a stray")
			c.givenUp = []objstore.Place{{Name: "old", Backend: c.at}}
			if tc.arrange != nil {
				tc.arrange(c, c.at, plan, stray)
			}
			r, err := c.over(t.Context(), 10, c.to, other)
			if err != nil || !r.Done() || !r.Proven || r.Copied.Objects != tc.copied || r.Lost.Count+r.Gone+r.Left != 0 || !errors.Is(r.Open, tc.open) {
				t.Fatalf("the pass = %+v, %v; want %d copied, and %v said of the rest", r, err, tc.copied, tc.open)
			}
			if silent := (*SilentError)(nil); tc.open != nil && (!errors.As(r.Open, &silent) || silent.From != 1) {
				t.Errorf("it says %+v, want it said of the second store", r.Open)
			}
			c.last = true
			r, err = c.over(t.Context(), 10, c.to, other)
			if err != nil || !r.Done() || !r.Proven || r.Copied.Objects != 0 || r.Lost.Count != tc.lost || r.Gone != tc.gone || r.Open != nil {
				t.Errorf("the last pass = %+v, %v; want %d lost and %d gone", r, err, tc.lost, tc.gone)
			}
			for _, o := range r.Lost.First {
				if o.Name != plan || o.NamedBy != "team/plan.md" || !errors.Is(o.Why, objstore.ErrNotFound) {
					t.Errorf("it says %+v, want the plan, which no store has", o)
				}
			}
		})
	}
}

// ANOTHER STORE IS ASKED BEFORE ONE THAT WAS GIVEN UP, and what is damaged there isn't called so while the other may still have it whole.
//
// Mutations: ask that one first; judge what is damaged before its last pass; never judge it.
func TestAStoreThatWasGivenUpIsAskedLast(t *testing.T) {
	t.Parallel()
	c, old := newCompany(t), newStore()
	c.proves = true
	c.givenUp = []objstore.Place{{Name: "old", Backend: old}}
	whole, torn := c.file("team/whole.md", "whole"), c.file("team/torn.md", "torn")
	c.at.Corrupt(torn, []byte("not that"))
	c.hold(old, whole, "whole")
	c.hold(old, torn, "torn")
	var mu sync.Mutex
	asked := map[string]int{}
	away := errors.New("no answer")
	old.onGet = func(name string) error {
		mu.Lock()
		defer mu.Unlock()
		asked[name]++
		return away
	}
	if r, err := c.pass(10); err != nil || !r.Done() || r.Copied.Objects != 1 || !errors.Is(r.Open, away) || asked[whole] != 0 || asked[torn] != 2 {
		t.Errorf("the pass = %+v, %v, which asked %v; want the torn file left open, and asked for twice", r, err, asked)
	}
	c.last = true
	if r, err := c.pass(10); err != nil || r.Damaged.Count != 1 || r.Lost.Count != 0 || r.Open != nil || r.Damaged.First[0].Name != torn {
		t.Errorf("the last pass = %+v, %v; want the torn file damaged", r, err)
	}
	old.onGet = nil
	if r := c.done(10); r.Copied.Objects != 1 || read(t, c.to, torn) != "torn" {
		t.Errorf("once it answers the pass = %+v, want the torn file from there", r)
	}
}

// HOWEVER MANY A STORE THAT WAS GIVEN UP LEAVES OPEN, THE PASS GOES ON, and what is behind them is copied, as long as the store says what time it is or
// anything of an object. One that no longer does is left alone until the next pass, or each question might take a minute.
//
// Mutations: end the pass; ask no more after so many in a row, whatever it says of the time; never ask for the time; take what it hasn't got for no answer;
// ask it for good.
func TestAStoreThatWasGivenUpLeavesManyOpen(t *testing.T) {
	t.Parallel()
	away := errors.New("no answer")
	const many = 3 * failedInARow
	for name, tc := range map[string]struct {
		why, clock error // what it answers for each but the last object, and for the time
		copied     int
	}{
		"it says what time it is":    {why: away, copied: 1},
		"it has no clock":            {why: away, clock: objstore.ErrNoClock, copied: 1},
		"it is away":                 {why: away, clock: away},
		"it says that they're gone":  {why: objstore.ErrNotFound, clock: away, copied: 1},
		"it says that they're wrong": {why: objstore.ErrCorrupt, clock: away, copied: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newCompany(t)
				for i := range many {
					c.stray(fmt.Sprint(i))
				}
				good := c.stray("behind them")
				var asked atomic.Int32
				c.at.onGet = func(name string) error {
					asked.Add(1)
					time.Sleep(time.Second) // While somebody asks for the time, nobody goes on to the object after next.
					if name == good {
						return nil
					}
					return tc.why
				}
				c.at.onClock = func() error { return tc.clock }
				c.givenUp = []objstore.Place{{Name: "old", Backend: c.at}}
				r, err := c.over(t.Context(), 1000, c.to)
				if err != nil || !r.Done() || r.Copied.Objects != tc.copied || (r.Open == nil) != errors.Is(tc.why, objstore.ErrNotFound) {
					t.Fatalf("the pass = %+v, %v; want %d copied and none failed", r, err, tc.copied)
				}
				if n := asked.Load(); tc.copied == 1 && n != many+1 || tc.copied == 0 && n > failedInARow+Copies {
					t.Errorf("it was asked for %d of %d objects", n, many+1)
				}
				c.at.onGet, c.at.onClock = nil, nil
				if r, err = c.over(t.Context(), 1000, c.to); err != nil || r.Copied.Objects != many+1-tc.copied || r.Open != nil {
					t.Errorf("the pass after it = %+v, %v; want all that is left copied", r, err)
				}
			})
		})
	}
}

// THE ROWS ARE ASKED ONCE NOTHING ELSE IS LEFT TO COPY: what a store didn't give back before would be found again, and counted twice.
func TestTheRowsAreAskedLast(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.proves = true
	c.at.Corrupt(c.file("team/plan.md", "the plan"), []byte("not that"))
	if r, err := c.pass(10); err != nil || r.Damaged.Count != 1 || r.Proven || c.rows.asked != 0 {
		t.Errorf("with a damaged file the pass = %+v, %v, and the rows were asked %d times", r, err, c.rows.asked)
	}
}

// A PASS PROVES NOTHING BY ROWS THAT IT CAN'T READ, and says which those are, or why it couldn't ask.
//
// Mutations: say that it did; leave out what can't be read; go on without them.
func TestAPassProvesNothingByRowsItCantRead(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.file("team/plan.md", "the plan")
	c.done(10)
	c.proves, c.rows.unread = true, "a newer build's rows"
	if r := c.done(10); r.Proven || r.Unread != c.rows.unread {
		t.Errorf("the pass = %+v, want it to say what it can't read", r)
	}
	c.rows.fails = errors.New("the database is closed")
	if r, err := c.pass(10); !errors.Is(err, c.rows.fails) || r.Proven {
		t.Errorf("the pass = %+v, %v; want the rows' failure", r, err)
	}
}

// WHAT ENDS A PASS ENDS ITS QUESTIONS TOO, and is what it answers.
func TestAPassThatEndsAsksNoFurther(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	c.proves = true
	c.at.hidden = map[string]bool{}
	for i := range 3 * failedInARow {
		c.at.hidden[c.file("", fmt.Sprint(i))] = true
	}
	c.to.onPut = func(context.Context, string) error { return objstore.ErrFull }
	if r, err := c.pass(10); !errors.Is(err, objstore.ErrFull) || r.Proven || r.Failed.Count > Copies {
		t.Errorf("into a full store the pass = %+v, %v", r, err)
	}
}

// AS MANY ARE COPIED AT ONCE AS IS SAID, and never more.
func TestSoManyAreCopiedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newCompany(t)
		for i := range 5 * Copies {
			c.file("", fmt.Sprint(i))
		}
		var mu sync.Mutex
		now, most := 0, 0
		c.to.onPut = func(context.Context, string) error {
			mu.Lock()
			now++
			most = max(most, now)
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			now--
			mu.Unlock()
			return nil
		}
		began := time.Now()
		c.done(1000)
		if took := time.Since(began); most != Copies || took != 5*time.Second {
			t.Errorf("%d were copied at once, all in %s; want %d, in 5s", most, took, Copies)
		}
	})
}

// NEIGHBOURS ARE COPIED TOGETHER, in the order of their names, while the block of the broker's log that they lie in is still in its memory.
//
// Mutation: hand them out as the window has them, those that it lacks or those that it holds otherwise.
func TestNeighboursAreCopiedTogether(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			c := newCompany(t)
			var names, read []string
			for i := range 10 * Copies {
				name := c.file("", fmt.Sprintf("file %d", i))
				names = append(names, name)
				if held {
					c.hold(c.to, name, "something else")
				}
			}
			var mu sync.Mutex
			c.at.onGet = func(name string) error {
				mu.Lock()
				read = append(read, name)
				mu.Unlock()
				time.Sleep(time.Second)
				return nil
			}
			c.done(1000)
			for atOnce := range slices.Chunk(read, Copies) {
				slices.Sort(atOnce)
			}
			if !slices.Equal(read, names) {
				t.Errorf("held otherwise %v: read in the order %v, want %v", held, read, names)
			}
		})
	}
}

// A PASS ENDS WITH ITS CONTEXT, which is no store's failure.
func TestAPassEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newCompany(t)
		for i := range 5 * Copies {
			c.file("", fmt.Sprint(i))
		}
		stopped := errors.New("somebody else moves the files now")
		ctx, stop := context.WithCancelCause(t.Context())
		c.to.onPut = func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		}
		p, err := newPass(Options{From: []objstore.Backend{c.at}, To: c.to, Rows: c.rows})
		if err != nil {
			t.Fatal(err)
		}
		over := make(chan struct{})
		var r Report
		go func() {
			defer close(over)
			r, err = p.run(ctx)
		}()
		synctest.Wait()
		stop(stopped)
		<-over
		if !errors.Is(err, stopped) || r.Failed.Count != 0 || r.Copied.Objects != 0 {
			t.Errorf("the pass = %+v, %v; want what ended it, and nothing failed", r, err)
		}
	})
}

// WHOEVER WATCHES A PASS SEES IT GROW, and last what it answers.
func TestAPassIsSeenAsItGoes(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	for i := range 9 {
		c.file("", fmt.Sprint(i))
	}
	c.at.Corrupt(c.stray("a stray"), []byte("not that"))
	var seen []Report
	r, err := Run(t.Context(), Options{From: []objstore.Backend{c.at}, To: c.to, Rows: c.rows,
		Seen: func(r Report) { seen = append(seen, r) }})
	if err != nil || !r.Done() {
		t.Fatalf("the pass = %+v, %v", r, err)
	}
	copied := 0
	for _, s := range seen {
		if s.Copied.Objects < copied || s.Copied.Objects > copied+1 {
			t.Errorf("after %d copied it was said to be %d", copied, s.Copied.Objects)
		}
		copied = s.Copied.Objects
	}
	if last := seen[len(seen)-1]; copied != 9 || last.Left != 1 || last.Copied != r.Copied {
		t.Errorf("the last seen was %+v, want what the pass answered, %+v", last, r)
	}
}

// A PASS WITHOUT WHAT IT NEEDS SAYS SO.
func TestAPassNeedsItsStoresAndTheRows(t *testing.T) {
	t.Parallel()
	c := newCompany(t)
	for _, o := range []Options{
		{To: c.to, Rows: c.rows},
		{From: []objstore.Backend{c.at}, Rows: c.rows},
		{From: []objstore.Backend{c.at}, To: c.to},
		{From: []objstore.Backend{nil}, To: c.to, Rows: c.rows},
		{GivenUp: []objstore.Place{{Name: "old"}}, To: c.to, Rows: c.rows},
	} {
		if r, err := Run(t.Context(), o); err == nil {
			t.Errorf("a pass over %+v = %+v, want an error", o, r)
		}
	}
}
