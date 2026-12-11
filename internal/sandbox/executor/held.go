package executor

import (
	"bytes"
	"reflect"
	"strings"

	"github.com/crewlet/crewlet/internal/redact"
)

// Held implements [sandbox.LiveReading]: the bytes the reading holds between
// its reads, measured off what it holds ([heldBytes]), never a bound: each
// stream's decoding and text, and the buffer its lines are read through,
// which is bufio's and so [heldBytes] leaves to its holder.
func (f *follower) Held() int64 {
	n := heldBytes(f)
	for _, s := range []*liveStream{&f.events, &f.errs} {
		if s.br != nil {
			n += int64(s.br.Size())
		}
	}
	return n
}

// heldBytes is what v, a pointer, holds: its value and everything it reaches
// that is its own, each string's bytes, each slice's capacity, each map's
// entries ([mapEntryBytes]), each pointer's value once. It follows no pointer
// or interface to what is shared rather than held ([sharedType]), and a
// redaction stream is measured through [streamRetained].
//
// A MEASURE OF CONTENT BY ITS TYPES, so a field a decoder gains is counted the
// day it is added, where a sum written per decoder would miss it. The
// checkpoint benchmarks report it beside the heap a forced collection leaves
// (charged-B beside held-B), which is what holds it to the truth.
func heldBytes(v any) int64 {
	m := measure{seen: map[place]bool{}}
	return m.pointer(reflect.ValueOf(v))
}

// streamRetained is what a redaction stream holds, s a pointer to one:
// internal/redact's own report ([redact.Stream.Retained]), its stages'
// content alone where it is parked between reads. Its writer is the
// reading's, counted where the reading holds it.
func streamRetained(s reflect.Value) int64 {
	return int64((*redact.Stream)(s.UnsafePointer()).Retained())
}

var (
	// streamType is a redaction stream's, measured by [streamRetained].
	streamType = reflect.TypeFor[*redact.Stream]()
	// ownedStd are the types outside this module a reading may own through
	// a pointer or an interface: buffers of its text.
	ownedStd = map[reflect.Type]bool{
		reflect.TypeFor[bytes.Buffer]():    true,
		reflect.TypeFor[strings.Builder](): true,
	}
)

// sharedType reports whether what a pointer or an interface reaches, of type
// t, is shared rather than a reading's own: the node's [Runner], its sets of
// stage buffers (lent to each read and given back), a redaction rule, or a
// named type outside this module but the buffers [ownedStd] lists (a compiled
// pattern, a time zone, a reader over the box, which the reading uses and
// does not hold). An unnamed or built-in type is data, its own.
func sharedType(t reflect.Type) bool {
	switch {
	case t == runnerType.Elem() || t == stageBuffersType || isRule(t):
		return true
	case ownedStd[t], t.PkgPath() == "":
		return false
	}
	return !strings.HasPrefix(t.PkgPath(), "github.com/crewlet/crewlet/")
}

// runnerType is the runner a reading reads for, which is the node's.
var runnerType = reflect.TypeFor[*Runner]()

// stageBuffersType is the node's free list of stage buffers' sets.
var stageBuffersType = reflect.TypeFor[redact.StageBuffers]()

// isRule reports whether t is a redaction rule, which each stage copies out
// of the one table every stream shares, so what it points to is shared.
func isRule(t reflect.Type) bool {
	return t.PkgPath() == "github.com/crewlet/crewlet/internal/redact" && t.Name() == "rule"
}

// measure is one [heldBytes] walk: seen is every place already counted, a
// value by its address and type, so a pointer into a field counted in its
// holder (a stream's writer, the text of its own reading) is not counted
// again, nor the field after the pointer.
type measure struct{ seen map[place]bool }

// place is a value's address and type: a struct and its first field share
// an address, never a type.
type place struct {
	at uintptr
	t  reflect.Type
}

// pointer is what p, a pointer, holds, its value included: nothing where it
// is nil, already counted or shared.
func (m *measure) pointer(p reflect.Value) int64 {
	at := place{p.Pointer(), p.Type().Elem()}
	if p.IsNil() || m.seen[at] {
		return 0
	}
	m.seen[at] = true
	switch {
	case p.Type() == streamType:
		return streamRetained(p)
	case sharedType(at.t):
		return 0
	}
	return m.own(p)
}

