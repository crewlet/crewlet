package executor_test

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// openCodeInItsData is [fakeOpenCode] keeping its sessions and logins in the
// directory its database lies in, as XDG_DATA_HOME, OPENCODE_DB and the
// database's own link move it; asked its release, it answers, saying in the home
// where it was sent for its data. Its server says there what it holds for the
// commands it runs. With an empty OPENCODE_DB it does not start (measured on 2.3.2).
var openCodeInItsData = strings.Replace(fakeOpenCode, `d="$FAKE_DIR"`,
	`[ -n "${OPENCODE_DB-unset}" ] || { echo "OPENCODE_DB is empty" >&2; exit 1; }
[ "$1" != --version ] || { printf %s "${XDG_DATA_HOME-}" > "$HOME/versioned"; echo "opencode v2.3.2"; exit 0; }
[ "$1" != serve ] || printf '%s|%s' "${CREWLET_XDG_DATA_HOME-kept}" "${CREWLET_OPENCODE_DB-kept}" > "$HOME/moved"
db=${OPENCODE_DB:-opencode.db}; case $db in /*) ;; *) db="${XDG_DATA_HOME:-$HOME/.local/share}/opencode/$db";; esac
mkdir -p "${db%/*}"; [ -e "$db" ] || : > "$db"; d=$(dirname "$(readlink -f "$db")")`, 1)

