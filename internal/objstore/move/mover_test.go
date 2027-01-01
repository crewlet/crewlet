package move_test

import (
	"context"
	"errors"
	"io"
	"reflect"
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

// mute is a store that lists what it holds and gives nothing back.
type mute struct{ *memobj.Backend }

func (*mute) Get(context.Context, string, int64, int64) (io.ReadCloser, error) { return nil, errDenied }

// nobodys is rows that name nothing but what a reader goes on without, which is everything, and how often they were asked what a store lacks. The time
// that is unread, counted from 1, they can't be.
type nobodys struct {
	asked  atomic.Int32
	unread int32
}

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

func (n *nobodys) Lacking(context.Context, objstore.Backend, func(objstore.Reference, bool) error) (string, error) {
	if n.asked.Add(1) == n.unread {
		return "", errors.New("the database is closed")
	}
	return "", nil
}

// newcomer is rows that name one file, which is in neither store that a pass from a to b knows.
type newcomer struct {
	nobodys
	key  objstore.Key
	asks func() // what happens as they are read, or nil
}

func (n *newcomer) row() objstore.Reference {
	return objstore.Reference{Object: objstore.Object{Key: n.key, Size: 1, Hash: objstore.HashOf([]byte("x"))}, NamedBy: "handbook/plan.pdf"}
}

func (n *newcomer) Named(_ context.Context, among []objstore.Key, _ bool) (map[objstore.Key]objstore.Reference, bool, error) {
	named := map[objstore.Key]objstore.Reference{}
	if n.asks != nil {
		n.asks()
	}
	if slices.Contains(among, n.key) {
		named[n.key] = n.row()
	}
	return named, true, nil
}

func (n *newcomer) Lacking(_ context.Context, _ objstore.Backend, found func(objstore.Reference, bool) error) (string, error) {
	return "", found(n.row(), false)
}

// moving is a company whose files are on their way from a to b, closed or not, with somebody who moves them.
type moving struct {
	t       *testing.T
	fleet   *coordmemory.Fleet
	from    *memobj.Backend
	to      *gate
	rows    nobodys
	kept    objstore.Kept
	goes    coord.ObjectBackends // the record that this node goes by
	since   uint64               // another number for each, and for each watch that ended
	nodes   error                // why nobody can say which nodes run
	told    string               // the record that they were last asked for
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
	return move.Config{Records: m.fleet, Rows: &m.rows, Name: nameOf, Now: time.Now,
		Kept: func(record coord.ObjectBackends) (objstore.Kept, uint64, bool) {
			return m.kept, m.since, reflect.DeepEqual(record, m.goes)
		},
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
	m.hears(is)
}

// hears has this node go by record from now on.
func (m *moving) hears(record coord.ObjectBackends) {
	m.kept = objstore.Kept{In: objstore.Place{Name: "b", Backend: m.to}, Also: []objstore.Place{{Name: "a", Backend: m.from}}}
	m.goes, m.says.Version = record, record.Version
	m.since++
}

// goesBack has the broker put back from a copy of its store that has the record as said, at the same version as the first one, and nothing in b. This node
// doesn't notice yet.
func (m *moving) goesBack(records *asked, said string) {
	m.t.Helper()
	m.fleet, m.to.Backend = coordmemory.NewFleet(), memobj.New()
	records.Fleet = m.fleet
	record := recordOf(said)
	record.Version = 0
	if _, ok, err := m.fleet.SetObjectBackends(m.t.Context(), record); err != nil || !ok {
		m.t.Fatalf("SetObjectBackends = %v, %v", ok, err)
	}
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
		was := m.goes
		m.writes("b, a (closed)")
		is := m.goes
		m.hears(was)
		if at := look(); !at.Pass || at.Report != nil || m.to.waits.Load() != 0 {
			t.Errorf("with this node at the record before: %+v, and %d copies are under way", at, m.to.waits.Load())
		}
		m.hears(is)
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

// A FILE IS LOST ONLY WHERE NO STORE HAS IT THAT IT MAY HAVE GONE INTO. A pass asks the rows as they are by then, and one may name what was put into a
// store that somebody had the files go to since the pass began. So it says that a file is lost only as long as the record is the one that it goes by,
// and ends where that is another, also under a look that read it before.
//
// Mutations: ask nobody; ask before the rows are read; go on where the record is another; take no answer for yes; ask about the version alone.
func TestAFileThatWentIntoANewerStoreIsNotLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		meanwhile func(*moving, *asked, *newcomer)
		lost      int
		waits     string
	}{
		"where they are still on their way there": {lost: 1},
		"where somebody has them go elsewhere":    {meanwhile: func(m *moving, _ *asked, _ *newcomer) { m.writes("c, b, a") }},
		"where somebody does as the rows are read": {meanwhile: func(m *moving, _ *asked, rows *newcomer) {
			rows.asks = func() { m.writes("c, b, a") }
		}},
		"where the store went back, and another record came to that version": {meanwhile: func(m *moving, r *asked, _ *newcomer) {
			m.goesBack(r, "c, b, a")
		}},
		"where nobody can say": {meanwhile: func(_ *moving, r *asked, _ *newcomer) { r.stands = errDenied }, waits: errDenied.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _ := newMoving(t, "b, a (closed)", 1)
				records, rows, during := &asked{Fleet: m.fleet}, &newcomer{key: objstore.KeyAt(time.Now())}, func() {}
				cfg := m.config()
				cfg.Records, cfg.Rows = records, rows
				nodes := cfg.Nodes
				cfg.Nodes = func(ctx context.Context, record coord.ObjectBackends) ([]move.Node, error) {
					during()
					return nodes(ctx, record)
				}
				mover, err := move.NewMover(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if at, lookErr := mover.Look(t.Context(), toB); lookErr != nil || !at.Pass {
					t.Fatalf("the premise: %+v, %v", at, lookErr)
				}
				synctest.Wait()
				during = func() { // The next look has read the record, and the pass comes to its end before that goes on.
					if tc.meanwhile != nil {
						tc.meanwhile(m, records, rows)
					}
					close(m.to.open)
					synctest.Wait()
				}
				at, err := mover.Look(t.Context(), toB)
				if err != nil {
					t.Fatal(err)
				}
				var lost move.Objects
				if at.Report != nil {
					lost = at.Report.Lost
				}
				if lost.Count != tc.lost || tc.lost > 0 && lost.First[0].NamedBy != "handbook/plan.pdf" || !strings.Contains(at.Waits, tc.waits) {
					t.Errorf("the look says that %+v are lost, want %d, and waits for %q", lost, tc.lost, at.Waits)
				}
			})
		})
	}
}

