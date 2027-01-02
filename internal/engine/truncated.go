package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOG THAT LOST WHAT A PEER'S ROWS HOLD REFUSES EVERYBODY'S WRITES.
//
// After a broker restore from an older copy only the nodes with newer rows see
// it; one at the copy's age writes on, and if the operator keeps the newer
// rows (their restored reanchor) those acknowledged writes are applied nowhere.
// Only the operator can pick the history, so a peer on this node's keyed
// stream, same generation, not evicted, whose rows [stateLog.truncation] finds
// the log lost stops this node's writes until resolved
// ([statelog.ErrLogTruncated]). Reads go on; evicting that peer, a way out, is
// allowed. A peer whose row is still the copy's is unseen: the fence bounds the
// writes before it publishes, and its reanchor discards none unasked
// ([statelog.ReanchorInputs.Unheld]).

// truncationReading is what one beat judges a log's peers by.
type truncationReading struct {
	// register is the positions register, at this node's checkpoint, and first and last
	// the log's ends.
	register    registerRows
	at          statelog.Position
	first, last uint64

	// standing is what this node found before, nil for nothing, and looks what
	// it remembers of asking about the others.
	standing *statelog.Truncation
	looks    *peerLooks
}

// peerLooks is, by peer, what a node remembers of asking which record a log holds
// at the checkpoint of a peer at or below its end. A peer that is up says itself
// that the log diverged, so it is asked about ONCE after this node's start, and
// again once its row stands still: down, it says nothing more. In memory, so a
// restart asks again. Used under [stateLog.publishing]; the zero value has asked
// about nobody.
type peerLooks map[string]peerLook

// peerLook is one peer's: its row's instant when last seen, and when an answer
// last settled it, zero before any has.
type peerLook struct{ seen, settled time.Time }

// due reports whether row's peer is asked about on this beat, and remembers that
// the row was seen.
func (p *peerLooks) due(row coord.NodePositions) bool {
	was := (*p)[row.NodeID]
	p.keep(row.NodeID, peerLook{seen: row.At, settled: was.settled})
	return was.settled.IsZero() || was.seen.Equal(row.At) && !was.settled.Equal(row.At)
}

// settle remembers that an answer showed no divergence of the peer's row at at.
func (p *peerLooks) settle(node string, at time.Time) {
	p.keep(node, peerLook{seen: at, settled: at})
}

func (p *peerLooks) keep(node string, look peerLook) {
	if *p == nil {
		*p = peerLooks{}
	}
	(*p)[node] = look
}

// truncation is the peer whose rows hold records one domain's log lost, nil when
// none does, or for a domain that claims no identity, whose nodes' rows differ by
// design: a peer past the log's end, one that says the log diverged, and one the
// log holds ANOTHER record for. This node's own reads append barriers that carry
// the end over a peer's checkpoint, and a peer that is down never says so
// itself: the one found before is asked about on every beat, the rest as
// [peerLooks] says. over is every such peer, and the finding the furthest's.
//
// A READ THAT FAILS IS AN ERROR and the caller keeps its verdict: an unread
// register or log shows neither a peer that holds more nor one that does not.
func (s *stateLog) truncation(ctx context.Context, running *runningLog,
	in truncationReading) (furthest *statelog.Truncation, over []string, _ error) {

	if !running.domain.ClaimsIdentity() {
		return nil, nil, nil
	}
	name := running.domain.Name()
	keyed := running.runner.KeyedTo()
	found := map[string]*statelog.Truncation{}
	for _, row := range in.register.judged() {
		pos, runs := row.Domains[name]
		pos = pos.LastPlace().Judged() // its damage decides nothing of what its node had read
		// THE SAME STREAM AND GENERATION ONLY: a sequence in another is in
		// another number space and past nothing this log holds.
		if !runs || row.NodeID == s.nodeID || pos.Generation != in.at.Generation ||
			!sameStream(pos.StreamCreatedAt, keyed) {
			continue
		}
		due := in.looks.due(row)
		if !pos.LogDiverged && pos.Seq <= in.last && !in.found(row.NodeID) &&
			(!due || pos.Seq == 0 || pos.CheckpointStoredAt.IsZero()) {
			continue
		}
		t, settled, err := judgePeer(ctx, running, row.NodeID, pos, in)
		if err != nil {
			return nil, nil, err
		}
		if t != nil {
			of := *t // never through the pointer, which may be the one the runner holds
			of.Unplaced = pos.Unplaced
			found[row.NodeID] = &of
		} else if settled {
			in.looks.settle(row.NodeID, row.At)
		}
	}
	// A STABLE ORDER, so the peer a refusal names does not flip between
	// beats while several hold more.
	peers := slices.Sorted(maps.Keys(found))
	// A PEER THE FLEET EVICTED holds rows no disk will read again.
	evicted, err := s.goneOn(ctx, running.domain, running.spec, running.standing(), peers, false)
	if err != nil {
		return nil, nil, err
	}
	for _, node := range peers {
		if evicted[node] {
			continue
		}
		over = append(over, node)
		if t := found[node]; furthest == nil || t.Further(*furthest) {
			furthest = t
		}
	}
	if furthest == nil {
		return nil, nil, nil
	}
	said := *furthest // never through the pointer, which may be the one the runner holds
	said.Said = in.register.said(said.Peer)
	return &said, over, nil
}

