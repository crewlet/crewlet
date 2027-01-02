package statelog

import "time"

// AN ALARM CAN BE ABOUT ONE THING OF THE COMPANY'S rather than the node it stands on or its
// logs: one model, say. Its rule is then judged once for each of its [family], and what a family
// is, how a reading holds it and what one of it is called is said here, once for every such rule.

// About is what an alarm is about where that is neither the node it stands on
// nor one of its logs. Every data node judges each of them for the whole
// company, so such an alarm stands on all of them and says nothing of any.
type About string

// What a per-entry kind is about.
const (
	// AboutModel is a model entry, by its key in `providers.llm`.
	AboutModel About = "model"
	// AboutToolServer is an MCP server, by its name in `mcp_servers`.
	AboutToolServer About = "tool_server"
	// AboutNode is another node than the one the alarm stands on, by its id.
	AboutNode About = "node"
)

// AboutOf is what each entry of kind is, "" for a kind about the node it stands
// on or its logs, and for one this build does not raise.
func AboutOf(kind Kind) About {
	for _, rule := range table {
		if rule.kind == kind {
			return rule.about()
		}
	}
	return ""
}

// KindsAbout is the kinds evaluated once for each of about, in table order.
func KindsAbout(about About) []Kind {
	return kindsWhere(func(r rule) bool { return r.each != nil && r.each.about() == about })
}

// PerEntryKinds is the kinds evaluated once for each of any [About], in table order.
func PerEntryKinds() []Kind {
	return kindsWhere(func(r rule) bool { return r.each != nil })
}

// family is every one of about, as a reading holds them.
type family[T any] struct {
	about About
	// in is each of them, and when they were gathered: a zero instant gathered none.
	in func(Reading) ([]T, time.Time)
	// name is what one is called.
	name func(T) string
	// from is the sources they are gathered from ([rule.from]).
	from []Source
}

// The families.
var (
	models = family[ModelCondition]{AboutModel,
		func(r Reading) ([]ModelCondition, time.Time) { return r.Models, r.ModelsAt },
		func(m ModelCondition) string { return m.Key }, []Source{SourceStatuses, SourceStatusClock}}
	toolServers = family[MCPServerCondition]{AboutToolServer,
		func(r Reading) ([]MCPServerCondition, time.Time) { return r.MCPServers, r.MCPServersAt },
		func(s MCPServerCondition) string { return s.Server }, []Source{SourceStatuses}}
	nodes = family[NodeCondition]{AboutNode,
		func(r Reading) ([]NodeCondition, time.Time) { return r.Nodes, r.NodesAt },
		func(n NodeCondition) string { return n.Node }, []Source{SourceNodes, SourceEvictions}}
	removals = family[NodeRemovalCondition]{AboutNode,
		func(r Reading) ([]NodeRemovalCondition, time.Time) { return r.NodeRemovals, r.NodeRemovalsAt },
		func(n NodeRemovalCondition) string { return n.Node }, []Source{SourceRemovals}}
)

// entryRule is a rule that is judged once for each of a family.
type entryRule interface {
	about() About
	// sources is what each of them is gathered from.
	sources() []Source
	// holds is an entry for each of r's that the rule holds for, by its name: none
	// where r gathered none.
	holds(r Reading) []AlarmEntry
	// unjudged is the name of each of r's that the rule can't judge, and "" for every
	// one where r gathered none.
	unjudged(r Reading) []string
}

// eachOf is a rule for each of a family.
type eachOf[T any] struct {
	family family[T]
	// fires answers one's entry, its key left out, and whether the rule holds for it at
	// the instant they were gathered.
	fires func(one T, at time.Time) (AlarmEntry, bool)
	// unread reports one that fires can't judge from what is known of it: its instance is
	// neither raised nor cleared ([Unjudged]). Nil for a rule that can judge each.
	unread func(one T) bool
}

// each is the rule that fires judges for each of f.
func (f family[T]) each(fires func(one T, at time.Time) (AlarmEntry, bool)) eachOf[T] {
	return eachOf[T]{family: f, fires: fires}
}

// unless is the rule but for each that unread reports.
func (e eachOf[T]) unless(unread func(one T) bool) eachOf[T] {
	e.unread = unread
	return e
}

func (e eachOf[T]) about() About { return e.family.about }

func (e eachOf[T]) sources() []Source { return e.family.from }

func (e eachOf[T]) holds(r Reading) []AlarmEntry {
	all, at := e.family.in(r)
	if at.IsZero() {
		return nil
	}
	var out []AlarmEntry
	for _, one := range all {
		if e.unread != nil && e.unread(one) {
			continue
		}
		if entry, holds := e.fires(one, at); holds {
			entry.Key = e.family.name(one)
			out = append(out, entry)
		}
	}
	return out
}

func (e eachOf[T]) unjudged(r Reading) []string {
	all, at := e.family.in(r)
	if at.IsZero() {
		return []string{""}
	}
	var out []string
	for _, one := range all {
		if e.unread != nil && e.unread(one) {
			out = append(out, e.family.name(one))
		}
	}
	return out
}
