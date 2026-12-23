package usage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Estate is the replicated estate as a reader of this domain's rows needs it:
// a read transaction and nothing else. Satisfied by the replicated handle of a
// [store.DB].
type Estate interface {
	Read(ctx context.Context, fn func(*sql.Tx) error) error
}

// SpendRow is one spend cell of one node's day, with the seat named as that
// day's record named it.
type SpendRow struct {
	Day, Node, AgentID string
	Handle, Role       string
	Tokens
}

// SpendQuery is a range of company days, both inclusive, and optionally one
// seat.
type SpendQuery struct {
	// From and To are company day labels (`2026-09-23`).
	From, To string

	// AgentID narrows the read to one seat, by the id every node derives
	// alike; empty reads every seat.
	AgentID string
}

func (q SpendQuery) check() error {
	for _, label := range []string{q.From, q.To} {
		if _, err := period.Parse(period.Day, label, nil); err != nil {
			return fmt.Errorf("usage: a spend range is two company days: %w", err)
		}
	}
	if q.From > q.To {
		return fmt.Errorf("usage: the spend range %s..%s ends before it starts", q.From, q.To)
	}
	return nil
}

// Spend reads every data node's spend for the company days q.From..q.To,
// inclusive, in (day, node, seat, cell) order.
//
// EVERY DATA NODE'S ROWS, which is the whole point of the domain: the answer is
// the same on whichever node is asked, and it still includes a node that has
// left the fleet. The labels are the company's own (`2026-09-23`), which sort
// as strings — so the range is a seek on the leading column of every key.
func Spend(ctx context.Context, estate Estate, q SpendQuery) ([]SpendRow, error) {
	page, err := SpendPage(ctx, estate, q, nil, 0)
	return page.Rows, err
}

// TurnsRow is one node's head row for one seat on one day: its name as that
// day's record named it, and how many of its turns ended and failed.
type TurnsRow struct {
	Day, Node, AgentID string
	Handle, Role       string
	Turns, Failed      int64
}

// SeatTurns reads every data node's turn counts for the company days
// q.From..q.To, inclusive, in (day, node, seat) order — the half of a spend
// answer that says how many turns the tokens were spent over.
//
// A HEAD ROW WITH NO SPEND IS STILL READ: a seat that ended a turn without a
// model call (a turn that failed before its first round) ended a turn, and a
// per-seat table that dropped it would say the seat did nothing.
func SeatTurns(ctx context.Context, estate Estate, q SpendQuery) ([]TurnsRow, error) {
	page, err := SeatTurnsPage(ctx, estate, q, nil, 0)
	return page.Rows, err
}

// PersonRow is one spend cell of one node's day for one PERSON: the human seat
// a person's questions (or a unit they lead's passes) were spent for, named by
// its handle and its role as the record named them.
type PersonRow struct {
	Day, Node, Person, Role string
	Tokens
}

// PersonQuery is a range of company days, both inclusive, and optionally one
// person by their seat's handle.
type PersonQuery struct {
	From, To string
	Person   string
}

// PersonSpend reads every data node's spend for people over the company days
// q.From..q.To, inclusive, in (day, node, person, cell) order — the half of a
// named spend window no seat's row carries, since a person has no agent id.
func PersonSpend(ctx context.Context, estate Estate, q PersonQuery) ([]PersonRow, error) {
	page, err := PersonSpendPage(ctx, estate, q, nil, 0)
	return page.Rows, err
}

// SeatDay is one node's whole head row for one seat on one day, with the
// tokens that day's spend cells add up to — every number a seat's activity
// answer folds, from one read.
type SeatDay struct {
	Day, Node, AgentID string
	Handle, Role       string

	Turns, Failed, Reviewed, FirstPass, SentBack int64

	// Durations is the day's turn-duration histogram on this node. Merged
	// across days and nodes by adding counts, which is the only way a
	// quantile over both stays exact to the bin (see [Hist]).
	Durations Hist

	// LastEndedAt is when the newest turn this node ended for the seat that
	// day finished; zero when none did.
	LastEndedAt time.Time

	// Busy is the seat's busy time that day on this node, every turn
	// segment's span inside the day, exact (ADR-0202); BusyMeasured false
	// where a build that did not measure it published the day.
	Busy         time.Duration
	BusyMeasured bool

	// Tokens is the day's `total` over every spend cell of the seat on this
	// node — input plus output, the cache counts being a breakdown of input.
	Tokens int64

	// Code is the seat's changes opened, reviews given and findings
	// received on Gitlet that day on this node; zeros for none.
	Code CodeDay
}

// SeatDays reads every data node's head row for the company days q.From..q.To,
// inclusive, in (day, node, seat) order, each with its day's token total.
//
// TWO STATEMENTS IN ONE TRANSACTION rather than a join, per page
// ([SeatDaysPage]): the head row is the record's guard and every seat record
// writes one, so a token total without a head row cannot exist, and summing
// the spend cells per (day, node, seat) in its own GROUP BY keeps the head read
// a plain seek on `usage_turns`' key. Both read the same snapshot, so the pair
// is one state of the estate.
func SeatDays(ctx context.Context, estate Estate, q SpendQuery) ([]SeatDay, error) {
	page, err := SeatDaysPage(ctx, estate, q, nil, 0)
	return page.Rows, err
}

