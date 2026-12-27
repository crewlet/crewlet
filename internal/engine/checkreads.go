package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/check/reads"
	"github.com/crewlet/crewlet/internal/googleplay"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/statelog"
)

// checkReads is the one constructor of a check's reads, for a plan as the
// person ([reads.Person]) and a watch as its seat, one atlas read shared per
// returned func; held asks each prober whether it holds each probe.
func (e *Engine) checkReads() func(ctx context.Context, seat string, held bool) (reads.Reads, error) {
	c, env, deps := e.runningConfig(), e.resolver(), e.checkReadDeps()
	read := deps.Atlas
	var once sync.Once
	var atlasHeld reads.AtlasValues
	var atlasErr error
	deps.Atlas = func(ctx context.Context) (reads.AtlasValues, error) {
		once.Do(func() { atlasHeld, atlasErr = read(ctx) })
		return atlasHeld, atlasErr
	}
	return func(ctx context.Context, seat string, held bool) (reads.Reads, error) {
		if held {
			return reads.For(ctx, c, env, seat, deps)
		}
		return reads.ForRuns(ctx, c, env, seat, deps)
	}
}

// AssistantCheckReads is what a plan's checks read with as the person, built
// by the constructor a watch's are.
func AssistantCheckReads(e *Engine) assistant.CheckReads {
	return func(ctx context.Context, held bool) (check.Bounds, map[string]check.Prober, error) {
		r, err := e.checkReads()(ctx, reads.Person, held)
		return r.Bounds, r.Probers, err
	}
}

// watchRunReads is a tick's reads per seat, one atlas read every seat shares.
func (e *Engine) watchRunReads() func(ctx context.Context, seat string) (reads.Reads, error) {
	build := e.checkReads()
	return func(ctx context.Context, seat string) (reads.Reads, error) { return build(ctx, seat, false) }
}

// checkReadDeps is what this node hands a check's reads.
func (e *Engine) checkReadDeps() reads.Deps {
	var play *googleplay.Product
	for _, p := range e.growthProducts() {
		if gp, ok := p.(*googleplay.Product); ok {
			play = gp
		}
	}
	return reads.Deps{GooglePlay: play, Atlas: e.checkAtlas, Connections: e.connectionChecks}
}

// connectionChecks is what each of the company's connections lets a check look
// at, with what each has on the atlas. One this node can't use now has none, as a
// built-in one that is not set up has none.
func (e *Engine) connectionChecks(on map[string]connection.OnAtlas) map[string]connection.Checks {
	out := map[string]connection.Checks{}
	for name := range e.connectedModules() {
		c, err := e.connection(name)
		if err != nil {
			log.Warn("connection_checks_unread", "connection", name, "error", err.Error())
			continue
		}
		if len(c.Module.Checks) == 0 {
			continue
		}
		by, err := e.moduleSender(c)
		if err != nil {
			log.Warn("connection_checks_unread", "connection", name, "error", err.Error())
			continue
		}
		out[name] = c.Checks(by.caller, by.asker, e.LookupSecret, on[name])
	}
	return out
}

// checkAtlas is what this node's atlas copy holds of the company's targets,
// from each integration's own live claims (an agent's report binds nothing),
// read stale: a value a pass behind binds nothing new.
func (e *Engine) checkAtlas(ctx context.Context) (reads.AtlasValues, error) {
	reader := e.AtlasReader()
	if reader == nil {
		return reads.AtlasValues{}, nil
	}
	var out reads.AtlasValues
	for _, src := range collect.Registered() {
		live, err := reader.LiveOf(ctx, atlas.IntegrationSource(string(src.Kind())),
			statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			return reads.AtlasValues{}, fmt.Errorf("engine: read %s's atlas claims: %w", src.Kind(), err)
		}
		for _, c := range live.Claims {
			if !c.Denied && c.Facet.Kind == atlas.FacetExists {
				atlasTarget(&out, src.Kind(), c.Subject)
			}
		}
	}
	return out, e.connectionTargets(ctx, reader, &out)
}

