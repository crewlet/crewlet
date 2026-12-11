package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/redact"
)

// The host's side of the live view (docs/concepts/code-sandbox.md, "Watching
// a run live"): ONE [LiveReading] per watched launch, read from the box at
// most once per [LiveReuse] however many watch, each answer the slice of it
// the asker's cursor lacks.
//
// The text is APPEND-ONLY (a line settles only once no later write can change
// its redaction: [github.com/crewlet/crewlet/internal/redact.Settled]), so an
// offset names one byte for the reading's life. Anything else is a RESET of the
// last [MaxRunTextBytes] in whole lines, never a splice: the EPOCH names the
// origin, the OFFSET how far the viewer holds, the DIGEST the window ending
// there (catching a build that derives other text). A box is read on its host
// whoever holds the seat, so a move of the seat continues the same reading.

// LiveReading is one live reading of one job's account of itself, advanced a
// read at a time by the node that hosts the run's box — what [Runner.Follow]
// begins — and the CHECKPOINT the job's collection goes on from
// ([RunHandle.Reading]). Neither method may be called while the other runs.
type LiveReading interface {
	// Read reads what the job has said since the last Read, from a box
	// attached for the purpose ([Provider.Attach]): nothing is written,
	// signalled or cleared in it.
	Read(ctx context.Context, box Sandbox) (LiveRead, error)
	// Advance reads on in the job's event stream for its collection alone,
	// as Read does and under the same share of time, showing nothing: what
	// it settles is the next Read's.
	Advance(ctx context.Context, box Sandbox) error
	// Held is the bytes the reading holds between its reads, measured off
	// what it holds, never a bound: what [LiveFeeds] charges it after each.
	Held() int64
}

// LiveRead is what one [LiveReading.Read] added.
type LiveRead struct {
	// Origin names the reading this read continues: its account, and where
	// in its stream it began. Text continues every earlier read of the same
	// Origin; another Origin begins anew. DETERMINISTIC, so two readings
	// of the same stream from the same place derive the same text.
	Origin string
	Source OutputSource
	// Text is the display text this read SETTLED: whole lines, redacted
	// over everything written before them, which no later write can
	// change.
	Text string
	// Skipped is how much text this read settled before Text that it does
	// not carry: past what a host keeps of a reading ([LiveHoldBytes]), so
	// offsets still count every settled byte.
	Skipped int64
	// Behind is how many bytes of the account's stream the reading has not
	// read yet: nonzero while it catches up, a read stopping on time.
	Behind int64
	// Held is how many bytes are written but not settled yet — a line not
	// finished, a private key whose END may still come, a password whose
	// value is on a later line.
	Held int
	// Finished is whether the job has written its done marker: the wrapper
	// returned, so the stream will not grow again, though a reading still
	// Behind it has more of it to show.
	Finished bool
	// AsOf is when the box was read.
	AsOf time.Time
}

// LiveReuse is how long one read of a box answers everybody watching it.
// Below the dashboard's three-second poll (chained after each answer), so one
// viewer is read fresh every poll while any number cost one read per two
// seconds. A gate holds it to the dashboard's interval (client_gate_test.go).
const LiveReuse = 2 * time.Second

// liveRefreshBudget bounds one read of a box. The read is the reading's, not a
// request's: a request waits only its own budget, and an abandoned one leaves
// the read to finish for the next. The completion poll's interval: a box slower
// than that is not answering, and a viewer is better told so on the next poll
// than kept waiting a minute on the poll's own bound ([pollBound]).
const liveRefreshBudget = DefaultPollInterval

// liveIdle is how long the text of a reading nobody asks about is kept apart
// from what its run's collection needs: ten dashboard polls, so a viewer who
// looked away returns to the same text and one who left soon costs nothing
// past the reading itself ([LiveFeeds.sweep]).
const liveIdle = 30 * time.Second

