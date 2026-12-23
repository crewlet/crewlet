package executor

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// CODEX IS NOT HANDED A SESSION IT HAS LEARNED FROM: its stored database names
// each thread it summarised, or found nothing to keep in, and the time of the
// thread it read, the later of the two where both name one. A summary that
// failed or still ran is none, nor is a thread past what Codex would take.
//
// Mutations, each red: read the summaries alone, or the jobs alone; take a job
// of another kind; take a failed one's; take the earlier time; or read every
// thread there ever was.
func TestCodexsStoredMemorySaysWhichSessionsItLearnedFrom(t *testing.T) {
	t.Parallel()
	const (
		summarised = "01a29ca5-0000-7000-8000-000000000001"
		empty      = "01a29ca5-0000-7000-8000-000000000002"
		both       = "01a29ca5-0000-7000-8000-000000000003"
		failed     = "01a29ca5-0000-7000-8000-000000000004"
		old        = "01a29ca5-0000-7000-8000-000000000005"
		other      = "01a29ca5-0000-7000-8000-000000000006"
	)
	body := madeStore(t, codexOutputsTable, codexJobsTable,
		`INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at) VALUES
			('`+summarised+`', 5000, 'words', '', 1), ('`+both+`', 5100, 'words', '', 1), ('`+old+`', 10, 'words', '', 1)`,
		`INSERT INTO jobs (kind, job_key, status, last_success_watermark) VALUES ('memory_stage1', '`+empty+`', 'done', 5200), ('memory_stage1', '`+both+`', 'done', 5300),
			('memory_stage1', '`+failed+`', 'error', NULL), ('memory_consolidate_global', '`+other+`', 'done', 5400)`)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{storedStore(body)}}
	got, err := codexLearned(t.Context(), mem, (&storeRoom{}).memoryRoom(t.TempDir()), time.Unix(1000, 0))
	want := map[string]time.Time{summarised: time.Unix(5000, 0).UTC(), empty: time.Unix(5200, 0).UTC(),
		both: time.Unix(5300, 0).UTC()}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("Codex learned from %v (%v), want %v", got, err, want)
	}
	if got, err = codexLearned(t.Context(), nil, nil, time.Time{}); err != nil || len(got) != 0 {
		t.Errorf("a seat with no memory has Codex learned from %v (%v)", got, err)
	}
}

// WHAT A REFUSED RUN LEARNED IS LEARNED AGAIN: of two runs begun from one memory
// the first one's database stands whole (executordomain's
// TestATurnsMemoryLandsWithItsStoreOrNotAtAll), so the next launch counts as used
// what that one learned from, and hands again what only the other did.
//
// Mutation: count as used a thread whose job only began, as the first run's did
// of the other's thread.
func TestWhatARefusedRunLearnedIsLearnedAgain(t *testing.T) {
	t.Parallel()
	const (
		before = "01a29ca5-0000-7000-8000-000000000001" // learned from before either began
		firsts = "01a29ca5-0000-7000-8000-000000000002"
		others = "01a29ca5-0000-7000-8000-000000000003"
	)
	learned := func(statements ...string) map[string]time.Time {
		body := madeStore(t, append([]string{codexOutputsTable, codexJobsTable,
			`INSERT INTO stage1_outputs (thread_id, source_updated_at, raw_memory, rollout_summary, generated_at) VALUES ('` +
				before + `', 5000, 'words', '', 1)`}, statements...)...)
		mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{storedStore(body)}}
		got, err := (Codex{}).learnedSessions(t.Context(), mem, (&storeRoom{}).memoryRoom(t.TempDir()), time.Unix(1000, 0))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	job := func(thread, status, asked, read string) string {
		return `INSERT INTO jobs (kind, job_key, status, input_watermark, last_success_watermark) VALUES ('memory_stage1', '` +
			thread + `', '` + status + `', ` + asked + `, ` + read + `)`
	}
	stands := learned(job(firsts, "done", "5100", "5100"), job(others, "running", "5200", "NULL"))
	refused := learned(job(others, "done", "5200", "5200"))
	if _, is := refused[others]; !is {
		t.Fatalf("the refused run learned from %v, want its own thread among them", refused)
	}
	want := map[string]time.Time{before: time.Unix(5000, 0).UTC(), firsts: time.Unix(5100, 0).UTC()}
	if !maps.Equal(stands, want) {
		t.Errorf("the next launch counts %v as used, want %v: the other run's thread is handed again", stands, want)
	}
}

