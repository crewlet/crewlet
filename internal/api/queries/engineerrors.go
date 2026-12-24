package queries

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/errorcount"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EngineErrorsAnswer is `engine_errors`: what the live nodes logged at error within the
// last hour, by name, each node counting its own (internal/errorcount). Both lists are
// ALWAYS LISTS.
type EngineErrorsAnswer struct {
	// Errors is each name, those that keep coming back first, then the most often.
	Errors []EngineErrorRow `json:"errors"`
	// Silent is each live node that has not said yet what it logged, as one that has just
	// started: its errors are missing here.
	Silent []string `json:"silent"`
}

// EngineErrorRow is one name, over every live node that logged it.
type EngineErrorRow struct {
	// Name is the line's fixed name, and Component the subsystem that logged it.
	Name      string `json:"name"`
	Component string `json:"component"`
	// Lines is how many came within the hour, over every node.
	Lines int `json:"lines"`
	// Recurring reports that it keeps coming back: one node says so of its own, or the
	// nodes logged it [errorcount.Often] times between them within the hour.
	Recurring bool `json:"recurring"`
	// Nodes is each node that logged it, the most often first.
	Nodes []EngineErrorNode `json:"nodes"`
	// ExplainedBy is each alarm it is put down to, by its kind: one that stands, or cleared
	// within [statelog.ExplainsFor]. ALWAYS A LIST, empty where nothing explains it or it
	// keeps coming back on nodes no alarm explains it on.
	ExplainedBy []EngineErrorAlarm `json:"explained_by"`
}

// EngineErrorAlarm is one alarm an error is put down to, by its kind and in the alarm
// table's words.
type EngineErrorAlarm struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// EngineErrorNode is one node's count of a name, and what its newest line said.
type EngineErrorNode struct {
	Node  string `json:"node"`
	Lines int    `json:"lines"`
	// Since is the first line that no hour without one lies after, and Last the newest,
	// both on the node's own clock.
	Since time.Time `json:"since"`
	Last  time.Time `json:"last"`
	// Said is the newest line's own words, redacted, "" where it has none. They can quote
	// whoever answered: a vendor, a harness, a person's own server.
	Said string `json:"said" untrusted:"fence"`
}

// engineErrors answers `engine_errors`.
func (s Sources) engineErrors(ctx context.Context, _ Params) (any, error) {
	return s.readEngineErrors(ctx)
}

// readEngineErrors is what every live node says it logged, off its status record.
func (s Sources) readEngineErrors(ctx context.Context) (EngineErrorsAnswer, error) {
	leases, records, err := s.liveStatuses(ctx, coord.NodeStatusRead{Errors: true})
	if err != nil {
		return EngineErrorsAnswer{Errors: []EngineErrorRow{}, Silent: []string{}}, err
	}
	return engineErrorsOf(leases, s.alarmsOf(leases), records), nil
}

// engineErrorsOf is what the holders of leases say they logged on their records, and what
// their alarms, fleet, explain of it.
//
// AN ERROR IS EXPLAINED ONLY WHOLE. What the nodes no alarm explains logged of it is
// judged alone, so a full disk on one node hides no fault that comes back on another.
func engineErrorsOf(leases []coord.Lease, fleet []nodeAlarms, records map[string]coord.NodeStatusRecord) EngineErrorsAnswer {
	out := EngineErrorsAnswer{Errors: []EngineErrorRow{}, Silent: []string{}}
	byName, by, rest := map[string]EngineErrorRow{}, map[string][]string{}, map[string]coord.NodeError{}
	for _, lease := range leases {
		node := nameIn(coord.ClassNode, lease.Resource)
		record, said := records[node]
		if !said {
			out.Silent = append(out.Silent, node)
		}
		for _, e := range record.Errors {
			row := byName[e.Name]
			row.Name, row.Component = e.Name, cmp.Or(row.Component, e.Component)
			row.Lines += e.Lines
			row.Recurring = row.Recurring || e.Recurring || row.Lines >= errorcount.Often
			row.Nodes = append(row.Nodes, EngineErrorNode{Node: node, Lines: e.Lines, Since: e.Since.UTC(),
				Last: e.Last.UTC(), Said: e.Said})
			kinds := explaining(fleet, node, e.Name)
			if by[e.Name] = append(by[e.Name], kinds...); len(kinds) == 0 {
				left := rest[e.Name]
				left.Lines += e.Lines
				left.Recurring = left.Recurring || e.Recurring || left.Lines >= errorcount.Often
				rest[e.Name] = left
			}
			byName[e.Name] = row
		}
	}
	for _, row := range byName {
		row.ExplainedBy = []EngineErrorAlarm{}
		if !rest[row.Name].Recurring {
			slices.Sort(by[row.Name])
			for _, kind := range slices.Compact(by[row.Name]) {
				title, _, _ := statelog.PersonWords(statelog.Kind(kind))
				row.ExplainedBy = append(row.ExplainedBy, EngineErrorAlarm{Kind: kind, Title: title})
			}
		}
		slices.SortFunc(row.Nodes, func(a, b EngineErrorNode) int {
			return cmp.Or(cmp.Compare(b.Lines, a.Lines), strings.Compare(a.Node, b.Node))
		})
		out.Errors = append(out.Errors, row)
	}
	slices.SortFunc(out.Errors, func(a, b EngineErrorRow) int {
		switch {
		case a.Recurring && !b.Recurring:
			return -1
		case b.Recurring && !a.Recurring:
			return 1
		}
		return cmp.Or(cmp.Compare(b.Lines, a.Lines), strings.Compare(a.Name, b.Name))
	})
	slices.Sort(out.Silent)
	return out
}

// recurringErrors is every error that keeps coming back, and each live node that has said
// nothing yet: read as clear, it would close what the last run found on it.
func (s Sources) recurringErrors(ctx context.Context) ([]advisor.EngineError, []string, error) {
	if s.Coord == nil || s.NodeStatuses == nil {
		return nil, nil, errors.New("queries: this node reads no status record to tell what the nodes logged at error")
	}
	answer, err := s.readEngineErrors(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []advisor.EngineError
	for _, e := range answer.Errors {
		if !e.Recurring {
			continue
		}
		found := advisor.EngineError{Name: e.Name, Lines: e.Lines, Nodes: len(e.Nodes)}
		for _, a := range e.ExplainedBy {
			found.ExplainedBy = append(found.ExplainedBy, a.Kind)
		}
		out = append(out, found)
	}
	return out, answer.Silent, nil
}
