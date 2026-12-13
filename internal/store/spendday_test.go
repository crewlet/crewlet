package store_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// spendCell is the one cell of the one seat a derived day holds, and false
// for a day that holds none.
func spendCell(t *testing.T, db *store.DB, w store.UsageWindow) (store.UsageTokens, bool) {
	t.Helper()
	got, err := db.UsageForDay(t.Context(), w)
	if err != nil {
		t.Fatalf("derive %s: %v", w.Label, err)
	}
	if len(got.Seats) == 0 {
		return store.UsageTokens{}, false
	}
	if len(got.Seats) != 1 || len(got.Seats[0].Tokens) != 1 {
		t.Fatalf("%s holds %+v, want one seat's one cell", w.Label, got.Seats)
	}
	return got.Seats[0].Tokens[0], true
}

// A SPEND COUNTS IN THE DAY ITS CHARGE NAMED, whenever its record was written.
// A review charged either side of midnight and recorded five minutes after it
// counts its first two rounds in the day before and its third in the day it
// was recorded on, as the budget's counters did; and the day before's
// fingerprint moves when the record lands, so the publisher derives it again.
//
// Mutation: count a record in the day its instant falls on, and the day
// before reads nothing; count its days' shares by the record's totals, and
// both days read 150.
func TestASpendCountsInTheDayItsChargeNamed(t *testing.T) {
	t.Parallel()
	db := open(t)
	today := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	yesterday := usageDayOf(today.Add(-24*time.Hour), today)
	w := usageDayOf(today, today.Add(24*time.Hour))
	before, err := db.UsageMark(t.Context(), yesterday)
	if err != nil {
		t.Fatal(err)
	}
	rec := usageRecord(t, "review", "agent_phase_completed", today.Add(5*time.Minute), "seat-1",
		map[string]any{"agent_id": "seat-1", "role": "Dev", "phase": "review", "model": "m-1",
			"rounds":       []any{map[string]any{}, map[string]any{}, map[string]any{}},
			"input_tokens": 140, "output_tokens": 10, "total_tokens": 150,
			"spend_days": []any{
				map[string]any{"day": w.Label, "input_tokens": 45, "output_tokens": 5,
					"total_tokens": 50, "calls": 1},
				map[string]any{"day": yesterday.Label, "input_tokens": 95, "output_tokens": 5,
					"total_tokens": 100, "calls": 2},
			}})
	if err := db.Events().Append(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if after, err := db.UsageMark(t.Context(), yesterday); err != nil || after == before {
		t.Errorf("the day before's fingerprint = (%+v, %v), was %+v: a share charged in it "+
			"landed and the publisher would not derive it again", after, err, before)
	}
	if c, _ := spendCell(t, db, yesterday); c.Total != 100 || c.Input != 95 || c.Calls != 2 {
		t.Errorf("the day before reads %+v, want its share: 100 tokens over 2 calls", c)
	}
	if c, _ := spendCell(t, db, w); c.Total != 50 || c.Input != 45 || c.Calls != 1 {
		t.Errorf("the record's own day reads %+v, want its share: 50 tokens over 1 call", c)
	}
}

// A SPEND RECORD NAMING NO DAY IS COUNTED IN NONE: the day a record carries no
// charge for is not the day it was written on, so a day guessed from its
// instant would count it where no budget did.
func TestASpendEventWithoutDaysIsNotCounted(t *testing.T) {
	t.Parallel()
	db := open(t)
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	w := usageDayOf(day, day.Add(24*time.Hour))
	rec := usageRecord(t, "bare", "agent_phase_completed", day.Add(time.Hour), "seat-1",
		map[string]any{"agent_id": "seat-1", "role": "Dev", "phase": "review",
			"total_tokens": 30, "spend_days": []any{}})
	if err := db.Events().Append(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if c, ok := spendCell(t, db, w); ok {
		t.Errorf("a spend record naming no day counted %+v in the day it was written on", c)
	}
}

// A KEPT SETTLE OF A ROW CHARGED IN AN EARLIER DAY MARKS THAT DAY: a stateless
// node's phase recorded five minutes after midnight, its charge the day before,
// is settled kept here, and the publisher is told to derive from the day the
// charge named, not only from the day the row falls on.
//
// Mutation: mark only the row's instant, and the label reads empty.
func TestAKeptSettleOfALabelledRowRederivesItsDay(t *testing.T) {
	t.Parallel()
	db := open(t)
	log := db.Events()
	today := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	yesterday := dayLabel(today.Add(-time.Hour))
	rec := usageRecord(t, "late", "agent_phase_completed", today.Add(5*time.Minute), "seat-1",
		map[string]any{"agent_id": "seat-1", "role": "Dev", "phase": "review", "total_tokens": 30,
			"spend_days": []any{map[string]any{"day": yesterday, "total_tokens": 30}}})
	if err := log.WriteCustody(t.Context(), store.CustodyBatch{ID: "b-1", Origin: "stateless-1",
		Records: []store.EventRecord{rec}}, today.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := log.SettleCustody(t.Context(), "b-1", true); err != nil {
		t.Fatal(err)
	}
	mark, ok, err := db.UsageRederive(t.Context())
	if err != nil || !ok {
		t.Fatalf("UsageRederive = (%+v, %v, %v), want a mark", mark, ok, err)
	}
	if mark.Label != yesterday || !mark.Since.Equal(today.Add(5*time.Minute)) {
		t.Errorf("the mark is %+v, want the row's instant and the day its charge named, %s",
			mark, yesterday)
	}
}