// AN OPENCODE RUN OUTSIDE THE HOME WORKS IN A DATABASE OF THE BOX'S OWN: no login a
// person keeps there is removed and no session is written there, and the next
// launch, past the clear, continues the first's session. In the home its own
// directory is used as ever. An OPENCODE_DB leading out is not the run's; one in the
// home is, and an empty one is none. A save, which has nothing of the seat's
// environment, packs the run's session wherever that is, as it does once the link
// has gone.
//
// Mutations, each red: own data nowhere, or in the home too, or cleared, or not for a
// pack, the point or the release; judge the directory and not the database; keep
// OPENCODE_DB, or an empty one, or drop it unsaid; take the database at its default
// place, or by its link; have a save judge again, or the run record nothing.
func TestAnOpenCodeRunOutsideTheHomeKeepsADatabaseOfItsOwn(t *testing.T) {
	t.Parallel()
	const handed, theirLogins = `[{"id":"handed"}]`, "a-persons-login\nanother-login\n"
	for name, c := range map[string]struct {
		lay func(t *testing.T, data, theirs string) error
		own bool
		// db and xdg are the seat's OPENCODE_DB and XDG_DATA_HOME, HOME and THEIRS in
		// them the box's home and the person's directory, EMPTY nothing; at, where the
		// run then keeps its sessions in the home.
		db, xdg, at string
		// gone takes the link away between the run and the save.
		gone bool
	}{
		"a database linked out": {own: true, lay: func(_ *testing.T, data, theirs string) error {
			return errors.Join(os.MkdirAll(data, 0o700), os.Symlink(theirs+"/opencode.db", data+"/opencode.db"))
		}},
		"a database linked in the home": {at: "mine", lay: func(_ *testing.T, data, _ string) error {
			mine := strings.TrimSuffix(data, ".local/share/opencode") + "mine"
			return errors.Join(os.MkdirAll(data, 0o700), os.Mkdir(mine, 0o700), os.Symlink(mine+"/opencode.db", data+"/opencode.db"))
		}},
		"OPENCODE_DB leading out": {db: "THEIRS/opencode.db", lay: plainData},
		"a relative OPENCODE_DB leading out": {db: "out/opencode.db", lay: func(_ *testing.T, data, theirs string) error {
			return errors.Join(os.MkdirAll(data, 0o700), os.Symlink(theirs, data+"/out"))
		}},
		"OPENCODE_DB in the home":       {db: "HOME/mine/opencode.db", at: "mine", lay: plainData},
		"an empty OPENCODE_DB":          {db: "EMPTY", lay: plainData},
		"XDG_DATA_HOME leading out":     {xdg: "THEIRS", own: true, lay: plainData},
		"XDG_DATA_HOME in the home":     {xdg: "HOME/mine", at: "mine/opencode", lay: plainData},
		"outside the home":              {own: true, lay: func(_ *testing.T, data, theirs string) error { return os.Symlink(theirs, data) }},
		"outside the home, then inside": {own: true, gone: true, lay: func(_ *testing.T, data, theirs string) error { return os.Symlink(theirs, data) }},
		"behind a link that leads nowhere": {own: true, lay: func(_ *testing.T, data, theirs string) error {
			return os.Symlink(filepath.Join(theirs, "none"), data)
		}},
		"in the home": {lay: plainData},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := openCodeBox(t, t.TempDir())
			p, theirs := executor.PathsFor(b), t.TempDir()
			writeBoxStandIn(t, b, p.BinDir()+"/opencode", openCodeInItsData)

			data := filepath.Join(b.Home(), ".local", "share", "opencode")
			if err := os.MkdirAll(filepath.Dir(data), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := c.lay(t, data, theirs); err != nil {
				t.Fatal(err)
			}
			kept := data
			if c.own {
				kept = p.OpenCodeData() + "/opencode"
			} else if c.at != "" {
				kept = filepath.Join(b.Home(), c.at)
			}
			logins := []string{theirs}
			if !c.own {
				logins = append(logins, kept)
			}
			for _, at := range logins {
				if err := errors.Join(os.MkdirAll(at, 0o700),
					os.WriteFile(filepath.Join(at, "creds"), []byte(theirLogins), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{}
			for name, value := range map[string]string{"OPENCODE_DB": c.db, "XDG_DATA_HOME": c.xdg} {
				if value != "" {
					env[name] = strings.NewReplacer("HOME", b.Home(), "THEIRS", theirs, "EMPTY", "").Replace(value)
				}
			}
			if err := b.WriteFile(t.Context(), p.CredentialDocument(), []byte(handed)); err != nil {
				t.Fatal(err)
			}
			before := filesBelow(t, theirs)
			if _, err := runner.ReadBoxPoint(t.Context(), b, sandbox.PointAsk{Model: "stub/m", Release: "2.3.2", Writer: "2.3.2", Env: env}); err != nil {
				t.Fatal(err)
			}
			if check, err := runner.CheckCarry(t.Context(), b, sandbox.SessionArchive{Harness: executor.OpenCodeName,
				SessionID: carriedOpenCode, Format: executor.OpenCodeArchiveFormat, Version: "2.3.2"}); err != nil || !check.Continues {
				t.Fatalf("CheckCarry = %+v, %v", check, err)
			}
			sent := b.Home() + "/.local/share" // the box's own
			if c.own && c.xdg == "" {          // which the check is not handed
				sent = p.OpenCodeData()
			}
			if got := boxFile(t, b, b.Home()+"/versioned"); got != sent {
				t.Errorf("the check of its release had OpenCode keep its data in %q, want %q", got, sent)
			}
			_, first := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "go", Env: env})
			if _, err := runner.ClearArtifacts(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			_, second := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "go on", Resume: first.SessionID, Env: env})
			if said := boxFile(t, b, p.Err()); second.SessionID != first.SessionID || strings.Contains(said, "starts a new session") {
				t.Errorf("the second launch works in %q, want the first's %q continued:\n%s", second.SessionID, first.SessionID, said)
			}
			if c.gone {
				if err := errors.Join(os.Remove(data), os.Mkdir(data, 0o700)); err != nil {
					t.Fatal(err)
				}
			}
			if saved, err := runner.PackSave(t.Context(), b, takerA, ""); err != nil || saved.SessionID != first.SessionID {
				t.Errorf("a save packed %+v (%v), want the run's session %q", saved, err, first.SessionID)
			}
			if after := filesBelow(t, theirs); !maps.Equal(after, before) {
				t.Errorf("the person's directory holds %v, want it as it stood, %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
			}
			dataWas, dbWas := "kept", "kept"
			if c.own {
				if dataWas = env["XDG_DATA_HOME"]; dataWas == "" {
					dataWas = b.Home() + "/.local/share" // the box's own
				}
				dataWas = "=" + dataWas
			}
			if was, set := env["OPENCODE_DB"]; set && c.at == "" {
				dbWas = "=" + was
			}
			if got, was := boxFile(t, b, b.Home()+"/moved"), dataWas+"|"+dbWas; got != was {
				t.Errorf("the server holds %q for the commands, want what the box had where the run moved it, %q", got, was)
			}
			// The file whose size bounds what an export of it takes.
			if got := strings.Split(boxFile(t, b, p.OpenCodeDatabase()), "\n"); len(got) != 4 || got[2] != filepath.Join(kept, "opencode.db") {
				t.Errorf("the run recorded its database as %q, want the one in %s", got, kept)
			}
			if _, err := os.Stat(filepath.Join(kept, "sessions", first.SessionID)); err != nil {
				t.Errorf("the run's session is not in %s: %v", kept, err)
			}
			if raw, _ := os.ReadFile(filepath.Join(kept, "creds")); len(raw) != 0 { //nolint:gosec // the test's own file
				t.Errorf("the run's database still holds the login %q beside its own", raw)
			}
			if _, err := os.Stat(p.OpenCodeData()); os.IsNotExist(err) == c.own {
				t.Errorf("the box's own data directory: %v, want it there: %v", err, c.own)
			}
		})
	}
}

