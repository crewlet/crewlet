package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// damagesRow leaves body under domain's trim row, as something other than the engine would.
func damagesRow(t *testing.T, back *Backends, domain, body string) {
	t.Helper()
	if _, err := rowsBucket(t, back).Put(t.Context(), coord.FloorKey(domain), []byte(body)); err != nil {
		t.Fatalf("damage %s's row: %v", domain, err)
	}
	if _, _, err := back.Fleet.Floor(t.Context(), domain); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Fatalf("the premise: %s's row reads (%v)", domain, err)
	}
}

// trimsAs is a retention of e's under another name than its own loop's, so a row says which of them wrote it.
func trimsAs(e *Engine, node string) *retention {
	s := e.core.Load().log
	return onDutysClock(&retention{fleet: e.backends.Fleet, state: s, db: e.backends.Store, nodeID: node,
		estate: func() statelog.ReadEstate { return s.estate().Reader() }})
}

// ticksOne is r's tick on one log.
func ticksOne(t *testing.T, r *retention, running *runningLog) error {
	t.Helper()
	shared, err := r.read(t.Context())
	if err != nil {
		t.Fatalf("read the tick's inputs: %v", err)
	}
	return trimLog(t.Context(), r, running, shared)
}

// A NODE STARTS BESIDE A DAMAGED TRIM ROW, and its own first trim writes that row anew, with nobody's help: alone on a
// broker that opens no port, nobody could give any.
//
// Mutations: end the start over the row; have the trim refuse it.
func TestANodeAloneStartsBesideADamagedTrimRowAndMendsIt(t *testing.T) {
	t.Parallel()
	tracker, days := worklet.Domain{}.Name(), usage.Domain{}.Name()
	for name, tc := range map[string]struct{ domain, body string }{
		"no JSON":                   {tracker, `{"domain":`},
		"a field of another form":   {tracker, `{"domain":"tracker","floor":{"at":1}}`},
		"another log's row":         {tracker, `{"domain":"` + days + `","floor":7}`},
		"the usage log's, no JSON":  {days, `{`},
		"the usage log's, a list's": {days, `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			readsOne(t, e.core.Load().log.Domain(tracker))
			e.Stop(context.Background())
			damagesRow(t, n.back, tc.domain, tc.body)

			again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
			if err != nil {
				t.Fatalf("the start ends: %v", err)
			}
			t.Cleanup(func() { again.Stop(context.Background()) })
			waitUntil(t, 60*time.Second, "the node to admit seats again", hydrated(t, again))
			waitUntil(t, 30*time.Second, "its trim to write the row anew", func() bool {
				row, found, err := n.back.Fleet.Floor(t.Context(), tc.domain)
				return err == nil && found && row.Domain == tc.domain && row.By == again.id
			})
		})
	}
}

// A NODE THAT ITS LOG WAS CUT BEHIND STARTS BESIDE A DAMAGED ROW, and finds that it lacks records, as beside a whole one.
//
// Mutation: end the start over the row.
func TestANodeCutOffStartsBesideADamagedTrimRowAndKnowsIt(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"a whole row": "", "a damaged one": `{"domain":`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			readsOne(t, running)
			e.Stop(context.Background())
			var last uint64
			for range 3 {
				last = writesOne(t, running)
			}
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// In the generation of the node's rows: a row of a later one says that a peer re-anchored the log.
			if err := n.back.Fleet.PutFloor(t.Context(), coord.TrimFloor{Domain: running.domain.Name(),
				Generation: running.runner.Committed().Generation, TrimTo: last, Floor: last, Removed: last,
				RemovedFrom: stats.CreatedAt.UTC(), At: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if err := running.log.Purge(t.Context(), last); err != nil {
				t.Fatal(err)
			}
			if body != "" {
				damagesRow(t, n.back, running.domain.Name(), body)
			}

			again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
			if err != nil {
				t.Fatalf("the start ends: %v", err)
			}
			t.Cleanup(func() { again.Stop(context.Background()) })
			s := again.core.Load().log
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, running.domain.Name()) {
				t.Errorf("the node, whose next two records are gone, finds itself behind on %v (%v)", need.behind, err)
			}
		})
	}
}

// A DAMAGED ROW ISN'T WRITTEN ANEW OVER A LATER GENERATION: a peer that opened one stands there, by the log alone where its own row
// is gone, and a floor of this node's would hide it. Its eviction is written beside that row, and then the row is.
//
// Mutations: leave out the guard; the look at who opened a generation; have the guard count an evicted node; hold the eviction to
// the damaged row.
func TestADamagedRowIsNotWrittenOverALaterGeneration(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	readsOne(t, running)
	s.publishPositions(t.Context())
	opensNext(t, running)
	damagesRow(t, n.back, name, `{"domain":`)

	r := trimsAs(e, "node-t")
	if err := ticksOne(t, r, running); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("beside a peer in the next generation the tick answers %v, want the damaged row's refusal", err)
	}
	if row, _, err := n.back.Fleet.Floor(t.Context(), name); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("beside a peer in the next generation the trim wrote %+v (%v)", row, err)
	}

	evictsX(t, e)
	lines := &stopLineBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(lines, nil))
	if err := ticksOne(t, r, running); err != nil {
		t.Fatalf("once that peer is evicted the tick answers %v", err)
	}
	if row, _, err := n.back.Fleet.Floor(t.Context(), name); err != nil || row.By != r.nodeID {
		t.Errorf("once that peer is evicted the row is %+v (%v), want this tick's", row, err)
	}
	if !slices.ContainsFunc(lines.records(t), func(line map[string]any) bool {
		return line["msg"] == "retention_trim_row_replaced" && line["key"] == coord.FloorKey(name)
	}) {
		t.Errorf("the trim doesn't say which row it wrote anew: %v", lines.records(t))
	}
}

// silentFloor is a store that doesn't answer for one log's row.
type silentFloor struct {
	wrappedFleet
	of string
}

func (f silentFloor) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if domain == f.of {
		return coord.TrimFloor{}, false, fmt.Errorf("%w: read the trim floor for %s", coord.ErrUnavailable, domain)
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// A STORE THAT DOESN'T ANSWER SAYS NOTHING OF A ROW: the start ends over it, and the trim writes nothing over a row that may be whole.
//
// Mutation: take every error for damage.
func TestARowNobodyCouldAskForIsNotADamagedOne(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	was, _, err := e.backends.Fleet.Floor(t.Context(), running.domain.Name())
	if err != nil {
		t.Fatal(err)
	}
	silent := silentFloor{e.backends.Fleet, running.domain.Name()}
	asks := &stateLog{nodeID: s.nodeID, fleet: silent, db: s.db}
	if said, damaged := asks.readFloors(t.Context()).unsaid(); len(damaged) != 0 || !errors.Is(said.domains[running.domain.Name()].err, coord.ErrUnavailable) {
		t.Errorf("a silent store's row is taken for damaged: %v", damaged)
	}
	r := trimsAs(e, "node-t")
	r.fleet = silent
	if err := ticksOne(t, r, running); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the trim's tick answers %v over a store that doesn't, want its refusal", err)
	}
	if now, _, err := e.backends.Fleet.Floor(t.Context(), running.domain.Name()); err != nil || now.By != was.By || !now.At.Equal(was.At) {
		t.Errorf("the trim wrote %+v (%v) over a row it couldn't read", now, err)
	}
}

// A ROW DAMAGED AS A NODE RUNS IS WRITTEN ANEW WITHIN BEATS, not at the trim's next quarter hour.
//
// Mutation: never wake the trim.
func TestARowDamagedAsANodeRunsIsWrittenAnewWithinBeats(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	name := worklet.Domain{}.Name()
	waitUntil(t, 30*time.Second, "its first trim", func() bool {
		_, found, err := n.back.Fleet.Floor(t.Context(), name)
		return err == nil && found
	})
	damagesRow(t, n.back, name, `{"domain":`)
	waitUntil(t, 4*statelog.AlarmInterval, "the row to be written anew", func() bool {
		_, found, err := n.back.Fleet.Floor(t.Context(), name)
		return err == nil && found
	})
}

// A ROW THAT STAYS DAMAGED WAKES THE TRIM ONCE A MINUTE, and one the store didn't answer for never does. The alarm says what
// mends it, and goes with the first beat that reads the row.
//
// Mutations: wake at every beat; for any unread floor; hand on the store's own words.
func TestADamagedRowWakesTheTrimOnceAMinuteAndSaysWhatMendsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		name := worklet.Domain{}.Name()
		source := &scriptedFloors{err: fmt.Errorf("%w: bytes", coord.ErrFloorUnreadable)}
		r := &retention{floors: newFloorWatch(source.read), wake: make(chan struct{}, 1)}
		var woke time.Time
		beats := func(n int) (wakes int) {
			for range n {
				r.floors.observe(t.Context(), time.Now(), []floorSubject{{domain: worklet.Domain{}, generation: 1}})
				woke = r.wakeOverDamage(woke)
				select {
				case <-r.wake:
					wakes++
				default:
				}
				time.Sleep(statelog.AlarmInterval)
			}
			return wakes
		}
		perMinute := int(statelog.FloorCacheStale / statelog.AlarmInterval)
		if got := beats(3 * perMinute); got != 3 {
			t.Errorf("three minutes of a damaged row woke the trim %d times, want 3", got)
		}
		reading := floorReading(r.floors, name)
		const want = "Trim row floor.tracker can't be read as tracker's. The trim replaces it on its next run; if this lasts, no node can run the trim"
		if reading.FloorUnknownCause != want {
			t.Errorf("the alarm's cause reads %q, want %q", reading.FloorUnknownCause, want)
		}
		if !fired(statelog.Evaluate(reading), statelog.KindFloorUnknown) {
			t.Error("three minutes of a damaged row raise no floor_unknown")
		}
		source.err = fmt.Errorf("%w: no answer", coord.ErrUnavailable)
		if got := beats(2 * perMinute); got != 0 {
			t.Errorf("a store that doesn't answer woke the trim %d times", got)
		}
		source.err = nil
		beats(1)
		if reading = floorReading(r.floors, name); reading.FloorUnknownFor != 0 || strings.Contains(reading.FloorUnknownCause, "Trim row") {
			t.Errorf("once the row reads the alarm still says %+v", reading)
		}
	})
}
