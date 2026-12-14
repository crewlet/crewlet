package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// seedPhase writes one completed phase with the promoted counts.
func seedPhase(t *testing.T, log *store.EventLog, id string, at time.Time, role string, tokens int) {
	t.Helper()
	seedSpend(t, log, "agent_phase_completed", id, at, role, map[string]any{
		"role": role, "phase": "execute", "model": "sonnet",
		"input_tokens": tokens, "output_tokens": 0, "total_tokens": tokens,
	})
}

// seedLaunch writes one collected launch of an executor's run — no phase of
// its own, filed under the executor's — with the price its harness reported.
func seedLaunch(t *testing.T, log *store.EventLog, id string, at time.Time,
	role string, tokens int, usd float64) {

	t.Helper()
	seedSpend(t, log, "executor_collected", id, at, role, map[string]any{
		"role": role, "model": "sonnet", "launch_id": id,
		"input_tokens": tokens, "output_tokens": 0, "total_tokens": tokens,
		"cost_usd": usd,
	})
}

// seedSpend writes one spend record of eventType, its spend derived by the
// writer from its payload.
func seedSpend(t *testing.T, log *store.EventLog, eventType, id string, at time.Time,
	role string, body map[string]any) {

	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), store.EventRecord{
		ID: id, Type: eventType, Time: at,
		Category: "lifecycle", Actor: role,
		Tags:    map[string]string{"agent_role": role, "model": "sonnet"},
		Payload: payload,
	}); err != nil {
		t.Fatalf("append %s: %v", id, err)
	}
}

// THE PRICE IS A COLUMN NOWHERE, and it is the one value here still read out
// of the payload.
//
// Only a subscription harness reports one — on a launch of an executor's
// run, which is the one record that carries a price — so promoting it would
// be a migration and a column that is NULL on almost every row of the table.
// What matters is that the read carries it at all: without it the rollup's
// currency total is zero for every window, which renders as a company that has
// never spent a cent rather than as one whose backend does not quote.
func TestALaunchsPriceReachesTheRollup(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Add(-time.Hour)
	seedLaunch(t, log, "l1", base, "PM", 100, 0.25)
	seedPhase(t, log, "p2", base.Add(time.Minute), "PM", 50)

	got, err := log.PhaseTokens(t.Context(), store.PhaseTokenQuery{FloorAt: time.Now(), At: time.Now(), SinceDays: 1})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("records = %d, want two", len(got))
	}
	var total float64
	for _, r := range got {
		total += r.CostUSD
	}
	if total != 0.25 {
		t.Errorf("summed price = %v, want 0.25 — the payload's own cost_usd", total)
	}
}

