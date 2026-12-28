package config

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/mergepatch"
)

// SettingFrom is what gives a node one of the settings it runs with.
type SettingFrom string

// The node's file, its command line, its environment, what somebody set for the whole fleet ([FleetSettings]), and this
// build where nobody says anything of the setting.
const (
	FromFile        SettingFrom = "file"
	FromFlag        SettingFrom = "flag"
	FromEnvironment SettingFrom = "environment"
	FromFleet       SettingFrom = "fleet"
	FromDefault     SettingFrom = "default"
)

// SettingSources is everything a setting can come from.
func SettingSources() []SettingFrom {
	return []SettingFrom{FromFile, FromFlag, FromEnvironment, FromFleet, FromDefault}
}

// Valid reports whether f is one of this build's.
func (f SettingFrom) Valid() bool { return slices.Contains(SettingSources(), f) }

// SettingInForce is one setting a node runs with.
type SettingInForce struct {
	Path string `json:"path"`
	// Value is what it comes to, a ${VAR} by what it stands for, as a person may read it: a credential is
	// masked ([Redacted]).
	Value any         `json:"value"`
	From  SettingFrom `json:"from"`
	// By is the flag or the variable that gives it.
	By string `json:"by,omitempty"`
}

// FlagSettings is what a node's command line gives in place of its file, a setting or a whole block, each
// with the flag that does.
type FlagSettings map[string]string

// Flag is the flag that gives the setting at path, and "" where none does.
func (f FlagSettings) Flag(path string) string {
	flag, _ := nearest(f, path)
	return flag
}

// Overrides is a fault for each of moves that the command line gives, nil for none: the node never reads what its file says
// of those.
func (f FlagSettings) Overrides(moves []SettingMove) error {
	var p problems
	for _, move := range moves {
		if flag := f.Flag(move.Path); flag != "" {
			p.add(field(move.Path), ErrConflict, "%s on this node's command line gives it, and wins over the file. "+
				"Change it where the node is started from", flag)
		}
	}
	return p.err()
}

// InForce is every setting that a node started with text as its file runs with, by path. ONE THAT IS EMPTY AND
// THAT NOBODY GIVES ISN'T THERE: what the engine makes of that is its own to say. r answers for the node's
// environment, nil for this process's; over puts what the command line gives over what is read of the file,
// and flags is what that is.
func InForce(text []byte, r *Resolver, flags FlagSettings, over func(*Bootstrap) error) ([]SettingInForce, error) {
	if r == nil {
		r = EnvOnly()
	}
	file, err := ParseNodeFile(text)
	if err != nil {
		return nil, err
	}
	b, _, err := readBootstrap(text, r)
	if err != nil {
		return nil, err
	}
	if err = over(b); err != nil {
		return nil, err
	}
	tree, err := valueTree(b)
	if err != nil {
		return nil, err
	}
	if tree, err = mergepatch.Canonical(tree); err != nil {
		return nil, err
	}
	rows := map[string]SettingInForce{}
	wholeFile().eachSetting(file.given, func(p place, _ any) {
		rows[p.setting] = SettingInForce{Path: p.setting, Value: p.nothing(), From: FromFile}
	})
	wholeFile().eachSetting(tree, func(p place, held any) {
		rows[p.setting] = SettingInForce{Path: p.setting, Value: p.shown(held),
			From: cmp.Or(rows[p.setting].From, FromDefault)}
	})
	if rows["node.id"], err = idInForce(b, r); err != nil {
		return nil, err
	}
	out := make([]SettingInForce, 0, len(rows))
	for _, path := range slices.Sorted(maps.Keys(rows)) {
		row := rows[path]
		if flag := flags.Flag(path); flag != "" {
			row.From, row.By = FromFlag, flag
		}
		out = append(out, row)
	}
	return out, nil
}

// idInForce is what b's node goes by ([ResolveNodeID]).
func idInForce(b *Bootstrap, r *Resolver) (SettingInForce, error) {
	id, err := ResolveNodeID(b, r)
	row := SettingInForce{Path: "node.id", Value: id, From: FromFile}
	switch {
	case b.Node.ID != "":
	case strings.TrimSpace(r.Lookup(NodeIDEnvVar)) != "":
		row.From, row.By = FromEnvironment, NodeIDEnvVar
	default:
		row.From = FromDefault
	}
	return row, err
}

// nothing is what a setting at p holds where it is empty.
func (p place) nothing() any {
	switch {
	case p.is == nil:
		return nil
	case p.is.Kind() == reflect.Bool:
		return false
	case literalKind(p.is):
		return int64(0)
	case p.is.Kind() == reflect.Slice:
		return []any{}
	case p.is.Kind() == reflect.Map:
		return map[string]any{}
	}
	return ""
}
