package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// THE NOTES A HARNESS KEEPS, SAVED WHILE ITS RUN WORKS (-adapter claude-memory): a hook
// after each batch of tool calls and at the run's finish looks at the memory
// directory's files by size and time, sends those that changed to the run's memory
// route, and hands the agent each text that stands in their place, to merge. The
// engine decides what is kept; the run's end takes the directory once more, so a
// firing that saves nothing loses nothing. -left is the look the run's script takes
// before its harness starts, which every later one is compared with.

// memoryConfig is what the adapter reads from -config: Route the file holding the
// memory route, Dir the file whose first line names the memory directory, State the
// directory of the adapter's own state and Merge the one it writes texts to merge in.
type memoryConfig struct {
	Route string `json:"route"`
	Dir   string `json:"dir"`
	State string `json:"state"`
	Merge string `json:"merge"`

	// Capped is a run held to a number of rounds, whose agent is handed nothing at its
	// finish: a merge could take the last of them, and the text waits for the next run.
	Capped bool `json:"capped"`
}

// The bounds of a firing. The PAUSE grows with the saves already made, so a run that
// writes all day makes about 240 records and one that rarely writes waits seconds; a
// finish always saves.
const (
	memoryPause     = 15 * time.Second
	memoryPauseEach = 1500 * time.Millisecond

	// memoryDeclined is the pause after an answer that nothing is saved here: the
	// box's node may change, a run's end will not.
	memoryDeclined = 5 * time.Minute

	// memoryAnswerWait is how long a firing waits for its answer, half its hook's limit,
	// and memorySlow how many in a row may take longer before it waits
	// memoryShort only, enough to hand its files over.
	memoryAnswerWait = 5 * time.Second
	memorySlow       = 3
	memoryShort      = time.Second

	// memoryFileBytes is the largest file saved while the run works, one record's
	// content; memorySaveBytes what one save sends; memoryFiles the most files a
	// look takes, past which the run's end alone keeps them.
	memoryFileBytes = 96 << 10
	memorySaveBytes = 256 << 10
	memoryFiles     = 1000

	// memoryAsks is how often one run is asked to merge one note, and
	// memoryShown the characters of the texts one firing shows, within the 9,000
	// its harness reads of a hook.
	memoryAsks  = 3
	memoryShown = 8000

	// memoryDrafts is how many of its own earlier texts of a note a run says it merged, as
	// many as the engine keeps beside a set.
	memoryDrafts = 32

	memoryAnswerBytes = 8 << 20
)

// memoryIndexName is the index of the notes, sent after every note it may name, and
// memoryIndexMore the file a launch lays beside it with the lines it had no room for.
// ONE INDEX IN TWO FILES: a line may move from one to the other, so a save sends both
// or neither, and one sent alone says the other is gone.
const (
	memoryIndexName = "MEMORY.md"
	memoryIndexMore = "MEMORY-more.md"
)

// memoryIndexOther is the other file of the index p is a part of, "" for a note.
func memoryIndexOther(p string) string {
	switch dir, name := path.Split(p); name {
	case memoryIndexName:
		return dir + memoryIndexMore
	case memoryIndexMore:
		return dir + memoryIndexName
	}
	return ""
}

// memoryFile is one file as a look finds it.
type memoryFile struct {
	Size int64 `json:"size"`
	Time int64 `json:"time"`
	Exec bool  `json:"executable,omitempty"`
}

// memoryText is one text the agent merges into the note at Path: Digest the text's, empty
// for a note removed meanwhile, File where it is written, whose removal ends the merge,
// and Wrote the digest of the note's own text it stood in the place of, Before those of its
// earlier ones, which the engine keeps too while a note of the run's is kept nowhere.
type memoryText struct {
	Path   string   `json:"path"`
	Digest string   `json:"digest,omitempty"`
	File   string   `json:"file,omitempty"`
	Wrote  string   `json:"wrote,omitempty"`
	Before []string `json:"before,omitempty"`
	Told   bool     `json:"told,omitempty"`

	// Kept is a text the engine keeps beside the notes, an earlier run's or one this
	// run's note replaced unmerged. AtEnd is one whose merge the engine may not hold, so
	// the run's end alone says it is over.
	Kept  bool `json:"kept,omitempty"`
	AtEnd bool `json:"at_end,omitempty"`

	// Gone is a note that was not there as the run began, its text an earlier run's. Full
	// is that the note was to replace the text unmerged, with no room to keep it aside.
	Gone bool `json:"gone,omitempty"`
	Full bool `json:"full,omitempty"`

	// Lines is that File holds the lines of an index the run's own lacks, Merged that it
	// lacks none, and ByPerson that a person removed an entry of it.
	Lines    bool `json:"lines,omitempty"`
	Merged   bool `json:"merged,omitempty"`
	ByPerson bool `json:"by_person,omitempty"`

	// Deleted is where in the log a person removed the note, 0 for none: Digest is then
	// what another run has written there since, and Was the note as its agent was told.
	// Knows is that the agent wrote the note after that, the new text's file gone: THE
	// ENGINE TAKES NO OTHER TEXT OF THE NOTE, so nothing less may say so.
	Deleted int64      `json:"deleted,omitempty"`
	Was     memoryFile `json:"was,omitzero"`
	Knows   bool       `json:"knows,omitempty"`
}

