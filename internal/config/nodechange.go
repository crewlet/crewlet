package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/mergepatch"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/yamledit"
)

// NodeChange is what a patch makes of a node's file.
type NodeChange struct {
	// Text is the changed file, nil where a person has to make the change in it, and ByHand is then why.
	Text   []byte
	ByHand string
	// Is is the configuration the changed file gives.
	Is *Bootstrap
	// Moves is each setting that comes to hold something else, by path.
	Moves []SettingMove
}

// SettingMove is one setting a change moves, and what the change of it is held to.
type SettingMove struct {
	Path string `json:"path"`
	SettingRule
	// Before and After are its value as a person may read it, nil where the file doesn't give it.
	Before any `json:"before,omitempty"`
	After  any `json:"after,omitempty"`
}

// ProcedureError is a change refused for the settings in it that take a procedure of their own
// ([SettingProcedure]).
type ProcedureError struct{ Moves []SettingMove }

func (e *ProcedureError) Error() string {
	said := make([]string, len(e.Moves))
	for i, move := range e.Moves {
		said[i] = fmt.Sprintf("%s takes more than a new value and a restart of this node: %s says how it is changed",
			move.Path, move.How)
	}
	return strings.Join(said, "\n")
}

// FleetSettingError is a change of one node's file refused for the settings in it that the whole fleet has one
// value of ([SettingFleet]).
type FleetSettingError struct{ Moves []SettingMove }

func (e *FleetSettingError) Error() string {
	said := make([]string, len(e.Moves))
	for i, move := range e.Moves {
		said[i] = fmt.Sprintf("%s has one value for the whole fleet, which no node's own file changes: set it for "+
			"all of them, as in `crewlet fleet set %s=VALUE`", move.Path, move.Path)
	}
	return strings.Join(said, "\n")
}

// Change is what patch, a decoded JSON object in the shape of [NodeFile.Shown], makes of the file: a merge
// patch (RFC 7396), where what is sent back as it was shown stays what the file holds there. r answers for
// the node's environment, nil for this process's.
//
// A CREDENTIAL COMES IN BY A ${VAR} ALONE, never as itself, and a ${VAR} only where r answers for it. A
// [*ProcedureError] comes before every other refusal, then a [*FleetSettingError], and the others are faults
// ([Problems]).
func (f *NodeFile) Change(patch map[string]any, r *Resolver) (*NodeChange, error) {
	return f.change(patch, r, true)
}

// Becomes is what patch makes of the file where the engine itself carries out the procedure that the settings in it are for: as
// [NodeFile.Change] answers it, less the refusals of what is a procedure's, or the whole fleet's.
func (f *NodeFile) Becomes(patch map[string]any, r *Resolver) (*NodeChange, error) {
	return f.change(patch, r, false)
}

func (f *NodeFile) change(patch map[string]any, r *Resolver, ruled bool) (*NodeChange, error) {
	if r == nil {
		r = EnvOnly()
	}
	asked, err := mergepatch.Canonical(patch)
	if err != nil {
		return nil, fault(nil, ErrShape, "%s", err)
	}
	t := &taking{r: r, refers: map[string]bool{}}
	taken := t.patch(asked.(map[string]any), f.given, wholeFile())
	was, err := mergepatch.Canonical(f.given) // A copy, for the patch to be applied to.
	if err != nil {
		return nil, err
	}
	is := mergepatch.Apply(was, taken).(map[string]any)

	change := &NodeChange{Text: f.text, Moves: movesBetween(f.given, is)}
	refused, fleets := &ProcedureError{}, &FleetSettingError{}
	for i := range change.Moves {
		move := &change.Moves[i]
		move.SettingRule = ruleBetween(move.Path, f.given, is, r)
		if move.Class == SettingOpen && t.refers[move.Path] {
			move.SettingRule = personRule
		}
		switch move.Class {
		case SettingProcedure:
			refused.Moves = append(refused.Moves, *move)
		case SettingFleet:
			fleets.Moves = append(fleets.Moves, *move)
		}
	}
	if ruled && len(refused.Moves) > 0 {
		return nil, refused
	}
	if ruled && len(fleets.Moves) > 0 {
		return nil, fleets
	}
	if err = t.faults.err(); err != nil {
		return nil, err
	}

	judged := f.text
	if len(change.Moves) > 0 {
		change.Text, err = yamledit.Merge(f.text, taken)
		judged = change.Text
		var byHand *yamledit.ByHandError
		if errors.As(err, &byHand) {
			change.ByHand = byHand.Why
			judged, err = yamledit.Merge(nil, is) // Written anew, to be judged and never kept.
		}
		if err != nil {
			return nil, err
		}
	}
	if change.Is, _, err = readBootstrap(judged, r); err != nil {
		for _, leaf := range leafErrors(err) {
			if f, ok := leafFault(leaf); ok {
				f.Line = 0 // A line of a text nobody was shown.
			}
		}
		return nil, err
	}
	return change, nil
}

