package cache_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	enginenode "github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
)

// A BITMAP THE NODE'S MEMORY CANNOT HOLD IS REPLACED BY AN INDEX WITHOUT ONE.
// A bitmap holds about BitmapBytesPerObject an object, and one past the
// background budget gets git, or the engine, killed by the kernel. So it is
// never started: the repository is indexed without a bitmap (graph written),
// and the refusal is logged and counted once an incarnation, gauged while it
// stands, and raises code_maintenance_refused. At a budget of the bitmap's
// charge it is written, and the gauge and the alarm clear.
//
// Mutation: drop the index without a bitmap from plan, and the first pass
// writes the graph alone; drop the budget check from plan, and it writes the
// bitmap.
func TestABitmapTheNodesMemoryCannotHoldIsReplacedByAnIndexWithoutOne(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on, cache.NoFixedParts())
	defer w.sync(t, c, repo).Release()
	bitmap := cache.BitmapCharge(c, repo)
	cache.SetMaintenanceBudget(c, bitmap-1)
	clk.Add(cache.MidxDebounce)
	tracker := statelog.NewTracker(nil, clk.Now)
	reading := func() statelog.Reading {
		var r statelog.Reading
		c.AlarmReading(&r)
		return r
	}

	if ran := cache.MaintainerPass(c); len(ran) != 1 || ran[0] != repo {
		t.Fatalf("on a budget a byte short of the bitmap's charge the maintainer ran %v, want the repository", ran)
	}
	if packs, withBitmap, graph := cache.Indexed(c, repo); packs != 2 || withBitmap || !graph {
		t.Fatalf("the run left an index over %d packs (bitmap %v) and graph %v, want both packs indexed "+
			"without a bitmap, and the graph", packs, withBitmap, graph)
	}
	for range 2 {
		clk.Add(cache.MidxMinInterval)
		if ran := cache.MaintainerPass(c); len(ran) != 0 {
			t.Errorf("a pass over a repository whose index is current ran %v", ran)
		}
	}
	if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", "bitmap"); got != 1 {
		t.Errorf("%s{step=bitmap} = %v while the bitmap is refused, want 1", metrics.CodeCacheMaintenanceRefused, got)
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "bitmap"); got != 1 {
		t.Errorf("%s{step=bitmap} = %d after three passes, want the incarnation counted once",
			metrics.CodeCacheMaintenanceRefusals, got)
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "index"); got != 0 {
		t.Errorf("%s{step=index} = %d, want none: the index without a bitmap fit", metrics.CodeCacheMaintenanceRefusals,
			got)
	}
	lines := w.logs.lines(t, "code_cache_maintenance_refused")
	if len(lines) != 1 {
		t.Fatalf("the refusal was logged %d times over three passes, want once an incarnation", len(lines))
	}
	if l := lines[0]; l["repo"] != repo || l["step"] != "bitmap" || l["estimate"] != float64(bitmap) ||
		l["budget"] != float64(bitmap-1) {
		t.Errorf("the refusal's line is %v, want the repository, the bitmap, its charge %d and the budget %d", l,
			bitmap, bitmap-1)
	}
	r := reading()
	if r.CodeMaintenanceRefused != 1 || r.CodeMaintenanceLargest != bitmap || r.CodeMaintenanceBudget != bitmap-1 {
		t.Errorf("the alarm reading is %d refused, the largest %d, the budget %d; want 1, %d, %d",
			r.CodeMaintenanceRefused, r.CodeMaintenanceLargest, r.CodeMaintenanceBudget, bitmap, bitmap-1)
	}
	tracker.Observe(t.Context(), statelog.Evaluate(r))
	if _, firing := tracker.Firing()[statelog.KindCodeMaintenanceRefused]; !firing {
		t.Errorf("%s is not firing with a bitmap refused; fired %v", statelog.KindCodeMaintenanceRefused,
			tracker.Firing())
	}

	cache.SetMaintenanceBudget(c, bitmap)
	clk.Add(cache.MidxMinInterval)
	if ran := cache.MaintainerPass(c); len(ran) != 1 || ran[0] != repo {
		t.Fatalf("at a budget of the bitmap's own charge the maintainer ran %v, want the repository", ran)
	}
	if packs, withBitmap, _ := cache.Indexed(c, repo); packs != 2 || !withBitmap {
		t.Errorf("at the bitmap's charge the run left an index over %d packs (bitmap %v), want the bitmap", packs,
			withBitmap)
	}
	cache.MaintainerPass(c)
	if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", "bitmap"); got != 0 {
		t.Errorf("%s{step=bitmap} = %v once the bitmap was written, want 0", metrics.CodeCacheMaintenanceRefused, got)
	}
	clk.Add(time.Minute)
	tracker.Observe(t.Context(), statelog.Evaluate(reading()))
	if _, firing := tracker.Firing()[statelog.KindCodeMaintenanceRefused]; firing {
		t.Errorf("%s still fires once nothing is refused", statelog.KindCodeMaintenanceRefused)
	}
}

// A GRAPH THE NODE'S MEMORY CANNOT HOLD IS SAID SO AS A BITMAP IS. A copy
// refused its commit-graph walks history by date (a push of a commit dated
// before its parent walks every commit), so the refusal is logged, counted
// once an incarnation and gauged under its own step beside the bitmap's; the
// alarm counts the repository refused both once. At the graph's charge the
// graph is written first, and its gauge falls back.
//
// Mutation: count no refused graph in refusalWalk.note, or set the gauge for
// bitmaps alone in noteRefusals, and the graph's gauge stays at zero.
func TestAGraphTheNodesMemoryCannotHoldIsGaugedAsABitmapIs(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on)
	defer w.sync(t, c, repo).Release()
	graph := cache.GraphCharge(c, repo)
	// Short of the bitmap too, the cheaper here: the graph's fixed part
	// (GraphBaseBytes) outweighs a bitmap of so few objects.
	cache.SetMaintenanceBudget(c, min(graph, cache.BitmapCharge(c, repo))-1)
	for range 2 {
		if ran := cache.MaintainerPass(c); len(ran) != 0 {
			t.Fatalf("on a budget a byte short of the graph's charge and the bitmap's the maintainer ran %v", ran)
		}
		clk.Add(cache.MidxMinInterval)
	}
	for step, want := range map[string]float64{"graph": 1, "bitmap": 1} {
		if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", step); got != want {
			t.Errorf("%s{step=%s} = %v while the graph is refused, want %v", metrics.CodeCacheMaintenanceRefused,
				step, got, want)
		}
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "graph"); got != 1 {
		t.Errorf("%s{step=graph} = %d after two passes, want the incarnation counted once",
			metrics.CodeCacheMaintenanceRefusals, got)
	}
	var lines []map[string]any
	for _, l := range w.logs.lines(t, "code_cache_maintenance_refused") {
		if l["step"] == "graph" {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || lines[0]["repo"] != repo || lines[0]["estimate"] != float64(graph) {
		t.Errorf("the graph's refusal was logged as %v, want once with its charge %d", lines, graph)
	}
	var r statelog.Reading
	c.AlarmReading(&r)
	if r.CodeMaintenanceRefused != 1 {
		t.Errorf("the alarm reading counts %d repositories refused, want the one refused its graph and its "+
			"bitmap", r.CodeMaintenanceRefused)
	}

	cache.SetMaintenanceBudget(c, graph)
	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Fatalf("at a budget of the graph's own charge the maintainer ran %v, want the repository's graph", ran)
	}
	if _, _, written := cache.Indexed(c, repo); !written {
		t.Error("at the graph's charge the run wrote no graph")
	}
	cache.MaintainerPass(c)
	if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", "graph"); got != 0 {
		t.Errorf("%s{step=graph} = %v once the graph was written, want 0", metrics.CodeCacheMaintenanceRefused, got)
	}
}

// A TIP THE NODE'S MEMORY CANNOT HOLD IS GAUGED, AND RAISES NOTHING. A copy
// on an installed chain writes only its tip over the tail, charged
// TipGraphBytesPerObject an object of the tail plus GraphBaseBytes, beside a
// whole-repository clone's room (Write.charge). Refused, it is logged, counted
// once an incarnation and gauged under its own step, but raises no alarm: the
// chain's bitmap and graph layers serve the copy, and only the tail walks by
// date. At its own charge it is written, and the gauge falls back.
//
// Mutations: count no refused tip in refusalWalk.note, and its gauge stays
// zero; count it with the bitmaps, and the alarm names it; charge it by the
// repository's objects (plan's tip case dropped), and its charge runs
// nothing; drop Write.charge's BaseBytes, and a byte short runs it.
func TestATipTheNodesMemoryCannotHoldIsGaugedAndRaisesNoAlarm(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	p := w.pushN(t, repo, 3)
	w.log.publish(repo, w.buildChain(t, p[:2]), nil)
	c := w.open(t, clk.on)
	defer w.sync(t, c, repo).Release()
	tip := cache.TipCharge(c, repo)
	objects, tail := cache.ObjectsOf(c, repo), cache.TailObjects(c, repo)
	if tail <= 0 || tail >= objects {
		t.Fatalf("the premise: a tail of %d objects in a repository of %d, want some and fewer than all", tail,
			objects)
	}
	room := objects * gitproc.TransferBytesPerObject
	if repoWide := objects*cache.TipGraphBytesPerObject + cache.GraphBaseBytes + room; tip >= repoWide ||
		tip <= cache.GraphBaseBytes+room {
		t.Fatalf("the tip's charge is %d over a repository of %d objects: want its figure over the tail alone, "+
			"under %d, beside its fixed part and the clone's room over the whole repository, %d", tip, objects,
			repoWide, cache.GraphBaseBytes+room)
	}
	cache.SetMaintenanceBudget(c, tip-1)
	for range 2 {
		if ran := cache.MaintainerPass(c); len(ran) != 0 {
			t.Fatalf("on a budget a byte short of the tip's charge the maintainer ran %v", ran)
		}
		clk.Add(cache.MidxMinInterval)
	}
	for step, want := range map[string]float64{"tip-graph": 1, "bitmap": 0, "graph": 0} {
		if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", step); got != want {
			t.Errorf("%s{step=%s} = %v while the tip is refused, want %v", metrics.CodeCacheMaintenanceRefused,
				step, got, want)
		}
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "tip-graph"); got != 1 {
		t.Errorf("%s{step=tip-graph} = %d after two passes, want the incarnation counted once",
			metrics.CodeCacheMaintenanceRefusals, got)
	}
	var lines []map[string]any
	for _, l := range w.logs.lines(t, "code_cache_maintenance_refused") {
		if l["step"] == "tip-graph" {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || lines[0]["repo"] != repo || lines[0]["estimate"] != float64(tip) {
		t.Errorf("the tip's refusal was logged as %v, want once with its charge %d", lines, tip)
	}
	var r statelog.Reading
	c.AlarmReading(&r)
	if r.CodeMaintenanceRefused != 0 || r.CodeMaintenanceLargest != 0 {
		t.Errorf("the alarm reading counts %d repositories refused, the largest %d: want none, a copy refused "+
			"its tip being served through its chain's bitmap", r.CodeMaintenanceRefused, r.CodeMaintenanceLargest)
	}
	tracker := statelog.NewTracker(nil, clk.Now)
	tracker.Observe(t.Context(), statelog.Evaluate(r))
	if _, firing := tracker.Firing()[statelog.KindCodeMaintenanceRefused]; firing {
		t.Errorf("%s fires with only a tip refused", statelog.KindCodeMaintenanceRefused)
	}

	cache.SetMaintenanceBudget(c, tip)
	if ran := cache.MaintainerPass(c); !slices.Equal(ran, []string{repo}) {
		t.Fatalf("at a budget of the tip's own charge the maintainer ran %v, want the repository's tip", ran)
	}
	if id, _ := cache.Tip(c, repo); id == "" {
		t.Error("at the tip's charge the run wrote no tip")
	}
	cache.MaintainerPass(c)
	if got := gaugeAt(t, w.rec, metrics.CodeCacheMaintenanceRefused, "step", "tip-graph"); got != 0 {
		t.Errorf("%s{step=tip-graph} = %v once the tip was written, want 0", metrics.CodeCacheMaintenanceRefused,
			got)
	}
}

// A REFUSED REPOSITORY KEEPS ITS PUSHES INDEXED. A repository refused its
// bitmap is often the most pushed-to, and each pack outside an index is one
// more .idx every lookup searches, so the index without a bitmap is rewritten
// at the usual cadence (MidxPacks beside it) over every pack since.
//
// The budget is reset a byte short of the bitmap's charge AS THE COPY STANDS
// after each push, so the bitmap stays refused while the far cheaper index
// and graph fit; a budget fixed at the first size would refuse the index too
// once the repository grew.
//
// Mutation: drop the index without a bitmap from plan, and no pack is ever
// indexed.
func TestARefusedRepositoryKeepsItsPushesIndexed(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on, cache.MidxPacksAt(2), cache.NoFixedParts())
	w.sync(t, c, repo).Release()
	cache.SetMaintenanceBudget(c, cache.BitmapCharge(c, repo)-1)
	clk.Add(cache.MidxDebounce)
	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Fatalf("the first pass ran %v, want the repository indexed without a bitmap", ran)
	}
	for push := range 4 {
		w.push(t, repo, "refs/heads/main", nil)
		w.sync(t, c, repo).Release()
		cache.SetMaintenanceBudget(c, cache.BitmapCharge(c, repo)-1)
		clk.Add(cache.MidxMinInterval)
		cache.MaintainerPass(c)
		packs, withBitmap, _ := cache.Indexed(c, repo)
		if withBitmap {
			t.Fatalf("after push %d the index has a bitmap the budget cannot hold", push)
		}
		if want := 2 + push + 1; push%2 == 1 && packs != want {
			t.Errorf("after push %d — %d packs, two beside the index — it covers %d, want all %d", push, want, packs,
				want)
		}
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "bitmap"); got != 1 {
		t.Errorf("%s{step=bitmap} = %d, want the incarnation counted once however often it was indexed",
			metrics.CodeCacheMaintenanceRefusals, got)
	}
}

