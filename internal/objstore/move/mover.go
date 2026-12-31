package move

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// Records is the fleet's record of where the files are, as a move takes it from step to step ([coord.ObjectStores]).
type Records interface {
	ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error)
	SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error)
	ObjectBackendsStand(ctx context.Context, version uint64) (bool, error)
}

// Config is what a mover works with. Every field is needed but Hinders, Spares, Own and Changed.
type Config struct {
	Records Records
	Rows    Rows

	// Name says which store an entry of the record is, as [whereabouts.Config] has it.
	Name func(coord.ObjectBackend) (string, error)

	// Kept is where this node looks for the files by record, through the clients that a pass copies with, and false while it goes
	// by another, or nothing would tell it that the broker's store went back. since is another number once what was found there may
	// not hold any more ([whereabouts.Whereabouts.KeptBy]).
	Kept func(record coord.ObjectBackends) (kept objstore.Kept, since uint64, ok bool)

	// Nodes is each node that runs, this one among them, and what it last said of itself, the stores named as record has
	// them. One that runs and is left out has its files put again, or can't reach where they went.
	Nodes func(ctx context.Context, record coord.ObjectBackends) ([]Node, error)

	// Hinders is what keeps new files from going into a store besides the nodes ([Look.Hinders]), or nil for nothing. anew is
	// whether none went there yet, as far as the record tells. It is asked only once every node has the store open.
	Hinders func(ctx context.Context, wish coord.ObjectBackend, anew bool) (string, error)

	// Spares is whether the store that an entry is has no place for what a reader goes on without ([Options.Spares]), or nil
	// where each has.
	Spares func(coord.ObjectBackend) bool

	Now func() time.Time

	// Own is the store that the fleet keeps itself, or nil for none that is emptied. What the files leave behind there stays as
	// long as Stays says, by the fleet's Clock, and is taken away then. Ends is longer than any upload into it takes, until a
	// row names what it brought.
	Own         Own
	Stays, Ends time.Duration
	Clock       func() fleettime.Clock

	// Changed is called once a pass or a second look at Own has ended by itself, or nil. It must not wait.
	Changed func()
}

// Mover has the company's files go where somebody wants them, a step at each [Mover.Look]. The fleet needs one that looks.
// Two at once do no harm: each step is a write that only one of them gets through, and what both copy is the same.
type Mover struct {
	cfg   Config
	under sync.WaitGroup // of what is under way

	// Of the goroutine that looks: how much [Config.Own] held when that was last known, the version of the record as it was last
	// read, and the number that [Config.Kept] said then, 0 once the record was written since. Everything below was found under that.
	holds   int64
	version uint64
	since   uint64

	mu     sync.Mutex
	passes *passes
	passed *Passed
	looked *Looked
}

// passes is a pass that is under way, or a second look at [Config.Own], which reports only once it has ended. It goes by record.
type passes struct {
	record coord.ObjectBackends
	second bool
	end    context.CancelFunc
	report Report
}

// Progress is how far the files are.
type Progress struct {
	Step

	// Record is where they are, as it was read for the step.
	Record coord.ObjectBackends

	// Report is what the pass that is under way has found so far, or the last one that ended, nil for none at this record.
	// Ended is when it was over, zero while it is under way.
	Report *Report
	Ended  time.Time

	// Emptying is how far [Config.Own] is on its way to hold nothing, nil while the files are in it and once it does. Own is
	// what came next of it, OwnFails why that failed, nil where it didn't, and Looked the last second look, nil for none at
	// this record.
	Emptying *coord.FilesEmptying
	Own      OwnStep
	OwnFails error
	Looked   *Looked
}

// NewMover has cfg move the files.
func NewMover(cfg Config) (*Mover, error) {
	if cfg.Records == nil || cfg.Rows == nil || cfg.Name == nil || cfg.Kept == nil || cfg.Nodes == nil || cfg.Now == nil {
		return nil, errors.New("objstore/move: a mover needs the record, the rows, the names, the stores, the nodes and a clock")
	}
	if cfg.Own != nil && (cfg.Stays <= 0 || cfg.Ends <= 0 || cfg.Clock == nil) {
		return nil, errors.New("objstore/move: a mover that empties a store needs how long what is there stays, how long an upload takes " +
			"and the fleet's clock")
	}
	return &Mover{cfg: cfg}, nil
}

