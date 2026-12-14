package control

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httprelay"
)

// HoldReportWait is how long a hold's trace waits past its end for its box's
// report before it is published without it: one poll's hold, which
// internal/api/mcpbridge holds a relay's poll for (httprelay's Heartbeat), so
// the answer telling the box of the end is under way within it, and its
// relay posts the report it is handed as soon as the box ends its hold.
const HoldReportWait = httprelay.Heartbeat

// traceWithin bounds one publication of a hold's trace: a lease's lifetime,
// as a run's end is asked for, so a store or broker that has not answered
// within it is down, and the trace is left untraced rather than holding a
// node's close.
const traceWithin = coord.BrowserControlTTL

// Held is a person's hold of a job's browser as the job's node keeps it (the
// package doc's "The hold's report and trace"): the job's run, seat and
// launch; its tenure, live as it is opened, ended as it is ended or traced;
// when the box first told this node it held it, by this node's clock, zero
// where it never did; whether the job's model connection held the browser
// throughout, by its check-ins: the newest as the job first read the tenure
// live, or the first after where none had come, and each after, false where
// none came; and the box's report, nil where none came within HoldReportWait
// or the run ended under the hold; and what the holder said as they handed it
// back, where the job's own compare-and-set ended the tenure so: their Result,
// which the record keeps, and their Note, which only the trace does; and how
// fast their input showed, which only the trace carries, nil for no sample.
type Held struct {
	Turn, Seat string
	Launch     uuid.UUID
	Tenure     coord.BrowserControlTenure
	ArmedAt    time.Time
	HeldOff    bool
	Report     *browser.HoldReport
	Result     browser.HandBackResult
	Note       string `untrusted:"fence"`
	Latency    *types.HoldLatency
}

// HoldBook is where a node's controls keep each hold they follow: the
// engine's (internal/engine's browsercontrol.go). Opened puts a tenure a job
// read live on its run's record, Ended completes it there as it ended, and
// Published traces it under the run's identity.
type HoldBook interface {
	Opened(ctx context.Context, h Held) error
	Ended(ctx context.Context, h Held) error
	Published(ctx context.Context, h Held) error
}

// reportIDsKept is how many of one tenure's reports a job remembers taking,
// by id, so a post repeated after its answer was lost changes nothing: a
// relay posts a report for 30 s at most (internal/browser/boxhelper/live's
// OutcomeGiveUpMS), and a box reports a tenure again only once the hold it
// placed again ended, a lapse of a lease's TTL after the first, so two can be
// posted at once and four keeps every report a repeat can be of, twice over.
const reportIDsKept = 4

// reported is one tenure's box reports as a job took them: their merge, and
// the ids of the newest reportIDsKept.
type reported struct {
	report browser.HoldReport
	ids    []string
}

// take merges r into what was taken, unless a report of its id was, answering
// whether r was new.
func (p *reported) take(r browser.HoldReport) bool {
	if slices.Contains(p.ids, r.ID) {
		return false
	}
	if len(p.ids) == 0 {
		p.report = r
	} else {
		p.report = merged(p.report, r)
	}
	p.ids = append(p.ids, r.ID)
	if over := len(p.ids) - reportIDsKept; over > 0 {
		p.ids = slices.Delete(p.ids, 0, over)
	}
	return true
}

// final is what was taken, as a trace carries it: nil for nothing.
func (p *reported) final() *browser.HoldReport {
	if len(p.ids) == 0 {
		return nil
	}
	r := p.report
	return &r
}

// unreported is a trace waiting for its box's report, with what the job took
// of the tenure's reports before its end, the box keeping its hold again, and
// its timer at HoldReportWait.
type unreported struct {
	held  Held
	got   reported
	timer *time.Timer
}

// Checkin takes the box's check-in (internal/browser's Checkin): every part of
// a person's control it names, and every frame rate its relay takes, kept for
// the job's life, since a launch's helper never changes and the relay's own
// check-in, its supervisor absent, names no part, so what the box plays is
// known once its helper's has come; whether the box's supervisor answers,
// which with no hold among those parts leaves nobody able to take the browser,
// so a wait looks again where that changes (wait.go); and whether the job's
// model connection holds the browser, which the live tenure's tally counts,
// the job's first check-in starting the tally of a tenure it read live before
// any came. It never wakes the hub, whose call it is, and answers whether the
// poll's answer moved: a box come to play batch and name the control rate
// under a stated hold is asked that rate.
func (j *Job) Checkin(c browser.Checkin) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return false
	}
	untakable, before := j.untakableLocked(), j.saidLocked()
	for _, p := range c.Plays {
		if !slices.Contains(j.plays, p) {
			j.plays = append(j.plays, p)
		}
	}
	for _, fps := range c.Rates {
		if !slices.Contains(j.rates, fps) {
			j.rates = append(j.rates, fps)
		}
	}
	if j.checkedIn {
		j.heldOff = j.heldOff && c.Connected
	} else {
		j.heldOff = c.Connected
	}
	j.checkedIn, j.connected = true, c.Connected
	j.answering = c.Supervisor == browser.SupervisorAnswering
	j.helperIn = j.helperIn || j.answering
	if j.untakableLocked() != untakable {
		j.movedWaitsLocked()
	}
	return j.saidLocked() != before
}

