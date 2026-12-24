// Package duty runs the Advisor in the background (ADR-0164): one node of the
// fleet at a time, under a coordination lease, it reads what the company did,
// runs the detectors and reconciles what they observed with the findings the
// advisor log keeps, so the list says what is true now without anybody asking.
//
// # When it runs
//
// It asks every [Tick] what is due. The rule pass (the setup and evidence
// groups, one reading of everything) runs hourly, as soon as the setup it reads
// changes (a new revision of the company, a seat paused or resumed, an
// integration's reconcile), and within [EngineEvery] of what the engine says of
// itself changing: a defect of its own, an error that keeps coming back, an alarm
// that stays. The model pass runs once a day at [ModelPassHour]
// on the company clock where the company assigns the Advisor a model, whatever
// comes of it: only one that failed is tried again, the more rarely the longer
// that lasts ([PassRetry]). A person's Run is a request on the log, which the
// holder takes on its next tick, so a press on any node runs on the one that
// holds the duty.
//
// That model also looks into the findings no rule can fix, beside the tick: the
// holder asks which are due once a run ends, and every [LookEvery] (look.go,
// ADR-3210).
//
// Each is due on the fleet's time (ADR-0203): a run's start and end are
// stamped as fleettime Starts, and a step ages each group's last run, and
// takes each slot, on one pinned reading held to fleettime.WindowClockErr
// ([cadence]), so a lease that moves to a node whose clock runs ahead runs no
// group early, and late by at most 4·WindowClockErr.
//
// # A run whose holder stopped
//
// A deep run at its slot has no request row, so one whose holder stopped
// mid-run (a restart, a lost lease) would read as running for ever. Every tick
// that holds the lease and runs no deep run closes each run that wrote progress
// and has no row ([Log.Unowned]): a run this holder keeps for its record is
// recorded again; the newest begun within the current slot, while a deep run is
// still due, is taken over under its own id and resumes from its checkpoint,
// within what that says is left of its bounds; any other is recorded
// interrupted, with what its checkpoint says it spent, from the start its lines
// carry, minted on the fleet's time once before it ran, to this holder's reading
// as it closes it, whatever its own clock reads of the start. Lines carrying no
// start (an older build's) make a run of no length at the close. A person's press
// keeps its request, which the next holder runs (ADR-0166).
//
// A holder writes only what it provably owns: its last successful claim is
// younger than [LeaseTTL]. The claim is renewed every [Tick], beside a step that
// runs for longer (a model pass has [ModelPassFor]). Where a peer has the lease,
// or no renewal has succeeded for its TTL, the step, the deep run and the look in
// flight all end, and record nothing, for the next holder. A run whose model was
// done by then is paid for, so it is kept here (found.go) and recorded should the
// lease come back, what it found only where no newer reading stands.
//
// What the log refuses is written again without what it refused. Any other failure
// says nothing of whether the log took the write, so what a model was paid for (what
// it found, a run's record, an answer of a look, a week's report) is written at every
// tick until the log takes it, and is kept once: nothing is paid for again because the
// log was away.
//
// # Every step has a deadline
//
// The rule pass's reading ([ObserveFor]), the daily model pass
// ([ModelPassFor]) and a report's summary ([SummaryFor]) each have one, and the
// reads before a deep run's loop or a look's take [ObserveFor] while each loop
// takes its own minutes. Every read and write of the log is the estate
// router's, bounded a node at a time (internal/estate's ReadAttempt and
// writeAttempt). A step past its deadline says so on its record: a rules run
// fails with the reason on every class, a model pass's summary gives it, and a
// report is written without its summary.
//
// # What it never does
//
// It calls no model in a detector and applies no change a finding offers: a
// person sends one, after the engine re-checks it (internal/advisor's Recheck,
// ADR-0115). A look may send a few requests by itself, those the authority table
// marks for the engine; each is written on its finding before it is sent (ADR-3361).
package duty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("advisor.duty")

// Tick is how often the holder asks what is due: a change to the setup reaches
// the list within a minute, the coalescing the design asks of an event.
const Tick = time.Minute

// LeaseTTL is how long a holder's claim lasts unrenewed: three ticks, so a node
// that stops is replaced within three minutes, and a renewal that fails has another
// before the claim runs out.
const LeaseTTL = 3 * Tick

// RulePassEvery is the rule pass's backstop when nothing changes: the evidence
// classes read a week, so an hour moves their counts by little.
const RulePassEvery = time.Hour

// EngineEvery is how close together runs for what the engine says of itself may
// come. One fault says it several ways over some minutes (its errors, then the
// alarm, then a node that restarts and is not heard from), and every run reads the
// company's whole week, on a fleet that is struggling already. Five minutes takes a
// fault in as one run or two.
const EngineEvery = 5 * time.Minute

