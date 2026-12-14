package natsobj_test

import (
	"os"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/heldtest"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// heldURL is the broker the child measuring the served downloads dials, and
// heldBucketBytes its bucket's reservation, room for the object they read.
const (
	heldURL         = "CREWLET_TEST_NATS_SERVED_HELD_URL"
	heldBucketBytes = 2 * heldtest.ServedBytes
)

// THE SERVED DOWNLOADS HOLD AT MOST THE SERVED FIGURE ON THE BROKER TOO, its
// part of natsobj.BufferBytes: a read's hand of messages and its consumer
// each, and a compressor for each of the node's objstore.StreamedGzips, when
// every served read carries one to a client reading slowly, served all plain,
// as the artifact origin streams a file it gzips, plain past the slots, and
// the slots' downloads alone ([heldtest.ServedWithin]). The broker is the
// parent's, dialled over loopback: its own memory is the serving share's
// (internal/nodebudget), never the node's transfer buffers.
//
// Mutations, each red: hold a hand twice the size; take no gzip slot; grant
// every download a gzip slot; leave the gzip share out of the figure.
func TestTheNodesServedDownloadsHoldAtMostTheirShare(t *testing.T) {
	t.Parallel()
	heldtest.ServedWithin(t, natsobj.ServedPlainBytes, natsobj.ServedBufferBytes, servedHeld)
}

// servedHeld measures the served load sent as mix, in a child dialling a
// broker kept here, and answers what it held and what one GC step can hide on
// figure.
func servedHeld(t *testing.T, mix heldtest.Mix, figure int64) (high, miss int64) {
	if heldtest.Child() {
		nc, err := nats.Connect(os.Getenv(heldURL), nats.Token(externaltest.Token))
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		client, err := jsapi.Account().Client(nc)
		if err != nil {
			t.Fatal(err)
		}
		st, err := objstore.NewStore(openWith(t, client, natsobj.Config{MaxBytes: heldBucketBytes, Replicas: 1}))
		if err != nil {
			t.Fatal(err)
		}
		served := heldtest.Serving(t, st, mix)
		heldtest.Load(t, served.Download, served.End)
		t.SkipNow()
	}
	srv := externaltest.Start(t, 0)
	return heldtest.Measure(t, []string{heldURL + "=" + srv.URL()}, figure)
}
