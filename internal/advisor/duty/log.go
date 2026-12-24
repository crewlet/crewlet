package duty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// LogReads is the advisor log's read side as the duty reads it: this node's
// copy, or the router's from a data node.
type LogReads interface {
	NonClosed(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.FindingRow, error)
	Findings(ctx context.Context, f advisordomain.Filter, fresh statelog.Freshness) ([]advisordomain.FindingRow, string, error)
	PendingRequests(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error)
	Unowned(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.UnownedRun, error)
	LastRunOfClasses(ctx context.Context, fresh statelog.Freshness) (map[string]time.Time, error)
	Key(ctx context.Context, key string, fresh statelog.Freshness) (advisordomain.KeyRow, bool, error)
	Report(ctx context.Context, week string, fresh statelog.Freshness) (advisordomain.ReportRow, bool, error)
	Tally(ctx context.Context, from, to time.Time, fresh statelog.Freshness) (advisordomain.Tally, error)
	Looks(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error)
	Checkpoint(ctx context.Context, run string, fresh statelog.Freshness) (json.RawMessage, bool, error)
}

// LogWrites is the advisor log's write side as the duty writes it.
type LogWrites interface {
	Open(ctx context.Context, c advisordomain.Call, o advisordomain.Opening, ifMatch uint64) (statelog.Result, error)
	Revise(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Revision, ifMatch uint64) (statelog.Result, error)
	Refresh(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Refresh, ifMatch uint64) (statelog.Result, error)
	Move(ctx context.Context, c advisordomain.Call, key string, m advisordomain.Move, ifMatch uint64) (statelog.Result, error)
	RecordRun(ctx context.Context, c advisordomain.Call, r advisordomain.RunRecord) (statelog.Result, error)
	Progress(ctx context.Context, c advisordomain.Call, p advisordomain.RunProgress) (statelog.Result, error)
	Expire(ctx context.Context, c advisordomain.Call, day time.Time, e advisordomain.Expiry) (statelog.Result, error)
	WriteReport(ctx context.Context, c advisordomain.Call, r advisordomain.Report) (statelog.Result, error)
	Explain(ctx context.Context, c advisordomain.Call, key string, e advisordomain.Explanation) (statelog.Result, error)
	Look(ctx context.Context, c advisordomain.Call, key string, l advisordomain.Look) (statelog.Result, error)
	Act(ctx context.Context, c advisordomain.Call, key string, a advisordomain.Act) (statelog.Result, error)
	BeginRun(ctx context.Context, c advisordomain.Call, r advisordomain.RunBegun) (statelog.Result, error)
}

// Engine is who the duty writes as: the engine itself, never a person.
var Engine = iam.Actor{Name: "advisor", Kind: iam.ActorSystem}

// LogOf is the advisor log as the duty reads and writes it, through reads
// and writes, its operations minted on now.
func LogOf(reads LogReads, writes LogWrites, now func() time.Time) Log {
	return advisorLog{reads: reads, writes: writes, now: now, by: Engine}
}

// RecordFor publishes t, decided at now, as by: a step a person's re-check
// took. Unlike the duty's, every refusal is returned, the caller's to answer.
func RecordFor(ctx context.Context, reads LogReads, writes LogWrites, by iam.Actor, t advisor.Transition,
	now time.Time) error {

	_, err := advisorLog{reads: reads, writes: writes, now: func() time.Time { return now }, by: by}.record(ctx, t, now)
	return err
}

type advisorLog struct {
	reads  LogReads
	writes LogWrites
	now    func() time.Time
	by     iam.Actor
}

// fresh is every read the duty makes: its own writes, read back on the node
// that made them.
var fresh = statelog.Freshness{Level: statelog.ReadSession}

func (l advisorLog) call(name string) advisordomain.Call {
	return advisordomain.Call{By: l.by, OpID: statelog.NewOpID(l.now(), name)}
}

// Live is every open and applied finding, as Reconcile compares them.
func (l advisorLog) Live(ctx context.Context) ([]advisor.Stored, error) {
	rows, err := l.reads.NonClosed(ctx, fresh)
	if err != nil {
		return nil, err
	}
	return StoredOf(rows)
}

