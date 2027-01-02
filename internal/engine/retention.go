package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE TRIM: without it the log only grows. Each domain's log is a replay window,
// not an archive; once every node the fleet counts has committed past a record
// and nothing else needs it, the record goes. [statelog.Trim] is the pure
// arithmetic over six terms that each move the point DOWN; this file fills that
// struct honestly (a term that "could not be read" blocks the trim), publishes
// its conclusion so every write fence and node can say why the log is not
// shrinking, and only THEN purges the broker ([retention.apply]). On a log with
// arbitration anchors it last appends the records that have every node drop
// anchors below what the log still holds (ADR-0080, [retention.sweepAnchors]).
// A fleet singleton on the `worker:{duty}` lease: of two ticks that read the same
// row, only one writes its own, and the other purges nothing. ONLY A DATA NODE ARMS IT
// ([Engine.startRetention]): it reads the estate's eviction rows.

// The trim ticks every [statelog.TrimInterval]. The number lives beside the
// arithmetic rather than here because it is also the resolution of
// `blocked_since`, which the `trim_blocked` alarm reads — see its definition
// for why fifteen minutes.

// retentionDutyName is the fleet singleton the trim claims.
const retentionDutyName = "retention"

// retentionDutyTTL is how long the duty survives without a re-claim.
//
// Three ticks, the ratio every other duty here uses: one missed tick must not
// hand the trim to a peer, because two nodes purging and publishing at once is
// exactly what the singleton avoids.
const retentionDutyTTL = 3 * statelog.TrimInterval

// retention is the trim loop.
type retention struct {
	fleet coord.Fleet
	state *stateLog

	// holders is the live data nodes, the half of every log's counted set
	// that is not the positions register ([liveData]). Nil counts nobody
	// beyond the register.
	holders liveData

	// where is where every node is ([Engine.whereAll]), as the report says it.
	// Nil knows of none. leaseTTL is how long what a node says there stands.
	where    func(context.Context) (fleetWhere, error)
	leaseTTL time.Duration

	db  *store.DB
	cfg config.TrackerRetention

	// estate is THIS node's replicated copy, resolved per call because an
	// adoption swaps the file — what the anchor sweep counts the anchors
	// below the log from ([retention.sweepAnchors]). Nil counts none and
	// sweeps nothing, the conservative direction: an anchor kept costs its
	// next write one refused append, never a lost update.
	estate func() statelog.ReadEstate

	// claim answers whether this node holds the trim's duty this tick
	// ([Engine.workerDuty]). Nil answers yes — a node with no coordination
	// store, which is nobody's singleton.
	claim schedule.DutyFunc

	// giveBack gives the duty back where this node holds it, on a tick that
	// declines it ([Engine.workerGiveBack]). Nil holds no lease to give.
	giveBack func(context.Context) (bool, error)

	// copies names the first of the domains given whose copy on this node is
	// out of service ([Engine.copyOutOfService]), which the trim declines its
	// duty for ([retention.decidesFrom]); declines remembers whether it is.
	// Nil judges no copy — every one serves.
	copies   func(ctx context.Context, domains ...string) (string, bool)
	declines dutyDecline

	nodeID string

	// backupOwner is `retention.backup_owner` — read here rather than
	// looked up beside the report, because the one place it matters is the
	// backup term's remedy and a remedy naming a value the document does
	// not carry is one a JSON reader never sees.
	backupOwner string

	// metrics is the process's one recorder, for the alarm inputs that are
	// percentiles rather than states. Nil records nothing, which every
	// condition reads as "nothing to report".
	metrics *metrics.Recorder

	// objectives is the node's service objective meter, whose burning
	// objectives the `objective_burn` alarm reads. Nil (a test's retention)
	// reads as nothing burning.
	objectives *objectives.Meter

	// boxes reads this node's box line and the launches waiting for it
	// ([Engine.boxReading]); nil (a test's retention) reads none.
	boxes func(now time.Time, out *statelog.Reading)

	// settings reads what this node has to say of the settings that the whole fleet has
	// one value of ([Engine.fleetSettingsReading]); nil (a test's retention) reads none.
	settings func(now time.Time, out *statelog.Reading)

	// issuer reads how the issuer's word on the company's sign-ins stands
	// ([Engine.issuerReading]); nil (a test's retention) reads none.
	issuer func(out *statelog.Reading)

	// keys reads what a renewal of the fleet's own keys waits for
	// ([Engine.keysReading]); nil (a test's retention) reads none.
	keys func(out *statelog.Reading)

	// emailDoor reads what keeps the company's email from coming in
	// ([Engine.emailDoorReading]); nil (a test's retention) reads none.
	emailDoor func(ctx context.Context, out *statelog.Reading)

	// email reads which emails wait for this mail server, and why
	// ([Engine.emailReading]); nil (a test's retention) reads none.
	email func(ctx context.Context, out *statelog.Reading)

	// volumes identifies the volume a directory is on and measures what it
	// has free ([measureVolume], nil); a parameter for the tests.
	volumes func(dir string) (volume string, free int64, err error)

	// alarms turns each evaluation into the two surfaces that are not a
	// screen — the `crewlet.alarm.active{kind}` gauge a collector scrapes,
	// and one WARN on entry and one on exit.
	//
	// WITHOUT IT THE TABLE HAD ONE SURFACE OF THREE: `work_retention`
	// rendered the alarms to whoever asked, and nothing at all reached a
	// collector or a log. An alarm nobody is looking at a dashboard for is
	// an alarm that fires into an empty room, which is indistinguishable
	// from a fleet with nothing wrong.
	alarms *statelog.Tracker

	// wakes publishes every transition alarms makes, for the seats whose
	// role carries the health grant to be woken by (ADR-0095); nil on a
	// node with no broker to publish to.
	wakes *alarmOutbox

	// episodes keeps every transition alarms makes as an episode on the
	// advisor log, for the Advisor's alarm classes (alarmepisodes.go).
	episodes *alarmEpisodes

	// objects fills the object store's half of a reading — its health and
	// what its passes found. Nil on an engine built without one, which
	// reads as nothing to report.
	objects func(now time.Time, out *statelog.Reading)

	// shortCopies fills the streams this node's embedded broker holds a short
	// copy of ([Engine.shortCopiesReading]). Nil reads as nothing to report.
	shortCopies func(now time.Time, out *statelog.Reading)

	// brokerCopies is what the report says of that broker's copies beside the alarm
	// ([Engine.brokerCopiesReport]). Nil has nothing to say.
	brokerCopies func() statelog.BrokerCopies

	// stoppedWrites fills what this node's embedded broker no longer writes
	// ([Engine.stoppedWritesReading]). Nil reads as nothing to report.
	stoppedWrites func(out *statelog.Reading)

	// waiting fills the harness memory that waits to be applied, on the node
	// holding the maintenance duty ([Engine.harnessPendingReading]).
	waiting func(now time.Time, out *statelog.Reading)

	// code fills Gitlet's half of a reading at now — what this
	// node's committer refused busy for a backlog, and what its git cache
	// and its compactor found ([Engine.codeReading]). Nil reads as nothing
	// to report, which is also what it fills on a node holding neither a
	// committer nor a cache.
	code func(ctx context.Context, now time.Time, out *statelog.Reading)

	// refs reads code_refs_near_limit's figure from this node's code log
	// rows at now, and false where it measures none ([Engine.refsNearLimit]).
	// Measured on the trim's tick alone ([retention.measureRefs]) and read
	// back by every report. Nil reads as nothing to report.
	refs func(ctx context.Context, now time.Time) (gitlet.RefsNear, bool, error)
	// entries fills the per-entry alarms' half of a reading: each model
	// entry's and each MCP server's condition across the fleet. Nil reads
	// as nothing to report.
	entries func(ctx context.Context, now time.Time, out *statelog.Reading)

	// feeds fills the change feeds' half of a reading: every feed this
	// node started that is down ([native.feedsReading]). Nil reads as
	// nothing to report.
	feeds func(now time.Time, out *statelog.Reading)

	// executors fills the executor runtime's half of a reading: the runs of
	// seats whose resume waits for an operator, and those whose ending can't be
	// finished, across the fleet ([Engine.executorReading]). Nil reads as nothing to report.
	executors func(ctx context.Context, now time.Time, out *statelog.Reading)

	// feedSources is the wake feed each log declares, by domain — the
	// source whose dead-letter subject its row reads — and feedLetters the
	// watch that reads them on every report (feeddeadletters.go). A log
	// with no entry declares no feed; a nil watch reads none.
	feedSources map[string]changefeed.Source
	feedLetters *deadLetterWatch

	// seats is the running company's agent-seat count, which the census a
	// log's read rate is held against scales with
	// ([statelog.Census]). READ AT EVERY EVALUATION, because a
	// revision that hires or retires seats moves it and the trim is not
	// rebuilt for one. Nil counts no seat, which the expectation reads as
	// the one seat it never goes below.
	seats func() int

	// background is the barrier records a day the engine's OWN periodic
	// reads put on the domain's log, whatever the seats do
	// ([statelog.Census.Background], [Engine.backgroundBarriers]). Read at
	// every evaluation too, because the data nodes that make them join and
	// leave. Nil puts none.
	background func(domain string) int

	// The third term of the census, the readers a log's own sizing declares
	// ([clientBarriers]), is not a field: it is the log's, never this node's
	// or the moment's, so there is nothing to read at an evaluation.

	// mu guards the refs figure and the log rates below. The tick and every
	// API request assemble a report, on different goroutines.
	mu sync.Mutex

	// refsNear and refsNearKnown are the last tick's code_refs_near_limit
	// figure, TAKEN ON THE TICK AND READ BY THE REPORT: a walk of the
	// repositories and a count over each one's refs near the bound, and a
	// report is assembled on every operator request, dashboard poll and alarm
	// beat. It, each log's daily intake and the store's pool waits are the ONLY
	// alarm inputs measured at [statelog.TrimInterval]; none summarises
	// anything faster than a day or a tick. Every other input is re-read on
	// each [statelog.AlarmInterval] beat. See [retention.measureRefs] and
	// [retention.heartbeat].
	refsNear      gitlet.RefsNear
	refsNearKnown bool
	refsRead      bool // the last tick had an answer, if only that this node measures none

	// pooled is the last `sql.DBStats` wait counters seen per store file,
	// so the histogram is fed the DELTA rather than the process's
	// cumulative total. Keyed on the file, which is the attribute.
	pooled map[string]poolCounters

	// rates is each strict log's intake over the trailing day, as the last
	// tick measured it — what `log_ceiling_short` holds a ceiling against.
	// Guarded by mu, for the coverage cache's reason. See lograte.go.
	rates map[string]*uint64

	// floors follows how long this node has been unable to read the trim
	// floor, for `floor_unknown`. See floorwatch.go.
	floors *floorWatch

	// trims follows whether each log's trim still runs, for `trim_blocked`.
	// See trimwatch.go.
	trims trimWatch

	// holder names the node that holds the trim's duty, empty for none. Nil on a
	// node that shares it with nobody. neverClaims is a node whose roles keep it
	// from any fleet duty.
	holder      func(context.Context) (string, error)
	neverClaims bool

	// now is the clock every evaluation, every report, every trim tick, the
	// backup gauge and the alarm tracker's ages read ([retention.clock]) —
	// the duty's one clock, but for [retention.watch]'s. Nil reads the wall
	// clock; a case sets it to put a log's first days, or an eviction's fence
	// window, behind it.
	now func() time.Time

	// logClocks is the clock each log's broker stamps are aged on
	// ([retention.logClockOf]): nil reads the log's own, a case's puts a log's
	// first days or an eviction's fence window behind it.
	logClocks func(running *runningLog) logClock

	// fleetTime is the fleet's time a backup point is judged on: its taker
	// stamped it there ([coord.BackupPoint.At]). Never zero: a zero Clock
	// panics on its first read rather than judge on this node's own clock.
	fleetTime fleettime.Clock

	// watch is what the trim has watched of each hold, judged on its own
	// monotonic clock and never on now ([statelog.HoldWatch]). Only read(),
	// on the run goroutine, uses it. Kept across a lost tenure: a sighting
	// from an earlier one still bounds the holder's silence from below.
	watch statelog.HoldWatch

	// beating serialises one alarm evaluation against another: the
	// heartbeat and the trim tick both evaluate, and two interleaved would
	// fold an earlier beat's look at the floors over a later one's and hand
	// the tracker an older reading after a newer one.
	beating sync.Mutex

	// unread is since when what the alarms are judged by hasn't answered the heartbeat.
	unread statelog.UnreadWatch

	// logger is where a block's transitions are said; nil is the package's
	// own logger. See [retention.sayBlock].
	logger *slog.Logger

	// wake has [retention.run] tick before its ticker, for a damaged row. Nil (a test's
	// retention) is never woken.
	wake chan struct{}

	// woke is when [retention.wakeOverDamage] last did, zero before. The heartbeat's alone.
	woke time.Time

	stop context.CancelFunc
	done sync.WaitGroup
}

