// Package reads is what a check reads with, built in this one place for both
// of its callers: a plan's step, read as the person ([Person]), and a watch,
// read as its seat. It holds the vendor probes the engine's credentials hold,
// the probers that run them, and the company's values and public hosts a
// check is bound to (internal/check's Bounds). The caller hands in what only
// the engine holds (its HTTP client, its Google Play product, what its atlas
// read), so this package imports no store and no engine package.
//
// # The authority is a parameter
//
// A seat reads Google Play with its own identity and binds the apps its own
// block names besides the company's. A person ([Person]) reads Google Play as
// the company reader and binds no seat's apps. Everything else is the same
// for both.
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
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/cloudflare"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/expo"
	"github.com/crewlet/crewlet/internal/github"
	"github.com/crewlet/crewlet/internal/googlecloud"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/connection"
)

var log = logging.Get("check.reads")

// Deps is what the caller hands in.
type Deps struct {
	// HTTP reaches the vendors; nil takes each client's own.
	HTTP *http.Client
	// GooglePlay is the engine's Google Play product, nil where it runs none.
	GooglePlay *googleplay.Product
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
	// Repos are GitHub repositories as owner/name.
	Repos []string
	// ExpoProjects are Expo project slugs.
	ExpoProjects []string
	// Zones are Cloudflare zones.
	Zones []string
	// Monitors are Datadog monitor ids.
	Monitors []string
	// Addresses are public host names a vendor serves the company at.
	Addresses []string
	// Connections are the entries each connection to a module has there.
	Connections map[string]connection.OnAtlas
	// Domains are zones a connection's vendor says are the company's: a check
	// may ask a public address under one, as under one of Zones.
	Domains []string
}

// Person is the authority of a person's plan: the company's credentials only.
const Person = ""

// Reads are what one authority's checks read with.
type Reads struct {
	// Probes are the declared probes offered, Probers what runs each
	// integration's, by its kind.
	Probes  check.Probes
	Probers map[string]check.Prober
	// Bounds are what a check is validated against, Probes among them.
	Bounds check.Bounds
}

// For is seat's reads ([Person] for a person) for binding a check: every
// probe offered is one its prober's credential holds. An error is the atlas
// read failing.
func For(ctx context.Context, c *config.Company, env *config.Resolver, seat string, d Deps) (Reads, error) {
	r, all, err := open(ctx, c, env, seat, d)
	if err != nil {
		return Reads{}, err
	}
	r.Probes = held(ctx, r.Probers, all)
	r.Bounds.Probes = r.Probes
	return r, nil
}