// liveSweep is how often idle readings are looked for: a third of [liveIdle],
// so a reading's text is let go between liveIdle and four thirds of it after
// its last request; a finer sweep walks every reading more often for a few
// seconds of memory.
const liveSweep = liveIdle / 3

// readingIdlePolls is how many of its waiter's polls a reading neither viewed
// nor advanced is kept for: its run is no longer this node's to poll (its
// seat moved, or the node restarted it elsewhere), and the sweep is all that
// ends it then. Four, so a slow pass or two never costs a collection its
// checkpoint.
const readingIdlePolls = 4

// LiveHoldBytes is how much of a reading's settled text the host keeps: twice what
// a viewer holds, since a viewer up to [MaxRunTextBytes] behind is answered
// from it and its digest covers the [MaxRunTextBytes] before its offset.
const LiveHoldBytes = 2 * MaxRunTextBytes

// LiveFeeds is one node's live readings, keyed by the launch they read: ONE
// per running run its waiter polls, from its first poll, and the CHECKPOINT
// its collection takes ([LiveFeeds.Take]); one a viewer asks about is made
// then too.
//
// A POOL OF BYTES, CHARGED WHAT EACH READING HOLDS: after every read, a
// reading is charged what it then holds ([LiveReading.Held]) and the text the
// host keeps of it, and the pool is fitted to its budget
// ([LiveFeedsOptions.Budget]): the readings least recently advanced are let go
// until it fits, and one that alone holds past the budget is let go itself,
// so the pool never stands over it. A reading let go costs only a re-read: its
// collection reads its event stream from the first byte.
type LiveFeeds struct {
	manager func() *Manager
	now     func() time.Time
	budget  func() int64
	idle    time.Duration
	meter   ReadingMeter
	// base bounds every read and the sweep; it ends when the node does, or
	// at Stop.
	base context.Context
	end  context.CancelFunc
	// swept is closed once the sweep has returned.
	swept chan struct{}
	// sets are the stage buffers every reading's reads redact through
	// ([LiveFeedsOptions.Sets]).
	sets func() *redact.StageBuffers

	mu    sync.Mutex
	feeds map[feedKey]*liveFeed
	// charged is what the kept readings were charged, summed
	// ([liveFeed.charged]); dropped how many readings the budget let go of
	// since the node started.
	charged int64
	dropped int
}

type feedKey struct{ turn, launch string }

// LiveFeedsOptions configures [NewLiveFeeds].
type LiveFeedsOptions struct {
	// Manager is this node's sandbox manager, resolved per read because an
	// apply swaps it; nil, or a nil answer, is a node with no sandbox
	// backend.
	Manager func() *Manager
	// Now is the clock; nil is the wall clock.
	Now func() time.Time
	// Sets are the node's sets of a redaction stream's stage buffers
	// ([redact.StageBuffers]), resolved per reading because the engine sizes
	// them with its memory lines, after the readings are built: each read
	// redacts through one, and one past them waits for a set within its
	// read's budget, in the order they came. As many as
	// internal/nodebudget's Lines.LiveAdvances, which the node's budget
	// counts a set for each of. Nil, or a nil answer, is a node not yet
	// sized, which has launched no run: its reads are unanswered until it is.
	Sets func() *redact.StageBuffers
	// Budget is the most bytes the readings may be charged at once, asked
	// at each charge (internal/nodebudget sizes it with the node's memory
	// lines, which the node takes after its readings begin); nil charges
	// against no budget, for a node with no memory lines (a test's).
	Budget func() int64
	// PollInterval is the waiter's cadence, which the sweep reads a reading's
	// run as no longer polled by ([readingIdlePolls]); zero is
	// [DefaultPollInterval].
	PollInterval time.Duration
	// Meter is told of each reading the bound lets go; nil tells nobody.
	Meter ReadingMeter
}

