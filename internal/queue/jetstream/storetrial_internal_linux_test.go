package jetstream

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// listDirs makes the directories the broker of storeDir keeps its list of streams in.
func listDirs(t *testing.T, storeDir string) (list string) {
	t.Helper()
	list = shortcopy.GroupDir(storeDir, shortcopy.ListGroup)
	for _, dir := range []string{"msgs", "snapshots"} {
		if err := os.MkdirAll(filepath.Join(list, dir), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return list
}

// closedTo gives path mode for the length of the case.
func closedTo(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: nothing is closed to root")
	}
	if err := os.Chmod(path, mode); err != nil { //nolint:gosec // the case's own directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) }) //nolint:gosec // and open again to be removed
}

// A STORE DIRECTORY THAT CAN'T BE WRITTEN ENDS THE START BEFORE THE BROKER RUNS, wherever in
// it the list of streams is kept, and the error names the directory, the cause and what to do.
// A member started on one refuses the whole fleet's asks.
//
// Mutations: start the broker first; try the store directory alone; leave out the cause.
func TestAStoreThatCannotBeWrittenEndsTheStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spoil func(t *testing.T, storeDir string)
		cause string
	}{
		"full": {func(t *testing.T, storeDir string) {
			if err := os.Symlink("/dev/full", filepath.Join(listDirs(t, storeDir), trialFile)); err != nil {
				t.Fatal(err)
			}
		}, "no space left on device"},
		"the log's directory read-only": {func(t *testing.T, storeDir string) {
			closedTo(t, filepath.Join(listDirs(t, storeDir), "msgs"), 0o500)
		}, "permission denied"},
		"the snapshots' directory read-only": {func(t *testing.T, storeDir string) {
			closedTo(t, filepath.Join(listDirs(t, storeDir), "snapshots"), 0o500)
		}, "permission denied"},
		"the list's directory without permission": {func(t *testing.T, storeDir string) {
			closedTo(t, listDirs(t, storeDir), 0)
		}, "permission denied"},
		"the whole directory read-only": {func(t *testing.T, storeDir string) {
			closedTo(t, storeDir, 0o500)
		}, "permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := brokertest.TempDir(t)
			c.spoil(t, dir)
			srv, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
			if err == nil {
				srv.Shutdown()
			}
			if !errors.Is(err, ErrStoreUnwritable) {
				t.Fatalf("the start: %v, want ErrStoreUnwritable", err)
			}
			for _, want := range []string{"stream.store_dir " + dir, c.cause, "Look at its volume", "nothing runs until then"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not say %q: %v", want, err)
				}
			}
		})
	}
}

// THE TRIAL WRITES A WHOLE BLOCK, or a volume with no room left passes it: a few bytes can
// live in the file's inode. A pipe in the file's place tells, since /dev/full refuses even an
// empty write.
//
// Mutation: write no byte.
func TestTheTrialNeedsABlockOfTheVolume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := filepath.Join(dir, trialFile)
	if err := syscall.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	// Both ends, so that neither the trial's open nor this one waits for the other.
	pipe, err := os.OpenFile(name, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pipe.Close() }()
	if err := tryDir(dir); err != nil {
		t.Fatalf("the trial: %v", err)
	}
	if err := pipe.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := io.ReadFull(pipe, make([]byte, 4<<10)); err != nil {
		t.Errorf("the trial wrote %d bytes (%v), want a block of 4 KiB", n, err)
	}
}

// A LOCK THAT CAN'T BE HAD IS NOT A VOLUME THAT CAN'T BE WRITTEN, and isn't told as one: who
// looks for room or a read-only mount finds nothing wrong.
//
// Mutation: say every failed lock is the volume's.
func TestALockThatCannotBeHadIsToldAsTheLocks(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	if err := os.WriteFile(filepath.Join(dir, StoreDirLock), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	closedTo(t, filepath.Join(dir, StoreDirLock), 0)
	srv, err := StartServer(t.Context(), Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes})
	if err == nil {
		srv.Shutdown()
	}
	if err == nil || errors.Is(err, ErrStoreUnwritable) || !strings.Contains(err.Error(), "lock stream.store_dir "+dir) {
		t.Errorf("the start: %v, want the lock's own error with the setting", err)
	}
}

