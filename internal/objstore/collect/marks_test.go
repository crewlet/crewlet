package collect

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// sharedStore is an object store that the collectors of several companies reach, as a provider's bucket is.
type sharedStore struct {
	*backend
	clock *clock

	mu    sync.Mutex
	marks map[uuid.UUID]time.Time

	// fails is what a call answers for as long as it is set, and meanwhile what goes on once while it is made.
	fails     map[string]error
	meanwhile map[string]func()
}

// The calls that a pass makes of the store and of the company's record, in the order it makes them.
const (
	listingMarks = "the marks are listed"
	readingOurs  = "the company's own are read"
	takingAway   = "an old one is taken away"
	recording    = "the next one is recorded"
	leaving      = "the next one is left"
	listingFiles = "the files are listed"
)

// sharedPlace is the store's name in every company's records, and samePlace another that it goes by.
const (
	sharedPlace = "s3:https://s3.example.com/files/acme/"
	samePlace   = "s3:https://objects.example.com/files/acme/"
)

var (
	errSilent     = errors.New("no answer came")
	errLostAnswer = errors.New("the answer got lost")
)

func newSharedStore() *sharedStore {
	at := &clock{now: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}
	mem := memobj.NewAt(at.Now)
	return &sharedStore{clock: at, marks: map[uuid.UUID]time.Time{}, fails: map[string]error{},
		meanwhile: map[string]func(){}, backend: &backend{Backend: mem, mem: mem, lagging: map[string]int{},
			asks: map[string]int{}, hidden: map[string]bool{}, nothing: map[string]error{}}}
}

// while has do go on once, as call is made.
func (s *sharedStore) while(call string, do func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meanwhile[call] = do
}

// asked is what call answers, once what goes on meanwhile has.
func (s *sharedStore) asked(call string) error {
	s.mu.Lock()
	goesOn, fails := s.meanwhile[call], s.fails[call]
	delete(s.meanwhile, call)
	s.mu.Unlock()
	if goesOn != nil {
		goesOn()
	}
	return fails
}

func (s *sharedStore) Marks(_ context.Context, visit func(objstore.Mark) error) error {
	if err := s.asked(listingMarks); err != nil {
		return err
	}
	for id, at := range s.left() {
		if err := visit(objstore.Mark{ID: id, Left: at}); err != nil {
			return err
		}
	}
	return nil
}

func (s *sharedStore) Mark(_ context.Context, id uuid.UUID) error {
	err := s.asked(leaving)
	if err == nil || errors.Is(err, errLostAnswer) {
		s.leave(id, 0)
	}
	return err
}

func (s *sharedStore) Unmark(_ context.Context, id uuid.UUID) error {
	if err := s.asked(takingAway); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.marks, id)
	return nil
}

func (s *sharedStore) List(ctx context.Context, visit func(objstore.Info) error) error {
	if err := s.asked(listingFiles); err != nil {
		return err
	}
	return s.backend.List(ctx, visit)
}

// left is the marks that are there, and leave has one of them left ago.
func (s *sharedStore) left() map[uuid.UUID]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.marks)
}

func (s *sharedStore) leave(id uuid.UUID, ago time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks[id] = s.clock.Now().Add(-ago)
}

