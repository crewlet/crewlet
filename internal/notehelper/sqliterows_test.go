package main

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// jobsStore is the fixture name of testdata/codexjobs, its log folded in.
func jobsStore(t *testing.T, name string) []byte {
	t.Helper()
	read := func(ext string) []byte {
		raw, err := os.ReadFile(filepath.Join("testdata", "codexjobs", name+ext))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	store, err := foldStore(read(".store"), read(".wal"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// EVERY ROW OF A TABLE IS READ AS SQLITE HOLDS IT, in the columns asked for by
// name: over a tree of many pages, a text past its page's room, integers of every
// size and sign, a NULL, and a column added once rows stood, which their records
// end before. A table or a column the store has not is an error, never no rows.
//
// Mutations, each red: read a tree's leaves but its last; take a column by its
// place in the question; read an integer without its sign; end a long text at
// its first page.
func TestATablesRowsAreReadAsSQLiteHoldsThem(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "codexjobs", "want.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want [][]any
	if err = json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for _, row := range want {
		for i, v := range row {
			if n, is := v.(float64); is { // JSON's numbers, each a power of two or small
				row[i] = int64(n)
			}
		}
	}
	store := jobsStore(t, "split")
	columns := []string{"kind", "job_key", "status", "worker_id", "started_at", "finished_at", "last_error", "priority"}
	got, err := tableRows(store, "jobs", columns...)
	if err != nil || len(got) != len(want) {
		t.Fatalf("%d rows are read (%v), want %d", len(got), err, len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("row %d reads as %.80v, want %.80v", i, got[i], want[i])
		}
	}
	turned, err := tableRows(store, "jobs", "started_at", "kind")
	if err != nil || len(turned) != len(want) || turned[1][0] != want[1][4] || turned[1][1] != want[1][0] {
		t.Errorf("asked for in another order the columns read as %v (%v)", turned[1], err)
	}
	for table, column := range map[string]string{"jobs": "no_such", "no_such": "kind"} {
		if rows, err := tableRows(store, table, column); err == nil {
			t.Errorf("%s of table %s reads as %d rows, want an error", column, table, len(rows))
		}
	}
}

// A STORE THAT IS NOT LAID OUT AS SQLITE LAYS ONE ENDS IN AN ERROR, never a panic
// or a walk without an end: cut short, with any one byte another, and with a tree
// whose page names one leaf twice, or itself.
//
// Mutations, each red: read a page twice; or a cell past its page's end.
func TestAStoreNotLaidOutAsOneIsRefused(t *testing.T) {
	t.Parallel()
	store := jobsStore(t, "split")
	for _, size := range []int{0, 99, 100, 1023, 1024, 5 * 1024} {
		if _, err := tableRows(store[:size], "jobs", "kind"); err == nil {
			t.Errorf("a store cut to %d bytes reads", size)
		}
	}
	root := 0
	for n := 1; n < len(store)/1024; n++ { // the one tree of more than a page's rows by its rowid
		if store[n*1024] == 0x05 {
			root = n
		}
	}
	if root == 0 {
		t.Fatal("the fixture holds no tree of several pages")
	}
	// FIRST A LEAF NAMED TWICE, where a walk that reads a page again still ends.
	twice := slices.Clone(store)
	first := root*1024 + int(binary.BigEndian.Uint16(twice[root*1024+12:]))
	copy(twice[root*1024+8:][:4], twice[first:][:4])
	if rows, err := tableRows(twice, "jobs", "kind"); err == nil {
		t.Fatalf("a tree that names a leaf twice reads as %d rows", len(rows))
	}
	for at := range store {
		for _, b := range []byte{0, 0xff} {
			if at%5 != 0 && at >= 1024 { // the first page whole, then a sample
				continue
			}
			torn := slices.Clone(store)
			torn[at] = b
			_, _ = tableRows(torn, "jobs", "kind", "last_error") // returns at all
		}
	}
	binary.BigEndian.PutUint32(store[root*1024+8:], uint32(root+1)) //nolint:gosec // a page's number
	if _, err := tableRows(store, "jobs", "kind"); err == nil {
		t.Error("a tree that names itself reads")
	}
}
