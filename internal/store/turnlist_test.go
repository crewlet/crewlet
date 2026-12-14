package store_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// seedTurn writes one turn's worth of events: two phases and a completion.
func seedTurn(t *testing.T, log *store.EventLog, id string, at time.Time,
	role string, mutate func(*store.EventRecord, int)) {

	t.Helper()
	for i := range 2 {
		rec := store.EventRecord{
			ID:       fmt.Sprintf("%s-p%d", id, i),
			Type:     "agent_phase_completed",
			Time:     at.Add(time.Duration(i) * time.Second),
			Category: "lifecycle", Actor: role,
			// THE TAGS, not the actor: `agent_role` is a PROMOTED
			// column written from the tag map, which is where a real
			// phase record carries it.
			Tags: map[string]string{
				"turn_id": id, "trigger": "chat", "agent_role": role,
				"agent_id": "id-" + role,
			},
		}
		if mutate != nil {
			mutate(&rec, i)
		}
		if err := log.Append(t.Context(), rec); err != nil {
			t.Fatalf("append %s: %v", rec.ID, err)
		}
	}
	payload, err := json.Marshal(map[string]any{
		"turn_id": id, "duration_ms": 4200, "plan_summary": "did the thing",
		"work_item": map[string]string{
			"backend": "native", "id": "task-1", "key": "ENG-1", "project": "ENG",
		},
		"work_item_basis": "trigger",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: id + "-done", Type: "turn_completed", Time: at.Add(3 * time.Second),
		Category: "lifecycle", Actor: role,
		Tags:    map[string]string{"turn_id": id},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append the completion: %v", err)
	}
}

// THERE WAS NO LIST OF TURNS ANYWHERE, and a turn is the unit of work this
// engine does.
//
// The dashboard faked one by paging the raw event feed sixty-one times and
// folding the rows in the browser — slow, capped at whatever the caller gave
// up on, and wrong at the page boundary, where a turn straddling two pages
// appeared twice. Every aggregate here is a promoted COLUMN (migration 0015),
// so one row per turn is a group-by over narrow values rather than a fold over
// documents.
func TestTurnsFoldOneRowPerTurn(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "t-1", base, "PM", nil)
	seedTurn(t, log, "t-2", base.Add(time.Minute), "Dev", nil)

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("%d turns from six events, want 2: %+v", len(got), got)
	}
	// NEWEST FIRST, ordered on the turn's START rather than on any one
	// event: a turn that ran for an hour began before one that started
	// after it finished.
	if got[0].TurnID != "t-2" {
		t.Errorf("the first turn is %s, want the newer one", got[0].TurnID)
	}
	one := got[1]
	switch {
	case one.Phases != 2:
		t.Errorf("t-1 has %d phases, want 2", one.Phases)
	case !one.Complete:
		t.Error("t-1 has a completion record and reports itself incomplete")
	case one.DurationMS != 4200:
		t.Errorf("t-1's duration is %d, want the turn's own measurement",
			one.DurationMS)
	case one.Summary != "did the thing":
		t.Errorf("t-1's summary is %q", one.Summary)
	case one.WorkItem == nil || *one.WorkItem != (types.WorkItem{
		Backend: types.WorkWorklet, ID: "task-1", Key: "ENG-1", Project: "ENG"}):
		t.Errorf("t-1's work item is %+v, want the completion's", one.WorkItem)
	case one.Trigger != "chat":
		t.Errorf("t-1's trigger is %q, want the phase records' own", one.Trigger)
	case one.AgentRole != "PM":
		t.Errorf("t-1's seat is %q", one.AgentRole)
	}
	// THE SPAN IS THE EVENTS', which is a different fact from the
	// duration: the span covers the reflection pass that publishes after
	// the turn ends, and the duration is what the turn itself measured.
	if !one.EndedAt.After(one.StartedAt) {
		t.Errorf("t-1's span is %s..%s", one.StartedAt, one.EndedAt)
	}
}

// A TURN WITH NO COMPLETION IS INCOMPLETE, not a turn with a duration of zero.
// It is either still running or died mid-flight, and a zero duration beside a
// `complete: true` would say it finished instantly.
func TestATurnWithNoCompletionSaysSo(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "live-p0", Type: "agent_phase_completed",
		Time: time.Now().UTC().Add(-time.Minute), Category: "lifecycle",
		Actor: "PM",
		Tags:  map[string]string{"turn_id": "live", "agent_role": "PM"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("%d turns, want the running one", len(got))
	}
	if got[0].Complete {
		t.Error("a turn with no completion record reports itself complete")
	}
	if got[0].DurationMS != 0 {
		t.Errorf("duration = %d on a turn that has not ended", got[0].DurationMS)
	}
}

