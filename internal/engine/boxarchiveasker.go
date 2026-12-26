package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A conversation's next turn launched on another node asks the node keeping
// its last turn's box to seal it now (internal/sandbox, boxask.go): this file
// is the asker's half, run by the launch's probe before its lead is written
// ([keptBoxBasis]), and while the turn's message waits ([Engine.sealedAway]).
// It asks the keeper's boot as the fleet names it, once more at the boot a
// `restarted` answer names, and waits [boxArchiveWait] at most; an ask nobody
// serves (an older build, a node gone) returns at once (internal/queue's Ask),
// so only a keeper that is there costs a wait.

// boxArchiveWait is how long a launch waits for the keeper's answer: two seals
// at the 1,280 MiB bound (the one running there and this one), each at the
// slowest measured, 168 s, plus [sandbox.BoxArchiveCrossings], rounded up to
// the minute: 2 × 168 s + 20 s = 356 s. That 168 s seal was unpaced and cold,
// under a disk spike (25% iowait, 75 s of full I/O pressure); uncontended the
// same rule gives 162 s (66-71 s each at 22 MB/s, the slowest store pace the
// docs assume). The headroom also covers a keeper whose cores are busy with
// its boxes (inferred, not measured). A wait that runs out ends the launch and
// its message waits: the seal goes on, for the next ask to find. Figures and runs:
// docs/concepts/code-sandbox.md, "A box asked for".
const boxArchiveWait = 6 * time.Minute

// boxAsker is the launch a box kept on another node is asked for: its seat,
// its turn and the conversation the turn serves, and whether it must start, its messages
// waiting for nothing ([sandbox.LaunchRequest.MustStart]).
type boxAsker struct {
	handle, turn, conversation string
	mustStart                  bool
}

// boxAsker is the launch's asker of a box kept on another node.
func (l *agentLauncher) boxAsker() boxAsker {
	return boxAsker{handle: l.seat.Handle(), turn: l.turn.RunID, conversation: l.turn.ConversationKey,
		mustStart: !l.messages.wait}
}

// keptAsk is one ask: keptOn is the node keeping baseTurn's box, as the base's
// end names it.
type keptAsk struct {
	keptOn, baseTurn string
	asker            boxAsker
	// held is how long the asking turn has waited for boxes something else holds: what an
	// ask waits for a box being given back is part of it.
	held *sandbox.HeldWait
}

// movedBox is how an ask ended: object, the sealed box's object as the keeper
// named it, or loss, why the launch starts in a new box, or unread, why its
// keeper could not be asked, which says nothing of the box: the launch ends and
// a later one asks. Zero where nothing was asked.
type movedBox struct {
	object string
	loss   executorkeep.BoxLoss
	unread error
}

// keeperAwaited is a node that keeps a box and is waited for, with no engine to ask: why, and in
// how long one that is silent is given up, zero for one that is started again.
type keeperAwaited struct {
	node string
	awaitedNode
}

func (k *keeperAwaited) Error() string {
	return fmt.Sprintf("node %s, which keeps the box, %s (evicting it ends the wait, without the box)", k.node, k.why)
}

// boxMover asks the node keeping a box to seal it to move here ([Engine.moveKept]), unless
// the box is past its age ([Engine.boxPastAge]).
type boxMover interface {
	boxPastAge(ended time.Time) bool
	moveKept(ctx context.Context, ask keptAsk) movedBox
}

// boxPastAge reports whether the box of a turn that ended at ended is surely past the age
// one is continued in, the box being no younger, or is not known to have ended. NO SILENCE
// HOLDS A MESSAGE FOR GOOD: it is asked before anything that may not answer, the executor
// log, the coordination store or the node keeping the box, by the launch ([keptBoxBasis])
// and by the look while its message waits ([Engine.sealedAway]).
func (e *Engine) boxPastAge(ended time.Time) bool {
	return ended.IsZero() || ended.Add(sandbox.KeptBoxMaxAge).Before(e.FleetTime().StartsAgedAt())
}

