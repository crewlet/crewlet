package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/provenance"
)

// errUnreachable is what a case's store answers while it cannot be read.
var errUnreachable = errors.New("the case's store cannot be reached")

// store is a coordination store's control class as a case drives it: the
// memory twin, whose reads a case can fail or hold (a held read takes the
// lease as it stands when asked, and answers once let go), whose ends it can
// fail, hold (a held end is written once let go), have lose their answers
// once written, or have answer only once let go, whose watch it can end, keep
// down or have end as it begins, and whose writes it can keep from the watch.
type store struct {
	*memory.Backend
	mu          sync.Mutex
	failing     bool
	holding     chan struct{}
	endsFailing bool
	endsHolding chan struct{}
	endsLost    bool
	answering   chan struct{}
	deaf        bool
	down        bool
	brief       bool
	reads       map[uuid.UUID]int
	watched     []time.Time
	stopping    context.CancelFunc
}

func newStore() *store { return &store{Backend: memory.New(), reads: map[uuid.UUID]int{}} }

func (s *store) BrowserControl(ctx context.Context, launch uuid.UUID) (coord.BrowserControl, bool, error) {
	s.mu.Lock()
	s.reads[launch]++
	failing, holding := s.failing, s.holding
	s.mu.Unlock()
	control, found, err := s.Backend.BrowserControl(ctx, launch)
	if holding != nil {
		select {
		case <-holding:
		case <-ctx.Done():
			return coord.BrowserControl{}, false, ctx.Err()
		}
	}
	if failing {
		return coord.BrowserControl{}, false, errUnreachable
	}
	return control, found, err
}

func (s *store) EndBrowserControl(ctx context.Context, launch uuid.UUID, owner coord.BrowserControlOwner,
	epoch int64, by coord.BrowserControlEnd) (coord.BrowserControl, bool, error) {
	s.mu.Lock()
	failing, holding, lost, answering := s.endsFailing, s.endsHolding, s.endsLost, s.answering
	s.mu.Unlock()
	if holding != nil {
		select {
		case <-holding:
		case <-ctx.Done():
			return coord.BrowserControl{}, false, ctx.Err()
		}
	}
	if failing {
		return coord.BrowserControl{}, false, errUnreachable
	}
	control, ended, err := s.Backend.EndBrowserControl(ctx, launch, owner, epoch, by)
	if answering != nil {
		select {
		case <-answering:
		case <-ctx.Done():
			return coord.BrowserControl{}, false, ctx.Err()
		}
	}
	if lost {
		return coord.BrowserControl{}, false, errUnreachable
	}
	return control, ended, err
}

func (s *store) WatchBrowserControls(ctx context.Context) (<-chan coord.BrowserControlWrite, error) {
	s.mu.Lock()
	s.watched = append(s.watched, time.Now())
	if s.down {
		s.mu.Unlock()
		return nil, errUnreachable
	}
	if s.brief {
		s.mu.Unlock()
		ended := make(chan coord.BrowserControlWrite)
		close(ended)
		return ended, nil
	}
	watching, sever := context.WithCancel(ctx)
	s.stopping = sever
	s.mu.Unlock()
	writes, err := s.Backend.WatchBrowserControls(watching)
	if err != nil {
		sever()
		return nil, err
	}
	out := make(chan coord.BrowserControlWrite)
	go func() {
		defer close(out)
		defer sever()
		for w := range writes {
			if s.isDeaf() {
				continue
			}
			select {
			case out <- w:
			case <-watching.Done():
				return
			}
		}
	}()
	return out, nil
}

func (s *store) isDeaf() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deaf
}

// fail has every read from now answer unknown, or answer again.
func (s *store) fail(failing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing = failing
}

// hold has every read from now wait to answer until release.
func (s *store) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holding = make(chan struct{})
}

// release answers every read held, and holds none from now.
func (s *store) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.holding)
	s.holding = nil
}

// failEnds has every end from now answer unknown, writing nothing, or answer
// again.
func (s *store) failEnds(failing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endsFailing = failing
}

// holdEnds has every end from now wait to be written until releaseEnds.
func (s *store) holdEnds() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endsHolding = make(chan struct{})
}

// releaseEnds writes every end held, and holds none from now.
func (s *store) releaseEnds() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.endsHolding)
	s.endsHolding = nil
}

// loseEnds has every end from now be written and answer unknown, its answer
// lost, or answer again.
func (s *store) loseEnds(lost bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endsLost = lost
}

// holdAnswers has every end from now be written and wait to answer until
// releaseAnswers.
func (s *store) holdAnswers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answering = make(chan struct{})
}

// releaseAnswers answers every end written and held, and holds none from now.
func (s *store) releaseAnswers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.answering)
	s.answering = nil
}

// deafen has the watch hear no write made from now.
func (s *store) deafen() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deaf = true
}

// endWatch ends the watch running and refuses every one begun until up.
func (s *store) endWatch() {
	s.mu.Lock()
	s.down = true
	s.mu.Unlock()
	s.sever()
}

// sever ends the watch running, the next free to begin.
func (s *store) sever() {
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping != nil {
		stopping()
	}
}

// up lets watches begin again.
func (s *store) up() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = false
}

// briefly has every watch begun from now end as it begins, or last again.
func (s *store) briefly(brief bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.brief = brief
}

// readsOf is how many reads of launch's lease were asked.
func (s *store) readsOf(launch uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[launch]
}

// watchesBegun is how many watches of the class were asked for.
func (s *store) watchesBegun() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.watched)
}

// watchedFrom is when each watch of the class was asked for, from the from-th.
func (s *store) watchedFrom(from int) []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.watched[from:])
}