// WHAT A PASS FOUND SAYS NOTHING ONCE THE BROKER WAS PUT BACK FROM AN OLDER COPY OF ITS STORE: what it copied into the broker's own bucket is gone, though
// the record be as it was. So the old store is let go only after a pass that began since. A NODE HEARS OF THAT BY A WRITE OF ITS OWN, which ends its watch, so
// a look writes before it goes by anything that was found.
//
// Mutations: go by the last pass of that version; go by it for as long as the node goes by the same record; ask nothing, or once that was held against what
// the node goes by; go by what was found by the record before the one that was written; go on where nobody answers.
func TestWhatAPassFoundIsForgottenWhereTheStoreWentBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		writes bool // the look that lets the old store go comes first
		since  func(*moving, *asked)
	}{
		"before the old one was let go": {since: func(m *moving, _ *asked) { m.since++ }},
		"and only the answer to a write shows it": {since: func(m *moving, r *asked) {
			r.asks = func() { m.since++ }
		}},
		"after it was": {writes: true, since: func(m *moving, _ *asked) { m.since++ }},
		"after it was, which this node never knew": {writes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, _ := newMoving(t, "b, a (closed)", 1)
				close(m.to.open)
				records, cfg := &asked{Fleet: m.fleet}, m.config()
				cfg.Records = records
				mover, err := move.NewMover(cfg)
				if err != nil {
					t.Fatal(err)
				}
				look := func() move.Progress {
					t.Helper()
					at, lookErr := mover.Look(t.Context(), toB)
					if lookErr != nil {
						t.Fatal(lookErr)
					}
					synctest.Wait()
					return at
				}
				if at := look(); !at.Pass || m.changed != 1 {
					t.Fatalf("the premise: %+v, and %d passes were over", at, m.changed)
				}
				if tc.writes {
					look()
				}
				records.stands = errDenied
				if at, lookErr := mover.Look(t.Context(), toB); !errors.Is(lookErr, errDenied) || at.Write != nil {
					t.Errorf("where nobody says whether the record stands: %+v, %v", at, lookErr)
				}
				records.stands = nil
				if is := m.is(); is == "b" != tc.writes {
					t.Fatalf("the premise: the record says %s", is)
				}
				m.goesBack(records, "b, a (closed)")
				if tc.since != nil {
					tc.since(m, records)
				}
				if at := look(); !at.Pass || at.Write != nil || at.Report != nil || m.is() != "b, a (closed)" {
					t.Errorf("once the store went back: %+v, and the record says %s", at, m.is())
				}
				at := look()
				if at.Write == nil || at.Report == nil || at.Report.Copied.Objects != 1 || m.is() != "b" {
					t.Errorf("after the pass that began since: %+v, and the record says %s", at, m.is())
				}
			})
		})
	}
}

