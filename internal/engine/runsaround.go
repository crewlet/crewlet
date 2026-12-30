package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The runs in flight around an executor's run, as it sees and waits on them
// (ADR-0176): the read its launch's brief lists and `list_runs` answers, which answers
// a colleague's sessions too (seatsessions.go), and the park `wait_for_run` records,
// answered by this node once the run waited for leaves its seat's slots (runwaits.go).
// Every refusal is decided here, on the rows; the tools only word the call.

// runsDesk is the engine's [builtin.RunsDesk] and the runner's
// [runner.RunsAround], over this node's sandbox runtime as it stands at each
// call.
type runsDesk struct {
	engine *Engine
	tools  []tools.Callable

	// links is the references of the items linked to an item; nil is the
	// engine's tracker ([runsDesk.linkedTo]), and a case hands its own.
	links func(ctx context.Context, item types.WorkItem) []string

	// tree is which of some tasks are under the same top-level task as one; nil is
	// the engine's tracker's ([runsDesk.treeOf]), and a case hands its own.
	tree func(ctx context.Context, q worklet.SameTreeQuery) (map[string]worklet.TreeTask, error)

	// item is the item a reference names and its title; nil is the engine's own
	// ([Engine.itemOfRef]), and a case hands its own.
	item func(ctx context.Context, ref string) (*types.WorkItem, string)

	// ended is the seat's turns that ended meanwhile; nil is the executor log
	// ([runsDesk.endedSince]), and a case hands its own.
	ended func(ctx context.Context, ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error)
}

var (
	_ builtin.RunsDesk  = (*runsDesk)(nil)
	_ runner.RunsAround = (*runsDesk)(nil)
)

// newRunsDesk is the desk and its two tools, nil without an engine.
func newRunsDesk(e *Engine) *runsDesk {
	if e == nil {
		return nil
	}
	d := &runsDesk{engine: e}
	for _, tool := range builtin.NewRunTools(d) {
		d.tools = append(d.tools, tool)
	}
	return d
}

// Tools is the two tools a run is offered while runs are in flight around it.
func (d *runsDesk) Tools() []tools.Callable { return d.tools }

// maxRunTitleRunes bounds the title a run is listed by: the first line of what
// its turn was asked, cut at A HUNDRED AND TWENTY characters, a line of a list
// a launch's brief carries whole, beside up to a seat's cap of others; the
// whole ask is the other run's own.
const maxRunTitleRunes = 120

// runCallOutcome is what became of one call of the run tools, the
// [metrics.SeatRunCalls] counter's `outcome`: listed, waited, resumed, failed,
// or refused for a [builtin.RunRefusal] ("refused_" and its reason).
type runCallOutcome string

const (
	runListed  runCallOutcome = "listed"
	runWaited  runCallOutcome = "waited"
	runResumed runCallOutcome = "resumed"
	runFailed  runCallOutcome = "failed"
)

// refusedOutcome is the outcome of a call refused for reason.
func refusedOutcome(reason builtin.RunRefusal) runCallOutcome {
	return runCallOutcome("refused_" + string(reason))
}

// runCallOutcomes is every outcome but a refusal's.
var runCallOutcomes = []runCallOutcome{runListed, runWaited, runResumed, runFailed}

// Valid reports whether o is one this build counts.
func (o runCallOutcome) Valid() bool {
	if slices.Contains(runCallOutcomes, o) {
		return true
	}
	reason, ok := strings.CutPrefix(string(o), "refused_")
	return ok && builtin.RunRefusal(reason).Valid()
}

// runCallTool is the counter's `tool`: one of the two, or the engine's answer
// to a wait.
type runCallTool string

const (
	runToolList   runCallTool = runCallTool(builtin.ListRunsTool)
	runToolWait   runCallTool = runCallTool(builtin.WaitForRunTool)
	runToolAnswer runCallTool = "wait_answered"
)

// runCallTools is every `tool` the counter counts.
var runCallTools = []runCallTool{runToolList, runToolWait, runToolAnswer}

// Valid reports whether t is one this build counts.
func (t runCallTool) Valid() bool { return slices.Contains(runCallTools, t) }

