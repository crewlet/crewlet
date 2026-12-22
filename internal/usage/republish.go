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

// EVERY DAY AGAIN, after a reanchor of the usage log on any data node, or after a
// snapshot replaced this node's rows, which names their copy anew.
//
// A RESTORED log is followed from its END, so the re-anchoring node never applies
// what was published after the restore, and the donor of a snapshot can lack what
// this node published into the tail the log lost. A publisher sends a day only when
// it moves, so such a day would stay wrong for the 181 days the history holds it.
// So each data node publishes every day its event log still holds again (the floor
// in publish.go is the only limit). internal/engine's heartbeat hands in the rise
// ([PublisherDeps.Generations]), and the applier a reanchor relaunches wakes the
// publisher ([Publisher.Nudge]).

// Generations is the usage log's generation on each data node, keyed by node
// id, as the positions register states it. A RISE IS A REANCHOR, a mere change
// is not: a node joining appears at whatever generation its donor's snapshot
// held and lacks nothing a tail holds, so a node first seen is a move only
// above zero. A change that moves nothing is recorded as answered without a
// pass.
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

// Rises reports whether any node's generation in g is above its generation in
// than — a node absent from than standing at zero, so a node first seen rises
// only above it.
func (g Generations) Rises(than Generations) bool {
	for node, gen := range g {
		if gen > than[node] {
			return true
		}
	}
	return false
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
func (p *Publisher) observeGenerations(ctx context.Context, floor time.Time,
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
	case current == nil || seen.Rises(current):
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
	detail := "a data node's usage log was re-anchored since this node last " +
		"published every day, and a node re-anchoring a restored log never " +
		"applies what was published after the restore, so every day this " +
		"node's event log still holds is published again"
	if p.answered == nil {
		// NO REANCHOR IS CLAIMED where this node's store records no pass at
		// all: that is every data node's first start — whose event log holds
		// nothing yet, so the pass costs nothing — one that stopped before its
		// first pass settled, or one that adopted a snapshot or whose replicated
		// file was moved aside. Told a reanchor, an operator looking at a fresh
		// fleet would go looking for one that never happened.
		detail = "this node has not published every day since it started for the " +
			"first time, or since its rows were last replaced or started anew, so " +
			"every day its event log holds is published"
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
	p.answered, p.republishing = p.republishing, nil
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
