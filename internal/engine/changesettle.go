package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A linked change reaches its item (ADR-0121): a pull request a task waits on,
// merged or closed on its host, is recorded on the task by the engine, with no
// agent's turn, learned by the webhook as it arrives or by the poll of the open
// ones, and the task's holder is told to update it.

// changeSettleName names a settle's operation.
const changeSettleName = "change-settled"

// settleChange records ref's settle on every live task waiting on it, through
// this node's own tracker: false where this node holds none, whose settle the
// poll of a node that does makes instead.
func (e *Engine) settleChange(ctx context.Context, ref string, s worklet.ChangeSettlement) (int, bool, error) {
	n := e.native.Load()
	if n == nil || n.writer == nil || n.trackerReader == nil {
		return 0, false, nil
	}
	tasks, err := n.trackerReader.WaitingOnChange(ctx, ref, statelog.DefaultReadLevel(statelog.SurfaceSeat))
	if err != nil {
		return 0, true, err
	}
	s.Ref = ref
	settled := 0
	for _, task := range tasks {
		// KEYED ON THE HOST'S OWN INSTANT, which the webhook and the poll
		// both read, so the two (and every app's copy of one delivery) write once.
		op := statelog.DeriveOpID(s.At, changeSettleName, task.ID, ref, s.State)
		if _, err := n.writer.SettleChange(ctx, op, task, s); err != nil {
			return settled, true, fmt.Errorf("engine: record %s %s on task %s: %w", ref, s.State, task.ID, err)
		}
		settled++
	}
	return settled, true, nil
}

// observeInbound takes from a delivery what it says to the engine itself, whomever it
// wakes: a change at a code host that ended, and a page of the wiki that is another one.
func (e *Engine) observeInbound(ctx context.Context, source string, w types.RawWebhook) {
	e.observeSettled(ctx, source, w)
	e.observeWritten(ctx, source, w)
}

// observeSettled settles the change that a code host's delivery says was merged or
// closed, on the tasks waiting on it. A failure is logged and left to the
// poll, which settles what a delivery could not.
func (e *Engine) observeSettled(ctx context.Context, source string, w types.RawWebhook) {
	said, ok := e.codeHosts.Settled(source, w)
	if !ok {
		return
	}
	ref, refused := e.codeHosts.ChangeRef(said.Address)
	if ref == "" {
		if refused != "" {
			log.DebugContext(ctx, "change_settle_not_the_companys", "change", said.Address)
		}
		return
	}
	s, ok := settledAs(said.State, said.At, source, worklet.SettledByWebhook)
	if !ok {
		return
	}
	settled, held, err := e.settleChange(ctx, ref, s)
	switch {
	case err != nil:
		log.WarnContext(ctx, "change_settle_failed", "change", ref, "state", s.State, "error", err,
			"detail", "the poll of open changes settles it instead")
	case held && settled > 0:
		log.InfoContext(ctx, "change_settled", "change", ref, "state", s.State, "tasks", settled,
			"source", worklet.SettledByWebhook)
	}
}

// The poll of open changes: what no webhook delivered is learned from the host.
const (
	// changePollBatch bounds one pass: the open changes it asks the host about.
	changePollBatch = 50
	// changePollGrace leaves a change settled this recently to its webhook,
	// so a settle by the poll is one a delivery missed for at least this long.
	changePollGrace = 10 * time.Minute
)

// changePoll is where the last pass stopped, so the next resumes after it,
// and the changes the host would not let it read, each asked again later.
type changePoll struct {
	mu         sync.Mutex
	after      string
	unreadable map[string]unreadableChange
	// askedUnread is a pass that could not read the held merge asks, said once.
	askedUnread bool
	// batch and asked override changePollBatch and the held merge asks, for a
	// test.
	batch int
	asked func(context.Context) (map[string]bool, error)
}

// deadWaitGrace is how long a wait on a change stands before nothing moving it
// is recorded (ADR-0128): a turn that waits on its pull request and then asks
// for its review ends within minutes, and the poll that reads it runs every
// fifteen, so a wait is judged on the first pass after its turn is over.
const deadWaitGrace = 15 * time.Minute

// deadWaitName names a dead wait's operation.
const deadWaitName = "dead-wait"

// unreadableChange is when a change the host refused is next asked about, and
// how long the wait before that was.
type unreadableChange struct {
	until time.Time
	wait  time.Duration
}

// The back-off of a change the host refused to show: an hour, doubling to a day.
const (
	unreadableFirst = time.Hour
	unreadableMost  = 24 * time.Hour
)