// CODEX LEARNS FROM A SESSION IDLE FOR SIX HOURS AND AT MOST TEN DAYS OLD, so a
// launch hands it none its start would pass over.
//
// Mutation: widen either bound.
func TestCodexLearnsFromSessionsIdleForSixHoursToTenDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for ago, want := range map[time.Duration]bool{
		time.Hour: false, 6*time.Hour - time.Second: false, 6 * time.Hour: true,
		10*24*time.Hour - time.Second: true, 10*24*time.Hour + time.Second: false,
	} {
		// CAPTURED LONG BEFORE: a session is dated by the end of its turn.
		if got := codexLearnsFrom(now).Holds(now.Add(-ago-time.Hour), now.Add(-ago)); got != want {
			t.Errorf("a session kept %v ago is one Codex learns from: %t, want %t", ago, got, want)
		}
	}
}

// A SEAT WHOSE MEMORY WAS NOT READ HANDS CODEX NO SESSION: only that memory
// says which it learned from. Any other hands those Codex may take now.
//
// Mutation, red: hand them all the same.
func TestCodexIsHandedSessionsOnlyBesideAMemoryThatWasRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if got := (Codex{}).sessionSearch(nil, nil, "", now); got.None == "" {
		t.Errorf("a memory nobody read has the launch search %+v", got)
	}
	if got := (Codex{}).sessionSearch(&sandbox.HarnessMemory{}, nil, "", now); got.None != "" || got.Kept != codexLearnsFrom(now) {
		t.Errorf("a seat's first launch searches %+v, want what Codex may learn from", got)
	}
}

