package executor

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// heapNoise is what the runtime's own records move between two readings of
// the heap ([heapOf]): measured at 0 B on one P over a churned build's window
// under -race and load. 4 KB leaves room for a few dozen of the odd record
// that remains, a timer's slot or a sudog.
const heapNoise = 4 << 10

// heapOf is the heap build's result holds, its slice of k values apart: what
// a forced collection leaves before and after it, in t's own child
// ([requireApart]). GOMAXPROCS is one meanwhile, as [allocationsOf]'s is: on
// several, a collection's workers park on one P and wake on another, so each
// P's cache keeps the sudogs another's gave back, 112 B each, a few dozen
// over a churned build's collections on CI's loaded runners (#2560).
func heapOf[T any](t testing.TB, k int, build func() T) int64 {
	t.Helper()
	requireApart(t)
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	collectTwice()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	kept := make([]T, k)
	for i := range kept {
		kept[i] = build()
	}
	collectTwice()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(kept)
	return int64(after.HeapAlloc) - int64(before.HeapAlloc) -
		allocBytes(uintptr(k)*reflect.TypeFor[T]().Size(), true)
}

// keepABlockEachCollection keeps a block at every collection until stopped,
// allocated on the runtime's cleanup goroutine: what a cleanup or timer
// another case left does beside a measurement.
func keepABlockEachCollection() (stop func()) {
	var (
		mu      sync.Mutex
		kept    [][]byte
		stopped atomic.Bool
		arm     func()
	)
	arm = func() {
		runtime.AddCleanup(new([64]byte), func(struct{}) {
			if stopped.Load() {
				return
			}
			mu.Lock()
			kept = append(kept, make([]byte, 8<<10))
			mu.Unlock()
			arm()
		}, struct{}{})
	}
	arm()
	return func() {
		stopped.Store(true)
		mu.Lock()
		kept = nil
		mu.Unlock()
	}
}

// A HEAP MEASUREMENT COUNTS NONE OF THE PACKAGE'S OTHER WORK: a timer or
// cleanup another case left allocates whenever it fires, so each case reads
// the heap in a child of its own. Here the package's process keeps a block at
// every collection while the child finds eight-key maps at their layout.
//
// Parallel, so the blocks' cleanups run beside no case that refuses a running
// one (requireNoStrays). Mutation, red: let measuredApart and heapOf measure
// in this process.
func TestAHeapMeasurementCountsNoneOfThePackagesOtherWork(t *testing.T) {
	if os.Getenv(apartChild) == "" {
		defer keepABlockEachCollection()()
	}
	if !measuredApart(t) {
		return
	}
	type ints = map[uint64]uint64
	const k = 4000
	charged := k * mapBytes(reflect.TypeFor[ints](), mapGroupSlots)
	for range 4 {
		held := heapOf(t, k, func() ints {
			m := make(ints)
			for i := range mapGroupSlots {
				m[uint64(i)] = 0
			}
			return m
		})
		if held > charged+heapNoise {
			t.Errorf("%d maps of a group's keys hold %d B, past their layout's %d B: the measurement counted "+
				"what the package's process allocated beside it", k, held, charged)
		}
	}
}

