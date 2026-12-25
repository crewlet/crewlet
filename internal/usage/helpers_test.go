package usage_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
)

// fireHistory is how long a node's dispatch ledger keeps a fire, as the engine
// hands it to every publisher.
const fireHistory = maintenance.ScheduledRunRetention

// caught is a node whose usage applier has reached the end of the log — the
// loopback below applies every record as it is published, so its rows are
// always the whole log.
func caught() bool { return true }

// unseen is a publisher's view of the fleet's usage generations before the
// engine has read the positions register — which every case not about a
// reanchor keeps, so no case starts a pass over every day it did not ask for.
func unseen() (usage.Generations, bool) { return nil, false }

// intact is a log that still holds everything the named node published.
type intact string

func (n intact) At(context.Context, uint64) (string, []byte, time.Time, bool, error) {
	id := coord.DocumentKey(string(n), "2026-09-23", "seat-1")
	body, err := usage.Record{RecordEnvelope: usage.RecordEnvelope{Writer: string(n),
		Subject: usage.Subject{Kind: usage.KindSeat, Node: string(n), Day: "2026-09-23", Seat: "seat-1"}},
		Turns: &usage.Turns{}}.Encode()
	return topics.LogSubject(topics.UsageLogPrefix, string(usage.KindSeat), id), body, time.Time{}, true, err
}

func (intact) LastSeq(context.Context, string) (uint64, bool, error) { return 0, false, nil }

func (intact) Open(framed []byte) ([]byte, error) { return framed, nil }

func (intact) Bounds(context.Context) (uint64, uint64, error) { return 1, 1, nil }

// started is db's file taking a start under node, as an engine's does before it writes a row,
// in a first life named node alone and of every row before it: what life_test.go is not about.
func started(t *testing.T, db *store.DB, node string, at time.Time) {
	t.Helper()
	if err := db.TakeUsageStart(t.Context(), node, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(t.Context(), `UPDATE usage_lives SET life = ?, since = 0
		WHERE first_start = 1`, node); err != nil {
		t.Fatal(err)
	}
}

// openStore is a fresh node with both estates migrated.
func openStore(t testing.TB) *store.DB {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	return db
}

// loopback is the domain's write authority reduced to what these tests are
// about: every record a publisher sends is applied at once, at the next
// position, by the shipped applier into the replicated estate of `into`.
//
// The decision is taken over the rows it applies into, as the framework's snapshot
// is. The outcome it answers is scripted, so a test can say what an unresolved
// publish does to the next tick.
type loopback struct {
	t    *testing.T
	into *store.DB

	// node is the publishing node, which the framework's write authority
	// stamps on every record as its writer ([statelog.Stamp]).
	node string

	mu       sync.Mutex
	seq      uint64
	requests []statelog.Request
	payloads [][]byte

	// unresolved answers OutcomeUnknown to this many publishes, WITHOUT
	// applying them — the case where the broker never said.
	unresolved int

	// refuse, when set, answers a publish with the refusal it returns
	// instead of applying it — handed whether the record's subject is one
	// the log does not hold yet, which is the one thing a compacted log at
	// its ceiling tells apart: it still takes a record that replaces its
	// subject's last one.
	refuse func(fresh bool) error

	// before, when set, runs ahead of every decision, after the caller read the rows.
	before func()

	// held is every subject the log holds a record on.
	held map[string]bool
}

func (l *loopback) Publish(ctx context.Context, req statelog.Request) (statelog.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if req.Pattern != statelog.PatternArbitrated {
		l.t.Errorf("a usage record was published with pattern %v: unconditional, it "+
			"replaces a day another node put back meanwhile", req.Pattern)
	}
	// THE STAMP THE FRAMEWORK HANDS EVERY DECISION: this node as the
	// writer, generation 1 as the loopback's only one.
	var decision statelog.Decision
	if l.before != nil {
		l.before()
	}
	err := l.into.Replicated().Read(ctx, func(tx *sql.Tx) (err error) {
		decision, err = req.Decide(tx, statelog.Stamp{Writer: l.node, Gen: 1})
		return err
	})
	if err != nil {
		return statelog.Result{}, err
	}
	env, err := usage.Domain{}.Envelope(decision.Payload)
	if err != nil {
		return statelog.Result{}, err
	}
	if env.Writer != l.node || env.Gen != 1 {
		l.t.Errorf("a usage record went out naming writer %q at generation %d, "+
			"decided under %q at 1 — the framework refuses it", env.Writer, env.Gen, l.node)
	}
	l.requests = append(l.requests, req)
	l.payloads = append(l.payloads, decision.Payload)
	if l.refuse != nil {
		if err := l.refuse(!l.held[env.Subject.String()]); err != nil {
			return statelog.Result{}, err
		}
	}
	if l.unresolved > 0 {
		l.unresolved--
		return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: req.OpID}, nil
	}
	l.seq++
	rec := statelog.Record{
		Envelope: env,
		Position: statelog.Position{Stream: usage.Domain{}.Stream().Name,
			Generation: 1, Seq: l.seq},
		Payload: decision.Payload,
	}
	if err := applyRecord(ctx, l.into, rec); err != nil {
		return statelog.Result{}, err
	}
	if l.held == nil {
		l.held = map[string]bool{}
	}
	l.held[env.Subject.String()] = true
	return statelog.Result{Outcome: statelog.OutcomeApplied, OpID: req.OpID}, nil
}

