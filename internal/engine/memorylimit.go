package engine

import (
	"os"
	"runtime/debug"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/nodememory"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/testbinary"
)

// THE GO RUNTIME'S MEMORY LIMIT is this process's share of the node's memory,
// never the node's whole (internal/nodebudget's package doc says why, and how
// Gitlet's reserve keeps the same lines). Set where the runtime is built
// ([Engine.startNative]), once a process, as only then is it known whether
// this node serves git and how its lanes were sized; an explicit GOMEMLIMIT,
// "off" included, wins. docs/guides/deployment.md, "The engine's memory
// limit", says what an operator sees.

// gitletMemory is what a node serving Gitlet holds outside this process: the
// memory its lanes were sized by, what its git transfers and background work
// may hold of it (buildGitletHost), its transfer slots, the lines it kept
// beside Gitlet, and the memory that keeps its background's floor at those
// transfers (cache.MemoryNeeded), and the most read slots whose lanes keep
// that floor (gitproc.Pool.ProcessesHeld).
type gitletMemory struct {
	memory    nodememory.Memory
	git       int64
	transfers int
	lines     nodebudget.Lines
	needed    int64
	held      int
}

// figures is the division as an alarm gives it ([statelog.NodeMemory]).
func (m gitletMemory) figures() statelog.NodeMemory {
	return statelog.NodeMemory{Memory: m.memory.Bytes, Runtime: m.lines.Runtime, Answers: m.lines.Answers,
		PageCache: m.lines.PageCache, ReadLane: m.lines.ReadLane, Boxes: m.lines.Boxes, Rebuild: m.lines.Rebuild,
		Parent: m.lines.Parent, Programs: m.lines.Programs, Transfers: m.transfers, PerTransfer: gitproc.TransferMemory,
		Floor: cache.MaintenanceFloor(), Needed: m.needed}
}

// budgetNode is what this node's memory lines are computed from
// ([nodeshape.Node]), with how its page cache is sized, the runs its company
// makes on its host and whether a parent process stays beside it. Gitlet's reserve and the runtime's limit both
// read it.
func (e *Engine) budgetNode(boot *config.Bootstrap) nodebudget.Node {
	var runs []config.HostRun
	if held := e.hostRuns.Load(); held != nil {
		runs = *held
	}
	n := nodeshape.Node(e.profile, boot, e.cores)
	n.PageCacheSized, n.Runs, n.Parent = pageCacheSized(), runs, e.hasParent
	return n
}

// holdHostRuns keeps the kinds of run c makes in boxes on this node's host as
// the node's, once a process: the first company's, since the lines sized from
// them are (Gitlet's lanes are sized once, by its pool). A later company that
// places a heavier harness is told so ([Engine.boxesWanted]).
func (e *Engine) holdHostRuns(c *config.Company) {
	held := c.HostRuns()
	e.hostRuns.CompareAndSwap(nil, &held)
}

// explicitLimitSaid logs an explicit GOMEMLIMIT once a process.
var explicitLimitSaid sync.Once

// limitMemory sets the runtime's memory limit for the runtime being built: by
// what Gitlet holds and kept where it serves Gitlet, else by the node's memory
// read now less its page cache and its boxes' line (nodebudget.Limit). A node
// short of its boxes' floor is refused ([Engine.floorsHold]), and a Gitlet node
// short of its background's floor ([maintenanceFits]); an unreadable
// memory sets none and says so. In a test binary it applies a limit only where its case
// asks ([Options.setMemoryLimit], [SizedByTheMachine]): the suite runs many
// engines in one process, each sized by its case.
func (e *Engine) limitMemory(boot *config.Bootstrap, git *gitletMemory) error {
	var m nodememory.Memory
	var held, outside int64
	var lines nodebudget.Lines
	if git != nil {
		m, held, lines = git.memory, git.git, git.lines
	} else {
		var err error
		if m, err = nodememory.Read(); err != nil {
			log.Warn("engine_memory_limit_unset", "error", err)
			e.readingsBudget.Store(e.budgetNode(boot).UnsizedReadingBudget())
			e.keepLiveAdvances(boot, nodememory.Memory{}, nil)
			e.keepRestores(boot, nil)
			return nil
		}
		lines, _, _ = e.linesOn(boot, e.budgetNode(boot), m, false)
	}
	e.readingsBudget.Store(lines.ReadingBudget)
	outside = held + lines.Outside()
	f, err := e.floorsHold(boot, e.budgetNode(boot), m, lines, git)
	if err != nil {
		return err
	}
	e.boxMemory.Store(&boxMemory{memory: m.Bytes, engine: f.engine, from: m.From, gitlet: git != nil,
		room: e.runsRoom(boot, lines.Boxes)})
	e.keepLiveAdvances(boot, m, &lines)
	e.keepRestores(boot, &lines)
	limit := nodebudget.Limit(m.Bytes, outside)
	if v, ok := os.LookupEnv("GOMEMLIMIT"); ok {
		explicitLimitSaid.Do(func() {
			log.Info("engine_memory_limit_explicit", "GOMEMLIMIT", v, "would_set", limit,
				"memory", m.Bytes, "memory_from", m.From, "git_held", held, "outside", outside)
		})
		return nil
	}
	if limit == 0 {
		log.Warn("engine_memory_limit_unset", "error", "what the node holds outside the Go runtime is all of "+
			"its memory", "memory", m.Bytes, "memory_from", m.From, "git_held", held, "outside", outside)
		return nil
	}
	set := e.setMemoryLimit
	if set == nil {
		if testbinary.Running() && e.sizedByTheMachine == "" {
			return nil
		}
		set = debug.SetMemoryLimit
	}
	set(limit)
	log.Info("engine_memory_limit", "limit", limit, "memory", m.Bytes, "memory_from", m.From,
		"git_held", held, "outside", outside, "boxes", lines.Boxes)
	return nil
}

