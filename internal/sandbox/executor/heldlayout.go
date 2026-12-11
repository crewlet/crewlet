package executor

import (
	"reflect"
	"slices"
	"strings"
	"sync"
)

// The heap's layout, as the toolchain go.mod pins (go1.27.4) has it, so
// [heldBytes] charges what a reading holds and never less: each constant names
// its definition. TestAMapIsChargedAtLeastWhatItsLayoutHolds measures the
// heap against the charge, so a toolchain that changes a layout turns it red.
const (
	// mapGroupSlots is internal/abi/map.go's MapGroupSlots: a group's slots,
	// led by a control word of a byte a slot.
	mapGroupSlots = 8
	// mapMaxLoad is internal/runtime/maps/group.go's maxAvgGroupLoad, in
	// eighths: a table grows once its entries and tombstones fill 7/8 of it.
	mapMaxLoad = 7
	// mapTableSlots is internal/runtime/maps/table.go's maxTableCapacity: a
	// table that would grow past it splits into two of it instead.
	mapTableSlots = 1024
	// mapMaxInline is internal/abi/map.go's MapMaxKeyBytes and MapMaxElemBytes:
	// a larger key or value is kept by a pointer, each allocated apart.
	mapMaxInline = 128
)

// The rest of a map, and the allocator's rounding, as the same toolchain has it.
const (
	// mapHeaderBytes and mapTableBytes are internal/runtime/maps' Map
	// (map.go) and table (table.go) on a 64-bit machine, more than on 32.
	mapHeaderBytes = 48
	mapTableBytes  = 32
	// mallocHeaderBytes and mallocHeaderPast are internal/runtime/gc/malloc.go's
	// MallocHeaderSize and MinSizeForMallocHeader: a small object with
	// pointers past the latter carries the former (runtime/msize.go's roundupsize).
	mallocHeaderBytes = 8
	mallocHeaderPast  = 512
	// maxSmallBytes and pageBytes are internal/runtime/gc/sizeclasses.go's
	// MaxSmallSize and 1<<PageShift: a larger object takes whole pages.
	maxSmallBytes = 32768
	pageBytes     = 8192
)

// allocBytes is what an object of size bytes takes on the heap: its size class,
// with a malloc header where it holds pointers past [mallocHeaderPast], or
// whole pages past [maxSmallBytes]. A tiny object shares a block, so this is
// at most what it takes.
func allocBytes(size uintptr, pointers bool) int64 {
	if size == 0 {
		return 0
	}
	if pointers && size > mallocHeaderPast && size <= maxSmallBytes-mallocHeaderBytes {
		size += mallocHeaderBytes
	}
	if size > maxSmallBytes {
		return int64((size + pageBytes - 1) &^ (pageBytes - 1))
	}
	classes := sizeClasses()
	i, _ := slices.BinarySearch(classes, uint32(size))
	return int64(classes[i])
}

// sizeClasses are the allocator's size classes up to [maxSmallBytes], read
// off append, which grows a slice to the whole of its class
// (runtime/msize.go's roundupsize): the runtime's own table, never a copy.
var sizeClasses = sync.OnceValue(func() []uint32 {
	var classes []uint32
	for n := 1; n <= maxSmallBytes; {
		c := cap(slices.Grow([]byte(nil), n))
		classes = append(classes, uint32(c))
		n = c + 1
	}
	return classes
})

