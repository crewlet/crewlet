package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// harnessSaveReads is the executor log's read a take asks what its job saved of: the
// estate router's.
type harnessSaveReads interface {
	HarnessSaved(ctx context.Context, handle, harness, launch string,
		fresh statelog.Freshness) (executordomain.HarnessSavedCopies, error)
}

// harnessOpenReads is the executor log's read of the texts a seat's runs left to
// merge: the estate router's.
type harnessOpenReads interface {
	HarnessOpen(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessOpenTexts, error)
}

// openTexts is each text handle's earlier runs of harness left that this launch
// hands its agent beside files, none where they are not read: they then wait for the
// next. OF AN INDEX IT HANDS THE LINES files' own lacks, of notes that stand, and
// nothing where it lacks none: whole, an old index would bring back what is gone.
func openTexts(ctx context.Context, reads harnessOpenReads, handle, harness string,
	files []sandbox.HarnessMemoryFile) []sandbox.MemoryOpenText {

	open, err := reads.HarnessOpen(ctx, handle, harness, statelog.Freshness{Level: statelog.ReadLinearizable})
	if err == nil && !open.Complete {
		err = errors.New("a record this build cannot read may have merged one")
	}
	if err != nil {
		log.WarnContext(ctx, "harness_memory_unmerged_unread", "seat", handle, "harness", harness,
			"detail", err.Error())
		return nil
	}
	holds := func(at string) *sandbox.HarnessMemoryFile {
		if i := slices.IndexFunc(files, func(f sandbox.HarnessMemoryFile) bool { return f.Path == at }); i >= 0 {
			return &files[i]
		}
		return nil
	}
	out := make([]sandbox.MemoryOpenText, 0, len(open.Texts))
	for _, t := range open.Texts {
		text := sandbox.MemoryOpenText{MemoryText: sandbox.MemoryText{Path: t.Path, Digest: t.Digest},
			Content: t.Content}
		if executor.IsMemoryIndex(harness, t.Path) {
			index := ""
			if f := holds(t.Path); f != nil {
				index = f.Content
			}
			text.Lines = true
			text.Content = executorkeep.ClaudeMemoryIndex.LackedLines(index, t.Content, func(file string) bool {
				return holds(path.Join(path.Dir(t.Path), file)) != nil
			})
			if text.Content == "" {
				continue
			}
		}
		out = append(out, text)
	}
	return out
}

// memorySaveOpID is the operation one save of c's job is applied under, of the save's
// own: tried once, since the job's next save, judged against what landed, asks for
// whatever this one did not say. MINTED AT ITS JOB'S INSTANT, as its takes are, so
// the set keeps one row of left-out files a job, never one a save.
func memorySaveOpID(c sandbox.MemoryCapture) string {
	return statelog.DeriveOpID(c.MintedAt, "executor-harness-save", c.Handle, c.Harness, c.Provenance.Turn, c.Launch,
		c.Job.ID)
}

// SaveMemory applies c, a running job's save, or answers why nothing of it is known to
// be kept: it never waits, since its job goes on and its next save, or its take, holds
// all it did. It yields to that take ([executordomain.HarnessTurn]'s Unless).
func (w harnessMemoryWrites) SaveMemory(ctx context.Context, c sandbox.MemoryCapture) (sandbox.MemorySaved, error) {
	if readers := w.readers(ctx, false); !readers.reads {
		return sandbox.MemorySaved{}, fmt.Errorf("%w: not every node applying the executor log is known to read a "+
			"seat's harness files: %s", sandbox.ErrMemoryNotSaved, cmp.Or(readers.below, readers.unread))
	}
	var later []string
	c.Changes, later = oneRecordOf(c.Changes)
	c.Job = withoutLater(c.Job, later)
	final := c
	final.State = executorkeep.TakeFinal
	turn := harnessTurnOf(c, c.Changes, time.Time{})
	turn.Unless = w.OpID(final)
	res, err := w.log.ApplyHarnessTurn(ctx, executordomain.Call{By: sandboxAuthor, OpID: memorySaveOpID(c)}, turn)
	switch {
	case err != nil:
		return sandbox.MemorySaved{}, fmt.Errorf("the save failed: %w", err)
	case res.Yielded:
		return sandbox.MemorySaved{}, fmt.Errorf("%w: the job's final take is applied", sandbox.ErrMemoryNotSaved)
	case res.Outcome != statelog.OutcomeApplied, res.Collapsed:
		// WHAT STANDS IN ITS PLACE IS NOT KNOWN of a save this call did not see land.
		return sandbox.MemorySaved{}, errors.New("the executor log did not say what became of the save")
	}
	saved := sandbox.MemorySaved{Later: later}
	for _, s := range res.Standing {
		saved.Standing = append(saved.Standing, sandbox.MemoryStanding(s))
	}
	return saved, nil
}

