package auxspend_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// recorder is a publisher that keeps what it was handed, refusing while told
// to — the broker's two answers.
type recorder struct {
	mu      sync.Mutex
	got     []*events.Event
	refuse  bool
	refused int
}

func (r *recorder) Publish(_ context.Context, subject string, ev *events.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if subject != "crewlet.events."+ev.Type {
		return errors.New("published on " + subject)
	}
	if r.refuse {
		r.refused++
		return errors.New("broker unavailable")
	}
	r.got = append(r.got, ev)
	return nil
}

func (r *recorder) records(t *testing.T) []types.AuxiliarySpend {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]types.AuxiliarySpend, 0, len(r.got))
	for _, ev := range r.got {
		rec, ok := events.DataAs[*types.AuxiliarySpend](ev)
		if !ok {
			t.Fatalf("published a %s, want auxiliary_spend", ev.Type)
		}
		out = append(out, *rec)
	}
	return out
}

var t0 = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

var dev = auxspend.Seat{AgentID: "a-1", Handle: "dev", Role: "Dev"}

func call(purpose types.AuxPurpose, turn string, at time.Duration, in, out int) auxspend.Call {
	spent := auxspend.Spent{Input: in, Output: out, CacheRead: in / 2}
	return auxspend.Call{
		Seat: dev,
		Use: auxspend.Use{Stage: types.AuxStageTurn, Purpose: purpose,
			TurnID: turn, WorkKey: "wk-" + turn},
		Model: "haiku", ProviderKey: "cheap",
		Days:    []auxspend.DaySpent{{Day: "2026-09-23", Spent: spent}},
		Started: t0.Add(at), Ended: t0.Add(at + 2*time.Second),
		Spent: spent,
	}
}

// recordDay is the one day a record's spend counts in.
func recordDay(t *testing.T, r types.AuxiliarySpend) types.SpendDay {
	t.Helper()
	if len(r.SpendDays) != 1 {
		t.Fatalf("a record carries %d days, want its one: %+v", len(r.SpendDays), r.SpendDays)
	}
	return r.SpendDays[0]
}

// ONE RECORD PER KEY PER FLUSH, carrying every call of it.
//
// A compaction of seventy rewrites as seventy rows would push a turn's own
// records out of every bounded read of it; as one row it is what it cost. The
// record is stamped with its LAST call's instant — the day the counters
// charged it in — and spans its first call's start to its last call's end,
// with the calls' own time summed beside.
func TestALedgerCoalescesOneKeysCallsIntoOneRecord(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	l.Add(call(types.AuxCondense("produced"), "t-1", 0, 1000, 100))
	failed := call(types.AuxCondense("produced"), "t-1", 10*time.Second, 500, 0)
	failed.Failed = true
	l.Add(failed)
	l.Add(call(types.AuxMemoryFilter, "t-1", 20*time.Second, 300, 20))
	l.Flush(t.Context())

	got := pub.records(t)
	if len(got) != 2 {
		t.Fatalf("records = %+v, want one per purpose", got)
	}
	byPurpose := map[types.AuxPurpose]types.AuxiliarySpend{}
	for _, r := range got {
		byPurpose[r.Purpose] = r
	}
	r := byPurpose[types.AuxCondense("produced")]
	if r.Calls != 2 || r.FailedCalls != 1 || r.InputTokens != 1500 || r.OutputTokens != 100 ||
		r.TotalTokens != 1600 || r.CacheReadTokens != 750 {
		t.Errorf("the compaction's record = %+v, want two calls (one failed) and every token", r)
	}
	if d := recordDay(t, r); d.Day != "2026-09-23" || d.Calls != 2 || d.InputTokens != 1500 ||
		d.OutputTokens != 100 || d.TotalTokens != 1600 || d.CacheReadTokens != 750 {
		t.Errorf("the compaction's day = %+v, want 2026-09-23 holding the record's spend", d)
	}
	if !r.StartedAt.Equal(t0) || !r.EndedAt.Equal(t0.Add(12*time.Second)) || r.DurationMS != 4000 {
		t.Errorf("span = %s..%s over %dms, want the first call's start, the last call's "+
			"end and four seconds of calls", r.StartedAt, r.EndedAt, r.DurationMS)
	}
	if r.Stage != types.AuxStageTurn || r.TurnID != "t-1" || r.WorkKey != "wk-t-1" ||
		r.Agent != "a-1" || r.AgentHandle != "dev" || r.RoleName != "Dev" ||
		r.Model != "haiku" || r.ProviderKey != "cheap" {
		t.Errorf("attribution = %+v", r)
	}
	for _, ev := range pub.got {
		rec, _ := events.DataAs[*types.AuxiliarySpend](ev)
		if !ev.Timestamp.Equal(rec.EndedAt) {
			t.Errorf("an envelope is stamped %s, want its last call's %s", ev.Timestamp, rec.EndedAt)
		}
	}
	// AND A FLUSH EMPTIES THE LEDGER: the next one publishes nothing again.
	l.Flush(t.Context())
	if len(pub.records(t)) != 2 {
		t.Error("a second flush published the same calls again")
	}
}

