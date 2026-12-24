package metrics

import (
	"math"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// THE CATALOGUE IS COMPLETE, and every entry says which failure it makes
// visible: an instrument with no reason is just a number on a page.
func TestEveryInstrumentInTheCatalogueIsRegistered(t *testing.T) {
	t.Parallel()
	entries := Catalogue()
	if len(entries) == 0 {
		t.Fatal("the catalogue is empty")
	}
	if err := Validate(entries); err != nil {
		t.Fatalf("the shipped catalogue is malformed: %v", err)
	}

	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, e := range entries {
		if _, known := r.byName[e.Name]; !known {
			t.Errorf("%q is in the catalogue and not in the recorder", e.Name)
		}
	}
}

// A MALFORMED CATALOGUE IS REFUSED at the point the recorder is built, rather
// than discovered on a dashboard.
func TestAMalformedCatalogueIsRefused(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string][]Instrument{
		"no name": {{Kind: KindCounter, Unit: UnitCount, Shows: "x"}},
		"no unit": {{Name: "a", Kind: KindCounter, Shows: "x"}},
		"no reason": {
			{Name: "a", Kind: KindCounter, Unit: UnitCount},
		},
		"declared twice": {
			{Name: "a", Kind: KindCounter, Unit: UnitCount, Shows: "x"},
			{Name: "a", Kind: KindGauge, Unit: UnitCount, Shows: "y"},
		},
		"a histogram in a unit with no boundaries": {
			{Name: "a", Kind: KindHistogram, Unit: UnitSeconds, Shows: "x"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Validate(entries); err == nil {
				t.Error("accepted")
			}
		})
	}
}

// ATTRIBUTE CARDINALITY IS CLOSED BY CONSTRUCTION: an attribute the catalogue
// does not declare is dropped rather than carried.
//
// Mutation: keep undeclared attributes and one caller passing a task key opens
// a time series per task, which is how a metrics backend falls over.
func TestAttributeCardinalityIsClosed(t *testing.T) {
	t.Parallel()
	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.Add(StatelogReadServed, 1, Attrs{
		"domain": "tracker", "level": "linearizable",
		// Undeclared, so dropped.
		"task_key": "ENG-1",
	})
	got := r.Read()
	if len(got) != 1 {
		t.Fatalf("series = %d, want 1", len(got))
	}
	if _, leaked := got[0].Attrs["task_key"]; leaked {
		t.Error("an undeclared attribute reached the series: cardinality here " +
			"is bounded by the catalogue, and a per-object attribute is a " +
			"time series per object")
	}
	if got[0].Attrs["domain"] != "tracker" || got[0].Attrs["level"] != "linearizable" {
		t.Errorf("declared attributes = %v, want both kept", got[0].Attrs)
	}
}

// AN UNKNOWN NAME IS DROPPED, so a typo cannot become an undocumented series.
func TestAnUnknownInstrumentIsDropped(t *testing.T) {
	t.Parallel()
	r, _ := New()
	r.Add("crewlet.statelog.read.serverd", 1, nil) // typo
	if got := r.Read(); len(got) != 0 {
		t.Errorf("a misspelled instrument created %d series: it would be a "+
			"time series with no catalogue entry and no documentation", len(got))
	}
}

// THE QUANTILE NEVER UNDERSTATES, which is the direction a budget check wants
// to be wrong in.
func TestQuantileIsAnUpperBound(t *testing.T) {
	t.Parallel()
	r, _ := New()
	// p95 must land on the fast side and p100 must see the slow one.
	for range 99 {
		r.Observe(StatelogBarrierDuration, 2*time.Millisecond, Attrs{"domain": "d"})
	}
	r.Observe(StatelogBarrierDuration, 8*time.Second, Attrs{"domain": "d"})

	s := r.Read()[0]
	p95 := s.Quantile(0.95)
	if p95 > 4 {
		t.Errorf("p95 = %v ms, want the fast bucket: one slow observation in a "+
			"hundred must not move it", p95)
	}
	if p95 < 2 {
		t.Errorf("p95 = %v ms, want at least the 2 ms actually observed: the "+
			"estimate is the bucket's UPPER boundary and must never "+
			"understate", p95)
	}
	if p100 := s.Quantile(1); p100 < 8000 {
		t.Errorf("p100 = %v ms, want the 8 s observation to be visible", p100)
	}
	if got := s.Quantile(0); got != 0 {
		t.Errorf("Quantile(0) = %v, want 0", got)
	}
	if s.Count != 100 {
		t.Errorf("count = %d, want 100", s.Count)
	}
	if math.Abs(s.Sum-(99*2+8000)) > 1 {
		t.Errorf("sum = %v, want ~%v", s.Sum, 99*2+8000)
	}
}