// memoryState is what one firing leaves the next.
type memoryState struct {
	Files map[string]memoryFile `json:"files"`
	Texts []memoryText          `json:"texts,omitempty"`
	Asked map[string]int        `json:"asked,omitempty"`

	// Known is each note a person removed that the agent has written since it was told,
	// and where in the log: every later save says so. Unkept is each note as it was sent
	// that the engine keeps nowhere, another's or none in its place: NOTHING IS REMOVED
	// WHILE ONE IS THERE, since what it said may have moved into that one.
	Known  map[string]int64 `json:"known,omitempty"`
	Unkept map[string]bool  `json:"unkept,omitempty"`

	// Over is each text the notes were saved to hold. A save says so once no note waits, and
	// the run's end again: the engine may keep one for a note it alone knows it lost.
	Over []memoryHeld `json:"over,omitempty"`

	Saves int       `json:"saves,omitempty"`
	Slow  int       `json:"slow,omitempty"`
	Next  time.Time `json:"next,omitzero"`
}

// The memory route's request and answer, as internal/api/mcpbridge declares them.
type (
	memorySave struct {
		Files  []memorySent            `json:"files"`
		Handed map[string]memoryHanded `json:"handed,omitempty"`
		Past   []memoryPast            `json:"past,omitempty"`
		There  []string                `json:"there,omitempty"`
		Waits  bool                    `json:"waits,omitempty"`

		Deleted map[string]int64 `json:"deleted,omitempty"`
	}
	memorySent struct {
		Path       string `json:"path"`
		Content    string `json:"content,omitempty"`
		Executable bool   `json:"executable,omitempty"`
		Removed    bool   `json:"removed,omitempty"`
	}
	memoryHanded struct {
		Digest string `json:"digest"`
		Merged bool   `json:"merged,omitempty"`
	}
	memoryPast struct {
		Path   string `json:"path"`
		Digest string `json:"digest"`
	}
	memoryHeld struct {
		memoryPast
		Said bool `json:"said,omitempty"`
	}
	memorySaved struct {
		Standing []memoryStanding `json:"standing"`
		Later    []string         `json:"later"`
		Declined bool             `json:"declined"`
		Soon     bool             `json:"soon"`
	}
	memoryStanding struct {
		Path    string `json:"path"`
		Wrote   string `json:"wrote"`
		Stored  string `json:"stored"`
		Content string `json:"content"`

		Deleted int64 `json:"deleted"`
		Unkept  bool  `json:"unkept"`
		NoRoom  bool  `json:"no_room"`
		Lines   bool  `json:"lines"`
	}
)

// runClaudeMemory is one firing. Exit 0 whatever happened, its trouble on stderr: a
// hook that failed would stop its harness's step.
func runClaudeMemory(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {

	var c memoryConfig
	raw, err := os.ReadFile(f.config)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the memory config: %v\n", err)
		return exitDone
	}
	m := memorySaver{c: c, now: time.Now, wait: memoryAnswerWait, short: memoryShort}
	if f.left {
		if err = m.start(); err != nil {
			fmt.Fprintf(stderr, "notehelper: looking at the notes before the run: %v\n", err)
			return exitError // so its script starts no hook that would find no look
		}
		return exitDone
	}
	// AN INPUT PAST ITS BOUND may be a sub-agent's: its notes are saved, and nobody is
	// handed a text.
	agent, err := hookAgent(stdin)
	told, err := m.fire(ctx, f.event, agent == "" && err == nil)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: saving the run's notes: %v\n", err)
	}
	if told != "" {
		// SAID ON THE RUN'S STREAM TOO, where it names the answer as the run's own
		// ([claudeOwnHook]).
		fmt.Fprintln(stderr, "notehelper: the agent was told of its notes")
		out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": f.event, "additionalContext": told}})
		_, _ = stdout.Write(append(out, '\n'))
	}
	return exitDone
}

