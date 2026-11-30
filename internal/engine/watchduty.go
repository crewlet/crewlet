package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/cloudflare"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/expo"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/watch"
	"github.com/crewlet/crewlet/internal/watch/reads"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The watch duty runs each watch whose run has come (internal/watch). A fleet
// singleton held as the flow duty is ([Engine.liveDuty]), only while work
// pickup runs on Worklet: the pickup loop hands a woken item to its seat.

// watchDutyName is the duty's lease. Its TTL is three ticks, as the flow
// duty's: a holder that died is replaced within three minutes.
const (
	watchDutyName = "tracker-watch"
	watchDutyTTL  = 3 * watch.Interval
)

// watchStale is the duty's read level: a run decided from a copy a tick
// behind is made again the next tick, and each write lands once by its id.
var watchStale = statelog.Freshness{Level: statelog.ReadStale}

// watchDutyLoop is the duty's loop on this node.
type watchDutyLoop struct {
	engine *Engine
	lease  liveLease
	now    func() time.Time
	rand   *rand.Rand
	stop   context.CancelFunc
	done   chan struct{}
}

// startWatchDuty arms the duty on every node; each tick asks whether this
// node may hold it.
func (e *Engine) startWatchDuty(ctx context.Context) {
	if e.backends == nil {
		return
	}
	l := &watchDutyLoop{engine: e, lease: e.liveDuty(watchDutyName, watchDutyTTL), now: e.now,
		rand: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), done: make(chan struct{})}
	// DETACHED from the caller's context, as every long-running loop here is.
	loop, stop := context.WithCancel(context.WithoutCancel(ctx))
	l.stop = stop
	e.watchDuty = l
	go l.run(loop)
}

// stopWatchDuty ends the duty, waiting for a tick in flight.
func (e *Engine) stopWatchDuty() {
	if e.watchDuty == nil {
		return
	}
	e.watchDuty.stop()
	<-e.watchDuty.done
	e.watchDuty = nil
}