// A WINDOW IS TWO INSTANTS, which a day count cannot name.
//
// A cost explorer's range control produces two edges, and its
// compare-to-previous asks for the window immediately before the one on
// screen. Neither is "N days back from now", and a reader that could only be
// asked the second question answers the first one with the wrong rows.
func TestAnInstantWindowSelectsExactlyItsOwnRows(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	base := time.Now().UTC().Truncate(time.Hour).Add(-4 * time.Hour)
	seedPhase(t, log, "before", base.Add(-time.Minute), "PM", 1)
	seedPhase(t, log, "edge", base, "PM", 2)
	seedPhase(t, log, "inside", base.Add(30*time.Minute), "PM", 4)
	seedPhase(t, log, "after", base.Add(time.Hour), "PM", 8)

	got, err := log.PhaseTokens(t.Context(), store.PhaseTokenQuery{
		FloorAt: time.Now(), At: time.Now(),
		Since: base, Until: base.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	var sum int
	for _, r := range got {
		sum += r.TotalTokens
	}
	// 2 + 4: the lower edge is inclusive and the upper exclusive, so two
	// adjacent windows share their boundary instant without either losing
	// it or counting it twice.
	if sum != 6 {
		t.Errorf("tokens in [base, base+1h) = %d, want 6 — got %d rows", sum, len(got))
	}
}

// THE READ IS MEASURED FROM THE INSTANT IT IS HANDED, never from a second
// reading of this package's clock.
//
// Every caller heads its answer with [store.PhaseTokenQuery.Window] at an
// instant of its own, and the rows beneath that heading are that window's only
// if the read measures from the same instant — the one the caller pins on the
// query. A day back from an instant two days ago is a window this package's
// clock would never choose, so which of the two records comes back says which
// instant the read was measured from.
func TestAPhaseTokenReadIsMeasuredFromTheInstantItIsHanded(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	wall := time.Now().UTC()
	at := wall.Add(-48 * time.Hour)
	seedPhase(t, log, "then", at.Add(-time.Hour), "PM", 1)
	seedPhase(t, log, "now", wall.Add(-time.Hour), "PM", 2)

	got, err := log.PhaseTokens(t.Context(), store.PhaseTokenQuery{FloorAt: at, SinceDays: 1, At: at})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	if len(got) != 1 || got[0].EventID != "then" {
		t.Errorf("a day back from %s read %+v, want the one record inside it — "+
			"the rows are not the window the caller's heading names", at, got)
	}
}

// A PINNED WINDOW IS CUT AND FLOORED AT ITS OWN INSTANT.
//
// A fleet cuts the spend window on the asker's clock and sends the instant
// with it ([store.PhaseTokenQuery.At]), and by the time a peer reads, that
// instant is in the peer's past. The read cut the window against its own clock
// instead: the floor rose past the records just above the asker's, and the
// open top edge reached records the asker's window ends before.
//
// Mutation: cut the window in [store.EventLog.PhaseTokens] against `now()`
// rather than the query's instant, and the record above the floor is lost
// while the one after the instant is counted.
func TestAPinnedSpendWindowIsCutAtItsOwnInstant(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	at := time.Now().UTC().Add(-time.Hour)
	floor := at.Add(-time.Duration(store.MaxPhaseTokenDays) * 24 * time.Hour)
	seedPhase(t, log, "above-the-floor", floor.Add(time.Minute), "PM", 7)
	seedPhase(t, log, "under-the-floor", floor.Add(-time.Minute), "PM", 100)
	seedPhase(t, log, "after-the-instant", at.Add(time.Minute), "PM", 1000)

	got, err := log.PhaseTokens(t.Context(), store.PhaseTokenQuery{
		FloorAt:   at,
		SinceDays: store.MaxPhaseTokenDays, At: at,
	})
	if err != nil {
		t.Fatalf("phase tokens: %v", err)
	}
	var sum int
	for _, r := range got {
		sum += r.TotalTokens
	}
	if sum != 7 {
		t.Errorf("tokens = %d over %d records, want 7 — the record above the floor under "+
			"the instant, and nothing past the instant itself", sum, len(got))
	}
}

// AND THE FLOOR IS REPORTED, not silently applied.
//
// A request further back than the table's retention cannot return more rows.
// Honouring it would make a scan of the whole table look like a supported
// query; applying it silently would put a decade's heading over a month of
// data, which is a lie about the numbers beside it.
func TestAWindowBelowTheFloorIsRaisedAndSaidSo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	q := store.PhaseTokenQuery{Since: now.AddDate(-3, 0, 0)}
	since, until := q.Window(now, now)
	want := now.Add(-time.Duration(store.MaxPhaseTokenDays) * 24 * time.Hour)
	if !since.Equal(want) {
		t.Errorf("since = %s, want the floor at %s", since, want)
	}
	// AN UNBOUNDED TOP EDGE IS REPORTED AS NOW, never as the zero time:
	// that is the instant the query actually covers through, and every
	// caller that got the zero wrote the same fixup back — which is how a
	// chart and the figures above it came to disagree about where a window
	// ends.
	if !until.Equal(now) {
		t.Errorf("until = %s, want now (%s)", until, now)
	}

	// A DAY COUNT STILL WORKS, and past the ceiling lands on the same floor.
	if since, _ := (store.PhaseTokenQuery{SinceDays: 9000}).Window(now, now); !since.Equal(want) {
		t.Errorf("since from a day count = %s, want the floor at %s", since, want)
	}
	// AND AN ABSENT ONE IS THE DEFAULT WINDOW, not the floor: a caller that
	// named nothing asked for a week, and answering with a month would make
	// every unparameterised read scan four times what it meant to.
	if since, _ := (store.PhaseTokenQuery{}).Window(now, now); !since.Equal(
		now.Add(-time.Duration(store.DefaultPhaseTokenDays) * 24 * time.Hour)) {
		t.Errorf("since with nothing named = %s, want the default window", since)
	}
}

// AN INVERTED WINDOW COLLAPSES rather than reading as a quiet company.
//
// until < since names no rows, and a reader that let it through would hand the
// SQL a range the store answers as empty — which is indistinguishable from a
// company that spent nothing.
func TestAnInvertedWindowCoversNothingRatherThanEverything(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	since, until := store.PhaseTokenQuery{
		Since: now.Add(-time.Hour), Until: now.Add(-2 * time.Hour),
	}.Window(now, now)
	if !since.Equal(until) {
		t.Errorf("window = %s..%s, want an empty one at the later edge", since, until)
	}
}
