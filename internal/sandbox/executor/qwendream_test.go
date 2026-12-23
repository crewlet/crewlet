package executor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// The seat's stored files a launch reads its dreams from: Qwen Code's own state
// of the project, and Crewlet's of what its dreams were handed.
const (
	qwenMetaStored  = ".qwen-memory/projects/crewlet-workspace/meta.json"
	qwenDreamStored = ".crewlet-qwen-dream.json"
)

// qwenMemoryOf is a seat's Qwen Code memory whose project dream state is meta,
// and Crewlet's record of what its dreams were handed is dream, each none where
// empty.
func qwenMemoryOf(meta, dream string) *sandbox.HarnessMemory {
	m := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: ".qwen-memory/user-memory-meta.json", Content: `{"lastDreamAt":"2001-01-01T00:00:00.000Z"}`}}}
	for at, content := range map[string]string{qwenMetaStored: meta, qwenDreamStored: dream} {
		if content != "" {
			m.Files = append(m.Files, sandbox.HarnessMemoryFile{Path: at, Content: content})
		}
	}
	return m
}

// THE RUN IS HANDED EARLIER SESSIONS EXACTLY WHERE QWEN CODE'S OWN GATE TAKES
// THEM FOR A DREAM. Each case of earlier.json is a run of the real release, by
// the engine's own script, over whole sessions kept that many hours before it
// and a dream that ran that many hours before it: the runner's word on which
// sessions a launch hands must give a dream its five where the release started
// one, and none where it did not, the last dream having searched all kept before
// it. So a release that moves either number turns this red once it is measured.
//
// Mutations, each red: the five moved by one; the day by two hours either way;
// the instant left out; a dream's time read off the user's file; the session
// that dreamed last, or that a capacity dream ran in, handed some as another is.
func TestAQwenRunIsHandedSessionsWhereItsDreamTakesThem(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("testdata", "qwen", "*", "dream", "earlier.json"))
	if err != nil || len(files) < 2 {
		t.Fatalf("the releases measured are %v (%v), want two at least", files, err)
	}
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var measured struct {
			Cases []struct {
				Name      string
				Dreamed   float64   `json:"dreamed_hours_ago"`
				Kept      []float64 `json:"kept_hours_ago"`
				Continues string    `json:"continues"`
				SwitchOff bool      `json:"home_switches_it_off"`
				Dream     bool
			}
		}
		if err = json.Unmarshal(raw, &measured); err != nil || len(measured.Cases) == 0 {
			t.Fatalf("%s does not decode: %v", file, err)
		}
		for _, tc := range measured.Cases {
			// The home's own switch is Qwen Code's to read, in the box.
			if tc.SwitchOff {
				continue
			}
			meta, dream := "", ""
			if tc.Dreamed != 0 {
				at := ago(tc.Dreamed).Format("2006-01-02T15:04:05.000Z")
				capacity := ""
				if tc.Continues == "capacity" {
					capacity = `,"lastCapacityDream":{"sessionId":"capacity","completedAt":"` + at + `"}`
				}
				meta = `{"version":1,"lastDreamAt":"` + at + `","lastDreamSessionId":"dreamed"` + capacity + `}`
				dream = `{"through":"` + at + `"}`
			}
			search, searches := executor.NewQwenCode().SessionSearch(qwenMemoryOf(meta, dream), nil, tc.Continues, now)
			handed := 0
			for _, kept := range tc.Kept {
				//fixedwait:stated a case's hours before this test's own fixed now, against the instant the runner read from one
				if ago(kept).After(search.Kept.After) {
					handed++
				}
			}
			if due := searches && search.None == "" && handed >= search.Fewest; due != tc.Dream {
				t.Errorf("%s, %s: the launch hands a dream its sessions %v (%+v, %d of them), and the release dreamed %v",
					file, tc.Name, due, search, handed, tc.Dream)
			}
		}
	}
}