func (l *watchDutyLoop) run(ctx context.Context) {
	defer close(l.done)
	ticker := time.NewTicker(watch.Interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		l.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pass is one tick: hold the duty where this node may, then run the watches.
func (l *watchDutyLoop) pass(ctx context.Context) {
	tick, here := l.engine.watchTickHere(l.now, l.rand)
	was := l.lease.held
	held, err := l.lease.holds(ctx, here && l.engine.watchDutyLive())
	switch {
	case err != nil:
		log.WarnContext(ctx, "watch_duty_unclaimed", "error", err.Error())
		return
	case held && !was:
		log.InfoContext(ctx, "watch_duty_held", "detail", "this node serves the live projection, "+
			"holds the tracker and work pickup runs, so it runs the items' watches")
	case !held && was:
		log.InfoContext(ctx, "watch_duty_given_back", "detail", "this node no longer reads a live "+
			"posture or work pickup stopped, so a node that may takes the duty")
	}
	if !held {
		return
	}
	tick.reads = l.engine.watchRunReads()
	tally, swept, err := tick.run(ctx)
	if err != nil {
		log.WarnContext(ctx, "watch_duty_tick_failed", "error", err.Error())
	}
	log.DebugContext(ctx, "watch_duty_tick", "run", tally.Run, "changed", tally.Changed, "woke", tally.Woke,
		"ended", tally.Ended, "swept", swept)
}

// watchDutyLive reports whether this node may hold the duty: where the flow
// duty may (a live posture), while work pickup runs on Worklet.
func (e *Engine) watchDutyLive() bool {
	return livePostures{engine: e}.SeatPostures().Live && watchesPickedUp(e.Company())
}

// watchesPickedUp reports whether c's work pickup runs on Worklet, the gate
// [Engine.pickupPass] reads, so a woken item is handed to its seat.
func watchesPickedUp(c *Company) bool {
	return c != nil && c.Config != nil && c.Config.Scheduling.WorkPickup.Runs() &&
		c.Config.TrackerBackendFor() == config.TrackerWorklet
}

// watchTickHere is a tick over this node's own tracker but its reads, false
// where it holds none it may write, or no coordination store for the runs.
func (e *Engine) watchTickHere(now func() time.Time, rnd *rand.Rand) (watchTick, bool) {
	n, w := e.native.Load(), e.TrackerWriter()
	if n == nil || n.trackerReader == nil || w == nil || e.backends == nil || e.backends.Fleet == nil {
		return watchTick{}, false
	}
	return watchTick{reader: n.trackerReader, writer: w, runs: e.backends.Fleet, now: now, rand: rnd}, true
}

// ---- one tick ------------------------------------------------------------ //

// watchReader is what the duty reads of the tracker.
type watchReader interface {
	ActiveWatches(ctx context.Context, after string, limit int, fresh statelog.Freshness) ([]worklet.Watch, error)
	Task(ctx context.Context, idOrKey string, want worklet.DetailWants,
		fresh statelog.Freshness) (worklet.TaskDetail, error)
}

// watchWriter is what the duty writes to the tracker, as the engine itself.
type watchWriter interface {
	RecordWatch(ctx context.Context, opID string, rec worklet.WatchRecord) (worklet.WriteResult, error)
	UpdateTask(ctx context.Context, opID, id, project string, ifMatch uint64, patch worklet.TaskPatch,
		kind worklet.ChangeKind, notify *worklet.Notify) (worklet.WriteResult, error)
}

// watchTick is one tick's parts.
type watchTick struct {
	reader watchReader
	writer watchWriter
	runs   coord.WatchRuns
	reads  func(ctx context.Context, seat string) (reads.Reads, error)
	now    func() time.Time
	rand   *rand.Rand
}

// run is one pass of the duty, then the drop of every run kept for a watch
// that no longer runs: one stopped by a person never comes back to the duty.
func (t watchTick) run(ctx context.Context) (watch.Tally, int, error) {
	tracker := &watchTracker{reader: t.reader, writer: t.writer, now: t.now, listed: map[string]bool{}}
	d := watch.Duty{Watches: tracker, Schedule: watchSchedule{runs: t.runs},
		Check:   &watchEvaluator{reads: t.reads, now: t.now, held: map[string]seatReads{}},
		Limited: watchRateLimited, Now: t.now, Rand: t.rand}
	tally, err := d.Tick(ctx)
	if !tracker.whole {
		return tally, 0, err
	}
	swept, sweepErr := sweepWatchRuns(ctx, t.runs, tracker.listed)
	return tally, swept, errors.Join(err, sweepErr)
}

// sweepWatchRuns drops each run kept for a watch running does not name.
func sweepWatchRuns(ctx context.Context, runs coord.WatchRuns, running map[string]bool) (int, error) {
	kept, err := runs.WatchRuns(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: read the watches' runs: %w", err)
	}
	swept := 0
	var errs []error
	for id := range kept {
		if running[id] {
			continue
		}
		if err := runs.DeleteWatchRun(ctx, id); err != nil {
			errs = append(errs, err)
			continue
		}
		swept++
	}
	return swept, errors.Join(errs...)
}

// watchTracker is [watch.Watches] over the tracker, noting every watch it
// listed and whether the listing reached its end.
type watchTracker struct {
	reader watchReader
	writer watchWriter
	now    func() time.Time

	listed map[string]bool
	whole  bool
}

func (t *watchTracker) ActiveWatches(ctx context.Context, after string, limit int) ([]worklet.Watch, error) {
	page, err := t.reader.ActiveWatches(ctx, after, limit, watchStale)
	if err != nil {
		t.whole = false
		return nil, err
	}
	for _, w := range page {
		t.listed[w.ID] = true
	}
	t.whole = len(page) < limit
	return page, nil
}

// InProgress reports whether item is in progress, false where it is gone.
func (t *watchTracker) InProgress(ctx context.Context, item string) (bool, error) {
	d, err := t.reader.Task(ctx, item, worklet.DetailWants{}, watchStale)
	switch {
	case errors.Is(err, worklet.ErrNoTask):
		return false, nil
	case err != nil:
		return false, err
	}
	return d.Task.Status == worklet.StatusInProgress && !d.Task.Archived && d.Task.Removed == nil, nil
}

func (t *watchTracker) RecordWatch(ctx context.Context, opID string, rec worklet.WatchRecord) error {
	res, err := t.writer.RecordWatch(ctx, opID, rec)
	return watchWriteLanded(res, err, "record watch "+rec.Watch+"'s "+string(rec.Event))
}

// Wake moves item's start to now with said as its wait's words.
func (t *watchTracker) Wake(ctx context.Context, opID, item, said string) error {
	d, err := t.reader.Task(ctx, item, worklet.DetailWants{}, watchStale)
	if err != nil {
		return fmt.Errorf("engine: read item %s to wake it: %w", item, err)
	}
	now := t.now().UTC()
	res, err := t.writer.UpdateTask(ctx, opID, d.Task.ID, d.Task.Project, worklet.NoIfMatch,
		worklet.TaskPatch{StartAt: &now, WaitReason: &said}, worklet.ChangeFields, nil)
	return watchWriteLanded(res, err, "wake item "+item)
}

// watchWriteLanded is a write's error, or one for a write nobody can say
// landed: the duty makes it again the next tick, under its own operation id.
func watchWriteLanded(res worklet.WriteResult, err error, what string) error {
	switch {
	case err != nil:
		return fmt.Errorf("engine: %s: %w", what, err)
	case res.Outcome == statelog.OutcomeUnknown:
		return fmt.Errorf("engine: %s: nobody can say the write landed", what)
	}
	return nil
}

// watchSchedule is [watch.Schedule] over the coordination store's records.
type watchSchedule struct{ runs coord.WatchRuns }

func (s watchSchedule) Run(ctx context.Context, id string) (watch.Run, bool, error) {
	raw, found, err := s.runs.WatchRun(ctx, id)
	if err != nil || !found {
		return watch.Run{}, false, err
	}
	var r watch.Run
	if err := json.Unmarshal(raw, &r); err != nil {
		return watch.Run{}, false, fmt.Errorf("engine: watch %s's run does not decode: %w", id, err)
	}
	return r, true, nil
}

func (s watchSchedule) SetRun(ctx context.Context, id string, r watch.Run) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("engine: encode watch %s's run: %w", id, err)
	}
	return s.runs.PutWatchRun(ctx, id, raw)
}

