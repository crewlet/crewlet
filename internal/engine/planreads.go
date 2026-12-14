package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/rendezvous"
)

// THE PLAN READER reads every model sign-in's plan with no model call
// ([harness.Provider.ReadPlan]), so a member's state comes from its plan and no
// call is a probe. One node reads each sign-in: the first, in rendezvous order,
// of the live nodes signing it in with a login, and the node ranked k takes
// over once the newest reading is k read intervals old. Readings travel on the
// status records' model limits, which every node keeps ([harness.Plan.Heard]).
// A sign-in is read at once when first seen here and when a call hears a limit,
// and a peer's reading is restated on this node's clock as it is heard
// ([receipt]).
//
// Who has to agree: nobody. A reading is the vendor's word about an account.

// planReadInterval is how often a sign-in is read: the read's endpoint refused
// a burst past five reads and held one read every 30 s for minutes (measured),
// so one per sign-in every five minutes is a tenth of that, and keeps a reading
// fresh well inside [llm.LimitStaleAfter].
const planReadInterval = 5 * time.Minute

// planReadCeiling bounds the back-off after failed reads: [llm.LimitStaleAfter],
// by when the last reading has gone stale anyway.
const planReadCeiling = llm.LimitStaleAfter

// planReadJitter spreads each sign-in's reads a fifth either side of the
// interval, so the reads of many sign-ins, and of a restarted fleet, do not align.
const planReadJitter = 0.2

// planReadBeat is how often the reader looks at what is due.
const planReadBeat = 15 * time.Second

// planReadHeardGap is the least time between two reads a heard limit asks for,
// so several seats meeting one limit cost one read.
const planReadHeardGap = time.Minute

// planReads is the reader's state and its loop.
type planReads struct {
	mu   sync.Mutex
	rows map[harness.SignInID]*planReadRow
	// heard is every peer reading as restated at its first hearing, by
	// what the peer reported, kept while it still reports it.
	heard map[peerReading]heardReading

	cancel context.CancelFunc
	done   chan struct{}
}

// planReadRow is what this node keeps of one sign-in's reads.
type planReadRow struct {
	// first is when this node first saw the sign-in, next the earliest it
	// reads it again, asked the last read a heard limit asked for.
	first, next, asked time.Time
	failures           int
	// off is a read that ran a model turn: not read again by this build.
	off bool
}

// peerReading is one reading a peer reports: the node, the sign-in, the
// window and the peer's Seen as shown, compared only for equality.
type peerReading struct {
	node   string
	id     harness.SignInID
	window string
	shown  time.Time
}

// heardReading is a peer reading restated at its first hearing: when it was
// seen and when its window turns over (zero where unknown), on this node's
// clock, never published as anybody's but this node's plan's.
type heardReading struct {
	seen, resetsAt time.Time
}