// THE AGGREGATES ARE OVER COLUMNS, and the tokens are the turn's whole spend.
func TestATurnSumsItsTokensAndNamesEveryModel(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "t-1", base, "PM", func(rec *store.EventRecord, i int) {
		payload, err := json.Marshal(map[string]any{
			"turn_id":       "t-1",
			"model":         []string{"claude-opus-5", "claude-haiku-4-5"}[i],
			"input_tokens":  100 * (i + 1),
			"output_tokens": 10 * (i + 1),
			"total_tokens":  110 * (i + 1),
			"iteration":     i + 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec.Payload = payload
	})

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	one := got[0]
	switch {
	case one.TotalTokens != 330:
		t.Errorf("total tokens = %d, want 110 + 220", one.TotalTokens)
	case one.InputTokens != 300:
		t.Errorf("input tokens = %d", one.InputTokens)
	case one.Iterations != 2:
		t.Errorf("iterations = %d, want the highest iteration any phase reached — "+
			"self-iterate rounds, not a phase's tool rounds", one.Iterations)
	}
	// EVERY MODEL AND NOTHING ELSE, because a turn routinely uses two — a
	// cheap one for the extension judge and the seat's own for the work —
	// and naming one makes a cost reader attribute the whole turn to it.
	//
	// THE WHOLE LIST, not `Contains` over it: `model` is NOT NULL with an
	// empty default and only a phase record carries one, so the turn's own
	// `turn_completed` row folded into the join as a nameless element and
	// every `Contains` assertion passed straight over it.
	want := []string{"claude-haiku-4-5", "claude-opus-5"}
	named := splitModels(one.Models)
	slices.Sort(named)
	if !slices.Equal(named, want) {
		t.Errorf("models = %q, which splits to %q, want exactly %q",
			one.Models, named, want)
	}
}

// ONE SEAT, ONE MODEL, OR THE FAILURES — the three narrowings, each a question
// an operator actually asks of a list of turns.
func TestTheTurnListNarrowsBySeatModelAndFailure(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "t-pm", base, "PM", func(rec *store.EventRecord, _ int) {
		payload, _ := json.Marshal(map[string]any{
			"turn_id": "t-pm", "model": "claude-opus-5",
		})
		rec.Payload = payload
	})
	seedTurn(t, log, "t-dev", base.Add(time.Minute), "Dev", func(rec *store.EventRecord, i int) {
		payload, _ := json.Marshal(map[string]any{
			"turn_id": "t-dev", "model": "claude-haiku-4-5",
		})
		rec.Payload = payload
		if i == 0 {
			rec.Tags["failed"] = "true"
		}
	})

	ids := func(q store.TurnQuery) []string {
		t.Helper()
		got, err := log.Turns(t.Context(), q)
		if err != nil {
			t.Fatalf("Turns(%+v): %v", q, err)
		}
		out := []string{}
		for _, turn := range got {
			out = append(out, turn.TurnID)
		}
		slices.Sort(out)
		return out
	}

	if got := ids(store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-PM"}); !slices.Equal(got, []string{"t-pm"}) {
		t.Errorf("PM's turns = %v", got)
	}
	if got := ids(store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Model: "claude-haiku-4-5"}); !slices.Equal(got,
		[]string{"t-dev"}) {

		t.Errorf("the haiku turns = %v — a turn is selected when ANY of its "+
			"phases used the model", got)
	}
	yes, no := true, false
	if got := ids(store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Failed: &yes}); !slices.Equal(got, []string{"t-dev"}) {
		t.Errorf("the failed turns = %v", got)
	}
	if got := ids(store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Failed: &no}); !slices.Equal(got, []string{"t-pm"}) {
		t.Errorf("the clean turns = %v — nil is both, and false is not nil", got)
	}
}

// THE CURSOR IS ON THE TURN'S START, which is what the listing is ordered by:
// a cursor on any one event would page a turn twice, which is exactly the
// defect the browser-side fold had at its page boundary.
func TestTheTurnCursorPagesWithoutRepeating(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	for i := range 5 {
		seedTurn(t, log, fmt.Sprintf("t-%d", i),
			base.Add(time.Duration(i)*time.Minute), "PM", nil)
	}

	first, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Limit: 2})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("the first page has %d turns", len(first))
	}
	second, err := log.Turns(t.Context(), store.TurnQuery{
		FloorAt: time.Now(), At: time.Now(),
		Limit: 2, Before: &store.TurnCursor{Start: first[len(first)-1].StartedAt, TurnID: first[len(first)-1].TurnID},
	})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(second) != 2 {
		t.Fatalf("the second page has %d turns", len(second))
	}
	for _, a := range first {
		for _, b := range second {
			if a.TurnID == b.TurnID {
				t.Fatalf("%s is on both pages", a.TurnID)
			}
		}
	}
}

