package config

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/secrets"
)

// SettingType is what the value of a setting is, in JSON Schema's words.
type SettingType string

// The types a setting of a node's file, or an entry of one, has.
const (
	SettingString  SettingType = "string"
	SettingInteger SettingType = "integer"
	SettingNumber  SettingType = "number"
	SettingBoolean SettingType = "boolean"
	SettingArray   SettingType = "array"
	SettingObject  SettingType = "object"
)

// SettingTypes is every type there is.
func SettingTypes() []SettingType {
	return []SettingType{SettingString, SettingInteger, SettingNumber, SettingBoolean, SettingArray, SettingObject}
}

// Valid reports whether t is one of this build's types.
func (t SettingType) Valid() bool { return slices.Contains(SettingTypes(), t) }

// Setting is one that a node's file can hold: what it takes, and what a change of it is held to.
type Setting struct {
	Path string `json:"path"`
	SettingRule
	Type SettingType `json:"type"`
	// Items is what each entry of an array, or of an object by its name, is, "" for every other type.
	Items SettingType `json:"items,omitempty"`
	// Enum is all that it takes, or that each of its entries does, empty where it takes any value of its type.
	Enum []string `json:"enum,omitempty"`
	// Minimum and Maximum are a number's bounds, nil for none.
	Minimum *float64 `json:"minimum"`
	Maximum *float64 `json:"maximum"`
	// Secret is a credential, or a list whose entries hold one.
	Secret bool `json:"secret"`
	// FleetWide is one that every node is to have alike ([FleetWide]).
	FleetWide   bool   `json:"fleet_wide"`
	Description string `json:"description"`
}

// Settings is every setting that a node's file can hold, in the order the file's types declare them.
//
// WHAT THE SCHEMA SAYS OF EACH, ONE BY ONE, for a reader that shows a setting or offers to change it: the schema's own
// form is for judging a whole file, with a ${VAR} beside every value and the blocks behind references.
func Settings() []Setting { return settingsUnder(reflect.TypeFor[Bootstrap](), nil, false) }

// settingsUnder is every setting of the block at path, which t declares. secret says the block is one of credentials.
func settingsUnder(t reflect.Type, path Path, secret bool) []Setting {
	var out []Setting
	for i := range t.NumField() {
		f := t.Field(i)
		name, authored := yamlName(f)
		if !f.IsExported() || !authored {
			continue
		}
		at, is, hidden := entry(path, name), indirect(f.Type), secret || secrets.Field(f)
		if is.Kind() == reflect.Struct {
			out = append(out, settingsUnder(is, at, hidden)...)
			continue
		}
		s := Setting{Path: at.String(), SettingRule: RuleOf(at.String()), Type: typeOf(is), Secret: hidden,
			FleetWide: FleetWide(at.String()), Description: f.Tag.Get("desc")}
		if s.Type == SettingArray || s.Type == SettingObject {
			s.Items = typeOf(indirect(is.Elem()))
			s.Secret = s.Secret || holdsCredential(is.Elem(), map[reflect.Type]bool{})
		}
		says := parseDirectives(f.Tag.Get("js"))
		if closed, ok := says["enum"]; ok {
			s.Enum = strings.Split(closed, "|")
		}
		s.Minimum, s.Maximum = boundOf(says["min"]), boundOf(says["max"])
		out = append(out, s)
	}
	return out
}

// typeOf is the type of a value read as t.
func typeOf(t reflect.Type) SettingType {
	switch {
	case t.Kind() == reflect.Bool:
		return SettingBoolean
	case integerKind(t):
		return SettingInteger
	case literalKind(t):
		return SettingNumber
	case t.Kind() == reflect.Slice:
		return SettingArray
	case t.Kind() == reflect.Map, t.Kind() == reflect.Struct:
		return SettingObject
	}
	return SettingString
}

// holdsCredential reports whether a type carries a secret-tagged field anywhere beneath it.
func holdsCredential(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		return holdsCredential(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			field := t.Field(i)
			if !field.IsExported() {
				continue
			}
			if secrets.Field(field) || holdsCredential(field.Type, seen) {
				return true
			}
		}
	}
	return false
}

// boundOf is the number a directive gives, nil for none.
func boundOf(directive string) *float64 {
	n, err := strconv.ParseFloat(directive, 64)
	if err != nil {
		return nil
	}
	return &n
}