// scanSeatDay reads one head row of company day day, as [SeatDaysPage]'s
// statement selects it.
func scanSeatDay(rows *sql.Rows, day string) (SeatDay, error) {
	r := SeatDay{Day: day}
	var hist string
	var lastEnded int64
	var busy sql.NullInt64
	if err := rows.Scan(&r.Node, &r.AgentID, &r.Handle, &r.Role,
		&r.Turns, &r.Failed, &r.Reviewed, &r.FirstPass, &r.SentBack,
		&hist, &lastEnded, &r.Code.ChangesOpened, &r.Code.ReviewsGiven, &r.Code.FindingsReceived,
		&r.Code.ChecksFailed, &r.Code.Ejections, &busy); err != nil {
		return r, err
	}
	r.Busy, r.BusyMeasured = time.Duration(busy.Int64)*time.Millisecond, busy.Valid
	if err := r.Durations.UnmarshalJSON([]byte(hist)); err != nil {
		return r, fmt.Errorf("the histogram of %s/%s/%s: %w", r.Day, r.Node, r.AgentID, err)
	}
	if lastEnded != 0 {
		r.LastEndedAt = store.DecodeTime(lastEnded)
	}
	return r, nil
}

// ScheduleRun is one schedule fire some node dispatched, as the company feed
// and the schedules' history read it.
type ScheduleRun struct {
	Day, Node          string
	ScopeType, ScopeID string
	Name               string

	// FiredAt is when the scheduler sent or skipped the fire, on the fleet's time
	// (schedule.Run.FiredAt), so its age reads alike on every node.
	FiredAt fleettime.Started

	// ScheduledAt is the instant the fire was due, and FireLabel that tick
	// as the dispatch ledger keys it (the schedule's local wall-clock
	// minute). They differ from FiredAt on a catch-up, where the tick being
	// made up is the fact a reader is after.
	ScheduledAt time.Time
	FireLabel   string

	Target, Outcome string
	TraceID, TurnID string
}

// Key is the run's tiebreak among fires at one instant, and with FiredAt its
// keyset position: the primary key's columns other than the day, which
// `fired_at` already implies.
func (r ScheduleRun) Key() string {
	return strings.Join([]string{r.Node, r.ScopeType, r.ScopeID, r.Name, r.Target}, "\x1f")
}

// ScheduleRunsQuery is one page of every data node's schedule fires, newest
// first.
type ScheduleRunsQuery struct {
	// BeforeAt and BeforeKey resume strictly after the last row a reader
	// was handed — see [ScheduleRun.Key]. A zero BeforeAt is the newest page.
	BeforeAt  time.Time
	BeforeKey string

	// ScopeType, ScopeID and Name narrow to ONE schedule's fires: all three,
	// or none. A schedule's identity is the whole tuple the dispatch ledger
	// keys a fire on, since two units can each declare a `standup` and a
	// read keyed on the name would merge two teams' histories.
	ScopeType, ScopeID, Name string

	// Target narrows to the fires addressed to one seat.
	Target string

	// Outcome narrows to the fires under one outcome as the history reports
	// it ([fireOutcomeSQL]): `fired`, `fired_manually` for a run a person
	// asked for now, `skipped_catchup`, `skipped_paused`, `skipped_held`, or
	// `skipped_superseded` for a fire its seat did not run because a later
	// fire of the schedule ran in its place. Empty is every one.
	Outcome string

	// Limit is how many rows; one more is read to say whether there are
	// more.
	Limit int
}

// scheduleOutcomeFired and scheduleOutcomeFiredManually are the dispatch
// ledger's words for a fire it sent, by the cron and on a person's ask
// (schedule.OutcomeFired, schedule.OutcomeFiredManually), spelled here because
// this package does not depend on the scheduler's;
// TestAFireItsSeatDidNotRunReadsAsSkipped and
// TestARunAPersonAskedForReadsAsOneUntilALaterFireRanInItsPlace hold them
// together.
const (
	scheduleOutcomeFired         = "fired"
	scheduleOutcomeFiredManually = "fired_manually"
)

// fireOutcomeSQL is a fire's outcome as the schedule's history reports it, over
// a `usage_schedule_runs` row aliased `r`, with [fireOutcomeArgs] bound to it.
//
// THE LEDGER'S WORD, UNLESS THE FIRE WAS NOT RUN. The scheduler's node records
// `fired` for a fire it sent; the seat's node records a fire it set aside
// because a later fire of the schedule ran in its place, in its own
// schedule-day (`usage_schedule_superseded`), filed on the day the seat came
// back. The two are usually different nodes, so they are joined here by the
// fire's trace at read time, the one place both halves are. Only a SENT row can
// be superseded: sends wait in the seat's inbox under the schedule's one
// partition, and the seat runs the latest. A skip keeps its word: it was not sent,
// or as far as its scheduler could tell (schedule.Run.TraceID).
const fireOutcomeSQL = `CASE WHEN r.outcome IN (?, ?) AND r.trace_id != '' AND EXISTS (
		SELECT 1 FROM usage_schedule_superseded AS s WHERE s.trace_id = r.trace_id)
	THEN ? ELSE r.outcome END`

