package eventfan

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A PEER MEASURES A WINDOW FROM THE ASKER'S INSTANT, never its own clock.
//
// A peer refuses a question with no instant
// ([TestAQuestionMissingAnEdgeIsRefusedNamingIt]) and answers one that carries it AT
// that instant: reading its own "now" there would be the second evaluation of
// the clock the asker's label was not taken from. Here the asker's instant is
// two hours back and the only record an hour back: measured from the asker,
// the window ends before the record; measured from the peer's clock, it would
// hold it.
//
// Mutation: answer the question at this node's own clock rather than the
// request's `at`, and the record is counted.
func TestAPeerMeasuresTheWindowFromTheAskersInstant(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "peer.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	if err := db.Events().Append(t.Context(), store.EventRecord{
		ID: "an-hour-ago", Type: "agent_phase_completed", Category: "task",
		Time: now.Add(-time.Hour), Tags: map[string]string{"turn_id": "t-1"},
		Payload: json.RawMessage(`{}`),
		Spend:   &store.Spend{Phase: "execute", TurnID: "t-1", TotalTokens: 5},
	}); err != nil {
		t.Fatal(err)
	}
	ask := func(at time.Time) int {
		t.Helper()
		params, err := json.Marshal(phaseTokenParams{FloorAt: at, At: at})
		if err != nil {
			t.Fatal(err)
		}
		part, err := answer(t.Context(), db.Events(), QuestionPhaseTokens, params, nil)
		if err != nil {
			t.Fatal(err)
		}
		return len(part.(spendPart).Records)
	}
	if got := ask(now.Add(-2 * time.Hour)); got != 0 {
		t.Errorf("a window measured from two hours ago held %d records, want none — "+
			"the peer read its own clock rather than the asker's", got)
	}
	if got := ask(now); got != 1 {
		t.Errorf("a window measured from now held %d records, want the one", got)
	}
}

// EVERY QUESTION THAT IS FLOORED CARRIES THE ASKER'S floor_at, ONE WITH A TOP
// EDGE ITS at TOO, AND ONE MISSING EITHER IS REFUSED, NAMING IT.
//
// Every node floors the history at its asker's earliest edge and caps a window
// at its latest, so a node filling either in by its own clock would answer a
// different question from its peers, a union of horizons merged as one. It
// refuses and is named in the coverage. [QuestionKept] is the one question
// asked at no instant: it names rows a floored question already found.
//
// Mutation: drop either check from any one question in [answer], and that
// case is answered.
func TestAQuestionMissingAnEdgeIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC()
	// floorOnly carries nothing; capped carries floor_at alone.
	floorOnly := map[Question]any{
		QuestionEvents:     listParams{Limit: 10},
		QuestionEvent:      idParams{ID: "e"},
		QuestionTrace:      idParams{ID: "t"},
		QuestionTurn:       idParams{ID: "t"},
		QuestionMeet:       idParams{ID: "m"},
		QuestionPhases:     phasesParams{Limit: 10},
		QuestionSeatPhases: phasesParams{AgentID: "agent-pm"},
		QuestionTraceRows:  traceRowsParams{TraceIDs: []string{"t"}, Limit: 10},
	}
	capped := map[Question][2]any{
		QuestionSeries: {seriesParams{Bucket: store.BucketHour},
			seriesParams{Bucket: store.BucketHour, FloorAt: at}},
		QuestionTurns:                {turnsParams{SinceDays: 7}, turnsParams{SinceDays: 7, FloorAt: at}},
		QuestionPhaseTokens:          {phaseTokenParams{}, phaseTokenParams{FloorAt: at}},
		QuestionNotificationOutcomes: {outcomeParams{}, outcomeParams{FloorAt: at}},
		QuestionToolCalls: {toolCallsParams{Server: "github", Limit: 10},
			toolCallsParams{Server: "github", Limit: 10, FloorAt: at}},
	}
	for _, q := range Questions {
		_, floored := floorOnly[q]
		_, pair := capped[q]
		if !floored && !pair && q != QuestionKept {
			t.Errorf("question %q is not in this case: decide which edges it carries", q)
		}
	}
	refused := func(q Question, params any, names string) {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		// NO STORE: a question refused for its edges never reaches one.
		if _, err := answer(t.Context(), nil, q, raw, nil); err == nil ||
			!strings.Contains(err.Error(), names) {
			t.Errorf("%s with no %s answered %v, want it refused naming %s", q, names, err, names)
		}
	}
	for q, params := range floorOnly {
		refused(q, params, "no floor_at")
	}
	for q, params := range capped {
		refused(q, params[0], "no floor_at")
		refused(q, params[1], "no at")
	}
}

