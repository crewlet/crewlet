package advisor

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// ClassEngineAlarm is the owner's: an alarm of the published table stays on one or more
// servers.
const ClassEngineAlarm Class = "engine.alarm"

// SubjectAlarm is an alarm of the published table, by its kind: one condition however many
// servers it stands on, for the finding and for the notice of it alike.
const SubjectAlarm SubjectKind = "alarm"

// alarmElsewhere is each kind whose condition another class finds, with the setting or the
// step that ends it: the backups', and the three judged over the alarms' history.
var alarmElsewhere = map[string]Class{
	AlarmBackupAge:    ClassNoVerifiedBackup,
	AlarmPoolStarved:  ClassPoolWaits,
	AlarmBoxRoomHeld:  ClassBoxRoomHeld,
	AlarmBoxQuotaHeld: ClassBoxQuotaHeld,
}

// FleetAlarms is what the live nodes say of their alarms, but for a model entry's and a
// tool server's: each of those is drawn on its own page with the one step that ends it.
type FleetAlarms struct {
	// Settled is each alarm that stays ([coord.AlarmMark.Settled]), by its kind, sorted.
	Settled []FleetAlarm
	// Lapsed is each kind that stayed on a node and has cleared there so lately that a
	// raise would be the same run ([coord.NodeStatus.AlarmsLapsed]), sorted.
	Lapsed []string
	// Silent is each live node that has not said yet which alarms it has, sorted.
	Silent []string
}

// FleetAlarm is one alarm that stays, in the published table's own terms.
type FleetAlarm struct {
	Kind string
	// Title and Person are its words for a company owner, "" for a kind this build does
	// not raise, which only a newer one does.
	Title, Person string
	// Halts reports that work waits for as long as it stands, and no time ends it.
	Halts bool
	// Nodes is where it stays, sorted.
	Nodes []string
}

// engineAlarm is one finding per alarm that stays, in the alarm table's own words, over
// every server it stays on: what fails in a part the fleet shares raises one on each.
func engineAlarm(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, a := range ev.Alarms.Settled {
		if _, elsewhere := alarmElsewhere[a.Kind]; elsewhere || a.Title == "" {
			continue
		}
		nodes := make([]words.Said, len(a.Nodes))
		for i, n := range a.Nodes {
			nodes[i] = words.Said(n)
		}
		f := Finding{Class: ClassEngineAlarm, Severity: SeverityCosts, Actor: ActorOwner, Source: SourceEvidence,
			Area: AreaSetup, Subject: Subject{Kind: SubjectAlarm, Name: a.Kind}, Title: a.Title + ".", Why: a.Person,
			Item: words.AndMore(nodes, 3), Evidence: []Fact{{Key: "alarm_nodes", Value: int64(len(a.Nodes))}}}
		if a.Halts {
			f.Severity = SeverityBlocks
		}
		f.Fix = Fix{Kind: FixAskCrewlet, Options: []Option{},
			Sentence:  "Let Ask Crewlet find what causes it and draft the change that ends it.",
			Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
			Prompt: fmt.Sprintf("The alarm `%s` (%s) stands on %s. Look it up in Crewlet's documentation, and read "+
				"what the servers say of it and what changed in the day before it began. Tell me what causes it, and "+
				"draft the change that ends it: to the company's settings, or to a server's own. If no setting can "+
				"end it, tell me exactly what I have to do. Show me the change before making it.",
				a.Kind, a.Title, f.Item)}
		out = append(out, f)
	}
	return out
}

// cutAlarms marks on answer the alarm findings this run says nothing of ([Cut]): one of an
// alarm that has just cleared, since one that comes back soon is the same run, and one this
// build has no words for, which a newer build found and will judge.
func cutAlarms(answer *Answer, ev Evidence) {
	var lapsed, newer []words.Said
	hold := func(into *[]words.Said, kind string) {
		*into = append(*into, words.Said(kind))
		answer.Partial = append(answer.Partial, Cut{Class: ClassEngineAlarm, Name: kind})
	}
	for _, kind := range ev.Alarms.Lapsed {
		if _, elsewhere := alarmElsewhere[kind]; !elsewhere {
			hold(&lapsed, kind)
		}
	}
	for _, a := range ev.Alarms.Settled {
		if a.Title == "" {
			hold(&newer, a.Kind)
		}
	}
	if len(lapsed) > 0 {
		answer.Silent = append(answer.Silent, Silence{Class: ClassEngineAlarm, Reason: fmt.Sprintf(
			"Cleared lately, and closed once they stay clear: %s.", words.And(lapsed))})
	}
	if len(newer) > 0 {
		answer.Silent = append(answer.Silent, Silence{Class: ClassEngineAlarm, Reason: fmt.Sprintf("Raised by a "+
			"server on a newer release, and left to it to judge: %s.", words.And(newer))})
	}
}
