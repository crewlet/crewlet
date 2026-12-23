package duty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// THE DEEP RUN ON THE DUTY (ADR-0166): an investigation on the Advisor's model,
// asked for by a person (Run, after its checks) or due at its slots (nightly, and early on
// Monday before the weekly report). It runs for minutes, longer than the
// lease's time to live, so it runs beside the tick rather than in it: the tick
// keeps renewing the lease and runs nothing else while it is in flight, and a
// holder that loses the lease cancels it, leaving a person's request pending
// for the next holder. One deep run at a time is the lease's.

// DeepPass is the Advisor's deep run, nil where none runs on this node.
type DeepPass interface {
	// Assigned reports whether the company assigns the Advisor a model.
	Assigned() bool
	// Deep is one investigation at now: what it found, grounded, and its
	// record as a run keeps it, telling io each line and each checkpoint as
	// it writes them, and resuming from io's checkpoint where it has one.
	Deep(ctx context.Context, now time.Time, dismissed, live []advisor.Stored, io DeepIO) (ModelRun, error)
}

// DeepIO is what a deep run tells the log as it goes, and where it resumes
// from (ADR-0166).
type DeepIO struct {
	// Progress is told each line the run writes.
	Progress func(Line)
	// Checkpoint is told where the run stands each time that moves (an item
	// answered, a read asked), so a holder that takes the run over resumes
	// from the newest.
	Checkpoint func(at time.Time, body json.RawMessage)
	// Resume is the newest checkpoint a run taken over wrote, nil for a run
	// that starts fresh.
	Resume json.RawMessage
}

// DeepHours are the hours of the company day a deep run is due at: 03:00
// every day, and 05:00 on Monday, so the 06:00 weekly report reads a fresh one.
const (
	DeepNightHour  = 3
	DeepMondayHour = 5
)

// DeepLongest is the longest a deep run in flight goes without a line: its
// reads' deadline, the largest loop a company may set, and a lease's TTL for
// its records. A run unheard for longer is not in flight.
const DeepLongest = ObserveFor + config.MaxAdvisorDeepMinutes*time.Minute + LeaseTTL

// flight is the deep run in flight on this holder.
type flight struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// deepState is the duty's deep run, guarded apart from the tick.
type deepState struct {
	mu     sync.Mutex
	flying *flight
	// unrecorded is each run this holder ran whose record the log has not
	// taken yet, by its id: the tick records it again rather than run it
	// again from the start.
	unrecorded map[string]Run
	// newest is when the newest reading of a model's this holder made was done, on the
	// fleet's time: an older one that still waits for the log is let go.
	newest fleettime.Started
	// last is when this holder last started a deep run at a slot, on the
	// fleet's time.
	last fleettime.Started
	// claimedAt is when this holder's last successful claim began, by both readings
	// of its own clock, zero where it holds no lease: what [Duty.left] counts from.
	claimedAt time.Time
}

// claimed notes a successful claim begun at at, or zero for a lease lost.
func (d *Duty) claimed(at time.Time) {
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	d.deep.claimedAt = at
}

// left is how much longer this holder provably holds the lease: a node with no
// fleet always does, a holder only within [LeaseTTL] of its last successful
// claim, past which a peer may hold it. The claim's age is the larger of the
// clock's two readings, since a wall clock set back shortens one and a host's
// sleep stops the other.
func (d *Duty) left() time.Duration {
	if d.Claim == nil {
		return LeaseTTL
	}
	d.deep.mu.Lock()
	at := d.deep.claimedAt
	d.deep.mu.Unlock()
	if at.IsZero() {
		return 0
	}
	now := d.Now()
	return LeaseTTL - max(now.Sub(at), now.Round(0).Sub(at.Round(0)))
}

// holds reports whether this holder provably holds the lease now.
func (d *Duty) holds() bool { return d.left() > 0 }