// NOR DOES A PASS GO ON THAT IS UNDER WAY AS THE STORE GOES BACK: it would never look again for what it has found or copied by then. The next look has
// another begin, which brings all that is missing.
//
// Mutation: end none whose record is as it was.
func TestAPassEndsWhereTheStoreWentBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _ := newMoving(t, "b, a (closed)", 1)
		early := objstore.KeyAt(time.Now()).Name()
		for _, b := range []objstore.Backend{m.from, m.to.Backend} {
			if err := b.Put(t.Context(), early, strings.NewReader("x"), objstore.PutMeta{}); err != nil {
				t.Fatal(err)
			}
		}
		records, cfg := &asked{Fleet: m.fleet}, m.config()
		cfg.Records = records
		mover, err := move.NewMover(cfg)
		if err != nil {
			t.Fatal(err)
		}
		look := func(copies int32) move.Progress {
			t.Helper()
			at, lookErr := mover.Look(t.Context(), toB)
			if synctest.Wait(); lookErr != nil || m.to.waits.Load() != copies {
				t.Errorf("%+v, %v, with %d copies under way, want %d", at, lookErr, m.to.waits.Load(), copies)
			}
			return at
		}
		look(1)
		m.goesBack(records, "b, a (closed)")
		m.since++
		look(2)
		close(m.to.open)
		synctest.Wait()
		if at := look(0); m.is() != "b" || m.changed != 1 || at.Report == nil || at.Report.Copied.Objects != 2 {
			t.Errorf("after the pass that began since: %+v, and the record says %s after %d", at.Report, m.is(), m.changed)
		}
	})
}

// A NODE BEGINS NOTHING BY A RECORD THAT IS GONE, though the one that stands has come to its version since the store went back: it would copy between the
// stores that the other one named. Once it goes by the one that stands it does.
//
// Mutations: compare versions; begin all the same.
func TestNoPassBeginsByARecordThatIsGone(t *testing.T) {
	t.Parallel()
	for name, had := range map[string]string{"which named fewer stores": "c", "which named as many": "c, d (closed)"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, mover := newMoving(t, "b, a (closed)", 1)
				close(m.to.open)
				is, gone := m.goes, recordOf(had)
				gone.Version = is.Version
				m.hears(gone)
				m.kept.Also = m.kept.Also[:len(gone.Also)]
				if at, err := mover.Look(t.Context(), toB); err != nil || at.Report != nil || at.Waits != "" {
					t.Errorf("as the node goes by %s: %+v, %v", had, at, err)
				}
				if synctest.Wait(); m.changed != 0 {
					t.Errorf("as the node goes by %s, %d passes were over", had, m.changed)
				}
				m.hears(is)
				if at, err := mover.Look(t.Context(), toB); err != nil || !at.Pass {
					t.Errorf("once it goes by the one that stands: %+v, %v", at, err)
				}
				if synctest.Wait(); m.changed != 1 {
					t.Errorf("once it goes by the one that stands, %d passes were over", m.changed)
				}
			})
		})
	}
}

