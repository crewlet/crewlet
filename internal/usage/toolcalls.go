package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// A server's calls per tool, as the fleet holds them: every data node's
// seat-days summed over a range of company days, per (tool, seat).
//
// THE COUNTS ARE THE DOMAIN'S, the calls are not. Which call ran when, for
// whom and how it ended is turn detail, read from the event logs of the nodes
// that ran it (internal/eventfan, ADR-0021); what is replicated here is how
// many, so the counts outlive the node that made the calls and a range of
// months is answered from rows rather than from thirty days of a log.

// ServerToolCallsQuery is a range of company days, both inclusive, and the
// servers whose tools are counted.
type ServerToolCallsQuery struct {
	// From and To are company day labels (`2026-09-23`).
	From, To string

	// Servers are the bare MCP server names, at least one: several are ONE
	// read, never one each, so a reader of every configured server (the
	// atlas) costs the estate one statement however many it configures.
	Servers []string
}

// ServerToolCallsRow is one seat's calls to one tool of one server over the
// range, summed over every data node and every day.
type ServerToolCallsRow struct {
	Server, Tool, AgentID string

	// Handle is the seat's handle as its days' head rows named it: what a
	// reader shows for a seat the company no longer holds. A handle never
	// changes for a seat (ADR-0013), so any day's names it.
	Handle string

	Calls, Failed, Unavailable, Refused, TotalMS int64

	// LastAt is the newest call that ran, zero when none did.
	LastAt time.Time
}

// serverToolCallsSQL is [ServerToolCalls]' statement: each server's rows over
// the range, a seek of `usage_tool_calls_server_idx` (replicated 0074) per
// server named, summed per (server, tool, seat), each row's seat named by the
// head row of its own seat-day, which every seat record writes (a probe of
// that row's key). The servers ride one JSON array joined FIRST (CROSS JOIN
// keeps the order), so the statement is one text however many it names.
const serverToolCallsSQL = `
	SELECT t.server, t.tool, t.agent_id, COALESCE(MAX(h.handle), ''),
	       SUM(t.calls), SUM(t.failed), SUM(t.unavailable), SUM(t.refused),
	       SUM(t.total_ms), MAX(t.last_at)
	  FROM json_each(?) AS s
	 CROSS JOIN usage_tool_calls AS t
	  LEFT JOIN usage_turns AS h
	    ON h.day = t.day AND h.node = t.node AND h.agent_id = t.agent_id
	 WHERE t.server = CAST(s.value AS TEXT) AND t.day >= ? AND t.day <= ?
	 GROUP BY t.server, t.tool, t.agent_id
	 ORDER BY t.server, t.tool, t.agent_id`

// ServerToolCalls reads every data node's calls to the tools of q.Servers over
// the company days q.From..q.To, inclusive, one row per (server, tool, seat)
// in that order: what one read per server would answer, end to end.
func ServerToolCalls(ctx context.Context, estate Estate, q ServerToolCallsQuery) ([]ServerToolCallsRow, error) {
	if err := (SpendQuery{From: q.From, To: q.To}).check(); err != nil {
		return nil, err
	}
	if len(q.Servers) == 0 || slices.ContainsFunc(q.Servers, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		return nil, fmt.Errorf("usage: a read of servers' tool calls names each server, got %s", words.And(q.Servers))
	}
	// ONCE EACH: a server named twice would join its rows twice and double
	// every sum.
	servers, encodeErr := json.Marshal(slices.Compact(slices.Sorted(slices.Values(q.Servers))))
	if encodeErr != nil {
		return nil, fmt.Errorf("usage: encode the servers %s: %w", words.And(q.Servers), encodeErr)
	}
	named := words.And(q.Servers)
	var out []ServerToolCallsRow
	if err := estate.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, serverToolCallsSQL, string(servers), q.From, q.To)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		held := statelog.RowsOf(ctx)
		for rows.Next() {
			var (
				r    ServerToolCallsRow
				last int64
			)
			if err := rows.Scan(&r.Server, &r.Tool, &r.AgentID, &r.Handle, &r.Calls, &r.Failed,
				&r.Unavailable, &r.Refused, &r.TotalMS, &last); err != nil {
				return err
			}
			if last != 0 {
				r.LastAt = store.DecodeTime(last)
			}
			if !held.TakeEncoded(r) {
				return pastAnswer("the calls to the tools of " + named)
			}
			out = append(out, r)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("usage: read the calls to the tools of %s for %s..%s: %w",
			named, q.From, q.To, err)
	}
	return out, nil
}

// ToolsElided is how many (server, tool) entries the seat-days of the
// company days from..to, inclusive, dropped at their cap ([ToolsPerSeatDay]),
// summed over every data node: 0 when every count in the range is whole. A
// seat-day's cap is not per server, so a nonzero answer says the counts of a
// range MAY be short, never which server's are.
func ToolsElided(ctx context.Context, estate Estate, from, to string) (int64, error) {
	if err := (SpendQuery{From: from, To: to}).check(); err != nil {
		return 0, err
	}
	var total int64
	err := estate.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(tools_elided), 0) FROM usage_turns
			 WHERE day >= ? AND day <= ? AND tools_elided > 0`,
			from, to).Scan(&total)
	})
	if err != nil {
		return 0, fmt.Errorf("usage: count the elided tool calls for %s..%s: %w", from, to, err)
	}
	return total, nil
}