// TWO TURNS THAT START AT ONE MICROSECOND ARE BOTH ON THE WALK, once each,
// whichever side of a page's cut they fall — and in one order on every read.
//
// A webhook that wakes two seats starts two turns at one instant. A cursor on
// the start alone resumed strictly below it, so a page of one that listed the
// first of them sent the walk past the second for good; and with no tie-break
// in the order, which of the two that page listed was the planner's choice.
// The order is (start, turn id) newest first and the cursor names both, so the
// walk lists the higher id first and then the other, every time.
//
// Mutation: drop `turn_id` from [store.TurnSort]'s ORDER BY or from the
// keyset's HAVING, and the walk either lists one of the two twice or loses it.
func TestTwoTurnsAtOneMicrosecondAreBothOnTheWalk(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	// Written in the order the ids do NOT sort in, so an order the planner
	// chose by insertion is not mistaken for the tie-break.
	for _, turn := range []string{"t-a", "t-c", "t-b"} {
		seedTurn(t, log, turn, at, "PM", nil)
	}
	seedTurn(t, log, "t-early", at.Add(-time.Minute), "PM", nil)

	var walked []string
	q := store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Limit: 1}
	for range 10 {
		page, more, err := log.TurnPartials(t.Context(), q)
		if err != nil {
			t.Fatalf("TurnPartials: %v", err)
		}
		for _, p := range page {
			walked = append(walked, p.TurnID)
		}
		if !more {
			break
		}
		last := page[len(page)-1]
		q.Before = &store.TurnCursor{Start: last.StartedAt, TurnID: last.TurnID}
	}
	if want := []string{"t-c", "t-b", "t-a", "t-early"}; !slices.Equal(walked, want) {
		t.Errorf("walking pages of one listed %v, want %v — the three at one instant by id, "+
			"newest first, then the earlier one, each once", walked, want)
	}
	// A CURSOR WITH NO ID resumes strictly below its start — what an asker
	// before the id sent, and what it cut its own page by.
	page, _, err := log.TurnPartials(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Before: &store.TurnCursor{Start: at}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].TurnID != "t-early" {
		t.Errorf("below the instant alone the page is %+v, want t-early", page)
	}
}

func splitModels(s string) []string {
	if s == "" {
		return nil
	}
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

// AN EMPTY IDENTIFIER IS NOT A FILTER, and binding one was how a seat read
// answered every non-agent event in the window.
//
// The clause was `(agent_id = ? OR agent_role = ?)` with both bound
// unconditionally, so a caller holding only a role matched every row whose
// `agent_id` is empty. The seat filter is the agent id alone now, and a seat
// read with it still must not reach a seatless row.
func TestASeatFilterDoesNotMatchASeatlessRow(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "t-pm", base, "PM", nil)
	// A TURN WITH NO SEAT AT ALL, which is what a system-authored one
	// looks like — and is exactly what an empty identifier used to match.
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "sys-p0", Type: "agent_phase_completed", Time: base.Add(time.Minute),
		Category: "lifecycle", Tags: map[string]string{"turn_id": "t-sys"},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-PM"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 1 || got[0].TurnID != "t-pm" {
		t.Fatalf("PM's turns = %+v, want only theirs — an empty agent_id "+
			"matched the seatless turn", got)
	}

	// AND THE SAME TRAP ONE FUNCTION OVER, where `AgentPhases` bound both
	// identifiers the same way, so a handle that resolved to no role was
	// answered every seatless phase in the window.
	phases, _, err := log.AgentPhases(t.Context(), "id-PM", 0, nil, time.Now())
	if err != nil {
		t.Fatalf("AgentPhases: %v", err)
	}
	for _, rec := range phases {
		if rec.ID == "sys-p0" {
			t.Fatal("PM's phases include a phase with no seat at all")
		}
	}
	if len(phases) == 0 {
		t.Fatal("PM's phases are empty, so the case above proves nothing")
	}
}

// TWO RUNS OF ONE TRIGGER ARE TWO TURNS, and this is the case the whole
// identity split exists for.
//
// A turn that fails without reaching outside the engine is NAK'd and
// redelivered, so one trigger runs again with the same work key. Keyed on it,
// both attempts shared one `GROUP BY turn_id` bucket: `failed` was MAX over the
// two, tokens summed and models concatenated. See ADR-0017.
func TestTwoRunsOfOneWorkKeyAreTwoRowsWithTheirOwnOutcome(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)

	// Attempt one: the provider refused, nothing was spent.
	seedRun(t, log, "run-1", "wk-1", base, "CEO", true, 0)
	// Attempt two: the same trigger, redelivered, and this time it worked.
	seedRun(t, log, "run-2", "wk-1", base.Add(2*time.Minute), "CEO", false, 327_000)

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("%d rows for two runs of one trigger, want 2: %+v", len(got), got)
	}
	// Newest first.
	second, first := got[0], got[1]
	if second.TurnID != "run-2" || first.TurnID != "run-1" {
		t.Fatalf("rows are %s then %s, want run-2 then run-1", second.TurnID, first.TurnID)
	}
	if !first.Failed {
		t.Error("the attempt that failed does not report itself failed")
	}
	if second.Failed {
		t.Error("the attempt that SUCCEEDED inherited the earlier one's failure — " +
			"which is the whole bug: a recovered turn read as permanently broken")
	}
	if first.TotalTokens != 0 || second.TotalTokens != 327_000 {
		t.Errorf("tokens are %d and %d, want 0 and 327000 — a sum across attempts "+
			"charges one turn with another's spend", first.TotalTokens, second.TotalTokens)
	}
	// AND THEY ARE STILL LINKABLE. Two rows an operator cannot tell are the
	// same work is the other half of the failure, in the other direction.
	if first.WorkKey != "wk-1" || second.WorkKey != "wk-1" {
		t.Errorf("work keys are %q and %q, want both to name the one trigger",
			first.WorkKey, second.WorkKey)
	}
}

