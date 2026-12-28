package issuereport

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/queue"
)

var log = logging.Get("issuereport")

const (
	// ResendWindow is how long a report the relay accepted holds its
	// fingerprint off, company-wide: the promise "once per seven days",
	// counted from the outcome's write on the register's clock ([mayWrite]).
	ResendWindow = 7 * 24 * time.Hour
	// failedRetryAfter is how long a report the relay never accepted waits,
	// from the outcome's write on the register's clock: nothing was filed, so
	// the promise does not hold it, and a day keeps a relay's outage from
	// being retried by every node at every occurrence.
	failedRetryAfter = 24 * time.Hour
	// keptAfresh is how long a report kept in the record alone stands before an
	// occurrence writes it again: once a day while a defect goes on, so its
	// record's age says whether it still does.
	keptAfresh = 24 * time.Hour
	// sendingLease is how long a claim stands with no settle, from the instant
	// the register took it, on the register's clock: long past [maxAttempts] of
	// its requests and waits, so it only lapses on a node that died mid-send.
	// The relay then answers the retry as a duplicate.
	sendingLease = time.Hour
	// maxAttempts bounds one send, and its waits double from [retryBase] to
	// [retryCeiling]: about eight minutes in all.
	maxAttempts  = 5
	retryBase    = 30 * time.Second
	retryCeiling = 15 * time.Minute
	// retryJitter spreads a fleet's retries by a fifth, as backoff's other
	// callers do.
	retryJitter = 0.2
	// queueDepth bounds what waits for the sender. Every class at once fits;
	// past it a report is dropped, and its next occurrence offers it again.
	queueDepth = 16
	// maxTrackers bounds the subjects counted at once on this node: failures
	// alone make one, and one this many in a window is a broken company rather
	// than a detail worth keeping.
	maxTrackers = 1024
	// MaxReports bounds the records a company keeps. One record is a class at
	// one function, so they are years of defects or an engine failing
	// everywhere, and past it the oldest gives way ([Reporter.makeRoom]).
	MaxReports = 256
)

// Store is the company's record of its engine's defects, as this package uses it.
type Store interface {
	IssueReport(ctx context.Context, fingerprint string) (coord.IssueReport, bool, error)
	ListIssueReports(ctx context.Context) ([]coord.IssueReport, error)
	ClaimIssueReport(ctx context.Context, want coord.IssueReport, open func(coord.IssueReport) bool) (coord.IssueReport, bool, error)
	SettleIssueReport(ctx context.Context, r coord.IssueReport) (coord.IssueReport, bool, error)
	DeleteIssueReport(ctx context.Context, fingerprint string, version uint64) (bool, error)
	// The register's clock, which a send under way is aged on.
	coord.StoreClocks
}

// Config is what a [Reporter] runs on.
type Config struct {
	Store Store
	// Topology reads how the engine runs, when a report is built.
	Topology func(ctx context.Context) Topology
	// Origin is this binary, as [OriginOf] read it. An inert one sends nothing,
	// whatever the setting says.
	Origin Origin
	// Client sends to the relay; nil is [NewClient]'s.
	Client *http.Client
	// URL is where a report goes; "" is [RelayURL]. The company document has
	// no say in it.
	URL string
	// Fleet reads the whole fleet as the shadow needs it ([Fleet]); nil
	// shadows nothing. An error shadows as everything it could have said.
	Fleet func(ctx context.Context) (Fleet, error)
	// RetryBase replaces [retryBase] and Now the clock, for a test.
	RetryBase time.Duration
	Now       func() time.Time
}

// Reporter takes typed signals from the wired sites, and records what crosses a
// threshold for the company. Whether it is sent as well is the company's to say
// ([Reporter.SetEnabled]).
type Reporter struct {
	cfg Config
	// setting is the company's choice as this node applied it, and sends is
	// that choice on a build that may report. COUNTING GOES BY NEITHER.
	setting atomic.Bool
	sends   atomic.Bool
	sending atomic.Bool
	queue   chan pending
	// shadow is whether an environment alarm stands in the fleet ([shadowing]),
	// and moving whether it hands seats between nodes by design, both as last
	// read: true until a read answers, so an unread fleet counts nothing.
	shadow atomic.Bool
	moving atomic.Bool

	mu       sync.Mutex
	trackers map[trackerKey]*tracker
	queued   map[Fingerprint]bool
	quiet    map[Fingerprint]time.Time
	// cancelSend ends the send under way, nil where there is none.
	cancelSend context.CancelFunc
}

