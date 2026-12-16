package tokens_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/tokens"
)

func rec(role, phase, model, turn, at string, in, out int) tokens.Record {
	return tokens.Record{
		EventID: at + role + phase, Timestamp: at,
		AgentRole: role, AgentID: "id-" + role,
		Phase: phase, Model: model, TurnID: turn,
		InputTokens: in, OutputTokens: out, TotalTokens: in + out, Calls: 1,
	}
}

func TestOneTurnFoldsIntoEveryDimension(t *testing.T) {
	t.Parallel()
	got := tokens.Aggregate([]tokens.Record{
		rec("CEO", "subagent", "sonnet", "t1", "2026-06-14T12:00:00Z", 60, 20),
		rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:05Z", 90, 30),
		rec("CEO", "review", "haiku", "t1", "2026-06-14T12:00:09Z", 40, 10),
	}, tokens.Options{Seats: tokens.Seats{"id-CEO": {Handle: "ceo", Name: "CEO"}}, Since: since, Until: until})

	if got.Totals.TotalTokens != 250 || got.Totals.Calls != 3 {
		t.Errorf("totals = %+v", got.Totals)
	}
	if len(got.ByPhase) != 3 || got.ByPhase[0].Phase != "execute" {
		t.Errorf("by_phase = %+v, want biggest first", got.ByPhase)
	}
	if len(got.ByModel) != 2 || got.ByModel[0].Model != "sonnet" {
		t.Errorf("by_model = %+v", got.ByModel)
	}
	if len(got.ByAgent) != 1 || got.ByAgent[0].Handle != "ceo" {
		t.Errorf("by_agent = %+v", got.ByAgent)
	}
	if n := got.ByAgent[0].ByPhase["subagent"].TotalTokens; n != 80 {
		t.Errorf("the agent's subagent bucket = %d, want 80", n)
	}
	if len(got.ByTurn) != 1 {
		t.Fatalf("by_turn = %+v", got.ByTurn)
	}
	turn := got.ByTurn[0]
	if turn.StartedAt != "2026-06-14T12:00:00Z" || turn.EndedAt != "2026-06-14T12:00:09Z" {
		t.Errorf("turn bounds = %s..%s, want the earliest and latest phase",
			turn.StartedAt, turn.EndedAt)
	}
	if got.AggregatedThrough != "2026-06-14T12:00:09Z" {
		t.Errorf("aggregated_through = %q, want the latest record", got.AggregatedThrough)
	}
}

func TestOrderOfArrivalDoesNotChangeTheAnswer(t *testing.T) {
	t.Parallel()
	// Every figure is a sum, a min or a max, and a turn's work key and role are
	// one value on every record of the run that names them, so the same
	// records handed over in any order fold to the same rollup — and a figure
	// or a name that depended on the order would move when nothing it counts
	// had. Each turn here has a record naming neither its work key nor (t2) its
	// role, handed over first one way and last the other, which is what tells
	// a field filled from whichever record carries it from one taken off the
	// first. The chart here holds each seat's handle and no name, so a turn's
	// role is the name its records carry rather than the chart's.
	//
	// Mutation: take a turn's work key, or its role, from its first record
	// only, and the forward order lists t1 with no key and t2 as "unknown".
	keyless := rec("CEO", "subagent", "sonnet", "t1", "2026-06-14T12:00:00Z", 60, 20)
	keyed := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:05Z", 90, 30)
	keyed.WorkKey = "wk-1"
	roleless := rec("", "review", "haiku", "t2", "2026-06-14T12:00:06Z", 4, 1)
	roleless.AgentID = "id-CTO"
	cto := rec("CTO", "subagent", "haiku", "t2", "2026-06-14T12:00:07Z", 10, 5)
	cto.WorkKey = "wk-2"
	forward := []tokens.Record{keyless, keyed, roleless, cto}
	backward := []tokens.Record{cto, roleless, keyed, keyless}
	opts := tokens.Options{Seats: tokens.Seats{"id-CEO": {Handle: "ceo"}, "id-CTO": {Handle: "cto"}}}

	want := map[string]tokens.TurnRow{
		"t1": {WorkKey: "wk-1", Role: "CEO", Handle: "ceo"},
		"t2": {WorkKey: "wk-2", Role: "CTO", Handle: "cto"},
	}
	var answers [2][]byte
	for i, records := range [][]tokens.Record{forward, backward} {
		got := tokens.Aggregate(records, opts)
		if len(got.ByTurn) != len(want) {
			t.Fatalf("order %d: by_turn = %+v, want one row per run", i, got.ByTurn)
		}
		for _, turn := range got.ByTurn {
			w := want[turn.TurnID]
			if turn.WorkKey != w.WorkKey || turn.Role != w.Role || turn.Handle != w.Handle {
				t.Errorf("order %d: turn %s is %s/%s/%s, want %s/%s/%s from whichever "+
					"of its records names them", i, turn.TurnID, turn.WorkKey, turn.Role,
					turn.Handle, w.WorkKey, w.Role, w.Handle)
			}
		}
		answers[i], _ = json.Marshal(got)
	}
	if string(answers[0]) != string(answers[1]) {
		t.Errorf("the rollup depends on arrival order:\n%s\n%s", answers[0], answers[1])
	}
}