// errLeaseUnrenewed is why nothing more is written of a run whose holder's
// claim ran out: a peer may hold the lease by then, and close the run.
var errLeaseUnrenewed = errors.New("the advisor's lease went unrenewed past its TTL")

// leased is ctx ended with this holder's claim, for a run's last writes, which
// can wait on the log longer than the claim stands.
func (d *Duty) leased(ctx context.Context) (context.Context, context.CancelFunc) {
	if d.Claim == nil {
		return context.WithCancel(ctx)
	}
	return context.WithTimeoutCause(ctx, d.left(), errLeaseUnrenewed)
}

// deepFlying reports whether a deep run is in flight here.
func (d *Duty) deepFlying() bool {
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	return d.deep.flying != nil
}

// cancelDeep stops the deep run in flight here, if any, and waits for it.
func (d *Duty) cancelDeep() {
	d.deep.mu.Lock()
	f := d.deep.flying
	d.deep.mu.Unlock()
	if f != nil {
		f.cancel()
		<-f.done
	}
}

// WaitDeep waits for the deep run in flight here, if any: for a caller that
// needs its record written before it reads.
func (d *Duty) WaitDeep() {
	d.deep.mu.Lock()
	f := d.deep.flying
	d.deep.mu.Unlock()
	if f != nil {
		<-f.done
	}
}

// deepSlot is the latest slot a deep run is due at, at or before now.
func (d *Duty) deepSlot(now time.Time) time.Time {
	local := now.In(d.Zone())
	night := time.Date(local.Year(), local.Month(), local.Day(), DeepNightHour, 0, 0, 0, local.Location())
	if night.After(local) {
		night = night.AddDate(0, 0, -1)
	}
	back := (int(local.Weekday()) + 6) % 7
	monday := time.Date(local.Year(), local.Month(), local.Day()-back, DeepMondayHour, 0, 0, 0, local.Location())
	if monday.After(local) {
		monday = monday.AddDate(0, 0, -7)
	}
	if monday.After(night) {
		return monday
	}
	return night
}

// deepOwed reports whether the latest slot is still to have its deep run: the model is
// assigned, and since that slot no deep run ended on its own terms.
func (d *Duty) deepOwed(last cadence) bool {
	if d.Deep == nil || !d.Deep.Assigned() {
		return false
	}
	slot := d.deepSlot(last.at())
	return last.before(DeepScope, slot) && last.before(DeepPassScope, slot)
}

// deepDue reports whether a deep run is due at a slot: it is owed one, and this holder has
// started none since, so one that failed waits for the next slot or the next holder.
func (d *Duty) deepDue(last cadence) bool {
	d.deep.mu.Lock()
	started := d.deep.last
	d.deep.mu.Unlock()
	return d.deepOwed(last) && (started.IsZero() ||
		started.Older(last.fleet, last.at().Sub(d.deepSlot(last.at()))))
}

// DeepScope is the scope a deep run that concluded is recorded under, so the
// next slot knows it ran.
const DeepScope = "deep"

// startDeep starts one deep run beside the tick, recorded under each of ids
// when it ends (a person's presses), or under one id at a slot: a new one, or
// the id of the run it takes over. prior is what the run did before this
// investigation, recorded with it as one run: a press's checks, or when the
// holder it takes the run over from began it. The run's lines carry its start,
// prior's where there is one, for a holder that closes it after this one stops.
func (d *Duty) startDeep(ctx context.Context, now time.Time, trigger Trigger, by string, ids []string, prior *Run) {
	runCtx, cancel := context.WithCancel(ctx)
	f := &flight{cancel: cancel, done: make(chan struct{})}
	started := advisor.FleetReading(d.Fleet).Started()
	d.deep.mu.Lock()
	d.deep.flying, d.deep.last = f, started
	d.deep.mu.Unlock()
	go func() {
		defer close(f.done)
		defer cancel()
		from := started
		if prior != nil {
			from = prior.StartedAt
		}
		run := d.runDeep(runCtx, now, from, trigger, by, ids[0])
		if prior != nil {
			run = joined(*prior, run)
		}
		var errs []error
		for _, id := range ids {
			run.ID = id
			errs = append(errs, d.conclude(runCtx, run))
		}
		// STOPPED, the lease lost or the duty's end, is no fault: the next holder runs the
		// press again, or closes the slot's run.
		if err := errors.Join(errs...); err != nil && runCtx.Err() == nil {
			log.WarnContext(ctx, "advisor_deep_run_not_recorded", "error", err.Error())
		}
		d.deep.mu.Lock()
		d.deep.flying = nil
		d.deep.mu.Unlock()
	}()
}

