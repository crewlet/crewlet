package usage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// agentOne is a seat by a derived id, which the totals name an agent by.
const agentOne = "0f0a7c1e-1a2b-5c3d-8e4f-000000000001"

// metersRecord is node's meters for day.
func metersRecord(node, day string, m usage.Meters) usage.Record {
	return usage.Record{
		RecordEnvelope: usage.RecordEnvelope{Writer: node,
			Subject: usage.Subject{Kind: usage.KindMeters, Node: node, Day: day}},
		Meters: &m,
	}
}

// totals reads the meter totals db holds.
func totals(t *testing.T, db *store.DB) usage.Meters {
	t.Helper()
	m, err := usage.MeterTotals(t.Context(), db.Replicated())
	if err != nil {
		t.Fatalf("read the meter totals: %v", err)
	}
	return m.Meters
}

// fixedDay is a node's store whose every day derives to the one it holds.
type fixedDay struct {
	oneSeatDay
	day store.UsageDay
}

func (f fixedDay) UsageForDay(context.Context, store.UsageWindow) (store.UsageDay, error) {
	return f.day, nil
}

func (fixedDay) UsageFile(context.Context) (store.UsageFile, error) {
	return store.UsageFile{Lives: []store.UsageLife{{Key: "node-a"}}}, nil
}

// flushFixed publishes a node's day, derived as d, into a fresh estate and
// answers that estate.
func flushFixed(t *testing.T, d store.UsageDay) *store.DB {
	t.Helper()
	into := openStore(t)
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(func() time.Time { return time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC) }, nil),
		Store: fixedDay{day: d}, Log: &loopback{t: t, into: into, node: "node-a"}, Estate: into.Replicated(),
		NodeID: "node-a", Caught: caught, Generations: unseen,
		Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory, Records: intact("node-a"),
		Now: func() time.Time { return time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	return into
}

// applied reads what an estate holds of one of node-a's objects on 2026-09-23.
func applied(t *testing.T, db *store.DB, s usage.Subject) (usage.Record, bool) {
	t.Helper()
	s.Node, s.Day = "node-a", "2026-09-23"
	rec, held, err := usage.Applied(t.Context(), db.Replicated(), s)
	if err != nil {
		t.Fatalf("read %s: %v", s, err)
	}
	return rec, held
}

// A DAY'S METERS COUNT EVERY TURN, TOKEN AND TOOL CALL, seats' and people's,
// tool calls before the 512-entry cap and cache reads never added to input,
// and each agent's working time by its seat's derived id; a seat under any
// other id names no agent and refuses nothing. Mutation: count tool calls off
// the capped record, or name the seat whose id is no UUID.
func TestADaysMetersCountEveryTurnTokenAndToolCallBeforeTheCap(t *testing.T) {
	t.Parallel()
	tools := []store.UsageTool{{Server: "github", Tool: "github_get_issue", Calls: 5}}
	for i := range 600 {
		tools = append(tools, store.UsageTool{Server: "acme", Tool: fmt.Sprintf("acme_tool_%03d", i), Calls: 1})
	}
	db := flushFixed(t, store.UsageDay{
		Seats: []store.UsageSeat{
			{AgentID: agentOne, Tools: tools,
				Tokens: []store.UsageTokens{
					{Phase: "execute", Model: "m-1", Input: 1_000, Output: 100, CacheRead: 600, Total: 1_100, Calls: 2},
					{Phase: "review", Model: "m-1", Input: 500, Output: 50, CacheRead: 400, Total: 550, Calls: 1},
				},
				Turns: store.UsageTurns{Count: 2, Failed: 1, Durations: []time.Duration{1500 * time.Millisecond,
					2700 * time.Millisecond}, Busy: 4200 * time.Millisecond, Working: 9 * time.Second}},
			{AgentID: "seat-2", Tokens: []store.UsageTokens{{Phase: "execute", Model: "m-1", Input: 7, Output: 3,
				Total: 10, Calls: 1}},
				Turns: store.UsageTurns{Count: 1, Durations: []time.Duration{999 * time.Millisecond},
					Busy: 999 * time.Millisecond, Working: 5 * time.Second}},
		},
		People: []store.UsagePerson{{Handle: "founder", Role: "Founder", Tokens: []store.UsageTokens{
			{Phase: "auxiliary", Worker: "assistant_title", Model: "m-2", Input: 40, Output: 2, Total: 42, Calls: 1}}}},
	})
	if seat, _ := applied(t, db, usage.Subject{Kind: usage.KindSeat, Seat: agentOne}); len(seat.Tools) !=
		usage.ToolsPerSeatDay || seat.ToolsElided != 89 {
		t.Errorf("seat-1's day holds %d tools and elides %d, want the cap's %d and 89", len(seat.Tools),
			seat.ToolsElided, usage.ToolsPerSeatDay)
	}
	meters, held := applied(t, db, usage.Subject{Kind: usage.KindMeters})
	want := usage.Meters{AgentRuns: 3, BusyMS: 5_199, InputTokens: 1_547, OutputTokens: 155, ToolCalls: 605,
		Agents: map[string]int64{agentOne: 9_000}}
	if !held || !reflect.DeepEqual(*meters.Meters, want) {
		t.Fatalf("the day's meters are %+v (held %v), want %+v", meters.Meters, held, want)
	}

	none := flushFixed(t, store.UsageDay{Schedules: []store.UsageSchedule{{ScopeType: "role", ScopeID: "Dev",
		Name: "standup", Fires: []store.UsageFire{{At: fleettime.StoredStarted(time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC))}}}}})
	if m, held := applied(t, none, usage.Subject{Kind: usage.KindMeters}); held {
		t.Errorf("a day that counted nothing holds meters %+v", m.Meters)
	}
}

