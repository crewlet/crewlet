package queries

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE ADVISOR'S WEEKLY REPORTS, as the duty wrote them on the Monday after
// each week (internal/advisor's Report): kept as written, so each says what
// was true of its week however the list has moved since.

// AdvisorPeriod is the span a report covers, from its Monday to the next.
type AdvisorPeriod struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// AdvisorReportSummary is one week's report as a list of them shows it.
type AdvisorReportSummary struct {
	Week      string        `json:"week"`
	Period    AdvisorPeriod `json:"period"`
	WrittenAt time.Time     `json:"written_at"`
	Opened    int           `json:"opened"`
	Resolved  int           `json:"resolved"`
	// EndedAlone is how many of the resolved the Advisor ended by itself, and Applied how
	// many a person applied a change to.
	EndedAlone int `json:"ended_alone"`
	Applied    int `json:"applied"`
	Dismissed  int `json:"dismissed"`
	// Headline is the week's headline numbers ([advisor.Headline]), each
	// beside the week before's where the report has it.
	Headline []advisor.Metric `json:"headline"`
}

// AdvisorReportList is a page of reports, the newest week first.
type AdvisorReportList struct {
	Reports    []AdvisorReportSummary `json:"reports"`
	NextCursor *string                `json:"next_cursor"`
}

// AdvisorReport is one week's report.
type AdvisorReport struct {
	AdvisorReportSummary
	Metrics []advisor.Metric        `json:"metrics"`
	Unread  []string                `json:"unread"`
	Top     []advisor.ReportFinding `json:"top"`
	Summary *string                 `json:"summary"`
	// Days is the week day by day, Monday first; none for a report kept
	// before its days were.
	Days []advisor.Day `json:"days"`
}

// The bounds of a page of reports.
const (
	maxReportsPage     = 52
	defaultReportsPage = 12
)

// advisorReports answers `advisor_reports`: a page of `limit=` weeks at
// `cursor=`, the newest first.
func (s Sources) advisorReports(ctx context.Context, p Params) (any, error) {
	limit := defaultReportsPage
	if raw := p.String("limit"); raw != "" {
		var err error
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > maxReportsPage {
			return nil, badParams("limit", raw, []string{"1 to " + strconv.Itoa(maxReportsPage)})
		}
	}
	rows, next, err := s.Advisor.Reports(ctx, p.String("cursor"), limit, advisorFresh)
	switch {
	case errors.Is(err, advisordomain.ErrInvalid):
		return nil, fmt.Errorf("%w: %s", ErrBadParams, advisordomain.Sentence(err))
	case err != nil:
		return nil, advisorUnreadable(err)
	}
	out := AdvisorReportList{Reports: []AdvisorReportSummary{}}
	for _, row := range rows {
		r, err := reportOf(row)
		if err != nil {
			return nil, err
		}
		out.Reports = append(out.Reports, r.AdvisorReportSummary)
	}
	if next != "" {
		out.NextCursor = &next
	}
	return out, nil
}

// advisorReport answers `advisor_report`: the report of `week=`, an ISO week
// such as 2026-W47.
func (s Sources) advisorReport(ctx context.Context, p Params) (any, error) {
	week := strings.TrimSpace(p.String("week"))
	if !advisordomain.IsWeek(week) {
		return nil, badParams("week", week, []string{"an ISO week such as 2026-W47"})
	}
	row, written, err := s.Advisor.Report(ctx, week, advisorFresh)
	switch {
	case err != nil:
		return nil, advisorUnreadable(err)
	case !written:
		return nil, &NotFound{Reason: "advisor_report", Detail: "The Advisor wrote no report for " + week + "."}
	}
	return reportOf(row)
}