// NONE IS HANDED WHERE NO DREAM IS DUE, a day not being up since the last one,
// a capacity dream, or a launch that handed some and brought none; nor to a run
// of the session that dreamed last, in which none comes; nor where the seat's
// memory was not read. AND WHAT IS HANDED IS WHAT NO DREAM WAS: past the
// newest session handed to the run that dreamed, never past its dream, others
// having kept sessions while it worked; another run's dream moves nothing. A
// state that does not read, or says a time to come, says nothing.
//
// Mutations, each red: drop the capacity dream, or the day after a launch that
// brought none; take an unread memory for an empty one; ask past the dream's own
// time; settle a launch by another run's dream; believe a time to come; take a run
// that starts a session for one going on with a dream's that names none.
func TestAQwenRunIsHandedNoSessionWhileItsDreamIsNotDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	const (
		old     = `{"lastDreamAt":"2026-12-20T09:00:00.000Z","lastDreamSessionId":"other"}`
		dreamed = `{"lastDreamAt":"2026-12-20T09:00:00.000Z","lastDreamSessionId":"run"}`
		// A launch before that dream, which handed what was kept by two hours before it.
		handed = `{"through":"2026-12-01T00:00:00Z","handed":{"at":"2026-12-20T08:00:00Z",` +
			`"through":"2026-12-20T07:00:00Z","session":"run","before":"2026-12-05T00:00:00Z"}}`
	)
	// brought is the record of a launch at at that handed some after the dream of old.
	brought := func(at string) string {
		return `{"through":"2026-12-19T00:00:00Z","handed":{"at":"` + at + `","through":"2026-12-21T07:00:00Z",` +
			`"session":"run","before":"2026-12-20T09:00:00Z"}}`
	}
	day := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.UTC) }
	const sameAgain = "continues the session Qwen Code's dream last ran in"
	for name, tc := range map[string]struct {
		memory *sandbox.HarnessMemory
		due    bool
		after  time.Time
		why    string
		goesOn string // the session the run continues
	}{
		"memory not read": {nil, false, time.Time{}, "not read", ""},
		"never dreamed":   {qwenMemoryOf("", ""), true, time.Time{}, "", ""},
		"does not read":   {qwenMemoryOf("{", "{"), true, time.Time{}, "", ""},
		"a capacity dream today": {qwenMemoryOf(`{"lastDreamAt":"2026-12-20T09:00:00.000Z",`+
			`"lastCapacityDream":{"completedAt":"2026-12-22T01:00:00.000Z"}}`, ""), false, time.Time{}, "last ran at 2026-12-22T01", ""},
		"a capacity dream before": {qwenMemoryOf(`{"lastDreamAt":"2026-12-20T09:00:00.000Z",`+
			`"lastCapacityDream":{"completedAt":"2026-12-21T01:00:00.000Z"}}`, ""), true, time.Time{}, "", ""},
		"a dream before any record":          {qwenMemoryOf(old, ""), true, time.Time{}, "", ""},
		"the run handed them dreamed":        {qwenMemoryOf(dreamed, handed), true, day(20, 7), "", ""},
		"another run dreamed":                {qwenMemoryOf(old, handed), true, day(1, 0), "", ""},
		"handed today, no dream":             {qwenMemoryOf(old, brought("2026-12-22T08:00:00Z")), false, time.Time{}, "no dream followed", ""},
		"handed the day before, no dream":    {qwenMemoryOf(old, brought("2026-12-21T08:00:00Z")), true, day(19, 0), "", ""},
		"handed at a time to come, no dream": {qwenMemoryOf(old, brought("2027-12-21T08:00:00Z")), true, day(19, 0), "", ""},
		"searched to a time to come":         {qwenMemoryOf(old, `{"through":"2027-01-01T00:00:00Z"}`), true, time.Time{}, "", ""},
		"the session that dreamed goes on":   {qwenMemoryOf(dreamed, handed), false, time.Time{}, sameAgain, "run"},
		"another session goes on":            {qwenMemoryOf(dreamed, handed), true, day(20, 7), "", "other"},
		"a capacity dream's session goes on": {qwenMemoryOf(`{"lastDreamAt":"2026-12-20T09:00:00.000Z",`+
			`"lastDreamSessionId":"other","lastCapacityDream":{"completedAt":"2026-12-21T01:00:00.000Z","sessionId":"run"}}`, ""),
			false, time.Time{}, sameAgain, "run"},
	} {
		search, _ := executor.NewQwenCode().SessionSearch(tc.memory, nil, tc.goesOn, now)
		if (search.None == "") != tc.due || !search.Kept.After.Equal(tc.after) || !strings.Contains(search.None, tc.why) {
			t.Errorf("%s: the launch searches %+v, want due %v, after %v, saying %q", name, search, tc.due, tc.after, tc.why)
		}
	}
}