// Look does what comes next for the files to be in wish, or with nil for all of them to be where new ones go, and says how
// far they are. Beside an error it says where they are, if it could read that.
//
// A PASS GOES ON WHEN THIS RETURNS, until it is over, ctx ends, or a later look finds that the record is another one by then, or
// that the broker's store may have gone back. No step waits for it: what it copied stays, and the next one goes on from there. One
// goroutine looks, and ends it with [Mover.End] once it looks no more.
func (m *Mover) Look(ctx context.Context, wish *coord.ObjectBackend) (Progress, error) {
	if err := m.asks(ctx); err != nil {
		return Progress{}, fmt.Errorf("objstore/move: ask whether the company's files are still where they were: %w", err)
	}
	record, found, err := m.cfg.Records.ObjectBackends(ctx)
	switch {
	case err != nil:
		return Progress{}, fmt.Errorf("objstore/move: read where the company's files are: %w", err)
	case !found:
		return Progress{}, errors.New("objstore/move: the fleet has no record of where the company's files are")
	}
	m.leave(record)
	at := Progress{Record: record}
	nodes, err := m.cfg.Nodes(ctx, record)
	if err != nil {
		return at, fmt.Errorf("objstore/move: read which nodes run: %w", err)
	}
	if wish == nil {
		wish = &record.In
	}
	m.mu.Lock()
	passed := m.passed
	m.mu.Unlock()
	look := Look{Record: record, Wish: *wish, Name: m.cfg.Name, Nodes: nodes, Passed: passed, Now: m.cfg.Now()}
	var own OwnState
	if m.cfg.Own != nil {
		look.Own = m.cfg.Own.Name()
		_, goes, _ := look.own()
		own, look.OwnUnread = m.cfg.Own.State(ctx, goes)
		look.OwnRests = own.Rests || own.Wakes
	}
	step, err := Next(look)
	if err == nil && m.cfg.Hinders != nil && step.turns(look) {
		anew := record.Next != nil && look.called(*record.Next) == look.called(look.Wish)
		if look.Hinders, err = m.cfg.Hinders(ctx, look.Wish, anew); err != nil {
			return at, fmt.Errorf("objstore/move: learn whether the files can go into another store: %w", err)
		}
		step, err = Next(look)
	}
	if err != nil {
		return at, err
	}
	at.Step = step
	at.Report, at.Ended, at.Looked = m.found()
	if m.cfg.Own != nil {
		m.empties(ctx, look, own, &at)
	}
	if step.Write != nil {
		if err = m.writes(ctx, *step.Write); err != nil {
			return at, fmt.Errorf("objstore/move: write where the company's files are: %w", err)
		}
		return at, nil
	}
	if step.Pass {
		if waits, silent := m.begin(ctx, record, step.Last); at.Waits == "" {
			at.Waits, at.Silent = waits, silent
		}
	}
	return at, nil
}

// begin has a pass under way as record stands, unless there is one, or this node doesn't go by that record yet. It says what
// this node lacks for one, "" for nothing, and which store didn't answer, if that is it ([Step.Silent]).
//
// NONE BEGINS WHILE THIS NODE DOESN'T REACH EACH STORE: it would fail, and the next one come [Again] later, where the store
// may be open in a second. One that was given up is waited for only until this node has tried to open it.
func (m *Mover) begin(ctx context.Context, record coord.ObjectBackends, last bool) (waits, silent string) {
	kept, since, ok := m.cfg.Kept(record)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.passes != nil || !ok || since != m.since {
		return "", ""
	}
	opts := Options{To: kept.In.Backend, Rows: m.cfg.Rows, Proves: record.Closed, Spares: m.cfg.Spares != nil && m.cfg.Spares(record.In), Last: last}
	if kept.In.Shut != nil {
		return cantYet(kept.In), ""
	}
	var from, givenUp []string // What the stores are called.
	for i, p := range kept.Also[:len(record.Also)] {
		switch {
		case errors.Is(p.Shut, whereabouts.ErrNotYet):
			return cantYet(p), ""
		case record.Also[i].GivenUp:
			opts.GivenUp, givenUp = append(opts.GivenUp, p), append(givenUp, p.Name)
		case p.Shut != nil:
			return cantYet(p), p.Name
		default:
			opts.From, from = append(opts.From, p.Backend), append(from, p.Name)
		}
	}
	from = append(from, givenUp...)
	one := &passes{record: record}
	opts.Stands = func(ctx context.Context) error { return m.stands(ctx, one) }
	opts.Seen = func(r Report) {
		m.mu.Lock()
		one.report = r
		m.mu.Unlock()
	}
	m.goes(ctx, one, func(ctx context.Context) (keep func()) {
		report, err := Run(ctx, opts)
		passed := Passed{Version: record.Version, Report: report, Err: err, Ended: m.cfg.Now()}
		return func() { m.passed = m.passed.then(passed, from) }
	})
	return "", ""
}