// connectionTargets adds what each connection's own claims say it has, and the
// names among them that are the company's because its vendor says so.
func (e *Engine) connectionTargets(ctx context.Context, reader atlasLive, out *reads.AtlasValues) error {
	for name := range e.connectedModules() {
		c, err := e.connection(name)
		if err != nil || len(c.Module.Atlas.Parts) == 0 {
			continue // [Engine.connectionChecks] says why there are none
		}
		entries, on, err := onAtlasOf(ctx, reader, c)
		if err != nil {
			return err
		}
		for _, r := range entries {
			switch {
			case !slices.Contains(c.Module.Atlas.Owns, r.Kind):
			case r.Kind == atlas.KindDomain:
				out.Domains = append(out.Domains, r.Key)
			case r.Kind == atlas.KindHostname:
				out.Addresses = append(out.Addresses, r.Key)
			}
		}
		if out.Connections == nil {
			out.Connections = map[string]connection.OnAtlas{}
		}
		out.Connections[name] = on
	}
	return nil
}

// onAtlasOf is what c's own claims say it has: the entries, and each by what the
// vendor calls it.
func onAtlasOf(ctx context.Context, reader atlasLive, c *connection.Connection) ([]atlas.Ref, connection.OnAtlas, error) {
	live, err := reader.LiveOf(ctx, atlas.IntegrationSource(c.Name), statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		return nil, nil, fmt.Errorf("engine: read %s's atlas claims: %w", c.Name, err)
	}
	var entries []atlas.Ref
	on := connection.OnAtlas{}
	for _, claim := range live.Claims {
		if claim.Denied || claim.Facet.Kind != atlas.FacetExists {
			continue
		}
		entries = append(entries, claim.Subject)
		on[claim.Subject.Kind] = append(on[claim.Subject.Kind], c.Module.Called(claim.Subject))
	}
	return entries, on, nil
}

// OnAtlas is what this node's copy of the atlas says c has, by what the vendor calls
// each: what a page of its module's may be one for each of.
func (e *Engine) OnAtlas(ctx context.Context, c *connection.Connection) (connection.OnAtlas, error) {
	reader := e.AtlasReader()
	if reader == nil {
		return nil, errors.New("engine: this node keeps no copy of the atlas")
	}
	_, on, err := onAtlasOf(ctx, reader, c)
	return on, err
}

// atlasLive reads one voice's live claims off this node's copy of the atlas.
type atlasLive interface {
	LiveOf(ctx context.Context, src atlas.Source, fresh statelog.Freshness) (atlasdomain.Live, error)
}

// datadogMonitorKey is the key namespace of a Datadog monitor's entry.
const datadogMonitorKey = string(atlas.VendorDatadog) + "/monitor/"

// atlasTarget adds what one entry an integration holds binds: a GitHub
// repository, an Expo project, a Cloudflare zone, a Datadog monitor, or a
// host name any vendor serves the company at.
func atlasTarget(out *reads.AtlasValues, kind integration.Kind, r atlas.Ref) {
	switch {
	case r.Kind == atlas.KindHostname:
		out.Addresses = append(out.Addresses, r.Key)
	case kind == integration.KindGitHub && r.Kind == atlas.KindRepository:
		if _, repo, ok := strings.Cut(r.Key, "/"); ok && strings.Count(repo, "/") == 1 {
			out.Repos = append(out.Repos, repo)
		}
	case kind == integration.KindExpo && r.Kind == atlas.KindService:
		out.ExpoProjects = append(out.ExpoProjects, r.Key)
	case kind == integration.KindCloudflare && r.Kind == atlas.KindDomain:
		out.Zones = append(out.Zones, r.Key)
	case kind == integration.KindDatadog && r.Kind == atlas.KindMonitor && strings.HasPrefix(r.Key, datadogMonitorKey):
		out.Monitors = append(out.Monitors, strings.TrimPrefix(r.Key, datadogMonitorKey))
	}
}
