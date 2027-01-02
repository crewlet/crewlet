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
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/store"
)

// A NODE HAS RUN ONCE AN ENGINE OF IT STARTED, and stays one that has, and says nothing
// of another node whose store is in the same folder.
//
// Mutation: keep it for the folder.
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
	for range 2 { // every start says so
		if err := node.Started(); err != nil {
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
	kept, err := nodestart.Beside(db).Keep()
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
	}
	other.Release()
	kept.Release()
	again, err := nodestart.Beside(db).Keep()
	if err != nil {
		t.Fatalf("once it was given back: %v", err)
	}
	again.Release()
}

// keeps is the node whose store is at db, which this process has until the case ends or lets it go.
func keeps(t *testing.T, db string) *nodestart.Kept {
	t.Helper()
	kept, err := nodestart.Beside(db).Keep()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kept.Release)
	return kept
}

// heldBy fails the case where kept says another than want last held leases for its node.
func heldBy(t *testing.T, what string, kept *nodestart.Kept, want nodestart.Holder) {
	t.Helper()
	if last, err := kept.LastHolder(); err != nil || last != want {
		t.Errorf("%s: %+v last held its leases (%v), want %+v", what, last, err, want)
	}
}

// WHO LAST HELD LEASES FOR A NODE IS WHOEVER WROTE ITSELF DOWN LAST, and it is gone for certain only
// to one that has the very lock which that one had: a copy of the node has another, and so has a node
// whose lock was deleted beside a process that runs on. So is one on another boot of the machine, where
// a clone of all of it may have the same file.
//
// Mutations, each red: say that it is gone whatever lock it had; compare the locks' paths, or what
// stands at them; or the files alone, without the boot.
func TestALastHolderIsGoneOnlyToWhoeverHasItsLock(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "a.db")
	kept := keeps(t, db)
	heldBy(t, "a new node", kept, nodestart.Holder{})
	for _, process := range []string{"node-a:1", "node-a:2"} {
		if err := kept.Holds(process); err != nil {
			t.Fatal(err)
		}
		kept.Release()
		kept = keeps(t, db)
		heldBy(t, "after "+process, kept, nodestart.Holder{Process: process, Gone: true})
	}
	record, err := os.ReadFile(db + ".holder")
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "a.db")
	if err := os.WriteFile(copied+".holder", record, 0o600); err != nil {
		t.Fatal(err)
	}
	heldBy(t, "in a copy of the node's folder", keeps(t, copied), nodestart.Holder{Process: "node-a:2"})

	boot, err := procgroup.Boot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db+".holder", []byte(strings.Replace(string(record), boot, uuid.NewString(), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	heldBy(t, "on another boot", kept, nodestart.Holder{Process: "node-a:2"})

	if err := os.Remove(db + ".keeper"); err != nil {
		t.Fatal(err)
	}
	other := keeps(t, db) // kept has the node yet, by the file that is gone
	if err := kept.Holds("node-a:3"); err != nil {
		t.Fatal(err)
	}
	heldBy(t, "beside one whose lock was deleted", other, nodestart.Holder{Process: "node-a:3"})
}

// A FILE THAT NAMES NOBODY IS SAID, and the next process that holds leases is named in it all the same.
//
// Mutation: take it for none, or leave it as it is.
func TestAFileThatNamesNoHolderIsSaid(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "a.db")
	kept := keeps(t, db)
	for _, held := range []string{"", "node-a:1\n", `{"process":`} {
		if err := os.WriteFile(db+".holder", []byte(held), 0o600); err != nil {
			t.Fatal(err)
		}
		if last, err := kept.LastHolder(); err == nil || !strings.Contains(err.Error(), db+".holder") {
			t.Errorf("%q names %+v (%v), want an error that names the file", held, last, err)
		}
	}
	if err := kept.Holds("node-a:2"); err != nil {
		t.Fatal(err)
	}
	heldBy(t, "written anew", kept, nodestart.Holder{Process: "node-a:2", Gone: true})

	if err := errors.Join(os.Remove(db+".holder"), os.MkdirAll(filepath.Join(db+".holder", "in the way"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := kept.Holds("node-a:3"); err == nil {
		t.Error("a process that couldn't be written down was no error")
	}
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
		kept, err := node.Keep()
		if err != nil {
			t.Fatal(err)
		}
		if err := kept.Holds("node-a:1"); err != nil {
			t.Error(err)
		}
		if last, err := kept.LastHolder(); err != nil || last != (nodestart.Holder{}) {
			t.Errorf("%s: %+v held leases for it (%v), want nobody", db, last, err)
		}
		kept.Release()
		if err := node.Started(); err != nil {
			t.Error(err)
		}
		if ran, err := node.HasRun(); err != nil || ran {
			t.Errorf("%s: has run = %t (%v), want false", db, ran, err)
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

// A NODE THAT IS TO HAVE ANOTHER STORE IS THE SAME NODE: its boxes stay its own, and where its engine can't start with that store it goes on
// trying, as one that has run. What it left beside the old one stays, for it may come back to that.
//
// Mutations, each red: keep the id that was drawn beside the new store; don't say that it has run; take the files and not copies of them; leave
// one of them at the old store for good.
func TestANodeIsTheSameBesideAnotherStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from, to := nodestart.Beside(filepath.Join(dir, "old.db")), nodestart.Beside(filepath.Join(dir, "new.db"))
	id, _, err := from.EngineID()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = to.EngineID(); err != nil { // As an engine draws one that was started beside it before.
		t.Fatal(err)
	}
	if err = to.Take(from); err != nil {
		t.Fatal(err)
	}
	if ran, err := to.HasRun(); ran || err != nil {
		t.Errorf("a node that never ran has beside its next store: %v, %v", ran, err)
	}
	if err = from.Started(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = to.Take(from); err != nil {
			t.Fatal(err)
		}
	}
	for what, files := range map[string]nodestart.Files{"its next store": to, "its old one": from} {
		if got, drawn, err := files.EngineID(); got != id || drawn || err != nil {
			t.Errorf("beside %s it is %v, %v, %v, want %v", what, got, drawn, err, id)
		}
		if ran, err := files.HasRun(); !ran || err != nil {
			t.Errorf("beside %s it has run: %v, %v", what, ran, err)
		}
	}
	// Once it is never to come back to the old one, nothing is left there, which the next one is told apart from by nothing else.
	for range 2 {
		if err = from.Remove(); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := filepath.Glob(filepath.Join(dir, "old.db*")); len(left) != 0 || err != nil {
		t.Errorf("beside its old store it left %q (%v)", left, err)
	}
	if ran, err := to.HasRun(); !ran || err != nil {
		t.Errorf("beside its next store it has run: %v, %v", ran, err)
	}
}