// ForRuns is seat's reads ([Person] for a person) for running a bound check:
// every probe of an integration with a prober, asking none whether it holds
// the read.
func ForRuns(ctx context.Context, c *config.Company, env *config.Resolver, seat string, d Deps) (Reads, error) {
	r, all, err := open(ctx, c, env, seat, d)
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
func open(ctx context.Context, c *config.Company, env *config.Resolver, seat string, d Deps) (Reads, check.Probes, error) {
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
	values := valuesOf(c, env, seat, held)
	probers := probersOf(ctx, c, env, seat, d)
	for name, of := range connected {
		values[name], probers[name] = of.Values, of.Prober
	}
	return Reads{
		Probers: probers,
		Bounds: check.Bounds{
			Values: values,
			Hosts:  check.HostsOf(c, slices.Concat(held.Zones, held.Domains), held.Addresses),
		},
	}, declared(connected), nil
}

// declared is every integration's declared probes and every connection's, an
// integration's together.
func declared(connected map[string]connection.Checks) check.Probes {
	var out check.Probes
	for _, ps := range []check.Probes{github.Probes(), googleplay.Probes(), googlecloud.Probes(), expo.Probes(),
		cloudflare.Probes(), datadog.Probes()} {
		out = append(out, ps...)
	}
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

// probersOf is each integration's prober the company connects. One that
// cannot be built is left out and logged; one not connected is left out.
func probersOf(ctx context.Context, c *config.Company, env *config.Resolver, seat string,
	d Deps) map[string]check.Prober {

	out := map[string]check.Prober{}
	add := func(kind integration.Kind, build func() (check.Prober, error)) {
		pr, err := build()
		switch {
		case errors.Is(err, integration.ErrNotConfigured):
		case err != nil:
			log.WarnContext(ctx, "check_prober_unbuilt", "integration", string(kind), "error", err.Error())
		default:
			out[string(kind)] = pr
		}
	}
	add(integration.KindGitHub, func() (check.Prober, error) { return github.NewProber(c, env, d.HTTP) })
	add(integration.KindExpo, func() (check.Prober, error) { return expo.NewProber(c, env, d.HTTP) })
	add(integration.KindCloudflare, func() (check.Prober, error) { return cloudflare.NewProber(c, env, d.HTTP) })
	add(integration.KindDatadog, func() (check.Prober, error) { return datadog.NewProber(c, env, d.HTTP) })
	add(integration.KindGoogleCloud, func() (check.Prober, error) {
		client, err := googlecloud.ClientFor(c, env, d.HTTP)
		if err != nil {
			return nil, err
		}
		return googlecloud.NewProber(client, preparedProjects(c, env)), nil
	})
	if d.GooglePlay != nil {
		as := googleplay.AsSeat(seat)
		if seat == Person {
			as = googleplay.AsReader()
		}
		out[string(integration.KindGooglePlay)] = googleplay.NewProber(d.GooglePlay, as)
	}
	return out
}

// valuesOf is the company's value of each bound parameter, by integration.
func valuesOf(c *config.Company, env *config.Resolver, seat string, a AtlasValues) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	put := func(kind integration.Kind, param string, lists ...[]string) {
		var all []string
		for _, list := range lists {
			for _, v := range list {
				if v = deref(env, v); v != "" {
					all = append(all, v)
				}
			}
		}
		if len(all) == 0 {
			return
		}
		slices.Sort(all)
		if out[string(kind)] == nil {
			out[string(kind)] = map[string][]string{}
		}
		out[string(kind)][param] = slices.Compact(all)
	}
	in := c.Integrations
	var repos, apps, zones []string
	if in.GitHub != nil && in.GitHub.Provisioning != nil {
		repos = in.GitHub.Provisioning.Repos
	}
	if in.GooglePlay != nil {
		apps = in.GooglePlay.Apps
	}
	if in.Cloudflare != nil && in.Cloudflare.Provisioning != nil {
		zones = in.Cloudflare.Provisioning.Zones
	}
	put(integration.KindGitHub, "repo", repos, a.Repos)
	put(integration.KindGooglePlay, "app", apps, seatApps(c, seat))
	put(integration.KindGoogleCloud, "project", preparedProjects(c, env))
	put(integration.KindExpo, "project", a.ExpoProjects)
	put(integration.KindCloudflare, "zone", zones, a.Zones)
	put(integration.KindDatadog, "monitor", a.Monitors)
	return out
}

// seatApps are the Google Play apps seat's own block names, within the
// company's list where it sets one.
func seatApps(c *config.Company, seat string) []string {
	if seat == Person {
		return nil
	}
	for role := range c.EachRole() {
		if role.Integrations.GooglePlay != nil && role.IdentityKey() == seat {
			return role.Integrations.GooglePlay.Apps
		}
	}
	return nil
}

// preparedProjects are the Google Cloud projects the company prepared for
// Crewlet as config names them: the identity project and every seat's.
func preparedProjects(c *config.Company, env *config.Resolver) []string {
	var out []string
	if g := c.Integrations.GoogleCloud; g != nil && g.Provisioning != nil {
		out = append(out, g.Provisioning.IdentityProject)
	}
	for role := range c.EachRole() {
		if g := role.Integrations.GoogleCloud; g != nil {
			out = append(out, g.Projects...)
		}
	}
	kept := out[:0]
	for _, p := range out {
		if p = deref(env, p); config.GoogleCloudProjectID(p) && !slices.Contains(kept, p) {
			kept = append(kept, p)
		}
	}
	slices.Sort(kept)
	return kept
}

// deref is v with its `${VAR}` references resolved through env, "" where one
// does not resolve.
func deref(env *config.Resolver, v string) string {
	v = strings.TrimSpace(v)
	if !envref.Has(v) {
		return v
	}
	if env == nil {
		return ""
	}
	out, unresolved := env.Expand(v)
	if len(unresolved) > 0 {
		return ""
	}
	return strings.TrimSpace(out)
}