// count counts one call ([metrics.SeatRunCalls]) and says it, refusals at INFO
// with the reason and the runs named.
func (d *runsDesk) count(ctx context.Context, tool runCallTool, outcome runCallOutcome, caller, target string,
	err error) {
	if !tool.Valid() || !outcome.Valid() {
		log.ErrorContext(ctx, "seat_run_outcome_unknown", "tool", string(tool), "outcome", string(outcome))
		return
	}
	d.engine.metrics.Add(metrics.SeatRunCalls, 1, metrics.Attrs{"tool": string(tool), "outcome": string(outcome)})
	attrs := []any{"tool", string(tool), "outcome", string(outcome), "turn_id", caller, "target", target}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	log.InfoContext(ctx, "seat_run_call", attrs...)
}

// refuse is the refusal of a call of tool for reason, said as said.
func (d *runsDesk) refuse(ctx context.Context, tool runCallTool, caller, target string, reason builtin.RunRefusal,
	said string) error {
	d.count(ctx, tool, refusedOutcome(reason), caller, target, nil)
	return &builtin.RunRefused{Reason: reason, Said: said}
}

// aroundRun is one run in flight around a run, and how it bears on that
// run's work: "" for a run of its own seat, a [prompts.RunRelation] for
// another seat's, with its item's title where that item is under the same
// top-level one.
type aroundRun struct {
	run      sandbox.PendingRun
	relation prompts.RunRelation
	title    string
}

// rank is where a stands among the runs around a run: its own seat's first, then other
// seats' on its work, then those on other work under the same top-level item.
func (a aroundRun) rank() int {
	switch a.relation {
	case "":
		return 0
	case prompts.RelationSameTopLevelItem:
		return 2
	}
	return 1
}

// runsAround is turnID's run and every run in flight around it, by turn id:
// every other run of its seat; other seats' on its work item, in its conversation,
// on an item linked to its item, on what it created or wrote or having created or
// written its item or conversation ([sandbox.RunsOn.Finds]); and, in the room those
// leave of [sandbox.MaxRunsAround], other seats' on other work under the same top-level
// item ([runsDesk.treeOf]). ONE LISTING of the fleet's runs, never one per seat, nor a
// log read per run. A nil caller is a run with no row, or a node with no sandbox runtime.
func (d *runsDesk) runsAround(ctx context.Context, turnID string) (*sandbox.PendingRun, map[string]aroundRun,
	error) {
	rt := d.engine.sandbox.Load()
	if rt == nil {
		return nil, nil, nil
	}
	caller, found, err := rt.pending.Get(ctx, turnID)
	if err != nil || !found {
		return nil, nil, err
	}
	runs, err := rt.pending.ListActive(ctx)
	if err != nil {
		return nil, nil, err
	}
	runs = slices.DeleteFunc(runs, func(run sandbox.PendingRun) bool { return !inFlight(run, turnID) })
	out := make(map[string]aroundRun)
	var others []sandbox.PendingRun
	var refs []string
	for _, run := range runs {
		if run.AgentHandle == caller.AgentHandle {
			out[run.TurnID] = aroundRun{run: run}
			continue
		}
		others, refs = append(others, run), append(refs, refOf(run))
	}
	on, tree := d.workOf(ctx, caller), d.treeOf(ctx, caller.WorkItem, refs)
	var near, beside []aroundRun
	for _, run := range others {
		task, under := tree[refOf(run)]
		switch {
		case on.Finds(run):
			near = append(near, aroundRun{run: run, relation: relationOf(caller, run, on), title: task.Title})
		case under:
			beside = append(beside, aroundRun{run: run, relation: prompts.RelationSameTopLevelItem, title: task.Title})
		}
	}
	shown := slices.Concat(near, beside)
	for _, a := range shown[:min(len(shown), sandbox.MaxRunsAround)] {
		out[a.run.TurnID] = a
	}
	return &caller, out, nil
}

// refOf is the reference of the item run is charged to, "" for none.
func refOf(run sandbox.PendingRun) string {
	if run.WorkItem == nil {
		return ""
	}
	return run.WorkItem.Ref()
}