// A STALE BITMAP IS KEPT UNTIL MidxRoundPacks GATHER OUTSIDE IT. A repository
// that outgrew the node's memory keeps the bitmap written while it fit; an
// index without a bitmap would delete it (git removes a bitmap not matching
// the index it writes), and clones would walk the whole history. So it stands
// while fewer than MidxRoundPacks (the most served outside an index anywhere)
// are outside it; past them, the index without a bitmap replaces it. The
// budget follows the copy as in TestARefusedRepositoryKeepsItsPushesIndexed.
//
// Mutation: replace a stale bitmap at MidxPacks rather than MidxRoundPacks,
// and the second pass deletes it.
func TestAStaleBitmapIsKeptUntilMidxRoundPacksGatherOutsideIt(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on, cache.MidxPacksAt(2), cache.NoFixedParts())
	w.sync(t, c, repo).Release()
	cache.SetRoundPacks(c, 4)
	clk.Add(cache.MidxDebounce)
	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Fatalf("the first pass ran %v, want the repository's bitmap", ran)
	}
	if packs, withBitmap, _ := cache.Indexed(c, repo); packs != 2 || !withBitmap {
		t.Fatalf("the first run left an index over %d packs (bitmap %v), want the bitmap over both", packs,
			withBitmap)
	}
	pushes := func(n int) {
		for range n {
			w.push(t, repo, "refs/heads/main", nil)
		}
		w.sync(t, c, repo).Release()
		cache.SetMaintenanceBudget(c, cache.BitmapCharge(c, repo)-1)
		clk.Add(cache.MidxMinInterval)
	}

	pushes(2)
	if ran := cache.MaintainerPass(c); len(ran) != 0 {
		t.Errorf("with MidxPacks beside a stale bitmap the maintainer ran %v, want it kept", ran)
	}
	if packs, withBitmap, _ := cache.Indexed(c, repo); packs != 2 || !withBitmap {
		t.Errorf("the stale bitmap is an index over %d packs (bitmap %v), want it standing over the first two",
			packs, withBitmap)
	}
	pushes(2)
	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Fatalf("with MidxRoundPacks beside a stale bitmap the maintainer ran %v, want the repository", ran)
	}
	if packs, withBitmap, _ := cache.Indexed(c, repo); packs != 6 || withBitmap {
		t.Errorf("the run left an index over %d packs (bitmap %v), want all six without a bitmap", packs, withBitmap)
	}
}

// EACH STEP IS ADMITTED ON ITS OWN CHARGE. A run's steps run one after
// another, each holding its own memory, so a budget of the small repository's
// bitmap (its graph costs more: GraphBaseBytes outweighs a bitmap of few
// objects) writes the index with its bitmap alone, a repository short of
// every step runs nothing, and each refused step is counted and logged once.
//
// Mutation: refuse a run whole when its graph is refused, and the small
// repository's index is never written.
func TestEachStepIsAdmittedOnItsOwnCharge(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	small, large := w.repo(t, 1), w.repo(t, 2)
	w.push(t, small, "refs/heads/main", nil)
	for range 4 {
		w.push(t, large, "refs/heads/main", nil)
	}
	c := w.open(t, clk.on)
	w.sync(t, c, small).Release()
	w.sync(t, c, large).Release()
	bitmap := cache.BitmapCharge(c, small)
	if cache.GraphCharge(c, small) <= bitmap || cache.BitmapCharge(c, large) <= bitmap ||
		cache.IndexCharge(c, large) <= bitmap {
		t.Fatalf("charges: the small repository's graph %d and the large one's bitmap %d and index %d, want each "+
			"past the small one's bitmap %d", cache.GraphCharge(c, small), cache.BitmapCharge(c, large),
			cache.IndexCharge(c, large), bitmap)
	}
	cache.SetMaintenanceBudget(c, bitmap)
	clk.Add(cache.MidxDebounce)

	if ran := cache.MaintainerPass(c); len(ran) != 1 || ran[0] != small {
		t.Fatalf("the pass ran %v, want the small repository's bitmap alone", ran)
	}
	if packs, withBitmap, written := cache.Indexed(c, small); packs != 1 || !withBitmap || written {
		t.Errorf("the small repository holds an index over %d packs (bitmap %t) and graph %t, want its one pack "+
			"indexed with a bitmap, and no graph", packs, withBitmap, written)
	}
	if packs, _, written := cache.Indexed(c, large); packs != 0 || written {
		t.Errorf("the large repository holds an index over %d packs and graph %v, want nothing", packs, written)
	}
	for step, want := range map[string]uint64{"bitmap": 1, "index": 1, "graph": 2} {
		if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", step); got != want {
			t.Errorf("%s{step=%s} = %d, want %d", metrics.CodeCacheMaintenanceRefusals, step, got, want)
		}
	}
	if got := len(w.logs.lines(t, "code_cache_maintenance_refused")); got != 4 {
		t.Errorf("the refusals were logged %d times, want one a step refused of each repository, 4", got)
	}
}

// A FULL ROUND'S INDEX IS HELD TO THE NODE'S MEMORY TOO. It costs
// IndexBytesPerObject an object (gigabytes at the largest repository the
// defaults admit) and is written in the READ lane before a request is
// answered. Past the budget it is refused, said once an incarnation, and the
// round answers without it; at the budget it is written; with no room left by
// the work in flight, the round never waits: it answers without it, logged.
//
// Mutation: drop the budget check from indexRound, and the first round writes
// an index the budget cannot hold.
func TestAFullRoundsIndexIsHeldToTheNodesMemory(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	repo, other := w.repo(t, 1), w.repo(t, 2)
	pushed := func(repo string) int64 {
		var objects int64
		for range 3 {
			_, row := w.push(t, repo, "refs/heads/main", nil)
			objects += row.Objects
		}
		return objects*(cache.IndexBytesPerObject+gitproc.TransferBytesPerObject) + cache.IndexBaseBytes
	}
	mem, otherMem := pushed(repo), pushed(other)
	indexed := 0
	onIndex := cache.OnRoundIndex(func(string) { indexed++ })
	midx := func(c *cache.Cache, repo string) bool {
		_, err := os.Stat(filepath.Join(w.dir(t, c, repo), "objects", "pack", "multi-pack-index"))
		return err == nil
	}

	c := w.open(t, onIndex)
	cache.SetRoundPacks(c, 3)
	cache.SetMaintenanceBudget(c, mem-1)
	w.sync(t, c, repo).Release()
	if indexed != 0 || midx(c, repo) {
		t.Fatalf("a round whose index's charge %d is past the budget wrote it", mem)
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "step", "index"); got != 1 {
		t.Errorf("%s{step=index} = %d after a round refused its index, want 1", metrics.CodeCacheMaintenanceRefusals,
			got)
	}

	c = w.reopen(t, c, onIndex)
	cache.SetRoundPacks(c, 3)
	cache.SetMaintenanceBudget(c, mem)
	w.sync(t, c, repo).Release()
	if indexed != 1 || !midx(c, repo) {
		t.Fatalf("a round whose index's charge is the budget wrote %d indexes, want it written", indexed)
	}

	cache.SetMaintenanceBudget(c, max(mem, otherMem))
	held, release := cache.HoldOther(c, max(mem, otherMem))
	if !held {
		t.Fatal("the case could not hold the budget")
	}
	w.sync(t, c, other).Release()
	release()
	if indexed != 1 || midx(c, other) {
		t.Errorf("a round the work in flight left no room for wrote its index")
	}
	if got := len(w.logs.lines(t, "code_cache_round_index_held")); got != 1 {
		t.Errorf("a round index held back by the work in flight was logged %d times, want once", got)
	}
}