// goes has run go on as one until it is over, ctx ends or [Mover.End] is called, and has it keep what it found unless something
// ended it. It is called with the lock held, and so is what run answers.
func (m *Mover) goes(ctx context.Context, one *passes, run func(ctx context.Context) (keep func())) {
	ctx, one.end = context.WithCancel(ctx)
	m.passes = one
	m.under.Go(func() {
		defer one.end()
		keep := run(ctx)
		m.mu.Lock()
		m.passes = nil
		ended := ctx.Err() != nil
		if !ended {
			keep()
		}
		m.mu.Unlock()
		if !ended && m.cfg.Changed != nil {
			m.cfg.Changed()
		}
	})
}

// stands answers nil while the record is the one that one goes by, and ends one where it is another by now, as the next look would
// ([Mover.leave]). IT IS READ FIRST: in a store that went back another may have come to its version.
func (m *Mover) stands(ctx context.Context, one *passes) error {
	is, _, err := m.cfg.Records.ObjectBackends(ctx)
	stands := reflect.DeepEqual(is, one.record)
	if err == nil && stands {
		stands, err = m.cfg.Records.ObjectBackendsStand(ctx, is.Version)
	}
	switch {
	case err != nil:
		return fmt.Errorf("objstore/move: ask whether the files are still where they were: %w", err)
	case !stands:
		one.end()
		return context.Canceled
	}
	return nil
}

// cantYet is that p, which this node doesn't reach, keeps a pass from beginning.
func cantYet(p objstore.Place) string {
	return fmt.Sprintf("the files can't be copied yet (%s): %v", p.Name, p.Shut)
}

// then is the pass that ended after p, with what p has to say to it, and from is what the stores that it copied from are called.
func (p *Passed) then(next Passed, from []string) *Passed {
	if p != nil {
		next.Asked = p.Asked
	}
	why := next.Err
	if why == nil {
		next.Asked++
		if failed := next.Report.Failed; failed.Count > 0 {
			why = failed.First[0].Why
		}
	}
	called := func(err error) string {
		var silent *SilentError
		if errors.As(err, &silent) {
			return from[silent.From]
		}
		return ""
	}
	next.Silent, next.Open = called(why), called(next.Report.Open)
	return &next
}

// found is what the pass that is under way or the last one found, and when it was over, and the last second look ([Progress]).
func (m *Mover) found() (*Report, time.Time, *Looked) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.passes != nil && !m.passes.second:
		r := m.passes.report
		return &r, time.Time{}, m.looked
	case m.passed != nil:
		return &m.passed.Report, m.passed.Ended, m.looked
	}
	return nil, time.Time{}, m.looked
}

// writes writes the record, by which nothing holds any more that was found by the one before. ANOTHER'S WRITE THAT CAME FIRST is no
// failure: the next look goes by it.
func (m *Mover) writes(ctx context.Context, record coord.ObjectBackends) error {
	_, ok, err := m.cfg.Records.SetObjectBackends(ctx, record)
	if err == nil && ok {
		m.since = 0
	}
	return err
}

// asks has this node write before a look goes by what was found: BY THE ANSWER TO A WRITE IT HEARS THAT THE BROKER'S STORE WENT BACK,
// and its watch of the record ends then (internal/coord/kv), which [Mover.leave] goes by. What the record is by now is read next.
func (m *Mover) asks(ctx context.Context) error {
	m.mu.Lock()
	found := m.passes != nil || m.passed != nil || m.looked != nil
	m.mu.Unlock()
	if !found {
		return nil
	}
	_, err := m.cfg.Records.ObjectBackendsStand(ctx, m.version)
	return err
}

// leave ends what is under way and FORGETS WHAT WAS FOUND, unless this node still goes by the record that it was found by, under the
// watch that it was found under. Where the broker was put back from an older copy of its store the record may be as it was, and what
// was copied into its own bucket since is gone.
func (m *Mover) leave(record coord.ObjectBackends) {
	_, since, ok := m.cfg.Kept(record)
	m.version = record.Version
	if ok && since == m.since {
		return
	}
	m.since = since
	m.End()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passed, m.looked = nil, nil
}

// End ends what is under way, and returns once it has.
func (m *Mover) End() {
	m.mu.Lock()
	one := m.passes
	m.mu.Unlock()
	if one != nil {
		one.end()
	}
	m.under.Wait()
}