// A QWEN CODE SESSION OF ANY RELEASE IS SEARCHED, since the dream reads it as
// text, and a Codex one, whose memory reads its home's of any, but no other
// harness's or format's; a Hermes one is held to the release whose store it is
// taken into.
//
// Mutation: hold either's to the release a resume needs, or drop a check.
func TestARunnerSearchesTheSessionsItsHarnessReads(t *testing.T) {
	t.Parallel()
	qwen := sandbox.SessionArchive{Harness: executor.QwenCodeName, Format: executor.QwenArchiveFormat, Version: "0.31.0"}
	other, format := qwen, qwen
	other.Harness = executor.HermesName
	format.Format++
	hermes := sandbox.SessionArchive{Harness: executor.HermesName, Format: executor.HermesArchiveFormat, Version: "0.23.3"}
	old := hermes
	old.Version = "0.1.0"
	codex := sandbox.SessionArchive{Harness: executor.CodexName, Format: executor.Codex{}.ArchiveFormat(), Version: "0.1.0"}
	older := codex
	older.Format--
	for _, tc := range []struct {
		name    string
		runner  *executor.Runner
		archive sandbox.SessionArchive
		want    bool
	}{
		{"qwen, a release it resumes none of", executor.NewQwenCode(), qwen, true},
		{"qwen, another harness's", executor.NewQwenCode(), other, false},
		{"qwen, another format", executor.NewQwenCode(), format, false},
		{"hermes, its release", executor.NewHermes(), hermes, true},
		{"hermes, another release", executor.NewHermes(), old, false},
		{"codex, a release it resumes none of", executor.NewCodex(), codex, true},
		{"codex, another format", executor.NewCodex(), older, false},
		{"a runner that searches none", executor.NewClaudeCode(), qwen, false},
	} {
		if got := tc.runner.TakesSearched(tc.archive); got != tc.want {
			t.Errorf("%s: searched %v, want %v", tc.name, got, tc.want)
		}
	}
}

// qwenSearchedOf is a session of the seat's Qwen Code kept at kept, whose
// archive is body.
func qwenSearchedOf(id string, kept time.Time, body []byte) sandbox.SearchedSession {
	return sandbox.SearchedSession{Turn: "t-" + id, Kept: kept,
		Archive: sandbox.SessionArchive{Harness: executor.QwenCodeName, Format: executor.QwenArchiveFormat,
			Version: "0.31.0", SessionID: id},
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }}
}

// qwenDreamBox is a box whose Qwen Code stand-in records one chat of its own and
// copies the chats directory as it stands to $HOME/seen, then runs more; every
// other mode of the helper is the real one's, but for a `place` that fails once
// it has filed them where the home holds a `noplace`.
func qwenDreamBox(t *testing.T, more string) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	runner, box := qwenBox(t, `case "$2" in place|restore) `+shellword.Quote(nodeForQwen(t))+` "$@" || exit; [ ! -e "$HOME/noplace" ]; exit;; run) ;; *) exit 2;; esac
s=$4; cat > /dev/null; printf '%s\n' "$5" > "$HOME/mode"
k=$(pwd -P | sed 's/[^A-Za-z0-9]/-/g'); c="$HOME/.qwen/projects/$k/chats"; mkdir -p "$c"
cp -pR "$c" "$HOME/seen"; echo '{"type":"user"}' > "$c/$s.jsonl"
`+more+`
printf '{"type":"crewlet_qwen_session","session_id":"%s"}\n' "$s"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`)
	real, err := filepath.EvalSymlinks(filepath.Join(box.Home(), sandbox.WorkspaceSubdir))
	if err != nil {
		t.Fatal(err)
	}
	return runner, box, filepath.Join(executor.PathsFor(box).QwenDir(), "projects", qwenKey(real), "chats")
}

// chatsIn is the names in dir, sorted, none where it is not there.
func chatsIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

const (
	qwenEarlierA = "0a000000-0000-4000-8000-00000000000a"
	qwenEarlierB = "0b000000-0000-4000-8000-00000000000b"
	qwenEarlierC = "0c000000-0000-4000-8000-00000000000c"
	qwenEarlierD = "0d000000-0000-4000-8000-00000000000d"
	qwenEarlierE = "0e000000-0000-4000-8000-00000000000e"
)

// chatTexts is what each chat in dir holds, sorted.
func chatTexts(t *testing.T, dir string) []string {
	t.Helper()
	var texts []string
	for _, name := range chatsIn(t, dir) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, string(raw))
	}
	slices.Sort(texts)
	return texts
}

// qwenChatOf is an archive of one chat of the session id, holding text, kept in
// another box.
func qwenChatOf(t *testing.T, id, text string) []byte {
	t.Helper()
	return tarGz(t, "projects/-another-box/chats/"+id+".jsonl", []byte(text))
}

// qwenDreamRequest is a run whose launch read memory and handed it searched.
func qwenDreamRequest(memory *sandbox.HarnessMemory, searched ...sandbox.SearchedSession) sandbox.RunRequest {
	return sandbox.RunRequest{Brief: "begin", Memory: memory, MemorySetup: sandbox.MemorySetup{Made: true}, Searched: searched}
}

