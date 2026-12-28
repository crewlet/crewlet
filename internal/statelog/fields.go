package statelog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// VersionedField is one record field that did not exist in a domain's base
// record format, by the NAME a reader must know before it may apply a record
// carrying it. A record states the names of the fields it carries, and no other
// (package doc, "A record names the fields it needs").
//
// A field is carried when its key is present with any value but null, not
// when it is non-zero: a written zero is a value an older build would drop
// like any other. A field whose zero should not be named declares `omitempty`
// (or `omitzero`), so the struct decides presence.
type VersionedField struct {
	// Name is the field's name on the wire: "TurnSpend.Workers". A record
	// states it, a checkpoint and a snapshot keep it, and each node tells the
	// fleet it reads it, so it is never changed and never given to another
	// field.
	Name string

	// Op narrows the rule to records of one wire op; EMPTY means every op.
	// It tells apart two payloads sharing a key (a task patch and a turn's
	// spend both carrying `workers`) without a path knowing the payload type.
	Op string

	// Path is the JSON keys from the record's root to the field. An array
	// met on the way is searched element by element.
	Path []string

	// Equals narrows the rule to one VALUE at Path, compared as a JSON
	// string; EMPTY means any value but null. It is how a new KIND or OP is
	// declared (`subject.kind` equal to "file"): the key alone has been
	// carried since the base format and would name the field on every record,
	// while key and value make an older build retain the records it has no
	// applier for rather than fault at the end of its dispatch.
	Equals string

	// Gate marks a field a GATE may carry: a change to what a gate's APPLY
	// does. Every other field is refused on a gate, because an older build
	// HALTS at a gate it cannot read (deferring it would license every record
	// above it). A gate whose apply changed can neither be applied the old
	// way without diverging rows nor deferred, so halting older nodes is the
	// one honest answer. Chosen per field in the table, never by a writer.
	Gate bool

	// Retired marks a field no record is given any more, a NAME WITHOUT A PATH:
	// this build still reads the records, checkpoints and snapshots that state
	// it, and states it on none of its own. The row stays for good, since a build
	// whose table lost it would retain those records and refuse those copies.
	// A field may be retired once nothing a record holds under it ends in a row,
	// or this build's rows would differ from an older one's.
	Retired bool
}

// RecordFields is a domain's table of every field its records have gained
// since the base format, which is every one this build READS: one table per
// domain, consulted by its encoder and certified by
// [internal/statelog/statelogtest]. A field missing here is a silent
// divergence. Its order means nothing.
type RecordFields []VersionedField

// Clone is a copy sharing nothing with f, which a domain answers with: its own
// table is what its encoder stamps by, so a caller's write to it would change
// every record.
func (f RecordFields) Clone() RecordFields {
	out := make(RecordFields, len(f))
	for i, field := range f {
		field.Path = slices.Clone(field.Path)
		out[i] = field
	}
	return out
}

// Names is every field this build reads, a retired one too, sorted.
func (f RecordFields) Names() []string {
	out := make([]string, len(f))
	for i, field := range f {
		out[i] = field.Name
	}
	slices.Sort(out)
	return out
}

// Unread is which of the fields a record needs this build does not read, in
// the order given: the ONE statement of the retain rule, so the apply loop and
// the conformance suite cannot disagree about it. A record needing nothing is
// in the base format, which every build reads.
func (f RecordFields) Unread(needs []string) []string {
	var out []string
	for _, name := range needs {
		if !f.has(name) {
			out = append(out, name)
		}
	}
	return out
}

// has reports whether the table names a field.
func (f RecordFields) has(name string) bool {
	return slices.ContainsFunc(f, func(v VersionedField) bool { return v.Name == name })
}

// Carried names the versioned fields a record carries, sorted, given its op
// and its encoded JSON. A record that is not a JSON object is refused: the
// caller encoded the wrong value.
func (f RecordFields) Carried(op string, record []byte) ([]string, error) {
	return f.carried(op, record, func(VersionedField) bool { return true })
}

// Ungated names the versioned fields a record carries that a GATE may not:
// every one not marked [VersionedField.Gate], since each would halt an older
// node for a field rather than for a rule. A barrier, a trimmed record and a
// generation may carry none either.
func (f RecordFields) Ungated(op string, record []byte) ([]string, error) {
	return f.carried(op, record, func(field VersionedField) bool { return !field.Gate })
}

