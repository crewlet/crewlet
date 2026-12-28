package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/nodestart"
)

// AN ENGINE'S BOXES ARE ITS NODE'S NEXT ENGINE'S TOO, by an id that outlives it,
// and an id that could not be read is asked for again, not remembered as lost.
//
// The first engine knows that it drew the id. One whose store is in memory has an
// id for its own life.
//
// Mutations, each red: draw the id per engine; keep the error of the first ask;
// draw one at each ask of a store in memory; tell the next engine that it drew it.
func TestAnEnginesBoxesAreItsNodesNextOnes(t *testing.T) {
	t.Parallel()
	store := filepath.Join(t.TempDir(), "node", "crewlet.db")
	engine := &hostEngine{node: nodestart.Beside(store)}
	if id, err := engine.id(); err == nil {
		t.Fatalf("an id kept in a directory that is not there: %v", id)
	}
	if err := os.Mkdir(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := engine.id()
	if err != nil || first == uuid.Nil {
		t.Fatalf("asked again it goes by %v, %v", first, err)
	}
	next := &hostEngine{node: nodestart.Beside(store)}
	if id, err := next.id(); err != nil || id != first {
		t.Errorf("the node's next engine goes by %v, %v; want %v", id, err, first)
	}
	if !engine.isNew() || next.isNew() {
		t.Errorf("the id is new to the first engine: %v, to the next: %v", engine.isNew(), next.isNew())
	}

	inMemory := &hostEngine{node: nodestart.Beside(":memory:")}
	own, err := inMemory.id()
	if again, _ := inMemory.id(); err != nil || own == uuid.Nil || again != own {
		t.Errorf("an engine with its store in memory goes by %v, then %v, %v", own, again, err)
	}
}