// New builds a reporter that counts from the start and sends nothing until
// [Reporter.SetEnabled] says so.
func New(cfg Config) *Reporter {
	if cfg.Client == nil {
		cfg.Client = NewClient()
	}
	if cfg.URL == "" {
		cfg.URL = RelayURL
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = retryBase
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	r := &Reporter{cfg: cfg, queue: make(chan pending, queueDepth), trackers: map[trackerKey]*tracker{},
		queued: map[Fingerprint]bool{}, quiet: map[Fingerprint]time.Time{}}
	r.unread()
	return r
}

// SetEnabled applies the company's setting, which says who is told of a defect:
// the company alone, or the relay as well. OFF SENDS NOTHING: a send under way is
// cancelled, and one that waited is kept in the company's record instead. On, a
// defect the company was told of alone goes at its next occurrence. An inert
// build sends nothing either way, and says so once.
func (r *Reporter) SetEnabled(on bool) {
	inert := r.Inert()
	if r.setting.Swap(on) != on && on && inert != "" {
		log.Info("issue_reports_inert", "reason", string(inert),
			"detail", "the setting is on and this build sends no report: only a release, the image of "+
				"main, a clean build from this repository's commit or a go install does")
	}
	sends := on && inert == ""
	if r.sends.Swap(sends) == sends {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if sends {
		clear(r.quiet)
	} else if r.cancelSend != nil {
		r.cancelSend()
	}
}

// Enabled reports the company's setting as this node applied it.
func (r *Reporter) Enabled() bool { return r.setting.Load() }

// Sending reports whether [Reporter.Run] is running: a reporter nothing drains
// detects, and neither records nor sends.
func (r *Reporter) Sending() bool { return r.sending.Load() }

// Inert is why this binary sends no report, "" for one that may.
func (r *Reporter) Inert() InertReason { return r.cfg.Origin.InertReason() }

// Signal is one failure a wired site saw. ITS SUBJECT IS HASHED BEFORE IT IS
// KEPT and no report has a field for it, so a seat or a conversation can be
// told apart here and named nowhere.
type Signal struct {
	Class Class
	// Subject is what the threshold counts per: a seat, a conversation.
	Subject string
	// Kind is what makes two failures the same one; another kind starts over.
	Kind string
	// Location is the function, where the signal knows better than the catalogue.
	Location Location
	// Frames is the stack under it, innermost first, for a class that takes them.
	Frames  []Frame
	Harness *Harness
	Facts   map[FactKey]FactValue
	// Shadowed says an outage of the environment can cause this failure, so
	// it counts nothing while an environment alarm stands. Never a panic.
	Shadowed bool
	// Held says the report is kept in the company's own record and never sent:
	// a defect anybody could raise at will goes through SECURITY.md.
	Held bool
	// Once says this one occurrence crosses the class's threshold: a failure
	// that has already exhausted every retry the threshold stands for.
	Once bool
	// HandBack says this is a delivery handed back, which a fleet moving
	// seats does by design: it counts nothing while one is ([Fleet.Moving]).
	HandBack bool
}

type trackerKey struct {
	class   Class
	subject [sha256.Size]byte
}

type tracker struct {
	kind        string
	count       int
	first, last time.Time
}

// pending is an occurrence past its threshold, waiting for the sender.
type pending struct {
	entry       Entry
	at          Location
	frames      []Frame
	harness     *Harness
	facts       map[FactKey]FactValue
	held        bool
	count       int
	first, last time.Time
	fingerprint Fingerprint
}

// Observe takes a signal. It never blocks and never fails: a report is not
// worth a moment of a turn.
func (r *Reporter) Observe(_ context.Context, s Signal) {
	defer quietly("observe")
	entry, ok := entryOf(s.Class)
	if !ok {
		return
	}
	now := r.cfg.Now()
	key := trackerKey{class: s.Class, subject: sha256.Sum256([]byte(s.Subject))}

	r.mu.Lock()
	defer r.mu.Unlock()
	// A SHADOWED FAILURE IS NOT IN A ROW: the environment alarm standing
	// names its cause, and the row starts again once it clears.
	if (s.Shadowed && r.shadow.Load()) || (s.HandBack && r.moving.Load()) {
		delete(r.trackers, key)
		return
	}
	t := r.trackers[key]
	if t == nil || t.kind != s.Kind || now.Sub(t.first) > entry.Threshold.Window() {
		if t == nil && len(r.trackers) >= maxTrackers && !r.evictLocked(now) {
			return
		}
		t = &tracker{kind: s.Kind, first: now}
		r.trackers[key] = t
	}
	t.count++
	t.last = now
	if t.count < entry.Threshold.Count && !s.Once {
		return
	}
	component, at := entry.placeOf(s.Location)
	fingerprint := entry.fingerprintOf(component, at.Site, s.Harness, s.Facts)
	if r.queued[fingerprint] || now.Before(r.quiet[fingerprint]) {
		return
	}
	select {
	case r.queue <- pending{entry: entry, at: at, frames: s.Frames, harness: s.Harness, facts: s.Facts,
		held: s.Held, count: t.count, first: t.first, last: t.last, fingerprint: fingerprint}:
		r.queued[fingerprint] = true
	default:
		log.Debug("issue_report_queue_full", "class", string(entry.ID))
	}
}

// Passed is a subject's success: its failures are no longer in a row.
func (r *Reporter) Passed(_ context.Context, class Class, subject string) {
	key := trackerKey{class: class, subject: sha256.Sum256([]byte(subject))}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.trackers, key)
}

// evictLocked frees room by dropping every tracker past its window, reporting
// whether it made any.
func (r *Reporter) evictLocked(now time.Time) bool {
	before := len(r.trackers)
	for key, t := range r.trackers {
		if entry, ok := entryOf(key.class); !ok || now.Sub(t.first) > entry.Threshold.Window() {
			delete(r.trackers, key)
		}
	}
	return len(r.trackers) < before
}

// OnPublish is the publish listener: the executor's and the turn's records are
// the real failure paths, and each is typed already. It runs in the publisher's
// goroutine, and reads no more than the type of an event that is none of them. A
// panic does not come this way: [Reporter.Panicked] takes every one the engine contains.
func (r *Reporter) OnPublish(ctx context.Context, _ string, ev *events.Event) {
	defer quietly("publish")
	if ev == nil {
		return
	}
	switch data := ev.Data.(type) {
	case *types.ExecutorCollected:
		r.onCollected(ctx, *data)
	case *types.AgentTurnCompleted:
		r.onTurnCompleted(ctx, *data)
	case *types.ExecutorFailed:
		r.onExecutorFailed(ctx, *data)
	}
}

func (r *Reporter) onCollected(ctx context.Context, rec types.ExecutorCollected) {
	session := sessionOf(rec)
	if !rec.Failed {
		if rec.Notes == "" {
			r.Passed(ctx, ClassContextExhaustedLoop, session)
		}
		return
	}
	if rec.ErrorKind != types.ExecutorErrorContextExhausted || rec.ConversationKey == "" {
		r.Passed(ctx, ClassContextExhaustedLoop, session)
		return
	}
	facts := map[FactKey]FactValue{
		FactSessionSizeBucket: enumFact(SizeBucket(rec.SessionTakenBytes)),
		FactSessionContinued:  boolFact(rec.HarnessSessionContinued),
	}
	// The window the run's harness reported, where it reported one a harness may.
	if rec.ContextWindowTokens > 0 && rec.ContextWindowTokens <= maxWindowFact {
		facts[FactContextWindowTokens] = intFact(int64(rec.ContextWindowTokens))
	}
	r.Observe(ctx, Signal{Class: ClassContextExhaustedLoop, Subject: session,
		Kind: rec.ErrorKind, Harness: harnessOf(rec.Harness, rec.HarnessVersion), Facts: facts})
}

// sessionOf is what a context loop counts per: one seat's session in one
// conversation. A thread is shared by every seat in it, and another seat's
// success there says nothing about this seat's session.
func sessionOf(rec types.ExecutorCollected) string {
	return rec.Agent + "\x00" + rec.ConversationKey
}

func (r *Reporter) onTurnCompleted(ctx context.Context, rec types.AgentTurnCompleted) {
	switch {
	case rec.Suspended || rec.Stopped:
	case !rec.Failed || rec.ErrorKind != kindError:
		// A kind the engine attributes elsewhere, and a success, end the row.
		r.Passed(ctx, ClassFailureLoop, rec.Agent)
	default:
		r.Observe(ctx, failureAt(rec.Agent, rec.ErrorFunction, rec.ErrorFile, false))
	}
}

// failureAt is a seat's unclassified failure where its error left the engine,
// as its stamp names it: THE PLACE IS THE KIND, so a failure at another place
// starts the row again, and an unstamped one is a place of its own.
func failureAt(seat, function, file string, lost bool) Signal {
	at := LocationOf(function, file)
	return Signal{Class: ClassFailureLoop, Subject: seat, Kind: string(at.Site), Location: at,
		Facts: map[FactKey]FactValue{FactMessageLost: boolFact(lost)}, Shadowed: true, Once: lost}
}

// Panicked takes a panic the engine contained, as [panics.Observe] hands it on:
// the one path an engine.panicked report is built from, whatever site contained it.
// It runs on the recovering goroutine and never blocks.
func (r *Reporter) Panicked(p *panics.Panic) {
	defer quietly("panicked")
	if p == nil {
		return
	}
	r.Observe(context.Background(), panicSignal(p))
}

// panicSignal is a contained panic as a signal: its function, the module frames
// under it, and its scope and kind. EXPOSED, it keeps its site and drops its
// frames ([exposedPanic]). It counts per site, so one defect is one tracker
// however many seats or requests reach it.
func panicSignal(p *panics.Panic) Signal {
	at := LocationOf(p.Function(), p.File())
	frames := make([]Frame, 0, maxFrames)
	for _, f := range p.Frames {
		if len(frames) == maxFrames {
			break
		}
		if frame, ok := FrameOf(f.Function, f.File, f.Line); ok {
			frames = append(frames, frame)
		}
	}
	if exposedPanic(p, at, frames) {
		frames = nil
	}
	return Signal{Class: ClassEnginePanicked, Subject: string(at.Site), Location: at, Frames: frames,
		Facts: map[FactKey]FactValue{
			FactScope:     enumFact(string(p.Scope)),
			FactPanicKind: enumFact(string(p.Kind)),
		}}
}

// onExecutorFailed takes the endings that are the engine's own invariant. The
// other reasons are its environment or a person's act (an unreachable box, a passed
// deadline, a removed seat), or already a panic's report (resume_broken).
func (r *Reporter) onExecutorFailed(ctx context.Context, rec types.ExecutorFailed) {
	shadowed := false
	switch rec.Reason {
	case types.ExecutorFailureNoExecuteState, types.ExecutorFailureStateRetired:
	case types.ExecutorFailureSuspensionUnrecorded:
		// A coordination store that cannot record a suspension says as much with
		// an alarm, and then the store is what failed.
		shadowed = true
	case types.ExecutorFailureResumeFailing:
		// A turn whose models were out for the whole window failed too.
		if rec.ErrorKind != kindError {
			return
		}
	default:
		return
	}
	r.Observe(ctx, Signal{Class: ClassRunStranded, Subject: rec.Agent, Kind: rec.Reason, Shadowed: shadowed,
		Facts: map[FactKey]FactValue{FactReason: enumFact(rec.Reason)}})
}

// MessageLost is a seat's message going to the dead-letter subject on a failure
// nothing classified, named where its error left the engine (function and file
// as its stamp holds them, empty where none did). One is a report: the
// message's whole delivery budget is spent, and nobody was answered.
func (r *Reporter) MessageLost(ctx context.Context, seat, function, file string) {
	r.Observe(ctx, failureAt(seat, function, file, true))
}

// DeadLettered is a seat's message going to the dead-letter subject after its
// deliveries were handed back, the last for cause.
func (r *Reporter) DeadLettered(ctx context.Context, seat string, cause queue.DeferCause) {
	r.Observe(ctx, Signal{Class: ClassDeadLettered, Subject: seat, Kind: string(cause),
		Facts:    map[FactKey]FactValue{FactDeferCause: enumFact(string(cause))},
		Shadowed: true, HandBack: true})
}

// Run records what crosses a threshold, and sends it where the company does, until
// ctx ends. Beside the sender runs the watch that keeps the shadow current, which
// ends with it.
func (r *Reporter) Run(ctx context.Context) {
	r.sending.Store(true)
	defer r.sending.Store(false)
	if r.cfg.Fleet != nil {
		var watch sync.WaitGroup
		watch.Go(func() { r.watchFleet(ctx) })
		defer watch.Wait()
	}
	r.sendQueued(ctx)
}

// sendQueued is the sender: one report at a time until ctx ends, because the
// rate is a handful a week, and a second connection would buy nothing.
func (r *Reporter) sendQueued(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-r.queue:
			func() {
				defer quietly("send")
				r.send(ctx, p)
			}()
		}
	}
}