// memorySaver is one firing's work.
type memorySaver struct {
	c           memoryConfig
	now         func() time.Time
	wait, short time.Duration
}

func (m memorySaver) statePath() string { return filepath.Join(m.c.State, "state.json") }

// start keeps the look a run begins with, and each text an earlier run left, which
// the launch wrote with its record ("open.json" in the state).
func (m memorySaver) start() error {
	dir, err := m.dir()
	if err != nil {
		return err
	}
	files, _, err := lookAt(dir)
	if err != nil {
		return err
	}
	s := memoryState{Files: files}
	raw, err := os.ReadFile(filepath.Join(m.c.State, "open.json"))
	if err == nil {
		err = json.Unmarshal(raw, &s.Texts)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	for i, t := range s.Texts {
		_, there := files[t.Path]
		s.Texts[i].Gone = !there
	}
	return errors.Join(err, m.keep(s))
}

// dir is the memory directory the launch named.
func (m memorySaver) dir() (string, error) {
	raw, err := os.ReadFile(m.c.Dir)
	if err != nil {
		return "", err
	}
	dir, _, _ := strings.Cut(string(raw), "\n")
	if !filepath.IsAbs(dir) {
		return "", errors.New("the launch named no memory directory")
	}
	return dir, nil
}

// keep writes s whole.
func (m memorySaver) keep(s memoryState) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return replaceMemoryFile(m.statePath(), raw)
}

// fire is one firing at event: what changed is saved, and what the agent is to be told
// answered, main saying it is the main agent's.
func (m memorySaver) fire(ctx context.Context, event string, main bool) (string, error) {
	lock, err := os.OpenFile(filepath.Join(m.c.State, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		// UNLOCKED, NOT ONLY CLOSED: a child forked meanwhile holds a copy of the
		// descriptor until it execs, and the lock would stay with it.
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}()
	if !lockMemory(lock, event == claudeFinishEvent, m.wait/2) {
		return "", nil // another agent's firing is saving, and it or the next takes what this saw
	}
	raw, err := os.ReadFile(m.statePath())
	if err != nil {
		return "", fmt.Errorf("the run began with no look at its notes: %w", err)
	}
	var s memoryState
	if err = json.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	dir, err := m.dir()
	if err != nil {
		return "", err
	}
	now, unread, saveErr := lookAt(dir)
	if saveErr == nil {
		s.learn(m.c.Merge, now)
		saveErr = m.save(ctx, dir, event, now, unread, &s)
	}
	told := ""
	if main && (!m.c.Capped || event != claudeFinishEvent) {
		told = m.tell(&s, now)
	}
	after, err := json.Marshal(s)
	if err == nil && !bytes.Equal(after, raw) {
		err = replaceMemoryFile(m.statePath(), after)
	}
	if err != nil {
		return "", errors.Join(saveErr, err) // told again rather than told and forgotten
	}
	return told, saveErr
}

// claudeFinishEvent is the harness's hook event as its main agent is about to finish.
const claudeFinishEvent = "Stop"

// lockMemory takes lock, waiting up to within for it where it must.
func lockMemory(lock *os.File, must bool, within time.Duration) bool {
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return true
		}
		if !must || time.Now().After(end) {
			return false
		}
	}
}