// poolCounters is one store file's cumulative connection-wait counters.
type poolCounters struct {
	count  int64
	waited time.Duration
}

// startRetention arms the trim.
//
// Started with the state log rather than beside the sweep, because it is the
// state log's own gate: it has no meaning on a node running no domains, and a
// loop that ran there would publish a floor derived from streams it does not
// have.
func (e *Engine) startRetention(ctx context.Context, boot *config.Bootstrap, s *stateLog) {
	if s == nil || len(s.running()) == 0 || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	r := &retention{
		fleet:         e.backends.Fleet,
		holders:       e.holdersOf(),
		where:         e.whereAll,
		leaseTTL:      e.LeaseTTL(),
		state:         s,
		db:            e.backends.Store,
		estate:        func() statelog.ReadEstate { return s.estate().Reader() },
		cfg:           boot.Stream.TrackerRetention,
		backupOwner:   boot.Retention.BackupOwner,
		metrics:       e.metrics,
		objectives:    e.objectives,
		boxes:         e.boxReading,
		settings:      e.fleetSettingsReading,
		issuer:        e.issuerReading,
		keys:          e.keysReading,
		emailDoor:     e.emailDoorReading,
		email:         e.emailReading,
		claim:         e.workerDuty(retentionDutyName, retentionDutyTTL),
		giveBack:      e.workerGiveBack(retentionDutyName),
		holder:        e.dutyHolder(retentionDutyName),
		neverClaims:   !e.profile.RunsWorkers(),
		copies:        e.copyOutOfService,
		fleetTime:     e.FleetTime(),
		nodeID:        s.nodeID,
		objects:       e.objectsReading,
		waiting:       e.harnessPendingReading,
		shortCopies:   e.shortCopiesReading,
		brokerCopies:  e.brokerCopiesReport,
		stoppedWrites: e.stoppedWritesReading,
		code:          e.codeReading,
		refs:          e.refsNearLimit,
		entries:       e.entriesReading,
		feeds:         e.feedsReading,
		executors:     e.executorReading,
		feedSources:   e.feedSources(s.running()),
		feedLetters:   newDeadLetterWatch(e.deadLetterLedger, e.backends.Fleet, e.metrics),
		seats:         func() int { return seatCount(e.Company()) },
		background:    e.backgroundBarriers,
		pooled:        map[string]poolCounters{},
		wake:          make(chan struct{}, 1),
		floors: newFloorWatch(func(ctx context.Context, domains []string) publishedFloors {
			return readFloorsOf(ctx, e.backends.Fleet, domains)
		}),
	}
	// ON THE DUTY'S OWN CLOCK, which every report and evaluation reads: an
	// alarm's age is the tracker's clock less the instant it was raised, and
	// a tracker on the wall clock aged an alarm the evaluations beside it
	// had raised on another.
	r.alarms = statelog.NewTracker(e.metrics, r.clock)
	// KEPT IN THE NODE'S OWN FILE, so a restart says only what changed.
	if e.backends.Store != nil {
		r.alarms.Remember(e.backends.Store)
	}
	// THE ALARMS' WAKES, told of every transition before the first
	// evaluation, so what that evaluation finds firing is handed on too
	// rather than said by the log alone — on the tracker just made, since a
	// transition is told by the tracker it happens on. A raise the broker
	// took is told back, which is what keeps it across a restart.
	var handOn []func(statelog.AlarmTransition)
	if e.backends.Queue != nil {
		r.wakes = newAlarmOutbox(e.backends.Queue, e.metrics)
		r.wakes.taken = r.alarms.Told
		handOn = append(handOn, r.wakes.Add)
	}
	// THE ADVISOR'S ALARM HISTORY, kept from the same transitions where they
	// are made: each instance's every fire and clear (alarmepisodes.go).
	r.episodes = newAlarmEpisodes(e.AdvisorWrites)
	if r.wakes == nil {
		r.episodes.taken = r.alarms.Told
	}
	handOn = append(handOn, r.episodes.Add)
	r.alarms.OnTransition(s.nodeID, func(t statelog.AlarmTransition) {
		for _, add := range handOn {
			add(t)
		}
	})
	// DETACHED from the caller's context, for the reason every other
	// long-running loop here is: a loop bound to a signal context stops at
	// SIGTERM, which would make its lifetime differ from the appliers it
	// is trimming behind for no reason a reader could find.
	loop, stop := context.WithCancel(context.WithoutCancel(ctx))
	r.stop = stop
	e.retention.Store(r)
	// PUBLISHED FOR THE HEALTH ENVELOPE before either loop starts, so the
	// first probe after a boot reads the tracker the first beat will feed.
	e.alarms.Store(r.alarms)
	r.done.Add(2)
	go func() {
		defer r.done.Done()
		r.run(loop)
	}()
	go func() {
		defer r.done.Done()
		r.heartbeat(loop)
	}()
	if r.wakes != nil {
		// ENDED WITH THE TRIM AND THE HEARTBEAT, by the same cancel and
		// the same wait: a transition still queued when the node stops is
		// not recovered, and the next start's first evaluation says what
		// is still firing.
		r.done.Go(func() { r.wakes.run(loop) })
	}
	// ENDED THE SAME WAY: an episode still queued at stop is lost, and the
	// next start's first evaluation raises what still stands.
	r.done.Go(func() { r.episodes.run(loop) })
}

// stopRetention ends the trim and the alarm heartbeat, waiting for an
// in-flight tick of either.
func (e *Engine) stopRetention() {
	r := e.retention.Swap(nil)
	if r == nil {
		return
	}
	r.stop()
	r.done.Wait()
}

// clock is [retention.now], or the wall clock.
func (r *retention) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now().UTC()
}

// logClockOf is the clock running's broker stamps are aged on: the log's own
// (ADR-0210), or [retention.logClocks]'.
func (r *retention) logClockOf(running *runningLog) logClock {
	if r.logClocks != nil {
		return r.logClocks(running)
	}
	return running.log
}

// RetentionReport answers "is the log being trimmed, and what is stopping it"
// from outside the package — the question `crewlet retention status` exists
// for. The bool is false on a node that armed no trim, as one without `data`
// arms none, and that is NOT a report of zeros: a document full of zeros would
// claim a fleet whose log is perfectly trimmed.
func (e *Engine) RetentionReport(ctx context.Context) (statelog.Report, bool) {
	r := e.retention.Load()
	if r == nil {
		return statelog.Report{}, false
	}
	return r.Report(ctx), true
}

// TrimArmed is whether this node armed a trim, so that [Engine.RetentionReport] has something to say.
func (e *Engine) TrimArmed() bool { return e.retention.Load() != nil }

// Alarms is the kinds this node's latest evaluation found standing, one per
// kind however many logs it stands on and the longest-standing first
// ([statelog.Tracker.Standing]), and false where no evaluation has run: a node
// mid-boot. A node without `data` reads its own table's ([Engine.startLocalAlarms]).
//
// THE EVALUATION THE GAUGE AND THE LOG WERE FED, never a fresh report. The
// health envelope reads this on every probe and every push tick, and a report
// assembled there would be a second evaluation per caller — the cost scaling
// with how many tabs are open, and the count on the screen able to disagree
// with the alarm line the log just wrote.
func (e *Engine) Alarms() ([]statelog.Kind, bool) {
	tracker := e.alarms.Load()
	if tracker == nil {
		return nil, false
	}
	return tracker.Standing()
}

