package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The seen-through mark (ADR-0120): a wake whose record a completed turn in
// its conversation already read past, and which obliges the seat to nothing,
// is absorbed rather than run. A Worklet state notice obliges the seat only to
// its item, which a completed turn on the item discharges, so it is absorbed
// too (ADR-0162).

// skipCause is why [Dispatcher.dropWorked] dropped a trigger.
type skipCause int

const (
	// skipWorked: a turn was woken for this very trigger.
	skipWorked skipCause = iota
	// skipInThread: a later turn's thread block showed the message waiting.
	skipInThread
	// skipEditInThread: a later turn's thread block showed the message
	// waiting at this very edit, working for whom the edit was made for.
	skipEditInThread
	// skipAbsorbed: a completed turn read its conversation past it.
	skipAbsorbed
	// skipJoined: a running turn's run read it as a wake ([joinedKey]).
	skipJoined
	// skipSteered: filed as its lead's steer note on a running turn
	// ([steeredKey], ADR-0168).
	skipSteered
	// skipTriaged: a running turn's triage found it noise owing nothing
	// ([absorbedKey], ADR-0168).
	skipTriaged
)

// absorbed reports whether ev is at or below its seat's mark for its
// conversation and asks the seat nothing; marks caches one read per conversation.
func (d *Dispatcher) absorbed(ctx context.Context, handle string, ev *events.Event,
	marks map[string]statelog.Position) bool {

	if d.SeenThrough == nil || obliges(ev) {
		return false
	}
	at, conversation := seenAt(ev)
	if at.IsZero() || conversation == "" {
		return false
	}
	key := conversation + "|" + at.Stream
	mark, read := marks[key]
	if !read {
		var err error
		if mark, err = d.SeenThrough.Mark(ctx, handle, conversation, at.Stream); err != nil {
			log.WarnContext(ctx, "seen_through_unreadable", "seat", handle, "error", err,
				"detail", "absorbing nothing, so a wake already read may start a turn")
		}
		marks[key] = mark
	}
	return !mark.IsZero() && !ledgerstore.Past(at, mark)
}

// advanceSeen moves the seat's marks for a completed turn's conversation to the
// newest record it was woken for on each log.
func (d *Dispatcher) advanceSeen(ctx context.Context, handle string, evs []*events.Event) {
	conversation := notify.KeyOfAll(evs)
	if d.SeenThrough == nil || conversation == "" {
		return
	}
	newest := map[string]statelog.Position{}
	for _, ev := range evs {
		if at, _ := seenAt(ev); !at.IsZero() && ledgerstore.Past(at, newest[at.Stream]) {
			newest[at.Stream] = at
		}
	}
	for _, at := range newest {
		if err := d.SeenThrough.Advance(ctx, handle, conversation, at); err != nil {
			log.WarnContext(ctx, "seen_through_not_recorded", "seat", handle, "error", err,
				"detail", "a redelivery this turn already read may run as a turn of its own")
		}
	}
}

// seenAt is the log position of the record ev was derived from and its
// conversation's stamped key (the thread, never split by writer).
func seenAt(ev *events.Event) (statelog.Position, string) {
	raw := notify.TriggerOf(ev)
	if raw == "" {
		return statelog.Position{}, ""
	}
	at, err := statelog.ParsePosition(raw)
	if err != nil {
		return statelog.Position{}, ""
	}
	return at, notify.KeyOfAll([]*events.Event{ev})
}

// obliges reports whether ev asks the seat for anything a completed turn in
// its conversation did not, as its source routed it: addressed to it, owed on
// a chat surface, or a question put to the room. A Worklet state notice
// ([worklet.StateNotice]) asks only for its item, and a meet's message what
// a colleague asked: Crewlet's own word asks nothing, as [ReplyFor] reads it.
// Only a notification can be absorbed.
func obliges(ev *events.Event) bool {
	if msg, ok := events.DataAs[*types.MeetMessage](ev); ok && msg != nil {
		return msg.From != "" && msg.AsksAnswer
	}
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok || n == nil {
		return true
	}
	if n.Owes != "" || n.Metadata[chatlet.MetaAsked] != "" {
		return true
	}
	_, state := worklet.StateNotice(n)
	return n.Addressed && !state
}

// skippedRecord is the record of a trigger not run, with the disposition the
// turn ledger counts it under where it has one.
func (d *Dispatcher) skippedRecord(handle string, ev *events.Event, disposition types.WakeDisposition,
	reason string) *events.Event {

	skipped := types.TurnTriggerSkipped{AgentHandle: handle, TriggerID: ev.ID.String(),
		TriggerType: ev.Type, Reason: reason, Disposition: disposition}
	if disposition != "" {
		skipped.Wake = types.WakeOf(types.DescribeTrigger(ev))
		if d.Identify != nil {
			_, skipped.Agent = d.Identify(handle)
		}
	}
	return events.New(skipped, triggerTrace([]*events.Event{ev}))
}
