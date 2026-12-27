// Package selfprofile is what this process is busy with and what it waits for, watched for a moment: where in the code
// its processor time and its memory go, which goroutines wait and for what, and what held the locks that others waited
// for. A node's engine answers with its own (ADR-3876). The figures of its machine say that it is slow, and this at
// what.
//
// IT IS GO'S OWN PROFILE, which `go tool pprof` reads, made small enough to read whole: by a person in a terminal, and
// by a model in one answer. A place in the code is a [Path], by the functions that led there. Crewlet's source is
// public, so whoever wants to know more reads on in it.
//
// NEVER A VALUE: names of functions, counts and sizes alone. No argument, no label, and nothing that the process holds.
package selfprofile

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/stacks"
)

// Profile is what a process was busy with, watched for a moment, and what it waited for.
type Profile struct {
	At time.Time `json:"at"`
	// Seconds is how long was watched, until At.
	Seconds float64 `json:"seconds"`

	// Cores is how many processors the process kept busy, and Allowed how many it may at once.
	Cores   float64 `json:"cores"`
	Allowed int     `json:"cores_allowed"`
	// Busy is where in the code they were, the most first, and Elsewhere what the places that aren't listed took
	// together. Collecting is what went into collecting garbage: the three make up Cores.
	Busy       []Busy  `json:"busy"`
	Elsewhere  float64 `json:"elsewhere_cores"`
	Collecting float64 `json:"collecting_cores"`
	// ToRun is how long a goroutine that had something to do waited for a processor, nil where none did.
	ToRun *Waits `json:"waited_to_run,omitempty"`

	Locks      Locks      `json:"locks"`
	Goroutines Goroutines `json:"goroutines"`
	Memory     Memory     `json:"memory"`
}

// Busy is one place in the code, and how many processors were kept busy there.
type Busy struct {
	Cores float64 `json:"cores"`
	Path
}

// Waits is how long some waits took, in milliseconds: half of them this long at most, and 99 of a hundred.
type Waits struct {
	Half float64 `json:"half_ms"`
	P99  float64 `json:"p99_ms"`
}

// Locks is what goroutines waited for locks.
type Locks struct {
	// Waited is how many seconds they did, all of them together, for the locks that were let go meanwhile.
	Waited float64 `json:"waited_seconds"`
	// Held is where the locks that they waited for were let go, the longest waited for first. One that is still held
	// isn't among them: who waits for it is ([Goroutines]).
	Held []Held `json:"held"`
}

// Held is one place in the code that let go of a lock, and how many seconds others had waited for it.
type Held struct {
	Waited float64 `json:"waited_seconds"`
	Path
}

// Goroutines is what the goroutines did as the watch ended.
type Goroutines struct {
	Count int `json:"count"`
	// States is how many were in each state, by the runtime's word for it.
	States map[string]int `json:"states"`
	// Waiting are those that wait at one place for one thing: first those that another one keeps waiting, then the
	// largest others.
	Waiting []Waiting `json:"waiting"`
}

// Waiting is Count goroutines that wait at one place.
type Waiting struct {
	Count int    `json:"count"`
	State string `json:"state"`
	// Minutes is how long the one that has waited longest has, in whole minutes.
	Minutes int `json:"longest_minutes"`
	Path
}

// Memory is what the process holds in Go's own memory. What a library that isn't Go's holds is not in it, as the store's
// engine is not.
type Memory struct {
	// Total is all that Go holds of the machine's, Live what was in use as it last collected, CollectsAt how much that
	// may grow to before it collects again, and Limit what all of it may take, nil where nothing limits it.
	Total      int64  `json:"total_bytes"`
	Live       int64  `json:"live_bytes"`
	CollectsAt int64  `json:"collects_at_bytes"`
	Limit      *int64 `json:"limit_bytes,omitempty"`
	// Collections is how often it did while it was watched, and PerSecond how much was asked for.
	Collections int   `json:"collections"`
	PerSecond   int64 `json:"allocated_bytes_per_second"`
	// Holding is where what is in use was made, the most first.
	Holding []Holding `json:"holding"`
}

// Holding is one place in the code, and how much of what was made there is still in use.
type Holding struct {
	Bytes int64 `json:"bytes"`
	Path
}

// ErrTaken is a process that something else is taking a profile of: Go makes one at a time.
var ErrTaken = errors.New("selfprofile: this process is being profiled already")

// watchedFor is how long the process is watched. It is sampled a hundred times for each second of a processor's, so a
// place that takes a fiftieth of one shows, and whoever asked waits no longer than for a slow page.
const watchedFor = 5 * time.Second

// How many places are listed of each kind. TOGETHER THEY FIT WHAT A MODEL IS GIVEN of one answer (cards.ModelBytes), and
// further down each list stand places that no longer matter.
const (
	busyListed    = 12
	heldListed    = 4
	waitingListed = 12
	holdingListed = 8
)

// Take watches this process and answers what it is busy with. It costs a hundredth of the processors that the process
// keeps busy, and a pause of some milliseconds for a thousand goroutines at its end.
func Take(ctx context.Context) (Profile, error) { return take(ctx, watchedFor) }