// inFlight reports whether run is one a run of turn other than it is shown: in a
// stage, how it ended not yet said. A STOPPED OR LOST RUN'S ending is decided before
// its box is read for its end, and it stays in flight until its row owes that end or
// the log has it, when it is told as ended ([runsDesk.Meanwhile]).
func inFlight(run sandbox.PendingRun, turn string) bool {
	said := len(run.OwedEnd) > 0 || run.EndRecorded
	return run.TurnID != turn && !said && sandbox.StageOf(run) != ""
}

// workOf is the work other seats' runs are found on for caller's run: its
// item and the items the tracker links to it, its conversation where that is
// one two seats can share (never a schedule's, which each seat it fans out to
// works on its own, nor an event's own fallback), and what its calls created
// or wrote, as its row keeps it ([sandbox.PendingRun.WroteKeys]): no read
// beyond the row runsAround holds.
func (d *runsDesk) workOf(ctx context.Context, caller sandbox.PendingRun) sandbox.RunsOn {
	on := sandbox.RunsOn{Wrote: caller.WroteKeys}
	if kind := conversationKind(caller.ConversationKey); kind != "" && kind != "schedule" {
		on.Conversation = caller.ConversationKey
	}
	if caller.WorkItem != nil {
		on.Item, on.Linked = caller.WorkItem.Ref(), d.linkedTo(ctx, *caller.WorkItem)
	}
	return on
}

// relationOf is how run, another seat's found on the work on names, bears on
// caller's: the same item first, then the same conversation, then work
// caller's calls wrote, then run's calls having written caller's work, else an
// item linked to caller's. A write names the work more nearly than a link.
func relationOf(caller, run sandbox.PendingRun, on sandbox.RunsOn) prompts.RunRelation {
	switch {
	case caller.WorkItem != nil && run.WorkItem != nil && run.WorkItem.Ref() == caller.WorkItem.Ref():
		return prompts.RelationSameItem
	case on.Conversation != "" && run.ConversationKey == on.Conversation:
		return prompts.RelationSameConversation
	case on.OnWritten(run):
		return prompts.RelationOnWhatYouWrote
	case on.WrittenBy(run):
		return prompts.RelationWroteWhatYouAreOn
	}
	return prompts.RelationLinkedItem
}

// treeOf is which of refs, items by reference, are other tasks under the same top-level task
// as item, by reference: Worklet's alone, which keeps that tree here. None for a run on no
// such task; and where the read fails, which is said, and the run is told of the runs on its
// own work alone.
func (d *runsDesk) treeOf(ctx context.Context, item *types.WorkItem, refs []string) map[string]worklet.TreeTask {
	if item == nil || item.Backend != types.WorkWorklet || item.ID == "" {
		return nil
	}
	var ids []string
	for _, ref := range refs {
		backend, id, _ := strings.Cut(ref, ":")
		if types.WorkBackend(backend) == types.WorkWorklet && id != item.ID && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	read := d.tree
	if read == nil {
		halves, ok := d.engine.trackerUsedOrNot()
		if !ok {
			return nil
		}
		read = halves.reader.SameTree
	}
	out := map[string]worklet.TreeTask{}
	for among := range slices.Chunk(ids, worklet.MaxSameTree) {
		tasks, err := read(ctx, worklet.SameTreeQuery{Of: item.ID, Among: among,
			Fresh: statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)}})
		if err != nil {
			log.WarnContext(ctx, "seat_run_tree_unread", "item", item.ID, "error", err.Error(),
				"detail", "which work is under the same top-level item as the run's could not be read, so it is "+
					"told of no run there")
			return nil
		}
		for id, task := range tasks {
			out[types.WorkItem{Backend: types.WorkWorklet, ID: id}.Ref()] = task
		}
	}
	return out
}

// maxLinkedItems bounds the items linked to a run's item whose runs it is
// shown: SIXTEEN, the item's own dependencies, links and duplicates. An item
// linked to more is a hub, an epic, whose links name the work around it
// rather than this run's.
const maxLinkedItems = 16

// linkedKinds are the relations an item's runs are related by: a dependency,
// an untyped link and a duplicate; never a page's or an atlas entry's.
var linkedKinds = []worklet.RelationKind{worklet.RelationWaitingOn, worklet.RelationLinked,
	worklet.RelationDuplicates}