func (l *loopback) sent() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

// sentOf is every request about an object of kind, in order.
func (l *loopback) sentOf(kind usage.Kind) []statelog.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []statelog.Request
	for _, r := range l.requests {
		if r.Subject.Kind == string(kind) {
			out = append(out, r)
		}
	}
	return out
}

// applyRecord runs the shipped applier over one record in one transaction, as
// the framework's loop does.
func applyRecord(ctx context.Context, db *store.DB, rec statelog.Record) error {
	return db.Replicated().Tx(ctx, func(tx *sql.Tx) error {
		_, err := usage.NewApplier().Apply(ctx, tx, rec, statelog.ApplyOptions{
			MaxVariables: db.Replicated().Caps().MaxVariables,
		})
		return err
	})
}

// recordAt encodes a record and wraps it at a position, for the apply cases.
func recordAt(t *testing.T, r usage.Record, seq uint64) statelog.Record {
	t.Helper()
	body, err := r.Encode()
	if err != nil {
		t.Fatalf("encode %s: %v", r.Subject, err)
	}
	env, err := usage.Domain{}.Envelope(body)
	if err != nil {
		t.Fatalf("envelope %s: %v", r.Subject, err)
	}
	return statelog.Record{
		Envelope: env,
		Position: statelog.Position{Stream: usage.Domain{}.Stream().Name,
			Generation: 1, Seq: seq},
		Payload: body,
	}
}

// dump is every row of every table the domain writes, as text, in key order
// — the version column left out, because it is the record's POSITION and a
// republish of the same content lands at a new one by design.
func dump(t *testing.T, db *store.DB) map[string][]string {
	t.Helper()
	orders := map[string]string{
		"usage_turns":               "day, node, agent_id",
		"usage_tokens":              "day, node, agent_id, phase, worker, model, provider_key",
		"usage_reads":               "day, node, agent_id, backend, page_id, via",
		"usage_schedule_runs":       "day, node, scope_type, scope_id, name, fired_at, target",
		"usage_schedule_superseded": "day, node, scope_type, scope_id, name, trace_id",
		"usage_person_tokens":       "day, node, person, phase, worker, model, provider_key",
		"usage_tool_calls":          "day, node, agent_id, server, tool",
		"usage_repo_read_days":      "day, node, repo_id",
		"usage_repo_reads":          "day, node, repo_id, principal_kind, principal, via, seat",
		"usage_meter_days":          "day, node",
	}
	out := map[string][]string{}
	if err := db.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		for table, order := range orders {
			rows, err := tx.QueryContext(t.Context(), `SELECT * FROM `+table+` ORDER BY `+order)
			if err != nil {
				return err
			}
			cols, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return err
			}
			for rows.Next() {
				values := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range values {
					ptrs[i] = &values[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					_ = rows.Close()
					return err
				}
				var cells []string
				for i, c := range cols {
					if c == "version" {
						continue
					}
					cells = append(cells, fmt.Sprintf("%s=%v", c, values[i]))
				}
				out[table] = append(out[table], strings.Join(cells, " "))
			}
			if err := rows.Close(); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("dump the usage tables: %v", err)
	}
	return out
}

// events writes a node's own records the way the observe writer does: the
// promoted columns come from the tags and the spend from the payload. A spend
// record is charged whole in the day its instant falls on, on zone: the
// company clock the test's publisher keeps, [santiago] where it names none.
type events struct {
	t    *testing.T
	db   *store.DB
	seq  int
	zone *time.Location
}

// day is the label of the company day at falls in on e's clock.
func (e *events) day(at time.Time) string {
	zone := e.zone
	if zone == nil {
		zone = santiago
	}
	return chargeDay(at, zone)
}

// chargeDay is the label of the day a charge at `at` counts in on zone.
func chargeDay(at time.Time, zone *time.Location) string {
	return period.At(period.Day, at, zone).Label
}