// A BUCKET CLOSES AT MIDNIGHT. The counters charged each call in the day it
// returned in, so two calls either side of the company's midnight are two
// records, each in its own day — a figure for one day never holds the other's.
func TestALedgersBucketNeverStraddlesTwoDays(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	late := call(types.AuxPersistDecider, "t-1", 0, 100, 10)
	late.Days[0].Day = "2026-09-23"
	early := call(types.AuxPersistDecider, "t-1", time.Minute, 200, 20)
	early.Days[0].Day = "2026-09-24"
	l.Add(late)
	l.Add(early)
	l.Flush(t.Context())
	got := pub.records(t)
	if len(got) != 2 || recordDay(t, got[0]).Day == recordDay(t, got[1]).Day {
		t.Fatalf("records = %+v, want one in each day", got)
	}
}

// A CALL CHARGED ACROSS MIDNIGHT IS FILED IN EACH DAY IT WAS CHARGED: a run
// whose requests the counters charged either side of midnight is split, each
// day's share on that day's record, and the call itself (its count, failure
// and time) on the newest, so no figure counts it twice.
//
// Mutation: file the whole call in its last day, and yesterday's share is
// counted today.
func TestACallChargedAcrossMidnightIsFiledInEachDay(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	c := call(types.AuxAssistantTurn, "t-1", 0, 300, 30)
	c.Failed = true
	c.Days = []auxspend.DaySpent{
		{Day: "2026-09-23", Spent: auxspend.Spent{Input: 100, Output: 10}},
		{Day: "2026-09-24", Spent: auxspend.Spent{Input: 200, Output: 20, CacheRead: 150}},
	}
	l.Add(c)
	l.Flush(t.Context())
	byDay := map[string]types.AuxiliarySpend{}
	for _, r := range pub.records(t) {
		byDay[recordDay(t, r).Day] = r
	}
	before, after := byDay["2026-09-23"], byDay["2026-09-24"]
	if len(byDay) != 2 || before.InputTokens != 100 || before.Calls != 0 || before.FailedCalls != 0 ||
		after.InputTokens != 200 || after.CacheReadTokens != 150 || after.Calls != 1 || after.FailedCalls != 1 {
		t.Fatalf("records by day = %+v, want each day's share, the call on the newest", byDay)
	}
}

// A CALL'S DAYS ARE THE ONES ITS CHARGES NAMED, and whatever of the call they
// did not carry falls on the day its record was pinned on, so the days always
// sum to the call.
//
// Mutation: drop the remainder, and spend a run reported only in its answer is
// counted nowhere.
func TestACallsDaysSumToTheCall(t *testing.T) {
	t.Parallel()
	whole := auxspend.Spent{Input: 300, Output: 30, CacheRead: 100}
	charged := auxspend.AddDay(nil, "2026-09-24", auxspend.Spent{Input: 200, Output: 20, CacheRead: 100})
	charged = auxspend.AddDay(charged, "2026-09-23", auxspend.Spent{Input: 50, Output: 5})
	charged = auxspend.AddDay(charged, "", auxspend.Spent{Input: 7})
	got := auxspend.ChargedDays(charged, whole, "2026-09-24")
	want := []auxspend.DaySpent{
		{Day: "2026-09-23", Spent: auxspend.Spent{Input: 50, Output: 5}},
		{Day: "2026-09-24", Spent: auxspend.Spent{Input: 250, Output: 25, CacheRead: 100}},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("days = %+v, want %+v", got, want)
	}
	if none := auxspend.ChargedDays(nil, auxspend.Spent{}, "2026-09-24"); len(none) != 1 ||
		none[0].Day != "2026-09-24" {
		t.Errorf("a call that spent nothing has days %+v, want its record's day", none)
	}
}

