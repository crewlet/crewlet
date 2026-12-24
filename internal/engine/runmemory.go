package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// runMemory is [mcpbridge.Session.Memory] for job of run turnID: the coordinator's
// save of the notes in dir, as a seat's set names it. THE BOX NAMES EVERY FILE FROM
// THAT DIRECTORY, so no save reaches another of the seat's, and a path that leaves it
// is none a set may hold.
func (e *Engine) runMemory(turnID, job, dir string) func(context.Context, mcpbridge.MemorySave) (
	mcpbridge.MemorySaved, error) {

	return func(ctx context.Context, in mcpbridge.MemorySave) (mcpbridge.MemorySaved, error) {
		rt := e.sandbox.Load()
		if rt == nil || rt.coordinator == nil {
			return mcpbridge.MemorySaved{}, fmt.Errorf("%w: this node runs no box", sandbox.ErrMemoryNotSaved)
		}
		save := sandbox.MemorySave{Files: make([]sandbox.MemorySent, len(in.Files))}
		for i, f := range in.Files {
			save.Files[i] = sandbox.MemorySent{Path: dir + "/" + f.Path, Content: f.Content, Executable: f.Executable,
				Removed: f.Removed}
		}
		if len(in.Handed) > 0 {
			save.Handed = make(map[string]sandbox.MemoryHanded, len(in.Handed))
			for path, h := range in.Handed {
				save.Handed[dir+"/"+path] = sandbox.MemoryHanded(h)
			}
		}
		if len(in.Deleted) > 0 {
			save.Deleted = make(map[string]int64, len(in.Deleted))
			for path, at := range in.Deleted {
				save.Deleted[dir+"/"+path] = at
			}
		}
		for _, t := range in.Past {
			save.Past = append(save.Past, sandbox.MemoryText{Path: dir + "/" + t.Path, Digest: t.Digest})
		}
		for _, path := range in.There {
			save.There = append(save.There, dir+"/"+path)
		}
		save.Waits = in.Waits
		saved, err := rt.coordinator.SaveMemory(ctx, turnID, job, save)
		if err != nil {
			return mcpbridge.MemorySaved{}, err
		}
		var out mcpbridge.MemorySaved
		for _, s := range saved.Standing {
			out.Standing = append(out.Standing, mcpbridge.MemoryStanding{Path: strings.TrimPrefix(s.Path, dir+"/"),
				Wrote: s.Wrote, Stored: s.Stored, Content: s.Content, Deleted: s.Deleted, Unkept: s.Unkept,
				NoRoom: s.NoRoom, Lines: s.Lines})
		}
		for _, path := range saved.Later {
			out.Later = append(out.Later, strings.TrimPrefix(path, dir+"/"))
		}
		return out, nil
	}
}