// boxArchiveAnswer is how an ask ended, as the wait is counted
// ([metrics.ExecutorBoxArchiveWait]).
type boxArchiveAnswer string

const (
	answerSealed   boxArchiveAnswer = "sealed"
	answerUnsealed boxArchiveAnswer = "unsealed"
	answerBusy     boxArchiveAnswer = "busy"
	// answerReturning is a box its keeper was still giving back as the ask's wait ran
	// out: asked for again while the turn may wait for it ([Engine.askKeeper]).
	answerReturning boxArchiveAnswer = "returning"
	// answerLater is a keeper that something it needs did not answer: the message waits.
	answerLater     boxArchiveAnswer = "later"
	answerRefused   boxArchiveAnswer = "refused"
	answerWithdrawn boxArchiveAnswer = "withdrawn"
	// answerNone is no answer within the wait; answerUnserved an ask nobody
	// serves, answered by nobody at once; answerUnsent one never sent.
	answerNone     boxArchiveAnswer = "none"
	answerUnserved boxArchiveAnswer = "unserved"
	answerUnsent   boxArchiveAnswer = "unsent"
)

// moveKept asks the node keeping ask's box, as the process that runs its engine
// ([Engine.whereIs]), to seal it to move here: nothing where it is kept here or
// nowhere, or this node has no channel to ask on. A NODE THAT DRAINS IS ASKED
// TOO: its seats move because of it, and their next turns want its boxes. ONE THAT IS DOWN AND
// STARTED AGAIN IS WAITED FOR, however many of its starts fail, and one that is silent for the host
// grace ([Engine.awaited]): its boxes are on its disk, and a new one would leave their work there.
// ONE SOMEBODY EVICTED IS NOT, whatever it does: nothing it says of a box reaches the log.
func (e *Engine) moveKept(ctx context.Context, ask keptAsk) movedBox {
	if ask.keptOn == "" || ask.keptOn == e.id || e.archiveAsks == nil || e.backends == nil ||
		e.backends.Queue == nil || e.backends.Coord == nil {
		return movedBox{}
	}
	if e.evictedKeeper(ctx, ask.keptOn) {
		log.InfoContext(ctx, "executor_box_archive_unasked", "turn_id", ask.asker.turn, "base_turn",
			ask.baseTurn, "node", ask.keptOn, "detail", "the node keeping the box was evicted, so the turn "+
				"starts in a new box")
		return movedBox{loss: executorkeep.BoxKeeperGone}
	}
	// THE KEEPER'S PROCESS, `{node}:{boot}`: its presence lease and its entry
	// among the nodes away both name the incarnation New mints, the one its
	// replies name and its serve admits asks to.
	at, err := e.whereIs(ctx, ask.keptOn)
	keeper, runs := at.engine()
	var awaited awaitedNode
	if err == nil && !runs {
		awaited, err = e.awaited(ctx, ask.keptOn, at)
	}
	switch {
	case err != nil:
		log.WarnContext(ctx, "executor_box_keeper_unread", "turn_id", ask.asker.turn, "base_turn", ask.baseTurn,
			"node", ask.keptOn, "error", err.Error(), "detail", "the turn waits, and the box is asked for later")
		return movedBox{unread: fmt.Errorf("whether an engine runs on node %s, which keeps the box, could not be read: %w",
			ask.keptOn, err)}
	case !runs && awaited.why != "":
		log.InfoContext(ctx, "executor_box_archive_unasked", "turn_id", ask.asker.turn, "base_turn",
			ask.baseTurn, "node", ask.keptOn, "detail", "the node keeping the box "+awaited.why+", so the "+
				"turn waits, and the box is asked for later; evicting the node ends the wait")
		return movedBox{unread: &keeperAwaited{node: ask.keptOn, awaitedNode: awaited}}
	case !runs:
		log.InfoContext(ctx, "executor_box_archive_unasked", "turn_id", ask.asker.turn, "base_turn",
			ask.baseTurn, "node", ask.keptOn, "detail", "no engine runs on the node keeping the box, so the "+
				"turn starts in a new box")
		return movedBox{loss: executorkeep.BoxKeeperGone}
	}
	began := time.Now()
	reply, answer := e.askUntilReturned(ctx, keeper, ask)
	waited := time.Since(began)
	e.metrics.Observe(metrics.ExecutorBoxArchiveWait, waited, metrics.Attrs{"answer": string(answer)})
	moved := movedOf(reply, answer)
	if moved.unread != nil {
		moved.unread = fmt.Errorf("node %s, which keeps the box, %w", ask.keptOn, moved.unread)
	}
	log.InfoContext(ctx, "executor_box_archive_asked", "turn_id", ask.asker.turn, "base_turn", ask.baseTurn,
		"keeper", keeper, "answer", string(answer), "waited", waited.String(), "object", moved.object,
		"loss", string(moved.loss), "detail", reply.Detail)
	return moved
}