// ReadingMeter is told of each reading the node's budget let go
// ([LiveFeedsOptions.Budget]), whose run's collection then reads its event
// stream from the first byte.
type ReadingMeter interface {
	ReadingDropped()
}

// NewLiveFeeds builds a node's readings and starts their sweep, every read of
// which ends with ctx — and the sweep with it, or at [LiveFeeds.Stop].
func NewLiveFeeds(ctx context.Context, opts LiveFeedsOptions) *LiveFeeds {
	return startLiveFeeds(ctx, opts, nil)
}

// startLiveFeeds is [NewLiveFeeds] with the sweep's tick: every [liveSweep]
// when ticks is nil, or whenever a test sends one.
func startLiveFeeds(ctx context.Context, opts LiveFeedsOptions, ticks <-chan time.Time) *LiveFeeds {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	base, end := context.WithCancel(ctx)
	fs := &LiveFeeds{
		manager: opts.Manager, now: now, budget: opts.Budget, meter: opts.Meter,
		idle: readingIdlePolls * cmp.Or(opts.PollInterval, DefaultPollInterval), base: base, end: end,
		swept: make(chan struct{}), feeds: map[feedKey]*liveFeed{},
		sets: opts.Sets,
	}
	go fs.sweep(ticks)
	return fs
}

// sweep lets go, on every tick, of what nobody needs any more, until the
// readings end ([LiveFeeds.dropIdle]).
func (fs *LiveFeeds) sweep(ticks <-chan time.Time) {
	defer close(fs.swept)
	if ticks == nil {
		ticker := time.NewTicker(liveSweep)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-fs.base.Done():
			return
		case <-ticks:
			fs.dropIdle()
		}
	}
}

// dropIdle lets go of the text of every reading nobody asked about for longer
// than [liveIdle] ([liveFeed.unview]), and of every reading neither asked
// about nor advanced for [readingIdlePolls] of its waiter's polls.
func (fs *LiveFeeds) dropIdle() {
	now := fs.now()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for key, feed := range fs.feeds {
		viewed, advanced := feed.times()
		if now.Sub(viewed) > liveIdle {
			feed.unview()
		}
		if now.Sub(viewed) > fs.idle && now.Sub(advanced) > fs.idle {
			fs.let(key)
		}
	}
}

// Stop ends every reading, every read in flight and the sweep, and waits for
// the sweep to return — for a node that stops answering before its context
// ends. Safe to call more than once.
//
// A read runs under the node's context, not a request's, since it outlives the
// request that started it ([liveFeed.current]); a request after Stop gets the
// read's own failure rather than reading a box this node is letting go of.
func (fs *LiveFeeds) Stop() {
	fs.end()
	<-fs.swept
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for key := range fs.feeds {
		fs.let(key)
	}
}

// Forget drops a launch's reading: it stopped running, or ended without a
// collection on this node, so nobody can ask about it or collect from it
// again.
func (fs *LiveFeeds) Forget(turnID, launchID string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.let(feedKey{turnID, launchID})
}

// Advance has a running launch's reading read on in its event stream for its
// collection, made at its first poll: once its last read is [LiveReuse] old,
// in the background and under the reading's own budget, since the poll that
// asks is its box's keepalive and waits for none of it.
func (fs *LiveFeeds) Advance(run PendingRun) {
	fs.feed(run, false).advance()
}

// Take hands a launch's reading to its collection, MOVED: it is no longer
// this node's, a read in flight is ended and waited for, and nil where there
// is none ([RunHandle.Reading]).
func (fs *LiveFeeds) Take(run PendingRun) LiveReading {
	key := feedKey{run.TurnID, run.LaunchID}
	fs.mu.Lock()
	feed, ok := fs.feeds[key]
	fs.let(key)
	fs.mu.Unlock()
	if !ok {
		return nil
	}
	return feed.handOver()
}

// ReadingTaker is a node's readings of its runs as a collection takes them
// ([CoordinatorOptions.Readings]).
type ReadingTaker interface {
	Take(run PendingRun) LiveReading
}