// fireOutcomeArgs are [fireOutcomeSQL]'s arguments, in its order.
func fireOutcomeArgs() []any {
	return []any{scheduleOutcomeFired, scheduleOutcomeFiredManually, types.ScheduleOutcomeSuperseded}
}

// pastAnswer refuses a sum over a range whose rows pass the bytes one read
// answers ([statelog.RowsOf]): refused rather than cut, since its readers sum
// or rank the whole range, which a cut would skew without a word.
func pastAnswer(what string) error {
	return fmt.Errorf("usage: %s over this range pass the %d bytes one read answers: narrow the range",
		what, statelog.AnswerBytes)
}

// ScheduleRuns reads one page of the schedule fires every data node recorded,
// newest first: the company's through `usage_schedule_runs_newest_idx` and one
// schedule's through `usage_schedule_runs_schedule_idx` (replicated 0076),
// each walked in the page's own order and stopped at the page.
//
// EVERY DATA NODE'S FIRES: a schedule fires on whichever node holds its duty,
// so the company's account is the union, including a node that has left. The
// horizon is the applier's (181 days). THE ONE READ OF A FIRE'S HISTORY: the
// company feed, the schedules' recent runs and one schedule's history all page
// it, so a fire reads as the same outcome on every surface ([fireOutcomeSQL]).
//
//fleettime:decode
func ScheduleRuns(ctx context.Context, estate Estate, q ScheduleRunsQuery) (
	[]ScheduleRun, bool, error) {

	query, args, invalid := scheduleRunsSQL(q)
	if invalid != nil {
		return nil, false, invalid
	}
	var out []ScheduleRun
	var cut bool
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		out, cut = nil, false
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			var r ScheduleRun
			var fired, due int64
			if err := rows.Scan(&r.Day, &r.Node, &r.ScopeType, &r.ScopeID, &r.Name,
				&fired, &due, &r.FireLabel, &r.Target, &r.Outcome, &r.TraceID,
				&r.TurnID); err != nil {
				return err
			}
			r.FiredAt, r.ScheduledAt = fleettime.StoredStarted(store.DecodeTime(fired)), store.DecodeTime(due)
			if !held.TakeEncoded(r) {
				cut = true
				break
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, fmt.Errorf("usage: read the schedule runs: %w", err)
	}
	more := cut || len(out) > q.Limit
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, more, nil
}

// scheduleRunsSQL is the statement [ScheduleRuns] pages with, and its
// arguments: one more row than the page, to say whether there are more.
func scheduleRunsSQL(q ScheduleRunsQuery) (string, []any, error) {
	if q.Limit < 1 {
		return "", nil, fmt.Errorf("usage: a schedule-run page is at least one row, not %d", q.Limit)
	}
	where := "1 = 1"
	// THE ORDER EVERY PAGE IS READ IN: newest first, then the rest of the
	// row's identity, which is what [ScheduleRun.Key] resumes after. One
	// schedule's page leaves out the three columns it fixes, which order
	// nothing there, so the planner reads it off that schedule's index
	// rather than sorting the schedule's fires; with them in, it sorted.
	order := "fired_at DESC, node DESC, scope_type DESC, scope_id DESC, name DESC, target DESC"
	var args []any
	switch named := q.ScopeType != "" || q.ScopeID != "" || q.Name != ""; {
	case named && (q.ScopeType == "" || q.ScopeID == "" || q.Name == ""):
		return "", nil, fmt.Errorf("usage: a schedule is named by its scope type, "+
			"scope id and name together, and this read names %q/%q/%q",
			q.ScopeType, q.ScopeID, q.Name)
	case named:
		where += " AND scope_type = ? AND scope_id = ? AND name = ?"
		args = append(args, q.ScopeType, q.ScopeID, q.Name)
		order = "fired_at DESC, node DESC, target DESC"
	}
	if !q.BeforeAt.IsZero() {
		at := store.EncodeTime(q.BeforeAt)
		where += ` AND fired_at <= ? AND NOT (fired_at = ? AND
			(node || char(31) || scope_type || char(31) || scope_id || char(31) ||
			 name || char(31) || target) >= ?)`
		args = append(args, at, at, q.BeforeKey)
	}
	if q.Target != "" {
		where += " AND target = ?"
		args = append(args, q.Target)
	}
	if q.Outcome != "" {
		where += " AND (" + fireOutcomeSQL + ") = ?"
		args = append(append(args, fireOutcomeArgs()...), q.Outcome)
	}
	return `
		SELECT day, node, scope_type, scope_id, name, fired_at, scheduled_at,
		       fire_label, target, ` + fireOutcomeSQL + `, trace_id, turn_id
		  FROM usage_schedule_runs AS r
		 WHERE ` + where + `
		 ORDER BY ` + order + `
		 LIMIT ?`, append(append(fireOutcomeArgs(), args...), q.Limit+1), nil
}
