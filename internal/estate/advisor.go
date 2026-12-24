package estate

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE ADVISOR LOG AS OPERATIONS: what the Advisor found and what became of it,
// read and written from whichever node asks, at the level its caller passes,
// on this node's floor on the log. Writes route on the terms of every surface
// write (package doc, "Who originates a write: a surface, or the engine"): the
// duty and a person's decision each carry the operation id their caller
// derived, so one no data node answered is asked of the next under it.

// AdvisorReader is the advisor log's read side: the domain reader's methods a
// node off the estate needs.
type AdvisorReader interface {
	Findings(ctx context.Context, f advisordomain.Filter,
		fresh statelog.Freshness) ([]advisordomain.FindingRow, string, error)
	NonClosed(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.FindingRow, error)
	Finding(ctx context.Context, id string,
		fresh statelog.Freshness) (advisordomain.FindingRow, []advisordomain.HistoryRow, error)
	Episodes(ctx context.Context, key string, fresh statelog.Freshness) ([]advisordomain.FindingRow, error)
	EpisodesPage(ctx context.Context, key, cursor string,
		fresh statelog.Freshness) ([]advisordomain.FindingRow, string, error)
	Key(ctx context.Context, key string, fresh statelog.Freshness) (advisordomain.KeyRow, bool, error)
	Counts(ctx context.Context, fresh statelog.Freshness) (map[advisordomain.Severity]int, error)
	LatestRun(ctx context.Context, fresh statelog.Freshness) (advisordomain.RunRow, bool, error)
	LiveProgress(ctx context.Context, fresh statelog.Freshness) (string, []advisordomain.ProgressLine, bool, error)
	RunProgress(ctx context.Context, run string, fresh statelog.Freshness) ([]advisordomain.ProgressLine, error)
	Checkpoint(ctx context.Context, run string, fresh statelog.Freshness) (json.RawMessage, bool, error)
	Run(ctx context.Context, id string, fresh statelog.Freshness) (advisordomain.RunRow, bool, error)
	PendingRequests(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error)
	Looks(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error)
	Unowned(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.UnownedRun, error)
	LastRunOfClasses(ctx context.Context, fresh statelog.Freshness) (map[string]time.Time, error)
	ClassRunsPage(ctx context.Context, after string, fresh statelog.Freshness) (map[string]time.Time, string, error)
	Reports(ctx context.Context, cursor string, limit int,
		fresh statelog.Freshness) ([]advisordomain.ReportRow, string, error)
	Report(ctx context.Context, week string, fresh statelog.Freshness) (advisordomain.ReportRow, bool, error)
	Tally(ctx context.Context, from, to time.Time, fresh statelog.Freshness) (advisordomain.Tally, error)
	AlarmEpisodes(ctx context.Context, since time.Time,
		fresh statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, error)
	AlarmEpisodesPage(ctx context.Context, since time.Time, cursor string,
		fresh statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, string, error)
	MachineHistories(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.MachineKept, int, error)
	MachineHistory(ctx context.Context, q advisordomain.MachineQuery,
		fresh statelog.Freshness) (advisordomain.MachineHistory, bool, error)
}

// AdvisorWriter is the advisor log's write side: the duty's records and a
// person's decisions.
type AdvisorWriter interface {
	Open(ctx context.Context, c advisordomain.Call, o advisordomain.Opening, ifMatch uint64) (statelog.Result, error)
	Revise(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Revision,
		ifMatch uint64) (statelog.Result, error)
	Refresh(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Refresh,
		ifMatch uint64) (statelog.Result, error)
	Move(ctx context.Context, c advisordomain.Call, key string, m advisordomain.Move,
		ifMatch uint64) (statelog.Result, error)
	Explain(ctx context.Context, c advisordomain.Call, key string,
		e advisordomain.Explanation) (statelog.Result, error)
	Look(ctx context.Context, c advisordomain.Call, key string, l advisordomain.Look) (statelog.Result, error)
	Act(ctx context.Context, c advisordomain.Call, key string, a advisordomain.Act) (statelog.Result, error)
	Release(ctx context.Context, c advisordomain.Call, key string, ifMatch uint64) (statelog.Result, error)
	RequestRun(ctx context.Context, c advisordomain.Call, r advisordomain.RunRequest) (statelog.Result, error)
	BeginRun(ctx context.Context, c advisordomain.Call, r advisordomain.RunBegun) (statelog.Result, error)
	RecordRun(ctx context.Context, c advisordomain.Call, r advisordomain.RunRecord) (statelog.Result, error)
	Progress(ctx context.Context, c advisordomain.Call, p advisordomain.RunProgress) (statelog.Result, error)
	WriteReport(ctx context.Context, c advisordomain.Call, r advisordomain.Report) (statelog.Result, error)
	RaiseAlarm(ctx context.Context, c advisordomain.Call, a advisordomain.AlarmRaise) (statelog.Result, error)
	ClearAlarm(ctx context.Context, c advisordomain.Call, node, kind, instance string,
		a advisordomain.AlarmClear) (statelog.Result, error)
	RecordMachines(ctx context.Context, c advisordomain.Call, m advisordomain.Machines) (statelog.Result, error)
	Expire(ctx context.Context, c advisordomain.Call, day time.Time, e advisordomain.Expiry) (statelog.Result, error)
}