// AND THE QUESTION THE SPLIT CREATES IS ASKABLE. A turn id names one run, so
// "every attempt at this trigger" needs a filter of its own — and schema/0029
// ships an index for exactly it. A column declared, indexed and unreadable is
// the failure `eventFilters`' own comment records about turn_id.
func TestTheTurnListAnswersForEveryRunOfOneWorkKey(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedRun(t, log, "run-1", "wk-1", base, "CEO", true, 0)
	seedRun(t, log, "run-2", "wk-1", base.Add(time.Minute), "CEO", false, 10)
	seedRun(t, log, "run-3", "wk-2", base.Add(2*time.Minute), "CEO", false, 10)

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), WorkKey: "wk-1"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	ids := make([]string, 0, len(got))
	for _, row := range got {
		ids = append(ids, row.TurnID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"run-1", "run-2"}) {
		t.Errorf("the work-key filter answered %v, want both runs of wk-1 and nothing else", ids)
	}
}

// seedRun writes one RUN of a turn: one phase and a completion, under its own
// run id and a work key it may share with other runs.
func seedRun(t *testing.T, log *store.EventLog, runID, workKey string, at time.Time,
	role string, failed bool, tokens int,
) {
	t.Helper()
	tags := map[string]string{
		"turn_id": runID, "work_key": workKey, "trigger": "chat", "agent_role": role,
	}
	if failed {
		tags["failed"] = "true"
	}
	phase := store.EventRecord{
		ID:       runID + "-p0",
		Type:     "agent_phase_completed",
		Time:     at,
		Category: "lifecycle", Actor: role,
		Tags:  tags,
		Spend: &store.Spend{TotalTokens: tokens},
	}
	if err := log.Append(t.Context(), phase); err != nil {
		t.Fatalf("append %s: %v", phase.ID, err)
	}
	payload, err := json.Marshal(map[string]any{
		"turn_id": runID, "work_key": workKey, "duration_ms": 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: runID + "-done", Type: "turn_completed", Time: at.Add(time.Second),
		Category: "lifecycle", Actor: role,
		Tags:    map[string]string{"turn_id": runID, "work_key": workKey},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append the completion: %v", err)
	}
}

// A TURN THAT DIED WITHOUT A FAILED PHASE IS STILL A FAILED TURN.
//
// Four event types ARE a failure by type and carry no `failed` field to stamp
// a tag from: llm_unavailable, budget_exhausted, turn.guard_breach and
// executor_failed. They are what a turn that died BEFORE completing a phase
// leaves behind, so without them `Failed: &yes` never returned it.
//
// Driven off [types.FailureEventNames], not a copied list, which would stop
// covering a type somebody adds.
func TestATurnThatDiedOnAFailureTypeReportsFailed(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)

	failures := types.FailureEventNames()
	for i, eventType := range failures {
		at := base.Add(time.Duration(i) * time.Minute)
		id := "t-" + strings.ReplaceAll(eventType, ".", "-")
		// One ordinary phase, no failed tag anywhere: the TYPE below is
		// the only thing that says this turn went wrong.
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id + "-p0", Type: "agent_phase_completed", Time: at,
			Category: "lifecycle", Actor: "CEO",
			Tags: map[string]string{"turn_id": id, "agent_role": "CEO", "agent_id": "id-CEO"},
		}); err != nil {
			t.Fatalf("append the phase: %v", err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id + "-x", Type: eventType, Time: at.Add(time.Second),
			Category: "system", Actor: "CEO",
			Tags: map[string]string{"turn_id": id, "agent_role": "CEO", "agent_id": "id-CEO"},
		}); err != nil {
			t.Fatalf("append the %s: %v", eventType, err)
		}
	}

	rows, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-CEO"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(rows) != len(failures) {
		t.Fatalf("listed %d turns, want one per failure type (%d)", len(rows), len(failures))
	}
	for _, row := range rows {
		if !row.Failed {
			t.Errorf("turn %s reports Failed=false — its record is a failure "+
				"BY TYPE, which carries no `failed` tag to read", row.TurnID)
		}
	}

	yes, no := true, false
	selected, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-CEO", Failed: &yes})
	if err != nil {
		t.Fatalf("Turns(failed=true): %v", err)
	}
	if len(selected) != len(failures) {
		t.Errorf("failed=true selected %d of %d — the filter and the column "+
			"must answer the same question", len(selected), len(failures))
	}
	clean, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-CEO", Failed: &no})
	if err != nil {
		t.Fatalf("Turns(failed=false): %v", err)
	}
	if len(clean) != 0 {
		t.Errorf("failed=false returned %d turns, want none — every turn here died",
			len(clean))
	}
}

// A TURN LISTS THE ITEM ITS COMPLETION WAS CHARGED TO, AND NO OTHER.
//
// A completion with no `work_item` is a turn on nothing, and a `task_id` on it
// is never read as one: that key means a delegated worker's task or a schedule
// fire's run, and the row that joined it to the tracker listed an item for
// turns that were on none.
func TestATurnWithNoItemListsNone(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	payload, err := json.Marshal(map[string]any{
		"turn_id": "t-9", "duration_ms": 10, "task_id": "run-42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "t-9-done", Type: "turn_completed", Time: at,
		Category: "lifecycle", Tags: map[string]string{"turn_id": "t-9"},
		Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now()})
	if err != nil || len(got) != 1 {
		t.Fatalf("Turns = %+v, %v", got, err)
	}
	if got[0].WorkItem != nil {
		t.Fatalf("a turn on nothing lists %+v", got[0].WorkItem)
	}
}