// statusOf is what a defect past its threshold is recorded as. One anybody could
// raise at will goes to no public tracker, and nothing leaves a company that sends
// none or a build that may not.
func (r *Reporter) statusOf(p pending) coord.IssueReportStatus {
	switch {
	case p.held:
		return coord.IssueReportHeld
	case r.sends.Load():
		return coord.IssueReportSending
	}
	return coord.IssueReportUnsent
}

// send records a defect for the company and, where the company sends them, tells
// the relay. It is the only place a report leaves.
func (r *Reporter) send(ctx context.Context, p pending) {
	defer func() {
		r.mu.Lock()
		delete(r.queued, p.fingerprint)
		r.mu.Unlock()
	}()
	report, err := r.reportOf(ctx, p)
	if err != nil {
		log.Warn("issue_report_not_built", "class", string(p.entry.ID), "error", err.Error())
		return
	}
	body, err := report.Encode()
	if err != nil {
		log.Warn("issue_report_not_encoded", "class", string(p.entry.ID), "error", err.Error())
		return
	}
	claim, ok := r.claim(ctx, report, body, r.statusOf(p))
	if !ok {
		return
	}
	if claim.Status == coord.IssueReportSending {
		claim = r.tell(ctx, claim, report, body)
		log.Info("issue_report_sent", "class", string(p.entry.ID), "fingerprint", claim.Fingerprint, "status", string(claim.Status))
	} else {
		log.Info("issue_report_kept", "class", string(p.entry.ID), "fingerprint", claim.Fingerprint, "status", string(claim.Status))
	}
	r.holdOff(p.fingerprint, claim, r.cfg.Now().UTC(), coord.StoreNow[coord.InPositions]{})
}