// takeReading is the run's reading for its collection here, nil where the
// node keeps none ([LiveFeeds.Take]).
func (c *Coordinator) takeReading(run PendingRun) LiveReading {
	if c.readings == nil {
		return nil
	}
	return c.readings.Take(run)
}

// Answer is what this node says about one running launch it owns, to one
// request: what the asker's cursor lacks, or a reset (the zero cursor's
// answer included).
//
// It waits for the reading until ctx ends (the caller sets it from the asker's
// budget), then answers with the last read, stamped with when it was taken; a
// reading that has read nothing by then is an error saying so.
func (fs *LiveFeeds) Answer(ctx context.Context, run PendingRun, cursor TailCursor) (Output, error) {
	feed := fs.feed(run, true)
	snap, err := feed.current(ctx)
	if err != nil {
		return Output{}, err
	}
	return snap.cursored(cursor), nil
}

// feed is the reading of one launch, made on its first poll or request and
// kept until its collection takes it, the run stops ([LiveFeeds.sweep]) or the
// budget lets it go ([LiveFeeds.charge]).
func (fs *LiveFeeds) feed(run PendingRun, viewed bool) *liveFeed {
	now := fs.now()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	key := feedKey{run.TurnID, run.LaunchID}
	feed, ok := fs.feeds[key]
	if !ok {
		ctx, cancel := context.WithCancel(fs.base)
		feed = &liveFeed{feeds: fs, run: run, ctx: ctx, cancel: cancel, advanced: now}
		// NOT KEPT once the readings have ended: its read fails on the
		// ended context, and with the sweep gone nothing would let it go.
		if fs.base.Err() == nil {
			fs.feeds[key] = feed
		}
	}
	feed.touch(now, viewed)
	return feed
}

// let stops the reading of key and forgets it and its charge, if kept; the
// caller holds mu.
func (fs *LiveFeeds) let(key feedKey) {
	feed, ok := fs.feeds[key]
	if !ok {
		return
	}
	feed.stop()
	fs.charged -= feed.charged
	delete(fs.feeds, key)
}

// charge charges feed, after a read, what it now holds, and fits the pool to
// its budget: a reading that alone holds past it is let go itself, else the
// others least recently advanced until the pool fits. Nothing where the feed
// is no longer kept (taken, swept or let go while it read).
func (fs *LiveFeeds) charge(feed *liveFeed, held int64) {
	key := feedKey{feed.run.TurnID, feed.run.LaunchID}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.feeds[key] != feed {
		return
	}
	fs.charged += held - feed.charged
	feed.charged = held
	if fs.budget == nil {
		return
	}
	budget := fs.budget()
	if held > budget {
		fs.drop(key, budget, "it alone holds past the budget")
		return
	}
	// Feed fits alone, so the others, charged, hold the rest of the sum; one
	// charged nothing yet would free nothing.
	for fs.charged > budget {
		var oldest feedKey
		var at time.Time
		found := false
		for k, f := range fs.feeds {
			if _, advanced := f.times(); k != key && f.charged > 0 && (!found || advanced.Before(at)) {
				oldest, at, found = k, advanced, true
			}
		}
		if !found {
			return
		}
		fs.drop(oldest, budget, "it was advanced least recently")
	}
}

// drop lets go of the reading of key for the budget, counted and said: its
// collection reads from the first byte. The caller holds mu.
func (fs *LiveFeeds) drop(key feedKey, budget int64, why string) {
	held := fs.feeds[key].charged
	fs.let(key)
	fs.dropped++
	if fs.meter != nil {
		fs.meter.ReadingDropped()
	}
	log.InfoContext(fs.base, "sandbox_reading_dropped", "turn_id", key.turn, "launch_id", key.launch,
		"held_bytes", held, "kept", len(fs.feeds), "charged_bytes", fs.charged, "budget_bytes", budget,
		"dropped", fs.dropped, "detail", "the node's readings of its runs hold no more than the budget its "+
			"memory lines size, and this one was let go because "+why+", so its collection reads the run's "+
			"event stream from its first byte")
}