// A WINDOW IS TWO INSTANTS ON THE TURN'S START, and a window in the past has an
// upper edge. The read took whole days back from now and nothing else, so a
// one-hour bar picked three days ago was answered with the newest turns of the
// last day — every one of them outside the bar — and the list under the axis
// read "no turns" while the axis counted them.
func TestTheTurnListSelectsAWindowByItsTwoEdges(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	now := time.Now().UTC()
	bar := now.Add(-72 * time.Hour).Truncate(time.Hour)
	seedTurn(t, log, "before", bar.Add(-10*time.Minute), "PM", nil)
	seedTurn(t, log, "inside", bar.Add(20*time.Minute), "PM", nil)
	seedTurn(t, log, "after", bar.Add(time.Hour), "PM", nil)
	seedTurn(t, log, "today", now.Add(-time.Minute), "PM", nil)

	for _, sort := range store.TurnSorts {
		got, err := log.Turns(t.Context(), store.TurnQuery{
			FloorAt: time.Now(), At: time.Now(),
			Since: bar, Until: bar.Add(time.Hour), Sort: sort,
		})
		if err != nil {
			t.Fatalf("Turns(%s): %v", sort, err)
		}
		ids := []string{}
		for _, turn := range got {
			ids = append(ids, turn.TurnID)
		}
		// THE UPPER EDGE IS EXCLUSIVE, so a turn starting on the next
		// bar's first instant is that bar's and not this one's.
		if !slices.Equal(ids, []string{"inside"}) {
			t.Errorf("sort=%s over the bar listed %v, want only the turn that started in it",
				sort, ids)
		}
	}
}

// A TURN IS IN A WINDOW WHEN IT STARTED THERE. The window was a floor on the
// ROWS, so a turn that began before it and ran on into it was listed as
// starting where the window did, with only its second half's tokens — a row
// that described neither the turn nor the window.
func TestATurnThatBeganBeforeTheWindowIsNotInIt(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	now := time.Now().UTC()
	since := now.Add(-time.Hour)
	// Two phases a minute before the window, the completion inside it.
	seedTurn(t, log, "straddles", since.Add(-2*time.Second), "PM", nil)
	seedTurn(t, log, "inside", since.Add(time.Minute), "PM", nil)

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 1 || got[0].TurnID != "inside" {
		t.Fatalf("the window listed %+v, want only the turn that started in it", got)
	}
	// And the wider window lists it whole, from its real start.
	wide, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since.Add(-time.Hour)})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	for _, turn := range wide {
		if turn.TurnID == "straddles" {
			if !turn.StartedAt.Before(since) {
				t.Errorf("the straddling turn starts at %s, want its first phase", turn.StartedAt)
			}
			if turn.Phases != 2 {
				t.Errorf("the straddling turn folded %d phases, want both", turn.Phases)
			}
			return
		}
	}
	t.Fatalf("the wider window lost the straddling turn: %+v", wide)
}

// A PINNED WINDOW IS FLOORED AT ITS OWN INSTANT, page and share alike.
//
// A fleet cuts the turns window on the asker's clock and sends the instant
// ([store.TurnQuery.At]), which is in the peer's past by the time it reads.
// Flooring at the reader's own history horizon lost a turn that began between
// the two horizons, from the page and from the share by id. The turn here
// began a minute above the pinned horizon: below the clock's, still on disk
// (retention keeps a day past the floor).
//
// Mutation: read `now()` in [store.EventLog.TurnPartials] rather than the
// query's instant, and the page lists nothing and the share is empty.
func TestAPinnedTurnWindowIsFlooredAtItsOwnInstant(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	horizon := at.Add(-store.EventHistory)
	seedTurn(t, log, "at-the-horizon", horizon.Add(time.Minute), "PM", nil)

	page, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: at, SinceDays: store.MaxTurnDays, At: at})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(page) != 1 || page[0].TurnID != "at-the-horizon" || page[0].Phases != 2 || !page[0].Complete {
		t.Errorf("the page is %+v, want the whole turn that began above the pinned horizon", page)
	}
	share, _, err := log.TurnPartials(t.Context(), store.TurnQuery{
		FloorAt: at,
		At:      at, IDs: []string{"at-the-horizon"},
	})
	if err != nil {
		t.Fatalf("TurnPartials: %v", err)
	}
	if len(share) != 1 || share[0].Phases != 2 {
		t.Errorf("the share is %+v, want the whole turn — a share is bounded by the "+
			"pinned horizon, not by this log's clock", share)
	}
}

