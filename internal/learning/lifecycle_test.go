package learning

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// t0 is the instant every test calls "now". Ages are counted back from it, so
// a row's eligibility is a property of the fixture rather than of the clock.
var t0 = time.Date(2026, 8, 20, 9, 0, 0, 0, time.UTC)

func daysAgo(n int) time.Time { return t0.AddDate(0, 0, -n) }

func rawEp(id string, at time.Time, tools ...string) Episode {
	return Episode{
		ID: id, Handle: "ceo", Role: "CEO", TurnID: "turn-" + id,
		StartedAt: at.Add(-time.Minute), EndedAt: at,
		PlanSummary: "plan " + id, TaskSummary: "task " + id,
		ToolSequence: tools, ReviewOutcome: "done",
		Duration: 2 * time.Second, WorkKey: "wk-" + id,
	}
}

func newLife(t *testing.T, o Options) (*Lifecycle, *Episodes) {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "l.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	return NewLifecycle(db, o), NewEpisodes(db)
}

func write(t *testing.T, e *Episodes, eps ...Episode) {
	t.Helper()
	for _, ep := range eps {
		wrote, err := e.Append(context.Background(), ep)
		if err != nil {
			t.Fatalf("Append(%s): %v", ep.ID, err)
		}
		if !wrote {
			t.Fatalf("Append(%s) was collapsed as a duplicate", ep.ID)
		}
	}
}

// held is the ids of every episode a seat holds, sorted.
func held(t *testing.T, e *Episodes, handle string) []string {
	t.Helper()
	all, err := e.Recent(context.Background(), handle, 10_000)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	out := make([]string, len(all))
	for i, ep := range all {
		out[i] = ep.ID
	}
	slices.Sort(out)
	return out
}

func mustPass(t *testing.T, l *Lifecycle) PassResult {
	t.Helper()
	res, err := l.Pass(context.Background(), "ceo", t0)
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	return res
}

// A MID-STATE ROW GOES AT FOURTEEN DAYS; A SETTLED ONE STAYS. A self_iterate
// round is half a turn the reattempt replaces, and an outcome outside the
// settled pair (another build's, or a hand-written one) is mid-state too, or
// it would never be swept at all.
//
// Mutation: compare the horizon with <= instead of <, or keep 'cancelled'
// rows, or drop the fresh row: this goes red.
func TestAMidStateEpisodeIsDroppedAtFourteenDays(t *testing.T) {
	t.Parallel()
	l, e := newLife(t, Options{})

	iterating := rawEp("iterating", daysAgo(15), "slack_post")
	iterating.ReviewOutcome = "self_iterate"
	unknown := rawEp("unknown", daysAgo(15), "slack_post")
	unknown.ReviewOutcome = "cancelled"
	fresh := rawEp("fresh", daysAgo(13), "slack_post")
	fresh.ReviewOutcome = "self_iterate"
	edge := rawEp("edge", daysAgo(14), "slack_post")
	edge.ReviewOutcome = "self_iterate"
	failed := rawEp("failed", daysAgo(15), "slack_post")
	failed.ReviewOutcome = "failed"
	write(t, e, iterating, unknown, fresh, edge, failed)

	res := mustPass(t, l)
	if res.NonTerminalDropped != 2 {
		t.Errorf("dropped %d mid-state rows, want the two past 14 days", res.NonTerminalDropped)
	}
	if got, want := held(t, e, "ceo"), []string{"edge", "failed", "fresh"}; !slices.Equal(got, want) {
		t.Errorf("surviving rows = %v, want %v", got, want)
	}
}

