package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// stubSearcher is a knowledge backend that is wired but has nothing to search,
// which is a real state: an operator who configured the integration and no
// spaces.
type stubSearcher struct{}

func (stubSearcher) Backend() string                             { return "stub" }
func (stubSearcher) CanSearch(*org.Role, *org.Organization) bool { return false }
func (stubSearcher) Search(context.Context, knowledge.Query) knowledge.Result {
	return knowledge.Result{}
}

// A TURN IS ITS OWN QUESTION, and it is not a slice of the trace.
//
// One trace can span several turns — a webhook that wakes two seats — and a
// turn resumed on another node after a restart can span several traces. Until
// `turn_id` was promoted to an indexed column (migrations 0015 and 0018) neither could be
// asked, so "show me everything that happened in this unit of work" had no
// answer at all: a long self-iterating turn pushes its own earlier phases out
// of the seat's window and out of the feed, which is exactly the turn worth
// reading.
func TestTurnAnswersEveryEventOfOneUnitOfWork(t *testing.T) {
	t.Parallel()
	// OVER TWO STORES: a turn resumed on another node after a restart has
	// its opening in one node's store and its ending in the other's, and the
	// turn page is where a reader goes to see it whole.
	fleet, onA, onB := twoNodes(t)
	base := time.Now().UTC().Add(-time.Minute)

	write := func(id, kind, turn string, at time.Time) {
		t.Helper()
		// EACH ROW NAMES THE NODE THAT PUBLISHED IT: node-a's and node-b's
		// own, except t-2's, which ran on agent-1 — a node without `data`
		// whose events node-b keeps in custody.
		log, origin := onA, "node-a"
		switch id {
		case "c":
			log, origin = onB, "node-b"
		case "d":
			log, origin = onB, "agent-1"
		}
		payload, err := json.Marshal(map[string]any{"turn_id": turn, "phase": "plan"})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id, Type: kind, Time: at, Category: "lifecycle", Actor: "PM", Node: origin,
			Tags: map[string]string{"turn_id": turn, "agent_role": "PM"},
			// The tag is what promotes the column; the payload is what a
			// reader renders.
			Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "agent_phase_completed", "t-1", base)
	write("b", "provider_fallback", "t-1", base.Add(time.Second))
	write("c", "agent_turn_completed", "t-1", base.Add(2*time.Second))
	write("d", "agent_phase_completed", "t-2", base.Add(3*time.Second))

	// Read through JSON, which is what a client actually sees.
	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet}, "turn", map[string]any{"turn_id": "t-1"}))

	events := rows(t, got["events"])
	if len(events) != 3 {
		t.Fatalf("%d events for t-1, want 3 (the other turn's must not be here): %v",
			len(events), got["events"])
	}
	// OLDEST FIRST: a turn is read forwards, the executor and then the
	// reviewer round by round, which is the opposite of a feed.
	if events[0]["id"] != "a" || events[2]["id"] != "c" {
		t.Errorf("turn is not oldest-first: %v %v %v",
			events[0]["id"], events[1]["id"], events[2]["id"])
	}
	// The payload rides along, unlike a listing: a turn is a handful of events
	// and the caller renders all of them, so making it re-fetch each one would
	// be an N+1 over a set the query already had in hand.
	if events[0]["payload"] == nil {
		t.Errorf("turn events carry no payload: %v", events[0])
	}
	if got["turn_id"] != "t-1" {
		t.Errorf("answer does not name its turn: %v", got)
	}
	// WHERE IT RAN: both nodes published part of it, and the answer says so
	// off the rows.
	if nodes, _ := got["nodes"].([]any); len(nodes) != 2 || nodes[0] != "node-a" || nodes[1] != "node-b" {
		t.Errorf("nodes = %#v; want both nodes that published part of the turn", got["nodes"])
	}
	// AND ONLY THOSE, and never the node that merely HOLDS a turn: t-2 is in
	// node-b's store alone, and it ran on agent-1.
	other := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet}, "turn", map[string]any{"turn_id": "t-2"}))
	if nodes, _ := other["nodes"].([]any); len(nodes) != 1 || nodes[0] != "agent-1" {
		t.Errorf("nodes for t-2 = %#v; want agent-1, the node that ran it, not node-b, which keeps it",
			other["nodes"])
	}
	// A SHORT TURN IS NOT A CUT ONE. The flag has to be present and false,
	// or a client cannot tell "read to the end" from an answer that failed
	// to say — and would have to guess, which is what it was doing.
	if got["truncated"] != false {
		t.Errorf("truncated = %#v on a three-event turn, want an explicit false",
			got["truncated"])
	}
}

// A TURN READ SHORT SAYS SO — and here that matters more than it does on a
// trace, because of WHICH rows go missing.
//
// EventLog.Turn orders oldest first and stops at store.MaxTurnEvents, so the
// events a long turn loses are its ENDING: `agent_turn_completed` and
// `turn_completed`, which are the two records the Turn screen reads its
// outcome, its wall clock and its plan summary off. With no flag, a turn cut
// at the cap is indistinguishable from a turn that never finished: the screen
// printed "no turn record" directly above the rows it did get, and fell back
// to an event span captioned as the turn's own measurement.
func TestATurnReadToItsCapSaysItWasCut(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)

	payload, err := json.Marshal(map[string]any{"turn_id": "long", "phase": "execute"})
	if err != nil {
		t.Fatal(err)
	}
	// Well past the cap, so the read stops at it rather than at the end of
	// the turn — which is the only way to reach the flag's true branch — and
	// far enough past that the recovered ending cannot overlap the opening.
	const extra = 60
	recs := make([]store.EventRecord, 0, store.MaxTurnEvents+extra)
	for i := range store.MaxTurnEvents + extra {
		recs = append(recs, store.EventRecord{
			ID:   fmt.Sprintf("e-%04d", i),
			Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Second),
			Category: "lifecycle", Actor: "PM", Payload: payload,
		})
	}
	storetest.WriteEvents(t, log, recs)

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "long"}))
	if got["truncated"] != true {
		t.Errorf("truncated = %#v on a turn read to its cap; a reader has no "+
			"way to tell the missing ending from a turn that never ended",
			got["truncated"])
	}
	// THE OPENING PLUS THE ENDING. The head read is the cap; the closing rows
	// are recovered beside it, so the answer is longer than the cap by the
	// rows a reader could not otherwise have.
	events := rows(t, got["events"])
	if n := len(events); n <= store.MaxTurnEvents {
		t.Fatalf("%d events, want the cap %d plus the recovered ending",
			n, store.MaxTurnEvents)
	}
	if n := len(events); n > store.MaxTurnEvents+eventfan.TurnClosingEvents {
		t.Errorf("%d events, past the cap plus %d closing rows",
			n, eventfan.TurnClosingEvents)
	}
	// The LAST row of the turn is in the answer — which is the whole point,
	// because on a real turn it is `turn_completed`.
	last := fmt.Sprintf("e-%04d", store.MaxTurnEvents+extra-1)
	if events[len(events)-1]["id"] != last {
		t.Errorf("the answer ends at %v, want the turn's own last row %q — "+
			"the record the header reads its outcome off is exactly what a "+
			"head-only read drops", events[len(events)-1]["id"], last)
	}
	// ONE COPY OF EACH. The two reads come from opposite ends of one index,
	// so a turn that only just reached the cap has them overlapping.
	seen := map[any]bool{}
	for _, e := range events {
		if seen[e["id"]] {
			t.Fatalf("event %v is in the answer twice; a phase card renders "+
				"twice and the token totals double", e["id"])
		}
		seen[e["id"]] = true
	}
	// AND THE SEQUENCE HOLDS ACROSS THE GAP. A turn is read forwards, so the
	// recovered ending goes after the opening rather than beside it.
	for i := 1; i < len(events); i++ {
		if fmt.Sprint(events[i-1]["timestamp"]) > fmt.Sprint(events[i]["timestamp"]) {
			t.Fatalf("row %d is older than the one before it; the merge lost "+
				"the order a turn is read in", i)
		}
	}
}

