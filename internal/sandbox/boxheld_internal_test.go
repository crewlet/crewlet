package sandbox

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A SEAL HOLDS AT MOST ITS FIGURE of the engine's heap past its upload's part
// buffers at full width, executor.SealHeldBytes, the one the node's memory
// lines count for it (the parts are the object store's, counted in its
// backend's buffers): tar, gzip and the stream sealer streaming a home into
// the session store's object through the s3 backend, as the engine's seal
// does.
//
// Mutation: let an upload hold more parts than partsInFlight, or shrink the
// figure's codec past what it measured, and this goes red.
func TestASealHoldsAtMostItsFigure(t *testing.T) {
	holdsAtMost(t, "seal", s3obj.TransferBufferBytes+SealCodecBytes)
}

// A RESTORE HOLDS AT MOST ITS FIGURE past its read's part buffers at full
// width, executor.RestoreHeldBytes: the session store opening a sealed box's
// object through the s3 backend and the untar writing it into a staging
// directory, as the engine's restore does.
//
// Mutation: let a read take more buffers than partsInFlight, or shrink the
// figure's codec past what it measured, and this goes red.
func TestARestoreHoldsAtMostItsFigure(t *testing.T) {
	holdsAtMost(t, "restore", s3obj.TransferBufferBytes+RestoreCodecBytes)
}

// boxHeldHomeFiles and boxHeldFileBytes are the home the cases seal: random files,
// which gzip leaves whole, eight parts of 8 MiB sealed, so a transfer holding
// a part past its width holds it here. boxHeldPartsTogether, every part a seal
// may send at once, are at the stand-in bucket before it answers any, however
// slowly a busy machine packs them. boxHeldBucketLatency is the bucket's round
// trip: slow enough that the restore's untar, under -race, outruns it and the
// read holds every part it may. boxHeldPrefix is where the home is stored.
const (
	boxHeldHomeFiles     = 64
	boxHeldFileBytes     = 1 << 20
	boxHeldPartsTogether = s3obj.TransferBufferBytes / s3obj.PartBytes
	boxHeldBucketLatency = 3 * time.Second
	boxHeldPrefix        = "held/"
)

// The child's switches: boxHeldChild marks it, boxHeldURL and boxHeldHome are the
// bucket's address and the home to seal; boxHeldMark marks its lines on stdout,
// and boxHeldGOGC is its GC percent, the finest a step of growth between two
// marks can be. boxHeldChildTimeout is its own hang detector: well past a run of
// either case under -race on a two-core slot (about a minute), and under
// make test's 45.
const (
	boxHeldChild        = "CREWLET_TEST_BOX_HELD_CHILD"
	boxHeldURL          = "CREWLET_TEST_BOX_HELD_URL"
	boxHeldHome         = "CREWLET_TEST_BOX_HELD_HOME"
	boxHeldMark         = "box-held:"
	boxHeldGOGC         = 1
	boxHeldChildTimeout = 15 * time.Minute
)

// boxHeldTraceLive is a GC trace line's cycle and live heap after its mark, in MiB.
var boxHeldTraceLive = regexp.MustCompile(`^gc (\d+) @.*, \d+->\d+->(\d+) MB, `)