func TestTiesBreakOnANameRatherThanOnMapOrder(t *testing.T) {
	t.Parallel()
	// Go randomises map iteration, so rows with equal tokens would order
	// differently on every call — which makes a diff of two captures
	// unreadable and a golden test impossible.
	records := []tokens.Record{
		rec("A", "subagent", "m", "t1", "2026-06-14T12:00:00Z", 5, 5),
		rec("B", "execute", "m", "t2", "2026-06-14T12:00:00Z", 5, 5),
		rec("C", "review", "m", "t3", "2026-06-14T12:00:00Z", 5, 5),
	}
	first, _ := json.Marshal(tokens.Aggregate(records, tokens.Options{}))
	for range 20 {
		next, _ := json.Marshal(tokens.Aggregate(records, tokens.Options{}))
		if string(next) != string(first) {
			t.Fatalf("unstable ordering:\n%s\n%s", first, next)
		}
	}
}

// A SEAT IS PRINTED AS THE CHART CALLS IT NOW. Its records carry the name it
// had when each phase ran, so a rename is a row whose phases disagree about
// what it is called; the chart settles it, and without the chart the NEWEST
// record does, whatever order the records arrived in.
func TestASeatIsNamedAsItIsNowNotAsItsRecordsWere(t *testing.T) {
	t.Parallel()
	before := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:00Z", 10, 0)
	after := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:05:00Z", 10, 0)
	after.AgentRole = "Chief Executive"
	after.EventID = "renamed"

	for _, records := range [][]tokens.Record{{before, after}, {after, before}} {
		got := tokens.Aggregate(records, tokens.Options{})
		if len(got.ByAgent) != 1 || got.ByAgent[0].Role != "Chief Executive" {
			t.Errorf("by_agent = %+v, want one row under the newest name", got.ByAgent)
		}
		if got.ByTurn[0].Role != "Chief Executive" {
			t.Errorf("by_turn = %+v, want the newest name", got.ByTurn)
		}
	}

	got := tokens.Aggregate([]tokens.Record{before, after},
		tokens.Options{Seats: tokens.Seats{"id-CEO": {Handle: "boss", Name: "Founder"}}})
	if got.ByAgent[0].Role != "Founder" || got.ByAgent[0].Handle != "boss" ||
		got.ByTurn[0].Role != "Founder" || got.ByTurn[0].Handle != "boss" {
		t.Errorf("by_agent = %+v, by_turn = %+v, want the chart's name and handle",
			got.ByAgent, got.ByTurn)
	}
}

func TestAWorkerCountsOnlyOnItsOwnPhase(t *testing.T) {
	t.Parallel()
	// Worker is set only on an auxiliary phase. Keying on a non-empty
	// worker alone would fold a stray value on some other phase into a
	// worker's total, which reads as an auxiliary worker spending tokens it
	// never spent.
	aux := rec("CEO", "auxiliary", "haiku", "t1", "2026-06-14T12:00:00Z", 10, 5)
	aux.Worker = "wake_triage"
	stray := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:01Z", 100, 50)
	stray.Worker = "wake_triage"

	got := tokens.Aggregate([]tokens.Record{aux, stray}, tokens.Options{})
	if len(got.ByWorker) != 1 {
		t.Fatalf("by_worker = %+v", got.ByWorker)
	}
	if got.ByWorker[0].TotalTokens != 15 {
		t.Errorf("worker total = %d, want only the auxiliary phase",
			got.ByWorker[0].TotalTokens)
	}
}

