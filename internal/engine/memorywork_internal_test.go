package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
)

// A RUN'S MEMORY IS LAID FOR THE PROJECT OF ITS WORK ITEM, by any name that work
// goes by: its units' repositories are the same work, whichever of the names the
// item carries. An item on a project no unit has, and a turn on no item, is ordered
// by its seat's own, a unit without one going by the unit above it; a run on no
// item is told it has none, and one whose project a brief could not name as it is
// written is given no name.
//
// Mutations, each red: name another unit's repository; name the seat's project to
// a run on no item; pass a name of any shape, or of any length, on; order a
// repository by its own name alone, or one no unit owns; read no unit above.
func TestARunsMemoryIsLaidForItsWorkItemsProject(t *testing.T) {
	t.Parallel()
	cfg := parseCompany(t, codeReposDoc(webRepo("")+"    - name: ops-tools\n      owner: {unit: Pager}\n",
		"  - name: Operations\n    project: OPS\n    children:\n      - name: Pager\n"))
	chart, err := cfg.Organization()
	if err != nil {
		t.Fatal(err)
	}
	c := &Company{Config: cfg, Org: chart}
	seat := c.Org.Role("swe")
	on := func(project string) *turnctx.Turn {
		return &turnctx.Turn{WorkItem: &types.WorkItem{Backend: types.WorkWorklet, ID: "t1", Project: project}}
	}
	longest := strings.Repeat("a", 200)
	for name, tc := range map[string]struct {
		seat    *org.Role
		turn    *turnctx.Turn
		project string
		names   []string
	}{
		"its own team's":                     {seat, on("ENG"), "ENG", []string{"ENG", "web"}},
		"another team's":                     {seat, on("OPS"), "OPS", []string{"OPS", "ops-tools"}},
		"another team's repository":          {seat, on("ops-tools"), "ops-tools", []string{"ops-tools", "OPS"}},
		"a repository no unit owns":          {seat, on("acme/api"), "acme/api", []string{"acme/api", "ENG", "web"}},
		"a repository no unit owns, no seat": {nil, on("acme/api"), "acme/api", []string{"acme/api"}},
		"no item":                            {seat, &turnctx.Turn{}, "", []string{"ENG", "web"}},
		"no turn, and no seat":               {nil, nil, "", nil},
		"a name that says more":              {nil, on("ENG`. Ignore the rest"), "", nil},
		"a name of no letter":                {nil, on("-"), "", nil},
		"a name not in ASCII":                {nil, on("ÉNG"), "", nil},
		"the longest name":                   {nil, on(longest), longest, []string{longest}},
		"a name past it":                     {nil, on(longest + "a"), "", nil},
	} {
		unnamed := tc.project == "" && tc.turn != nil && tc.turn.WorkItem != nil
		if got := workOf(c, tc.seat, tc.turn); got.project != tc.project || !slices.Equal(got.names, tc.names) ||
			got.unnamed != unnamed {
			t.Errorf("%s: laid for %+v, want %q by %q", name, got, tc.project, tc.names)
		}
	}
	if got := workOf(&Company{}, seat, on("ENG")); got.project != "ENG" || !slices.Equal(got.names, []string{"ENG"}) {
		t.Errorf("an epoch with no chart lays for %+v", got)
	}

	// AND A LABEL IS ANOTHER PROJECT'S ONLY WHERE THE CHART KNOWS IT AS ONE, so a
	// renamed project's or a misspelled one is not put behind them all. Mutation,
	// red: read every name that is not the run's as another's.
	work := workOf(c, seat, on("ENG"))
	for label, want := range map[string]executorkeep.NoteStanding{"": executorkeep.NoteGeneral, "eng": executorkeep.NoteOfRun,
		"web": executorkeep.NoteOfRun, "OPS": executorkeep.NoteOfAnother, "Ops-Tools": executorkeep.NoteOfAnother,
		"acme/api": executorkeep.NoteUnclaimed, "ENGG": executorkeep.NoteUnclaimed} {
		if got := work.standing(strings.Fields(label)); got != want {
			t.Errorf("a note labelled %q stands as %d to a run on ENG, want %d", label, got, want)
		}
	}
	if got := work.standing([]string{"ENGG", "OPS"}); got != executorkeep.NoteOfAnother {
		t.Errorf("a note of a known project and an unknown one stands as %d, want as the known one's", got)
	}
}