// A TURN THAT FITS IS NOT MERGED WITH ITSELF.
//
// The closing read comes from the other end of the same index, so on a turn
// at or just under the cap it returns rows the head read already has.
// Concatenating would render those phase cards twice and double their tokens.
func TestATurnAtTheCapIsNotDoubled(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)

	payload, err := json.Marshal(map[string]any{"turn_id": "exact", "phase": "execute"})
	if err != nil {
		t.Fatal(err)
	}
	// EXACTLY the cap: the head read fills, so the answer reports truncated
	// and asks for a closing read whose every row the head already holds.
	recs := make([]store.EventRecord, 0, store.MaxTurnEvents)
	for i := range store.MaxTurnEvents {
		recs = append(recs, store.EventRecord{
			ID:   fmt.Sprintf("x-%04d", i),
			Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Second),
			Category: "lifecycle", Actor: "PM", Payload: payload,
		})
	}
	storetest.WriteEvents(t, log, recs)

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "exact"}))
	if n := len(rows(t, got["events"])); n != store.MaxTurnEvents {
		t.Errorf("%d events for a turn of exactly %d; the closing read was "+
			"concatenated rather than merged", n, store.MaxTurnEvents)
	}
	// AND IT IS NOT REPORTED CUT. `len(rows) == cap` is the inference this
	// replaces, and this is the boundary it gets wrong: every row of the turn
	// is on the page, under a banner saying part of it is missing.
	if got["truncated"] != false {
		t.Errorf("truncated = %#v for a turn of exactly the cap; the page "+
			"holds all of it", got["truncated"])
	}
}

// A TURN THE RECOVERY MAKES WHOLE IS NOT REPORTED CUT EITHER.
//
// The closing read is twenty rows, so a turn between the cap and the cap plus
// twenty ends up complete on the page: its opening is the head and its ending
// closes the gap outright. Inferring the flag from the row count would put a
// "middle not shown" banner over a turn with nothing missing — which is the
// band a long turn most often lands in, so it is the common case rather than
// an edge.
func TestATurnTheRecoveryMakesWholeIsNotReportedCut(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)

	payload, err := json.Marshal(map[string]any{"turn_id": "whole", "phase": "execute"})
	if err != nil {
		t.Fatal(err)
	}
	// Past the cap, but inside the reach of the closing read.
	total := store.MaxTurnEvents + eventfan.TurnClosingEvents/2
	recs := make([]store.EventRecord, 0, total)
	for i := range total {
		recs = append(recs, store.EventRecord{
			ID:   fmt.Sprintf("w-%04d", i),
			Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Second),
			Category: "lifecycle", Actor: "PM", Payload: payload,
		})
	}
	storetest.WriteEvents(t, log, recs)

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "whole"}))
	if n := len(rows(t, got["events"])); n != total {
		t.Errorf("%d of the turn's %d events reached the answer", n, total)
	}
	if got["truncated"] != false {
		t.Errorf("truncated = %#v for a turn the recovery made whole",
			got["truncated"])
	}
}

// A TURN NOBODY RECORDED IS AN EMPTY LIST, not a null.
//
// A nil slice marshals as `null` and every consumer reads `.length` off it —
// the exact shape mismatch that made the Trace screen report "not found" for
// every trace it was given.
func TestAnUnknownTurnIsAnEmptyList(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())}, "turn",
		map[string]any{"turn_id": "nobody"}))
	events, ok := got["events"].([]any)
	if !ok {
		// `null` is the failure this guards: every consumer reads `.length`
		// off it, which is the shape mismatch that made the Trace screen
		// report "not found" for every trace it was given.
		t.Fatalf("events = %#v, want an empty list rather than null", got["events"])
	}
	if len(events) != 0 {
		t.Errorf("%d events for an unknown turn", len(events))
	}
}

// PHASES CARRY THEIR PAYLOADS, which is the whole reason the question exists.
//
// `events?type=agent_phase_completed` is not a substitute: the event listing
// deliberately never selects the payload — a page of ordinary events with every
// payload attached is the query that makes a live screen slow — and a
// phase record without one has no prompts, no response, no tool calls and no
// decision, which is everything a reader came for.
func TestPhasesCarryPayloadsAndPage(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)
	for i, role := range []string{"PM", "PM", "Engineer"} {
		payload, err := json.Marshal(map[string]any{
			"turn_id": "t", "phase": "plan", "response": "ok", "role": role,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: string(rune('a' + i)), Type: "agent_phase_completed",
			Time: base.Add(time.Duration(i) * time.Second), Category: "lifecycle",
			Actor: role, Tags: map[string]string{"agent_role": role, "agent_id": "id-" + role},
			Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
	}

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "phases", map[string]any{"limit": 2}))
	phases := rows(t, got["phases"])
	if len(phases) != 2 {
		t.Fatalf("%d phases, want the requested 2", len(phases))
	}
	if phases[0]["payload"] == nil {
		t.Fatalf("a phase record with no payload has nothing a reader came for: %v", phases[0])
	}
	// A FULL page offers a cursor; a short one is the end of the record and
	// must not, or a client pages forever.
	next, _ := got["next"].(map[string]any)
	if next["before_id"] == nil || next["before_id"] == "" {
		t.Errorf("a full page offers no cursor: %v", got["next"])
	}
	if got["exhausted"] != false {
		t.Errorf("a full page claims to be exhausted: %v", got)
	}

	last := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "phases", map[string]any{
		"limit":       2,
		"before_time": next["before_time"],
		"before_id":   next["before_id"],
	}))
	rest := rows(t, last["phases"])
	if len(rest) != 1 {
		t.Fatalf("the second page holds %d, want the remaining 1", len(rest))
	}
	if last["exhausted"] != true {
		t.Errorf("a short page does not report the end of the record: %v", last)
	}
}