// run ticks until the context ends.
//
// IT TICKS IMMEDIATELY, which matters more here than the usual reason: the
// published floor is what every other surface reads a blocked trim from, and a
// fleet that had just started would otherwise answer "no floor published" for
// fifteen minutes — indistinguishable from a fleet whose duty is not running.
//
// ONLY THE TRIM, and the anchor sweeps that follow it ([retention.sweepAnchors]).
// The alarm table is evaluated on its own faster beat as well
// ([retention.heartbeat]), on a goroutine of its own, so neither a purge nor a
// sweep paced on this node's applier holds an evaluation up; [retention.beating]
// keeps the two evaluations from interleaving.
func (r *retention) run(ctx context.Context) {
	ticker := time.NewTicker(statelog.TrimInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			// CHECKED BEFORE THE TICK, not only after: a loop started
			// under a context that is already done would otherwise
			// take one tick on the way out and log a duty claim
			// failing during a shutdown that is going fine.
			return
		}
		r.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

// tick evaluates every log once, if this node holds the duty.
func (r *retention) tick(ctx context.Context) {
	// FIRST, AND ON EVERY NODE — before the duty claim, deliberately.
	//
	// The trim is a fleet singleton because two nodes purging one log is
	// waste; the ALARMS are the opposite. [statelog.Reading] describes ONE
	// node — its own applier's lag, its own disk, its own refusals — so a
	// table evaluated only where the duty happens to sit would report the
	// duty holder's health as the fleet's, and the wedged node would be the
	// one nobody hears from. It is also what makes this loop useful on a
	// node that never wins the lease at all.
	r.evaluate(ctx)
	// THEN THE DUTY IS DECLINED, before it is claimed, while this node's
	// copy of a log whose evictions the trim counts is out of service — and
	// given back, if this node holds it ([dutyDecline]).
	declined := copyDeclineReason(ctx, retentionDecline, r.copies, r.decidesFrom())
	if r.declines.record(ctx, retentionDecline, declined) {
		r.trims.turned(declined.brief)
		r.declines.giveBack(ctx, retentionDecline, r.giveBack)
		return
	}
	if r.claim != nil {
		mine, err := r.claim(ctx)
		if err != nil {
			log.WarnContext(ctx, "retention_duty_unclaimed", "err", err)
			r.trims.turned(fmt.Sprintf("this node could not claim the trim's duty: %v", err))
			return
		}
		if !mine {
			r.trims.turned(r.heldElsewhere(ctx))
			return
		}
	}
	r.trims.turned(fmt.Sprintf("this node holds the trim's duty, and its run begun at %s has not ended",
		r.clock().UTC().Format(time.RFC3339)))
	// ONE READ FOR EVERY LOG THIS TICK EVALUATES — see [retention.read].
	shared, err := r.read(ctx)
	if err != nil {
		// EVERY TERM DERIVED FROM THE REGISTER IS UNKNOWN, which blocks
		// — so nothing is purged and the reason is said once rather
		// than once per domain.
		// ITS OWN EVENT NAME, not the per-domain one: a blocked-trim
		// line carries a domain and a term, and one with neither would
		// be counted by anything filtering on that name as a domain
		// blocked by a term called "register".
		log.WarnContext(ctx, "retention_inputs_unreadable", "err", err)
		r.trims.turned(fmt.Sprintf("this node holds the trim's duty and could not read what the "+
			"trim decides from: %v", err))
		return
	}
	var sweeps []sweepTarget
	for _, running := range r.state.running() {
		below, err := r.domain(ctx, running, shared)
		if err != nil {
			log.WarnContext(ctx, "retention_trim_failed", "domain", running.domain.Name(), "err", err)
			r.trims.failed(running.domain.Name(), fmt.Sprintf("on this node, which holds the trim's duty, it failed: %v", err))
			continue
		}
		sweeps = append(sweeps, sweepTarget{running: running, below: below})
	}
	r.trims.ended()
	// AND THEN THE ANCHORS BELOW WHAT EACH LOG NO LONGER HOLDS — ADR-0080 —
	// once every log's purge has landed, so the sweeps share their one
	// interval among the logs that have anything to sweep.
	r.sweepAnchors(ctx, sweeps)
	// AND THE BACKUP POINTS OF THE NODES THE FLEET HAS STOPPED COUNTING.
	r.forgetEvicted(ctx, shared)
}

// heldElsewhere is why this node trims nothing on a tick whose duty it was not
// given: the node that holds it, which is the one to look at.
func (r *retention) heldElsewhere(ctx context.Context) string {
	if r.holder == nil {
		return ""
	}
	switch node, err := r.holder(ctx); {
	case err != nil:
		return fmt.Sprintf("this node does not hold the trim's duty, and who does could not be read: %v", err)
	case node == "" && r.neverClaims:
		return "no node holds the trim's duty, and this node's roles leave out `workers`, which it takes"
	case node == "":
		return "no node holds the trim's duty, and this one was not given it"
	default:
		return fmt.Sprintf("node %s holds the trim's duty, so its own alarm and log say why", node)
	}
}

// forgetEvicted removes the backup point of every node evicted on every log that
// counts nodes, past the fence window, so neither a log's backup term nor
// `GET /backups` counts a copy on a host the operator says is gone.
//
// The position row stays ([coord.PositionRegister], what a READMISSION is judged
// by) but the backup point goes: left standing, `backup_floor: engine` would
// trim a log against a backup nobody can restore from. Forgetting is safe: a
// log no surviving copy covers blocks and raises `backup_age`, and a readmitted
// node records its next backup afresh. Only when EVERY IDENTITY-CLAIMING LOG
// has evicted it, PAST [statelog.EvictionFenceWindow] on that log's own clock;
// a log whose evictions or clock could not be read forgets nobody. Operator
// acknowledgements are never forgotten. A failed forget is retried next tick.
func (r *retention) forgetEvicted(ctx context.Context, shared fleetInputs) {
	for _, point := range evictedPoints(shared.gone, shared.backups) {
		if err := r.fleet.ForgetBackupPoint(ctx, point.Owner); err != nil {
			log.WarnContext(ctx, "retention_backup_point_unforgotten",
				"node", point.Owner, "err", err)
			continue
		}
		log.InfoContext(ctx, "retention_backup_point_forgotten",
			"node", point.Owner, "taken_at", point.At.Shown(), "dir", point.Dir)
	}
}

// evictions is every registered log's that carries them, as this node applied them,
// each with its clock, read only where there is a tombstone to age; none at all where
// this node does not run one of them.
func (r *retention) evictions(ctx context.Context) []statelog.LogEvictions {
	var held []heldLog
	for _, domain := range registeredDomains() {
		if !domain.ClaimsIdentity() {
			continue
		}
		running := r.state.Domain(domain.Name())
		if running == nil {
			return nil
		}
		held = append(held, heldLog{domain: domain, running: running})
	}
	return evictionsOn(ctx, r.db, held, func(asking context.Context, on heldLog) coord.LogReading {
		clock, err := readLog(asking, r.logClockOf(on.running))
		if err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "retention_log_clock_unread", "domain", on.domain.Name(), "err", err,
				"detail", "no evicted node leaves the usage days' counted set, and no "+
					"backup point is forgotten, until it reads")
		}
		return clock
	})
}

// heldLog is a domain's log as this node runs it, running nil where it runs none, and unheard why the
// caller's look got no word of it, nil for one that it heard or didn't ask.
type heldLog struct {
	domain  statelog.Domain
	running *runningLog
	unheard error
}

// evictionsOn is whom each of held's logs has evicted ([logTombstones]), in held's order, with its clock, as
// clockOf reads it, where there is an eviction to age; a nil clockOf ages none.
//
// AT ONCE, and for no longer than [lookTerm], as every look at all of the logs ([looksAt]): one that this node was
// left behind on is asked for its gates, and one that has no leader answers nothing. Unread, it lets nobody go.
func evictionsOn(ctx context.Context, db *store.DB, held []heldLog,
	clockOf func(context.Context, heldLog) coord.LogReading) []statelog.LogEvictions {

	ctx, cancel := context.WithTimeout(ctx, lookTerm)
	defer cancel()
	out := make([]statelog.LogEvictions, len(held))
	var all sync.WaitGroup
	for i, on := range held {
		all.Go(func() {
			generation := uint32(0)
			if on.running != nil {
				generation = on.running.runner.Committed().Generation
			}
			out[i] = logTombstones(ctx, db, on.domain, on.running, generation, on.unheard)
			if clockOf != nil && len(out[i].Tombstones) > 0 {
				out[i].Clock = clockOf(ctx, on)
			}
		})
	}
	all.Wait()
	return out
}

// evictedPoints is the backup points [retention.forgetEvicted] forgets: those of the
// nodes evicted from every log ([statelog.EvictedFromAll]). An operator acknowledgement is never
// a node's, whatever a node is called.
func evictedPoints(gone map[string]bool, points []coord.BackupPoint) []coord.BackupPoint {
	var out []coord.BackupPoint
	for _, point := range points {
		if point.Owner != coord.OperatorBackupOwner && gone[point.Owner] {
			out = append(out, point)
		}
	}
	return out
}

// decidesFrom is every domain whose rows the trim decides from, in the
// register's order: the logs that claim identity, whose evictions it counts
// from this node's own rows ([logTombstones]), and the logs that write
// arbitration anchors, whose anchors below the log it counts from this node's
// own rows ([retention.sweepAnchors]). Every other term is the fleet's register
// or the log itself. THE TWO SETS ARE NAMED APART though they are the same logs
// today: a log that writes anchors and claims no identity can be added, and a
// copy of it out of service would have the trim count anchors on untrusted rows.
func (r *retention) decidesFrom() []string {
	if r.state == nil {
		return nil
	}
	var out []string
	for _, running := range r.state.running() {
		if running.domain.ClaimsIdentity() || statelog.WritesAnchors(running.spec) {
			out = append(out, running.domain.Name())
		}
	}
	return out
}

// evaluate records what one trim tick can measure about this node's own
// hardware, its repositories' refs and its logs, then evaluates the alarm table
// against it at once.
//
// THE MEASUREMENT COMES FIRST: the reading reads these back, so observing
// before measuring would evaluate the previous tick's disk against this tick's
// log. The refs near their bound and the logs' intake are measured HERE only,
// each a scan a per-poll report must not repeat, honest at
// [statelog.TrimInterval]. Between ticks the table is evaluated by
// [retention.heartbeat].
func (r *retention) evaluate(ctx context.Context) {
	r.capacity(ctx)
	r.measureRefs(ctx)
	r.measureRates(ctx)
	r.beat(ctx)
}

// heartbeat evaluates the alarm table every [statelog.AlarmInterval], on every
// node, until the context ends.
//
// ITS OWN LOOP, beside the trim's rather than inside it, and it is what makes
// the table's thresholds true: every alarm there fires at a threshold of a
// minute or more that ANOTHER decision already made, and an evaluation paced
// by the trim's quarter-hour silently raised each of them to fifteen minutes.
// The expensive measurements stay on the trim's tick and are read back here;
// what a beat reads is what the report reads — one listing of each fleet
// fact and one state read per log — plus one observation of the trim floors,
// each log's read by its own key, all at once, as the read path reads them
// (see floorwatch.go).
func (r *retention) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(statelog.AlarmInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		r.beat(ctx)
		r.wakeOverDamage()
	}
}

// wakeOverDamage wakes the trim where the latest beat found a damaged row. The trim writes the row anew, its log refuses until then, and the next tick can be a quarter hour off. AT
// MOST ONCE IN [statelog.FloorCacheStale]: a tick that couldn't write the row may not write it now either.
func (r *retention) wakeOverDamage() {
	if !r.floors.damaged() || !r.woke.IsZero() && time.Since(r.woke) < statelog.FloorCacheStale {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default: // a tick is due already
	}
	r.woke = time.Now()
}

// beat is one alarm evaluation: the trim floor observed, and the table
// evaluated against everything the report reads.
func (r *retention) beat(ctx context.Context) {
	r.beating.Lock()
	defer r.beating.Unlock()
	subjects := r.floorSubjects()
	if read, looked := r.floors.observe(ctx, r.clock(), subjects); looked {
		r.trims.observe(read, subjects)
	}
	if r.alarms == nil {
		return
	}
	rep := r.Report(ctx)
	r.unread.Observe(rep.At, rep.Unread)
	r.alarms.Observe(ctx, rep.Alarms, rep.Unjudged...)
}

