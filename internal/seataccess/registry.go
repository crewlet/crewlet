package seataccess

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// The vendors this build manages per-seat access through, registered by each
// vendor package's init.
//
// A REGISTRY rather than a list in the engine, so adding a vendor is a change
// to that vendor's package alone: the setup pass and the access routes reach
// every vendor through [Lookup], and a test holds every kind in [Kinds] to a
// registered vendor, so a kind left unregistered fails the build's suite
// rather than silently managing nobody.
var registry = struct {
	sync.RWMutex
	vendors map[integration.Kind]Vendor

	// connected answers for the connections of a company, which no package
	// can register: which a company has is in its document.
	connected Connected
}{vendors: map[integration.Kind]Vendor{}}

// Connected is the vendor of one of c's connections to an installed module, and
// false for a name that is none.
type Connected func(c *config.Company, name string) (Vendor, bool)

// RegisterConnected says who answers for a company's connections, once, from
// that package's init.
func RegisterConnected(of Connected) {
	registry.Lock()
	defer registry.Unlock()
	if registry.connected != nil {
		panic("seataccess: two packages answer for a company's connections")
	}
	registry.connected = of
}

// Register adds a vendor. Called from the vendor package's init.
//
// It PANICS on a kind outside [Kinds], on a catalog whose kind or lanes do not
// match, and on a second registration of one kind: each is a programming
// error that would otherwise surface as one vendor's seats being managed by
// another's code, or by none.
func Register(v Vendor) {
	kind := v.Kind()
	if !slices.Contains(Kinds(), kind) {
		panic(fmt.Sprintf("seataccess: %q is not a kind that manages per-seat access", kind))
	}
	if problem := catalogProblem(kind, v.Catalog()); problem != "" {
		panic(problem)
	}
	registry.Lock()
	defer registry.Unlock()
	if _, dup := registry.vendors[kind]; dup {
		panic(fmt.Sprintf("seataccess: the %s vendor is registered twice", kind))
	}
	registry.vendors[kind] = v
}

// catalogProblem is why cat may not be registered for kind, or "": a catalog
// naming another kind or other lanes, a lane holding no credential, and a
// box variable or an issued field no seat could be handed.
func catalogProblem(kind integration.Kind, cat Catalog) string {
	if cat.Kind != kind {
		return fmt.Sprintf("seataccess: the %s vendor's catalog names %q", kind, cat.Kind)
	}
	want := LanesOf(kind)
	got := make([]Lane, 0, len(cat.Lanes))
	for _, spec := range cat.Lanes {
		got = append(got, spec.Lane)
	}
	if !slices.Equal(want, got) {
		return fmt.Sprintf("seataccess: the %s vendor's catalog lists lanes %s, want %s",
			kind, words.And(got), words.And(want))
	}
	for _, spec := range cat.Lanes {
		// EVERY LANE HOLDS A CREDENTIAL, sealed or issued at use, or is held
		// by the engine alone, and an issued one is never also sealed, which
		// would show it twice.
		if spec.EngineHeld != (len(cat.Credentials) == 0 && spec.Issued == "") {
			return fmt.Sprintf("seataccess: the %s vendor's %s lane names no credential field, sealed or "+
				"issued, or names one and says the engine alone holds it", kind, spec.Lane)
		}
		if spec.Issued != "" && (strings.TrimSpace(spec.Issued) != spec.Issued ||
			slices.Contains(cat.Credentials, spec.Issued)) {
			return fmt.Sprintf("seataccess: the %s vendor's %s lane issues %q, which is blank-padded "+
				"or one of its sealed fields %s", kind, spec.Lane, spec.Issued, words.And(cat.Credentials))
		}
		if spec.ScopeRequired && !spec.Scoped {
			return fmt.Sprintf("seataccess: the %s vendor's %s lane requires a scope it does not have",
				kind, spec.Lane)
		}
		envs := map[string]bool{}
		for _, b := range spec.BoxEnv {
			if !slices.Contains(cat.Credentials, b.Field) || strings.TrimSpace(b.Env) == "" || envs[b.Env] {
				return fmt.Sprintf("seataccess: the %s vendor's %s lane reads %q from %q: "+
					"each box variable is named once, from one of its credential fields %s",
					kind, spec.Lane, b.Field, b.Env, words.And(cat.Credentials))
			}
			envs[b.Env] = true
		}
	}
	return ""
}

// VendorOf is what manages the accounts of c's agents at kind: the vendor this
// build registers, or for a connection of c's what its module's definition says.
func VendorOf(c *config.Company, kind integration.Kind) (Vendor, bool) {
	if v, ok := Lookup(kind); ok {
		return v, true
	}
	registry.RLock()
	of := registry.connected
	registry.RUnlock()
	if of == nil || c == nil {
		return nil, false
	}
	return of(c, string(kind))
}

// VendorsOf is every vendor an agent of c's may have an account at: those this
// build registers, in [Kinds] order, then each of c's connections by name.
func VendorsOf(c *config.Company) []Vendor {
	out := Registered()
	for _, name := range c.Connections() {
		if v, ok := VendorOf(c, integration.Kind(name)); ok {
			out = append(out, v)
		}
	}
	return out
}

// Lookup returns the vendor registered for kind. A company's connections are
// among none of them ([VendorOf]).
func Lookup(kind integration.Kind) (Vendor, bool) {
	registry.RLock()
	defer registry.RUnlock()
	v, ok := registry.vendors[kind]
	return v, ok
}

// FixedLevels is a vendor whose levels are, at least in part, this engine's own
// fixed set rather than a list it reads from the vendor, so they can be named
// with no session: those levels as its [Session.Options] offers them, before
// any is marked unavailable. A vendor that also lists levels live (GitLab's
// custom roles) answers its fixed ones alone.
type FixedLevels interface {
	FixedLevels(lane Lane) []Level
}

// ModuleLevels are the levels the file of an installed module gives its agents, least
// access first, and none where they are on or off and no more.
func ModuleLevels(d *module.Definition) []Level {
	var out []Level
	for _, l := range d.Levels() {
		out = append(out, Level{ID: l.Value, Name: l.Label, Note: l.Note, Administers: l.Administers, Grants: l.Permissions})
	}
	return out
}

// KnownLevels is lane's levels as c's vendor of kind fixes them, least access
// first, and false for a vendor that lists every level live, or for none.
func KnownLevels(c *config.Company, kind integration.Kind, lane Lane) ([]Level, bool) {
	v, ok := VendorOf(c, kind)
	if !ok {
		return nil, false
	}
	fixed, ok := v.(FixedLevels)
	if !ok {
		return nil, false
	}
	levels := fixed.FixedLevels(lane)
	if spec, _ := v.Catalog().Lane(lane); len(levels) == 0 && spec.LiveLevels {
		return nil, false
	}
	return levels, true
}

// Registered is every registered vendor, in [Kinds] order.
func Registered() []Vendor {
	registry.RLock()
	defer registry.RUnlock()
	var out []Vendor
	for _, kind := range Kinds() {
		if v, ok := registry.vendors[kind]; ok {
			out = append(out, v)
		}
	}
	return out
}
