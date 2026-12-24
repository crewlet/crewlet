package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// findMakerTimeout bounds one question of a seat's boxes, which of them made the
// commits its inbox names: the events that name them wait aside for it, and past it
// they are routed as if no box had made their commit.
const findMakerTimeout = 10 * time.Second

// boxAnswer is what a run's box said of a commit: that it made it, that it did
// not, or, untold, nothing. The first two hold for the turn; a box that could not
// say is asked again for its run's next job, never twice for one.
type boxAnswer struct {
	job        string
	told, made bool
}

// boxAsks is what the seat's boxes are still to be asked, by turn.
type boxAsks map[string]boxAsk

type boxAsk struct {
	run     sandbox.PendingRun
	commits []string
}

// add puts commits to what run's box is still to be asked.
func (a boxAsks) add(run sandbox.PendingRun, commits ...string) {
	ask := a[run.TurnID]
	ask.run = run
	for _, commit := range commits {
		if !slices.Contains(ask.commits, commit) {
			ask.commits = append(ask.commits, commit)
		}
	}
	a[run.TurnID] = ask
}

// findMaker adds to work the run whose box made the commit ev names: a check
// that failed on a branch the run pushed with git names nothing else of the
// run's. Where a box has yet to say, it adds the question to asks and reports true,
// and ev waits aside for the answer ([Engine.askMakers]), only where one could change
// whose it is: never where it is worked, where a run already ranks first
// ([routed.farther], by capped) or was given it ([takerOf]), nor for the only run,
// already related. One a run's record holds is that run's whatever a box says.
//
// A BOX MADE IT, DID NOT, OR COULD NOT SAY, and only the first decides: one that
// made it is the maker whatever another failed to say, since a box that fetched the
// commit says it did not. Where none says so, or two do, ev is the next closest
// run's or a turn of its own.
func (e *Engine) findMaker(handle string, runs []sandbox.PendingRun, ev *events.Event, worked, capped bool,
	memo *routeMemo, work map[string]runWork, asks boxAsks) (waits bool) {

	o := e.originOf(handle, ev)
	if _, handed := takerOf(runs, ev, work); handed {
		return false
	}
	if o.commit == "" || worked || !relates(ev, o) || slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		at := routed{run, aboutRun(run, o, work[run.TurnID])}
		return at.rule != ruleNone && (len(runs) == 1 || at.farther(capped) == 0)
	}) {
		return false
	}
	var maker string
	id := ev.ID.String()
	if at := slices.IndexFunc(runs, func(run sandbox.PendingRun) bool { return memo.holds(run, id) }); at >= 0 {
		maker = runs[at].TurnID
	} else {
		for _, run := range runs {
			if memo.owes(o.commit, run) {
				asks.add(run, o.commit)
				waits = true
			}
		}
		maker = memo.makerOf(o.commit)
	}
	if maker != "" && !waits {
		w := work[maker]
		w.made = append(w.made, o.commit)
		work[maker] = w
	}
	return waits
}

// makerKey is the key an event waits aside under on the seat's inbox while its boxes
// are asked which of them made its commit. No run holds it.
const makerKey = "commit-maker"

// boxQuestion is a seat's question of its boxes now out, for route's memo: how it is
// stopped, and what was asked since, which is the next one.
type boxQuestion struct {
	stop  context.CancelFunc
	route *seatRoute
	next  boxAsks
}

// askMakers has the boxes of asks asked beside handle's inbox: NEITHER ITS ROUTER NOR
// ITS DISPATCHER WAITS, since each reads the seat's mail one at a time. ONE QUESTION
// OF A SEAT IS OUT AT A TIME, with all its own time, and WHAT IS ASKED MEANWHILE IS THE
// NEXT ONE, whole, so an event waits for two at most. As each ends, what waits under
// [makerKey] is handed back and the router reads again. An end before the event is set
// aside hands it back too ([queue.EventQueue.Readmit]).
//
// It ends early as the seat's last run leaves, and with the node's routers
// ([Engine.stopRouters]), which hands nothing back: the event was acknowledged to
// nobody, and the inbox's own end returns it.
func (e *Engine) askMakers(ctx context.Context, handle string, route *seatRoute, asks boxAsks) {
	routers := &e.wakeRouters
	routers.mu.Lock()
	defer routers.mu.Unlock()
	if routers.stopped {
		return
	}
	if out := routers.asked[handle]; out != nil {
		if out.route != route {
			out.route, out.next = route, boxAsks{} // The seat's runs left meanwhile.
		}
		for _, ask := range asks {
			out.next.add(ask.run, ask.commits...)
		}
		return
	}
	// PAST THE READ THAT ASKED, which waits for no answer.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if routers.asked == nil {
		routers.asked = map[string]*boxQuestion{}
	}
	out := &boxQuestion{stop: cancel, route: route, next: boxAsks{}}
	routers.asked[handle] = out
	routers.asking.Go(func() {
		defer cancel()
		for more := true; more; {
			e.findOut(ctx, handle, route, asks)
			routers.mu.Lock()
			route, asks, out.next = out.route, out.next, boxAsks{}
			if more = len(asks) > 0 && ctx.Err() == nil; !more {
				delete(routers.asked, handle)
			}
			stopped := routers.stopped
			routers.mu.Unlock()
			if !stopped {
				e.handBackAsked(context.WithoutCancel(ctx), handle)
			}
		}
	})
}

