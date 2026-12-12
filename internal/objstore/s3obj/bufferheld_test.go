package s3obj_test

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// THE NODE'S PUTS HOLD AT MOST THE ENGINE'S BUFFERS, its reach's part of
// s3obj.BufferBytes, the figure its memory lines count, however many run at
// once: large uploads past the spares, unknown-length puts ending inside their
// first part, small puts past a part's worth and one-byte puts by the hundred,
// at the production part size. Only the puts' bytes are weighed: the child's
// heap after a forced collection, its load already made, is taken off every
// cycle's, and the bucket is this process's.
//
// Mutations, each red: take a first buffer without the budget; give its share
// back before the buffer is dropped; allocate a whole part for a small put of a
// known size; allocate a spare's buffer while one is kept; give a first back as
// a spare; leave the spares out of the figure.
func TestTheNodesPutsHoldAtMostItsBuffers(t *testing.T) {
	high, miss, most := bufferHeld(t)
	t.Logf("the puts held %d KiB, %d KiB more unseen at most, of %d KiB (%d parts at once)", high>>10,
		miss>>10, int64(s3obj.EngineBufferBytes)>>10, most)
	if most <= s3obj.PartsInFlight {
		t.Fatalf("the puts had %d parts at the bucket at once: the case ran nothing at once", most)
	}
	// WHAT A GC STEP HIDES IS LOGGED, NOT ADDED: a figure exactly right would
	// fail by it, and every mutation above adds a part or more, far past it.
	// A put waiting its turn holds its place in the queue, its caller's.
	if most := int64(s3obj.EngineBufferBytes + heldPuts*heldWaitingBytes); high > most {
		t.Errorf("the puts held %d bytes, past the %d the engine's reach counts and their places in the queue, %d",
			high, int64(s3obj.EngineBufferBytes), most)
	}
}

// The case's load: heldLarge uploads of heldLargeParts parts whose bodies say
// nothing of their length, two more than the budget holds first parts of and
// each wanting more spares than its share, beside heldUnknown puts of
// heldUnknownBytes whose bodies say nothing either, each holding a whole part
// for one it does not fill, heldSmall puts of heldSmallBytes whose bodies say
// it, more than one part's worth, and heldTiny of one byte, whose requests
// are all they hold.
// heldBucketLatency holds every request, so they overlap. The stand-in bucket
// keeps every byte, so no more than that.
const (
	heldLarge        = s3obj.FirstPartsAtOnce + 2
	heldLargeParts   = s3obj.PartsInFlight
	heldUnknown      = s3obj.FirstPartsAtOnce
	heldUnknownBytes = 1 << 20
	heldSmall        = 64
	heldSmallBytes   = 256 << 10
	heldTiny         = 512
	heldPuts         = heldLarge + heldUnknown + heldSmall + heldTiny
	// heldWaitingBytes is a waiting put's place in the queue: the semaphore's
	// waiter, its channel and its list element, in their size classes.
	heldWaitingBytes  = 256
	heldBucketLatency = 2 * time.Second
)

// The child's switches, its mark on stdout, its GC percent (the finest a step
// of growth between two marks can be) and its own hang detector, well past a
// run under -race on a two-core slot.
const (
	heldChild        = "CREWLET_TEST_S3_BUFFER_HELD_CHILD"
	heldURL          = "CREWLET_TEST_S3_BUFFER_HELD_URL"
	heldMark         = "s3-buffer-held:"
	heldCycleMark    = "s3-buffer-held-cycle:"
	heldGOGC         = 1
	heldCyclesRead   = 1 << 16
	heldChildTimeout = 15 * time.Minute
)

// heldTraceLive is a GC trace line's cycle and live heap after its mark, in MiB.
var heldTraceLive = regexp.MustCompile(`^gc (\d+) @.*, \d+->\d+->(\d+) MB, `)

