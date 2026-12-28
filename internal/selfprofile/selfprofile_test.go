package selfprofile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/stacks"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// Go takes one profile of a process at a time, so no case that takes one runs beside another.

// whileWatched takes a profile while busy runs, over and over, until it is taken.
func whileWatched(t *testing.T, watched time.Duration, busy func()) Profile {
	t.Helper()
	ctx, over := context.WithCancel(t.Context())
	var works sync.WaitGroup
	works.Go(func() {
		for ctx.Err() == nil {
			busy()
		}
	})
	defer works.Wait()
	defer over()
	p, err := take(t.Context(), watched)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// placeAt is the first of all whose innermost function is named so.
func placeAt[A any](all []A, path func(A) Path, name string) (A, bool) {
	at := slices.IndexFunc(all, func(a A) bool {
		f := path(a).Functions
		return len(f) > 0 && f[len(f)-1] == name
	})
	if at < 0 {
		var none A
		return none, false
	}
	return all[at], true
}

// WHERE THE PROCESSORS WERE is said by the function of Crewlet's that kept them busy and what it called, and what
// collecting garbage took is said apart from it.
//
// Mutations: sum how often a place was seen for how long; count what the collector did as a place's; divide by no time.
func TestWhereTheProcessorsWereIsSaid(t *testing.T) {
	block := make([]byte, 1<<20)
	p := whileWatched(t, time.Second, func() { hashes(block); allocates() })
	hashed, is := placeAt(p.Busy, func(b Busy) Path { return b.Path }, "selfprofile.hashes")
	// A place that is listed was seen once at least, and Go counts a hundredth of a second for each time. How often
	// this one is seen is the machine's load to say.
	once := 0.01 / p.Seconds
	if !is || hashed.In != "crypto/sha256.Sum256" || hashed.Of != "" || hashed.Cores < once/2 {
		t.Errorf("a process that hashes is busy with %+v", p.Busy)
	}
	listed := p.Elsewhere + p.Collecting
	for _, b := range p.Busy {
		listed += b.Cores
	}
	// One goroutine works, and the collector beside it on as many processors as it may have.
	if p.Cores < hashed.Cores || p.Cores > float64(runtime.GOMAXPROCS(0)) || math.Abs(p.Cores-listed) > 0.05 {
		t.Errorf("of %v processors %v are told of", p.Cores, listed)
	}
	if p.Collecting <= 0 || p.Memory.Collections == 0 || p.Memory.PerSecond < 1<<20 {
		t.Errorf("a process that makes garbage collected it on %v processors, %d times, and asked for %d bytes a second",
			p.Collecting, p.Memory.Collections, p.Memory.PerSecond)
	}
	if slices.ContainsFunc(p.Busy, func(b Busy) bool { return slices.Contains(b.Functions, "gcBgMarkWorker") }) {
		t.Errorf("the collector is among what the process was busy with: %+v", p.Busy)
	}
	if p.Seconds < 1 || p.Allowed != runtime.GOMAXPROCS(0) || p.At.IsZero() {
		t.Errorf("watched for %v s until %v, on %d processors", p.Seconds, p.At, p.Allowed)
	}
}

//go:noinline
func hashes(block []byte) { sha256.Sum256(block) }

var garbage [][]byte

//go:noinline
func allocates() {
	garbage = make([][]byte, 0, 256)
	for range 256 {
		garbage = append(garbage, make([]byte, 16<<10))
	}
}

// WHO IS KEPT WAITING IS SAID FIRST, with where and by what, and so is who let go of what others waited for. After that
// Go tells of no lock again, as before.
//
// Mutations: list the largest groups first, whatever they wait for; leave out what was told of locks before; go on
// telling of them; name who waited as who held.
func TestWhoIsKeptWaitingAndByWhom(t *testing.T) {
	var held, passed sync.Mutex
	var waits sync.WaitGroup
	held.Lock()
	for range 3 {
		waits.Go(func() { waitsForIt(&held) })
	}
	idle := make(chan struct{})
	for range 40 {
		waits.Go(func() { <-idle })
	}
	defer waits.Wait()
	defer close(idle)
	defer held.Unlock()

	watched, over := context.WithCancel(t.Context())
	waits.Go(func() {
		until := func(is func() bool) {
			for !is() && watched.Err() == nil {
				runtime.Gosched()
			}
		}
		until(func() bool { return runtime.SetMutexProfileFraction(-1) != 0 })
		passed.Lock()
		waits.Go(func() { waitsForIt(&passed) })
		until(func() bool { return waiting("sync.Mutex.Lock", "selfprofile.waitsForIt") == 4 })
		time.Sleep(20 * time.Millisecond) //fixedwait:simulated the work that this one holds the lock for
		letsGo(&passed)
	})
	p, err := take(t.Context(), 2*time.Second)
	over()
	if err != nil {
		t.Fatal(err)
	}
	if first := p.Goroutines.Waiting[0]; first.Count != 3 || first.State != "sync.Mutex.Lock" ||
		!slices.Contains(first.Functions, "selfprofile.waitsForIt") || first.In != "sync.(*Mutex).Lock" {
		t.Errorf("the first that waits is %+v of %+v", first, p.Goroutines)
	}
	if p.Goroutines.States["chan receive"] < 40 || p.Goroutines.Count < 43 {
		t.Errorf("of %d goroutines the states are %v", p.Goroutines.Count, p.Goroutines.States)
	}
	by, is := placeAt(p.Locks.Held, func(h Held) Path { return h.Path }, "selfprofile.letsGo")
	if !is || by.In != "sync.(*Mutex).Unlock" || by.Waited < 0.02 || p.Locks.Waited < by.Waited {
		t.Errorf("what others waited for was let go at %+v", p.Locks.Held)
	}
	if told := runtime.SetMutexProfileFraction(-1); told != 0 {
		t.Errorf("Go goes on telling of one lock in %d", told)
	}
}

//go:noinline
func waitsForIt(lock *sync.Mutex) {
	lock.Lock()
	defer lock.Unlock()
}

//go:noinline
func letsGo(lock *sync.Mutex) { lock.Unlock() }

// waiting is how many goroutines wait so in the function named.
func waiting(state, name string) int {
	n := 0
	for _, s := range stacks.Read(string(stacks.Every())) {
		if s.State == state && slices.Contains(pathOf(s.Functions).Functions, name) {
			n++
		}
	}
	return n
}

// A CALL OUT OF GO THAT LASTS is one that is kept waiting, as a query is that never ends, and one that has just begun is
// what every goroutine does that reads a file.
//
// Mutations: tell every such call; tell none.
func TestACallThatLastsIsKeptWaiting(t *testing.T) {
	t.Parallel()
	in := func(name, state string, waited time.Duration) stacks.Stack {
		return stacks.Stack{State: state, Waited: waited, Functions: []string{own + name}}
	}
	g := goroutinesOf([]stacks.Stack{in("a.reads", "syscall", 0), in("a.reads", "syscall", 0), in("a.idle", "select", time.Hour),
		in("a.idle", "select", 0), in("a.asks", "syscall", 7*time.Minute), {State: stacks.Running}})
	if len(g.Waiting) != 3 || g.Waiting[0].Functions[0] != "a.asks" || g.Waiting[0].Minutes != 7 || g.Waiting[1].Functions[0] != "a.idle" ||
		g.Waiting[1].Minutes != 60 || g.Count != 6 {
		t.Errorf("who waits is %+v", g)
	}
}

// WHERE THE MEMORY THAT IS IN USE WAS MADE is said, none that was let go, and what the process may take.
//
// Mutations: sum what was ever made; say the runtime's word for no limit as one.
func TestWhereTheMemoryWasMadeIsSaid(t *testing.T) {
	kept := keeps(64 << 20)
	_ = keeps(64 << 20) // As much again, which nobody holds.
	runtime.GC()        // What the profile says is as of the last two.
	runtime.GC()
	p, err := take(t.Context(), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	made, is := placeAt(p.Memory.Holding, func(h Holding) Path { return h.Path }, "selfprofile.keeps")
	if !is || made.Bytes < 60<<20 || made.Bytes > 80<<20 || p.Memory.Live < made.Bytes || p.Memory.Total < p.Memory.Live ||
		p.Memory.CollectsAt < p.Memory.Live || p.Memory.Limit != nil {
		t.Errorf("a process that keeps 64 MiB holds %+v", p.Memory)
	}
	runtime.KeepAlive(kept)
}

//go:noinline
func keeps(size int) []byte { return make([]byte, size) }

// THE STORE'S OWN ENGINE IS SEEN AT WORK, though it isn't Go's: what it takes is where Crewlet called it. And it reads and
// writes on beside the watch, whose signals its threads get too.
//
// Mutation: say Go's functions alone.
func TestTheStoreIsSeenAtWork(t *testing.T) {
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	defer func() { _ = db.Close() }()
	var failed error
	p := whileWatched(t, time.Second, func() {
		err := db.SetUsageWatermark(t.Context(), time.Now())
		if _, unread := db.AppliedMigrations(t.Context()); err != nil || unread != nil {
			failed = errors.Join(err, unread)
		}
	})
	if failed != nil {
		t.Errorf("the store beside a watch: %v", failed)
	}
	if !slices.ContainsFunc(p.Busy, func(b Busy) bool {
		return strings.HasPrefix(b.In, "turso.tech/database/tursogo.") &&
			slices.ContainsFunc(b.Functions, func(f string) bool { return strings.HasPrefix(f, "store.(*DB).") })
	}) {
		t.Errorf("a process that reads its store is busy with %+v", p.Busy)
	}
}

// ONE PROFILE AT A TIME, which Go says of itself: somebody else's is told, and is left as it is. One that nobody waits for
// any more is given up, and the next is taken.
//
// Mutation: say another failure.
func TestAProcessIsWatchedOnceAtATime(t *testing.T) {
	if err := pprof.StartCPUProfile(io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := take(t.Context(), time.Millisecond); !errors.Is(err, ErrTaken) {
		t.Errorf("beside another's profile: %v", err)
	}
	pprof.StopCPUProfile()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := take(gone, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Errorf("asked by somebody who has gone: %v", err)
	}
	if told := runtime.SetMutexProfileFraction(-1); told != 0 {
		t.Errorf("Go goes on telling of one lock in %d", told)
	}
	if _, err := take(t.Context(), time.Millisecond); err != nil {
		t.Errorf("after one that was given up: %v", err)
	}
}

// A WATCH ENDS WITH WHO ASKED FOR IT, and doesn't keep the one profile there is from the next for all of its time.
//
// Mutation: go on to the watch's end.
func TestAWatchEndsWithWhoAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		if err := sleep(t.Context(), time.Minute); err != nil || time.Since(began) != time.Minute {
			t.Errorf("a watch of a minute took %s: %v", time.Since(began), err)
		}
		gone, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		began = time.Now()
		if err := sleep(gone, time.Minute); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
			t.Errorf("one asked for by somebody who waits a second took %s: %v", time.Since(began), err)
		}
	})
}

