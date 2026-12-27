package s3obj_test

import (
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/heldtest"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// THE NODE'S PUTS HOLD AT MOST THE ENGINE'S BUFFERS, its reach's part of
// s3obj.BufferBytes, however many run at once: large uploads past the spares,
// unknown-length puts ending inside their first part, small puts past a part's
// worth and one-byte puts by the hundred, at the production part size. Only
// the puts' bytes are weighed: the child's heap after a forced collection, its
// load already made, is taken off every cycle's, and the bucket is this
// process's.
//
// Mutations, each red: take a first buffer without the budget; give its share
// back before the buffer is dropped; allocate a whole part for a small put of a
// known size; allocate a spare's buffer while one is kept; give a first back as
// a spare; leave the spares out of the figure.
func TestTheNodesPutsHoldAtMostTheEnginesBuffers(t *testing.T) {
	t.Parallel()
	heldWithin(t, heldLoads{puts: true}, s3obj.EngineBufferBytes)
}

// THE NODE'S TRANSFERS HOLD AT MOST ITS BUFFERS, s3obj.BufferBytes: the puts
// above beside a slow client's download on every served connection, so
// neither reach's work holds what the other's figure counts. A served read
// read ahead stays inside it, on the engine's spares: the next case and
// TestAServedReadIsOneStreamHoldingNoSpare are its reds.
func TestTheNodesTransfersHoldAtMostItsBuffers(t *testing.T) {
	t.Parallel()
	heldWithin(t, heldLoads{puts: true, served: heldtest.MixGzipped}, s3obj.BufferBytes)
}

// heldWithin runs load and holds what it held to figure.
func heldWithin(t *testing.T, load heldLoads, figure int64) {
	high, miss, most := bufferHeld(t, load, figure)
	t.Logf("the transfers held %d KiB, %d KiB more unseen at most, of %d KiB (%d parts at once)", high>>10,
		miss>>10, figure>>10, most)
	if most < heldPartsTogether {
		t.Fatalf("the puts had %d parts at the bucket at once: the case ran nothing at once", most)
	}
	// WHAT A GC STEP HIDES IS LOGGED, NOT ADDED: a figure exactly right would
	// fail by it, and every mutation above adds a part or more, far past it.
	// A put waiting its turn holds its place in the queue, its caller's.
	if most := figure + heldPuts*heldWaitingBytes; high > most {
		t.Errorf("the transfers held %d bytes, past the %d counted for them and the puts' places in the "+
			"queue, %d", high, figure, most)
	}
}

// THE SERVED DOWNLOADS HOLD AT MOST THE SERVED FIGURE, a connection and its
// streaming request each, and a compressor for each of the node's
// objstore.StreamedGzips, when every served connection carries one to a client
// reading slowly: what the serving site holds for it included (its head, its
// pieces, its compressor and its response's), served all plain, as the
// artifact origin streams a file it gzips, plain past the slots, and the
// slots' downloads alone ([heldtest.ServedWithin]).
//
// Mutations, each red: read a served read ahead; take no gzip slot; grant
// every download a gzip slot; leave the gzip share out of the figure.
func TestTheNodesServedDownloadsHoldAtMostTheirShare(t *testing.T) {
	t.Parallel()
	heldtest.ServedWithin(t, s3obj.ServedPlainBytes, s3obj.ServedBufferBytes,
		func(t *testing.T, mix heldtest.Mix, figure int64) (high, miss int64) {
			high, miss, _ = bufferHeld(t, heldLoads{served: mix}, figure)
			return high, miss
		})
}

// The case's load: heldLarge uploads of heldLargeParts parts whose bodies say
// nothing of their length, two more than the budget holds first parts of and
// each wanting more spares than its share, beside heldUnknown puts of
// heldUnknownBytes whose bodies say nothing either, each holding a whole part
// for one it does not fill, heldSmall puts of heldSmallBytes whose bodies say
// it, more than one part's worth, and heldTiny of one byte, whose requests
// are all they hold.
// heldPartsTogether parts, more than one upload's, are at the bucket before it
// answers any, and heldBucketLatency then holds every request, so they overlap.
// The stand-in bucket keeps every byte, so no more than that.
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
	heldPartsTogether = s3obj.PartsInFlight + 1
	// heldLargeName is how the large uploads' names begin.
	heldLargeName = "large-"
)

// heldURL is the stand-in bucket the child measuring the load reaches.
const heldURL = "CREWLET_TEST_S3_BUFFER_HELD_URL"

// heldLoads is which of the loads a case runs: the puts, the served
// downloads sent as served (none where it is empty), or both at once.
type heldLoads struct {
	puts   bool
	served heldtest.Mix
}

// bufferHeld runs the case again in a child of this binary, which runs load
// there ([heldLoad]) against a stand-in bucket kept here, and answers the most
// it held past its heap before, what one GC step can hide on figure, and the
// most parts the bucket had at once.
func bufferHeld(t *testing.T, load heldLoads, figure int64) (high, miss, most int64) {
	if heldtest.Child() {
		heldLoad(t, load)
		t.SkipNow()
	}
	// OVER TLS, as a node reaches its bucket: a connection's TLS state is
	// part of what a request holds.
	srv := s3fake.StartTLS(t, "files")
	srv.Latency = heldBucketLatency
	if load.puts {
		// THE LOAD'S UPLOADS ALONE: what the downloads read is stored before it.
		srv.PartsTogether, srv.PartsTogetherOf = heldPartsTogether, heldLargeName
	}
	// ONE REQUEST FROM THIS PROCESS orders the latency's write before the
	// bucket's reads of it: the race detector sees no order through a child.
	if resp, err := srv.Client().Head(srv.URL + "/" + srv.Bucket()); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	high, miss = heldtest.Measure(t, []string{heldURL + "=" + srv.URL, "AWS_CA_BUNDLE=" + trustBundle(t, srv)},
		figure)
	return high, miss, srv.MostPartsAtOnce()
}

// heldLoad runs the load in the child against the bucket the parent keeps
// ([heldtest.Load]).
func heldLoad(t *testing.T, load heldLoads) {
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
	served := heldtest.Served{End: func() {}}
	if load.served != "" {
		st, err := objstore.NewStore(b)
		if err != nil {
			t.Fatal(err)
		}
		served = heldtest.Serving(t, st, load.served)
	}
	var puts []func() error
	if load.puts {
		for i := range heldLarge {
			name := fmt.Sprint(heldLargeName, i)
			body := io.LimitReader(heldtest.Body{}, heldLargeParts*s3obj.PartBytes)
			puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
		}
		for i := range heldUnknown {
			name, body := fmt.Sprintf("unknown-%d", i), io.LimitReader(heldtest.Body{}, heldUnknownBytes)
			puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
		}
		for i := range heldSmall + heldTiny {
			name, body := fmt.Sprintf("small-%d", i), &heldtest.Sized{Left: heldSmallBytes}
			if i >= heldSmall {
				body.Left = 1
			}
			puts = append(puts, func() error { return b.Put(t.Context(), name, body, objstore.PutMeta{}) })
		}
	}
	heldtest.Load(t, append(puts, served.Download...), served.End)
}