// bufferHeld runs the case again in a child of this binary, which runs the
// load there ([heldLoad]) against a stand-in bucket kept here, and answers the
// most it held past its heap before, what one GC step can hide, and the most
// parts the bucket had at once.
func bufferHeld(t *testing.T) (high, miss, most int64) {
	if os.Getenv(heldChild) != "" {
		heldLoad(t)
		t.SkipNow()
	}
	t.Parallel()
	// OVER TLS, as a node reaches its bucket: a connection's TLS state is
	// part of what a request holds.
	srv := s3fake.StartTLS(t, "files")
	srv.Latency = heldBucketLatency
	// ONE REQUEST FROM THIS PROCESS orders the latency's write before the
	// bucket's reads of it: the race detector sees no order through a child.
	if resp, err := srv.Client().Head(srv.URL + "/" + srv.Bucket()); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v",
		"-test.timeout="+heldChildTimeout.String())
	cmd.Env = append(os.Environ(), heldChild+"=1", heldURL+"="+srv.URL,
		"AWS_CA_BUNDLE="+trustBundle(t, srv),
		"GODEBUG="+strings.TrimPrefix(os.Getenv("GODEBUG")+",gcstoptheworld=1,gctrace=1", ","))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Run(); err != nil || !strings.Contains(stdout.String(), heldMark) {
		var said []string
		for line := range strings.Lines(stderr.String()) {
			if !heldTraceLive.MatchString(line) {
				said = append(said, line)
			}
		}
		t.Fatalf("the child measuring the puts did not finish (%v):\n%s\n%s", err, stdout.String(),
			strings.Join(said, ""))
	}
	before, high := heldHigh(t, stdout.String(), stderr.String())
	// THE MISS: between two marks the heap grows by at most heldGOGC percent
	// of what the last one found, at most the heap before and the figure on it.
	return high, (before + s3obj.EngineBufferBytes) * heldGOGC / 100, srv.MostPartsAtOnce()
}

// heldHigh reads the child's marks off its stdout and each GC cycle's live
// heap: to the byte where the child read it after the cycle ([heldWatch]),
// else off its trace on stderr. It answers the live heap before the load, and
// the most any cycle between its marks found past it.
func heldHigh(t *testing.T, stdout, stderr string) (before, high int64) {
	t.Helper()
	live, exact := map[int64]int64{}, map[int64]int64{}
	for line := range strings.Lines(stdout) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), heldCycleMark+" "); ok {
			var cycle, bytes int64
			if _, err := fmt.Sscanf(rest, "%d %d", &cycle, &bytes); err != nil {
				t.Fatalf("the child's cycle mark %q: %v", rest, err)
			}
			exact[cycle] = bytes
		}
	}
	for line := range strings.Lines(stderr) {
		if m := heldTraceLive.FindStringSubmatch(line); m != nil {
			cycle, cycleErr := strconv.ParseInt(m[1], 10, 64)
			mib, mibErr := strconv.ParseInt(m[2], 10, 64)
			if cycleErr != nil || mibErr != nil {
				t.Fatalf("the child's GC trace line %q", line)
			}
			live[cycle] = mib
		}
	}
	var marks []string
	for line := range strings.Lines(stdout) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), heldMark+" "); ok {
			marks = append(marks, rest)
		}
	}
	var from, to int64
	if len(marks) != 2 {
		t.Fatalf("the child marked %d lines, want two:\n%s", len(marks), stdout)
	}
	if _, err := fmt.Sscanf(marks[0], "%d %d", &before, &from); err != nil {
		t.Fatalf("the child's mark %q: %v", marks[0], err)
	}
	if _, err := fmt.Sscanf(marks[1], "%d", &to); err != nil {
		t.Fatalf("the child's mark %q: %v", marks[1], err)
	}
	read := 0
	for c := from + 1; c <= to; c++ {
		if bytes, ok := exact[c]; ok {
			high, read = max(high, bytes-before), read+1
			continue
		}
		mib, traced := live[c]
		if !traced {
			t.Fatalf("the child's GC trace has no line for cycle %d", c)
		}
		// THE TRACE'S MIB ARE CUT DOWN, and read so: under by less than a
		// MiB, where every mutation adds a part or more.
		high = max(high, mib<<20-before)
	}
	t.Logf("of the %d cycles the load ran, %d read to the byte, %d off the trace", to-from, read,
		to-from-int64(read))
	return before, high
}