// A SHARE IGNORES THE WINDOW: it is the rest of a turn somebody else already
// selected, and the half a resumed turn ran before the window is the half
// that says when it began.
func TestATurnShareIsNotCutByTheWindow(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	since := time.Now().UTC().Add(-time.Hour)
	seedTurn(t, log, "straddles", since.Add(-2*time.Second), "PM", nil)

	parts, _, err := log.TurnPartials(t.Context(), store.TurnQuery{
		FloorAt: time.Now(), At: time.Now(),
		Since: since, Until: since.Add(time.Minute), IDs: []string{"straddles"},
	})
	if err != nil {
		t.Fatalf("TurnPartials: %v", err)
	}
	if len(parts) != 1 || parts[0].Phases != 2 || !parts[0].StartedAt.Before(since) {
		t.Fatalf("the share is %+v, want the whole turn from its first phase", parts)
	}
}

// THE TURN LIST IS MEASURED FROM THE INSTANT IT IS HANDED, never from a second
// reading of this package's clock — [store.EventLog.PhaseTokens]' rule, for its
// reason: a fleet pins every node's share to the asker's instant, and a node
// whose clock reads later must still fold the window the asker labelled.
//
// A day back from an instant two days ago reaches a turn sixty hours old,
// which a day back from the wall clock never would, so whether it comes back
// says which instant the read was measured from — on the list and on a share.
//
// Mutation: measure the window from now() again, and the turn is missing.
func TestATurnReadIsMeasuredFromTheInstantItIsHanded(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	wall := time.Now().UTC()
	at := wall.Add(-48 * time.Hour)
	seedTurn(t, log, "then", wall.Add(-60*time.Hour), "PM", nil)

	got, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: at, SinceDays: 1, At: at})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	if len(got) != 1 || got[0].TurnID != "then" {
		t.Errorf("a day back from %s listed %+v, want the turn inside it", at, got)
	}
	parts, _, err := log.TurnPartials(t.Context(), store.TurnQuery{FloorAt: at, SinceDays: 1, At: at})
	if err != nil {
		t.Fatalf("TurnPartials: %v", err)
	}
	if len(parts) != 1 || parts[0].TurnID != "then" {
		t.Errorf("a day back from %s shared %+v, want the turn inside it", at, parts)
	}
}

// A LOG SAYS WHICH NAMED TURNS ITS PAGE LISTS, by the page's own window and
// turn-level filters and by neither its cursor nor its size.
//
// A turn resumed across nodes is selected on each node's own half, so the node
// holding the half where it began may not list it (a clean half of a later
// failure). The answer is the page's statement with the names added: a turn
// before the window or rejected by the filters is not listed; a cursor or page
// size changes nothing.
//
// Mutation: answer the share's turns rather than the page's, and the turn that
// began before the window and the ones the filters reject are listed; apply
// the cursor or the page size, and the named turns past them are not.
func TestALogSaysWhichNamedTurnsItsPageLists(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	since := time.Now().UTC().Add(-time.Hour)
	withModel := func(model string) func(*store.EventRecord, int) {
		return func(rec *store.EventRecord, _ int) {
			payload, _ := json.Marshal(map[string]any{"turn_id": rec.Tags["turn_id"], "model": model})
			rec.Payload = payload
		}
	}
	seedTurn(t, log, "t-clean", since.Add(time.Minute), "PM", withModel("m-cheap"))
	seedTurn(t, log, "t-failed", since.Add(2*time.Minute), "PM", func(rec *store.EventRecord, i int) {
		withModel("m-dear")(rec, i)
		if i == 0 {
			rec.Tags["failed"] = "true"
		}
	})
	seedTurn(t, log, "t-early", since.Add(-2*time.Second), "PM", withModel("m-cheap"))
	named := []string{"t-clean", "t-failed", "t-early", "t-absent"}

	yes := true
	for name, c := range map[string]struct {
		q    store.TurnQuery
		want []string
	}{
		"the window":          {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since}, []string{"t-clean", "t-failed"}},
		"the failures":        {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since, Failed: &yes}, []string{"t-failed"}},
		"one model":           {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since, Model: "m-cheap"}, []string{"t-clean"}},
		"a cursor below them": {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since, Before: &store.TurnCursor{Start: since}}, []string{"t-clean", "t-failed"}},
		"a page of one":       {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since, Limit: 1}, []string{"t-clean", "t-failed"}},
		"an edge above one":   {store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since, Until: since.Add(90 * time.Second)}, []string{"t-clean"}},
	} {
		c.q.IDs = named
		got, err := log.ListedTurns(t.Context(), c.q)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the page lists %v of the named turns, want %v", name, got, c.want)
		}
	}
	if none, err := log.ListedTurns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), Since: since}); err != nil || none == nil || len(none) != 0 {
		t.Errorf("naming nothing answered %v (%v), want an empty list", none, err)
	}
}

