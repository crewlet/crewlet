package executor

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// TestEveryRunnerDeclaresAPeakUpToTheKeptSession holds each runner's
// declaration to what the node budget reads off it: a measured release with
// points from a run that resumes nothing to the largest session a take keeps,
// on the measuring grid.
func TestEveryRunnerDeclaresAPeakUpToTheKeptSession(t *testing.T) {
	t.Parallel()
	grid := measuredPeak("", 0, 0, 0, 0, 0).Points
	for _, h := range Registered() {
		p := h.ResidentPeak()
		if p.Release == "" {
			t.Errorf("%s: measured points name no release", h.Name())
		}
		if len(p.Points) != len(grid) {
			t.Fatalf("%s: %d points, want the %d of the measuring grid", h.Name(), len(p.Points), len(grid))
		}
		for i, pt := range p.Points {
			if pt.Session != grid[i].Session || pt.Resident <= 0 {
				t.Errorf("%s: point %d is %+v, want a positive peak at %d bytes of session", h.Name(), i, pt, grid[i].Session)
			}
		}
		if p.ResumesUpTo < 0 || p.ResumesUpTo > executorkeep.SessionPlainMaxBytes {
			t.Errorf("%s: resumes up to %d bytes, outside 0 to the kept bound %d", h.Name(), p.ResumesUpTo,
				executorkeep.SessionPlainMaxBytes)
		}
		if last := p.Points[len(p.Points)-1].Session; last != executorkeep.SessionPlainMaxBytes {
			t.Errorf("%s: its points end at %d bytes, short of the kept bound %d", h.Name(), last,
				executorkeep.SessionPlainMaxBytes)
		}
	}
}

// EVERY PEAK WAS MEASURED ON A RELEASE ITS RUNNER DRIVES, as its profile's
// executor block names them: exactly the floor of a runner that drives one
// release, and for one that drives a series (Claude Code) a release of that
// series at or past every floor its own gates hold a run to, on which a run
// does all it does here. A floor or series moved past the curve turns this red
// until the curve is measured again.
//
// Mutation: declare Grok's curve on 2.0.14, Claude Code's on 2.1.300 (under
// its carry floor) or 2.2.0, or raise claudeCarryFloor to 2.1.331, and this is
// red.
func TestEveryPeakWasMeasuredOnAReleaseItsRunnerDrives(t *testing.T) {
	t.Parallel()
	gated := map[string]string{ClaudeCodeName: highestGateFloor(t, "claude")}
	for _, h := range Registered() {
		block, ok := harnessprofile.ExecutorOf(h.Name())
		release := h.ResidentPeak().Release
		switch {
		case !ok:
			t.Errorf("%s: no executor block in its profile names the releases it drives", h.Name())
		case block.Floor != "" && release != block.Floor:
			t.Errorf("%s: its peak was measured on %q, and its runner drives %s alone: measure it there",
				h.Name(), release, block.Floor)
		case block.Series == "":
		case gated[h.Name()] == "":
			t.Errorf("%s drives the %s series and names no gates' floor to hold its peak's release to",
				h.Name(), block.Series)
		case !strings.HasPrefix(release, block.Series+".") || !releaseAtLeast(release, gated[h.Name()]):
			t.Errorf("%s: its peak was measured on %q, outside the %s series at or past %s, its gates' "+
				"highest floor: measure it there", h.Name(), release, block.Series, gated[h.Name()])
		}
	}
}

// highestGateFloor is the highest release a const named …Floor holds in the
// runner's own files (those named prefix…, tests aside): the release past
// which every gate of a series runner is open.
func highestGateFloor(t *testing.T, prefix string) string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	highest := ""
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				v := spec.(*ast.ValueSpec)
				for i, id := range v.Names {
					if i >= len(v.Values) || !strings.HasSuffix(id.Name, "Floor") {
						continue
					}
					lit, ok := v.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					if floor, _ := strconv.Unquote(lit.Value); harnessprofile.Release(floor) == floor &&
						(highest == "" || !releaseAtLeast(highest, floor)) {
						highest = floor
					}
				}
			}
		}
	}
	if highest == "" {
		t.Fatalf("no file named %s… declares a release floor", prefix)
	}
	return highest
}