// The domain's own sides are what a data node serves the log with.
var (
	_ AdvisorReader = (*advisordomain.Reader)(nil)
	_ AdvisorWriter = (*advisordomain.Writer)(nil)
)

// AdvisorHalf is the advisor log a data node serves; a nil writer beside a
// reader is a node that publishes nothing, whose writes move on to one that
// does.
type AdvisorHalf struct {
	Reader AdvisorReader
	Writer AdvisorWriter
}

// advisorReader is the half's reader, or [errNoHalf].
func (b Backend) advisorReader() (AdvisorReader, error) {
	if b.Advisor.Reader == nil {
		return nil, errNoHalf
	}
	return b.Advisor.Reader, nil
}

// advisorWriter is the half's writer, or [errNoHalf].
func (b Backend) advisorWriter() (AdvisorWriter, error) {
	if b.Advisor.Writer == nil {
		return nil, errNoHalf
	}
	return b.Advisor.Writer, nil
}

// advisorRead defines one read of the advisor log.
func advisorRead[A, R any](name string, read func(ctx context.Context, r AdvisorReader, a A) (R, error)) op[A, R] {
	return define(name, opRead, advisorDomain, false,
		func(ctx context.Context, b Backend, _ *Actor, a A) (R, error) {
			r, err := b.advisorReader()
			if err != nil {
				var zero R
				return zero, err
			}
			return read(ctx, r, a)
		})
}

// advisorWrite defines one write of the advisor log.
func advisorWrite[A any](name string,
	write func(ctx context.Context, w AdvisorWriter, a A) (statelog.Result, error)) op[A, statelog.Result] {

	return define(name, opIdempotentWrite, advisorDomain, false,
		func(ctx context.Context, b Backend, _ *Actor, a A) (statelog.Result, error) {
			w, err := b.advisorWriter()
			if err != nil {
				return statelog.Result{}, err
			}
			return write(ctx, w, a)
		})
}

// ---- the reads ------------------------------------------------------------ //

type advisorFindingsArgs struct {
	Filter advisordomain.Filter
	Fresh  statelog.Freshness
}

// advisorPage is a page of findings and where the next one starts.
type advisorPage struct {
	Rows []advisordomain.FindingRow
	Next string
}

var opAdvisorFindings = advisorRead("advisor.findings",
	func(ctx context.Context, r AdvisorReader, a advisorFindingsArgs) (advisorPage, error) {
		rows, next, err := r.Findings(ctx, a.Filter, a.Fresh)
		return advisorPage{Rows: rows, Next: next}, err
	}).rowsTo(statelog.AnswerBytes)

type advisorFreshArgs struct {
	Fresh statelog.Freshness
}

// EVERY OPEN AND APPLIED EPISODE, in one transaction, for the duty.
var opAdvisorNonClosed = advisorRead("advisor.non_closed",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) ([]advisordomain.FindingRow, error) {
		return r.NonClosed(ctx, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type advisorIDArgs struct {
	ID    string
	Fresh statelog.Freshness
}

// advisorFinding is one episode with its history.
type advisorFinding struct {
	Row     advisordomain.FindingRow
	History []advisordomain.HistoryRow
}

var opAdvisorFinding = advisorRead("advisor.finding",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) (advisorFinding, error) {
		row, history, err := r.Finding(ctx, a.ID, a.Fresh)
		return advisorFinding{Row: row, History: history}, err
	}).oneAnswer()

type advisorEpisodesArgs struct {
	ID     string
	Cursor string
	Fresh  statelog.Freshness
}

var opAdvisorEpisodes = advisorRead("advisor.episodes",
	func(ctx context.Context, r AdvisorReader, a advisorEpisodesArgs) (advisorPage, error) {
		rows, next, err := r.EpisodesPage(ctx, a.ID, a.Cursor, a.Fresh)
		return advisorPage{Rows: rows, Next: next}, err
	}).rowsTo(statelog.AnswerBytes)

// advisorKey is one key and whether the log holds it.
type advisorKey struct {
	Key   advisordomain.KeyRow
	Found bool
}

var opAdvisorKey = advisorRead("advisor.key",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) (advisorKey, error) {
		row, found, err := r.Key(ctx, a.ID, a.Fresh)
		return advisorKey{Key: row, Found: found}, err
	}).oneAnswer()