// openChangesPending is the poll's gate: a code host, and a change some
// task still waits on.
func (e *Engine) openChangesPending(ctx context.Context) (bool, error) {
	n := e.native.Load()
	if n == nil || n.trackerReader == nil || !e.codeHosts.Any() {
		return false, nil
	}
	open, err := n.trackerReader.OpenChanges(ctx, "", 1, statelog.ReadStale)
	return len(open) > 0, err
}

// pollChanges asks the hosts about up to changePollBatch open changes under
// the company's owners, after the last pass's, as the agents' own accounts,
// and settles each that merged or closed more than changePollGrace ago; of
// each still open it records on the tasks waiting on it whether anything moves
// it (ADR-0128). A host that asks to wait is asked nothing more in this pass,
// and the next one starts where it did.
func (e *Engine) pollChanges(ctx context.Context, now, _ time.Time) (int64, error) {
	n := e.native.Load()
	if n == nil || n.trackerReader == nil || !e.codeHosts.Any() {
		return 0, nil
	}
	e.changePoll.mu.Lock()
	after, batch := e.changePoll.after, cmp.Or(e.changePoll.batch, changePollBatch)
	e.changePoll.mu.Unlock()
	refs, err := n.trackerReader.OpenChanges(ctx, after, batch, statelog.ReadStale)
	if err != nil {
		return 0, err
	}
	next := ""
	if len(refs) == batch {
		next = refs[len(refs)-1]
	}
	// THE HELD MERGE ASKS ONCE A PASS; unread, no wait is judged dead or alive.
	asked, askedRead := e.mergesAsked(ctx)
	reached, settled, waits := after, int64(0), map[string]bool{}
	for _, ref := range refs {
		change, ours := e.codeHosts.Change(ref)
		if ours && waits[change.Host.Connection] {
			continue
		}
		f, read, wait := codehost.Facts{}, false, false
		if ours {
			f, read, wait = e.pollChange(ctx, change, now)
		}
		if wait {
			// THE HOST ASKED FOR A WAIT: the next pass starts at this change.
			if len(waits) == 0 {
				next = reached
			}
			waits[change.Host.Connection] = true
			continue
		}
		reached = ref
		if !read {
			continue
		}
		s, done := settledAs(f.State, f.At, change.Host.Connection, worklet.SettledByPoll)
		if !done {
			if askedRead {
				if err := e.judgeWaits(ctx, ref, f, asked[ref], now); err != nil {
					return settled, err
				}
			}
			continue
		}
		if now.Sub(s.At) < changePollGrace {
			continue
		}
		count, _, err := e.settleChange(ctx, ref, s)
		if err != nil {
			return settled, err
		}
		settled += int64(count)
	}
	e.changePoll.mu.Lock()
	e.changePoll.after = next
	e.changePoll.mu.Unlock()
	return settled, nil
}

// pollChange reads one open change of the company's: what its host says of it,
// whether it could be read, and whether the host asked for a wait. One the host
// refused waits out its back-off, said once.
func (e *Engine) pollChange(ctx context.Context, change codehost.Change, now time.Time) (codehost.Facts, bool, bool) {
	ref := change.Ref()
	e.changePoll.mu.Lock()
	held, waiting := e.changePoll.unreadable[ref]
	e.changePoll.mu.Unlock()
	if waiting && now.Before(held.until) {
		return codehost.Facts{}, false, false
	}
	f, err := e.codeHosts.Read(ctx, "", change, codehost.Want{Reviews: true})
	switch {
	case errors.Is(err, codehost.ErrWait):
		return codehost.Facts{}, false, true
	case err != nil:
		wait := unreadableFirst
		if waiting {
			wait = min(2*held.wait, unreadableMost)
		} else {
			log.WarnContext(ctx, "change_poll_unreadable", "change", ref, "error", err,
				"detail", "the tasks waiting on it stay blocked until an agent's account can read it "+
					"or a person removes the wait; it is asked again after a growing wait")
		}
		e.changePoll.mu.Lock()
		if e.changePoll.unreadable == nil {
			e.changePoll.unreadable = map[string]unreadableChange{}
		}
		e.changePoll.unreadable[ref] = unreadableChange{until: now.Add(wait), wait: wait}
		e.changePoll.mu.Unlock()
		return codehost.Facts{}, false, false
	}
	if waiting {
		e.changePoll.mu.Lock()
		delete(e.changePoll.unreadable, ref)
		e.changePoll.mu.Unlock()
	}
	return f, true, false
}