// A TURN'S BUCKETS FLUSH AS IT ENDS, and nobody else's: its page reads what its
// context and its rewrites cost when it reads the turn, while every other
// bucket waits for the timer it was going to be flushed by.
func TestATurnsEndFlushesThatTurnsBucketsAlone(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	l.Add(call(types.AuxMemoryFilter, "t-1", 0, 100, 10))
	l.Add(call(types.AuxMemoryFilter, "t-2", 0, 100, 10))
	l.FlushTurn(t.Context(), "t-1")
	if got := pub.records(t); len(got) != 1 || got[0].TurnID != "t-1" {
		t.Fatalf("records = %+v, want t-1's alone", got)
	}
	l.Flush(t.Context())
	if got := pub.records(t); len(got) != 2 || got[1].TurnID != "t-2" {
		t.Fatalf("records = %+v, want t-2's on the next flush", got)
	}
}

// THE STOP FLUSHES WHAT THE TIMER HAS NOT: the last calls a draining node's
// passes made are published before the stream it publishes on closes. The
// timer, the refusals and the backlog are internal/coalesce's, and its suite
// holds them; this holds that the ledger runs on them.
func TestAStopFlushesWhatTheTimerHasNot(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	l.Run(t.Context())
	l.Add(call(types.AuxEpisodeCompaction, "", 0, 100, 10))
	l.Stop(t.Context())
	if got := pub.records(t); len(got) != 1 || got[0].Purpose != types.AuxEpisodeCompaction {
		t.Fatalf("records = %+v, want the call made before the stop", got)
	}
	// And a stopped ledger still records — a stop is not a disconnect.
	l.Add(call(types.AuxEpisodeCompaction, "", time.Minute, 100, 10))
	l.Stop(t.Context())
	if len(pub.records(t)) != 2 {
		t.Error("a second stop did not flush what arrived after the first")
	}
}

// A PERSON'S SPEND IS FILED UNDER THE PERSON, never as an agent seat: a person
// is no agent seat and has no agent id, so their spend is named by
// `actor_seat`/`actor_role`, never by `agent_id`/`role` — the second of which
// fills the store's `agent_role` column, read as an agent seat's name.
func TestAPersonsSpendNamesThePerson(t *testing.T) {
	t.Parallel()
	pub := &recorder{}
	l := auxspend.NewLedger(pub, nil)
	c := call(types.AuxAnswerKnowledge, "", 0, 100, 10)
	c.Use.Stage = types.AuxStageOperator
	c.Seat = auxspend.Seat{Person: "maya", PersonRole: "Founder"}
	l.Add(c)
	l.Flush(t.Context())
	got := pub.records(t)
	if len(got) != 1 || got[0].ActorSeat != "maya" || got[0].ActorRole != "Founder" ||
		got[0].RoleName != "" || got[0].Agent != "" {
		t.Fatalf("records = %+v, want maya's, under no agent role", got)
	}
	if pub.got[0].Source != "maya" {
		t.Errorf("source = %q, want the person", pub.got[0].Source)
	}
}

// A NIL LEDGER RECORDS NOTHING AND PANICS NOWHERE: a node with no queue
// publishes no event of any kind, and the seam calls it unconditionally.
func TestANilLedgerIsInert(t *testing.T) {
	t.Parallel()
	var l *auxspend.Ledger
	l.Add(call(types.AuxMemoryFilter, "t-1", 0, 1, 1))
	l.Flush(t.Context())
	l.FlushTurn(t.Context(), "t-1")
	l.Stop(t.Context())
	auxspend.NewLedger(nil, nil).Add(call(types.AuxMemoryFilter, "t-1", 0, 1, 1))
}