var opAdvisorCounts = advisorRead("advisor.counts",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) (map[advisordomain.Severity]int, error) {
		return r.Counts(ctx, a.Fresh)
	}).cappedAt(len(advisordomain.Severities), advisordomain.MaxWordBytes+countBytes)

// advisorRun is one run and whether the log holds it.
type advisorRun struct {
	Run   advisordomain.RunRow
	Found bool
}

var opAdvisorLatestRun = advisorRead("advisor.latest_run",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) (advisorRun, error) {
		run, found, err := r.LatestRun(ctx, a.Fresh)
		return advisorRun{Run: run, Found: found}, err
	}).oneAnswer()

type advisorLive struct {
	Run   string
	Lines []advisordomain.ProgressLine
	Found bool
}

var opAdvisorLiveProgress = advisorRead("advisor.live_progress",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) (advisorLive, error) {
		run, lines, found, err := r.LiveProgress(ctx, a.Fresh)
		return advisorLive{Run: run, Lines: lines, Found: found}, err
	}).oneAnswer()

type advisorCheckpoint struct {
	Body  json.RawMessage
	Found bool
}

var opAdvisorCheckpoint = advisorRead("advisor.checkpoint",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) (advisorCheckpoint, error) {
		body, found, err := r.Checkpoint(ctx, a.ID, a.Fresh)
		return advisorCheckpoint{Body: body, Found: found}, err
	}).oneAnswer()

var opAdvisorRunProgress = advisorRead("advisor.run_progress",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) ([]advisordomain.ProgressLine, error) {
		return r.RunProgress(ctx, a.ID, a.Fresh)
	}).cappedAt(advisordomain.MaxProgressLines, progressLineBytes)

// progressLineBytes bounds one progress line as it crosses: its text, detail
// and why each at their bound, escaped, its step a word, and its instant.
const progressLineBytes = 3*2*advisordomain.MaxProgressBytes + advisordomain.MaxWordBytes + timeBytes

var opAdvisorRun = advisorRead("advisor.run",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) (advisorRun, error) {
		run, found, err := r.Run(ctx, a.ID, a.Fresh)
		return advisorRun{Run: run, Found: found}, err
	}).oneAnswer()

var opAdvisorPending = advisorRead("advisor.pending_requests",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) ([]advisordomain.RunRow, error) {
		return r.PendingRequests(ctx, a.Fresh)
	}).cappedAt(advisordomain.MaxPending, advisordomain.MaxRunRowBytes)

var opAdvisorLooks = advisorRead("advisor.looks",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) ([]advisordomain.RunRow, error) {
		return r.Looks(ctx, a.Fresh)
	}).cappedAt(advisordomain.MaxLooks, advisordomain.MaxRunRowBytes)

var opAdvisorUnowned = advisorRead("advisor.unowned_runs",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) ([]advisordomain.UnownedRun, error) {
		return r.Unowned(ctx, a.Fresh)
	}).cappedAt(advisordomain.MaxPending, advisordomain.MaxWordBytes+2*timeBytes)

type advisorClassRunsArgs struct {
	After string
	Fresh statelog.Freshness
}

// advisorClassRuns is a page of each class's last run and the class the next
// page starts after.
type advisorClassRuns struct {
	Runs map[string]time.Time
	Next string
}

var opAdvisorClassRuns = advisorRead("advisor.class_runs",
	func(ctx context.Context, r AdvisorReader, a advisorClassRunsArgs) (advisorClassRuns, error) {
		runs, next, err := r.ClassRunsPage(ctx, a.After, a.Fresh)
		return advisorClassRuns{Runs: runs, Next: next}, err
	}).rowsTo(statelog.AnswerBytes)

type advisorReportsArgs struct {
	Cursor string
	Limit  int
	Fresh  statelog.Freshness
}

// advisorReports is a page of reports and where the next one starts.
type advisorReports struct {
	Rows []advisordomain.ReportRow
	Next string
}

var opAdvisorReports = advisorRead("advisor.reports",
	func(ctx context.Context, r AdvisorReader, a advisorReportsArgs) (advisorReports, error) {
		rows, next, err := r.Reports(ctx, a.Cursor, a.Limit, a.Fresh)
		return advisorReports{Rows: rows, Next: next}, err
	}).rowsTo(statelog.AnswerBytes)

// advisorReport is one week's report and whether it was written.
type advisorReport struct {
	Report advisordomain.ReportRow
	Found  bool
}

var opAdvisorReport = advisorRead("advisor.report",
	func(ctx context.Context, r AdvisorReader, a advisorIDArgs) (advisorReport, error) {
		report, found, err := r.Report(ctx, a.ID, a.Fresh)
		return advisorReport{Report: report, Found: found}, err
	}).oneAnswer()

type advisorPeriodArgs struct {
	From, To time.Time
	Fresh    statelog.Freshness
}

