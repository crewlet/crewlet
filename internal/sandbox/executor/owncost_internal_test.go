package executor

import (
	jsonv2 "encoding/json/v2"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/alloctest"
)

// poolGet is the frame a pool's refill is made under, its New called from it.
var poolGet = functionOf((*sync.Pool).Get)

// allocationsBesidePools is [allocationsOf]'s bytes less the read's pool churn
// ([pooledChurn]), every goroutine's: under -race a pool drops a quarter of what
// is put back, so what a pool makes again lands at random between two reads.
func allocationsBesidePools(t testing.TB, read func()) uint64 {
	t.Helper()
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	bytes := uint64(math.MaxUint64)
	alloctest.Profiled(func() {
		read()
		var before, after runtime.MemStats
		for range 3 {
			requireNoStrays(t)
			churned := pooledChurn()
			runtime.ReadMemStats(&before)
			read()
			runtime.ReadMemStats(&after)
			bytes = min(bytes, after.TotalAlloc-before.TotalAlloc-(pooledChurn()-churned))
		}
	})
	return bytes
}

// jsonCacheBuilders are where json v2 makes a decoder's string cache (its
// stringCache, 256 strings), the one object either makes with new: a decoder
// its pool made builds it on its first string, a refill's own state.
var jsonCacheBuilders = []string{"encoding/json/v2.makeStringArshaler.func2", "encoding/json/v2.unmarshalValueAny"}

// pooledChurn is the bytes the memory profile records made through a pool's
// Get, or as a json v2 decoder's string cache, after two collections publish
// every allocation made before them.
func pooledChurn() (bytes uint64) {
	runtime.GC()
	runtime.GC()
	var records []runtime.MemProfileRecord
	n, ok := runtime.MemProfile(nil, true)
	for !ok {
		records = make([]runtime.MemProfileRecord, n+64)
		n, ok = runtime.MemProfile(records, true)
	}
	for _, r := range records[:n] {
		churn, known := churnStacks[r.Stack0]
		if !known {
			churn = churnedOn(r.Stack())
			churnStacks[r.Stack0] = churn
		}
		if churn {
			bytes += uint64(r.AllocBytes)
		}
	}
	return bytes
}

// churnStacks is each profiled stack's [churnedOn], read within [alloctest.Profiled].
var churnStacks = map[[32]uintptr]bool{}

// churnedOn is whether an allocation on stack is a pool's churn.
func churnedOn(stack []uintptr) bool {
	frames, below := runtime.CallersFrames(stack), ""
	for {
		f, more := frames.Next()
		if f.Function == poolGet || below == "runtime.newobject" && slices.Contains(jsonCacheBuilders, f.Function) {
			return true
		}
		if !more {
			return false
		}
		below = f.Function
	}
}

// methodsOf is the name every method of m's receiver type is compiled under
// up to the method's own, closures inside them included
// ([alloctest.In]): a rename moves it with the type.
func methodsOf(m any) string {
	name := runtime.FuncForPC(reflect.ValueOf(m).Pointer()).Name()
	return name[:strings.LastIndex(name, ".")+1]
}

// functionOf is the name f is compiled under, closures inside it included
// ([alloctest.In]).
func functionOf(f any) string { return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name() }

// noiseSink keeps each of [allocateMeanwhile]'s allocations on the heap.
var noiseSink atomic.Pointer[[]byte]

// allocateMeanwhile starts a goroutine that allocates four KiB at a time until
// the case ends, as a package's leftover goroutines or a linked package's own
// do while a case measures, and answers how many it has allocated.
func allocateMeanwhile(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			b := make([]byte, 4<<10)
			noiseSink.Store(&b)
			n.Add(1)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
	return &n
}

