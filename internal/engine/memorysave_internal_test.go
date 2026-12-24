package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// savedOf is a running job's save of files, each a path and its size, the index of the
// notes where named MEMORY.md.
func savedOf(id string, files map[string]int) sandbox.MemoryCapture {
	c := sandbox.MemoryCapture{Handle: "swe", Harness: "claude-code", Launch: "l1",
		Provenance: executorkeep.TurnProvenance{Turn: "t1"}, State: executorkeep.TakeFinal,
		Job: &sandbox.MemoryJob{Running: true, ID: id}}
	for path, size := range files {
		if size < 0 {
			c.Changes = append(c.Changes, executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory,
				Format: executorkeep.WholeFile.Name(), Base: &executorkeep.FileBase{}})
			continue
		}
		content, format := strings.Repeat("x", size), executorkeep.WholeFile.Name()
		if path == "MEMORY.md" {
			format = executorkeep.ClaudeMemoryIndex.Name()
		}
		c.Changes = append(c.Changes, executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: format,
			Digest: executorkeep.FileDigest(content), Size: int64(size), Captured: &content})
	}
	return c
}

// standingLog answers a save with standing.
type standingLog struct {
	harnessLog
	standing  []executordomain.HarnessStanding
	leftOut   executorkeep.LeftOuts
	collapsed bool
}

func (l *standingLog) ApplyHarnessTurn(ctx context.Context, call executordomain.Call,
	t executordomain.HarnessTurn) (executordomain.HarnessResult, error) {
	res, err := l.harnessLog.ApplyHarnessTurn(ctx, call, t)
	res.Standing, res.Collapsed, res.LeftOut = l.standing, l.collapsed, l.leftOut
	return res, err
}

// A SAVE GOES UNDER AN OPERATION OF ITS OWN AND YIELDS TO ITS JOB'S TAKE, inline and
// whole, and answers what stands in its place.
//
// Mutations, each red: name every save alike; name no operation it yields to.
func TestASaveIsItsOwnAndYieldsToItsJobsTake(t *testing.T) {
	t.Parallel()
	log, seals := &standingLog{standing: []executordomain.HarnessStanding{{Path: "a.md", Wrote: "w", Stored: "s",
		Content: "theirs"}}}, &harnessSeals{}
	log.outcome = statelog.OutcomeApplied
	w := writesOver(&log.harnessLog, seals, true)
	w.log = log
	for _, id := range []string{"one", "two"} {
		got, err := w.SaveMemory(t.Context(), savedOf(id, map[string]int{"a.md": 10}))
		if err != nil || !slices.Equal(got.Standing, []sandbox.MemoryStanding{{Path: "a.md", Wrote: "w", Stored: "s",
			Content: "theirs"}}) {
			t.Fatalf("SaveMemory = %+v, %v", got, err)
		}
	}
	take := savedOf("", nil)
	take.Job = nil
	if log.ops[0] == log.ops[1] {
		t.Error("two saves went under one operation, so the second would land nothing")
	}
	for _, turn := range log.turns {
		if turn.Unless != w.OpID(take) || turn.Job == nil || !turn.Job.Running || turn.Job.Launch != "l1" {
			t.Errorf("the save yields to %q of job %+v, want its take %q", turn.Unless, turn.Job, w.OpID(take))
		}
	}
	if len(seals.sealed) != 0 {
		t.Errorf("the save sealed %v into objects", seals.sealed)
	}
}

// A SAVE THAT IS NOT KNOWN TO HAVE LANDED IS AN ERROR, never an answer that nothing
// stands in its place; one its job's take is ahead of is declined.
//
// Mutation: answer a collapsed or an unknown save as kept.
func TestASaveNobodySawLandIsNoAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit     func(*standingLog)
		readers  bool
		declined bool
	}{
		"the log fails":      {edit: func(l *standingLog) { l.err = errors.New("no broker") }, readers: true},
		"nobody can say":     {edit: func(l *standingLog) { l.outcome = statelog.OutcomeUnknown }, readers: true},
		"landed once before": {edit: func(l *standingLog) { l.collapsed = true }, readers: true},
		"the take is ahead":  {edit: func(l *standingLog) { l.yielded = true }, readers: true, declined: true},
		"a reader is older":  {edit: func(*standingLog) {}, declined: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := &standingLog{}
			log.outcome = statelog.OutcomeApplied
			tc.edit(log)
			w := writesOver(&log.harnessLog, &harnessSeals{}, tc.readers)
			w.log = log
			_, err := w.SaveMemory(t.Context(), savedOf("one", map[string]int{"a.md": 10}))
			if err == nil || errors.Is(err, sandbox.ErrMemoryNotSaved) != tc.declined {
				t.Errorf("SaveMemory = %v, want an error, declined %t", err, tc.declined)
			}
		})
	}
}