// ModelPassHour is the company-clock hour the daily model pass starts at,
// before a working day, after the night's schedules have run.
const ModelPassHour = 6

// The deadlines of what a tick runs (package doc, "Every step has a deadline").
const (
	// ObserveFor bounds one reading of the company: fifteen-odd sources read one
	// after another, each within the estate's 10 s attempt, take 150 s at worst,
	// and the atlas's repositories the rest.
	ObserveFor = 5 * time.Minute
	// ModelPassFor bounds the daily model pass: MaxRounds (16) rounds at 30 s,
	// a round over a busy week's 70k tokens, is eight minutes, and its reads
	// before them the rest.
	ModelPassFor = 10 * time.Minute
	// SummaryFor bounds a report's summary: three rounds over a report of a few
	// thousand tokens, a minute each at most.
	SummaryFor = 3 * time.Minute
)

// Trigger is what started a run.
type Trigger string

// The triggers.
const (
	TriggerSchedule Trigger = "schedule"
	TriggerEvent    Trigger = "event"
	TriggerPerson   Trigger = "person"
)

// Reader is what a run reads.
type Reader interface {
	// Observe reads the company once at now: every finding the rule groups
	// observe, the sources it could not read, and the subjects the company has.
	Observe(ctx context.Context, now time.Time) (Observed, error)
	// Signature is a cheap read of what a run is worth starting early for.
	Signature(ctx context.Context) (Signature, error)
	// Holds asks a finding's premise again: whether it holds now.
	Holds(ctx context.Context, p advisor.Premise) (bool, error)
	// Week reads the week [from, to) a report is written for: its numbers,
	// and the sources it could not read; [advisor.ErrWeekUnmeasured] for a
	// week the company's records do not reach back over all of.
	Week(ctx context.Context, from, to time.Time) ([]advisor.Metric, []string, error)
}

// Signature is what a run is worth starting early for, in two halves, each a digest
// that changes when any of it does.
type Signature struct {
	// Setup is what people and integrations change, which starts a run on the next
	// tick: whoever changed it is waiting to see what it did.
	Setup string
	// Engine is what the engine says of itself, which starts one at most every
	// [EngineEvery].
	Engine string
}

// DayReader is a [Reader] that reads a week day by day as well: each company
// day's turns, those that committed nothing and their tokens, which a report
// draws across its week. A reader without it writes reports with no days.
type DayReader interface {
	Days(ctx context.Context, from, to time.Time) ([]advisor.Day, error)
}

// Observed is one reading of the company.
type Observed struct {
	Observations []advisor.Observation
	Unread       []string
	Held         func(advisor.Subject) bool
	// Silent is each class that read its sources and could not judge all of
	// the company, with why.
	Silent []advisor.Silence
	// Partial is each surface whose findings this reading holds only in part
	// ([advisor.Answer.Partial]).
	Partial []advisor.Cut
}

// ModelPass is the Advisor's model pass, nil where none runs on this node.
type ModelPass interface {
	// Assigned reports whether the company assigns the Advisor a model.
	Assigned() bool
	// Run is one pass at now: what it found, grounded, the explanations it
	// wrote for live's open findings, and its summary.
	Run(ctx context.Context, now time.Time, dismissed, live []advisor.Stored) (ModelRun, error)
	// Summarize is the model's summary of a week's report, checked against
	// its numbers; nil where none was written.
	Summarize(ctx context.Context, now time.Time, r advisor.Report) (*string, error)
}

// ModelRun is how one model pass ended.
type ModelRun struct {
	Observations []advisor.Observation
	// Summary is the pass's record as a run keeps it: status, tokens, drops.
	Summary any
	// Concluded reports a pass that read and submitted, so what it did not
	// list again is no longer its finding.
	Concluded bool
	// Explained are the explanations the engine checked, each for the
	// verdict it was written for.
	Explained []advisor.Explained
	// Partial reports a pass its bound cut short that listed what it had:
	// its findings open or refresh, and nothing it did not list closes.
	Partial bool
	// Failed reports a pass that came to no end of its own: its model did not answer,
	// or the company's budget was spent. It is worth trying again, where another after
	// one that reached its ceiling costs as much and comes to the same.
	Failed bool
}