// dreamRecordOf is what the memory's take of box's run hands back as Crewlet's
// record of what the seat's dreams were handed, its one change.
func dreamRecordOf(t *testing.T, runner *executor.Runner, box sandbox.Sandbox) string {
	t.Helper()
	take, err := runner.TakeMemory(t.Context(), box, nil, nil)
	if err != nil || len(take.Changes) != 1 || take.Changes[0].Path != qwenDreamStored || take.Changes[0].Captured == nil ||
		!take.Changes[0].StateFile || !take.Changes[0].Unloaded || !take.LeftOut.Empty() {
		t.Fatalf("the memory's take is %+v (%v), want the record of what was handed, and nothing of the sessions", take, err)
	}
	return *take.Changes[0].Captured
}

// A QWEN CODE RUN'S DREAM FINDS THE SEAT'S EARLIER SESSIONS, AND THEY GO WITH
// THE RUN: each whole under the box's own key and a uuid of its own, its owner's
// alone to read, dated when it was kept and never before the last dream, whose
// search passes over an older file. One the box holds, or whose archive holds no
// chat of it, is not filed, and is named. Nothing of them is left after the run,
// in the box, its archive or its memory's take.
//
// Mutations, each red: date a file as copied, or as kept alone; file it under the
// session's id or its archive's key; file one the box holds; skip the removal;
// drop the `searched` line; pack every chat under the key.
func TestAQwenRunsDreamFindsTheSeatsEarlierSessionsAndTheyGoWithIt(t *testing.T) {
	t.Parallel()
	runner, box, chats := qwenDreamBox(t, "")
	home, err := filepath.Rel(box.Home(), chats)
	if err != nil {
		t.Fatal(err)
	}
	plant(t, box, map[string]string{home + "/" + qwenEarlierB + ".jsonl": "the box's own\n"})
	kept := time.Date(2026, 12, 20, 7, 30, 0, 123e6, time.UTC)
	dreamt := kept.Add(-time.Hour)
	_, res := runToEnd(t, runner, box, qwenDreamRequest(
		qwenMemoryOf(`{"lastDreamAt":"`+dreamt.Format("2006-01-02T15:04:05.000Z")+`"}`, ""),
		qwenSearchedOf(qwenEarlierA, kept, qwenChatOf(t, qwenEarlierA, "earlier a\nto its end\n")),
		qwenSearchedOf(qwenEarlierB, kept, qwenChatOf(t, qwenEarlierB, "earlier b\n")),
		qwenSearchedOf(qwenEarlierC, kept, []byte("no archive")),
		qwenSearchedOf(qwenEarlierD, kept, qwenChatOf(t, qwenEarlierA, "another's\n")),
		qwenSearchedOf(qwenEarlierE, dreamt.Add(-time.Hour), qwenChatOf(t, qwenEarlierE, "before the dream\n"))))
	p := executor.PathsFor(box)
	seen := filepath.Join(box.Home(), "seen")
	if got, want := chatTexts(t, seen), []string{"before the dream\n", "earlier a\nto its end\n", "the box's own\n"}; !slices.Equal(got, want) {
		t.Fatalf("Qwen Code ran beside %q, want %q\n%s", got, want, boxFile(t, box, p.Err()))
	}
	dated := map[string]time.Time{"earlier a\nto its end\n": kept, "before the dream\n": dreamt.Add(time.Second)}
	for _, name := range chatsIn(t, seen) {
		if name == qwenEarlierB+".jsonl" {
			continue
		}
		if id := strings.TrimSuffix(name, ".jsonl"); uuid.Validate(id) != nil || id == qwenEarlierA || id == qwenEarlierE {
			t.Errorf("a session is handed as %s, want a uuid of its own", name)
		}
		want := dated[boxFile(t, box, seen+"/"+name)]
		if info, err := os.Stat(seen + "/" + name); err != nil || !info.ModTime().Round(time.Millisecond).Equal(want) ||
			info.Mode().Perm() != 0o600 {
			t.Errorf("a handed session is %v (%v), want dated %v for its owner alone", info, err, want)
		}
	}
	want := []executorkeep.SearchedLeftOut{{Session: qwenEarlierB, Why: executorkeep.SearchedInStore},
		{Session: qwenEarlierC, Why: executorkeep.SearchedNotTaken}, {Session: qwenEarlierD, Why: executorkeep.SearchedNotTaken}}
	if !slices.Equal(res.SearchSkipped, want) {
		t.Errorf("the run's record leaves out %+v, want %+v", res.SearchSkipped, want)
	}

	own := []string{qwenEarlierB + ".jsonl", res.SessionID + ".jsonl"}
	slices.Sort(own)
	if got := chatsIn(t, chats); !slices.Equal(got, own) {
		t.Errorf("the run leaves the chats %v, want the box's own %v", got, own)
	}
	for _, left := range []string{p.QwenPlaced(), p.SessionStaging(), p.SessionSearched(0)} {
		if _, err := os.Lstat(left); !os.IsNotExist(err) {
			t.Errorf("the run leaves %s (%v)", left, err)
		}
	}
	_, body, err := runner.OpenCapture(t.Context(), box)
	if err != nil || body == nil {
		t.Fatalf("OpenCapture = %v, %v", body, err)
	}
	defer func() { _ = body.Close() }()
	if members := archiveMembers(t, body); len(members) != 1 || !strings.HasSuffix(slices.Collect(maps.Keys(members))[0],
		"/"+res.SessionID+".jsonl") {
		t.Errorf("the run's archive holds %v, want its own session alone", slices.Sorted(maps.Keys(members)))
	}
	dreamRecordOf(t, runner, box)
}