func (s watchSchedule) DropRun(ctx context.Context, id string) error {
	return s.runs.DeleteWatchRun(ctx, id)
}

// seatReads is one seat's reads in a tick, or why there are none.
type seatReads struct {
	reads reads.Reads
	err   error
}

// watchEvaluator is [watch.Evaluator] with each seat's reads built once a
// tick. The duty asks it one watch at a time, so its map takes no lock.
type watchEvaluator struct {
	reads func(ctx context.Context, seat string) (reads.Reads, error)
	now   func() time.Time
	held  map[string]seatReads
}

func (v *watchEvaluator) Evaluate(ctx context.Context, seat string, s check.Spec,
	baseline *check.Result) (check.Result, error) {

	r, ok := v.held[seat]
	if !ok {
		r.reads, r.err = v.reads(ctx, seat)
		v.held[seat] = r
	}
	if r.err != nil {
		return check.Result{Outcome: check.OutcomeError, Said: "The engine could not read what this check " +
			"reads with."}, r.err
	}
	// THE GUARDED FETCH, Env.Fetch left nil: a public address only, each
	// redirect held to the company's hosts again (ADR-0072).
	return check.Evaluate(ctx, s, check.Env{Probes: r.reads.Probes, Probers: r.reads.Probers,
		Hosts: r.reads.Bounds.Hosts, Now: v.now}, baseline)
}

// watchRateLimited reports a vendor holding the engine to its rate: GitHub's
// own word for it, or a 429 from a vendor whose client keeps the status.
func watchRateLimited(err error) bool {
	if api, ok := errors.AsType[*github.APIError](err); ok && api.RateLimited {
		return true
	}
	for _, status := range []int{googleauth.Status(err), expo.Status(err), cloudflare.Status(err),
		datadog.Status(err)} {
		if status == http.StatusTooManyRequests {
			return true
		}
	}
	return false
}

// ---- what a watch reads with -------------------------------------------- //

// watchRunReads is a tick's reads per seat: the company and the secrets as
// the tick found them, and one atlas read every seat shares.
func (e *Engine) watchRunReads() func(ctx context.Context, seat string) (reads.Reads, error) {
	c, env, deps := e.runningConfig(), e.resolver(), e.watchReadDeps()
	read := deps.Atlas
	var once sync.Once
	var held reads.AtlasValues
	var heldErr error
	deps.Atlas = func(ctx context.Context) (reads.AtlasValues, error) {
		once.Do(func() { held, heldErr = read(ctx) })
		return held, heldErr
	}
	return func(ctx context.Context, seat string) (reads.Reads, error) {
		return reads.ForRuns(ctx, c, env, seat, deps)
	}
}

// watchReadDeps is what this node hands a watch's reads.
func (e *Engine) watchReadDeps() reads.Deps {
	var play *googleplay.Product
	for _, p := range e.growthProducts() {
		if gp, ok := p.(*googleplay.Product); ok {
			play = gp
		}
	}
	return reads.Deps{GooglePlay: play, Atlas: e.watchAtlas}
}