// A DAY'S METERS ARE THE SUM OF ITS ROWS AS PUBLISHED, whatever the node's log
// lost of the day: the loss stays counted and new usage is added. Mutation:
// count only what the derivation produced.
func TestADaysMetersAreTheSumOfItsRowsAfterTheLogLostSome(t *testing.T) {
	t.Parallel()
	local := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, santiago) }
	type turn struct {
		seat, handle, id string
		input            int
		at               time.Time
		took             time.Duration
	}
	t1 := turn{"seat-1", "dev", "t1", 1_000, local(9, 0), 2 * time.Minute}
	t2 := turn{"seat-2", "ops", "t2", 500, local(10, 0), time.Minute}
	t2Own := turn{"seat-1", "dev", "t2", 500, local(10, 0), time.Minute}
	for _, c := range []struct {
		name          string
		whole, kept   []turn
		runs, inputTk int64
	}{
		{"part of a seat's day", []turn{t1, t2Own}, []turn{t2Own, {"seat-3", "qa", "t3", 300, local(11, 30), 30 * time.Second}}, 3, 1_800},
		{"a whole seat's day", []turn{t1, t2}, []turn{t2, {"seat-2", "ops", "t3", 300, local(11, 30), 30 * time.Second}}, 3, 1_800},
		{"every seat's day, after an empty start", []turn{t1, t2}, []turn{{"seat-3", "qa", "t3", 300, local(11, 30), 30 * time.Second}}, 3, 1_800},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fleet := openStore(t)
			record := func(db *store.DB, turns []turn) {
				ev := &events{t: t, db: db}
				for _, tr := range turns {
					ev.launch(tr.at, tr.seat, tr.id, tr.input, tr.input/10)
					ev.turn(tr.at.Add(time.Minute), tr.seat, tr.handle, tr.id, false, tr.took, "done")
				}
			}
			before := openStore(t)
			record(before, c.whole)
			first, _ := newPublisher(t, "node-a", before, fleet, local(11, 0))
			if err := first.Flush(t.Context()); err != nil {
				t.Fatalf("flush the whole day: %v", err)
			}
			if got := totals(t, fleet); got.AgentRuns != 2 || got.InputTokens != 1_500 {
				t.Fatalf("the premise: the whole day counts %+v, want 2 runs and 1500 input tokens", got)
			}
			after := openStore(t)
			record(after, c.kept)
			restarted, log := newPublisher(t, "node-a", after, fleet, local(12, 0))
			log.seq = 1_000
			if err := restarted.Flush(t.Context()); err != nil {
				t.Fatalf("flush the short day: %v", err)
			}
			got, rows := totals(t, fleet), rowTotals(t, fleet)
			if !reflect.DeepEqual(got, rows) || got.AgentRuns != c.runs || got.InputTokens != c.inputTk {
				t.Errorf("after the loss the meters are %+v and the rows sum to %+v, want both %d runs and %d "+
					"input tokens", got, rows, c.runs, c.inputTk)
			}
		})
	}
}