// A READER'S COST IS ITS OWN ALLOCATIONS: what another goroutine allocates
// while a line is read, a package's leftover goroutines or a linked package's
// own (crewlet/crewlet#2160, where linking nats-server's server package into
// this package's binary put some 20 KiB in every reading of a 64 MiB line),
// counts against no reader. Here a goroutine allocates 4 KiB at a time beside
// a 16 MiB prompt's reading, and the reading still costs at most 16 KiB more
// than its short twin's, as TestALineNoReaderReadsCostsItsReaderNothing holds.
//
// Mutation: count the process's allocations ([runtime.MemStats]) — the
// goroutine's land in the reading.
func TestAReadersCostIsItsOwnAllocations(t *testing.T) {
	ctx := t.Context()
	line := func(n int) []scanPart {
		return scanLine(scanLit(`{"type":"user","message":{"role":"user","content":"`), scanRun('x', n),
			scanLit(`"},"uuid":"`+ctUUID(1)+`","timestamp":"`+ctStamp+`"}`))
	}
	twin := line(1)
	twinCost, _, twinErr := scanAllocated(ctx, twin, twin, 3)
	noise := allocateMeanwhile(t)
	cost, _, err := scanAllocated(ctx, twin, line(16<<20), 2)
	if twinErr != nil || err != nil {
		t.Fatalf("the line reads as %v, its twin as %v; want both records", err, twinErr)
	}
	if noise.Load() == 0 {
		t.Fatal("the premise: the other goroutine allocated nothing while the line was read")
	}
	if cost > twinCost+16<<10 {
		t.Errorf("a 16 MiB prompt read beside another goroutine's allocations costs its reader %d bytes; want at "+
			"most 16 KiB more than its twin, %d bytes: the other goroutine's count against it", cost, twinCost)
	}
}

// apartChild names, in a child of this binary, the case it runs alone to
// read the process's counts ([measuredApart]).
const apartChild = "CREWLET_TEST_MEASURED_APART"

// apartChildTimeout is the child's own hang detector: 10 minutes, 5 times the
// slowest case measured apart (TestAChainsPassHoldsItsSummaryWithinItsTerm,
// 114 s under -race on CI's four-core runner), and under make test's 45, so a
// child that hangs fails with its own goroutine dump.
const apartChildTimeout = 10 * time.Minute

// measuredApart reports whether t runs in its own child of this binary, where
// it alone reads the process's counts. Anywhere else it runs t's test again
// in one, relays what the child logged and fails t where the child did not
// pass: the package's own process holds what its other cases left, a timer
// or cleanup whose allocations land in a count, unseen by [requireNoStrays]
// until it fires. The parent reads nothing, so it waits on its child
// as a parallel case; the child is not one, so it may set its environment.
func measuredApart(t *testing.T) bool {
	t.Helper()
	if os.Getenv(apartChild) == t.Name() {
		return true
	}
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v",
		"-test.timeout="+apartChildTimeout.String())
	cmd.Env = append(os.Environ(), apartChild+"="+t.Name())
	out, err := cmd.CombinedOutput()
	t.Logf("the child measuring apart:\n%s", out)
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Errorf("the child measuring apart did not pass (%v)", err)
	}
	return false
}

// requireApart fails t unless it runs in its own case's child
// ([measuredApart]): the counts a measurement reads are the whole process's.
func requireApart(t testing.TB) {
	t.Helper()
	if test, _, _ := strings.Cut(t.Name(), "/"); os.Getenv(apartChild) != test {
		t.Fatalf("%s reads the whole process's counts, which the package's other cases allocate on; "+
			"measure in its own child (measuredApart)", t.Name())
	}
}

// requireNoStrays fails t, naming each by its stack, when a goroutine runs
// beside the caller that is not the test binary's own: a measurement read off
// the process's counts ([allocationsOf], [heldBy], [allocated]) would take its
// allocations for the measured reader's, as #2160's took a linked package's
// timer for a reader's. It runs before each reading; a reader's own goroutines
// start after it. The runtime's queued cleanups run first ([drainCleanups]).
func requireNoStrays(t testing.TB) {
	t.Helper()
	requireNoStraysYielding(t, runtime.Gosched)
}