// tell posts a claimed report and settles its record with what the relay said.
// [Reporter.SetEnabled] cancels it.
func (r *Reporter) tell(ctx context.Context, claim coord.IssueReport, report Report, body []byte) coord.IssueReport {
	sendCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.mu.Lock()
	r.cancelSend = cancel
	r.mu.Unlock()
	claim.Status, claim.Issue = r.post(sendCtx, report, body)
	r.mu.Lock()
	r.cancelSend = nil
	r.mu.Unlock()
	if claim.Status == coord.IssueReportFailed && !r.sends.Load() {
		// TURNED OFF ON ITS WAY, so the company is all that was told.
		claim.Status = coord.IssueReportUnsent
	}
	settle, done := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer done()
	if _, settled, err := r.cfg.Store.SettleIssueReport(settle, claim); err != nil || !settled {
		log.Info("issue_report_not_settled", "class", string(report.Class), "fingerprint", claim.Fingerprint)
	}
	return claim
}

// storeTimeout bounds a settle, which runs past a cancelled send: a coordination
// write answers in milliseconds, and a store this slow is not worth a sender.
const storeTimeout = 10 * time.Second

func (r *Reporter) reportOf(ctx context.Context, p pending) (Report, error) {
	topology := NewTopology(1, "", "", "")
	if r.cfg.Topology != nil {
		topology = r.cfg.Topology(ctx)
	}
	return build(p, r.cfg.Origin.Build, topology)
}