// rows reads a list of records out of a JSON-decoded answer.
func rows(t *testing.T, value any) []map[string]any {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("%#v is not a list", value)
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%#v is not a record", item)
		}
		out = append(out, row)
	}
	return out
}

// A CURSOR WITHOUT ITS TIMESTAMP IS REFUSED rather than silently ignored.
//
// The pair IS the key. A client sending half of it and getting the newest page
// back would page the same rows forever and read that as the end of history —
// which is what the Activity screen did, for every cursored branch it ever
// requested.
func TestAHalfCursorIsRefused(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})
	if _, err := r.Answer(everyGrant(t), "phases", map[string]any{"before_id": "x"}); err == nil {
		t.Fatal("a before_id with no before_time was accepted")
	}
}

// KNOWLEDGE SEARCH SAYS WHY IT FOUND NOTHING.
//
// Search is BEST EFFORT by contract — every failure path is an empty result, so
// a turn never dies because a wiki was slow — which means an empty answer here
// is not proof that nothing matches. The screen has to be able to tell the two
// apart, so the answer carries `available` and a `note`.
func TestKnowledgeSaysWhenThereIsNoBackend(t *testing.T) {
	t.Parallel()

	// A COMPANY WITH NO SEARCHER still answers, and says why. Gated on the
	// company rather than on the searcher, for the same reason `budgets` is:
	// exactly one backend serves a company, chosen by which integration is
	// configured, so "none is" is a fact the company establishes on its own —
	// and it is a far more useful answer than an unknown query.
	none := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, &config.Company{Name: "Acme"}),
	}, "knowledge", map[string]any{"q": "anything"}))
	if none["available"] != false {
		t.Errorf("no backend, yet the search reports itself available: %v", none)
	}
	if none["note"] == "" {
		t.Errorf("an unavailable search gives no reason: %v", none)
	}
	if hits, ok := none["hits"].([]any); !ok || len(hits) != 0 {
		t.Errorf("hits = %#v, want an empty list", none["hits"])
	}

	// A searcher that is wired but cannot search — an operator who configured
	// the integration and no spaces — is a DIFFERENT state, and says so
	// rather than answering an empty search as though it had run.
	gated := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Knowledge: func() knowledge.Searcher { return stubSearcher{} },
		Company:   companySource(t, &config.Company{Name: "Acme"}),
	}, "knowledge", map[string]any{"q": "anything"}))
	if gated["available"] != false || gated["note"] == "" {
		t.Errorf("a gated search does not explain itself: %v", gated)
	}
	// And it must not BORROW the no-backend wording. Asserting only that a
	// note exists cannot catch the two states sharing one string, which is
	// exactly the bug: it sends an operator whose integration is fine to go
	// and re-check that integration.
	if gated["note"] == none["note"] {
		t.Errorf("a wired-but-unscoped backend reports itself as no backend at all: %q", gated["note"])
	}
	if !strings.Contains(gated["note"].(string), "knowledge.scope") {
		t.Errorf("the gated note does not name the field to fix: %q", gated["note"])
	}

	// And with no company at all, the answer names THAT rather than blaming
	// the backend.
	unconfigured := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		Company: companySource(t, nil),
	}, "knowledge", map[string]any{"q": "anything"}))
	if unconfigured["available"] != false {
		t.Errorf("no company, yet the search reports itself available: %v", unconfigured)
	}

	// The three states must be told apart by a VALUE, not by the prose. A
	// screen picking which remedy to offer branches on this, so two states
	// sharing a reason offers one of them the wrong fix — and every reason
	// this package emits has to be one the enum admits.
	for name, got := range map[string]map[string]any{
		"no company": unconfigured, "no backend": none, "no scope": gated,
	} {
		reason, _ := got["reason"].(string)
		if !queries.KnowledgeReason(reason).Valid() {
			t.Errorf("%s reports a reason the enum does not admit: %q", name, reason)
		}
		if queries.KnowledgeReason(reason) == queries.KnowledgeRan {
			t.Errorf("%s reports the search as having run: %v", name, got)
		}
	}
	if none["reason"] == gated["reason"] {
		t.Errorf("no backend and an unscoped backend share one reason: %q", none["reason"])
	}
	if unconfigured["reason"] == none["reason"] {
		t.Errorf("no company and no backend share one reason: %q", none["reason"])
	}

}

// EVERY TRACE THIS TURN TOUCHED, and the capped read is exactly why it is
// ASKED rather than derived.
//
// A turn RESUMED on another node after a restart spans more than one trace,
// which is precisely the turn somebody opens this page to understand. The
// client derived the set from the rows it was handed — so a trace whose events
// all fell in the middle a capped read dropped simply vanished, and one button
// labelled "trace" led to half the story with nothing saying a second half
// existed.
func TestATurnNamesEveryTraceItTouchedEvenOnesTheCapDropped(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)

	payload, err := json.Marshal(map[string]any{"turn_id": "resumed", "phase": "execute"})
	if err != nil {
		t.Fatal(err)
	}
	// THE SECOND TRACE IS IN THE MIDDLE, which is the only placement a
	// client-side derivation cannot see: the head read stops at the cap and
	// the recovered ending starts after it, so a trace confined to the rows
	// between them is invisible to anybody counting the rows they got.
	const extra = 60
	total := store.MaxTurnEvents + extra
	middle := store.MaxTurnEvents + extra/2
	recs := make([]store.EventRecord, 0, total)
	for i := range total {
		trace := "trace-first"
		switch {
		case i == middle:
			trace = "trace-resumed"
		case i > middle:
			trace = "trace-third"
		}
		recs = append(recs, store.EventRecord{
			ID:   fmt.Sprintf("e-%04d", i),
			Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Second),
			Category: "lifecycle", Actor: "PM", TraceID: trace, Payload: payload,
		})
	}
	storetest.WriteEvents(t, log, recs)

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "resumed"}))
	traces := stringList(t, got["trace_ids"])
	// IN FIRST-APPEARANCE ORDER, which is the order a reader follows them
	// in: the trace the turn started under comes first.
	want := []string{"trace-first", "trace-resumed", "trace-third"}
	if !slices.Equal(traces, want) {
		t.Fatalf("trace_ids = %v, want %v — the middle one is the trace a "+
			"client-side derivation loses to the cap", traces, want)
	}
}