// requireNoStraysYielding is [requireNoStrays], calling yield between its
// reads of the cleanup queue.
func requireNoStraysYielding(t testing.TB, yield func()) {
	t.Helper()
	requireApart(t)
	if err := drainCleanups(yield); err != nil {
		t.Fatalf("draining the runtime's cleanups before measuring: %v", err)
	}
	if strays := strayGoroutines(); len(strays) > 0 {
		t.Fatalf("%d goroutine(s) run beside this measurement, which reads the process's allocation counts "+
			"and would count theirs as the reader's; end them before measuring:\n\n%s", len(strays),
			strings.Join(strays, "\n\n"))
	}
}

// drainCleanups collects, so whatever is garbage queues its cleanups
// ([runtime.AddCleanup]), and returns once the runtime has run every cleanup
// queued, read off its counts, calling yield between reads; past a minute it
// returns, and the dump names the goroutine still running one. A cleanup
// allocates on a goroutine of its own, which counts as the reader's, and an
// idle cleanup goroutine leaves the dump only while it runs none: one woken
// but not yet started is out of it, so the dump cannot say the queue is empty.
func drainCleanups(yield func()) error {
	runtime.GC()
	counts := []metrics.Sample{{Name: "/gc/cleanups/queued:cleanups"}, {Name: "/gc/cleanups/executed:cleanups"}}
	giveUp := time.After(time.Minute) //fixedwait:liveness
	for {
		metrics.Read(counts)
		for _, c := range counts {
			if c.Value.Kind() != metrics.KindUint64 {
				return fmt.Errorf("this Go reports no %s", c.Name)
			}
		}
		if counts[1].Value.Uint64() >= counts[0].Value.Uint64() {
			return nil
		}
		select {
		case <-giveUp:
			return nil
		default:
		}
		yield()
	}
}

// strayGoroutines is the stack of every goroutine but the caller's that is
// not parked in the testing package (its main, a case waiting on a subtest,
// a parallel case waiting its turn), from an all-goroutine dump. The runtime's
// own are not in it, but for a cleanup goroutine while it runs a cleanup
// ([drainCleanups]). runtime.NumGoroutine alone counts the parked cases too,
// which a package's parallel cases make any number.
func strayGoroutines() []string {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var strays []string
	for i, g := range strings.Split(strings.TrimSpace(string(buf)), "\n\n") {
		if i > 0 && !parkedInTesting(g) {
			strays = append(strays, g)
		}
	}
	return strays
}