// asked is the fleet's record, of which stands is why nobody can say whether it does, nil where somebody can, and asks runs once, as somebody has asked.
type asked struct {
	*coordmemory.Fleet
	stands error
	asks   func()
}

func (a *asked) ObjectBackendsStand(ctx context.Context, version uint64) (bool, error) {
	if a.stands != nil {
		return false, a.stands
	}
	if asks := a.asks; asks != nil {
		a.asks = nil
		asks()
	}
	return a.Fleet.ObjectBackendsStand(ctx, version)
}

// NO PASS BEGINS WHILE THIS NODE DOESN'T REACH EACH STORE: it would fail, and the next one come only minutes later. The look says which one it is and
// why, and the first after it opens begins one.
//
// Mutations: begin it all the same; look at the one that the files go into alone; say nothing of it; name another, or one that is only being opened, to be
// given up.
func TestNoPassBeginsWithAStoreOutOfReach(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, mover := newMoving(t, "b, a (closed)", 1)
		reached := m.kept
		out := objstore.Place{Name: "it", Backend: m.from, Shut: errDenied}
		untried := objstore.Place{Name: "it", Backend: m.from, Shut: whereabouts.ErrNotYet}
		for at, tc := range map[string]struct {
			kept   objstore.Kept
			why    error
			silent string // the store that somebody may give up for it
		}{
			"where they go":        {kept: objstore.Kept{In: out, Also: reached.Also}, why: errDenied},
			"where they come from": {kept: objstore.Kept{In: reached.In, Also: []objstore.Place{out}}, why: errDenied, silent: "it"},
			"that is being opened": {kept: objstore.Kept{In: reached.In, Also: []objstore.Place{untried}}, why: whereabouts.ErrNotYet},
		} {
			m.kept = tc.kept
			is, err := mover.Look(t.Context(), toB)
			synctest.Wait()
			if err != nil || !strings.HasSuffix(is.Waits, "(it): "+tc.why.Error()) || is.Silent != tc.silent || is.Report != nil || m.to.waits.Load() != 0 || m.changed != 0 {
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

// A STORE THAT WAS GIVEN UP KEEPS NO PASS FROM BEGINNING once this node has tried to open it, and is let go by the first that it leaves nothing open to, or by
// the third that asks for everything: what it gives back to any of them is copied.
//
// Mutations: wait for it; begin before it was tried; let it go after the first, or never; count a pass that ended early, or one that went ahead of them.
func TestAStoreThatWasGivenUpIsAskedSoManyTimes(t *testing.T) {
	t.Parallel()
	const twice, once = "is asked 2 more times for what it hasn't given back: access denied", "is asked 1 more time for what it hasn't given back: access denied"
	for name, tc := range map[string]struct {
		shut   []error  // why this node can't use it as each pass is to begin, and from the last of them on
		ahead  bool     // whether one went ahead of them, before it was closed
		unread int32    // which of them can't read the rows, counted from 1, 0 for none
		says   []string // what each look after that says, until it is let go
		passes int
		copied bool
	}{
		"it works":                       {shut: []error{nil}, passes: 1, copied: true},
		"it is out of reach":             {shut: []error{errDenied}, says: []string{twice, once}, passes: 3},
		"it comes back":                  {shut: []error{errDenied, nil}, says: []string{twice}, passes: 2, copied: true},
		"it comes back for the last one": {shut: []error{errDenied, errDenied, nil}, says: []string{twice, once}, passes: 3, copied: true},
		"it is being opened":             {shut: []error{whereabouts.ErrNotYet, nil}, says: []string{whereabouts.ErrNotYet.Error()}, passes: 1, copied: true},
		"a pass ends early":              {shut: []error{errDenied}, unread: 2, says: []string{twice, "the database is closed", once}, passes: 4},
		"a pass went ahead":              {shut: []error{errDenied}, ahead: true, says: []string{twice, once}, passes: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, mover := newMoving(t, "b, a! (closed)", 1)
				close(m.to.open)
				m.rows.unread = tc.unread
				if tc.ahead {
					m.writes("b, a!")
					m.says.Puts, m.kept.Also[0].Shut = 1, tc.shut[0]
					if at, err := mover.Look(t.Context(), toB); err != nil || !at.Pass || at.Last {
						t.Fatalf("while one may still put there: %+v, %v", at, err)
					}
					synctest.Wait()
					m.says.Puts = 0
					m.writes("b, a! (closed)")
				}
				var says []string
				for look := 0; ; look++ {
					m.kept.Also[0].Shut = tc.shut[min(look, len(tc.shut)-1)]
					if _, err := mover.Look(t.Context(), toB); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					at, err := mover.Look(t.Context(), toB)
					if err != nil || at.Silent != "" {
						t.Fatalf("look %d answers %+v, %v", look, at, err)
					}
					if m.is() == "b" {
						break
					}
					if says = append(says, at.Waits); len(says) > len(tc.says) {
						t.Fatalf("they wait for %q, want it let go by then", says)
					}
					time.Sleep(move.Again)
				}
				for i, want := range tc.says {
					if i >= len(says) || !strings.Contains(says[i], want) {
						t.Fatalf("they waited for %q, want %q", says, tc.says)
					}
				}
				copied := false
				if err := m.to.List(t.Context(), func(objstore.Info) error { copied = true; return nil }); err != nil {
					t.Fatal(err)
				}
				if m.changed != tc.passes || copied != tc.copied {
					t.Errorf("it was let go after %d passes, and what it held is copied: %v; want %d, %v", m.changed, copied, tc.passes, tc.copied)
				}
			})
		})
	}
}

