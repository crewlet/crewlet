package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/redact"
)

// NodeSetting is one value of a node's own file, by the dotted path it is given under.
type NodeSetting struct {
	Path string
	// Shown is the value as a person may read it: a credential is masked ([Redacted]).
	Shown string
	// Held is the value itself, to compare by. Where it is not what is shown it holds a
	// credential, and is never logged or stored.
	Held string
	// Given is whether the file says so: false for a value an empty file has too, which
	// is this build's default, and another build's may be another.
	Given bool
}

// Settings is every value b holds, by path, so a node can tell what of its file moved
// between two of its starts. A default the file empties is there, given and holding
// nothing. A KEY'S MATERIAL IS LEFT OUT: its ids say a rotation, and nothing made of a
// key is kept to say more.
func (b *Bootstrap) Settings() ([]NodeSetting, error) {
	own, empty := *b, DefaultBootstrap()
	own.Secrets.Keys = slices.Clone(b.Secrets.Keys)
	for i := range own.Secrets.Keys {
		own.Secrets.Keys[i].Material = ""
	}
	unset, err := empty.values()
	if err != nil {
		return nil, err
	}
	out, err := own.values()
	if err != nil {
		return nil, err
	}
	defaults := map[string]string{}
	for _, s := range unset {
		defaults[s.Path] = s.Held
	}
	for i, s := range out {
		held, ok := defaults[s.Path]
		out[i].Given = !ok || held != s.Held
		delete(defaults, s.Path)
	}
	for _, path := range slices.Sorted(maps.Keys(defaults)) {
		out = append(out, NodeSetting{Path: path, Given: true})
	}
	return out, nil
}

// values is every value b holds, by path. An empty one is none, being what an absent
// one is.
func (b *Bootstrap) values() ([]NodeSetting, error) {
	held, err := valueTree(b)
	if err != nil {
		return nil, err
	}
	masked := reflect.New(reflect.TypeFor[Bootstrap]())
	copyMasking(reflect.ValueOf(*b), masked.Elem(), false)
	shown, err := valueTree(masked.Interface())
	if err != nil {
		return nil, err
	}
	var out []NodeSetting
	valuesUnder("", held, shown, &out)
	return out, nil
}

// valueTree is doc as its JSON form nests, so a path is the names its writer used.
func valueTree(doc any) (any, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("config: encode a node's file to compare it: %w", err)
	}
	read := json.NewDecoder(bytes.NewReader(raw))
	read.UseNumber()
	var out any
	if err := read.Decode(&out); err != nil {
		return nil, fmt.Errorf("config: decode a node's file to compare it: %w", err)
	}
	return out, nil
}

// valuesUnder appends every value under held. SHOWN HAS HELD'S SHAPE, since masking
// replaces a string by a string; a value with none beside it reads as masked, never as
// itself.
func valuesUnder(path string, held, shown any, out *[]NodeSetting) {
	switch value := held.(type) {
	case nil:
	case map[string]any:
		beside, _ := shown.(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(value)) {
			under := key
			if path != "" {
				under = path + "." + key
			}
			valuesUnder(under, value[key], beside[key], out)
		}
	case []any:
		beside, _ := shown.([]any)
		for i, item := range value {
			var other any
			if i < len(beside) {
				other = beside[i]
			}
			valuesUnder(path+"["+strconv.Itoa(i)+"]", item, other, out)
		}
	default:
		is := fmt.Sprint(value)
		if is == "" {
			return
		}
		said := Redacted
		if shown != nil {
			setting, _, _ := strings.Cut(path, "[") // A list is one setting.
			said = shownText(setting, fmt.Sprint(shown))
		}
		*out = append(*out, NodeSetting{Path: path, Shown: said, Held: is})
	}
}

// brokerAddresses are the settings whose address may sign in by one bare name, a token before its `@`.
// Anywhere else a bare name before one is an e-mail address, or part of a path.
var brokerAddresses = []string{"stream.url", "stream.leaf.urls", "stream.cluster.peers"}

// signsIn is what entry, one of the addresses setting gives, signs in with, and "" where it doesn't.
func signsIn(setting, entry string) string {
	scheme, userinfo, _ := cutUserinfo(entry)
	if scheme != "" || strings.Contains(userinfo, ":") || slices.Contains(brokerAddresses, setting) {
		return userinfo
	}
	return ""
}

// shownText is a value of setting as a person may read it, in a field that declares no credential: an
// address can carry one all the same, so each of a list's loses what it signs in with ([withoutUserinfo]),
// and the patterns have their word on the rest.
func shownText(setting, value string) string {
	entries := strings.Split(value, ",")
	for i, entry := range entries {
		if signsIn(setting, entry) != "" {
			entries[i] = withoutUserinfo(entry)
		}
	}
	return redact.Secrets(strings.Join(entries, ","))
}