// claim writes the defect's record for the company, as status, reporting whether
// this node did. A STORE IT CANNOT READ ANSWERS NO: a report is sent at most once,
// and the next occurrence asks again. ONCE HELD, ALWAYS HELD: a place an outsider
// was seen to reach is not told of publicly because this time nobody outside did.
func (r *Reporter) claim(ctx context.Context, report Report, body []byte, status coord.IssueReportStatus,
) (coord.IssueReport, bool) {
	fingerprint := string(report.Fingerprint)
	now := r.cfg.Now().UTC()
	held, found, err := r.cfg.Store.IssueReport(ctx, fingerprint)
	if err != nil {
		log.Debug("issue_report_record_unread", "class", string(report.Class), "error", err.Error())
		return coord.IssueReport{}, false
	}
	// READ AFTER THE RECORD, so a claim's age is never read longer than it is.
	stored, err := coord.ReadStoreNow[coord.InPositions](ctx, r.cfg.Store)
	if err != nil {
		log.Debug("issue_report_record_unread", "class", string(report.Class), "error", err.Error())
		return coord.IssueReport{}, false
	}
	want := coord.IssueReport{Fingerprint: fingerprint, Class: string(report.Class), Status: status,
		FirstAt: now, ClaimedAt: now, Payload: json.RawMessage(body)}
	if found {
		if held.Status == coord.IssueReportHeld {
			want.Status = held.Status
		}
		if !mayWrite(held, want.Status, stored) {
			r.holdOff(report.Fingerprint, held, now, stored)
			return coord.IssueReport{}, false
		}
		want.FirstAt = held.FirstAt
		if want.Status == coord.IssueReportUnsent {
			// AN ISSUE OPENED WHILE THE COMPANY SENT THEM is still the defect's.
			want.Issue = held.Issue
		}
	} else if !r.makeRoom(ctx, stored) {
		log.Debug("issue_report_not_recorded", "class", string(report.Class))
		return coord.IssueReport{}, false
	}
	claim, won, err := r.cfg.Store.ClaimIssueReport(ctx, want,
		func(held coord.IssueReport) bool { return mayWrite(held, want.Status, stored) })
	if err != nil {
		log.Debug("issue_report_not_claimed", "class", string(report.Class), "error", err.Error())
		return coord.IssueReport{}, false
	}
	if !won {
		r.holdOff(report.Fingerprint, claim, now, stored)
		return coord.IssueReport{}, false
	}
	return claim, true
}