// Report takes a hold report the box posted, once by its id: the trace of
// its epoch waiting for it is published with it now, merged with those the
// job took of the tenure before its end; one of the live tenure, whose end
// the job has not read, waits for that trace, merged with any taken before,
// the box having placed the hold again after its own lapsed; any other is of
// no hold the job traces, and is dropped.
func (j *Job) Report(r browser.HoldReport) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return
	}
	if u := j.traces[r.Epoch]; u != nil {
		if !u.got.take(r) {
			return
		}
		u.timer.Stop()
		delete(j.traces, r.Epoch)
		u.held.Report = u.got.final()
		j.tracedLocked(u.held)
		return
	}
	if j.live == nil || j.live.Epoch != r.Epoch {
		return
	}
	if j.early == nil {
		j.early = &reported{}
	}
	j.early.take(r)
}

// tallyLocked starts the live tenure's tally as the job first reads it live:
// held off while the newest check-in says the job's model connection holds
// the browser, and while each after does. A job that has taken none, as one
// opened by a seat move or a recovery mid-hold has not, its relay restating
// the check-in only once the new hub answers it, which follows this read,
// starts it at its first ([Job.Checkin]): no check-in yet is no word on the
// connection, never one that it was gone. A report of another tenure no end
// took is no longer any trace's. Under mu.
func (j *Job) tallyLocked() {
	j.tallied, j.heldOff = j.live.Epoch, j.connected
	if j.early != nil && j.early.report.Epoch != j.live.Epoch {
		j.early = nil
	}
}

// heldLocked is t's trace as the job knows it, t a tenure it read live, with
// what its person said where the job's own hand-back ended it. Under mu.
func (j *Job) heldLocked(t coord.BrowserControlTenure) Held {
	h := Held{Turn: j.turn, Seat: j.seat, Launch: j.launch, Tenure: t, HeldOff: j.tallied == t.Epoch && j.heldOff}
	if j.heldEpoch == t.Epoch {
		h.ArmedAt = j.heldSince.UTC()
	}
	if b := j.handedOf(t); b != nil {
		h.Result, h.Note = b.result, b.note
	}
	return h
}

// traceLocked traces t, a tenure the job read live that ended: published at
// once with the reports the job took of it before its end, unless the newest
// state says the box keeps its hold again, placed after its own lapsed, whose
// report it then waits for; else once a report comes or HoldReportWait on.
// Under mu.
func (j *Job) traceLocked(t coord.BrowserControlTenure) {
	h := j.heldLocked(t)
	var got reported
	if j.early != nil && j.early.report.Epoch == t.Epoch {
		got, j.early = *j.early, nil
	}
	if len(got.ids) > 0 && j.boxKeeps != t.Epoch {
		h.Report = got.final()
		j.tracedLocked(h)
		return
	}
	epoch := t.Epoch
	j.traces[epoch] = &unreported{held: h, got: got,
		timer: time.AfterFunc(HoldReportWait, func() { j.unreported(epoch) })}
}

// unreported publishes epoch's trace with what the job took of its box's
// reports, no report having come within HoldReportWait.
func (j *Job) unreported(epoch int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if u := j.traces[epoch]; u != nil && !j.closed {
		delete(j.traces, epoch)
		u.held.Report = u.got.final()
		j.tracedLocked(u.held)
	}
}

// closeTracesLocked publishes every trace still waiting for its report as the
// job closes, with what it took of its reports, a later one going to
// whichever hub serves its box next. Under mu.
func (j *Job) closeTracesLocked() {
	for epoch, u := range j.traces {
		u.timer.Stop()
		delete(j.traces, epoch)
		u.held.Report = u.got.final()
		j.tracedLocked(u.held)
	}
	j.early = nil
}