var opAdvisorTally = advisorRead("advisor.tally",
	func(ctx context.Context, r AdvisorReader, a advisorPeriodArgs) (advisordomain.Tally, error) {
		return r.Tally(ctx, a.From, a.To, a.Fresh)
	}).oneAnswer()

type advisorAlarmArgs struct {
	Since  time.Time
	Cursor string
	Fresh  statelog.Freshness
}

// advisorAlarms is a page of alarm episodes and where the next one starts.
type advisorAlarms struct {
	Rows []advisordomain.AlarmEpisodeRow
	Next string
}

var opAdvisorAlarmEpisodes = advisorRead("advisor.alarm_episodes",
	func(ctx context.Context, r AdvisorReader, a advisorAlarmArgs) (advisorAlarms, error) {
		rows, next, err := r.AlarmEpisodesPage(ctx, a.Since, a.Cursor, a.Fresh)
		return advisorAlarms{Rows: rows, Next: next}, err
	}).rowsTo(statelog.AnswerBytes)

// advisorMachines is the machines whose history a read lists, and how many have one.
type advisorMachines struct {
	Rows  []advisordomain.MachineKept
	Total int
}

var opAdvisorMachineHistories = advisorRead("advisor.machine_histories",
	func(ctx context.Context, r AdvisorReader, a advisorFreshArgs) (advisorMachines, error) {
		rows, total, err := r.MachineHistories(ctx, a.Fresh)
		return advisorMachines{Rows: rows, Total: total}, err
	}).cappedAt(advisordomain.MaxMachines, advisordomain.MaxWordBytes+2*timeBytes)

type advisorMachineArgs struct {
	Query advisordomain.MachineQuery
	Fresh statelog.Freshness
}

// advisorMachine is a stretch of one machine's history and whether any of it is kept.
type advisorMachine struct {
	History advisordomain.MachineHistory
	Found   bool
}

// A HISTORY OF MORE BYTES THAN ITS BOUND COMES IN LONGER STEPS, never cut.
var opAdvisorMachineHistory = advisorRead("advisor.machine_history",
	func(ctx context.Context, r AdvisorReader, a advisorMachineArgs) (advisorMachine, error) {
		history, found, err := r.MachineHistory(ctx, a.Query, a.Fresh)
		return advisorMachine{History: history, Found: found}, err
	}).rowsTo(statelog.AnswerBytes)

// ---- the writes, each under the operation it carries -------------------- //

type advisorOpenArgs struct {
	Call    advisordomain.Call
	Opening advisordomain.Opening
	IfMatch uint64
}

// EACH WRITE IS JUDGED AGAIN BY THE DATA NODE'S WRITER: the asking node's
// judgement is the caller's, and the writer's is the one the log keeps.
var opAdvisorOpen = advisorWrite("advisor.open",
	func(ctx context.Context, w AdvisorWriter, a advisorOpenArgs) (statelog.Result, error) {
		return w.Open(ctx, a.Call, a.Opening, a.IfMatch)
	})

type advisorReviseArgs struct {
	Call     advisordomain.Call
	Key      string
	Revision advisordomain.Revision
	IfMatch  uint64
}

var opAdvisorRevise = advisorWrite("advisor.revise",
	func(ctx context.Context, w AdvisorWriter, a advisorReviseArgs) (statelog.Result, error) {
		return w.Revise(ctx, a.Call, a.Key, a.Revision, a.IfMatch)
	})

type advisorRefreshArgs struct {
	Call    advisordomain.Call
	Key     string
	Refresh advisordomain.Refresh
	IfMatch uint64
}

var opAdvisorRefresh = advisorWrite("advisor.refresh",
	func(ctx context.Context, w AdvisorWriter, a advisorRefreshArgs) (statelog.Result, error) {
		return w.Refresh(ctx, a.Call, a.Key, a.Refresh, a.IfMatch)
	})

type advisorMoveArgs struct {
	Call    advisordomain.Call
	Key     string
	Move    advisordomain.Move
	IfMatch uint64
}

var opAdvisorMove = advisorWrite("advisor.move",
	func(ctx context.Context, w AdvisorWriter, a advisorMoveArgs) (statelog.Result, error) {
		return w.Move(ctx, a.Call, a.Key, a.Move, a.IfMatch)
	})

type advisorExplainArgs struct {
	Call        advisordomain.Call
	Key         string
	Explanation advisordomain.Explanation
}

var opAdvisorExplain = advisorWrite("advisor.explain",
	func(ctx context.Context, w AdvisorWriter, a advisorExplainArgs) (statelog.Result, error) {
		return w.Explain(ctx, a.Call, a.Key, a.Explanation)
	})

type advisorLookArgs struct {
	Call advisordomain.Call
	Key  string
	Look advisordomain.Look
}

var opAdvisorLook = advisorWrite("advisor.look",
	func(ctx context.Context, w AdvisorWriter, a advisorLookArgs) (statelog.Result, error) {
		return w.Look(ctx, a.Call, a.Key, a.Look)
	})

