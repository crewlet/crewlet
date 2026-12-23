package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// Applier is the usage domain's deterministic state machine: the ONLY writer of
// every table [Domain.Tables] declares, on every data node.
//
// An apply REPLACES: a record is its object's whole current value, so it deletes
// the object's rows and writes the record's (inserting would count a day's
// morning again). The guard is the POSITION, as for the vector domain, so a
// replay is a no-op: a seat's head row in `usage_turns`, a unit repository's day
// row in `usage_repo_read_days`, a node-day's in `usage_meter_days`, else the
// newest version among a schedule's or person's rows. Rows older than the
// record's day minus [History] go too, a pure function of the record, so no
// local sweep writes this estate; a node-day's meters never go ([MeterTotals]).
type Applier struct{}

// NewApplier builds the usage applier. It takes nothing, for the vector
// applier's reason: an applier that needed a node id would write rows that
// depend on which node ran it.
func NewApplier() Applier { return Applier{} }

// The statements the apply reads an object's guard and clears its rows with,
// held to the key they seek by the plan test beside this file — as [Applied]'s
// are, and for its reason: with no statistics the planner prefers the one-column
// day index over a primary key that does not cover the figure a statement reads,
// and walks every data node's day to read one object, so the one statement it
// took that way names the key. (The clears seek the key already — a DELETE
// reads no column the key does not hold.)
const (
	applySeatHeadSQL = `
		SELECT version FROM usage_turns WHERE day = ? AND node = ? AND agent_id = ?`
	applyClearSeatTokensSQL = `
		DELETE FROM usage_tokens WHERE day = ? AND node = ? AND agent_id = ?`
	applyClearSeatReadsSQL = `
		DELETE FROM usage_reads WHERE day = ? AND node = ? AND agent_id = ?`
	applyClearSeatToolsSQL = `
		DELETE FROM usage_tool_calls WHERE day = ? AND node = ? AND agent_id = ?`
	applyClearSeatLedgerSQL = `
		DELETE FROM usage_turn_ledger WHERE day = ? AND node = ? AND agent_id = ?`
	applyClearSeatRefusalsSQL = `
		DELETE FROM usage_tool_refusals WHERE day = ? AND node = ? AND agent_id = ?`
	// A SCHEDULE-DAY'S ROWS ARE IN TWO TABLES, and its guard is the newest
	// version among both: a node can hold a schedule's superseded fires on a
	// day its scheduler sent none, and a guard read off the fires alone
	// would let an older record of that day replace a newer one. Two
	// statements, each a seek of its table's key, rather than one over a
	// compound subquery the planner materialises; the fires' named, for
	// [appliedScheduleSQL]'s reason.
	applyScheduleNewestSQL = `
		SELECT MAX(version)
		  FROM usage_schedule_runs INDEXED BY sqlite_autoindex_usage_schedule_runs_1
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	applySupersededNewestSQL = `
		SELECT MAX(version) FROM usage_schedule_superseded
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	applyClearScheduleSQL = `
		DELETE FROM usage_schedule_runs
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	applyClearSupersededSQL = `
		DELETE FROM usage_schedule_superseded
		 WHERE day = ? AND node = ? AND scope_type = ? AND scope_id = ? AND name = ?`
	applyPersonNewestSQL = `
		SELECT MAX(version)
		  FROM usage_person_tokens INDEXED BY sqlite_autoindex_usage_person_tokens_1
		 WHERE day = ? AND node = ? AND person = ?`
	applyClearPersonSQL = `
		DELETE FROM usage_person_tokens WHERE day = ? AND node = ? AND person = ?`
	applyRepoReadHeadSQL = `
		SELECT version
		  FROM usage_repo_read_days INDEXED BY sqlite_autoindex_usage_repo_read_days_1
		 WHERE day = ? AND node = ? AND repo_id = ?`
	applyClearRepoReadsSQL = `
		DELETE FROM usage_repo_reads WHERE day = ? AND node = ? AND repo_id = ?`
	applyMetersHeadSQL = `
		SELECT version FROM usage_meter_days WHERE day = ? AND node = ?`
)

// HorizonDays is [History] in whole days, which is what the apply subtracts
// from a record's day.
var HorizonDays = int(History / (24 * time.Hour))

// Apply writes this record's rows and reports how many it wrote.
func (a Applier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, opts statelog.ApplyOptions) (int, error) {
	r, err := Decode(rec.Payload)
	if err != nil {
		var unread *statelog.UnreadError
		if errors.As(err, &unread) {
			return 0, err
		}
		return 0, fmt.Errorf("usage: apply at %s: %w", rec.Position, err)
	}
	expired, err := a.expire(ctx, tx, r.Subject.Day)
	if err != nil {
		return 0, err
	}
	var wrote int
	switch r.Subject.Kind {
	case KindSeat:
		wrote, err = a.seat(ctx, tx, r, rec.Position, opts.MaxVariables)
	case KindSchedule:
		wrote, err = a.schedule(ctx, tx, r, rec.Position, opts.MaxVariables)
	case KindPerson:
		wrote, err = a.person(ctx, tx, r, rec.Position, opts.MaxVariables)
	case KindRepoRead:
		wrote, err = a.repoRead(ctx, tx, r, rec.Position, opts.MaxVariables)
	case KindMeters:
		wrote, err = a.meters(ctx, tx, r, rec.Position)
	default:
		// UNREACHABLE past Decode, which refuses an unknown kind — kept so
		// a kind added to the enum without an apply is a failure here
		// rather than a record that writes nothing.
		err = fmt.Errorf("usage: the record on %s at %s is a kind this build "+
			"has no apply for", r.Subject, rec.Position)
	}
	return expired + wrote, err
}

// expire deletes every row older than the record's day minus the history, but
// a node-day's meters, which the usage totals sum for ever.
func (a Applier) expire(ctx context.Context, tx *sql.Tx, day string) (int, error) {
	w, err := period.Parse(period.Day, day, nil)
	if err != nil {
		return 0, fmt.Errorf("usage: the record's day: %w", err)
	}
	cutoff := w.Shift(-HorizonDays).Label
	var n int
	for _, table := range []string{"usage_tokens", "usage_reads", "usage_tool_calls", "usage_turn_ledger", "usage_tool_refusals",
		"usage_turns", "usage_schedule_runs", "usage_schedule_superseded",
		"usage_person_tokens", "usage_repo_reads", "usage_repo_read_days"} {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE day < ?`, cutoff)
		if err != nil {
			return 0, fmt.Errorf("usage: expire %s below %s: %w", table, cutoff, err)
		}
		moved, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		n += int(moved)
	}
	return n, nil
}

