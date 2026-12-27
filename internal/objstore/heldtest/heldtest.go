// Package heldtest measures the most a load holds in a node's heap, for the
// object store's figures (each backend's BufferBytes): a case runs its load
// again in a child of its own test binary, under a GC trace, every collection
// stopping the world and a GC percent of one, and the parent reads off the
// child the most any collection between its two marks found live past the
// heap before them.
//
// A CHILD, NOT THE CASE'S OWN PROCESS: the parent's other cases, its test
// framework and whatever stands in for the store (a bucket, a broker) would
// grow the heap the load is weighed in. The child holds the load and what it
// reads through, nothing else.
//
// TO THE BYTE WHERE IT CAN BE: a finalizer armed again after every collection
// reads the live heap the collection found ([watch]); a collection that ends
// before the last one's finalizer has run is read off the trace, in MiB cut
// down, under by less than one, where every mutation the figures' cases name
// adds more.
//
// ONE PROCESSOR FOR THE CHILD, every one for the parent: Go's collector looks
// whether an object is marked and marks it in two steps (runtime.greyobject,
// Go 1.27.5), so two mark workers that reach one live buffer at once both count
// it, and the live heap reads a whole part too high. It can go once Go counts
// an object once (TestALiveBufferIsCountedOnce). With one processor
// runtime.GC does not return while another goroutine goes on allocating
// (golang/go#83574), so a child calls it only with nothing else running.
//
// THE SERVED LOAD IS ONE FOR EVERY BACKEND ([Serving]): a download for each
// of the node's served reads (objstore.ServedReads), each to a client reading
// slowly, served as the artifact origin streams a file it gzips, in the
// node's gzip slots and plain past them.
//
// A FIGURE IS HELD BY ONE READING, never the difference of two: two loads'
// live heaps, each read in a child of its own, move apart by more than a
// compressor's share between runs (the plain load alone by 4 MB on a busy
// two-core slot), so the gzip share is held by a load of the slots' downloads
// alone, against their own figure ([ServedWithin]).
package heldtest

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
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

	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/objstore"
)

// The child's switch, its marks on stdout, its GC percent (the finest a step
// of growth between two marks can be) and its own hang detector, well past a
// run under -race on a two-core slot.
const (
	childEnv     = "CREWLET_TEST_HELD_CHILD"
	mark         = "objstore-held:"
	cycleMark    = "objstore-held-cycle:"
	gogc         = 1
	cyclesRead   = 1 << 16
	childTimeout = 15 * time.Minute
)

// traceLive is a GC trace line's cycle and live heap after its mark, in MiB.
var traceLive = regexp.MustCompile(`^gc (\d+) @.*, \d+->\d+->(\d+) MB, `)

// Child reports whether this process is a child [Measure] started, which
// runs the case's load ([Load]) and nothing else.
func Child() bool { return os.Getenv(childEnv) != "" }

// Measure runs t's case again in a child of this binary, env set beside its
// own, and answers the most the child's load held past its heap before, and
// what one GC step can hide on figure: between two marks the heap grows by at
// most [gogc] percent of what the last one found, the heap before and the
// figure on it at most.
func Measure(t *testing.T, env []string, figure int64) (high, miss int64) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v",
		"-test.timeout="+childTimeout.String())
	// ONE PROCESSOR, because Go 1.27.5 counts a live buffer twice where two mark
	// workers reach it at once (the package doc says when this can go).
	cmd.Env = append(append(os.Environ(), env...), childEnv+"=1", "GOMAXPROCS=1",
		"GODEBUG="+strings.TrimPrefix(os.Getenv("GODEBUG")+",gcstoptheworld=1,gctrace=1", ","))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Run(); err != nil || !strings.Contains(stdout.String(), mark) {
		var said []string
		for line := range strings.Lines(stderr.String()) {
			if !traceLive.MatchString(line) {
				said = append(said, line)
			}
		}
		t.Fatalf("the child measuring the load did not finish (%v):\n%s\n%s", err, stdout.String(),
			strings.Join(said, ""))
	}
	before, high := highest(t, stdout.String(), stderr.String())
	return high, (before + figure) * gogc / 100
}

// highest reads the child's marks off its stdout and each GC cycle's live
// heap: to the byte where the child read it after the cycle ([watch]), else
// off its trace on stderr. It answers the live heap before the load, and the
// most any cycle between its marks found past it.
func highest(t *testing.T, stdout, stderr string) (before, high int64) {
	t.Helper()
	live, exact := map[int64]int64{}, map[int64]int64{}
	for line := range strings.Lines(stdout) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), cycleMark+" "); ok {
			var cycle, n int64
			if _, err := fmt.Sscanf(rest, "%d %d", &cycle, &n); err != nil {
				t.Fatalf("the child's cycle mark %q: %v", rest, err)
			}
			exact[cycle] = n
		}
	}
	for line := range strings.Lines(stderr) {
		if m := traceLive.FindStringSubmatch(line); m != nil {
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
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), mark+" "); ok {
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
		if n, ok := exact[c]; ok {
			high, read = max(high, n-before), read+1
			continue
		}
		mib, traced := live[c]
		if !traced {
			t.Fatalf("the child's GC trace has no line for cycle %d", c)
		}
		high = max(high, mib<<20-before)
	}
	t.Logf("of the %d cycles the load ran, %d read to the byte, %d off the trace", to-from, read,
		to-from-int64(read))
	return before, high
}