// mapBytes is what a map of type t holds once n keys have been put in it,
// its keys' and values' own memory apart. Its layout follows its puts: one
// group to [mapGroupSlots]; then one table, doubled whenever its entries and
// tombstones (each a put's) reach [mapMaxLoad] eighths of it; then tables of
// [mapTableSlots], each split from a full one and so 7/16 full, which over a
// seeded hash holds of the map as a whole. A map made for a hint is laid out
// as for that many puts, or fewer.
func mapBytes(t reflect.Type, n int) int64 {
	b := allocBytes(mapHeaderBytes, true)
	if n == 0 {
		return b
	}
	key, elem := t.Key(), t.Elem()
	pointers := holdsPointers(key) || holdsPointers(elem)
	group := mapGroupBytes(t)
	for _, side := range []reflect.Type{key, elem} {
		if side.Size() > mapMaxInline {
			b += int64(n) * allocBytes(side.Size(), holdsPointers(side))
		}
	}
	if n <= mapGroupSlots {
		return b + allocBytes(group, pointers)
	}
	slots := 2 * mapGroupSlots
	for slots*mapMaxLoad/mapGroupSlots < n && slots < mapTableSlots {
		slots *= 2
	}
	if slots*mapMaxLoad/mapGroupSlots >= n {
		return b + allocBytes(8, true) + allocBytes(mapTableBytes, true) +
			allocBytes(uintptr(slots/mapGroupSlots)*group, pointers)
	}
	low := mapTableSlots * mapMaxLoad / (2 * mapGroupSlots)
	tables := (n + low - 1) / low
	// The directory doubles as the deepest table splits: one level past an
	// even split's.
	dir := 2 * nextPow2(tables)
	return b + allocBytes(uintptr(dir*8), true) + int64(tables)*(allocBytes(mapTableBytes, true)+
		allocBytes(uintptr(mapTableSlots/mapGroupSlots)*group, pointers))
}

// nextPow2 is the least power of two at least n.
func nextPow2(n int) int {
	p := 1
	for p < n {
		p *= 2
	}
	return p
}

// mapGroupBytes is a group of a map of type t, built as
// cmd/compile/internal/reflectdata's MapGroupType builds it: a control word,
// then the slots, each a key beside its value, a key or a value past
// [mapMaxInline] kept by a pointer.
func mapGroupBytes(t reflect.Type) uintptr {
	if b, ok := groupBytes.Load(t); ok {
		return b.(uintptr)
	}
	key, elem := t.Key(), t.Elem()
	if key.Size() > mapMaxInline {
		key = reflect.PointerTo(key)
	}
	if elem.Size() > mapMaxInline {
		elem = reflect.PointerTo(elem)
	}
	slot := reflect.StructOf([]reflect.StructField{{Name: "Key", Type: key}, {Name: "Elem", Type: elem}})
	group := reflect.StructOf([]reflect.StructField{
		{Name: "Ctrl", Type: reflect.TypeFor[uint64]()},
		{Name: "Slots", Type: reflect.ArrayOf(mapGroupSlots, slot)},
	}).Size()
	groupBytes.Store(t, group)
	return group
}

// groupBytes is each map type's group's size, by the type.
var groupBytes sync.Map

// peakMap is a map that deletes, charged ([heldBytes]) at the puts its layout
// follows ([mapBytes]): its most entries while one group holds them, which
// reuses a deleted slot; once a table, every put, since a deleted entry's slot
// stays a tombstone until a growth or a prune frees it, so a churn at a steady
// count grows a table past that count's layout. A table is made again, of its
// entries alone, once its puts reach twice its entries past a group, so its
// charge stays within that of twice its entries.
type peakMap[K comparable, V any] struct {
	m      map[K]V
	layout int
}

// get is k's value, and whether p holds k.
func (p *peakMap[K, V]) get(k K) (V, bool) {
	v, ok := p.m[k]
	return v, ok
}

// len is how many entries p holds.
func (p *peakMap[K, V]) len() int { return len(p.m) }

// put sets k's value.
func (p *peakMap[K, V]) put(k K, v V) {
	if _, ok := p.m[k]; ok {
		p.m[k] = v
		return
	}
	if p.layout > mapGroupSlots && p.layout >= 2*len(p.m)+mapGroupSlots {
		m := make(map[K]V)
		for k, v := range p.m {
			m[k] = v
		}
		p.m, p.layout = m, len(m)
	}
	if p.m == nil {
		p.m = make(map[K]V)
	}
	p.m[k] = v
	if p.layout > mapGroupSlots || len(p.m) > mapGroupSlots {
		p.layout++
	} else {
		p.layout = max(p.layout, len(p.m))
	}
}

// take is k's value, and whether p held k, which it no longer does.
func (p *peakMap[K, V]) take(k K) (V, bool) {
	v, ok := p.m[k]
	if ok {
		delete(p.m, k)
	}
	return v, ok
}

// isPeakMap reports whether t is a [peakMap], which the walk charges at the
// puts its layout follows: field 0 its map, field 1 those puts.
func isPeakMap(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == runnerType.Elem().PkgPath() &&
		strings.HasPrefix(t.Name(), "peakMap[")
}
