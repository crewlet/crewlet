package advisor

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// THE ALARM CLASSES read the alarm history the advisor log keeps: every fire
// and clear of every instance on every node (internal/engine's alarm
// episodes), which says how often and how long an alarm stood where the
// fleet's heartbeat says only what stands now.

// ClassPoolWaits is the owner's: a node whose callers queued for a database
// connection again and again, or for long. ClassBoxRoomHeld is the owner's
// too: a node whose launches waited for room on it the same way; and
// ClassBoxQuotaHeld, a company whose agents waited so for its boxes' quota.
// ClassFalseAlarm is the engine's: an objective alarm that fired and cleared
// within minutes, time after time.
const (
	ClassPoolWaits    Class = "store.pool_waits"
	ClassBoxRoomHeld  Class = "sandbox.box_room_held"
	ClassBoxQuotaHeld Class = "sandbox.box_quota_held"
	ClassFalseAlarm   Class = "objective.false_alarm"
)

// The alarm kinds these classes read, the backups' ([ClassNoVerifiedBackup]) and the
// gone server's ([bringBack]), as the published alarm table names them
// (internal/statelog's kinds, which this package does not import: a test holds them
// equal).
const (
	AlarmBackupAge     = "backup_age"
	AlarmNodeGone      = "node_gone"
	AlarmPoolStarved   = "pool_starved"
	AlarmBoxRoomHeld   = "box_room_held"
	AlarmBoxQuotaHeld  = "box_quota_held"
	AlarmObjectiveBurn = "objective_burn"
)

// SubjectNode is a node of the fleet, by its name.
const SubjectNode SubjectKind = "node"

// The thresholds: three waits in a day, or an hour of them in a week, is a
// node's pool or box line below its load; five objective alarms in a week
// each gone in ten minutes is an objective judging bursts the node recovers
// from.
const (
	minWaitsADay   = 3
	minWaitTotal   = time.Hour
	minQuickClears = 5
	quickClear     = 10 * time.Minute
)

// AlarmEpisode is one stretch an alarm instance stood on a node. RaisedLogged
// and ClearedLogged are when the advisor log took its raise and its clear (the
// clear zero while it stands), the stamps a window cuts on; StoodFor is how
// long it stood as the one tracker that saw both measured it, zero where none
// was. A raise with no stamp (an older data node's answer) counts nowhere.
type AlarmEpisode struct {
	Node, Kind, Instance        string
	RaisedLogged, ClearedLogged time.Time
	StoodFor                    time.Duration
}

// stood is how long the episode stood within [from, until], a window on the
// fleet's time its log stamps are read against, off by at most WindowClockErr
// and the log's leaders' disagreement: one wholly inside counts the span its
// tracker measured, else the overlap of its stamps with the window, a
// standing one up to until.
func (e AlarmEpisode) stood(from, until time.Time) time.Duration {
	if e.RaisedLogged.IsZero() {
		return 0
	}
	start, end := e.RaisedLogged, e.ClearedLogged
	if e.StoodFor > 0 && !end.IsZero() && !start.Before(from) && !end.After(until) {
		return e.StoodFor
	}
	if end.IsZero() || end.After(until) {
		end = until
	}
	if start.Before(from) {
		start = from
	}
	return max(end.Sub(start), 0)
}

// episodesOf is ev's episodes of kind, by node, the nodes sorted.
func episodesOf(ev Evidence, kind string) ([]string, map[string][]AlarmEpisode) {
	by := map[string][]AlarmEpisode{}
	for _, e := range ev.Episodes {
		if e.Kind == kind {
			by[e.Node] = append(by[e.Node], e)
		}
	}
	return slices.Sorted(maps.Keys(by)), by
}

// waitedOn is one node whose wait alarm was raised [minWaitsADay] times in the
// last day, or stood [minWaitTotal] in all over the week: how many raises in
// the day, and the minutes it stood in the week.
type waitedOn struct {
	node         string
	day, minutes int64
}

// waitsOf is every node whose alarm of kind stood often or long enough to be
// its own load, not a burst ([waitedOn]), the nodes sorted.
func waitsOf(ev Evidence, kind string) []waitedOn {
	nodes, by := episodesOf(ev, kind)
	until := ev.EpisodesUntil
	var out []waitedOn
	for _, node := range nodes {
		var day int64
		var total time.Duration
		for _, e := range by[node] {
			if !e.RaisedLogged.IsZero() && !e.RaisedLogged.Before(until.Add(-24*time.Hour)) {
				day++
			}
			total += e.stood(until.Add(-Window), until)
		}
		if day < minWaitsADay && total < minWaitTotal {
			continue
		}
		out = append(out, waitedOn{node: node, day: day, minutes: int64(total / time.Minute)})
	}
	return out
}

// waitedItem is a node's waits as a finding's item and facts.
func (w waitedOn) waitedItem() (string, []Fact) {
	return fmt.Sprintf("%s in the last day, %s this week", words.Count(int(w.day), "wait", "waits"),
			words.Count(int(w.minutes), "minute", "minutes")),
		[]Fact{{Key: "waits_day", Value: w.day}, {Key: "minutes", Value: w.minutes}}
}