// A SAVE NEVER OPENS A DATABASE THE RUN DID NOT USE: where a link moved since, the
// path OpenCode would open leads elsewhere, to a person's database perhaps, and the
// save fails, naming both, before any OpenCode starts there. Once the path leads
// back it packs the session.
//
// Mutations, each red: start OpenCode all the same; compare the paths as they are
// written; end as a box that holds no session.
func TestAnOpenCodeSaveNeverOpensAnotherDatabase(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ moved, to string }{
		"its directory linked out":                {".local/share/opencode", "THEIRS"},
		"its directory linked within the home":    {".local/share/opencode", "HOME/elsewhere"},
		"a directory above it linked out":         {".local/share", "THEIRS"},
		"the database linked to another's":        {".local/share/opencode/opencode.db", "THEIRS/opencode.db"},
		"the database linked to where none is":    {".local/share/opencode/opencode.db", "HOME/none/opencode.db"},
		"its directory a link that leads nowhere": {".local/share/opencode", "HOME/nowhere/opencode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, b := openCodeBox(t, t.TempDir())
			theirs := t.TempDir()
			writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/opencode", openCodeInItsData)
			if err := os.Mkdir(filepath.Join(b.Home(), "elsewhere"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "go"})
			at, to := filepath.Join(b.Home(), c.moved), strings.NewReplacer("HOME", b.Home(), "THEIRS", theirs).Replace(c.to)
			if err := errors.Join(os.Rename(at, at+".was"), os.Symlink(to, at)); err != nil {
				t.Fatal(err)
			}
			if saved, err := runner.PackSave(t.Context(), b, takerA, ""); err == nil || !strings.Contains(err.Error(), "no longer leads to the database the run used") {
				t.Errorf("a save packed %+v (%v), want it failed, naming the database the path no longer leads to", saved, err)
			}
			for _, dir := range []string{theirs, filepath.Join(b.Home(), "elsewhere")} {
				if made := filesBelow(t, dir); len(made) != 0 {
					t.Errorf("OpenCode was started on %s, which holds %v", dir, slices.Sorted(maps.Keys(made)))
				}
			}
			if err := errors.Join(os.Remove(at), os.Rename(at+".was", at)); err != nil {
				t.Fatal(err)
			}
			if saved, err := runner.PackSave(t.Context(), b, takerA, ""); err != nil || saved.SessionID != res.SessionID {
				t.Errorf("with the path back a save packed %+v (%v), want the run's session %q", saved, err, res.SessionID)
			}
		})
	}
}

