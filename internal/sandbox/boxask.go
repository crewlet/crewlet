package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jsonwhole"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A KEPT BOX SEALED ON ASK (ADR-0204): a conversation's next turn launched on
// another node asks the node keeping its last turn's box to seal it now, and
// waits for the answer rather than start in a new box. The keeper seals it
// ahead of its evictions while its disk has room ([Coordinator.nextSeal]),
// names it on the executor log only while the asker still waits and holds the
// seat ([Coordinator.sealWanted]), and answers once the log names it
// ([Coordinator.SealAsked]). The asker then reads the row the log names and
// restores it as any sealed box ([Coordinator.restoreSealed]).

// BoxArchiveChannel names the signed channel an ask to seal a kept box crosses
// (internal/signedask): an INSTRUCTION, since the keeper carries it out — it
// seals the box and deletes it from its disk — and the fleet signs what a node
// carries out for another.
const BoxArchiveChannel = "sandbox.box_archive"

// BoxArchiveClockAllowance is how far apart the channel allows the two nodes'
// clocks to stand: the box read's ([BoxReadClockAllowance]), for its reason.
// A replay inside it seals nothing a restart has not already ruled out: the
// request names the keeper's boot ([BoxArchiveRequest.Node]), and a copy
// replayed at that boot is a taken id.
const BoxArchiveClockAllowance = BoxReadClockAllowance

// BoxArchiveWireVersion is the request and reply shape this build speaks, and
// the only one its keeper answers. A member a later build adds is refused
// wherever a request sets it ([BoxArchiveRequest.Undeclared]).
const BoxArchiveWireVersion = 1

// BoxArchiveCrossings is the part of an asker's wait spent off the keeper's
// seal: the ask's and the reply's broker hops and the asker's linearizable
// read of the row the reply names. Each is well under a second on a live
// fleet; twenty seconds is an estimate with room for a slow one, not a
// measured figure. The keeper answers by the request's arrival plus the wait
// less this, on its own clock ([BoxArchiveRequest.AnswerBy]).
const BoxArchiveCrossings = 20 * time.Second

// BoxArchiveRequest is one ask to seal a kept box, as it crosses the broker.
type BoxArchiveRequest struct {
	Version int `json:"v"`
	// ID and Deadline bind the request against a replay (internal/signedask);
	// the keeper never reads Deadline as how long it may take ([WaitMS]).
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	// WaitMS is how long the asker waits for the reply, in milliseconds, as
	// its own clock measured it when it sealed the request: the keeper counts
	// it from the request's arrival on its own clock. Zero is refused.
	WaitMS int64 `json:"wait_ms,omitzero"`
	// Node is the keeper's process asked, `{node}:{boot}`, read from its
	// presence: only that process takes the request.
	Node string `json:"node"`
	// From is the asking process, `{node}:{boot}`: the holder of Handle's seat
	// lease, which the keeper reads before the seal and again before the name.
	From string `json:"from"`
	// Handle is the seat; BaseTurn the turn whose kept box is asked for, the
	// one its conversation's next turn continues; Turn that next turn; and
	// ConversationKey the conversation both serve, which BaseTurn's row names.
	Handle          string `json:"handle"`
	BaseTurn        string `json:"base_turn"`
	Turn            string `json:"turn"`
	ConversationKey string `json:"conversation_key"`

	// undeclared is the first member of the request as it crossed that this
	// build does not declare ([BoxArchiveRequest.UnmarshalJSON]).
	undeclared string
}