func TestARecordWithNoTurnStillCountsTowardEverythingElse(t *testing.T) {
	t.Parallel()
	// It is real spend. Dropping it would understate the totals; inventing
	// a turn key for it would make one row per phase in the turn table.
	got := tokens.Aggregate([]tokens.Record{
		rec("CEO", "subagent", "sonnet", "", "2026-06-14T12:00:00Z", 60, 20),
	}, tokens.Options{})

	if got.Totals.TotalTokens != 80 {
		t.Errorf("totals = %+v", got.Totals)
	}
	if len(got.ByTurn) != 0 {
		t.Errorf("by_turn = %+v, want nothing attributable", got.ByTurn)
	}
}

func TestAnUnnamedDimensionBecomesUnknownRatherThanBlank(t *testing.T) {
	t.Parallel()
	// A blank key renders as a row a reader cannot tell from a rendering
	// bug, and dropping the record would lose real spend from the totals.
	got := tokens.Aggregate([]tokens.Record{
		{Timestamp: "2026-06-14T12:00:00Z", TotalTokens: 5, InputTokens: 5},
	}, tokens.Options{})

	if len(got.ByPhase) != 1 || got.ByPhase[0].Phase != "unknown" {
		t.Errorf("by_phase = %+v", got.ByPhase)
	}
	if len(got.ByModel) != 1 || got.ByModel[0].Model != "unknown" {
		t.Errorf("by_model = %+v", got.ByModel)
	}
	if got.Totals.TotalTokens != 5 {
		t.Errorf("the record was dropped from the totals: %+v", got.Totals)
	}
}

func TestTurnsAreNewestFirstAndCapped(t *testing.T) {
	t.Parallel()
	// The table is a TAIL of recent activity. Ordering by size would pin
	// one expensive turn to the top for as long as it stayed in the window.
	var records []tokens.Record
	for i, at := range []string{
		"2026-06-14T12:00:01Z", "2026-06-14T12:00:02Z", "2026-06-14T12:00:03Z",
	} {
		records = append(records, rec("CEO", "subagent", "m", string(rune('a'+i)), at, 100-i*10, 0))
	}
	got := tokens.Aggregate(records, tokens.Options{RecentTurns: 2})
	if len(got.ByTurn) != 2 {
		t.Fatalf("by_turn = %d rows, want the cap", len(got.ByTurn))
	}
	if got.ByTurn[0].EndedAt != "2026-06-14T12:00:03Z" {
		t.Errorf("first turn ended %s, want the newest", got.ByTurn[0].EndedAt)
	}
}

// TestTurnOrderIsByInstantNotByBytes is the case whole seconds cannot express.
//
// RFC3339Nano TRIMS trailing zeros, so a stamp that lands on a round second
// carries no fractional part and ends in 'Z' (0x5A), where every fractional
// stamp in that same second ends in a digit after a '.' (0x2E). Compared as
// bytes, ...:05Z therefore sorts AFTER ...:05.9Z — so the newest-first table
// led with a turn that ended 900ms earlier, and the cap then dropped the
// genuinely newest one.
//
// The three turns below are one second apart in instants but reversed under a
// byte compare, which is what makes this fail on the old comparison rather
// than merely pass on the new one.
func TestTurnOrderIsByInstantNotByBytes(t *testing.T) {
	t.Parallel()
	var records []tokens.Record
	for i, at := range []string{
		"2026-06-14T12:00:05.9Z", // the newest instant, the lowest bytes
		"2026-06-14T12:00:05.5Z",
		"2026-06-14T12:00:05Z", // the oldest instant, the highest bytes
	} {
		records = append(records, rec("CEO", "subagent", "m", string(rune('a'+i)), at, 10, 0))
	}

	got := tokens.Aggregate(records, tokens.Options{RecentTurns: 3})
	want := []string{
		"2026-06-14T12:00:05.9Z", "2026-06-14T12:00:05.5Z", "2026-06-14T12:00:05Z",
	}
	for i, w := range want {
		if got.ByTurn[i].EndedAt != w {
			t.Errorf("by_turn[%d] ended %s, want %s — ordered by bytes, not by instant",
				i, got.ByTurn[i].EndedAt, w)
		}
	}

	// And the cap keeps the newest, which is the consequence an operator
	// sees: the row they came to the panel for is the one that fell off.
	capped := tokens.Aggregate(records, tokens.Options{RecentTurns: 1})
	if len(capped.ByTurn) != 1 || capped.ByTurn[0].EndedAt != want[0] {
		t.Errorf("the cap kept %+v, want only the newest (%s)", capped.ByTurn, want[0])
	}

	// The watermark is the same comparison, one call site over.
	if got.AggregatedThrough != want[0] {
		t.Errorf("aggregated_through = %s, want the newest instant %s",
			got.AggregatedThrough, want[0])
	}
}