// Dismissed is every model finding a person dismissed, newest first, a page
// at a time to the bound a pass is told of.
func (l advisorLog) Dismissed(ctx context.Context) ([]advisor.Stored, error) {
	var out []advisor.Stored
	f := advisordomain.Filter{Closed: true, Class: string(advisor.ClassModel), Limit: advisordomain.MaxPageSize}
	for range maxDismissedPages {
		rows, next, err := l.reads.Findings(ctx, f, fresh)
		if err != nil {
			return nil, err
		}
		stored, err := StoredOf(rows)
		if err != nil {
			return nil, err
		}
		for _, s := range stored {
			if s.State == advisor.StateDismissed {
				out = append(out, s)
			}
		}
		if next == "" {
			break
		}
		f.Cursor = next
	}
	return out, nil
}

// maxDismissedPages bounds how many dismissed model findings a pass is told
// of: five pages of the newest, more than a quarter of daily passes lists.
const maxDismissedPages = 5

// LastDone is when a run last concluded about each scope and group, read back
// as the fleet's time each run's record was stamped on.
func (l advisorLog) LastDone(ctx context.Context) (map[string]fleettime.Started, error) {
	ended, err := l.reads.LastRunOfClasses(ctx, fresh)
	if err != nil {
		return nil, err
	}
	out := make(map[string]fleettime.Started, len(ended))
	for scope, at := range ended {
		out[scope] = storedStart(at)
	}
	return out, nil
}

// storedStart is a run's instant as its record stores it.
//
//fleettime:decode
func storedStart(at time.Time) fleettime.Started { return fleettime.StoredStarted(at) }

// Requested is every Run no run has answered yet.
func (l advisorLog) Requested(ctx context.Context) ([]Request, error) {
	rows, err := l.reads.PendingRequests(ctx, fresh)
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, Request{Run: r.ID, By: r.By, Kind: r.Kind})
	}
	return out, nil
}

// Unowned is every run that wrote progress and has no row.
func (l advisorLog) Unowned(ctx context.Context) ([]Unowned, error) {
	rows, err := l.reads.Unowned(ctx, fresh)
	if err != nil {
		return nil, err
	}
	out := make([]Unowned, 0, len(rows))
	for _, r := range rows {
		out = append(out, Unowned{Run: r.Run, First: r.First, Last: r.Last, Started: r.Started})
	}
	return out, nil
}

// Record publishes t. A key another writer moved since the run read it, one
// held quiet by a dismissal, one a peer opened first and one the log holds no
// more are left for the next run, which reads them as they now are: so is one
// an earlier attempt of the same step moved.
func (l advisorLog) Record(ctx context.Context, t advisor.Transition, now time.Time) error {
	err := taken(l.record(ctx, t, now))
	if errors.Is(err, advisordomain.ErrStaleVersion) || errors.Is(err, advisordomain.ErrHeld) ||
		errors.Is(err, advisordomain.ErrExists) || errors.Is(err, advisordomain.ErrNotFound) {
		return nil
	}
	return err
}

func (l advisorLog) record(ctx context.Context, t advisor.Transition, now time.Time) (statelog.Result, error) {
	none := statelog.Result{}
	switch t.Step {
	case advisor.StepOpen:
		o := *t.Observed
		key, held, err := l.reads.Key(ctx, o.Key(), fresh)
		if err != nil {
			return none, err
		}
		if held {
			o.Finding = advisor.WithoutIneffective(o.Finding, key.Ineffective)
		}
		body, err := json.Marshal(o)
		if err != nil {
			return none, err
		}
		f := o.Finding
		return l.writes.Open(ctx, l.call("advisor_open"), advisordomain.Opening{
			Episode: advisordomain.EpisodeID(o.Key(), now), Key: o.Key(), Class: string(f.Class),
			Source: sourceOf(f), Actor: advisordomain.Actor(f.Actor), Area: string(f.Area),
			Severity: advisordomain.Severity(f.Severity), SubjectKind: string(f.Subject.Kind),
			SubjectID: advisor.SubjectID(f.Subject), Revision: 1,
			VerdictDigest: advisor.VerdictDigest(f), FixDigest: advisor.FixDigest(f.Fix), Body: body,
		}, advisordomain.NoIfMatch)
	case advisor.StepRevise:
		o, s := *t.Observed, t.Stored
		body, moved, err := bodyAndMoved(o, t.Moved)
		if err != nil {
			return none, err
		}
		return l.writes.Revise(ctx, l.call("advisor_revise"), o.Key(), advisordomain.Revision{
			Episode: s.ID, Revision: s.Revision + 1, Severity: advisordomain.Severity(o.Finding.Severity),
			VerdictDigest: advisor.VerdictDigest(o.Finding), FixDigest: advisor.FixDigest(o.Finding.Fix),
			Body: body, Moved: moved,
		}, s.Version)
	case advisor.StepRefresh:
		o, s := *t.Observed, t.Stored
		body, err := json.Marshal(o)
		if err != nil {
			return none, err
		}
		return l.writes.Refresh(ctx, l.call("advisor_refresh"), o.Key(), advisordomain.Refresh{
			Episode: s.ID, Revision: s.Revision, Body: body}, s.Version)
	case advisor.StepClose:
		s := t.Stored
		_, moved, err := bodyAndMoved(s.Observation, t.Moved)
		if err != nil {
			return none, err
		}
		return l.writes.Move(ctx, l.call("advisor_close"), s.Observation.Key(), advisordomain.Move{
			Episode: s.ID, Event: advisordomain.EventClosed, State: advisordomain.State(t.State),
			Reason: advisordomain.CloseReason(t.Reason), Moved: moved}, s.Version)
	case advisor.StepIneffective:
		s := t.Stored
		_, moved, err := bodyAndMoved(s.Observation, t.Moved)
		if err != nil {
			return none, err
		}
		return l.writes.Move(ctx, l.call("advisor_ineffective"), s.Observation.Key(), advisordomain.Move{
			Episode: s.ID, Event: advisordomain.EventIneffective, State: advisordomain.StateOpen,
			FixDigest: s.AppliedFix, Moved: moved}, s.Version)
	}
	return none, fmt.Errorf("duty: %q is not a step the log records", t.Step)
}