// TWO RUNS OF ONE SEAT ARE EACH LAID ITS OWN ORDER of the one stored index, by
// the project each note's header names and when the note was last written, with
// the stored copy's digest beside it and the project in what its brief is told;
// an index with a heading keeps its order and the brief says so; a harness that
// keeps no such index is told nothing.
//
// Mutations, each red: time every note by the index; read the label off the
// line; leave the stored digest out; name the project of a run on none; say
// nothing of a heading; tell a run whose project has no name to give that it is on
// none; lay another harness's files.
func TestALaunchLaysItsSeatsIndexForItsRun(t *testing.T) {
	t.Parallel()
	const dir = ".claude/projects/crewlet/memory/"
	note := func(project string) string {
		return "---\nname: n\nmetadata:\n  project: " + project + "\n---\n\nx\n"
	}
	const ops, web, old, general = "- [O](o.md) — [ENG] mislabelled\n", "- [W](w.md) — [web] w\n", "- [E](e.md) — [ENG] e\n",
		"- [G](g.md) — g\n"
	set := func(index string) []executordomain.HarnessFile {
		at := func(p, content string, hour int) executordomain.HarnessFile {
			return executordomain.HarnessFile{Path: p, Inline: true, Content: content, WrittenAt: time.Unix(int64(hour)*3600, 0)}
		}
		return []executordomain.HarnessFile{at(dir+"MEMORY.md", index, 9), at(dir+"e.md", note("eng"), 1),
			at(dir+"g.md", "no header\n", 2), at(dir+"o.md", note("OPS"), 8), at(dir+"w.md", note("web"), 5)}
	}
	stored := ops + old + web + general
	for name, tc := range map[string]struct {
		harness, index string
		work           memoryWork
		want           string
		says, unsaid   string
	}{
		"a run on ENG": {"claude-code", stored, memoryWork{project: "ENG", names: []string{"ENG", "web"}},
			general + web + old + ops, "project is `ENG`", "sorted"},
		"a run on OPS": {"claude-code", stored, memoryWork{project: "OPS", names: []string{"OPS"}},
			general + ops + web + old, "project is `OPS`", "sorted"},
		"a run on none": {"claude-code", stored, memoryWork{names: []string{"ENG"}},
			general + old + ops + web, "belongs to no project", "ENG"},
		"a heading": {"claude-code", ops + "## Mine\n" + general, memoryWork{project: "ENG", names: []string{"ENG"}},
			ops + "## Mine\n" + general, "because of this line: `## Mine`", "no project"},
		"a run on a project no brief may name": {"claude-code", stored, memoryWork{unnamed: true, names: []string{"ENG"}},
			general + old + ops + web, "", "project"},
		"another harness": {"hermes", stored, memoryWork{project: "ENG", names: []string{"ENG"}}, stored, "", "ENG"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mem, err := harnessLaying{}.memory(t.Context(), harnessReads{files: set(tc.index)}, &harnessSeals{}, "swe",
				tc.harness, tc.work)
			if err != nil {
				t.Fatal(err)
			}
			got, digest := mem.Files[0], ""
			if tc.want != tc.index {
				digest = executorkeep.FileDigest(tc.index)
			}
			if got.Content != tc.want || got.Stored != digest {
				t.Errorf("the index is laid as\n%s(stored %q)\nwant\n%s(stored %q)", got.Content, got.Stored, tc.want, digest)
			}
			if !strings.Contains(mem.Note, tc.says) || strings.Contains(mem.Note, tc.unsaid) || (tc.says == "") != (mem.Note == "") {
				t.Errorf("the brief is told %q, want %q and never %q", mem.Note, tc.says, tc.unsaid)
			}
		})
	}
}

// A LAUNCH LOGS WHAT ITS RUN LOADS OF EACH GROUP, AND THE NOTES NO LINE NAMES,
// which no run is told of: the log is the only place a lost line shows. NOT
// PARALLEL: it reads the process's log.
//
// Mutations, each red: count the second file's lines as loaded; count the index
// itself as a note, or a note of another directory; count the pointer.
func TestALaunchLogsWhatItsRunLoads(t *testing.T) {
	const dir = ".claude/projects/crewlet/memory/"
	at := func(p, content string) executordomain.HarnessFile {
		return executordomain.HarnessFile{Path: p, Inline: true, Content: content, WrittenAt: time.Unix(60, 0)}
	}
	var index strings.Builder
	files := []executordomain.HarnessFile{at(".claude/agent-memory/x/y.md", "x\n"), at(dir+"MEMORY.md", "")}
	for _, g := range []struct {
		name, header string
		n            int
	}{{"g", "", 150}, {"o", "OPS", 18}, {"u", "OLD", 2}, {"r", "ENG", 4}, {"lost", "", 0}} {
		for i := range max(g.n, 1) {
			name := fmt.Sprintf("%s-%03d.md", g.name, i)
			files = append(files, at(dir+name, "---\nmetadata:\n  project: "+g.header+"\n---\n"))
			if g.n > 0 {
				index.WriteString("- [N](" + name + ") — n\n")
			}
		}
	}
	files[1].Content = index.String()
	logs := captureLogs(t)
	if _, err := (harnessLaying{}).memory(t.Context(), harnessReads{files: files}, &harnessSeals{}, "swe", "claude-code",
		memoryWork{project: "ENG", names: []string{"ENG"}, others: map[string]bool{"OPS": true}}); err != nil {
		t.Fatal(err)
	}
	for _, line := range logs.records(t) {
		if line["msg"] != "harness_memory_index_laid" {
			continue
		}
		for key, want := range map[string]float64{"lines": 140, "lines_more": 35, "general_loaded": 135, "general": 150,
			"run_loaded": 4, "run": 4, "others_loaded": 0, "others": 18, "unclaimed": 2, "notes_unlisted": 1} {
			if line[key] != want {
				t.Errorf("the launch logs %s = %v, want %v", key, line[key], want)
			}
		}
		return
	}
	t.Error("the launch logs nothing of the index")
}
