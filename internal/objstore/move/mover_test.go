package move_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// toB has the files go into b.
var toB = new(entry("b"))

// gate is a store that takes an object once it is open, and says how many wait for that.
type gate struct {
	*memobj.Backend
	open  chan struct{}
	waits atomic.Int32
}

func (g *gate) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	g.waits.Add(1)
	defer g.waits.Add(-1)
	select {
	case <-g.open:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.Backend.Put(ctx, name, r, m)
}

// nobodys is rows that name nothing but what a reader goes on without, which is everything, and how often they were asked what a store lacks.
type nobodys struct{ asked atomic.Int32 }

func (*nobodys) Named(context.Context, []objstore.Key, bool) (map[objstore.Key]objstore.Reference, bool, error) {
	return nil, true, nil
}

func (*nobodys) Expendable(_ context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error) {
	all := map[objstore.Key]struct{}{}
	for _, k := range among {
		all[k] = struct{}{}
	}
	return all, nil
}

func (n *nobodys) Lacking(context.Context, objstore.Backend, func(objstore.Reference) error) (string, error) {
	n.asked.Add(1)
	return "", nil
}

// moving is a company whose files are on their way from a to b, closed or not, with somebody who moves them.
type moving struct {
	t       *testing.T
	fleet   *coordmemory.Fleet
	from    *memobj.Backend
	to      *gate
	rows    nobodys
	kept    objstore.Kept
	nodes   error  // why nobody can say which nodes run
	told    string // the record that they were last asked for
	changed int
	says    whereabouts.State
}

func newMoving(t *testing.T, said string, files int) (*moving, *move.Mover) {
	t.Helper()
	m := &moving{t: t, fleet: coordmemory.NewFleet(), from: memobj.New(), to: &gate{Backend: memobj.New(), open: make(chan struct{})}}
	from, err := objstore.NewStore(m.from)
	if err != nil {
		t.Fatal(err)
	}
	for range files {
		if _, err = from.Put(t.Context(), strings.NewReader("x"), 1, objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	m.writes(said)
	mover, err := move.NewMover(m.config())
	if err != nil {
		t.Fatal(err)
	}
	return m, mover
}

func (m *moving) config() move.Config {
	return move.Config{Records: m.fleet, Rows: &m.rows, Name: nameOf, Now: time.Now, Kept: func() objstore.Kept { return m.kept },
		Changed: func() { m.changed++ }, Nodes: func(_ context.Context, record coord.ObjectBackends) ([]move.Node, error) {
			m.told = saidOf(record)
			return []move.Node{{Name: "node-a", Says: &m.says}}, m.nodes
		}}
}

// writes has somebody write the record, which this node then goes by.
func (m *moving) writes(said string) {
	m.t.Helper()
	was, _, err := m.fleet.ObjectBackends(m.t.Context())
	if err != nil {
		m.t.Fatal(err)
	}
	record := recordOf(said)
	record.Version = was.Version
	is, ok, err := m.fleet.SetObjectBackends(m.t.Context(), record)
	if err != nil || !ok {
		m.t.Fatalf("SetObjectBackends = %v, %v", ok, err)
	}
	m.hears(is.Version)
}

// hears has this node go by the record at version.
func (m *moving) hears(version uint64) {
	m.kept = objstore.Kept{In: objstore.Place{Name: "b", Backend: m.to}, Also: []objstore.Place{{Name: "a", Backend: m.from}}, Version: version}
	m.says.Version = version
}

// is what the record says.
func (m *moving) is() string {
	m.t.Helper()
	record, _, err := m.fleet.ObjectBackends(m.t.Context())
	if err != nil {
		m.t.Fatal(err)
	}
	return saidOf(record)
}

// A PASS GOES ON BETWEEN TWO LOOKS, one at a time, and a look says how far it is. Once it is over, whoever moves the files hears of it, and the
// next look goes by what it came to.
//
// Mutations: have a look wait for it; begin another at each look; say nothing of what it has found by then; tell nobody that it is over.
func TestAPassGoesOnBetweenTwoLooks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, mover := newMoving(t, "b, a (closed)", 2)
		third := objstore.KeyAt(time.Now()).Name()
		for _, b := range []objstore.Backend{m.from, m.to.Backend} {
			if err := b.Put(t.Context(), third, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
				t.Fatal(err)
			}
		}
		for look := 1; look <= 2; look++ {
			at, err := mover.Look(t.Context(), toB)
			if says := at.Report != nil && at.Report.Held.Objects == 1; err != nil || !at.Pass || says != (look == 2) || !at.Ended.IsZero() {
				t.Fatalf("look %d answers %+v, %v, want a pass that the second one says has found the third file held", look, at, err)
			}
			synctest.Wait()
			if n := m.to.waits.Load(); n != 2 {
				t.Fatalf("%d copies are under way, want the two files'", n)
			}
		}
		close(m.to.open)
		synctest.Wait()
		if m.changed != 1 || m.is() != "b, a (closed)" {
			t.Errorf("with the pass over somebody was told %d times, and the record says %s", m.changed, m.is())
		}
		at, err := mover.Look(t.Context(), toB)
		if err != nil || at.Write == nil || at.Report == nil || at.Report.Copied.Objects != 2 || !at.Ended.Equal(time.Now()) || m.is() != "b" {
			t.Errorf("the look after it answers %+v, %v, and the record says %s", at, err, m.is())
		}
	})
}

