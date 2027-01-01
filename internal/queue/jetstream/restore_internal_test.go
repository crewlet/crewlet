package jetstream

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A BROKER OPENED FOR A RESTORE FSYNCS NO WRITE, whatever the node's own
// setting: nats-server takes no chunk of a stream restore while it stores the
// block before, and ends the restore after five seconds without one, so an
// fsync per restored message failed every events stream of a few megabytes
// (crewlet/crewlet#2780). The same configuration opened as a coordination
// store keeps the fsync, so the reading below is the server's real setting.
//
// Mutation: drop OpenRestore's override and its broker reports SyncAlways.
func TestABrokerOpenedForARestoreFsyncsNoWrite(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]struct {
		open func(*testing.T, Config) (*Coordination, error)
		want bool
	}{
		"a coordination store": {func(t *testing.T, cfg Config) (*Coordination, error) {
			return OpenCoordination(t.Context(), cfg)
		}, true},
		"a restore": {func(t *testing.T, cfg Config) (*Coordination, error) {
			return OpenRestore(t.Context(), cfg, nil)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := open.open(t, Config{StoreDir: brokertest.TempDir(t),
				StoreMaxBytes: brokertest.StoreMaxBytes, SyncAlways: true})
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer c.Close()
			if got := c.owned.ns.JetStreamConfig().SyncAlways; got != open.want {
				t.Fatalf("a broker opened for %s on a node set to sync always runs with SyncAlways %t, want %t",
					name, got, open.want)
			}
		})
	}
}

// A SEALED BROKER'S STORE IS SYNCED ONCE IT HAS STOPPED AND BEFORE ITS
// DIRECTORY IS LET GO: synced while it ran, a write after the sync would not
// be on the disk; synced after the lock went, another broker could be writing
// the directory meanwhile.
//
// Mutation: sync before shutdownAndClean, or release the lock first, and the
// sync sees a running server or takes the lock itself.
func TestASealSyncsTheStoppedBrokersStoreBeforeLettingItGo(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	c, err := OpenRestore(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes}, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	owned := c.owned
	c.owned = nil
	c.Close()
	var synced string
	err = owned.shutdownSynced(func(got string) error {
		synced = got
		if owned.ns.Running() {
			t.Error("the store was synced while its server still ran")
		}
		lock, err := lockStoreDir(got)
		if err == nil {
			lock.Release()
			t.Error("the store directory was free while it was synced")
		} else if !errors.Is(err, ErrStoreDirHeld) {
			t.Errorf("take the store directory's lock while it is synced: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("shutdownSynced: %v", err)
	}
	if synced != dir {
		t.Fatalf("the seal synced %q, want the store directory %q", synced, dir)
	}
	lock, err := lockStoreDir(dir)
	if err != nil {
		t.Fatalf("the store directory stayed held after the seal: %v", err)
	}
	lock.Release()
}

// A SEAL SYNCS EVERY FILE OF THE STORE, THEN EVERY DIRECTORY, DEEPEST FIRST: a
// file's bytes, then the entry naming it, then the entry naming its directory.
// Anything else in the tree (a link) is no file of the broker's.
//
// Mutation: skip the directories, or sync them in walk order, and the order
// below fails.
func TestASealSyncsEveryFileThenEveryDirectoryDeepestFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := []string{"a", filepath.Join("streams", "b"), filepath.Join("streams", "S", "c")}
	for _, f := range files {
		path := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	var order []string
	if err := syncTree(dir, func(path string) error {
		rel, err := filepath.Rel(dir, path)
		order = append(order, rel)
		return err
	}); err != nil {
		t.Fatalf("syncTree: %v", err)
	}
	synced := slices.Sorted(slices.Values(order[:len(files)]))
	if !slices.Equal(synced, slices.Sorted(slices.Values(files))) {
		t.Fatalf("the files synced first are %q, want every file %q", order[:len(files)], files)
	}
	dirs := []string{filepath.Join("streams", "S"), "streams", "."}
	if got := order[len(files):]; !slices.Equal(got, dirs) {
		t.Fatalf("the directories synced after the files are %q, want %q, deepest first", got, dirs)
	}
}

// A SEALED RESTORE KEEPS WHAT IT STORED: the broker's next start on the store
// directory reads the stream back. And a file gone between the walk's listing
// and its sync, as the server's late write replaces one, is no failure.
func TestASealedRestoreKeepsWhatItStored(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes, SyncAlways: true}
	c, err := OpenRestore(t.Context(), cfg, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := c.JetStream().CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "CREWLET_PROBE", Subjects: []string{"crewlet.probe.>"}, Storage: jetstream.FileStorage,
	}); err != nil {
		c.Close()
		t.Fatalf("create the stream: %v", err)
	}
	if _, err := c.JetStream().PublishMsg(t.Context(), &nats.Msg{
		Subject: "crewlet.probe.a", Data: []byte("kept"),
	}); err != nil {
		c.Close()
		t.Fatalf("publish: %v", err)
	}
	if err := c.Seal(time.Minute); err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := syncPath(filepath.Join(dir, "gone")); err != nil {
		t.Errorf("syncing a file already gone = %v, want nothing to sync", err)
	}

	again, err := OpenCoordination(t.Context(), cfg)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer again.Close()
	stream, err := again.JetStream().Stream(t.Context(), "CREWLET_PROBE")
	if err != nil {
		t.Fatalf("the restored stream is gone after the seal: %v", err)
	}
	msg, err := stream.GetLastMsgForSubject(t.Context(), "crewlet.probe.a")
	if err != nil {
		t.Fatalf("read the restored stream back: %v", err)
	}
	if got := string(msg.Data); got != "kept" {
		t.Fatalf("the restored stream holds %q, want %q", got, "kept")
	}
}

// A BROKER THAT DOESN'T STOP HOLDS UP NO COMMAND: the one that ends says so within its time, whether it seals or only closes, and the broker stops
// on. Its store stays locked until it has.
//
// Mutations: wait for it; let go of the lock at the end of the time; say nothing.
func TestABrokerThatDoesntStopHoldsUpNoCommand(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(*Coordination, time.Duration) error{
		"sealed": (*Coordination).Seal, "closed": (*Coordination).CloseWithin,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes}
			c, err := OpenRestore(t.Context(), cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			hangs, broker := make(chan struct{}), c.owned
			goes := sync.OnceFunc(func() { close(hangs) })
			t.Cleanup(goes)
			broker.started = hangs // Each shutdown waits for it first.
			if err := ends(c, time.Millisecond); !errors.Is(err, ErrStillStopping) {
				t.Errorf("a broker that hangs ends with %v, want ErrStillStopping", err)
			}
			if second, err := OpenRestore(t.Context(), cfg, nil); err == nil {
				t.Error("its store is open to another one while it still runs")
				second.Close()
			}
			if err := ends(c, time.Millisecond); err != nil {
				t.Errorf("once more: %v, want nothing left to do", err)
			}
			goes()
			broker.ns.WaitForShutdown()
		})
	}
}
