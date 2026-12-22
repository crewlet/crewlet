package executor

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
)

// agySaveFixtures are the note helper's fold fixtures (its testdata's gen.py
// says how they were made): stores copied with their logs while SQLite held
// them open, and want.json, each one's rows at its log's last commit.
const agySaveFixtures = "../../notehelper/testdata/agysave"

// agySaveSession is the conversation the save cases plant.
const agySaveSession = "9e00acde-c8fc-4c63-80bf-c0047322a8f1"

// agySaveBox is a box home holding agySaveSession's store and log as the
// fixture name holds them, a record and a plan file, and the note helper's
// build for this machine; helper false leaves the helper out.
func agySaveBox(t *testing.T, name string, helper bool) Paths {
	t.Helper()
	p := Paths{Home: t.TempDir()}
	db := filepath.Join(p.AgyConversations(), agySaveSession+".db")
	planWrite(t, db, string(codexFile(t, filepath.Join(agySaveFixtures, name+".store"))))
	if wal, err := os.ReadFile(filepath.Join(agySaveFixtures, name+".wal")); err == nil {
		planWrite(t, db+"-wal", string(wal))
	}
	brain := filepath.Join(p.AgyBrain(), agySaveSession)
	planWrite(t, filepath.Join(brain, ".system_generated/logs/transcript.jsonl"), "{\"step_index\":0}\n{\"step_in")
	planWrite(t, filepath.Join(brain, "task.md"), "- [ ] task")
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if helper {
		bin, err := noteHelperBinary(linuxBuild(runtime.GOARCH))
		if err != nil {
			t.Fatal(err)
		}
		writeHostProgram(t, p.AgyNoteHelper(), bin, 0o700)
	}
	return p
}