// reportOf is a report row as a person reads it.
func reportOf(row advisordomain.ReportRow) (AdvisorReport, error) {
	r, err := duty.ReportOf(row)
	if err != nil {
		return AdvisorReport{}, err
	}
	return AdvisorReport{
		AdvisorReportSummary: AdvisorReportSummary{Week: row.Week, Period: AdvisorPeriod{From: row.From, To: row.To},
			WrittenAt: row.WrittenAt, Opened: r.Opened, Resolved: r.Resolved, EndedAlone: r.EndedAlone,
			Applied: r.Applied, Dismissed: r.Dismissed, Headline: advisor.Headline(r.Metrics)},
		Metrics: nonNil(r.Metrics), Unread: nonNil(r.Unread), Top: nonNil(r.Top), Summary: r.Summary,
		Days: nonNil(r.Days),
	}, nil
}

// Week reads the week [from, to) a report is written for, from the records the
// detectors read over it: the flow record, the turn ledger, the runs and the
// budget refusals. A source that fails is named, never counted as nothing. A
// week the company's documents do not reach back over the start of is
// [advisor.ErrWeekUnmeasured]: the company began within it or after it.
func (o advisorObserver) Week(ctx context.Context, from, to time.Time) ([]advisor.Metric, []string, error) {
	if o.s.Config != nil {
		switch _, err := o.s.Config.CompaniesActiveSince(ctx, from); {
		case errors.Is(err, configapi.ErrHistoryShort):
			return nil, nil, advisor.ErrWeekUnmeasured
		case err != nil:
			return nil, nil, fmt.Errorf("queries: the documents active since %s: %w", from, err)
		}
	}
	until := to.Add(-time.Nanosecond)
	ev := advisor.Evidence{Until: until}
	flow, err := o.s.weekFlow(ctx, from, to)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_report_flow_unreadable", "error", err.Error())
		ev.FlowUnread = true
	}
	if ev.Ledger, err = o.s.advisorLedger(ctx, until); err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_report_ledger_unreadable", "error", err.Error())
		ev.LedgerUnread = true
	}
	if ev.Runs, err = o.s.endedRuns(ctx, until); err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_report_runs_unreadable", "error", err.Error())
		ev.RunsUnread = true
	}
	if ev.Stops, err = o.s.budgetStops(ctx, until); err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "advisor_report_budget_stops_unreadable", "error", err.Error())
		ev.StopsUnread = true
	}
	metrics, unread := advisor.WeekMetrics(ev, flow)
	return metrics, unread, nil
}

// Days reads the week [from, to) day by day from the turn ledger, one company
// day a read, Monday first, each counted as the week's totals are
// ([advisor.DayOf]); a day that cannot be read fails them all, since a
// picture of the week with a day missing reads as a quiet day.
func (o advisorObserver) Days(ctx context.Context, from, to time.Time) ([]advisor.Day, error) {
	if o.s.Usage == nil {
		return nil, errors.New("queries: no usage half to read the turn ledger from")
	}
	days := []advisor.Day{}
	for _, label := range advisor.WeekDays(from, to, o.s.zone()) {
		rows, err := o.s.Usage.TurnLedger(ctx, usage.SpendQuery{From: label, To: label})
		if err != nil {
			return nil, fmt.Errorf("queries: the turn ledger of %s: %w", label, err)
		}
		days = append(days, advisor.DayOf(label, rows))
	}
	return days, nil
}

// weekFlow is the flow record's numbers of [from, to), nil for a company whose
// tracker keeps no flow record.
func (s Sources) weekFlow(ctx context.Context, from, to time.Time) (*advisor.WeekFlow, error) {
	switch kept, err := keptHere(s.Work); {
	case err != nil:
		return nil, err
	case !kept:
		return nil, nil
	}
	q := worklet.FlowHoursQuery{Since: from, Until: to, Level: statelog.ReadStale}
	hours, err := s.Work.FlowHours(ctx, q)
	if err != nil {
		return nil, err
	}
	pickups, err := s.Work.FlowPickups(ctx, q)
	if err != nil {
		return nil, err
	}
	return &advisor.WeekFlow{Hours: hours, Pickups: pickups}, nil
}
