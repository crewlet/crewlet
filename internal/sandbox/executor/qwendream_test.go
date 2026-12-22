package executor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenMemoryOf is a seat's Qwen Code memory whose project dream state is meta,
// none where empty.
func qwenMemoryOf(meta string) *sandbox.HarnessMemory {
	if meta == "" {
		return &sandbox.HarnessMemory{}
	}
	return &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: ".qwen-memory/user-memory-meta.json", Content: `{"lastDreamAt":"2001-01-01T00:00:00.000Z"}`},
		{Path: ".qwen-memory/projects/crewlet-workspace/meta.json", Content: meta}}}
}

// THE RUN IS HANDED EARLIER SESSIONS EXACTLY WHERE QWEN CODE'S OWN GATE TAKES
// THEM FOR A DREAM. Each case of earlier.json is a run of the real release, by
// the engine's own script, over whole sessions kept that many hours before it
// and a dream that ran that many hours before it: the runner's word on which
// sessions a launch hands must give a dream its five where the release started
// one, and none where it did not. So a release that moves either number turns
// this red once it is measured.
//
// Mutations, each red: the five moved by one; the day by two hours either way;
// the instant left out; a dream's time read off the user's file.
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
			meta := ""
			if tc.Dreamed != 0 {
				meta = `{"version":1,"lastDreamAt":"` + ago(tc.Dreamed).Format("2006-01-02T15:04:05.000Z") + `"}`
			}
			search, searches := executor.NewQwenCode().SessionSearch(qwenMemoryOf(meta), now)
			handed := 0
			for _, kept := range tc.Kept {
				//fixedwait:stated a case's hours before this test's own fixed now, against the instant the runner read from one
				if ago(kept).After(search.After) {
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

// NO SESSION IS HANDED WHERE THE LAST DREAM IS NOT KNOWN TO BE A DAY OLD: a
// capacity dream inside the day holds the next off as a dream does, and a
// memory the launch could not read says nothing of when one ran; a state that
// does not read is a project never dreamed about, as Qwen Code takes it.
//
// Mutation: drop the capacity dream, or take an unread memory for an empty one.
func TestAQwenRunIsHandedNoSessionWhileItsDreamIsNotDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		memory *sandbox.HarnessMemory
		due    bool
		after  time.Time
	}{
		"memory not read": {nil, false, time.Time{}},
		"never dreamed":   {qwenMemoryOf(""), true, time.Time{}},
		"does not read":   {qwenMemoryOf("{"), true, time.Time{}},
		"a capacity dream today": {qwenMemoryOf(`{"lastDreamAt":"2026-12-20T09:00:00.000Z",` +
			`"lastCapacityDream":{"completedAt":"2026-12-22T01:00:00.000Z"}}`), false, time.Time{}},
		"a capacity dream before": {qwenMemoryOf(`{"lastDreamAt":"2026-12-20T09:00:00.000Z",` +
			`"lastCapacityDream":{"completedAt":"2026-12-21T01:00:00.000Z"}}`), true,
			time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)},
	} {
		search, _ := executor.NewQwenCode().SessionSearch(tc.memory, now)
		if (search.None == "") != tc.due || !search.After.Equal(tc.after) {
			t.Errorf("%s: the launch searches %+v, want due %v and after %v", name, search, tc.due, tc.after)
		}
	}
}