// A SESSION HANDED TO CODEX'S MEMORY STANDS WHERE CODEX PUT IT, dated when the
// seat kept it, which is how Codex tells that it was idle and whether it learned
// from it since. The home's own copy stays unless the archive holds more; one
// that cannot be filed is named in the run's record and stops nothing.
//
// Mutations, each red: leave the time the box wrote it at; write over a home's
// longer copy; keep its shorter one; file an archive of another thread; name
// none that failed; stop at it; file one behind a link out of the home; or miss
// the home's own behind one inside it.
func TestASeatsEarlierSessionsAreFiledWhereCodexLearnsFromThem(t *testing.T) {
	t.Parallel()
	kept := time.Date(2026, 12, 21, 8, 9, 10, 0, time.UTC)
	const whole = "a line\nanother line\n"
	const other = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	for name, c := range map[string]struct {
		id, home string
		archive  []byte
		want     string
		dated    bool
		left     bool
		linked   bool // Codex's home is a link out of the box's
		moved    bool // its sessions are a link inside the box's
	}{
		"none in the home":      {id: codexThread, archive: codexArchive(t, []byte(whole)), want: whole, dated: true},
		"the home's holds less": {id: codexThread, home: "a line\n", archive: codexArchive(t, []byte(whole)), want: whole, dated: true},
		"the home's went on":    {id: codexThread, home: whole + "a third\n", archive: codexArchive(t, []byte(whole)), want: whole + "a third\n"},
		"gone on behind a link inside": {id: codexThread, home: whole + "a third\n", archive: codexArchive(t, []byte(whole)),
			want: whole + "a third\n", moved: true},
		"a home linked away":       {id: codexThread, archive: codexArchive(t, []byte(whole)), left: true, linked: true},
		"no archive":               {id: codexThread, archive: []byte("words"), left: true},
		"another thread's archive": {id: other, archive: codexArchive(t, []byte(whole)), left: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var home []byte
			if c.home != "" {
				home = []byte(c.home)
			}
			paths := codexBox(t, home)
			if c.linked {
				away := t.TempDir()
				if err := os.RemoveAll(paths.CodexHome()); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(away, paths.CodexHome()); err != nil {
					t.Fatal(err)
				}
			}
			if c.moved {
				within := filepath.Join(paths.Home, "kept-sessions")
				if err := os.Rename(paths.CodexSessions(), within); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(within, paths.CodexSessions()); err != nil {
					t.Fatal(err)
				}
			}
			at := paths.SessionSearched(0)
			put(t, filepath.Dir(at), filepath.Base(at), string(c.archive))
			script := codexPlaceSessions(paths, []sandbox.SearchedSession{{Kept: kept,
				Archive: sandbox.SessionArchive{SessionID: c.id}}}) + `printf '%s|%s' "$cl" "$srch"`
			out, said, code := codexShell(t, paths.Home, script)
			wantOut, wantIDs := "1|", c.id+"\theld\n"
			if c.left {
				wantOut, wantIDs = "| "+c.id+":not_taken", ""
			}
			if code != 0 || out != wantOut || (said != "") != c.left {
				t.Errorf("the step ended %d with %q, saying %q; want %q", code, out, said, wantOut)
			}
			if ids, _ := os.ReadFile(paths.codexLearnIDs()); string(ids) != wantIDs {
				t.Errorf("Codex is to read %q, want %q", ids, wantIDs)
			}
			own := filepath.Join(paths.CodexSessions(), codexOwnPath)
			body, _ := os.ReadFile(own)
			if string(body) != c.want {
				t.Errorf("the session stands as %q, want %q", body, c.want)
			}
			if info, err := os.Stat(own); c.want != "" && (err != nil || info.ModTime().Equal(kept) != c.dated) {
				t.Errorf("the session is dated %v (%v), want when it was kept: %t", info.ModTime(), err, c.dated)
			}
			if _, err := os.Lstat(at); !os.IsNotExist(err) {
				t.Errorf("the archive is left in the box (%v)", err)
			}
		})
	}
}

// CODEX READS EACH SESSION HANDED BEFORE THE RUN'S OWN STARTS, since a kept home
// lists none put there since; the run goes on whatever it answers, saying where
// it did not read them all, and one handed none asks nothing.
//
// Mutations, each red: ask where none was handed; say nothing of one refused.
func TestCodexReadsTheSessionsItsMemoryLearnsFrom(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		handed, answer string
		asked, said    bool
	}{
		"read":        {handed: "1", answer: `{"threads":1,"answered":1,"refused":0,"whole":true}`, asked: true},
		"one refused": {handed: "1", answer: `{"threads":1,"answered":0,"refused":1,"refusal":"gone","whole":true}`, asked: true, said: true},
		"stopped":     {handed: "1", answer: `{"threads":1,"answered":0,"refused":0,"stopped":"no answer","whole":false}`, asked: true, said: true},
		"none handed": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := codexBox(t, nil)
			put(t, paths.Home, "rr/helper", "#!/bin/sh\ntouch \"$0.asked\"\nprintf '%s\\n' "+shellword.Quote(c.answer)+"\n")
			if err := os.Chmod(paths.Home+"/rr/helper", 0o700); err != nil { //nolint:gosec // a stand-in program
				t.Fatal(err)
			}
			out, said, code := codexShell(t, paths.Home, `endasked= cl=`+c.handed+` rr=`+paths.Home+`/rr; rh=$rr/helper; end() { kill "$1"; }; endbefore() { exit 143; }
`+codexAskSessions(paths)+"echo the thread runs\n")
			if code != 0 || out != "the thread runs\n" || strings.Contains(said, "did not read every earlier session") != c.said {
				t.Errorf("the step ended %d with %q, saying %q", code, out, said)
			}
			if _, err := os.Stat(paths.Home + "/rr/helper.asked"); (err == nil) != c.asked {
				t.Errorf("Codex was asked: %t, want %t", err == nil, c.asked)
			}
		})
	}
}