// THE SEAT'S MEMORY CARRIES WHAT A RUN'S DREAM WAS HANDED TO THE NEXT LAUNCH,
// whichever box it runs in: where that run dreamed, the next asks past the
// newest session it was handed, so one another box kept while it worked is
// handed after all. A later run of the same session handed none takes the record
// back: its dream, were it to bring one, searched none of them.
//
// Mutations, each red: write no record; record the dream's own time, or the
// oldest session's; leave the record of a run continued without them.
func TestWhatAQwenRunsDreamWasHandedIsKnownToTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, box, _ := qwenDreamBox(t, "")
	kept := time.Date(2026, 12, 20, 7, 30, 0, 123e6, time.UTC)
	_, res := runToEnd(t, runner, box, qwenDreamRequest(qwenMemoryOf("", ""),
		qwenSearchedOf(qwenEarlierA, kept, qwenChatOf(t, qwenEarlierA, "a\n")),
		qwenSearchedOf(qwenEarlierB, kept.Add(-time.Hour), qwenChatOf(t, qwenEarlierB, "b\n"))))
	record := dreamRecordOf(t, runner, box)
	// The dream came a while into the run, and the next launch two days on.
	dreamt := time.Now().UTC().Add(time.Minute)
	next := dreamt.Add(48 * time.Hour)
	meta := func(session string) string {
		return `{"lastDreamAt":"` + dreamt.Format("2006-01-02T15:04:05.000Z") + `","lastDreamSessionId":"` + session + `"}`
	}
	if search, _ := runner.SessionSearch(qwenMemoryOf(meta(res.SessionID), record), nil, "", next); search.None != "" || !search.Kept.After.Equal(kept) {
		t.Errorf("after the run handed them dreamed the launch searches %+v, want after %v (%s)", search, kept, record)
	}
	if search, _ := runner.SessionSearch(qwenMemoryOf("", record), nil, "", dreamt); search.None == "" {
		t.Errorf("within a day of a launch that brought no dream the next searches %+v (%s)", search, record)
	}

	_, again := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "carry on", Resume: res.SessionID,
		Memory: qwenMemoryOf("", record), MemorySetup: sandbox.MemorySetup{Made: true}})
	if again.SessionID != res.SessionID {
		t.Fatalf("the second run went on in %s, want the first's session %s", again.SessionID, res.SessionID)
	}
	if search, _ := runner.SessionSearch(qwenMemoryOf(meta(res.SessionID), dreamRecordOf(t, runner, box)), nil, "", next); search.None != "" ||
		!search.Kept.After.IsZero() {
		t.Errorf("after a dream of the session's later run, handed none, the launch searches %+v, want all the seat's", search)
	}
}