// A PASS ENDS WITH THE RECORD THAT IT BEGAN AT, whoever wrote the next one, and where nobody looks any more: what it would come to says nothing
// of a store that was closed since. The next one begins once this node goes by that record itself, through whose stores it copies.
//
// Mutations: let it go on; take it for the last one; copy between the stores of the record before; return before it has ended.
func TestAPassEndsWithTheRecordItBeganAt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, mover := newMoving(t, "b, a", 1)
		m.says.Puts = 1
		look := func() move.Progress {
			t.Helper()
			at, err := mover.Look(t.Context(), toB)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return at
		}
		if at := look(); !at.Pass || m.to.waits.Load() != 1 {
			t.Fatalf("the premise: %+v with %d copies under way", at, m.to.waits.Load())
		}
		was := m.kept.Version
		m.writes("b, a (closed)")
		m.hears(was)
		if at := look(); !at.Pass || at.Report != nil || m.to.waits.Load() != 0 {
			t.Errorf("with this node at the record before: %+v, and %d copies are under way", at, m.to.waits.Load())
		}
		m.hears(was + 1)
		if at := look(); !at.Pass || m.to.waits.Load() != 1 {
			t.Errorf("once it goes by that: %+v, and %d copies are under way", at, m.to.waits.Load())
		}
		mover.End()
		if m.to.waits.Load() != 0 || m.changed != 0 {
			t.Errorf("ended, %d copies are under way, and somebody was told of it %d times", m.to.waits.Load(), m.changed)
		}
		close(m.to.open)
		if at := look(); !at.Pass || at.Write != nil {
			t.Errorf("after a pass that was ended: %+v", at)
		}
		if at := look(); at.Write == nil || m.is() != "b" {
			t.Errorf("after one that wasn't: %+v, and the record says %s", at, m.is())
		}
	})
}

// WHETHER A STORE IS SPARED WHAT A READER GOES ON WITHOUT IS ASKED OF THE ONE THAT NEW FILES GO INTO, and none is where nobody is asked.
//
// Mutations: ask nobody; ask of the store that is left; spare it where nobody is asked.
func TestTheStoreThatFilesGoIntoIsWhatIsSpared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		spares func(coord.ObjectBackend) bool
		copied int
	}{
		{"where nobody is asked", nil, 1},
		{"one with a place for it", func(o coord.ObjectBackend) bool { return o.Same(entry("a")) }, 1},
		{"one without", func(o coord.ObjectBackend) bool { return o.Same(entry("b")) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _ := newMoving(t, "b, a (closed)", 1)
				close(m.to.open)
				config := m.config()
				config.Spares = tc.spares
				mover, err := move.NewMover(config)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = mover.Look(t.Context(), toB); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				at, err := mover.Look(t.Context(), toB)
				if err != nil || at.Report == nil || at.Report.Copied.Objects != tc.copied || at.Report.Left != 1-tc.copied || m.is() != "b" {
					t.Errorf("the look after the pass answers %+v (%+v), %v, and the record says %s", at, at.Report, err, m.is())
				}
			})
		})
	}
}

