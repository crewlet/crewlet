package engine

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// filesTold is a node's files as fleet's record has them from now on: they go into in and may be in each of also, and every node is told of each,
// all of which the node opens.
func filesTold(t *testing.T, fleet *coordmemory.Fleet, in config.StoreObjects, also ...config.StoreObjects) *objwhereabouts.Whereabouts {
	t.Helper()
	record, first := coord.ObjectBackends{In: toldEntry(t, in)}, aStore{in, memobj.New()}
	var others []aStore
	for _, o := range also {
		record.Also, others = append(record.Also, toldEntry(t, o)), append(others, aStore{o, memobj.New()})
	}
	recordFiles(t, fleet, record)
	return filesIn(t, fleet, first, others...)
}

// WHAT A NODE HOLDS, AND WHAT IT SAYS THAT IT RUNS ON, GOES BY WHERE THE FILES ARE, whatever its own file names: its memory has the buffers of
// each store that they may be in, but for one that they only go into next, and it says that they are where new ones go. How much the broker's
// bucket may hold is for its file to say.
//
// Mutations: go by the file; count what is next too, or only where new files go; say where they went before; warn of the store that the file
// names; forget how much the bucket may hold.
func TestANodeGoesByWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	fleet, broker, bucket := coordmemory.NewFleet(), config.StoreObjects{Backend: config.ObjectBackendNATS}, bucketNamed("a")
	boot := testBootstrap(t)
	boot.Node.Roles, boot.Store.Objects = []string{"data", "seats"}, config.StoreObjects{Backend: config.ObjectBackendNATS, NatsMaxBytes: 5 * gib}
	boot.Stream.Type = config.StreamNATS // A fleet, which is told what a bucket on its broker costs.
	e := &Engine{boot: &boot, profile: boot.Profile("node-a"), backends: &Backends{Fleet: fleet}}
	company, err := config.ParseCompany([]byte("name: Acme\ncode:\n  backend: gitlet\nroles:\n  - name: SWE\n    handle: swe\n"))
	if err != nil {
		t.Fatal(err)
	}
	goesBy := func(when, backend, name string, warned bool, buffers int64) {
		t.Helper()
		if is := NodeInfra(e.backends.Over(&boot)); is.ObjectsBackend != backend || is.Bucket != name {
			t.Errorf("%s: it says that it runs on %q and the bucket %q, want %q and %q", when, is.ObjectsBackend, is.Bucket, backend, name)
		}
		if is := e.budgetNode(&boot).Work.ObjectBuffers; is != buffers {
			t.Errorf("%s: its memory has %d bytes of buffers, want %d", when, is, buffers)
		}
		var logs bytes.Buffer
		e.warnTiers(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), company)
		if said := strings.Contains(logs.String(), "store.objects.backend"); said != warned {
			t.Errorf("%s: that the broker keeps the company's code is said: %v, want %v\n%s", when, said, warned, logs.String())
		}
	}
	onBroker, inBucket := nodeshape.ObjectBuffers(broker), nodeshape.ObjectBuffers(bucket)
	goesBy("with no store open", "nats", "", true, onBroker)
	e.backends.Objects = filesTold(t, fleet, bucket, broker)
	goesBy("while they leave the broker", "s3", "a", false, inBucket+onBroker)
	next := toldEntry(t, bucketNamed("b"))
	record := e.backends.Objects.Record()
	record.In, record.Also, record.Next = toldEntry(t, broker), nil, &next
	recordFiles(t, fleet, record)
	e.backends.Objects = filesIn(t, fleet, aStore{broker, memobj.New()}, aStore{bucketNamed("b"), memobj.New()})
	goesBy("with a bucket to go into next", "nats", "", true, onBroker)
	if is := e.backends.Over(&boot).Store.Objects.NatsMaxBytes; is != 5*gib {
		t.Errorf("the bucket on the broker may hold %d bytes, want the 5 GiB of the node's file", is)
	}
	kept := e.backends.Objects.Kept()
	recordFiles(t, fleet, inStores(t, bucketNamed("c")))
	if moved, err := e.backends.Objects.Moved(t.Context(), kept); err != nil || !moved {
		t.Fatalf("the node hears of it: (%v, %v)", moved, err)
	}
	goesBy("once they went where it doesn't reach them", "s3", "c", false, inBucket)
}