// A DREAM THAT ENDS AFTER THE RUN'S ANSWER WAS READ LEAVES ALL IT SHOULD: the
// earlier sessions stay in the box while it works, and go as it ends, and the
// memory taken then says to the next launch what this dream searched.
//
// Mutations, each red: remove what was placed as the answer is read; pack the
// memory before the harness is over.
func TestAQwenDreamThatEndsAfterTheAnswerIsKnownToTheNextLaunch(t *testing.T) {
	t.Parallel()
	runner, box, chats := qwenDreamBox(t, `
printf '{"type":"crewlet_qwen_session","session_id":"%s"}\n' "$s"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
f=$(sed -n 's/.*"finishing":"\([^"]*\)".*/\1/p' "$3")
echo '{"v":1,"code":0,"passes":["memory"],"bound_s":300}' > "$f.next" && mv "$f.next" "$f"
n=0; until [ -e "$HOME/dream" ]; do n=$((n+1)); [ $n -lt 600 ] || exit 3; sleep 0.05; done
cp -pR "$c" "$HOME/dreamt"
for m in "$HOME"/.qwen-memory/projects/*/meta.json; do
  printf '{"lastDreamAt":"%s","lastDreamSessionId":"%s"}' "$(date -u +%Y-%m-%dT%H:%M:%S.000Z)" "$s" > "$m"
done
exit 0
`)
	kept := time.Date(2026, 12, 20, 7, 30, 0, 123e6, time.UTC)
	handle, err := runner.Start(t.Context(), box, qwenDreamRequest(
		qwenMemoryOf(`{"lastDreamAt":"2026-12-19T07:30:00.000Z","lastDreamSessionId":"another"}`, ""),
		qwenSearchedOf(qwenEarlierA, kept, qwenChatOf(t, qwenEarlierA, "a\n"))))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, executor.PathsFor(box).Finishing(), "the answer")
	if state, err := runner.Poll(t.Context(), box, handle); err != nil || state != sandbox.JobFinishing {
		t.Fatalf("with its dream at work the run is %q (%v), want finishing", state, err)
	}
	handle.Finishing = true
	answer, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil || !answer.Success {
		t.Fatalf("the answer's read is %+v (%v), want a run that answered", answer, err)
	}
	if err := os.WriteFile(filepath.Join(box.Home(), "dream"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	qwenRunOver(t, runner, box, handle)
	if got := chatTexts(t, filepath.Join(box.Home(), "dreamt")); !slices.Contains(got, "a\n") {
		t.Errorf("past the answer the dream searched %q, want the earlier session among them", got)
	}
	if got := chatsIn(t, chats); !slices.Equal(got, []string{answer.SessionID + ".jsonl"}) {
		t.Errorf("the run leaves the chats %v, want its own", got)
	}
	take, err := runner.TakeMemory(t.Context(), box, nil, nil)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	taken := map[string]string{}
	for _, change := range take.Changes {
		if change.Captured != nil {
			taken[change.Path] = *change.Captured
		}
	}
	search, _ := runner.SessionSearch(qwenMemoryOf(taken[qwenMetaStored], taken[qwenDreamStored]), nil, "", time.Now().Add(48*time.Hour))
	if search.None != "" || !search.Kept.After.Equal(kept) {
		t.Errorf("two days on the launch searches %+v, want after %v (%v)", search, kept, taken)
	}
}

// qwenRunOver waits until handle's run, its harness's passes included, is over.
func qwenRunOver(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, handle sandbox.RunHandle) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) { //fixedwait:liveness
		state, err := runner.Poll(t.Context(), box, handle)
		if err != nil {
			t.Fatalf("Poll: %v", err)
		}
		if state.Over() {
			return
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatal("the run never finished")
		}
	}
}

// A DREAM CUT SHORT LEAVES NONE OF THE EARLIER SESSIONS BEHIND: asked to end
// while its dream works, as a waiting message has it, the run removes each it
// was handed as a dream that ended would, and keeps its own.
//
// Mutation: remove what was placed only where the harness ended by itself.
func TestAQwenDreamCutShortLeavesNoEarlierSession(t *testing.T) {
	t.Parallel()
	runner, box, chats := qwenDreamBox(t, `
printf '{"type":"crewlet_qwen_session","session_id":"%s"}\n' "$s"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
trap 'exit 0' TERM
f=$(sed -n 's/.*"finishing":"\([^"]*\)".*/\1/p' "$3")
echo '{"v":1,"code":0,"passes":["memory"],"bound_s":300}' > "$f.next" && mv "$f.next" "$f"
n=0; while [ $n -lt 600 ]; do n=$((n+1)); sleep 0.05; done
echo dreamt > "$HOME/dreamt"; exit 3
`)
	kept := time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC)
	handle, err := runner.Start(t.Context(), box, qwenDreamRequest(qwenMemoryOf("", ""),
		qwenSearchedOf(qwenEarlierA, kept, qwenChatOf(t, qwenEarlierA, "a\n")),
		qwenSearchedOf(qwenEarlierB, kept, qwenChatOf(t, qwenEarlierB, "b\n"))))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, executor.PathsFor(box).Finishing(), "the answer")
	if got := chatsIn(t, chats); len(got) != 3 {
		t.Fatalf("with its dream at work the run's chats are %v, want its own and the two it was handed", got)
	}
	handle.Finishing = true
	answer, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil || !answer.Success {
		t.Fatalf("the answer's read is %+v (%v), want a run that answered", answer, err)
	}
	if _, err := runner.AskEnd(t.Context(), box, handle); err != nil {
		t.Fatalf("AskEnd: %v", err)
	}
	qwenRunOver(t, runner, box, handle)
	if _, err := os.Stat(filepath.Join(box.Home(), "dreamt")); err == nil {
		t.Fatal("the dream ended by itself: the case cut nothing")
	}
	if got := chatsIn(t, chats); !slices.Equal(got, []string{answer.SessionID + ".jsonl"}) {
		t.Errorf("the cut run leaves the chats %v, want its own", got)
	}
}