// THE FIRST REPOSITORY HELD BACK IS GIVEN THE ROOM IT NEEDS. A run that fits
// the budget alone but not beside the runs in flight waits; were smaller
// repositories behind it let in as room drained, a steady stream of them would
// starve it. So nothing starts behind it that would leave it short of its
// charge once the runs ahead end, and it starts as soon as they have.
//
// Mutation: hold no reservation in maintainerPass, and the second pass starts
// the small repository in the large one's room.
func TestTheFirstRepositoryHeldBackIsGivenTheRoomItNeeds(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	w.processes = 8
	clk := newClock()
	first, large, small := w.repo(t, 1), w.repo(t, 2), w.repo(t, 3)
	perObject := int64(cache.BitmapBytesPerObject + gitproc.TransferBytesPerObject)
	pushed := func(repo string, n int) int64 {
		var objects int64
		for range n {
			_, row := w.push(t, repo, "refs/heads/main", nil)
			objects += row.Objects
		}
		return objects * perObject
	}
	cFirst, cLarge, cSmall := pushed(first, 1), pushed(large, 6), pushed(small, 1)
	release := make(chan struct{})
	c := w.open(t, clk.on, cache.NoFixedParts(), func(o *cache.Options) {
		cache.BeforeMaintaining(o, func(ctx context.Context, step string) {
			if step != "multi-pack-index" {
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	})
	cache.SetMaintenanceMemory(c, 1<<40)
	budget := cLarge + cFirst - 1
	if cSmall+cFirst > budget || cSmall+cFirst+cLarge <= budget {
		t.Fatalf("charges %d, %d and %d on a budget of %d: the case needs the small run to fit beside the first "+
			"and not beside both", cFirst, cLarge, cSmall, budget)
	}
	cache.SetMaintenanceBudget(c, budget)
	w.sync(t, c, first).Release()
	graphFirst(t, c, first)
	clk.Add(cache.MidxDebounce)
	started, waitFirst := cache.StartMaintainerPass(c)
	if len(started) != 1 || started[0] != first {
		close(release)
		waitFirst()
		t.Fatalf("the first pass started %v, want %s", started, first)
	}

	w.sync(t, c, large).Release()
	w.sync(t, c, small).Release()
	graphFirst(t, c, large, small)
	clk.Add(cache.MidxDebounce)
	started, waitHeld := cache.StartMaintainerPass(c)
	close(release)
	waitFirst()
	waitHeld()
	if len(started) != 0 {
		t.Fatalf("with %s held back for room, the pass started %v in the room it needs", large, started)
	}
	if ran := cache.MaintainerPass(c); !slices.Contains(ran, large) {
		t.Errorf("once the run ahead of it ended the pass ran %v, want %s", ran, large)
	}
}

// THE RUNS IN FLIGHT FIT THE BUDGET TOGETHER: two that each fit alone can
// still get the node killed side by side. So even with room in the lane and
// the memory, the second waits for the first, held back rather than refused:
// it runs at the next pass after the first ends and is never counted refused.
//
// Mutation: hold only one run to the budget, not the runs in flight
// together, and the first pass starts both.
func TestTheRunsInFlightFitTheBudgetTogether(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	w.processes = 8
	clk := newClock()
	a, b := w.repo(t, 1), w.repo(t, 2)
	for range 3 {
		w.push(t, a, "refs/heads/main", nil)
	}
	w.push(t, b, "refs/heads/main", nil)
	w.push(t, b, "refs/heads/main", nil)
	release := make(chan struct{})
	c := w.open(t, clk.on, cache.NoFixedParts(), func(o *cache.Options) {
		cache.BeforeMaintaining(o, func(ctx context.Context, step string) {
			if step != "multi-pack-index" {
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	})
	defer w.sync(t, c, a).Release()
	defer w.sync(t, c, b).Release()
	ea, eb := cache.BitmapCharge(c, a), cache.BitmapCharge(c, b)
	cache.SetMaintenanceMemory(c, 1<<40)
	cache.SetMaintenanceBudget(c, max(ea, eb)+min(ea, eb)-1)
	graphFirst(t, c, a, b)
	clk.Add(cache.MidxDebounce)

	started, wait := cache.StartMaintainerPass(c)
	if len(started) != 1 || started[0] != a {
		close(release)
		wait()
		t.Fatalf("the pass started %v, want only %s (the more packs uncovered): charges %d and %d against a "+
			"budget of %d for both", started, a, ea, eb, max(ea, eb)+min(ea, eb)-1)
	}
	close(release)
	wait()
	if ran := cache.MaintainerPass(c); len(ran) != 1 || ran[0] != b {
		t.Errorf("the next pass ran %v, want %s, which the budget held back while %s ran", ran, b, a)
	}
	if got := counter(w.rec, metrics.CodeCacheMaintenanceRefusals, "reason", "memory"); got != 0 {
		t.Errorf("a run held back for room was counted refused (%d): it fits the budget alone", got)
	}
}

// THE MEMORY IS READ AGAIN AT EVERY PASS: a container's limit can change in
// place (Kubernetes resizes a pod without a restart), and a budget read once
// would keep admitting runs past a lowered limit. Each pass rereads it and
// moves the budget, logged; a failed read keeps the last reading, logged once.
//
// Mutation: read the memory only at Open, and the pass after a resize writes a
// bitmap the new limit cannot hold.
func TestTheMemoryIsReadAgainAtEveryPass(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on, cache.NoFixedParts())
	defer w.sync(t, c, repo).Release()
	clk.Add(cache.MidxDebounce)
	// BELOW THE FLOOR, where the serving share has given all of itself way.
	resized := cache.MemoryFixed(c) + cache.BitmapCharge(c, repo) - 1
	cache.SetNodeMemory(c, resized)

	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Fatalf("the pass after the resize ran %v, want the repository", ran)
	}
	if _, withBitmap, _ := cache.Indexed(c, repo); withBitmap {
		t.Errorf("the pass after a resize wrote a bitmap the new memory cannot hold")
	}
	lines := w.logs.lines(t, "code_cache_memory_changed")
	if len(lines) != 1 || lines[0]["memory"] != float64(resized) ||
		lines[0]["maintenance_budget"] != float64(cache.BitmapCharge(c, repo)-1) {
		t.Errorf("the resize was logged as %v, want one line naming the memory %d and the budget it leaves", lines,
			resized)
	}

	cache.NodeMemoryUnreadable(c, errors.New("reading /proc/meminfo: no such file"))
	for range 2 {
		cache.MaintainerPass(c)
	}
	if got := len(w.logs.lines(t, "code_cache_memory_unreadable")); got != 1 {
		t.Errorf("two passes that could not read the memory logged it %d times, want once", got)
	}
	if got := c.BackgroundBudget(); got != cache.BitmapCharge(c, repo)-1 {
		t.Errorf("a failed read moved the budget to %d, want the last reading's %d", got,
			cache.BitmapCharge(c, repo)-1)
	}
}

// A CHECK THE NODE'S MEMORY CANNOT HOLD IS REFUSED, NEVER RUN. Verify's
// connectivity check holds FsckBytesPerObject an object (some 11 GB at the
// largest repository the defaults admit), so it shares the background budget:
// past it alone it is ErrNoMemory on this node, and with no room left by the
// work in flight it is busy, as a full lane is.
//
// Mutation: drop the budget check from fsck, and the first Verify runs it.
func TestACheckTheNodesMemoryCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t)
	w.sync(t, c, repo).Release()
	fsck := cache.FsckCharge(c, repo)

	cache.SetMaintenanceBudget(c, fsck-1)
	if _, err := verify(t.Context(), c, repo, false); !errors.Is(err, cache.ErrNoMemory) {
		t.Errorf("Verify on a budget a byte short of its check = %v, want ErrNoMemory", err)
	}
	cache.SetMaintenanceBudget(c, fsck)
	held, release := cache.HoldOther(c, 1)
	if !held {
		t.Fatal("the case could not hold a byte of the budget")
	}
	if _, err := verify(t.Context(), c, repo, false); !errors.Is(err, gitproc.ErrBusy) {
		t.Errorf("Verify with the work in flight leaving no room = %v, want busy", err)
	}
	release()
	if r, err := verify(t.Context(), c, repo, false); err != nil || len(r.Problems) != 0 {
		t.Errorf("Verify at its check's own charge = %+v, %v; want it run, and clean", r, err)
	}
}

// OPEN HOLDS THE BACKGROUND WORK TO THE NODE'S MEMORY: the budget is the
// machine's memory as the pool reads it, less TransferMemory a transfer the
// lane admits and ServingMemoryPerCore a core the memory backs, never below
// zero, and the boot's line logs all four.
func TestOpenHoldsTheBackgroundWorkToTheNodesMemory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.machineMemory = true
	c := w.open(t)
	lines := w.logs.lines(t, "code_cache_opened")
	if len(lines) != 1 {
		t.Fatalf("the open logged %d code_cache_opened lines", len(lines))
	}
	l := lines[0]
	memory, from := int64(numberOf(t, l, "memory")), l["memory_from"]
	if memory != w.pool.Memory().Bytes || from != w.pool.Memory().From || from == "declared" {
		t.Errorf("the open read the memory as %d bytes from %v, want the machine's as its pool read it, %+v", memory,
			from, w.pool.Memory())
	}
	reserved := cache.MemoryReserve(w.pool.Slots(gitproc.ClassTransfer), w.pool.Slots(gitproc.ClassRead), memory, 0)
	if got := int64(numberOf(t, l, "memory_reserved")); got != reserved {
		t.Errorf("the open kept %d bytes for the rest of the node, want %d for its pool's lanes", got, reserved)
	}
	want := max(0, memory-reserved)
	if got := int64(numberOf(t, l, "maintenance_budget")); got != want || c.BackgroundBudget() != want {
		t.Errorf("the budget is %d (logged %d), want the memory %d less %d kept, %d", c.BackgroundBudget(), got,
			memory, reserved, want)
	}
}

// A NODE OF MANY CORES AND MODEST MEMORY STILL MAINTAINS. A container with a
// memory limit but no CPU limit sees every host core; reserving for each, 64
// cores and 16 GiB would keep 112 GiB, leave the background nothing and admit
// 256 transfers it cannot hold. Counting only the cores its memory backs, it
// runs as an eight-core node: 32 transfers, 2 GiB for maintenance.
//
// Mutation: keep ServingMemoryPerCore for every core in memoryReserve, and the
// budget is zero.
func TestANodeOfManyCoresAndModestMemoryStillMaintains(t *testing.T) {
	t.Parallel()
	w := newSyncWorld(t, onMemory)
	w.processes, w.memory = 64, 16<<30
	clk := newClock()
	repo := w.repo(t, 1)
	w.push(t, repo, "refs/heads/main", nil)
	c := w.open(t, clk.on)
	defer w.sync(t, c, repo).Release()
	if got := w.pool.Slots(gitproc.ClassTransfer); got != 32 {
		t.Errorf("64 cores and 16 GiB run %d transfers, want the 32 the memory backs", got)
	}
	if got, want := c.BackgroundBudget(), int64(2<<30); got != want {
		t.Errorf("64 cores and 16 GiB give the background work %d, want %d, an eight-core node's", got, want)
	}
	clk.Add(cache.MidxDebounce)
	if ran := cache.MaintainerPass(c); len(ran) != 1 {
		t.Errorf("the maintainer ran %v on 64 cores and 16 GiB, want the repository", ran)
	}
}

// THE SHAPE GIVES THE MAINTAINER ITS SHARE: at the pool's default lanes a
// node of CoreMemory a core leaves MaintenanceMemoryPerCore a core to its
// background work (the share every memory figure here was sized with), and
// one with less leaves it for each core its memory backs, never nothing; and
// never less than MaintenanceFloor, which its serving share gives way for.
func TestTheMemoryShapeGivesTheMaintainerItsShare(t *testing.T) {
	t.Parallel()
	if got := int64(gitproc.TransfersPerProcess) * gitproc.TransferMemory; got != 896<<20 {
		t.Errorf("TransfersPerProcess × TransferMemory = %d, want gitproc's 896 MiB a core", got)
	}
	if cache.ServingMemoryPerCore != 896<<20 {
		t.Errorf("ServingMemoryPerCore = %d, want the 896 MiB a core CoreMemory leaves", cache.ServingMemoryPerCore)
	}
	for _, node := range []struct {
		cores        int
		memory       int64
		backedShares int64
	}{
		{1, gitproc.CoreMemory, 1}, {2, 2 * gitproc.CoreMemory, 2}, {4, 4 * gitproc.CoreMemory, 4},
		{16, 16 * gitproc.CoreMemory, 16}, {64, 64 * gitproc.CoreMemory, 64},
		{64, 16 << 30, 8}, {32, 4 << 30, 2}, {4, 2 << 30, 1},
	} {
		transfers := lanesOf(t, node.cores, node.memory, nil)
		left := node.memory - cache.MemoryReserve(transfers, node.cores, node.memory, 0)
		want := max(node.backedShares*cache.MaintenanceMemoryPerCore, cache.MaintenanceFloor())
		if left != want {
			t.Errorf("a node of %d cores and %d bytes at the default lanes leaves its maintenance %d, want "+
				"MaintenanceMemoryPerCore for each of the %d cores its memory backs or the floor, %d",
				node.cores, node.memory,
				left, node.backedShares, want)
		}
	}
}

// EVERY NODE'S BACKGROUND HOLDS ONE COMPACTION OF THE REPOSITORY ITS
// TRANSFERS SERVE: MaintenanceFloor is a compaction of FloorObjects at the
// default limits, and a node whose engine and transfers leave the floor keeps
// it, its serving share giving way for it as far as it must and no further,
// and never below nothing, its only floor; a node whose engine and transfers
// leave less keeps no serving share and gives its background the rest.
//
// Mutations, each red: size the floor at the window alone; keep the whole
// serving share whatever the floor; let the share give way past nothing; give
// way more than the floor needs.
func TestEveryNodesBackgroundHoldsOneCompactionOfTheRepositoryItsTransfersServe(t *testing.T) {
	t.Parallel()
	defaults := gitlet.DefaultLimits()
	floor := cache.MaintenanceFloor()
	if want := cache.CompactWindowBytes(defaults) +
		cache.FloorObjects*(cache.CompactBytesPerObject+gitproc.TransferBytesPerObject); floor != want {
		t.Errorf("the floor is %d bytes, want one compaction of %d objects at the default limits, %d", floor,
			cache.FloorObjects, want)
	}
	for _, node := range []struct {
		transfers, cores int
		memory, engine   int64
	}{
		{4, 1, gitproc.CoreMemory, 0}, {2, 2, 4 << 30, 2928 << 20}, {9, 4, 8 << 30, 3375 << 20},
		{1, 1, 2 << 30, 1500 << 20}, {1, 1, 2 << 30, 1900 << 20}, {1, 1, 2 << 30, 2600 << 20},
	} {
		kept := cache.MemoryReserve(node.transfers, node.cores, node.memory, node.engine)
		fixed := node.engine + int64(node.transfers)*gitproc.TransferMemory
		serving, budget := kept-fixed, node.memory-kept
		whole := min(int64(node.cores)*cache.ServingMemoryPerCore,
			max(0, node.memory-node.engine)/(gitproc.CoreMemory>>20)*(cache.ServingMemoryPerCore>>20))
		switch {
		case serving < 0 || serving > whole:
			t.Errorf("%+v: the serving share is %d, want between nothing and its whole %d", node, serving, whole)
		case node.memory-fixed >= floor && budget < floor:
			t.Errorf("%+v: the background keeps %d, short of the %d floor its engine and transfers leave", node,
				budget, floor)
		case serving < whole && budget != floor && node.memory-fixed >= floor:
			t.Errorf("%+v: the share gave way to %d of %d, leaving the background %d past the floor %d", node,
				serving, whole, budget, floor)
		case node.memory-fixed < floor && serving != 0:
			t.Errorf("%+v: short of the floor, the node keeps %d for serving, want nothing", node, serving)
		}
	}
}

// A NODE RUNNING SEATS SIZES GITLET BY WHAT THE ENGINE'S POOLS LEAVE: with
// gitproc.Options.Reserve keeping them, a node gives its transfers, its
// serving share and its maintenance exactly what a node of the memory left
// would, so the two worst cases fit the node together, and the budget holds
// the pools out beside them. Without a reserve the node is sized as before.
//
// Mutations, each red: drop the pools from memoryReserve; size the serving
// share or the maintenance share by the whole memory.
func TestTheEnginesPoolsAreKeptBeforeGitletsShares(t *testing.T) {
	t.Parallel()
	// Not 2 GiB on one core, which running seats is refused at boot (the
	// concept page's table).
	for _, node := range []struct {
		cores  int
		memory int64
	}{{2, 4 << 30}, {4, 8 << 30}, {8, 16 << 30}} {
		sized := func(memory, reserve int64) (budget, maintenance, reserved int64, transfers int) {
			w := newWorld(t)
			w.processes, w.memory, w.reserve = node.cores, memory, fixed(reserve)
			c := w.open(t)
			return c.BackgroundBudget(), cache.MaintenanceMemory(c), cache.MemoryReserved(c),
				w.pool.Slots(gitproc.ClassTransfer)
		}
		pools := runtimeShare(true, node.memory)
		budget, maintenance, reserved, transfers := sized(node.memory, pools)
		leftBudget, leftMaintenance, leftReserved, leftTransfers := sized(node.memory-pools, 0)
		if transfers != leftTransfers || maintenance != leftMaintenance || budget != leftBudget ||
			reserved != leftReserved+pools {
			t.Errorf("%d cores and %d bytes beside %d bytes of pools: %d transfers, maintenance %d, budget %d, "+
				"keeping %d; want a node of the %d bytes left's %d, %d, %d, and its %d kept with the pools",
				node.cores, node.memory, pools, transfers, maintenance, budget, reserved, node.memory-pools,
				leftTransfers, leftMaintenance, leftBudget, leftReserved)
		}
		alone, _, _, aloneTransfers := sized(node.memory, 0)
		if alone != node.memory-cache.MemoryReserve(aloneTransfers, node.cores, node.memory, 0) ||
			aloneTransfers != gitproc.TransfersPerProcess*node.cores || alone <= budget {
			t.Errorf("%d cores and %d bytes without seats: budget %d, %d transfers; want the node's own "+
				"sizing, %d transfers a core, above the %d it gives beside the pools", node.cores, node.memory,
				alone, aloneTransfers, gitproc.TransfersPerProcess, budget)
		}
	}
}

// WHAT THE NODE KEEPS PAST GITLET'S LANES IS KEPT WITH THE REST BESIDE GITLET
// (Options.KeptPastLanes): the lanes are the pool's, as without it, and the
// serving share and the background give way for it, the background never
// below the floor where the lanes and the floor leave it room.
//
// Mutation: drop it from what the cache keeps, and the budget is past it.
func TestWhatTheNodeKeepsPastItsLanesIsKeptBesideGitlet(t *testing.T) {
	t.Parallel()
	const cores, memory = 2, int64(16 << 30)
	reserve := runtimeShare(true, memory)
	open := func(past int64) (*world, *cache.Cache) {
		w := newWorld(t)
		w.processes, w.memory, w.reserve = cores, memory, fixed(reserve)
		return w, w.open(t, func(o *cache.Options) { o.KeptPastLanes = past })
	}
	w, without := open(0)
	transfers := w.pool.Slots(gitproc.ClassTransfer)
	room := memory - reserve - int64(transfers)*gitproc.TransferMemory - cache.MaintenanceFloor()
	if whole := int64(cores) * cache.ServingMemoryPerCore; room <= whole {
		t.Fatalf("the premise: %d bytes past the lanes and the floor, no more than the serving share's %d",
			room, whole)
	}
	for _, past := range []int64{room / 2, room} {
		w, c := open(past)
		kept := cache.MemoryReserve(transfers, cores, memory, reserve+past)
		if got := w.pool.Slots(gitproc.ClassTransfer); got != transfers || cache.MemoryReserved(c) != kept ||
			c.BackgroundBudget() != memory-kept || c.BackgroundBudget() < cache.MaintenanceFloor() ||
			c.BackgroundBudget() >= without.BackgroundBudget() {
			t.Errorf("%d bytes kept past the lanes: %d transfers, keeping %d with a budget of %d; want the "+
				"%d transfers without it, keeping %d and %d left, no less than the floor and less than the "+
				"%d without it", past, got, cache.MemoryReserved(c), c.BackgroundBudget(), transfers, kept,
				memory-kept, without.BackgroundBudget())
		}
	}
}

// A NODE WHOSE MEMORY IS LOWERED PAST ITS FLOOR SAYS SO ONCE, WITH WHAT GIVES
// IT BACK. A node short of the floor at boot is refused (internal/engine), so
// Open says nothing; lowered in place, the serving share gives way first, then
// the budget falls short of MaintenanceFloor and the node logs
// code_cache_memory_short once at WARN: the figures, the memory_needed that
// holds the floor in place, and its cause's remedy (its lanes past the rest,
// or its pools past what the transfers leave). Given that memory it is at the
// floor again, and a later fall says so again.
//
// Mutations, each red: log at Open; never log, or every pass; log at INFO or
// at the floor; drop memory_from; name another shortfall or memory_needed;
// say one remedy whatever the cause.
func TestANodeWhoseMemoryIsLoweredPastItsFloorSaysSoOnce(t *testing.T) {
	t.Parallel()
	floor := cache.MaintenanceFloor()
	// OPENED SHORT, as only a case opens a cache: the line is for a memory
	// lowered in place, which a node opened short has not been.
	opened := newWorld(t)
	opened.processes, opened.memory, opened.reserve = 2, 1<<30, gitletKeeps(t, true, 2)
	if c := opened.open(t); c.BackgroundBudget() >= floor {
		t.Fatalf("the premise: 1 GiB beside seats opened with a budget of %d, the floor's %d or more",
			c.BackgroundBudget(), floor)
	}
	if lines := opened.logs.lines(t, "code_cache_memory_short"); len(lines) != 0 {
		t.Errorf("a node opened short of its floor logged code_cache_memory_short at Open: %v", lines)
	}
	for _, node := range []struct {
		name   string
		seats  bool
		low    func(kept, fixed int64) int64
		remedy string
	}{
		{"short of its floor by a byte", false, func(_, fixed int64) int64 { return fixed + floor - 1 },
			cache.ShortRemedy},
		{"past its pools", true, func(kept, _ int64) int64 { return kept - 1 }, cache.ShortPoolsRemedy},
	} {
		const cores, memory = 2, int64(4 << 30)
		w := newWorld(t)
		w.processes, w.memory, w.reserve = cores, memory, gitletKeeps(t, node.seats, cores)
		c := w.open(t)
		pass := func(m int64) []map[string]any {
			cache.SetNodeMemory(c, m)
			cache.MaintainerPass(c)
			return w.logs.lines(t, "code_cache_memory_short")
		}
		if lines := w.logs.lines(t, "code_cache_memory_short"); len(lines) != 0 {
			t.Fatalf("a node %s logged code_cache_memory_short at Open: %v", node.name, lines)
		}
		kept, transfers := w.reserve(memory), w.pool.Slots(gitproc.ClassTransfer)
		fixed := kept + int64(transfers)*gitproc.TransferMemory
		if lines := pass(fixed + floor); len(lines) != 0 || c.BackgroundBudget() != floor {
			t.Fatalf("a node %s lowered to its lines, transfers and floor keeps %d, want the floor %d, and logged "+
				"%v", node.name, c.BackgroundBudget(), floor, lines)
		}
		low := node.low(kept, fixed)
		pass(low)
		lines := pass(low - 1)
		if len(lines) != 1 {
			t.Fatalf("a node %s lowered twice logged code_cache_memory_short %d times, want once", node.name,
				len(lines))
		}
		budget := max(0, low-fixed)
		for key, want := range map[string]int64{"memory": low, "kept": kept, "transfer_slots": int64(transfers),
			"maintenance_budget": budget, "shortfall": floor - budget, "memory_needed": fixed + floor} {
			if got := int64(numberOf(t, lines[0], key)); got != want {
				t.Errorf("a node %s: code_cache_memory_short says %s %d, want %d", node.name, key, got, want)
			}
		}
		from, _ := lines[0]["memory_from"].(string)
		if got, _ := lines[0]["remedy"].(string); got != node.remedy || lines[0]["level"] != "WARN" || from == "" {
			t.Errorf("a node %s: code_cache_memory_short is %v naming memory_from %q and the remedy %q, want "+
				"WARN, where the memory was read, and %q", node.name, lines[0]["level"], from, got, node.remedy)
		}
		if pass(fixed + floor); c.BackgroundBudget() != floor {
			t.Errorf("a node %s given memory_needed back keeps %d, want the floor", node.name, c.BackgroundBudget())
		}
		if lines := pass(low); len(lines) != 2 {
			t.Errorf("a node %s lowered again after its floor came back logged %d lines, want a second", node.name,
				len(lines))
		}
	}
}

// THE MEMORY A SHORT NODE IS TOLD TO HAVE HOLDS WHAT IT KEEPS AND ITS
// BACKGROUND'S FLOOR, AND NO LESS DOES: the store's page cache grows with the
// memory, so the figure is where they meet, checked through MemoryReserve at
// every lane on up to eight cores, beside no pools, the transcript reads' and a
// node running seats', each with its page cache and without.
//
// Mutations, each red: need a byte more or less; leave the floor out; size what
// the node keeps at the memory it booted with.
func TestTheMemoryAShortNodeIsToldToHaveHoldsWhatItKeeps(t *testing.T) {
	t.Parallel()
	for _, cores := range []int{1, 2, 4, 8} {
		for _, engine := range []func(int64) int64{fixed(0), fixed(runtimeShare(false, 0)),
			fixed(runtimeShare(true, 0)), gitletKeeps(t, false, cores), gitletKeeps(t, true, cores)} {
			for transfers := 1; transfers <= 48; transfers++ {
				holdsFrom(t, cache.MemoryNeeded(transfers, engine), transfers, cores, engine)
			}
		}
	}
}

// holdsFrom fails t unless needed is the least memory at and past which a
// node of transfers transfers and cores read slots, keeping engine(memory)
// beside Gitlet, holds what it keeps (MemoryReserve) and MaintenanceFloor:
// within needed, and at the start of each of the next 4 096 CoreMemory steps of
// what engine leaves; past needed less one byte.
func holdsFrom(t *testing.T, needed int64, transfers, cores int, engine func(int64) int64) {
	t.Helper()
	fits := func(memory int64) bool {
		return cache.MemoryReserve(transfers, cores, memory, engine(memory))+cache.MaintenanceFloor() <= memory
	}
	if !fits(needed) || fits(needed-1) {
		t.Errorf("%d bytes is not the least memory that holds what %d transfers on %d cores beside %d bytes "+
			"of pools keep: %d holds it %v, one byte less %v", needed, transfers, cores, engine(needed), needed,
			fits(needed), fits(needed-1))
		return
	}
	step, left := gitproc.CoreMemory>>20, needed-engine(needed)
	for q := left/step + 1; q <= left/step+4096; q++ {
		// The least memory that leaves q steps past engine: engine grows more
		// slowly than the memory, so each shortfall added comes nearer it.
		memory := q*step + engine(q*step)
		for memory-engine(memory) < q*step {
			memory += q*step - (memory - engine(memory))
		}
		if !fits(memory) {
			t.Errorf("%d transfers on %d cores beside their pools are held at %d bytes but not at %d",
				transfers, cores, needed, memory)
			return
		}
	}
}

// fixed is a reserve of n bytes whatever the memory.
func fixed(n int64) func(int64) int64 { return func(int64) int64 { return n } }

// gitletKeeps is what a Gitlet node of cores keeps beside Gitlet of a node of
// memory bytes, as the engine passes it: nodebudget's lines for its work.
func gitletKeeps(t *testing.T, seats bool, cores int) func(int64) int64 {
	return keepsOf(t, nodeWork(seats), cores)
}

// keepsOf is what a Gitlet node of cores running work keeps beside Gitlet:
// nodebudget's lines, its store at the default readers with a writer for each
// of the state logs the concept page names (internal/engine holds the page to
// its register), its page cache sized by its memory, its read lane cores wide.
func keepsOf(t *testing.T, work executor.NodeWork, cores int) func(int64) int64 {
	t.Helper()
	n := budgetNode(t, work, cores)
	return func(memory int64) int64 { return n.Of(memory, cores).Kept() }
}

// budgetNode is the nodebudget.Node of a Gitlet node of cores running work, its
// live readings and its restores at once each at most its default turns or
// its cores if fewer (executor.LiveAdvancesAtMost, sandbox.RestoresAtMost on
// a node of cores).
func budgetNode(t *testing.T, work executor.NodeWork, cores int) nodebudget.Node {
	t.Helper()
	conns := store.Options{MaxOpenConns: max(store.MinReaderConns, cores)}.NodeConnections(stateLogs(t))
	most, by := cores, "cores"
	if enginenode.DefaultMaxConcurrent <= cores {
		most, by = enginenode.DefaultMaxConcurrent, "turns"
	}
	return nodebudget.Node{Work: work, Conns: conns, PageCacheSized: true, LiveAdvancesAtMost: most,
		LiveAdvancesAtMostBy: by, RestoresAtMost: most, RestoresAtMostBy: by}
}

// stateLogs is how many state logs docs/concepts/gitlet.md says a Gitlet node's
// replicated estate pins a writer for.
func stateLogs(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "gitlet.md"))
	if err != nil {
		t.Fatal(err)
	}
	const says = "one pinned writer for each of its "
	text := strings.Join(strings.Fields(string(raw)), " ")
	i := strings.Index(text, says)
	if i < 0 {
		t.Fatalf("docs/concepts/gitlet.md no longer says %q, which sizes a Gitlet node's page cache", says)
	}
	n, err := strconv.Atoi(strings.Fields(text[i+len(says):])[0])
	if err != nil {
		t.Fatalf("docs/concepts/gitlet.md says %q and no number of state logs: %v", says, err)
	}
	return n
}