// save sends what changed since s of what the look found, now and unread, where its
// pause is over, and takes the answer into s.
func (m memorySaver) save(ctx context.Context, dir, event string, now map[string]memoryFile, unread []string,
	s *memoryState) error {

	behind := map[string]bool{}
	for p, f := range s.Files {
		// A NOTE BEHIND A LINK IS NOT GONE: it is as it was last seen, and the run's
		// end says what became of it.
		if _, still := now[p]; !still && behindLink(p, unread) {
			now[p], behind[p] = f, true
		}
	}
	merged := s.mergedNow(m.c.Merge)
	changed := map[string]bool{}
	// waits is that a note's change is not in this save, or may lie behind a link, as a
	// take holds its removals for one.
	waits := len(behind) > 0 || s.nowhere(now)
	for p, f := range now {
		if was, had := s.Files[p]; had && was == f {
			continue
		}
		if f.Size <= memoryFileBytes {
			changed[p] = true
		} else if memoryIndexOther(p) == "" {
			waits = true
		}
	}
	for p := range s.Files {
		if _, still := now[p]; !still {
			changed[p] = true
		}
	}
	for _, i := range merged {
		// THE NOTE AS IT STANDS IS THE MERGE, written since or not.
		if t := s.Texts[i]; !t.Kept && now[t.Path].Size <= memoryFileBytes {
			changed[t.Path] = true
		}
	}
	asIs := map[string]bool{}
	for p := range maps.Clone(changed) {
		if _, still := now[p]; !still || memoryIndexOther(p) != "" {
			continue
		}
		// THE INDEX GOES WITH EACH NOTE, changed or not: the set may have lost the note's
		// line with another's delete of it.
		for index, f := range now {
			if memoryIndexOther(index) != "" && !changed[index] && f.Size <= memoryFileBytes {
				changed[index], asIs[index] = true, true
			}
		}
		break
	}
	for p := range maps.Clone(changed) {
		if other := memoryIndexOther(p); other != "" {
			if f, there := now[other]; there && f.Size <= memoryFileBytes {
				changed[other] = true
			} else if there {
				delete(changed, p) // the run's end keeps both
			}
		}
	}
	maps.DeleteFunc(changed, func(p string, _ bool) bool { return behind[p] })
	if len(changed)+len(merged) == 0 && (waits || !slices.ContainsFunc(s.Over, memoryHeld.unsaid)) ||
		event != claudeFinishEvent && m.now().Before(s.Next) {
		return nil
	}
	maps.DeleteFunc(asIs, func(p string, _ bool) bool {
		other := memoryIndexOther(p)
		return changed[other] && !asIs[other] // one index, of which a part changed
	})
	req, sent, err := s.request(dir, changed, asIs, merged, now, unread, waits)
	if err != nil || len(req.Files)+len(req.Past) == 0 {
		return err
	}
	answer, sendErr := m.send(ctx, req, s.Slow)
	s.Saves++
	pause := memoryPause + time.Duration(s.Saves)*memoryPauseEach
	switch {
	case errors.Is(sendErr, errMemorySlow) && s.Slow >= memorySlow:
		// THE ENGINE HAS THE FILES, and what it made of them goes to the run's end.
		s.took(sent, nil)
		s.leave(req.ends)
		sendErr = nil
	case errors.Is(sendErr, errMemorySlow):
		s.Slow++
	case sendErr == nil && answer.Soon:
		s.Slow, s.Saves = 0, s.Saves-1
	case sendErr == nil && answer.Declined:
		s.Slow, pause = 0, max(pause, memoryDeclined)
	case sendErr == nil:
		s.Slow = 0
		s.took(sent, answer.Later)
		s.settle(req, answer, now)
		sendErr = m.stand(s, answer)
	}
	s.Next = m.now().Add(pause)
	return sendErr
}

// behindLink reports whether p is, or lies below, an entry of unread.
func behindLink(p string, unread []string) bool {
	return slices.ContainsFunc(unread, func(u string) bool { return p == u || strings.HasPrefix(p, u+"/") })
}

// ends reports whether req says t, a text kept beside the notes, is over.
func (req memorySave) ends(t memoryText) bool {
	return t.Kept && slices.Contains(req.Past, memoryPast{Path: t.Path, Digest: t.Digest})
}

// leave has the run's end say of each text over holds for that it is over.
func (s *memoryState) leave(over func(memoryText) bool) {
	for i, t := range s.Texts {
		s.Texts[i].AtEnd = t.AtEnd || over(t)
	}
}

// removed answers whether a text's file, written in merge, is there no more. A DIRECTORY
// THAT DOES NOT LIST SAYS SO OF NONE: read as empty, every text would be called merged.
func removed(merge string) func(file string) bool {
	left, err := os.ReadDir(merge)
	return func(file string) bool {
		return err == nil && !slices.ContainsFunc(left, func(e fs.DirEntry) bool { return e.Name() == filepath.Base(file) })
	}
}

// learn marks each note a person removed that the agent has written since it was told,
// the text that stands there now read and its file gone.
func (s *memoryState) learn(merge string, now map[string]memoryFile) {
	gone := removed(merge)
	for i, t := range s.Texts {
		if t.Deleted == 0 || !t.Told || t.Knows || t.File != "" && !gone(t.File) {
			continue
		}
		f, there := now[t.Path]
		if there && f != t.Was {
			if s.Known == nil {
				s.Known = map[string]int64{}
			}
			s.Texts[i].Knows, s.Known[t.Path] = true, t.Deleted
		}
	}
}

// mergedNow is each text of s the agent was told of and merged, by its place: its file
// in merge is gone.
func (s *memoryState) mergedNow(merge string) []int {
	gone := removed(merge)
	var out []int
	for i, t := range s.Texts {
		if !t.Told || t.AtEnd || t.File == "" || t.Deleted != 0 && !t.Knows {
			continue
		}
		if t.Merged || gone(t.File) {
			out = append(out, i)
		}
	}
	return out
}