// linesOn is the lines a node of boot whose work is budget keeps on memory m,
// sized as it sizes them as it boots: beside Gitlet's lanes where it serves
// Gitlet ([gitletSized], its lanes sized by m as its pool sizes them), else at
// its live readings' first set. What it keeps beside Gitlet comes with them.
func (e *Engine) linesOn(boot *config.Bootstrap, budget nodebudget.Node, m nodememory.Memory, gitlet bool) (
	nodebudget.Lines, *gitletMemory, error) {
	if !gitlet {
		return budget.WithSets(m.Bytes, 0, 0), nil, nil
	}
	o := e.gitOptions(boot, budget)
	o.ReadMemory = func() (nodememory.Memory, error) { return m, nil }
	lanes, err := gitproc.SizeLanes(o)
	if err != nil {
		return nodebudget.Lines{}, nil, err
	}
	git := gitletSized(budget, lanes)
	return git.lines, &git, nil
}

// floorsHold refuses a node of boot whose work is budget that memory m cannot
// keep its floors on beside lines: its box line's ([floors.fit]) and, serving
// Gitlet as git sizes it, its background work's ([maintenanceFits]). It
// answers the floors.
func (e *Engine) floorsHold(boot *config.Bootstrap, budget nodebudget.Node, m nodememory.Memory,
	lines nodebudget.Lines, git *gitletMemory) (floors, error) {
	f := floorsOf(budget, boot, m, lines)
	if err := f.fit(boot); err != nil {
		return f, err
	}
	if git != nil {
		return f, maintenanceFits(boot, git, e.profile.Roles.Has(placement.RoleSeats))
	}
	return f, nil
}

// keepLiveAdvances makes the sets of stage buffers this node's live readings
// redact through, once a process, as many as [liveAdvancesSaid] counts, and
// logs them. Nothing on a node hosting no boxes.
func (e *Engine) keepLiveAdvances(boot *config.Bootstrap, m nodememory.Memory, lines *nodebudget.Lines) {
	budget := e.budgetNode(boot)
	if !budget.Work.Boxes {
		return
	}
	n, attrs := liveAdvancesSaid(m, lines, budget.LiveAdvancesAtMost, budget.LiveAdvancesAtMostBy)
	if e.stageSets.CompareAndSwap(nil, &stageSets{list: redact.NewStageBuffers(n), n: n}) {
		log.Info("engine_live_advances", attrs...)
	}
}

// keepRestores holds the sealed boxes this node restores at once to its lines'
// figure ([nodebudget.Lines.Restores]), once a process, or to one, its floor,
// where its memory was not read (no lines), and logs it. Nothing on a node
// sealing none.
func (e *Engine) keepRestores(boot *config.Bootstrap, lines *nodebudget.Lines) {
	budget := e.budgetNode(boot)
	if !budget.Work.Archives {
		return
	}
	n, by := 1, "memory"
	if lines != nil {
		n, by = lines.Restores, lines.RestoresBy
	}
	if e.boxRestores.CompareAndSwap(0, int64(n)) {
		log.Info("engine_box_restores", "restores", n, "bounded_by", by, "at_most", budget.RestoresAtMost,
			"at_most_by", budget.RestoresAtMostBy, "restore_bytes", executor.RestoreHeldBytes)
	}
}

// restoresAtOnce is how many sealed boxes this node restores at once
// (internal/sandbox's CoordinatorOptions.Restores): its lines' figure, one before
// they are sized.
func (e *Engine) restoresAtOnce() int { return int(max(1, e.boxRestores.Load())) }

// stageSets is the free list of a node's sets of stage buffers and how many
// it holds, the figure its memory lines counted.
type stageSets struct {
	list *redact.StageBuffers
	n    int
}

// liveAdvancesSaid is how many sets a node of m keeps, as many as its lines
// count ([nodebudget.Lines.LiveAdvances]) so the free list and the budget
// hold one figure, or one where the memory was not read (no lines: the first
// set, its floor); and what engine_live_advances says of them: how many, what
// bounded them, and where its memory did, what more memory would give.
func liveAdvancesSaid(m nodememory.Memory, lines *nodebudget.Lines, atMost int, atMostBy string) (int, []any) {
	n, by := 1, "memory"
	if lines != nil {
		n, by = lines.LiveAdvances, lines.LiveAdvancesBy
	}
	attrs := []any{"advances", n, "bounded_by", by, "at_most", atMost, "at_most_by", atMostBy,
		"set_bytes", redact.StageSetBytes(), "memory", m.Bytes}
	if lines != nil {
		attrs = append(attrs, "reading_budget", lines.ReadingBudget, "readings", lines.Readings,
			"readings_bounded_by", lines.ReadingsBy)
	}
	switch {
	case lines == nil:
		attrs = append(attrs, "detail", "the node's memory could not be read, so its live readings "+
			"redact through the one set its floors keep")
	case by == "memory":
		attrs = append(attrs, "past_floors", lines.PastFloors,
			"more_memory_for_one_more", lines.MoreForLiveAdvances(n+1),
			"more_memory_for_at_most", lines.MoreForLiveAdvances(atMost))
	}
	return n, attrs
}

// liveStageSets is the sets [Engine.keepLiveAdvances] made, nil before.
func (e *Engine) liveStageSets() *redact.StageBuffers {
	if s := e.stageSets.Load(); s != nil {
		return s.list
	}
	return nil
}