// Load runs work in the child, every func at once, marking on stdout, apart
// from the GC trace on stderr, the live heap before it and the GC cycles it
// began and ended after; end runs once the marks are taken. THE LOAD'S OWN
// BYTES ARE MADE BEFORE: its names, its bodies, its goroutines waiting to
// start, and the room the cycles are read into, so what is measured is the
// work's.
func Load(t *testing.T, work []func() error, end func()) {
	t.Helper()
	for _, want := range []string{"gcstoptheworld=1", "gctrace=1"} {
		if !strings.Contains(os.Getenv("GODEBUG"), want) {
			t.Fatalf("the child measures only under GODEBUG naming %s, which its env does not", want)
		}
	}
	if n := runtime.GOMAXPROCS(0); n != 1 {
		t.Fatalf("the child measures only with GOMAXPROCS=1, and it has %d", n)
	}
	errs := make(chan error, len(work))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, w := range work {
		wg.Go(func() {
			<-start
			errs <- w()
		})
	}
	cycles := make([][2]uint64, 0, cyclesRead)
	var mu sync.Mutex
	var stop atomic.Bool
	defer debug.SetGCPercent(debug.SetGCPercent(gogc))
	runtime.GC()
	before := liveNow()
	fmt.Printf("%s %d %d\n", mark, before, cyclesDone())
	watch(&stop, func(cycle, live uint64) {
		mu.Lock()
		defer mu.Unlock()
		if len(cycles) < cap(cycles) {
			cycles = append(cycles, [2]uint64{cycle, live})
		}
	})
	close(start)
	wg.Wait()
	fmt.Printf("%s %d\n", mark, cyclesDone())
	end()
	stop.Store(true)
	mu.Lock()
	defer mu.Unlock()
	for _, c := range cycles {
		fmt.Printf("%s %d %d\n", cycleMark, c[0], c[1])
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The served load: [ServedDownloads] downloads of one object of
// [ServedBytes], each to a client reading a servedChunk every servedPace
// until it has read servedRead, then holding its connection unread until the
// case ends. The object's bytes are random, so the compressed stream is as
// large as the file and the compressor's output waits whole.
const (
	ServedDownloads = objstore.ServedReads
	ServedBytes     = 64 << 20
	servedHead      = 32 << 10
	servedChunk     = 16 << 10
	servedPace      = 100 * time.Millisecond
	servedRead      = 2 << 20
)

// Mix is how the served load's downloads are sent ([Serving]).
type Mix string

const (
	// MixPlain sends a download for each served read, every one plain.
	MixPlain Mix = "plain"
	// MixGzipped sends a download for each served read as the artifact
	// origin does: gzipped in the node's gzip slots, plain past them.
	MixGzipped Mix = "gzipped"
	// MixGzips sends a download for each of the node's gzip slots alone,
	// every one gzipped.
	MixGzips Mix = "gzips"
)

// Valid reports whether m is one of the mixes [Serving] sends.
func (m Mix) Valid() bool { return m == MixPlain || m == MixGzipped || m == MixGzips }

// downloads is how many downloads m sends, and gzipped how many of them go
// gzipped: the node's slots, whatever the load past them.
func (m Mix) downloads() (n, gzipped int) {
	switch m {
	case MixPlain:
		return ServedDownloads, 0
	case MixGzips:
		return objstore.StreamedGzips, objstore.StreamedGzips
	}
	return ServedDownloads, objstore.StreamedGzips
}

// ServedWithin holds the served load to a backend's figures, each mix
// measured by measure in a subtest of its own, each against its own figure:
// all plain to plain, the plain downloads' figure; as the artifact origin
// gzips to figure; and the gzip slots' downloads alone to a plain download's
// share of plain each and figure's gzip share (figure less plain), which the
// half again counted over the plain downloads would otherwise hide. That the
// node gzips no more than its slots rests on the responses counted
// ([Serving]), not on a heap.
func ServedWithin(t *testing.T, plain, figure int64,
	measure func(t *testing.T, mix Mix, figure int64) (high, miss int64)) {
	t.Helper()
	gzips := objstore.StreamedGzips*plain/ServedDownloads + figure - plain
	for _, c := range []struct {
		mix    Mix
		figure int64
	}{{MixPlain, plain}, {MixGzipped, figure}, {MixGzips, gzips}} {
		t.Run(string(c.mix), func(t *testing.T) {
			n, _ := c.mix.downloads()
			high, miss := measure(t, c.mix, c.figure)
			t.Logf("%d downloads held %d KiB, %d KiB more unseen at most, of %d KiB: %d bytes a download",
				n, high>>10, miss>>10, c.figure>>10, high/int64(n))
			if high > c.figure {
				t.Errorf("%d downloads held %d bytes, past the %d counted for them", n, high, c.figure)
			}
		})
	}
}

// Served is the served load: a download for each of the node's served reads,
// the object they read already put, and what ends them once the marks are
// taken.
type Served struct {
	Download []func() error
	End      func()
}

// Serving puts the object the downloads read through st and serves it as
// the artifact origin streams a file it gzips (a head of servedHead read
// before the answer starts, then paced.SendGzip in one of st's gzip slots,
// paced.Send past them, or paced.Send alone under [MixPlain]), over a server
// of the child's own: each download returns once its client has read
// servedRead, still holding its connection, which End closes. End fails t
// unless as many responses went gzipped as mix sends gzipped: the node's
// slots, whatever the load past them, counted.
func Serving(t *testing.T, st *objstore.Store, mix Mix) Served {
	t.Helper()
	if !mix.Valid() {
		t.Fatalf("heldtest: no served mix %q", mix)
	}
	downloads, wantGzipped := mix.downloads()
	var gzipped atomic.Int64
	o, err := st.Put(t.Context(), io.LimitReader(Body{}, ServedBytes), ServedBytes, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := st.OpenServed(r.Context(), o)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer body.Close()
		head := make([]byte, servedHead)
		if _, err := io.ReadFull(body, head); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		send := paced.Send
		var release func()
		ok := false
		if mix != MixPlain {
			release, ok = st.TakeGzip()
		}
		if ok {
			defer release()
			gzipped.Add(1)
			send = paced.SendGzip
			w.Header().Set("Content-Encoding", "gzip")
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(ServedBytes))
		}
		w.WriteHeader(http.StatusOK)
		_ = send(w, io.MultiReader(bytes.NewReader(head), body), time.Now)
	}))
	addr := srv.Listener.Addr().String()
	conns := make([]net.Conn, downloads)
	bufs := make([][]byte, downloads)
	load := Served{End: func() {
		for _, c := range conns {
			if c != nil {
				_ = c.Close()
			}
		}
		srv.Close()
		if got := gzipped.Load(); got != int64(wantGzipped) {
			t.Errorf("%d of %d downloads went gzipped, want %d: the node's %d gzip slots under the %s mix",
				got, downloads, wantGzipped, objstore.StreamedGzips, mix)
		}
	}}
	for i := range downloads {
		bufs[i] = make([]byte, servedChunk)
		load.Download = append(load.Download, func() error {
			c, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
			if err != nil {
				return err
			}
			conns[i] = c
			if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: served\r\n\r\n"); err != nil {
				return err
			}
			for read := 0; read < servedRead; {
				time.Sleep(servedPace) //fixedwait:simulated a client on a slow link reading its download
				n, err := c.Read(bufs[i])
				if err != nil {
					return fmt.Errorf("download %d after %d bytes: %w", i, read, err)
				}
				read += n
			}
			return nil
		})
	}
	return load
}