// heldLoad runs the load in the child against the bucket the parent keeps,
// marking on stdout, apart from the GC trace on stderr, the live heap before
// it and the GC cycles it began and ended after.
func heldLoad(t *testing.T) {
	for _, want := range []string{"gcstoptheworld=1", "gctrace=1"} {
		if !strings.Contains(os.Getenv("GODEBUG"), want) {
			t.Fatalf("the child measures only under GODEBUG naming %s, which its env does not", want)
		}
	}
	b, err := s3obj.Open(t.Context(), s3obj.Config{Endpoint: os.Getenv(heldURL), Region: "us-east-1",
		Bucket: "files", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"})
	if err != nil {
		t.Fatal(err)
	}
	// ON THE BACKEND'S OWN CLONED TRANSPORTS, capped, whose connections the
	// figure counts: never a shared one the case's process happened to hold.
	if _, _, err := s3obj.Transports(b); err != nil {
		t.Fatal(err)
	}
	// THE LOAD'S OWN BYTES ARE MADE BEFORE THE MARK: its names, its bodies,
	// its goroutines, waiting to start, and the room the cycles are read
	// into, so what is measured is the puts'.
	var puts []func() error
	for i := range heldLarge {
		name, body := fmt.Sprintf("large-%d", i), io.LimitReader(&heldBody{}, heldLargeParts*s3obj.PartBytes)
		puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
	}
	for i := range heldUnknown {
		name, body := fmt.Sprintf("unknown-%d", i), io.LimitReader(&heldBody{}, heldUnknownBytes)
		puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
	}
	for i := range heldSmall + heldTiny {
		name, body := fmt.Sprintf("small-%d", i), &heldSized{left: heldSmallBytes}
		if i >= heldSmall {
			body.left = 1
		}
		puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
	}
	errs := make(chan error, len(puts))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, put := range puts {
		wg.Go(func() {
			<-start
			errs <- put()
		})
	}
	cycles := make([][2]uint64, 0, heldCyclesRead)
	var mu sync.Mutex
	var stop atomic.Bool
	defer debug.SetGCPercent(debug.SetGCPercent(heldGOGC))
	runtime.GC()
	before := heldLiveNow()
	fmt.Printf("%s %d %d\n", heldMark, before, heldCycles())
	heldWatch(&stop, func(cycle, live uint64) {
		mu.Lock()
		defer mu.Unlock()
		if len(cycles) < cap(cycles) {
			cycles = append(cycles, [2]uint64{cycle, live})
		}
	})
	close(start)
	wg.Wait()
	fmt.Printf("%s %d\n", heldMark, heldCycles())
	stop.Store(true)
	mu.Lock()
	defer mu.Unlock()
	for _, c := range cycles {
		fmt.Printf("%s %d %d\n", heldCycleMark, c[0], c[1])
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// heldBody is a body that says nothing of its length: random bytes made as
// they are read, so the body holds none of them.
type heldBody struct{}

func (heldBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(rand.Uint32())
	}
	return len(p), nil
}

// heldSized is a body that says its length, left, as a bytes.Reader does,
// made as it is read.
type heldSized struct{ left int }

func (s *heldSized) Len() int { return s.left }

func (s *heldSized) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	n, _ := heldBody{}.Read(p[:min(len(p), s.left)])
	s.left -= n
	return n, nil
}

// heldWatch calls seen with each GC cycle's number and the live heap it
// found, to the byte, from a finalizer armed again after every cycle until
// stop: a cycle that ends before the last one's finalizer has run is read
// off the trace instead.
func heldWatch(stop *atomic.Bool, seen func(cycle, live uint64)) {
	sentinel := new(heldSentinel)
	runtime.SetFinalizer(sentinel, func(*heldSentinel) {
		s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)
		seen(s[0].Value.Uint64(), s[1].Value.Uint64())
		if !stop.Load() {
			heldWatch(stop, seen)
		}
	})
}

// heldSentinel holds a pointer, so the allocator never packs it beside
// another object whose life would delay its finalizer.
type heldSentinel struct{ _ *heldSentinel }

// heldCycles is how many GC cycles this process has completed.
func heldCycles() uint64 {
	s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// heldLiveNow is the live heap after a forced collection.
func heldLiveNow() int64 {
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64())
}
