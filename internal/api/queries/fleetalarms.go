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

// standingAlarms is which alarms stay, for the Advisor's finding of each: on the live nodes,
// and for each model and tool server.
func (s Sources) standingAlarms(ctx context.Context) (advisor.FleetAlarms, error) {
	fleet, err := s.fleetAlarms(ctx)
	if err != nil {
		return advisor.FleetAlarms{}, err
	}
	return standing(fleet, s.entryRuns()), nil
}

// entryRuns is each model's and tool server's alarm as this node's own table judges it. One
// that has not run yet is not silent about them alone: this node says so of every alarm
// ([Sources.alarmsOf]).
func (s Sources) entryRuns() []statelog.EntryRun {
	if s.AlarmEntries == nil {
		return nil
	}
	runs, _ := s.AlarmEntries()
	return runs
}

// standing is the alarms that stay, in the alarm table's own terms: fleet's by kind, and
// entries' by the model or the tool server each is about, but for those that leave nothing to
// find out ([statelog.Known]). One that has just cleared on a node and stays on another has
// not lapsed: it is the other's still.
func standing(fleet []nodeAlarms, entries []statelog.EntryRun) advisor.FleetAlarms {
	var out advisor.FleetAlarms
	on, lapsed := map[string][]string{}, map[string]bool{}
	// SAID BY A NODE OF ITSELF, and worth finding out about: a per-entry kind is read
	// off entries, which name what it is about.
	ofNode := func(kind string) bool {
		k := statelog.Kind(kind)
		return !statelog.Known(k) && !slices.Contains(statelog.PerEntryKinds(), k)
	}
	for _, n := range fleet {
		if !n.said {
			out.Silent = append(out.Silent, n.node)
			continue
		}
		for _, m := range n.marks {
			if m.Settled && ofNode(m.Kind) {
				on[m.Kind] = append(on[m.Kind], n.node)
			}
		}
		for _, l := range n.lapsed {
			if l.Settled && ofNode(l.Kind) {
				lapsed[l.Kind] = true
			}
		}
	}
	stays := func(id advisor.AlarmID, nodes []string) {
		kind := statelog.Kind(id.Kind)
		title, person, _ := statelog.PersonWords(kind)
		out.Settled = append(out.Settled, advisor.FleetAlarm{AlarmID: id, Title: title, Person: person,
			Halts: statelog.Halts(kind), Nodes: nodes})
	}
	for _, kind := range slices.Sorted(maps.Keys(on)) {
		slices.Sort(on[kind])
		stays(advisor.AlarmID{Kind: kind}, on[kind])
		delete(lapsed, kind)
	}
	for _, kind := range slices.Sorted(maps.Keys(lapsed)) {
		out.Lapsed = append(out.Lapsed, advisor.AlarmID{Kind: kind})
	}
	for _, e := range entries {
		if statelog.Known(e.Kind) {
			continue
		}
		id := advisor.AlarmID{Kind: string(e.Kind), Of: subjectOf(e)}
		switch {
		case !e.Stands:
			out.Lapsed = append(out.Lapsed, id)
		case !e.Settled:
			out.Begun = append(out.Begun, id)
		default:
			stays(id, nil)
		}
	}
	slices.Sort(out.Silent)
	return out
}

// subjectOf is what e's alarm is about: a model entry, or a tool server.
func subjectOf(e statelog.EntryRun) advisor.Subject {
	kind := advisor.SubjectModel
	if slices.Contains(statelog.PerServerKinds(), e.Kind) {
		kind = advisor.SubjectToolServer
	}
	return advisor.Subject{Kind: kind, Name: e.Entry}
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
