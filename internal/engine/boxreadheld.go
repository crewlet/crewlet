package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
)

// A box read's budget allows for all a slow host may do ([sandbox.BoxReadBudget]),
// over an hour, so the wait alone can't tell a slow host from one that is gone.
// This file is how the asker finds out: while it waits it asks the host, on a
// subject of the host's own, whether it still has the read in hand.
//
// NOT WHETHER THE NODE IS THERE ([Engine.whereIs]): one that came back at once
// is, and knows nothing of the read.

// boxReadCheckEvery is how often a waiting asker checks, and boxReadMisses how
// many checks in a row must find the read gone before it stops waiting.
//
// THREE MISSES SPAN 30 TO 45 SECONDS, by when in the first interval the host went,
// past any ordinary reconnect: a broker's client and a route between two brokers
// each try again every second. A read ended early is asked again. A machine that
// lost its power is noticed by its broker's peers after 90 seconds at most, a
// satellite's after six minutes (a route's ping every 30 seconds, a leaf's every
// two minutes, two unanswered), and the misses count from there.
const (
	boxReadCheckEvery = 15 * time.Second
	boxReadMisses     = 3
)

// boxReadHeldChannel names the signed channel the check crosses. SIGNED LIKE THE
// READ: a forged "no" would have an asker give up a read that is being made.
const boxReadHeldChannel = "sandbox.box_read_held"

// boxReadHeldRequest asks Node whether it has the read Read, a box read's id, in
// hand.
type boxReadHeldRequest struct {
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	Node     string    `json:"node"`
	Read     string    `json:"read"`
}

// Binding is the id and the deadline the check was minted under.
func (r boxReadHeldRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// boxReadHeldReply is the host's answer, a yes or a no and nothing of the run.
type boxReadHeldReply struct {
	Request string `json:"request"`
	Node    string `json:"node"`
	Held    bool   `json:"held"`
}

// Answers is the id of the check this reply answers.
func (r boxReadHeldReply) Answers() string { return r.Request }

// boxReadHeldWire is the check's envelopes.
type boxReadHeldWire = signedask.Channel[boxReadHeldRequest, boxReadHeldReply]

// boxReadSubject is the one subject node answers reads of its boxes on, and
// boxReadHeldSubject the one it says on which reads it has in hand, its id
// escaped as a token. A SUBJECT PER NODE, so the broker itself says at once that
// nobody serves it.
func boxReadSubject(node string) string {
	return topics.SandboxBoxReadPrefix + coord.DocumentKey(node)
}

func boxReadHeldSubject(node string) string {
	return topics.SandboxBoxReadHeldPrefix + coord.DocumentKey(node)
}

// readsInHand is the box reads this process has taken and not yet answered, by
// their requests' ids.
type readsInHand struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

// hold puts id in hand until its answer is written ([queue.AfterReply]), so a no
// never leaves this node ahead of the answer. The returned func ends a hold
// nothing else will, and is called when the answer returns.
func (h *readsInHand) hold(ctx context.Context, id string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ids == nil {
		h.ids = map[string]struct{}{}
	}
	h.ids[id] = struct{}{}
	drop := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.ids, id)
	}
	if queue.AfterReply(ctx, drop) {
		return func() {}
	}
	return drop
}

// has reports whether id is in hand.
func (h *readsInHand) has(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, held := h.ids[id]
	return held
}

// answerHeld is the check's serve handler. It waits for none of the reads' slots,
// so a host that is full or slow says yes all the same.
func (b *boxReads) answerHeld(_ context.Context, raw []byte) ([]byte, error) {
	admitted := b.heldWire.Admit(raw, b.heldTaken, b.now())
	if admitted.Disposition != signedask.Admitted {
		return nil, errors.New("engine: a check of a box read not to be answered: " + admitted.Why)
	}
	req := admitted.Request
	if req.Node != b.node {
		return nil, errBoxReadNotHere
	}
	return b.heldWire.SealReply(boxReadHeldReply{Request: req.ID, Node: b.node, Held: b.inHand.has(req.Read)})
}

// errBoxReadGone ends an ask whose host no longer has the read in hand.
var errBoxReadGone = errors.New("engine: the box's host no longer has the read in hand")

// errReadUnsaid is a check that brought no word of the read.
var errReadUnsaid = errors.New("engine: no word of whether the box's host has the read in hand")

// watchRead ends the ask for read id of node, with [errBoxReadGone], once
// [boxReadMisses] checks in a row found it gone. It returns once ctx has ended, with
// when the host last said it had the read, zero where it never did.
//
// ONLY A CHECK THAT SAYS SO IS A MISS. One that goes unanswered is none: the
// host's answer to the read itself may be crossing a slow link in front of it.
func (b *boxReads) watchRead(ctx context.Context, node, id string, end context.CancelCauseFunc) (heard time.Time) {
	tick := time.NewTicker(boxReadCheckEvery)
	defer tick.Stop()
	for misses := 0; misses < boxReadMisses; {
		select {
		case <-ctx.Done():
			return heard
		case <-tick.C:
		}
		switch held, err := b.readHeld(ctx, node, id); {
		case err != nil:
			misses = 0
		case held:
			misses, heard = 0, b.now()
		default:
			misses++
		}
	}
	end(errBoxReadGone)
	return heard
}

// readHeld reports whether node has read id in hand: no where its process says so or
// the broker has nobody there to ask, and an error where nothing says either.
func (b *boxReads) readHeld(ctx context.Context, node, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, boxReadCheckEvery)
	defer cancel()
	req := boxReadHeldRequest{ID: signedask.NewID(), Deadline: b.now().Add(boxReadCheckEvery), Node: node, Read: id}
	sealed, err := b.heldWire.SealRequest(req)
	if err != nil {
		return false, err
	}
	replies, err := b.queue.Ask(ctx, boxReadHeldSubject(node), sealed, 1)
	switch {
	case errors.Is(err, queue.ErrNobodyServes):
		return false, nil
	case err != nil:
		return false, err // THIS NODE could not ask, which says nothing of the host.
	case len(replies) == 0:
		return false, errReadUnsaid
	}
	rep, why, err := b.heldWire.OpenReply(replies[0], req.ID)
	if err != nil || why != "" || rep.Node != node {
		return false, errReadUnsaid
	}
	return rep.Held, nil
}