// following is how many jobs of each launch c's watch wakes.
func following(c *Controls) map[uuid.UUID]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := map[uuid.UUID]int{}
	for launch, jobs := range c.jobs {
		n[launch] = len(jobs)
	}
	return n
}

// logsOf is every line the process logs at info and above for the rest of t,
// which must not run in parallel: the logger is the process's.
func logsOf(t *testing.T) *logged {
	t.Helper()
	l := &logged{}
	logging.Configure(slog.LevelInfo, logging.FormatText, l)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	return l
}

// logged is what a case's process logged, written from any goroutine.
type logged struct {
	mu    sync.Mutex
	lines strings.Builder
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

// count is how many lines name event.
func (l *logged) count(event string) int {
	return strings.Count(l.String(), "msg="+event+" ")
}

// controlsOn is a node's controls over s, its watch begun, closed as t ends.
func controlsOn(t *testing.T, s Class) *Controls {
	t.Helper()
	c, _ := controlsBooked(t, s)
	return c
}

// controlsBooked is controlsOn with the book it traces each hold in.
func controlsBooked(t *testing.T, s Class) (*Controls, *book) {
	t.Helper()
	b := &book{}
	c, err := NewControls(t.Context(), s, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.WithoutCancel(t.Context())) })
	return c, b
}

// book is a node's hold book as a case reads it: every hold its controls put
// on a run's record, opened or ended, and every hold traced, each in the
// order its controls handed them; refusing the next refused record writes.
type book struct {
	mu      sync.Mutex
	held    []Held
	kept    []entry
	refused int
}

// entry is one write of a hold to its run's record: opened, or ended.
type entry struct {
	ended bool
	held  Held
}

func (b *book) Opened(_ context.Context, h Held) error { return b.keep(false, h) }

func (b *book) Ended(_ context.Context, h Held) error { return b.keep(true, h) }

// keep takes one record write, unless the book refuses it.
func (b *book) keep(ended bool, h Held) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refused > 0 {
		b.refused--
		return errors.New("the record could not be written")
	}
	b.kept = append(b.kept, entry{ended: ended, held: h})
	return nil
}

// refuse has the book refuse the next n record writes.
func (b *book) refuse(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refused = n
}

// recorded is every record write the book took so far.
func (b *book) recorded() []entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.kept)
}

func (b *book) Published(_ context.Context, h Held) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held = append(b.held, h)
	return nil
}

// traced is every hold the book was handed so far.
func (b *book) traced() []Held {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.held)
}

// opened is a job's control with its hub's wakes counted.
type opened struct {
	*Job
	wakes atomic.Int32
}

// open is a job of launch on c, closed as t ends as one whose seat left.
func open(t *testing.T, c *Controls, launch uuid.UUID) *opened {
	t.Helper()
	j, err := c.Open(JobOptions{Launch: launch, Turn: "run-1", Seat: "dev", Boundary: provenance.NewBoundary()})
	if err != nil {
		t.Fatal(err)
	}
	o := &opened{Job: j}
	j.Attach(func() { o.wakes.Add(1) })
	t.Cleanup(func() { j.Close(false) })
	return o
}

// holdOf is the hold j's poll answer carries, nil for none; t fails on an
// answer that is no hold at all.
func holdOf(t *testing.T, j *opened) *browser.Hold {
	t.Helper()
	p, err := j.Poll(0, browser.MaxPollAnswerBytes)
	if err != nil {
		t.Fatalf("the job's poll answers %v, want what it read", err)
	}
	return p.Hold
}

// take has a person take launch's browser on s as holder, as a node serving
// them would, answering their owner and the tenure's epoch.
func take(t *testing.T, s *store, launch uuid.UUID, holder string) (coord.BrowserControlOwner, int64) {
	t.Helper()
	owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	control, taken, err := s.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: launch,
		Turn: uuid.New(), Seat: uuid.New(), Owner: owner, Holder: coord.BrowserControlHolder{Seat: holder}},
		coord.BrowserControlTTL)
	if err != nil || taken != coord.ControlTaken || control.Current == nil {
		t.Fatalf("take launch %s's browser: %v, %v", launch, taken, err)
	}
	return owner, control.Current.Epoch
}

// renewEvery renews owner's tenure of launch at epoch every third of a TTL
// for d, as their panel would, from now, on the bubble's clock.
//
//fixedwait:bubble
func renewEvery(t *testing.T, s *store, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64,
	d time.Duration) {
	t.Helper()
	const every = coord.BrowserControlTTL / 3
	for spent := every; spent <= d; spent += every {
		time.Sleep(every)
		renew(t, s, launch, owner, epoch)
	}
}

// renew renews owner's tenure of launch at epoch, as their panel would.
func renew(t *testing.T, s *store, launch uuid.UUID, owner coord.BrowserControlOwner, epoch int64) {
	t.Helper()
	if _, ok, err := s.RenewBrowserControl(t.Context(), launch, owner, epoch,
		coord.BrowserControlTTL); err != nil || !ok {
		t.Fatalf("renew launch %s's browser at epoch %d: %v, %v", launch, epoch, ok, err)
	}
}

// tenureOf is launch's tenure at epoch as s holds it.
func tenureOf(t *testing.T, s *store, launch uuid.UUID, epoch int64) coord.BrowserControlTenure {
	t.Helper()
	control, found, err := s.Backend.BrowserControl(t.Context(), launch)
	if err != nil || !found {
		t.Fatalf("read launch %s's browser control: %v, %v", launch, found, err)
	}
	tenure, ok := control.Of(epoch)
	if !ok {
		t.Fatalf("launch %s's record carries no epoch %d", launch, epoch)
	}
	return tenure
}
