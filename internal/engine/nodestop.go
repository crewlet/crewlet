package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A NODE LEAVES BEHIND THAT ISN'T BACK IN SECONDS (ADR-3625). A restart leaves its agents'
// runs at work in their boxes, for the engine that follows. A node that is stopped may leave
// nothing that only it can do: a run in a box of its host, or a role no other node has. Which seats
// it keeps until then is [Engine.keepSeats].

// RolesNeedNode is a node whose company would be left without something it needs: a role no other
// node that takes work has.
type RolesNeedNode struct {
	Node string `json:"node"`
	// Roles are those, and Alone says of a node that is to stop that no other one takes work at all.
	Roles []placement.NodeRole `json:"roles"`
	Alone bool                 `json:"alone"`
}

func (r *RolesNeedNode) Error() string { return "engine: the company needs " + r.Node + ": " + r.Why() }

// Why is what would be missing, in a sentence's words.
func (r *RolesNeedNode) Why() string {
	switch {
	case r.Alone:
		return "no other node takes work"
	case len(r.Roles) == 1:
		return "no other node that takes work has the role " + words.And(r.Roles)
	}
	return "no other node that takes work has the roles " + words.Or(r.Roles)
}

// rolesSpare is nil where another node does each thing this one does for the company, and a
// [*RolesNeedNode] where none does; any other error is a fleet that couldn't be read. WHERE IT GOES FOR GOOD, the company
// does without the roles that its removal gives up, by the record as it is now.
func (e *Engine) rolesSpare(ctx context.Context, removes bool) error {
	others, err := e.othersAtWork(ctx)
	if err != nil {
		return err
	}
	needed := e.roleNeeded
	if removes {
		is, _, unread := e.backends.Fleet.NodeRemoval(ctx, e.id)
		if unread != nil {
			return fmt.Errorf("engine: read what the company does without once this node is gone: %w", unread)
		}
		needed = neededBeside(e.roleNeeded, is)
	}
	return rolesSpared(e.profile, others, needed, nil)
}

// neededBeside is needed but for the roles that the removal gives up.
func neededBeside(needed func(placement.NodeRole) bool, is coord.NodeRemoval) func(placement.NodeRole) bool {
	return func(role placement.NodeRole) bool { return needed(role) && !is.GivesUp(string(role)) }
}

// rolesSpared is nil where one of others does each thing that node does for the company and won't once it
// has only the roles that keeps holds of, nil for none of them, and a [*RolesNeedNode] where none does.
// needed is whether the company needs a node with a role.
func rolesSpared(node placement.NodeProfile, others []placement.NodeProfile,
	needed, keeps func(placement.NodeRole) bool) error {

	needs := &RolesNeedNode{Node: node.ID, Alone: keeps == nil && len(others) == 0}
	for _, role := range placement.Vocabulary() {
		does := func(n placement.NodeProfile) bool {
			return n.Roles.Has(role) && (role != placement.RoleSeats || n.PlacesSeats())
		}
		if keeps != nil && keeps(role) {
			continue
		}
		if node.Roles.Has(role) && needed(role) && !slices.ContainsFunc(others, does) {
			needs.Roles = append(needs.Roles, role)
		}
	}
	if len(needs.Roles) == 0 {
		return nil
	}
	return needs
}

// othersAtWork is every other node that takes work ([fleetWhere.atWorkBeside]).
func (e *Engine) othersAtWork(ctx context.Context) ([]placement.NodeProfile, error) {
	all, err := e.whereAll(ctx)
	if err != nil {
		return nil, err
	}
	return all.atWorkBeside(e.id), nil
}

// seatsElsewhere is the agents that another node may run once this one is gone, by handle, and for
// each whether one would start it now ([placement.Plan.Elsewhere]). BY WHERE EACH MAY RUN, not by who
// holds its seat at this moment: one between two holders has none. NOT ONE THAT WOULD WAIT FOR THIS
// NODE ([placement.Plan.Waits]), as none does once somebody removes it.
func (e *Engine) seatsElsewhere(ctx context.Context) (map[string]bool, error) {
	others, err := e.othersAtWork(ctx)
	if err != nil {
		return nil, err
	}
	elsewhere := map[string]bool{}
	plan, returns := placement.Over(e.Company().Seats(), others), !e.nodeRemoved(e.id)
	for _, seat := range plan.Placeable() {
		if may, starts := plan.Elsewhere(seat.ID); may && !(returns && plan.Waits(seat, e.id)) {
			elsewhere[seat.Handle] = starts
		}
	}
	return elsewhere, nil
}

// boxReadsWait is how long a node that isn't to wait goes on answering for the work it has ended:
// whoever holds each agent's seat reads its box back over this host, or the node itself where nobody
// comes, for what the run spent and its session, and a box that doesn't answer is given up after as
// long ([sandbox.ConnectGiveUp]).
const boxReadsWait = sandbox.ConnectGiveUp

// hostedJobs is the jobs in the boxes on this node's host, and their end ([sandbox.Waiter],
// [sandbox.Coordinator]).
type hostedJobs interface {
	Hosted(ctx context.Context) ([]sandbox.HostedJob, error)
	EndHosted(ctx context.Context, jobs []sandbox.HostedJob) (unended []string)
}

// hosted is this node's, nil where it runs no boxes.
func (e *Engine) hosted() hostedJobs {
	waiter, coordinator := e.sandboxWaiter.Load(), e.sandboxCoordinator()
	if waiter == nil || coordinator == nil {
		return nil
	}
	return struct {
		*sandbox.Waiter
		*sandbox.Coordinator
	}{waiter, coordinator}
}