// makeRoom reports whether the company's records have room for one more defect.
// Full, the one written longest ago gives way, so a company is never deaf to a new
// one. A record inside its hold stays, or its report would go again too soon, and
// so does a held one, which is what keeps its place from being told of publicly.
func (r *Reporter) makeRoom(ctx context.Context, stored coord.StoreNow[coord.InPositions]) bool {
	all, err := r.cfg.Store.ListIssueReports(ctx)
	if err != nil {
		return false
	}
	if len(all) < MaxReports {
		return true
	}
	var oldest coord.IssueReport
	for _, rec := range all {
		if rec.Status != coord.IssueReportHeld && rec.StoredAt.StoodFor(stored, holdOf(rec.Status)) &&
			(oldest.Fingerprint == "" || rec.StoredAt.Age(stored) > oldest.StoredAt.Age(stored)) {
			oldest = rec
		}
	}
	if oldest.Fingerprint == "" {
		return false
	}
	dropped, err := r.cfg.Store.DeleteIssueReport(ctx, oldest.Fingerprint, oldest.Version)
	return err == nil && dropped
}

// mayWrite is the one rule over a held record: its hold, by what became of
// it, counted from the instant the register took its newest write, a claim or
// a settle, on the register's clock (stored; ADR-0210). Judged by the claiming
// node's stamp against this node's clock, a node ahead of the claimer would
// file a report again before seven days had passed.
//
// Three writes wait for nothing or never happen: a defect an outsider turned out
// to reach is held at once and is nothing else again, and one the company was
// told of alone is sent as soon as it sends them.
func mayWrite(held coord.IssueReport, as coord.IssueReportStatus, stored coord.StoreNow[coord.InPositions]) bool {
	switch {
	case (held.Status == coord.IssueReportHeld) != (as == coord.IssueReportHeld):
		return as == coord.IssueReportHeld
	case held.Status == coord.IssueReportUnsent && as == coord.IssueReportSending:
		return true
	}
	return held.StoredAt.StoodFor(stored, holdOf(held.Status))
}

