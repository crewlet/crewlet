package engine

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// How far this node's clock, and the clock of the broker member leading the
// position register, stand from the fleet's, which `clock_skew` is raised
// from. Every rule objstore.AssumedClockSkew's doc lists (the object
// collector's grace, Gitlet's retired-pack sweep and the rest) judges an
// instant one machine stamped by another's clock and is safe only within that
// bound; that doc and deployment.md ("Every machine's clock") hold the list.
//
// Measured off the register: every row is one write seen by two clocks, its
// node's stamp and its stream leader's, a data node's positions row costing no
// round trip of its own and every other node's clock row one put a beat
// (fleetclock.go, ADR-0201).

// skewMeasure is one reading of the fleet's clocks off the register. The
// fleet's clock is the MEDIAN of the data nodes' clocks: a row cannot say which
// of its two clocks moved, and measured against the member alone the wrong
// machine was blamed (on an embedded broker the member's own row reads in time
// while every peer blames itself). A median keeps one moved clock from moving
// the clock it is judged against; with two data nodes, both are named once
// over twice the bound apart, neither outvoting the other, and with one only
// the member can stand off. While no node raises the alarm, every data node and the member
// stand within objstore.AssumedClockSkew of the fleet's, any two within twice it.
type skewMeasure struct {
	// node is this node's clock against the fleet's, raised on this node alone
	// as the machine to fix; broker is the member's, the median itself, which
	// every node reads alike (an embedded broker's member, a data node, also
	// raises it about its own clock; an external NATS member only the nodes can
	// name). Signed, positive ahead: the alarm fires either way and says which.
	node, broker time.Duration

	// nodes is how many data nodes' clocks the fleet's clock is the median
	// of, this node's among them where joined.
	nodes int

	// joined is whether this node's own row is among them: a data node's.
	// A node without `data` never joins, so no number of them outvotes the
	// nodes holding the estate, and it leaves the member's half to them.
	joined bool
}

// skewRowFresh is how far from this node's own row, by the broker's instants,
// another node's row may have been stored and still count: FOUR HEARTBEATS,
// the engine's one horizon for a running node's row ([donorRowFresh]'s
// derivation). Judged by the store's instants alone, so the clock being
// measured never decides whose row counts. A stopped node's last row, and an
// evicted node's for ever, stay in the register and are not the fleet's
// present; the window also keeps a leader change from mixing two members'
// clocks except where they agree within it, seconds beside the hour.
//
// Equal to donorRowFresh by that one reason, not by reference: the join judges
// one row's stored instant on the register's clock now; this compares two
// stored instants of one reading.
const skewRowFresh = 4 * statelog.PositionHeartbeat

// skewMissesDropped is how many beats in a row may fail to measure before the
// last measure is dropped: the first is kept as one blink of the coordination
// store (dropping it would clear a standing alarm and raise it a beat later);
// the second is a heartbeat that cannot read the register, which reports
// nothing ([statelog.Reading]'s rule) while `floor_unknown` names the store.
//
// Counted in beats by the heartbeat, never as an age the reading judges: a
// beat's measure lands when its listing returns, seconds after the beat began
// on a loaded broker, so an age would lapse between beats and clear and
// re-raise a standing alarm, resetting its since and its gauge. A beating
// heartbeat always holds its last reading, however long a beat runs.
const skewMissesDropped = 2

// measureSkew is how far this node's clock, and the member's, stand from the
// fleet's ([skewMeasure]), off own (this node's row read back) and peers (the
// data nodes' rows), own among them where joins; nil where there is no fleet
// clock to stand against. A row's offset is the member's clock less its node's;
// the median offset is the member against the fleet. A peer row with no
// instant, or stored further than [skewRowFresh] from own, is left out, and so
// is one with no stamp-to-ack, as in fleet time's measure: a restore puts a
// peer's row back as old as the backup, and the store takes it now.
//
// Off by each beat's own work between its stamp and its write, seconds,
// always toward the member reading later: nothing beside the hour.
func measureSkew(own clockRow, peers []clockRow, joins bool) *skewMeasure {
	offsets := make([]time.Duration, 0, len(peers)+1)
	if joins {
		offsets = append(offsets, offsetOf(own))
	}
	for _, row := range peers {
		if row.node == own.node || row.at.IsZero() || row.stored.IsZero() || row.ack <= 0 {
			continue
		}
		if apart := row.stored.Sub(own.stored); apart > skewRowFresh || apart < -skewRowFresh {
			continue
		}
		offsets = append(offsets, offsetOf(row))
	}
	if len(offsets) == 0 {
		return nil
	}
	fleet := medianOf(offsets)
	return &skewMeasure{node: fleet - offsetOf(own), broker: fleet, nodes: len(offsets), joined: joins}
}

// offsetOf is how far the broker member that stored a row stands from the
// clock of the node that stamped it, positive where the member's runs ahead.
func offsetOf(row clockRow) time.Duration {
	return row.stored.Sub(row.at)
}

// medianOf is the median of offsets, the midpoint of the middle two where they
// are even in number. offsets is never empty here.
func medianOf(offsets []time.Duration) time.Duration {
	sorted := slices.Clone(offsets)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return sorted[mid-1] + (sorted[mid]-sorted[mid-1])/2
}