// A FAILED TURN SAYS WHY ON ITS ROW, in the words of the record that ended it.
//
// The row said only that a turn failed, so whoever read the list (a lead on
// their agent's trail, the assistant asked why a turn failed) could not say
// why without the turn's raw events, an administrator's read. The turn's own
// completion speaks first, a failed phase on the way does not override it, a
// turn that died on a failure TYPE names that type, and a turn a person
// stopped or one that ended well carries no reason. Mutation: drop the rank
// and the phase's message wins the maximum; drop the event type from the kind
// and the provider chain's turn has none.
func TestAFailedTurnSaysWhyOnItsRow(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	appendAll := func(recs ...store.EventRecord) {
		t.Helper()
		for _, rec := range recs {
			if rec.Tags == nil {
				rec.Tags = map[string]string{}
			}
			rec.Tags["agent_role"], rec.Tags["agent_id"] = "QA", "id-qa"
			rec.Category, rec.Actor = "lifecycle", "QA"
			if err := log.Append(t.Context(), rec); err != nil {
				t.Fatalf("append %s: %v", rec.ID, err)
			}
		}
	}
	payload := func(v map[string]any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	appendAll(
		store.EventRecord{ID: "ended-p0", Type: "agent_phase_completed", Time: at,
			Tags:    map[string]string{"turn_id": "ended", "failed": "true"},
			Payload: payload(map[string]any{"error": "write timed out", "error_kind": "timeout"})},
		store.EventRecord{ID: "ended-done", Type: "agent_turn_completed",
			Time:    at.Add(time.Second),
			Tags:    map[string]string{"turn_id": "ended", "failed": "true"},
			Payload: payload(map[string]any{"failed": true, "error": "the harness never reached the seat's tools", "error_kind": "server"})},
		store.EventRecord{ID: "chain-x", Type: "llm_unavailable", Time: at.Add(time.Minute),
			Tags:    map[string]string{"turn_id": "chain"},
			Payload: payload(map[string]any{"last_error": "every model was down"})},
		store.EventRecord{ID: "stopped-done", Type: "agent_turn_completed",
			Time:    at.Add(2 * time.Minute),
			Tags:    map[string]string{"turn_id": "stopped"},
			Payload: payload(map[string]any{"stopped": true, "error": "stopped by Ada", "error_kind": "stopped"})},
		store.EventRecord{ID: "clean-p0", Type: "agent_phase_completed", Time: at.Add(3 * time.Minute),
			Tags: map[string]string{"turn_id": "clean"}},
	)

	rows, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-qa"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	got := map[string][2]string{}
	for _, row := range rows {
		got[row.TurnID] = [2]string{row.Error, row.ErrorKind}
	}
	want := map[string][2]string{
		"ended":   {"the harness never reached the seat's tools", "server"},
		"chain":   {"every model was down", "llm_unavailable"},
		"stopped": {"", ""},
		"clean":   {"", ""},
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("turn %s says why %q, want %q", id, got[id], w)
		}
	}
}

// A TURN RESUMED ON ANOTHER NODE SAYS WHY AS ONE LOG WOULD: each log folds its
// own half into ranked text, and the fleet's combination takes the maximum
// again, so the completion's reason on one node outranks a phase's on the
// other whichever half is read first. Mutation: combine by taking the first
// partial's value and the order decides.
func TestTheFailureReasonCombinesAcrossLogs(t *testing.T) {
	t.Parallel()
	phase := store.TurnPartial{TurnID: "t", Failed: true, Error: "0write timed out",
		ErrorKind: "0timeout"}
	ended := store.TurnPartial{TurnID: "t", Failed: true, Error: "1the chain ran out",
		ErrorKind: "1server"}
	for _, parts := range [][]store.TurnPartial{{phase, ended}, {ended, phase}} {
		turn := store.CombineTurnPartials(parts...).Turn()
		if turn.Error != "the chain ran out" || turn.ErrorKind != "server" {
			t.Errorf("combined %q (%q), want the completion's reason", turn.Error, turn.ErrorKind)
		}
	}
	if turn := (store.TurnPartial{TurnID: "t"}).Turn(); turn.Error != "" || turn.ErrorKind != "" {
		t.Errorf("a clean partial says %q (%q)", turn.Error, turn.ErrorKind)
	}
}

// A TURN A PERSON STOPPED SAYS SO, AND IS NOT FAILED. A stop ends a turn
// parked on its executor as surely as one running a round: the parked
// segment completed `suspended`, and the stop's completion — the newer — ends
// the turn, carrying `stopped`. Read off the agent's completion, because that
// is the record that says how the turn ended for a person, and never as a
// failure: a stopped completion carries no `failed`.
func TestATurnAPersonStoppedIsCompleteStoppedAndNotFailed(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	appendRow := func(id, typ string, when time.Time, payload map[string]any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id, Type: typ, Time: when, Category: "lifecycle", Actor: "SWE",
			Tags:    map[string]string{"turn_id": payload["turn_id"].(string), "agent_role": "SWE", "agent_id": "id-SWE"},
			Payload: raw,
		}); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	// THE STOPPED TURN: parked on its run, then closed by the stop.
	appendRow("s-park-a", "agent_turn_completed", at, map[string]any{"turn_id": "stopped", "suspended": true})
	appendRow("s-park-t", "turn_completed", at, map[string]any{"turn_id": "stopped", "suspended": true})
	appendRow("s-stop-a", "agent_turn_completed", at.Add(time.Minute),
		map[string]any{"turn_id": "stopped", "stopped": true, "error_kind": "stopped"})
	appendRow("s-stop-t", "turn_completed", at.Add(time.Minute), map[string]any{"turn_id": "stopped"})
	// AND ONE THAT FINISHED, for the contrast.
	appendRow("f-a", "agent_turn_completed", at.Add(2*time.Minute), map[string]any{"turn_id": "finished"})
	appendRow("f-t", "turn_completed", at.Add(2*time.Minute), map[string]any{"turn_id": "finished"})

	rows, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-SWE"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	byID := map[string]store.Turn{}
	for _, row := range rows {
		byID[row.TurnID] = row
	}
	if got := byID["stopped"]; !got.Stopped || got.Failed || !got.Complete || got.Parked {
		t.Fatalf("the stopped turn reads stopped=%v failed=%v complete=%v parked=%v; want it "+
			"stopped, complete and not failed", got.Stopped, got.Failed, got.Complete, got.Parked)
	}
	// The stop's own error_kind is how the turn ended, not why it failed: a
	// stopped turn says no failure reason.
	if got := byID["stopped"]; got.Error != "" || got.ErrorKind != "" {
		t.Fatalf("the stopped turn says it failed because %q (%q)", got.Error, got.ErrorKind)
	}
	if got := byID["finished"]; got.Stopped {
		t.Fatal("a turn nobody stopped reads stopped")
	}
}

