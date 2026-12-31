package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A colleague's sessions, as `list_runs` shows a run them so that it can tell which one a
// meet with them is about (meettopic.go): what each is on, never what another requester's
// asked for (ADR-0109), nor what one that holds an email was asked.

// maxSeatSessions bounds the ended sessions shown: TEN, the conversations a busy seat worked
// in over its last day or two, where one that somebody wants to meet about is. Each is a few
// lines that the asking run's context keeps.
const maxSeatSessions = 10

// Sessions is seat's sessions that turn's run may name for a meet, newest first: its runs in
// flight, then the last it ended that a turn of the meet can go on with, one for each
// conversation. Left out: one a meet of the run's may not be about ([meetSight]), an ended
// one in a conversation that a run of the seat works in now, and one the run can be told nothing of.
func (d *runsDesk) Sessions(ctx context.Context, turn *turnctx.Turn, seat string) ([]prompts.RunAround, error) {
	fail := func(err error) ([]prompts.RunAround, error) {
		d.count(ctx, runToolList, runFailed, turn.RunID, seat, err)
		return nil, fmt.Errorf("engine: reading the sessions of %s: %w", seat, err)
	}
	rt := d.engine.sandbox.Load()
	if rt == nil {
		return fail(errors.New("this node keeps no run rows"))
	}
	caller, found, err := rt.pending.Get(ctx, turn.RunID)
	switch {
	case err != nil:
		return fail(err)
	case !found:
		return nil, d.refuse(ctx, runToolList, turn.RunID, seat, builtin.RunRefusedCallerDone,
			"This run's record is gone, so it can call nobody into a meet. End your turn.")
	case !d.reaches(ctx, caller.AgentHandle, seat):
		return nil, d.refuse(ctx, runToolList, turn.RunID, seat, builtin.RunRefusedUnreachable,
			"Your seat may not call "+seat+" into a meet, so their sessions are not shown: tell your requester "+
				"what you need from them.")
	}
	runs, err := rt.pending.ListActiveForSeat(ctx, seat)
	if err != nil {
		return fail(err)
	}
	sight := d.engine.meetSight(ctx, seat, sandbox.CarrierOf(caller), meetConversation(caller, uuid.Nil))
	ended, err := d.endedSessions(ctx, caller, seat, runs, sight.over)
	if err != nil {
		return fail(err)
	}
	var refs []string
	for _, run := range runs {
		refs = append(refs, refOf(run))
	}
	for _, s := range ended {
		refs = append(refs, s.WorkItem)
	}
	on, tree, items := d.workOf(ctx, caller), d.treeOf(ctx, caller.WorkItem, refs), d.itemsFor(ctx, turn)
	slices.SortFunc(runs, func(a, b sandbox.PendingRun) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.TurnID, b.TurnID)
	})
	out := []prompts.RunAround{}
	for _, run := range runs {
		// One that nobody can judge now is left out, as [Engine.meetSight] says in the log.
		if may, err := sight.opens(sessionOfRun(run)); sandbox.StageOf(run) == "" || err != nil || !may {
			continue
		}
		line := d.aroundOf(caller, run)
		line.Relation = relationIn(caller, run, on, tree)
		if run.WorkItem != nil {
			_, line.ItemTitle = items(run.WorkItem.Ref())
		}
		out = append(out, line)
	}
	for _, s := range ended {
		item, title := items(s.WorkItem)
		line := endedAround(caller, s, item)
		if line.Item == "" && line.Title == "" {
			continue
		}
		line.Relation = relationIn(caller, sandbox.PendingRun{AgentHandle: s.Handle, TurnID: s.Turn,
			ConversationKey: s.ConversationKey, WorkItem: item}, on, tree)
		line.ItemTitle = title
		out = append(out, line)
	}
	d.count(ctx, runToolList, runListed, turn.RunID, seat, nil)
	return out, nil
}

