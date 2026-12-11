package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A node's day as the usage totals count it (ADR-0190): one [KindMeters]
// record per (node, day), the sum of the day's seat and person records as
// published, applied into `usage_meter_days`, which the horizon never sweeps.

// Meters is one node's day, every seat and person summed. Every figure only
// grows within a day, so two of them join by max ([Meters.Join]).
type Meters struct {
	// AgentRuns is the seats' ended turns, failed ones included: the
	// turns [Turns.Count] counts.
	AgentRuns int64 `json:"agent_runs"`

	// BusyMS is the seats' busy time that day ([Turns.BusyMS]): every turn
	// segment's span inside it, counted as it passes (ADR-0202).
	BusyMS int64 `json:"busy_ms"`

	// InputTokens and OutputTokens are every model call's, seats and
	// people alike. Input already holds the cached prefix ([Tokens]).
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`

	// ToolCalls is the seats' MCP tool calls, counted before a seat-day's
	// entries are capped at [ToolsPerSeatDay].
	ToolCalls int64 `json:"tool_calls"`

	// Agents is each seat's working time that day in milliseconds, by its
	// derived id ([Turns.WorkingMS], ADR-0207): what the totals' per-agent
	// figures and `busy_seconds` sum. Only seats that worked are named.
	Agents map[string]int64 `json:"agents,omitempty"`
}

// Join is the larger of m and o in every figure, each agent's included.
func (m Meters) Join(o Meters) Meters {
	agents := maps.Clone(m.Agents)
	for id, ms := range o.Agents {
		if ms > agents[id] {
			if agents == nil {
				agents = map[string]int64{}
			}
			agents[id] = ms
		}
	}
	return Meters{AgentRuns: max(m.AgentRuns, o.AgentRuns), BusyMS: max(m.BusyMS, o.BusyMS),
		InputTokens: max(m.InputTokens, o.InputTokens), OutputTokens: max(m.OutputTokens, o.OutputTokens),
		ToolCalls: max(m.ToolCalls, o.ToolCalls), Agents: agents}
}

// plus is m and o summed, figure by figure and agent by agent.
func (m Meters) plus(o Meters) Meters {
	agents := maps.Clone(m.Agents)
	for id, ms := range o.Agents {
		if agents == nil {
			agents = map[string]int64{}
		}
		agents[id] += ms
	}
	return Meters{AgentRuns: m.AgentRuns + o.AgentRuns, BusyMS: m.BusyMS + o.BusyMS,
		InputTokens: m.InputTokens + o.InputTokens, OutputTokens: m.OutputTokens + o.OutputTokens,
		ToolCalls: m.ToolCalls + o.ToolCalls, Agents: agents}
}

// zero reports a day that counted nothing, which publishes no record.
func (m Meters) zero() bool {
	return m.AgentRuns == 0 && m.BusyMS == 0 && m.InputTokens == 0 && m.OutputTokens == 0 &&
		m.ToolCalls == 0 && len(m.Agents) == 0
}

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
	for id, ms := range m.Agents {
		if !agentNamed(id) || ms <= 0 {
			return fmt.Errorf("usage: the meters record on %s counts agent %q at %d ms; an agent is its "+
				"seat's derived id, a UUID, and only one that worked is named", r.Subject, id, ms)
		}
	}
	return nil
}

// agentNamed reports a seat id the totals name an agent by: its derived UUID
// (ADR-0013), in the canonical form every node derives. A seat record under
// any other id counts toward no agent, so one bad id never refuses a node's
// day or the totals' answer (ADR-0207).
func agentNamed(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

// countOf is what one seat or person record counts toward its day's meters:
// its turns, their busy time and its spend, and a seat's tool calls, the larger
// of `uncapped` (counted before the entries were capped) and its entries' sum.
func countOf(r Record, uncapped int64) Meters {
	var m Meters
	switch r.Subject.Kind {
	case KindSeat:
		if r.Turns != nil {
			m.AgentRuns = r.Turns.Count
			if r.Turns.BusyMS != nil {
				m.BusyMS = *r.Turns.BusyMS
			}
			if w := r.Turns.WorkingMS; w != nil && *w > 0 && agentNamed(r.Subject.Seat) {
				m.Agents = map[string]int64{r.Subject.Seat: *w}
			}
		}
		var calls int64
		for _, t := range r.Tools {
			calls += t.Calls
		}
		m.ToolCalls = max(uncapped, calls)
	case KindPerson:
	default:
		return Meters{}
	}
	for _, t := range r.Tokens {
		m.InputTokens += t.Input
		m.OutputTokens += t.Output
	}
	return m
}

// The statements a node-day's meters, and what each of its seats and people
// counts as the estate holds them, are read by.
const (
	heldSeatCountsSQL = `
		SELECT t.agent_id, t.turns, COALESCE(t.busy_ms, 0), COALESCE(t.working_ms, 0),
		       (SELECT COALESCE(SUM(k.input), 0) FROM usage_tokens AS k
		         WHERE k.day = t.day AND k.node = t.node AND k.agent_id = t.agent_id),
		       (SELECT COALESCE(SUM(k.output), 0) FROM usage_tokens AS k
		         WHERE k.day = t.day AND k.node = t.node AND k.agent_id = t.agent_id),
		       (SELECT COALESCE(SUM(c.calls), 0) FROM usage_tool_calls AS c
		         WHERE c.day = t.day AND c.node = t.node AND c.agent_id = t.agent_id)
		  FROM usage_turns AS t
		 WHERE t.day = ? AND t.node = ?`
	heldPersonCountsSQL = `
		SELECT person, COALESCE(SUM(input), 0), COALESCE(SUM(output), 0)
		  FROM usage_person_tokens
		 WHERE day = ? AND node = ?
		 GROUP BY person`
	appliedMetersSQL = `
		SELECT agent_runs, busy_ms, input_tokens, output_tokens, tool_calls
		  FROM usage_meter_days WHERE day = ? AND node = ?`
	appliedAgentsSQL = `
		SELECT agent_id, working_ms FROM usage_meter_agent_days WHERE day = ? AND node = ?`
	agentTotalsSQL = `
		SELECT agent_id, SUM(working_ms) FROM usage_meter_agent_days GROUP BY agent_id`
	meterTotalsSQL = `
		SELECT COALESCE(SUM(agent_runs), 0), COALESCE(SUM(busy_ms), 0),
		       COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(tool_calls), 0)
		  FROM usage_meter_days`
)

// heldCounts is what each seat and person of one node's day counts toward its
// meters as the estate holds them ([countOf]), by subject.
func heldCounts(ctx context.Context, estate Estate, node, day string) (map[Subject]Meters, error) {
	out := map[Subject]Meters{}
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		seats, err := tx.QueryContext(ctx, heldSeatCountsSQL, day, node)
		if err != nil {
			return err
		}
		for seats.Next() {
			var (
				seat    string
				m       Meters
				working int64
			)
			if err = seats.Scan(&seat, &m.AgentRuns, &m.BusyMS, &working, &m.InputTokens, &m.OutputTokens,
				&m.ToolCalls); err != nil {
				_ = seats.Close()
				return err
			}
			if working > 0 && agentNamed(seat) {
				m.Agents = map[string]int64{seat: working}
			}
			out[Subject{Kind: KindSeat, Node: node, Day: day, Seat: seat}] = m
		}
		if err = errors.Join(seats.Err(), seats.Close()); err != nil {
			return err
		}
		people, err := tx.QueryContext(ctx, heldPersonCountsSQL, day, node)
		if err != nil {
			return err
		}
		defer func() { _ = people.Close() }()
		for people.Next() {
			var (
				person string
				m      Meters
			)
			if err := people.Scan(&person, &m.InputTokens, &m.OutputTokens); err != nil {
				return err
			}
			out[Subject{Kind: KindPerson, Node: node, Day: day, Person: person}] = m
		}
		return people.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("usage: read what %s's day %s holds: %w", node, day, err)
	}
	return out, nil
}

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
	if m.Agents, err = agentFigures(ctx, tx, appliedAgentsSQL, s.Day, s.Node); err != nil {
		return Meters{}, false, err
	}
	return m, true, nil
}

// agentFigures reads (agent, working ms) rows into a map, nil for none.
func agentFigures(ctx context.Context, tx *sql.Tx, query string, args ...any) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out map[string]int64
	for rows.Next() {
		var (
			id string
			ms int64
		)
		if err := rows.Scan(&id, &ms); err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]int64{}
		}
		out[id] = ms
	}
	return out, rows.Err()
}

// Totals are the meters every node-day the estate holds sums to, and the
// usage log position through which the copy had applied every record.
type Totals struct {
	Meters
	At statelog.Position
}

// MeterTotals sums every node-day's meters the estate holds, with the copy's
// APPLIED prefix read in the same transaction ([statelog.Prefix.Applied]): the
// checkpoint moves past a record the copy retained without applying it.
func MeterTotals(ctx context.Context, estate Estate) (Totals, error) {
	var out Totals
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, meterTotalsSQL).Scan(&out.AgentRuns, &out.BusyMS, &out.InputTokens,
			&out.OutputTokens, &out.ToolCalls); err != nil {
			return err
		}
		var err error
		if out.Agents, err = agentFigures(ctx, tx, agentTotalsSQL); err != nil {
			return err
		}
		prefix, err := statelog.PrefixIn(ctx, tx, Domain{})
		out.At = prefix.Applied()
		return err
	})
	if err != nil {
		return Totals{}, fmt.Errorf("usage: read the meter totals: %w", err)
	}
	return out, nil
}

// MeterTotals is [MeterTotals] over r's estate.
func (r Reader) MeterTotals(ctx context.Context) (Totals, error) { return MeterTotals(ctx, r.Estate) }
