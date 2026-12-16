package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/usage"
)

// boxMeters is the box meter's and the box home meter's shards.
type boxMeters interface {
	coord.BoxMeters
	coord.BoxHomeMeters
}

// boxTotalsWorld is an operate world whose usage totals a case states and
// whose box meters are boxes.
func boxTotalsWorld(t *testing.T, totals *stateTotals, series coord.UsageTotalsRecords,
	boxes boxMeters) operateWorld {
	t.Helper()
	opts := api.Options{Sources: queries.Sources{FleetTime: fleettime.New(nil, nil), Usage: totals}}
	opts.Operate.Totals, opts.Operate.Boxes = series, boxes
	return newOperateWorld(t, opts)
}

// raiseBox files box uid in its shard of boxes at fig.
func raiseBox(t *testing.T, boxes coord.BoxMeters, uid string, fig coord.BoxMeterFigures) {
	t.Helper()
	err := coord.ChangeBoxMeterShard(context.Background(), boxes, coord.BoxMeterShardOf(uid),
		func(s *coord.BoxMeterShard) (bool, error) {
			e, err := s.Entry(uid)
			if err != nil {
				return false, err
			}
			e.BoxMeterFigures = fig
			return true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

func boxUID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

// THE BOX METER IS SUMMED ACROSS ITS SHARDS AND ROUNDED DOWN ONCE, in whole
// seconds, beside the copy's meters. Mutation: round each box, or each shard,
// before summing, and this fails.
func TestTheUsageTotalsCarryTheBoxMeterRoundedOnceSummed(t *testing.T) {
	t.Parallel()
	boxes := coordmemory.NewFleet()
	w := boxTotalsWorld(t, copyAt(10, usage.Meters{AgentRuns: 3}), coordmemory.NewFleet(), boxes)
	for i := range 4 {
		raiseBox(t, boxes, boxUID(i), coord.BoxMeterFigures{BoxMS: 1500, CPUMilliMS: 250_500, MemoryMiBMS: 999})
	}
	got := totalsAnswer(t, do(t, w.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	for name, want := range map[string]int64{api.MeterBoxSeconds: 6, api.MeterBoxCPUAboveDefault: 1002,
		api.MeterBoxMemoryAboveDefault: 3, api.MeterAgentRuns: 3} {
		if total := totalOf(t, got, name); total != want {
			t.Errorf("%s = %d, want %d", name, total, want)
		}
	}
}

// raiseHome files home uid in its shard of homes at gibSeconds.
func raiseHome(t *testing.T, homes coord.BoxHomeMeters, uid string, gibSeconds int64) {
	t.Helper()
	err := coord.ChangeBoxHomeMeterShard(context.Background(), homes, coord.BoxHomeMeterShardOf(uid),
		func(s *coord.BoxHomeMeterShard) (bool, error) {
			e, err := s.Entry(uid)
			if err != nil {
				return false, err
			}
			e.HomeGiBSeconds = gibSeconds
			return true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

// THE BOX HOME METER IS SUMMED ACROSS ITS SHARDS beside the copy's meters, and
// holding less than the epoch's largest totals proves they went back.
// Mutation: leave the home meter out of the totals, or out of what proves
// they went back, and this fails.
func TestTheUsageTotalsCarryTheBoxHomeMeter(t *testing.T) {
	t.Parallel()
	series, homes := coordmemory.NewFleet(), coordmemory.NewFleet()
	totals := copyAt(10, usage.Meters{AgentRuns: 3})
	for i := range 4 {
		raiseHome(t, homes, boxUID(i), 10_240)
	}
	first := totalsAnswer(t, do(t, boxTotalsWorld(t, totals, series, homes).app, http.MethodGet,
		"/operate/v1/usage/totals", operateCredential))
	if got := totalOf(t, first, api.MeterBoxHomeStorage); got != 40_960 {
		t.Fatalf("%s = %d, want 40960: four homes of 10,240 GiB-seconds", api.MeterBoxHomeStorage, got)
	}
	lost := coordmemory.NewFleet()
	raiseHome(t, lost, boxUID(1), 5_000)
	after := totalsAnswer(t, do(t, boxTotalsWorld(t, totals, series, lost).app, http.MethodGet,
		"/operate/v1/usage/totals", operateCredential))
	if after.Epoch == first.Epoch || totalOf(t, after, api.MeterBoxHomeStorage) != 5_000 {
		t.Fatalf("a box home meter holding less answered %+v after %+v, want a new epoch at 5,000 GiB-seconds",
			after, first)
	}
}

// A BOX METER HOLDING LESS THAN THE EPOCH'S LARGEST TOTALS PROVES THEY WENT
// BACK, and a new epoch begins at what it holds. Mutation: answer the mark
// there instead, and this fails.
func TestABoxMeterHoldingLessThanTheMarkBeginsANewEpoch(t *testing.T) {
	t.Parallel()
	series, boxes := coordmemory.NewFleet(), coordmemory.NewFleet()
	totals := copyAt(10, usage.Meters{AgentRuns: 3})
	raiseBox(t, boxes, boxUID(1), coord.BoxMeterFigures{BoxMS: 90_000})
	first := totalsAnswer(t, do(t, boxTotalsWorld(t, totals, series, boxes).app, http.MethodGet,
		"/operate/v1/usage/totals", operateCredential))

	lost := coordmemory.NewFleet()
	raiseBox(t, lost, boxUID(2), coord.BoxMeterFigures{BoxMS: 30_000})
	after := totalsAnswer(t, do(t, boxTotalsWorld(t, totals, series, lost).app, http.MethodGet,
		"/operate/v1/usage/totals", operateCredential))
	if after.Epoch == first.Epoch || totalOf(t, after, api.MeterBoxSeconds) != 30 ||
		totalOf(t, after, api.MeterAgentRuns) != 3 {
		t.Fatalf("a box meter holding less answered %+v after %+v, want a new epoch at 30 box seconds", after, first)
	}
}

// hookedBoxes is a box meter that runs hook once, right after its first read
// of shard 0: another node's whole answer landing in the middle of this one's
// read of the meter.
type hookedBoxes struct {
	boxMeters
	hook func()
}

func (h *hookedBoxes) BoxMeterShard(ctx context.Context, shard int) (coord.BoxMeterShard, error) {
	s, err := h.boxMeters.BoxMeterShard(ctx, shard)
	if shard == 0 && h.hook != nil {
		hook := h.hook
		h.hook = nil
		hook()
	}
	return s, err
}

// TWO NODES ANSWERING WHILE THE METER WRITES NEVER MINT AN EPOCH: an answer
// that another node's raised answer overtook while it read the meter compares
// what it read with the mark it read before, so it holds no less than that.
// Mutation: read the box meter before the series, and this fails.
func TestTwoNodesAnsweringWhileTheMeterWritesMintNoEpoch(t *testing.T) {
	t.Parallel()
	series, boxes := coordmemory.NewFleet(), coordmemory.NewFleet()
	totals := copyAt(10, usage.Meters{AgentRuns: 3})
	inShard0 := ""
	for i := 0; inShard0 == ""; i++ {
		if coord.BoxMeterShardOf(boxUID(i)) == 0 {
			inShard0 = boxUID(i)
		}
	}
	raiseBox(t, boxes, inShard0, coord.BoxMeterFigures{BoxMS: 10_000})
	other := boxTotalsWorld(t, totals, series, boxes)
	first := totalsAnswer(t, do(t, other.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))

	hooked := &hookedBoxes{boxMeters: boxes}
	this := boxTotalsWorld(t, totals, series, hooked)
	var overtaking api.OperateUsageTotals
	hooked.hook = func() {
		raiseBox(t, boxes, inShard0, coord.BoxMeterFigures{BoxMS: 50_000})
		overtaking = totalsAnswer(t, do(t, other.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	}
	overtaken := totalsAnswer(t, do(t, this.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	after := totalsAnswer(t, do(t, this.app, http.MethodGet, "/operate/v1/usage/totals", operateCredential))
	if overtaking.Epoch != first.Epoch || overtaken.Epoch != first.Epoch || after.Epoch != first.Epoch ||
		totalOf(t, overtaking, api.MeterBoxSeconds) != 50 || totalOf(t, after, api.MeterBoxSeconds) != 50 {
		t.Fatalf("answers %+v, %+v and %+v after %+v; want one epoch, at 50 box seconds once overtaken",
			overtaking, overtaken, after, first)
	}
}