// nowhere reports whether a note is in the box that the engine keeps nowhere: until it is
// saved, or gone too, no save says that a text is over.
func (s *memoryState) nowhere(now map[string]memoryFile) bool {
	for p := range s.Unkept {
		if _, there := now[p]; there {
			return true
		}
	}
	return false
}

// stands reports whether another's text stands in the place of the note at p, and is none
// of those merged now.
func (s *memoryState) stands(p string, merged []int) bool {
	for i, t := range s.Texts {
		if t.Path == p && !t.Kept && !slices.Contains(merged, i) {
			return true
		}
	}
	return false
}

// request is the save of changed, asIs of it the index sent though it did not change,
// with what the agent was handed and merged of it, and each file sent as it was read. A
// REMOVAL GOES ONLY WHERE NO CHANGED NOTE WAITS, since what the note said may have moved
// into that one; the index goes last, and a save past its room leaves the rest for the
// next.
func (s *memoryState) request(dir string, changed, asIs map[string]bool, merged []int, now map[string]memoryFile,
	unread []string, waits bool) (memorySave, map[string]memoryFile, error) {

	req, sent := memorySave{Files: []memorySent{}, Handed: map[string]memoryHanded{}}, map[string]memoryFile{}
	last := func(p string) int {
		if memoryIndexOther(p) != "" {
			return 2
		}
		if _, still := now[p]; !still {
			return 1
		}
		return 0
	}
	order := slices.SortedFunc(maps.Keys(changed), func(a, b string) int {
		return cmp.Or(cmp.Compare(last(a), last(b)), cmp.Compare(a, b))
	})
	room := memorySaveBytes
	var held []string
	for _, p := range order {
		f, still := now[p]
		if waits && last(p) == 1 {
			held = append(held, p)
			continue
		}
		if !still {
			req.Files, sent[p] = append(req.Files, memorySent{Path: p, Removed: true}), memoryFile{Size: -1}
			continue
		}
		content, whole, err := readMemoryFile(filepath.Join(dir, filepath.FromSlash(p)), f)
		if err != nil {
			return memorySave{}, nil, err
		}
		if !whole {
			waits = waits || last(p) == 0
			continue // written as it was read: the next look finds it changed
		}
		if len(content) > room {
			waits = true
			break
		}
		room -= len(content)
		sent[p] = f
		if utf8.ValidString(content) {
			req.Files = append(req.Files, memorySent{Path: p, Content: content, Executable: f.Exec})
		}
	}
	req.Files = slices.DeleteFunc(req.Files, func(f memorySent) bool {
		other := memoryIndexOther(f.Path)
		_, there := now[other]
		_, sends := sent[other]
		if there && !sends {
			delete(sent, f.Path)
		}
		return there && !sends
	})
	if slices.ContainsFunc(req.Files, func(f memorySent) bool { return memoryIndexOther(f.Path) != "" }) {
		// AN INDEX MID-WORK MAY LACK A LINE IT WILL HOLD AGAIN: the engine keeps the
		// line of each note that is there, behind a link, or not said to be gone yet.
		req.There = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(slices.AppendSeq(
			slices.Concat(unread, held), maps.Keys(now))))), func(p string) bool { return memoryIndexOther(p) != "" })
	}
	nowhere := s.nowhere(now)
	req.Waits = waits
	for i, t := range s.Texts {
		sends := slices.ContainsFunc(req.Files, func(f memorySent) bool { return f.Path == t.Path })
		done := slices.Contains(merged, i)
		if t.Kept {
			// NEVER AHEAD OF THE NOTE THAT HOLDS IT, or the text would be in the box alone:
			// any of them, for the text of a note that was gone. Nor while another's text
			// stands in the note's place: it may be the only copy of what the note says.
			was, had := s.Files[t.Path]
			f, still := now[t.Path]
			if done && (sends || had == still && was == f && !behindLink(t.Path, unread)) &&
				!waits && !nowhere && !s.stands(t.Path, merged) {
				req.Past = append(req.Past, memoryPast{Path: t.Path, Digest: t.Digest})
			}
			continue
		}
		if !t.Told || !sends || asIs[t.Path] && !done || t.Deleted != 0 && !t.Knows {
			continue
		}
		req.Handed[t.Path] = memoryHanded{Digest: t.Digest, Merged: done || t.Digest == ""}
		if t.Wrote != "" && t.Deleted == 0 && !nowhere && !waits { // of a deleted one it is kept nowhere
			// ITS OWN EARLIER TEXT, kept while the other stood: the note holds it now.
			for _, digest := range append(t.Before, t.Wrote) {
				req.Past = append(req.Past, memoryPast{Path: t.Path, Digest: digest})
			}
		}
	}
	for _, t := range s.Over {
		if !t.Said && !waits && !nowhere && !s.stands(t.Path, merged) {
			req.Past = append(req.Past, t.memoryPast)
		}
	}
	for _, f := range req.Files {
		if at := s.Known[f.Path]; at != 0 {
			if req.Deleted == nil {
				req.Deleted = map[string]int64{}
			}
			req.Deleted[f.Path] = at
		}
	}
	return req, sent, nil
}