// EACH NODE'S DAY IS COUNTED ONCE AND THE TOTALS ARE THEIR SUM, matching the
// seat and person rows; a quiet flush adds nothing, a later turn exactly itself.
// Mutation: apply a day's meters beside its earlier record instead of over it.
func TestEachNodesDayIsCountedOnceAndTheTotalsAreTheirSum(t *testing.T) {
	t.Parallel()
	fleet := openStore(t)
	local := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, santiago) }
	a, b := openStore(t), openStore(t)
	onA, onB := &events{t: t, db: a}, &events{t: t, db: b}
	onA.launch(local(9, 0), "seat-1", "t1", 1_000, 200)
	onA.turn(local(9, 4), "seat-1", "dev", "t1", false, 4*time.Minute, "done")
	onA.launch(local(10, 0), "seat-1", "t2", 50, 0)
	onA.turn(local(10, 1), "seat-1", "dev", "t2", true, 30*time.Second)
	onA.turnCalling(local(11, 0), "seat-1", "dev", "t3",
		map[string]any{"server": "github", "tool": "github_get_issue", "calls": 3},
		map[string]any{"server": "linear", "tool": "linear_list_issues", "calls": 1})
	onB.launch(local(9, 30), "seat-2", "t4", 500, 50)
	onB.turn(local(9, 32), "seat-2", "ops", "t4", false, 2*time.Minute, "done")

	// ONE LOG, so every record lands at a position of its own.
	pa, logA := newPublisher(t, "node-a", a, fleet, local(12, 0))
	pb, logB := newPublisher(t, "node-b", b, fleet, local(12, 0))
	logB.seq = 1_000
	for range 2 {
		for _, p := range []*usage.Publisher{pa, pb} {
			if err := p.Flush(t.Context()); err != nil {
				t.Fatalf("flush: %v", err)
			}
		}
	}
	got := totals(t, fleet)
	if got.InputTokens != 1_550 || got.OutputTokens != 250 || got.ToolCalls != 4 {
		t.Errorf("the totals are %+v, want 1550 input, 250 output and 4 tool calls, each counted once", got)
	}
	if rows := rowTotals(t, fleet); !reflect.DeepEqual(got, rows) {
		t.Errorf("the totals are %+v, and the seat and person rows the same records wrote sum to %+v", got, rows)
	}

	onA.launch(local(12, 30), "seat-1", "t5", 70, 7)
	onA.turn(local(12, 31), "seat-1", "dev", "t5", false, 10*time.Second, "done")
	later, logLater := newPublisher(t, "node-a", a, fleet, local(13, 0))
	logLater.seq = 2_000
	if logA.sent() == 0 {
		t.Fatal("node-a published nothing")
	}
	if err := later.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	after := totals(t, fleet)
	if after.AgentRuns != got.AgentRuns+1 || after.BusyMS != got.BusyMS+10_000 ||
		after.InputTokens != got.InputTokens+70 || after.OutputTokens != got.OutputTokens+7 {
		t.Errorf("one more turn moved the totals from %+v to %+v, want it counted once", got, after)
	}
}

