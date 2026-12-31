package kept

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/toolname"
)

// recorded is, for each tool given words no record of a call keeps, the
// arguments it takes, each with what a record keeps of it: a value that is what
// the tool takes there, or none. WHAT IS KEPT IS LISTED, never the rest, so a
// command a model misplaces is left out as well: under a name of its own (`cmd`
// for `command`), or in a server's id that swallowed the rest of the call.
//
// They are the tools for a server: the command and what it reads can carry a
// credential typed into them, and the servers' audit keeps them, for who may
// read it. Every other record says what everybody who reads it may know: that a
// command was asked for or run, on which server and why.
var recorded = map[string]map[string]func(value any) bool{
	toolname.SSHRead:    {"host": isName, "command": never},
	toolname.SSHOperate: {"host": isName, "reason": isLine, "command": never, "stdin": never},
	toolname.AskToOperate: {"item": isName, "ask": isName, "host": isName, "reason": isLine,
		"command": never, "stdin": never},
}

// maxNameBytes bounds a name ([isName]): a server's id is at most 40 characters
// (internal/config's SSHHostID) and an item's id 36, with room for a longer handle.
const maxNameBytes = 64

// isName reports whether value is one short word of the letters a server's id, an
// item's key and a person's handle are written in.
func isName(value any) bool {
	name, ok := value.(string)
	return ok && name != "" && len(name) <= maxNameBytes && !strings.ContainsFunc(name, func(r rune) bool {
		return r >= unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_.", r)
	})
}

// isLine reports whether value is text on one line, as a reason is.
func isLine(value any) bool {
	line, ok := value.(string)
	return ok && !strings.ContainsFunc(line, unicode.IsControl)
}

func never(any) bool { return false }

// Unrecorded is what a record holds in place of an argument no record keeps
// ([Arguments]). It says neither a size nor a digest: beside a short secret,
// each helps to guess it.
const Unrecorded = "(not kept on this record)"

// OtherArgument is what a record names every argument such a tool does not take:
// what a model wrote as a name may be the command.
const OtherArgument = "other argument"

// LeavesOut reports whether a record of a call to tool leaves arguments out
// whatever their size ([Arguments]). Such a call's identity is not recorded
// either: a digest of what it was given would confirm a guess at it.
func LeavesOut(tool string) bool { return recorded[tool] != nil }

// LeavingOut is every tool [LeavesOut] is true of, for a reader that knows a
// tool by the name a harness gives it.
func LeavingOut() []string { return slices.Sorted(maps.Keys(recorded)) }

// Arguments is args, a call to tool's, as every record of the call holds them:
// a value the tool's calls are not recorded with is [Unrecorded], an argument it
// does not take [OtherArgument], and a call to any other tool keeps args as they
// are. A copy where one is left out.
func Arguments(tool string, args map[string]any) map[string]any {
	takes, some := recorded[tool]
	if !some || args == nil {
		return args
	}
	out := make(map[string]any, len(args))
	for name, value := range args {
		keeps, taken := takes[name]
		switch {
		case !taken:
			name, value = OtherArgument, Unrecorded
		case !keeps(value):
			value = Unrecorded
		}
		out[name] = value
	}
	return out
}

// ArgumentsText is [Arguments] of a call known by the text a harness wrote of
// its arguments, or by the start of one: what a cut text shows whole is read, so
// the record still says the server, and [Unrecorded] alone stands for a text
// nothing can be read out of.
func ArgumentsText(tool, text string) string {
	if !LeavesOut(tool) || strings.TrimSpace(text) == "" {
		return text
	}
	args, ok := decodeObject(text)
	if !ok {
		args = shownWhole(text)
	}
	if args == nil {
		return Unrecorded
	}
	out, err := plainjson.Marshal(Arguments(tool, args), "")
	if err != nil {
		return Unrecorded
	}
	return string(out)
}

// shownWhole is the members that text, the start of a JSON object, shows whole,
// and the one it ends in as [Unrecorded]; nil where it shows none, or is a whole
// object with words after it.
func shownWhole(text string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(text))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	var args map[string]any
	for {
		at, err := dec.Token()
		name, named := at.(string)
		switch {
		case err != nil:
			return args
		case !named:
			return nil
		case args == nil:
			args = map[string]any{}
		}
		var value any
		if dec.Decode(&value) != nil {
			args[name] = Unrecorded
			return args
		}
		args[name] = value
	}
}