// joined is a run of two parts as one: begun when the prior part began (a
// press's checks), failed where either part failed.
func joined(prior, deep Run) Run {
	out := deep
	out.StartedAt, out.Classes = prior.StartedAt, prior.Classes
	out.Scopes = append(append([]ScopeRun{}, prior.Scopes...), deep.Scopes...)
	if prior.Status == RunFailed {
		out.Status = RunFailed
	}
	return out
}

// InterruptedSaid is what a run recorded interrupted says of why.
const InterruptedSaid = "The engine stopped during this run, so it did not finish. The next run starts fresh."

// closeUnowned closes every run whose holder stopped mid-run (package doc, "A
// run whose holder stopped"), and reports whether it took one over, which then
// runs beside the tick, under flights.
func (d *Duty) closeUnowned(ctx, flights context.Context, now time.Time, last cadence) (bool, error) {
	unowned, err := d.Log.Unowned(ctx)
	if err != nil {
		return false, fmt.Errorf("read the runs nobody holds: %w", err)
	}
	d.deep.mu.Lock()
	unowned = slices.DeleteFunc(unowned, func(u Unowned) bool {
		_, kept := d.deep.unrecorded[u.Run]
		return kept
	})
	d.deep.mu.Unlock()
	// THE NEWEST BEGUN WITHIN THE SLOT goes on where a deep run is still
	// due, from its checkpoint, rather than a second run starting afresh.
	slot, resume := d.deepSlot(last.at()), -1
	if d.deepOwed(last) {
		for i, u := range unowned {
			if !u.First.Before(slot) && (resume < 0 || u.Last.After(unowned[resume].Last)) {
				resume = i
			}
		}
	}
	var errs []error
	for i, u := range unowned {
		if i == resume {
			continue
		}
		stood, err := d.Log.Resume(ctx, u.Run)
		if err != nil {
			// LEFT FOR THE NEXT TICK: closed now, what it had spent would never be said.
			errs = append(errs, fmt.Errorf("read where the run %s stood: %w", u.Run, err))
			continue
		}
		ended := d.ended(u.Started)
		errs = append(errs, d.conclude(ctx, Run{ID: u.Run, Trigger: TriggerSchedule, StartedAt: begun(u, ended),
			EndedAt: ended, Status: RunInterrupted, Kind: advisordomain.RunKindDeep,
			Model: unfinished(InterruptedSaid, SpentBy(stood))}))
	}
	if resume < 0 {
		return false, errors.Join(errs...)
	}
	u := unowned[resume]
	log.InfoContext(ctx, "advisor_deep_run_taken_over", "run", u.Run)
	d.startDeep(flights, now, TriggerSchedule, "", []string{u.Run},
		&Run{StartedAt: begun(u, advisor.FleetReading(d.Fleet).Started()), Status: RunDone})
	return true, errors.Join(errs...)
}

// begun is when u began on the fleet's time, as its lines carry it, else at:
// lines an older build wrote carry no start, and the run is shown as of no
// length at the reading that closes or takes it over.
func begun(u Unowned, at fleettime.Started) fleettime.Started {
	if u.Started.IsZero() {
		return at
	}
	return u.Started
}