func (f RecordFields) carried(op string, record []byte, want func(VersionedField) bool) ([]string, error) {
	if len(f) == 0 {
		return nil, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(record, &root); err != nil {
		return nil, fmt.Errorf("statelog: read a record for its versioned fields: %w", err)
	}
	var out []string
	for _, field := range f {
		if !field.Retired && want(field) && (field.Op == "" || field.Op == op) && field.carriedBy(root) {
			out = append(out, field.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Stamp is the names a record states: those it carries beside those it already
// states, sorted, each once. What it already states is kept because a record
// a newer build wrote is encoded again by one that cannot read all of it.
//
// everyBuild is a record every build must read (a gate, the barrier, a trimmed
// record, a generation): one carrying or stating a field this table knows and
// does not mark [VersionedField.Gate] is refused.
func (f RecordFields) Stamp(op string, record []byte, stated []string, everyBuild bool) ([]string, error) {
	names, err := f.Carried(op, record)
	if err != nil {
		return nil, err
	}
	names = append(names, stated...)
	slices.Sort(names)
	names = slices.Compact(names)
	if !everyBuild {
		return names, nil
	}
	var ordinary []string
	for _, field := range f {
		if !field.Gate && slices.Contains(names, field.Name) {
			ordinary = append(ordinary, field.Name)
		}
	}
	if len(ordinary) > 0 {
		slices.Sort(ordinary)
		return nil, fmt.Errorf("statelog: a %s record must be readable by every build, and "+
			"it carries %s — an older node halts at one it cannot read", op, words.And(ordinary))
	}
	return names, nil
}

// Check refuses a table that cannot be honoured, in the suite and never at run
// time, bounded by the record each node keeps of it ([coord.RecordReads]): a
// field with no name, a name listed twice, one past [coord.MaxReadFieldBytes] or
// holding anything but plain printable ASCII, a field with no path, a retired one
// with anything but its name and gate, and names of more than
// [coord.MaxReadFieldsBytes] together.
func (f RecordFields) Check() error {
	if size := coord.ReadFieldsBytes(f.Names()); size > coord.MaxReadFieldsBytes {
		return fmt.Errorf("statelog: the names of the table's %d versioned fields take %d bytes "+
			"and a node's record of what it reads holds %d, retired ones among them, and no row "+
			"may go: raise coord.MaxReadFieldsBytes with the media gate's room measured again, or "+
			"bring what the records gain together under one new field, which is one row",
			len(f), size, coord.MaxReadFieldsBytes)
	}
	names := map[string]bool{}
	for _, field := range f {
		switch {
		case field.Name == "":
			return fmt.Errorf("statelog: a versioned field names nothing — the " +
				"name is what a record states and a node says it reads")
		case names[field.Name]:
			return fmt.Errorf("statelog: the versioned field %s is listed twice", field.Name)
		case len(field.Name) > coord.MaxReadFieldBytes || !plainName(field.Name):
			return fmt.Errorf("statelog: the versioned field %q is not at most %d plain "+
				"characters — every node keeps the name in the coordination store",
				field.Name, coord.MaxReadFieldBytes)
		case field.Retired && (len(field.Path) > 0 || field.Op != "" || field.Equals != ""):
			return fmt.Errorf("statelog: the versioned field %s is retired and says where a "+
				"record carries it: a retired row is its name, and its gate mark", field.Name)
		case !field.Retired && len(field.Path) == 0 || slices.Contains(field.Path, ""):
			return fmt.Errorf("statelog: the versioned field %s has no path to "+
				"the key it is carried under", field.Name)
		}
		names[field.Name] = true
	}
	return nil
}

// plainName reports a name of printable ASCII that JSON writes as itself, no
// space at either end.
func plainName(name string) bool {
	for i := range len(name) {
		if name[i] < ' ' || name[i] > '~' {
			return false
		}
	}
	return !strings.ContainsAny(name, "\"\\<>&") && strings.TrimSpace(name) == name
}

// carriedBy reports whether a record's decoded root carries the field: a
// non-null value at its path — any element's, where the path crosses an
// array — equal to [VersionedField.Equals] where it names one.
func (field VersionedField) carriedBy(root map[string]json.RawMessage) bool {
	return anyAt(root, field.Path, func(value json.RawMessage) bool {
		if field.Equals == "" {
			return true
		}
		var s string
		return json.Unmarshal(value, &s) == nil && s == field.Equals
	})
}

// anyAt walks path from node and reports whether a non-null value at its end
// satisfies match. An array met on the way is searched element by element.
func anyAt(node map[string]json.RawMessage, path []string, match func(json.RawMessage) bool) bool {
	value, ok := node[path[0]]
	if !ok || isNull(value) {
		return false
	}
	if len(path) == 1 {
		return match(value)
	}
	return anyIn(value, path[1:], match)
}

// anyIn descends one value, searching an array element by element.
func anyIn(value json.RawMessage, rest []string, match func(json.RawMessage) bool) bool {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case '{':
		var child map[string]json.RawMessage
		if json.Unmarshal(trimmed, &child) != nil {
			return false
		}
		return anyAt(child, rest, match)
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return false
		}
		for _, item := range items {
			if anyIn(item, rest, match) {
				return true
			}
		}
	}
	return false
}

func isNull(value json.RawMessage) bool {
	return strings.TrimSpace(string(value)) == "null"
}

// UnreadError reports a record that needs a field this build does not read, as
// a domain's decoder returns it beside the envelope the deferral files.
type UnreadError struct {
	Domain  string
	Subject string
	Fields  []string
}

func (e *UnreadError) Error() string {
	return fmt.Sprintf("%s: the record on %s needs %s, which this build does not read: it is "+
		"retained at its position and reprocessed by a build that does",
		e.Domain, e.Subject, words.And(e.Fields))
}