// A TURN WITH NO TRACE AT ALL ANSWERS AN EMPTY LIST, never null: a client
// rendering `trace_ids.length` should not have to guard the field as well, and
// an event published under an empty trace context — which `events.New` takes
// as given, and several publishers pass — carries no trace id.
func TestATurnWithNoTracesAnswersAnEmptyList(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	payload, err := json.Marshal(map[string]any{"turn_id": "untraced"})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "e-1", Type: "turn_completed", Time: time.Now().UTC().Add(-time.Minute),
		Category: "lifecycle", Actor: "PM", Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "untraced"}))
	if got["trace_ids"] == nil {
		// AN EMPTY LIST, never null: a client rendering `.length` on the
		// field should not have to guard the field as well.
		t.Fatal("trace_ids is null on a turn whose events carry no trace")
	}
	if traces := stringList(t, got["trace_ids"]); len(traces) != 0 {
		t.Errorf("trace_ids = %v on a turn whose events carry none", traces)
	}
}

// stringList reads a JSON list of strings off an answer, since the helper above
// round-trips through the wire — which is the shape a client actually sees.
//
// Not `strings`, which is the standard package this file also uses.
func stringList(t *testing.T, v any) []string {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("%#v is not a list", v)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("%#v is not a string", item)
		}
		out = append(out, s)
	}
	return out
}

// THE WINDOW IS A FILTER AND NOT THE CURSOR, and `turn_id` was declared,
// documented against migration 0015, and unaskable.
//
// `store.ListQuery` carried `TurnID` and the reader filtered on it, and no
// surface ever passed one — so "every event of this turn" was answerable by
// the store and reachable from nowhere. `since`/`until` did not exist at all,
// which left a reader scrubbing a time range paging backwards through history
// until they found it.
func TestTheEventListTakesATurnAndAWindow(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	// RELATIVE TO NOW, because the log's own history window bounds every
	// read: a fixed date far enough in the past is outside it, and the
	// window filter under test would then be checked against a read that
	// was already empty.
	base := time.Now().UTC().Truncate(time.Second)

	for i, e := range []struct {
		id    string
		turn  string
		delta time.Duration
	}{
		{"e-old", "turn-a", -3 * time.Hour},
		{"e-mid", "turn-a", -2 * time.Hour},
		{"e-new", "turn-b", -1 * time.Hour},
	} {
		// THE TAG, not a field: `turn_id` is a promoted COLUMN the
		// writer derives from the event's own tags and payload, so a
		// record does not carry one directly.
		if err := log.Append(t.Context(), store.EventRecord{
			ID: e.id, Type: "agent_phase_completed", Time: base.Add(e.delta),
			Category: "lifecycle", Actor: "PM",
			Tags: map[string]string{"turn_id": e.turn},
		}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	src := queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}

	ids := func(params map[string]any) []string {
		t.Helper()
		got := asMap(t, answer(t, src, "events", params))
		out := []string{}
		for _, row := range rows(t, got["events"]) {
			out = append(out, fmt.Sprint(row["id"]))
		}
		return out
	}

	// ONE TURN, which is the filter that existed and could not be asked.
	if got := ids(map[string]any{"turn_id": "turn-a"}); !slices.Equal(got,
		[]string{"e-mid", "e-old"}) {

		t.Errorf("turn_id=turn-a gave %v, want the turn's two events newest first", got)
	}

	// A HALF-OPEN WINDOW: since is inclusive, until is not. The boundary is
	// what makes two adjacent windows cover a range without double-counting
	// the row on the seam.
	since := base.Add(-2 * time.Hour).Format(time.RFC3339)
	until := base.Add(-1 * time.Hour).Format(time.RFC3339)
	if got := ids(map[string]any{"since": since, "until": until}); !slices.Equal(got,
		[]string{"e-mid"}) {

		t.Errorf("[%s, %s) gave %v, want only the row on the lower bound",
			since, until, got)
	}

	// EACH SIDE IS OPTIONAL, because an instant nobody named is unbounded
	// rather than midnight in 1970.
	if got := ids(map[string]any{"since": since}); !slices.Equal(got,
		[]string{"e-new", "e-mid"}) {

		t.Errorf("since alone gave %v, want everything from the bound on", got)
	}
}

// A WINDOW THAT NAMES NO ROWS IS REFUSED rather than answered empty. The
// interval is half-open, so `until <= since` is not a narrow window — it is an
// empty one, and a reader who typed their bounds the wrong way round is told
// rather than shown a company that did nothing.
func TestAnInvertedWindowIsRefusedRatherThanAnsweredEmpty(t *testing.T) {
	t.Parallel()
	src := queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(openStore(t).Events())}
	_, err := askTranscripts(t, src, "events", map[string]any{
		"since": "2026-04-16T12:00:00Z",
		"until": "2026-04-16T11:00:00Z",
	})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("an inverted window answered %v, want bad params", err)
	}
	// AND AN UNPARSEABLE BOUND NAMES THE PARAMETER, because a silently
	// dropped one is a read that answers a different question than the one
	// asked.
	if _, err := askTranscripts(t, src, "events", map[string]any{
		"since": "last tuesday",
	}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("an unparseable since answered %v, want bad params", err)
	}
}