// Binding is the id and the deadline the request was minted under.
func (r BoxArchiveRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

// Undeclared is the first member of the request as it crossed that this build
// does not declare, "" for a request this build reads whole.
func (r BoxArchiveRequest) Undeclared() string { return r.undeclared }

// UnmarshalJSON decodes the request as json.Unmarshal would, and records the
// first member no field declares, as the box read's request does: recorded
// rather than refused here, so the keeper can say which turn it refused.
func (r *BoxArchiveRequest) UnmarshalJSON(data []byte) error {
	type declared BoxArchiveRequest // the fields alone, without this method
	if err := json.Unmarshal(data, (*declared)(r)); err != nil {
		return err
	}
	r.undeclared = jsonwhole.FirstUndeclared[declared](data)
	return nil
}

// AnswerBy is the instant on the keeper's runtime clock by which it answers a
// request that arrived at arrived: arrival plus the carried wait less
// [BoxArchiveCrossings]. Not ok for a request carrying no wait, or one too long
// to be a duration, which the keeper refuses as another build's.
func (r BoxArchiveRequest) AnswerBy(arrived time.Time) (time.Time, bool) {
	if r.WaitMS <= 0 || r.WaitMS > int64(math.MaxInt64/time.Millisecond) {
		return time.Time{}, false
	}
	return arrived.Add(time.Duration(r.WaitMS)*time.Millisecond - BoxArchiveCrossings), true
}

// Check is why the keeper takes no part of the request, "" for one it reads:
// this build's version, a wait, and every field it names.
func (r BoxArchiveRequest) Check() string {
	_, waits := r.AnswerBy(time.Time{})
	switch {
	case r.Version != BoxArchiveWireVersion:
		return fmt.Sprintf("an ask of wire version %d, where this build reads version %d",
			r.Version, BoxArchiveWireVersion)
	case r.undeclared != "":
		return fmt.Sprintf("an ask carrying %s, which this build does not declare", r.undeclared)
	case !waits:
		return fmt.Sprintf("an ask carrying a wait of %d ms", r.WaitMS)
	case r.From == "" || r.Handle == "" || r.BaseTurn == "" || r.Turn == "" || r.ConversationKey == "":
		return "an ask naming no asker, seat, turn, base turn or conversation"
	}
	return ""
}

// BoxArchiveCode is what the keeper answers an ask with.
type BoxArchiveCode string

const (
	// BoxArchiveSealed is a box the log names sealed for BaseTurn: sealed for
	// this ask, or by an eviction before it. Object and Size are the row's.
	BoxArchiveSealed BoxArchiveCode = "sealed"
	// BoxArchiveUnsealed is no sealed box for BaseTurn, Loss saying why: no
	// box kept here, a box gone for a reason its record keeps, a seal that
	// failed or passed the bound, or a fleet that seals none now.
	BoxArchiveUnsealed BoxArchiveCode = "unsealed"
	// BoxArchiveBusy is an ask the keeper did not seal for: one asked seal
	// waits already, or this one's wait ran out before its seal was named.
	BoxArchiveBusy BoxArchiveCode = "busy"
	// BoxArchiveReturning is an ask whose wait ran out while the box was given back
	// ([Coordinator.settleAsked]) or, after that, sealed: the asker asks again while its
	// turn may still wait for a held box ([HeldWait]).
	BoxArchiveReturning BoxArchiveCode = "returning"
	// BoxArchiveLater is an ask that met an outage: the coordination store, the executor
	// log or the object store did not answer the keeper. The box is where it was, so the
	// asker's message waits rather than start in a new one.
	BoxArchiveLater BoxArchiveCode = "later"
	// BoxArchiveRefused is an ask the keeper may not carry out: the asker does
	// not hold the seat, the base turn's row does not name this node's box,
	// or the request is not one this build reads. Nothing was sealed.
	BoxArchiveRefused BoxArchiveCode = "refused"
	// BoxArchiveWithdrawn is an ask cut by the keeper withdrawing as an
	// answerer, draining or restarting.
	BoxArchiveWithdrawn BoxArchiveCode = "withdrawn"
	// BoxArchiveRestarted is an ask naming an earlier boot of the keeper's
	// node: Boot is the one answering now, which the asker may ask once.
	BoxArchiveRestarted BoxArchiveCode = "restarted"
)

// BoxArchiveCodes are the answers this build gives.
var BoxArchiveCodes = []BoxArchiveCode{BoxArchiveSealed, BoxArchiveUnsealed, BoxArchiveBusy,
	BoxArchiveReturning, BoxArchiveLater, BoxArchiveRefused, BoxArchiveWithdrawn, BoxArchiveRestarted}

// Valid reports whether this build knows the answer.
func (c BoxArchiveCode) Valid() bool { return slices.Contains(BoxArchiveCodes, c) }

// BoxArchiveReply is the keeper's answer to one ask.
type BoxArchiveReply struct {
	Version int `json:"v"`
	// Request is the id of the request this answers; Node the keeper's
	// process that answered, `{node}:{boot}`.
	Request string         `json:"request"`
	Node    string         `json:"node"`
	Code    BoxArchiveCode `json:"code"`
	// Boot is the keeper's process answering now, on [BoxArchiveRestarted].
	Boot string `json:"boot,omitempty"`
	// Object and Size are the sealed box's object, on [BoxArchiveSealed]: the
	// asker restores only a row naming this object.
	Object string `json:"object,omitempty"`
	Size   int64  `json:"size,omitempty"`
	// Loss is why there is no sealed box, on [BoxArchiveUnsealed].
	Loss executorkeep.BoxLoss `json:"loss,omitempty"`
	// Detail is the keeper's words, for the asker's log.
	Detail string `json:"detail,omitempty"`
}

// Answers is the id of the request this reply answers.
func (r BoxArchiveReply) Answers() string { return r.Request }

// ArchiveAsk is an admitted ask as the keeper's coordinator carries it out
// ([Coordinator.SealAsked]).
type ArchiveAsk struct {
	Request BoxArchiveRequest
	// AnswerBy is when the answer is due, on this node's runtime clock
	// ([BoxArchiveRequest.AnswerBy]).
	AnswerBy time.Time
	// Holds is nil where the asker holds the request's seat now, read where
	// the seat lease is agreed, [ErrAskerNotHolder] where it does not, and any
	// other error where that could not be read; the engine's, which resolves the
	// seat.
	Holds func(ctx context.Context) error
}

// ErrAskerNotHolder is an asker that does not hold the seat it asks for.
var ErrAskerNotHolder = errors.New("sandbox: another process holds the seat's lease, or none does")

// sealAsker is one ask waiting on a seal ([sealJob.askers]).
type sealAsker struct {
	by    time.Time
	holds func(ctx context.Context) error
}

// sealOutcome is how one seal ended ([Coordinator.sealKept]): the reason its
// box is deleted with ("" forgets it), why it was not sealed, the object
// named, whether the box is left kept as it was, nobody waiting for it or err
// saying what did not answer, and whether the seal was stopped before its name,
// the box left as it was.
type sealOutcome struct {
	loss    executorkeep.BoxLoss
	err     error
	object  objstore.Object
	left    bool
	stopped bool
}

// asksWaiting is how many asked seals wait for the sealer at once, beyond the
// seal running. ONE: a seal at the bound takes the asker's whole budget for a
// seal (internal/engine's wait derives from two), so a second waiter could only
// run out of time; it is told busy at once instead.
const asksWaiting = 1

// SealAsked carries out an admitted ask to seal the box kept for
// ask.Request.BaseTurn, answering by ask.AnswerBy or when ctx ends (the
// keeper withdrawing). Only a waiting box the base turn's row says this node
// keeps, for that conversation and seat, is sealed, and only while the asker
// holds the seat. A box a failed launch took is given back first, within the
// same time ([Coordinator.settleAsked]).
func (c *Coordinator) SealAsked(ctx context.Context, ask ArchiveAsk) BoxArchiveReply {
	req := ask.Request
	reply := BoxArchiveReply{Version: BoxArchiveWireVersion, Request: req.ID}
	unsealed := func(loss executorkeep.BoxLoss, detail string) BoxArchiveReply {
		reply.Code, reply.Loss, reply.Detail = BoxArchiveUnsealed, loss, detail
		return reply
	}
	refused := func(detail string) BoxArchiveReply {
		reply.Code, reply.Detail = BoxArchiveRefused, detail
		return reply
	}
	later := func(err error) BoxArchiveReply {
		if reply.Code, reply.Detail = BoxArchiveLater, err.Error(); ctx.Err() != nil {
			reply.Code, reply.Detail = BoxArchiveWithdrawn, "this node stopped answering asks"
		}
		return reply
	}
	m := c.mgr()
	store := hostRecordsIn(m)
	if store == nil {
		return c.namedOr(ctx, reply, req, "this node keeps no box")
	}
	r, found, err := recordOf(ctx, store, req.BaseTurn)
	overdue := BoxArchiveBusy
	if err == nil && found && r.Handle == req.Handle && r.unsettled() {
		switch why, unread := c.askLicensed(ctx, ask, r); {
		case unread != nil:
			return later(unread)
		case why != "":
			return refused(why)
		}
		overdue = BoxArchiveReturning
		within, stop := context.WithDeadline(ctx, ask.AnswerBy)
		err = c.settleAsked(within, m, store, r, req.Turn)
		stop()
		switch {
		case ctx.Err() != nil:
			reply.Code, reply.Detail = BoxArchiveWithdrawn, "this node stopped answering asks while the box was given back"
			return reply
		case err != nil:
			reply.Code, reply.Detail = overdue, "the ask's wait ran out before a failed launch had given the box back"
			return reply
		}
		r, found, err = recordOf(ctx, store, req.BaseTurn)
	}
	if err == nil && found && r.Handle == req.Handle && r.naming() {
		// SEALED ALREADY, its name not answered: what the log says of it now is the answer.
		within, stop := context.WithDeadline(ctx, ask.AnswerBy)
		err = c.settleName(within, m, r)
		stop()
		if err != nil {
			return later(fmt.Errorf("the box is sealed, and the log has not said that it names it: %w", err))
		}
		if r, found, err = recordOf(ctx, store, req.BaseTurn); err == nil && found && r.naming() {
			return later(errNameOpen)
		}
	}
	switch {
	case err != nil:
		return unsealed(executorkeep.BoxFailed, "the node's kept boxes could not be read: "+err.Error())
	case !found:
		return c.namedOr(ctx, reply, req, "no box is kept here for the turn")
	case r.Handle != req.Handle:
		return refused("the turn's box is kept for another seat")
	case r.TakenBy != "":
		// THE ASKING TURN'S OWN TAKE TOO: the box is no longer as it was kept.
		return unsealed(executorkeep.BoxTaken, "a turn on this node took the box")
	case r.Gone != "":
		// NAMED ON THE LOG as its record was closed ([Coordinator.sealBox]), or
		// gone for the reason it says.
		named := c.namedOr(ctx, reply, req, "the box is gone: "+string(r.Gone))
		if named.Code == BoxArchiveUnsealed {
			named.Loss = r.Gone
		}
		return named
	case r.newer():
		return unsealed(executorkeep.BoxFailed, "a later build wrote the box's record")
	case r.Handed != "":
		return unsealed(executorkeep.BoxFailed, "the box was not scrubbed since a launch last took it")
	}
	keeper := keeperIn(m, r.Placement)
	if why := c.sealOff(ctx, keeper); why != "" {
		return unsealed(executorkeep.BoxArchiveOff, why)
	}
	switch why, unread := c.askLicensed(ctx, ask, r); {
	case unread != nil:
		return later(unread)
	case why != "":
		return refused(why)
	}
	job, asker, busy := c.askSeal(ctx, m, r, ask)
	if busy != "" {
		reply.Code, reply.Detail = BoxArchiveBusy, busy
		return reply
	}
	due := time.NewTimer(time.Until(ask.AnswerBy))
	defer due.Stop()
	select {
	case <-job.done:
	case <-due.C:
		c.leaveSeal(job, asker)
		reply.Code, reply.Detail = overdue, "the ask's wait ran out before its box was sealed"
		return reply
	case <-ctx.Done():
		c.leaveSeal(job, asker)
		reply.Code, reply.Detail = BoxArchiveWithdrawn, "this node stopped answering asks while the box waited to be sealed"
		return reply
	}
	c.kept.mu.Lock()
	out, taken := job.outcome, job.taken
	c.kept.mu.Unlock()
	switch {
	case taken:
		return unsealed(executorkeep.BoxTaken, "a turn on this node took the box")
	case out.stopped:
		reply.Code, reply.Detail = BoxArchiveWithdrawn, "this node stopped sealing before the box was named"
		return reply
	case out.left && out.err != nil:
		return later(out.err)
	case out.left:
		return refused("the asker no longer held the seat, or waited no longer, when the box was sealed")
	case out.object.Key != (objstore.Key{}):
		reply.Code, reply.Object, reply.Size = BoxArchiveSealed, out.object.Key.String(), out.object.Size
		return reply
	case out.loss == executorkeep.BoxEvicted && out.err != nil:
		return unsealed(executorkeep.BoxFailed, out.err.Error())
	case out.loss != "":
		return unsealed(out.loss, errText(out.err))
	}
	return c.namedOr(ctx, reply, req, "the turn's session was released before its box was named")
}

// namedOr answers an ask whose box this node no longer keeps: sealed where the
// log names one for the base turn (an eviction sealed it first), else gone, or
// later where the log does not say.
func (c *Coordinator) namedOr(ctx context.Context, reply BoxArchiveReply, req BoxArchiveRequest,
	why string) BoxArchiveReply {

	if c.kept.archives != nil {
		row, err := c.kept.archives.Read(ctx, req.Handle, req.BaseTurn)
		if err == nil && row.ConversationKey == req.ConversationKey {
			reply.Code, reply.Object, reply.Size = BoxArchiveSealed, row.Object.Key.String(), row.Object.Size
			return reply
		}
		if err != nil && !errors.Is(err, ErrNoBoxArchive) {
			reply.Code, reply.Detail = BoxArchiveLater, why+", and whether it is sealed could not be read: "+err.Error()
			return reply
		}
	}
	reply.Code, reply.Loss, reply.Detail = BoxArchiveUnsealed, executorkeep.BoxGone, why
	return reply
}

// askLicensed is why the ask may not seal r, "" where it may: the base turn's
// row names a session, this conversation, and this node as its box's keeper,
// and the asker holds the seat. unread is why that could not be told.
func (c *Coordinator) askLicensed(ctx context.Context, ask ArchiveAsk, r KeptBox) (why string, unread error) {
	req := ask.Request
	if c.restore == nil {
		return "this node reads no session row to license the seal by", nil
	}
	row, err := c.restore.Session(ctx, r.Handle, r.Turn)
	switch {
	case errors.Is(err, ErrTurnRowNotFound):
		return "the base turn's row is gone", nil
	case err != nil:
		return "", fmt.Errorf("the base turn's row could not be read: %w", err)
	case !row.HasObject():
		return "the base turn's row names no session", nil
	case row.ConversationKey != req.ConversationKey:
		return "the base turn served another conversation", nil
	case row.KeptOn != c.node:
		return "the base turn's row does not name this node as its box's keeper", nil
	}
	switch err = ask.Holds(ctx); {
	case errors.Is(err, ErrAskerNotHolder):
		return "the asker does not hold the seat: " + err.Error(), nil
	case err != nil:
		return "", fmt.Errorf("whether the asker holds the seat could not be read: %w", err)
	}
	return "", nil
}

// askSeal joins ask to the seal of r's box, queuing one where none is: why it
// is busy instead, where an asked seal waits already.
func (c *Coordinator) askSeal(ctx context.Context, m *Manager, r KeptBox, ask ArchiveAsk) (*sealJob, *sealAsker, string) {
	asker := &sealAsker{by: ask.AnswerBy, holds: ask.Holds}
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	job, queued := c.kept.sealing[r.Box]
	if !queued || job.cancel == nil && len(job.askers) == 0 {
		waiting := 0
		for _, j := range c.kept.sealing {
			if j.cancel == nil && len(j.askers) > 0 {
				waiting++
			}
		}
		if waiting >= asksWaiting {
			return nil, nil, "an asked seal waits on this node already"
		}
	}
	if !queued {
		job = &sealJob{record: r, manager: m, done: make(chan struct{})}
		c.kept.sealing[r.Box] = job
	}
	if job.askers == nil {
		job.askers = map[*sealAsker]struct{}{}
	}
	job.askers[asker] = struct{}{}
	c.wakeSealer()
	log.InfoContext(ctx, "sandbox_kept_seal_asked", "sandbox_id", r.Box, "turn_id", r.Turn,
		"asking_turn", ask.Request.Turn, "asker", ask.Request.From, "bytes", r.Bytes,
		"detail", "the box is sealed ahead of the node's evictions for its conversation's next turn")
	return job, asker, ""
}

// leaveSeal takes asker off job, which no longer waits: a job not started,
// asked by nobody now and evicted by nothing, leaves the queue, its box kept.
func (c *Coordinator) leaveSeal(job *sealJob, asker *sealAsker) {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	delete(job.askers, asker)
	if job.cancel == nil && len(job.askers) == 0 && !job.evicted &&
		c.kept.sealing[job.record.Box] == job {
		delete(c.kept.sealing, job.record.Box)
		close(job.done)
	}
}

// sealWanted reports whether job's seal is still to be named: an eviction's
// always, an ask's only while one of its askers waits and holds the seat. Of
// the licence it re-reads the parts that can change after the ask's check, the
// wait and the lease. The base row's conversation is written only with the row
// and its keeper only at its turn's end (internal/executordomain), and the
// name's apply checks the row still names a session of that conversation; the
// record taken meanwhile is fenced by committing ([Coordinator.stopSealing]).
// unread is a waiting asker's lease that could not be read, none of them known to
// hold it.
func (c *Coordinator) sealWanted(ctx context.Context, job *sealJob) (wanted bool, unread error) {
	c.kept.mu.Lock()
	evicted := job.evicted
	askers := make([]*sealAsker, 0, len(job.askers))
	for a := range job.askers {
		askers = append(askers, a)
	}
	c.kept.mu.Unlock()
	if evicted {
		return true, nil
	}
	for _, a := range askers {
		if !time.Now().Before(a.by) {
			continue
		}
		switch err := a.holds(ctx); {
		case err == nil:
			return true, nil
		case !errors.Is(err, ErrAskerNotHolder):
			unread = err
		}
	}
	return false, unread
}

// errText is err's words, "" for none.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