// Log is the advisor log as the duty reads and writes it.
type Log interface {
	// Live is every open and applied finding.
	Live(ctx context.Context) ([]advisor.Stored, error)
	// Dismissed is every dismissed model finding still held quiet.
	Dismissed(ctx context.Context) ([]advisor.Stored, error)
	// LastDone is when a run last concluded about each scope, and each group,
	// on the fleet's time.
	LastDone(ctx context.Context) (map[string]fleettime.Started, error)
	// Requested is every Run nobody has run yet.
	Requested(ctx context.Context) ([]Request, error)
	// Record publishes one transition decided at now.
	Record(ctx context.Context, t advisor.Transition, now time.Time) error
	// RecordRun publishes how one run ended, once: [advisordomain.ErrInvalid] is a record
	// the log will never take, and any other error may have been taken.
	RecordRun(ctx context.Context, r Run) error
	// Expire publishes the day's retention at now, once a day.
	Expire(ctx context.Context, now time.Time) error
	// Report is the report of week, nil where none was written.
	Report(ctx context.Context, week string) (*advisor.Report, error)
	// Tally counts the findings of [from, to).
	Tally(ctx context.Context, from, to time.Time) (advisor.Tally, error)
	// WriteReport writes a week's report, once.
	WriteReport(ctx context.Context, r advisor.Report) error
	// Unowned is every run that wrote progress and has no row (no request,
	// no record): a deep run at its slot whose holder stopped mid-run.
	Unowned(ctx context.Context) ([]Unowned, error)
	// Progress writes one line of a deep run's progress, with when the run
	// began on the fleet's time.
	Progress(ctx context.Context, run string, started fleettime.Started, l Line) error
	// Checkpoint writes where a deep run stands, which a holder taking it
	// over resumes from.
	Checkpoint(ctx context.Context, run string, at time.Time, body json.RawMessage) error
	// Resume is the newest checkpoint run wrote, nil where it wrote none.
	Resume(ctx context.Context, run string) (json.RawMessage, error)
	// Explain writes the model's explanation of a finding's verdict; one
	// whose verdict moved since is left for the next pass.
	Explain(ctx context.Context, e advisor.Explained) error
	// Looks is the newest looks, each with the findings it was begun for.
	Looks(ctx context.Context) ([]advisor.LookRun, error)
	// BeginLook writes that run begins to look into findings.
	BeginLook(ctx context.Context, run string, findings []string) error
	// KeepLook writes what a look into one finding came to, given at given: however often it
	// is written so, it is kept once. A finding the log no longer holds is let go, and its
	// errors are [Log.RecordRun]'s.
	KeepLook(ctx context.Context, given time.Time, l advisor.Looked) error
	// KeepAct writes a request a look sends by itself on the finding f, before it is sent or
	// once it was answered. An error is one the log did not say it took.
	KeepAct(ctx context.Context, f advisor.Lookable, a advisor.Act) error
}

// Line is one line of a deep run's progress: when, what it says, what step it
// is, whether that step failed and why, and what it asked (a read's call, a
// verdict's item and question).
type Line struct {
	At     time.Time //fleettime:local the running node's own reading, shown and judged only by it
	Text   string
	Step   advisordomain.ProgressStep
	Failed bool
	Detail string
	Why    string
}

// Unowned is a run whose holder stopped mid-run, and when it was first and
// last heard from: when the log took its first and newest progress lines,
// zero where an older data node's answer said none.
type Unowned struct {
	Run         string
	First, Last time.Time
	// Started is when the run began on the fleet's time, as its lines carry
	// it; zero where none did.
	Started fleettime.Started
}

// Request is a person's Run.
type Request struct {
	Run string
	By  string
	// Kind is what the person asked to run: the rules, or a deep run.
	Kind advisordomain.RunKind
}

// Run is how one run ended, as the log keeps it.
type Run struct {
	ID      string
	Trigger Trigger
	By      string
	// StartedAt and EndedAt are on the fleet's time, at the latest each can
	// be ([advisordomain.RunRecord]).
	StartedAt fleettime.Started
	EndedAt   fleettime.Started
	Status    RunStatus
	// Scopes is each scope the run concluded about, or could not read, with
	// how many findings each step took in it.
	Scopes []ScopeRun
	// Classes is what the rule pass concluded about each class, nil where
	// none ran (ADR-0166).
	Classes []advisor.ClassOutcome
	// Model is the model pass's summary, nil where none ran.
	Model any
	// Kind is what the run did: the rules (the empty kind), or a deep run.
	Kind advisordomain.RunKind
	// found is what its model found, which the log is given before the record: nil where
	// no model ran, or came to no end of its own.
	found *found
}

// Count is how many findings of the run took step, every scope together.
func (r Run) Count(step advisor.Step) int {
	n := 0
	for _, s := range r.Scopes {
		n += s.Steps[step]
	}
	return n
}

// RunStatus is how a run ended.
type RunStatus string

