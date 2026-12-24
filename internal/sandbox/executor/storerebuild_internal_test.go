package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/store"
)

// The engine values and the shape the rebuild's fixtures plant
// (testdata/storerebuild/gen.py).
const (
	storeValue  = "plantedvalue-0123456789abcdef-zz"
	storeValue2 = "plantedvalue-fedcba9876543210-zz"
)

var storeShape = "sk-ant-api03-" + strings.Repeat("Q", 40)

// storeFixture is testdata/storerebuild/<name>.
func storeFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "storerebuild", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// errRoomFull is a case's room refusing what it was asked.
var errRoomFull = errors.New("the test's room is full")

// storeRoom is a case's two rooms: the take's spool room, which its spool and
// its stores set aside take from, and the rebuild room each rebuild reserves
// of; each refused past its bound (0, none), with what it holds now and the
// most it held, and every reservation asked of the rebuild room.
type storeRoom struct {
	mu                                       sync.Mutex
	spool, rebuild                           int64
	spoolUsed, spoolPeak, rebuilt, rebuiltAt int64
	asked                                    []int64
}

// place is a spool in dir in r's rooms.
func (r *storeRoom) place(dir string) spoolPlace {
	return spoolPlace{dir: dir,
		take: func(n int64) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.spool > 0 && r.spoolUsed+n > r.spool {
				return fmt.Errorf("spool: %w", errRoomFull)
			}
			r.spoolUsed += n
			r.spoolPeak = max(r.spoolPeak, r.spoolUsed)
			return nil
		},
		give: func(n int64) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.spoolUsed -= n
		},
		rebuild: func(_ context.Context, n int64) (func(), error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.asked = append(r.asked, n)
			if r.rebuild > 0 && r.rebuilt+n > r.rebuild {
				return nil, fmt.Errorf("rebuild: %w", errRoomFull)
			}
			r.rebuilt += n
			r.rebuiltAt = max(r.rebuiltAt, r.rebuilt)
			return sync.OnceFunc(func() {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.rebuilt -= n
			}), nil
		}}
}

// held is what r's rooms hold now.
func (r *storeRoom) held() (spool, rebuilt int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.spoolUsed, r.rebuilt
}

// rebuildAnywhere is a rebuild room that is never full.
func rebuildAnywhere(context.Context, int64) (func(), error) { return func() {}, nil }

// storeFile is a regular member named name holding body.
func storeFile(name, body string) tarMember {
	return tarMember{h: tar.Header{Name: name, Mode: 0o600, Typeflag: tar.TypeReg}, body: body}
}

// scrubbedStores is members scrubbed as a take's tar is, the values taken out,
// spooled in a directory of its own in room: the kept archive's members by
// name and in order. It holds that the scrub left nothing in its directory and
// nothing of the room taken, however it ended.
func scrubbedStores(t *testing.T, members []tarMember, values []string, room *storeRoom,
	ended func(dir string) error) (map[string][]byte, []string, error) {
	t.Helper()
	dir := t.TempDir()
	archive := tarOfMembers(t, members)
	b := testBounds.spooling(room.place(dir))
	if ended != nil {
		b.ended = func() error { return ended(dir) }
	}
	var out bytes.Buffer
	err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out, newScrubber(values), b)
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("the scrub left %d files in its directory: %v", len(left), left)
	}
	if spool, rebuilt := room.held(); spool != 0 || rebuilt != 0 {
		t.Errorf("the scrub left %d bytes of its spool room and %d of its rebuild room taken", spool, rebuilt)
	}
	if err != nil {
		return nil, nil, err
	}
	zr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	kept := map[string][]byte{}
	var order []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return kept, order, nil
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		kept[h.Name], order = body, append(order, h.Name)
	}
}