// A MAP IS CHARGED AT LEAST WHAT ITS LAYOUT HOLDS, measured against the heap
// a forced collection leaves: a map of eight keys or fewer is one group; a
// map just grown or split is 7/16 full, where the charge is the layout
// itself; a map made for a hint holds the hint's layout; and a map that
// deletes holds what its puts grew it to, which a churn at a steady count
// grows past that count's. Each case logs its margin, read in a child of its
// own ([measuredApart]).
//
// Mutations, each red: charge an entry at 8/7 of its slot; charge one group
// by its entries; charge a map that deletes at its entries, or at its most
// entries once a table; leave out the allocator's rounding; never make a
// churned table again.
func TestAMapIsChargedAtLeastWhatItsLayoutHolds(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	type ints = map[uint64]uint64
	typ := reflect.TypeFor[ints]()
	filled := func(n, hint int) func() ints {
		return func() ints {
			m := make(ints, hint)
			for i := range n {
				m[uint64(i)] = 0
			}
			return m
		}
	}
	// exact is whether the charge is the layout itself, not a bound over it:
	// within 2%, past the few hundred bytes the heap's own bookkeeping moves.
	check := func(name string, k int, charged, held int64, exact bool) {
		t.Helper()
		margin := float64(charged-held) / float64(held) * 100
		t.Logf("%s: charged %d B, held %d B, margin %+.1f%%", name, charged, held, margin)
		switch {
		case charged < held-heapNoise:
			t.Errorf("%s: %d maps are charged %d B and hold %d B; want at least what they hold", name, k, charged, held)
		case exact && margin > 2:
			t.Errorf("%s: %d maps are charged %d B and hold %d B; want their layout, within 2%%", name, k, charged, held)
		}
	}
	for n := 1; n <= mapGroupSlots; n++ {
		const k = 4000
		check(fmt.Sprintf("%d keys, one group", n), k, k*mapBytes(typ, n), heapOf(t, k, filled(n, 0)), true)
	}
	// Just grown: one past each table's seven eighths, from one group's 8.
	for _, n := range []int{9, 15, 29, 57, 113, 225, 449, 897} {
		k := max(4, 2_000_000/(n*24))
		check(fmt.Sprintf("%d keys, just grown", n), k, int64(k)*mapBytes(typ, n), heapOf(t, k, filled(n, 0)), n < 897)
	}
	for _, n := range []int{5_000, 50_000} {
		const k = 8
		check(fmt.Sprintf("%d keys, split", n), k, k*mapBytes(typ, n), heapOf(t, k, filled(n, 0)), false)
	}
	for _, hint := range []int{9, 100, 449, 897, 3_000} {
		k := max(4, 2_000_000/(hint*24))
		check(fmt.Sprintf("made for %d", hint), k, int64(k)*mapBytes(typ, hint), heapOf(t, k, filled(0, hint)), false)
	}

	// A map that deletes: grown to its most and emptied to a tenth, and a
	// churn at a steady count, each new key put as the oldest is taken.
	shrunk := func(most int) func() peakMap[uint64, uint64] {
		return func() peakMap[uint64, uint64] {
			var p peakMap[uint64, uint64]
			for i := range most {
				p.put(uint64(i), 0)
			}
			for i := range most - most/10 {
				p.take(uint64(i))
			}
			return p
		}
	}
	churned := func(steady int) func() peakMap[uint64, uint64] {
		return func() peakMap[uint64, uint64] {
			var p peakMap[uint64, uint64]
			for i := range 64 * steady {
				p.put(uint64(i), 0)
				if i >= steady {
					p.take(uint64(i - steady))
				}
			}
			return p
		}
	}
	charge := func(p peakMap[uint64, uint64]) int64 {
		return heldBytes(&p) - allocBytes(reflect.TypeFor[peakMap[uint64, uint64]]().Size(), true)
	}
	for _, most := range []int{100, 800, 5_000} {
		k := max(4, 2_000_000/(most*24))
		check(fmt.Sprintf("grown to %d, emptied to a tenth", most), k, int64(k)*charge(shrunk(most)()),
			heapOf(t, k, shrunk(most)), false)
	}
	for _, steady := range []int{6, 13, 27, 100, 800} {
		k := max(4, 2_000_000/(steady*24))
		charged := charge(churned(steady)())
		check(fmt.Sprintf("churned at %d", steady), k, int64(k)*charged, heapOf(t, k, churned(steady)), false)
		// Made again past twice its entries (steady+1 at most) and a group.
		if bound := mapBytes(typ, 2*(steady+1)+mapGroupSlots); charged > bound {
			t.Errorf("churned at %d: charged %d B; want at most %d B, twice its entries' layout", steady, charged, bound)
		}
	}
}