// HandChange is a change for a person to make in a node's file, where the engine doesn't.
type HandChange struct {
	// Give is the YAML of what the file is to hold, "" where it only loses settings. A mask in it
	// ([Redacted]) stands for what the file holds there already.
	Give string `json:"give,omitempty"`
	// Remove is the path of each setting the file is to lose.
	Remove []string `json:"remove,omitempty"`
}

// NewHandChange is patch for a person to write.
func NewHandChange(patch map[string]any) (*HandChange, error) {
	give, err := yamledit.Merge(nil, patch)
	if err != nil {
		return nil, err
	}
	out := &HandChange{Give: string(give)}
	var removed func(at Path, patch map[string]any)
	removed = func(at Path, patch map[string]any) {
		for _, name := range slices.Sorted(maps.Keys(patch)) {
			switch value := patch[name].(type) {
			case nil:
				out.Remove = append(out.Remove, entry(at, name).String())
			case map[string]any:
				removed(entry(at, name), value)
			}
		}
	}
	removed(nil, patch)
	return out, nil
}

// SettingsBetween is the path of each setting that was and is, two texts of a node's file, don't give alike.
func SettingsBetween(was, is []byte) ([]string, error) {
	before, err := ParseNodeFile(was)
	if err != nil {
		return nil, err
	}
	after, err := ParseNodeFile(is)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, move := range movesBetween(before.given, after.given) {
		paths = append(paths, move.Path)
	}
	return paths, nil
}

// SettingsNamed is the path of each setting that patch, a change of a node's file, names. WHAT NOTHING IS CALLED IS LEFT
// OUT, so that a record of what somebody asked for holds none of their own words, a credential in the wrong place for one.
func SettingsNamed(patch map[string]any) []string {
	named := []string{}
	wholeFile().eachSetting(patch, func(p place, _ any) {
		if p.is != nil {
			named = append(named, p.setting)
		}
	})
	slices.Sort(named)
	return named
}

// movesBetween is each setting that isn't the same in was and is, by path, its rule still to be found.
func movesBetween(was, is map[string]any) []SettingMove {
	before, after, places := map[string]any{}, map[string]any{}, map[string]place{}
	wholeFile().eachSetting(was, func(p place, held any) { before[p.setting], places[p.setting] = held, p })
	wholeFile().eachSetting(is, func(p place, held any) { after[p.setting], places[p.setting] = held, p })
	var out []SettingMove
	for _, path := range slices.Sorted(maps.Keys(places)) {
		old, had := before[path]
		now, has := after[path]
		if had != has || !reflect.DeepEqual(old, now) {
			out = append(out, SettingMove{Path: path, Before: places[path].shown(old), After: places[path].shown(now)})
		}
	}
	return out
}

// taking is a patch on its way into a file.
type taking struct {
	r      *Resolver
	faults problems
	// refers is each setting that comes to name a ${VAR} it didn't name before.
	refers map[string]bool
}