// bodyAndMoved is o and moved as the log keeps them.
func bodyAndMoved(o advisor.Observation, moved []advisor.Moved) (json.RawMessage, json.RawMessage, error) {
	body, err := json.Marshal(o)
	if err != nil {
		return nil, nil, err
	}
	if len(moved) == 0 {
		return body, nil, nil
	}
	m, err := json.Marshal(moved)
	return body, m, err
}

// sourceOf is f's source as the log keeps it: the model's, or a rule's.
func sourceOf(f advisor.Finding) advisordomain.Source {
	if f.Source == advisor.SourceModel {
		return advisordomain.SourceModel
	}
	return advisordomain.SourceRule
}

// ScopeRecord is one scope as a run record keeps it: the class key names the
// scope, and the counts are how many of its findings each step took.
type ScopeRecord struct {
	Class    string                    `json:"class"`
	Status   advisordomain.ClassStatus `json:"status"`
	Opened   int                       `json:"opened"`
	Revised  int                       `json:"revised"`
	Resolved int                       `json:"resolved"`
	// Outcome and Reason are a class's line rather than a scope's: what the
	// run concluded about it, and why where it could not judge.
	Outcome advisor.Outcome `json:"outcome,omitempty"`
	Reason  string          `json:"reason,omitempty"`
}

// errUntold is a write the log answered nothing certain of.
var errUntold = errors.New("the advisor's log did not say whether it took the write: it is written again, and kept once")

// taken is a write's error, [errUntold] where the log could not say whether it took it: a
// caller that took that for done would lose a record nobody holds.
func taken(res statelog.Result, err error) error {
	if err == nil && res.Outcome == statelog.OutcomeUnknown {
		return errUntold
	}
	return err
}

// RecordRun publishes how r ended.
func (l advisorLog) RecordRun(ctx context.Context, r Run) error {
	scopes := make([]ScopeRecord, 0, len(r.Scopes))
	for _, s := range r.Scopes {
		status := advisordomain.ClassDone
		if s.Status == ScopeUnread {
			status = advisordomain.ClassUnread
		}
		scopes = append(scopes, ScopeRecord{Class: s.Scope, Status: status, Opened: s.Steps[advisor.StepOpen],
			Revised: s.Steps[advisor.StepRevise], Resolved: s.Steps[advisor.StepClose]})
	}
	// EACH CLASS'S OUTCOME rides beside the scopes, told apart by its
	// outcome: a class that could not judge says so (ADR-0166).
	for _, c := range r.Classes {
		status := advisordomain.ClassDone
		if c.Outcome == advisor.OutcomeUnread {
			status = advisordomain.ClassUnread
		}
		scopes = append(scopes, ScopeRecord{Class: string(c.Class), Status: status, Outcome: c.Outcome,
			Reason: c.Reason})
	}
	classes, err := json.Marshal(scopes)
	if err != nil {
		return err
	}
	model := json.RawMessage("null")
	if r.Model != nil {
		if model, err = json.Marshal(r.Model); err != nil {
			return fmt.Errorf("%w: a run's summary that does not encode: %w", advisordomain.ErrInvalid, err)
		}
	}
	status := advisordomain.RunDone
	switch r.Status {
	case RunFailed:
		status = advisordomain.RunFailed
	case RunInterrupted:
		status = advisordomain.RunInterrupted
	}
	err = taken(l.writes.RecordRun(ctx, l.call("advisor_run"), advisordomain.RunRecord{
		Run: r.ID, Trigger: advisordomain.Trigger(r.Trigger), By: r.By, StartedAt: r.StartedAt,
		EndedAt: r.EndedAt, Status: status, Classes: classes, Model: model, RunKind: r.Kind}))
	// A RUN RECORDED FIRST STANDS: an earlier attempt that landed unanswered,
	// or the next holder closing a run it found nobody held.
	if errors.Is(err, advisordomain.ErrExists) {
		return nil
	}
	return err
}