// parkedInTesting reports whether a goroutine's dump has the testing package
// as its innermost frame outside the runtime: the binary's own, waiting.
func parkedInTesting(g string) bool {
	for line := range strings.Lines(g) {
		if strings.HasPrefix(line, "goroutine ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if strings.HasPrefix(line, "runtime.") || strings.HasPrefix(line, "sync.") ||
			strings.HasPrefix(line, "internal/") {
			continue
		}
		return strings.HasPrefix(line, "testing.")
	}
	return false
}

// strayWitness is a testing.TB whose Fatalf keeps what it said and ends the
// call it fails by panicking it out, so a case can see a measurement refuse.
type strayWitness struct {
	testing.TB
	said string
}

func (w *strayWitness) Helper() {}

func (w *strayWitness) Fatalf(format string, args ...any) {
	w.said = fmt.Sprintf(format, args...)
	panic(w)
}

// refusal is what measure said failing w, or nothing where it did not fail it.
func (w *strayWitness) refusal(measure func(testing.TB)) (said string) {
	defer func() {
		if r := recover(); r != nil && r != w {
			panic(r)
		}
		said = w.said
	}()
	measure(w)
	return ""
}

// A MEASUREMENT REFUSES A GOROUTINE BESIDE IT: allocationsOf,
// allocationsBesidePools, heldBy, mostHeldBy and imagepass's allocated read
// the process's allocation counts, where another goroutine's allocations land
// as the measured reader's, so each fails its case naming any goroutine but
// the test binary's own, by its stack, rather than hand back a skewed figure.
// A goroutine the case leaves running is one.
//
// Mutation: drop requireNoStrays from allocationsOf — the measurement goes on.
func TestAMeasurementRefusesAGoroutineBesideIt(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		<-stop
	}()
	for name, measure := range map[string]func(testing.TB){
		"allocationsOf":          func(tb testing.TB) { allocationsOf(tb, func() {}) },
		"allocationsBesidePools": func(tb testing.TB) { allocationsBesidePools(tb, func() {}) },
		"heldBy":                 func(tb testing.TB) { heldBy(tb, func() any { return nil }) },
		"mostHeldBy":             func(tb testing.TB) { mostHeldBy(tb, summaryAsk{}) },
		"allocated": func(tb testing.TB) {
			_, _ = allocated(tb, func() error { return nil })
		},
	} {
		said := (&strayWitness{TB: t}).refusal(measure)
		if !strings.Contains(said, "TestAMeasurementRefusesAGoroutineBesideIt.func1") {
			t.Errorf("%s beside a goroutine the case left running said %q; want it refused, naming the "+
				"goroutine by its stack", name, said)
		}
	}
	close(stop)
	<-ended
}

// cleanupSink puts [TestAMeasurementWaitsOutTheRuntimesQueuedCleanups]'s
// object on the heap, where a cleanup can be added to it.
var cleanupSink atomic.Pointer[[64]byte]

// A MEASUREMENT WAITS OUT THE RUNTIME'S QUEUED CLEANUPS: a cleanup
// ([runtime.AddCleanup]) still running as a measurement starts is on the
// runtime's cleanup goroutine, which the dump shows while it runs one, so the
// guard lets the queue drain and then judges what is left, rather than refuse
// a case where nothing misbehaved (#2435). Here the cleanup runs until the
// guard's first wait for the queue releases it.
//
// Mutation: skip the drain, and the running cleanup is refused as a stray.
func TestAMeasurementWaitsOutTheRuntimesQueuedCleanups(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	running, release := make(chan struct{}), make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	cleanupSink.Store(new([64]byte))
	runtime.AddCleanup(cleanupSink.Load(), func(struct{}) {
		close(running)
		<-release
	}, struct{}{})
	cleanupSink.Store(nil)
	runtime.GC()
	select {
	case <-running:
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the premise: a collection ran no cleanup of an object nothing holds")
	}
	said := (&strayWitness{TB: t}).refusal(func(tb testing.TB) {
		requireNoStraysYielding(tb, func() {
			if !released {
				released = true
				close(release)
			}
		})
	})
	if said != "" || !released {
		t.Errorf("a measurement begun while a cleanup ran said %q (the guard waited on the queue: %v); want it "+
			"to wait the cleanup out and measure", said, released)
	}
}

// A POOL'S CHURN IS LEFT OUT OF A READ'S COUNT: a json v2 decode right after
// the collections that empty every pool takes its decoder from the pool's New
// and builds the decoder's string cache, and [allocationsBesidePools] counts
// neither, only the read's own.
//
// Mutation: count a refill, or the string cache: this goes red.
func TestAPoolsChurnIsLeftOutOfAReadsCount(t *testing.T) {
	if !measuredApart(t) {
		return
	}
	in, s := []byte(`"the work so far"`), ""
	read := func() {
		if err := jsonv2.Unmarshal(in, &s); err != nil {
			t.Fatal(err)
		}
	}
	if bytes := allocationsBesidePools(t, read); bytes > 32 {
		t.Errorf("a decode of a short string counts %d bytes beside its pools, want its 16-byte string alone", bytes)
	}
}
