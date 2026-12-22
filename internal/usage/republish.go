package usage

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// EVERY DAY AGAIN, after the log lost records, or after a snapshot replaced this
// node's rows, which names their copy anew.
//
// What a node published into the tail a restored log lost is in its own rows alone, and
// a publisher sends a day only when it moves, so on every other node such a day would
// stay wrong for as long as the history holds it. ONE PASS A NODE IS ENOUGH: every node
// reads a restored log from the first record written since ([statelog.StartAfter]), so
// a day published again reaches them all. internal/engine's heartbeat hands in the rise
// ([PublisherDeps.Generations]), and the applier a reanchor relaunches wakes the
// publisher ([Publisher.Nudge]). A node that was away can find no generation risen, so
// each start also looks for its own newest record (ownlost.go).

// Generations is the usage log's generation on each data node, keyed by node
// id, as the positions register states it. A generation is opened by a reanchor and
// by a copy placed on a restored log ([statelog.Placement]). A change that rises
// nothing ([Generations.Rises]) is recorded as answered without a pass.
type Generations map[string]uint32

// String is the canonical spelling: `node@generation`, by node, comma-joined —
// what [store.DB.SetUsageRepublished] records and what [ParseGenerations]
// reads back.
func (g Generations) String() string {
	nodes := slices.Sorted(maps.Keys(g))
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		parts = append(parts, node+"@"+strconv.FormatUint(uint64(g[node]), 10))
	}
	return strings.Join(parts, ",")
}

// ParseGenerations reads back what [Generations.String] wrote.
func ParseGenerations(s string) (Generations, error) {
	out := Generations{}
	if s == "" {
		return out, nil
	}
	for part := range strings.SplitSeq(s, ",") {
		at := strings.LastIndexByte(part, '@')
		if at <= 0 {
			return nil, fmt.Errorf("usage: %q is not a node and a generation", part)
		}
		gen, err := strconv.ParseUint(part[at+1:], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("usage: %q names no generation: %w", part, err)
		}
		out[part[:at]] = uint32(gen)
	}
	return out, nil
}

// Rises reports whether g owes self a pass over every day, having answered than:
// self's own generation rose, or the highest of any node did.
//
// NOT ANY NODE'S: after one restore each node opens a generation in its own time, and
// a pass for each would write the fleet's whole history once per node. The first to
// open one raises the highest. Self's own is asked beside it: it can rise below another
// node's from an earlier restore, and its days are among those the log lost.
func (g Generations) Rises(than Generations, self string) bool {
	return g[self] > than[self] || g.highest() > than.highest()
}

// highest is the highest generation any node stands at, zero for none.
func (g Generations) highest() uint32 {
	var top uint32
	for _, gen := range g {
		top = max(top, gen)
	}
	return top
}

// salt is what an operation id covers beside the content: the generations the
// publisher publishes under — those of a pass in progress, or the last ones it
// answered. An id that was the content's digest alone would let the broker
// collapse a day sent unchanged after the reanchor onto the copy the
// re-anchoring node skipped, and nothing would land; a repeat inside one set
// of generations still collapses.
func (p *Publisher) salt() string {
	if p.republishing != nil {
		return p.republishing.String()
	}
	if p.answered != nil {
		return p.answered.String()
	}
	return ""
}

// observeGenerations reads, once per process, the generations this publisher
// last answered, and then holds what the engine last read of the register
// against them: a rise starts a pass over every day ([Publisher.republishAll]),
// a change that rises nothing is recorded as answered. The answered set is
// recorded once every day the pass derived has settled
// ([store.DB.SetUsageRepublished]) and read before the first observation, so a
// node down while a peer re-anchored still answers it, and one that answered
// before a restart does not again; an unsettled pass is answered again from
// the watermark it lowered. The caller holds mu.
func (p *Publisher) observeGenerations(ctx context.Context, caught bool, floor time.Time,
	loc *time.Location) error {

	if !p.answeredRead {
		recorded, ok, err := p.deps.Store.UsageRepublished(ctx)
		if err != nil {
			return fmt.Errorf("usage: read the generations this node last "+
				"republished under: %w", err)
		}
		if ok {
			p.copied = recorded.EstateInstance
			if p.answered, err = ParseGenerations(recorded.Generations); err != nil {
				return fmt.Errorf("usage: the generations this node last republished "+
					"under do not read back: %w", err)
			}
		}
		p.answeredRead = true
	}
	if caught && !p.ownChecked {
		if err := p.checkOwn(ctx); err != nil {
			return err
		}
	}
	seen, known := p.deps.Generations()
	if !known {
		return nil
	}
	// ANOTHER COPY OF THE ROWS answers for nothing, a pass in progress included. The
	// file says so itself, so a node killed anywhere in an adoption owes the days
	// exactly when the copy was installed.
	instance, err := p.estateInstance(ctx)
	if err != nil {
		return err
	}
	if instance != p.copied {
		p.answered, p.republishing, p.copied = nil, nil, instance
	}
	current := p.answered
	if p.republishing != nil {
		current = p.republishing
	}
	switch {
	case current == nil || seen.Rises(current, p.deps.NodeID):
		return p.republishAll(ctx, seen, floor, loc)
	case seen.String() != current.String() && p.republishing == nil:
		if err := p.deps.Store.SetUsageRepublished(ctx, store.UsageAnswered{
			Generations: seen.String(), EstateInstance: p.copied}); err != nil {
			return fmt.Errorf("usage: record the generations this node answered: %w", err)
		}
		p.answered = seen
	}
	return nil
}