// took records sent as saved, but later.
func (s *memoryState) took(sent map[string]memoryFile, later []string) {
	if s.Files == nil {
		s.Files = map[string]memoryFile{}
	}
	for p, f := range sent {
		switch {
		case slices.Contains(later, p), path.Base(p) == memoryIndexMore && slices.Contains(later, memoryIndexOther(p)):
		case f.Size < 0:
			delete(s.Files, p)
		default:
			s.Files[p] = f
		}
	}
}

// settle has s's texts be what they are once req was answered: one the save merged is
// over, and one it replaced unmerged is kept beside the notes until its file goes. While
// a file of the save waits, no text but one handed in its note's place is over: the
// merge may be in that file, and the engine keeps the text too. One merged into a note
// another's stands in the place of is over at the run's end. WHILE A NOTE WAITS the engine
// keeps each text that is over, so Over names it once none does.
func (s *memoryState) settle(req memorySave, answer memorySaved, now map[string]memoryFile) {
	left := func(p string) bool {
		return slices.Contains(answer.Later, p) ||
			slices.ContainsFunc(answer.Standing, func(at memoryStanding) bool { return at.Path == p })
	}
	again := func(t memoryText) bool {
		_, handed := req.Handed[t.Path]
		return slices.Contains(answer.Later, t.Path) || len(answer.Later) > 0 && !handed
	}
	for _, f := range req.Files {
		if !slices.Contains(answer.Later, f.Path) {
			delete(s.Unkept, f.Path)
		}
	}
	for _, at := range answer.Standing {
		if at.Unkept && memoryIndexOther(at.Path) == "" {
			if s.Unkept == nil {
				s.Unkept = map[string]bool{}
			}
			s.Unkept[at.Path] = true
		}
	}
	s.leave(func(t memoryText) bool { return req.ends(t) && left(t.Path) && !again(t) })
	held := req.Waits || len(answer.Later) > 0 || s.nowhere(now)
	for i, t := range s.Over {
		s.Over[i].Said = t.Said || !held && !left(t.Path) && slices.Contains(req.Past, t.memoryPast)
	}
	over := func(p string, digests ...string) {
		for _, digest := range digests {
			if digest == "" {
				continue
			}
			s.notOver(p, digest)
			s.Over = append(s.Over, memoryHeld{memoryPast: memoryPast{Path: p, Digest: digest}, Said: !held})
			if len(s.Over) > memoryDrafts { // the oldest that was said, or the oldest
				at := max(0, slices.IndexFunc(s.Over, func(t memoryHeld) bool { return t.Said }))
				s.Over = slices.Delete(s.Over, at, at+1)
			}
		}
	}
	s.Texts = slices.DeleteFunc(s.Texts, func(t memoryText) bool {
		h, handed := req.Handed[t.Path]
		ended := handed && h.Merged && !left(t.Path)
		if t.Kept {
			ended = req.ends(t) && !left(t.Path) && !again(t)
		}
		if ended {
			over(t.Path, t.Digest)
		}
		if ended && t.Deleted == 0 {
			over(t.Path, append(t.Before, t.Wrote)...)
		}
		return ended
	})
	for i, t := range s.Texts {
		if _, handed := req.Handed[t.Path]; handed && !t.Kept && !left(t.Path) {
			if t.Deleted == 0 {
				over(t.Path, append(t.Before, t.Wrote)...)
			}
			s.Texts[i].Kept, s.Texts[i].Wrote, s.Texts[i].Before = true, "", nil
		}
	}
}

func (t memoryHeld) unsaid() bool { return !t.Said }

// notOver forgets that the notes hold each text of digests of the note at p.
func (s *memoryState) notOver(p string, digests ...string) {
	s.Over = slices.DeleteFunc(s.Over, func(t memoryHeld) bool { return t.Path == p && slices.Contains(digests, t.Digest) })
}