// THE TURNS CURSOR TRAVELS WHOLE: its start and its turn id go out together and
// come back as the cursor that was sent, because a start alone puts the second
// of two turns at one microsecond behind the cursor and on no page.
func TestATurnCursorCrossesTheWireWhole(t *testing.T) {
	t.Parallel()
	cursor := &store.TurnCursor{Start: time.Now().UTC().Truncate(time.Microsecond), TurnID: "t-1"}
	wire := turnsParamsOf(store.TurnQuery{FloorAt: time.Now(), SinceDays: 7, Before: cursor, At: time.Now()})
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var back turnsParams
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.query(nil).Before; got == nil || *got != *cursor {
		t.Errorf("the cursor %+v came back off the wire as %+v", cursor, got)
	}
}

// THE FEED'S FILTER AND THE SPEND PAGE'S CURSOR CROSS THE WIRE: a peer that
// read a listing without `feed_only` would answer the accounting rows the feed
// leaves out, and its axis would count them; one that read a spend page without
// `before` would answer the FIRST page again, which the merge dedupes into a
// page that stops where that one did.
//
// Mutation: drop FeedOnly from listParamsOf or query, or Before from
// phaseTokenParamsOf or query, and its case fails.
func TestTheFeedFilterAndTheSpendCursorCrossTheWire(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	list := store.ListQuery{FloorAt: at, FeedOnly: true, Limit: 10, At: at}
	raw, err := json.Marshal(listParamsOf(list))
	if err != nil {
		t.Fatal(err)
	}
	var listBack listParams
	if err := json.Unmarshal(raw, &listBack); err != nil {
		t.Fatal(err)
	}
	if !listBack.query().FeedOnly {
		t.Error("a feed-only listing came back off the wire asking for every row")
	}
	raw, err = json.Marshal(seriesParamsOf(store.HistogramQuery{ListQuery: list, Bucket: store.BucketHour}))
	if err != nil {
		t.Fatal(err)
	}
	var seriesBack seriesParams
	if err := json.Unmarshal(raw, &seriesBack); err != nil {
		t.Fatal(err)
	}
	if !seriesBack.query().FeedOnly {
		t.Error("a feed-only axis came back off the wire counting every row")
	}

	cursor := &store.Cursor{Time: at, ID: "e-1"}
	raw, err = json.Marshal(phaseTokenParamsOf(store.PhaseTokenQuery{FloorAt: at, Before: cursor, Limit: 10, At: at}))
	if err != nil {
		t.Fatal(err)
	}
	var spendBack phaseTokenParams
	if err := json.Unmarshal(raw, &spendBack); err != nil {
		t.Fatal(err)
	}
	if got := spendBack.query().Before; got == nil || *got != *cursor {
		t.Errorf("the spend page's cursor %+v came back off the wire as %+v", cursor, got)
	}
}