// openStore is body written to a file and opened through the driver.
func openStore(t *testing.T, body []byte) *sql.DB {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenForeign(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// rowsOf is every row of table, its rowid first, in rowid order.
func rowsOf(t *testing.T, db *sql.DB, table string) [][]any {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT rowid, * FROM "+quoteIdent(table)+" ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, _ := rows.Columns()
	var all [][]any
	for rows.Next() {
		row, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	return all
}

// pragma is the store's answer to `PRAGMA name`.
func pragma(t *testing.T, db *sql.DB, name string) int64 {
	t.Helper()
	var v int64
	if err := db.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// noValueIn reports, as errors of t, every engine value, stretch of one of
// [windowBytes] and shape what holds.
func noValueIn(t *testing.T, what string, body []byte, values ...string) {
	t.Helper()
	for _, v := range values {
		for i := 0; i+windowBytes <= len(v); i++ {
			if bytes.Contains(body, []byte(v[i:i+windowBytes])) {
				t.Errorf("%s holds %q of an engine value", what, v[i:i+windowBytes])
			}
		}
	}
	if bytes.Contains(body, []byte(storeShape)) {
		t.Errorf("%s holds the planted shape of a secret", what)
	}
}

// AN ANTIGRAVITY CONVERSATION IS KEPT WITH NO VALUE ANYWHERE IN ITS FILE, ITS
// ROWS WHOLE: the store, on 1.5.30's recorded schema, holds the value in blobs
// that straddle overflow pages and in a deleted row's freed pages, and the
// rebuilt file holds none of it, nor any twelve bytes of it, nor the shape;
// every row is kept at its rowid with every value at its own length and kind,
// the value's place holding its marker; the page size and user_version carry;
// it is kept after the archive's other members, set aside gzipped and rebuilt
// in a reservation of twice its size and the copy's log.
//
// Mutations, each red: copy the store as it came; scrub no blob; drop the
// shape pass; fit the marker to another length; keep no rowid; set it aside
// raw; reserve another size.
func TestARebuiltStoreHoldsNoValueTheScrubTakesOut(t *testing.T) {
	t.Parallel()
	src := storeFixture(t, "agy-1.5.30.store")
	if !strings.Contains(src, storeValue) || !strings.Contains(src, storeShape) {
		t.Fatal("the fixture plants no value or shape")
	}
	room := &storeRoom{}
	kept, order, err := scrubbedStores(t, []tarMember{storeFile("conversations/c1.db", src),
		storeFile("notes.txt", "a note")}, []string{storeValue}, room, nil)
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	if strings.Join(order, " ") != "notes.txt conversations/c1.db" {
		t.Errorf("the kept archive holds %v, want the note, then the store", order)
	}
	if want := int64(len(src)); !slices.Equal(room.asked, []int64{want}) {
		t.Errorf("the rebuild reserved room for %v bytes, want the store's %d", room.asked, want)
	}
	if room.spoolPeak == 0 || room.spoolPeak >= int64(len(src)) {
		t.Errorf("the spool's room held %d bytes at most, want the store set aside gzipped, under its %d",
			room.spoolPeak, len(src))
	}
	rebuilt := kept["conversations/c1.db"]
	noValueIn(t, "the rebuilt store", rebuilt, storeValue)
	from, to := openStore(t, []byte(src)), openStore(t, rebuilt)
	if got := pragma(t, to, "page_size"); got != 32768 {
		t.Errorf("page_size %d, want the store's 32768", got)
	}
	if got := pragma(t, to, "user_version"); got != 1 {
		t.Errorf("user_version %d, want the store's 1", got)
	}
	marker := []byte("[r1]" + strings.Repeat("*", len(storeValue)-4))
	for _, table := range []string{"trajectory_meta", "steps", "gen_metadata", "executor_metadata",
		"parent_references", "trajectory_metadata_blob", "battle_mode_infos"} {
		want, got := rowsOf(t, from, table), rowsOf(t, to, table)
		if len(got) != len(want) {
			t.Errorf("%s holds %d rows, want the store's %d", table, len(got), len(want))
			continue
		}
		for i := range want {
			for j := range want[i] {
				w, g := want[i][j], got[i][j]
				wb, wok := w.([]byte)
				gb, gok := g.([]byte)
				ws, wsok := w.(string)
				gs, gsok := g.(string)
				switch {
				case wok && gok:
					sameBytesButValue(t, table, wb, gb, marker)
				case wsok && gsok:
					sameBytesButValue(t, table, []byte(ws), []byte(gs), marker)
				case w != g:
					t.Errorf("%s row %d column %d is %v (%T), want the store's %v (%T)", table, i, j, g, g, w, w)
				}
			}
		}
	}
}

// sameBytesButValue reports where got is not want with each engine value
// replaced by marker, and each of the shape's places by a marker of the
// store's own.
func sameBytesButValue(t *testing.T, table string, want, got, marker []byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s holds a value of %d bytes, want the store's %d", table, len(got), len(want))
		return
	}
	expect := bytes.ReplaceAll(want, []byte(storeValue), marker)
	for from := 0; ; {
		at := bytes.Index(expect[from:], []byte(storeShape))
		if at < 0 {
			break
		}
		at += from
		if !ownMarker(got[at : at+len(storeShape)]) {
			t.Errorf("%s holds %q where the shape was, not a marker", table, got[at:at+len(storeShape)])
		}
		copy(expect[at:], got[at:at+len(storeShape)])
		from = at + len(storeShape)
	}
	if !bytes.Equal(got, expect) {
		t.Errorf("%s holds a value changed past the value and the shape:\n%q\nwant\n%q", table, got, expect)
	}
}

// A STORE'S WRITE-AHEAD LOG IS REPLAYED INTO ITS REBUILD, NEVER KEPT APART:
// every row of a store only in its log comes back, all three hundred, scrubbed,
// whether the archive holds the log before or after the store, and the kept
// archive holds no log; its rebuild reserves room for the store and the log.
//
// Mutations, each red: set the log aside under any other name than the
// store's, and the rows come back none; reserve for the store alone.
func TestAStoresWriteAheadLogIsReplayedIntoItsRebuild(t *testing.T) {
	t.Parallel()
	db, log := storeFixture(t, "wal-only.store"), storeFixture(t, "wal-only.wal")
	for name, members := range map[string][]tarMember{
		"log after": {storeFile("s/session.sqlite", db), storeFile("s/session.sqlite-wal", log)},
		"log first": {storeFile("s/session.sqlite-wal", log), storeFile("s/session.sqlite", db)},
	} {
		room := &storeRoom{}
		kept, order, err := scrubbedStores(t, members, []string{storeValue}, room, nil)
		if err != nil {
			t.Fatalf("%s: the scrub: %v", name, err)
		}
		if want := int64(len(db) + len(log)); !slices.Equal(room.asked, []int64{want}) {
			t.Errorf("%s: the rebuild reserved room for %v bytes, want the %d of the store and its log", name,
				room.asked, want)
		}
		if strings.Join(order, " ") != "s/session.sqlite" {
			t.Errorf("%s: the kept archive holds %v, want the store alone", name, order)
		}
		rows := rowsOf(t, openStore(t, kept["s/session.sqlite"]), "t")
		if len(rows) != 300 {
			t.Errorf("%s: the rebuilt store holds %d rows, want the log's 300", name, len(rows))
		}
		noValueIn(t, name, kept["s/session.sqlite"], storeValue)
	}
}

// DISTINCT VALUES KEEP DISTINCT MARKERS IN A UNIQUE, INDEXED COLUMN: two
// engine values of one length, each in a unique column's row, are each kept,
// as `[r1]` and `[r2]`, so the column's index holds both and the store is
// kept.
//
// Mutation: number every marker 1, and the store is refused as colliding.
func TestDistinctValuesKeepDistinctMarkersInAUniqueColumn(t *testing.T) {
	t.Parallel()
	kept, _, err := scrubbedStores(t, []tarMember{storeFile("u.db", storeFixture(t, "unique.store"))},
		[]string{storeValue, storeValue2}, &storeRoom{}, nil)
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	rows := rowsOf(t, openStore(t, kept["u.db"]), "k")
	fill := strings.Repeat("*", len(storeValue)-4)
	if len(rows) != 2 || rows[0][1] != "note [r1]"+fill || rows[1][1] != "note [r2]"+fill {
		t.Errorf("the unique column holds %v, want each value its own marker", rows)
	}
}

// A REBUILD CARRIES WHAT A STORE HOLDS BESIDE ITS ROWS: user_version,
// application_id, its page size, and its index, view and trigger, and no
// object of the driver's own; and each row keeps its rowid where no column
// names it, past a gap a deleted row left.
//
// Mutations, each red: leave out the header's pragmas or the schema's later
// objects; let the copy number its rows.
func TestARebuildCarriesTheStoresHeaderAndSchema(t *testing.T) {
	t.Parallel()
	kept, _, err := scrubbedStores(t, []tarMember{storeFile("h.db", storeFixture(t, "header.store"))},
		[]string{storeValue}, &storeRoom{}, nil)
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	db := openStore(t, kept["h.db"])
	for name, want := range map[string]int64{"user_version": 7, "application_id": 305419896, "page_size": 8192} {
		if got := pragma(t, db, name); got != want {
			t.Errorf("%s %d, want the store's %d", name, got, want)
		}
	}
	var names []string
	rows, err := db.QueryContext(t.Context(), "SELECT name FROM sqlite_schema ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		names = append(names, n)
	}
	if got := strings.Join(names, " "); got != "a a_v at av b" {
		t.Errorf("the rebuilt store's schema names %s, want the store's", got)
	}
	if got := len(rowsOf(t, db, "a")); got != 5 {
		t.Errorf("the rebuilt store holds %d rows, want the store's 5", got)
	}
	var rowids []string
	for _, row := range rowsOf(t, db, "b") {
		rowids = append(rowids, fmt.Sprint(row[0]))
	}
	if got := strings.Join(rowids, " "); got != "1 3 4 5" {
		t.Errorf("the rebuilt table without a rowid column holds rowids %s, want the store's 1 3 4 5", got)
	}
}

// A REBUILD KEEPS A STORE'S VALUES BYTE FOR BYTE, whatever type a column
// declares: a text in a column declared DATE, DATETIME or TIMESTAMP, which
// the driver would read as a time and write in its own format, and a value
// past the size the rebuild copies apart, at its rowid. A store of 512-byte
// pages is written at 4096.
//
// Mutations, each red: read the columns by name, not `+column`; leave out
// the rows set apart; write the copy at the store's page size below 4096.
func TestARebuildKeepsAStoresValuesByteForByte(t *testing.T) {
	t.Parallel()
	built := filepath.Join(t.TempDir(), "s")
	db, err := store.CreateForeign(t.Context(), built)
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("a large value, ", storeRowApartBytes/8)
	for _, q := range []string{"PRAGMA page_size = 512",
		"CREATE TABLE t (at TIMESTAMP, d DATETIME, day DATE, v TEXT)",
		"INSERT INTO t VALUES ('2025-01-02 03:04:05', '2025-01-02 03:04:05.123', '2025-01-02', 'small')",
		"INSERT INTO t VALUES ('Jan 2', 'not a time', '', '" + large + "')",
		"INSERT INTO t VALUES (1735787045, NULL, 'x', 'after the large one')",
		"PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err = db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	kept, _, err := scrubbedStores(t, []tarMember{storeFile("s.db", string(body))}, []string{storeValue},
		&storeRoom{}, nil)
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	raw := func(db *sql.DB) []string {
		rows, err := db.QueryContext(t.Context(),
			"SELECT rowid, typeof(at), hex(at), hex(d), hex(day), hex(v) FROM t ORDER BY rowid")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var id, typ, at, d, day, v string
			if err := rows.Scan(&id, &typ, &at, &d, &day, &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, strings.Join([]string{id, typ, at, d, day, v}, " "))
		}
		return out
	}
	copied := openStore(t, kept["s.db"])
	if want, got := raw(openStore(t, body)), raw(copied); !slices.Equal(got, want) || len(got) != 3 {
		for i := range min(len(got), len(want)) {
			if got[i] != want[i] {
				t.Errorf("row %d of the rebuilt store is %.120s, want the store's %.120s", i, got[i], want[i])
			}
		}
		t.Errorf("the rebuilt store holds %d rows, want the store's %d byte for byte", len(got), len(want))
	}
	if got := pragma(t, copied, "page_size"); got != storeCopyPageFloor {
		t.Errorf("a store of 512-byte pages was written at %d, want %d", got, storeCopyPageFloor)
	}
}

// A REBUILD FIRES NO TRIGGER ON THE ROWS IT COPIES: its triggers are created
// once every row is in, the rows copied apart included, so the copy holds
// the rows a trigger wrote in the store and no more. A large row sits between
// two small ones, so the copy inserts it last, out of rowid order.
//
// Mutation: create the triggers before the rows, and the trigger writes its
// rows again (the copy of its table then collides, or holds them twice).
func TestARebuildFiresNoTriggerOnTheRowsItCopies(t *testing.T) {
	t.Parallel()
	built := filepath.Join(t.TempDir(), "s")
	db, err := store.CreateForeign(t.Context(), built)
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("a large value, ", storeRowApartBytes/8)
	for _, q := range []string{"CREATE TABLE t (v TEXT)", "CREATE TABLE seen (id INTEGER)",
		"CREATE TRIGGER g AFTER INSERT ON t BEGIN INSERT INTO seen VALUES (new.rowid); END",
		"INSERT INTO t VALUES ('small')", "INSERT INTO t VALUES ('" + large + "')",
		"INSERT INTO t VALUES ('after the large one')", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err = db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	kept, _, err := scrubbedStores(t, []tarMember{storeFile("s.db", string(body))}, []string{storeValue},
		&storeRoom{}, nil)
	if err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	read := func(db *sql.DB, q string) []string {
		rows, err := db.QueryContext(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				t.Fatal(err)
			}
			out = append(out, a+" "+b)
		}
		return out
	}
	original, copied := openStore(t, body), openStore(t, kept["s.db"])
	for _, q := range []string{"SELECT rowid, hex(v) FROM t ORDER BY rowid",
		"SELECT rowid, id FROM seen ORDER BY rowid",
		"SELECT name, tbl_name FROM sqlite_schema WHERE type = 'trigger'"} {
		want, got := read(original, q), read(copied, q)
		if len(want) == 0 || len(want) != 3 && !strings.Contains(q, "sqlite_schema") {
			t.Fatalf("%s: the store holds %q, want its rows to compare", q, want)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the rebuilt store holds %.200q, want the store's %.200q", q, got, want)
		}
	}
}

// A STORE OF SMALL PAGES WHOSE ROWS OVERFLOW 4096 IS REFUSED PAST ITS ROOM,
// naming the store and its size: written at 4096-byte pages, a 4 KiB row no
// longer fits one and its copy grows an eighth (12.6%, measured), past the
// 3/64 and 4 MiB of slack its rebuild's room holds from about 51 MiB. No
// harness writes pages under 4096.
//
// Mutations, each red: write the copy at the store's 512-byte pages (a CPU
// refusal, or kept); leave the store's name or size out of the refusal.
func TestAStoreOfSmallPagesPastItsRoomIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	built := filepath.Join(t.TempDir(), "s")
	db, err := store.CreateForeign(t.Context(), built)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA page_size = 512", "CREATE TABLE t (v BLOB)"} {
		if _, err = db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	row := make([]byte, 4<<10)
	for i := range 56 << 20 / len(row) {
		row[0], row[1] = byte(i), byte(i>>8) // no two alike, as a harness's rows are not
		if _, err = tx.ExecContext(t.Context(), "INSERT INTO t VALUES (?)", row); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(built + storeLogSuffix)
	n := int64(len(body) + len(log))
	e := &asideStore{name: "pages.db", dir: t.TempDir(), storeN: int64(len(body)), logN: int64(len(log))}
	if err := os.WriteFile(e.storePath(), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if len(log) > 0 {
		if err := os.WriteFile(e.logPath(), log, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err = rebuildStore(t.Context(), e, io.Discard, newScrubber([]string{storeValue}), nil)
	if says := fmt.Sprintf("the store pages.db is not kept: %d bytes with its log, its copy", n); err == nil ||
		!strings.Contains(err.Error(), says) || !strings.Contains(err.Error(), "its rebuild holds for them") {
		t.Errorf("a store of %d bytes of 4 KiB rows at 512-byte pages rebuilt with %v, want refused past its "+
			"room saying %q", n, err, says)
	}
}

// A STORE THE REBUILD CANNOT KEEP REFUSES THE TAKE, NAMED, AND LEAVES NOTHING
// BEHIND: no SQLite file, UTF-16 text, a virtual table, a table WITHOUT ROWID,
// a table named as the driver's own, the driver's sequence of a table with no
// AUTOINCREMENT (the word only in a string and a comment), two values the
// scrub made one in a unique column (under UNIQUE and under REPLACE), a log
// without its store, a hot rollback journal, a store twice, no spool room, no
// rebuild room, and a take ended mid-rebuild; each a refusal saying why, its
// files removed and both rooms given back.
//
// Mutations, each red: insert under the table's own conflict clause; let a
// journal through; drop the header's checks; leave a store's directory; skip
// every object named as the driver's; skip the driver's sequence of any table.
func TestAStoreTheRebuildCannotKeepIsRefusedByName(t *testing.T) {
	t.Parallel()
	agy := storeFixture(t, "agy-1.5.30.store")
	for name, c := range map[string]struct {
		members        []tarMember
		spool, rebuild int64
		ended          func(dir string) error
		says           string
	}{
		"no SQLite file": {members: []tarMember{storeFile("x.db", "just some text, no database")}, says: "no SQLite file"},
		"UTF-16": {members: []tarMember{storeFile("x.db", storeFixture(t, "utf16.store"))},
			says: "its text is UTF-16"},
		"a virtual table": {members: []tarMember{storeFile("x.db", storeFixture(t, "virtual.store"))}, says: "virtual table"},
		"WITHOUT ROWID": {members: []tarMember{storeFile("x.db", storeFixture(t, "without-rowid.store"))},
			says: "WITHOUT ROWID"},
		"a table named as the driver's": {members: []tarMember{storeFile("x.db",
			storeFixture(t, "driver-table.store"))}, says: "the driver keeps for its own"},
		"the driver's sequence of no AUTOINCREMENT table": {members: []tarMember{storeFile("x.db",
			storeFixture(t, "driver-sequence-orphan.store"))}, says: "the driver keeps for its own"},
		"a collision under UNIQUE": {members: []tarMember{storeFile("x.db", storeFixture(t, "collide-unique.store"))},
			says: "collide"},
		"a collision under REPLACE": {members: []tarMember{storeFile("x.db",
			storeFixture(t, "collide-replace.store"))}, says: "collide"},
		"a log without its store": {members: []tarMember{storeFile("x.db-wal", "frames")},
			says: "write-ahead log without the store"},
		"a rollback journal": {members: []tarMember{storeFile("x.db", agy), storeFile("x.db-journal",
			hotJournalFile)}, says: "rollback journal"},
		"a store twice": {members: []tarMember{storeFile("x.db", agy), storeFile("x.db", agy)}, says: "twice"},
		"no rebuild room": {members: []tarMember{storeFile("x.db", agy)}, rebuild: 1,
			says: "rebuild: the test's room is full"},
		"no spool room to set it aside": {members: []tarMember{storeFile("x.db", agy)}, spool: 1,
			says: "spool: the test's room is full"},
		"an ended take": {members: []tarMember{storeFile("x.db", agy)}, says: context.Canceled.Error(),
			ended: func(dir string) error {
				if copies, _ := filepath.Glob(filepath.Join(dir, storeDirPrefix+"*", "copy")); len(copies) > 0 {
					return context.Canceled
				}
				return nil
			}},
	} {
		_, _, err := scrubbedStores(t, c.members, []string{storeValue},
			&storeRoom{spool: c.spool, rebuild: c.rebuild}, c.ended)
		if err == nil || !errors.Is(err, errRedaction) && !errors.Is(err, context.Canceled) &&
			!errors.Is(err, errRoomFull) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: the scrub ended %v, want a refusal saying %q", name, err, c.says)
		}
	}
}

// hotJournalFile is a rollback journal whose header counts one page, as a write
// that did not end leaves it; endedJournalFile the same one once its write has
// ended under journal_mode=PERSIST, which zeroes the header and leaves the
// pages.
var (
	hotJournalFile   = sqliteJournalMagic + "\x00\x00\x00\x01" + strings.Repeat("p", 512)
	endedJournalFile = strings.Repeat("\x00", 28) + hotJournalFile[28:]
)

// ONLY A HOT JOURNAL REFUSES ITS STORE, by SQLite's own header: its magic and a
// page count that is not zero, "until the end of the file" among them. A header
// PERSIST zeroed, a count of zero, a file cut short of a header and one of
// other bytes hold no page to play back. Mutations, each red: call every
// journal hot; ignore the count; ignore the magic; read the count
// little-endian.
func TestOnlyAHotJournalRefusesItsStore(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		journal string
		hot     bool
	}{
		"one page":                {hotJournalFile, true},
		"pages to the file's end": {sqliteJournalMagic + "\xff\xff\xff\xff", true},
		"ended under PERSIST":     {endedJournalFile, false},
		"no page yet":             {sqliteJournalMagic + "\x00\x00\x00\x00" + strings.Repeat("p", 512), false},
		"cut short":               {hotJournalFile[:10], false},
		"empty":                   {"", false},
		"other bytes":             {strings.Repeat("p", 512), false},
	} {
		if hot, err := hotJournal(strings.NewReader(c.journal)); err != nil || hot != c.hot {
			t.Errorf("%s: a journal reads as hot %v (%v), want %v", name, hot, err, c.hot)
		}
	}
	if _, err := hotJournal(failingReader{errRoomFull}); !errors.Is(err, errRoomFull) {
		t.Errorf("a journal that could not be read answers %v, want the read's failure", err)
	}
}

// A SESSION'S STORE IS KEPT WITHOUT A JOURNAL WHOSE WRITE ENDED: the archive
// holds the store rebuilt and no journal. Mutation: refuse every journal, or
// let one through.
func TestASessionsStoreIsKeptWithoutItsEndedJournal(t *testing.T) {
	t.Parallel()
	kept, _, err := scrubbedStores(t, []tarMember{storeFile("x.db", storeFixture(t, "agy-1.5.30.store")),
		storeFile("x.db-journal", endedJournalFile)}, []string{storeValue}, &storeRoom{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, held := kept["x.db"]; !held || len(kept) != 1 {
		t.Errorf("the archive keeps %d members, the store among them %v; want the store alone", len(kept), held)
	}
}

// rebuiltOnce is body rebuilt as a store of one take, refused by nothing.
func rebuiltOnce(t *testing.T, body []byte) []byte {
	t.Helper()
	e := &asideStore{name: "s.db", dir: t.TempDir(), storeN: int64(len(body))}
	if err := os.WriteFile(e.storePath(), body, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := rebuildStore(t.Context(), e, &out, newScrubber([]string{storeValue}), nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// writableStore is body written to a file and opened through the driver to
// write, as a harness writes a restored store, and where it is.
func writableStore(t *testing.T, body []byte) (*sql.DB, string) {
	t.Helper()
	db := openStore(t, body)
	if _, err := db.ExecContext(t.Context(), "PRAGMA query_only = 0"); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := db.QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name = 'main'").
		Scan(&path); err != nil {
		t.Fatal(err)
	}
	return db, path
}

// sequencesOf is each AUTOINCREMENT table's sequence db holds, by its table's
// name lowercased.
func sequencesOf(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT name, seq FROM sqlite_sequence")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for rows.Next() {
		var name string
		var seq int64
		if err := rows.Scan(&name, &seq); err != nil {
			t.Fatal(err)
		}
		got[strings.ToLower(name)] = seq
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return got
}

// insertedID is the id a harness's next row in table takes.
func insertedID(t *testing.T, db *sql.DB, table string) int64 {
	t.Helper()
	res, err := db.ExecContext(t.Context(), "INSERT INTO "+table+"(v) VALUES ('next')")
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// AN AUTOINCREMENT TABLE'S SEQUENCE IS CARRIED, so a restored store's next row
// takes an id no row of it ever had: s gave 1-5 and lost 5 (its sequence past
// its largest id), Emptied gave 1-3 and lost them all, where the copy's rows
// would say 4 and nothing. A store whose AUTOINCREMENT tables are all dropped
// (Codex 0.171's state_5) keeps an empty sqlite_sequence and is kept. Over two
// takes with a harness writing between them (a row taken and lost, then its
// sequence moved on as SQLite alone moves it), the next row still takes an id
// past every one given; and a rebuilt store rebuilt again is the same bytes.
//
// Mutations, each red: carry nothing; keep the copy's value over the store's;
// refuse sqlite_sequence; skip no driver's sequence; insert under the
// store's spelling of the name.
func TestAnAutoincrementSequenceIsCarriedPastEveryIdTheStoreGave(t *testing.T) {
	t.Parallel()
	once := rebuiltOnce(t, []byte(storeFixture(t, "autoincrement.store")))
	if got := sequencesOf(t, openStore(t, once)); len(got) != 2 || got["s"] != 5 || got["emptied"] != 3 {
		t.Errorf("the rebuilt store's sequences are %v, want s at 5 and emptied at 3", got)
	}
	if twice := rebuiltOnce(t, once); !bytes.Equal(once, twice) {
		t.Errorf("a rebuilt store rebuilt again came back %d bytes unlike its %d", len(twice), len(once))
	}
	db, path := writableStore(t, once)
	if id := insertedID(t, db, "s"); id != 6 {
		t.Errorf("a restored store's next row took id %d, want 6, past the 5 its store gave", id)
	}
	for _, q := range []string{"DELETE FROM s WHERE id = 6", "UPDATE sqlite_sequence SET seq = 9 WHERE lower(name) = 's'",
		"PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := writableStore(t, rebuiltOnce(t, written))
	if id := insertedID(t, again, "s"); id != 10 {
		t.Errorf("a store written between two takes gave its next row id %d, want 10, past the 9 it gave", id)
	}
	if id := insertedID(t, again, "emptied"); id != 4 {
		t.Errorf("a table that lost every row gave its next row id %d, want 4", id)
	}
	empty := openStore(t, rebuiltOnce(t, []byte(storeFixture(t, "sequence-empty.store"))))
	if rows := rowsOf(t, empty, "t"); len(rows) != 1 {
		t.Errorf("a store with an empty sqlite_sequence rebuilt to rows %v, want its one row", rows)
	}
}

// ONLY THE AUTOINCREMENT KEYWORD MARKS A TABLE'S SEQUENCE AS THE DRIVER'S: the
// word in a table's CREATE text, in any case, never inside a string, a quoted
// name or a comment, nor as part of a longer word; anywhere else, the
// sequence named for the table is refused rather than skipped.
//
// Mutations, each red: read the keyword anywhere in the text; read through any
// one kind of quote or comment; read the keyword within a longer word.
func TestOnlyTheAutoincrementKeywordMarksATablesSequenceAsTheDrivers(t *testing.T) {
	t.Parallel()
	for create, want := range map[string]bool{
		"CREATE TABLE s(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT)":            true,
		"CREATE TABLE s(id integer primary key autoincrement)":                    true,
		"CREATE TABLE s(id INTEGER PRIMARY KEY\n\tAUTOINCREMENT)":                 true,
		"CREATE TABLE s(v DEFAULT 'it''s', id INTEGER PRIMARY KEY AUTOINCREMENT)": true,
		"CREATE TABLE s(id INTEGER PRIMARY KEY, v DEFAULT 'AUTOINCREMENT')":       false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY, v DEFAULT 'it''s AUTOINCREMENT')": false,
		`CREATE TABLE s(id INTEGER PRIMARY KEY, "AUTOINCREMENT" TEXT)`:            false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY, `AUTOINCREMENT` TEXT)":            false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY, [AUTOINCREMENT] TEXT)":            false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY -- AUTOINCREMENT\n)":               false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY /* AUTOINCREMENT */)":              false,
		"CREATE TABLE s(id INTEGER PRIMARY KEY, notAUTOINCREMENT TEXT)":           false,
	} {
		if got := autoincrementTable(create); got != want {
			t.Errorf("%q declares AUTOINCREMENT: %v, want %v", create, got, want)
		}
	}
}

// THE CHECK OF A REBUILT FILE REFUSES WHAT THE SCRUB TAKES OUT, ANYWHERE IN
// IT: an engine value, twelve bytes of one (a value cut across a page's end),
// and a token, behind a marker's form too; never the store's own markers, nor a
// password's name with what the file holds next, which is no value of the store's
// ([rebuild.readBack] reads those), nor text that holds none.
//
// Mutation: drop any of the three passes, and its file is kept.
func TestTheCheckOfARebuiltFileRefusesWhatTheScrubTakesOut(t *testing.T) {
	t.Parallel()
	s := newScrubber([]string{storeValue})
	for body, refused := range map[string]bool{
		"\x00\x05" + storeValue + "\x00":                         true,
		"\x00page end " + storeValue[7:19] + "\x00":              true,
		"\x00" + storeShape + "\x00":                             true,
		"\x00password=[r1]" + strings.Repeat("*", 20) + "\x00\n": false,
		"\x00[r1]" + storeShape + "\x00":                         true,
		"\x00type your password:next words of a record\x00":      false,
		"\x00plain words of a step, no secret in them\x00":       false,
	} {
		p := filepath.Join(t.TempDir(), "copy")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkRebuilt("x.db", p, s); (err != nil) != refused {
			t.Errorf("the check of %q answered %v, want refused %v", body, err, refused)
		}
	}
}

// A STORE'S MARKER IS ITS VALUE'S OWN LENGTH AND NUMBER: `[r<N>]` filled with
// `*`, `*` alone where the tag does not fit, the same text the same marker,
// and each marker is read back as the store's own, never anything else.
//
// Mutation: number by a hash, cut the tag, or pad to another length.
func TestAStoresMarkerIsItsValuesLengthAndNumber(t *testing.T) {
	t.Parallel()
	m := &storeMarkers{of: map[string]int{}}
	for _, c := range []struct{ secret, want string }{
		{"abcdefgh", "[r1]****"}, {"zyxwvuts", "[r2]****"}, {"abcdefgh", "[r1]****"}, {"abc", "***"},
	} {
		got := m.fit([]byte(c.secret))
		if string(got) != c.want || !ownMarker(got) {
			t.Errorf("the marker of %q is %q, want %q", c.secret, got, c.want)
		}
	}
	for _, b := range []string{"[r1]x", "[r]**", "[s1]**", "ab"} {
		if ownMarker([]byte(b)) {
			t.Errorf("%q read as a store's marker", b)
		}
	}
}

// A GROK BUILD SESSION'S STORES, REBUILT, EXPORT ITS RECORD: each real 2.0.15
// archive taken whole (its subagent's store beside its own), its user's words
// taken out as engine values, and each rebuilt store, exported by the
// session-store helper, is the record the session's store exports with each
// value's place holding a marker of its length. Grok Build's blob keys stay
// what they were: 2.0.15 does not check a blob against its key on resume
// (testdata/grok/2.0.15/store-rebuild/measured.txt).
//
// Mutation: drop a row's column, or rebuild a blob at another length, and the
// export goes red.
func TestARebuiltGrokStoreExportsItsRecord(t *testing.T) {
	t.Parallel()
	rt := grokNodeRuntime(t)
	node := filepath.Join(rt, "build", "node", "bin", "node")
	values := []string{"Do the task.", "Plain answer."}
	markers := regexp.MustCompile(`\[r[0-9]+\]\*+`)
	for _, fixture := range []string{"plain", "notes", "compacted", "subagent-fg"} {
		archive := grokFixture(t, fixture+".session.tgz")
		src, rebuilt := t.TempDir(), t.TempDir()
		untar(t, archive, src)
		var out bytes.Buffer
		if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out, newScrubber(values),
			testBounds.spooling(spoolPlace{dir: t.TempDir()})); err != nil {
			t.Fatalf("%s: the scrub: %v", fixture, err)
		}
		untar(t, out.Bytes(), rebuilt)
		stores, _ := filepath.Glob(filepath.Join(src, "*", "session.sqlite"))
		if len(stores) == 0 {
			t.Fatalf("%s holds no store", fixture)
		}
		for _, from := range stores {
			rel, _ := filepath.Rel(src, from)
			export := func(store string) string {
				dest := filepath.Join(t.TempDir(), "out.jsonl")
				cmd := exec.Command(node, "--no-warnings", "grok_helper.mjs", "export", store, dest) //nolint:gosec // the suite's own helper
				if msg, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s: export of %s: %v %s", fixture, store, err, msg)
				}
				got, _ := os.ReadFile(dest)
				return string(got)
			}
			want := export(from)
			for _, v := range values {
				want = strings.ReplaceAll(want, v, strings.Repeat("#", len(v)))
			}
			got := markers.ReplaceAllStringFunc(export(filepath.Join(rebuilt, rel)), func(m string) string {
				return strings.Repeat("#", len(m))
			})
			if got != want || len(want) == 0 {
				t.Errorf("%s: %s exports\n%s\nwant\n%s", fixture, rel, got, want)
			}
		}
	}
}

// zeroReader reads zeros without end.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A TAKE'S STORES ARE BOUND BY THE PLAINTEXT IT READS, NEVER BY WHAT THEY PACK
// TO: a store past the kept bound as the archive holds it is set aside, as is
// one at the plaintext bound, and one past that is refused by name before a
// byte of it is read.
//
// Mutation, red: bound the stores by the kept bound.
func TestATakesStoresAreBoundByThePlaintextItReads(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		size    int64
		refused bool
	}{
		{size: executorkeep.SessionKeptMaxBytes + 1},
		{size: executorkeep.SessionPlainMaxBytes},
		{size: executorkeep.SessionPlainMaxBytes + 1, refused: true},
	} {
		a := &storeAside{place: spoolPlace{dir: t.TempDir()}}
		h := &tar.Header{Name: "x.db", Size: c.size, Mode: 0o600, Typeflag: tar.TypeReg}
		err := a.setAside(0, h, "x.db", io.LimitReader(zeroReader{}, c.size))
		switch {
		case c.refused && (!errors.Is(err, errRedaction) || !strings.Contains(err.Error(), "x.db")):
			t.Errorf("stores of %d bytes: %v, want them refused by name", c.size, err)
		case !c.refused && err != nil:
			t.Errorf("stores of %d bytes: %v, want them set aside", c.size, err)
		}
		a.remove()
	}
}

// A REBUILT COPY IS HELD TO ITS SHARE OF ITS REBUILD'S ROOM: as much as the
// store and log it reads, and the copy's log's slack, its copy and log each
// within it. A store of six mebibytes in six rows, or of 40 MiB in one row,
// past what the driver's default cache holds, whose checkpoint holds the row
// in the log and the copy at once, rebuilds where its reservation counts it,
// and is refused by name, its copy removed, where the reservation counts it
// at nothing.
//
// Mutations, each red: count the copy against nothing; give the copy's files
// no slack past the store; leave the copy's cache at the driver's default,
// which writes a large row's pages to the log twice.
func TestARebuiltCopyIsHeldToItsRebuildsRoom(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct{ rows, size int }{{6, 6 << 20}, {1, 40 << 20}} {
		rows := shape.rows
		built := filepath.Join(t.TempDir(), "s")
		db, err := store.CreateForeign(t.Context(), built)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.ExecContext(t.Context(), "CREATE TABLE t (v BLOB)"); err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			row := bytes.Repeat([]byte{byte(i)}, shape.size/rows)
			if _, err = db.ExecContext(t.Context(), "INSERT INTO t VALUES (?)", row); err != nil {
				t.Fatal(err)
			}
		}
		// Counted at the store alone: a log the insert left as large as the
		// row would give the copy its room twice over.
		if _, err = db.ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(built)
		if err != nil {
			t.Fatal(err)
		}
		log, _ := os.ReadFile(built + storeLogSuffix)
		cases := []struct {
			counted int64
			refused bool
		}{{counted: int64(len(body) + len(log))}}
		// Counted at nothing, its data is a store of nothing's too
		// (executorkeep.StoreRebuildDataBytes), which a 40 MiB row is past:
		// only rows of 1 MiB reach the room before it.
		if rows > 1 {
			cases = append(cases, struct {
				counted int64
				refused bool
			}{counted: 0, refused: true})
		}
		for _, c := range cases {
			e := &asideStore{name: "big.db", dir: t.TempDir(), storeN: c.counted}
			if err := os.WriteFile(e.storePath(), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if len(log) > 0 {
				if err := os.WriteFile(e.logPath(), log, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := rebuildStore(t.Context(), e, io.Discard, newScrubber([]string{storeValue}), nil)
			switch {
			case c.refused && (err == nil || !strings.Contains(err.Error(), "its rebuild holds for them")):
				t.Errorf("%d rows counted at %d bytes rebuilt with %v, want the copy refused past its room",
					rows, c.counted, err)
			case !c.refused && err != nil:
				t.Errorf("%d rows counted at their %d bytes: %v", rows, c.counted, err)
			}
			if _, statErr := os.Stat(e.copyPath()); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("%d rows counted at %d bytes left their copy: %v", rows, c.counted, statErr)
			}
		}
	}
}

// A GROK BUILD SESSION KEEPS NO VALUE IN ITS STORE NOR ITS META: the real
// 2.0.15 archive holds the user's words in its `session.sqlite` and in its
// `meta.json` title, from which Grok writes its listing back into the store on
// resume (testdata/grok/2.0.15/store-rebuild/measured.txt); taken out as
// engine values, the kept archive holds them in no member, its `meta.json`
// still JSON and its store rebuilt.
//
// Mutations, each red: keep the store as it came; leave `meta.json` unscrubbed.
func TestAGrokSessionKeepsNoValueInItsStoreNorItsMeta(t *testing.T) {
	t.Parallel()
	archive := grokFixture(t, "plain.session.tgz")
	const meta = "11111111-2222-4333-8444-00000000a001/meta.json"
	const store = "11111111-2222-4333-8444-00000000a001/session.sqlite"
	value := "Do the task."
	for _, name := range []string{meta, store} {
		if !strings.Contains(untarOf(t, archive)[name], value) {
			t.Fatalf("the fixture's %s holds no value", name)
		}
	}
	room := &storeRoom{}
	var out bytes.Buffer
	if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &out, newScrubber([]string{value}),
		testBounds.spooling(room.place(t.TempDir()))); err != nil {
		t.Fatalf("the scrub: %v", err)
	}
	kept := untarOf(t, out.Bytes())
	if !json.Valid([]byte(kept[meta])) {
		t.Errorf("the kept meta.json is no JSON: %q", kept[meta])
	}
	if len(room.asked) != 1 {
		t.Errorf("the scrub rebuilt %d stores, want the session's one", len(room.asked))
	}
	for name, body := range kept {
		if strings.Contains(body, value) {
			t.Errorf("the kept %s holds the value", name)
		}
	}
	if !strings.Contains(kept[meta], scrubMarker) {
		t.Errorf("the kept meta.json holds no %s where the value was", scrubMarker)
	}
	if mark := "[r1]********"; !strings.Contains(kept[store], mark) {
		t.Errorf("the kept session.sqlite holds no %s where the value was", mark)
	}
}

// A STORE'S VALUES ARE SCRUBBED THROUGH ONE SET OF STAGE BUFFERS: a small
// value's scrub allocates far less than one set of the redaction's stage
// buffers, which a stream of its own allocates and which took most of a small
// row's rebuild (220 MiB of 4 KiB rows: 7 minutes; 27 seconds once lent one
// set). Not parallel, so the allocations it reads are its own.
//
// Mutation, red: scrub each value through a stream's own buffers.
func TestAStoresValuesAreScrubbedThroughOneSetOfBuffers(t *testing.T) {
	s, marks := newScrubber([]string{storeValue}), &storeMarkers{of: map[string]int{}}
	buffers := redact.NewStageBuffers(1)
	value := bytes.Repeat([]byte("a tool call read main.go and said "+storeValue+" "), 60)
	scrub := func() {
		out, err := scrubStoreValue(t.Context(), bytes.Clone(value), "", s, marks, buffers)
		if err != nil || bytes.Contains(out, []byte(storeValue)) {
			t.Fatalf("a value scrubbed to %q, %v", out, err)
		}
	}
	scrub()
	const values = 64
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range values {
		scrub()
	}
	runtime.ReadMemStats(&after)
	if each, set := (after.TotalAlloc-before.TotalAlloc)/values, uint64(redact.StageSetBytes()); each > set/8 {
		t.Errorf("a value of %d bytes allocated %d bytes to scrub, want under an eighth of a set of stage "+
			"buffers' %d", len(value), each, set)
	}
}

// A COPY PAST ITS ROOM OR ITS PAGES IS TOLD BY A CONDITION, NEVER BY THE
// DRIVER'S WORDS: the driver hands EFBIG on as words wrapping its generic
// error ("turso: error: I/O error (pwrite): file too large"), so a refusal is
// past the room once its log stands at the room, where the kernel leaves a
// file it refused (TestAWritePastTheFileSizeLimitLeavesItsFileAtTheLimit); a
// copy past max_page_count carries the full mark ([store.ErrFull]), which a
// full disk never does ("no storage space"), and is past whichever bound held
// its pages. A mark is read before the log; without either it is the driver's.
//
// Mutations, each red: decide the room by "file too large", or the pages by
// "database or disk is full"; read a full disk as the pages; read the log
// before the marks; drop the log's check; tell every full copy by the store's.
func TestACopyPastItsRoomOrPagesIsToldByAConditionNotTheDriversWords(t *testing.T) {
	t.Parallel()
	const room = 16 << 10
	past := "its copy or the copy's log would pass the 16384 bytes its rebuild holds for them"
	pages := fmt.Sprintf("its copy would pass the %d bytes a store is rebuilt within", executorkeep.StoreMaxBytes)
	collision := "two of its values the scrub made equal collide in a unique column"
	efbig := errors.New("turso: error: I/O error (pwrite): file too large")
	full := fmt.Errorf("%w: Database Full", store.ErrFull)
	for _, c := range []struct {
		name      string
		err       error
		log, held int64
		want, not string
	}{
		{"a log at its room, in other words", errors.New("turso: error: I/O error (pwritev): File Too Large"),
			room, executorkeep.StoreMaxBytes, past, pages},
		{"the room's words, the log short of it", efbig, room - 1, executorkeep.StoreMaxBytes,
			"its copy refused " + efbig.Error(), past},
		{"a collision, its log at its room", fmt.Errorf("%w: UNIQUE constraint failed: t.a", store.ErrConstraint),
			room, executorkeep.StoreMaxBytes, collision, past},
		{"full, its log at its room", full, room, executorkeep.StoreMaxBytes, pages, past},
		{"full, in other words", full, 0, executorkeep.StoreMaxBytes, pages, past},
		{"full, its pages held to the room", full, 0, room, past, pages},
		{"the pages' words, unmarked", errors.New("database or disk is full"), 0, room,
			"its copy refused database or disk is full", past},
		{"a full disk", errors.New("turso: error: I/O error (pwritev): no storage space"), 0, room,
			"its copy refused turso: error: I/O error (pwritev): no storage space", past},
	} {
		r := &rebuild{e: &asideStore{name: "x.db", dir: t.TempDir()}, room: room, held: c.held}
		if c.log > 0 {
			if err := os.WriteFile(r.e.copyPath()+storeLogSuffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(r.e.copyPath()+storeLogSuffix, c.log); err != nil {
				t.Fatal(err)
			}
		}
		err := r.refused(c.err)
		if !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), c.want) ||
			strings.Contains(err.Error(), c.not) {
			t.Errorf("%s: a copy refused with %q came to %v, want a refusal saying %q", c.name, c.err, err, c.want)
		}
	}
}

// A PRAGMA THE COPY REFUSED IS READ AS ANY OTHER STATEMENT: the copy's opening
// and closing pragmas write frames too, so one refused with its log at the room
// is past the room, and one refused short of it is the driver's.
//
// Mutation: word a pragma's refusal apart from refused, and the room's row
// goes red.
func TestAPragmaTheCopyRefusedIsReadAsAnyOtherStatement(t *testing.T) {
	t.Parallel()
	const room = 16 << 10
	for _, c := range []struct {
		name string
		log  int64
		want string
	}{
		{"its log at the room", room, "would pass the 16384 bytes its rebuild holds for them"},
		{"its log short of it", room - 1, `its copy refused "PRAGMA user_version = 1": sql: database is closed`},
	} {
		dir := t.TempDir()
		to, err := store.CreateForeign(t.Context(), filepath.Join(dir, "copy"))
		if err != nil {
			t.Fatal(err)
		}
		if err = to.Close(); err != nil {
			t.Fatal(err)
		}
		r := &rebuild{e: &asideStore{name: "x.db", dir: dir}, to: to, room: room, held: room}
		if err = os.Truncate(r.e.copyPath()+storeLogSuffix, c.log); errors.Is(err, os.ErrNotExist) {
			err = os.WriteFile(r.e.copyPath()+storeLogSuffix, make([]byte, c.log), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = r.pragmas(t.Context(), "PRAGMA user_version = 1"); !errors.Is(err, errRedaction) ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: a refused pragma came to %v, want a refusal saying %q", c.name, err, c.want)
		}
	}
}

// A STORE'S COLLISION IS TOLD BY THE DRIVER'S CONSTRAINT MARK, its kind by
// SQLite's words behind it ([store.ErrConstraint]): every constraint shares
// the one mark, so the words name UNIQUE, but words without the mark (a
// store's own value quoted in another error) are the driver's own refusal.
//
// Mutation: decide by the words alone, and the unmarked case goes red.
func TestAStoresCollisionIsToldByTheConstraintMarkNotItsWordsAlone(t *testing.T) {
	t.Parallel()
	collision := "two of its values the scrub made equal collide in a unique column"
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"marked", fmt.Errorf("%w: UNIQUE constraint failed: t.a", store.ErrConstraint), collision},
		{"another constraint", fmt.Errorf("%w: NOT NULL constraint failed: t.a", store.ErrConstraint),
			"its copy refused turso: constraint failed: NOT NULL constraint failed: t.a"},
		{"the words, unmarked", errors.New("turso: error: UNIQUE constraint failed: t.a"),
			"its copy refused turso: error: UNIQUE constraint failed: t.a"},
	} {
		r := &rebuild{e: &asideStore{name: "x.db", dir: t.TempDir()}, room: 16 << 10,
			held: executorkeep.StoreMaxBytes}
		err := r.refused(c.err)
		if !errors.Is(err, errRedaction) || !strings.Contains(err.Error(), c.want) ||
			(c.want != collision && strings.Contains(err.Error(), collision)) {
			t.Errorf("%s: a copy refused with %q came to %v, want a refusal saying %q", c.name, c.err, err, c.want)
		}
	}
}