// seat replaces one seat-day.
func (a Applier) seat(ctx context.Context, tx *sql.Tx, r Record, at statelog.Position, maxVars int) (int, error) {
	s := r.Subject
	version := at.Packed()
	var held int64
	switch err := tx.QueryRowContext(ctx, applySeatHeadSQL,
		s.Day, s.Node, s.Seat).Scan(&held); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, fmt.Errorf("usage: read the head of %s: %w", s, err)
	case held >= version:
		// A REDELIVERY, or an older message than this node already holds.
		return 0, nil
	}

	for _, clear := range []struct{ table, query string }{
		{"usage_tokens", applyClearSeatTokensSQL}, {"usage_reads", applyClearSeatReadsSQL},
		{"usage_tool_calls", applyClearSeatToolsSQL}, {"usage_turn_ledger", applyClearSeatLedgerSQL},
		{"usage_tool_refusals", applyClearSeatRefusalsSQL},
	} {
		if _, err := tx.ExecContext(ctx, clear.query, s.Day, s.Node, s.Seat); err != nil {
			return 0, fmt.Errorf("usage: clear %s for %s: %w", clear.table, s, err)
		}
	}

	hist, err := r.Turns.Durations.MarshalJSON()
	if err != nil {
		return 0, fmt.Errorf("usage: encode the histogram for %s: %w", s, err)
	}
	var lastEnded int64
	if !r.Turns.LastEndedAt.IsZero() {
		lastEnded = store.EncodeTime(r.Turns.LastEndedAt)
	}
	// A DAY WITH NO CHANGE OR REVIEW carries no code day and writes zeros:
	// the record REPLACES the seat's day, so a figure an earlier record of
	// it held and this one does not is gone, never kept.
	var code CodeDay
	if r.Code != nil {
		code = *r.Code
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO usage_turns
			(day, node, agent_id, handle, role, turns, failed, reviewed,
			 first_pass, sent_back, duration_hist, last_ended_at, reads_elided,
			 tools_elided, changes_opened, reviews_given, findings_received, checks_failed,
			 ejections, ledger_elided, refusals_elided, ledger_untallied, busy_ms, working_ms, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (day, node, agent_id) DO UPDATE SET
			handle            = excluded.handle,
			role              = excluded.role,
			turns             = excluded.turns,
			failed            = excluded.failed,
			reviewed          = excluded.reviewed,
			first_pass        = excluded.first_pass,
			sent_back         = excluded.sent_back,
			duration_hist     = excluded.duration_hist,
			last_ended_at     = excluded.last_ended_at,
			reads_elided      = excluded.reads_elided,
			tools_elided      = excluded.tools_elided,
			changes_opened    = excluded.changes_opened,
			reviews_given     = excluded.reviews_given,
			findings_received = excluded.findings_received,
			checks_failed     = excluded.checks_failed,
			ejections         = excluded.ejections,
			ledger_elided     = excluded.ledger_elided,
			refusals_elided   = excluded.refusals_elided,
			ledger_untallied  = excluded.ledger_untallied,
			busy_ms           = excluded.busy_ms,
			working_ms        = excluded.working_ms,
			version           = excluded.version`,
		s.Day, s.Node, s.Seat, r.Handle, r.Role, r.Turns.Count, r.Turns.Failed,
		r.Turns.Reviewed, r.Turns.FirstPass, r.Turns.SentBack, string(hist),
		lastEnded, r.ReadsElided, r.ToolsElided, code.ChangesOpened, code.ReviewsGiven,
		code.FindingsReceived, code.ChecksFailed, code.Ejections, r.LedgerElided, r.RefusalsElided,
		r.LedgerUntallied, busyOf(r.Turns), workingOf(r.Turns), version); err != nil {
		return 0, fmt.Errorf("usage: write the head of %s: %w", s, err)
	}
	rows := 1

	n, err := store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_tokens
			(day, node, agent_id, phase, worker, model, provider_key, input,
			 output, cache_read, cache_write, total, calls, gapped) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Tokens),
		func(i int) []any {
			t := r.Tokens[i]
			return []any{s.Day, s.Node, s.Seat, t.Phase, t.Worker, t.Model,
				t.ProviderKey, t.Input, t.Output, t.CacheRead, t.CacheWrite,
				t.Total, t.Calls, t.Gapped}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the spend of %s: %w", s, err)
	}
	rows += n

	n, err = store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_reads
			(day, node, agent_id, backend, page_id, via, reads, last_at,
			 last_turn_id, last_work_key, last_query) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Reads),
		func(i int) []any {
			rd := r.Reads[i]
			var last int64
			if !rd.LastAt.IsZero() {
				last = store.EncodeTime(rd.LastAt)
			}
			return []any{s.Day, s.Node, s.Seat, rd.Backend, rd.PageID, rd.Via,
				rd.Count, last, rd.LastTurnID, rd.LastWorkKey, rd.LastQuery}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the reads of %s: %w", s, err)
	}
	rows += n

	n, err = store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_tool_calls
			(day, node, agent_id, server, tool, calls, failed, unavailable,
			 refused, total_ms, last_at) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Tools),
		func(i int) []any {
			t := r.Tools[i]
			var last int64
			if !t.LastAt.IsZero() {
				last = store.EncodeTime(t.LastAt)
			}
			return []any{s.Day, s.Node, s.Seat, t.Server, t.Tool, t.Calls, t.Failed,
				t.Unavailable, t.Refused, t.TotalMS, last}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the tool calls of %s: %w", s, err)
	}
	rows += n

	n, err = store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_turn_ledger
			(day, node, agent_id, wake, disposition, outcome, turns, input, output,
			 cache_read, cache_write, gapped) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Ledger),
		func(i int) []any {
			l := r.Ledger[i]
			return []any{s.Day, s.Node, s.Seat, l.Wake, string(l.Disposition), l.Outcome, l.Turns, l.Input,
				l.Output, l.CacheRead, l.CacheWrite, l.Gapped}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the turn ledger of %s: %w", s, err)
	}
	rows += n

	n, err = store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_tool_refusals
			(day, node, agent_id, server, tool, class, calls) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Refusals),
		func(i int) []any {
			f := r.Refusals[i]
			return []any{s.Day, s.Node, s.Seat, f.Server, f.Tool, f.Class, f.Calls}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the refused calls of %s: %w", s, err)
	}
	return rows + n, nil
}

// schedule replaces one schedule-day.
func (a Applier) schedule(ctx context.Context, tx *sql.Tx, r Record, at statelog.Position, maxVars int) (int, error) {
	s := r.Subject
	version := at.Packed()
	key := []any{s.Day, s.Node, s.ScopeType, s.ScopeID, s.Schedule}
	for _, guard := range []string{applyScheduleNewestSQL, applySupersededNewestSQL} {
		var held sql.NullInt64
		if err := tx.QueryRowContext(ctx, guard, key...).Scan(&held); err != nil {
			return 0, fmt.Errorf("usage: read the newest version of %s: %w", s, err)
		}
		if held.Valid && held.Int64 >= version {
			return 0, nil
		}
	}
	for _, clear := range []struct{ what, query string }{
		{"fires", applyClearScheduleSQL}, {"superseded fires", applyClearSupersededSQL},
	} {
		if _, err := tx.ExecContext(ctx, clear.query, key...); err != nil {
			return 0, fmt.Errorf("usage: clear the %s of %s: %w", clear.what, s, err)
		}
	}
	n, err := store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_schedule_runs
			(day, node, scope_type, scope_id, name, fired_at, scheduled_at,
			 fire_label, target, outcome, trace_id, turn_id, version) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Fires),
		func(i int) []any {
			f := r.Fires[i]
			return []any{s.Day, s.Node, s.ScopeType, s.ScopeID, s.Schedule,
				store.EncodeTime(f.At.Shown()), store.EncodeTime(f.ScheduledAt), f.FireLabel,
				f.Target, f.Outcome, f.TraceID, f.TurnID, version}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the fires of %s: %w", s, err)
	}
	superseded, err := store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_schedule_superseded
			(day, node, scope_type, scope_id, name, trace_id, at, version) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Superseded),
		func(i int) []any {
			sup := r.Superseded[i]
			return []any{s.Day, s.Node, s.ScopeType, s.ScopeID, s.Schedule,
				sup.TraceID, store.EncodeTime(sup.At), version}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the superseded fires of %s: %w", s, err)
	}
	return n + superseded, nil
}

// person replaces one person-day.
func (a Applier) person(ctx context.Context, tx *sql.Tx, r Record, at statelog.Position, maxVars int) (int, error) {
	s := r.Subject
	version := at.Packed()
	var held sql.NullInt64
	if err := tx.QueryRowContext(ctx, applyPersonNewestSQL,
		s.Day, s.Node, s.Person).Scan(&held); err != nil {
		return 0, fmt.Errorf("usage: read the newest version of %s: %w", s, err)
	}
	if held.Valid && held.Int64 >= version {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, applyClearPersonSQL,
		s.Day, s.Node, s.Person); err != nil {
		return 0, fmt.Errorf("usage: clear the spend of %s: %w", s, err)
	}
	n, err := store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_person_tokens
			(day, node, person, role, phase, worker, model, provider_key, input,
			 output, cache_read, cache_write, total, calls, version) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.Tokens),
		func(i int) []any {
			t := r.Tokens[i]
			return []any{s.Day, s.Node, s.Person, r.Role, t.Phase, t.Worker, t.Model,
				t.ProviderKey, t.Input, t.Output, t.CacheRead, t.CacheWrite, t.Total,
				t.Calls, version}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the spend of %s: %w", s, err)
	}
	return n, nil
}

// repoRead replaces one unit repository's day of readers.
//
// THE HEAD ROW IS THE GUARD, as a seat's is: every repo_read record writes
// one, so its version is the newest record applied for the day, and a record
// at or below it — a redelivery, an older message replayed after a newer —
// writes nothing. Its readers are cleared and written whole beneath it.
func (a Applier) repoRead(ctx context.Context, tx *sql.Tx, r Record, at statelog.Position, maxVars int) (int, error) {
	s := r.Subject
	version := at.Packed()
	var held int64
	switch err := tx.QueryRowContext(ctx, applyRepoReadHeadSQL, s.Day, s.Node, s.Repo).Scan(&held); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, fmt.Errorf("usage: read the head of %s: %w", s, err)
	case held >= version:
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, applyClearRepoReadsSQL, s.Day, s.Node, s.Repo); err != nil {
		return 0, fmt.Errorf("usage: clear the readers of %s: %w", s, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO usage_repo_read_days (day, node, repo_id, repo_name, readers_elided, version)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (day, node, repo_id) DO UPDATE SET
			repo_name      = excluded.repo_name,
			readers_elided = excluded.readers_elided,
			version        = excluded.version`,
		s.Day, s.Node, s.Repo, r.RepoName, r.RepoReadersElided, version); err != nil {
		return 0, fmt.Errorf("usage: write the head of %s: %w", s, err)
	}
	n, err := store.InsertRows(ctx, tx, maxVars, `
		INSERT INTO usage_repo_reads
			(day, node, repo_id, principal_kind, principal, via, seat, reads, bytes, last_at) VALUES `,
		`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ``, len(r.RepoReads),
		func(i int) []any {
			rd := r.RepoReads[i]
			var last int64
			if !rd.LastAt.IsZero() {
				last = store.EncodeTime(rd.LastAt)
			}
			return []any{s.Day, s.Node, s.Repo, rd.PrincipalKind, rd.Principal, rd.Via, rd.Seat,
				rd.Reads, rd.Bytes, last}
		})
	if err != nil {
		return 0, fmt.Errorf("usage: write the readers of %s: %w", s, err)
	}
	return 1 + n, nil
}

// meters replaces one node-day's meters under the head row's version, so a
// redelivery or an older record replayed after a newer writes nothing.
func (a Applier) meters(ctx context.Context, tx *sql.Tx, r Record, at statelog.Position) (int, error) {
	s := r.Subject
	version := at.Packed()
	var held int64
	switch err := tx.QueryRowContext(ctx, applyMetersHeadSQL, s.Day, s.Node).Scan(&held); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, fmt.Errorf("usage: read the head of %s: %w", s, err)
	case held >= version:
		return 0, nil
	}
	m := r.Meters
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO usage_meter_days
			(day, node, agent_runs, busy_ms, input_tokens, output_tokens, tool_calls, version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (day, node) DO UPDATE SET
			agent_runs    = excluded.agent_runs,
			busy_ms       = excluded.busy_ms,
			input_tokens  = excluded.input_tokens,
			output_tokens = excluded.output_tokens,
			tool_calls    = excluded.tool_calls,
			version       = excluded.version`,
		s.Day, s.Node, m.AgentRuns, m.BusyMS, m.InputTokens, m.OutputTokens, m.ToolCalls,
		version); err != nil {
		return 0, fmt.Errorf("usage: write the meters of %s: %w", s, err)
	}
	// THE AGENTS REPLACED WITH THEIR DAY, under the same head row's guard.
	if _, err := tx.ExecContext(ctx, `DELETE FROM usage_meter_agent_days WHERE day = ? AND node = ?`,
		s.Day, s.Node); err != nil {
		return 0, fmt.Errorf("usage: clear the agents of %s: %w", s, err)
	}
	for _, agent := range slices.Sorted(maps.Keys(m.Agents)) {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usage_meter_agent_days (day, node, agent_id, working_ms) VALUES (?, ?, ?, ?)`,
			s.Day, s.Node, agent, m.Agents[agent]); err != nil {
			return 0, fmt.Errorf("usage: write agent %s of %s: %w", agent, s, err)
		}
	}
	return 1 + len(m.Agents), nil
}

// Gated reports whether this record must produce no rows. NOTHING GATES A
// USAGE RECORD: there is no deletion marker and no eviction that could make a
// node's own day untrue.
func (Applier) Gated(context.Context, *sql.Tx, statelog.Record) (statelog.Reason, bool, error) {
	return "", false, nil
}

// Committed runs after the transaction commits. There is nothing to do:
// nothing waits on a usage record, which is the same fact the absent operation
// ledger states.
func (Applier) Committed(context.Context) {}

// busyOf is the turns' busy time as its column keeps it: NULL where the
// record did not measure it.
func busyOf(t *Turns) sql.NullInt64 {
	if t == nil || t.BusyMS == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *t.BusyMS, Valid: true}
}

// workingOf is the turns' working time as its column keeps it: NULL where the
// record counted none.
func workingOf(t *Turns) sql.NullInt64 {
	if t == nil || t.WorkingMS == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *t.WorkingMS, Valid: true}
}
