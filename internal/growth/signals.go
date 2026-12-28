package growth

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Signals is what one node's products met at their vendors that an
// administrator must act on: a vendor saying an API version this build calls is
// deprecated. In memory, per node, bounded, and published on the node's status
// record, so every node's notices read the fleet's (internal/notice). The zero
// value is not usable: [NewSignals].
type Signals struct {
	mu         sync.Mutex
	now        func() time.Time
	deprecated map[string]Deprecation
}

// DeprecationLife is how long a vendor's deprecation signal stands without a
// repeat: a day, the span in which the products' daily collection calls every
// vendor again, so a vendor that stopped saying it is heard to stop.
const DeprecationLife = 24 * time.Hour

// MaxSignals bounds the deprecations a node keeps: one per product, with room
// for a vendor that names several versions, at a record size the status record
// carries well under its bound.
const MaxSignals = 32

// MaxSignalTextBytes bounds a signal's product and version names.
const MaxSignalTextBytes = 64

// Deprecation is a vendor saying the API version a product calls is
// deprecated (a `Sunset` or `Deprecation` header, a version warning).
type Deprecation struct {
	Product, Version string
	// Retires is the date the vendor gave, zero where it gave none.
	Retires time.Time
	// Since is when it was first heard, Seen when last.
	Since, Seen time.Time
}

// NewSignals is a node's empty signals, read off now; nil is the wall clock.
func NewSignals(now func() time.Time) *Signals {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Signals{now: now, deprecated: map[string]Deprecation{}}
}

// cut is a name within [MaxSignalTextBytes], whole runes.
func cut(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > MaxSignalTextBytes {
		s = s[:len(s)-1]
	}
	return strings.ToValidUTF8(s, "")
}

// Deprecated records product's vendor saying the version it calls is
// deprecated, retiring on retires (zero where it said no date).
func (s *Signals) Deprecated(product, version string, retires time.Time) {
	product, version = cut(product), cut(version)
	if product == "" || version == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	key := product + "/" + version
	d := Deprecation{Product: product, Version: version, Retires: retires.UTC(), Since: now, Seen: now}
	if was, ok := s.deprecated[key]; ok {
		d.Since = was.Since
	}
	s.deprecated[key] = d
	for len(s.deprecated) > MaxSignals {
		oldest := ""
		for k, v := range s.deprecated {
			if oldest == "" || v.Seen.Before(s.deprecated[oldest].Seen) {
				oldest = k
			}
		}
		delete(s.deprecated, oldest)
	}
}

// Snapshot is the deprecations heard within [DeprecationLife], by product and
// version.
func (s *Signals) Snapshot() []Deprecation {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var deprecated []Deprecation
	for k, d := range s.deprecated {
		if now.Sub(d.Seen) > DeprecationLife {
			delete(s.deprecated, k)
			continue
		}
		deprecated = append(deprecated, d)
	}
	slices.SortFunc(deprecated, func(a, b Deprecation) int {
		return strings.Compare(a.Product+"/"+a.Version, b.Product+"/"+b.Version)
	})
	return deprecated
}