// WHAT ONE RECORD HAS NO ROOM FOR WAITS, EACH REMOVAL AND THE INDEX WITH IT: what a
// removed note said may have moved into the one that waits, and an index saved ahead of
// a note it names would point a reader at nothing.
//
// Mutations, each red: keep the index while a note waits; keep a removal while one does;
// take a removal before a note.
func TestTheIndexWaitsForEveryNoteItNames(t *testing.T) {
	t.Parallel()
	half := executordomain.HarnessInlineMaxBytes/2 + 1
	for name, tc := range map[string]struct {
		files       map[string]int // a size below 0 a removal
		kept, later []string
	}{
		"a removal goes after the notes": {map[string]int{"MEMORY.md": 10, "b.md": -1, "c.md": 30}, []string{"c.md", "b.md", "MEMORY.md"}, nil},
		"a removal waits":                {map[string]int{"MEMORY.md": 10, "b.md": -1, "c.md": half, "d.md": half + 1}, []string{"c.md"}, []string{"d.md", "b.md", "MEMORY.md"}},
		"all fit":                        {map[string]int{"MEMORY.md": 10, "b.md": 20, "a.md": 30}, []string{"b.md", "a.md", "MEMORY.md"}, nil},
		"a note waits":                   {map[string]int{"MEMORY.md": 10, "a.md": half, "b.md": half + 1}, []string{"a.md"}, []string{"b.md", "MEMORY.md"}},
		"the index does":                 {map[string]int{"MEMORY.md": half + 1, "a.md": half}, []string{"a.md"}, []string{"MEMORY.md"}},
	} {
		kept, later := oneRecordOf(savedOf("", tc.files).Changes)
		var names []string
		for _, f := range kept {
			names = append(names, f.Path)
		}
		if !slices.Equal(names, tc.kept) || !slices.Equal(later, tc.later) {
			t.Errorf("%s: kept %v and left %v, want %v and %v", name, names, later, tc.kept, tc.later)
		}
	}
}

// savedReads answers what a job saved.
type savedReads struct {
	copies executordomain.HarnessSavedCopies
	err    error
	fresh  statelog.Freshness
}

func (r *savedReads) HarnessSaved(_ context.Context, _, _, _ string, fresh statelog.Freshness) (
	executordomain.HarnessSavedCopies, error) {
	r.fresh = fresh
	return r.copies, r.err
}

// A TAKE IS TOLD WHAT ITS JOB SAVED LAST, read as it stands now; copies a newer
// build's record may have moved are not told as though they were all.
//
// Mutations, each red: read a lagging copy; answer an incomplete read.
func TestATakeReadsWhatItsJobSavedLast(t *testing.T) {
	t.Parallel()
	base := &executorkeep.FileBase{Digest: "d"}
	reads := &savedReads{copies: executordomain.HarnessSavedCopies{Complete: true,
		Files: map[string]executordomain.HarnessSavedFile{"a.md": {Path: "a.md", Base: base}, "gone.md": {Path: "gone.md"}}}}
	w := harnessMemoryWrites{saved: reads}
	got, err := w.SavedMemory(t.Context(), "swe", "claude-code", "l1")
	gone, named := got["gone.md"]
	if err != nil || len(got) != 2 || got["a.md"] != base || !named || gone != nil {
		t.Errorf("SavedMemory = %v, %v", got, err)
	}
	if reads.fresh.Level != statelog.ReadLinearizable {
		t.Errorf("what the job saved was read at %q", reads.fresh.Level)
	}
	reads.copies.Complete = false
	if got, err = w.SavedMemory(t.Context(), "swe", "claude-code", "l1"); err == nil {
		t.Errorf("copies that may not be all were answered: %v", got)
	}
}

// openReads answers a launch's read of the texts left to merge.
type openReads []executordomain.HarnessUnmerged

func (o openReads) HarnessOpen(context.Context, string, string, statelog.Freshness) (executordomain.HarnessOpenTexts,
	error) {
	return executordomain.HarnessOpenTexts{Texts: o, Complete: true}, nil
}