// evictedKeeper reports whether node is evicted from the executor log, as far as this node can
// tell: not known is no, which ends no wait.
func (e *Engine) evictedKeeper(ctx context.Context, node string) bool {
	tombs, _ := logTombstones(ctx, e.backends.Store, executordomain.Domain{}, e.runningOf(executordomain.Domain{}), 0)
	return slices.ContainsFunc(tombs, func(tomb statelog.Tombstone) bool { return tomb.NodeID == node })
}

// askUntilReturned asks keeper, and again while it answers that the box is still being
// given back and the turn may wait for one: that wait is the turn's one allowance for a
// held box ([sandbox.HeldWait]), whichever node holds it.
func (e *Engine) askUntilReturned(ctx context.Context, keeper string, ask keptAsk) (sandbox.BoxArchiveReply,
	boxArchiveAnswer) {

	held := ask.held
	if held == nil {
		held = &sandbox.HeldWait{}
	}
	for wait := boxArchiveWait; ; wait = min(boxArchiveWait, held.Left()) {
		began := time.Now()
		reply, answer := e.askKeeper(ctx, keeper, ask, wait)
		if answer != answerReturning {
			return reply, answer
		}
		held.Waited(began)
		if held.Left() <= sandbox.BoxArchiveCrossings || time.Since(began) < sandbox.BoxArchiveCrossings {
			return reply, answer // NOTHING LEFT TO WAIT BY, or a keeper that does not wait
		}
	}
}

