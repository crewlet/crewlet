package catalog

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A CHANGE OF A NODE'S SETTINGS is drawn from what the node answered when it was asked to check it: what moves, what has it
// try the changed file, and whether somebody then has to have it keep that. The request says none of the three.

// What has a node try a change where that isn't a restart, as its check says it (engine.SettingsTriedBy).
const (
	triedByStart     = "start"
	triedByNextStart = "next_start"
)

// nodeSettingsTitle titles what is done to a node's settings, which approves says as the approval's verb. THE NODE COMES
// FIRST: a card gives its title one line, and the end is what a long one loses.
func nodeSettingsTitle(does, what, approves string) func(s subject) (title, verb string) {
	return func(s subject) (string, string) {
		return does + " " + possessive(firstOf(s.addressed, "the node")) + " " + what, approves
	}
}

// restartsChanged is what a node whose engine runs does with a change of its settings.
var restartsChanged = nodeOrderSays("the turns it runs", "then restarts with the changed file.",
	"It goes although another node is away, the fleet's broker needs this one or no other node does what it gives up, "+
		"which can leave the company unable to write until enough nodes are back, lose for good the messages that only "+
		"this node's copy holds, or leave undone what only this node did.")

// nodeSettingsSay is what the node does with the change.
func nodeSettingsSay(s subject) wire.Phrase {
	switch value(s.checked, "tried_by") {
	case triedByStart:
		return wire.Plain("Its engine can't run, and is started with the changed file at once.")
	case triedByNextStart:
		return wire.Plain("It's stopped, and stays so. It tries the changed file once somebody starts it.")
	}
	return restartsChanged(s)
}

// nodeSettingsNote is what becomes of the change then.
func nodeSettingsNote(s subject) wire.Phrase {
	note := "If it isn't at work within 10 minutes of that, it goes back to the file it had."
	if keep, _ := cards.Lookup(s.checked, "needs_keeping").(bool); keep {
		note += " The change may keep everybody out. So once the node is at work, somebody who still gets in has to have " +
			"it keep the change within 10 minutes, here or on its page under Nodes in Settings. Otherwise it goes back too."
	}
	return wire.Plain(note)
}

// settingRows are the settings that a check says would move, each by the path that the file, the docs and the command have
// for it. none is what one is that nobody gives, or gives as nothing: a node goes by its default then, not by none.
func settingRows(none string) func(s subject) changes {
	return func(s subject) changes {
		var out changes
		for _, move := range asList(cards.Lookup(s.checked, "moves")) {
			path := value(move, "path")
			from, fromEntries := settingWords(path, cards.Lookup(move, "before"), none)
			to, toEntries := settingWords(path, cards.Lookup(move, "after"), none)
			row := proposal.Changed(path, path, from, to)
			row.FromItems, row.Items = fromEntries, toEntries
			out = append(out, row)
		}
		return out
	}
}

// settingWords is what the setting at path holds as a person reads it, in a line, and beside that each entry of one that
// holds several. One that holds nothing is none.
func settingWords(path string, v any, none string) (line wire.Phrase, entries []wire.Phrase) {
	switch held := v.(type) {
	case []any:
		for _, entry := range held {
			entries = append(entries, wire.Plain(scalar(entry)))
		}
		line = wire.Join(entries, ", ")
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(held)) {
			entries = append(entries, wire.Plain(name+"="+scalar(held[name])))
		}
		line = wire.Join(entries, ", ")
	default:
		line = wire.Plain(scalar(v))
		if n, ok := v.(json.Number); ok && strings.HasSuffix(path, "_bytes") {
			if size, err := n.Int64(); err == nil {
				line = wire.Plain(objstore.SizeWords(size))
			}
		}
	}
	if len(line) == 0 {
		line = wire.Plain(none)
	}
	return line, entries
}
