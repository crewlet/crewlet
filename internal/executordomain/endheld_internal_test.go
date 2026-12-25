package executordomain

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// endColumns is what handle's turn's row keeps of its end, as stored.
func (e *estate) endColumns(handle, turn string) (outcome, ending, ask, item, worked string) {
	e.t.Helper()
	if err := e.db.Read(e.t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(e.t.Context(), `SELECT outcome, ending, ask_excerpt, work_item, worked_for
			FROM executor_sessions WHERE agent_handle = ? AND turn_id = ?`, handle, turn).Scan(&outcome, &ending,
			&ask, &item, &worked)
	}); err != nil {
		e.t.Fatalf("read how %s's turn %s ended: %v", handle, turn, err)
	}
	return outcome, ending, ask, item, worked
}

// AN END ENDS ITS TURN WHATEVER PART OF IT IS MALFORMED: the row is closed and
// tombstoned, keeps every part but that one, and the conversation's next turn
// reads the session. A record is judged by itself, so every node keeps the same.
//
// Mutation: return from applyEnd where anything was left out, drop a check of
// End.held, store the record's bytes whole, or leave a part out without a word,
// and a case goes red.
func TestAnEndWithAMalformedPartEndsItsTurnWithoutIt(t *testing.T) {
	t.Parallel()
	word := strings.Repeat("w", executorkeep.WordMaxBytes+1)
	const whole = `{"completed_work":"shipped","decision":"approve","outcome":"completed"}`
	left := map[string]string{"a decision past its bound": "decision", "an outcome that is no word": "outcome",
		"an ask past its bound": "ask_excerpt", "a work item JSON escapes": "work_item",
		"whom it worked for of no kind": "worked_for", "a decision beside a newer build's member": "decision"}
	for name, c := range map[string]struct {
		change                             func(end, ending map[string]any)
		outcome, ending, ask, item, worked string
	}{
		"a decision past its bound": {func(_, e map[string]any) { e["decision"] = word },
			"completed", `{"completed_work":"shipped","outcome":"completed"}`, "fix it", "jira:A-1", "ana"},
		"an outcome that is no word": {func(_, e map[string]any) { e["outcome"] = word },
			"lost", `{"completed_work":"shipped","decision":"approve"}`, "fix it", "jira:A-1", "ana"},
		"an ask past its bound": {func(p, _ map[string]any) { p["ask_excerpt"] = strings.Repeat("a", AskExcerptMaxBytes+1) },
			"completed", whole, "", "jira:A-1", "ana"},
		"a work item JSON escapes": {func(p, _ map[string]any) { p["work_item"] = "jira:<1>" },
			"completed", whole, "fix it", "", "ana"},
		"whom it worked for of no kind": {func(p, _ map[string]any) { p["worked_for"] = map[string]any{"name": "ana"} },
			"completed", whole, "fix it", "jira:A-1", ""},
		// A NEWER BUILD'S MEMBER STAYS beside the part left out: encoding this
		// build's struct again would drop it, on this node alone.
		"a decision beside a newer build's member": {func(_, e map[string]any) { e["decision"], e["later"] = word, 7 },
			"completed", `{"completed_work":"shipped","later":7,"outcome":"completed"}`, "fix it", "jira:A-1", "ana"},
		"nothing, with a newer build's outcome": {func(_, e map[string]any) { e["outcome"] = "paused" },
			"paused", `{"completed_work":"shipped","decision":"approve","outcome":"paused"}`, "fix it", "jira:A-1", "ana"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			run := newTurn()
			e.capture(capturing("ana", "chat:a", run, 1, 1, 100, budget))
			ends := map[string]any{"outcome": "completed", "decision": "approve", "completed_work": "shipped"}
			p := map[string]any{"handle": "ana", "turn": run, "conversation_key": "chat:a", "ask_excerpt": "fix it",
				"ending": ends, "work_item": "jira:A-1", "worked_for": map[string]any{"kind": "seat", "name": "ana"}}
			c.change(p, ends)
			e.apply(ConversationSubject("ana", "chat:a", run), OpEnd, seatScope("ana"), p)
			if part := left[name]; part == "" && len(e.said) != 0 || part != "" && (len(e.said) != 1 ||
				!strings.Contains(e.said[0], run) || !strings.Contains(e.said[0], "without "+part+" (")) {
				t.Errorf("the apply said %q, want the turn and what is left out, %q", e.said, part)
			}

			if reason, tombed := e.tombed("ana", run); !tombed || reason != tombEnded {
				t.Fatalf("the turn is tombstoned %v (%q), want its end taken", tombed, reason)
			}
			outcome, ending, ask, item, worked := e.endColumns("ana", run)
			if outcome != c.outcome || ending != c.ending || ask != c.ask || item != c.item || worked != c.worked {
				t.Errorf("the row keeps %q, %s, %q, %q, %q; want %q, %s, %q, %q, %q", outcome, ending, ask, item,
					worked, c.outcome, c.ending, c.ask, c.item, c.worked)
			}
			row, _ := e.session("ana", run)
			want := executorkeep.ReadOutcome(c.outcome)
			if row.Ending == nil || row.Ending.Outcome != want || e.head("ana", "chat:a").Session == nil {
				t.Errorf("the turn reads as ended %+v, want %s, its session the conversation's to continue", row.Ending,
					want)
			}
		})
	}
}

// AN END'S OWN BYTES ARE KEPT where nothing was left out: spaces, order and all.
//
// Mutation: encode every ending again and this goes red.
func TestAWholeEndingIsKeptAsItsRecordHoldsIt(t *testing.T) {
	t.Parallel()
	mutation := json.RawMessage(`{"ending": {"outcome": "completed",  "decision": "approve"}}`)
	if got, err := endingBytes(mutation, nil); err != nil || got != `{"outcome": "completed",  "decision": "approve"}` {
		t.Errorf("the ending is kept as %s (%v)", got, err)
	}
}

// WHAT THE WRITER PUBLISHES THE APPLIER KEEPS WHOLE: every part no record holds is
// left out, or cut, before the record is, which its declared largest size counts on.
//
// Mutation: publish the end or its ending as handed over and this goes red.
func TestAWritersEndIsOneTheApplierKeepsWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 64<<10)
	p, left := NewEnd{Handle: "ana", Turn: newTurn(), ConversationKey: "chat:a", Ask: long, WorkItem: long,
		WorkedFor: &executorkeep.WorkedFor{Name: long}, Served: []string{long, "ticket:42"},
		Ending: executorkeep.Ending{Outcome: "paused", Decision: long, CompletedWork: long}}.fitted()
	var parts []string
	for _, l := range left {
		parts = append(parts, l.Part)
	}
	if want := []string{"outcome", "decision", "work_item", "worked_for", "served"}; !slices.Equal(parts, want) {
		t.Errorf("the writer left out %q, want %q", parts, want)
	}
	if _, again := p.held(); len(again) != 0 {
		t.Errorf("the applier leaves out %v of what the writer published", again)
	}
	if p.AskExcerpt == "" || p.Ending.CompletedWork == "" || p.Ending.Outcome != executorkeep.OutcomeLost {
		t.Errorf("the writer publishes %+v, want its prose cut and an outcome of this build's", p)
	}
}