// liveFeed is one launch's reading and everything it has settled.
type liveFeed struct {
	feeds  *LiveFeeds
	run    PendingRun
	ctx    context.Context
	cancel context.CancelFunc

	// charged is what [LiveFeeds.charge] last charged it, under the feeds'
	// mu, not this one's.
	charged int64

	mu sync.Mutex
	// viewed is when somebody last asked about it, advanced when it last
	// began a read of its box: the budget drops the least recently advanced.
	viewed, advanced time.Time
	reading          LiveReading
	// inflight is closed when the read in flight ends, nil while none is;
	// taken is whether its collection took the reading, which no read uses
	// after.
	inflight chan struct{}
	taken    bool
	// readAt is when the last attempt ended, landed or not, and shownAt when
	// a viewer's last landed, if shown: what [LiveReuse] is measured from, so
	// a box that fails is not asked again by every request either.
	readAt, shownAt time.Time
	shown           bool
	snap            liveSnapshot
	// err is the last attempt's failure, answered until another lands.
	err error
}

func (f *liveFeed) stop() { f.cancel() }

func (f *liveFeed) touch(now time.Time, viewed bool) {
	if viewed {
		f.mu.Lock()
		f.viewed = now
		f.mu.Unlock()
	}
}

func (f *liveFeed) times() (viewed, advanced time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.viewed, f.advanced
}

// unview lets go of the text kept for viewers, past the offset it reached, so
// a viewer who returns is answered from the next read on.
func (f *liveFeed) unview() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap.unview()
}

// handOver is the reading once no read is in flight: the feed is stopped, so
// a read in flight ends at its next look at its context, and none begins.
func (f *liveFeed) handOver() LiveReading {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.inflight != nil {
		wait := f.inflight
		f.mu.Unlock()
		<-wait
		f.mu.Lock()
	}
	f.taken = true
	return f.reading
}

// advance starts a read for the run's collection where none is in flight and
// the last is [LiveReuse] old.
func (f *liveFeed) advance() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inflight != nil || !f.readAt.IsZero() && f.feeds.now().Sub(f.readAt) < LiveReuse {
		return
	}
	f.start(false)
}

// start begins a read of the box, a viewer's or only the collection's; the
// caller holds mu.
func (f *liveFeed) start(viewed bool) {
	done := make(chan struct{})
	f.inflight, f.advanced = done, f.feeds.now()
	go f.refresh(done, viewed)
}

// current is the reading as of no more than [LiveReuse] ago, read now if it is
// older — once, for every request that wants it — and waited for until ctx
// ends, after which the last read stands. A read for the collection alone in
// flight is waited for, then a viewer's begun.
func (f *liveFeed) current(ctx context.Context) (liveSnapshot, error) {
	for {
		f.mu.Lock()
		now := f.feeds.now()
		switch {
		case f.err != nil && now.Sub(f.readAt) < LiveReuse:
			err := f.err
			f.mu.Unlock()
			return liveSnapshot{}, err
		case f.shown && f.err == nil && now.Sub(f.shownAt) < LiveReuse:
			snap := f.snap
			f.mu.Unlock()
			return snap, nil
		case f.inflight == nil:
			//nolint:contextcheck // The read is the READING's, not this request's: it runs under the reading's own context and budget so an abandoned request leaves it to finish for the next.
			f.start(true)
		}
		wait := f.inflight
		f.mu.Unlock()

		select {
		case <-wait:
		case <-ctx.Done():
			return f.last(ctx)
		}
	}
}

