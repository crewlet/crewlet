package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// A node's day as the usage totals count it (ADR-0189): one [KindMeters]
// record per (node, day), derived with the day's seat and person records and
// applied into `usage_meter_days`, which the horizon never sweeps.

// Meters is one node's day, every seat and person summed. Every figure only
// grows within a day, so two of them join by max ([Meters.Join]).
type Meters struct {
	// AgentRuns is the seats' ended turns, failed ones included: the
	// turns [Turns.Count] counts.
	AgentRuns int64 `json:"agent_runs"`

	// BusyMS is the sum of those turns' durations ([Turns.BusyMS]).
	BusyMS int64 `json:"busy_ms"`

	// InputTokens and OutputTokens are every model call's, seats and
	// people alike. Input already holds the cached prefix ([Tokens]).
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`

	// ToolCalls is the seats' MCP tool calls, counted before a seat-day's
	// entries are capped at [ToolsPerSeatDay].
	ToolCalls int64 `json:"tool_calls"`
}

// Join is the larger of m and o in every figure.
func (m Meters) Join(o Meters) Meters {
	return Meters{AgentRuns: max(m.AgentRuns, o.AgentRuns), BusyMS: max(m.BusyMS, o.BusyMS),
		InputTokens: max(m.InputTokens, o.InputTokens), OutputTokens: max(m.OutputTokens, o.OutputTokens),
		ToolCalls: max(m.ToolCalls, o.ToolCalls)}
}

// zero reports a day that counted nothing, which publishes no record.
func (m Meters) zero() bool { return m == Meters{} }

// validateMeters refuses meters on any kind but a meters record, a meters
// record carrying anything else or no meters, and a negative figure.
func (r Record) validateMeters() error {
	if r.Subject.Kind != KindMeters {
		if r.Meters != nil {
			return fmt.Errorf("usage: the %s record on %s carries a day's meters", r.Subject.Kind, r.Subject)
		}
		return nil
	}
	m := r.Meters
	switch {
	case m == nil:
		return fmt.Errorf("usage: the meters record on %s carries no meters", r.Subject)
	case r.Turns != nil || len(r.Tokens) > 0 || len(r.Reads) > 0 || r.ReadsElided != 0 || len(r.Tools) > 0 ||
		r.ToolsElided != 0 || len(r.Ledger) > 0 || r.LedgerElided != 0 || r.LedgerUntallied != 0 ||
		len(r.Refusals) > 0 || r.RefusalsElided != 0 || len(r.Fires) > 0 || len(r.Superseded) > 0 ||
		r.Handle != "" || r.Role != "":
		return fmt.Errorf("usage: the meters record on %s carries a seat's, a person's or a schedule's "+
			"day; it carries its node's meters alone", r.Subject)
	case m.AgentRuns < 0 || m.BusyMS < 0 || m.InputTokens < 0 || m.OutputTokens < 0 || m.ToolCalls < 0:
		return fmt.Errorf("usage: the meters record on %s counts %+v, and no figure of a day is below zero",
			r.Subject, *m)
	}
	return nil
}

// metersOf is the day a derivation's seat and person records count, with the
// tool calls its seats made before their entries were capped: every turn, its
// busy time as the seat's record states it, and every spend entry.
func metersOf(records []Record, toolCalls int64) Meters {
	m := Meters{ToolCalls: toolCalls}
	for _, r := range records {
		if r.Turns != nil {
			m.AgentRuns += r.Turns.Count
			if r.Turns.BusyMS != nil {
				m.BusyMS += *r.Turns.BusyMS
			}
		}
		for _, t := range r.Tokens {
			m.InputTokens += t.Input
			m.OutputTokens += t.Output
		}
	}
	return m
}

// The statements a node-day's meters are read by.
const (
	appliedMetersSQL = `
		SELECT agent_runs, busy_ms, input_tokens, output_tokens, tool_calls
		  FROM usage_meter_days WHERE day = ? AND node = ?`
	meterTotalsSQL = `
		SELECT COALESCE(SUM(agent_runs), 0), COALESCE(SUM(busy_ms), 0),
		       COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(tool_calls), 0)
		  FROM usage_meter_days`
)

// appliedMeters reads the meters the estate holds of one node-day, false where
// it holds none.
func appliedMeters(ctx context.Context, tx *sql.Tx, s Subject) (Meters, bool, error) {
	var m Meters
	err := tx.QueryRowContext(ctx, appliedMetersSQL, s.Day, s.Node).Scan(&m.AgentRuns, &m.BusyMS,
		&m.InputTokens, &m.OutputTokens, &m.ToolCalls)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Meters{}, false, nil
	case err != nil:
		return Meters{}, false, err
	}
	return m, true, nil
}

// MeterTotals is every node-day's meters the estate holds, summed: the usage
// totals, which only grow, since no row of `usage_meter_days` is ever swept
// and every apply replaces a day with one at least as large ([Join]).
func MeterTotals(ctx context.Context, estate Estate) (Meters, error) {
	var m Meters
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, meterTotalsSQL).Scan(&m.AgentRuns, &m.BusyMS, &m.InputTokens,
			&m.OutputTokens, &m.ToolCalls)
	})
	if err != nil {
		return Meters{}, fmt.Errorf("usage: read the meter totals: %w", err)
	}
	return m, nil
}

// MeterTotals is [MeterTotals] over r's estate.
func (r Reader) MeterTotals(ctx context.Context) (Meters, error) { return MeterTotals(ctx, r.Estate) }