// A BUDGET SHORT OF ITS FLOOR IS A MEMORY LOWERED IN PLACE, STATED AS THE
// CACHE COMPUTES IT, AND SO IS WHAT GIVES IT BACK. A node keeps the floor at
// boot or is refused (internal/engine, which refuses a gitlet.max_transfers
// past TransfersHeld too); lowered in place, its serving share gives way
// first, the budget falls short of the floor once the memory is less than its
// lines, transfers and floor, and is nothing at its lines and transfers.
// Memory given back in place restores it, and a restart over the lowered
// memory re-sizes an unset lane to it. Driven on real caches, with the remedy
// and the pages held to them.
//
// Mutation: hold the floor at Open only; let TransfersHeld admit one more;
// drop the giving way, the in-place clear or the refusal from a text.
func TestTheBitmapAlarmSaysWhatLeavesItsBudgetShort(t *testing.T) {
	t.Parallel()
	const memory, cores = int64(16 << 30), 8
	floor := cache.MaintenanceFloor()
	w := newWorld(t)
	w.processes, w.memory = cores, memory
	c := w.open(t)
	transfers := w.pool.Slots(gitproc.ClassTransfer)
	lanes := int64(transfers) * gitproc.TransferMemory
	whole := memory - cache.MemoryReserve(transfers, cores, memory, 0)
	for _, step := range []struct{ memory, budget int64 }{
		{lanes + floor + 1<<30, floor}, {lanes + floor, floor}, {lanes + floor - 1, floor - 1}, {lanes, 0},
		{lanes - 1, 0}, {memory, whole},
	} {
		cache.SetNodeMemory(c, step.memory)
		cache.MaintainerPass(c)
		if got := c.BackgroundBudget(); got != step.budget {
			t.Errorf("%d transfers on %d cores lowered in place to %d bytes keep %d for the background, want %d",
				transfers, cores, step.memory, got, step.budget)
		}
	}
	c.Stop(context.Background())
	w.memory = lanes + floor - 1
	if got := w.open(t).BackgroundBudget(); got < floor {
		t.Errorf("a restart over %d bytes with the lane unset kept %d for the background, want the lanes "+
			"re-sized to leave the floor", w.memory, got)
	}
	// THE MOST A HAND-SET LANE MAY NAME, by the cache's own budget.
	held := cache.TransfersHeld(memory, 0)
	for _, n := range []int64{held, held + 1} {
		w := newWorld(t)
		w.processes, w.memory, w.transfers = cores, memory, int(n)
		if got := w.open(t).BackgroundBudget(); (got >= floor) != (n == held) {
			t.Errorf("%d transfers set by hand on %d bytes keep %d for the background: TransfersHeld (%d) is "+
				"not the most that keep the floor %d", n, memory, got, held, floor)
		}
	}

	// THE PROSE, in the same figures.
	var remedy string
	for _, a := range statelog.Evaluate(statelog.Reading{CodeMaintenanceRefused: 1, CodeMaintenanceLargest: 1}) {
		if a.Kind == statelog.KindCodeMaintenanceRefused {
			remedy = a.Remedy
		}
	}
	if remedy == "" {
		t.Fatalf("%s did not fire over a bitmap charged past a budget of nothing", statelog.KindCodeMaintenanceRefused)
	}
	transfer, serving, core := amount(t, gitproc.TransferMemory), amount(t, cache.ServingMemoryPerCore),
		amount(t, gitproc.CoreMemory)
	floorMiB, floorObjects := mib(floor), spaced(cache.FloorObjects)
	alone, seats := mib(runtimeShare(false, memory)), mib(runtimeShare(true, memory))
	perSet := mib(executor.LiveAdvancePoolBytes() * 10 / 9)
	perReading := mib(executor.ReadingPoolBytes(executor.ReadingTypicalBytes) * 10 / 9)
	lowered := fmt.Sprintf("once the memory is less than the node's lines, its transfers' %s each and the floor, "+
		"and to nothing once it is less than the lines and the transfers", transfer)
	restart := "a restart over the lowered memory sizes an unset %s to it, and refuses one set by hand that it " +
		"no longer holds."
	for _, want := range []string{
		fmt.Sprintf("%s for every transfer its git lane admits", transfer),
		fmt.Sprintf("%s for each core its memory backs at %s a core, less what keeps the background work its "+
			"floor, %s MiB (one compaction of a repository of %s objects)", serving, core, floorMiB, floorObjects),
		fmt.Sprintf("no more than one for every %s, and leaves the background work %s for each backed core, "+
			"or the floor where that is more", amount(t, gitproc.TransferShare),
			amount(t, cache.MaintenanceMemoryPerCore)),
		"A node that cannot keep the floor beside its lines and its transfers is refused at boot, a " +
			"gitlet.max_transfers set by hand past the most that keep it naming that most",
		"falls short of the floor " + lowered,
		"It clears when the node is given that memory back, in place or at a boot; " +
			fmt.Sprintf(restart, "gitlet.max_transfers"),
		fmt.Sprintf("first the Go runtime's share for the executor's pools it runs and its object store's buffers "+
			"(%s MiB of transcript reads and buffers, %s "+
			"MiB on a node running seats, and %s MiB for each further set of stage buffers and %s MiB for each "+
			"further reading its memory backs past its floors) and the answers in flight (%s MiB), the store's "+
			"page cache (a sixteenth of its memory) and its read lane (%s a core), and on a node whose boxes "+
			"run harnesses on its host the line it keeps for them, at least one run, which takes what Gitlet's "+
			"cores leave (docs/guides/deployment.md, The boxes' line), then of the memory they leave", alone,
			seats, perSet, perReading, mib(nodebudget.AnswersLine), amount(t, gitproc.ReadMemory)),
	} {
		if !strings.Contains(remedy, want) {
			t.Errorf("the %s remedy does not say %q: %s", statelog.KindCodeMaintenanceRefused, want, remedy)
		}
	}
	keeps := gitletKeeps(t, false, cores)
	for _, page := range []struct {
		path  string
		wants []string
	}{
		{filepath.Join("docs", "concepts", "configuration.md"), []string{
			fmt.Sprintf("keeps %s of its memory for every transfer it names whatever they serve, beside %s for "+
				"each core its memory backs at %s a core less what keeps the background work its floor (%s "+
				"MiB, one compaction of a repository of %s objects)", transfer, serving, core, floorMiB,
				floorObjects),
			fmt.Sprintf("both of what the executor's pools and the object store's buffers (%s MiB, or %s MiB on a "+
				"node running seats too, and "+
				"%s MiB for each further set of stage buffers and %s MiB for each further reading its memory "+
				"backs past its floors), the answers in flight (%s MiB), the store's "+
				"[page cache](../guides/deployment.md#the-page-cache) and the read lane (%s a core) leave", alone,
				seats, perSet, perReading, mib(nodebudget.AnswersLine),
				amount(t, gitproc.ReadMemory)),
			fmt.Sprintf("A figure past the most transfers that leave the floor is refused at boot, naming that "+
				"most: %d on %s and %s cores without seats", cache.TransfersHeld(memory, keeps(memory)),
				amount(t, memory), word(t, cores)),
		}},
		{filepath.Join("docs", "concepts", "gitlet.md"), []string{
			"refuses to boot on a figure past the most transfers that leave the background work its floor, " +
				"naming that most",
			"takes the serving share first: the budget falls short of the floor " + lowered,
			"Memory given back in place restores it; " + fmt.Sprintf(restart, "`gitlet.max_transfers`"),
		}},
		{filepath.Join("docs", "guides", "deployment.md"), []string{
			fmt.Sprintf("keeps them first and sizes Gitlet by what is left "+
				"([Memory](../concepts/gitlet.md#the-cache-on-a-gitlet-node)), %s MiB for the transcript reads its "+
				"API answers and its object store's buffers and %s MiB where it runs seats too, and %s MiB for each further set of stage "+
				"buffers and %s MiB for each further reading its memory backs past its floors, %s MiB for the "+
				"answers in flight", alone, seats, perSet, perReading, mib(nodebudget.AnswersLine)),
			fmt.Sprintf("It is refused at boot: at the default `node.max_concurrent` give a node running seats "+
				"beside Gitlet %s of memory or more in all", amount(t, seatsFloor(t))),
		}},
	} {
		path := filepath.Join(sourcetree.Root(t), page.path)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := strings.Join(strings.Fields(string(raw)), " ")
		for _, want := range page.wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", path, want)
			}
		}
	}
}