// Expire publishes the day's retention once; a day already expired is done.
func (l advisorLog) Expire(ctx context.Context, now time.Time) error {
	day, e := advisordomain.ExpiryFor(now)
	_, err := l.writes.Expire(ctx, l.call("advisor_expire"), day, e)
	if errors.Is(err, advisordomain.ErrExists) {
		return nil
	}
	return err
}

// Report is the report of week as the log keeps it, nil where none was written.
func (l advisorLog) Report(ctx context.Context, week string) (*advisor.Report, error) {
	row, written, err := l.reads.Report(ctx, week, statelog.Freshness{Level: statelog.ReadSession})
	if err != nil || !written {
		return nil, err
	}
	return ReportOf(row)
}

// ReportOf is a report row as it was written.
func ReportOf(row advisordomain.ReportRow) (*advisor.Report, error) {
	var r advisor.Report
	if err := json.Unmarshal(row.Body, &r); err != nil {
		return nil, fmt.Errorf("duty: decode the report of %s: %w", row.Week, err)
	}
	r.Week, r.From, r.To = row.Week, row.From, row.To
	return &r, nil
}

// Tally counts the findings of [from, to).
func (l advisorLog) Tally(ctx context.Context, from, to time.Time) (advisor.Tally, error) {
	t, err := l.reads.Tally(ctx, from, to, statelog.Freshness{Level: statelog.ReadSession})
	return advisor.Tally{Opened: t.Opened, Resolved: t.Resolved, EndedAlone: t.EndedAlone, Applied: t.Applied,
		Dismissed: t.Dismissed}, err
}

// WriteReport writes a week's report once; a week another holder wrote is done.
func (l advisorLog) WriteReport(ctx context.Context, r advisor.Report) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	err = taken(l.writes.WriteReport(ctx, l.call("advisor_report"),
		advisordomain.Report{Week: r.Week, From: r.From, To: r.To, Body: body}))
	if errors.Is(err, advisordomain.ErrExists) {
		return nil
	}
	return err
}

// Explain writes the model's explanation of a finding's verdict. A finding
// whose verdict moved since the pass read it, or that closed, is left for the
// next pass to explain as it then is.
func (l advisorLog) Explain(ctx context.Context, e advisor.Explained) error {
	err := taken(l.writes.Explain(ctx, l.call("advisor_explain"), e.Key,
		advisordomain.Explanation{Episode: e.ID, VerdictDigest: e.VerdictDigest, Text: e.Text}))
	if errors.Is(err, advisordomain.ErrStaleVersion) || errors.Is(err, advisordomain.ErrNotFound) {
		return nil
	}
	return err
}

// Looks is the newest looks, each with how it ended and whether it spent anything.
func (l advisorLog) Looks(ctx context.Context) ([]advisor.LookRun, error) {
	rows, err := l.reads.Looks(ctx, fresh)
	if err != nil {
		return nil, err
	}
	out := make([]advisor.LookRun, len(rows))
	for i, r := range rows {
		out[i] = advisor.LookRun{ID: r.ID, Findings: r.Findings, Began: r.RequestedAt, Ended: r.RecordedAt,
			Failed: r.Status == advisordomain.RunFailed || r.Status == advisordomain.RunInterrupted, Spent: spent(r.Model)}
	}
	return out, nil
}

// spent reports whether a look cost anything, as its record says. One that does not say, as one
// interrupted does not, may have.
func spent(model json.RawMessage) bool {
	var s struct {
		Spent *bool `json:"spent"`
	}
	return json.Unmarshal(model, &s) != nil || s.Spent == nil || *s.Spent
}