// HOW LONG IT TOOK TO GET A PROCESSOR is said of the waits meanwhile alone, by the end of the bucket that each is in.
//
// Mutations: count those from before; say where a bucket begins; say the last bucket's end, which is none.
func TestTheWaitsOfTheTimeWatchedAreSaid(t *testing.T) {
	t.Parallel()
	buckets := []float64{0, 0.001, 0.01, 0.1, math.Inf(1)}
	at := func(counts ...uint64) *metrics.Float64Histogram {
		return &metrics.Float64Histogram{Counts: counts, Buckets: buckets}
	}
	for name, c := range map[string]struct {
		after *metrics.Float64Histogram
		want  *Waits
	}{
		"none meanwhile":     {at(9000, 5, 0, 1), nil},
		"short ones":         {at(9200, 5, 0, 1), &Waits{Half: 1, P99: 1}},
		"one in fifty long":  {at(9098, 5, 2, 1), &Waits{Half: 1, P99: 100}},
		"one in a thousand":  {at(9999, 5, 1, 1), &Waits{Half: 1, P99: 1}},
		"past every bucket":  {at(9000, 5, 0, 2), &Waits{Half: 100, P99: 100}},
		"most of them long":  {at(9040, 65, 0, 1), &Waits{Half: 10, P99: 10}},
		"half of them short": {at(9050, 55, 0, 1), &Waits{Half: 1, P99: 10}},
	} {
		got := waitsBetween(at(9000, 5, 0, 1), c.after)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// WHAT LOCKS COST IS OF THE TIME WATCHED, since Go counts from its beginning, and all of it is by the profile that the
// places are of. Those that cost most are listed, and none of less than a thousandth of a second: Go's own runtime has
// such locks all the time.
//
// Mutation: count what was waited for before the watch; sum only what is listed; or list what rounds to nothing.
func TestWhatLocksCostIsOfTheTimeWatched(t *testing.T) {
	t.Parallel()
	at := func(place string, waited time.Duration) sample {
		return sample{functions: []string{own + place}, value: int64(waited)}
	}
	before := []sample{at("a.done", 9*time.Second), at("a.busy", 2*time.Second)}
	after := []sample{at("a.done", 9*time.Second), at("a.busy", 5*time.Second), at("a.new", 40*time.Millisecond),
		at("a.short", 300*time.Microsecond)}
	got := locksOf(before, after)
	if len(got.Held) != 2 || got.Held[0].Waited != 3 || got.Held[0].Functions[0] != "a.busy" || got.Held[1].Waited != 0.04 ||
		got.Waited != 3.04 {
		t.Errorf("what locks cost is %+v", got)
	}
	for i := range heldListed + 1 {
		after = append(after, at(fmt.Sprintf("b.lock%d", i), time.Second))
	}
	if got := locksOf(before, after); len(got.Held) != heldListed || got.Held[0].Waited != 3 || got.Waited != 3.04+heldListed+1 {
		t.Errorf("of more places than are listed, what locks cost is %+v", got)
	}
}

// A MODEL IS GIVEN THE WHOLE OF ONE, however long its lists are and with names as long as any there are.
//
// Mutation: list twice as many places of a kind.
func TestAProfileFitsWhatAModelIsGiven(t *testing.T) {
	t.Parallel()
	path := Path{In: strings.Repeat("i", 48)}
	for range maxFunctions + 1 {
		path.Functions = append(path.Functions, strings.Repeat("f", 40))
	}
	p := Profile{Busy: slices.Repeat([]Busy{{Cores: 0.123, Path: path}}, busyListed),
		Locks: Locks{Held: slices.Repeat([]Held{{Waited: 0.123, Path: path}}, heldListed)},
		Goroutines: Goroutines{States: map[string]int{}, Waiting: slices.Repeat([]Waiting{{Count: 1234, State: "sync.RWMutex.RLock", Minutes: 123,
			Path: path}}, waitingListed)},
		Memory: Memory{Holding: slices.Repeat([]Holding{{Bytes: 123456789, Path: path}}, holdingListed)}}
	for i := range 20 {
		p.Goroutines.States[strings.Repeat("s", i+1)] = 1234
	}
	said, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(said) > cards.ModelBytes {
		t.Errorf("one takes %d bytes, and a model is given %d", len(said), cards.ModelBytes)
	}
}

// A PROFILE THAT ISN'T WHOLE IS REFUSED, wherever it ends, and says so.
//
// Mutations: read on past the end; take what there is.
func TestAProfileThatIsCutIsRefused(t *testing.T) {
	t.Parallel()
	var whole bytes.Buffer
	if err := pprof.Lookup("heap").WriteTo(&whole, 0); err != nil {
		t.Fatal(err)
	}
	if all, err := samples(whole.Bytes(), 3); err != nil || len(all) == 0 {
		t.Fatalf("a whole one is read as %d stacks: %v", len(all), err)
	}
	if _, err := samples(whole.Bytes(), 4); err == nil {
		t.Error("a value that no stack has is read")
	}
	if _, err := samples(whole.Bytes()[:whole.Len()/2], 3); err == nil {
		t.Error("the half of one is read")
	}
	for name, raw := range map[string][]byte{"a key": {0x80}, "a number": {0x08, 0x80}, "a length": {0x12, 0x05, 0x01}, "another kind": {0x0d, 1, 2, 3, 4}} {
		if err := fieldsOf(raw, func(uint64, uint64, []byte) error { return nil }); err == nil {
			t.Errorf("a message that ends within %s is read", name)
		}
	}
	if _, err := numbers(nil, 0, []byte{0x01, 0x80}); err == nil {
		t.Error("numbers that end within one are read")
	}
}