// `failed` IS THREE-VALUED, and the third value is the default.
//
// nil is every turn, true is the ones that carried a failure, false is the
// ones that did not. Folding the absent case into `false` would make an
// unparameterised list hide every failing turn — which is the one an operator
// opens this screen for.
func TestTheTurnListsFailedFilterIsThreeValued(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)

	seed := func(id string, failed bool) {
		t.Helper()
		tags := map[string]string{"turn_id": id, "agent_role": "PM"}
		if failed {
			tags["failed"] = "true"
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id + "-p0", Type: "agent_phase_completed", Time: base,
			Category: "lifecycle", Actor: "PM", Tags: tags,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("t-ok", false)
	seed("t-bad", true)

	src := queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}
	ids := func(params map[string]any) []string {
		t.Helper()
		got := asMap(t, answer(t, src, "turns", params))
		out := []string{}
		for _, row := range rows(t, got["turns"]) {
			out = append(out, fmt.Sprint(row["turn_id"]))
		}
		slices.Sort(out)
		return out
	}

	if got := ids(nil); !slices.Equal(got, []string{"t-bad", "t-ok"}) {
		t.Errorf("the default gave %v, want every turn — an absent filter is "+
			"not `false`", got)
	}
	if got := ids(map[string]any{"failed": "true"}); !slices.Equal(got, []string{"t-bad"}) {
		t.Errorf("failed=true gave %v", got)
	}
	if got := ids(map[string]any{"failed": "false"}); !slices.Equal(got, []string{"t-ok"}) {
		t.Errorf("failed=false gave %v", got)
	}
	// A VALUE THAT IS NEITHER is refused rather than read as one of them.
	if _, err := askTranscripts(t, src, "turns", map[string]any{"failed": "maybe"}); !errors.Is(
		err, queries.ErrBadParams) {

		t.Errorf("failed=maybe answered %v, want bad params", err)
	}
}

// THE CURSOR IS ECHOED, not left for a client to assemble — the rule the event
// list already follows, because a client building it from the last row's
// fields would be reimplementing the one thing that must not drift. And it is
// echoed ONLY while there is more: a cursor on the last page offered a reader
// "older" onto an empty one and made a count of the rows loaded a floor that
// never closed.
func TestTheTurnListEchoesItsCursorWhileThereIsMore(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	for i, turn := range []string{"t-1", "t-2"} {
		if err := log.Append(t.Context(), store.EventRecord{
			ID: turn + "-p0", Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Minute),
			Category: "lifecycle", Actor: "PM",
			Tags: map[string]string{"turn_id": turn, "agent_role": "PM"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	src := queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}
	cut, _ := answer(t, src, "turns", map[string]any{"limit": 1}).(map[string]any)
	rows, _ := cut["turns"].([]store.Turn)
	if len(rows) != 1 || rows[0].TurnID != "t-2" {
		t.Fatalf("a page of one holds %+v, want the newest turn", rows)
	}
	next, _ := cut["next"].(string)
	if next == "" {
		t.Fatalf("next = %#v on a page cut at one of two turns, want a cursor", cut["next"])
	}
	// AND NOTHING TO RESUME FROM AT THE END, so a client walking the list
	// stops rather than asking for a page that holds nothing.
	rest := asMap(t, answer(t, src, "turns", map[string]any{"before": next}))
	if older, _ := answer(t, src, "turns", map[string]any{"before": next}).(map[string]any); older == nil {
		t.Fatal("the page after the cursor is not an answer")
	} else if rows, _ := older["turns"].([]store.Turn); len(rows) != 1 || rows[0].TurnID != "t-1" {
		t.Errorf("the page after the cursor holds %+v, want the older turn", older["turns"])
	}
	if rest["next"] != nil {
		t.Errorf("next = %#v on the page holding the last turn", rest["next"])
	}
	whole := asMap(t, answer(t, src, "turns", nil))
	if whole["next"] != nil {
		t.Errorf("next = %#v on a page holding every turn", whole["next"])
	}
	empty := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(openStore(t).Events())}, "turns", nil))
	if empty["next"] != nil {
		t.Errorf("next = %#v on an empty page", empty["next"])
	}
}

// TWO TURNS THAT START AT ONE MICROSECOND ARE BOTH ON THE WALK, once each,
// whichever side of a page's cut they fall.
//
// A webhook that wakes two seats starts two turns at one instant. A cursor of
// that instant alone, resumed strictly below it, would skip the second turn.
// The cursor is the instant and the turn's id, and opaque: `next` is handed
// back as `before` as it is, and anything else there is refused rather than
// read as a position.
//
// Mutation: drop the id from the store's keyset (resume strictly below the
// start), and the walk loses one of the two; drop the id from the ORDER BY,
// and which of them a page of one holds is the planner's choice.
func TestTwoTurnsAtOneMicrosecondAreBothOnTheWalk(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	for _, turn := range []string{"t-a", "t-b", "t-c"} {
		start := at
		if turn == "t-c" {
			start = at.Add(-time.Minute)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: turn + "-p0", Type: "agent_phase_completed", Time: start, Category: "lifecycle",
			Tags: map[string]string{"turn_id": turn, "agent_role": "PM"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	src := queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}
	var walked []string
	params := map[string]any{"limit": 1}
	for range 10 {
		page, _ := answer(t, src, "turns", params).(map[string]any)
		rows, _ := page["turns"].([]store.Turn)
		for _, r := range rows {
			walked = append(walked, r.TurnID)
		}
		next, _ := page["next"].(string)
		if next == "" {
			break
		}
		params = map[string]any{"limit": 1, "before": next}
	}
	if !slices.Equal(walked, []string{"t-b", "t-a", "t-c"}) {
		t.Errorf("walking pages of one listed %v, want t-b and t-a — one microsecond, the higher id "+
			"first — and then t-c, each once", walked)
	}
	for _, before := range []string{at.Format(time.RFC3339Nano), "not-a-cursor", "dC1h"} {
		if _, err := registryOver(t, src).Answer(everyGrant(t), "turns",
			map[string]any{"before": before}); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("before=%q answered %v, want bad params — a cursor no page handed out", before, err)
		}
	}
}

// THE TURN SCREEN SAYS WHICH ATTEMPT IT IS SHOWING.
//
// A turn id names one RUN (ADR-0017), so a trigger that failed without
// reaching outside the engine and was redelivered is several turns — and this
// screen is the destination of every deep link in the product. Landing on one
// of them with nothing saying the other exists is how a reader concludes the
// company did the work twice, or that it failed when the next attempt
// succeeded.
func TestATurnNamesEveryAttemptAtItsTrigger(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Minute)

	write := func(id, kind, run, key string, at time.Time) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"turn_id": run, "work_key": key, "phase": "execute",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id, Type: kind, Time: at, Category: "lifecycle", Actor: "CEO",
			Tags: map[string]string{
				"turn_id": run, "work_key": key, "agent_role": "CEO",
			},
			Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Two attempts at one trigger, and an unrelated turn that must not join.
	write("a", "agent_phase_completed", "run-1", "wk-1", base)
	write("b", "agent_phase_completed", "run-2", "wk-1", base.Add(2*time.Minute))
	write("c", "agent_phase_completed", "run-9", "wk-2", base.Add(3*time.Minute))

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "run-2"}))

	if got["work_key"] != "wk-1" {
		t.Errorf("work_key = %v, want the trigger both attempts share — a key read "+
			"off a field the read path never fills answers this for no turn at all",
			got["work_key"])
	}
	attempts := rows(t, got["attempts"])
	if len(attempts) != 2 {
		t.Fatalf("%d attempts, want both runs of wk-1 and not the other trigger's: %v",
			len(attempts), attempts)
	}
	// OLDEST FIRST, because "attempt 2 of 2" counts from the one that ran
	// first however the listing was ordered.
	if attempts[0]["turn_id"] != "run-1" || attempts[1]["turn_id"] != "run-2" {
		t.Errorf("attempts = %v, want run-1 then run-2", attempts)
	}
}