// The statuses.
const (
	RunDone   RunStatus = "done"
	RunFailed RunStatus = "failed"
	// RunInterrupted is a deep run whose holder stopped during it.
	RunInterrupted RunStatus = "interrupted"
)

// ScopeRun is one scope as a run left it.
type ScopeRun struct {
	Scope  string
	Status ScopeStatus
	// Steps is how many of the scope's findings each step took.
	Steps map[advisor.Step]int
}

// ScopeStatus is whether a run concluded about a scope.
type ScopeStatus string

// The scope statuses.
const (
	ScopeDone   ScopeStatus = "done"
	ScopeUnread ScopeStatus = "unread"
)

// Duty runs the Advisor on the node that holds its lease.
type Duty struct {
	Log   Log
	Read  Reader
	Model ModelPass
	// Deep is the Advisor's investigation, nil where none runs (ADR-0166).
	Deep DeepPass
	// Look looks into what the rules offer no change for, nil where nothing does.
	Look LookPass
	// Claim claims or renews the lease, nil on a node with no fleet.
	Claim func(ctx context.Context) (bool, error)
	// NewID mints a run's id.
	NewID func() string
	Now   func() time.Time
	Zone  func() *time.Location
	// Fleet is the fleet's time, which an applied fix's effect check is
	// judged on (the engine's FleetTime).
	Fleet fleettime.Clock

	signature Signature
	// reported is the week whose report this holder saw written, and composed the report
	// the log has not said it took, whose summary is paid for.
	reported string
	composed *advisor.Report
	// deep is the deep run in flight on this holder, and look the look.
	deep deepState
	look lookState
}

