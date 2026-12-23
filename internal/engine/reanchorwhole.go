package engine

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ONE NODE RE-ANCHORS EVERY LOG, since the others adopt its database whole. Two
// that each re-anchored one are each passed on the other's: neither's snapshot is
// at every generation, so neither can adopt from anybody.

// reanchoredElsewhere is every OTHER log a live peer re-anchored past this node's
// rows, and whether that peer has the log on running to re-anchor as well: the
// one thing that refuses a reanchor of a log nothing is wrong with otherwise
// ([statelog.PermitReanchor]).
//
// OFF THE LOG AS WELL AS THE REGISTER: a peer that went down right after its
// reanchor opened a generation no row names. TWO NODES IN ONE MOMENT still pass
// each other, each reading before the other's record lands; nothing is lost by
// it, since neither then adopts over what only it holds ([joinNeed.kept]), and
// evicting one ends it.
func (e *Engine) reanchoredElsewhere(ctx context.Context, on *runningLog) ([]statelog.ReanchoredElsewhere, error) {
	c := e.core.Load()
	// Unreadable, the log's own records still answer, and the reanchor refuses on
	// the register unless forced ([statelog.ReanchorInputs.RegisterReadable]).
	rows, _ := c.log.fleet.Positions(ctx)
	var out []statelog.ReanchoredElsewhere
	for _, other := range c.log.running() {
		if other == on || !other.domain.ClaimsIdentity() {
			continue
		}
		peers, err := c.log.reanchorersOf(ctx, other, rows)
		if err != nil {
			return nil, reanchorUnread(err, "whether a peer already re-anchored %s couldn't be read, "+
				"and a second node re-anchoring %s would leave the two unable to adopt from each other. "+
				"Check the broker and re-run", other.spec.Name, on.spec.Name)
		}
		for _, peer := range slices.Sorted(maps.Keys(peers)) {
			stands := peers[peer]
			holds, err := peerHoldsPast(ctx, on, rows, peer)
			if err != nil {
				return nil, reanchorUnread(err, "whether %s holds records %s lost couldn't be read. "+
					"Check the broker and re-run", peer, on.spec.Name)
			}
			out = append(out, statelog.ReanchoredElsewhere{Stream: other.spec.Name, Peer: peer, Needs: holds,
				Behind: c.log.aheadOf(rows, peer), Level: stands.level, Deleted: stands.deleted})
		}
	}
	return out, nil
}

// aheadOf is whether this node stands past peer's generation of a log that claims
// identity, by peer's row: peer can then adopt from nobody who isn't. False for a peer
// with no row. ON A LOG BUILT AGAIN whichever of the two is on the new stream is past the
// other, whatever the numbers: this node's 1 there is past peer's 2 on the deleted one.
func (s *stateLog) aheadOf(rows []coord.NodePositions, peer string) bool {
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == peer })
	return i >= 0 && slices.ContainsFunc(s.running(), func(running *runningLog) bool {
		at, runs := rows[i].Domains[running.domain.Name()]
		stance := running.runner.Stance()
		switch {
		case !runs || !running.domain.ClaimsIdentity():
			return false
		case sameStream(at.StreamCreatedAt, stance.KeyedTo):
			return stance.At.Generation > at.Generation
		}
		return stance.At.Generation > 0 && !errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
	})
}

// reanchorer is how a peer stands past this node's rows of a log
// ([statelog.ReanchoredElsewhere]'s Level and Deleted).
type reanchorer struct{ level, deleted bool }

// reanchorersOf is every live peer that opened, or stands in, a generation of
// running past this node's rows ([pastRows]), and how.
func (s *stateLog) reanchorersOf(ctx context.Context, running *runningLog, rows []coord.NodePositions) (map[string]reanchorer, error) {
	domain := running.domain.Name()
	own, found, err := statelog.CheckpointOf(ctx, s.estate().Reader(), running.spec.Name)
	if err != nil || !found {
		return nil, err
	}
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return nil, err
	}
	past := pastOf(own.At.Generation, own.KeyedTo, stats.CreatedAt)
	through := own.At.Generation
	for _, row := range rows {
		through = max(through, row.Domains[domain].Generation)
	}
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return nil, err
	}
	openers, err := statelog.GenerationOpeners(ctx, running.domain, running.spec, enc, running.standing(),
		past.after(), through)
	if err != nil {
		return nil, err
	}
	reanchored, further := reanchoredPeers(rows, domain, past, openers, s.nodeID, nil)
	evicted, err := s.evictedOn(ctx, running.domain, running.spec, running.standing(), slices.Concat(reanchored, further))
	if err != nil {
		return nil, err
	}
	above := map[string]bool{}
	for _, row := range rows {
		above[row.NodeID] = row.Domains[domain].Generation > own.At.Generation
	}
	for gen, writer := range openers {
		above[writer] = above[writer] || gen > own.At.Generation
	}
	out := map[string]reanchorer{}
	for _, peer := range reanchored {
		out[peer] = reanchorer{level: !above[peer]}
	}
	for _, peer := range further {
		out[peer] = reanchorer{deleted: true}
	}
	maps.DeleteFunc(out, func(peer string, _ reanchorer) bool { return evicted[peer] })
	return out, nil
}

// peerHoldsPast is whether peer's rows hold records on's log lost, so that a
// reanchor has something to do there: past its end, on another record, or on
// another stream. TRUE FOR A PEER WHOSE ROW SAYS NOTHING, whose own run of the
// verb then answers.
func peerHoldsPast(ctx context.Context, on *runningLog, rows []coord.NodePositions, peer string) (bool, error) {
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == peer })
	if i < 0 {
		return true, nil
	}
	at, runs := rows[i].Domains[on.domain.Name()]
	if !runs || at.LogDiverged {
		return true, nil
	}
	at = at.Judged()
	stats, err := on.log.Stats(ctx)
	if err != nil {
		return false, err
	}
	if !sameStream(at.StreamCreatedAt, stats.CreatedAt) || at.Seq > stats.LastSeq {
		return true, nil
	}
	if at.Seq < stats.FirstSeq {
		return false, nil
	}
	_, _, stored, held, err := on.log.At(ctx, at.Seq)
	return held && !at.CheckpointStoredAt.IsZero() && !statelog.SameRecord(stored, at.CheckpointStoredAt), err
}