// last is what a request answers whose wait ended before the read did: the
// last read that landed.
func (f *liveFeed) last(ctx context.Context) (liveSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.shown && f.err == nil:
		return f.snap, nil
	case f.err != nil:
		return liveSnapshot{}, f.err
	}
	// The box has not answered in this request's time: the read goes on,
	// and the next request is answered from what it finds.
	return liveSnapshot{}, unanswered(ctx, fmt.Errorf("sandbox: reading the box of run %s "+
		"took longer than this request could wait; it goes on, and the next request reads "+
		"what it found: %w", f.run.TurnID, ctx.Err()))
}

// refresh reads the box once, under the reading's own budget rather than any
// request's: a viewer's read, or one for the collection alone, whose text
// waits in the reading for the next viewer's. A read that lands charges the
// feed what the reading and the host's text then hold ([LiveFeeds.charge]),
// measured while the read is still in flight, so no take or read is in it.
func (f *liveFeed) refresh(done chan struct{}, viewed bool) {
	ctx, cancel := context.WithTimeout(f.ctx, liveRefreshBudget)
	defer cancel()
	read, err := f.readBox(ctx, viewed)
	var held int64
	if err == nil {
		held = f.reading.Held()
	}

	f.mu.Lock()
	f.readAt = f.feeds.now()
	f.err = err
	if err == nil && viewed {
		f.shown, f.shownAt = true, f.readAt
		f.snap.apply(read)
	}
	held += int64(len(f.snap.text))
	f.mu.Unlock()
	if err == nil {
		f.feeds.charge(f, held)
	}
	f.mu.Lock()
	f.inflight = nil
	close(done)
	f.mu.Unlock()
}

// readBox attaches to the run's box — never resuming it — and advances the
// reading from it: a viewer's read, or the event stream alone, which answers
// nothing.
func (f *liveFeed) readBox(ctx context.Context, viewed bool) (LiveRead, error) {
	// A reading that ended (the node stopped, or the launch was let go)
	// reads nothing, whatever a backend would make of a dead context. A WAIT
	// CLEARS IT ([ErrTailUnanswered]): the node's seats go elsewhere, or the
	// next request reads that the launch stopped.
	if err := ctx.Err(); err != nil {
		return LiveRead{}, fmt.Errorf("sandbox: the reading of run %s has ended: %w: %w",
			f.run.TurnID, ErrTailUnanswered, err)
	}
	var m *Manager
	if f.feeds.manager != nil {
		m = f.feeds.manager()
	}
	if m == nil {
		return LiveRead{}, errNoBackend()
	}
	var sets *redact.StageBuffers
	if f.feeds.sets != nil {
		sets = f.feeds.sets()
	}
	if sets == nil {
		return LiveRead{}, fmt.Errorf("sandbox: the reading of run %s waits for this node to size its "+
			"memory: %w", f.run.TurnID, ErrTailUnanswered)
	}
	run := f.run
	// ATTACHED, NEVER RECONNECTED: a read changes nothing, and Connect would
	// wake a box a collection paused just after the read took its running record.
	box, runner, err := m.Attach(ctx, Placement(run.Placement), run.SandboxID, run.Harness)
	if err != nil {
		return LiveRead{}, fmt.Errorf("sandbox: reach the box of run %s: %w", run.TurnID, err)
	}
	f.mu.Lock()
	if f.taken {
		f.mu.Unlock()
		return LiveRead{}, fmt.Errorf("sandbox: the reading of run %s went to its collection: %w",
			run.TurnID, ErrTailUnanswered)
	}
	if f.reading == nil {
		f.reading = runner.Follow(run.Handle(), sets)
	}
	reading := f.reading
	f.mu.Unlock()
	var read LiveRead
	if viewed {
		read, err = reading.Read(ctx, box)
	} else {
		err = reading.Advance(ctx, box)
	}
	if err != nil {
		return LiveRead{}, fmt.Errorf("sandbox: read the box of run %s: %w", run.TurnID, err)
	}
	if read.AsOf.IsZero() {
		read.AsOf = f.feeds.now()
	}
	read.AsOf = read.AsOf.UTC()
	if !read.Source.Valid() {
		read.Source = SourceNone
	}
	return read, nil
}