// withoutLater is j without each text a file of later holds now: it stays beside the
// set until that file is saved.
func withoutLater(j *sandbox.MemoryJob, later []string) *sandbox.MemoryJob {
	out := *j
	out.Past = slices.DeleteFunc(slices.Clone(out.Past), func(t sandbox.MemoryText) bool {
		return slices.Contains(later, t.Path)
	})
	return &out
}

// oneRecordOf is what of changes one record holds inline, smallest first, and the
// paths of the rest: a save seals nothing into an object, which a store of files
// written every few seconds would fill with. AN INDEX GOES LAST, and with none of the
// notes left waiting: it names them, so it never says what the set does not hold.
func oneRecordOf(changes []executorkeep.FileChange) (kept []executorkeep.FileChange, later []string) {
	index := func(f executorkeep.FileChange) bool {
		_, ok := executorkeep.BuiltinFormats()[f.Format].(executorkeep.Index)
		return ok
	}
	order := slices.SortedStableFunc(slices.Values(changes), func(a, b executorkeep.FileChange) int {
		if index(a) != index(b) {
			if index(a) {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.Size, b.Size)
	})
	room := executordomain.HarnessInlineMaxBytes
	for _, f := range order {
		n := 0
		if f.Captured != nil {
			raw, _ := json.Marshal(*f.Captured) // a string cannot fail to encode
			n = len(raw)
		}
		if n > room || index(f) && len(later) > 0 {
			later = append(later, f.Path)
			continue
		}
		kept, room = append(kept, f), room-n
	}
	return kept, later
}

// SavedMemory answers what the job of launch saved last, by path. LINEARIZABLE, as a
// launch's read of the set is: a lagging copy would miss the job's newest save, and
// the take would then call its own text another run's.
func (w harnessMemoryWrites) SavedMemory(ctx context.Context, handle, harness, launch string) (
	map[string]*executorkeep.FileBase, error) {

	copies, err := w.saved.HarnessSaved(ctx, handle, harness, launch,
		statelog.Freshness{Level: statelog.ReadLinearizable})
	switch {
	case err != nil:
		return nil, fmt.Errorf("reading what the job saved: %w", err)
	case !copies.Complete:
		return nil, errors.New("what the job saved may hold a record this build cannot read")
	}
	out := make(map[string]*executorkeep.FileBase, len(copies.Files))
	for path, f := range copies.Files {
		out[path] = f.Base
	}
	return out, nil
}

// harnessJobOf is j as the log's writer is told of it, nil for a job that saved
// nothing.
func harnessJobOf(launch string, j *sandbox.MemoryJob) *executordomain.HarnessJob {
	if j == nil {
		return nil
	}
	out := &executordomain.HarnessJob{Launch: launch, Running: j.Running, Cut: j.Cut,
		Past: unmergedTexts(j.Past), Shown: unmergedTexts(j.Shown)}
	for path, h := range j.Handed {
		if out.Handed == nil {
			out.Handed = make(map[string]executordomain.HandedText, len(j.Handed))
		}
		out.Handed[path] = executordomain.HandedText(h)
	}
	return out
}

// unmergedTexts is texts as the log names them, and memoryTexts the way back.
func unmergedTexts(texts []sandbox.MemoryText) []executordomain.HarnessUnmergedText {
	out := make([]executordomain.HarnessUnmergedText, len(texts))
	for i, t := range texts {
		out[i] = executordomain.HarnessUnmergedText(t)
	}
	return out
}

func memoryTexts(texts []executordomain.HarnessUnmergedText) []sandbox.MemoryText {
	out := make([]sandbox.MemoryText, len(texts))
	for i, t := range texts {
		out[i] = sandbox.MemoryText(t)
	}
	return out
}