// The window every case here reports, fixed so a rollup's label is a value a
// test can compare rather than whatever the clock said.
var (
	since = time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)
	until = time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
)

func TestAnEmptyRollupMarshalsToArraysNotNulls(t *testing.T) {
	t.Parallel()
	// The client does `d.by_phase.length`, so a null throws in the browser
	// rather than rendering an empty table.
	raw, err := json.Marshal(tokens.Aggregate(nil, tokens.Options{Since: since, Until: until}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"by_phase", "by_model", "by_provider", "by_worker", "by_agent"} {
		if _, ok := body[key].([]any); !ok {
			t.Errorf("%s marshalled as %T, want an array", key, body[key])
		}
	}
	// THE TURN TAIL IS ABSENT OR A LIST, never null: a named window has
	// none to carry, and the client reads `by_turn ?? []`.
	if v, ok := body["by_turn"]; ok {
		if _, list := v.([]any); !list {
			t.Errorf("by_turn marshalled as %T, want an array or nothing", v)
		}
	}
	// THE WINDOW IS TWO INSTANTS, so an empty rollup still says what it is
	// empty OF — a figure with no window beside it is unreadable, and "0
	// days" was what the day count could say about a window that ended
	// yesterday.
	if body["since"] != "2026-06-14T00:00:00Z" || body["until"] != "2026-06-15T00:00:00Z" {
		t.Errorf("window = %v .. %v", body["since"], body["until"])
	}
}

func TestTheWireKeysAreTheOnesTheClientReads(t *testing.T) {
	t.Parallel()
	// The dashboard is the compatibility reference.
	// These are the exact keys views/spend.js and store.js index by name —
	// a renamed field here is a blank panel there, with no error anywhere.
	raw, _ := json.Marshal(tokens.Aggregate([]tokens.Record{
		rec("CEO", "subagent", "sonnet", "t1", "2026-06-14T12:00:00Z", 60, 20),
	}, tokens.Options{Seats: tokens.Seats{"id-CEO": {Handle: "ceo", Name: "CEO"}}, Since: since, Until: until}))

	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{
		"since", "until", "totals", "by_phase", "by_model", "by_provider",
		"by_worker", "by_agent", "by_turn", "aggregated_through",
	} {
		if _, ok := body[key]; !ok {
			t.Errorf("the rollup has no %q", key)
		}
	}
	totals, _ := body["totals"].(map[string]any)
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens", "calls"} {
		if _, ok := totals[key]; !ok {
			t.Errorf("totals has no %q", key)
		}
	}
	// The bucket is SPREAD into each row, not nested under a key.
	phase, _ := body["by_phase"].([]any)
	row, _ := phase[0].(map[string]any)
	for _, key := range []string{"phase", "total_tokens", "calls"} {
		if _, ok := row[key]; !ok {
			t.Errorf("a by_phase row has no %q: %v", key, row)
		}
	}
	agent, _ := body["by_agent"].([]any)
	arow, _ := agent[0].(map[string]any)
	// by_phase on an agent is a MAP, indexed per matrix cell.
	if _, ok := arow["by_phase"].(map[string]any); !ok {
		t.Errorf("an agent's by_phase is %T, want an object the client can "+
			"index by phase name", arow["by_phase"])
	}
	for _, key := range []string{"role", "handle", "agent_id"} {
		if _, ok := arow[key]; !ok {
			t.Errorf("a by_agent row has no %q", key)
		}
	}
}

