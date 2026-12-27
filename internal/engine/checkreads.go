package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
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
	return reads.Deps{GooglePlay: play, Atlas: e.checkAtlas, Connections: e.connectionChecks()}
}

// connectionChecks is what each of the company's connections lets a check look
// at. One this node can't use now has none, as a built-in one that is not set
// up has none.
func (e *Engine) connectionChecks() map[string]connection.Checks {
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
		out[name] = c.Checks(by.caller, by.asker, e.LookupSecret)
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
	return out, nil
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