// THE PROSE NAMES THE CACHE'S OWN FIGURES: the alarm table and the metrics
// catalogue cannot import the cache (it imports them), so this holds their
// words to its constants: each step's bytes an object, the transfer's beside
// them, the reread interval, a compaction's charge over the packs it merges
// (never the whole repository) plus a multiple of max_blob_bytes, and an
// expunge's over the packs it sorts beside a WHOLE-repository clone's room
// (Cache.AdmitExpunge).
//
// Mutation: change IndexBytesPerObject, GraphBytesPerObject,
// TipGraphBytesPerObject, GraphBaseBytes, CompactBytesPerObject,
// CompactWindowBytes' multiple, PublishBytesPerObject or MidxDebounce, and the
// catalogue no longer says what the cache does.
func TestTheProseNamesTheCachesOwnFigures(t *testing.T) {
	t.Parallel()
	bitmap := fmt.Sprintf("%d bytes an object", cache.BitmapBytesPerObject)
	transfer := fmt.Sprintf("%d more", gitproc.TransferBytesPerObject)
	reread := "again every " + spell(t, cache.MidxDebounce)
	window := word(t, windowBlobs(t))
	publish := fmt.Sprintf("%d bytes an object of the repository", cache.PublishBytesPerObject)
	ref := statelog.AlarmReference()
	if strings.Count(ref, bitmap) < 2 || !strings.Contains(ref, transfer) || !strings.Contains(ref, reread) {
		t.Errorf("the alarm reference does not say %q in both the code_maintenance_refused alarm's meaning and its "+
			"remedy, %q of the transfer beside it, and that the memory is read %q", bitmap, transfer, reread)
	}
	if strings.Count(ref, publish) < 2 {
		t.Errorf("the alarm reference does not say %q of a publication the alarm counts, in both its meaning and "+
			"its remedy", publish)
	}
	shows := map[string]string{}
	for _, in := range metrics.Catalogue() {
		shows[in.Name] = in.Shows
	}
	for name, want := range map[string][]string{
		metrics.CodeCacheMaintenanceRefusals: {
			bitmap, transfer,
			fmt.Sprintf("`index` (%d)", cache.IndexBytesPerObject),
			fmt.Sprintf("`graph` (%d, and %s whatever the repository's size for its changed-path filters)",
				cache.GraphBytesPerObject, amount(t, cache.GraphBaseBytes)),
			fmt.Sprintf("`tip-graph` (%d an object of the tail", cache.TipGraphBytesPerObject),
			fmt.Sprintf("and %s whatever its length", amount(t, cache.GraphBaseBytes)),
			fmt.Sprintf("`compact` (%d bytes an object of the packs merged, beside a transfer's room of them — %d "+
				"bytes an object merged, never of the whole repository, whose size alone would refuse every merge "+
				"of a large one — and %s times max_blob_bytes for the build's delta search)",
				cache.CompactBytesPerObject, gitproc.TransferBytesPerObject, window),
			fmt.Sprintf("`publish` (%d bytes an object of the repository", cache.PublishBytesPerObject),
			fmt.Sprintf("`expunge` (%d bytes an object of the packs an expunge sorts, beside the room for a clone "+
				"of the whole repository, whose history its build walks", cache.CompactBytesPerObject),
		},
		metrics.CodeCacheMaintenanceRefused: {reread},
		// The compactor counts the cache's publication refusal too, at the
		// cache's charge.
		metrics.CodePublishRefusals: {publish},
	} {
		text, ok := shows[name]
		if !ok {
			t.Errorf("the metrics catalogue has no %s", name)
			continue
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s's description does not say %q", name, w)
			}
		}
	}
}