// TestAPeakNeverFallsAsTheSessionGrows: the curve read between and at the
// points is their upper envelope, so a measurement that came out lower at a
// larger session than at a smaller one never lowers the figure.
func TestAPeakNeverFallsAsTheSessionGrows(t *testing.T) {
	t.Parallel()
	p := ResidentPeak{Points: []PeakPoint{{0, 100}, {10, 300}, {20, 200}, {40, 500}}}
	for _, c := range []struct{ session, want int64 }{
		{0, 100}, {5, 200}, {10, 300}, {15, 300}, {20, 300}, {30, 400}, {40, 500}, {60, 700},
	} {
		if got := p.At(c.session); got != c.want {
			t.Errorf("At(%d) = %d, want %d", c.session, got, c.want)
		}
	}
	for _, h := range Registered() {
		r := New(h).ResidentPeak()
		last := r.Base()
		for at := int64(0); at <= executorkeep.SessionPlainMaxBytes; at += 4 << 20 {
			got := r.At(at)
			if got < last {
				t.Errorf("%s: %d MiB at %d MiB of session, below %d MiB at a smaller one", h.Name(), got>>20, at>>20, last>>20)
			}
			last = got
		}
		if r.Most() != r.At(executorkeep.SessionPlainMaxBytes) || r.Most() < r.Base() {
			t.Errorf("%s: most %d below base %d", h.Name(), r.Most(), r.Base())
		}
	}
}