// THE ROWS ARE ASKED BY THE PASS AFTER WHICH THE OTHER STORES ARE LET GO, which is one that began once they were closed: what is put there
// while one goes ahead of it nobody has asked for.
//
// Mutations: have each pass ask; have none.
func TestTheRowsAreAskedByTheLastPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, mover := newMoving(t, "b, a", 1)
		m.says.Puts = 1
		close(m.to.open)
		for _, step := range []struct {
			is    string
			asked int32
		}{{"b, a", 0}, {"b, a (closed)", 1}} {
			if m.is() != step.is {
				m.writes(step.is)
			}
			at, err := mover.Look(t.Context(), toB)
			synctest.Wait()
			if n := m.rows.asked.Load(); err != nil || !at.Pass || n != step.asked {
				t.Errorf("as the record says %s: %+v, %v, and the rows were asked %d times, want %d", step.is, at, err, n, step.asked)
			}
		}
		if _, err := mover.Look(t.Context(), toB); err != nil || m.is() != "b" || m.changed != 2 {
			t.Errorf("after it the record says %s, %v, and %d passes were over", m.is(), err, m.changed)
		}
	})
}

// NO PASS BEGINS WHILE THIS NODE DOESN'T REACH EACH STORE: it would fail, and the next one come only minutes later. The look says which one it is and
// why, and the first after it opens begins one.
//
// Mutations: begin it all the same; look at the one that the files go into alone; say nothing of it.
func TestNoPassBeginsWithAStoreOutOfReach(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, mover := newMoving(t, "b, a (closed)", 1)
		reached := m.kept
		out := objstore.Place{Name: "it", Backend: m.from, Shut: errors.New("access denied")}
		for at, kept := range map[string]objstore.Kept{
			"where they go":        {In: out, Also: reached.Also, Version: reached.Version},
			"where they come from": {In: reached.In, Also: []objstore.Place{out}, Version: reached.Version},
		} {
			m.kept = kept
			is, err := mover.Look(t.Context(), toB)
			synctest.Wait()
			if err != nil || !strings.Contains(is.Waits, "(it): access denied") || is.Report != nil || m.to.waits.Load() != 0 || m.changed != 0 {
				t.Errorf("without the store %s: %+v, %v, and %d copies are under way", at, is, err, m.to.waits.Load())
			}
		}
		m.kept = reached
		is, err := mover.Look(t.Context(), toB)
		if synctest.Wait(); err != nil || is.Waits != "" || m.to.waits.Load() != 1 {
			t.Errorf("with each in reach: %+v, %v, and %d copies are under way", is, err, m.to.waits.Load())
		}
		mover.End()
	})
}

// ONLY A STORE THAT EVERY NODE HAS OPEN IS ASKED WHETHER IT HAS THE ROOM, once for the turn and never for what isn't one: nobody knows how large
// the company's files are without counting them all. Without the room they stay where they are, and without an answer nothing is written.
//
// Mutations: ask at each look; ask before a node has the store open; go by an answer that there is none of; turn all the same.
func TestTheTurnWaitsForWhatElseTheStoreNeeds(t *testing.T) {
	t.Parallel()
	m, _ := newMoving(t, "a", 0)
	hinders, asked, errSilent := "b has no room", 0, errors.New("no answer")
	cfg := m.config()
	cfg.Hinders = func(_ context.Context, wish coord.ObjectBackend, _ bool) (string, error) {
		if name, err := nameOf(wish); err != nil || name != "b" {
			t.Errorf("it is asked of %q, %v", name, err)
		}
		if asked++; hinders == "" {
			return "", errSilent
		}
		return strings.TrimPrefix(hinders, "nothing"), nil
	}
	mover, err := move.NewMover(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		what, hinders string
		cant          bool
		is, waits     string
		asked         int
		fails         bool
	}{
		{what: "first", hinders: "b has no room", is: "a > b"},
		{what: "where a node can't open it", hinders: "b has no room", cant: true, is: "a > b", waits: `node-a can't use b: access denied`},
		{what: "without the room", hinders: "b has no room", is: "a > b", waits: "b has no room", asked: 1},
		{what: "without an answer", is: "a > b", asked: 2, fails: true},
		{what: "with the room", hinders: "nothing", is: "b, a", asked: 3},
		{what: "once they go there", hinders: "nothing", is: "b, a (closed)", asked: 3},
	} {
		hinders, m.says.Unopened = step.hinders, nil
		if step.cant {
			cant("b")(&m.says)
		}
		at, lookErr := mover.Look(t.Context(), toB)
		if (lookErr != nil) != step.fails || step.fails && !errors.Is(lookErr, errSilent) || at.Waits != step.waits || m.is() != step.is || asked != step.asked {
			t.Fatalf("%s: %+v, %v, after which the record says %s and it was asked %d times, want %q, %s and %d", step.what, at, lookErr, m.is(), asked,
				step.waits, step.is, step.asked)
		}
		record, _, err := m.fleet.ObjectBackends(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		m.says.Version = record.Version
	}
}

// WHETHER ANY FILE WENT INTO THE STORE YET IS SAID WITH THE QUESTION, as the record has it: none did into one that is only to be the next, and one
// that they are on their way out of has some.
//
// Mutations: say that none did of each, or of none.
func TestTheTurnIsAskedAboutWithWhetherAnyFileWentThereYet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		is, wish string
		anew     bool
	}{{"a > b", "b", true}, {"b, a", "a", false}, {"a, b > c", "b", false}, {"a, b > c", "c", true}} {
		m, _ := newMoving(t, tc.is, 0)
		cfg, asked := m.config(), []bool(nil)
		cfg.Hinders = func(_ context.Context, _ coord.ObjectBackend, anew bool) (string, error) {
			asked = append(asked, anew)
			return "", nil
		}
		mover, err := move.NewMover(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if at, lookErr := mover.Look(t.Context(), new(entry(tc.wish))); lookErr != nil || at.Write == nil || !slices.Equal(asked, []bool{tc.anew}) {
			t.Errorf("from %s into %s: %+v, %v, asked with %v, want %v once", tc.is, tc.wish, at, lookErr, asked, tc.anew)
		}
	}
}