// tracedLocked publishes h, a tenure's trace with what the job took of its
// box's reports and how fast its person's input showed, lets go of its
// epoch's batches, each still waiting answered pending, and readies its untold
// end for a wait with its report. Under mu.
func (j *Job) tracedLocked(h Held) {
	h.Latency = j.latency[h.Tenure.Epoch].latency()
	j.dropBatchesLocked(h.Tenure.Epoch)
	j.controls.trace(h)
	j.reportedLocked(h)
}

// merged is a and b, two reports of one tenure's holds, the box having
// placed it again, as one within a report's bounds: each origin once, the
// first browser.MaxReportOrigins; the tabs each way, the first
// browser.MaxReportTabs, the rest counted; and the counts summed.
func merged(a, b browser.HoldReport) browser.HoldReport {
	m := b
	m.Origins = slices.Clone(a.Origins)
	for _, o := range b.Origins {
		if len(m.Origins) < browser.MaxReportOrigins && !slices.Contains(m.Origins, o) {
			m.Origins = append(m.Origins, o)
		}
	}
	m.More = summed(a.More, b.More)
	m.TabsOpened, m.TabsClosed = slices.Concat(a.TabsOpened, b.TabsOpened), slices.Concat(a.TabsClosed, b.TabsClosed)
	for _, tabs := range []*[]browser.ReportedTab{&m.TabsOpened, &m.TabsClosed} {
		if over := len(*tabs) - browser.MaxReportTabs; over > 0 {
			*tabs, m.More = (*tabs)[:browser.MaxReportTabs], summed(m.More, int64(over))
		}
	}
	m.ModelRefused, m.Cut, m.Hubs = summed(a.ModelRefused, b.ModelRefused), a.Cut || b.Cut, max(a.Hubs, b.Hubs)
	return m
}

// summed is a and b, counts of zero or more a box claims, added and held at
// math.MaxInt64 rather than wrapping below zero.
func summed(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// trace publishes h in the controls' book on their own loop, which outlives
// the job handing it, within traceWithin: one the book could not publish, or
// handed once the controls closed, is logged, and the hold goes untraced.
func (c *Controls) trace(h Held) {
	if !c.outlive(func(ctx context.Context) { c.publish(ctx, h) }) {
		untraced(context.WithoutCancel(c.life), h, ErrClosed)
	}
}

// recorded keeps h on its run's record through the book, opened or ended as
// its tenure stands, on the controls' loop, which outlives the job handing
// it: one handed once the controls closed is logged, and the record lacks it.
func (c *Controls) recorded(h Held) {
	if !c.outlive(func(ctx context.Context) { c.record(ctx, h) }) {
		unrecorded(context.WithoutCancel(c.life), h, ErrClosed)
	}
}

// record keeps h on its run's record within traceWithin, on the caller's
// loop, asking again at the pace while the book fails: the store it writes to
// is the one a failed lease read waits on. One the book never wrote is
// logged, and the run's review lacks the hold or its end.
func (c *Controls) record(ctx context.Context, h Held) {
	ctx, cancel := context.WithTimeout(ctx, traceWithin)
	defer cancel()
	write := c.book.Opened
	if h.Tenure.Ended() {
		write = c.book.Ended
	}
	for failures := 1; ; failures++ {
		err := write(ctx, h)
		if err == nil {
			return
		}
		timer := time.NewTimer(paceAfter(failures))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			unrecorded(context.WithoutCancel(ctx), h, err)
			return
		}
	}
}

// unrecorded logs h going unrecorded for err.
func unrecorded(ctx context.Context, h Held, err error) {
	log.WarnContext(ctx, "executor_browser_hold_unrecorded", "turn_id", h.Turn, "launch_id", h.Launch.String(),
		"seat", h.Seat, "epoch", h.Tenure.Epoch, "ended", h.Tenure.Ended(), "error", err.Error(),
		"detail", "the run's record lacks this person's hold of its browser, or its end, for its review")
}

// publish publishes h in the book within traceWithin, on the caller's loop.
func (c *Controls) publish(ctx context.Context, h Held) {
	ctx, cancel := context.WithTimeout(ctx, traceWithin)
	defer cancel()
	if err := c.book.Published(ctx, h); err != nil {
		untraced(ctx, h, err)
	}
}

// untraced logs h going untraced for err.
func untraced(ctx context.Context, h Held, err error) {
	log.WarnContext(ctx, "executor_browser_hold_untraced", "turn_id", h.Turn, "launch_id", h.Launch.String(),
		"seat", h.Seat, "epoch", h.Tenure.Epoch, "error", err.Error(),
		"detail", "the run's trace lacks this person's hold of its browser")
}