func take(ctx context.Context, watched time.Duration) (Profile, error) {
	// EVERY LOCK THAT IS WAITED FOR is told meanwhile, where Go tells none by itself: the one long wait says as much as
	// a thousand short ones, and one in ten would miss it.
	told := runtime.SetMutexProfileFraction(1)
	defer runtime.SetMutexProfileFraction(told)
	const delay, inUse = 1, 3 // Which of its values a lock's sample and an allocation's are summed by.
	heldBefore, err := profiled("mutex", delay)
	if err != nil {
		return Profile{}, err
	}
	before := readFigures()
	var cpu bytes.Buffer
	if err = pprof.StartCPUProfile(&cpu); err != nil {
		return Profile{}, fmt.Errorf("%w: %w", ErrTaken, err)
	}
	began := time.Now()
	err = sleep(ctx, watched)
	took := time.Since(began)
	pprof.StopCPUProfile()
	if err != nil {
		return Profile{}, fmt.Errorf("selfprofile: watching what this process does: %w", err)
	}
	after := readFigures()
	held, err := profiled("mutex", delay)
	if err != nil {
		return Profile{}, err
	}
	out := Profile{At: began.Add(took).UTC(), Seconds: rounded(took.Seconds(), 1), Allowed: runtime.GOMAXPROCS(0),
		ToRun: waitsBetween(before.toRun, after.toRun), Goroutines: goroutinesOf(stacks.Read(string(stacks.Every())))}
	const spent = 1 // Nanoseconds, where its first value is how often it was seen.
	busy, err := samples(cpu.Bytes(), spent)
	if err != nil {
		return Profile{}, err
	}
	out.spend(busy, took)
	out.Locks = locksOf(heldBefore, held)
	holding, err := profiled("heap", inUse)
	if err != nil {
		return Profile{}, err
	}
	out.Memory = memoryOf(before, after, holding, took)
	return out, nil
}

