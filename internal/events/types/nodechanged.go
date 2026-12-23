package types

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

func init() { events.Register[NodeChanged]() }

// NodeChanged is one thing a node runs on that is not what it was: at its start, its
// release or a setting of its own file, beside its last start's; while it runs, the
// release of a harness, as the first run on another one reported it. Which node is the
// envelope's `node`.
//
// NEVER THE FEED'S ([events.KeptOutOfFeed]): the feed reaches every member, and a
// node's settings are its operator's.
type NodeChanged struct {
	What NodeChange `json:"what"`
	// Name is the setting's dotted path, or the harness, "" for the node's own release
	// and where More says how many.
	Name string `json:"name"`
	// RunIn is the kind of box the harness ran in, as `run_in` names it, "" for any
	// other change.
	RunIn string `json:"run_in"`
	// Before and After are the two values, "" where there was none, a credential in one
	// masked. Alike, what moved is a credential in it.
	Before string `json:"before"`
	After  string `json:"after"`
	// More is how many further settings moved at the same start, each left unnamed, 0 on
	// every other record.
	More int `json:"more"`
}

// NodeChange is what of a node moved.
type NodeChange string

// What of a node moves: the release it runs, a setting of its own file, and the release of
// a harness it launches.
const (
	NodeRelease        NodeChange = "release"
	NodeSetting        NodeChange = "setting"
	NodeHarnessRelease NodeChange = "harness"
)

// NodeChanges is every one of them.
var NodeChanges = []NodeChange{NodeRelease, NodeSetting, NodeHarnessRelease}

// Valid reports whether c is one this build writes.
func (c NodeChange) Valid() bool { return slices.Contains(NodeChanges, c) }

// EventType is the "node_changed" wire type.
func (NodeChanged) EventType() string { return "node_changed" }

// maxNodeValueBytes is how much of one value a summary says: an address or a path whole,
// and of a certificate pasted into the file its opening.
const maxNodeValueBytes = 200

// Summary says what moved, from what to what: a listing never reads the payload.
func (e NodeChanged) Summary() string {
	if e.More > 0 {
		return words.Count(e.More, "more setting", "more settings") + " of its own file changed"
	}
	name := "`" + e.Name + "`"
	switch e.What {
	case NodeRelease:
		name = "Crewlet"
	case NodeHarnessRelease:
		name = e.Name + " (" + e.RunIn + ")"
	}
	to := nodeValue(" to ", e.After)
	switch {
	case e.Before == e.After:
		return name + " was changed"
	case e.Before == "":
		return name + " was set" + to
	case e.After == "":
		return name + " was removed" + nodeValue(", from ", e.Before)
	}
	return name + " went" + nodeValue(" from ", e.Before) + to
}

// nodeValue is value on one line after the word that leads to it, "" for a credential,
// which is said to have moved and never what to.
func nodeValue(word, value string) string {
	if value == redact.FieldMask {
		return ""
	}
	return word + textcut.Ellipsis(strings.Join(strings.Fields(value), " "), maxNodeValueBytes)
}