// republishAll starts a pass that publishes every day this node's event log
// still holds again, under seen: what this process remembers of what it
// published is forgotten, so every object of every day is sent, and its bound
// is lowered to the first day the floor still lets it derive, so every older
// day is derived in full. The caller holds mu.
func (p *Publisher) republishAll(ctx context.Context, seen Generations, floor time.Time,
	loc *time.Location) error {

	first, err := p.floorDay(ctx, floor, loc)
	if err != nil {
		return err
	}
	detail := "the usage log lost records since this node last published every " +
		"day, and what this node published into them is in its own rows alone, " +
		"so every day its event log still holds is published again"
	switch {
	case p.ownGone:
		detail = "the usage log no longer holds the newest record this node published, " +
			"so it came back from an older copy or was purged by hand, and what this node published last is " +
			"in its own rows alone, so every day its event log still holds is published again"
	case p.answered == nil:
		// NO REANCHOR IS CLAIMED where this node's store records no pass at
		// all: that is every data node's first start — whose event log holds
		// nothing yet, so the pass costs nothing — one that stopped before its
		// first pass settled, or one that adopted a snapshot or whose replicated
		// file was moved aside. Told a reanchor, an operator looking at a fresh
		// fleet would go looking for one that never happened.
		detail = "this node has not published every day since it started for the " +
			"first time, since its rows were last replaced or started anew, or " +
			"since it stopped in the middle of such a pass, so every day its " +
			"event log holds is published"
	}
	p.deps.Logger.InfoContext(ctx, "usage_republish_started",
		"generations", seen.String(), "answered", p.answered.String(), "from", first.Label,
		"detail", detail)
	p.republishing = seen
	clear(p.published)
	clear(p.marks)
	p.lower(first.Start)
	return nil
}

// estateInstance is which copy of the replicated estate this node's rows are.
func (p *Publisher) estateInstance(ctx context.Context) (string, error) {
	var instance string
	err := p.deps.Estate.Read(ctx, func(tx *sql.Tx) (err error) {
		instance, err = statelog.EstateInstance(ctx, tx)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("usage: read which copy of the estate this node's days are in: %w", err)
	}
	return instance, nil
}

// settleRepublish records the generations a pass answered once every day it
// derived has settled, for the copy the pass BEGAN on: one installed meanwhile
// is owed the days still. The caller holds mu.
func (p *Publisher) settleRepublish(ctx context.Context) error {
	if p.republishing == nil {
		return nil
	}
	if err := p.deps.Store.SetUsageRepublished(ctx, store.UsageAnswered{
		Generations: p.republishing.String(), EstateInstance: p.copied}); err != nil {
		return fmt.Errorf("usage: record the generations this node republished "+
			"every day under: %w", err)
	}
	p.deps.Logger.InfoContext(ctx, "usage_republish_settled",
		"generations", p.republishing.String())
	p.answered, p.republishing, p.ownGone = p.republishing, nil, false
	return nil
}

// floorDay is the first day that starts at or after the event log's floor, the
// tick's own — the oldest day this node can still derive whole — as this node
// cuts it.
func (p *Publisher) floorDay(ctx context.Context, floor time.Time, loc *time.Location) (
	period.Window, error) {

	day, err := p.dayAt(ctx, floor, loc)
	if err != nil {
		return period.Window{}, err
	}
	if day.Start.Before(floor) {
		return p.step(ctx, day, 1)
	}
	return day, nil
}