// TestTheConceptPageListsEachRunnersDeclaredMemory: code-sandbox.md's table is
// what a person sizes a node by, so each row is the runner's declaration, its
// release and its MiB at each measured session.
//
// Mutation: change one declared point, and it goes red.
func TestTheConceptPageListsEachRunnersDeclaredMemory(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", "concepts", "code-sandbox.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := memoryRows(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range Names() {
		p := New(harnessNamed(name)).ResidentPeak()
		want := []string{fmt.Sprintf("[%s](#%s)", runnerSections[name], anchorOf(runnerSections[name])), p.Release}
		for _, pt := range p.Points {
			want = append(want, strconv.FormatInt(pt.Resident>>20, 10))
		}
		got, ok := rows[runnerSections[name]]
		if !ok {
			t.Errorf("%s has no row in the page's memory table", name)
			continue
		}
		if strings.Join(got, " | ") != strings.Join(want, " | ") {
			t.Errorf("%s's row is\n\t%q\nwant\n\t%q", name, got, want)
		}
	}
	if len(rows) != len(Names()) {
		t.Errorf("the memory table has %d rows for %d runners", len(rows), len(Names()))
	}
}

// memoryRows is the table under "### Each runner's memory", each row's
// cells by the runner's section title, thousands separators dropped.
func memoryRows(page string) (map[string][]string, error) {
	_, rest, ok := strings.Cut(page, "\n### Each runner's memory\n")
	if !ok {
		return nil, fmt.Errorf("code-sandbox.md has no \"Each runner's memory\" section")
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(line, "#") {
			break
		}
		if !strings.HasPrefix(line, "| [") {
			continue
		}
		var cells []string
		for _, c := range strings.Split(strings.Trim(line, "|"), "|") {
			cells = append(cells, strings.ReplaceAll(strings.TrimSpace(c), ",", ""))
		}
		title, _, _ := strings.Cut(strings.TrimPrefix(cells[0], "["), "]")
		rows[title] = cells
	}
	return rows, nil
}

// anchorOf is the anchor a heading of title renders, as the page's links
// write it.
func anchorOf(title string) string {
	return strings.ReplaceAll(strings.ToLower(title), " ", "-")
}

// TestAHarnessIsWeighedAtTheLargestSessionItResumes: a harness that resumes
// no session past a limit below the kept bound is weighed, at its most, at
// that limit; one that resumed every size measured, at the kept bound. Hermes
// declares the history its gate lets a resume load, under its client's frame
// (#2396).
//
// Mutation: weigh MostResumed at the kept bound whatever the limit, or drop
// Hermes's limit, and it goes red.
func TestAHarnessIsWeighedAtTheLargestSessionItResumes(t *testing.T) {
	t.Parallel()
	p := ResidentPeak{Points: []PeakPoint{{0, 100}, {10, 300}, {40, 600}}}
	if got := p.MostResumed(); got != p.Most() {
		t.Errorf("a harness resuming every size is weighed at %d at its most, want the kept bound's %d", got, p.Most())
	}
	p.ResumesUpTo = 20
	if got := p.MostResumed(); got != 400 {
		t.Errorf("a harness resuming up to 20 bytes is weighed at %d at its most, want 400", got)
	}
	hermes := New(Hermes{}).ResidentPeak()
	if hermes.ResumesUpTo != hermesResumeHistoryBytes || hermes.ResumesUpTo >= hermesResumeFrameBytes ||
		hermes.MostResumed() != hermes.At(hermesResumeHistoryBytes) {
		t.Errorf("Hermes resumes up to %d and is weighed at %d at its most, want %d, under its frame's %d, at %d",
			hermes.ResumesUpTo, hermes.MostResumed(), hermesResumeHistoryBytes, hermesResumeFrameBytes,
			hermes.At(hermesResumeHistoryBytes))
	}
}

// A COUNTED SESSION IS WEIGHED AT ITS OWN SIZE, held to the largest its harness
// resumes, and one nobody counted at that largest: a run never holds more than
// its harness resumes, nor is a session of unknown size weighed light.
//
// Mutations, each red: weigh past the resume bound, or weigh an uncounted
// session at the base.
func TestACountedSessionIsWeighedAtItsSizeHeldToWhatItsHarnessResumes(t *testing.T) {
	t.Parallel()
	p := ResidentPeak{Points: []PeakPoint{{0, 100}, {10, 300}, {40, 600}}, ResumesUpTo: 20}
	for plain, want := range map[int64]int64{0: 400, 5: 200, 10: 300, 20: 400, 30: 400} {
		if got := p.Resuming(plain); got != want {
			t.Errorf("a session of %d bytes is weighed at %d, want %d", plain, got, want)
		}
	}
}

// THE LARGEST SESSION A BUDGET HOLDS IS THE CURVE SOLVED FOR IT: the largest
// session whose run [ResidentPeak.At] weighs within the budget, and none larger,
// held to what the harness resumes. `box_line_short` names it as the largest
// session a node resumes.
//
// Mutations, each red: round down past what At keeps within, read the points
// rather than their envelope, or answer past what the harness resumes.
func TestTheLargestSessionWithinABudgetIsTheCurveSolvedForIt(t *testing.T) {
	t.Parallel()
	p := ResidentPeak{Points: []PeakPoint{{0, 100}, {10, 300}, {20, 200}, {40, 500}}, ResumesUpTo: 35}
	for _, c := range []struct{ budget, want int64 }{
		{99, 0}, {100, 0}, {200, 5}, {299, 9}, {300, 20}, {400, 30}, {500, 35}, {900, 35},
	} {
		if got := p.LargestWithin(c.budget); got != c.want {
			t.Errorf("LargestWithin(%d) = %d, want %d", c.budget, got, c.want)
		}
	}
	if got := (ResidentPeak{Points: []PeakPoint{{0, 100}, {100, 110}}}).LargestWithin(105); got != 59 {
		t.Errorf("on a segment rising a byte every ten, LargestWithin(105) = %d, want 59", got)
	}
	for _, h := range Registered() {
		r := New(h).ResidentPeak()
		for _, budget := range []int64{r.Base(), 512 << 20, 1 << 30, 2 << 30, 4 << 30} {
			s := r.LargestWithin(budget)
			if budget < r.Base() {
				if s != 0 {
					t.Errorf("%s: within %d bytes, under its one-turn peak, it names a session of %d", h.Name(),
						budget, s)
				}
				continue
			}
			if r.At(s) > budget {
				t.Errorf("%s: within %d bytes it names a session of %d, which it weighs at %d", h.Name(),
					budget, s, r.At(s))
			}
			if s < r.ResumeBound() && r.At(s+1) <= budget {
				t.Errorf("%s: within %d bytes it names a session of %d, yet one a byte larger fits", h.Name(),
					budget, s)
			}
		}
	}
}

// A RUN'S PEAK IN A CELL IS ITS HARNESS'S WITH WHAT THE CELL HOLDS FOR A JOB,
// at every session it may resume, and the declared curve is left as measured.
//
// Mutation: add it to the one-turn base alone, or to the declared points.
func TestAPeakInACellCountsWhatTheCellHoldsForAJob(t *testing.T) {
	t.Parallel()
	bare, _ := ResidentPeakOf(ClaudeCodeName)
	for _, cell := range []sandbox.Placement{sandbox.Direct, sandbox.Container} {
		on, ok := ResidentPeakOn(ClaudeCodeName, cell)
		if !ok {
			t.Fatal("claude-code declares no peak")
		}
		for _, session := range []int64{0, 10 << 20, 64 << 20, 200 << 20, bare.ResumeBound()} {
			if got, want := on.At(session), bare.At(session)+sandbox.JobMemory(cell); got != want {
				t.Errorf("%s, resuming %d bytes: %d, want %d", cell, session, got, want)
			}
		}
	}
	if sandbox.JobMemory(sandbox.Container) != 0 || sandbox.JobMemory(sandbox.Kubernetes) != 0 {
		t.Error("a cell that runs no supervisor is charged for one")
	}
	if again, _ := ResidentPeakOf(ClaudeCodeName); again.Base() != bare.Base() {
		t.Errorf("the declared base moved from %d to %d", bare.Base(), again.Base())
	}
	if _, ok := ResidentPeakOn("no such harness", sandbox.Direct); ok {
		t.Error("a harness nobody runs has a peak")
	}
}