// A RUN WHOSE EARLIER SESSIONS COULD NOT BE FILED AT ALL SAYS SO OF EACH and
// starts without them, any it had filed gone again.
//
// Mutation: leave `srch` empty where the helper fails, or what it filed.
func TestAQwenRunNamesEachEarlierSessionItsHelperCouldNotFile(t *testing.T) {
	t.Parallel()
	runner, box, _ := qwenDreamBox(t, "")
	plant(t, box, map[string]string{"noplace": ""})
	kept := time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC)
	_, res := runToEnd(t, runner, box, qwenDreamRequest(qwenMemoryOf("", ""),
		qwenSearchedOf(qwenEarlierA, kept, qwenChatOf(t, qwenEarlierA, "a\n")),
		qwenSearchedOf(qwenEarlierB, kept, qwenChatOf(t, qwenEarlierB, "b\n"))))
	want := []executorkeep.SearchedLeftOut{{Session: qwenEarlierA, Why: executorkeep.SearchedNotTaken},
		{Session: qwenEarlierB, Why: executorkeep.SearchedNotTaken}}
	if !slices.Equal(res.SearchSkipped, want) {
		t.Errorf("the run's record leaves out %+v, want %+v", res.SearchSkipped, want)
	}
	if got := chatsIn(t, filepath.Join(box.Home(), "seen")); len(got) != 0 {
		t.Errorf("Qwen Code ran beside %v, want none", got)
	}
}

// WHAT A KILLED RUN PLACED GOES BEFORE THE NEXT RUN BEGINS, and the debug log it
// left, each by its own record; a record line that names anything but a chat of the
// store removes nothing. In a `~/.qwen` linked out of the box another's chats and
// logs stay.
//
// Mutations, each red: drop either removal from the clear; keep the record; take a
// line's path unchecked; clear a linked directory whole.
func TestAChatAKilledQwenRunPlacedGoesBeforeTheNextRun(t *testing.T) {
	t.Parallel()
	for name, linked := range map[string]bool{"in the box": false, "linked out": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box, chats := qwenDreamBox(t, "")
			p := executor.PathsFor(box)
			if linked {
				if err := os.Symlink(t.TempDir(), p.QwenDir()); err != nil {
					t.Fatal(err)
				}
			}
			var within [3]string
			for i, at := range []string{chats, p.QwenPlaced(), p.QwenDebugged()} {
				rel, err := filepath.Rel(box.Home(), at)
				if err != nil {
					t.Fatal(err)
				}
				within[i] = rel
			}
			placed, record, debugged := within[0], within[1], within[2]
			plant(t, box, map[string]string{
				placed + "/" + qwenEarlierA + ".jsonl":         "{}\n",
				placed + "/" + qwenEarlierB + ".jsonl.placing": "{",
				placed + "/" + qwenEarlierC + ".jsonl":         "another's\n",
				".qwen/debug/" + qwenEarlierA + ".txt":         "the killed run's\n",
				".qwen/debug/" + qwenEarlierC + ".txt":         "another's\n",
				"outside.jsonl":                                "a person's\n",
				debugged:                                       qwenEarlierA + "\n",
				record: "d1 " + placed + "/" + qwenEarlierA + ".jsonl\nd2 " + placed + "/" + qwenEarlierB + ".jsonl\n" +
					"d3 outside.jsonl\nd4 " + placed + "/../../../../outside.jsonl\nd5 .qwen/projects/../../outside.jsonl\nd6\n\n" +
					"d7 " + filepath.Dir(placed) + "/" + qwenEarlierC + ".jsonl\n",
			})
			runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin"})
			if got := chatsIn(t, filepath.Join(box.Home(), "seen")); !slices.Equal(got, []string{qwenEarlierC + ".jsonl"}) {
				t.Errorf("the next run began beside %v, want the chat no run placed alone", got)
			}
			if boxFile(t, box, box.Home()+"/outside.jsonl") != "a person's\n" {
				t.Error("the record's lines removed a file outside the store")
			}
			logs := chatsIn(t, p.QwenDebugDir())
			if slices.Contains(logs, qwenEarlierA+".txt") {
				t.Errorf("the killed run's debug log is left: %v", logs)
			}
			if linked && !slices.Contains(logs, qwenEarlierC+".txt") {
				t.Errorf("the linked directory's logs are %v, want another's among them", logs)
			}
			for _, at := range []string{p.QwenPlaced(), p.QwenDebugged()} {
				if _, err := os.Lstat(at); !os.IsNotExist(err) {
					t.Errorf("the record %s is left (%v)", at, err)
				}
			}
		})
	}
}