// rowTotals sums what the day's seat and person rows hold, as the meters count
// it.
func rowTotals(t *testing.T, db *store.DB) usage.Meters {
	t.Helper()
	var m usage.Meters
	if err := db.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(),
			`SELECT agent_id, SUM(working_ms) FROM usage_turns WHERE working_ms > 0 GROUP BY agent_id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				id string
				ms int64
			)
			if err := rows.Scan(&id, &ms); err != nil {
				_ = rows.Close()
				return err
			}
			if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
				continue
			}
			if m.Agents == nil {
				m.Agents = map[string]int64{}
			}
			m.Agents[id] = ms
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, q := range []struct {
			sql  string
			dest []any
		}{
			{`SELECT COALESCE(SUM(turns), 0), COALESCE(SUM(busy_ms), 0) FROM usage_turns`,
				[]any{&m.AgentRuns, &m.BusyMS}},
			{`SELECT (SELECT COALESCE(SUM(input), 0) FROM usage_tokens) +
			         (SELECT COALESCE(SUM(input), 0) FROM usage_person_tokens),
			         (SELECT COALESCE(SUM(output), 0) FROM usage_tokens) +
			         (SELECT COALESCE(SUM(output), 0) FROM usage_person_tokens)`,
				[]any{&m.InputTokens, &m.OutputTokens}},
			{`SELECT COALESCE(SUM(calls), 0) FROM usage_tool_calls`, []any{&m.ToolCalls}},
		} {
			if err := tx.QueryRowContext(t.Context(), q.sql).Scan(q.dest...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("sum the rows: %v", err)
	}
	return m
}

// THE TOTALS OUTLIVE THE HORIZON AND NEVER FALL: the sweep leaves the meters,
// and an older record replayed after a newer one changes nothing. Mutation:
// sweep usage_meter_days, or drop the head row's guard.
func TestTheTotalsOutliveTheHorizonAndNeverFall(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	today, err := period.Parse(period.Day, "2026-09-23", nil)
	if err != nil {
		t.Fatal(err)
	}
	old := today.Shift(-usage.HorizonDays - 1).Label
	early := usage.Meters{AgentRuns: 1, BusyMS: 1_000, InputTokens: 10, OutputTokens: 1, ToolCalls: 1}
	whole := usage.Meters{AgentRuns: 4, BusyMS: 9_000, InputTokens: 400, OutputTokens: 40, ToolCalls: 12}
	for i, r := range []usage.Record{seatRecord("node-a", old, "seat-1", "m"), metersRecord("node-a", old, whole)} {
		if err := applyRecord(t.Context(), db, recordAt(t, r, uint64(i+1))); err != nil {
			t.Fatal(err)
		}
	}
	// AN OLDER RECORD OF THE SAME NODE-DAY, replayed after the newer one.
	if err := applyRecord(t.Context(), db, recordAt(t, metersRecord("node-a", old, early), 1)); err != nil {
		t.Fatal(err)
	}
	if got := totals(t, db); !reflect.DeepEqual(got, whole) {
		t.Fatalf("after an older record replayed the totals are %+v, want the newer %+v", got, whole)
	}
	other := usage.Meters{AgentRuns: 2, BusyMS: 500, InputTokens: 7, OutputTokens: 3}
	if err := applyRecord(t.Context(), db, recordAt(t, metersRecord("node-b", today.Label, other), 3)); err != nil {
		t.Fatal(err)
	}
	if d := dump(t, db); len(d["usage_turns"]) != 0 || len(d["usage_meter_days"]) != 2 {
		t.Fatalf("past the horizon the estate holds seat days %v and meter days %v, want none and both",
			d["usage_turns"], d["usage_meter_days"])
	}
	want := usage.Meters{AgentRuns: 6, BusyMS: 9_500, InputTokens: 407, OutputTokens: 43, ToolCalls: 12}
	if got := totals(t, db); !reflect.DeepEqual(got, want) {
		t.Errorf("past the horizon the totals are %+v, want %+v: the sweep lowers nothing", got, want)
	}
}

// A RESTARTED NODE NEVER PUBLISHES ITS METERS BELOW THE FLEET'S: a short
// derivation is joined figure by figure. Mutation: publish the derivation alone.
func TestARestartedNodeNeverPublishesItsMetersBelowTheFleets(t *testing.T) {
	t.Parallel()
	own := openStore(t)
	local := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, santiago) }
	held := usage.Meters{AgentRuns: 9, BusyMS: 90_000, InputTokens: 9_000, OutputTokens: 900, ToolCalls: 0}
	if err := applyRecord(t.Context(), own, recordAt(t, metersRecord("node-a", "2026-09-23", held), 1)); err != nil {
		t.Fatal(err)
	}
	ev := &events{t: t, db: own}
	ev.launch(local(9, 0), agentOne, "t1", 100, 10)
	ev.turn(local(9, 1), agentOne, "dev", "t1", false, time.Second, "done")
	ev.turnCalling(local(9, 2), agentOne, "dev", "t2",
		map[string]any{"server": "github", "tool": "github_get_issue", "calls": 2})
	p, log := newPublisher(t, "node-a", own, own, local(12, 0))
	log.seq = 10
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	want := held
	want.ToolCalls = 2
	want.Agents = map[string]int64{agentOne: 2_000}
	if got := totals(t, own); !reflect.DeepEqual(got, want) {
		t.Errorf("after a short derivation the totals are %+v, want the fleet's %+v raised by the new calls", got,
			want)
	}
}

// A METERS RECORD IS ONE A BUILD WITHOUT THE KIND RETAINS: it names its kind,
// with an identity below its node and day, while a seat's day names neither.
// Mutation: give the meters subject no segment below the day.
func TestAMetersRecordIsOneABuildWithoutTheKindRetains(t *testing.T) {
	t.Parallel()
	counted := metersRecord("node-a", "2026-09-23", usage.Meters{AgentRuns: 1})
	if got, want := needsOf(t, counted), []string{"Record.Meters", "Subject.Kind meters"}; !slices.Equal(got, want) {
		t.Errorf("a meters record names %q, want %q", got, want)
	}
	worked := metersRecord("node-a", "2026-09-23", usage.Meters{AgentRuns: 1,
		Agents: map[string]int64{agentOne: 1_000}})
	if got, want := needsOf(t, worked), []string{"Meters.Agents", "Record.Meters",
		"Subject.Kind meters"}; !slices.Equal(got, want) {
		t.Errorf("a meters record naming its agents' working time names %q, want %q", got, want)
	}
	env, err := usage.DecodeEnvelope(mustEncode(t, counted))
	if err != nil {
		t.Fatal(err)
	}
	prefix := coord.DocumentKey("node-a", "2026-09-23") + coord.KeySeparator
	if !strings.HasPrefix(env.SubjectID, prefix) || len(env.SubjectID) == len(prefix) {
		t.Errorf("a meters record states identity %q, want one below %q", env.SubjectID, prefix)
	}
	if got := needsOf(t, seatRecord("node-a", "2026-09-23", "seat-1", "m")); len(got) != 0 {
		t.Errorf("a seat's day names %q, want nothing", got)
	}
}