// wrote is t with digest for its note's own text, the one before kept in Before.
func (t memoryText) wrote(digest string) memoryText {
	if t.Wrote != "" && t.Wrote != digest {
		t.Before = append(slices.Clone(t.Before), t.Wrote)
		t.Before = t.Before[max(0, len(t.Before)-memoryDrafts):]
	}
	t.Before = slices.DeleteFunc(t.Before, func(was string) bool { return was == digest })
	t.Wrote = digest
	return t
}

// stand takes each text answered in a note's place into s, written to its file, for the
// main agent's next firing to be told: once a text, and at most [memoryAsks] a note, but
// each delete by a person, without which the note would be saved no more.
func (m memorySaver) stand(s *memoryState, answer memorySaved) error {
	var errs []error
	for _, at := range answer.Standing {
		s.notOver(at.Path, at.Wrote, at.Stored) // each is a text to merge again
		i := slices.IndexFunc(s.Texts, func(t memoryText) bool { return t.Path == at.Path && !t.Kept })
		deleted := at.Deleted
		if at.Lines {
			deleted = 0 // an index is merged by its entries, and never held back
		}
		if i >= 0 && s.Texts[i].Digest == at.Stored && s.Texts[i].Deleted == deleted {
			s.Texts[i] = s.Texts[i].wrote(at.Wrote)
			if at.NoRoom && !s.Texts[i].Full {
				s.Texts[i].Full, s.Texts[i].Told = true, false
			}
			continue
		}
		var was memoryText
		if i >= 0 {
			was = s.Texts[i]
			s.Texts = slices.Delete(s.Texts, i, i+1) // another text took that one's place
		}
		if deleted == 0 && s.Asked[at.Path] >= memoryAsks || at.Stored != "" && at.Content == "" && !at.Lines {
			continue // the engine keeps the run's own text for the seat's next run
		}
		t := memoryText{Path: at.Path, Digest: at.Stored, Wrote: was.Wrote, Before: was.Before, Lines: at.Lines,
			ByPerson: at.Lines && at.Deleted != 0, Deleted: deleted, Was: s.Files[at.Path]}.wrote(at.Wrote)
		if at.Stored != "" {
			t.File = filepath.Join(m.c.Merge, mergeName(at.Path, at.Stored))
		}
		if t.Lines && at.Content == "" {
			t.Told, t.Merged = true, true // the run's own index lacks nothing
		} else if t.File != "" {
			if err := errors.Join(os.MkdirAll(m.c.Merge, 0o700), replaceMemoryFile(t.File, []byte(at.Content))); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if s.Asked == nil {
			s.Asked = map[string]int{}
		}
		s.Asked[at.Path]++
		s.Texts = append(s.Texts, t)
	}
	return errors.Join(errs...)
}

// mergeName is the file a text of the note at p is written to, named after both.
func mergeName(p, digest string) string {
	ext := path.Ext(p)
	return strings.ReplaceAll(strings.TrimSuffix(p, ext), "/", "-") + "." + digest[:min(len(digest), 8)] + ext
}

// tell is what the main agent is told of each text of s it was not told of yet, the
// texts themselves while they fit. now is the notes as the firing found them.
func (m memorySaver) tell(s *memoryState, now map[string]memoryFile) string {
	var said []string
	room := memoryShown
	for i, t := range s.Texts {
		if t.Told {
			continue
		}
		var say, text string
		switch {
		case t.File == "" && t.Deleted != 0:
			say = fmt.Sprintf("A person deleted your note `%s` while you worked. It stays deleted, and what you wrote in "+
				"it is not kept. If you moved something into it from another note, write that into another one now: it is "+
				"kept nowhere else. Then delete this note's file if it is still there, and write the note again only if "+
				"somebody asks you to.", t.Path)
		case t.File == "":
			say = fmt.Sprintf("Another run of yours deleted your note `%s` while you worked, so it stays deleted. It may "+
				"have moved what the note said into another one: look there first, and write the note again only if "+
				"something in it is missing.", t.Path)
		default:
			raw, err := os.ReadFile(t.File)
			if err != nil {
				continue
			}
			who := "Another run of yours changed your note `%s` while you worked, and that text stands."
			if t.Kept {
				who = "An earlier run of yours wrote your note `%s` as another run changed it, and its text may not be merged yet."
			}
			do := "Write the note so it holds what both say, then delete that file. If it adds nothing to yours, just " +
				"delete the file."
			if t.Gone {
				who = "An earlier run of yours wrote your note `%s`, and another run deleted the note meanwhile."
				do = "What it says may be in another of your notes by now. Write what is missing where it belongs, then " +
					"delete that file."
			}
			has := " Its text is in `%s`. "
			if t.Full {
				who = "Your note `%s` is not saved: it would replace the text another run of yours wrote there, and there " +
					"is no room to keep that aside."
			}
			if t.Deleted != 0 {
				who = "A person deleted your note `%s` while you worked, so what it said stays deleted. Another run of " +
					"yours has written a new note there since, and that one stands."
				do = "Make your note that text, with what you have to add that the person did not delete, then delete " +
					"that file. What your note said before is not kept: if you moved something into it from another note, " +
					"write that into another one too."
			}
			if t.Lines {
				who = "Another run of yours changed your index `%s` while you worked, and that text stands."
				if t.ByPerson {
					who = "A person deleted an entry of your index `%s` while you worked, and what is left stands."
				}
				if t.Kept {
					who = "An earlier run of yours left lines of your index `%s` that may not be merged yet."
				}
				has = " The lines yours lacks, each of a note that is there, are in `%s`. "
				do = "Put each into your index, unless you mean to remove its note, then delete that file."
			}
			say = fmt.Sprintf(who+has+do, t.Path, t.File)
			mark := t.Digest[:min(len(t.Digest), 8)]
			text = fmt.Sprintf("\n----- text %s begins -----\n%s\n----- text %s ends -----", mark,
				strings.TrimRight(string(raw), "\n"), mark)
		}
		if utf16Count(say) > room {
			break // told at the next firing
		}
		room -= utf16Count(say) + 2
		if n := utf16Count(text); n > 0 && n <= room {
			say, room = say+" It reads:"+text, room-n
		}
		said, s.Texts[i].Told = append(said, say), true
		if now != nil {
			s.Texts[i].Was = now[t.Path]
		}
	}
	return strings.Join(said, "\n\n")
}

// errMemorySlow is an answer that did not come in time: the save may still land.
var errMemorySlow = errors.New("the engine did not answer in time")

// send posts req to the memory route, whose address is in its file, waiting the less
// the more answers in a row came late.
func (m memorySaver) send(ctx context.Context, req memorySave, slow int) (memorySaved, error) {
	var out memorySaved
	raw, err := os.ReadFile(m.c.Route)
	if err != nil {
		return out, errors.New("the memory route could not be read")
	}
	to, err := newRoute(strings.TrimSpace(string(raw)), "the memory route")
	if err != nil {
		return out, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	wait := m.wait
	if slow >= memorySlow {
		wait = m.short
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, to.url, bytes.NewReader(body))
	if err != nil {
		return out, to.scrub("asking", err)
	}
	post.Header.Set("Content-Type", "application/json")
	resp, err := to.client.Do(post)
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return out, fmt.Errorf("the memory route answered %s", resp.Status)
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, memoryAnswerBytes))
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return out, errMemorySlow
	case err != nil:
		return out, to.scrub("asking", err)
	}
	return out, json.Unmarshal(body, &out)
}

