package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "turso.tech/database/tursogo"
)

// The fixtures under testdata/agysave are stores copied with their logs while
// SQLite held them open, made once by gen.py there (python3's sqlite3, 1 KiB
// pages, WAL mode, no automatic checkpoint); want.json holds each one's rows
// at its log's last commit, as SQLite itself read them.
const agySaveFixtures = "testdata/agysave"

// fixture is the store and log of the fixture name; a nil log where it has none.
func fixture(t *testing.T, name string) (store, wal []byte) {
	t.Helper()
	store, err := os.ReadFile(filepath.Join(agySaveFixtures, name+".store"))
	if err != nil {
		t.Fatal(err)
	}
	wal, err = os.ReadFile(filepath.Join(agySaveFixtures, name+".wal"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return store, wal
}

// wantRows is want.json: each fixture's rows at its log's last commit.
func wantRows(t *testing.T) map[string][][]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(agySaveFixtures, "want.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][][]any
	if err = json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	return want
}

// storeRows are table t's rows of the store whose bytes are folded, read by the
// Turso driver from a file of their own, as [id, v] in id order.
func storeRows(t *testing.T, folded []byte) [][]any {
	t.Helper()
	path := filepath.Join(t.TempDir(), "saved.db")
	if err := os.WriteFile(path, folded, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("turso", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), "select id, v from t order by id")
	if err != nil {
		t.Fatalf("the folded store does not read: %v", err)
	}
	defer func() { _ = rows.Close() }()
	got := [][]any{}
	for rows.Next() {
		var id int64
		var v string
		if err = rows.Scan(&id, &v); err != nil {
			t.Fatal(err)
		}
		got = append(got, []any{float64(id), v})
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// A SAVE IS THE STORE AT ITS LOG'S LAST COMMIT, read back by another engine
// than the one that wrote it: a log's frames past its last commit are not in
// it, nor a frame torn by a crash, nor a reset log's stale frames; a store
// with no log is itself; pages the log grew the store by are in it, a page
// written twice holds its later write, and the file is as long as its header
// says the store is, as a checkpoint leaves it.
//
// Mutations, each red: leave the file at its folded length uncut; let a
// page's first write win.
func TestASaveIsTheStoreAtItsLogsLastCommit(t *testing.T) {
	t.Parallel()
	for name, want := range wantRows(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, wal := fixture(t, name)
			folded, err := foldStore(store, wal)
			if err != nil {
				t.Fatalf("foldStore: %v", err)
			}
			if got := storeRows(t, folded); !reflect.DeepEqual(got, want) {
				t.Errorf("the save holds %d rows %v, want the last commit's %d", len(got), ids(got), len(want))
			}
			if pages := int(binary.BigEndian.Uint32(folded[28:32])); len(folded) != pages*1024 {
				t.Errorf("the save runs %d bytes, and its header says %d pages of 1024", len(folded), pages)
			}
		})
	}
}

// ids are rows' ids, for a failure that does not print every row.
func ids(rows [][]any) []any {
	out := make([]any, len(rows))
	for i, r := range rows {
		out[i] = r[0]
	}
	return out
}

// walFrames are the offsets of wal's frames of pageSize, header to header.
func walFrames(wal []byte, pageSize int) []int {
	var out []int
	for at := walHeaderBytes; at+walFrameHeader+pageSize <= len(wal); at += walFrameHeader + pageSize {
		out = append(out, at)
	}
	return out
}

// reseal recomputes wal's header checksum and its frames' checksum chain, as a
// writer would have written the bytes a case changed.
func reseal(wal []byte, pageSize int) {
	order := binary.ByteOrder(binary.LittleEndian)
	if binary.BigEndian.Uint32(wal) == walMagicBE {
		order = binary.BigEndian
	}
	s0, s1 := walChecksum(order, wal[:24], 0, 0)
	binary.BigEndian.PutUint32(wal[24:], s0)
	binary.BigEndian.PutUint32(wal[28:], s1)
	for _, at := range walFrames(wal, pageSize) {
		s0, s1 = walChecksum(order, wal[at:at+8], s0, s1)
		s0, s1 = walChecksum(order, wal[at+walFrameHeader:at+walFrameHeader+pageSize], s0, s1)
		binary.BigEndian.PutUint32(wal[at+16:], s0)
		binary.BigEndian.PutUint32(wal[at+20:], s1)
	}
}

// A FRAME WHOSE CHECKSUM BREAKS THE CHAIN ENDS THE LOG, as a crash's torn
// write does: the save is the store at the commit before it, never one holding
// the bytes the checksum refused.
//
// Mutation, red: walk the frames without checking their checksums.
func TestAFrameWhoseChecksumBreaksTheChainEndsTheLog(t *testing.T) {
	t.Parallel()
	store, wal := fixture(t, "grown-in-log")
	frames := walFrames(wal, 1024)
	last := frames[len(frames)-1]
	wal[last+walFrameHeader+100] ^= 0xff
	folded, err := foldStore(store, wal)
	if err != nil {
		t.Fatalf("foldStore: %v", err)
	}
	var want [][]any
	for _, row := range wantRows(t)["grown-in-log"] {
		if row[0].(float64) <= 80 {
			want = append(want, row)
		}
	}
	if got := storeRows(t, folded); !reflect.DeepEqual(got, want) {
		t.Errorf("the save holds rows %v, want the four commits before the broken frame's (%d rows)", ids(got), len(want))
	}
}

// THE FRAMES PAST THE LOG'S LAST COMMIT ARE NOT IN A SAVE: a transaction the
// harness has written but not committed, its pages of the committed store
// among them, is left out whole, so the save is the store at the commit
// before it.
//
// Mutation, red: fold every frame the chain holds, committed or not.
func TestTheFramesPastTheLogsLastCommitAreNotInASave(t *testing.T) {
	t.Parallel()
	store, wal := fixture(t, "grown-in-log")
	frames := walFrames(wal, 1024)
	binary.BigEndian.PutUint32(wal[frames[len(frames)-1]+4:], 0)
	reseal(wal, 1024)
	folded, err := foldStore(store, wal)
	if err != nil {
		t.Fatalf("foldStore: %v", err)
	}
	var want [][]any
	for _, row := range wantRows(t)["grown-in-log"] {
		if row[0].(float64) <= 80 {
			want = append(want, row)
		}
	}
	if got := storeRows(t, folded); !reflect.DeepEqual(got, want) {
		t.Errorf("the save holds rows %v, want the four commits before the uncommitted one (%d rows)", ids(got), len(want))
	}
}

// A SAVE IS REFUSED, NEVER GUESSED, where the store or its log cannot be read
// as SQLite writes them: each case names its reason, and no store comes back.
//
// Mutations, each red: drop the store header's check, the log magic's, the
// log header checksum's, the page size's, the refusal of a break before any
// commit, or the bound on a commit's size.
func TestASaveIsRefusedWhereTheStoreOrItsLogCannotBeRead(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		fixture string
		change  func(store, wal []byte) []byte
		says    string
	}{
		"a store header not SQLite's": {"grown-in-log", func(store, wal []byte) []byte {
			copy(store, "SQLite format 2\x00")
			return wal
		}, "store's header is not SQLite's"},
		"a log magic not SQLite's": {"grown-in-log", func(_, wal []byte) []byte {
			binary.BigEndian.PutUint32(wal, 0x377f0684)
			return wal
		}, "magic"},
		"a log header failing its checksum": {"grown-in-log", func(_, wal []byte) []byte {
			wal[25] ^= 0xff
			return wal
		}, "header fails its checksum"},
		"a log of no whole header": {"grown-in-log", func(_, wal []byte) []byte {
			return wal[:20]
		}, "no whole header"},
		"a log of another page size": {"grown-in-log", func(_, wal []byte) []byte {
			binary.BigEndian.PutUint32(wal[8:], 2048)
			reseal(wal, 1024)
			return wal
		}, "pages are 2048 bytes and the store's 1024"},
		"a break before any commit": {"grown-in-log", func(_, wal []byte) []byte {
			wal[walHeaderBytes+walFrameHeader] ^= 0xff
			return wal
		}, "breaks before any commit"},
		"a commit larger than the store and log hold": {"grown-in-log", func(_, wal []byte) []byte {
			frames := walFrames(wal, 1024)
			binary.BigEndian.PutUint32(wal[frames[len(frames)-1]+4:], 1000)
			reseal(wal, 1024)
			return wal
		}, "holds 1000 pages"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, wal := fixture(t, tc.fixture)
			wal = tc.change(store, wal)
			folded, err := foldStore(store, wal)
			if err == nil || !strings.Contains(err.Error(), tc.says) || folded != nil {
				t.Errorf("foldStore answered %d bytes and %v, want no store and an error saying %q", len(folded), err, tc.says)
			}
		})
	}
}

