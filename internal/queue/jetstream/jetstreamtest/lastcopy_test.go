package jetstreamtest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A COPY THAT IS WRITTEN NO MORE IS KNOWN TO BE THE LAST WHOLE ONE where the others were found short before that, and is
// none any longer once its member has started again. What it alone holds is read from a copy of its member's store by the
// guide's own steps (docs/guides/deployment.md, The old blocks), whatever that start cost the member.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: say it of a copy that is still written; forget what the others lacked once it isn't; or say it on after the start.
func TestTheLastWholeCopyIsKnownAndReadFromItsStore(t *testing.T) {
	const stream, whole = "LAST", 0
	letter := func(i int) []byte { return bytes.Repeat([]byte{byte('a' + i)}, 500<<10) }
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, whole)
	// Blocks of 4 MiB, by what it may hold: eight letters each.
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: 3, MaxBytes: 16 << 20}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if _, err := api.Publish(t.Context(), stream, letter(i), jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatal(err)
		}
	}
	var others []string
	for _, member := range []int{1, 2} {
		eventually(t, time.Minute, "the whole copy leading", func() bool {
			if !c.Servers[whole].LeadsStream(stream) {
				askToLead(t, conn, stream, c.Configs[whole].ServerName)
			}
			return c.Servers[whole].LeadsStream(stream)
		})
		restartShort(t, c, api, member, stream)
		others = append(others, c.Configs[member].ServerName)
	}
	slices.Sort(others)
	broker := c.Client(t, whole)
	eventually(t, time.Minute, "both others found short", func() bool {
		got, err := broker.OthersLack(t.Context())
		return err == nil && slices.Equal(got.Lacking[stream], others)
	})
	if last := broker.LastCopies(); len(last) > 0 {
		t.Fatalf("it still writes its copy, and says that it no longer writes the last ones: %+v", last)
	}

	_, left := memberAPI(t, c, 1)
	mend := brokertest.Unopenable(t, c.Configs[whole].StoreDir, stream)
	eventually(t, time.Minute, "the member saying that it no longer writes its copy", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _ = left.Publish(ctx, stream, letter(0)) // One needs a new block, and that one goes unanswered.
		return len(broker.StoppedWrites()) == 1
	})
	mend()
	is := func(last []shortcopy.Last) bool {
		return len(last) == 1 && last[0].Stream == stream && slices.Equal(last[0].Lacking, others) && len(last[0].Untold) == 0
	}
	eventually(t, time.Minute, "its copy known to be the last whole one", func() bool { return is(broker.LastCopies()) })
	if got, err := broker.OthersLack(t.Context()); err != nil || !is(got.Last) {
		t.Errorf("once the others were asked it says %+v (%v), want its copy of %s known to be the last whole one", got.Last, err, stream)
	}

	c.StopMember(whole)
	kept := filepath.Join(brokertest.TempDir(t), "copy")
	if err := os.CopyFS(kept, os.DirFS(c.Configs[whole].StoreDir)); err != nil {
		t.Fatal(err)
	}
	again := c.RestartMember(t, whole)
	settle(t, c, left, whole, stream)
	if last, stopped := again.LastCopies(), again.StoppedWrites(); len(last)+len(stopped) > 0 {
		t.Errorf("after its start it says %+v of its copies, and that it no longer writes %+v", last, stopped)
	}

	dir := brokertest.TempDir(t)
	plain, own := plainServer(t, dir)
	if _, err := own.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
		t.Fatal(err)
	}
	plain.Shutdown()
	plain.WaitForShutdown()
	olds, err := filepath.Glob(filepath.Join(kept, "jetstream", "*", "streams", stream, "msgs"))
	if err != nil || len(olds) != 1 {
		t.Fatalf("the copied store holds %q of the stream (%v)", olds, err)
	}
	blocks := filepath.Join(dir, "jetstream", "$G", "streams", stream, "msgs")
	if err := os.RemoveAll(blocks); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(blocks, os.DirFS(olds[0])); err != nil {
		t.Fatal(err)
	}
	_, own = plainServer(t, dir)
	read, err := own.Stream(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if m, err := read.GetMsg(t.Context(), uint64(i+1)); err != nil || !bytes.Equal(m.Data, letter(i)) {
			t.Errorf("letter %d is read from the copy of its store with %v, want it as it was written", i, err)
		}
	}
}

// plainServer is a server of nobody's cluster over dir, until the test ends, and a client of it.
func plainServer(t *testing.T, dir string) (*server.Server, jetstream.JetStream) {
	t.Helper()
	plain, err := server.NewServer(&server.Options{JetStream: true, StoreDir: dir, Host: "127.0.0.1", Port: -1, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	plain.Start()
	t.Cleanup(func() {
		plain.Shutdown()
		plain.WaitForShutdown()
	})
	if !plain.ReadyForConnections(time.Minute) {
		t.Fatal("the plain server doesn't come up")
	}
	conn, err := nats.Connect(plain.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	api, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	return plain, api
}