// endedSessions is the last [maxSeatSessions] sessions seat ended that a turn of it can go on
// with which a meet of caller's starts ([executordomain.MeetSight]), newest begun first: in no
// conversation that one of runs, the seat's own, works in or read a message of. None where the
// company keeps no session.
func (d *runsDesk) endedSessions(ctx context.Context, caller sandbox.PendingRun, seat string,
	runs []sandbox.PendingRun, over executordomain.MeetSight) ([]executordomain.Session, error) {

	if d.engine.executorSessions == nil || !keepsSessions(d.engine.Company()) {
		return nil, nil
	}
	taken := d.engine.worksIn(ctx, runs)
	// ONE MORE FOR EACH CONVERSATION AT WORK, of which the log answers one session at most.
	ended, err := d.engine.executorSessions.SessionsFor(ctx, executordomain.SessionsForAsk{Handle: seat, Sight: over,
		Works: sandbox.RequesterEnded(caller), Limit: maxSeatSessions + len(taken)},
		statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	if err != nil {
		return nil, err
	}
	ended = slices.DeleteFunc(ended, func(s executordomain.Session) bool { return slices.Contains(taken, s.ConversationKey) })
	return ended[:min(len(ended), maxSeatSessions)], nil
}

// endedAround is s, a session a colleague of caller's ended, charged to item, as caller's
// run is shown it, by [runsDesk.aroundOf]'s rule.
func endedAround(caller sandbox.PendingRun, s executordomain.Session, item *types.WorkItem) prompts.RunAround {
	out := prompts.RunAround{Turn: s.Turn, Seat: s.Handle, Ended: s.EndedAt, Item: itemName(item),
		SameRequester:    sandbox.SameRequesterAs(caller, s.Handle, s.WorkedFor),
		SameConversation: s.ConversationKey == caller.ConversationKey}
	if !out.Whole() {
		return out
	}
	out.ForKind, out.For = string(s.WorkedFor.Kind), s.WorkedFor.Name
	out.Conversation = conversationKind(s.ConversationKey)
	if s.Emails == executorkeep.EmailNone {
		out.Title, out.Label = titleOf(s.AskExcerpt), provenance.ExecutorSession(s.Handle)
	}
	return out
}

// itemsFor answers the item a reference names, nil for none, and its title where turn may
// read the tracker for whom it works for ([Engine.turnMay]), each read once.
func (d *runsDesk) itemsFor(ctx context.Context, turn *turnctx.Turn) func(ref string) (*types.WorkItem, string) {
	reads := d.readsWork(ctx, turn)
	find := d.item
	if find == nil {
		find = d.engine.itemOfRef
	}
	type named struct {
		item  *types.WorkItem
		title string
	}
	read := map[string]named{}
	return func(ref string) (*types.WorkItem, string) {
		n, ok := read[ref]
		if !ok {
			n.item, n.title = find(ctx, ref)
			read[ref] = n
		}
		if !reads {
			return n.item, ""
		}
		return n.item, n.title
	}
}

// readsWork reports whether turn may read the tracker for whom it works for, so that a
// run's item is shown to it by its title ([Engine.turnMay]).
func (d *runsDesk) readsWork(ctx context.Context, turn *turnctx.Turn) bool {
	return d.engine.turnMay(ctx, turn, authz.ActionWorkRead, authz.Object{Kind: authz.KindTask, Unresolved: true})
}

// relationIn is how run, a colleague's in flight or ended, bears on caller's work, which on
// names ([relationOf]) beside the items under its top-level one, tree; "" where it does not.
func relationIn(caller, run sandbox.PendingRun, on sandbox.RunsOn,
	tree map[string]worklet.TreeTask) prompts.RunRelation {

	if on.Finds(run) {
		return relationOf(caller, run, on)
	}
	if _, under := tree[refOf(run)]; under {
		return prompts.RelationSameTopLevelItem
	}
	return ""
}