// A SET OF IDS IS CHARGED AT LEAST WHAT IT HOLDS on the heap, its ids' bytes
// with its map's layout: the one state of a reading that grows a request at a
// time.
//
// Read in a child of its own ([measuredApart]).
//
// Mutation, red: charge its map an entry at 8/7 of its slot, as the walk
// once did.
func TestASetOfIdsIsChargedAtLeastWhatItHolds(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	for _, n := range []int{2_000, 50_000} {
		build := func() *idSet {
			s := &idSet{}
			for i := range n {
				s.add(fmt.Sprintf("msg_%025d", i))
			}
			return s
		}
		held := heapOf(t, 4, build)
		charged := 4 * heldBytes(build())
		t.Logf("%d ids: charged %d B, held %d B, margin %+.1f%%", n, charged, held,
			float64(charged-held)/float64(held)*100)
		if charged < held-heapNoise {
			t.Errorf("4 sets of %d ids are charged %d B and hold %d B; want at least what they hold", n, charged, held)
		}
	}
}

// EVERY MAP A READING HOLDS IS CHARGED AT ITS PUTS: the walk charges a plain
// map at its entries, which is what its puts grew it to only where it never
// deletes, so a map a reading or its decoder holds is a [peakMap], an
// [idSet], or one this test names as never deleting.
//
// Mutation, red: keep a decoder's calls in flight in a plain map.
func TestEveryMapAReadingHoldsIsChargedAtItsPuts(t *testing.T) {
	t.Parallel()
	neverDeletes := map[string]string{
		"claudeEvents.models":     "each model the run's answers named, set, never deleted: at most a result's models",
		"claudePlugins.failed":    "each marketplace of a plugin switched on, set, never deleted",
		"kimiEvents.steps":        "each turn's most steps, set and raised, never deleted",
		"kimiEvents.turnedAway":   "each prompt whose turn the driver refused, set, never deleted",
		"kimiEvents.turnedJobs":   "each cron job whose fire was one such, set, never deleted",
		"kimiEvents.refusedTurns": "each turn of one such, set, never deleted",
		"codexEvents.upToDate":    "each marketplace the run's script brought up to date, set, never deleted",
		"codexResponses.turns":    "each of the run's own turns, set, never deleted",
		"codexResponses.under":    "each root turn's sub-agent responses, raised, never deleted",
		"codexAsked.answered":     "each different reply the server's log states, counted, never deleted",
		"codexAsked.kept":         "each different reply a rollout records, counted, never deleted",
		"codexAsked.open":         "each thread and model the server's log names a request of, counted, never deleted",
		"codexAsked.recorded":     "each thread a rollout records a reply of, set, never deleted",
		"codexAsked.incomplete":   "each thread the server's log names an incomplete reply of, counted, never deleted",
		"museEvents.children":     "each subagent thread the script added records of, set, never deleted",
		"museEvents.sessionOf":    "each subagent's session the main thread bound, set, never deleted",
		"museEvents.stopped":      "each subagent the main agent stopped, set, never deleted",
		"openCodeEvents.newest":   "each stopped session's newest request, set, never deleted: at most the list's thousand",
		"Tally.calls":             "each different call, counted, never deleted: a full one is made again of its newer half",
	}
	roots := []reflect.Type{reflect.TypeFor[follower](), reflect.TypeFor[demotedCount]()}
	for _, h := range Registered() {
		roots = append(roots, reflect.TypeOf(h.Events()))
	}
	var found []string
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type, at string)
	walk = func(t reflect.Type, at string) {
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(t.Elem(), at)
		case reflect.Map:
			if _, ok := neverDeletes[at]; !ok {
				found = append(found, fmt.Sprintf("%s (%s)", at, t))
			}
			walk(t.Key(), at)
			walk(t.Elem(), at)
		case reflect.Struct:
			if seen[t] || isPeakMap(t) || t == idSetType || t == streamType.Elem() || sharedType(t) {
				return
			}
			seen[t] = true
			for i := range t.NumField() {
				walk(t.Field(i).Type, t.Name()+"."+t.Field(i).Name)
			}
		}
	}
	for _, r := range roots {
		walk(r, r.String())
	}
	if len(found) > 0 {
		t.Errorf("a reading holds plain maps the walk would charge at their entries: %s; want each a peakMap, "+
			"or named here as never deleting", strings.Join(found, ", "))
	}
}
