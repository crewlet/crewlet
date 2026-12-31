package jetstream

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A SECOND BROKER ON ONE STORE DIRECTORY IS REFUSED, before it reads anything,
// and told who holds it.
//
// nats-server accepts the second and both write the directory, silently
// corrupting it until a read meets it. In-process here, the harder half: a
// lock that excluded only other processes would wave this through.
//
// Mutation: drop the lock from startEmbedded (or take it per process rather
// than per descriptor) and the second start succeeds.
func TestASecondBrokerOnOneStoreDirectoryIsRefused(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	first, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	t.Cleanup(first.Shutdown)

	second, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err == nil {
		second.Shutdown()
		t.Fatal("a second broker started on a store directory the first is running on")
	}
	if !errors.Is(err, ErrStoreDirHeld) {
		t.Fatalf("the refusal is not ErrStoreDirHeld: %v", err)
	}
	for _, want := range []string{dir, "pid " + strconv.Itoa(os.Getpid())} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, StoreDirLock)); err != nil {
		t.Errorf("no lock file inside the store directory: %v", err)
	}
}

// WHETHER A STORE DIRECTORY CAN BE HAD IS ASKED WITHOUT TAKING IT: the answer names a broker that runs there, and whoever
// wants the directory once it was asked for gets it, where no broker ever ran and where one has stopped. AND NOTHING IS
// LEFT BY THE QUESTION, nor by a claim where there is nothing to hold: no directory where there was none, and no lock where
// no broker ever ran.
//
// Mutations: keep the lock; ask nobody; ask, or claim nothing, as somebody who takes it; try nothing where no broker ever ran.
func TestAStoreDirectoryIsAskedForWithoutBeingTaken(t *testing.T) {
	t.Parallel()
	cfg := Config{StoreDir: filepath.Join(brokertest.TempDir(t), "stream"), StoreMaxBytes: brokertest.StoreMaxBytes}
	asked := func(what string) {
		t.Helper()
		if err := ProbeStore(cfg); err != nil {
			t.Fatalf("%s can't be had: %v", what, err)
		}
		if claim, err := ClaimStore(cfg); claim != nil || err != nil {
			t.Fatalf("the claim on %s is %v (%v), want none, since there is nothing to hold", what, claim, err)
		}
	}
	asked("a directory that isn't there")
	if _, err := os.Stat(cfg.StoreDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the question made the directory (%v)", err)
	}
	if err := os.Mkdir(cfg.StoreDir, 0o700); err != nil {
		t.Fatal(err)
	}
	asked("a directory in which no broker left anything")
	if left, err := os.ReadDir(cfg.StoreDir); err != nil || len(left) > 0 {
		t.Errorf("the question left %v (%v)", left, err)
	}
	full := Config{StoreDir: brokertest.TempDir(t)}
	if err := os.WriteFile(filepath.Join(full.StoreDir, "jetstream"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ProbeStore(full); !errors.Is(err, ErrStoreUnwritable) {
		t.Errorf("a directory in which no broker could write its streams answers %v, want ErrStoreUnwritable", err)
	}
	runs, err := StartServer(t.Context(), cfg)
	if err != nil {
		t.Fatalf("a broker on the directory that was asked for: %v", err)
	}
	defer runs.Shutdown()
	if err = ProbeStore(cfg); !errors.Is(err, ErrStoreDirHeld) || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Errorf("with a broker on it the directory answers %v, want ErrStoreDirHeld naming this process", err)
	}
	if claim, err := ClaimStore(cfg); !errors.Is(err, ErrStoreDirHeld) {
		t.Errorf("with a broker on it the directory can be claimed (%v, %v)", claim, err)
	}
	runs.Shutdown()
	if err = ProbeStore(cfg); err != nil {
		t.Errorf("a directory whose broker has stopped can't be had: %v", err)
	}
	claim, err := ClaimStore(cfg)
	if err != nil {
		t.Errorf("the question took the directory: %v", err)
	}
	claim.Release()
}

// A CLAIMED STORE DIRECTORY IS NOBODY ELSE'S, and what empties it takes all that its broker kept there: the streams, the
// second names of whole copies' files, what was set aside, and what the last run said. THE ROOM THAT THIS GIVES IS KNOWN
// BEFORE, each file counted once by whatever names, and what somebody else has there stays. THE SERVER OF A RESTORE TAKES
// THE CLAIM OVER, which gives nothing back from then on.
//
// Mutations: claim nothing; leave one of the four; count a file by each name, or all that is in the directory; have the
// server take the directory anew; leave the claim what it handed over.
func TestAClaimedStoreDirectoryIsEmptiedOfAllThatABrokerKept(t *testing.T) {
	t.Parallel()
	cfg := Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes}
	holds := func(bytes int, at ...string) string {
		t.Helper()
		file := filepath.Join(append([]string{cfg.StoreDir}, at...)...)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, make([]byte, bytes), 0o600)); err != nil {
			t.Fatal(err)
		}
		return file
	}
	block := holds(100, "jetstream", "$G", "streams", "S", "msgs", "1.blk")
	second := holds(0, "last-whole", "S", "msgs", "1.blk")
	if err := errors.Join(os.Remove(second), os.Link(block, second)); err != nil {
		t.Fatal(err)
	}
	holds(20, "last-whole", "S", "msgs", "0.blk")
	holds(3, "set-aside", "S", "20261230T000000.000Z", "msgs", "1.blk")
	holds(1000, "crewlet.db")
	holds(1, "short-copies.json")
	holds(1, "stream-blocks.json")
	if got, err := StoreBytes(cfg.StoreDir); err != nil || got != 123 {
		t.Errorf("the broker keeps %d bytes there (%v), want 123", got, err)
	}

	claim, err := ClaimStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := StartServer(t.Context(), cfg); !errors.Is(err, ErrStoreDirHeld) {
		if other != nil {
			other.Shutdown()
		}
		t.Errorf("a broker started on a claimed directory: %v", err)
	}
	if err = claim.Empty(); err != nil {
		t.Fatal(err)
	}
	var left []string
	entries, err := os.ReadDir(cfg.StoreDir)
	for _, entry := range entries {
		left = append(left, entry.Name())
	}
	if err != nil || !slices.Equal(left, []string{StoreDirLock, "crewlet.db"}) {
		t.Errorf("the emptied directory holds %q (%v), want its lock and the database", left, err)
	}
	runs, err := OpenRestore(t.Context(), cfg, claim)
	if err != nil {
		t.Fatalf("no broker starts on the directory that was claimed for it: %v", err)
	}
	claim.Release()
	if other, err := ClaimStore(cfg); !errors.Is(err, ErrStoreDirHeld) {
		other.Release()
		t.Errorf("a claim that was handed over gave the directory back while its server runs (%v)", err)
	}
	runs.Close()
	again, err := ClaimStore(cfg)
	if err != nil {
		t.Errorf("the directory is still held once its server has stopped: %v", err)
	}
	again.Release()
	if again, err = ClaimStore(cfg); err != nil {
		t.Errorf("a claim that was released still holds the directory: %v", err)
	}
	again.Release()
}