// sleep waits for d, or until ctx is over, which it answers.
func sleep(ctx context.Context, d time.Duration) error {
	over := time.NewTimer(d)
	defer over.Stop()
	select {
	case <-over.C:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// profiled is one of the profiles that Go keeps of this process all the time, as it is now.
func profiled(name string, value int) ([]sample, error) {
	var raw bytes.Buffer
	if err := pprof.Lookup(name).WriteTo(&raw, 0); err != nil {
		return nil, fmt.Errorf("selfprofile: reading Go's %s profile: %w", name, err)
	}
	return samples(raw.Bytes(), value)
}

// collectors are the functions of Go's collector that everything it does runs in: its workers, its sweep, and the part
// that a goroutine does itself as it asks for memory.
var collectors = []string{"runtime.gcBgMarkWorker", "runtime.gcAssistAlloc", "runtime.bgsweep", "runtime.bgscavenge",
	"runtime.gcStart", "runtime.gcMarkDone", "runtime.deductSweepCredit", "runtime.wbBufFlush"}

// spend sets where the processors were, by what all says of the time watched.
func (p *Profile) spend(all []sample, watched time.Duration) {
	cores := func(nanoseconds int64) float64 { return float64(nanoseconds) / float64(watched) }
	var total, collecting int64
	busy := make([]sample, 0, len(all))
	for _, s := range all {
		total += s.value
		if slices.ContainsFunc(s.functions, func(f string) bool { return slices.Contains(collectors, f) }) {
			collecting += s.value
			continue
		}
		busy = append(busy, s)
	}
	most, others := byPath(busy).most(busyListed)
	p.Cores, p.Collecting, p.Elsewhere = rounded(cores(total), 2), rounded(cores(collecting), 2), rounded(cores(others), 2)
	p.Busy = make([]Busy, 0, len(most))
	for _, m := range most {
		p.Busy = append(p.Busy, Busy{Cores: rounded(cores(m.value), 3), Path: m.path})
	}
}

// locksOf is what was waited for locks between two readings of the profile that Go keeps of them. ALL OF IT IS BY THAT ONE
// PROFILE: the runtime's own count of such waits is of one in eight.
func locksOf(before, after []sample) Locks {
	held := byPath(after)
	for key, was := range byPath(before) {
		if now, is := held[key]; is {
			now.value -= was.value
			held[key] = now
		}
	}
	seconds := func(nanoseconds int64) float64 { return rounded(time.Duration(nanoseconds).Seconds(), 3) }
	out := Locks{Held: []Held{}}
	most, all := held.most(heldListed)
	for _, m := range most {
		all += m.value
		// Go's runtime waits for locks of its own all the time, some microseconds each.
		if waited := seconds(m.value); waited > 0 {
			out.Held = append(out.Held, Held{Waited: waited, Path: m.path})
		}
	}
	out.Waited = seconds(all)
	return out
}

// keptWaiting are the states of a goroutine that another one keeps waiting: until it lets go of a lock, or takes what
// this one has for it. [longCall] is one more.
var keptWaiting = []string{"sync.Mutex.Lock", "sync.RWMutex.Lock", "sync.RWMutex.RLock", "semacquire", "chan send"}

// longCall is how long a goroutine has been in a call out of Go, to the system or to a library, for that to be told as
// one that is kept waiting: the least that the runtime tells.
const longCall = time.Minute

// goroutinesOf counts the goroutines that all has the stacks of.
func goroutinesOf(all []stacks.Stack) Goroutines {
	out := Goroutines{Count: len(all), States: map[string]int{}}
	groups := map[string]*Waiting{}
	kept := map[*Waiting]bool{}
	for _, s := range all {
		out.States[s.State]++
		if s.State == stacks.Running {
			continue // This one, and what the profile has where it was.
		}
		path := pathOf(s.Functions)
		key := s.State + "\x00" + path.key()
		g := groups[key]
		if g == nil {
			g = &Waiting{State: s.State, Path: path}
			groups[key] = g
		}
		g.Count++
		g.Minutes = max(g.Minutes, int(s.Waited/time.Minute))
		if slices.Contains(keptWaiting, s.State) || s.State == "syscall" && s.Waited >= longCall {
			kept[g] = true
		}
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	first := func(g *Waiting) int {
		if kept[g] {
			return 0
		}
		return 1
	}
	slices.SortFunc(keys, func(a, b string) int {
		x, y := groups[a], groups[b]
		return cmp.Or(cmp.Compare(first(x), first(y)), cmp.Compare(y.Count, x.Count), strings.Compare(a, b))
	})
	out.Waiting = make([]Waiting, 0, waitingListed)
	for _, key := range keys[:min(len(keys), waitingListed)] {
		out.Waiting = append(out.Waiting, *groups[key])
	}
	return out
}

// figures is what Go counts of itself.
type figures struct {
	toRun                                *metrics.Float64Histogram
	total, live, goal, limit, asked, ran uint64
}

func readFigures() figures {
	const toRun, mapped, released, live, goal, limit, asked, ran = 0, 1, 2, 3, 4, 5, 6, 7
	all := []metrics.Sample{
		toRun:    {Name: "/sched/latencies:seconds"},
		mapped:   {Name: "/memory/classes/total:bytes"},
		released: {Name: "/memory/classes/heap/released:bytes"},
		live:     {Name: "/gc/heap/live:bytes"},
		goal:     {Name: "/gc/heap/goal:bytes"},
		limit:    {Name: "/gc/gomemlimit:bytes"},
		asked:    {Name: "/gc/heap/allocs:bytes"},
		ran:      {Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(all)
	return figures{toRun: all[toRun].Value.Float64Histogram(),
		total: all[mapped].Value.Uint64() - all[released].Value.Uint64(), live: all[live].Value.Uint64(),
		goal: all[goal].Value.Uint64(), limit: all[limit].Value.Uint64(), asked: all[asked].Value.Uint64(),
		ran: all[ran].Value.Uint64()}
}

// waitsBetween is how long the waits took that a histogram counted between two readings of it.
func waitsBetween(before, after *metrics.Float64Histogram) *Waits {
	counts, total := make([]uint64, len(after.Counts)), uint64(0)
	for i, n := range after.Counts {
		counts[i] = n - before.Counts[i]
		total += counts[i]
	}
	if total == 0 {
		return nil
	}
	// most is how long the shortest of share took at most: the upper end of the bucket that the last of them is in, or
	// the lower one of the last bucket, which has no other.
	most := func(share float64) float64 {
		wanted, seen := uint64(math.Ceil(share*float64(total))), uint64(0)
		for i, n := range counts {
			if seen += n; seen < wanted {
				continue
			}
			end := after.Buckets[i+1]
			if math.IsInf(end, 1) {
				end = after.Buckets[i]
			}
			return rounded(1000*end, 3)
		}
		return 0
	}
	return &Waits{Half: most(0.5), P99: most(0.99)}
}

// memoryOf is what the process holds, by Go's own count and by where what is in use was made.
func memoryOf(before, after figures, holding []sample, watched time.Duration) Memory {
	out := Memory{Total: size(after.total), Live: size(after.live), CollectsAt: size(after.goal),
		Collections: int(after.ran - before.ran), //nolint:gosec // how often in a few seconds
		PerSecond:   int64(float64(after.asked-before.asked) / watched.Seconds())}
	if after.limit < math.MaxInt64 { // What the runtime says for none.
		out.Limit = new(size(after.limit))
	}
	most, _ := byPath(holding).most(holdingListed)
	out.Holding = make([]Holding, 0, len(most))
	for _, m := range most {
		out.Holding = append(out.Holding, Holding{Bytes: m.value, Path: m.path})
	}
	return out
}

func size(n uint64) int64 { return int64(min(n, math.MaxInt64)) } //nolint:gosec // bounded in the same breath

// rounded is v to so many digits after the point.
func rounded(v float64, digits int) float64 {
	to := math.Pow10(digits)
	return math.Round(v*to) / to
}
