package queries

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/notice"
	"github.com/crewlet/crewlet/internal/statelog"
)

// nodeAlarms is what one live node says of its alarms.
type nodeAlarms struct {
	node string
	// said is false for a node whose alarm table has not run yet, as one that has just
	// started: it may hold an alarm unsaid.
	said bool
	// marks is each alarm firing there, and lapsed each that has cleared and may still
	// explain an error ([coord.NodeStatus.AlarmsLapsed]).
	marks  []coord.AlarmMark
	lapsed []coord.AlarmLapse
}

// alarmsOf is what each lease's holder says of its alarms, in the leases' order: a peer
// by its last heartbeat, this node by its own table. Its heartbeat stops with the broker's
// writes, which is one of the alarms, and would go on saying that nothing is wrong.
func (s Sources) alarmsOf(leases []coord.Lease) []nodeAlarms {
	out := make([]nodeAlarms, 0, len(leases))
	for _, lease := range leases {
		n := nodeAlarms{node: nameIn(coord.ClassNode, lease.Resource)}
		if n.node == s.NodeID && s.AlarmMarks != nil {
			n.marks, n.lapsed, n.said = s.AlarmMarks()
		} else if status, ok := coord.StatusFromMeta(lease.Meta); ok && status.AlarmsEvaluated {
			n.said, n.marks, n.lapsed = true, status.Alarms, status.AlarmsLapsed
		}
		out = append(out, n)
	}
	return out
}

// fleetAlarms is what every live node says of its alarms ([Sources.alarmsOf]).
func (s Sources) fleetAlarms(ctx context.Context) ([]nodeAlarms, error) {
	if s.Coord == nil {
		return nil, errors.New("queries: this node reaches no coordination store to read the nodes' alarms from")
	}
	leases, err := s.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, err
	}
	return s.alarmsOf(leases), nil
}

// noticedAlarms is each live node's marks, as a notice reads them; false where the fleet
// cannot be read, or a live node has not said which alarms it has.
func (s Sources) noticedAlarms(ctx context.Context) ([]notice.NodeAlarms, bool) {
	fleet, err := s.fleetAlarms(ctx)
	if err != nil {
		log.WarnContext(ctx, "advisor_fleet_alarms_unread", "error", err.Error())
		return nil, false
	}
	var out []notice.NodeAlarms
	complete := true
	for _, n := range fleet {
		if !n.said {
			complete = false
			continue
		}
		out = append(out, notice.NodeAlarms{Node: n.node, Marks: n.marks})
	}
	return out, complete
}

// standingAlarms is which alarms stay on the live nodes, for the Advisor's finding of each.
func (s Sources) standingAlarms(ctx context.Context) (advisor.FleetAlarms, error) {
	fleet, err := s.fleetAlarms(ctx)
	if err != nil {
		return advisor.FleetAlarms{}, err
	}
	return standing(fleet), nil
}

// standing is fleet's alarms by kind, in the alarm table's own terms. One that has just
// cleared on a node and stays on another has not lapsed: it is the other's still. A model
// entry's and a tool server's are left out ([advisor.FleetAlarms]).
func standing(fleet []nodeAlarms) advisor.FleetAlarms {
	var out advisor.FleetAlarms
	on, lapsed := map[string][]string{}, map[string]bool{}
	perEntry := func(kind string) bool { return slices.Contains(statelog.PerEntryKinds(), statelog.Kind(kind)) }
	for _, n := range fleet {
		if !n.said {
			out.Silent = append(out.Silent, n.node)
			continue
		}
		for _, m := range n.marks {
			if m.Settled && !perEntry(m.Kind) {
				on[m.Kind] = append(on[m.Kind], n.node)
			}
		}
		for _, l := range n.lapsed {
			if l.Settled && !perEntry(l.Kind) {
				lapsed[l.Kind] = true
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(on)) {
		slices.Sort(on[kind])
		title, person, _ := statelog.PersonWords(statelog.Kind(kind))
		out.Settled = append(out.Settled, advisor.FleetAlarm{Kind: kind, Title: title, Person: person,
			Halts: statelog.Halts(statelog.Kind(kind)), Nodes: on[kind]})
		delete(lapsed, kind)
	}
	out.Lapsed = slices.Sorted(maps.Keys(lapsed))
	slices.Sort(out.Silent)
	return out
}

// explaining is each alarm that a line named event, logged at error on node, is put down
// to ([statelog.Explains]): one that stands or cleared a while ago, on node itself or, for
// an alarm made of that line, anywhere.
func explaining(fleet []nodeAlarms, node, event string) []string {
	var out []string
	for _, n := range fleet {
		var kinds []string
		for _, m := range n.marks {
			kinds = append(kinds, m.Kind)
		}
		for _, l := range n.lapsed {
			kinds = append(kinds, l.Kind)
		}
		for _, kind := range kinds {
			if statelog.Explains(statelog.Kind(kind), event, n.node == node) {
				out = append(out, kind)
			}
		}
	}
	return out
}
