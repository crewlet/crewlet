package engine

import (
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/jira"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Which work item a turn is on (ADR-0022): ONE item or none, never split (a
// split would invent a ratio), by the first of these rules that names one:
//
//  1. TRIGGER: the wake names it — a Worklet wake, a pickup (ADR-0112), a
//     follow-up (ADR-0212), a wake on a change implementing one (ADR-0097), a
//     vendor's issue webhook, a connected app's event about one.
//  2. CALLED_BY: a seat a meet's call started inherits the caller's item.
//  3. RESUME: the parked executor's row recorded it.
//  4. SOLE_WRITE: its writes committed to exactly one, which only its end can
//     say ([completedWorkItem]); 1-3 resolve at dispatch and stamp every event.
//
// A turn on nothing leaves `work_item` absent, not null.

// workItemNamer is what a notification source declares when its wakes can be
// about one work item: the item a wake's metadata names, if any. Each source's
// own prompt implements it, as the owner of its metadata keys; a source without
// it (chat, a pager) names no item.
type workItemNamer interface {
	WorkItem(metadata map[string]string) (types.WorkItem, bool)
}

// workItemNamers are the sources of the engine's own whose wakes can name an item,
// by source: a fixed set rather than this node's routed prompts, because a wake
// was routed by whichever node took the webhook, and an integration disconnected
// since does not change which issue it was about. A connected app's wakes name
// theirs in one way ([notify.ModuleWorkItem]), for the same reason read without
// asking for the connection.
var workItemNamers = func() map[string]workItemNamer {
	namers := map[string]workItemNamer{}
	for _, source := range []interface {
		workItemNamer
		Source() string
	}{worklet.Prompt{}, gitlet.Prompt{}, jira.Prompt{}, github.Prompt{}, gitlab.Prompt{}} {
		namers[source.Source()] = source
	}
	return namers
}()

// workItemOf resolves rules 1 and 2 for one dispatch, off the partition's
// first event: the one [Engine.describeTurn] takes the trigger from, so a
// turn's record cannot disagree with itself about what woke it.
func workItemOf(req Request) (*types.WorkItem, types.WorkItemBasis) {
	for _, ev := range req.Events {
		if ev == nil {
			continue
		}
		return workItemOfEvent(ev)
	}
	return nil, ""
}

// workItemOfEvent is the item one wake names, and the rule that names it.
//
// OFF THE TYPED PAYLOAD, never the envelope's free-form bag, for the reason
// the delivery obligation reads it that way (see [ReplyFor]).
func workItemOfEvent(ev *events.Event) (*types.WorkItem, types.WorkItemBasis) {
	if n, ok := events.DataAs[*types.ExternalNotification](ev); ok {
		item, named := notify.ModuleWorkItem(n.NotificationSource, n.Metadata)
		if namer, own := workItemNamers[n.NotificationSource]; own {
			item, named = namer.WorkItem(n.Metadata)
		}
		if !named || item.ID == "" {
			return nil, ""
		}
		return &item, types.BasisTrigger
	}
	// A PICKUP is the item it hands the seat, by the address its brief names.
	if p, ok := events.DataAs[*types.WorkPickup](ev); ok && p != nil {
		if p.Item == "" {
			return nil, ""
		}
		return &types.WorkItem{Backend: types.WorkWorklet, ID: p.Item, Key: p.Key, Project: p.Project},
			types.BasisTrigger
	}
	// A FOLLOW-UP'S FIRE goes on with the work the turn that scheduled it was
	// on. A COPY: the event is shared with every reader of this delivery. A
	// schedule's fire names no item.
	if task, ok := events.DataAs[*types.TaskAssigned](ev); ok && task != nil {
		if task.FollowUp == nil || task.FollowUp.WorkItem == nil || task.FollowUp.WorkItem.ID == "" {
			return nil, ""
		}
		item := *task.FollowUp.WorkItem
		return &item, types.BasisTrigger
	}
	// A MEET'S START is charged to its caller's item: a meet held on a task is
	// work on it. A COPY: the event is shared with every reader of this
	// delivery.
	if start, ok := events.DataAs[*types.MeetStart](ev); ok && start != nil {
		if start.Message.WorkItem == nil || start.Message.WorkItem.ID == "" {
			return nil, ""
		}
		item := *start.Message.WorkItem
		return &item, types.BasisCalledBy
	}
	// A MEET'S MESSAGE is work on the item the meet is about, the caller's.
	if msg, ok := events.DataAs[*types.MeetMessage](ev); ok {
		if msg.WorkItem == nil || msg.WorkItem.ID == "" {
			return nil, ""
		}
		item := *msg.WorkItem
		return &item, types.BasisCalledBy
	}
	return nil, ""
}

// resumedWorkItem is rule 3: the item a parked run recorded at launch.
//
// A run launched by a turn charged to no item resumes on nothing, as its
// first half was.
func resumedWorkItem(run sandbox.PendingRun) (*types.WorkItem, types.WorkItemBasis) {
	if run.WorkItem == nil || run.WorkItem.ID == "" {
		return nil, ""
	}
	item := *run.WorkItem
	return &item, types.BasisResume
}

// completedWorkItem is the item a turn's completion is charged to: the one it
// was on from dispatch, or — rule 4 — the one item its writes committed to.
//
// A parked segment concludes no sole write: the resumed segment may write a
// second item. "Exactly one" is judged over the whole turn: the writes before a
// park ride execstate.State.Written into the resumed segment's set, and the
// run's own calls' are read off its log beside them ([Engine.describeResume]).
func completedWorkItem(item *types.WorkItem, basis types.WorkItemBasis,
	written *turnctx.Written, suspended bool,
) (*types.WorkItem, types.WorkItemBasis) {
	if item != nil {
		return item, basis
	}
	if suspended {
		return nil, ""
	}
	sole, ok := written.Sole()
	if !ok {
		return nil, ""
	}
	return &sole, types.BasisSoleWrite
}
