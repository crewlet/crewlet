package engine

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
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
// that alone, since neither then adopts over what only it holds ([joinNeed.kept]).
// Evicting one ends it, and gives up what only that one held.
func (e *Engine) reanchoredElsewhere(ctx context.Context, on *runningLog) ([]statelog.ReanchoredElsewhere, error) {
	c := e.core.Load()
	// Unreadable, the log's own records still answer, and the reanchor refuses on
	// the register unless forced ([statelog.ReanchorInputs.RegisterReadable]).
	register, _ := c.log.registerNow(ctx)
	rows := register.judged()
	unread := func(err error, other *runningLog) error {
		return reanchorUnread(err, "whether a peer already re-anchored %s couldn't be read, "+
			"and a second node re-anchoring %s would leave the two unable to adopt from each other", other.spec.Name, on.spec.Name)
	}
	created, live := map[string]time.Time{}, map[string]jetstream.LogStats{}
	for _, running := range c.log.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		stats, err := running.log.Stats(ctx)
		if err != nil {
			return nil, unread(err, running)
		}
		created[running.domain.Name()], live[running.domain.Name()] = stats.CreatedAt, stats
	}
	var out []statelog.ReanchoredElsewhere
	for _, other := range c.log.running() {
		if other == on || !other.domain.ClaimsIdentity() {
			continue
		}
		own, err := c.log.placeToReanchor(ctx, other)
		if err != nil {
			return nil, err
		}
		rebuilt, err := c.log.rebuiltOf(ctx, other)
		if err != nil {
			return nil, unread(err, other)
		}
		peers, err := c.log.reanchorersOf(ctx, other, own, rows, created[other.domain.Name()], rebuilt.Dropped)
		if err != nil {
			return nil, unread(err, other)
		}
		if len(peers) == 0 {
			continue
		}
		stats, stance := live[other.domain.Name()], other.runner.Stance()
		shut, unfloored, but, err := c.log.shutBelow(ctx, other, stats, stance)
		if err != nil {
			return nil, unread(err, other)
		}
		for _, peer := range slices.Sorted(maps.Keys(peers)) {
			stands := peers[peer]
			holds, err := peerHoldsPast(ctx, on, rows, peer)
			if err != nil {
				return nil, reanchorUnread(err, "whether %s holds records %s lost couldn't be read", peer, on.spec.Name)
			}
			elsewhere := statelog.ReanchoredElsewhere{Stream: other.spec.Name, Peer: peer, Needs: holds,
				Behind: c.log.aheadOf(rows, peer, created), Level: stands.level, Deleted: stands.deleted,
				Trimmed: rebuilt.Trimmed || shut && (rebuilt.Out != "" || !slices.Contains(but, peer)),
				OffLog:  leftBehindBy(stats, stance, other.runner.Diverged())}
			if !slices.Contains(but, peer) && !elsewhere.Trimmed && !elsewhere.OffLog {
				elsewhere.FloorUnread = unfloored
			}
			out = append(out, elsewhere)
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
		at = at.LastPlace()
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
// running past this node's rows, which stand at own ([pastRows]), and how. created is its live stream's, and
// dropped the generations whose record there applies nowhere. ROWS THAT NEVER CONSUMED A RECORD of it
// count as any: whoever re-anchored it is past them, and this node could give that one no snapshot.
func (s *stateLog) reanchorersOf(ctx context.Context, running *runningLog, own statelog.Checkpoint, rows []coord.NodePositions,
	created time.Time, dropped []uint32) (map[string]reanchorer, error) {

	domain := running.domain.Name()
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
		above[row.NodeID] = row.Domains[domain].LastPlace().Generation > own.At.Generation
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
	if at.Seq == 0 || at.Seq < stats.FirstSeq { // no record, so none it could have lost; an empty log begins at 0 too
		return false, nil
	}
	_, _, stored, held, err := on.log.At(ctx, at.Seq)
	return held && !at.CheckpointStoredAt.IsZero() && !statelog.SameRecord(stored, at.CheckpointStoredAt), err
}

// shutBelow is whether running's log, as log has it, takes no eviction from the rows at stance, an empty database's
// among them: it begins past the next record they would read, or a trim may take that one. There it does take one of
// the nodes in but, of whom it still holds a word ([statelog.ReanchorInputs]). A floor that can't be read says neither,
// and unfloored is why: -force isn't offered then, and what the other logs say is still told.
func (s *stateLog) shutBelow(ctx context.Context, running *runningLog, log jetstream.LogStats,
	stance statelog.Stance) (shut bool, unfloored error, but []string, err error) {

	if !stance.KeyedTo.IsZero() && !sameStream(stance.KeyedTo, log.CreatedAt) {
		return false, nil, nil, nil
	}
	if !statelog.Replayable(stance.At.Seq, log.FirstSeq) {
		return true, nil, nil, nil
	}
	name := running.domain.Name()
	floor, published, floorErr := readFloorsOf(ctx, s.fleet, []string{name}).row(name)
	if floorErr == nil && (!published ||
		trimOf(floor, log, s.nodeID).Evicts(stance.At.Generation, stance.At.Seq, log.FirstSeq)) {
		return false, nil, nil, nil
	}
	but, err = s.gatedOn(ctx, running)
	return floorErr == nil, floorErr, but, err
}

// leftBehindBy is whether a restore left the log behind the rows at stance
// ([statelog.ReanchoredElsewhere.OffLog]): it is the one they came from, and ends before they do
// or holds another record at their checkpoint, which is diverged.
func leftBehindBy(log jetstream.LogStats, stance statelog.Stance, diverged bool) bool {
	return sameStream(stance.KeyedTo, log.CreatedAt) &&
		(max(stance.At.Seq, stance.Opener.Seq) > log.LastSeq || diverged)
}

// evictionElsewhere fills in, once in.Elsewhere is known, what the eviction that in's refusal sends to gives up where a peer past this
// node on ANOTHER log is the reason for it, and the logs on which that eviction counts beside on ([statelog.ReanchorInputs.EvictedOn]).
// within is how long the log may be walked for the first, 0 for as long as it takes: past that it's said as not counted.
func (e *Engine) evictionElsewhere(ctx context.Context, on *runningLog, in *statelog.ReanchorInputs, within time.Duration) {
	evictees := in.Evictees()
	if len(evictees) == 0 {
		return
	}
	if len(in.ReanchoredPeers)+len(in.FurtherOnDeleted) == 0 {
		in.AfterEviction = statelog.VoidedBy{Uncounted: true}
		if enc, err := generationEncoder(on.domain); err == nil {
			walk, cancel := ctx, context.CancelFunc(func() {})
			if within > 0 {
				walk, cancel = context.WithTimeout(ctx, within)
			}
			in.AfterEviction = e.onceEvicted(walk, on, enc, evictees)
			cancel()
		}
	}
	c := e.core.Load()
	register, _ := c.log.registerNow(ctx)
	rows := register.judged()
	for _, other := range c.log.running() {
		if other == on || !other.domain.ClaimsIdentity() {
			continue
		}
		if slices.ContainsFunc(evictees, func(node string) bool {
			return slices.ContainsFunc(in.Elsewhere, func(past statelog.ReanchoredElsewhere) bool {
				return past.Stream == other.spec.Name && past.Peer == node
			}) || readsPast(ctx, other, rows, node)
		}) {
			in.EvictedOn = append(in.EvictedOn, words.Said(other.spec.Name))
		}
	}
}

// readsPast is whether peer's row in rows is known to reach past what the log on holds ([peerHoldsPast]), or the log can't be read about
// it: the operator who is sent to ask there loses nothing by that. Not without a row, which shows nothing.
func readsPast(ctx context.Context, on *runningLog, rows []coord.NodePositions, peer string) bool {
	if !slices.ContainsFunc(rows, func(row coord.NodePositions) bool {
		_, runs := row.Domains[on.domain.Name()]
		return runs && row.NodeID == peer
	}) {
		return false
	}
	past, err := peerHoldsPast(ctx, on, rows, peer)
	return past || err != nil
}