// askKeeper puts the ask to process keeper and reads its answer within
// wait, [boxArchiveWait] at most, asking ONCE more, at once, the boot a `restarted` answer
// names: after a crash the presence names the old boot until its lease lapses.
// A second `restarted`, an answer from another node, or one this node cannot
// open, is refused: two boots answering as one node, or not the fleet's.
func (e *Engine) askKeeper(ctx context.Context, keeper string, ask keptAsk, wait time.Duration) (
	sandbox.BoxArchiveReply, boxArchiveAnswer) {

	wire := e.archiveAsks.wire
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	deadline, _ := waiting.Deadline()
	req := sandbox.BoxArchiveRequest{Version: sandbox.BoxArchiveWireVersion, Deadline: deadline,
		From: e.incarnation, Handle: ask.asker.handle, BaseTurn: ask.baseTurn, Turn: ask.asker.turn,
		ConversationKey: ask.asker.conversation}
	refused := func(detail string) (sandbox.BoxArchiveReply, boxArchiveAnswer) {
		return sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveRefused, Detail: detail}, answerRefused
	}
	for followed := false; ; followed = true {
		req.Node, req.ID, req.WaitMS = keeper, signedask.NewID(), signedask.WaitMS(time.Until(deadline))
		body, err := wire.SealRequest(req)
		if err != nil {
			return sandbox.BoxArchiveReply{Detail: err.Error()}, answerUnsent
		}
		replies, err := e.backends.Queue.Ask(waiting, boxArchiveSubject(ask.keptOn), body, 1)
		switch {
		case errors.Is(err, queue.ErrNobodyServes):
			return sandbox.BoxArchiveReply{Detail: "no process of " + ask.keptOn + " serves the ask"},
				answerUnserved
		case err != nil:
			return sandbox.BoxArchiveReply{Detail: err.Error()}, answerUnsent
		case len(replies) == 0 && ctx.Err() != nil:
			// THE LAUNCH ENDED, not the wait: a launch cancelled or its seat
			// lost says nothing of how slow its keeper is.
			return sandbox.BoxArchiveReply{Detail: "the launch ended while it waited: " + ctx.Err().Error()},
				answerUnsent
		case len(replies) == 0:
			return sandbox.BoxArchiveReply{Detail: fmt.Sprintf("no answer within %s", wait)},
				answerNone
		}
		reply, why, err := wire.OpenReply(replies[0], req.ID)
		switch node, _, ok := incarnation.Split(reply.Node); {
		case err != nil:
			return refused("an answer this node cannot open: " + err.Error())
		case why != "":
			return refused(why)
		case !ok || node != ask.keptOn:
			return refused(fmt.Sprintf("an answer from %q, for an ask of %s", reply.Node, ask.keptOn))
		case reply.Code != sandbox.BoxArchiveRestarted:
			return reply, answerOf(reply.Code)
		case followed:
			return refused(fmt.Sprintf("two processes answer as %s (%s and %s)", ask.keptOn, keeper, reply.Boot))
		}
		if of, _, ok := incarnation.Split(reply.Boot); !ok || of != ask.keptOn || reply.Boot == keeper {
			return refused(fmt.Sprintf("a restart naming the boot %q, not another boot of %s", reply.Boot,
				ask.keptOn))
		}
		keeper = reply.Boot
	}
}

// answerOf is how the wait counts a keeper's answer; a code this build does
// not know, a later build's, is refused.
func answerOf(code sandbox.BoxArchiveCode) boxArchiveAnswer {
	switch code {
	case sandbox.BoxArchiveSealed:
		return answerSealed
	case sandbox.BoxArchiveUnsealed:
		return answerUnsealed
	case sandbox.BoxArchiveBusy:
		return answerBusy
	case sandbox.BoxArchiveReturning:
		return answerReturning
	case sandbox.BoxArchiveLater:
		return answerLater
	case sandbox.BoxArchiveWithdrawn:
		return answerWithdrawn
	}
	return answerRefused
}

// movedOf is what the launch makes of the keeper's answer: the object to
// restore, why it starts in a new box, or why the keeper was not asked.
func movedOf(reply sandbox.BoxArchiveReply, answer boxArchiveAnswer) movedBox {
	switch answer {
	case answerSealed:
		if reply.Object == "" {
			return movedBox{loss: executorkeep.BoxArchiveMissing}
		}
		return movedBox{object: reply.Object}
	case answerUnsealed:
		if reply.Loss == "" || !reply.Loss.Valid() {
			return movedBox{loss: executorkeep.BoxFailed}
		}
		return movedBox{loss: reply.Loss}
	// THE BOX IS THERE, AND TIME BRINGS IT: a new one would leave its work to nobody.
	case answerBusy, answerNone, answerReturning, answerLater:
		return movedBox{unread: errors.New("could not seal it yet: " + reply.Detail)}
	// IT STOPPED, OR IT CRASHED OR IS CUT OFF WITH ITS LEASE STILL STANDING. Every engine serves
	// the ask from its start to its teardown, whatever its config, so a later ask finds it back,
	// starting again or gone ([Engine.whereIs]).
	case answerWithdrawn:
		return movedBox{unread: errors.New("stopped before it had sealed it: " + reply.Detail)}
	case answerUnserved:
		return movedBox{unread: errors.New("holds its place in the fleet and doesn't answer: " + reply.Detail)}
	case answerUnsent:
		return movedBox{unread: errors.New("could not be asked for it: " + reply.Detail)}
	}
	return movedBox{loss: executorkeep.BoxKeeperRefused}
}