// linkedTo is the references of the items the tracker links item to, either
// way, at most [maxLinkedItems]: the engine's own tracker's alone, which keeps
// its links; none where the read fails, which is said, and the run is shown
// the runs on its own item and conversation.
func (d *runsDesk) linkedTo(ctx context.Context, item types.WorkItem) []string {
	if d.links != nil {
		return d.links(ctx, item)
	}
	if item.Backend != types.WorkWorklet || item.ID == "" {
		return nil
	}
	halves, ok := d.engine.trackerUsedOrNot()
	if !ok {
		return nil
	}
	detail, err := halves.reader.Task(ctx, item.ID, worklet.DetailWants{Links: true},
		statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	if err != nil {
		log.WarnContext(ctx, "seat_run_links_unread", "item", item.ID, "error", err.Error(),
			"detail", "the items linked to the run's item could not be read, so it is shown no run on them")
		return nil
	}
	var out []string
	for _, link := range detail.Links {
		ref := types.WorkItem{Backend: types.WorkWorklet, ID: link.Other}.Ref()
		if slices.Contains(linkedKinds, link.Kind) && link.Other != "" && !slices.Contains(out, ref) &&
			len(out) < maxLinkedItems {
			out = append(out, ref)
		}
	}
	return out
}

// seatRuns is [runsDesk.runsAround] as runs alone, by turn id.
func (d *runsDesk) seatRuns(ctx context.Context, turnID string) (*sandbox.PendingRun,
	map[string]sandbox.PendingRun, error) {
	caller, around, err := d.runsAround(ctx, turnID)
	if caller == nil || err != nil {
		return caller, nil, err
	}
	out := make(map[string]sandbox.PendingRun, len(around))
	for turn, a := range around {
		out[turn] = a.run
	}
	return caller, out, nil
}

// Around is every other run in flight around turn's, in [aroundRun.rank]'s order and each
// oldest first, as [aroundOf] shows it to turn's run, with its item's title where turn may
// read the tracker for whom it works for.
func (d *runsDesk) Around(ctx context.Context, turn *turnctx.Turn) ([]prompts.RunAround, error) {
	caller, runs, err := d.runsAround(ctx, turn.RunID)
	if err != nil {
		d.count(ctx, runToolList, runFailed, turn.RunID, "", err)
		return nil, fmt.Errorf("engine: reading the runs around run %s: %w", turn.RunID, err)
	}
	if caller == nil {
		return nil, nil
	}
	ordered := make([]aroundRun, 0, len(runs))
	for _, run := range runs {
		ordered = append(ordered, run)
	}
	slices.SortFunc(ordered, func(a, b aroundRun) int {
		if rank := cmp.Compare(a.rank(), b.rank()); rank != 0 {
			return rank
		}
		if c := a.run.CreatedAt.Compare(b.run.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.run.TurnID, b.run.TurnID)
	})
	titled := slices.ContainsFunc(ordered, func(a aroundRun) bool { return a.title != "" }) && d.readsWork(ctx, turn)
	out := make([]prompts.RunAround, 0, len(ordered))
	for _, run := range ordered {
		line := d.aroundOf(*caller, run.run)
		line.Relation = run.relation
		if titled {
			line.ItemTitle = run.title
		}
		out = append(out, line)
	}
	if len(out) > 0 {
		d.count(ctx, runToolList, runListed, turn.RunID, "", nil)
	}
	return out, nil
}

// Meanwhile is the turns of turnID's seat that ended since that turn first read
// its conversation, in it or on its work item: WHOEVER ASKED FOR EACH, since a
// seat's own work is never withheld from it, with whom it worked for as its end
// recorded it. BUT NONE THAT HOLDS AN EMAIL THIS RUN'S TURN MAY NOT SEE, but
// for one that only wrote emails, for the same as this run
// ([executordomain.HeadSight]), or that person would have it written twice; and
// what the others hold is on the run's row before it is told. NOR, FOR A RUN THAT A
// MEET STARTED ELSEWHERE ([sandbox.ConversationBase.Elsewhere]), one whose work came with
// other words from outside the company. None for a run with no row, nor where the company
// keeps no session, whose turns are told of no other's end. A run whose first launch read
// no conversation asks from when its work began ([takenUpAt]).
func (d *runsDesk) Meanwhile(ctx context.Context, turnID string, briefed int64) (prompts.Meanwhile, error) {

	rt := d.engine.sandbox.Load()
	if rt == nil || !keepsSessions(d.engine.Company()) {
		return prompts.Meanwhile{}, nil
	}
	run, found, err := rt.pending.Get(ctx, turnID)
	if err != nil || !found {
		return prompts.Meanwhile{}, err
	}
	ask := executordomain.EndedSinceAsk{Handle: run.AgentHandle, ConversationKey: run.ConversationKey,
		At: takenUpAt(run), Briefed: briefed, Seen: d.engine.goesOnWithRun(ctx, run)}
	ask.WorkItem, _ = sandbox.WorkedOn(run)
	if run.Base != nil {
		ask.After = run.Base.ReadThrough
	}
	// THE ROWS BEFORE THE LOG: an end logged between the two reads is in both, and
	// told once; the other way round it would be in neither.
	owed, err := d.endedUnlogged(ctx, rt.pending, run, ask)
	if err != nil {
		return prompts.Meanwhile{}, fmt.Errorf("engine: reading what seat %s's other runs owe the executor log: %w",
			run.AgentHandle, err)
	}
	read, err := d.endedSince(ctx, ask)
	if err != nil {
		return prompts.Meanwhile{}, fmt.Errorf("engine: reading what seat %s ended since run %s began: %w",
			run.AgentHandle, turnID, err)
	}
	out := prompts.Meanwhile{Total: read.Total, Unbriefed: read.Unbriefed, Briefed: briefed,
		Through: read.Position.Packed()}
	holds := run.EmailsHeld()
	held := holds
	for _, s := range read.Turns {
		held = held.With(s.Emails)
		out.Turns = append(out.Turns, seatTurnOf(s, ask))
	}
	for _, s := range owed {
		if slices.ContainsFunc(read.Turns, func(t executordomain.Session) bool { return t.Turn == s.Turn }) {
			continue
		}
		held = held.With(s.Emails)
		out.Turns = append(out.Turns, seatTurnOf(s, ask))
		out.Total++
		out.Unbriefed++
	}
	if held != holds {
		if _, err := rt.pending.HoldEmails(ctx, turnID, held); err != nil {
			return prompts.Meanwhile{}, fmt.Errorf("engine: run %s is told of turns that hold emails, which its row could "+
				"not say: %w", turnID, err)
		}
	}
	out.Emails = held
	out.Turns = out.Turns[max(0, len(out.Turns)-executordomain.MaxEndedSince):]
	return out, nil
}

// endedUnlogged is the turns of run's seat whose end is decided and not yet on
// the executor log, among those ask is after, each as its row owes it
// ([sandbox.PendingRun.OwedEnd]): the log has it only once the run's captures
// settle and its harness's own passes end, minutes later (ADR-2865). One whose end
// this build cannot read is left to the log.
func (d *runsDesk) endedUnlogged(ctx context.Context, pending sandbox.PendingStore, run sandbox.PendingRun,
	ask executordomain.EndedSinceAsk) ([]executordomain.Session, error) {

	runs, err := pending.ListActiveForSeat(ctx, run.AgentHandle)
	if err != nil {
		return nil, err
	}
	var out []executordomain.Session
	for _, other := range runs {
		ending, held := owedEnding(other), other.EmailsHeld()
		item, worked := sandbox.WorkedOn(other)
		if other.TurnID == run.TurnID || !ending.Outcome.Valid() || !ask.Seen.Shows(other.TurnID, held, worked) {
			continue
		}
		s := executordomain.Session{Handle: other.AgentHandle, Turn: other.TurnID,
			ConversationKey: other.ConversationKey, Ending: &ending, Emails: held, WorkItem: item, WorkedFor: worked,
			AskExcerpt: executorkeep.Excerpt(other.TaskDescription, executordomain.AskExcerptMaxBytes)}
		if s.WorkItem != "" && s.WorkItem == ask.WorkItem || ask.ConversationKey != "" &&
			(s.ConversationKey == ask.ConversationKey ||
				slices.Contains(d.engine.runSteers.served(ctx, other), ask.ConversationKey)) {
			out = append(out, s)
		}
	}
	return out, nil
}

// endedSince is ask read off the executor log, or the case's own reader; none
// on a node with no estate router. LINEARIZABLE, as a relaunch reads its own
// turn: a turn another node just ended is one this run may act on.
func (d *runsDesk) endedSince(ctx context.Context,
	ask executordomain.EndedSinceAsk) (executordomain.EndedSince, error) {

	switch {
	case d.ended != nil:
		return d.ended(ctx, ask)
	case d.engine.router == nil:
		return executordomain.EndedSince{}, nil
	}
	return d.engine.router.ExecutorReads().EndedSince(ctx, ask, executordomain.RelaunchRead())
}

// seatTurnOf is s, a turn ask found, as a brief tells it. One on neither the
// run's conversation nor its item by its own row is one that read the
// conversation as served.
func seatTurnOf(s executordomain.Session, ask executordomain.EndedSinceAsk) prompts.SeatTurn {
	out := prompts.SeatTurn{TurnEnding: turnEndingOf(s), Position: s.EndedAtPosition.Packed(),
		SameItem: ask.WorkItem != "" && s.WorkItem == ask.WorkItem}
	out.SameConversation = s.ConversationKey == ask.ConversationKey || !out.SameItem
	if s.WorkedFor != nil {
		out.ForKind, out.For = string(s.WorkedFor.Kind), s.WorkedFor.Name
	}
	return out
}

// aroundOf is run as caller's run is shown it: its turn, seat, stage, item and
// whether it is in caller's conversation, and, for one of caller's seat or
// requester ([prompts.RunAround.Whole]), whom it works for, its conversation's
// kind, branch, start and title, the title under what its turn was asked's label
// ([provenance.ExecutorSession]). Another seat's run for another requester
// carries their data (ADR-0109). NO TITLE OF ONE THAT HOLDS AN EMAIL, to anybody:
// an email's wake opens with who wrote it, and what the caller needs is where the
// other run stands.
func (d *runsDesk) aroundOf(caller, run sandbox.PendingRun) prompts.RunAround {
	out := prompts.RunAround{
		Turn: run.TurnID, Seat: run.AgentHandle, OwnSeat: run.AgentHandle == caller.AgentHandle,
		Stage: string(stageAround(run)), Item: itemOf(run), SameRequester: sandbox.SameRequester(caller, run),
		TakesMessages: d.takesMessages(run) || goesOnInMeet(run),
		// THE CALLER'S OWN CONVERSATION, so saying it is there gives nothing away.
		SameConversation: run.ConversationKey != "" && run.ConversationKey == caller.ConversationKey,
	}
	if !out.Whole() {
		return out
	}
	if _, worked := sandbox.WorkedOn(run); worked != nil {
		out.ForKind, out.For = string(worked.Kind), worked.Name
	}
	out.Started, out.Branch = run.CreatedAt, run.Branch
	out.Conversation = conversationKind(run.ConversationKey)
	if run.EmailsHeld() == executorkeep.EmailNone {
		out.Title, out.Label = titleOf(run.TaskDescription), provenance.ExecutorSession(run.AgentHandle)
	}
	return out
}

// stageAround is run's stage as another run is shown it: finishing once its ending
// is decided, whatever its box still does.
func stageAround(run sandbox.PendingRun) sandbox.RunStage {
	if run.Ending != nil {
		return sandbox.StageFinishing
	}
	return sandbox.StageOf(run)
}

// takesMessages reports whether run reads a message between its steps now:
// launching or running with no ending decided, under a harness that reads
// notes here.
func (d *runsDesk) takesMessages(run sandbox.PendingRun) bool {
	rt := d.engine.sandbox.Load()
	return rt != nil && run.Ending == nil && run.TakesItems() &&
		rt.coordinator.ReadsNotes(run.Harness)
}

// itemOf is the work item run is charged to as a line names it ([itemName]).
func itemOf(run sandbox.PendingRun) string { return itemName(run.WorkItem) }

// itemName is item as a line names it: its key where the tracker gives one, else
// its reference; "" for none.
func itemName(item *types.WorkItem) string {
	switch {
	case item == nil:
		return ""
	case item.Key != "":
		return item.Key
	default:
		return item.Ref()
	}
}

// conversationKind is the kind of conversation key is, never the key: its
// source where it names one, `schedule` for a schedule's, "" for none or an
// event's own fallback, which is no conversation.
func conversationKind(key string) string {
	switch {
	case key == "" || strings.HasPrefix(key, notify.EventPrefix):
		return ""
	case notify.Scheduled(key):
		return "schedule"
	}
	source, _, ok := strings.Cut(key, ":")
	if !ok {
		return ""
	}
	return source
}

// titleOf is the first line of task, within [maxRunTitleRunes], its cut said.
func titleOf(task string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(task), "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= maxRunTitleRunes {
		return line
	}
	return string([]rune(line)[:maxRunTitleRunes]) + "…"
}