// Body is a body that says nothing of its length: random bytes made as they
// are read, so the body holds none of them.
type Body struct{}

func (Body) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(rand.Uint32())
	}
	return len(p), nil
}

// Sized is a body that says its length, Left, as a bytes.Reader does, made
// as it is read.
type Sized struct{ Left int }

// Len is what is left of the body.
func (s *Sized) Len() int { return s.Left }

func (s *Sized) Read(p []byte) (int, error) {
	if s.Left == 0 {
		return 0, io.EOF
	}
	n, _ := Body{}.Read(p[:min(len(p), s.Left)])
	s.Left -= n
	return n, nil
}

// watch calls seen with each GC cycle's number and the live heap it found,
// to the byte, from a finalizer armed again after every cycle until stop.
func watch(stop *atomic.Bool, seen func(cycle, live uint64)) {
	s := new(sentinel)
	runtime.SetFinalizer(s, func(*sentinel) {
		m := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}}
		metrics.Read(m)
		seen(m[0].Value.Uint64(), m[1].Value.Uint64())
		if !stop.Load() {
			watch(stop, seen)
		}
	})
}

// sentinel holds a pointer, so the allocator never packs it beside another
// object whose life would delay its finalizer.
type sentinel struct{ _ *sentinel }

// cyclesDone is how many GC cycles this process has completed.
func cyclesDone() uint64 {
	m := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(m)
	return m[0].Value.Uint64()
}

// liveNow is the live heap after a forced collection.
func liveNow() int64 {
	runtime.GC()
	m := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(m)
	return int64(m[0].Value.Uint64())
}