// changingFiles stands in for the file system as a harness writing its store
// leaves it: read n of path is at(path, n), counted from 0 per path; waits
// are counted, never slept.
type changingFiles struct {
	at    func(path string, n int) []byte
	reads map[string]int
	waits int
}

func (c *changingFiles) read(path string, max int) ([]byte, error) {
	n := c.reads[path]
	c.reads[path]++
	b := c.at(path, n)
	if max > 0 && len(b) > max {
		b = b[:max]
	}
	return b, nil
}

func (c *changingFiles) wait(context.Context, time.Duration) error {
	c.waits++
	return nil
}

// A SAVE IS TAKEN FROM ONE QUIET MOMENT: where the store changes between its
// two reads (a fold), or the log's salts between its read and its header's
// (a reset), the copy is taken again, and a store that never holds still for
// a copy is refused with nothing written; never a store read at one moment
// beside a log read at another.
//
// Mutations, each red: take the copy without comparing the store's reads, or
// without comparing the log's salts; take no second copy.
func TestASaveIsTakenFromOneQuietMoment(t *testing.T) {
	t.Parallel()
	store, wal := fixture(t, "grown-in-log")
	other, _ := fixture(t, "no-log")
	reset := append([]byte(nil), wal...)
	reset[16] ^= 0xff
	cases := map[string]struct {
		at      func(isWAL bool, n int) []byte
		waits   int
		refused bool
	}{
		"a fold between the store's reads": {func(isWAL bool, n int) []byte {
			switch {
			case isWAL:
				return wal
			case n == 1:
				return other
			}
			return store
		}, 1, false},
		"a reset between the log's reads": {func(isWAL bool, n int) []byte {
			switch {
			case !isWAL:
				return store
			case n == 1:
				return reset
			}
			return wal
		}, 1, false},
		"a store never still": {func(isWAL bool, n int) []byte {
			switch {
			case isWAL:
				return wal
			case n%2 == 1:
				return other
			}
			return store
		}, agySaveTries - 1, true},
	}
	want, err := foldStore(store, wal)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			db, out := filepath.Join(dir, "live", "c.db"), filepath.Join(dir, "save", "c.db")
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				t.Fatal(err)
			}
			files := &changingFiles{reads: map[string]int{}, at: func(path string, n int) []byte {
				return tc.at(strings.HasSuffix(path, "-wal"), n)
			}}
			err := agySave(t.Context(), files, db, out)
			got, rerr := os.ReadFile(out)
			switch {
			case files.waits != tc.waits:
				t.Errorf("the save waited %d times, want %d", files.waits, tc.waits)
			case tc.refused && (err == nil || !errors.Is(rerr, fs.ErrNotExist)):
				t.Errorf("a store never still answered %v and left %d bytes at the save, want a refusal and nothing", err, len(got))
			case !tc.refused && (err != nil || string(got) != string(want)):
				t.Errorf("the save answered %v and wrote %d bytes, want the quiet copy's fold (%d bytes)", err, len(got), len(want))
			}
		})
	}
}

// A SAVE IS NEVER WRITTEN BESIDE THE LIVE STORE, where the harness may read
// or remove it: the save refuses an -out in the store's own directory.
func TestASaveIsNeverWrittenBesideTheLiveStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, _ := fixture(t, "no-log")
	db := filepath.Join(dir, "c.db")
	if err := os.WriteFile(db, store, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := agySave(t.Context(), osFiles{}, db, filepath.Join(dir, "save.db")); err == nil {
		t.Error("a save beside the live store was written")
	}
	if code := runAgySave(t.Context(), flags{db: db}, nil, nil, &strings.Builder{}, nil); code != exitUsage {
		t.Errorf("agy-save with no -out exited %d, want %d", code, exitUsage)
	}
}