// liveSnapshot is what a reading has settled, as the host keeps it.
type liveSnapshot struct {
	origin string
	source OutputSource
	behind int64
	held   int
	done   bool
	asOf   time.Time

	// end is how many bytes this origin has settled, and text the last of
	// them — at least [LiveHoldBytes] of them, starting on a line — from base.
	end  int64
	base int64
	text string
}

// apply adds one read to the snapshot, starting over where its origin moved.
func (s *liveSnapshot) apply(read LiveRead) {
	if read.Origin != s.origin {
		*s = liveSnapshot{origin: read.Origin}
	}
	s.source, s.behind, s.held, s.done, s.asOf = read.Source, read.Behind, read.Held, read.Finished, read.AsOf
	if read.Skipped > 0 {
		// What the host would have trimmed anyway: kept from a line on.
		text := read.Text
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
		skipped := read.Skipped + int64(len(read.Text)-len(text))
		s.end += skipped
		s.base, s.text = s.end, ""
		read.Text = text
	}
	s.text += read.Text
	s.end += int64(len(read.Text))
	if len(s.text) > LiveHoldBytes+MaxRunTextBytes {
		// Trimmed in steps, not on every read.
		s.keep(LiveHoldBytes)
	}
}

// unview keeps of the text only what a reset answers ([MaxRunTextBytes]),
// for a viewer who returns, nobody having asked for [liveIdle].
func (s *liveSnapshot) unview() { s.keep(MaxRunTextBytes) }

// keep keeps at least the last n bytes of the text, cut on a line where there
// is one before them; a line longer than that is cut on a character, which a
// reset window marks as the part it is.
func (s *liveSnapshot) keep(n int) {
	if len(s.text) <= n {
		return
	}
	cut := len(s.text) - n
	if i := strings.LastIndexByte(s.text[:cut], '\n'); i >= 0 {
		cut = i + 1
	}
	for cut < len(s.text) && !utf8.RuneStart(s.text[cut]) {
		cut++
	}
	s.text = s.text[cut:]
	s.base += int64(cut)
}

// digestAt is the digest of the window a viewer holding through offset at
// holds: the [MaxRunTextBytes] before it, or everything before it where that
// is less. False where the host no longer keeps the whole window, and for an
// offset this reading never had — a cursor off the wire is a peer's claim,
// and nothing between there and here held it to a whole number.
func (s liveSnapshot) digestAt(at int64) (string, bool) {
	from := max(at-MaxRunTextBytes, 0)
	if at < 0 || at > s.end || from < s.base {
		return "", false
	}
	sum := sha256.Sum256([]byte(s.text[from-s.base : at-s.base]))
	return hex.EncodeToString(sum[:16]), true
}

// cursored answers a viewer holding through c: what it lacks, or a RESET.
// Both offsets are stated whichever it is — see [Output.Start].
func (s liveSnapshot) cursored(c TailCursor) Output {
	out := Output{
		Source: s.source, AsOf: s.asOf, Finished: s.done,
		Epoch: s.origin, End: s.end, Behind: s.behind, Held: s.held,
	}
	out.Digest, _ = s.digestAt(s.end)
	if digest, ok := s.digestAt(c.Offset); ok && c.Epoch == s.origin && c.Digest == digest &&
		s.end-c.Offset <= MaxRunTextBytes {
		out.Start = c.Offset
		out.Text = s.text[c.Offset-s.base:]
		return out
	}
	out.Reset = true
	text, at := KeepEnd(s.text, MaxRunTextBytes)
	start := s.base + int64(at)
	out.Text, out.Start = text, start
	out.Cut = start > 0
	return out
}