// holds is whether k's object is in the store.
func (s *sharedStore) holds(t *testing.T, k objstore.Key) bool {
	t.Helper()
	_, err := s.Backend.Stat(t.Context(), k.Name())
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// placed is a store's one place under a name, which [objstore.NewStore]'s has none of.
type placed struct {
	*moving
	name string
}

func (p placed) Kept() objstore.Kept {
	kept := p.moving.Kept()
	kept.In.Name = p.name
	return kept
}

// company is one whose collector works in a store that others' reach.
type company struct {
	t     *testing.T
	in    *sharedStore
	rows  *fakeSource
	fleet *coordmemory.Fleet
	store *objstore.Store
	c     *Collector

	// files is what its rows name for good, and brief what they name for an hour.
	files []objstore.Key
	brief objstore.Key
}

// CollectorMarks and SetCollectorMarks are its record of its own marks, in its own coordination store.
func (c *company) CollectorMarks(ctx context.Context) ([]coord.CollectorMarks, error) {
	every, err := c.fleet.CollectorMarks(ctx)
	return every, errors.Join(err, c.in.asked(readingOurs))
}

func (c *company) SetCollectorMarks(ctx context.Context, m coord.CollectorMarks) (coord.CollectorMarks, bool, error) {
	if err := c.in.asked(recording); err != nil {
		return coord.CollectorMarks{}, false, err
	}
	return c.fleet.SetCollectorMarks(ctx, m)
}

// opens is a company whose files are in s, which it calls name, by its rows and its records.
func (s *sharedStore) opens(t *testing.T, name string, rows *fakeSource, fleet *coordmemory.Fleet) *company {
	t.Helper()
	store, err := objstore.NewStoreKept(placed{&moving{in: s}, name}, s.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	c := &company{t: t, in: s, rows: rows, fleet: fleet, store: store}
	c.c, err = New(Options{Store: store, References: References{rows}, Now: s.clock.Now, Marks: c})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// founds is a company that knows of nothing yet.
func (s *sharedStore) founds(t *testing.T) *company {
	t.Helper()
	return s.opens(t, sharedPlace, &fakeSource{named: map[objstore.Key]objstore.Reference{}}, coordmemory.NewFleet())
}

// copied is a company of its own that knows what c does now, as one that is started from a copy of c's disks does, or
// c itself where it is restored from a backup.
func (c *company) copied() *company {
	c.t.Helper()
	fleet := coordmemory.NewFleet()
	if _, ok, err := fleet.SetCollectorMarks(c.t.Context(), coord.CollectorMarks{Store: sharedPlace, Marks: c.knows()}); err != nil || !ok {
		c.t.Fatalf("SetCollectorMarks = (%v, %v)", ok, err)
	}
	out := c.in.opens(c.t, sharedPlace, &fakeSource{named: maps.Clone(c.rows.named)}, fleet)
	out.files, out.brief = slices.Clone(c.files), c.brief
	return out
}

// knows is the marks that c has a record of, of one store alone.
func (c *company) knows() []uuid.UUID {
	c.t.Helper()
	every, err := c.fleet.CollectorMarks(c.t.Context())
	if err != nil || len(every) != 1 || every[0].Store != sharedPlace {
		c.t.Fatalf("the company's records of its marks are %+v (%v), want one of %s", every, err, sharedPlace)
	}
	return every[0].Marks
}

// stores puts a file into the store that no row names yet.
func (c *company) stores() objstore.Object {
	c.t.Helper()
	o, err := c.store.Put(c.t.Context(), strings.NewReader("a file"), 1<<20, objstore.PutMeta{})
	if err != nil {
		c.t.Fatal(err)
	}
	return o
}

// works is an hour of c's: two files more, last hour's second one let go, and a pass of its collector.
func (c *company) works() CollectionReport {
	c.t.Helper()
	c.rows.unname(c.brief)
	stays, goes := c.stores(), c.stores()
	c.rows.name(stays, "stays.md")
	c.rows.name(goes, "goes.md")
	c.files, c.brief = append(c.files, stays.Key), goes.Key
	r, err := c.c.Collect(c.t.Context())
	if err != nil {
		c.t.Fatalf("a pass at %s: %v", c.in.clock.Now(), err)
	}
	return r
}

// whole fails the test where a file that c's rows name is gone.
func (c *company) whole(whose string) {
	c.t.Helper()
	for _, k := range append(slices.Clone(c.files), c.brief) {
		if !c.in.holds(c.t, k) {
			c.t.Fatalf("at %s a file of the %s is gone, minted %s", c.in.clock.Now(), whose, k.Minted())
		}
	}
}

// A COMPANY AND A COPY OF IT DELETE NOTHING OF EACH OTHER'S in the place that both keep their files in, wherever in the
// one's pass the other's falls, and both say so. Once one has been away for [QuietFor], what nobody uses goes.
//
// Mutations: judge on where somebody else is; leave no mark; take one that isn't recorded for the company's own; abandon
// uploads all the same.
func TestACompanyAndItsCopyDeleteNothingOfEachOthers(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	original := s.founds(t)
	for hour := range 48 {
		if r := original.works(); r.Held != nil || hour > 26 && r.Deleted != 1 {
			t.Fatalf("by itself, in hour %d: %+v", hour, r)
		}
		original.whole("original's")
		s.clock.advance(CollectInterval)
	}

	copied, last := original.copied(), time.Time{}
	s.begin(objstore.Pending{ID: "THE COPY'S", Name: objstore.KeyAt(s.clock.Now()).Name(), Started: s.clock.Now()})
	falls := []string{listingMarks, readingOurs, "", takingAway, leaving, listingFiles}
	for hour := range 72 {
		var theirs *CollectionReport
		works := func() { r := copied.works(); theirs, last = &r, s.clock.Now() }
		// NOT WHERE THE RECORD IS WRITTEN: a copy has one of its own, so nothing it does there tells on the original's.
		if at := falls[hour%len(falls)]; at != "" {
			s.while(at, works)
		} else {
			works()
		}
		ours := original.works()
		if theirs == nil {
			t.Fatalf("in hour %d the copy's pass fell nowhere", hour)
		}
		original.whole("original's")
		copied.whole("copy's")
		for whose, r := range map[string]CollectionReport{"original's": ours, "copy's": *theirs} {
			if hour > 0 && (r.Held == nil || !r.Held.Beside || r.Deleted != 0 || r.Kept == 0 || !r.Completed) {
				t.Fatalf("beside the other, in hour %d, the %s pass is %+v (%+v)", hour, whose, r, r.Held)
			}
		}
		s.clock.advance(CollectInterval)
	}

	// THE ALARM ENDS ONCE THE OTHER HAS BEEN AWAY FOR AS LONG AS THE COMPANY'S OWN MARKS REACH BACK, and what it left
	// stays for longer than that.
	for hour := range marksKept + 1 {
		if r := original.works(); r.Held == nil || r.Held.Beside != (hour < marksKept) || !r.Held.Left.Equal(last) {
			t.Fatalf("%d hours after the copy's last pass: %+v (%+v)", hour+1, r, r.Held)
		}
		s.clock.advance(CollectInterval)
	}
	s.clock.advance(last.Add(QuietFor).Sub(s.clock.Now()) - time.Second) //fixedwait:stated instants of the store's own clock, which the test steps
	if r := original.works(); r.Held == nil || r.Deleted != 0 || !slices.Equal(s.pendingIDs(), []string{"THE COPY'S"}) {
		t.Fatalf("a second too early: %+v", r)
	}
	copied.whole("copy's")
	s.clock.advance(time.Second)
	if r := original.works(); r.Held != nil || r.Kept != 0 || r.Abandoned != 1 {
		t.Fatalf("with the copy long gone: %+v (%+v)", r, r.Held)
	}
	original.whole("original's")
	for _, k := range copied.files {
		if s.holds(t, k) != slices.Contains(original.files, k) {
			t.Fatalf("with the copy long gone the store holds %s, and the original uses it: %v", k, slices.Contains(original.files, k))
		}
	}
}

// WHAT IS STORED AFTER A BACKUP STAYS once that backup is restored, for a newer one that somebody may find later: the
// company's own marks since the backup are unknown to it. It raises no alarm, since nobody else is there.
//
// Mutation: say that another works beside this company wherever a mark of its is found.
func TestARestoredCompanyKeepsWhatItStoredSinceTheBackup(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	for range 30 {
		c.works()
		s.clock.advance(CollectInterval)
	}
	backup := c.copied()
	for range 10 {
		c.works()
		s.clock.advance(CollectInterval)
	}
	last := s.clock.Now().Add(-CollectInterval)
	for hour := range 48 {
		if r := backup.works(); r.Held == nil || r.Held.Beside || r.Deleted != 0 || !r.Held.Until.Equal(last.Add(QuietFor)) {
			t.Fatalf("%d hours after it was restored: %+v (%+v)", hour, r, r.Held)
		}
		c.whole("company's as it was")
		backup.whole("restored one's")
		s.clock.advance(CollectInterval)
	}
}

// HOW LONG A MARK OF ANOTHER'S HOLDS A PASS BACK, by the store's clock, and whether both are said to be there now: from
// when the oldest of the company's own was left.
//
// Mutations: count from the first of the other's; hold on at [QuietFor] itself; compare with the company's newest.
func TestHowLongAnotherCompanysMarkHoldsAPassBack(t *testing.T) {
	t.Parallel()
	hours := func(ago ...time.Duration) []time.Duration {
		for i := range ago {
			ago[i] *= time.Hour
		}
		return ago
	}
	for name, tc := range map[string]struct {
		ours, theirs []time.Duration // How long ago each was left.
		left         time.Duration   // The one that counts.
		held, beside bool
	}{
		"nobody was ever there":     {},
		"this company alone":        {ours: hours(3, 2, 1)},
		"one between its own":       {ours: hours(3, 1), theirs: hours(2), left: 2 * time.Hour, held: true, beside: true},
		"one as old as its first":   {ours: hours(3, 1), theirs: hours(3), left: 3 * time.Hour, held: true, beside: true},
		"one before its own":        {ours: hours(2, 1), theirs: hours(4, 3), left: 3 * time.Hour, held: true},
		"one that it comes upon":    {theirs: hours(1), left: time.Hour, held: true},
		"the last of several":       {ours: hours(1), theirs: hours(900, 5, 6), left: 5 * time.Hour, held: true},
		"one not long ago enough":   {ours: hours(1), theirs: []time.Duration{QuietFor - 1}, left: QuietFor - 1, held: true},
		"one just long enough ago":  {ours: hours(1), theirs: []time.Duration{QuietFor}},
		"several of them long gone": {ours: hours(1), theirs: hours(900, 800, 1000)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSharedStore()
			c := s.founds(t)
			unused := c.stores().Key
			s.clock.advance(PendingGrace + time.Second)
			for _, ago := range tc.theirs {
				s.leave(uuid.New(), ago)
			}
			ours := coord.CollectorMarks{Store: sharedPlace}
			for _, ago := range tc.ours {
				ours.Marks = append(ours.Marks, uuid.New())
				s.leave(ours.Marks[len(ours.Marks)-1], ago)
			}
			if _, ok, err := c.fleet.SetCollectorMarks(t.Context(), ours); err != nil || !ok {
				t.Fatalf("SetCollectorMarks = (%v, %v)", ok, err)
			}
			left := s.clock.Now().Add(-tc.left)
			r, err := c.c.Collect(t.Context())
			if err != nil || !r.Completed {
				t.Fatalf("Collect = %+v, %v", r, err)
			}
			if held := r.Held; (held != nil) != tc.held || held != nil && (held.Beside != tc.beside || !held.Left.Equal(left) ||
				!held.Until.Equal(left.Add(QuietFor))) {
				t.Errorf("held by %+v, want one: %v, beside it: %v, last there at %s", held, tc.held, tc.beside, left)
			}
			if s.holds(t, unused) != tc.held || (r.Kept == 1) != tc.held || (r.Deleted == 1) == tc.held {
				t.Errorf("a file that nothing names is there: %v, by %+v", s.holds(t, unused), r)
			}
		})
	}
}

// A COMPANY BY ITSELF IS HELD UP BY NO MARK OF ITS OWN, however often a pass fails and is tried again, and leaves only a
// few of them at a time, half an interval apart: the oldest says since when it has been there.
//
// Mutations: leave one at every pass; take none away; forget the oldest that is recorded though it is still there.
func TestACompanyIsHeldUpByNoMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	for pass := range 5 * coord.MaxCollectorMarks {
		s.fails[listingFiles] = nil
		if pass%3 > 0 {
			s.fails[listingFiles] = errSilent
		}
		if r, err := c.c.Collect(t.Context()); r.Held != nil || (err != nil) != (pass%3 > 0) {
			t.Fatalf("pass %d is %+v (%+v), %v", pass, r, r.Held, err)
		}
		ours, there := c.knows(), s.left()
		at := slices.SortedFunc(maps.Values(there), time.Time.Compare) //fixedwait:stated instants of the store's own clock, which the test steps
		if len(at) > marksKept || pass > 20 && len(at) != marksKept {
			t.Fatalf("after pass %d there are %d marks in the store", pass, len(at))
		}
		for i := range len(at) - 1 {
			if apart := at[i+1].Sub(at[i]); apart != marksApart { //fixedwait:stated instants of the store's own clock, which the test steps
				t.Fatalf("after pass %d two marks are %s apart", pass, apart)
			}
		}
		for id := range there {
			if !slices.Contains(ours, id) {
				t.Fatalf("after pass %d the store has a mark that isn't recorded", pass)
			}
		}
		s.clock.advance(marksApart / 3)
	}
}

// A MARK WHOSE ANSWER GOT LOST IS THE COMPANY'S ALL THE SAME: it is recorded before it is left.
//
// Mutation: record a mark once it is there.
func TestAMarkWhoseAnswerGotLostIsKnown(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	s.fails[leaving] = errLostAnswer
	if _, err := c.c.Collect(t.Context()); !errors.Is(err, errLostAnswer) || len(s.left()) != 1 {
		t.Fatalf("the premise: %v, with %d marks there", err, len(s.left()))
	}
	delete(s.fails, leaving)
	if r, err := c.c.Collect(t.Context()); err != nil || r.Held != nil {
		t.Errorf("the pass after it is %+v (%+v), %v", r, r.Held, err)
	}
}

// A COMPANY KNOWS ITS MARKS WHATEVER THE STORE WAS CALLED when it left them, and takes the old ones away: a server gets
// another address, and what is behind it stays.
//
// Mutations: go by the record of the store's present name alone; take the marks in the records' order.
func TestACompanyKnowsItsMarksWhateverTheStoreWasCalled(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	before := s.founds(t)
	for range 30 {
		before.works()
		s.clock.advance(CollectInterval)
	}
	old, c := before.knows(), s.opens(t, samePlace, before.rows, before.fleet)
	c.files, c.brief = before.files, before.brief
	if coord.CollectorMarksEntry(samePlace) > coord.CollectorMarksEntry(sharedPlace) {
		t.Fatal("the premise: the record of the new name is read first")
	}
	for hour := range 30 {
		r := c.works()
		there := slices.Collect(maps.Keys(s.left()))
		stays := slices.DeleteFunc(slices.Clone(there), func(id uuid.UUID) bool { return !slices.Contains(old, id) })
		if r.Held != nil || r.Deleted != 1 || len(there) != marksKept || len(stays) != max(marksKept-1-hour, 0) {
			t.Fatalf("%d hours after it got the other name: %+v (%+v), with %d marks there and %d of them old", hour, r, r.Held,
				len(there), len(stays))
		}
		c.whole("company's")
		s.clock.advance(CollectInterval)
	}
}

// THE COLLECTORS OF ONE COMPANY'S NODES ARE NO OTHERS TO EACH OTHER, where the duty went from one to the next while the
// first was at it still: a mark that is found was recorded before. Of two that leave one at a time the later one stops.
//
// Mutation: read which are the company's own before the marks are listed.
func TestTheNodesOfOneCompanyAreNoOthersToEachOther(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	next := s.opens(t, sharedPlace, c.rows, c.fleet)
	pass := func() {
		if r, err := next.c.Collect(t.Context()); err != nil || r.Held != nil {
			t.Errorf("the next node's pass is %+v (%+v), %v", r, r.Held, err)
		}
	}
	s.while(listingMarks, pass)
	if r, err := c.c.Collect(t.Context()); err != nil || r.Held != nil {
		t.Fatalf("the first node's is %+v (%+v), %v", r, r.Held, err)
	}
	unused := c.stores().Key
	s.clock.advance(PendingGrace / 2)
	s.while(readingOurs, pass)
	if r, err := c.c.Collect(t.Context()); err == nil || r.Held != nil || len(s.left()) != 2 {
		t.Fatalf("with a mark recorded meanwhile the pass is %+v (%+v), %v, and there are %d marks", r, r.Held, err, len(s.left()))
	}
	s.clock.advance(PendingGrace)
	if r, err := c.c.Collect(t.Context()); err != nil || r.Held != nil || s.holds(t, unused) {
		t.Fatalf("a day later it is %+v (%+v), %v", r, r.Held, err)
	}
}

// A PASS THAT CAN'T TELL WHO ELSE IS THERE DELETES NOTHING, says so, and leaves what the last one found: a store that
// doesn't answer has nobody gone from it. The next pass goes on.
//
// Mutations: go on where one of the calls fails; report a pass anew before it has looked.
func TestAPassThatCantTellWhoElseIsThereDeletesNothing(t *testing.T) {
	t.Parallel()
	for _, call := range []string{listingMarks, readingOurs, takingAway, recording, leaving} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			s := newSharedStore()
			c := s.founds(t)
			unused := c.stores().Key
			for range marksKept { // So that there is an old one to take away.
				if _, err := c.c.Collect(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.clock.advance(CollectInterval)
			}
			s.clock.advance(PendingGrace)
			s.fails[call] = errSilent
			r, err := c.c.Collect(t.Context())
			if !errors.Is(err, errSilent) || !strings.Contains(r.Error, "so nothing was deleted") || r.Completed || !s.holds(t, unused) {
				t.Fatalf("the pass is %+v, %v, and the file is there: %v", r, err, s.holds(t, unused))
			}
			delete(s.fails, call)
			if r, err = c.c.Collect(t.Context()); err != nil || r.Deleted != 1 {
				t.Fatalf("the next is %+v, %v", r, err)
			}

			another := uuid.New()
			s.leave(another, 0)
			if r, err = c.c.Collect(t.Context()); err != nil || r.Held == nil || !r.Held.Beside {
				t.Fatalf("beside another it is %+v (%+v), %v", r, r.Held, err)
			}
			s.fails[listingMarks] = errSilent
			if r, err = c.c.Collect(t.Context()); err == nil || r.Held == nil || !r.Held.Beside || c.c.Status().Collect.Held == nil {
				t.Errorf("without an answer it is %+v (%+v), %v", r, r.Held, err)
			}
		})
	}
}