// A PLACED CHAT THAT CANNOT BE REMOVED REFUSES NO RUN, of Qwen Code or of any
// other harness in the box, whose clear puts back what a killed one left too:
// the run starts, and the record stands for the next try.
//
// Mutation: fail the clear on it, or drop the record.
func TestAPlacedChatThatStaysRefusesNoRun(t *testing.T) {
	t.Parallel()
	runner, box, chats := qwenDreamBox(t, "")
	placed, err := filepath.Rel(box.Home(), chats)
	if err != nil {
		t.Fatal(err)
	}
	p := executor.PathsFor(box)
	record, err := filepath.Rel(box.Home(), p.QwenPlaced())
	if err != nil {
		t.Fatal(err)
	}
	// Under another key, which the run itself writes nothing in.
	stays := filepath.Dir(filepath.Dir(placed)) + "/another-key/chats"
	line := "d1 " + stays + "/" + qwenEarlierA + ".jsonl\n"
	plant(t, box, map[string]string{stays + "/" + qwenEarlierA + ".jsonl": "{}\n", record: line})
	dir := filepath.Join(box.Home(), stays)
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory nothing can be removed from
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // the case's own box, to be removed
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin"})
	if !res.Success {
		t.Errorf("the run ended %+v, want it unhurt by a chat that stays", res)
	}
	if os.Geteuid() == 0 { // no mode keeps root from removing it
		return
	}
	if got := boxFile(t, box, p.QwenPlaced()); got != line {
		t.Errorf("the record of the chat that stays is %q, want %q", got, line)
	}
}

// A PLACED CHAT IS FORGOTTEN ONLY ONCE IT IS GONE: while a clear cannot remove it in
// a `~/.qwen` linked out of the box ([outOfReach]), the record stands, and the first
// clear that can removes the chat and then the record. In the home, a store that is
// gone took its chats along.
//
// Mutations, each red: pass over a line whose directory is not there; drop the record
// with a chat left; keep it for a store gone from the home.
func TestAPlacedChatIsForgottenOnlyOnceItIsGone(t *testing.T) {
	t.Parallel()
	const chat = "projects/a-key/chats/" + qwenEarlierA + ".jsonl"
	for _, how := range []string{"nowhere", "unmounted", "closed", "in the home"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			runner, box, _ := qwenDreamBox(t, "")
			p, theirs := executor.PathsFor(box), filepath.Join(t.TempDir(), "qwen")
			record, err := filepath.Rel(box.Home(), p.QwenPlaced())
			if err != nil {
				t.Fatal(err)
			}
			line := "d1 .qwen/" + chat + "\n"
			files := map[string]string{record: line}
			if how != "in the home" {
				if err := errors.Join(os.Mkdir(theirs, 0o700), os.Symlink(theirs, p.QwenDir())); err != nil {
					t.Fatal(err)
				}
				files[".qwen/"+chat] = "{}\n"
			}
			plant(t, box, files)
			cleared := func() {
				t.Helper()
				if _, err := runner.ClearArtifacts(t.Context(), box); err != nil {
					t.Fatal(err)
				}
			}
			if how != "in the home" {
				back := outOfReach(t, how, theirs, filepath.Dir(chat))
				cleared()
				if got := boxFile(t, box, p.QwenPlaced()); got != line {
					t.Errorf("with the chat out of reach the clear left the record %q, want %q", got, line)
				}
				back()
			}
			cleared()
			for _, at := range []string{filepath.Join(theirs, chat), p.QwenPlaced()} {
				if _, err := os.Lstat(at); !os.IsNotExist(err) {
					t.Errorf("%s is left (%v)", at, err)
				}
			}
		})
	}
}

// A RUN PACKS THE SESSION UNDER ITS OWN KEY, whatever another box writing
// through the same `~/.qwen` holds of it under another, older or newer: at the
// run's end, and in a pack the engine makes.
//
// Mutation: take the last copy found, or the newest, at either.
func TestAQwenRunPacksTheSessionUnderItsOwnKey(t *testing.T) {
	t.Parallel()
	runner, box, _ := qwenDreamBox(t, `for o in 0-other zz-other; do o="$HOME/.qwen/projects/$o/chats"; mkdir -p "$o"
echo another > "$o/$s.jsonl"; touch -t 209901010000 "$o/$s.jsonl"; done`)
	runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin"})
	packed := func(how string, body io.ReadCloser, err error) {
		t.Helper()
		if err != nil || body == nil {
			t.Fatalf("%s = %v, %v", how, body, err)
		}
		defer func() { _ = body.Close() }()
		for name, text := range archiveMembers(t, body) {
			if text != "{\"type\":\"user\"}\n" {
				t.Errorf("%s packed %s, holding %q, want its own chat", how, name, text)
			}
		}
	}
	_, body, err := runner.OpenCapture(t.Context(), box)
	packed("the run's end", body, err)
	_, body, release, err := runner.PackCapture(t.Context(), box, false)
	packed("the engine", body, err)
	release(t.Context())
}