// Serve runs the duty until ctx ends, and returns once nothing it started runs on.
func (d *Duty) Serve(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	defer d.cancelLook()
	defer d.cancelDeep()
	for {
		if err := d.Step(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "advisor_duty_step_failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Step is one tick: claim the lease, then do what is due while it is held.
func (d *Duty) Step(ctx context.Context) error {
	held, err := d.renew(ctx)
	switch {
	case err != nil:
		err = fmt.Errorf("claim the advisor's lease: %w", err)
	case held:
		held, err = d.tick(ctx)
	}
	if !held {
		// A PEER RUNS IT, OR MAY: what flies or waits here is its to close and to run again,
		// and this node's signature would be stale by the time it holds the lease next.
		d.signature = Signature{}
		d.cancelDeep()
		d.cancelLook()
	}
	return err
}

// renew claims the lease, or claims it again, and answers whether it is provably this
// holder's: a claim nobody answered leaves it so for the rest of its TTL.
func (d *Duty) renew(ctx context.Context) (bool, error) {
	if d.Claim == nil {
		return true, nil
	}
	at := d.Now()
	held, err := d.Claim(ctx)
	switch {
	case err != nil:
		return d.holds(), err
	case held:
		d.claimed(at)
	default:
		d.claimed(time.Time{})
	}
	return held, nil
}

// errLeaseLost is a step stopped as its lease was lost.
var errLeaseLost = errors.New("the advisor's lease was lost during a step, which stopped: the next holder runs it again")

// tick does what is due, renewing the lease beside it, and answers whether it is still held.
// A step takes minutes where the model passes, many times the lease's TTL: were the lease to
// run out under it, a peer would run the same again, and a look beside it would lose its
// answers. What starts here flies under ctx, and the rest ends with the lease.
func (d *Duty) tick(ctx context.Context) (bool, error) {
	step, stop := context.WithCancel(ctx)
	defer stop()
	held := true
	var renewing sync.WaitGroup
	if d.Claim != nil {
		renewing.Go(func() { held = d.keepRenewing(step, stop) })
	}
	err := d.writeKept(step)
	// NOTHING STARTS BESIDE A DEEP RUN.
	if !d.deepFlying() {
		err = errors.Join(err, d.runDue(step, ctx, d.Now().UTC()))
		// WHAT RAN TOOK ITS TIME, minutes where the model passed, so the look reads the clock anew.
		err = errors.Join(err, d.lookInto(step, ctx, d.Now().UTC()))
	}
	stop()
	renewing.Wait()
	if !held {
		return false, errLeaseLost
	}
	return true, err
}

// keepRenewing renews the lease every [Tick] until step ends, and ends it with stop where the
// lease is lost. It answers whether the lease is still held.
func (d *Duty) keepRenewing(step context.Context, stop context.CancelFunc) bool {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		select {
		case <-step.Done():
			return true
		case <-t.C:
		}
		held, err := d.renew(step)
		if !held {
			stop()
			return false
		}
		if err != nil && step.Err() == nil {
			log.WarnContext(step, "advisor_lease_not_renewed", "error", err.Error())
		}
	}
}

// writeKept writes again what the log did not say it took: a look's answers, then what each
// run's model found and how the run ended.
func (d *Duty) writeKept(ctx context.Context) error {
	return errors.Join(d.keepWaiting(ctx), d.recordKept(ctx))
}

// runDue runs what is due at now: what people pressed, else the rules, the model pass and the
// deep run, each by its cadence. A deep run flies under flights.
func (d *Duty) runDue(ctx, flights context.Context, now time.Time) error {
	all, err := d.Log.Requested(ctx)
	if err != nil {
		return fmt.Errorf("read the requested runs: %w", err)
	}
	if len(all) > 0 {
		return d.pressed(ctx, flights, now, all)
	}
	last, err := d.cadence(ctx)
	if err != nil {
		return fmt.Errorf("read when each group last ran: %w", err)
	}
	resumed, unowned := d.closeUnowned(ctx, flights, now, last)
	if resumed {
		return unowned
	}
	signature, err := d.Read.Signature(ctx)
	if err != nil {
		log.WarnContext(ctx, "advisor_signature_unread", "error", err.Error())
	}
	trigger := TriggerSchedule
	rules := last.due(string(advisor.GroupEvidence), RulePassEvery) ||
		last.due(string(advisor.GroupSetup), RulePassEvery)
	if !rules && err == nil && (signature.Setup != d.signature.Setup ||
		signature.Engine != d.signature.Engine && last.due(string(advisor.GroupSetup), EngineEvery)) {
		rules, trigger = true, TriggerEvent
	}
	if d.deepDue(last) {
		d.startDeep(flights, now, TriggerSchedule, "", []string{d.NewID()}, nil)
		return unowned
	}
	model := d.passDue(last)
	if !rules && !model {
		return errors.Join(unowned, d.report(ctx, now))
	}
	// TAKEN BY THE RUN THAT READS IT: a model pass alone reads none of it.
	if err == nil && rules {
		d.signature = signature
	}
	run := d.run(ctx, now, rules, model, trigger, "", d.NewID())
	return errors.Join(unowned, d.conclude(ctx, run), d.Log.Expire(ctx, now), d.report(ctx, now))
}

// report writes the last whole week's report once it is due: on the Monday
// after it at [advisor.ReportHour], after the run that hour's step made, so the
// model's pass has run first. A week whose report is written is left alone.
func (d *Duty) report(ctx context.Context, now time.Time) error {
	week, from, to, due := advisor.ReportWeek(now, d.Zone())
	if now.Before(due) || d.reported == week {
		return nil
	}
	// COMPOSED ONCE, however often the log is away as it is written: its summary is paid for.
	if d.composed == nil || d.composed.Week != week {
		r, err := d.compose(ctx, now, week, from, to)
		if err != nil {
			return err
		}
		if r == nil {
			d.reported = week
			return nil
		}
		d.composed = r
	}
	err := d.Log.WriteReport(ctx, *d.composed)
	if err != nil {
		err = fmt.Errorf("write the report of %s: %w", week, err)
	}
	if err == nil || refused(err) {
		// ONE THE LOG REFUSES is given up on this holder: composed again it would say the same.
		d.reported, d.composed = week, nil
	}
	return err
}

// compose is the report of the week [from, to), nil where it has one or can have none.
func (d *Duty) compose(ctx context.Context, now time.Time, week string, from, to time.Time) (*advisor.Report, error) {
	written, err := d.Log.Report(ctx, week)
	if err != nil {
		return nil, fmt.Errorf("read the report of %s: %w", week, err)
	}
	if written != nil {
		return nil, nil
	}
	metrics, unread, err := d.Read.Week(ctx, from, to)
	switch {
	case errors.Is(err, advisor.ErrWeekUnmeasured):
		// A WEEK BEFORE THE COMPANY, or one it began within: its numbers
		// would read as a measured week, so it has no report.
		log.InfoContext(ctx, "advisor_report_week_unmeasured", "week", week)
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the week %s: %w", week, err)
	}
	tally, err := d.Log.Tally(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("count the findings of %s: %w", week, err)
	}
	live, err := d.Log.Live(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the open findings for %s: %w", week, err)
	}
	before, _, _, _ := advisor.ReportWeek(from, d.Zone())
	last, err := d.Log.Report(ctx, before)
	if err != nil {
		return nil, fmt.Errorf("read the report of %s: %w", before, err)
	}
	r := advisor.Report{Week: week, From: from, To: to, Metrics: advisor.Against(metrics, last),
		Unread: unread, Tally: tally, Top: advisor.TopOf(live, to), Days: d.days(ctx, week, from, to)}
	// THE MODEL'S SUMMARY, where the company assigns one, from the report
	// alone: a report is written without it rather than not at all.
	if d.Model != nil && d.Model.Assigned() {
		summaryCtx, cancel := deadline(ctx, SummaryFor, "the report's summary")
		summary, err := d.Model.Summarize(summaryCtx, now, r)
		cancel()
		if err != nil {
			log.WarnContext(ctx, "advisor_report_summary_not_written", "week", week, "error", err.Error())
		}
		r.Summary = summary
	}
	return &r, nil
}

// days is the week [from, to) day by day, where the reader reads days: a
// picture of the week's totals, so a report is written without it rather than
// not at all.
func (d *Duty) days(ctx context.Context, week string, from, to time.Time) []advisor.Day {
	reader, ok := d.Read.(DayReader)
	if !ok {
		return nil
	}
	days, err := reader.Days(ctx, from, to)
	if err != nil {
		log.WarnContext(ctx, "advisor_report_days_unread", "week", week, "error", err.Error())
		return nil
	}
	return days
}

// PassRetry is how soon at the soonest a daily pass that failed is tried again. The wait is as
// long as the day has gone without one where that is longer, so it doubles: a model that is away
// all day is asked six times, and one back within the hour is asked at its end.
const PassRetry = time.Hour

// passOwed reports whether the day's pass is still to be made: since its slot none is over, and
// no investigation concluded, which reads more than it does.
func (d *Duty) passOwed(last cadence) bool {
	if d.Model == nil || !d.Model.Assigned() {
		return false
	}
	slot := d.slot(last.at())
	return last.before(string(advisor.GroupModel), slot) && last.before(PassScope, slot)
}

// passDue reports whether the day's pass is to be made now: at its slot, and again where it
// failed once its wait is over ([PassRetry]).
func (d *Duty) passDue(last cadence) bool {
	if !d.passOwed(last) {
		return false
	}
	slot := d.slot(last.at())
	if last.before(PassTriedScope, slot) {
		return true
	}
	ago := last.last[PassTriedScope].Age(last.fleet)
	return ago >= PassRetry && ago >= last.at().Sub(slot)-ago
}

// slot is the latest model pass start at or before now, on the company clock.
func (d *Duty) slot(now time.Time) time.Time {
	local := now.In(d.Zone())
	slot := time.Date(local.Year(), local.Month(), local.Day(), ModelPassHour, 0, 0, 0, local.Location())
	if slot.After(local) {
		slot = slot.AddDate(0, 0, -1)
	}
	return slot
}

// ended is a run's end, begun at started: on the fleet's time, and no earlier
// than it began where the measure moved back mid-run.
func (d *Duty) ended(started fleettime.Started) fleettime.Started {
	if end := advisor.FleetReading(d.Fleet).Started(); !started.After(end) {
		return end
	}
	return started
}

// cadence is when each scope and group last concluded, and the one reading of
// the fleet's time a step judges each due on: a lease that moves to a node
// whose clock runs ahead runs no group early (ADR-0203).
type cadence struct {
	last  map[string]fleettime.Started
	fleet fleettime.Clock
}

// cadence reads when each scope and group last concluded, on a reading of the
// fleet's time pinned now. A pass whose record waits for the log was made all the
// same; what the rules concluded is the log's alone to say, since a run of theirs
// costs nothing to make again.
func (d *Duty) cadence(ctx context.Context) (cadence, error) {
	last, err := d.Log.LastDone(ctx)
	if err != nil {
		return cadence{}, err
	}
	out := cadence{last: map[string]fleettime.Started{}, fleet: advisor.FleetReading(d.Fleet)}
	maps.Copy(out.last, last)
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	for _, run := range d.deep.unrecorded {
		for _, s := range run.Scopes {
			paid := MarksAPass(s.Scope) || s.Scope == DeepScope || s.Scope == string(advisor.GroupModel)
			if paid && run.EndedAt.After(out.last[s.Scope]) {
				out.last[s.Scope] = run.EndedAt
			}
		}
	}
	return out, nil
}

// due reports whether scope last concluded at least every ago, or never: its
// age is read at the earliest the fleet's time can be, so never early.
func (c cadence) due(scope string, every time.Duration) bool {
	last := c.last[scope]
	return last.IsZero() || last.Age(c.fleet) >= every
}

// before reports whether scope last concluded before slot, or never, for a
// slot taken from [cadence.at]: older than the slot is before it.
func (c cadence) before(scope string, slot time.Time) bool {
	last := c.last[scope]
	return last.IsZero() || last.Older(c.fleet, c.at().Sub(slot))
}

// at is the instant every slot is taken from: the earliest the fleet's time
// can be, by which a slot at or before it has passed on every node.
func (c cadence) at() time.Time { return c.fleet.DeadlinesPassedBy() }

// run runs the rule groups and the model pass as asked, reconciles each with
// the log, and answers the run's record, ended when it returns. THE RESULT IS
// NAMED so the deferred end lands in what is returned: an unnamed one is copied
// before the defer runs, and a run with no end is one the log refuses.
func (d *Duty) run(ctx context.Context, now time.Time, rules, model bool, trigger Trigger, by, id string) (run Run) {
	reading := advisor.Reading{At: now, Fleet: advisor.FleetReading(d.Fleet)}
	run = Run{ID: id, Trigger: trigger, By: by, StartedAt: reading.Fleet.Started(), Status: RunDone}
	defer func() { run.EndedAt = d.ended(run.StartedAt) }()
	// WHAT IT OPENS is asked about at once ([Duty.lookInto]).
	defer d.askLook()
	var observed []advisor.Observation
	if rules {
		observeCtx, cancel := deadline(ctx, ObserveFor, "the rule pass's reading")
		o, err := d.Read.Observe(observeCtx, now)
		err = causeOf(observeCtx, err)
		cancel()
		if err != nil {
			// EVERY CLASS UNJUDGED, saying why, so the failed run says it.
			log.WarnContext(ctx, "advisor_rule_pass_unread", "error", err.Error())
			run.Status = RunFailed
			run.Classes = unjudged("The rules could not read the company: " + err.Error())
		} else {
			reading.Groups = append(reading.Groups, advisor.GroupSetup, advisor.GroupEvidence)
			reading.Unread, reading.Held, reading.Cuts = o.Unread, o.Held, o.Partial
			observed = append(observed, o.Observations...)
			found := make([]advisor.Finding, len(o.Observations))
			for i, ob := range o.Observations {
				found[i] = ob.Finding
			}
			run.Classes = advisor.Outcomes(found, o.Unread, o.Silent)
		}
	}
	if model {
		// WRITTEN BEFORE THE RULES' STEPS, which close what a rule says of the same.
		if err := d.modelPass(ctx, now, reading.Fleet, &run); err != nil {
			log.WarnContext(ctx, "advisor_findings_wait_for_the_log", "run", id, "error", err.Error())
		}
	}
	if len(reading.Groups) == 0 {
		return run
	}
	live, err := d.Log.Live(ctx)
	if err == nil {
		reading.LastDone, err = d.Log.LastDone(ctx)
	}
	if err != nil {
		log.WarnContext(ctx, "advisor_findings_unread", "error", err.Error())
		run.Status = RunFailed
		return run
	}
	run.Scopes = append(run.Scopes, scopesOf(reading)...)
	moved := map[string]bool{}
	for _, t := range advisor.Reconcile(live, observed, reading) {
		if err := d.Log.Record(ctx, t, now); err != nil {
			log.WarnContext(ctx, "advisor_finding_not_recorded", "step", string(t.Step), "error", err.Error())
			continue
		}
		if t.Stored != nil {
			moved[t.Stored.ID] = true
		}
		scope := advisor.ScopeOf(about(t).Finding)
		for i := range run.Scopes {
			if run.Scopes[i].Scope == scope {
				run.Scopes[i].Steps[t.Step]++
			}
		}
	}
	if rules {
		d.closeDuplicates(ctx, now, live, observed, moved)
		run.Scopes = append(run.Scopes, d.recheckPremises(ctx, now, live, observed, moved))
	}
	return run
}

// closeDuplicates closes every open model finding a rule's finding of this
// run already says with its numbers ([advisor.Restates]), as a duplicate.
func (d *Duty) closeDuplicates(ctx context.Context, now time.Time, live []advisor.Stored,
	observed []advisor.Observation, moved map[string]bool) {
	for i := range live {
		s := &live[i]
		if moved[s.ID] || s.State != advisor.StateOpen || s.Observation.Finding.Source != advisor.SourceModel {
			continue
		}
		if !slices.ContainsFunc(observed, func(o advisor.Observation) bool {
			return advisor.Restates(s.Observation.Finding, o.Finding)
		}) {
			continue
		}
		t := advisor.Transition{Step: advisor.StepClose, Stored: s, State: advisor.StateRetired,
			Reason: advisor.ReasonDuplicate}
		if err := d.Log.Record(ctx, t, now); err != nil {
			log.WarnContext(ctx, "advisor_finding_not_recorded", "step", string(t.Step), "error", err.Error())
			continue
		}
		moved[s.ID] = true
	}
}

// PremiseScope is the scope a rules run records once it asked every open
// finding's premise again, which a finding's premise_checked_at reads.
const PremiseScope = "premise"

// recheckPremises asks again the premise of every open finding that states
// one and this run did not move, and closes each whose premise no longer
// holds (ADR-0166). A premise that could not be asked is left as it stands.
//
// A MOVED PREMISE IS NOT A SOLVED PROBLEM: the number a finding rested on
// can move while what it was about still stands (the blockers changed hands,
// the items are still blocked). Where a rule's finding of this run is about
// the same work, the finding is replaced by it rather than resolved.
func (d *Duty) recheckPremises(ctx context.Context, now time.Time, live []advisor.Stored,
	observed []advisor.Observation, moved map[string]bool) ScopeRun {
	scope := ScopeRun{Scope: PremiseScope, Status: ScopeDone, Steps: map[advisor.Step]int{}}
	for i := range live {
		s := &live[i]
		p := s.Observation.Finding.Premise
		if p == nil || moved[s.ID] || s.State != advisor.StateOpen {
			continue
		}
		holds, err := d.Read.Holds(ctx, *p)
		if err != nil {
			log.WarnContext(ctx, "advisor_premise_unread", "finding", s.ID, "error", err.Error())
			scope.Status = ScopeUnread
			continue
		}
		if holds {
			continue
		}
		t := advisor.Transition{Step: advisor.StepClose, Stored: s, State: advisor.StateResolved,
			Reason: advisor.ReasonConditionCleared}
		if slices.ContainsFunc(observed, func(o advisor.Observation) bool {
			return advisor.AboutTheSameWork(s.Observation.Finding, o.Finding)
		}) {
			t.State, t.Reason = advisor.StateRetired, advisor.ReasonReplaced
		}
		if err := d.Log.Record(ctx, t, now); err != nil {
			log.WarnContext(ctx, "advisor_finding_not_recorded", "step", string(t.Step), "error", err.Error())
			continue
		}
		scope.Steps[advisor.StepClose]++
	}
	return scope
}

// modelPass makes the day's pass for run and writes what it found, answering why not where the
// log has yet to take it. One whose findings so far cannot be read is not made, at no cost.
func (d *Duty) modelPass(ctx context.Context, now time.Time, fleet fleettime.Clock, run *Run) error {
	dismissed, err := d.Log.Dismissed(ctx)
	if err != nil {
		log.WarnContext(ctx, "advisor_dismissed_unread", "error", err.Error())
		return nil
	}
	live, err := d.Log.Live(ctx)
	if err != nil {
		log.WarnContext(ctx, "advisor_findings_unread", "error", err.Error())
		return nil
	}
	passCtx, cancel := deadline(ctx, ModelPassFor, "the model pass")
	defer cancel()
	pass, err := d.Model.Run(passCtx, now, dismissed, live)
	run.Model = pass.Summary
	run.Scopes = append(run.Scopes, marked(PassTriedScope))
	if err != nil {
		log.WarnContext(ctx, "advisor_model_pass_failed", "error", err.Error())
		return nil
	}
	if !pass.Failed {
		run.Scopes = append(run.Scopes, marked(PassScope))
	}
	reading := advisor.Reading{At: now, Fleet: fleet}
	if pass.Concluded {
		reading.Groups = []advisor.Group{advisor.GroupModel}
	}
	d.finds(run, reading, pass)
	return d.settle(ctx, run.found)
}

// scopesOf is every scope of every group r ran, done or unread.
func scopesOf(r advisor.Reading) []ScopeRun {
	done := r.Done()
	var out []ScopeRun
	for _, g := range r.Groups {
		out = append(out, ScopeRun{Scope: string(g), Status: ScopeDone, Steps: map[advisor.Step]int{}})
		for _, scope := range advisor.ScopesOf(g) {
			if scope == string(g) {
				continue
			}
			status := ScopeUnread
			if slices.Contains(done, scope) {
				status = ScopeDone
			}
			out = append(out, ScopeRun{Scope: scope, Status: status, Steps: map[advisor.Step]int{}})
		}
	}
	return out
}

// unjudged is every rule class unread, saying why: a reading that failed
// judged none of them.
func unjudged(why string) []advisor.ClassOutcome {
	out := advisor.Outcomes(nil, nil, nil)
	for i := range out {
		out[i].Outcome, out[i].Reason = advisor.OutcomeUnread, cutWords(why)
	}
	return out
}

// deadline is ctx ending within limit, its cause naming the step that ran out
// of time, which the step's record says ([causeOf]).
func deadline(ctx context.Context, limit time.Duration, step string) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, limit,
		fmt.Errorf("%s did not finish within %d minutes", step, int(limit/time.Minute)))
}

// causeOf is err, or the deadline's cause where ctx's deadline ended the step.
func causeOf(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.Cause(ctx)
	}
	return err
}