// judgeWaits records on every task waiting on the open change ref whether
// anything moves it at its head: a dead wait once the wait has stood
// deadWaitGrace, recorded once per head, and ended once something moves it.
func (e *Engine) judgeWaits(ctx context.Context, ref string, f codehost.Facts, asked bool,
	now time.Time) error {

	n := e.native.Load()
	if n == nil || n.writer == nil || n.trackerReader == nil {
		return nil
	}
	tasks, err := n.trackerReader.WaitingOnChange(ctx, ref, statelog.DefaultReadLevel(statelog.SurfaceSeat))
	if err != nil {
		return err
	}
	dead := f.State == codehost.Open && !f.Moving() && !asked
	for _, task := range tasks {
		had, recorded := task.DeadWaits[ref]
		switch {
		case !dead && recorded:
			op := statelog.DeriveOpID(now, deadWaitName, task.ID, ref, "ended")
			if _, err := n.writer.EndDeadWait(ctx, op, task, ref); err != nil {
				return fmt.Errorf("engine: record %s moving again on task %s: %w", ref, task.ID, err)
			}
			log.InfoContext(ctx, "dead_wait_ended", "change", ref, "task", task.Key)
		case !dead || (recorded && had.Head == f.Head) || now.Sub(waitedSince(task, ref)) < deadWaitGrace:
		default:
			op := statelog.DeriveOpID(now, deadWaitName, task.ID, ref, f.Head)
			if _, err := n.writer.RecordDeadWait(ctx, op, task, worklet.DeadWait{Ref: ref, Head: f.Head,
				Author: f.Author, Draft: f.Draft, At: now.UTC()}); err != nil {
				return fmt.Errorf("engine: record nothing moving %s on task %s: %w", ref, task.ID, err)
			}
			log.InfoContext(ctx, "dead_wait_recorded", "change", ref, "task", task.Key, "head", f.Head,
				"holder", task.Assignee)
		}
	}
	return nil
}

// waitedSince is when task began waiting on ref, zero where its edge says not.
func waitedSince(task worklet.Task, ref string) time.Time {
	for _, r := range task.Relations {
		if r.Kind == worklet.RelationWaitingOn && r.Other == ref {
			return r.CreatedAt
		}
	}
	return time.Time{}
}

// mergesAsked is every change a held ask_to_merge call waits on an answer for,
// by tracker name, and false where the held calls could not all be read.
func (e *Engine) mergesAsked(ctx context.Context) (map[string]bool, bool) {
	e.changePoll.mu.Lock()
	read := e.changePoll.asked
	e.changePoll.mu.Unlock()
	if read == nil {
		read = e.heldMergeAsks
	}
	asked, err := read(ctx)
	e.changePoll.mu.Lock()
	was := e.changePoll.askedUnread
	e.changePoll.askedUnread = err != nil
	e.changePoll.mu.Unlock()
	switch {
	case err != nil && !was:
		log.WarnContext(ctx, "dead_wait_asks_unread", "error", err.Error(),
			"detail", "no wait on a pull request is judged dead or moving until the held merge asks "+
				"read again, so nobody is handed one back meanwhile; said again once they read")
	case err == nil && was:
		log.InfoContext(ctx, "dead_wait_asks_read")
	}
	return asked, err == nil
}

// heldMergeAsks reads the fleet's held ask_to_merge calls still waiting on an
// answer, each opened for the change it names.
func (e *Engine) heldMergeAsks(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if e.backends == nil || e.backends.Fleet == nil {
		return out, nil
	}
	runs, err := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime).ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the held calls: %w", err)
	}
	seal := sandbox.NewCallSeal(e.cipher)
	for _, run := range runs {
		held := run.HeldCall
		if held == nil || held.Act != string(delegated.KindPRMerge) || run.Ending != nil ||
			run.LaunchID != held.LaunchID || !slices.Contains(sandbox.Awaiting, run.Status) {
			continue
		}
		args, err := seal.OpenRawArguments(run.TurnID, *held)
		if err != nil {
			return nil, fmt.Errorf("engine: open the merge ask held on %s's run: %w", run.AgentHandle, err)
		}
		change, _ := args["change"].(string)
		if ref, _ := e.codeHosts.ChangeRef(change); ref != "" {
			out[ref] = true
		}
	}
	return out, nil
}

// CodeHosts are the company's code hosts, as this node reads them now.
func (e *Engine) CodeHosts() *codehost.Hosts { return &e.codeHosts }

// settledAs is what a task keeps of a change that was merged or closed at an
// instant its host names, and whether this one was. host is the connection to it.
func settledAs(state codehost.State, at time.Time, host, source string) (worklet.ChangeSettlement, bool) {
	s := worklet.ChangeSettlement{At: at.UTC(), Source: source, Host: host}
	switch state {
	case codehost.Merged:
		s.State = worklet.ChangeMerged
	case codehost.Closed:
		s.State = worklet.ChangeClosed
	default:
		return worklet.ChangeSettlement{}, false
	}
	return s, !at.IsZero()
}