// patch is what of asked moves something of held, which stands at p now.
func (t *taking) patch(asked, held map[string]any, p place) map[string]any {
	out := map[string]any{}
	for name, value := range asked {
		was, there := held[name]
		fields, object := value.(map[string]any)
		switch {
		case value == nil:
			out[name] = nil
		case object:
			under, block := was.(map[string]any)
			// An empty one still takes the place of what is no block.
			if moves := t.patch(fields, under, p.field(name)); len(moves) > 0 || there && !block {
				out[name] = moves
			}
		default:
			if is := t.value(value, was, p.field(name)); !there || !reflect.DeepEqual(is, was) {
				out[name] = is
			}
		}
	}
	return out
}

// value is sent as the file is to hold it at p, where it holds held now, nil for nothing. WHAT IS SENT BACK
// AS IT WAS SHOWN IS WHAT THE FILE HOLDS, a masked credential with it.
func (t *taking) value(sent, held any, p place) any {
	if held != nil && reflect.DeepEqual(sent, p.shown(held)) {
		return held
	}
	switch sent := sent.(type) {
	case map[string]any:
		was, _ := held.(map[string]any)
		out := make(map[string]any, len(sent))
		for name, value := range sent {
			out[name] = t.value(value, was[name], p.field(name))
		}
		return out
	case []any:
		was, _ := held.([]any)
		out := make([]any, len(sent))
		for i, value := range sent {
			at := p.item(i)
			out[i] = t.value(value, at.sameAs(value, was), at)
		}
		return out
	case string:
		was, _ := held.(string)
		t.text(sent, was, p)
	default:
		if p.secret {
			t.faults.add(p.path, ErrUnknownValue, "%s", credentialInPlace)
		}
	}
	return sent
}

const credentialInPlace = "a ${VAR} naming the credential, never the credential itself: this change goes from one " +
	"machine to another, and the file it is for may be kept where others read it"

// sameAs is the one entry of held that sent, sent for p, stands for: by its id, or as it was shown. nil where
// there is none, or more than one.
func (p place) sameAs(sent any, held []any) any {
	var same any
	id, named := idOf(sent)
	for _, item := range held {
		if other, _ := idOf(item); named && other != id || !named && !reflect.DeepEqual(sent, p.shown(item)) {
			continue
		}
		if same != nil {
			return nil
		}
		same = item
	}
	return same
}

// idOf is what an entry of a list goes by, where it has an id.
func idOf(item any) (string, bool) {
	fields, _ := item.(map[string]any)
	id, ok := fields["id"].(string)
	return id, ok && id != ""
}

// text judges sent, a new text for p, which held was before.
func (t *taking) text(sent, held string, p place) {
	switch _, whole := envref.Whole(sent); {
	case sent == held:
		return
	case sent == Redacted:
		t.faults.add(p.path, ErrMissing, "%s stands for a credential the file holds, and nothing says for which. "+
			"Name the ${VAR} that holds it, or leave the setting out of the change", Redacted)
	case p.secret && sent != "" && !whole, !p.secret && writesCredential(p.setting, sent):
		t.faults.add(p.path, ErrUnknownValue, "%s", credentialInPlace)
	}
	before := envref.Names(held)
	for _, name := range envref.Names(sent) {
		if slices.Contains(before, name) {
			continue
		}
		t.refers[p.setting] = true
		if t.r.Lookup(name) == "" {
			t.faults.add(p.path, ErrMissing, "nothing on this node answers for ${%s}. Add it to the environment "+
				"`crewlet run` is started in and start that again, then make the change: a restart of the engine "+
				"alone keeps the environment it has", name)
		}
	}
}

// writesCredential reports whether value, a text for setting, has a credential written out in it, which no
// ${VAR} stands for. A name to sign in with beside a ${VAR} for its password is none.
func writesCredential(setting, value string) bool {
	written, _ := envref.Expand(value, func(string) (string, bool) { return "", true })
	for entry := range strings.SplitSeq(written, ",") {
		name, password, named := strings.Cut(signsIn(setting, entry), ":")
		if password != "" || !named && name != "" && slices.Contains(brokerAddresses, setting) {
			return true
		}
	}
	return redact.Secrets(written) != written
}
