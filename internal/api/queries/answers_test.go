package queries_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/tokens"
	"github.com/crewlet/crewlet/internal/usage"
)

// openStore is a data node's two estates, opened from the binary's migrated
// image: what is under test here is the answers, and a fresh file per case
// replayed every migration of both estates behind one process-wide lock.
func openStore(t *testing.T) *store.DB {
	t.Helper()
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "q.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedEvents writes n rows, oldest first, in one transaction (see
// [storetest.WriteEvents]).
func seedEvents(t *testing.T, log *store.EventLog, n int, mutate func(int, *store.EventRecord)) {
	t.Helper()
	// Relative to NOW, not a literal date: List filters on the store's
	// retention window, so a fixture dated in the past — which every
	// fixture with a literal date eventually is — is outside it and the
	// listing comes back empty for a reason that has nothing to do with
	// what is under test. Trace has no such filter, which is exactly how
	// this hid: the trace cases passed while the listings did not.
	base := time.Now().UTC().Add(-time.Hour)
	recs := make([]store.EventRecord, 0, n)
	for i := range n {
		rec := store.EventRecord{
			ID:       "e" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			Type:     "agent_phase_started",
			Source:   "engine",
			Time:     base.Add(time.Duration(i) * time.Second),
			Category: "task",
			Actor:    "Lead",
			Summary:  "did a thing",
			TraceID:  "tr-1",
			Payload:  json.RawMessage(`{"role":"Lead"}`),
		}
		if mutate != nil {
			mutate(i, &rec)
		}
		recs = append(recs, rec)
	}
	storetest.WriteEvents(t, log, recs)
}

// fleetOf is one store read as the fleet it is: a node alone, with nobody
// else to ask, so every answer is the store's with a complete coverage.
func fleetOf(log *store.EventLog) *eventfan.Fleet {
	return eventfan.Solo("node-a", log, fleettime.New(nil, nil))
}

func registryOver(t *testing.T, s queries.Sources) *queries.Registry {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, s)
	return r
}

// askRaw returns the answer as it came back, for the surfaces that answer with
// a typed value rather than a map.
func askRaw(t *testing.T, r *queries.Registry, what string, params map[string]any) any {
	t.Helper()
	got, err := r.Answer(everyGrant(t), what, params)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return got
}

func ask(t *testing.T, r *queries.Registry, what string, params map[string]any) map[string]any {
	t.Helper()
	got, err := r.Answer(everyGrant(t), what, params)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	out, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("%s answered %T, want a map", what, got)
	}
	return out
}

// --- what a registry without a source answers ---------------------------- //

func TestAQuestionWithNoSourceIsNotRegistered(t *testing.T) {
	t.Parallel()
	// Unknown rather than a failure, which is the honest answer for a
	// source the registry was never given (a company on the vendor tracker
	// has no Worklet board), and distinct from an empty one: a dashboard
	// drawing "no events" for "nothing here reads the event log" would
	// report a quiet company that is not quiet.
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil)})
	// EXCEPT THE ONES WHOSE SOURCE IS THE CALLER. `viewer` answers who
	// presented this credential, which is a fact about the request rather
	// than about anything this process was wired with — so a node with no
	// sources at all still answers it, and answers "no seat", which is what
	// lets a screen say what to bind instead of looking broken. And
	// `references`, whose source is this registry's own questions: on a node
	// with none, every reference a page draws is answered closed.
	if got := r.Names(); !slices.Equal(got, []string{"references", "viewer"}) {
		t.Errorf("names = %v, want only the caller's own questions", got)
	}
	if _, err := r.Answer(everyGrant(t), "events", nil); !errors.Is(err, queries.ErrUnknown) {
		t.Errorf("err = %v, want ErrUnknown", err)
	}
}

func TestEachSourceRegistersItsOwnQuestions(t *testing.T) {
	t.Parallel()
	state := livestate.New()
	db := openStore(t)

	// ALWAYS REGISTERED, whatever this process has: a credential is
	// presented to a node with no sources at all, and "this token resolves
	// to no seat" is the answer the screen needs in order to say what to
	// bind. Named here so adding another is a deliberate edit to this list
	// rather than a silent shift in every count below.
	//
	// THE EXACT SET, never a count with the names in a comment beside it.
	// That was the shape here and it had already drifted: `turns` was
	// registered, the comment still said five, and the number it compared
	// against was the old one — so the registration this case exists to
	// notice went unnoticed, and the failure it eventually produced named a
	// number rather than the question that had appeared.
	for _, c := range []struct {
		what    string
		sources queries.Sources
		names   []string
	}{
		// `viewer` answers who presented this credential, which is a fact
		// about the REQUEST rather than about anything this process was
		// wired with; `references` asks this registry's own questions.
		{"a node with no sources at all", queries.Sources{FleetTime: fleettime.New(nil, nil)}, []string{"references", "viewer"}},
		{"the live projection alone", queries.Sources{FleetTime: fleettime.New(nil, nil), State: state},
			[]string{"agent", "live_call", "references", "tokens", "viewer"}},
		// `turn` is what made "everything that happened in this unit of
		// work" askable at all (see migration 0015); `turns` is the list
		// of them, which the dashboard used to fake by paging the raw
		// feed; `phases` is the company-wide phase record WITH its
		// payloads, which the event listing deliberately cannot serve;
		// `event_series` is the log's own time axis, which a page of
		// rows has no dimension for; and `changes` is what moved, which the
		// log holds as records of three types a listing asks for one at a time.
		{"the fleet's history alone", queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())},
			[]string{"changes", "event", "event_series", "events", "phases", "references",
				"trace", "turn", "turns", "viewer"}},
		// `token_series` is the spend with a time axis, which the
		// breakdown has no dimension for — folded from the usage domain's
		// company days, a source of its own rather than the fleet's turn
		// detail; `seat_activity` is every seat's turns over those same
		// days, summed across nodes. `company_feed` because the schedules'
		// runs are one of the halves it merges, and a feed of only those
		// is still the feed: it is registered wherever any half is. And
		// `schedule_runs` because one schedule's fires, and what became
		// of each, are those same replicated rows.
		{"the usage domain alone", queries.Sources{FleetTime: fleettime.New(nil, nil), Usage: usage.Reader{Estate: db.Replicated()}},
			[]string{"company_feed", "page_reads", "references", "schedule_runs", "seat_activity",
				"token_series", "turn_outcomes", "viewer"}},
		{"all of them", queries.Sources{FleetTime: fleettime.New(nil, nil),
			State: state, Events: fleetOf(db.Events()), Usage: usage.Reader{Estate: db.Replicated()},
		}, []string{"agent", "changes", "company_feed", "event", "event_series", "events", "live_call",
			"page_reads", "phases", "references", "schedule_runs", "seat_activity", "token_series",
			"tokens", "trace", "turn", "turn_outcomes", "turns", "viewer"}},
	} {
		if got := registryOver(t, c.sources).Names(); !slices.Equal(got, c.names) {
			t.Errorf("%s answers\n  %v\nwant\n  %v", c.what, got, c.names)
		}
	}
}

// --- the projection questions -------------------------------------------- //