// AND A SHUT-DOWN BROKER LETS THE NEXT ONE IN: an engine restart, or a
// `crewlet` command that reached the fleet's store and exited, must not leave
// the directory locked against the engine that starts after it.
//
// Mutation: drop the release from shutdown and the restart is refused.
func TestAStoppedBrokerReleasesItsStoreDirectory(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	first, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	first.Shutdown()

	second, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("the directory stayed held after its broker stopped: %v", err)
	}
	second.Shutdown()
}

// A START THAT FAILS LETS THE DIRECTORY GO TOO. Held past a failed start, the
// lock would refuse every retry for as long as the failed process lived — in
// a test binary, every later case on the directory.
//
// It fails on a context cancelled before it begins: the lock is taken, the
// server built and started, and the wait for it ends on the cancel.
//
// Mutation: drop the release from startEmbedded's failure path and the next
// start on the directory is refused.
func TestAFailedStartReleasesItsStoreDirectory(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if srv, err := StartServer(cancelled, Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes}); err == nil {
		// The start can win its race with the cancel; then it is an
		// ordinary start, and the case below holds it to its shutdown.
		srv.Shutdown()
	}
	srv, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("the directory stayed held after a failed start: %v", err)
	}
	srv.Shutdown()
}

// A STORE DIRECTORY THAT IS NOT ONE IS REFUSED AT THE LOCK, naming the setting
// to fix, before any server is built — the lock is taken inside the directory,
// so a file where the directory goes fails there rather than in nats-server.
//
// Mutation: swallow the lock's failure to prepare the directory and the start
// reaches nats-server, which dies on the store instead of naming the setting.
func TestAStoreDirectoryThatIsAFileIsRefusedNamingTheSetting(t *testing.T) {
	t.Parallel()
	store := filepath.Join(brokertest.TempDir(t), "store")
	if err := os.WriteFile(store, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := StartServer(t.Context(), Config{StoreDir: store, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err == nil {
		srv.Shutdown()
		t.Fatal("a broker started on a store directory that is a file")
	}
	if !strings.Contains(err.Error(), "stream.store_dir "+store) {
		t.Errorf("the refusal does not name the setting and its value: %v", err)
	}
	if errors.Is(err, ErrStoreDirHeld) {
		t.Errorf("a store directory that is a file is reported as held by another broker: %v", err)
	}
}