// WHERE NOBODY WANTS THEM ELSEWHERE THEY COME TO BE WHERE NEW ONES GO, out of every store that they were on the way out of and never into the one
// that was next. The nodes are asked as the record is that the look goes by.
//
// Mutations: go on into the next one; take the store that they came from for the wish; ask the nodes of another record.
func TestFilesThatNobodyWantsElsewhereStayWhereNewOnesGo(t *testing.T) {
	t.Parallel()
	for is, want := range map[string]string{"a": "a", "a > b": "a", "b, a": "b, a (closed)", "b, a > c": "b, a"} {
		m, mover := newMoving(t, is, 0)
		at, err := mover.Look(t.Context(), nil)
		if err != nil || m.is() != want || (at.Step == move.Step{}) != (is == want) || m.told != is {
			t.Errorf("from %s: %+v, %v, after which the record says %s, want %s, by nodes asked of %s", is, at, err, m.is(), want, m.told)
		}
	}
}

// outrun is a record that somebody else always writes first.
type outrun struct{ move.Records }

func (outrun) SetObjectBackends(context.Context, coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	return coord.ObjectBackends{}, false, nil
}

// A LOOK THAT CAN'T TELL MOVES NOTHING AND SAYS SO, with the record that it couldn't go on from, and one whose write came second leaves it to the next.
//
// Mutations: go by no node where nobody can say which run; leave out the record; take the other's write for a failure; begin without a part.
func TestALookThatCannotTellMovesNothing(t *testing.T) {
	t.Parallel()
	m, mover := newMoving(t, "a > b", 0)
	errSilent := errors.New("no answer")
	m.nodes = errSilent
	if at, err := mover.Look(t.Context(), toB); !errors.Is(err, errSilent) || m.is() != "a > b" || at.Step != (move.Step{}) || at.Record.Version == 0 {
		t.Errorf("with nobody to say which nodes run: %+v, %v, and the record says %s", at, err, m.is())
	}
	m.nodes = nil
	cfg := m.config()
	cfg.Records = outrun{m.fleet}
	second, err := move.NewMover(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if at, lookErr := second.Look(t.Context(), toB); lookErr != nil || at.Write == nil || m.is() != "a > b" {
		t.Errorf("with another's write before it: %+v, %v, and the record says %s", at, lookErr, m.is())
	}
	cfg.Records = coordmemory.NewFleet()
	if second, err = move.NewMover(cfg); err != nil {
		t.Fatal(err)
	}
	if at, lookErr := second.Look(t.Context(), toB); lookErr == nil || !strings.Contains(lookErr.Error(), "no record") {
		t.Errorf("with no record: %+v, %v, want that said", at, lookErr)
	}
	for part, without := range map[string]func(*move.Config){
		"record": func(c *move.Config) { c.Records = nil }, "rows": func(c *move.Config) { c.Rows = nil }, "names": func(c *move.Config) { c.Name = nil },
		"stores": func(c *move.Config) { c.Kept = nil }, "nodes": func(c *move.Config) { c.Nodes = nil }, "clock": func(c *move.Config) { c.Now = nil },
	} {
		some := m.config()
		without(&some)
		if _, err = move.NewMover(some); err == nil {
			t.Errorf("a mover without the %s", part)
		}
	}
}