// THE CONCEPT PAGE SIZES A GITLET NODE BY THE CACHE'S OWN FIGURES: operators
// size a node from docs/concepts/gitlet.md's bytes an object, reserve, budget
// on its worked shapes and indexing cadence. Each is a constant here or in
// gitproc, or arithmetic over them, so this holds every figure to its
// constant and computes each example through MemoryReserve at the default
// lanes: a stale page would have somebody buy a node too small.
//
// Mutation: change any constant the page names — BitmapBytesPerObject,
// FsckBytesPerObject, gitproc.TransferMemory, MaintenanceMemoryPerCore,
// MidxPacks, TipGraphBytesPerObject, GraphBaseBytes, GraphLayerBytesPerObject,
// CompactBytesPerObject, CompactWindowBytes' multiple — and the page no
// longer says what the cache does.
func TestTheConceptPageSizesAGitletNodeByTheCachesOwnFigures(t *testing.T) {
	t.Parallel()
	path := filepath.Join(sourcetree.Root(t), "docs", "concepts", "gitlet.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Join(strings.Fields(string(raw)), " ")
	bitmap := int64(cache.BitmapBytesPerObject + gitproc.TransferBytesPerObject)
	index := int64(cache.IndexBytesPerObject + gitproc.TransferBytesPerObject)
	// left is what a node of cores and memory leaves its background work at
	// the pool's default lanes, and how many transfers those lanes admit.
	left := func(cores int, memory int64) (budget int64, transfers int) {
		transfers = lanesOf(t, cores, memory, nil)
		return memory - cache.MemoryReserve(transfers, cores, memory, 0), transfers
	}
	// A SEATS NODE WITH BOX RUNS, Claude Code's, keeps Gitlet two cores' shape
	// of 12 GiB on four and its boxes the rest (nodebudget's order of keeping).
	claude, _ := executor.ResidentPeakOn("claude-code", sandbox.Direct)
	boxNode := budgetNode(t, nodeWork(true), 4)
	boxNode.Runs = []config.HostRun{{Harness: "claude-code", Cell: config.PlacementDirect}}
	boxLines := boxNode.WithSets(12<<30, 4, 0) // its sets come from the box line, whatever Gitlet's lanes
	if kept := int64(12<<30) - boxLines.Kept(); kept != 2*gitproc.CoreMemory {
		t.Errorf("a seats node of 12 GiB on four cores with box runs keeps Gitlet %d, want two cores' shape", kept)
	}
	shape, _ := left(4, 4*gitproc.CoreMemory)
	large, _ := left(4, 16<<30)
	_, wide := left(64, 16<<30)
	if cache.MaintenanceMemoryPerCore != 1<<30/4 {
		t.Fatalf("the concept page calls MaintenanceMemoryPerCore (%d) a quarter of a gibibyte a core: say "+
			"there what it is, and here", cache.MaintenanceMemoryPerCore)
	}
	const share = "a quarter of a gibibyte"
	for _, want := range []string{
		fmt.Sprintf("needs about %s bytes of memory for every object of a repository to write its bitmap",
			spaced(cache.BitmapBytesPerObject)),
		fmt.Sprintf("about %s bytes an object for the bitmap", spaced(cache.BitmapBytesPerObject)),
		fmt.Sprintf("%d for the index without one and %s beside it whatever the repository's size, %d for the "+
			"commit-graph and %s beside it whatever the repository's size,", cache.IndexBytesPerObject,
			amount(t, cache.IndexBaseBytes), cache.GraphBytesPerObject, amount(t, cache.GraphBaseBytes)),
		fmt.Sprintf("%d for `crewlet gitlet verify`'s connectivity check, and a clone about %d more than the %s its "+
			"git transfer slot keeps for it", cache.FsckBytesPerObject, gitproc.TransferBytesPerObject,
			amount(t, gitproc.TransferMemory)),
		fmt.Sprintf("keeps %s of it for every git transfer it admits at once and %s for each core its git runs on",
			amount(t, gitproc.TransferMemory), amount(t, cache.ServingMemoryPerCore)),
		fmt.Sprintf("the cores the memory backs at %s a core", amount(t, gitproc.CoreMemory)),
		fmt.Sprintf("with Claude Code's %s MiB runs in `direct` boxes, a seats node of 12 GiB on four cores keeps "+
			"Gitlet %s, two cores' shape, and its boxes %s MiB.", mib(claude.Base()), amount(t, 2*gitproc.CoreMemory),
			mib(boxLines.Boxes)),
		fmt.Sprintf("a node of 64 cores and 16 GiB admits %d transfers rather than %d, and runs as the %s-core node "+
			"its memory makes it", wide, gitproc.TransfersPerProcess*64, word(t, int((16<<30)/gitproc.CoreMemory))),
		fmt.Sprintf("about %s bytes an object, with the clone beside it", spaced(bitmap)),
		fmt.Sprintf("A node of %s a core leaves %s a core (%s on four cores: bitmaps of repositories of up to "+
			"about %s objects, indexes of up to about %s); 16 GiB on four cores leaves %s: bitmaps of up to about "+
			"%s objects, indexes of up to about %s.", amount(t, gitproc.CoreMemory), share, amount(t, shape),
			atMost(shape/bitmap), atMost((shape-cache.IndexBaseBytes)/index), amount(t, large), atMost(large/bitmap),
			atMost((large-cache.IndexBaseBytes)/index)),
		fmt.Sprintf("as many run at once as %s a core holds beside the largest", share),
		fmt.Sprintf("%s a core and no more than one for each %s of the memory the executor's pools leave, "+
			"each kept %s",
			word(t, gitproc.TransfersPerProcess), amount(t, gitproc.TransferShare), amount(t, gitproc.TransferMemory)),
		fmt.Sprintf("about %d bytes an object of the repository, past the %s",
			gitproc.TransferBytesPerObject, amount(t, gitproc.TransferMemory)),
		fmt.Sprintf("it reads it again every %s", spell(t, cache.MidxDebounce)),
		fmt.Sprintf("packs have stood still for %s — or the oldest has waited %s,",
			spell(t, cache.MidxDebounce), spell(t, cache.MidxMaxWait)),
		fmt.Sprintf("once %d more packs have gathered beside them, at most every %s and at most a %s of a core's "+
			"time", cache.MidxPacks, spell(t, cache.MidxMinInterval), fraction(t, cache.MidxDutyCycle)),
		fmt.Sprintf("until %d packs have gathered outside it", cache.MidxRoundPacks),
		fmt.Sprintf("holding %d packs or more gets an index", cache.MidxRoundPacks),
		fmt.Sprintf("charged by the tail rather than the repository: %s bytes an object of the tail and %s "+
			"whatever its length", spaced(cache.TipGraphBytesPerObject), amount(t, cache.GraphBaseBytes)),
		fmt.Sprintf("it is charged the largest of theirs: %s bytes an object of the whole repository for its bitmap",
			spaced(cache.PublishBytesPerObject)),
		fmt.Sprintf("when the layer is the chain's root, and %s when it is written over a base",
			spaced(cache.PublishTailBytesPerObject)),
		fmt.Sprintf("%s an object of the layer for its commit-graph layer, and %s beside it for its changed-path "+
			"filters' diffs", spaced(cache.GraphLayerBytesPerObject), amount(t, cache.GraphBaseBytes)),
		// A COMPACTION'S BUILD, as its admission charges it, in its own
		// section and in the Memory paragraph.
		fmt.Sprintf("(%d bytes an object merged, %d more an object merged for a transfer's room beside them, "+
			"and %s times `code.limits.max_blob_bytes` for its delta search",
			cache.CompactBytesPerObject, gitproc.TransferBytesPerObject, word(t, windowBlobs(t))),
		fmt.Sprintf("and is charged by them: %d bytes an object merged, %d more an object merged for a "+
			"transfer's room beside them, and %s times `code.limits.max_blob_bytes` for its delta search",
			cache.CompactBytesPerObject, gitproc.TransferBytesPerObject, word(t, windowBlobs(t))),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
	for _, want := range seatsBesideGitlet(t) {
		if !strings.Contains(page, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
}

// seatsBesideGitlet is what the concept page says of the executor's pools
// beside Gitlet, from the pools a node keeps (runtimeShare) and the cache's
// reserve: each pool, what a turn adds, a row of its table for each shape
// with and without seats, and what 2 GiB running seats keeps past its memory
// and its Go memory limit below its pools.
func seatsBesideGitlet(t *testing.T) []string {
	t.Helper()
	turn := executor.NodeWork{Boxes: true, Turns: 1}.MemoryPools(0) - executor.NodeWork{Boxes: true}.MemoryPools(0)
	want := []string{
		fmt.Sprintf("%s MiB for the [transcript reads](code-sandbox.md#reading-a-seats-sessions) its API answers "+
			"and its [object store](object-store.md)'s buffers, "+
			"and on a node running seats too %s MiB at the default `node.max_concurrent`",
			mib(runtimeShare(false, 0)), mib(runtimeShare(true, 0))),
		fmt.Sprintf("reads of its boxes for its peers, %.1f MiB a turn,", float64(turn)/(1<<20)),
		fmt.Sprintf("a budget of the bytes they hold at its floor of one reading at its bound and one typical, "+
			"%s MiB of the line, its seats' reads, and one set of the stage buffers its "+
			"[live readings](code-sandbox.md#watching-a-run-live) redact through). Of what its memory leaves "+
			"past these lines, its boxes' floor, and Gitlet's transfers and its background's floor, it keeps "+
			"%s MiB more for each further reading, one a run it holds, up to its turns, and %s MiB more for "+
			"each set past the first, up to its cores and turns, one of each in turn, sized once its lanes "+
			"are, so they never change them", mib(nodebudget.ReadingsFloorLine()),
			mib(executor.ReadingPoolBytes(executor.ReadingTypicalBytes)*10/9),
			mib(executor.LiveAdvancePoolBytes()*10/9)),
		fmt.Sprintf("one compaction of a repository of %s objects at the default limits, %s MiB",
			spaced(cache.FloorObjects), mib(cache.MaintenanceFloor())),
		fmt.Sprintf("and its read lane, %s for each read slot (a core)", amount(t, gitproc.ReadMemory)),
		fmt.Sprintf("the node's [answer budget](../guides/deployment.md#the-engines-memory-limit) over the "+
			"limit's nine tenths, %s MiB", mib(nodebudget.AnswersLine)),
	}
	type shape struct {
		cores  int
		memory int64
		seats  bool
	}
	// Each size of CoreMemory a core, with seats and without, and the
	// smallest a node without seats is refused at. Past one core, a node
	// running seats keeps its stores' rebuilds too (nodebudget's Rebuild),
	// and the page cache its share of what they add: its rows add both, to
	// the GiB, so each holds its cores' shape.
	shapes := []shape{{1, 1 << 30, false}}
	rebuilds := (executorkeep.StoreRoomAddressBytes*16/15 + 1<<30 - 1) / (1 << 30) << 30
	var onS3 []string
	for _, cores := range []int{1, 2, 4, 8} {
		for _, seats := range []bool{false, true} {
			memory := int64(cores) * gitproc.CoreMemory
			if seats && cores > 1 {
				memory += rebuilds
			}
			shapes = append(shapes, shape{cores, memory, seats})
		}
	}
	for _, sh := range shapes {
		cores, memory, seats := sh.cores, sh.memory, sh.seats
		// The lanes are sized against the lines at the first set (reserve),
		// the sets past it once they are, of what the lanes and the floor
		// leave (lines), which the cache keeps with the rest beside Gitlet.
		keeps := gitletKeeps(t, seats, cores)
		reserve := keeps(memory)
		transfers := lanesOf(t, cores, memory, keeps)
		lines := budgetNode(t, nodeWork(seats), cores).WithSets(memory, cores,
			int64(transfers)*gitproc.TransferMemory+cache.MaintenanceFloor())
		kept := cache.MemoryReserve(transfers, cores, memory, lines.Kept())
		serving := kept - lines.Kept() - int64(transfers)*gitproc.TransferMemory
		yes, plural := "no", "s"
		if seats {
			yes = "yes"
		}
		if cores == 1 {
			plural = ""
		}
		background := max(0, memory-kept)
		largest, ceiling := maintains(t, background), fmt.Sprint(cache.TransfersHeld(memory, reserve))
		if background < cache.MaintenanceFloor() {
			largest, ceiling = "refused at boot", "none"
		}
		want = append(want, fmt.Sprintf("| %s, %s core%s | %s | %s | %s | %s | %s | %d | %s | %s | %s | %s |",
			amount(t, memory), word(t, cores), plural, yes, mib(lines.Runtime), mib(lines.Answers),
			mib(lines.PageCache), mib(lines.ReadLane), transfers, ceiling, mib(serving), mib(background),
			largest))
		if seats && cores == 1 {
			want = append(want, fmt.Sprintf("so %s running seats beside Gitlet is refused at boot, %s MiB "+
				"short of its lines, its one transfer and its background budget's floor", amount(t, memory),
				mib(kept+cache.MaintenanceFloor()-memory)))
		}
		if !seats && memory < gitproc.CoreMemory {
			want = append(want, fmt.Sprintf("and %s without seats, %s MiB short", amount(t, memory),
				mib(kept+cache.MaintenanceFloor()-memory)))
		}
		// THE ROW'S LANES ARE THE DEFAULT'S: an unset gitlet.max_processes
		// runs every core the row names where its memory holds them.
		if got := defaultReads(t, seats, cores, memory); got != cores {
			t.Errorf("a node of %d cores and %d MiB (seats %v) defaults to %d read slots, not the %d its "+
				"row is sized at", cores, memory>>20, seats, got, cores)
		}
		// THE TABLE IS nats'S: s3's larger buffers, and with seats the seal
		// and restores a node keeps there, can leave a row fewer transfers,
		// or a lower most, which the page's s3 table lists.
		if background >= cache.MaintenanceFloor() {
			s3keeps := keepsOf(t, nodeWorkOn(seats, config.ObjectBackendS3), cores)
			if unsealed := nodeWorkOn(seats, config.ObjectBackendS3); seats {
				unsealed.Archives = false
				if got := s3keeps(memory) - keepsOf(t, unsealed, cores)(memory); got != nodebudget.ArchivesFloorLine() {
					t.Errorf("a node of %d cores and %d MiB with seats on s3 keeps %d bytes for its seal and "+
						"restores, not the %d of nodebudget.ArchivesFloorLine", cores, memory>>20, got,
						nodebudget.ArchivesFloorLine())
				}
			}
			got, most := lanesOf(t, cores, memory, s3keeps), cache.TransfersHeld(memory, s3keeps(memory))
			if got != transfers || fmt.Sprint(most) != ceiling {
				onS3 = append(onS3, fmt.Sprintf("| %s, %s core%s | %s | %d | %d |", amount(t, memory),
					word(t, cores), plural, yes, got, most))
			}
		}
	}
	s3 := "every row's lanes are the same."
	if len(onS3) > 0 {
		s3 = "a node's lanes differ on these rows, derived as the table's are, at its shapes and " +
			"defaults: | Node | Seats | Transfers | Most `gitlet.max_transfers` | " +
			"|---|---|---|---| " + strings.Join(onS3, " ")
	}
	return append(want,
		fmt.Sprintf("The table is sized on the default object store, `nats`. On `s3`, whose buffers are "+
			"larger, %s", s3),
		fmt.Sprintf("so every Gitlet node keeps the transcript reads' pool, with seats or without; on a node of "+
			"%s of memory a core in all, that costs it %s without seats and %s with them",
			amount(t, gitproc.CoreMemory), transfersCost(t, readsCost(t, false)), transfersCost(t, readsCost(t, true))),
		fmt.Sprintf("at the default `node.max_concurrent`, a node running seats beside Gitlet needs %s of "+
			"memory or more in all", amount(t, seatsFloor(t))),
		fmt.Sprintf("what the engine `kept` beside Gitlet (the Go runtime's share for the executor's pools and "+
			"the answers in flight, the store's page cache and its read lane), %s for each of its "+
			"`transfer_slots`, and the serving share", amount(t, gitproc.TransferMemory)))
}

// maintains is the largest repository, in objects, whose maintenance budget
// holds (PlacementCharge at the default limits), as the page writes it: about
// so many, rounded down to a thousand.
func maintains(t *testing.T, budget int64) string {
	t.Helper()
	charge := func(n int64) int64 {
		c, err := cache.PlacementCharge(n, gitlet.DefaultLimits())
		if err != nil {
			t.Fatalf("PlacementCharge: %v", err)
		}
		return c
	}
	if charge(0) > budget {
		return "none"
	}
	lo, hi := int64(0), budget
	for hi-lo > 1 {
		if mid := lo + (hi-lo)/2; charge(mid) <= budget {
			lo = mid
		} else {
			hi = mid
		}
	}
	return "about " + spaced(lo/1000*1000)
}

// transfersCost is n transfers as the page says what a pool costs: "no
// transfer", "at most one transfer", "at most two transfers".
func transfersCost(t *testing.T, n int) string {
	t.Helper()
	switch n {
	case 0:
		return "no transfer"
	case 1:
		return "at most one transfer"
	}
	return "at most " + word(t, n) + " transfers"
}

// readsCost is the most transfers the transcript reads' pool, which every
// Gitlet node keeps as every one serves ingress, costs a node of
// gitproc.CoreMemory a core with seats or without, beside its other lines, at
// the shapes the table sizes.
func readsCost(t *testing.T, seats bool) int {
	t.Helper()
	cost := 0
	for _, cores := range []int{1, 2, 4, 8} {
		memory := int64(cores) * gitproc.CoreMemory
		without := nodeWork(seats)
		without.PersonReads = false
		cost = max(cost, lanesOf(t, cores, memory, keepsOf(t, without, cores))-
			lanesOf(t, cores, memory, gitletKeeps(t, seats, cores)))
	}
	return cost
}

// seatsFloor is the least memory, at gitproc.CoreMemory a core, at which a
// node running seats beside Gitlet keeps what it keeps and its background
// budget's floor within its memory at the default lanes: the least that boots
// (internal/engine's maintenanceFits).
func seatsFloor(t *testing.T) int64 {
	t.Helper()
	for cores := 1; cores <= 64; cores++ {
		memory := int64(cores) * gitproc.CoreMemory
		keeps := gitletKeeps(t, true, cores)
		reserve := cache.MemoryReserve(lanesOf(t, cores, memory, keeps), cores, memory, keeps(memory))
		if reserve+cache.MaintenanceFloor() <= memory {
			return memory
		}
	}
	t.Fatal("no node of up to 64 cores at CoreMemory a core holds what a node running seats keeps")
	return 0
}

// defaultReads is the read slots a real pool gives a Gitlet node of cores and
// memory bytes, with seats or without, its gitlet.max_processes unset: the
// engine's own options, its lines and its background work's floor.
func defaultReads(t *testing.T, seats bool, cores int, memory int64) int {
	t.Helper()
	layout, err := cache.Prepare(t.Context(), filepath.Join(t.TempDir(), "c"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	t.Cleanup(layout.Release)
	gittest.RequireNode(t)
	n := budgetNode(t, nodeWork(seats), cores)
	pool, err := gitproc.New(t.Context(), gitproc.Options{Home: layout.Home, Cores: cores,
		ReadMemory: nodememory.Fixed(memory), Background: cache.MaintenanceFloor(),
		Reserve: func(memory int64, reads int) int64 { return n.Of(memory, reads).Kept() }})
	if err != nil {
		t.Fatalf("gitproc.New: %v", err)
	}
	return pool.Slots(gitproc.ClassRead)
}

// lanesOf is the transfer slots a real pool gives a node of cores read slots
// and memory bytes keeping reserve(memory) of it beside Gitlet (nil: nothing),
// at the default lanes: every figure the docs derive goes through gitproc's
// own rule, never a copy.
func lanesOf(t *testing.T, cores int, memory int64, reserve func(int64) int64) int {
	t.Helper()
	layout, err := cache.Prepare(t.Context(), filepath.Join(t.TempDir(), "c"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	t.Cleanup(layout.Release)
	return newPoolOf(t, layout, "", cores, 0, memory, reserve).Slots(gitproc.ClassTransfer)
}

// runtimeShare is what a Gitlet node of memory bytes keeps for the executor's
// pools, the Go runtime's line (nodebudget.Lines.Runtime): the transcript
// reads its API answers, as every Gitlet node serves ingress, and with seats
// its boxes' pools at the default node.max_concurrent and the box host's
// reads for its peers (queue.ConcurrentAnswers, the engine's boxReadsHeld).
func runtimeShare(seats bool, memory int64) int64 {
	return nodebudget.Node{Work: nodeWork(seats)}.Of(memory, 0).Runtime
}

// nodeWork is the executor's work a Gitlet node runs, as runtimeShare sizes it,
// on the default object store's buffers (the engine's objectBuffers).
func nodeWork(seats bool) executor.NodeWork { return nodeWorkOn(seats, config.ObjectBackendNATS) }

// nodeWorkOn is [nodeWork] on the object store backend, as the engine's
// gitWork says it: the backend's buffers (the engine's objectBuffers) and,
// with seats on s3, the seal and restores of the boxes it seals.
func nodeWorkOn(seats bool, backend config.ObjectBackend) executor.NodeWork {
	w := executor.NodeWork{PersonReads: true, ObjectBuffers: natsobj.BufferBytes}
	if backend == config.ObjectBackendS3 {
		w.ObjectBuffers = s3obj.BufferBytes
	}
	if seats {
		w.Boxes, w.Turns, w.PeerReads = true, enginenode.DefaultMaxConcurrent, queue.ConcurrentAnswers
		w.Archives = backend == config.ObjectBackendS3
	}
	return w
}

// mib is n bytes in whole mebibytes, rounded, as the docs write them.
func mib(n int64) string { return spaced((n + 1<<19) >> 20) }

// windowBlobs is how many of the epoch's largest blob a compaction's build
// is charged for its delta search (cache.CompactWindowBytes): the docs spell
// it as a whole multiple of max_blob_bytes.
func windowBlobs(t *testing.T) int {
	t.Helper()
	const blob = 1 << 20
	w := cache.CompactWindowBytes(gitlet.Limits{MaxBlobBytes: blob})
	if w%blob != 0 {
		t.Fatalf("CompactWindowBytes is %d bytes at a max_blob_bytes of %d, no whole multiple of it: say in the "+
			"docs how it is written, and here", w, blob)
	}
	return int(w / blob)
}

// THE SCALING PAGE SIZES A GITLET NODE BY THE SAME FIGURES:
// docs/concepts/scaling.md states a bitmap's and a clone's bytes an object and
// a maintainer's compaction and publication charges, deferring the rest to the
// concept page; held here as that page's are, so neither goes stale alone.
//
// Mutation: change BitmapBytesPerObject, PublishBytesPerObject,
// gitproc.TransferBytesPerObject, CompactBytesPerObject or CompactWindowBytes'
// multiple, and the scaling page no longer says what the cache charges.
func TestTheScalingPageSizesAGitletNodeByTheCachesOwnFigures(t *testing.T) {
	t.Parallel()
	path := filepath.Join(sourcetree.Root(t), "docs", "concepts", "scaling.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		fmt.Sprintf("writing the bitmap of its background index takes about %s bytes an object, "+
			"and a clone beside it about %d more — about %s an object",
			spaced(cache.BitmapBytesPerObject), gitproc.TransferBytesPerObject,
			spaced(int64(cache.BitmapBytesPerObject+gitproc.TransferBytesPerObject))),
		fmt.Sprintf("about %d bytes an object it merges, %d more an object merged for a transfer's room beside "+
			"them and %s times `code.limits.max_blob_bytes` for its delta search",
			cache.CompactBytesPerObject, gitproc.TransferBytesPerObject, word(t, windowBlobs(t))),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
	// THE CHARGE A REPOSITORY'S MAINTAINER IS PLACED BY: the larger of its
	// publication's and a merge of every object's.
	publish := fmt.Sprintf("its bitmap at %s bytes an object of the whole repository and a clone's %d beside it, "+
		"%s bytes an object", spaced(cache.PublishBytesPerObject), gitproc.TransferBytesPerObject,
		spaced(int64(cache.PublishBytesPerObject+gitproc.TransferBytesPerObject)))
	merge := fmt.Sprintf("for a merge of every object, %s bytes an object beside the build's delta window — %s of "+
		"the largest blob `code.limits.max_blob_bytes` admits", spaced(int64(cache.CompactBytesPerObject+
		gitproc.TransferBytesPerObject)), word(t, windowBlobs(t)))
	placed := fmt.Sprintf("holds the larger of %s × N bytes and %s × N bytes plus that window",
		spaced(int64(cache.PublishBytesPerObject+gitproc.TransferBytesPerObject)),
		spaced(int64(cache.CompactBytesPerObject+gitproc.TransferBytesPerObject)))
	for _, want := range []string{publish, merge, placed} {
		if !strings.Contains(page, want) {
			t.Errorf("%s does not say %q", path, want)
		}
	}
}

// spaced is n as the docs write a number: its thousands set apart by a space
// (1 000, 860 000).
func spaced(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}

// atMost is a count of objects a memory holds as the docs write it: cut DOWN
// to two significant figures, because "up to" a count must be one the memory
// holds (7 793 287 is 7.7 million, never 7.8), in millions from a million
// (3.3 million, 30 million) and spaced below one (860 000).
func atMost(n int64) string {
	unit := int64(1)
	for n/unit >= 100 {
		unit *= 10
	}
	n = n / unit * unit
	switch whole, tenths := n/1_000_000, n%1_000_000/100_000; {
	case whole == 0:
		return spaced(n)
	case tenths == 0:
		return fmt.Sprintf("%d million", whole)
	default:
		return fmt.Sprintf("%d.%d million", whole, tenths)
	}
}

// amount is a number of bytes as the docs write it: in gibibytes where it is
// whole ones, else in mebibytes.
func amount(t *testing.T, n int64) string {
	t.Helper()
	switch {
	case n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	t.Fatalf("%d bytes is no whole mebibyte: say in the concept page how it is written, and here", n)
	return ""
}

// words are the numbers the docs spell rather than write.
var words = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten",
	"eleven", "twelve"}

// word is n as the docs spell it.
func word(t *testing.T, n int) string {
	t.Helper()
	if n < 0 || n >= len(words) {
		t.Fatalf("%d is no number the docs spell: write it in the concept page as a figure, and here", n)
	}
	return words[n]
}

// spell is a duration as the docs spell it: ten seconds, ten minutes.
func spell(t *testing.T, d time.Duration) string {
	t.Helper()
	for _, unit := range []struct {
		d           time.Duration
		one, plural string
	}{{time.Hour, "an hour", "hours"}, {time.Minute, "a minute", "minutes"}, {time.Second, "a second", "seconds"}} {
		if d < unit.d || d%unit.d != 0 {
			continue
		}
		if n := int(d / unit.d); n != 1 {
			return word(t, n) + " " + unit.plural
		}
		return unit.one
	}
	t.Fatalf("%v is no whole number of seconds: say in the concept page how it is written, and here", d)
	return ""
}

// fraction is one over n as the docs spell it: a tenth.
func fraction(t *testing.T, n int) string {
	t.Helper()
	spelled := map[int]string{2: "half", 3: "third", 4: "quarter", 5: "fifth", 6: "sixth", 7: "seventh",
		8: "eighth", 9: "ninth", 10: "tenth", 11: "eleventh", 12: "twelfth"}
	s, ok := spelled[n]
	if !ok {
		t.Fatalf("one over %d is no fraction the docs spell: write it in the concept page, and here", n)
	}
	return s
}

// numberOf is a logged line's numeric field.
func numberOf(t *testing.T, line map[string]any, field string) float64 {
	t.Helper()
	n, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the line's %s is %v, not a number", field, line[field])
	}
	return n
}
