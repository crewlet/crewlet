package nodestart_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// THE NEXT START'S MODE IS THE LAST ONE ASKED FOR, and no longer there once it is
// forgotten, whatever was asked before it.
//
// Mutation: keep the first, or leave the file behind.
func TestTheNextStartRunsAsItWasLastAsked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	node := nodestart.Beside(filepath.Join(dir, "crewlet.db"))
	asked := func(want statelog.MaintenanceMode) {
		t.Helper()
		if mode, err := node.AskedMode(); err != nil || mode != want {
			t.Fatalf("asked for %q (%v), want %q", mode, err, want)
		}
	}
	forget := func() {
		t.Helper()
		if err := node.AskMode(""); err != nil {
			t.Fatal(err)
		}
	}
	asked("")
	forget()
	for _, mode := range []statelog.MaintenanceMode{statelog.ModeMaintenance, statelog.ModeSeal, statelog.ModeNormal} {
		if err := node.AskMode(mode); err != nil {
			t.Fatal(err)
		}
		asked(mode)
	}
	// Read by the start and still there for the one after it, which this one may
	// have to be tried again as.
	asked(statelog.ModeNormal)
	forget()
	asked("")
	if left := beside(t, dir); len(left) != 0 {
		t.Errorf("left beside the store: %v, want nothing", left)
	}
}

// A FILE THAT NAMES NO MODE IS SAID, NOT GUESSED FROM: a newer release's mode after a
// downgrade, or an empty file, is neither normal nor nothing asked.
//
// Mutation: answer an unknown mode, or read it as none.
func TestAModeThisBuildDoesNotKnowIsAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	node := nodestart.Beside(filepath.Join(dir, "crewlet.db"))
	if err := node.AskMode(statelog.ModeSeal); err != nil {
		t.Fatal(err)
	}
	kept := beside(t, dir)
	if len(kept) != 1 {
		t.Fatalf("beside the store: %v, want one file", kept)
	}
	for _, content := range []string{"later\n", ""} {
		if err := os.WriteFile(filepath.Join(dir, kept[0]), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if mode, err := node.AskedMode(); err == nil {
			t.Errorf("%q read as %q, want an error", content, mode)
		}
	}
	// And a mode asked for after it stands again.
	if err := node.AskMode(statelog.ModeMaintenance); err != nil {
		t.Fatal(err)
	}
	if mode, err := node.AskedMode(); err != nil || mode != statelog.ModeMaintenance {
		t.Errorf("asked for %q (%v) after it, want maintenance", mode, err)
	}
}

// A NODE HAS RUN ONCE AN ENGINE OF IT STARTED, and stays one that has, and says nothing
// of another node whose store is in the same folder.
//
// Mutation: forget it with the next start's mode, or keep it for the folder.
func TestANodeHasRunOnceAnEngineOfItStarted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	node, other := nodestart.Beside(filepath.Join(dir, "a.db")), nodestart.Beside(filepath.Join(dir, "b.db"))
	ran := func(what string, n nodestart.Files, want bool) {
		t.Helper()
		if got, err := n.HasRun(); err != nil || got != want {
			t.Errorf("%s has run = %t (%v), want %t", what, got, err, want)
		}
	}
	ran("a new node", node, false)
	for range 2 { // every start says so, and forgets the mode it was asked for
		if err := errors.Join(node.Started(), node.AskMode("")); err != nil {
			t.Fatal(err)
		}
		ran("a node that started", node, true)
	}
	ran("the other", other, false)
}

// WHETHER A NODE HAS RUN CAN'T ALWAYS BE READ, and that is neither answer: taken for
// "never", a node the company counts on would end where it should go on trying, and
// nobody would know why.
//
// Mutation: answer false for any error.
func TestWhetherANodeHasRunMayNotBeReadable(t *testing.T) {
	t.Parallel()
	// A FOLDER THAT IS A FILE, which root can't read through either.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	node := nodestart.Beside(filepath.Join(file, "crewlet.db"))
	if ran, err := node.HasRun(); err == nil {
		t.Errorf("a node whose files can't be read has run = %t, want an error", ran)
	}
	if err := node.Started(); err == nil {
		t.Error("a start that couldn't be recorded was no error")
	}
}

