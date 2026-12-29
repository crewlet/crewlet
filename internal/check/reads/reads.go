// Package reads is what a check reads with, built in this one place for both
// of its callers: a plan's step and a watch. It holds the vendor probes the
// company's connections hold, the probers that run them, and the company's
// values and public hosts a check is bound to (internal/check's Bounds). The
// caller hands in what only the engine holds (its connections, what its atlas
// read), so this package imports no store and no engine package.
//
// # Two reads
//
// [For] is a binding's: it asks each prober whether its credential holds
// each probe's read, so a check is offered only where it can run. [ForRuns]
// is a run's, whose check was validated when it was bound: it asks no
// prober, since each answer is a vendor call or more and a run's own read
// answers a credential that lost the permission.
//
// # Values are the company's
//
// Every bound value is read from config or from what the caller's atlas
// read took from an integration's own claims, never a value a model named.
// No seat is a bound value: an agent check names its seat elsewhere.
package reads

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/connection"
)

var log = logging.Get("check.reads")

// Deps is what the caller hands in.
type Deps struct {
	// Atlas reads the company's targets the engine's atlas holds; nil reads
	// none.
	Atlas func(ctx context.Context) (AtlasValues, error)
	// Connections are what the company's connections to installed modules let a
	// check look at, by the connection's name, with what each has on the atlas.
	// Nil is none.
	Connections func(on map[string]connection.OnAtlas) map[string]connection.Checks
}

// AtlasValues are the company's targets the atlas holds, each taken from an
// integration's own claims.
type AtlasValues struct {
	// Addresses are public host names a vendor serves the company at.
	Addresses []string
	// Connections are the entries each connection to a module has there.
	Connections map[string]connection.OnAtlas
	// Domains are zones a connection's vendor says are the company's: a check
	// may ask a public address under one.
	Domains []string
}

// Reads are what a check reads with.
type Reads struct {
	// Probes are the declared probes offered, Probers what runs each
	// integration's, by its kind.
	Probes  check.Probes
	Probers map[string]check.Prober
	// Bounds are what a check is validated against, Probes among them.
	Bounds check.Bounds
}

// For is the reads for binding a check: every probe offered is one its
// prober's credential holds. An error is the atlas read failing.
func For(ctx context.Context, c *config.Company, d Deps) (Reads, error) {
	r, all, err := open(ctx, c, d)
	if err != nil {
		return Reads{}, err
	}
	r.Probes = held(ctx, r.Probers, all)
	r.Bounds.Probes = r.Probes
	return r, nil
}

// ForRuns is the reads for running a bound check: every probe of an
// integration with a prober, asking none whether it holds the read.
func ForRuns(ctx context.Context, c *config.Company, d Deps) (Reads, error) {
	r, all, err := open(ctx, c, d)
	if err != nil {
		return Reads{}, err
	}
	for _, p := range all {
		if r.Probers[p.Integration] != nil {
			r.Probes = append(r.Probes, p)
		}
	}
	r.Bounds.Probes = r.Probes
	return r, nil
}

// open builds the probers and the bounds but the probes, and beside them every probe
// that is declared.
func open(ctx context.Context, c *config.Company, d Deps) (Reads, check.Probes, error) {
	if c == nil {
		c = &config.Company{}
	}
	var held AtlasValues
	if d.Atlas != nil {
		var err error
		if held, err = d.Atlas(ctx); err != nil {
			return Reads{}, nil, fmt.Errorf("check/reads: read the company's targets from the atlas: %w", err)
		}
	}
	var connected map[string]connection.Checks
	if d.Connections != nil {
		connected = d.Connections(held.Connections)
	}
	values, probers := map[string]map[string][]string{}, map[string]check.Prober{}
	for name, of := range connected {
		values[name], probers[name] = of.Values, of.Prober
	}
	return Reads{
		Probers: probers,
		Bounds: check.Bounds{
			Values: values,
			Hosts:  check.HostsOf(c, held.Domains, held.Addresses),
		},
	}, declared(connected), nil
}

// declared is every connection's declared probes, a connection's together.
func declared(connected map[string]connection.Checks) check.Probes {
	var out check.Probes
	for _, name := range slices.Sorted(maps.Keys(connected)) {
		out = append(out, connected[name].Probes...)
	}
	return out
}

// held is each of declared whose prober holds its read, integrations asked at
// once. A failed answer counts as not held, as does each later probe of its
// integration, which is not asked again: a failure is logged once.
func held(ctx context.Context, probers map[string]check.Prober, declared check.Probes) check.Probes {
	byKind := map[string]check.Probes{}
	var order []string
	for _, p := range declared {
		if probers[p.Integration] == nil {
			continue
		}
		if _, seen := byKind[p.Integration]; !seen {
			order = append(order, p.Integration)
		}
		byKind[p.Integration] = append(byKind[p.Integration], p)
	}
	kept := make([]check.Probes, len(order))
	var wg sync.WaitGroup
	for i, kind := range order {
		wg.Go(func() {
			for _, p := range byKind[kind] {
				ok, err := probers[kind].Holds(ctx, p.Name)
				if err != nil {
					log.WarnContext(ctx, "check_probe_holds_failed", "integration", kind, "probe", p.Name,
						"error", err.Error())
					return
				}
				if ok {
					kept[i] = append(kept[i], p)
				}
			}
		})
	}
	wg.Wait()
	return slices.Concat(kept...)
}
