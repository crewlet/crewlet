package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// SavesMemory reports whether runner's harness saves its memory while a run works.
func SavesMemory(runner string) bool {
	row, on := memoryOf(runner)
	return on && row.SavedAsItWorks
}

// SavedMemoryDir is [sandbox.MemorySaver]'s: the scope the harness's row announces to
// its run, where the row says its files are saved as the job works.
func (r *Runner) SavedMemoryDir() (string, bool) {
	row, on := memoryOf(r.harness.Name())
	return row.Announces, on && row.SavedAsItWorks && row.Announces != ""
}

// SaveMemory is [sandbox.MemorySaver]'s. A FILE A TAKE WOULD NAME AS NOT THE SEAT'S IS
// PASSED OVER IN SILENCE: the job's final take reads it again and names it once.
func (r *Runner) SaveMemory(ctx context.Context, box sandbox.Sandbox, scrub []string,
	save sandbox.MemorySave) (sandbox.MemoryTake, error) {
	box = homeFiles(box)
	row, _ := memoryOf(r.harness.Name())
	dir, ok := r.SavedMemoryDir()
	if !ok {
		return sandbox.MemoryTake{}, nil
	}
	paths := PathsFor(box)
	raw, err := box.ReadFile(ctx, paths.memoryLaunchRecord())
	if setupRecordRefused(err) {
		raw, err = nil, nil // as one there is none of
	}
	if err != nil {
		return sandbox.MemoryTake{}, fmt.Errorf("executor: reading the box's record of its memory restore: %w", err)
	}
	var rec memoryLaunch
	if err = json.Unmarshal(raw, &rec); err != nil || rec.Unread {
		return sandbox.MemoryTake{}, nil //nolint:nilerr // none, or one that does not read: nothing is known to be the seat's
	}
	take := sandbox.MemoryTake{Harness: r.harness.Name(), Launch: memoryLaunchDigest(raw), SetAt: rec.SetAt,
		Open: rec.Open}
	row = row.recorded(rec)
	places, _ := row.recordedPlaces(rec.Places, rec.Left)
	if _, placed := places[dir]; !placed ||
		slices.Contains(slices.Concat(rec.Uncleared, rec.Unlisted, rec.InCheckout), dir) {
		return take, nil
	}
	links, err := rec.setupLinksNow(ctx, box, paths)
	if err != nil {
		return sandbox.MemoryTake{}, err
	}
	if row.behindLinks(paths, places, links)[dir] {
		return take, nil // the run put a link back where the setup had left one
	}
	if take.Web, err = streamShows(ctx, box, paths.Stream(), row.WebMarks); err != nil {
		return sandbox.MemoryTake{}, err
	}
	scrubber := newScrubber(scrub)
	sent := joinSentIndexes(row, rec, save)
	sent = slices.SortedFunc(slices.Values(sent), func(a, b sandbox.MemorySent) int { return cmp.Compare(a.Path, b.Path) })
	for i, f := range sent {
		scope, in := row.scopeOf(paths, f.Path)
		_, delivered := rec.Delivered[f.Path]
		if !in || scope.Dir != dir || delivered || !executorkeep.ValidHarnessPath(f.Path) || row.isStore(f.Path) ||
			row.isStoreSide(f.Path) || installedIn(rec.Installed, f.Path) || i > 0 && sent[i-1].Path == f.Path ||
			!utf8.ValidString(f.Content) || strings.ContainsRune(f.Content, 0) {
			continue
		}
		change := executorkeep.FileChange{Path: f.Path, Kind: scope.Kind, Format: row.formatOf(f.Path),
			Unloaded: row.unloaded(paths, f.Path), StateFile: row.stateFile(paths, f.Path)}
		if base, had := rec.Base[f.Path]; had {
			change.Base = rec.onStored(f.Path, base)
		}
		if !f.Removed {
			// SCRUBBED AS A TAKE SCRUBS IT, so what the log keeps of the save and what
			// the take reads of the same file are one text.
			content := redact.Secrets(scrubber.apply(f.Content))
			change.Captured, change.Digest = &content, executorkeep.FileDigest(content)
			change.Size, change.Executable = int64(len(content)), f.Executable
		}
		take.Changes = append(take.Changes, change)
	}
	return take, nil
}

// joinSentIndexes is the files of save with each index a launch may have cut in two as
// the one the seat stores, as the take of a job still running would read it
// ([memoryRead.leftIndexes]). Its helper sends both files of an index the box holds,
// so one that is not among them is gone, and says each note that is there.
func joinSentIndexes(row memoryStore, rec memoryLaunch, save sandbox.MemorySave) []sandbox.MemorySent {
	index := func(p string) (string, bool) {
		if at, more := row.moreOf(p); more {
			return at, !rec.delivers(p)
		}
		_, cut := row.moreFor(p)
		return p, cut
	}
	read := memoryRead{files: map[string]string{}, executable: map[string]bool{}}
	sent := map[string]bool{}
	out := slices.DeleteFunc(slices.Clone(save.Files), func(f sandbox.MemorySent) bool {
		at, cut := index(f.Path)
		if !cut {
			return false
		}
		sent[at] = true
		if !f.Removed {
			read.files[f.Path], read.executable[f.Path] = f.Content, f.Executable
		}
		return true
	})
	// AS THE HELPER JUDGES A REMOVAL: a note the launch restored that is not there, nor
	// behind a link that is.
	gone := func(p string) bool {
		_, restored := rec.Base[p]
		_, holds := read.files[p]
		return restored && !holds && !slices.ContainsFunc(save.There, func(at string) bool { return within(p, at) })
	}
	read.leftIndexes(row, rec, false, gone, func(at string) bool { return !sent[at] })
	for at := range sent {
		content, whole := read.files[at]
		if !whole && slices.Contains(read.tooLarge, at) {
			continue // the job's end names it
		}
		out = append(out, sandbox.MemorySent{Path: at, Content: content, Executable: read.executable[at], Removed: !whole})
	}
	return out
}

// TakeSavedMemory is [sandbox.MemorySaver]'s.
func (r *Runner) TakeSavedMemory(ctx context.Context, box sandbox.Sandbox, scrub []string, room sandbox.MemoryRoom,
	ended bool, saved map[string]*executorkeep.FileBase) (sandbox.MemoryTake, error) {
	box = homeFiles(box)
	row, on := memoryOf(r.harness.Name())
	if !on {
		return sandbox.MemoryTake{}, nil
	}
	take, err := r.takeRow(ctx, box, scrub, room, ended, row, saved)
	if dir, saves := r.SavedMemoryDir(); err == nil && saves && take.Launch != "" {
		if textsErr := r.takeTexts(ctx, box, PathsFor(box), dir, &take); textsErr != nil {
			log.WarnContext(ctx, "harness_memory_texts_untaken", "harness", r.harness.Name(), "detail", textsErr.Error())
		}
	}
	return take, err
}

// savedAs has rec's bases be what the job saved last: a file its box no longer held
// has none.
func (rec *memoryLaunch) savedAs(saved map[string]*executorkeep.FileBase) {
	for p, base := range saved {
		delete(rec.Stored, p) // the launch's, which the save took the place of
		if base == nil {
			delete(rec.Base, p)
			continue
		}
		if rec.Base == nil {
			rec.Base = map[string]executorkeep.FileBase{}
		}
		rec.Base[p] = *base
	}
}