// Wait records turnID's job parking until target leaves its seat's slots
// (ADR-0176): on a run of its seat holding a slot, never the caller, never one
// that waits on the caller however many runs between; the run's requester is
// told why its work waits ([Engine.tellRunWaits]).
func (d *runsDesk) Wait(ctx context.Context, turnID, job, target, reason, branch string) error {
	caller, runs, err := d.seatRuns(ctx, turnID)
	switch {
	case err != nil:
		d.count(ctx, runToolWait, runFailed, turnID, target, err)
		return fmt.Errorf("engine: reading the runs around run %s: %w", turnID, err)
	case caller == nil:
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedCallerDone,
			"This run's record is gone, so it waits on nothing. End your turn.")
	case target == turnID:
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedSelf,
			"That turn is this run's own: a run waits for another.")
	}
	run, ok := runs[target]
	switch {
	case !ok:
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedUnknown,
			"No run in flight around this one has turn "+target+": call `"+builtin.ListRunsTool+
				"` for the runs there are.")
	case run.AgentHandle != caller.AgentHandle && sandbox.PinApart(*caller, run):
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedRequester,
			"Run "+target+" is another seat's, working for your requester under other permissions than this "+
				"run's: a run waits on another seat's run only where both work for one requester under the "+
				"same permissions. Tell your requester instead.")
	case run.AgentHandle != caller.AgentHandle && !sandbox.SameRequester(*caller, run):
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedRequester,
			"Run "+target+" is another seat's, working for another requester: a run waits on another seat's "+
				"run only where both work for one requester. Tell your requester instead.")
	case run.AgentHandle != caller.AgentHandle && !d.reaches(ctx, caller.AgentHandle, run.AgentHandle):
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedUnreachable, unreachableSaid(run))
	case !slices.Contains(sandbox.Holding, run.Status) && !run.WaitsOnOwnCalls():
		// A RUN PARKED ON ITS OWN CALLS is carried straight on, so it is
		// waited for as a working one (internal/sandbox's callwait.go).
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedNotWorking,
			"Run "+target+" is "+strings.ReplaceAll(string(sandbox.StageOf(run)), "_", " ")+", so it holds no "+
				"slot of its seat, and nothing says when it would carry on. Carry on with your own work, or ask "+
				"your requester.")
	case d.waitCycle(ctx, turnID, target, withRun(runs, *caller)):
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedCycle,
			"Run "+target+" waits, directly or through other runs, on this one: waiting for it would leave "+
				"each run waiting on the other. Carry on with your own work, and say what you need from it in "+
				"your final reply.")
	}
	ask := sandbox.Ask{Question: sandbox.RunWaitQuestion(reason), Branch: branch,
		Context: "This run waits for run " + target + " of " + run.AgentHandle + " to leave its seat's slots; " +
			"the engine answers it with how that run went.",
		Wait: &sandbox.RunWait{Turn: target, Seat: run.AgentHandle, Reason: reason, Item: itemOf(run)}}
	if invalid := ask.Validate(); invalid != nil {
		// THE RUN'S BRANCH, the one thing it wrote that the ask checks beside
		// the reason the tool held already.
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedInvalid,
			"The wait was refused: "+invalid.Error()+". Nothing was recorded.")
	}
	rt := d.engine.sandbox.Load()
	outcome, err := rt.pending.RecordAsk(ctx, turnID, job, ask)
	switch {
	case err != nil:
		d.count(ctx, runToolWait, runFailed, turnID, target, err)
		return fmt.Errorf("engine: recording run %s's wait: %w", turnID, err)
	case outcome == sandbox.AskAlreadyAsked:
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedCallerDone,
			"This run already asked a question, or waits on a run or on a call of its own, in this launch, and "+
				"that stands. End your turn.")
	case outcome != sandbox.AskRecorded:
		return d.refuse(ctx, runToolWait, turnID, target, builtin.RunRefusedCallerDone,
			"This run is no longer working in the launch that called, so it waits on nothing. End your turn.")
	}
	d.count(ctx, runToolWait, runWaited, turnID, target, nil)
	d.engine.tellRunWaits(ctx, *caller, job, ask.Wait)
	return nil
}