// WHICH STORE THE FILES WAIT FOR IS SAID BY ITS NAME, wherever the record has it: somebody may give that one up. One that was isn't waited for.
//
// Mutations: name another; name the one that was given up; name none.
func TestTheStoreThatTheFilesWaitForIsNamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ is, mute, waits, silent string }{
		{"b, a, z (closed)", "a", "couldn't be copied: ", "a"},
		{"b, a, z (closed)", "z", "couldn't be copied: ", "z"},
		{"b, a!, z (closed)", "z", "couldn't be copied: ", "z"},
		{"b, a, z! (closed)", "a", "couldn't be copied: ", "a"},
		{"b, a!, z (closed)", "a", "a, which was given up, is asked", ""},
		{"b, a, z! (closed)", "z", "z, which was given up, is asked", ""},
	} {
		t.Run(tc.is+" without "+tc.mute, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, mover := newMoving(t, tc.is, 1)
				close(m.to.open)
				z := memobj.New()
				if err := z.Put(t.Context(), objstore.KeyAt(time.Now().Add(time.Second)).Name(), strings.NewReader("z"), objstore.PutMeta{}); err != nil {
					t.Fatal(err)
				}
				m.kept.Also = append(m.kept.Also, objstore.Place{Name: "z", Backend: z})
				for i, p := range m.kept.Also {
					if p.Name == tc.mute {
						m.kept.Also[i].Backend = &mute{p.Backend.(*memobj.Backend)}
					}
				}
				if _, err := mover.Look(t.Context(), toB); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				at, err := mover.Look(t.Context(), toB)
				if err != nil || !strings.Contains(at.Waits, tc.waits) || at.Silent != tc.silent || at.Report == nil || at.Report.Copied.Objects != 1 {
					t.Errorf("the look after the pass answers %+v (%+v), %v; want it to wait for %q", at, at.Report, err, tc.silent)
				}
			})
		})
	}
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