// namesakes is a company whose two agent seats share the NAME "Engineer" —
// legal, since a name is prose — and the agent id each one's events carry.
func namesakes(t *testing.T) (*config.Company, map[string]string) {
	t.Helper()
	cfg := parsed(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: Engineer
    handle: ada
    llm: p
  - name: Engineer
    handle: bob
    llm: p
`)
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	ids := map[string]string{}
	for _, handle := range []string{"ada", "bob"} {
		id, ok := organization.AgentIDFor(organization.AgentSeatByHandle(handle))
		if !ok {
			t.Fatalf("%s is no agent seat in this fixture", handle)
		}
		ids[handle] = id.String()
	}
	return cfg, ids
}

// A SEAT'S CALL IN FLIGHT IS ANSWERED WHOLE, by its agent id: every heavy
// field an `agents` push may leave out, and the versions they are at — what a
// tab that missed a push asks for. A seat with nothing in flight is null, not
// an error, and its namesake's call is never its own: the two seats share a
// NAME, which is what the projection was keyed by when bob's tab was answered
// ada's call.
func TestLiveCallAnswersOneSeatsCallWhole(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	state := livestate.New()
	state.Apply(&livestate.Envelope{
		ID: "e1", Type: "agent_turn_progress", Timestamp: "2026-06-14T12:00:00Z", Category: "task",
		Payload: map[string]any{
			"agent_id": ids["ada"], "role": "Engineer", "turn_id": "tn-1", "phase": "execute",
			"iteration": float64(0), "round_num": float64(-1), "prompt": "fix the build",
			"prompt_messages": []any{map[string]any{"role": "system", "content": "you are the lead"}},
		},
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: state, Company: companySource(t, cfg)})

	got := ask(t, r, "live_call", map[string]any{"agent_id": ids["ada"]})
	calls, _ := got["live_calls"].([]any)
	var call *livestate.LiveCall
	if len(calls) == 1 {
		call, _ = calls[0].(*livestate.LiveCall)
	}
	if got["agent_id"] != ids["ada"] || got["handle"] != "ada" || call == nil ||
		call.Prompt != "fix the build" || len(call.PromptMessages) != 1 || call.Versions.Prompt != 1 {
		t.Fatalf("answer = %+v; want ada's call whole, its prompt at version 1", got)
	}
	namesake := ask(t, r, "live_call", map[string]any{"agent_id": ids["bob"]})
	if calls, _ := namesake["live_calls"].([]any); calls == nil || len(calls) != 0 || namesake["handle"] != "bob" {
		t.Errorf("bob's answer = %+v; want his own seat, with nothing in flight", namesake)
	}
	if _, err := r.Answer(everyGrant(t), "live_call", map[string]any{}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("live_call with no seat = %v; want a bad-params refusal", err)
	}
}

// THE ANSWER CARRIES THE SEAT'S CALL SEQUENCE, an empty list included: it is what
// the tab orders the answer by against the `agents` pushes for the same seat,
// since the answer is computed on its own goroutine and can reach the tab after
// a push generated later ([livestate.Overlay.LiveCallSeq]). An answer for a
// cleared call that carried no sequence could not be told from one read before
// the call it cleared began.
//
// Mutation: answer `live_call_seq` only beside a call, or not at all, and this
// fails.
func TestLiveCallAnswersAtTheSeatsCallSequence(t *testing.T) {
	t.Parallel()
	state := livestate.New()
	call := map[string]any{"agent_id": "a-lead", "turn_id": "tn-1", "phase": "execute", "iteration": float64(0)}
	state.Apply(&livestate.Envelope{
		ID: "e1", Type: "agent_phase_started", Timestamp: "2026-06-14T12:00:00Z", Category: "task", Payload: call,
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: state})

	running := ask(t, r, "live_call", map[string]any{"agent_id": "a-lead"})
	seq := state.AgentOverlay("a-lead").LiveCallSeq
	if calls, _ := running["live_calls"].([]any); len(calls) != 1 || seq == 0 || running["live_call_seq"] != seq {
		t.Fatalf("answer = %+v; want the running call at the overlay's sequence %d", running, seq)
	}

	state.Apply(&livestate.Envelope{
		ID: "e2", Type: "agent_phase_completed", Timestamp: "2026-06-14T12:00:05Z", Category: "task", Payload: call,
	})
	cleared := ask(t, r, "live_call", map[string]any{"agent_id": "a-lead"})
	after := state.AgentOverlay("a-lead").LiveCallSeq
	if calls, _ := cleared["live_calls"].([]any); len(calls) != 0 || after <= seq || cleared["live_call_seq"] != after {
		t.Errorf("answer = %+v; want no call at the clear's sequence %d, past %d", cleared, after, seq)
	}
}

// ONE SEAT'S LIVE STATE, and never its namesake's. The answer is asked by
// handle and read from the projection by agent id; it used to be read by the
// role name, so bob's page showed ada's turn.
func TestAgentAnswersOneSeatsLiveState(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	state := livestate.New()
	state.Apply(&livestate.Envelope{
		ID: "e1", Type: "agent_phase_started", Timestamp: "2026-06-14T12:00:00Z",
		Category: "task", Payload: map[string]any{
			"agent_id": ids["ada"], "role": "Engineer", "turn_id": "tn-1",
		},
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: state, Company: companySource(t, cfg)})

	got := ask(t, r, "agent", map[string]any{"id": "ada"})
	// READ AS A CLIENT READS IT: the overlay reaches a reader through the
	// mask that shapes it for them (livestate's mask.go), so its Go type is
	// the mask's and only its wire shape is the answer.
	if got["live"] == nil || asMap(t, got["live"])["activity"] != string(livestate.ActivityWorking) {
		t.Fatalf("answer = %+v", got)
	}
	if got["agent_id"] != ids["ada"] || got["handle"] != "ada" || got["role"] != "Engineer" {
		t.Errorf("answer names %v / %v / %v, want the seat asked about",
			got["agent_id"], got["handle"], got["role"])
	}
	if other := ask(t, r, "agent", map[string]any{"id": "bob"}); other["live"] != nil {
		t.Errorf("bob's answer carries %+v, which is ada's turn", other["live"])
	}
}

func TestAgentAnswersASeatItHasNeverSeen(t *testing.T) {
	t.Parallel()
	// A seat configured and never spawned is exactly this, and a 404 there
	// would make a healthy new company look broken.
	cfg, _ := namesakes(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: livestate.New(), Company: companySource(t, cfg)})
	got := ask(t, r, "agent", map[string]any{"id": "bob"})
	if got["role"] != "Engineer" || got["live"] != nil {
		t.Errorf("answer = %+v", got)
	}
}

func TestAgentRefusesAHandleNoSeatAnswersTo(t *testing.T) {
	t.Parallel()
	// A dead link, which the client shows as one — not an empty seat
	// wearing whatever name was typed, which is what reading the id as a
	// role name answered.
	cfg, _ := namesakes(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: livestate.New(), Company: companySource(t, cfg)})
	for _, id := range []string{"nobody", "Engineer"} {
		_, err := r.Answer(everyGrant(t), "agent", map[string]any{"id": id})
		if !errors.Is(err, queries.ErrNotFound) {
			t.Errorf("agent %q: err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestAgentNeedsAHandle(t *testing.T) {
	t.Parallel()
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: livestate.New()})
	if _, err := r.Answer(everyGrant(t), "agent", nil); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("err = %v, want ErrBadParams", err)
	}
}

func TestTokensAnswersTheLiveWindow(t *testing.T) {
	t.Parallel()
	projected := time.Date(2026, 6, 14, 12, 30, 0, 0, time.UTC)
	state := livestate.New(livestate.WithClock(func() time.Time { return projected }))
	state.Apply(&livestate.Envelope{
		ID: "p1", Type: "agent_phase_completed", Timestamp: "2026-06-14T12:00:00Z",
		Category: "agent", Payload: map[string]any{
			"role": "Lead", "phase": "plan", "total_tokens": 12,
		},
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: state})

	// THE ROLLUP, not the records. store.js reads `.totals` off this and
	// the spend view reads `.since`/`.until`; a list of raw records fails the
	// first check and is discarded, which left the whole Spend room blank
	// with the numbers sitting in memory the entire time.
	got := askRaw(t, r, "tokens", nil).(tokens.Rollup)
	if got.Totals.TotalTokens != 12 || got.Totals.Calls != 1 {
		t.Errorf("totals = %+v", got.Totals)
	}
	if len(got.ByPhase) != 1 || got.ByPhase[0].Phase != "plan" {
		t.Errorf("by_phase = %+v", got.ByPhase)
	}
	// The window is reported, not assumed: a reader comparing this against
	// a different window on the same screen has to be able to tell them
	// apart, and a number with the wrong label is worse than no label.
	if width := windowWidth(t, got); width != livestate.LiveSpendWindow {
		t.Errorf("window = %s .. %s (%s), want the live window %s",
			got.Since, got.Until, width, livestate.LiveSpendWindow)
	}
	// And it is the window the projection AGED, ending at the projection's
	// clock — never a second read of the registry's, which here is the wall
	// clock, months past the pinned date.
	if want := projected.Format(time.RFC3339); got.Until != want {
		t.Errorf("until = %s, want the projection's clock %s", got.Until, want)
	}
	// The rollup's own freshness: the newest record it counted. A total with
	// no instant beside it cannot be told from a stale one.
	if got.AggregatedThrough != "2026-06-14T12:00:00Z" {
		t.Errorf("aggregated_through = %q", got.AggregatedThrough)
	}
}

// THE ENGINE'S HEALTH IS A PUSH AND NEVER A QUERY.
//
// It was both: the `health` push carried three fields and a `stream` query
// answered the rest, polled by five screens at two cadences of their own, so
// the rail and the panel in front of it could disagree about whether a
// revision had applied for as long as fifteen seconds. The push carries the
// whole body now (`api.Health`), and a question that answered a second copy of
// it would be the second cadence coming back.
//
// Mutation: register `stream` again, gated on any seam, and this fails.
func TestTheEnginesHealthIsAPushAndNeverAQuery(t *testing.T) {
	t.Parallel()
	// EVERY SEAM, so the sweep covers every registration this build has.
	r := registryOver(t, everySeam(t))
	for _, name := range []string{"stream", "health"} {
		if _, err := r.Answer(everyGrant(t), name, nil); !errors.Is(err, queries.ErrUnknown) {
			t.Errorf("%q is answerable as a query (%v): read the health push", name, err)
		}
	}
}

// --- the event log ------------------------------------------------------- //

func TestEventsAnswersAPageNewestFirst(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedEvents(t, db.Events(), 5, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	got := ask(t, r, "events", map[string]any{"limit": float64(3)})
	rows, _ := got["events"].([]store.EventRecord)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want the requested 3", len(rows))
	}
	if !rows[0].Time.After(rows[2].Time) {
		t.Errorf("rows are not newest first: %v .. %v", rows[0].Time, rows[2].Time)
	}
}

func TestAPageEchoesTheCursorToResumeFrom(t *testing.T) {
	t.Parallel()
	// (time, id) is the table's key, and a client assembling it from the
	// last row's fields would be reimplementing the one thing that must
	// not drift.
	db := openStore(t)
	seedEvents(t, db.Events(), 5, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	first := ask(t, r, "events", map[string]any{"limit": float64(2)})
	next, _ := first["next"].(map[string]any)
	if next == nil || next["before_id"] == "" {
		t.Fatalf("no cursor: %+v", first)
	}

	second := ask(t, r, "events", map[string]any{
		"limit": float64(2), "before_id": next["before_id"], "before_time": next["before_time"],
	})
	firstRows, _ := first["events"].([]store.EventRecord)
	secondRows, _ := second["events"].([]store.EventRecord)
	if len(secondRows) == 0 {
		t.Fatal("the second page is empty")
	}
	for _, a := range firstRows {
		for _, b := range secondRows {
			if a.ID == b.ID {
				t.Errorf("the cursor repeated row %s", a.ID)
			}
		}
	}
}

func TestACursorWithoutItsTimestampIsRefused(t *testing.T) {
	t.Parallel()
	// Time alone is not unique — burst writes share a timestamp at
	// microsecond resolution — so a cursor missing half its key would skip
	// or repeat whatever collided with it, silently.
	db := openStore(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})
	_, err := r.Answer(everyGrant(t), "events", map[string]any{"before_id": "e1"})
	if !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("err = %v, want ErrBadParams", err)
	}
}

func TestTheLimitIsClampedNotObeyed(t *testing.T) {
	t.Parallel()
	// Unbounded lets one tab pull the whole event log through a process
	// every other tab shares.
	db := openStore(t)
	seedEvents(t, db.Events(), 20, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	got := ask(t, r, "events", map[string]any{"limit": float64(1 << 20)})
	rows, _ := got["events"].([]store.EventRecord)
	if len(rows) > queries.MaxEventPage {
		t.Errorf("rows = %d, want the ceiling of %d", len(rows), queries.MaxEventPage)
	}
	// And a limit left off is a default, not nothing.
	if rows := ask(t, r, "events", nil)["events"].([]store.EventRecord); len(rows) == 0 {
		t.Error("a query with no limit returned nothing")
	}
}

func TestTheStoresOwnFiltersArePassedThrough(t *testing.T) {
	t.Parallel()
	// A listing this surface filtered itself would page differently from
	// one the store filtered, and the difference shows up as rows that
	// vanish when a reader scrolls.
	//
	// ONE SEAT is narrowed by `seat=<handle>`, resolved through the chart —
	// see TestOneSeatByHandleNarrowsEventsTheAxisAndTurns, which needs a
	// company to resolve against.
	db := openStore(t)
	seedEvents(t, db.Events(), 6, func(i int, rec *store.EventRecord) {
		if i%2 == 0 {
			rec.Type = "agent_turn_completed"
			rec.Actor = "CTO"
		}
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	got := ask(t, r, "events", map[string]any{"type": "agent_turn_completed"})
	rows, _ := got["events"].([]store.EventRecord)
	if len(rows) == 0 {
		t.Fatal("the type filter matched nothing")
	}
	for _, row := range rows {
		if row.Type != "agent_turn_completed" {
			t.Errorf("the type filter let %q through", row.Type)
		}
	}
	byActor := ask(t, r, "events", map[string]any{"actor": "CTO"})["events"].([]store.EventRecord)
	for _, row := range byActor {
		if row.Actor != "CTO" {
			t.Errorf("the actor filter let %q through", row.Actor)
		}
	}
}

func TestAnEmptyPageSaysHistoryIsExhausted(t *testing.T) {
	t.Parallel()
	// A page shorter than the limit does not mean the walk is over when a
	// related-agent filter is set — that filter over-fetches and
	// post-filters — so only a zero-row page ends it. Saying so beats a
	// client inferring it wrongly.
	db := openStore(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	got := ask(t, r, "events", nil)
	if got["exhausted"] != true {
		t.Errorf("an empty page did not report itself exhausted: %+v", got)
	}
	if got["next"] != nil {
		t.Errorf("an empty page offered a cursor: %v", got["next"])
	}

	seedEvents(t, db.Events(), 3, nil)
	if got := ask(t, r, "events", nil); got["exhausted"] != false {
		t.Errorf("a page with rows reported itself exhausted")
	}
}

func TestEventAnswersOneRowWithItsPayload(t *testing.T) {
	t.Parallel()
	// The listing deliberately omits payloads; this is where a reader gets
	// one.
	db := openStore(t)
	seedEvents(t, db.Events(), 1, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	rows := ask(t, r, "events", nil)["events"].([]store.EventRecord)
	got, err := r.Answer(everyGrant(t), "event", map[string]any{"id": rows[0].ID})
	if err != nil {
		t.Fatalf("event: %v", err)
	}
	answer, _ := got.(queries.EventAnswer)
	rec := answer.EventRecord
	if len(rec.Payload) == 0 {
		t.Error("the single-row read carried no payload")
	}
}

func TestEventAndTraceNeedTheirIdentifiers(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})
	for _, what := range []string{"event", "trace"} {
		if _, err := r.Answer(everyGrant(t), what, nil); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s: err = %v, want ErrBadParams", what, err)
		}
	}
}

func TestTraceAnswersEverythingSharingOne(t *testing.T) {
	t.Parallel()
	// OVER TWO STORES, because a trace routinely is: the inbound delivery
	// that started it is written by the node that received it, and the
	// agent work it caused by the node holding the seat.
	fleet, a, b := twoNodes(t)
	seedEvents(t, a, 4, func(i int, rec *store.EventRecord) {
		if i >= 2 {
			rec.TraceID = "tr-2"
		}
	})
	seedEvents(t, b, 1, func(_ int, rec *store.EventRecord) {
		rec.ID = "on-b"
		rec.Time = rec.Time.Add(time.Minute)
	})
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleet})

	got := ask(t, r, "trace", map[string]any{"trace_id": "tr-1"})
	rows, _ := got["events"].([]store.EventRecord)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want the three sharing tr-1 — two on one node, one on "+
			"the other", len(rows))
	}
	for _, row := range rows {
		if row.TraceID != "tr-1" {
			t.Errorf("a row from %q came back", row.TraceID)
		}
	}
	if rows[len(rows)-1].ID != "on-b" {
		t.Errorf("the trace ends at %s, want the other node's later row last — a "+
			"trace is read oldest first across every node", rows[len(rows)-1].ID)
	}
	// A SHORT TRACE IS NOT A CUT ONE, and the flag has to say so explicitly:
	// a client cannot tell an absent field from a false one.
	if got["truncated"] != false {
		t.Errorf("truncated = %#v on a three-event trace", got["truncated"])
	}
}

// A TRACE OF EXACTLY THE CAP IS NOT A TRUNCATED ONE.
//
// `len(rows) == cap` is the inference this replaces, and this is the boundary
// it gets wrong: every row of the trace is on the page, under a caution badge
// saying only the oldest of them are.
func TestATraceOfExactlyTheCapIsNotReportedCut(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	log := db.Events()
	base := time.Now().UTC().Add(-time.Hour)
	recs := make([]store.EventRecord, 0, store.MaxTraceEvents)
	for i := range store.MaxTraceEvents {
		recs = append(recs, store.EventRecord{
			ID: fmt.Sprintf("t-%04d", i), Type: "task_assigned",
			Time:     base.Add(time.Duration(i) * time.Second),
			Category: "task", Actor: "PM", TraceID: "tr-exact",
		})
	}
	storetest.WriteEvents(t, log, recs)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(log)})

	got := ask(t, r, "trace", map[string]any{"trace_id": "tr-exact"})
	if rows, _ := got["events"].([]store.EventRecord); len(rows) != store.MaxTraceEvents {
		t.Fatalf("rows = %d, want the cap %d", len(rows), store.MaxTraceEvents)
	}
	if got["truncated"] != false {
		t.Errorf("truncated = %#v for a trace of exactly the cap; every row "+
			"of it is on the page", got["truncated"])
	}

	// THE CONTROL: one more event and it genuinely is cut.
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "t-9999", Type: "task_assigned",
		Time:     base.Add(time.Duration(store.MaxTraceEvents) * time.Second),
		Category: "task", Actor: "PM", TraceID: "tr-exact",
	}); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, r, "trace", map[string]any{"trace_id": "tr-exact"}); got["truncated"] != true {
		t.Errorf("truncated = %#v for a trace one past the cap", got["truncated"])
	}
}

// budgetsAt is the instant the budgets cases read and charge at.
var budgetsAt = time.Date(2026, time.March, 14, 15, 0, 0, 0, time.UTC)

// chargeAt charges a seat in the windows of budgetsAt, on UTC.
func chargeAt(t *testing.T, f *coordmemory.Fleet, seat string, tokens int, org, seatCaps coord.Caps) coord.Spend {
	t.Helper()
	got, err := f.Charge(t.Context(), coord.ChargeRequest{
		Seat: seat, Tokens: tokens, Windows: coord.WindowsAt(fleettime.New(func() time.Time { return budgetsAt }, nil), time.UTC),
		OrgCaps: org, SeatCaps: seatCaps,
	})
	if err != nil {
		t.Fatalf("charge: %v", err)
	}
	return got
}

// budgetsWire is the budgets answer as a client decodes it.
type budgetsWire struct {
	Timezone     string  `json:"timezone"`
	Durable      bool    `json:"durable"`
	NearFraction float64 `json:"near_fraction"`
	Org          struct {
		Windows []types.BudgetWindow `json:"windows"`
	} `json:"org"`
	Seats []struct {
		AgentID string               `json:"agent_id"`
		Role    string               `json:"role"`
		Handle  string               `json:"handle"`
		Windows []types.BudgetWindow `json:"windows"`
	} `json:"seats"`
}

// askBudgets asks the budgets question and decodes it the way the wire does,
// returning the raw bytes beside it for assertions on what is absent.
func askBudgets(t *testing.T, r *queries.Registry) (budgetsWire, []byte) {
	t.Helper()
	raw, err := json.Marshal(ask(t, r, "budgets", nil))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out budgetsWire
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out, raw
}

// window is one period of a scope's answer, failing the test when it is
// missing.
func window(t *testing.T, ws []types.BudgetWindow, p period.Period) types.BudgetWindow {
	t.Helper()
	for _, w := range ws {
		if w.Period == string(p) {
			return w
		}
	}
	t.Fatalf("no %s window in %+v", p, ws)
	return types.BudgetWindow{}
}

func TestBudgetsStateEveryWindowWithItsCeiling(t *testing.T) {
	t.Parallel()
	// THE CEILING AND THE COUNTER GO TOGETHER, and neither is useful alone:
	// a ceiling with no usage says nothing about how close a company is, and
	// usage with no ceiling says nothing about whether it will be refused.
	// EVERY WINDOW is stated, capped or not, so what a seat spent this week
	// is on the answer even where nothing caps the week — and an uncapped
	// window carries no `limit` at all, never a 0 that reads as full.
	cfg := parsed(t, `
name: Acme
# Ceilings this small are below the executor's launch floor, which a company
# whose seats run an executor may not be; the floor is not this answer's subject.
turn_engine: {executor_min_budget_tokens: 0}
timezone: Europe/Berlin
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
    token_budget: {day: 500, month: 12000}
  - name: Founder
    kind: human
    contact: {atlassian_account_id: acc-f}
token_budget: {week: 10000, month: 40000}
`)
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ceo := organization.AgentSeatByHandle("ceo")
	id, _ := organization.AgentIDFor(ceo)
	budgets := coordmemory.NewFleet()
	if _, err := budgets.Charge(t.Context(), coord.ChargeRequest{
		Seat: coord.AgentScope(id.String()), Tokens: 120, Windows: coord.WindowsAt(fleettime.New(func() time.Time { return budgetsAt }, nil), berlin),
		OrgCaps: coord.Caps(organization.TokenBudget), SeatCaps: coord.Caps(ceo.TokenBudget),
	}); err != nil {
		t.Fatalf("charge: %v", err)
	}

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(func() time.Time { return budgetsAt }, nil),
		State:   livestate.New(),
		Company: companySource(t, cfg),
		Budget:  budgets,
		Now:     func() time.Time { return budgetsAt },
	})
	got, raw := askBudgets(t, r)

	if !got.Durable {
		t.Error("durable = false with a readable counter, so every figure " +
			"below it reads as unmeasured")
	}
	if got.Timezone != "Europe/Berlin" || got.NearFraction != 0.9 {
		t.Errorf("timezone = %q, near_fraction = %v; want Europe/Berlin and 0.9", got.Timezone, got.NearFraction)
	}
	if len(got.Org.Windows) != 3 {
		t.Fatalf("org windows = %+v, want the day, the week and the month", got.Org.Windows)
	}
	for i, p := range period.Periods {
		if got.Org.Windows[i].Period != string(p) {
			t.Errorf("org window %d = %q, want %q: the answer is in day, week, month order", i, got.Org.Windows[i].Period, p)
		}
	}
	if w := window(t, got.Org.Windows, period.Day); w.Used != 120 || w.Limit != nil || w.State != types.BudgetOK ||
		w.Window != "2026-03-14" || w.StartsAt != "2026-03-13T23:00:00Z" || w.ResetsAt != "2026-03-14T23:00:00Z" {
		t.Errorf("org day = %+v, want Berlin's 14 March at 120 under no ceiling", w)
	}
	if w := window(t, got.Org.Windows, period.Week); w.Used != 120 || w.Limit == nil || *w.Limit != 10000 {
		t.Errorf("org week = %+v, want 120 of 10000", w)
	}

	if len(got.Seats) != 1 {
		t.Fatalf("seats = %d, want the one AGENT seat — a human spends "+
			"nothing and a permanent zero row is noise", len(got.Seats))
	}
	seat := got.Seats[0]
	if seat.Role != "CEO" || seat.Handle != "ceo" || seat.AgentID != id.String() {
		t.Errorf("seat = %+v", seat)
	}
	if w := window(t, seat.Windows, period.Day); w.Used != 120 || w.Limit == nil || *w.Limit != 500 {
		t.Errorf("CEO's day = %+v, want 120 of 500", w)
	}
	if w := window(t, seat.Windows, period.Week); w.Used != 120 || w.Limit != nil {
		t.Errorf("CEO's week = %+v, want 120 spent under no ceiling", w)
	}
	// The retired figures are gone rather than null.
	for _, retired := range []string{"max_tokens", "durable_used", "durable_updated_at", "live_used"} {
		if bytes.Contains(raw, []byte(`"`+retired+`"`)) {
			t.Errorf("the answer still carries %q: %s", retired, raw)
		}
	}
}

func TestBudgetsAreNearAtNineTenthsAndNotATokenBefore(t *testing.T) {
	t.Parallel()
	// ONE THRESHOLD, THE ENGINE'S: the answer's `state` is the engine's own,
	// so a screen has no number of its own to disagree with.
	cfg := parsed(t, `
name: Acme
# Ceilings this small are below the executor's launch floor, which a company
# whose seats run an executor may not be; the floor is not this answer's subject.
turn_engine: {executor_min_budget_tokens: 0}
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
token_budget: {day: 1000}
`)
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	id, _ := organization.AgentIDFor(organization.AgentSeatByHandle("ceo"))
	for _, tc := range []struct {
		spent int
		want  types.BudgetState
	}{
		{899, types.BudgetOK},
		{900, types.BudgetNear},
	} {
		budgets := coordmemory.NewFleet()
		chargeAt(t, budgets, coord.AgentScope(id.String()), tc.spent, coord.Caps{period.Day: 1000}, nil)
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(func() time.Time { return budgetsAt }, nil),
			State: livestate.New(), Company: companySource(t, cfg),
			Budget: budgets, Now: func() time.Time { return budgetsAt },
		})
		got, _ := askBudgets(t, r)
		if w := window(t, got.Org.Windows, period.Day); w.State != tc.want {
			t.Errorf("%d of 1000: state = %q, want %q", tc.spent, w.State, tc.want)
		}
	}
}

func TestBudgetsReadTheWindowTheCompanysClockIsIn(t *testing.T) {
	t.Parallel()
	// The answer cuts its day where the gate does: on the company's clock.
	// Charged at 23:30 in Los Angeles — 06:30 the next day in UTC — the
	// spend is the Los Angeles day's until LOS ANGELES midnight, and gone
	// the moment after it. An answer cut on UTC would show it as the next
	// day's spend all evening and roll it seven hours early.
	cfg := parsed(t, `
name: Acme
# Ceilings this small are below the executor's launch floor, which a company
# whose seats run an executor may not be; the floor is not this answer's subject.
turn_engine: {executor_min_budget_tokens: 0}
timezone: America/Los_Angeles
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
token_budget: {day: 1000}
`)
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	id, _ := organization.AgentIDFor(organization.AgentSeatByHandle("ceo"))
	evening := time.Date(2026, time.September, 22, 23, 30, 0, 0, la)
	budgets := coordmemory.NewFleet()
	if _, err := budgets.Charge(t.Context(), coord.ChargeRequest{
		Seat: coord.AgentScope(id.String()), Tokens: 300,
		Windows: coord.WindowsAt(fleettime.New(func() time.Time { return evening }, nil), la), OrgCaps: coord.Caps{period.Day: 1000},
	}); err != nil {
		t.Fatalf("charge: %v", err)
	}
	orgDay := func(at time.Time) types.BudgetWindow {
		t.Helper()
		r := registryOver(t, queries.Sources{FleetTime: fleettime.New(func() time.Time { return at }, nil),
			State: livestate.New(), Company: companySource(t, cfg),
			Budget: budgets, Now: func() time.Time { return at },
		})
		got, _ := askBudgets(t, r)
		return window(t, got.Org.Windows, period.Day)
	}
	if got := orgDay(evening.Add(15 * time.Minute)); got.Used != 300 || got.Window != "2026-09-22" {
		t.Errorf("at 23:45 in Los Angeles the day is %+v, want 22 September holding the 300 charged at 23:30", got)
	}
	if got := orgDay(evening.Add(45 * time.Minute)); got.Used != 0 || got.Window != "2026-09-23" {
		t.Errorf("at 00:15 in Los Angeles the day is %+v, want a fresh 23 September", got)
	}
}

func TestBudgetsWithNoCounterSayNobodyLooked(t *testing.T) {
	t.Parallel()
	// `durable: false` means UNREADABLE, never zero. A company drawn at 0%
	// of its budget when the truth is that nobody looked is the lie this
	// field exists to prevent — so no window is stated at all, rather than
	// three windows of zeroes.
	cfg := parsed(t, `
name: Acme
# Ceilings this small are below the executor's launch floor, which a company
# whose seats run an executor may not be; the floor is not this answer's subject.
turn_engine: {executor_min_budget_tokens: 0}
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
token_budget: {month: 10000}
`)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		State: livestate.New(), Company: companySource(t, cfg),
	})
	got, raw := askBudgets(t, r)
	if got.Durable {
		t.Error("a registry with no counter claimed a durable reading")
	}
	if len(got.Org.Windows) != 0 || len(got.Seats) != 0 {
		t.Errorf("an unreadable counter stated figures: %s", raw)
	}
	if !bytes.Contains(raw, []byte(`"windows":[]`)) {
		t.Errorf("the org's windows are not an empty list: %s", raw)
	}
	if got.Timezone != "UTC" {
		t.Errorf("timezone = %q, want UTC: the clock is config and does not wait on the counter", got.Timezone)
	}
}

func TestBudgetsCarryTheRefusalTheCounterRecorded(t *testing.T) {
	t.Parallel()
	// A refused round is COUNTED, so the window that refused it reads past
	// its ceiling by that round, and the stamp says when the gate said no.
	// The answer carries both on the window that refused and on no other,
	// and the window's state says `refusing`.
	cfg := parsed(t, `
name: Acme
# Ceilings this small are below the executor's launch floor, which a company
# whose seats run an executor may not be; the floor is not this answer's subject.
turn_engine: {executor_min_budget_tokens: 0}
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
    token_budget: {day: 100}
token_budget: {day: 10000}
`)
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	id, _ := organization.AgentIDFor(organization.AgentSeatByHandle("ceo"))
	scope := coord.AgentScope(id.String())
	budgets := coordmemory.NewFleet()
	orgCaps, seatCaps := coord.Caps{period.Day: 10000}, coord.Caps{period.Day: 100}
	chargeAt(t, budgets, scope, 70, orgCaps, seatCaps)
	if refusal := chargeAt(t, budgets, scope, 40, orgCaps, seatCaps); refusal.RefusedScope != "agent" {
		t.Fatalf("setup: refusal = %+v, want the seat to refuse", refusal)
	}

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(func() time.Time { return budgetsAt }, nil),
		State:   livestate.New(),
		Company: companySource(t, cfg),
		Budget:  budgets,
		Now:     func() time.Time { return budgetsAt },
	})
	got, _ := askBudgets(t, r)

	if len(got.Seats) != 1 {
		t.Fatalf("seats = %d", len(got.Seats))
	}
	day := window(t, got.Seats[0].Windows, period.Day)
	if _, err := time.Parse(time.RFC3339Nano, day.RefusedAt); err != nil {
		t.Errorf("seat's day refused_at = %q, want the refusal's instant: %v", day.RefusedAt, err)
	}
	// 110 of 100: the 70 that fit and the 40 that were refused, all of it
	// spent — which is what an operator is shown and what every later
	// charge is refused against.
	if day.Used != 110 || day.State != types.BudgetRefusing {
		t.Errorf("seat's day = %+v, want the 70 that fit and the 40 refused, refusing", day)
	}
	if w := window(t, got.Seats[0].Windows, period.Week); w.RefusedAt != "" || w.State != types.BudgetOK {
		t.Errorf("seat's week = %+v, want no refusal: nothing caps it", w)
	}
	if w := window(t, got.Org.Windows, period.Day); w.RefusedAt != "" || w.State != types.BudgetOK {
		t.Errorf("org's day = %+v, want no refusal: the company refused nothing", w)
	}
}

// parsed builds a company from a YAML fixture.
func parsed(t *testing.T, doc string) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

// A SEAT'S ANSWER CARRIES ITS FINISHED CALLS, not only the one in flight.
//
// The live overlay and the history are two different sources and always were:
// the projection holds the call happening now, the event store holds the ones
// that completed. The answer carried only the first, so a seat page rendered
// the round in progress and nothing before it — while the spend chart beside
// it, which reads the same store, reported every phase the turn had already
// finished. Two panels on one screen disagreeing about whether a seat had done
// anything.
func TestAnAgentAnswerCarriesItsFinishedCalls(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	db := openStore(t)
	log := db.Events()
	seedPhases(t, log, ids["ada"], ids["bob"])

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		State: livestate.New(), Events: fleetOf(log), Company: companySource(t, cfg),
	})
	got := ask(t, r, "agent", map[string]any{"id": "ada"})

	history, _ := got["llm_history"].([]store.EventRecord)
	if len(history) != 2 {
		t.Fatalf("llm_history = %v, want both finished phases", got["llm_history"])
	}
	// EVENT RECORDS, payload nested — the same shape `event`, `trace` and
	// `turn` answer with. They used to be the payload flattened with an id
	// and a timestamp merged in, so one client carried two readers for one
	// kind of thing and a field added to the envelope reached three screens
	// and not the fourth.
	if len(history[0].Payload) == 0 {
		t.Errorf("history row carries no payload: %+v", history[0])
	}
	var body map[string]any
	if err := json.Unmarshal(history[0].Payload, &body); err != nil {
		t.Fatalf("history payload: %v", err)
	}
	for _, key := range []string{"turn_id", "phase", "model", "total_tokens", "response"} {
		if _, present := body[key]; !present {
			t.Errorf("history payload has no %q: %v", key, body)
		}
	}
	if history[0].Time.IsZero() {
		t.Errorf("history row has no timestamp: %+v", history[0])
	}
	// Newest first, which is the order the list renders in.
	if body["phase"] != "execute" {
		t.Errorf("first row is %v, want the newest", body["phase"])
	}
	// A page shorter than the cap is the end of the record, and says so by
	// offering no cursor — a client that got one would page forever.
	if got["next"] != "" {
		t.Errorf("next = %v, want no cursor on a short page", got["next"])
	}
}

// A SEAT ADDRESSED BY HANDLE FINDS ITS OWN HISTORY AND NOT ITS NAMESAKE'S. The
// dashboard holds the handle; the store rows are matched on the derived agent
// id, and the namesake's row beside them carries the same role name.
func TestAgentHistoryResolvesFromTheHandle(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	db := openStore(t)
	log := db.Events()
	seedPhases(t, log, ids["ada"], ids["bob"])

	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		State: livestate.New(), Events: fleetOf(log), Company: companySource(t, cfg),
	})
	history, _ := ask(t, r, "agent", map[string]any{"id": "ada"})["llm_history"].([]store.EventRecord)
	if len(history) != 2 {
		t.Fatalf("ada's history = %v, want her two phases", history)
	}
	for _, row := range history {
		if row.ID == "p3" {
			t.Error("ada's history carries bob's phase, which shares her role name")
		}
	}
	if theirs, _ := ask(t, r, "agent", map[string]any{"id": "bob"})["llm_history"].([]store.EventRecord); len(theirs) != 1 {
		t.Errorf("bob's history = %v, want his one phase", theirs)
	}
}

// AN UNREADABLE OR ABSENT LOG COSTS THE HISTORY AND NOTHING ELSE. The live
// half is the answer's point and comes from memory; refusing the seat page
// because the event log is missing would turn a degraded panel into no screen.
func TestAnAgentAnswerSurvivesWithNoEventLog(t *testing.T) {
	t.Parallel()
	cfg, _ := namesakes(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), State: livestate.New(), Company: companySource(t, cfg)})
	got := ask(t, r, "agent", map[string]any{"id": "ada"})

	if got["role"] != "Engineer" {
		t.Fatalf("answer = %v", got)
	}
	history, ok := got["llm_history"].([]store.EventRecord)
	if !ok || len(history) != 0 {
		t.Errorf("llm_history = %v, want an empty list rather than a missing key",
			got["llm_history"])
	}
}

// seedPhases writes two finished phases for one seat, plus one for its
// namesake — another seat with the SAME role name — so the filter has
// something to exclude that a match on the name would not.
func seedPhases(t *testing.T, log *store.EventLog, agentID, namesakeID string) {
	t.Helper()
	base := time.Now().UTC().Add(-time.Hour)
	rows := []struct {
		id, phase, agent string
		at               time.Time
	}{
		{"p1", "plan", agentID, base},
		{"p2", "execute", agentID, base.Add(time.Second)},
		{"p3", "plan", namesakeID, base.Add(2 * time.Second)},
	}
	for _, row := range rows {
		payload := `{"turn_id":"t-1","phase":"` + row.phase + `","iteration":1,` +
			`"model":"claude-sonnet-5","total_tokens":10,"response":"ok"}`
		if err := log.Append(t.Context(), store.EventRecord{
			ID:      row.id,
			Type:    "agent_phase_completed",
			Source:  "engine",
			Time:    row.at,
			Actor:   "Engineer",
			Tags:    map[string]string{"agent_role": "Engineer", "agent_id": row.agent},
			Payload: json.RawMessage(payload),
		}); err != nil {
			t.Fatalf("append %s: %v", row.id, err)
		}
	}
}

// A DEAD LINK IS NOT A BROKEN NODE.
//
// `EventLog.ByID` answers `store.ErrNotFound`, which is not `queries.ErrNotFound`
// — so an id the log simply does not hold used to reach the API classifier as a
// plain failure and come back as `query_failed`. That is the one classification
// an operator acts on by going to look for a fault, and there is none: every
// event id on the dashboard is a link somebody can follow after the 30-day
// window has closed over it.
func TestAMissingEventIsNotFoundRatherThanAFailure(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedEvents(t, db.Events(), 1, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	_, err := r.Answer(everyGrant(t), "event", map[string]any{"id": "ev-nobody-published"})
	if !errors.Is(err, queries.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	// The id is IN the message, because the surface that renders this shows it
	// to a person who pasted or followed it.
	if !strings.Contains(err.Error(), "ev-nobody-published") {
		t.Errorf("error %q does not name the id that was not found", err)
	}
}

// AN EMPTY LIST ANSWERS `[]`, NEVER `null`.
//
// The two differ in exactly one place — the JSON — and it is the place every
// one of these answers ends up: a client reading `.events.length` off `null`
// crashes for "nothing matched" and works for everything else, which is how
// the Trace screen came to report "not found" for an empty trace. Asserted on
// the marshalled bytes rather than on the Go value, because a non-nil empty
// slice is the only thing that fixes it and `len(rows) == 0` cannot tell the
// two apart.
func TestAnEmptyTraceAnswersAnArrayNotNull(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	seedEvents(t, db.Events(), 1, nil)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Events: fleetOf(db.Events())})

	for _, tc := range []struct {
		what  string
		param map[string]any
	}{
		{"trace", map[string]any{"trace_id": "tr-nothing-shares-this"}},
		{"turn", map[string]any{"turn_id": "turn-nothing-shares-this"}},
	} {
		got := ask(t, r, tc.what, tc.param)
		raw, err := json.Marshal(got["events"])
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.what, err)
		}
		if string(raw) != "[]" {
			t.Errorf("%s: events marshalled as %s, want []", tc.what, raw)
		}
	}
}

// AN EMPTY HISTORY IS NOT A PANIC.
//
// `phaseHistory` echoes the last row's key as the paging cursor, and it used to
// reach for that row behind a nil check — which is not the same question. The
// event log answers a nil slice for a seat it cannot name and an allocated
// empty one for a seat that simply has not run yet, and `records[len-1]` is out
// of range on both: the second walked straight past the guard and took the
// whole seat screen down with a 500, on the one seat state every new company
// starts in.
func TestASeatWithNoFinishedPhasesAnswersRatherThanPanics(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	// Seeded, so the log is readable and non-empty — the empty result has to
	// come from this seat having no phases, not from an empty table.
	seedEvents(t, db.Events(), 3, nil)
	cfg, _ := namesakes(t)
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		State: livestate.New(), Events: fleetOf(db.Events()), Company: companySource(t, cfg),
	})

	got := ask(t, r, "agent", map[string]any{"id": "bob"})
	rows, ok := got["llm_history"].([]store.EventRecord)
	if !ok {
		t.Fatalf("llm_history = %#v, want a slice", got["llm_history"])
	}
	if len(rows) != 0 {
		t.Errorf("llm_history = %d rows, want none for a seat nothing published under", len(rows))
	}
	// And the cursor is withheld rather than pointing at a row that is not
	// there, which is what makes a client stop paging.
	if got["next"] != "" {
		t.Errorf("next = %#v on an empty page, want the empty string", got["next"])
	}
}

// windowWidth is how long a rollup says it covers.
func windowWidth(t *testing.T, got tokens.Rollup) time.Duration {
	t.Helper()
	since, err := time.Parse(time.RFC3339, got.Since)
	if err != nil {
		t.Fatalf("since = %q: %v", got.Since, err)
	}
	until, err := time.Parse(time.RFC3339, got.Until)
	if err != nil {
		t.Fatalf("until = %q: %v", got.Until, err)
	}
	return until.Sub(since)
}

// A SEAT'S STATUS IS EVERYBODY'S AND ITS TRANSCRIPT IS ITS TRAIL'S (ADR-0033).
//
// The `agent` and `live_call` answers are the overview's, but what a seat is
// SAYING (the live call's trigger, every finished call's payload) reaches only
// an admin and whoever leads it. Anybody else gets the status with
// `body_withheld` set and finished calls without payloads. The work item a
// phase was charged to is the tracker's, withheld from a reader without it,
// the lead holding nothing included.
//
// Mutation: answer the overlay or the history unmasked, or decide the body by
// the reader's apps rather than by the seat's trail, and the stranger's rows
// go red; drop the tracker rule and the lead's do.
func TestAnAgentAnswerCarriesNoTranscriptToAStatusReader(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	state := livestate.New()
	state.Apply(&livestate.Envelope{
		ID: "e1", Type: "agent_phase_started", Timestamp: "2026-06-14T12:00:00Z",
		Category: "task", Payload: map[string]any{
			"agent_id": ids["ada"], "role": "Engineer", "turn_id": "tn-1",
			"phase": "execute", "iteration": float64(0),
			"trigger": map[string]any{"type": "external_notification", "text": "ship it"},
		},
	})
	log := openStore(t).Events()
	if err := log.Append(t.Context(), store.EventRecord{
		ID: "p-1", Type: "agent_phase_completed", Source: "engine",
		Time: time.Now().UTC().Add(-time.Minute), Actor: "Engineer",
		Tags: map[string]string{"agent_role": "Engineer", "agent_id": ids["ada"],
			"work_item": "native:task-1", "task_id": "worker-7"},
		Payload: json.RawMessage(`{"turn_id":"tn-0","phase":"execute","response":"the secret plan"}`),
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		ctx     context.Context
		body    bool
		tracker bool
	}{
		{"an admin", asGrants(t, "", iam.GrantAdmin), true, true},
		{"the seat's lead, holding no permission", asSeat(t, "lead"), true, false},
		{"a stranger holding every app", asSeat(t, "pat", iam.Apps...), false, true},
		{"a stranger holding nothing", asSeat(t, "pat"), false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
				State: state, Events: fleetOf(log), Company: companySource(t, cfg),
				Chart: leadsChart{lead: "lead", report: "ada"},
			})
			got, err := r.Answer(c.ctx, "agent", map[string]any{"id": "ada"})
			if err != nil {
				t.Fatalf("agent: %v", err)
			}
			wire := asMap(t, got)
			if wire["body_withheld"] != !c.body {
				t.Errorf("body_withheld = %v, want %v", wire["body_withheld"], !c.body)
			}
			live, _ := wire["live"].(map[string]any)
			var call map[string]any
			if calls, _ := live["live_calls"].([]any); len(calls) == 1 {
				call, _ = calls[0].(map[string]any)
			}
			if call == nil || call["phase"] != "execute" {
				t.Fatalf("the live call's status was not answered: %v", wire["live"])
			}
			if _, shown := call["trigger"]; shown != c.body {
				t.Errorf("the live call's trigger is shown: %v, want %v", shown, c.body)
			}
			history, _ := wire["llm_history"].([]any)
			if len(history) != 1 {
				t.Fatalf("llm_history = %v, want the one finished call", wire["llm_history"])
			}
			row := history[0].(map[string]any)
			if row["id"] != "p-1" || row["type"] != "agent_phase_completed" {
				t.Errorf("the finished call's columns were not answered: %v", row)
			}
			if _, shown := row["payload"]; shown != c.body {
				t.Errorf("the finished call's payload is shown: %v, want %v", shown, c.body)
			}
			tags, _ := row["tags"].(map[string]any)
			for _, tag := range []string{"work_item", "task_id"} {
				if _, shown := tags[tag]; shown != c.tracker {
					t.Errorf("the %s tag is shown: %v, want %v", tag, shown, c.tracker)
				}
			}

			// AND THE REPAIR QUESTION IS MASKED AS THE PUSH IS.
			got, err = r.Answer(c.ctx, "live_call", map[string]any{"agent_id": ids["ada"]})
			if err != nil {
				t.Fatalf("live_call: %v", err)
			}
			var repaired map[string]any
			if calls, _ := asMap(t, got)["live_calls"].([]any); len(calls) == 1 {
				repaired, _ = calls[0].(map[string]any)
			}
			if repaired == nil {
				t.Fatal("live_call answered no call")
			}
			if _, shown := repaired["trigger"]; shown != c.body {
				t.Errorf("live_call's trigger is shown: %v, want %v", shown, c.body)
			}
			if withheld, _ := repaired["body_withheld"].(bool); withheld == c.body {
				t.Errorf("live_call body_withheld = %v, want %v", withheld, !c.body)
			}
		})
	}
}

// A SEAT CAN BE ASKED FOR WITHOUT ITS CALLS: `history=false` answers the seat
// and its live state with no finished call and no cursor, so a caller asking
// what a seat is doing is not handed whole transcripts past what it reads (the
// assistant's step dropped a busy seat's status as "larger than one step
// reads"). Unset, the history is answered as before. Mutation: ignore the
// parameter and the rows come back.
func TestAnAgentAnswerCanLeaveItsCallsOut(t *testing.T) {
	t.Parallel()
	cfg, ids := namesakes(t)
	db := openStore(t)
	seedPhases(t, db.Events(), ids["ada"], ids["bob"])
	r := registryOver(t, queries.Sources{FleetTime: fleettime.New(nil, nil),
		State: livestate.New(), Events: fleetOf(db.Events()), Company: companySource(t, cfg),
	})
	got := ask(t, r, "agent", map[string]any{"id": "ada", "history": "false"})
	if history, _ := got["llm_history"].([]store.EventRecord); len(history) != 0 || got["next"] != "" {
		t.Errorf("history=false answered llm_history %v and next %v", got["llm_history"], got["next"])
	}
	if got["handle"] != "ada" {
		t.Errorf("history=false answered %+v, want the seat", got)
	}
	if history, _ := ask(t, r, "agent", map[string]any{"id": "ada"})["llm_history"].([]store.EventRecord); len(history) != 2 {
		t.Errorf("unset, the history is %d rows, want both finished phases", len(history))
	}
}

// THE ANSWER CUTS ITS WINDOWS ON THE FLEET'S TIME, where the gate cuts a
// charge: on a node 10 s behind, its own clock at 23:59:55 when the fleet's is
// past midnight, the day drawn is the fleet's new day, not the one this node's
// clock is still in. Mutation: the windows cut on the answer's own clock.
func TestBudgetsReadTheWindowTheFleetsTimeIsIn(t *testing.T) {
	t.Parallel()
	cfg := parsed(t, `
name: Acme
turn_engine: {executor_min_budget_tokens: 0}
providers:
  sandbox: {fake: true}
  llm:
    p: {model: m}
roles:
  - name: CEO
    handle: ceo
    llm: p
token_budget: {day: 1000}
`)
	raw := time.Date(2026, time.September, 22, 23, 59, 55, 0, time.UTC)
	r := registryOver(t, queries.Sources{
		FleetTime: fleettime.New(func() time.Time { return raw },
			func() (time.Duration, time.Duration, bool) { return -10 * time.Second, time.Second, true }),
		State: livestate.New(), Company: companySource(t, cfg), Budget: coordmemory.NewFleet(),
		Now: func() time.Time { return raw },
	})
	got, _ := askBudgets(t, r)
	if w := window(t, got.Org.Windows, period.Day); w.Window != "2026-09-23" {
		t.Errorf("the day drawn is %+v, want the fleet's 23 September", w)
	}
}