// BeginLook writes that run begins to look into findings.
func (l advisorLog) BeginLook(ctx context.Context, run string, findings []string) error {
	return taken(l.writes.BeginRun(ctx, l.call("advisor_look_begin"), advisordomain.RunBegun{Run: run,
		Trigger: advisordomain.TriggerEvent, RunKind: advisordomain.RunKindLook, Findings: findings}))
}

// KeepLook writes what a look into one finding came to. A finding that closed meanwhile
// keeps it for the next episode of its key; one the log holds no more is let go.
func (l advisorLog) KeepLook(ctx context.Context, given time.Time, k advisor.Looked) error {
	call := advisordomain.Call{By: l.by, OpID: statelog.DeriveOpID(given, "advisor_look", k.Run, k.ID)}
	look := advisordomain.Look{Episode: k.ID, Run: k.Run,
		Severity: advisordomain.Severity(k.Severity), VerdictDigest: k.VerdictDigest,
		Outcome: advisordomain.LookOutcome(k.Outcome), Cause: k.Cause, Advice: k.Advice, Read: k.Read,
		For: advisor.LookStands}
	if k.Outcome == advisor.LookFixed {
		look.FixDigest, look.EffectDueAt, look.Fixes = advisordomain.FixByLook, k.EffectDueAt, k.Fixes
	}
	err := taken(l.writes.Look(ctx, call, k.Key, look))
	if errors.Is(err, advisordomain.ErrNotFound) {
		return nil
	}
	return err
}

// KeepAct writes a request a look sends by itself on the finding f. One the log holds no more
// is an error here, where a look's answer lets it go: nothing is done for what nobody can read of.
func (l advisorLog) KeepAct(ctx context.Context, f advisor.Lookable, a advisor.Act) error {
	return taken(l.writes.Act(ctx, l.call("advisor_act"), f.Key, advisordomain.Act{Episode: f.ID, Run: a.Run,
		N: a.N, Did: a.Did, Method: a.Method, Path: a.Path, Status: a.Status, Code: a.Code}))
}

// StoredOf is rows as Reconcile reads them, each body decoded.
func StoredOf(rows []advisordomain.FindingRow) ([]advisor.Stored, error) {
	out := make([]advisor.Stored, 0, len(rows))
	for _, r := range rows {
		var o advisor.Observation
		if err := json.Unmarshal(r.Body, &o); err != nil {
			return nil, fmt.Errorf("duty: decode finding %s: %w", r.ID, err)
		}
		var ineffective []string
		if r.IneffectiveFix != "" {
			ineffective = []string{r.IneffectiveFix}
		}
		stored := advisor.Stored{ID: r.ID, Version: r.KeyVersion, State: advisor.State(r.State),
			Revision: r.Revision, EffectDueAt: r.EffectDueAt, AppliedFix: r.AppliedFix, Ineffective: ineffective,
			Reason: advisor.CloseReason(r.CloseReason), ClosedAt: r.ClosedAt, OpenedAt: r.OpenedAt,
			SnoozedUntil: r.SnoozedUntil, VerdictDigest: r.VerdictDigest, ExplainedDigest: r.ExplainedDigest,
			Observation: o, Body: r.Body}
		if r.Look != nil {
			stored.Look = &advisor.PastLook{Severity: advisor.Severity(r.Look.Severity),
				Outcome: advisor.LookOutcome(r.Look.Outcome), Cause: r.Look.Cause, Advice: r.Look.Advice,
				Fixes: r.Look.Fixes, At: r.LookedAt}
		}
		out = append(out, stored)
	}
	return out, nil
}

// Checkpoint publishes where a deep run stands.
func (l advisorLog) Checkpoint(ctx context.Context, run string, at time.Time, body json.RawMessage) error {
	_, err := l.writes.Progress(ctx, l.call("advisor_checkpoint"), advisordomain.RunProgress{Run: run, At: at.UTC(),
		Checkpoint: body})
	return err
}

// Resume is the newest checkpoint run wrote, nil where it wrote none.
func (l advisorLog) Resume(ctx context.Context, run string) (json.RawMessage, error) {
	body, found, err := l.reads.Checkpoint(ctx, run, fresh)
	if err != nil || !found {
		return nil, err
	}
	return body, nil
}

// Progress publishes one line of a deep run's progress.
func (l advisorLog) Progress(ctx context.Context, run string, started fleettime.Started, line Line) error {
	_, err := l.writes.Progress(ctx, l.call("advisor_progress"), advisordomain.RunProgress{Run: run,
		At: line.At.UTC(), Text: line.Text, Step: line.Step, Failed: line.Failed, Detail: line.Detail, Why: line.Why,
		Started: started})
	return err
}