// handBackAsked hands back what waited on handle's boxes, and has the router read.
func (e *Engine) handBackAsked(ctx context.Context, handle string) {
	if rt := e.sandbox.Load(); rt != nil {
		if n, err := rt.coordinator.HandBack(ctx, handle, makerKey); err != nil {
			log.WarnContext(ctx, "seat_commit_maker_hand_back_failed", "seat", handle, "error", err.Error(),
				"detail", "a failed check waits on until the next one is asked about, or this node lets the seat go")
		} else {
			log.DebugContext(ctx, "seat_commit_maker_handed_back", "seat", handle, "deliveries", n,
				"detail", "the seat's boxes were asked which of them made the commit")
		}
	}
	e.nudgeRouter(handle)
}

// findOut asks the boxes of asks, all at once, which of the commits each made, and
// records what they said in route's memo: one question of a box for every commit, all
// within [findMakerTimeout], outside route's lock. ctx's end answers nothing.
func (e *Engine) findOut(ctx context.Context, handle string, route *seatRoute, asks boxAsks) {
	route.mu.Lock()
	for turn, ask := range asks {
		ask.commits = slices.DeleteFunc(ask.commits, func(c string) bool { return !route.memo.owes(c, ask.run) })
		if asks[turn] = ask; len(ask.commits) == 0 {
			delete(asks, turn)
		}
	}
	route.mu.Unlock()
	asking, cancel := context.WithTimeout(ctx, findMakerTimeout)
	defer cancel()
	turns := slices.Sorted(maps.Keys(asks))
	made, errs := make([][]string, len(turns)), make([]error, len(turns))
	var boxes sync.WaitGroup
	for i, turn := range turns {
		boxes.Go(func() { made[i], errs[i] = e.boxMade(asking, asks[turn].run, asks[turn].commits) })
	}
	boxes.Wait()
	if ctx.Err() != nil {
		return
	}
	route.mu.Lock()
	defer route.mu.Unlock()
	var unknown []string
	for i, turn := range turns {
		for _, commit := range asks[turn].commits {
			did := slices.Contains(made[i], commit)
			route.memo.answer(commit, turn, boxAnswer{job: asks[turn].run.LaunchID, told: did || errs[i] == nil, made: did})
			if errs[i] != nil && !did && !slices.Contains(unknown, commit) {
				unknown = append(unknown, commit)
			}
		}
	}
	unknown = slices.DeleteFunc(unknown, func(c string) bool { return route.memo.makerOf(c) != "" })
	if len(unknown) > 0 {
		log.InfoContext(ctx, "seat_commit_maker_unknown", "seat", handle, "commits", unknown,
			"error", errors.Join(errs...).Error(), "detail", "a check failed on a commit and a run's box could not "+
				"say whether it made it; the event goes to the next closest run, or runs as a turn of its own")
	}
}

// boxMade is those of commits that run's box made, an error where it could not
// say of the rest: gone, paused (a reader resumes nothing), silent, or on
// another node's host, which is that node's alone to touch.
func (e *Engine) boxMade(ctx context.Context, run sandbox.PendingRun, commits []string) ([]string, error) {
	rt := e.sandbox.Load()
	if rt == nil || rt.coordinator.Manager() == nil {
		return nil, fmt.Errorf("engine: run %s: this node reaches no box", run.TurnID)
	}
	if run.LaunchNode != e.id {
		return nil, fmt.Errorf("engine: the box of run %s is on node %s's host", run.TurnID, run.LaunchNode)
	}
	box, _, err := rt.coordinator.Manager().Attach(ctx, sandbox.Placement(run.Placement), run.SandboxID, run.Harness)
	if err != nil {
		return nil, fmt.Errorf("engine: reach the box of run %s: %w", run.TurnID, err)
	}
	made, err := sandbox.MadeCommits(ctx, box, commits)
	if err != nil {
		return made, fmt.Errorf("engine: run %s: %w", run.TurnID, err)
	}
	return made, nil
}

// owes reports whether run's box is still to be asked of commit: one it works in
// that has not said, nor failed to for this job.
func (m *routeMemo) owes(commit string, run sandbox.PendingRun) bool {
	if run.SandboxID == "" || !slices.Contains(sandbox.Holding, run.Status) {
		return false
	}
	said, asked := m.boxes[commit][run.TurnID]
	return !asked || !said.told && said.job != run.LaunchID
}

// answer records what the box of turn said of commit. What it said once stands.
func (m *routeMemo) answer(commit, turn string, said boxAnswer) {
	if m.boxes[commit][turn].told {
		return
	}
	if m.boxes[commit] == nil {
		m.boxes[commit] = map[string]boxAnswer{}
	}
	m.boxes[commit][turn] = said
}

// makerOf is the one turn whose box said it made commit, "" where none did or
// two.
func (m *routeMemo) makerOf(commit string) string {
	maker := ""
	for turn, said := range m.boxes[commit] {
		if said.made && maker != "" {
			return ""
		}
		if said.made {
			maker = turn
		}
	}
	return maker
}