// chargedIn is a spend record's payload with its whole spend charged in day,
// as the record's one `spend_days` entry.
func chargedIn(day string, payload map[string]any) map[string]any {
	entry := map[string]any{"day": day}
	for _, k := range []string{"input_tokens", "output_tokens", "cache_read_tokens",
		"cache_write_tokens", "total_tokens"} {
		if v, ok := payload[k]; ok {
			entry[k] = v
		}
	}
	out := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		out[k] = v
	}
	out["spend_days"] = []any{entry}
	return out
}

func (e *events) add(typ string, at time.Time, agent, role string, payload map[string]any) {
	e.t.Helper()
	e.seq++
	if typ == "agent_phase_completed" || typ == "executor_collected" || typ == "auxiliary_spend" {
		if _, named := payload["spend_days"]; !named {
			payload = chargedIn(e.day(at), payload)
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatalf("encode a payload: %v", err)
	}
	tags := map[string]string{"agent_id": agent, "agent_role": role}
	if turn, ok := payload["turn_id"].(string); ok {
		tags["turn_id"] = turn
	}
	if failed, ok := payload["failed"].(bool); ok && failed {
		tags["failed"] = "true"
	}
	if err := e.db.Events().Append(e.t.Context(), store.EventRecord{
		ID: fmt.Sprintf("ev-%04d", e.seq), Type: typ, Source: role, Category: "agent",
		Time: at, Actor: role, Tags: tags, Payload: body,
	}); err != nil {
		e.t.Fatalf("append %s: %v", typ, err)
	}
}

// phase records one completed phase.
func (e *events) phase(at time.Time, agent, turn, ph, decision string, input, output int) {
	e.add("agent_phase_completed", at, agent, "Dev", map[string]any{
		"agent_id": agent, "role": "Dev", "turn_id": turn, "phase": ph,
		"model": "m-1", "provider_key": "primary", "decision": decision,
		"input_tokens": input, "output_tokens": output,
		"total_tokens": input + output, "cache_read_tokens": input / 2,
	})
}

// launch records one collected launch of the executor's run — the record an
// executor's spend is on, which names no phase of its own.
func (e *events) launch(at time.Time, agent, turn string, input, output int) {
	e.add("executor_collected", at, agent, "Dev", map[string]any{
		"agent_id": agent, "role": "Dev", "turn_id": turn, "iteration": 1,
		"launch_id": fmt.Sprintf("job-%04d", e.seq+1), "model": "m-1", "provider_key": "primary",
		"input_tokens": input, "output_tokens": output,
		"total_tokens": input + output, "cache_read_tokens": input / 2,
	})
}

// turn records a turn's two completion records, the second stating the whole
// turn as the record that ends one does (types.TurnTally): its span, whether
// it failed, and what each of its reviews decided.
func (e *events) turn(at time.Time, agent, handle, turn string, failed bool,
	duration time.Duration, reviews ...string) {

	whole := map[string]any{"duration_ms": duration.Milliseconds(), "failed": failed,
		"reviews": len(reviews)}
	sentBack, unaccepted := 0, 0
	for _, decision := range reviews {
		if decision == "self_iterate" {
			sentBack++
		}
		if decision != "done" {
			unaccepted++
		}
	}
	whole["sent_back"], whole["unaccepted"] = sentBack, unaccepted
	e.add("agent_turn_completed", at, agent, "Dev", map[string]any{
		"agent_id": agent, "role": "Dev", "turn_id": turn, "failed": failed,
	})
	e.add("turn_completed", at, agent, "Dev", map[string]any{
		"agent_id": agent, "agent_handle": handle, "role": "Dev", "turn_id": turn,
		"started_at": at.Add(-duration).UTC(), "ended_at": at.UTC(),
		"duration_ms": duration.Milliseconds(), "turn": whole,
	})
}

// turnCalling records a turn whose ending states the MCP tool calls it made
// (types.TurnTally.Tools), each given in its wire shape.
func (e *events) turnCalling(at time.Time, agent, handle, turn string, tools ...map[string]any) {
	e.add("turn_completed", at, agent, "Dev", map[string]any{
		"agent_id": agent, "agent_handle": handle, "role": "Dev", "turn_id": turn,
		"started_at": at.Add(-time.Second).UTC(), "ended_at": at.UTC(),
		"duration_ms": 1000, "turn": map[string]any{"duration_ms": 1000, "tools": tools},
	})
}

// read records one knowledge read of some pages.
func (e *events) read(at time.Time, agent, turn, via, query string, pages ...string) {
	list := make([]map[string]any, 0, len(pages))
	for i, p := range pages {
		list = append(list, map[string]any{"id": p, "rank": i + 1})
	}
	e.add("knowledge_read", at, agent, "Dev", map[string]any{
		"agent_id": agent, "agent_handle": "dev", "role": "Dev", "turn_id": turn,
		"via": via, "backend": "native", "query": query, "pages": list,
	})
}

// sortedKeys is a map's keys in order, for a stable failure message.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	})
}