// A FULL STORE IS CLEANED UP though it takes no mark: it takes no file of anybody's either, and what a pass deletes
// makes room for both.
//
// Mutation: fail the pass whatever a mark is refused for.
func TestAFullStoreIsCleanedUpThoughItTakesNoMark(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	unused := c.stores().Key
	s.clock.advance(PendingGrace + time.Second)
	s.fails[leaving] = &objstore.Full{Remedy: "make room", Err: errSilent}
	if r, err := c.c.Collect(t.Context()); err != nil || r.Deleted != 1 || s.holds(t, unused) {
		t.Fatalf("Collect = %+v, %v, and the file is there: %v", r, err, s.holds(t, unused))
	}
}

// NOTHING IS DELETED WHERE OTHERS MAY KEEP FILES by a collector that was given no record of its own marks: it would
// take its own for another's from the second pass on, or another's for its own.
//
// Mutation: go on without one.
func TestAStoreThatOthersReachIsLeftAloneWithoutARecord(t *testing.T) {
	t.Parallel()
	s := newSharedStore()
	c := s.founds(t)
	unused := c.stores().Key
	s.clock.advance(PendingGrace + time.Second)
	without, err := New(Options{Store: c.store, References: References{c.rows}, Now: s.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	if r, passErr := without.Collect(t.Context()); passErr == nil || !s.holds(t, unused) || len(s.left()) != 0 {
		t.Fatalf("Collect = %+v, %v, and the file is there: %v", r, passErr, s.holds(t, unused))
	}
}

// A MARK THAT IS STILL THERE STAYS RECORDED, whatever a full record lets go of: it would pass for another's.
//
// Mutation: let the oldest go.
func TestAFullRecordLetsGoOfWhatIsNoLongerThere(t *testing.T) {
	t.Parallel()
	ours := make([]uuid.UUID, coord.MaxCollectorMarks)
	for i := range ours {
		ours[i] = uuid.New()
	}
	id := uuid.New()
	want := append(slices.Delete(slices.Clone(ours), 2, 3), id)
	if next := recorded(ours, []uuid.UUID{ours[0], ours[1]}, id); !slices.Equal(next, want) {
		t.Errorf("the record is %v, want %v", next, want)
	}
}

// TWO THAT WORK IN ONE PLACE NOW ARE A WARNING, which somebody has to end, and one that was there before is none.
//
// Not parallel: it installs the process's log sink.
func TestOnlyWhoWorksThereNowIsAWarning(t *testing.T) {
	var out bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &out)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	s := newSharedStore()
	c := s.founds(t)
	s.leave(uuid.New(), time.Hour)
	var levels []string
	for range 2 {
		out.Reset()
		if _, err := c.c.Collect(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, rest, _ := strings.Cut(out.String(), "level=")
		level, said, _ := strings.Cut(rest, " ")
		if !strings.Contains(said, "msg=objects_held") {
			t.Errorf("a pass that is held logs %q", out.String())
		}
		levels = append(levels, level)
		s.leave(uuid.New(), 0)
	}
	if want := []string{"INFO", "WARN"}; !slices.Equal(levels, want) {
		t.Errorf("the levels are %v, want %v", levels, want)
	}
}