type advisorActArgs struct {
	Call advisordomain.Call
	Key  string
	Act  advisordomain.Act
}

var opAdvisorAct = advisorWrite("advisor.act",
	func(ctx context.Context, w AdvisorWriter, a advisorActArgs) (statelog.Result, error) {
		return w.Act(ctx, a.Call, a.Key, a.Act)
	})

type advisorReleaseArgs struct {
	Call    advisordomain.Call
	Key     string
	IfMatch uint64
}

var opAdvisorRelease = advisorWrite("advisor.release",
	func(ctx context.Context, w AdvisorWriter, a advisorReleaseArgs) (statelog.Result, error) {
		return w.Release(ctx, a.Call, a.Key, a.IfMatch)
	})

type advisorRequestArgs struct {
	Call    advisordomain.Call
	Request advisordomain.RunRequest
}

var opAdvisorRequestRun = advisorWrite("advisor.request_run",
	func(ctx context.Context, w AdvisorWriter, a advisorRequestArgs) (statelog.Result, error) {
		return w.RequestRun(ctx, a.Call, a.Request)
	})

type advisorBeginArgs struct {
	Call  advisordomain.Call
	Begun advisordomain.RunBegun
}

var opAdvisorBeginRun = advisorWrite("advisor.begin_run",
	func(ctx context.Context, w AdvisorWriter, a advisorBeginArgs) (statelog.Result, error) {
		return w.BeginRun(ctx, a.Call, a.Begun)
	})

type advisorRecordArgs struct {
	Call   advisordomain.Call
	Record advisordomain.RunRecord
}

var opAdvisorRecordRun = advisorWrite("advisor.record_run",
	func(ctx context.Context, w AdvisorWriter, a advisorRecordArgs) (statelog.Result, error) {
		return w.RecordRun(ctx, a.Call, a.Record)
	})

type advisorProgressArgs struct {
	Call     advisordomain.Call
	Progress advisordomain.RunProgress
}

var opAdvisorProgress = advisorWrite("advisor.progress",
	func(ctx context.Context, w AdvisorWriter, a advisorProgressArgs) (statelog.Result, error) {
		return w.Progress(ctx, a.Call, a.Progress)
	})

type advisorReportArgs struct {
	Call   advisordomain.Call
	Report advisordomain.Report
}

var opAdvisorWriteReport = advisorWrite("advisor.write_report",
	func(ctx context.Context, w AdvisorWriter, a advisorReportArgs) (statelog.Result, error) {
		return w.WriteReport(ctx, a.Call, a.Report)
	})

type advisorRaiseArgs struct {
	Call  advisordomain.Call
	Raise advisordomain.AlarmRaise
}

var opAdvisorRaiseAlarm = advisorWrite("advisor.raise_alarm",
	func(ctx context.Context, w AdvisorWriter, a advisorRaiseArgs) (statelog.Result, error) {
		return w.RaiseAlarm(ctx, a.Call, a.Raise)
	})

type advisorClearArgs struct {
	Call                 advisordomain.Call
	Node, Kind, Instance string
	Clear                advisordomain.AlarmClear
}

var opAdvisorClearAlarm = advisorWrite("advisor.clear_alarm",
	func(ctx context.Context, w AdvisorWriter, a advisorClearArgs) (statelog.Result, error) {
		return w.ClearAlarm(ctx, a.Call, a.Node, a.Kind, a.Instance, a.Clear)
	})

type advisorMachinesArgs struct {
	Call     advisordomain.Call
	Machines advisordomain.Machines
}

var opAdvisorRecordMachines = advisorWrite("advisor.record_machines",
	func(ctx context.Context, w AdvisorWriter, a advisorMachinesArgs) (statelog.Result, error) {
		return w.RecordMachines(ctx, a.Call, a.Machines)
	})

type advisorExpireArgs struct {
	Call   advisordomain.Call
	Day    time.Time
	Expiry advisordomain.Expiry
}

var opAdvisorExpire = advisorWrite("advisor.expire",
	func(ctx context.Context, w AdvisorWriter, a advisorExpireArgs) (statelog.Result, error) {
		return w.Expire(ctx, a.Call, a.Day, a.Expiry)
	})

// ---- the asking half ---------------------------------------------------- //

// AdvisorReads is the advisor log's reads, answered by a data node whose copy
// serves (this one where it does), so a consumer cannot tell local from routed.
type AdvisorReads struct{ r *Router }

// AdvisorReads answers the advisor log's reads.
func (r *Router) AdvisorReads() AdvisorReads { return AdvisorReads{r: r} }

var _ AdvisorReader = AdvisorReads{}

