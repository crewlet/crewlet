package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/mergepatch"
	"github.com/crewlet/crewlet/internal/objstore"
)

// FleetSettings is what the whole fleet has one value of ([SettingFleet]), as people set it: an object in
// the shape of a node's file. What it doesn't give nobody has set, and each stream then stays as it was
// made. The zero value gives nothing.
type FleetSettings struct{ given map[string]any }

// ReadFleetSettings reads text, what [FleetSettings.Text] gave, maybe on a later build: what this one has
// no such setting for, or couldn't take as its value, stays in it, and nobody here goes by it.
func ReadFleetSettings(text json.RawMessage) (FleetSettings, error) {
	if len(text) == 0 {
		return FleetSettings{}, nil
	}
	var held map[string]any
	if err := json.Unmarshal(text, &held); err != nil {
		return FleetSettings{}, fmt.Errorf("config: the fleet's settings are no object: %w", err)
	}
	given, err := mergepatch.Canonical(held)
	if err != nil {
		return FleetSettings{}, err
	}
	return FleetSettings{given: given.(map[string]any)}, nil
}

// Text is the settings as they are kept.
func (f FleetSettings) Text() (json.RawMessage, error) {
	if f.given == nil {
		return json.RawMessage("{}"), nil
	}
	return json.Marshal(f.given)
}

// Values is each of them that this build goes by, by its path.
func (f FleetSettings) Values() map[string]any {
	out := map[string]any{}
	_, _, unread := f.Files()
	wholeFile().eachSetting(f.given, func(p place, held any) {
		if p.is != nil && RuleOf(p.setting).Class == SettingFleet && judgeFleetValue(p, held) == nil &&
			(unread == nil || !OfFiles(p.setting)) {
			out[p.setting] = held
		}
	})
	return out
}

// References is every ${VAR} that they name, by the setting that names it. One that a later build's setting names is among them:
// whoever is about to remove a secret has to hear of each that needs it.
func (f FleetSettings) References() []Reference { return References(f.given) }

// Over is b with what the fleet has in the place of what this node's own file gives, but for where the company's files are
// ([FleetSettings.Files]): a node goes by the fleet's record of that, since they may still be on their way.
func (f FleetSettings) Over(b *Bootstrap) (*Bootstrap, error) {
	held := map[string]any{}
	for path, value := range f.Values() {
		if OfFiles(path) {
			continue
		}
		at := held
		blocks := strings.Split(path, ".")
		for _, block := range blocks[:len(blocks)-1] {
			under, _ := at[block].(map[string]any)
			if under == nil {
				under = map[string]any{}
				at[block] = under
			}
			at = under
		}
		at[blocks[len(blocks)-1]] = value
	}
	text, err := json.Marshal(held)
	if err != nil {
		return nil, err
	}
	out := *b
	if err := json.Unmarshal(text, &out); err != nil {
		return nil, fmt.Errorf("config: lay the fleet's settings over a node's own: %w", err)
	}
	return &out, nil
}