// startPlanReads reads every sign-in now and keeps them read.
func (e *Engine) startPlanReads(ctx context.Context) {
	r := &e.planReads
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancel, r.done = cancel, make(chan struct{})
	go func() {
		defer close(r.done)
		ticker := time.NewTicker(planReadBeat)
		defer ticker.Stop()
		for {
			e.readPlans(loopCtx)
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// stopPlanReads ends the loop and waits for it.
func (e *Engine) stopPlanReads() {
	if e.planReads.cancel == nil {
		return
	}
	e.planReads.cancel()
	<-e.planReads.done
}

// planEntries is one entry per sign-in of the active revision whose plan can be
// read here, the first by key.
func (e *Engine) planEntries() map[harness.SignInID]*harness.Provider {
	out := map[harness.SignInID]*harness.Provider{}
	entries := e.loginEntries()
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		agent := entries[key]
		if id := agent.SignInID(); id != "" && agent.ReadsPlan() && out[id] == nil {
			out[id] = agent
		}
	}
	return out
}

// readPlans takes in what the other nodes read and reads each sign-in that is
// due here.
func (e *Engine) readPlans(ctx context.Context) {
	entries := e.planEntries()
	if len(entries) == 0 {
		e.planReads.mu.Lock()
		e.planReads.rows, e.planReads.heard = nil, nil
		e.planReads.mu.Unlock()
		return
	}
	nodes, err := e.liveModelRows(ctx)
	read := err == nil
	if !read {
		// Read as if alone: a store outage must not stop every node reading.
		nodes = nil
	}
	// THE BUCKET'S CLOCK, read after the rows it judges, and this node's own
	// instant right after it ([receipt]).
	statusNow, err := e.statusClock(ctx)
	//fleettime:local peers' readings are restated on it, then judged on this node's clock alone.
	now := e.now()
	if err != nil {
		statusNow = coord.StoreNow[coord.InNodeStatus]{}
		if len(nodes) > 0 {
			log.WarnContext(ctx, "llm_plan_read_status_clock_unread", "error", err.Error(), "age_unread", true,
				"detail", "peers' readings are dated by their own spans alone, as at their rows' writes, "+
					"so they go stale and turn over late, never early")
		}
	}
	self := e.selfNode()
	r := &e.planReads
	r.mu.Lock()
	if r.rows == nil {
		r.rows = map[harness.SignInID]*planReadRow{}
	}
	for id := range r.rows {
		if entries[id] == nil {
			delete(r.rows, id)
		}
	}
	r.mu.Unlock()
	peers := r.receive(statusNow, now)
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		if ctx.Err() != nil {
			return
		}
		agent := entries[id]
		_, wasOut := agent.SitOut()
		rank := peers.hearFrom(agent, id, nodes, self)
		r.mu.Lock()
		row := r.rows[id]
		if row == nil {
			row = &planReadRow{first: now}
			r.rows[id] = row
		}
		due := planReadDue(*row, rank, agent.Plan().LastRead(), agent.Plan().ReadWanted(), now)
		if due && agent.Plan().ReadWanted().After(agent.Plan().LastRead()) {
			row.asked = now
		}
		r.mu.Unlock()
		if due {
			e.readPlan(ctx, id, agent)
		}
		if _, isOut := agent.SitOut(); wasOut && !isOut {
			e.rearmProbesOn(ctx, id)
		}
	}
	// An unread record keeps all that was heard, so a blip restates nothing
	// anew.
	if read {
		r.settle(peers)
	}
}

// receive opens one pass's hearing of the peers, at statusNow on the bucket's
// clock and now on this node's.
func (r *planReads) receive(statusNow coord.StoreNow[coord.InNodeStatus], now time.Time) *receipt {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &receipt{statusNow: statusNow, now: now, held: r.heard, kept: map[peerReading]heardReading{}}
}

// settle keeps what pass p heard and forgets what no peer reports any more.
func (r *planReads) settle(p *receipt) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heard = p.kept
}

// rearmProbesOn fires every provider-park probe whose chain names an entry on
// sign-in id, as a person's Clear does: a reading ended its sit-out, so seats
// parked on it are tried again now rather than at the reset they waited for.
func (e *Engine) rearmProbesOn(ctx context.Context, id harness.SignInID) {
	for key, agent := range e.loginEntries() {
		if agent.SignInID() == id {
			e.rearmLimitProbesNaming(ctx, key)
		}
	}
}

// receipt is one pass's hearing of the peers' readings: the bucket's clock and
// this node's instant beside it, the readings restated on earlier passes, and
// those this pass heard.
//
// A PEER'S READING IS RESTATED AT RECEIPT: seen its age before the hearing,
// turning over its time left after, both judged from the peer's row stamp on
// the node status bucket's clock, so its writer's Seen and ResetsAt decide
// nothing and the plan judges it as one of its own. Each is restated once and
// held while the peer reports it, so a pass that hears nothing new hands the
// plan nothing new.
type receipt struct {
	statusNow coord.StoreNow[coord.InNodeStatus]
	now       time.Time
	held      map[peerReading]heardReading
	kept      map[peerReading]heardReading
}

// hearFrom keeps on agent's plan every reading another live node published
// for sign-in id, restated at receipt, and answers this node's rank among the
// nodes that read it: those signing it in with a login, this one included.
func (p *receipt) hearFrom(agent *harness.Provider, id harness.SignInID, nodes map[string][]coord.ModelStatus,
	self string) int {
	short := id.Short()
	readers := []string{self}
	for node, rows := range nodes {
		if node == self {
			continue
		}
		reads := false
		for _, row := range rows {
			if row.Plan != short {
				continue
			}
			agent.Plan().Heard(p.limitsOf(node, id, row))
			reads = reads || (row.Resolves && row.SignIn == string(harness.RouteCredentials))
		}
		if reads {
			readers = append(readers, node)
		}
	}
	return slices.Index(rendezvous.Order(short, readers), self)
}

