package move

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// Records is the fleet's record of where the files are, as a move takes it from step to step ([coord.ObjectStores]).
type Records interface {
	ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error)
	SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error)
}

// Config is what a mover works with. Every field but Changed is needed.
type Config struct {
	Records Records
	Rows    Rows

	// Name says which store an entry of the record is, as [whereabouts.Config] has it.
	Name func(coord.ObjectBackend) (string, error)

	// Kept is where this node looks for the files, through the clients that a pass copies with
	// ([whereabouts.Whereabouts.Kept]).
	Kept func() objstore.Kept

	// Nodes is each node that runs, this one among them, and what it last said of itself. One that runs and is left out
	// has its files put again, or can't reach where they went.
	Nodes func(context.Context) ([]Node, error)

	Now func() time.Time

	// Changed is called once a pass has ended by itself, or nil. It must not wait.
	Changed func()
}

// Mover has the company's files go where somebody wants them, a step at each [Mover.Look]. The fleet needs one that looks.
// Two at once do no harm: each step is a write that only one of them gets through, and what both copy is the same.
type Mover struct {
	cfg   Config
	under sync.WaitGroup // of the pass that is under way

	mu     sync.Mutex
	passes *passes
	passed *Passed
}

// passes is a pass that is under way.
type passes struct {
	version uint64
	end     context.CancelFunc
	report  Report
}

// Progress is how far the files are.
type Progress struct {
	Step

	// Record is where they are, as it was read for the step.
	Record coord.ObjectBackends

	// Report is what the pass that is under way has found so far, or the last one that ended, nil for none at this record.
	Report *Report
}

// NewMover has cfg move the files.
func NewMover(cfg Config) (*Mover, error) {
	if cfg.Records == nil || cfg.Rows == nil || cfg.Name == nil || cfg.Kept == nil || cfg.Nodes == nil || cfg.Now == nil {
		return nil, errors.New("objstore/move: a mover needs the record, the rows, the names, the stores, the nodes and a clock")
	}
	return &Mover{cfg: cfg}, nil
}

// Look does what comes next for the files to be in wish, and says how far they are. Without names the stores that somebody
// gave up ([Look.Without]).
//
// A PASS GOES ON WHEN THIS RETURNS, until it is over, ctx ends, or a later look finds that the record is another one by then.
// No step waits for it: what it copied stays, and the next one goes on from there. One goroutine looks, and ends it with
// [Mover.End] once it looks no more.
func (m *Mover) Look(ctx context.Context, wish coord.ObjectBackend, without ...string) (Progress, error) {
	record, found, err := m.cfg.Records.ObjectBackends(ctx)
	switch {
	case err != nil:
		return Progress{}, fmt.Errorf("objstore/move: read where the company's files are: %w", err)
	case !found:
		return Progress{}, errors.New("objstore/move: the fleet has no record of where the company's files are")
	}
	m.leave(record.Version)
	nodes, err := m.cfg.Nodes(ctx)
	if err != nil {
		return Progress{}, fmt.Errorf("objstore/move: read which nodes run: %w", err)
	}
	m.mu.Lock()
	passed := m.passed
	m.mu.Unlock()
	step, err := Next(Look{Record: record, Wish: wish, Without: without, Name: m.cfg.Name, Nodes: nodes, Passed: passed, Now: m.cfg.Now()})
	if err != nil {
		return Progress{}, err
	}
	at := Progress{Step: step, Record: record, Report: m.report(record.Version)}
	if step.Write != nil {
		// ANOTHER'S WRITE THAT CAME FIRST is no failure: the next look goes by it.
		if _, _, err = m.cfg.Records.SetObjectBackends(ctx, *step.Write); err != nil {
			return at, fmt.Errorf("objstore/move: write where the company's files are: %w", err)
		}
		return at, nil
	}
	if step.Pass {
		at.Waits = cmp.Or(at.Waits, m.begin(ctx, record.Version))
	}
	return at, nil
}

// begin has a pass under way at version, unless there is one, or this node doesn't go by that record yet. It says what this
// node lacks for one, "" for nothing.
//
// NONE BEGINS WHILE THIS NODE DOESN'T REACH EACH STORE: it would fail, and the next one come [Again] later, where the store
// may be open in a second.
func (m *Mover) begin(ctx context.Context, version uint64) (lacks string) {
	kept := m.cfg.Kept()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.passes != nil || kept.Version != version {
		return ""
	}
	opts := Options{To: kept.In.Backend, Rows: m.cfg.Rows}
	for _, p := range append([]objstore.Place{kept.In}, kept.Also...) {
		if p.Shut != nil {
			return fmt.Sprintf("the files can't be copied yet (%s): %v", p.Name, p.Shut)
		}
	}
	for _, p := range kept.Also {
		opts.From = append(opts.From, p.Backend)
	}
	ctx, end := context.WithCancel(ctx)
	one := &passes{version: version, end: end}
	opts.Seen = func(r Report) {
		m.mu.Lock()
		one.report = r
		m.mu.Unlock()
	}
	m.passes = one
	m.under.Go(func() {
		defer end()
		report, err := Run(ctx, opts)
		m.mu.Lock()
		m.passes = nil
		ended := ctx.Err() != nil
		if !ended {
			m.passed = &Passed{Version: version, Report: report, Err: err, Ended: m.cfg.Now()}
		}
		m.mu.Unlock()
		if !ended && m.cfg.Changed != nil {
			m.cfg.Changed()
		}
	})
	return ""
}

// report is what the pass at version found.
func (m *Mover) report(version uint64) *Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.passes != nil && m.passes.version == version:
		r := m.passes.report
		return &r
	case m.passed != nil && m.passed.Version == version:
		return &m.passed.Report
	}
	return nil
}

// leave ends a pass that began at another version than the record's.
func (m *Mover) leave(version uint64) {
	m.mu.Lock()
	other := m.passes != nil && m.passes.version != version
	m.mu.Unlock()
	if other {
		m.End()
	}
}

// End ends the pass that is under way, and returns once it has.
func (m *Mover) End() {
	m.mu.Lock()
	one := m.passes
	m.mu.Unlock()
	if one != nil {
		one.end()
	}
	m.under.Wait()
}