// ONE MEET'S FILTER CROSSES THE WIRE, on the listing and its axis: a peer
// that read either without `meet_id` would answer every row in the window,
// merged into a meet's page as though each had been said in it.
//
// Mutation: drop MeetID from listParamsOf or query, and both cases fail.
func TestTheMeetFilterCrossesTheWire(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	list := store.ListQuery{FloorAt: at, MeetID: "m-1", Limit: 10, At: at}
	raw, err := json.Marshal(listParamsOf(list))
	if err != nil {
		t.Fatal(err)
	}
	var listBack listParams
	if err := json.Unmarshal(raw, &listBack); err != nil {
		t.Fatal(err)
	}
	if got := listBack.query().MeetID; got != "m-1" {
		t.Errorf("a listing of meet m-1 came back off the wire asking for meet %q", got)
	}
	raw, err = json.Marshal(seriesParamsOf(store.HistogramQuery{ListQuery: list, Bucket: store.BucketHour}))
	if err != nil {
		t.Fatal(err)
	}
	var seriesBack seriesParams
	if err := json.Unmarshal(raw, &seriesBack); err != nil {
		t.Fatal(err)
	}
	if got := seriesBack.query().MeetID; got != "m-1" {
		t.Errorf("an axis of meet m-1 came back off the wire counting meet %q", got)
	}
}

// THE MARKED FILTER CROSSES THE WIRE, on the listing and its axis: a peer that
// read either without `marked` would answer every phase record of the week, more
// than the Advisor's read of it pages through.
//
// Mutation: drop Marked from listParamsOf or query, and both cases fail.
func TestTheMarkedFilterCrossesTheWire(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	list := store.ListQuery{FloorAt: at, Marked: true, Limit: 10, At: at}
	raw, err := json.Marshal(listParamsOf(list))
	if err != nil {
		t.Fatal(err)
	}
	var listBack listParams
	if err := json.Unmarshal(raw, &listBack); err != nil {
		t.Fatal(err)
	}
	if !listBack.query().Marked {
		t.Error("a marked listing came back off the wire asking for every record")
	}
	raw, err = json.Marshal(seriesParamsOf(store.HistogramQuery{ListQuery: list, Bucket: store.BucketHour}))
	if err != nil {
		t.Fatal(err)
	}
	var seriesBack seriesParams
	if err := json.Unmarshal(raw, &seriesBack); err != nil {
		t.Fatal(err)
	}
	if !seriesBack.query().Marked {
		t.Error("a marked axis came back off the wire counting every record")
	}
}

// A SERVER'S CALLS AND THE TURNS THAT MADE THEM ARE ASKED FOR WHOLE: a peer
// that read a page of turns without `server` or `tool` would answer every turn
// in the window, merged in as though each had called the tool, and one that
// read a server's calls without its window or its server would answer another
// question entirely.
//
// Mutation: drop Server or Tool from turnsParamsOf or query, or any field from
// toolCallsParamsOf or query, and its case fails.
func TestAToolsCallsAndItsTurnsCrossTheWire(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	raw, err := json.Marshal(turnsParamsOf(store.TurnQuery{FloorAt: at, Server: "github",
		Tool: "github_get_issue", At: at}))
	if err != nil {
		t.Fatal(err)
	}
	var turnsBack turnsParams
	if err := json.Unmarshal(raw, &turnsBack); err != nil {
		t.Fatal(err)
	}
	if q := turnsBack.query(nil); q.Server != "github" || q.Tool != "github_get_issue" {
		t.Errorf("a page of a tool's turns came back off the wire asking for %q/%q", q.Server, q.Tool)
	}
	want := store.ToolCallQuery{FloorAt: at, Server: "github", Since: at.Add(-time.Hour), Limit: 7, At: at}
	raw, err = json.Marshal(toolCallsParamsOf(want))
	if err != nil {
		t.Fatal(err)
	}
	var callsBack toolCallsParams
	if err := json.Unmarshal(raw, &callsBack); err != nil {
		t.Fatal(err)
	}
	if got := callsBack.query(); got != want {
		t.Errorf("a server's calls were asked for as %+v and came back off the wire as %+v", want, got)
	}
}
