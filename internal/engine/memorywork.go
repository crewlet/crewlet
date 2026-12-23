package engine

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// memoryWork is the work a run's memory is laid for: the project a note of it
// is labelled with, "" for a run of none, and every name a label may give it by.
type memoryWork struct {
	project string
	names   []string
}

// memoryProjectMax is the longest name a brief gives: past any tracker's key and
// any repository's path, and short of a paragraph.
const memoryProjectMax = 200

// nameableProject reports whether a brief may name project as the label to
// write: the keys and repository paths every tracker gives, which YAML and an
// index's line carry as they are, and no text somebody could speak through.
func nameableProject(project string) bool {
	if project == "" || len(project) > memoryProjectMax || strings.ContainsRune("._/-", rune(project[0])) {
		return false
	}
	return !strings.ContainsFunc(project, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("._/-", r)
	})
}

// workOf is what seat's turn is laid its memory for: the project of the one work
// item the turn is charged to, set at dispatch, so every launch of a turn lays
// one order.
//
// THE REPOSITORIES OF ITS UNITS ARE THE SAME WORK: a unit names its tracker
// project and code.repos the repositories it owns, so a note labelled with
// either is of the run. A turn on no item is ordered by its seat's own project,
// and told it has none: the order costs nothing where it guesses wrong, a label
// written from a guess would.
func workOf(c *Company, seat *org.Role, turn *turnctx.Turn) memoryWork {
	var work memoryWork
	if turn != nil && turn.WorkItem != nil && nameableProject(turn.WorkItem.Project) {
		work.project = turn.WorkItem.Project
	}
	chart := codeOwners(c)
	name := work.project
	if name == "" && chart != nil && seat != nil {
		name = seat.Project
		for _, u := range chart.UnitChainFor(seat) {
			name = cmp.Or(u.Project, name) // the innermost unit's that names one
		}
	}
	if name == "" {
		return work
	}
	work.names = []string{name}
	if chart == nil || c.Config == nil {
		return work
	}
	for _, r := range c.Config.Code.Repos {
		if u := chart.UnitByRef(r.Owner.Unit); u != nil && org.NormalizeScope(u.Project) == org.NormalizeScope(name) {
			work.names = append(work.names, r.Name)
		}
	}
	return work
}

// is reports whether label names w's project.
func (w memoryWork) is(label string) bool {
	return slices.ContainsFunc(w.names, func(n string) bool { return strings.EqualFold(n, label) })
}

// orderedFor lays mem, set as opened, for work: each index of notes that name
// their projects is ordered for it ([executorkeep.OrderClaudeIndex]), and the
// brief told the project, and of an index whose order had to stand. Nothing for
// a harness that keeps no such index.
func orderedFor(ctx context.Context, work memoryWork, set executordomain.HarnessSet, mem *sandbox.HarnessMemory) {
	if !executor.LabelsMemory(set.Harness) {
		return
	}
	content, written := make(map[string]string, len(mem.Files)), make(map[string]time.Time, len(mem.Files))
	for i, f := range mem.Files {
		content[f.Path], written[f.Path] = f.Content, set.Files[i].WrittenAt
	}
	unsorted := false
	for i, f := range set.Files {
		if !executor.IsMemoryIndex(set.Harness, f.Path) {
			continue
		}
		about := func(file string) executorkeep.IndexedNote {
			at := path.Join(path.Dir(f.Path), file)
			return executorkeep.IndexedNote{Standing: work.standing(executorkeep.NoteProjects(content[at])),
				Written: written[at]}
		}
		was := mem.Files[i].Content
		ordered, sorted := executorkeep.OrderClaudeIndex(was, about)
		if ordered != was {
			mem.Files[i].Content, mem.Files[i].Stored = ordered, executorkeep.FileDigest(was)
		}
		unsorted = unsorted || !sorted
		first, more := executorkeep.CutClaudeIndex(ordered)
		log.InfoContext(ctx, "harness_memory_index_laid", "seat", set.Handle, "harness", set.Harness, "index", f.Path,
			"project", work.project, "ordered_by", strings.Join(work.names, ","), "sorted", sorted,
			"lines", strings.Count(first, "\n"), "lines_more", strings.Count(more, "\n"))
	}
	mem.Note = prompts.MemoryOfRun(work.project, unsorted)
}

// standing is what a note naming projects is to w: of w's where one of them is.
func (w memoryWork) standing(projects []string) executorkeep.NoteStanding {
	switch {
	case len(projects) == 0:
		return executorkeep.NoteGeneral
	case slices.ContainsFunc(projects, w.is):
		return executorkeep.NoteOfRun
	}
	return executorkeep.NoteOfAnother
}
