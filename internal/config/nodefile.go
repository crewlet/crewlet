package config

import (
	"reflect"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/mergepatch"
	"github.com/crewlet/crewlet/internal/secrets"
)

// NodeFile is a node's own file as its writer wrote it: what it gives, each ${VAR} by its name. What it
// leaves to this build isn't in it.
type NodeFile struct {
	text []byte
	// given is what the file gives, each value as its field takes it, in [mergepatch.Canonical]'s form.
	given map[string]any
}

// ParseNodeFile reads text. IT JUDGES NOTHING: a file its node can't start with is one to change too.
func ParseNodeFile(text []byte) (*NodeFile, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, syntaxFault(err)
	}
	file := &NodeFile{text: text, given: map[string]any{}}
	if empty(&doc) {
		return file, nil
	}
	if err := requireMapping(&doc); err != nil {
		return nil, err
	}
	// INTO ANYTHING FIRST: the decoder holds what repeats to a bound over one whole decode, and the one
	// below is many. A name given twice fails here too.
	var anything any
	if err := decodeDocument(&doc, &anything); err != nil {
		return nil, err
	}
	var written writtenValue
	if err := doc.Decode(&written); err != nil {
		return nil, syntaxFault(err)
	}
	file.given = written.at(wholeFile()).(map[string]any)
	return file, nil
}

// Shown is what the file gives as a person may read it: a credential masked, a ${VAR} by its name.
func (f *NodeFile) Shown() map[string]any { return wholeFile().shown(f.given).(map[string]any) }

// NodeID is the id of the node that goes by the file, as [ResolveNodeID] has it: of a file that nothing can start with
// too, as long as it can be read.
func (f *NodeFile) NodeID(r *Resolver) (string, error) {
	node, _ := f.given["node"].(map[string]any)
	id, _ := node["id"].(string)
	return ResolveNodeID(&Bootstrap{Node: Node{ID: id}}, r)
}

// ManagedBy is the tool that writes the file, as it says ([Node.ManagedBy]), "" for none. r answers for the
// node's environment, nil for this process's.
func (f *NodeFile) ManagedBy(r *Resolver) string {
	if r == nil {
		r = EnvOnly()
	}
	node, _ := f.given["node"].(map[string]any)
	return textFrom(node["managed_by"], r)
}

// writtenValue is a value of a YAML document with each scalar still the node it was read from, so that a
// field of text can take what was written: `id: 0123` is the text and no number. What repeats another part
// of the document, or merges one in, is the decoder's to follow.
type writtenValue struct {
	scalar *yaml.Node
	items  []writtenValue
	fields map[string]writtenValue
}

// UnmarshalYAML implements [yaml.Unmarshaler]. The decoder hands it no null.
func (w *writtenValue) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		return n.Decode(&w.fields)
	case yaml.SequenceNode:
		return n.Decode(&w.items)
	}
	w.scalar = n
	return nil
}

// at is w as p takes it. A value of the wrong kind stays as it was written, for the rules to refuse, and so
// does a null under a name this build doesn't know, where under one it knows a null gives nothing.
func (w writtenValue) at(p place) any {
	switch {
	case w.fields != nil:
		out := make(map[string]any, len(w.fields))
		for name, inner := range w.fields {
			into := p.field(name)
			if value := inner.at(into); value != nil || into.is == nil {
				out[name] = value
			}
		}
		return out
	case w.items != nil:
		out := make([]any, len(w.items))
		for i, inner := range w.items {
			out[i] = inner.at(p.item(i))
		}
		return out
	case w.scalar == nil:
		return nil
	}
	if p.is != nil && p.is.Kind() == reflect.Bool {
		var on bool // The decoder takes `yes` and `off` for a switch in a field that is one.
		if w.scalar.Decode(&on) == nil {
			return on
		}
	}
	if p.is == nil || literalKind(p.is) {
		var held any
		if w.scalar.Decode(&held) == nil {
			if value, err := mergepatch.Canonical(held); err == nil {
				return value
			}
		}
	}
	return w.scalar.Value
}

// place is one place of a node's file.
type place struct {
	path Path
	// setting is the path of the setting it is, or is part of, and inside is whether it is part of one:
	// an entry of a list or a map.
	setting string
	inside  bool
	// is is the type a value there is read as, nil where this build declares nothing.
	is     reflect.Type
	secret bool
}

func wholeFile() place { return place{is: reflect.TypeFor[Bootstrap]()} }

// field is the place under p called name.
func (p place) field(name string) place {
	under := place{path: entry(p.path, name), setting: p.setting, inside: p.inside, secret: p.secret}
	switch {
	case p.is == nil:
	case p.is.Kind() == reflect.Struct:
		if !p.inside {
			under.setting = under.path.String()
		}
		if index, is := fieldAt(p.is, name); index != nil {
			under.is, under.secret = indirect(is), p.secret || secrets.Field(p.is.FieldByIndex(index))
		}
	case p.is.Kind() == reflect.Map:
		under.is, under.inside = indirect(p.is.Elem()), true
	}
	return under
}

// item is p's entry i, p being a list.
func (p place) item(i int) place {
	at := place{path: idx(p.path, i), setting: p.setting, inside: true, secret: p.secret}
	if p.is != nil && p.is.Kind() == reflect.Slice {
		at.is = indirect(p.is.Elem())
	}
	return at
}

// eachSetting hands visit every setting held gives, held being what stands at p.
func (p place) eachSetting(held any, visit func(place, any)) {
	fields, ok := held.(map[string]any)
	if !ok || p.inside || p.is == nil || p.is.Kind() != reflect.Struct {
		visit(p, held)
		return
	}
	for name, inner := range fields {
		p.field(name).eachSetting(inner, visit)
	}
}

// shown is held, which stands at p, as a person may read it: masked where p is declared a credential, or not
// declared at all, since nobody says then whether it is one.
func (p place) shown(held any) any {
	switch held := held.(type) {
	case nil:
		return nil
	case map[string]any:
		out := make(map[string]any, len(held))
		for name, inner := range held {
			out[name] = p.field(name).shown(inner)
		}
		return out
	case []any:
		out := make([]any, len(held))
		for i, inner := range held {
			out[i] = p.item(i).shown(inner)
		}
		return out
	case string:
		if p.is != nil && !p.secret {
			return shownText(p.setting, held)
		}
		return secrets.Mask(held)
	}
	if p.is != nil && !p.secret {
		return held
	}
	return Redacted
}