// boxesHold is a node that can't stop yet, for what is in the boxes on its host.
type boxesHold struct {
	node string
	// atWork are the agents whose runs go on in one, and unread those whose run is over there and
	// whose result is still to be kept ([sandbox.Waiter.Hosted]), each named once.
	atWork, unread []string
}

func (b *boxesHold) Error() string { return "engine: " + b.node + " can't stop yet: " + b.Why() }

// Why is what is in them, in a sentence's words.
func (b *boxesHold) Why() string {
	var why []words.Said
	if len(b.atWork) > 0 {
		why = append(why, words.Said(words.AndMore(b.atWork, namesSaid)+
			oneOr(b.atWork, " still works in a box", " still work in boxes")+" on "+b.node))
	}
	if len(b.unread) > 0 {
		why = append(why, words.Said("what "+words.AndMore(b.unread, namesSaid)+" finished on "+b.node+
			" is still to be collected"))
	}
	return words.And(why)
}

// boxWait is what a node that stops knows of the jobs in its boxes, from one round of its wait to
// the next ([Engine.AwaitSpared]).
type boxWait struct {
	node string
	jobs hostedJobs
	// elsewhere is [Engine.seatsElsewhere], and ended is told of each run whose job was ended here.
	elsewhere func(ctx context.Context) (map[string]bool, error)
	ended     func(sandbox.PendingRun)

	// unended are the launches whose jobs work on after they were killed: nothing here ends them.
	unended map[string]bool
	// since is when a wait that isn't to be one had ended all that it could.
	since time.Time
}

func (e *Engine) boxWait() *boxWait {
	return &boxWait{node: e.id, jobs: e.hosted(), elsewhere: e.seatsElsewhere, unended: map[string]bool{},
		ended: func(run sandbox.PendingRun) {
			e.deliverNudge(sandbox.Nudge{TurnID: run.TurnID, LaunchID: run.LaunchID, Why: sandbox.NudgeEnded})
		}}
}

// hold is nil once nothing in the boxes holds the node, and a [*boxesHold] until then; any other
// error is one that kept that from being told. A node that isn't to wait (hurried) ends every job,
// and then waits for no longer than [boxReadsWait].
//
// WHAT IT LEAVES IS A GONE NODE'S: it finds a run in its box again if it is back within the host
// grace, and after that whoever holds the agent's seat goes on without the box.
func (b *boxWait) hold(ctx context.Context, hurried bool) error {
	if b.jobs == nil {
		return nil
	}
	held := b.round(ctx, hurried)
	switch {
	case held == nil || !hurried:
		return held
	case b.since.IsZero():
		b.since = time.Now()
	case time.Since(b.since) > boxReadsWait:
		log.WarnContext(ctx, "node_leaves_boxes", "node", b.node, "detail", waitsFor(held),
			"hint", "the node was told not to wait: it finds them again where it is started within "+
				"providers.sandbox.host_grace_seconds, after which their agents go on without them")
		return nil
	}
	return held
}

// round asks after the jobs once, and ends those that are to end: every one of a node that isn't
// to wait, and of any other those whose end is decided, which the reader of their boxes carries
// out where there is one.
func (b *boxWait) round(ctx context.Context, hurried bool) error {
	jobs, err := b.jobs.Hosted(ctx)
	var ends []sandbox.HostedJob
	for _, job := range jobs {
		if (hurried || job.Ending) && b.works(job) {
			ends = append(ends, job)
		}
	}
	if err == nil && len(ends) > 0 {
		for _, launch := range b.jobs.EndHosted(ctx, ends) {
			b.unended[launch] = true
		}
		for _, job := range ends {
			b.ended(job.Run)
		}
		jobs, err = b.jobs.Hosted(ctx)
	}
	if err != nil {
		return fmt.Errorf("engine: ask what is in the boxes on %s: %w", b.node, err)
	}
	return b.holding(ctx, jobs)
}

// works reports whether job is at work and can still be waited for or ended.
func (b *boxWait) works(job sandbox.HostedJob) bool {
	return job.AtWork && !b.unended[job.Run.LaunchID]
}

// holding is what jobs hold the node with, nil for nothing.
//
// A RUN THAT IS OVER HOLDS IT UNTIL ITS RESULT IS KEPT: its agent goes on elsewhere, and with the node
// gone the work would be done again. Whoever holds the seat reads it, or this node itself where nobody
// comes ([sandbox.WaiterOptions.Keep]). Where no other node may run the agent, nobody goes on with it
// before this one is started again, and its box is still there then.
func (b *boxWait) holding(ctx context.Context, jobs []sandbox.HostedJob) error {
	holds := &boxesHold{node: b.node}
	var over []string
	for _, job := range jobs {
		if agent := job.Run.AgentHandle; b.works(job) {
			holds.atWork = append(holds.atWork, agent)
		} else {
			over = append(over, agent)
		}
	}
	if len(over) > 0 {
		elsewhere, err := b.elsewhere(ctx)
		if err != nil {
			return err
		}
		holds.unread = slices.DeleteFunc(over, func(agent string) bool {
			_, may := elsewhere[agent]
			return !may
		})
	}
	for _, agents := range []*[]string{&holds.atWork, &holds.unread} {
		slices.Sort(*agents)
		*agents = slices.Compact(*agents)
	}
	if len(holds.atWork) == 0 && len(holds.unread) == 0 {
		return nil
	}
	return holds
}