// holdsAtMost runs t again in a child of this binary, which runs stage there
// ([boxHeldStage]) against a stand-in bucket kept here, and fails t where what
// the stage held, with what one GC step hides, passes figure, or where it held
// less than its transfer's parts at full width, which the figure counts.
func holdsAtMost(t *testing.T, stage string, figure int64) {
	if os.Getenv(boxHeldChild) != "" {
		boxHeldStage(t, stage)
		return
	}
	t.Parallel()
	// THE BUCKET SET BEFORE THE HOME IS WRITTEN: the child's requests reach it
	// from another process, and only this one's own file writes order its
	// settings before them for the race detector.
	srv := s3fake.Start(t, "files")
	srv.PartsTogether, srv.PartsTogetherOf = boxHeldPartsTogether, boxHeldPrefix
	srv.Latency = boxHeldBucketLatency
	home := t.TempDir()
	buf := make([]byte, boxHeldFileBytes)
	for i := range boxHeldHomeFiles {
		_, _ = rand.Read(buf)
		if err := os.WriteFile(filepath.Join(home, fmt.Sprintf("f%02d", i)), buf, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v",
		"-test.timeout="+boxHeldChildTimeout.String())
	// ONE PROCESSOR, because Go 1.27.5 counts a live buffer twice where two mark
	// workers reach it at once (objstore/heldtest's package doc says when this
	// can go).
	cmd.Env = append(os.Environ(), boxHeldChild+"=1", boxHeldURL+"="+srv.URL, boxHeldHome+"="+home, "GOMAXPROCS=1",
		"GODEBUG="+strings.TrimPrefix(os.Getenv("GODEBUG")+",gcstoptheworld=1,gctrace=1", ","))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Run(); err != nil || !strings.Contains(stdout.String(), "--- PASS: "+t.Name()) {
		t.Fatalf("the child measuring the %s did not pass (%v):\n%s", stage, err, stdout.String())
	}
	before, high := boxHeldHigh(t, stdout.String(), stderr.String())
	// BY WHAT IT HELD, never by its requests at the bucket: a read asks for
	// ranges it has no buffer for yet.
	if high < s3obj.TransferBufferBytes {
		t.Fatalf("the %s held %d bytes at most, short of the %d its transfer's parts take at full width: the "+
			"case measures nothing the figure counts", stage, high, s3obj.TransferBufferBytes)
	}
	// THE MISS: between two marks the heap grows by at most boxHeldGOGC percent
	// of what the last one found, at most the heap before and the figure on
	// it; a peak that rises and falls inside that step is never marked.
	miss := (before + figure) * boxHeldGOGC / 100
	t.Logf("the %s held %d KiB, %d KiB unseen at most, of a figure of %d KiB", stage, high>>10, miss>>10,
		figure>>10)
	if high+miss > figure {
		t.Errorf("the %s held %d bytes, and %d more can rise unseen, past the %d its figure states", stage, high,
			miss, figure)
	}
}

// boxHeldHigh reads the child's marks off its stdout and each GC cycle's live
// heap off its trace on stderr: the live heap before the stage, and the most
// any cycle between its marks found past it.
func boxHeldHigh(t *testing.T, stdout, stderr string) (before, high int64) {
	t.Helper()
	live := map[int64]int64{}
	for line := range strings.Lines(stderr) {
		if m := boxHeldTraceLive.FindStringSubmatch(line); m != nil {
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
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), boxHeldMark+" "); ok {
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
	for c := from + 1; c <= to; c++ {
		mib, traced := live[c]
		if !traced {
			t.Fatalf("the child's GC trace has no line for cycle %d of the stage's %d to %d", c, from+1, to)
		}
		// THE TRACE'S MIB ARE CUT DOWN, so each is read one up.
		high = max(high, (mib+1)<<20-before)
	}
	return before, high
}

// boxHeldStage runs stage in the child against the bucket the parent keeps:
// a seal of the home into the session store, measured; or that seal, then a
// restore of it into a staging directory, measured. It marks on stdout, apart
// from the GC trace on stderr, the live heap before the stage and the GC
// cycles it began and ended after.
func boxHeldStage(t *testing.T, stage string) {
	for _, want := range []string{"gcstoptheworld=1", "gctrace=1"} {
		if !strings.Contains(os.Getenv("GODEBUG"), want) {
			t.Fatalf("the child measures only under GODEBUG naming %s, which its env does not", want)
		}
	}
	if n := runtime.GOMAXPROCS(0); n != 1 {
		t.Fatalf("the child measures only with GOMAXPROCS=1, and it has %d", n)
	}
	ctx := t.Context()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sealer, err := secrets.NewStreamSealer(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": key}})
	if err != nil {
		t.Fatal(err)
	}
	open := func() *executordomain.SessionStore {
		backend, err := s3obj.Open(ctx, s3obj.Config{Endpoint: os.Getenv(boxHeldURL), Region: "us-east-1",
			Bucket: "files", Prefix: boxHeldPrefix, PathStyle: true, AccessKeyID: "AKIAEXAMPLE",
			SecretAccessKey: "example-secret"})
		if err != nil {
			t.Fatal(err)
		}
		objects, err := objstore.NewStore(backend)
		if err != nil {
			t.Fatal(err)
		}
		store, err := executordomain.NewSessionStore(objects, sealer)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	turn := uuid.NewString()
	seal := func(store *executordomain.SessionStore) objstore.Object {
		pr, pw := io.Pipe()
		made := make(chan error, 1)
		go func() {
			_, _, err := makeBoxArchive(ctx, pw, os.Getenv(boxHeldHome), nil)
			made <- err
			_ = pw.CloseWithError(err)
		}()
		object, err := store.PutBox(ctx, "swe", turn, pr)
		if err != nil || <-made != nil {
			t.Fatalf("the seal: %v", err)
		}
		return object
	}
	var run func()
	switch stage {
	case "seal":
		store := open()
		run = func() { seal(store) }
	case "restore":
		// THROUGH A STORE OF ITS OWN: a store keeps the spare buffers its
		// upload took, so through the seal's the restore would take buffers
		// already in the heap it is weighed over.
		object := seal(open())
		store := open()
		staging := t.TempDir()
		root, err := os.OpenRoot(staging)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		run = func() {
			r, err := store.OpenBox(ctx, executorkeep.BoxArchiveRow{Handle: "swe", Turn: turn, Object: object})
			if err != nil {
				t.Fatalf("opening the sealed box: %v", err)
			}
			defer func() { _ = r.Close() }()
			if _, err := untarBox(ctx, root, r, restoreLimits); err != nil {
				t.Fatalf("the restore: %v", err)
			}
		}
	}
	defer debug.SetGCPercent(debug.SetGCPercent(boxHeldGOGC))
	// A POOL'S BUFFERS go at the second collection, so what the seal's codec
	// pooled is not live before a restore that would take it again.
	runtime.GC()
	before := boxHeldLiveNow()
	fmt.Printf("%s %d %d\n", boxHeldMark, before, boxHeldCycles())
	run()
	// THE LAST CYCLE'S TRACE LINE IS WRITTEN AFTER ITS COUNT: the runtime
	// counts a cycle and restarts the world before it prints the cycle's
	// line, so a child that marked and exited at once could lose the line of
	// the last cycle it counted. The line is printed before the cycle lets
	// the next one start, so starting one more and waiting on its mark
	// leaves every counted line written.
	to := boxHeldCycles()
	runtime.GC()
	fmt.Printf("%s %d\n", boxHeldMark, to)
}

// boxHeldCycles is how many GC cycles this process has completed.
func boxHeldCycles() uint64 {
	s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// boxHeldLiveNow is the live heap after a forced collection.
func boxHeldLiveNow() uint64 {
	runtime.GC()
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}