// turnsListedOutOfStart is the fleet's history with its pages of turns in an
// order other than by start, as a fleet's are when a turn's earliest half is on
// a node that does not list it: ordered where each turn is listed.
type turnsListedOutOfStart struct{ *eventfan.Fleet }

func (f turnsListedOutOfStart) Turns(ctx context.Context, q store.TurnQuery) (
	eventfan.TurnPage, eventfan.Coverage, error,
) {
	page, coverage, err := f.Fleet.Turns(ctx, q)
	slices.SortFunc(page.Turns, func(a, b store.Turn) int { return a.StartedAt.Compare(b.StartedAt) })
	return page, coverage, err
}

// AND THE ATTEMPTS ARE COUNTED BY START, whatever order the list is in.
//
// A fleet pages its turns by where each is LISTED, which is not where it began
// for a turn whose earliest half no node lists — so a turn's attempts read off
// a list reversed could count a later attempt first. The list here comes back
// oldest first, the reverse of the order the attempts were read as.
//
// Mutation: read the attempts as the list reversed, and run-2 is attempt 1.
func TestATurnsAttemptsAreCountedByTheirStart(t *testing.T) {
	t.Parallel()
	log := openStore(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	for i, run := range []string{"run-1", "run-2", "run-3"} {
		if err := log.Append(t.Context(), store.EventRecord{
			ID: run, Type: "agent_phase_completed", Time: base.Add(time.Duration(i) * time.Minute),
			Category: "lifecycle", Actor: "CEO",
			Tags:    map[string]string{"turn_id": run, "work_key": "wk-1", "agent_role": "CEO"},
			Payload: []byte(`{"turn_id":"` + run + `","work_key":"wk-1","phase":"execute"}`),
		}); err != nil {
			t.Fatal(err)
		}
	}
	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: turnsListedOutOfStart{fleetOf(log)}}, "turn",
		map[string]any{"turn_id": "run-2"}))
	var order []any
	for _, attempt := range rows(t, got["attempts"]) {
		order = append(order, attempt["turn_id"])
	}
	if !slices.Equal(order, []any{"run-1", "run-2", "run-3"}) {
		t.Errorf("attempts = %v, want run-1, run-2, run-3 — oldest first by start", order)
	}
}

// AND A TURN WITH NO WORK KEY SAYS SO rather than claiming every other
// unkeyed turn as an attempt at itself.
func TestATurnWithNoWorkKeyClaimsNoAttempts(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	payload, err := json.Marshal(map[string]any{"turn_id": "run-1", "phase": "execute"})
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "a", Type: "agent_phase_completed", Time: time.Now().UTC().Add(-time.Minute),
		Category: "lifecycle", Actor: "CEO",
		Tags:    map[string]string{"turn_id": "run-1", "agent_role": "CEO"},
		Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "run-1"}))
	if got["work_key"] != "" {
		t.Errorf("work_key = %v, want empty", got["work_key"])
	}
	if n := len(rows(t, got["attempts"])); n != 0 {
		t.Errorf("%d attempts for a turn with no trigger key, want none", n)
	}
}

// AND A TURN OLDER THAN THE TURN LIST'S DEFAULT WINDOW STILL NAMES ITS OWN
// ATTEMPTS.
//
// The two halves of this answer are read through different windows: the rows
// come from store.EventLog.Turn, which floors at store.EventHistory — thirty
// days — while the attempts come from the turns LISTING, whose query takes
// DefaultTurnDays when asked for nothing, which is a week. Left implicit, a
// turn between eight and thirty days old found its work key on its own rows
// and then reported no attempt at all, not even the one being read: the
// screen said "attempt ? of 0" about a turn it was displaying.
func TestAnOldTurnStillNamesItsAttempts(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	// PAST DefaultTurnDays AND INSIDE EventHistory, which is the only band
	// where the two windows disagree.
	base := time.Now().UTC().Add(-10 * 24 * time.Hour)

	write := func(id, run, key string, at time.Time) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{
			"turn_id": run, "work_key": key, "phase": "execute",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(t.Context(), store.EventRecord{
			ID: id, Type: "agent_phase_completed", Time: at,
			Category: "lifecycle", Actor: "CEO",
			Tags: map[string]string{
				"turn_id": run, "work_key": key, "agent_role": "CEO",
			},
			Payload: payload,
		}); err != nil {
			t.Fatal(err)
		}
	}
	write("a", "run-1", "wk-1", base)
	write("b", "run-2", "wk-1", base.Add(2*time.Minute))

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)}, "turn",
		map[string]any{"turn_id": "run-2"}))

	if got["work_key"] != "wk-1" {
		t.Fatalf("work_key = %v, want wk-1", got["work_key"])
	}
	attempts := rows(t, got["attempts"])
	if len(attempts) != 2 {
		t.Fatalf("%d attempts for a turn ten days old, want both runs — the "+
			"detail read reaches thirty days back and the attempts read must "+
			"reach as far: %v", len(attempts), attempts)
	}
}