// withRun is runs with run in it, the caller's own, for the cycle walk.
func withRun(runs map[string]sandbox.PendingRun, run sandbox.PendingRun) map[string]sandbox.PendingRun {
	out := make(map[string]sandbox.PendingRun, len(runs)+1)
	for turn, r := range runs {
		out[turn] = r
	}
	out[run.TurnID] = run
	return out
}

// unreachableSaid is why run, another seat's, cannot be reached from the
// caller's.
func unreachableSaid(run sandbox.PendingRun) string {
	return "Run " + run.TurnID + " is " + run.AgentHandle + "'s, which your seat may not call into a meet: " +
		"tell your requester what bears on its work instead."
}

// reaches reports whether from's seat may reach to's as a meet's call does
// (ADR-0176's amendment), in the chart this node runs now ([reachesIn]).
func (d *runsDesk) reaches(ctx context.Context, from, to string) bool {
	c := d.engine.Company()
	if c == nil || c.Org == nil {
		return false
	}
	ok, err := reachesIn(ctx, c.Org, from, to, d.engine.FleetTime())
	if err != nil {
		log.WarnContext(ctx, "seat_run_reach_undecided", "seat", from, "target", to, "error", err.Error(),
			"detail", "whether the seat may reach the other could not be decided, so it is refused")
	}
	return ok
}