// A QWEN CODE SESSION OF ANY RELEASE IS SEARCHED, since the dream reads it as
// text, but no other harness's or format's; a Hermes one is held to the release
// whose store it is taken into.
//
// Mutation: hold Qwen Code's to the release a resume needs, or drop a check.
func TestARunnerSearchesTheSessionsItsHarnessReads(t *testing.T) {
	t.Parallel()
	qwen := sandbox.SessionArchive{Harness: executor.QwenCodeName, Format: executor.QwenArchiveFormat, Version: "0.31.0"}
	other, format := qwen, qwen
	other.Harness = executor.HermesName
	format.Format++
	hermes := sandbox.SessionArchive{Harness: executor.HermesName, Format: executor.HermesArchiveFormat, Version: "0.23.3"}
	old := hermes
	old.Version = "0.1.0"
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
// other mode of the helper is the real one's.
func qwenDreamBox(t *testing.T, more string) (*executor.Runner, sandbox.Sandbox, string) {
	t.Helper()
	runner, box := qwenBox(t, `case "$2" in place|restore) exec `+shellword.Quote(nodeForQwen(t))+` "$@";; run) ;; *) exit 2;; esac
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
)

// A QWEN CODE RUN'S DREAM FINDS THE SEAT'S EARLIER SESSIONS, AND THEY GO WITH
// THE RUN. Each is under the box's own key while Qwen Code runs, whole, its file
// time when it was kept, its owner's alone to read; one the box holds already
// stands as it is, and one whose archive holds no chat of it is not filed, each
// named on the record. Once the run is over only the box's own chats are left,
// with no record or unpacked copy of the others, and neither the run's archive
// nor its memory's take holds one.
//
// Mutations, each red: leave the file time as the copy made it; place over the
// box's own; place under the archive's key; skip the removal at the run's end;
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
	chatOf := func(id, text string) []byte {
		return tarGz(t, "projects/-another-box/chats/"+id+".jsonl", []byte(text))
	}
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin", Memory: &sandbox.HarnessMemory{},
		MemorySetup: sandbox.MemorySetup{Made: true}, Searched: []sandbox.SearchedSession{
			qwenSearchedOf(qwenEarlierA, kept, chatOf(qwenEarlierA, "earlier a\nto its end\n")),
			qwenSearchedOf(qwenEarlierB, kept, chatOf(qwenEarlierB, "earlier b\n")),
			qwenSearchedOf(qwenEarlierC, kept, []byte("no archive")),
			qwenSearchedOf(qwenEarlierD, kept, chatOf(qwenEarlierA, "another's\n"))}})
	p := executor.PathsFor(box)
	seen := filepath.Join(box.Home(), "seen")
	if got, want := chatsIn(t, seen), []string{qwenEarlierA + ".jsonl", qwenEarlierB + ".jsonl"}; !slices.Equal(got, want) {
		t.Fatalf("Qwen Code ran beside %v, want %v\n%s", got, want, boxFile(t, box, p.Err()))
	}
	if a, b := boxFile(t, box, seen+"/"+qwenEarlierA+".jsonl"), boxFile(t, box, seen+"/"+qwenEarlierB+".jsonl"); a !=
		"earlier a\nto its end\n" || b != "the box's own\n" {
		t.Errorf("the dream reads %q and %q, want the handed session whole and the box's own", a, b)
	}
	if info, err := os.Stat(seen + "/" + qwenEarlierA + ".jsonl"); err != nil || !info.ModTime().Round(time.Millisecond).Equal(kept) ||
		info.Mode().Perm() != 0o600 {
		t.Errorf("the handed session is %v (%v), want kept at %v for its owner alone", info, err, kept)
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
	take, err := runner.TakeMemory(t.Context(), box, nil, nil)
	if err != nil || len(take.Changes) != 0 || !take.LeftOut.Empty() {
		t.Errorf("the memory's take is %+v (%v), want nothing of the sessions handed", take, err)
	}
}

// WHAT A KILLED RUN PLACED GOES BEFORE THE NEXT RUN BEGINS, so a run that
// continues one of those sessions never takes the placed copy for the box's own;
// a record line that names anything but a chat of the store removes nothing.
//
// Mutations, each red: drop the removal from the clear; keep the record; join a
// line's words to a path unchecked.
func TestAChatAKilledQwenRunPlacedIsNeverContinuedAsTheBoxesOwn(t *testing.T) {
	t.Parallel()
	runner, box, chats := qwenDreamBox(t, "")
	key := filepath.Base(filepath.Dir(chats))
	placed, err := filepath.Rel(box.Home(), chats)
	if err != nil {
		t.Fatal(err)
	}
	p := executor.PathsFor(box)
	record, err := filepath.Rel(box.Home(), p.QwenPlaced())
	if err != nil {
		t.Fatal(err)
	}
	plant(t, box, map[string]string{
		placed + "/" + qwenEarlierA + ".jsonl":         "{}\n",
		placed + "/" + qwenEarlierB + ".jsonl.placing": "{",
		placed + "/" + qwenEarlierC + ".jsonl":         "the box's own\n",
		"outside.jsonl":                                "a person's\n",
		record: key + "/" + qwenEarlierA + "\n" + key + "/" + qwenEarlierB + "\n../../../../outside\n" +
			key + "/../../../../outside\n/x\nx/\n\n",
	})
	_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "carry on", Resume: qwenEarlierA})
	if mode := strings.TrimSpace(boxFile(t, box, box.Home()+"/mode")); mode != "new" || res.Continued {
		t.Errorf("the run continues the copy a killed run placed (mode %q, continued %v)", mode, res.Continued)
	}
	if got := chatsIn(t, filepath.Join(box.Home(), "seen")); !slices.Equal(got, []string{qwenEarlierC + ".jsonl"}) {
		t.Errorf("the next run began beside %v, want the box's own chat alone", got)
	}
	if boxFile(t, box, box.Home()+"/outside.jsonl") != "a person's\n" {
		t.Error("the record's lines removed a file outside the store")
	}
	if _, err := os.Lstat(p.QwenPlaced()); !os.IsNotExist(err) {
		t.Errorf("the record is left (%v)", err)
	}
}

// A RUN PACKS ITS OWN SESSION, NOT A COPY ANOTHER BOX PLACED: where `~/.qwen`
// is a link boxes share, another's run may have placed this session under its
// own key with the time it was kept, and the newest copy is the run's.
//
// Mutation: take the last copy found, whatever its time.
func TestAQwenRunPacksItsSessionBesideACopyAnotherBoxPlaced(t *testing.T) {
	t.Parallel()
	runner, box, _ := qwenDreamBox(t, `for o in 0-other zz-other; do o="$HOME/.qwen/projects/$o/chats"; mkdir -p "$o"
echo placed > "$o/$s.jsonl"; touch -t 202601010000 "$o/$s.jsonl"; done`)
	runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin"})
	_, body, err := runner.OpenCapture(t.Context(), box)
	if err != nil || body == nil {
		t.Fatalf("OpenCapture = %v, %v", body, err)
	}
	defer func() { _ = body.Close() }()
	for name, text := range archiveMembers(t, body) {
		if text != "{\"type\":\"user\"}\n" {
			t.Errorf("the run packed %s, holding %q, want its own chat", name, text)
		}
	}
}
