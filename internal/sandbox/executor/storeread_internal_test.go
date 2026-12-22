package executor

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexOutputsTable is Codex 0.171.0's table of what it remembers of each
// thread (memory_migrations/0001_memories.sql).
const codexOutputsTable = `CREATE TABLE stage1_outputs (thread_id TEXT PRIMARY KEY, source_updated_at INTEGER NOT NULL,
	raw_memory TEXT NOT NULL, rollout_summary TEXT NOT NULL, rollout_slug TEXT, generated_at INTEGER NOT NULL,
	usage_count INTEGER, last_usage INTEGER, selected_for_phase2 INTEGER NOT NULL DEFAULT 0,
	selected_for_phase2_source_updated_at INTEGER)`

// storedStore is body as a launch is handed a stored store.
func storedStore(body string) sandbox.HarnessMemoryFile {
	return sandbox.HarnessMemoryFile{Path: codexMemoryDatabase, Store: &sandbox.HarnessStore{Size: int64(len(body)),
		Digest: executorkeep.FileDigest(body),
		Open:   func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }}}
}

// THE THREADS CODEX'S MEMORY IS OF ARE READ AS CODEX WOULD CHOOSE THEM: the
// most used first, then the last used, then the newest; one it kept no words
// of is left out. The store leaves this node's disk with the reading, and its
// room is given back.
//
// Mutations, each red: order by time alone, keep a thread of blank words, or
// leave the store on the disk or its room held.
func TestTheThreadsOfCodexsMemoryAreReadInItsOwnOrder(t *testing.T) {
	t.Parallel()
	body := madeStore(t, codexOutputsTable, `INSERT INTO stage1_outputs
		(thread_id, source_updated_at, raw_memory, rollout_summary, generated_at, usage_count, last_usage) VALUES
		('newest', 900, 'words', '', 1, NULL, NULL), ('used-late', 100, 'words', '', 1, NULL, 950),
		('used-often', 50, '', 'words', 1, 7, 60), ('blank', 990, ' ', '', 1, 9, 990),
		('older', 300, 'words', '', 1, 0, NULL)`)
	room, dir := &storeRoom{}, t.TempDir()
	rows, err := readStore(t.Context(), storedStore(body), room.memoryRoom(dir), codexRememberedQuery)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"used-often", "50"}, {"used-late", "100"}, {"newest", "900"}, {"older", "300"}}
	if !slices.EqualFunc(rows, want, slices.Equal[[]string]) {
		t.Errorf("the memory is of %v, want %v", rows, want)
	}
	left, _ := os.ReadDir(dir)
	if spool, rebuilt := room.held(); len(left) != 0 || spool != 0 || rebuilt != 0 {
		t.Errorf("after the reading the node holds %v, %d bytes of its spool room and %d of its rebuild room", left,
			spool, rebuilt)
	}
}

// A STORE THAT CANNOT BE READ SAYS SO, and is never an empty answer, which
// would read as a memory of no thread: a store of another shape, one that is
// no SQLite file, one cut short, one whose answer is past its bound, and a
// node with no room.
//
// Mutation, red: answer nothing in place of any one of them.
func TestAStoreThatCannotBeReadIsNoEmptyAnswer(t *testing.T) {
	t.Parallel()
	whole := madeStore(t, codexOutputsTable)
	short := storedStore(whole)
	short.Store.Size++
	full := errors.New("no room")
	for name, c := range map[string]struct {
		file  sandbox.HarnessMemoryFile
		query string
		room  sandbox.MemoryRoom
		says  string
	}{
		"another shape": {file: storedStore(madeStore(t, `CREATE TABLE other (n INTEGER)`)), says: "stage1_outputs"},
		"no store":      {file: storedStore(strings.Repeat("no store ", 200)), says: "no SQLite file"},
		"cut short":     {file: short, says: "bytes of it were read"},
		"past its bound": {file: storedStore(whole), query: "SELECT hex(zeroblob(200000))",
			says: "came to more than"},
		"no room": {file: storedStore(whole), room: func(context.Context) (sandbox.SessionSpool, error) {
			return sandbox.SessionSpool{}, full
		}, says: "no room"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.query == "" {
				c.query = codexRememberedQuery
			}
			if c.room == nil {
				c.room = (&storeRoom{}).memoryRoom(t.TempDir())
			}
			rows, err := readStore(t.Context(), c.file, c.room, c.query)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("it answered %v (%v), want an error saying %q", rows, err, c.says)
			}
		})
	}
}