// InForce is held, what a node runs with by its own ([InForce]), with what somebody set for the whole fleet in the place
// of what the node gives of it.
func (f FleetSettings) InForce(held []SettingInForce) []SettingInForce {
	values := f.Values()
	files := values[filesBlock+".backend"] != nil
	out := slices.DeleteFunc(slices.Clone(held), func(s SettingInForce) bool {
		return values[s.Path] != nil || files && OfFiles(s.Path)
	})
	for path, value := range values {
		out = append(out, SettingInForce{Path: path, Value: value, From: FromFleet})
	}
	slices.SortFunc(out, func(a, b SettingInForce) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// FleetChange is what a patch makes of the fleet's settings.
type FleetChange struct {
	Is FleetSettings
	// Moves is each setting that comes to hold something else, by path.
	Moves []SettingMove
}

// NodeSettingError is a change of the fleet's settings refused for the settings in it that each node has
// one of its own of.
type NodeSettingError struct{ Paths []string }

func (e *NodeSettingError) Error() string {
	said := make([]string, len(e.Paths))
	for i, path := range e.Paths {
		said[i] = fmt.Sprintf("%s is each node's own: name the node that it is to change on, as in "+
			"`crewlet fleet set NODE %s=VALUE`", path, path)
	}
	return strings.Join(said, "\n")
}

// Change is what patch, a decoded JSON object in the same shape, makes of the settings: a merge patch (RFC
// 7396), where null has nobody say it any more, so that each stream stays as it is. A [*NodeSettingError]
// comes before every other refusal, and the others are faults ([Problems]).
func (f FleetSettings) Change(patch map[string]any) (*FleetChange, error) {
	asked, err := mergepatch.Canonical(patch)
	if err != nil {
		return nil, fault(nil, ErrShape, "%s", err)
	}
	var faults problems
	own := &NodeSettingError{}
	wholeFile().eachSetting(asked, func(p place, value any) {
		switch {
		case p.is == nil:
			faults.add(p.path, ErrUnknownField, "is no setting: `crewlet fleet settings` lists what the whole "+
				"fleet has one value of")
		case p.is.Kind() == reflect.Struct:
			faults.add(p.path, ErrShape, "is a block of settings: name the ones to change in it")
		case RuleOf(p.setting).Class != SettingFleet:
			own.Paths = append(own.Paths, p.setting)
		case value != nil:
			faults.wrap(judgeFleetValue(p, value))
		}
	})
	if len(own.Paths) > 0 {
		slices.Sort(own.Paths)
		own.Paths = slices.Compact(own.Paths)
		return nil, own
	}
	slices.SortFunc(faults, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	if err = faults.err(); err != nil {
		return nil, err
	}
	was, err := mergepatch.Canonical(f.given) // A copy, for the patch to be applied to.
	if err != nil {
		return nil, err
	}
	is := mergepatch.Apply(was, asked).(map[string]any)
	dropsBucket(is, asked.(map[string]any))
	dropEmpty(is, wholeFile())
	change := &FleetChange{Is: FleetSettings{given: is}, Moves: movesBetween(f.given, is)}
	for i := range change.Moves {
		change.Moves[i].SettingRule = RuleOf(change.Moves[i].Path)
	}
	if slices.ContainsFunc(change.Moves, func(m SettingMove) bool { return OfFiles(m.Path) }) {
		if _, _, err = change.Is.Files(); err != nil {
			return nil, err
		}
	}
	return change, nil
}

// dropEmpty takes each block that gives nothing any more out of held, which stands at p.
func dropEmpty(held map[string]any, p place) {
	for name, value := range held {
		under, object := value.(map[string]any)
		at := p.field(name)
		if !object || at.is == nil || at.is.Kind() != reflect.Struct {
			continue
		}
		if dropEmpty(under, at); len(under) == 0 {
			delete(held, name)
		}
	}
}

// settingAt is every setting of a node's file, by its path.
var settingAt = sync.OnceValue(func() map[string]Setting {
	out := map[string]Setting{}
	for _, s := range Settings() {
		out[s.Path] = s
	}
	return out
})

// judgeFleetValue is what keeps value from being what the whole fleet has at p, nil for nothing.
//
// WHAT A NODE'S FILE TAKES, AND NEVER A ZERO OR AN EMPTY TEXT, by which a file says that it leaves the setting
// to somebody else: for the fleet that is what null says.
func judgeFleetValue(p place, value any) error {
	s := settingAt()[p.setting]
	switch s.Type {
	case SettingString:
		text, is := value.(string)
		switch {
		case !is || strings.TrimSpace(text) == "":
			return fault(p.path, ErrShape, "must be a text that says something. To have nobody say it, give null")
		case envref.Has(text) && !namesKey(p.setting):
			return fault(p.path, ErrShape, "must be the value itself: each node would read a ${NAME} as its own environment has it")
		}
		return nil
	case SettingBoolean:
		if _, is := value.(bool); !is {
			return fault(p.path, ErrShape, "must be true or false")
		}
		return nil
	}
	var number float64
	switch value := value.(type) {
	case int64:
		number = float64(value)
	case float64:
		if s.Type == SettingInteger {
			return fault(p.path, ErrShape, "must be a whole number, got %v", value)
		}
		number = value
	default:
		of := ""
		if CountsBytes(s.Path) {
			of = " of bytes"
		}
		return fault(p.path, ErrShape, "must be a number%s", of)
	}
	switch {
	case number <= 0:
		return fault(p.path, ErrOutOfRange, "must be more than 0, got %v. To have each stream stay as it is, "+
			"give null", value)
	case s.Minimum != nil && number < *s.Minimum, s.Maximum != nil && number > *s.Maximum:
		return fault(p.path, ErrOutOfRange, "must be %s, got %s", s.bounds(), s.said(number))
	case p.setting == eventRetentionPath:
		if why := eventRetentionProblem(number); why != "" {
			return fault(p.path, ErrOutOfRange, "must be %s", why)
		}
	}
	return nil
}

// eventRetentionPath is the path of [Stream.EventRetentionHours].
const eventRetentionPath = "stream.event_retention_hours"

// CountsBytes reports whether the setting at path is a number of bytes, by the name that each such one has.
func CountsBytes(path string) bool { return strings.HasSuffix(path, "_bytes") }

// said is number, a value of the setting, as a sentence says it: 16 GiB for a number of bytes.
func (s Setting) said(number float64) string {
	if CountsBytes(s.Path) {
		return objstore.SizeWords(int64(number))
	}
	return strconv.FormatFloat(number, 'f', -1, 64)
}

// bounds is what a number for the setting may be, in the same words.
func (s Setting) bounds() string {
	switch {
	case s.Maximum == nil:
		return "at least " + s.said(*s.Minimum)
	case s.Minimum == nil || *s.Minimum <= 0:
		return "at most " + s.said(*s.Maximum)
	}
	return s.said(*s.Minimum) + " to " + s.said(*s.Maximum)
}