// A WINDOWED VALUE FORGETS AFTER 24 HOURS, which is what makes `_24h` mean
// something definite.
//
// Mutation: a maximum since boot, and one sixteen-second transaction last
// Tuesday masks every transaction after it.
func TestAWindowedValueForgetsAfter24Hours(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	w := NewWindow(clock)

	w.Add("refusals", 5)
	w.Max("longest_tx_ms", 16000)
	if got := w.Total("refusals"); got != 5 {
		t.Fatalf("total = %d, want 5", got)
	}
	if got := w.Peak("longest_tx_ms"); got != 16000 {
		t.Fatalf("peak = %v, want 16000", got)
	}

	// TWELVE HOURS ON: still inside the window.
	at = at.Add(12 * time.Hour)
	w.Add("refusals", 2)
	if got := w.Total("refusals"); got != 7 {
		t.Errorf("total after 12h = %d, want 7", got)
	}

	// TWENTY-FIVE HOURS FROM THE FIRST: the first hour is gone.
	at = at.Add(13 * time.Hour)
	if got := w.Total("refusals"); got != 2 {
		t.Errorf("total after 25h = %d, want only the later 2: the first "+
			"hour's contribution has to leave the window", got)
	}
	if got := w.Peak("longest_tx_ms"); got != 0 {
		t.Errorf("peak after 25h = %v, want 0: a maximum with no window is a "+
			"number from last week masking today's", got)
	}
}

// AN EVENT IS FILED AT THE HOUR IT HAPPENED, when the count names one, so a
// node replaying days of barriers in minutes does not read them as one day.
// An instant older than the window counts toward nothing, one inside it leaves
// with its own hour, and one ahead of this clock lands in the current hour.
//
// Mutation: AddAt filing at the current hour, and the replayed three days count.
func TestAnEventIsFiledAtTheHourItHappened(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	w := NewWindow(func() time.Time { return at })

	w.AddAt("barriers", 500, at.Add(-72*time.Hour))
	w.AddAt("barriers", 7, at.Add(-25*time.Hour))
	if got := w.Total("barriers"); got != 0 {
		t.Fatalf("events from before the window count %d, want none", got)
	}
	w.AddAt("barriers", 3, at.Add(-20*time.Hour))
	w.AddAt("barriers", 2, at.Add(-5*time.Minute))
	w.AddAt("barriers", 1, at.Add(3*time.Hour))
	if got := w.Total("barriers"); got != 6 {
		t.Fatalf("events inside the window and one ahead of this clock count %d, want 6", got)
	}

	// Five hours on, the one from twenty hours earlier has left.
	at = at.Add(5 * time.Hour)
	if got := w.Total("barriers"); got != 3 {
		t.Errorf("five hours on the window counts %d, want 3: an event leaves "+
			"with the hour it happened in, not the hour it was counted in", got)
	}
}

// A YOUNG WINDOW SAYS SO. A node up for ten minutes reporting no refusals in
// a day is telling an operator something it cannot know.
func TestAYoungWindowIsLabelledPartial(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	w := NewWindow(func() time.Time { return at })

	if !w.Partial() {
		t.Error("a window created a moment ago is not marked partial")
	}
	at = at.Add(10 * time.Minute)
	if !w.Partial() {
		t.Error("a ten-minute-old window is not marked partial")
	}
	if got := w.Since(); got != 10*time.Minute {
		t.Errorf("Since() = %v, want 10m", got)
	}
	at = at.Add(24 * time.Hour)
	if w.Partial() {
		t.Error("a window older than its own period is still marked partial")
	}
}

// EVERY INSTRUMENT HAS ITS OWN NAME. A duplicate ships as two reference rows
// an operator must choose between and two series each carrying half the
// events.
func TestNoTwoInstrumentsShareAName(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, inst := range Catalogue() {
		if _, dup := seen[inst.Name]; dup {
			t.Errorf("%q appears twice — one measurement under two entries is "+
				"two series each carrying half the events", inst.Name)
		}
		seen[inst.Name] = inst.Shows
	}

	// AND NO TWO NAMES DIFFER ONLY IN A SEPARATOR: `a.b.c` and `a.b_c` are
	// one name to a reader and two to every collector.
	flat := map[string]string{}
	for name := range seen {
		key := strings.ReplaceAll(name, "_", ".")
		if first, dup := flat[key]; dup {
			t.Errorf("%q and %q differ only in a separator — one of them is a "+
				"second spelling of the other", first, name)
		}
		flat[key] = name
	}
}