// floorSubjects is every log this node runs, at the generation its applier is
// on — the generation a floor has to be published at for this node to use it.
func (r *retention) floorSubjects() []floorSubject {
	if r.state == nil {
		return nil
	}
	running := r.state.running()
	out := make([]floorSubject, 0, len(running))
	for _, l := range running {
		if l.runner == nil {
			continue
		}
		stance := l.runner.Stance()
		if stance.Unread != nil {
			continue // at no generation to look for a floor at
		}
		out = append(out, floorSubject{domain: l.domain, generation: stance.At.Generation, created: stance.KeyedTo})
	}
	return out
}

// fleetInputs is what one tick reads once and every log shares.
type fleetInputs struct {
	at        time.Time
	positions []coord.NodePositions
	readable  bool
	// unread is the nodes whose row can't be read, which count on every log at no known place.
	unread   []string
	holds    []coord.TrimHold
	silent   map[string]time.Duration
	backups  []coord.BackupPoint
	previous map[string]coord.TrimFloor

	// upTo is the latest generation a backup of each log can be of
	// ([retention.presentGenerations]).
	upTo map[string]uint32

	// floorsUnread is every domain whose published floor could not be read,
	// and why — a domain whose trim this tick neither publishes nor purges,
	// since the floor it carries forward is the row it could not read.
	floorsUnread map[string]error

	// damaged is what is wrong with each row that is there and can't be read as its
	// domain's floor. previous has it as a row that says nothing.
	damaged map[string]error

	// holders is the live data nodes, read once for every log the tick
	// evaluates — and holdersUnknown why they could not be listed, which
	// leaves every log's counted set UNKNOWN: its trim blocks, and says so
	// on the floor it publishes.
	holders        []statelog.Presence
	holdersUnknown string

	// gone is every node evicted from every log that carries evictions
	// ([statelog.EvictedFromAll]): whom the logs that carry none stop counting,
	// and whose backup point is forgotten.
	gone map[string]bool
}

// read fetches the fleet-wide half of the inputs.
//
// ONCE PER TICK RATHER THAN ONCE PER DOMAIN, and it is a correctness property
// rather than a saving: two domains evaluated against two listings of the same
// register can disagree about who is counted, so one domain's floor would be
// published against a fleet the other's was not.
func (r *retention) read(ctx context.Context) (fleetInputs, error) {
	in := fleetInputs{at: r.clock(), previous: map[string]coord.TrimFloor{}}

	// THE HOLDS ARE READ FIRST, BEFORE WHAT EACH IS HANDED OVER TO: the order
	// keeps a handover from falling between two reads. A pin is released only
	// after its owner wrote what replaces it (a join's positions row counts the
	// tail, [stateLog.releaseCountedTail]; a backup announced its point,
	// [backup.Service], and an unannounced one leaves the older, which keeps
	// more), so a hold this read misses was released, and its replacement landed,
	// before the later reads below. Read the other way, a joiner that wrote its
	// row and released its pin between the reads is in neither, and the tick
	// could purge the tail it just installed itself in front of.
	var err error
	if in.holds, in.silent, err = r.watch.Read(ctx, r.fleet); err != nil {
		return in, fmt.Errorf("read the trim holds: %w", err)
	}

	if in.positions, in.unread, err = r.fleet.ReadablePositions(ctx); err != nil {
		return in, fmt.Errorf("read the positions register: %w", err)
	}
	in.readable = true

	if in.backups, err = r.fleet.BackupPoints(ctx); err != nil {
		return in, fmt.Errorf("read the backup points: %w", err)
	}
	// EACH DOMAIN'S FLOOR ON ITS OWN: a domain whose row did not read is
	// that domain's trim's to refuse ([retention.domain]), while every other
	// log trims. The register's listings above are every domain's at once,
	// and so is their failure. A DAMAGED ROW IS ONE THAT DOESN'T SAY, which
	// this tick writes anew.
	floors := readFloorsOf(ctx, r.fleet, registeredNames())
	said, damaged := floors.unsaid()
	in.damaged, in.floorsUnread = damaged, map[string]error{}
	for _, name := range registeredNames() {
		row, published, unread := said.row(name)
		switch {
		case unread != nil:
			in.floorsUnread[name] = unread
		case published:
			in.previous[name] = row
		}
	}
	// THE LIVE DATA NODES CATCH A NODE WHOSE ROW HAS NOT LANDED (a presence lease
	// whose heartbeat has not published): it counts at position zero and blocks,
	// correctly, since trimming past it would delete what it has to apply. A node
	// ADOPTING A SNAPSHOT AT BOOT is caught by neither this nor the register: its
	// own hold, renewed until its first row counts it ([stateLog.holdUntilCounted]),
	// keeps its tail.
	//
	// UNKNOWN IS NOT FATAL TO THE TICK, unlike the register: each log reads its
	// counted set as UNKNOWN and publishes its floor BLOCKED on the applied
	// term with the reason, rather than unexplained.
	if r.holders != nil {
		if in.holders, err = r.holders.LiveData(ctx); err != nil {
			in.holdersUnknown = fmt.Sprintf("the live data nodes could not be listed (%v)", err)
		}
	}
	in.gone = statelog.EvictedFromAll(r.evictions(ctx))
	if r.state != nil {
		_, in.upTo = r.presentGenerations(ctx, r.state.running(), r.state.statsNow(), r.state.asRegister(in.positions, in.unread), floors)
	}
	return in, nil
}

// counted is who the trim counts on one log: the positions register's rows
// naming it, or that can't be read, every live data node, less the log's own tombstones past their
// window on its clock ([statelog.CountedSet]); on a log that carries none, less the
// nodes every log that does has let go.
func (shared fleetInputs) counted(running *runningLog, clock coord.LogReading,
	tombs []statelog.Tombstone) []statelog.NodePosition {
	reported := reportedBeside(shared.positions, shared.unread, running.domain.Name())
	if !running.domain.ClaimsIdentity() {
		return statelog.CountedLess(reported, shared.holders, shared.gone)
	}
	return statelog.CountedSet(clock, reported, shared.holders, tombs)
}

// domain evaluates and applies one log's trim, and answers the floor the
// log's anchor sweep removes below ([retention.sweepAnchors]): the log's first
// surviving sequence once the purge has landed — never the published floor,
// which can lead the log after a purge that failed, and an anchor of a record
// the log still holds is one its next write uses.
func (r *retention) domain(ctx context.Context, running *runningLog, shared fleetInputs) (statelog.Position, error) {
	name := running.domain.Name()
	if err := shared.floorsUnread[name]; err != nil {
		// THE FLOOR IS CARRIED FORWARD FROM THE ROW, and never moves down
		// within a generation ([nextFloor]) — so a tick that cannot read
		// the row cannot know what it would carry, and a floor published
		// without it could fall below a purge already licensed. This log
		// neither publishes nor purges; every other one goes on.
		return statelog.Position{}, fmt.Errorf("its published floor could not be "+
			"read, so this tick neither publishes over it nor purges: %w", err)
	}
	// A DAMAGED ROW IS NOT ONE OF THOSE: whatever was purged lies below the log's first
	// record, which every writer reads beside the floor and the row written here starts at.
	stats, err := running.log.Stats(ctx)
	if err != nil {
		// THE STREAM ITSELF IS UNREADABLE, so there is no ceiling to
		// report headroom against and no first sequence to purge from.
		// Publishing a floor here would name a fleet state nobody
		// observed, so the tick says so and leaves the previous floor
		// standing — which is older, and honestly labelled by its own
		// `at`.
		return statelog.Position{}, fmt.Errorf("read the stream's state: %w", err)
	}
	// THE LOG'S OWN CLOCK AGES WHAT ITS BROKER STAMPED, a tombstone and a
	// record alike (ADR-0210); unread, this tick neither publishes nor purges
	// the log, as with its state, rather than age them on this node's clock.
	clock, err := readLog(ctx, r.logClockOf(running))
	if err != nil {
		return statelog.Position{}, fmt.Errorf("read the log's clock: %w", err)
	}
	stance := running.runner.Stance()
	if stance.Unread != nil {
		return statelog.Position{}, fmt.Errorf("nobody knows where this node's rows stand, so it neither publishes "+
			"a floor nor purges: %w", stance.Unread)
	}
	generation := stance.At.Generation
	if keyed := stance.KeyedTo; running.domain.ClaimsIdentity() &&
		statelog.IdentityOf(keyed, stats.CreatedAt, true) == statelog.StreamRecreated {
		// A FLOOR AT THIS NODE'S GENERATION WOULD NAME THE LIVE STREAM, whose numbers
		// started again: where these rows stood higher, every node on it would read a
		// fleet ahead of it and refuse its own rows. Such a node gives the duty back
		// ([dutyDecline]), so a node on that stream trims it; this is the tick that
		// began on a verdict from before the log was built again.
		return statelog.Position{}, fmt.Errorf("this node's rows are of the stream created %s and the log's "+
			"was created %s, so it neither publishes a floor there nor purges until it is on that one",
			statelog.ConfirmationOf(keyed), statelog.ConfirmationOf(stats.CreatedAt))
	}

	if shared.damaged[name] != nil && running.domain.ClaimsIdentity() && shared.upTo[name] > generation {
		// THE ROW MAY BE OF THAT GENERATION, and one of this node's would hide it ([nextFloor]). A
		// peer that stands there writes it, or its eviction leaves this node to.
		return statelog.Position{}, fmt.Errorf("its row %s is damaged, and the fleet is past this node's generation %d "+
			"or can't be told not to be, so this tick neither writes the row anew nor purges: %w",
			coord.FloorKey(name), generation, shared.damaged[name])
	}

	in := statelog.TrimInputs{
		Generation: generation,
		// ONE READING of the fleet's time, the one its taker stamped the
		// backup point on, so the term's judgement and its words agree.
		FleetTime:       r.fleetTime.Pinned(),
		CountedReadable: shared.readable && shared.holdersUnknown == "",
		CountedUnknown:  shared.holdersUnknown,
		HoldsReadable:   true,
		BackupMaxAge:    r.cfg.BackupMaxAge(),
		BackupAcked:     r.cfg.Floor() == config.BackupFloorOperator,
		HoldStale:       statelog.TrimHoldStale,
		EachOwn:         !running.domain.ClaimsIdentity(),
		LogEnd:          stats.LastSeq,
		StreamCreatedAt: stats.CreatedAt,
	}
	// AN UNREAD LOG'S TOMBSTONES ARE NONE HERE, which is the conservative
	// direction for the trim: a node it could not establish was gone stays
	// counted. The report is the one reader that has to say so as well.
	tombs, _ := r.tombstones(ctx, running, generation)
	in.Counted = shared.counted(running, clock, tombs)
	in.Holds = holdsFor(shared.holds, shared.silent, running.spec.Name)
	in.BackupFloor, in.BackupAt, in.BackupFloorGen, in.HasBackupFloor =
		r.backupTerm(shared.backups, running.spec.Name, shared.upTo[name], in.EachOwn)
	in.FeedAckFloor, in.HasFeed, in.FeedReadable = r.feedTerm(ctx, running)
	in.AgeFloor, err = firstSince(ctx, running.log, running.spec.Replay, stats, clock.At().Add(-r.cfg.MinAge()))
	if err != nil {
		in.AgeUnread = err.Error()
	}

	ends := statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}
	decision, edge := decideTrim(in, ends, func(to uint64) (trimEdge, error) {
		return r.edgeOf(ctx, running, to)
	})
	r.gauges(name, statelog.ReservationOf(running.domain), stats, decision, shared)
	first, err := r.apply(ctx, running.log, running.domain, generation, decision, ends,
		stats.CreatedAt, edge, shared)
	if err != nil {
		return statelog.Position{}, err
	}
	return statelog.Position{Stream: running.spec.Name, Generation: generation, Seq: first}, nil
}