// AND THE TWO HALVES ARE READ AT ONE INSTANT.
//
// The turn's rows and its attempts are two fleet reads, each reading the
// fleet's clock, so the attempts' history horizon could sit higher and a turn
// shown on the page be missing from its own attempts. The fleet's clock here
// steps two seconds per reading, and the turn's one row sits a second above
// the first reading's horizon: inside the detail read, under any later one's.
//
// Mutation: drop `At` from the attempts query in [queries.Sources] (insight.go)
// and the turn reports no attempt at all, not even itself.
func TestATurnAndItsAttemptsAreReadAtOneInstant(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	first := time.Now().UTC().Add(-time.Hour)
	var readings atomic.Int64
	fleet := eventfan.Solo("node-a", log, fleettime.New(nil, nil))
	fleet.FleetTime = fleettime.New(func() time.Time {
		return first.Add(time.Duration(readings.Add(1)-1) * 2 * time.Second)
	}, nil)
	// To the microsecond, which is what the log stores.
	at := first.Add(-store.EventHistory).Add(time.Second).Truncate(time.Microsecond)
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "a", Type: "agent_phase_completed", Time: at,
		Category: "lifecycle", Actor: "CEO",
		Tags:    map[string]string{"turn_id": "run-1", "work_key": "wk-1", "agent_role": "CEO"},
		Payload: []byte(`{"turn_id":"run-1","work_key":"wk-1","phase":"execute"}`),
	}); err != nil {
		t.Fatal(err)
	}

	got := asMap(t, answer(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet}, "turn",
		map[string]any{"turn_id": "run-1"}))

	if n := len(rows(t, got["events"])); n != 1 {
		t.Fatalf("%d events, want the turn's one row — it is inside the horizon the "+
			"page was read at", n)
	}
	attempts := rows(t, got["attempts"])
	if len(attempts) != 1 || attempts[0]["turn_id"] != "run-1" {
		t.Fatalf("attempts = %v, want the turn being read — its attempts were asked at a "+
			"later instant than its rows", attempts)
	}
	if started := attempts[0]["started_at"]; started != at.Format(time.RFC3339Nano) {
		t.Errorf("the attempt starts at %v, want %s — the row the page shows", started,
			at.Format(time.RFC3339Nano))
	}
}

// modalSearcher is a wired, searchable backend that records the mode it was
// asked for and answers the outcome it is given.
type modalSearcher struct {
	asked   *knowledge.Mode
	outcome knowledge.Outcome
}

func (modalSearcher) Backend() string                             { return "native" }
func (modalSearcher) CanSearch(*org.Role, *org.Organization) bool { return true }
func (s modalSearcher) Search(_ context.Context, q knowledge.Query) knowledge.Result {
	*s.asked = q.Mode
	return knowledge.Result{
		Hits:    []knowledge.Hit{{PageID: "p1", Title: "Deploy runbook"}},
		Outcome: s.outcome,
	}
}

// AN EMPTY PHRASE IS THE PROBE: the searcher is still asked, so the answer
// carries which modes it serves and why the asked one would degrade — the
// facts a screen needs to offer the modes before anybody types. It used to
// return before asking, so every mode looked available until the first
// search came back degraded.
func TestAnEmptyKnowledgeSearchCarriesTheModes(t *testing.T) {
	t.Parallel()
	var asked knowledge.Mode
	searcher := modalSearcher{asked: &asked, outcome: knowledge.Outcome{
		Modes:    []knowledge.Mode{knowledge.ModeKeyword},
		Degraded: knowledge.DegradedNoEmbeddings,
		Coverage: knowledge.Coverage{Nodes: []knowledge.NodeCoverage{}},
	}}
	sources := queries.Sources{FleetTime: fleettime.New(nil, nil),
		Knowledge: func() knowledge.Searcher { return searcher },
		Company:   companySource(t, &config.Company{Name: "Acme"}),
	}
	got := asMap(t, answer(t, sources, "knowledge", map[string]any{"q": "", "mode": "semantic"}))
	if asked != knowledge.ModeSemantic {
		t.Errorf("the probe asked %q, want the mode it was given", asked)
	}
	modes, _ := got["modes"].([]any)
	if len(modes) != 1 || modes[0] != "keyword" || got["degraded"] != "no_embeddings" {
		t.Errorf("the probe answered modes=%v degraded=%v, want [keyword] and no_embeddings",
			got["modes"], got["degraded"])
	}
	if hits, _ := got["hits"].([]any); len(hits) != 0 {
		t.Errorf("an empty phrase answered %d hits, want none", len(hits))
	}
}