// A WHOLE-SECOND STAMP IS NOT "AFTER" A FRACTIONAL ONE IN THE SAME SECOND.
//
// These stamps are RFC3339Nano, which TRIMS trailing zeros — so a whole
// second has no fractional part and its 'Z' (0x5A) sorts after the '.'
// (0x2E) of every fractional stamp in that second. Compared as bytes,
// 03:04:05Z ordered after 03:04:05.9Z, which is backwards. The comparison's
// own comment asserted the opposite premise and used it to justify never
// parsing.
func TestTheWatermarkOrdersByInstantNotByBytes(t *testing.T) {
	t.Parallel()
	const (
		fractional = "2026-01-02T03:04:05.9Z"
		wholeSec   = "2026-01-02T03:04:05Z"
	)
	// The byte comparison this replaces would put the whole second last.
	if wholeSec <= fractional {
		t.Fatal("the fixture no longer reproduces the byte ordering")
	}

	got := tokens.Aggregate([]tokens.Record{
		{EventID: "a", Timestamp: wholeSec, TurnID: "t1", TotalTokens: 1},
		{EventID: "b", Timestamp: fractional, TurnID: "t1", TotalTokens: 1},
	}, tokens.Options{})

	if got.AggregatedThrough != fractional {
		t.Errorf("AggregatedThrough = %q, want the later instant %q",
			got.AggregatedThrough, fractional)
	}
	if len(got.ByTurn) != 1 {
		t.Fatalf("turns = %d, want 1", len(got.ByTurn))
	}
	turn := got.ByTurn[0]
	if turn.StartedAt != wholeSec {
		t.Errorf("StartedAt = %q, want the earlier instant %q", turn.StartedAt, wholeSec)
	}
	if turn.EndedAt != fractional {
		t.Errorf("EndedAt = %q, want the later instant %q", turn.EndedAt, fractional)
	}
}

// THE WATERMARK IS A RECORD'S OWN STAMP, past the window's end included.
//
// A node whose clock runs fast stamps its spend ahead of the window the live
// projection cuts, and the projection holds that record a day from its arrival.
// The watermark reports the stamp the record carries rather than the window's
// end, because that is what says a node's clock is wrong — and the turn bounds
// beside it carry the same stamp regardless.
//
// Mutation: cut the watermark to Options.Until, and it reads the window's end.
func TestTheWatermarkIsTheRecordsStampEvenPastTheWindow(t *testing.T) {
	t.Parallel()
	const ahead = "2099-01-01T00:00:00Z"
	got := tokens.Aggregate([]tokens.Record{
		rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:00Z", 10, 0),
		rec("CEO", "execute", "sonnet", "t2", ahead, 10, 0),
	}, tokens.Options{Since: since, Until: until})

	if got.Until != until.Format(time.RFC3339) {
		t.Fatalf("until = %s, want the window the caller cut, %s", got.Until, until)
	}
	if got.AggregatedThrough != ahead {
		t.Errorf("aggregated_through = %s, want the stamp the newest record carries, %s",
			got.AggregatedThrough, ahead)
	}
	if got.ByTurn[0].EndedAt != ahead {
		t.Errorf("by_turn[0] ended %s, want the same stamp %s", got.ByTurn[0].EndedAt, ahead)
	}
}

// AND ORDINARY STAMPS STILL ORDER, so the fix is a correction rather than a
// change of basis.
func TestOrdinaryStampsStillOrder(t *testing.T) {
	t.Parallel()
	got := tokens.Aggregate([]tokens.Record{
		{EventID: "a", Timestamp: "2026-01-02T03:04:05Z", TurnID: "t1"},
		{EventID: "b", Timestamp: "2026-01-02T09:00:00Z", TurnID: "t1"},
	}, tokens.Options{})
	if got.AggregatedThrough != "2026-01-02T09:00:00Z" {
		t.Errorf("AggregatedThrough = %q", got.AggregatedThrough)
	}
	if got.ByTurn[0].StartedAt != "2026-01-02T03:04:05Z" {
		t.Errorf("StartedAt = %q", got.ByTurn[0].StartedAt)
	}
}