// A START LEAVES NOTHING OF ITS TRIAL, and one that failed holds no lock: once the directory
// can be written the next start goes through. What the last clean stop noted of the copies is
// still there for it, so a refused start didn't join to ask about them.
//
// Mutations: keep the file; keep the lock; try the directory after the copies are prepared.
func TestAStoreMendedIsStartedOn(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	full := filepath.Join(listDirs(t, dir), trialFile)
	if err := os.Symlink("/dev/full", full); err != nil {
		t.Fatal(err)
	}
	noted := filepath.Join(dir, "stream-blocks.json")
	if err := os.WriteFile(noted, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{StoreDir: dir, StoreMaxBytes: brokertest.StoreMaxBytes}
	if _, err := StartServer(t.Context(), cfg); !errors.Is(err, ErrStoreUnwritable) {
		t.Fatalf("the start on a full volume: %v, want ErrStoreUnwritable", err)
	}
	if _, err := os.Stat(noted); err != nil {
		t.Errorf("what the last stop noted, after a refused start: %v, want it kept", err)
	}
	srv, err := StartServer(t.Context(), cfg)
	if err != nil {
		t.Fatalf("the start once there is room: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	if err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
		if filepath.Base(path) == trialFile {
			t.Errorf("the trial left %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// WHO GOES ON WITHOUT THE NODE IS SAID AS IT IS: a single node's company stands still, and so
// does what needs a stream whose only copy is here. What is here is what the files in the directory
// say; where they can't be read, nobody is told that the others go on.
//
// Mutations: say the fleet goes on for each of them; take a stream of three copies for one of one, or one
// whose other two were still being made for one of three; leave out what can't be read.
func TestAnUnwritableStoreSaysWhoGoesOn(t *testing.T) {
	t.Parallel()
	holds := func(copies map[string]int, making ...string) string {
		dir := t.TempDir()
		for stream, n := range copies {
			marks := "{}"
			if slices.Contains(making, stream) {
				marks = `{"crewlet.whole_copies":"1"}`
			}
			at := filepath.Join(dir, "jetstream", "$G", "streams", stream)
			if err := errors.Join(os.MkdirAll(filepath.Join(at, "msgs"), 0o750), os.WriteFile(filepath.Join(at, "meta.inf"),
				fmt.Appendf(nil, `{"Created":"2030-01-07T09:00:00Z","name":%q,"num_replicas":%d,"metadata":%s}`, stream, n, marks), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	alone := holds(map[string]int{"MAIL": 3})
	if err := os.WriteFile(filepath.Join(alone, "stream-blocks.json"),
		[]byte(`{"copies":{"MAIL":{"members":{"another":{"copy":"lacking"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	closed := holds(map[string]int{"MAIL": 1})
	closedTo(t, filepath.Join(closed, "jetstream", "$G", "streams"), 0)
	for name, c := range map[string]struct {
		said       storeSaid
		want, lack string
	}{
		"a single node": {storeSaid{dir: t.TempDir()}, "nothing runs until then", "The fleet goes on"},
		"some of one copy": {storeSaid{dir: holds(map[string]int{"MAIL": 1, "EVENTS": 1, "FILES": 3}), fleet: true},
			`No other node has a copy of "EVENTS" and "MAIL"`, "The fleet goes on"},
		"one whose others were being made": {storeSaid{dir: holds(map[string]int{"MAIL": 3, "FILES": 3}, "MAIL"), fleet: true},
			`No other node has a copy of "MAIL"`, "The fleet goes on"},
		"one that can't be read": {storeSaid{dir: closed, fleet: true}, "Keep the directory", "The fleet goes on"},
		"the only whole copy": {storeSaid{dir: alone, self: "a", fleet: true}, `the only whole copy of "MAIL"`,
			"The fleet goes on"},
		"a member of a fleet": {storeSaid{dir: holds(map[string]int{"MAIL": 3}), self: "a", fleet: true},
			"The fleet goes on without this node", "eep the directory"},
	} {
		got := storeUnwritable(c.said, os.ErrPermission).Error()
		if !strings.Contains(got, c.want) || strings.Contains(got, c.lack) {
			t.Errorf("%s: %q does not say %q, or says %q", name, got, c.want, c.lack)
		}
	}
}

// THE STREAMS OF ONE COPY ARE FOUND WHERE THE BROKER KEEPS THEM, which its next version may change.
//
// Mutation: look for them in another place, or by another name.
func TestABrokersOwnFilesSayWhatItHoldsAlone(t *testing.T) {
	t.Parallel()
	q := sizedFileQueue(t)
	streams, err := q.FleetStreams(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range streams {
		want = append(want, s.Name)
	}
	if got, err := heldOnce(q.cfg.StoreDir); err != nil || len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("a lone broker's directory holds the only copy of %q (%v), want %q", got, err, want)
	}
}
