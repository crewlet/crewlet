package toolschematest

import (
	"fmt"
	"slices"
	"unicode/utf8"
)

// The most a tool's own words may take, in characters: about three sentences
// for its description, and two short ones for an argument. What earns the room
// is package tools' "What a tool's own words say".
const (
	MaxDescription = 400
	MaxArgument    = 240
)

// Wordy is each text of a tool longer than its bound, by where it is:
// "description", or an argument's path ("fields[].config.unit"). Empty for a
// tool within both.
func Wordy(description string, schema map[string]any) []string {
	var out []string
	if n := utf8.RuneCountInString(description); n > MaxDescription {
		out = append(out, fmt.Sprintf("description is %d characters, over %d", n, MaxDescription))
	}
	return append(out, wordyArguments("", schema)...)
}

// wordyArguments is [Wordy] over schema's arguments at any depth, each named
// after prefix.
func wordyArguments(prefix string, schema map[string]any) []string {
	var out []string
	props, _ := schema["properties"].(map[string]any)
	for name, raw := range props {
		prop, _ := raw.(map[string]any)
		out = append(out, wordyArgument(prefix+name, prop)...)
	}
	slices.Sort(out)
	return out
}

// wordyArgument is one argument's own words, and its parts' under it.
func wordyArgument(path string, prop map[string]any) []string {
	var out []string
	said, _ := prop["description"].(string)
	if n := utf8.RuneCountInString(said); n > MaxArgument {
		out = append(out, fmt.Sprintf("%s is %d characters, over %d", path, n, MaxArgument))
	}
	out = append(out, wordyArguments(path+".", prop)...)
	for key, mark := range map[string]string{"items": "[]", "additionalProperties": "{}"} {
		if part, ok := prop[key].(map[string]any); ok {
			out = append(out, wordyArgument(path+mark, part)...)
		}
	}
	return out
}