// own is what p, a pointer counted once, holds: its value and beyond it.
func (m *measure) own(p reflect.Value) int64 {
	e := p.Elem()
	return int64(e.Type().Size()) + m.inside(e)
}

// beyond is what v, a value inside its holder, holds past its inline bytes:
// nothing where a pointer already counted it.
func (m *measure) beyond(v reflect.Value) int64 {
	if v.CanAddr() && (v.Kind() == reflect.Struct || v.Kind() == reflect.Slice || v.Kind() == reflect.String) {
		at := place{v.UnsafeAddr(), v.Type()}
		if m.seen[at] {
			return 0
		}
		m.seen[at] = true
	}
	return m.inside(v)
}

// inside is what v holds past its own inline bytes, which its holder counted.
func (m *measure) inside(v reflect.Value) int64 {
	switch v.Kind() {
	case reflect.String:
		return int64(v.Len())
	case reflect.Slice:
		if v.IsNil() {
			return 0
		}
		n := int64(v.Cap()) * int64(v.Type().Elem().Size())
		if holdsPointers(v.Type().Elem()) {
			for i := range v.Len() {
				n += m.beyond(v.Index(i))
			}
		}
		return n
	case reflect.Array:
		var n int64
		if holdsPointers(v.Type().Elem()) {
			for i := range v.Len() {
				n += m.beyond(v.Index(i))
			}
		}
		return n
	case reflect.Struct:
		switch {
		case isRule(v.Type()):
			return 0
		case v.Type() == idSetType:
			return v.FieldByIndex(idSetHeld).Int()
		}
		var n int64
		for i := range v.NumField() {
			n += m.beyond(v.Field(i))
		}
		return n
	case reflect.Map:
		if v.IsNil() {
			return 0
		}
		t := v.Type()
		n := int64(v.Len()) * mapEntryBytes(t)
		if holdsPointers(t.Key()) || holdsPointers(t.Elem()) {
			for it := v.MapRange(); it.Next(); {
				n += m.beyond(it.Key()) + m.beyond(it.Value())
			}
		}
		return n
	case reflect.Pointer:
		return m.pointer(v)
	case reflect.Interface:
		if v.IsNil() {
			return 0
		}
		e := v.Elem()
		if e.Kind() == reflect.Pointer {
			return m.pointer(e)
		}
		if sharedType(e.Type()) {
			return 0
		}
		return int64(e.Type().Size()) + m.beyond(e)
	}
	return 0
}

// idSet is a set of ids that counts the bytes it holds as ids are added, so
// the measure charges it that count ([measure.inside]) rather than walking
// it: a decoder's message ids, one a request, are the only state of a
// reading that grows with its run's requests, and a walk of fifty thousand
// took 4 ms and fifty thousand allocations on every read.
type idSet struct {
	ids  map[string]struct{}
	held int64
}

// add adds id to s.
func (s *idSet) add(id string) {
	if _, ok := s.ids[id]; ok {
		return
	}
	if s.ids == nil {
		s.ids = map[string]struct{}{}
	}
	s.ids[id] = struct{}{}
	s.held += idEntryBytes + int64(len(id))
}

// len is how many ids s holds.
func (s *idSet) len() int { return len(s.ids) }

// has reports whether s holds id.
func (s *idSet) has(id string) bool {
	_, ok := s.ids[id]
	return ok
}

var (
	idSetType = reflect.TypeFor[idSet]()
	idSetHeld = func() []int {
		f, _ := idSetType.FieldByName("held")
		return f.Index
	}()
	// idEntryBytes is what an id takes in an [idSet] beside its bytes,
	// as [mapEntryBytes] counts any map's entry.
	idEntryBytes = mapEntryBytes(reflect.TypeFor[map[string]struct{}]())
)

// mapEntryBytes is what one entry of a map of type t takes: its key and value
// in a slot, and the slot's control byte, at the seven eighths a map fills
// its groups to before it grows.
func mapEntryBytes(t reflect.Type) int64 {
	return (int64(t.Key().Size()+t.Elem().Size()) + 1) * 8 / 7
}

// holdsPointers reports whether a value of t reaches memory beyond its own
// bytes, which [measure.beyond] then walks.
func holdsPointers(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String, reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface:
		return true
	case reflect.Array:
		return holdsPointers(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			if holdsPointers(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}