// lookAt is each regular file under dir, by its path from there, none where the
// directory is not made yet, and each entry that is neither one nor a directory, which
// says nothing of what lies behind it. No link is followed: a take follows none.
func lookAt(dir string) (out map[string]memoryFile, unread []string, err error) {
	out = map[string]memoryFile{}
	if at, atErr := os.Lstat(dir); atErr == nil && !at.IsDir() {
		// NEVER READ AS EMPTY, which would say every note was removed.
		return nil, nil, errors.New("the memory directory is a link or a file, so its notes are kept at the run's end alone")
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case d.IsDir():
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		} else if !d.Type().IsRegular() {
			unread = append(unread, filepath.ToSlash(rel))
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if len(out) == memoryFiles {
			return fmt.Errorf("the memory directory holds over %d files, so its notes are kept at the run's end alone",
				memoryFiles)
		}
		out[filepath.ToSlash(rel)] = memoryLook(info)
		return nil
	})
	return out, unread, err
}

// memoryLook is a file by what tells that it changed.
func memoryLook(info fs.FileInfo) memoryFile {
	return memoryFile{Size: info.Size(), Time: info.ModTime().UnixNano(), Exec: info.Mode()&0o100 != 0}
}

// readMemoryFile is the file at p, and whether it was as was through the read.
func readMemoryFile(p string, was memoryFile) (string, bool, error) {
	file, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, memoryFileBytes+1))
	if err != nil {
		return "", false, err
	}
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	return string(raw), info.Mode().IsRegular() && memoryLook(info) == was && int64(len(raw)) == was.Size, nil
}

// replaceMemoryFile writes content to p by a rename, so a reader finds it whole.
func replaceMemoryFile(p string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".memory-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(content)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
