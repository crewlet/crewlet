// Package keyring is how whatever seals or signs under the fleet's keys reads
// them: as they stand at each use, since a fleet may renew its keys while its
// nodes run.
//
// A signer that took its keys once, as it was built, would go on signing under
// the key that was active then, and refuse what every other node signs under
// the next one, until its process started again. So it holds a [Source] and
// what it derives from it ([Derived]), which is derived anew once the ring
// changed: a renewal reaches everything built on the ring, and nothing is told
// of it. A ring that never changes is a Source as well.
//
// GENERIC OVER THE RING, since each package that reads one spells it for what
// it does with it: material that domains are derived from (internal/recordseal,
// internal/runtoken) or keys to encrypt with (internal/secrets). A leaf, so a
// package that signs links nothing more of the engine by it.
package keyring

import "sync/atomic"

// Shut tells a person what to do about a key of the fleet's that a node hasn't. Each reaches every node by itself, so one that stays
// away is one that nothing in the node's file opens, and the node says in its log which key would (internal/fleetkeys).
const Shut = "the node's warning fleet_key_shut names the key that its secrets.keys needs"

// Source is a ring as it stands.
type Source[K any] interface {
	// Ring is the ring, and its version: another one whenever the ring is.
	Ring() (K, uint64)
}

// Live is a ring that may be replaced while it is read. Safe for concurrent use.
type Live[K any] struct {
	at atomic.Pointer[versioned[K]]
	// changes numbers the rings it stood at, so that no two are taken for one.
	changes atomic.Uint64
}

// versioned is a value and the version of the ring that it is, or that it was
// derived from.
type versioned[T any] struct {
	value   T
	version uint64
}

// NewLive is a live ring that stands at ring.
func NewLive[K any](ring K) *Live[K] {
	l := &Live[K]{}
	l.Replace(ring)
	return l
}

// Ring implements [Source].
func (l *Live[K]) Ring() (K, uint64) {
	at := l.at.Load()
	return at.value, at.version
}

// Replace has the ring stand at ring from now on.
func (l *Live[K]) Replace(ring K) {
	l.at.Store(&versioned[K]{value: ring, version: l.changes.Add(1)})
}

// Derived is what a signer, a verifier or a cipher works with, derived from a
// ring once for each version of it. Safe for concurrent use.
type Derived[K, T any] struct {
	from   Source[K]
	derive func(K) (T, error)
	at     atomic.Pointer[versioned[T]]
}

// Derive builds a Derived, refusing with derive's error a ring that nothing can
// be derived from. A nil source is an empty ring, for derive to refuse.
func Derive[K, T any](from Source[K], derive func(K) (T, error)) (*Derived[K, T], error) {
	if from == nil {
		var none K
		from = NewLive(none)
	}
	ring, version := from.Ring()
	value, err := derive(ring)
	if err != nil {
		return nil, err
	}
	d := &Derived[K, T]{from: from, derive: derive}
	d.at.Store(&versioned[T]{value: value, version: version})
	return d, nil
}

// Version is that of the ring as it stands ([Source.Ring]): another one whenever
// [Derived.Get] may be.
func (d *Derived[K, T]) Version() uint64 {
	_, version := d.from.Ring()
	return version
}

// Get is what the ring as it stands derives. One use takes it once: two calls
// may read two rings.
//
// A LATER RING THAT DERIVE REFUSES LEAVES WHAT THE FORMER ONE DERIVED: whoever
// replaces a ring checks it first, and a signer has no better answer in the
// middle of a write than the keys that served a moment ago.
func (d *Derived[K, T]) Get() T {
	ring, version := d.from.Ring()
	at := d.at.Load()
	if at.version == version {
		return at.value
	}
	next := &versioned[T]{value: at.value, version: version}
	if value, err := d.derive(ring); err == nil {
		next.value = value
	}
	// Two callers that met the change derive the same, and one that met an
	// older ring than what stands here has the next call derive it again.
	d.at.Store(next)
	return next.value
}