// watchAtlas is what this node's atlas copy holds of the company's targets,
// from each integration's own live claims (an agent's report binds nothing),
// read stale: a value a pass behind binds nothing new.
func (e *Engine) watchAtlas(ctx context.Context) (reads.AtlasValues, error) {
	reader := e.AtlasReader()
	if reader == nil {
		return reads.AtlasValues{}, nil
	}
	var out reads.AtlasValues
	for _, src := range collect.Registered() {
		live, err := reader.LiveOf(ctx, atlas.IntegrationSource(string(src.Kind())), watchStale)
		if err != nil {
			return reads.AtlasValues{}, fmt.Errorf("engine: read %s's atlas claims: %w", src.Kind(), err)
		}
		for _, c := range live.Claims {
			if !c.Denied && c.Facet.Kind == atlas.FacetExists {
				atlasTarget(&out, src.Kind(), c.Subject)
			}
		}
	}
	return out, nil
}

// datadogMonitorKey is the key namespace of a Datadog monitor's entry.
const datadogMonitorKey = string(atlas.VendorDatadog) + "/monitor/"

// atlasTarget adds what one entry an integration holds binds: a GitHub
// repository, an Expo project, a Cloudflare zone, a Datadog monitor, or a
// host name any vendor serves the company at.
func atlasTarget(out *reads.AtlasValues, kind integration.Kind, r atlas.Ref) {
	switch {
	case r.Kind == atlas.KindHostname:
		out.Addresses = append(out.Addresses, r.Key)
	case kind == integration.KindGitHub && r.Kind == atlas.KindRepository:
		if _, repo, ok := strings.Cut(r.Key, "/"); ok && strings.Count(repo, "/") == 1 {
			out.Repos = append(out.Repos, repo)
		}
	case kind == integration.KindExpo && r.Kind == atlas.KindService:
		out.ExpoProjects = append(out.ExpoProjects, r.Key)
	case kind == integration.KindCloudflare && r.Kind == atlas.KindDomain:
		out.Zones = append(out.Zones, r.Key)
	case kind == integration.KindDatadog && r.Kind == atlas.KindMonitor && strings.HasPrefix(r.Key, datadogMonitorKey):
		out.Monitors = append(out.Monitors, strings.TrimPrefix(r.Key, datadogMonitorKey))
	}
}

// ---- watch_work_item's side --------------------------------------------- //

// workWatches is watch_work_item's side per actor, nil where this node holds
// no tracker of its own to write: the estate router carries no watch read or
// write, so such a node offers no watch tool rather than one that fails.
func (e *Engine) workWatches() func(builtin.Actor) builtin.WorkWatcher {
	n, w := e.native.Load(), e.TrackerWriter()
	if n == nil || n.trackerReader == nil || w == nil {
		return nil
	}
	reader := n.trackerReader
	return func(actor builtin.Actor) builtin.WorkWatcher {
		return workWatcher{engine: e, actor: actor, reader: reader,
			writer: w.As(actor.Handle, actor.Kind, actor.Provenance())}
	}
}

// workWatcher is [builtin.WorkWatcher] for one actor.
type workWatcher struct {
	engine *Engine
	actor  builtin.Actor
	reader *worklet.Reader
	writer *worklet.Writer
}

var _ builtin.WorkWatcher = workWatcher{}

// watchToolRead is a tool's read level, as every read a seat decides from.
var watchToolRead = statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)}

// WatchBounds are the company's values and the probes the engine's
// credentials hold for the actor's seat.
func (w workWatcher) WatchBounds(ctx context.Context) (check.Bounds, error) {
	r, err := reads.For(ctx, w.engine.runningConfig(), w.engine.resolver(), w.actor.Handle,
		w.engine.watchReadDeps())
	if err != nil {
		return check.Bounds{}, err
	}
	return r.Bounds, nil
}

// WatchPickup reports whether work pickup runs on Worklet.
func (w workWatcher) WatchPickup() bool { return watchesPickedUp(w.engine.Company()) }

// WatchCounts are the running watches of seat, and of the company.
func (w workWatcher) WatchCounts(ctx context.Context, seat string) (bySeat, all int, err error) {
	return w.reader.WatchCounts(ctx, seat, watchToolRead)
}

// Watch is one watch, false where none has that id.
func (w workWatcher) Watch(ctx context.Context, id string) (worklet.Watch, bool, error) {
	return w.reader.WatchByID(ctx, id, watchToolRead)
}

// RecordWatch publishes a watch record as the actor.
func (w workWatcher) RecordWatch(ctx context.Context, opID string, rec worklet.WatchRecord) (worklet.WriteResult,
	error) {
	return w.writer.RecordWatch(ctx, opID, rec)
}

// Now is the engine's clock.
func (w workWatcher) Now() time.Time { return w.engine.now().UTC() }