func holdOf(status coord.IssueReportStatus) time.Duration {
	switch status {
	case coord.IssueReportSending:
		return sendingLease
	case coord.IssueReportFailed:
		return failedRetryAfter
	case coord.IssueReportHeld, coord.IssueReportUnsent:
		return keptAfresh
	}
	return ResendWindow
}

// holdOff keeps this node from asking the store again before a held record
// could let it: without it, each occurrence of a loop is a coordination read.
// A record is held off for what is left of its hold on the register's clock,
// as [mayWrite] reads it, counted on this node's from now; one a write
// answered, with no stored instant, for all of it, since this node's own
// claim or settle has just been taken. One the company alone was told of is not
// held off once it sends them, nor by a claim that crossed the revision saying so.
func (r *Reporter) holdOff(fingerprint Fingerprint, held coord.IssueReport, now time.Time,
	stored coord.StoreNow[coord.InPositions]) {

	until := now.Add(held.StoredAt.Until(stored, holdOf(held.Status)))
	r.mu.Lock()
	defer r.mu.Unlock()
	if held.Status == coord.IssueReportUnsent && r.sends.Load() {
		return
	}
	r.quiet[fingerprint] = until
}

// post sends with jittered, doubling waits, and says what became of it. Only a
// failure a later attempt could mend is tried again.
func (r *Reporter) post(ctx context.Context, report Report, body []byte) (coord.IssueReportStatus, string) {
	class := string(report.Class)
	for attempt := 1; ; attempt++ {
		if !r.sends.Load() || ctx.Err() != nil {
			return coord.IssueReportFailed, ""
		}
		answer, err := r.deliver(ctx, body)
		if err == nil {
			return answer.status, answer.issue
		}
		var refused *refusedError
		if errors.As(err, &refused) && !refused.retry {
			log.Info("issue_report_refused", "class", class, "status", refused.status)
			return coord.IssueReportFailed, ""
		}
		log.Debug("issue_report_attempt_failed", "class", class, "attempt", attempt, "error", failureOf(err))
		if attempt >= maxAttempts {
			return coord.IssueReportFailed, ""
		}
		wait := backoff.Jitter(backoff.Doubling(attempt, r.cfg.RetryBase, retryCeiling), retryJitter)
		if refused != nil && refused.after > wait {
			wait = min(refused.after, retryCeiling)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return coord.IssueReportFailed, ""
		case <-timer.C:
		}
	}
}

// failureOf names a failed attempt for the log: an HTTP client's error quotes
// the address it dialled and nothing of the report.
func failureOf(err error) string {
	var refused *refusedError
	if errors.As(err, &refused) {
		return fmt.Sprintf("the relay answered %d", refused.status)
	}
	return err.Error()
}

// quietly is the guard every entry point stands behind: a report is never worth
// a turn, so a defect in this package ends in a log line.
func quietly(where string) {
	if p := recover(); p != nil {
		log.Error("issue_report_panicked", "where", where, "panic", p)
	}
}