// reachesIn is whether from's seat may call to's into a meet, asked of o: the
// seat to is an agent's, never from's own, and the chart's authority offers
// from's seat the call's verb ([authz.ActionMeetCall], decided as
// [builtin.Admits] decides a tool's). A run's wait for another seat's run is
// held to it too.
func reachesIn(ctx context.Context, o *org.Organization, from, to string, fleet fleettime.Clock) (bool, error) {
	seat := o.SeatByHandle(from)
	if seat == nil || from == to {
		return false, nil
	}
	if _, agent := o.AgentIDFor(o.AgentSeatByHandle(to)); !agent {
		return false, nil
	}
	ctx = iam.WithPrincipal(ctx, turnctx.SeatPrincipal(o, seat))
	switch err := builtin.Admits(ctx, builtin.Decide(orgchart.Of(o), fleet), string(authz.ActionMeetCall)); {
	case err == nil:
		return true, nil
	case errors.Is(err, builtin.ErrRefused):
		return false, nil
	default:
		return false, err
	}
}

// waitCycle is [sandbox.WaitCycle] over runs, the caller's and the runs
// around it, reading a run of another seat a chain reaches that runs does not
// hold: at most [sandbox.MaxRunWaitHops] reads, never a walk of every seat's
// rows. A run that cannot be read ends the chain as one waiting on nobody: the
// wait it would refuse cannot hang (ADR-0176).
func (d *runsDesk) waitCycle(ctx context.Context, caller, target string, runs map[string]sandbox.PendingRun) bool {
	rt := d.engine.sandbox.Load()
	return sandbox.WaitCycle(caller, target, func(turn string) (sandbox.PendingRun, bool) {
		if run, ok := runs[turn]; ok || rt == nil {
			return run, ok
		}
		run, found, err := rt.pending.Get(ctx, turn)
		return run, found && err == nil
	})
}