// A TURN STOPPED ON ANOTHER NODE IS STOPPED FLEET-WIDE: a turn parked on one
// node's log can be closed by a stop that the seat's next holder finished on
// another, and the fleet's row folds the two halves with the same aggregate one
// log would have used.
func TestATurnStoppedOnAnotherNodeIsStoppedWhenTheHalvesFold(t *testing.T) {
	t.Parallel()
	parkedAt := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	stoppedAt := parkedAt.Add(time.Minute)
	parked := store.TurnPartial{TurnID: "t1", LastParked: &parkedAt}
	stopped := store.TurnPartial{TurnID: "t1", LastEnded: &stoppedAt, Stopped: true}

	for _, order := range [][]store.TurnPartial{{parked, stopped}, {stopped, parked}} {
		got := store.CombineTurnPartials(order...).Turn()
		if !got.Stopped || !got.Complete || got.Parked {
			t.Fatalf("folded %v: stopped=%v complete=%v parked=%v, want the turn stopped and over",
				order, got.Stopped, got.Complete, got.Parked)
		}
	}
}

// A WORKER'S FAILURE IS ITS OWN, not its turn's: its record nests under the execute phase
// (`host_phase`), so the turn did not fail, as the live projection says. Mutation: fold nested
// failed rows into the turn's failure, and the turn reads failed with the worker's reason.
func TestANestedRecordsFailureIsNotItsTurns(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	payload := func(v map[string]any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	tags := func(turn string, failed bool) map[string]string {
		out := map[string]string{"turn_id": turn, "agent_role": "Dev", "agent_id": "id-dev"}
		if failed {
			out["failed"] = "true"
		}
		return out
	}
	for _, rec := range []store.EventRecord{
		{ID: "w-p0", Type: "agent_phase_completed", Time: at, Tags: tags("worked", true),
			Payload: payload(map[string]any{"turn_id": "worked", "phase": "subagent",
				"host_phase": "execute", "failed": true, "error_kind": "no_result",
				"error": "the worker never submitted"})},
		{ID: "w-p1", Type: "agent_phase_completed", Time: at.Add(time.Second),
			Tags:    tags("worked", false),
			Payload: payload(map[string]any{"turn_id": "worked", "phase": "execute"})},
		{ID: "w-done", Type: "agent_turn_completed", Time: at.Add(2 * time.Second),
			Tags: tags("worked", false), Payload: payload(map[string]any{"turn_id": "worked"})},
		{ID: "f-p0", Type: "agent_phase_completed", Time: at.Add(time.Minute),
			Tags: tags("broke", true),
			Payload: payload(map[string]any{"turn_id": "broke", "phase": "execute",
				"failed": true, "error_kind": "timeout", "error": "write timed out"})},
	} {
		rec.Category, rec.Actor = "lifecycle", "Dev"
		if err := log.Append(t.Context(), rec); err != nil {
			t.Fatalf("append %s: %v", rec.ID, err)
		}
	}

	rows, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-dev"})
	if err != nil {
		t.Fatalf("Turns: %v", err)
	}
	got := map[string]store.Turn{}
	for _, row := range rows {
		got[row.TurnID] = row
	}
	if w := got["worked"]; w.Failed || w.Error != "" || w.ErrorKind != "" {
		t.Errorf("turn with a failed worker = failed %v, %q (%q), want clean", w.Failed, w.Error, w.ErrorKind)
	}
	if b := got["broke"]; !b.Failed || b.ErrorKind != "timeout" {
		t.Errorf("turn whose own phase failed = failed %v, kind %q, want failed timeout", b.Failed, b.ErrorKind)
	}
	yes := true
	failed, err := log.Turns(t.Context(), store.TurnQuery{FloorAt: time.Now(), At: time.Now(), AgentID: "id-dev", Failed: &yes})
	if err != nil {
		t.Fatalf("Turns(failed=true): %v", err)
	}
	if len(failed) != 1 || failed[0].TurnID != "broke" {
		t.Errorf("failed=true selected %+v, want broke alone", failed)
	}
}