// limitsOf is node's row's limits in harness's words, each restated at its
// first hearing: seen its age before now, turning over its time left after.
func (p *receipt) limitsOf(node string, id harness.SignInID, row coord.ModelStatus) []harness.Limit {
	out := make([]harness.Limit, 0, len(row.Limits))
	for _, l := range row.Limits {
		reading := llm.LimitReading{Window: llm.LimitWindow(l.Window), Hours: l.Hours, Model: l.Model,
			State: llm.LimitState(l.State), Used: l.Used}
		if !reading.Window.Valid() || !reading.State.Valid() || l.Seen.IsZero() {
			continue
		}
		key := peerReading{node: node, id: id, window: reading.Key(), shown: l.Seen}
		at, held := p.held[key]
		if !held {
			at.seen = p.now.Add(-row.LimitAge(l, p.statusNow))
			if left, known := row.LimitLeft(l, p.statusNow); known {
				at.resetsAt = p.now.Add(left)
			}
		}
		p.kept[key] = at
		reading.ResetsAt = at.resetsAt
		out = append(out, harness.Limit{LimitReading: reading, Seen: at.seen, Read: l.Read})
	}
	return out
}

// planReadDue reports whether this node, at rank among a sign-in's readers,
// reads it now: never before row.next, at once for a limit heard since the last
// reading, and otherwise once the newest reading (or this node's first sight
// of the sign-in) is rank intervals old, so rank 0 reads on its own schedule.
func planReadDue(row planReadRow, rank int, newest, wanted, now time.Time) bool {
	if row.off || rank < 0 || now.Before(row.next) {
		return false
	}
	if wanted.After(newest) && now.Sub(row.asked) >= planReadHeardGap {
		return true
	}
	since := row.first
	if newest.After(since) {
		since = newest
	}
	return rank == 0 || now.Sub(since) >= time.Duration(rank)*planReadInterval
}

// readPlan reads one sign-in now and schedules its next read: a jittered
// interval after a reading, a doubling back-off after a failure.
func (e *Engine) readPlan(ctx context.Context, id harness.SignInID, agent *harness.Provider) {
	before, wasOut := agent.SitOut()
	readings, err := agent.ReadPlan(ctx)
	now := e.now()
	r := &e.planReads
	r.mu.Lock()
	row := r.rows[id]
	if row == nil {
		row = &planReadRow{first: now}
		r.rows[id] = row
	}
	switch {
	case err == nil:
		row.failures = 0
		row.next = now.Add(backoff.Jitter(planReadInterval, planReadJitter))
	case errors.Is(err, harness.ErrPlanReadRanModel):
		row.off = true
	default:
		row.failures++
		row.next = now.Add(backoff.Doubling(row.failures, planReadInterval, planReadCeiling))
	}
	next := row.next
	r.mu.Unlock()
	if err != nil {
		log.WarnContext(ctx, "llm_plan_read_failed", "provider", agent.Key(), "plan", id.Short(),
			"error", err.Error(), "next", next.UTC().Format(time.RFC3339),
			"detail", "a failed read changes nothing: the sign-in keeps its last reading, and a "+
				"sit-out runs to its reset")
		return
	}
	after, isOut := agent.SitOut()
	switch {
	case isOut && (!wasOut || !after.Until.Equal(before.Until)):
		log.InfoContext(ctx, "llm_plan_read_sat_out", "provider", agent.Key(), "plan", id.Short(),
			"window", string(after.Window), "until", after.Until.UTC().Format(time.RFC3339))
	case wasOut && !isOut:
		log.InfoContext(ctx, "llm_plan_read_back", "provider", agent.Key(), "plan", id.Short(),
			"window", string(before.Window))
	default:
		log.DebugContext(ctx, "llm_plan_read", "provider", agent.Key(), "plan", id.Short(),
			"windows", len(readings))
	}
}