// runDeep is one deep run, reconciled with the log where it concluded.
func (d *Duty) runDeep(ctx context.Context, now time.Time, started fleettime.Started, trigger Trigger,
	by, id string) (run Run) {
	run = Run{ID: id, Trigger: trigger, By: by, StartedAt: started, Status: RunDone, Kind: advisordomain.RunKindDeep}
	defer func() { run.EndedAt = d.ended(run.StartedAt) }()
	// A RUN TAKEN OVER RESUMES from the newest checkpoint it wrote. Where the log does not
	// answer for one, the run fails: started over, it would spend its bounds again.
	resume, err := d.Log.Resume(ctx, id)
	var dismissed, live []advisor.Stored
	if err == nil {
		dismissed, err = d.Log.Dismissed(ctx)
	}
	if err == nil {
		live, err = d.Log.Live(ctx)
	}
	if err != nil {
		log.WarnContext(ctx, "advisor_records_unread", "run", id, "error", err.Error())
		run.Status = RunFailed
		run.Model = unfinished(cutWords("The Advisor's own records could not be read: "+err.Error()), SpentBy(resume))
		return run
	}
	// EACH LINE AND EACH CHECKPOINT ON THE LOG as it is written, so any node
	// reads the run's progress while it is in flight, and the next holder
	// resumes it; none once the lease may be a peer's, which owns the run.
	result, err := d.Deep.Deep(ctx, now, dismissed, live, DeepIO{
		Progress: func(l Line) {
			if !d.holds() {
				return
			}
			if perr := d.Log.Progress(ctx, id, started, l); perr != nil {
				log.WarnContext(ctx, "advisor_progress_not_recorded", "run", id, "error", perr.Error())
			}
		},
		Checkpoint: func(at time.Time, body json.RawMessage) {
			if !d.holds() {
				return
			}
			if cerr := d.Log.Checkpoint(ctx, id, at, body); cerr != nil {
				log.WarnContext(ctx, "advisor_checkpoint_not_recorded", "run", id, "error", cerr.Error())
			}
		},
		Resume: resume,
	})
	run.Model = result.Summary
	if err != nil {
		log.WarnContext(ctx, "advisor_deep_run_failed", "error", err.Error())
		run.Status = RunFailed
		return run
	}
	if !result.Failed {
		run.Scopes = append(run.Scopes, marked(DeepPassScope))
	}
	if result.Concluded || result.Partial {
		run.Scopes = append(run.Scopes, marked(DeepScope))
		d.finds(&run, advisor.Reading{At: now, Fleet: advisor.FleetReading(d.Fleet),
			Groups: []advisor.Group{advisor.GroupModel}, Partial: !result.Concluded}, result)
	}
	return run
}

// ONE PRESS, ONE RUN (ADR-0166). A person presses Run and never chooses a kind
// of run: the checks run at once, their findings recorded as they are found,
// and the run goes on into the deep investigation beside the tick, under the
// same id and the same progress line, recorded as one run with both parts.
// The deep part is kept, not run, where an investigation concluded within
// [DeepFreshFor], and cannot run where no model is assigned; the run says
// which, and why.

// DeepFreshFor is how long an investigation that concluded stands for a
// press: a press within it runs the checks and keeps that investigation
// rather than spend another. Six hours: the nightly one at 03:00 (and
// Monday's at 05:00, before the weekly report) serves the presses of the
// working morning, a press in the afternoon investigates again, and a
// company that presses all day pays for at most four investigations beside
// the nightly one, each within its own bound (2M tokens and 20 minutes by
// default), where every press investigating would pay for one a press.
const DeepFreshFor = 6 * time.Hour

// Why a run's deep part did not run, as its record says it.
const (
	// DeepKept is a deep part kept from an investigation that concluded
	// within [DeepFreshFor].
	DeepKept = "kept"
	// DeepNoModel is a deep part that could not run: no model is assigned.
	DeepNoModel = "no_model"
)