// sweepTarget is one log a tick sweeps the anchors of, and the floor
// [retention.domain] answered for it.
type sweepTarget struct {
	running *runningLog
	below   statelog.Position
}

// sweepAnchors appends, on every trimmed log that writes anchors, the records
// that remove the anchors this node's copy holds below what the log no longer
// holds: one per [statelog.AnchorsPerTrimmedRecord], at most
// [statelog.TrimmedRecordsPerSweep] a log a tick, none where none lie below.
// A RECORD AND NEVER A DELETE: anchors are replicated-estate state, which every
// node's applier removes in the transaction that applies the record. Paced ON
// THIS NODE'S OWN APPLIER, one record committed before the next, so a behind
// holder appends nothing ([statelog.PlanSweep], [statelog.SweepPlan]). ALL
// INSIDE ONE [statelog.AlarmInterval], counted first ([runSweeps],
// [anchorSweepDeadline]). A FAILURE DOES NOT FAIL THE TICK: a kept anchor costs
// its next write one refused append, never a lost update; the next count retries.
func (r *retention) sweepAnchors(ctx context.Context, targets []sweepTarget) {
	deadline := time.Now().Add(anchorSweepDeadline)
	counting, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var counted []countedSweep
	for _, target := range targets {
		deps, sweeps := r.sweepDeps(target.running)
		if !sweeps {
			continue
		}
		name := target.running.domain.Name()
		plan, err := statelog.PlanSweep(counting, deps, target.below)
		if err != nil {
			log.WarnContext(ctx, "retention_anchor_sweep_failed", "domain", name,
				"generation", target.below.Generation, "below", target.below.Seq,
				"records", 0, "err", err)
			continue
		}
		counted = append(counted, countedSweep{domain: name, below: target.below, plan: plan})
	}
	runSweeps(ctx, deadline, time.Now, counted)
}

// anchorSweepDeadline is how long a tick's anchor sweeps may take together,
// counts and appends alike: ONE [statelog.AlarmInterval], ten seconds.
//
// The sweeps run on the trim's own goroutine ([retention.run]), each paced on
// this node's applier, so the bound limits the work every OTHER data node is
// handed on its one write lane: a node k times slower is left at most about
// k − 1 bounds behind when the sweep ends ([statelog.SweepPlan.Sweep]), under
// [statelog.StallGrace], the lag `apply_lag` names, for any node up to six times
// slower. A longer bound queues more before a slower node's own writes; a
// shorter one only drains a backlog slower, and binds only on a large table
// (the drain arithmetic is [statelog.TrimmedRecordsPerSweep]'s).
const anchorSweepDeadline = statelog.AlarmInterval

// countedSweep is one log's anchor sweep, counted, as [runSweeps] schedules
// it.
type countedSweep struct {
	domain string
	below  statelog.Position
	plan   anchorSweep
}

// anchorSweep is what [runSweeps] asks of a counted sweep: how many records
// it appends, and to append them within a budget — [statelog.SweepPlan].
type anchorSweep interface {
	Records() int
	Sweep(ctx context.Context, budget time.Duration) (statelog.Swept, error)
}

// runSweeps appends every counted sweep that has records to append, in order,
// each within an equal share of what is left before deadline among the sweeps
// still to run.
//
// SHARED AMONG THE LOGS WITH ANYTHING TO SWEEP, AND COUNTED FIRST: an equal
// share for every anchor-writing log spends a share on each idle one, so every
// further such log would cut the others' sweeps, a company with no repositories
// included. Counted first, an idle log costs the others its count and nothing
// more. SHARED rather than first come: what one sweep leaves unspent goes to
// the sweeps after it, and a backlog on an early log never takes the whole
// interval from a later one.
func runSweeps(ctx context.Context, deadline time.Time, now func() time.Time, counted []countedSweep) {
	var busy []countedSweep
	for _, c := range counted {
		if c.plan.Records() > 0 {
			busy = append(busy, c)
		}
	}
	for i, c := range busy {
		budget := deadline.Sub(now()) / time.Duration(len(busy)-i)
		if budget <= 0 {
			// THE COUNTS SPENT THE INTERVAL: every copy was slow to reach
			// its log's end. Nothing is appended past the bound, and the
			// next tick counts again.
			log.WarnContext(ctx, "retention_anchor_sweep_failed", "domain", c.domain,
				"generation", c.below.Generation, "below", c.below.Seq, "records", 0,
				"err", fmt.Errorf("the %v a tick's anchor sweeps share was spent "+
					"counting the logs' anchors, so none is left to append %d "+
					"record(s) in", anchorSweepDeadline, c.plan.Records()))
			continue
		}
		swept, err := c.plan.Sweep(ctx, budget)
		if err != nil {
			log.WarnContext(ctx, "retention_anchor_sweep_failed", "domain", c.domain,
				"generation", c.below.Generation, "below", c.below.Seq, "records", swept.Records,
				"err", err)
			continue
		}
		if swept.Records > 0 {
			log.InfoContext(ctx, "retention_anchors_swept", "domain", c.domain,
				"generation", c.below.Generation, "below", c.below.Seq, "records", swept.Records,
				"more_remain", swept.Remain)
		}
	}
}

// sweepDeps is what running's anchor sweep is handed, or false for a log the
// trim sweeps nothing on: one that writes no anchor, which has no trimmed
// record, or a node with no copy of the estate to count from.
func (r *retention) sweepDeps(running *runningLog) (statelog.SweepDeps, bool) {
	encode := trimmedEncoder(running.domain)
	if encode == nil || r.estate == nil {
		return statelog.SweepDeps{}, false
	}
	deps := statelog.SweepDeps{
		Domain: running.domain, Spec: running.spec,
		Log: r.state.watchesEnd(running.log, running.domain.Name(), running.runner),
		Ends: func(ctx context.Context) (statelog.LogEnds, error) {
			first, last, err := running.log.Bounds(ctx)
			return statelog.LogEnds{First: first, Last: last}, err
		},
		Runner: running.runner,
		// SIGNED WITH THE LOG'S OWN SIGNER, the one its reanchor and its
		// read index's barriers are: every applier opens a record's frame
		// before it reads one, so a trimmed record nobody signed would be
		// refused on every node and its anchors kept for good.
		Signer: running.signer,
		Encode: encode, DB: r.estate(), Writer: r.nodeID, Evicted: running.evicted,
	}
	// NEVER A NIL *Reserve IN THE INTERFACE: a domain that keeps none is
	// handed none, which the sweep tells apart from one that forgot it.
	if running.reserve != nil {
		deps.Admission = running.reserve
	}
	return deps, true
}

// apply publishes what one tick decided, then purges. THE FLOOR IS PUBLISHED
// BEFORE THE PURGE IT LICENSES; one that could not be published licenses
// nothing. The write fence clears an expectation of zero against this floor
// ([statelog]'s floor theorem, clause (ii)), which needs every record ever
// removed to sit below the floor a writer reads. Purged first, a node the purge
// left behind is cleared against the old number, and a publish that then FAILS
// keeps that window open. The opposite failure (published, purge fails or the
// process dies) is safe: a node the tick counted is never below what it
// licensed, and one it did not count catches up by replay, refusing reads as
// `behind` meanwhile ([statelog.FloorReplaying]). It answers the log's first
// surviving sequence, the floor [retention.sweepAnchors] removes below.
func (r *retention) apply(ctx context.Context, stream *jetstream.DomainLog, domain statelog.Domain,
	generation uint32, decision statelog.TrimDecision, ends statelog.LogEnds, created time.Time, edge trimEdge,
	shared fleetInputs) (uint64, error) {

	if err := r.publish(ctx, domain, generation, decision, ends, created, edge, shared); err != nil {
		return 0, err
	}
	if !removes(decision, ends) {
		return ends.First, nil
	}
	held, err := r.heldSince(ctx, domain, generation, ends, created, shared)
	if err != nil {
		return 0, err
	}
	held.To = min(held.To, decision.To)
	if !removes(held, ends) {
		return ends.First, nil
	}
	if err = r.rowStands(ctx, domain.Name(), shared.at); err != nil {
		return 0, err
	}
	if err = stream.Purge(ctx, held.To); err != nil {
		return 0, fmt.Errorf("purge below %d: %w", held.To, err)
	}
	log.InfoContext(ctx, "retention_trimmed", "domain", domain.Name(),
		"trim_to", held.To, "was", ends.First, "generation", generation)
	return held.To, nil
}

// rowStands is nil while name's row is the one this node's tick at at published. A PURGE GOES BY THE ROW THAT STANDS: once
// that one was damaged or removed, another holder's tick writes one from a log that still has everything, which says that
// nothing was removed, and the purge would make that untrue for good. The next tick publishes again and purges then.
func (r *retention) rowStands(ctx context.Context, name string, at time.Time) error {
	row, found, err := r.fleet.Floor(ctx, name)
	switch {
	case err != nil:
		return fmt.Errorf("read the row this tick published again before the purge, so nothing is purged: %w", err)
	case !found || row.By != r.nodeID || !row.At.Equal(at):
		return fmt.Errorf("its row %s isn't the one this tick published any more, so nothing is purged until the next one",
			coord.FloorKey(name))
	}
	return nil
}