// TWO RUNS OF ONE TRIGGER ARE TWO COST ROWS, EACH LINKABLE TO THE OTHER.
//
// A turn id names one RUN (ADR-0017), so a trigger that fails without
// reaching outside the engine and is redelivered spends twice — and each
// attempt really did spend what it spent, so folding them into one row would
// charge a turn with another's tokens. What the rows need instead is the work
// key, which is the only thing that says they are attempts at one trigger:
// without it an expensive-looking pair reads as the company having paid for
// the work twice.
func TestTwoRunsOfOneTriggerAreTwoLinkableRows(t *testing.T) {
	t.Parallel()
	first := rec("CEO", "execute", "sonnet", "run-1", "2026-06-14T12:00:00Z", 10, 0)
	first.WorkKey = "wk-1"
	second := rec("CEO", "execute", "sonnet", "run-2", "2026-06-14T12:02:00Z", 300, 27)
	second.WorkKey = "wk-1"

	got := tokens.Aggregate([]tokens.Record{first, second},
		tokens.Options{Seats: tokens.Seats{"id-CEO": {Handle: "ceo", Name: "CEO"}}, Since: since, Until: until})

	if len(got.ByTurn) != 2 {
		t.Fatalf("by_turn = %d rows, want one per run: %+v", len(got.ByTurn), got.ByTurn)
	}
	byID := map[string]tokens.TurnRow{}
	for _, row := range got.ByTurn {
		byID[row.TurnID] = row
	}
	if byID["run-1"].TotalTokens != 10 || byID["run-2"].TotalTokens != 327 {
		t.Errorf("run-1 = %d, run-2 = %d — a sum across attempts charges one "+
			"turn with another's spend",
			byID["run-1"].TotalTokens, byID["run-2"].TotalTokens)
	}
	if byID["run-1"].WorkKey != "wk-1" || byID["run-2"].WorkKey != "wk-1" {
		t.Errorf("work keys = %q and %q, want both to name the one trigger",
			byID["run-1"].WorkKey, byID["run-2"].WorkKey)
	}
}

// THE CACHE'S SHARE IS SUMMED INTO EVERY BUCKET, as a breakdown of the input
// rather than an addition to it: input_tokens already counts the cached prefix,
// so a bucket whose total grew by its cache reads would bill that prefix twice.
func TestTheRollupSumsCacheTokens(t *testing.T) {
	t.Parallel()
	first := rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:00Z", 1000, 40)
	first.CacheReadTokens, first.CacheWriteTokens = 800, 150
	second := rec("CEO", "review", "sonnet", "t1", "2026-06-14T12:00:05Z", 600, 20)
	second.CacheReadTokens = 500
	got := tokens.Aggregate([]tokens.Record{first, second},
		tokens.Options{Since: since, Until: until})

	for name, b := range map[string]tokens.Bucket{
		"totals": got.Totals, "the model": got.ByModel[0].Bucket,
		"the agent": got.ByAgent[0].Bucket, "the turn": got.ByTurn[0].Bucket,
	} {
		if b.CacheReadTokens != 1300 || b.CacheWriteTokens != 150 {
			t.Errorf("%s: cache = %d read / %d write, want 1300 / 150", name, b.CacheReadTokens, b.CacheWriteTokens)
		}
		if b.InputTokens != 1600 || b.TotalTokens != 1660 {
			t.Errorf("%s: input %d total %d — the cache must not be added to either", name, b.InputTokens, b.TotalTokens)
		}
	}
	raw, _ := json.Marshal(got.Totals)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if body["cache_read_tokens"] != float64(1300) || body["cache_write_tokens"] != float64(150) {
		t.Errorf("the wire totals carry %v / %v", body["cache_read_tokens"], body["cache_write_tokens"])
	}
}