// A TURN THAT CALLED NO TOOLS GOES AT NINETY DAYS: a conversation, which
// decays with its thread. A tool-using turn of the same age stays, and so does
// a tool-free one inside the horizon.
//
// Mutation: drop the tool-sequence clause, or the empty-list spelling, or
// halve the horizon: this goes red.
func TestAToolFreeEpisodeIsDroppedAtNinetyDays(t *testing.T) {
	t.Parallel()
	l, e := newLife(t, Options{})
	emptyList := rawEp("chat-empty-list", daysAgo(91))
	emptyList.ToolSequence = []string{}
	write(t, e,
		rawEp("chat-old", daysAgo(91)),
		emptyList,
		rawEp("chat-new", daysAgo(89)),
		rawEp("tooled-old", daysAgo(120), "slack_post"),
	)

	res := mustPass(t, l)
	if res.ToolFreeDropped != 2 {
		t.Errorf("dropped %d tool-free turns, want the 2 past 90 days", res.ToolFreeDropped)
	}
	if got, want := held(t, e, "ceo"), []string{"chat-new", "tooled-old"}; !slices.Equal(got, want) {
		t.Errorf("surviving rows = %v, want %v", got, want)
	}
}

// A SEAT KEEPS ITS NEWEST EPISODES UP TO THE COUNT BOUND, in the order every
// listing reads them (ended_at, then id, newest first), whatever they hold:
// the bound is what holds the recall scan to its latency budget, and the two
// horizons alone leave a busy seat's settled tool-using turns unbounded. Ties
// on the instant are broken by id, so the cut lands on exactly the bound.
// Another seat's rows are not counted against this one's.
//
// Mutation: keep the oldest instead, order by ended_at alone, delete with < on
// the id, or count across seats: this goes red.
func TestASeatKeepsItsNewestEpisodesUpToTheCountBound(t *testing.T) {
	t.Parallel()
	l, e := newLife(t, Options{MaxEpisodes: 5})
	for i := range 8 {
		write(t, e, rawEp(fmt.Sprintf("e%d", i), daysAgo(10-i), "slack_post"))
	}
	// Two rows on one instant either side of the cut: e8 and e9 both end at
	// day 1, newest of all, so e9 (the higher id) lists first.
	write(t, e, rawEp("e8", daysAgo(1), "slack_post"), rawEp("e9", daysAgo(1), "slack_post"))
	theirs := rawEp("theirs", daysAgo(30), "slack_post")
	theirs.Handle, theirs.WorkKey = "cfo", "wk-theirs"
	write(t, e, theirs)

	res := mustPass(t, l)
	if res.OverCountDropped != 5 {
		t.Errorf("dropped %d past the count, want the 5 oldest of 10", res.OverCountDropped)
	}
	if got, want := held(t, e, "ceo"), []string{"e5", "e6", "e7", "e8", "e9"}; !slices.Equal(got, want) {
		t.Errorf("surviving rows = %v, want the newest five %v", got, want)
	}
	if got := held(t, e, "cfo"); !slices.Equal(got, []string{"theirs"}) {
		t.Errorf("another seat's rows = %v, want them untouched", got)
	}
	if again := mustPass(t, l); again.Dropped() != 0 {
		t.Errorf("a second pass dropped %+v from a seat at its bound", again)
	}
}

// THE SHIPPED BOUND IS FIVE HUNDRED: a seat holding exactly that many loses
// nothing, and the five hundred and first turn takes the oldest with it.
//
// Mutation: set defaultMaxEpisodes to anything else, or OFFSET by one less:
// this goes red.
func TestTheShippedCountBoundIsFiveHundred(t *testing.T) {
	t.Parallel()
	l, e := newLife(t, Options{})
	at := daysAgo(30)
	for i := range 500 {
		write(t, e, rawEp(fmt.Sprintf("e%03d", i), at.Add(time.Duration(i)*time.Minute), "x"))
	}
	if res := mustPass(t, l); res.Dropped() != 0 {
		t.Fatalf("a seat at exactly the bound lost %+v", res)
	}
	write(t, e, rawEp("e500", at.Add(500*time.Minute), "x"))
	res := mustPass(t, l)
	got := held(t, e, "ceo")
	if res.OverCountDropped != 1 || len(got) != 500 || slices.Contains(got, "e000") {
		t.Errorf("the 501st turn dropped %d and left %d rows (oldest kept: %v), want the "+
			"oldest gone and 500 left", res.OverCountDropped, len(got), slices.Contains(got, "e000"))
	}
}