// A LAUNCH HANDS THE LINES AN OLD INDEX HAS AND THE SEAT'S OWN LACKS, of notes that stand,
// never the index whole, and nothing where it lacks none; a note's text it hands whole.
//
// Mutations, each red: hand the index whole; hand a line of a note that is gone; hand an
// index with no line to add.
func TestALaunchHandsTheLinesAnOldIndexHas(t *testing.T) {
	t.Parallel()
	dir, _ := executor.NewClaudeCode().SavedMemoryDir()
	dir += "/"
	files := []sandbox.HarnessMemoryFile{{Path: dir + "a.md", Content: "a"}, {Path: dir + "b.md", Content: "b"},
		{Path: dir + "MEMORY.md", Content: "- [A](a.md)\n"}}
	texts := openReads{{Path: dir + "MEMORY.md", Digest: "d1", Content: "- [Old](a.md)\n- [B](b.md)\n- [Gone](gone.md)\n"},
		{Path: dir + "MEMORY.md", Digest: "d2", Content: "- [Old](a.md)\n- [Gone](gone.md)\n"},
		{Path: dir + "b.md", Digest: "d3", Content: "- [B](b.md) in a note"}}
	want := []sandbox.MemoryOpenText{
		{MemoryText: sandbox.MemoryText{Path: dir + "MEMORY.md", Digest: "d1"}, Content: "- [B](b.md)\n", Lines: true},
		{MemoryText: sandbox.MemoryText{Path: dir + "b.md", Digest: "d3"}, Content: "- [B](b.md) in a note"}}
	if got := openTexts(t.Context(), texts, "swe", "claude-code", files); !slices.Equal(got, want) {
		t.Errorf("the launch hands %+v; want %+v", got, want)
	}
}

// A TEXT WAITS WHILE A NOTE DOES: a save whose record has no room for one does not say
// a text is over, which may have been merged into any; the job's own text of a note its
// agent was handed is, the note replacing it.
//
// Mutations, each red: say it of every text the box names; say it of none; say it of
// those in the notes that are kept.
func TestAMergedTextWaitsWithItsNote(t *testing.T) {
	t.Parallel()
	log := &standingLog{}
	log.outcome = statelog.OutcomeApplied
	w := writesOver(&log.harnessLog, &harnessSeals{}, true)
	w.log = log
	half := executordomain.HarnessInlineMaxBytes/2 + 1
	c := savedOf("one", map[string]int{"a.md": half, "b.md": half + 1})
	c.Job.Past = []sandbox.MemoryText{{Path: "a.md", Digest: "in a"}, {Path: "b.md", Digest: "in b"},
		{Path: "c.md", Digest: "in any"}}
	c.Job.Handed = map[string]sandbox.MemoryHanded{"a.md": {Digest: "theirs", Merged: true}}
	saved, err := w.SaveMemory(t.Context(), c)
	if err != nil || !slices.Equal(saved.Later, []string{"b.md"}) {
		t.Fatalf("SaveMemory = %+v, %v; want b.md to wait", saved, err)
	}
	if past := log.turns[0].Job.Past; len(past) != 1 || past[0].Path != "a.md" {
		t.Errorf("the save says %+v is over, want the text of a.md alone", past)
	}
	if !log.turns[0].Job.Waits {
		t.Error("the save does not say that a note waits")
	}
	if len(c.Job.Past) != 3 {
		t.Errorf("the capture's own texts are now %+v", c.Job.Past)
	}
}

// WHAT A SAVE COULD NOT KEEP IS ASKED FOR AGAIN: a removal held back, and a note the
// record had no room for. One another's text stands against is answered as that.
//
// Which texts are kept nowhere is said, for the box to remove nothing meanwhile.
//
// Mutations, each red: leave them for the run's end; say it of no text, or of each.
func TestASaveAsksAgainForWhatItHeldBack(t *testing.T) {
	t.Parallel()
	log := &standingLog{}
	log.outcome = statelog.OutcomeApplied
	log.leftOut.Add("gone.md", executorkeep.LeftRemovalHeld)
	log.leftOut.Add("crowded.md", executorkeep.LeftNoRoom)
	log.leftOut.Add("theirs.md", executorkeep.LeftChangedMeanwhile)
	log.leftOut.Add("large.md", executorkeep.LeftChangedUnkept)
	log.standing = []executordomain.HarnessStanding{{Path: "theirs.md", Stored: "s"}, {Path: "large.md", Stored: "s"},
		{Path: "deleted.md", Deleted: 7}}
	w := writesOver(&log.harnessLog, &harnessSeals{}, true)
	w.log = log
	saved, err := w.SaveMemory(t.Context(), savedOf("one", map[string]int{"a.md": 10}))
	if err != nil || !slices.Equal(saved.Later, []string{"gone.md", "crowded.md"}) {
		t.Errorf("SaveMemory = %+v, %v; want the removal and the note without room to come again", saved, err)
	}
	var unkept []string
	for _, s := range saved.Standing {
		if s.Unkept {
			unkept = append(unkept, s.Path)
		}
	}
	if !slices.Equal(unkept, []string{"large.md", "deleted.md"}) {
		t.Errorf("the save says the run's text of %v is kept nowhere; want the one without room, and the deleted note's", unkept)
	}
}
