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

// nodeAlarms is what one live node says of the alarms that stand on it.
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

// companyRuns is what is wrong with the company's models and tool servers, by this node's
// own table and the other live nodes' records ([coord.CompanyAlarmRuns]); nil where nobody
// has judged them.
func (s Sources) companyRuns(records map[string]coord.NodeStatusRecord) *coord.AlarmRuns {
	var own *coord.AlarmRuns
	if s.AlarmRuns != nil {
		own = s.AlarmRuns()
	}
	return coord.CompanyAlarmRuns(s.NodeID, own, records)
}

// fleetAlarms is every alarm that stands: what each live node says of itself
// ([Sources.alarmsOf]), and what is wrong with the models and the tool servers
// ([Sources.companyRuns]). The latter is answered beside an error too, and by this node's
// table alone where the records cannot be read: that one judges them all.
func (s Sources) fleetAlarms(ctx context.Context) ([]nodeAlarms, *coord.AlarmRuns, error) {
	if s.Coord == nil {
		return nil, s.companyRuns(nil),
			errors.New("queries: this node reaches no coordination store to read the nodes' alarms from")
	}
	leases, err := s.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, s.companyRuns(nil), err
	}
	return s.alarmsOf(leases), s.companyRuns(s.statuses(ctx, leases, coord.NodeStatusRead{Alarms: true})), nil
}

// noticedAlarms is what stands, as a notice reads it. It is false where the fleet cannot be
// read, a live node has not said which alarms it has, or nobody has judged the models and the
// tool servers.
func (s Sources) noticedAlarms(ctx context.Context) (notice.Alarms, bool) {
	fleet, runs, err := s.fleetAlarms(ctx)
	complete := err == nil && runs != nil
	if err != nil {
		log.WarnContext(ctx, "advisor_fleet_alarms_unread", "error", err.Error())
	}
	var out notice.Alarms
	if runs != nil {
		out.Company = runs.Runs
	}
	for _, n := range fleet {
		if !n.said {
			complete = false
			continue
		}
		out.Nodes = append(out.Nodes, notice.NodeAlarms{Node: n.node, Marks: n.marks})
	}
	return out, complete
}

// standingAlarms is which alarms stay, for the Advisor's finding of each: on the live nodes,
// and for each model and tool server.
func (s Sources) standingAlarms(ctx context.Context) (advisor.FleetAlarms, error) {
	fleet, runs, err := s.fleetAlarms(ctx)
	if err != nil {
		return advisor.FleetAlarms{}, err
	}
	return standing(fleet, runs), nil
}

// companyAlarms is each run that stands, as the fleet question lists it: which alarm, about
// which model or tool server, since when, and in this build's words for the kind, absent for
// one that only a newer build raises.
func companyAlarms(runs []coord.AlarmRun) []map[string]any {
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		if !r.Stands {
			continue
		}
		alarm := map[string]any{"kind": r.Kind, "name": r.Entry, "since": isoOrEmpty(r.Since)}
		if title, person, ok := statelog.PersonWords(statelog.Kind(r.Kind)); ok {
			alarm["about"], alarm["title"], alarm["person"] = statelog.AboutOf(statelog.Kind(r.Kind)), title, person
		}
		out = append(out, alarm)
	}
	return out
}

// standing is the alarms that stay, in the alarm table's own terms: fleet's by kind, and
// runs by the model or the tool server each is about, but for those that leave nothing to
// find out ([statelog.Known]). One that has just cleared on a node and stays on another has
// not lapsed: it is the other's still. A nil runs is a fleet nobody has judged yet, each of
// whose nodes is silent.
func standing(fleet []nodeAlarms, runs *coord.AlarmRuns) advisor.FleetAlarms {
	var out advisor.FleetAlarms
	on, lapsed := map[string][]string{}, map[string]bool{}
	for _, n := range fleet {
		if !n.said {
			out.Silent = append(out.Silent, n.node)
			continue
		}
		for _, m := range n.marks {
			if m.Settled && !statelog.Known(statelog.Kind(m.Kind)) {
				on[m.Kind] = append(on[m.Kind], n.node)
			}
		}
		for _, l := range n.lapsed {
			if l.Settled && !statelog.Known(statelog.Kind(l.Kind)) {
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
	slices.Sort(out.Silent)
	if runs == nil {
		return out
	}
	for _, r := range runs.Runs {
		id := advisor.AlarmID{Kind: r.Kind, Of: notice.SubjectOf(r)}
		switch {
		case statelog.Known(statelog.Kind(r.Kind)):
		case !r.Stands:
			out.Lapsed = append(out.Lapsed, id)
		case !r.Settled:
			out.Begun = append(out.Begun, id)
		default:
			stays(id, nil)
		}
	}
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
