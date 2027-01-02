package alarmwake

import (
	"cmp"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fleetHealthTool is the tool the prompt sends a seat to: the health tools'
// read of every alarm firing, named by its authority row as the tool is.
const fleetHealthTool = string(authz.ActionFleetHealth)

// firingArg is the argument the prompt has the seat read fleet_health with:
// of the nodes only those with an alarm firing, which is the question a wake asks and
// an answer that stays small however many nodes the fleet has. A string here
// rather than an import, since internal/agent/builtin sits above this package;
// its TestAnAlarmWakeAsksFleetHealthOnlyForWhatIsFiring holds the prompt and
// the tool's schema to one spelling.
const firingArg = "firing"

// Prompt is what an alarm transition asks of a seat whose role carries the
// health grant.
//
// It asks the seat to look, never to act on the delivery: a transition is one
// change on one node at one instant, and what is firing now is in
// `fleet_health` (the alarm may have cleared, and a clear its node did not live
// to publish shows only there). What an alarm means and what to do are the alarm
// table's words (statelog.Describe), not ones this package wrote again.
//
// Nobody is waiting on an answer: the grant asks to be told, and a turn obliged
// to post would post on every flap. No copy is addressed; the turn may end
// having only looked.
type Prompt struct{}

var _ notify.Prompt = Prompt{}

// Source implements [notify.Prompt].
func (Prompt) Source() string { return Source }

// SubjectIsLabel implements [notify.Prompt]: never — the subject names the
// alarm, the node and what it did, which is the content.
func (Prompt) SubjectIsLabel(notify.Inbound) bool { return false }

// Addressed implements [notify.Prompt]: never. See the type's doc.
func (Prompt) Addressed(notify.Inbound) bool { return false }

// PartitionKey implements [notify.Prompt]: ONE ALARM is the conversation, on
// every node and every log or entry it stands on, so pending copies merge into
// one turn: one condition raised on each data node (each evaluates its own
// table) and a fire beside its clear; one look at `fleet_health` answers all.
// Two alarms stay two. Empty, never merged, for a copy naming no alarm.
//
// THE KEY MERGES ONLY WHAT IS PENDING AT ONCE, and nothing upstream holds a
// transition back: no hysteresis, and the outbox publishes every transition. At
// the inbox's default linger of zero the first copy starts a turn and the rest
// arrive during it, so a fleet-wide condition is two turns per granted seat, and
// an alarm flapping slower than a turn runs is a turn per transition
// (docs/concepts/event-system.md, "Alarm wakes").
func (Prompt) PartitionKey(metadata map[string]string, _ string) string {
	kind := metadata[AlarmField]
	if kind == "" {
		return ""
	}
	return "alarm:" + kind
}

// ConversationIdentity implements [notify.Prompt]: the same alarm, which is
// both the merge unit and the thread a seat follows over days — where it
// stands is in every copy's own lines.
func (p Prompt) ConversationIdentity(metadata map[string]string, subject string) string {
	return p.PartitionKey(metadata, subject)
}

// DigestNote implements [notify.Prompt]: nothing, its lead says all there is.
func (Prompt) DigestNote(map[string]string) string { return "" }

// WakesActor implements [notify.Prompt]: never, and the question does not
// arise — an alarm has no author, so the parser names no actor.
func (Prompt) WakesActor(notify.Inbound) bool { return false }

// Provenance implements [notify.Prompt]: an alert, by nobody the engine can
// name, as a monitor's is. The alarm's words are the engine's, but the values
// it reports — a node id, a stream, an error a dependency returned — are what
// the measured system said, and nothing vouches for those.
func (Prompt) Provenance(notify.Inbound, notify.Parties) notify.Provenance {
	return notify.Provenance{Source: provenance.SourceAlert}
}

// did is what each change is: the sentence its prompt opens on, and what a run
// already working on the alarm is told ([notify.Happening]). A change a newer
// build adds is told to no run, so it runs as a turn of its own.
var did = map[statelog.TransitionChange]string{
	statelog.TransitionFired:   "An alarm fired.",
	statelog.TransitionCleared: "An alarm cleared.",
}

// Build implements [notify.Prompt]. What the company called a node, a model entry or a tool
// server stands in quotes, as every name somebody chose does in a wake; the alarm's kind and
// the log are the engine's own words.
func (Prompt) Build(n notify.Inbound, _ notify.Parties) string {
	meta := map[string]string{}
	for field, value := range n.Metadata {
		meta[field] = notify.OneLine(n.Fence, value)
	}
	kind, domain := meta[AlarmField], meta[DomainField]
	node, entry := n.Quoted(n.Metadata[NodeField]), n.Quoted(n.Metadata[EntryField])
	change := statelog.TransitionChange(meta[ChangeField])

	var b strings.Builder
	b.WriteString(cmp.Or(did[change], "An alarm changed ("+string(change)+").") + "\n\n")
	b.WriteString("**Alarm:** `" + kind + "`")
	if entry != "" {
		// NOT THE NODE'S: each data node judges the company's alarms.
		b.WriteString(" for " + entryNoun(statelog.Kind(kind)) + entry + ", as node " + node + " judged it")
	} else {
		b.WriteString(" on node " + node)
	}
	if domain != "" {
		b.WriteString(", on the `" + domain + "` log")
	}
	if at, since := meta[AtField], meta[SinceField]; at != "" {
		b.WriteString("\n**When:** ")
		switch change {
		case statelog.TransitionFired:
			b.WriteString("it fired at " + at)
		case statelog.TransitionCleared:
			b.WriteString("it cleared at " + at)
			if stood := stoodFor(since, at); stood != "" {
				b.WriteString(", having stood since " + since + " (" + stood + ")")
			}
		default:
			b.WriteString("it changed at " + at)
		}
		b.WriteString(".")
	}
	if n.Body != "" {
		b.WriteString("\n**Measured:** " + n.Body)
	}
	b.WriteString("\n")

	if meaning, remedy, ok := statelog.Describe(statelog.Kind(kind)); ok {
		b.WriteString("\n**What it means:** " + meaning)
		if change != statelog.TransitionCleared {
			b.WriteString("\n**What to do:** " + remedy)
		}
		b.WriteString("\n")
	}

	b.WriteString("\nThis is one change, as one node saw it: read `" + fleetHealthTool + "` with `" + firingArg +
		": true` for every alarm firing now before you act. You were told because your role carries " +
		"the health grant: whether anything needs doing, and by whom, is yours to judge.\n")
	return b.String()
}

// entryNoun is what a per-entry kind's entry is called, by what the table says the kind is
// about, and nothing for a kind only a newer build raises.
func entryNoun(kind statelog.Kind) string {
	switch statelog.AboutOf(kind) {
	case statelog.AboutModel:
		return "the model entry "
	case statelog.AboutToolServer:
		return "the MCP server "
	case statelog.AboutNode:
		return "the node "
	}
	return ""
}

// stoodFor is how long an instance stood, from its two RFC 3339 instants, or
// "" where either is missing or unreadable.
func stoodFor(since, at string) string {
	s, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return ""
	}
	a, err := time.Parse(time.RFC3339, at)
	if err != nil || a.Before(s) {
		return ""
	}
	return a.Sub(s).Round(time.Second).String()
}