// KNOWLEDGE HONOURS THE MODE AND SAYS WHAT IT SERVED AND COVERED.
//
// A partial fan-out used to be a log line on the coordinating node, so this
// answer drew two thirds of the corpus as the company's whole answer; and a
// hybrid search with no embeddings provider was a keyword search presented as
// hybrid. Both now ride in the answer, in the fields a screen reads.
func TestKnowledgeHonoursTheModeAndCarriesItsOutcome(t *testing.T) {
	t.Parallel()
	var asked knowledge.Mode
	searcher := modalSearcher{asked: &asked, outcome: knowledge.Outcome{
		ServedMode: knowledge.ModeSemantic,
		Modes:      knowledge.Modes,
		Degraded:   knowledge.DegradedSemanticPartial,
		Coverage: knowledge.Coverage{
			Nodes:          []knowledge.NodeCoverage{{ID: "n1", Answered: true}, {ID: "n2", Error: "gone"}},
			BucketsMissing: 32,
		},
	}}
	sources := queries.Sources{FleetTime: fleettime.New(nil, nil),
		Knowledge: func() knowledge.Searcher { return searcher },
		Company:   companySource(t, &config.Company{Name: "Acme"}),
	}
	got := asMap(t, answer(t, sources, "knowledge",
		map[string]any{"q": "deploy", "mode": "semantic"}))
	if asked != knowledge.ModeSemantic {
		t.Errorf("the searcher was asked %q, want semantic", asked)
	}
	if got["served_mode"] != "semantic" || got["degraded"] != "semantic_partial" ||
		got["mode"] != "semantic" {
		t.Errorf("mode=%v served_mode=%v degraded=%v", got["mode"], got["served_mode"], got["degraded"])
	}
	// ON THE WIRE, as a screen reads it: the fleet shape plus the one
	// figure a bucket-divided search has.
	cov, _ := got["coverage"].(map[string]any)
	nodes, _ := cov["nodes"].([]any)
	if cov["complete"] != false || cov["buckets_missing"] != float64(32) || len(nodes) != 2 {
		t.Errorf("coverage = %#v, want the partial one the searcher reported", got["coverage"])
	}

	// NO MODE IS HYBRID, and an unknown one is refused rather than run as
	// the default — that would answer a question nobody asked.
	_ = asMap(t, answer(t, sources, "knowledge", map[string]any{"q": "deploy"}))
	if asked != knowledge.ModeHybrid {
		t.Errorf("a search naming no mode was asked %q, want hybrid", asked)
	}
	r := queries.NewRegistry()
	queries.Register(r, sources)
	if _, err := r.Answer(everyGrant(t), "knowledge",
		map[string]any{"q": "deploy", "mode": "meaning"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("an unknown mode answered %v, want bad params", err)
	}
}

// A PHRASE PAST THE SEARCH BOUND IS REFUSED AS BAD PARAMS on both ranked
// searches — naming the parameter, the size and the limit, in the class a
// caller tests for — and never reaches a searcher. Left to the search, the
// knowledge one would answer "could not be searched", which is best effort's
// sentence for a backend that did not answer, and send the reader back to try
// the same paste again.
func TestALongSearchPhraseIsRefusedNamingTheLimit(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("p", knowledge.MaxQueryBytes+1)
	refused := func(route string, err error) {
		t.Helper()
		if !errors.Is(err, queries.ErrBadParams) || !errors.Is(err, knowledge.ErrQueryTooLong) {
			t.Fatalf("%s: a %d-byte phrase answered %v, want bad params of the query-too-long class",
				route, len(long), err)
		}
		want := fmt.Sprintf("q is %d bytes, and a search takes at most %d", len(long), knowledge.MaxQueryBytes)
		if detail := queries.RefusalDetail(err); !strings.HasPrefix(detail, want) {
			t.Errorf("%s: the refusal reads %q, want it to begin %q", route, detail, want)
		}
	}

	w := &stubWork{}
	_, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{}, WorkSearch: w},
		"work_search", map[string]any{"q": long})
	refused("work_search", err)
	if w.searchText != "" {
		t.Error("work_search: a refused phrase still reached the search")
	}

	var asked knowledge.Mode
	sources := queries.Sources{FleetTime: fleettime.New(nil, nil),
		Knowledge: func() knowledge.Searcher { return modalSearcher{asked: &asked} },
		Company:   companySource(t, &config.Company{Name: "Acme"}),
	}
	r := queries.NewRegistry()
	queries.Register(r, sources)
	_, err = r.Answer(everyGrant(t), "knowledge", map[string]any{"q": long})
	refused("knowledge", err)
	if asked != "" {
		t.Error("knowledge: a refused phrase still reached the searcher")
	}
	// AT THE BOUND it is a search on both.
	at := strings.Repeat("p", knowledge.MaxQueryBytes)
	if _, err := askNative(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Work: &stubWork{}, WorkSearch: w},
		"work_search", map[string]any{"q": at}); err != nil {
		t.Errorf("work_search at the bound: %v", err)
	}
	if _, err := r.Answer(everyGrant(t), "knowledge", map[string]any{"q": at}); err != nil {
		t.Errorf("knowledge at the bound: %v", err)
	}
}

// countingSearcher is a wired, searchable backend that counts what it is
// asked, so a case can prove a caller was answered without a search.
type countingSearcher struct{ calls *atomic.Int32 }

func (countingSearcher) Backend() string                             { return "native" }
func (countingSearcher) CanSearch(*org.Role, *org.Organization) bool { return true }
func (s countingSearcher) Search(context.Context, knowledge.Query) knowledge.Result {
	s.calls.Add(1)
	return knowledge.Result{Hits: []knowledge.Hit{{PageID: "p1", Title: "Deploy runbook"}}}
}

// THE KNOWLEDGE QUESTION SEARCHES PAGES, AND ONLY FOR SOMEBODY WHO HOLDS THE
// KNOWLEDGE BASE (ADR-0033). Everybody may ask it; a hit is a page, so a caller
// holding Worklet alone is answered `available: false` with the reason
// `no_access` and never searched for — a screen says their access leaves the
// pages out, not that the company wrote nothing down — and a caller holding
// neither app is refused naming both, since nothing it searches is theirs.
//
// Mutation: drop the knowledge check and the tracker-only caller is handed a
// page; drop the refusal and the caller holding nothing is answered.
func TestTheKnowledgeQuestionSearchesPagesOnlyWithDoclet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		holding  []iam.Grant
		searched bool
		refused  bool
	}{
		{"the knowledge base", []iam.Grant{iam.GrantDoclet}, true, false},
		{"an admin", []iam.Grant{iam.GrantAdmin}, true, false},
		{"the tracker alone", []iam.Grant{iam.GrantWorklet}, false, false},
		{"neither app", nil, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			sources := queries.Sources{FleetTime: fleettime.New(nil, nil),
				Knowledge: func() knowledge.Searcher { return countingSearcher{calls: &calls} },
				Company:   companySource(t, &config.Company{Name: "Acme"}),
			}
			r := queries.NewRegistry()
			queries.Register(r, sources)
			got, err := r.Answer(asking(t, c.holding...), "knowledge",
				map[string]any{"q": "deploy"})
			if c.refused {
				var refusal *queries.Refusal
				both := []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}
				if !errors.As(err, &refusal) || !slices.Equal(refusal.Grants, both) {
					t.Fatalf("answered %v, want a refusal naming the two apps it "+
						"searches, %v", err, both)
				}
				if calls.Load() != 0 {
					t.Error("a refused caller was searched for")
				}
				return
			}
			if err != nil {
				t.Fatalf("knowledge: %v", err)
			}
			answer := asMap(t, got)
			hits, _ := answer["hits"].([]any)
			if searched := calls.Load() > 0; searched != c.searched {
				t.Errorf("searched: %v, want %v", searched, c.searched)
			}
			if c.searched {
				if len(hits) != 1 || answer["available"] != true {
					t.Errorf("a Doclet holder was answered %v", answer)
				}
				return
			}
			reason := queries.KnowledgeReason(fmt.Sprint(answer["reason"]))
			if len(hits) != 0 || answer["available"] != false ||
				reason != queries.KnowledgeNoAccess || !reason.Valid() {
				t.Errorf("a Worklet-only caller was answered %v, want no hits, "+
					"available false and the no_access reason", answer)
			}
			if !strings.Contains(fmt.Sprint(answer["note"]), "Doclet") {
				t.Errorf("the note %q does not say which access is missing", answer["note"])
			}
		})
	}
}