// Findings answers one page of episodes and where the next starts.
func (x AdvisorReads) Findings(ctx context.Context, f advisordomain.Filter,
	fresh statelog.Freshness) ([]advisordomain.FindingRow, string, error) {
	out, err := call(ctx, x.r, opAdvisorFindings, nil, advisorFindingsArgs{Filter: f, Fresh: fresh})
	return out.Rows, out.Next, err
}

// NonClosed answers every open and applied episode.
func (x AdvisorReads) NonClosed(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.FindingRow, error) {
	return call(ctx, x.r, opAdvisorNonClosed, nil, advisorFreshArgs{Fresh: fresh})
}

// Finding answers one episode with its history.
func (x AdvisorReads) Finding(ctx context.Context, id string,
	fresh statelog.Freshness) (advisordomain.FindingRow, []advisordomain.HistoryRow, error) {
	out, err := call(ctx, x.r, opAdvisorFinding, nil, advisorIDArgs{ID: id, Fresh: fresh})
	return out.Row, out.History, err
}

// Episodes answers every kept episode of a key.
func (x AdvisorReads) Episodes(ctx context.Context, key string,
	fresh statelog.Freshness) ([]advisordomain.FindingRow, error) {
	var out []advisordomain.FindingRow
	for cursor := ""; len(out) < advisordomain.MaxEpisodes; {
		rows, next, err := x.EpisodesPage(ctx, key, cursor, fresh)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if cursor = next; cursor == "" {
			break
		}
	}
	return out[:min(len(out), advisordomain.MaxEpisodes)], nil
}

// EpisodesPage answers one page of a key's kept episodes and where the next
// starts: each page is one answer of its own.
func (x AdvisorReads) EpisodesPage(ctx context.Context, key, cursor string,
	fresh statelog.Freshness) ([]advisordomain.FindingRow, string, error) {
	out, err := call(ctx, x.r, opAdvisorEpisodes, nil, advisorEpisodesArgs{ID: key, Cursor: cursor, Fresh: fresh})
	return out.Rows, out.Next, err
}

// Key answers one key, and whether the log holds it.
func (x AdvisorReads) Key(ctx context.Context, key string,
	fresh statelog.Freshness) (advisordomain.KeyRow, bool, error) {
	out, err := call(ctx, x.r, opAdvisorKey, nil, advisorIDArgs{ID: key, Fresh: fresh})
	return out.Key, out.Found, err
}

// Counts answers the open episodes by severity.
func (x AdvisorReads) Counts(ctx context.Context, fresh statelog.Freshness) (map[advisordomain.Severity]int, error) {
	return call(ctx, x.r, opAdvisorCounts, nil, advisorFreshArgs{Fresh: fresh})
}

// LatestRun answers the run that ended last, and whether one has.
func (x AdvisorReads) LatestRun(ctx context.Context, fresh statelog.Freshness) (advisordomain.RunRow, bool, error) {
	out, err := call(ctx, x.r, opAdvisorLatestRun, nil, advisorFreshArgs{Fresh: fresh})
	return out.Run, out.Found, err
}

// LiveProgress answers the deep run in flight and its progress lines, and
// whether one is.
func (x AdvisorReads) LiveProgress(ctx context.Context,
	fresh statelog.Freshness) (string, []advisordomain.ProgressLine, bool, error) {
	out, err := call(ctx, x.r, opAdvisorLiveProgress, nil, advisorFreshArgs{Fresh: fresh})
	return out.Run, out.Lines, out.Found, err
}

// Checkpoint answers the newest checkpoint a deep run wrote, and whether it
// wrote one.
func (x AdvisorReads) Checkpoint(ctx context.Context, run string,
	fresh statelog.Freshness) (json.RawMessage, bool, error) {
	out, err := call(ctx, x.r, opAdvisorCheckpoint, nil, advisorIDArgs{ID: run, Fresh: fresh})
	return out.Body, out.Found, err
}

// RunProgress answers every progress line one run wrote, oldest first.
func (x AdvisorReads) RunProgress(ctx context.Context, run string,
	fresh statelog.Freshness) ([]advisordomain.ProgressLine, error) {
	return call(ctx, x.r, opAdvisorRunProgress, nil, advisorIDArgs{ID: run, Fresh: fresh})
}

// Run answers one run, and whether the log holds it.
func (x AdvisorReads) Run(ctx context.Context, id string,
	fresh statelog.Freshness) (advisordomain.RunRow, bool, error) {
	out, err := call(ctx, x.r, opAdvisorRun, nil, advisorIDArgs{ID: id, Fresh: fresh})
	return out.Run, out.Found, err
}

// PendingRequests answers the runs requested and not yet recorded.
func (x AdvisorReads) PendingRequests(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error) {
	return call(ctx, x.r, opAdvisorPending, nil, advisorFreshArgs{Fresh: fresh})
}

// Looks answers the newest looks into findings, begun last first.
func (x AdvisorReads) Looks(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.RunRow, error) {
	return call(ctx, x.r, opAdvisorLooks, nil, advisorFreshArgs{Fresh: fresh})
}