// AN ALARM MUST BE ABLE TO GO OUT, and against a cumulative counter it cannot:
// from [Recorder.Read]'s totals one search over part of the corpus lights
// `search_scoped` for the life of the process; from [Recorder.ReadWindow] it clears once its
// hour rolls out. `crewlet retention status` exits on these alarms, so one that
// cannot clear is a cron that fires for ever.
func TestAWindowedCounterFallsBackToZeroAndACumulativeOneNever(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r = r.WithClock(clock)

	total := func(read func() []Snapshot) uint64 {
		for _, s := range read() {
			if s.Name == StatelogReadRefusals {
				return s.Total
			}
		}
		return 0
	}

	r.Add(StatelogReadRefusals, 1, Attrs{"domain": "tracker", "code": "stalled"})
	if got := total(r.ReadWindow); got != 1 {
		t.Fatalf("windowed total right after the event = %d, want 1", got)
	}
	if got := total(r.Read); got != 1 {
		t.Fatalf("cumulative total right after the event = %d, want 1", got)
	}

	// A day later, with nothing since.
	at = at.Add(Buckets*time.Hour + time.Hour)
	if got := total(r.ReadWindow); got != 0 {
		t.Errorf("windowed total a day later = %d, want 0 — an alarm built on "+
			"this can never go out", got)
	}
	if got := total(r.Read); got != 1 {
		t.Errorf("cumulative total a day later = %d, want 1 — the counter an "+
			"exporter diffs must keep growing", got)
	}
}

// A WINDOWED QUANTILE IS A QUANTILE, not the window's maximum, which would
// fire every p95 alarm on the single worst observation.
func TestTheWindowKeepsADistributionRatherThanAPeak(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	r, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r = r.WithClock(func() time.Time { return at })

	for range 99 {
		r.Observe(StatelogBarrierDuration, time.Millisecond, Attrs{"domain": "tracker"})
	}
	r.Observe(StatelogBarrierDuration, 30*time.Second, Attrs{"domain": "tracker"})

	var windowed Snapshot
	for _, s := range r.ReadWindow() {
		if s.Name == StatelogBarrierDuration {
			windowed = s
		}
	}
	if windowed.Count != 100 {
		t.Fatalf("windowed count = %d, want 100 — the bins did not reach the reading",
			windowed.Count)
	}
	p95 := windowed.Quantile(0.95)
	peak := r.Window().Peak(seriesKey(StatelogBarrierDuration,
		[]string{"domain"}, Attrs{"domain": "tracker"}))
	if p95 >= peak {
		t.Errorf("windowed p95 = %v and peak = %v — a p95 at or above the peak "+
			"means the reading is a maximum wearing a quantile's name", p95, peak)
	}
	if p95 > 16 {
		t.Errorf("windowed p95 = %v ms, want the fast bucket: ninety-nine "+
			"observations at 1 ms and one at 30 s has a p95 near 1 ms", p95)
	}
}

// AN UNSET GAUGE IS ABSENT FROM BOTH READERS, and only a gauge can be unset
// ([Recorder.Unset]): a measurement that became unknown must not keep
// exporting its last figure, and a counter is a history.
func TestAnUnsetGaugeIsAbsentFromBothReaders(t *testing.T) {
	t.Parallel()
	rec, err := New()
	if err != nil {
		t.Fatal(err)
	}
	at := Attrs{"domain": "tracker"}
	rec.Set(StatelogLogBytesPerDay, 1<<20, at)
	rec.Set(StatelogLogBytesPerDay, 2<<20, Attrs{"domain": "pages"})
	rec.Add(StatelogBarrierAppends, 3, Attrs{"domain": "tracker"})
	rec.Unset(StatelogLogBytesPerDay, at)
	rec.Unset(StatelogBarrierAppends, Attrs{"domain": "tracker"})

	for name, read := range map[string][]Snapshot{
		"cumulative": rec.Read(), "windowed": rec.ReadWindow(),
	} {
		var gauges, counters int
		for _, s := range read {
			switch {
			case s.Name == StatelogLogBytesPerDay && s.Attrs["domain"] == "tracker":
				t.Errorf("the %s reader still carries the unset gauge: %+v", name, s)
			case s.Name == StatelogLogBytesPerDay:
				gauges++
			case s.Name == StatelogBarrierAppends:
				counters++
			}
		}
		if gauges != 1 {
			t.Errorf("the %s reader lost the gauge nobody unset", name)
		}
		if counters != 1 {
			t.Errorf("the %s reader lost a counter, which is a history", name)
		}
	}

	// AND A PEAK FROM BEFORE IT IS NOT READ BACK when it is measured again.
	rec.Set(StatelogLogBytesPerDay, 10, at)
	for _, s := range rec.ReadWindow() {
		if s.Name == StatelogLogBytesPerDay && s.Attrs["domain"] == "tracker" &&
			s.Value != 10 {
			t.Errorf("the windowed reading is %v, want the new measurement alone",
				s.Value)
		}
	}
}