// heldSince is what the holds, and the nodes that went back since, permit once the floor is published. A HOLDER PUTS ITS
// HOLD AND THEN READS THE FLOOR, so of the two one always sees the other: a hold put after this tick listed them is found
// here, and one put later than that finds the floor ([stateLog.stillUsable], [stateLog.ownSnapshotFits]). THE POSITIONS ARE
// LISTED AFTER THE HOLDS: a holder releases its own once its row says where it stands now, so whichever hold is gone by
// then left that row.
func (r *retention) heldSince(ctx context.Context, domain statelog.Domain, generation uint32, ends statelog.LogEnds,
	created time.Time, shared fleetInputs) (statelog.TrimDecision, error) {

	holds, err := r.fleet.Holds(ctx)
	if err != nil {
		return statelog.TrimDecision{}, fmt.Errorf("read the trim holds again before the purge: %w", err)
	}
	rows, unread, err := r.fleet.ReadablePositions(ctx)
	if err != nil {
		return statelog.TrimDecision{}, fmt.Errorf("read where the nodes stand again before the purge: %w", err)
	}
	silent := map[string]time.Duration{}
	for _, was := range shared.holds {
		for _, now := range holds {
			if now.Owner == was.Owner && now.Revision == was.Revision {
				silent[was.Owner] = shared.silent[was.Owner] // one renewed since is no crashed holder's
			}
		}
	}
	return statelog.TrimInputs{Generation: generation, HoldsReadable: true, HoldStale: statelog.TrimHoldStale,
		EachOwn: !domain.ClaimsIdentity(), LogEnd: ends.Last, StreamCreatedAt: created, CountedReadable: true,
		Counted: wentBack(reportedBeside(shared.positions, shared.unread, domain.Name()),
			reportedBeside(rows, unread, domain.Name())),
		Holds: holdsFor(holds, silent, domain.Stream().Name)}.Held(), nil
}

// wentBack is every node of now that was doesn't have as low: its rows are others since, or it has some for the first
// time, or its row can't be read since, or reads again. The rest are the tick's own to count.
func wentBack(was, now []statelog.NodePosition) []statelog.NodePosition {
	return slices.DeleteFunc(slices.Clone(now), func(n statelog.NodePosition) bool {
		i := slices.IndexFunc(was, func(w statelog.NodePosition) bool { return w.NodeID == n.NodeID })
		return i >= 0 && n.Unread == was[i].Unread && n.Seq >= was[i].Seq && n.Generation == was[i].Generation && sameStream(n.StreamCreatedAt, was[i].StreamCreatedAt)
	})
}

// nextFloor is the [coord.TrimFloor.Floor] a tick publishes, and the generation it
// publishes it at: the previous row's floor, raised to what this tick licenses and
// to the log's own first sequence. Never lowered: what was removed is gone, and a
// lower floor would tell a node that lacks it that it holds everything.
//
// A LOWER generation's row is not carried: its sequences name a dead number space. A
// HIGHER one's refuses: publishing over it would put a floor nobody on the live
// generation can read where theirs was ([floorFor]). But on a log each node
// re-anchors for itself (eachOwn) a higher row is carried, at its generation, unless
// it stands past the log's end: that one is from before the log came back shorter,
// whichever node's generation it has, and no node would ever reach it. One past the
// end is not: a log purged empty begins there.
func nextFloor(previous coord.TrimFloor, had, eachOwn bool, generation uint32, to uint64, ends statelog.LogEnds) (
	floor uint64, at uint32, err error) {

	floor = max(to, ends.First)
	switch {
	case !had || previous.Generation < generation:
	case eachOwn && previous.Floor > ends.Last+1:
		return floor, previous.Generation, nil
	case previous.Generation > generation && !eachOwn:
		return 0, 0, fmt.Errorf("the published floor for %s is at generation %d and "+
			"this node is on %d — its positions name a sequence space the fleet "+
			"has left, so it neither publishes over that floor nor purges",
			previous.Domain, previous.Generation, generation)
	default:
		return max(floor, previous.Floor), previous.Generation, nil
	}
	return floor, generation, nil
}

// removes reports whether the tick purges anything: it is not blocked, and the log
// starts below what it permits.
func removes(decision statelog.TrimDecision, ends statelog.LogEnds) bool {
	return !decision.Blocked() && decision.To > ends.First
}

// trimEdge is what a trim says of the records on both sides of where it leaves the log
// ([coord.TrimFloor.RemovedAt], [coord.TrimFloor.LeftAt]), zero for nothing.
type trimEdge struct {
	// removed is the instant of the newest record it removes on a log that claims no
	// identity, and on every other that of the ONE right below the edge, none where the broker
	// lost it. The record before it would be another than the one rows ending there read.
	removed time.Time
	// left is, on every other log, that of the record at the edge.
	left time.Time
	// opened is there what opened this node's generation ([statelog.OpenedOn]).
	opened statelog.Opener
}

// edgeOf is that of this node's trim of running's log up to to. ITS OPENER IS READ LAST, once the
// record it leaves was, so that a restore in between can't have the row say both of one log.
func (r *retention) edgeOf(ctx context.Context, running *runningLog, to uint64) (trimEdge, error) {
	edge, err := edgeAt(ctx, running.log, running.domain, to)
	if err == nil && running.domain.ClaimsIdentity() {
		edge.opened, err = statelog.OpenedOn(ctx, r.estate(), running.log, running.spec.Name)
	}
	return edge, err
}

// edgeAt is what the log says of a trim up to to.
func edgeAt(ctx context.Context, log *jetstream.DomainLog, domain statelog.Domain, to uint64) (edge trimEdge, err error) {
	if !domain.ClaimsIdentity() {
		edge.removed, _, err = log.Before(ctx, to)
		return edge, err
	}
	for seq, at := range map[uint64]*time.Time{to - 1: &edge.removed, to: &edge.left} {
		_, _, storedAt, held, err := log.At(ctx, seq)
		if err != nil {
			return trimEdge{}, err
		}
		if held {
			*at = storedAt
		}
	}
	return edge, nil
}

// decideTrim is what a tick may remove by in's terms, and what find ([edgeAt]) answers
// of it for the point they permit. ONE IT CANNOT READ BLOCKS as the age term, published like
// any block: a purge whose row did not say it would hide a restored log from the rows it was
// trimmed past.
//
// THE NEWEST RECORD STAYS: it alone shows whether the log is still the one some rows were of, and
// what the row says of it is held to the first record left. The applied term keeps it where the
// terms were judged by the end the purge goes by. A purge can't be taken back, so this holds
// where they were judged by another.
func decideTrim(in statelog.TrimInputs, ends statelog.LogEnds,
	find func(to uint64) (trimEdge, error)) (statelog.TrimDecision, trimEdge) {

	decision := statelog.Trim(in.Terms())
	if decision.To > ends.Last {
		decision.To = max(ends.First, ends.Last)
	}
	if !removes(decision, ends) {
		return decision, trimEdge{}
	}
	edge, err := find(decision.To)
	if err != nil {
		in.AgeUnread = fmt.Sprintf("what a trim up to %d leaves and removes could not be read: %v", decision.To, err)
		return statelog.Trim(in.Terms()), trimEdge{}
	}
	return decision, edge
}

// nextRemoved is what a tick publishes of the stream created at created
// ([coord.TrimFloor.Removed]) with its instants, edge being what [edgeAt] answered of what it
// purges: that, or what an earlier tick did of the same stream. The stream is named also where
// nothing was removed.
//
// EXACT is a log whose instant is of the record right below what is named. It goes unsaid
// where that isn't the one this tick purges last, or the log holds that sequence again: a
// restore brought it back lower, and what is written there now is another record.
//
// ALL BELOW THE LOG'S START where previous does not say: no row (had is false), which somebody
// may have removed, one that names no stream, or one of a log that came back shorter since
// ([nextFloor]). With one of a stream deleted since, no tick has removed any.
func nextRemoved(previous coord.TrimFloor, had, exact bool, decision statelog.TrimDecision, ends statelog.LogEnds,
	created time.Time, edge trimEdge) (removed uint64, at trimEdge, from time.Time) {

	switch {
	case had && ofAnotherStream(previous, created):
	case had && !previous.RemovedFrom.IsZero() && previous.Removed <= ends.Last+1:
		if removed = previous.Removed; !exact || ends.First >= removed {
			at = trimEdge{previous.RemovedAt, previous.LeftAt,
				statelog.Opener{Seq: previous.OpenedSeq, StoredAt: previous.OpenedAt}}
		}
	case ends.First > 1:
		removed = ends.First
	}
	if removes(decision, ends) {
		removed = max(removed, decision.To)
		switch {
		case exact && removed > decision.To:
			at = trimEdge{}
		case exact || edge.removed.After(at.removed):
			at = edge
		}
	}
	return removed, at, created.UTC()
}

// unpurgedSince is [coord.TrimFloor.UnpurgedSince] for the row a tick is about to
// publish over previous (had): since the first tick whose purge the log shows
// nothing of. A log that starts at or past what previous permitted was purged,
// and a tick that permits nothing has nothing to remove. A row of an older
// build carries no instant, so the count begins again after one.
func unpurgedSince(previous coord.TrimFloor, had bool, row coord.TrimFloor, ends statelog.LogEnds) time.Time {
	switch {
	case !had || row.Blocked() || previous.Generation != row.Generation || previous.TrimTo <= ends.First:
		return time.Time{}
	case !previous.UnpurgedSince.IsZero():
		return previous.UnpurgedSince
	}
	return previous.At
}

// publish writes what this tick concluded.
//
// THE ONE PIECE OF STATE THAT SURVIVES A LEASE HANDOVER is `blocked_since`,
// and it is carried through the register rather than in memory for exactly
// that reason: the duty moves, and a value held by the holder would reset on
// every flap — so `trim_blocked`, which fires only once a block has outlived
// the `min_age` window, would never be reached on a fleet whose lease moved
// even once a week, which is the bug the field exists to close. The floor is
// the other, and it is carried for the reason [nextFloor] gives.
func (r *retention) publish(ctx context.Context, domain statelog.Domain, generation uint32,
	decision statelog.TrimDecision, ends statelog.LogEnds, created time.Time, edge trimEdge, shared fleetInputs) error {

	name := domain.Name()
	previous, had := shared.previous[name]
	read := previous.Version
	removed, at, removedFrom := nextRemoved(previous, had, domain.ClaimsIdentity(), decision, ends, created, edge)
	if ofAnotherStream(previous, created) {
		// NOTHING OF IT IS THIS LOG'S: neither its floor nor how long its trim was blocked.
		previous, had = coord.TrimFloor{}, false
	}
	floor, floorGen, err := nextFloor(previous, had, !domain.ClaimsIdentity(), generation, decision.To, ends)
	if err != nil {
		return err
	}
	row := coord.TrimFloor{
		Domain:     name,
		Generation: floorGen,
		TrimTo:     decision.To,
		Floor:      floor,
		BlockedBy:  string(decision.BlockedBy),
		At:         shared.at,
		By:         r.nodeID,
		Removed:    removed, RemovedAt: at.removed, LeftAt: at.left, RemovedFrom: removedFrom,
		OpenedSeq: at.opened.Seq, OpenedAt: at.opened.StoredAt,
		Version: read,
	}
	for _, t := range decision.Terms {
		row.Terms = append(row.Terms, coord.TrimTerm{
			Name: string(t.Name), Seq: t.Seq, Known: t.Known,
			Absent: t.Absent, Detail: coord.FitText(t.Detail, coord.MaxTrimDetailBytes),
		})
	}
	switch {
	case !decision.Blocked():
		// NOT BLOCKED IS NOT "blocked since now": the field is only
		// meaningful while something is stopping the trim, and leaving
		// a stale instant on an advancing domain would age into an
		// alarm on a healthy fleet.
		row.BlockedSince = time.Time{}
	case had && previous.Blocked() && !previous.BlockedSince.IsZero():
		// STILL BLOCKED, so the clock keeps running — and it keeps
		// running ACROSS A CHANGE OF TERM, deliberately. A fleet whose
		// blocking term rotates between `applied` and `backup_floor`
		// while the trim goes nowhere has been blocked throughout, and
		// restarting the clock on each rotation would hide the longest
		// outages behind the noisiest ones.
		//
		// There is no third case comparing the POINT, because there is
		// no point to compare: [statelog.Trim] reports Blocked exactly
		// when it permits removing up to zero, so a blocked tick's
		// TrimTo is always 0 and a "blocked further along than last
		// time" state does not exist.
		row.BlockedSince = previous.BlockedSince
	default:
		row.BlockedSince = shared.at
	}
	row.UnpurgedSince = unpurgedSince(previous, had, row, ends)
	written, err := r.fleet.PutFloor(ctx, row)
	if err != nil {
		return fmt.Errorf("publish the trim floor: %w", err)
	}
	if !written {
		// No fault, and no alarm: those go by a row that stays as it is ([trimWatch]).
		return fmt.Errorf("its row %s changed since this tick read it, most likely by another node's trim, whose word stands: "+
			"nothing is purged, and the next tick reads the row anew",
			coord.FloorKey(name))
	}
	if was := shared.damaged[name]; was != nil {
		r.logs().WarnContext(ctx, "retention_trim_row_replaced", "domain", name, "key", coord.FloorKey(name),
			"floor", row.Floor, "removed", row.Removed, "was", was.Error(),
			"detail", "something other than the engine wrote what was there")
	}
	r.sayBlock(ctx, name, previous, had, decision, row)
	return nil
}