// found reports whether node is the peer found before.
func (in truncationReading) found(node string) bool {
	return in.standing != nil && in.standing.Peer == node
}

// judgePeer is what the log lost of one peer's rows ([statelog.RowsPast]), nil for no finding, settled where asking again
// about the same row would answer the same. A PEER FOUND BEFORE STAYS FOUND while the log holds no record at the same
// place, or at the one before it that a damaged peer last read ([coord.DomainPosition.LastPlace]): that shows neither.
func judgePeer(ctx context.Context, running *runningLog, node string, pos coord.DomainPosition,
	in truncationReading) (t *statelog.Truncation, settled bool, err error) {

	past, on, err := statelog.RowsPast(ctx, running.log, in.last,
		statelog.GivenUp{Node: node, Generation: pos.Generation, Seq: pos.Seq, StoredAt: pos.CheckpointStoredAt}, pos.LogDiverged)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("engine: compare %s's log with its peers: %w", running.domain.Name(), err)
	case past != nil || on:
		return past, on, nil
	case in.found(node) && (in.standing.Seq == pos.Seq || pos.Unplaced && pos.Seq < in.standing.Seq):
		return in.standing, false, nil
	}
	return nil, pos.Seq < in.first, nil
}

// observeTruncation hands one reading of the register to a domain's runner and
// names both transitions — see [statelog.Runner.ObserveTruncation].
func (s *stateLog) observeTruncation(ctx context.Context, name string,
	runner *statelog.Runner, stance statelog.Stance, t *statelog.Truncation) {

	established, cleared := runner.ObserveTruncation(stance, t)
	switch {
	case established:
		log.ErrorContext(ctx, "statelog_log_truncated",
			"node", s.nodeID, "domain", name, "peer", t.Peer,
			"peer_seq", t.Seq, "last_seq", t.Last, "peer_diverged", t.Diverged, "peer_unplaced", t.Unplaced,
			"error", runner.Truncated().Error(),
			"detail", "a peer's rows hold records this log lost — the broker was "+
				"restored from a copy older than them — so this node refuses its "+
				"writes of the domain (`log_truncated`) and serves its reads until "+
				"an operator decides which history the fleet keeps: re-anchor every "+
				"such log on one node (crewlet retention reanchor), replace that "+
				"peer's rows with another's, or evict it (crewlet retention evict), which gives up what only its rows hold"+lostEmailToo(name))
	case cleared:
		log.WarnContext(ctx, "statelog_log_truncated_cleared",
			"node", s.nodeID, "domain", name,
			"detail", "no peer's rows hold records this log lost any more — the "+
				"peer re-anchored, was rebuilt from a peer or evicted, or the log "+
				"holds its checkpoint after all — so this node's writes of the "+
				"domain are served again")
	}
}