// ONE PROCESS KEEPS A NODE, and a second is told which: two of them would each start the
// node's engine when the other's ends. It keeps no command from the node's store, which
// is how a node whose engine can't start is put right.
//
// Mutation: take the store's own lock, or answer the second one too.
func TestOneProcessKeepsANode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := filepath.Join(dir, "a.db")
	release, err := nodestart.Beside(db).Keep()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nodestart.Beside(db).Keep(); !errors.Is(err, nodestart.ErrKept) ||
		!strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Errorf("a second one got %v, want ErrKept naming process %d", err, os.Getpid())
	}
	if err := store.Probe(db); err != nil {
		t.Errorf("the store of a node that is kept is held: %v", err)
	}
	other, err := nodestart.Beside(filepath.Join(dir, "b.db")).Keep()
	if err != nil {
		t.Errorf("another node in the same folder: %v", err)
	} else {
		other()
	}
	release()
	again, err := nodestart.Beside(db).Keep()
	if err != nil {
		t.Fatalf("once it was given back: %v", err)
	}
	again()
}

// A NODE WHOSE STORE IS IN MEMORY LEAVES NOTHING, where it runs least of all: its store
// has no folder, and the one its process was started in is somebody's.
//
// Mutation: name the files after the store, whatever it is.
func TestANodeInMemoryLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, db := range []string{":memory:", ":memory:?cache=shared"} {
		node := nodestart.Beside(db)
		release, err := node.Keep()
		if err != nil {
			t.Fatal(err)
		}
		release()
		if err := errors.Join(node.AskMode(""), node.Started()); err != nil {
			t.Error(err)
		}
		if ran, err := node.HasRun(); err != nil || ran {
			t.Errorf("%s: has run = %t (%v), want false", db, ran, err)
		}
		if err := node.AskMode(statelog.ModeSeal); err == nil {
			t.Errorf("%s: a mode was kept for a start that will know nothing of it", db)
		}
		if mode, err := node.AskedMode(); err != nil || mode != "" {
			t.Errorf("%s: asked for %q (%v), want nothing", db, mode, err)
		}
	}
	if left := beside(t, dir); len(left) != 0 {
		t.Errorf("left where it ran: %v, want nothing", left)
	}
}

// beside is the names in dir.
func beside(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A NODE KEEPS THE ENGINE ID IT DREW, across starts and whatever becomes of its store's own
// file, and says which start drew it; no two nodes have one.
//
// Mutations, each red: draw one at each call; keep it in the store's file; say of each
// start that it drew it.
func TestANodeKeepsTheEngineIDItDrew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "crewlet.db")
	idOf := func(store string, wantDrawn bool) uuid.UUID {
		t.Helper()
		id, drawn, err := nodestart.Beside(store).EngineID()
		if err != nil || id == uuid.Nil || drawn != wantDrawn {
			t.Fatalf("EngineID = %v, %v, %v; want one, drawn: %v", id, drawn, err, wantDrawn)
		}
		return id
	}
	if err := os.WriteFile(path, []byte("the store"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := idOf(path, true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if again := idOf(path, false); again != first {
		t.Errorf("the next start goes by %v, want %v", again, first)
	}
	if other := idOf(filepath.Join(dir, "other.db"), true); other == first {
		t.Errorf("two nodes go by %v", other)
	}
	if left := beside(t, dir); len(left) != 2 {
		t.Errorf("beside the stores: %v, want the two ids", left)
	}
}

// A FILE THAT NAMES NO ID IS SAID AND LEFT AS IT IS, cut short, empty or anything else: a
// new id over it would make strangers of the boxes the node left on the machine.
//
// Mutations, each red: draw a new one over such a file; read the id of all zeros, which
// is no engine's, as one.
func TestAFileThatNamesNoEngineIDIsNeverDrawnOver(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "crewlet.db")
	node := nodestart.Beside(path)
	for _, held := range []string{"", "\n", uuid.NewString()[:20], uuid.Nil.String()} {
		if err := os.WriteFile(path+".engine-id", []byte(held), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, _, err := node.EngineID(); err == nil || !strings.Contains(err.Error(), path+".engine-id") {
			t.Errorf("%q reads as %v, %v; want an error that names the file", held, id, err)
		}
		if raw, err := os.ReadFile(path + ".engine-id"); err != nil || string(raw) != held {
			t.Errorf("%q now holds %q, %v", held, raw, err)
		}
	}
	id := uuid.New()
	if err := os.WriteFile(path+".engine-id", []byte(id.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, drawn, err := node.EngineID(); err != nil || drawn || got != id {
		t.Errorf("put back it reads as %v, %v, %v; want %v", got, drawn, err, id)
	}
}