// A GAUGE SEVERAL WRITERS SHARE READS THEIR SUM ([Recorder.Tally]): each
// writer's handle is the series' one, so their moves add up and a writer that
// ends takes away only its share; the windowed reading keeps the highest sum a
// reader took. A counter has no tally, since it only ever rises, and a
// tallied gauge outlives an Unset its writers would count on past.
//
// Mutation: Tally answers a new handle per caller: the second writer's 4 is
// all a reading sees, red.
func TestAGaugeSeveralWritersShareReadsTheirSum(t *testing.T) {
	t.Parallel()
	rec, err := New()
	if err != nil {
		t.Fatal(err)
	}
	at := Attrs{"domain": "tracker"}
	first, second := rec.Tally(StatelogLogBytesPerDay, at), rec.Tally(StatelogLogBytesPerDay, at)
	first.Shift(3)
	second.Shift(4)
	rec.Read()
	second.Shift(-2)
	rec.Unset(StatelogLogBytesPerDay, at)
	if c := rec.Tally(StatelogBarrierAppends, at); c != nil {
		t.Errorf("a counter answered a tally: %p", c)
	}
	for name, read := range map[string][]Snapshot{
		"cumulative": rec.Read(), "windowed": rec.ReadWindow(),
	} {
		want := map[string]float64{"cumulative": 5, "windowed": 7}[name]
		found := false
		for _, s := range read {
			if s.Name == StatelogLogBytesPerDay {
				found = true
				if s.Value != want {
					t.Errorf("the %s reading is %v, want %v", name, s.Value, want)
				}
			}
		}
		if !found {
			t.Errorf("the %s reader carries no tallied gauge", name)
		}
	}
}

// A TALLY MOVES WITHOUT THE RECORDER'S LOCK, which a writer on a hot path
// (every signed request a guard takes) would otherwise queue on behind every
// other write and read in the process. It holds its count and nothing else,
// so no move can reach the recorder or its lock; asked of its shape, so a
// handle that grew a way back to the recorder fails here at once rather than
// deadlocking a test until its timeout.
//
// Mutation: give Tally a *Recorder to lock in Shift: two fields, red.
func TestATallyMovesWithoutTheRecordersLock(t *testing.T) {
	t.Parallel()
	shape := reflect.TypeFor[Tally]()
	if shape.NumField() != 1 || shape.Field(0).Type != reflect.TypeFor[atomic.Int64]() {
		t.Errorf("a Tally is %v, want its count alone (one atomic.Int64)", shape)
	}
	rec, err := New()
	if err != nil {
		t.Fatal(err)
	}
	tally := rec.Tally(StatelogLogBytesPerDay, Attrs{"domain": "tracker"})
	tally.Shift(2)
	tally.Shift(1)
	if n := tally.n.Load(); n != 3 {
		t.Errorf("the tally reads %d, want 3", n)
	}
}

// A node run without metrics holds a nil Recorder, and every write to it is a
// no-op rather than a panic at an unguarded write site.
func TestANilRecorderRecordsNothing(t *testing.T) {
	t.Parallel()
	var r *Recorder
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	r.Add(WorkPickups, 1, Attrs{"outcome": "woken"})
	r.AddAt(WorkPickups, 1, at, Attrs{"outcome": "woken"})
	r.Observe(WorkPickups, time.Second, nil)
	r.ObserveValue(WorkPickups, 1, nil)
	r.Set(WorkPickups, 1, nil)
	r.Tally(WorkPickups, nil).Shift(1)
	r.Unset(WorkPickups, nil)
}
