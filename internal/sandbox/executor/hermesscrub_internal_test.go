package executor

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
)

// A SAVED HERMES SESSION CONTINUES FROM WHAT THE SCRUB LEAVES OF IT: a dump put
// through the scrub every take makes keeps the name of each of the store's
// state_meta rows, so a store restored from it holds the launch Hermes froze
// with the session and renews it to the run's own instructions. No column a
// dump writes is one the scrub takes for a credential's name, and a value handed
// to the run inside such a name is still taken out.
//
// Mutation: dump state_meta's `key` under its own name, or read it back under the
// dumped one, and this goes red.
func TestASavedHermesSessionContinuesFromWhatTheScrubLeaves(t *testing.T) {
	t.Parallel()
	const handed = "opaque-handed-value"
	for fixture, title := range map[string]string{"session-steered.jsonl": hermesFixtureTitle, "session-compacted-twice.jsonl": hermesOtherTitle} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			at := func(name string) string { return filepath.Join(dir, name) }
			put := func(name string, body []byte) string {
				if err := os.WriteFile(at(name), body, 0o600); err != nil {
					t.Fatal(err)
				}
				return at(name)
			}
			hermesCarry(t, "restore", put("measured.jsonl", hermesFixture(t, "0.23.3", fixture)), at("first.db"), at("policy"), title)
			dump := hermesCarry(t, "dump", at("first.db"), title, "/dev/null")
			names := hermesDumpNames(t, dump)
			if len(names) < 2 {
				t.Fatalf("the dump names %q in state_meta, want its rows", names)
			}
			dump += `{"t": "state_meta", "r": {"name": "of ` + handed + `", "value": "x"}}` + "\n"

			archive := kimiArchive(t, map[string][]byte{hermesArchiveMember: []byte(dump)})
			var kept bytes.Buffer
			if err := scrubTar(t.Context(), bytes.NewReader(archive), reopenOf(archive), &kept,
				takeScrubber(Hermes{}, []string{handed}), testBounds); err != nil {
				t.Fatal(err)
			}
			left := codexMembers(t, kept.Bytes())[hermesArchiveMember]
			if strings.Contains(left, handed) {
				t.Error("a handed value inside a row's name was kept")
			}
			if got := hermesDumpNames(t, left); len(got) != len(names)+1 || !slices.Equal(got[:len(names)], names) {
				t.Errorf("the scrub left the names %q, want %q and the one it took a value out of", got, names)
			}

			hermesCarry(t, "restore", put("kept.jsonl", []byte(left)), at("second.db"), at("policy"), title)
			hermesCarry(t, "renew", at("second.db"), title, put("system.md", []byte("THIS RUN'S OWN")))
			if again := hermesCarry(t, "dump", at("second.db"), title, "/dev/null"); !strings.Contains(again, "THIS RUN'S OWN") {
				t.Error("the restored session's frozen launch does not hold the run's own instructions")
			}
		})
	}
}

// hermesDumpNames is the name of each state_meta row of dump, in order; it
// fails the case where a row of any table has a column the scrub reads as a
// credential's.
func hermesDumpNames(t *testing.T, dump string) []string {
	t.Helper()
	var names []string
	for l := range strings.Lines(dump) {
		var row struct {
			T string         `json:"t"`
			R map[string]any `json:"r"`
		}
		if err := json.Unmarshal([]byte(l), &row); err != nil {
			t.Fatal(err)
		}
		for column := range row.R {
			if credentialKey(column) {
				t.Errorf("a dump writes %s's column %q, which the scrub reads as a credential's name", row.T, column)
			}
		}
		if row.T == "state_meta" {
			name, _ := row.R["name"].(string)
			names = append(names, name)
		}
	}
	return names
}

// A DUMP THAT NAMES TWO ROWS ALIKE RESTORES NOTHING: no store holds two
// state_meta rows of one name, so such a dump lost what told them apart, and a
// store made from it would be missing rows without a word. So it is in a store
// of its own and in one that keeps a searched session, where a dump with one
// such row is stored.
//
// Mutation: let the later row replace the earlier, in either of the two, and
// this goes red.
func TestAHermesDumpNamingTwoRowsAlikeRestoresNothing(t *testing.T) {
	t.Parallel()
	python := prereqtest.OnPath(t, "python3", "the case runs the run's carry script", "install python3")
	for _, c := range []struct {
		name, command string
		store         func(t *testing.T) (db string, held []string)
	}{
		{"a store of its own", "restore", func(t *testing.T) (string, []string) {
			return filepath.Join(t.TempDir(), "state.db"), nil
		}},
		{"a store that keeps a searched session", "reseat", func(t *testing.T) (string, []string) {
			db := hermesRestored(t)
			compacted := hermesFixture(t, "0.23.3", "session-compacted.jsonl")
			if _, out := hermesSearch(t, db, hermesFixtureTitle, hermesArchiveDir(t, compacted)); out != "taken a0 "+hermesSearchedID+"\n" {
				t.Fatalf("the search wrote %q, want the searched session taken", out)
			}
			return db, []string{hermesHeld(db)}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for rows, stores := range map[int]bool{1: true, 2: false} {
				db, held := c.store(t)
				dir := t.TempDir()
				carry, member := filepath.Join(dir, "carry.py"), filepath.Join(dir, "session.jsonl")
				dump := string(hermesFixture(t, "0.23.3", "session-steered.jsonl")) +
					strings.Repeat(`{"t": "state_meta", "r": {"name": "[REDACTED:credential]", "value": "x"}}`+"\n", rows)
				for path, body := range map[string][]byte{carry: hermesCarryScript, member: []byte(dump)} {
					if err := os.WriteFile(path, body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				args := append([]string{"-I", "-c", hermesBoxSQLite, carry, c.command, member, db, filepath.Join(dir, "policy"), hermesFixtureTitle}, held...)
				out, err := exec.Command(python, args...).Output()
				if ok := err == nil && strings.HasPrefix(string(out), "crewlet-carry ok"); ok != stores {
					t.Errorf("%s of a dump with %d such rows answered %q (%v), want it stored: %t", c.command, rows, out, err, stores)
				}
			}
		})
	}
}