// A SESSION THAT WENT ON IN ANOTHER DATABASE IS NOT CONTINUED FROM AN OLDER COPY:
// one run works in the home's database, the next, its data linked out, in the
// box's own, and the third, the link gone, in the home's again, which holds the
// session as the first left it. The third imports the archive the second packed
// over that copy. The box's own data is gone after it, and another harness's
// digests stand.
//
// Mutations, each red: keep the digests, or drop every harness's; keep the box's
// own data.
func TestAnOpenCodeSessionComesBackFromAnotherDatabaseAsItsArchive(t *testing.T) {
	t.Parallel()
	runner, b := openCodeBox(t, t.TempDir())
	p, theirs := executor.PathsFor(b), t.TempDir()
	writeBoxStandIn(t, b, p.BinDir()+"/opencode", openCodeInItsData)
	data := filepath.Join(b.Home(), ".local", "share", "opencode")
	const secondRound, another = `[{"id":"msg_2","type":"user","text":"the second round"}]`, "a-claude-session 1 2\n"
	if err := errors.Join(b.WriteFile(t.Context(), p.SessionDigests(), []byte(another)), os.MkdirAll(data, 0o700)); err != nil {
		t.Fatal(err)
	}
	var session string
	var carried *sandbox.CarriedSession
	run := func(round string) {
		t.Helper()
		if _, err := runner.ClearArtifacts(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: round, Resume: session, Carried: carried})
		if session != "" && res.SessionID != session {
			t.Fatalf("%s works in %q, want %q continued:\n%s", round, res.SessionID, session, boxFile(t, b, p.Err()))
		}
		archive, body, err := runner.OpenCapture(t.Context(), b)
		if err != nil || body == nil {
			t.Fatalf("%s left no archive: %v, %v", round, body, err)
		}
		raw, err := io.ReadAll(body)
		if err = errors.Join(err, body.Close()); err != nil {
			t.Fatal(err)
		}
		session, carried = res.SessionID, &sandbox.CarriedSession{Archive: archive, Body: bytes.NewReader(raw)}
	}
	run("the first run")
	if err := errors.Join(os.Rename(data, data+".aside"), os.Symlink(theirs, data)); err != nil {
		t.Fatal(err)
	}
	// What the stand-in's export of the second run says.
	if err := b.WriteFile(t.Context(), p.OpenCodeData()+"/opencode/export-messages", []byte(secondRound)); err != nil {
		t.Fatal(err)
	}
	run("the run in the box's own data")
	if err := errors.Join(os.Remove(data), os.Rename(data+".aside", data)); err != nil {
		t.Fatal(err)
	}
	run("the run back in the home's")
	if got := boxFile(t, b, data+"/imported-session"); !strings.Contains(got, "the second round") {
		t.Errorf("the third run went on from %s, want the second run's archive", got)
	}
	if _, err := os.Stat(p.OpenCodeData()); !os.IsNotExist(err) {
		t.Errorf("the box's own data is left (%v) with the home's in use again", err)
	}
	if got := boxFile(t, b, p.SessionDigests()); !strings.HasPrefix(got, another) || !strings.Contains(got, session+" ") {
		t.Errorf("the box's digests are %q, want another harness's kept and the third run's own", got)
	}
}

// THE LAUNCH SAYS WHICH OPENCODE_DB ITS RUN DOES NOT USE, and nothing of one in the
// home, which the run does. Alone, since the log is the process's.
//
// Mutations, each red: say nothing; name one in the home.
func TestALaunchNamesTheOpenCodeDatabaseItLeavesAlone(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	theirs := t.TempDir()
	for _, c := range []struct {
		at   string
		said bool
	}{{theirs + "/opencode.db", true}, {"", false}} {
		runner, b := openCodeBox(t, t.TempDir())
		writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/opencode", openCodeInItsData)
		db := c.at
		if db == "" {
			db = b.Home() + "/mine/opencode.db"
		}
		before := len(logs.String())
		runToEnd(t, runner, b, sandbox.RunRequest{Brief: "go", Env: map[string]string{"OPENCODE_DB": db}})
		if said := logs.String()[before:]; strings.Contains(said, "opencode_database_left_alone") != c.said || strings.Contains(said, db) != c.said {
			t.Errorf("with OPENCODE_DB=%s the launch logged, want it named %v:\n%s", db, c.said, said)
		}
	}
}

// plainData makes a data directory of the home's own.
func plainData(_ *testing.T, data, _ string) error { return os.MkdirAll(data, 0o700) }

// filesBelow is every regular file under dir, its text by its path there.
func filesBelow(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(at string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(at) //nolint:gosec // the test's own file
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, at)
		out[rel] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