// Unowned answers the runs that wrote progress and have no row: their holder
// stopped mid-run.
func (x AdvisorReads) Unowned(ctx context.Context, fresh statelog.Freshness) ([]advisordomain.UnownedRun, error) {
	return call(ctx, x.r, opAdvisorUnowned, nil, advisorFreshArgs{Fresh: fresh})
}

// LastRunOfClasses answers each class's last run that ran to done, a page at
// a time.
func (x AdvisorReads) LastRunOfClasses(ctx context.Context, fresh statelog.Freshness) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for after := ""; ; {
		runs, next, err := x.ClassRunsPage(ctx, after, fresh)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, runs)
		if after = next; after == "" {
			return out, nil
		}
	}
}

// ClassRunsPage answers one page of each class's last run, by class, after
// after.
func (x AdvisorReads) ClassRunsPage(ctx context.Context, after string,
	fresh statelog.Freshness) (map[string]time.Time, string, error) {
	out, err := call(ctx, x.r, opAdvisorClassRuns, nil, advisorClassRunsArgs{After: after, Fresh: fresh})
	return out.Runs, out.Next, err
}

// Reports answers one page of reports and where the next starts.
func (x AdvisorReads) Reports(ctx context.Context, cursor string, limit int,
	fresh statelog.Freshness) ([]advisordomain.ReportRow, string, error) {
	out, err := call(ctx, x.r, opAdvisorReports, nil, advisorReportsArgs{Cursor: cursor, Limit: limit, Fresh: fresh})
	return out.Rows, out.Next, err
}

// Report answers one week's report, and whether it was written.
func (x AdvisorReads) Report(ctx context.Context, week string,
	fresh statelog.Freshness) (advisordomain.ReportRow, bool, error) {
	out, err := call(ctx, x.r, opAdvisorReport, nil, advisorIDArgs{ID: week, Fresh: fresh})
	return out.Report, out.Found, err
}

// Tally answers how many episodes a period opened, resolved, applied and dismissed.
func (x AdvisorReads) Tally(ctx context.Context, from, to time.Time,
	fresh statelog.Freshness) (advisordomain.Tally, error) {
	return call(ctx, x.r, opAdvisorTally, nil, advisorPeriodArgs{From: from, To: to, Fresh: fresh})
}

// AlarmEpisodes answers the alarm episodes open at any instant since since.
func (x AdvisorReads) AlarmEpisodes(ctx context.Context, since time.Time,
	fresh statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, error) {
	var out []advisordomain.AlarmEpisodeRow
	for cursor := ""; ; {
		rows, next, err := x.AlarmEpisodesPage(ctx, since, cursor, fresh)
		if err != nil {
			return nil, err
		}
		if out = append(out, rows...); len(out) > advisordomain.MaxAlarmEpisodes {
			return nil, fmt.Errorf("advisordomain: more than %d alarm episodes since %s, past what one "+
				"read answers", advisordomain.MaxAlarmEpisodes, since.UTC())
		}
		if cursor = next; cursor == "" {
			return out, nil
		}
	}
}

// AlarmEpisodesPage answers one page of alarm episodes and where the next
// starts.
func (x AdvisorReads) AlarmEpisodesPage(ctx context.Context, since time.Time, cursor string,
	fresh statelog.Freshness) ([]advisordomain.AlarmEpisodeRow, string, error) {
	out, err := call(ctx, x.r, opAdvisorAlarmEpisodes, nil, advisorAlarmArgs{Since: since, Cursor: cursor, Fresh: fresh})
	return out.Rows, out.Next, err
}

// MachineHistories answers which nodes' machines the log keeps the history of, and how
// many there are.
func (x AdvisorReads) MachineHistories(ctx context.Context,
	fresh statelog.Freshness) ([]advisordomain.MachineKept, int, error) {
	out, err := call(ctx, x.r, opAdvisorMachineHistories, nil, advisorFreshArgs{Fresh: fresh})
	return out.Rows, out.Total, err
}

// MachineHistory answers a stretch of what one node's machine did, and whether any of
// it is kept.
func (x AdvisorReads) MachineHistory(ctx context.Context, q advisordomain.MachineQuery,
	fresh statelog.Freshness) (advisordomain.MachineHistory, bool, error) {
	out, err := call(ctx, x.r, opAdvisorMachineHistory, nil, advisorMachineArgs{Query: q, Fresh: fresh})
	return out.History, out.Found, err
}

// AdvisorWrites is the advisor log's writes, made by a data node whose copy
// serves and publishes (this one where it does), so a write is the same call
// from a node holding no data.
type AdvisorWrites struct{ r *Router }

// AdvisorWrites makes the advisor log's writes.
func (r *Router) AdvisorWrites() AdvisorWrites { return AdvisorWrites{r: r} }