// poolWaits is one finding per node whose `pool_starved` alarm stood often or
// long enough ([waitsOf]).
func poolWaits(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, w := range waitsOf(ev, AlarmPoolStarved) {
		item, facts := w.waitedItem()
		out = append(out, stallFinding(ClassPoolWaits, AreaSetup, Subject{Kind: SubjectNode, Name: w.node},
			item, facts, nil,
			Fix{Kind: FixOpenPage, Page: PageNodeSettings, Target: w.node, Options: []Option{}, Setting: "store.max_open_conns",
				Sentence:  fmt.Sprintf("Raise store.max_open_conns in the settings of %s, or move work off it.", w.node),
				Unchanged: "Callers keep queuing for a connection whenever the node is this busy."}))
	}
	return out
}

// boxRoomHeld is one finding per node whose `box_room_held` alarm stood
// often or long enough ([waitsOf]): its launches waited for the memory or the
// processors their runs need, held by the runs at work.
func boxRoomHeld(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, w := range waitsOf(ev, AlarmBoxRoomHeld) {
		item, facts := w.waitedItem()
		out = append(out, stallFinding(ClassBoxRoomHeld, AreaSetup, Subject{Kind: SubjectNode, Name: w.node},
			item, facts, nil,
			Fix{Kind: FixOpenPage, Page: PageNodeSettings, Target: w.node, Options: []Option{}, Setting: "node.boxes",
				Sentence: fmt.Sprintf("Raise node.boxes in the settings of %s where that sets less than its machine has. "+
					"Otherwise give it more memory or processors, or add a node that runs agents.", w.node),
				Unchanged: "Launches keep waiting for room whenever the node runs this many agents at once."}))
	}
	return out
}

// boxQuotaHeld is one finding of the company, where `box_quota_held` stood often or
// long enough on its nodes TAKEN TOGETHER ([standingAnywhere]): they wait for one quota,
// and there is one thing to raise.
func boxQuotaHeld(ev Evidence, _ func(string) SeatKind) []Finding {
	ev.Episodes = standingAnywhere(ev, AlarmBoxQuotaHeld)
	var out []Finding
	for _, w := range waitsOf(ev, AlarmBoxQuotaHeld) {
		item, facts := w.waitedItem()
		out = append(out, stallFinding(ClassBoxQuotaHeld, AreaSetup, Subject{Kind: SubjectCompany}, item, facts, nil,
			Fix{Kind: FixExternalStep, Options: []Option{}, Setting: "boxPods.quota",
				Sentence: "Raise the quota of the namespace the agents' boxes run in (boxPods.quota on a company " +
					"crewlet-operator runs), or let fewer agents run at once.",
				Unchanged: "Agents keep waiting to start whenever this many run at once."}))
	}
	return out
}

// standingAnywhere is the stretches in which an alarm of kind stood on any node, as
// episodes of one: those of several nodes that overlap are one, whose span is its stamps'
// distance, as no one tracker measured it.
func standingAnywhere(ev Evidence, kind string) []AlarmEpisode {
	var all []AlarmEpisode
	for _, e := range ev.Episodes {
		if e.Kind == kind && !e.RaisedLogged.IsZero() {
			e.Node = ""
			all = append(all, e)
		}
	}
	slices.SortFunc(all, func(a, b AlarmEpisode) int { return a.RaisedLogged.Compare(b.RaisedLogged) })
	var out []AlarmEpisode
	for _, e := range all {
		if len(out) == 0 || !out[len(out)-1].ClearedLogged.IsZero() &&
			e.RaisedLogged.After(out[len(out)-1].ClearedLogged) {
			out = append(out, e)
			continue
		}
		last := &out[len(out)-1]
		if !last.ClearedLogged.IsZero() && (e.ClearedLogged.IsZero() || e.ClearedLogged.After(last.ClearedLogged)) {
			last.ClearedLogged, last.StoodFor = e.ClearedLogged, 0
		}
	}
	return out
}

// falseAlarm is one finding per node whose `objective_burn` alarm cleared within
// [quickClear] of its raise [minQuickClears] times in the week: the engine's
// objective judging short bursts the node recovered from, said so that nobody
// reads them as outages. Quick is the span its tracker measured, never the
// distance between two records' stamps, which a late write stretches; a clear
// that carried none is never quick.
func falseAlarm(ev Evidence, _ func(string) SeatKind) []Finding {
	nodes, by := episodesOf(ev, AlarmObjectiveBurn)
	var out []Finding
	for _, node := range nodes {
		var quick int64
		for _, e := range by[node] {
			if e.StoodFor > 0 && e.StoodFor <= quickClear && !e.RaisedLogged.IsZero() &&
				!e.RaisedLogged.Before(ev.EpisodesUntil.Add(-Window)) {
				quick++
			}
		}
		if quick < minQuickClears {
			continue
		}
		out = append(out, engineFinding(ClassFalseAlarm, Subject{Kind: SubjectNode, Name: node},
			words.Count(int(quick), "alarm gone within ten minutes", "alarms gone within ten minutes"),
			[]Fact{{Key: "quick_clears", Value: quick}}, nil))
	}
	return out
}
