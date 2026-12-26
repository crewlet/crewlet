package engine

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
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
	unread := func(err error, other *runningLog) error {
		return reanchorUnread(err, "whether a peer already re-anchored %s couldn't be read, "+
			"and a second node re-anchoring %s would leave the two unable to adopt from each other", other.spec.Name, on.spec.Name)
	}
	created, offLog, below := map[string]time.Time{}, map[string]bool{}, map[string]bool{}
	for _, running := range c.log.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		stats, err := running.log.Stats(ctx)
		if err != nil {
			return nil, unread(err, running)
		}
		created[running.domain.Name()] = stats.CreatedAt
		stance := running.runner.Stance()
		offLog[running.domain.Name()] = leftBehindBy(stats, stance, running.runner.Diverged())
		below[running.domain.Name()] = beginsPast(stats, stance)
	}
	var out []statelog.ReanchoredElsewhere
	for _, other := range c.log.running() {
		if other == on || !other.domain.ClaimsIdentity() {
			continue
		}
		rebuilt, err := c.log.rebuiltOf(ctx, other)
		if err != nil {
			return nil, unread(err, other)
		}
		peers, err := c.log.reanchorersOf(ctx, other, rows, created[other.domain.Name()], rebuilt.Dropped)
		if err != nil {
			return nil, unread(err, other)
		}
		for _, peer := range slices.Sorted(maps.Keys(peers)) {
			stands := peers[peer]
			holds, err := peerHoldsPast(ctx, on, rows, peer)
			if err != nil {
				return nil, reanchorUnread(err, "whether %s holds records %s lost couldn't be read", peer, on.spec.Name)
			}
			out = append(out, statelog.ReanchoredElsewhere{Stream: other.spec.Name, Peer: peer, Needs: holds,
				Behind: c.log.aheadOf(rows, peer, created), Level: stands.level, Deleted: stands.deleted,
				Trimmed: rebuilt.Trimmed || below[other.domain.Name()], OffLog: offLog[other.domain.Name()]})
		}
	}
	return out, nil
}

// replacedElsewhere names in in.Followed every other log that asks what this one does: a node's
// database holds all its logs, so an operator decides about them together, before the first is
// re-anchored without what the replaced one held. Read only where this log asks, until by
// ([walkUntil]).
func (e *Engine) replacedElsewhere(ctx context.Context, on *runningLog, in *statelog.ReanchorInputs,
	by time.Time) error {

	if !in.Followed.Asks() {
		return nil
	}
	for _, other := range e.core.Load().log.running() {
		if other == on || !other.domain.ClaimsIdentity() {
			continue
		}
		theirs, err := e.reanchorFacts(ctx, other, by)
		if err != nil {
			return err
		}
		if theirs.Followed.Asks() {
			in.Followed.Also = append(in.Followed.Also, other.spec.Name)
		}
	}
	return nil
}

// aheadOf is whether this node stands past peer's rows of a log that claims identity, by
// peer's row and each log's live stream, created then: peer can then adopt from nobody who
// isn't. False for a peer with no row. AS PEER WOULD JUDGE THIS NODE ([pastRows.overtakenBy]),
// or each of the two could send an operator to the other.
func (s *stateLog) aheadOf(rows []coord.NodePositions, peer string, created map[string]time.Time) bool {
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == peer })
	return i >= 0 && slices.ContainsFunc(s.running(), func(running *runningLog) bool {
		name := running.domain.Name()
		at, runs := rows[i].Domains[name]
		if !runs || !running.domain.ClaimsIdentity() {
			return false
		}
		stance := running.runner.Stance()
		own := coord.DomainPosition{Generation: stance.At.Generation, StreamCreatedAt: stance.KeyedTo}
		if own.StreamCreatedAt.IsZero() {
			// Rows keyed to no stream are weighed by their number, as [sameStream] has it.
			own.StreamCreatedAt = at.StreamCreatedAt
		}
		return pastOf(at.Generation, at.StreamCreatedAt, created[name]).overtakenBy(own)
	})
}

// reanchorer is how a peer stands past this node's rows of a log
// ([statelog.ReanchoredElsewhere]'s Level and Deleted).
type reanchorer struct{ level, deleted bool }

// reanchorersOf is every live peer that opened, or stands in, a generation of
// running past this node's rows ([pastRows]), and how. created is its live stream's, and
// dropped the generations whose record there applies nowhere.
func (s *stateLog) reanchorersOf(ctx context.Context, running *runningLog, rows []coord.NodePositions,
	created time.Time, dropped []uint32) (map[string]reanchorer, error) {

	domain := running.domain.Name()
	own, found, err := statelog.CheckpointOf(ctx, s.estate().Reader(), running.spec.Name)
	if err != nil || !found {
		return nil, err
	}
	past := pastOf(own.At.Generation, own.KeyedTo, created)
	enc, err := generationEncoder(running.domain)
	if err != nil {
		return nil, err
	}
	openers, err := statelog.GenerationOpeners(ctx, running.domain, running.spec, enc, running.standing(),
		past.after())
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(openers, func(gen uint32, _ string) bool { return slices.Contains(dropped, gen) })
	reanchored, further := reanchoredPeers(rows, domain, past, openers, s.nodeID, nil)
	candidates := slices.Clone(reanchored)
	for _, peer := range further {
		candidates = append(candidates, peer.Node)
	}
	evicted, err := s.goneOn(ctx, running.domain, running.spec, running.standing(), candidates, true)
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
		out[peer.Node] = reanchorer{level: peer.Level, deleted: true}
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

// beginsPast is whether the log begins past the next record the rows at stance would read, an empty
// database's among them: it takes no eviction from them.
func beginsPast(log jetstream.LogStats, stance statelog.Stance) bool {
	return (stance.KeyedTo.IsZero() || sameStream(stance.KeyedTo, log.CreatedAt)) &&
		!statelog.Replayable(stance.At.Seq, log.FirstSeq)
}

// leftBehindBy is whether a restore left the log behind the rows at stance
// ([statelog.ReanchoredElsewhere.OffLog]): it is the one they came from, and ends before they do
// or holds another record at their checkpoint, which is diverged.
func leftBehindBy(log jetstream.LogStats, stance statelog.Stance, diverged bool) bool {
	return sameStream(stance.KeyedTo, log.CreatedAt) &&
		(max(stance.At.Seq, stance.Opener.Seq) > log.LastSeq || diverged)
}