// sayBlock logs a domain's block when it starts, when the term holding it
// changes, and when it ends, never on a tick that changed none of those.
//
// Transitions, not a line per tick: a blocked trim is a state a healthy fleet
// lives in for weeks (a fresh deployment awaits its first backup and donors; a
// log nobody writes to stays at position zero), so a WARN per tick is noise.
// Whether a block COSTS something is the `trim_blocked` alarm's question. FROM
// THE PUBLISHED ROW, not memory: a duty holder that took over mid-block says
// nothing about a block that did not start on its watch. BOTH AT WARN, so a
// filter that shows a block's start shows its end; splitting by term leaves a
// WARN start with an INFO end when a block changes term.
func (r *retention) sayBlock(ctx context.Context, name string,
	previous coord.TrimFloor, had bool, decision statelog.TrimDecision,
	row coord.TrimFloor) {

	wasBlocked := had && previous.Blocked()
	switch {
	case decision.Blocked() &&
		(!wasBlocked || previous.BlockedBy != string(decision.BlockedBy)):
		attrs := []any{"domain", name, "term", decision.BlockedBy,
			"detail", decision.Detail, "blocked_since", row.BlockedSince}
		if wasBlocked {
			// THE CLOCK DID NOT RESTART — see [retention.publish] —
			// so the line says which term held the block before.
			attrs = append(attrs, "was", previous.BlockedBy)
		}
		r.logs().WarnContext(ctx, "retention_trim_blocked", attrs...)
	case !decision.Blocked() && wasBlocked:
		attrs := []any{"domain", name, "was", previous.BlockedBy,
			"trim_to", decision.To}
		if !previous.BlockedSince.IsZero() {
			attrs = append(attrs, "for",
				row.At.Sub(previous.BlockedSince).Round(time.Second).String())
		}
		r.logs().WarnContext(ctx, "retention_trim_unblocked", attrs...)
	}
}

// logs is where the trim speaks: the package's own logger, or a case's.
func (r *retention) logs() *slog.Logger {
	if r.logger != nil {
		return r.logger
	}
	return log
}

// reportedBeside is [reportedPositions] and the nodes in unread, whose row can't be read: each may be on any log,
// at no known place.
func reportedBeside(rows []coord.NodePositions, unread []string, domain string) []statelog.NodePosition {
	out := reportedPositions(rows, domain)
	for _, node := range unread {
		out = append(out, statelog.NodePosition{NodeID: node, Unread: true})
	}
	return out
}

// reportedPositions is every node's committed position on one log, keyed as
// the register keys it: every register row that names the log.
func reportedPositions(rows []coord.NodePositions, domain string) []statelog.NodePosition {
	out := make([]statelog.NodePosition, 0, len(rows))
	for _, row := range rows {
		at, runs := row.Domains[domain]
		if !runs {
			// A NODE THAT DOES NOT RUN THIS DOMAIN IS NOT A NODE AT
			// POSITION ZERO. Counting it would pin every domain at
			// the floor of the fleet's least-configured node.
			continue
		}
		out = append(out, statelog.NodePosition{
			NodeID: row.NodeID, Generation: at.Generation, Seq: at.Seq, Unplaced: at.Unplaced,
			StreamCreatedAt: at.StreamCreatedAt, LogDiverged: at.LogDiverged,
			SnapshotSeq: at.SnapshotSeq,
			// FROM THE INSTANT RATHER THAN THE SEQUENCE. A snapshot
			// taken while a domain's log was still empty covers it
			// at position zero, which is a real artefact a joiner
			// can adopt — and reading "has none" off the sequence
			// would leave a fleet's newest domain permanently one
			// donor short of trimming any of the others.
			HasSnapshot: !at.SnapshotAt.IsZero(),
			// AND THE GENERATION THAT SEQUENCE BELONGS TO, which is
			// not this row's own: a position is republished every
			// ten seconds and a snapshot taken once a day, so after
			// a reanchor the row sits on the new generation while
			// its artefact still names the old one.
			SnapshotGeneration: at.SnapshotGeneration,
			At:                 row.At,
		})
	}
	return out
}

// holdsFor is every live pin on one domain's log, each with how long the trim
// has watched it stand unrenewed (silent, by owner).
//
// BY STREAM NAME, because that is [coord.TrimHold.Streams]' key space — a hold
// is a pin on a log, and both the backup and a joining node state theirs from
// `statelog_cursor`, which is keyed on the stream.
func holdsFor(holds []coord.TrimHold, silent map[string]time.Duration, stream string) []statelog.Hold {
	out := make([]statelog.Hold, 0, len(holds))
	for _, hold := range holds {
		at, pins := hold.Streams[stream]
		if !pins {
			continue
		}
		out = append(out, statelog.Hold{
			Owner: hold.Owner, Generation: at.Generation, Seq: at.Seq,
			Silent: silent[hold.Owner],
		})
	}
	return out
}

// backupTerm is the newest backup's reach in one domain's log, under whichever
// policy the operator declared. BY STREAM NAME, for [holdsFor]'s reason.
//
// The two policies differ in WHICH rows count and in nothing else: `engine`
// follows the copies this fleet's own nodes wrote and verified, `operator`
// follows the acknowledgement a person gave once the copy left the host — a
// fact the engine cannot see for itself.
func (r *retention) backupTerm(points []coord.BackupPoint, stream string, present uint32, eachOwn bool) (
	seq uint64, at fleettime.Proved, generation uint32, have bool) {

	newest, ok := r.newestCounted(points, stream, present, eachOwn)
	if !ok {
		// NO COUNTED BACKUP COVERS THIS LOG, which is not a backup at
		// sequence zero — it is no backup of this domain at all, which
		// blocks. The distinction is the whole reason the term is
		// three-valued.
		return 0, fleettime.Proved{}, 0, false
	}
	reach := newest.Streams[stream]
	return reach.Seq, newest.At, reach.Generation, true
}

// newestCounted is the newest verified backup covering one log that the
// operator's policy takes the word of — the one point both the trim's backup
// term and the backup-age alarm read for that log, through
// [coord.CountedBackups] and [coord.NewestBackupOf], so the alarm can never
// age a backup the trim does not count.
//
// PER LOG, and the order of the two questions is the fix. Taking the newest
// counted point and THEN asking whether it covered the log blocked every log it
// did not: under `backup_floor: operator` an acknowledgement names one log, so
// the newest one covered the log acknowledged last and every other log's trim
// stopped, while the alarm aged that newest row and stayed green.
func (r *retention) newestCounted(points []coord.BackupPoint, stream string, present uint32,
	eachOwn bool) (coord.BackupPoint, bool) {

	return coord.NewestBackupOf(coord.CountedBackups(points,
		r.cfg.Floor() == config.BackupFloorOperator), stream, present, eachOwn)
}

// feedTerm is how far this domain's wake feed has acknowledged.
//
// THE GROUP IS THE DOMAIN'S OWN DECLARATION ([statelog.Domain.FeedGroup]),
// never a name this file knows. It read the tracker's group for every domain
// that claims identity, and on the knowledge base's log that consumer does not
// exist — so the lookup below answered "never created", the term permitted
// nothing, and that log was blocked on `feed_ack_floor` for the life of the
// deployment while its own feed acknowledged every record.
func (r *retention) feedTerm(ctx context.Context, running *runningLog) (
	seq uint64, has, readable bool) {

	group := running.domain.FeedGroup()
	if group == "" {
		// THIS DOMAIN HAS NO WAKE FEED, which is absent rather than
		// unreadable: reporting zero would block its trim for ever on a
		// term it does not have.
		return 0, false, false
	}
	floor, exists, err := running.log.GroupAckFloor(ctx, group)
	switch {
	case err != nil:
		// LOGGED HERE because the term can carry only that it is
		// unknown: the blocked-trim line names the term and not the
		// broker's answer, and without this the cause of an unreadable
		// consumer is nowhere at all.
		log.WarnContext(ctx, "retention_feed_unreadable",
			"domain", running.domain.Name(), "group", group, "err", err)
		return 0, true, false
	case !exists:
		// THE DECLARED FEED HAS NOT BEEN OPENED YET, which is a fleet
		// that has never started it rather than one whose consumer
		// could not be read. It permits nothing, because a record no
		// feed has seen is one nobody has been told about — and that is
		// exactly what the term says.
		//
		// It is also precisely what a WRONG group looks like, for ever,
		// which is why the name is the domain's declaration and
		// [Engine.feedFor] refuses a feed that opens any other.
		return 0, true, true
	}
	return floor, true, true
}

// evictionLister is what the trim asks an identity-claiming domain: every
// eviction its OWN applied rows hold, on its OWN log.
//
// DECLARED HERE, by the caller that counts nodes per log, and answered by each
// domain for itself. The trim used to call the tracker's reader for every
// identity-claiming domain with that domain's stream name — so on the pages
// log it asked the tracker's table for rows filed under the pages stream,
// found none, and counted an evicted node there for ever. [checkRegister]
// refuses a registered identity-claiming domain that does not answer this
// ([checkIdentityEntry]), and the statelogtest suite certifies that every one
// answers it correctly.
type evictionLister interface {
	Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error)
}