// pressed answers every press waiting with one run, recorded under each
// press's own id, so a press during a run joins the next. A press this
// holder already ran waits for its record, never run again. Its investigation
// flies under flights.
func (d *Duty) pressed(ctx, flights context.Context, now time.Time, requests []Request) error {
	d.deep.mu.Lock()
	requests = slices.DeleteFunc(requests, func(r Request) bool {
		_, ran := d.deep.unrecorded[r.Run]
		return ran
	})
	d.deep.mu.Unlock()
	if len(requests) == 0 {
		return nil
	}
	last, err := d.cadence(ctx)
	if err != nil {
		return fmt.Errorf("read when each group last ran: %w", err)
	}
	ids := make([]string, len(requests))
	for i, r := range requests {
		ids[i] = r.Run
	}
	first := requests[0]
	skipped, why := "", ""
	switch {
	case d.Deep == nil || !d.Deep.Assigned():
		skipped, why = DeepNoModel, "The Advisor has no model assigned (advisor.model), so the deep investigation could not run."
	case !last.due(DeepScope, DeepFreshFor):
		skipped, why = DeepKept, fmt.Sprintf("The deep investigation from %s ago is kept: another runs on a press "+
			"%s after it, and every night.", hoursAgo(last.last[DeepScope].Age(last.fleet)), hoursAgo(DeepFreshFor))
	}
	// THE CHECKS FIRST, their findings recorded as they are found; the daily
	// model pass with them only where no investigation follows and the day is
	// owed one, whose wait after a failure a person's press does not keep.
	rules := d.run(ctx, now, true, skipped != "" && d.passOwed(last), TriggerPerson, first.By, first.Run)
	rules.Kind = advisordomain.RunKindDeep
	if skipped == "" {
		if perr := d.Log.Progress(ctx, first.Run, rules.StartedAt, checksSaid(d.Now().UTC(), rules)); perr != nil {
			log.WarnContext(ctx, "advisor_progress_not_recorded", "run", first.Run, "error", perr.Error())
		}
		d.startDeep(flights, now, TriggerPerson, first.By, ids, &rules)
		return d.Log.Expire(ctx, now)
	}
	rules.Model = withSkipped(rules.Model, skipped, why, last.last[DeepScope].Shown())
	var errs []error
	for _, r := range requests {
		rules.ID, rules.By = r.Run, r.By
		errs = append(errs, d.conclude(ctx, rules))
	}
	return errors.Join(append(errs, d.Log.Expire(ctx, now))...)
}

// checksSaid is the progress line a run's checks end on at at, before it goes
// on into the investigation: failed, with why, where they could not read.
func checksSaid(at time.Time, r Run) Line {
	if r.Status == RunFailed {
		why := ""
		if len(r.Classes) > 0 {
			why = strings.Join(strings.Fields(r.Classes[0].Reason), " ")
		}
		return Line{At: at, Step: advisordomain.ProgressChecks, Failed: true, Text: "Checks could not finish", Why: why}
	}
	return Line{At: at, Step: advisordomain.ProgressChecks,
		Text: fmt.Sprintf("Checks done: %d new, %d closed", r.Count(advisor.StepOpen), r.Count(advisor.StepClose))}
}

// withSkipped is a run's model summary saying why its deep part did not run:
// skipped (kept or no_model), the reason in words, and for a kept part when
// the investigation it keeps ran.
func withSkipped(model any, skipped, why string, from time.Time) map[string]any {
	out := map[string]any{}
	if model != nil {
		if raw, err := json.Marshal(model); err == nil {
			_ = json.Unmarshal(raw, &out)
		}
	}
	out["skipped"] = skipped
	if _, said := out["reason"]; !said || skipped == DeepNoModel {
		out["reason"] = why
	}
	if skipped == DeepKept {
		out["kept_from"] = from.UTC()
	}
	if _, has := out["status"]; !has {
		out["status"] = string(advisor.PassDone)
		if skipped == DeepNoModel {
			out["status"] = string(advisor.PassFailed)
		}
	}
	return out
}

