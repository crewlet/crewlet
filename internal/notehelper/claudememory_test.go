package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// memoryRig is a run's memory directory and saves, over an engine that answers each
// save as answer says.
type memoryRig struct {
	t      *testing.T
	dir    string
	m      memorySaver
	at     time.Time
	mu     sync.Mutex   // an answer still held is served beside the next
	sent   []memorySave // under mu
	answer func(memorySave) memorySaved
	hold   chan struct{} // an engine that answers only once it closes
}

func newMemoryRig(t *testing.T) *memoryRig {
	t.Helper()
	root := t.TempDir()
	r := &memoryRig{t: t, dir: filepath.Join(root, "memory"), at: time.Unix(1_800_000_000, 0)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in memorySave
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Errorf("the save does not read: %v", err)
		}
		r.mu.Lock()
		r.sent = append(r.sent, in)
		r.mu.Unlock()
		if r.hold != nil {
			<-r.hold
		}
		out := memorySaved{}
		if r.answer != nil {
			out = r.answer(in)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	r.m = memorySaver{c: memoryConfig{Route: filepath.Join(root, "route"), Dir: filepath.Join(root, "dir"),
		State: filepath.Join(root, "state"), Merge: filepath.Join(root, "state", "merge")},
		now: func() time.Time { return r.at }, wait: memoryAnswerWait, short: memoryShort}
	r.file(r.m.c.Route, server.URL)
	r.file(r.m.c.Dir, r.dir+"\n")
	r.file(filepath.Join(r.m.c.State, "open.json"), "[]")
	return r
}

// asked is every save sent so far.
func (r *memoryRig) asked() []memorySave {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func (r *memoryRig) file(p, content string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// note writes one note, never at the instant of an earlier write of it.
func (r *memoryRig) note(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	r.file(p, content)
	r.at = r.at.Add(time.Millisecond)
	if err := os.Chtimes(p, r.at, r.at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *memoryRig) begin() {
	r.t.Helper()
	if err := r.m.start(); err != nil {
		r.t.Fatal(err)
	}
}

// batch fires after a batch long enough after the last save, and is what the agent is told.
func (r *memoryRig) batch() string {
	r.t.Helper()
	r.at = r.at.Add(time.Hour)
	told, err := r.m.fire(r.t.Context(), "PostToolBatch", true)
	if err != nil {
		r.t.Fatal(err)
	}
	return told
}

func (r *memoryRig) state() memoryState {
	r.t.Helper()
	raw, err := os.ReadFile(r.m.statePath())
	var s memoryState
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func paths(save memorySave) []string {
	out := make([]string, len(save.Files))
	for i, f := range save.Files {
		out[i] = f.Path
	}
	return out
}

// A NOTE IS SENT ONCE, WHEN IT CHANGED: nothing where nothing did, a removed one as
// removed, the index after the notes it names, and nothing before the pause is over
// but at the run's finish.
func TestARunsNotesAreSavedAsItWritesThem(t *testing.T) {
	r := newMemoryRig(t)
	r.note("kept.md", "as restored")
	r.note("old.md", "as restored")
	r.begin()
	if r.batch(); len(r.asked()) != 0 {
		t.Fatalf("a batch that changed nothing saved %v", r.asked())
	}
	r.note("MEMORY.md", "- [New](new.md)")
	r.note("new.md", "new")
	if err := os.Remove(filepath.Join(r.dir, "old.md")); err != nil {
		t.Fatal(err)
	}
	r.batch()
	if len(r.asked()) != 1 || !slices.Equal(paths(r.asked()[0]), []string{"new.md", "old.md", "MEMORY.md"}) ||
		r.asked()[0].Files[0].Content != "new" || !r.asked()[0].Files[1].Removed {
		t.Fatalf("the save was %+v, want the new note, the removed one and the index last", r.asked())
	}
	if r.batch(); len(r.asked()) != 1 {
		t.Fatalf("what was saved was sent again: %+v", r.asked()[1:])
	}
	r.note("new.md", "new again")
	r.batch()
	r.note("new.md", "and again")
	r.at = r.at.Add(time.Second)
	if _, err := r.m.fire(t.Context(), "PostToolBatch", true); err != nil || len(r.asked()) != 2 {
		t.Fatalf("a batch a second after a save saved (%d saves, %v)", len(r.asked()), err)
	}
	if _, err := r.m.fire(t.Context(), claudeFinishEvent, true); err != nil || len(r.asked()) != 3 {
		t.Fatalf("the finish saved nothing (%d saves, %v)", len(r.asked()), err)
	}
}

// THE PAUSE GROWS WITH THE SAVES, so a run that always writes makes about 240 records
// a day.
func TestTheSavesOfADayStayFew(t *testing.T) {
	r := newMemoryRig(t)
	r.begin()
	for range 24 * 60 * 60 / 5 {
		r.at = r.at.Add(5 * time.Second)
		r.note("busy.md", r.at.String())
		if _, err := r.m.fire(t.Context(), "PostToolBatch", true); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.asked()); n < 200 || n > 340 {
		t.Errorf("a day of writing made %d saves", n)
	}
}

// standsOnce answers the first save of path with text in its place, and takes every
// later one.
func standsOnce(path, digest, text string) func(memorySave) memorySaved {
	done := false
	return func(in memorySave) memorySaved {
		if done || !slices.Contains(paths(in), path) {
			return memorySaved{}
		}
		done = true
		return memorySaved{Standing: []memoryStanding{{Path: path, Wrote: "mine", Stored: digest, Content: text}}}
	}
}

// ANOTHER RUN'S TEXT IS HANDED ONCE, in a file whose removal ends the merge: the next
// save says the agent merged it, and that its own earlier text is in the note.
func TestAnotherRunsTextIsMergedOnceItsFileIsRemoved(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "abcdef0123", "theirs")
	r.begin()
	r.note("deploy.md", "ours")
	told := r.batch()
	file := filepath.Join(r.m.c.Merge, "deploy.abcdef01.md")
	if !strings.Contains(told, "`deploy.md`") || !strings.Contains(told, file) || !strings.Contains(told, "theirs") {
		t.Fatalf("the agent was told %q, want the note, the file %s and its text", told, file)
	}
	if strings.HasPrefix(file, r.dir) {
		t.Fatal("the text to merge lies in the memory directory, where it would be a note")
	}
	if again := r.batch(); again != "" || len(r.asked()) != 1 {
		t.Fatalf("the agent was told again: %q, after %d saves", again, len(r.asked()))
	}
	r.note("deploy.md", "ours and theirs")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	r.batch()
	last := r.asked()[len(r.asked())-1]
	if last.Handed["deploy.md"] != (memoryHanded{Digest: "abcdef0123", Merged: true}) ||
		!slices.Equal(last.Past, []memoryPast{{Path: "deploy.md", Digest: "mine"}}) {
		t.Fatalf("the merge was sent as %+v", last)
	}
	if left := r.state().Texts; len(left) != 0 {
		t.Errorf("a merged text is still open: %+v", left)
	}
}

// OF AN INDEX THE AGENT IS HANDED THE LINES ITS OWN LACKS, and where it lacks none it is
// told nothing, and its index is sent as merged.
//
// Mutations, each red: say the file is the other's text; tell of an index that lacks
// nothing; leave it standing unmerged.
func TestAnIndexIsMergedByItsLines(t *testing.T) {
	for lines, tells := range map[string]bool{"- [C](c.md)\n": true, "": false} {
		r := newMemoryRig(t)
		once := standsOnce("MEMORY.md", "abcdef0123", lines)
		r.answer = func(in memorySave) memorySaved {
			out := once(in)
			for i := range out.Standing {
				out.Standing[i].Lines = true
			}
			return out
		}
		r.begin()
		r.note("MEMORY.md", "- [A](a.md)\n")
		told := r.batch()
		if tells != strings.Contains(told, "lines yours lacks") || tells != strings.Contains(told, "- [C](c.md)") ||
			!tells && told != "" {
			t.Errorf("handed the lines %q the agent was told %q", lines, told)
		}
		if tells {
			continue
		}
		r.batch()
		if last := r.asked()[len(r.asked())-1]; len(r.asked()) != 2 ||
			last.Handed["MEMORY.md"] != (memoryHanded{Digest: "abcdef0123", Merged: true}) {
			t.Errorf("an index that lacks nothing was sent as %+v", r.asked())
		}
	}
}

// REMOVING THE FILE ALONE says the text adds nothing: the note is sent again though it
// did not change, or the other text would stand for good.
func TestATextThatAddsNothingIsAnswered(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "abcdef0123", "theirs")
	r.begin()
	r.note("deploy.md", "ours")
	r.batch()
	if err := os.Remove(r.state().Texts[0].File); err != nil {
		t.Fatal(err)
	}
	r.batch()
	last := r.asked()[len(r.asked())-1]
	if len(r.asked()) != 2 || last.Files[0].Content != "ours" || !last.Handed["deploy.md"].Merged {
		t.Fatalf("the saves were %+v", r.asked())
	}
}

// A NOTE WRITTEN ON WITHOUT A MERGE is sent as unmerged, so the engine keeps the text
// it replaces, until its file goes.
func TestAnUnmergedTextStaysOpen(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "abcdef0123", "theirs")
	r.begin()
	r.note("deploy.md", "ours")
	r.batch()
	r.note("deploy.md", "ours, longer")
	r.batch()
	if h := r.asked()[1].Handed["deploy.md"]; h != (memoryHanded{Digest: "abcdef0123"}) {
		t.Fatalf("a note written on was sent as %+v", h)
	}
	if err := os.Remove(r.state().Texts[0].File); err != nil {
		t.Fatal(err)
	}
	r.batch()
	if last := r.asked()[len(r.asked())-1]; len(last.Files) != 0 ||
		!slices.Equal(last.Past, []memoryPast{{Path: "deploy.md", Digest: "abcdef0123"}}) {
		t.Fatalf("the merge was sent as %+v", last)
	}
	if left := r.state().Texts; len(left) != 0 {
		t.Errorf("a merged text is still open: %+v", left)
	}
}

// ONE NOTE IS ASKED FOR AT MOST THREE TIMES A RUN, however often others write it; a
// person's delete is told all the same, or the note would be saved no more.
func TestANoteIsAskedForAtMostThreeTimes(t *testing.T) {
	r := newMemoryRig(t)
	n := 0
	r.answer = func(memorySave) memorySaved {
		n++
		return memorySaved{Standing: []memoryStanding{{Path: "deploy.md", Wrote: "mine",
			Stored: strings.Repeat(string(rune('a'+n)), 8), Content: "theirs"}}}
	}
	r.begin()
	asked := 0
	for i := range 6 {
		r.note("deploy.md", strings.Repeat("x", i+1))
		if r.batch() != "" {
			asked++
		}
	}
	if asked != memoryAsks {
		t.Errorf("the agent was asked %d times, want %d", asked, memoryAsks)
	}
	r.answer = func(memorySave) memorySaved {
		return memorySaved{Standing: []memoryStanding{{Path: "deploy.md", Wrote: "mine", Deleted: 9}}}
	}
	r.note("deploy.md", "written on")
	if told := r.batch(); !strings.Contains(told, "A person deleted") {
		t.Errorf("after %d asks the agent was told %q of a person's delete", memoryAsks, told)
	}
}

// WHO DELETED A NOTE DECIDES WHAT ITS AGENT IS TOLD: a person's delete stands and the
// note is not to come back unasked; another run may have moved what it said. A text an
// earlier run left of a note that is gone says so too, one whose note is there does not,
// and none that nobody merged it: the engine may have kept it past its merge.
// WHAT IT MOVED INTO A NOTE A PERSON DELETED it is told to write elsewhere, whether or not
// another run has written that note anew: no engine can tell those words from the rest.
//
// ITS COPY OF THAT NOTE IT IS TO DELETE THEN: while it is there, a note waits.
//
// Mutations, each red: tell both deletes alike; call every earlier run's note there; say
// nothing of what it moved, of either; say nothing of its copy; say nobody merged a kept text.
func TestTheAgentIsToldWhoDeletedANote(t *testing.T) {
	for name, tc := range map[string]struct {
		deleted   int64
		says, not string
	}{
		"a person":    {7, "only if somebody asks you to", "Another run"},
		"another run": {0, "look there first", "A person"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMemoryRig(t)
			r.answer = func(memorySave) memorySaved {
				return memorySaved{Standing: []memoryStanding{{Path: "deploy.md", Wrote: "mine", Deleted: tc.deleted}}}
			}
			r.begin()
			r.note("deploy.md", "ours")
			const moved = "moved something into it from another note"
			told := r.batch()
			if !strings.Contains(told, tc.says) || strings.Contains(told, tc.not) ||
				strings.Contains(told, moved) != (tc.deleted != 0) ||
				strings.Contains(told, "Then delete this note's file") != (tc.deleted != 0) {
				t.Errorf("the agent was told %q", told)
			}
			if tc.deleted == 0 {
				return
			}
			r.answer = func(memorySave) memorySaved {
				return memorySaved{Standing: []memoryStanding{{Path: "deploy.md", Wrote: "mine", Stored: "abcdef0123",
					Content: "a new note", Deleted: tc.deleted}}}
			}
			r.note("deploy.md", "ours, longer")
			if told = r.batch(); !strings.Contains(told, "a new note") || !strings.Contains(told, moved) {
				t.Errorf("of a note written anew since the agent was told %q", told)
			}
		})
	}
	m := memorySaver{}
	for _, gone := range []bool{true, false} {
		file := filepath.Join(t.TempDir(), "text.md")
		if err := os.WriteFile(file, []byte("earlier"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := memoryState{Texts: []memoryText{{Path: "a.md", Digest: "d1", File: file, Kept: true, Gone: gone}}}
		if told := m.tell(&s, nil); strings.Contains(told, "another run deleted the note") != gone ||
			strings.Contains(told, "may not be merged yet") == gone {
			t.Errorf("of a note gone (%t) the agent was told %q", gone, told)
		}
		s = memoryState{Texts: []memoryText{{Path: memoryIndexName, Digest: "d1", File: file, Kept: true, Lines: true}}}
		if told := m.tell(&s, nil); !strings.Contains(told, "may not be merged yet") {
			t.Errorf("of an index's lines the agent was told %q", told)
		}
	}
}

// A NOTE A PERSON DELETED may be written again, once the agent was told.
func TestADeletedNoteMayBeWrittenAgain(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "", "")
	r.begin()
	r.note("deploy.md", "ours")
	if told := r.batch(); !strings.Contains(told, "deleted") {
		t.Fatalf("the agent was told %q", told)
	}
	if r.batch(); len(r.asked()) != 1 {
		t.Fatalf("a deleted note was sent again unwritten: %+v", r.asked()[1:])
	}
	r.note("deploy.md", "ours, still needed")
	r.batch()
	if h, handed := r.asked()[1].Handed["deploy.md"]; !handed || h != (memoryHanded{Merged: true}) {
		t.Fatalf("the note written again was sent as %+v (%t)", h, handed)
	}
}

// A SUB-AGENT'S BATCH SAVES AND IS TOLD NOTHING, nor is one whose input does not read,
// which may be a sub-agent's; the main agent's next is.
//
// Mutations, each red: tell whoever's batch it is; save nothing for a sub-agent.
func TestASubAgentIsHandedNoText(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "abcdef0123", "theirs")
	r.begin()
	r.note("deploy.md", "ours")
	config, _ := json.Marshal(r.m.c)
	file := filepath.Join(t.TempDir(), "config.json")
	r.file(file, string(config))
	hook := func(stdin string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := runClaudeMemory(t.Context(), flags{config: file, event: "PostToolBatch"}, strings.NewReader(stdin), &out,
			&errs, nil); code != exitDone || (errs.Len() != 0) != (out.Len() != 0) {
			t.Fatalf("the hook exited %d: %s", code, errs.String())
		}
		return out.String()
	}
	for _, stdin := range []string{`{"agent_id":"sub"}`, `{"agent_id":`} {
		if told := hook(stdin); told != "" || len(r.asked()) != 1 {
			t.Fatalf("on %s the agent was told %q after %d saves", stdin, told, len(r.asked()))
		}
	}
	if told := hook(`{}`); !strings.Contains(told, "theirs") {
		t.Errorf("the main agent was told %q", told)
	}
}

// AN EARLIER RUN'S TEXT the launch wrote is handed at the first batch, and its file's
// removal says it is merged.
func TestAnEarlierRunsTextIsHandedAtTheFirstBatch(t *testing.T) {
	r := newMemoryRig(t)
	file := filepath.Join(r.m.c.Merge, "1-deploy.md")
	r.file(file, "left behind")
	open, _ := json.Marshal([]memoryText{{Path: "deploy.md", Digest: "abcdef0123", File: file, Kept: true}})
	r.file(filepath.Join(r.m.c.State, "open.json"), string(open))
	r.begin()
	if told := r.batch(); !strings.Contains(told, "earlier run") || !strings.Contains(told, "left behind") ||
		!strings.Contains(told, "another run deleted the note") { // which the launch laid no file of
		t.Fatalf("the agent was told %q", told)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	r.batch()
	if len(r.asked()) != 1 || !slices.Equal(r.asked()[0].Past, []memoryPast{{Path: "deploy.md", Digest: "abcdef0123"}}) {
		t.Fatalf("the merge was sent as %+v", r.asked())
	}
}

// AN ENGINE SLOW TIME AFTER TIME IS WAITED FOR NO LONGER: the files are still handed
// to it, once each.
func TestASlowEngineStopsBeingWaitedFor(t *testing.T) {
	r := newMemoryRig(t)
	r.hold = make(chan struct{})
	defer close(r.hold)
	r.m.wait, r.m.short = 100*time.Millisecond, 100*time.Millisecond
	r.begin()
	fire := func() error {
		r.at = r.at.Add(time.Hour)
		_, err := r.m.fire(context.WithoutCancel(t.Context()), "PostToolBatch", true)
		return err
	}
	r.note("a.md", "a")
	for range memorySlow {
		if err := fire(); err == nil {
			t.Fatal("a late answer was read as one")
		}
	}
	r.m.wait = time.Hour // which no firing waits any more
	if err := fire(); err != nil {
		t.Fatalf("a save nobody waits for failed: %v", err)
	}
	if err := fire(); err != nil || r.state().Slow != memorySlow {
		t.Fatalf("after it: %v, state %+v", err, r.state())
	}
	if n := len(r.state().Files); n != 1 {
		t.Errorf("the state holds %d files sent, want the one", n)
	}
}

// A FILE LEFT FOR THE NEXT SAVE is sent with it, and one too large to save while the
// run works never is.
func TestAFileWithoutRoomWaits(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = func(in memorySave) memorySaved {
		if len(in.Files) > 1 {
			return memorySaved{Later: []string{"b.md"}}
		}
		return memorySaved{}
	}
	r.begin()
	r.note("a.md", "a")
	r.note("b.md", "b")
	r.note("huge.md", strings.Repeat("x", memoryFileBytes+1))
	r.batch()
	r.batch()
	r.batch()
	if len(r.asked()) != 2 || !slices.Equal(paths(r.asked()[0]), []string{"a.md", "b.md"}) ||
		!slices.Equal(paths(r.asked()[1]), []string{"b.md"}) {
		t.Errorf("the saves were %v", r.asked())
	}
}

// A DIRECTORY THE RUN MADE A LINK IS NEVER READ AS EMPTY, which would remove every
// note; and one that is a link as the run begins has its script start no hook, which
// would find no look to compare with.
//
// Mutations, each red: read a link's directory; begin all the same.
func TestALinkedMemoryDirectoryIsNotEmpty(t *testing.T) {
	r := newMemoryRig(t)
	r.note("a.md", "a")
	r.begin()
	if err := os.Rename(r.dir, r.dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.dir+"-moved", r.dir); err != nil {
		t.Fatal(err)
	}
	r.at = r.at.Add(time.Hour)
	if _, err := r.m.fire(t.Context(), "PostToolBatch", true); err == nil || len(r.asked()) != 0 {
		t.Errorf("a linked directory was saved: %v, %+v", err, r.asked())
	}
	config, _ := json.Marshal(r.m.c)
	file := filepath.Join(t.TempDir(), "config.json")
	r.file(file, string(config))
	var errs bytes.Buffer
	if code := runClaudeMemory(t.Context(), flags{config: file, left: true}, strings.NewReader(""), &errs, &errs,
		nil); code != exitError {
		t.Errorf("the look before the run exited %d (%s), want a failure its script reads", code, errs.String())
	}
}

// A NOTE A RUN PUT BEHIND A LINK IS NOT REMOVED, itself or with its directory: no save
// says so, and one that sends the index says the note is there, so its line stays. One
// removed beside them waits, its line kept: what it said may have moved behind the link.
//
// Mutations, each red: take what the look passes over for gone; leave it out of what
// is there.
func TestANoteBehindALinkIsNotRemoved(t *testing.T) {
	r := newMemoryRig(t)
	for _, name := range []string{"a.md", "team/b.md", "gone.md"} {
		r.note(name, name)
	}
	r.note("MEMORY.md", "- [A](a.md)\n- [B](team/b.md)\n")
	r.begin()
	away := t.TempDir()
	for _, name := range []string{"a.md", "team"} {
		at := filepath.Join(r.dir, name)
		if err := os.Rename(at, filepath.Join(away, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(away, name), at); err != nil {
			t.Fatal(err)
		}
	}
	r.batch()
	if len(r.asked()) != 0 {
		t.Fatalf("notes behind a link were saved: %+v", r.asked())
	}
	if err := os.Remove(filepath.Join(r.dir, "gone.md")); err != nil {
		t.Fatal(err)
	}
	r.note("MEMORY.md", "")
	r.batch()
	if len(r.asked()) != 1 || !slices.Equal(paths(r.asked()[0]), []string{"MEMORY.md"}) ||
		!slices.Equal(r.asked()[0].There, []string{"a.md", "gone.md", "team", "team/b.md"}) {
		t.Errorf("the save was %+v; want the index alone, and every note said to be there", r.asked())
	}
}

// A MERGE IN A NOTE BEHIND A LINKED DIRECTORY WAITS FOR THE RUN'S END: no save reads
// through the link, as no take does.
//
// Mutation, red: send a merged note wherever it lies.
func TestAMergeBehindALinkWaits(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("team/b.md", "abcdef0123", "theirs")
	r.begin()
	r.note("team/b.md", "mine")
	r.batch()
	text := r.state().Texts[0].File
	if text == "" {
		t.Fatal("the agent was told of no text")
	}
	away := filepath.Join(t.TempDir(), "team")
	if err := errors.Join(os.Rename(filepath.Join(r.dir, "team"), away), os.Symlink(away, filepath.Join(r.dir, "team")),
		os.Remove(text)); err != nil {
		t.Fatal(err)
	}
	r.batch()
	if len(r.asked()) != 1 {
		t.Errorf("a merge behind a link was saved: %+v", r.asked()[1:])
	}
}

// THE HOOK ANSWERS IN ITS HARNESS'S SHAPE, and fails no step whatever happens.
func TestTheMemoryHookAnswersItsHarness(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("deploy.md", "abcdef0123", "theirs")
	config := filepath.Join(r.m.c.State, "config.json")
	raw, _ := json.Marshal(r.m.c)
	r.file(config, string(raw))
	args := []string{"-adapter", "claude-memory", "-config", config}
	fire := func(stdin string, more ...string) (int, string, string) {
		var out, errs bytes.Buffer
		code, once := runOnce(t.Context(), append(slices.Clone(args), more...), os.Getenv, strings.NewReader(stdin),
			&out, &errs)
		if !once {
			t.Fatal("claude-memory is no one-shot adapter")
		}
		return code, out.String(), errs.String()
	}
	if code, _, errs := fire(`{}`, "-event", claudeFinishEvent); code != exitDone || errs == "" {
		t.Errorf("a firing with no look before it = %d, %q", code, errs)
	}
	if code, _, errs := fire("", "-left"); code != exitDone || errs != "" {
		t.Fatalf("the look before the run = %d, %q", code, errs)
	}
	r.note("deploy.md", "ours")
	code, out, errs := fire(`{"hook_event_name":"Stop"}`, "-event", claudeFinishEvent)
	var answer struct {
		Out struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil || code != exitDone || !claudeOwnHook(out, errs) ||
		answer.Out.Event != claudeFinishEvent || !strings.Contains(answer.Out.Context, "theirs") {
		t.Errorf("the hook = %d, %q, %q (%v)", code, out, errs, err)
	}
}

// AN INDEX IN TWO FILES IS SAVED WHOLE OR NOT AT ALL: a save of one half alone would
// say the other is gone. So a change to either sends both, one waiting has both wait,
// and one past a save's room holds the other back.
//
// Mutations, each red: send the half that changed alone; call the rest saved where the
// index waits; send one half beside one with no room.
func TestAnIndexInTwoFilesIsSavedWhole(t *testing.T) {
	t.Parallel()
	r := newMemoryRig(t)
	r.note(memoryIndexName, "- [A](a.md)\n")
	r.note(memoryIndexMore, "- [B](b.md)\n")
	r.begin()
	last := func(when string, want ...string) {
		t.Helper()
		saves := len(r.asked())
		r.batch()
		if len(r.asked()) != saves+1 {
			t.Fatalf("%s: %d saves, want one", when, len(r.asked())-saves)
		}
		if got := paths(r.asked()[saves]); !slices.Equal(got, want) {
			t.Errorf("%s: the save held %v, want %v", when, got, want)
		}
	}
	r.answer = func(memorySave) memorySaved { return memorySaved{Later: []string{memoryIndexName}} }
	r.note(memoryIndexMore, "- [B](b.md)\n- [C](c.md)\n")
	last("the second changed", memoryIndexMore, memoryIndexName)
	if there := r.asked()[len(r.asked())-1].There; len(there) != 0 {
		t.Errorf("a directory of no notes is said to hold %v", there)
	}
	r.answer = nil
	last("the index waited", memoryIndexMore, memoryIndexName)
	r.note(memoryIndexMore, strings.Repeat("x", memoryFileBytes+1))
	r.note(memoryIndexName, "- [A](a.md)\n- [D](d.md)\n")
	r.note("d.md", "d")
	last("the second has no room", "d.md")
	if err := os.Remove(filepath.Join(r.dir, memoryIndexMore)); err != nil {
		t.Fatal(err)
	}
	last("the second is gone", memoryIndexMore, memoryIndexName)
	end := r.asked()[len(r.asked())-1]
	if f := end.Files; !f[0].Removed || f[1].Removed || !slices.Equal(end.There, []string{"d.md"}) {
		t.Errorf("the index was saved as %+v beside %v", f, end.There)
	}
	// ROOM FOR ONE HALF ALONE is room for neither, and both go with the next.
	third := strings.Repeat("x", memorySaveBytes/3)
	for _, name := range []string{"e.md", "f.md", "g.md"} {
		r.note(name, third)
	}
	r.note(memoryIndexMore, "\n")
	r.note(memoryIndexName, "- [A](a.md)\n- [E](e.md)\n")
	last("one half has room", "e.md", "f.md", "g.md")
	last("the next save", memoryIndexMore, memoryIndexName)
}

// A SAVE LETS GO OF ITS LOCK AS IT ENDS, though a copy of the lock's descriptor lives on, as
// a child forked meanwhile holds one until it execs: the next batch saves what it saw.
//
// Mutation: close the lock without unlocking it and the second note is never sent.
func TestASaveLetsGoOfItsLockAsItEnds(t *testing.T) {
	t.Parallel()
	r := newMemoryRig(t)
	r.begin()
	copied := -1
	r.answer = func(memorySave) memorySaved {
		if copied < 0 {
			var err error
			if copied, err = copyOf(filepath.Join(r.m.c.State, "lock")); err != nil {
				t.Errorf("a copy of the lock's descriptor: %v", err)
			}
		}
		return memorySaved{}
	}
	t.Cleanup(func() { _ = syscall.Close(copied) })
	r.note("a.md", "a")
	r.batch()
	r.note("b.md", "b")
	r.batch()
	if saves := r.asked(); len(saves) != 2 || !slices.Equal(paths(saves[1]), []string{"b.md"}) {
		t.Errorf("%d saves of two notes, the last of %v", len(saves), paths(saves[len(saves)-1]))
	}
}

// copyOf copies this process's descriptor of the file open at p, as a fork does.
func copyOf(p string) (int, error) {
	var want, at syscall.Stat_t
	if err := syscall.Stat(p, &want); err != nil {
		return -1, err
	}
	for fd := 3; fd < 1<<16; fd++ {
		if syscall.Fstat(fd, &at) == nil && at.Dev == want.Dev && at.Ino == want.Ino {
			copied, err := syscall.Dup(fd)
			if err == nil {
				syscall.CloseOnExec(copied)
			}
			return copied, err
		}
	}
	return -1, errors.New("nothing here has it open")
}

// WHAT A NOTE HOLDS SINCE A SAVE THAT ANOTHER NOTE WAITED AT IS NAMED ONCE NONE DOES, though
// no note changed: the text its agent merged, and the run's own drafts that stood against
// it, merged or not. The engine keeps each while a note waits, and the run is asked of none
// again. While another's text stands in that note's place again, nothing of it is named.
//
// Mutations, each red: forget the text once merged; forget the drafts, of a text merged or
// of one written over; name them while the note still waits, or where another's stands;
// name them again at every save after; name them only with a note that changed; leave none
// for the run's end to name again; have it name one refused since.
func TestWhatANoteHoldsIsNamedOnceNoNoteWaits(t *testing.T) {
	theirs, ours := memoryPast{Path: "a.md", Digest: "abcdef0123"}, memoryPast{Path: "a.md", Digest: "of ours"}
	for name, tc := range map[string]struct {
		merges, again bool
		want          []memoryPast
	}{
		"merged": {merges: true, want: []memoryPast{theirs, ours}}, "written over": {want: []memoryPast{ours}},
		"another's stands again": {merges: true, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMemoryRig(t)
			r.begin()
			stands := "abcdef0123"
			r.answer = func(in memorySave) memorySaved {
				if stands == "" || !slices.Contains(paths(in), "a.md") {
					return memorySaved{}
				}
				return memorySaved{Standing: []memoryStanding{{Path: "a.md", Wrote: "of ours", Stored: stands, Content: "theirs"}}}
			}
			save := func(note, says string) memorySave {
				t.Helper()
				if says == "" {
					if err := os.Remove(filepath.Join(r.dir, note)); err != nil {
						t.Fatal(err)
					}
				} else {
					r.note(note, says)
				}
				before := len(r.asked())
				r.batch()
				if len(r.asked()) != before+1 {
					t.Fatalf("with %s written the helper sent %d saves, want one", note, len(r.asked())-before)
				}
				return r.asked()[before]
			}
			save("a.md", "ours")
			if tc.merges {
				if err := os.Remove(r.state().Texts[0].File); err != nil {
					t.Fatal(err)
				}
			}
			r.note("b.md", strings.Repeat("b", memoryFileBytes+1))
			stands = ""
			if last := save("a.md", "ours, and theirs"); !last.Waits || last.Handed["a.md"].Merged != tc.merges ||
				len(last.Past) != 0 { // nor the run's own draft: its words may have moved into the one that waits
				t.Fatalf("the note went as %+v", last)
			}
			if tc.again {
				stands = "fedcba9876"
				save("a.md", "ours, and theirs, and more")
			}
			if last := save("c.md", "another"); !last.Waits || len(last.Past) != 0 {
				t.Fatalf("while a note waits a save says %+v is over", last.Past)
			}
			var last memorySave
			if tc.again { // nothing is there to say, so a note goes with it
				if err := os.Remove(filepath.Join(r.dir, "b.md")); err != nil {
					t.Fatal(err)
				}
				last = save("c.md", "another, more")
			} else {
				last = save("b.md", "") // never saved, so nothing of it is sent
			}
			slices.SortFunc(last.Past, func(a, b memoryPast) int { return strings.Compare(a.Digest, b.Digest) })
			if last.Waits || !slices.Equal(last.Past, tc.want) {
				t.Errorf("once no note waits the save says %+v is over, want %+v", last.Past, tc.want)
			}
			if last = save("c.md", "another, longer"); len(last.Past) != 0 {
				t.Errorf("the save after says %+v is over again", last.Past)
			}
			var kept []memoryPast
			for _, over := range r.state().Over {
				if over.Said == tc.again {
					t.Errorf("the run's end is to say %+v, said by a save: %t", over, over.Said)
				}
				kept = append(kept, over.memoryPast)
			}
			slices.SortFunc(kept, func(a, b memoryPast) int { return strings.Compare(a.Digest, b.Digest) })
			want := tc.want
			if tc.again { // its own is refused anew, and the run's end is not to say it is over
				want = []memoryPast{theirs}
			}
			if !slices.Equal(kept, want) {
				t.Errorf("the run's end is to say %+v is over, want %+v", kept, want)
			}
		})
	}
}

// A KEPT TEXT IS OVER NO SOONER THAN THE NOTE IT WENT INTO IS SAVED: not while the note is
// too large to save or behind a link, again with a note that waits, and never by a save
// after one whose answer nobody saw or that another's text stands against: the run's
// end says those.
//
// Mutations, each red: say it whatever became of the note; forget it once said; say it
// again after an answer that never came; say it again beside a text that stands.
func TestAMergeIsOverWithItsNote(t *testing.T) {
	const digest = "abcdef0123"
	rig := func(t *testing.T) (r *memoryRig, merge func()) {
		t.Helper()
		r = newMemoryRig(t)
		file := filepath.Join(r.m.c.Merge, "1-b.md")
		r.file(file, "left behind")
		open, _ := json.Marshal([]memoryText{{Path: "team/b.md", Digest: digest, File: file, Kept: true}})
		r.file(filepath.Join(r.m.c.State, "open.json"), string(open))
		r.note("team/b.md", "launched")
		r.begin()
		r.batch()
		return r, func() {
			t.Helper()
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}
	}
	// said is what each save says is over, by how many texts, and texts how many are left.
	check := func(t *testing.T, r *memoryRig, said []int, texts int) {
		t.Helper()
		var got []int
		for _, save := range r.asked() {
			got = append(got, len(save.Past))
		}
		if !slices.Equal(got, said) || len(r.state().Texts) != texts {
			t.Errorf("the saves say %v texts are over and %+v are left; want %v and %d", got, r.state().Texts, said, texts)
		}
	}
	t.Run("saved", func(t *testing.T) {
		r, merge := rig(t)
		r.note("team/b.md", "both")
		merge()
		r.batch()
		r.batch()
		check(t, r, []int{1}, 0)
	})
	t.Run("too large", func(t *testing.T) {
		r, merge := rig(t)
		r.note("team/b.md", strings.Repeat("x", memoryFileBytes+1))
		r.note("a.md", "another")
		merge()
		r.batch()
		r.batch()
		check(t, r, []int{0}, 1)
	})
	t.Run("another is too large", func(t *testing.T) {
		r, merge := rig(t)
		r.note("team/b.md", "both")
		r.note("a.md", strings.Repeat("x", memoryFileBytes+1))
		merge()
		r.batch()
		r.note("a.md", "short")
		r.batch()
		check(t, r, []int{0, 1}, 0)
	})
	t.Run("behind a link", func(t *testing.T) {
		r, merge := rig(t)
		away := filepath.Join(t.TempDir(), "team")
		if err := errors.Join(os.Rename(filepath.Join(r.dir, "team"), away),
			os.Symlink(away, filepath.Join(r.dir, "team"))); err != nil {
			t.Fatal(err)
		}
		merge()
		r.batch()
		check(t, r, nil, 1)
	})
	t.Run("the note waits", func(t *testing.T) {
		r, merge := rig(t)
		r.answer = func(memorySave) memorySaved {
			if len(r.asked()) == 1 {
				return memorySaved{Later: []string{"team/b.md"}}
			}
			return memorySaved{}
		}
		r.note("team/b.md", "both")
		merge()
		r.batch()
		r.batch()
		check(t, r, []int{1, 1}, 0)
	})
	t.Run("another stood before", func(t *testing.T) {
		r, merge := rig(t)
		r.answer = func(in memorySave) memorySaved {
			return memorySaved{Standing: []memoryStanding{{Path: "team/b.md", Wrote: digest, Stored: "fedcba9876", Content: "theirs"}}}
		}
		r.note("team/b.md", "left behind")
		r.batch()
		merge()
		r.note("a.md", "another")
		r.batch()
		check(t, r, []int{0, 0}, 2)
	})
	t.Run("another stands", func(t *testing.T) {
		r, merge := rig(t)
		r.answer = standsOnce("team/b.md", "0123456789", "theirs")
		r.note("team/b.md", "both")
		merge()
		r.batch()
		r.batch()
		check(t, r, []int{1}, 2)
	})
	t.Run("no answer", func(t *testing.T) {
		r, merge := rig(t)
		r.hold = make(chan struct{})
		defer close(r.hold)
		r.m.wait, r.m.short = 100*time.Millisecond, 100*time.Millisecond
		r.note("team/b.md", "both")
		merge()
		for range memorySlow + 2 {
			r.at = r.at.Add(time.Hour)
			_, _ = r.m.fire(t.Context(), "PostToolBatch", true)
		}
		check(t, r, []int{1, 1, 1, 1}, 1)
	})
}

// A PERSON'S DELETE IS SAID TO BE KNOWN ONLY BY A NOTE WRITTEN SINCE THE AGENT WAS TOLD, the
// new note that stands there read and its file gone: the engine then takes the run's
// text in that one's place. A note as it was, or written with the file still there, or
// before the agent was told, says nothing of it.
//
// Mutations, each red: say it once told; say it of a note as it was; say it with the
// file there; say the note's earlier text is over.
func TestAPersonsDeleteIsKnownOnceTheNoteIsWrittenAgain(t *testing.T) {
	for _, stored := range []string{"", "abcdef0123"} {
		t.Run("stored "+stored, func(t *testing.T) {
			r := newMemoryRig(t)
			stands := memorySaved{Standing: []memoryStanding{{Path: "a.md", Wrote: "mine", Stored: stored,
				Content: "another's new note", Deleted: 7}}}
			r.answer = func(in memorySave) memorySaved {
				if in.Deleted["a.md"] != 7 {
					return stands
				}
				return memorySaved{}
			}
			r.begin()
			r.note("a.md", "ours")
			r.at = r.at.Add(time.Hour)
			if told, err := r.m.fire(t.Context(), "PostToolBatch", false); err != nil || told != "" {
				t.Fatalf("a sub-agent was told %q (%v)", told, err)
			}
			r.note("a.md", "ours, written on")
			told := r.batch()
			if !strings.Contains(told, "A person deleted your note `a.md`") ||
				strings.Contains(told, "another's new note") != (stored != "") {
				t.Fatalf("the agent was told %q", told)
			}
			silent := func(when string) {
				t.Helper()
				r.batch()
				for _, in := range r.asked() {
					if _, handed := in.Handed["a.md"]; handed || len(in.Deleted) != 0 || len(in.Past) != 0 {
						t.Fatalf("%s a save says %+v", when, in)
					}
				}
			}
			silent("the note as it was,")
			if stored != "" {
				r.note("a.md", "another's new note")
				silent("the text's file there,")
				if err := os.Remove(r.state().Texts[0].File); err != nil {
					t.Fatal(err)
				}
			} else {
				r.note("a.md", "written again")
			}
			r.batch()
			in := r.asked()[len(r.asked())-1]
			if in.Deleted["a.md"] != 7 || in.Handed["a.md"] != (memoryHanded{Digest: stored, Merged: true}) || len(in.Past) != 0 {
				t.Errorf("the note written by an agent that knows was sent as %+v", in)
			}
			if left := r.state().Texts; len(left) != 0 {
				t.Errorf("a delete the agent knows of is still open: %+v", left)
			}
		})
	}
}

// AN AGENT THAT ONLY REMOVED THE NEW TEXT'S FILE KNOWS OF THE DELETE AND WROTE NOTHING: its
// note is as it was, so nothing is said of it, nor sent again.
func TestARemovedFileAloneSaysNothingOfADelete(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = func(memorySave) memorySaved {
		return memorySaved{Standing: []memoryStanding{{Path: "a.md", Wrote: "mine", Stored: "abcdef0123",
			Content: "another's", Deleted: 7}}}
	}
	r.begin()
	r.note("a.md", "ours")
	r.batch()
	if err := os.Remove(r.state().Texts[0].File); err != nil {
		t.Fatal(err)
	}
	r.batch()
	if len(r.asked()) != 1 {
		t.Errorf("the note was sent again as %+v", r.asked()[1:])
	}
}

// NO REMOVAL IS SAVED WHILE A CHANGED NOTE WAITS, since what it said may have moved into
// that one; its line stays meanwhile. Nor is a kept text of a note that was gone called
// merged, which may have gone into any note, whether the helper leaves one or the engine
// does.
//
// Mutations, each red: remove beside a note too large; leave the removal out of what is
// there; say the text is over; drop it with an answer that leaves a note.
func TestARemovalWaitsForEveryChangedNote(t *testing.T) {
	r := newMemoryRig(t)
	file := filepath.Join(r.m.c.Merge, "1-gone.md")
	r.file(file, "left behind")
	open, _ := json.Marshal([]memoryText{{Path: "gone.md", Digest: "abcdef0123", File: file, Kept: true}})
	r.file(filepath.Join(r.m.c.State, "open.json"), string(open))
	r.note("a.md", "moves")
	r.note("MEMORY.md", "- [A](a.md)\n")
	r.begin()
	r.batch()
	if err := errors.Join(os.Remove(file), os.Remove(filepath.Join(r.dir, "a.md"))); err != nil {
		t.Fatal(err)
	}
	r.note("other.md", "moves, left behind "+strings.Repeat("x", memoryFileBytes))
	r.note("MEMORY.md", "- [Other](other.md)\n")
	r.batch()
	last := func() memorySave { return r.asked()[len(r.asked())-1] }
	if in := last(); len(r.asked()) != 1 || !slices.Equal(paths(in), []string{"MEMORY.md"}) || len(in.Past) != 0 ||
		!slices.Equal(in.There, []string{"a.md", "other.md"}) {
		t.Fatalf("beside a note too large the saves were %+v; want the index alone, a.md said to be there", r.asked())
	}
	r.answer = func(memorySave) memorySaved { return memorySaved{Later: []string{"a.md", "other.md"}} }
	r.note("other.md", "moves, left behind")
	r.batch()
	if in := last(); !slices.Equal(paths(in), []string{"other.md", "a.md", "MEMORY.md"}) || len(in.Past) != 1 {
		t.Fatalf("once it is small the save was %+v; want the note, then the removal, then the index", in)
	}
	r.answer = nil
	r.batch()
	if in := last(); len(r.asked()) != 3 || !slices.Contains(paths(in), "a.md") || len(in.Past) != 1 {
		t.Fatalf("after an answer that left the note the save was %+v; want it all again", in)
	}
	if r.batch(); len(r.asked()) != 3 || len(r.state().Texts) != 0 {
		t.Errorf("saved, there was more to send: %+v, %+v", r.asked()[3:], r.state().Texts)
	}
}

// THE INDEX GOES WITH EACH NOTE, changed or not, or a note the set lost with its line
// comes back without it. A text of the index the agent has not merged is not said to be
// handed with an index that did not change: the engine would put that one in its place.
//
// Mutations, each red: send a note alone; send the index beside a removal; hand the
// index's text with the index as it was.
func TestTheIndexGoesWithEachNote(t *testing.T) {
	r := newMemoryRig(t)
	r.note("a.md", "a")
	r.note("b.md", "b")
	r.note("MEMORY.md", "- [A](a.md)\n- [B](b.md)\n")
	r.begin()
	r.answer = func(memorySave) memorySaved {
		return memorySaved{Standing: []memoryStanding{{Path: "MEMORY.md", Wrote: "mine", Stored: "abcdef0123",
			Content: "- [C](c.md)\n", Lines: true}}}
	}
	r.note("a.md", "a, more")
	r.batch()
	r.note("a.md", "a, and more")
	r.batch()
	for i, in := range r.asked() {
		if !slices.Equal(paths(in), []string{"a.md", "MEMORY.md"}) || len(in.Handed) != 0 {
			t.Errorf("save %d was %+v; want the index with the note, and nothing handed", i, in)
		}
	}
	if err := os.Remove(filepath.Join(r.dir, "b.md")); err != nil {
		t.Fatal(err)
	}
	if r.batch(); !slices.Equal(paths(r.asked()[2]), []string{"b.md"}) {
		t.Errorf("a removal was sent as %v; want it alone", paths(r.asked()[2]))
	}
	r.note("MEMORY.md", "- [A](a.md)\n- [D](d.md)\n")
	if r.batch(); r.asked()[3].Handed["MEMORY.md"].Digest != "abcdef0123" {
		t.Errorf("the changed index was sent as %+v; want the text it was handed", r.asked()[3])
	}
}

// A RUN WITH A ROUND CAP IS HANDED NOTHING AT ITS FINISH, whose merge could take its last
// round; at any batch it is.
//
// Mutations, each red: hand it at the finish; hand a capped run nothing at all; call the
// text told.
func TestACappedRunIsHandedNothingAtItsFinish(t *testing.T) {
	for _, capped := range []bool{true, false} {
		r := newMemoryRig(t)
		r.m.c.Capped = capped
		r.answer = standsOnce("a.md", "abcdef0123", "theirs")
		r.begin()
		r.note("a.md", "ours")
		told, err := r.m.fire(t.Context(), claudeFinishEvent, true)
		if err != nil || (told == "") != capped || r.state().Texts[0].Told == capped {
			t.Errorf("capped %t, the finish told %q (%v), and says it did: %t", capped, told, err, r.state().Texts[0].Told)
		}
		if told = r.batch(); (told == "") == capped {
			t.Errorf("capped %t, the next batch told %q", capped, told)
		}
	}
}

// A MERGE DIRECTORY THAT DOES NOT LIST SAYS NOTHING WAS MERGED.
//
// Mutation: ask of each file alone.
func TestAnUnreadableMergeDirectorySaysNothingWasMerged(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = standsOnce("a.md", "abcdef0123", "theirs")
	r.begin()
	r.note("a.md", "ours")
	r.batch()
	if err := os.RemoveAll(r.m.c.Merge); err != nil {
		t.Fatal(err)
	}
	r.batch()
	r.file(r.m.c.Merge, "a file in its place")
	r.batch()
	if len(r.asked()) != 1 {
		t.Errorf("with its texts' directory gone the run said %+v", r.asked()[1:])
	}
}

// A SAVE ANSWERED TOO SOON COUNTS FOR NOTHING: its files go again after the usual pause,
// which grows by none.
//
// Mutations, each red: take the files for saved; count the save; wait as for a node that
// saves nothing.
func TestASaveAnsweredTooSoonIsSentAgain(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = func(memorySave) memorySaved { return memorySaved{Soon: len(r.asked()) == 1} }
	r.begin()
	r.note("a.md", "a")
	r.batch()
	if s := r.state(); s.Saves != 0 || !s.Next.Equal(r.at.Add(memoryPause+memoryPauseEach)) {
		t.Errorf("a save too soon left %d saves and the next at %s, asked at %s", s.Saves, s.Next, r.at)
	}
	r.batch()
	if r.batch(); len(r.asked()) != 2 || !slices.Equal(paths(r.asked()[1]), []string{"a.md"}) {
		t.Errorf("the saves were %+v; want the note twice", r.asked())
	}
}

// WHERE THE TEXT A NOTE WOULD REPLACE HAS NO ROOM ASIDE, THE AGENT IS TOLD WHY its note is
// not saved, once.
//
// Mutations, each red: say nothing of it; say it at every save.
func TestTheAgentIsToldThatATextHasNoRoomAside(t *testing.T) {
	r := newMemoryRig(t)
	r.answer = func(in memorySave) memorySaved {
		return memorySaved{Standing: []memoryStanding{{Path: "a.md", Wrote: "mine", Stored: "abcdef0123", Content: "theirs",
			NoRoom: len(in.Handed) > 0}}}
	}
	r.begin()
	said := 0
	for i := range 4 {
		r.note("a.md", strings.Repeat("ours ", i+1))
		if strings.Contains(r.batch(), "there is no room to keep that aside") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the agent was told of the room %d times, want once", said)
	}
}

// NOTHING IS REMOVED OR SAID TO BE MERGED WHILE A NOTE THE ENGINE KEEPS NOWHERE IS IN THE
// BOX: what the one or the text said may have moved there. Once that note is saved, or
// gone too, both go.
//
// Mutations, each red: count it as saved; hold the removal once it is saved; hold it
// with the note gone; say the text is merged all the same.
func TestARemovalWaitsForANoteKeptNowhere(t *testing.T) {
	for _, gone := range []bool{false, true} {
		r := newMemoryRig(t)
		file := filepath.Join(r.m.c.Merge, "1-a.md")
		r.file(file, "left behind")
		open, _ := json.Marshal([]memoryText{{Path: "kept.md", Digest: "abcdef0123", File: file, Kept: true}})
		r.file(filepath.Join(r.m.c.State, "open.json"), string(open))
		r.note("a.md", "moves")
		r.note("kept.md", "stands")
		r.begin()
		r.answer = func(in memorySave) memorySaved {
			if slices.Contains(paths(in), "b.md") && in.Deleted["b.md"] == 0 && !in.Files[0].Removed {
				return memorySaved{Standing: []memoryStanding{{Path: "b.md", Wrote: "mine", Deleted: 7, Unkept: true}}}
			}
			return memorySaved{}
		}
		r.note("b.md", "moves here")
		r.batch()
		if err := errors.Join(os.Remove(file), os.Remove(filepath.Join(r.dir, "a.md"))); err != nil {
			t.Fatal(err)
		}
		if r.batch(); len(r.asked()) != 1 {
			t.Fatalf("with its text kept nowhere the note was removed: %+v", r.asked()[1:])
		}
		want := [][]string{{"b.md"}, {"a.md"}}
		if gone {
			if err := os.Remove(filepath.Join(r.dir, "b.md")); err != nil {
				t.Fatal(err)
			}
			want = [][]string{{"a.md", "b.md"}}
		} else {
			r.note("b.md", "asked for again")
		}
		for i, save := range want {
			if r.batch(); len(r.asked()) != i+2 || !slices.Equal(paths(r.asked()[i+1]), save) {
				t.Fatalf("with that note gone: %t the saves were %+v; want %v", gone, r.asked()[1:], want)
			}
			if says := len(r.asked()[i+1].Past) == 1; says != (i == len(want)-1) {
				t.Errorf("with that note gone: %t save %d says the text is merged: %t", gone, i, says)
			}
		}
		if gone {
			continue
		}
		r.note("b.md", "and on")
		if r.batch(); r.asked()[3].Deleted["b.md"] != 7 {
			t.Errorf("a later save says of the delete %v; want it said again", r.asked()[3].Deleted)
		}
	}
}

// EVERY SAVE SAYS THAT A NOTE WAITS, one kept nowhere before or too large to send, so the
// engine keeps each earlier text of the run's beside the set; the save that says the note
// holds them names them all, whichever text of another's each stood against.
//
// Mutations, each red: say nothing of a note that waits; say it of one kept nowhere, or
// too large, alone; name the newest text alone; forget the earlier ones with another text.
func TestAnEarlierDraftIsNamedOnceItIsMerged(t *testing.T) {
	for _, large := range []bool{false, true} {
		r := newMemoryRig(t)
		r.begin()
		r.answer = func(in memorySave) memorySaved {
			var out memorySaved
			for _, f := range in.Files {
				switch {
				case !large && f.Path == "b.md" && in.Deleted["b.md"] == 0:
					out.Standing = append(out.Standing, memoryStanding{Path: "b.md", Wrote: "lost", Deleted: 7, Unkept: true})
				case f.Path == "a.md" && !in.Handed["a.md"].Merged:
					// Another run writes on it before the third.
					stored := "abcdef0123"
					if f.Content == "three" {
						stored = "fedcba9876"
					}
					out.Standing = append(out.Standing, memoryStanding{Path: "a.md", Wrote: "of " + f.Content, Stored: stored,
						Content: "theirs"})
				}
			}
			return out
		}
		waits := func(want bool) memorySave {
			t.Helper()
			r.batch()
			last := r.asked()[len(r.asked())-1]
			if last.Waits != want {
				t.Fatalf("large %t: the save %+v says a note waits: %t, want %t", large, paths(last), last.Waits, want)
			}
			return last
		}
		r.note("a.md", "one")
		waits(false)
		if large {
			r.note("b.md", strings.Repeat("b", memoryFileBytes+1))
		} else {
			r.note("b.md", "moves here")
			waits(false) // the engine sees for itself what this one holds
		}
		r.note("a.md", "two")
		waits(true)
		r.note("a.md", "three")
		waits(true)
		r.note("b.md", "asked for again")
		waits(!large) // kept nowhere until this save is answered
		for _, text := range r.state().Texts {
			if text.Path == "a.md" {
				if err := os.Remove(text.File); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.note("a.md", "three, and theirs")
		want := []memoryPast{{Path: "a.md", Digest: "of one"}, {Path: "a.md", Digest: "of two"}, {Path: "a.md", Digest: "of three"}}
		if last := waits(false); !slices.Equal(last.Past, want) {
			t.Errorf("large %t: the merge says the note holds %+v, want %+v", large, last.Past, want)
		}
	}
}

// AN AGENT IS TOLD WHO TOOK THE LINE ITS INDEX LACKS: a person's delete of an entry is not
// another run's edit.
//
// Mutations, each red: call each another run's; call each a person's.
func TestTheAgentIsToldWhoChangedItsIndex(t *testing.T) {
	for at, who := range map[int64]string{0: "Another run of yours changed your index `MEMORY.md`",
		7: "A person deleted an entry of your index `MEMORY.md`"} {
		r := newMemoryRig(t)
		r.answer = func(memorySave) memorySaved {
			return memorySaved{Standing: []memoryStanding{{Path: "MEMORY.md", Wrote: "mine", Stored: "abcdef0123",
				Content: "- [C](c.md)\n", Lines: true, Deleted: at}}}
		}
		r.begin()
		r.note("MEMORY.md", "- [A](a.md)\n")
		if told := r.batch(); !strings.Contains(told, who) {
			t.Errorf("with a person's delete at %d the agent was told %q; want %q", at, told, who)
		}
	}
}