// agySaveRows are table t's rows of saved, read by the Turso driver from a
// file of their own, as [id, v] in id order, as want.json holds them.
func agySaveRows(t *testing.T, saved []byte) [][]any {
	t.Helper()
	path := filepath.Join(t.TempDir(), "saved.db")
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenForeign(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), "select id, v from t order by id")
	if err != nil {
		t.Fatalf("the saved store does not read: %v", err)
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

// agySaveWant is want.json's rows of the fixture name.
func agySaveWant(t *testing.T, name string) [][]any {
	t.Helper()
	var want map[string][][]any
	if err := json.Unmarshal(codexFile(t, filepath.Join(agySaveFixtures, "want.json")), &want); err != nil {
		t.Fatal(err)
	}
	return want[name]
}

// AN ANTIGRAVITY CLI SAVE IS THE STORE AT ITS LAST COMMIT IN THE EXIT PACK'S
// LAYOUT (#2621): beside a store still in WAL mode with its log, the save
// packs the note helper's fold first, then the record and plan files as the
// box held them, a record's torn last line among them; a box restores it as
// it restores the exit pack, and the live store and log are left as they were.
//
// Mutations, each red: pack the store's file as it stands; pack the record
// before the store; write the fold beside the live store.
func TestAnAntigravitySaveIsTheStoreAtItsLastCommitInTheExitPacksLayout(t *testing.T) {
	t.Parallel()
	p := agySaveBox(t, "grown-in-log", true)
	db := filepath.Join(p.AgyConversations(), agySaveSession+".db")
	live, liveWAL := codexFile(t, db), codexFile(t, db+"-wal")
	staged, dest := p.SessionSaveStaging("t", "1"), p.SessionSave("t", "1")
	script, err := AntigravityCLI{}.PackSave(p, sessionRecord{id: agySaveSession, release: agySupported()}, staged, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, errText, code := codexShell(t, p.Home, script); code != 0 {
		t.Fatalf("the save exited %d: %s", code, errText)
	}
	archive := codexFile(t, dest)
	members := codexMembers(t, archive)
	store, record := "conversations/"+agySaveSession+".db", "brain/"+agySaveSession+"/.system_generated/logs/transcript.jsonl"
	want := []string{record, "brain/" + agySaveSession + "/task.md", store}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, want) {
		t.Fatalf("the save holds %q, want %q", got, want)
	}
	if first := codexFirstMember(t, archive); first != store {
		t.Errorf("the save opens with %s, want the conversation's store", first)
	}
	if got := agySaveRows(t, []byte(members[store])); !reflect.DeepEqual(got, agySaveWant(t, "grown-in-log")) {
		t.Errorf("the saved store holds rows %v, want the log's last commit's", got)
	}
	if members[record] != "{\"step_index\":0}\n{\"step_in" {
		t.Errorf("the saved record is %q, want the box's as it stood", members[record])
	}
	if string(codexFile(t, db)) != string(live) || string(codexFile(t, db+"-wal")) != string(liveWAL) {
		t.Error("the save changed the live store or its log")
	}
	if entries, err := os.ReadDir(p.AgyConversations()); err != nil || len(entries) != 2 {
		t.Errorf("the live store's directory holds %d files after the save, want the store and its log", len(entries))
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("the save left its staging behind: %v", err)
	}

	box := Paths{Home: t.TempDir()}
	planWrite(t, box.SessionCarried(), string(archive))
	if _, errText, code := codexShell(t, box.Home, "s="+agySaveSession+"\n"+agyRestore(box)); code != 0 {
		t.Fatalf("the restore of the save exited %d: %s", code, errText)
	}
	if got := codexFile(t, filepath.Join(box.AgyConversations(), agySaveSession+".db")); string(got) != members[store] {
		t.Error("the restore did not put the saved store in place")
	}
}

// AN ANTIGRAVITY CLI SAVE THAT CANNOT FOLD THE STORE SAVES NOTHING (#2621):
// a box with no note helper, or a store whose log the fold refuses, exits
// packFailed saying why, with nothing at the save's place and the exit pack's
// untouched; a box holding no store of it has nothing to save. A record
// naming no conversation, or another release than the fold was measured on,
// is refused before any script.
//
// Mutations, each red: drop the helper's check; pack the store unfolded where
// the fold refuses; save a record of another release.
func TestAnAntigravitySaveThatCannotFoldTheStoreSavesNothing(t *testing.T) {
	t.Parallel()
	rec := sessionRecord{id: agySaveSession, release: agySupported()}
	cases := map[string]struct {
		box  func(t *testing.T) Paths
		code int
		says string
	}{
		"no note helper": {func(t *testing.T) Paths { return agySaveBox(t, "grown-in-log", false) }, packFailed,
			"no note helper"},
		"a log the fold refuses": {func(t *testing.T) Paths {
			p := agySaveBox(t, "grown-in-log", true)
			wal := filepath.Join(p.AgyConversations(), agySaveSession+".db-wal")
			raw := codexFile(t, wal)
			raw[0] ^= 0xff
			planWrite(t, wal, string(raw))
			return p
		}, packFailed, "magic"},
		"no store": {func(t *testing.T) Paths {
			p := agySaveBox(t, "no-log", true)
			if err := os.Remove(filepath.Join(p.AgyConversations(), agySaveSession+".db")); err != nil {
				t.Fatal(err)
			}
			return p
		}, packNothing, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := tc.box(t)
			planWrite(t, p.SessionCapture(), "the exit pack's")
			script, err := AntigravityCLI{}.PackSave(p, rec, p.SessionSaveStaging("t", "1"), p.SessionSave("t", "1"))
			if err != nil {
				t.Fatal(err)
			}
			_, errText, code := codexShell(t, p.Home, script)
			if code != tc.code || !strings.Contains(errText, tc.says) {
				t.Errorf("the save exited %d saying %q, want %d saying %q", code, errText, tc.code, tc.says)
			}
			if _, err := os.Stat(p.SessionSave("t", "1")); !os.IsNotExist(err) {
				t.Errorf("a refused save left a file at its place: %v", err)
			}
			if got := planRead(t, p.SessionCapture()); got != "the exit pack's" {
				t.Errorf("a refused save changed the exit pack to %q", got)
			}
		})
	}
	for name, rec := range map[string]sessionRecord{"no conversation": {release: agySupported()},
		"another release": {id: agySaveSession, release: "1.5.29"}} {
		if script, err := (AntigravityCLI{}).PackSave(Paths{Home: "/h"}, rec, "s", "d"); err == nil {
			t.Errorf("%s: a save was scripted: %s", name, script)
		}
	}
}

// A SAVED RECORD'S TORN LAST LINE COSTS ONLY THAT LINE (#2621): a save copies
// the record while the harness may be appending to it, so its last line may
// be cut; the transcript reads every whole line before it as it reads the
// record whole, and the read does not fail.
//
// Mutation, red: end the read with an error at a last piece with no break.
func TestASavedAntigravityRecordsTornLastLineCostsOnlyThatLine(t *testing.T) {
	t.Parallel()
	record := agyFixture(t, "plain.transcript.jsonl")
	lines := strings.SplitAfter(strings.TrimSuffix(string(record), "\n"), "\n")
	last := lines[len(lines)-1]
	whole := agyTranscriptOf(t, []byte(strings.Join(lines[:len(lines)-1], "")))
	torn := agyTranscriptOf(t, []byte(strings.Join(lines[:len(lines)-1], "")+last[:len(last)/2]))
	if len(torn) < len(whole) || !reflect.DeepEqual(torn[:len(whole)], whole) {
		t.Errorf("a record with a torn last line reads as %d entries, want the %d of its whole lines first",
			len(torn), len(whole))
	}
}