// THE HORIZONS RUN BEFORE THE COUNT BOUND, so the bound never reaches past a
// row a horizon would have taken anyway to one still inside both.
//
// Mutation: run the count bound first: the fresh tooled row goes, and this is
// red.
func TestTheHorizonsTakeTheirRowsBeforeTheCountBound(t *testing.T) {
	t.Parallel()
	l, e := newLife(t, Options{MaxEpisodes: 2})
	write(t, e,
		rawEp("chat-old", daysAgo(100)),
		rawEp("tooled-a", daysAgo(5), "x"),
		rawEp("tooled-b", daysAgo(4), "x"),
	)
	res := mustPass(t, l)
	if res.ToolFreeDropped != 1 || res.OverCountDropped != 0 {
		t.Errorf("result = %+v, want the aged chat turn taken by its horizon and nothing "+
			"by the count", res)
	}
	if got, want := held(t, e, "ceo"), []string{"tooled-a", "tooled-b"}; !slices.Equal(got, want) {
		t.Errorf("surviving rows = %v, want %v", got, want)
	}
}

func TestAPassNeedsASeat(t *testing.T) {
	t.Parallel()
	l, _ := newLife(t, Options{})
	if _, err := l.Pass(context.Background(), "", t0); err == nil {
		t.Error("a pass with no seat was accepted")
	}
}

// THE PASS'S DEFAULTS ARE THE KNOBS AN OPERATOR EDITS. Two packages carry the
// numbers: this one applies them and config is what an operator reads, so a
// zero Options must behave exactly as the shipped config does.
//
// Mutation: change any default on one side only: this goes red.
func TestDefaultsMatchTheKnobsAnOperatorEdits(t *testing.T) {
	t.Parallel()
	want := config.DefaultEpisodeLifecycle()
	got := Options{}.WithDefaults()
	for _, c := range []struct {
		field    string
		got, cfg int
	}{
		{"max_raw_episodes_per_agent", got.MaxEpisodes, want.MaxRawEpisodesPerAgent},
		{"non_terminal_max_age_days", int(got.NonTerminalMaxAge / day), want.NonTerminalMaxAgeDays},
		{"tool_free_max_age_days", int(got.ToolFreeMaxAge / day), want.ToolFreeMaxAgeDays},
	} {
		if c.got != c.cfg {
			t.Errorf("%s: lifecycle default %d, config default %d", c.field, c.got, c.cfg)
		}
	}
}

// BenchmarkRecallScan is where defaultMaxEpisodes comes from. Recall is a
// brute scan of every embedded row a seat owns in every turn's prefetch, so
// the row count IS a per-turn latency budget. Measured at the pin, 30
// iterations per cell, 1 536 dimensions:
//
//	100 rows    1.9 ms
//	250 rows    2.8 ms
//	500 rows    3.9 ms   <- defaultMaxEpisodes
//	1000 rows   7.3 ms
//	2000 rows  15.2 ms
//
// Linear at 7.5 µs per row (500 → 2 000 slope) over a fixed ~1.1 ms per query.
func BenchmarkRecallScan(b *testing.B) {
	const dim = 1536
	for _, n := range []int{100, 250, 500, 1000, 2000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			db := storetest.OpenNode(b, filepath.Join(b.TempDir(), "l.db"),
				store.Options{EmbeddingDim: dim})
			b.Cleanup(func() { _ = db.Close() })
			e := NewEpisodes(db)
			rng := rand.New(rand.NewPCG(1, 2))
			vec := func() []float32 {
				v := make([]float32, dim)
				for i := range v {
					v[i] = rng.Float32()
				}
				return v
			}
			for i := range n {
				ep := rawEp(fmt.Sprintf("e%04d", i), t0.Add(time.Duration(i)*time.Minute))
				ep.Embedding, ep.EmbeddingModel = vec(), "bench-embedding"
				if _, err := e.Append(b.Context(), ep); err != nil {
					b.Fatal(err)
				}
			}
			q := RecallQuery{Handle: "ceo", Embedding: vec(), Model: "bench-embedding", Limit: 5}
			b.ResetTimer()
			for b.Loop() {
				if _, err := e.Recall(context.Background(), q); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