// The identity-claiming domains this build registers, held to the interface
// — and to the log probe a stranded node asks ([statelog.EvictionProbe]) — at
// compile time, so a reshaped method is a build failure rather than a boot
// refusal.
var (
	_ evictionLister = worklet.Domain{}
	_ evictionLister = doclet.Domain{}
	_ evictionLister = iamdomain.Domain{}
	_ evictionLister = artifactsdomain.Domain{}
	_ evictionLister = artifactdata.Domain{}
	_ evictionLister = assistantdomain.Domain{}
	_ evictionLister = chatlet.Domain{}
	_ evictionLister = executordomain.Domain{}
	_ evictionLister = gitlet.Domain{}
	_ evictionLister = accessdomain.Domain{}
	_ evictionLister = atlasdomain.Domain{}
	_ evictionLister = advisordomain.Domain{}
	_ evictionLister = emaildomain.Domain{}

	// AND EVERY ONE READS ITS GATE RECORDS OFF THE LOG — an eviction and the
	// readmission that lifts it — which [checkRegister] refuses a registered
	// identity-claiming domain for lacking.
	_ statelog.EvictionProbe = worklet.Domain{}
	_ statelog.EvictionProbe = doclet.Domain{}
	_ statelog.EvictionProbe = iamdomain.Domain{}
	_ statelog.EvictionProbe = artifactsdomain.Domain{}
	_ statelog.EvictionProbe = artifactdata.Domain{}
	_ statelog.EvictionProbe = assistantdomain.Domain{}
	_ statelog.EvictionProbe = chatlet.Domain{}
	_ statelog.EvictionProbe = executordomain.Domain{}
	_ statelog.EvictionProbe = gitlet.Domain{}
	_ statelog.EvictionProbe = accessdomain.Domain{}
	_ statelog.EvictionProbe = atlasdomain.Domain{}
	_ statelog.EvictionProbe = advisordomain.Domain{}
	_ statelog.EvictionProbe = emaildomain.Domain{}
)

// tombstones is every eviction this node has applied for one domain's log.
//
// READ FROM THE REPLICATED ROWS, not coordination: an eviction is a record on
// the log, identical on every data node, and the applier's own gate reads this
// table; a second copy would give the fleet two answers. A read failure yields
// NO tombstones, the conservative direction (an evicted node stays counted and
// pins the floor), AND SAYS SO: read is false wherever the rows were not read,
// so no tombstone is no answer about any node (a reader that took it for a
// readmission released an eviction it had just made). A domain claiming no
// identity carries no evictions and was read in full.
func (r *retention) tombstones(ctx context.Context, running *runningLog,
	generation uint32) (tombs []statelog.Tombstone, read bool) {

	on := logTombstones(ctx, r.db, running.domain, running, generation, nil)
	return on.Tombstones, on.Read
}

// evictionsInForce is [statelog.Standings.InForce] of running's log over rows, FOR NO LONGER THAN [lookTerm]:
// whoever asks goes on with them unread, and a log that has no leader answers nothing. A node that a gate nobody here can
// read hides is none of them, so it counts on: hides is those nodes.
func evictionsInForce(ctx context.Context, db *store.DB, running *runningLog,
	rows []statelog.EvictionRow) (in []statelog.EvictionRow, hides map[string]statelog.Hides, err error) {

	ctx, cancel := context.WithTimeout(ctx, lookTerm)
	defer cancel()
	standings, err := statelog.NewStandings(ctx, running.domain, running.spec, running.standing(), db.Replicated().Reader())
	if err != nil {
		return nil, nil, err
	}
	return standings.InForce(ctx, rows)
}

// logTombstones is every eviction this node has applied on domain's log, each
// stamped with generation — see [retention.tombstones], which the snapshot
// loop's count reads through too ([Engine.counted]), so the two subtract one
// set of tombstones.
//
// WHERE THESE ROWS FALL SHORT OF THE LOG ([statelog.RowsFallShort]), its own gates are asked ([statelog.Standings.InForce])
// off running, nil on a node that runs none. Not of a log that its caller has just asked and didn't hear, unheard
// saying why: they are unread, and nobody waits for it again. Its Clock is whoever's that asks.
func logTombstones(ctx context.Context, db *store.DB, domain statelog.Domain, running *runningLog,
	generation uint32, unheard error) statelog.LogEvictions {

	if !domain.ClaimsIdentity() {
		// ONLY AN IDENTITY-CLAIMING DOMAIN CARRIES EVICTIONS. A domain
		// that does not claim identity has no say in who the fleet
		// counts on its log.
		return statelog.LogEvictions{Read: true}
	}
	if db == nil {
		return statelog.LogEvictions{}
	}
	lister, ok := domain.(evictionLister)
	if !ok {
		// UNREACHABLE ON A NODE THAT BOOTED — [checkRegister] refuses
		// such a domain before anything is provisioned — and logged
		// rather than assumed, on the conservative side: nobody is
		// uncounted.
		log.ErrorContext(ctx, "retention_evictions_unlisted",
			"domain", domain.Name())
		return statelog.LogEvictions{}
	}
	rows, err := lister.Evictions(ctx, db.Replicated().Reader())
	var hides map[string]statelog.Hides
	if err == nil && running != nil && statelog.RowsFallShort(running.runner) {
		if err = unheard; err == nil {
			rows, hides, err = evictionsInForce(ctx, db, running, rows)
		}
	}
	switch {
	case errors.Is(err, store.ErrNoEstate) || errors.Is(err, context.Canceled):
		// A STOP THIS PROCESS ASKED FOR IS NOT AN UNREADABLE TABLE. The
		// replicated estate closes during shutdown and during an
		// adoption's rename, and a tick already in flight reaches it —
		// which is the honest answer rather than a fault, and logging
		// it at WARN would put a line in every clean shutdown. It is
		// still not a read.
		return statelog.LogEvictions{}
	case running != nil:
		running.evictionsSaid.says(ctx, domain.Name(), hides, err)
	case err != nil:
		log.WarnContext(ctx, "retention_evictions_unreadable",
			"domain", domain.Name(), "err", err)
	}
	if err != nil {
		unread := statelog.LogEvictions{}
		if errors.As(err, &unread.Hidden.By) {
			unread.Hidden.Everybody = true
		}
		return unread
	}
	out := statelog.LogEvictions{Tombstones: make([]statelog.Tombstone, 0, len(rows)), Read: true, Hides: hides}
	for _, row := range rows {
		if row.Back {
			// READMITTED, so there is no tombstone: the node is
			// counted again and its position pins the floor as any
			// other node's does.
			continue
		}
		out.Tombstones = append(out.Tombstones, statelog.Tombstone{
			NodeID: row.NodeID, At: row.At, By: row.By, Generation: generation,
		})
	}
	return out
}

// agedLog is what finding a log's first record of an age reads
// ([jetstream.DomainLog]).
type agedLog interface {
	Since(ctx context.Context, at time.Time) (seq uint64, storedAt time.Time, ok bool, err error)
	At(ctx context.Context, seq uint64) (subject string, payload []byte, storedAt time.Time, ok bool, err error)
}

// firstSince is the first sequence of log, whose state is stats, that holds a record
// stored at or after cutoff, on the log's clock (ADR-0210): what the age term keeps from,
// exclusive like every term's. One past the end where every record is older, or it is empty.
//
// ASKED OF THE BROKER BY INSTANT, never bisected by sequence: a log that keeps one record
// a subject has a gap wherever one was replaced, which says nothing of what lies beside it.
//
// THE RECORD RIGHT BEFORE THE ANSWER SHOWS THAT NOTHING YOUNGER WAS PASSED OVER, held and
// older: before "none" the one at the log's end, which a leader just elected may lack, and
// before any other on a STRICT log, whose holes are only ever a loss. The search goes past a
// file its leader lost, and a purge removes what it held from the members that hold it still.
func firstSince(ctx context.Context, log agedLog, replay statelog.ReplayProtocol, stats jetstream.LogStats,
	cutoff time.Time) (uint64, error) {

	if stats.LastSeq == 0 || stats.FirstSeq > stats.LastSeq {
		// EMPTY BY ITS ENDS, never by its count: none held between them is a loss.
		return stats.LastSeq + 1, nil
	}
	seq, _, ok, err := log.Since(ctx, cutoff)
	switch {
	case err != nil:
		return 0, err
	case !ok:
		seq = stats.LastSeq + 1
	case replay != statelog.ReplayStrict || seq <= stats.FirstSeq:
		return min(seq, stats.LastSeq+1), nil
	}
	_, _, storedAt, held, err := log.At(ctx, seq-1)
	switch {
	case err != nil:
		return 0, err
	case !held || !storedAt.Before(cutoff):
		return 0, fmt.Errorf("the log's leader finds nothing stored since %s before %d, and the record at %d "+
			"is not an older one it holds. It lacks records: let a stream member that holds them lead",
			cutoff.UTC().Format(time.RFC3339Nano), seq, seq-1)
	}
	return min(seq, stats.LastSeq+1), nil
}

// gauges publishes the capacity and gate figures a collector reads.
//
// Set here because this tick alone holds all of them at once (one info call,
// one evaluation, one register read); a gauge from a second fetch would
// describe a state the decision beside it was not taken against. A NIL
// RECORDER RECORDS NOTHING, a legal deployment: the report carries the numbers.
// THE HEADROOM IS OF THE CEILING ORDINARY WRITES ARE HELD TO, on a log with a
// gate reserve [statelog.Reservation.Bytes] below the broker's, from the one
// function the report and the alarm read too, so a graph reaches zero exactly
// where writes start being refused.
func (r *retention) gauges(domain string, reservation statelog.Reservation, stats jetstream.LogStats,
	decision statelog.TrimDecision, shared fleetInputs) {

	if r.metrics == nil {
		return
	}
	at := metrics.Attrs{"domain": domain}
	r.metrics.Set(metrics.StatelogLogBytes, float64(stats.Bytes), at)
	if stats.MaxBytes > 0 {
		// HEADROOM ONLY WHERE THERE IS A CEILING. A fraction of an
		// unbounded log is not zero headroom, and zero is the value the
		// one alarm an operator cannot ignore fires on.
		r.metrics.Set(metrics.StatelogLogMaxBytes, float64(stats.MaxBytes), at)
		if free := reservation.Headroom(stats.Bytes, stats.MaxBytes); free != nil {
			r.metrics.Set(metrics.StatelogLogHeadroomFraction, *free, at)
		}
	}
	blocked := 0.0
	if decision.Blocked() {
		if previous, had := shared.previous[domain]; had && !previous.BlockedSince.IsZero() {
			blocked = shared.at.Sub(previous.BlockedSince).Seconds()
		}
	}
	r.metrics.Set(metrics.StatelogTrimBlockedSeconds, blocked, at)
}
