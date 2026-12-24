package advisor

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// ClassEngineAlarm is the owner's: an alarm of the published table stays, on one or more
// servers or for one model or tool server.
const ClassEngineAlarm Class = "engine.alarm"

// SubjectAlarm is an alarm of the published table, by its kind: one condition however many
// servers it stands on, for the finding and for the notice of it alike.
const SubjectAlarm SubjectKind = "alarm"

// SubjectToolServer is an entry of `mcp_servers`, by its name.
const SubjectToolServer SubjectKind = "tool_server"

// alarmElsewhere is each kind whose condition another class finds, with the setting or the
// step that ends it: the backups', and the three judged over the alarms' history.
var alarmElsewhere = map[string]Class{
	AlarmBackupAge:    ClassNoVerifiedBackup,
	AlarmPoolStarved:  ClassPoolWaits,
	AlarmBoxRoomHeld:  ClassBoxRoomHeld,
	AlarmBoxQuotaHeld: ClassBoxQuotaHeld,
}

// AlarmID is one alarm of the fleet: its kind, and the model or the tool server it is about,
// the zero Subject for one about the servers it stands on.
type AlarmID struct {
	Kind string
	Of   Subject
}

// about is the subject and the focus of a's finding: a model or a tool server is what its
// finding is about, so that everything found of it is found of one thing, and the alarm is
// what is said of it.
func (a AlarmID) about() (Subject, string) {
	if a.Of == (Subject{}) {
		return Subject{Kind: SubjectAlarm, Name: a.Kind}, ""
	}
	return a.Of, a.Kind
}

// Key is the key of a's finding.
func (a AlarmID) Key() string {
	f := Finding{Class: ClassEngineAlarm}
	f.Subject, f.Focus = a.about()
	return Key(f)
}

// String is a as a run's page and a log line name it.
func (a AlarmID) String() string {
	if a.Of.Name == "" {
		return a.Kind
	}
	return a.Kind + " (" + a.Of.Name + ")"
}

// AlarmOf is the kind of the alarm f is about, "" for a finding of any other class.
func AlarmOf(f Finding) string {
	if f.Class != ClassEngineAlarm {
		return ""
	}
	return cmp.Or(f.Focus, f.Subject.Name)
}

// FleetAlarms is what stands on the live nodes: each alarm about the servers it stands on by
// what they say of themselves, and each about a model or a tool server by the reading node's
// own table, which judges every one of them. An alarm whose own words say all there is to
// know of it (statelog.Known) is a notice alone, and not among them.
type FleetAlarms struct {
	// Settled is each alarm that stays ([coord.AlarmMark.Settled]), sorted.
	Settled []FleetAlarm
	// Lapsed is each that stayed and has cleared so lately that a raise would be the same
	// run ([coord.NodeStatus.AlarmsLapsed]), sorted.
	Lapsed []AlarmID
	// Begun is each model's and tool server's that has not stood long enough to say that it
	// stays, sorted. The node that found one before may be another, so it is not over.
	Begun []AlarmID
	// Silent is each live node that has not said yet which alarms it has, sorted.
	Silent []string
}

// FleetAlarm is one alarm that stays, in the published table's own terms.
type FleetAlarm struct {
	AlarmID
	// Title and Person are its words for a company owner, "" for a kind this build does
	// not raise, which only a newer one does.
	Title, Person string
	// Halts reports that work waits for as long as it stands, and no time ends it.
	Halts bool
	// Nodes is where it stays, sorted, none for one about a model or a tool server.
	Nodes []string
}

// engineAlarm is one finding per alarm that stays, in the alarm table's own words, over
// every server it stays on: what fails in a part the fleet shares raises one on each. One
// about a model or a tool server is a finding of each, since each is mended on its own.
func engineAlarm(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, a := range ev.Alarms.Settled {
		if _, elsewhere := alarmElsewhere[a.Kind]; elsewhere || a.Title == "" {
			continue
		}
		f := Finding{Class: ClassEngineAlarm, Severity: SeverityCosts, Actor: ActorOwner, Source: SourceEvidence,
			Area: AreaSetup, Title: a.Title + ".", Why: a.Person, Evidence: []Fact{}}
		f.Subject, f.Focus = a.about()
		var on, says string
		if a.Of == (Subject{}) {
			nodes := make([]words.Said, len(a.Nodes))
			for i, n := range a.Nodes {
				nodes[i] = words.Said(n)
			}
			f.Item, f.Evidence = words.AndMore(nodes, 3), []Fact{{Key: "alarm_nodes", Value: int64(len(a.Nodes))}}
			on, says = f.Item, "what the servers say of it"
		} else {
			f.Item = a.Of.Name
			on = "the " + strings.ReplaceAll(string(a.Of.Kind), "_", " ") + " `" + a.Of.Name + "`"
			says = "what the engine last heard of it"
		}
		if a.Halts {
			f.Severity = SeverityBlocks
		}
		f.Fix = Fix{Kind: FixAskCrewlet, Options: []Option{},
			Sentence:  "Let Ask Crewlet find what causes it and draft the change that ends it.",
			Unchanged: "Nothing changes until you approve what Ask Crewlet drafts.",
			Prompt: fmt.Sprintf("The alarm `%s` (%s) stands on %s. Look it up in Crewlet's documentation, and read "+
				"%s and what changed in the day before it began. Tell me what causes it, and "+
				"draft the change that ends it: to the company's settings, or to a server's own. If no setting can "+
				"end it, tell me exactly what I have to do. Show me the change before making it.",
				a.Kind, a.Title, on, says)}
		out = append(out, f)
	}
	return out
}

// cutAlarms marks on answer the alarm findings this run says nothing of ([Cut]): one of an
// alarm that has just cleared, since one that comes back soon is the same run, one of an
// alarm that has only just begun where this run looks, and one this build has no words for,
// which a newer build found and will judge.
func cutAlarms(answer *Answer, ev Evidence) {
	hold := func(alarms []AlarmID, why string) {
		var said []words.Said
		for _, a := range alarms {
			if _, elsewhere := alarmElsewhere[a.Kind]; elsewhere {
				continue
			}
			said = append(said, words.Said(a.String()))
			answer.Partial = append(answer.Partial, Cut{Key: a.Key()})
		}
		if len(said) > 0 {
			answer.Silent = append(answer.Silent, Silence{Class: ClassEngineAlarm,
				Reason: why + ": " + words.And(said) + "."})
		}
	}
	var newer []AlarmID
	for _, a := range ev.Alarms.Settled {
		if a.Title == "" {
			newer = append(newer, a.AlarmID)
		}
	}
	hold(ev.Alarms.Lapsed, "Cleared lately, and closed once they stay clear")
	hold(ev.Alarms.Begun, "Raised only just now, and found once they stay")
	hold(newer, "Raised by a server on a newer release, and left to it to judge")
}