var _ AdvisorWriter = AdvisorWrites{}

// Open writes a new episode of a key.
func (x AdvisorWrites) Open(ctx context.Context, c advisordomain.Call, o advisordomain.Opening,
	ifMatch uint64) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorOpen, nil, advisorOpenArgs{Call: c, Opening: o, IfMatch: ifMatch})
}

// Revise writes a moved verdict or fix.
func (x AdvisorWrites) Revise(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Revision,
	ifMatch uint64) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRevise, nil, advisorReviseArgs{Call: c, Key: key, Revision: r, IfMatch: ifMatch})
}

// Refresh writes facts that moved under the same verdict and fix.
func (x AdvisorWrites) Refresh(ctx context.Context, c advisordomain.Call, key string, r advisordomain.Refresh,
	ifMatch uint64) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRefresh, nil, advisorRefreshArgs{Call: c, Key: key, Refresh: r, IfMatch: ifMatch})
}

// Move writes one state transition of an episode.
func (x AdvisorWrites) Move(ctx context.Context, c advisordomain.Call, key string, m advisordomain.Move,
	ifMatch uint64) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorMove, nil, advisorMoveArgs{Call: c, Key: key, Move: m, IfMatch: ifMatch})
}

// Explain writes the model's words for an episode's verdict.
func (x AdvisorWrites) Explain(ctx context.Context, c advisordomain.Call, key string,
	e advisordomain.Explanation) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorExplain, nil, advisorExplainArgs{Call: c, Key: key, Explanation: e})
}

// Look writes what the model found when it looked into an episode.
func (x AdvisorWrites) Look(ctx context.Context, c advisordomain.Call, key string,
	l advisordomain.Look) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorLook, nil, advisorLookArgs{Call: c, Key: key, Look: l})
}

// Act writes one request the Advisor sends by itself for an episode, before it is sent or once
// it was answered.
func (x AdvisorWrites) Act(ctx context.Context, c advisordomain.Call, key string,
	a advisordomain.Act) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorAct, nil, advisorActArgs{Call: c, Key: key, Act: a})
}

// Release lifts a key's hold.
func (x AdvisorWrites) Release(ctx context.Context, c advisordomain.Call, key string,
	ifMatch uint64) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRelease, nil, advisorReleaseArgs{Call: c, Key: key, IfMatch: ifMatch})
}

// RequestRun writes a person's press of Run.
func (x AdvisorWrites) RequestRun(ctx context.Context, c advisordomain.Call,
	r advisordomain.RunRequest) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRequestRun, nil, advisorRequestArgs{Call: c, Request: r})
}

// BeginRun writes a run the engine begins for some findings.
func (x AdvisorWrites) BeginRun(ctx context.Context, c advisordomain.Call,
	r advisordomain.RunBegun) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorBeginRun, nil, advisorBeginArgs{Call: c, Begun: r})
}

// RecordRun writes a run's end.
func (x AdvisorWrites) RecordRun(ctx context.Context, c advisordomain.Call,
	r advisordomain.RunRecord) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRecordRun, nil, advisorRecordArgs{Call: c, Record: r})
}

// Progress writes one line of a deep run's progress.
func (x AdvisorWrites) Progress(ctx context.Context, c advisordomain.Call,
	p advisordomain.RunProgress) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorProgress, nil, advisorProgressArgs{Call: c, Progress: p})
}

// WriteReport writes one week's report.
func (x AdvisorWrites) WriteReport(ctx context.Context, c advisordomain.Call,
	r advisordomain.Report) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorWriteReport, nil, advisorReportArgs{Call: c, Report: r})
}

// RaiseAlarm opens an episode of an alarm series.
func (x AdvisorWrites) RaiseAlarm(ctx context.Context, c advisordomain.Call,
	a advisordomain.AlarmRaise) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRaiseAlarm, nil, advisorRaiseArgs{Call: c, Raise: a})
}

// ClearAlarm closes the open episode of an alarm series.
func (x AdvisorWrites) ClearAlarm(ctx context.Context, c advisordomain.Call, node, kind, instance string,
	a advisordomain.AlarmClear) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorClearAlarm, nil, advisorClearArgs{Call: c, Node: node, Kind: kind,
		Instance: instance, Clear: a})
}

// RecordMachines writes what some machines did in one minute.
func (x AdvisorWrites) RecordMachines(ctx context.Context, c advisordomain.Call,
	m advisordomain.Machines) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorRecordMachines, nil, advisorMachinesArgs{Call: c, Machines: m})
}

// Expire writes one day's expiry.
func (x AdvisorWrites) Expire(ctx context.Context, c advisordomain.Call, day time.Time,
	e advisordomain.Expiry) (statelog.Result, error) {
	return call(ctx, x.r, opAdvisorExpire, nil, advisorExpireArgs{Call: c, Day: day, Expiry: e})
}