// THE LIVE ROLLUP NARROWED TO ONE SEAT ECHOES IT BY ID, with the handle the
// chart gives it now — the named windows' rule, so a screen moving across the
// live edge keeps its link — and a whole-company rollup names no seat at all.
func TestANarrowedLiveRollupNamesItsSeatByIDAndItsHandleNow(t *testing.T) {
	t.Parallel()
	seats := tokens.Seats{"id-CEO": {Handle: "boss", Name: "Founder"}}
	got := tokens.Aggregate([]tokens.Record{
		rec("CEO", "execute", "sonnet", "t1", "2026-06-14T12:00:00Z", 60, 20),
	}, tokens.Options{Seats: seats, AgentID: "id-CEO", Since: since, Until: until})
	if got.AgentID != "id-CEO" || got.Seat != "boss" {
		t.Errorf("narrowed to %q / %q, want the id and the chart's handle", got.AgentID, got.Seat)
	}
	whole := tokens.Aggregate(nil, tokens.Options{Seats: seats, Since: since, Until: until})
	raw, _ := json.Marshal(whole)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	for _, absent := range []string{"agent_id", "seat"} {
		if _, ok := body[absent]; ok {
			t.Errorf("the whole company's rollup carries %q", absent)
		}
	}
}

// A PHASE RECORD'S CALLS ARE THE PROVIDER CALLS IT COVERS, and an executor's
// covers none. Every executor is its harness's own run: the engine's record
// of the phase states the run as one round, and counting that round put a
// call nobody made on every turn beside the run's own — so the run's calls
// are counted on each launch's own record ([tokens.LaunchCalls]), never here.
//
// Mutation: count the executor's round, and this goes red.
func TestAPhaseRecordCountsTheProviderCallsItCovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   tokens.PhaseCounts
		want int
	}{
		{"a phase's timed rounds", tokens.PhaseCounts{Phase: "review", Rounds: 3, RoundsUsed: 4}, 3},
		{"rounds counted but not listed", tokens.PhaseCounts{Phase: "onboarding", RoundsUsed: 5}, 5},
		{"a phase that reported nothing of its rounds", tokens.PhaseCounts{Phase: "review"}, 1},
		{"an executor's collected run", tokens.PhaseCounts{Phase: "execute", Rounds: 1, RoundsUsed: 1}, 0},
		{"an executor whose launch was refused", tokens.PhaseCounts{Phase: "execute"}, 0},
	} {
		if got := tokens.PhaseCalls(tc.in); got != tc.want {
			t.Errorf("%s: PhaseCalls(%+v) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

// A LAUNCH'S CALLS ARE ITS HARNESS'S OWN TURNS, as the harness reported them, and one
// where it reported none — the run the engine asked for, the most it can say.
// A negative count is none reported: the collection reads a run's printed
// usage that way, and a launch must never count calls taken off.
//
// Mutation: count a launch as one whatever its harness reported, or take a
// negative count as given, and this goes red.
func TestALaunchCountsItsHarnessOwnTurns(t *testing.T) {
	t.Parallel()
	for turns, want := range map[int]int{17: 17, 1: 1, 0: 1, -3: 1} {
		if got := tokens.LaunchCalls(turns); got != want {
			t.Errorf("LaunchCalls(%d) = %d, want %d", turns, got, want)
		}
	}
}

// THE RULES NAME PHASES BY THE EVENT CATALOGUE'S WORDS, spelled here so this
// package stays a leaf — so a renamed phase would silently fall to the
// default, and a launch filed under a word the catalogue no longer has would
// be drawn as a newer peer's phase. Held: the executor's record is the
// catalogue's own `execute`, and the word a launch is filed under is that one.
func TestPhaseCallsNamesTheCataloguesPhases(t *testing.T) {
	t.Parallel()
	if got := tokens.PhaseCalls(tokens.PhaseCounts{Phase: string(types.PhaseExecute), Rounds: 1}); got != 0 {
		t.Errorf("the catalogue's executor phase counts %d calls, want none", got)
	}
	if tokens.PhaseExecute != string(types.PhaseExecute) {
		t.Errorf("a launch is filed under %q, the catalogue's executor phase is %q",
			tokens.PhaseExecute, types.PhaseExecute)
	}
}