// hoursAgo is a span as a person reads it: whole hours, or minutes under one.
func hoursAgo(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return fmt.Sprintf("%d h", int(d/time.Hour))
}

// A RUN ALWAYS CONCLUDES. A run whose record the log refuses would leave the
// request that started it waiting, and the next tick would run it again from
// the start, spending its whole budget each time. Its record is written again
// as failed, saying why in a few words: the record that cannot be refused. One
// the log did not say it took (it was unreachable, or its answer was lost) is
// kept here as it ended and recorded again on every tick that holds the lease,
// which never runs it again.

// maxFailedWords bounds what a failed record says of why.
const maxFailedWords = 240

// conclude writes how run ended while this holder's claim stands, and keeps the run for a later
// tick where the log did not say it took it all. None is kept that was stopped with its step, as
// the lease was lost: it is the next holder's to run, unless its model was done by then, which is
// paid for whoever writes it.
func (d *Duty) conclude(ctx context.Context, run Run) error {
	writes, done := d.leased(ctx)
	defer done()
	err := context.Cause(writes)
	if err == nil {
		err = d.write(writes, &run)
	}
	d.deep.mu.Lock()
	defer d.deep.mu.Unlock()
	if err == nil {
		delete(d.deep.unrecorded, run.ID)
		return nil
	}
	if run.over() || ctx.Err() == nil && !run.costless() {
		if d.deep.unrecorded == nil {
			d.deep.unrecorded = map[string]Run{}
		}
		d.deep.unrecorded[run.ID] = run
	}
	return fmt.Errorf("record the run %s: %w", run.ID, err)
}

// costless reports whether r is a run of the rules alone that nobody asked for. The next tick
// makes it again for nothing, so none waits for a log that is away: it would be owed one a minute.
func (r Run) costless() bool {
	return r.Kind == "" && r.Trigger != TriggerPerson && !r.marks(PassTriedScope)
}

// write writes what run's model found and then its record. Where the log refuses the record it is
// recorded as failed saying why and what it spent, with what it concluded about, and then with only
// that its model's pass was made, or the next tick would make it again.
func (d *Duty) write(ctx context.Context, run *Run) error {
	if err := d.settle(ctx, run.found); err != nil {
		return err
	}
	err := d.Log.RecordRun(ctx, *run)
	if !errors.Is(err, advisordomain.ErrInvalid) {
		return err
	}
	log.WarnContext(ctx, "advisor_run_not_recorded", "run", run.ID, "error", err.Error())
	run.Status = RunFailed
	run.Model = unfinished(cutWords("The run's record could not be kept, so it is recorded as failed: "+err.Error()),
		SpentOf(run.Model))
	if err = d.Log.RecordRun(ctx, *run); errors.Is(err, advisordomain.ErrInvalid) {
		run.Classes = nil
		run.Scopes = slices.DeleteFunc(slices.Clone(run.Scopes), func(s ScopeRun) bool { return !MarksAPass(s.Scope) })
		err = d.Log.RecordRun(ctx, *run)
	}
	return err
}

// recordKept records again every run this holder ran and could not record:
// a press, a slot's deep run or a run of the rules alike.
func (d *Duty) recordKept(ctx context.Context) error {
	d.deep.mu.Lock()
	kept := slices.SortedFunc(maps.Values(d.deep.unrecorded), func(a, b Run) int { return strings.Compare(a.ID, b.ID) })
	d.deep.mu.Unlock()
	var errs []error
	for _, run := range kept {
		errs = append(errs, d.conclude(ctx, run))
	}
	return errors.Join(errs...)
}

// cutWords is s at most [maxFailedWords] bytes, whole runes.
func cutWords(s string) string {
	if len(s) <= maxFailedWords {
		return s
	}
	s = s[:maxFailedWords]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
