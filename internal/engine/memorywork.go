package engine

import (
	"cmp"
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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

	// unnamed is a run on a project whose name no brief may give.
	unnamed bool

	// others is every other name the chart knows a project by, as
	// [org.NormalizeScope] spells it: a label that is neither is nobody's.
	others map[string]bool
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
// A PROJECT AND THE REPOSITORIES ITS UNITS OWN ARE THE SAME WORK, whichever of them
// the item is on: a unit names its tracker project and code.repos the repositories
// it owns. An item on neither, a repository of another host say, is ordered by its
// seat's own project as well, and a turn on no item by that alone, though told it
// has none: the order costs nothing where it guesses wrong, a label written from a
// guess would.
func workOf(c *Company, seat *org.Role, turn *turnctx.Turn) memoryWork {
	var work memoryWork
	if turn != nil && turn.WorkItem != nil {
		if on := turn.WorkItem.Project; nameableProject(on) {
			work.project = on
		} else {
			work.unnamed = on != ""
		}
	}
	name := func(n string) {
		if n != "" && !work.is(n) {
			work.names = append(work.names, n)
		}
	}
	name(work.project)
	chart := codeOwners(c)
	if chart == nil {
		return work
	}
	units := map[*org.Unit]string{} // each unit's project, or the innermost above it that has one
	for _, u := range c.Org.Units {
		inheritProjects(units, u, "")
	}
	repos := map[string]string{} // each repository's, by its name
	if c.Config != nil {
		for _, r := range c.Config.Code.Repos {
			if u := chart.UnitByRef(r.Owner.Unit); u != nil && units[u] != "" {
				repos[r.Name] = units[u]
			}
		}
	}
	project := ""
	for _, p := range units {
		if work.is(p) {
			project = p
		}
	}
	for r, p := range repos {
		if project == "" && work.is(r) {
			project = p
		}
	}
	if project == "" && seat != nil {
		project = seat.Project
		if chain := chart.UnitChainFor(seat); len(chain) > 0 {
			project = cmp.Or(units[chain[len(chain)-1]], project)
		}
	}
	name(project)
	work.others = map[string]bool{}
	for _, r := range slices.Sorted(maps.Keys(repos)) {
		if org.NormalizeScope(repos[r]) == org.NormalizeScope(project) {
			name(r)
		} else {
			work.others[org.NormalizeScope(r)] = true
		}
	}
	for _, p := range units {
		work.others[org.NormalizeScope(p)] = p != ""
	}
	return work
}

// inheritProjects puts in projects the project of u and of every unit under it,
// one that names none having the one above it's.
func inheritProjects(projects map[*org.Unit]string, u *org.Unit, above string) {
	projects[u] = cmp.Or(u.Project, above)
	for _, c := range u.Children {
		inheritProjects(projects, c, projects[u])
	}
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
	unsorted := ""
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
		ordered, stop := executorkeep.OrderClaudeIndex(was, about)
		if ordered != was {
			mem.Files[i].Content, mem.Files[i].Stored = ordered, executorkeep.FileDigest(was)
		}
		unsorted = cmp.Or(unsorted, stop)
		logLaid(ctx, work, set, f.Path, ordered, stop == "", about)
	}
	mem.Note = prompts.MemoryOfRun(prompts.RunMemory{Project: work.project, Unnamed: work.unnamed, Unsorted: unsorted})
}

// logLaid logs what a run is laid of the index at at: how many of each group's
// notes it loads, and how many notes beside the index no line of it names, which
// no run is told of and nothing else shows.
func logLaid(ctx context.Context, work memoryWork, set executordomain.HarnessSet, at, ordered string, sorted bool,
	about func(file string) executorkeep.IndexedNote) {

	first, more := executorkeep.CutClaudeIndex(ordered)
	count := func(notes []string) (n [executorkeep.NoteOfAnother + 1]int) {
		for _, note := range notes {
			n[about(note).Standing]++
		}
		return n
	}
	listed := executorkeep.IndexNotes(ordered)
	loaded, all := count(executorkeep.IndexNotes(first)), count(listed)
	unnamed := 0
	for _, f := range set.Files {
		note, beside := strings.CutPrefix(f.Path, path.Dir(at)+"/")
		if beside && f.Path != at && !slices.Contains(listed, note) {
			unnamed++
		}
	}
	log.InfoContext(ctx, "harness_memory_index_laid", "seat", set.Handle, "harness", set.Harness, "index", at,
		"project", work.project, "ordered_by", strings.Join(work.names, ","), "sorted", sorted,
		"lines", strings.Count(first, "\n"), "chars", utf8.RuneCountInString(first),
		"lines_more", strings.Count(more, "\n"), "chars_more", utf8.RuneCountInString(more),
		"general_loaded", loaded[executorkeep.NoteGeneral], "general", all[executorkeep.NoteGeneral],
		"run_loaded", loaded[executorkeep.NoteOfRun], "run", all[executorkeep.NoteOfRun],
		"unclaimed_loaded", loaded[executorkeep.NoteUnclaimed], "unclaimed", all[executorkeep.NoteUnclaimed],
		"others_loaded", loaded[executorkeep.NoteOfAnother], "others", all[executorkeep.NoteOfAnother],
		"notes_unlisted", unnamed)
}

// standing is what a note naming projects is to w: of w's where one of them is,
// and another's only where the chart knows one of them.
func (w memoryWork) standing(projects []string) executorkeep.NoteStanding {
	switch {
	case len(projects) == 0:
		return executorkeep.NoteGeneral
	case slices.ContainsFunc(projects, w.is):
		return executorkeep.NoteOfRun
	case slices.ContainsFunc(projects, func(p string) bool { return w.others[org.NormalizeScope(p)] }):
		return executorkeep.NoteOfAnother
	}
	return executorkeep.NoteUnclaimed
}
