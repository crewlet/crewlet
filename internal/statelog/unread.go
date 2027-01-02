package statelog

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// Source is one thing that alarms are judged by and a node has to ask for: the coordination store, a log or the node's own
// disk may not answer. WHAT NOBODY ANSWERED IS NEITHER "NONE" NOR 0: no alarm judged by it is raised or cleared meanwhile
// ([rule.from]), the report names it ([UnreadReport]), and one that stays unread is an alarm itself ([KindAlarmsUnjudged]).
type Source string

// The sources, in the order a report names them ([Sources]).
const (
	SourceBackups     Source = "backup_points"     // the fleet's verified backups
	SourceFloors      Source = "trim_floors"       // how far each log's trim went, and what holds it
	SourceNodes       Source = "nodes"             // the nodes' rows, and which are live or away
	SourceEvictions   Source = "log_evictions"     // whom each log has evicted, in this node's copy of it
	SourceRemovals    Source = "node_removals"     // how far each removal of a node is
	SourceLogStreams  Source = "log_streams"       // how far each log goes and how large it is, but for a log with an alarm of its own
	SourceFleetClock  Source = "fleet_clock"       // how far this node's clock stands from the others'
	SourceStatuses    Source = "node_statuses"     // what each node says of its models, tool servers and runs
	SourceStatusClock Source = "node_status_clock" // the time those are aged by
	SourceGrants      Source = "tool_server_grants"
	SourceToolLists   Source = "tool_server_listings" // what tools each server lists, and which of those were accepted
	SourceRuns        Source = "waiting_runs"         // the runs that wait for a person's approval
	SourceDeadLetters Source = "dead_letters"         // the wakes and messages that no node could read
	SourceHarness     Source = "harness_memory"       // the agents' memory that waits to be stored, counted every quarter hour
	SourceCodeChecks  Source = "code_checks"
	SourceCodeRefs    Source = "code_refs" // how many refs each repository has, counted on the trim's tick
	SourceSpend       Source = "agent_spend"
	SourceStoreFile   Source = "store_file" // the sizes of the node's database files
)

// Sources is every one, in the order a report names them.
func Sources() []Source {
	return []Source{SourceBackups, SourceFloors, SourceNodes, SourceEvictions, SourceRemovals, SourceLogStreams, SourceFleetClock,
		SourceStatuses, SourceStatusClock, SourceGrants, SourceToolLists, SourceRuns, SourceDeadLetters, SourceHarness,
		SourceCodeChecks, SourceCodeRefs, SourceSpend, SourceStoreFile}
}

// Valid reports whether s is one this build knows.
func (s Source) Valid() bool { return slices.Contains(Sources(), s) }

// patience is how long s may go unread before that is an alarm: a minute, and for what is asked only every quarter hour until
// it was missed a second time.
func (s Source) patience() time.Duration {
	if s == SourceCodeRefs || s == SourceHarness {
		return TrimInterval + FloorCacheStale
	}
	return FloorCacheStale
}

// says is s in an operator's sentence.
func (s Source) says() string { return strings.ReplaceAll(string(s), "_", " ") }

// Unread is a source that didn't answer one evaluation.
type Unread struct {
	// Kept is that its alarms are judged on what it last said, rather than left as they stand.
	Kept bool
	// Since is the first of the heartbeats in a row that it didn't answer, zero where none has asked yet.
	Since time.Time
}

// Misses notes that s didn't answer, kept saying whether its alarms are judged on its last word.
func (r *Reading) Misses(s Source, kept bool) {
	if r.Unread == nil {
		r.Unread = map[Source]Unread{}
	}
	// ONE PART WITHOUT A LAST WORD leaves the source without one.
	was, missed := r.Unread[s]
	r.Unread[s] = Unread{Kept: kept && (!missed || was.Kept)}
}

// misses reports whether s didn't answer.
func (r Reading) misses(s Source) bool {
	_, missed := r.Unread[s]
	return missed
}

// judgedBy reports whether rule is judged by s, if only in part.
func (rule rule) judgedBy(s Source) bool {
	return rule.needs(s) || slices.Contains(rule.partly, s) || rule.ofStream && s == SourceLogStreams
}

// needs reports whether rule can't be judged at all without s.
func (rule rule) needs(s Source) bool {
	return slices.Contains(rule.from, s) || rule.each != nil && slices.Contains(rule.each.sources(), s)
}

// lacks reports whether a part of what rule is judged by didn't answer, with no last word of it to go by.
func (rule rule) lacks(r Reading) bool {
	return slices.ContainsFunc(rule.partly, func(s Source) bool { return r.misses(s) && !r.Unread[s].Kept })
}

// silent reports whether what rule can't be judged without didn't answer, with no last word of it to go by.
func (rule rule) silent(r Reading) bool {
	for s, u := range r.Unread {
		if !u.Kept && rule.needs(s) {
			return true
		}
	}
	return false
}

// UnreadReport is one source that the report had no answer from.
type UnreadReport struct {
	Source Source `json:"source"`

	// Since is when this node's heartbeat first missed it, absent where only this report has.
	Since time.Time `json:"since,omitzero"`

	// Kept is that Alarms are judged on what it last said. Otherwise they stand as they stood.
	Kept bool `json:"kept"`

	// Alarms is every kind judged by it, standing or not.
	Alarms []Kind `json:"alarms"`
}

// UnreadOf is every source of r that didn't answer, in [Sources]' order.
func UnreadOf(r Reading) (out []UnreadReport) {
	for _, s := range Sources() {
		u, missed := r.Unread[s]
		if !missed {
			continue
		}
		out = append(out, UnreadReport{Source: s, Since: u.Since, Kept: u.Kept,
			Alarms: nonNil(kindsWhere(func(rule rule) bool { return rule.judgedBy(s) }))})
	}
	return out
}

// unjudgedFor is how long the longest unread of r's sources has been so, and which those are that have been for more than
// their [Source.patience]. WITHOUT THE FLOORS, which [KindFloorUnknown] says of each log.
func (r Reading) unjudgedFor() (longest time.Duration, which []string) {
	for _, s := range Sources() {
		u, missed := r.Unread[s]
		if !missed || s == SourceFloors || u.Since.IsZero() {
			continue
		}
		if d := r.At.Sub(u.Since); d > s.patience() {
			longest, which = max(longest, d), append(which, s.says())
		}
	}
	return longest, which
}

// UnreadWatch is since when a node's sources haven't answered, as its heartbeat finds them. The zero value has heard of none.
//
// MOVED BY THE HEARTBEAT ALONE ([UnreadWatch.Observe]): counted from a report, the age would follow how often one is asked for.
type UnreadWatch struct {
	mu    sync.Mutex
	since map[Source]time.Time
}

// Observe notes the sources that didn't answer the heartbeat at now: each of them keeps the instant it was first missed at,
// every other is forgotten.
func (w *UnreadWatch) Observe(now time.Time, unread []UnreadReport) {
	w.mu.Lock()
	defer w.mu.Unlock()
	next := make(map[Source]time.Time, len(unread))
	for _, u := range unread {
		if next[u.Source] = w.since[u.Source]; next[u.Source].IsZero() {
			next[u.Source] = now
		}
	}
	w.since = next
}

// Date sets since when each of r's unread sources has been so.
func (w *UnreadWatch) Date(r *Reading) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for s, u := range maps.Clone(r.Unread) {
		u.Since = w.since[s]
		r.Unread[s] = u
	}
}
